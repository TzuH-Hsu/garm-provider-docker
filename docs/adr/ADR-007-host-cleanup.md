# ADR-007: Automatic Docker host space management

Status: Proposed

This is a design for a feature that is not implemented. Nothing here changes behaviour yet. If it is built, it
amends ADR-003 (superseded cache volumes are emptied, not only logged, and the post-pin revalidation gains a
reclaim check), ADR-004 (the cache-GC stamp carries a ledger, and two new resource names), ADR-005 (a new config
table) and ADR-006 (the burst guard becomes the host-wide guard for every large delete, and slot GC reports
through the same round).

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
used. The maintainer's ruling is that keeping the host's Docker environment within its disk is the provider's
job: automatic by default, with operator knobs.

Constraints carried over from the earlier decisions:

- **One-shot process, no state store.** Housekeeping piggybacks on `CreateInstance` and `ListInstances`
  ([ADR-003](ADR-003-cache-keying-and-lifecycle.md), Garbage collection). Mutual exclusion is a Docker name
  conflict, and time is a label on a never-started stamp container.
- **A volume's identity is its label set, not its name.** `VolumeRemove` is by name with no atomic
  label-qualified form, so an inspect-then-remove can delete a foreign volume that took the freed name. The
  provider never deletes a volume it cannot prove is its own, and never deletes a cache volume by name
  (ADR-003). This rule rests on how the Engine API works, not on the ADR, and it still holds.
- **Caches are shared across controllers on one host** (ADR-003): the lookup is by identity labels and does not
  filter on `controller-id`. One controller's "superseded" can be another controller's "current".
- **Flavors** ([ADR-002](ADR-002-runner-image-and-jit-delivery.md), [ADR-005](ADR-005-config-and-extra-specs-schema.md))
  select other runner images. The current cache GC compares externals volumes with the top-level `runner_image`
  only, so a flavor's externals volume is already logged as superseded while it is in use.
- **Grace is measured from creation today.** `last-used` records creation time, because labels cannot change.
  A cache created months ago that becomes superseded during an upgrade has no grace at all.
- **No unscoped deletion** ([ADR-004](ADR-004-teardown-and-orphan-cleanup.md)): no `docker system prune`, no
  prune without the provider's labels.

## What Docker supports

Checked against the Docker documentation and the Moby source for the Engine 29 line (tag `docker-v29.9.2`
where a file is cited), and against the BuildKit integration on Moby's default branch.

1. **Volumes are removed by name, and an in-use volume is refused.** The volume service returns a conflict
   when the volume is still referenced
   ([`service.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/volume/service/service.go)). There is no
   remove-if-labels form. Local volume labels cannot be changed after creation; the Engine API's volume update
   applies to cluster volumes only ([Engine API](https://docs.docker.com/reference/api/engine/)).
2. **Volume prune is label-scoped, has no age filter, and runs one at a time.** It accepts `label`, `label!` and
   `all` ([`docker volume prune`](https://docs.docker.com/reference/cli/docker/volume/prune/)); named volumes
   need `--all` since API 1.42. A second concurrent prune fails with "a prune operation is already running"
   (the atomic flag in `service.go` above). It skips volumes a container uses
   ([Prune unused Docker objects](https://docs.docker.com/engine/manage-resources/pruning/)).
3. **Image removal without force refuses shared or referenced images.** Removing a reference untags it. Deleting
   an image by ID without force fails on a soft conflict (a stopped container uses it, or it has more than one
   reference) and always on a hard conflict (a running container uses it)
   ([`image_delete.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/images/image_delete.go)).
