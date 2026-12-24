package jobhooks

// A simulated runner for the dependency cache trust gate (ADR-008, Trust gate). In
// the real one (actions/runner v2.339.1), Runner.Listener starts a Runner.Worker per
// job, and the Worker runs the job-started hook as an ordinary step: when the hook
// fails, the Worker marks the job failed and still runs every later step whose
// condition holds, among them if: always() steps and the pre: scripts of actions. So
// a hook that only exits non-zero does not stop the job. The simulated Worker behaves
// the same way, and the tests look at which steps ran.
//
// The hook finds the runner's processes through /proc and kills the Worker. No test
// may let it walk the real /proc by accident: in CI the tests themselves run below a
// real Runner.Worker. patchConfAt therefore points every copy of the dispatcher at a
// directory next to it, runHook and runJob refuse a copy that is not patched, and the
// simulated processes describe themselves in that directory.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	stepPre    = "pre-script"
	stepNormal = "step"
	stepAlways = "always-step"

	listenerName = "Runner.Listener"
	workerName   = "Runner.Worker"

	// simDescribe writes a process's entry in the stand-in for /proc.
	// On the real /proc the process renames itself instead.
	simDescribe = `describe() { # PID NAME PPID
  if [ "$SIM_REAL_PROC" = 1 ]; then
    printf '%s' "$2" >"/proc/$1/comm"
    return
  fi
  mkdir -p "$SIM_PROC/$1/fd"
  printf 'Name:\t%s\nUmask:\t0022\nState:\tS (sleeping)\nPid:\t%s\nPPid:\t%s\n' "$2" "$1" "$3" >"$SIM_PROC/$1/status"
  ln -s "$SIM_DIR/stderr-pipe" "$SIM_PROC/$1/fd/2"
}
`

	// simListener starts the Worker, reads its stderr, collects it when it ends and
	// records how it ended. It then waits for a hook the Worker left behind.
	simListener = simDescribe + `
describe "$$" "$SIM_LISTENER_NAME" 1
if [ "$SIM_REAL_PROC" = 1 ] && [ "$(cat /proc/$$/comm)" != "$SIM_LISTENER_NAME" ]; then
  echo "the simulated Listener is not named $SIM_LISTENER_NAME"
  exit 97
fi
mkfifo "$SIM_DIR/stderr-pipe"
cat "$SIM_DIR/stderr-pipe" >"$SIM_DIR/worker-stderr" &
reader=$!
bash --noprofile --norc "$SIM_DIR/worker.sh" 2>"$SIM_DIR/stderr-pipe" &
wait "$!" 2>/dev/null
echo "$?" >"$SIM_DIR/worker-status"
wait "$reader"
read -r hook <"$SIM_DIR/hook-pid"
while kill -0 "$hook" 2>/dev/null; do sleep 0.05; done
exit 0
`

	// simWorker runs the hook, then the job's steps, each when its condition holds.
	simWorker = simDescribe + `
parent=$$
describe "$$" "$SIM_WORKER_NAME" "$PPID"
if [ "$SIM_WRAPPER" = 1 ]; then
  # Another process between the Worker and the hook.
  hook_command='describe "$$" sh "$parent"; bash --noprofile --norc -e -o pipefail "$SIM_HOOK"; exit "$?"'
  export -f describe
  parent=$parent bash --noprofile --norc -c "$hook_command" >"$SIM_DIR/hook-out" 2>&1 &
else
  bash --noprofile --norc -e -o pipefail "$SIM_HOOK" >"$SIM_DIR/hook-out" 2>&1 &
fi
echo "$!" >"$SIM_DIR/hook-pid"
wait "$!"
status=$?
echo "$status" >"$SIM_DIR/hook-status"
echo ` + stepPre + ` >>"$SIM_DIR/steps"
[ "$status" -ne 0 ] || echo ` + stepNormal + ` >>"$SIM_DIR/steps"
echo ` + stepAlways + ` >>"$SIM_DIR/steps"
exit 100
`
)

// simOptions changes the simulated runner.
type simOptions struct {
	listener string // the Listener's process name; default Runner.Listener
	worker   string // the Worker's process name; default Runner.Worker
	wrapper  bool   // put another process between the Worker and the hook
	realProc bool   // let the hook walk the machine's /proc (Linux only)
	cancelAt string // stop the hook as a cancelled step once this file is in the hook's directory
}

// simRun is what a job on the simulated runner left behind.
type simRun struct {
	result          // the hook's output, and its status if it returned to the Worker
	steps  []string // the steps the Worker ran
	reason string   // what reached the Listener on the Worker's stderr
	killed bool     // the Worker died of SIGKILL
	gone   bool     // the Listener died of SIGKILL
}

