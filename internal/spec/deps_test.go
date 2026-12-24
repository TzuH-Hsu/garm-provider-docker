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
	base := CacheVolumeIdentity{RepoKey: "example-repo-0123", OSKey: "ubuntu-24.04"}
	untrusted := base
	untrusted.Tier = CacheTierUntrusted
	tests := []struct {
		name string
		id   CacheVolumeIdentity
		key  DepsKey
		want string
	}{
		{"trusted, repository scope", base, DepsKey{Generation: "1", RotateDays: 30, Epoch: 694},
			"garm-cache-deps-example-repo-0123-ubuntu-24.04-1-r30-e694"},
		{"untrusted tier", untrusted, DepsKey{Generation: "1", RotateDays: 7, Epoch: 2977},
			"garm-cache-deps-example-repo-0123-ubuntu-24.04-1-r7-e2977-u"},
		{"pool scope", base, DepsKey{Generation: "2", RotateDays: 0, Epoch: 0, PoolKey: "0a1b2c3d"},
			"garm-cache-deps-example-repo-0123-ubuntu-24.04-2-r0-e0-p0a1b2c3d"},
		{"pool scope, untrusted tier", untrusted, DepsKey{Generation: "1", RotateDays: 7, Epoch: 1, PoolKey: "0a1b2c3d"},
			"garm-cache-deps-example-repo-0123-ubuntu-24.04-1-r7-e1-p0a1b2c3d-u"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DepsVolumeName(tt.id, tt.key); got != tt.want {
				t.Fatalf("DepsVolumeName = %q, want %q", got, tt.want)
			}
		})
	}
}

// The longest name ADR-008 allows stays under the 255-byte limit: a full repokey, a
// 64-character OS key, a 32-character generation, a 3-digit rotation, a 5-digit epoch,
// a pool key, the untrusted suffix and a reconcile suffix.
func TestDepsVolumeNameLongestFits(t *testing.T) {
	repoKey := strings.Repeat("s", repoSlugMaxLen) + "-" + strings.Repeat("a", repoKeyHashLen)
	id := CacheVolumeIdentity{RepoKey: repoKey, OSKey: strings.Repeat("o", 64), Tier: CacheTierUntrusted}
	name := DepsVolumeName(id, DepsKey{Generation: strings.Repeat("g", 32), RotateDays: 365, Epoch: 99999, PoolKey: DepPoolKey("p")})
	name = AlternateCacheVolumeName(name, 1)
	if err := ValidateDerivedName("deps cache volume", name); err != nil {
		t.Fatalf("the longest deps volume name is rejected: %v", err)
	}
	if len(name) != 221 {
		t.Fatalf("the longest deps volume name is %d bytes, want the 221 ADR-008 computes", len(name))
	}
}

