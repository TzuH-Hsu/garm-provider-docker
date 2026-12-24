package provider

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
)

// wipeAnswers decides how the fake's wipe helpers end and records which ran.
type wipeAnswers struct {
	mu    sync.Mutex
	code  int
	avail int
	ran   []string
	// onWipe, when set, runs as a wipe helper runs, with its container name.
	onWipe func(name string)
	// onProbe, when set, runs as the probe helper runs.
	onProbe func()
}

func (w *wipeAnswers) wipes() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.ran...)
}

// newActProvider is newHostGCProvider in mode "act", whose probe reads no pressure and
// whose wipe helpers exit 0 unless the test says otherwise.
func newActProvider(t *testing.T) (*Provider, *docker.FakeClient, *testClock, *wipeAnswers) {
	t.Helper()
	p, fake, clk, _ := newHostGCProvider(t)
	p.cfg.HostGC.Mode = config.HostGCModeAct
	w := &wipeAnswers{avail: availNone}
	fake.HelperResultFunc = func(name string, _ []string) (int, string, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		switch {
		case strings.HasPrefix(name, "garm-gcprobe-helper-"):
			if w.onProbe != nil {
				w.onProbe()
			}
			return 0, probeOutput(w.avail), true
		case strings.HasPrefix(name, "garm-wipe-"):
			w.ran = append(w.ran, name)
			if w.onWipe != nil {
				w.onWipe(name)
			}
			return w.code, "", true
		}
		return 0, "", false
	}
	return p, fake, clk, w
}

// supersede makes p's toolcache generation "gen-new" and seeds this controller's
// toolcache volumes of "gen-old", which the next round records as superseded.
func supersede(t *testing.T, p *Provider, fake *docker.FakeClient, names ...string) {
	t.Helper()
	p.cfg.Cache.Generation = "gen-new"
	fake.ImageLabels[p.cfg.RunnerImage] = map[string]string{spec.LabelOSRelease: "ubuntu-24.04"}
	for _, n := range names {
		seedVol(t, fake, n, toolcacheLabels(p.controllerID, "gen-old"))
	}
}

// runRound runs one round of the daemon's current window and returns its summary.
func runRound(t *testing.T, p *Provider, fake *docker.FakeClient, clk *testClock) map[string]string {
	t.Helper()
	if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	return latestResult(t, fake)
}

// eligibleAfterGrace runs the round that records the supersession, then moves the
// clock past the grace, so the next round finds the volumes eligible.
func eligibleAfterGrace(t *testing.T, p *Provider, fake *docker.FakeClient, clk *testClock) {
	t.Helper()
	if s := runRound(t, p, fake, clk); s["in_grace"] == "0" {
		t.Fatalf("first round summary = %v, want volumes in grace", s)
	}
	clk.advance(p.cfg.HostGC.VolumeGrace())
}

func wantSummary(t *testing.T, s map[string]string, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if s[k] != v {
			t.Errorf("summary %s = %q, want %q (summary %v)", k, s[k], v, s)
		}
	}
}

func TestHostGCActWipesASupersededToolcacheVolume(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	const vol = "garm-toolcache-old"
	supersede(t, p, fake, vol)
	eligibleAfterGrace(t, p, fake, clk)

	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{
		"mode": "act", "eligible": "1", "wiped": "1", "reclaim": reclaimTried,
		"tombstones": "0", "tombstones_released": "1", "guard": guardHeld,
	})
	if got := w.wipes(); len(got) != 1 || got[0] != hostgc.WipeHelperName(vol) {
		t.Fatalf("wipe helpers run = %v", got)
	}
	if !volPresent(t, fake, vol) {
		t.Fatal("a wipe empties the volume; it never removes it")
	}
	if n := len(ownedContainers(t, fake, hostgc.RoleReclaimTombstone)); n != 0 {
		t.Fatalf("%d tombstones left, want a toolcache tombstone released once its helper is gone", n)
	}
	if _, err := fake.ContainerInspect(context.Background(), hostgc.WipeHelperName(vol)); err == nil {
		t.Fatal("the wipe helper must be removed")
	}
	// The helper and the tombstone run the runner image, which may declare a VOLUME.
	if len(fake.KeptVolumes) != 0 {
		t.Fatalf("containers removed without their anonymous volumes: %v", fake.KeptVolumes)
	}
	var helper docker.CreatedContainer
	for _, c := range fake.Created {
		if c.Name == hostgc.WipeHelperName(vol) {
			helper = c
		}
	}
	if helper.NetworkMode != "none" || len(helper.Mounts) != 1 || helper.Mounts[0].Source != vol ||
		helper.Labels[spec.LabelRole] != spec.RoleCacheHelper || helper.Labels[hostgc.LabelTargetVolume] != vol {
		t.Fatalf("wipe helper = %+v", helper)
	}

	// The reclaimed record makes the volume a shell, which no later round wipes again.
	clk.advance(hostgc.Interval)
	s = runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"shells": "1", "eligible": "0", "wiped": "0"})
	if n := len(w.wipes()); n != 1 {
		t.Fatalf("a shell was wiped again (%d wipes)", n)
	}
}

