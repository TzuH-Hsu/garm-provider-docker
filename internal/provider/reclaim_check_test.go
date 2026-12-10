package provider

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
)

// plantTombstone creates p's tombstone for volume and returns its ID.
func plantTombstone(t *testing.T, p *Provider, volume string, kind spec.CacheKind) string {
	t.Helper()
	labels := hostgc.TombstoneLabels(p.controllerID, volume, "x", kind)
	cfg, hostCfg := spec.BuildStampContainer(p.cfg.RunnerImage, labels)
	resp, err := p.cli.ContainerCreate(context.Background(), cfg, hostCfg, nil, nil, hostgc.TombstoneName(volume))
	if err != nil {
		t.Fatal(err)
	}
	return resp.ID
}

func TestCheckMountedTombstone(t *testing.T) {
	ctx := context.Background()
	const vol = "garm-toolcache-v"

	t.Run("no tombstone passes", func(t *testing.T) {
		p, _ := newTestProvider(t)
		if err := p.checkMountedTombstone(ctx, vol, spec.CacheKindToolcache, ""); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a tombstone fails closed, naming the volume and its age", func(t *testing.T) {
		p, _ := newTestProvider(t)
		plantTombstone(t, p, vol, spec.CacheKindToolcache)
		err := p.checkMountedTombstone(ctx, vol, spec.CacheKindToolcache, "")
		if err == nil || !strings.Contains(err.Error(), vol) || !strings.Contains(err.Error(), "ago") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("the tombstone of the alternate name is its own", func(t *testing.T) {
		p, _ := newTestProvider(t)
		plantTombstone(t, p, vol, spec.CacheKindToolcache)
		if err := p.checkMountedTombstone(ctx, vol+"-x", spec.CacheKindToolcache, ""); err != nil {
			t.Fatalf("the -x alternate has no tombstone: %v", err)
		}
	})
	t.Run("a seed that printed the wipe's ID passes an externals tombstone", func(t *testing.T) {
		p, _ := newTestProvider(t)
		id := plantTombstone(t, p, vol, spec.CacheKindExternals)
		if err := p.checkMountedTombstone(ctx, vol, spec.CacheKindExternals, id); err != nil {
			t.Fatal(err)
		}
		if err := p.checkMountedTombstone(ctx, vol, spec.CacheKindExternals, "fake-other"); err == nil {
			t.Fatal("another wipe's ID must not pass")
		}
		if err := p.checkMountedTombstone(ctx, vol, spec.CacheKindToolcache, id); err == nil {
			t.Fatal("a wipe ID only ever clears an externals volume")
		}
	})
	t.Run("a container that only has the name is ignored", func(t *testing.T) {
		p, fake := newTestProvider(t)
		if _, err := fake.ContainerCreate(ctx, &container.Config{Image: "x", Labels: map[string]string{"app": "other"}}, &container.HostConfig{}, nil, nil, hostgc.TombstoneName(vol)); err != nil {
			t.Fatal(err)
		}
		if err := p.checkMountedTombstone(ctx, vol, spec.CacheKindToolcache, ""); err != nil {
			t.Fatalf("a foreign container must not block: %v", err)
		}
	})
	t.Run("an inspect error fails closed", func(t *testing.T) {
		p, fake := newTestProvider(t)
		fake.InspectErr = errors.New("daemon busy")
		if err := p.checkMountedTombstone(ctx, vol, spec.CacheKindToolcache, ""); err == nil {
			t.Fatal("want a fail-closed error")
		}
	})
}

func TestCheckSeedTombstone(t *testing.T) {
	ctx := context.Background()
	const vol = "garm-externals-v"
	p, fake := newTestProvider(t)
	plantTombstone(t, p, vol, spec.CacheKindExternals)
	if err := p.checkSeedTombstone(ctx, vol); err != nil {
		t.Fatalf("a tombstone whose helper is gone must not block the seed: %v", err)
	}
	if _, err := fake.ContainerCreate(ctx, &container.Config{Image: "x"}, &container.HostConfig{}, nil, nil, hostgc.WipeHelperName(vol)); err != nil {
		t.Fatal(err)
	}
	if err := p.checkSeedTombstone(ctx, vol); err == nil || !strings.Contains(err.Error(), hostgc.WipeHelperName(vol)) {
		t.Fatalf("err = %v, want the running wipe named", err)
	}
}

// refClient records the reference of every ContainerRemove and fails the
// ContainerInspect of the names in inspectErr, over the fake daemon.
type refClient struct {
	*docker.FakeClient
	removed    []string
	inspectErr map[string]error
}

func (c *refClient) ContainerRemove(ctx context.Context, ref string, o container.RemoveOptions) error {
	c.removed = append(c.removed, ref)
	return c.FakeClient.ContainerRemove(ctx, ref, o)
}

func (c *refClient) ContainerInspect(ctx context.Context, ref string) (container.InspectResponse, error) {
	if err := c.inspectErr[ref]; err != nil {
		return container.InspectResponse{}, err
	}
	return c.FakeClient.ContainerInspect(ctx, ref)
}

const tombVol = "garm-toolcache-v"

// expiryProvider is a provider over a refClient whose daemon clock the test moves,
// with a tombstone of kind planted at that clock's start. It returns the tombstone's
// ID.
func expiryProvider(t *testing.T, kind spec.CacheKind) (*Provider, *refClient, *time.Time, string) {
	t.Helper()
	p, fake := newTestProvider(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	fake.Now = func() time.Time { return now }
	rc := &refClient{FakeClient: fake, inspectErr: map[string]error{}}
	p.cli = rc
	id := plantTombstone(t, p, tombVol, kind)
	return p, rc, &now, id
}

func TestExpiredTombstoneWithoutHelperPassesAndIsRemovedByID(t *testing.T) {
	for _, kind := range []spec.CacheKind{spec.CacheKindToolcache, spec.CacheKindExternals, "unknown"} {
		t.Run(string(kind), func(t *testing.T) {
			p, fake, now, id := expiryProvider(t, kind)
			logs := captureLogs(t)
			*now = now.Add(timing.TombstoneHold)
			if err := p.checkMountedTombstone(context.Background(), tombVol, kind, ""); err != nil {
				t.Fatalf("an expired tombstone must not block: %v", err)
			}
			if _, err := fake.ContainerInspect(context.Background(), id); err == nil {
				t.Fatal("the expired tombstone must be removed")
			}
			if !slices.Equal(fake.removed, []string{id}) {
				t.Fatalf("removed refs = %v, want only the tombstone's ID %s", fake.removed, id)
			}
			if len(fake.KeptVolumes) != 0 {
				t.Fatalf("tombstone removed without its anonymous volumes: %v", fake.KeptVolumes)
			}
			if strings.Count(logs.String(), "expired reclaim tombstone ignored") != 1 {
				t.Fatalf("want one expiry warning, logs:\n%s", logs.String())
			}
		})
	}
}

func TestExpiredTombstoneStillBlocksWhileItsWipeHelperExists(t *testing.T) {
	p, fake, now, id := expiryProvider(t, spec.CacheKindToolcache)
	if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: "x"}, &container.HostConfig{}, nil, nil, hostgc.WipeHelperName(tombVol)); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * timing.TombstoneHold)
	if err := p.checkMountedTombstone(context.Background(), tombVol, spec.CacheKindToolcache, ""); err == nil {
		t.Fatal("a tombstone whose wipe helper exists must block, however old")
	}
	if _, err := fake.ContainerInspect(context.Background(), id); err != nil {
		t.Fatal("a blocking tombstone must stay")
	}
}

