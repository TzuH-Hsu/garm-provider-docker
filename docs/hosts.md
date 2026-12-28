# Host requirements

The provider needs a Linux host running Docker Engine, on amd64 or arm64. Both
have passed the live gate, but arm64 is not run for every release. The recorded
arm64 run used Docker Desktop on a Mac, not an arm64 server or single-board
computer. See the README's
[verification status](../README.md#verification-status).

A pool's `arch` must match the host's architecture. The provider does not run
images under emulation, so it rejects a pool whose `arch` differs from the
daemon's. Serve each architecture from its own host and provider entry.

## Docker daemon

Never let the daemon listen on TCP (`dockerd -H tcp://...`, or `hosts` in
`daemon.json`). A TCP-exposed socket bypasses every containment this project
offers. The provider has no TLS client settings, so point `docker_host` at the
local Unix socket ([config reference](config-reference.md#provider-config-toml)).

**Socket access is root access.** The user GARM runs as must be able to open
the Docker socket, usually through the `docker` group. Anyone who can use the
socket can start a privileged container that mounts the host's root
filesystem, so membership in that group is equivalent to root on the host
(see Docker's [post-installation steps](https://docs.docker.com/engine/install/linux-postinstall/)
and [Docker security](https://docs.docker.com/engine/security/)).
Give it only to GARM's service user, and treat that user, and anyone who can
act as it, as a host administrator.

**Engine versions.** The [recorded live gate runs](live-gate-runs.md) used
Docker Engine 29.x (29.9.0 to 29.10.2). Earlier Engine releases have not been
tested. The provider's Docker client negotiates the API version with the daemon
when it connects, so a daemon whose API is older than the client's is spoken to
at the daemon's version.

**Rootless Docker and `userns-remap`.** The provider has not been tested with a
[rootless](https://docs.docker.com/engine/security/rootless/) host daemon or one
that uses [`userns-remap`](https://docs.docker.com/engine/security/userns-remap/).
Expect `privileged-sidecar` to fail with `userns-remap`: Docker refuses
privileged containers there unless they use the host's user namespace, and the
provider does not set that.

**cgroups.** The `teardown: DinD sidecar IO` log line
([dind-image-pulls.md](dind-image-pulls.md#measuring-what-a-job-writes-the-teardown-log-line))
reads the sidecar's cgroup v2 `io.stat`. On a host without cgroup v2, or where
that file cannot be read, it falls back to a sample from Docker's stats
endpoint and logs `written_source=stats` with an `io_stat_error`.

## Network capacity

Each allocation, in every mode, takes one network from the daemon's
`default-address-pools`. Size the pools for the number of concurrent jobs you
expect. Exhausting them is a host-level limit, independent of runner and DinD
resource limits.

## Memory limits and swap

`runner_memory` and `dind_memory` limit RAM. The provider sets no separate swap
limit, so on a host with swap Docker lets the container use as much swap as its
memory limit, on top of that limit
([Docker's resource constraints](https://docs.docker.com/engine/containers/resource_constraints/)).
With `runner_memory = "8GiB"` a runner can use 8 GiB of RAM and another 8 GiB of
swap. A container without a memory limit has no swap limit either.

Count the swap when you size a host, or turn swap off there. Turning it off also
keeps [runner credentials](how-it-works.md#credentials) from being swapped to disk.

## Traffic from jobs to the host

A job can connect to every service on the Docker host that listens on all
interfaces, such as SSH, GARM's API, a metrics exporter or a registry mirror. It
uses the gateway address of its job network, which is an address of the host.

`[network].internal = true` does not change this. It leaves the job network
without a route to other networks, and nothing more. Whatever it is set to,
never let the Docker daemon listen on TCP: a job that reaches such a daemon has
root on the host.

To keep jobs away from a host service, bind the service to loopback, or add a
host firewall rule for traffic from the job networks. That traffic passes the
host's `INPUT` chain. Docker's `DOCKER-USER` chain sees only forwarded traffic,
so a rule there does not stop it. With iptables, this rule refuses new
connections to the host from every user-defined bridge network, Compose
networks included, unless you gave a bridge its own name:

```sh
iptables -I INPUT -i 'br-+' -m conntrack --ctstate NEW -j DROP
```

Accept the ports that jobs need, such as a registry mirror on this host, in a
rule before it, and save both rules so that they survive a reboot. A firewall
rule does not contain a `privileged-sidecar` job, which can get root on the host
anyway ([ADR-001](adr/ADR-001-dind-strategy.md)).

**A runner needs GitHub.** With `internal = true` it can therefore only work
through something it can reach on the host, such as a proxy. This follows from
the design and has not been tested with a real runner. In a test with a plain
container on an internal network, an HTTPS request to GitHub's API did pass
through a proxy at the gateway address. That address can differ for every job,
and the provider does not pass it to the runner.

## Storage filesystem

- **DinD storage driver:** autodetection inside a container can be unreliable when
  the host filesystem is btrfs or overlay-on-overlay. Set `storage_driver`
  explicitly. `overlay2` is the default, and `vfs` is slower but more compatible.
- **`pnpm install`:** the pnpm store and workspace are separate volumes. On XFS
  with reflink, or btrfs with kernel 5.18 or newer, installs are cheap. On others,
  every install copies the whole `node_modules` tree. See
  [package store installs](package-store-installs.md).
- **Limited storage:** by default the provider reclaims no cache volume and no
  image, so plan to do it by hand ([How it works](how-it-works.md#caches)) or
  turn on [`[host_gc] mode = "act"`](#host-gc-rounds), which empties superseded
  cache volumes and removes retired provider images. Host GC rounds run as a
  detached process, so when GARM runs in a container, start it with an init
  (`docker run --init`, or `init: true` in Compose), as [install](install.md)
  already advises for status reporting. Without one the provider still works,
  but no round can run.

## Disk space and the build cache

The provider never runs builds on the host daemon: jobs have no host socket, and
DinD builds live in the sidecar's own data root. Host build cache comes from
builds an operator runs on the host, and the daemon deletes it with its own
builder GC, which is on by default. When none of the limits below is set, the
daemon infers them from the disk: the cache may grow to 80% of it, and is
trimmed earlier only when less than 20% of the disk is free. On a CI host that
leaves too little room for job workspaces, DinD data roots and caches.

Set all three limits in `/etc/docker/daemon.json`, then restart the daemon.
Setting any one of them turns the inferred values off for all three. The values
are byte sizes with binary units: the daemon reads `20GB` as 20 GiB, and
percentages are not accepted. A starting point for a host with a 200 GB data disk:

```json
{
  "builder": {
    "gc": {
      "enabled": true,
      "defaultReservedSpace": "5GB",
      "defaultMaxUsedSpace": "20GB",
      "defaultMinFreeSpace": "45GB"
    }
  }
}
```

- `defaultMaxUsedSpace`: about 10% of the disk, or the size of the builds you
  want to stay warm, whichever is larger.
- `defaultMinFreeSpace`: above the free space you want for jobs, so the daemon
  trims its build cache before jobs run short. Keep it above any disk-pressure
  threshold you alert on: on this 200 GB example, `45GB` (45 GiB) sits above a
  soft threshold of 20% of the disk (about 37 GiB) with room for a job's
  workspace.
- `defaultReservedSpace`: the cache the daemon keeps even when the other limits
  are exceeded. A few GB is enough.

Check the build cache's size with `docker system df` and trim it by hand with
`docker builder prune`. See Docker's
[build garbage collection](https://docs.docker.com/build/cache/garbage-collection/).

## DinD image cache slots

The DinD image cache is off by default. With it on, each opted-in pool keeps up
to `slots_per_pool` slot volumes, named `garm-dind-slot-<repository key>-<pool
key>-<index>`, for every combination of repository, pool, storage driver and
DinD mode. They are ordinary named volumes of the host daemon, so they live
under its data root (`/var/lib/docker/volumes` by default) and share that
filesystem with every other image, container and volume on the host. See the
[config reference](config-reference.md#dind_cache-dind-image-cache) for the
keys.

- **Budget per pool:** `slots_per_pool` × `max_size_gib`, plus what one job
  writes. `max_size_gib` is checked only when a job leases the slot, after the
  scrub; a running job can grow its slot past it, and the previous job's
  containers and volumes stay on disk until the next lease scrubs them or the
  idle wipe empties the slot. Allocations that fall back to a per-job data
  root use the usual `dind-state` volumes on top of this.
- **Low free space:** when the filesystem holding the slot has less than
  `min_free_gib` free at a lease, the scrub wipes the leased slot and the
  provider also wipes the largest idle slot of the controller. Large deletes
  are serialised host-wide, so at most one runs at a time.
- **Idle and abandoned slots:** a slot not leased for `max_idle_days` is
  emptied by a GC round that runs at most every 6 hours. A new pool ID, storage
  driver or DinD mode starts a new slot, and the old one is emptied the same
  way. An engine `major.minor` update wipes each slot once at its next lease.
- **Removal is manual:** the provider never removes a slot volume. List them
  with `docker volume ls --filter label=garm.docker/cache-kind=dind-state` and
  remove unused ones with `docker volume rm`; a slot leased by a running job is
  in use and cannot be removed. The trust check's never-started
  `garm-dind-untrusted-*` and `garm-dind-trusted-*` containers are not
  removed with a slot; removing them at any time only makes the next lease of
  their slot wipe it.

## Sysbox

`sysbox-runc` needs Sysbox installed on the host. Where it cannot be installed,
`privileged-sidecar` is the only DinD option, so that host accepts its risk. See
[ADR-001](adr/ADR-001-dind-strategy.md).

## Host GC rounds

With `[host_gc].mode` at its default, `log`, the provider measures the host's
space and reports what it could reclaim in a detached **round**, at most once per
controller every 5 minutes. Under `log` a round deletes no cache volume and no
image. Apart from its own bookkeeping containers, it removes only what the
housekeeping that `ListInstances` and `CreateInstance` used to run themselves
removed. With `mode = "act"` (opt-in) it also empties superseded cache volumes
and removes retired provider images once their graces pass. See
[`[host_gc]`](config-reference.md#host_gc-host-space-management) for the keys and
the fields of a round's result.

- **Init.** Rounds started from provider calls need a PID 1 that reaps orphans
  where the provider runs. When GARM runs in a container, start it with an init
  (`docker run --init`, or `init: true` in Compose). Without one, calls keep the
  housekeeping inline as before and the host gets no disk probe; the newest
  result container then carries the `no_reaper` notice.
- **A log file.** Set `[logging] file`. Without it a round's lines are lost and
  only its summary on the result container remains.
- **Reading the result.** `garm-provider-docker host-gc status --config
  /etc/garm/garm-provider-docker.toml` prints the newest result of each
  controller on the daemon: the round's summary fields and its notices of the
  last 7 days. It only reads.

Before turning on `act`:

- **Watch a few `log` rounds first**, over at least one runner image upgrade:
  `eligible` and `images_eligible` are what `act` would delete.
- **Upgrade every provider entry of the controller first**, and set each to
  `log` or `act`. Providers up to v0.2.17 do not check for a wipe in progress,
  and the caches of an entry with `mode = "off"` look superseded to the others.
  If the config changed while `mode` was `off`, drop the old records too. See
  [Requirements of `act`](config-reference.md#what-act-deletes).
- **Keep each pool's `runner_bootstrap_timeout` at most 20 minutes.** The wipe
  protocol assumes a create pins its caches within 20 minutes of its start; a
  slower create fails closed and GARM retries it. The limit applies to every
  create, also with host GC and the cache off. GARM does not pass the value
  to providers, so the provider cannot check it.
- **Runner image tools.** The wipe helper runs from the runner image and needs
  `sh`, `timeout`, `mv`, `rm`, `mkdir` and, for externals volumes, `flock`. The
  provider's runner images have them; a custom image without them gets no wipes
  (`wipe_skipped` counts `lock_busy`).
- **Leaving `act`.** Switch to `log` or `off`. A `log` round releases the
  tombstones a wipe left; with `off`, or with no rounds at all, a tombstone
  stops blocking creates of its volume 30.5 minutes after its creation, and the
  next create removes it.
- **`hard_pressure_action = "refuse"`** stops new runners while the disk stays
  under hard pressure after a round tried to reclaim; it needs `act` and the
  probe. The refused create's reason is in GARM's log. If rounds stop running,
  creates go through again after 34 minutes. See
  [`[host_gc]`](config-reference.md#host_gc-host-space-management).

### Running rounds from a timer (optional)

Rounds start from `ListInstances` and `CreateInstance` calls, so a host that
sees few calls, such as an idle host with pools only, gets few rounds, and a
host where GARM has no init gets none. `garm-provider-docker host-gc run` runs
one round in the foreground through the same code as a call-started round. It
claims the same 5 minute window first, so it never adds a second round to a
window that a call already started; it then prints that it skipped and exits 0.
Calls keep starting rounds as before; a timer only fills the gaps, the way host
cleanup such as `docker system prune` is commonly run from a timer.

`host-gc run` takes:

- `--config`: the provider config file of the GARM provider entry (default:
  `$GARM_PROVIDER_CONFIG_FILE`). Use the same file GARM uses, so the round
  publishes that entry's protection record and logs to its `[logging]` file.
- `--controller`: the GARM controller ID (default: `$GARM_CONTROLLER_ID`).
  `garm-cli controller show` prints it, and every container the provider created
  carries it in a label:
  `docker ps -a --filter label=garm.docker/managed=true --format '{{.Label "garm.docker/controller-id"}}' | sort -u`.

Run it as the user GARM runs the provider as, with access to the Docker socket
in `docker_host` and to the `[logging]` file. It exits 0 when the round ran, was
skipped because another process owns the window, or `mode` is `off`; 2 on a
usage or config error; 3 when the daemon cannot be reached, has no space left
for the round's claim
([what to do](troubleshooting.md#the-disk-is-full-and-host-gc-cannot-run)), or
the round fails; 4 when the round ran past its 12 minute deadline.

A systemd service and timer, every 15 minutes (the default probe interval):

```ini
# /etc/systemd/system/garm-host-gc.service
[Unit]
Description=garm-provider-docker host GC round
Wants=docker.service
After=docker.service

[Service]
Type=oneshot
User=garm
ExecStart=/opt/garm/providers.d/garm-provider-docker host-gc run \
  --config /etc/garm/garm-provider-docker.toml --controller <controller-id>
# A round stops itself after 12 minutes.
TimeoutStartSec=13min
```

```ini
# /etc/systemd/system/garm-host-gc.timer
[Unit]
Description=Run a garm-provider-docker host GC round every 15 minutes

[Timer]
OnBootSec=5min
OnUnitActiveSec=15min
RandomizedDelaySec=1min

[Install]
WantedBy=timers.target
```

```sh
systemctl daemon-reload
systemctl enable --now garm-host-gc.timer
```

When GARM runs in a container, run the binary inside it, so that the config
path and the socket are the ones GARM uses (`garm` is the container's name):

```ini
ExecStart=/usr/bin/docker exec garm /opt/garm/providers.d/garm-provider-docker host-gc run \
  --config /etc/garm/garm-provider-docker.toml --controller <controller-id>
```

The same as a cron entry, in `/etc/cron.d/garm-host-gc`:

```text
*/15 * * * * garm /opt/garm/providers.d/garm-provider-docker host-gc run --config /etc/garm/garm-provider-docker.toml --controller <controller-id> >/dev/null 2>&1
```

The round's lines go to the `[logging]` file; on stdout it prints one line
saying whether it ran or skipped.
