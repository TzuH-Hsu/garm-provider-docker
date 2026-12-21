package provider

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
)

// exitWatch runs the detached watcher's logic in this process against a fake
// daemon whose ContainerWait blocks until the runner stops.
type exitWatch struct {
	fake *docker.FakeClient
	id   string
	rec  *statusCallbacks
	done chan struct{}
	stop context.CancelFunc
}

// startExitWatch starts a watch that gives up on the listening line after timeout and
// then waits for the runner to exit for up to window. onStatus is the callback's answer.
func startExitWatch(t *testing.T, timeout, window time.Duration, onStatus func(string) int) *exitWatch {
	t.Helper()
	prev := runnerExitSettle
	runnerExitSettle = 50 * time.Millisecond
	cb, rec := newStatusCallbackServer(t, onStatus)
	p, fake := newTestProvider(t)
	fake.WaitForExit = true
	ctx, cancel := context.WithCancel(context.Background())
	w := &exitWatch{fake: fake, id: startFakeRunner(t, fake), rec: rec, done: make(chan struct{}), stop: cancel}
	now := time.Now()
	go func() {
		defer close(w.done)
		runStatusWatch(ctx, p, statusWatchRequest{
			Instance: "i", ContainerID: w.id, DockerHost: "unix:///unused",
			CallbackURL: cb.URL + "/api/v1/callbacks", InstanceToken: testInstanceToken,
			Deadline: now.Add(timeout),
		}, now.Add(window))
	}()
	t.Cleanup(func() {
		cancel()
		<-w.done
		runnerExitSettle = prev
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
			w := startExitWatch(t, tt.timeout, time.Minute, nil)
			w.waitReports(t, tt.before)
			// Teardown stops the container, then removes it.
			ctx := context.Background()
			w.fake.SetExitCode(w.id, 143)
			if err := w.fake.ContainerStop(ctx, w.id, container.StopOptions{}); err != nil {
				t.Fatal(err)
			}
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

func TestStatusWatchSurvivesAFailedWait(t *testing.T) {
	logs := captureLogs(t)
	prev := runnerExitSettle
	runnerExitSettle = 0
	defer func() { runnerExitSettle = prev }()
	cb, rec := newStatusCallbackServer(t, nil)
	p, fake := newTestProvider(t)
	fake.BatchWaitErr = context.DeadlineExceeded
	now := time.Now()
	runStatusWatch(context.Background(), p, statusWatchRequest{
		Instance: "i", ContainerID: startFakeRunner(t, fake), DockerHost: "unix:///unused",
		CallbackURL: cb.URL + "/api/v1/callbacks", InstanceToken: testInstanceToken,
		Deadline: now.Add(50 * time.Millisecond),
	}, now.Add(time.Minute))
	wantReports(t, rec, "installing,installing")
	if out := logs.String(); !strings.Contains(out, "cannot wait for the runner to exit") {
		t.Errorf("want a warning about the failed wait:\n%s", out)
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
