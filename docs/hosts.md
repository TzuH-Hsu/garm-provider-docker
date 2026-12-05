# Host requirements

The provider needs a Linux host running Docker Engine. Only amd64 has been tested
end to end. See the README's
[verification status](../README.md#verification-status).

## Docker daemon

Never let the daemon listen on TCP (`dockerd -H tcp://...`, or `hosts` in
`daemon.json`). A TCP-exposed socket bypasses every containment this project
offers.

## Network capacity

Each allocation, in every mode, takes one network from the daemon's
`default-address-pools`. Size the pools for the number of concurrent jobs you
expect. Exhausting them is a host-level limit, independent of runner and DinD
resource limits.

## Storage filesystem

- **DinD storage driver:** autodetection inside a container can be unreliable when
  the host filesystem is btrfs or overlay-on-overlay. Set `storage_driver`
  explicitly. `overlay2` is the default, and `vfs` is slower but more compatible.
- **`pnpm install`:** the pnpm store and workspace are separate volumes. On XFS
  with reflink, or btrfs with kernel 5.18 or newer, installs are cheap. On others,
  every install copies the whole `node_modules` tree. See
  [package store installs](package-store-installs.md).
- **Limited storage:** cache volumes are never deleted automatically, so plan to
  reclaim them. See [How it works](how-it-works.md#caches).
  [ADR-007](adr/ADR-007-host-cleanup.md) proposes automatic reclamation. Its
  rounds run as a detached process, so when GARM runs in a container, start it
  with an init (`docker run --init`, or `init: true` in Compose), as
  [install](install.md) already advises for status reporting. Without one the
  provider still works, but no reclamation round can run.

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
- **Keep each pool's `runner_bootstrap_timeout` at most 20 minutes.** The wipe
  protocol assumes a create pins its caches within 20 minutes of its start; a
  slower create fails closed and GARM retries it. GARM does not pass the value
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
  probe. The refused create's reason is in GARM's log. See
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
usage or config error; 3 when the daemon cannot be reached or the round fails;
4 when the round ran past its 12 minute deadline.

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
