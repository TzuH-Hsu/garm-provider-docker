#!/usr/bin/env bash
# entrypoint.sh - garm-provider-docker runner image entrypoint.
#
# Replaces the entrypoint of the myoung34/github-runner base image (ADR-002).
# It never fetches the JIT config or a registration token: the provider writes
# them into this container's tmpfs (/run/garm) after start, with `tar -x` run
# through `docker exec`. The entrypoint then:
#
#   1. waits for the provider's delivery marker (/run/garm/.delivered);
#   2. in DinD modes (DOCKER_HOST set), waits at the same time for the Docker
#      daemon to answer;
#   3. installs the credentials and execs the runner:
#      - JIT: symlinks the tmpfs files into the install dir and execs run.sh,
#        without config.sh or --jitconfig.
#      - non-JIT: reads the registration token, deletes its file, registers with
#        config.sh as the runner user, and then moves the credential files that
#        config.sh wrote onto the tmpfs, leaving symlinks. They cannot be linked
#        beforehand: the runner reads .credentials when config.sh starts, and a
#        link without a target makes it exit before it registers.
#
# With JIT, credentials never reach the container's disk-backed writable layer
# (ADR-002). Without JIT they are on it from config.sh until the move. A failure
# or a HUP, INT or TERM in between removes them; a SIGKILL leaves them there. The
# host can swap tmpfs pages out. Never log the contents of a credential file.

set -euo pipefail

readonly CRED_DIR="/run/garm"
readonly RUNNER_DIR="/actions-runner"
readonly RUNNER_USER="runner"

# The provider writes this file as the last entry of the credential tar, so once
# it exists every credential file is complete (ADR-002).
readonly READY_MARKER=".delivered"

# The non-JIT registration token file the provider delivers into CRED_DIR (keep
# in sync with metadata.RegistrationTokenFile). The entrypoint deletes it as soon
# as it has read it, so it is never present while a job runs (ADR-002).
readonly REGISTRATION_TOKEN_FILE="registration-token"

# The CA bundle that GARM has set, delivered next to the credentials when there is one
# (keep in sync with metadata.CABundleFile), and the directory it is installed in.
readonly CA_BUNDLE_FILE="ca-bundle.pem"
readonly CA_INSTALL_DIR="/usr/local/share/ca-certificates/garm"

readonly CRED_WAIT_SECONDS="${GARM_CRED_WAIT_SECONDS:-120}"
readonly DOCKER_WAIT_SECONDS="${WAIT_FOR_DOCKER_SECONDS:-120}"
# The first seed of the externals volume can copy about 380 MB. The provider limits
# its own seed to 10 minutes, and so does this wait.
readonly EXTERNALS_WAIT_SECONDS="${GARM_EXTERNALS_WAIT_SECONDS:-600}"
readonly POLL_INTERVAL_SECONDS=1

# The dependency cache settings file the job-started hooks read (ADR-008,
# Amendments): written here as root before the runner starts, root-owned, mode 0444,
# in a root-owned directory. Keep the path and the header in sync with
# read_dep_cache_conf in hooks/job-started.sh and hooks/dep-cache.sh.
readonly DEP_CACHE_CONF="/etc/garm/dep-cache.conf"
readonly DEP_CACHE_CONF_HEADER="garm-dep-cache v1"
# Open-file soft limit the runner and its jobs get (GitHub-hosted runners are
# around 65536); clamped to the container's hard limit by raise_nofile_soft_limit.
readonly NOFILE_SOFT_TARGET=65536

# Where tools that a job installs for its own user land, in the runner user's home: pip
# and pipx, cargo, and dotnet tool. GitHub-hosted runners have them first on PATH too.
readonly USER_BIN_DIRS=(.local/bin .cargo/bin .dotnet/tools)

log() {
  printf '[entrypoint] %s\n' "$*" >&2
}

# The provider sends the last lines to GARM as the reason for an early exit, after
# withholding any that look like they hold a credential: keep long paths and words such as
# "credential" out of these messages.
fail() {
  log "ERROR: $*"
  exit 1
}

