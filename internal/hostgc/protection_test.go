package hostgc

import (
	"strings"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func TestNamesAreDistinctAndOutsideTheCachePrefix(t *testing.T) {
	w := Window(t0)
	if Window(t0.Add(Interval-time.Second)) != w || Window(t0.Add(Interval)) != w+1 {
		t.Fatal("Window must change exactly every Interval")
	}
	names := []string{
		RoundStampName("c1", w), RoundStampName("c2", w), RoundStampName("c1", w+1),
		ResultName("c1", w), ProbeResultName("c1", w), ProtectionName("c1", "k1", w),
		ProtectionName("c1", "k2", w), ProbeVolumeName("c1"),
		Record{Kind: KindImageEvidencedSeen, ControllerID: "c1", ImageID: "sha256:a"}.VolumeName(w),
	}
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			t.Fatalf("duplicate name %q", n)
		}
		seen[n] = true
		if spec.HasCacheVolumeNamePrefix(n) {
			t.Fatalf("%q looks like a cache volume to the cache GC", n)
		}
	}
	if ConfigKey("/etc/a.toml") == ConfigKey("/etc/b.toml") {
		t.Fatal("different config paths must give different keys")
	}
}

func protection(gen string, ids ...string) Protection {
	p := Protection{Generation: gen, PnpmMajor: "9"}
	for i, id := range ids {
		p.Images = append(p.Images, ProtectedImage{Lineage: FlavorLineage(string(rune('a' + i))), Ref: "r" + id, ImageID: id, OSKey: "noble"})
	}
	return p
}

