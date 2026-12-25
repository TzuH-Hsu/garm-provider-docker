package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/logging"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/metadata"
)

// StatusWatcherArg is the hidden first argument that makes the provider binary
// run as the detached runner status watcher instead of a GARM command. GARM
// never passes arguments to an external provider, so it cannot collide with a
// real invocation. The argument carries no secret; the request arrives on stdin.
const StatusWatcherArg = "__garm-provider-docker-status-watcher"

// maxStatusWatchRequestBytes bounds the request read from stdin (the CA bundle
// is the largest field).
const maxStatusWatchRequestBytes = 1 << 20

// statusWatchGrace is how far past its last wait the watcher may run to read why the
// runner stopped and send its final report before it exits unconditionally.
const statusWatchGrace = statusPostTimeout + 10*time.Second

// Messages the watcher records in GARM's instance event log.
const (
	statusMessageIdleViaProcess = "runner listener process is up; the runner's logs could not be read with the container's log driver (use json-file or local for exact detection)"
	statusMessageNotListening   = "runner was not listening for jobs before the status-report timeout; left installing for GARM's bootstrap timeout"
	statusMessageRunnerStopped  = "runner container stopped before it was ready for jobs"
	statusMessageUnconfirmed    = "runner could not be confirmed ready for jobs although its container has not exited; left installing for GARM's bootstrap timeout"
)

// statusWatchRequest is everything the watcher needs. It travels from
// CreateInstance to the watcher process over a private stdin pipe only — never
// argv or the environment, which other processes of the same user can read.
type statusWatchRequest struct {
	Instance      string    `json:"instance"`
	ContainerID   string    `json:"container_id"`
	DockerHost    string    `json:"docker_host"`
	CallbackURL   string    `json:"callback_url"`
	InstanceToken string    `json:"instance_token"`
	CACertBundle  []byte    `json:"ca_cert_bundle,omitempty"`
	Deadline      time.Time `json:"deadline"`

	// ProxyEnv carries the set proxyEnvVars. The watcher's environment holds only
	// watcherExecEnvVars, and without these the idle report could take a different
	// network path than the installing one. Proxy URLs can embed credentials, so they travel
	// here, not in its exec environment.
	ProxyEnv map[string]string `json:"proxy_env,omitempty"`

	// LogFile and LogLevel are the provider's [logging] file and resolved slog level,
	// both empty when no file is configured. The watcher's stdout and stderr are
	// /dev/null, so its warnings would otherwise be lost. Neither value rejects the
	// request: an unusable file sends the logs to the discarded stderr, and an unknown
	// level means info.
	LogFile  string `json:"log_file,omitempty"`
	LogLevel string `json:"log_level,omitempty"`
}

// proxyEnvVars are the variables net/http's ProxyFromEnvironment reads (the
// Docker SDK's TCP transport uses the same function). The Docker client takes
// nothing else from the environment: it is built from docker_host alone.
var proxyEnvVars = []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"}

// currentProxyEnv captures the set proxy variables of this process.
func currentProxyEnv() map[string]string {
	var env map[string]string
	for _, k := range proxyEnvVars {
		if v, ok := os.LookupEnv(k); ok {
			if env == nil {
				env = make(map[string]string, len(proxyEnvVars))
			}
			env[k] = v
		}
	}
	return env
}

// applyProxyEnv sets the carried proxy variables in this process before any HTTP client
// is used, since net/http reads them once. The environment the kernel exposes for the
// process stays the one it started with, which has no proxy variables.
func applyProxyEnv(env map[string]string) error {
	for _, k := range proxyEnvVars {
		if v, ok := env[k]; ok {
			if err := os.Setenv(k, v); err != nil {
				return err
			}
		}
	}
	return nil
}

// redact scrubs the instance token and any credentials embedded in the proxy
// URLs from s, for logging.
func (r statusWatchRequest) redact(s string) string {
	s = logging.Redact(s, r.InstanceToken)
	for _, v := range r.ProxyEnv {
		u, err := url.Parse(v)
		if err != nil || u.User == nil {
			continue
		}
		if pw, ok := u.User.Password(); ok && pw != "" {
			s = logging.Redact(s, pw)
			s = logging.Redact(s, url.QueryEscape(pw))
		}
		if name := u.User.Username(); name != "" {
			s = logging.Redact(s, u.User.String())
		}
	}
	return s
}

