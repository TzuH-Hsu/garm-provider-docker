package jobhooks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The DinD image cache's trust attestation (runner-images/common/hooks/slot-trust.sh,
// ADR-006). The tests run a copy of the script whose request path, attestation
// directory and PATH point into a temp tree; everything else is the shipped file.

const testTrustToken = "0123456789abcdef0123456789abcdef"

// testTokenLine is the request and attestation line carrying testTrustToken.
const testTokenLine = "token" + "=" + testTrustToken + "\n"

const defaultTrustRequest = "version=1\ntoken=" + testTrustToken +
	"\nevents=push schedule workflow_dispatch merge_group\nuntrusted_actors=dependabot[bot] renovate[bot]\n"

// trustTree is one staged copy of slot-trust.sh.
type trustTree struct {
	script, request, attestation, root string
}

// stageTrust copies slot-trust.sh with its fixed paths moved into a temp tree and
// its PATH replaced by path.
func stageTrust(t *testing.T, path string) trustTree {
	t.Helper()
	requireBash(t)
	root := t.TempDir()
	raw, err := os.ReadFile(filepath.Join(hooksDir(t), "slot-trust.sh"))
	if err != nil {
		t.Fatal(err)
	}
	tree := trustTree{
		script:      filepath.Join(root, "slot-trust.sh"),
		request:     filepath.Join(root, "run", "slot-trust-request"),
		attestation: filepath.Join(root, "var", "garm-slot-trust", "attestation"),
		root:        root,
	}
	src := string(raw)
	for old, repl := range map[string]string{
		"PATH=/usr/bin:/bin\n":                                 "PATH=" + shellQuote(path) + "\n",
		"readonly REQUEST_FILE=/run/garm/slot-trust-request\n": "readonly REQUEST_FILE=" + tree.request + "\n",
		"readonly ATTEST_DIR=/var/tmp/garm-slot-trust\n":       "readonly ATTEST_DIR=" + filepath.Dir(tree.attestation) + "\n",
	} {
		if strings.Count(src, old) != 1 {
			t.Fatalf("slot-trust.sh no longer has exactly one %q line", strings.TrimSpace(old))
		}
		src = strings.Replace(src, old, repl, 1)
	}
	mustWrite(t, tree.script, src)
	return tree
}

// shellQuote single-quotes s for a shell assignment.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// run runs the staged script with a request (none if empty), an event payload (none
// if empty) and env, and returns the attestation ("" when none was written).
func (tr trustTree) run(t *testing.T, request, payload string, env map[string]string) (string, result) {
	t.Helper()
	if request != "" {
		mustWrite(t, tr.request, request)
	}
	full := map[string]string{}
	for k, v := range env {
		full[k] = v
	}
	if payload != "" {
		p := filepath.Join(tr.root, "event.json")
		mustWrite(t, p, payload)
		full["GITHUB_EVENT_PATH"] = p
	}
	r := runHook(t, tr.script, full)
	if _, err := os.Stat(tr.request); err == nil {
		t.Error("the trust request outlived the hook, so a step could read the token")
	}
	b, err := os.ReadFile(tr.attestation)
	if os.IsNotExist(err) {
		return "", r
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b), r
}

const (
	payloadMain        = `{"repository": {"default_branch": "main"}}`
	payloadMergeQueue  = `{"repository": {"default_branch": "main"}, "merge_group": {"base_ref": "refs/heads/main"}}`
	payloadMergeOther  = `{"repository": {"default_branch": "main"}, "merge_group": {"base_ref": "refs/heads/release"}}`
	payloadSchedule    = `{"schedule": "0 3 * * *"}`
	payloadNotAnObject = `["not", "an", "object"]`
)

