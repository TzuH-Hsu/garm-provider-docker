package jobhooks

// The dependency cache settings file (ADR-008, Amendments): the entrypoint writes
// the provider's GARM_DEP_CACHE_* values to a root-owned, read-only file before the
// runner starts, and the dispatcher and dep-cache.sh read the gate's inputs only
// from it. In production the file is /etc/garm/dep-cache.conf and must be owned by
// root; the tests run as an unprivileged user, so each copy of a script reads a
// file next to it, which must be owned by the test's user.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"
)

const (
	shippedConfPath = "readonly DEP_CACHE_CONF=/etc/garm/dep-cache.conf\n"
	shippedConfUID  = "readonly DEP_CACHE_CONF_UID=0\n"
	confHeader      = "garm-dep-cache v1"

	readerStart = "# --- dep-cache.conf reader: keep identical in job-started.sh and dep-cache.sh ---\n"
	readerEnd   = "# --- end of the dep-cache.conf reader ---\n"
)

// depConfigAnnotation is the dispatcher's annotation for a bad settings file.
func depConfigAnnotation(dispatcher string) string {
	return depGateTitle + "The runner's dependency cache settings (" + confPathFor(dispatcher) +
		") are missing, unreadable or malformed, so the trust gate cannot decide whether this job may use a cache the repository's trusted jobs share, and the runner ends the job before its first step, whatever the steps' conditions are. The runner image's entrypoint writes the file as root before the runner starts; use an image whose stock entrypoint runs as root."
}

// confKeys maps the provider's variables to the settings file's keys, in the
// file's order.
var confKeys = []struct{ env, key string }{
	{"GARM_DEP_CACHE_DIR", "dir"},
	{"GARM_DEP_CACHE_TOOLS", "tools"},
	{"GARM_DEP_CACHE_TIER", "tier"},
	{"GARM_DEP_CACHE_UNTRUSTED", "untrusted"},
	{"GARM_DEP_CACHE_TRUSTED_EVENTS", "trusted_events"},
	{"GARM_DEP_CACHE_UNTRUSTED_ACTORS", "untrusted_actors"},
}

// confPathFor is where a patched copy of a hook script reads the settings file.
func confPathFor(script string) string {
	return filepath.Join(filepath.Dir(script), "garm", "dep-cache.conf")
}

// patchConf rewrites a copied hook script so it reads the settings file next to it,
// owned by the test's user.
func patchConf(t *testing.T, script string) {
	t.Helper()
	patchConfAt(t, script, confPathFor(script))
}

// patchConfAt rewrites a hook script, shipped or already patched, so it reads the
// settings file at conf, owned by the test's user, and a dispatcher so it never looks
// at the machine's own processes (patchProc).
func patchConfAt(t *testing.T, script, conf string) {
	t.Helper()
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	pathRE := regexp.MustCompile(`(?m)^readonly DEP_CACHE_CONF=.*\n`)
	uidRE := regexp.MustCompile(`(?m)^readonly DEP_CACHE_CONF_UID=.*\n`)
	if len(pathRE.FindAllString(src, -1)) != 1 || len(uidRE.FindAllString(src, -1)) != 1 {
		t.Fatalf("%s no longer has exactly one DEP_CACHE_CONF and one DEP_CACHE_CONF_UID line", filepath.Base(script))
	}
	src = pathRE.ReplaceAllLiteralString(src, "readonly DEP_CACHE_CONF="+shellQuote(conf)+"\n")
	src = uidRE.ReplaceAllLiteralString(src, "readonly DEP_CACHE_CONF_UID="+strconv.Itoa(os.Getuid())+"\n")
	mustWrite(t, script, patchProc(t, script, src))
}

// confBody is the settings file the entrypoint writes for these provider values.
func confBody(values map[string]string) string {
	var b strings.Builder
	b.WriteString(confHeader + "\n")
	for _, k := range confKeys {
		fmt.Fprintf(&b, "%s=%s\n", k.key, values[k.env])
	}
	return b.String()
}