# wait_for_files polls CRED_DIR, bounded by $1 seconds, until every filename
# in the remaining arguments exists there.
wait_for_files() {
  local timeout="$1"
  shift
  local elapsed=0
  local all_present
  local f

  while true; do
    all_present=true
    for f in "$@"; do
      [[ -e "${CRED_DIR}/${f}" ]] || { all_present=false; break; }
    done
    [[ "${all_present}" == "true" ]] && return 0
    (( elapsed >= timeout )) && return 1
    sleep "${POLL_INTERVAL_SECONDS}"
    elapsed=$(( elapsed + POLL_INTERVAL_SECONDS ))
  done
}

# wait_for_docker_ready polls `docker info`, bounded by $1 seconds, until the
# daemon reachable via DOCKER_HOST answers successfully.
wait_for_docker_ready() {
  local timeout="$1"
  local elapsed=0

  while ! docker info >/dev/null 2>&1; do
    (( elapsed >= timeout )) && return 1
    sleep "${POLL_INTERVAL_SECONDS}"
    elapsed=$(( elapsed + POLL_INTERVAL_SECONDS ))
  done
  return 0
}

# require_gosu stops the runner when gosu is missing: without it the entrypoint
# cannot drop root (ADR-002).
require_gosu() {
  command -v gosu >/dev/null 2>&1 && return 0
  fail "gosu is required to drop privileges to ${RUNNER_USER} but was not found on PATH; refusing to run as root (set RUN_AS_ROOT=true to override deliberately)"
}

# ensure_docker_socket_group lets the runner user reach the DinD daemon's socket,
# which the sidecar's dockerd creates group-writable for DOCKER_SOCK_GID. The user
# needs a group with that GID in /etc/group: gosu takes the supplementary groups
# from there and drops the ones the container was started with (GroupAdd). No-op
# when DOCKER_SOCK_GID is unset (none mode). A failure of groupadd or usermod stops
# the runner, because its jobs could not use Docker.
ensure_docker_socket_group() {
  local gid="${DOCKER_SOCK_GID:-}"
  [[ -z "${gid}" ]] && return 0

  # No group with this GID is the normal case, so a failed lookup must not end the
  # script. A group that a custom image already has for the GID is reused.
  local grp
  grp="$(getent group "${gid}" 2>/dev/null | cut -d: -f1 || true)"
  if [[ -z "${grp}" ]]; then
    grp="dockersock"
    groupadd -g "${gid}" "${grp}" \
      || fail "could not create group ${grp} for DinD socket GID ${gid}"
  fi
  usermod -aG "${grp}" "${RUNNER_USER}" \
    || fail "could not add ${RUNNER_USER} to group ${grp} (GID ${gid}) for DinD socket access"
  log "added ${RUNNER_USER} to group ${grp} (GID ${gid}) for DinD socket access"
}

# Step 1: credential wait. Both modes wait for the single atomic delivery
# marker the provider writes last (ADR-002).
wait_for_credentials() {
  log "waiting up to ${CRED_WAIT_SECONDS}s for the delivery marker ${CRED_DIR}/${READY_MARKER}"
  wait_for_files "${CRED_WAIT_SECONDS}" "${READY_MARKER}" \
    || fail "timed out waiting for the delivery marker ${CRED_DIR}/${READY_MARKER}"
}

# store_ca_bundle writes the bundle $1, whole and as one file per certificate, and adds
# them to the system store. OpenSSL's directory lookup skips a file that holds several.
# Run it in a subshell: it sets a umask that lets the runner user read the files.
store_ca_bundle() {
  umask 022
  mkdir -p "${CA_INSTALL_DIR}" \
    && install -m 0644 "$1" "${CA_INSTALL_DIR}/bundle.pem" \
    && awk -v dir="${CA_INSTALL_DIR}" '
      /-----BEGIN CERTIFICATE-----/ { file = sprintf("%s/garm-%03d.crt", dir, ++n) }
      file != "" { print > file }
      /-----END CERTIFICATE-----/ { close(file); file = "" }' "$1" \
    && update-ca-certificates
}

