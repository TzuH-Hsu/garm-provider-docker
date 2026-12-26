package provider

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudbase/garm-provider-common/params"
	"github.com/docker/docker/api/types/container"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

const depCacheTestImage = "ghcr.io/example/runner@sha256:deadbeef"

// stockHookEnv is the environment of a runner image that runs the stock job-started hook.
var stockHookEnv = []string{"PATH=/usr/bin", "ACTIONS_RUNNER_HOOK_JOB_STARTED=/opt/garm/hooks/job-started.sh"}

// newDepCacheProvider is newCacheProvider with [dep_cache] on for go at a 30-day
// rotation, host GC in act mode with a config path, a reaping PID 1, a capable runner
// image and a settable daemon clock.
func newDepCacheProvider(t *testing.T) (*Provider, *docker.FakeClient, *testClock) {
	t.Helper()
	p, fake := newCacheProvider(t, false)
	fake.ImageLabels[depCacheTestImage] = map[string]string{
		spec.LabelOSRelease:          testOSKey,
		spec.LabelDepCacheCapability: "1",
	}
	fake.ImageEnv[depCacheTestImage] = stockHookEnv
	fake.PresentImages[depCacheTestImage] = true
	dc := config.DefaultDepCache()
	dc.Enabled = true
	p.cfg.DepCache = dc
	p.cfg.HostGC = config.DefaultHostGC()
	p.cfg.HostGC.Mode = config.HostGCModeAct
	p.configPath = hostGCTestConfigPath
	clk := &testClock{t: hostGCT0}
	fake.Now = clk.now
	withReaperCheck(t, true, "docker-init")
	stubRoundStart(t)
	return p, fake, clk
}

// depBootstrap is a JIT bootstrap whose pool opts into the Go dependency cache, plus
// any extra extra_specs fields.
func depBootstrap(name, metadataURL, extra string) params.BootstrapInstance {
	b := cacheBootstrap(name, cacheRepoURL, metadataURL)
	b.ExtraSpecs = json.RawMessage(`{"dep_cache": ["go"]` + extra + `}`)
	return b
}

func runnerOf(t *testing.T, fake *docker.FakeClient, instance string) container.InspectResponse {
	t.Helper()
	c, err := fake.ContainerInspect(context.Background(), spec.RunnerContainerName(instance))
	if err != nil {
		t.Fatalf("inspect runner %s: %v", instance, err)
	}
	return c
}

func expectedDepsVolume(t *testing.T, p *Provider, clk *testClock, osKey string) string {
	t.Helper()
	return expectedTierDepsVolume(t, p, clk, osKey, spec.CacheTierTrusted, "")
}

// expectedTierDepsVolume is the deps volume of cacheRepoURL on a tier, with a pool key
// when poolKey is set.
func expectedTierDepsVolume(t *testing.T, p *Provider, clk *testClock, osKey string, tier spec.CacheTier, poolKey string) string {
	t.Helper()
	dc := p.cfg.DepCache
	rotate := dc.RotateDaysFor(tier.Untrusted())
	epoch, err := spec.DepEpoch(clk.now(), spec.RepoURLDigest(cacheRepoURL), rotate)
	if err != nil {
		t.Fatal(err)
	}
	id := spec.CacheVolumeIdentity{RepoKey: spec.RepoKey(cacheRepoURL), OSKey: osKey, Tier: tier}
	return spec.DepsVolumeName(id, spec.DepsKey{Generation: dc.Generation, RotateDays: rotate, Epoch: epoch, PoolKey: poolKey})
}

