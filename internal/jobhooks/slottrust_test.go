package jobhooks

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// The DinD image cache's trust attestation (runner-images/common/hooks/slot-trust.sh,
// ADR-006). The tests run a copy of the script whose trust directory and PATH point
// into a temp tree; everything else is the shipped file.

// Synthetic request values: a 256-bit HMAC key, an instance name and a create nonce.
const (
	testTrustKey = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	testInstance = "garm-runner-1"
	testNonce    = "0123456789abcdef0123456789abcdef"
)

const defaultEvents = "push schedule workflow_dispatch merge_group"

// trustRequest returns a version 2 request with the test key, instance and nonce.
func trustRequest(events, actors string) string {
	return "version=2\n" + "key" + "=" + testTrustKey + "\ninstance=" + testInstance +
		"\nnonce=" + testNonce + "\nevents=" + events + "\nuntrusted_actors=" + actors + "\n"
}

var defaultTrustRequest = trustRequest(defaultEvents, "dependabot[bot] renovate[bot]")

// trustTree is one staged copy of slot-trust.sh.
type trustTree struct {
	script, request, attestation, root string
}

// stageTrust copies slot-trust.sh with its trust directory moved into a temp tree and
// its PATH replaced by path.
func stageTrust(t *testing.T, path string) trustTree {
	t.Helper()
	requireBash(t)
	root := t.TempDir()
	raw, err := os.ReadFile(filepath.Join(hooksDir(t), "slot-trust.sh"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "var", "garm-slot-trust")
	tree := trustTree{
		script:      filepath.Join(root, "slot-trust.sh"),
		request:     filepath.Join(dir, "request"),
		attestation: filepath.Join(dir, "attestation"),
		root:        root,
	}
	src := string(raw)
	for old, repl := range map[string]string{
		"PATH=/usr/bin:/bin\n":                          "PATH=" + shellQuote(path) + "\n",
		"readonly TRUST_DIR=/var/tmp/garm-slot-trust\n": "readonly TRUST_DIR=" + shellQuote(dir) + "\n",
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
	if _, err := os.Lstat(tr.request); err == nil {
		t.Error("the trust request outlived the hook, so a step could read the key")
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
		{"dependency bot in another case", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "Dependabot[bot]"}, payloadMain, "actor_not_trusted"},
		{"triggering dependency bot in another case", map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer", "GITHUB_TRIGGERING_ACTOR": "RENOVATE[bot]"}, payloadMain, "actor_not_trusted"},
		{"event name in another case", map[string]string{"GITHUB_EVENT_NAME": "Push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}, payloadMain, "event_not_trusted"},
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
// A trusted one carries the provider's expected signature; neither carries the key.
func assertAttestation(t *testing.T, got, want string) {
	t.Helper()
	if !strings.HasPrefix(got, "garm-slot-trust v2\n") {
		t.Fatalf("attestation = %q, want the v2 header", got)
	}
	if strings.Contains(got, testTrustKey) {
		t.Errorf("the attestation carries the key: %q", got)
	}
	a, err := spec.ParseSlotTrustAttestation([]byte(got))
	if err != nil {
		t.Fatalf("the provider rejects the attestation %q: %v", got, err)
	}
	if want == spec.SlotTrustTrusted {
		if !a.TrustedFor(testTrustKey, testInstance, testNonce) {
			t.Errorf("attestation = %q, want trusted with a signature the provider accepts", got)
		}
		if a.TrustedFor(testTrustKey, "another-runner", testNonce) || a.TrustedFor(testTrustKey, testInstance, "ffffffff") {
			t.Error("the signature is not bound to the instance and nonce")
		}
		return
	}
	if a.Verdict != "untrusted" || a.Reason != want || a.MAC != "" {
		t.Errorf("attestation = %q, want untrusted for %s with no signature", got, want)
	}
}

func TestSlotTrustHonoursTheConfiguredLists(t *testing.T) {
	tr := stageTrust(t, os.Getenv("PATH"))
	req := trustRequest("push", "release-bot[bot]")
	env := map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "release-bot[bot]"}
	got, _ := tr.run(t, req, payloadMain, env)
	assertAttestation(t, got, "actor_not_trusted")

	tr = stageTrust(t, os.Getenv("PATH"))
	env = map[string]string{"GITHUB_EVENT_NAME": "schedule", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}
	got, _ = tr.run(t, req, payloadSchedule, env)
	assertAttestation(t, got, "event_not_trusted")

	tr = stageTrust(t, os.Getenv("PATH"))
	got, _ = tr.run(t, trustRequest("", ""), payloadMain,
		map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main"})
	assertAttestation(t, got, "event_not_trusted")
}

// The hook has no fork test. GitHub runs a merged pull request's events with GITHUB_REF
// set to the branch it was merged into, so with such an event listed a fork's pull
// request passes as trusted. This is why the loader refuses pull request events in
// [dind_cache].trusted_events; allow them only once the hook compares the repositories.
func TestSlotTrustDoesNotTellAForkPullRequestApart(t *testing.T) {
	const payload = `{"repository": {"full_name": "example/app", "default_branch": "main"},
		"pull_request": {"merged": true, "head": {"repo": {"full_name": "outsider/app"}}}}`
	for _, event := range []string{"pull_request", "pull_request_review", "pull_request_review_comment"} {
		t.Run(event, func(t *testing.T) {
			tr := stageTrust(t, os.Getenv("PATH"))
			got, _ := tr.run(t, trustRequest(event, ""), payload,
				map[string]string{"GITHUB_EVENT_NAME": event, "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "outsider"})
			assertAttestation(t, got, "trusted")
		})
	}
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
	valid := defaultTrustRequest
	for name, req := range map[string]string{
		"no version":    strings.Replace(valid, "version=2\n", "", 1),
		"old version":   strings.Replace(valid, "version=2\n", "version=1\n", 1),
		"short key":     strings.Replace(valid, testTrustKey, "abc", 1),
		"upper key":     strings.Replace(valid, testTrustKey, strings.ToUpper(testTrustKey), 1),
		"bad instance":  strings.Replace(valid, "instance="+testInstance, "instance=../x", 1),
		"no instance":   strings.Replace(valid, "instance="+testInstance+"\n", "", 1),
		"bad nonce":     strings.Replace(valid, "nonce="+testNonce, "nonce=xyz", 1),
		"empty request": "\n",
	} {
		t.Run(name, func(t *testing.T) {
			tr := stageTrust(t, os.Getenv("PATH"))
			got, r := tr.run(t, req, payloadMain, env)
			r.wantCode(t, 0)
			assertAttestation(t, got, "request_malformed")
		})
	}
}

// longestTrustList returns n distinct entries of length size, the longest a list entry
// can be: config allows 32 entries per list and actors up to 63 characters plus the
// [bot] suffix. Releases up to v0.2.17, which may run a newer image, also accept any event
// name up to 64 characters.
func longestTrustList(n, size int, suffix string) []string {
	out := make([]string, n)
	for i := range out {
		head := fmt.Sprintf("a%02d", i)
		out[i] = head + strings.Repeat("b", size-len(head)-len(suffix)) + suffix
	}
	return out
}

// largestTrustRequest is the largest request any release writes for a valid config,
// with untrusted as the last actor.
func largestTrustRequest(untrusted string) string {
	actors := longestTrustList(32, 68, "[bot]")
	actors[len(actors)-1] = untrusted
	return string(spec.BuildSlotTrustRequest(spec.SlotTrustRequest{
		Key:             testTrustKey,
		Instance:        "r" + strings.Repeat("x", 127),
		Nonce:           strings.Repeat("ab", 32),
		Events:          append(longestTrustList(31, 64, ""), "push"),
		UntrustedActors: actors,
	}))
}

func hookRequestLimit(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(hooksDir(t), "slot-trust.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^readonly MAX_REQUEST_BYTES=([0-9]+)$`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("slot-trust.sh has no MAX_REQUEST_BYTES line")
	}
	n, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSlotTrustReadsTheLargestValidRequestWhole(t *testing.T) {
	req := largestTrustRequest("renovate[bot]")
	if limit := hookRequestLimit(t); len(req) > limit {
		t.Fatalf("the largest valid request is %d bytes, over the hook's limit of %d", len(req), limit)
	}
	tr := stageTrust(t, os.Getenv("PATH"))
	env := map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "renovate[bot]"}
	got, r := tr.run(t, req, payloadMain, env)
	r.wantCode(t, 0)
	assertAttestation(t, got, "actor_not_trusted")
}

func TestSlotTrustRejectsAnOversizedRequest(t *testing.T) {
	limit := hookRequestLimit(t)
	// The padding line goes in front of the actors, so a cut file would lose them.
	at := strings.Index(defaultTrustRequest, "untrusted_actors=")
	padded := func(n int) string {
		return defaultTrustRequest[:at] + "padding=" + strings.Repeat("p", n) + "\n" + defaultTrustRequest[at:]
	}
	env := map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "renovate[bot]"}
	for name, req := range map[string]string{
		"one byte over": padded(limit + 1 - len(defaultTrustRequest) - len("padding=\n")),
		// The first byte past the limit is the padding's newline: a read that strips
		// trailing newlines would see exactly the limit and miss the cut.
		"cut at a line end": padded(limit - at - len("padding=")),
		"far over":          padded(4 * limit),
	} {
		t.Run(name, func(t *testing.T) {
			if len(req) <= limit {
				t.Fatalf("request is %d bytes, want over %d", len(req), limit)
			}
			tr := stageTrust(t, os.Getenv("PATH"))
			got, r := tr.run(t, req, payloadMain, env)
			r.wantCode(t, 0)
			assertAttestation(t, got, "request_too_large")
		})
	}
}

// toolDir returns a directory holding links to just the named tools, so a test can
// take jq, openssl or python3 away.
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

var trustBaseTools = []string{"head", "rm", "mkdir", "chmod", "mv", "awk"}

var trustEnv = map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main", "GITHUB_ACTOR": "maintainer"}

func TestSlotTrustUsesPythonWhenJqAndOpensslAreMissing(t *testing.T) {
	tr := stageTrust(t, toolDir(t, append(trustBaseTools, "python3")...))
	got, _ := tr.run(t, defaultTrustRequest, payloadMain, trustEnv)
	assertAttestation(t, got, "trusted")

	tr = stageTrust(t, toolDir(t, append(trustBaseTools, "python3")...))
	env := map[string]string{"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/feature", "GITHUB_ACTOR": "maintainer"}
	got, _ = tr.run(t, defaultTrustRequest, payloadMain, env)
	assertAttestation(t, got, "ref_not_default")
}

func TestSlotTrustSignsWithOpenssl(t *testing.T) {
	tr := stageTrust(t, toolDir(t, append(trustBaseTools, "jq", "openssl")...))
	got, _ := tr.run(t, defaultTrustRequest, payloadMain, trustEnv)
	assertAttestation(t, got, "trusted")
}

func TestSlotTrustFailsClosedWithoutAJSONReader(t *testing.T) {
	tr := stageTrust(t, toolDir(t, append(trustBaseTools, "openssl")...))
	got, r := tr.run(t, defaultTrustRequest, payloadMain, trustEnv)
	r.wantCode(t, 0)
	assertAttestation(t, got, "default_branch_unknown")
}

func TestSlotTrustFailsClosedWithoutAnHMACTool(t *testing.T) {
	tr := stageTrust(t, toolDir(t, append(trustBaseTools, "jq")...))
	got, r := tr.run(t, defaultTrustRequest, payloadMain, trustEnv)
	r.wantCode(t, 0)
	assertAttestation(t, got, "no_hmac_tool")
}

func TestSlotTrustReplacesAnEarlierAttestation(t *testing.T) {
	tr := stageTrust(t, os.Getenv("PATH"))
	forged, err := spec.SlotTrustMAC(testTrustKey, testInstance, testNonce, spec.SlotTrustTrusted)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, tr.attestation, "garm-slot-trust v2\nverdict=trusted\nreason=trusted\nmac="+forged+"\n")
	got, _ := tr.run(t, defaultTrustRequest, payloadMain, map[string]string{"GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": "refs/pull/1/merge"})
	assertAttestation(t, got, "event_not_trusted")
}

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
