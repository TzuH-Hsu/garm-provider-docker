package spec

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/strslice"
)

// DindSlotHelperMode selects what a slot helper does.
type DindSlotHelperMode string

const (
	// DindSlotModeScrub checks the marker and the dirty count, starts a quarantine
	// daemon, removes the previous job's state, applies the size cap and writes the
	// marker. It is the normal path at every lease.
	DindSlotModeScrub DindSlotHelperMode = "scrub"

	// DindSlotModeWipe empties the data root and writes the marker, for a create that
	// continues on the empty slot after a failed scrub.
	DindSlotModeWipe DindSlotHelperMode = "wipe"

	// DindSlotModeGCWipe empties the data root and writes nothing, for the idle GC and
	// the low-free-space wipe of an idle slot. It also clears a quarantine.
	DindSlotModeGCWipe DindSlotHelperMode = "gcwipe"
)

// Exit codes of the slot helper script. Any other code, including the 137 of the
// in-script timeout's SIGKILL, is a failure.
const (
	DindSlotExitOK = 0

	// DindSlotExitQuarantined: the slot failed twice in a row and is skipped until
	// the idle GC or an operator clears it.
	DindSlotExitQuarantined = 10

	// DindSlotExitDeleteDeferred: a wipe was needed but the burst guard was not held,
	// so nothing was deleted and the slot was not used.
	DindSlotExitDeleteDeferred = 11
)

// dindSlotHelperSocketDir is the quarantine daemon's own run directory. It is in the
// helper's own filesystem, never on a volume, so nothing else can reach the daemon.
const dindSlotHelperSocketDir = "/run/garm-slot"

// dindSlotSummaryPrefix starts the helper's one-line JSON summary.
const dindSlotSummaryPrefix = "garm-slot-summary "

// dindSlotHoldTagPrefix starts the tag the scrub leaves on a pulled image, followed by
// the image's own ID, so that removing the image's other tags keeps the image and its
// digests. A later job pulls by its usual tag, and the pull finds the image present.
const dindSlotHoldTagPrefix = "garm-slot-hold-"

// DindSlotHelperSpec holds the inputs of BuildDindSlotHelperContainer. Every value
// that reaches the script is an enum or an integer, so nothing from a pool or a job
// can change the script's text.
type DindSlotHelperSpec struct {
	Image      string
	Labels     map[string]string
	SlotVolume string
	Mode       DindSlotHelperMode

	// StorageDriver is "overlay2" or "vfs"; Retain is "pulled" or "all".
	StorageDriver string
	Retain        string

	MaxBytes     int64
	MinFreeBytes int64

	// AllowDelete reports that the caller holds the burst guard. Without it, the
	// script removes the previous job's state but never prunes for the cap or wipes.
	AllowDelete bool

	// Untrusted makes a scrub wipe the slot first, because nothing proves that the job
	// that last used it attested a trusted ref. It needs AllowDelete like any other
	// wipe; an empty data root needs no wipe.
	Untrusted bool

	// TimeoutSeconds is the in-script bound; the helper kills itself at it.
	TimeoutSeconds int
}

// dindSlotReadySeconds bounds one wait for the quarantine daemon: a quarter of the
// helper's budget, between 10 s and 2 min, so a failed start still leaves time to
// wipe and start once more.
func dindSlotReadySeconds(timeoutSeconds int) int {
	r := timeoutSeconds / 4
	if r < 10 {
		r = 10
	}
	if r > 120 {
		r = 120
	}
	return r
}

// validate rejects any value that is not a known enum or a sane number before it is
// written into the script.
func (s DindSlotHelperSpec) validate() error {
	switch s.Mode {
	case DindSlotModeScrub, DindSlotModeWipe, DindSlotModeGCWipe:
	default:
		return fmt.Errorf("unknown slot helper mode %q", s.Mode)
	}
	switch s.StorageDriver {
	case "overlay2", "vfs":
	default:
		return fmt.Errorf("unsupported storage driver %q for a slot helper", s.StorageDriver)
	}
	switch s.Retain {
	case "pulled", "all":
	default:
		return fmt.Errorf("unsupported retain %q for a slot helper", s.Retain)
	}
	if s.MaxBytes <= 0 || s.MinFreeBytes < 0 || s.TimeoutSeconds <= 0 {
		return fmt.Errorf("slot helper limits must be positive (max %d, min free %d, timeout %d)", s.MaxBytes, s.MinFreeBytes, s.TimeoutSeconds)
	}
	if s.SlotVolume == "" || s.Image == "" {
		return fmt.Errorf("slot helper needs an image and a slot volume")
	}
	return nil
}