func TestCreateInstanceMountsTheGoDependencyCache(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, clk := newDepCacheProvider(t)

	if _, err := p.CreateInstance(context.Background(), depBootstrap("dep-job", srv.URL, "")); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}

	want := expectedDepsVolume(t, p, clk, testOSKey)
	got := cacheVolsByKind(t, fake, spec.CacheKindDeps)
	if !slices.Equal(got, []string{want}) {
		t.Fatalf("deps volumes = %v, want [%s]", got, want)
	}
	v, _ := volByName(t, fake, want)
	if v.Labels[spec.LabelDepRotate] != "30" || v.Labels[spec.LabelDepGeneration] != "1" || v.Labels[spec.LabelOSRelease] != testOSKey {
		t.Errorf("deps volume labels = %v", v.Labels)
	}
	if _, ok := v.Labels[spec.LabelInstanceName]; ok {
		t.Error("the deps volume carries an instance name")
	}

	c := runnerOf(t, fake, "dep-job")
	m, ok := mountAt(c, "/opt/dep-cache")
	if !ok || m.Name != want || !m.RW {
		t.Fatalf("dep cache mount = %+v (found %v), want %s read-write", m, ok, want)
	}
	if v.Labels[spec.LabelCacheTier] != "trusted" {
		t.Errorf("deps volume tier label = %q, want trusted", v.Labels[spec.LabelCacheTier])
	}
	if _, ok := v.Labels[spec.LabelPoolKey]; ok {
		t.Error("a repository-scoped deps volume carries a pool key")
	}
	for _, kv := range []string{
		"GARM_DEP_CACHE_DIR=/opt/dep-cache",
		"GARM_DEP_CACHE_TOOLS=go",
		"GARM_DEP_CACHE_TIER=trusted",
		"GARM_DEP_CACHE_UNTRUSTED=fail",
		"GARM_DEP_CACHE_TRUSTED_EVENTS=push schedule workflow_dispatch merge_group pull_request",
		"GARM_DEP_CACHE_UNTRUSTED_ACTORS=dependabot[bot] renovate[bot]",
		"GOMODCACHE=/opt/dep-cache/go/mod",
		"GOCACHE=/opt/dep-cache/go/build",
	} {
		if !envHas(c, kv) {
			t.Errorf("runner env lacks %s", kv)
		}
	}
}

// A pool cannot point the Go caches elsewhere: the provider's values win extra_env.
func TestDependencyCacheEnvWinsOverExtraEnv(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, _ := newDepCacheProvider(t)
	p.cfg.ExtraSpecs.AllowedEnv = []string{spec.GoModCacheEnv, spec.GoBuildCacheEnv}

	b := depBootstrap("dep-env", srv.URL, `, "extra_env": {"GOMODCACHE": "/elsewhere/mod", "GOCACHE": "/elsewhere/build"}`)
	if _, err := p.CreateInstance(context.Background(), b); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	c := runnerOf(t, fake, "dep-env")
	if !envHas(c, "GOMODCACHE=/opt/dep-cache/go/mod") || !envHas(c, "GOCACHE=/opt/dep-cache/go/build") {
		t.Fatalf("the provider's Go cache variables are missing: %v", c.Config.Env)
	}
	if envHasPrefix(c, "GOMODCACHE=/elsewhere") || envHasPrefix(c, "GOCACHE=/elsewhere") {
		t.Fatalf("extra_env redirected a Go cache: %v", c.Config.Env)
	}
}

// Without dep_cache the extra_env values pass as before: only an eligible allocation
// claims the names.
func TestExtraEnvGoCachesPassWithoutTheDependencyCache(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, _ := newDepCacheProvider(t)
	p.cfg.ExtraSpecs.AllowedEnv = []string{spec.GoModCacheEnv}

	b := cacheBootstrap("no-dep", cacheRepoURL, srv.URL)
	b.ExtraSpecs = json.RawMessage(`{"extra_env": {"GOMODCACHE": "/elsewhere/mod"}}`)
	if _, err := p.CreateInstance(context.Background(), b); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	c := runnerOf(t, fake, "no-dep")
	if !envHas(c, "GOMODCACHE=/elsewhere/mod") {
		t.Fatalf("extra_env GOMODCACHE was dropped without a dependency cache: %v", c.Config.Env)
	}
}

