package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/errdefs"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
)

// exitWatch runs the detached watcher's logic in this process against a fake
// daemon whose ContainerWait blocks until the runner stops.
type exitWatch struct {
	fake  *docker.FakeClient
	flaky *flakyClient
	id    string
	rec   *statusCallbacks
	done  chan struct{}
	stop  context.CancelFunc
}

// exitWatchOptions shapes startExitWatchWith. The watch gives up on the listening line
// after timeout and then waits for the runner to exit for up to window.
type exitWatchOptions struct {
	timeout, window time.Duration
	settle          time.Duration    // 50ms when zero
	onStatus        func(string) int // the callback's answer
	proxyEnv        map[string]string
	waitErrs        []error // what the first ContainerWait calls fail with
	inspectErr      error   // what every ContainerInspect fails with
	inspectErrs     []error // what the first ContainerInspect calls fail with
	logEnds         int     // how many of the first log streams end at once
	logErrs         []error // what the next ContainerLogs calls fail with
	inProcess       bool    // watch as CreateInstance does when it cannot detach
}

// flakyClient fails the first calls of a kind, as a restarting daemon does.
type flakyClient struct {
	*docker.FakeClient
	mu          sync.Mutex
	errs        []error
	inspectErrs []error
	logEnds     int
	logErrs     []error
	logCalls    int
}

func (c *flakyClient) ContainerLogs(ctx context.Context, id string, o container.LogsOptions) (io.ReadCloser, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logCalls++
	if c.logEnds > 0 {
		c.logEnds--
		return io.NopCloser(strings.NewReader("")), nil
	}
	if len(c.logErrs) == 0 {
		return c.FakeClient.ContainerLogs(ctx, id, o)
	}
	err := c.logErrs[0]
	c.logErrs = c.logErrs[1:]
	return nil, err
}

func (c *flakyClient) ContainerInspect(ctx context.Context, id string) (container.InspectResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.inspectErrs) == 0 {
		return c.FakeClient.ContainerInspect(ctx, id)
	}
	err := c.inspectErrs[0]
	c.inspectErrs = c.inspectErrs[1:]
	return container.InspectResponse{}, err
}

func (c *flakyClient) ContainerWait(ctx context.Context, id string, cond container.WaitCondition) (<-chan container.WaitResponse, <-chan error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.errs) == 0 {
		return c.FakeClient.ContainerWait(ctx, id, cond)
	}
	errCh := make(chan error, 1)
	errCh <- c.errs[0]
	c.errs = c.errs[1:]
	return make(chan container.WaitResponse), errCh
}

func startExitWatch(t *testing.T, timeout, window time.Duration, onStatus func(string) int) *exitWatch {
	t.Helper()
	return startExitWatchWith(t, exitWatchOptions{timeout: timeout, window: window, onStatus: onStatus})
}

func startExitWatchWith(t *testing.T, o exitWatchOptions) *exitWatch {
	t.Helper()
	prevSettle, prevBackoff := runnerExitSettle, exitWaitBackoff
	runnerExitSettle, exitWaitBackoff = 50*time.Millisecond, 5*time.Millisecond
	if o.settle > 0 {
		runnerExitSettle = o.settle
	}
	cb, rec := newStatusCallbackServer(t, o.onStatus)
	p, fake := newTestProvider(t)
	fake.WaitForExit = true
	flaky := &flakyClient{FakeClient: fake, errs: o.waitErrs, inspectErrs: o.inspectErrs, logEnds: o.logEnds, logErrs: o.logErrs}
	p.cli = flaky
	ctx, cancel := context.WithCancel(context.Background())
	w := &exitWatch{fake: fake, flaky: flaky, id: startFakeRunner(t, fake), rec: rec, done: make(chan struct{}), stop: cancel}
	fake.InspectErr = o.inspectErr
	now := time.Now()
	exitUntil := now.Add(o.window)
	if o.inProcess {
		exitUntil = time.Time{}
	}
	go func() {
		defer close(w.done)
		runStatusWatch(ctx, p, statusWatchRequest{
			Instance: "i", ContainerID: w.id, DockerHost: "unix:///unused",
			CallbackURL: cb.URL + "/api/v1/callbacks", InstanceToken: testInstanceToken,
			Deadline: now.Add(o.timeout), ProxyEnv: o.proxyEnv,
		}, exitUntil)
	}()
	t.Cleanup(func() {
		cancel()
		<-w.done
		runnerExitSettle, exitWaitBackoff = prevSettle, prevBackoff
	})
	return w
}

