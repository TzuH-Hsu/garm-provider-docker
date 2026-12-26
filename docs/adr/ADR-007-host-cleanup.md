# ADR-007: Automatic Docker host space management

Status: Accepted

Rollout phase 1, log only, is implemented and was released in `v0.2.15`: with `mode = "log"`, the default,
rounds run, decide and record, but delete no cache volume and no image. Phase 2, the volume wipes and image
removals of `mode = "act"`, is implemented (#111), opt-in, and first released in `v0.2.18`.
The full design amends ADR-003 (superseded cache volumes are emptied, not only logged, and the post-pin
revalidation gains a reclaim check), ADR-004 (new provider-owned containers and volumes outside the teardown
predicate), ADR-005 (a new config table) and ADR-006 (the burst guard becomes the host-wide guard for every large
delete, and slot GC reports through the same round). See the dated note under [Rollout](#rollout).

## Context

The provider creates three kinds of long-lived data on the Docker host, and today nothing removes most of it:

- **Cache volumes** ([ADR-003](ADR-003-cache-keying-and-lifecycle.md)): toolcache, pnpm store, externals and
  diagnostic logs. Changing `generation` or `pnpm_major`, moving a runner image to a new digest, or moving to a new
  OS release points new jobs at a new volume. The old one is never mounted again, and the cache GC only logs it
  with a command an operator can run. Diagnostic logs are the exception: their contents are pruned by age.
- **Runner and DinD images.** Every runner and DinD image is pinned by digest, so each upgrade pulls a new image
  next to the old one. The old image is several gigabytes, and nothing removes it.
- **DinD slots** ([ADR-006](ADR-006-dind-image-cache.md)), for pools that opt in. They have their own lease,
  scrub, size cap and idle GC, and they are emptied but never removed.

On a host that has run the provider for a few months through several upgrades, unmounted superseded cache
volumes and superseded runner image digests together took tens of gigabytes, a large share of the space Docker
used. The maintainer decided that keeping the host's Docker environment within its disk is the provider's
job: automatic by default, with operator knobs.

Constraints carried over from the earlier decisions:

- **One-shot process, no state store.** Housekeeping piggybacks on `CreateInstance` and `ListInstances`
  ([ADR-003](ADR-003-cache-keying-and-lifecycle.md), Garbage collection). Mutual exclusion is a Docker name
  conflict, and time is a label on a never-started stamp container.
- **A volume's identity is its label set, not its name.** `VolumeRemove` is by name with no atomic
  label-qualified form, so an inspect-then-remove can delete a foreign volume that took the freed name. The
  provider never deletes a volume it cannot prove is its own, and never deletes a cache volume by name
  (ADR-003). This rule rests on how the Engine API works (fact 1), not on the ADR, and it still holds.
- **Caches are shared across controllers on one host** (ADR-003): the lookup is by identity labels and does not
  filter on `controller-id`. One controller's "superseded" can be another controller's "current".
- **One controller can have several provider entries.** GARM's `[[provider]]` entries can point at this provider
  with different config files under one controller (the non-JIT gate in [`live-gate.md`](../live-gate.md) does
  this), so `controller-id` alone does not name one config.
- **Flavors** ([ADR-002](ADR-002-runner-image-and-jit-delivery.md), [ADR-005](ADR-005-config-and-extra-specs-schema.md))
  select other runner images. The current cache GC compares externals volumes with the top-level `runner_image`
  only, so a flavor's externals volume is already logged as superseded while it is in use.
- **Grace is measured from creation today.** `last-used` records creation time, because labels cannot change.
  A cache created months ago that becomes superseded during an upgrade has no grace at all.
- **The GC already runs on the create path.** `CreateInstance` reaches the throttled cache-GC pass, and when the
  runner image is absent the pass runs unthrottled. Anything slow or destructive there delays a job.
- **Neither call is a reliable or cheap place for long work.** GARM calls `ListInstances` for a pool only while
  cleaning up a runner that is offline on GitHub but still running in its database, so a host with pools only
  may go a long time without one. For a scale set it calls `ListInstances` every 5 minutes, skips it while
  rate-limited, and holds the scale set's lock during the call, which the scaling loop also needs. GARM can also
  kill a provider call that exceeds the entry's `exec_timeout_seconds` (0, no limit, by default).
- **No unscoped deletion** ([ADR-004](ADR-004-teardown-and-orphan-cleanup.md)): no `docker system prune`, no
  prune without the provider's labels.

## What Docker supports

Checked against the Docker documentation and the Moby source at tag `docker-v29.9.2` (Engine 29).

1. **Volumes are removed by name, and an in-use volume is refused.** `VolumeStore.Remove` takes the per-name
   lock, refuses a referenced volume, then looks the volume up again **by name** and removes what it finds,
   without re-checking labels
   ([`store.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/volume/service/store.go),
   [`service.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/volume/service/service.go)). There is no
   remove-if-labels form. Local volume labels cannot be changed after creation; the Engine API's volume update
   applies to cluster volumes only ([Engine API](https://docs.docker.com/reference/api/engine/)). Creating a volume
   whose name exists returns the existing volume with its original labels, which ADR-003 already relies on.
2. **Volume prune is label-scoped, has no age filter, runs one at a time, and removes by name too.** It accepts
   `label`, `label!` and `all` ([`docker volume prune`](https://docs.docker.com/reference/cli/docker/volume/prune/));
   named volumes need `--all` since API 1.42. A second concurrent prune fails with "a prune operation is already
   running". The prune lists the matching unreferenced volumes, then removes each through the same
   `VolumeStore.Remove` (`service.go` above), so the filter is evaluated before the per-name lock is taken. It
   skips volumes a container uses
   ([Prune unused Docker objects](https://docs.docker.com/engine/manage-resources/pruning/)).
3. **Image removal without force refuses shared or referenced images.** Removing a reference untags it. Deleting
   an image by ID without force fails on a soft conflict (a stopped container uses it, or it has more than one
   reference) and always on a hard conflict (a running container uses it)
   ([`image_delete.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/images/image_delete.go)).
4. **Image prune is too coarse.** `docker image prune -a` removes every image no container references, and its
   `until` filter compares the image's creation time, not when it was pulled or last used
   ([`docker image prune`](https://docs.docker.com/reference/cli/docker/image/prune/)).
5. **The daemon garbage-collects its own build cache.** Builder GC is on unless `builder.gc.enabled` is `false`
   ([`config/builder.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/config/builder.go)). When none of
   `defaultReservedSpace`, `defaultMaxUsedSpace` and `defaultMinFreeSpace` is set, they are inferred from the size
   of the disk holding the builder's root: reserved 10%, maximum used 80% and minimum free 20%, each rounded up to
   a whole GB, with no absolute cap; if the disk cannot be read, only 2 GB of reserved space is set. Setting any
   one of the three turns the inference off for all three. The default policy then has four rules: temporary
   sources (local contexts, cache mounts, git checkouts) unused for 48 hours above about 13.8% of the reserved
   space; anything unused for 60 days; unshared records over the limits; and everything over the limits
   ([`worker/gc.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/internal/builder-next/worker/gc.go)).
   The three values are parsed as byte sizes with binary units, so `20GB` means 20 GiB, and percentages are not
   accepted ([`controller.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/internal/builder-next/controller.go),
   [`go-units`](https://github.com/docker/go-units/blob/master/size.go)). See also
   [dockerd](https://docs.docker.com/reference/cli/dockerd/) and
   [Build garbage collection](https://docs.docker.com/build/cache/garbage-collection/). Build cache records carry
   no provider labels.
6. **The containerd image store keeps images outside the data root.** It is the default for fresh installs
   from Engine 29.0, stores layers both compressed and uncompressed, and uses its own storage path, which an
   operator who moved the data root must move separately
   ([containerd image store](https://docs.docker.com/engine/storage/containerd/)). containerd deletes what is
   neither reachable from a root nor held by a lease
   ([containerd GC](https://github.com/containerd/containerd/blob/main/docs/garbage-collection.md)). Docker
   manages those leases, so the provider removes images through the Engine API only.
7. **A container sees the daemon's filesystems.** `statfs` on an overlay mount reports the upper layer's
   filesystem ([`ovl_statfs`](https://github.com/torvalds/linux/blob/v6.12/fs/overlayfs/super.c)), so a helper's
   root reports the filesystem that holds container layers (the data root with a graph driver, the snapshotter
   directory with the containerd store), and a mounted local volume reports the filesystem under
   `<data-root>/volumes`. This holds when the provider runs in a container, on another machine, or against a
   daemon inside a VM, where a `statfs` in the provider's own process would measure the wrong filesystem. With
   the overlay2 driver on XFS and a per-container `size` storage option, the writable layer sits under a project
   quota, and `statfs` on the container's root can report that quota instead of the disk.
8. **`/system/df` can be narrowed.** Without a `type` parameter it sizes every local volume (`calcSize(true)` in
   `service.go` above). From API 1.42 it accepts `type=build-cache` and then returns only the build cache
   ([`system_routes.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/server/router/system/system_routes.go)).

### What other runner systems do

- **Buildkite Elastic CI Stack.** An hourly timer and a pre-job hook run a disk check on the data root
  (default: 5 GiB free and 250,000 free inodes). Below it they run `docker image prune --all` and
  `docker builder prune --all` with `until=4h`, and check again. If space is still short, the timer marks the
  instance unhealthy, and the hook fails the job or, optionally, terminates the instance. Volumes are not
  pruned. Users report collisions between the two prunes
  ([`docker-low-disk-gc`](https://github.com/buildkite/elastic-ci-stack-for-aws/blob/d7fc07ba3f73aadc82558af4a9a727d434deff1e/packer/linux/base/conf/docker/scripts/docker-low-disk-gc),
  [`bk-check-disk-space.sh`](https://github.com/buildkite/elastic-ci-stack-for-aws/blob/d7fc07ba3f73aadc82558af4a9a727d434deff1e/packer/linux/stack/conf/bin/bk-check-disk-space.sh),
  [environment hook](https://github.com/buildkite/elastic-ci-stack-for-aws/blob/d7fc07ba3f73aadc82558af4a9a727d434deff1e/packer/linux/stack/conf/buildkite-agent/hooks/environment)).
- **GitLab Runner.** `clear-docker-cache`, run from cron, prunes containers, volumes and images that carry
  `com.gitlab.gitlab-runner.managed=true`; it gates `volume prune --all` on the Docker client version because
  prune semantics changed in 23.0. It does not remove images the runner did not label
  ([script](https://gitlab.com/gitlab-org/gitlab-runner/-/blob/main/packaging/root/usr/share/gitlab-runner/clear-docker-cache),
  [docs](https://docs.gitlab.com/runner/executors/docker/)). The autoscaling executor can instead discard a
  machine after `MaxBuilds` jobs
  ([`[runners.machine]`](https://docs.gitlab.com/runner/configuration/advanced-configuration/)).
- **GitHub Actions Runner Controller.** In DinD mode the daemon's state lives in the pod and goes with it; the
  work and socket directories are `emptyDir` volumes
  ([deploy runner scale sets](https://docs.github.com/en/actions/tutorials/use-actions-runner-controller/deploy-runner-scale-sets)).
  Host images are left to the kubelet, which deletes unused images least recently used first when disk use
  passes 85% until it is under 80%, and marks the node under disk pressure (no new pods) when `nodefs.available`
  falls under 10% or `nodefs.inodesFree` under 5%
  ([garbage collection](https://kubernetes.io/docs/concepts/architecture/garbage-collection/),
  [kubelet defaults](https://github.com/kubernetes/kubernetes/blob/master/pkg/kubelet/apis/config/v1beta1/defaults.go),
  [eviction defaults](https://github.com/kubernetes/kubernetes/blob/master/pkg/kubelet/eviction/defaults_linux.go)).

Common ground: a scheduled pass plus a free-space threshold, label scoping where the tool can label, inodes
checked beside bytes, and either refusing work or retiring the host when cleanup cannot free enough. None of
them prunes named volumes by age.

## Options

- **(a) Keep log-only GC and document an operator cron job.** Safe and already built, but the disk fills unless
  someone acts, and the command it logs (`docker volume prune -a` with the cache labels) also removes current
  caches that happen to be idle. Rejected as the default; kept as `mode = "log"`.
- **(b) Run Docker's prune commands from the provider.** `image prune -a` removes images the provider did not
  pull, `volume prune -a` removes idle current caches, and neither has a usable age filter (facts 2 and 4).
  Rejected.
- **(c) Delete superseded cache volumes by name after a grace.** It frees the most, but it is the
  inspect-then-remove race of fact 1, and "superseded" as computed today is wrong for flavors and other
  controllers. Rejected.
- **(d) Empty superseded volumes in place, remove images the provider can prove it pulled, and measure disk
  pressure from the daemon's side.** The volume shell stays, so no remove by name happens. Images are removed by
  reference, without force. Chosen.
- **(e) Recycle the host** (GitLab's `MaxBuilds`, ephemeral VMs). Out of scope: the provider runs on a host it
  does not own.
- **(f) A daemon-side `VolumesPrune` filtered on a volume's exact label set** (`all=true`, `managed`, `cache`,
  `cache-kind`, every identity label and its creation-time `last-used`). It looks like a remove-if-labels: the
  daemon applies its own reference check, and an unlabelled auto-created volume can never match. But the filter
  is evaluated when the prune lists volumes, and `VolumeStore.Remove` then re-resolves the name under the lock
  without re-checking labels (facts 1 and 2), so a volume replaced at that name between the listing and the
  lock is removed whatever it is. The window is short, not absent. It would also collide with an operator's own
  prune ("a prune operation is already running"), and it deletes the whole volume, so a create in the window
  between lookup and mount gets an unlabelled auto-created volume and has to route around it. Rejected for cache
  volumes. It remains the right tool for an operator, who can stop jobs first.

## Decision

Adopt option (d). It cleans:

| What | When | How | Never |
|---|---|---|---|
| Superseded toolcache, pnpm and externals volumes | superseded for every live provider entry on the host, for 30 minutes since the first superseded record | content wipe by a pinned, revalidated helper under a tombstone claim | the volume itself; diagnostic-log volumes (ADR-003 retention); DinD slots |
| Runner and DinD images | provider evidence of origin (its own records, or an externals volume of this controller), retired for 24 hours (7 days when only externals evidence proves origin), not kept for rollback, unused | non-force removal of the digest reference | images of unknown origin, whatever their repository; images with tags; any image while `allow_unpinned_*` is set |
| DinD slots | ADR-006's rules (idle, quarantined, low free space) | ADR-006's slot GC, unchanged | outside ADR-006 |
| Build cache | not deleted by the provider | the daemon's builder GC (fact 5); the provider reports and advises | — |
| Unprovable cache-named volumes, empty volume shells, volumes of inactive controllers, record volumes | not deleted | logged with an operator command | — |

### Who owns what

The provider owns the host's space as a whole: it measures it, reports what uses it, reclaims what it can
prove is its own, and tells the operator what to configure for the rest. Deletion of the build cache stays with
the daemon, because build cache records carry no ownership label and the provider cannot prove a record is its
own; jobs never build on the host daemon (they have no host socket, and DinD builds live in the sidecar's data
root), so host build cache comes from the operator's own builds. Concretely, the provider:

- logs the build cache's size on every disk probe, with `/system/df?type=build-cache` (fact 8), which skips
  volume sizing (API older than 1.42: reported as `unknown`);
- names the build cache in the pressure warning and in a refused create (Q3) when it holds more than a quarter
  of the used space on the filesystem under pressure, with a pointer to `builder.gc`;
- documents concrete `builder.gc` settings in [`hosts.md`](../hosts.md#disk-space-and-the-build-cache).

### Where acting happens: a detached round process

Neither `CreateInstance` nor `ListInstances` runs housekeeping inline any more. Each only **observes**, in a few
Engine API calls bounded to 5 seconds in total: one `GET /info` for the daemon's time (an extra call on every
invocation), the protection record and image events of its provider entry when they are due (below), the last
round's result, and whether a round is due. If one is, it claims the round and starts a **detached round
process**, then returns without waiting for it. Past 5 seconds the call abandons whatever observation remains,
logs that at DEBUG and carries on with its real work; observation never fails or delays a call beyond that bound.
A round therefore never delays a job, never holds a scale set's lock, and is not cut short by
`exec_timeout_seconds`. Rounds happen at the rate of either call, so a host with pools only gets them at the rate
of its creates, and an idle host, which writes nothing new, gets few.

Two existing steps stay inline, because they are part of the call's own job rather than housekeeping, and are
bounded by it:

- **ADR-004's orphan sweep** (unthrottled before a create, throttled to 3 minutes in `ListInstances`). It removes
  allocations past their deadline so that a create of the same instance name is not a duplicate, and it starts no
  helper. This ADR does not change it.
- **ADR-006's create-path slot scrub**, including its low-free-space wipe of the largest idle slot when the
  filesystem is below `[dind_cache].min_free_gib`. It makes room for the job being created, under the burst guard,
  and falls back to a per-job data root when a round holds the guard. This ADR does not change it either.

The round is claimed, started and bounded like this:

- **Claim.** A never-started container `garm-hostgc-<16 hex of sha256(controller ID)>-<window>`, where `<window>` is
  the daemon's time (`SystemTime` from `/info`) divided by the 5 minute interval. Creating it is the claim; a peer
  gets 409. The winner then removes older round stamps of its controller by ID, so a new stamp exists before an
  old one goes. It carries `role=hostgc-stamp`, no `instance-name`, and is created from the current top-level
  runner image.
- **Start.** The winner re-executes the provider binary with a round argument, the way the status watcher is
  started ([ADR-002](ADR-002-runner-image-and-jit-delivery.md)): a new session (`Setsid`), working directory `/`,
  stdin a private pipe carrying the request (config path, controller ID, window, deadline, log settings), stdout
  and stderr `/dev/null` so GARM's read of the caller's output ends when the caller exits, and only the
  watcher's environment allowlist. It is released, not waited for. Signals sent to the caller's process group,
  including GARM's kill on `exec_timeout_seconds`, do not reach it.
- **No reaping init, no round.** If PID 1 of the provider's PID namespace does not reap orphans (the watcher's
  existing check), the caller starts no round. It then runs the existing housekeeping inline exactly as before this
  ADR (next section), so an upgrade changes nothing on such a host, and it records a `no_reaper` notice at most
  once per day (below). The host gets no probe, no wipes and no image removals. [`install.md`](../install.md) and
  [`hosts.md`](../hosts.md) say how to run GARM's container with an init (`docker run --init`). The new work never runs inline.
- **Lifetime.** The process works under a hard deadline of 12 minutes from its start, and exits when it passes. It
  sets no timers and starts nothing that outlives it except helpers that carry their own timeouts.
- **Output.** See "Where the operator sees it" below: the round's summary and notices are stored in Docker, and
  its full log goes to the `[logging]` file when one is set.
- **Crash recovery.** A round killed at any point leaves only things that recover by themselves: the window stamp
  (the next window claims a new round), create-once records (each complete or absent), a wipe helper (killed by its
  own timeout, then removed by the leaked-helper reaper), a tombstone (below), and the burst guard, which carries
  the round's deadline in a label so that any process may remove it by ID once that deadline has passed, instead
  of waiting for ADR-006's 45 minute stale age.

### What the round runs

Everything the throttled cache GC runs inside both calls today (`runCacheGCThrottled`, from `CreateInstance` and
`ListInstances`), and ADR-006's periodic slot GC that the slot work adds to it, moves into the round. Each keeps its
own interval stamp and caps; the round only checks them. In order, against the round's deadline `D` (start + 12
minutes):

1. **Observe.** Listings (protection records, records, cache and diagnostic volumes, images, slots), and the leaked
   helper reaper (ADR-003; removals of `role=cache-helper` containers by ID).
2. **Log-only reports** as today: stale caches by age, unprovable cache cruft, volumes of inactive controllers.
3. **Take the burst guard.** A round that does not get it skips to step 5 (see "Overlapping rounds").
4. **Under the guard:** the probe when due (below), then deletes: volume wipes, image removals, and, when its 6
   hour stamp is due, ADR-006's slot GC (idle and quarantined slots, at most 8 probes and 2 wipes, unchanged). The
   guard is released at the end of this step.
5. **Diagnostic-log prune** (ADR-003), when its 6 hour stamp is due, without the guard, as today. It keeps its cap
   of 20 helpers of at most 2 minutes each, and starts a helper only while `now ≤ D − 3 minutes`. Volumes it did
   not reach are pruned on its next due round.
6. **Result** (below).

With `mode = "off"` there are no rounds, and the existing housekeeping runs inline as it does today, so turning the
feature off restores the earlier behaviour exactly.

### Where the operator sees it

GARM keeps a provider's stderr only when a call fails: `garm-provider-common`'s `util/exec.Exec` returns stdout
alone, and puts stderr only inside the error of a failed run, which GARM then logs (the `[logging]` section of
[`config-reference.md`](../config-reference.md) says the same). GARM keeps two things per instance that a provider
can write, and neither suits host state: a `ProviderFault` returned by `CreateInstance` or `ListInstances` is
stored and shown by `garm-cli runner show`, but every later update of the instance overwrites it (GARM's SQL
store assigns it unconditionally), and it marks the runner as faulty; status messages posted through the instance
callback (at most 30 per instance) belong to one runner and are deleted with it. GARM has no host or provider
event log that a provider can write to. So:

- **Docker, always.** The round's summary (the fields under Observability) is stored as labels on a never-started
  result container `garm-gcresult-<16 hex of sha256(controller ID)>-<window>` with `role=hostgc-result`, created
  before older ones are removed by ID. It also carries **notices**: for each condition that needs the operator
  (`pressure_soft`, `pressure_hard`, `pressure_unknown`, `no_reaper`, `start_failed`, `deadline_hit`, `guard_recovered`,
  `untouched_images`, `inactive_controller`, `no_log_file`), the first and last time it was seen in the last 7
  days, carried forward from the previous result container. A caller that cannot start a round (`no_reaper`)
  writes a result container itself, at most once per day. Nothing grows: one result container per controller.
  `docker inspect` on the newest result container shows it all, and the implementation adds a
  `garm-provider-docker host-gc status` subcommand that prints it.
- **The `[logging]` file, when set.** The round writes every line there, with the same level, including per-volume
  and per-image detail at DEBUG. It stays optional, so no existing config fails to load on upgrade, but
  [`config-reference.md`](../config-reference.md) recommends it whenever `[host_gc].mode` is not `off`, and its
  absence is itself a notice (`no_log_file`).
- **GARM, where a call fails.** A create that fails closed (a tombstone, or the window check below) and a create
  refused under hard pressure (Q3, `refuse`) fail the call, so their reason is in the error GARM logs. Under the
  default `log`, hard pressure reaches GARM only once it makes jobs fail; this is one more reason for the Q3
  recommendation.

### Protection records: what every config still uses

A protection record says which identities one provider entry's current config can select. Records are per
**(controller, config key)**, where the config key is a hash of the provider config file's absolute path
(`GARM_PROVIDER_CONFIG_FILE`). Two entries that share a file share a record; two entries with different files
get one each. The record also carries a fingerprint of the effective config that matters here, so a config
edit under the same path replaces the record instead of leaving a stale one.

- **Contents:** `generation`, `pnpm_major`, `allow_unpinned_runner_image`, `allow_unpinned_dind_image`, and for the
  top-level and every flavor's runner image and for `dind_image`: the configured reference, the image's content
  ID and, for runner images, its OS key.
- **Inspect results.** A configured image that is not present locally (NotFound) contributes no content ID: no job
  can use it before it is pulled, and the create that pulls it publishes the record again. A runner image that is
  not present keeps the OS key that the entry's previous record has for the same lineage and reference, unless
  `allow_unpinned_runner_image` is set, since a tag may come back as an image of another OS. Any other inspect error
  marks the record **incomplete**.
- **Unknown OS.** A runner image that is not present and has no such key, for example after an image upgrade and
  before its first pull, has an unknown OS: the record has no OS key for it, and its next job may mount the caches of
  any OS release. The record therefore protects every toolcache volume of its generation, every pnpm volume of its
  pnpm major, and the `deps` volumes of its own tuples in the current and next epoch (Amendments). Records of v0.2.15
  to v0.2.17 read the same way. The cost is that a single configured image that is never pulled, for example a
  top-level `runner_image` whose pools use only flavors, holds back the old-OS volumes of that generation, major and
  those tuples on the whole host. Pulling it once ends this, or removing it from the config; each round logs such an
  entry's config key and images. For a `deps` volume with rotation on, the end of its epoch ends it too. Generation
  and pnpm major bumps, externals volumes and images are still reclaimed.
- **Storage.** A never-started container `garm-gcprot-<16 hex of sha256(controller ID, config key)>-<window>`,
  labelled with the record (`role=gc-protect`, no `instance-name`), created from the current runner image or, when
  that is not present, from the first flavor image or the DinD image that is, since pools may select only flavors. Any
  provider process of that entry, on either call, publishes when the newest record is older than the 5 minute
  interval: it creates the new window's record (409 means a peer did) and then removes older ones of the same key
  by ID.
- **Time is the daemon's.** Every age in this ADR (records, stamps, tombstones, the guard) is the daemon's
  `Created` or `CreatedAt` for the resource, compared with the daemon's `SystemTime` from `/info`. The provider's
  own clock is never used, so a provider on another machine or a skewed clock cannot shorten a grace.
- **Fresh** means created at most 15 minutes ago (three intervals). **Live** means created in the last 24 hours.
  A controller is **active** when any managed container with its `controller-id` was created in the last 24 hours.
- **Orphans.** A protection container that is not live, of any controller, is removed by ID by the next round,
  after checking that it carries `managed=true` and `role=gc-protect` and no `instance-name`. It would otherwise
  pin the image it was created from for ever.
- **Merging.** The union of all live records is the protection set. The union is safe only when every live
  record is fresh and complete, and every active controller has at least one record. Otherwise the round is
  log-only for volumes and says why (`protection=stale`, `incomplete` or `unpublished`; when records are both
  stale and incomplete it says `incomplete`, since image removal accepts a stale record but never an unknown
  identity). A removed provider entry
  therefore blocks volume wipes for up to 24 hours, and a controller on a provider version without records
  blocks them until it is upgraded or inactive.
- **What a merge cannot see.** The check is per controller, so an entry that publishes nothing is invisible while a
  sibling entry of the same controller publishes. That is an entry with `mode = "off"`, one on a version without
  records, and one with none of its configured images present, 24 hours after its last record. Its caches then count
  as superseded unless another entry selects the same identities, and a wipe costs its next job a cold cache; a
  create that races the wipe is still safe if its version checks tombstones. The first two are the operator's to
  avoid ([`config-reference.md`](../config-reference.md), Requirements of `act`).

### Records: retirement times and image history

Retirement times and image history are kept in **record volumes**: empty, never-mounted volumes created once and
never changed or removed by the provider. They survive `docker container prune`, they pin no image, and creating
one is atomic in the way that matters: a create of an existing name returns the existing volume (fact 1), so the
first writer wins. A record's time is the volume's own `CreatedAt`, set by the daemon. Each is labelled
`managed=true`, `controller-id`, `resource=gc-record`, `record-kind`, the payload below and a unique `record-id`,
and carries neither `cache` nor `instance-name`, so no teardown, sweep or cache GC matches it.

| `record-kind` | Name key (hashed) | Payload |
|---|---|---|
| `volume-superseded`, `volume-protected`, `volume-reclaimed` | volume name, its `CreatedAt`, event, window | `target-volume`, `target-created` |
| `image-current` | config key, lineage, image ID, window | `config-key`, `lineage`, `image-id`, `image-ref` |
| `lineage-removed` | config key, lineage, window | `config-key`, `lineage` |
| `image-evidenced-seen` | controller, image ID | `image-id` |

Events are written only on transitions: a volume's state changes, a lineage's current image changes, or a lineage
disappears. The latest event wins, and when two processes write the same transition in different windows, the
later one counts, which only lengthens a grace.

**Expected counts.** Records grow with config changes, not with jobs. A superseded volume gets two records
(superseded, reclaimed), three or four if it is rolled back. A runner image upgrade writes one `image-current`
record per lineage and supersedes one externals volume per image, plus every toolcache and pnpm volume when the OS
release changes; a `generation` or `pnpm_major` change supersedes one volume per repository. A host with 50
repositories that changes its runner image monthly and its salts twice a year writes a few hundred records a
year, each an empty directory and a metadata entry.

**Operator cleanup.** The round logs the count and the command that drops all records of its controller
(`docker volume prune -a --filter label=garm.docker/resource=gc-record --filter label=garm.docker/controller-id=<id>`;
without the last filter it would drop every controller's). Run it only when the round reports nothing in grace
(`in_grace=0`, `retired=0`): dropping records restarts every grace, and it forgets which images the provider
recorded, so images it cannot then prove another way stay until removed by hand (below).

- **Act only on what was read.** A round deletes only when its listing of protection records, record volumes,
  cache volumes and images all succeeded in that round. A failed read makes the round log-only.
- **Losing records is safe, and may leave images for the operator.** Without records, every grace starts again
  from the next observation, so nothing is deleted early. A runner image is still proven by any externals volume
  of this controller, including an emptied shell, that carries its content ID, so it is removed after
  `evidenced_image_grace_days`. A DinD image, or a runner image whose externals volume an operator removed, has
  no provider evidence left and is never removed automatically. The round counts such images as `untouched`,
  lists their digest references at DEBUG, and gives the command: `docker image rm <reference>`, which refuses an
  image a container still uses.

### Volume wipes

A volume is wiped only when all of these hold, in this order:

1. **Ownership.** `managed=true`, `cache=true`, a `cache-kind` of `toolcache`, `pnpm` or `externals`, and
   `controller-id` equal to this controller. A controller reclaims only volumes it created. Volumes whose
   `controller-id` belongs to no active controller are logged with an operator command and never wiped.
2. **Superseded for every live entry.** A toolcache volume is protected when its generation and OS key are both in
   the protection set, a pnpm volume when its major and OS key are, an externals volume when its image content ID
   is. A record with a runner image of unknown OS (above) counts as having every OS key for its own generation and
   pnpm major. Superseded means not protected, under a safe merge.
3. **Past the grace.** The latest event for the volume is `volume-superseded`, at least `volume_grace_minutes`
   (default 30, minimum `inflightCreateGrace` + 5 minutes, see below) ago. A volume that becomes protected again
   gets a `volume-protected` event, and its grace starts again if it is superseded later. Only a round writes that
   event: a volume that was protected and superseded again while no round ran (`mode = "off"`) keeps its first
   event, and may be eligible at once. The same holds while rounds ran but `protection` was not `ok`, since such a
   round decides no volume.
4. **Claimed by a tombstone.** The round creates a never-started container
   `garm-reclaim-<16 hex of sha256(volume name)>` with `managed=true`, `role=reclaim-tombstone`, its
   `controller-id`, the volume's name and `CreatedAt`, and no `instance-name`. A 409 means another wipe holds it.
   The tombstone is not a cache helper, so the leaked-helper reaper ignores it.
5. **Pinned, revalidated, unreferenced.** The wipe helper (`garm-wipe-<same hash>`) is created, which pins the
   volume. The provider re-inspects the volume and requires the same identity labels and `CreatedAt` as the
   listing, then lists containers that reference it. Anything other than the helper aborts the wipe.

**One constant sets the windows.** ADR-004's in-flight create deadline, `inflightCreateGrace` (20 minutes, in
`internal/topology`), is the longest a create may take from its first look at a cache volume to its post-pin
check; past it, ADR-004's sweep reclaims the allocation. This ADR derives from it:

| Window | Value | Why |
|---|---|---|
| wipe deadline | 5.5 minutes (`timeout -s KILL 300` in the helper, plus 30 seconds the provider waits) | below the leaked-helper reaper's 15 minute bound for a running helper |
| tombstone hold (externals, once moving began) | `inflightCreateGrace` + wipe deadline + 5 minutes = 30.5 minutes | an allocation that looked the volume up before the wipe reaches its post-pin check within `inflightCreateGrace`, so it always sees the tombstone |
| `volume_grace_minutes` minimum | `inflightCreateGrace` + 5 minutes = 25 minutes | a create that started under the old protection set has ended before its volume is eligible |

The implementation defines these as expressions of the one constant, so a change to ADR-004's window moves
them all. **The provider enforces the window instead of assuming it:** at the post-pin check of a runner create,
if the runner container's `Created` is more than `inflightCreateGrace` after the allocation's claim network's
`Created` (both daemon times; the claim network is created before any cache lookup), the create fails closed like
a tombstone hit, and GARM retries with a fresh lookup. ADR-004's sweep would tear such a slow create down anyway.
GARM v0.2.2 also bounds a pool's create call by the pool's `runner_bootstrap_timeout` (`runner/pool/pool.go`). The window assumes a pool's `runner_bootstrap_timeout` is at most 20 minutes, as ADR-004 does. GARM
does not pass that value to providers (the `garm-provider-common` parameters carry no bootstrap timeout), so
the provider cannot check it per pool. The implementation states the limit in
[`config-reference.md`](../config-reference.md), and when the sweep reclaims
an allocation whose runner container exists but never started, its warning names `runner_bootstrap_timeout`
as the likely cause.

**The tombstone lives only as long as it protects something.** The wipe script exits with a dedicated code
(`3`) when it stops before its first `rename`, for example because it could not take the seed lock in time.

- **Aborted before moving** (a failed check in steps 1 to 5, a failed helper create, or exit code `3`): the round
  removes the tombstone at once, by the ID its create returned, after checking that the container still carries
  `role=reclaim-tombstone`. The usual cause is a live user of the volume, and a lingering tombstone would fail every create of
  that volume closed; for an externals volume, shared by every repository on that image, that would stop CI.
- **Moving began, toolcache or pnpm:** removed by ID as soon as the helper has exited or been removed. Every
  partial state of these volumes is valid (below), so they need protection only while the helper runs. If the
  round's deadline passes first, the next round removes the tombstone once no `garm-wipe-<hash>` helper
  exists.
- **Moving began, externals:** kept for the full hold, then removed by ID by a later round. A partly wiped
  externals volume without its marker is not valid for an allocation that saw the marker before the wipe. A
  completed wipe lets new creates through at once (below); one killed before its last step leaves creates of
  that volume failing closed until the hold ends, which only affects a superseded image.

**Allocations check the tombstone.** The check is added at three points, each after the create that pins the
volume, next to ADR-003's existing revalidation:

- `revalidateReferencedCaches` (in `create.go`, called by `createAndStartRunnerOnce` in `runner_start.go` after
  the runner's `ContainerCreate`), for every cache volume the runner mounts;
- the `afterCreate` hook of the externals seed helper (`externals.go`), which runs before the seed script, so
  there an externals tombstone blocks only while its `garm-wipe-<hash>` helper exists; the seed and the wipe
  are serialised by the `flock` anyway, and the runner's check above decides;
- the `afterCreate` hook of the diagnostic prune helper (`gc.go`). Diagnostic volumes are never wiped, so the
  check there costs one inspect and keeps every pinning helper under the same rule.

For each mounted volume it inspects the container `garm-reclaim-<16 hex of sha256(name)>`, where `name` is the
**resolved** volume name the create pinned, which may be a `-x` alternate (ADR-003). Then:

1. NotFound: pass.
2. Any other inspect error: fail closed. The allocation rolls back and GARM retries.
3. A container with `managed=true` and `role=reclaim-tombstone`: a wipe is in progress or recent. For a toolcache
   or pnpm volume, fail closed. For an externals volume, fail closed unless this allocation's own seed step saw
   that tombstone's wipe finish (next paragraph).
4. A container with that name but other labels: not a tombstone. It is logged at WARN with its ID and does not
   block, as a name alone proves nothing.

Both sides create first and check second: if the allocation pinned before the wipe's reference check, the wipe
aborts (and removes its tombstone); otherwise the tombstone exists when the allocation checks, and the
allocation fails closed.

**An externals create after a wipe succeeds on retry.** The externals wipe holds the seed's `flock` from its
first step to its last, and as its last step writes `.garm-wipe-id` containing the tombstone's container ID.
The seed script, under the same lock, prints the content of `.garm-wipe-id` (or nothing) before it checks the
marker, and the provider reads that line from the seed helper's output. An allocation whose seed step printed
the tombstone's ID ran entirely after the wipe: it either found a marker written after the wipe or seeded the
volume itself, so it passes. An allocation that saw the marker before the wipe printed no ID, or an older one,
and fails closed, instead of starting a runner that waits for `.garm-seeded` for `GARM_EXTERNALS_WAIT_SECONDS`
(default 600) and then fails. GARM's retry runs a new seed step, which prints the new ID, so the retry passes
without waiting for the hold to end. No second wipe of the volume can start during the hold, because the
tombstone's name is taken.

**The wipe moves before it deletes.** The helper runs from the runner image with `NetworkMode=none`, only the
target volume mounted, and a provider-written script under the wipe deadline. The script:

1. For an externals volume, takes the seed's `flock` on `.garm-seed.lock` (or exits `3` after 60 seconds), then
   moves `.garm-seeded` into `.garm-trash/` first.
2. Moves every other top-level entry, except `.garm-trash` and the lock file, into `.garm-trash/` with `rename`,
   which is atomic within one filesystem. A toolcache tool directory moves with the `<arch>.complete` markers
   inside it, so a marker never remains beside a partly deleted tree: each tool is either whole or absent. A
   pnpm store is content-addressed, and pnpm fetches again what it cannot find.
3. Deletes `.garm-trash`, writes `.garm-wipe-id` (externals only) and exits 0.

A wipe cut short by its timeout leaves `.garm-trash` beside entries that had not yet moved, each of them whole,
and the next wipe of the volume deletes `.garm-trash` first. On success the round writes a `volume-reclaimed` event, so the shell is
not wiped again unless it is protected and superseded once more. If a volume becomes protected again after a
partial wipe, a job may see a leftover `.garm-trash`; it costs space until the volume is next wiped, and never a
half-present tool. An externals volume cut short has lost its marker first, so the first create after the hold
reseeds it.

### Image removal

An image is removed only when all of these hold:

1. **Pinned config.** No live protection record of this controller has `allow_unpinned_runner_image` or
   `allow_unpinned_dind_image` set. While either is set, no image is removed: a tag reference says nothing about
   which image the provider pulled.
2. **Provider evidence of origin**, one of:
   - *recorded:* an `image-current` record of this controller names the image ID with that digest reference;
   - *evidenced:* an externals volume of this controller, including an emptied shell, carries its content ID
     (externals volumes are keyed by the runner image's content ID, so only a runner image this controller ran
     can match).
   An image without such evidence is of **unknown origin** and is never removed, whatever repository it comes
   from: an untagged, digest-pulled image of other software (for example a `docker` image pulled by digest)
   looks the same as an old runner image from the outside, and the repository name proves nothing about who
   pulled it. An image with a tag is never removed either. A name with a digest and no tag is a digest
   reference, in `RepoTags` as well as in `RepoDigests`: the containerd image store lists a digest-only pull in
   both. Every other name counts as a tag, including one that cannot be parsed, so in doubt the image stays.
3. **Retired, with a grace.** Recorded images: the lineage (the config key and the config field it came from:
   `runner_image`, `flavor:<name>` or `dind_image`) has a later `image-current` or `lineage-removed` record, at
   least `image_grace_hours` (default 24) ago. A removed flavor retires its lineage that way. A rollback that makes
   an image current again writes a new `image-current` record, which clears the retirement. Images proven only by
   externals evidence: an `image-evidenced-seen` record at least `evidenced_image_grace_days` (default 7) old, and
   no protection record lists the image.
4. **Not kept.** The newest `keep_previous_images` retired images of each lineage (default 1) are kept, so a
   rollback needs no pull. Evidenced images with no recorded lineage form one group per controller, of which
   the newest `keep_previous_images` (by the image's `Created`) are kept.
5. **Not protected.** No live protection record of any controller lists its content ID.
6. **Unused, by the daemon's own check.** The removal is `ImageRemove(<digest reference>, force=false,
   prune-children=true)`, once per digest reference. A container in any state (a stamp, a record container, an
   exited runner awaiting teardown), or one that only mounts the image (`--mount type=image`), makes the daemon
   refuse the last reference (fact 3), and a later round tries again.

**A tag must survive the removal call too.** On the containerd image store, `ImageRemove("repo@sha256:D")` also
removes every tag of `repo` that names the same image, and then the image. No option of the call changes that
(`noprune` makes no difference). Two measures keep a tag that an operator adds while a round runs:

- The image is inspected right before each call. One that gained a tag is left alone, and one that cannot be
  inspected is not removed. An inspect names every digest reference on both stores; an image list on the
  containerd store names only one repository in `RepoDigests`.
- The call names the reference as `repo:garm-host-gc@sha256:D`, with a tag that nothing creates. The graph-driver
  store ignores the tag and removes only the digest reference. The containerd store removes the digest reference
  only while `repo` has no other tag on the image, and otherwise answers 404 and removes nothing. So a tag that
  lands between the inspect and the call survives as well.

This was measured on Engine 28.5.2, 29.0.0, 29.8.0 and 29.10.2 with the containerd store and on 29.10.2 with
`overlay2`. It is the daemon's behaviour, not a documented promise. If a later Engine ignored the tag, the time
between the inspect and the call would be the window in which a new tag in the same repository could be lost.

**While any container mounts an image, the call is the plain `repo@sha256:D`.** With the added tag, the containerd
store does not check image mounts and deletes a mounted image; with the plain reference it refuses. The round
cannot check this itself: the API shows only the name a mount was made with, and a tag may have moved to another
image or be gone since. So the steps before each call are:

1. Inspect the image. With a tag, it stays.
2. List all containers, in any state. When the list fails, the image stays.
3. When none has a mount of type `image`, call with the added tag.
4. When one has, whichever image it mounts, inspect again and call with the plain reference, so that the daemon's
   own check decides.

The `overlay2` store checks image mounts for both forms. On the containerd store two windows of a few milliseconds
remain, and no API call closes the first. Each needs somebody to start using a retired image at that moment:

- *Added tag:* a container that mounts the image, created between the list and the call, is not seen, and the image
  is deleted. On Engine 29.10.2 that container still starts and reads its mount, also after a restart, but the next
  one needs a pull. A container created *from* the image still makes the daemon refuse.
- *Plain reference, so only while some container mounts an image:* a tag of the same repository added between the
  second inspect and the call is deleted with the image, unless a container uses the image.

An image counts as removed only when the daemon reports it as deleted. When another reference keeps it, for
example a pull of the same digest from another repository, only the provider's reference goes.

### Burst guard, time budget and serialisation with ADR-006

Deletes share one host-wide guard: the never-started container `garm-dind-slot-prune` with
`role=dind-slot-prune` that ADR-006 defines. The name and role stay as they are, so providers of different versions
on one host agree on one guard. The round process creates it from the current top-level runner image (ADR-006's
slot paths keep using the DinD image; the name is the claim, and both are current images, so neither pins a
retired one). It adds a `guard-deadline` label: the daemon time after which the holder has certainly exited (the
round's 12 minute hard deadline from the guard's creation). The round takes the guard once, before its first
delete, and releases it by ID at the end.

**Recovery.** Any provider process that finds the guard past its `guard-deadline` removes it by ID, after
checking `managed=true` and `role=dind-slot-prune`. A guard without the label (created by ADR-006's paths or an
older version) keeps ADR-006's 45 minute stale age. Because the round runs detached, killing the provider process
that started it (for example GARM's `exec_timeout_seconds`) does not stop the round, and a round killed by other
means leaks the guard only until its deadline.

**Budget, from the absolute deadline.** Every limit is measured from the round's deadline `D`, not from when
deleting began, so a slow listing or probe shortens the delete phase instead of pushing it past `D`. With a 1
minute margin: a new wipe (a volume wipe or a slot GC wipe) starts only while `now ≤ D − 5.5 − 1` minutes, that is
within 5.5 minutes of the round's start; a new image removal only while `now ≤ D − 1` minute; a diagnostic prune
helper only while `now ≤ D − 3` minutes. The guard is therefore held for at most about 11 minutes and is always
released before `D`, which is its `guard-deadline`. While the round holds the guard, a DinD create whose slot scrub
needs a wipe falls back to a per-job data root (ADR-006, Amendments), so that fallback lasts at most one round. Per
round: at most 4 volume wipes and 2 image removals, run one after another, in random order, plus the slot GC's own
caps. Under hard pressure the volume cap rises to 8, still within the budget. Nothing in the round holds a GARM
lock: `ListInstances` and `CreateInstance` have returned long before.

**Overlapping rounds.** A round may still run when the next window's round starts. Deletes are serialised by the
guard. A round that does not get the guard writes its records and its result, and runs only the steps outside the guard:
it creates no tombstone, starts no wipe, slot or probe helper, and reports the newest stored probe instead of taking
its own. It logs `guard=busy`. Diagnostic prunes are claimed by their own 6 hour stamp, so two overlapping rounds
never both run them, and the leaked-helper reaper removes by ID and tolerates NotFound, so running it twice is
harmless.

### Disk probe and pressure

- **When.** In a round, when the last probe is older than `probe_interval_minutes` (default 15), and in every
  round while the level is soft or hard. A round is started for a due probe even when nothing else is due.
- **How.** One short helper from the runner image, with `NetworkMode=none`, which mounts a provider-owned probe
  volume (`garm-gc-probe-<16 hex of sha256(controller ID)>`, `resource=gc-probe`, no `cache`, no `instance-name`)
  and prints `stat -f` for `/` and for the volume mount: filesystem ID (`f_fsid`), block size, total and available
  blocks, total and free inodes. The result is stored on a never-started container
  `garm-gcprobe-<16 hex of sha256(controller ID)>-<window>` (create the new one, then remove older ones by ID),
  which `CreateInstance` reads for Q3.
- **Which filesystem decides.** The volume reading always counts. The `/` reading is the filesystem that holds
  container layers, but on overlay2 over XFS with a per-container `size` option it can report the helper's own
  project quota instead (fact 7), and the Engine API offers no known reliable way to see that option (`docker info`
  is not known to list a daemon's default storage options). The provider therefore compares `f_fsid` only: equal readings
  are one filesystem, counted once; a `/` reading whose `f_fsid` differs is treated per `layer_filesystem`:
  - `advisory` (default): logged with its numbers, and a WARN when it would be soft or hard on its own, but it
    sets no level. A quota cannot cause a false refusal.
  - `use`: counted like the volume reading. For hosts where layers live on a separate filesystem without a quota,
    which the operator knows.
  - `ignore`: not read.

  Overlay may report its own `f_fsid` rather than the upper filesystem's; then the two never compare equal, which
  `advisory` tolerates. Phase 1 records what each tested driver reports. (Amended 2026-12-21, under
  [Rollout](#rollout): the probe no longer relies on `f_fsid` alone.)
- **A failed create is a reading.** If the probe helper cannot be created because the daemon reports no space
  left on the device, the level is hard. Any other failure is `unknown`.
- **A disk with no space for the claim gets no round.** The claim is a container too, and it comes first. When the
  daemon has no space left for it, no round starts: nothing is measured, stored or reclaimed, in either mode, and
  the newest result stays the one from before the disk filled. Both image stores then answer the create with "no
  space left on device" (Engine 29.10.2). The round does not run without its claim, because the claim is what keeps
  two processes from running one at once. The caller says so at WARN instead: every `CreateInstance`, whose own
  create fails on that disk too, so GARM logs the warning with it; and `ListInstances` in the first 5 minute window
  of each hour, since nothing can be stored to say that an earlier call warned. `host-gc run` prints the cause and
  exits 3. An operator has to free the first space by hand: removing a volume works on such a disk, but on the
  classic store removing an image fails too, because it rewrites a file
  ([troubleshooting](../troubleshooting.md#the-disk-is-full-and-host-gc-cannot-run)).
- **Thresholds.** Free space is compared with `min(<percent> of the filesystem, <cap>)`, plus `job_reserve_gib`
  for each allocation whose claim network ([ADR-004](ADR-004-teardown-and-orphan-cleanup.md)) was created since
  the last probe. Allocations that already existed at the last probe have written into the reading, so they are
  not reserved for twice. Soft pressure is free space under the soft threshold or free inodes under
  `soft_free_inodes_percent`; hard pressure uses the hard values. A level ends only when free space rises above its
  threshold plus 5% of the filesystem, so it does not flap.
- **Unknown.** An unparseable or failed reading leaves the level unchanged for one more interval, then sets it
  to `unknown`, logged with its reason. `unknown` triggers no pressure-only deletion and never refuses a create.

Under pressure the round reclaims in this order: retired images first, because a removal needs no helper and a
helper's create may itself fail on a full disk; then superseded cache contents; then the slot GC's low-free-space
wipe of the largest idle slot (ADR-006); then, only if Q2 allows it, the least recently seen current caches.
Current caches in use, the current and kept images, and leased slots are never reclaimed.

### Configuration

```toml
[host_gc]
mode = "act"                      # "act" | "log" | "off"; the first release ships "log"
volume_grace_minutes = 30         # 25-1440; from the first superseded record
image_grace_hours = 24            # 1-720; from retirement
evidenced_image_grace_days = 7    # 1-90; images proven only by externals evidence
keep_previous_images = 1          # 0-3 per lineage
probe_interval_minutes = 15       # 5-1440; 0 turns the disk probe off
soft_free_percent = 20            # soft pressure: free < min(20% of the filesystem, soft_free_cap_gib)
soft_free_cap_gib = 50
hard_free_percent = 10            # hard pressure: free < min(10%, hard_free_cap_gib)
hard_free_cap_gib = 20
soft_free_inodes_percent = 10
hard_free_inodes_percent = 5
job_reserve_gib = 2               # per allocation created since the last probe
layer_filesystem = "advisory"     # how a separate `/` reading counts: "advisory" | "use" | "ignore"
hard_pressure_action = "log"      # Q3: "log" | "refuse"
evict_current_caches = "never"    # Q2: "never" | "pressure"
```

| Key | Default | Notes |
|---|---|---|
| `mode` | `act` (`log` in the first release) | `act` wipes and removes. `log` computes and logs the same decisions and writes only records. `off` skips the round, the probe and the records, and the cache GC returns to ADR-003's log-only behaviour. |
| `volume_grace_minutes` | `30` | The floor is `inflightCreateGrace` + 5 minutes (25), see "One constant sets the windows". |
| `image_grace_hours` | `24` | Measured from retirement, not pull or build time. |
| `evidenced_image_grace_days` | `7` | Longer, because externals evidence says the controller ran the image, not which lineage it belonged to or when it retired. |
| `keep_previous_images` | `1` | Retired images kept per lineage for rollback. |
| `probe_interval_minutes` | `15` | `0` disables the probe, and with it every pressure behaviour. |
| `*_free_percent`, `*_free_cap_gib` | above | The smaller of the two is the threshold, so a large disk is not held to a large percentage. |
| `*_free_inodes_percent` | `10`, `5` | Inodes run out first on hosts with many small files. |
| `job_reserve_gib` | `2` | Each new allocation writes a workspace and, in DinD modes, a data root. |
| `layer_filesystem` | `advisory` | Whether a `/` reading on a different filesystem from the volumes sets the pressure level. `use` only where no per-container `size` quota applies. |
| `hard_pressure_action` | `log` | Open question Q3. |
| `evict_current_caches` | `never` | Open question Q2. |

Not configurable, on purpose: the identity proofs, the tombstone, the move-then-delete wipe, non-force image
removal, the volume shell staying, the burst guard, the time budget and per-round caps, and ADR-006's slot scrub,
which runs whatever `mode` is because it is a correctness step, not housekeeping. Slot retention stays under
`[dind_cache]`. `[cache].stale_cache_eviction_days` stays log-only.

**`mode` rather than `enabled`.** `[dind_cache]` and `[status_report]` use a boolean or a zero value because they
have two states. Host GC has three that operators need: act, log the same decisions without acting (the first
release's default, and the way to inspect a host before letting it act), and off (the behaviour before this ADR).
A boolean plus a dry-run flag would allow a fourth, meaningless combination, so one enum is used.

**Relation to `[dind_cache].min_free_gib`.** `min_free_gib` (default 10) is ADR-006's last-moment check on the
create path: below it, the create's scrub wipes its slot and the largest idle one. The `[host_gc]` thresholds are
the round's earlier, host-wide levels. Keep `min_free_gib` at or below the hard threshold's absolute value (on a
200 GB disk: at most about 18 GiB with the defaults), so that the round reclaims first and the create path's wipe
remains a backstop rather than the usual way space is freed. The round logs a WARN when it is not.

### Observability

One INFO line per round, `host GC round`, with aggregate fields only (names at DEBUG). It is written to the
`[logging]` file when one is set, and stored on the round's result container in every case (see "Where the
operator sees it"):

- `mode`, `window`, `duration_ms`, `delete_ms`, `deadline_hit`, `guard` (`held`, `busy`, `not_needed`,
  `recovered`), `active_controllers`,
  `provider_entries`, `protection` (`ok`, `stale`, `incomplete`, `unpublished`), `reads` (`ok` or the failed read);
- `pressure` (`none`, `soft`, `hard`, `unknown`), `probe` (`fresh`, `cached`, `failed:<reason>`), per filesystem
  `fsid`, `free_bytes`, `total_bytes`, `free_inodes`, `total_inodes`, `used_by` (`volumes`, `layers`, `both`),
  `counts` (`yes` or `advisory`), and `build_cache_bytes`;
- volumes: `superseded`, `in_grace`, `wiped`, `wipe_skipped` with a reason count (`referenced`,
  `revalidation_failed`, `tombstoned`, `lock_busy`, `budget`, `cap`), `shells`, `cruft`, `inactive_controller`;
- images: `recorded`, `evidenced`, `retired`, `kept`, `removed`, `remove_refused`, `untouched` (unknown origin,
  never removed);
- slots: the slot GC's `probed` and `wiped` when it ran in this round;
- `records`, `tombstones` (held), `tombstones_released` (aborted or toolcache/pnpm done), `orphans_removed`
  (protection records), `housekeeping` (which of the leaked-helper reaper, diagnostic prune and slot GC ran), and
  the notices with their first and last times.

When a round could not start (no reaping init, or the binary could not be re-executed), the calling process
records the `no_reaper` (or `start_failed`) notice on a result container at most once per day, and logs it at
WARN, which reaches a file only when `[logging]` is set. An allocation that fails closed on a tombstone or on the
window check returns an error that names the volume and the tombstone's age; that error is what GARM logs.

The line is WARN under soft pressure and ERROR under hard pressure, and names the build cache when it holds more
than a quarter of the used space. When shells, unprovable volumes, volumes of inactive controllers or record
volumes exist, the line carries the operator command for them, as ADR-003's log does. A probe failure is logged
once per level change, not every round. Without a `[logging]` file these levels survive only as notices on the
result container, which is why phase 1 sets a log file on every test host.

### Security

- The round deletes only what the proofs above tie to this controller and to a config value that no live
  provider entry still selects. Cross-repository isolation is unaffected: wiping never mounts a volume into a job,
  and no runner starts on a volume while its wipe runs, or on an externals volume it looked up before the wipe.
- No input from a pool or a workflow reaches the round. `[host_gc]` is operator config only; `extra_specs` has no
  key for it.
- Helpers run with no network, a fixed command, and only the target volume mounted. They are `role=cache-helper`
  and reaped like the others.
- Removal is never forced, so the daemon's own reference checks are the last line for images, and no cache volume
  is ever removed, so the name race of facts 1 and 2 does not arise.
- Records, protection containers and tombstones are readable and writable by anyone with the host's Docker
  socket. Forging them can only shorten a grace or claim an origin; every deletion still requires the live checks
  (ownership, supersession against fresh protection, no references, non-force). Whoever holds the socket can
  delete anything anyway.
- `hard_pressure_action = "refuse"` makes free space an input to admission. It fails open on unknown readings
  and on readings that no round has renewed (Q3), so neither a broken probe nor rounds that stopped can stop CI.

## Consequences

- Superseded cache volumes become empty shells of a few kilobytes each instead of full volumes. Shells
  accumulate with salt and image changes, and are listed in the round's log with the command to remove them.
- Old runner and DinD images go away a day after an upgrade, except the kept ones per lineage. Images that were
  on the host before this feature are removed after a week only when an externals volume of this controller
  proves the controller ran them. Others, and every DinD image from before this feature or whose records were
  lost, are never removed automatically: the round counts them as `untouched`, lists them at DEBUG, and gives
  the command `docker image rm <reference>`. Operators of long-lived hosts should expect one manual pass.
- A removed provider entry, or a controller on an older provider version, keeps volume wipes off (log-only) until
  its records age out or it is upgraded. Image removal is unaffected unless it sets `allow_unpinned_*`.
- New provider-owned resources: per controller, one round stamp, one probe result container and one probe volume;
  per provider entry, one protection container; per wipe, one tombstone (removed at once on an abort or after a
  toolcache or pnpm wipe, held 30.5 minutes after an externals wipe); and record volumes that grow with config
  changes. Each round is a short-lived detached process of the provider binary.
- One probe helper every 15 minutes per controller, more under pressure, and wipe helpers when something is due.
- A volume wipe can make a create that raced it fail once and be retried by GARM. An externals create retried
  after the wipe passes, because its seed step sees the wipe's ID.
- Rounds need a reaping PID 1 where the provider runs, as the status watcher already does; without one the host
  gets no rounds (no probe, no wipes, no removals), keeps today's inline housekeeping, and records a daily notice.
- The existing housekeeping (leaked-helper reaper, stale and cruft logs, diagnostic prune) and ADR-006's slot GC
  leave both calls and run in the round, so a create no longer waits for up to 20 diagnostic prune helpers.
  ADR-004's orphan sweep and ADR-006's create-path scrub stay inline.
- Each call makes one more Engine API request (`GET /info`) than before, inside the 5 second observation bound.
- Operators who want the round's detail need a `[logging]` file; without one they read the newest result
  container (or `host-gc status`).
- ADR-003's sentence "cache volumes are never deleted automatically" stays true: their contents are emptied.
- The build cache stays the daemon's to delete. On hosts that build images, its limits are the daemon's
  `builder.gc` settings, which the provider recommends and reports on.

## Rollout

1. **Log only.** Ship the detached round with the moved housekeeping, the protection records, the record volumes,
   the probe, the build-cache reporting, the result container and the round's log line, with `mode = "log"` as
   the default. Every test host sets a `[logging]` file. On real hosts, over at least one runner image upgrade and
   one flavor change:
   - check that no current identity is ever counted as superseded, and that the probe reads the filesystems an
     operator expects;
   - measure the round's duration and its delete budget's headroom, on a slow disk as well as a fast one;
   - test ledger loss: drop every record volume and protection container mid-run and confirm that graces restart
     and nothing would be deleted early;
   - test two provider entries under one controller, with the same config file and with different files, and
     confirm the merge, the staleness fallback and the 24-hour expiry of a removed entry.
2. **Act behind the switch.** Add volume wipes and image removals for `mode = "act"`, with unit tests for every
   proof and race above. The implementation PR must pass these cases on a development daemon (the live gate),
   each with its expected outcome:
   - a host with pools only and a host with scale sets both complete rounds (the round is started from
     `CreateInstance` as well as `ListInstances`);
   - a long round does not delay scale-up: `ListInstances` and `CreateInstance` return within their 5 second
     observation bound while a round is wiping;
   - killing the provider process (and GARM's worker) mid-round leaves the round running, and killing the round
     itself leaves a guard that any process removes once its `guard-deadline` has passed;
   - a wipe aborted before moving (a running container uses the volume) removes its tombstone at once, and the
     next create of that volume succeeds;
   - a create racing an externals wipe fails closed, and GARM's retry succeeds once the wipe has finished,
     without waiting for the tombstone hold;
   - a wipe killed by its timeout leaves `.garm-trash` and whole entries only, and the next wipe or seed copes;
   - deleting every record volume and protection container mid-run causes no early wipe or removal;
   - two provider entries with different config files protect each other's identities, and after one entry is
     removed its identities stay protected until its records are no longer live;
   - an image an operator tagged, a provider image while `allow_unpinned_*` is set, and a digest-pulled image of
     other software (unknown origin) all stay;
   - a disk with space for the round's claim but not for the probe helper is reported as hard pressure; one with no
     space for the claim starts no round, and the call warns;
   - overlay2 on XFS with a per-container `size` option: the `/` reading is advisory and never sets the level;
   - a rollback to the previous runner image within `image_grace_hours` keeps it (it is current again) and
     needs no pull;
   - all of the above on the containerd image store and on the classic graph-driver store;
   - with a PID 1 that does not reap orphans (GARM in a container without `--init`), no round starts, the
     housekeeping runs inline as before, and the `no_reaper` notice is on the result container;
   - `CreateInstance` and `ListInstances` meet their 5 second observation bound while a diagnostic prune is due
     (the prune runs in the round, not in the call);
   - without a `[logging]` file, the round summary and a hard-pressure level are readable from the result
     container and `host-gc status`, and with `hard_pressure_action = "refuse"` the refused create's reason is in
     GARM's log;
   - a create held past `inflightCreateGrace` between its claim network and its runner's pin (for example by a
     paused daemon call in a test double, or a slow pull on the live gate) fails closed at the post-pin check and
     succeeds on retry.
3. **Default on.** Flip the default to `act` in a minor release, with matching updates to ADR-003, ADR-004,
   ADR-005, ADR-006 and `docs/config-reference.md`.
4. **Decide Q2 and Q3** with the pressure data the round has logged, under the conditions below.

Rollback is `mode = "log"` or `"off"`. Nothing the round does needs undoing: emptied volumes refill on use, and
removed images are pulled again.

**2026-12-10:** Phase 1 ran end to end against a live GARM from 2026-12-08 to 2026-12-09
([record](../live-gate-runs.md#host-gc-log-mode-adr-007-2026-12-08-to-2026-12-09)) and was released in `v0.2.15`.
That run found that the probe never reports `both`: it compares the filesystem ID of the helper's `/`, an
overlay mount whose ID differs per mount, with that of the probe volume. The pressure level is not affected. Of
the phase 1 checks above, rounds under pressure, on a slow disk and across a runner image upgrade and a flavor change are still
to be observed on real hosts. Phase 2 is proposed in pull request
[#111](https://github.com/TzuH-Hsu/garm-provider-docker/pull/111).

**2026-12-21:** Amends [Disk probe and pressure](#disk-probe-and-pressure): how the probe decides that `/` and the
probe volume share a filesystem ([#128](https://github.com/TzuH-Hsu/garm-provider-docker/issues/128)). Equal,
non-zero `f_fsid` values still count. When the IDs differ, the helper now also shows whether the two readings move
together. It makes eight empty directories in its own writable layer and reads both paths again after each, with one
`stat` process. The two are one filesystem (`both`) when block size, total and available blocks, and total and free
inodes were equal at two moments between which they changed. Everything else about the probe stands: a `/` reading
not shown to be on the volumes' filesystem is treated per `layer_filesystem`, as before.

What each signal returned for `/` inside a helper, on Docker Engine 29.10 and Linux 7.0 with loopback ext4, XFS and
btrfs, on the overlay2 graph driver and the containerd image store, with one disk and with two:

| Signal | Result |
|---|---|
| `f_fsid` | on overlay, an ID of its own that differs per mount, with one disk or two. By their sources, kernels before 6.6 pass the upper filesystem's ID through, and from 6.6 overlay's default `uuid=auto` gives a new overlay its own. Equal only on the vfs driver, where `/` is not an overlay |
| `st_dev`, and the device in `/proc/self/mountinfo` | an anonymous device of the overlay mount |
| `upperdir` in `/proc/self/mountinfo` | a path in the daemon's mount namespace, with no device. A mount between the data root and that path is not visible from the helper |
| device of the bind-mounted `/etc/hostname` | the data root's device, which is not where the containerd image store keeps layers |
| block and inode counts of `statfs` | those of the filesystem under the overlay: equal to the volume's with one disk, different with two |

Rejected: a bind mount of the daemon's data root into the helper. It shows every volume and container directory of
the host to an image that today sees none of them, and it still says nothing about layers under a separate
containerd root. A bind mount of only the helper's own upper directory would show the device, but it needs a second
container whose host path comes from the first one's output. The chosen check needs no mount, capability or host
path. Equal counts at a single moment were not enough, since two disks with the same content would match; a write
that reaches only one of them tells them apart.

It gives no answer, and so reports two filesystems as before, when the helper cannot write (a full disk), when
other writers change the counts between the two readings in nearly every pair, and on btrfs, whose counts follow a
write only after a commit. Not measured: XFS with a per-container `size` quota, whose `/` reports the quota's
total and so does not match; and kernels before 6.6.

## Open questions

**Q2: Should current caches ever be evicted for age or space?** Today only superseded caches are reclaimed. A
current cache that a repository stopped using keeps its space forever, and `stale_cache_eviction_days` only logs
it, by creation time, so it also flags caches in daily use.

- (a) Never. Simplest; disk use is bounded by the number of repositories, not by time.
- (b) Wipe current caches unused for N days. Needs a real last-use time. The round can record one: a cache volume
  mounted by any runner container, running or exited, is "seen" at that round, and exited runners stay until
  teardown, so a job is seen unless it starts and is removed within one round interval. Short, rare jobs can
  still be missed, which costs a cold cache.
- (c) Wipe the least recently seen current caches only under hard pressure, oldest first, until the level clears.

The default stays `never` until the tombstone wipe protocol and the record volumes are implemented and proven in
the rollout, because evicting a current cache races allocations that really use it, which superseded volumes do
not. After that, the recommendation is (c), with the last-seen time also replacing creation time in the existing
age log. A cold cache costs one slow job; a full disk costs every job. Time alone is a poor signal for a cache
that is cheap to keep when there is room.

**Q3: What does hard pressure do to new runners?** Reclamation runs either way.

- `log`: an ERROR line each round; creates continue. Running jobs may fail when the disk fills.
- `refuse`: `CreateInstance` fails with a clear error while the last probe says `hard` with a known reading, after
  a round has tried to reclaim. The error names the build cache when it is a large part of the cause. GARM
  retries, and jobs wait in the queue until space returns. Fails open on unknown readings, and a reading or a
  round result more than 34 minutes old counts as unknown.

The 34 minutes are two rounds' intervals plus two round deadlines. While rounds run, a hard reading is renewed by
every round, whatever `probe_interval_minutes` says, and the next reading is at most that far away: a call may come
only at the end of the next window, and a peer's round may hold the guard for its full deadline before the own
round runs. An older reading means that rounds have stopped, for example because `runner_image` now names an image
that only a create would pull, or because they die before they finish. Without the limit such a host would refuse
every create for ever.

The default stays `log` until the probe (filesystem choice, the `/` reading under a quota, the reserve) and the build-cache
reporting are implemented and have shown, in the log-only phase, that their readings are right. After that, the
recommendation is `refuse`. It is what the kubelet (disk pressure blocks new pods) and Buildkite (the pre-job
check fails the job) do, and a full disk breaks running jobs and can corrupt the daemon's state, which costs more
than a queued job. The risk is a misread threshold stopping CI on a healthy host, which those conditions are
there to rule out.

## Implementation notes

Points the implementation must get right, recorded here because review found them:

- **Read helper output before removal.** `runHelperContainer` (`gc.go`) removes the helper in a deferred force
  remove. The externals seed step's `.garm-wipe-id` line and the probe helper's `stat -f` output must be read
  from the helper's logs (stdout only, size-capped) after the wait returns and before that removal runs, for
  example through a callback beside `afterCreate`. A read failure fails the seed (the allocation retries) or makes
  the probe `unknown`.
- **Tombstone and window checks** live in `revalidateReferencedCaches` and in the seed and diagnostic-prune
  `afterCreate` hooks, with the hash taken over the resolved volume name.
- **One constant.** The tombstone hold, the minimum `volume_grace_minutes` and the post-pin window check are
  expressions of `inflightCreateGrace`, not literals.
- **Shared start code.** The round is started by the status watcher's detach path (`status_watch_unix.go`),
  factored so both use the same `Setsid`, environment allowlist and reaper check; only the fallback differs
  (the watcher runs in-process, the round falls back to today's inline housekeeping).
- **Moving housekeeping.** `runCacheGCThrottled` leaves `CreateInstance` (`create.go`) and `ListInstances`
  (`list.go`) only on the path where a round can start; with `mode = "off"` or without a reaping PID 1 it stays
  where it is. On the DinD slot work, `runDindSlotGC` moves with it; the create-path scrub does not.
- **The `[logging]` file is opened by the round process itself**, from the path in its request, with the same
  one-`O_APPEND`-write-per-record discipline as today (`internal/logging`), so concurrent writers do not tear lines.

## Alternatives considered

- **The ledger as labels on the cache-GC stamp.** The stamp is replaced by remove-then-create, so there is a
  moment without it; labels have no documented size limit to plan against; and a `docker container prune` loses
  it. Replaced by record volumes, which are create-once and survive a container prune.
- **A ledger volume with files**, read and written by a helper. It costs a helper start every round to read
  state that a label-filtered volume list returns in one call. Rejected.
- **Retirement records as one never-started container per volume or image.** Each would pin the image it was
  created from, and a record outliving its image would block that image's removal. Rejected.
- **Acting inline in `ListInstances`.** Pools call it only while cleaning up offline runners, so a host with pools
  only would almost never get a round; a scale set calls it every 5 minutes while holding the worker's lock that
  its scaling loop also needs, so a long round would block scale-up; and `exec_timeout_seconds`, if an operator
  sets it, kills the process mid-round. Rejected for the detached round process.
- **Acting inline in `CreateInstance`.** It would put helper starts and deletes on the path of a job. Rejected;
  `CreateInstance` only starts the detached round.
- **Running the round inline when PID 1 does not reap.** It brings back every problem of acting inline.
  Rejected; such hosts get no rounds, keep today's housekeeping and get a daily notice.
- **Reporting through GARM's per-instance fields.** A `ProviderFault` is overwritten by the next update of the
  instance, including the status callback's, and marks the runner faulty; instance status messages need the
  instance's callback token, exist only for JIT runners and vanish with the runner. Neither holds host state.
  Rejected.
- **Making `[logging].file` required when `[host_gc]` is on.** Every existing config would fail to load on
  upgrade, since `[host_gc]` defaults to on (`log`). Rejected for a notice and documentation.
- **A default log file.** There is no path the provider knows to be writable and kept: it may run in GARM's
  container, as GARM's user, with a read-only config directory. Rejected.
- **Keeping the existing housekeeping inline next to the round.** The diagnostic prune alone can start 20 helpers
  of up to 2 minutes in a create. Rejected; it moves into the round where rounds can run.
- **Protection keyed on `controller-id` alone.** Two provider entries of one controller would overwrite each
  other's sets. Rejected.
- **`statfs` in the provider process on the daemon's `DockerRootDir`.** Wrong when the provider is in a
  container, on another machine or outside the daemon's VM, and blind to a separate containerd root. Rejected.
- **Full `/system/df` for usage.** It sizes every volume (fact 8). Only `type=build-cache` is used.
- **Pruning the build cache under pressure.** The provider cannot prove ownership of a build cache record.
  Rejected; see "Who owns what".
- **Removing empty volume shells or record volumes.** Still a remove by name, or option (f). Rejected; an
  operator prune does it in one command.

## References

- ADR-001 (DinD topology), ADR-002 (runner images, flavors), ADR-003 (cache identity, post-pin revalidation,
  log-only GC, stamps), ADR-004 (ownership labels, claim networks, in-flight deadline), ADR-005 (config tiers),
  ADR-006 (slots, burst guard, slot GC). [`live-gate.md`](../live-gate.md) (two provider entries under one
  controller).
- Docker: [Prune unused Docker objects](https://docs.docker.com/engine/manage-resources/pruning/),
  [`docker image prune`](https://docs.docker.com/reference/cli/docker/image/prune/),
  [`docker volume prune`](https://docs.docker.com/reference/cli/docker/volume/prune/),
  [Build garbage collection](https://docs.docker.com/build/cache/garbage-collection/),
  [dockerd](https://docs.docker.com/reference/cli/dockerd/),
  [containerd image store](https://docs.docker.com/engine/storage/containerd/),
  [Engine API](https://docs.docker.com/reference/api/engine/).
- Moby, tag `docker-v29.9.2`:
  [`daemon/volume/service/store.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/volume/service/store.go),
  [`daemon/volume/service/service.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/volume/service/service.go),
  [`daemon/images/image_delete.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/images/image_delete.go),
  [`daemon/config/builder.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/config/builder.go),
  [`daemon/internal/builder-next/worker/gc.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/internal/builder-next/worker/gc.go),
  [`daemon/internal/builder-next/controller.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/internal/builder-next/controller.go),
  [`daemon/server/router/system/system_routes.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/server/router/system/system_routes.go);
  [`docker/go-units` `size.go`](https://github.com/docker/go-units/blob/master/size.go).
- containerd: [garbage collection and leases](https://github.com/containerd/containerd/blob/main/docs/garbage-collection.md).
- Linux: [`fs/overlayfs/super.c`, `ovl_statfs`](https://github.com/torvalds/linux/blob/v6.12/fs/overlayfs/super.c).
- Buildkite Elastic CI Stack:
  [`docker-low-disk-gc`](https://github.com/buildkite/elastic-ci-stack-for-aws/blob/d7fc07ba3f73aadc82558af4a9a727d434deff1e/packer/linux/base/conf/docker/scripts/docker-low-disk-gc),
  [`docker-gc`](https://github.com/buildkite/elastic-ci-stack-for-aws/blob/d7fc07ba3f73aadc82558af4a9a727d434deff1e/packer/linux/base/conf/docker/scripts/docker-gc),
  [`bk-check-disk-space.sh`](https://github.com/buildkite/elastic-ci-stack-for-aws/blob/d7fc07ba3f73aadc82558af4a9a727d434deff1e/packer/linux/stack/conf/bin/bk-check-disk-space.sh).
- GitLab Runner: [`clear-docker-cache`](https://gitlab.com/gitlab-org/gitlab-runner/-/blob/main/packaging/root/usr/share/gitlab-runner/clear-docker-cache),
  [Docker executor](https://docs.gitlab.com/runner/executors/docker/),
  [advanced configuration](https://docs.gitlab.com/runner/configuration/advanced-configuration/).
- GitHub ARC: [deploy runner scale sets](https://docs.github.com/en/actions/tutorials/use-actions-runner-controller/deploy-runner-scale-sets).
- Kubernetes: [garbage collection](https://kubernetes.io/docs/concepts/architecture/garbage-collection/),
  [kubelet config defaults](https://github.com/kubernetes/kubernetes/blob/master/pkg/kubelet/apis/config/v1beta1/defaults.go),
  [eviction defaults](https://github.com/kubernetes/kubernetes/blob/master/pkg/kubelet/eviction/defaults_linux.go).

Not verified: the cost of `GET /info` on a daemon with many images and containers, which every call now makes
(phase 1 measures it; the HTTP `Date` header of a response the call already makes is the fallback for the
daemon's time); the cost of `/system/df?type=build-cache` on a busy builder; whether any Engine API call reports
a daemon's default per-container `size` storage option (the design assumes none does, and `layer_filesystem`
defaults to `advisory` for that reason); what `f_fsid` overlay reports for a container's root on each driver (to
be recorded in phase 1); that pnpm restores, rather than fails on, a store with files missing (the wipe relies on
every partial pnpm store being valid); that a process re-executed with `Setsid` and released survives GARM's kill of the
caller on every supported way of running GARM (systemd unit, container), which the status watcher's tests cover
for its own case; and the current default of the Buildkite stack's free-space parameter in its CloudFormation
template (the script default is cited).

## Amendments

- **Dependency cache volumes (ADR-008 phase 1, experimental).** `deps` volumes are reclaimable cache volumes,
  emptied by a wipe helper like the others, and their tombstones release as soon as the helper is gone. A
  protection record of an entry with `[dep_cache]` enabled carries one `(generation, tier, rotate_days)` tuple per
  tier in its payload's `dep_cache` field; a record without them is byte-identical to one from a release without
  the feature, and the tuples' order does not change the fingerprint. A `deps` volume is protected only when its
  generation, tier and rotation are one live record's tuple, never assembled across records or tiers, its OS key
  is in the set or that record has a runner image of unknown OS (Protection records), and its epoch is the current
  or the next one at the round's daemon time. A volume whose identity
  labels are missing or cannot be parsed is protected. Each round logs one WARN when superseded `deps` volumes are
  not being emptied, keyed per repository, OS release, tier, generation, rotation and pool. Older releases ignore
  the unknown payload field and never treat a `deps` volume as superseded.
