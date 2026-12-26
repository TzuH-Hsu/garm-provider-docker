#!/usr/bin/env bash
# job-started.sh - job-started hook dispatcher (ADR-002).
#
# The runner image points ACTIONS_RUNNER_HOOK_JOB_STARTED at this file, so the
# GitHub Actions runner runs it before the first step of every job, as the
# runner user, and shows its output in the job log. It runs every
# job-started.d/*.sh next to it, in name order, to catch state a previous job
# left behind that would make this job pass without doing its work.
#
# The runner ignores the shebang and runs the file as
#   bash --noprofile --norc -e -o pipefail <file>
# so errexit and pipefail are on. Every command here that can fail is guarded,
# because an error here fails "Set up runner" and with it every job.
#
# Drop-in contract (each check runs as `bash <file>`; it needs no exec bit):
#   exit 0   nothing wrong, or nothing to check. Its output is discarded.
#   exit 10  damage detected. The check prints a plain, human-readable message
#            on stdout (what is wrong, why it matters, how to fix it). It does
#            not print ::error:: or ::warning:: itself: the dispatcher turns
#            the message into one annotation whose level follows the mode.
#   other    the check itself malfunctioned (a crash, a missing tool, a
#            timeout). The dispatcher prints a ::warning:: naming the check
#            and carries on, so a buggy check cannot fail every job.
#
# A check's output is captured, capped at MAX_MESSAGE_BYTES and only ever
# printed escaped inside an annotation, so a check cannot start a workflow
# command (::set-env, ::add-mask, ...) of its own.
#
# GARM_JOB_HOOKS selects what damage does. The provider sets it from the
# job_hooks setting (provider config, overridable per pool in extra_specs); an
# image built on this one may also set it directly:
#   fail   (default) the annotation is an error, and the hook exits 1 after all
#          checks ran: "Set up runner" fails and the job is red instead of falsely
#          green. The runner skips the job's steps, except those whose condition
#          holds after a failure: if: always() or failure(), and the pre: scripts
#          of actions. That is enough here, because damage is no security matter;
#          the dependency cache trust gate below does not rely on it.
#   warn   the annotation is a warning, and the hook exits 0.
#   off    run nothing.
# An unset or empty value means fail. An unknown value also means fail, with
# a warning that names it: the checks guard against silent false greens, so a
# typo such as "wran" must not quietly switch them off, and it fails only a
# job whose state really is damaged.
#
# Each check gets CHECK_TIMEOUT_SECONDS, so a stuck check cannot hold the job.

set -u

