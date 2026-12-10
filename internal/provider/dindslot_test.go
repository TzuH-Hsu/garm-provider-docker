package provider

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
)

const okSlotSummary = `garm-slot-summary {"mode":"scrub","engine":"27.3","attempts":0,"actions":"","images_before":100,"build_cache_before":5,"images_after":90,"build_cache_after":0,"free_bytes":1000,"low_free":0}`

// newSlotTestProvider is a privileged-sidecar provider with the DinD image cache on
// and two slots per pool.
func newSlotTestProvider(t *testing.T) (*Provider, *docker.FakeClient) {
	t.Helper()
	p, fake := newDindTestProvider(t)
	p.cfg.DindCache = config.DindCache{
		Enabled: true, SlotsPerPool: 2, MaxSizeGiB: 20, MinFreeGiB: 10, MaxIdleDays: 14,
		Retain: config.DindCacheRetainPulled, ScrubTimeoutSeconds: 300,
	}
	fake.PresentImages[p.cfg.DindImage] = true
	return p, fake
}

// helperScript records slot helper runs and answers them by name prefix.
type helperScript struct {
	mu    sync.Mutex
	runs  []string
	codes map[string][]int // per prefix, consumed in order; the last repeats
}

func (h *helperScript) install(fake *docker.FakeClient) {
	fake.HelperResultFunc = func(name string, _ []string) (int, string, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for prefix, codes := range h.codes {
			if !strings.HasPrefix(name, prefix) {
				continue
			}
			h.runs = append(h.runs, prefix)
			code := codes[0]
			if len(codes) > 1 {
				h.codes[prefix] = codes[1:]
			}
			return code, okSlotSummary, true
		}
		return 0, "", false
	}
}

func (h *helperScript) ran() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.runs...)
}

func slotRequestFor(p *Provider, optedIn bool) slotRequest {
	b := jitBootstrap("https://metadata.invalid/")
	return slotRequest{
		bootstrap:     b,
		identity:      spec.AllocationIdentity{ControllerID: p.controllerID, PoolID: b.PoolID, InstanceName: b.Name},
		nonce:         "n1",
		dindMode:      config.DindModePrivilegedSidecar,
		storageDriver: "overlay2",
		optedIn:       optedIn,
		began:         time.Now(),
	}
}

func slotVolumeFor(req slotRequest, n int) string {
	return spec.DindSlotVolumeName(spec.RepoKey(req.bootstrap.RepoURL), spec.DindPoolKey(req.bootstrap.PoolID, req.storageDriver, req.dindMode), n)
}

func containerExists(t *testing.T, fake *docker.FakeClient, name string) bool {
	t.Helper()
	_, err := fake.ContainerInspect(context.Background(), name)
	return err == nil
}

// ensureSlotVolumes creates the first n slot volumes of req's key, as a peer's create
// would have.
func ensureSlotVolumes(t *testing.T, p *Provider, req slotRequest, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, err := p.topo.EnsureCacheVolume(context.Background(), slotVolumeFor(req, i), p.slotIdentity(req, i).Labels(time.Now())); err != nil {
			t.Fatal(err)
		}
	}
}

