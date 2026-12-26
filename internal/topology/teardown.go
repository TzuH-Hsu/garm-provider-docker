package topology

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// filtersForNonce selects this controller's managed resources carrying one
// create-nonce.
func filtersForNonce(controllerID, nonce string) filters.Args {
	return filters.NewArgs(
		filters.Arg("label", spec.LabelManaged+"=true"),
		filters.Arg("label", spec.LabelControllerID+"="+controllerID),
		filters.Arg("label", spec.LabelCreateNonce+"="+nonce),
	)
}

// TeardownAllocation removes instanceName's current generation for this controller:
// runner, DinD sidecar, job-scoped volumes, then the job network last (ADR-004,
// Teardown order). If a claim network exists, resources carrying another create-nonce
// are left alone, so a same-name create that claims a new generation mid-teardown
// survives. If none exists, everything under the name is a leftover to reap, except what
// carries the nonce of a claim made since (ADR-004, Teardown scope). NotFound is
// tolerated at every step, and a failed removal does not stop the rest: errors are
// joined. found reports whether anything existed to remove, so DeleteInstance can return
// exit 30 when the instance is already gone. Cache and diagnostic volumes are never
// matched.
func (m *Manager) TeardownAllocation(ctx context.Context, instanceName string) (found bool, err error) {
	return m.teardownGeneration(ctx, m.instanceScopedFilter(instanceName), false)
}

// TeardownAllocationReportingIO is TeardownAllocation that first logs, before any
// container stops, the exit details of a runner that is not running
// (reportStoppedRunners) and each DinD sidecar's block-device writes and images
// (ADR-006, phase 0). The reports are best-effort and time-bounded: they never change
// what is removed, and their failures are logged, not returned. The orphan sweep does
// not use it, since it runs inside other instances' creates and must not slow them, and
// it logs its own line about an exited runner.
func (m *Manager) TeardownAllocationReportingIO(ctx context.Context, instanceName string) (found bool, err error) {
	return m.teardownGeneration(ctx, m.instanceScopedFilter(instanceName), true)
}

// TeardownAll removes every job-scoped resource this controller owns, in the same
// order, for the RemoveAllInstances rescue. Unlike TeardownAllocation it is not scoped
// to a generation, so it removes live allocations too: a scoped pass skips an older
// generation's residue while a newer generation holds the claim network (ADR-004,
// Teardown scope). Cache and diagnostic volumes
// are never matched. Per-resource errors are joined and the teardown continues.
func (m *Manager) TeardownAll(ctx context.Context) error {
	f := spec.MatchPredicateFilters(m.controllerID)
	scope := &teardownScope{m: m, mode: teardownModeAll}
	_, err := m.runTeardown(ctx, f, scope)
	return err
}

// Rollback is CreateInstance's creation guard (ADR-004): it removes only the resources
// carrying this attempt's nonce, in the same order, so a concurrent peer's are never
// touched.
func (m *Manager) Rollback(ctx context.Context, instanceName, nonce string) error {
	scope := &teardownScope{m: m, mode: teardownModeExact, exact: nonce}
	_, err := m.runTeardown(ctx, m.instanceScopedNonceFilter(instanceName, nonce), scope)
	return err
}

// teardownGeneration tears down what f matches, scoped to the generation each
// instance's claim network holds now. That read happens once, before anything is
// removed.
func (m *Manager) teardownGeneration(ctx context.Context, f filters.Args, reportOnDelete bool) (bool, error) {
	captured, err := m.claimNoncesByInstance(ctx, f)
	if err != nil {
		return false, err
	}
	scope := &teardownScope{m: m, mode: teardownModeGeneration, captured: captured, reportOnDelete: reportOnDelete}
	return m.runTeardown(ctx, f, scope)
}