func TestProtectionLabelsRoundTripAndFingerprint(t *testing.T) {
	p := protection("1", "sha256:a", "sha256:b")
	got, err := ParseProtection(p.Labels("c1", "k1"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Fingerprint() != p.Fingerprint() {
		t.Fatal("fingerprint changed across a label round trip")
	}
	swapped := p
	swapped.Images = []ProtectedImage{p.Images[1], p.Images[0]}
	if swapped.Fingerprint() != p.Fingerprint() {
		t.Fatal("image order must not change the fingerprint")
	}
	edited := protection("2", "sha256:a", "sha256:b")
	if edited.Fingerprint() == p.Fingerprint() {
		t.Fatal("a config edit must change the fingerprint")
	}
	if _, err := ParseProtection(map[string]string{LabelProtection: "{"}); err == nil {
		t.Fatal("a malformed payload must not parse")
	}
	if !IsOwned(p.Labels("c1", "k1"), "c1", RoleProtection) {
		t.Fatal("record labels must be owned")
	}
}

func listed(ctrl string, age time.Duration, p Protection) ListedProtection {
	return ListedProtection{ID: ctrl + age.String(), ControllerID: ctrl, Created: t0.Add(-age), Protection: p}
}

func TestMergeProtectionStatus(t *testing.T) {
	fresh := listed("c1", time.Minute, protection("1"))
	stale := listed("c1", 20*time.Minute, protection("1"))
	dead := listed("c1", 25*time.Hour, protection("1"))
	incomplete := fresh
	incomplete.Protection.Incomplete = true
	broken := fresh
	broken.Err = errSentinel
	tests := []struct {
		name    string
		records []ListedProtection
		active  []string
		want    string
		entries int
	}{
		{"one fresh entry", []ListedProtection{fresh}, []string{"c1"}, ProtectionOK, 1},
		{"a removed entry stays live and stale", []ListedProtection{fresh, stale}, []string{"c1"}, ProtectionStale, 2},
		{"past 24 hours a record no longer counts", []ListedProtection{fresh, dead}, []string{"c1"}, ProtectionOK, 1},
		{"incomplete", []ListedProtection{incomplete}, []string{"c1"}, ProtectionIncomplete, 1},
		{"unparseable counts as incomplete", []ListedProtection{broken}, []string{"c1"}, ProtectionIncomplete, 1},
		{"incomplete wins over stale", []ListedProtection{stale, incomplete}, []string{"c1"}, ProtectionIncomplete, 2},
		{"incomplete wins over stale, either order", []ListedProtection{incomplete, stale}, []string{"c1"}, ProtectionIncomplete, 2},
		{"an active controller without a record", []ListedProtection{fresh}, []string{"c1", "c2"}, ProtectionUnpublished, 1},
		{"no records at all", nil, []string{"c1"}, ProtectionUnpublished, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			set := MergeProtection(tt.records, tt.active, t0)
			if set.Status != tt.want || set.Entries != tt.entries {
				t.Fatalf("status %q entries %d, want %q %d", set.Status, set.Entries, tt.want, tt.entries)
			}
		})
	}
	if orphans := OrphanProtections([]ListedProtection{fresh, stale, dead}, t0); len(orphans) != 1 || orphans[0].ID != dead.ID {
		t.Fatalf("orphans = %+v, want only the record past 24 hours", orphans)
	}
}

func TestTwoEntriesProtectEachOther(t *testing.T) {
	a := listed("c1", time.Minute, Protection{Generation: "1", PnpmMajor: "9", Images: []ProtectedImage{{Lineage: LineageRunnerImage, Ref: "x", ImageID: "sha256:aa", OSKey: "noble"}}})
	b := listed("c1", time.Minute, Protection{Generation: "2", PnpmMajor: "10", Images: []ProtectedImage{{Lineage: LineageRunnerImage, Ref: "y", ImageID: "sha256:bb", OSKey: "resolute"}}})
	b.ConfigKey = "other"
	set := MergeProtection([]ListedProtection{a, b}, []string{"c1"}, t0)
	vol := func(kind spec.CacheKind, kv ...string) map[string]string {
		l := map[string]string{spec.LabelCacheKind: string(kind)}
		for i := 0; i < len(kv); i += 2 {
			l[kv[i]] = kv[i+1]
		}
		return l
	}
	protected := []map[string]string{
		vol(spec.CacheKindToolcache, spec.LabelGeneration, "1", spec.LabelOSRelease, "noble"),
		vol(spec.CacheKindToolcache, spec.LabelGeneration, "2", spec.LabelOSRelease, "resolute"),
		vol(spec.CacheKindPnpm, spec.LabelPnpmMajor, "10", spec.LabelOSRelease, "noble"),
		vol(spec.CacheKindExternals, spec.LabelImageDigest, "bb"),
		vol(spec.CacheKindToolcache, spec.LabelGeneration, "1"), // no OS key: cannot be superseded
		vol(spec.CacheKindDiagLogs),
	}
	for i, l := range protected {
		if !set.ProtectsVolume(l, time.Time{}) {
			t.Errorf("volume %d %v must be protected", i, l)
		}
	}
	superseded := []map[string]string{
		vol(spec.CacheKindToolcache, spec.LabelGeneration, "0", spec.LabelOSRelease, "noble"),
		vol(spec.CacheKindPnpm, spec.LabelPnpmMajor, "8", spec.LabelOSRelease, "noble"),
		vol(spec.CacheKindToolcache, spec.LabelGeneration, "1", spec.LabelOSRelease, "jammy"),
		vol(spec.CacheKindExternals, spec.LabelImageDigest, "cc"),
	}
	for i, l := range superseded {
		if set.ProtectsVolume(l, time.Time{}) {
			t.Errorf("volume %d %v must be superseded", i, l)
		}
	}
}

type sentinel string

func (s sentinel) Error() string { return string(s) }

const errSentinel = sentinel("broken")

// The second record is what v0.2.15 to v0.2.17 write, field for field, for an entry with
// a flavor whose image is not local.
func TestARunnerImageOfUnknownOSProtectsEveryOSOfItsEntry(t *testing.T) {
	known := listed("c1", time.Minute, Protection{Generation: "1", PnpmMajor: "9", Images: []ProtectedImage{{Lineage: LineageRunnerImage, Ref: "x", ImageID: "sha256:aa", OSKey: "noble"}}})
	older, err := ParseProtection(map[string]string{LabelProtection: `{"generation":"2","pnpm_major":"10","images":[` +
		`{"lineage":"dind_image","ref":"d","image_id":"sha256:dd"},{"lineage":"flavor:f","ref":"z"},` +
		`{"lineage":"runner_image","ref":"y","image_id":"sha256:bb","os_key":"noble"}]}`})
	if err != nil {
		t.Fatal(err)
	}
	set := MergeProtection([]ListedProtection{known, listed("c2", time.Minute, older)}, []string{"c1", "c2"}, t0)
	if set.Status != ProtectionOK {
		t.Fatalf("status = %q, want ok", set.Status)
	}
	for _, tt := range []struct {
		kind        spec.CacheKind
		label, salt string
		want        bool
	}{
		{spec.CacheKindToolcache, spec.LabelGeneration, "2", true},
		{spec.CacheKindToolcache, spec.LabelGeneration, "1", false},
		{spec.CacheKindPnpm, spec.LabelPnpmMajor, "10", true},
		{spec.CacheKindPnpm, spec.LabelPnpmMajor, "9", false},
	} {
		l := map[string]string{spec.LabelCacheKind: string(tt.kind), tt.label: tt.salt, spec.LabelOSRelease: "trixie"}
		if got := set.ProtectsVolume(l, time.Time{}); got != tt.want {
			t.Errorf("%s %s of an OS no record names: protected = %v, want %v", tt.kind, tt.salt, got, tt.want)
		}
	}

	// An unknown OS does not make an unreadable image acceptable.
	older.Incomplete = true
	if s := MergeProtection([]ListedProtection{known, listed("c2", time.Minute, older)}, []string{"c1", "c2"}, t0).Status; s != ProtectionIncomplete {
		t.Errorf("status with an incomplete record = %q", s)
	}

	// A DinD image has no OS key either, but mounts no cache.
	set = MergeProtection([]ListedProtection{listed("c1", time.Minute, Protection{Generation: "1", Images: []ProtectedImage{
		{Lineage: LineageRunnerImage, Ref: "x", ImageID: "sha256:aa", OSKey: "noble"}, {Lineage: LineageDindImage, Ref: "d"}}})}, nil, t0)
	if set.ProtectsVolume(map[string]string{spec.LabelCacheKind: string(spec.CacheKindToolcache), spec.LabelGeneration: "1", spec.LabelOSRelease: "trixie"}, time.Time{}) {
		t.Error("a DinD image must not protect a toolcache")
	}
}

func TestIsOwnedRejectsAllocationsAndOtherRoles(t *testing.T) {
	l := OwnedLabels("c1", RoleResult)
	if !IsOwned(l, "c1", RoleResult) || !IsOwned(l, "", RoleResult) {
		t.Fatal("own result must match")
	}
	if IsOwned(l, "c2", RoleResult) || IsOwned(l, "c1", RoleRoundStamp) {
		t.Fatal("another controller or role must not match")
	}
	l[spec.LabelInstanceName] = "runner-1"
	if IsOwned(l, "c1", RoleResult) {
		t.Fatal("anything with an instance name is an allocation")
	}
	if !strings.HasPrefix(FormatTime(t0), "2026-12-01T10:00:00") {
		t.Fatal("FormatTime must be RFC3339 UTC")
	}
}
