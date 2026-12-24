//go:build dockerverify

package provider

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
)

// startLiveExitWatch hands a real detached watcher (this test binary, via TestMain) a
// container on the real daemon, with the given timeout_seconds equivalent.
func startLiveExitWatch(t *testing.T, id string, timeout time.Duration) *statusCallbacks {
	t.Helper()
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	cb, rec := newStatusCallbackServer(t, nil)
	if err := startDetachedWatcher(context.Background(), statusWatchRequest{
		Instance: t.Name(), ContainerID: id, DockerHost: host,
		CallbackURL: cb.URL + "/api/v1/callbacks", InstanceToken: testInstanceToken,
		Deadline: time.Now().Add(timeout),
	}); err != nil {
		t.Fatalf("startDetachedWatcher: %v", err)
	}
	return rec
}

func waitLiveReports(t *testing.T, rec *statusCallbacks, n int) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); len(rec.seen()) < n; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("reports = %v, want %d (last message %q)", rec.seen(), n, rec.lastMessage())
		}
	}
}

// watcherPIDs lists this test binary's running detached watchers.
func watcherPIDs(t *testing.T) []int {
	t.Helper()
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=,command=").Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	self := strconv.Itoa(os.Getpid())
	var pids []int
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) >= 4 && f[1] == self && f[len(f)-1] == StatusWatcherArg {
			pid, _ := strconv.Atoi(f[0])
			pids = append(pids, pid)
		}
	}
	return pids
}

func TestLiveExitReport(t *testing.T) {
	for _, tt := range []struct {
		name    string
		script  string
		timeout time.Duration
		reports int
		want    []string
	}{
		{
			"before the listening timeout", `echo "[entrypoint] giving up"; echo "Authorization: Bearer abc" >&2; sleep 1; exit 7`, 30 * time.Second, 2,
			[]string{"runner exited with code 7 before it was listening for jobs", "last output: [entrypoint] giving up (lines withheld: 1)"},
		},
		{
			"after the listening timeout", `echo "[entrypoint] waiting"; sleep 4; echo "[entrypoint] timed out"; exit 1`, time.Second, 3,
			[]string{"runner exited with code 1 before it was listening for jobs", "[entrypoint] waiting | [entrypoint] timed out"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := newLiveProvider(t)
			rec := startLiveExitWatch(t, runLiveContainer(t, p, tt.script), tt.timeout)
			waitLiveReports(t, rec, tt.reports)
			t.Logf("message: %s", rec.lastMessage())
			for _, want := range tt.want {
				if !strings.Contains(rec.lastMessage(), want) {
					t.Errorf("message lacks %q", want)
				}
			}
			for _, s := range rec.seen() {
				if s != "installing" {
					t.Errorf("reported status %q, want only installing", s)
				}
			}
		})
	}
}

// TestLiveDeletedRunnerIsNotReported deletes the runner the way teardown does (stop,
// then forced remove) and with a forced remove alone, in both phases of the watch.
func TestLiveDeletedRunnerIsNotReported(t *testing.T) {
	for _, tt := range []struct {
		name    string
		timeout time.Duration
		reports int
		stop    bool
	}{
		{"stop and remove while waiting for the listening line", 30 * time.Second, 1, true},
		{"stop and remove after the listening timeout", time.Second, 2, true},
		{"forced remove after the listening timeout", time.Second, 2, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			p := newLiveProvider(t)
			id := runLiveContainer(t, p, `trap 'exit 143' TERM; echo "[entrypoint] waiting"; while :; do sleep 0.2; done`)
			rec := startLiveExitWatch(t, id, tt.timeout)
			waitLiveReports(t, rec, tt.reports)
			if tt.stop {
				if err := p.cli.ContainerStop(ctx, id, container.StopOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.cli.ContainerRemove(ctx, id, container.RemoveOptions{Force: true}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(runnerExitSettle + 2*time.Second)
			if got := len(rec.seen()); got != tt.reports {
				t.Errorf("a deleted runner produced a report: %v (last message %q)", rec.seen(), rec.lastMessage())
			}
		})
	}
}

// TestLiveKilledWatcherLeavesTheRunnerAlone: killing the watcher costs the exit report
// and nothing else.
func TestLiveKilledWatcherLeavesTheRunnerAlone(t *testing.T) {
	p := newLiveProvider(t)
	id := runLiveContainer(t, p, `echo "[entrypoint] waiting"; sleep 60`)
	before := watcherPIDs(t)
	rec := startLiveExitWatch(t, id, time.Second)
	waitLiveReports(t, rec, 2)

	killed := 0
	for _, pid := range watcherPIDs(t) {
		if !slices.Contains(before, pid) {
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			killed++
		}
	}
	if killed != 1 {
		t.Fatalf("killed %d watchers, want the 1 this test started", killed)
	}
	info, err := p.cli.ContainerInspect(context.Background(), id)
	if err != nil || !info.State.Running {
		t.Fatalf("the runner did not survive its watcher: %+v, %v", info.State, err)
	}
	if got := strings.Join(rec.seen(), ","); got != "installing,installing" {
		t.Errorf("reports = %q, want installing,installing", got)
	}
}
