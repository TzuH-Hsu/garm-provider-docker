# Live gate: recorded runs

Each section below records one run of the [live gate](live-gate.md), newest
first. A record says what that run covered and nothing more, and it is not
rewritten when the gate changes, so read it with the revision of the script it
ran. The script is `scripts/live-gate.sh` from 950607f on and was
`scripts/demo-m0.sh` at every earlier commit recorded here, so use the path of
that commit to read it, for example `git show 92d6c85:scripts/demo-m0.sh`.

| Run | Date | Runner image | `verify`, `none` | `verify`, `--dind` | `verify`, `--pool --non-jit` | `postjob` | Script at |
|---|---|---|---|---|---|---|---|
| [DinD image cache (ADR-006)](#dind-image-cache-adr-006-2026-12-06-to-2026-12-07), local provider builds of `feat/dind-slot-trust` from 7c99dfd to 2d0a498 and runner image built from 7c99dfd; the cache cases were dispatched by hand | 2026-12-06 to 2026-12-07 | Ubuntu 26.04, not digest-pinned | not run | 59 PASS, with mirror, without the cache | not run | all PASS | 7c99dfd |
| [`main` at c409929](#main-at-c409929-2026-12-03), local provider build with Go 1.27.4 and runner image built from the checkout, GARM v0.2.2 | 2026-12-03 | Ubuntu 26.04, not digest-pinned | 28 PASS | 59 PASS, with mirror | 30 PASS | all PASS | c409929 |
| [`feat/job-started-hooks` at 85c5542](#featjob-started-hooks-at-85c5542-2026-11-10), local provider build with Go 1.27.3 and runner image built from the branch | 2026-11-10 | Ubuntu 26.04, not digest-pinned | 28 PASS | not run | not run | not run | 85c5542 |
| [`main` at 950607f](#main-at-950607f-2026-11-09), local provider build with Go 1.27.3 and runner image built from the checkout | 2026-11-09 | Ubuntu 26.04, not digest-pinned | 28 PASS | 59 PASS, with mirror | 30 PASS | all PASS | 950607f |
| [`main` at 4146fa1](#main-at-4146fa1-2026-11-07), local build with Go 1.27.3 | 2026-11-07 | Ubuntu 26.04 | 28 PASS | 59 PASS, with mirror | not run | all PASS | 4146fa1 |
| [`main` at 0540477](#main-at-0540477-2026-11-07), local build, the code for `v0.2.9` | 2026-11-07 | Ubuntu 26.04 | 28 PASS | 59 PASS, with mirror | not run | all PASS | 0540477 |
| [`main` at 1b9320c](#main-at-1b9320c-2026-11-01), local build, first run with the container job | 2026-11-01 | Ubuntu 26.04 | 28 PASS | 59 PASS, with mirror | not run | all PASS | 1b9320c |
| [`v0.2.5`](#v025-2026-10-27) release asset | 2026-10-27 | Ubuntu 26.04 | 28 PASS | 58 PASS, with mirror | not run | 1 PASS, 1 FAIL per run: a false positive in the script, not a leak | e4a37fd |
| [`v0.2.4`](#v024-2026-10-12) release | 2026-10-12 | Ubuntu 26.04 | 28 PASS | 53 PASS | not run | all PASS | 0cf2a76 |
| [`v0.2.3`](#v023-2026-10-12) release | 2026-10-12 | Ubuntu 24.04 and 26.04 | 28 PASS on each | 50 PASS, 26.04 only | not run | all PASS | 92d6c85 |
| `v0.2.2` release (see [Earlier runs](#v023-2026-10-12)) | not recorded | not recorded | 28 PASS | 50 PASS | not run | not recorded | efe5014 |
| `v0.2.1` release (see [Earlier runs](#v023-2026-10-12)) | not recorded | not recorded | 26 PASS | 48 PASS | not run | not recorded | fa4351c |

Every `verify` above had 0 FAIL. Counts grow as the gate gains checks, so they
compare only between runs of the same revision:

- `v0.2.0` is the recorded failing baseline: it does not work against GARM
  v0.2.x (see "First attempt failed" under `v0.2.3`).
- `v0.2.1` fails the IPv6 checks added for `v0.2.2`.
- `v0.2.2` ran the revision before `--runner-image` existed, `v0.2.3` the one
  before the shared network namespace and published-port checks, `v0.2.4` the
  one before the registry mirror check, and `v0.2.5` the one before the
  container job.
- No published release asset was run at 950607f, 4146fa1, 0540477 or 1b9320c,
  so those four results do not cover one.
- 950607f is the first run that covers the non-JIT registration path, and the
  first that dispatches through a pool. Older rows never ran
  `--pool --non-jit`, because the gate had no such variant, so their cell in
  that column reads "not run".
- 85c5542 is the head of the job-started hook change, merged as df1d0fc with
  the same tree. That run used the script only for its preflight and the
  `none` `verify` of one runner. The job-hook cases were dispatched by hand,
  so they are not part of the script's `verify` counts. No published release
  asset or image was run at 85c5542.
- c409929 is the first recorded run against GARM v0.2.2. Every earlier row ran
  against GARM v0.2.1. No published release asset or image was run at
  c409929.
- The ADR-006 run is a gate of the DinD image cache, case by case like
  85c5542. Its `--dind` `verify` ran on a scale set without the cache, as a
  regression check; the cache cases are not part of the script's counts. Its
  provider build changed during the run as bugs were fixed, and the record
  lists the build of each case. The last build, 2d0a498, is not the released
  code: see What was released in that record. No published release asset or
  image was run.
- The Ubuntu 24.04 image has not been gated since `v0.2.3`.

After the records come the [known upstream issue](#known-upstream-issue) they
refer to and [what is still unverified](#still-unverified).

## DinD image cache (ADR-006), 2026-12-06 to 2026-12-07

The DinD image cache from #107 and its trusted-ref check from #108
([ADR-006](adr/ADR-006-dind-image-cache.md)) have been run end to end against
a live GARM with local builds of the `feat/dind-slot-trust` branch, on the
Ubuntu 26.04 image, from 2026-12-06 to 2026-12-07. This run covers the slot
lease and scrub, `retain`, the size cap, slot contention and squatting, low
free space, the trusted-ref check, failure injection, the idle GC, a
downgrade, and a DinD scale set without the cache as a regression check. The
Ubuntu 24.04 image was not part of this run.

The script ran in source mode with a pre-built binary for its preflight and for
one `--dind` `verify` and `postjob` on a scale set without the cache. Every
other case was a job of a temporary workflow in the test repository,
dispatched by hand to one of two scale sets: one with
`{"flavor":"dind","dind_mode":"privileged-sidecar","dind_cache":true}` and one
without `dind_cache`. The provider config enabled `[dind_cache]` with its
defaults, changed only where a case below says so. Evidence came from the
provider's `CreateInstance: DinD data root`, trust and teardown log lines,
from `docker inspect` of the sidecars, slot volumes and host-side containers,
and from what each job printed about its own daemon.

**Provider builds**

The run found bugs, and the gate binary was replaced as each was fixed, so the
cases ran on five builds of the branch. Each was cross-compiled for
linux/amd64 with Go 1.27.4 from a clean tree (`-trimpath`, `CGO_ENABLED=0`)
and passed with `LOCAL_PROVIDER_BIN` and `LOCAL_PROVIDER_SHA256`.

| Commit | `GetVersion` | sha256 | Cases run on it |
|---|---|---|---|
| 7c99dfd | `v0.2.13-11-g7c99dfd` | `9cc2243ed33fda8e409e14d0f7fbdc4c87d84d49bf1cc5141d7671b29c999933` | preflight, validation, regression, cold baseline, first seed and reuse, `needs` chain |
| a10fbbf | `v0.2.13-13-ga10fbbf` | `2a556f8226dcd2620fb3b2f062130feff8607a792ddedecdb02f0688df89ce95` | seed and reuse after the scrub-order fix, `retain = "all"` |
| f32a9ba | `v0.2.13-16-gf32a9ba` | `bcc8f08fc1d1042d655065078131c234f464f231fe54a3178c28860e3f00c939` | size cap, contention, squatting, low free space, trust cases |
| 52f9874 | `v0.2.13-24-g52f9874` | `fa33e100c79ec315d6a2289b9eac82460f3412b93ab5980b0cb3018f67bc0b22` | failure injection, quarantine GC |
| 2d0a498 | `gate-2d0a498` | `c703967cc75e5a760fad45f9efcb3fc10ff1f8687a13264731b336298fb7a3be` | trusted-record re-run, idle GC, downgrade |

**What was released**

- 2d0a498 is the last head of #108 that was gated. #107 was merged as ae7e2bf
  and #108 as 23b638b, and `v0.2.14` is tagged on 6f47610.
- After 2d0a498, #107 gained 63c387f, which bounds the low-free-space wipe of
  an idle slot by the in-flight create deadline
  (`low_free_idle_wipe_skipped_deadline`, ADR-006 amendment (a)). That fix and
  the final merge of #108 were tested with `go test -race ./...` only. They
  were not gated. The low-free-space case below ran without the fix.
- 2d0a498 branched from 38a8e48. `v0.2.14` also carries #113, #116, #118 and
  #119, which this record does not cover.
- The runner image was built once, from 7c99dfd. The hook's 8 KiB request
  limit and its `request_too_large` verdict came later, in f32a9ba, so the
  hook in the trust cases still read at most 4096 bytes. The request of the
  default configuration that the run used is far smaller than either limit.
- No published release asset or image was run. `v0.2.14` was deployed to
  production afterwards with the cache not enabled on any pool.

**Environment**

- The GARM controller of the c409929 run. Its version was not read again for
  this run.
- Docker Engine 29.10.1, amd64. The slot marker recorded `engine=29.10` and
  `driver=overlay2`.
- Runner image: built locally from 7c99dfd (`--runner-image resolute`, Ubuntu
  26.04), not digest-pinned. The case without the hook used a runner image
  built before `slot-trust.sh` existed, which has the job-started hook.
- DinD image `docker:dind@sha256:788c403e819858c41171119a6fa32ac79431d3ea5b50596a9712a5a7db5a1679`.
- The regression `verify` used the Docker Hub pull-through mirror of earlier
  runs.

**Results: setup and regression**

| Case | Result |
|---|---|
| `ValidatePoolInfo`, called by hand | The gate build accepted the cache spec, also with `dind_memory`, with `job_hooks` `off` and on a second flavor. It rejected `{"dind_cache":true}` without `privileged-sidecar`, `"dind_cache":"yes"`, and the cache spec while `[dind_cache]` was disabled. The `v0.2.13` binary ran `GetVersion` with `[dind_cache]` in its config, which it ignores, and rejected a spec with `dind_cache`, so a downgrade needs only that key removed from every pool first. |
| `slot-trust.sh` run directly in the built image | The first dry run used the nonce `n1`, and the hook attested `request_malformed`, because a nonce must be 8 to 64 hex characters: it fails closed. With a hex nonce it attested `trusted` with a MAC that matched one computed with `openssl`, and `event_not_trusted` for a `pull_request` event. |
| Regression: `--dind` + registry mirror, scale set without the cache | `verify` 59 PASS, 0 FAIL; `postjob` 0 FAIL; `dind_state=ephemeral fallback_reason=not_opted_in` |
| Cold baseline, scale set without the cache | job succeeded on a per-job `dind-state` volume; every pull downloaded layers |

**Results: the slot**

| Case | Result |
|---|---|
| Seed: the first job on a slot pulls four images, builds one, leaves a restart-policy container, a volume and a network, joins a swarm, and retags `postgres:16` as `postgres:17` | job succeeded; `dind_state=slot`, the sidecar's `/var/lib/docker` is the slot volume, no per-job `dind-state` volume, `StopTimeout` 30; the slot was trusted after the job, with no attempt count and a recorded usage of 0 |
| Reuse: the next job on the same slot | **1 FAIL**: the job started with one network, the swarm's `docker_gwbridge`. See the scrub-order bug below |
| Seed and reuse again, after the fix | the reuse job found 0 containers, volumes, networks and plugins, swarm `inactive`, and the leftover names free; every pull downloaded 0 layers; `postgres:17` was PostgreSQL 17, not the retagged 16; the build ran again with a new image ID, because `retain = "pulled"` clears the build cache |
| After every slot job | the lease container and the untrusted marker were gone and the slot volume remained; the teardown IO line was present |
| `needs` chain, observed only | the second job also got the slot. Its runner was created after the first job's teardown, so the two never shared a daemon |
| `retain = "all"` | three jobs succeeded and the build kept the same image ID across them, so the build cache survived the scrub. Back on `"pulled"`, no `<none>` image was left. **Deviation:** the plan expected the built image to stay untagged; Docker deleted it when the scrub removed its last tag, and only its layers stayed in the build cache. ADR-006 and the config reference were corrected before the merge (9ac9095) to say that `"all"` keeps the build cache |
| `max_size_gib = 1` after a job with a large image | the next lease logged `actions=images:3,cap_prune` with 0 images left; job succeeded |
| Contention: `slots_per_pool = 1`, max 2 runners, two jobs at once | one `dind_state=slot`, the other `dind_state=ephemeral fallback_reason=all_slots_leased`; both succeeded. **Deviation:** the first attempt was void. The gate helper that changed the scale set lost its JSON on the way to the gate host and did not check the result, so the scale set kept max 1 and the two jobs ran one after the other. The helper was fixed and the case run again |
| Squatting: a volume with the index-1 slot name but other labels, `slots_per_pool = 2`, two jobs at once | the second job used the alternate name `<slot name>-x<8 hex>`; the squatting volume's labels and creation time were unchanged and no container used it |
| `min_free_gib = 10000` | `actions=images:5,wipe:low_free,low_free_idle_wipe` with 0 images left; job succeeded |

**Results: trusted refs on f32a9ba**

This build cleared the slot when an untrusted marker was present, before the
trusted record existed.

| Case | Result |
|---|---|
| `pull_request` event | `slot_trust_reason=event_not_trusted`, marker kept; the next job's lease logged `wipe:untrusted,untrusted_marker_cleared` and every pull downloaded again |
| Two `push` jobs | both `trusted`; the second lease did not wipe, and `postgres:16` downloaded 0 layers |
| Runner image without `slot-trust.sh` | request still present, no attestation: `hook_not_run`; the next lease wiped |
| `job_hooks` `off` | `trusted` with a valid MAC, which only the hook can produce, so `slot-trust.sh` runs whatever `job_hooks` says; the next lease did not wipe |
| The dispatching account in `untrusted_actors` | `actor_not_trusted`; the next lease wiped |
| A job that writes back a request and an attestation | `hook_not_run`; the next lease wiped |
| A job that rewrites the attestation's MAC | `signature_mismatch`; the next lease wiped |
| A job on a branch other than the default | `ref_not_default` |
| `untrusted = "keep"` | no trust check (`slot_trust_check=false`), and the next lease did not wipe. The first job after the switch was still wiped at its own lease, because of the marker the previous case left: turning the check off does not ignore an existing marker |

**Results: trusted record on 2d0a498**

#120, merged into #108 as 2d0a498, makes the check fail closed with a trusted
record (ADR-006, Amendments). These cases ran on it:

| Case | Result |
|---|---|
| A fresh slot, or one the GC emptied | `no_trusted_record` and no wipe, since the data root is empty; the trusted job left a record |
| A trusted job, then the next lease | `trusted_record_consumed`; no wipe |
| The record removed while the slot was idle | `no_trusted_record`, `wipe:untrusted` |
| The untrusted marker removed while a trusted job ran | the hook attested `trusted`, but the teardown found no marker (`slot_trust_reason=no_marker`) and created no record; the next lease wiped |
| An untrusted actor | `actor_not_trusted`, no record; the next lease wiped |

**Results: failure injection on 52f9874**

| Case | Result |
|---|---|
| Sidecar killed with SIGKILL during a job | the next lease logged `state=slot actions=images:5`, a normal scrub of the killed daemon's data root, and its job succeeded. **Deviation:** the kill came after the job's Docker steps, while it waited in its last step, so the job succeeded instead of failing as planned, and its teardown still attested it as trusted. A job that fails because its daemon died is not covered |
| Scrub helper killed during the scrub | `actions=wipe,scrub_failed_wiped state=slot`, the log line `DinD slot scrub failed; wiping the slot`; job succeeded |
| Provider process killed during `CreateInstance`, while the scrub helper ran | GARM's retried create logged `dind_state=ephemeral fallback_reason=wipe_deferred_burst_guard`, because the burst guard the killed process held stayed behind, and its job succeeded. No job ran on the slot until a later lease logged `wipe:dirty state=slot`, and that job succeeded. **Deviation:** the helper is its own container, so it finished the scrub 1.3 s after the provider died and recorded an attempt count of 1. The slot was safe because that count made the next lease wipe it |
| The sidecar cannot start (`dind_memory` 4 MiB, under Docker's 6 MB minimum) | the first create failed; the second logged `wipe:dirty` and failed; the slot was then `quarantined after two failed creates in a row`, and the third create fell back with `all_free_slots_quarantined`. After `dind_memory` was restored, the next create also fell back with it, and its job succeeded |
| Idle GC of the quarantined slot | three more creates fell back with `all_free_slots_quarantined`; a GC round then logged `DinD slot GC: wiped a slot reason=quarantined` and kept the volume. **Deviation:** the wipe came after the helper's polling loop had given up, so it was checked afterwards from the log |

**Results: idle GC and downgrade on 2d0a498**

| Case | Result |
|---|---|
| Idle GC, `max_idle_days = 1` | **Deviation:** the first attempt reached no verdict. It waited on the slot the quarantine GC had emptied, marker included, and the idle rule reads the last lease from the marker, so the GC rightly left an empty slot alone. With the other slot's marker set two days back, a GC round logged `reason=idle` for that slot only, emptied it and kept its volume; the other slot was untouched |
| Downgrade: `dind_cache` removed from the scale set, then the `v0.2.13` binary | job succeeded on a per-job `dind-state` volume; the slot volumes were untouched |

**IO**

Bytes the sidecar wrote to the disk that holds Docker's data root, from the
teardown IO line, for the same workload unless noted:

| Job | Data root | Sidecar writes | Layers downloaded | Scrub |
|---|---|---|---|---|
| Cold, scale set without the cache | per-job volume | 1,102 MB | 28 | n/a |
| Cold, first job on a slot | slot | 764 MB | 24 | 1.8 s |
| Warm, reuse | slot | 2.1 MB | 0 | 2.9 s |
| Warm, `retain = "all"` | slot | 1.1 MB | 0 | 2.5 s |
| Warm, second of two `push` jobs | slot | 1.4 MB | 0 | 2.6 s |
| After an untrusted job, so wiped | slot | 1,321 MB | 36 | 2.7 s |
| A large image | slot | 2,790 MB | 15 | 2.5 s |

- On a warm slot a job's sidecar wrote 1 to 2 MB instead of about 1.1 GB. Each
  lease costs a scrub of about 2.5 s, and the scrub helper wrote 0.2 to 0.9 MB.
- A job that follows the seed's retag wrote about 325 MB and downloaded 5
  layers: the scrub removes the retag, so the next pull resolves `postgres:17`
  from the registry again. This is the expected cost.
- Pull durations are not recorded: the workflow's timer could print a negative
  duration.

**Bugs found during the run**

- **Scrub order.** The scrub ran `docker network prune` before `docker swarm
  leave`. While the daemon is in a swarm, `docker_gwbridge` is in use, so the
  prune skipped it and the next job saw it. Found by the reuse case. Fixed in
  edce91b (#107): the scrub leaves the swarm first. The reuse case after the
  fix found no network.
- **Anonymous volumes.** The DinD image declares `VOLUME /var/lib/docker`, so
  every container created from it, started or not, gets an anonymous volume.
  The burst guard, a failed lease, the scrub helpers and the untrusted marker
  were removed without theirs. Found in review and confirmed on the host,
  which gained two volumes per job. Fixed in 94b230b (#107) and f32a9ba
  (#108). From the swap to f32a9ba on, the count of anonymous volumes on the
  host stayed the same across jobs. The same leak in a replaced GC throttle
  stamp was fixed in c25183e, in the builds from 52f9874 on.
- **Trust request length.** The hook read at most 4096 bytes, and a valid
  configuration's request can be about 4.4 KiB, so the end of
  `untrusted_actors` could be cut off. Fixed in f32a9ba, which rejects an
  oversized request. Found in review; the gate's runner image predates it.
- **Fail-open marker.** The untrusted marker is a never-started container, so
  `docker container prune` removes it, and the next lease then kept an
  untrusted job's state. Found in review. Fixed in #120 with the trusted
  record, run above on 2d0a498.
- **Idle wipe past the deadline.** Found in review after the run: the
  low-free-space wipe of an idle slot could outlive the in-flight create
  deadline. Fixed in 63c387f, unit-tested only (see What was released).

**Teardown**

The gate binary and config were restored, and the binary again matched the one
the host ran before the run. The gate scale sets, the slot volumes, the
squatting volume and the slot GC stamp were removed after their labels and
controller ID were checked. The 18 anonymous volumes that the leak left before
f32a9ba were removed by ID. The test repository's temporary pull request and
branch were removed, and so were the files the `push` cases committed.

## `main` at c409929, 2026-12-03

The gate has been run end to end against a live GARM v0.2.2 with a build of
`main` at c409929, the code for `v0.2.13`, in three variants on the Ubuntu
26.04 image (`dind_mode=none`, `--dind` with a registry pull-through mirror,
and `--pool --non-jit`), on 2026-12-03, using the gate script at the same
commit. This run covers the move of the `go` line to 1.26.0 (#97), which
changes the binary's `GODEBUG` defaults, and the Git LFS fix in the runner
image (#105). The Ubuntu 24.04 image was not part of this run.

The gate ran in source mode (`--from-source`), because #105 changed the runner
image and no published image has it yet: the runner image was built locally
from the checkout at c409929.

**Environment**

- GARM v0.2.2; provider `interface_version` v0.1.0. The `none` and `--dind`
  variants used a scale set (no webhook); the non-JIT variant used a pool.
- Docker Engine 29.10.1, amd64, Ubuntu 26.04 host, kernel 7.0.
- Provider: a local build of `main` at c409929 from a clean tree, using the
  flags in `release.yml` and Go 1.27.4, whose `GetVersion` reports
  `v0.2.12-10-gc409929`, sha256
  `c2eac4c63d8cf6db2b267992f916c025629af0d15bdee55e6283e2bb50758949`, passed
  with `LOCAL_PROVIDER_BIN`, `LOCAL_PROVIDER_SHA256` and `-y`. No published
  release asset was run, and the release build is not expected to match this
  binary byte for byte.
- Runner image: built locally from the checkout at c409929 (`--runner-image
  resolute`, Ubuntu 26.04). It is not digest-pinned, because source mode sets
  `allow_unpinned_runner_image=true`. No published image was run.
- DinD image `docker:dind@sha256:0b6d18a4a222e71c88be6034926b4f6cde2fc33c2218643d03ccfddc65995470`.
- A Docker Hub pull-through mirror at a LAN address reachable from the sidecar.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 26.04, `none`, scale set | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--dind` + registry mirror, scale set | 59 PASS, 0 FAIL | `demo` and `container-job` succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--pool --non-jit` | 30 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |

- **Git LFS.** The `none` workflow had one step beyond the sample: it ran
  `git lfs version` and read `filter.lfs.process` and `filter.lfs.required`
  from the system Git config. Both were set (`git-lfs filter-process` and
  `true`), so the runner image registers the filters system-wide.
- **Non-JIT pool.** As at 950607f, GARM listed the non-JIT runner as `pending`,
  and teardown removed it with `garm-cli runner rm` before the pool could be
  deleted. No runner was left on the test repository.
- **Logs.** GARM logged no error during any of the three runs.
- **Release asset on GARM v0.2.2.** Before this run, on 2026-12-02 and
  2026-12-03, the `v0.2.12` release asset with its published Ubuntu 26.04 image
  ran the `--dind` (with mirror) and `--pool --non-jit` sample workflows
  against GARM v0.2.2. Those jobs succeeded and GARM logged no error, but
  `verify` and `postjob` were not run, so they are not rows in the table above.

## `feat/job-started-hooks` at 85c5542, 2026-11-10

The job-started hook from #37 has been run end to end against a live GARM with
a build of the branch at `85c55429e39ff66082fb670552b1aaf953399f46` (merged as
df1d0fc, whose tree is the same), on the Ubuntu 26.04 image, on 2026-11-10.
This run covers the hook dispatcher, the pnpm store check, the `job_hooks`
setting and its `extra_specs` override, on scale sets and on a non-JIT pool.
The Ubuntu 24.04 image was not part of this run.

The script ran in source mode (`--from-source`) for its preflight and for
`verify` of the first runner only. Every other case was a job of a small
workflow in the test repository, dispatched by hand to the scale set or pool
the case needed. To damage the store, a 0-byte file named `pnpm` was placed in
the repository's pnpm cache volume at the path the check looks for, while no
container mounted the volume.

**Environment**

- GARM v0.2.1; provider `interface_version` v0.1.0. Two scale sets (no
  webhook), one without `extra_specs` and one with `{"job_hooks":"warn"}`, and
  a pool with min-idle 1 and max 1 on a separate `[[provider]]` entry with
  `disable_jit_config = true`.
- Docker Engine 29.9.3, amd64, Ubuntu 26.04 host, kernel 7.0.
- Provider: a local build of the branch at 85c5542 from a clean tree, using
  the flags in `release.yml` and Go 1.27.3, whose `GetVersion` reports
  `v0.2.11-5-g85c5542`, sha256
  `f3179a6985a4e8bcbea4c71545f12db3ea73f3ff8f80eca0f801284f263bf59a`. The
  provider config did not set `job_hooks`, so the default `fail` applied
  wherever `extra_specs` did not set it.
- Runner image: built locally from the branch (`--runner-image resolute`,
  Ubuntu 26.04). It is not digest-pinned, because source mode sets
  `allow_unpinned_runner_image=true`. No published image was run.
- The test repository's pnpm store is mounted at `/opt/pnpm-store`.

**Results**

| Case | Runs on | Store | Result |
|---|---|---|---|
| `job_hooks` unset (default `fail`) | scale set | healthy | job succeeded; the hook ran in `Set up runner` and passed; no annotations; `verify` 28 PASS, 0 FAIL, 0 WARN |
| Default mode | scale set | 0-byte `pnpm` planted | job failed at `Set up runner` and every later step was skipped; two error annotations, `Job-started check failed: pnpm-store` (naming the planted path and linking the docs) and `Job stopped by a job-started check`, besides the runner's own `Process completed with exit code 1.`; no warning |
| `extra_specs` `{"job_hooks":"warn"}` | scale set | same damaged store | job succeeded and ran all its steps; exactly one annotation, the warning `Job-started check found damage: pnpm-store`; no error |
| Default mode, non-JIT | pool | same damaged store | `JIT_CONFIG_ENABLED=false` in the runner; job failed at `Set up runner` with the same two error annotations |
| Default mode | scale set | planted file removed | job succeeded; no annotations |
| Default mode | scale set | the whole pnpm cache volume removed | job succeeded; the provider recreated the volume under the same name, with cache kind `pnpm` |
| Runner environment (`docker inspect`) | the runners of the healthy, `warn` and non-JIT cases | n/a | `GARM_JOB_HOOKS` carried the resolved value (`fail` on the default scale set and on the pool, `warn` on the other scale set); `ACTIONS_RUNNER_HOOK_JOB_STARTED=/opt/garm/hooks/job-started.sh`; `pnpm_config_store_dir` and `npm_config_store_dir` set to `/opt/pnpm-store` |

- **In the image, without GARM.** Run directly in the built image against the
  damaged store, the hook exited 1 with the two error annotations under
  `fail`, exited 0 with the one warning under `warn`, and exited 0 with no
  output under `off`. An unknown value (`wran`) printed an
  `Unknown GARM_JOB_HOOKS value` warning and then behaved as `fail`. Against a
  healthy store under `fail`, it exited 0 with no output.
- **`extra_specs` validation.** Called by hand, `ValidatePoolInfo` accepted
  `fail`, `warn` and `off`, and rejected `bogus`, `WARN`, an empty string and
  `null`. GARM v0.2.1 on interface v0.1.0 does not call it, as
  [Interface versions](how-it-works.md#interface-versions) says: a scale set
  with `{"job_hooks":"bogus"}` was created without an error. It was deleted
  before any runner started, so what such a pool does when it creates a
  runner is not covered.
- **Non-JIT cleanup.** As at 950607f, the pool replaced its runner after the
  job. Disabling the pool, setting min-idle to 0 and `garm-cli runner rm`
  removed the replacement from GARM, but its GitHub registration stayed
  (idle) until it was deleted through the GitHub API.
- **Teardown.** The scale sets, the pool, the locally built runner image and
  the externals cache volume keyed on that image were removed by name. No
  managed container, network or job volume was left behind, and the test
  repository had no runner registered. The repository's pnpm cache volume
  existed before the run and was kept.

## `main` at 950607f, 2026-11-09

The gate has been run end to end against a live GARM with a build of `main` at
950607f, in three variants on the Ubuntu 26.04 image (`dind_mode=none`, `--dind`
with a registry pull-through mirror, and `--pool --non-jit`), on 2026-11-09,
using the gate script at the same commit. This run covers the non-JIT
registration path added in #87, and the runner image entrypoint change from #85.
The Ubuntu 24.04 image was not part of this run; its last recorded gate is the
`v0.2.3` one below.

The gate ran in source mode (`--from-source`), because #85 changed the runner
image entrypoint and no published image has it yet: the runner image was built
locally from the checkout at 950607f.

**Environment**

- GARM v0.2.1; provider `interface_version` v0.1.0. The `none` and `--dind`
  variants used a scale set (no webhook); the non-JIT variant used a pool.
- Docker Engine 29.9.3, amd64, Ubuntu 26.04 host, kernel 7.0.
- Provider: a local build of `main` at 950607f from a clean tree, using the flags
  in `release.yml` and Go 1.27.3, whose `GetVersion` reports
  `v0.2.10-21-g950607f`, sha256
  `d80443fe6f8304017f5c81556bc71b0e6e255c93c24d3aa4588bee6894fdabb0`, passed with
  `LOCAL_PROVIDER_BIN`, `LOCAL_PROVIDER_SHA256` and `-y`. No published release
  asset was run, and the release build is not expected to match this binary byte
  for byte.
- Runner image: built locally from the checkout at 950607f (`--runner-image
  resolute`, Ubuntu 26.04). It is not digest-pinned, because source mode sets
  `allow_unpinned_runner_image=true`. No published image was run.
- DinD image `docker:dind@sha256:08a98015fce594af7c382883bea080ea206de74402a95da9dc52b6428c8cd121`.
- A Docker Hub pull-through mirror at a LAN address reachable from the sidecar.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 26.04, `none`, scale set | 28 PASS, 0 FAIL, 0 WARN | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--dind` + registry mirror, scale set | 59 PASS, 0 FAIL, 0 WARN | `demo` and `container-job` succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--pool --non-jit` | 30 PASS, 0 FAIL, 0 WARN | succeeded | 2 PASS, 0 FAIL |

- **Non-JIT pool.** The pool sat on a separate `[[provider]]` entry with
  `disable_jit_config = true`, with min-idle 1 and max 1. `verify` confirmed
  `JIT_CONFIG_ENABLED=false`, so the non-JIT path was taken, and that
  `/run/garm/registration-token` was absent. The job's own step
  `test ! -e /run/garm/registration-token` succeeded. The runner unregistered
  itself from GitHub after its job, as an ephemeral runner does.
- **Pending status.** GARM listed the non-JIT runner as `pending` for its whole
  life, idle, during the job and after it, because the provider's runner status
  reporting is JIT-only. This is the known non-JIT limitation, not a failure.
- **Slow deletion.** After the job, the exited runner container was removed about
  2.5 minutes later by an orphan sweep (it removes exited managed containers on
  the host), not by a `DeleteInstance`. GARM kept the stale instance until the
  pool's runner bootstrap timeout (20 minutes), then called `DeleteInstance`,
  which returned "instance already gone" (exit 30, logged at INFO), and then
  created the replacement idle runner. With max-runners 1, no replacement could
  start for those 17.5 minutes or so. This too is the known limitation.
- **Cleanup.** Scaling the pool to zero and disabling it did not remove the idle
  replacement runner. See "Teardown" under
  [The non-JIT variant](live-gate.md#the-non-jit-variant) for what removes it,
  and the runner it leaves behind on GitHub.
- **Provider label.** In source mode the script's generated `[[provider]]`
  description and remembered modes still mention the default release version
  (`v0.2.5`), which means nothing in source mode. The binary is identified by
  its sha256 above. A follow-up fixes the label.
- **Logs.** The provider log has only INFO lines, no warnings or errors.
- **Secrets.** A scan of the provider log for token, JIT and key material found
  none.

## `main` at 4146fa1, 2026-11-07

The gate has been run end to end against a live GARM with a build of `main` at
4146fa1, in two variants on the Ubuntu 26.04 image (`dind_mode=none`, and
`--dind` with a registry pull-through mirror), on 2026-11-07, using
the gate script at the same commit. This run covers the move of the release
toolchain from Go 1.25.0 to Go 1.27.3. The Ubuntu 24.04 image was not part of
this run; its last recorded gate is the `v0.2.3` one below.

**Environment**

- GARM v0.2.1 (scale-set dispatch, no webhook); provider `interface_version`
  v0.1.0.
- Docker Engine 29.9.3, amd64, Ubuntu 26.04 host, kernel 7.0.
- Provider: a local build of `main` at 4146fa1 from a clean tree, using the flags
  in `release.yml` and Go 1.27.3, with the version set to `v0.2.10` by hand to
  match the tag build, sha256
  `2097a279cd107c24d4e9b2b25dd3e22d6dcf557397d94602cc9b1a6709ebdba5`, passed with
  `LOCAL_PROVIDER_BIN` and `-y`. No published release asset was run, and the
  release build is not expected to match this binary byte for byte.
- Runner image, digest-pinned in the generated config (the `v0.2.5` digest),
  with actions/runner 2.338.0:
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:f9f20d3727653ff89afe75791a9bcfec965b11b13c0347f071ae2dcab802d2af`
- DinD image `docker:dind@sha256:08a98015fce594af7c382883bea080ea206de74402a95da9dc52b6428c8cd121`,
  daemon 29.9.3.
- A Docker Hub pull-through mirror at a LAN address reachable from the sidecar.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 26.04, `--dind` + registry mirror | 59 PASS, 0 FAIL | `demo` and `container-job` succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |

- **A failed first attempt.** The first `--dind` attempt stopped in preflight
  with `failed to resolve a digest for docker:dind`, before any runner or job
  existed. The script does not show the underlying error, so the cause is not
  known. The same digest resolved by hand seconds later, and the retry is the
  result above.
- **Logs.** The provider log has no warnings or errors, and the same sequence of
  lines as the `0540477` run.
- **Not exercised.** The default Docker unix socket and GARM's HTTP callback URL
  were used, so TLS was not exercised. The host sets no CPU quota, so the
  runtime's cgroup-aware `GOMAXPROCS` had no limit to react to. The exit report
  cases from the `0540477` run were not repeated. `go 1.25.0` stays in `go.mod`,
  which keeps Go 1.25 `GODEBUG` defaults; the binary's build info records them.
- **Secrets.** A scan of the provider log for token, JIT and key material found
  none.

## `main` at 0540477, 2026-11-07

The gate has been run end to end against a live GARM with a build of `main` at
0540477, in two variants on the Ubuntu 26.04 image (`dind_mode=none`, and
`--dind` with a registry pull-through mirror), on 2026-11-07, using
the gate script at the same commit. This is the code for `v0.2.9`. The
Ubuntu 24.04 image was not part of this run; its last recorded gate is the
`v0.2.3` one below.

**Environment**

- GARM v0.2.1 (scale-set dispatch, no webhook); provider `interface_version`
  v0.1.0.
- Docker Engine 29.9.3, amd64, Ubuntu 26.04 host, kernel 7.0.
- Provider: a local build of `main` at 0540477 from a clean tree, whose
  `GetVersion` reports `v0.2.8-19-g0540477`, sha256
  `9cab1f6d72449198b8c0859a72742806fcc03bafa8786f31eb07451e15650ee1`, passed with
  `LOCAL_PROVIDER_BIN` and `-y`. No published release asset was run, so this says
  nothing about one until its `SHA256SUMS` entry matches or the release is gated.
- Runner image, digest-pinned in the generated config (the `v0.2.5` digest),
  with actions/runner 2.338.0:
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:f9f20d3727653ff89afe75791a9bcfec965b11b13c0347f071ae2dcab802d2af`
- DinD image `docker:dind@sha256:08a98015fce594af7c382883bea080ea206de74402a95da9dc52b6428c8cd121`,
  daemon 29.9.3.
- A Docker Hub pull-through mirror at a LAN address reachable from the sidecar.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 26.04, `--dind` + registry mirror | 59 PASS, 0 FAIL | `demo` and `container-job` succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |

- **Exit reports.** Killing an idle runner logged
  `runner_phase=listening_no_job`, once from `DeleteInstance` and once from the
  orphan sweep. Killing a runner during a job logged `runner_phase=job_started`
  and exit code 137 from `DeleteInstance`; that phase was not observed on the
  sweep line. A completed job logged `job_completed` at debug level only, and
  scaling down a live idle runner logged no exit line.
- **`DeleteInstance` time.** Scaling down a live idle runner took about 10.2 s
  on this build and on `v0.2.8`, four cycles each, which is the container stop
  grace period.
- **Status watcher.** Its status lines reached the `[logging] file` log.
- **Secrets.** A scan of the provider log for token, JIT and key material found
  none.

## `main` at 1b9320c, 2026-11-01

The gate has been run end to end against a live GARM with a build of `main` at
1b9320c, in two variants on the Ubuntu 26.04 image (`dind_mode=none`, and
`--dind` with a registry pull-through mirror), on 2026-11-01, using
the gate script at the same commit. That commit adds the DinD sidecar's
read-only mount of the runner's externals volume (#36), and the gate's sample
workflow gained the `container-job` that depends on it. It is the first gate
run with a container job, so unlike the `v0.2.5` record below it covers
unreleased code; the next release will carry it. The Ubuntu 24.04 image was
not part of this run; its last recorded gate is the `v0.2.3` one below.

**Environment**

- GARM v0.2.1 (scale-set dispatch, no webhook); provider `interface_version`
  v0.1.0.
- Docker Engine 29.x, amd64.
- Provider: a local build of `main` at 1b9320c, whose `GetVersion` reports
  `v0.2.5-4-g1b9320c`, passed with `LOCAL_PROVIDER_BIN` (see
  [Release mode with a locally built binary](live-gate.md#release-mode-with-a-locally-built-binary)).
  No published release asset was run, so this says nothing about one until the release that carries the change is gated.
- Runner image, digest-pinned in the generated config (the `v0.2.5` digest,
  which this change does not rebuild):
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:f9f20d3727653ff89afe75791a9bcfec965b11b13c0347f071ae2dcab802d2af`
- DinD image `docker:dind` 29.x, digest-pinned by the preflight.
- A Docker Hub pull-through mirror (`registry:3` in proxy mode) at a LAN
  address reachable from the sidecar, with no `insecure_registries` entry.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 26.04, `--dind` + registry mirror | 59 PASS, 0 FAIL | `demo` and `container-job` succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |

- **Container job.** In the `--dind` run `container-job`, which runs in
  `container: debian:trixie-slim` and starts with `actions/checkout@v4`,
  succeeded. `verify` grew from 58 to 59 checks: the sidecar mount-set check now
  expects the runner's externals volume, and a new check asserts that it is
  mounted read-only at the runner's externals path. The `debian:trixie-slim`
  image has no `git`, so `actions/checkout` used its REST archive fallback
  instead of a clone. The run therefore proves that a JavaScript action starts
  from `/__e` in the job container, which is what the mount is for, and not that
  a git clone works there.
- **Registry mirror.** The mirror's access log showed the pulls, including the
  one for the job container's `debian` image, so the sidecar used it for
  container-job images too.
- **`postjob`.** Both runs passed both checks. The diagnostic-log prune stamp
  is exempted by its `role=diag-prune-stamp` label, as of the `v0.2.5` record
  below, and listed informationally.

## `v0.2.5`, 2026-10-27

The gate has been run end to end against a live GARM with the `v0.2.5` release
binary, in two variants on the Ubuntu 26.04 image (`dind_mode=none`, and
`--dind` with a registry pull-through mirror), on 2026-10-27, using
the gate script at e4a37fd. `v0.2.5` adds the persistent-cache and
diagnostic-log changes (#30, #31); the registry mirror check is new to the
gate since the `v0.2.4` run. The Ubuntu 24.04 image was not part of this run;
its last recorded gate is the `v0.2.3` one below.

**Environment**

- GARM v0.2.1 (systemd service, API on loopback), scale-set dispatch (no
  webhook); provider `interface_version` v0.1.0.
- Docker Engine 29.9.2, amd64.
- Provider: the `v0.2.5` release asset
  (`garm-provider-docker_v0.2.5_linux_amd64`, sha256
  `4fd40d5273826e46188291c45c556b3249926f1e77e737d0b7b136d4b8985380`, equal to
  the entry in the release's `SHA256SUMS`); `GetVersion` reports `v0.2.5`. The
  release was still a draft when the gate ran, and release mode cannot
  fetch the asset of a draft release, so the unmodified asset was staged
  with `LOCAL_PROVIDER_BIN` and `LOCAL_PROVIDER_SHA256` (see
  [Release mode with a locally built binary](live-gate.md#release-mode-with-a-locally-built-binary)).
  Release mode otherwise, `-y`.
- Runner image, digest-pinned in the generated config (the `:v0.2.5` digest):
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:f9f20d3727653ff89afe75791a9bcfec965b11b13c0347f071ae2dcab802d2af`
- DinD image
  `docker:dind@sha256:9e79b879b177fbd72c34376a3dd3d91747da5db49e1f560f76aea59561471977`.

**Results**

| Variant | `verify` | GitHub job | `postjob` |
|---|---|---|---|
| Ubuntu 26.04, `--dind` + registry mirror | 58 PASS, 0 FAIL | succeeded | 1 PASS, 1 FAIL (see below) |
| Ubuntu 26.04, `none` | 28 PASS, 0 FAIL | succeeded | 1 PASS, 1 FAIL (see below) |

- **Registry mirror.** The mirror was a Docker Hub pull-through cache reached
  over plain `http` at the host's LAN address, with no `insecure_registries`
  entry. Its access log showed the pulls, including the ones made inside the
  job, so the sidecar did use it.
- **`postjob`.** In both runs the one FAIL was the diagnostic-log prune stamp
  (`role=diag-prune-stamp`, ADR-003 amendment 2026-10-26) being listed as a
  leftover managed container. That is a false positive in the gate script, not
  a leak: the stamp is a persistent, never-started container kept on purpose,
  like the cache volumes. `postjob` now exempts it by that label and lists it
  informationally; the check that no `role=runner` container remains is
  unchanged. Apart from the stamp, no runner container, sidecar, job network,
  job-scoped volume or socket and `dind-state` volume was left.
- **Persistent pnpm cache (#30).** With the pnpm store mounted,
  `npm_config_cache_dir` and `pnpm_config_cache_dir` were both
  `<store mount>/metadata-cache`.
- **Diagnostic-log prune throttle (#31).** The prune ran one round on the first
  `CreateInstance` and created the stamp, in state `Created` and never started.
  Later `CreateInstance` and `ListInstances` calls created no helper
  containers.

## `v0.2.4`, 2026-10-12

The gate had been run end to end against a live GARM with the published
`v0.2.4` release binary, in two variants on the Ubuntu 26.04 image
(`dind_mode=none` and `--dind`), on 2026-10-12, using the gate script at
0cf2a76. `v0.2.4` changes one thing the gate cares about: in
`privileged-sidecar` mode the sidecar now joins the runner's network namespace
(ADR-001, 2026-10-12 amendment). The Ubuntu 24.04 image was not part of this
run; its last recorded gate is the `v0.2.3` one below.

**Environment**

- GARM v0.2.1 (systemd service, API on loopback), scale-set dispatch (no
  webhook); provider `interface_version` v0.1.0.
- Docker Engine 29.9.0 on Ubuntu 26.04.1, amd64.
- Provider: the `v0.2.4` release binary
  (`garm-provider-docker_v0.2.4_linux_amd64`, sha256
  `f02df425a00c9526f0b7ae6a5d3b19c288503a0e50ee40e08584ff7500e5bd5f`,
  checked against the release's `SHA256SUMS`); `GetVersion` reports
  `v0.2.4`. Release mode, `-y`.
- Runner image, digest-pinned in the generated config (the `:v0.2.4` digest,
  which `:latest` also pointed at; the release workflow rebuilt it, so it
  differs from the `v0.2.3` one):
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:1c48eb526328814ff4b76a2e4dbd50d1f77135cb04054578ab225fbf934d484a`
- DinD image
  `docker:dind@sha256:0b6d18a4a222e71c88be6034926b4f6cde2fc33c2218643d03ccfddc65995470`
  (unchanged).

**Results**

| Variant | `verify` | GitHub job | `postjob` |
|---|---|---|---|
| Ubuntu 26.04, `--dind` | 53 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |

- No WARN lines in either `verify`. `postjob` reports "no managed runner
  container remains" and "no leftover job-scoped garm.docker/managed=true
  containers, networks, or volumes"; the persistent cache volumes are reported
  as informational.
- The `none` count matches the `v0.2.3` run (28). The `--dind` count is 53
  against 50: the two checks that the sidecar sits on the runner's per-job
  network are gone, and five are new (see below).
- Each variant was preflighted separately (`preflight --version v0.2.4
  --runner-image resolute --dind`, then the same without `--dind` and with the
  `none` scale set), and `verify` was started only after the runner logged
  `Listening for Jobs` (GARM status `idle`). The sample workflows the script
  prints were used (60 s and 30 s holds).

What is new against the `v0.2.3` run (28 and 50 PASS, script at 92d6c85):

- **Shared network namespace.** The sidecar's `NetworkMode` is
  `container:<runner id>`, it has no network attachment of its own, and the
  runner is the only container on the per-job network. In the live `--dind`
  run `docker inspect` showed the sidecar `Privileged=true` with no sysctls and
  the runner with `net.ipv6.conf.all.disable_ipv6=1` (the sysctl is applied
  once, by the namespace owner); the runner's `/etc/hosts` still has only the
  `127.0.0.1 localhost` line, no `::1`. `verify` reads the same network
  namespace inode from both containers.
- **Published ports reach the runner's localhost.** `verify` starts a nested
  `busybox` httpd with an ephemeral published port through the runner's
  `DOCKER_HOST` and fetches it from the runner at `127.0.0.1` and at
  `localhost` (2 of the 5 new checks; the other 3 are the namespace checks
  above). The workflow's new step does the same inside the job, and the job
  log shows `127.0.0.1:<port> -> published-ok` and
  `localhost:<port> -> published-ok`. The `v0.2.3` gate had no such check;
  the `ECONNREFUSED` this fixes is described in the ADR-001 amendment.
- **Runner status.** In both runs GARM's runner list showed `pending`,
  `installing`, `idle` (3 s after `installing`), and GARM logged the job as
  started 37 s (`--dind`) and 33 s (`none`) after `idle`. GARM's log has no
  `invalid runner status transition` line over the run windows, and no WARN
  or ERROR line for the gate's scale sets (see "Known upstream issue").
- **Teardown.** GARM began deleting the instance within 2 s of logging the
  job completed in both runs, and `postjob` found no leftover container,
  sidecar, job network, job-scoped volume or socket and `dind-state` volume.
- **Release plumbing.** The release carries the `linux/amd64` and
  `linux/arm64` binaries and `SHA256SUMS`, and the release-triggered
  "Container Images" run succeeded. `:latest` and `:v0.2.4` resolve to the same
  digest for `garm-runner-noble` (`14599ec9...`), `garm-runner-resolute`
  (`1c48eb52...`) and `garm-provider-docker` (`621d34ee...`).

## `v0.2.3`, 2026-10-12

The gate had been run end to end against a live GARM with the published
`v0.2.3` release binary, in three variants (Ubuntu 24.04 image with
`dind_mode=none`, Ubuntu 26.04 image with `none`, and Ubuntu 26.04 image with
`--dind`), on 2026-10-12, using the gate script at 92d6c85. That revision
had neither the shared network namespace nor the published-port check, so this
run says nothing about either.

**Environment**

- GARM v0.2.1 (systemd service, API on loopback), scale-set dispatch (no
  webhook); provider `interface_version` v0.1.0.
- Docker Engine 29.9.0 on Ubuntu 26.04.1, amd64.
- Provider: the `v0.2.3` release binary
  (`garm-provider-docker_v0.2.3_linux_amd64`, sha256
  `f3786f450296ce68f9c6b731a32cdeb1f902bd36aa3172b24f24c47f2221499e`,
  checked against the release's `SHA256SUMS`); `GetVersion` reports
  `v0.2.3`. Release mode, `-y`.
- Runner images, digest-pinned in the generated config (the `:v0.2.3`
  digests, which `:latest` also pointed at):
  - `ghcr.io/tzuh-hsu/garm-runner-noble@sha256:a1f5beab548f690e6da742c11f885024a40539eb9ba23cfbea83691409624824`
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:805d733f90dfe872d531d00d2b8fea92f5977e9de2d46be7b8f528e2f1b77dea`
- DinD image
  `docker:dind@sha256:0b6d18a4a222e71c88be6034926b4f6cde2fc33c2218643d03ccfddc65995470`.

**Results**

| Variant | `verify` | GitHub job | `postjob` |
|---|---|---|---|
| Ubuntu 24.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--dind` | 50 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |

- No WARN lines in any `verify`. `postjob` reports "no managed runner
  container remains" and "no leftover job-scoped garm.docker/managed=true
  containers, networks, or volumes"; the persistent cache volumes are reported
  as informational.
- In the `--dind` run the job's `docker run hello-world` and `docker build`
  worked, and the shared-workspace step printed `sidecar saw: ok` and
  `runner read back: nested`.
- The counts match the `v0.2.2` run (28 and 50).

Each variant was preflighted separately (`preflight --version v0.2.3
--runner-image noble`, then `--runner-image resolute`, then `--dind
--runner-image resolute`), because the saved variant and image are part of the
remembered modes. The `none` runs used the `none` scale set and the `--dind`
run the scale set created with the DinD `extra_specs`; the sample workflows
the script prints were used (30 s and 60 s holds).

**One earlier attempt, not counted.** The first Ubuntu 24.04 run reported 27
PASS and 1 FAIL: check (d) found no `/actions-runner/.runner`. `verify` had
been started within seconds of the runner container appearing, while GARM
still listed the runner as `installing`; the entrypoint links the credential
files into the install directory shortly after the container starts, and the
link was in place when listed shortly afterwards. The runner then started,
the job succeeded and `postjob` passed (2 PASS). The run above was started
again, with `verify` held until the runner logged `Listening for Jobs`. See
[Step 4(a-d)](live-gate.md#step-4a-d--verify) and the
[troubleshooting table](live-gate.md#troubleshooting).

What is new against the `v0.2.2` run (28 and 50 PASS, efe5014):

- **Ubuntu 26.04 runner image.** `ghcr.io/tzuh-hsu/garm-runner-resolute` is
  published from `v0.2.3`. Inside the live runner, as the `runner` user:

  | | Ubuntu 24.04 (`noble`) | Ubuntu 26.04 (`resolute`) |
  |---|---|---|
  | `gcc` | 13.3.0 | 15.2.0 |
  | `clang-format`, `clang-tidy` | 18.1.3 | 22.1.2 |
  | `cmake` | 3.28.3 | 4.2.3 |
  | `pipx` | 1.4.3 | 1.8.0 |

  On both images the runner user can write to `/usr/local/bin` and
  `sudo -n true` succeeds (the runner user is in the `sudo` group, as
  `runner-images/README.md` documents). The runner's PID 1 (`run.sh`, after the entrypoint) has an
  open-file soft limit of 65536 against a 524288 hard limit; `Runner.Listener`
  shows 524288. `/etc/hosts` has only the `127.0.0.1 localhost` line, no `::1`.
- **Caches keyed on the image's OS release.** The toolcache and pnpm volumes
  now carry the OS release in their name, so the two images never share one:
  `garm-cache-toolcache-<repo-key>-ubuntu-24.04-1` and
  `garm-cache-toolcache-<repo-key>-ubuntu-26.04-1` (likewise
  `garm-cache-pnpm-<repo-key>-ubuntu-24.04-9` and `...-ubuntu-26.04-9`)
  existed side by side after the runs, next to the unkeyed volumes that earlier
  releases created, which `v0.2.3` leaves alone. The externals cache is
  keyed by image digest, so each image got its own
  (`garm-cache-externals-<digest>`). The persistent cache volumes grew from 24
  to 27 over the first Ubuntu 26.04 run (its toolcache, pnpm and externals
  volumes).
- **Runner status.** In all runs GARM's runner list showed `pending`,
  `installing`, `idle`, then `active` once the job started (`idle` came 4 to 5 s
  after `installing`, and `active` 15 s (the earlier attempt), 34 s, 32 s and
  35 s after `idle`), and GARM's log has no `invalid runner status transition`
  line and no WARN or ERROR line over the run windows (see "Known upstream
  issue").
- **Teardown.** The runner container (and the sidecar in `--dind`) was gone
  within 1 to 2 s of GARM marking the instance `terminated`, with no leftover
  container, network or job-scoped volume, and no defunct process.
- **Release plumbing.** The release carries the `linux/amd64` and
  `linux/arm64` binaries and `SHA256SUMS`, and the release-triggered
  "Container Images" run succeeded. `:latest` and `:v0.2.3` resolve to the same
  digest for `garm-runner-noble` (`a1f5beab...`), `garm-runner-resolute`
  (`805d733f...`) and `garm-provider-docker` (`70d4bee4...`).

**First attempt failed, which is why the gate exists.** With the v0.2.0
release binary, `CreateInstance` rejected the `runner_install_template`
that GARM injects, and `DeleteInstance`/`GetInstance` failed with
"missing pool ID" for scale-set instances. A separate GARM v0.1.1
`ListInstances` bug was also hit. The first two are fixed in `v0.2.1`.

**Earlier runs** (superseded by the results above): `v0.2.2` passed the
revision at efe5014 with 28 PASS for `none` and 50 for `--dind` (runner image
digest `sha256:de8647b0...`), `v0.2.1` passed an earlier one with 26 and 48
(digest `sha256:10b82dc4...`), and before that the gate was run repeatedly
against pre-release builds as checks were added. Each passed when first added.

Verified as a consequence: tmpfs credential delivery against a real
daemon, a symlinked `.runner` being accepted by `actions/runner` in JIT
mode, the scale-set path against a live GARM, and the `--dind` variant
against a real daemon.

## Known upstream issue

Root cause (GARM v0.2.1, scale sets): GARM's runner-status state machine
has no `pending` to `active` edge (`RunnerStatusTransitions` in
`params/params.go`: `pending` may only go to `failed`, `installing` or
`terminated`; `active` is reachable only via `idle`). With runner
callbacks disabled (the default), the runner stays `pending`. The
scale-set `JobStarted` handler uses the transition-checked update, so it
fails with `invalid runner status transition from pending to active`. The
scale-set listener then does not acknowledge the message and refetches it,
so the scale set processes no further messages (no new job pickup, no
scale-up, `JobCompleted` delayed) until GARM's periodic consolidation
removes the runner, up to about 5 minutes after the job. The job itself
still succeeds. Pools are unaffected, because they use a forced update.

Fixed upstream in cloudbase/garm#817 (commit `1a9aeff2ae`, "Allow pending
and installing runners to become active"), present on `main` and
`release/v0.2` but not in a tagged release as of 2026-10-11.

*Note added 2026-12-06:* GARM v0.2.2, released on 2026-11-26, includes the
fix, as the last paragraph of this section says.

**Narrowed by this provider since v0.2.1.** The provider reports the
runner `installing` and then `idle` to GARM itself (`[status_report]`, on
by default; `idle` follows `Listening for Jobs`, so it is not instant). This
shrinks the stall to a short window rather than removing it. If GARM
delivers `JobStarted` while the row is still `installing` (the runner can
start polling before `idle` is posted), the checked update fails with
`invalid runner status transition from installing to active`, because
`RunnerStatusTransitions` allows `installing` only to `failed`, `idle`,
`terminated` or `installing`. The scale-set listener
(`handleSessionMessage` and `loop` in `workers/scaleset/scaleset_listener.go`)
does not acknowledge the message and refetches it immediately, so once the
watcher posts `idle` the retried `JobStarted` applies: a brief, self-clearing
burst of that error. The original stall (until GARM's consolidation, up to
about 5 minutes) returns whenever `idle` is not posted: the wait times out, reporting is
disabled (`timeout_seconds = 0`), a callback still fails after its retries (a
failed `installing` report skips the wait, a failed `idle` report leaves the
row `installing`), the watcher cannot be started, or GARM restarts while the
watcher waits (see
[`[status_report]`](config-reference.md#status_report-runner-status-reported-to-garm)).
The gate runs above showed
`idle` 15 to 37 s before `active` and no transition error in GARM's log, but
that ordering is not guaranteed. Upstream cloudbase/garm#817 removes the
race and the stall entirely; it is in GARM v0.2.2.

## Still unverified

- The Ubuntu 24.04 runner image with `v0.2.4` or `v0.2.5` (it was gated with
  `v0.2.3`; both releases rebuilt it).
- Published ports on the runner's `localhost` under `sysbox-runc`, whose
  sidecar keeps its own network namespace (ADR-001, 2026-10-12 amendment).
- A published runner image that has the #85 entrypoint change. The `950607f`
  run used an image built locally from the checkout.
- An arm64 host.
- The job-started hook on the Ubuntu 24.04 image, which copies the same hook
  files but was not built or run at 85c5542.
- `job_hooks` set in the provider config rather than in `extra_specs`, and
  `off` through GARM (it ran only directly in the image).
- A pnpm store damaged by a real pnpm run rather than a planted file, the hook
  under the DinD modes, and a published runner image that carries the hook.
- What a pool with an invalid `job_hooks` does when it creates a runner on
  GARM v0.2.1, which does not call `ValidatePoolInfo`.
- Webhook-driven pool dispatch, and a pool on a JIT provider entry. The pool at
  950607f was non-JIT, ran one idle runner and received no webhook.
- The DinD image cache as released in `v0.2.14`: the deadline bound on the
  low-free-space wipe of an idle slot (63c387f) and the final merge of #108
  were unit-tested only, and no published release asset or runner image with
  the cache was run.
- The trust hook's 8 KiB request limit and its `request_too_large` verdict
  through GARM. The runner image of the ADR-006 run predates them.
- The DinD image cache on a production pool, and a job that fails because its
  slot's daemon was killed mid-job.
