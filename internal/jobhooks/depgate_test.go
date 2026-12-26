package jobhooks

// The dependency cache trust gate (dep-cache.sh, ADR-008, Trust gate) and the
// dispatcher's fail-closed handling of it.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	payloadPush           = `{"repository":{"full_name":"example/repo"}}`
	payloadSamePR         = `{"pull_request":{"head":{"repo":{"full_name":"example/repo"}}},"repository":{"full_name":"example/repo"}}`
	payloadForkPR         = `{"pull_request":{"head":{"repo":{"full_name":"someone/repo"}}},"repository":{"full_name":"example/repo"}}`
	payloadGonePR         = `{"pull_request":{"head":{"repo":null}},"repository":{"full_name":"example/repo"}}`
	payloadNoRepoPR       = `{"pull_request":{"head":{"repo":{"full_name":"example/repo"}}}}`
	payloadSameRun        = `{"workflow_run":{"head_repository":{"full_name":"example/repo"}},"repository":{"full_name":"example/repo"}}`
	payloadEmpty          = `{}`
	payloadNullPR         = `{"pull_request":null,"repository":{"full_name":"example/repo"}}`
	payloadMergedForkPR   = `{"action":"closed","pull_request":{"merged":true,"base":{"ref":"main","repo":{"full_name":"example/repo"}},"head":{"ref":"main","repo":{"full_name":"fork/repo"}}},"repository":{"full_name":"example/repo"}}`
	payloadMergedGonePR   = `{"action":"closed","pull_request":{"merged":true,"base":{"ref":"main","repo":{"full_name":"example/repo"}},"head":{"ref":"main","repo":null}},"repository":{"full_name":"example/repo"}}`
	payloadMergedSamePR   = `{"action":"closed","pull_request":{"merged":true,"base":{"ref":"main","repo":{"full_name":"example/repo"}},"head":{"ref":"topic","repo":{"full_name":"example/repo"}}},"repository":{"full_name":"example/repo"}}`
	depPayloadNotAnObject = `["example/repo"]`
	payloadBroken         = `{"repository":`

	depGateTitle = "::error title=Dependency cache trust gate::"

	// allowlisted is every event the loader accepts in trusted_events.
	allowlisted = "push schedule workflow_dispatch merge_group pull_request pull_request_review pull_request_review_comment release repository_dispatch"
)

// depGateAnnotation is the dispatcher's annotation for a reason.
func depGateAnnotation(reason string) string {
	return depGateTitle + "This pool shares a persistent dependency cache with the repository's trusted jobs, and this job is not trusted (" +
		reason + `), so the runner ends it before its first step, whatever the steps' conditions are. Run untrusted triggers on a pool with cache_tier = "untrusted" or without dep_cache.`
}

// mergedPR is the environment of a merged pull request's event, whose ref is the base
// branch, on a pool that trusts every event the loader accepts.
func mergedPR(event string) map[string]string {
	return map[string]string{
		"GITHUB_EVENT_NAME": event, "GITHUB_REF": "refs/heads/main", "GITHUB_BASE_REF": "main",
		"GARM_DEP_CACHE_TRUSTED_EVENTS": allowlisted,
	}
}

// gateCase is one job the gate decides on. An empty want means trusted.
type gateCase struct {
	name    string
	env     map[string]string
	payload string
	noFile  bool
	want    string
}

