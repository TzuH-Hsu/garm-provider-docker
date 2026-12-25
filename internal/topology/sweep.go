package topology

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// SweepOrphans tears down this controller's abandoned allocations, as sweepInstance
// decides them, logging an exited runner's exit details first (reportExitedRunner). It
// runs at the start of CreateInstance and in ListInstances, since there is no
// background process (ADR-004, Orphan sweep). Every query is label-scoped to this
// controller. A per-instance error is logged and joined, and the sweep continues.
func (m *Manager) SweepOrphans(ctx context.Context) error {
	names, err := m.enumerateInstanceNames(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for name := range names {
		swept, err := m.sweepInstance(ctx, name)
		if err != nil {
			slog.WarnContext(ctx, "orphan sweep of instance failed", "instance", name, "error", err)
			errs = append(errs, err)
			continue
		}
		if swept {
			slog.InfoContext(ctx, "orphan sweep tore down abandoned allocation", "instance", name)
		}
	}
	return errors.Join(errs...)
}

// sweepInstance tears instanceName's allocation down if it is abandoned, and reports
// whether anything was removed:
//
//   - a running, paused or restarting runner is an active allocation, at any age;
//   - a runner that exited is aged from State.FinishedAt against exitedGrace;
//   - otherwise (no runner, one never started, or no readable FinishedAt) the allocation is
//     aged from its youngest created-at against inflightGrace, and skipped if it has none.
//
// A failed runner inspect returns the error and removes nothing, leaving the decision to
// a later sweep.
func (m *Manager) sweepInstance(ctx context.Context, instanceName string) (bool, error) {
	f := m.instanceScopedFilter(instanceName)

	containers, err := m.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return false, fmt.Errorf("sweep: failed to list containers for %q: %w", instanceName, err)
	}
	networks, err := m.cli.NetworkList(ctx, network.ListOptions{Filters: f})
	if err != nil {
		return false, fmt.Errorf("sweep: failed to list networks for %q: %w", instanceName, err)
	}
	vols, err := m.cli.VolumeList(ctx, volume.ListOptions{Filters: f})
	if err != nil {
		return false, fmt.Errorf("sweep: failed to list volumes for %q: %w", instanceName, err)
	}

	var (
		hasResource      bool
		hasActiveRunner  bool
		neverStarted     bool
		hasExitedRunner  bool
		exitedFinishedAt time.Time
		latestExited     exitedRunner
		youngest         time.Time
		haveYoungest     bool
	)
	note := func(labels map[string]string) {
		if !spec.MatchesPredicate(labels, m.controllerID) {
			return
		}
		hasResource = true
		if t, ok := parseCreatedAt(labels); ok && (!haveYoungest || t.After(youngest)) {
			youngest, haveYoungest = t, true
		}
	}

	for _, c := range containers {
		note(c.Labels)
		if !spec.MatchesPredicate(c.Labels, m.controllerID) || c.Labels[spec.LabelRole] != spec.RoleRunner {
			continue
		}
		if isActiveRunnerState(c.State) {
			hasActiveRunner = true
			continue
		}
		if c.State == container.StateCreated {
			neverStarted = true
		}
		// The list summary has no FinishedAt. Track the latest across any runners.
		info, fa, ok, err := m.runnerFinishedAt(ctx, c.ID)
		if err != nil {
			return false, fmt.Errorf("sweep: failed to inspect runner %s of %q: %w", c.ID, instanceName, err)
		}
		if ok {
			if !hasExitedRunner || fa.After(exitedFinishedAt) {
				exitedFinishedAt, hasExitedRunner = fa, true
				latestExited = exitedRunner{summary: c, info: info}
			}
		}
	}
	for _, n := range networks {
		note(n.Labels)
	}
	for _, v := range vols.Volumes {
		if v != nil {
			note(v.Labels)
		}
	}

	claimNonce, claimed := m.claimNonceIn(networks)

	if !hasResource {
		return false, nil // nothing for this instance name
	}
	if hasActiveRunner {
		return false, nil // active allocation, never sweep
	}

	if hasExitedRunner {
		if m.now().Sub(exitedFinishedAt) < m.exitedGrace {
			return false, nil // just finished: do not race GARM's own delete
		}
		// It exited on its own and GARM has not deleted it: record why while the
		// container still holds its exit state and logs.
		m.reportExitedRunner(ctx, latestExited, containers)
		// The runner is what was judged. If an earlier removal of it failed but that of
		// its network did not, the claim network is a newer create's.
		return m.teardownJudged(ctx, instanceName, latestExited.summary.Labels[spec.LabelCreateNonce], claimed)
	}

	// No runner with an exit time: an in-flight or never-completed create, whose
	// deadline must exceed every create phase.
	if !haveYoungest {
		return false, nil // cannot age, so skip
	}
	if m.now().Sub(youngest) < m.inflightGrace {
		return false, nil // too recent: a peer's still-in-progress create
	}
	if neverStarted {
		// A runner that was created but never started past the in-flight deadline: the
		// create outlived the window that ADR-007's wipe holds assume.
		slog.WarnContext(ctx, "sweep: tearing down an allocation whose runner was created but never started within the in-flight create deadline; check that the pool's runner_bootstrap_timeout is at most this deadline",
			"instance", instanceName, "deadline", m.inflightGrace)
	}

	return m.teardownJudged(ctx, instanceName, claimNonce, claimed)
}