func createdNamed(fake *docker.FakeClient, prefix string) []docker.CreatedContainer {
	var out []docker.CreatedContainer
	for _, c := range fake.Created {
		if strings.HasPrefix(c.Name, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func TestSlotEligibilityMatrix(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(p *Provider, r *slotRequest)
		want   string
	}{
		{name: "eligible", mutate: func(*Provider, *slotRequest) {}, want: ""},
		{name: "not opted in", mutate: func(_ *Provider, r *slotRequest) { r.optedIn = false }, want: slotReasonNotOptedIn},
		{name: "ceiling off", mutate: func(p *Provider, _ *slotRequest) { p.cfg.DindCache.Enabled = false }, want: slotReasonCeilingOff},
		{name: "sysbox-runc", mutate: func(_ *Provider, r *slotRequest) { r.dindMode = config.DindModeSysboxRunc }, want: slotReasonDindMode},
		{name: "org scope", mutate: func(_ *Provider, r *slotRequest) { r.bootstrap.RepoURL = "https://github.com/example-org" }, want: slotReasonEntityScope},
		{name: "enterprise scope", mutate: func(_ *Provider, r *slotRequest) {
			r.bootstrap.RepoURL = "https://github.com/enterprises/example"
		}, want: slotReasonEntityScope},
		{name: "no pool", mutate: func(_ *Provider, r *slotRequest) { r.bootstrap.PoolID = "" }, want: slotReasonNoPoolID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _ := newSlotTestProvider(t)
			req := slotRequestFor(p, true)
			tt.mutate(p, &req)
			if got := p.slotIneligibleReason(context.Background(), req); got != tt.want {
				t.Errorf("slotIneligibleReason = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPlanDindSlotLeasesAndScrubsTheFirstSlot(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	req := slotRequestFor(p, true)

	root := p.planDindSlot(context.Background(), req)
	if !root.isSlot() || root.index != 0 || root.volume != slotVolumeFor(req, 0) {
		t.Fatalf("root = %+v, want slot 0", root)
	}
	if root.summary == nil || root.summary.ImagesAfter != 90 {
		t.Errorf("summary = %+v, want the helper's", root.summary)
	}
	lease, err := fake.ContainerInspect(context.Background(), spec.DindSlotLeaseName(root.volume))
	if err != nil {
		t.Fatalf("lease missing: %v", err)
	}
	l := lease.Config.Labels
	if l[spec.LabelRole] != spec.RoleDindSlotLease || l[spec.LabelInstanceName] != req.identity.InstanceName || l[spec.LabelCreateNonce] != "n1" || l[spec.LabelDindSlot] != root.volume {
		t.Errorf("lease labels = %v", l)
	}
	if containerExists(t, fake, "garm-dind-scrub-n1") {
		t.Error("the scrub helper was not removed")
	}
	if containerExists(t, fake, spec.DindSlotPruneClaimName) {
		t.Error("the burst guard was not released")
	}
	helpers := createdNamed(fake, "garm-dind-scrub-")
	if len(helpers) != 1 {
		t.Fatalf("scrub helpers = %d, want 1", len(helpers))
	}
	h := helpers[0]
	if h.Labels[spec.LabelInstanceName] != req.identity.InstanceName || h.Labels[spec.LabelCreateNonce] != "n1" || h.NetworkMode != "none" {
		t.Errorf("scrub helper = %+v, want job-scoped labels and no network", h)
	}
	if !strings.Contains(strings.Join(h.Entrypoint, " "), "ALLOW_DELETE=1") {
		t.Error("the scrub ran without the burst guard although it was free")
	}
	// The helper and the guard are dind-image containers: each has an anonymous volume.
	if len(fake.KeptVolumes) != 0 {
		t.Errorf("removed without their anonymous volumes: %v", fake.KeptVolumes)
	}
}

func TestPlanDindSlotMovesToTheNextIndexOnA409(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	req := slotRequestFor(p, true)
	ensureSlotVolumes(t, p, req, 2)
	// Another allocation holds slot 0.
	if _, _, err := p.topo.CreateSlotLease(context.Background(), spec.DindSlotLeaseName(slotVolumeFor(req, 0)), "img", nil, slotVolumeFor(req, 0)); err != nil {
		t.Fatal(err)
	}
	root := p.planDindSlot(context.Background(), req)
	if !root.isSlot() || root.index != 1 {
		t.Fatalf("root = %+v, want slot 1", root)
	}
}

func TestPlanDindSlotFallsBackWhenEverySlotIsLeased(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	req := slotRequestFor(p, true)
	ensureSlotVolumes(t, p, req, 2)
	for n := 0; n < 2; n++ {
		if _, _, err := p.topo.CreateSlotLease(context.Background(), spec.DindSlotLeaseName(slotVolumeFor(req, n)), "img", nil, slotVolumeFor(req, n)); err != nil {
			t.Fatal(err)
		}
	}
	root := p.planDindSlot(context.Background(), req)
	if root.isSlot() || root.reason != slotReasonAllLeased {
		t.Errorf("root = %+v, want ephemeral %s", root, slotReasonAllLeased)
	}
}

func TestPlanDindSlotFallsBackWhenTheSlotHasAnotherReference(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}
	h.install(fake)
	req := slotRequestFor(p, true)
	ensureSlotVolumes(t, p, req, 1)
	vol := slotVolumeFor(req, 0)
	if _, err := fake.ContainerCreate(context.Background(), &container.Config{}, &container.HostConfig{
		Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: vol, Target: "/var/lib/docker"}},
	}, nil, nil, "out-of-band"); err != nil {
		t.Fatal(err)
	}
	root := p.planDindSlot(context.Background(), req)
	if root.isSlot() || root.reason != slotReasonReferenced {
		t.Fatalf("root = %+v, want ephemeral %s", root, slotReasonReferenced)
	}
	if containerExists(t, fake, spec.DindSlotLeaseName(vol)) {
		t.Error("the lease was kept after the reference check failed")
	}
	if len(h.ran()) != 0 {
		t.Error("a helper ran on a slot with another reference")
	}
}

func TestPlanDindSlotSkipsAQuarantinedSlot(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {spec.DindSlotExitQuarantined, 0}}}).install(fake)
	req := slotRequestFor(p, true)
	root := p.planDindSlot(context.Background(), req)
	if !root.isSlot() || root.index != 1 {
		t.Fatalf("root = %+v, want slot 1 after slot 0 was quarantined", root)
	}
	if containerExists(t, fake, spec.DindSlotLeaseName(slotVolumeFor(req, 0))) {
		t.Error("the quarantined slot's lease was kept")
	}
}

