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
	// The hook's process notes its own PID: once the hook runs, it may stop the Worker.
	simWorker = simDescribe + `
parent=$$
echo "$$" >"$SIM_DIR/worker-pid"
describe "$$" "$SIM_WORKER_NAME" "$PPID"
start_hook='echo "$$" >"$SIM_DIR/hook-pid"; exec bash --noprofile --norc -e -o pipefail "$SIM_HOOK"'
export start_hook
if [ "$SIM_WRAPPER" = 1 ]; then
  # Another process between the Worker and the hook.
  hook_command='echo "$$" >"$SIM_DIR/wrapper-pid"; describe "$$" sh "$parent"; bash --noprofile --norc -c "$start_hook"; exit "$?"'
  export -f describe
  parent=$parent bash --noprofile --norc -c "$hook_command" >"$SIM_DIR/hook-out" 2>&1 &
else
  bash --noprofile --norc -c "$start_hook" >"$SIM_DIR/hook-out" 2>&1 &
fi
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
	killAt   string // SIGKILL the hook once this file is in the hook's directory
	dies     bool   // the hook dies of SIGKILL on its own, before it has ended the job
}

// simRun is what a job on the simulated runner left behind.
type simRun struct {
	result          // the hook's output, and its status if it returned to the Worker
	steps  []string // the steps the Worker ran
	reason string   // what reached the Listener on the Worker's stderr
	killed bool     // the Worker died of SIGKILL
	gone   bool     // the Listener died of SIGKILL
	frozen bool     // the Worker was stopped, and stayed so, after the hook had died
}

// procDirFor is where a patched copy of the dispatcher looks for processes.
func procDirFor(script string) string {
	return filepath.Join(filepath.Dir(script), "proc")
}

// patchProc rewrites a copied dispatcher so it looks for processes in procDirFor. Other
// scripts are left alone.
func patchProc(t *testing.T, script, src string) string {
	t.Helper()
	procRE := regexp.MustCompile(`(?m)^readonly PROC_DIR=.*\n`)
	if filepath.Base(script) != "job-started.sh" {
		return src
	}
	if len(procRE.FindAllString(src, -1)) != 1 {
		t.Fatal("job-started.sh no longer has exactly one PROC_DIR line")
	}
	return procRE.ReplaceAllLiteralString(src, "readonly PROC_DIR="+shellQuote(procDirFor(script))+"\n")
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
	if opt.killAt != "" {
		_ = syscall.Kill(waitForHook(t, dir, filepath.Join(filepath.Dir(script), opt.killAt)), syscall.SIGKILL)
	}
	if opt.killAt != "" || opt.dies {
		run.frozen = endAbandonedWorker(t, dir)
	}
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
	if run.gone {
		// The hook kills the Listener before it prints why, so it can still be writing.
		hook := simPID(t, dir, "hook-pid")
		waitFor(t, "the hook to end", func() bool { return ended(processState(hook)) })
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
	pid := waitForHook(t, dir, at)
	alive := func() bool { return !ended(processState(pid)) }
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

// waitForHook waits for the file at, if any, and returns the hook's PID.
func waitForHook(t *testing.T, dir, at string) int {
	t.Helper()
	if at != "" {
		waitFor(t, "the hook to reach "+filepath.Base(at), func() bool {
			_, err := os.Stat(at)
			return err == nil
		})
	}
	return simPID(t, dir, "hook-pid")
}

// simPID waits for a PID that a simulated process notes in a file.
func simPID(t *testing.T, dir, name string) int {
	t.Helper()
	var pid int
	waitFor(t, name, func() bool {
		var err error
		pid, err = strconv.Atoi(strings.TrimSpace(readSim(t, dir, name)))
		return err == nil && pid > 1
	})
	return pid
}

// processState is the first letter of a process's state (T for stopped, Z for a
// zombie), or "" when there is no such process.
func processState(pid int) string {
	var state string
	if raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status"); err == nil {
		_, rest, _ := strings.Cut(string(raw), "\nState:")
		state = strings.TrimSpace(rest)
	} else if runtime.GOOS != "linux" {
		out, _ := exec.Command("ps", "-o", "state=", "-p", strconv.Itoa(pid)).Output()
		state = strings.TrimSpace(string(out))
	}
	if state == "" {
		return ""
	}
	return state[:1]
}

func ended(state string) bool { return state == "" || state == "Z" }

// endAbandonedWorker waits for the hook to die and gives the Worker time to go on. It
// then does what the Listener does with a Worker that does not react to a cancelled or
// timed-out job (JobDispatcher.cs): it kills it. A stopped process between the Worker
// and the hook goes with the container. It reports whether the Worker was stopped until
// then.
func endAbandonedWorker(t *testing.T, dir string) (frozen bool) {
	t.Helper()
	hook, worker := waitForHook(t, dir, ""), simPID(t, dir, "worker-pid")
	waitFor(t, "the hook to die", func() bool { return ended(processState(hook)) })
	time.Sleep(time.Second)
	state := processState(worker)
	if !ended(state) {
		_ = syscall.Kill(worker, syscall.SIGKILL)
	}
	if readSim(t, dir, "wrapper-pid") != "" {
		_ = syscall.Kill(simPID(t, dir, "wrapper-pid"), syscall.SIGKILL)
	}
	return state == "T"
}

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

// A process between the Worker and the hook dies as well. All of them are stopped by
// then, so none can react to the end of another, whichever dies first.
func TestTheGateKillsAWrapperToo(t *testing.T) {
	_, env := gateEnv(t)
	d, _ := stageDepCache(t, "echo 'Dependency cache: untrusted fork'\nexit 20\n")
	conf, rest := splitDepInputs(env)
	writeConfFile(t, confPathFor(d), confBody(conf))
	runJobWith(t, d, rest, simOptions{wrapper: true}).mustBeRefused(t, depGateAnnotation("fork"))
}

// refuseWith runs an untrusted job on a simulated runner with these options.
func refuseWith(t *testing.T, opt simOptions) simRun {
	t.Helper()
	d, env := stageRefusal(t)
	return runJobWith(t, d, env, opt)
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
	for name, code := range map[string]string{
		"a failed command":   "false\n",
		"an unset variable":  "echo \"$no_such_variable\"\n",
		"an exit":            "exit 0\n",
		"the hook is killed": "kill -TERM $$; sleep 0.1; kill -INT $$; kill -HUP $$; false\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, env := gateEnv(t)
			d, _ := stageDepCache(t, "exit 0\n")
			inject(t, d, code, beforeTheSettings)
			runJob(t, d, env).mustBeRefused(t, depGateAnnotation("check_failed"))
		})
	}
}

// Lines of the dispatcher in front of which the tests put a fault.
const (
	beforeEverything  = "set -u\n"
	rightAfterTheStop = "readonly DAMAGE_EXIT=10\n"
	beforeTheSettings = "read_dep_cache_conf || stop_untrusted config\n"
	beforeTheRefusal  = "    stop_untrusted \"$dep_reason\"\n"
	inTheRefusal      = "  trap '' HUP INT PIPE TERM\n"
	beforeSlotTrust   = "if [ -f \"$hooks_dir/slot-trust.sh\" ]; then\n"
)

// inject puts code in front of a line of a staged script.
func inject(t *testing.T, script, code, line string) {
	t.Helper()
	raw, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), line) != 1 {
		t.Fatalf("%s no longer has exactly one %q line", filepath.Base(script), strings.TrimSpace(line))
	}
	mustWrite(t, script, strings.Replace(string(raw), line, code+line, 1))
}

// stageRefusal stages an untrusted job, with a gate that takes a moment and says in the
// file "deciding" when it starts, and returns the dispatcher and the job's environment.
func stageRefusal(t *testing.T) (dispatcher string, env map[string]string) {
	t.Helper()
	_, env = gateEnv(t)
	d, _ := stageDepCache(t, "touch \"${BASH_SOURCE[0]%/*}/deciding\"\nsleep 0.5\necho 'Dependency cache: untrusted fork'\nexit 20\n")
	return d, stageConf(t, d, env)
}

// The runner makes the hook a likelier victim of the kernel's OOM killer than the
// Worker (ProcessInvoker.cs, oom_score_adj), and no trap runs on SIGKILL. A hook that
// dies that way before it has decided, or before it has ended the job, must leave a
// Worker that cannot go on.
func TestAKilledHookLeavesNoRunningWorker(t *testing.T) {
	for name, tt := range map[string]struct {
		line string // where the hook dies; "" for while the gate decides
		opt  simOptions
	}{
		"while the gate decides":             {"", simOptions{killAt: "deciding"}},
		"with a process in between":          {"", simOptions{killAt: "deciding", wrapper: true}},
		"without a known Listener":           {"", simOptions{killAt: "deciding", listener: "something-else"}},
		"right after the stop":               {rightAfterTheStop, simOptions{dies: true}},
		"before it has read the settings":    {beforeTheSettings, simOptions{dies: true}},
		"after the gate refused the job":     {beforeTheRefusal, simOptions{dies: true}},
		"in the middle of the refusal":       {inTheRefusal, simOptions{dies: true}},
		"in the refusal, process in between": {inTheRefusal, simOptions{dies: true, wrapper: true}},
	} {
		t.Run(name, func(t *testing.T) {
			d, env := stageRefusal(t)
			if tt.line != "" {
				inject(t, d, "kill -KILL $$\n", tt.line)
			}
			r := runJobWith(t, d, env, tt.opt)
			if len(r.steps) != 0 || !r.frozen {
				t.Errorf("steps %v, Worker stopped: %v; want no step and a stopped Worker\n%s", r.steps, r.frozen, r.out)
			}
		})
	}
}

// The same holds when there is no settings file, so that nothing says whether the runner
// has a gate.
func TestAKilledHookWithoutSettingsLeavesNoRunningWorker(t *testing.T) {
	d, env := stageRefusal(t)
	mustRemove(t, confPathFor(d))
	inject(t, d, "kill -KILL $$\n", beforeTheSettings)
	if r := runJobWith(t, d, env, simOptions{dies: true}); len(r.steps) != 0 || !r.frozen {
		t.Errorf("steps %v, Worker stopped: %v; want no step and a stopped Worker\n%s", r.steps, r.frozen, r.out)
	}
}

// slot-trust.sh deletes the request that holds the job's key for the DinD image cache
// (ADR-006). On a runner with the gate, no step may run while that request can still be
// there, so the Worker stays stopped until the script has ended.
func TestAKilledHookLeavesNoStepWithTheSlotTrustKey(t *testing.T) {
	_, env := gateEnv(t)
	d, _ := stageDepCache(t, "exit 0\n")
	mustWrite(t, filepath.Join(filepath.Dir(d), "slot-trust.sh"), "touch \"${BASH_SOURCE[0]%/*}/attesting\"\nsleep 0.5\n")
	r := runJobWith(t, d, stageConf(t, d, env), simOptions{killAt: "attesting"})
	if len(r.steps) != 0 || !r.frozen {
		t.Errorf("steps %v, Worker stopped: %v; want no step and a stopped Worker\n%s", r.steps, r.frozen, r.out)
	}
}

// By then the gate has let the job pass, so nothing that goes wrong with slot-trust.sh
// may refuse the job or leave its Worker stopped.
func TestSlotTrustNeverRefusesAJob(t *testing.T) {
	for name, body := range map[string]string{
		"it fails":     "echo 'DinD image cache: wiped'\nexit 3\n",
		"it is killed": "echo 'DinD image cache: wiped'\nkill -KILL $$\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, env := gateEnv(t)
			d, _ := stageDepCache(t, "exit 0\n")
			mustWrite(t, filepath.Join(filepath.Dir(d), "slot-trust.sh"), body)
			r := runJob(t, d, env)
			r.mustRun(t)
			r.mustHave(t, "DinD image cache: wiped\n")
		})
	}
	t.Run("it cannot be started", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("the process limit does not apply to root")
		}
		_, env := gateEnv(t)
		d, _ := stageDepCache(t, "exit 0\n")
		mustWrite(t, filepath.Join(filepath.Dir(d), "slot-trust.sh"), "exit 0\n")
		inject(t, d, noFork, beforeSlotTrust)
		r := runJob(t, d, env)
		// Bash ends the hook there, and the runner does what it does after any failed hook.
		if got := strings.Join(r.steps, " "); r.killed || got != stepPre+" "+stepAlways {
			t.Errorf("Worker killed: %v, steps %q\n%s", r.killed, got, r.out)
		}
		r.mustNotHave(t, depGateTitle)
	})
}

// A hook that may not stop the runner's processes cannot keep the job from going on
// while it decides, so it refuses the job.
func TestTheGateRefusesWhenItCannotStopTheWorker(t *testing.T) {
	_, env := gateEnv(t)
	d, _ := stageDepCache(t, "exit 0\n")
	inject(t, d, "kill() { [ \"$1\" != -STOP ] || return 1; builtin kill \"$@\"; }\n", beforeEverything)
	runJob(t, d, env).mustBeRefused(t, depGateAnnotation("check_failed"))
}

// noFork keeps a script from starting processes, as when PIDs have run out.
const noFork = "ulimit -u 1\n"

// When the hook can start no process, because PIDs or memory have run out, it must
// still end the job. Bash ends the script at the first fork that fails.
func TestTheGateRefusesWithoutBeingAbleToFork(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("the process limit does not apply to root")
	}
	for name, tt := range map[string]struct{ line, reason string }{
		"from the start":                  {beforeEverything, "check_failed"},
		"before it has read the settings": {beforeTheSettings, "check_failed"},
		"after the gate refused the job":  {beforeTheRefusal, "fork"},
		"in the middle of the refusal":    {inTheRefusal, "fork"},
	} {
		t.Run(name, func(t *testing.T) {
			d, env := stageRefusal(t)
			inject(t, d, noFork, tt.line)
			runJobWith(t, d, env, simOptions{}).mustBeRefused(t, depGateAnnotation(tt.reason))
		})
	}
	t.Run("only the gate itself", func(t *testing.T) {
		_, env := gateEnv(t)
		d, _ := stage(t)
		installDepCache(t, d)
		inject(t, filepath.Join(filepath.Dir(d), "dep-cache.sh"), noFork, "if ! read_dep_cache_conf; then\n")
		runJob(t, d, env).mustBeRefused(t, depGateAnnotation("check_failed"))
	})
}

// workerState is shell code that sets state to whether the simulated Worker is stopped,
// and printed to how many bytes the hook has printed.
const workerState = `worker=$(cat "$SIM_DIR/worker-pid")
if [ -r "/proc/$worker/status" ]; then state=$(sed -n 's/^State:[[:space:]]*//p' "/proc/$worker/status"); else state=$(ps -o state= -p "$worker"); fi
case "$state" in T*) state=stopped ;; *) state=running ;; esac
printed=$(wc -c <"$SIM_DIR/hook-out" | tr -d ' ')
`

// The Worker is stopped while the gate decides and until slot-trust.sh has ended, and
// only on a runner with a gate. It reads the hook's output, so the hook must not print
// anything before the Worker runs again: a full pipe would block the hook for good.
func TestTheWorkerIsStoppedOnlyForTheGate(t *testing.T) {
	gated := []string{"gate stopped 0", "slot-trust stopped 0", "precheck running"}
	open := []string{"slot-trust running 0", "precheck running"}
	for name, tt := range map[string]struct {
		edit func(env map[string]string)
		want []string
	}{
		"trusted job":       {func(map[string]string) {}, gated},
		"job_hooks = off":   {func(env map[string]string) { env["GARM_JOB_HOOKS"] = "off" }, gated},
		"no cache":          {func(env map[string]string) { env["GARM_DEP_CACHE_DIR"] = "" }, open},
		"untrusted tier":    {func(env map[string]string) { env["GARM_DEP_CACHE_TIER"] = "untrusted" }, open},
		"untrusted = allow": {func(env map[string]string) { env["GARM_DEP_CACHE_UNTRUSTED"] = "allow" }, open},
	} {
		t.Run(name, func(t *testing.T) {
			trace, env := gateEnv(t)
			tt.edit(env)
			d, _ := stageDepCache(t, workerState+`if [ "$1" = gate ]; then echo "gate $state $printed"; else echo "$1 $state"; fi >>"$TRACE"