# install_ca_bundle makes the runner and its jobs trust the CA bundle that GARM has set,
# as GARM's cloud-init based providers do. No-op without a bundle. A failure only warns:
# the bundle may matter to the provider alone, and then the runner works without it.
install_ca_bundle() {
  local bundle="${CRED_DIR}/${CA_BUNDLE_FILE}"
  local output
  [[ -s "${bundle}" ]] || return 0

  if output="$(store_ca_bundle "${bundle}" 2>&1)"; then
    log "installed $(grep -c -e '-----BEGIN CERTIFICATE-----' "${bundle}") CA certificate(s) set in GARM"
  else
    log "WARNING: could not add the CA bundle set in GARM to the system store: ${output:-no output}"
  fi
  # Node.js does not read the system store. A value set in the image wins.
  if [[ -z "${NODE_EXTRA_CA_CERTS:-}" && -s "${CA_INSTALL_DIR}/bundle.pem" ]]; then
    export NODE_EXTRA_CA_CERTS="${CA_INSTALL_DIR}/bundle.pem"
  fi
}

# Step 2: Docker readiness, in DinD modes only. Runs at the same time as step 1
# (ADR-001, ADR-002).
maybe_wait_for_docker() {
  if [[ -z "${DOCKER_HOST:-}" ]]; then
    log "DOCKER_HOST unset (none mode): skipping Docker readiness wait"
    return 0
  fi

  log "waiting up to ${DOCKER_WAIT_SECONDS}s for Docker daemon at ${DOCKER_HOST}"
  wait_for_docker_ready "${DOCKER_WAIT_SECONDS}" \
    || fail "timed out waiting for Docker daemon readiness at ${DOCKER_HOST}"
}

# wait_for_externals_seeded waits until the provider has filled the shared externals
# volume (ADR-003). The provider writes the marker last, under a lock in the volume,
# so a tree with a marker is complete. The wait is needed although the provider seeds
# the volume before it creates the runner: the volume can be removed and created again
# in between. No-op when GARM_EXTERNALS_SEEDED_MARKER is unset (no externals cache).
# Fails on timeout, because the runner cannot work with a partial Node tree.
wait_for_externals_seeded() {
  local marker="${GARM_EXTERNALS_SEEDED_MARKER:-}"
  [[ -z "${marker}" ]] && return 0

  log "waiting up to ${EXTERNALS_WAIT_SECONDS}s for the externals seed marker ${marker}"
  local elapsed=0
  while [[ ! -e "${marker}" ]]; do
    (( elapsed >= EXTERNALS_WAIT_SECONDS )) \
      && fail "timed out waiting for the externals cache to be seeded (no marker after ${EXTERNALS_WAIT_SECONDS}s); refusing to start the runner against a half-seeded externals tree"
    sleep "${POLL_INTERVAL_SECONDS}"
    elapsed=$(( elapsed + POLL_INTERVAL_SECONDS ))
  done
  log "externals cache is fully seeded (${marker} present)"
}

# run_concurrent_waits backgrounds both waits and fails fast: as soon as
# either job fails, the other is killed rather than left to run out its own
# timeout.
run_concurrent_waits() {
  wait_for_credentials &
  local cred_pid=$!
  maybe_wait_for_docker &
  local docker_pid=$!

  local status=0
  wait -n || status=$?
  if (( status != 0 )); then
    kill "${cred_pid}" "${docker_pid}" 2>/dev/null || true
    exit "${status}"
  fi

  status=0
  wait -n || status=$?
  (( status != 0 )) && exit "${status}"
  return 0
}

# prepare_diag gives the runner user the diagnostic-logs volume (GARM_DIAG_DIR, set
# only when one is mounted, ADR-003), because a new volume is owned by root. The chown
# is not recursive: older logs already belong to the runner. Old logs are pruned by the
# provider, never here.
prepare_diag() {
  local dir="${GARM_DIAG_DIR:-}"
  [[ -z "${dir}" ]] && return 0
  mkdir -p "${dir}"
  chown "${RUNNER_USER}:${RUNNER_USER}" "${dir}"
  log "prepared diagnostic-logs dir ${dir} (owned by ${RUNNER_USER})"
}

