package topology

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/errdefs"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

const testSlotVolume = "garm-dind-slot-repo-0011aabb-0"

func slotIdentity(controllerID string, index int) spec.DindSlotIdentity {
	return spec.DindSlotIdentity{
		ControllerID:  controllerID,
		RepoKey:       "example-repo-0123456789abcdef",
		RepoURLDigest: "deadbeefdeadbeef",
		PoolKey:       "0011aabb",
		StorageDriver: "overlay2",
		DindMode:      "privileged-sidecar",
		Index:         index,
	}
}

func seedSlotVolume(t *testing.T, fake *docker.FakeClient, name string, labels map[string]string) {
	t.Helper()
	if _, err := fake.VolumeCreate(context.Background(), volume.CreateOptions{Name: name, Labels: labels}); err != nil {
		t.Fatalf("seed slot VolumeCreate returned unexpected error: %v", err)
	}
}

// seedSlotContainer seeds a job-scoped container of role that mounts the slot, as a
// lease, a sidecar or a scrub helper of instance name.
func seedSlotContainer(t *testing.T, fake *docker.FakeClient, name, instance, nonce, role, slot string) string {
	t.Helper()
	labels := identityFor(instance).ContainerLabels(role, time.Now())
	labels[spec.LabelCreateNonce] = nonce
	labels[spec.LabelDindSlot] = slot
	resp, err := fake.ContainerCreate(context.Background(), &container.Config{Labels: labels}, &container.HostConfig{
		Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: slot, Target: "/var/lib/docker"}},
	}, nil, nil, name)
	if err != nil {
		t.Fatalf("seed %s ContainerCreate returned unexpected error: %v", role, err)
	}
	fake.SetState(resp.ID, "running", false)
	return resp.ID
}

func TestCreateSlotLeaseWinsAndMountsSlotReadOnly(t *testing.T) {
	m, fake := newManager(t)
	name := spec.DindSlotLeaseName(testSlotVolume)

	id, won, err := m.CreateSlotLease(context.Background(), name, "docker:dind", map[string]string{"k": "v"}, testSlotVolume)
	if err != nil || !won || id == "" {
		t.Fatalf("CreateSlotLease = (%q, %v, %v), want an ID, won, nil", id, won, err)
	}
	inspected, err := fake.ContainerInspect(context.Background(), id)
	if err != nil || inspected.State == nil || !inspected.State.Running {
		t.Fatalf("lease is not running: %v", err)
	}
	c := fake.Created[len(fake.Created)-1]
	if len(c.Mounts) != 1 || c.Mounts[0].Source != testSlotVolume || !c.Mounts[0].ReadOnly {
		t.Errorf("lease mounts = %+v, want the slot read-only", c.Mounts)
	}
	if c.NetworkMode != "none" {
		t.Errorf("lease network = %q, want none", c.NetworkMode)
	}
}

func TestCreateSlotLeaseConflictIsNotWon(t *testing.T) {
	m, _ := newManager(t)
	name := spec.DindSlotLeaseName(testSlotVolume)
	if _, won, err := m.CreateSlotLease(context.Background(), name, "docker:dind", nil, testSlotVolume); err != nil || !won {
		t.Fatalf("first CreateSlotLease = (%v, %v), want won", won, err)
	}
	id, won, err := m.CreateSlotLease(context.Background(), name, "docker:dind", nil, testSlotVolume)
	if err != nil || won || id != "" {
		t.Errorf("second CreateSlotLease = (%q, %v, %v), want not won with no error", id, won, err)
	}
}

func TestCreateSlotLeaseStartFailureRemovesTheLease(t *testing.T) {
	m, fake := newManager(t)
	fake.StartErr = errors.New("start failed")
	_, won, err := m.CreateSlotLease(context.Background(), spec.DindSlotLeaseName(testSlotVolume), "docker:dind", nil, testSlotVolume)
	if err == nil || won {
		t.Fatalf("CreateSlotLease = (%v, %v), want an error", won, err)
	}
	if countContainers(t, fake) != 0 {
		t.Errorf("a lease that failed to start was left behind")
	}
	if len(fake.KeptVolumes) != 0 {
		t.Errorf("the lease was removed without its anonymous volume: %v", fake.KeptVolumes)
	}
}