func (w *exitWatch) waitReports(t *testing.T, n int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); len(w.rec.seen()) < n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("reports = %v, want at least %d", w.rec.seen(), n)
		}
	}
}

func (w *exitWatch) waitDone(t *testing.T) {
	t.Helper()
	select {
	case <-w.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the watcher did not finish")
	}
}

func (w *exitWatch) exit(code int, lines ...string) {
	for _, l := range lines {
		w.fake.AppendLog(w.id, docker.LogStdout, l)
	}
	w.fake.SetExitCode(w.id, code)
	w.fake.SetState(w.id, "exited", false)
}

func wantReports(t *testing.T, rec *statusCallbacks, want string) {
	t.Helper()
	if got := strings.Join(rec.seen(), ","); got != want {
		t.Fatalf("reports = %q, want %q (last message %q)", got, want, rec.lastMessage())
	}
}

func TestStatusWatchReportsExitBeforeListening(t *testing.T) {
	w := startExitWatch(t, 30*time.Second, time.Minute, nil)
	w.waitReports(t, 1)
	w.exit(1, "[entrypoint] timed out waiting for the Docker daemon")
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing")
	msg := w.rec.lastMessage()
	for _, want := range []string{"runner exited with code 1 before it was listening for jobs", "timed out waiting for the Docker daemon"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q: %s", want, msg)
		}
	}
}

// The image's entrypoint waits up to 120 seconds for the DinD daemon, longer than the
// default timeout_seconds, so its failure comes after the watcher gave up on idle.
func TestStatusWatchReportsExitAfterListeningTimeout(t *testing.T) {
	w := startExitWatch(t, 100*time.Millisecond, time.Minute, nil)
	w.waitReports(t, 2)
	if msg := w.rec.lastMessage(); msg != statusMessageNotListening {
		t.Fatalf("message at the timeout = %q, want %q", msg, statusMessageNotListening)
	}
	w.exit(1, "[entrypoint] gave up")
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing,installing")
	if msg := w.rec.lastMessage(); !strings.Contains(msg, "runner exited with code 1 before it was listening for jobs") {
		t.Errorf("last message = %q, want the exit", msg)
	}
}

// GARM refuses the instance token once a runner is idle, so the watcher is finished
// there: it neither waits for the exit nor posts about it.
func TestStatusWatchEndsAtIdle(t *testing.T) {
	w := startExitWatch(t, 30*time.Second, time.Minute, nil)
	w.waitReports(t, 1)
	w.fake.AppendLog(w.id, docker.LogStdout, "2026-12-21 01:00:00Z: Listening for Jobs")
	w.waitDone(t)
	w.exit(1)
	time.Sleep(200 * time.Millisecond)
	wantReports(t, w.rec, "installing,idle")
}

func TestStatusWatchStaysQuietWhenTheRunnerIsDeleted(t *testing.T) {
	for _, tt := range []struct {
		name    string
		timeout time.Duration
		before  int
		want    string
	}{
		{"while waiting for the listening line", 30 * time.Second, 1, "installing"},
		{"after the listening timeout", 100 * time.Millisecond, 2, "installing,installing"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := startExitWatchWith(t, exitWatchOptions{timeout: tt.timeout, window: time.Minute, settle: time.Second})
			w.waitReports(t, tt.before)
			// Teardown stops the container and removes it a moment later. The watcher sees
			// the stop first and must not take it for an exit.
			ctx := context.Background()
			w.fake.SetExitCode(w.id, 143)
			if err := w.fake.ContainerStop(ctx, w.id, container.StopOptions{}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(200 * time.Millisecond)
			if err := w.fake.ContainerRemove(ctx, w.id, container.RemoveOptions{Force: true}); err != nil {
				t.Fatal(err)
			}
			w.waitDone(t)
			wantReports(t, w.rec, tt.want)
		})
	}
}

