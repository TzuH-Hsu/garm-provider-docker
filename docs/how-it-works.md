# How it works

GARM owns GitHub authentication, scale-set long-polling, JIT configuration and
scheduling. This provider handles instance lifecycle on one Docker host. GARM
invokes it as a subprocess, with environment variables and a JSON payload on
stdin, and reads JSON from stdout. See [the GARM provider contract](garm-contract.md).

## Job resources

Each allocation gets its own bridge network, runner container and workspace
volume, plus a DinD sidecar, socket volume and `dind-state` volume in the DinD
modes. They are created and removed together. The one exception is opt-in: a
`privileged-sidecar` pool with the [DinD image cache](#image-pulls) mounts a
leased, persistent slot as the sidecar's data root in place of the
`dind-state` volume, and the slot outlives the job. Every job-scoped resource carries
`garm.docker/managed=true` and controller, pool and instance labels, and cleanup
always filters on labels. See
[ADR-004](adr/ADR-004-teardown-and-orphan-cleanup.md).

## DinD modes

`dind_mode` is capped by the operator's `allowed_dind_modes`, which `extra_specs`
cannot exceed. It defaults to `["none"]`, and DinD also requires a digest-pinned
`dind_image`.

- **`none`:** no sidecar. A `docker` call in the job fails fast.
- **`privileged-sidecar`:** works without Sysbox, but the sidecar is
  `Privileged=true`, so malicious job code can reach the host. It shares the
  runner's network namespace, so a port a job publishes is reachable on the
  runner's `127.0.0.1`, as on a GitHub-hosted runner. The runner and inner
  containers share one port space.
- **`sysbox-runc`:** a reduced-privilege alternative for hosts with Sysbox. The
  sidecar keeps its own network namespace, so published ports are reached at
  `<instance>-dind`. It has no live gate coverage.

See [ADR-001](adr/ADR-001-dind-strategy.md).

### Container jobs

A job with `container:` runs in a container the runner creates through the
sidecar's daemon, which resolves `/__w` and `/__e` in the sidecar's filesystem.
The sidecar therefore mounts the runner's workspace volume, and the shared
externals volume read-only, at the runner's paths. The externals volume is part
of the cache: with `[cache].enabled = false`, JavaScript actions cannot run in a
container job, although plain `run:` steps still work.

### Image pulls

By default each DinD job starts with an empty image store. A shared
pull-through cache, set with `registry_mirrors`, reduces downloads and Docker
Hub rate limiting. See [Image pulls in DinD jobs](dind-image-pulls.md).

The DinD image cache, off by default, keeps images between jobs. With the
`[dind_cache]` ceiling on and `{"dind_cache": true}` in the `extra_specs` of a
repository-scoped `privileged-sidecar` pool, each job leases one of the pool's
slots: a persistent `/var/lib/docker` that a network-less helper scrubs before
the job. The previous job's containers, volumes, networks and tags are
removed, pulled images stay, and with the default `untrusted = "wipe"` a slot
whose last job did not attest a trusted ref is wiped. A job that finds no
usable slot gets a per-job `dind-state` volume. See the
[config reference](config-reference.md#dind_cache-dind-image-cache) and
[ADR-006](adr/ADR-006-dind-image-cache.md).

## Caches

Toolcache and pnpm store volumes persist across jobs for the same repository,
keyed by normalized repository URL, generation, pnpm major version and the
image's `garm.docker/os-release` label. Org-shared caches are opt-in
(`allow_org_shared`).

By default the garbage collection pass only logs what it finds and reclaims no
cache volume. With `[host_gc] mode = "act"`, [host GC rounds](#host-gc-rounds)
empty superseded cache volumes and remove retired provider images. The emptied
volumes themselves stay, because Docker has no atomic label-qualified volume
delete. To reclaim space by hand, at a quiet moment:

```sh
docker volume prune -a \
  --filter label=garm.docker/cache=true \
  --filter label=garm.docker/controller-id=<your-controller-id>
```

`docker volume prune` skips volumes in use. The filter also matches DinD image
cache slots (`garm.docker/cache-kind=dind-state`): a slot leased by a running
job is in use and skipped, and removing an idle one costs its pool one cold
start. The provider itself never removes a slot volume, but it empties slots
idle for `max_idle_days` and wipes slots when free space is low. The provider
does prune files inside the diagnostic-log volume to
`diagnostic_log_retention_days`, at most once every 6 hours per controller;
files that can still be part of a running job's log stay for at least 6 days.
That interval is recorded in a never-started `garm-diagprune-stamp-*` container,
and `ListInstances` throttles its orphan sweep
(3 minutes) with a `garm-sweep-stamp-*` container. These are safe to remove. The
DinD image cache's trust check keeps two more never-started containers per slot,
`garm-dind-untrusted-*` and `garm-dind-trusted-*`; removing them, for example
with `docker container prune`, is safe too and only makes the next lease of
their slot wipe it. See
[ADR-003](adr/ADR-003-cache-keying-and-lifecycle.md) and
[package store installs](package-store-installs.md).

### Dependency cache (experimental)

Off by default. With the [`[dep_cache]`](config-reference.md#dep_cache-dependency-cache-experimental)
ceiling on and `{"dep_cache": ["go"]}` in a pool's `extra_specs`, the runner
gets a per-repository `deps` volume at `/opt/dep-cache` (by default), and the
provider sets `GOMODCACHE` and `GOCACHE` under it before the runner starts.
Only Go is implemented in this release.

- **Keying.** Repository, runner image OS release, trust tier, `generation`,
  the tier's rotation (`rotate_days`, default 30, or `untrusted_rotate_days`,
  default 7) and a rotation epoch taken from the Docker daemon's clock, offset
  per repository; with `scope = "pool"`, the pool as well. Each period starts
  an empty volume; the host GC round (`act`) empties the superseded ones.
- **Trust tiers.** `extra_specs.cache_tier = "untrusted"` gives a pool its own
  toolcache, pnpm store and dependency cache. A trusted-tier pool (the
  default) never mounts them. Tiers separate nothing on a
  `privileged-sidecar` pool, whose jobs are root-equivalent on the host, and
  the repository's diagnostic-log volume is shared read-write by both tiers.
- **Trust gate.** On a trusted-tier pool, the job-started hook ends an
  untrusted job before its first step: an event outside `trusted_events`
  (which may list only triggers that need write access and the pull request
  events, so `pull_request_target`, `issue_comment`, `workflow_run` and the
  like always), a fork's pull request, a pull request event whose payload
  carries no pull request, a job whose actor or triggering actor is a
  dependency bot, or a payload it cannot read. The hook stops the runner
  process that would run the steps before it decides, and kills it when it
  refuses the job, so not even a step with `if: always()` or an action's `pre:`
  script runs. The job fails within seconds with an annotation that starts with
  `Dependency cache trust gate`. Any branch of the repository passes. The
  [config reference](config-reference.md#dep_cache-dependency-cache-experimental)
  lists what the gate cannot do.
- **Runner side.** The image's entrypoint hands the mounted directory to the
  runner user and, as root before the runner starts, writes the gate's
  settings to the root-owned, read-only `/etc/garm/dep-cache.conf`; the gate
  reads only that file, never the environment, and ends every job when it is
  missing or malformed. After the gate, the fixed `dep-cache.sh` pre-check creates
  `go/mod` and `go/build`; if one is damaged (a symlink, not a directory,
  owned by someone else, without the runner user's read, write and search
  rights, or holding another user's entries where Go writes), it points that
  job's `GOMODCACHE`/`GOCACHE` at `$RUNNER_TEMP` through `$GITHUB_ENV` and the job shows a warning annotation.
  It is the only hook code that may write `$GITHUB_ENV`; `job-started.d`
  drop-ins run without `GITHUB_ENV` and `GITHUB_PATH` in their environment.

**Routing untrusted triggers.** GARM picks a pool by the job's `runs-on`
labels, so a workflow that accepts fork or dependency-bot pull requests picks
the tier itself. With two pools of the repository, labelled `deps-trusted`
(trusted tier) and `deps-untrusted` (`cache_tier = "untrusted"`, or no
`dep_cache`), and the default lists:

```yaml
runs-on: >-
  ${{
    contains(fromJSON('["push", "schedule", "workflow_dispatch", "merge_group", "pull_request"]'), github.event_name)
    && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)
    && !contains(fromJSON('["dependabot[bot]", "renovate[bot]"]'), github.actor)
    && !contains(fromJSON('["dependabot[bot]", "renovate[bot]"]'), github.triggering_actor)
    && 'deps-trusted' || 'deps-untrusted'
  }}
```

The expression mirrors the gate; keep its lists in step with `[dep_cache]`. A
workflow without it keeps working for trusted triggers, and its untrusted ones
fail at the gate, visibly, instead of sharing the trusted cache. Both pools on
one host is a trade-off: a job in the other pool can cause the resource shortage
in which [the gate cannot hold](config-reference.md#dep_cache-dependency-cache-experimental).
Separate them where that risk matters.

**Workflow inputs.** A `setup-*` action cannot tell that its cache directory is
already persistent, and the provider cannot change a workflow. Every workflow
that runs on a `dep_cache` pool needs:

| Action | Required |
|---|---|
| `actions/setup-go` | `cache: false` |
| `actions/cache` | no step whose `path` is inside the dependency cache or names `GOMODCACHE` or `GOCACHE` |
| any step | no `go clean -modcache` or `go clean -cache` |
| `go test` of anything outside the module, such as a database or an API | `-count=1`, or the test can pass as `(cached)` without running ([why](config-reference.md#dep_cache-dependency-cache-experimental)) |

A workflow that misses one of the first two still passes, but downloads the
archive it does not need and may upload the whole persistent cache to GitHub.
The provider cannot see step inputs, so the check is on the result. With a
token that has `actions:read`:

```sh
gh cache list --repo <owner>/<repo>
```

A `setup-go-` key that contains `-undefined-` was written from a self-hosted
runner: `setup-go` embeds `ImageOS` in its key, GitHub-hosted images set it,
and this project's images do not. Jobs of the same repository on GitHub-hosted
runners or other pools write keys with the same prefix legitimately.

### Host GC rounds

With `[host_gc] mode` at its default, `log`, `ListInstances` and
`CreateInstance` do not run the cache collection and the other housekeeping
themselves. They start a detached **round**, at most once per controller every
5 minutes, which runs that housekeeping, probes the disk and records what it
could reclaim. Under `log` a round deletes no cache volume and no image. With
`mode = "act"` (opt-in) it also empties superseded cache volumes and removes
retired provider images once their graces pass; read
[what to do before turning it on](hosts.md#host-gc-rounds) first.

A round needs an init process where the provider runs. Without one, or with
`mode = "off"`, the calls run the cache collection themselves, throttled to once
per 5 minutes by a `garm-cachegc-stamp-*` container.

Rounds leave never-started containers and small volumes behind, all labelled
with the controller ID:

| Name | Holds |
|---|---|
| `garm-hostgc-*` container | the claim on one 5 minute window, so that only one round runs in it |
| `garm-gcresult-*` container | the newest round's summary and its notices of the last 7 days, which `garm-provider-docker host-gc status` prints |
| `garm-gcprobe-*` container, `garm-gc-probe-*` volume | the disk probe's result, and an empty volume it uses to compare filesystems |
| `garm-gcprot-*` containers | the images and cache identities that each provider entry's current config can select, which cleanup must spare |
| `garm-gcrecord-*` volumes | empty volumes whose creation time records when a volume or image was first seen as superseded or retired |

Removing them loses only that history; the next round writes the ones it needs
again. Under `act` there are also `garm-reclaim-*` containers. Each marks a cache
volume that is being emptied or was a short time ago, and stops a create from
using it half empty. Leave them alone; the provider removes them itself. See
[hosts](hosts.md#host-gc-rounds) for running rounds from a timer and
[ADR-007](adr/ADR-007-host-cleanup.md).

## Credentials

The instance token stays with the provider and never enters the container. The
provider uses it to fetch `.runner`, `.credentials` and `.credentials_rsaparams`,
which reach the runner only through a memory-backed `tmpfs` at `/run/garm`,
streamed in with `docker exec` after the container is created. They are never in
the environment or in the container's writable layer.

This keeps the credentials off the disk, not away from the job. Job code can read
these three files, because the runner needs them and the job runs as the same
user. They identify one single-job runner and nothing else. Without JIT, the
registration token is deleted before the job starts.

There are two exceptions to keeping credentials in memory:

- **Without JIT** (pools with `disable_jit_config`) the provider delivers a
  registration token the same way, and the entrypoint deletes it as soon as it has
  read it. The runner's own registration then writes the three credential files to
  the container's writable layer, which is on the host's disk, and the entrypoint
  moves them to the `tmpfs` right after. If the container is killed in between,
  they stay there until the container is removed.
- **Swap.** The kernel can swap `tmpfs` pages out to disk. On a host with swap,
  encrypt it or turn it off.

See [ADR-002](adr/ADR-002-runner-image-and-jit-delivery.md).

## IPv4-only localhost

The runner is created with IPv6 disabled in its network namespace, so `localhost`
is only `127.0.0.1`. GitHub-hosted runners also map it to `::1`. Without this,
Docker Engine 26 and later can keep `::1 localhost` on a network without IPv6,
and a server bound to `::1` is refused by clients such as Node that skip it. If the daemon cannot
apply the sysctl, the provider logs a warning and recreates the runner once
without it. Jobs that bind or dial `::1` explicitly do not work.

## extra_specs

Pool `extra_specs` are checked against a published JSON Schema with
`additionalProperties: false`. `dind_mode` and the memory and CPU limits are
limited by operator ceilings and rejected, not clamped, above them. `extra_env`
needs an operator allowlist (empty by default), and reserved names are rejected
even if allowlisted. No field can set a raw image, `docker_host` or `privileged`.
GARM's own `runner_install_template`, which GARM v0.2.x injects, is accepted and
ignored. See [ADR-005](adr/ADR-005-config-and-extra-specs-schema.md).

Print the schemas with:

```sh
GARM_INTERFACE_VERSION=v0.1.1 GARM_COMMAND=GetConfigJSONSchema \
  GARM_CONTROLLER_ID=x GARM_PROVIDER_CONFIG_FILE=/path/config.toml \
  ./garm-provider-docker

GARM_INTERFACE_VERSION=v0.1.1 GARM_COMMAND=GetExtraSpecsJSONSchema \
  GARM_CONTROLLER_ID=x GARM_PROVIDER_CONFIG_FILE=/path/config.toml \
  ./garm-provider-docker
```

## Interface versions

One binary serves both GARM interface versions. `GARM_INTERFACE_VERSION=v0.1.1`
adds `GetSupportedInterfaceVersions`, `GetConfigJSONSchema`,
`GetExtraSpecsJSONSchema` and `ValidatePoolInfo`. Without it, or with `v0.1.0`,
only the original eight lifecycle methods are available. Under v0.1.1, GARM sends
scale-set delete, get, start and stop calls without a pool ID, and the provider
accepts that.

Use `v0.1.0` on GARM v0.2.1 and earlier. GARM v0.2.1's v0.1.1 wrapper reports every
successful `ListInstances` as an error, which breaks reconciliation
([cloudbase/garm#878](https://github.com/cloudbase/garm/pull/878), fixed in GARM
v0.2.2). Nothing is lost,
because GARM v0.2.1 never calls the v0.1.1-only commands.

## Runner status

After delivering credentials, the provider reports the runner `installing` to
GARM's instance callback, then `idle` once the runner logs `Listening for Jobs`,
waiting 90 seconds by default. The provider process makes the call, so the runner
container never sees the instance token. If the runner exits before it is `idle`,
the provider sends GARM the exit code and the runner's last output as a message;
`garm-cli runner show` prints it until GARM removes the runner, a few minutes
later. GARM accepts no report after `idle`, so a later exit is only in the
provider's log.

GARM v0.2.1 scale sets need this: they move a runner to `active` only from `idle`,
so a runner left at `pending` stalls the scale set when it picks up a job. Upstream
[cloudbase/garm#817](https://github.com/cloudbase/garm/pull/817), in GARM v0.2.2,
removes the restriction. Reporting narrows the stall to a brief retry if a job is assigned
before `idle` is posted. The stall returns if `idle` is not posted: on a timeout,
with reporting disabled, after a failed callback or watcher, or if GARM restarts
during the wait. See
[`[status_report]`](config-reference.md#status_report-runner-status-reported-to-garm).
