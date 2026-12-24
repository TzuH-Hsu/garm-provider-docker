package provider

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// Probe readings of a 1,000,000-block filesystem with 4 KiB blocks at the default
// thresholds: soft below 20% free, hard below 10%.
const (
	availNone = 800000
	availSoft = 150000
	availHard = 50000
)

func TestHostGCProbeLevels(t *testing.T) {
	for _, tc := range []struct {
		avail int
		want  hostgc.Level
	}{
		{availNone, hostgc.LevelNone},
		{availSoft, hostgc.LevelSoft},
		{availHard, hostgc.LevelHard},
	} {
		t.Run(string(tc.want), func(t *testing.T) {
			p, fake, clk, _ := newHostGCProvider(t)
			answerProbe(fake, func() string { return probeOutput(tc.avail) })
			fake.BuildCacheBytes = 2 << 30
			if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
				t.Fatal(err)
			}
			sum := latestResult(t, fake)
			if sum["pressure"] != string(tc.want) || sum["probe"] != "fresh" {
				t.Fatalf("summary = %v, want pressure %s", sum, tc.want)
			}
			if sum["build_cache_bytes"] != "2147483648" {
				t.Errorf("build_cache_bytes = %q", sum["build_cache_bytes"])
			}
			probe := newestSummary(ownedContainers(t, fake, hostgc.RoleProbeResult))
			if probe == nil || probe.Labels[probeLabelLevel] != string(tc.want) {
				t.Fatalf("probe result = %+v", probe)
			}
		})
	}
}

// TestHostGCProbeReportsASharedFilesystemOnce feeds the round captured helper outputs in
// which overlay reports its own filesystem ID for /.
func TestHostGCProbeReportsASharedFilesystemOnce(t *testing.T) {
	for file, want := range map[string][]string{
		"overlay2-ext4-one-disk":    {"both"},
		"containerd-ext4-two-disks": {"layers", "volumes"},
	} {
		t.Run(file, func(t *testing.T) {
			out, err := os.ReadFile(filepath.Join("..", "hostgc", "testdata", "probe", file+".txt"))
			if err != nil {
				t.Fatal(err)
			}
			p, fake, clk, _ := newHostGCProvider(t)
			answerProbe(fake, func() string { return string(out) })
			if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
				t.Fatal(err)
			}
			var got []string
			for k := range latestResult(t, fake) {
				if usedBy, ok := strings.CutSuffix(k, ".fsid"); ok {
					got = append(got, usedBy)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Fatalf("filesystems = %v, want %v", got, want)
			}
		})
	}
}

func TestHostGCProbeCadence(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(availNone) })
	ctx := context.Background()

	run := func() map[string]string {
		t.Helper()
		if err := p.runHostGCRound(ctx, newRoundRequest(p, clk)); err != nil {
			t.Fatal(err)
		}
		return latestResult(t, fake)
	}
	if s := run(); s["probe"] != "fresh" {
		t.Fatalf("first round probe = %s", s["probe"])
	}
	clk.advance(hostgc.Interval)
	if s := run(); s["probe"] != "cached" || s["guard"] != guardNotNeeded || s["pressure"] != string(hostgc.LevelNone) {
		t.Fatalf("within the interval the round reports the stored probe, got %v", s)
	}
	clk.advance(p.cfg.HostGC.ProbeInterval())
	if s := run(); s["probe"] != "fresh" {
		t.Fatalf("after the interval the round probes again, got %s", s["probe"])
	}
}

func TestHostGCProbeEveryRoundUnderPressure(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(availSoft) })
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if err := p.runHostGCRound(ctx, newRoundRequest(p, clk)); err != nil {
			t.Fatal(err)
		}
		if s := latestResult(t, fake); s["probe"] != "fresh" || s["pressure"] != string(hostgc.LevelSoft) {
			t.Fatalf("round %d: %v", i, s)
		}
		clk.advance(hostgc.Interval)
	}
}

func TestHostGCProbeOff(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	p.cfg.HostGC.ProbeIntervalMinutes = 0
	if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	s := latestResult(t, fake)
	if s["probe"] != "off" || s["pressure"] != "off" || s["guard"] != guardNotNeeded {
		t.Fatalf("summary = %v", s)
	}
}