func TestStatusWatchStaysQuietAboutACompletedJob(t *testing.T) {
	w := startExitWatch(t, 100*time.Millisecond, time.Minute, nil)
	w.waitReports(t, 2)
	w.exit(0, "2026-12-21 01:00:00Z: Listening for Jobs", "2026-12-21 01:00:01Z: Running job: build",
		"2026-12-21 01:00:09Z: Job build completed with result: Succeeded")
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing")
}

// GARM answers 401 when the token has expired or the runner has moved on. The watcher
// drops the report after one attempt and keeps the exit in its own log.
func TestStatusWatchExitReportRefused(t *testing.T) {
	logs := captureLogs(t)
	posts := 0
	w := startExitWatch(t, 100*time.Millisecond, time.Minute, func(string) int {
		posts++
		if posts > 2 {
			return http.StatusUnauthorized
		}
		return 0
	})
	w.waitReports(t, 2)
	w.exit(1, "[entrypoint] gave up")
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing,installing")
	out := logs.String()
	for _, want := range []string{"callback endpoint returned 401", "runner exited with code 1"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, testInstanceToken) {
		t.Errorf("the log holds the instance token:\n%s", out)
	}
}

// Once GARM refuses the timeout report, no later report can succeed either.
func TestStatusWatchStopsWhenTheTimeoutReportIsRefused(t *testing.T) {
	posts := 0
	w := startExitWatch(t, 100*time.Millisecond, time.Minute, func(string) int {
		posts++
		if posts > 1 {
			return http.StatusUnauthorized
		}
		return 0
	})
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing")
}

func TestStatusWatchExitWindowIsBounded(t *testing.T) {
	start := time.Now()
	w := startExitWatch(t, 100*time.Millisecond, 400*time.Millisecond, nil)
	w.waitDone(t)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the watcher ran %v past a 400ms window", d)
	}
	wantReports(t, w.rec, "installing,installing")
}

// A stopped watcher must leave GARM's view alone: no report claims an exit.
func TestStatusWatchCancelledReportsNothing(t *testing.T) {
	w := startExitWatch(t, 100*time.Millisecond, time.Minute, nil)
	w.waitReports(t, 2)
	w.stop()
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing")
}

// A GARM restart outlasts the report's own retries. The runner's exit still has to be
// reported once GARM is back.
func TestStatusWatchContinuesAfterAFailedTimeoutReport(t *testing.T) {
	var refusing atomic.Bool
	refusing.Store(true)
	var posts atomic.Int32
	w := startExitWatch(t, 100*time.Millisecond, time.Minute, func(string) int {
		if posts.Add(1) > 1 && refusing.Load() {
			return http.StatusServiceUnavailable
		}
		return 0
	})
	const timeoutReportAttempts = 4
	w.waitReports(t, 1+timeoutReportAttempts)
	refusing.Store(false)
	time.Sleep(100 * time.Millisecond) // the watcher has the last 503 by now
	w.exit(1, "[entrypoint] gave up")
	w.waitDone(t)
	if msg := w.rec.lastMessage(); !strings.Contains(msg, "runner exited with code 1") {
		t.Errorf("last message = %q, want the exit", msg)
	}
}