func TestPlanDindSlotFallsBackWhenEverySlotIsQuarantined(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {spec.DindSlotExitQuarantined}}}).install(fake)
	root := p.planDindSlot(context.Background(), slotRequestFor(p, true))
	if root.isSlot() || root.reason != slotReasonQuarantined {
		t.Errorf("root = %+v, want ephemeral %s", root, slotReasonQuarantined)
	}
}

func TestPlanDindSlotWipesAfterAFailedScrub(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-scrub-": {23}, "garm-dind-wipe-": {0}}}
	h.install(fake)
	root := p.planDindSlot(context.Background(), slotRequestFor(p, true))
	if !root.isSlot() || !strings.Contains(strings.Join(root.actions, ","), "scrub_failed_wiped") {
		t.Fatalf("root = %+v, want the wiped slot", root)
	}
	if got := strings.Join(h.ran(), ","); got != "garm-dind-scrub-,garm-dind-wipe-" {
		t.Errorf("helpers = %s", got)
	}
}

func TestPlanDindSlotFallsBackWhenScrubAndWipeFail(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {23}, "garm-dind-wipe-": {21}}}).install(fake)
	req := slotRequestFor(p, true)
	root := p.planDindSlot(context.Background(), req)
	if root.isSlot() || root.reason != slotReasonScrubFailed {
		t.Fatalf("root = %+v, want ephemeral %s", root, slotReasonScrubFailed)
	}
	if containerExists(t, fake, spec.DindSlotLeaseName(slotVolumeFor(req, 0))) {
		t.Error("the lease was kept after both helpers finished")
	}
}

func TestPlanDindSlotDeferredWipeFallsBack(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {spec.DindSlotExitDeleteDeferred}}}).install(fake)
	root := p.planDindSlot(context.Background(), slotRequestFor(p, true))
	if root.isSlot() || root.reason != slotReasonDeferred {
		t.Errorf("root = %+v, want ephemeral %s", root, slotReasonDeferred)
	}
}

func TestPlanDindSlotKeepsTheLeaseWhenAHelperCannotBeRemoved(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	fake.RemoveErrFunc = func(name string) error {
		if strings.HasPrefix(name, "garm-dind-scrub-") {
			return errors.New("device or resource busy")
		}
		return nil
	}
	req := slotRequestFor(p, true)
	root := p.planDindSlot(context.Background(), req)
	if root.isSlot() || root.reason != slotReasonHelperNotGone {
		t.Fatalf("root = %+v, want ephemeral %s", root, slotReasonHelperNotGone)
	}
	if !containerExists(t, fake, spec.DindSlotLeaseName(slotVolumeFor(req, 0))) {
		t.Error("the lease was released while the helper may still run a daemon on the slot")
	}
}