func TestHostGCLogModeWipesNothing(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	p.cfg.HostGC.Mode = config.HostGCModeLog
	supersede(t, p, fake, "garm-toolcache-old")
	eligibleAfterGrace(t, p, fake, clk)
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"eligible": "1", "wiped": "0", "reclaim": reclaimLogOnly, "images_removed": "0"})
	if len(w.wipes()) != 0 || len(ownedContainers(t, fake, hostgc.RoleReclaimTombstone)) != 0 {
		t.Fatal("log mode must create no tombstone and run no wipe")
	}
}

// Two entries of one controller. The second has only a flavor's image locally, and its
// calls are all that tells the first one's rounds about its caches.
func TestHostGCActKeepsTheCachesOfASiblingEntryWithoutItsRunnerImage(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	const siblings, unselected = "garm-toolcache-sibling", "garm-toolcache-old"
	supersede(t, p, fake, unselected)
	seedVol(t, fake, siblings, toolcacheLabels(p.controllerID, "gen-sibling"))
	b, err := New(fake, p.cfg, p.controllerID, WithConfigPath("/etc/garm/sibling.toml"))
	if err != nil {
		t.Fatal(err)
	}
	b.cfg.Cache.Generation = "gen-sibling"
	b.cfg.RunnerImage = newRunnerRef // not present
	b.cfg.Flavors = map[string]config.Flavor{"f": {RunnerImage: p.cfg.RunnerImage}}
	ctx := context.Background()
	for range 8 { // past the grace
		b.housekeep(ctx, "ListInstances")
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"protection": hostgc.ProtectionOK, "provider_entries": "2"})
		clk.advance(hostgc.Interval)
	}
	if got := w.wipes(); !slices.Equal(got, []string{hostgc.WipeHelperName(unselected)}) {
		t.Fatalf("wiped %v, want only the volume no entry selects", got)
	}
}

// Another entry's runner image is not local. While no record knows the image's OS, its
// next job may mount a toolcache of any OS in its generation; once one is known, only
// that OS. A volume of a generation nobody selects goes in every case.
func TestHostGCActKeepsTheCachesOfARunnerImageOfUnknownOS(t *testing.T) {
	const gen, otherOS, oldGen = "gen-new", "garm-toolcache-other-os", "garm-toolcache-old-gen"
	const dindImage = "ghcr.io/example/dind@sha256:0000000000000000000000000000000000000000000000000000000000000002"
	for name, tt := range map[string]struct {
		flavor    bool   // a flavor's image is local, so one OS of the entry is known
		knownOS   string // the OS an earlier record has for the runner image
		moved     bool   // the reference changed since that record
		wantWiped []string
	}{
		"only the DinD image is local":        {wantWiped: []string{oldGen}},
		"a flavor's image is local too":       {flavor: true, wantWiped: []string{oldGen}},
		"an earlier record knows that OS":     {knownOS: "debian-13", wantWiped: []string{oldGen}},
		"an earlier record knows a second OS": {knownOS: "ubuntu-24.04", wantWiped: []string{oldGen, otherOS}},
		"the image moved since that record":   {knownOS: "ubuntu-24.04", moved: true, wantWiped: []string{oldGen}},
	} {
		for _, controller := range []string{"the same controller", "another controller"} {
			t.Run(name+", "+controller, func(t *testing.T) {
				p, fake, clk, w := newActProvider(t)
				supersede(t, p, fake, oldGen)
				labels := toolcacheLabels(p.controllerID, gen)
				labels[spec.LabelOSRelease] = "debian-13"
				seedVol(t, fake, otherOS, labels)
				id := p.controllerID
				if controller == "another controller" {
					id = "00000000-0000-0000-0000-0000000000bb"
				}
				b, err := New(fake, p.cfg, id, WithConfigPath("/etc/garm/other.toml"))
				if err != nil {
					t.Fatal(err)
				}
				ctx := context.Background()
				b.cfg.DindImage = dindImage
				fake.PresentImages[dindImage] = true
				if tt.flavor {
					b.cfg.Flavors = map[string]config.Flavor{"f": {RunnerImage: p.cfg.RunnerImage}}
				}
				b.cfg.RunnerImage = oldRunnerRef
				if tt.knownOS != "" {
					fake.PresentImages[oldRunnerRef] = true
					fake.ImageLabels[oldRunnerRef] = map[string]string{spec.LabelOSRelease: tt.knownOS}
					b.housekeep(ctx, "ListInstances")
					clk.advance(hostgc.Interval)
					delete(fake.PresentImages, oldRunnerRef)
				}
				if tt.moved {
					b.cfg.RunnerImage = newRunnerRef // not present
				}
				for range 8 { // past the grace
					b.housekeep(ctx, "ListInstances")
					s := runRound(t, p, fake, clk)
					wantSummary(t, s, map[string]string{"protection": hostgc.ProtectionOK, "provider_entries": "2"})
					clk.advance(hostgc.Interval)
				}
				var want []string
				for _, v := range tt.wantWiped {
					want = append(want, hostgc.WipeHelperName(v))
				}
				got := w.wipes()
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Fatalf("wiped %v, want %v", got, want)
				}
			})
		}
	}
}