// validate rejects a malformed request, or one whose deadline is already past
// or further out than the largest configurable timeout allows.
func (r statusWatchRequest) validate(now time.Time) error {
	switch {
	case r.Instance == "", r.ContainerID == "", r.DockerHost == "", r.CallbackURL == "", r.InstanceToken == "":
		return errors.New("incomplete status watch request")
	case !r.Deadline.After(now):
		return errors.New("status watch deadline already passed")
	case r.Deadline.After(now.Add(config.MaxStatusReportTimeoutSeconds*time.Second + time.Minute)):
		return errors.New("status watch deadline is beyond the largest allowed timeout")
	}
	return nil
}

// statusWatcherFunc starts idle detection for one runner.
type statusWatcherFunc func(ctx context.Context, req statusWatchRequest) error

// Option customizes a Provider.
type Option func(*Provider)

// WithInProcessStatusWatcher runs idle detection synchronously inside CreateInstance,
// through the provider's own Docker client. It is for tests and embedding, where
// re-executing the binary is not possible.
func WithInProcessStatusWatcher() Option {
	return func(p *Provider) { p.spawnStatusWatcher = p.runInProcessWatcher }
}

// runInProcessWatcher runs the watcher synchronously in this process, bounded
// by the request deadline plus statusWatchGrace.
func (p *Provider) runInProcessWatcher(ctx context.Context, req statusWatchRequest) error {
	watchCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), req.Deadline.Add(statusWatchGrace))
	defer cancel()
	runStatusWatch(watchCtx, p, req, time.Time{})
	return nil
}

// Seams for tests: whether an orphaned watcher would be reaped, how a detached
// watcher is started, and what it runs.
var (
	orphanReaperCheck   = orphansAreReaped
	detachWatcher       = startDetachedWatcher
	detachedStatusWatch = runStatusWatch
)

// startStatusWatcher is the production statusWatcherFunc. It detaches the watcher when
// an orphaned process will be reaped. When PID 1 of the provider's PID namespace is not
// a known init, typically GARM in a container started without --init, a detached
// watcher would stay a zombie once it exits, so the watcher runs inside CreateInstance
// instead, bounded by timeout_seconds. On GARM versions that bound CreateInstance, that
// wait counts against the bound.
func (p *Provider) startStatusWatcher(ctx context.Context, req statusWatchRequest) error {
	if reaped, pid1 := orphanReaperCheck(); !reaped {
		slog.WarnContext(ctx, "CreateInstance: PID 1 in this PID namespace is not an init process that reaps orphans, so a detached status watcher would be left as a zombie; waiting for the runner inside CreateInstance instead. Run GARM's container with an init process (docker run --init, or init: true in Compose) to avoid this",
			"instance", req.Instance, "pid1", pid1)
		return p.runInProcessWatcher(ctx, req)
	}
	if err := detachWatcher(ctx, req); err != nil {
		return err
	}
	slog.InfoContext(ctx, "CreateInstance: started the runner status watcher; it reports installing, then idle once the runner is listening for jobs",
		"instance", req.Instance, "timeout", p.cfg.StatusReport.Timeout())
	return nil
}

// knownReapers are PID 1 process names (as /proc/1/comm shows them, at most
// 15 characters) that wait for orphaned processes they inherit.
var knownReapers = map[string]bool{
	"systemd": true, "init": true, "tini": true, "tini-static": true,
	"docker-init": true, "dumb-init": true, "catatonit": true, "s6-svscan": true,
	"runsvdir": true, "runit": true, "openrc-init": true, "supervisord": true,
	"pause": true, "launchd": true,
}

// reaperVerdict decides from PID 1's name (and whether it could be read)
// whether orphans are reaped. An unreadable /proc/1/comm (for example
// hidepid on a host) is treated as a host whose init reaps: containers, where
// the problem arises, can always read their own PID 1.
func reaperVerdict(comm string, err error) bool {
	if err != nil {
		return true
	}
	return knownReapers[strings.TrimSpace(comm)]
}