# prepare_cache_dirs gives the runner user the pnpm store (npm_config_store_dir) and
# the toolcache (RUNNER_TOOL_CACHE), each skipped when its variable is unset (ADR-003).
# A new volume is owned by root when the image has no directory at its path, and
# `pnpm install` would then fail with EACCES. The chown is not recursive: the contents
# of a used volume already belong to the runner. Old entries are never pruned here.
prepare_cache_dirs() {
  local dir
  for dir in "${npm_config_store_dir:-}" "${RUNNER_TOOL_CACHE:-}"; do
    [[ -z "${dir}" ]] && continue
    mkdir -p "${dir}"
    chown "${RUNNER_USER}:${RUNNER_USER}" "${dir}"
    log "prepared cache dir ${dir} (owned by ${RUNNER_USER})"
  done
}

# prepare_dep_cache gives the runner user the dependency cache mount point
# (GARM_DEP_CACHE_DIR, set only when a deps volume is mounted, ADR-008). Every job of
# the repository can write this volume, so root touches only the mount point: it
# checks that the path is a directory and a mount point and chowns that directory
# alone, without following a symlink. It never creates, follows or repairs anything
# inside. The job-started pre-check (hooks/dep-cache.sh) creates the tool directories
# as the runner user and redirects a tool whose directory is damaged, so a path that
# fails a check here is logged and left alone, and the runner still starts.
prepare_dep_cache() {
  local dir="${GARM_DEP_CACHE_DIR:-}"
  [[ -z "${dir}" ]] && return 0
  if [[ -L "${dir}" || ! -d "${dir}" ]]; then
    log "WARNING: dependency cache ${dir} is not a directory; leaving it alone"
    return 0
  fi
  if ! command -v mountpoint >/dev/null 2>&1 || ! mountpoint -q -- "${dir}"; then
    log "WARNING: dependency cache ${dir} is not a mount point; leaving it alone"
    return 0
  fi
  if ! chown -h -- "${RUNNER_USER}:${RUNNER_USER}" "${dir}"; then
    log "WARNING: could not own dependency cache ${dir} as ${RUNNER_USER}; leaving it alone"
    return 0
  fi
  log "prepared dependency cache ${dir} (owned by ${RUNNER_USER})"
}

# dep_cache_conf_content prints the dependency cache settings file from the
# provider's GARM_DEP_CACHE_* variables: the header, then one key=value line each
# for the mount point, the tools, the tier, [dep_cache].untrusted and the two trust
# lists, in that order. A runner without a dependency cache gets the same lines
# with empty values. It fails when a value holds a line break, which would add a
# line of its own.
dep_cache_conf_content() {
  local line
  local lines=(
    "dir=${GARM_DEP_CACHE_DIR:-}"
    "tools=${GARM_DEP_CACHE_TOOLS:-}"
    "tier=${GARM_DEP_CACHE_TIER:-}"
    "untrusted=${GARM_DEP_CACHE_UNTRUSTED:-}"
    "trusted_events=${GARM_DEP_CACHE_TRUSTED_EVENTS:-}"
    "untrusted_actors=${GARM_DEP_CACHE_UNTRUSTED_ACTORS:-}"
  )
  for line in "${lines[@]}"; do
    case "${line}" in
      *$'\n'* | *$'\r'*) return 1 ;;
    esac
  done
  printf '%s\n' "${DEP_CACHE_CONF_HEADER}" "${lines[@]}"
}