// Every ineligible create still succeeds, with no deps volume, no mount and no
// dependency cache variable.
func TestDependencyCacheIneligibleCreates(t *testing.T) {
	tests := []struct {
		name     string
		repoURL  string
		specs    string
		setup    func(t *testing.T, p *Provider, fake *docker.FakeClient)
		noPoolID bool
	}{
		{name: "not requested", specs: `{}`},
		{name: "empty request", specs: `{"dep_cache": []}`},
		{name: "ceiling off", setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) {
			p.cfg.DepCache.Enabled = false
		}},
		{name: "cache feature off", setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) {
			p.cfg.Cache.Enabled = false
		}},
		{name: "tool outside allowed_tools", specs: `{"dep_cache": ["go", "pip"]}`},
		{name: "organization pool without allow_org_shared", repoURL: "https://github.com/example-org"},
		{name: "organization pool with only the cache's allow_org_shared", repoURL: "https://github.com/example-org",
			setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) { p.cfg.Cache.AllowOrgShared = true }},
		{name: "organization pool with only the dependency cache's allow_org_shared", repoURL: "https://github.com/example-org",
			setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) { p.cfg.DepCache.AllowOrgShared = true }},
		{name: "pool scope without a pool ID", setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) {
			p.cfg.DepCache.Scope = config.DepCacheScopePool
		}, noPoolID: true},
		{name: "untrusted tier, host GC in log mode", specs: `{"dep_cache": ["go"], "cache_tier": "untrusted"}`,
			setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) {
				p.cfg.DepCache.RotateDays = 0
				p.cfg.HostGC.Mode = config.HostGCModeLog
			}},
		{name: "image without the capability label", setup: func(_ *testing.T, _ *Provider, fake *docker.FakeClient) {
			fake.ImageLabels[depCacheTestImage] = map[string]string{spec.LabelOSRelease: testOSKey}
		}},
		{name: "image with another capability value", setup: func(_ *testing.T, _ *Provider, fake *docker.FakeClient) {
			fake.ImageLabels[depCacheTestImage] = map[string]string{spec.LabelOSRelease: testOSKey, spec.LabelDepCacheCapability: "true"}
		}},
		// Without the stock dispatcher nothing gates the volume (ADR-008, Trust gate).
		{name: "pool sets its own job-started hook",
			specs: `{"dep_cache": ["go"], "extra_env": {"ACTIONS_RUNNER_HOOK_JOB_STARTED": "/opt/own/hook.sh"}}`,
			setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) {
				p.cfg.ExtraSpecs.AllowedEnv = []string{"ACTIONS_RUNNER_HOOK_JOB_STARTED"}
			}},
		{name: "pool empties the job-started hook",
			specs: `{"dep_cache": ["go"], "extra_env": {"ACTIONS_RUNNER_HOOK_JOB_STARTED": ""}}`,
			setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) {
				p.cfg.ExtraSpecs.AllowedEnv = []string{"ACTIONS_RUNNER_HOOK_JOB_STARTED"}
			}},
		{name: "image with its own job-started hook", setup: func(_ *testing.T, _ *Provider, fake *docker.FakeClient) {
			fake.ImageEnv[depCacheTestImage] = []string{"ACTIONS_RUNNER_HOOK_JOB_STARTED=/opt/own/hook.sh"}
		}},
		{name: "image without a job-started hook", setup: func(_ *testing.T, _ *Provider, fake *docker.FakeClient) {
			fake.ImageEnv[depCacheTestImage] = nil
		}},
		{name: "rotation on, host GC in log mode", setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) {
			p.cfg.HostGC.Mode = config.HostGCModeLog
		}},
		{name: "rotation on, no config path", setup: func(_ *testing.T, p *Provider, _ *docker.FakeClient) {
			p.configPath = ""
		}},
		{name: "rotation on, no reaping init", setup: func(t *testing.T, _ *Provider, _ *docker.FakeClient) {
			withReaperCheck(t, false, "garm")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newJITMetadataServer(t)
			defer srv.Close()
			p, fake, _ := newDepCacheProvider(t)
			if tt.setup != nil {
				tt.setup(t, p, fake)
			}
			repoURL := tt.repoURL
			if repoURL == "" {
				repoURL = cacheRepoURL
			}
			specs := tt.specs
			if specs == "" {
				specs = `{"dep_cache": ["go"]}`
			}
			b := cacheBootstrap("inel-job", repoURL, srv.URL)
			b.ExtraSpecs = json.RawMessage(specs)
			if tt.noPoolID {
				b.PoolID = ""
			}
			if _, err := p.CreateInstance(context.Background(), b); err != nil {
				t.Fatalf("an ineligible create failed: %v", err)
			}
			if got := cacheVolsByKind(t, fake, spec.CacheKindDeps); len(got) != 0 {
				t.Fatalf("deps volumes = %v, want none", got)
			}
			c := runnerOf(t, fake, "inel-job")
			if _, ok := mountAt(c, "/opt/dep-cache"); ok {
				t.Fatal("an ineligible runner mounts the dependency cache path")
			}
			for _, prefix := range []string{"GARM_DEP_CACHE_", "GOMODCACHE=", "GOCACHE="} {
				if envHasPrefix(c, prefix) {
					t.Errorf("an ineligible runner has %s* in its env", prefix)
				}
			}
		})
	}
}

