package topology

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/errdefs"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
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

// listsHookClient runs onListed once, right after the sweep's last listing of the one
// instance there is: SweepOrphans lists the volumes to find the names, then sweepInstance
// lists them again after the containers and networks.
type listsHookClient struct {
	*docker.FakeClient
	onListed func()
	lists    int
}

func (c *listsHookClient) VolumeList(ctx context.Context, opts volume.ListOptions) (volume.ListResponse, error) {
	resp, err := c.FakeClient.VolumeList(ctx, opts)
	if c.lists++; c.lists == 2 {
		c.onListed()
	}
	return resp, err
}

// TestSweepSparesACreateThatTookOverAnInFlightName is
// TestSweepSparesACreateThatTookOverTheName for an allocation without a runner that ever
// started, which the sweep judges by its created-at.
func TestSweepSparesACreateThatTookOverAnInFlightName(t *testing.T) {
	ctx := context.Background()
	peer, fake := newManager(t)
	old := time.Now().Add(-time.Hour)
	seedNetworkFor(t, fake, testControllerID, "job-1", old, "old")
	seedWorkspaceVolumeFor(t, fake, testControllerID, "job-1", old, "old")

	cli := &listsHookClient{FakeClient: fake, onListed: func() {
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

// TestSweepRemovesLeftoversWithoutAClaimNetwork: with no claim network there is no
// generation to key to, so leftovers go whatever nonce they carry.
func TestSweepRemovesLeftoversWithoutAClaimNetwork(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	for name, seedRunner := range map[string]bool{"no runner": false, "exited runner of another generation": true} {
		t.Run(name, func(t *testing.T) {
			m, fake := newManager(t)
			seedWorkspaceVolumeFor(t, fake, testControllerID, "job-1", old, "n1")
			if seedRunner {
				seedRunnerFor(t, fake, testControllerID, "job-1", old, "n2", "exited")
			}
			if err := m.SweepOrphans(context.Background()); err != nil {
				t.Fatalf("SweepOrphans returned unexpected error: %v", err)
			}
			if c, v := countContainers(t, fake), countVolumes(t, fake); c != 0 || v != 0 {
				t.Errorf("%d containers and %d volumes left, want 0 and 0", c, v)
			}
		})
	}
}

// TestSweepSparesARunnerStartedAfterItsListing: a slow create starts its runner after the
// sweep listed the allocation without one. Nothing of that allocation may go.
func TestSweepSparesARunnerStartedAfterItsListing(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	for _, state := range []string{"running", "paused", "restarting"} {
		t.Run(state, func(t *testing.T) {
			_, fake := newManager(t)
			seedNetworkFor(t, fake, testControllerID, "job-1", old, "n1")
			seedWorkspaceVolumeFor(t, fake, testControllerID, "job-1", old, "n1")
			cli := &listsHookClient{FakeClient: fake, onListed: func() {
				seedRunnerFor(t, fake, testControllerID, "job-1", time.Now(), "n1", state)
				seedDindSidecarFor(t, fake, testControllerID, "job-1", time.Now(), "n1")
			}}
			if err := New(cli, testControllerID).SweepOrphans(context.Background()); err != nil {
				t.Fatalf("SweepOrphans returned unexpected error: %v", err)
			}
			if c, n, v := countContainers(t, fake), countNetworks(t, fake), countVolumes(t, fake); c != 2 || n != 1 || v != 1 {
				t.Errorf("the sweep touched a live allocation: %d containers, %d networks and %d volumes left, want 2, 1 and 1", c, n, v)
			}
			if len(fake.RemoveOrder) != 0 {
				t.Errorf("the sweep removed %v", fake.RemoveOrder)
			}
		})
	}
}

// TestSweepRemovesOldLeftoversBesideANewerRunner: only a runner of the judged generation
// stops the sweep. A newer create's running runner keeps its own resources and does not
// shield what the old generation left.
func TestSweepRemovesOldLeftoversBesideANewerRunner(t *testing.T) {
	ctx := context.Background()
	m, fake := newManager(t)
	old := time.Now().Add(-time.Hour)
	seedNetworkFor(t, fake, testControllerID, "job-1", old, "old")
	seedWorkspaceVolumeFor(t, fake, testControllerID, "job-1", old, "old")
	cli := &listsHookClient{FakeClient: fake, onListed: func() {
		if err := m.bestEffortRemoveOwnNetwork(ctx, "old"); err != nil {
			t.Errorf("removing the old claim: %v", err)
		}
		seedAllocation(t, fake, "job-1", time.Now(), "new", "running")
	}}
	if err := New(cli, testControllerID).SweepOrphans(ctx); err != nil {
		t.Fatalf("SweepOrphans returned unexpected error: %v", err)
	}
	if c, n := countContainers(t, fake), countNetworks(t, fake); c != 1 || n != 1 {
		t.Errorf("%d containers and %d networks left, want the newer create's 1 and 1", c, n)
	}
	vols := volumesSnapshot(t, fake)
	if len(vols) != 1 || vols[0].Labels[spec.LabelCreateNonce] != "new" {
		t.Errorf("%d volumes left, want only the newer create's workspace", len(vols))
	}
}

// TestSweepStopsWhenItCannotListAgain: without the fresh list a running runner would go
// unseen, so the sweep reports the error and removes nothing.
func TestSweepStopsWhenItCannotListAgain(t *testing.T) {
	_, fake := newManager(t)
	old := time.Now().Add(-time.Hour)
	seedNetworkFor(t, fake, testControllerID, "job-1", old, "n1")
	seedWorkspaceVolumeFor(t, fake, testControllerID, "job-1", old, "n1")
	boom := errors.New("daemon busy")
	cli := &listsHookClient{FakeClient: fake, onListed: func() { fake.ContainerListErr = boom }}

	if err := New(cli, testControllerID).SweepOrphans(context.Background()); !errors.Is(err, boom) {
		t.Errorf("SweepOrphans = %v, want the list failure", err)
	}
	if n, v := countNetworks(t, fake), countVolumes(t, fake); n != 1 || v != 1 {
		t.Errorf("%d networks and %d volumes left, want 1 and 1", n, v)
	}
}

// TestDeleteAndRescueRemoveARunningRunner: only the sweep spares a running runner.
func TestDeleteAndRescueRemoveARunningRunner(t *testing.T) {
	for name, run := range teardownPaths {
		t.Run(name, func(t *testing.T) {
			m, fake := newManager(t)
			seedAllocation(t, fake, "job-1", time.Now(), "n1", "running")
			if err := run(m); err != nil {
				t.Fatalf("%s = %v", name, err)
			}
			if c, n, v := countContainers(t, fake), countNetworks(t, fake), countVolumes(t, fake); c+n+v != 0 {
				t.Errorf("%s left %d containers, %d networks and %d volumes", name, c, n, v)
			}
		})
	}
}