func TestHostGCActWipeAbortReleasesTheTombstoneAtOnce(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	w.code = spec.WipeExitAborted
	supersede(t, p, fake, "garm-toolcache-old")
	eligibleAfterGrace(t, p, fake, clk)
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"wiped": "0", "wipe_skipped": skipLockBusy + ":1", "tombstones_released": "1", "tombstones": "0"})
	if n := len(ownedContainers(t, fake, hostgc.RoleReclaimTombstone)); n != 0 {
		t.Fatalf("an aborted wipe left %d tombstones", n)
	}
}

func TestHostGCActWipeFailureReleasesAToolcacheTombstoneOnceTheHelperIsGone(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	w.code = 1
	supersede(t, p, fake, "garm-toolcache-old")
	eligibleAfterGrace(t, p, fake, clk)
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"wiped": "0", "wipe_skipped": skipFailed + ":1", "tombstones_released": "1"})
}

func TestHostGCActSkipsAReferencedVolume(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	const vol = "garm-toolcache-old"
	supersede(t, p, fake, vol)
	eligibleAfterGrace(t, p, fake, clk)
	// A runner of another controller, an exited one, still mounts it.
	if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: "other"},
		&container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: vol, Target: "/x"}}}, nil, nil, "someone-else"); err != nil {
		t.Fatal(err)
	}
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"wiped": "0", "wipe_skipped": skipReferenced + ":1", "tombstones_released": "1"})
	if len(w.wipes()) != 0 {
		t.Fatal("a referenced volume's wipe helper must never start")
	}
}

func TestHostGCActSkipsAVolumeThatChangedSinceTheListing(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	const vol = "garm-toolcache-old"
	supersede(t, p, fake, vol)
	eligibleAfterGrace(t, p, fake, clk)
	// Between the listing and the helper's pin the volume is removed and recreated by
	// name: the create after the tombstone's is the helper's.
	done := false
	fake.CreateHook = func() {
		if done || len(ownedContainers(t, fake, hostgc.RoleReclaimTombstone)) == 0 {
			return
		}
		done = true
		if err := fake.VolumeRemove(context.Background(), vol, true); err != nil {
			t.Error(err)
		}
		clk.advance(time.Second)
		if _, err := fake.VolumeCreate(context.Background(), volume.CreateOptions{Name: vol, Labels: toolcacheLabels(p.controllerID, "gen-old")}); err != nil {
			t.Error(err)
		}
	}
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"wiped": "0", "wipe_skipped": skipRevalidate + ":1"})
	if len(w.wipes()) != 0 {
		t.Fatal("a volume recreated since the listing must not be wiped")
	}
}

func TestHostGCActSkipsAVolumeAnotherWipeClaims(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	const vol = "garm-toolcache-old"
	supersede(t, p, fake, vol)
	eligibleAfterGrace(t, p, fake, clk)
	// An earlier wipe's tombstone, still inside its hold, claims the name.
	labels := hostgc.TombstoneLabels(p.controllerID, vol, "x", spec.CacheKindExternals)
	if _, err := p.createOwned(context.Background(), hostgc.TombstoneName(vol), p.cfg.RunnerImage, labels); err != nil {
		t.Fatal(err)
	}
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"wiped": "0", "wipe_skipped": skipTombstoned + ":1"})
	if len(w.wipes()) != 0 {
		t.Fatal("a claimed volume must not be wiped twice")
	}
}

