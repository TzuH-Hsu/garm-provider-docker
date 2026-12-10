package topology

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A never-started runner past the in-flight deadline is a create that outlived the
// window ADR-007's wipe holds assume; the sweep's warning names the likely cause.
func TestSweepWarnsOnANeverStartedRunnerPastTheDeadline(t *testing.T) {
	m, fake := newManager(t)
	logs := captureLogs(t)
	old := time.Now().Add(-time.Hour)
	seedNetworkFor(t, fake, testControllerID, "job-1", old, "n1")
	seedRunnerFor(t, fake, testControllerID, "job-1", old, "n1", "created")

	if err := m.SweepOrphans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if countContainers(t, fake) != 0 {
		t.Fatal("the abandoned allocation must be torn down")
	}
	if !strings.Contains(logs.String(), "runner_bootstrap_timeout") {
		t.Fatalf("the sweep's warning must name runner_bootstrap_timeout:\n%s", logs.String())
	}
}

func TestSweepDoesNotWarnWithoutARunner(t *testing.T) {
	m, fake := newManager(t)
	logs := captureLogs(t)
	seedNetworkFor(t, fake, testControllerID, "job-1", time.Now().Add(-time.Hour), "n1")
	if err := m.SweepOrphans(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "runner_bootstrap_timeout") {
		t.Fatal("an allocation without a runner is not a slow create")
	}
}
