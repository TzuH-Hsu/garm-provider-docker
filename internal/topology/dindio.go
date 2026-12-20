package topology

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
)

// dindIOReportTimeout bounds one sidecar's IO report as a whole. The report is a
// measurement aid (ADR-006, phase 0), so on a stalled disk it gives up rather than hold
// up the teardown. Each report's budget counts from when it starts.
const dindIOReportTimeout = 4 * time.Second

// dindIOStepTimeout bounds the io.stat exec and the stats sample each. The written
// bytes come first on their own budget so a slow image probe, which talks to the
// sidecar's daemon, cannot cost them.
const dindIOStepTimeout = time.Second

// dindIORepoTimeout bounds the lookup of the runner's repository, a single
// local inspect made before any container is stopped.
const dindIORepoTimeout = time.Second

// dindIOReporter logs one line per DinD sidecar about to be torn down: how
// much the sidecar wrote to block devices over its life, and what its daemon
// holds, so an operator can compare the two (ADR-006, phase 0). It is
// best-effort and log-only; nothing it does can fail or change a teardown.
type dindIOReporter struct {
	m *Manager
	// budget is the time one report may take, counted from when it starts.
	budget time.Duration
	// stepBudget bounds the io.stat exec and the stats sample each, within
	// budget.
	stepBudget time.Duration
	repo       string
}

// newDindIOReporter returns a reporter for a teardown of list, or nil when no
// report applies: the scope does not ask for one (only DeleteInstance does) or
// the allocation has no DinD sidecar, so a non-DinD teardown does no extra
// Docker calls. The runner's repository is read here, before any container is
// stopped.
func (m *Manager) newDindIOReporter(ctx context.Context, list []container.Summary, scope *teardownScope) *dindIOReporter {
	if !scope.reportOnDelete || !hasRole(list, spec.RoleDind) {
		return nil
	}
	r := &dindIOReporter{m: m, budget: dindIOReportTimeout, stepBudget: dindIOStepTimeout}
	r.repo = r.runnerRepo(ctx, list)
	return r
}

func hasRole(list []container.Summary, role string) bool {
	for _, c := range list {
		if c.Labels[spec.LabelRole] == role {
			return true
		}
	}
	return false
}

// runnerRepo names the GitHub entity the allocation's runner registers against, from
// its environment, or "" if it cannot: the runner is gone, the inspect fails, or the
// runner uses JIT, where the provider sets none of RUNNER_ORG, RUNNER_REPO and
// RUNNER_ENTERPRISE.
func (r *dindIOReporter) runnerRepo(ctx context.Context, list []container.Summary) string {
	for _, c := range list {
		if c.Labels[spec.LabelRole] != spec.RoleRunner {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, dindIORepoTimeout)
		defer cancel()
		info, err := r.m.cli.ContainerInspect(ctx, c.ID)
		if err != nil || info.Config == nil {
			return ""
		}
		return repoFromEnv(info.Config.Env)
	}
	return ""
}

// reportAll logs the IO line for every DinD sidecar in list that scope lets the
// teardown remove. It is a no-op on a nil reporter. It must run before any container
// stops: the stats fallback depends on the runner when the sidecar shares its network
// namespace. A failed removal check is left to the removal loop to report.
func (r *dindIOReporter) reportAll(ctx context.Context, list []container.Summary, scope *teardownScope) {
	if r == nil {
		return
	}
	for _, c := range list {
		if c.Labels[spec.LabelRole] != spec.RoleDind {
			continue
		}
		if ok, err := scope.mayRemove(ctx, c.Labels); err != nil || !ok {
			continue
		}
		r.report(ctx, c)
	}
}

// report logs the IO line for the DinD sidecar c. The image probe runs last, on what is
// left of the budget, so a stalled probe costs only the image fields. Those are logged
// even when the written bytes are unknown.
func (r *dindIOReporter) report(ctx context.Context, c container.Summary) {
	ctx, cancel := context.WithTimeout(ctx, r.budget)
	defer cancel()

	attrs, netMode, err := r.identity(ctx, c)
	if err != nil {
		slog.DebugContext(ctx, "teardown: DinD sidecar IO not reported", "instance", c.Labels[spec.LabelInstanceName], "reason", err.Error())
		return
	}
	written, ok := r.writtenAttrs(ctx, c.ID, netMode)
	attrs = append(attrs, written...)
	attrs = append(attrs, r.probeAttrs(ctx, c.ID)...)
	if !ok {
		slog.WarnContext(ctx, "teardown: DinD sidecar IO unavailable", attrs...)
		return
	}
	slog.InfoContext(ctx, "teardown: DinD sidecar IO", attrs...)
}

// identity builds the log attributes that name the allocation, and returns the
// sidecar's network mode for the stats fallback. It errors when the sidecar is gone or
// not running: a stopped sidecar's cgroup, and the counters in it, no longer exist, so
// there is nothing to measure.
func (r *dindIOReporter) identity(ctx context.Context, c container.Summary) ([]any, container.NetworkMode, error) {
	info, err := r.m.cli.ContainerInspect(ctx, c.ID)
	if err != nil {
		return nil, "", fmt.Errorf("failed to inspect sidecar: %w", err)
	}
	if info.State == nil || !info.State.Running || info.HostConfig == nil {
		return nil, "", errors.New("sidecar is not running")
	}
	attrs := []any{"instance", c.Labels[spec.LabelInstanceName], "pool", c.Labels[spec.LabelPoolID]}
	if r.repo != "" {
		attrs = append(attrs, "repo", r.repo)
	}
	attrs = append(attrs, "dind_mode", spec.DindModeOf(info.HostConfig.Privileged, info.HostConfig.Runtime))
	if created, ok := parseCreatedAt(c.Labels); ok {
		attrs = append(attrs, "since_create_s", int64(r.m.now().Sub(created).Seconds()))
	}
	return attrs, info.HostConfig.NetworkMode, nil
}

