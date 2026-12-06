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
