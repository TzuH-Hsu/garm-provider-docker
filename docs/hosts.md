# Host requirements

The provider needs a Linux host running Docker Engine. Only amd64 has been tested
end to end. See the README's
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
Docker Engine 29.x (29.9.0 to 29.10.1) on amd64 hosts. Earlier Engine releases
have not been tested. The provider's Docker client negotiates the API version
with the daemon when it connects, so a daemon whose API is older than the
client's is spoken to at the daemon's version.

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
  [ADR-007](adr/ADR-007-host-cleanup.md) proposes automatic reclamation; it is
  not implemented. As proposed, its rounds would run as a detached process, so
  when GARM runs in a container, start it with an init (`docker run --init`, or
  `init: true` in Compose), as [install](install.md) already advises for status
  reporting.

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