// teardownJudged tears down the generation of instanceName that the sweep judged: nonce,
// or, if the sweep saw no claim network, every leftover that no live claim covers.
// TeardownAllocation would read the claim nonce again, and a create that claimed the name
// after the sweep's decision would lose its resources (ADR-004, Teardown scope). If the
// judged generation's runner has started since the sweep listed it, nothing is removed.
func (m *Manager) teardownJudged(ctx context.Context, instanceName, nonce string, claimed bool) (bool, error) {
	scope := &teardownScope{m: m, mode: teardownModeGeneration, spareActiveRunner: true}
	if claimed {
		scope.captured = map[string]string{instanceName: nonce}
	}
	return m.runTeardown(ctx, m.instanceScopedFilter(instanceName), scope)
}

// isActiveRunnerState reports whether the daemon still holds a runner in state as live.
// Paused and restarting runners have no FinishedAt from this run, and can hold a job.
func isActiveRunnerState(state string) bool {
	switch state {
	case container.StateRunning, container.StatePaused, container.StateRestarting:
		return true
	}
	return false
}

// runnerFinishedAt returns a runner's inspect and State.FinishedAt. The bool is false
// when the runner is already gone or the time is absent, zero or unparseable. Any other
// inspect failure is returned as an error.
func (m *Manager) runnerFinishedAt(ctx context.Context, containerID string) (container.InspectResponse, time.Time, bool, error) {
	inspected, err := m.cli.ContainerInspect(ctx, containerID)
	if cerrdefs.IsNotFound(err) {
		return container.InspectResponse{}, time.Time{}, false, nil
	}
	if err != nil {
		return container.InspectResponse{}, time.Time{}, false, err
	}
	if inspected.State == nil {
		return container.InspectResponse{}, time.Time{}, false, nil
	}
	raw := inspected.State.FinishedAt
	if raw == "" {
		return container.InspectResponse{}, time.Time{}, false, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || t.IsZero() || t.Year() <= 1 {
		return container.InspectResponse{}, time.Time{}, false, nil
	}
	return inspected, t, true, nil
}

// enumerateInstanceNames returns the distinct instance names across this controller's
// job-scoped containers, networks and volumes, so an allocation is considered whether
// or not its runner still exists.
func (m *Manager) enumerateInstanceNames(ctx context.Context) (map[string]struct{}, error) {
	f := spec.MatchPredicateFilters(m.controllerID)
	names := map[string]struct{}{}

	add := func(labels map[string]string) {
		if !spec.MatchesPredicate(labels, m.controllerID) {
			return
		}
		if name := labels[spec.LabelInstanceName]; name != "" {
			names[name] = struct{}{}
		}
	}

	containers, err := m.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return nil, fmt.Errorf("sweep: failed to list containers: %w", err)
	}
	for _, c := range containers {
		add(c.Labels)
	}

	networks, err := m.cli.NetworkList(ctx, network.ListOptions{Filters: f})
	if err != nil {
		return nil, fmt.Errorf("sweep: failed to list networks: %w", err)
	}
	for _, n := range networks {
		add(n.Labels)
	}

	vols, err := m.cli.VolumeList(ctx, volume.ListOptions{Filters: f})
	if err != nil {
		return nil, fmt.Errorf("sweep: failed to list volumes: %w", err)
	}
	for _, v := range vols.Volumes {
		if v != nil {
			add(v.Labels)
		}
	}

	return names, nil
}

// parseCreatedAt reads the created-at label. The bool reports whether it was present
// and well-formed.
func parseCreatedAt(labels map[string]string) (time.Time, bool) {
	raw := labels[spec.LabelCreatedAt]
	if raw == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}