// procDirFor is where a patched copy of the dispatcher looks for processes.
func procDirFor(script string) string {
	return filepath.Join(filepath.Dir(script), "proc")
}

// patchProc rewrites a copied dispatcher so it looks for processes in procDirFor and
// does not wait before it kills the Worker. Other scripts are left alone.
func patchProc(t *testing.T, script, src string) string {
	t.Helper()
	procRE := regexp.MustCompile(`(?m)^readonly PROC_DIR=.*\n`)
	graceRE := regexp.MustCompile(`(?m)^readonly JOB_END_GRACE_SECONDS=.*\n`)
	if filepath.Base(script) != "job-started.sh" {
		return src
	}
	if len(procRE.FindAllString(src, -1)) != 1 || len(graceRE.FindAllString(src, -1)) != 1 {
		t.Fatal("job-started.sh no longer has exactly one PROC_DIR and one JOB_END_GRACE_SECONDS line")
	}
	src = procRE.ReplaceAllLiteralString(src, "readonly PROC_DIR="+shellQuote(procDirFor(script))+"\n")
	return graceRE.ReplaceAllLiteralString(src, "readonly JOB_END_GRACE_SECONDS=0\n")
}

// requirePatchedProc fails the test when script is a dispatcher that would walk the
// machine's own /proc.
func requirePatchedProc(t *testing.T, script string) {
	t.Helper()
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "PROC_DIR=/proc\n") {
		t.Fatalf("%s would look for the runner in the real /proc; stage it with patchConf", script)
	}
}

// runJob runs script, a patched copy of the dispatcher, as the job-started hook of a
// job on the simulated runner. env's GARM_DEP_CACHE_* values go to the settings file.
func runJob(t *testing.T, script string, env map[string]string) simRun {
	t.Helper()
	conf, rest := splitDepInputs(env)
	writeConfFile(t, confPathFor(script), confBody(conf))
	return runJobWith(t, script, rest, simOptions{})
}

// runJobWith is runJob with the settings file as it is and env as the environment.
func runJobWith(t *testing.T, script string, env map[string]string, opt simOptions) simRun {
	t.Helper()
	requireBash(t)
	if opt.listener == "" {
		opt.listener = listenerName
	}
	if opt.worker == "" {
		opt.worker = workerName
	}
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "listener.sh"), simListener)
	mustWrite(t, filepath.Join(dir, "worker.sh"), simWorker)
	flag := map[bool]string{false: "0", true: "1"}
	if !opt.realProc {
		requirePatchedProc(t, script)
	}

	cmd := exec.Command("bash", "--noprofile", "--norc", filepath.Join(dir, "listener.sh"))
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "LC_ALL=C",
		"SIM_DIR=" + dir, "SIM_HOOK=" + script, "SIM_PROC=" + procDirFor(script),
		"SIM_REAL_PROC=" + flag[opt.realProc], "SIM_WRAPPER=" + flag[opt.wrapper],
		"SIM_LISTENER_NAME=" + opt.listener, "SIM_WORKER_NAME=" + opt.worker,
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	// One process group for the whole simulated runner, so that a hook that holds the
	// job can be stopped with everything it started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var listenerOut bytes.Buffer
	cmd.Stdout = &listenerOut
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the simulated runner: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stop := func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	defer stop()

	if opt.cancelAt != "" {
		cancelHook(t, dir, filepath.Join(filepath.Dir(script), opt.cancelAt))
	}
	var run simRun
	select {
	case err := <-done:
		run.gone = diedOf(err, syscall.SIGKILL)
		if err != nil && !run.gone {
			t.Fatalf("the simulated Listener failed: %v\n%s%s", err, listenerOut.String(), readSim(t, dir, "hook-out"))
		}
	case <-time.After(simPatience):
		t.Errorf("the job did not end within %s", simPatience)
		stop()
		if err := <-done; !diedOf(err, syscall.SIGKILL) {
			t.Errorf("the simulated Listener ended by itself: %v", err)
		}
	}
	run.out, run.reason = readSim(t, dir, "hook-out"), readSim(t, dir, "worker-stderr")
	run.steps = strings.Fields(readSim(t, dir, "steps"))
	run.killed = readSim(t, dir, "worker-status") == "137\n"
	run.code = -1
	switch readSim(t, dir, "hook-status") {
	case "0\n":
		run.code = 0
	case "1\n":
		run.code = 1
	}
	return run
}