func TestTombstoneInsideItsHoldBlocks(t *testing.T) {
	p, fake, now, id := expiryProvider(t, spec.CacheKindToolcache)
	*now = now.Add(timing.TombstoneHold - time.Second)
	if err := p.checkMountedTombstone(context.Background(), tombVol, spec.CacheKindToolcache, ""); err == nil {
		t.Fatal("a tombstone inside its hold must block")
	}
	if _, err := fake.ContainerInspect(context.Background(), id); err != nil {
		t.Fatal("a blocking tombstone must stay")
	}
}

func TestTombstoneExpiryFailsClosedWhenTheDaemonTimeIsUnreadable(t *testing.T) {
	p, fake, now, _ := expiryProvider(t, spec.CacheKindToolcache)
	*now = now.Add(2 * timing.TombstoneHold)
	fake.InfoErr = errors.New("daemon busy")
	if err := p.checkMountedTombstone(context.Background(), tombVol, spec.CacheKindToolcache, ""); err == nil {
		t.Fatal("an unreadable daemon time must fail closed")
	}
}

func TestTombstoneExpiryFailsClosedWhenTheHelperCannotBeChecked(t *testing.T) {
	p, fake, now, _ := expiryProvider(t, spec.CacheKindToolcache)
	*now = now.Add(2 * timing.TombstoneHold)
	fake.inspectErr[hostgc.WipeHelperName(tombVol)] = errors.New("daemon busy")
	if err := p.checkMountedTombstone(context.Background(), tombVol, spec.CacheKindToolcache, ""); err == nil {
		t.Fatal("an unreadable wipe helper must fail closed")
	}
}