func TestScrubRunsWithoutDeletesWhileTheBurstGuardIsHeld(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	if !p.acquirePruneGuard(context.Background()).held() {
		t.Fatal("could not take the guard")
	}
	root := p.planDindSlot(context.Background(), slotRequestFor(p, true))
	if !root.isSlot() {
		t.Fatalf("root = %+v, want a slot", root)
	}
	helpers := createdNamed(fake, "garm-dind-scrub-")
	if len(helpers) != 1 || !strings.Contains(strings.Join(helpers[0].Entrypoint, " "), "ALLOW_DELETE=0") {
		t.Error("the scrub was allowed to delete without the burst guard")
	}
	if !containerExists(t, fake, spec.DindSlotPruneClaimName) {
		t.Error("another holder's guard was removed")
	}
}

func TestPruneGuardReapsOnlyAStaleGuard(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	labels := p.ownedHelperLabels(spec.RoleDindSlotPrune)
	labels[spec.LabelCreatedAt] = time.Now().Add(-2 * pruneGuardStaleAge).UTC().Format(time.RFC3339)
	cfg, host := spec.BuildStampContainer("img", labels)
	if _, err := fake.ContainerCreate(context.Background(), cfg, host, nil, nil, spec.DindSlotPruneClaimName); err != nil {
		t.Fatal(err)
	}
	g := p.acquirePruneGuard(context.Background())
	if !g.held() {
		t.Fatal("a stale guard was not reaped")
	}
	if p.acquirePruneGuard(context.Background()).held() {
		t.Error("a fresh guard was taken twice")
	}
	g.release(context.Background(), p)
	if containerExists(t, fake, spec.DindSlotPruneClaimName) {
		t.Error("release left the guard")
	}
	if len(fake.KeptVolumes) != 0 {
		t.Errorf("the reap or the release kept the guard's anonymous volume: %v", fake.KeptVolumes)
	}

	// A foreign container of that name is never removed.
	if _, err := fake.ContainerCreate(context.Background(), &container.Config{Labels: map[string]string{"x": "y"}}, &container.HostConfig{}, nil, nil, spec.DindSlotPruneClaimName); err != nil {
		t.Fatal(err)
	}
	if p.acquirePruneGuard(context.Background()).held() {
		t.Error("a foreign container of the guard's name was replaced")
	}
}