4. **Image prune is too coarse.** `docker image prune -a` removes every image no container references, and its
   `until` filter compares the image's creation time, not when it was pulled or last used
   ([`docker image prune`](https://docs.docker.com/reference/cli/docker/image/prune/)).
5. **The daemon already garbage-collects its build cache.** Builder GC is on unless `builder.gc.enabled` is
   `false` ([`config/builder.go`](https://github.com/moby/moby/blob/master/daemon/config/builder.go)). With no
   explicit policy, the defaults are derived from the size of the disk holding the data root: reserved space 10%,
   maximum used space 80%, minimum free space 20%, unused records dropped after 60 days, and a separate 48-hour
   rule for temporary local sources
   ([`worker/gc.go`](https://github.com/moby/moby/blob/master/daemon/internal/builder-next/worker/gc.go)).
   Operators tune it in `daemon.json` with `builder.gc.defaultReservedSpace`, `defaultMaxUsedSpace`,
   `defaultMinFreeSpace` or an explicit `policy` list
   ([dockerd](https://docs.docker.com/reference/cli/dockerd/),
   [Build garbage collection](https://docs.docker.com/build/cache/garbage-collection/)). Build cache records carry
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
   daemon inside a VM, where a `statfs` in the provider's own process would measure the wrong filesystem.
8. **`/system/df` computes sizes.** Its volume usage passes `calcSize(true)` for every local volume
   (`LocalVolumesSize` in `service.go` above), so the provider does not call it on a schedule.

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
- **(d) Empty superseded volumes in place, remove recorded images, and measure disk pressure from the daemon's
  side.** The volume shell stays, so no remove by name happens. Images are removed by the exact reference the
  provider pulled, without force. Chosen.
- **(e) Recycle the host** (GitLab's `MaxBuilds`, ephemeral VMs). Out of scope: the provider runs on a host it
  does not own.

## Decision

Adopt option (d). One round of host GC runs inside the existing throttled cache-GC pass. It cleans:

| What | When | How | Never |
|---|---|---|---|
| Superseded toolcache, pnpm and externals volumes | superseded for every active controller, for 30 minutes since first recorded as superseded | content wipe by a pinned, revalidated helper | the volume itself; diagnostic-log volumes (ADR-003 retention); DinD slots |
| Runner and DinD images the provider pulled | retired for 24 hours, not among the newest retired images kept for rollback, unused | non-force removal of the recorded digest reference | images the provider did not record; images with other references |
| DinD slots | ADR-006's rules (idle, quarantined, low free space) | ADR-006's slot GC, unchanged | outside ADR-006 |
| Build cache | not cleaned | left to the daemon's builder GC (fact 5) | — |
| Unprovable cache-named volumes, empty volume shells | not cleaned | logged with an operator command | — |

Build cache stays with the daemon: its records carry no ownership label, so pruning it would be unscoped
deletion, and jobs never build on the host daemon (they have no host socket; DinD builds live in the sidecar's
data root). The round reports when the host is under pressure, and `docs/hosts.md` will recommend setting
`builder.gc` limits on hosts that also build images.

### Identity proofs

A volume wipe needs all of these, checked in this order:

1. **Ownership.** `managed=true`, `cache=true`, a `cache-kind` of `toolcache`, `pnpm` or `externals`, and
   `controller-id` equal to this controller. A controller only reclaims volumes it created, even though other
   controllers may use them.
2. **Superseded for everyone.** The volume's identity is not in the *protection set* of any active controller
   (see the ledger). A protection set lists the identities a controller's current config can select: its
   `generation`, its `pnpm_major`, the OS keys of the top-level and every flavor's runner image, and the content
   IDs of those images. A toolcache volume is protected when its generation and OS key are both listed, a pnpm
   volume when its major and OS key are, an externals volume when its image digest is. If any active controller
   has no fresh, complete protection set, no volume is wiped in that round.
3. **Past the retirement grace.** The ledger records when the volume was first seen superseded. The wipe waits
   `volume_grace_minutes` (default 30) from that time, never from creation. 30 minutes exceeds the 20 minute
   in-flight create deadline ([ADR-004](ADR-004-teardown-and-orphan-cleanup.md)), so a create that started with
   the old config has finished or been abandoned. A volume that stops being superseded (an operator rolled a salt
   back) loses its record, and its grace starts again if it is superseded later.
4. **Pinned, revalidated, unreferenced.** The wipe helper's create pins the volume. The provider then re-inspects
   it and requires the same identity labels and the same `CreatedAt` as the listing, and lists containers that
   reference it: anything other than the helper aborts the wipe. This is ADR-003's post-pin pattern, already used
   by the diagnostic-log prune.

An image removal needs all of these:

1. **Recorded.** The image is in this controller's image history in the ledger: an image ID that one of its
   configured references (`runner_image`, a flavor's `runner_image`, `dind_image`) resolved to, with that exact
   digest reference. Images pulled before this feature, by an operator or by another tool, are not recorded and
   are never removed. The round counts them in its log line.
2. **Retired.** Its lineage (the config key it came from: `runner_image`, `flavor:<name>` or `dind_image`) now
   resolves to a different image, recorded with the time it was first seen retired. It has been retired for
   `image_grace_hours` (default 24).
3. **Not kept.** The newest `keep_previous_images` retired images of each lineage (default 1) are kept, so a
   rollback needs no pull.
4. **Not protected.** No active controller lists the image ID in its protection set.
5. **No other origin.** `RepoTags` is empty and every `RepoDigests` entry is a reference the history recorded.
   An image someone tagged is left alone.
6. **Unused, by the daemon's own check.** The removal is `ImageRemove(<recorded digest reference>, force=false,
   prune-children=true)`. A container in any state, including a stamp or an exited runner awaiting teardown,
   makes the daemon refuse it (fact 3), and the round tries again later.

### The ledger: where retirement times and image history live

There is no state store, and labels cannot change, so the ledger is carried on the cache-GC throttle stamp
(`garm-cachegc-stamp-<16 hex of sha256(controller ID)>`, ADR-004), which a round already replaces. The ledger is a
set of labels on that never-started container:

| Label | Value |
|---|---|
| `garm.docker/gc-ledger` | format version, `1` |
| `garm.docker/gc-protect` | compact JSON of this controller's protection set, plus `complete=false` when an image could not be inspected this round |
| `garm.docker/gc-vol.<16 hex>` | `<first-superseded RFC3339>\|<retiring or reclaimed>`; the key hashes the volume name and its `CreatedAt`, so a new volume that reuses a name is a new entry |
| `garm.docker/gc-img.<16 hex of image ID>` | `<lineage>\|<digest reference>\|<first-configured>\|<retired-at or ->` |
| `garm.docker/gc-probe` | time, status (`ok` or `unknown` with a reason) and pressure level of the last disk probe, and when that level began |

The ledger holds at most 256 entries. An entry is dropped when its volume no longer exists or no longer matches,
or when its image is gone. If the ledger is full, new retirements are not recorded that round and the round logs
it, which only delays reclamation.

**Update.** The stamp is already replaced by ID when it expires, and a create of the same name is the atomic
claim. A process reads the expired stamp's ledger, computes the next ledger from it and what it lists, and claims
the round by removing the old stamp by ID and creating the new one with that ledger. Only the process whose
remove and create both succeed runs the round. After acting, the winner replaces its own stamp once more, by ID
and with the same `created-at`, to record outcomes (`reclaimed`, removed images). No peer can claim during the
interval, so the only race is a peer that finds no stamp in the moment between that remove and create; it then
starts from an empty ledger, which is the loss case below.

**Loss is safe.** `docker container prune`, a manual removal or a downgrade drops the ledger. Every retirement
then starts its grace again, images lose their history and are no longer removed, and an emptied volume may be
wiped once more (an empty wipe). Nothing is deleted early. The stamp references the current runner image, as
stamps do today, so it never pins a retired one.

**Active controllers.** A controller is active when a managed container labelled with its `controller-id` was
created in the last 24 hours. A live controller recreates its stamps every few minutes. A controller whose binary
predates this ADR has stamps but no `gc-protect` label, so the host's volume wipes stay off until it is upgraded
or gone, and the round says so. A removed controller stops being active a day later.

### Coordination with allocations

A superseded identity is selected by no current config of any active controller, and the grace outlasts any
create that started before the change, so in normal operation no allocation reaches a volume being wiped. The
protocol does not rely on that alone:

- **The wipe helper is the claim.** It is named `garm-reclaim-<16 hex of sha256(volume name)>`, so a second wipe
  of the same volume gets a 409, and it carries `role=cache-helper` and no `instance-name`, so the leaked-helper
  reaper removes it if its provider dies.
- **Every cache mount checks for it.** ADR-003's post-pin revalidation (the runner create, the externals seed
  helper and the diagnostic prune helper) also inspects that name and fails closed if a reclaim helper exists.
  The allocation rolls back and GARM retries.
- **Why it is enough.** Both sides create first and check second. If the allocation pins before the wipe's
  reference check, the wipe sees the reference and aborts. Otherwise the reclaim helper already exists when the
  allocation checks, and the allocation aborts. A volume found after the wipe is empty but valid: a toolcache or
  pnpm store starts cold, and an externals volume without `.garm-seeded` is seeded again.
- **Order inside the wipe.** For externals the helper takes the seed's `flock`, removes `.garm-seeded` first,
  then the rest. Every wipe runs `find <dir> -mindepth 1 -delete` in a container with `NetworkMode=none`, only
  the target volume mounted, a provider-written command, and a timeout.

### Burst guard and serialisation with ADR-006

Large deletes share one host-wide guard: the never-started container `garm-dind-slot-prune` with
`role=dind-slot-prune` that ADR-006 defines. The name and role stay as they are, so a host running providers of
different versions agrees on one guard. A round takes it once, before its first wipe or removal, and releases it
by ID at the end. The provider creates it from whichever provider image is present, since it never starts; a
stale guard is reaped after 45 minutes as in ADR-006. A round that cannot get the guard does no deletes, still
updates its ledger, and logs `guard=busy`. The slot GC, the slot scrub's cap and wipe paths and this round
therefore never delete at the same time, on any controller.

Per round: at most 4 volume wipes and 2 image removals, in random order, so a backlog is worked through over
several rounds. Under hard pressure the volume cap rises to 8.

### Triggers

- **The existing cache-GC round** (at most every 5 minutes per controller, on `CreateInstance` and
  `ListInstances`) updates the ledger and does the wipes and removals that are due. A round with nothing due
  costs a few list calls.
- **A disk probe** runs in a round when the last probe is older than `probe_interval_minutes` (default 15). It is
  one short helper from the runner image, with `NetworkMode=none`, which mounts a small provider-owned probe
  volume (`garm-gc-probe-<16 hex of sha256(controller ID)>`, labelled `managed`, `controller-id`,
  `resource=gc-probe`, no `cache` and no `instance-name`) and prints `stat -f` for `/` and for the volume mount:
  block size, total and available blocks, total and free inodes. Per fact 7 that is the filesystem for container
  layers and images and the one for volumes, measured from the daemon's side. The lower reading of the two
  decides. If both mounts report one filesystem, it counts once.
- **Pressure.** Each filesystem is compared with a threshold of
  `min(<percent> of its size, <cap>) + job_reserve_gib x <active allocations on the host>`, where active
  allocations are the claim networks of every controller ([ADR-004](ADR-004-teardown-and-orphan-cleanup.md)).
  Soft pressure is free space under the soft threshold or free inodes under `soft_free_inodes_percent`; hard
  pressure uses the hard values. A level ends only when free space rises above its threshold plus 5% of the
  filesystem, so the level does not flap.
- **Under soft pressure** the probe runs in every round and the round's line is a warning. What is reclaimed
  does not change: graces and caps still apply.
- **Under hard pressure** the volume cap rises, the round asks the slot GC for ADR-006's low-free-space wipe of
  the largest idle slot, and the Q2 and Q3 behaviour below applies.
- **An unknown reading** (the helper cannot run, the output does not parse, the image is absent) is logged with
  its reason, leaves the pressure level unchanged for one more probe interval, then sets it to `unknown`.
  `unknown` triggers no pressure-only deletion and never refuses a create.

Reclamation order under pressure: superseded cache contents, then retired images beyond the kept ones, then
idle DinD slots, then (only if Q2 allows it) least recently used current caches. Current caches in use, the
current and kept images, and leased slots are never reclaimed.

### Configuration

```toml
[host_gc]
mode = "act"                    # "act" | "log" | "off"; the first release ships "log"
volume_grace_minutes = 30       # 25-1440; wipe superseded cache volumes this long after first seen superseded
image_grace_hours = 24          # 1-720; remove a retired image this long after it was retired
keep_previous_images = 1        # 0-3 per lineage
probe_interval_minutes = 15     # 5-1440; 0 turns the disk probe off
soft_free_percent = 20          # soft pressure: free < min(20% of the filesystem, soft_free_cap_gib)
soft_free_cap_gib = 50
hard_free_percent = 10          # hard pressure: free < min(10%, hard_free_cap_gib)
hard_free_cap_gib = 20
soft_free_inodes_percent = 10
hard_free_inodes_percent = 5
job_reserve_gib = 2             # added to each threshold per active allocation on the host
hard_pressure_action = "log"    # Q3: "log" | "refuse"
evict_current_caches = "never"  # Q2: "never" | "pressure"
```

| Key | Default | Notes |
|---|---|---|
| `mode` | `act` (`log` in the first release) | `act` wipes and removes. `log` computes and logs the same decisions and changes nothing but the ledger. `off` skips the round and the probe, and the cache GC returns to ADR-003's log-only behaviour. |
| `volume_grace_minutes` | `30` | The floor of 25 keeps it above the in-flight create deadline. |
| `image_grace_hours` | `24` | Measured from retirement, not pull or build time. |
| `keep_previous_images` | `1` | Retired images kept per lineage for rollback. |
| `probe_interval_minutes` | `15` | `0` disables the probe, and with it every pressure behaviour. |
| `*_free_percent`, `*_free_cap_gib` | above | The smaller of the two is the threshold, so a large disk is not held to a large percentage. |
| `*_free_inodes_percent` | `10`, `5` | Inodes run out first on hosts with many small files. |
| `job_reserve_gib` | `2` | Space kept per running or starting allocation, since each writes a workspace and, in DinD modes, a data root. |
| `hard_pressure_action` | `log` | Open question Q3. |
| `evict_current_caches` | `never` | Open question Q2. |

Not configurable, on purpose: the identity proofs, non-force image removal, the volume shell staying, the burst
guard, the per-round caps, and ADR-006's slot scrub, which runs whatever `mode` is because it is a correctness
step, not housekeeping. Slot retention stays under `[dind_cache]`. `[cache].stale_cache_eviction_days` stays
log-only.

### Observability

One INFO line per round, `host GC round`, with aggregate fields only (names at DEBUG):

- `mode`, `duration_ms`, `guard` (`held`, `busy`, `not_needed`), `active_controllers`, `protection`
  (`complete` or the reason it is not);
- `pressure` (`none`, `soft`, `hard`, `unknown`), `probe` (`fresh`, `cached`, `failed:<reason>`), and per
  filesystem `free_bytes`, `total_bytes`, `free_inodes`, `total_inodes`;
- volumes: `superseded`, `in_grace`, `wiped`, `wipe_skipped` with a reason count (`referenced`,
  `revalidation_failed`, `claimed`, `cap`), `shells`, `cruft`;
- images: `recorded`, `retired`, `kept`, `removed`, `remove_refused`, `unrecorded`;
- slots: the slot GC's `probed` and `wiped` when it ran in this round;
- `ledger_entries`, `ledger_full`.

The line is WARN under soft pressure and ERROR under hard pressure. When shells or unprovable volumes exist, the
line carries the operator command for them, as ADR-003's log does. A probe failure is logged once per level
change, not every round.

### Security

- The round deletes only what the identity proofs above tie to this controller and to a config value that no
  active controller still selects. Cross-repository isolation is unaffected: wiping never mounts a volume into a
  job, and a job never mounts a volume that is being wiped.
- No input from a pool or a workflow reaches the round. `[host_gc]` is operator config only; `extra_specs` has no
  key for it.
- Helpers run with no network, a fixed command, and only the target volume mounted. They are `role=cache-helper`
  and reaped like the others.
- Removal is never forced, so the daemon's own reference checks are the last line for images, and the volume is
  never removed, so the name race of fact 1 does not arise.
- The ledger is readable and writable by anyone with the host's Docker socket. Forging it can only shorten a
  grace or invent an image history entry; every deletion still requires the live checks (ownership, supersession
  against current configs, no references, non-force). Whoever holds the socket can delete anything anyway.
- `hard_pressure_action = "refuse"` would make free space an input to admission. It fails open on unknown
  readings, so a broken probe cannot stop CI.

## Consequences

- Superseded cache volumes become empty shells of a few kilobytes each instead of full volumes. Shells
  accumulate with salt and image changes, and are listed in the round's log with the command to remove them.
- Old runner and DinD images go away a day after an upgrade, except the kept ones per lineage. Images on the
  host before the upgrade that adds this feature are not recorded, so they stay until an operator removes them;
  the round counts them.
- A host with a controller that runs an older provider gets image removal but no volume wipes until that
  controller is upgraded.
- One probe helper every 15 minutes per controller, and wipe helpers when something is due.
- One more provider-owned resource per controller (the probe volume), and more labels on the cache-GC stamp.
- ADR-003's sentence "cache volumes are never deleted automatically" stays true: their contents are emptied.
- The build cache is not managed by the provider. On hosts that build images, its limits are the daemon's
  `builder.gc` settings.

## Rollout

1. **Log only.** Ship the ledger, the protection sets, the probe and the round's log line with `mode = "log"` as
   the default. Check on real hosts, over at least one runner image upgrade and one flavor change, that no current
   identity is ever counted as superseded and that the probe reads the filesystems an operator expects.
2. **Act behind the switch.** Add volume wipes and image removals for `mode = "act"`, with unit tests for every
   proof and every race above, and live tests on a development daemon: a superseded externals volume is emptied
   and re-seeded on next use; a flavor's externals volume is never touched; a retired image is removed after the
   grace while the previous one stays; an image an operator tagged stays.
3. **Default on.** Flip the default to `act` in a minor release, with matching updates to ADR-003, ADR-004,
   ADR-005, ADR-006 and `docs/config-reference.md`.
4. **Decide Q2 and Q3** with the pressure data the round has logged, and change their defaults if the decision
   says so.

Rollback is `mode = "log"` or `"off"`. Nothing the round does needs undoing: emptied volumes refill on use, and
removed images are pulled again.

## Open questions

**Q2: Should current caches ever be evicted for age or space?** Today only superseded caches are reclaimed. A
current cache that a repository stopped using keeps its space forever, and `stale_cache_eviction_days` only logs
it, by creation time, so it also flags caches in daily use.

- (a) Never. Simplest; disk use is bounded by the number of repositories, not by time.
- (b) Wipe current caches unused for N days. Needs a real last-use time. The round can record one in the ledger:
  a cache volume mounted by any runner container, running or exited, is "seen" at that round, and exited runners
  stay until teardown, so a job is seen unless it starts and is removed within one GC interval. Short, rare jobs
  can still be missed, which costs a cold cache.
- (c) Wipe the least recently seen current caches only under hard pressure, oldest first, until the level clears.

Recommendation: (c), with the last-seen time also replacing creation time in the existing age log. A cold cache
costs one slow job; a full disk costs every job. Time alone is a poor signal for a cache that is cheap to keep
when there is room. Until decided, the default is `never`.

**Q3: What does hard pressure do to new runners?** Reclamation runs either way.

- `log`: an ERROR line each round; creates continue. Running jobs may fail when the disk fills.
- `refuse`: `CreateInstance` fails with a clear error while the level is `hard` and the reading is known, after
  the round has tried to reclaim. GARM retries, and jobs wait in the queue until space returns. Fails open on
  unknown readings.

Recommendation: `refuse` as the default once phase 3 ships, `log` before. It is what the kubelet (disk pressure
blocks new pods) and Buildkite (the pre-job check fails the job) do, and a full disk breaks running jobs and can
corrupt the daemon's state, which costs more than a queued job. The risk is a misread threshold stopping CI on a
healthy host, which the log-only phase is there to rule out.

## Alternatives considered

- **A ledger volume with files**, read and written by a helper. It survives `container prune`, but costs a helper
  start every round to read state that labels give in one inspect call. Rejected.
- **Retirement records as one never-started container per volume or image.** Each would pin the image it was
  created from, and a record outliving its image would block that image's removal. Rejected.
- **`statfs` in the provider process on the daemon's `DockerRootDir`.** Wrong when the provider is in a
  container, on another machine or outside the daemon's VM, and blind to a separate containerd root. Rejected.
- **`/system/df` for usage.** It sizes every volume (fact 8). Kept for one-off diagnostics only.
- **Pruning the build cache under pressure.** Unscoped: the records carry no ownership. Rejected; see Decision.
- **Removing empty volume shells.** Still a remove by name. Rejected; an operator prune does it in one command.

## References

- ADR-001 (DinD topology), ADR-002 (runner images, flavors), ADR-003 (cache identity, post-pin revalidation,
  log-only GC, stamps), ADR-004 (ownership labels, claim networks, in-flight deadline), ADR-005 (config tiers),
  ADR-006 (slots, burst guard, slot GC).
- Docker: [Prune unused Docker objects](https://docs.docker.com/engine/manage-resources/pruning/),
  [`docker image prune`](https://docs.docker.com/reference/cli/docker/image/prune/),
  [`docker volume prune`](https://docs.docker.com/reference/cli/docker/volume/prune/),
  [Build garbage collection](https://docs.docker.com/build/cache/garbage-collection/),
  [dockerd](https://docs.docker.com/reference/cli/dockerd/),
  [containerd image store](https://docs.docker.com/engine/storage/containerd/),
  [Engine API](https://docs.docker.com/reference/api/engine/).
- Moby: [`daemon/volume/service/service.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/volume/service/service.go),
  [`daemon/images/image_delete.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/images/image_delete.go),
  [`daemon/config/builder.go`](https://github.com/moby/moby/blob/master/daemon/config/builder.go),
  [`daemon/internal/builder-next/worker/gc.go`](https://github.com/moby/moby/blob/master/daemon/internal/builder-next/worker/gc.go).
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

Not verified: the cost of `/system/df` on a real host (fact 8 is from the source, not a measurement); whether the
Engine API limits the size of container labels (none is documented, which is why the ledger is capped); the
current default of the Buildkite stack's free-space parameter in its CloudFormation template (the script default
is cited); and the Moby default-branch files cited for builder GC, which may differ in the Engine 29 release a
host runs.