var gateCases = []gateCase{
	{name: "push", want: ""},
	{name: "schedule", env: map[string]string{"GITHUB_EVENT_NAME": "schedule"}},
	{name: "push on any branch", env: map[string]string{"GITHUB_REF": "refs/heads/feature"}},
	{name: "same-repository pull request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request"}, payload: payloadSamePR},
	{name: "fork pull request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request"}, payload: payloadForkPR, want: "fork"},
	{name: "pull request whose head repository is gone", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request"}, payload: payloadGonePR, want: "fork"},
	// After a merge, GitHub sets the ref of the pull request's events to the base
	// branch, so only the head repository still tells a fork's from the repository's.
	{name: "merged fork pull request", env: mergedPR("pull_request"), payload: payloadMergedForkPR, want: "fork"},
	{name: "merged pull request whose fork is gone", env: mergedPR("pull_request"), payload: payloadMergedGonePR, want: "fork"},
	{name: "review of a merged fork pull request", env: mergedPR("pull_request_review"), payload: payloadMergedForkPR, want: "fork"},
	{name: "review comment on a merged pull request whose fork is gone", env: mergedPR("pull_request_review_comment"), payload: payloadMergedGonePR, want: "fork"},
	{name: "merged same-repository pull request", env: mergedPR("pull_request"), payload: payloadMergedSamePR},
	{name: "pull request without the repository", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request"}, payload: payloadNoRepoPR, want: "fork"},
	{name: "a pull request in a push payload is still checked", payload: payloadForkPR, want: "fork"},
	{name: "pull_request_target", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request_target"}, payload: payloadSamePR, want: "event"},
	{name: "issue_comment", env: map[string]string{"GITHUB_EVENT_NAME": "issue_comment"}, want: "event"},
	{name: "workflow_run", env: map[string]string{"GITHUB_EVENT_NAME": "workflow_run"}, payload: payloadSameRun, want: "event"},
	// The image refuses an event outside its own allowlist even when the settings
	// list it: the loader never writes one there.
	{name: "workflow_run listed", env: map[string]string{"GITHUB_EVENT_NAME": "workflow_run", "GARM_DEP_CACHE_TRUSTED_EVENTS": "push workflow_run"}, payload: payloadSameRun, want: "event"},
	{name: "issue_comment listed", env: map[string]string{"GITHUB_EVENT_NAME": "issue_comment", "GARM_DEP_CACHE_TRUSTED_EVENTS": "push issue_comment"}, want: "event"},
	{name: "pull_request_target listed", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request_target", "GARM_DEP_CACHE_TRUSTED_EVENTS": "pull_request_target"}, payload: payloadSamePR, want: "event"},
	// A pull request event must carry the pull request the fork test checks.
	{name: "pull request with an empty payload", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request"}, payload: payloadEmpty, want: "payload"},
	{name: "pull request without a pull_request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request"}, payload: payloadPush, want: "payload"},
	{name: "pull request with a null pull_request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request"}, payload: payloadNullPR, want: "payload"},
	{name: "review of a same-repository pull request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request_review", "GARM_DEP_CACHE_TRUSTED_EVENTS": allowlisted}, payload: payloadSamePR},
	{name: "review of a fork pull request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request_review", "GARM_DEP_CACHE_TRUSTED_EVENTS": allowlisted}, payload: payloadForkPR, want: "fork"},
	{name: "review with an empty payload", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request_review", "GARM_DEP_CACHE_TRUSTED_EVENTS": allowlisted}, payload: payloadEmpty, want: "payload"},
	{name: "review comment on a fork pull request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request_review_comment", "GARM_DEP_CACHE_TRUSTED_EVENTS": allowlisted}, payload: payloadForkPR, want: "fork"},
	{name: "review comment without a pull_request", env: map[string]string{"GITHUB_EVENT_NAME": "pull_request_review_comment", "GARM_DEP_CACHE_TRUSTED_EVENTS": allowlisted}, payload: payloadPush, want: "payload"},
	{name: "release", env: map[string]string{"GITHUB_EVENT_NAME": "release", "GARM_DEP_CACHE_TRUSTED_EVENTS": allowlisted}},
	{name: "repository_dispatch", env: map[string]string{"GITHUB_EVENT_NAME": "repository_dispatch", "GARM_DEP_CACHE_TRUSTED_EVENTS": allowlisted}},
	{name: "release not listed", env: map[string]string{"GITHUB_EVENT_NAME": "release"}, want: "event"},
	{name: "no event name", env: map[string]string{"GITHUB_EVENT_NAME": ""}, want: "event"},
	{name: "empty trusted_events", env: map[string]string{"GARM_DEP_CACHE_TRUSTED_EVENTS": ""}, want: "event"},
	{name: "dependabot", env: map[string]string{"GITHUB_ACTOR": "dependabot[bot]"}, want: "actor"},
	{name: "rerun of a renovate job", env: map[string]string{"GITHUB_TRIGGERING_ACTOR": "renovate[bot]"}, want: "actor"},
	{name: "GitHub logins ignore case: the actor", env: map[string]string{"GITHUB_ACTOR": "Dependabot[bot]"}, want: "actor"},
	{name: "GitHub logins ignore case: the triggering actor", env: map[string]string{"GITHUB_TRIGGERING_ACTOR": "RENOVATE[BOT]"}, want: "actor"},
	{name: "GitHub logins ignore case: the list", env: map[string]string{"GITHUB_ACTOR": "some-bot", "GARM_DEP_CACHE_UNTRUSTED_ACTORS": "renovate[bot] Some-Bot"}, want: "actor"},
	{name: "a login that only contains a listed one", env: map[string]string{"GITHUB_ACTOR": "xdependabot[bot]"}},
	{name: "brackets are not a pattern", env: map[string]string{"GITHUB_ACTOR": "dependabotb"}},
	{name: "event names keep their case", env: map[string]string{"GITHUB_EVENT_NAME": "PUSH"}, want: "event"},
	{name: "a bot removed from the list", env: map[string]string{"GITHUB_ACTOR": "dependabot[bot]", "GARM_DEP_CACHE_UNTRUSTED_ACTORS": "renovate[bot]"}},
	{name: "missing payload", noFile: true, want: "payload"},
	{name: "unparseable payload", payload: payloadBroken, want: "payload"},
	{name: "payload not an object", payload: depPayloadNotAnObject, want: "payload"},
	{name: "untrusted tier is not gated", env: map[string]string{"GARM_DEP_CACHE_TIER": "untrusted", "GITHUB_EVENT_NAME": "pull_request_target"}, payload: payloadForkPR},
	{name: "allow turns the gate off", env: map[string]string{"GARM_DEP_CACHE_UNTRUSTED": "allow", "GITHUB_ACTOR": "dependabot[bot]"}},
	{name: "an unknown tier fails closed", env: map[string]string{"GARM_DEP_CACHE_TIER": "public"}, want: "config"},
	{name: "an empty tier is gated", env: map[string]string{"GARM_DEP_CACHE_TIER": "", "GITHUB_EVENT_NAME": "issue_comment"}, want: "event"},
	{name: "an unknown mode fails closed", env: map[string]string{"GARM_DEP_CACHE_UNTRUSTED": "maybe"}, want: "config"},
	{name: "an empty mode is gated", env: map[string]string{"GARM_DEP_CACHE_UNTRUSTED": "", "GITHUB_EVENT_NAME": "issue_comment"}, want: "event"},
}

