package hostgc

import (
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

func listedRecord(t *testing.T, r Record, w int64, age time.Duration) Record {
	t.Helper()
	got, err := ParseRecord(r.VolumeName(w), r.Labels("id"), FormatTime(t0.Add(-age)))
	if err != nil {
		t.Fatalf("parse %+v: %v", r, err)
	}
	return got
}

func TestRecordRoundTripAndValidation(t *testing.T) {
	ev := Record{Kind: KindVolumeSuperseded, ControllerID: "c1", TargetVolume: "v", TargetCreated: "2026-12-01T09:00:00Z"}
	got := listedRecord(t, ev, 7, time.Minute)
	if got.TargetVolume != "v" || got.Kind != KindVolumeSuperseded || !got.Created.Equal(t0.Add(-time.Minute)) {
		t.Fatalf("round trip lost fields: %+v", got)
	}
	if ev.VolumeName(7) == ev.VolumeName(8) {
		t.Fatal("a volume event must be keyed by window")
	}
	seen := Record{Kind: KindImageEvidencedSeen, ControllerID: "c1", ImageID: "sha256:a"}
	if seen.VolumeName(7) != seen.VolumeName(8) {
		t.Fatal("the first sighting must be one record whatever the window")
	}
	if spec.HasCacheVolumeNamePrefix(ev.VolumeName(7)) {
		t.Fatal("a record must not look like a cache volume")
	}
	if _, has := ev.Labels("id")[spec.LabelCache]; has {
		t.Fatal("a record must not carry the cache label")
	}

	bad := []struct {
		name   string
		labels map[string]string
		at     string
	}{
		{"not a record", map[string]string{spec.LabelManaged: "true"}, "2026-12-01T09:00:00Z"},
		{"no time", ev.Labels("id"), "yesterday"},
		{"event without target", Record{Kind: KindVolumeProtected, ControllerID: "c1"}.Labels("id"), "2026-12-01T09:00:00Z"},
		{"image without ref", Record{Kind: KindImageCurrent, ControllerID: "c1", ConfigKey: "k", Lineage: "l", ImageID: "i"}.Labels("id"), "2026-12-01T09:00:00Z"},
		{"unknown kind", Record{Kind: "nope", ControllerID: "c1"}.Labels("id"), "2026-12-01T09:00:00Z"},
	}
	for _, b := range bad {
		if _, err := ParseRecord("x", b.labels, b.at); err == nil {
			t.Errorf("%s: want an error", b.name)
		}
	}
}

func TestLatestVolumeEventsTieGoesToProtected(t *testing.T) {
	base := Record{ControllerID: "c1", TargetVolume: "v", TargetCreated: "c"}
	sup, prot := base, base
	sup.Kind, sup.Created, sup.Name = KindVolumeSuperseded, t0, "zzz"
	prot.Kind, prot.Created, prot.Name = KindVolumeProtected, t0, "aaa"
	got := LatestVolumeEvents([]Record{sup, prot})
	if got[volumeKey("v", "c")].Kind != KindVolumeProtected {
		t.Fatal("on a tie the protected event must win, so a grace never starts early")
	}
	later := sup
	later.Created = t0.Add(time.Second)
	if LatestVolumeEvents([]Record{prot, later})[volumeKey("v", "c")].Kind != KindVolumeSuperseded {
		t.Fatal("a later event must win")
	}
	other := base
	other.Kind, other.TargetCreated, other.Created = KindVolumeReclaimed, "c2", t0
	if len(LatestVolumeEvents([]Record{sup, other})) != 2 {
		t.Fatal("a recreated volume under the same name must start with no history")
	}
}

func TestEvaluateVolumes(t *testing.T) {
	set := ProtectionSet{Status: ProtectionOK, Generations: map[string]bool{"2": true}, OSKeys: map[string]bool{"noble": true}}
	vol := func(name, gen string) CacheVolume {
		return CacheVolume{Name: name, CreatedAt: "c-" + name, Labels: map[string]string{
			spec.LabelCacheKind: string(spec.CacheKindToolcache), spec.LabelGeneration: gen, spec.LabelOSRelease: "noble",
		}}
	}
	event := func(name string, kind RecordKind, age time.Duration) Record {
		return Record{Kind: kind, TargetVolume: name, TargetCreated: "c-" + name, Created: t0.Add(-age), Name: name + string(kind)}
	}
	grace := 30 * time.Minute
	vols := []CacheVolume{
		vol("current", "2"), vol("current-was-old", "2"), vol("new-old", "1"), vol("young", "1"),
		vol("ripe", "1"), vol("shell", "1"), vol("re-superseded", "1"),
	}
	events := LatestVolumeEvents([]Record{
		event("current-was-old", KindVolumeSuperseded, time.Hour),
		event("young", KindVolumeSuperseded, 10*time.Minute),
		event("ripe", KindVolumeSuperseded, 31*time.Minute),
		event("shell", KindVolumeReclaimed, time.Hour),
		event("re-superseded", KindVolumeProtected, time.Hour),
	})
	want := map[string]struct {
		state VolumeState
		write RecordKind
	}{
		"current":         {VolumeProtected, ""},
		"current-was-old": {VolumeProtected, KindVolumeProtected},
		"new-old":         {VolumeInGrace, KindVolumeSuperseded},
		"young":           {VolumeInGrace, ""},
		"ripe":            {VolumeEligible, ""},
		"shell":           {VolumeShell, ""},
		"re-superseded":   {VolumeInGrace, KindVolumeSuperseded},
	}
	for _, d := range EvaluateVolumes(vols, set, events, t0, grace) {
		w := want[d.Volume.Name]
		if d.State != w.state || d.Write != w.write {
			t.Errorf("%s: state %q write %q, want %q %q", d.Volume.Name, d.State, d.Write, w.state, w.write)
		}
	}
}

func TestReclaimableOnlyOwnCacheKinds(t *testing.T) {
	l := func(ctrl string, kind spec.CacheKind) map[string]string {
		return map[string]string{spec.LabelManaged: "true", spec.LabelCache: "true", spec.LabelControllerID: ctrl, spec.LabelCacheKind: string(kind)}
	}
	if !Reclaimable(l("c1", spec.CacheKindPnpm), "c1") {
		t.Fatal("own pnpm cache must be considered")
	}
	if Reclaimable(l("c2", spec.CacheKindPnpm), "c1") || Reclaimable(l("c1", spec.CacheKindDiagLogs), "c1") {
		t.Fatal("another controller's volume or a diag volume must not be considered")
	}
	// DinD slots belong to ADR-006's slot GC; a round must never treat one as
	// superseded, whatever its controller.
	if Reclaimable(l("c1", spec.CacheKindDindState), "c1") {
		t.Fatal("a DinD slot volume must not be considered")
	}
}
