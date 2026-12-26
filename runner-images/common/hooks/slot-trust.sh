#!/usr/bin/env bash
# slot-trust.sh - trust attestation for the DinD image cache (ADR-006, Amendments).
#
# On a runner whose DinD sidecar runs on a cached slot, the provider delivers a
# request file to the container's own filesystem, holding a per-job HMAC key,
# the instance name, its create nonce and the trust rules. The job-started
# dispatcher runs this script before the first step of the job. It reads the
# request and deletes it at once, so no step of the job can read the key,
# decides whether the job runs on a trusted ref, and writes an attestation next
# to it, signed with the key over the instance, the nonce and the verdict. The
# provider reads both paths at teardown, after the job, and lets the slot's
# state carry forward only when the request is gone and the attestation says
# "trusted" with a valid signature. Anything else - a request still present (the
# hook never ran), no attestation, a bad signature, a container already gone -
# wipes the slot before the next job.
#
# A job is trusted when all of these hold:
#   - GITHUB_EVENT_NAME is in the request's events list;
#   - neither GITHUB_ACTOR nor GITHUB_TRIGGERING_ACTOR is in its untrusted_actors
#     list, whatever the case (dependency bots by default; a push that merges their
#     pull request is made by whoever merged it);
#   - the ref is the default branch, read from the event payload at
#     GITHUB_EVENT_PATH: GITHUB_REF for most events, merge_group.base_ref for a
#     merge queue run. A scheduled run carries no repository in its payload;
#     GitHub only runs schedules on the default branch, so its ref is accepted.
# Anything unreadable or missing makes the job untrusted.
#
# This is defense in depth, not a security boundary: a privileged DinD sidecar
# is host-root-equivalent, job code that runs before this hook or on an image
# without it can read the key and sign anything, and a hostile job can tamper
# with the slot in ways no attestation records. The primary control stays
# routing untrusted jobs to a pool without the cache.
#
# The runner runs this as `bash --noprofile --norc <file>` with the job's
# environment, as the runner user. It never fails the job: every outcome exits
# 0, and the dispatcher ignores its status anyway. It prints one plain line for
# the job log, never a workflow command.

set -u

# A fixed PATH: jq, openssl and python3 must be the image's, not a binary a
# cache volume could have planted earlier in the PATH.
PATH=/usr/bin:/bin

readonly TRUST_DIR=/var/tmp/garm-slot-trust
readonly REQUEST_FILE="$TRUST_DIR/request"
readonly ATTEST_FILE="$TRUST_DIR/attestation"
# The largest request a valid configuration produces is about 4.4 KiB: two lists
# of 32 entries each at their longest. A larger file is rejected, never cut short:
# a cut list would drop its last entries, an untrusted actor among them.
readonly MAX_REQUEST_BYTES=8192

[ -f "$REQUEST_FILE" ] || exit 0

# One byte past the limit tells an oversized request apart. The trailing x keeps
# the request's own trailing newlines, which $(...) would strip.
request=$(head -c "$((MAX_REQUEST_BYTES + 1))" "$REQUEST_FILE" 2>/dev/null && echo x) || request="x"
request=${request%x}
rm -f "$REQUEST_FILE" 2>/dev/null
# A key a step could still read proves nothing, and the provider voids any
# attestation while the request is present, so attest nothing at all.
if [ -e "$REQUEST_FILE" ] || [ -L "$REQUEST_FILE" ]; then
  echo "DinD image cache: the trust request could not be removed; the cache is wiped before the next job."
  exit 0
fi

version="" mac_key="" instance="" nonce="" events="" actors=""
while IFS='=' read -r field value; do
  case "$field" in
    version) version=$value ;;
    key) mac_key=$value ;;
    instance) instance=$value ;;
    nonce) nonce=$value ;;
    events) events=$value ;;
    untrusted_actors) actors=$value ;;
  esac
done <<<"$request"

# write_attestation VERDICT REASON [MAC] replaces the attestation atomically.
write_attestation() {
  local tmp="$TRUST_DIR/.attestation.$$"
  mkdir -p "$TRUST_DIR" 2>/dev/null && chmod 0700 "$TRUST_DIR" 2>/dev/null || return 1
  {
    printf 'garm-slot-trust v2\nverdict=%s\nreason=%s\n' "$1" "$2"
    if [ -n "${3:-}" ]; then printf 'mac=%s\n' "$3"; fi
  } >"$tmp" 2>/dev/null || return 1
  mv -f "$tmp" "$ATTEST_FILE" 2>/dev/null
}

