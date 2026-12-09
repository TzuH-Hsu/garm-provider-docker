package spec

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/mount"
)

const exampleRepoURL = "https://github.com/example-org/example-repo"

// day returns midnight UTC of the given day since the Unix epoch, plus h hours.
func day(d int64, h int) time.Time {
	return time.Unix(d*86400+int64(h)*3600, 0).UTC()
}

func TestDepsVolumeName(t *testing.T) {
	got := DepsVolumeName("example-repo-0123", "ubuntu-24.04", "1", 30, 694)
	want := "garm-cache-deps-example-repo-0123-ubuntu-24.04-1-r30-e694"
	if got != want {
		t.Fatalf("DepsVolumeName = %q, want %q", got, want)
	}
}

// The longest name ADR-008 allows stays under the 255-byte limit: a full repokey, a
// 64-character OS key, a 32-character generation, a 3-digit rotation, a 5-digit epoch
// and a reconcile suffix.
func TestDepsVolumeNameLongestFits(t *testing.T) {
	repoKey := strings.Repeat("s", repoSlugMaxLen) + "-" + strings.Repeat("a", repoKeyHashLen)
	name := DepsVolumeName(repoKey, strings.Repeat("o", 64), strings.Repeat("g", 32), 365, 99999)
	name = AlternateCacheVolumeName(name, 1)
	if err := ValidateDerivedName("deps cache volume", name); err != nil {
		t.Fatalf("the longest deps volume name is rejected: %v", err)
	}
	if len(name) != 209 {
		t.Fatalf("the longest deps volume name is %d bytes, want the 209 ADR-008 computes", len(name))
	}
}

func TestDepEpochRotationOff(t *testing.T) {
	digest := RepoURLDigest(exampleRepoURL)
	for _, at := range []time.Time{day(0, 0), day(20000, 5), day(30000, 23)} {
		e, err := DepEpoch(at, digest, 0)
		if err != nil || e != 0 {
			t.Fatalf("DepEpoch(%v, rotation off) = %d, %v; want 0", at, e, err)
		}
	}
}

func TestDepEpochUsesTheDigestOffset(t *testing.T) {
	// The first 8 hex characters are 0x0000000a = 10, so the offset is 10 mod 7 = 3.
	digest := "0000000a" + strings.Repeat("f", 56)
	tests := []struct {
		at   time.Time
		want int64
	}{
		{day(0, 0), 0},        // (0+3)/7
		{day(3, 23), 0},       // (3+3)/7
		{day(4, 0), 1},        // (4+3)/7: the boundary
		{day(10, 12), 1},      // (10+3)/7
		{day(11, 0), 2},       // (11+3)/7
		{day(20000, 0), 2857}, // (20000+3)/7
	}
	for _, tt := range tests {
		got, err := DepEpoch(tt.at, digest, 7)
		if err != nil {
			t.Fatalf("DepEpoch(%v): %v", tt.at, err)
		}
		if got != tt.want {
			t.Errorf("DepEpoch(%v) = %d, want %d", tt.at, got, tt.want)
		}
	}
}

// Repositories with different digests roll over on different days.
func TestDepEpochStaggersRepositories(t *testing.T) {
	a := strings.Repeat("0", 64)              // offset 0
	b := "00000001" + strings.Repeat("0", 56) // offset 1
	before, _ := DepEpoch(day(29, 12), a, 30)
	after, _ := DepEpoch(day(30, 0), a, 30)
	if before == after {
		t.Fatal("repository a did not roll over at day 30")
	}
	bBefore, _ := DepEpoch(day(28, 12), b, 30)
	bAfter, _ := DepEpoch(day(29, 0), b, 30)
	if bBefore == bAfter {
		t.Fatal("repository b did not roll over a day earlier than a")
	}
}