// simPatience is how long a simulated job, or a hook that is told to stop, may take on
// a loaded machine.
const simPatience = 60 * time.Second

// cancelHook stops the hook the way the runner stops a step it cancels: SIGINT, then
// SIGTERM, then SIGKILL for a hook that did not end (ProcessInvoker.cs). It starts once
// the file at exists. The simulated Worker, like the real one, then goes on to the steps.
func cancelHook(t *testing.T, dir, at string) {
	t.Helper()
	var pid int
	waitFor(t, "the hook to reach "+filepath.Base(at), func() bool {
		if _, err := os.Stat(at); err != nil {
			return false
		}
		var err error
		pid, err = strconv.Atoi(strings.TrimSpace(readSim(t, dir, "hook-pid")))
		return err == nil && pid > 1
	})
	alive := func() bool { return syscall.Kill(pid, 0) == nil }
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		_ = syscall.Kill(pid, sig)
		for end := time.Now().Add(simCancelWait); alive() && time.Now().Before(end); {
			time.Sleep(20 * time.Millisecond)
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// simCancelWait is what the runner waits after SIGINT, rounded up.
const simCancelWait = 8 * time.Second

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(simPatience); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func diedOf(err error, sig syscall.Signal) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return false
	}
	ws, ok := exit.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == sig
}

// readSim reads a file the simulated runner wrote, or "" when it did not write it.
func readSim(t *testing.T, dir, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(raw)
}

// mustBeRefused asserts what a refusal has to achieve: the Worker is dead before the
// hook returns, so no step ran, whatever its condition, and the Listener is alive and
// has the annotation's text to report. annotation is the full ::error line.
func (r simRun) mustBeRefused(t *testing.T, annotation string) {
	t.Helper()
	if len(r.steps) != 0 {
		t.Errorf("steps ran after the gate refused the job: %v", r.steps)
	}
	if r.gone {
		t.Error("the Listener was killed, so nothing is left to report the job")
	}
	if r.code != -1 || !r.killed {
		t.Errorf("the hook returned %d to the Worker (killed: %v), want the Worker killed first", r.code, r.killed)
	}
	got := r.linesWithPrefix(depGateTitle)
	if len(got) != 1 || got[0] != annotation {
		t.Errorf("annotations = %q, want [%q]\n%s", got, annotation, r.out)
	}
	want := "Dependency cache trust gate: " + strings.TrimPrefix(annotation, depGateTitle) + "\n"
	if r.reason != want {
		t.Errorf("the Listener read %q from the Worker, want %q", r.reason, want)
	}
}

// mustRun asserts that the hook passed the job, which then ran every step.
func (r simRun) mustRun(t *testing.T) {
	t.Helper()
	if got := strings.Join(r.steps, " "); r.code != 0 || got != stepPre+" "+stepNormal+" "+stepAlways {
		t.Errorf("hook status %d, steps %q, want 0 and every step\n%s", r.code, got, r.out)
	}
	r.mustNotHave(t, depGateTitle)
}

// The simulated Worker does what the real one does after a failed hook, or the tests
// of the gate prove nothing: only the steps with an ordinary condition are skipped.
func TestSimulatedRunnerRunsAlwaysStepsAfterAFailedHook(t *testing.T) {
	requireBash(t)
	for _, tt := range []struct {
		body string
		code int
		want string
	}{
		{"exit 0\n", 0, stepPre + " " + stepNormal + " " + stepAlways},
		{"exit 1\n", 1, stepPre + " " + stepAlways},
	} {
		hook := filepath.Join(t.TempDir(), "hook.sh")
		mustWrite(t, hook, tt.body)
		r := runJobWith(t, hook, nil, simOptions{})
		if got := strings.Join(r.steps, " "); got != tt.want || r.code != tt.code || r.killed {
			t.Errorf("%q: status %d, steps %q, killed %v; want %d and %q", tt.body, r.code, got, r.killed, tt.code, tt.want)
		}
	}
}

// A process between the Worker and the hook dies as well, and after the Worker: if it
// died first, the Worker would see its step fail and start the next one.
func TestTheGateKillsAWrapperToo(t *testing.T) {
	_, env := gateEnv(t)
	d, _ := stageDepCache(t, "echo 'Dependency cache: untrusted fork'\nexit 20\n")
	conf, rest := splitDepInputs(env)
	writeConfFile(t, confPathFor(d), confBody(conf))
	runJobWith(t, d, rest, simOptions{wrapper: true}).mustBeRefused(t, depGateAnnotation("fork"))
}