// RunStatusWatcher is the detached watcher's entry point (main.go dispatches to it on
// StatusWatcherArg). It reads the request from in, waits for the runner within the
// request's deadline, reports the outcome to GARM, and returns the process exit code.
// A runner that did not become idle is watched for its exit until exitWatchWindow. The
// context ends statusWatchGrace past the later of the two, and the process exits a
// second after that, whatever is still in flight.
func RunStatusWatcher(in io.Reader) int {
	raw, err := io.ReadAll(io.LimitReader(in, maxStatusWatchRequestBytes))
	if err != nil {
		return 2
	}
	var req statusWatchRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return 2
	}
	if err := req.validate(time.Now()); err != nil {
		return 2
	}
	defer installWatcherLogger(req).Close()
	if err := applyProxyEnv(req.ProxyEnv); err != nil {
		return 2
	}

	exitUntil, hardStop := statusWatchBounds(time.Now(), req.Deadline)
	killer := time.AfterFunc(time.Until(hardStop)+time.Second, func() { os.Exit(3) })
	defer killer.Stop()
	ctx, cancel := context.WithDeadline(context.Background(), hardStop)
	defer cancel()

	cli, err := docker.NewMobyClient(req.DockerHost)
	if err != nil {
		return 2
	}
	detachedStatusWatch(ctx, &Provider{cli: cli}, req, exitUntil)
	return 0
}

// installWatcherLogger makes the default logger append to the provider's configured
// [logging] file at its level, using the same logger as normal provider commands, so a
// line is one O_APPEND write. With no file configured it changes nothing. An unusable
// path costs one warning on the discarded stderr. The returned closer is never nil.
func installWatcherLogger(req statusWatchRequest) io.Closer {
	if req.LogFile == "" {
		return io.NopCloser(nil)
	}
	logger, closer := logging.NewWithFileAt(req.LogFile, logging.ParseLevel(req.LogLevel))
	slog.SetDefault(logger)
	return closer
}

// runStatusWatch waits until req.Deadline for the runner to come online, then reports
// idle, or records why it did not while leaving the runner installing. A runner that has
// not exited by then is watched until exitUntil. The zero exitUntil means the watch runs
// inside CreateInstance, which must not wait for anything but the runner coming online.
// Every error is logged with the token redacted.
//
// The watch ends at idle: GARM accepts the instance token only while the runner is
// pending or installing, so nothing about a later exit could be reported.
func runStatusWatch(ctx context.Context, p *Provider, req statusWatchRequest, exitUntil time.Time) {
	reporter, err := metadata.NewStatusReporter(req.CallbackURL, req.InstanceToken, req.CACertBundle)
	if err != nil {
		slog.WarnContext(ctx, "status watcher: invalid callback URL",
			"instance", req.Instance, "error", req.redact(err.Error()))
		return
	}

	if err := postStatus(ctx, reporter, metadata.RunnerStatusInstalling, statusMessageInstalling); err != nil {
		// A runner GARM still has at "pending" cannot legally move to "idle",
		// so there is nothing to gain from waiting for it.
		slog.WarnContext(ctx, "status watcher: failed to report runner status installing; not waiting for the runner",
			"instance", req.Instance, "error", req.redact(err.Error()))
		return
	}

	detached := !exitUntil.IsZero()
	settle := time.Duration(0)
	if detached {
		settle = runnerExitSettle
	}
	ok, viaProcess, exited, waitErr := p.waitThroughRestarts(ctx, reporter, req, settle)
	if exited {
		return
	}
	status, message := metadata.RunnerStatusIdle, statusMessageIdle
	switch {
	case ok && viaProcess:
		message = statusMessageIdleViaProcess
	case !ok && errors.Is(waitErr, errRunnerStopped):
		if p.reportRunnerExit(ctx, reporter, req, settle, true) {
			return
		}
		status, message = metadata.RunnerStatusInstalling, statusMessageUnconfirmed
	case !ok:
		status, message = metadata.RunnerStatusInstalling, statusMessageNotListening
	}

	if err := postStatus(ctx, reporter, status, message); err != nil {
		slog.WarnContext(ctx, "status watcher: failed to report runner status",
			"instance", req.Instance, "status", status, "error", req.redact(err.Error()))
		// After a refusal no later report can succeed. An outage passes, and the
		// runner's exit is still worth reporting then.
		if errors.Is(err, metadata.ErrStatusRefused) {
			return
		}
	} else {
		slog.InfoContext(ctx, "status watcher: reported runner status",
			"instance", req.Instance, "status", status, "detail", message, "wait_error", req.redact(fmt.Sprint(waitErr)))
	}

	if !ok && detached {
		p.watchForExit(ctx, reporter, req, exitUntil)
	}
}