func TestHostGCActHoldsTheTombstoneWhileAnEarlierHelperExists(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	const vol = "garm-toolcache-old"
	supersede(t, p, fake, vol)
	eligibleAfterGrace(t, p, fake, clk)
	// An earlier wipe's helper is still there (a stuck daemon call).
	if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: p.cfg.RunnerImage, Labels: p.helperLabels()},
		&container.HostConfig{}, nil, nil, hostgc.WipeHelperName(vol)); err != nil {
		t.Fatal(err)
	}
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"wiped": "0", "wipe_skipped": skipHelperExist + ":1", "tombstones": "1"})
	if len(w.wipes()) != 0 {
		t.Fatal("no second helper may run")
	}
}

func TestHostGCActBusyGuardCreatesNoTombstone(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	supersede(t, p, fake, "garm-toolcache-old")
	eligibleAfterGrace(t, p, fake, clk)
	d := clk.now().Add(time.Hour)
	seedRoundGuard(t, p, &d)
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"guard": guardBusy, "wiped": "0", "reclaim": reclaimGuardBusy})
	if len(w.wipes()) != 0 || len(ownedContainers(t, fake, hostgc.RoleReclaimTombstone)) != 0 {
		t.Fatal("a round without the guard must delete nothing and claim nothing")
	}
}

func TestHostGCActCapsTheWipesOfOneRound(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	supersede(t, p, fake, "garm-toolcache-a", "garm-toolcache-b", "garm-toolcache-c", "garm-toolcache-d", "garm-toolcache-e", "garm-toolcache-f")
	eligibleAfterGrace(t, p, fake, clk)
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"eligible": "6", "wiped": "4", "wipe_skipped": skipCap + ":2"})
	if n := len(w.wipes()); n != hostGCMaxWipes {
		t.Fatalf("%d wipes, want %d", n, hostGCMaxWipes)
	}
	// The next round takes the rest.
	clk.advance(hostgc.Interval)
	s = runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"wiped": "2", "shells": "4"})
}

func TestHostGCActRaisesTheCapUnderHardPressure(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	w.avail = availHard
	names := []string{"garm-toolcache-a", "garm-toolcache-b", "garm-toolcache-c", "garm-toolcache-d", "garm-toolcache-e", "garm-toolcache-f"}
	supersede(t, p, fake, names...)
	eligibleAfterGrace(t, p, fake, clk)
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"pressure": "hard", "wiped": "6"})
}

func TestHostGCActStartsNoWipePastItsBudget(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	supersede(t, p, fake, "garm-toolcache-old")
	eligibleAfterGrace(t, p, fake, clk)
	req := newRoundRequest(p, clk)
	// D − 6.5 minutes is already past: no wipe may start.
	req.Deadline = time.Now().Add(hostGCVolumeWipeReserve - time.Second)
	if err := p.runHostGCRound(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	wantSummary(t, latestResult(t, fake), map[string]string{"wiped": "0", "wipe_skipped": skipBudget + ":1"})
	if len(w.wipes()) != 0 || len(ownedContainers(t, fake, hostgc.RoleReclaimTombstone)) != 0 {
		t.Fatal("past the budget no tombstone is created and no wipe runs")
	}
}

func TestHostGCActLostRecordsRestartTheGrace(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	supersede(t, p, fake, "garm-toolcache-old")
	eligibleAfterGrace(t, p, fake, clk)
	// Someone pruned the record volumes: the supersession must be recorded again.
	for _, v := range recordVolumes(t, fake) {
		if err := fake.VolumeRemove(context.Background(), v.Name, true); err != nil {
			t.Fatal(err)
		}
	}
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"wiped": "0", "in_grace": "1", "eligible": "0"})
	if len(w.wipes()) != 0 {
		t.Fatal("a volume must never be wiped before its grace, even after the records are lost")
	}
}

func TestHostGCActSkipsWhenAReadFails(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	supersede(t, p, fake, "garm-toolcache-old")
	eligibleAfterGrace(t, p, fake, clk)
	fake.ImageListErr = errors.New("daemon busy")
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"wiped": "0", "reclaim": reclaimReadFailed})
	if len(w.wipes()) != 0 {
		t.Fatal("a round with a failed read must delete nothing")
	}
}

// newTestRound is a round of p at the daemon's current time, for the wipe steps.
func newTestRound(p *Provider, clk *testClock) *hostGCRound {
	o := hostGCObservation{now: clk.now(), window: hostgc.Window(clk.now()), image: p.cfg.RunnerImage}
	return &hostGCRound{p: p, req: newRoundRequest(p, clk), o: o, start: time.Now(), plan: newReclaimPlan(), pressure: hostgc.LevelNone}
}