// refuseWith runs an untrusted job on a simulated runner with these options.
// The gate takes a moment and says in the file "deciding" when it starts.
func refuseWith(t *testing.T, opt simOptions) simRun {
	t.Helper()
	_, env := gateEnv(t)
	d, _ := stageDepCache(t, "touch \"${BASH_SOURCE[0]%/*}/deciding\"\nsleep 0.5\necho 'Dependency cache: untrusted fork'\nexit 20\n")
	conf, rest := splitDepInputs(env)
	writeConfFile(t, confPathFor(d), confBody(conf))
	return runJobWith(t, d, rest, opt)
}

// Without a Runner.Listener above it, the hook goes by the Worker's name. Whatever
// started the Worker stays and can report the job.
func TestTheGateKillsTheWorkerWithoutAKnownListener(t *testing.T) {
	refuseWith(t, simOptions{listener: "something-else"}).mustBeRefused(t, depGateAnnotation("fork"))
	refuseWith(t, simOptions{listener: "something-else", wrapper: true}).mustBeRefused(t, depGateAnnotation("fork"))
}

// With neither name known, the hook kills every ancestor but PID 1, which ends the
// runner and with it the container. No process may stay that could start a step.
func TestTheGateKillsEveryAncestorWhenItKnowsNone(t *testing.T) {
	for _, wrapper := range []bool{false, true} {
		r := refuseWith(t, simOptions{listener: "something-else", worker: "another", wrapper: wrapper})
		if len(r.steps) != 0 || !r.gone {
			t.Errorf("wrapper %v: steps %v, Listener killed %v; want no step and nothing left alive\n%s", wrapper, r.steps, r.gone, r.out)
		}
		r.mustHave(t, depGateAnnotation("fork"))
	}
}

// A runner that stops the hook, as it stops a cancelled step, must find no Worker left
// to go on with: neither while the gate decides nor once it has refused the job.
func TestCancellingTheHookRunsNoStep(t *testing.T) {
	for name, opt := range map[string]simOptions{
		"while the gate decides":     {},
		"without a known Listener":   {listener: "something-else"},
		"without any known ancestor": {listener: "something-else", worker: "another"},
		"with a process in between":  {wrapper: true},
	} {
		t.Run(name, func(t *testing.T) {
			opt.cancelAt = "deciding"
			if r := refuseWith(t, opt); len(r.steps) != 0 {
				t.Errorf("steps ran after the hook was stopped: %v\n%s", r.steps, r.out)
			}
		})
	}
}

// An error or a signal inside the dispatcher before the gate has decided must not end
// it with an ordinary failure, which would let always() steps run.
func TestTheGateRefusesWhenTheDispatcherBreaks(t *testing.T) {
	const marker = "read_dep_cache_conf || stop_untrusted config\n"
	for name, inject := range map[string]string{
		"a failed command":   "false\n",
		"an unset variable":  "echo \"$no_such_variable\"\n",
		"an exit":            "exit 0\n",
		"the hook is killed": "kill -TERM $$; sleep 0.1; kill -INT $$; kill -HUP $$; false\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, env := gateEnv(t)
			d, _ := stageDepCache(t, "exit 0\n")
			raw, err := os.ReadFile(d)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(raw), marker) != 1 {
				t.Fatalf("the dispatcher no longer has exactly one %q line", strings.TrimSpace(marker))
			}
			mustWrite(t, d, strings.Replace(string(raw), marker, inject+marker, 1))
			runJob(t, d, env).mustBeRefused(t, depGateAnnotation("check_failed"))
		})
	}
}

// The walk works on a real /proc, with a pipe as the Worker's stderr. The simulated
// processes carry the runner's names, and the Listener checks its own before it starts
// anything, so the walk ends there and never reaches a real runner above the tests.
func TestTheGateOnTheRealProc(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	_, env := gateEnv(t)
	d, _ := stageDepCache(t, "echo 'Dependency cache: untrusted fork'\nexit 20\n")
	raw, err := os.ReadFile(d)
	if err != nil {
		t.Fatal(err)
	}
	patched := "readonly PROC_DIR=" + shellQuote(procDirFor(d)) + "\n"
	if !strings.Contains(string(raw), patched) {
		t.Fatal("the dispatcher is not patched")
	}
	mustWrite(t, d, strings.Replace(string(raw), patched, "readonly PROC_DIR=/proc\n", 1))
	conf, rest := splitDepInputs(env)
	writeConfFile(t, confPathFor(d), confBody(conf))
	runJobWith(t, d, rest, simOptions{realProc: true}).mustBeRefused(t, depGateAnnotation("fork"))
}
