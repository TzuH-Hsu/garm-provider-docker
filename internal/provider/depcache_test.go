package provider

import (
	"context"
	"encoding/json"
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
	fake.PresentImages[depCacheTestImage] = true
	p.cfg.DepCache = config.DepCache{
		Enabled: true, AllowedTools: []string{config.DepToolGo},
		Path: "/opt/dep-cache", Generation: "1", RotateDays: 30,
	}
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
	dc := p.cfg.DepCache
	epoch, err := spec.DepEpoch(clk.now(), spec.RepoURLDigest(cacheRepoURL), dc.RotateDays)
	if err != nil {
		t.Fatal(err)
	}
	return spec.DepsVolumeName(spec.RepoKey(cacheRepoURL), osKey, dc.Generation, dc.RotateDays, epoch)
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
	for _, kv := range []string{
		"GARM_DEP_CACHE_DIR=/opt/dep-cache",
		"GARM_DEP_CACHE_TOOLS=go",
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
		name    string
		repoURL string
		specs   string
		setup   func(t *testing.T, p *Provider, fake *docker.FakeClient)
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
		{name: "image without the capability label", setup: func(_ *testing.T, _ *Provider, fake *docker.FakeClient) {
			fake.ImageLabels[depCacheTestImage] = map[string]string{spec.LabelOSRelease: testOSKey}
		}},
		{name: "image with another capability value", setup: func(_ *testing.T, _ *Provider, fake *docker.FakeClient) {
			fake.ImageLabels[depCacheTestImage] = map[string]string{spec.LabelOSRelease: testOSKey, spec.LabelDepCacheCapability: "true"}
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
	want := spec.DepsVolumeName(spec.RepoKey(cacheRepoURL), testOSKey, "1", 0, 0)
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

func TestValidatePoolInfoReportsDepCache(t *testing.T) {
	p, _, _ := newDepCacheProvider(t)
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dep_cache": ["go"]}`); err != nil {
		t.Errorf("dep_cache go with the ceiling on = %v, want nil", err)
	}
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dep_cache": ["npm"]}`); err == nil || !strings.Contains(err.Error(), "fork pull requests") {
		t.Errorf("dep_cache npm = %v, want a rejection that states the trust requirement", err)
	}
	p.cfg.DepCache.Enabled = false
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dep_cache": ["go"]}`); err == nil {
		t.Error("dep_cache with the ceiling off was accepted")
	}
}