// externalsDecision seeds an externals volume of p and returns its decision.
func externalsDecision(t *testing.T, p *Provider, fake *docker.FakeClient, name string) hostgc.VolumeDecision {
	t.Helper()
	seedVol(t, fake, name, map[string]string{
		spec.LabelManaged: "true", spec.LabelCache: "true", spec.LabelControllerID: p.controllerID,
		spec.LabelCacheKind: string(spec.CacheKindExternals), spec.LabelImageDigest: strings.Repeat("e", 64),
	})
	v, err := fake.VolumeInspect(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return hostgc.VolumeDecision{Volume: hostgc.CacheVolume{Name: v.Name, Labels: v.Labels, CreatedAt: v.CreatedAt}, State: hostgc.VolumeEligible}
}

func TestHostGCActHoldsAnExternalsTombstoneForTheFullHold(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	ctx := context.Background()
	const vol = "garm-externals-old"
	d := externalsDecision(t, p, fake, vol)

	r := newTestRound(p, clk)
	r.wipeVolume(ctx, d)
	if r.plan.wiped != 1 || r.plan.tombstonesHeld != 1 || len(w.wipes()) != 1 {
		t.Fatalf("plan = %+v, wipes %v", r.plan, w.wipes())
	}
	tombs := ownedContainers(t, fake, hostgc.RoleReclaimTombstone)
	if len(tombs) != 1 {
		t.Fatalf("%d tombstones, want the externals one held", len(tombs))
	}
	// While it is held, an allocation that looked the volume up before the wipe fails
	// closed; one whose seed printed this wipe's ID passes.
	if err := p.checkMountedTombstone(ctx, vol, spec.CacheKindExternals, ""); err == nil || !strings.Contains(err.Error(), vol) {
		t.Fatalf("check without the wipe ID = %v, want a failure naming the volume", err)
	}
	if err := p.checkMountedTombstone(ctx, vol, spec.CacheKindExternals, tombs[0].ID); err != nil {
		t.Fatalf("check with the wipe ID: %v", err)
	}

	// A later round keeps it until the hold has passed, then releases it.
	clk.advance(timing.TombstoneHold - time.Minute)
	r = newTestRound(p, clk)
	r.releaseOldTombstones(ctx, ownedContainers(t, fake, hostgc.RoleReclaimTombstone))
	if r.plan.tombstonesHeld != 1 || r.plan.tombstonesReleased != 0 {
		t.Fatalf("inside the hold: plan = %+v", r.plan)
	}
	clk.advance(time.Minute)
	r = newTestRound(p, clk)
	r.releaseOldTombstones(ctx, ownedContainers(t, fake, hostgc.RoleReclaimTombstone))
	if r.plan.tombstonesReleased != 1 || len(ownedContainers(t, fake, hostgc.RoleReclaimTombstone)) != 0 {
		t.Fatalf("after the hold: plan = %+v", r.plan)
	}
}

func TestHostGCRoundReleasesOldTombstonesInLogMode(t *testing.T) {
	p, fake, clk, _ := newActProvider(t)
	ctx := context.Background()
	const vol = "garm-externals-old"
	r := newTestRound(p, clk)
	r.wipeVolume(ctx, externalsDecision(t, p, fake, vol))
	p.cfg.HostGC.Mode = config.HostGCModeLog
	clk.advance(timing.TombstoneHold)
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"reclaim": reclaimLogOnly, "tombstones_released": "1", "guard": guardHeld})
	if n := len(ownedContainers(t, fake, hostgc.RoleReclaimTombstone)); n != 0 {
		t.Fatalf("%d tombstones left", n)
	}
}

func TestHostGCReleaseKeepsATombstoneItCannotConfirm(t *testing.T) {
	p, fake, clk, _ := newActProvider(t)
	ctx := context.Background()
	// A container with a tombstone's role but another volume label is not released for vol.
	labels := hostgc.TombstoneLabels(p.controllerID, "garm-toolcache-other", "x", spec.CacheKindToolcache)
	if _, err := p.createOwned(ctx, hostgc.TombstoneName("garm-toolcache-old"), p.cfg.RunnerImage, labels); err != nil {
		t.Fatal(err)
	}
	id := ownedContainers(t, fake, hostgc.RoleReclaimTombstone)[0].ID
	r := newTestRound(p, clk)
	if r.releaseTombstone(ctx, id, "garm-toolcache-old") {
		t.Fatal("a tombstone of another volume must not be released")
	}
	if !r.releaseTombstone(ctx, id, "garm-toolcache-other") {
		t.Fatal("the confirmed tombstone must be released")
	}
	if !r.releaseTombstone(ctx, id, "garm-toolcache-other") {
		t.Fatal("a tombstone already gone counts as released")
	}
}
