//go:build dockerverify

// Verifies the real runner images (runner-images/noble and runner-images/resolute,
// built from their real Dockerfiles and the shared entrypoint.sh) on a live daemon:
//
//   - the shared libraries a headless Chrome needs are installed, so a Chrome
//     for Testing downloaded by a job (Puppeteer, Lighthouse CI) can start
//     without apt (the image carries them, so a job need not install packages);
//
//   - the CI tooling jobs expect is present (pipx, clang-format, clang-tidy,
//     cmake, ninja) and the runner user can install tools into /usr/local/bin
//     and /usr/local/lib;
//
//   - the Git LFS filters are registered system-wide, so `git lfs pull`
//     works in any repository a job clones;
//
//   - the image carries the garm.docker/os-release label the provider keys the
//     toolcache and pnpm store volumes on;
//
//   - the entrypoint raises the open-file soft limit for the runner user, and
//     clamps it to the hard limit.
//
//     go test -tags dockerverify -v -run TestVerifyRunnerImage ./internal/verify/
//
// Each image is built for the daemon's native platform and removed afterwards.
package verify

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// chromeLibs are sonames that Chrome for Testing links against and that the base
// images do not ship (the apt layer in each runner-images/*/Dockerfile adds them).
var chromeLibs = []string{
	"libnss3.so", "libnspr4.so", "libatk-1.0.so.0", "libatk-bridge-2.0.so.0",
	"libcups.so.2", "libgbm.so.1", "libxkbcommon.so.0", "libasound.so.2",
	"libcairo.so.2", "libpango-1.0.so.0", "libXcomposite.so.1",
	"libXdamage.so.1", "libXrandr.so.2", "libatspi.so.0",
}

// imageExpectations is what each runner image must report beyond the shared
// checks: its os-release label and the LLVM major its unversioned
// clang-format/clang-tidy resolve to.
var imageExpectations = map[string]struct {
	osRelease string
	llvmMajor string
}{
	"noble":    {osRelease: "ubuntu-24.04", llvmMajor: "18"},
	"resolute": {osRelease: "ubuntu-26.04", llvmMajor: "22"},
}

func TestVerifyRunnerImageContents(t *testing.T) {
	root := repoRoot(t)
	for _, name := range runnerImageNames {
		t.Run(name, func(t *testing.T) {
			verifyRunnerImageContents(t, root, name)
		})
	}
}