// rotate_days = 0 needs no round: the cache never rotates, so a log-mode host without
// a reaping init gets a volume at epoch 0.
func TestDependencyCacheWithoutRotationNeedsNoRounds(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, _ := newDepCacheProvider(t)
	p.cfg.DepCache.RotateDays = 0
	p.cfg.HostGC.Mode = config.HostGCModeLog
	withReaperCheck(t, false, "garm")

	if _, err := p.CreateInstance(context.Background(), depBootstrap("dep-norot", srv.URL, "")); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	want := spec.DepsVolumeName(spec.CacheVolumeIdentity{RepoKey: spec.RepoKey(cacheRepoURL), OSKey: testOSKey}, spec.DepsKey{Generation: "1"})
	if got := cacheVolsByKind(t, fake, spec.CacheKindDeps); !slices.Equal(got, []string{want}) {
		t.Fatalf("deps volumes = %v, want [%s]", got, want)
	}
}

// Each OS release, rotation and epoch has its own volume; a second job of the same key
// reuses the first one's.
func TestDependencyCacheVolumeKeys(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, clk := newDepCacheProvider(t)
	fake.ImageLabels[resoluteImage] = map[string]string{spec.LabelOSRelease: "ubuntu-26.04", spec.LabelDepCacheCapability: "1"}
	fake.ImageEnv[resoluteImage] = stockHookEnv
	fake.PresentImages[resoluteImage] = true
	p.cfg.Flavors = map[string]config.Flavor{"resolute": {RunnerImage: resoluteImage}}

	create := func(name, extra string) {
		t.Helper()
		if _, err := p.CreateInstance(context.Background(), depBootstrap(name, srv.URL, extra)); err != nil {
			t.Fatalf("CreateInstance %s: %v", name, err)
		}
	}
	create("noble-a", "")
	create("noble-b", "")
	create("resolute-a", `, "flavor": "resolute"`)
	want := []string{expectedDepsVolume(t, p, clk, testOSKey), expectedDepsVolume(t, p, clk, "ubuntu-26.04")}

	p.cfg.DepCache.RotateDays = 7
	create("noble-r7", "")
	want = append(want, expectedDepsVolume(t, p, clk, testOSKey))

	p.cfg.DepCache.RotateDays = 30
	clk.advance(31 * 24 * time.Hour)
	create("noble-next", "")
	want = append(want, expectedDepsVolume(t, p, clk, testOSKey))

	got := cacheVolsByKind(t, fake, spec.CacheKindDeps)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("deps volumes = %v, want %v", got, want)
	}
	a, _ := mountAt(runnerOf(t, fake, "noble-a"), "/opt/dep-cache")
	b, _ := mountAt(runnerOf(t, fake, "noble-b"), "/opt/dep-cache")
	if a.Name == "" || a.Name != b.Name {
		t.Fatalf("two jobs of one key mount %q and %q, want one volume", a.Name, b.Name)
	}
}