// DindSlotHelperScript returns the fixed script a slot helper runs, with the spec's
// values in its first lines. Exported for tests and documentation.
func DindSlotHelperScript(s DindSlotHelperSpec) string {
	allow := "0"
	if s.AllowDelete {
		allow = "1"
	}
	untrusted := "0"
	if s.Untrusted {
		untrusted = "1"
	}
	params := "MODE=" + string(s.Mode) + "\n" +
		"DRIVER=" + s.StorageDriver + "\n" +
		"RETAIN=" + s.Retain + "\n" +
		"MAX_BYTES=" + strconv.FormatInt(s.MaxBytes, 10) + "\n" +
		"MIN_FREE_BYTES=" + strconv.FormatInt(s.MinFreeBytes, 10) + "\n" +
		"ALLOW_DELETE=" + allow + "\n" +
		"UNTRUSTED=" + untrusted + "\n" +
		"READY_SECONDS=" + strconv.Itoa(dindSlotReadySeconds(s.TimeoutSeconds)) + "\n"
	return params + dindSlotScriptBody
}

// BuildDindSlotHelperContainer returns the config of a quarantine helper: privileged
// (overlay2 mounts need it), no network, only the slot mounted at /var/lib/docker, and
// the fixed script under `timeout -s KILL`, so the helper and its daemon end by
// themselves within TimeoutSeconds whatever the provider does (ADR-006, Scrub at
// lease). Labels must carry role=cache-helper.
func BuildDindSlotHelperContainer(s DindSlotHelperSpec) (*container.Config, *container.HostConfig, error) {
	if err := s.validate(); err != nil {
		return nil, nil, err
	}
	cfg := &container.Config{
		Image:  s.Image,
		Labels: s.Labels,
		Entrypoint: strslice.StrSlice{
			"timeout", "-s", "KILL", strconv.Itoa(s.TimeoutSeconds),
			"/bin/sh", "-c", DindSlotHelperScript(s),
		},
		Cmd: strslice.StrSlice{},
	}
	host := &container.HostConfig{
		Privileged:  true,
		NetworkMode: "none",
		Mounts:      []mount.Mount{DindStateMount(s.SlotVolume, nil)},
	}
	return cfg, host, nil
}

// DindSlotSummary is the helper's one-line JSON summary. Byte counts are -1 when
// unknown.
type DindSlotSummary struct {
	Mode             string `json:"mode"`
	Engine           string `json:"engine"`
	Attempts         int    `json:"attempts"`
	Actions          string `json:"actions"`
	ImagesBefore     int64  `json:"images_before"`
	BuildCacheBefore int64  `json:"build_cache_before"`
	ImagesAfter      int64  `json:"images_after"`
	BuildCacheAfter  int64  `json:"build_cache_after"`
	FreeBytes        int64  `json:"free_bytes"`
	LowFree          int    `json:"low_free"`
}

// ParseDindSlotSummary returns the last summary line in a helper's output.
func ParseDindSlotSummary(out string) (DindSlotSummary, error) {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		raw, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), dindSlotSummaryPrefix)
		if !ok {
			continue
		}
		var s DindSlotSummary
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			return DindSlotSummary{}, fmt.Errorf("malformed slot helper summary: %w", err)
		}
		return s, nil
	}
	return DindSlotSummary{}, fmt.Errorf("slot helper printed no summary")
}