# sign VERDICT prints the hex HMAC-SHA256, keyed by the request's key, of
# "garm-slot-trust v2|<instance>|<nonce>|<verdict>", or nothing. openssl takes
# the key as an argument, visible only while no step of the job runs yet;
# python3, the fallback, reads it from stdin.
sign() {
  local msg="garm-slot-trust v2|$instance|$nonce|$1" mac=""
  if command -v openssl >/dev/null 2>&1; then
    mac=$(printf '%s' "$msg" | openssl dgst -sha256 -mac HMAC -macopt "hexkey:$mac_key" 2>/dev/null | awk '{print $NF}') || mac=""
  fi
  if ! [[ "$mac" =~ ^[0-9a-f]{64}$ ]] && command -v python3 >/dev/null 2>&1; then
    mac=$(printf '%s\n%s' "$mac_key" "$msg" | python3 -I -c '
import hashlib, hmac, sys
key, msg = sys.stdin.read().split("\n", 1)
print(hmac.new(bytes.fromhex(key), msg.encode(), hashlib.sha256).hexdigest())
' 2>/dev/null) || mac=""
  fi
  if [[ "$mac" =~ ^[0-9a-f]{64}$ ]]; then printf '%s' "$mac"; fi
}

# in_list WORD LIST reports whether WORD is one of the space-separated LIST.
in_list() {
  [ -n "$1" ] || return 1
  case " $2 " in
    *" $1 "*) return 0 ;;
  esac
  return 1
}

# actor_listed LOGIN reports whether LOGIN is in untrusted_actors. GitHub logins are
# ASCII and ignore case.
actor_listed() {
  local LC_ALL=C listed=1
  shopt -s nocasematch
  in_list "$1" "$actors" && listed=0
  shopt -u nocasematch
  return "$listed"
}

# event_field KEY... prints a string field of the event payload, or nothing.
event_field() {
  local f=${GITHUB_EVENT_PATH:-} path="" k
  [ -n "$f" ] && [ -f "$f" ] || return 0
  if command -v jq >/dev/null 2>&1; then
    for k in "$@"; do path="$path.\"$k\""; done
    jq -r "($path // \"\") | strings" "$f" 2>/dev/null | head -n 1
  elif command -v python3 >/dev/null 2>&1; then
    python3 -I -c '
import json, sys
try:
    d = json.load(open(sys.argv[1]))
    for k in sys.argv[2:]:
        d = d.get(k) if isinstance(d, dict) else None
    if isinstance(d, str):
        print(d.splitlines()[0] if d else "")
except Exception:
    pass
' "$f" "$@" 2>/dev/null
  fi
}

# decide prints "trusted" or the reason the job is not.
decide() {
  local event=${GITHUB_EVENT_NAME:-} ref default
  [ -n "$event" ] || { echo no_event; return; }
  in_list "$event" "$events" || { echo event_not_trusted; return; }
  if actor_listed "${GITHUB_ACTOR:-}" || actor_listed "${GITHUB_TRIGGERING_ACTOR:-}"; then
    echo actor_not_trusted
    return
  fi
  ref=${GITHUB_REF:-}
  [ "$event" = merge_group ] && ref=$(event_field merge_group base_ref)
  default=$(event_field repository default_branch)
  if [ -z "$default" ]; then
    if [ "$event" = schedule ] && [[ "$ref" == refs/heads/* ]]; then
      echo trusted
      return
    fi
    echo default_branch_unknown
    return
  fi
  [ "$ref" = "refs/heads/$default" ] || { echo ref_not_default; return; }
  echo trusted
}

# request_bytes prints the request's length in bytes, not characters.
request_bytes() {
  local LC_ALL=C
  printf '%s' "${#request}"
}

if [ "$(request_bytes)" -gt "$MAX_REQUEST_BYTES" ]; then
  write_attestation untrusted request_too_large
  echo "DinD image cache: the trust request was too large; the cache is wiped before the next job."
  exit 0
fi

if [ "$version" != 2 ] || ! [[ "$mac_key" =~ ^[0-9a-f]{64}$ ]] ||
  ! [[ "$instance" =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$ ]] || ! [[ "$nonce" =~ ^[0-9a-f]{8,64}$ ]]; then
  write_attestation untrusted request_malformed
  echo "DinD image cache: the trust request was malformed; the cache is wiped before the next job."
  exit 0
fi

reason=$(decide)
mac=""
if [ "$reason" = trusted ]; then
  mac=$(sign trusted)
  [ -n "$mac" ] || reason=no_hmac_tool
fi
mac_key=""
if [ "$reason" = trusted ]; then
  if write_attestation trusted trusted "$mac"; then
    echo "DinD image cache: trusted ref; this job's images carry forward to the next job."
  else
    echo "DinD image cache: the attestation could not be written; the cache is wiped before the next job."
  fi
else
  write_attestation untrusted "$reason" || true
  echo "DinD image cache: not a trusted ref ($reason); the cache is wiped before the next job."
fi
exit 0
