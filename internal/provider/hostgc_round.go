package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/logging"
)

// HostGCRoundArg is the hidden first argument that makes the provider binary run one
// detached host GC round (ADR-007). Like StatusWatcherArg, GARM never passes
// arguments, and the request arrives on stdin.
const HostGCRoundArg = "__garm-provider-docker-host-gc-round"

const (
	// maxHostGCRoundRequestBytes bounds the request read from stdin.
	maxHostGCRoundRequestBytes = 64 << 10

	// hostGCResultReserve is the part of the round's time kept for writing its result:
	// the work context ends this long before the deadline.
	hostGCResultReserve = 30 * time.Second

	// hostGCRoundSlack is how far a request's deadline may lie beyond RoundDeadline,
	// for the time between the caller computing it and the round reading it.
	hostGCRoundSlack = time.Minute
)

// Exit codes of a round process and of `host-gc run`.
const (
	hostGCExitOK      = 0
	hostGCExitRequest = 2
	hostGCExitDaemon  = 3
	hostGCExitTimeout = 4
)

// hostGCRoundRequest is everything a detached round needs. It travels over the
// round's private stdin pipe, like the status watcher's request.
type hostGCRoundRequest struct {
	ConfigPath   string            `json:"config_path"`
	ControllerID string            `json:"controller_id"`
	Window       int64             `json:"window"`
	Deadline     time.Time         `json:"deadline"`
	LogFile      string            `json:"log_file,omitempty"`
	LogLevel     string            `json:"log_level,omitempty"`
	ProxyEnv     map[string]string `json:"proxy_env,omitempty"`
}

// validate rejects a malformed request, or one whose deadline is past or further out
// than a round may run.
func (r hostGCRoundRequest) validate(now time.Time) error {
	switch {
	case r.ConfigPath == "" || !filepath.IsAbs(r.ConfigPath):
		return errors.New("host GC round request needs an absolute config path")
	case r.ControllerID == "":
		return errors.New("host GC round request has no controller ID")
	case !r.Deadline.After(now):
		return errors.New("host GC round deadline already passed")
	case r.Deadline.After(now.Add(hostgc.RoundDeadline + hostGCRoundSlack)):
		return errors.New("host GC round deadline is beyond the round's limit")
	}
	return nil
}

// RunHostGCRound is the detached round's entry point (main.go dispatches to it on
// HostGCRoundArg). The caller already claimed the window. It returns the exit code.
func RunHostGCRound(in io.Reader) int {
	raw, err := io.ReadAll(io.LimitReader(in, maxHostGCRoundRequestBytes))
	if err != nil {
		return hostGCExitRequest
	}
	var req hostGCRoundRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return hostGCExitRequest
	}
	if err := req.validate(time.Now()); err != nil {
		return hostGCExitRequest
	}
	defer installFileLogger(req.LogFile, req.LogLevel).Close()
	if err := applyProxyEnv(req.ProxyEnv); err != nil {
		return hostGCExitRequest
	}
	return runHostGCProcess(req, false, io.Discard)
}

// RunHostGCOnce is `garm-provider-docker host-gc run`: one round in the foreground,
// for operators who run host GC from a timer. It claims the current window first; a
// window another process owns is skipped with exit 0. It shares every step with the
// detached round.
func RunHostGCOnce(configPath, controllerID string, out io.Writer) int {
	abs, err := filepath.Abs(configPath)
	if err != nil {
		fmt.Fprintf(out, "host-gc run: config path %q: %v\n", configPath, err)
		return hostGCExitRequest
	}
	req := hostGCRoundRequest{
		ConfigPath:   abs,
		ControllerID: controllerID,
		Deadline:     time.Now().Add(hostgc.RoundDeadline),
	}
	if err := req.validate(time.Now()); err != nil {
		fmt.Fprintf(out, "host-gc run: %v\n", err)
		return hostGCExitRequest
	}
	return runHostGCProcess(req, true, out)
}