# The dependency cache trust gate and pre-check (dep-cache.sh, ADR-008) also run
# whatever GARM_JOB_HOOKS says: an untrusted job must not run on a cache the
# repository's trusted jobs share because the checks are off, and the pre-check
# creates the cache directories as the runner user. It is the one hook that keeps
# GITHUB_ENV, to point a damaged tool at a job-local directory.
#
# Whether the gate is active comes from the root-owned settings file the entrypoint
# wrote before the runner started (read_dep_cache_conf below), never from the
# environment. A missing, unreadable or malformed file refuses the job at once with
# one fixed annotation, whether or not the runner has a dependency cache: without
# the file nothing can tell. The gate is active when the file names a mount point
# and neither its tier is "untrusted" nor its untrusted mode "allow", the rule
# dep-cache.sh applies. While it is, the job runs only when "dep-cache.sh gate" exits
# 0: exit 20 (untrusted), a timeout, a crash, any other status and a missing
# dep-cache.sh all refuse the job with one annotation from a fixed template, before
# any drop-in runs. The reason in it is rebuilt from a fixed set.
#
# Refusing a job takes more than a non-zero exit. The runner treats this hook as an
# ordinary step: after it fails, the runner still runs every step whose condition
# holds, such as if: always(), and the pre: scripts of actions, on the mounted
# volume. So the hook does not let the runner decide:
#   1. Before anything else it stops (SIGSTOP) the process that runs the job's steps,
#      Runner.Worker. From then on, a hook that dies, whatever kills it, leaves a job
#      that hangs and not one that goes on. That includes the kernel's OOM killer,
#      for which the runner makes the hook a likelier victim than the Worker, and
#      after which no trap runs. Until then a hook that dies fails open, so nothing
#      that the stop does not need may stand in front of it.
#   2. When the gate has let the job pass, and slot-trust.sh has removed its key, the
#      hook continues the Worker (SIGCONT).
#   3. When it does not, the hook kills the Worker (SIGKILL), which also works on a
#      stopped process, and returns only once it is dead.
# Steps 1 and 3 use only what bash does itself, because no process can be started when
# memory or PIDs have run out, and bash ends a script at the first fork that fails.
# The Worker reads this hook's output, so the hook prints nothing while it is stopped.
# A runner whose settings say it has no gate never has its Worker stopped.
# --- dep-cache.conf reader: keep identical in job-started.sh and dep-cache.sh ---
# The runner entrypoint, as root and before the runner starts, writes the
# provider's dependency cache settings to DEP_CACHE_CONF (ADR-008, Amendments):
#   garm-dep-cache v1
#   dir=<mount point, empty without a dependency cache>
#   tools=<enabled tools>
#   tier=<trusted|untrusted>
#   untrusted=<fail|allow>
#   trusted_events=<events>
#   untrusted_actors=<actors>
# The gate reads its inputs only from this file, never from the environment, which
# the job's workflow must never be able to steer. read_dep_cache_conf sets conf_dir,
# conf_tools, conf_tier, conf_mode, conf_events and conf_actors and returns 0, or
# returns 1 when the file is missing or unreadable, is not a regular file owned by
# DEP_CACHE_CONF_UID that no one else can write, lies in a directory someone else
# can write, is larger than DEP_CACHE_CONF_MAX_BYTES, or is malformed in any way: a
# wrong header, a missing, extra or reordered line, or a value outside its charset.
readonly DEP_CACHE_CONF=/etc/garm/dep-cache.conf
readonly DEP_CACHE_CONF_UID=0
readonly DEP_CACHE_CONF_MAX_BYTES=8192
readonly DEP_CACHE_CONF_HEADER="garm-dep-cache v1"