func TestDepPoolKey(t *testing.T) {
	k := DepPoolKey("4c2c0f0e-0d4a-4a52-9a0e-2f6c1f0b8f3a")
	if len(k) != 8 || strings.Trim(k, "0123456789abcdef") != "" {
		t.Fatalf("DepPoolKey = %q, want 8 lowercase hex characters", k)
	}
	if k == DepPoolKey("another-pool") {
		t.Fatal("two pools share a pool key")
	}
	if k != DepPoolKey("4c2c0f0e-0d4a-4a52-9a0e-2f6c1f0b8f3a") {
		t.Fatal("DepPoolKey is not deterministic")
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
	base := map[string]string{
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
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	untrusted := id
	untrusted.Tier = CacheTierUntrusted
	tests := []struct {
		name string
		id   CacheVolumeIdentity
		key  DepsKey
		want map[string]string
	}{
		{"trusted tier is always labelled", id, DepsKey{Generation: "1", RotateDays: 30, Epoch: 694},
			with(map[string]string{LabelCacheTier: "trusted"})},
		{"untrusted tier", untrusted, DepsKey{Generation: "1", RotateDays: 30, Epoch: 694},
			with(map[string]string{LabelCacheTier: "untrusted"})},
		{"pool scope", id, DepsKey{Generation: "1", RotateDays: 30, Epoch: 694, PoolKey: "0a1b2c3d"},
			with(map[string]string{LabelCacheTier: "trusted", LabelPoolKey: "0a1b2c3d"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.id.DepsLabels(tt.key, at)
			if len(got) != len(tt.want) {
				t.Fatalf("labels = %v, want %v", got, tt.want)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("label %s = %q, want %q", k, got[k], v)
				}
			}
			if _, ok := got[LabelInstanceName]; ok {
				t.Error("a deps volume must never carry instance-name")
			}
		})
	}
}

func depsFull(tier CacheTier, poolKey string) map[string]string {
	return CacheVolumeIdentity{ControllerID: "c", RepoKey: "rk", RepoURLDigest: "dg", OSKey: "os", Tier: tier}.
		DepsLabels(DepsKey{Generation: "1", RotateDays: 30, Epoch: 5, PoolKey: poolKey}, time.Unix(0, 0))
}

func TestDepsIdentityIsStrict(t *testing.T) {
	for _, k := range []string{LabelDepGeneration, LabelDepRotate, LabelDepEpoch, LabelCacheTier} {
		if !slices.Contains(cacheIdentityLabelKeys, k) {
			t.Errorf("%s is not an identity label", k)
		}
	}
	full := depsFull(CacheTierTrusted, "")
	if err := ValidateCacheVolumeKind(full); err != nil {
		t.Fatalf("a full deps label set fails: %v", err)
	}
	for _, k := range []string{LabelRepo, LabelRepoURLDigest, LabelOSRelease, LabelCacheTier, LabelDepGeneration, LabelDepRotate, LabelDepEpoch} {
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

// A deps create adopts only a volume of its own tier and scope. The label filter
// matches only the labels the create sets, so these checks are what keeps a
// repository-scoped create off a pool-scoped volume.
func TestDepsAdoptionKeepsTierAndScope(t *testing.T) {
	tests := []struct {
		name    string
		got     map[string]string
		want    map[string]string
		adopted bool
	}{
		{"same", depsFull(CacheTierTrusted, ""), depsFull(CacheTierTrusted, ""), true},
		{"trusted create, untrusted volume", depsFull(CacheTierUntrusted, ""), depsFull(CacheTierTrusted, ""), false},
		{"untrusted create, trusted volume", depsFull(CacheTierTrusted, ""), depsFull(CacheTierUntrusted, ""), false},
		{"repository create, pool volume", depsFull(CacheTierTrusted, "0a1b2c3d"), depsFull(CacheTierTrusted, ""), false},
		{"pool create, repository volume", depsFull(CacheTierTrusted, ""), depsFull(CacheTierTrusted, "0a1b2c3d"), false},
		{"pool create, another pool", depsFull(CacheTierTrusted, "ffffffff"), depsFull(CacheTierTrusted, "0a1b2c3d"), false},
		{"pool create, same pool", depsFull(CacheTierTrusted, "0a1b2c3d"), depsFull(CacheTierTrusted, "0a1b2c3d"), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateAdoptedCacheVolume("v", tt.got, tt.want)
			if (err == nil) != tt.adopted {
				t.Fatalf("ValidateAdoptedCacheVolume = %v, want adopted %v", err, tt.adopted)
			}
		})
	}
}

// The images' dispatcher holds the trust gate, so only a runner that runs it may mount
// the cache. The pool's variable wins over the image's, as it does in Docker.
func TestRunsStockJobStartedHook(t *testing.T) {
	const stock = "ACTIONS_RUNNER_HOOK_JOB_STARTED=/opt/garm/hooks/job-started.sh"
	own := map[string]string{JobStartedHookEnv: "/opt/own/hook.sh"}
	tests := []struct {
		name     string
		imageEnv []string
		poolEnv  map[string]string
		want     bool
	}{
		{"stock image", []string{"PATH=/usr/bin", stock}, map[string]string{"FOO": "bar"}, true},
		{"image without a hook", []string{"PATH=/usr/bin"}, nil, false},
		{"image with another hook", []string{JobStartedHookEnv + "=/opt/own/hook.sh"}, nil, false},
		{"image with an empty hook", []string{JobStartedHookEnv + "="}, nil, false},
		{"image with a longer name only", []string{JobStartedHookEnv + "_X=" + JobStartedHookPath}, nil, false},
		{"last image value wins", []string{stock, JobStartedHookEnv + "=/opt/own/hook.sh"}, nil, false},
		{"pool replaces the hook", []string{stock}, own, false},
		{"pool empties the hook", []string{stock}, map[string]string{JobStartedHookEnv: ""}, false},
		{"pool names the stock hook", nil, map[string]string{JobStartedHookEnv: JobStartedHookPath}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RunsStockJobStartedHook(tt.imageEnv, tt.poolEnv); got != tt.want {
				t.Errorf("RunsStockJobStartedHook = %v, want %v", got, tt.want)
			}
		})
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
	gate := DepCacheGate{
		Tier:            CacheTierTrusted,
		Untrusted:       "fail",
		TrustedEvents:   []string{"push", "pull_request"},
		UntrustedActors: []string{"dependabot[bot]", "renovate[bot]"},
	}
	got := DepCacheEnv("/opt/dep-cache", []string{"go"}, gate)
	want := []string{
		"GARM_DEP_CACHE_DIR=/opt/dep-cache",
		"GARM_DEP_CACHE_TOOLS=go",
		"GARM_DEP_CACHE_TIER=trusted",
		"GARM_DEP_CACHE_UNTRUSTED=fail",
		"GARM_DEP_CACHE_TRUSTED_EVENTS=push pull_request",
		"GARM_DEP_CACHE_UNTRUSTED_ACTORS=dependabot[bot] renovate[bot]",
		"GOMODCACHE=/opt/dep-cache/go/mod",
		"GOCACHE=/opt/dep-cache/go/build",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("DepCacheEnv = %v, want %v", got, want)
	}
	untrusted := gate
	untrusted.Tier = CacheTierUntrusted
	if got := DepCacheEnv("/opt/dep-cache", []string{"go"}, untrusted); !slices.Contains(got, "GARM_DEP_CACHE_TIER=untrusted") {
		t.Fatalf("an untrusted-tier pool's env = %v, want the untrusted tier", got)
	}
	// An empty tier is the trusted tier, whose gate is the one that stops jobs.
	if got := DepCacheEnv("/opt/dep-cache", []string{"go"}, DepCacheGate{}); !slices.Contains(got, "GARM_DEP_CACHE_TIER=trusted") {
		t.Fatalf("an unset tier's env = %v, want the trusted tier", got)
	}
	if got := DepCacheEnv("", []string{"go"}, gate); got != nil {
		t.Fatalf("DepCacheEnv without a path = %v, want nothing", got)
	}
	if got := DepCacheEnv("/opt/dep-cache", nil, gate); got != nil {
		t.Fatalf("DepCacheEnv without tools = %v, want nothing", got)
	}
	// A tool this release does not implement sets no variable of its own.
	if got := DepCacheEnv("/opt/dep-cache", []string{"pip"}, gate); slices.ContainsFunc(got, func(e string) bool { return strings.HasPrefix(e, "PIP_") }) {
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
	l := CacheVolumeIdentity{}.DepsLabels(DepsKey{Generation: "1", RotateDays: 7, Epoch: 12}, time.Unix(0, 0))
	if _, err := strconv.Atoi(l[LabelDepRotate]); err != nil {
		t.Fatal(err)
	}
}