// The epoch is the daemon's, read from the claim network: a boundary on the daemon's
// clock moves it whatever the provider host's clock says.
func TestDependencyCacheEpochFollowsTheDaemonClock(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, clk := newDepCacheProvider(t)
	digest := spec.RepoURLDigest(cacheRepoURL)
	e0, err := spec.DepEpoch(clk.now(), digest, 30)
	if err != nil {
		t.Fatal(err)
	}
	start, err := spec.DepEpochStart(e0+1, digest, 30)
	if err != nil {
		t.Fatal(err)
	}
	clk.advance(start.Sub(clk.now()))

	if _, err := p.CreateInstance(context.Background(), depBootstrap("dep-boundary", srv.URL, "")); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	got := cacheVolsByKind(t, fake, spec.CacheKindDeps)
	if len(got) != 1 || !strings.HasSuffix(got[0], "-e"+strconv.FormatInt(e0+1, 10)) {
		t.Fatalf("deps volumes = %v, want one at epoch %d", got, e0+1)
	}
}

// A deps volume removed between its ensure and the runner's pin fails the create
// closed, as the other caches do (ADR-003 post-pin revalidation).
func TestDependencyCacheEvictedBeforePinFailsClosed(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, _ := newDepCacheProvider(t)

	var once sync.Once
	fake.CreateHook = func() {
		vols := cacheVolsByKind(t, fake, spec.CacheKindDeps)
		if len(vols) == 0 {
			return
		}
		once.Do(func() {
			for _, v := range vols {
				_ = fake.VolumeRemove(context.Background(), v, true)
			}
		})
	}
	if _, err := p.CreateInstance(context.Background(), depBootstrap("dep-evict", srv.URL, "")); err == nil {
		t.Fatal("CreateInstance succeeded although its deps volume was removed before the pin")
	}
}

// A tag that moves after the provider checked the image for the trust gate must not
// give the volume to the image it points at now.
func TestDependencyCacheRunnerImageMovedFailsClosed(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, _ := newDepCacheProvider(t)
	fake.CreateHook = func() {
		if len(cacheVolsByKind(t, fake, spec.CacheKindDeps)) > 0 {
			fake.ImageIDs = map[string]string{depCacheTestImage: "sha256:moved"}
		}
	}

	fake.StartErr = errors.New("the unchecked runner was started")
	fake.StartErrContainerName = spec.RunnerContainerName("dep-moved")

	_, err := p.CreateInstance(context.Background(), depBootstrap("dep-moved", srv.URL, ""))

	if err == nil || !strings.Contains(err.Error(), "the runner image changed during the create") {
		t.Errorf("CreateInstance = %v, want it to refuse the moved image", err)
	}
	if _, err := fake.ContainerInspect(context.Background(), spec.RunnerContainerName("dep-moved")); err == nil {
		t.Error("the runner of the moved image is still there")
	}
}

