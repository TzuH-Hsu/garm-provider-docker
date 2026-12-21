#!/usr/bin/env bash
# simjob.sh STEP: run one simulated GitHub Actions job in a runner container, as the
# runner user, the way the runner runs it: the runner process's own environment (read
# from PID 1, which the real entrypoint started) plus the github and runner context
# variables, the job-started hook first, then STEP with the workflow's env and
# whatever the hook wrote to GITHUB_ENV.
#
# Inputs, from `docker exec -e`: SIM_EVENT, SIM_ACTOR, SIM_TRIGGERING_ACTOR,
# SIM_PAYLOAD (the event JSON; "none" writes no file) and SIM_JOB_ENV (one NAME=VALUE
# per line, the workflow's env, which the runner does not give the hook).
#
# Exits 90 when the hook fails ("Set up runner" fails and no step runs), else with
# STEP's status.
set -u

hook_failed_exit=90
step=$1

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

cd "$work/repo" || exit 1
if ! env -i "${runner_env[@]}" "${context[@]}" bash --noprofile --norc -e -o pipefail "$hook"; then
  echo "simjob: Set up runner failed; no step runs"
  exit "$hook_failed_exit"
fi
mapfile -t added <"$env_file"
exec env -i "${runner_env[@]}" "${context[@]}" ${job_env[@]+"${job_env[@]}"} ${added[@]+"${added[@]}"} \
  bash --noprofile --norc -e -o pipefail -c "$step"
