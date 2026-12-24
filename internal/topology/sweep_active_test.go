package topology

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/errdefs"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
)

// TestSweepSkipsLiveRunnerInAnyState pins that a runner the daemon still holds as
// live is never swept, whatever its age. Neither clock fits it: FinishedAt is zero
// or dates from an earlier run, and the created-at deadline only bounds a create.
func TestSweepSkipsLiveRunnerInAnyState(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	tests := []struct {
		name        string
		state       string
		hasFinished bool
	}{
		{name: "paused, never restarted", state: "paused"},
		{name: "paused after an earlier run", state: "paused", hasFinished: true},
		{name: "restarting after an earlier run", state: "restarting", hasFinished: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, fake := newManager(t)
			seedNetworkFor(t, fake, testControllerID, "job-1", old, "n1")
			id := seedRunnerFor(t, fake, testControllerID, "job-1", old, "n1", tt.state)
			if tt.hasFinished {
				fake.SetFinishedAt(id, old)
			}

			if err := m.SweepOrphans(context.Background()); err != nil {
				t.Fatalf("SweepOrphans returned unexpected error: %v", err)
			}
			if countContainers(t, fake) != 1 || countNetworks(t, fake) != 1 {
				t.Errorf("sweep tore down a %s runner's allocation: %d containers, %d networks",
					tt.state, countContainers(t, fake), countNetworks(t, fake))
			}
		})
	}
}

// TestSweepKeepsAllocationWhenRunnerInspectFails pins that a failed inspect defers
// the decision: the sweep cannot read FinishedAt or the exit details, so it reports
// the error and a later sweep tears the allocation down.
func TestSweepKeepsAllocationWhenRunnerInspectFails(t *testing.T) {
	m, spy := newSpyManager(t)
	seedAllocation(t, spy.FakeClient, "job-1", time.Now().Add(-time.Hour), "n1", "exited")
	spy.InspectErr = errors.New("simulated inspect failure")

	err := m.SweepOrphans(context.Background())
	if err == nil || !strings.Contains(err.Error(), "simulated inspect failure") {
		t.Fatalf("SweepOrphans error = %v, want the inspect failure", err)
	}
	if countContainers(t, spy.FakeClient) != 1 || countNetworks(t, spy.FakeClient) != 1 {
		t.Fatal("sweep tore down an allocation whose runner it could not inspect")
	}

	spy.InspectErr = nil
	if err := m.SweepOrphans(context.Background()); err != nil {
		t.Fatalf("second SweepOrphans returned unexpected error: %v", err)
	}
	if countContainers(t, spy.FakeClient) != 0 || countNetworks(t, spy.FakeClient) != 0 {
		t.Error("the next sweep did not tear down the exited allocation")
	}
}

// TestSweepAgesAllocationWhenRunnerAlreadyGone pins a runner removed between the
// list and the inspect: there is nothing to defer, so the rest of the allocation is
// aged by its created-at.
func TestSweepAgesAllocationWhenRunnerAlreadyGone(t *testing.T) {
	m, spy := newSpyManager(t)
	seedAllocation(t, spy.FakeClient, "job-1", time.Now().Add(-time.Hour), "n1", "exited")
	spy.InspectErr = errdefs.NotFound(errors.New("no such container"))

	if err := m.SweepOrphans(context.Background()); err != nil {
		t.Fatalf("SweepOrphans returned unexpected error: %v", err)
	}
	if countNetworks(t, spy.FakeClient) != 0 {
		t.Error("sweep left the allocation of a runner that is already gone")
	}
}

// logsHookClient runs onLogs once, when the sweep reads an exited runner's log tail:
// after it decided to tear the allocation down and before the teardown starts.
type logsHookClient struct {
	*docker.FakeClient
	onLogs func()
}

func (c *logsHookClient) ContainerLogs(ctx context.Context, id string, opts container.LogsOptions) (io.ReadCloser, error) {
	if fn := c.onLogs; fn != nil {
		c.onLogs = nil
		fn()
	}
	return c.FakeClient.ContainerLogs(ctx, id, opts)
}

// TestSweepSparesACreateThatTookOverTheName: after the sweep's decision, DeleteInstance
// removes the old allocation and a new create claims its name. The sweep judged only the
// old generation, so the create in progress must keep its resources.
func TestSweepSparesACreateThatTookOverTheName(t *testing.T) {
	ctx := context.Background()
	peer, fake := newManager(t)
	old := time.Now().Add(-time.Hour)
	seedNetworkFor(t, fake, testControllerID, "job-1", old, "old")
	seedWorkspaceVolumeFor(t, fake, testControllerID, "job-1", old, "old")
	fake.SetFinishedAt(seedRunnerFor(t, fake, testControllerID, "job-1", old, "old", "exited"), old)

	cli := &logsHookClient{FakeClient: fake, onLogs: func() {
		if _, err := peer.TeardownAllocation(ctx, "job-1"); err != nil {
			t.Errorf("DeleteInstance's teardown: %v", err)
		}
		if _, dup, err := peer.CreateClaimNetwork(ctx, identityFor("job-1"), "new", false); dup != nil || err != nil {
			t.Errorf("the new claim: %v, %v", dup, err)
		}
		if err := peer.CreateWorkspaceVolume(ctx, identityFor("job-1"), "new"); err != nil {
			t.Errorf("the new workspace: %v", err)
		}
	}}
	if err := New(cli, testControllerID).SweepOrphans(ctx); err != nil {
		t.Fatalf("SweepOrphans returned unexpected error: %v", err)
	}
	if n, v := countNetworks(t, fake), countVolumes(t, fake); n != 1 || v != 1 {
		t.Errorf("the sweep removed a create in progress: %d networks and %d volumes left, want 1 and 1", n, v)
	}
}

// TestSweepRemovesAnOldRunnerBesideANewerClaim: the runner of an older generation, whose
// removal failed while its network's did not, goes without the newer claim.
func TestSweepRemovesAnOldRunnerBesideANewerClaim(t *testing.T) {
	m, fake := newManager(t)
	old := time.Now().Add(-time.Hour)
	fake.SetFinishedAt(seedRunnerFor(t, fake, testControllerID, "job-1", old, "old", "exited"), old)
	seedNetworkFor(t, fake, testControllerID, "job-1", time.Now(), "new")

	if err := m.SweepOrphans(context.Background()); err != nil {
		t.Fatalf("SweepOrphans returned unexpected error: %v", err)
	}
	if c, n := countContainers(t, fake), countNetworks(t, fake); c != 0 || n != 1 {
		t.Errorf("%d containers and %d networks left, want 0 and 1", c, n)
	}
}
