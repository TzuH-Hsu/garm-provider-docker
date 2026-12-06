package provider

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

const depRoundOSKey = "ubuntu-24.04"

// withDepCacheRound turns [dep_cache] on for go at a 30-day rotation and labels the
// runner image with the OS key the seeded deps volumes carry.
func withDepCacheRound(p *Provider, fake *docker.FakeClient) {
	p.cfg.DepCache = config.DepCache{
		Enabled: true, AllowedTools: []string{config.DepToolGo},
		Path: "/opt/dep-cache", Generation: "1", RotateDays: 30,
	}
	fake.ImageLabels[p.cfg.RunnerImage] = map[string]string{spec.LabelOSRelease: depRoundOSKey}
}

// seedDepsVolume seeds a deps volume of cacheRepoURL at the given epoch and returns
// its name.
func seedDepsVolume(t *testing.T, p *Provider, fake *docker.FakeClient, gen string, rotate int, epoch int64) string {
	t.Helper()
	id := spec.CacheVolumeIdentity{
		ControllerID: p.controllerID, RepoKey: spec.RepoKey(cacheRepoURL),
		RepoURLDigest: spec.RepoURLDigest(cacheRepoURL), OSKey: depRoundOSKey,
	}
	name := spec.DepsVolumeName(id.RepoKey, id.OSKey, gen, rotate, epoch)
	seedVol(t, fake, name, id.DepsLabels(gen, rotate, epoch, time.Unix(0, 0)))
	return name
}

func currentDepEpoch(t *testing.T, clk *testClock) int64 {
	t.Helper()
	e, err := spec.DepEpoch(clk.now(), spec.RepoURLDigest(cacheRepoURL), 30)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestProtectionRecordCarriesTheDepCachePair(t *testing.T) {
	p, fake, _, _ := newHostGCProvider(t)
	prot, _ := p.currentProtection(context.Background())
	if prot.DepCache != nil {
		t.Fatalf("a record with [dep_cache] off carries %v", prot.DepCache)
	}
	withDepCacheRound(p, fake)
	prot, _ = p.currentProtection(context.Background())
	if prot.DepCache == nil || *prot.DepCache != (hostgc.DepCachePair{Generation: "1", RotateDays: 30}) {
		t.Fatalf("record pair = %v, want generation 1, rotation 30", prot.DepCache)
	}
}

// A rotation supersedes the previous epoch's volume, which act mode wipes after the
// grace; the current and next epochs' volumes are kept.
func TestHostGCActWipesASupersededDepsVolume(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	withDepCacheRound(p, fake)
	e := currentDepEpoch(t, clk)
	prev := seedDepsVolume(t, p, fake, "1", 30, e-1)
	cur := seedDepsVolume(t, p, fake, "1", 30, e)
	next := seedDepsVolume(t, p, fake, "1", 30, e+1)

	eligibleAfterGrace(t, p, fake, clk)
	if currentDepEpoch(t, clk) != e {
		t.Fatal("the grace moved the clock across an epoch boundary; pick another start")
	}
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"eligible": "1", "wiped": "1"})
	if got := w.wipes(); len(got) != 1 || got[0] != hostgc.WipeHelperName(prev) {
		t.Fatalf("wipes = %v, want only %s", got, prev)
	}
	for _, v := range []string{prev, cur, next} {
		if !volPresent(t, fake, v) {
			t.Fatalf("%s was removed; a wipe only empties", v)
		}
	}
}

// Raising the generation supersedes every deps volume of the old one at once.
func TestHostGCRaisingTheDepGenerationSupersedesTheCurrentVolume(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	withDepCacheRound(p, fake)
	old := seedDepsVolume(t, p, fake, "1", 30, currentDepEpoch(t, clk))
	p.cfg.DepCache.Generation = "2"

	eligibleAfterGrace(t, p, fake, clk)
	runRound(t, p, fake, clk)
	if got := w.wipes(); len(got) != 1 || got[0] != hostgc.WipeHelperName(old) {
		t.Fatalf("wipes = %v, want %s", got, old)
	}
}

// While wipes cannot run, the round warns once about superseded deps volumes that
// pile up, with the worst example and the protection status.
func TestHostGCWarnsAboutUnemptiedDepsVolumes(t *testing.T) {
	p, fake, clk, _ := newActProvider(t)
	p.cfg.HostGC.Mode = config.HostGCModeLog
	withDepCacheRound(p, fake)
	e := currentDepEpoch(t, clk)
	seedDepsVolume(t, p, fake, "1", 30, e)
	older := seedDepsVolume(t, p, fake, "1", 30, e-3)
	seedDepsVolume(t, p, fake, "1", 30, e-2)
	logs := captureLogs(t)

	runRound(t, p, fake, clk)
	var warns []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "superseded dependency cache volumes are not being emptied") {
			warns = append(warns, line)
		}
	}
	if len(warns) != 1 {
		t.Fatalf("got %d backlog warnings, want one line per round:\n%s", len(warns), logs.String())
	}
	for _, want := range []string{"level=WARN", "affected_keys=1", "superseded_unemptied=2", "worst_volume=" + older, "protection=ok", "mode=log"} {
		if !strings.Contains(warns[0], want) {
			t.Errorf("backlog warning lacks %q: %s", want, warns[0])
		}
	}
}

// A single volume one period behind is the normal state right after a rollover and
// does not warn.
func TestHostGCDoesNotWarnAboutOneFreshlySupersededDepsVolume(t *testing.T) {
	p, fake, clk, _ := newActProvider(t)
	p.cfg.HostGC.Mode = config.HostGCModeLog
	withDepCacheRound(p, fake)
	e := currentDepEpoch(t, clk)
	seedDepsVolume(t, p, fake, "1", 30, e)
	seedDepsVolume(t, p, fake, "1", 30, e-1)
	logs := captureLogs(t)

	runRound(t, p, fake, clk)
	if strings.Contains(logs.String(), "superseded dependency cache volumes are not being emptied") {
		t.Fatalf("a single freshly superseded deps volume warns:\n%s", logs.String())
	}
}

// Without rotation the warning reports only the count of eligible, unemptied deps
// volumes, which is expected outside act mode.
func TestHostGCWarnsAboutUnemptiedDepsVolumesWithoutRotation(t *testing.T) {
	p, fake, clk, _ := newActProvider(t)
	p.cfg.HostGC.Mode = config.HostGCModeLog
	withDepCacheRound(p, fake)
	p.cfg.DepCache.RotateDays = 0
	p.cfg.DepCache.Generation = "2"
	seedDepsVolume(t, p, fake, "1", 0, 0)
	eligibleAfterGrace(t, p, fake, clk)
	logs := captureLogs(t)

	runRound(t, p, fake, clk)
	if !strings.Contains(logs.String(), "superseded_unemptied_no_rotation=1") {
		t.Fatalf("no rotation-off backlog count in:\n%s", logs.String())
	}
}
