#!/usr/bin/env bash
#
# scripts/live-gate.sh - end-to-end real-job gate for garm-provider-docker.
#
# Points the provider at a real GARM instance and a throwaway test
# repository running a trivial echo workflow, and walks the full
# lifecycle - CreateInstance -> JIT registration -> job runs ->
# DeleteInstance -> runner confirmed gone from GitHub - while checking the
# headline safety property (no host Docker socket, no GARM credentials, no
# GitHub App key visible on the runner) and the two ADR-002 verification
# items (exec-tar-into-tmpfs credential delivery, actions/runner
# symlink-compat) along the way.
#
# v0.2.0 is the recorded failing baseline against GARM v0.2.x. An end-to-end
# pass is claimed for a published release only once its release asset passes
# this gate in release mode. The default release is v0.2.13, a pin that is not
# necessarily the newest: its code passed as a local build at c409929, but its
# release asset has no recorded run yet (docs/live-gate-runs.md). The last release asset recorded
# is v0.2.5, on the Ubuntu 26.04 runner image with both variants. Older
# releases passed older revisions of the gate: v0.2.4 the revision before the
# registry mirror check, v0.2.3 the revision before the
# shared-network-namespace and published-port checks, v0.2.2 the revision
# before --runner-image was added, and v0.2.1 an earlier revision (it fails
# the IPv6 checks added for v0.2.2). For an unpublished release use
# --from-source. The script keeps dind_mode=none as its own default (the
# smallest, most portable slice). DinD is a deliberate operator opt-in:
# privileged-sidecar is the optional --dind variant, and sysbox-runc is not
# covered (see docs/live-gate.md).
#
# See docs/live-gate.md for the full runbook: prerequisites, what each check
# proves, and a troubleshooting table, and docs/live-gate-runs.md for recorded
# results. This script only prints instructions and runs read-mostly checks;
# it never modifies GARM's own config or your
# GitHub repository for you - those steps are always a manual, confirmed
# action, by design.
#
# Two modes (see PROVIDER_SOURCE below):
#   release    (default) Downloads the published vX.Y.Z release binary for
#               this host's OS/arch, verifies it against the release's
#               SHA256SUMS, and pins runner_image to the published
#               ghcr.io/tzuh-hsu/garm-runner-<RUNNER_IMAGE_NAME> image
#               (garm-runner-noble by default) BY DIGEST
#               (resolved at run time via `docker buildx imagetools
#               inspect`) - so this run validates exactly what a real
#               operator installs, with digest-pin enforcement left ON
#               (no allow_unpinned_runner_image).
#   source     Builds the provider binary and the runner image from this
#               checkout: a local `go build`, a local `docker build` of
#               runner-images/noble (or runner-images/resolute with
#               --runner-image resolute), and
#               allow_unpinned_runner_image=true (required for a mutable
#               local tag). For development against uncommitted changes.
#               With LOCAL_PROVIDER_BIN and LOCAL_PROVIDER_SHA256 (see
#               below) the `go build` is skipped: that pre-built binary is
#               staged instead, after its sha256 matches, and only the
#               runner image is built here. For a host without a Go
#               toolchain.
#
# A third combination is a variant of release mode: a LOCAL provider binary
# gated against the PUBLISHED runner image. Set LOCAL_PROVIDER_BIN and
# LOCAL_PROVIDER_SHA256 (see below) and preflight stages that binary instead
# of downloading the release asset, after checking it against the expected
# sha256 (it is never run unverified). Everything else stays release mode, in
# particular the digest-pinned runner_image. It is meant for a pre-tag gate
# on a host where building the runner image is not acceptable.
#
# Two dispatch targets (see GARM_TARGET below):
#   scaleset   (default) Creates a GARM SCALE SET: GARM long-polls GitHub's
#               message queue for jobs, so NO inbound webhook is needed and
#               the GARM host can sit behind a NAT. The workflow targets the
#               scale set by NAME in `runs-on`. Provider JIT delivery is
#               forced on for scale sets.
#   pool       Creates a webhook-driven pool. Needs
#               GitHub to be able to reach GARM's webhook endpoint.
#
# Two topology variants (see GATE_VARIANT below):
#   none       (default) dind_mode=none: the smallest, most portable slice.
#   dind       Optional: allowed_dind_modes=["none","privileged-sidecar"], a
#               "dind" flavor (runner 6GiB / dind 4GiB), extra_specs that
#               select privileged-sidecar, and a test workflow that runs
#               `docker run` and `docker build` inside the job. NOTE:
#               privileged-sidecar runs a Privileged=true daemon on this
#               host (ADR-001 "Residual risk") - use a disposable VM.
#               With GATE_REGISTRY_MIRROR set (see below) it also checks the
#               sidecar's registry mirror (opt-in; docs/live-gate.md).
#
# One more opt-in variant, --non-jit (GATE_NON_JIT=1, requires --pool), gates
# the non-JIT registration path, which scale sets never reach because GARM
# forces JIT for them. It uses a pool on an ADDITIONAL [[provider]] entry
# (PROVIDER_NAME, default docker_gate_nonjit) that sets disable_jit_config =
# true, and the pool keeps min-idle-runners 1: GARM's own loop then creates
# the runner without any webhook, and that idle runner pulls the queued job
# from GitHub, so a host behind a NAT works. Step 4 requires the runner to
# have JIT disabled and /run/garm/registration-token to be gone once it has
# registered. Not combinable with --dind. See docs/live-gate.md.
#
# A third opt-in variant, --exit-report (GATE_EXIT_REPORT=1, scale set only),
# gates the report of a runner that exits before it listens for jobs (since
# v0.3.0). Its scale set keeps min-idle-runners 1 and passes one variable that
# makes the runner image's entrypoint fail right after the credentials arrive,
# so no job, workflow or special image is needed. Step 4 requires the exit code
# and the last output in GARM and in the provider's log. Not combinable with
# --pool, --dind or --non-jit. See docs/live-gate.md.
#
# Assumptions:
#   - You are on a Linux Docker host (or macOS + Docker Desktop),
#     linux/amd64 or linux/arm64.
#   - A GARM server is ALREADY RUNNING and reachable, with garm-cli
#     installed and authenticated against it (docs/live-gate.md).
#   - You have already registered a throwaway GitHub repository with GARM
#     (`garm-cli repo add ...`) to point the demo pool at.
#
# Secrets: this script never reads, generates, or prints a GitHub PAT/App
# key, a GARM API token, or a runner bearer token. garm-cli's own stored
# profile supplies GARM authentication; nothing sensitive is ever passed on
# argv or committed to an env var this script echoes. `verify` compares the
# runner's credential files with its environment inside the runner container and
# gets back only variable names, file names and lengths.
#
# Usage:
#   scripts/live-gate.sh [-y|--yes] [--from-source] [--version vX.Y.Z] [--pool] [--dind]
#                      [--non-jit] [--exit-report] [--runner-image noble|resolute] [COMMAND]
#
# COMMAND (default: all):
#   preflight   Step 0: environment checks; obtain the provider binary +
#               runner image (release: download+verify / resolve digest;
#               source: build both locally); generate a demo provider
#               config.toml; smoke-test the binary against it; install
#               the binary, config, gate-modes (and the --from-source
#               runner image tag) only after every step succeeded
#   config      Step 1: print the config.toml [[provider]] snippet to
#               register with GARM, and pause for confirmation
#   pool        Step 2: print the garm-cli scaleset add (or, with --pool,
#               pool add) command for your test repo, and pause for
#               confirmation
#   watch       Step 3: watch docker ps / garm-cli runner list; print the
#               sample workflow yaml to trigger
#   verify      Step 4 (a-d): PASS/FAIL checks against the live runner
#               container, job network, and workspace volume
#   postjob     Step 4 (e): PASS/FAIL checks after the job has finished
#   cleanup     Print manual cleanup commands
#   all         Run every step above, in order
#
# Flags:
#   -y, --yes       Auto-confirm every pause (non-interactive)
#   --from-source   Build the provider binary and runner image from this
#                   checkout instead of using a published release
#                   (equivalent to PROVIDER_SOURCE=source)
#   --version vX.Y.Z
#                   Release to validate in the default "release" mode
#                   (equivalent to PROVIDER_VERSION=vX.Y.Z). Ignored with
#                   --from-source. Default: v0.2.13
#   --pool          Dispatch via a webhook-driven pool instead of a scale set
#                   (equivalent to GARM_TARGET=pool)
#   --dind          Run the DinD variant (privileged-sidecar) instead of
#                   dind_mode=none (equivalent to GATE_VARIANT=dind)
#   --non-jit       Gate the non-JIT registration path through a pool on a
#                   separate [[provider]] entry with disable_jit_config =
#                   true (equivalent to GATE_NON_JIT=1). Requires --pool;
#                   not combinable with --dind.
#   --exit-report   Gate the report of a runner that exits before it listens
#                   for jobs (equivalent to GATE_EXIT_REPORT=1). Scale set
#                   only; not combinable with --dind or --non-jit. Needs a
#                   provider from v0.3.0 on; verify skips an older release.
#   --runner-image noble|resolute
#                   Runner image to gate: the Ubuntu 24.04 image (default)
#                   or the Ubuntu 26.04 one (equivalent to
#                   RUNNER_IMAGE_NAME=...). Release mode needs a release
#                   that publishes that image (garm-runner-resolute exists
#                   from v0.2.3 on).
#   -h, --help      Show usage
#
# Environment variables (all optional unless noted - see docs/live-gate.md):
#   GARM_URL              Base URL of the running GARM server. Informational
#                          only (Step 0 reachability probe); garm-cli itself
#                          authenticates via its own stored profile.
#                          Default: http://localhost:8080
#   REPO                  GARM repo identifier (UUID from `garm-cli repo
#                          list`, or "owner/name") of the THROWAWAY test
#                          repository. Required for pool/watch/all.
#   PROVIDER_SOURCE       "release" (default) or "source" - see the two
#                          modes above. --from-source sets this to "source".
#   PROVIDER_VERSION      The vX.Y.Z release to download and validate in
#                          "release" mode (also selects the
#                          ghcr.io/tzuh-hsu/garm-runner-<RUNNER_IMAGE_NAME>
#                          tag whose digest gets resolved). Ignored in
#                          "source" mode.
#                          Default: v0.2.13
#   LOCAL_PROVIDER_BIN, LOCAL_PROVIDER_SHA256
#                          Optional, and only together: the absolute path of a
#                          pre-built provider binary (executable, for this
#                          host's OS/arch) and the lowercase hex sha256 you
#                          expect it to have. Preflight copies the file into
#                          its private staging directory, hashes the COPY and
#                          dies on any mismatch (the binary is never run
#                          unverified), then stages it instead of obtaining
#                          one itself. Works in both modes:
#                          - "release" mode: replaces the release asset and
#                            its SHA256SUMS download. PROVIDER_VERSION then
#                            only selects the published runner image tag whose
#                            digest is pinned (digest-pin enforcement stays
#                            ON); that release need not publish a binary yet.
#                          - "source" mode (--from-source): replaces the local
#                            `go build`, so the host needs no Go toolchain
#                            (cross-compile the binary elsewhere). The runner
#                            image is still built locally and
#                            allow_unpinned_runner_image stays true.
#                          The generated config and the preflight summary say a
#                          local binary was used, and the expected sha256 is
#                          remembered with the other modes (the path is not).
#                          A result recorded from such a run must name the
#                          commit the binary was built from and its sha256
#                          (docs/live-gate.md).
#   GARM_TARGET           "scaleset" (default) or "pool" - see above.
#   GATE_VARIANT          "none" (default) or "dind" - see above.
#   GATE_NON_JIT          "0" (default) or "1": the --non-jit variant (see
#                          above); needs GARM_TARGET=pool. Remembered with the
#                          other modes. With it set, PROVIDER_NAME defaults to
#                          docker_gate_nonjit and POOL_TAGS to garm-gate-nonjit.
#   GATE_EXIT_REPORT      "0" (default) or "1": the --exit-report variant (see
#                          above); needs GARM_TARGET=scaleset. Remembered with
#                          the other modes.
#   SCALESET_NAME         Scale set name (= the workflow's runs-on value).
#                          Default: garm-docker-gate-<6 random hex>, generated
#                          once and remembered in the config dir so every
#                          step agrees on it. Scale set labels/names cannot
#                          be changed after creation.
#   SCALESET_ID           GARM's scale set ID, for `scaleset runner list` and
#                          cleanup. Looked up by name from `garm-cli scaleset
#                          list` when unset.
#   POOL_ID               Pool mode only, REQUIRED for `verify` and `watch`
#                          unless GATE_INSTANCE is set: GARM's pool ID
#                          (`garm-cli pool list --repo ...`). The gate's
#                          runners are looked up in that pool
#                          (`garm-cli runner list <id>`); the repo's other
#                          pools are never treated as the gate's own.
#   GATE_INSTANCE         The GARM instance name (= the runner container's
#                          garm.docker/instance-name label) of THIS gate's
#                          runner; several names may be given, separated by
#                          commas or spaces. `verify` normally reads it from
#                          GARM's runner list for the gate's scale set or
#                          pool; set this to skip that lookup (it must then
#                          match exactly one container). `verify` and `watch`
#                          record every gate instance they see in the config
#                          dir, and `postjob` checks teardown of ALL of them
#                          (names given here are added to that set, but one
#                          that was never recorded and has nothing on this host
#                          is reported as unproven, not as torn down). The
#                          --dind sample workflow runs two jobs, each on its
#                          own ephemeral runner, so `postjob` requires 2
#                          instances there (1 otherwise) and fails if fewer
#                          are known. Every container, network and volume
#                          check is scoped to the gate's own instances, so
#                          the gate can share a Docker host with other GARM
#                          scale sets and pools. There is no "newest runner"
#                          fallback: zero or several matches is a failure.
#   DIND_IMAGE_SOURCE     Mutable reference whose digest is resolved and
#                          pinned as dind_image in the dind variant.
#                          Default: docker:dind
#   GATE_REGISTRY_MIRROR  Optional, dind variant only: a Docker Hub mirror the
#                          generated config passes to the sidecar as
#                          registry_mirrors, e.g. http://mirror.lan.example:5000
#                          (a bare http(s) origin). When set, the sample
#                          workflow gains a step asserting `docker info` lists
#                          the mirror, and `verify` checks the sidecar's
#                          dockerd flags, `docker info`, and that a pull of
#                          GATE_MIRROR_PULL_IMAGE is observed at the mirror.
#                          Needs a provider build that has registry_mirrors
#                          (preflight checks the config schema). Remembered
#                          with the other modes. Unset: no mirror check at all.
#   GATE_INSECURE_REGISTRY
#                          Optional, with GATE_REGISTRY_MIRROR: a host[:port]
#                          passed as insecure_registries. Leave it unset for an
#                          http:// mirror (dockerd needs no entry for one);
#                          set it for an https mirror with an untrusted
#                          certificate. Remembered with the other modes.
#   GATE_MIRROR_LOG_CONTAINER
#                          Optional: name of the mirror's container on this
#                          host. `verify` then checks its access log
#                          (docker logs --since just before the pull) for the
#                          pulled repository, the authoritative proof that the
#                          pull went through the mirror. Without it `verify`
#                          reads the mirror's /v2/_catalog instead. Not
#                          remembered; give it to the `verify` step.
#   GATE_MIRROR_PULL_IMAGE
#                          Docker Hub official image (name:tag) that `verify`
#                          pulls through the mirror. Default: nginx:alpine-slim
#   PROVIDER_NAME        Name this provider is registered under in GARM's
#                          config.toml [[provider]] section.
#                          Default: docker_demo (docker_gate_nonjit with
#                          --non-jit)
#   PROVIDER_INTERFACE_VERSION
#                         interface_version printed in Step 1's [[provider]]
#                          snippet: "v0.1.0" (default) or "v0.1.1". Keep
#                          v0.1.0 on GARM <= v0.2.1 (see step_config and
#                          docs/live-gate.md); switch to v0.1.1 once a GARM
#                          release includes cloudbase/garm#878.
#   PROVIDER_BIN_DIR      Directory the provider binary is downloaded/built
#                          into. Default: <repo>/bin
#   PROVIDER_CONFIG_DIR   Directory the generated demo provider config.toml
#                          is written into. Default: ${TMPDIR:-/tmp}/garm-provider-docker-demo
#   RUNNER_IMAGE_NAME     "noble" (default) or "resolute": which runner image
#                          (runner-images/<name>, ghcr.io/tzuh-hsu/garm-runner-<name>)
#                          the gate builds or pins. --runner-image sets it.
#   RUNNER_IMAGE_TAG      Local tag for the runner image build. "source"
#                          mode only. Default: garm-runner-<RUNNER_IMAGE_NAME>:demo
#   OS_ARCH               Runner OS architecture: "amd64" or "arm64".
#                          Auto-detected from `uname -m` when unset. If set,
#                          it must equal the host's architecture (the
#                          provider does no cross-architecture runner
#                          selection); the script exits otherwise. It
#                          selects the release binary asset in "release"
#                          mode.
#   POOL_TAGS             Comma-separated tags applied to the pool; matched
#                          by the sample workflow's runs-on.
#                          Default: docker,garm-demo (garm-gate-nonjit with
#                          --non-jit, so no other job lands on that pool)
#   POOL_IMAGE, POOL_FLAVOR
#                          Values for garm-cli pool add's required --image/
#                          --flavor flags. Informational only for this
#                          provider (see Step 2's own note).
#   WATCH_INTERVAL_SECONDS, WATCH_MAX_ITERATIONS
#                          Step 3 poll cadence and bounded loop length
#                          (0 = run until Ctrl+C). Defaults: 5, 120. With
#                          --exit-report they bound the wait in Step 4 instead.
#   POST_JOB_WAIT_SECONDS Step 4(e) bounded wait for GARM's DeleteInstance
#                          to remove the runner container. Default: 300.
set -uo pipefail

# Everything this script creates (state directories, the generated provider
# config GARM reads, the downloaded binary, the saved scale-set name) must not
# be writable by group or others: a group-writable provider config would let
# another account change runner_image. Hosts commonly default to umask 002, so
# set it explicitly instead of inheriting it.
umask 022

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# --- Configuration (env-overridable) ----------------------------------------

GARM_URL="${GARM_URL:-http://localhost:8080}"
REPO="${REPO:-}"

# Which modes the operator chose explicitly (env here, flags in the argument
# loop); the rest may be loaded from the modes saved by an earlier
# preflight (see load_saved_modes).
EXPL_PROVIDER_SOURCE="${PROVIDER_SOURCE:-}"
EXPL_PROVIDER_VERSION="${PROVIDER_VERSION:-}"
EXPL_PROVIDER_INTERFACE_VERSION="${PROVIDER_INTERFACE_VERSION:-}"
EXPL_GARM_TARGET="${GARM_TARGET:-}"
EXPL_GATE_VARIANT="${GATE_VARIANT:-}"
EXPL_RUNNER_IMAGE_NAME="${RUNNER_IMAGE_NAME:-}"
EXPL_GATE_REGISTRY_MIRROR="${GATE_REGISTRY_MIRROR:-}"
EXPL_GATE_INSECURE_REGISTRY="${GATE_INSECURE_REGISTRY:-}"
EXPL_LOCAL_PROVIDER_SHA256="${LOCAL_PROVIDER_SHA256:-}"
EXPL_GATE_NON_JIT="${GATE_NON_JIT:-}"
EXPL_GATE_EXIT_REPORT="${GATE_EXIT_REPORT:-}"
# The name and tag defaults depend on the --non-jit variant, which is only final
# once any saved modes are loaded; set_variant_defaults derives them then.
EXPL_PROVIDER_NAME="${PROVIDER_NAME:-}"
EXPL_POOL_TAGS="${POOL_TAGS:-}"

PROVIDER_SOURCE="${PROVIDER_SOURCE:-release}"
PROVIDER_VERSION="${PROVIDER_VERSION:-v0.2.13}"

# The checkout identity (git describe) that source-mode preflight built the
# binary and/or runner image from. It is a recorded value, not a mode the
# operator can choose: preflight stages it in gate-modes with the artifacts, and
# later steps label the run from it. Deliberately not read from the environment.
SOURCE_BUILD_ID=""

# A pre-built local binary (see the header; release or source mode): the path is
# used by preflight only; the expected sha256 is a remembered mode so later steps
# can still tell that a local binary is installed.
LOCAL_PROVIDER_BIN="${LOCAL_PROVIDER_BIN:-}"
LOCAL_PROVIDER_SHA256="${LOCAL_PROVIDER_SHA256:-}"

PROVIDER_NAME="${PROVIDER_NAME:-docker_demo}"
PROVIDER_INTERFACE_VERSION="${PROVIDER_INTERFACE_VERSION:-v0.1.0}"

PROVIDER_BIN_DIR="${PROVIDER_BIN_DIR:-${REPO_ROOT}/bin}"
PROVIDER_BIN="${PROVIDER_BIN_DIR}/garm-provider-docker"

# Fixed (but overridable) default so re-running this script points GARM at
# the same provider config path every time - see docs/live-gate.md.
PROVIDER_CONFIG_DIR="${PROVIDER_CONFIG_DIR:-${TMPDIR:-/tmp}/garm-provider-docker-demo}"
PROVIDER_CONFIG_FILE="${PROVIDER_CONFIG_DIR}/config.toml"

# "source" mode only: a mutable local dev tag, which is why "source" mode
# needs allow_unpinned_runner_image=true in the generated config (ADR-002/
# ADR-005; internal/config/config.go's validateDigestPinnedImage).
# "release" mode never uses this - it pins runner_image by digest instead.
# The runner image to gate: runner-images/<name> in "source" mode,
# ghcr.io/tzuh-hsu/garm-runner-<name> in "release" mode. RUNNER_IMAGE_TAG's
# default and RUNNER_IMAGE_REPO follow it; set_runner_image_vars derives them
# once the mode (possibly a saved one) is final.
RUNNER_IMAGE_NAME="${RUNNER_IMAGE_NAME:-noble}"
EXPL_RUNNER_IMAGE_TAG="${RUNNER_IMAGE_TAG:-}"
RUNNER_IMAGE_TAG=""

# The published runner image "release" mode resolves a digest for.
RUNNER_IMAGE_REPO=""

# The GitHub release this repo's own release.yml publishes assets to.
RELEASE_REPO_SLUG="TzuH-Hsu/garm-provider-docker"
RELEASE_BASE_URL="https://github.com/${RELEASE_REPO_SLUG}/releases/download"

POOL_TAGS="${POOL_TAGS:-docker,garm-demo}"

# Dispatch target and topology variant (see the header comment).
GARM_TARGET="${GARM_TARGET:-scaleset}"
GATE_VARIANT="${GATE_VARIANT:-none}"
# The non-JIT variant: a pool on its own [[provider]] entry with
# disable_jit_config = true, kept alongside the normal gate entry because scale
# sets always force JIT. Its defaults (see set_variant_defaults) keep the normal
# entry and every other pool out of its way.
GATE_NON_JIT="${GATE_NON_JIT:-0}"
readonly NON_JIT_PROVIDER_NAME=docker_gate_nonjit
readonly NON_JIT_POOL_TAG=garm-gate-nonjit
# The exit report variant: a scale set whose runner exits before it listens. The
# entrypoint runs `mkdir -p` on npm_config_store_dir under `set -e` after the
# credentials have arrived (runner-images/common/entrypoint.sh,
# prepare_cache_dirs), and no directory can exist below /dev/null, so it exits 1.
GATE_EXIT_REPORT="${GATE_EXIT_REPORT:-0}"
readonly EXIT_REPORT_EXTRA_SPECS='{"extra_env":{"npm_config_store_dir":"/dev/null/gate"}}'
# The provider's [logging] file in that variant.
PROVIDER_LOG_FILE="${PROVIDER_CONFIG_DIR}/provider.log"
SCALESET_NAME="${SCALESET_NAME:-}"
SCALESET_ID="${SCALESET_ID:-}"
POOL_ID="${POOL_ID:-}"
GATE_INSTANCE="${GATE_INSTANCE:-}"

# DinD variant only. dind_image must be digest-pinned like runner_image
# (internal/config/dind.go's validateDindMode), so a mutable reference is
# resolved to name@sha256:<digest> at preflight. The "dind" flavor carries the
# memory sizing; the extra_specs below select it plus privileged-sidecar
# (field names per internal/extraspecs/schema.json; privileged-sidecar must be
# within the config's allowed_dind_modes ceiling, which the generated config
# widens to exactly ["none", "privileged-sidecar"]).
DIND_IMAGE_SOURCE="${DIND_IMAGE_SOURCE:-docker:dind}"
readonly DIND_FLAVOR_NAME=dind
readonly DIND_RUNNER_MEMORY=6GiB
readonly DIND_DIND_MEMORY=4GiB
readonly DIND_EXTRA_SPECS='{"flavor":"dind","dind_mode":"privileged-sidecar"}'

# Registry mirror check (opt-in, dind variant only; docs/live-gate.md "Registry
# mirror check"). GATE_REGISTRY_MIRROR is written to the generated config as
# registry_mirrors (and GATE_INSECURE_REGISTRY, when set, as
# insecure_registries); verify then checks the sidecar's dockerd flags, that
# `docker info` in the job lists the mirror, and that a pull is observed at the
# mirror. Both are remembered with the other modes. Unset (the default) skips
# every one of those checks.
GATE_REGISTRY_MIRROR="${GATE_REGISTRY_MIRROR:-}"
GATE_INSECURE_REGISTRY="${GATE_INSECURE_REGISTRY:-}"
# Per-step options (not remembered): the mirror's container name on this host
# (enables the access-log check) and the Docker Hub official image the verify
# step pulls through the mirror. The default is a small image whose repository
# the sample workflow never pulls, so a cold mirror does not yet hold it.
GATE_MIRROR_LOG_CONTAINER="${GATE_MIRROR_LOG_CONTAINER:-}"
GATE_MIRROR_PULL_IMAGE="${GATE_MIRROR_PULL_IMAGE:-nginx:alpine-slim}"
# Allowlists (no quote, space, $, ;, &, |, backslash or newline, so a value is
# safe in the generated TOML/YAML and in a shell word): a bare http(s) origin
# with an optional port, and a host[:port].
readonly MIRROR_URL_RE='^https?://(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9][A-Za-z0-9.-]*)(:[0-9]{1,5})?/?$'
readonly SHA256_RE='^[0-9a-f]{64}$'
readonly INSECURE_HOST_RE='^(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9][A-Za-z0-9.-]*)(:[0-9]{1,5})?$'

# --image/--flavor are REQUIRED by `garm-cli pool add` but are provider-
# specific and, for THIS provider, purely informational: CreateInstance
# always uses the config's (or flavor's) runner_image and ignores
# bootstrap.Image entirely (internal/provider/create.go's ensureImage).
POOL_IMAGE="${POOL_IMAGE:-unused-by-this-provider}"
POOL_FLAVOR="${POOL_FLAVOR:-default}"

# Fixed by design, not env-overridable: this gate only needs one runner to
# ever exist at a time. OS_TYPE is fixed to linux - the only OS this
# provider supports (internal/provider/create.go's validatePlatform). Both
# linux/amd64 and linux/arm64 are supported; OS_ARCH below is
# auto-detected from the host (and must match it), not hardcoded to amd64.
readonly MIN_IDLE_RUNNERS=0
readonly MAX_RUNNERS=1
# The non-JIT variant keeps one idle runner instead: the gate host cannot
# receive GitHub webhooks, so a pool never creates a runner on demand, but GARM's
# own loop (ensureMinIdleRunners) creates an idle one without any webhook, and
# that runner pulls the queued job from GitHub itself.
readonly NON_JIT_MIN_IDLE_RUNNERS=1
# So does the exit report variant: GARM then creates the runner without a job.
readonly EXIT_REPORT_MIN_IDLE_RUNNERS=1
readonly OS_TYPE=linux