# shellcheck disable=SC2034 # each script uses only some of the values
read_dep_cache_conf() {
  local f=$DEP_CACHE_CONF dir=${DEP_CACHE_CONF%/*} line want value i=0
  local re_dir='^(/[^[:cntrl:]]*)?$' re_words='^[a-z_ ]*$' re_actors='^[][A-Za-z0-9 ._-]*$'
  conf_dir="" conf_tools="" conf_tier="" conf_mode="" conf_events="" conf_actors=""
  [ -n "$dir" ] && [ -d "$dir" ] && [ ! -L "$dir" ] || return 1
  [ -f "$f" ] && [ ! -L "$f" ] && [ -r "$f" ] || return 1
  # find, not stat: the same flags work with GNU and BSD find. -size -Nc is "fewer
  # than N bytes".
  [ -n "$(find "$dir" -prune -type d -user "$DEP_CACHE_CONF_UID" ! -perm -g+w ! -perm -o+w 2>/dev/null)" ] || return 1
  [ -n "$(find "$f" -prune -type f -user "$DEP_CACHE_CONF_UID" ! -perm -g+w ! -perm -o+w \
    -size -"$((DEP_CACHE_CONF_MAX_BYTES + 1))"c 2>/dev/null)" ] || return 1
  set -- dir tools tier untrusted trusted_events untrusted_actors
  while IFS= read -r line; do
    if [ "$i" -eq 0 ]; then
      [ "$line" = "$DEP_CACHE_CONF_HEADER" ] || return 1
      i=1
      continue
    fi
    [ "$#" -gt 0 ] || return 1
    want=$1
    shift
    case "$line" in
      "$want="*) value=${line#*=} ;;
      *) return 1 ;;
    esac
    case "$want" in
      dir) [[ "$value" =~ $re_dir ]] || return 1; conf_dir=$value ;;
      tools) [[ "$value" =~ $re_words ]] || return 1; conf_tools=$value ;;
      tier)
        case "$value" in "" | trusted | untrusted) conf_tier=$value ;; *) return 1 ;; esac
        ;;
      untrusted)
        case "$value" in "" | fail | allow) conf_mode=$value ;; *) return 1 ;; esac
        ;;
      trusted_events) [[ "$value" =~ $re_words ]] || return 1; conf_events=$value ;;
      untrusted_actors) [[ "$value" =~ $re_actors ]] || return 1; conf_actors=$value ;;
    esac
  done <"$f" || return 1
  [ "$i" -eq 1 ] && [ "$#" -eq 0 ]
}
# --- end of the dep-cache.conf reader ---

readonly PROC_DIR=/proc
readonly RUNNER_LISTENER=Runner.Listener
readonly RUNNER_WORKER=Runner.Worker
readonly MAX_ANCESTORS=64

# proc_field PID NAME sets field to the first word of a line of the process's status
# file, or to nothing when there is none. It starts no process.
proc_field() {
  local key value rest
  field=
  [ -r "$PROC_DIR/$1/status" ] || return 0
  while read -r key value rest; do
    if [ "$key" = "$2:" ]; then
      field=$value
      return 0
    fi
  done 2>/dev/null <"$PROC_DIR/$1/status"
  return 0
}

# gate_may_refuse reports whether the job could still be refused. It is false only when
# the settings file says that there is no gate: no mount point, the untrusted tier or
# untrusted = "allow". It starts no process and trusts nothing: read_dep_cache_conf
# checks the same file properly afterwards.
gate_may_refuse() {
  local key value dir="" tier="" mode="" seen=0
  [ -f "$DEP_CACHE_CONF" ] && [ -r "$DEP_CACHE_CONF" ] || return 0
  while IFS='=' read -r key value; do
    case "$key" in
      dir) dir=$value seen=1 ;;
      tier) tier=$value ;;
      untrusted) mode=$value ;;
    esac
  done 2>/dev/null <"$DEP_CACHE_CONF" || return 0
  [ "$seen" -eq 0 ] || { [ -n "$dir" ] && [ "$tier" != untrusted ] && [ "$mode" != allow ]; }
}

# find_runner sets runner_pids to the processes that could start one of the job's
# steps, the topmost first.
#
# Runner.Listener takes one job from GitHub and starts Runner.Worker for it, and the
# Worker runs this hook and then the job's steps. So these are the ancestors of this
# script below the Listener, which stays out of it: it reports the job to GitHub and
# then exits, which ends the container. Without a Listener among the ancestors, the
# Worker is found by its own name. Without a Worker either, it is every ancestor below
# PID 1: in the runner images PID 1 is run.sh, which exits when its child dies. PID 0
# is a parent outside the container (docker exec), and to kill it means this script's
# own process group.
runner_pids=()
runner_stopped=0
find_runner() {
  local pid=$PPID listener=0 depth=0
  local -a worker_pids=()
  runner_pids=()
  while [ "$depth" -lt "$MAX_ANCESTORS" ]; do
    # The process that waits for this script counts in any case, even as PID 1 and
    # whatever its name.
    case "$pid" in
      "" | 0 | *[!0-9]*) break ;;
      1) [ "$depth" -eq 0 ] || break ;;
    esac
    proc_field "$pid" Name
    if [ "$field" = "$RUNNER_LISTENER" ] && [ "$depth" -gt 0 ]; then
      listener=1
      break
    fi
    runner_pids=("$pid" ${runner_pids[@]+"${runner_pids[@]}"})
    [ "$field" != "$RUNNER_WORKER" ] || worker_pids=("${runner_pids[@]}")
    proc_field "$pid" PPid
    pid=$field
    depth=$((depth + 1))
  done
  if [ "$listener" -eq 0 ] && [ "${#worker_pids[@]}" -gt 0 ]; then
    runner_pids=("${worker_pids[@]}")
  fi
}

# stop_runner stops these processes, and fails when it may not stop one of them.
stop_runner() {
  local pid
  find_runner
  for pid in ${runner_pids[@]+"${runner_pids[@]}"}; do
    kill -STOP "$pid" 2>/dev/null || return 1
  done
  runner_stopped=1
}

# A signal that would end this script must not, from here until the Worker continues.
trap : HUP INT TERM
stop_failed=0
if gate_may_refuse; then
  stop_runner || stop_failed=1
fi

readonly DAMAGE_EXIT=10
readonly CHECK_TIMEOUT_SECONDS=30
readonly KILL_AFTER_SECONDS=5
readonly MAX_MESSAGE_BYTES=4096
readonly TRUST_TIMEOUT_SECONDS=10
readonly DEP_GATE_TIMEOUT_SECONDS=30
readonly DEP_CACHE_TIMEOUT_SECONDS=10
readonly DEP_GATE_EXIT=20
readonly KILL_SPIN_SECONDS=5

hooks_dir="${BASH_SOURCE[0]%/*}"
[ "$hooks_dir" = "${BASH_SOURCE[0]}" ] && hooks_dir=.
dropin_dir="$hooks_dir/job-started.d"

# Print s as a single safe token: lower-cased, limited to a small charset and
# 32 characters, so an operator-supplied value can never start a workflow
# command of its own or break the annotation line.
safe_token() {
  local s
  s=$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')
  s=${s:0:32}
  printf '%s' "${s//[^a-z0-9_.-]/?}"
}

# Escape text for the data part of a workflow command, as the Actions toolkit
# does: % first, then CR and LF. Afterwards the text has no line break, so it
# cannot start a second command. The result is left in escaped: a refusal at the
# trust gate prints an annotation too, and must not need a process for it.
escape_data() {
  escaped=${1//'%'/%25}
  escaped=${escaped//$'\r'/%0D}
  escaped=${escaped//$'\n'/%0A}
}

# Escape text for a property value (the title): data escapes plus : and ,.
escape_property() {
  escape_data "$1"
  escaped=${escaped//:/%3A}
  escaped=${escaped//,/%2C}
}

# 10-pnpm-store.sh -> pnpm-store
check_label() {
  local label=${1%.sh}
  printf '%s' "${label#[0-9][0-9]-}"
}

# annotate LEVEL TITLE MESSAGE prints one escaped workflow command.
annotate() {
  local title escaped
  escape_property "$2"
  title=$escaped
  escape_data "$3"
  printf '::%s title=%s::%s\n' "$1" "$title" "$escaped"
}

# continue_runner lets them go on, if stop_runner stopped them.
continue_runner() {
  [ "$runner_stopped" -eq 1 ] || return 0
  kill -CONT ${runner_pids[@]+"${runner_pids[@]}"} 2>/dev/null || true
  runner_stopped=0
}

# is_dead PID: the process can run no more code. It is gone, or a zombie its parent
# has not collected yet. A process of another user, which this one may not signal, is
# not dead.
is_dead() {
  if kill -0 "$1" 2>/dev/null; then
    proc_field "$1" State
    case "$field" in
      Z | X) return 0 ;;
    esac
    return 1
  fi
  proc_field "$1" Uid
  [ -z "$field" ] || [ "$field" = "$EUID" ]
}

# stop_untrusted REASON refuses the job at the trust gate. It returns to the runner only
# when no process is left that could start one of the job's steps.
#
# The runner's processes are stopped, so none can react to the end of another. The
# Listener reports the job as failed at once, with what the Worker wrote to stderr as
# the job's annotation, so the reason goes there. The annotation printed afterwards has
# no reader in a real job; it is for a hook that is run by hand.
stop_untrusted() {
  local text pid
  # Nothing may end this script before the runner's processes are dead.
  set +eu
  trap '' HUP INT PIPE TERM
  if [ "$1" = config ]; then
    text="The runner's dependency cache settings ($DEP_CACHE_CONF) are missing, unreadable or malformed, so the trust gate cannot decide whether this job may use a cache the repository's trusted jobs share, and the runner ends the job before its first step, whatever the steps' conditions are. The runner image's entrypoint writes the file as root before the runner starts; use an image whose stock entrypoint runs as root."
  else
    text="This pool shares a persistent dependency cache with the repository's trusted jobs, and this job is not trusted ($1), so the runner ends it before its first step, whatever the steps' conditions are. Run untrusted triggers on a pool with cache_tier = \"untrusted\" or without dep_cache."
  fi
  [ "$runner_stopped" -eq 1 ] || stop_runner
  # <> because opening a pipe this way never blocks.
  { printf 'Dependency cache trust gate: %s\n' "$text" 1<>"$PROC_DIR/${runner_pids[0]}/fd/2"; } 2>/dev/null
  kill -KILL "${runner_pids[@]}" 2>/dev/null
  annotate error "Dependency cache trust gate" "$text"
  # A killed process is gone within milliseconds, so look again at once; only one that
  # hangs in the kernel is worth a sleep, which is a process of its own.
  SECONDS=0
  for pid in "${runner_pids[@]}"; do
    until is_dead "$pid"; do
      [ "$SECONDS" -lt "$KILL_SPIN_SECONDS" ] || sleep 1
    done
  done
  trap - EXIT
  exit 1
}

# From here until the gate has let the job pass, this script must not end in any
# other way than through stop_untrusted: an unexpected error would leave the job to the
# runner's step conditions or hanging.
trap 'stop_untrusted check_failed' EXIT
[ "$stop_failed" -eq 0 ] || stop_untrusted check_failed

have_timeout=0
command -v timeout >/dev/null 2>&1 && have_timeout=1

# run_dep_cache STAGE SECONDS runs one stage of dep-cache.sh under a time limit. It
# sets dep_rc to its status and dep_line to the first line of its output.
run_dep_cache() {
  local out
  dep_rc=0
  out=$(
    if [ "$have_timeout" -eq 1 ]; then
      timeout --kill-after="$KILL_AFTER_SECONDS" "$2" bash --noprofile --norc "$hooks_dir/dep-cache.sh" "$1" </dev/null 2>/dev/null
    else
      bash --noprofile --norc "$hooks_dir/dep-cache.sh" "$1" </dev/null 2>/dev/null
    fi | { head -c "$MAX_MESSAGE_BYTES"; cat >/dev/null; }
    exit "${PIPESTATUS[0]}"
  ) || dep_rc=$?
  dep_line=${out%%$'\n'*}
}

read_dep_cache_conf || stop_untrusted config
if [ -n "$conf_dir" ] && [ "$conf_tier" != untrusted ] && [ "$conf_mode" != allow ]; then
  [ -f "$hooks_dir/dep-cache.sh" ] || stop_untrusted check_failed
  run_dep_cache gate "$DEP_GATE_TIMEOUT_SECONDS"
  if [ "$dep_rc" -ne 0 ]; then
    dep_reason=check_failed
    if [ "$dep_rc" -eq "$DEP_GATE_EXIT" ]; then
      case "$dep_line" in
        "Dependency cache: untrusted config" | "Dependency cache: untrusted event" | \
          "Dependency cache: untrusted actor" | "Dependency cache: untrusted fork" | \
          "Dependency cache: untrusted payload")
          dep_reason=${dep_line#Dependency cache: untrusted }
          ;;
      esac
    fi
    stop_untrusted "$dep_reason"
  fi
fi

# The DinD image cache's trust attestation (slot-trust.sh, ADR-006) runs
# whatever GARM_JOB_HOOKS says: job_hooks governs the damage checks, and a slot
# whose job wrote no attestation is wiped. It removes the request that holds the job's
# key, which no step may read, so the Worker is continued only after it. The gate has let
# the job pass by now, so nothing that goes wrong here refuses it: the status is ignored,
# and if this script ends here, the runner decides about the job as it does after any
# failed hook. Only the first line of the output is printed, once the Worker can read it,
# and only with its fixed prefix, so it cannot start a workflow command.
trap continue_runner EXIT
trust_out=
if [ -f "$hooks_dir/slot-trust.sh" ]; then
  trust_out=$(
    if [ "$have_timeout" -eq 1 ]; then
      timeout --kill-after="$KILL_AFTER_SECONDS" "$TRUST_TIMEOUT_SECONDS" bash --noprofile --norc "$hooks_dir/slot-trust.sh" </dev/null 2>/dev/null
    else
      bash --noprofile --norc "$hooks_dir/slot-trust.sh" </dev/null 2>/dev/null
    fi | head -c "$MAX_MESSAGE_BYTES"
  ) || true
fi
continue_runner
trap - EXIT HUP INT TERM
trust_out=${trust_out%%$'\n'*}
case "$trust_out" in
  "DinD image cache: "*) printf '%s\n' "$trust_out" ;;
esac

# After the gate, "dep-cache.sh precheck" runs under its own time limit, and nothing
# it does refuses the job. Its output is parsed, never printed: only "Dependency
# cache: redirected " followed by known tool names yields an annotation, and that
# annotation is rebuilt from the validated names. Anything else is dropped. A
# timeout, or the kill after it, prints one fixed line; any other status is ignored.
if [ -f "$hooks_dir/dep-cache.sh" ]; then
  run_dep_cache precheck "$DEP_CACHE_TIMEOUT_SECONDS"
  case "$dep_rc" in
    124 | 137)
      printf '%s\n' "Dependency cache: pre-check timed out; tools run on the volume unchecked"
      ;;
    *)
      dep_tools=
      case "$dep_line" in
        "Dependency cache: redirected "*)
          dep_words=()
          read -r -a dep_words <<<"${dep_line#Dependency cache: redirected }" || true
          for dep_word in ${dep_words[@]+"${dep_words[@]}"}; do
            case "$dep_word" in
              go | pip | uv | npm) dep_tools="${dep_tools:+$dep_tools }$dep_word" ;;
              *)
                dep_tools=
                break
                ;;
            esac
          done
          ;;
      esac
      if [ -n "$dep_tools" ]; then
        annotate warning "Dependency cache" "The persistent $dep_tools cache of this repository is damaged; this job uses a job-local cache. It is replaced at the repository's next rotation, or at once for every repository when the operator raises [dep_cache].generation."
      fi
      ;;
  esac
fi

mode=$(printf '%s' "${GARM_JOB_HOOKS:-fail}" | tr '[:upper:]' '[:lower:]')
case "$mode" in
  fail | warn) ;;
  off) exit 0 ;;
  *)
    annotate warning "Unknown GARM_JOB_HOOKS value" "GARM_JOB_HOOKS=\"$(safe_token "$mode")\" is not one of fail, warn or off; using fail."
    mode=fail
    ;;
esac

# Run one check. Its exit status is left in rc and its combined output, capped
# at MAX_MESSAGE_BYTES, in output. The reader drains the pipe after the cap, so
# a chatty check is never killed by SIGPIPE and cannot flood the log or memory.
# A check runs without GITHUB_ENV and GITHUB_PATH, so it is not handed the files
# that change later steps' environment; only dep-cache.sh keeps them (ADR-008).
run_check() {
  rc=0
  output=$(
    if [ "$have_timeout" -eq 1 ]; then
      timeout --kill-after="$KILL_AFTER_SECONDS" "$CHECK_TIMEOUT_SECONDS" env -u GITHUB_ENV -u GITHUB_PATH bash --noprofile --norc "$1" 2>&1 </dev/null
    else
      env -u GITHUB_ENV -u GITHUB_PATH bash --noprofile --norc "$1" 2>&1 </dev/null
    fi | { head -c $((MAX_MESSAGE_BYTES + 1)); cat >/dev/null; }
    exit "${PIPESTATUS[0]}"
  ) || rc=$?
  if [ "$(printf '%s' "$output" | LC_ALL=C wc -c | tr -d ' ')" -gt "$MAX_MESSAGE_BYTES" ]; then
    output="$(printf '%s' "$output" | head -c "$MAX_MESSAGE_BYTES") [output truncated]"
  fi
}

damaged=
rc=0
output=
# find + sort, not a glob: the order is bytewise whatever the locale, and a
# missing directory yields nothing instead of an error.
while IFS= read -r check; do
  [ -f "$check" ] || continue
  name=${check##*/}
  label=$(check_label "$name")
  run_check "$check"
  case "$rc" in
    0) ;;
    "$DAMAGE_EXIT")
      damaged="${damaged:+$damaged, }$name"
      [ -n "$output" ] || output="The check reported damage but printed no message."
      if [ "$mode" = fail ]; then
        annotate error "Job-started check failed: $label" "$output"
      else
        annotate warning "Job-started check found damage: $label" "$output (GARM_JOB_HOOKS=warn, so the job continues.)"
      fi
      ;;
    124 | 137)
      annotate warning "Job-started check timed out: $label" "$name timed out after ${CHECK_TIMEOUT_SECONDS}s and was skipped."
      ;;
    *)
      message="$name exited with status $rc and was ignored."
      [ -z "$output" ] || message="$message Output: $output"
      annotate warning "Job-started check malfunctioned: $label" "$message"
      ;;
  esac
done < <(find "$dropin_dir" -maxdepth 1 -name '*.sh' 2>/dev/null | LC_ALL=C sort)

if [ -n "$damaged" ] && [ "$mode" = fail ]; then
  annotate error "Job stopped by a job-started check" "$damaged reported damage that would make this job pass without doing its work, so the job fails here. Only steps that run after a failure (if: always()) still run. The runner operator can set job_hooks to warn to run jobs anyway."
  exit 1
fi
exit 0
