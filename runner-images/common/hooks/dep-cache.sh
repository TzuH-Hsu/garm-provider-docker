#!/usr/bin/env bash
# dep-cache.sh - dependency cache pre-check (ADR-008, Directory preparation).
#
# On a runner with a dependency cache volume, the provider sets
# GARM_DEP_CACHE_DIR (the mount point) and GARM_DEP_CACHE_TOOLS (the enabled
# tools, space-separated), and points each tool into the volume. The entrypoint,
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
# which the dispatcher parses and never prints. It always exits 0.

set -u

# A fixed PATH: the tools must be the image's, not a binary a cache volume could
# have planted earlier in the PATH.
PATH=/usr/bin:/bin

readonly REDIRECT_SUBDIR=garm-dep-cache

cache_dir=${GARM_DEP_CACHE_DIR:-}
tools=${GARM_DEP_CACHE_TOOLS:-}
[ -n "$cache_dir" ] && [ -n "$tools" ] || exit 0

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