// dindSlotScriptBody is the slot helper's script after its parameter lines. It runs
// without `set -e`: every step checks its own status, so a failure is reported with
// an exit code the provider understands. See ADR-006, Scrub at lease, for the table of
// what it removes and keeps.
const dindSlotScriptBody = `D=` + DindStateDir + `
RUN=` + dindSlotHelperSocketDir + `
SOCK="$RUN/docker.sock"
export DOCKER_HOST="unix://$SOCK"
MARKER="$D/` + dindSlotMarkerFile + `"
ATTEMPTS="$D/` + dindSlotAttemptsFile + `"
USAGE="$D/` + dindSlotUsageFile + `"
actions=""
images_before=-1; cache_before=-1; images_after=-1; cache_after=-1; low_free=0
pid=""
img=-1; bc=-1

act() { actions="${actions:+$actions,}$1"; }

summary() {
  free_kib=$(df -Pk "$D" 2>/dev/null | awk 'NR==2 {print $4}')
  case "$free_kib" in ''|*[!0-9]*) free=-1 ;; *) free=$((free_kib * 1024)) ;; esac
  printf '` + dindSlotSummaryPrefix + `{"mode":"%s","engine":"%s","attempts":%s,"actions":"%s","images_before":%s,"build_cache_before":%s,"images_after":%s,"build_cache_after":%s,"free_bytes":%s,"low_free":%s}\n' \
    "$MODE" "$engine" "$attempts" "$actions" "$images_before" "$cache_before" "$images_after" "$cache_after" "$free" "$low_free"
}

finish() { stop_daemon; summary; exit "$1"; }

# wipe empties the data root, never the volume. A killed daemon can leave overlay
# mounts under it, so those are detached first.
wipe() {
  grep " $D/" /proc/mounts | awk '{print $2}' | sort -r | while read -r m; do umount -l "$m" 2>/dev/null; done
  for e in "$D"/* "$D"/.[!.]* "$D"/..?*; do
    if [ -e "$e" ] || [ -L "$e" ]; then rm -rf "$e" || return 1; fi
  done
  return 0
}

start_daemon() {
  mkdir -p "$RUN" || return 1
  echo '{}' > "$RUN/daemon.json" || return 1
  dockerd --config-file="$RUN/daemon.json" --data-root="$D" --host="unix://$SOCK" \
    --pidfile="$RUN/docker.pid" --exec-root="$RUN/exec" --storage-driver="$DRIVER" \
    --bridge=none --iptables=false >"$RUN/dockerd.log" 2>&1 &
  pid=$!
  i=0
  while [ "$i" -lt "$READY_SECONDS" ]; do
    if docker version >/dev/null 2>&1; then return 0; fi
    kill -0 "$pid" 2>/dev/null || return 1
    sleep 1
    i=$((i + 1))
  done
  return 1
}

stop_daemon() {
  [ -n "$pid" ] || return 0
  kill -TERM "$pid" 2>/dev/null
  i=0
  while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 30 ]; do sleep 1; i=$((i + 1)); done
  kill -KILL "$pid" 2>/dev/null
  wait "$pid" 2>/dev/null
  pid=""
}

# usage sets img and bc from the daemon's own accounting (docker system df), which
# reads metadata and never walks the data root.
SIZE_AWK='function b(s,  n, u) { n = s + 0; u = s; sub(/^[0-9.]+/, "", u)
  if (u == "B" || u == "") return n; if (u == "kB" || u == "KB") return n * 1e3
  if (u == "MB") return n * 1e6; if (u == "GB") return n * 1e9
  if (u == "TB") return n * 1e12; if (u == "PB") return n * 1e15; return -1 }
$2 == t { printf "%.0f\n", b($1); f = 1 } END { if (!f) print 0 }'
usage() {
  out=$(docker system df --format '{{.Size}} {{.Type}}') || return 1
  img=$(printf '%s\n' "$out" | awk -v t=Images "$SIZE_AWK")
  bc=$(printf '%s\n' "$out" | awk -v t=Build "$SIZE_AWK")
  case "$img$bc" in *-*|'') return 1 ;; esac
  return 0
}

# image_pass removes images and tags the retention rule does not keep, or with
# apply=0 only counts them. Every job-visible tag is removed under both retain modes:
# Docker records no tag-to-digest link, so a retag within the same repository
# (postgres:16 as postgres:17) cannot be told from a pull, and the next job's pull
# resolves each tag again through the registry. A pulled image is kept, with its
# digests, by a hold tag in each repository it was pulled from, named after its own
# ID: Docker drops a repository's digests with its last tag and deletes an image left
# with no reference. An image with no digest was built, committed or loaded: removed
# under "pulled", untagged under "all", where Docker then deletes one that had a tag;
# its layers stay in the build cache. Every query fails the pass when it fails, so
# an unreadable image list never counts as clean.
image_pass() {
  apply=$1
  bad=0
  ids=$(docker image ls -aq --no-trunc) || return 1
  ids=$(printf '%s\n' $ids | sort -u)
  [ -n "$ids" ] || { echo 0; return 0; }
  info=$(docker image inspect --format '{{.ID}}|{{join .RepoDigests " "}}|{{join .RepoTags " "}}' $ids 2>/dev/null) || return 1
  [ -n "$info" ] || return 1
  # The steps run in order over the same listing, so no tag is removed by a name that
  # an earlier step moved: foreign hold tags go first, then each image gets its own.
  steps=count
  [ "$apply" = 1 ] && steps="foreign hold count"
  for step in $steps; do
    while IFS='|' read -r id digests tags; do
      [ -n "$id" ] || continue
      image_step
    done <<EOF
$info
EOF
  done
  echo "$bad"
}

# image_step runs one step of image_pass on the image in id, digests and tags:
# "foreign" removes hold tags that are not this image's own, "hold" adds its own in
# each repository it was pulled from, and "count" counts, and with apply=1 removes,
# what the retention rule does not keep.
image_step() {
  hold="` + dindSlotHoldTagPrefix + `${id#sha256:}"
  if [ "$step" = count ] && [ -z "$digests" ] && [ "$RETAIN" = pulled ]; then
    bad=$((bad + 1))
    [ "$apply" = 1 ] && docker rmi -f "$id" </dev/null >/dev/null 2>&1
    return 0
  fi
  repos=" "
  for d in $digests; do
    r=${d%%@*}
    case "$repos" in *" $r "*) continue ;; esac
    repos="$repos$r "
    [ "$step" = hold ] && docker tag "$id" "$r:$hold" </dev/null >/dev/null 2>&1
  done
  [ "$step" = hold ] && return 0
  for t in $tags; do
    case "$repos" in *" ${t%:*} "*) [ "${t##*:}" = "$hold" ] && continue ;; esac
    case "$step:$apply:${t##*:}" in
    foreign:*:` + dindSlotHoldTagPrefix + `*) docker rmi "$t" </dev/null >/dev/null 2>&1 ;;
    foreign:*) ;;
    count:1:` + dindSlotHoldTagPrefix + `*) ;; # removed by "foreign"; the name may now be another image's
    *)
      bad=$((bad + 1))
      [ "$apply" = 1 ] && docker rmi "$t" </dev/null >/dev/null 2>&1
      ;;
    esac
  done
  return 0
}

scrub() {
  # Leave the swarm first: while the node is in one, its docker_gwbridge network is in
  # use and the network prune below cannot remove it, and its services would restart
  # the task containers the scrub removes.
  st=$(docker info --format '{{.Swarm.LocalNodeState}}') || return 1
  case "$st" in
  inactive) ;;
  '') return 1 ;;
  *) docker swarm leave --force >/dev/null || return 1; act swarm_leave ;;
  esac
  ids=$(docker ps -aq) || return 1
  if [ -n "$ids" ]; then
    docker rm -f $ids >/dev/null || return 1
    act "containers:$(echo $ids | wc -w)"
  fi
  docker volume prune -a -f >/dev/null || return 1
  docker network prune -f >/dev/null || return 1
  p=$(docker plugin ls -q) || return 1
  if [ -n "$p" ]; then docker plugin rm -f $p >/dev/null || return 1; act plugins; fi
  if [ "$RETAIN" = pulled ]; then docker builder prune -af >/dev/null || return 1; fi
  n=$(image_pass 1) || return 1
  [ "$n" = 0 ] || act "images:$n"
  left=$(image_pass 0) || return 1
  [ "$left" = 0 ] || return 1
  return 0
}

# cap fails when it cannot read the usage or the image list, or when images remain
# after its prune, so the caller wipes the slot instead of keeping one over the cap.
cap() {
  usage || { act usage_unknown; return 1; }
  half=$((MAX_BYTES / 2))
  if [ "$RETAIN" = all ] && [ "$bc" -gt "$half" ]; then
    if [ "$ALLOW_DELETE" = 1 ]; then
      docker builder prune -af --keep-storage "$half" >/dev/null 2>&1 || docker builder prune -af >/dev/null || return 1
      act build_cache_trim
      usage || { act usage_unknown; return 1; }
    else
      act cap_deferred
    fi
  fi
  if [ $((img + bc)) -gt "$MAX_BYTES" ]; then
    if [ "$ALLOW_DELETE" = 1 ]; then
      ids=$(docker image ls -aq --no-trunc) || return 1
      ids=$(printf '%s\n' $ids | sort -u)
      [ -z "$ids" ] || docker rmi -f $ids >/dev/null 2>&1
      left=$(docker image ls -aq) || return 1
      [ -z "$left" ] || { act cap_prune_incomplete; return 1; }
      act cap_prune
    else
      act cap_deferred
    fi
  fi
  return 0
}

write_state() {
  printf '%s\n' "$want" > "$MARKER" || return 1
  echo "$1" > "$ATTEMPTS" || return 1
  echo "$2" > "$USAGE" || return 1
  sync
}

engine=$(dockerd --version 2>/dev/null | sed -n 's/^Docker version \([0-9][0-9]*\.[0-9][0-9]*\).*/\1/p')
want="engine=$engine driver=$DRIVER"
attempts=0
if [ -f "$ATTEMPTS" ]; then
  attempts=$(head -c 16 "$ATTEMPTS" | tr -cd 0-9)
  case "${#attempts}" in 1|2|3) ;; 0) attempts=1 ;; *) attempts=2 ;; esac
fi
[ -n "$engine" ] || { act no_engine; summary; exit 20; }

case "$MODE" in
gcwipe)
  wipe || { act wipe_failed; summary; exit 21; }
  act wipe; summary; exit 0 ;;
wipe)
  wipe || { act wipe_failed; summary; exit 21; }
  act wipe
  write_state $((attempts + 1)) 0 || { act state_write_failed; summary; exit 24; }
  summary; exit 0 ;;
esac

if [ "$attempts" -ge 2 ]; then act quarantined; summary; exit 10; fi
reason=""
[ "$attempts" -ge 1 ] && reason=dirty
# An untrusted slot is wiped unless its data root is empty: there is nothing to
# carry forward, so a fresh or GC-wiped slot needs no burst guard.
if [ -z "$reason" ] && [ "$UNTRUSTED" = 1 ]; then
  if ! entries=$(ls -A "$D"); then
    reason=unlistable
  elif [ -n "$entries" ]; then
    reason=untrusted
  fi
fi
# A marker or data root that cannot be read is treated as foreign, never as empty.
if [ -z "$reason" ]; then
  if [ -f "$MARKER" ]; then
    if ! have=$(head -n 1 "$MARKER"); then
      reason=marker_unreadable
    elif [ "$have" != "$want" ]; then
      reason=marker_mismatch
    fi
  elif ! entries=$(ls -A "$D"); then
    reason=unlistable
  elif [ -n "$entries" ] && printf '%s\n' "$entries" | grep -qv '^\.garm-slot'; then
    reason=no_marker
  fi
fi
if [ -n "$reason" ]; then
  [ "$ALLOW_DELETE" = 1 ] || { act "wipe_deferred:$reason"; summary; exit 11; }
  wipe || { act wipe_failed; summary; exit 21; }
  act "wipe:$reason"
fi
# Dirty from here on: a helper or provider killed mid-scrub leaves the count raised,
# so the next lease wipes the slot instead of trusting a half-scrubbed data root.
echo $((attempts + 1)) > "$ATTEMPTS" || { act state_write_failed; summary; exit 24; }

if ! start_daemon; then
  stop_daemon
  [ "$ALLOW_DELETE" = 1 ] || { act wipe_deferred:not_ready; summary; exit 11; }
  wipe || { act wipe_failed; summary; exit 21; }
  act wipe:not_ready
  start_daemon || { act not_ready; finish 22; }
fi

if usage; then images_before=$img; cache_before=$bc; fi
scrub || { act scrub_failed; finish 23; }
cap || { act cap_failed; finish 23; }

wiped=0
# The df pipeline's status is awk's, so a failed df shows up as missing output.
free_kib=$(df -Pk "$D" 2>/dev/null | awk 'NR==2 {print $4}')
case "$free_kib" in ''|*[!0-9]*) free_kib="" ;; esac
if [ -z "$free_kib" ] && [ "$MIN_FREE_BYTES" -gt 0 ]; then act free_unknown; finish 23; fi
if [ -n "$free_kib" ] && [ "$MIN_FREE_BYTES" -gt 0 ] && [ $((free_kib * 1024)) -lt "$MIN_FREE_BYTES" ]; then
  low_free=1
  if [ "$ALLOW_DELETE" = 1 ]; then
    stop_daemon
    wipe || { act wipe_failed; summary; exit 21; }
    act wipe:low_free
    wiped=1
  else
    act wipe_deferred:low_free
  fi
fi

if [ "$wiped" = 1 ]; then
  images_after=0; cache_after=0
elif usage; then
  images_after=$img; cache_after=$bc
fi
stop_daemon
total=0
[ "$images_after" -ge 0 ] && [ "$cache_after" -ge 0 ] && total=$((images_after + cache_after))
write_state $((attempts + 1)) "$total" || { act state_write_failed; summary; exit 24; }
summary
exit 0
`