// A daemon restart breaks the blocking wait, and the socket refuses connections until
// the daemon is back.
func TestStatusWatchRetriesAFailedWait(t *testing.T) {
	logs := captureLogs(t)
	down := errors.New("cannot connect to the Docker daemon")
	w := startExitWatchWith(t, exitWatchOptions{
		timeout: 100 * time.Millisecond, window: time.Minute, waitErrs: []error{down, down, down},
	})
	w.waitReports(t, 2)
	w.exit(1, "[entrypoint] gave up")
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing,installing")
	if msg := w.rec.lastMessage(); !strings.Contains(msg, "runner exited with code 1") {
		t.Errorf("last message = %q, want the exit", msg)
	}
	if n := strings.Count(logs.String(), "cannot wait for the runner to exit"); n != 1 {
		t.Errorf("%d warnings about the failed wait, want 1:\n%s", n, logs.String())
	}
}

func TestStatusWatchFailedWaitsEndWithTheWindow(t *testing.T) {
	w := startExitWatchWith(t, exitWatchOptions{
		timeout: 50 * time.Millisecond, window: 400 * time.Millisecond,
		waitErrs: slices.Repeat([]error{errors.New("cannot connect to the Docker daemon")}, 10000),
	})
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing")
}

func TestStatusWatchWaitOnARemovedRunnerEndsQuietly(t *testing.T) {
	start := time.Now()
	w := startExitWatchWith(t, exitWatchOptions{
		timeout: 50 * time.Millisecond, window: time.Minute,
		waitErrs: []error{errdefs.NotFound(errors.New("no such container"))},
	})
	w.waitDone(t)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the watcher ran %v after the runner was removed", d)
	}
	wantReports(t, w.rec, "installing,installing")
}

// The tail screen cannot know the proxy password, so the watcher redacts it itself.
func TestStatusWatchExitMessageIsRedacted(t *testing.T) {
	logs := captureLogs(t)
	const proxyCredential = "hunter2"
	w := startExitWatchWith(t, exitWatchOptions{
		timeout: 30 * time.Second, window: time.Minute,
		proxyEnv: map[string]string{"HTTPS_PROXY": "http://bob:" + proxyCredential + "@proxy.example:3128"},
	})
	w.waitReports(t, 1)
	w.exit(1, "proxy refused "+proxyCredential)
	w.waitDone(t)
	msg := w.rec.lastMessage()
	if !strings.Contains(msg, "proxy refused") {
		t.Fatalf("last message = %q, want the runner's last line", msg)
	}
	if strings.Contains(msg, proxyCredential) || strings.Contains(logs.String(), proxyCredential) {
		t.Errorf("the proxy password was not redacted: %q\n%s", msg, logs.String())
	}
}

// ContainerWait says for certain that the runner stopped, so the exit is reported even if
// its cause cannot be read.
func TestStatusWatchReportsAnExitItCannotRead(t *testing.T) {
	w := startExitWatchWith(t, exitWatchOptions{
		timeout: 100 * time.Millisecond, window: time.Minute, inspectErr: errors.New("daemon busy"),
	})
	w.waitReports(t, 2)
	w.exit(1)
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing,installing")
	if msg := w.rec.lastMessage(); msg != statusMessageRunnerStopped {
		t.Errorf("last message = %q, want %q", msg, statusMessageRunnerStopped)
	}
}

// A log stream also ends when the daemon restarts, and with live-restore the runner
// outlives that. Nothing is reported until the daemon says what became of it.
func TestStatusWatchOutlivesADaemonRestart(t *testing.T) {
	down := errors.New("cannot connect to the Docker daemon")
	for _, tt := range []struct {
		name string
		o    exitWatchOptions
	}{
		{"daemon back within the settle", exitWatchOptions{logEnds: 1}},
		{"daemon down for longer", exitWatchOptions{logEnds: 1, inspectErrs: []error{down, down}}},
		{"stream ends again", exitWatchOptions{logEnds: 3, inspectErrs: []error{down}}},
		{"watched by CreateInstance", exitWatchOptions{logEnds: 1, inspectErrs: []error{down}, inProcess: true}},
	} {
		t.Run(tt.name+", runner comes up", func(t *testing.T) {
			tt.o.timeout, tt.o.window = 30*time.Second, time.Minute
			w := startExitWatchWith(t, tt.o)
			w.waitReports(t, 1)
			w.fake.AppendLog(w.id, docker.LogStdout, "2026-12-25 01:00:00Z: Listening for Jobs")
			w.waitDone(t)
			wantReports(t, w.rec, "installing,idle")
		})
		t.Run(tt.name+", runner exits", func(t *testing.T) {
			tt.o.timeout, tt.o.window = 30*time.Second, time.Minute
			w := startExitWatchWith(t, tt.o)
			w.waitReports(t, 1)
			w.exit(7, "[entrypoint] boom")
			w.waitDone(t)
			wantReports(t, w.rec, "installing,installing")
			if msg := w.rec.lastMessage(); !strings.Contains(msg, "exited with code 7") {
				t.Errorf("last message = %q, want the exit code", msg)
			}
		})
	}
}

