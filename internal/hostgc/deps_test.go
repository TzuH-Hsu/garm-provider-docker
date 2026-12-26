package hostgc

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// depDigest has offset 0 for any rotation, so epochs start at multiples of the
// rotation in days since the Unix epoch.
var depDigest = strings.Repeat("0", 64)

// depDay is midnight UTC of day d since the Unix epoch.
func depDay(d int64) time.Time { return time.Unix(d*86400, 0).UTC() }

// depsLabels is a trusted-tier deps volume's label set.
func depsLabels(gen string, rotate int, epoch int64, osKey string) map[string]string {
	return tierDepsLabels(spec.CacheTierTrusted, gen, rotate, epoch, osKey)
}

// tierDepsLabels is a deps volume's label set on a tier.
func tierDepsLabels(tier spec.CacheTier, gen string, rotate int, epoch int64, osKey string) map[string]string {
	id := spec.CacheVolumeIdentity{ControllerID: "c1", RepoKey: "example-repo-0123", RepoURLDigest: depDigest, OSKey: osKey, Tier: tier}
	return id.DepsLabels(spec.DepsKey{Generation: gen, RotateDays: rotate, Epoch: epoch}, time.Unix(0, 0))
}

// trusted and untrusted are tuples of the two tiers.
func trusted(gen string, rotate int) DepCacheTuple {
	return DepCacheTuple{Generation: gen, Tier: string(spec.CacheTierTrusted), RotateDays: rotate}
}

func untrusted(gen string, rotate int) DepCacheTuple {
	return DepCacheTuple{Generation: gen, Tier: string(spec.CacheTierUntrusted), RotateDays: rotate}
}

// depSet is a protection set from one OK record per tuple list, each with the noble OS
// key.
func depSet(records ...[]DepCacheTuple) ProtectionSet {
	var recs []ListedProtection
	for i, tuples := range records {
		p := Protection{Generation: "1", PnpmMajor: "9", Images: []ProtectedImage{{Lineage: LineageRunnerImage, Ref: "r", ImageID: "sha256:aa", OSKey: "noble"}}}
		p.DepCache = tuples
		recs = append(recs, ListedProtection{ControllerID: "c1", ConfigKey: strconv.Itoa(i), Created: t0, Protection: p})
	}
	return MergeProtection(recs, []string{"c1"}, t0)
}

func TestProtectsDepsVolume(t *testing.T) {
	set := depSet(
		[]DepCacheTuple{trusted("1", 30), untrusted("1", 7)},
		[]DepCacheTuple{trusted("2", 0), untrusted("2", 7)},
	)
	now := depDay(30*700 + 5) // epoch 700 of a 30-day rotation, epoch 3000 of a 7-day one
	tests := []struct {
		name   string
		labels map[string]string
		want   bool
	}{
		{"current epoch", depsLabels("1", 30, 700, "noble"), true},
		{"next epoch", depsLabels("1", 30, 701, "noble"), true},
		{"previous epoch", depsLabels("1", 30, 699, "noble"), false},
		{"two epochs ahead", depsLabels("1", 30, 702, "noble"), false},
		{"generation of no record", depsLabels("3", 30, 700, "noble"), false},
		{"rotation of no record", depsLabels("1", 7, 3000, "noble"), false},
		// Generation 2 is one record's and rotation 30 another's: a pair is never
		// assembled from two records.
		{"pair assembled from two records", depsLabels("2", 30, 700, "noble"), false},
		{"OS key of no record", depsLabels("1", 30, 700, "jammy"), false},
		{"rotation off, epoch 0", depsLabels("2", 0, 0, "noble"), true},
		{"rotation off, wrong generation", depsLabels("1", 0, 0, "noble"), false},
		{"untrusted tier, current epoch", tierDepsLabels(spec.CacheTierUntrusted, "1", 7, 3000, "noble"), true},
		{"untrusted tier, next epoch", tierDepsLabels(spec.CacheTierUntrusted, "2", 7, 3001, "noble"), true},
		{"untrusted tier, previous epoch", tierDepsLabels(spec.CacheTierUntrusted, "1", 7, 2999, "noble"), false},
		// The trusted tier's rotation is not the untrusted tier's: a tuple is never
		// assembled across tiers either.
		{"untrusted tier with the trusted rotation", tierDepsLabels(spec.CacheTierUntrusted, "1", 30, 700, "noble"), false},
		{"trusted tier with the untrusted rotation", depsLabels("1", 7, 3000, "noble"), false},
		{"untrusted tier, rotation off", tierDepsLabels(spec.CacheTierUntrusted, "2", 0, 0, "noble"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := set.ProtectsVolume(tt.labels, now); got != tt.want {
				t.Fatalf("ProtectsVolume = %v, want %v", got, tt.want)
			}
		})
	}
}

