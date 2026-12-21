package provider

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/metadata"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/topology"
)

// exitWatchWindow is how long after its start a detached watcher keeps waiting for a
// runner that never became idle to exit. It covers the image entrypoint's own waits,
// whose failures come after the default timeout_seconds. It is no longer because GARM
// pools time a stuck runner out from its last status report, so a later report would
// postpone its removal by as much (ADR-002, Status reporting).
const exitWatchWindow = config.MaxStatusReportTimeoutSeconds * time.Second

// runnerExitSettle is how long the detached watcher waits after a runner stopped before
// it reads why. A teardown stops the container and then removes it, so a runner that is
// gone by then was deleted and did not fail. A variable so tests can shorten it.
var runnerExitSettle = 3 * time.Second

// reportRunnerExit tells GARM why the runner exited, as a message on a repeated
// installing status. handled is false when the container is in fact still up. A runner
// that was deleted, or whose job completed, is not reported.
//
// The status is never failed or terminated: both are final in GARM, and neither gets a
// dead runner removed any sooner (ADR-002, Status reporting).
func (p *Provider) reportRunnerExit(ctx context.Context, r *metadata.StatusReporter, req statusWatchRequest, settle time.Duration) (handled bool) {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(settle):
	}

	message := statusMessageRunnerStopped
	exit, err := topology.DescribeRunnerExit(ctx, p.cli, req.ContainerID)
	switch {
	case errors.Is(err, topology.ErrRunnerNotExited):
		return false
	case errors.Is(err, topology.ErrRunnerRemoved):
		slog.InfoContext(ctx, "status watcher: the runner was removed; nothing to report", "instance", req.Instance)
		return true
	case err != nil:
		slog.WarnContext(ctx, "status watcher: cannot read why the runner stopped",
			"instance", req.Instance, "error", req.redact(err.Error()))
	case exit.Normal():
		slog.InfoContext(ctx, "status watcher: the runner finished its job; nothing to report", "instance", req.Instance)
		return true
	default:
		message = req.redact(exit.Message())
	}

	// The exit goes to the log either way: GARM refuses the report once the token has
	// expired or the instance is idle, active or being deleted.
	if err := postStatus(ctx, r, metadata.RunnerStatusInstalling, message); err != nil {
		slog.WarnContext(ctx, "status watcher: failed to report the runner's exit",
			"instance", req.Instance, "detail", message, "error", req.redact(err.Error()))
		return true
	}
	slog.InfoContext(ctx, "status watcher: reported the runner's exit", "instance", req.Instance, "detail", message)
	return true
}

// watchForExit waits until the given time for a runner that never became idle to exit,
// and reports it. It holds one blocking request to the daemon and no log stream.
func (p *Provider) watchForExit(ctx context.Context, r *metadata.StatusReporter, req statusWatchRequest, until time.Time) {
	waitCtx, cancel := context.WithDeadline(ctx, until)
	defer cancel()

	statusCh, errCh := p.cli.ContainerWait(waitCtx, req.ContainerID, container.WaitConditionNotRunning)
	select {
	case <-waitCtx.Done():
	case err := <-errCh:
		if waitCtx.Err() == nil {
			slog.WarnContext(ctx, "status watcher: cannot wait for the runner to exit",
				"instance", req.Instance, "error", req.redact(err.Error()))
		}
	case <-statusCh:
		p.reportRunnerExit(ctx, r, req, runnerExitSettle)
	}
}