// connectionError is what the Docker client returns when no daemon listens.
func connectionError(t *testing.T) error {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	cli, err := docker.NewMobyClient("tcp://" + l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cli.ContainerLogs(context.Background(), "x", container.LogsOptions{}); !docker.IsConnectionFailed(err) {
		t.Fatalf("error = %v, want a connection failure", err)
	}
	return err
}

// A daemon that is away is not a log driver that cannot be read: the watcher waits for the
// daemon and reads the logs, instead of the weaker look at the process list.
func TestStatusWatchReadsLogsAfterADaemonRestart(t *testing.T) {
	for name, down := range map[string]error{
		"no daemon listens":   connectionError(t),
		"a proxy answers 503": cerrdefs.ErrUnavailable,
	} {
		t.Run(name, func(t *testing.T) {
			logged := captureLogs(t)
			w := startExitWatchWith(t, exitWatchOptions{
				timeout: 30 * time.Second, window: time.Minute, logEnds: 1, inspectErrs: []error{down}, logErrs: []error{down, down},
			})
			w.fake.AppendLog(w.id, docker.LogStdout, "2026-12-25 01:00:00Z: Listening for Jobs")
			w.waitDone(t)
			wantReports(t, w.rec, "installing,idle")
			if msg := w.rec.lastMessage(); msg != statusMessageIdle {
				t.Errorf("last message = %q, want %q", msg, statusMessageIdle)
			}
			if n := strings.Count(logged.String(), "the Docker daemon does not answer"); n != 1 {
				t.Errorf("the outage was logged %d times, want once:\n%s", n, logged)
			}
		})
	}
}

// A daemon that stays away is asked again with a growing pause, not in a busy loop.
func TestStatusWatchPausesBetweenAttempts(t *testing.T) {
	down := connectionError(t)
	for name, o := range map[string]exitWatchOptions{
		"logs cannot be opened":   {logErrs: slices.Repeat([]error{down}, 10_000)},
		"streams end immediately": {logEnds: 10_000, inspectErr: down},
	} {
		t.Run(name, func(t *testing.T) {
			o.timeout, o.window, o.settle = 300*time.Millisecond, time.Second, time.Nanosecond
			w := startExitWatchWith(t, o)
			w.waitReports(t, 2)
			w.flaky.mu.Lock()
			defer w.flaky.mu.Unlock()
			// Pauses of 5, 10, 20, 40, 80 and 160 ms fit into the 300 ms.
			if w.flaky.logCalls < 2 || w.flaky.logCalls > 10 {
				t.Errorf("the logs were asked for %d times in 300ms, want 2 to 10", w.flaky.logCalls)
			}
		})
	}
}

// A daemon that stays away past timeout_seconds must not end the watch either.
func TestStatusWatchDaemonAwayPastTheDeadline(t *testing.T) {
	w := startExitWatchWith(t, exitWatchOptions{
		timeout: 200 * time.Millisecond, window: time.Minute, logEnds: 1, inspectErr: errors.New("daemon down"),
	})
	w.waitReports(t, 2)
	if msg := w.rec.lastMessage(); msg != statusMessageNotListening {
		t.Errorf("message at the deadline = %q, want %q", msg, statusMessageNotListening)
	}
	w.exit(1)
	w.waitDone(t)
	wantReports(t, w.rec, "installing,installing,installing")
}

func TestStatusWatchBounds(t *testing.T) {
	now := time.Now()
	for _, tt := range []struct {
		name            string
		deadline, until time.Duration
	}{
		{"default timeout_seconds", 90 * time.Second, 10 * time.Minute},
		{"largest timeout_seconds", 10 * time.Minute, 10 * time.Minute},
		{"deadline past the window", 11 * time.Minute, 11 * time.Minute},
	} {
		t.Run(tt.name, func(t *testing.T) {
			exitUntil, hardStop := statusWatchBounds(now, now.Add(tt.deadline))
			if got := exitUntil.Sub(now); got != tt.until {
				t.Errorf("exits are watched for %v, want %v", got, tt.until)
			}
			// The final report needs the settle, the read of the exit and one post.
			if grace := hardStop.Sub(exitUntil); grace < runnerExitSettle+statusPostTimeout || grace > time.Minute {
				t.Errorf("hard stop is %v after the window, want room for the final report and under a minute", grace)
			}
		})
	}
	if runnerExitSettle < time.Second {
		t.Errorf("runnerExitSettle = %v, too short for a teardown to remove a stopped runner", runnerExitSettle)
	}
}

// The detached entry point has to hand the watch its exit window and its hard stop. A
// watch bounded by the deadline alone looks the same until a runner exits late.
func TestRunStatusWatcherPassesTheExitWindow(t *testing.T) {
	prev := detachedStatusWatch
	defer func() { detachedStatusWatch = prev }()
	var exitUntil, ctxEnd time.Time
	detachedStatusWatch = func(ctx context.Context, _ *Provider, _ statusWatchRequest, until time.Time) {
		exitUntil = until
		ctxEnd, _ = ctx.Deadline()
	}
	now := time.Now()
	raw, err := json.Marshal(statusWatchRequest{
		Instance: "i", ContainerID: "c", DockerHost: "unix:///unused",
		CallbackURL: "https://garm.example/api/v1/callbacks", InstanceToken: testInstanceToken,
		Deadline: now.Add(90 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if code := RunStatusWatcher(bytes.NewReader(raw)); code != 0 {
		t.Fatalf("exit code %d, want 0", code)
	}
	wantUntil, wantEnd := statusWatchBounds(now, now.Add(90*time.Second))
	if d := exitUntil.Sub(wantUntil).Abs(); d > 10*time.Second {
		t.Errorf("exitUntil = %v, want about %v", exitUntil, wantUntil)
	}
	if d := ctxEnd.Sub(wantEnd).Abs(); d > 10*time.Second {
		t.Errorf("the watch ends at %v, want about %v", ctxEnd, wantEnd)
	}
}

// Readiness can fail its state check while the container is still up; that is not an exit.
func TestStatusWatchUnconfirmedRunnerIsNotReportedAsExited(t *testing.T) {
	cb, rec := newStatusCallbackServer(t, nil)
	p, fake := newTestProvider(t)
	id := startFakeRunner(t, fake)
	fake.AppendLog(id, docker.LogStdout, "2026-12-21 01:00:00Z: Listening for Jobs")
	fake.SetState(id, "running", true) // OOM-killed child, main process alive
	runStatusWatch(context.Background(), p, statusWatchRequest{
		Instance: "i", ContainerID: id, DockerHost: "unix:///unused",
		CallbackURL: cb.URL + "/api/v1/callbacks", InstanceToken: testInstanceToken,
		Deadline: time.Now().Add(5 * time.Second),
	}, time.Time{})
	wantReports(t, rec, "installing,installing")
	if msg := rec.lastMessage(); msg != statusMessageUnconfirmed {
		t.Errorf("message = %q, want %q", msg, statusMessageUnconfirmed)
	}
}
