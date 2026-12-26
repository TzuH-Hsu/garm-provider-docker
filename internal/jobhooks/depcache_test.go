package jobhooks

// The dependency cache pre-check (runner-images/common/hooks/dep-cache.sh, ADR-008)
// and the dispatcher's handling of it. The pre-check runs as the runner user
// against the mounted volume; here the volume is a temp directory owned by the
// test's user. An ownership mismatch needs a second user and is a live-gate case.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	depRedirectLine = "Dependency cache: redirected"
	depTimeoutLine  = "Dependency cache: pre-check timed out; tools run on the volume unchecked"
	depAnnotation   = "::warning title=Dependency cache::The persistent %s cache of this repository is damaged; this job uses a job-local cache. It is replaced at the repository's next rotation, or at once for every repository when the operator raises [dep_cache].generation."
)

// depTree is one run's dependency cache mount, runner temp, GITHUB_ENV file and
// event payload.
type depTree struct {
	cache, temp, envFile, payload string
}

func newDepTree(t *testing.T) depTree {
	t.Helper()
	root := t.TempDir()
	tr := depTree{
		cache:   filepath.Join(root, "dep-cache"),
		temp:    filepath.Join(root, "runner-temp"),
		envFile: filepath.Join(root, "github-env"),
		payload: filepath.Join(root, "event.json"),
	}
	for _, d := range []string{tr.cache, tr.temp} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, tr.envFile, "")
	mustWrite(t, tr.payload, payloadPush)
	return tr
}

// env is a trusted job's environment on a trusted-tier pool with the default gate.
func (tr depTree) env(tools string) map[string]string {
	return map[string]string{
		"GARM_DEP_CACHE_DIR":              tr.cache,
		"GARM_DEP_CACHE_TOOLS":            tools,
		"GARM_DEP_CACHE_TIER":             "trusted",
		"GARM_DEP_CACHE_UNTRUSTED":        "fail",
		"GARM_DEP_CACHE_TRUSTED_EVENTS":   "push schedule workflow_dispatch merge_group pull_request",
		"GARM_DEP_CACHE_UNTRUSTED_ACTORS": "dependabot[bot] renovate[bot]",
		"GITHUB_EVENT_NAME":               "push",
		"GITHUB_EVENT_PATH":               tr.payload,
		"GITHUB_ACTOR":                    "maintainer",
		"RUNNER_TEMP":                     tr.temp,
		"GITHUB_ENV":                      tr.envFile,
	}
}