# write_dep_cache_conf writes DEP_CACHE_CONF for the job-started trust gate, on every
# runner, with or without a dependency cache. The gate reads this file and never the
# environment, which a workflow could steer. The file is written before the runner
# starts and is root-owned and read-only in a root-owned directory, so no job can
# change it. The replacement is atomic. A failure stops the runner: the hooks would end
# every one of its jobs anyway.
write_dep_cache_conf() {
  local dir="${DEP_CACHE_CONF%/*}" content tmp
  content="$(dep_cache_conf_content)" \
    || fail "a GARM_DEP_CACHE_* variable holds a line break; refusing to write ${DEP_CACHE_CONF}"
  if [[ -L "${dir}" ]] || { [[ -e "${dir}" ]] && [[ ! -d "${dir}" ]]; }; then
    fail "${dir} is not a directory; cannot write the dependency cache settings"
  fi
  { mkdir -p -- "${dir}" && chown root:root -- "${dir}" && chmod 0755 -- "${dir}"; } \
    || fail "could not prepare ${dir} for the dependency cache settings"
  tmp="$(mktemp "${dir}/.dep-cache.conf.XXXXXX")" \
    || fail "could not create a temporary file in ${dir}"
  if ! { printf '%s\n' "${content}" >"${tmp}" && chown root:root -- "${tmp}" && chmod 0444 -- "${tmp}" \
    && mv -fT -- "${tmp}" "${DEP_CACHE_CONF}"; }; then
    rm -f -- "${tmp}"
    fail "could not write the dependency cache settings to ${DEP_CACHE_CONF}"
  fi
  log "wrote the dependency cache settings to ${DEP_CACHE_CONF}"
}

# refuse_replaced_hook FILE stops a runner with a dependency cache when FILE, the
# runner's .env, sets ACTIONS_RUNNER_HOOK_JOB_STARTED. The runner sets the variables in
# that file over the container's own, so an image built on this one could replace the
# hook with the trust gate where the provider cannot see it (ADR-008). It looks for the
# name anywhere in the file, and so does not depend on how the runner splits lines; a
# comment that sets the variable counts too. The runner also reads UTF-16, in which that
# search finds nothing, so a file with a NUL byte is refused as well. The errors do not
# name the variable: the provider's credential screen would withhold a name that long.
# No-op without a dependency cache.
refuse_replaced_hook() {
  local file="$1" name="ACTIONS_RUNNER_HOOK_JOB_STARTED" nuls rc=0
  [[ -n "${GARM_DEP_CACHE_DIR:-}" && -f "${file}" ]] || return 0
  nuls="$(LC_ALL=C tr -dc '\000' <"${file}" | wc -c)" || nuls=""
  [[ "${nuls}" =~ ^[[:space:]]*0$ ]] \
    || fail "${file} holds a NUL byte, as UTF-16 text does, or could not be read, so it cannot be checked for a job-started hook; save it as UTF-8 in the image, or use a pool without dep_cache"
  grep -qF -- "${name}=" "${file}" || rc=$?
  case "${rc}" in
    0) fail "${file} sets a job-started hook, which replaces the one with the dependency cache trust gate; remove that line from the image, or use a pool without dep_cache" ;;
    1) return 0 ;;
    *) fail "could not read ${file} to check it for a job-started hook" ;;
  esac
}

# raise_nofile_soft_limit raises the open-file soft limit to NOFILE_SOFT_TARGET, or to
# the hard limit when that is lower. Docker's usual soft limit of 1024 is too low for
# many bundlers, test runners and file watchers. gosu keeps the limit, so run.sh and
# every job step inherit it. A failure is logged and ignored.
raise_nofile_soft_limit() {
  local soft hard target
  soft="$(ulimit -Sn)"
  hard="$(ulimit -Hn)"

  if [[ "${soft}" == "unlimited" ]]; then
    log "open-file soft limit is already unlimited"
    return 0
  fi

  target="${NOFILE_SOFT_TARGET}"
  if [[ "${hard}" != "unlimited" ]] && (( hard < target )); then
    target="${hard}"
  fi
  if (( soft >= target )); then
    log "open-file soft limit is ${soft} (target ${target}); leaving it"
    return 0
  fi

  if ulimit -Sn "${target}" 2>/dev/null; then
    log "raised open-file soft limit from ${soft} to ${target} (hard limit ${hard})"
  else
    log "could not raise open-file soft limit from ${soft} to ${target}; continuing"
  fi
  return 0
}