// runTeardown removes what f matches and scope allows, in the order ADR-004 requires
// (Teardown order). scope re-checks the labels in hand before each removal. With
// scope.spareActiveRunner it removes nothing if a runner scope allows is active, or if
// that cannot be read.
func (m *Manager) runTeardown(ctx context.Context, f filters.Args, scope *teardownScope) (bool, error) {
	var (
		found bool
		errs  []error
	)

	list, err := m.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		errs = append(errs, fmt.Errorf("failed to list containers for teardown: %w", err))
		list = nil // the SDK can return part of a list it could not decode
	}
	if scope.spareActiveRunner {
		if err != nil {
			return false, errors.Join(errs...)
		}
		if active, err := scope.hasActiveRunner(ctx, list); err != nil || active {
			return false, err
		}
	}

	// Containers first: the daemon rejects removing a network with active endpoints or
	// a volume a container references.
	cFound, cErr := m.removeContainers(ctx, list, scope)
	found = found || cFound
	if cErr != nil {
		errs = append(errs, cErr)
	}

	vFound, vErr := m.removeVolumes(ctx, f, scope)
	found = found || vFound
	if vErr != nil {
		errs = append(errs, vErr)
	}

	// Network last: it is the claim marker, and while it exists a same-name create
	// cannot claim a new generation and create volumes this teardown would delete.
	nFound, nErr := m.removeNetworks(ctx, f, scope)
	found = found || nFound
	if nErr != nil {
		errs = append(errs, nErr)
	}

	return found, errors.Join(errs...)
}

// removeContainers stops then force-removes the containers of list that scope allows.
// Removal reaps a container's anonymous volumes; named ones are left for removeVolumes.
func (m *Manager) removeContainers(ctx context.Context, list []container.Summary, scope *teardownScope) (bool, error) {
	// Runner before sidecar, DinD slot leases last (ADR-004, Teardown order).
	sort.SliceStable(list, func(i, j int) bool {
		return roleRank(list[i].Labels) < roleRank(list[j].Labels)
	})

	var (
		found bool
		errs  []error
		// daemonLeft holds the instances whose sidecar or slot helper could not be
		// removed: a daemon may still run on the slot, so their leases stay.
		daemonLeft = map[string]bool{}
	)
	// These read exit state, logs and cgroup counters that stopping or removing takes
	// away, so they run before any container stops.
	m.reportStoppedRunners(ctx, list, scope)
	m.newDindIOReporter(ctx, list, scope).reportAll(ctx, list, scope)
	for _, c := range list {
		inst := c.Labels[spec.LabelInstanceName]
		ok, err := scope.mayRemove(ctx, c.Labels)
		if err != nil {
			errs = append(errs, err)
			if runsSlotDaemon(c.Labels) {
				daemonLeft[inst] = true
			}
			continue
		}
		if !ok {
			continue
		}
		found = true
		if c.Labels[spec.LabelRole] == spec.RoleDindSlotLease && daemonLeft[inst] {
			slog.WarnContext(ctx, "teardown: keeping the DinD slot lease, because a container that may run a daemon on the slot could not be removed; a later teardown or sweep releases it",
				"instance", inst, "resource", "container", "container_id", c.ID, "dind_slot", c.Labels[spec.LabelDindSlot])
			continue
		}
		if err := m.stopAndRemove(ctx, c.ID); err != nil {
			errs = append(errs, err)
			if runsSlotDaemon(c.Labels) {
				daemonLeft[inst] = true
			}
		}
	}
	return found, errors.Join(errs...)
}

// stopAndRemove stops a container gracefully, within its own StopTimeout, then
// force-removes it. The stop is best-effort: the forced remove reaps a still-running
// container regardless.
func (m *Manager) stopAndRemove(ctx context.Context, id string) error {
	_ = m.cli.ContainerStop(ctx, id, container.StopOptions{})
	if err := m.removeContainer(ctx, id); err != nil {
		return fmt.Errorf("failed to remove container %s: %w", id, err)
	}
	return nil
}

// removeContainer force-removes a container and returns nil only once it is gone. The
// daemon answers 409 while another process, such as a sweep in a concurrent create, is
// removing the same container. That is not yet a removal: a sidecar's daemon may still
// run, and the caller releases its slot lease next. So a 409 is retried, for at most
// peerRemovalWait. The retry also takes over if the other removal fails, and that limit
// ends it too if it hangs.
func (m *Manager) removeContainer(ctx context.Context, id string) error {
	err := m.forceRemove(ctx, id)
	if !cerrdefs.IsConflict(err) {
		return err
	}
	waitCtx, cancel := context.WithTimeout(ctx, m.peerRemovalWait)
	defer cancel()
	poll := time.NewTicker(peerRemovalPoll)
	defer poll.Stop()
	for {
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return errors.Join(err, ctx.Err())
			}
			return fmt.Errorf("still not removed after %s: %w", m.peerRemovalWait, err)
		case <-poll.C:
		}
		retryErr := m.forceRemove(waitCtx, id)
		if retryErr != nil && waitCtx.Err() != nil {
			continue // cut off by the limit: report the daemon's last answer
		}
		if !cerrdefs.IsConflict(retryErr) {
			return retryErr
		}
		err = retryErr
	}
}