// writeConfFile writes body as the settings file at path, mode 0644 in a 0755
// directory whatever the umask, so the reader's write-permission checks pass.
func writeConfFile(t *testing.T, path, body string) {
	t.Helper()
	mustWrite(t, path, body)
	if err := os.Chmod(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
}

// splitDepInputs separates the provider's GARM_DEP_CACHE_* values, which belong in
// the settings file, from the rest of env, which is the job's environment.
func splitDepInputs(env map[string]string) (conf, rest map[string]string) {
	conf, rest = map[string]string{}, map[string]string{}
	for k, v := range env {
		if strings.HasPrefix(k, "GARM_DEP_CACHE_") {
			conf[k] = v
		} else {
			rest[k] = v
		}
	}
	return conf, rest
}

// runDep runs a patched hook script with env's GARM_DEP_CACHE_* values written to
// its settings file, as the entrypoint would, and only the rest in its environment.
func runDep(t *testing.T, script string, env map[string]string) result {
	t.Helper()
	conf, rest := splitDepInputs(env)
	writeConfFile(t, confPathFor(script), confBody(conf))
	return runHook(t, script, rest)
}

// The reader is the same code in both scripts, so they can never disagree on
// whether a file is valid.
func TestDepCacheConfReaderIsTheSameInBothScripts(t *testing.T) {
	block := func(name string) string {
		raw, err := os.ReadFile(filepath.Join(hooksDir(t), name))
		if err != nil {
			t.Fatal(err)
		}
		src := string(raw)
		i, j := strings.Index(src, readerStart), strings.Index(src, readerEnd)
		if i < 0 || j < i || strings.Count(src, readerStart) != 1 {
			t.Fatalf("%s lacks exactly one reader block", name)
		}
		return src[i:j]
	}
	if block("job-started.sh") != block("dep-cache.sh") {
		t.Fatal("the dep-cache.conf reader differs between job-started.sh and dep-cache.sh")
	}
}

// The entrypoint and the hooks agree on the file's path and header, and the hooks
// expect it to be owned by root.
func TestEntrypointWritesTheFileTheHooksRead(t *testing.T) {
	for _, name := range []string{"job-started.sh", "dep-cache.sh"} {
		raw, err := os.ReadFile(filepath.Join(hooksDir(t), name))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range []string{shippedConfPath, shippedConfUID} {
			if strings.Count(string(raw), line) != 1 {
				t.Errorf("%s lacks exactly one %q line", name, strings.TrimSpace(line))
			}
		}
	}
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "runner-images", "common", "entrypoint.sh"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, want := range []string{
		`readonly DEP_CACHE_CONF="/etc/garm/dep-cache.conf"`,
		`readonly DEP_CACHE_CONF_HEADER="` + confHeader + `"`,
		"chmod 0444", "chown root:root", "mv -fT",
		"  write_dep_cache_conf\n",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("entrypoint.sh lacks %q", want)
		}
	}
	// It is written before the runner starts.
	if i, j := strings.Index(src, "  write_dep_cache_conf\n"), strings.Index(src, "  exec_as_runner ./run.sh"); i < 0 || j < i {
		t.Error("write_dep_cache_conf must run before exec_as_runner")
	}
	hook, err := os.ReadFile(filepath.Join(hooksDir(t), "dep-cache.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(hook), `readonly DEP_CACHE_CONF_HEADER="`+confHeader+`"`) {
		t.Error("dep-cache.sh reads another header")
	}
}

// entrypointConf runs the real entrypoint's dep_cache_conf_content with env.
func entrypointConf(t *testing.T, env map[string]string) result {
	t.Helper()
	script := filepath.Join(t.TempDir(), "conf.sh")
	mustWrite(t, script, "source "+shellQuote(entrypointPath(t))+"\ndep_cache_conf_content\n")
	return runHook(t, script, env)
}

func entrypointPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(repoRoot(t), "runner-images", "common", "entrypoint.sh")
}