WATCH_INTERVAL_SECONDS="${WATCH_INTERVAL_SECONDS:-5}"
WATCH_MAX_ITERATIONS="${WATCH_MAX_ITERATIONS:-120}"
POST_JOB_WAIT_SECONDS="${POST_JOB_WAIT_SECONDS:-300}"
# Step 4(c) waits this long for a non-JIT runner to finish registering before it
# checks the tmpfs. Not configurable: a JIT runner never waits.
readonly NON_JIT_REGISTRATION_WAIT_SECONDS=60

ASSUME_YES=0
VERIFY_FAILED=0
# The checks of the current step that proved nothing, for its summary line.
NOT_CHECKED=""

# --- Small helpers -----------------------------------------------------------

log()  { printf '[demo] %s\n' "$*" >&2; }
warn() { printf '[demo][WARN] %s\n' "$*" >&2; }
die()  { printf '[demo][ERROR] %s\n' "$*" >&2; exit 1; }
ok()   { printf '  PASS  %s\n' "$*"; }
bad()  { printf '  FAIL  %s\n' "$*"; VERIFY_FAILED=1; }

# not_checked names a check that proved nothing (it was skipped, or its result was
# inconclusive). That does not fail the step, but its summary line must say so.
not_checked() { NOT_CHECKED="${NOT_CHECKED:+${NOT_CHECKED}, }$1"; }

# skip logs that check "$1" was skipped, with the reason "$2".
skip() { log "skipped the $1 check: $2"; not_checked "$1"; }

# log_summary prints the summary line of a verify step for "$1".
log_summary() {
  local rest="${NOT_CHECKED:+ NOT checked (see above): ${NOT_CHECKED}.}"
  if [[ "${VERIFY_FAILED}" -ne 0 ]]; then
    log "One or more checks FAILED for $1. See docs/live-gate.md's troubleshooting table.${rest}"
  elif [[ -n "${NOT_CHECKED}" ]]; then
    log "All other checks PASSED for $1.${rest}"
  else
    log "All checks PASSED for $1."
  fi
}

require_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "required command '$1' not found on PATH"
}

confirm() {
  local prompt="$1"
  log "${prompt}"
  if [[ "${ASSUME_YES}" == "1" ]]; then
    log "auto-confirmed (--yes)"
    return 0
  fi
  local _confirm_input
  read -r -p "[demo] Press Enter to continue once done (Ctrl+C to abort)... " _confirm_input || true
}

# tags_to_yaml_array turns a comma-separated tag list ("docker,garm-demo")
# into a YAML flow-sequence ("[docker, garm-demo]") for the sample
# workflow's runs-on.
tags_to_yaml_array() {
  local csv="$1" out="[" first=1 tag
  local -a parts
  IFS=',' read -ra parts <<< "${csv}"
  for tag in "${parts[@]}"; do
    # Quoted: tags/names are allowlisted to [A-Za-z0-9._-], so a plain double
    # quote is a complete YAML string escape, and it keeps tokens such as
    # true / null / 123 from being parsed as non-strings by GitHub Actions.
    if [[ "${first}" -eq 1 ]]; then
      out+="\"${tag}\""
      first=0
    else
      out+=", \"${tag}\""
    fi
  done
  out+="]"
  printf '%s' "${out}"
}

require_repo() {
  [[ -n "${REPO}" ]] || die "REPO is not set. export REPO=<garm-repo-id-or-owner/name> (see 'garm-cli repo list') and re-run."
}

# --- Input validation --------------------------------------------------------
#
# Every operator- or file-supplied value that reaches a printed copy-paste
# command, a generated file (TOML/YAML) or a docker/garm-cli invocation is
# checked against a strict allowlist here, so no value can carry shell
# metacharacters, quotes, newlines or arithmetic. The allowlists contain no
# quote, backslash, space, $, ;, &, |, <, >, backtick or newline, which also
# makes the values safe inside the generated TOML strings and YAML scalars.
# (Values derived from tool output - image digests - are format-checked where
# they are produced.)

readonly MAX_NAME_LEN=64