func TestDepEpochRejectsABadDigest(t *testing.T) {
	for _, d := range []string{"", "abc", "zzzzzzzz" + strings.Repeat("0", 56)} {
		if _, err := DepEpoch(day(1, 0), d, 30); err == nil {
			t.Errorf("DepEpoch accepted the digest %q", d)
		}
	}
}

func TestDepEpochStartIsTheBoundary(t *testing.T) {
	digest := RepoURLDigest(exampleRepoURL)
	for _, rotate := range []int{7, 30, 365} {
		at := day(20431, 7)
		e, err := DepEpoch(at, digest, rotate)
		if err != nil {
			t.Fatal(err)
		}
		start, err := DepEpochStart(e, digest, rotate)
		if err != nil {
			t.Fatal(err)
		}
		if start.After(at) {
			t.Fatalf("rotate %d: epoch %d starts at %v, after %v", rotate, e, start, at)
		}
		if got, _ := DepEpoch(start, digest, rotate); got != e {
			t.Fatalf("rotate %d: the start %v is in epoch %d, want %d", rotate, start, got, e)
		}
		if got, _ := DepEpoch(start.Add(-time.Second), digest, rotate); got != e-1 {
			t.Fatalf("rotate %d: a second before the start is in epoch %d, want %d", rotate, got, e-1)
		}
	}
	if _, err := DepEpochStart(1, digest, 0); err == nil {
		t.Fatal("DepEpochStart with rotation off has no boundary and must fail")
	}
}

func TestDepsLabels(t *testing.T) {
	id := CacheVolumeIdentity{ControllerID: "ctrl", RepoKey: "rk", RepoURLDigest: "dg", OSKey: "ubuntu-24.04"}
	at := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	got := id.DepsLabels("1", 30, 694, at)
	want := map[string]string{
		LabelManaged:       "true",
		LabelControllerID:  "ctrl",
		LabelCache:         "true",
		LabelCacheKind:     string(CacheKindDeps),
		LabelRepo:          "rk",
		LabelRepoURLDigest: "dg",
		LabelOSRelease:     "ubuntu-24.04",
		LabelLastUsed:      "2026-12-06T00:00:00Z",
		LabelDepGeneration: "1",
		LabelDepRotate:     "30",
		LabelDepEpoch:      "694",
	}
	if len(got) != len(want) {
		t.Fatalf("labels = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("label %s = %q, want %q", k, got[k], v)
		}
	}
	if _, ok := got[LabelInstanceName]; ok {
		t.Error("a deps volume must never carry instance-name")
	}
}

func TestDepsIdentityIsStrict(t *testing.T) {
	for _, k := range []string{LabelDepGeneration, LabelDepRotate, LabelDepEpoch} {
		if !slices.Contains(cacheIdentityLabelKeys, k) {
			t.Errorf("%s is not an identity label", k)
		}
	}
	full := CacheVolumeIdentity{ControllerID: "c", RepoKey: "rk", RepoURLDigest: "dg", OSKey: "os"}.
		DepsLabels("1", 30, 5, time.Unix(0, 0))
	if err := ValidateCacheVolumeKind(full); err != nil {
		t.Fatalf("a full deps label set fails: %v", err)
	}
	for _, k := range []string{LabelRepo, LabelRepoURLDigest, LabelOSRelease, LabelDepGeneration, LabelDepRotate, LabelDepEpoch} {
		cut := map[string]string{}
		for kk, v := range full {
			if kk != k {
				cut[kk] = v
			}
		}
		if err := ValidateCacheVolumeKind(cut); err == nil {
			t.Errorf("a deps volume without %s passes", k)
		}
	}
	other := map[string]string{}
	for k, v := range full {
		other[k] = v
	}
	other[LabelDepEpoch] = "6"
	if err := ValidateAdoptedCacheVolume("v", other, full); err == nil {
		t.Error("a volume of another epoch is adopted")
	}
}