// runGate runs script for one case and returns the result and the tree.
func runGate(t *testing.T, script string, tc gateCase) (result, depTree) {
	t.Helper()
	tr := newDepTree(t)
	env := tr.env("go")
	if tc.payload != "" {
		mustWrite(t, tr.payload, tc.payload)
	}
	if tc.noFile {
		if err := os.Remove(tr.payload); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range tc.env {
		env[k] = v
	}
	return runDep(t, script, env), tr
}

func checkGate(t *testing.T, r result, tr depTree, want string) {
	t.Helper()
	if want == "" {
		r.wantCode(t, 0)
		if r.out != "" {
			t.Fatalf("a trusted job printed %q", r.out)
		}
		if !isRealDir(t, filepath.Join(tr.cache, "go", "mod")) {
			t.Fatal("the pre-check did not run after the gate passed")
		}
		return
	}
	r.wantCode(t, 20)
	if r.out != "Dependency cache: untrusted "+want+"\n" {
		t.Fatalf("output = %q, want the %s line only", r.out, want)
	}
	// The gate runs before the pre-check touches the volume.
	if entries, _ := os.ReadDir(tr.cache); len(entries) != 0 {
		t.Fatalf("an untrusted job's pre-check created %v", entries)
	}
	if got := tr.githubEnv(t); got != nil {
		t.Fatalf("an untrusted job wrote GITHUB_ENV: %v", got)
	}
}

func TestDepCacheGate(t *testing.T) {
	script := depCacheScript(t)
	for _, tc := range gateCases {
		t.Run(tc.name, func(t *testing.T) {
			r, tr := runGate(t, script, tc)
			checkGate(t, r, tr, tc.want)
		})
	}
}

// In a Turkish locale the lower case of "I" is not "i", so the comparison must not use
// the job's locale.
func TestDepCacheGateActorIgnoresTheLocale(t *testing.T) {
	const locale = "tr_TR.UTF-8"
	if out, err := exec.Command("locale", "-a").Output(); err != nil || !strings.Contains(string(out), locale+"\n") {
		t.Skipf("the machine has no %s locale", locale)
	}
	r, tr := runGate(t, depCacheScript(t), gateCase{env: map[string]string{
		"GITHUB_ACTOR": "IMAGE-BOT", "GARM_DEP_CACHE_UNTRUSTED_ACTORS": "image-bot", "LC_ALL": locale,
	}})
	checkGate(t, r, tr, "actor")
}

// The gate decides the same with either JSON reader, and fails closed with neither.
func TestDepCacheGateJSONReaders(t *testing.T) {
	base := []string{"mkdir", "head", "find"}
	readers := map[string][]string{"jq": {"jq"}, "python3": {"python3"}}
	for name, tools := range readers {
		t.Run(name, func(t *testing.T) {
			script := depCacheScriptWithPath(t, toolDir(t, append(base, tools...)...))
			for _, tc := range gateCases {
				t.Run(tc.name, func(t *testing.T) {
					r, tr := runGate(t, script, tc)
					checkGate(t, r, tr, tc.want)
				})
			}
		})
	}
	t.Run("none", func(t *testing.T) {
		script := depCacheScriptWithPath(t, toolDir(t, base...))
		r, tr := runGate(t, script, gateCase{name: "push"})
		checkGate(t, r, tr, "payload")
	})
}

// gateEnv is the environment under which the dispatcher's gate is active, with a
// trace file.
func gateEnv(t *testing.T) (trace string, env map[string]string) {
	t.Helper()
	trace, env = traceEnv(t)
	env["GARM_DEP_CACHE_DIR"] = t.TempDir()
	env["GARM_DEP_CACHE_TIER"] = "trusted"
	env["GARM_DEP_CACHE_UNTRUSTED"] = "fail"
	return trace, env
}

// While the gate is active, only exit 0 lets the job run; anything else ends it with
// the fixed annotation, and neither a drop-in nor a step runs, whatever GARM_JOB_HOOKS
// or the step's condition says.
func TestDispatcherFailsClosedAtTheTrustGate(t *testing.T) {
	tests := []struct {
		name, body string
		want       string // "" means the job runs
	}{
		{"trusted", "exit 0\n", ""},
		{"event", "echo 'Dependency cache: untrusted event'\nexit 20\n", "event"},
		{"actor", "echo 'Dependency cache: untrusted actor'\nexit 20\n", "actor"},
		{"fork", "echo 'Dependency cache: untrusted fork'\nexit 20\n", "fork"},
		{"payload", "echo 'Dependency cache: untrusted payload'\nexit 20\n", "payload"},
		{"an unknown reason", "echo 'Dependency cache: untrusted because'\nexit 20\n", "check_failed"},
		{"a workflow command as the reason", "echo 'Dependency cache: untrusted fork::error::x'\nexit 20\n", "check_failed"},
		{"exit 20 without a line", "exit 20\n", "check_failed"},
		{"the reason on a later line", "echo hello\necho 'Dependency cache: untrusted fork'\nexit 20\n", "check_failed"},
		{"a crash", "exit 2\n", "check_failed"},
		{"another status with a valid line", "echo 'Dependency cache: untrusted fork'\nexit 1\n", "check_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, mode := range []string{"fail", "off"} {
				trace, env := gateEnv(t)
				env["GARM_JOB_HOOKS"] = mode
				d, dropins := stageDepCache(t, tt.body)
				addCheck(t, dropins, "10-probe.sh", traceCheck("dropin"))
				r := runJob(t, d, env)
				if tt.want == "" {
					r.mustRun(t)
					continue
				}
				r.mustBeRefused(t, depGateAnnotation(tt.want))
				r.mustNotHave(t, "Dependency cache: untrusted")
				if got := readTrace(t, trace); len(got) != 0 {
					t.Fatalf("mode %s: drop-ins ran after the gate stopped the job: %v", mode, got)
				}
			}
		})
	}
}