// verifyJobStartedHooks checks the job-started hook the image ships: the
// dispatcher and its drop-ins are root-owned and mode 0755, the runner is told
// to run the dispatcher, and the dispatcher, run the way the runner runs a hook
// (bash --noprofile --norc -e -o pipefail, as the runner user), fails on a
// store holding a 0-byte pnpm binary and passes on a healthy one. The entrypoint's
// dependency cache settings file is root-owned and read-only, and the dispatcher
// fails a job without it.
func verifyJobStartedHooks(t *testing.T, tag string) {
	t.Helper()
	const hook = "/opt/garm/hooks/job-started.sh"

	env := dockerOut(t, "image", "inspect", tag, "-f", "{{range .Config.Env}}{{println .}}{{end}}")
	// dockerOut trims the output, so match whole lines: the variable may be last.
	if !slices.Contains(lines(env), "ACTIONS_RUNNER_HOOK_JOB_STARTED="+hook) {
		t.Errorf("image env lacks ACTIONS_RUNNER_HOOK_JOB_STARTED=%s:\n%s", hook, env)
	}

	for _, path := range []string{
		"/opt/garm", "/opt/garm/hooks", "/opt/garm/hooks/job-started.d",
		hook, "/opt/garm/hooks/job-started.d/10-pnpm-store.sh",
	} {
		out := dockerOut(t, "run", "--rm", "--entrypoint", "stat", tag, "-c", "%U:%G %a", path)
		if out != "root:root 755" {
			t.Errorf("%s is %q, want root:root 755 (a job must not be able to replace a hook)", path, out)
		}
	}

	// A planted store, as the runner user, through the real dispatcher.
	const plant = "set -e; s=$(mktemp -d); " +
		"d=$s/v11/links/@pnpm/exe/11.7.0/aaaa/node_modules/@pnpm/exe; mkdir -p \"$d\"; " +
		"printf x > \"$d/pnpm\"; " +
		"export pnpm_config_store_dir=$s; run() { bash --noprofile --norc -e -o pipefail " + hook + "; }; "
	// The dependency cache settings file the dispatcher reads is written by the real
	// entrypoint, as root, before the runner starts (ADR-008, Amendments): write it
	// the same way, then run the hook as the runner user.
	runner := func(script string) (string, error) {
		return dockerTry("run", "--rm", "--entrypoint", "bash", "-e", "HOOK_SCRIPT="+plant+script, tag, "-c",
			`source /entrypoint.sh && write_dep_cache_conf 2>/dev/null && exec gosu runner bash -c "$HOOK_SCRIPT"`)
	}
	conf, err := dockerTry("run", "--rm", "--entrypoint", "bash", tag, "-c",
		`source /entrypoint.sh && write_dep_cache_conf 2>/dev/null && stat -c '%U:%G %a' /etc/garm /etc/garm/dep-cache.conf`)
	if err != nil || strings.TrimSpace(conf) != "root:root 755\nroot:root 444" {
		t.Errorf("dependency cache settings: %v\n%s, want root:root 755 and root:root 444", err, conf)
	}
	// Without the file the hook refuses every job: it kills the shell that started it,
	// which ends the container, so only what it wrote to that shell's stderr before the
	// kill is certain to be seen. The shell must not be PID 1: that ignores signals from
	// inside its container, and the hook would wait for its death for good.
	if out, err := dockerTryNamed(t, time.Minute, "garm-verify-refusing-hook", "--init", "--user", "runner",
		"--entrypoint", "bash", tag, "-c", plant+"run; echo the shell goes on"); err == nil ||
		!strings.Contains(out, "Dependency cache trust gate: The runner's dependency cache settings") ||
		strings.Contains(out, "the shell goes on") {
		t.Errorf("hook did not refuse the job without the dependency cache settings: %v\n%s", err, out)
	}
	if out, err := runner("run"); err != nil {
		t.Errorf("hook failed on a healthy store: %v\n%s", err, out)
	}
	out, err := runner(": > \"$d/pnpm\"; run")
	if err == nil {
		t.Errorf("hook passed on a store with a 0-byte pnpm binary:\n%s", out)
	}
	if !strings.Contains(out, "::error title=Job-started check failed%3A pnpm-store::") {
		t.Errorf("hook did not print the pnpm error annotation:\n%s", out)
	}
	out, err = runner(": > \"$d/pnpm\"; GARM_JOB_HOOKS=warn run")
	if err != nil {
		t.Errorf("hook failed in warn mode: %v\n%s", err, out)
	}
	if !strings.Contains(out, "::warning title=Job-started check found damage%3A pnpm-store::") || strings.Contains(out, "::error") {
		t.Errorf("warn mode must annotate with a warning only:\n%s", out)
	}
}

// dockerTryNamed is dockerTry for a "docker run" that could hang: it gives up after
// limit and removes the container.
func dockerTryNamed(t *testing.T, limit time.Duration, name string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	name = fmt.Sprintf("%s-%d", name, os.Getpid())
	out, err := exec.CommandContext(ctx, "docker", append([]string{"run", "--rm", "--name", name}, args...)...).CombinedOutput()
	if ctx.Err() != nil {
		_, _ = dockerTry("rm", "-f", name)
		return string(out), fmt.Errorf("no end within %s: %w", limit, ctx.Err())
	}
	return string(out), err
}

// verifyGitLFSFilters checks that Git LFS is registered system-wide, as on
// GitHub-hosted images, so `git lfs pull` in any repository a job clones
// fetches and checks out objects instead of printing "Git LFS is not installed
// for this repository" and leaving pointer files. The runner user reads the
// filters from a fresh repository, the way a job sees them.
func verifyGitLFSFilters(t *testing.T, tag string) {
	t.Helper()
	const script = "set -e; cd \"$(mktemp -d)\"; git init -q; " +
		"for k in process smudge clean required; do printf '%s=%s\\n' \"$k\" \"$(git config --get filter.lfs.$k)\"; done"
	out, err := dockerTry("run", "--rm", "--user", "runner", "--entrypoint", "bash", tag, "-c", script)
	if err != nil {
		t.Errorf("git-lfs filters are not registered for the runner user: %v\n%s", err, out)
		return
	}
	for _, want := range []string{
		"process=git-lfs filter-process",
		"smudge=git-lfs smudge -- %f",
		"clean=git-lfs clean -- %f",
		"required=true",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("git-lfs filter config lacks %q:\n%s", want, out)
		}
	}
}

