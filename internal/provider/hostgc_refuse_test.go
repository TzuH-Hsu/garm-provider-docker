package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
)

// refuseProvider is an act provider with hard_pressure_action = "refuse" whose probe
// reads hard pressure, after one round that tried to reclaim.
func refuseProvider(t *testing.T) (*Provider, *docker.FakeClient, map[string]string) {
	t.Helper()
	p, fake, _, s := refuseProviderAt(t)
	return p, fake, s
}

// refuseProviderAt is refuseProvider with the daemon's clock.
func refuseProviderAt(t *testing.T) (*Provider, *docker.FakeClient, *testClock, map[string]string) {
	t.Helper()
	p, fake, clk, w := newActProvider(t)
	p.cfg.HostGC.HardPressureAction = config.HardPressureActionRefuse
	w.avail = availHard
	s := runRound(t, p, fake, clk)
	return p, fake, clk, s
}

// The runner image changed to one that is not local while the last reading was hard:
// no round can start, so nothing refreshes the reading, and only its age lets the
// create through that pulls the image.
func TestRefuseEndsWhenNoRoundCanRefreshTheReading(t *testing.T) {
	p, _, clk, _ := refuseProviderAt(t)
	p.cfg.RunnerImage = newRunnerRef // not present
	ctx := context.Background()
	p.housekeep(ctx, "CreateInstance")
	if err := p.refuseUnderHardPressure(ctx, "job-1"); err == nil {
		t.Fatal("a recent hard reading must refuse")
	}
	clk.advance(hostGCPressureMaxAge)
	p.housekeep(ctx, "CreateInstance")
	if err := p.refuseUnderHardPressure(ctx, "job-1"); err == nil {
		t.Fatal("a reading at the bound must still refuse")
	}
	clk.advance(time.Second)
	log := captureLog(t)
	p.housekeep(ctx, "CreateInstance")
	if err := p.refuseUnderHardPressure(ctx, "job-1"); err != nil {
		t.Fatalf("a reading older than the bound counts as unknown: %v", err)
	}
	if !strings.Contains(log.String(), "too old") {
		t.Fatalf("the log must say why the create goes through: %q", log.String())
	}
}

// Rounds start, claiming their windows, but die before they probe.
func TestRefuseEndsWhenRoundsStartButDie(t *testing.T) {
	p, _, clk, _ := refuseProviderAt(t)
	ctx := context.Background()
	for i := 0; i < 48*12; i++ {
		clk.advance(hostgc.Interval)
		p.housekeep(ctx, "CreateInstance") // the stubbed start runs no round
	}
	if err := p.refuseUnderHardPressure(ctx, "job-1"); err != nil {
		t.Fatalf("a 48 hour old reading must not refuse: %v", err)
	}
}

// Rounds probe, but die before they store a result: the last one that says a round
// tried is from an earlier episode.
func TestRefuseNeedsARecentRoundResult(t *testing.T) {
	p, fake, clk, _ := refuseProviderAt(t)
	clk.advance(48 * time.Hour)
	labels := hostgc.OwnedLabels(p.controllerID, hostgc.RoleProbeResult)
	labels[probeLabelLevel] = string(hostgc.LevelHard)
	name := hostgc.ProbeResultName(p.controllerID, hostgc.Window(clk.now()))
	if won, err := p.createOwned(context.Background(), name, p.cfg.RunnerImage, labels); err != nil || !won {
		t.Fatalf("store the probe: %v, %v", won, err)
	}
	if n := len(ownedContainers(t, fake, hostgc.RoleResult)); n != 1 {
		t.Fatalf("%d results, want the old one", n)
	}
	if err := p.refuseUnderHardPressure(context.Background(), "job-1"); err != nil {
		t.Fatalf("a 48 hour old round result must not refuse: %v", err)
	}
}