// What the entrypoint writes is what the gate accepts: a trusted-tier runner's file
// gates a fork, and a runner without a dependency cache gets a valid empty file.
func TestEntrypointConfRoundTrip(t *testing.T) {
	requireBash(t)
	tr := newDepTree(t)
	full := tr.env("go")
	conf, rest := splitDepInputs(full)

	r := entrypointConf(t, conf)
	r.wantCode(t, 0)
	if r.out != confBody(conf) {
		t.Fatalf("entrypoint wrote\n%s\nwant\n%s", r.out, confBody(conf))
	}

	script := depCacheScript(t)
	writeConfFile(t, confPathFor(script), r.out)
	rest["GITHUB_EVENT_NAME"] = "pull_request"
	mustWrite(t, tr.payload, payloadForkPR)
	checkGate(t, runHook(t, script, rest), tr, "fork")

	empty := entrypointConf(t, nil)
	empty.wantCode(t, 0)
	if empty.out != confBody(nil) {
		t.Fatalf("entrypoint wrote %q for a runner without a dependency cache", empty.out)
	}
	writeConfFile(t, confPathFor(script), empty.out)
	if r := runHook(t, script, rest); r.code != 0 || r.out != "" {
		t.Fatalf("no dependency cache: code %d output %q", r.code, r.out)
	}
}

// A value with a line break would add a line of its own, so the entrypoint refuses.
func TestEntrypointConfRefusesALineBreak(t *testing.T) {
	requireBash(t)
	for _, v := range []string{"push\nuntrusted=allow", "push\runtrusted=allow"} {
		r := entrypointConf(t, map[string]string{"GARM_DEP_CACHE_TRUSTED_EVENTS": v})
		if r.code == 0 {
			t.Fatalf("a value %q was accepted: %q", v, r.out)
		}
	}
}

// The runner sets the variables in its .env file over the container's, so a line there
// replaces the hook with the trust gate. The provider cannot see that file, so the
// entrypoint does not start a runner with a dependency cache then.
func TestEntrypointRefusesAnEnvFileThatReplacesTheHook(t *testing.T) {
	requireBash(t)
	const own = "ACTIONS_RUNNER_HOOK_JOB_STARTED=/opt/own/hook.sh"
	mounted := map[string]string{"GARM_DEP_CACHE_DIR": "/opt/dep-cache"}
	none := map[string]string{}
	for name, tt := range map[string]struct {
		file    string // "-" writes no file
		env     map[string]string
		refused bool
	}{
		"another hook":                  {"LANG=C.UTF-8\n" + own + "\n", mounted, true},
		"no trailing newline":           {own, mounted, true},
		"an empty value":                {"ACTIONS_RUNNER_HOOK_JOB_STARTED=\n", mounted, true},
		"a carriage return ends a line": {"LANG=C.UTF-8\r" + own + "\r", mounted, true},
		"a byte order mark in front":    {"\ufeff" + own + "\n", mounted, true},
		"UTF-16":                        {utf16LE("\ufeff" + own + "\n"), mounted, true},
		"UTF-16 without a cache":        {utf16LE("\ufeff" + own + "\n"), none, false},
		"no dependency cache":           {own + "\n", none, false},
		"no file":                       {"-", mounted, false},
		"an empty file":                 {"", mounted, false},
		"other variables only":          {"LANG=C.UTF-8\nACTIONS_RUNNER_HOOK_JOB_COMPLETED=/opt/own/hook.sh\n", mounted, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			script, file := filepath.Join(dir, "check.sh"), filepath.Join(dir, ".env")
			if tt.file != "-" {
				mustWrite(t, file, tt.file)
			}
			mustWrite(t, script, "source "+shellQuote(entrypointPath(t))+"\nrefuse_replaced_hook "+shellQuote(file)+"\necho started\n")
			r := runHook(t, script, tt.env)
			if !tt.refused {
				r.wantCode(t, 0)
				r.mustHave(t, "started\n")
				return
			}
			r.wantCode(t, 1)
			r.mustHave(t, "[entrypoint] ", "ACTIONS_RUNNER_HOOK_JOB_STARTED", file)
			r.mustNotHave(t, "started\n")
		})
	}
}

// utf16LE encodes ASCII text and a byte order mark the way a Windows editor saves it.
func utf16LE(s string) string {
	var b strings.Builder
	for _, u := range utf16.Encode([]rune(s)) {
		b.WriteByte(byte(u))
		b.WriteByte(byte(u >> 8))
	}
	return b.String()
}