func TestRemoveSlotContainerRemovesItsAnonymousVolume(t *testing.T) {
	m, fake := newManager(t)
	id, won, err := m.CreateSlotLease(context.Background(), spec.DindSlotLeaseName(testSlotVolume), "docker:dind", nil, testSlotVolume)
	if err != nil || !won {
		t.Fatalf("CreateSlotLease = (%v, %v), want won", won, err)
	}
	if err := m.RemoveSlotContainer(context.Background(), id); err != nil {
		t.Fatalf("RemoveSlotContainer returned unexpected error: %v", err)
	}
	if countContainers(t, fake) != 0 || len(fake.KeptVolumes) != 0 {
		t.Errorf("containers = %d, kept volumes = %v; want the lease gone with its anonymous volume",
			countContainers(t, fake), fake.KeptVolumes)
	}
}

func TestOtherSlotReferencesExcludesSelfAndOtherVolumes(t *testing.T) {
	m, fake := newManager(t)
	self := seedSlotContainer(t, fake, "lease", "job-1", "n1", spec.RoleDindSlotLease, testSlotVolume)
	seedSlotContainer(t, fake, "unrelated", "job-2", "n2", spec.RoleDind, "another-volume")

	others, err := m.OtherSlotReferences(context.Background(), testSlotVolume, self)
	if err != nil || len(others) != 0 {
		t.Fatalf("OtherSlotReferences = (%v, %v), want none", others, err)
	}

	seedSlotContainer(t, fake, "intruder", "job-3", "n3", spec.RoleDind, testSlotVolume)
	others, err = m.OtherSlotReferences(context.Background(), testSlotVolume, self)
	if err != nil || !slices.Equal(others, []string{"intruder"}) {
		t.Errorf("OtherSlotReferences = (%v, %v), want [intruder]", others, err)
	}
}

func TestListDindSlotVolumesKeepsOnlyOwnCompleteSlots(t *testing.T) {
	m, fake := newManager(t)
	seedSlotVolume(t, fake, "own", slotIdentity(testControllerID, 0).Labels(time.Now()))
	seedSlotVolume(t, fake, "foreign", slotIdentity("controller-other", 0).Labels(time.Now()))
	partial := slotIdentity(testControllerID, 1).Labels(time.Now())
	delete(partial, spec.LabelPoolKey)
	seedSlotVolume(t, fake, "partial", partial)

	refs, err := m.ListDindSlotVolumes(context.Background())
	if err != nil {
		t.Fatalf("ListDindSlotVolumes returned unexpected error: %v", err)
	}
	if len(refs) != 1 || refs[0].Name != "own" {
		t.Errorf("ListDindSlotVolumes = %+v, want only own", refs)
	}
}

// seedSlotAllocation seeds an allocation on a slot: runner, sidecar, scrub helper and
// lease, all with nonce n1. It returns the lease's ID.
func seedSlotAllocation(t *testing.T, fake *docker.FakeClient, instance string) string {
	t.Helper()
	seedAllocation(t, fake, instance, time.Now(), "n1", "running")
	seedSlotContainer(t, fake, spec.DindContainerName(instance), instance, "n1", spec.RoleDind, testSlotVolume)
	seedSlotContainer(t, fake, "garm-dind-scrub-n1", instance, "n1", spec.RoleCacheHelper, testSlotVolume)
	return seedSlotContainer(t, fake, spec.DindSlotLeaseName(testSlotVolume), instance, "n1", spec.RoleDindSlotLease, testSlotVolume)
}

func leaseExists(t *testing.T, fake *docker.FakeClient) bool {
	t.Helper()
	list, err := fake.ContainerList(context.Background(), container.ListOptions{All: true})
	if err != nil {
		t.Fatalf("ContainerList returned unexpected error: %v", err)
	}
	for _, c := range list {
		if c.Labels[spec.LabelRole] == spec.RoleDindSlotLease {
			return true
		}
	}
	return false
}

// teardownPaths are the three removal paths that share removeContainers.
var teardownPaths = map[string]func(m *Manager) error{
	"TeardownAllocation": func(m *Manager) error {
		_, err := m.TeardownAllocation(context.Background(), "job-1")
		return err
	},
	"Rollback":    func(m *Manager) error { return m.Rollback(context.Background(), "job-1", "n1") },
	"TeardownAll": func(m *Manager) error { return m.TeardownAll(context.Background()) },
}