func TestSlotGCWipeReason(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	tests := []struct {
		name  string
		probe spec.DindSlotProbe
		idle  time.Duration
		want  string
	}{
		{"fresh", spec.DindSlotProbe{HasMarker: true, LastLease: now.Add(-day), Used: true}, 14 * day, ""},
		{"idle", spec.DindSlotProbe{HasMarker: true, LastLease: now.Add(-15 * day), Used: true}, 14 * day, slotGCReasonIdle},
		{"idle check off", spec.DindSlotProbe{HasMarker: true, LastLease: now.Add(-90 * day), Used: true}, 0, ""},
		{"quarantined", spec.DindSlotProbe{HasMarker: true, LastLease: now, Attempts: 2}, 14 * day, slotGCReasonQuarantined},
		{"data without marker", spec.DindSlotProbe{Used: true}, 14 * day, slotGCReasonNoMarker},
		{"empty", spec.DindSlotProbe{}, 14 * day, ""},
	}
	for _, tt := range tests {
		if got := slotGCWipeReason(tt.probe, now, tt.idle); got != tt.want {
			t.Errorf("%s: slotGCWipeReason = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// seedSlots creates n slot volumes of req's key and answers probes through their
// claims with probe(index).
func seedSlots(t *testing.T, p *Provider, fake *docker.FakeClient, req slotRequest, n int, probe func(int) string) {
	t.Helper()
	byVolume := map[string]int{}
	for i := 0; i < n; i++ {
		res, err := p.topo.EnsureCacheVolume(context.Background(), slotVolumeFor(req, i), p.slotIdentity(req, i).Labels(time.Now()))
		if err != nil {
			t.Fatal(err)
		}
		byVolume[res.Name] = i
	}
	fake.ExecOutputContainerFunc = func(_ context.Context, _ string, mounts []mount.Mount, cmd []string) (string, int, error) {
		if strings.Join(cmd, " ") != strings.Join(spec.DindSlotProbeCmd, " ") || len(mounts) != 1 {
			return "", 0, nil
		}
		return probe(byVolume[mounts[0].Source]), 0, nil
	}
}

func TestDindSlotGCWipesOnlyIdleSlotsAndIsThrottled(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}
	h.install(fake)
	req := slotRequestFor(p, true)
	old := time.Now().Add(-30 * 24 * time.Hour).Unix()
	seedSlots(t, p, fake, req, 2, func(i int) string {
		if i == 0 {
			return fmt.Sprintf("slot %d 0 100 used", old)
		}
		return fmt.Sprintf("slot %d 0 100 used", time.Now().Unix())
	})

	p.runDindSlotGC(context.Background())
	wipes := createdNamed(fake, "garm-dind-gcwipe-")
	if len(wipes) != 1 || wipes[0].Mounts[0].Source != slotVolumeFor(req, 0) {
		t.Fatalf("gc wipes = %+v, want one of the idle slot 0", wipes)
	}
	for n := 0; n < 2; n++ {
		if containerExists(t, fake, spec.DindSlotLeaseName(slotVolumeFor(req, n))) {
			t.Errorf("slot %d's claim was not released", n)
		}
	}
	p.runDindSlotGC(context.Background())
	if len(h.ran()) != 1 {
		t.Errorf("a throttled round wiped again: %v", h.ran())
	}
}

func TestDindSlotGCSkipsALeasedSlot(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}
	h.install(fake)
	req := slotRequestFor(p, true)
	seedSlots(t, p, fake, req, 1, func(int) string { return "slot 1 2 100 used" })
	if _, _, err := p.topo.CreateSlotLease(context.Background(), spec.DindSlotLeaseName(slotVolumeFor(req, 0)), "img", nil, slotVolumeFor(req, 0)); err != nil {
		t.Fatal(err)
	}
	p.runDindSlotGC(context.Background())
	if len(h.ran()) != 0 {
		t.Error("the GC wiped a leased slot")
	}
}

func TestWipeLargestIdleSlotPicksTheLargestOtherSlot(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}).install(fake)
	req := slotRequestFor(p, true)
	p.cfg.DindCache.SlotsPerPool = 3
	seedSlots(t, p, fake, req, 3, func(i int) string { return fmt.Sprintf("slot 1 0 %d used", []int{100, 500, 900}[i]) })

	actions := p.wipeLargestIdleSlot(context.Background(), slotVolumeFor(req, 2), farDeadline())
	if strings.Join(actions, ",") != "low_free_idle_wipe" {
		t.Fatalf("actions = %v", actions)
	}
	wipes := createdNamed(fake, "garm-dind-gcwipe-")
	if len(wipes) != 1 || wipes[0].Mounts[0].Source != slotVolumeFor(req, 1) {
		t.Errorf("wipes = %+v, want slot 1 (the largest that is not the leased one)", wipes)
	}
}