// Under continuing hard pressure every round probes again, so refusing never lapses,
// even at the largest gap between two readings that hostGCPressureMaxAge allows for.
func TestRefuseHoldsWhileRoundsKeepReadingHard(t *testing.T) {
	p, fake, clk, _ := refuseProviderAt(t)
	ctx := context.Background()
	for i := 0; i < 24; i++ {
		clk.advance(2*hostgc.Interval - time.Second)
		if err := p.refuseUnderHardPressure(ctx, "job-1"); err == nil {
			t.Fatalf("round %d: continuing hard pressure must keep refusing", i)
		}
		// A peer's round holds the guard, then the own round runs before its reading lands.
		clk.advance(2 * hostgc.RoundDeadline)
		if err := p.refuseUnderHardPressure(ctx, "job-1"); err == nil {
			t.Fatalf("round %d: rounds still running must not end the refusal", i)
		}
		if s := runRound(t, p, fake, clk); s["probe"] != "fresh" || s["pressure"] != "hard" {
			t.Fatalf("round %d under hard pressure must probe again: %v", i, s)
		}
	}
}

func TestRefuseFailsOpenWithoutTheDaemonsTime(t *testing.T) {
	p, fake, _ := refuseProvider(t)
	fake.InfoErr = errors.New("daemon busy")
	if err := p.refuseUnderHardPressure(context.Background(), "job-1"); err != nil {
		t.Fatalf("an age that cannot be told must fail open: %v", err)
	}
}

// The daemon's clock was set back by a month after the reading.
func TestRefuseFailsOpenOnAReadingFromTheFuture(t *testing.T) {
	p, _, clk, _ := refuseProviderAt(t)
	clk.advance(-31 * 24 * time.Hour)
	if err := p.refuseUnderHardPressure(context.Background(), "job-1"); err != nil {
		t.Fatalf("a reading from the future must not refuse for a month: %v", err)
	}
}

// renewOwned replaces this controller's only container of role with one created now.
func renewOwned(t *testing.T, p *Provider, fake *docker.FakeClient, role, name string) {
	t.Helper()
	ctx := context.Background()
	list := ownedContainers(t, fake, role)
	if len(list) != 1 {
		t.Fatalf("%d containers of %s, want 1", len(list), role)
	}
	if n, err := p.removeByID(ctx, list); err != nil || n != 1 {
		t.Fatalf("remove the %s: %d, %v", role, n, err)
	}
	if won, err := p.createOwned(ctx, name, p.cfg.RunnerImage, list[0].Labels); err != nil || !won {
		t.Fatalf("create the %s: %v, %v", role, won, err)
	}
}

// The reading and the round result each count for 34 minutes (docs/config-reference.md)
// on both sides of the daemon's clock, however recent the other one is.
func TestRefuseChecksTheAgeOfTheReadingAndOfTheResult(t *testing.T) {
	const bound = 34 * time.Minute
	for name, tt := range map[string]struct {
		since  time.Duration // from the aged container's creation to now
		refuse bool
	}{
		"at the bound":                {bound, true},
		"past the bound":              {bound + time.Second, false},
		"from the future, at bound":   {-bound, true},
		"from the future, past bound": {-bound - time.Second, false},
	} {
		for _, aged := range []string{"reading", "result"} {
			t.Run(aged+" "+name, func(t *testing.T) {
				p, fake, clk, _ := refuseProviderAt(t)
				clk.advance(tt.since)
				w := hostgc.Window(clk.now())
				if aged == "reading" {
					renewOwned(t, p, fake, hostgc.RoleResult, hostgc.ResultName(p.controllerID, w))
				} else {
					renewOwned(t, p, fake, hostgc.RoleProbeResult, hostgc.ProbeResultName(p.controllerID, w))
				}
				if err := p.refuseUnderHardPressure(context.Background(), "job-1"); (err != nil) != tt.refuse {
					t.Fatalf("err = %v, want refused: %t", err, tt.refuse)
				}
			})
		}
	}
}

// The last whole round tried under soft pressure; the next one read hard and died
// before its result. No round has tried to help against hard pressure yet.
func TestRefuseNeedsARoundThatTriedUnderHardPressure(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	p.cfg.HostGC.HardPressureAction = config.HardPressureActionRefuse
	w.avail = availSoft
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"pressure": "soft", "reclaim": reclaimTried})
	clk.advance(hostgc.Interval)
	labels := hostgc.OwnedLabels(p.controllerID, hostgc.RoleProbeResult)
	labels[probeLabelLevel] = string(hostgc.LevelHard)
	name := hostgc.ProbeResultName(p.controllerID, hostgc.Window(clk.now()))
	if won, err := p.createOwned(context.Background(), name, p.cfg.RunnerImage, labels); err != nil || !won {
		t.Fatalf("store the probe: %v, %v", won, err)
	}
	if err := p.refuseUnderHardPressure(context.Background(), "job-1"); err != nil {
		t.Fatalf("a round that tried under soft pressure must not refuse: %v", err)
	}
}