// writtenAttrs returns the log attributes for the bytes the sidecar wrote, and whether
// they could be read.
func (r *dindIOReporter) writtenAttrs(ctx context.Context, id string, netMode container.NetworkMode) ([]any, bool) {
	// io.stat comes first because the stats endpoint cannot serve a privileged sidecar
	// at teardown: the sidecar joins the runner's network namespace, the daemon adds
	// network stats through that namespace's owner, and an ephemeral runner has usually
	// exited before the delete arrives.
	st, ioErr := r.readIOStat(ctx, id)
	if ioErr == nil {
		attrs := []any{"written_bytes", st.Written, "written_source", "io.stat"}
		if len(st.Devices) > 0 {
			attrs = append(attrs, "written_by_device", st.byDevice())
		}
		return attrs, true
	}
	// The fallback for when io.stat is not readable (a cgroup v1 host, a runtime that
	// virtualises cgroupfs), where the sidecar normally owns its network namespace.
	if reason := r.statsBlocked(ctx, netMode); reason != "" {
		return []any{"io_stat_error", ioErr.Error(), "stats_error", reason}, false
	}
	written, statsErr := r.statsWrittenBytes(ctx, id)
	if statsErr != nil {
		return []any{"io_stat_error", ioErr.Error(), "stats_error", statsErr.Error()}, false
	}
	return []any{"written_bytes", written, "written_source", "stats", "io_stat_error", ioErr.Error()}, true
}

// statsBlocked returns why the stats endpoint cannot sample a sidecar that joined
// another container's network namespace, or "" when the sample is worth trying. The
// daemon adds network stats through the namespace's owner and fails the whole sample
// with it: with the owner stopped the request fails with "invalid id: id is empty",
// which reads as if no container ID had been sent, and with the owner removed the
// sample comes back without blkio counters. When the owner cannot be inspected for
// another reason, the stats sample still runs and reports its own error.
func (r *dindIOReporter) statsBlocked(ctx context.Context, netMode container.NetworkMode) string {
	if !netMode.IsContainer() {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, r.stepBudget)
	defer cancel()
	info, err := r.m.cli.ContainerInspect(ctx, netMode.ConnectedContainer())
	switch {
	case cerrdefs.IsNotFound(err):
		return "skipped: the container whose network namespace the sidecar joined is gone"
	case err != nil:
		return ""
	case info.State == nil || !info.State.Running:
		return "skipped: the container whose network namespace the sidecar joined is not running"
	}
	return ""
}

// readIOStat reads the sidecar's cgroup io.stat in an exec of its own, bounded
// by stepBudget. The exec is a single file read, so it does not wait on the
// sidecar's daemon or its disk the way the image probe does.
func (r *dindIOReporter) readIOStat(ctx context.Context, id string) (ioStat, error) {
	ctx, cancel := context.WithTimeout(ctx, r.stepBudget)
	defer cancel()
	out, _, err := r.m.cli.ExecOutput(ctx, id, []string{"sh", "-c", ioStatScript})
	if err != nil {
		return ioStat{}, fmt.Errorf("failed to read io.stat: %w", err)
	}
	return parseIOStat(out)
}

// statsWrittenBytes takes one one-shot stats sample of the sidecar, bounded by
// stepBudget, and returns its cumulative block-device write bytes. It does not
// start when the report's budget is already spent.
func (r *dindIOReporter) statsWrittenBytes(ctx context.Context, id string) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("report budget spent before the stats sample: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, r.stepBudget)
	defer cancel()
	stats, err := r.m.cli.ContainerStatsOneShot(ctx, id)
	if err != nil {
		return 0, fmt.Errorf("failed to read stats: %w", err)
	}
	defer stats.Body.Close()
	return parseBlkioWriteBytes(stats.Body)
}

// probeAttrs asks the sidecar's daemon what images it holds, with what is left
// of the report's budget, and returns them as log attributes. A failed probe is
// not fatal to the line: it is reported as probe_error, so the rest of the
// line is still logged.
func (r *dindIOReporter) probeAttrs(ctx context.Context, id string) []any {
	out, code, err := r.m.cli.ExecOutput(ctx, id, []string{"sh", "-c", imageProbeScript})
	if err == nil && code != 0 {
		err = fmt.Errorf("probe exited with code %d", code)
	}
	var p imageProbe
	if err == nil {
		p, err = parseImageProbe(out)
	}
	if err != nil {
		return []any{"probe_error", err.Error()}
	}
	attrs := []any{"storage_driver", p.Driver, "image_store", p.Store, "images", p.Images, "image_bytes", p.ImageBytes}
	if p.HasContent {
		attrs = append(attrs, "content_bytes", p.ContentBytes)
	}
	return attrs
}