// replaceVolume removes name and recreates it with labels, as if it had been freed
// and reused between the GC's listing and its claim.
// TestWipeLargestIdleSlotChoosesASlotWithNoRecordedUsage covers slots whose only job
// ran after the scrub recorded 0: they hold data, so the least recently leased goes.
func TestWipeLargestIdleSlotChoosesASlotWithNoRecordedUsage(t *testing.T) {
	tests := []struct {
		name   string
		probes []string // slot 3 is the leased one and is never chosen
		want   int
	}{
		{name: "zero usage: oldest lease", probes: []string{"slot 300 0 0 used", "slot 100 0 0 used", "slot 200 0 0 used"}, want: 1},
		{name: "unknown usage: oldest lease", probes: []string{"slot 300 0 -1 used", "slot 200 0 -1 used", "slot 100 0 0 empty"}, want: 1},
		{name: "no marker first", probes: []string{"slot 100 0 0 used", "slot - 0 0 used", "slot 50 0 0 empty"}, want: 1},
		{name: "known usage wins", probes: []string{"slot 100 0 0 used", "slot 900 0 5 used", "slot 50 0 0 used"}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := newSlotTestProvider(t)
			(&helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}).install(fake)
			req := slotRequestFor(p, true)
			p.cfg.DindCache.SlotsPerPool = 4
			seedSlots(t, p, fake, req, 4, func(i int) string {
				if i == 3 {
					return "slot 1 0 999 used"
				}
				return tt.probes[i]
			})

			actions := p.wipeLargestIdleSlot(context.Background(), slotVolumeFor(req, 3), farDeadline())
			if strings.Join(actions, ",") != "low_free_idle_wipe" {
				t.Fatalf("actions = %v, want low_free_idle_wipe", actions)
			}
			wipes := createdNamed(fake, "garm-dind-gcwipe-")
			if len(wipes) != 1 || wipes[0].Mounts[0].Source != slotVolumeFor(req, tt.want) {
				t.Errorf("wipes = %+v, want slot %d", wipes, tt.want)
			}
		})
	}
}

func TestWipeLargestIdleSlotSkipsEmptySlots(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}).install(fake)
	req := slotRequestFor(p, true)
	seedSlots(t, p, fake, req, 2, func(int) string { return "slot 100 0 0 empty" })
	if actions := p.wipeLargestIdleSlot(context.Background(), slotVolumeFor(req, 1), farDeadline()); strings.Join(actions, ",") != "low_free_no_idle_slot" {
		t.Errorf("actions = %v, want low_free_no_idle_slot", actions)
	}
}

// farDeadline leaves the low-free-space wipe all the time it needs.
func farDeadline() time.Time { return time.Now().Add(time.Hour) }

// TestWipeLargestIdleSlotSkipsWhenTheCreateDeadlineIsNear covers a create whose scrub
// ran long: neither the survey nor the wipe renews the allocation, so with too little
// time left before the in-flight deadline the wipe is skipped without touching a slot.
func TestWipeLargestIdleSlotSkipsWhenTheCreateDeadlineIsNear(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}
	h.install(fake)
	req := slotRequestFor(p, true)
	p.cfg.DindCache.SlotsPerPool = 3
	seedSlots(t, p, fake, req, 3, func(i int) string { return fmt.Sprintf("slot 1 0 %d used", []int{100, 500, 900}[i]) })

	tests := []struct {
		name     string
		deadline time.Time
	}{
		{name: "deadline passed", deadline: time.Now().Add(-time.Minute)},
		{name: "room for the wipe but not for a survey probe", deadline: time.Now().Add(slotProbeTimeout + p.lowFreeWipeCost() + 5*time.Second)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actions := p.wipeLargestIdleSlot(context.Background(), slotVolumeFor(req, 2), tt.deadline)
			if strings.Join(actions, ",") != "low_free_idle_wipe_skipped_deadline" {
				t.Fatalf("actions = %v, want low_free_idle_wipe_skipped_deadline", actions)
			}
			if wipes := createdNamed(fake, "garm-dind-gcwipe-"); len(wipes) != 0 {
				t.Errorf("wiped a slot past the deadline: %+v", wipes)
			}
			if leases := createdNamed(fake, "garm-dind-lease-"); len(leases) != 0 {
				t.Errorf("claimed %d slot(s) past the deadline", len(leases))
			}
		})
	}
}

// TestLowFreeWipeDeadlineStaysInsideTheInflightGrace pins the deadline below the orphan
// sweep's in-flight grace, measured from when the create began.
func TestLowFreeWipeDeadlineStaysInsideTheInflightGrace(t *testing.T) {
	began := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	got := lowFreeWipeDeadline(began)
	if want := began.Add(timing.InflightCreateGrace - lowFreeWipeMargin); !got.Equal(want) {
		t.Fatalf("deadline = %v, want %v", got, want)
	}
	if !got.Before(began.Add(timing.InflightCreateGrace)) {
		t.Errorf("deadline %v is not before the in-flight grace ends", got)
	}
}