func TestRefuseFailsCreateUnderHardPressureAfterARoundTried(t *testing.T) {
	p, _, s := refuseProvider(t)
	wantSummary(t, s, map[string]string{"pressure": "hard", "reclaim": reclaimTried})
	err := p.refuseUnderHardPressure(context.Background(), "job-1")
	if err == nil {
		t.Fatal("want the create refused")
	}
	for _, want := range []string{"job-1", "hard disk pressure", "both filesystem", "bytes free", "GARM retries"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "build cache") {
		t.Errorf("error %q names an empty build cache", err)
	}
}

func TestRefuseNamesALargeBuildCache(t *testing.T) {
	p, fake, clk, w := newActProvider(t)
	p.cfg.HostGC.HardPressureAction = config.HardPressureActionRefuse
	w.avail = availHard
	fake.BuildCacheBytes = 3 << 30 // about 3.9 GB of the 4.1 GB filesystem is used
	runRound(t, p, fake, clk)
	err := p.refuseUnderHardPressure(context.Background(), "job-1")
	if err == nil || !strings.Contains(err.Error(), "build cache") {
		t.Fatalf("err = %v, want the build cache named", err)
	}
}

func TestRefuseFailsOpen(t *testing.T) {
	ctx := context.Background()
	t.Run("log action", func(t *testing.T) {
		p, _, _ := refuseProvider(t)
		p.cfg.HostGC.HardPressureAction = config.HardPressureActionLog
		if err := p.refuseUnderHardPressure(ctx, "job-1"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("no pressure", func(t *testing.T) {
		p, fake, clk, _ := newActProvider(t)
		p.cfg.HostGC.HardPressureAction = config.HardPressureActionRefuse
		runRound(t, p, fake, clk)
		if err := p.refuseUnderHardPressure(ctx, "job-1"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("soft pressure", func(t *testing.T) {
		p, fake, clk, w := newActProvider(t)
		p.cfg.HostGC.HardPressureAction = config.HardPressureActionRefuse
		w.avail = availSoft
		runRound(t, p, fake, clk)
		if err := p.refuseUnderHardPressure(ctx, "job-1"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("unreadable state", func(t *testing.T) {
		p, fake, _ := refuseProvider(t)
		fake.ContainerListErr = errors.New("daemon busy")
		if err := p.refuseUnderHardPressure(ctx, "job-1"); err != nil {
			t.Fatalf("a read error must fail open: %v", err)
		}
	})
	t.Run("a round that did not try", func(t *testing.T) {
		p, fake, clk, w := newActProvider(t)
		p.cfg.HostGC.HardPressureAction = config.HardPressureActionRefuse
		w.avail = availHard
		fake.ImageListErr = errors.New("daemon busy")
		s := runRound(t, p, fake, clk)
		if s["reclaim"] != reclaimReadFailed || s["pressure"] != "hard" {
			t.Fatalf("summary = %v", s)
		}
		if err := p.refuseUnderHardPressure(ctx, "job-1"); err != nil {
			t.Fatalf("a round that did not try must not refuse: %v", err)
		}
	})
	t.Run("log mode", func(t *testing.T) {
		p, fake, clk, w := newActProvider(t)
		p.cfg.HostGC.Mode = config.HostGCModeLog
		p.cfg.HostGC.HardPressureAction = config.HardPressureActionRefuse
		w.avail = availHard
		runRound(t, p, fake, clk)
		if err := p.refuseUnderHardPressure(ctx, "job-1"); err != nil {
			t.Fatalf("a log-mode round never tries, so nothing is refused: %v", err)
		}
	})
}

func TestHardKnownReading(t *testing.T) {
	for _, tt := range []struct {
		level, err string
		want       bool
	}{
		{"hard", "", true},
		{"hard", "no_space", true},
		{"hard", "helper", false},
		{"soft", "", false},
		{"unknown", "", false},
		{"", "", false},
	} {
		got := hardKnownReading(map[string]string{probeLabelLevel: tt.level, probeLabelError: tt.err})
		if got != tt.want {
			t.Errorf("hardKnownReading(%s, %s) = %v, want %v", tt.level, tt.err, got, tt.want)
		}
	}
}