// With the gate inactive, a non-zero status is ignored as before.
func TestDispatcherIgnoresTheGateStatusWhenInactive(t *testing.T) {
	tests := map[string]func(env map[string]string){
		"no dependency cache":  func(env map[string]string) { delete(env, "GARM_DEP_CACHE_DIR") },
		"untrusted tier":       func(env map[string]string) { env["GARM_DEP_CACHE_TIER"] = "untrusted" },
		"untrusted = allow":    func(env map[string]string) { env["GARM_DEP_CACHE_UNTRUSTED"] = "allow" },
		"empty cache variable": func(env map[string]string) { env["GARM_DEP_CACHE_DIR"] = "" },
	}
	for name, edit := range tests {
		t.Run(name, func(t *testing.T) {
			_, env := gateEnv(t)
			edit(env)
			d, _ := stageDepCache(t, "echo 'Dependency cache: untrusted fork'\nexit 20\n")
			r := runJob(t, d, env)
			r.mustRun(t)
			r.mustNotHave(t, "Dependency cache: untrusted")
		})
	}
}

// A missing dep-cache.sh refuses the job while the gate is active, and is skipped
// otherwise.
func TestDispatcherFailsClosedWithoutTheGateScript(t *testing.T) {
	_, env := gateEnv(t)
	d, _ := stage(t)
	runJob(t, d, env).mustBeRefused(t, depGateAnnotation("check_failed"))

	env["GARM_DEP_CACHE_TIER"] = "untrusted"
	runJob(t, d, env).mustRun(t)
}

