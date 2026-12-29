// Package releasecheck has no production code. It holds the test of
// scripts/check-tag-on-main.sh, which the release and image workflows run
// before they build a tag, and tests of the image workflow itself. Those
// workflows only publish from a tag, so a mistake would otherwise first show up
// during a release.
package releasecheck

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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
// git config, such as forced tag signing, and turns off the maintenance that git
// starts in the background after a commit: its lock file comes and goes, which looks
// like a change to a test that compares a repository's files.
func gitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	return append(env,
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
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

// run starts the script in dir. extraEnv is added to a clean environment.
func run(t *testing.T, dir string, extraEnv []string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command("bash", append([]string{scriptPath(t)}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(), extraEnv...)
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatalf("run the script: %v", err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

func requireTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"bash", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
}

// snapshot maps every file below dir to its content.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		files[path] = string(content)
		return err
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", dir, err)
	}
	return files
}

// hookEnv is what git sets for a hook of the repository in dir.
func hookEnv(dir string) map[string]string {
	gitDir := filepath.Join(dir, ".git")
	return map[string]string{
		"GIT_DIR":              gitDir,
		"GIT_COMMON_DIR":       gitDir,
		"GIT_WORK_TREE":        dir,
		"GIT_INDEX_FILE":       filepath.Join(gitDir, "index"),
		"GIT_OBJECT_DIRECTORY": filepath.Join(gitDir, "objects"),
		"GIT_PREFIX":           "",
	}
}

// Tests run from a git hook must not touch the repository the hook belongs to.
func TestInheritedGitEnvironmentIsIgnored(t *testing.T) {
	requireTools(t)
	other := t.TempDir()
	git(t, other, "init", "--quiet", "--initial-branch=main")
	git(t, other, "commit", "--quiet", "--allow-empty", "-m", "other")
	before := snapshot(t, other)
	for key, value := range hookEnv(other) {
		t.Setenv(key, value)
	}

	dir := clone(t, newUpstream(t), "v1.0.0")
	exit, out := run(t, dir, nil, "require", "HEAD")

	if exit != exitOnMain {
		t.Errorf("exit = %d, want %d\n%s", exit, exitOnMain, out)
	}
	if after := snapshot(t, other); !maps.Equal(before, after) {
		t.Errorf("the repository named by the inherited GIT_DIR was changed: files before %q, after %q",
			slices.Sorted(maps.Keys(before)), slices.Sorted(maps.Keys(after)))
	}
}

// The script answers for the repository in the current directory, even when
// GIT_DIR names another one.
func TestScriptIgnoresGitDir(t *testing.T) {
	requireTools(t)
	other := clone(t, newUpstream(t), "v1.0.0")
	dir := clone(t, newUpstream(t), "v1.2.0-rc.1")
	var env []string
	for key, value := range hookEnv(other) {
		env = append(env, key+"="+value)
	}

	exit, out := run(t, dir, env, "require", "HEAD")

	if exit != exitNotOnMain {
		t.Errorf("exit = %d, want %d\n%s", exit, exitNotOnMain, out)
	}
}

func TestCheckTagOnMain(t *testing.T) {
	requireTools(t)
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

			exit, out := run(t, dir, nil, tt.args...)

			if exit != tt.wantExit {
				t.Errorf("exit = %d, want %d\n%s", exit, tt.wantExit, out)
			}
			if !strings.Contains(out, tt.wantOut) {
				t.Errorf("output does not contain %q:\n%s", tt.wantOut, out)
			}
		})
	}

	t.Run("outside a repository", func(t *testing.T) {
		exit, out := run(t, t.TempDir(), nil, "require", "HEAD")
		if exit != exitUnknown {
			t.Errorf("exit = %d, want %d\n%s", exit, exitUnknown, out)
		}
	})
}
