package topology

import (
	"context"
	"errors"
	"fmt"
	"strings"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/logging"
)

// exitMessageTailLimit caps the log tail in RunnerExit.Message, in bytes. GARM stores
// the message in its database and prints it in garm-cli's event list.
const exitMessageTailLimit = 1000

var (
	// ErrRunnerNotExited reports that the container is not in an exited state.
	ErrRunnerNotExited = errors.New("runner container has not exited")
	// ErrRunnerRemoved reports that the container is gone or being removed, so its
	// exit is a teardown's doing.
	ErrRunnerRemoved = errors.New("runner container was removed")
)

// RunnerExit is how a runner container ended. Its log tail is already screened.
type RunnerExit struct {
	exitCode   int
	oomKilled  bool
	finishedAt string
	phase      string
	tail       runnerTail
}

// DescribeRunnerExit reads why the runner container id exited, within
// exitReportTimeout. Unreadable logs leave the phase unknown and are not an error. A
// container that is still up, or gone, yields ErrRunnerNotExited or ErrRunnerRemoved.
func DescribeRunnerExit(ctx context.Context, cli docker.Client, id string) (RunnerExit, error) {
	ctx, cancel := context.WithTimeout(ctx, exitReportTimeout)
	defer cancel()

	info, err := cli.ContainerInspect(ctx, id)
	if cerrdefs.IsNotFound(err) {
		return RunnerExit{}, ErrRunnerRemoved
	}
	if err != nil {
		return RunnerExit{}, fmt.Errorf("inspecting the runner container: %w", err)
	}
	if info.ContainerJSONBase == nil || info.State == nil {
		return RunnerExit{}, errors.New("the daemon returned no state for the runner container")
	}
	switch info.State.Status {
	case "removing", "dead":
		return RunnerExit{}, ErrRunnerRemoved
	case "exited":
	default:
		return RunnerExit{}, ErrRunnerNotExited
	}

	exit := RunnerExit{
		exitCode:   info.State.ExitCode,
		oomKilled:  info.State.OOMKilled,
		finishedAt: info.State.FinishedAt,
		phase:      phaseUnknown,
	}
	tty := info.Config != nil && info.Config.Tty
	if tail, err := New(cli, "").runnerLogTail(ctx, id, tty); err == nil {
		exit.tail, exit.phase = tail, tail.phase
	}
	return exit, nil
}

// Normal reports whether the runner ended as an ephemeral runner should: its job
// completed and it exited cleanly.
func (e RunnerExit) Normal() bool {
	return e.exitCode == 0 && !e.oomKilled && e.phase == phaseJobCompleted
}

// Message describes the exit in one bounded line with no credential in it, for GARM's
// instance events.
func (e RunnerExit) Message() string {
	var b strings.Builder
	fmt.Fprintf(&b, "runner exited with code %d", e.exitCode)
	if e.oomKilled {
		b.WriteString(" (out of memory)")
	}
	switch e.phase {
	case phaseBeforeListening:
		b.WriteString(" before it was listening for jobs")
	case phaseListeningNoJob:
		b.WriteString(" after it was listening for jobs, before a job started")
	case phaseJobStarted:
		b.WriteString(" after a job started")
	case phaseJobCompleted:
		b.WriteString(" after its job completed")
	}
	if e.finishedAt != "" {
		fmt.Fprintf(&b, ", at %s", e.finishedAt)
	}
	if tail := e.newestLines(); tail != "" {
		b.WriteString("; last output: " + tail)
	}
	if e.tail.withheld > 0 {
		fmt.Fprintf(&b, " (lines withheld: %d)", e.tail.withheld)
	}
	return b.String()
}

// newestLines joins the newest non-empty lines of the tail that fit in
// exitMessageTailLimit, oldest first.
func (e RunnerExit) newestLines() string {
	const sep = " | "
	joined := ""
	for i := len(e.tail.lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(e.tail.lines[i])
		if line == "" || line == logging.WithheldLine {
			continue
		}
		if len(line)+len(sep)+len(joined) > exitMessageTailLimit {
			break
		}
		if joined != "" {
			line += sep + joined
		}
		joined = line
	}
	return joined
}