func verifyRunnerImageContents(t *testing.T, root, name string) {
	want, ok := imageExpectations[name]
	if !ok {
		t.Fatalf("no expectations recorded for runner image %q", name)
	}
	tag := "garm-image-contents-verify-" + name + ":" + randHex(t)
	if out, err := dockerTry(append([]string{"build", "-t", tag}, runnerImageBuildArgs(root, name)...)...); err != nil {
		t.Fatalf("build real runner-images/%s image: %v\n%s", name, err, out)
	}
	defer func() { _, _ = dockerTry("rmi", "-f", tag) }()

	if got := imageOSKey(t, tag); got != want.osRelease {
		t.Errorf("OS key = %q, want %q (garm.docker/os-release label)", got, want.osRelease)
	}

	out := dockerOut(t, "run", "--rm", "--entrypoint", "ldconfig", tag, "-p")
	for _, lib := range chromeLibs {
		if !strings.Contains(out, lib) {
			t.Errorf("runner image is missing %s, which a headless Chrome needs", lib)
		}
	}

	for _, tool := range []string{"file", "fc-list", "pipx", "cmake", "ninja", "clang-format", "clang-tidy", "clang-format-" + want.llvmMajor, "clang-tidy-" + want.llvmMajor} {
		if _, err := dockerTry("run", "--rm", "--entrypoint", "sh", tag, "-c", "command -v "+tool); err != nil {
			t.Errorf("runner image is missing %s", tool)
		}
	}
	for _, tool := range []string{"clang-format", "clang-tidy"} {
		out := dockerOut(t, "run", "--rm", "--entrypoint", tool, tag, "--version")
		if !strings.Contains(out, "version "+want.llvmMajor+".") {
			t.Errorf("%s --version = %q, want LLVM %s", tool, strings.TrimSpace(out), want.llvmMajor)
		}
	}

	// The runner user can add tools to /usr/local/bin and /usr/local/lib (no
	// sudo needed), but the files the base ships there stay root-owned.
	probe := "set -e; for d in /usr/local/bin /usr/local/lib; do " +
		"touch \"$d/garm-write-probe\"; rm \"$d/garm-write-probe\"; done; " +
		"mkdir /usr/local/lib/garm-dir-probe; rmdir /usr/local/lib/garm-dir-probe; " +
		"test ! -w /usr/local/bin/pnpm"
	if out, err := dockerTry("run", "--rm", "--user", "runner", "--entrypoint", "bash", tag, "-c", probe); err != nil {
		t.Errorf("runner user cannot install into /usr/local/bin and /usr/local/lib as intended: %v\n%s", err, out)
	}

	verifyJobStartedHooks(t, tag)
	verifyGitLFSFilters(t, tag)

	// Open-file soft limit, against the REAL raise_nofile_soft_limit (entrypoint
	// sourced, main not run). The entrypoint's own effect is asserted exactly
	// (shell); the runner user's limit after the gosu drop is asserted as a floor,
	// because a gosu build may itself lift the soft limit to the hard limit (Go
	// does that at startup) - never below what the entrypoint set.
	cases := []struct {
		name, ulimit string
		wantBefore   int
		want         int
	}{
		{"docker default raised to the target", "1024:524288", 1024, 65536},
		{"clamped to a lower hard limit", "1024:2048", 1024, 2048},
		{"already at the hard limit", "1024:1024", 1024, 1024},
	}
	script := "before=$(ulimit -Sn); source /entrypoint.sh; raise_nofile_soft_limit 2>/dev/null; " +
		"echo \"${before} $(ulimit -Sn) $(gosu runner sh -c 'ulimit -Sn')\""
	for _, tc := range cases {
		out := dockerOut(t, "run", "--rm", "--ulimit", "nofile="+tc.ulimit, "--entrypoint", "bash", tag, "-c", script)
		var before, inShell, asRunner int
		if _, err := fmt.Sscan(out, &before, &inShell, &asRunner); err != nil {
			t.Fatalf("%s: unexpected probe output %q: %v", tc.name, out, err)
		}
		if before != tc.wantBefore {
			// The daemon did not apply the requested soft limit, so there is
			// nothing for the entrypoint to raise.
			t.Logf("%s: daemon started the container at soft nofile %d, not %d; skipping", tc.name, before, tc.wantBefore)
			continue
		}
		if inShell != tc.want {
			t.Errorf("%s: soft nofile after raise_nofile_soft_limit = %d, want %d", tc.name, inShell, tc.want)
		}
		if asRunner < tc.want {
			t.Errorf("%s: runner user's soft nofile = %d, want at least %d", tc.name, asRunner, tc.want)
		}
	}
}
