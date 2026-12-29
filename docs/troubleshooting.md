# Troubleshooting

Each entry gives the symptom, the cause and the fix. Quoted messages are the
provider's own log lines and errors, or Docker's, as they appear in GARM's log
or the provider's `[logging]` file. Start with [where the logs are](#where-the-logs-are):
GARM keeps a provider's output only when a call fails.

If a job runs here but a step fails that works on a GitHub-hosted runner, see
[Differences from GitHub-hosted runners](github-hosted-differences.md).

For the live gate's own failures, see the troubleshooting table in
[`live-gate.md`](live-gate.md#troubleshooting).

<!-- TOC -->
- [Where the logs are](#where-the-logs-are)
- [Every call fails: Docker socket permission](#every-call-fails-docker-socket-permission)
- [Every call fails: image not pinned by digest](#every-call-fails-image-not-pinned-by-digest)
- [Every call fails: another config error](#every-call-fails-another-config-error)
- [Creates fail: `metadata-url` uses cleartext http](#creates-fail-metadata-url-uses-cleartext-http)
- [Creates fail: no free network address pool](#creates-fail-no-free-network-address-pool)
- [Creates fail: `extra_specs` rejected](#creates-fail-extra_specs-rejected)
- [Creates fail: range of CPUs](#creates-fail-range-of-cpus)
- [Creates fail: `sysbox-runc` runtime missing](#creates-fail-sysbox-runc-runtime-missing)
- [DinD jobs fail: the sidecar's daemon never comes up](#dind-jobs-fail-the-sidecars-daemon-never-comes-up)
- [A job stays queued](#a-job-stays-queued)
- [A runner stays `pending` or `installing` in GARM](#a-runner-stays-pending-or-installing-in-garm)
- [GARM in a container: slow creates, or zombie processes](#garm-in-a-container-slow-creates-or-zombie-processes)
- [The disk fills up](#the-disk-fills-up)
- [The disk is full and host GC cannot run](#the-disk-is-full-and-host-gc-cannot-run)
<!-- /TOC -->

## Where the logs are

| Source | What it holds | How to read it |
|---|---|---|
| GARM's log | The provider's stderr, but only for a call that failed | `journalctl -u garm` for a systemd service, `docker logs <garm container>` for a container |
| The provider's `[logging]` file | Every line of every call, and the detached status watcher's warnings | Set `[logging] file` ([reference](config-reference.md#logging-persistent-log-file)). Without it, the lines of successful calls are lost |
| GARM's instance events | The status the provider reported, with the watcher's reason when it gave up | `garm-cli runner show <runner name>` |
| The runner container | The image entrypoint's `[entrypoint]` lines and the runner's own output | `docker logs <runner name>`; the container name is the runner name in lower case |
| The DinD sidecar | The sidecar's `dockerd` | `docker logs <runner name>-dind` |

The provider logs `key=value` lines through Go's `slog`, at the level set by
`[logging] level` (`debug`, `info`, `warn` or `warning`, `error`; default
`info`). See [`[logging]`](config-reference.md#logging-persistent-log-file).
`GARM_PROVIDER_DOCKER_LOG_LEVEL` overrides it when you run the binary yourself
or through a wrapper script, because GARM never passes a variable whose name
starts with `GARM` to a provider.

A runner that exits before GARM deletes it is logged once with its last 20
lines of output: `orphan sweep: runner exited on its own`, or
`teardown: runner was not running at delete` when GARM gets there first. Both
lines are described under [`[logging]`](config-reference.md#logging-persistent-log-file).
This is usually the quickest way to see why a runner died.

## Every call fails: Docker socket permission

**Symptom.** GARM's log shows provider failures that contain
`permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock`.
No runner is created and `ListInstances` fails too.

**Cause.** The user GARM runs as cannot open the socket named by
`docker_host`. When GARM runs in a container, the socket is not mounted, or the
container's user is not in a group that owns it.

**Fix.** Give GARM's user access to the socket, usually by adding it to the
`docker` group, and restart GARM so the new group applies. In a container,
mount `/var/run/docker.sock` and add the socket's group
(`--group-add "$(stat -c %g /var/run/docker.sock)"`). Either way, GARM's user is
then root-equivalent on the host ([host requirements](hosts.md#docker-daemon)).
`Cannot connect to the Docker daemon at ...` instead means nothing listens at
that address: check that the daemon runs and that `docker_host` is right.

## Every call fails: image not pinned by digest

**Symptom.** Every call fails with `failed to load provider config` and an
error such as
`runner_image "ghcr.io/tzuh-hsu/garm-runner-resolute:latest" must be pinned by digest (name@sha256:<64-hex>); set the corresponding allow_unpinned_*_image flag to override in development`.

**Cause.** `runner_image`, `dind_image` and every `[flavors.*].runner_image`
must be `name@sha256:<64 hex digits>`. A tag such as `:latest` is rejected when
the config loads, so the provider refuses every command.

**Fix.** Look up the digest and pin it
([Pinning images](install.md#pinning-images)):

```sh
docker buildx imagetools inspect ghcr.io/tzuh-hsu/garm-runner-resolute:<tag> \
  --format '{{.Manifest.Digest}}'
```

`allow_unpinned_runner_image` and `allow_unpinned_dind_image` turn the check
off, for development only.

## Every call fails: another config error

**Symptom.** Every call fails with `failed to load provider config` and a
message naming a key, for example
`dind_mode "privileged-sidecar" is not in allowed_dind_modes [none]` or
`dind_image is required when dind_mode is "privileged-sidecar"`.

**Cause.** The config file does not validate. Every GARM call loads it, so one
bad value stops them all.

**Fix.** Correct the key the message names. You can test a config without
GARM with the [version check](install.md#check-the-installed-version), which
loads and validates it as a GARM call does. The loader ignores keys it does
not know, so a misspelled key is not an error: it keeps its default, and the
version check and every `CreateInstance` log
`the provider config has keys this version does not know` with their names.
Compare your file with [`examples/config.full.toml`](../examples/config.full.toml).

## Creates fail: `metadata-url` uses cleartext http

**Symptom.** `CreateInstance` fails with
`metadata-url "http://garm.example.com/api/v1/metadata" uses cleartext http to a non-loopback host; https is required to protect the instance token`.

**Cause.** The provider fetches the runner's credentials from GARM with a
bearer token, and sends that token only over `https`, or over `http` to a
loopback address. `garm-cli init --url http://...`, as in GARM's quickstarts,
sets `http` URLs. The callback URL, used to report runner status, has the same
rule.

**Fix.** Serve GARM over `https`. If this is the controller's only provider,
loopback URLs work too, because the provider runs where GARM runs and the
runner containers never call GARM. Use the port of GARM's `[apiserver]`. When
GARM runs in a container, that is the port inside the container, not the one
published on the host:

```sh
garm-cli controller update \
  --metadata-url http://127.0.0.1:<port>/api/v1/metadata \
  --callback-url http://127.0.0.1:<port>/api/v1/callbacks
```

These URLs apply to the whole controller. Do not point them at loopback when
it also has providers whose runners call GARM themselves, such as VM-based
ones. Check the result with `garm-cli controller show`.

## Creates fail: no free network address pool

**Symptom.** `CreateInstance` fails with
`failed to create job network for "<runner name>": ...`, and Docker's part of
the message says it has no free subnet, such as
`all predefined address pools have been fully subnetted` (the wording comes
from Docker and can differ between Engine versions).

**Cause.** Every job gets its own bridge network, carved from the daemon's
`default-address-pools`. With more concurrent jobs, or more leftover networks,
than the pools have subnets, the daemon cannot create another one.

**Fix.** Look for leftover networks:
`docker network ls --filter label=garm.docker/managed=true`. A network whose
runner is gone is removed by a later orphan sweep, which `ListInstances` and
`CreateInstance` run, once it is old enough. If the pools are simply too small
for your `max-runners`, give the daemon more and smaller subnets in
`/etc/docker/daemon.json` and restart it, for example:

```json
{
  "default-address-pools": [
    { "base": "10.200.0.0/16", "size": 24 }
  ]
}
```

That range yields 256 `/24` networks. Pick a range that does not overlap your
LAN or VPN. See [Network capacity](hosts.md#network-capacity).

## Creates fail: `extra_specs` rejected

**Symptom.** `CreateInstance` fails with
`invalid extra_specs for "<runner name>": ...`, followed by the reason, for
example:

- `extra_specs failed schema validation: ...`: an unknown key or a value of
  the wrong form.
- `extra_specs.flavor "large" is not a configured flavor (define [flavors.large] in the provider config)`
- `extra_specs.dind_mode rejected: dind_mode "privileged-sidecar" is not within allowed_dind_modes [none]`
- `extra_specs.runner_memory "64GiB" (... bytes) exceeds the configured ceiling of ... bytes; ...`
- `extra_specs.extra_env key "MY_FLAG" is not on the operator's allowlist ([extra_specs].allowed_env); ...`

A DinD mode on a host with no `dind_image` fails with
`instance "<runner name>" requests dind_mode "privileged-sidecar" but no dind_image is configured: ...`.

**Cause.** A pool's `extra_specs` may only choose within what the provider
config allows ([config reference](config-reference.md#extra_specs-allowlist-what-a-pool-admin-may-set)).
Nothing is created: the check runs before any Docker call.

**Fix.** Change the pool's `extra_specs`, or widen the provider config
(`allowed_dind_modes`, a `[flavors.*]` entry, the `[resources]` ceilings,
`[extra_specs].allowed_env`). Hard-reserved environment names are rejected
even when allowlisted. Check a pool's `extra_specs` before you apply it with
the `ValidatePoolInfo` command shown in
[Emitting the schemas](config-reference.md#emitting-the-schemas-from-the-binary-v011).
It does not report a missing `dind_image`; only `CreateInstance` does.

## Creates fail: range of CPUs

**Symptom.** Every create of a pool fails with
`range of CPUs is from 0.01 to 8.00, as there are only 8 CPUs available`, after
`failed to create container for "<runner name>"` or
`failed to create DinD sidecar for "<runner name>"`.

**Cause.** The pool's `runner_cpus` (the first message) or `dind_cpus` (the
second) is higher than the Docker host's CPU count, for example after the config
moved to a smaller host.

**Fix.** Lower the value in `[resources]`, the pool's `[flavors.<name>]` entry or
its `extra_specs`. `docker info --format '{{.NCPU}}'` prints the host's count. The
failed create is rolled back. See
[CPU limits](config-reference.md#cpu-limits).

## Creates fail: `sysbox-runc` runtime missing

**Symptom.** A `sysbox-runc` pool fails with
`dind_mode=sysbox-runc requires the "sysbox-runc" runtime to be registered on the Docker daemon; it is not available: ...`.

**Cause.** Sysbox is not installed, or its runtime is not registered with
Docker on this host.

**Fix.** Install Sysbox and confirm that `docker info` lists the
`sysbox-runc` runtime, or use another DinD mode ([Sysbox](hosts.md#sysbox)).

## DinD jobs fail: the sidecar's daemon never comes up

**Symptom.** The runner of a DinD job exits before it takes the job, and its
output (`docker logs <runner name>`, or `log_tail` in the exit report) ends
with `[entrypoint] ERROR: timed out waiting for Docker daemon readiness at ...`.

**Cause.** The runner image's entrypoint waits up to 120 seconds for the
sidecar's `dockerd`, and it did not answer in time. The sidecar's own log says
why. Common reasons:

- `dockerd` refused to start because a custom `dind_image` sets
  `registry-mirrors` or `insecure-registries` in its `daemon.json` as well as
  the provider's flags ("the following directives are specified both as a flag
  and in the configuration file").
- The storage driver does not work on the host's filesystem.
- The host is overloaded and `dockerd` starts slowly.

**Fix.** Read `docker logs <runner name>-dind` while the allocation still
exists. Keep registry settings in one place
([registry mirrors](config-reference.md#registry-mirrors-for-the-sidecar)), and
set `storage_driver` explicitly (`vfs` is slower but more compatible; see
[storage filesystem](hosts.md#storage-filesystem)). The 120-second wait
(`WAIT_FOR_DOCKER_SECONDS`) is a reserved name, so `extra_specs` cannot change
it.

## A job stays queued

**Symptom.** GitHub shows the job as queued, and no runner picks it up.

**Fix.** Find out how far the job got. `garm-cli scaleset list` prints the scale
set's ID.

1. **Is the scale set right?** `garm-cli scaleset show <id>` must show it enabled,
   with this provider, the job's repository or its organization or enterprise, and
   a `Max Runners` above the number of jobs already running. The workflow's
   `runs-on` must be the scale set's name, or labels it was created with
   (`Labels` in the output).
2. **Did GARM get the job?** `garm-cli scaleset job list <id>` (GARM v0.2.2 and
   later) lists queued and running jobs. If the job is missing, the problem is
   between GitHub and GARM: check `runs-on` again, whether the runner group allows
   the repository, and GARM's log for GitHub errors.
3. **Was a runner created?** `garm-cli runner list <id>` lists the scale set's
   runners. If there is none, or they come and go, creates are failing: look for
   the error in [GARM's log](#where-the-logs-are) and find it in the entries above.
   The first create on a host also pulls the runner image, 1.0 to 1.2 GB,
   unless you pulled it before.
4. **Is the runner stuck?** `garm-cli runner show <runner name>` prints its status
   and the provider's messages. See
   [the next entry](#a-runner-stays-pending-or-installing-in-garm).

GitHub also stops assigning jobs to a runner version that is too old
([Pinning images](install.md#pinning-images)).

On GARM v0.2.1, a scale set can stall on a runner left at `pending` or
`installing`. GARM v0.2.2 fixes this; see
[Runner status](how-it-works.md#runner-status).

For a pool, use `garm-cli pool show <id>` and `garm-cli runner list <id>`. The
pool's tags must match `runs-on`, and GARM learns of the job only through a
[webhook](install.md#pools).

## A runner stays `pending` or `installing` in GARM

The provider reports `installing` after it delivers the credentials and `idle`
once the runner logs `Listening for Jobs`
([`[status_report]`](config-reference.md#status_report-runner-status-reported-to-garm)).
Which status is stuck says where to look.

**Stays `pending` for its whole life.**

- *Non-JIT pools* (`disable_jit_config`): expected. Only JIT runners are
  reported, because GARM has no agent ID for a non-JIT runner. The runner
  still takes jobs.
- `CreateInstance: GARM sent no callback URL; runner status is not reported and GARM keeps the runner pending`:
  check the controller's callback URL (`garm-cli controller show`).
- `CreateInstance: could not start the runner status watcher; the runner stays pending (continuing)`:
  the provider could not start its watcher process. The line carries the
  reason.
- `[status_report] timeout_seconds = 0` turns reporting off.

**Stays `installing`.** The watcher gave up before the runner logged
`Listening for Jobs`. `garm-cli runner show <runner name>` shows its reason,
for example a timeout, or `runner exited with code 1 before it was listening for
jobs` followed by the runner's last output. A runner that exited is gone from
GARM about 2 to 10 minutes later; look for its name in the `[logging]` file
then. Otherwise:

- Read `docker logs <runner name>`: a runner that cannot reach GitHub, or an
  entrypoint that timed out waiting for its credentials or the DinD daemon,
  never gets that far.
- If the runner is only slow to start, raise `timeout_seconds` (up to 600).
- The watcher's own warnings, such as a failed callback, are written only to
  the `[logging]` file.
- If GARM was restarted while the watcher waited, the watcher may have been
  stopped with it.

GARM's `runner_bootstrap_timeout` removes a runner that never comes online.

**Scale sets on GARM v0.2.1 stall** when a job starts while its runner is
still `pending` or `installing`. GARM v0.2.2 removes the stall; see
[Runner status](how-it-works.md#runner-status).

## GARM in a container: slow creates, or zombie processes

**Symptom.** Every `CreateInstance` takes up to `timeout_seconds` longer than
it should, and the log has a warning that starts
`CreateInstance: PID 1 in this PID namespace is not an init process that reaps orphans, ...`.
Or `ps` in GARM's container shows `<defunct>` provider processes.

**Cause.** The status watcher runs as a detached process that PID 1 must reap.
GARM's image starts `/bin/garm` as PID 1, which does not. The provider detects
this from `/proc/1/comm` and runs the watcher inside `CreateInstance` instead,
which is slower but leaves no zombies. Zombies mean that PID 1 has the name of
a known init but does not reap orphans.

**Fix.** Start GARM's container with an init: `docker run --init`, or
`init: true` for the service in Docker Compose
([GARM in a container](install.md#garm-in-a-container)).

## The disk fills up

**Cause.** Cache volumes (toolcache, pnpm store, externals, diagnostic logs)
are never deleted automatically, and with the default `[host_gc] mode = "log"`
they are not emptied either. A new `generation` or `pnpm_major` starts new
toolcache or pnpm store volumes beside the old ones, and every new runner
image gets its own externals volume. Images pulled on the host
and the daemon's build cache also grow.

**Fix.** See [How it works: caches](how-it-works.md#caches) for reclaiming
cache volumes by hand, [`[host_gc] mode = "act"`](hosts.md#host-gc-rounds) for
emptying superseded ones and removing retired provider images automatically, and
[Disk space and the build cache](hosts.md#disk-space-and-the-build-cache) for
the daemon's own limits. `docker system df -v` shows what uses the space.

## The disk is full and host GC cannot run

**Symptom.** Creates fail with `no space left on device`, and the provider logs
`host GC cannot run: Docker has no space left to create the container that
claims a round`. `host-gc run` prints the same and exits 3, and `host-gc status`
keeps showing a result from before the disk filled.

**Cause.** A host GC round starts by creating a small container, its claim, so
that two processes never run a round at once. With no space left for that
container no round runs, so even `mode = "act"` frees nothing until there is
some space again.

**Fix.** Free the first space by hand. A few MB are enough for a round to start;
free more if jobs are to run.

1. See what is full: `docker info --format '{{.DockerRootDir}}'` prints Docker's
   data directory. With the containerd image store, images and container layers
   are in containerd's directory instead, `/var/lib/containerd` by default. Run
   `df -h` and `df -i` on both; a filesystem with no inodes left gives the same
   error.
2. If something outside Docker on that filesystem can go, such as downloads or
   old files of your own, start there.
3. Remove a cache volume of this provider. List them, then remove one by its
   exact name:

   ```sh
   docker volume ls --filter label=garm.docker/managed=true --filter label=garm.docker/cache=true
   docker volume rm <volume>
   ```

   Docker refuses a volume that a container uses. The next job that needs a
   removed cache fills it again; only a `garm-cache-diag-logs-*` volume holds
   something that does not come back, the logs of past runners. Remove only
   names that this list prints: other volumes on the host may hold data that
   exists nowhere else.
4. Or remove an image that you know nothing needs: `docker image ls` lists them
   and `docker image rm <image>` removes one. Leave out `--force`: without it
   Docker refuses an image that a container uses. The next job that needs a
   removed image pulls it again. With the classic `overlay2` store this fails
   with the same error while no space at all is left, so do one of the steps
   above first.

Then start a round, or wait for the next provider call to start one:
`garm-provider-docker host-gc run --config <file> --controller <id>`
([hosts](hosts.md#running-rounds-from-a-timer-optional) says where to find the
ID). With `mode = "act"` it reclaims what is eligible; with `log` it only
reports. To keep the disk from filling again, see
[The disk fills up](#the-disk-fills-up).
