// Package releasecheck has no production code. It holds the test of
// scripts/check-tag-on-main.sh, which the release and image workflows run
// before they build a tag. Those workflows only publish from a pushed tag, so
// a mistake in the script would otherwise first show up during a release.
package releasecheck

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	exitOnMain    = 0
	exitNotOnMain = 1
	exitUnknown   = 2
)

func scriptPath(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve the caller for the repository root")
	}
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "scripts", "check-tag-on-main.sh")
}

// gitEnv drops every inherited GIT_* variable. A git hook that runs the tests
// sets GIT_DIR, and the commands below would then change the developer's
// repository instead of the temporary one. It also ignores the developer's own
// git config, such as forced tag signing.
func gitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return append(env,
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid")
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newUpstream has two commits on main, tagged v1.0.0 (annotated, on the older
// one) and v1.1.0 (lightweight, on the tip), and v1.2.0-rc.1 on a commit that
// was never merged.
func newUpstream(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "--quiet", "--initial-branch=main")
	git(t, dir, "commit", "--quiet", "--allow-empty", "-m", "first")
	git(t, dir, "tag", "-a", "v1.0.0", "-m", "v1.0.0")
	git(t, dir, "commit", "--quiet", "--allow-empty", "-m", "second")
	git(t, dir, "tag", "v1.1.0")
	git(t, dir, "switch", "--quiet", "-c", "feature")
	git(t, dir, "commit", "--quiet", "--allow-empty", "-m", "unmerged")
	git(t, dir, "tag", "-a", "v1.2.0-rc.1", "-m", "v1.2.0-rc.1")
	git(t, dir, "switch", "--quiet", "main")
	return dir
}

// clone checks out ref the way actions/checkout does: a detached HEAD with
// main only as a remote-tracking branch.
func clone(t *testing.T, upstream, ref string, extra ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "clone")
	args := append([]string{"clone", "--quiet", "--branch", ref}, extra...)
	git(t, filepath.Dir(dir), append(args, "file://"+upstream, dir)...)
	return dir
}

func run(t *testing.T, dir string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{scriptPath(t)}, args...)...)
	cmd.Dir = dir
	cmd.Env = gitEnv()
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatalf("run the script: %v", err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

func TestCheckTagOnMain(t *testing.T) {
	for _, tool := range []string{"bash", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	// What a git hook would set. Without gitEnv, every command here fails.
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "not-a-repository"))
	upstream := newUpstream(t)

	tests := []struct {
		name     string
		ref      string
		clone    []string
		args     []string
		wantExit int
		wantOut  string
	}{
		{name: "tip of main", ref: "v1.1.0", args: []string{"require", "HEAD"}, wantExit: exitOnMain, wantOut: "is on main"},
		{name: "older commit on main", ref: "v1.0.0", args: []string{"require", "HEAD"}, wantExit: exitOnMain, wantOut: "is on main"},
		{name: "annotated tag object is peeled", ref: "v1.0.0", args: []string{"require", "refs/tags/v1.0.0"}, wantExit: exitOnMain, wantOut: "is on main"},
		{name: "unmerged pre-release tag", ref: "v1.2.0-rc.1", args: []string{"require", "HEAD"}, wantExit: exitNotOnMain, wantOut: "::error::"},
		{name: "unmerged commit in report mode", ref: "v1.2.0-rc.1", args: []string{"report", "HEAD"}, wantExit: exitOnMain, wantOut: "::notice::"},
		{name: "shallow clone", ref: "v1.0.0", clone: []string{"--depth=1", "--no-single-branch"}, args: []string{"require", "HEAD"}, wantExit: exitUnknown, wantOut: "shallow"},
		{name: "shallow clone in report mode", ref: "v1.0.0", clone: []string{"--depth=1", "--no-single-branch"}, args: []string{"report", "HEAD"}, wantExit: exitUnknown, wantOut: "shallow"},
		{name: "main was not fetched", ref: "v1.0.0", clone: []string{"--single-branch"}, args: []string{"require", "HEAD"}, wantExit: exitUnknown, wantOut: "origin/main"},
		{name: "unknown commit", ref: "v1.0.0", args: []string{"require", strings.Repeat("0", 40)}, wantExit: exitUnknown, wantOut: "not a commit"},
		{name: "empty commit", ref: "v1.0.0", args: []string{"require", ""}, wantExit: exitUnknown, wantOut: "usage"},
		{name: "unknown mode", ref: "v1.0.0", args: []string{"", "HEAD"}, wantExit: exitUnknown, wantOut: "usage"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := clone(t, upstream, tt.ref, tt.clone...)

			exit, out := run(t, dir, tt.args...)

			if exit != tt.wantExit {
				t.Errorf("exit = %d, want %d\n%s", exit, tt.wantExit, out)
			}
			if !strings.Contains(out, tt.wantOut) {
				t.Errorf("output does not contain %q:\n%s", tt.wantOut, out)
			}
		})
	}

	t.Run("outside a repository", func(t *testing.T) {
		exit, out := run(t, t.TempDir(), "require", "HEAD")
		if exit != exitUnknown {
			t.Errorf("exit = %d, want %d\n%s", exit, exitUnknown, out)
		}
	})
}
