# Changelog

Changes in each version, newest first. The
[releases page](https://github.com/TzuH-Hsu/garm-provider-docker/releases) also
says what to do before an upgrade, and describes the versions before `v0.2.9`.
The project follows [Semantic Versioning](https://semver.org/). Before `v1.0.0`,
a minor release may include breaking changes.

## [0.5.1](https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.5.0...v0.5.1) (2026-12-29)


### 🐛 Bug Fixes

* **images:** run the preinstalled pnpm with the job's own Node.js ([#204](https://github.com/TzuH-Hsu/garm-provider-docker/issues/204)) ([4ba5c62](https://github.com/TzuH-Hsu/garm-provider-docker/commit/4ba5c6250cd1a5cbea4b802a691c9bbdaa942632))

## [0.5.0](https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.4.1...v0.5.0) (2026-12-29)


### ⚠ BREAKING CHANGES

* **images:** `node` is Node.js 24 in both runner images. It was 18 in garm-runner-noble and 22 in garm-runner-resolute. A job that needs an older version sets it up with actions/setup-node.
* **images:** a tool in `~/.local/bin`, `~/.cargo/bin` or `~/.dotnet/tools` now wins over a system tool with the same name, and `pip install` can change system Python packages inside the runner container. A job that needs the system tool calls it by its full path. A job that needs the system packages unchanged installs into a virtual environment.

### 🚀 Features

* **images:** add common command-line tools, build headers and database clients ([#199](https://github.com/TzuH-Hsu/garm-provider-docker/issues/199)) ([5c08c6f](https://github.com/TzuH-Hsu/garm-provider-docker/commit/5c08c6ff7d70048dff9f3d87d7b6dd94699047c0))
* **images:** add the pip, apt, PATH and SSH defaults of GitHub-hosted runners ([#197](https://github.com/TzuH-Hsu/garm-provider-docker/issues/197)) ([9fa54af](https://github.com/TzuH-Hsu/garm-provider-docker/commit/9fa54af8a1a84336b921ece71e4d48d0a9ef6ce5))
* **images:** make Node.js 24 the default, with npm, npx, yarn and corepack ([#198](https://github.com/TzuH-Hsu/garm-provider-docker/issues/198)) ([3084a85](https://github.com/TzuH-Hsu/garm-provider-docker/commit/3084a85420d51293c77f8b9f631c23b42fe58c0d))
* sign the published container images ([#195](https://github.com/TzuH-Hsu/garm-provider-docker/issues/195)) ([553c1a9](https://github.com/TzuH-Hsu/garm-provider-docker/commit/553c1a95090137e4c6727ade5abc3785dfd5f924))


### 📦 Dependencies

* bump the container-base-images group across 2 directories with 1 update ([#202](https://github.com/TzuH-Hsu/garm-provider-docker/issues/202)) ([3f11925](https://github.com/TzuH-Hsu/garm-provider-docker/commit/3f11925c3d8dd135ed7a961281d904d1e91178a6))

## [0.4.1](https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.4.0...v0.4.1) (2026-12-28)


### 🐛 Bug Fixes

* **images:** put uv's cache on the workspace volume ([#180](https://github.com/TzuH-Hsu/garm-provider-docker/issues/180)) ([5349ef7](https://github.com/TzuH-Hsu/garm-provider-docker/commit/5349ef7dd74a65944a3cef495461854fbfcb7592))


### 📦 Dependencies

* bump the container-base-images group across 2 directories with 1 update ([#191](https://github.com/TzuH-Hsu/garm-provider-docker/issues/191)) ([3dceabe](https://github.com/TzuH-Hsu/garm-provider-docker/commit/3dceabe1939965d62581aecb13aeaaa75bc2a439))

## [0.4.0] - 2026-12-27

**Before you upgrade:**

- Check that `[cache] toolcache_path` and `pnpm_store_path` are not at, inside
  or around `/opt/garm` or `/etc/garm`, where the runner images keep the
  job-started hook and its settings. Such a config no longer loads. The default
  paths are fine. ([#117])
- Check every pool's `extra_env` for a value with a line break or a NUL byte. It
  is now rejected, and every create on that pool fails with the name of the
  variable. Encode such a value first, for example as base64. ([#178])
- Update the runner images together with the provider if you have pools with
  `disable_jit_config`, the DinD image cache or the new dependency cache.
- If several providers share one Docker daemon, upgrade all of them before a pool
  sets `cache_tier`.
- A proxy that is already set in GARM takes effect in new runners after the
  upgrade. A CA bundle does too, once the runner image is updated. Before, the
  runner got neither.

**Before you downgrade:**

- Remove `runner_cpus`, `dind_cpus`, `dep_cache` and `cache_tier` from every
  pool's `extra_specs`. Older versions reject these keys, and every create on
  that pool fails.
- Then remove the volumes labelled `garm.docker/cache-tier=untrusted`. Older
  versions cannot tell the tiers apart and could mount an untrusted toolcache or
  pnpm store on a trusted pool. The commands are at the end of
  [the dependency cache section](docs/config-reference.md#dep_cache-dependency-cache-experimental).

### Security

- On pools with `disable_jit_config`, the registration token was on the command
  line of `config.sh`, where every local user of the Docker host could read it
  while the runner registered. The token can register more runners in the same
  scope while it is valid. It is now passed in that command's environment,
  which only root and a user with the runner's UID and GID can read. Low
  severity; pools with just-in-time configuration, the default, and scale sets
  never used this token. Needs the new runner image. ([#140])
- On pools with `disable_jit_config`, a line break in an `extra_env` value could
  set variables that `[extra_specs].allowed_env` does not list, or that the
  provider reserves. Such values are now rejected. Low severity; it needs an
  `allowed_env`, empty by default, that lists a variable that `config.sh` copies,
  such as `LANG`. Pools with just-in-time configuration and scale sets are not
  affected. ([GHSA-2rp6-3f3r-gfxq], [#178])

### Added

- Optional CPU limits for the runner and the DinD sidecar: `runner_cpus` and
  `dind_cpus`, in `[resources]`, in `[flavors.<name>]` and, up to the operator's
  value, in `extra_specs`. Unset means unlimited, as before. Most tools still
  see every core, so set their parallelism yourself. See
  [CPU limits](docs/config-reference.md#cpu-limits). ([#150])
- **Experimental:** a persistent Go module and build cache per repository, off by
  default. It needs `[dep_cache] enabled = true`, `{"dep_cache": ["go"]}` in the
  pool's `extra_specs`, the new runner images and, with rotation on (the
  default), `[host_gc] mode = "act"`. Organization and enterprise pools also need
  `allow_org_shared = true` in both `[cache]` and `[dep_cache]`. Workflows
  need `cache: false` on `actions/setup-go`, and `-count=1` on Go tests of
  external services. See
  [Dependency cache](docs/config-reference.md#dep_cache-dependency-cache-experimental).
  ([#117])
- A trust gate for that cache, on by default. On a trusted pool, a job from a
  fork's pull request, from Dependabot or Renovate, or from an event outside
  `trusted_events` ends before its first step. Send such jobs to a pool with
  `cache_tier = "untrusted"` or without `dep_cache`. The
  [config reference](docs/config-reference.md#dep_cache-dependency-cache-experimental)
  says what the gate cannot do. ([#117])
- `extra_specs.cache_tier`: `trusted`, the default, or `untrusted`. An untrusted
  pool gets a toolcache, pnpm store and dependency cache of its own. The tiers
  separate nothing on `privileged-sidecar` pools, whose jobs are root-equivalent
  on the host, and both tiers share the repository's diagnostic logs. ([#117])
- A proxy that is set on a pool or scale set in GARM reaches the runner and its
  DinD sidecar. See
  [A proxy for the runners](docs/config-reference.md#a-proxy-for-the-runners).
  ([#176])
- The CA bundle set in GARM is installed in the runner, so jobs trust it. Needs
  the new runner image. See
  [A private certificate authority](runner-images/README.md#a-private-certificate-authority).
  ([#177])

### Changed

- A create whose GARM metadata URL is neither `https` nor `http` to a loopback
  address fails before any image pull, not after. ([#158])
- Custom checks in `job-started.d` run without `GITHUB_ENV` and `GITHUB_PATH`, so
  a check can no longer change the environment of later steps. ([#117])
- The documentation of `job_hooks = "fail"` was wrong: after a check finds
  damage, steps with `if: always()` or `if: failure()` and the `pre:` scripts of
  actions still run. The behaviour has not changed. ([#117])

### Fixed

- A create that is removed while it still runs, for example during an image pull
  of more than 20 minutes, no longer leaves volumes without labels, which no
  cleanup finds. Earlier releases may have left some: they have no labels and are
  named `<instance>-<32 hex>-workspace`, `-socket` or `-dind-state`. ([#155])
- With `[cache].enabled = false`, a create that takes more than 20 minutes now
  fails and GARM retries it, as with the cache on. Before, its runner could start
  on the network of a newer create, and `DeleteInstance` could not remove the
  result. ([#155])
- `DeleteInstance` no longer fails with `removal of container ... is already in
  progress`. It waits up to 15 seconds for the other removal. The orphan sweep
  inside `CreateInstance` and `ListInstances` does the same, so these calls can
  take that much longer for each such container. ([#155])
- The orphan sweep no longer removes the network and volumes of a create that has
  just taken over the instance name, or a runner that a slow create has just
  started. ([#155])
- An image pull that fails partway, for example because the disk is full, fails
  the create with the image's name and Docker's reason, not later with
  `No such image`. ([#156])
- A Docker daemon restart with `live-restore` while a runner comes up no longer
  makes GARM believe that the runner stopped. Before, GARM could remove a healthy
  runner at its bootstrap timeout. ([#162])
- Two log messages for a GARM container without an init process are correct: when
  the status watcher started, and the one about PID 1, which had a line break in
  it. ([#162])
- `[dind_cache].untrusted_actors` ignores case, as GitHub logins do. Before,
  `Some-Bot` did not match `some-bot`. Needs the new runner image. ([#159])
- `[dind_cache].untrusted_actors` accepts logins of Enterprise Managed Users, such
  as `mona-cat_octo`. Before, the underscore made the config fail to load.
  ([#159])
- Host GC in `act` mode empties a cache volume in which a job left a file or a
  symlink named `.garm-trash`. Before, every wipe of that volume was aborted.
  ([#117])
- A repository URL with an empty name, such as `https://github.com/acme/.git`, is
  rejected. ([#174])
- Host GC rejects a disk size that does not fit in 64 bits. Before, it could
  count as negative free space. ([#174])

## [0.3.0] - 2026-12-26

**Before you upgrade:** check every pool and scale set whose `extra_specs` sets
`extra_env`. If one sets a variable listed under Security below, its creates
fail after the upgrade until you remove the variable. A custom runner image
also needs GNU `find` for the diagnostic-log prune, and the reworded entrypoint
errors need the runner images of this release.

### Security

- **Breaking for some pools:** `extra_specs.extra_env` can no longer set
  `SHELLOPTS`, `BASHOPTS`, `PS4`, `DOTNET_STARTUP_HOOKS`, `PYTHONPATH`,
  `PYTHONHOME`, `PYTHONSTARTUP`, `PYTHONUSERBASE`, `PYTHONPLATLIBDIR` or
  `PYTHONPYCACHEPREFIX`, in upper or lower case, even when `[extra_specs].allowed_env`
  lists the name. They change how the runner's shell and interpreters start or
  where they load code from. Other `PYTHON*` names, such as
  `PYTHONUNBUFFERED`, work as before.
- **Upgrading:** only a pool or scale set whose `extra_env` sets one of these
  names is affected, which until now needed the name in `allowed_env`. Its
  creates fail after the upgrade with an error that names the variable; deletes
  and other pools are not affected, and the provider config itself still loads.
  Remove the variable from the pool's `extra_specs` before you upgrade, and set
  it in the workflow instead.

### Added

- `CreateInstance` and `GetVersion` log one warning that names the provider
  config keys this version does not know, such as a misspelled `runner_memry`.
  They are still ignored.
- A runner that exits before it is listening for jobs is reported to GARM with
  its exit code, whether it ran out of memory, and its last output, screened for
  credentials; `garm-cli runner show` prints the message until GARM removes the
  runner, roughly 2 to 10 minutes after the exit. The provider's log keeps it
  if `[logging] file` is set. Before, GARM was told only that the container had
  stopped, and nothing at all when that happened after
  `[status_report] timeout_seconds`. The status watcher now waits for such an
  exit until 10 minutes after it started, instead of ending at the timeout.
  The runner's status stays `installing`. GARM accepts no report once a runner is
  `idle`, so later exits are still only in the provider's log.

### Changed

- The diagnostic-log prune also deletes files dated in the future, links,
  FIFOs, sockets and empty directories once they are past
  `diagnostic_log_retention_days`, and with `0` everything whatever its date.
  The runner's own `pages` and `blocks` directories stay. A custom runner image
  needs a `find` that has `-cmin`: GNU findutils has it, Alpine's BusyBox does
  not. Without it nothing is pruned.
- Text read from the DinD sidecar is cut to a fixed length in the
  `teardown: DinD sidecar IO` line.
- The DinD slot trust check of a delete gives up after 10 seconds, so a slow
  Docker daemon does not hold up the teardown. The slot is then wiped before its
  next job.
- The screen for runner output in the provider's log, and now in GARM's
  messages, also withholds a line with `Basic` credentials, a `pwd=` value or
  the password flag of `docker login`, and replaces invisible Unicode characters
  such as bidi overrides.
- The runner image's entrypoint words two of its timeout errors, for the
  credentials and for the externals cache, so that this screen no longer
  withholds them. This needs the new runner image.

### Fixed

- A diagnostic-log prune no longer deletes the log of a running job. With
  `diagnostic_log_retention_days = 0`, and with 1 to 4 days for a step that
  prints nothing for that long, the job passed but its log could be missing on
  GitHub. Files in the runner's `pages` and `blocks` directories now stay for
  at least 6 days; a job can run for 5.
- The host GC disk probe now reports one filesystem, `both`, when image layers
  and volumes share one. Overlay gives each mount a filesystem ID of its own on
  current kernels, so the probe listed such a disk twice, as `volumes` and
  `layers`, and called the second reading advisory. The probe helper now also
  makes a few empty directories in its own writable layer and checks that both
  readings change together. When that is not shown (on btrfs, on a full disk, or
  under very busy writers), the disk is still listed twice, as before. The
  pressure level does not change
  ([#128](https://github.com/TzuH-Hsu/garm-provider-docker/issues/128)).

## [0.2.19] - 2026-12-24

This release repairs the runner images of v0.2.18. The provider itself has not
changed. If you use the runner images, move `runner_image` and every flavor to
the images of this release.

### Changed

- The runner 2.339.1 in the v0.2.18 images no longer bundles Node 20. Actions
  that declare `node20` run on Node 24, and the old opt-out
  `ACTIONS_ALLOW_USE_UNSECURE_NODE_VERSION` is gone. The v0.2.18 notes did not
  say so.

### Fixed

- The runner images have `npm` and `npx` in the runner's bundled Node again. The
  base image deletes them, and the v0.2.18 images were the first with that base,
  so a job that runs `pnpm/action-setup` without setting up Node.js first failed
  there with `spawn npm ENOENT`. On the Noble image v6 of that action still needs
  `actions/setup-node` before it, as with earlier releases, because the image's
  Node 18 is too old for it. `corepack` in the bundled Node is not restored: use
  `actions/setup-node`. The image build now fails when a documented tool is
  missing, and the live gate runs `pnpm/action-setup`.

## [0.2.18] - 2026-12-24

Before you upgrade, check two things: `[dind_cache].trusted_events` accepts fewer
events (see Security), and the runner images of earlier releases carry a runner
version that GitHub retires by 2027-01-04 (see Changed).

Known problem: in the runner images of this release, `pnpm/action-setup` fails
with `spawn npm ENOENT` in a job that has not set up Node.js before it. Run
`actions/setup-node` first, or use the images of v0.2.19.

### Added

- Host space management, second phase: `[host_gc] mode = "act"` (opt-in; the
  default stays `log`). An act round empties eligible superseded cache volumes
  with a short no-network wipe helper, claimed first by a `garm-reclaim-*`
  tombstone that creates of that volume check after pinning it (a hit fails the
  create closed and GARM retries), and removes eligible retired provider images
  by digest reference, never forced and never one with a tag. Rounds cap their
  work (4 wipes, 8 under hard pressure, and 2 image removals) and keep it within
  their 12 minute deadline. A tombstone no round released stops blocking creates
  after its 30.5 minute hold. A runner create whose post-pin check runs more than
  20 minutes after its claim network now fails closed, so keep each pool's
  `runner_bootstrap_timeout` at most 20 minutes; the orphan sweep's warning names
  it when it tears down a runner that never started.
  `hard_pressure_action = "refuse"` (needs `act` and the probe) fails creates
  while the disk stays under hard pressure after a round tried to reclaim; a
  reading that no round has renewed for 34 minutes no longer refuses. New
  summary fields: `reclaim`, `wipe_skipped`, `remove_refused`, `tombstones`,
  `tombstones_released`.
- **Before any provider entry uses `act`:** upgrade every entry of that
  controller on the Docker host to this release and set each to `log` or `act`.
  Providers up to v0.2.17 do not check for a wipe in progress, and an entry with
  `mode = "off"` does not tell the others which caches it uses.

### Changed

- The runner images carry GitHub Actions runner 2.339.1 (before: 2.336.0 in the
  Noble image, 2.338.0 in the Resolute image). GitHub retires old runner
  versions and may stop sending them jobs. Its API gives 2026-11-05 as the end
  date of 2.336.0 and 2027-01-04 as that of 2.338.0, so move `runner_image` and
  every flavor to the images of this release before then.

### Fixed

- Host GC rounds decide about images again on hosts that use Docker's containerd
  image store, the default of a fresh Engine 29 install. That store lists an
  image pulled by digest under `RepoTags` too, so v0.2.15 to v0.2.17 took every
  runner and DinD image for one an operator had tagged: `mode = "log"` always
  reported `images_recorded=0`, `images_retired=0`, `images_eligible=0` and
  `images_untouched=0` there. Nothing was removed that should have stayed.
- A provider entry whose top-level `runner_image` is not present on the host, for
  example because its pools use only flavors, now publishes its host GC
  protection record from another of its images that is. Before, the rounds of
  another entry of the same controller counted its current caches as superseded.
  The create that pulls an image publishes the record again.
- Host GC rounds no longer count a cache volume as superseded that a runner image
  not pulled yet may use. The OS release of such an image is unknown, so the
  toolcache and pnpm volumes of every OS release in its entry's `generation` and
  `pnpm_major` stay until the image is pulled once or leaves the config.
- The command that a host GC round logs to drop its records, and the one in the
  docs, now name the controller. Before, they dropped the records of every
  controller on the host, which restarted the graces of the others too.
- When the disk is so full that Docker cannot create the container that claims a
  host GC round, the provider now warns that host GC cannot run and frees
  nothing until some space is freed by hand. Before, no round ran and only a
  `debug` line said so, while the docs promised a report of hard pressure.
  `host-gc run` names the cause and what to do, and
  [troubleshooting](docs/troubleshooting.md#the-disk-is-full-and-host-gc-cannot-run)
  has the steps.

### Security

- **Breaking for some configs:** `[dind_cache].trusted_events` now accepts only
  `push`, `schedule`, `workflow_dispatch`, `merge_group`, `release` and
  `repository_dispatch`. Before, any well-formed event name was accepted, so a
  config could list an event that people without write access can trigger on the
  default branch, such as `pull_request_target`, `issue_comment` or
  `workflow_run`, and such a job's images were kept for later jobs.
  `pull_request`, `pull_request_review` and `pull_request_review_comment` are
  refused too, because the runner image's hook cannot tell a fork's merged pull
  request apart. The JSON schema has the same list.
- **Upgrading:** with `[dind_cache] enabled = true` and any other event in
  `trusted_events`, the config fails to load after the upgrade, and every
  provider command fails with it, creates and deletes included; the error names
  the event. The default list is not affected. Remove the event from
  `trusted_events` before you upgrade. If it was listed, a slot may still hold
  what such a job left: once the jobs started under the old config have ended,
  remove the never-started `garm-dind-trusted-*` containers with `docker rm`,
  and each slot is wiped before its next job.
- **`[network].internal = true` does not keep jobs away from the host.** The docs
  said that it gives a job no egress at all. It removes the route to other
  networks, but a job still reaches services on the Docker host that listen on
  all interfaces, through its network's gateway address. The setting works as
  before; only the docs were wrong. This matters if you set it to protect the
  host. In that case add a host firewall rule for traffic from the job networks,
  or bind those services to loopback, and make sure that the Docker daemon does
  not listen on TCP: see
  [traffic from jobs to the host](docs/hosts.md#traffic-from-jobs-to-the-host).
- A password in GARM's metadata or callback URL (`https://user:password@...`) was
  written to the provider's log and to its error output, which GARM records. The
  provider refuses such a URL, and the refusal repeated it. A password in a `docker_host`
  with a network address was logged the same way when the daemon could not be
  reached. The value is no longer shown. If you ever had such a URL, change that
  password and delete the old logs. Low severity: it takes such a URL and access
  to the logs.
- The docs said that runner credentials never touch the host's disk. That holds
  for the delivery of just-in-time credentials, with two exceptions that are now
  documented. Pools with `disable_jit_config` write the credentials to the
  container's writable layer for a short time during registration, and a host with
  swap can swap the in-memory files out. Low severity: reading them takes access
  to the host's disk. On a host with swap, encrypt it or turn it off.
- The runner image builds check the pnpm tarball against a pinned hash and fail
  if it differs. If you build them yourself with another `PNPM_VERSION`, pass
  the matching `PNPM_INTEGRITY` as well.
- The documented `gh attestation verify` command now also requires the release
  workflow and the version's tag, and comes before the install step. It works
  for every release that has an attestation (v0.2.13 and later).
- The release and image workflows refuse a tag whose commit is not on `main`,
  use no Actions cache for what they publish, and pin the QEMU setup image and
  the Dockerfile frontend by digest.

## [0.2.17] - 2026-12-20

### Fixed

- The `teardown: DinD sidecar IO` line no longer reports the measurement as
  unavailable when the sidecar's `io.stat` lists a device with no counters,
  such as `251:0` alone; that device counts as zero bytes written.
- When `io.stat` cannot be read and the sidecar shares the network namespace of
  a runner that has stopped or been removed, the line no longer asks Docker's
  stats endpoint, which can only fail there, and no longer passes on the
  daemon's misleading `invalid id: id is empty`. `stats_error` now says the
  sample was skipped and why.

## [0.2.16] - 2026-12-10

### Security

- Release binaries and the provider image are now built with Go 1.27.5, which
  includes security fixes to the `encoding/json`, `encoding/json/v2`, `mime`,
  `mime/multipart` and `net/http` packages. `govulncheck` reports none of them
  as called from this code.

## [0.2.15] - 2026-12-09

### Added

- Host space management, first phase: log only
  ([ADR-007](docs/adr/ADR-007-host-cleanup.md)). With `[host_gc]` at its
  default `mode = "log"`, `ListInstances` and `CreateInstance` no longer run
  the housekeeping themselves: within a 5 second bound they publish their
  provider entry's protection record and start a detached round, at most once
  per controller every 5 minutes. The round runs the moved housekeeping
  (leaked-helper reaper, stale-cache and cruft reports, diagnostic-log prune,
  idle-slot GC), probes the disk (`soft`, `hard` or `unknown` pressure, and the
  build cache's size), decides which cache volumes are superseded and which
  images are retired, and writes the records that hold those times. It deletes
  no cache volume and no image. Its summary and 7-day notices are stored on a
  result container and in one `host GC round` log line. `mode = "off"` keeps
  the earlier inline housekeeping. Rounds need an init where the provider runs
  (`docker run --init`); without one, calls keep the housekeeping inline and the
  result carries a `no_reaper` notice. Set a `[logging]` file to keep the
  round's lines.
- `garm-provider-docker host-gc status` prints the newest round result of each
  controller, and `garm-provider-docker host-gc run --config <file>
  --controller <id>` runs one round in the foreground, for hosts that want
  rounds from a timer (see
  [hosts](docs/hosts.md#running-rounds-from-a-timer-optional)).
- The DinD burst guard taken by a round carries its deadline, so a guard left
  by a killed round is removed once the deadline passes instead of after 45
  minutes.
- **Upgrading:** rounds start on the first call after the upgrade, because
  `mode = "log"` is the default. Set `mode = "off"` to keep the earlier inline
  housekeeping.
- **Downgrading:** an older release ignores `[host_gc]` and runs the
  housekeeping inline again. The rounds' bookkeeping stays behind: never-started
  `garm-hostgc-*`, `garm-gcresult-*`, `garm-gcprobe-*` and `garm-gcprot-*`
  containers, and `garm-gcrecord-*` and `garm-gc-probe-*` volumes. Remove them
  by name once you no longer need the round history.

## [0.2.14] - 2026-12-07

### Added

- An opt-in cross-job image cache for `privileged-sidecar` DinD
  ([ADR-006](docs/adr/ADR-006-dind-image-cache.md)). With `[dind_cache]
  enabled = true` in the provider config and `{"dind_cache": true}` in a
  repository-scoped pool's `extra_specs`, the sidecar's `/var/lib/docker` is a
  persistent per-pool slot instead of a fresh volume. Before each job a
  network-less helper scrubs the slot: it removes the previous job's
  containers, volumes, networks, plugins and swarm state, removes every tag
  (pulled images stay under a hold tag, and the next pull reuses them), keeps
  only pulled images by default (`retain = "pulled"`), and trims the slot to
  `max_size_gib`. A slot that fails a scrub, or whose job failed to start, is
  wiped before it is used again; when anything else fails, the job falls back
  to a per-job data root.
  Idle slots are wiped after `max_idle_days`, and the provider never removes a
  slot volume. Each DinD create logs one `CreateInstance: DinD data root` line,
  and the sidecar carries the `garm.docker/dind-state` and
  `garm.docker/dind-slot` labels. Enable it only on pools whose jobs are all
  trusted; see [the config reference](docs/config-reference.md#dind_cache-dind-image-cache)
  for routing dependency-update and fork pull-request jobs to another pool.
- With the cache on, a slot's state carries forward only from jobs on a trusted
  ref (`[dind_cache].untrusted = "wipe"`, the default). The runner image's
  job-started hook attests, with an HMAC keyed by a per-job secret, whether the
  job's event is in `trusted_events`, its actor is not in `untrusted_actors`
  (dependency bots by default) and its ref is the default branch. The check
  fails closed: a slot keeps its state only while a host-side trusted record
  (a never-started `garm-dind-trusted-*` container) proves its last job
  attested, and every lease consumes the record. Any other job, a job whose
  hook did not run, a runner image without the hook, and a marker or record
  removed by `docker container prune` leave the slot to be wiped before the
  next job. This is defense in depth, not a
  security boundary: keep routing untrusted jobs to a pool without the cache.
  `untrusted = "keep"` turns it off.
- DinD sidecars on a slot get a 30-second stop timeout, so the daemon can shut
  down cleanly before teardown.
- **Downgrading:** remove `dind_cache` from every pool's `extra_specs` before
  installing an older release. Older releases reject the key, and every create
  of such a pool would fail. Slot volumes (`garm-dind-slot-*`) are left behind;
  remove them by hand once no sidecar uses them.
- A build can stamp the version with `-X main.Version`, as the GARM container
  image does for every provider it bundles. `GetVersion` reports that value when
  it is set; release builds still stamp `internal/version.Version`.
- `[logging] level` sets the log level in the provider config: `debug`,
  `info`, `warn` (or `warning`) or `error`, the values of GARM's own
  `[logging] log_level`. Unset means `info`, as before. GARM never passes a
  variable whose name starts with `GARM` to an external provider, so
  `GARM_PROVIDER_DOCKER_LOG_LEVEL` could reach GARM's calls only through a
  wrapper script. The variable still works and, when set to a known level,
  overrides the config; an unknown value is ignored rather than replacing the
  configured level with `info`. An invalid `level` fails the config load. The
  status watcher logs at the level of the call that started it.

### Fixed

- A pool whose `arch` differs from the Docker host's is rejected. No pull or
  container create passes a platform, so the daemon runs every image for its
  own architecture: an `arm64` pool on an amd64 host ran amd64 runners labeled
  `arm64`, and jobs that targeted one architecture silently ran on the other.
  `CreateInstance` now compares the pool's `arch` with the `Arch` the daemon
  reports in its version, before it changes anything on the host, and fails
  if the two differ or the daemon's architecture cannot be read. Use a
  separate provider entry and Docker host for each architecture. Before
  upgrading, check that the `os_arch` of every pool and scale set on the
  provider matches its Docker host, because a mismatched one stops getting
  runners.

## [0.2.13] - 2026-12-03

### Security

- The OpenTelemetry modules that the Docker client pulls in move from v1.45.0
  to v1.47.0, which fixes GO-2026-6974 (GHSA-q7gw-24fr-5p69), a bypass of the
  attribute length limit, and GO-2026-6975 (GHSA-rrfc-gjm9-cgrj), memory
  amplification when parsing W3C baggage. `govulncheck` reports GO-2026-6974
  as reachable in v0.2.12 through the Docker client's own tracing of exec
  calls, and GO-2026-6975 as imported but not called. The provider does not
  set up OpenTelemetry itself.

### Added

- Release binaries come with a signed SLSA build provenance attestation. It is
  stored in GitHub's attestation store and also attached to the release as
  `garm-provider-docker_<version>.sigstore.json`. Check a binary with
  `gh attestation verify <file> --repo TzuH-Hsu/garm-provider-docker`.

### Changed

- Building from source now needs Go 1.26.0 or newer. The `go` line in `go.mod`
  moves from `1.25.0` to `1.26.0`, because module updates (starting with the
  OpenTelemetry SDK that the Docker client pulls in) require it, and Go 1.25
  no longer receives security fixes. Release binaries were already built with
  Go 1.27.4 and still are.
- The `go` line also sets the binary's `GODEBUG` defaults, so the provider now
  runs with the Go 1.26 defaults. The one an operator may notice is
  `urlstrictcolons`: a URL whose IPv6 host is not in brackets, such as
  `http://::1:3128`, no longer parses. That applies to the provider config, to
  the URLs GARM passes in, and to the `HTTP_PROXY` and `HTTPS_PROXY` values the
  status watcher uses. Write the address in brackets: `http://[::1]:3128`. The
  provider's TLS connections to GARM also offer two more post-quantum key
  exchanges (`tlssecpmlkem`).

### Fixed

- Git LFS works in runner jobs without per-repository setup. The base images
  ship `git-lfs`, but nothing registered its filters, so a plain `git lfs pull`
  printed "Git LFS is not installed for this repository" and left pointer
  files in place. Both runner images now run `git lfs install --system`, as
  GitHub-hosted images do. `actions/checkout` with `lfs: true` already worked,
  because it installs the filters for its own repository.

## [0.2.12] - 2026-11-16

### Security

- Release binaries and the provider image are now built with Go 1.27.4, which
  fixes GO-2026-6859, a crash of HTTP/1 servers in `net/http`. `govulncheck`
  reports it as reachable from this code, but the provider runs no HTTP
  server.

### Changed

- Jobs whose repository's pnpm store is already damaged now fail instead of
  passing without doing their work, because `job_hooks` defaults to `fail`
  (see Added). A job that fails this way after the upgrade was most likely
  passing falsely before. To keep such jobs running while you remove the
  repository's pnpm cache volume, set `job_hooks = "warn"` in the provider
  config, or `{"job_hooks": "warn"}` in the pool's `extra_specs`.

### Added

- The runner images now run a job-started hook before the first step of every
  job. Its first check fails a job whose persistent pnpm store holds a 0-byte
  `pnpm` binary, the damage that a bootstrap pnpm older than 11.22.0 can leave
  behind (`pnpm/action-setup` before v6.1.0). Before, every `pnpm` command in
  such a job printed nothing and exited 0, so install, lint, test and build
  steps passed without running. Now the job fails at "Set up runner" with an
  error annotation that names the cause and the fix (a warning annotation when
  `job_hooks` is `warn`). The operator still has to remove
  the repository's pnpm cache volume; see `docs/package-store-installs.md`.
  Other checks can be added as files in `/opt/garm/hooks/job-started.d/` of a
  derived image. The hook needs a runner image built from this change.
- `job_hooks` (`fail`, the default, `warn` or `off`) sets what the hook does
  when a check finds damage. It is a top-level key of the provider config and
  can be overridden per pool in `extra_specs`. The provider passes the result
  to the runner as `GARM_JOB_HOOKS`. Use `warn` or `off` to keep jobs running
  while a damaged store is replaced.

## [0.2.11] - 2026-11-09

### Security

- Pools that set `disable_jit_config` no longer leave the registration token
  on the runner. The provider delivers the token to `/run/garm/registration-token`
  and the runner image's entrypoint read it, but nothing removed it, so it stayed
  readable by job steps for the life of the runner. A registration token can
  register new runners in the same repository, organization or enterprise
  for as long as it is valid, which is one hour. The entrypoint now
  deletes the file as soon as it has read it, before `config.sh` runs, and
  stops the runner if it cannot. JIT pools and scale sets do not deliver the
  file and were not affected. Use a runner image built from this change; runners
  from earlier images keep the old behavior until they are replaced. During
  registration, `config.sh` still receives the token on its command line, but
  that runs before any job starts.

### Added

- Go updates are now proposed automatically. Renovate opens a pull request for
  a new Go release that moves the `toolchain` line in `go.mod` and the
  `golang` image in the Dockerfile together, and Dependabot opens a monthly
  pull request for Go module updates. Nothing merges on its own.
- CI fails when the `go` line in `go.mod` is not the expected language version
  (`1.25.0`), so a module update cannot raise it unnoticed.
- CI uploads the full `govulncheck` report to code scanning on pushes to
  `main` and weekly, so each advisory appears as an alert in the Security tab.
  The pass or fail rule of the `govulncheck` check is unchanged.

### Fixed

- The orphan sweep no longer removes a paused or restarting runner. It treated
  only a `running` runner as live, so a paused runner was removed once its
  allocation was 20 minutes old, and a runner that had run before and was
  paused or restarting could be removed after 2 minutes. The provider never
  pauses a runner or sets a restart policy, so this affected only runners that
  an operator had paused with `docker pause` or given a restart policy with
  `docker update`. If the sweep cannot inspect a runner that is not live, it
  now logs the error and removes nothing, and a later sweep decides.
- The `repo-scoped caches resolved` log line now names the cache volumes the
  runner mounts. After the provider worked around a volume it does not own, the
  line named the volume it had wanted instead.
- The warning for a status watcher that could not start now says the runner
  stays `pending`, which is what GARM shows. It said `installing`.
- An instance name that would give a one-character container or volume name is
  now rejected before anything is created. Docker requires at least two
  characters. The error for a name over 255 bytes now says the limit comes from
  the filesystem, since a local volume's name is a directory name, and not from
  Docker.

## [0.2.10] - 2026-11-07

### Security

- Release binaries and the provider image are now built with Go 1.27.3 instead
  of Go 1.25.0, so they include the standard library security fixes released
  since. `go.mod` keeps `go 1.25.0` as the language version and adds
  `toolchain go1.27.3`. Before this, CI, the release workflow and the
  Dockerfile all built with the language version, 1.25.0.
- The remaining advisories in `github.com/docker/docker` v28.5.2 have no fixed
  version on the module path this project uses, and are unchanged.

### Added

- CI runs `govulncheck` on pushes, pull requests and weekly. It fails only for
  an advisory that is reachable from this code and has a fixed version.
- CI fails when the Dockerfile's `golang` tag, the installed Go, and the
  `toolchain` line in `go.mod` disagree.

## [0.2.9] - 2026-11-07

### Added

- Exit reports for a runner that stopped on its own now include
  `runner_phase`, which says how far the runner got, for example
  `listening_no_job`, `job_started` or `job_completed`.
- `DeleteInstance` now reports a runner that had already exited before removing
  it, so the report is not lost when GARM deletes the runner before the orphan
  sweep runs. A normal exit after a completed job logs at debug level.
- Contributing guide, code of conduct, security policy, support guide, issue
  forms and pull request template.

### Fixed

- The status watcher now writes to the log file set by `[logging] file`. Its
  output was previously discarded.
- A runner that never started no longer produces an exit report on delete.

[0.4.0]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.19...v0.3.0
[0.2.19]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.18...v0.2.19
[0.2.18]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.17...v0.2.18
[0.2.17]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.16...v0.2.17
[0.2.16]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.15...v0.2.16
[0.2.15]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.14...v0.2.15
[0.2.14]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.13...v0.2.14
[0.2.13]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.12...v0.2.13
[0.2.12]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.11...v0.2.12
[0.2.11]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.10...v0.2.11
[0.2.10]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.9...v0.2.10
[0.2.9]: https://github.com/TzuH-Hsu/garm-provider-docker/compare/v0.2.8...v0.2.9

[#117]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/117
[#140]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/140
[#150]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/150
[#155]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/155
[#156]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/156
[#158]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/158
[#159]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/159
[#162]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/162
[#174]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/174
[#176]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/176
[#177]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/177
[#178]: https://github.com/TzuH-Hsu/garm-provider-docker/pull/178
[GHSA-2rp6-3f3r-gfxq]: https://github.com/TzuH-Hsu/garm-provider-docker/security/advisories/GHSA-2rp6-3f3r-gfxq
