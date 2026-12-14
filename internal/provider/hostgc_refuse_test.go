package provider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
)

// refuseProvider is an act provider with hard_pressure_action = "refuse" whose probe
// reads hard pressure, after one round that tried to reclaim.
func refuseProvider(t *testing.T) (*Provider, *docker.FakeClient, map[string]string) {
	t.Helper()
	p, fake, clk, w := newActProvider(t)
	p.cfg.HostGC.HardPressureAction = config.HardPressureActionRefuse
	w.avail = availHard
	s := runRound(t, p, fake, clk)
	return p, fake, s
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