func replaceVolume(t *testing.T, fake *docker.FakeClient, name string, labels map[string]string) {
	t.Helper()
	if err := fake.VolumeRemove(context.Background(), name, true); err != nil {
		t.Fatal(err)
	}
	if _, err := fake.VolumeCreate(context.Background(), volume.CreateOptions{Name: name, Labels: labels}); err != nil {
		t.Fatal(err)
	}
}

func TestDindSlotGCSkipsAVolumeReplacedSinceTheListing(t *testing.T) {
	for name, replacement := range map[string]func(p *Provider, req slotRequest) map[string]string{
		"foreign volume": func(*Provider, slotRequest) map[string]string {
			return map[string]string{"owner": "someone-else"}
		},
		"another slot's identity": func(p *Provider, req slotRequest) map[string]string {
			return p.slotIdentity(req, 1).Labels(time.Now())
		},
		"another controller's slot": func(p *Provider, req slotRequest) map[string]string {
			id := p.slotIdentity(req, 0)
			id.ControllerID = "other-controller"
			return id.Labels(time.Now())
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, fake := newSlotTestProvider(t)
			h := &helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}
			h.install(fake)
			req := slotRequestFor(p, true)
			// Data and no marker: the GC would wipe the listed slot.
			seedSlots(t, p, fake, req, 1, func(int) string { return "slot - 0 100 used" })
			refs, err := p.topo.ListDindSlotVolumes(context.Background())
			if err != nil || len(refs) != 1 {
				t.Fatalf("ListDindSlotVolumes = %v, %v", refs, err)
			}
			replaceVolume(t, fake, refs[0].Name, replacement(p, req))

			p.dindSlotGCRound(context.Background(), refs, nil)
			if len(h.ran()) != 0 {
				t.Error("the GC wiped a volume that replaced the listed slot")
			}
			if containerExists(t, fake, spec.DindSlotLeaseName(refs[0].Name)) {
				t.Error("the claim on the replaced volume was not released")
			}
		})
	}
}

func TestDindSlotGCStillWipesAnUnchangedSlot(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}
	h.install(fake)
	req := slotRequestFor(p, true)
	seedSlots(t, p, fake, req, 1, func(int) string { return "slot - 0 100 used" })
	refs, err := p.topo.ListDindSlotVolumes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p.dindSlotGCRound(context.Background(), refs, nil)
	if len(h.ran()) != 1 {
		t.Errorf("helper runs = %v, want one wipe of the unchanged slot", h.ran())
	}
}

func TestDindSlotGCVisitsEverySlotAcrossRounds(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}).install(fake)
	req := slotRequestFor(p, true)
	const slots = dindSlotGCMaxProbes + 4
	// Recently leased: probed, never wiped, so a capped round never shrinks the set.
	seedSlots(t, p, fake, req, slots, func(int) string { return fmt.Sprintf("slot %d 0 100 used", time.Now().Unix()) })
	refs, err := p.topo.ListDindSlotVolumes(context.Background())
	if err != nil || len(refs) != slots {
		t.Fatalf("ListDindSlotVolumes = %d refs, %v", len(refs), err)
	}
	// One fixed order for every round, as a daemon listing in a stable order gives.
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })

	visited := map[string]bool{}
	seen := 0
	for round := 0; round < 40 && len(visited) < slots; round++ {
		p.dindSlotGCRound(context.Background(), refs, nil)
		claims := createdNamed(fake, "garm-dind-lease-")
		if n := len(claims) - seen; n > dindSlotGCMaxProbes {
			t.Fatalf("round %d probed %d slots, over the cap of %d", round, n, dindSlotGCMaxProbes)
		}
		for _, c := range claims[seen:] {
			visited[c.Mounts[0].Source] = true
		}
		seen = len(claims)
	}
	if len(visited) != slots {
		t.Errorf("visited %d of %d slots in 40 rounds; a stable listing order starves the slots past the probe cap", len(visited), slots)
	}
}