func TestSlotTrustMatrix(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		payload string
		want    string // "trusted" or the untrusted reason
	}{
		{"push to the default branch", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}, payloadMain, "trusted"},
		{"push merging a bot pull request", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer", "GITHUB_TRIGGERING_ACTOR": "maintainer"}, payloadMain, "trusted"},
		{"push to another branch", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/feature", "GITHUB_ACTOR": "maintainer"}, payloadMain, "ref_not_default"},
		{"push of a tag", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/tags/v1.0.0", "GITHUB_ACTOR": "maintainer"}, payloadMain, "ref_not_default"},
		{"push by a dependency bot", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "dependabot[bot]"}, payloadMain, "actor_not_trusted"},
		{"re-run triggered by a dependency bot", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer", "GITHUB_TRIGGERING_ACTOR": "renovate[bot]"}, payloadMain, "actor_not_trusted"},
		{"actor that only contains a listed name", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "dependabot"}, payloadMain, "trusted"},
		{"pull request", map[string]string{"GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/1/merge", "GITHUB_ACTOR": "maintainer"}, payloadMain, "event_not_trusted"},
		{"pull_request_target on the default branch", map[string]string{"GITHUB_EVENT_NAME": "pull_request_target", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "outsider"}, payloadMain, "event_not_trusted"},
		{"workflow_dispatch on the default branch", map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}, payloadMain, "trusted"},
		{"workflow_dispatch on another branch", map[string]string{"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_REF": "refs/heads/feature", "GITHUB_ACTOR": "maintainer"}, payloadMain, "ref_not_default"},
		{"merge queue into the default branch", map[string]string{"GITHUB_EVENT_NAME": "merge_group", "GITHUB_REF": "refs/heads/gh-readonly-queue/main/pr-1-abc", "GITHUB_ACTOR": "maintainer"}, payloadMergeQueue, "trusted"},
		{"merge queue into another branch", map[string]string{"GITHUB_EVENT_NAME": "merge_group", "GITHUB_REF": "refs/heads/gh-readonly-queue/release/pr-1-abc", "GITHUB_ACTOR": "maintainer"}, payloadMergeOther, "ref_not_default"},
		{"schedule without a repository in the payload", map[string]string{"GITHUB_EVENT_NAME": "schedule", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}, payloadSchedule, "trusted"},
		{"schedule with a default branch", map[string]string{"GITHUB_EVENT_NAME": "schedule", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}, payloadMain, "trusted"},
		{"push without a payload", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}, "", "default_branch_unknown"},
		{"push with an unreadable payload", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}, "{not json", "default_branch_unknown"},
		{"push with a payload that is not an object", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}, payloadNotAnObject, "default_branch_unknown"},
		{"no event name", map[string]string{"GITHUB_REF": "refs/heads/main"}, payloadMain, "no_event"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := stageTrust(t, os.Getenv("PATH"))
			got, r := tr.run(t, defaultTrustRequest, tt.payload, tt.env)
			r.wantCode(t, 0)
			assertAttestation(t, got, tt.want)
			if strings.Contains(r.out, "::") {
				t.Errorf("the hook printed a workflow command: %q", r.out)
			}
		})
	}
}

// assertAttestation checks an attestation against "trusted" or an untrusted reason.
// The token appears only in a trusted one.
func assertAttestation(t *testing.T, got, want string) {
	t.Helper()
	if !strings.HasPrefix(got, "garm-slot-trust v1\n") {
		t.Fatalf("attestation = %q, want the v1 header", got)
	}
	if want == "trusted" {
		if !strings.Contains(got, "verdict=trusted\n") || !strings.Contains(got, testTokenLine) {
			t.Errorf("attestation = %q, want trusted with the token", got)
		}
		return
	}
	if !strings.Contains(got, "verdict=untrusted\nreason="+want+"\n") {
		t.Errorf("attestation = %q, want untrusted for %s", got, want)
	}
	if strings.Contains(got, testTrustToken) {
		t.Errorf("an untrusted attestation carries the token: %q", got)
	}
}

func TestSlotTrustHonoursTheConfiguredLists(t *testing.T) {
	tr := stageTrust(t, os.Getenv("PATH"))
	req := "version=1\ntoken=" + testTrustToken + "\nevents=push\nuntrusted_actors=release-bot[bot]\n"
	env := map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "release-bot[bot]"}
	got, _ := tr.run(t, req, payloadMain, env)
	assertAttestation(t, got, "actor_not_trusted")

	tr = stageTrust(t, os.Getenv("PATH"))
	env = map[string]string{"GITHUB_EVENT_NAME": "schedule", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}
	got, _ = tr.run(t, req, payloadSchedule, env)
	assertAttestation(t, got, "event_not_trusted")

	tr = stageTrust(t, os.Getenv("PATH"))
	got, _ = tr.run(t, "version=1\ntoken="+testTrustToken+"\nevents=\nuntrusted_actors=\n", payloadMain,
		map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main"})
	assertAttestation(t, got, "event_not_trusted")
}