# resolve_workdir mirrors the base image's own convention: an absolute
# RUNNER_WORKDIR is used as-is, a relative one is relative to RUNNER_DIR
# (which is also the entrypoint's cwd by the time this runs).
resolve_workdir() {
  local workdir="${RUNNER_WORKDIR:-_work}"
  case "${workdir}" in
    /*) printf '%s' "${workdir}" ;;
    *) printf '%s/%s' "${RUNNER_DIR}" "${workdir}" ;;
  esac
}

# prepare_workdir honors RUNNER_WORKDIR (always set per ADR-002) by ensuring
# the directory exists and is owned by the runner user, even in JIT mode where
# the actual job workdir is baked into the JIT config rather than read from
# this env var at run.sh startup.
prepare_workdir() {
  local workdir
  workdir="$(resolve_workdir)"
  mkdir -p "${workdir}"
  chown "${RUNNER_USER}:${RUNNER_USER}" "${workdir}"
}

# default_uv_cache_dir puts uv's cache on the workspace volume. uv hard-links packages
# from its cache into the job's environment, and a hard link cannot leave a mount, so
# with the cache in the home directory every package is stored twice. Not under _temp:
# a job may upload that directory, and the runner empties it file by file at job end.
default_uv_cache_dir() {
  [[ -z "${UV_CACHE_DIR:-}" ]] || return 0
  UV_CACHE_DIR="$(resolve_workdir)/.uv-cache"
  export UV_CACHE_DIR
}

# install_jit_credentials links the delivered credential files into the install dir. The
# files stay on the tmpfs, owned by the runner user, and only the links are on the
# writable layer (ADR-002).
install_jit_credentials() {
  log "linking JIT credential files from ${CRED_DIR} into ${RUNNER_DIR}"
  ln -sfn "${CRED_DIR}/runner" "${RUNNER_DIR}/.runner"
  ln -sfn "${CRED_DIR}/credentials" "${RUNNER_DIR}/.credentials"
  ln -sfn "${CRED_DIR}/credentials_rsaparams" "${RUNNER_DIR}/.credentials_rsaparams"
  prepare_workdir
}

# build_non_jit_url reconstructs the GitHub scope URL config.sh expects from
# GITHUB_URL (host only, per internal/spec/env.go's BuildRunnerEnv) plus
# whichever of RUNNER_ENTERPRISE / RUNNER_ORG+RUNNER_REPO / RUNNER_ORG the
# provider set for this entity scope.
build_non_jit_url() {
  local host="${GITHUB_URL:?GITHUB_URL is required}"
  host="${host%/}"

  if [[ -n "${RUNNER_ENTERPRISE:-}" ]]; then
    printf '%s/enterprises/%s' "${host}" "${RUNNER_ENTERPRISE}"
  elif [[ -n "${RUNNER_REPO:-}" ]]; then
    printf '%s/%s/%s' "${host}" "${RUNNER_ORG:?RUNNER_ORG is required with RUNNER_REPO}" "${RUNNER_REPO}"
  elif [[ -n "${RUNNER_ORG:-}" ]]; then
    printf '%s/%s' "${host}" "${RUNNER_ORG}"
  else
    fail "none of RUNNER_ENTERPRISE, RUNNER_ORG/RUNNER_REPO, or RUNNER_ORG set for non-JIT registration"
  fi
}

# own_runner_dir_as_runner lets config.sh write .runner and .credentials* as the runner
# user. It skips bin and externals: they are large, already belong to the runner, and a
# recursive chown would copy them into the writable layer.
own_runner_dir_as_runner() {
  chown "${RUNNER_USER}:${RUNNER_USER}" "${RUNNER_DIR}"
  find "${RUNNER_DIR}" -mindepth 1 -maxdepth 1 \
    ! -name bin ! -name externals \
    -exec chown -R "${RUNNER_USER}:${RUNNER_USER}" {} +
}

# run_config_sh runs config.sh as the runner user through gosu. Only with
# RUN_AS_ROOT=true does it run as root, with RUNNER_ALLOW_RUNASROOT=1, which config.sh
# requires for that (ADR-002).
#
# The first argument is the registration token; the rest go to config.sh. The
# token is set in the environment of that command and its children, where the
# runner reads it in place of --token and masks it in its logs. The entrypoint's
# own environment never has it. It must not be an argument: any
# user of the Docker host can read a process's command line, but only root and a
# user with the same UID and GID can read its environment.
#
# config.sh runs in the background because bash runs a trap during `wait`, but not
# until a foreground child has ended.
run_config_sh() {
  local token="$1" pid
  shift
  if [[ "${RUN_AS_ROOT:-false}" == "true" ]]; then
    log "RUN_AS_ROOT=true: running config.sh as $(id -un) with RUNNER_ALLOW_RUNASROOT=1"
    RUNNER_ALLOW_RUNASROOT=1 ACTIONS_RUNNER_INPUT_TOKEN="${token}" ./config.sh "$@" &
    pid=$!
  else
    require_gosu
    log "running config.sh as ${RUNNER_USER} via gosu"
    ACTIONS_RUNNER_INPUT_TOKEN="${token}" gosu "${RUNNER_USER}" ./config.sh "$@" &
    pid=$!
  fi
  wait "${pid}"
}

# move_non_jit_credentials_to_tmpfs moves the credential files that config.sh wrote onto
# the tmpfs and leaves symlinks, as in install_jit_credentials. The file header says why
# they are not linked before config.sh. It runs as root, and mv keeps the runner user as
# the owner, so the runner can read them. A file that config.sh did not write is skipped.
move_non_jit_credentials_to_tmpfs() {
  local f bare
  for f in .runner .credentials .credentials_rsaparams; do
    # ${f#.} strips the leading dot to the tmpfs bare name (runner, etc.).
    bare="${f#.}"
    if [[ -e "${RUNNER_DIR}/${f}" ]]; then
      mv -f "${RUNNER_DIR}/${f}" "${CRED_DIR}/${bare}"
      ln -sfn "${CRED_DIR}/${bare}" "${RUNNER_DIR}/${f}"
    fi
  done
}

# scrub_non_jit_credentials removes the credential files, in the install dir and on the
# tmpfs, and the registration token file, which is still there when the failure came
# before it was read and deleted. Only the two trap handlers below call it.
scrub_non_jit_credentials() {
  local f
  for f in .runner .credentials .credentials_rsaparams; do
    # ${f#.} strips the leading dot to the tmpfs bare name (runner, etc.).
    rm -f "${RUNNER_DIR}/${f}" "${CRED_DIR}/${f#.}"
  done
  rm -f "${CRED_DIR}/${REGISTRATION_TOKEN_FILE}"
}

# scrub_non_jit_credentials_on_failure is the EXIT trap of the non-JIT registration. It
# keeps the exit status, so GARM sees a failed registration as failed.
#
# It is not enough for a signal. Bash runs the EXIT trap then too, but $? is the status
# of the last command, which can be 0, and this function would remove nothing. The
# handler below gives a signal a defined scrub, log line and exit status.
scrub_non_jit_credentials_on_failure() {
  local code=$?
  if (( code == 0 )); then
    return 0
  fi
  scrub_non_jit_credentials
  log "non-JIT registration failed (exit ${code}); scrubbed credential-pattern files and the registration token"
  return "${code}"
}

# scrub_non_jit_credentials_on_signal is the HUP, INT and TERM trap of the non-JIT
# registration. It exits with 128 plus the signal number, and clears the traps first so
# that the EXIT trap does not run after it.
scrub_non_jit_credentials_on_signal() {
  local signum="$1"
  trap - EXIT HUP INT TERM
  scrub_non_jit_credentials
  log "received signal ${signum} during non-JIT registration; scrubbed credential-pattern files and the registration token"
  exit "$(( 128 + signum ))"
}

# install_non_jit_registration registers the runner with config.sh, always with
# --disableupdate, because the image is managed by digest (ADR-002). It deletes the
# token file before anything else runs: jobs run as the file's owner, and the token can
# register further runners in the scope. After that the token is only in an unexported
# shell variable and, while config.sh runs, in the environment of config.sh.
install_non_jit_registration() {
  # Declared apart from their assignments so a failing $(...) is handled
  # explicitly below, instead of aborting under `set -e` without a message.
  local token url
  local token_file="${CRED_DIR}/${REGISTRATION_TOKEN_FILE}"

  # Set before the token is read, so that a failure or signal between the read and the
  # removal still removes it. Cleared after the move, which keeps the credentials.
  trap scrub_non_jit_credentials_on_failure EXIT
  trap 'scrub_non_jit_credentials_on_signal 1' HUP
  trap 'scrub_non_jit_credentials_on_signal 2' INT
  trap 'scrub_non_jit_credentials_on_signal 15' TERM

  # A missing, unreadable or empty token, or a file that cannot be removed, stops the
  # runner, so that no job can find the token.
  [[ -f "${token_file}" ]] \
    || fail "registration token ${token_file} is missing"
  token="$(cat "${token_file}")" \
    || fail "could not read the registration token ${token_file}"
  rm -f -- "${token_file}" \
    || fail "could not remove the registration token ${token_file} after reading it"
  [[ -n "${token}" ]] \
    || fail "registration token ${token_file} was empty"

  url="$(build_non_jit_url)"

  local args=(
    --unattended
    --url "${url}"
    --name "${RUNNER_NAME:?RUNNER_NAME is required}"
    --work "${RUNNER_WORKDIR:-_work}"
    --disableupdate
  )
  [[ -n "${RUNNER_GROUP:-}" ]] && args+=(--runnergroup "${RUNNER_GROUP}")
  [[ -n "${RUNNER_LABELS:-}" ]] && args+=(--labels "${RUNNER_LABELS}")
  [[ "${RUNNER_NO_DEFAULT_LABELS:-false}" == "true" ]] && args+=(--no-default-labels)
  [[ "${RUNNER_EPHEMERAL:-false}" == "true" ]] && args+=(--ephemeral)

  own_runner_dir_as_runner

  log "registering runner via config.sh (non-JIT)"
  run_config_sh "${token}" "${args[@]}"
  move_non_jit_credentials_to_tmpfs
  trap - EXIT HUP INT TERM

  prepare_workdir
}

# job_path HOME prints the PATH of the runner and its job steps: the USER_BIN_DIRS in HOME,
# then the container's own PATH.
job_path() {
  local dir path=""
  for dir in "${USER_BIN_DIRS[@]}"; do
    path+="$1/${dir}:"
  done
  printf '%s%s' "${path}" "${PATH}"
}

# exec_as_runner drops root through gosu, unless RUN_AS_ROOT=true, and execs the runner,
# so that it receives signals directly.
#
# Only the runner user gets job_path, through env after gosu has dropped root. A job can
# write to its home, so root must not look for a command there: not this script, not
# gosu, and not a job that runs as root.
exec_as_runner() {
  if [[ "${RUN_AS_ROOT:-false}" == "true" ]]; then
    log "RUN_AS_ROOT=true: running as $(id -un)"
    exec "$@"
  fi

  require_gosu
  local home path="${PATH}"
  home="$(getent passwd "${RUNNER_USER}" | cut -d: -f6 || true)"
  if [[ "${home}" == /* ]]; then
    path="$(job_path "${home}")"
  else
    log "WARNING: ${RUNNER_USER} has no home directory; its tool directories are not on PATH"
  fi
  log "dropping privileges to ${RUNNER_USER} via gosu"
  exec gosu "${RUNNER_USER}" env PATH="${path}" "$@"
}

main() {
  cd "${RUNNER_DIR}"

  run_concurrent_waits

  # Trust the CA bundle set in GARM before anything connects to GitHub.
  install_ca_bundle

  # Before root is dropped: the runner inherits the limit, and the rest needs root.
  raise_nofile_soft_limit
  ensure_docker_socket_group
  prepare_diag
  prepare_cache_dirs
  prepare_dep_cache

  # Both must come before the runner, and so any job, starts (ADR-008).
  refuse_replaced_hook "${RUNNER_DIR}/.env"
  write_dep_cache_conf

  if [[ "${JIT_CONFIG_ENABLED:-false}" == "true" ]]; then
    install_jit_credentials
  else
    install_non_jit_registration
  fi

  default_uv_cache_dir

  # run.sh starts Node from this volume.
  wait_for_externals_seeded

  exec_as_runner ./run.sh
}

# Tests source this file to call single functions.
if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
  main "$@"
fi