`)
			mustWrite(t, filepath.Join(filepath.Dir(d), "slot-trust.sh"), workerState+`echo "slot-trust $state $printed" >>"$TRACE"
echo 'DinD image cache: kept'
`)
			r := runJob(t, d, env)
			r.mustRun(t)
			r.mustHave(t, "DinD image cache: kept\n")
			raw, err := os.ReadFile(trace)
			if want := strings.Join(tt.want, "\n") + "\n"; err != nil || string(raw) != want {
				t.Errorf("trace = %q, %v; want %q", raw, err, want)
			}
		})
	}
}

// On a runner that has no gate, the hook never stops the Worker, so a hook that dies
// there leaves a failed job and not one that hangs.
func TestAKilledHookWithoutAGateDoesNotHangTheJob(t *testing.T) {
	_, env := gateEnv(t)
	env["GARM_DEP_CACHE_DIR"] = ""
	d, _ := stageDepCache(t, "exit 0\n")
	inject(t, d, "kill -KILL $$\n", beforeTheSettings)
	r := runJobWith(t, d, stageConf(t, d, env), simOptions{dies: true})
	if got := strings.Join(r.steps, " "); r.frozen || got != stepPre+" "+stepAlways {
		t.Errorf("Worker stopped: %v, steps %q; want what the runner does after any failed hook", r.frozen, got)
	}
}

// stageConf writes env's GARM_DEP_CACHE_* values to the settings file and returns the rest.
func stageConf(t *testing.T, script string, env map[string]string) map[string]string {
	t.Helper()
	conf, rest := splitDepInputs(env)
	writeConfFile(t, confPathFor(script), confBody(conf))
	return rest
}

// The walk works on a real /proc, with a pipe as the Worker's stderr. The simulated
// processes carry the runner's names, and the Listener checks its own before it starts
// anything, so the walk ends there and never reaches a real runner above the tests.
func TestTheGateOnTheRealProc(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	run := func(t *testing.T, opt simOptions) simRun {
		t.Helper()
		d, env := stageRefusal(t)
		raw, err := os.ReadFile(d)
		if err != nil {
			t.Fatal(err)
		}
		patched := "readonly PROC_DIR=" + shellQuote(procDirFor(d)) + "\n"
		if !strings.Contains(string(raw), patched) {
			t.Fatal("the dispatcher is not patched")
		}
		mustWrite(t, d, strings.Replace(string(raw), patched, "readonly PROC_DIR=/proc\n", 1))
		opt.realProc = true
		return runJobWith(t, d, env, opt)
	}
	t.Run("refused", func(t *testing.T) {
		run(t, simOptions{}).mustBeRefused(t, depGateAnnotation("fork"))
	})
	t.Run("the hook is killed", func(t *testing.T) {
		if r := run(t, simOptions{killAt: "deciding"}); len(r.steps) != 0 || !r.frozen {
			t.Errorf("steps %v, Worker stopped: %v; want no step and a stopped Worker", r.steps, r.frozen)
		}
	})
}