// newHostGCClient creates a round's Docker client; a seam for tests.
var newHostGCClient = docker.NewMobyClient

// runHostGCProcess loads the config and runs one round under req's deadline. With
// claim, it first claims the current window, as a call does before starting a round.
// The process exits unconditionally at the deadline, whatever is still in flight.
func runHostGCProcess(req hostGCRoundRequest, claim bool, out io.Writer) int {
	timer := time.AfterFunc(time.Until(req.Deadline), func() { os.Exit(hostGCExitTimeout) })
	defer timer.Stop()

	cfg, err := config.Load(req.ConfigPath)
	if err != nil {
		slog.Error("host GC round: failed to load the provider config", "error", err)
		fmt.Fprintf(out, "host-gc: failed to load the provider config: %v\n", err)
		return hostGCExitRequest
	}
	if cfg.HostGC.EffectiveMode() == config.HostGCModeOff {
		fmt.Fprintln(out, "host-gc: [host_gc].mode is \"off\"; nothing to do")
		return hostGCExitOK
	}
	if claim && cfg.Logging.File != "" {
		defer installFileLogger(cfg.Logging.File, logging.ResolveLevel(cfg.Logging.Level).String()).Close()
	}
	cli, err := newHostGCClient(cfg.DockerHost)
	if err != nil {
		slog.Error("host GC round: failed to create the docker client", "error", err)
		fmt.Fprintf(out, "host-gc: failed to create the docker client: %v\n", err)
		return hostGCExitDaemon
	}
	p, err := New(cli, cfg, req.ControllerID, WithConfigPath(req.ConfigPath))
	if err != nil {
		fmt.Fprintf(out, "host-gc: %v\n", err)
		return hostGCExitRequest
	}
	return p.claimAndRunRound(req, claim, out)
}

// claimAndRunRound runs the round, claiming the window first when claim is set.
func (p *Provider) claimAndRunRound(req hostGCRoundRequest, claim bool, out io.Writer) int {
	ctx, cancel := context.WithDeadline(context.Background(), req.Deadline.Add(-hostGCResultReserve))
	defer cancel()
	if claim {
		o, err := p.observeNow(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "host GC round: cannot read the daemon", "error", err)
			fmt.Fprintf(out, "host-gc: cannot start a round: %v\n", err)
			return hostGCExitDaemon
		}
		won, err := p.claimHostGCRound(ctx, o)
		if errors.Is(err, errNoSpace) {
			slog.WarnContext(ctx, hostGCNoSpace+". "+hostGCNoSpaceAdvice, "error", err)
			fmt.Fprintf(out, "host-gc: %s\nhost-gc: %s, then run this again\nhost-gc: %v\n", hostGCNoSpace, hostGCNoSpaceAdvice, err)
			return hostGCExitDaemon
		}
		if err != nil {
			fmt.Fprintf(out, "host-gc: cannot claim the round: %v\n", err)
			return hostGCExitDaemon
		}
		if !won {
			fmt.Fprintf(out, "host-gc: another process owns the round of window %d; skipping\n", o.window)
			return hostGCExitOK
		}
		req.Window = o.window
	}
	if err := p.runHostGCRound(ctx, req); err != nil {
		fmt.Fprintf(out, "host-gc: round failed: %v\n", err)
		return hostGCExitDaemon
	}
	fmt.Fprintf(out, "host-gc: round of window %d done; see `garm-provider-docker host-gc status`\n", req.Window)
	return hostGCExitOK
}

// installFileLogger makes the default logger append to file at level, as normal
// provider commands do, so a line is one O_APPEND write. With no file it changes
// nothing. The returned closer is never nil.
func installFileLogger(file, level string) io.Closer {
	if file == "" {
		return io.NopCloser(nil)
	}
	logger, closer := logging.NewWithFileAt(file, logging.ParseLevel(level))
	slog.SetDefault(logger)
	return closer
}