// An untrusted-tier pool gets its own deps volume, at the untrusted rotation, and an
// ungated environment; its toolcache and pnpm store are its own as well.
func TestUntrustedTierGetsItsOwnCaches(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, clk := newDepCacheProvider(t)

	if _, err := p.CreateInstance(context.Background(), depBootstrap("trusted-job", srv.URL, "")); err != nil {
		t.Fatalf("CreateInstance trusted: %v", err)
	}
	if _, err := p.CreateInstance(context.Background(), depBootstrap("untrusted-job", srv.URL, `, "cache_tier": "untrusted"`)); err != nil {
		t.Fatalf("CreateInstance untrusted: %v", err)
	}

	wantTrusted := expectedDepsVolume(t, p, clk, testOSKey)
	wantUntrusted := expectedTierDepsVolume(t, p, clk, testOSKey, spec.CacheTierUntrusted, "")
	if !strings.HasSuffix(wantUntrusted, "-r7-e"+strconv.FormatInt(mustEpoch(t, clk, 7), 10)+"-u") {
		t.Fatalf("untrusted deps volume %s does not carry the 7-day rotation and the tier suffix", wantUntrusted)
	}
	got := cacheVolsByKind(t, fake, spec.CacheKindDeps)
	slices.Sort(got)
	want := []string{wantTrusted, wantUntrusted}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("deps volumes = %v, want %v", got, want)
	}

	tr, un := runnerOf(t, fake, "trusted-job"), runnerOf(t, fake, "untrusted-job")
	if m, _ := mountAt(un, "/opt/dep-cache"); m.Name != wantUntrusted {
		t.Fatalf("untrusted runner mounts %q, want %s", m.Name, wantUntrusted)
	}
	if !envHas(un, "GARM_DEP_CACHE_TIER=untrusted") || !envHas(tr, "GARM_DEP_CACHE_TIER=trusted") {
		t.Fatal("the tier variable does not follow the pool's tier")
	}
	tcT, _ := mountAt(tr, p.cfg.Cache.ToolcachePath)
	tcU, _ := mountAt(un, p.cfg.Cache.ToolcachePath)
	if tcT.Name == "" || tcU.Name == "" || tcT.Name == tcU.Name {
		t.Fatalf("toolcache volumes %q and %q, want one per tier", tcT.Name, tcU.Name)
	}
	if tcU.Name != tcT.Name+"-u" {
		t.Fatalf("untrusted toolcache %q, want %q", tcU.Name, tcT.Name+"-u")
	}
	if v, _ := volByName(t, fake, tcU.Name); v.Labels[spec.LabelCacheTier] != "untrusted" {
		t.Fatalf("untrusted toolcache labels = %v", v.Labels)
	}
	if v, _ := volByName(t, fake, tcT.Name); v.Labels[spec.LabelCacheTier] != "" {
		t.Fatalf("trusted toolcache carries a tier label: %v", v.Labels)
	}
}

// A trusted-tier create never adopts an untrusted-tier toolcache, even when it is the
// only volume of the repository: it creates its own.
func TestTrustedTierNeverAdoptsAnUntrustedToolcache(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, _ := newDepCacheProvider(t)

	if _, err := p.CreateInstance(context.Background(), depBootstrap("untrusted-first", srv.URL, `, "cache_tier": "untrusted"`)); err != nil {
		t.Fatalf("CreateInstance untrusted: %v", err)
	}
	b := cacheBootstrap("trusted-second", cacheRepoURL, srv.URL)
	if _, err := p.CreateInstance(context.Background(), b); err != nil {
		t.Fatalf("CreateInstance trusted: %v", err)
	}
	un, _ := mountAt(runnerOf(t, fake, "untrusted-first"), p.cfg.Cache.ToolcachePath)
	tr, _ := mountAt(runnerOf(t, fake, "trusted-second"), p.cfg.Cache.ToolcachePath)
	if tr.Name == "" || tr.Name == un.Name {
		t.Fatalf("the trusted runner mounts %q, the untrusted one %q", tr.Name, un.Name)
	}
}

