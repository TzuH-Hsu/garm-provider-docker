package topology

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
)

func TestDescribeRunnerExitMessage(t *testing.T) {
	cases := []struct {
		name       string
		exitCode   int
		oom        bool
		lines      []string
		want       []string
		wantNot    []string
		wantNormal bool
	}{
		{
			name:     "before listening",
			exitCode: 1,
			lines:    []string{"[entrypoint] starting", "", "[entrypoint] timed out waiting for the Docker daemon"},
			want: []string{
				"runner exited with code 1 before it was listening for jobs",
				"last output: [entrypoint] starting | [entrypoint] timed out waiting for the Docker daemon",
			},
		},
		{
			name:     "listening without a job, out of memory",
			exitCode: 137,
			oom:      true,
			lines:    []string{"2026-12-21 01:00:00Z: Listening for Jobs"},
			want:     []string{"runner exited with code 137 (out of memory) after it was listening for jobs, before a job started"},
		},
		{
			name:     "job started",
			exitCode: 137,
			lines:    []string{"2026-12-21 01:00:00Z: Listening for Jobs", "2026-12-21 01:00:05Z: Running job: build"},
			want:     []string{"runner exited with code 137 after a job started"},
		},
		{
			name:       "job completed",
			lines:      []string{"2026-12-21 01:00:05Z: Running job: build", "2026-12-21 01:00:09Z: Job build completed with result: Succeeded"},
			want:       []string{"runner exited with code 0 after its job completed"},
			wantNormal: true,
		},
		{
			name:     "job completed but the runner failed",
			exitCode: 1,
			lines:    []string{"2026-12-21 01:00:09Z: Job build completed with result: Succeeded"},
			want:     []string{"runner exited with code 1 after its job completed"},
		},
		{
			name:  "job completed but out of memory",
			oom:   true,
			lines: []string{"2026-12-21 01:00:09Z: Job build completed with result: Succeeded"},
			want:  []string{"runner exited with code 0 (out of memory) after its job completed"},
		},
		{
			name:     "credential lines are withheld and counted",
			exitCode: 1,
			lines:    []string{"Authorization: Bearer abc", "eyJhbGciOiJIUzI1NiJ9.payload", "plain line"},
			want:     []string{"last output: plain line (lines withheld: 2)"},
			wantNot:  []string{"Bearer", "eyJ", "abc"},
		},
		{
			name:     "no output",
			exitCode: 2,
			want:     []string{"runner exited with code 2 before it was listening for jobs"},
			wantNot:  []string{"last output"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, fake := newManager(t)
			id := seedRunnerFor(t, fake, testControllerID, "job-1", time.Now().UTC(), "n1", "exited")
			fake.SetState(id, "exited", tc.oom)
			fake.SetExitCode(id, tc.exitCode)
			for _, l := range tc.lines {
				fake.AppendLog(id, docker.LogStdout, l)
			}

			exit, err := DescribeRunnerExit(context.Background(), fake, id)
			if err != nil {
				t.Fatalf("DescribeRunnerExit: %v", err)
			}
			msg := exit.Message()
			for _, w := range tc.want {
				if !strings.Contains(msg, w) {
					t.Errorf("message lacks %q:\n%s", w, msg)
				}
			}
			for _, w := range tc.wantNot {
				if strings.Contains(msg, w) {
					t.Errorf("message contains %q:\n%s", w, msg)
				}
			}
			if exit.Normal() != tc.wantNormal {
				t.Errorf("Normal() = %v, want %v", exit.Normal(), tc.wantNormal)
			}
		})
	}
}

// The newest lines matter most, so they are the ones a long tail keeps.
func TestRunnerExitMessageIsBounded(t *testing.T) {
	_, fake := newManager(t)
	id := seedRunnerFor(t, fake, testControllerID, "job-1", time.Now().UTC(), "n1", "exited")
	fake.SetExitCode(id, 1)
	for i := 0; i < 19; i++ {
		fake.AppendLog(id, docker.LogStdout, strings.Repeat("long words ", 40))
	}
	fake.AppendLog(id, docker.LogStdout, "the last line")

	exit, err := DescribeRunnerExit(context.Background(), fake, id)
	if err != nil {
		t.Fatal(err)
	}
	msg := exit.Message()
	if len(msg) > exitMessageTailLimit+200 {
		t.Errorf("message is %d bytes, want at most about %d", len(msg), exitMessageTailLimit)
	}
	if !strings.Contains(msg, "the last line") {
		t.Errorf("message lost the newest line:\n%s", msg)
	}
}

func TestDescribeRunnerExitWithoutReadableLogs(t *testing.T) {
	_, fake := newManager(t)
	id := seedRunnerFor(t, fake, testControllerID, "job-1", time.Now().UTC(), "n1", "exited")
	fake.SetExitCode(id, 3)
	fake.LogsErr = errors.New("configured logging driver does not support reading")

	exit, err := DescribeRunnerExit(context.Background(), fake, id)
	if err != nil {
		t.Fatalf("unreadable logs must not hide the exit: %v", err)
	}
	if msg := exit.Message(); !strings.HasPrefix(msg, "runner exited with code 3") || strings.Contains(msg, "listening") {
		t.Errorf("message = %q, want the exit code and no claim about the phase", msg)
	}
	if exit.Normal() {
		t.Error("an exit whose phase is unknown was called normal")
	}
}

func TestDescribeRunnerExitNotExited(t *testing.T) {
	ctx := context.Background()
	_, fake := newManager(t)
	id := seedRunnerFor(t, fake, testControllerID, "job-1", time.Now().UTC(), "n1", "running")

	if _, err := DescribeRunnerExit(ctx, fake, id); !errors.Is(err, ErrRunnerNotExited) {
		t.Errorf("running container: err = %v, want ErrRunnerNotExited", err)
	}
	for _, state := range []string{"removing", "dead"} {
		fake.SetState(id, state, false)
		if _, err := DescribeRunnerExit(ctx, fake, id); !errors.Is(err, ErrRunnerRemoved) {
			t.Errorf("%s container: err = %v, want ErrRunnerRemoved", state, err)
		}
	}
	if _, err := DescribeRunnerExit(ctx, fake, "missing"); !errors.Is(err, ErrRunnerRemoved) {
		t.Errorf("missing container: err = %v, want ErrRunnerRemoved", err)
	}
	fake.InspectErr = errors.New("daemon unavailable")
	if _, err := DescribeRunnerExit(ctx, fake, id); err == nil || errors.Is(err, ErrRunnerRemoved) || errors.Is(err, ErrRunnerNotExited) {
		t.Errorf("inspect failure: err = %v, want a plain error", err)
	}
}
