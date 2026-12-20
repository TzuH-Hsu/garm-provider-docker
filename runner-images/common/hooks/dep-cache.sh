#!/usr/bin/env bash
# dep-cache.sh - dependency cache trust gate and pre-check (ADR-008, Trust gate and
# Directory preparation).
#
# On a runner with a dependency cache volume, the provider sets
# GARM_DEP_CACHE_DIR (the mount point) and GARM_DEP_CACHE_TOOLS (the enabled
# tools, space-separated), and points each tool into the volume.
#
# Trust gate. First, before anything touches the volume, the script decides
# whether the job may use a cache that the repository's trusted jobs share. The
# gate is active unless GARM_DEP_CACHE_TIER is "untrusted" or
# GARM_DEP_CACHE_UNTRUSTED is "allow"; any other value, an empty one included,
# keeps it active, so a missing variable fails closed. A job passes when all of
# these hold:
#   - GITHUB_EVENT_NAME is in GARM_DEP_CACHE_TRUSTED_EVENTS;
#   - neither GITHUB_ACTOR nor GITHUB_TRIGGERING_ACTOR is in
#     GARM_DEP_CACHE_UNTRUSTED_ACTORS;
#   - the event payload at GITHUB_EVENT_PATH is readable, and when it carries a
#     pull request, pull_request.head.repo.full_name equals repository.full_name
#     (for workflow_run, workflow_run.head_repository.full_name). A missing or
#     null field fails the test.
# Any branch of the repository passes. An untrusted job makes the script exit
# GATE_EXIT with exactly one line,
#   Dependency cache: untrusted <reason>
# where <reason> is event, actor, fork or payload, and the dispatcher stops the
# job before its first step.
#
# Pre-check. The entrypoint,
# as root, only owns the mount point; everything inside it is created here, as
# the runner user, because every job of the repository can write the volume and
# root must never create, follow or repair anything in it.
#
# For each enabled tool this script creates the tool's directories if they are
# missing, then checks that each is a real directory (not a symlink, not a file)
# owned by the runner user. A directory that fails is never repaired: the tool is
# pointed at a fresh directory under $RUNNER_TEMP for this job instead, through
# $GITHUB_ENV, so the job runs uncached rather than failing. Only Go is handled in
# this release; other names are ignored.
#
# This is the one hook allowed to write $GITHUB_ENV (ADR-002, Amendments), and
# only the names GOMODCACHE, GOCACHE, PIP_CACHE_DIR and UV_CACHE_DIR, each set to
# a directory under $RUNNER_TEMP, each line written with printf '%s=%s\n'. It
# writes nothing when RUNNER_TEMP or GITHUB_ENV is unset or unusable.
#
# Output: nothing when every tool passes. After a redirect, exactly one line,
#   Dependency cache: redirected <tools>
# which the dispatcher parses and never prints. It exits 0 unless the gate stops
# the job.

set -u

# A fixed PATH: the tools must be the image's, not a binary a cache volume could
# have planted earlier in the PATH.
PATH=/usr/bin:/bin

readonly REDIRECT_SUBDIR=garm-dep-cache
readonly GATE_EXIT=20

cache_dir=${GARM_DEP_CACHE_DIR:-}
tools=${GARM_DEP_CACHE_TOOLS:-}
[ -n "$cache_dir" ] || exit 0

# in_list WORD LIST reports whether WORD is one of the space-separated LIST.
in_list() {
  [ -n "$1" ] || return 1
  case " $2 " in
    *" $1 "*) return 0 ;;
  esac
  return 1
}

# payload_verdict EVENT prints "ok", "fork" or "payload" for the event payload at
# GITHUB_EVENT_PATH: payload when it cannot be read, fork when it carries a pull
# request (or, for workflow_run, a run) whose head repository is not the
# repository itself, ok otherwise.
payload_verdict() {
  local f=${GITHUB_EVENT_PATH:-} out=""
  if [ -z "$f" ] || [ ! -f "$f" ] || [ ! -r "$f" ]; then
    echo payload
    return
  fi
  if command -v jq >/dev/null 2>&1; then
    out=$(jq -r --arg ev "$1" '
      def same($head): ($head | type) == "string" and (.repository.full_name | type) == "string"
        and $head != "" and $head == .repository.full_name;
      if type != "object" then "payload"
      elif has("pull_request") then (if same(.pull_request.head.repo.full_name?) then "ok" else "fork" end)
      elif $ev == "workflow_run" then (if same(.workflow_run.head_repository.full_name?) then "ok" else "fork" end)
      else "ok" end' "$f" 2>/dev/null | head -n 1) || out=""
  elif command -v python3 >/dev/null 2>&1; then
    out=$(python3 -I -c '
import json, sys

def get(d, *keys):
    for k in keys:
        d = d.get(k) if isinstance(d, dict) else None
    return d

def same(d, head):
    repo = get(d, "repository", "full_name")
    return isinstance(head, str) and isinstance(repo, str) and head != "" and head == repo

try:
    d = json.load(open(sys.argv[1]))
except Exception:
    print("payload")
    sys.exit(0)
if not isinstance(d, dict):
    print("payload")
elif "pull_request" in d:
    print("ok" if same(d, get(d, "pull_request", "head", "repo", "full_name")) else "fork")
elif sys.argv[2] == "workflow_run":
    print("ok" if same(d, get(d, "workflow_run", "head_repository", "full_name")) else "fork")
else:
    print("ok")
' "$f" "$1" 2>/dev/null) || out=""
  fi
  case "$out" in
    ok | fork) echo "$out" ;;
    *) echo payload ;;
  esac
}

