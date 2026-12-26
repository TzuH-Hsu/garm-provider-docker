#!/usr/bin/env bash
# dep-cache.sh - dependency cache trust gate and pre-check (ADR-008, Trust gate and
# Directory preparation).
#
#   dep-cache.sh gate      the trust gate only
#   dep-cache.sh precheck  the pre-check only
#   dep-cache.sh           both; an unknown argument means both as well
# The dispatcher runs the two stages one after the other, each under its own time
# limit, because a gate that does not finish must refuse the job and a pre-check that
# does not finish must not: on a slow disk or a very large cache, a job the gate has
# passed runs on the volume unchecked.
#
# Its settings come from the root-owned file the entrypoint writes before the
# runner starts (DEP_CACHE_CONF below), never from the environment: the mount point
# and enabled tools, the pool's tier, [dep_cache].untrusted and the two trust lists.
# A missing, unreadable or malformed file makes the script exit GATE_EXIT with
#   Dependency cache: untrusted config
# whatever else holds. With no mount point in the file it does nothing more.
#
# Trust gate. Next, before anything touches the volume, the script decides whether
# the job may use a cache that the repository's trusted jobs share. The gate is
# active unless the file's tier is "untrusted" or its untrusted mode is "allow". A
# job passes when all of these hold:
#   - GITHUB_EVENT_NAME is in the file's trusted_events and in GATE_EVENTS, the
#     events whose trigger needs write access to the repository or whose payload
#     carries the pull request the fork test checks;
#   - neither GITHUB_ACTOR nor GITHUB_TRIGGERING_ACTOR is in the file's
#     untrusted_actors, whatever the case, since GitHub logins ignore it;
#   - the event payload at GITHUB_EVENT_PATH is a readable JSON object; for a
#     pull request event (PR_EVENTS) it carries a pull_request object, and whenever
#     it carries a pull request, pull_request.head.repo.full_name equals
#     repository.full_name. A missing or null name fails the test.
# The GITHUB_* variables are the runner's own: it sets them from the job's github
# context, which the workflow's env cannot override. Any branch of the repository
# passes. An untrusted job makes the script exit GATE_EXIT with exactly one line,
#   Dependency cache: untrusted <reason>
# where <reason> is config, event, actor, fork or payload, and the dispatcher ends
# the job before its first step.
#
# Pre-check. The entrypoint, as root, only owns the mount point; everything inside it
# is created here, as the runner user, because every job of the repository can write
# the volume and root must never create, follow or repair anything in it.
#
# For each enabled tool this script creates the tool's directories if they are
# missing, then checks that each is a real directory (not a symlink, not a file)
# that the runner user owns and can read, write and enter, and that no other user's
# entry is where the tool writes below it. A tool that fails is never repaired: it is
# pointed at a fresh directory under $RUNNER_TEMP for this job instead, through
# $GITHUB_ENV, so the job runs uncached rather than failing. Only Go is handled in this
# release; other names are ignored.
#
# This is the one hook allowed to write $GITHUB_ENV (ADR-002, Amendments), and
# only the names GOMODCACHE, GOCACHE, PIP_CACHE_DIR and UV_CACHE_DIR, each set to
# a directory under $RUNNER_TEMP, each line written with printf '%s=%s\n'. It
# writes nothing when RUNNER_TEMP or GITHUB_ENV is unset or unusable.
#
# Output: nothing when every tool passes. After a redirect, exactly one line,
#   Dependency cache: redirected <tools>
# which the dispatcher parses and never prints. It exits 0 unless the gate refuses
# the job.

set -u

# A fixed PATH: the tools must be the image's, not a binary a cache volume could
# have planted earlier in the PATH.
PATH=/usr/bin:/bin

readonly STAGE=${1:-}
readonly REDIRECT_SUBDIR=garm-dep-cache
# The limit of each of the two owner searches; both should fit in the dispatcher's
# limit for the pre-check (DEP_CACHE_TIMEOUT_SECONDS).
readonly OWNER_SEARCH_SECONDS=2
readonly GATE_EXIT=20
# The events a trusted_events list can let through, whatever it says: the loader's
# allowlist ([dep_cache].trusted_events), repeated here so an image never trusts
# more than the release it ships with knows to be safe.
readonly GATE_EVENTS="push schedule workflow_dispatch merge_group pull_request pull_request_review pull_request_review_comment release repository_dispatch"
# The events whose payload must carry a pull_request object for the fork test.
readonly PR_EVENTS="pull_request pull_request_review pull_request_review_comment"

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

if ! read_dep_cache_conf; then
  printf 'Dependency cache: untrusted config\n'
  exit "$GATE_EXIT"
fi
cache_dir=$conf_dir
tools=$conf_tools
[ -n "$cache_dir" ] || exit 0

# in_list WORD LIST reports whether WORD is one of the space-separated LIST.
in_list() {
  [ -n "$1" ] || return 1
  case " $2 " in
    *" $1 "*) return 0 ;;
  esac
  return 1
}

# actor_listed LOGIN reports whether LOGIN is in untrusted_actors. GitHub logins are
# ASCII and ignore case. It starts no process, so it cannot fail as "not listed".
actor_listed() {
  local LC_ALL=C listed=1
  shopt -s nocasematch
  in_list "$1" "$conf_actors" && listed=0
  shopt -u nocasematch
  return "$listed"
}