// The entrypoint makes that check before it registers or starts a runner.
func TestEntrypointChecksTheEnvFileFirst(t *testing.T) {
	raw, err := os.ReadFile(entrypointPath(t))
	if err != nil {
		t.Fatal(err)
	}
	_, main, _ := strings.Cut(string(raw), "\nmain() {\n")
	check := strings.Index(main, "\n  refuse_replaced_hook \"${RUNNER_DIR}/.env\"\n")
	register := strings.Index(main, "\n    install_jit_credentials\n")
	if check < 0 || register < 0 || check > register {
		t.Errorf("main checks .env at %d and installs the credentials at %d", check, register)
	}
}

// confCase is one settings file the reader must refuse.
type confCase struct {
	name string
	// edit changes the valid file at path; uid, when set, is the owner the reader
	// expects instead of the test's user.
	edit func(t *testing.T, path string)
	uid  int
}

func validConf(t *testing.T) string {
	t.Helper()
	conf, _ := splitDepInputs(newDepTree(t).env("go"))
	return confBody(conf)
}

func replaceLine(old, repl string) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		found := false
		for i, l := range lines {
			if strings.HasPrefix(l, old) {
				lines[i] = repl
				found = true
			}
		}
		if !found {
			t.Fatalf("no line starts with %q", old)
		}
		writeConfFile(t, path, strings.Join(lines, "\n"))
	}
}

var badConfs = []confCase{
	{name: "missing", edit: func(t *testing.T, path string) { mustRemove(t, path) }},
	{name: "a symlink to a valid file", edit: func(t *testing.T, path string) {
		real := filepath.Join(t.TempDir(), "real.conf")
		writeConfFile(t, real, validConf(t))
		mustRemove(t, path)
		if err := os.Symlink(real, path); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "a directory", edit: func(t *testing.T, path string) {
		mustRemove(t, path)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}},
	{name: "group-writable", edit: func(t *testing.T, path string) { mustChmod(t, path, 0o664) }},
	{name: "world-writable", edit: func(t *testing.T, path string) { mustChmod(t, path, 0o646) }},
	{name: "in a group-writable directory", edit: func(t *testing.T, path string) { mustChmod(t, filepath.Dir(path), 0o775) }},
	{name: "owned by someone else", uid: os.Getuid() + 1},
	{name: "empty", edit: func(t *testing.T, path string) { writeConfFile(t, path, "") }},
	{name: "a wrong header", edit: replaceLine(confHeader, "garm-dep-cache v2")},
	{name: "no trailing newline", edit: func(t *testing.T, path string) {
		writeConfFile(t, path, strings.TrimSuffix(validConf(t), "\n"))
	}},
	{name: "a missing line", edit: replaceLine("untrusted_actors=", "")},
	{name: "an extra line", edit: func(t *testing.T, path string) {
		writeConfFile(t, path, validConf(t)+"untrusted=allow\n")
	}},
	{name: "reordered lines", edit: func(t *testing.T, path string) {
		body := validConf(t)
		lines := strings.Split(body, "\n")
		lines[3], lines[4] = lines[4], lines[3]
		writeConfFile(t, path, strings.Join(lines, "\n"))
	}},
	{name: "an unknown tier", edit: replaceLine("tier=", "tier=public")},
	{name: "an unknown mode", edit: replaceLine("untrusted=", "untrusted=maybe")},
	{name: "a relative mount point", edit: replaceLine("dir=", "dir=dep-cache")},
	{name: "a shell character in the events", edit: replaceLine("trusted_events=", "trusted_events=push;issue_comment")},
	{name: "a key with spaces", edit: replaceLine("tools=", "tools =go")},
	{name: "oversized", edit: func(t *testing.T, path string) {
		writeConfFile(t, path, validConf(t)+strings.Repeat("#", 8192))
	}},
}

func mustRemove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func mustChmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// setConfUID makes a patched script expect uid as the file's owner.
func setConfUID(t *testing.T, script string, uid int) {
	t.Helper()
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	cur := "readonly DEP_CACHE_CONF_UID=" + strconv.Itoa(os.Getuid()) + "\n"
	if !strings.Contains(string(raw), cur) {
		t.Fatalf("%s is not patched", script)
	}
	mustWrite(t, script, strings.Replace(string(raw), cur, "readonly DEP_CACHE_CONF_UID="+strconv.Itoa(uid)+"\n", 1))
}

// prepareBadConf writes a valid file for script, then applies the case.
func prepareBadConf(t *testing.T, script string, tc confCase) {
	t.Helper()
	path := confPathFor(script)
	writeConfFile(t, path, validConf(t))
	if tc.edit != nil {
		tc.edit(t, path)
	}
	if tc.uid != 0 {
		setConfUID(t, script, tc.uid)
	}
}

// Whatever is wrong with the file, dep-cache.sh stops the job with reason config
// before it touches the volume, even for a job that would otherwise be trusted.
func TestDepCacheRefusesABadConf(t *testing.T) {
	for _, tc := range badConfs {
		t.Run(tc.name, func(t *testing.T) {
			tr := newDepTree(t)
			script := depCacheScript(t)
			prepareBadConf(t, script, tc)
			_, rest := splitDepInputs(tr.env("go"))
			checkGate(t, runHook(t, script, rest), tr, "config")
		})
	}
}

// The dispatcher fails the job on a bad file, before dep-cache.sh or any drop-in
// runs and whatever GARM_JOB_HOOKS says, even on a runner without a dependency
// cache.
func TestDispatcherFailsClosedOnABadConf(t *testing.T) {
	for _, tc := range badConfs {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []string{"fail", "off"} {
				trace, env := traceEnv(t)
				env["GARM_JOB_HOOKS"] = mode
				d, dropins := stageDepCache(t, traceCheck("dep-cache"))
				addCheck(t, dropins, "10-probe.sh", traceCheck("dropin"))
				prepareBadConf(t, d, tc)
				runJobWith(t, d, env, simOptions{}).mustBeRefused(t, depConfigAnnotation(d))
				if got := readTrace(t, trace); len(got) != 0 {
					t.Fatalf("mode %s: ran %v after a bad settings file", mode, got)
				}
			}
		})
	}
}