# gate_reason prints nothing for a trusted job, else the reason it is not.
gate_reason() {
  local event=${GITHUB_EVENT_NAME:-} verdict
  in_list "$event" "${GARM_DEP_CACHE_TRUSTED_EVENTS:-}" || { echo event; return; }
  if in_list "${GITHUB_ACTOR:-}" "${GARM_DEP_CACHE_UNTRUSTED_ACTORS:-}" ||
    in_list "${GITHUB_TRIGGERING_ACTOR:-}" "${GARM_DEP_CACHE_UNTRUSTED_ACTORS:-}"; then
    echo actor
    return
  fi
  verdict=$(payload_verdict "$event")
  [ "$verdict" = ok ] || echo "$verdict"
}

if [ "${GARM_DEP_CACHE_TIER:-}" != untrusted ] && [ "${GARM_DEP_CACHE_UNTRUSTED:-}" != allow ]; then
  reason=$(gate_reason)
  if [ -n "$reason" ]; then
    printf 'Dependency cache: untrusted %s\n' "$reason"
    exit "$GATE_EXIT"
  fi
fi

[ -n "$tools" ] || exit 0

# good_dir PATH: PATH is a real directory owned by the current user. -O follows a
# symlink, so the symlink test comes first.
good_dir() {
  [ ! -L "$1" ] && [ -d "$1" ] && [ -O "$1" ]
}

# ensure_dir PATH: create PATH (one level, never -p, so a planted symlink in a
# parent is not followed) if nothing is there, then check it.
ensure_dir() {
  if [ ! -e "$1" ] && [ ! -L "$1" ]; then
    mkdir -- "$1" 2>/dev/null || true
  fi
  good_dir "$1"
}

# tool_ok TOOL: the tool's directories on the volume are usable.
tool_ok() {
  case "$1" in
    go)
      ensure_dir "$cache_dir/go" &&
        ensure_dir "$cache_dir/go/mod" &&
        ensure_dir "$cache_dir/go/build"
      ;;
    *) return 0 ;;
  esac
}

# redirect_root prints the job-local directory redirected tools use, or fails when
# RUNNER_TEMP or GITHUB_ENV cannot carry a redirect.
redirect_root() {
  local temp=${RUNNER_TEMP:-} env_file=${GITHUB_ENV:-}
  [ -n "$temp" ] && [ -n "$env_file" ] || return 1
  case "$temp" in
    /*) ;;
    *) return 1 ;;
  esac
  case "$temp$env_file" in
    *$'\n'* | *$'\r'*) return 1 ;;
  esac
  printf '%s' "${temp%/}/$REDIRECT_SUBDIR"
}

# set_env NAME VALUE appends one line to $GITHUB_ENV.
set_env() {
  printf '%s=%s\n' "$1" "$2" >>"$GITHUB_ENV"
}

# redirect TOOL ROOT points the tool at ROOT for this job.
redirect() {
  case "$1" in
    go)
      mkdir -p -- "$2/go/mod" "$2/go/build" 2>/dev/null || return 1
      set_env GOMODCACHE "$2/go/mod" && set_env GOCACHE "$2/go/build"
      ;;
    *) return 1 ;;
  esac
}

redirected=
requested=()
read -r -a requested <<<"$tools" || true
root_ok=1
good_dir "$cache_dir" || root_ok=0
for tool in ${requested[@]+"${requested[@]}"}; do
  case "$tool" in
    go) ;;
    *) continue ;;
  esac
  if [ "$root_ok" -eq 1 ] && tool_ok "$tool"; then
    continue
  fi
  target=$(redirect_root) || continue
  redirect "$tool" "$target" || continue
  redirected="${redirected:+$redirected }$tool"
done

[ -z "$redirected" ] || printf 'Dependency cache: redirected %s\n' "$redirected"
exit 0