func TestCreateInstancePassesAnExpiredTombstoneItCannotRemove(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newCacheProvider(t, false)
	ctx := context.Background()
	now := time.Now().UTC()
	fake.Now = func() time.Time { return now }
	toolName := spec.ToolcacheVolumeName(spec.RepoKey(cacheRepoURL), testOSKey, "1")
	id := plantTombstone(t, p, toolName, spec.CacheKindToolcache)
	now = now.Add(timing.TombstoneHold)
	fake.RemoveErrFunc = func(name string) error {
		if name == hostgc.TombstoneName(toolName) {
			return errors.New("daemon busy")
		}
		return nil
	}

	if _, err := p.CreateInstance(ctx, cacheBootstrap("job-e", cacheRepoURL, srv.URL)); err != nil {
		t.Fatalf("a failed removal of an expired tombstone must not fail the create: %v", err)
	}
	if _, err := fake.ContainerInspect(ctx, id); err != nil {
		t.Fatal("the tombstone the daemon would not remove stays")
	}
}

// claimNetwork creates p's claim network for nonce at the fake's current time.
func claimNetwork(t *testing.T, p *Provider, fake *docker.FakeClient, nonce string) {
	t.Helper()
	labels := map[string]string{
		spec.LabelManaged: "true", spec.LabelControllerID: p.controllerID,
		spec.LabelResource: spec.ResourceJobNetwork, spec.LabelCreateNonce: nonce,
	}
	if _, err := fake.NetworkCreate(context.Background(), "garm-net-"+nonce, network.CreateOptions{Labels: labels}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckCreateWindow(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name    string
		took    time.Duration
		wantErr bool
	}{
		{"inside the window", timing.InflightCreateGrace - time.Second, false},
		{"at the window", timing.InflightCreateGrace, false},
		{"past the window", timing.InflightCreateGrace + time.Second, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := newTestProvider(t)
			clk := &testClock{t: hostGCT0}
			fake.Now = clk.now
			claimNetwork(t, p, fake, "n1")
			clk.advance(tt.took)
			err := p.checkCreateWindow(ctx, "n1")
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "runner_bootstrap_timeout") {
				t.Fatalf("err %q must name runner_bootstrap_timeout", err)
			}
		})
	}
	t.Run("no claim network fails closed", func(t *testing.T) {
		p, _ := newTestProvider(t)
		if err := p.checkCreateWindow(ctx, "missing"); err == nil {
			t.Fatal("want a fail-closed error")
		}
	})
	t.Run("an unreadable daemon time fails closed", func(t *testing.T) {
		p, fake := newTestProvider(t)
		claimNetwork(t, p, fake, "n1")
		fake.InfoErr = errors.New("daemon busy")
		if err := p.checkCreateWindow(ctx, "n1"); err == nil {
			t.Fatal("want a fail-closed error")
		}
	})
}

