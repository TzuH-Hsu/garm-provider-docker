package docker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"
)

// stubDaemon answers the few API calls that mobyClient's own methods make, over a real
// connection, so the request bodies, the hijacked stream and the exit code are tested
// as the SDK sends and reads them.
type stubDaemon struct {
	apiVersion string
	// stdout and stderr are what the exec prints, after it has read its stdin to the end.
	stdout, stderr string
	// inspect is the answer to the exec's final state.
	inspect container.ExecInspect
	// failOn names the step that answers 500: create, start, inspect or df.
	failOn string
	// hang keeps the exec's stream open until the test ends.
	hang chan struct{}

	created container.ExecOptions
	stdin   []byte
	dfQuery string
}

func (s *stubDaemon) fail(w http.ResponseWriter, step string) bool {
	if s.failOn != step {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprintf(w, `{"message":"stub: %s failed"}`, step)
	return true
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// start hijacks the connection the way the daemon does for an exec without a TTY.
func (s *stubDaemon) start(w http.ResponseWriter, r *http.Request) {
	if s.fail(w, "start") {
		return
	}
	_, _ = io.Copy(io.Discard, r.Body)
	conn, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	fmt.Fprint(conn, "HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
	if s.hang != nil {
		<-s.hang
		return
	}
	if s.created.AttachStdin {
		s.stdin, _ = io.ReadAll(bufio.NewReader(rw))
	}
	_, _ = stdcopy.NewStdWriter(conn, stdcopy.Stdout).Write([]byte(s.stdout))
	_, _ = stdcopy.NewStdWriter(conn, stdcopy.Stderr).Write([]byte(s.stderr))
}

func (s *stubDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Api-Version", s.apiVersion)
	switch path := r.URL.Path; {
	case strings.HasSuffix(path, "/_ping"):
	case strings.HasSuffix(path, "/containers/runner/exec"):
		if !s.fail(w, "create") {
			_ = json.NewDecoder(r.Body).Decode(&s.created)
			reply(w, http.StatusCreated, map[string]string{"Id": "exec1"})
		}
	case strings.HasSuffix(path, "/exec/exec1/start"):
		s.start(w, r)
	case strings.HasSuffix(path, "/exec/exec1/json"):
		if !s.fail(w, "inspect") {
			reply(w, http.StatusOK, s.inspect)
		}
	case strings.HasSuffix(path, "/system/df"):
		s.dfQuery = r.URL.RawQuery
		if !s.fail(w, "df") {
			reply(w, http.StatusOK, map[string]any{"BuildCache": []any{
				map[string]any{"ID": "a", "Size": 700}, nil, map[string]any{"ID": "b", "Size": 300},
				map[string]any{"ID": "unknown", "Size": -1},
			}})
		}
	default:
		http.NotFound(w, r)
	}
}

// client starts s and returns a mobyClient for it.
func (s *stubDaemon) client(t *testing.T) Client {
	t.Helper()
	if s.apiVersion == "" {
		s.apiVersion = "1.47"
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	cli, err := NewMobyClient("tcp://" + srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.(*mobyClient).Client.Close() })
	return cli
}

func TestExecStreamDeliversStdinAsRunnerUser(t *testing.T) {
	// Arrange: larger than any buffer on the way, so a truncated stream shows.
	archive := bytes.Repeat([]byte("credential-tar "), 20_000)
	s := &stubDaemon{stdout: "ignored", inspect: container.ExecInspect{ExitCode: 3}}

	// Act
	code, err := s.client(t).ExecStream(context.Background(), "runner", []string{"tar", "-x"}, bytes.NewReader(archive))

	// Assert
	if err != nil || code != 3 {
		t.Fatalf("ExecStream = %d, %v; want exit code 3", code, err)
	}
	if !bytes.Equal(s.stdin, archive) {
		t.Errorf("the exec read %d bytes of stdin, want all %d", len(s.stdin), len(archive))
	}
	if s.created.User != "1001:1001" || !s.created.AttachStdin || s.created.Tty || s.created.Privileged {
		t.Errorf("exec options = %+v; want the runner's uid:gid, stdin attached, no TTY, not privileged", s.created)
	}
	if got := strings.Join(s.created.Cmd, " "); got != "tar -x" {
		t.Errorf("command = %q", got)
	}
}

func TestExecOutputReturnsBothStreamsAndExitCode(t *testing.T) {
	s := &stubDaemon{stdout: "out\n", stderr: "err\n", inspect: container.ExecInspect{ExitCode: 7}}

	out, code, err := s.client(t).ExecOutput(context.Background(), "runner", []string{"id"})

	if err != nil || code != 7 || out != "out\nerr\n" {
		t.Fatalf("ExecOutput = %q, %d, %v; want both streams and exit code 7", out, code, err)
	}
	if s.created.AttachStdin || s.created.User != "" {
		t.Errorf("exec options = %+v; want no stdin and the container's own user", s.created)
	}
}

func TestExecOutputLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		size    int
		wantErr bool
	}{
		{"at the limit", execOutputLimit, false},
		{"one byte over", execOutputLimit + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stubDaemon{stdout: strings.Repeat("x", tc.size)}

			out, _, err := s.client(t).ExecOutput(context.Background(), "runner", []string{"cat"})

			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want an error: %v", err, tc.wantErr)
			}
			if tc.wantErr && out != "" {
				t.Errorf("returned %d bytes with the error, want none", len(out))
			}
			if !tc.wantErr && len(out) != tc.size {
				t.Errorf("returned %d bytes, want %d", len(out), tc.size)
			}
		})
	}
}