func (tr depTree) githubEnv(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(tr.envFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// depCacheScript is the shipped dep-cache.sh with the test's PATH, so the gate reads
// the payload with jq when the host has it.
func depCacheScript(t *testing.T) string {
	t.Helper()
	return depCacheScriptWithPath(t, os.Getenv("PATH"))
}

// depCacheScriptWithPath is the shipped dep-cache.sh with its fixed PATH replaced,
// reading the settings file next to it (confPathFor).
func depCacheScriptWithPath(t *testing.T, path string) string {
	t.Helper()
	requireBash(t)
	raw, err := os.ReadFile(filepath.Join(hooksDir(t), "dep-cache.sh"))
	if err != nil {
		t.Fatal(err)
	}
	const fixed = "PATH=/usr/bin:/bin\n"
	if strings.Count(string(raw), fixed) != 1 {
		t.Fatalf("dep-cache.sh no longer has exactly one %q line", strings.TrimSpace(fixed))
	}
	dst := filepath.Join(t.TempDir(), "dep-cache.sh")
	mustWrite(t, dst, strings.Replace(string(raw), fixed, "PATH="+shellQuote(path)+"\n", 1))
	patchConf(t, dst)
	return dst
}

// installDepCache puts the shipped dep-cache.sh, with the test's PATH, next to a
// staged dispatcher; both read the same settings file.
func installDepCache(t *testing.T, dispatcher string) {
	t.Helper()
	dst := filepath.Join(filepath.Dir(dispatcher), "dep-cache.sh")
	mustCopy(t, depCacheScriptWithPath(t, os.Getenv("PATH")), dst)
	patchConfAt(t, dst, confPathFor(dispatcher))
}

func isRealDir(t *testing.T, p string) bool {
	t.Helper()
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}

func TestDepCacheCreatesTheGoDirectories(t *testing.T) {
	tr := newDepTree(t)
	r := runDep(t, depCacheScript(t), tr.env("go"))
	r.wantCode(t, 0)
	if r.out != "" {
		t.Fatalf("a healthy pre-check printed %q, want nothing", r.out)
	}
	for _, sub := range []string{"go", "go/mod", "go/build"} {
		if !isRealDir(t, filepath.Join(tr.cache, sub)) {
			t.Errorf("%s was not created", sub)
		}
	}
	if got := tr.githubEnv(t); got != nil {
		t.Fatalf("a healthy pre-check wrote GITHUB_ENV: %v", got)
	}
	// A second run finds them and stays silent.
	if r := runDep(t, depCacheScript(t), tr.env("go")); r.out != "" || r.code != 0 {
		t.Fatalf("second run: code %d output %q", r.code, r.out)
	}
}

// Damage is redirected, never repaired: the tool gets a job-local directory and
// nothing on the volume, or behind a planted link, is touched.
func TestDepCacheRedirectsDamage(t *testing.T) {
	tests := []struct {
		name  string
		plant func(t *testing.T, tr depTree, outside string)
	}{
		{"go is a symlink", func(t *testing.T, tr depTree, outside string) {
			if err := os.Symlink(outside, filepath.Join(tr.cache, "go")); err != nil {
				t.Fatal(err)
			}
		}},
		{"go is a file", func(t *testing.T, tr depTree, _ string) {
			mustWrite(t, filepath.Join(tr.cache, "go"), "x")
		}},
		{"go/mod is a symlink", func(t *testing.T, tr depTree, outside string) {
			if err := os.Mkdir(filepath.Join(tr.cache, "go"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(tr.cache, "go", "mod")); err != nil {
				t.Fatal(err)
			}
		}},
		{"go/build is a file", func(t *testing.T, tr depTree, _ string) {
			if err := os.MkdirAll(filepath.Join(tr.cache, "go", "mod"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(tr.cache, "go", "build"), "x")
		}},
		{"a build cache shard is a file", func(t *testing.T, tr depTree, _ string) {
			if err := os.MkdirAll(filepath.Join(tr.cache, "go", "build"), 0o755); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, filepath.Join(tr.cache, "go", "build", "0a"), "x")
		}},
		{"a build cache shard is a symlink", func(t *testing.T, tr depTree, outside string) {
			if err := os.MkdirAll(filepath.Join(tr.cache, "go", "build"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(tr.cache, "go", "build", "ff")); err != nil {
				t.Fatal(err)
			}
		}},
		{"go/build is read-only", func(t *testing.T, tr depTree, _ string) {
			plantGoDirMode(t, tr, "build", 0o555)
		}},
		{"go/mod cannot be searched", func(t *testing.T, tr depTree, _ string) {
			plantGoDirMode(t, tr, "mod", 0o600)
		}},
		{"go/mod cannot be read", func(t *testing.T, tr depTree, _ string) {
			plantGoDirMode(t, tr, "mod", 0o300)
		}},
		{"the mount root is a symlink", func(t *testing.T, tr depTree, outside string) {
			if err := os.Remove(tr.cache); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, tr.cache); err != nil {
				t.Fatal(err)
			}
		}},
		{"the mount root is missing", func(t *testing.T, tr depTree, _ string) {
			if err := os.Remove(tr.cache); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newDepTree(t)
			outside := t.TempDir()
			tt.plant(t, tr, outside)

			r := runDep(t, depCacheScript(t), tr.env("go"))
			r.wantCode(t, 0)
			if strings.TrimSpace(r.out) != depRedirectLine+" go" {
				t.Fatalf("output = %q, want exactly %q", r.out, depRedirectLine+" go")
			}
			want := []string{
				"GOMODCACHE=" + filepath.Join(tr.temp, "garm-dep-cache", "go", "mod"),
				"GOCACHE=" + filepath.Join(tr.temp, "garm-dep-cache", "go", "build"),
			}
			if got := tr.githubEnv(t); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Fatalf("GITHUB_ENV = %q, want %q", got, want)
			}
			for _, d := range []string{"go/mod", "go/build"} {
				if !isRealDir(t, filepath.Join(tr.temp, "garm-dep-cache", d)) {
					t.Errorf("the job-local %s was not created", d)
				}
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Fatalf("the pre-check wrote behind a planted link: %v", entries)
			}
		})
	}
}

// plantGoDirMode creates the Go directories and leaves go/<sub> with mode, as a job's
// chmod on the shared volume would.
func plantGoDirMode(t *testing.T, tr depTree, sub string, mode os.FileMode) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	for _, d := range []string{"mod", "build"} {
		if err := os.MkdirAll(filepath.Join(tr.cache, "go", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(tr.cache, "go", sub)
	mustChmod(t, dir, mode)
	t.Cleanup(func() { mustChmod(t, dir, 0o755) })
}

// A job that runs go as root on the cache (sudo -E go build) leaves directories below
// go/mod and go/build that later jobs cannot write, so the tool is redirected. A test
// cannot create another user's files, so find is a stand-in for the ownership search;
// the dockerverify suite covers the real one.
func TestDepCacheRedirectsWhenAnotherUserWroteTheCache(t *testing.T) {
	const none = "exit 0"
	tests := []struct {
		name, mod, build string
		redirect         bool
	}{
		{"nothing found", none, none, false},
		{"a root-owned entry in the module cache", `echo "$1/cache"`, none, true},
		{"a root-owned entry in the build cache", none, `echo "$1/00"`, true},
		{"a search that does not end", "exec sleep 30", none, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newDepTree(t)
			bin := toolDir(t, "mkdir", "head", "jq", "timeout", "sleep")
			realFind, err := exec.LookPath("find")
			if err != nil {
				t.Skip("find is not installed")
			}
			mustWrite(t, filepath.Join(bin, "find"), "#!/bin/sh\ncase \"$1\" in\n"+
				"*/go/mod) "+tt.mod+" ;;\n*/go/build) "+tt.build+" ;;\n*) exec "+realFind+" \"$@\" ;;\nesac\n")
			mustChmod(t, filepath.Join(bin, "find"), 0o755)

			r := runDep(t, depCacheScriptWithPath(t, bin), tr.env("go"))
			r.wantCode(t, 0)
			want := ""
			if tt.redirect {
				want = depRedirectLine + " go"
			}
			if got := strings.TrimSpace(r.out); got != want {
				t.Fatalf("output = %q, want %q", got, want)
			}
		})
	}
}

// Without a usable RUNNER_TEMP or GITHUB_ENV there is nowhere safe to redirect to,
// so nothing is written and nothing is printed.
func TestDepCacheWritesNothingWithoutARedirectTarget(t *testing.T) {
	tests := []struct {
		name string
		edit func(env map[string]string)
	}{
		{"RUNNER_TEMP unset", func(env map[string]string) { delete(env, "RUNNER_TEMP") }},
		{"RUNNER_TEMP empty", func(env map[string]string) { env["RUNNER_TEMP"] = "" }},
		{"RUNNER_TEMP relative", func(env map[string]string) { env["RUNNER_TEMP"] = "runner-temp" }},
		{"RUNNER_TEMP with a newline", func(env map[string]string) { env["RUNNER_TEMP"] += "\nGOFLAGS=-x" }},
		{"GITHUB_ENV unset", func(env map[string]string) { delete(env, "GITHUB_ENV") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newDepTree(t)
			mustWrite(t, filepath.Join(tr.cache, "go"), "x")
			env := tr.env("go")
			tt.edit(env)
			r := runDep(t, depCacheScript(t), env)
			r.wantCode(t, 0)
			if r.out != "" {
				t.Fatalf("output = %q, want nothing", r.out)
			}
			if got := tr.githubEnv(t); got != nil {
				t.Fatalf("GITHUB_ENV = %q, want nothing", got)
			}
		})
	}
}

func TestDepCacheDoesNothingWhenNotAsked(t *testing.T) {
	tests := []struct {
		name    string
		tools   string
		withDir bool
	}{
		{"no directory", "go", false},
		{"no tools", "", true},
		{"only tools this release does not implement", "pip uv npm", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newDepTree(t)
			env := tr.env(tt.tools)
			if !tt.withDir {
				delete(env, "GARM_DEP_CACHE_DIR")
			}
			r := runDep(t, depCacheScript(t), env)
			r.wantCode(t, 0)
			if r.out != "" {
				t.Fatalf("output = %q", r.out)
			}
			if entries, _ := os.ReadDir(tr.cache); len(entries) != 0 {
				t.Fatalf("the pre-check created %v", entries)
			}
		})
	}
}

// The one new power is pinned by review of the source: dep-cache.sh writes
// GITHUB_ENV in exactly one place, with printf '%s=%s\n', and only the four names.
func TestDepCacheWritesOnlyTheAllowedNames(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(hooksDir(t), "dep-cache.sh"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	if n := strings.Count(src, `>>"$GITHUB_ENV"`); n != 1 {
		t.Fatalf("dep-cache.sh appends to GITHUB_ENV in %d places, want 1", n)
	}
	if !strings.Contains(src, `printf '%s=%s\n' "$1" "$2" >>"$GITHUB_ENV"`) {
		t.Fatal("the GITHUB_ENV write does not use the printf name=value form")
	}
	allowed := map[string]bool{"GOMODCACHE": true, "GOCACHE": true, "PIP_CACHE_DIR": true, "UV_CACHE_DIR": true}
	var code []string
	for _, line := range strings.Split(src, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			code = append(code, line)
		}
	}
	calls := regexp.MustCompile(`\bset_env\s+(\S+)`).FindAllStringSubmatch(strings.Join(code, "\n"), -1)
	if len(calls) < 2 {
		t.Fatalf("found %d set_env calls, want the two Go ones at least", len(calls))
	}
	for _, c := range calls {
		if !allowed[c[1]] {
			t.Errorf("dep-cache.sh sets %s in GITHUB_ENV", c[1])
		}
	}
	// No other shipped hook touches GITHUB_ENV or GITHUB_PATH except to drop them.
	err = filepath.WalkDir(hooksDir(t), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, "dep-cache.sh") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(b), "\n") {
			code := strings.TrimSpace(line)
			if strings.HasPrefix(code, "#") {
				continue
			}
			if (strings.Contains(code, "GITHUB_ENV") || strings.Contains(code, "GITHUB_PATH")) && !strings.Contains(code, "env -u GITHUB_ENV -u GITHUB_PATH") {
				t.Errorf("%s uses GITHUB_ENV or GITHUB_PATH: %s", filepath.Base(p), code)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// --- the dispatcher ----------------------------------------------------------------

// stageDepCache puts a stand-in dep-cache.sh next to a staged dispatcher.
func stageDepCache(t *testing.T, body string) (dispatcher, dropins string) {
	t.Helper()
	dispatcher, dropins = stage(t)
	mustWrite(t, filepath.Join(filepath.Dir(dispatcher), "dep-cache.sh"), body)
	return dispatcher, dropins
}

func TestDispatcherTurnsARedirectIntoAFixedAnnotation(t *testing.T) {
	tests := []struct {
		name, line, tools string
	}{
		{"go", "Dependency cache: redirected go", "go"},
		{"every known tool", "Dependency cache: redirected go pip uv npm", "go pip uv npm"},
		{"an unknown token drops the line", "Dependency cache: redirected go cargo", ""},
		{"a workflow command drops the line", "Dependency cache: redirected go::error::planted", ""},
		{"a glob drops the line", "Dependency cache: redirected *", ""},
		{"no tool drops the line", "Dependency cache: redirected ", ""},
		{"another prefix is dropped", "::warning::Dependency cache: redirected go", ""},
		{"free text is dropped", "something else", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, _ := stageDepCache(t, "printf '%s\\n' "+shellQuote(tt.line)+"\necho second line\n")
			r := runDep(t, d, nil)
			r.wantCode(t, 0)
			r.mustNotHave(t, "second line", depRedirectLine)
			got := r.linesWithPrefix("::warning title=Dependency cache::")
			if tt.tools == "" {
				if len(got) != 0 {
					t.Fatalf("annotation %q from %q, want none", got, tt.line)
				}
				return
			}
			want := strings.Replace(depAnnotation, "%s", tt.tools, 1)
			if len(got) != 1 || got[0] != want {
				t.Fatalf("annotations = %q, want [%q]", got, want)
			}
		})
	}
}

// The pre-check runs whatever GARM_JOB_HOOKS says, and its status never fails the
// job.
func TestDispatcherRunsTheDepCachePreCheckWhateverTheMode(t *testing.T) {
	for _, mode := range []string{"fail", "warn", "off", "bogus"} {
		t.Run(mode, func(t *testing.T) {
			trace, env := traceEnv(t)
			env["GARM_JOB_HOOKS"] = mode
			d, _ := stageDepCache(t, traceCheck("dep-cache")+"exit 3\n")
			r := runDep(t, d, env)
			r.wantCode(t, 0)
			if got := readTrace(t, trace); strings.Join(got, ",") != "dep-cache" {
				t.Fatalf("the pre-check did not run in mode %s: %v", mode, got)
			}
		})
	}
}

// The pre-check keeps GITHUB_ENV; the drop-ins do not get it, nor GITHUB_PATH.
func TestDispatcherHandsGitHubEnvOnlyToThePreCheck(t *testing.T) {
	trace, env := traceEnv(t)
	env["GITHUB_ENV"] = "/tmp/env-file"
	env["GITHUB_PATH"] = "/tmp/path-file"
	d, dropins := stageDepCache(t, `echo "pre:${GITHUB_ENV-unset}" >> "$TRACE"`+"\n")
	addCheck(t, dropins, "10-probe.sh", `echo "dropin:${GITHUB_ENV-unset}:${GITHUB_PATH-unset}" >> "$TRACE"`+"\n")
	r := runDep(t, d, env)
	r.wantCode(t, 0)
	got := strings.Join(readTrace(t, trace), ",")
	if got != "pre:/tmp/env-file,dropin:unset:unset" {
		t.Fatalf("trace = %q", got)
	}
}

// A hanging pre-check is cut off and leaves one fixed line, and the job runs, also on
// a pool with an active trust gate: the gate has passed the job by then. The limit is a
// constant, so the test shortens it in its own copy.
func TestDispatcherTimesOutTheDepCachePreCheck(t *testing.T) {
	_, active := gateEnv(t)
	for name, env := range map[string]map[string]string{"gate inactive": nil, "gate active": active} {
		t.Run(name, func(t *testing.T) { checkPreCheckTimeout(t, env) })
	}
}

func checkPreCheckTimeout(t *testing.T, env map[string]string) {
	t.Helper()
	requireTimeout(t)
	d, _ := stageDepCache(t, "[ \"$1\" != gate ] || exit 0\necho 'Dependency cache: redirected go'\nsleep 60\n")
	src, err := os.ReadFile(d)
	if err != nil {
		t.Fatal(err)
	}
	const shipped = "readonly DEP_CACHE_TIMEOUT_SECONDS=10\n"
	if strings.Count(string(src), shipped) != 1 {
		t.Fatalf("the dispatcher no longer declares %q", strings.TrimSpace(shipped))
	}
	mustWrite(t, d, strings.Replace(string(src), shipped, "readonly DEP_CACHE_TIMEOUT_SECONDS=1\n", 1))

	start := time.Now()
	r := runDep(t, d, env)
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("a hanging pre-check held the hook for %s", elapsed)
	}
	r.wantCode(t, 0)
	if lines := r.linesWithPrefix("Dependency cache:"); len(lines) != 1 || lines[0] != depTimeoutLine {
		t.Fatalf("lines = %q, want exactly %q", lines, depTimeoutLine)
	}
	r.mustNotHave(t, "::warning title=Dependency cache::")
}

// Each stage does its own part only, so the dispatcher can limit them separately: the
// gate decides without touching the volume, and the pre-check decides nothing. Without
// a known stage the script does both.
func TestDepCacheStages(t *testing.T) {
	for _, tt := range []struct {
		stage          string
		gates, prepare bool
	}{
		{"gate", true, false},
		{"precheck", false, true},
		{"", true, true},
		{"other", true, true},
	} {
		t.Run("stage "+tt.stage, func(t *testing.T) {
			run := func(event string) (result, depTree) {
				tr := newDepTree(t)
				env := tr.env("go")
				env["GITHUB_EVENT_NAME"] = event
				script := depCacheScript(t)
				conf, rest := splitDepInputs(env)
				writeConfFile(t, confPathFor(script), confBody(conf))
				return runHook(t, script, rest, tt.stage), tr
			}
			r, tr := run("push")
			r.wantCode(t, 0)
			if got := isRealDir(t, filepath.Join(tr.cache, "go", "mod")); got != tt.prepare {
				t.Errorf("a trusted job: the volume was prepared: %v, want %v", got, tt.prepare)
			}
			r, tr = run("issue_comment")
			want, code := "", 0
			if tt.gates {
				want, code = "Dependency cache: untrusted event\n", 20
			}
			r.wantCode(t, code)
			if r.out != want {
				t.Errorf("an untrusted job: output %q, want %q", r.out, want)
			}
			if got := isRealDir(t, filepath.Join(tr.cache, "go", "mod")); got == tt.gates {
				t.Errorf("an untrusted job: the volume was prepared: %v, want %v", got, !tt.gates)
			}
		})
	}
}

// The shipped dispatcher with the shipped pre-check, end to end: a planted symlink
// becomes one annotation and a job-local redirect.
func TestShippedDepCachePreCheckThroughTheDispatcher(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	d := filepath.Join(root, "job-started.sh")
	mustCopy(t, filepath.Join(hooksDir(t), "job-started.sh"), d)
	mustCopy(t, filepath.Join(hooksDir(t), "dep-cache.sh"), filepath.Join(root, "dep-cache.sh"))
	patchConf(t, d)
	patchConf(t, filepath.Join(root, "dep-cache.sh"))

	tr := newDepTree(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(tr.cache, "go")); err != nil {
		t.Fatal(err)
	}
	r := runDep(t, d, tr.env("go"))
	r.mustNotHave(t, "Dependency cache trust gate")
	r.wantCode(t, 0)
	if got := r.linesWithPrefix("::warning title=Dependency cache::"); len(got) != 1 || got[0] != strings.Replace(depAnnotation, "%s", "go", 1) {
		t.Fatalf("annotations = %q", got)
	}
	r.mustNotHave(t, depRedirectLine)
	if got := tr.githubEnv(t); len(got) != 2 {
		t.Fatalf("GITHUB_ENV = %q, want the two Go redirects", got)
	}
}