// stallAfterRunnerCreate stalls the daemon clock by d right after the runner's create
// returns, as a delayed create response or a stalled revalidation would: the runner's
// Created stays inside the window, and only the time of the post-pin check is late.
type stallAfterRunnerCreate struct {
	*docker.FakeClient
	runner string
	stall  func()
}

func (c *stallAfterRunnerCreate) ContainerCreate(ctx context.Context, cfg *container.Config, hostCfg *container.HostConfig, netCfg *network.NetworkingConfig, plat *ocispec.Platform, name string) (container.CreateResponse, error) {
	resp, err := c.FakeClient.ContainerCreate(ctx, cfg, hostCfg, netCfg, plat, name)
	if err == nil && name == c.runner && c.stall != nil {
		c.stall()
	}
	return resp, err
}

func TestCreateInstanceFailsClosedWhenThePostPinCheckRunsPastTheWindow(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newCacheProvider(t, false)
	ctx := context.Background()
	clk := &testClock{t: time.Now()}
	fake.Now = clk.now
	sc := &stallAfterRunnerCreate{FakeClient: fake, runner: spec.RunnerContainerName("job-d")}
	sc.stall = func() { clk.advance(timing.InflightCreateGrace + time.Minute) }
	p.cli = sc

	_, err := p.CreateInstance(ctx, cacheBootstrap("job-d", cacheRepoURL, srv.URL))
	if err == nil || !strings.Contains(err.Error(), "in-flight create deadline") {
		t.Fatalf("CreateInstance err = %v, want the window check to fail it closed", err)
	}
	if _, err := fake.ContainerInspect(ctx, spec.RunnerContainerName("job-d")); err == nil {
		t.Fatal("the runner must not be left behind")
	}
	sc.stall = nil
	if _, err := p.CreateInstance(ctx, cacheBootstrap("job-d", cacheRepoURL, srv.URL)); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestCreateInstanceFailsClosedOnATombstonedToolcache(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newCacheProvider(t, false)
	ctx := context.Background()
	toolName := spec.ToolcacheVolumeName(spec.RepoKey(cacheRepoURL), testOSKey, "1")
	id := plantTombstone(t, p, toolName, spec.CacheKindToolcache)

	_, err := p.CreateInstance(ctx, cacheBootstrap("job-t", cacheRepoURL, srv.URL))
	if err == nil || !strings.Contains(err.Error(), toolName) {
		t.Fatalf("CreateInstance err = %v, want a fail-closed error naming %s", err, toolName)
	}
	if _, err := fake.ContainerInspect(ctx, spec.RunnerContainerName("job-t")); err == nil {
		t.Fatal("the runner must not be left behind")
	}
	// Once the tombstone is released, GARM's retry goes through.
	if err := fake.ContainerRemove(ctx, id, container.RemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreateInstance(ctx, cacheBootstrap("job-t", cacheRepoURL, srv.URL)); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

// externalsVolume makes p's runner image present and returns its externals volume.
func externalsVolume(t *testing.T, p *Provider, fake *docker.FakeClient) string {
	t.Helper()
	fake.PresentImages[p.cfg.RunnerImage] = true
	insp, _, err := p.cli.ImageInspectWithRaw(context.Background(), p.cfg.RunnerImage)
	if err != nil {
		t.Fatal(err)
	}
	return spec.ExternalsVolumeName(strings.TrimPrefix(insp.ID, "sha256:"))
}

func TestCreateInstancePassesAnExternalsTombstoneItsSeedSawWiped(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newCacheProvider(t, false)
	ctx := context.Background()
	ext := externalsVolume(t, p, fake)
	id := plantTombstone(t, p, ext, spec.CacheKindExternals)
	seedOut := ""
	fake.HelperResultFunc = func(name string, _ []string) (int, string, bool) {
		if strings.HasPrefix(name, "garm-seed-") {
			return 0, seedOut, true
		}
		return 0, "", false
	}

	// A seed that printed no wipe ID ran before the wipe: the runner fails closed.
	if _, err := p.CreateInstance(ctx, cacheBootstrap("job-e", cacheRepoURL, srv.URL)); err == nil || !strings.Contains(err.Error(), ext) {
		t.Fatalf("CreateInstance err = %v, want a fail-closed error naming %s", err, ext)
	}
	// A seed that printed this wipe's ID ran after it.
	seedOut = "copied\n" + spec.SeedWipeIDPrefix + id + "\n"
	if _, err := p.CreateInstance(ctx, cacheBootstrap("job-e", cacheRepoURL, srv.URL)); err != nil {
		t.Fatalf("CreateInstance after the wipe: %v", err)
	}
}

func TestCreateInstanceSeedWaitsForARunningWipe(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newCacheProvider(t, false)
	ctx := context.Background()
	ext := externalsVolume(t, p, fake)
	plantTombstone(t, p, ext, spec.CacheKindExternals)
	if _, err := fake.ContainerCreate(ctx, &container.Config{Image: "x"}, &container.HostConfig{}, nil, nil, hostgc.WipeHelperName(ext)); err != nil {
		t.Fatal(err)
	}
	_, err := p.CreateInstance(ctx, cacheBootstrap("job-s", cacheRepoURL, srv.URL))
	if err == nil || !strings.Contains(err.Error(), hostgc.WipeHelperName(ext)) {
		t.Fatalf("CreateInstance err = %v, want the running wipe named", err)
	}
}

func TestCreateInstanceFailsClosedPastTheCreateWindowAndTheRetrySucceeds(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newCacheProvider(t, false)
	ctx := context.Background()
	clk := &testClock{t: time.Now()}
	fake.Now = clk.now
	slow := true
	// Every create of the first attempt stalls past the in-flight deadline, as a
	// paused daemon call would.
	fake.CreateHook = func() {
		if slow {
			clk.advance(timing.InflightCreateGrace)
		}
	}
	_, err := p.CreateInstance(ctx, cacheBootstrap("job-w", cacheRepoURL, srv.URL))
	if err == nil || !strings.Contains(err.Error(), "in-flight create deadline") {
		t.Fatalf("CreateInstance err = %v, want the window check to fail it closed", err)
	}
	if _, err := fake.ContainerInspect(ctx, spec.RunnerContainerName("job-w")); err == nil {
		t.Fatal("the runner must not be left behind")
	}
	slow = false
	if _, err := p.CreateInstance(ctx, cacheBootstrap("job-w", cacheRepoURL, srv.URL)); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestDiagPruneSkipsATombstonedVolume(t *testing.T) {
	p, fake := newThrottleProvider(t, 1)
	ctx := context.Background()
	refs, err := p.topo.ListDiagVolumes(ctx)
	if err != nil || len(refs) != 1 {
		t.Fatalf("diag volumes = %v, %v", refs, err)
	}
	plantTombstone(t, p, refs[0].Name, spec.CacheKindDiagLogs)
	ran := 0
	fake.HelperResultFunc = func(string, []string) (int, string, bool) { ran++; return 0, "", true }
	p.pruneDiagVolumes(ctx, throttleRunnerImage)
	if ran != 0 {
		t.Fatal("a prune helper must not run on a tombstoned volume")
	}
}