// A gate that times out refuses the job.
func TestDispatcherFailsClosedWhenTheGateTimesOut(t *testing.T) {
	requireTimeout(t)
	_, env := gateEnv(t)
	d, _ := stageDepCache(t, "sleep 60\n")
	src, err := os.ReadFile(d)
	if err != nil {
		t.Fatal(err)
	}
	const shipped = "readonly DEP_GATE_TIMEOUT_SECONDS=30\n"
	if strings.Count(string(src), shipped) != 1 {
		t.Fatalf("the dispatcher no longer declares %q", strings.TrimSpace(shipped))
	}
	mustWrite(t, d, strings.Replace(string(src), shipped, "readonly DEP_GATE_TIMEOUT_SECONDS=1\n", 1))
	r := runJob(t, d, env)
	r.mustBeRefused(t, depGateAnnotation("check_failed"))
	r.mustNotHave(t, depTimeoutLine)
}

// The shipped dispatcher with the shipped dep-cache.sh, end to end: a fork pull
// request ends before its first step, and a same-repository one runs.
func TestShippedTrustGateThroughTheDispatcher(t *testing.T) {
	requireBash(t)
	root := t.TempDir()
	d := filepath.Join(root, "job-started.sh")
	mustCopy(t, filepath.Join(hooksDir(t), "job-started.sh"), d)
	patchConf(t, d)
	installDepCache(t, d)

	tr := newDepTree(t)
	env := tr.env("go")
	env["GITHUB_EVENT_NAME"] = "pull_request"
	mustWrite(t, tr.payload, payloadForkPR)
	runJob(t, d, env).mustBeRefused(t, depGateAnnotation("fork"))
	if entries, _ := os.ReadDir(tr.cache); len(entries) != 0 {
		t.Fatalf("the volume was touched for a fork: %v", entries)
	}

	mustWrite(t, tr.payload, payloadSamePR)
	runJob(t, d, env).mustRun(t)
}