// The gate never reads GARM_DEP_CACHE_* from the environment: a job whose
// environment claims the untrusted tier, allow, an extra event, no untrusted actors
// or no dependency cache at all is still gated by the file.
func TestTheGateIgnoresTheEnvironment(t *testing.T) {
	overrides := []struct {
		name string
		env  map[string]string
		job  map[string]string
		want string
	}{
		{"tier", map[string]string{"GARM_DEP_CACHE_TIER": "untrusted"}, map[string]string{"GITHUB_EVENT_NAME": "issue_comment"}, "event"},
		{"mode", map[string]string{"GARM_DEP_CACHE_UNTRUSTED": "allow"}, map[string]string{"GITHUB_ACTOR": "dependabot[bot]"}, "actor"},
		{"events", map[string]string{"GARM_DEP_CACHE_TRUSTED_EVENTS": "issue_comment"}, map[string]string{"GITHUB_EVENT_NAME": "issue_comment"}, "event"},
		{"actors", map[string]string{"GARM_DEP_CACHE_UNTRUSTED_ACTORS": ""}, map[string]string{"GITHUB_ACTOR": "dependabot[bot]"}, "actor"},
		{"no cache", map[string]string{"GARM_DEP_CACHE_DIR": ""}, map[string]string{"GITHUB_EVENT_NAME": "issue_comment"}, "event"},
	}
	for _, o := range overrides {
		t.Run(o.name, func(t *testing.T) {
			tr := newDepTree(t)
			script := depCacheScript(t)
			conf, rest := splitDepInputs(tr.env("go"))
			writeConfFile(t, confPathFor(script), confBody(conf))
			for k, v := range o.job {
				rest[k] = v
			}
			for k, v := range o.env {
				rest[k] = v
			}
			checkGate(t, runHook(t, script, rest), tr, o.want)

			d, _ := stage(t)
			installDepCache(t, d)
			writeConfFile(t, confPathFor(d), confBody(conf))
			runJobWith(t, d, rest, simOptions{}).mustBeRefused(t, depGateAnnotation(o.want))
		})
	}
}

// If dep-cache.sh reports a bad settings file while the dispatcher's gate is active,
// the job fails with the config annotation.
func TestDispatcherMapsTheConfigReason(t *testing.T) {
	_, env := gateEnv(t)
	d, _ := stageDepCache(t, "echo 'Dependency cache: untrusted config'\nexit 20\n")
	runJob(t, d, env).mustBeRefused(t, depConfigAnnotation(d))
}
