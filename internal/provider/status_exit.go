package provider

import (
	"context"
	"errors"
	"log/slog"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/metadata"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/topology"
)

// exitWatchWindow is how long after its start a detached watcher keeps waiting for a
// runner that never became idle to exit. It covers the image entrypoint's waits for the
// credentials and for Docker, whose failures come after the default timeout_seconds, but
// not all of the externals cache wait, which starts after them and can take 10 minutes
// itself. It bounds how long a process holding the instance token lives for a runner that
// never comes up (ADR-002, Status reporting).
const exitWatchWindow = config.MaxStatusReportTimeoutSeconds * time.Second

// runnerExitSettle is how long the detached watcher waits after a runner stopped before
// it reads why. A teardown stops the container and then removes it, so a runner that is
// gone by then was deleted and did not fail. A variable so tests can shorten it.
var runnerExitSettle = 3 * time.Second

// exitWaitBackoff is the first pause between two attempts to wait for a runner's exit.
// It doubles up to exitWaitBackoffMax. A variable so tests can shorten it.
var exitWaitBackoff = time.Second

const exitWaitBackoffMax = 30 * time.Second

// readinessBackoffMax is the longest pause while the runner may still come up: a longer
// one could use up what is left of timeout_seconds after the daemon is back.
const readinessBackoffMax = 5 * time.Second

// statusWatchBounds returns when a detached watcher started at now stops waiting for
// the runner's exit, and when it must have ended whatever is still in flight.
func statusWatchBounds(now, deadline time.Time) (exitUntil, hardStop time.Time) {
	exitUntil = now.Add(exitWatchWindow)
	if deadline.After(exitUntil) {
		exitUntil = deadline
	}
	return exitUntil, exitUntil.Add(statusWatchGrace)
}

// reportRunnerExit tells GARM why the runner exited, as a message on a repeated
// installing status. handled is false when the container is in fact still up. A runner
// that was deleted, or whose job completed, is not reported. stopped means that the
// daemon has already said that the container stopped; without it, a state that cannot be
// read also returns false.
//
// The status is never failed or terminated: both are final in GARM, and neither gets a
// dead runner removed any sooner (ADR-002, Status reporting).
func (p *Provider) reportRunnerExit(ctx context.Context, r *metadata.StatusReporter, req statusWatchRequest, settle time.Duration, stopped bool) (handled bool) {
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
	case err != nil && !stopped:
		slog.WarnContext(ctx, "status watcher: cannot read whether the runner stopped",
			"instance", req.Instance, "error", req.redact(err.Error()))
		return false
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

// waitThroughRestarts repeats waitRunnerListening as needed. A log stream ends when the
// runner stops, but also when the daemon restarts, which the runner outlives under
// live-restore. So when a stream ends and the runner is still up, or the daemon does not
// answer, it waits again until the deadline; the logs are read from their start each
// time. exited is true when the runner did stop, and that is then reported.
func (p *Provider) waitThroughRestarts(ctx context.Context, r *metadata.StatusReporter, req statusWatchRequest, settle time.Duration) (ok, viaProcess, exited bool, err error) {
	for backoff := exitWaitBackoff; ; backoff = min(2*backoff, readinessBackoffMax) {
		ok, viaProcess, err = p.waitRunnerListening(ctx, req.ContainerID, time.Until(req.Deadline))
		if !errors.Is(err, errLogStreamEnded) && !errors.Is(err, errRunnerStateUnread) {
			return ok, viaProcess, false, err
		}
		if p.reportRunnerExit(ctx, r, req, settle, false) {
			return false, viaProcess, true, err
		}
		left := time.Until(req.Deadline)
		if left <= 0 {
			return false, viaProcess, false, context.DeadlineExceeded
		}
		select {
		case <-ctx.Done():
			return false, viaProcess, false, ctx.Err()
		case <-time.After(min(backoff, left)):
		}
	}
}

// watchForExit waits until the given time for a runner that never became idle to exit,
// and reports it. It holds one blocking request to the daemon and no log stream. A wait
// that fails, as when the daemon restarts, is repeated with a growing pause.
func (p *Provider) watchForExit(ctx context.Context, r *metadata.StatusReporter, req statusWatchRequest, until time.Time) {
	waitCtx, cancel := context.WithDeadline(ctx, until)
	defer cancel()

	warned := false
	for backoff := exitWaitBackoff; ; backoff = min(2*backoff, exitWaitBackoffMax) {
		statusCh, errCh := p.cli.ContainerWait(waitCtx, req.ContainerID, container.WaitConditionNotRunning)
		select {
		case <-waitCtx.Done():
			return
		case err := <-errCh:
			if waitCtx.Err() != nil {
				return
			}
			if cerrdefs.IsNotFound(err) {
				slog.InfoContext(ctx, "status watcher: the runner was removed; nothing to report", "instance", req.Instance)
				return
			}
			if !warned {
				warned = true
				slog.WarnContext(ctx, "status watcher: cannot wait for the runner to exit; retrying until the watch ends",
					"instance", req.Instance, "error", req.redact(err.Error()))
			}
		case <-statusCh:
			if p.reportRunnerExit(ctx, r, req, runnerExitSettle, true) {
				return
			}
		}
		select {
		case <-waitCtx.Done():
			return
		case <-time.After(backoff):
		}
	}
}