func TestTeardownReleasesSlotLeaseLast(t *testing.T) {
	for name, run := range teardownPaths {
		t.Run(name, func(t *testing.T) {
			m, fake := newManager(t)
			leaseID := seedSlotAllocation(t, fake, "job-1")
			if err := run(m); err != nil {
				t.Fatalf("%s returned unexpected error: %v", name, err)
			}
			if countContainers(t, fake) != 0 {
				t.Fatalf("%s left %d containers", name, countContainers(t, fake))
			}
			var last string
			for _, r := range fake.RemoveOrder {
				if id, ok := strings.CutPrefix(r, "container:"); ok {
					last = id
				}
			}
			if last != leaseID {
				t.Errorf("%s removed %q last, want the lease %q", name, last, leaseID)
			}
		})
	}
}

func TestTeardownKeepsSlotLeaseWhileADaemonMayRun(t *testing.T) {
	for _, stuck := range []string{spec.DindContainerName("job-1"), "garm-dind-scrub-n1"} {
		for name, run := range teardownPaths {
			t.Run(name+"/"+stuck, func(t *testing.T) {
				m, fake := newManager(t)
				seedSlotAllocation(t, fake, "job-1")
				fake.RemoveErrFunc = func(n string) error {
					if n == stuck {
						return errors.New("device or resource busy")
					}
					return nil
				}
				if err := run(m); err == nil {
					t.Fatalf("%s returned nil, want the removal error", name)
				}
				if !leaseExists(t, fake) {
					t.Errorf("%s released the slot lease while %s could not be removed", name, stuck)
				}
			})
		}
	}
}

// peerRemoving makes the daemon answer the first n removals of the container named name
// with the 409 it gives while another process is removing it, and every one if n < 0.
func peerRemoving(fake *docker.FakeClient, name string, n int) {
	fake.RemoveErrFunc = func(got string) error {
		if got != name || n == 0 {
			return nil
		}
		n--
		return errdefs.Conflict(errors.New("removal of container " + name + " is already in progress"))
	}
}

// TestTeardownWaitsForAPeersRemovalBeforeTheLease: a 409 does not mean the sidecar is
// gone, so the lease must outlive it.
func TestTeardownWaitsForAPeersRemovalBeforeTheLease(t *testing.T) {
	for name, run := range teardownPaths {
		t.Run(name, func(t *testing.T) {
			m, fake := newManager(t)
			leaseID := seedSlotAllocation(t, fake, "job-1")
			peerRemoving(fake, spec.DindContainerName("job-1"), 2)

			if err := run(m); err != nil {
				t.Fatalf("%s = %v, want success once the peer's removal is over", name, err)
			}
			if n := countContainers(t, fake); n != 0 {
				t.Fatalf("%s left %d containers", name, n)
			}
			var removed []string
			for _, r := range fake.RemoveOrder {
				if id, ok := strings.CutPrefix(r, "container:"); ok {
					removed = append(removed, id)
				}
			}
			if last := removed[len(removed)-1]; last != leaseID {
				t.Errorf("%s removed %q last, want the lease %q", name, last, leaseID)
			}
		})
	}
}

// TestTeardownGivesUpOnAStuckPeerRemoval: the wait ends at its limit or with the
// caller's context, with an error, and the lease stays because a daemon may still run.
func TestTeardownGivesUpOnAStuckPeerRemoval(t *testing.T) {
	for _, tt := range []struct {
		name       string
		wait       time.Duration
		ctxTimeout time.Duration
		wantErr    string
	}{
		{"at the limit", 10 * time.Millisecond, time.Minute, "still not removed after 10ms"},
		{"when the context ends", time.Minute, 10 * time.Millisecond, context.DeadlineExceeded.Error()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, fake := newManager(t)
			m.peerRemovalWait = tt.wait
			seedSlotAllocation(t, fake, "job-1")
			peerRemoving(fake, spec.DindContainerName("job-1"), -1)
			ctx, cancel := context.WithTimeout(context.Background(), tt.ctxTimeout)
			defer cancel()

			_, err := m.TeardownAllocation(ctx, "job-1")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), "already in progress") {
				t.Errorf("TeardownAllocation = %v, want the daemon's 409 and %q", err, tt.wantErr)
			}
			if !leaseExists(t, fake) {
				t.Error("the slot lease was released while the sidecar's removal was still in progress")
			}
		})
	}
}