func TestRunnerDepCacheCapable(t *testing.T) {
	tests := []struct {
		labels map[string]string
		want   bool
	}{
		{nil, false},
		{map[string]string{}, false},
		{map[string]string{LabelDepCacheCapability: "1"}, true},
		{map[string]string{LabelDepCacheCapability: "0"}, false},
		{map[string]string{LabelDepCacheCapability: "true"}, false},
		{map[string]string{LabelDepCacheCapability: " 1"}, false},
	}
	for _, tt := range tests {
		if got := RunnerDepCacheCapable(tt.labels); got != tt.want {
			t.Errorf("RunnerDepCacheCapable(%v) = %v, want %v", tt.labels, got, tt.want)
		}
	}
}

func TestDepCacheEnv(t *testing.T) {
	got := DepCacheEnv("/opt/dep-cache", []string{"go"})
	want := []string{
		"GARM_DEP_CACHE_DIR=/opt/dep-cache",
		"GARM_DEP_CACHE_TOOLS=go",
		"GOMODCACHE=/opt/dep-cache/go/mod",
		"GOCACHE=/opt/dep-cache/go/build",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("DepCacheEnv = %v, want %v", got, want)
	}
	if got := DepCacheEnv("", []string{"go"}); got != nil {
		t.Fatalf("DepCacheEnv without a path = %v, want nothing", got)
	}
	if got := DepCacheEnv("/opt/dep-cache", nil); got != nil {
		t.Fatalf("DepCacheEnv without tools = %v, want nothing", got)
	}
	// A tool this release does not implement sets no variable of its own.
	if got := DepCacheEnv("/opt/dep-cache", []string{"pip"}); slices.ContainsFunc(got, func(e string) bool { return strings.HasPrefix(e, "PIP_") }) {
		t.Fatalf("DepCacheEnv set a pip variable: %v", got)
	}
}

func TestBuildRunnerContainerMountsTheDepCache(t *testing.T) {
	_, host := BuildRunnerContainer(RunnerContainerSpec{
		Image: "img", DepCacheVolumeName: "garm-cache-deps-x", DepCacheMountPath: "/opt/dep-cache",
	})
	var found *mount.Mount
	for i := range host.Mounts {
		if host.Mounts[i].Source == "garm-cache-deps-x" {
			found = &host.Mounts[i]
		}
	}
	if found == nil {
		t.Fatalf("no deps mount in %v", host.Mounts)
	}
	if found.Target != "/opt/dep-cache" || found.ReadOnly || found.Type != mount.TypeVolume {
		t.Fatalf("deps mount = %+v, want a read-write volume at /opt/dep-cache", *found)
	}
	_, host = BuildRunnerContainer(RunnerContainerSpec{Image: "img", DepCacheVolumeName: "garm-cache-deps-x"})
	for _, m := range host.Mounts {
		if m.Source == "garm-cache-deps-x" {
			t.Fatal("a deps volume without a path is mounted")
		}
	}
}

func TestDepsVolumeIsWipeable(t *testing.T) {
	cfg, host, err := BuildVolumeWipeContainer(VolumeWipeContainerSpec{
		Image: "img", VolumeName: "garm-cache-deps-x", Kind: CacheKindDeps, TombstoneID: "abc", Timeout: time.Minute,
	})
	if err != nil {
		t.Fatalf("a deps volume cannot be wiped: %v", err)
	}
	if cfg.User != "0:0" || host.NetworkMode != "none" {
		t.Fatalf("wipe helper user %q network %q, want root and none", cfg.User, host.NetworkMode)
	}
	if !slices.Contains(cfg.Entrypoint, string(CacheKindDeps)) {
		t.Fatalf("the wipe helper does not get the kind: %v", cfg.Entrypoint)
	}
}

func TestDepsRotateLabelIsDecimal(t *testing.T) {
	l := CacheVolumeIdentity{}.DepsLabels("1", 7, 12, time.Unix(0, 0))
	if _, err := strconv.Atoi(l[LabelDepRotate]); err != nil {
		t.Fatal(err)
	}
}