# payload_verdict EVENT prints "ok", "fork" or "payload" for the event payload at
# GITHUB_EVENT_PATH: payload when it cannot be read, is not an object, or, for a
# pull request event, carries no pull_request object; fork when it carries a pull
# request whose head repository is not the repository itself; ok otherwise.
payload_verdict() {
  local f=${GITHUB_EVENT_PATH:-} out="" pr=0
  in_list "$1" "$PR_EVENTS" && pr=1
  if [ -z "$f" ] || [ ! -f "$f" ] || [ ! -r "$f" ]; then
    echo payload
    return
  fi
  if command -v jq >/dev/null 2>&1; then
    out=$(jq -r --arg pr "$pr" '
      def same($head): ($head | type) == "string" and (.repository.full_name | type) == "string"
        and $head != "" and $head == .repository.full_name;
      if type != "object" then "payload"
      elif $pr == "1" and (.pull_request | type) != "object" then "payload"
      elif has("pull_request") then (if same(.pull_request.head.repo.full_name?) then "ok" else "fork" end)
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
elif sys.argv[2] == "1" and not isinstance(d.get("pull_request"), dict):
    print("payload")
elif "pull_request" in d:
    print("ok" if same(d, get(d, "pull_request", "head", "repo", "full_name")) else "fork")
else:
    print("ok")
' "$f" "$pr" 2>/dev/null) || out=""
  fi
  case "$out" in
    ok | fork) echo "$out" ;;
    *) echo payload ;;
  esac
}

# gate_reason prints "trusted", or the reason the job is not.
gate_reason() {
  local event=${GITHUB_EVENT_NAME:-} verdict
  if ! in_list "$event" "$conf_events" || ! in_list "$event" "$GATE_EVENTS"; then
    echo event
    return
  fi
  if actor_listed "${GITHUB_ACTOR:-}" || actor_listed "${GITHUB_TRIGGERING_ACTOR:-}"; then
    echo actor
    return
  fi
  verdict=$(payload_verdict "$event")
  [ "$verdict" != ok ] || verdict=trusted
  echo "$verdict"
}

if [ "$STAGE" != precheck ] && [ "$conf_tier" != untrusted ] && [ "$conf_mode" != allow ]; then
  # Only an explicit "trusted" passes, so a check that died without a word does not.
  reason=$(gate_reason)
  if [ "$reason" != trusted ]; then
    printf 'Dependency cache: untrusted %s\n' "$reason"
    exit "$GATE_EXIT"
  fi
fi

[ "$STAGE" != gate ] && [ -n "$tools" ] || exit 0

# good_dir PATH: PATH is a real directory the current user owns and can list, enter
# and write. The other tests follow a symlink, so the symlink test comes first. -w is
# also false on a read-only file system.
good_dir() {
  [ ! -L "$1" ] && [ -d "$1" ] && [ -O "$1" ] && [ -r "$1" ] && [ -w "$1" ] && [ -x "$1" ]
}

# ensure_dir PATH: create PATH (one level, never -p, so a planted symlink in a
# parent is not followed) if nothing is there, then check it.
ensure_dir() {
  if [ ! -e "$1" ] && [ ! -L "$1" ]; then
    mkdir -- "$1" 2>/dev/null || true
  fi
  good_dir "$1"
}

# foreign_entry DIR FIND_ARGS...: print one entry under DIR that another user owns, if
# FIND_ARGS lets find reach it. A search past its limit counts as finding nothing: a
# cache too large to search in time is not a damaged one.
foreign_entry() {
  local dir=$1 limit=()
  shift
  command -v timeout >/dev/null 2>&1 && limit=(timeout "$OWNER_SEARCH_SECONDS")
  ${limit[@]+"${limit[@]}"} find "$dir" ! -user "$EUID" -print -quit "$@" 2>/dev/null </dev/null || true
}

# go_owned: no other user's entry is where the go command writes. A step that ran go as
# root on the cache (sudo -E go build) leaves some, and a later job that needs to write
# next to them fails. The files of an extracted module (NAME@VERSION) are only read, so
# the search stops there; in the build cache, only the 256 directories matter.
go_owned() {
  [ -z "$(foreign_entry "$cache_dir/go/mod" -o -name '?*@*' -prune)" ] &&
    [ -z "$(foreign_entry "$cache_dir/go/build" -o -path '*/go/build/*' -prune)" ]
}

# go_shards_ok: each of the build cache's 256 directories, 00 to ff, is usable or not
# there yet. The go command creates them all when it opens the cache, and fails on a
# file or on a directory it cannot use.
go_shards_ok() {
  local shard
  for shard in "$cache_dir"/go/build/[0-9a-f][0-9a-f]; do
    if [ -e "$shard" ] || [ -L "$shard" ]; then
      good_dir "$shard" || return 1
    fi
  done
}

# tool_ok TOOL: the tool's directories on the volume are usable.
tool_ok() {
  case "$1" in
    go)
      ensure_dir "$cache_dir/go" &&
        ensure_dir "$cache_dir/go/mod" &&
        ensure_dir "$cache_dir/go/build" &&
        go_shards_ok &&
        go_owned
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