// forceRemove asks the daemon once to remove a container. One that is gone is a success.
func (m *Manager) forceRemove(ctx context.Context, id string) error {
	err := m.cli.ContainerRemove(ctx, id, container.RemoveOptions{Force: true, RemoveVolumes: true})
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}

// runsSlotDaemon reports whether a job-scoped container can run a dockerd on a DinD
// slot: the sidecar, or the quarantine helper that scrubs the slot (ADR-006). While one
// may still exist, the slot's lease must not be released.
func runsSlotDaemon(labels map[string]string) bool {
	switch labels[spec.LabelRole] {
	case spec.RoleDind, spec.RoleCacheHelper:
		return true
	}
	return false
}

func (m *Manager) removeNetworks(ctx context.Context, f filters.Args, scope *teardownScope) (bool, error) {
	list, err := m.cli.NetworkList(ctx, network.ListOptions{Filters: f})
	if err != nil {
		return false, fmt.Errorf("failed to list networks for teardown: %w", err)
	}
	var (
		found bool
		errs  []error
	)
	for _, n := range list {
		ok, err := scope.mayRemove(ctx, n.Labels)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue
		}
		found = true
		if err := m.cli.NetworkRemove(ctx, n.ID); err != nil && !cerrdefs.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("failed to remove network %s: %w", n.ID, err))
		}
	}
	return found, errors.Join(errs...)
}

func (m *Manager) removeVolumes(ctx context.Context, f filters.Args, scope *teardownScope) (bool, error) {
	list, err := m.cli.VolumeList(ctx, volume.ListOptions{Filters: f})
	if err != nil {
		return false, fmt.Errorf("failed to list volumes for teardown: %w", err)
	}
	var (
		found bool
		errs  []error
	)
	for _, v := range list.Volumes {
		if v == nil {
			continue
		}
		ok, err := scope.mayRemove(ctx, v.Labels)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !ok {
			continue
		}
		found = true
		if err := m.cli.VolumeRemove(ctx, v.Name, true); err != nil && !cerrdefs.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("failed to remove volume %s: %w", v.Name, err))
		}
	}
	return found, errors.Join(errs...)
}

// teardownMode selects a teardownScope's nonce gating.
type teardownMode int

const (
	// teardownModeExact removes only resources carrying one create-nonce (Rollback).
	teardownModeExact teardownMode = iota
	// teardownModeGeneration removes each instance's generation as of teardown start or,
	// if it had no claim network then, its leftovers (TeardownAllocation, SweepOrphans).
	teardownModeGeneration
	// teardownModeAll ignores the create-nonce (TeardownAll).
	teardownModeAll
)

// teardownScope is the gate every teardown removal passes through. Checking the labels
// in hand means a resource that slipped a coarse Docker filter, or whose generation
// changed since the list, is not removed.
type teardownScope struct {
	m    *Manager
	mode teardownMode

	// exact is the required create-nonce in teardownModeExact.
	exact string

	// captured maps instance name to the create-nonce its claim network held at
	// teardown start, or that the sweep judged, in teardownModeGeneration. It is fixed
	// then, so a later claim under a new nonce is never authorized for removal.
	captured map[string]string

	// reportOnDelete asks removeContainers to log stopped runners' exits and DinD
	// sidecars' IO first. Only TeardownAllocationReportingIO sets it.
	reportOnDelete bool

	// spareActiveRunner makes runTeardown remove nothing if a runner it may remove is
	// active in its own container list. Only the sweep sets it: a create can start its
	// runner after the sweep listed the allocation.
	spareActiveRunner bool
}

