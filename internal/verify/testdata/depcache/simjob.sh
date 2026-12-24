#!/usr/bin/env bash
# simjob.sh STEP: run one simulated GitHub Actions job in a runner container, as the
# runner user, the way the runner runs it: a Runner.Listener starts a Runner.Worker,
# and the Worker runs the job-started hook first, with the runner process's own
# environment (read from PID 1, which the real entrypoint started) plus the github and
# runner context variables, and then the job's steps, with the workflow's env and
# whatever the hook wrote to GITHUB_ENV.
#
# To the runner the hook is an ordinary step. When it fails, the job is failed, but the
# Worker still runs every step whose condition holds: the pre: scripts of actions,
# whose default condition is always(), and if: always() steps. The simulated Worker
# does the same with one of each, which print PRE-RAN and ALWAYS-RAN and write to the
# dependency cache. Only a hook that ends the Worker keeps them from running.
#
# Inputs, from `docker exec -e`: SIM_EVENT, SIM_ACTOR, SIM_TRIGGERING_ACTOR,
# SIM_PAYLOAD (the event JSON; "none" writes no file) and SIM_JOB_ENV (one NAME=VALUE
# per line, the workflow's env, which the runner does not give the hook).
#
# Exits 91 when the hook killed the Worker, after printing what the Worker wrote to
# stderr, which the real Listener reports as the job's annotation; 90 when the hook
# failed and the other steps ran; else with STEP's status.
set -u

hook_failed_exit=90
worker_killed_exit=91

# The hook knows the runner's processes by name. A process may rename itself, and the
# builtin printf writes from this process.
become() {
  printf '%s' "$1" >"/proc/$$/comm"
}

if [ "$1" != --worker ]; then
  become Runner.Listener
  exec 3>&1
  reason=$("$0" --worker "$1" 2>&1 1>&3)
  status=$?
  [ "$status" -eq 137 ] || exit "$status"
  printf 'job annotation: %s\n' "$reason"
  exit "$worker_killed_exit"
fi

become Runner.Worker
step=$2
mapfile -d '' -t runner_env </proc/1/environ
work=/actions-runner/_work
temp=$work/_temp
rm -rf -- "$temp"
mkdir -p "$temp/_github_workflow" "$temp/_runner_file_commands" "$work/repo"
event=$temp/_github_workflow/event.json
env_file=$temp/_runner_file_commands/set_env
: >"$env_file"
[ "${SIM_PAYLOAD:-none}" = none ] || printf '%s' "$SIM_PAYLOAD" >"$event"

context=(
  "GITHUB_ACTIONS=true"
  "GITHUB_EVENT_NAME=${SIM_EVENT:-push}"
  "GITHUB_ACTOR=${SIM_ACTOR:-a-person}"
  "GITHUB_TRIGGERING_ACTOR=${SIM_TRIGGERING_ACTOR:-a-person}"
  "GITHUB_EVENT_PATH=$event"
  "GITHUB_ENV=$env_file"
  "GITHUB_WORKSPACE=$work/repo"
  "RUNNER_TEMP=$temp"
)
job_env=()
[ -z "${SIM_JOB_ENV:-}" ] || mapfile -t job_env <<<"$SIM_JOB_ENV"

hook=
for kv in "${runner_env[@]}"; do
  case "$kv" in ACTIONS_RUNNER_HOOK_JOB_STARTED=*) hook=${kv#*=} ;; esac
done
[ -n "$hook" ] || { echo "simjob: the runner has no job-started hook"; exit 1; }

# run_step SCRIPT: a step's output goes to the job log, not to the Worker's stderr.
run_step() {
  mapfile -t added <"$env_file"
  env -i "${runner_env[@]}" "${context[@]}" ${job_env[@]+"${job_env[@]}"} ${added[@]+"${added[@]}"} \
    bash --noprofile --norc -e -o pipefail -c "$1" 2>&1
}

cd "$work/repo" || exit 1
if ! env -i "${runner_env[@]}" "${context[@]}" bash --noprofile --norc -e -o pipefail "$hook" 2>&1; then
  echo "simjob: Set up runner failed; steps with if: always() still run"
  # shellcheck disable=SC2016 # expanded by the step
  run_step 'echo PRE-RAN; touch "${GARM_DEP_CACHE_DIR:-.}/pre-ran"'
  # shellcheck disable=SC2016 # expanded by the step
  run_step 'echo ALWAYS-RAN; touch "${GARM_DEP_CACHE_DIR:-.}/always-ran"'
  exit "$hook_failed_exit"
fi
run_step "$step"