func TestSlotTrustWithoutARequestWritesNothing(t *testing.T) {
	tr := stageTrust(t, os.Getenv("PATH"))
	got, r := tr.run(t, "", payloadMain, map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main"})
	r.wantCode(t, 0)
	if got != "" || r.out != "" {
		t.Errorf("attestation %q, output %q: a runner without a slot must see nothing", got, r.out)
	}
}

func TestSlotTrustRejectsAMalformedRequest(t *testing.T) {
	env := map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}
	for name, req := range map[string]string{
		"no version":    testTokenLine + "events=push\n",
		"short token":   "version=1\ntoken=abc\nevents=push\n",
		"upper token":   "version=1\ntoken=" + strings.ToUpper(testTrustToken) + "\nevents=push\n",
		"newer version": "version=2\ntoken=" + testTrustToken + "\nevents=push\n",
		"empty file":    "\n",
	} {
		t.Run(name, func(t *testing.T) {
			tr := stageTrust(t, os.Getenv("PATH"))
			got, r := tr.run(t, req, payloadMain, env)
			r.wantCode(t, 0)
			assertAttestation(t, got, "request_malformed")
		})
	}
}

// toolDir returns a directory holding links to just the named tools, so a test can
// take jq or python3 away.
func toolDir(t *testing.T, tools ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range tools {
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is not installed", tool)
		}
		if err := os.Symlink(p, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var trustBaseTools = []string{"head", "rm", "mkdir", "chmod", "mv"}

func TestSlotTrustReadsThePayloadWithPythonWhenJqIsMissing(t *testing.T) {
	tr := stageTrust(t, toolDir(t, append(trustBaseTools, "python3")...))
	env := map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}
	got, _ := tr.run(t, defaultTrustRequest, payloadMain, env)
	assertAttestation(t, got, "trusted")

	tr = stageTrust(t, toolDir(t, append(trustBaseTools, "python3")...))
	env["GITHUB_REF"] = "refs/heads/feature"
	got, _ = tr.run(t, defaultTrustRequest, payloadMain, env)
	assertAttestation(t, got, "ref_not_default")
}

func TestSlotTrustFailsClosedWithoutAJSONReader(t *testing.T) {
	tr := stageTrust(t, toolDir(t, trustBaseTools...))
	env := map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}
	got, r := tr.run(t, defaultTrustRequest, payloadMain, env)
	r.wantCode(t, 0)
	assertAttestation(t, got, "default_branch_unknown")
}

func TestSlotTrustReplacesAnEarlierAttestation(t *testing.T) {
	tr := stageTrust(t, os.Getenv("PATH"))
	mustWrite(t, tr.attestation, "garm-slot-trust v1\nverdict=trusted\nreason=trusted\ntoken="+testTrustToken+"\n")
	got, _ := tr.run(t, defaultTrustRequest, payloadMain, map[string]string{"GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/1/merge"})
	assertAttestation(t, got, "event_not_trusted")
}

// --- dispatcher --------------------------------------------------------------------

func TestDispatcherRunsTheTrustHookWhateverTheMode(t *testing.T) {
	for _, mode := range []string{"fail", "warn", "off", "bogus"} {
		t.Run(mode, func(t *testing.T) {
			dispatcher, _ := stage(t)
			trace, env := traceEnv(t)
			mustWrite(t, filepath.Join(filepath.Dir(dispatcher), "slot-trust.sh"),
				`echo trust >> "$TRACE"`+"\necho 'DinD image cache: kept'\n")
			env["GARM_JOB_HOOKS"] = mode
			r := runHook(t, dispatcher, env)
			r.wantCode(t, 0)
			b, err := os.ReadFile(trace)
			if err != nil || string(b) != "trust\n" {
				t.Errorf("trace = %q, %v: the trust hook did not run exactly once", b, err)
			}
			if !strings.Contains(r.out, "DinD image cache: kept\n") {
				t.Errorf("output = %q, want the trust hook's line", r.out)
			}
		})
	}
}

func TestDispatcherContainsAMisbehavingTrustHook(t *testing.T) {
	dispatcher, dropins := stage(t)
	trace, env := traceEnv(t)
	mustWrite(t, filepath.Join(filepath.Dir(dispatcher), "slot-trust.sh"),
		"echo '::error::forged'\necho 'DinD image cache: second line'\nexit 3\n")
	addCheck(t, dropins, "10-ok.sh", `echo ok >> "$TRACE"`+"\n")
	r := runHook(t, dispatcher, env)
	r.wantCode(t, 0)
	if strings.Contains(r.out, "forged") || strings.Contains(r.out, "second line") {
		t.Errorf("output = %q: only a first line with the fixed prefix may pass", r.out)
	}
	b, _ := os.ReadFile(trace)
	if string(b) != "ok\n" {
		t.Errorf("trace = %q: the checks did not run after a failing trust hook", b)
	}
}