func TestExecErrorsNameTheStepAndContainer(t *testing.T) {
	for step, want := range map[string]string{
		"create":  "failed to create exec in container runner",
		"start":   "failed to attach to exec in container runner",
		"inspect": "failed to inspect exec in container runner",
	} {
		t.Run(step, func(t *testing.T) {
			s := &stubDaemon{failOn: step}

			_, err := s.client(t).ExecStream(context.Background(), "runner", []string{"tar"}, strings.NewReader("x"))

			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want it to contain %q", err, want)
			}
		})
	}
}

// An exec whose stream ended while it still runs has no exit code yet. Reporting its
// zero value would pass for success.
func TestExecStillRunningIsAnError(t *testing.T) {
	s := &stubDaemon{inspect: container.ExecInspect{Running: true}}

	_, err := s.client(t).ExecStream(context.Background(), "runner", []string{"tar"}, strings.NewReader("x"))

	if err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("err = %v, want an error that the exec is still running", err)
	}
}

func TestExecStreamCancelledWhileTheDaemonHangs(t *testing.T) {
	s := &stubDaemon{hang: make(chan struct{})}
	defer close(s.hang)
	cli := s.client(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)

	go func() {
		_, err := cli.ExecStream(ctx, "runner", []string{"tar"}, strings.NewReader("x"))
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil || ctx.Err() == nil {
			t.Fatalf("err = %v, want the cancellation", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ExecStream did not return after its context ended")
	}
}

func TestBuildCacheUsage(t *testing.T) {
	for _, tc := range []struct {
		name, apiVersion, failOn string
		want                     int64
		wantOK, wantErr          bool
	}{
		{name: "sums the known sizes", apiVersion: "1.47", want: 1000, wantOK: true},
		{name: "a daemon that ignores the filter is not asked", apiVersion: "1.41"},
		{name: "daemon error", apiVersion: "1.47", failOn: "df", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stubDaemon{apiVersion: tc.apiVersion, failOn: tc.failOn}

			got, ok, err := s.client(t).BuildCacheUsage(context.Background())

			if got != tc.want || ok != tc.wantOK || (err != nil) != tc.wantErr {
				t.Fatalf("BuildCacheUsage = %d, %v, %v", got, ok, err)
			}
			if tc.wantOK && s.dfQuery != "type=build-cache" {
				t.Errorf("query = %q; without the filter the daemon sizes every volume", s.dfQuery)
			}
			if !tc.wantOK && !tc.wantErr && s.dfQuery != "" {
				t.Errorf("asked an old daemon with %q", s.dfQuery)
			}
		})
	}
}