# require_format NAME VALUE ERE MAXLEN DESCRIPTION: dies unless VALUE matches
# ERE and is at most MAXLEN characters.
require_format() {
  local name="$1" value="$2" re="$3" max="$4" what="$5"
  if (( ${#value} > max )) || ! [[ "${value}" =~ ${re} ]]; then
    die "${name} is invalid (${what}; at most ${max} characters)"
  fi
}

# validate_inputs checks every env-overridable value used in a sink.
validate_inputs() {
  local name_re='^[A-Za-z0-9][A-Za-z0-9._-]*$'
  local path_re='^/[A-Za-z0-9._/+@-]*$'
  require_format PROVIDER_NAME "${PROVIDER_NAME}" '^[A-Za-z0-9][A-Za-z0-9_-]*$' "${MAX_NAME_LEN}" "letters, digits, '_' and '-'"
  require_format PROVIDER_VERSION "${PROVIDER_VERSION}" "${name_re}" "${MAX_NAME_LEN}" "letters, digits, '.', '_' and '-'"
  require_format PROVIDER_SOURCE "${PROVIDER_SOURCE}" '^(release|source)$' 16 "'release' or 'source'"
  require_format POOL_TAGS "${POOL_TAGS}" '^[A-Za-z0-9._-]+(,[A-Za-z0-9._-]+)*$' 256 "comma-separated tags of letters, digits, '.', '_' and '-'"
  require_format POOL_IMAGE "${POOL_IMAGE}" '^[A-Za-z0-9][A-Za-z0-9._:/@-]*$' 256 "letters, digits and '._:/@-'"
  require_format POOL_FLAVOR "${POOL_FLAVOR}" '^[A-Za-z0-9][A-Za-z0-9._-]*$' "${MAX_NAME_LEN}" "letters, digits, '.', '_' and '-'"
  require_format DIND_IMAGE_SOURCE "${DIND_IMAGE_SOURCE}" '^[A-Za-z0-9][A-Za-z0-9._:/-]*$' 256 "an image reference of letters, digits and '._:/-'"
  require_format RUNNER_IMAGE_TAG "${RUNNER_IMAGE_TAG}" '^[A-Za-z0-9][A-Za-z0-9._:/-]*$' 256 "an image tag of letters, digits and '._:/-'"
  require_format GARM_URL "${GARM_URL}" '^https?://[][A-Za-z0-9._:-]+(/[A-Za-z0-9._~/-]*)?$' 256 "an http(s) URL without credentials, query or special characters"
  require_format WATCH_INTERVAL_SECONDS "${WATCH_INTERVAL_SECONDS}" '^[0-9]{1,6}$' 6 "a non-negative integer"
  require_format WATCH_MAX_ITERATIONS "${WATCH_MAX_ITERATIONS}" '^[0-9]{1,6}$' 6 "a non-negative integer"
  require_format POST_JOB_WAIT_SECONDS "${POST_JOB_WAIT_SECONDS}" '^[0-9]{1,6}$' 6 "a non-negative integer"
  [[ -z "${REPO}" ]] || require_format REPO "${REPO}" '^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9._-]+)?$' 128 "a repo ID or owner/name of letters, digits, '.', '_', '-' and one '/'"
  [[ -z "${SCALESET_NAME}" ]] || require_format SCALESET_NAME "${SCALESET_NAME}" "${name_re}" "${MAX_NAME_LEN}" "letters, digits, '.', '_' and '-', starting with a letter or digit"
  [[ -z "${SCALESET_ID}" ]] || require_format SCALESET_ID "${SCALESET_ID}" '^[A-Za-z0-9][A-Za-z0-9-]*$' 64 "an ID of letters, digits and '-'"
  [[ -z "${POOL_ID}" ]] || require_format POOL_ID "${POOL_ID}" '^[A-Za-z0-9][A-Za-z0-9-]*$' 64 "an ID of letters, digits and '-'"
  [[ -z "${GATE_INSTANCE}" ]] || require_format GATE_INSTANCE "${GATE_INSTANCE}" '^[A-Za-z0-9][A-Za-z0-9._-]*([ ,]+[A-Za-z0-9][A-Za-z0-9._-]*)*$' 1024 "instance names of letters, digits, '.', '_' and '-' (each starting with a letter or digit), separated by commas or spaces"
  [[ -z "${LOCAL_PROVIDER_SHA256}" ]] || require_format LOCAL_PROVIDER_SHA256 "${LOCAL_PROVIDER_SHA256}" "${SHA256_RE}" 64 "64 lowercase hex characters"
  [[ -z "${LOCAL_PROVIDER_BIN}" ]] || require_format LOCAL_PROVIDER_BIN "${LOCAL_PROVIDER_BIN}" "${path_re}" 200 "an absolute path of letters, digits and '._/+@-' (no spaces)"
  [[ -z "${GATE_REGISTRY_MIRROR}" ]] || require_format GATE_REGISTRY_MIRROR "${GATE_REGISTRY_MIRROR}" "${MIRROR_URL_RE}" 256 "a bare http(s) origin such as http://mirror.lan.example:5000, with no path, credentials or query"
  [[ -z "${GATE_INSECURE_REGISTRY}" ]] || require_format GATE_INSECURE_REGISTRY "${GATE_INSECURE_REGISTRY}" "${INSECURE_HOST_RE}" 256 "a host[:port] such as mirror.lan.example:5000"
  [[ -z "${GATE_MIRROR_LOG_CONTAINER}" ]] || require_format GATE_MIRROR_LOG_CONTAINER "${GATE_MIRROR_LOG_CONTAINER}" "${name_re}" "${MAX_NAME_LEN}" "a container name of letters, digits, '.', '_' and '-'"
  require_format GATE_MIRROR_PULL_IMAGE "${GATE_MIRROR_PULL_IMAGE}" '^[a-z0-9][a-z0-9._-]*:[A-Za-z0-9][A-Za-z0-9._-]*$' 128 "a Docker Hub official image name:tag such as nginx:alpine-slim"
  require_format PROVIDER_BIN_DIR "${PROVIDER_BIN_DIR}" "${path_re}" 200 "an absolute path of letters, digits and '._/+@-' (no spaces; set PROVIDER_BIN_DIR explicitly if the checkout path contains other characters)"
  require_format PROVIDER_CONFIG_DIR "${PROVIDER_CONFIG_DIR}" "${path_re}" 200 "an absolute path of letters, digits and '._/+@-' (no spaces; set PROVIDER_CONFIG_DIR explicitly)"
  [[ "/${PROVIDER_BIN_DIR}/" != */../* && "/${PROVIDER_CONFIG_DIR}/" != */../* ]] \
    || die "PROVIDER_BIN_DIR / PROVIDER_CONFIG_DIR must not contain '..' segments"
}

# path_is_private succeeds when "$1" is a real (non-symlink) object of find(1)
# type "$2" (d or f) owned by the invoking user and writable by neither group
# nor others. Portable across Linux and macOS find.
path_is_private() {
  [[ -n "$(find "$1" -maxdepth 0 -type "$2" -user "$(id -u)" ! -perm -020 ! -perm -002 2>/dev/null)" ]]
}

# path_is_owned_regular succeeds when "$1" is a real (non-symlink) regular file
# owned by the invoking user, whatever its mode.
path_is_owned_regular() {
  [[ -n "$(find "$1" -maxdepth 0 -type f -user "$(id -u)" 2>/dev/null)" ]]
}

# check_private_dir dies when directory "$1" ("$2" names it) exists but is not
# a real directory owned by the invoking user and closed to group/others:
# another local account could otherwise pre-create or tamper with it (the
# default config dir lives under /tmp).
check_private_dir() {
  [[ -e "$1" || -L "$1" ]] || return 0
  path_is_private "$1" d \
    || die "$2 ($1) must be a real directory owned by you ($(id -un)) and not writable by group or others. Remove it or fix it (chmod go-w), or set $2 to a directory you own."
}

# ensure_private_dir creates directory "$1" ("$2" names it) when missing,
# enforces check_private_dir, and then normalizes it to mode "$3" whether it
# was just created or reused: a directory left at 0700 by an earlier run would
# otherwise pass the ownership/no-group-write check yet stay unreadable to a
# GARM service running under another account.
ensure_private_dir() {
  if [[ ! -e "$1" && ! -L "$1" ]]; then
    mkdir -p "$1" || die "could not create $1"
  fi
  check_private_dir "$1" "$2"
  chmod "$3" "$1" || die "could not set mode $3 on $1 ($2); fix it manually (chmod $3 $1)"
}

# set_runner_image_vars derives the runner image tag and repository from
# RUNNER_IMAGE_NAME (validated by validate_modes before it is used).
set_runner_image_vars() {
  RUNNER_IMAGE_TAG="${EXPL_RUNNER_IMAGE_TAG:-garm-runner-${RUNNER_IMAGE_NAME}:demo}"
  RUNNER_IMAGE_REPO="ghcr.io/tzuh-hsu/garm-runner-${RUNNER_IMAGE_NAME}"
}

# is_non_jit succeeds in the --non-jit variant.
is_non_jit() { [[ "${GATE_NON_JIT}" == "1" ]]; }

# is_exit_report succeeds in the --exit-report variant.
is_exit_report() { [[ "${GATE_EXIT_REPORT}" == "1" ]]; }

# set_variant_defaults derives the provider entry name and the pool tags, whose
# defaults depend on the variant: the non-JIT gate registers its own provider
# entry and a dedicated tag, so it never shares either with the normal gate. An
# explicit PROVIDER_NAME / POOL_TAGS always wins. It recomputes from the
# explicit values each time, so it is safe to call again after saved modes load.
set_variant_defaults() {
  if is_non_jit; then
    PROVIDER_NAME="${EXPL_PROVIDER_NAME:-${NON_JIT_PROVIDER_NAME}}"
    POOL_TAGS="${EXPL_POOL_TAGS:-${NON_JIT_POOL_TAG}}"
  else
    PROVIDER_NAME="${EXPL_PROVIDER_NAME:-docker_demo}"
    POOL_TAGS="${EXPL_POOL_TAGS:-docker,garm-demo}"
  fi
}

# validate_modes rejects an unknown GARM_TARGET / GATE_VARIANT /
# GATE_NON_JIT / GATE_EXIT_REPORT / PROVIDER_INTERFACE_VERSION /
# RUNNER_IMAGE_NAME early.
validate_modes() {
  case "${PROVIDER_INTERFACE_VERSION}" in
    v0.1.0|v0.1.1) ;;
    *) die "PROVIDER_INTERFACE_VERSION must be 'v0.1.0' or 'v0.1.1', got '${PROVIDER_INTERFACE_VERSION}'" ;;
  esac
  case "${GARM_TARGET}" in
    scaleset|pool) ;;
    *) die "GARM_TARGET must be 'scaleset' or 'pool', got '${GARM_TARGET}'" ;;
  esac
  case "${GATE_VARIANT}" in
    none|dind) ;;
    *) die "GATE_VARIANT must be 'none' or 'dind', got '${GATE_VARIANT}'" ;;
  esac
  case "${RUNNER_IMAGE_NAME}" in
    noble|resolute) ;;
    *) die "RUNNER_IMAGE_NAME must be 'noble' or 'resolute', got '${RUNNER_IMAGE_NAME}'" ;;
  esac
  case "${GATE_NON_JIT}" in
    0|1) ;;
    *) die "GATE_NON_JIT must be '0' or '1', got '${GATE_NON_JIT}'" ;;
  esac
  case "${GATE_EXIT_REPORT}" in
    0|1) ;;
    *) die "GATE_EXIT_REPORT must be '0' or '1', got '${GATE_EXIT_REPORT}'" ;;
  esac
  set_runner_image_vars
  set_variant_defaults
  validate_inputs
  check_private_dir "${PROVIDER_BIN_DIR}" PROVIDER_BIN_DIR
  check_private_dir "${PROVIDER_CONFIG_DIR}" PROVIDER_CONFIG_DIR
}

# validate_registry_gate rejects a registry-mirror setting outside the dind
# variant (the settings configure the sidecar's daemon, which only exists
# there). It runs once the effective variant is known, i.e. after any saved
# modes have been loaded.
validate_registry_gate() {
  if [[ -n "${GATE_REGISTRY_MIRROR}${GATE_INSECURE_REGISTRY}" && "${GATE_VARIANT}" != "dind" ]]; then
    die "GATE_REGISTRY_MIRROR / GATE_INSECURE_REGISTRY configure the DinD sidecar's daemon; use the dind variant (--dind)"
  fi
  if [[ -n "${GATE_INSECURE_REGISTRY}" && -z "${GATE_REGISTRY_MIRROR}" ]]; then
    die "GATE_INSECURE_REGISTRY is only used together with GATE_REGISTRY_MIRROR"
  fi
}

# validate_non_jit rejects a --non-jit combination that cannot work. It runs
# once the effective modes are final, i.e. after any saved modes have been
# loaded. A scale set always gets a JIT config from GARM, so the non-JIT
# registration path is reachable only through a pool; the DinD workflow needs two
# runners in turn, which the single idle runner of this variant does not model.
validate_non_jit() {
  is_non_jit || return 0
  [[ "${GARM_TARGET}" == "pool" ]] \
    || die "--non-jit (GATE_NON_JIT=1) needs a pool: scale sets always force JIT, so the non-JIT registration path is only reachable through a pool. Add --pool."
  [[ "${GATE_VARIANT}" == "none" ]] \
    || die "--non-jit cannot be combined with --dind: the DinD workflow runs two jobs on two runners, the non-JIT gate keeps exactly one"
}

# validate_exit_report rejects an --exit-report combination that cannot work. It
# runs once the effective modes are final. The provider reports only JIT runners,
# which a scale set always creates, and this variant's runner never takes a job,
# so there is nothing for the other variants to check.
validate_exit_report() {
  is_exit_report || return 0
  [[ "${GARM_TARGET}" == "scaleset" && "${GATE_VARIANT}" == "none" && "${GATE_NON_JIT}" == "0" ]] \
    || die "--exit-report (GATE_EXIT_REPORT=1) needs the default scale set and cannot be combined with --pool, --dind or --non-jit: its runner exits on purpose and never runs a job"
}

# validate_local_provider checks the LOCAL_PROVIDER_BIN / LOCAL_PROVIDER_SHA256
# pair. It runs for preflight and all only (the commands that obtain the
# binary); later steps just use the remembered LOCAL_PROVIDER_SHA256. Neither
# or both must be set. The pair works in both modes: in release mode it replaces
# the release download, in source mode (--from-source) the local `go build`.
validate_local_provider() {
  if [[ -z "${LOCAL_PROVIDER_BIN}" && -z "${LOCAL_PROVIDER_SHA256}" ]]; then
    return 0
  fi
  [[ -n "${LOCAL_PROVIDER_BIN}" && -n "${LOCAL_PROVIDER_SHA256}" ]] \
    || die "LOCAL_PROVIDER_BIN and LOCAL_PROVIDER_SHA256 must be set together (the binary is only used after its sha256 matches the expected value)"
  [[ "/${LOCAL_PROVIDER_BIN}/" != */../* ]] \
    || die "LOCAL_PROVIDER_BIN must not contain '..' segments"
  [[ -f "${LOCAL_PROVIDER_BIN}" && -r "${LOCAL_PROVIDER_BIN}" && -x "${LOCAL_PROVIDER_BIN}" ]] \
    || die "LOCAL_PROVIDER_BIN (${LOCAL_PROVIDER_BIN}) must be an existing, readable, executable regular file"
}

# --- Saved modes -------------------------------------------------------------
#
# The selected modes are remembered in $PROVIDER_CONFIG_DIR/gate-modes so the
# documented single-step flow (preflight, then pool, watch, verify, ...) in
# separate invocations keeps using the same source, version, dispatch target,
# variant and interface version. Format: KEY=value lines, parsed WITHOUT
# sourcing or eval, keys and values strictly allowlisted.

readonly MODE_KEYS="PROVIDER_SOURCE PROVIDER_VERSION GARM_TARGET GATE_VARIANT PROVIDER_INTERFACE_VERSION RUNNER_IMAGE_NAME GATE_REGISTRY_MIRROR GATE_INSECURE_REGISTRY LOCAL_PROVIDER_SHA256 GATE_NON_JIT GATE_EXIT_REPORT SOURCE_BUILD_ID"

modes_file() { printf '%s/gate-modes' "${PROVIDER_CONFIG_DIR}"; }

# mode_value_valid KEY VALUE succeeds when VALUE is allowed for KEY.
mode_value_valid() {
  case "$1" in
    PROVIDER_SOURCE)            [[ "$2" =~ ^(release|source)$ ]] ;;
    PROVIDER_VERSION)           (( ${#2} <= MAX_NAME_LEN )) && [[ "$2" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] ;;
    GARM_TARGET)                [[ "$2" =~ ^(scaleset|pool)$ ]] ;;
    GATE_VARIANT)               [[ "$2" =~ ^(none|dind)$ ]] ;;
    GATE_NON_JIT)               [[ "$2" =~ ^[01]$ ]] ;;
    GATE_EXIT_REPORT)           [[ "$2" =~ ^[01]$ ]] ;;
    SOURCE_BUILD_ID)            (( ${#2} <= MAX_NAME_LEN )) && [[ "$2" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] ;;
    PROVIDER_INTERFACE_VERSION) [[ "$2" =~ ^v0\.1\.[01]$ ]] ;;
    RUNNER_IMAGE_NAME)          [[ "$2" =~ ^(noble|resolute)$ ]] ;;
    # These two may be empty (the mirror check is opt-in).
    GATE_REGISTRY_MIRROR)       (( ${#2} <= 256 )) && { [[ -z "$2" ]] || [[ "$2" =~ ${MIRROR_URL_RE} ]]; } ;;
    GATE_INSECURE_REGISTRY)     (( ${#2} <= 256 )) && { [[ -z "$2" ]] || [[ "$2" =~ ${INSECURE_HOST_RE} ]]; } ;;
    # May be empty (a local provider binary is opt-in).
    LOCAL_PROVIDER_SHA256)      [[ -z "$2" ]] || [[ "$2" =~ ${SHA256_RE} ]] ;;
    *) return 1 ;;
  esac
}

# explicit_mode_value prints the value the operator chose explicitly for KEY
# (empty when none).
explicit_mode_value() {
  case "$1" in
    PROVIDER_SOURCE)            printf '%s' "${EXPL_PROVIDER_SOURCE}" ;;
    PROVIDER_VERSION)           printf '%s' "${EXPL_PROVIDER_VERSION}" ;;
    GARM_TARGET)                printf '%s' "${EXPL_GARM_TARGET}" ;;
    GATE_VARIANT)               printf '%s' "${EXPL_GATE_VARIANT}" ;;
    GATE_NON_JIT)               printf '%s' "${EXPL_GATE_NON_JIT}" ;;
    GATE_EXIT_REPORT)           printf '%s' "${EXPL_GATE_EXIT_REPORT}" ;;
    PROVIDER_INTERFACE_VERSION) printf '%s' "${EXPL_PROVIDER_INTERFACE_VERSION}" ;;
    RUNNER_IMAGE_NAME)          printf '%s' "${EXPL_RUNNER_IMAGE_NAME}" ;;
    GATE_REGISTRY_MIRROR)       printf '%s' "${EXPL_GATE_REGISTRY_MIRROR}" ;;
    GATE_INSECURE_REGISTRY)     printf '%s' "${EXPL_GATE_INSECURE_REGISTRY}" ;;
    LOCAL_PROVIDER_SHA256)      printf '%s' "${EXPL_LOCAL_PROVIDER_SHA256}" ;;
  esac
}

# stage_modes writes the effective modes (called by preflight and all) to
# STAGE_MODES, a file in the config staging directory; publish_staged_artifacts
# renames it to modes_file() together with the binary and config, so every
# fallible write happens before anything live is replaced.
stage_modes() {
  local key content=""
  for key in ${MODE_KEYS}; do
    # PROVIDER_VERSION is ignored in source mode, so it is not remembered
    # there (the default would read as the version that was gated).
    [[ "${key}" == PROVIDER_VERSION && "${PROVIDER_SOURCE}" == "source" ]] && continue
    # SOURCE_BUILD_ID only exists for a source-mode preflight; release-mode
    # files stay exactly as they were.
    [[ "${key}" == SOURCE_BUILD_ID && ( "${PROVIDER_SOURCE}" != "source" || -z "${SOURCE_BUILD_ID}" ) ]] && continue
    content+="${key}=${!key}"$'\n'
  done
  STAGE_MODES="${STAGE_CFG_DIR}/gate-modes"
  if ! printf '%s' "${content}" > "${STAGE_MODES}" || ! chmod 0600 "${STAGE_MODES}"; then
    die "could not stage ${STAGE_MODES}"
  fi
}

# load_saved_modes applies the modes saved by an earlier preflight to every
# mode the operator did not choose explicitly, and dies when an explicit
# choice conflicts with the saved one (never silently switching modes).
load_saved_modes() {
  local f key line k v expl cur
  f="$(modes_file)"
  [[ -e "${f}" || -L "${f}" ]] || return 0
  path_is_owned_regular "${f}" \
    || die "${f} must be a regular file owned by you (not a symlink). Remove it and re-run."
  if ! path_is_private "${f}" f; then
    chmod 0600 "${f}" || die "could not set mode 0600 on ${f}; remove it and re-run."
    warn "${f} was writable by group or others; reset its mode to 0600."
  fi

  local -a seen=()
  local count=0
  while IFS= read -r line || [[ -n "${line}" ]]; do
    [[ -n "${line}" ]] || continue
    (( ++count <= 16 )) || die "${f} has too many lines. Remove it and re-run preflight."
    [[ "${line}" == *=* ]] || die "${f} has a malformed line. Remove it and re-run preflight."
    k="${line%%=*}"
    v="${line#*=}"
    [[ " ${MODE_KEYS} " == *" ${k} "* ]] || die "${f} has an unknown key. Remove it and re-run preflight."
    [[ " ${seen[*]-} " != *" ${k} "* ]] || die "${f} repeats the key ${k}. Remove it and re-run preflight."
    mode_value_valid "${k}" "${v}" || die "${f} has an invalid value for ${k}. Remove it and re-run preflight."
    seen+=("${k}")
    printf -v "SAVED_${k}" '%s' "${v}"
  done < <(head -c 2048 "${f}")

  for key in ${MODE_KEYS}; do
    [[ " ${seen[*]-} " == *" ${key} "* ]] || continue
    # An older gate-modes file may carry PROVIDER_VERSION from a source-mode
    # run; it is ignored there, so neither load nor compare it (PROVIDER_SOURCE
    # comes first in MODE_KEYS, so it is already effective here).
    [[ "${key}" == PROVIDER_VERSION && "${PROVIDER_SOURCE}" == "source" ]] && continue
    # SOURCE_BUILD_ID is recorded by preflight, not chosen by the operator
    # (explicit_mode_value has no entry for it, so it can never conflict). It
    # only means something in source mode.
    if [[ "${key}" == SOURCE_BUILD_ID ]]; then
      if [[ "${PROVIDER_SOURCE}" == "source" ]]; then
        v="SAVED_${key}"; SOURCE_BUILD_ID="${!v}"
      fi
      continue
    fi
    v="SAVED_${key}"; v="${!v}"
    expl="$(explicit_mode_value "${key}")"
    cur="${!key}"
    if [[ -n "${expl}" ]]; then
      [[ "${expl}" == "${v}" ]] \
        || die "${key}=${expl} conflicts with the saved ${key}=${v} (${f}). Re-run preflight with the new modes, or remove the file."
    elif [[ "${cur}" != "${v}" ]]; then
      printf -v "${key}" '%s' "${v}"
      log "using saved ${key}=${v} from ${f}"
    fi
  done
}

# resolve_scaleset_name fixes SCALESET_NAME for this run: the operator's
# value, else one remembered from an earlier step in the config dir, else a
# fresh garm-docker-gate-<6 hex>. It is persisted so `pool`, `watch` and
# `cleanup` run as separate invocations all agree (scale set names - and
# labels - cannot be changed after creation, and the workflow's runs-on must
# match exactly).
resolve_scaleset_name() {
  local f="${PROVIDER_CONFIG_DIR}/scaleset-name"
  if [[ -n "${SCALESET_NAME}" ]]; then
    # An explicit name is persisted too, so later invocations that do not
    # repeat it (watch, verify, postjob) agree with the scale set that was
    # actually created. SCALESET_ID is never cached on disk (it is looked up
    # by this name on each run), so nothing else needs invalidating.
    [[ "${SCALESET_NAME}" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] \
      || die "SCALESET_NAME '${SCALESET_NAME}' is invalid: use letters, digits, '.', '_' and '-', starting with a letter or digit"
    # The old value is only read from a regular file we own (never through a
    # symlink), and is only used for the "changed" log line.
    local saved=""
    if path_is_owned_regular "${f}"; then
      saved="$(head -c 256 "${f}")"
    fi
    ensure_private_dir "${PROVIDER_CONFIG_DIR}" PROVIDER_CONFIG_DIR 0755
    # Always (re)write: cheap, and it also normalizes the mode of a file left
    # group-writable by an older version of this script.
    write_file_atomic "${f}" 0600 <<< "${SCALESET_NAME}"
    if [[ -n "${saved}" && "${saved}" != "${SCALESET_NAME}" ]]; then
      log "saved scale set name changed: '${saved}' -> '${SCALESET_NAME}'"
    fi
    return 0
  fi
  if [[ -s "${f}" ]]; then
    # The cached name feeds printed commands and the workflow, so it gets the
    # same allowlist as an explicit one, and the file must be ours and closed
    # to others (the config dir can live under /tmp).
    # Wrong owner, a symlink or a non-regular file is fatal. A regular file we
    # own that is merely group/other-writable (e.g. left by an older version
    # of this script) is normalized to 0600: ownership is the trust boundary,
    # and the content is allowlist-validated below either way, so a foreign
    # edit can at worst yield a rejected or different valid name.
    path_is_owned_regular "${f}" \
      || die "${f} must be a regular file owned by you (not a symlink). Remove it and re-run."
    if ! path_is_private "${f}" f; then
      chmod 0600 "${f}" || die "could not set mode 0600 on ${f}; remove it and re-run."
      warn "${f} was writable by group or others; reset its mode to 0600."
    fi
    local cached
    cached="$(head -c 256 "${f}")"
    cached="${cached%%$'\n'*}"
    if (( ${#cached} > MAX_NAME_LEN )) || ! [[ "${cached}" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]]; then
      die "the saved scale set name in ${f} is invalid (letters, digits, '.', '_' and '-' only; at most ${MAX_NAME_LEN} characters). Remove the file and re-run."
    fi
    SCALESET_NAME="${cached}"
    return 0
  fi
  ensure_private_dir "${PROVIDER_CONFIG_DIR}" PROVIDER_CONFIG_DIR 0755
  SCALESET_NAME="garm-docker-gate-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')"
  write_file_atomic "${f}" 0600 <<< "${SCALESET_NAME}"
}

# lookup_scaleset_id fills SCALESET_ID (when unset) by finding this scale
# set's row in `garm-cli scaleset list --repo` and taking its ID column.
# GARM v0.2.x scale-set IDs are small integers (the table's first column,
# `ID`), not UUIDs, so the row is matched on the EXACT value of the
# `Scale Set Name` column (a substring match could hit another scale set
# whose name merely contains this one) and the ID must be all digits.
# Best-effort: leaves SCALESET_ID empty when the scale set is not there yet
# (callers handle that).
lookup_scaleset_id() {
  [[ -z "${SCALESET_ID}" ]] || return 0
  SCALESET_ID="$(garm-cli scaleset list --repo "${REPO}" 2>/dev/null \
    | awk -F'|' -v name="${SCALESET_NAME}" '
        {
          id = $2; n = $3
          gsub(/^[ \t]+|[ \t]+$/, "", id)
          gsub(/^[ \t]+|[ \t]+$/, "", n)
          if (n == name && id ~ /^[0-9]+$/) { print id; exit }
        }')" || true
}

# detect_arch maps `uname -m` to the amd64/arm64 vocabulary this provider,
# GARM's --os-arch flag, and this repo's release-asset naming all use.
# OS_ARCH may be set explicitly, but only to the host's own architecture: the
# provider creates containers with no platform override (internal/provider/
# create.go passes a nil platform), so it never selects a cross-architecture
# runner, and the release asset / source build must match the host to execute.
detect_arch() {
  local machine
  machine="$(uname -m)"
  case "${machine}" in
    x86_64|amd64)   printf 'amd64' ;;
    aarch64|arm64)  printf 'arm64' ;;
    *) die "unsupported host architecture '${machine}': this provider only supports linux/amd64 and linux/arm64 (internal/provider/create.go's supportedOSArches)" ;;
  esac
}
HOST_ARCH=""
OS_ARCH="${OS_ARCH:-}"

# init_arch resolves HOST_ARCH and OS_ARCH. It runs from main, after argument
# parsing and only for real commands, so --help never depends on arch
# detection. detect_arch runs in a command-substitution subshell, where its
# die only exits the subshell, so the status is checked explicitly here.
init_arch() {
  HOST_ARCH="$(detect_arch)" || exit 1
  [[ -n "${HOST_ARCH}" ]] || die "could not determine the host architecture"
  OS_ARCH="${OS_ARCH:-${HOST_ARCH}}"
  if [[ "${OS_ARCH}" != "${HOST_ARCH}" ]]; then
    die "cross-architecture runners are not supported; OS_ARCH must match the host (${HOST_ARCH}), got '${OS_ARCH}'"
  fi
}

# require_linux_host_for_release_mode fails closed, with a clear next step,
# when PROVIDER_SOURCE=release is requested on a non-Linux host: this repo's
# release.yml build matrix publishes linux/amd64 and linux/arm64 binaries
# ONLY (no darwin build), because the provider binary is meant to run as a
# HOST process wherever GARM itself runs (see the root README's "The
# provider image is a delivery mechanism, not a runtime" section) - macOS +
# Docker Desktop is a supported DOCKER HOST for the containers this provider
# creates, but there is no macOS release asset for the provider binary
# itself. Verified empirically: downloading and running the linux/arm64
# release asset directly on a macOS host fails with "cannot execute binary
# file" (wrong OS for the ELF), which is exactly what this check heads off
# with an actionable message instead of an opaque exec error.
require_linux_host_for_release_mode() {
  local os
  os="$(uname -s)"
  if [[ "${os}" != "Linux" ]]; then
    die "PROVIDER_SOURCE=release has no published binary for this host OS ('${os}') - only linux/amd64 and linux/arm64 are built and released. Use --from-source instead (it builds a native binary for THIS host with 'go build', which is how a non-Linux dev host is expected to run this gate), or run this gate from a Linux host/VM that can reach this Docker daemon."
  fi
}

# compute_sha256 prints the lowercase hex sha256 of file "$1", preferring
# sha256sum (Linux) and falling back to shasum -a 256 (macOS).
compute_sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -- "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 -- "$1" | awk '{print $1}'
  else
    die "neither sha256sum nor shasum is on PATH; cannot verify the release download's checksum"
  fi
}

# write_file_atomic writes stdin to "$1" with mode "$2" via a temp file in the
# same directory and rename(2). The rename replaces a pre-planted symlink at
# the destination instead of following it, and gives the file the intended
# owner (us) and mode even when an older file with a different mode existed
# (umask and directory mode only affect NEW files).
write_file_atomic() {
  local dest="$1" mode="$2" tmp
  [[ ! -d "${dest}" ]] || die "${dest} is a directory; remove it and re-run."
  tmp="$(mktemp "${dest}.XXXXXX")" || die "could not create a temporary file next to ${dest}"
  if ! cat > "${tmp}" || ! chmod "${mode}" "${tmp}" || ! mv -f "${tmp}" "${dest}"; then
    rm -f "${tmp}"
    die "could not write ${dest}"
  fi
}

# --- Staging -----------------------------------------------------------------
#
# GARM executes PROVIDER_BIN and reads PROVIDER_CONFIG_FILE directly, so
# preflight must not touch either until everything it does has succeeded: the
# download/build, the runner and DinD digest resolution, config generation,
# the smoke test and the preparation of gate-modes. Until then the new binary,
# config and gate-modes live in private (0700) staging directories created
# INSIDE their target directories, so the final rename(2)s never cross a
# filesystem and are atomic. In source mode the runner image is built under a
# temporary tag for the same reason. A trap removes the staging directories
# and the temporary tag on any exit; a SIGKILL can leave a .stage.* directory
# behind, which is safe to delete (the temporary tag is garm-demo-runner-stage:*).

STAGE_BIN_DIR=""
STAGE_CFG_DIR=""
STAGE_BIN=""
STAGE_CFG=""
STAGE_MODES=""
STAGE_IMAGE_TAG=""

# PUBLISHED lists the publish steps completed so far, newest first (image,
# bin, cfg, modes), and PREV_IMAGE_ID is the image RUNNER_IMAGE_TAG pointed at
# before the retag; both exist only so a failed publish can be rolled back.
PUBLISHED=""
PREV_IMAGE_ID=""

# cleanup_staging rolls back a half-finished publish (a signal can interrupt
# one), then removes the staging directories and the temporary image tag
# (idempotent; never fails).
cleanup_staging() {
  [[ -z "${PUBLISHED}" ]] || rollback_published || true
  [[ -z "${STAGE_BIN_DIR}" ]] || rm -rf "${STAGE_BIN_DIR}"
  [[ -z "${STAGE_CFG_DIR}" ]] || rm -rf "${STAGE_CFG_DIR}"
  [[ -z "${STAGE_IMAGE_TAG}" ]] || docker image rm "${STAGE_IMAGE_TAG}" >/dev/null 2>&1 || true
  STAGE_BIN_DIR=""
  STAGE_CFG_DIR=""
  STAGE_IMAGE_TAG=""
}

# create_staging ensures both target directories and creates the staging
# directories inside them (mktemp -d creates them with mode 0700). The traps
# make the EXIT cleanup run on Ctrl+C / termination as well as on die.
create_staging() {
  ensure_private_dir "${PROVIDER_BIN_DIR}" PROVIDER_BIN_DIR 0755
  ensure_private_dir "${PROVIDER_CONFIG_DIR}" PROVIDER_CONFIG_DIR 0755
  trap cleanup_staging EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  STAGE_BIN_DIR="$(mktemp -d "${PROVIDER_BIN_DIR}/.stage.XXXXXX")" \
    || die "could not create a staging directory in ${PROVIDER_BIN_DIR}"
  STAGE_CFG_DIR="$(mktemp -d "${PROVIDER_CONFIG_DIR}/.stage.XXXXXX")" \
    || die "could not create a staging directory in ${PROVIDER_CONFIG_DIR}"
  STAGE_BIN="${STAGE_BIN_DIR}/garm-provider-docker"
  STAGE_CFG="${STAGE_CFG_DIR}/config.toml"
}

# stage_provider_binary makes the verified or freshly built binary "$1" the
# staged binary (mode 0755). Nothing under PROVIDER_BIN_DIR other than the
# staging directory is touched.
stage_provider_binary() {
  chmod 0755 "$1" || die "could not chmod $1"
  mv -f "$1" "${STAGE_BIN}" || die "could not stage ${STAGE_BIN}"
  path_is_private "${STAGE_BIN}" f \
    || die "${STAGE_BIN} must be a regular file owned by you and not writable by group or others."
}

# keep_rollback_copy "$1" "$2" saves the current live object "$1" (if any) as
# "$2" inside a staging directory on the same filesystem: a hard link to the
# object itself (a symlink stays a symlink), else a copy. The rename that later
# replaces "$1" leaves the saved object intact.
keep_rollback_copy() {
  [[ -e "$1" || -L "$1" ]] || return 0
  ln -P "$1" "$2" 2>/dev/null || cp -pP "$1" "$2"
}

# restore_live "$1" "$2" puts the saved object "$2" back as "$1" (atomic
# rename), or removes "$1" when there was nothing there before.
restore_live() {
  if [[ -e "$2" || -L "$2" ]]; then
    mv -f "$2" "$1"
  else
    rm -f "$1"
  fi
}

# restore_image points RUNNER_IMAGE_TAG back at the previous image (or removes
# the tag when it did not exist).
restore_image() {
  if [[ -n "${PREV_IMAGE_ID}" ]]; then
    docker tag "${PREV_IMAGE_ID}" "${RUNNER_IMAGE_TAG}"
  else
    docker image rm "${RUNNER_IMAGE_TAG}" >/dev/null
  fi
}

# rollback_published undoes the completed publish steps, newest first. It
# returns non-zero when any restore failed.
rollback_published() {
  local step failed=0
  for step in ${PUBLISHED}; do
    case "${step}" in
      modes) restore_live "$(modes_file)" "${STAGE_CFG_DIR}/prev-gate-modes" || failed=1 ;;
      cfg)   restore_live "${PROVIDER_CONFIG_FILE}" "${STAGE_CFG_DIR}/prev-config.toml" || failed=1 ;;
      bin)   restore_live "${PROVIDER_BIN}" "${STAGE_BIN_DIR}/prev-bin" || failed=1 ;;
      image) restore_image || failed=1 ;;
    esac
  done
  PUBLISHED=""
  return "${failed}"
}

# publish_fail "$1" rolls back and exits with message "$1".
publish_fail() {
  if rollback_published; then
    die "$1; the previous binary, config, gate-modes and runner image tag were restored."
  fi
  die "$1; restoring the previous artifacts was incomplete - re-run preflight to bring binary, config and gate-modes back in line."
}

# publish_staged_artifacts installs the staged artifacts and drops the staging
# directories and cleanup traps. Everything fallible that can be prepared is
# done BEFORE the first change (staged files, destination and ownership
# checks, rollback copies of the live binary, config and gate-modes), so the
# publish itself is the runner image retag followed by three rename(2)s, each
# replacing a symlink rather than following it. If a step fails, the completed
# ones are rolled back and the run exits non-zero.
#
# Order: (1) retag the runner image (source mode only) - the only step that
# talks to the Docker daemon, hence the likeliest to fail, and failing it
# leaves every file untouched; (2) the binary before (3) the config: GARM runs
# the binary with the config on every provider call, so the brief window
# between the renames is NEW binary + OLD config, and a newer binary is
# expected to read the previous config (omitted keys take their defaults)
# whereas an older binary can silently ignore keys a newer config relies on (it
# decodes the config non-strictly); (4) gate-modes last, because it only
# records what the other artifacts are.
#
# Residual window, stated plainly: between the renames GARM can observe a mix
# of old and new artifacts, and a SIGKILL or power loss in that window leaves
# the mix in place (the rollback is a best-effort restore, not a transaction).
# Re-running preflight always brings the set back in line.
#
# Signals: the publish below is a few renames plus at most one `docker tag`, so
# HUP, INT and TERM are ignored from the first change until the publish (or,
# on failure, the rollback) has finished. Otherwise a signal landing right
# after a rename but before it is recorded in PUBLISHED would make the
# rollback skip that step and leave a half-restored set; finishing a
# consistent publish or rollback is preferable to a prompt exit. bash discards
# an ignored signal rather than deferring it, so a Ctrl+C during this window
# has no effect (it lasts well under a second); child processes such as
# `docker tag` inherit the ignored disposition, which is what we want here.
# The EXIT trap is untouched, so a genuine failure still rolls back and cleans
# up. SIGKILL cannot be ignored and remains the residual window above.
publish_staged_artifacts() {
  local modes_live
  modes_live="$(modes_file)"
  [[ ! -d "${PROVIDER_BIN}" ]] || die "${PROVIDER_BIN} is a directory; remove it and re-run."
  [[ ! -d "${PROVIDER_CONFIG_FILE}" ]] || die "${PROVIDER_CONFIG_FILE} is a directory; remove it and re-run."
  [[ ! -d "${modes_live}" ]] || die "${modes_live} is a directory; remove it and re-run."
  if ! path_is_private "${STAGE_BIN}" f || [[ ! -f "${STAGE_CFG}" ]] || [[ ! -f "${STAGE_MODES}" ]]; then
    die "internal error: the staged artifacts are missing or have the wrong owner or mode."
  fi
  keep_rollback_copy "${PROVIDER_BIN}" "${STAGE_BIN_DIR}/prev-bin" \
    || die "could not save a rollback copy of ${PROVIDER_BIN}; nothing was changed."
  keep_rollback_copy "${PROVIDER_CONFIG_FILE}" "${STAGE_CFG_DIR}/prev-config.toml" \
    || die "could not save a rollback copy of ${PROVIDER_CONFIG_FILE}; nothing was changed."
  keep_rollback_copy "${modes_live}" "${STAGE_CFG_DIR}/prev-gate-modes" \
    || die "could not save a rollback copy of ${modes_live}; nothing was changed."

  trap '' HUP INT TERM
  if [[ -n "${STAGE_IMAGE_TAG}" ]]; then
    PREV_IMAGE_ID="$(docker image inspect --format '{{.Id}}' "${RUNNER_IMAGE_TAG}" 2>/dev/null)" || PREV_IMAGE_ID=""
    docker tag "${STAGE_IMAGE_TAG}" "${RUNNER_IMAGE_TAG}" \
      || die "could not tag the staged runner image as ${RUNNER_IMAGE_TAG}; nothing was changed."
    PUBLISHED="image ${PUBLISHED}"
  fi
  mv -f "${STAGE_BIN}" "${PROVIDER_BIN}" || publish_fail "could not install ${PROVIDER_BIN}"
  PUBLISHED="bin ${PUBLISHED}"
  mv -f "${STAGE_CFG}" "${PROVIDER_CONFIG_FILE}" || publish_fail "could not install ${PROVIDER_CONFIG_FILE}"
  PUBLISHED="cfg ${PUBLISHED}"
  mv -f "${STAGE_MODES}" "${modes_live}" || publish_fail "could not install ${modes_live}"
  PUBLISHED=""

  cleanup_staging
  trap - EXIT HUP INT TERM
  log "Installed ${PROVIDER_BIN}, ${PROVIDER_CONFIG_FILE} and ${modes_live}"
}

# --- Step 0: preflight -------------------------------------------------------

# checkout_describe prints the build identity of this checkout: what a
# source-mode binary is stamped with, and what labels a source-mode gate run.
checkout_describe() {
  git -C "${REPO_ROOT}" describe --tags --always --dirty 2>/dev/null || echo dev
}

# record_source_build_id sets SOURCE_BUILD_ID to this checkout's describe, in the
# form gate-modes allows, for a source-mode preflight to stage with the
# artifacts it builds from this checkout.
record_source_build_id() {
  local id
  id="$(checkout_describe)"
  id="${id//[^A-Za-z0-9._-]/_}"
  id="${id#"${id%%[A-Za-z0-9]*}"}"
  SOURCE_BUILD_ID="${id:0:${MAX_NAME_LEN}}"
  [[ -n "${SOURCE_BUILD_ID}" ]] || SOURCE_BUILD_ID="dev"
}

# provider_label prints how generated output names the provider under test.
# PROVIDER_VERSION only names a release, so source mode never prints it: it
# labels the run by the build identity preflight recorded (SOURCE_BUILD_ID: the
# checkout the binary and/or runner image were built from), not by the checkout
# as it is now, which may have moved since. With a pre-built binary it adds the
# binary's expected sha256. An older gate-modes file has no recorded identity.
provider_label() {
  local id="${SOURCE_BUILD_ID:-}"
  if [[ "${PROVIDER_SOURCE}" == "release" ]]; then
    printf 'release %s%s' "${PROVIDER_VERSION}" "${LOCAL_PROVIDER_SHA256:+, local binary}"
  elif [[ -n "${LOCAL_PROVIDER_SHA256}" ]]; then
    printf 'source, local binary sha256 %s, runner image %s' "${LOCAL_PROVIDER_SHA256:0:12}" "${id:+from }${id:-build identity not recorded}"
  else
    printf 'source %s' "${id:-build identity not recorded}"
  fi
}

build_provider_binary() {
  log "Building provider binary from source (go build -ldflags version stamp)..."
  local version
  version="$(checkout_describe)"
  local bin_tmp
  bin_tmp="$(mktemp "${STAGE_BIN_DIR}/build.XXXXXX")" || die "could not create a temporary file in ${STAGE_BIN_DIR}"
  if ! ( cd "${REPO_ROOT}" && go build \
      -ldflags "-X github.com/TzuH-Hsu/garm-provider-docker/internal/version.Version=${version}" \
      -o "${bin_tmp}" . ); then
    die "go build failed"
  fi
  stage_provider_binary "${bin_tmp}"
  log "Built ${STAGE_BIN} (version ${version})"
}

# check_release_published fails early, before any download, when the
# PROVIDER_VERSION release has no published SHA256SUMS asset (an HTTP HEAD
# request; no GitHub token or gh CLI needed).
check_release_published() {
  if ! curl -fsSIL -o /dev/null "${RELEASE_BASE_URL}/${PROVIDER_VERSION}/SHA256SUMS"; then
    die "release ${PROVIDER_VERSION} not published yet (or unreachable: ${RELEASE_BASE_URL}/${PROVIDER_VERSION}/SHA256SUMS) - use --from-source to build from this checkout"
  fi
}

# warn_if_known_incompatible_version warns (never blocks) when a release below
# v0.2.1 is combined with scale-set dispatch: those releases are known to
# fail against GARM v0.2.x scale sets (CreateInstance rejects GARM's injected
# runner_install_template; Get/DeleteInstance fail with "missing pool ID").
# Non vX.Y.Z version strings are not compared.
warn_if_known_incompatible_version() {
  [[ "${GARM_TARGET}" == "scaleset" ]] || return 0
  local v="${PROVIDER_VERSION#v}" major minor patch
  [[ "${v}" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)$ ]] || return 0
  major="${BASH_REMATCH[1]}"; minor="${BASH_REMATCH[2]}"; patch="${BASH_REMATCH[3]}"
  if (( major == 0 && (minor < 2 || (minor == 2 && patch < 1)) )); then
    warn "provider ${PROVIDER_VERSION} is known to FAIL against GARM v0.2.x scale sets (runner_install_template rejected; Get/DeleteInstance 'missing pool ID'). Use v0.2.1 or later, or --from-source. Continuing anyway (older GARM or --pool may still work)."
  fi
}

# download_provider_binary fetches the PROVIDER_VERSION release's binary
# asset for this host's OS_ARCH plus its SHA256SUMS file, and verifies the
# binary against the matching SHA256SUMS line before it is ever executed -
# failing hard, not just warning, on any mismatch or missing entry. Asset
# naming matches .github/workflows/release.yml's
# "garm-provider-docker_<version>_<goos>_<goarch>" convention exactly.
download_provider_binary() {
  require_cmd curl

  check_release_published
  warn_if_known_incompatible_version

  local asset="garm-provider-docker_${PROVIDER_VERSION}_linux_${OS_ARCH}"
  local asset_path sums_path
  asset_path="$(mktemp "${STAGE_BIN_DIR}/${asset}.XXXXXX")" || die "could not create a temporary file in ${STAGE_BIN_DIR}"
  sums_path="$(mktemp "${STAGE_BIN_DIR}/SHA256SUMS.XXXXXX")" || die "could not create a temporary file in ${STAGE_BIN_DIR}"

  log "Downloading ${asset} (release ${PROVIDER_VERSION})..."
  curl -fsSL -o "${asset_path}" "${RELEASE_BASE_URL}/${PROVIDER_VERSION}/${asset}" \
    || { rm -f "${asset_path}" "${sums_path}"; die "failed to download ${asset} from the ${PROVIDER_VERSION} release - check PROVIDER_VERSION, and that this host can reach github.com"; }
  curl -fsSL -o "${sums_path}" "${RELEASE_BASE_URL}/${PROVIDER_VERSION}/SHA256SUMS" \
    || { rm -f "${asset_path}" "${sums_path}"; die "failed to download SHA256SUMS from the ${PROVIDER_VERSION} release"; }

  local expected
  expected="$(awk -v f="${asset}" '$2 == f { print $1; found=1 } END { exit !found }' "${sums_path}")" \
    || die "SHA256SUMS from release ${PROVIDER_VERSION} has no entry for ${asset} - refusing to trust an unverifiable download"

  local actual
  actual="$(compute_sha256 "${asset_path}")" || exit 1
  if [[ "${expected}" != "${actual}" ]]; then
    rm -f "${asset_path}" "${sums_path}"
    die "checksum mismatch for ${asset}: SHA256SUMS says ${expected}, downloaded file hashes to ${actual} - refusing to use a corrupted or tampered binary"
  fi
  ok "SHA256SUMS verified for ${asset} (${expected})"

  rm -f "${sums_path}"
  stage_provider_binary "${asset_path}"
  log "Staged verified binary: ${STAGE_BIN}"
}

# stage_local_provider_binary stages the pre-built binary LOCAL_PROVIDER_BIN
# instead of downloading a release asset (release mode) or running `go build`
# (source mode). The file is first
# copied into the private staging directory and the COPY is hashed, so the
# bytes that are verified are the bytes that get staged (the original cannot be
# swapped in between). Any mismatch is fatal: an unverified binary is never
# staged, let alone executed. Release-only checks (a published SHA256SUMS,
# the asset download) do not apply; in release mode the digest-pinned runner
# image is resolved separately and still required, in source mode the runner
# image is built from this checkout.
stage_local_provider_binary() {
  if [[ "${PROVIDER_SOURCE}" == "release" ]]; then
    warn_if_known_incompatible_version
  fi

  local copy_path actual
  copy_path="$(mktemp "${STAGE_BIN_DIR}/local.XXXXXX")" || die "could not create a temporary file in ${STAGE_BIN_DIR}"
  cp -- "${LOCAL_PROVIDER_BIN}" "${copy_path}" \
    || { rm -f "${copy_path}"; die "could not copy ${LOCAL_PROVIDER_BIN} into the staging directory"; }
  actual="$(compute_sha256 "${copy_path}")" || exit 1
  if [[ "${actual}" != "${LOCAL_PROVIDER_SHA256}" ]]; then
    rm -f "${copy_path}"
    die "sha256 mismatch for ${LOCAL_PROVIDER_BIN}: expected ${LOCAL_PROVIDER_SHA256}, the file hashes to ${actual} - refusing to use an unverified binary"
  fi
  ok "local binary ${LOCAL_PROVIDER_BIN} matches the expected sha256 ${actual}"
  if [[ "${PROVIDER_SOURCE}" == "release" ]]; then
    warn "using a LOCAL provider binary, not the published ${PROVIDER_VERSION} release asset; a recorded result must name the commit it was built from and this sha256"
  else
    warn "using a PRE-BUILT provider binary instead of a local go build; a recorded result must name the commit it was built from and this sha256"
  fi

  stage_provider_binary "${copy_path}"
  log "Staged verified local binary: ${STAGE_BIN}"
}

# build_runner_image builds the runner image under a unique temporary tag. The
# generated source-mode config references RUNNER_IMAGE_TAG itself (a mutable
# tag; allow_unpinned_runner_image), so that tag must keep pointing at the
# previous image until preflight has succeeded: publish_staged_artifacts
# retags the staged image to RUNNER_IMAGE_TAG, and cleanup_staging removes
# the temporary tag on every exit.
build_runner_image() {
  STAGE_IMAGE_TAG="garm-demo-runner-stage:$$-${RANDOM}${RANDOM}"
  log "Building runner image from runner-images/${RUNNER_IMAGE_NAME} as ${STAGE_IMAGE_TAG} (${RUNNER_IMAGE_TAG} is retagged only after preflight succeeds) ..."
  # The build context is runner-images/, so the shared entrypoint in
  # runner-images/common/ is in reach of every image's Dockerfile.
  docker build -t "${STAGE_IMAGE_TAG}" \
    -f "${REPO_ROOT}/runner-images/${RUNNER_IMAGE_NAME}/Dockerfile" "${REPO_ROOT}/runner-images" \
    || die "docker build of the runner image failed"
}

# imagetools_digest prints the sha256:<64 hex> digest of image reference "$1"
# via `docker buildx imagetools inspect`. It deliberately does NOT use
# `--format '{{.Manifest.Digest}}'`: some buildx versions ignore that
# template and print the multi-line Name/MediaType/Digest table instead
# (docker/buildx#1175; the fix, docker/buildx#4006, was still open when this
# was written). `{{json .Manifest}}` is honored consistently, and the FIRST
# "digest" key in its output is the top-level manifest (index) digest -
# it precedes the nested "manifests" array. Extracted without jq.
imagetools_digest() {
  local ref="$1" out digest
  out="$(docker buildx imagetools inspect "${ref}" --format '{{json .Manifest}}' 2>/dev/null)" \
    || die "failed to resolve a digest for ${ref} - is 'docker buildx' available, and can this host reach its registry?"
  digest="$(grep -m1 -oE '"digest": *"sha256:[0-9a-f]{64}"' <<<"${out}" | grep -oE 'sha256:[0-9a-f]{64}')" || true
  [[ "${digest}" =~ ^sha256:[0-9a-f]{64}$ ]] \
    || die "unexpected output from 'docker buildx imagetools inspect ${ref}': no top-level sha256 digest found (an old or unusual buildx version may format this differently; try upgrading docker buildx)"
  printf '%s' "${digest}"
}

# resolve_runner_image_digest resolves ghcr.io/tzuh-hsu/garm-runner-<name>'s
# PROVIDER_VERSION tag to its current manifest-list digest via `docker
# buildx imagetools inspect` (no pull required) and prints the resulting
# name@sha256:<digest> reference. This is the SAME digest for every
# platform (it names the multi-arch index; the daemon selects
# linux/amd64 vs linux/arm64 at pull time), so it is resolved once
# regardless of OS_ARCH.
resolve_runner_image_digest() {
  require_cmd docker
  local ref="${RUNNER_IMAGE_REPO}:${PROVIDER_VERSION}"
  log "Resolving digest for ${ref} (docker buildx imagetools inspect)..." >&2
  local digest
  digest="$(imagetools_digest "${ref}")" || exit 1
  log "Resolved ${ref} -> ${digest}" >&2
  printf '%s@%s' "${RUNNER_IMAGE_REPO}" "${digest}"
}

# resolve_dind_image_digest resolves DIND_IMAGE_SOURCE (default docker:dind,
# a mutable tag) to name:tag@sha256:<digest> so the generated config's
# dind_image is digest-pinned exactly like runner_image.
resolve_dind_image_digest() {
  require_cmd docker
  log "Resolving digest for ${DIND_IMAGE_SOURCE} (docker buildx imagetools inspect)..." >&2
  local digest
  digest="$(imagetools_digest "${DIND_IMAGE_SOURCE}")" || exit 1
  log "Resolved ${DIND_IMAGE_SOURCE} -> ${digest}" >&2
  printf '%s@%s' "${DIND_IMAGE_SOURCE}" "${digest}"
}

# generate_provider_config writes the demo provider config.toml to its staging
# path (publish_staged_artifacts installs it). In
# "release" mode it pins runner_image by digest and leaves digest-pin
# enforcement ON (no allow_unpinned_runner_image) - this is meant to be
# exactly what a real operator's minimal config looks like (see
# examples/config.minimal.toml). In "source" mode it points at the local
# mutable dev tag, which requires the dev-only escape hatch.
generate_provider_config() {
  local runner_image="$1" dind_image="${2:-}"
  local cfg_tmp="${STAGE_CFG}"
  local binary_note=""
  if [[ -n "${LOCAL_PROVIDER_SHA256}" && "${PROVIDER_SOURCE}" == "release" ]]; then
    binary_note="# The provider binary is a LOCAL build (sha256 ${LOCAL_PROVIDER_SHA256}),
# not the published ${PROVIDER_VERSION} release asset; only runner_image is published.
"
  fi

  if [[ "${PROVIDER_SOURCE}" == "release" ]]; then
    cat > "${cfg_tmp}" <<EOF
# Generated by scripts/live-gate.sh (release mode, ${PROVIDER_VERSION}) -
${binary_note}# gate config for garm-provider-docker. Every key besides runner_image
# falls back to its documented default (docs/config-reference.md):
# dind_mode = "none", docker_host = "unix:///var/run/docker.sock", and so
# on - see examples/config.minimal.toml, which this mirrors.
#
# runner_image is pinned by digest, resolved from
# ${RUNNER_IMAGE_REPO}:${PROVIDER_VERSION} at preflight
# time - digest-pin enforcement stays ON (no allow_unpinned_runner_image).
runner_image = "${runner_image}"
EOF
  else
    if [[ -n "${LOCAL_PROVIDER_SHA256}" ]]; then
      binary_note="# The provider binary is PRE-BUILT (sha256 ${LOCAL_PROVIDER_SHA256}), not
# built from this checkout by the gate; the runner image is built locally.
"
    fi
    cat > "${cfg_tmp}" <<EOF
# Generated by scripts/live-gate.sh (--from-source mode) - dev/CI gate
# config ONLY, do not use in production.
${binary_note}#
# allow_unpinned_runner_image=true is a dev-only escape hatch
# (internal/config/config.go; ADR-002/ADR-005): it lets runner_image be
# a mutable local tag instead of a sha256-digest-pinned reference. Never set
# this in a real deployment.
docker_host = "unix:///var/run/docker.sock"
runner_image = "${runner_image}"
allow_unpinned_runner_image = true
EOF
  fi
  if [[ "${GATE_VARIANT}" == "dind" ]]; then
    [[ -n "${dind_image}" ]] || die "internal error: dind variant requires a resolved dind_image"
    # Top-level keys must precede any table in TOML; the base config above
    # has no tables, so appending keys and then the flavor table is valid.
    cat >> "${cfg_tmp}" <<EOF

# DinD variant (--dind): widen the operator ceiling so a pool/scale set's
# extra_specs MAY select privileged-sidecar (the default ceiling is
# ["none"], fail-closed). dind_mode itself stays at its default "none";
# only the scale set/pool below opts in, via extra_specs. dind_image is
# digest-pinned. privileged-sidecar runs a Privileged=true daemon on this
# host (ADR-001 "Residual risk") - disposable hosts only.
allowed_dind_modes = ["none", "privileged-sidecar"]
dind_image = "${dind_image}"
EOF
    if [[ -n "${GATE_REGISTRY_MIRROR}" ]]; then
      # Registry mirror check (opt-in): the sidecar's dockerd gets these as
      # --registry-mirror / --insecure-registry. Still top-level keys, so they
      # must precede the flavor table below.
      cat >> "${cfg_tmp}" <<EOF

# Registry mirror check (GATE_REGISTRY_MIRROR): global, config-only.
registry_mirrors = ["${GATE_REGISTRY_MIRROR}"]
EOF
      if [[ -n "${GATE_INSECURE_REGISTRY}" ]]; then
        cat >> "${cfg_tmp}" <<EOF
insecure_registries = ["${GATE_INSECURE_REGISTRY}"]
EOF
      fi
    fi
    cat >> "${cfg_tmp}" <<EOF

[flavors.${DIND_FLAVOR_NAME}]
  runner_memory = "${DIND_RUNNER_MEMORY}"
  dind_memory = "${DIND_DIND_MEMORY}"
EOF
  fi
  if is_exit_report; then
    cat >> "${cfg_tmp}" <<EOF

# Exit report variant (--exit-report): the scale set's extra_specs makes the
# runner exit before it listens, by pointing npm_config_store_dir at a path that
# cannot exist. The provider sets that variable itself while the cache is on, so
# the cache is off here. The status watcher logs the exit to the file below only.
[cache]
  enabled = false

[extra_specs]
  allowed_env = ["npm_config_store_dir"]

[logging]
  file = "${PROVIDER_LOG_FILE}"
EOF
  fi
  # config.toml holds no secrets and must be readable by GARM's service
  # account, so it is 0644 regardless of the mode of any earlier file.
  chmod 0644 "${cfg_tmp}" || die "could not chmod ${cfg_tmp}"
  log "Staged provider config: ${STAGE_CFG}"
}

# provider_predates_v030 succeeds when "$1" is the version of a release older than
# v0.3.0, which lacks what the checks below it look for. Any other version, such as
# the `git describe` output of a source build, counts as new enough.
provider_predates_v030() {
  [[ "$1" =~ ^v0\.[0-2]\.[0-9]+(-rc\.[0-9]+)?$ ]]
}

# installed_provider_version prints the version the installed provider binary
# reports, or nothing if it cannot be run.
installed_provider_version() {
  GARM_COMMAND=GetVersion GARM_CONTROLLER_ID=demo-preflight \
    GARM_PROVIDER_CONFIG_FILE="${PROVIDER_CONFIG_FILE}" \
    "${PROVIDER_BIN}" 2>/dev/null </dev/null || true
}

# validate_extra_specs runs the STAGED binary's ValidatePoolInfo for the
# extra_specs "$2" against the provider config "$1" and prints its output.
validate_extra_specs() {
  GARM_INTERFACE_VERSION=v0.1.1 GARM_COMMAND=ValidatePoolInfo \
    GARM_CONTROLLER_ID=demo-preflight \
    GARM_PROVIDER_CONFIG_FILE="$1" \
    GARM_POOL_EXTRASPECS="$2" \
    "${STAGE_BIN}" 2>&1 </dev/null
}

# smoke_test_config_checks checks two things the STAGED binary (version "$1") does
# with a wrong configuration since v0.3.0: GetVersion warns once about a config key
# it does not know, and extra_env may not set a reserved variable even when
# allowed_env lists it. It uses a throwaway config, so the staged one stays free of
# mistakes; neither command needs Docker or a real image.
smoke_test_config_checks() {
  local version="$1" cfg="${STAGE_CFG_DIR}/.config-checks.toml" out rc=0
  if provider_predates_v030 "${version}"; then
    log "skipped the unknown config key and reserved extra_env checks: provider ${version} is older than v0.3.0"
    return 0
  fi
  cat > "${cfg}" <<EOF || die "could not write ${cfg}"
gate_unknown_key = true
runner_image = "example.invalid/gate@sha256:$(printf '%064d' 0)"

[extra_specs]
  allowed_env = ["PYTHONPATH", "PYTHONUNBUFFERED"]
EOF

  # The level is set for this call because a stricter one hides the warning.
  out="$(GARM_COMMAND=GetVersion GARM_CONTROLLER_ID=demo-preflight \
      GARM_PROVIDER_DOCKER_LOG_LEVEL=info \
      GARM_PROVIDER_CONFIG_FILE="${cfg}" \
      "${STAGE_BIN}" 2>&1 </dev/null)" || rc=$?
  if [[ "${rc}" -ne 0 ]]; then
    die "the provider rejected a config with an unknown key instead of warning about it (exit ${rc}): ${out}"
  fi
  if [[ "$(grep -c 'unknown_keys=' <<< "${out}")" != 1 ]] \
    || ! grep -qE 'level=WARN .*unknown_keys="?gate_unknown_key"?$' <<< "${out}"; then
    die "GetVersion did not log exactly one warning that names the unknown config key gate_unknown_key: ${out}"
  fi
  ok "provider warns once about an unknown config key and names it (GetVersion)"

  # The control: an allowed name that is not reserved must pass, or the refusal
  # below would prove nothing.
  rc=0
  out="$(validate_extra_specs "${cfg}" '{"extra_env":{"PYTHONUNBUFFERED":"1"}}')" || rc=$?
  if [[ "${rc}" -ne 0 ]]; then
    die "the provider rejected extra_env with an allowed variable, PYTHONUNBUFFERED (exit ${rc}): ${out}"
  fi
  rc=0
  out="$(validate_extra_specs "${cfg}" '{"extra_env":{"PYTHONPATH":"/gate"}}')" || rc=$?
  # The error lists every reserved name, so match the one it blames. Its quotes are
  # escaped inside the log line.
  if [[ "${rc}" -eq 0 ]] || ! grep -qE 'hard-reserved variable \\?"PYTHONPATH' <<< "${out}"; then
    die "the provider did not refuse the reserved variable PYTHONPATH in extra_env with an error that names it (exit ${rc}): ${out}"
  fi
  ok "provider refuses the reserved variable PYTHONPATH in extra_env and names it (ValidatePoolInfo)"
  rm -f "${cfg}"
}

# smoke_test_binary runs the STAGED binary once with GARM_COMMAND=GetVersion
# against the STAGED config, so a broken download (wrong arch, a
# corrupted binary that passed the checksum check for the wrong reason -
# it should not, but this is cheap insurance) or a config the CURRENT
# loader rejects surfaces here, immediately, rather than opaquely inside
# GARM's own provider-subprocess log later.
smoke_test_binary() {
  log "Smoke-testing the staged provider binary (GARM_COMMAND=GetVersion) against the staged config..."
  # main.go writes its structured log lines to stderr and the GetVersion
  # result (a bare version string) to stdout (see main.go's run()), so stdout
  # alone is the clean "reported version" value; stderr is captured
  # separately and surfaced only on failure, for a readable error.
  local out err rc=0
  out="$(GARM_COMMAND=GetVersion \
      GARM_CONTROLLER_ID=demo-preflight \
      GARM_PROVIDER_CONFIG_FILE="${STAGE_CFG}" \
      "${STAGE_BIN}" 2>"${STAGE_CFG_DIR}/.smoke-test-stderr")" || rc=$?
  err="$(cat "${STAGE_CFG_DIR}/.smoke-test-stderr" 2>/dev/null)"
  rm -f "${STAGE_CFG_DIR}/.smoke-test-stderr"
  if [[ "${rc}" -ne 0 ]]; then
    die "the provider binary failed GetVersion against the generated config (exit ${rc}): ${err}"
  fi
  ok "provider binary runs and loads the generated config (reported version: ${out})"
  smoke_test_config_checks "${out}"

  if is_exit_report; then
    local erc=0
    err="$(validate_extra_specs "${STAGE_CFG}" "${EXIT_REPORT_EXTRA_SPECS}")" || erc=$?
    if [[ "${erc}" -ne 0 ]]; then
      die "the provider rejected the exit report extra_specs ${EXIT_REPORT_EXTRA_SPECS} (exit ${erc}): ${err}"
    fi
    ok "provider accepts the exit report extra_specs ${EXIT_REPORT_EXTRA_SPECS} (ValidatePoolInfo)"
    if provider_predates_v030 "${out}"; then
      warn "provider ${out} does not report why a runner exited (that needs v0.3.0 or later), so verify will skip the check --exit-report is for"
    fi
  fi

  if [[ "${GATE_VARIANT}" == "dind" ]]; then
    # Same Parse+Resolve path CreateInstance runs (internal/provider/v011.go's
    # ValidatePoolInfo): proves the exact extra_specs this gate will attach
    # is accepted by the generated config (flavor exists, privileged-sidecar
    # is within allowed_dind_modes) BEFORE any Docker work.
    local vrc=0
    err="$(validate_extra_specs "${STAGE_CFG}" "${DIND_EXTRA_SPECS}")" || vrc=$?
    if [[ "${vrc}" -ne 0 ]]; then
      die "the provider rejected the DinD extra_specs ${DIND_EXTRA_SPECS} (exit ${vrc}): ${err}"
    fi
    ok "provider accepts the DinD extra_specs ${DIND_EXTRA_SPECS} (ValidatePoolInfo)"
  fi

  if [[ -n "${GATE_REGISTRY_MIRROR}" ]]; then
    # The loader ignores keys it does not know, so a provider build without
    # the registry settings would load this config and silently run its
    # sidecar with no mirror. The published config schema (GetConfigJSONSchema)
    # names every key the build understands: require registry_mirrors there.
    local schema src=0
    schema="$(GARM_INTERFACE_VERSION=v0.1.1 GARM_COMMAND=GetConfigJSONSchema \
        GARM_CONTROLLER_ID=demo-preflight \
        GARM_PROVIDER_CONFIG_FILE="${STAGE_CFG}" \
        "${STAGE_BIN}" 2>/dev/null </dev/null)" || src=$?
    if [[ "${src}" -ne 0 ]] || ! grep -q '"registry_mirrors"' <<< "${schema}"; then
      die "this provider build does not know registry_mirrors (GetConfigJSONSchema does not list it, exit ${src}); use a release that includes it (see --version) or --from-source"
    fi
    ok "provider build knows registry_mirrors (GetConfigJSONSchema)"
  fi
}

# warn_if_unservice_readable_paths warns (never fails) when the provider
# binary or config directory sits under /tmp or the invoking user's home:
# GARM's service user typically cannot read a home directory, and /tmp is
# usually cleared on reboot. The defaults are kept for backward
# compatibility (they work when GARM runs as the same user, e.g. a
# containerised dev GARM); set PROVIDER_BIN_DIR/PROVIDER_CONFIG_DIR to a
# directory readable by GARM's service user otherwise (docs/live-gate.md,
# Prerequisites).
warn_if_unservice_readable_paths() {
  local var dir
  for var in PROVIDER_BIN_DIR PROVIDER_CONFIG_DIR; do
    dir="${!var}"
    case "${dir}" in
      /tmp|/tmp/*|/private/tmp|/private/tmp/*)
        warn "${var} (${dir}) is under /tmp: it is usually cleared on reboot and may not be readable by GARM's service user. Use a directory readable by GARM's service user (see docs/live-gate.md, Prerequisites)." ;;
      "${HOME}"|"${HOME}"/*)
        warn "${var} (${dir}) is under \$HOME: GARM's service user typically cannot read a home directory, so GARM may fail to execute the provider or read its config. Use a directory readable by GARM's service user (see docs/live-gate.md, Prerequisites)." ;;
    esac
  done
}

step_preflight() {
  log "=== Step 0: preflight (source: ${PROVIDER_SOURCE}, target: ${GARM_TARGET}, variant: ${GATE_VARIANT}, arch: ${OS_ARCH}) ==="

  require_cmd docker
  warn_if_unservice_readable_paths

  if docker info >/dev/null 2>&1; then
    ok "docker is reachable"
  else
    die "docker is not reachable - is the daemon running, and is this user allowed to talk to it (e.g. in the docker group)?"
  fi

  if command -v garm-cli >/dev/null 2>&1; then
    ok "garm-cli is on PATH"
  else
    die "garm-cli not found on PATH. Install it per the official GARM docs: https://github.com/cloudbase/garm/blob/main/doc/quickstart-docker.md#6-install-garm-cli"
  fi

  if garm-cli controller show >/dev/null 2>&1; then
    ok "garm-cli appears authenticated against a GARM controller"
  else
    die "garm-cli is not authenticated (or has no active profile). Run 'garm-cli init ...' the first time, or 'garm-cli profile add/switch ...' for an existing controller: https://github.com/cloudbase/garm/blob/main/doc/quickstart-docker.md#7-initialize-garm"
  fi

  if command -v curl >/dev/null 2>&1; then
    if curl -sS -o /dev/null -m 5 "${GARM_URL}"; then
      ok "GARM_URL (${GARM_URL}) responded (informational probe only)"
    else
      warn "could not reach GARM_URL (${GARM_URL}) directly - this probe is informational only; garm-cli's own profile is what actually matters for every other step"
    fi
  else
    warn "curl not found; skipping the GARM_URL reachability probe"
  fi

  # Everything below is staged; the live binary and config (which GARM may
  # already be using) are replaced only once every step has succeeded.
  create_staging

  local runner_image
  case "${PROVIDER_SOURCE}" in
    release)
      if [[ -n "${LOCAL_PROVIDER_BIN}" ]]; then
        stage_local_provider_binary
      else
        require_linux_host_for_release_mode
        download_provider_binary
      fi
      runner_image="$(resolve_runner_image_digest)" || exit 1
      ;;
    source)
      record_source_build_id
      if [[ -n "${LOCAL_PROVIDER_BIN}" ]]; then
        stage_local_provider_binary
      else
        require_cmd go
        build_provider_binary
      fi
      build_runner_image
      runner_image="${RUNNER_IMAGE_TAG}"
      ;;
    *)
      die "PROVIDER_SOURCE must be 'release' or 'source', got '${PROVIDER_SOURCE}'"
      ;;
  esac

  local dind_image=""
  if [[ "${GATE_VARIANT}" == "dind" ]]; then
    dind_image="$(resolve_dind_image_digest)" || exit 1
  fi

  generate_provider_config "${runner_image}" "${dind_image}"
  smoke_test_binary
  # The modes describe the artifacts preflight just produced (binary, runner and
  # DinD image, config.toml), so they are published together with them and never
  # on their own: a failed preflight must not leave modes saved that the
  # installed config does not match. For `all`, later steps in this process
  # already use the effective modes held in the variables.
  stage_modes
  publish_staged_artifacts

  log "Preflight complete."
  log "  Mode            : ${PROVIDER_SOURCE}${LOCAL_PROVIDER_SHA256:+ (LOCAL provider binary, sha256 ${LOCAL_PROVIDER_SHA256})}"
  log "  Provider binary : ${PROVIDER_BIN}"
  log "  Provider config : ${PROVIDER_CONFIG_FILE}"
  log "  Runner image    : ${runner_image}"
  [[ -z "${dind_image}" ]] || log "  DinD image      : ${dind_image}"
  [[ -z "${GATE_REGISTRY_MIRROR}" ]] || log "  Registry mirror : ${GATE_REGISTRY_MIRROR}${GATE_INSECURE_REGISTRY:+ (insecure_registries: ${GATE_INSECURE_REGISTRY})}"
}

# --- Step 1: register the provider with GARM --------------------------------

step_config() {
  local disable_jit=false gate_what="real-job gate"
  if is_non_jit; then
    disable_jit=true
    gate_what="non-JIT registration gate"
    log "=== Step 1: register the non-JIT provider entry with GARM ==="
    log "Add the following [[provider]] section to GARM's own config.toml"
    log "(commonly /etc/garm/config.toml) as an ADDITIONAL entry: keep the normal"
    log "gate entry (docker_demo by default) as it is. Scale sets always force JIT"
    log "whatever disable_jit_config says, so the normal entry stays unchanged and"
    log "only a pool on THIS entry takes the non-JIT registration path. It points at"
    log "the same provider executable and config file as the normal entry. GARM"
    log "reads its [[provider]] sections at startup, so RESTART GARM afterwards:"
  else
    log "=== Step 1: register the provider with GARM ==="
    log "Add the following [[provider]] section to GARM's own config.toml"
    log "(commonly /etc/garm/config.toml), then restart or reload GARM:"
  fi
  cat <<EOF

[[provider]]
  name = "${PROVIDER_NAME}"
  provider_type = "external"
  description = "garm-provider-docker ${gate_what} ($(provider_label))"
  disable_jit_config = ${disable_jit}
  [provider.external]
    provider_executable = "${PROVIDER_BIN}"
    config_file = "${PROVIDER_CONFIG_FILE}"
    interface_version = "${PROVIDER_INTERFACE_VERSION}"

EOF
  log "interface_version defaults to v0.1.0 here (override with"
  log "PROVIDER_INTERFACE_VERSION=v0.1.1). On GARM <= v0.2.1, GARM's own v0.1.1"
  log "ListInstances wrapper inverts its error check (if err == nil in"
  log "runner/providers/v0.1.1/external.go), so every successful list is"
  log "reported as 'returned error: %!s(<nil>)' and GARM's runner"
  log "reconciliation keeps failing. Fixed upstream by cloudbase/garm#878"
  log "(commit 488cf98b), not in any GARM release as of 2026-10-11. GARM v0.2.1"
  log "never calls the v0.1.1-only self-description methods, so v0.1.0 loses"
  log "nothing; switch to v0.1.1 once a GARM release includes #878."
  log "The provider runs on THIS host and fetches runner credentials from GARM's"
  if is_non_jit; then
    log "metadata URL: that URL must be reachable from this host. GitHub never needs"
    log "to reach GARM for this gate: the pool in Step 2 keeps one idle runner, which"
    log "GARM creates without a webhook."
  else
    log "metadata URL: that URL must be reachable from this host (GitHub never needs"
    log "to reach it in scale-set mode)."
  fi
  log "Verify registration with: garm-cli provider list"

  if is_non_jit; then
    confirm "Once the [[provider]] section above is added and GARM has been RESTARTED, confirm with 'garm-cli provider list' that '${PROVIDER_NAME}' appears."
  else
    confirm "Once the [[provider]] section above is added and GARM has been restarted/reloaded, confirm with 'garm-cli provider list' that '${PROVIDER_NAME}' appears."
  fi
}

# --- Step 2: create a pool --------------------------------------------------

step_pool() {
  require_repo
  [[ -n "${POOL_TAGS}" ]] || die "POOL_TAGS must not be empty."

  local min_idle="${MIN_IDLE_RUNNERS}"
  ! is_non_jit || min_idle="${NON_JIT_MIN_IDLE_RUNNERS}"
  ! is_exit_report || min_idle="${EXIT_REPORT_MIN_IDLE_RUNNERS}"

  # DinD and exit report: attach the extra_specs (validated in preflight) as the LAST
  # option, so the printed command stays one valid continued shell command.
  local extra_tail=""
  if [[ "${GATE_VARIANT}" == "dind" ]]; then
    extra_tail=" \\"$'\n'"  --extra-specs '${DIND_EXTRA_SPECS}'"
  elif is_exit_report; then
    extra_tail=" \\"$'\n'"  --extra-specs '${EXIT_REPORT_EXTRA_SPECS}'"
  fi

  if [[ "${GARM_TARGET}" == "scaleset" ]]; then
    log "=== Step 2: create a scale set against your throwaway test repo ==="
    resolve_scaleset_name
    log "Run the following against your THROWAWAY test repository (never a production one):"
    cat <<EOF

garm-cli scaleset add \\
  --repo ${REPO} \\
  --provider-name ${PROVIDER_NAME} \\
  --name ${SCALESET_NAME} \\
  --image ${POOL_IMAGE} \\
  --flavor ${POOL_FLAVOR} \\
  --min-idle-runners ${min_idle} \\
  --max-runners ${MAX_RUNNERS} \\
  --os-arch ${OS_ARCH} \\
  --os-type ${OS_TYPE} \\
  --enabled${extra_tail}

EOF
    log "The scale set NAME (${SCALESET_NAME}) is what the workflow's runs-on"
    log "targets (Step 3); it is remembered in ${PROVIDER_CONFIG_DIR}/scaleset-name so"
    log "later steps agree. Scale set names and labels cannot be changed after"
    log "creation - delete and re-create to change them. No webhook is needed:"
    log "GARM long-polls GitHub's message queue for jobs."
    log "List scale sets with: garm-cli scaleset list --repo ${REPO}"
    confirm "Once the scale set is created, confirm it with 'garm-cli scaleset list --repo ${REPO}'."
  else
    log "=== Step 2: create a pool against your throwaway test repo ==="
    if is_non_jit; then
      log "The pool must use the NON-JIT provider entry '${PROVIDER_NAME}' from Step 1."
      log "This gate host receives no GitHub webhooks, so the pool never creates a"
      log "runner on demand; --min-idle-runners ${min_idle} makes GARM's own loop create one"
      log "idle runner as soon as the pool is enabled, with no webhook involved, and"
      log "that runner pulls the queued job from GitHub itself. The dedicated tag"
      log "'${POOL_TAGS}' keeps every other job off this pool."
    else
      log "Pool mode needs GitHub to reach GARM's webhook endpoint (the repo must"
      log "have a webhook installed, e.g. 'garm-cli repo add ... --install-webhook')."
    fi
    log "Run the following against your THROWAWAY test repository (never a production one):"
    cat <<EOF

garm-cli pool add \\
  --repo ${REPO} \\
  --enabled \\
  --provider-name ${PROVIDER_NAME} \\
  --image ${POOL_IMAGE} \\
  --flavor ${POOL_FLAVOR} \\
  --min-idle-runners ${min_idle} \\
  --max-runners ${MAX_RUNNERS} \\
  --os-arch ${OS_ARCH} \\
  --os-type ${OS_TYPE} \\
  --tags ${POOL_TAGS}${extra_tail}

EOF
    log "List pools with: garm-cli pool list --repo ${REPO}"
    if is_non_jit; then
      log "Note the pool ID (POOL_ID): verify and watch look the gate's runner up in it,"
      log "and teardown (Cleanup) needs it. The idle runner appears shortly after the"
      log "pool is enabled and waits for the job; it is ephemeral, so GARM replaces it"
      log "with a new idle one after the job until the pool is scaled to 0 (Cleanup)."
    fi
    confirm "Once the pool is created, confirm it with 'garm-cli pool list --repo ${REPO}'."
  fi
  log "--image/--flavor are required by garm-cli but are informational only"
  log "for this provider (see the note above POOL_IMAGE/POOL_FLAVOR in this"
  log "script); --os-arch ${OS_ARCH} was auto-detected from this host (OS_ARCH, if"
  log "set, must match it)."
  if is_non_jit; then
    log "min-idle-runners=${min_idle} / max-runners=${MAX_RUNNERS} by design: exactly one runner exists at a"
    log "time, kept idle by GARM so no webhook is needed to start it."
  elif is_exit_report; then
    log "min-idle-runners=${min_idle} / max-runners=${MAX_RUNNERS} by design: GARM creates one runner without a"
    log "job. The extra_specs make it exit before it listens, so GARM replaces it"
    log "again and again until the scale set is scaled to 0 (Cleanup)."
  else
    log "min-idle-runners=0 / max-runners=1 by design: this gate only ever"
    log "needs one runner to exist at a time."
  fi
  if [[ "${GATE_VARIANT}" == "dind" ]]; then
    log "extra_specs selects the '${DIND_FLAVOR_NAME}' flavor (runner ${DIND_RUNNER_MEMORY} / dind ${DIND_DIND_MEMORY})"
    log "and privileged-sidecar; both are bounded by the generated config."
  fi
}

# --- Step 3: watch --------------------------------------------------------

# sample_workflow_name prints the sample workflow's name, which is also the
# file name (without .yml) the instructions tell the operator to use.
sample_workflow_name() {
  if is_non_jit; then
    printf 'garm-live-gate-nonjit'
  else
    printf 'garm-live-gate'
  fi
}

# npm_steps_yaml prints the steps that prove the npm of the runner's bundled
# Node works. The first one calls it directly. pnpm/action-setup then installs
# itself with that npm if the job has set up no Node.js, so actions/setup-node
# runs only where the image's own Node is too old for the action (18 on Noble).
# The pnpm the runner image ships is in /usr/local/bin, so the last step also
# checks that the action's pnpm is the one found.
npm_steps_yaml() {
  cat <<'EOF'
      - name: the runner's own Node has a working npm
        id: node
        run: |
          for npm in /actions-runner/externals/node*/bin/npm; do
            test -x "${npm}"
            version="$(PATH="${npm%/npm}:${PATH}" npm --version)"
            echo "${npm}: ${version}"
          done
          echo "major=$(node -p 'process.versions.node.split(".")[0]')" >> "$GITHUB_OUTPUT"
      - uses: actions/setup-node@949feb2413d6458794dcd2491c4babbbce0c15c1 # v7.1.0
        if: fromJSON(steps.node.outputs.major) < 22
        with:
          node-version: 24
          package-manager-cache: false
      - uses: pnpm/action-setup@73e46992e05b19abd31f2f3c20e0e7370d762115 # v6.1.1
        with:
          version: 9.15.9
      - name: the pnpm set up by the action runs
        run: |
          command -v pnpm
          test "$(command -v pnpm)" != /usr/local/bin/pnpm
          test "$(pnpm --version)" = 9.15.9
EOF
}

sample_workflow_yaml() {
  local runs_on wf_name
  wf_name="$(sample_workflow_name)"
  if [[ "${GARM_TARGET}" == "scaleset" ]]; then
    resolve_scaleset_name
    # Quoted YAML string (name is allowlisted to [A-Za-z0-9._-]): a name such
    # as true / null / 123 must stay a string for runs-on.
    runs_on="\"${SCALESET_NAME}\""
  else
    runs_on="$(tags_to_yaml_array "${POOL_TAGS}")" || exit 1
  fi
  cat <<EOF
name: ${wf_name}
on:
  workflow_dispatch: {}
jobs:
  demo:
    runs-on: ${runs_on}
    steps:
      - name: prove we are on a GARM-managed runner
        run: |
          echo hello
          env | sort | head
EOF
  if [[ "${GATE_VARIANT}" == "dind" ]]; then
    local hold_seconds=60
    if [[ -n "${GATE_REGISTRY_MIRROR}" ]]; then
      # The job's own daemon must list the configured mirror. The expected
      # string is allowlisted (MIRROR_URL_RE), so it is safe inside the quotes;
      # dockerd lists a mirror with a trailing slash. The longer hold leaves
      # `verify` room for its extra pull and log checks.
      hold_seconds=120
      cat <<EOF
      - name: the job's daemon lists the configured registry mirror
        run: |
          mirrors="\$(docker info --format '{{range .RegistryConfig.Mirrors}}{{println .}}{{end}}')"
          echo "Registry Mirrors: \${mirrors}"
          printf '%s\n' "\${mirrors}" | grep -Fx '${GATE_REGISTRY_MIRROR%/}/'
EOF
    fi
    cat <<'EOF'
      - name: docker run inside the job (DinD sidecar)
        run: |
          docker version
          docker run --rm hello-world
      - name: docker build inside the job (DinD sidecar)
        run: |
          mkdir -p "$RUNNER_TEMP/dind-gate"
          cd "$RUNNER_TEMP/dind-gate"
          printf 'FROM alpine:3.20\nRUN echo built-inside-dind\n' > Dockerfile
          docker build -t dind-gate:test .
      - name: shared workspace is visible to, and writable by, the sidecar daemon
        run: |
          echo ok > "$GITHUB_WORKSPACE/gate-shared.txt"
          out="$(docker run --rm -v "$GITHUB_WORKSPACE":/w alpine:3.20 cat /w/gate-shared.txt)"
          echo "sidecar saw: ${out}"
          test "${out}" = ok
          docker run --rm -v "$GITHUB_WORKSPACE":/w alpine:3.20 sh -c 'echo nested > /w/gate-nested.txt'
          back="$(cat "$GITHUB_WORKSPACE/gate-nested.txt")"
          echo "runner read back: ${back}"
          test "${back}" = nested
      - name: a port published by the sidecar daemon is reachable on localhost
        run: |
          docker run -d --name gate-published -p 80 busybox:1.36 \
            sh -c 'mkdir -p /w && echo published-ok > /w/index.html && exec httpd -f -p 80 -h /w'
          mapping="$(docker port gate-published 80/tcp | head -n1)"
          port="${mapping##*:}"
          echo "published 80/tcp as ${mapping}"
          for host in 127.0.0.1 localhost; do
            out=""
            for _ in $(seq 1 30); do
              if out="$(curl -fsS --max-time 3 "http://${host}:${port}/")"; then
                break
              fi
              out=""
              sleep 1
            done
            echo "${host}:${port} -> ${out}"
            test "${out}" = published-ok
          done
          docker rm -f gate-published
EOF
    cat <<EOF
      - name: hold the runner briefly for scripts/live-gate.sh verify
        run: sleep ${hold_seconds}
EOF
    npm_steps_yaml
    cat <<EOF
  # A container job: the runner has the sidecar daemon bind /actions-runner/_work
  # as /__w and /actions-runner/externals as /__e into the job container, and the
  # daemon resolves both in its own filesystem. actions/checkout is a JS action,
  # so it only starts if /__e holds the runner's Node runtimes. It needs the demo
  # job so the single runner this gate allows is free (and so 'verify' keeps its
  # window on the first one).
  container-job:
    needs: demo
    runs-on: ${runs_on}
    container: debian:trixie-slim
    steps:
      - uses: actions/checkout@v4
      - name: read a file checked out into the job container
        run: |
          test -s .github/workflows/garm-live-gate.yml
          grep -Fx 'name: garm-live-gate' .github/workflows/garm-live-gate.yml
          grep -q 'Debian' /etc/os-release
EOF
  else
    cat <<'EOF'
          # Keep the job alive briefly so 'scripts/live-gate.sh verify' has a
          # window to inspect the live runner container before it exits -
          # this runner is single-job ephemeral by design (ADR-002).
          sleep 30
EOF
    npm_steps_yaml
    if is_non_jit; then
      cat <<'EOF'
      # The non-JIT entrypoint deletes the registration token as soon as it has
      # read it, so no job step may ever see it. The job runs inside the runner
      # container, so this is the path the token was delivered to.
      - name: the registration token is not visible to the job
        run: test ! -e /run/garm/registration-token
EOF
    fi
  fi
}

# watch_runner_list prints GARM's own view of this gate's runners: the scale
# set's runners (`garm-cli scaleset runner list <id>`) in scale-set mode, the
# repo's runners in pool mode.
watch_runner_list() {
  if [[ "${GARM_TARGET}" == "scaleset" ]]; then
    lookup_scaleset_id
    if [[ -n "${SCALESET_ID}" ]]; then
      garm-cli scaleset runner list "${SCALESET_ID}" || true
    else
      warn "scale set '${SCALESET_NAME}' not found yet in 'garm-cli scaleset list --repo ${REPO}' (set SCALESET_ID to skip the lookup)"
    fi
  else
    garm-cli runner list --repo "${REPO}" || true
  fi
}

step_watch() {
  if is_exit_report; then
    log "=== Step 3: nothing to trigger ==="
    log "The --exit-report runner takes no job, so there is no workflow to run. GARM"
    log "creates the runner as soon as the scale set is enabled; Step 4 waits for it."
    return 0
  fi
  log "=== Step 3: trigger the workflow and watch the runner come up ==="
  require_repo
  if [[ "${GARM_TARGET}" == "scaleset" ]]; then
    resolve_scaleset_name
  fi

  # A new job run starts here: drop the instance an earlier `verify`
  # remembered so a later `postjob` cannot silently check a previous run.
  forget_gate_instances

  local wf_name
  wf_name="$(sample_workflow_name)"
  log "Copy the following into <your-test-repo>/.github/workflows/${wf_name}.yml,"
  log "commit/push it, then trigger it (Actions tab > Run workflow, or"
  log "'gh workflow run ${wf_name}.yml' if you use the gh CLI):"
  echo
  sample_workflow_yaml
  echo
  if is_non_jit; then
    log "Non-JIT: GARM already keeps one idle runner on this pool (Step 2), so the job is"
    log "picked up as soon as it is queued. GARM may keep that runner in a pending status"
    log "although its container has registered and is idle, because GARM's runner status"
    log "reporting is JIT-only. That is a known non-JIT limitation, not a failure: verify"
    log "checks the container, not GARM's status."
  fi

  log "Watching docker ps (ALL managed runner containers on this host; informational only, verify/postjob scope to this gate's own instance) + GARM's runner list, every ${WATCH_INTERVAL_SECONDS}s"
  log "(Ctrl+C to stop early and move on to Step 4; stops on its own after ${WATCH_MAX_ITERATIONS} iterations, 0 = unbounded)."
  if [[ "${GATE_VARIANT}" == "dind" ]]; then
    log "The --dind workflow runs two jobs on two ephemeral runners: keep watching until BOTH have started so postjob can check both (watch records each gate runner instance it sees)."
  fi

  trap 'log "stopping watch (Ctrl+C)"; trap - INT; return 0' INT

  local iterations=0
  while (( WATCH_MAX_ITERATIONS == 0 || iterations < WATCH_MAX_ITERATIONS )); do
    echo "--- $(date -u +%FT%TZ) ---"
    docker ps --filter 'label=garm.docker/managed=true' --filter 'label=garm.docker/role=runner' \
      --format 'table {{.Names}}\t{{.Image}}\t{{.Status}}\t{{.Labels}}' || true
    watch_runner_list
    record_gate_runners_from_garm
    sleep "${WATCH_INTERVAL_SECONDS}"
    iterations=$(( iterations + 1 ))
  done

  trap - INT
  log "watch loop ended; continuing."
}

# --- Step 4(a-d): verify -----------------------------------------------------

# gate_instances_file is where `watch` and `verify` record the gate's runner
# instances (one name per line), so a later `postjob` (a separate invocation)
# checks teardown of every runner the gate workflow used. Only instance NAMES
# are stored, never container IDs: by postjob the containers are supposed to
# be gone.
gate_instances_file() { printf '%s/gate-instances' "${PROVIDER_CONFIG_DIR}"; }

forget_gate_instances() {
  rm -f "$(gate_instances_file)"
}

# record_gate_instance appends instance name "$1" unless already recorded.
# Anything that is not a plausible instance name (a stray table cell) is
# ignored. In the non-JIT variant the first instance wins, or the one that
# GATE_INSTANCE names: the pool keeps one idle runner (min-idle-runners 1), so
# once the job's runner is gone GARM creates a replacement, which is not part of
# the gate and must not be waited for by postjob. Callers pass only names that
# GARM lists or that a container carries: postjob takes a recorded name as
# evidence that the instance existed.
record_gate_instance() {
  local f saved=""
  [[ "$1" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || return 0
  (( ${#1} <= MAX_NAME_LEN )) || return 0
  if is_non_jit && ! grep -qxF -- "$1" <<<"$(gate_instance_names)" \
    && [[ -n "$(load_gate_instances)" ]]; then
    return 0
  fi
  f="$(gate_instances_file)"
  if [[ -e "${f}" || -L "${f}" ]]; then
    path_is_owned_regular "${f}" \
      || die "${f} must be a regular file owned by you (not a symlink). Remove it and re-run."
    saved="$(head -c 8192 "${f}")"
    if grep -qxF -- "$1" <<<"${saved}"; then
      return 0
    fi
  fi
  ensure_private_dir "${PROVIDER_CONFIG_DIR}" PROVIDER_CONFIG_DIR 0755
  { [[ -z "${saved}" ]] || printf '%s\n' "${saved}"; printf '%s\n' "$1"; } \
    | write_file_atomic "${f}" 0600
}

# record_gate_runners_from_garm records every runner GARM currently lists for
# the gate's own scale set/pool. Best-effort and quiet: watch calls it on every
# poll, and a GARM that cannot be queried yet is not an error there.
record_gate_runners_from_garm() {
  local n
  while IFS= read -r n; do
    [[ -z "${n}" ]] || record_gate_instance "${n}"
  done < <(garm_runner_names 2>/dev/null)
}

# gate_instance_names prints the names in GATE_INSTANCE, one per line.
gate_instance_names() {
  printf '%s' "${GATE_INSTANCE}" | tr ', ' '\n'
  printf '\n'
}

# recorded_gate_instances prints what watch/verify recorded, one per line.
recorded_gate_instances() {
  local f
  f="$(gate_instances_file)"
  if [[ -s "${f}" ]]; then head -c 8192 "${f}"; fi
}

# load_gate_instances prints, one per line and without duplicates, the
# instances `postjob` must scope to: everything recorded by watch/verify plus
# any names in GATE_INSTANCE. It prints nothing when none is known; the caller
# must fail, never widen the scope to the host.
load_gate_instances() {
  local f
  f="$(gate_instances_file)"
  if [[ -e "${f}" || -L "${f}" ]]; then
    path_is_owned_regular "${f}" \
      || die "${f} must be a regular file owned by you (not a symlink). Remove it and re-run."
  fi
  {
    gate_instance_names
    recorded_gate_instances
  } | while IFS= read -r line; do
    if [[ "${line}" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] && (( ${#line} <= MAX_NAME_LEN )); then
      printf '%s\n' "${line}"
    fi
  done | sort -u
}

# per_instance_docker runs a docker listing once per instance in "$1"
# (newline-separated names) with the remaining arguments plus an
# instance-name filter, and prints the combined output. Docker ANDs repeated
# label filters, so one invocation per instance is how an OR is expressed.
# It returns 1 when any of the listings failed: empty output then does not mean
# that nothing is there.
per_instance_docker() {
  local insts="$1" inst rc=0
  shift
  while IFS= read -r inst; do
    [[ -n "${inst}" ]] || continue
    docker "$@" --filter "label=garm.docker/instance-name=${inst}" || rc=1
  done <<< "${insts}"
  return "${rc}"
}

# instance_resources prints the IDs of every managed container, network and volume
# of instance "$1". It returns 1 when Docker did not answer.
instance_resources() {
  per_instance_docker "$1" ps -a --filter 'label=garm.docker/managed=true' -q \
    && per_instance_docker "$1" network ls --filter 'label=garm.docker/managed=true' -q \
    && per_instance_docker "$1" volume ls --filter 'label=garm.docker/managed=true' -q
}

# garm_runner_names prints the instance names GARM lists for this gate's own
# scale set (scale-set mode) or pool/repo (pool mode), one per line. The names
# come from the "Name" column of garm-cli's table. Returns 1 with a message on
# stderr when GARM cannot be queried; prints nothing when it lists no runner.
garm_runner_names() {
  local listing
  if [[ "${GARM_TARGET}" == "scaleset" ]]; then
    resolve_scaleset_name
    if [[ -z "${SCALESET_ID}" ]]; then
      require_repo
      lookup_scaleset_id
    fi
    if [[ -z "${SCALESET_ID}" ]]; then
      warn "scale set '${SCALESET_NAME}' not found in 'garm-cli scaleset list --repo ${REPO}' (set SCALESET_ID, or GATE_INSTANCE)"
      return 1
    fi
    listing="$(garm-cli scaleset runner list "${SCALESET_ID}" 2>&1)" \
      || { warn "garm-cli scaleset runner list ${SCALESET_ID} failed: ${listing}"; return 1; }
  else
    # Pool mode: membership of the repo is not ownership of the runner, since
    # other pools of the same repo may be running jobs. Only the gate's own
    # pool is listed, so its ID must be given.
    if [[ -z "${POOL_ID}" ]]; then
      warn "pool mode cannot tell this gate's runner from other pools' runners of the repo: set POOL_ID to the gate pool's ID (garm-cli pool list --repo <repo>), or GATE_INSTANCE to the runner's instance name"
      return 1
    fi
    listing="$(garm-cli runner list "${POOL_ID}" 2>&1)" \
      || { warn "garm-cli runner list ${POOL_ID} failed: ${listing}"; return 1; }
  fi
  printf '%s\n' "${listing}" | awk -F'|' '
    /\|/ {
      if (!col) {
        for (i = 1; i <= NF; i++) {
          f = $i; gsub(/^[ \t]+|[ \t]+$/, "", f)
          if (tolower(f) == "name") { col = i; break }
        }
        next
      }
      f = $col; gsub(/^[ \t]+|[ \t]+$/, "", f)
      if (f != "") print f
    }'
}

# resolve_runner_container selects THE runner container of this gate and sets
# RUNNER_CID and RUNNER_INSTANCE. It selects by the garm.docker/instance-name
# label, never by recency: the Docker host may also run other GARM scale sets
# and pools whose runners carry the same managed/role labels. The instance
# names come from GATE_INSTANCE or GARM's runner list for the gate's own scale
# set/pool. Exactly one runner container must match; zero or several is a
# failure (reported with bad) and returns 1.
resolve_runner_container() {
  RUNNER_CID=""
  RUNNER_INSTANCE=""
  local names name id found_cid="" found_instance="" count=0 ids recorded=""
  if [[ -n "${GATE_INSTANCE}" ]]; then
    names="$(printf '%s' "${GATE_INSTANCE}" | tr ', ' '\n')"
  elif is_non_jit && recorded="$(load_gate_instances)" && [[ -n "${recorded}" ]]; then
    # Non-JIT: the pool keeps one idle runner (min-idle-runners 1), so once the
    # job's runner is gone GARM lists a replacement that never ran the workflow.
    # The runner watch recorded for this run is the gate's runner; never swap in
    # whatever the pool lists now.
    names="${recorded}"
  else
    recorded=""
    names="$(garm_runner_names)" \
      || { bad "could not read this gate's runner list from GARM, so the gate's own runner cannot be identified (set GATE_INSTANCE to the runner's instance name to bypass the lookup)"; return 1; }
    if is_non_jit && [[ -n "${names}" ]]; then
      warn "no gate runner instance was recorded for this run (watch records it as soon as it sees it), so verify takes the runner GARM lists now; if the workflow already finished it may be the replacement idle runner. Run 'watch' before triggering the job."
    fi
  fi
  if [[ -z "${names}" ]]; then
    bad "GARM lists no runner for this gate's scale set/pool - has it created one yet? (Step 3)"
    return 1
  fi
  while IFS= read -r name; do
    [[ -n "${name}" ]] || continue
    ids="$(docker ps -a --filter 'label=garm.docker/managed=true' --filter 'label=garm.docker/role=runner' \
      --filter "label=garm.docker/instance-name=${name}" -q)"
    while IFS= read -r id; do
      [[ -n "${id}" ]] || continue
      count=$(( count + 1 ))
      found_cid="${id}"
      found_instance="${name}"
    done <<< "${ids}"
  done <<< "${names}"
  if (( count == 0 )) && [[ -n "${recorded}" ]]; then
    bad "verification window missed: the gate runner recorded for this run ($(printf '%s' "${names}" | tr '\n' ' ')) is already gone, and verify does not inspect its replacement idle runner. Trigger a fresh job: re-run 'watch' (it records the runner that will take the job), and run 'verify' while the job holds"
    return 1
  fi
  if (( count == 0 )); then
    bad "no runner container carries garm.docker/instance-name matching this gate's runner(s): $(printf '%s' "${names}" | tr '\n' ' ') (the container may not exist yet, or may already be gone)"
    return 1
  fi
  if (( count > 1 )); then
    bad "${count} runner containers match this gate's runner(s) ($(printf '%s' "${names}" | tr '\n' ' ')); refusing to guess. Set GATE_INSTANCE to the one to check (the gate is meant to run with max-runners 1)"
    return 1
  fi
  RUNNER_CID="${found_cid}"
  RUNNER_INSTANCE="${found_instance}"
}

label_value() {
  docker inspect -f "{{ index .Config.Labels \"$2\" }}" "$1" 2>/dev/null
}

verify_labels() {
  local cid="$1"
  log "-- (a) runner container labels --"
  if [[ "$(label_value "${cid}" garm.docker/managed)" == "true" ]]; then
    ok "garm.docker/managed=true"
  else
    bad "garm.docker/managed is not 'true'"
  fi
  if [[ "$(label_value "${cid}" garm.docker/role)" == "runner" ]]; then
    ok "garm.docker/role=runner"
  else
    bad "garm.docker/role is not 'runner'"
  fi
  if [[ -n "$(label_value "${cid}" garm.docker/controller-id)" ]]; then
    ok "garm.docker/controller-id is set"
  else
    bad "garm.docker/controller-id is missing"
  fi
  if [[ -n "$(label_value "${cid}" garm.docker/instance-name)" ]]; then
    ok "garm.docker/instance-name is set"
  else
    bad "garm.docker/instance-name is missing"
  fi
}

# Runner workdir and DinD socket dir; keep in sync with internal/spec
# (RunnerWorkDir in mounts.go, DindSocketDir, DindStateDir and
# DindSocketGID in dind.go, RunnerExternalsDir in externals.go, CredentialDir
# in mounts.go).
RUNNER_WORKDIR="/actions-runner/_work"
DIND_SOCKET_DIR="/run"
DIND_STATE_DIR="/var/lib/docker"
RUNNER_EXTERNALS_DIR="/actions-runner/externals"
RUNNER_CRED_DIR="/run/garm"
DIND_SOCKET_GID="2000"
# The runner user (RunnerUID:RunnerGID in mounts.go), and the credential files
# (JITCredentialFiles in internal/metadata/credentials.go; config.sh writes the same
# three without JIT).
RUNNER_OWNER="1001:1001"
CREDENTIAL_FILES=(runner credentials credentials_rsaparams)

# job_network_name prints the name of the labeled per-job network of instance "$1".
job_network_name() {
  docker network ls \
    --filter "label=garm.docker/managed=true" \
    --filter "label=garm.docker/resource=job-network" \
    --filter "label=garm.docker/instance-name=$1" \
    --format '{{.Name}}' | head -n1
}

# instance_volume_name prints the name of instance "$1"'s labeled volume of
# resource kind "$2" (workspace, socket, dind-state).
instance_volume_name() {
  docker volume ls \
    --filter "label=garm.docker/managed=true" \
    --filter "label=garm.docker/resource=$2" \
    --filter "label=garm.docker/instance-name=$1" \
    --format '{{.Name}}' | head -n1
}

# container_networks prints the names of the networks container "$1" is attached to.
container_networks() {
  docker inspect -f '{{range $name, $_ := .NetworkSettings.Networks}}{{println $name}}{{end}}' "$1"
}

# container_has_volume_mount succeeds when container "$1" has a named-volume
# mount of volume "$2" at destination "$3".
container_has_volume_mount() {
  grep -qxF "volume|$2|$3" < <(docker inspect -f '{{range .Mounts}}{{.Type}}|{{.Name}}|{{.Destination}}{{println}}{{end}}' "$1")
}

# container_networks_are_exactly succeeds when container "$1" is attached to
# exactly one network and it is named "$2" (the spec sets the per-job network
# as the SOLE attachment via NetworkMode).
container_networks_are_exactly() {
  [[ "$(container_networks "$1" | sed '/^$/d')" == "$2" ]]
}

# container_mount_dests prints the sorted mount destinations of container "$1".
container_mount_dests() {
  docker inspect -f '{{range .Mounts}}{{.Destination}}{{println}}{{end}}' "$1" | sed '/^$/d' | sort
}

# container_mount_rw prints "true"/"false" for the RW flag of the mount of
# container "$1" at destination "$2", or nothing when there is no such mount.
container_mount_rw() {
  docker inspect -f '{{range .Mounts}}{{.Destination}}|{{.RW}}{{println}}{{end}}' "$1" \
    | awk -F'|' -v d="$2" '$1 == d { print $2; exit }'
}

# verify_workspace_mount_rw checks that container "$1" ("$2" names it) has its
# workspace volume mounted READ-WRITE at RUNNER_WORKDIR. Both the runner and
# the DinD sidecar get the same NamedWorkspaceMount (internal/spec/mounts.go,
# NamedWorkspaceMount: no ReadOnly; used for the runner in mounts.go and for the
# sidecar in dind.go), and jobs, including nested containers started through
# the sidecar's daemon, write into the job workspace.
verify_workspace_mount_rw() {
  local rw
  rw="$(container_mount_rw "$1" "${RUNNER_WORKDIR}")"
  case "${rw}" in
    true)  ok "$2 mounts its workspace volume read-write at ${RUNNER_WORKDIR}" ;;
    false) bad "$2 mounts its workspace volume READ-ONLY at ${RUNNER_WORKDIR} (the spec mounts it read-write; job and nested-container writes into the workspace would fail)" ;;
    *)     bad "$2 has no mount at ${RUNNER_WORKDIR}, so its workspace read-write flag cannot be checked" ;;
  esac
}

# verify_no_extra_privileges checks "$1" ("$2" names it) has none of the
# privilege widenings the spec never sets on the runner: no added
# capabilities, devices or security options, and no host PID/IPC/UTS/user
# namespace.
verify_no_extra_privileges() {
  local cid="$1" what="$2" extras
  extras="$(docker inspect -f '{{len .HostConfig.CapAdd}} {{len .HostConfig.Devices}} {{len .HostConfig.SecurityOpt}}' "${cid}")"
  if [[ "${extras}" == "0 0 0" ]]; then
    ok "${what}: no added capabilities, devices or security options"
  else
    bad "${what}: unexpected CapAdd/Devices/SecurityOpt counts '${extras}' (spec sets none)"
  fi
  verify_no_host_namespaces "${cid}" "${what}" "no host PID/IPC/UTS/user namespace"
}

# verify_no_host_namespaces checks "$1" ("$2" names it) shares no PID, IPC, UTS or
# user namespace with the host; "$3" is the PASS text.
verify_no_host_namespaces() {
  local ns
  if ! ns="$(docker inspect -f '{{.HostConfig.PidMode}}|{{.HostConfig.IpcMode}}|{{.HostConfig.UTSMode}}|{{.HostConfig.UsernsMode}}' "$1")" \
    || [[ "${ns}" != *'|'* ]]; then
    bad "$2: docker inspect failed, so its namespace modes were not checked"
  elif grep -qw host <<<"${ns}"; then
    bad "$2: shares a host namespace (${ns})"
  else
    ok "$2: $3"
  fi
}

# verify_ipv6_disabled checks "$1" ("$2" names it) cannot use ::1 as
# `localhost`. The job network has no IPv6; with ::1 live, a server bound to
# `localhost` would sit on ::1, unreachable for clients that skip it (Node,
# AI_ADDRCONFIG). Normally that holds because the runner is created with IPv6
# disabled in its network namespace (internal/spec/mounts.go, RunnerIPv6Sysctl),
# which leaves IPv6 off on lo. On a Docker host whose kernel has no IPv6 at all
# the daemon cannot apply that sysctl and the provider recreates the runner
# without it; there /proc/sys/net/ipv6 is absent, ::1 cannot exist, and both
# checks are reported as such rather than failed. If the daemon refused the
# sysctl for another reason (permission, read-only /proc/sys, policy), the
# provider also retries without it but warns that IPv6 may remain enabled;
# that degraded case fails here by name. /etc/hosts is only reported: Engine
# 25 and earlier keep a dead `::1 localhost` line, 26+ omits it.
verify_ipv6_disabled() {
  local cid="$1" what="$2" sysctl lo_ipv6 hosts_line
  sysctl="$(docker inspect -f '{{index .HostConfig.Sysctls "net.ipv6.conf.all.disable_ipv6"}}' "${cid}" 2>/dev/null)"
  # "1"/"0" from lo, "absent" when the kernel has no IPv6, "" if exec failed.
  lo_ipv6="$(docker exec "${cid}" sh -c 'if [ -d /proc/sys/net/ipv6 ]; then cat /proc/sys/net/ipv6/conf/lo/disable_ipv6; else echo absent; fi' 2>/dev/null)"

  if [[ "${sysctl}" == "1" ]]; then
    ok "${what}: net.ipv6.conf.all.disable_ipv6=1"
  elif [[ "${lo_ipv6}" == "absent" ]]; then
    warn "${what}: created without net.ipv6.conf.all.disable_ipv6: the Docker host has no IPv6, so the provider retried without the sysctl"
  else
    bad "${what}: net.ipv6.conf.all.disable_ipv6 is '${sysctl}' although the host has IPv6 (the spec sets 1): degraded, the daemon refused the sysctl and the provider retried without it (see its warning), or the spec no longer sets it"
  fi

  case "${lo_ipv6}" in
    1) ok "${what}: IPv6 is disabled on lo, so ::1 is not usable as localhost" ;;
    absent) ok "${what}: the host kernel has no IPv6, so ::1 is not usable as localhost" ;;
    0) bad "${what}: IPv6 is enabled on lo, so ::1 is usable as localhost and a server bound to localhost may be unreachable via 127.0.0.1 (degraded: the IPv6 sysctl was not applied)" ;;
    *) bad "${what}: cannot read lo disable_ipv6 ('${lo_ipv6}'); cannot tell whether ::1 is usable as localhost" ;;
  esac

  hosts_line="$(docker exec "${cid}" grep '^::1' /etc/hosts 2>/dev/null)"
  log "${what}: /etc/hosts ::1 line: ${hosts_line:-(none)}"
}

# cache_disabled_in_config succeeds when the provider config file sets
# `enabled = false` inside its [cache] table. [cache].enabled defaults to true
# (internal/config/cache.go defaultCache, wired in config.go), and when the
# cache is enabled CreateInstance provisions and mounts the shared externals
# volume for EVERY allocation regardless of entity scope
# (internal/provider/create.go, the "4b. Externals cache" block gated only on
# p.cfg.Cache.Enabled). The generated gate config never touches [cache].
cache_disabled_in_config() {
  [[ -f "${PROVIDER_CONFIG_FILE}" ]] || return 1
  awk '
    /^[[:space:]]*\[/ { in_cache = ($0 ~ /^[[:space:]]*\[cache\][[:space:]]*(#.*)?$/) }
    in_cache && /^[[:space:]]*enabled[[:space:]]*=[[:space:]]*false([[:space:]]*(#.*)?)?$/ { found = 1 }
    END { exit !found }
  ' "${PROVIDER_CONFIG_FILE}"
}

# verify_topology checks the two OTHER per-allocation resources every
# CreateInstance provisions alongside the runner container
# (ADR-001/ADR-004): the per-job network (the claim marker; ADR-004's
# nonce-scoped teardown all hinges on it existing and being labeled) and the
# named, labeled workspace volume. Both are
# looked up by label rather than by name, since the workspace volume's name
# embeds a create-nonce this script does not otherwise learn
# (internal/spec/names.go's WorkspaceVolumeName).
verify_topology() {
  local cid="$1"
  local instance
  instance="$(label_value "${cid}" garm.docker/instance-name)"
  log "-- (a, continued) job network + workspace volume (labeled AND wired to the runner) --"
  if [[ -z "${instance}" ]]; then
    bad "cannot check the job network/workspace volume - garm.docker/instance-name was missing on the runner container"
    return
  fi

  local net_name nets
  net_name="$(job_network_name "${instance}")"
  if [[ -z "${net_name}" ]]; then
    bad "no labeled per-job network found for instance ${instance}"
  else
    ok "per-job network exists and carries garm.docker/resource=job-network (${net_name}; ADR-001/ADR-004 claim marker)"
    if grep -qxF "${net_name}" < <(container_networks "${cid}"); then
      ok "runner container is attached to the labeled per-job network ${net_name}"
    else
      bad "runner container is NOT attached to the labeled per-job network ${net_name} (attached to: $(container_networks "${cid}" | tr '\n' ' '))"
    fi
    if ! nets="$(container_networks "${cid}")"; then
      bad "docker inspect of the runner container failed, so it was not checked for the default 'bridge' network"
    elif grep -qx bridge <<<"${nets}"; then
      bad "runner container is attached to the default 'bridge' network"
    else
      ok "runner container is not attached to the default 'bridge' network"
    fi
    if container_networks_are_exactly "${cid}" "${net_name}"; then
      ok "runner container's only network is the per-job network"
    else
      bad "runner container is attached to more than the per-job network"
    fi
  fi

  local vol_name
  vol_name="$(instance_volume_name "${instance}" workspace)"
  if [[ -z "${vol_name}" ]]; then
    bad "no labeled workspace volume found for instance ${instance}"
  else
    ok "named workspace volume exists and carries garm.docker/resource=workspace (${vol_name})"
    if container_has_volume_mount "${cid}" "${vol_name}" "${RUNNER_WORKDIR}"; then
      ok "runner container mounts the labeled workspace volume ${vol_name} at ${RUNNER_WORKDIR}"
    else
      bad "runner container does not mount the labeled workspace volume ${vol_name} at ${RUNNER_WORKDIR}"
    fi
  fi
  verify_workspace_mount_rw "${cid}" "runner container"

  local tmpfs_opts
  tmpfs_opts="$(docker inspect -f '{{index .HostConfig.Tmpfs "'"${RUNNER_CRED_DIR}"'"}}' "${cid}" 2>/dev/null)"
  if [[ -n "${tmpfs_opts}" ]] \
      && [[ ",${tmpfs_opts}," == *,noexec,* && ",${tmpfs_opts}," == *,nosuid,* && ",${tmpfs_opts}," == *,nodev,* \
            && ",${tmpfs_opts}," == *,size=16777216,* && ",${tmpfs_opts}," == *,mode=0700,* && ",${tmpfs_opts}," == *,uid=1001,* && ",${tmpfs_opts}," == *,gid=1001,* ]]; then
    ok "credential tmpfs at ${RUNNER_CRED_DIR} is noexec,nosuid,nodev, size=16777216 (16 MiB), mode 0700, owned by the runner uid/gid"
  else
    bad "credential tmpfs at ${RUNNER_CRED_DIR} has unexpected options: '${tmpfs_opts}'"
  fi

  local ext_rw
  ext_rw="$(container_mount_rw "${cid}" "${RUNNER_EXTERNALS_DIR}")"
  case "${ext_rw}" in
    false) ok "shared externals volume is mounted read-only at ${RUNNER_EXTERNALS_DIR}" ;;
    true)  bad "shared externals volume at ${RUNNER_EXTERNALS_DIR} is mounted READ-WRITE (it is shared across repositories and must be read-only)" ;;
    *)
      if cache_disabled_in_config; then
        log "  (informational, not PASS/FAIL: no volume mounted at ${RUNNER_EXTERNALS_DIR} - [cache] enabled = false in ${PROVIDER_CONFIG_FILE})"
      else
        bad "no volume mounted at ${RUNNER_EXTERNALS_DIR}, but the cache is enabled (the default) and externals are mounted for every allocation when it is"
      fi
      ;;
  esac

  verify_no_extra_privileges "${cid}" "runner container"
  verify_ipv6_disabled "${cid}" "runner container"

  local cache_vols scoped_cache
  if ! scoped_cache="$(job_scoped_cache_volumes "${instance}")"; then
    bad "docker volume ls failed, so job-scoped volumes were not checked for garm.docker/cache=true"
  elif [[ -n "${scoped_cache}" ]]; then
    bad "job-scoped volume(s) also carry garm.docker/cache=true (teardown would skip them, so they would leak): $(printf '%s' "${scoped_cache}" | tr '\n' ' ')"
  else
    ok "no job-scoped volume carries garm.docker/cache=true (cache volumes have no instance-name)"
  fi
  cache_vols="$(persistent_cache_volumes | sed '/^$/d' | wc -l | tr -d ' ')"
  log "  (informational, not PASS/FAIL: ${cache_vols} persistent cache volume(s) present - toolcache/pnpm/externals/diag persist across jobs by design, ADR-003)"
}

# job_scoped_cache_volumes prints the names of managed volumes that carry
# garm.docker/cache=true AND garm.docker/instance-name. That combination must
# never exist: a persistent cache volume carries cache=true and NO
# instance-name (internal/spec/labels.go: LabelCache, MatchesPredicate), while
# the job-scoped workspace/socket/dind-state volumes carry an instance-name and
# must be torn down. A job-scoped volume that also gained cache=true would be
# skipped by teardown (MatchesPredicate rejects cache=true), i.e. leak.
# With an instance name as "$1" only that instance's volumes are considered
# (the gate's own check); without one, every instance on the host is.
job_scoped_cache_volumes() {
  local instance_filter='label=garm.docker/instance-name'
  [[ -z "${1:-}" ]] || instance_filter="label=garm.docker/instance-name=$1"
  docker volume ls \
    --filter 'label=garm.docker/managed=true' \
    --filter 'label=garm.docker/cache=true' \
    --filter "${instance_filter}" \
    --format '{{.Name}}'
}

# persistent_cache_volumes prints the names of the legitimate persistent cache
# volumes (ADR-003): managed, cache=true, and no instance-name. Volumes that
# carry an instance-name are deliberately NOT exempted here, whatever else
# they are labeled. Returns 1 when Docker did not answer.
persistent_cache_volumes() {
  local all scoped
  all="$(docker volume ls --filter 'label=garm.docker/managed=true' --filter 'label=garm.docker/cache=true' --format '{{.Name}}')" || return 1
  scoped="$(job_scoped_cache_volumes)" || return 1
  if [[ -n "${scoped}" ]]; then
    printf '%s\n' "${all}" | command grep -vxF -f <(printf '%s\n' "${scoped}") || true
  else
    printf '%s\n' "${all}"
  fi
}

# verify_no_host_mounts fails if container "$1" ("$2" names it in output) has
# ANY bind mount or any docker.sock mount. This provider creates only named
# volumes and a tmpfs - no code path emits a bind mount (git grep
# 'TypeBind|Binds' internal/) - so "no bind mount at all" is the stronger,
# still-true form of "no host docker.sock", and it applies to the DinD
# sidecar too (it serves its own daemon over a named socket volume).
verify_no_host_mounts() {
  local cid="$1" what="$2" mount_types
  if ! mount_types="$(docker inspect -f '{{range .Mounts}}{{.Type}}{{"\n"}}{{end}}' "${cid}")"; then
    bad "${what}: docker inspect failed, so its mounts were not checked"
  elif [[ -z "${mount_types}" ]]; then
    bad "${what}: docker inspect lists no mount at all, not even the workspace volume, so this proves nothing about bind mounts"
  elif grep -qx bind <<<"${mount_types}"; then
    bad "${what}: found a bind mount (this provider only creates named volumes and a tmpfs) - check for a docker.sock bind"
  else
    ok "${what}: no host bind mount, no host docker.sock"
  fi
}

# verify_sidecar_mount_set checks the DinD sidecar "$2" mounts exactly the
# socket, dind-state and workspace volumes, plus - when the runner "$1" has the
# shared externals volume (the externals cache is on, the default) - that same
# volume READ-ONLY at RUNNER_EXTERNALS_DIR. A job container (`container:`) has
# the runner ask the daemon to bind the externals dir into it as /__e, and the
# daemon resolves that source in the sidecar's own filesystem, so the sidecar
# needs the volume too (ADR-001, 2026-10-29 amendment). With the cache disabled
# the runner has no externals volume and the sidecar gets none; JS actions in a
# job container then cannot work. No other cache volume is ever shared into the
# sidecar.
verify_sidecar_mount_set() {
  local cid="$1" did="$2" want have runner_ext_vol sidecar_ext_vol sidecar_ext_rw
  if ! runner_ext_vol="$(docker inspect -f '{{range .Mounts}}{{.Destination}}|{{.Name}}{{println}}{{end}}' "${cid}" \
    | awk -F'|' -v d="${RUNNER_EXTERNALS_DIR}" '$1 == d { print $2 }')"; then
    bad "docker inspect of the runner container failed, so the sidecar's mounts were not compared with it"
    return
  fi
  want="${RUNNER_WORKDIR}
${DIND_SOCKET_DIR}
${DIND_STATE_DIR}"
  if [[ -n "${runner_ext_vol}" ]]; then
    want="${want}
${RUNNER_EXTERNALS_DIR}"
  fi
  want="$(printf '%s\n' "${want}" | sort)"
  have="$(container_mount_dests "${did}")"
  if [[ "${have}" == "${want}" ]]; then
    if [[ -n "${runner_ext_vol}" ]]; then
      ok "sidecar has exactly the socket, dind-state, workspace and shared externals mounts (no other cache volumes)"
    else
      ok "sidecar has exactly the socket, dind-state and workspace mounts (no cache volumes)"
    fi
  else
    bad "sidecar mount destinations are not exactly {$(printf '%s' "${want}" | tr '\n' ' ')}: $(printf '%s' "${have}" | tr '\n' ' ')"
  fi
  [[ -n "${runner_ext_vol}" ]] || return 0
  sidecar_ext_vol="$(docker inspect -f '{{range .Mounts}}{{.Destination}}|{{.Name}}{{println}}{{end}}' "${did}" \
    | awk -F'|' -v d="${RUNNER_EXTERNALS_DIR}" '$1 == d { print $2; exit }')"
  sidecar_ext_rw="$(container_mount_rw "${did}" "${RUNNER_EXTERNALS_DIR}")"
  if [[ "${sidecar_ext_vol}" == "${runner_ext_vol}" && "${sidecar_ext_rw}" == "false" ]]; then
    ok "sidecar mounts the runner's externals volume ${runner_ext_vol} read-only at ${RUNNER_EXTERNALS_DIR} (a container job's /__e bind resolves to it)"
  else
    bad "sidecar externals mount at ${RUNNER_EXTERNALS_DIR} is volume '${sidecar_ext_vol}' (rw=${sidecar_ext_rw}), expected the runner's '${runner_ext_vol}' read-only"
  fi
}

# verify_dind_shared_netns checks that the DinD sidecar "$2" joins the network
# namespace of the runner "$1" (ADR-001, shared network namespace amendment):
# its NetworkMode is container:<runner's full ID>, it has no network
# attachment of its own (the runner's per-job network attachment is checked
# in verify_topology), and both containers report the same network namespace.
verify_dind_shared_netns() {
  local cid="$1" did="$2" runner_id mode nets runner_ns dind_ns
  runner_id="$(docker inspect -f '{{.Id}}' "${cid}")"
  mode="$(docker inspect -f '{{.HostConfig.NetworkMode}}' "${did}")"
  if [[ "${mode}" == "container:${runner_id}" ]]; then
    ok "sidecar joins the runner's network namespace (NetworkMode=container:<runner id>)"
  else
    bad "sidecar NetworkMode is '${mode}', expected container:${runner_id} (the runner's network namespace)"
  fi
  if ! nets="$(container_networks "${did}")"; then
    bad "docker inspect of the sidecar failed, so its network attachments were not checked"
  elif [[ -z "$(sed '/^$/d' <<<"${nets}")" ]]; then
    ok "sidecar has no network attachment of its own"
  else
    bad "sidecar is attached to networks of its own: $(tr '\n' ' ' <<<"${nets}")"
  fi
  runner_ns="$(docker exec "${cid}" readlink /proc/self/ns/net 2>/dev/null)"
  dind_ns="$(docker exec "${did}" readlink /proc/self/ns/net 2>/dev/null)"
  if [[ -n "${runner_ns}" && "${runner_ns}" == "${dind_ns}" ]]; then
    ok "runner and sidecar share one network namespace (${runner_ns})"
  else
    bad "runner network namespace '${runner_ns}' differs from the sidecar's '${dind_ns}'"
  fi
}

# verify_published_port_on_localhost starts a nested busybox httpd through the
# runner "$1"'s DOCKER_HOST with an ephemeral published port (-p 80, the shape
# testcontainers uses), then fetches it from inside the runner via 127.0.0.1
# and localhost. That works only when the sidecar shares the runner's network
# namespace; with a separate namespace the port is bound in the sidecar's and
# the runner gets "connection refused". The nested container is removed
# afterwards.
verify_published_port_on_localhost() {
  local cid="$1" name="garm-verify-published-port" mapping port host out i
  docker exec "${cid}" docker rm -f "${name}" >/dev/null 2>&1 || true
  if ! docker exec "${cid}" docker run -d --quiet --name "${name}" -p 80 busybox:1.36 \
      sh -c 'mkdir -p /w && echo published-ok > /w/index.html && exec httpd -f -p 80 -h /w' >/dev/null; then
    bad "could not start a nested httpd with a published port through the runner's DOCKER_HOST"
    return
  fi
  mapping="$(docker exec "${cid}" docker port "${name}" 80/tcp | head -n1)"
  port="${mapping##*:}"
  if [[ ! "${port}" =~ ^[0-9]+$ ]]; then
    bad "could not read the published host port from 'docker port' ('${mapping}')"
    docker exec "${cid}" docker rm -f "${name}" >/dev/null 2>&1 || true
    return
  fi
  for host in 127.0.0.1 localhost; do
    out=""
    for i in $(seq 1 30); do
      if out="$(docker exec "${cid}" curl -fsS --max-time 3 "http://${host}:${port}/" 2>/dev/null)"; then
        break
      fi
      out=""
      sleep 1
    done
    if [[ "${out}" == "published-ok" ]]; then
      ok "a port published by the sidecar's daemon (${mapping}) is reachable from the runner at ${host}:${port}"
    else
      bad "a port published by the sidecar's daemon (${mapping}) is NOT reachable from the runner at ${host}:${port} after ${i}s (sidecar not in the runner's network namespace?)"
    fi
  done
  docker exec "${cid}" docker rm -f "${name}" >/dev/null 2>&1 || true
}

# verify_dind_topology checks the privileged-sidecar allocation (ADR-001):
# the role=dind sidecar container and its labels, Privileged=true (the one
# deliberate exception, documented residual risk), no bind mounts, the
# runner's DOCKER_HOST, the labeled socket and dind-state volumes, and the
# flavor's memory limits. For the none variant it instead asserts that NO
# sidecar exists.
verify_dind_topology() {
  local cid="$1" instance did
  instance="$(label_value "${cid}" garm.docker/instance-name)"
  if [[ -z "${instance}" ]]; then
    bad "cannot look for a DinD sidecar: the runner's garm.docker/instance-name label could not be read"
    return
  fi
  if ! did="$(docker ps -a --filter 'label=garm.docker/managed=true' \
    --filter 'label=garm.docker/role=dind' \
    --filter "label=garm.docker/instance-name=${instance}" -q)"; then
    bad "docker ps failed, so it is unknown whether instance ${instance} has a DinD sidecar"
    return
  fi
  did="${did%%$'\n'*}"

  if [[ "${GATE_VARIANT}" != "dind" ]]; then
    log "-- (b, continued) no DinD sidecar in dind_mode=none --"
    if [[ -z "${did}" ]]; then
      ok "no role=dind sidecar exists for instance ${instance}"
    else
      bad "unexpected DinD sidecar ${did} in the none variant"
    fi
    return
  fi

  log "-- (b, continued) DinD sidecar topology (privileged-sidecar) --"
  if [[ -z "${did}" ]]; then
    bad "no role=dind sidecar container found for instance ${instance}"
    return
  fi
  ok "DinD sidecar container exists (${did})"
  if [[ "$(label_value "${did}" garm.docker/managed)" == "true" ]]; then
    ok "sidecar: garm.docker/managed=true"
  else
    bad "sidecar: garm.docker/managed is not 'true'"
  fi
  if [[ -n "$(label_value "${did}" garm.docker/controller-id)" ]]; then
    ok "sidecar: garm.docker/controller-id is set"
  else
    bad "sidecar: garm.docker/controller-id is missing"
  fi
  if [[ "$(label_value "${did}" garm.docker/instance-name)" == "${instance}" ]]; then
    ok "sidecar: garm.docker/instance-name matches the runner's"
  else
    bad "sidecar: garm.docker/instance-name does not match the runner's"
  fi

  if [[ "$(docker inspect -f '{{.State.Running}}' "${did}")" == "true" ]]; then
    ok "sidecar is running"
  else
    bad "sidecar is not running"
  fi
  if [[ "$(docker inspect -f '{{.HostConfig.Privileged}}' "${did}")" == "true" ]]; then
    ok "sidecar is Privileged=true (expected for privileged-sidecar; ADR-001 residual risk)"
  else
    bad "sidecar is not Privileged=true - not the privileged-sidecar mode this variant requests"
  fi
  verify_no_host_mounts "${did}" "DinD sidecar"

  if grep -qx 'DOCKER_HOST=unix:///run/docker.sock' < <(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "${cid}"); then
    ok "runner DOCKER_HOST=unix:///run/docker.sock (the shared socket volume, not a host socket)"
  else
    bad "runner DOCKER_HOST is not unix:///run/docker.sock"
  fi
  if docker exec "${cid}" docker version --format '{{.Server.Version}}' >/dev/null 2>&1; then
    ok "runner container reaches the sidecar's daemon via DOCKER_HOST"
  else
    bad "runner container cannot reach the sidecar's daemon ('docker exec ${cid} docker version' failed)"
  fi

  local res
  for res in socket dind-state; do
    if [[ -n "$(docker volume ls --filter 'label=garm.docker/managed=true' \
        --filter "label=garm.docker/resource=${res}" \
        --filter "label=garm.docker/instance-name=${instance}" -q | head -n1)" ]]; then
      ok "labeled ${res} volume exists"
    else
      bad "no labeled ${res} volume for instance ${instance}"
    fi
  done

  local ws_vol
  ws_vol="$(instance_volume_name "${instance}" workspace)"
  if [[ -n "${ws_vol}" ]] && container_has_volume_mount "${did}" "${ws_vol}" "${RUNNER_WORKDIR}"; then
    ok "sidecar mounts the labeled workspace volume ${ws_vol} at ${RUNNER_WORKDIR}"
  else
    bad "sidecar does not mount the labeled workspace volume '${ws_vol}' at ${RUNNER_WORKDIR} (a nested 'docker run -v \"\$PWD\":/work' would bind an empty path)"
  fi
  verify_workspace_mount_rw "${did}" "sidecar"

  verify_sidecar_mount_set "${cid}" "${did}"
  if grep -qx "${DIND_SOCKET_GID}" < <(docker inspect -f '{{range .HostConfig.GroupAdd}}{{.}}{{println}}{{end}}' "${cid}"); then
    ok "runner has supplementary group ${DIND_SOCKET_GID} (the dockerd socket group)"
  else
    bad "runner is missing supplementary group ${DIND_SOCKET_GID} (the unprivileged runner user could not use the socket)"
  fi
  verify_no_host_namespaces "${did}" sidecar "no host PID/IPC/UTS/user namespace (privileged, but not sharing host namespaces)"

  local state_vol
  state_vol="$(instance_volume_name "${instance}" dind-state)"
  if [[ -n "${state_vol}" ]] && container_has_volume_mount "${did}" "${state_vol}" "${DIND_STATE_DIR}"; then
    ok "sidecar mounts the labeled dind-state volume ${state_vol} at ${DIND_STATE_DIR}"
  else
    bad "sidecar does not mount the labeled dind-state volume '${state_vol}' at ${DIND_STATE_DIR}"
  fi

  verify_dind_shared_netns "${cid}" "${did}"
  verify_published_port_on_localhost "${cid}"

  local sock_vol
  sock_vol="$(instance_volume_name "${instance}" socket)"
  if [[ -n "${sock_vol}" ]] && container_has_volume_mount "${cid}" "${sock_vol}" "${DIND_SOCKET_DIR}"; then
    ok "runner mounts the labeled socket volume ${sock_vol} at ${DIND_SOCKET_DIR}"
  else
    bad "runner does not mount the labeled socket volume '${sock_vol}' at ${DIND_SOCKET_DIR}"
  fi
  if [[ -n "${sock_vol}" ]] && container_has_volume_mount "${did}" "${sock_vol}" "${DIND_SOCKET_DIR}"; then
    ok "sidecar mounts the labeled socket volume ${sock_vol} at ${DIND_SOCKET_DIR}"
  else
    bad "sidecar does not mount the labeled socket volume '${sock_vol}' at ${DIND_SOCKET_DIR}"
  fi

  local runner_mem dind_mem
  runner_mem="$(docker inspect -f '{{.HostConfig.Memory}}' "${cid}")"
  dind_mem="$(docker inspect -f '{{.HostConfig.Memory}}' "${did}")"
  if [[ "${runner_mem}" == "6442450944" ]]; then
    ok "runner memory limit is ${DIND_RUNNER_MEMORY} (flavor ${DIND_FLAVOR_NAME})"
  else
    bad "runner memory limit is ${runner_mem}, expected 6442450944 (${DIND_RUNNER_MEMORY})"
  fi
  if [[ "${dind_mem}" == "4294967296" ]]; then
    ok "sidecar memory limit is ${DIND_DIND_MEMORY} (flavor ${DIND_FLAVOR_NAME})"
  else
    bad "sidecar memory limit is ${dind_mem}, expected 4294967296 (${DIND_DIND_MEMORY})"
  fi
}

# mirror_catalog_has prints "present" or "absent" when the mirror's
# GET /v2/_catalog (queried from inside the runner "$1", the same network path
# the sidecar's dockerd uses) can be read, and "unavailable" otherwise (a
# mirror that is not a distribution registry, an HTTP error, or no route).
# "$2" is the repository to look for. The page size is raised to 1000, the
# distribution maximum; a mirror holding more repositories than that is
# paginated, and the access-log check below is the authoritative one.
mirror_catalog_has() {
  local cid="$1" repo="$2" body curl_opts=(-fsS --max-time 15)
  # An https mirror with a certificate the sidecar does not trust is only
  # usable through insecure_registries; curl then needs -k as well.
  [[ -z "${GATE_INSECURE_REGISTRY}" ]] || curl_opts+=(-k)
  if ! body="$(docker exec "${cid}" curl "${curl_opts[@]}" "${GATE_REGISTRY_MIRROR%/}/v2/_catalog?n=1000" 2>/dev/null)"; then
    printf 'unavailable'
    return
  fi
  if grep -qF "\"${repo}\"" <<< "${body}"; then
    printf 'present'
  else
    printf 'absent'
  fi
}

# verify_registry_mirror is the opt-in registry mirror check (GATE_REGISTRY_MIRROR,
# dind variant). It does nothing when no mirror is configured. For the live
# runner "$1" it checks that:
#   1. the sidecar's dockerd was started with --registry-mirror=<mirror> and,
#      only when GATE_INSECURE_REGISTRY is set, --insecure-registry=<entry>
#      (so an http:// mirror is exercised WITHOUT an insecure-registries entry
#      by default: dockerd takes the scheme from the mirror URL);
#   2. `docker info` through the runner's DOCKER_HOST (the sidecar's daemon)
#      lists the mirror under Registry Mirrors, with dockerd's trailing slash;
#   3. a pull of GATE_MIRROR_PULL_IMAGE (a Docker Hub official image, removed
#      first so the pull is real) succeeds, and is observed at the mirror: in
#      the mirror's access log since just before the pull when
#      GATE_MIRROR_LOG_CONTAINER names its container on this host (the
#      authoritative check), else by the repository appearing in the mirror's
#      /v2/_catalog (a distribution registry; when the mirror already held the
#      repository, or its catalog could not be read before the pull, this cannot
#      prove that THIS pull used it, which is a warning and not a PASS).
verify_registry_mirror() {
  local cid="$1"
  [[ -n "${GATE_REGISTRY_MIRROR}" ]] || return 0

  log "-- (b, continued) registry mirror (${GATE_REGISTRY_MIRROR}) --"
  local instance did argv want_mirror
  instance="$(label_value "${cid}" garm.docker/instance-name)"
  did="$(docker ps -a --filter 'label=garm.docker/managed=true' \
    --filter 'label=garm.docker/role=dind' \
    --filter "label=garm.docker/instance-name=${instance}" -q | head -n1)"
  if [[ -z "${did}" ]]; then
    bad "no role=dind sidecar container found for instance ${instance}; cannot check its registry settings"
    return
  fi

  # 1. dockerd flags.
  if ! argv="$(docker inspect -f '{{range .Config.Cmd}}{{println .}}{{end}}' "${did}")"; then
    bad "docker inspect of the sidecar failed; cannot check its registry settings"
    return
  fi
  if grep -qFx -- "--registry-mirror=${GATE_REGISTRY_MIRROR}" <<< "${argv}"; then
    ok "sidecar dockerd runs with --registry-mirror=${GATE_REGISTRY_MIRROR}"
  else
    bad "sidecar dockerd argv has no --registry-mirror=${GATE_REGISTRY_MIRROR} (provider build without the setting, or a stale config?)"
  fi
  if [[ -n "${GATE_INSECURE_REGISTRY}" ]]; then
    if grep -qFx -- "--insecure-registry=${GATE_INSECURE_REGISTRY}" <<< "${argv}"; then
      ok "sidecar dockerd runs with --insecure-registry=${GATE_INSECURE_REGISTRY}"
    else
      bad "sidecar dockerd argv has no --insecure-registry=${GATE_INSECURE_REGISTRY}"
    fi
  elif grep -q -- '--insecure-registry=' <<< "${argv}"; then
    bad "sidecar dockerd has an --insecure-registry flag although GATE_INSECURE_REGISTRY is unset"
  else
    ok "sidecar dockerd has no --insecure-registry flag (the mirror is exercised without one)"
  fi

  # 2. docker info.
  local mirrors
  want_mirror="${GATE_REGISTRY_MIRROR%/}/"
  mirrors="$(docker exec "${cid}" docker info --format '{{range .RegistryConfig.Mirrors}}{{println .}}{{end}}' 2>/dev/null)"
  if grep -qFx -- "${want_mirror}" <<< "${mirrors}"; then
    ok "docker info in the job lists Registry Mirrors: ${want_mirror}"
  else
    bad "docker info in the job does not list ${want_mirror} under Registry Mirrors (got: ${mirrors:-none})"
  fi
  if [[ -n "${GATE_INSECURE_REGISTRY}" ]]; then
    if grep -qF -- "${GATE_INSECURE_REGISTRY}" < <(docker exec "${cid}" docker info 2>/dev/null); then
      ok "docker info in the job lists the insecure registry ${GATE_INSECURE_REGISTRY}"
    else
      bad "docker info in the job does not list the insecure registry ${GATE_INSECURE_REGISTRY}"
    fi
  fi

  # 3. a pull observed at the mirror.
  local image="${GATE_MIRROR_PULL_IMAGE}" repo before after since logged=""
  repo="library/${image%%:*}"
  before="$(mirror_catalog_has "${cid}" "${repo}")"
  # The image is removed first (a leftover would make the pull a no-op), and the
  # timestamp is taken just before the pull so the access-log window covers
  # nothing earlier.
  docker exec "${cid}" docker image rm -f "${image}" >/dev/null 2>&1 || true
  since="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  if docker exec "${cid}" docker pull --quiet "${image}" >/dev/null 2>&1; then
    ok "pulled ${image} through the job's daemon"
  else
    bad "could not pull ${image} through the job's daemon (mirror unreachable and Docker Hub blocked?)"
    return
  fi
  after="$(mirror_catalog_has "${cid}" "${repo}")"
  log "mirror catalog for ${repo}: before the pull ${before}, after ${after}"

  if [[ -n "${GATE_MIRROR_LOG_CONTAINER}" ]]; then
    logged="$(docker logs --since "${since}" "${GATE_MIRROR_LOG_CONTAINER}" 2>&1 | grep -F "/v2/${repo}/" | head -n1)" || true
    if [[ -n "${logged}" ]]; then
      ok "the mirror's access log (${GATE_MIRROR_LOG_CONTAINER}) shows requests for ${repo} since ${since}"
    else
      bad "the mirror's access log (${GATE_MIRROR_LOG_CONTAINER}) shows no request for ${repo} since ${since}: the pull did not go through the mirror"
    fi
    return
  fi
  case "${after}" in
    present)
      if [[ "${before}" == "absent" ]]; then
        ok "the mirror's catalog gained ${repo} with this pull"
      else
        warn "not proven that this pull used the mirror: its catalog lists ${repo}, but before the pull it was ${before}. Set GATE_MIRROR_LOG_CONTAINER for the access-log check, or GATE_MIRROR_PULL_IMAGE to an image the mirror does not hold yet"
        not_checked "registry mirror pull"
      fi
      ;;
    absent)
      bad "the mirror's catalog does not list ${repo} after the pull: the pull did not go through the mirror"
      ;;
    *)
      bad "could not observe the pull at the mirror: its /v2/_catalog is not readable from the runner. Set GATE_MIRROR_LOG_CONTAINER to the mirror's container name to check its access log instead"
      ;;
  esac
}

# credential_listing prints "MODE UID:GID NAME" for the credential tmpfs of container
# "$1" (first line, with an empty NAME) and for everything in it. It returns 1 when
# that could not be read, so a name missing from its output really is absent.
credential_listing() {
  local out
  out="$(docker exec "$1" find "${RUNNER_CRED_DIR}" -maxdepth 1 -printf '%M %U:%G %P\n' 2>/dev/null)" || return 1
  [[ "${out}" == d* ]] || return 1
  printf '%s\n' "${out}"
}

# Runs inside the runner container, where `docker exec` gives it the variables of
# Config.Env. It reads the credential files named in its arguments and prints, never
# a value: "read FILE LENGTH" per file, "leak NAME" per variable whose value contains
# the whole content of a file (without surrounding white space and byte order mark),
# and last "env COUNT control", where "control" says that it saw a variable the
# provider always sets.
readonly CREDENTIALS_IN_ENV_AWK='
BEGIN {
  for (i = 1; i < ARGC; i++) {
    content = ""; n = 0
    while ((rc = (getline line < ARGV[i])) > 0) content = content (n++ ? "\n" : "") line
    if (rc < 0) { print "unreadable " ARGV[i]; continue }
    sub(/^\357\273\277/, "", content)
    sub(/^[ \t\r\n]+/, "", content)
    sub(/[ \t\r\n]+$/, "", content)
    print "read " ARGV[i] " " length(content)
    if (content != "") secret[ARGV[i]] = content
  }
  count = 0
  for (name in ENVIRON) {
    count++
    for (f in secret) if (index(ENVIRON[name], secret[f])) { print "leak " name; break }
  }
  print "env " count " " (("JIT_CONFIG_ENABLED" in ENVIRON) ? "control" : "incomplete")
}'

# verify_no_credential_values_in_env fails when a variable of the runner "$1" holds
# the content of a file in its credential tmpfs, or when that could not be compared.
# The comparison runs in the container, so no credential reaches this script. It
# covers whole files, not single fields or encoded copies, and not the non-JIT
# registration token, which the entrypoint has already deleted. Returns 1 unless it
# passed.
verify_no_credential_values_in_env() {
  local cid="$1" listing mode owner name out f leaks missing=""
  local -a files=()
  if ! listing="$(credential_listing "${cid}")"; then
    bad "could not list ${RUNNER_CRED_DIR} in the runner, so Config.Env was not compared with the credential files"
    return 1
  fi
  while read -r mode owner name; do
    # The delivery marker is empty by design.
    [[ "${mode}" == -* && "${name}" != .delivered ]] || continue
    files+=("${RUNNER_CRED_DIR}/${name}")
  done <<<"${listing}"
  if (( ${#files[@]} == 0 )); then
    bad "no credential file in ${RUNNER_CRED_DIR}, so Config.Env was compared with nothing"
    return 1
  fi
  # stderr is dropped: an error message must not be able to quote a file.
  if ! out="$(docker exec "${cid}" awk "${CREDENTIALS_IN_ENV_AWK}" "${files[@]}" 2>/dev/null)" \
    || ! grep -qE '^env [1-9][0-9]* control$' <<<"${out}"; then
    bad "could not compare Config.Env with the credential files inside the runner (docker exec awk failed or did not see the runner's variables)"
    return 1
  fi
  while IFS= read -r f; do
    grep -qE "^read ${f} [1-9][0-9]*$" <<<"${out}" || missing="${missing} ${f}"
  done < <(printf '%s\n' "${CREDENTIAL_FILES[@]/#/${RUNNER_CRED_DIR}/}" "${files[@]}" | sort -u)
  leaks="$(sed -n 's/^leak //p' <<<"${out}" | tr '\n' ' ')"
  if [[ -n "${leaks}" ]]; then
    bad "Config.Env variable(s) hold the content of a credential file (names only): ${leaks}"
    return 1
  fi
  if [[ -n "${missing}" ]]; then
    bad "credential file(s) missing, empty or unreadable, so Config.Env was not compared with them:${missing}"
    return 1
  fi
  ok "no Config.Env value holds the content of a credential file (compared inside the runner: ${#files[@]} non-empty files, $(sed -n 's/^env \([0-9]*\) .*/\1/p' <<<"${out}") variables)"
}

verify_no_credentials_in_inspect() {
  local cid="$1"
  log "-- (b) docker inspect: no credentials, no host docker.sock --"

  # The comparison comes first: a value that may be a credential is not displayed.
  local env_lines env_clean=1
  wait_for_credential_files "${cid}"
  verify_no_credential_values_in_env "${cid}" || env_clean=0

  if ! env_lines="$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "${cid}")" || [[ -z "${env_lines}" ]]; then
    bad "docker inspect returned no Config.Env, so its variable names were not checked"
  else
    if (( env_clean )); then
      log "  Config.Env (values redacted for any TOKEN/METADATA_URL/CALLBACK_URL-like name; display only, never the source of the PASS/FAIL check below):"
      printf '%s\n' "${env_lines}" \
        | sed -E 's/^([A-Za-z0-9_]*(TOKEN|METADATA_URL|CALLBACK_URL)[A-Za-z0-9_]*)=.*/\1=<redacted-by-demo-script>/' \
        | sed 's/^/    /'
    else
      log "  Config.Env not displayed: a value in it may be a credential (see the FAIL above)"
    fi
    verify_env_names "${env_lines}"
  fi

  verify_no_host_mounts "${cid}" "runner container"

  if [[ "$(docker inspect -f '{{.HostConfig.Privileged}}' "${cid}")" == "false" ]]; then
    ok "runner container is not privileged"
  else
    bad "runner container is Privileged=true, or could not be inspected (only the DinD sidecar may ever be privileged)"
  fi
}

# verify_env_names checks the variable names in the Config.Env listing "$1".
verify_env_names() {
  if grep -qiE '^[A-Za-z0-9_]*(BEARER_TOKEN|METADATA_URL|CALLBACK_URL)[A-Za-z0-9_]*=' <<<"$1"; then
    bad "found a BEARER_TOKEN/METADATA_URL/CALLBACK_URL-like variable NAME in Config.Env (value withheld above)"
  else
    ok "no BEARER_TOKEN/METADATA_URL/CALLBACK_URL-like variable name in Config.Env"
  fi
}

# wait_for_non_jit_registration polls, for at most $2 seconds, until the non-JIT
# runner "$1" has registered: config.sh has written its credentials and the
# entrypoint has moved them onto the tmpfs, which is when /run/garm/runner appears.
wait_for_non_jit_registration() {
  local cid="$1" limit="$2" waited=0
  while ! docker exec "${cid}" test -e /run/garm/runner 2>/dev/null; do
    (( waited >= limit )) && return 1
    sleep 2
    waited=$(( waited + 2 ))
  done
  return 0
}

# runner_jit_enabled prints the JIT_CONFIG_ENABLED value of the runner "$1".
runner_jit_enabled() {
  printf '%s\n' "$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$1")" \
    | grep -m1 '^JIT_CONFIG_ENABLED=' | cut -d= -f2
}

# wait_for_credential_files gives the runner "$1" time to register when it has no
# JIT config: the entrypoint then registers the runner itself, and the credential
# files exist only after config.sh has succeeded. It waits once per container.
CREDENTIAL_WAIT_DONE=""
wait_for_credential_files() {
  [[ "${CREDENTIAL_WAIT_DONE}" != "$1" ]] || return 0
  CREDENTIAL_WAIT_DONE="$1"
  [[ "$(runner_jit_enabled "$1")" != "true" ]] || return 0
  log "  JIT_CONFIG_ENABLED=false: waiting up to ${NON_JIT_REGISTRATION_WAIT_SECONDS}s for the runner to register"
  wait_for_non_jit_registration "$1" "${NON_JIT_REGISTRATION_WAIT_SECONDS}" || true
}

# verify_credential_file_modes checks owner and mode of the credential tmpfs of the
# runner "$1" and of every file in it; "$2" is its JIT_CONFIG_ENABLED value. The
# directory must be 0700 and everything must belong to the runner user. Files the
# provider delivers are 0600 (internal/metadata/credentials.go, TarArchive; delivered
# with `tar -x -p` as that user). Without JIT the runner's own config.sh creates
# runner, credentials and credentials_rsaparams, with a mode the provider does not set
# and the runner user's primary group (121 in the published images): there only another
# user or write access for others fails, and the directory keeps them private.
verify_credential_file_modes() {
  local cid="$1" jit_enabled="$2" listing mode owner name wrong="" count=0
  if ! listing="$(credential_listing "${cid}")"; then
    bad "could not read owner and mode of the files in ${RUNNER_CRED_DIR}"
    return
  fi
  while read -r mode owner name; do
    if [[ -z "${name}" ]]; then
      [[ "${mode} ${owner}" == "drwx------ ${RUNNER_OWNER}" ]] || wrong="${wrong} ${RUNNER_CRED_DIR} (${mode} ${owner})"
      continue
    fi
    count=$(( count + 1 ))
    [[ "${mode} ${owner}" != "-rw------- ${RUNNER_OWNER}" ]] || continue
    if [[ "${jit_enabled}" == "false" && "${owner%%:*}" == "${RUNNER_OWNER%%:*}" && "${mode}" == -rw-[r-]--[r-]-- ]] \
      && [[ " ${CREDENTIAL_FILES[*]} " == *" ${name} "* ]]; then
      continue
    fi
    wrong="${wrong} ${name} (${mode} ${owner})"
  done <<<"${listing}"
  if [[ -n "${wrong}" ]]; then
    bad "unexpected owner or mode in ${RUNNER_CRED_DIR}, expected drwx------ for the directory, -rw------- for delivered files and owner ${RUNNER_OWNER}:${wrong}"
  elif (( count == 0 )); then
    bad "${RUNNER_CRED_DIR} is empty, so there is no file whose owner and mode could be checked"
  elif [[ "${jit_enabled}" == "false" ]]; then
    ok "${RUNNER_CRED_DIR} is 0700, and its ${count} files belong to user ${RUNNER_OWNER%%:*} and are writable by no one else (config.sh, not the provider, set the group and mode of the credential files)"
  else
    ok "${RUNNER_CRED_DIR} is 0700, and its ${count} files are 0600, all owned by ${RUNNER_OWNER}"
  fi
}

verify_tmpfs_delivery() {
  local cid="$1"
  log "-- (c) tmpfs credential delivery (/run/garm) --"

  local jit_enabled
  jit_enabled="$(runner_jit_enabled "${cid}")"

  # The non-JIT variant is only meaningful on a runner that really took the
  # non-JIT path; a JIT runner here means the pool is on the wrong provider entry
  # (one without disable_jit_config = true), and the token check below would
  # pass vacuously.
  if is_non_jit; then
    if [[ "${jit_enabled}" == "false" ]]; then
      ok "JIT_CONFIG_ENABLED=false: the runner took the non-JIT registration path, as this variant expects"
    else
      bad "JIT_CONFIG_ENABLED is '${jit_enabled}', expected false: the pool is not on a provider entry with disable_jit_config = true ('${PROVIDER_NAME}' in Step 1)"
    fi
  fi

  wait_for_credential_files "${cid}"

  log "  docker exec ${cid} ls -la /run/garm  (filenames/permissions only, never contents):"
  docker exec "${cid}" ls -la /run/garm 2>&1 | sed 's/^/    /'

  # Both modes end with the same files on the tmpfs. Without JIT they are written
  # by config.sh and moved there by the entrypoint rather than delivered up front,
  # and the registration token the provider delivered is deleted by the
  # entrypoint as soon as it has read it.
  local -a expected=("${CREDENTIAL_FILES[@]}" .delivered)

  local f
  for f in "${expected[@]}"; do
    if docker exec "${cid}" test -e "/run/garm/${f}"; then
      ok "/run/garm/${f} present"
    else
      bad "/run/garm/${f} MISSING"
    fi
  done
  verify_credential_file_modes "${cid}" "${jit_enabled}"

  if [[ "${jit_enabled}" != "true" ]]; then
    verify_registration_token_removed "${cid}"
  fi
}

# verify_registration_token_removed fails when the non-JIT registration token is
# still on the tmpfs of a runner that is up. Jobs run as a user that can read it
# (and have passwordless sudo), and a registration token can register further
# runners in the scope while it stays valid, so it must not outlive the
# entrypoint's read. The check applies only once the runner has registered
# (/run/garm/runner exists): before that the token is legitimately still there,
# and the missing credential files above already report the stalled start.
# In the --non-jit variant this check is the point of the run, so it is never
# skipped: the entrypoint deletes the token before config.sh runs, hence a token
# that is still there after the registration wait fails whether or not the
# runner managed to register.
verify_registration_token_removed() {
  local cid="$1" listing
  # Not `docker exec test -e`: it exits 1 both for an absent file and when Docker
  # cannot run it.
  if ! listing="$(credential_listing "${cid}")"; then
    bad "could not list ${RUNNER_CRED_DIR}, so it is unknown whether registration-token is still there"
    return 0
  fi
  if ! is_non_jit && ! grep -q ' runner$' <<<"${listing}"; then
    warn "the non-JIT runner has not registered, so the registration token check was skipped"
    not_checked "registration token"
    return 0
  fi
  if grep -q ' registration-token$' <<<"${listing}"; then
    bad "/run/garm/registration-token still present on a running non-JIT runner: jobs on it could read the token and register further runners"
  else
    ok "/run/garm/registration-token absent (the entrypoint removed it after reading it)"
  fi
}

verify_symlink_compat() {
  local cid="$1"
  log "-- (d) actions/runner symlink-compat (/actions-runner/.runner) --"
  local ls_out
  ls_out="$(docker exec "${cid}" ls -la /actions-runner/.runner 2>&1)"
  printf '    %s\n' "${ls_out}"
  if grep -q -- '-> /run/garm/runner' <<<"${ls_out}"; then
    ok "/actions-runner/.runner is a symlink -> /run/garm/runner (ADR-002 verification item)"
  else
    bad "/actions-runner/.runner is NOT a symlink to /run/garm/runner - see ADR-002's documented fallback (docs/adr/ADR-002-runner-image-and-jit-delivery.md)"
  fi

  if [[ "$(docker inspect -f '{{.State.Running}}' "${cid}" 2>/dev/null)" == "true" ]]; then
    if grep -qiE 'run\.sh|Runner\.Listener' < <(docker top "${cid}" 2>/dev/null); then
      ok "runner process appears to be running (docker top matched run.sh/Runner.Listener)"
    else
      warn "container is Running but docker top did not match run.sh/Runner.Listener - it may still be starting, or the process name differs; check manually with 'docker top ${cid}'"
      not_checked "runner process"
    fi
  else
    bad "container is not in the Running state"
  fi
}

# verify_host_gc_probe checks that the host GC disk probe (since v0.3.0) counts one
# disk once. The newest probe result of the controller that owns runner "$1" stores
# its readings as labels: under "both" when image layers and volumes were shown to
# share a filesystem, else under "volumes" and "layers". Two entries with the same
# size and free counts are one disk listed twice. Two real filesystems, and the
# cases where the probe cannot tell (docs/config-reference.md), are skipped, which
# the summary of verify names.
verify_host_gc_probe() {
  local cid="$1" version controller probe created installed error field v l
  local prefix="garm.docker/probe"
  log "-- host GC disk probe --"
  version="$(installed_provider_version)"
  if [[ -z "${version}" ]]; then
    skip "disk probe" "${PROVIDER_BIN} did not report its version"
    return 0
  fi
  if provider_predates_v030 "${version}"; then
    skip "disk probe" "provider ${version} is older than v0.3.0"
    return 0
  fi
  controller="$(label_value "${cid}" garm.docker/controller-id)"
  if ! probe="$(docker ps -a --filter 'label=garm.docker/managed=true' --filter 'label=garm.docker/role=hostgc-probe' \
    --filter "label=garm.docker/controller-id=${controller}" -q)"; then
    bad "docker ps failed, so the host GC disk probe result could not be looked up"
    return 0
  fi
  probe="${probe%%$'\n'*}"
  if [[ -z "${probe}" ]]; then
    skip "disk probe" "this controller has no probe result yet (the first one needs the runner image on the host; re-run verify with a later job)"
    return 0
  fi
  # A result is reused for 15 minutes, so it can come from the binary used before.
  # gate-modes is written right before preflight publishes; the binary's own time is
  # that of its staging, which can be a whole image build earlier.
  created="$(docker inspect -f '{{.Created}}' "${probe}" 2>/dev/null)"
  installed="$(date -u -r "$(modes_file)" +%Y-%m-%dT%H:%M:%S 2>/dev/null)"
  if [[ -z "${created}" || -z "${installed}" || "${created:0:19}" < "${installed}" ]]; then
    skip "disk probe" "the newest probe result (${created:-unknown time}) is not known to come from the provider binary installed at ${installed:-an unknown time} UTC; the provider probes again after 15 minutes"
    return 0
  fi
  if [[ -n "$(label_value "${probe}" "${prefix}.both.total_bytes")" ]]; then
    ok "host GC probe reports one filesystem, both, for image layers and volumes"
    return 0
  fi
  if [[ -z "$(label_value "${probe}" "${prefix}.volumes.total_bytes")" || -z "$(label_value "${probe}" "${prefix}.layers.total_bytes")" ]]; then
    error="$(label_value "${probe}" "${prefix}.error")"
    skip "disk probe" "the newest probe has no reading of both filesystems (error: ${error:-none})"
    return 0
  fi
  for field in total_bytes total_inodes; do
    v="$(label_value "${probe}" "${prefix}.volumes.${field}")"
    l="$(label_value "${probe}" "${prefix}.layers.${field}")"
    if [[ "${v}" != "${l}" ]]; then
      skip "disk probe" "image layers and volumes are on two filesystems here (${field} ${l} and ${v})"
      return 0
    fi
  done
  if [[ "${v}" == "0" ]]; then
    skip "disk probe" "the filesystem reports no inode counts (btrfs), so the probe cannot tell one from two"
    return 0
  fi
  for field in free_bytes free_inodes; do
    v="$(label_value "${probe}" "${prefix}.volumes.${field}")"
    l="$(label_value "${probe}" "${prefix}.layers.${field}")"
    if [[ "${v}" != "${l}" ]]; then
      skip "disk probe" "the two readings have the same size but different ${field} (${l} and ${v}): two filesystems of one size, or one disk under heavy writes"
      return 0
    fi
    if [[ "${v}" == "0" ]]; then
      skip "disk probe" "the disk is full (${field} 0), so the probe cannot tell one filesystem from two"
      return 0
    fi
  done
  bad "host GC probe lists one disk twice: volumes and layers have the same size and free counts, but are not reported as one filesystem, both ('docker inspect ${probe}' shows the labels)"
}

# compact prints stdin without whitespace and '|'. garm-cli wraps a long value over
# several table rows, so a text can only be found in it with both sides compacted.
compact() { LC_ALL=C tr -d '[:space:]|'; }

# step_verify_exit_report is Step 4 of the --exit-report variant: GARM must hold a
# message with the runner's exit code and its last output, and the provider's log
# the same exit. It waits, because GARM first has to create the runner.
step_verify_exit_report() {
  log "=== Step 4: a runner that exits before it listens is reported ==="
  VERIFY_FAILED=0
  NOT_CHECKED=""
  local version names name shown="" found="" iterations=0
  local want="runner exited with code 1 before it was listening for jobs" detail line
  version="$(installed_provider_version)"
  if [[ -z "${version}" ]]; then
    bad "${PROVIDER_BIN} did not report its version; re-run preflight"
    return 1
  fi
  if provider_predates_v030 "${version}"; then
    log "skipped the exit report check: provider ${version} is older than v0.3.0 and does not report why a runner exited"
    return 0
  fi

  # Checked here, because inside the loop's subshell it could not end the script.
  if [[ -z "${GATE_INSTANCE}" && -z "${SCALESET_ID}" ]]; then
    require_repo
  fi
  log "Waiting for GARM to hold an exit message, every ${WATCH_INTERVAL_SECONDS}s, at most ${WATCH_MAX_ITERATIONS} times (0 = unbounded)..."
  while :; do
    if [[ -n "${GATE_INSTANCE}" ]]; then
      names="$(printf '%s' "${GATE_INSTANCE}" | tr ', ' '\n')"
    else
      names="$(garm_runner_names)" || names=""
    fi
    while IFS= read -r name; do
      [[ -n "${name}" ]] || continue
      shown="$(garm-cli runner show "${name}" 2>/dev/null </dev/null | compact)"
      if [[ "${shown}" == *runnerexitedwithcode* ]]; then
        found="${name}"
        break 2
      fi
    done <<< "${names}"
    iterations=$(( iterations + 1 ))
    (( WATCH_MAX_ITERATIONS == 0 || iterations < WATCH_MAX_ITERATIONS )) || break
    sleep "${WATCH_INTERVAL_SECONDS}"
  done
  if [[ -z "${found}" ]]; then
    bad "GARM holds no exit message for a runner of this scale set (last seen: $(printf '%s' "${names:-none}" | tr '\n' ' ')). Is the scale set enabled, with min-idle-runners ${EXIT_REPORT_MIN_IDLE_RUNNERS} and the extra_specs of Step 2?"
    return 1
  fi

  detail="runnerexitedwithcode${shown#*runnerexitedwithcode}"
  if [[ "${detail}" == "$(compact <<< "${want}")"* ]]; then
    ok "garm-cli runner show ${found}: ${want}"
  else
    bad "garm-cli runner show ${found} has an exit message, but not '${want}'"
  fi
  # The entrypoint's last line is mkdir's complaint about the path below /dev/null. GNU
  # mkdir (24.04) names the path, the Rust one (26.04) prints only "mkdir: Not a directory".
  if [[ "${detail}" == *lastoutput:*mkdir:* ]]; then
    ok "the message carries the runner's last output (mkdir's error)"
  else
    bad "the message does not carry the runner's last output (expected mkdir's error); see 'garm-cli runner show ${found}'"
  fi

  # The watcher logs right after GARM has accepted the report.
  sleep 1
  if ! grep -qF 'command=CreateInstance' "${PROVIDER_LOG_FILE}" 2>/dev/null; then
    # Preflight's own provider calls may have created the file, so its existence
    # does not show that GARM's calls can write it.
    skip "provider log" "${PROVIDER_LOG_FILE} holds nothing from GARM's provider calls, or $(id -un) cannot read it. The user GARM runs as must be able to write that file, which preflight created as the user that ran it (sudo chown <garm user> ${PROVIDER_LOG_FILE}, then wait for the next runner); check it as that user: grep \"reported the runner's exit\" ${PROVIDER_LOG_FILE}"
  else
    line="$(grep -F "status watcher: reported the runner's exit" "${PROVIDER_LOG_FILE}" | grep -F "instance=${found} " | tail -n 1)"
    if [[ "${line}" == *"${want}"*"last output: "*"mkdir: "* ]]; then
      ok "the provider log has the same exit for ${found}"
    else
      bad "${PROVIDER_LOG_FILE} has no line that reports the exit of ${found} with its exit code and last output"
    fi
  fi

  echo
  log_summary "runner ${found}"
  return "${VERIFY_FAILED}"
}

step_verify() {
  if is_exit_report; then
    step_verify_exit_report
    return
  fi
  log "=== Step 4 (a-d): verification against the live runner container ==="
  VERIFY_FAILED=0
  NOT_CHECKED=""

  resolve_runner_container || return 1
  local cid="${RUNNER_CID}"
  record_gate_instance "${RUNNER_INSTANCE}"
  log "Gate runner instance: ${RUNNER_INSTANCE} (selected by garm.docker/instance-name; recorded for postjob)"
  local cname
  cname="$(docker inspect -f '{{.Name}}' "${cid}" 2>/dev/null | sed 's#^/##')"
  log "Checking container: ${cid} (${cname})"

  verify_labels "${cid}"
  verify_topology "${cid}"
  verify_no_credentials_in_inspect "${cid}"
  verify_dind_topology "${cid}"
  verify_registry_mirror "${cid}"
  verify_tmpfs_delivery "${cid}"
  verify_symlink_compat "${cid}"
  verify_host_gc_probe "${cid}"

  echo
  log_summary "container ${cid}"
  return "${VERIFY_FAILED}"
}

# --- Step 4(e): post-job teardown check -------------------------------------

step_postjob() {
  log "=== Step 4 (e): post-job teardown check ==="
  VERIFY_FAILED=0
  if is_exit_report; then
    log "skipped: the --exit-report runner runs no job, and GARM keeps replacing it until the scale set is scaled to 0 (Cleanup)"
    return 0
  fi

  log "Confirm in the GitHub UI (Settings > Actions > Runners) that the"
  log "runner is gone. This script deliberately never asks for a GitHub"
  log "token, so it cannot check this for you."
  if is_non_jit; then
    log "Non-JIT runners can linger in GitHub's list: GARM's status reporting is JIT-only,"
    log "so it may be slow to notice that the ephemeral runner finished. A leftover here"
    log "is cleaned up by the teardown in Cleanup, not a failure of this gate."
    log "GARM also creates a replacement idle runner after the job (min-idle-runners"
    log "${NON_JIT_MIN_IDLE_RUNNERS}); it is not part of the checks below."
  fi
  confirm "Confirmed the runner is gone from GitHub?"

  # Every check below is scoped to the gate's own instances, so runners and
  # resources of other scale sets/pools on this host are neither waited for nor
  # reported. The instances are those watch/verify recorded, any GARM still
  # lists for the gate, and GATE_INSTANCE. With none known there is nothing to
  # scope to, and widening to the whole host is exactly what this gate must
  # not do. The --dind workflow runs two jobs (demo, container-job), each on
  # its own ephemeral runner with its own network and volumes, so both must be
  # known: checking only the first would let the second one leak unnoticed.
  record_gate_runners_from_garm
  local insts count want_instances=1
  [[ "${GATE_VARIANT}" != "dind" ]] || want_instances=2
  insts="$(load_gate_instances)"
  count=0
  [[ -z "${insts}" ]] || count="$(printf '%s\n' "${insts}" | grep -c .)"
  if (( count == 0 )); then
    bad "no gate runner instance is known: run 'watch' through the workflow and 'verify' first (they record the instances), or set GATE_INSTANCE to the runner instance name(s)"
    return 1
  fi
  log "Checking teardown of ${count} gate runner instance(s): $(printf '%s' "${insts}" | tr '\n' ' ')"
  if (( count < want_instances )); then
    bad "expected ${want_instances} gate runner instance(s) for the ${GATE_VARIANT} variant but only ${count} known: let 'watch' run until every job has started (it records each runner), or set GATE_INSTANCE to all instance names. The missing runner's resources were NOT checked"
  fi

  # A recorded instance is known to have existed: GARM listed it, or verify saw its
  # container. A name that only GATE_INSTANCE gives has no such evidence unless this
  # host still has something of it, and a mistyped name matches nothing either.
  local inst recorded seen unproven="" scope="${count} known gate instance(s)"
  local no_docker="Docker did not answer, so the teardown was NOT checked"
  recorded="$(recorded_gate_instances)"
  while IFS= read -r inst; do
    if grep -qxF -- "${inst}" <<<"${recorded}"; then continue; fi
    seen="$(instance_resources "${inst}")" || { bad "${no_docker}"; return 1; }
    if [[ -z "${seen}" ]]; then
      unproven="${unproven:+${unproven} }${inst}"
      count=$(( count - 1 ))
    fi
  done <<<"${insts}"
  if (( count == 0 )); then
    bad "nothing shows that ${unproven} ever existed: neither 'watch' nor 'verify' recorded the name, and this host has no container, network or volume of it. Check GATE_INSTANCE and PROVIDER_CONFIG_DIR; a mistyped name looks the same as a finished teardown"
    return 1
  fi
  if [[ -n "${unproven}" ]]; then
    warn "nothing shows that ${unproven} (from GATE_INSTANCE) ever existed: this host has nothing of it, which is what a mistyped name looks like too"
    scope="${count} gate instance(s) known to have existed (not: ${unproven})"
  fi

  log "Waiting up to ${POST_JOB_WAIT_SECONDS}s for GARM's DeleteInstance to remove the managed runner container(s)..."
  local waited=0 present slow_non_jit=0
  while :; do
    present="$(per_instance_docker "${insts}" ps -a --filter 'label=garm.docker/managed=true' --filter 'label=garm.docker/role=runner' --format '{{.Names}}')" \
      || { bad "${no_docker}"; return 1; }
    [[ -n "${present}" ]] || break
    if (( waited >= POST_JOB_WAIT_SECONDS )); then
      if is_non_jit; then
        # GARM learns that a non-JIT runner finished from its status reporting,
        # which only JIT runners have, so it can leave the runner pending or
        # delete it late. That is GARM's behavior, not this provider's.
        slow_non_jit=1
        log "known non-JIT limitation: GARM has not deleted the gate runner container(s) after ${POST_JOB_WAIT_SECONDS}s ($(printf '%s' "${present}" | tr '\n' ' ')); its status reporting is JIT-only, so it may leave the runner pending. Not a FAIL: the pool teardown in Cleanup removes it."
      else
        bad "managed runner container(s) of the gate still present after ${POST_JOB_WAIT_SECONDS}s: $(printf '%s' "${present}" | tr '\n' ' ')"
      fi
      break
    fi
    sleep 5
    waited=$(( waited + 5 ))
  done
  if [[ -z "${present}" ]]; then
    ok "no managed runner container remains for the ${scope}"
  fi

  # Persistent cache volumes (garm.docker/cache=true and NO instance-name,
  # ADR-003) are excluded by label, not by name: they survive jobs by design
  # and are reported informationally. A volume that carries an instance-name is
  # job-scoped even if it also has cache=true (a labeling regression), so it is
  # NOT exempted and shows up as leftover. Everything else managed must be gone.
  #
  # The diag-prune stamp (garm.docker/role=diag-prune-stamp, since v0.2.5) and
  # the sweep and cache-GC stamps (garm.docker/role=throttle-stamp) are
  # persistent, never-started containers kept on purpose so the diagnostic-log
  # prune, the orphan sweep and the cache GC run at most once per interval.
  # They are exempted by their role labels, the same way the cache volumes are
  # exempted by theirs; every other managed container, including every
  # role=runner one, must still be gone.
  # Every listing must have succeeded (pipefail covers the filtered ones): the empty
  # output of a failed one is not a finished teardown.
  local leftover_c leftover_n leftover_v cache_v stamp_c listed=1
  stamp_c="$(
    docker ps -a --filter 'label=garm.docker/managed=true' --filter 'label=garm.docker/role=diag-prune-stamp' --format '{{.Names}}' &&
    docker ps -a --filter 'label=garm.docker/managed=true' --filter 'label=garm.docker/role=throttle-stamp' --format '{{.Names}}'
  )" || listed=0
  leftover_c="$(per_instance_docker "${insts}" ps -a --filter 'label=garm.docker/managed=true' --format '{{.Names}}' \
    | { if [[ -n "${stamp_c}" ]]; then command grep -vxF -f <(printf '%s\n' "${stamp_c}") || true; else cat; fi; })" || listed=0
  leftover_n="$(per_instance_docker "${insts}" network ls --filter 'label=garm.docker/managed=true' --format '{{.Name}}')" || listed=0
  cache_v="$(persistent_cache_volumes)" || listed=0
  leftover_v="$(per_instance_docker "${insts}" volume ls --filter 'label=garm.docker/managed=true' --format '{{.Name}}' \
    | { if [[ -n "${cache_v}" ]]; then command grep -vxF -f <(printf '%s\n' "${cache_v}") || true; else cat; fi; })" || listed=0
  if (( ! listed )); then
    bad "Docker did not answer every query for leftover containers, networks and volumes, so they were NOT checked"
  elif (( slow_non_jit )); then
    log "skipped the leftover container, network and volume check: the gate runner is still being torn down (known non-JIT limitation above). Re-run postjob once GARM has deleted it, or after the pool teardown in Cleanup."
  elif [[ -z "${leftover_c}" && -z "${leftover_n}" && -z "${leftover_v}" ]]; then
    ok "no leftover job-scoped garm.docker/managed=true containers, networks, or volumes for the ${scope}"
  else
    bad "leftover managed resources found for the gate instance(s) $(printf '%s' "${insts}" | tr '\n' ' ')"
    [[ -n "${leftover_c}" ]] && printf '    containers: %s\n' "${leftover_c}"
    [[ -n "${leftover_n}" ]] && printf '    networks: %s\n' "${leftover_n}"
    [[ -n "${leftover_v}" ]] && printf '    volumes: %s\n' "${leftover_v}"
  fi
  if [[ -n "${cache_v}" ]]; then
    log "info: persistent cache volumes (garm.docker/cache=true, no instance-name, kept by design):"
    printf '    %s\n' "${cache_v}"
  fi
  if [[ -n "${stamp_c}" ]]; then
    log "info: throttle stamp containers (garm.docker/role=diag-prune-stamp or throttle-stamp, never started, kept by design):"
    printf '    %s\n' "${stamp_c}"
  fi
  log "Note: the per-job network and the named workspace volume both carry"
  log "garm.docker/managed=true (ADR-001/ADR-004), so DeleteInstance's"
  log "teardown removes both explicitly - they are NOT anonymous/implicit"
  log "resources, and a leftover one IS a real failure the check above"
  log "would catch. This differs from the persistent, repo-scoped cache"
  log "volumes (toolcache/pnpm/externals/diag, ADR-003), which carry"
  log "garm.docker/cache=true instead and are DELIBERATELY never swept by"
  log "any teardown path - they are meant to survive across jobs. See the"
  log "root README's Cache section for how to reclaim them manually."

  return "${VERIFY_FAILED}"
}

# --- Cleanup -----------------------------------------------------------------

step_cleanup() {
  log "=== Cleanup ==="
  local image_cleanup_line
  if [[ "${PROVIDER_SOURCE}" == "source" ]]; then
    image_cleanup_line="  docker image rm ${RUNNER_IMAGE_TAG}"
  else
    image_cleanup_line="  # (release mode pulled ${RUNNER_IMAGE_REPO}@sha256:... by digest; 'docker image ls' / 'docker image rm' it by digest if you want the disk space back)"
  fi
  local target_cleanup
  if is_exit_report; then
    local esid="${SCALESET_ID:-<SCALESET_ID>}"
    target_cleanup="  # 1. Scale the scale set to zero and disable it FIRST: with min-idle-runners 1
  #    GARM keeps replacing the runner that exited. Then remove the last runner and
  #    delete the scale set.
  garm-cli scaleset list --repo ${REPO:-<your-repo>}
  garm-cli scaleset update ${esid} --min-idle-runners 0 --enabled=false
  garm-cli scaleset runner list ${esid}
  garm-cli runner rm <RUNNER_NAME>            # once per runner listed above
  garm-cli scaleset runner list ${esid}       # repeat until no runners remain
  garm-cli scaleset delete ${esid}"
  elif [[ "${GARM_TARGET}" == "scaleset" ]]; then
    local sid="${SCALESET_ID:-<SCALESET_ID>}"
    target_cleanup="  # 1. Disable and delete the demo scale set (it must have no runners left)
  garm-cli scaleset list --repo ${REPO:-<your-repo>}
  garm-cli scaleset update ${sid} --enabled=false
  garm-cli scaleset runner list ${sid}        # confirm no runners remain
  garm-cli scaleset delete ${sid}"
  elif is_non_jit; then
    local pid="${POOL_ID:-<POOL_ID>}"
    target_cleanup="  # 1. Scale the non-JIT pool to zero and disable it FIRST. With min-idle-runners 1
  #    GARM keeps replacing the idle runner, so deleting the pool while it is
  #    still enabled lets a replacement appear after you looked.
  garm-cli pool list --repo ${REPO:-<your-repo>}
  garm-cli pool update ${pid} --min-idle-runners 0 --enabled=false
  #    Scaling down is not enough: GARM keeps the non-JIT runner pending and only
  #    scales down idle runners, so it would stay until the bootstrap timeout.
  #    Remove each runner listed for the pool explicitly.
  garm-cli runner list ${pid}
  garm-cli runner rm <RUNNER_NAME>            # once per runner listed above
  #    Wait until GARM lists no runners for the pool; then delete it (garm-cli
  #    requires it to be empty).
  garm-cli runner list ${pid}                 # repeat until no runners remain
  garm-cli pool delete ${pid}
  #    A runner removed before it ran a job never unregistered itself and GARM has
  #    no agent ID for it, so it stays on the test repository as an offline
  #    registration. List the repository's runners and delete each leftover:
  gh api repos/<owner>/<name>/actions/runners
  gh api -X DELETE repos/<owner>/<name>/actions/runners/<runner-id>"
  else
    target_cleanup="  # 1. Disable and delete the demo pool (garm-cli requires it to be empty first)
  garm-cli pool list --repo ${REPO:-<your-repo>}
  garm-cli pool update <POOL_ID> --enabled=false
  garm-cli runner list <POOL_ID>              # confirm no runners remain
  garm-cli pool delete <POOL_ID>"
  fi

  local local_artifacts_cleanup provider_cleanup
  if is_non_jit; then
    local_artifacts_cleanup="  # (kept: ${PROVIDER_CONFIG_DIR} and ${PROVIDER_BIN_DIR} are still used by the
  #  '${PROVIDER_NAME}' provider entry that stays registered with GARM; remove them
  #  only together with that entry)"
    provider_cleanup="  # 4. KEEP the [[provider]] section for '${PROVIDER_NAME}' in GARM's own config.toml:
  #    the next non-JIT run reuses it, and removing it needs another GARM restart.
  #    Remove it (and the files in 3.) only when you stop gating the non-JIT path."
  else
    local_artifacts_cleanup="  rm -rf ${PROVIDER_CONFIG_DIR}
  rm -rf ${PROVIDER_BIN_DIR}"
    provider_cleanup="  # 4. Remove the [[provider]] section for '${PROVIDER_NAME}' from GARM's
  #    own config.toml and restart/reload GARM."
  fi
  cat <<EOF

Manual cleanup once you're done with the demo:

${target_cleanup}

  # 2. Confirm no leftover managed Docker resources for this controller
  #    (should already be empty if Step 4(e) passed)
  docker ps -a --filter 'label=garm.docker/managed=true'
  docker network ls --filter 'label=garm.docker/managed=true'
  docker volume ls --filter 'label=garm.docker/managed=true'

  # 3. Remove the demo-local build/download artifacts this script created
${image_cleanup_line}
${local_artifacts_cleanup}

${provider_cleanup}

  # Persistent caches (toolcache/pnpm/externals/diag, ADR-003) are NOT
  # touched by any of the above - they are deliberately never auto-deleted.
  # Reclaim them explicitly, once no job is using them, with:
  #   docker volume prune -a \\
  #     --filter label=garm.docker/cache=true \\
  #     --filter label=garm.docker/controller-id=<your-controller-id>

EOF
}

# --- Entry point --------------------------------------------------------------

usage() {
  cat <<'EOF'
Usage: scripts/live-gate.sh [-y|--yes] [--from-source] [--version vX.Y.Z] [--pool] [--dind]
                          [--non-jit] [--exit-report] [--runner-image noble|resolute] [COMMAND]

COMMAND (default: all):
  preflight   Step 0: environment checks; obtain the provider binary + runner image, generate demo config, smoke-test it
  config      Step 1: print the config.toml [[provider]] snippet to register with GARM
  pool        Step 2: print the garm-cli scaleset add (or, with --pool, pool add) command for your test repo
  watch       Step 3: watch docker ps / garm-cli runner list; print the sample workflow yaml
  verify      Step 4(a-d): PASS/FAIL checks against the live runner container, job network, and workspace volume
  postjob     Step 4(e): PASS/FAIL checks after the job has finished
  cleanup     Print manual cleanup commands
  all         Run preflight, config, pool, watch, verify, postjob, cleanup in order

Flags:
  -y, --yes           Skip confirmation pauses (auto-confirm)
  --from-source       Build the provider binary + runner image from this checkout
                       instead of downloading/pinning a published release
                       (equivalent to PROVIDER_SOURCE=source)
  --version vX.Y.Z    Release to validate in the default "release" mode
                       (equivalent to PROVIDER_VERSION=vX.Y.Z). Default: v0.2.13
  --pool              Dispatch via a webhook-driven pool instead of the default
                       scale set (equivalent to GARM_TARGET=pool). Needs GitHub
                       to be able to reach GARM's webhook endpoint.
  --dind              DinD variant: privileged-sidecar + docker run/build in the
                       job, instead of dind_mode=none (GATE_VARIANT=dind)
  --non-jit           Gate the non-JIT registration path (GATE_NON_JIT=1): a pool
                       with min-idle-runners 1 on a separate [[provider]] entry
                       with disable_jit_config = true. Requires --pool; not
                       combinable with --dind.
  --exit-report       Gate the report of a runner that exits before it listens
                       for jobs (GATE_EXIT_REPORT=1): a scale set with
                       min-idle-runners 1 whose runner fails on purpose, with no
                       job. Not combinable with --pool, --dind or --non-jit.
                       Skipped for a provider release older than v0.3.0.
  --runner-image noble|resolute
                      Runner image to gate: Ubuntu 24.04 (default) or 26.04
                       (RUNNER_IMAGE_NAME=...). Release mode needs a release
                       that publishes it (resolute: v0.2.3 and later)
  -h, --help          Show this help

Optional pre-built provider binary: set LOCAL_PROVIDER_BIN to the absolute path
of a locally built binary and LOCAL_PROVIDER_SHA256 to its expected sha256.
Preflight verifies it (hard failure on mismatch) and stages it instead of
downloading the release asset (release mode; --version then only selects the
published, digest-pinned runner image) or running `go build` (--from-source,
which still builds the runner image locally, so no Go toolchain is needed).

Optional registry mirror check (with --dind): set GATE_REGISTRY_MIRROR to a
Docker Hub mirror origin (e.g. http://mirror.lan.example:5000); see the
GATE_* variables in this script's header and docs/live-gate.md. Unset, no
mirror check runs.

The modes chosen for preflight (or all) are remembered, so later single steps
(pool, watch, verify, ...) use them without repeating the flags; an explicit
flag that conflicts with the remembered mode is an error (re-run preflight).

See docs/live-gate.md for prerequisites, environment variables, what each
check proves, and a troubleshooting table. No secret is ever read,
generated, or printed by this script.
EOF
}

COMMAND="all"

while [[ $# -gt 0 ]]; do
  case "$1" in
    -y|--yes) ASSUME_YES=1; shift ;;
    --from-source) PROVIDER_SOURCE="source"; EXPL_PROVIDER_SOURCE="source"; shift ;;
    --version)
      [[ $# -ge 2 ]] || die "--version requires an argument, e.g. --version v0.2.13"
      PROVIDER_VERSION="$2"
      EXPL_PROVIDER_VERSION="$2"
      shift 2
      ;;
    --pool) GARM_TARGET="pool"; EXPL_GARM_TARGET="pool"; shift ;;
    --dind) GATE_VARIANT="dind"; EXPL_GATE_VARIANT="dind"; shift ;;
    --non-jit) GATE_NON_JIT="1"; EXPL_GATE_NON_JIT="1"; shift ;;
    --exit-report) GATE_EXIT_REPORT="1"; EXPL_GATE_EXIT_REPORT="1"; shift ;;
    --runner-image)
      [[ $# -ge 2 ]] || die "--runner-image requires an argument: noble or resolute"
      RUNNER_IMAGE_NAME="$2"
      EXPL_RUNNER_IMAGE_NAME="$2"
      shift 2
      ;;
    -h|--help) usage; exit 0 ;;
    preflight|config|pool|watch|verify|postjob|cleanup|all) COMMAND="$1"; shift ;;
    *) usage >&2; die "unknown argument: $1" ;;
  esac
done

run_all() {
  local rc=0
  step_preflight || rc=$?
  step_config || rc=$?
  step_pool || rc=$?
  step_watch || rc=$?
  step_verify || rc=$?
  step_postjob || rc=$?
  step_cleanup || rc=$?
  return "${rc}"
}

main() {
  init_arch
  validate_modes
  case "${COMMAND}" in
    preflight|all) # these define the modes; step_preflight saves them on success
      validate_local_provider
      ;;
    *) load_saved_modes; validate_modes ;;
  esac
  validate_registry_gate
  validate_non_jit
  validate_exit_report
  # In scale-set mode the scale set name is fixed up front, by preflight/all
  # (generating and saving one if needed) or by any command given an explicit
  # SCALESET_NAME, so every later step agrees from the start. Unlike the
  # modes, the name describes no generated artifact (it is only the label the
  # workflow targets), so saving it before preflight's downloads and builds
  # cannot leave anything inconsistent. Pool mode has no scale set name and
  # never creates the file.
  if [[ "${GARM_TARGET}" == "scaleset" ]]; then
    case "${COMMAND}" in
      preflight|all) resolve_scaleset_name ;;
      *) [[ -z "${SCALESET_NAME}" ]] || resolve_scaleset_name ;;
    esac
  fi
  case "${COMMAND}" in
    preflight) step_preflight ;;
    config)    step_config ;;
    pool)      step_pool ;;
    watch)     step_watch ;;
    verify)    step_verify ;;
    postjob)   step_postjob ;;
    cleanup)   step_cleanup ;;
    all)       run_all ;;
  esac
}

main