// A record with a runner image of unknown OS protects its own tuples' volumes of every
// OS, and nothing else: not another record's tuple, and no epoch that is over.
func TestARunnerImageOfUnknownOSProtectsItsDepsVolumesOfEveryOS(t *testing.T) {
	images := func(osKey string) []ProtectedImage {
		return []ProtectedImage{{Lineage: LineageRunnerImage, Ref: "r", OSKey: osKey}}
	}
	set := MergeProtection([]ListedProtection{
		{ControllerID: "c1", ConfigKey: "unknown", Created: t0, Protection: Protection{Generation: "1", PnpmMajor: "9", Images: images(""), DepCache: []DepCacheTuple{trusted("1", 30), untrusted("1", 7), trusted("3", 0)}}},
		{ControllerID: "c1", ConfigKey: "known", Created: t0, Protection: Protection{Generation: "1", PnpmMajor: "9", Images: images("noble"), DepCache: []DepCacheTuple{trusted("2", 30)}}},
	}, []string{"c1"}, t0)
	now := depDay(30*700 + 5)
	for _, tt := range []struct {
		name   string
		labels map[string]string
		want   bool
	}{
		{"current epoch", depsLabels("1", 30, 700, "trixie"), true},
		{"next epoch", depsLabels("1", 30, 701, "trixie"), true},
		{"previous epoch", depsLabels("1", 30, 699, "trixie"), false},
		{"generation of the record with a known OS", depsLabels("2", 30, 700, "trixie"), false},
		{"untrusted tier with the trusted rotation", tierDepsLabels(spec.CacheTierUntrusted, "1", 30, 700, "trixie"), false},
		{"untrusted tier, current epoch", tierDepsLabels(spec.CacheTierUntrusted, "1", 7, 3000, "trixie"), true},
		{"untrusted tier, previous epoch", tierDepsLabels(spec.CacheTierUntrusted, "1", 7, 2999, "trixie"), false},
		{"rotation off", depsLabels("3", 0, 0, "trixie"), true},
	} {
		if got := set.ProtectsVolume(tt.labels, now); got != tt.want {
			t.Errorf("%s: ProtectsVolume = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// A deps volume whose identity cannot be read counts as protected.
func TestUnreadableDepsVolumeIsProtected(t *testing.T) {
	set := depSet([]DepCacheTuple{trusted("1", 30)})
	now := depDay(30 * 700)
	for _, k := range []string{spec.LabelDepGeneration, spec.LabelDepRotate, spec.LabelDepEpoch, spec.LabelOSRelease, spec.LabelRepoURLDigest, spec.LabelCacheTier} {
		l := depsLabels("9", 30, 1, "jammy") // superseded on every count if readable
		delete(l, k)
		if !set.ProtectsVolume(l, now) {
			t.Errorf("a deps volume without %s is superseded", k)
		}
	}
	for k, v := range map[string]string{spec.LabelDepRotate: "x", spec.LabelDepEpoch: "-", spec.LabelRepoURLDigest: "zz", spec.LabelCacheTier: "public"} {
		l := depsLabels("1", 30, 1, "noble")
		l[k] = v
		if !set.ProtectsVolume(l, now) {
			t.Errorf("a deps volume with %s=%q is superseded", k, v)
		}
	}
}

// Without a record carrying a tuple, every deps volume is superseded: turning the
// ceiling off in every entry releases them all at once.
func TestDepsVolumesWithoutATupleAreSuperseded(t *testing.T) {
	p := Protection{Generation: "1", Images: []ProtectedImage{{ImageID: "sha256:aa", OSKey: "noble"}}}
	set := MergeProtection([]ListedProtection{{ControllerID: "c1", Created: t0, Protection: p}}, []string{"c1"}, t0)
	if set.ProtectsVolume(depsLabels("1", 30, 700, "noble"), depDay(30*700)) {
		t.Fatal("a deps volume is protected by a record without a dependency cache tuple")
	}
}

// A record without tuples keeps the payload and fingerprint of a release without the
// dependency cache, so turning the feature on is the only change that moves it. The
// tuples' order does not move it either.
func TestProtectionPayloadCarriesTheTuplesOnlyWhenSet(t *testing.T) {
	base := Protection{Generation: "1", PnpmMajor: "9"}
	if strings.Contains(base.Labels("c1", "k")[LabelProtection], "dep_cache") {
		t.Fatal("a record without tuples mentions dep_cache")
	}
	with := base
	with.DepCache = []DepCacheTuple{trusted("1", 30), untrusted("1", 7)}
	if with.Fingerprint() == base.Fingerprint() {
		t.Fatal("adding the tuples does not change the fingerprint")
	}
	swapped := base
	swapped.DepCache = []DepCacheTuple{untrusted("1", 7), trusted("1", 30)}
	if swapped.Fingerprint() != with.Fingerprint() {
		t.Fatal("the tuples' order changes the fingerprint")
	}
	got, err := ParseProtection(with.Labels("c1", "k"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.DepCache, with.DepCache) {
		t.Fatalf("parsed tuples = %v, want %v", got.DepCache, with.DepCache)
	}
}

func TestDepsVolumesAreReclaimableAndReleaseAtOnce(t *testing.T) {
	l := depsLabels("1", 30, 1, "noble")
	if !Reclaimable(l, "c1") {
		t.Fatal("a deps volume is not reclaimable")
	}
	if Reclaimable(l, "c2") {
		t.Fatal("another controller's deps volume is reclaimable")
	}
	if !ReleasesAtOnce(spec.CacheKindDeps) || !TombstoneReleasable(spec.CacheKindDeps, t0, t0, false) {
		t.Fatal("a deps tombstone is not released as soon as its helper is gone")
	}
	if TombstoneReleasable(spec.CacheKindDeps, t0, t0, true) {
		t.Fatal("a deps tombstone is released while its helper exists")
	}
}

// depVol is a trusted-tier deps volume as a round lists it.
func depVol(name, gen string, rotate int, epoch int64) CacheVolume {
	return CacheVolume{Name: name, Labels: depsLabels(gen, rotate, epoch, "noble"), CreatedAt: "c-" + name}
}

// untrustedDepVol is depVol on the untrusted tier.
func untrustedDepVol(name, gen string, rotate int, epoch int64) CacheVolume {
	return CacheVolume{Name: name, Labels: tierDepsLabels(spec.CacheTierUntrusted, gen, rotate, epoch, "noble"), CreatedAt: "c-" + name}
}

// poolDepVol is depVol with a pool key.
func poolDepVol(name, poolKey string, epoch int64) CacheVolume {
	v := depVol(name, "1", 30, epoch)
	v.Labels[spec.LabelPoolKey] = poolKey
	return v
}

func TestEvaluateDepBacklog(t *testing.T) {
	grace := time.Hour
	now := depDay(30*700 + 1) // epoch 700, one day in
	tests := []struct {
		name      string
		vols      []CacheVolume
		events    map[string]Record
		planned   map[string]bool
		wantKeys  int
		wantTotal int
		wantWorst string
	}{
		{name: "none"},
		{name: "current and next are not backlog", vols: []CacheVolume{depVol("cur", "1", 30, 700), depVol("next", "1", 30, 701)}},
		{name: "one period behind alone does not warn", vols: []CacheVolume{depVol("prev", "1", 30, 699)}},
		{name: "two periods behind warns", vols: []CacheVolume{depVol("old", "1", 30, 698)}, wantKeys: 1, wantTotal: 1, wantWorst: "old"},
		{name: "two unemptied of one key warn", vols: []CacheVolume{depVol("a", "1", 30, 699), depVol("b", "1", 30, 698)}, wantKeys: 1, wantTotal: 2, wantWorst: "b"},
		{name: "generations are separate keys", vols: []CacheVolume{depVol("a", "1", 30, 699), depVol("b", "2", 30, 699)}},
		{name: "a shell does not count", vols: []CacheVolume{depVol("old", "1", 30, 690)},
			events: map[string]Record{volumeKey("old", "c-old"): {Kind: KindVolumeReclaimed}}},
		{name: "a planned wipe does not count", vols: []CacheVolume{depVol("old", "1", 30, 690)}, planned: map[string]bool{"old": true}},
		{name: "rotation off is not counted here", vols: []CacheVolume{depVol("a", "1", 0, 0), depVol("b", "2", 0, 0)}},
		{name: "tiers are separate keys", vols: []CacheVolume{depVol("a", "1", 30, 699), untrustedDepVol("b", "1", 30, 699)}},
		{name: "pools are separate keys", vols: []CacheVolume{poolDepVol("a", "0a1b2c3d", 699), poolDepVol("b", "4e5f6a7b", 699)}},
		{name: "two unemptied of one pool warn", vols: []CacheVolume{poolDepVol("a", "0a1b2c3d", 699), poolDepVol("b", "0a1b2c3d", 698)}, wantKeys: 1, wantTotal: 2, wantWorst: "b"},
		{name: "worst across keys", vols: []CacheVolume{depVol("x", "1", 30, 695), depVol("y", "2", 30, 690)}, wantKeys: 2, wantTotal: 2, wantWorst: "y"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := EvaluateDepBacklog(tt.vols, tt.events, now, grace, tt.planned)
			if b.Keys != tt.wantKeys || b.Total != tt.wantTotal || b.WorstVolume != tt.wantWorst {
				t.Fatalf("backlog = %+v, want keys %d total %d worst %q", b, tt.wantKeys, tt.wantTotal, tt.wantWorst)
			}
		})
	}
}

// Grace runs from the start of the epoch that replaced the volume, so the volume the
// latest rollover superseded is not counted until its grace has passed.
func TestDepBacklogWaitsForTheGrace(t *testing.T) {
	vols := []CacheVolume{depVol("a", "1", 30, 699), depVol("b", "1", 30, 698)}
	start := depDay(30 * 700)
	if b := EvaluateDepBacklog(vols, nil, start.Add(30*time.Minute), time.Hour, nil); b.Total != 1 {
		t.Fatalf("within the grace of epoch 699's replacement, backlog = %+v, want only epoch 698 counted", b)
	}
	if b := EvaluateDepBacklog(vols, nil, start.Add(time.Hour), time.Hour, nil); b.Keys != 1 || b.Total != 2 {
		t.Fatalf("after the grace, backlog = %+v, want both", b)
	}
}