func TestHostGCProbeNoSpaceIsHard(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(availNone) })
	fake.VolumeCreateErr = errors.New("create garm-gc-probe: no space left on device")
	if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	s := latestResult(t, fake)
	if s["pressure"] != string(hostgc.LevelHard) || s["probe"] != "failed:no_space" {
		t.Fatalf("summary = %v", s)
	}
}

func TestHostGCProbeFailureKeepsLevelThenUnknown(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	var mu sync.Mutex
	fail := false
	fake.HelperResultFunc = func(string, []string) (int, string, bool) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return 1, "", true
		}
		return 0, probeOutput(availSoft), true
	}
	ctx := context.Background()
	round := func() map[string]string {
		t.Helper()
		if err := p.runHostGCRound(ctx, newRoundRequest(p, clk)); err != nil {
			t.Fatal(err)
		}
		return latestResult(t, fake)
	}
	if s := round(); s["pressure"] != string(hostgc.LevelSoft) {
		t.Fatalf("first round: %v", s)
	}
	mu.Lock()
	fail = true
	mu.Unlock()

	clk.advance(hostgc.Interval)
	if s := round(); s["pressure"] != string(hostgc.LevelSoft) || s["probe"] != "failed:helper" {
		t.Fatalf("a failed reading keeps the level for one interval, got %v", s)
	}
	clk.advance(hostgc.Interval)
	if s := round(); s["pressure"] != string(hostgc.LevelSoft) {
		t.Fatalf("still within the interval: %v", s)
	}
	clk.advance(p.cfg.HostGC.ProbeInterval())
	if s := round(); s["pressure"] != string(hostgc.LevelUnknown) {
		t.Fatalf("after an interval of failures the level is unknown, got %v", s)
	}
}

func TestHostGCProbeReadsOutputWhenTheDaemonDefaultsToNoLogs(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	fake.DefaultLogDriver = "none"
	answerProbe(fake, func() string { return probeOutput(availSoft) })
	if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	if s := latestResult(t, fake); s["pressure"] != string(hostgc.LevelSoft) || s["probe"] != "fresh" {
		t.Fatalf("the probe helper must pin a readable log driver, got %v", s)
	}
}

func TestHostGCProbeFirstFailureIsUnknown(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	fake.HelperResultFunc = func(string, []string) (int, string, bool) { return 1, "", true }
	if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	s := latestResult(t, fake)
	if s["pressure"] != string(hostgc.LevelUnknown) || s["probe"] != "failed:helper" {
		t.Fatalf("a failed first reading has no level to keep, got %v", s)
	}
	clk.advance(hostgc.Interval)
	if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	if s := latestResult(t, fake); s["pressure"] != string(hostgc.LevelUnknown) {
		t.Fatalf("an unknown level must not turn into a cached none, got %v", s)
	}
}

// seedRoundGuard creates the burst guard as a round would, with deadline.
func seedRoundGuard(t *testing.T, p *Provider, deadline *time.Time) {
	t.Helper()
	var extra map[string]string
	if deadline != nil {
		extra = map[string]string{hostgc.LabelGuardDeadline: hostgc.FormatTime(*deadline)}
	}
	if _, ok := p.createPruneGuard(context.Background(), p.cfg.RunnerImage, extra); !ok {
		t.Fatal("seed guard")
	}
}