// With the pool scope each pool has its own deps volume.
func TestPoolScopedDependencyCache(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, clk := newDepCacheProvider(t)
	p.cfg.DepCache.Scope = config.DepCacheScopePool

	a := depBootstrap("pool-a", srv.URL, "")
	b := depBootstrap("pool-b", srv.URL, "")
	b.PoolID = "pool-other"
	for _, bs := range []params.BootstrapInstance{a, b} {
		if _, err := p.CreateInstance(context.Background(), bs); err != nil {
			t.Fatalf("CreateInstance %s: %v", bs.Name, err)
		}
	}
	want := []string{
		expectedTierDepsVolume(t, p, clk, testOSKey, spec.CacheTierTrusted, spec.DepPoolKey(a.PoolID)),
		expectedTierDepsVolume(t, p, clk, testOSKey, spec.CacheTierTrusted, spec.DepPoolKey(b.PoolID)),
	}
	got := cacheVolsByKind(t, fake, spec.CacheKindDeps)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("deps volumes = %v, want %v", got, want)
	}
	v, _ := volByName(t, fake, want[0])
	if v.Labels[spec.LabelPoolKey] == "" {
		t.Fatalf("a pool-scoped deps volume lacks its pool key: %v", v.Labels)
	}
}

// An organization pool gets a dependency cache only with both allow_org_shared
// switches.
func TestOrganizationDependencyCacheNeedsBothSwitches(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, _ := newDepCacheProvider(t)
	p.cfg.Cache.AllowOrgShared = true
	p.cfg.DepCache.AllowOrgShared = true

	b := cacheBootstrap("org-job", "https://github.com/example-org", srv.URL)
	b.ExtraSpecs = json.RawMessage(`{"dep_cache": ["go"]}`)
	if _, err := p.CreateInstance(context.Background(), b); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	if got := cacheVolsByKind(t, fake, spec.CacheKindDeps); len(got) != 1 {
		t.Fatalf("deps volumes = %v, want one", got)
	}
}

// The gate variable follows [dep_cache].untrusted on the trusted tier.
func TestDependencyCacheGateAllow(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake, _ := newDepCacheProvider(t)
	p.cfg.DepCache.Untrusted = config.DepCacheUntrustedAllow

	if _, err := p.CreateInstance(context.Background(), depBootstrap("allow-job", srv.URL, "")); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	if c := runnerOf(t, fake, "allow-job"); !envHas(c, "GARM_DEP_CACHE_UNTRUSTED=allow") {
		t.Fatalf("runner env lacks GARM_DEP_CACHE_UNTRUSTED=allow: %v", c.Config.Env)
	}
}

func mustEpoch(t *testing.T, clk *testClock, rotate int) int64 {
	t.Helper()
	e, err := spec.DepEpoch(clk.now(), spec.RepoURLDigest(cacheRepoURL), rotate)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestValidatePoolInfoReportsDepCache(t *testing.T) {
	p, _, _ := newDepCacheProvider(t)
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dep_cache": ["go"]}`); err != nil {
		t.Errorf("dep_cache go with the ceiling on = %v, want nil", err)
	}
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dep_cache": ["npm"]}`); err == nil || !strings.Contains(err.Error(), "fork pull requests") {
		t.Errorf("dep_cache npm = %v, want a rejection that states the trust gate", err)
	}
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dep_cache": ["go"], "cache_tier": "untrusted"}`); err != nil {
		t.Errorf("dep_cache go on the untrusted tier with act = %v, want nil", err)
	}
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"cache_tier": "public"}`); err == nil {
		t.Error("an unknown cache_tier was accepted")
	}
	p.cfg.HostGC.Mode = config.HostGCModeLog
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dep_cache": ["go"], "cache_tier": "untrusted"}`); err == nil {
		t.Error("dep_cache on the untrusted tier without act was accepted")
	}
	p.cfg.HostGC.Mode = config.HostGCModeAct
	p.cfg.DepCache.Enabled = false
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dep_cache": ["go"]}`); err == nil {
		t.Error("dep_cache with the ceiling off was accepted")
	}
}