// hasActiveRunner reports whether list holds an active runner that s may remove.
func (s *teardownScope) hasActiveRunner(ctx context.Context, list []container.Summary) (bool, error) {
	for _, c := range list {
		if c.Labels[spec.LabelRole] != spec.RoleRunner || !isActiveRunnerState(c.State) {
			continue
		}
		if ok, err := s.mayRemove(ctx, c.Labels); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// mayRemove reports whether a teardown may remove a resource with these labels: the
// ADR-004 ownership predicate, then the mode's nonce check. Generation mode may read
// the live claim nonce, which is where an error comes from.
func (s *teardownScope) mayRemove(ctx context.Context, labels map[string]string) (bool, error) {
	if !spec.MatchesPredicate(labels, s.m.controllerID) {
		return false, nil
	}
	nonce := labels[spec.LabelCreateNonce]

	switch s.mode {
	case teardownModeExact:
		return nonce == s.exact, nil
	case teardownModeAll:
		// The ownership predicate is the only gate.
		return true, nil
	}

	// teardownModeGeneration.
	inst := labels[spec.LabelInstanceName]
	if gen, ok := s.captured[inst]; ok {
		// Remove only the captured generation, claim network included. A generation
		// that claimed the name mid-teardown has another nonce.
		return nonce == gen, nil
	}
	// No claim network at start: no generation to key to, so this is a leftover to
	// reap, unless a generation has since claimed the name. Read per decision, not per
	// phase, so a claim made after this phase's list is still protected.
	liveNonce, live, err := s.m.liveClaimNonce(ctx, inst)
	if err != nil {
		return false, err
	}
	if live && liveNonce != "" && nonce == liveNonce {
		return false, nil
	}
	return true, nil
}

// claimNoncesByInstance maps each instance name in f to the create-nonce its claim
// network holds. A network without one maps to "", which still keeps the instance out
// of mayRemove's fallback.
func (m *Manager) claimNoncesByInstance(ctx context.Context, f filters.Args) (map[string]string, error) {
	list, err := m.cli.NetworkList(ctx, network.ListOptions{Filters: f})
	if err != nil {
		return nil, fmt.Errorf("failed to list claim networks for teardown scoping: %w", err)
	}
	out := map[string]string{}
	for _, n := range list {
		if !spec.MatchesPredicate(n.Labels, m.controllerID) {
			continue
		}
		if n.Labels[spec.LabelResource] != spec.ResourceJobNetwork {
			continue
		}
		if inst := n.Labels[spec.LabelInstanceName]; inst != "" {
			out[inst] = n.Labels[spec.LabelCreateNonce]
		}
	}
	return out, nil
}

// liveClaimNonce reads the create-nonce instanceName's claim network holds now. The
// bool reports whether one exists.
func (m *Manager) liveClaimNonce(ctx context.Context, instanceName string) (string, bool, error) {
	f := m.instanceScopedFilter(instanceName)
	f.Add("label", spec.LabelResource+"="+spec.ResourceJobNetwork)
	list, err := m.cli.NetworkList(ctx, network.ListOptions{Filters: f})
	if err != nil {
		return "", false, fmt.Errorf("failed to read live claim nonce for %q: %w", instanceName, err)
	}
	nonce, live := m.claimNonceIn(list)
	return nonce, live, nil
}

// claimNonceIn returns the create-nonce of the claim network in one instance's networks.
// The bool reports whether there is one.
func (m *Manager) claimNonceIn(networks []network.Summary) (string, bool) {
	for _, n := range networks {
		if spec.MatchesPredicate(n.Labels, m.controllerID) && n.Labels[spec.LabelResource] == spec.ResourceJobNetwork {
			return n.Labels[spec.LabelCreateNonce], true
		}
	}
	return "", false
}

// roleRank orders containers for teardown: runner, DinD sidecar, anything else, and a
// DinD slot lease last, so a slot is never released while a daemon may run on it
// (ADR-006, Lease).
func roleRank(labels map[string]string) int {
	switch labels[spec.LabelRole] {
	case spec.RoleRunner:
		return 0
	case spec.RoleDind:
		return 1
	case spec.RoleDindSlotLease:
		return 3
	default:
		return 2
	}
}