func TestRoundGuardDeadlineRecovery(t *testing.T) {
	ctx := context.Background()
	t.Run("past its deadline it is recovered", func(t *testing.T) {
		p, _, clk, _ := newHostGCProvider(t)
		d := clk.now().Add(-time.Second)
		seedRoundGuard(t, p, &d)
		g, recovered := p.acquireRoundGuard(ctx, p.cfg.RunnerImage, clk.now().Add(hostgc.RoundDeadline))
		if !g.held() || !recovered {
			t.Fatalf("held=%v recovered=%v, want both", g.held(), recovered)
		}
	})
	t.Run("before its deadline it is busy", func(t *testing.T) {
		p, _, clk, _ := newHostGCProvider(t)
		d := clk.now().Add(time.Minute)
		seedRoundGuard(t, p, &d)
		g, recovered := p.acquireRoundGuard(ctx, p.cfg.RunnerImage, clk.now().Add(hostgc.RoundDeadline))
		if g.held() || recovered {
			t.Fatal("a guard before its deadline must stay")
		}
	})
	t.Run("without the daemon's time it stays", func(t *testing.T) {
		p, fake, clk, _ := newHostGCProvider(t)
		d := clk.now().Add(-time.Hour)
		seedRoundGuard(t, p, &d)
		fake.InfoErr = errors.New("daemon busy")
		if g, _ := p.acquireRoundGuard(ctx, p.cfg.RunnerImage, clk.now()); g.held() {
			t.Fatal("a guard must not be reaped without the daemon's time")
		}
	})
	t.Run("without a deadline the age rule applies", func(t *testing.T) {
		p, _, clk, _ := newHostGCProvider(t)
		seedRoundGuard(t, p, nil)
		if g, _ := p.acquireRoundGuard(ctx, p.cfg.RunnerImage, clk.now()); g.held() {
			t.Fatal("a fresh guard without a deadline must stay")
		}
	})
}

func TestHostGCRoundReportsBusyGuard(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(availNone) })
	d := clk.now().Add(time.Minute)
	seedRoundGuard(t, p, &d)
	if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	s := latestResult(t, fake)
	if s["guard"] != guardBusy || s["probe"] != "none" {
		t.Fatalf("summary = %v", s)
	}
	if _, err := fake.ContainerInspect(context.Background(), spec.DindSlotPruneClaimName); err != nil {
		t.Fatal("a busy round must leave the holder's guard alone")
	}
}

func TestHostGCWipeReserveFollowsTheScrubTimeout(t *testing.T) {
	cases := []struct {
		seconds int
		want    time.Duration
	}{
		{300, 6*time.Minute + 30*time.Second},
		{600, 11*time.Minute + 30*time.Second},
		{30, 2 * time.Minute},
		{0, 11*time.Minute + 30*time.Second}, // a config built without Load: assume the longest
	}
	for _, c := range cases {
		p := &Provider{}
		p.cfg.DindCache.ScrubTimeoutSeconds = c.seconds
		if got := p.hostGCWipeReserve(); got != c.want {
			t.Errorf("scrub_timeout_seconds=%d: reserve = %v, want %v", c.seconds, got, c.want)
		}
	}
}

func TestHostGCRoundBudget(t *testing.T) {
	reserve := 6*time.Minute + 30*time.Second
	r := &hostGCRound{req: hostGCRoundRequest{Deadline: time.Now().Add(reserve + time.Minute)}}
	if !r.before(reserve)() {
		t.Fatal("a wipe may start while the budget lasts")
	}
	r.req.Deadline = time.Now().Add(reserve - time.Second)
	if r.before(reserve)() {
		t.Fatal("no wipe may start past D - 6.5 min")
	}
	if !r.before(hostGCDiagReserve)() {
		t.Fatal("a diag prune may still start until D - 3 min")
	}
}

func TestDiagPruneStopsWhenTheBudgetIsSpent(t *testing.T) {
	p, fake := newThrottleProvider(t, 3)
	if !p.pruneDiagVolumesWithin(context.Background(), throttleRunnerImage, func() bool { return false }) {
		t.Fatal("the pass claims its stamp before the budget check")
	}
	if n := pruneHelperRuns(fake, 0); n != 0 {
		t.Fatalf("%d prune helpers ran past the budget", n)
	}
}

func TestDindSlotGCStopsWhenTheBudgetIsSpent(t *testing.T) {
	p, fake := newSlotTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}
	h.install(fake)
	req := slotRequestFor(p, true)
	seedSlots(t, p, fake, req, 1, func(int) string { return "slot - 0 100 used" })
	refs, err := p.topo.ListDindSlotVolumes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	probes, wipes := p.dindSlotGCRound(context.Background(), refs, func() bool { return false })
	if probes != 1 || wipes != 0 || len(h.ran()) != 0 {
		t.Fatalf("probes=%d wipes=%d runs=%v, want one probe and no wipe", probes, wipes, h.ran())
	}
	if containerExists(t, fake, spec.DindSlotLeaseName(refs[0].Name)) {
		t.Fatal("the claim must be released when the budget stops the wipe")
	}
}
