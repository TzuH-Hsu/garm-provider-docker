# Live gate: recorded runs

This page is for maintainers. Users need only the
[verification status](../README.md#verification-status).

Each section below records one run of the [live gate](live-gate.md), newest
first. A record says what that run covered and nothing more, and it is not
rewritten when the gate changes, so read it with the revision of the script it
ran. The script is `scripts/live-gate.sh` from 950607f on and was
`scripts/demo-m0.sh` at every earlier commit recorded here, so use the path of
that commit to read it, for example `git show 92d6c85:scripts/demo-m0.sh`.

| Run | Date | Runner image | `verify`, `none` | `verify`, `--dind` | `verify`, `--pool --non-jit` | `postjob` | Script at |
|---|---|---|---|---|---|---|---|
| [`v0.5.1`](#v051-2026-12-29) draft release assets; the config cases were run by hand | 2026-12-29 | Ubuntu 24.04 and 26.04, digest-pinned | 30 PASS on each | 61 PASS, 26.04 only, with mirror | 32 PASS, 26.04 | all PASS | 1075aef |
| [`v0.4.1`](#v041-2026-12-28-to-2026-12-29) draft release assets; the config cases were run by hand | 2026-12-28 to 2026-12-29 | Ubuntu 24.04 and 26.04, digest-pinned | 30 PASS on each | 61 PASS, 26.04 only, with mirror | 32 PASS, 26.04 | all PASS | 31e17e3 |
| [`v0.4.0-rc.1`](#release-candidate-v040-rc1-2026-12-27) release assets; the CPU limit and config cases were run by hand | 2026-12-27 | Ubuntu 24.04 and 26.04, digest-pinned | 30 PASS on each | 61 PASS, 26.04 only, with mirror | 32 PASS, 26.04 | all PASS | 731be4a |
| [`v0.3.0-rc.1`](#release-candidate-v030-rc1-on-amd64-2026-12-26) release assets; the downgrade case was run by hand | 2026-12-26 | Ubuntu 24.04 and 26.04, digest-pinned | 28 PASS on each | 59 PASS, 26.04 only, with mirror | not run | all PASS | ef5fc32 |
| [`v0.3.0-rc.1`, host GC on amd64](#v030-rc1-host-gc-on-amd64-2026-12-25), release asset; every case was run by hand | 2026-12-25 | none | not run | not run | not run | not run | not used |
| [v0.3.0 changes on an arm64 host](#v030-changes-on-an-arm64-host-2026-12-25), `v0.3.0-rc.1` release asset, also with `--exit-report`; most cases were run by hand, with local provider builds | 2026-12-25 | Ubuntu 24.04 and 26.04, `v0.3.0-rc.1` images, digest-pinned; by hand 24.04 `v0.2.19` with a newer entrypoint | 29 PASS on each | 54 PASS on 24.04, 55 PASS on 26.04, without mirror | 30 PASS | all PASS | d774572 |
| [`v0.2.19-rc.1`](#release-candidate-v0219-rc1-2026-12-24) release assets | 2026-12-24 | Ubuntu 24.04 and 26.04, digest-pinned | 28 PASS on each | 59 PASS, 26.04 only, with mirror | not run | all PASS | a1b661a |
| [`v0.2.18-rc.1`](#release-candidate-v0218-rc1-2026-12-23) release assets; the full-disk and downgrade cases were run by hand | 2026-12-23 | Ubuntu 24.04 and 26.04, digest-pinned | 28 PASS on each | 59 PASS, 26.04 only, with mirror | not run | all PASS | 6a304e5 |
| [Host GC, act mode (ADR-007)](#host-gc-act-mode-adr-007-2026-12-22), local provider build of #111 at 4a05368; the host GC cases were run by hand | 2026-12-22 | Ubuntu 26.04, `v0.2.17` image, digest-pinned | 28 PASS | 59 PASS, with mirror | 30 PASS | all PASS | 4a05368 |
| [Host GC, log mode (ADR-007)](#host-gc-log-mode-adr-007-2026-12-08-to-2026-12-09), local provider build of #110 at 2930558 with Go 1.27.4; the host GC cases were run by hand | 2026-12-08 to 2026-12-09 | Ubuntu 26.04, `v0.2.14` image, digest-pinned | 28 PASS | 59 PASS, with mirror | 30 PASS | all PASS | 2930558 |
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
- The ADR-007 run is a gate of host GC rounds in log mode, case by case like
  the ADR-006 run. Its three `verify` runs are a regression check with the
  same build. 2930558 is the last head of #110, merged as cb0bebb with the
  same tree. No published release asset was run; the runner image was the
  published `v0.2.14` image.
- The ADR-007 act mode run is a gate of host GC rounds that wipe volumes and
  remove images, case by case like the log mode run. Its three `verify` runs are
  a regression check with the same build. 4a05368 is the last head of #111,
  merged as 45e74aa. No published release asset was run; the runner image was
  the published `v0.2.17` image.
- The host GC run of `v0.3.0-rc.1` used the provider binary by hand, against a
  second Docker daemon. It ran no job and no step of the script, so it has no
  counts.
- The arm64 run is the first with the disk probe check, one PASS more in `none`.
  In two of the runs on 24.04, `--dind` and `--pool --non-jit`, that check was
  skipped, because the newest probe result was older than the binary.
- `v0.2.18-rc.1`, `v0.2.19-rc.1`, `v0.3.0-rc.1` and `v0.4.0-rc.1` ran as the draft
  assets and images of the release candidates. The final releases were built again from the
  same commits, so their files and image digests differ. `v0.2.18-rc.1` is also
  the first gate of the Ubuntu 24.04 image since `v0.2.3`.
- `v0.4.1` had no release candidate. The gate ran the draft of the release itself.

After the records come the [known upstream issue](#known-upstream-issue) they
refer to and [what is still unverified](#still-unverified).

## `v0.5.1`, 2026-12-29

The [live gate](live-gate.md) has been run end to end against a live GARM with
the draft release assets and the images of `v0.5.1`, on 2026-12-29, on an amd64
host. These are the files and images of the release itself, built from 1075aef.

`v0.5.0` passed the same gate earlier that day but was not published. A separate check
found that a job could get a compiled Node.js package that an earlier job had built with
another Node.js version. `v0.5.1` fixes this, and the gate now tests it.

**Environment**

- GARM v0.2.2 (scale-set dispatch, no webhook; one pool for the non-JIT case);
  provider `interface_version` v0.1.0; Docker Engine 29.10.2.
- Provider: the `linux_amd64` release asset, sha256
  `399247230283113ef3eafd1c93620bc539a86d1456ad65db553890b36e653b45`, with its
  checksum and signature verified.
- Runner images, digest-pinned:
  - `ghcr.io/tzuh-hsu/garm-runner-noble@sha256:413e8614ae24b8bbc520f2b8a57b249106cb1a740a4e453253baac4fdbcdbb45`
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:f5ddd55797d5247df8bbebe3042ca7920c95963cc0fdc5921358657cb5ee2120`
- DinD image `docker:dind@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c`
  and a Docker Hub pull-through mirror.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 24.04, `none` | 30 PASS, 0 FAIL | both jobs succeeded on the second dispatch | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 30 PASS, 0 FAIL | both jobs succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--dind` + registry mirror | 61 PASS, 0 FAIL | the job, the container job and the job with `services:` succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--pool --non-jit` | 32 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |

- **A dispatch without a job.** GitHub accepted the first run for Ubuntu 24.04 but
  had created no job in it when the test gave up after five minutes. GARM got no
  message for it, so no runner was created. Its jobs started 15 minutes after the
  dispatch, by then on the Ubuntu 26.04 image, and succeeded. They are not counted
  here. A second dispatch for Ubuntu 24.04 ran normally.
- **Compiled packages in the pnpm store.** On both images, two jobs shared the
  repository's pnpm store. The first compiled `better-sqlite3` with the image's
  Node.js 24. The second set up Node.js 22, and pnpm compiled the package again for
  it. Back on Node.js 24, pnpm used the stored result of the first job. The package
  loaded each time.
- **New in the images.** The first job of both `none` cases had extra steps for what
  changed since `v0.4.1`:
  - without a setup step: `npm`, `yarn` and `pnpm install`, `npm ci`, `npx`,
    `npm install -g` and `pnpm/action-setup`, with Node.js 24;
  - `pip install` outside a virtual environment and the command it installs,
    `apt-get install` without `-y`, `clang++`, and GitHub's SSH host key;
  - lxml built from source, and `shellcheck`, `sqlite3`, `dig`, `7z`, `psql`,
    `mysql` and `xvfb-run`;
  - Chromium installed by Playwright, headless and in a window under `xvfb-run`;
  - `actions/setup-node` with Node.js 22, which wins over the image's version, and
    `erlef/setup-beam` with `ImageOS: ubuntu24` set on the step, on both images.
- **`services:`.** The PostgreSQL example of
  [Differences from GitHub-hosted runners](github-hosted-differences.md#docker-and-services)
  ran as written there.
- **Image signatures.** All three images passed `gh attestation verify` for this tag.
- **uv cache.** In both `none` cases, a compiled library from a numpy install shared
  its extent with the cache, on XFS. The control outside the volume shared none.
- **Skipped check.** The script skipped its disk probe check in every case. In `none`
  and `--pool --non-jit`, host GC was `off` in the gate entry's config, so there was
  no new probe result to compare. With `--dind`, the free space changed between the
  two readings.
- **Non-JIT registration token.** While the non-JIT runner registered, a normal
  user on the host sampled the command lines of all processes. The registration
  command was seen in 784 samples, and none contained a token.
- **Upgrade.** By hand, without a job: a config in use with `v0.2.19` loaded
  without a change and without a warning, and `ValidatePoolInfo` accepted the
  `extra_specs` in use with it.
- **Logs.** The provider log has no errors.

**Not run.** The CPU limit and downgrade cases of the `v0.4.0-rc.1` gate, and the
gate on arm64.

## `v0.4.1`, 2026-12-28 to 2026-12-29

The [live gate](live-gate.md) has been run end to end against a live GARM with
the draft release assets and the images of `v0.4.1`, from 2026-12-28 to
2026-12-29, on an amd64 host. There was no release candidate: these are the files
and images of the release itself, built from 31e17e3.

**Environment**

- GARM v0.2.2 (scale-set dispatch, no webhook; one pool for the non-JIT case);
  provider `interface_version` v0.1.0; Docker Engine 29.10.2, with its data on XFS
  with `reflink=1`.
- Provider: the `linux_amd64` release asset, sha256
  `333551ad4e59fc1e060afa124877cba0793a3e4bac213b7837a55c12411b4fe8`, with its
  checksum and signature verified.
- Runner images, digest-pinned:
  - `ghcr.io/tzuh-hsu/garm-runner-noble@sha256:1ed588accb9da2b669df7c90b1434da585e8c98f1a20b059e2212688c0fa7b4f`
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:6b9205bd03c7448ec924ec4646f1bdb604413372c21f8245a3a6bb73915cadcb`
- DinD image `docker:dind@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c`
  and a Docker Hub pull-through mirror.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 24.04, `none` | 30 PASS, 0 FAIL | succeeded on the third run | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 30 PASS, 0 FAIL | succeeded on the third run | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--dind` + registry mirror | 61 PASS, 0 FAIL | the job and the container job succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--pool --non-jit` | 32 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |

- **Two failed runs of the `none` jobs.** Both came from the uv step that was new
  in the test workflow, not from the release. `verify` and `postjob` passed each
  time. The first version called uv without installing it. The second accepted only
  a hard link as proof that uv had not copied, but on XFS uv clones the file
  (reflink), which leaves the link count at 1. The third version accepts a hard
  link, or a file whose extents are all shared, and adds a control.
- **uv cache.** In both `none` jobs, with uv 0.14.0, `UV_CACHE_DIR` was
  `/actions-runner/_work/.uv-cache`, and a compiled library from a numpy install
  shared its extent with the cache. The control, a cache in the container's own
  layer as before `v0.4.1`, shared none: a full copy. uv on ext4, where it would
  use a hard link, was not part of this run.
- **Skipped check.** The script skipped its disk probe check in `none` and
  `--pool --non-jit`, because host GC was `off` in the gate entry's config.
- **Non-JIT registration token.** While the non-JIT runner registered, a normal
  user on the host sampled the command lines of all processes. The registration
  command was seen in 868 samples, and none contained a token.
- **Upgrade.** By hand, without a job: a config in use with `v0.2.19` loaded
  without a change and without a warning, and `ValidatePoolInfo` accepted the
  `extra_specs` in use with it.
- **Rejected values.** `ValidatePoolInfo` rejects a `runner_cpus` above the
  operator's value, and an `extra_env` value with a line break.
- **Logs.** The provider log has no errors.

**Not run.** The CPU limit and downgrade cases of the `v0.4.0-rc.1` gate, and the
`dockerverify` suite on this commit.

## Release candidate `v0.4.0-rc.1`, 2026-12-27

The [live gate](live-gate.md) has been run end to end against a live GARM with
the draft release assets of `v0.4.0-rc.1`, on 2026-12-27, on an amd64 host.
`v0.4.0` was tagged on the same commit, 731be4a.

**Environment**

- GARM v0.2.2 (scale-set dispatch, no webhook; one pool for the non-JIT case);
  provider `interface_version` v0.1.0; Docker Engine 29.10.2.
- Provider: the candidate's `linux_amd64` release asset, sha256
  `dc28e21a0a1c03b26c0929d57af7464479c41d11b35288f6256066f5006cadb9`, with its
  checksum and signature verified.
- Runner images, digest-pinned:
  - `ghcr.io/tzuh-hsu/garm-runner-noble@sha256:8289fba0058e6b6a871c64247bae355adebb5431a81a19ecb6fa5ae71c9a8f67`
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:c505ee25a17d14b5a302b5daaea5103f21f7f896210ee9cbbb0f1e8846ab5f76`
- DinD image `docker:dind@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c`
  and a Docker Hub pull-through mirror.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 24.04, `none` | 30 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 30 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--dind` + registry mirror | 61 PASS, 0 FAIL | the job and the container job succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--pool --non-jit` | 32 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |

- **Skipped check.** The script skipped its disk probe check in `none` and
  `--pool --non-jit`, because host GC was `off` in the gate entry's config.
- **Non-JIT registration token.** While the non-JIT runner registered, a normal
  user on the host sampled the command lines of all processes. The registration
  command was seen in 1,191 samples, and none contained a token.
- **CPU limits.** By hand, on a DinD flavor with `runner_cpus = "1"` and
  `dind_cpus = "1"`: a job kept four processes busy in the runner and four in a
  nested container. Both containers had `cpu.max` `100000 100000`, and each used
  1.00 CPU over 30 seconds.
- **Upgrade.** By hand, without a job: a config in use with `v0.2.19` loaded
  without a change and without a warning, and `ValidatePoolInfo` accepted the
  `extra_specs` in use with it.
- **Downgrade.** By hand, without a job: `v0.3.0` and `v0.2.19` reject
  `runner_cpus` and `dep_cache` in `extra_specs`, and accept the pool again once
  the keys are removed.
- **Rejected values.** `ValidatePoolInfo` rejects a `runner_cpus` above the
  operator's value, and an `extra_env` value with a line break.
- **Logs.** The provider log has no errors.

**Live test suite.** All 38 tests of the `dockerverify` suite passed on the same
commit, with none skipped, in a
[GitHub-hosted run](https://github.com/TzuH-Hsu/garm-provider-docker/actions/runs/51964812681)
on amd64 with Docker Engine 29.4.2. They use a provider and runner images built
from the checkout, simulated GARM calls and simulated jobs, not a live GARM. They
cover these additions of `v0.4.0`:

- the Go dependency cache with the Ubuntu 24.04 image: reuse offline, concurrent
  jobs, tiers, damage, rotation, and the trust gate with simulated events;
- a CA bundle from GARM, in the runner's system store and environment;
- a proxy from GARM, which the DinD daemon uses for its pulls.

**Not run.** A proxy or a CA bundle set in a live GARM, the Go dependency cache
in a real job on amd64, and a Docker daemon restart while a new runner is
watched.

## Release candidate `v0.3.0-rc.1` on amd64, 2026-12-26

The [live gate](live-gate.md) has been run end to end against a live GARM with
the draft release assets of `v0.3.0-rc.1`, on 2026-12-26, on an amd64 host.
`v0.3.0` was tagged on the same commit, ef5fc32. This run closes the two gaps of
the [host GC run on amd64](#v030-rc1-host-gc-on-amd64-2026-12-25): real jobs, and
the downgrade case with a longer wait.

**Environment**

- GARM v0.2.2 (scale-set dispatch, no webhook); provider `interface_version`
  v0.1.0.
- Provider: the candidate's `linux_amd64` release asset, sha256
  `eef80b73c0f080f69539481a0953a91db63823a2ff7b84e4a0a370e186707ef1`, with its
  checksum and signature verified.
- Runner images, digest-pinned:
  - `ghcr.io/tzuh-hsu/garm-runner-noble@sha256:775f85648bac5e3e393693bfa02e797c3433102a06fcc41bcd264f7a5bc0adbf`
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:4912fae24e2e58f0046174bc53fa53b1add6ba7ee241199dae5a48c3ff7f8e5a`
- DinD image `docker:dind@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c`
  and a Docker Hub pull-through mirror.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 24.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--dind` + registry mirror | 59 PASS, 0 FAIL | the job and the container job succeeded | 2 PASS, 0 FAIL |

- **Script.** The counts are those of the script of the `v0.2.19-rc.1` run. The
  script on `main` ran beside it on the same containers: 30, 30 and 61 PASS,
  0 FAIL. It skipped its disk probe check, because host GC was `off` in the gate
  entry's config.
- **Status reports.** The provider reported each of these runners `idle` and
  reported no exit.
- **Downgrade to `v0.2.19`.** By hand, on a second Docker daemon: `v0.2.19` read
  the records of `v0.3.0-rc.1`, `host-gc status` and `ListInstances` worked, and
  its next round, about 10 minutes later, probed the disk again.
- **Logs.** The provider log has no errors.
- **Not run.** `--pool --non-jit`, and host GC rounds beside these jobs. Both were
  run [on an arm64 host](#v030-changes-on-an-arm64-host-2026-12-25).

## `v0.3.0-rc.1`: host GC on amd64, 2026-12-25

The disk probe of host GC
([#137](https://github.com/TzuH-Hsu/garm-provider-docker/pull/137)), host GC on a
full disk, and a downgrade to `v0.2.19` have been run by hand on an amd64 host with
the draft release asset of `v0.3.0-rc.1`, on 2026-12-25. No job ran. The runs with
real jobs for this version are those
[on an arm64 host](#v030-changes-on-an-arm64-host-2026-12-25).

**Environment**

- Provider: the candidate's `linux_amd64` release asset, sha256
  `eef80b73c0f080f69539481a0953a91db63823a2ff7b84e4a0a370e186707ef1`, with its
  checksum and signature verified. It was invoked by hand with a made-up controller
  ID, without GARM.
- A second Docker daemon on the host, in its own network namespace, with the
  classic overlay2 image store on XFS loopback disks of 6 GB.

**Results**

| Case | Result |
|---|---|
| Layers and volumes on one disk | One reading, `both.*`; no `volumes.*` or `layers.*` |
| Layers on a second disk | `volumes.*` with `counts=yes` and `layers.*` with `counts=advisory`; no `both.*` |
| One disk with `overlay2.size=2G` | Two readings. `layers.*` gives the 2 GiB limit of one container, not the disk. It is `advisory`, so it does not set the pressure level |
| Act mode, no free space | The round exits 3 with the daemon's `no space left on device`. No container, volume or image was created or removed, and `ListInstances` still works |
| After space is freed | The next round has a fresh probe and `pressure=none` |
| `v0.2.19` on the records of `v0.3.0-rc.1` | `host-gc status` and `ListInstances` work. The next round of `v0.2.19` was not shown to probe again, see below |
| A copy of a working `v0.2.19` config, which sets no `extra_env` | Accepted without a warning |

- **`overlay2.size`.** This is why `layer_filesystem = "use"` is only for hosts
  without a per-container size limit: the reading would be of that limit.
- **Deviation.** The old version's round came 4 minutes after the last probe, inside
  the 5 minutes in which this config reuses a result. So it did not show a fresh
  probe by the old version. The case was repeated with a longer wait
  [on an arm64 host](#v030-changes-on-an-arm64-host-2026-12-25), where it did.
- **Not run here.** Real jobs with the `linux_amd64` asset and the amd64 runner
  images, and the round above with a longer wait on amd64. Both were run
  [a day later](#release-candidate-v030-rc1-on-amd64-2026-12-26).

## v0.3.0 changes on an arm64 host, 2026-12-25

The changes in v0.3.0 have been run against a live GARM and GitHub on an arm64
host, on 2026-12-25. This is the first recorded run on arm64. It covers runner
exit reports ([#134](https://github.com/TzuH-Hsu/garm-provider-docker/pull/134)),
log retention, config checks, `extra_env` and teardown
([#136](https://github.com/TzuH-Hsu/garm-provider-docker/pull/136)), the host GC
disk probe ([#137](https://github.com/TzuH-Hsu/garm-provider-docker/pull/137)),
and `job_hooks` set in the provider config.

The run had two parts:

- **The script**, at d774572
  ([#163](https://github.com/TzuH-Hsu/garm-provider-docker/pull/163)): `none`,
  `--dind` and `--exit-report`, each on a scale set, and `--pool --non-jit` on a
  temporary pool, with the Ubuntu 24.04 image; `none` and `--dind` also with the
  Ubuntu 26.04 image.
- **Cases run by hand.** Each was a scale set or pool made by hand and, where it
  needed one, a job of a small workflow in the test repository.

**Environment**

- GARM v0.2.2 in a container, without a webhook; provider `interface_version`
  v0.1.0.
- Docker Engine 29.9.0, arm64, kernel 7.0, the classic overlay2 image store, in
  a privileged Docker container on Docker Desktop for Mac with 3 GB of memory.
- The script ran in release mode with the published `v0.3.0-rc.1` files: the
  `linux_arm64` provider binary (`8b1283cf...`, given as `LOCAL_PROVIDER_BIN`
  after its checksum was verified) and the runner images, pinned by digest:
  `garm-runner-noble` (`775f8564...`) and `garm-runner-resolute`
  (`4912fae2...`). The DinD image was `docker:dind` (`2e5afaf0...`).
- Provider, by hand: a local build of the three pull requests merged together, and
  for the last log retention case and later ones a build with the fix below. Apart
  from comments, its code is that of `main` at 771574d. The `job_hooks` cases used
  the `linux_arm64` release asset of `v0.3.0-rc.1`, with its checksum verified.
- Runner image, by hand: `garm-runner-noble:v0.2.19` (Ubuntu 24.04, arm64) with
  the entrypoint of the changes under test. Its hook files are those of `main`.
- Downgrade case: the `linux_arm64` release asset of `v0.3.0-rc.1` and a local
  build of the `v0.2.19` tag, invoked by hand with a made-up controller ID.

**Results of the script**

| Variant | Image | `verify` | Jobs | `postjob` |
|---|---|---|---|---|
| `none` | Ubuntu 24.04 | 29 PASS, with the disk probe reported as `both` | succeeded | 2 PASS |
| `--dind`, without a registry mirror | Ubuntu 24.04 | 54 PASS; the disk probe check was skipped | both succeeded, including the container job | 2 PASS |
| `none` | Ubuntu 26.04 | 29 PASS, with the disk probe reported as `both` | succeeded | 2 PASS |
| `--dind`, without a registry mirror | Ubuntu 26.04 | 55 PASS, with the disk probe reported as `both` | both succeeded, including the container job | 2 PASS |
| `--pool --non-jit` | Ubuntu 24.04 | 30 PASS; the disk probe check was skipped | succeeded | 2 PASS, after the pool was deleted |
| `--exit-report` | Ubuntu 24.04 | 3 PASS: the exit code and last output in GARM, and the same exit in the provider's log | none needed | skipped by design |

The first job on `none` with Ubuntu 24.04 failed in `pnpm/action-setup`: a case run by hand had left
a directory of another user in the repository's pnpm cache volume. With its owner
corrected, the job succeeded.

On the non-JIT pool, GARM had not deleted the finished runner after 120 seconds.
This is the known limitation that the script names: GARM reports status only for
JIT runners. Removing the runner through GARM cleaned everything up.

**Results by hand**

| Case | Result |
|---|---|
| Runner exits before it listens for jobs, scale set and pool | GARM got `exited with code 7` and the last output about 3 seconds after the exit; the status stayed `installing`. GARM replaced the runner, with never more than one at a time |
| Runner exits after the status timeout | the timeout message first, then the exit about 4 seconds after it happened |
| Runner deleted while it starts | no exit was reported, and the watcher ended within 7 seconds |
| DinD sidecar stopped while the runner starts | the runner ended with code 1 and GARM got the reason, the Docker daemon readiness timeout |
| Jobs on a scale set and on a pool, also after a status timeout | succeeded; no exit was reported |
| Unknown config keys | one warning per create, with the count and the names; none on list and delete |
| Reserved `PYTHONPATH` in `extra_env` | every create failed and named the variable; no container or network was left, and another scale set kept working |
| Log retention during a job | with 7 days and, after the fix below, with 0 days: the job succeeded and its log on GitHub was complete |
| Volumes and image layers on one disk | reported once, as `both`, in every round |
| Volumes and image layers on two disks | reported as `volumes` and `layers`, in both rounds |
| `v0.2.19` on the host GC records of `v0.3.0-rc.1`, without GARM | `host-gc status` and `ListInstances` work. Its next round, more than 9 minutes later, probed the disk again and ended with `pressure=none`. It reported the one disk as `volumes` and `layers`, which #137 changes to `both` |
| DinD image cache | the second job reused the slot's images |

`job_hooks` in the provider config, on scale sets, with a 0-byte `pnpm` placed in
the repository's pnpm cache volume:

| Config | `extra_specs` | Store | Result |
|---|---|---|---|
| unset (default `fail`) | none | damaged | job failed at `Set up runner` with the error annotations |
| `warn` | none | damaged | job succeeded with the warning annotation |
| `off` | none | damaged | job succeeded with no annotation |
| `off` | `{"job_hooks":"fail"}` | damaged | job failed at `Set up runner`: the pool's value wins |
| unset | none | planted file removed | job succeeded with no annotation |

- **Found and fixed.** With `retention_days = 0`, a cleanup during a job deleted
  log files that the runner had not uploaded yet, and the job's log was missing
  on GitHub. v0.2.19 does the same. The fix is part of #136: files in the
  runner's upload folders are now kept for at least 6 days.
- **GARM restarted in its container.** The status watcher ends with it, as
  [the config reference](config-reference.md) says, and the runner's status
  stayed `installing`.
- **Not run.** The registry mirror check of the script, DinD under
  Sysbox, webhooks, and the disk probe while a job writes heavily: that job ran
  out of the test daemon's 3 GB of memory.

## Release candidate `v0.2.19-rc.1`, 2026-12-24

The [live gate](live-gate.md) has been run end to end against a live GARM with
the draft release assets of `v0.2.19-rc.1`, on 2026-12-24. `v0.2.19` was
tagged on the same commit, a1b661a. This run covers the repaired runner images
([#145](https://github.com/TzuH-Hsu/garm-provider-docker/pull/145)): `npm` and
`npx` in the runner's bundled Node. The provider's code is that of `v0.2.18`, so
its full-disk and downgrade cases were not repeated.

**Environment**

- GARM v0.2.2 (scale-set dispatch, no webhook); provider `interface_version`
  v0.1.0.
- Docker Engine 29.10.2, amd64.
- Provider: the candidate's `linux_amd64` release asset, sha256
  `1a466784b8ef0eb738fac5ce64b831ddf4a82e17a3be51c3d7ce75486d311b4a`, with its
  checksum and signature verified.
- Runner images, digest-pinned, with actions/runner 2.339.1:
  - `ghcr.io/tzuh-hsu/garm-runner-noble@sha256:16aff931b8699ec1ae52e168d6c14ba78093bfab515a4e71113470514695dcba`
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:ddfca07a0265744bed77ed24d1dddb54905655bb5b63e91e61a6c76e380102f9`
- DinD image `docker:dind@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c`
  and a Docker Hub pull-through mirror.

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 24.04, `none` | 28 PASS, 0 FAIL | succeeded, with `actions/setup-node` and then `pnpm/action-setup` | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 28 PASS, 0 FAIL | succeeded, with `pnpm/action-setup` on the bundled `npm` | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--dind` + registry mirror | 59 PASS, 0 FAIL | the job and the container job succeeded, with `pnpm/action-setup` on the bundled `npm` | 2 PASS, 0 FAIL |

- **Logs.** The provider log has no errors.
- **Not run.** `--pool --non-jit`. Host GC was `off` in the gate entry's config.

## Release candidate `v0.2.18-rc.1`, 2026-12-23

The [live gate](live-gate.md) has been run end to end against a live GARM with
the draft release assets of `v0.2.18-rc.1`, on 2026-12-23. `v0.2.18` was
tagged on the same commit, 6a304e5. This run covers the new runner version,
2.339.1 ([#142](https://github.com/TzuH-Hsu/garm-provider-docker/pull/142)), and
the warning about a disk that is too full for host GC to run
([#141](https://github.com/TzuH-Hsu/garm-provider-docker/pull/141)).

**What this run missed.** The runner images of this candidate and of `v0.2.18`
have no `npm` in the runner's bundled Node, so `pnpm/action-setup` fails there in
a job that has not set up Node.js. No job of this gate used that action. `v0.2.19`
repairs the images, and the gate's jobs have run the action since then.

**Environment**

- GARM v0.2.2 (scale-set dispatch, no webhook); provider `interface_version`
  v0.1.0.
- Docker Engine 29.10.2, amd64.
- Provider: the candidate's `linux_amd64` release asset, sha256
  `cfaa4406407e825b52f71479eda34cca9d87f9ce67d75efc2dc010d5495cac2e`, with its
  checksum and signature verified.
- Runner images, digest-pinned, with actions/runner 2.339.1:
  - `ghcr.io/tzuh-hsu/garm-runner-noble@sha256:0da368ab8c57c35d3f54ac6cc7559fef87ab7363a92d972c8501370ec23c1466`
  - `ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:7d5bcf0390f9af48823a7ad3adb6a34657c02cbc28875ce90c7c24dac18a8ace`
- DinD image `docker:dind@sha256:2e5afaf0dca61bfd7da2939d4d446772b9fdcd2f9da0d18a4613d4a454dfb30c`
  and a Docker Hub pull-through mirror.
- For the full disk: a second daemon with the classic image store and its data on
  a 6 GiB XFS loop filesystem, as in the
  [act mode run](#host-gc-act-mode-adr-007-2026-12-22).

**Results**

| Variant | `verify` | GitHub jobs | `postjob` |
|---|---|---|---|
| Ubuntu 24.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `none` | 28 PASS, 0 FAIL | succeeded | 2 PASS, 0 FAIL |
| Ubuntu 26.04, `--dind` + registry mirror | 59 PASS, 0 FAIL | the job and the container job succeeded | 2 PASS, 0 FAIL |

The log of every job shows the job-started hook and runner 2.339.1.

| Case, provider run by hand | Result |
|---|---|
| Completely full disk, `mode = "log"` and `mode = "act"` with `refuse` | `host-gc run` exits 3 with the warning and its advice, and a create gives the same warning. The create fails and leaves nothing, and `ListInstances` still exits 0 |
| The same disk with space again | a new round runs and creates get past the disk check |
| Downgrade to `v0.2.17` | with `mode = "log"`, the config and a DinD spec pass its validation, and `ListInstances` exits 0. A wipe's tombstone and the cache volumes stay |

- **A wrong check.** The first full-disk pass ran in log mode, but one check
  after it expected the `reclaim=tried` of an act round and failed. The pass in
  act mode is the one that this check fits, and it passed.
- **Logs.** The provider log of the GARM runs has no errors.
- **Not run.** `--pool --non-jit`, and host GC act mode under real jobs: host GC
  was `off` in the gate entry's config.

## Host GC, act mode (ADR-007), 2026-12-22

Host GC rounds in act mode from #111
([ADR-007](adr/ADR-007-host-cleanup.md), phase 2) have been run against real
Docker daemons with a local build of #111's last head, 4a05368, on 2026-12-22.
This run covers volume wipes, image removals, what must never be removed, killed
helpers and rounds, stale and incomplete protection records, disk pressure and
`hard_pressure_action = "refuse"`, a completely full disk, a downgrade to
`v0.2.17`, and the three script variants as a regression check. No act round ran
for a controller that GARM knows: every one ran for a controller ID made up for
the gate.

The run had three parts:

- **The host's own daemon**, which uses the containerd image store. Act rounds of
  a made-up controller ran on planted volumes and `busybox` images.
- **A second daemon** on the same host, with the classic image store and its
  data on a 6 GiB XFS loop filesystem. The disk pressure, full disk, kill and
  stale record cases ran there, with several made-up controllers and entries.
- **The script**, release mode with `LOCAL_PROVIDER_BIN`: `none` and `--dind` on
  a scale set, `--pool --non-jit` on a temporary pool. Host GC was `off` in the
  gate entry's config.

The binary was invoked by hand (`ListInstances`, `ValidatePoolInfo`,
`CreateInstance`, `host-gc run`). Evidence came from the result containers'
`garm.docker/gc.*` labels, the `host GC round` lines, and object lists and
volume contents before and after.

**Provider build**

| Commit | sha256 | Cases run on it |
|---|---|---|
| 4a05368 | `e36c9c93b82fa4e5c3112f3c740774a8ae44991c993bcd9573356b3969cb5dea` | every case except the downgrade, which ran the `v0.2.17` binary |

The script ran from a checkout of the same commit.

**Environment**

- GARM v0.2.2, one controller.
- Docker Engine 29.10.2, amd64.
- Runner image: `ghcr.io/tzuh-hsu/garm-runner-resolute:v0.2.17`,
  `sha256:7b2fdf2701d8ba29ec3c04c35775396e0a54b5e66ef548b3b41b600d4b1172aa`.

**Results: the host's daemon (containerd image store)**

| Case | Result |
|---|---|
| Volume wipes | five eligible volumes, one referenced by a container and one with its seed lock held. The first two rounds wiped 2 and 1, and reported the others as `referenced:1`, `lock_busy:1` and, at the cap of 4 attempts, `cap:1`. A third round wiped the locked volume after its lock was released. The referenced volume and two that were not eligible kept their contents. A wiped externals volume keeps its two marker files by design |
| Image removal | an eligible image was removed. One with a tag stayed, and so did the images in use. An image mounted by a container that was never started stayed (`remove_refused=1`) and was removed in the round after that container was gone |
| Unpinned images | an entry with `allow_unpinned_runner_image`: `images_blocked=allow_unpinned`, 3 retired, 0 removed |
| Rollback | after the config went back to an older image, that image was protected again and the newer one was not |
| DinD slot volume | never listed in a decision, never claimed, contents unchanged over every act round |
| Other objects on the daemon | cache volumes and images that the gate did not create were the same before and after |

**Results: the second daemon (classic image store)**

| Case | Result |
|---|---|
| Call time | 20 `ListInstances` calls on a busy host: 15 ms median, 33 ms p95, 221 ms at most |
| Wipe helper killed | killed 5 s into a volume with 60,000 entries, with 12,571 moved to the trash directory. That round wiped nothing, and the next one emptied the volume in 34 s. Ten `ListInstances` calls meanwhile took 23 ms median and 148 ms at most |
| Caller killed | the round finished on its own |
| Round killed at its probe | the next round reported `guard=busy`. The first one after the guard's deadline reported `guard=recovered` with a fresh probe |
| Records lost | after the controller's grace records were deleted, an eligible volume went back to `in_grace` and was not wiped |
| Stale record | with one entry's record stale: `volumes=log_only`, and an eligible volume kept its contents. After the entry reported again, the next round wiped it |
| Stale and incomplete records | `protection=incomplete`, `images_blocked=protection_incomplete`, 2 eligible and 0 removed. Once the incomplete record was corrected, the next round removed an image |
| Tagged image | an eligible image that got a tag in its own repository stayed, with its tag |
| Image not on the host | an entry whose runner image is not pulled: a volume of another OS in its generation stayed protected, and the round logged the entry's config key. A volume of a generation that no entry uses was `in_grace` |
| `refuse`, near full | at 314 MB free of 6.4 GB: `pressure=hard`, and creates were refused after 60 ms and 261 ms and left nothing |
| `refuse`, old reading | still refused with a reading about 30 minutes old. At 38 minutes a warning said that the reading was too old, and the create went on |
| Disk completely full | `host-gc run` exited 3 with `cannot claim the round`. A create failed and left nothing, and `ListInstances` exited 0. After space was freed, the next round read `pressure=none` and creates went past the disk check. **Deviation:** this case failed as written and passed only by a corrected criterion, see below |
| Anonymous volumes | the count was the same at the end of every phase, on both daemons |

**Results: the script, as a regression check**

| Variant | Result |
|---|---|
| `none`, scale set | `verify` 28 PASS, 0 FAIL; job succeeded; `postjob` 2 PASS, 0 FAIL. **Deviation:** a first attempt with the Ubuntu 24.04 image is void, see below |
| `--dind` + registry mirror, scale set | `verify` 59 PASS, 0 FAIL; both jobs succeeded; `postjob` 2 PASS, 0 FAIL. **Deviation:** third attempt. The first had 58 PASS and 1 FAIL, because the registry mirror was unreachable, a fault of the test setup and not of the provider. In the second, `verify` had 59 PASS, but GitHub held the second job in its queue for over 14 minutes without offering it to GARM, and it was cancelled |
| `--pool --non-jit` | `verify` 30 PASS, 0 FAIL; job succeeded; `postjob` 2 PASS, 0 FAIL |

The provider log had no `level=ERROR` line and GARM's journal no provider error
in the passing runs.

**Results: downgrade**

`v0.2.17` refuses a config with `mode = "act"` at load, so set `log` or `off`
before a downgrade. With such a config, `ValidatePoolInfo` with `{}` and
`ListInstances` exited 0 with an act mode tombstone present, and left it and its
volume unchanged. A DinD spec was not checked.

**Deviations and findings**

- **No round runs on a completely full disk.** A round's claim is a container,
  and Docker cannot create one without space. This is the same in every version
  since `v0.2.15`. The case was therefore changed before the run from "reports
  hard pressure" to "fails safely and recovers".
- **Throttle stamps on a full disk.** That case also required identical object
  lists before and after, and failed on that: three expired
  `garm-sweep-stamp-*` containers were gone, because the provider replaces an
  expired stamp by removing it first. `v0.2.15` and `v0.2.17` have the same code.
  The maintainer then corrected the criterion to allow this if the stamps return,
  which they did once there was space. Volumes, images and all other containers
  were identical.
- **Images removed earlier than planned.** The wipe rounds on the host's daemon
  started later than planned. By then the grace of three test images had passed,
  so those rounds removed them. They were pulled again for the image removal
  cases.
- **The Ubuntu 24.04 image of `v0.2.17` got no job.** It carries actions/runner
  2.336.0, whose end date in GitHub's API is 2026-11-05. The runner came online
  and the job stayed queued. That the version is the cause is likely, but no
  message said so. The script variants ran on the Ubuntu 26.04 image instead.

**Teardown**

The gate binary and config were restored. The made-up controllers' objects, the
second daemon and its filesystem, and the temporary pool were removed; the
second daemon's leftover containerd leases and content were removed by hand. No
burst guard, tombstone or round process was left.

## Host GC, log mode (ADR-007), 2026-12-08 to 2026-12-09

Host GC rounds in log mode from #110
([ADR-007](adr/ADR-007-host-cleanup.md), phase 1) have been run end to end
against a live GARM with a local build of #110's last head, 2930558, on the
Ubuntu 26.04 image, from 2026-12-08 to 2026-12-09. This run covers the
protection record, the round's result and log line, one round per window
alongside GARM's own calls, the superseded and eligible decisions, the disk
probe, the record count and round duration, coexistence with production jobs
on the same host, failure injection, `mode = "off"`, the `host-gc`
subcommands, a downgrade to `v0.2.14`, and the three script variants as a
regression check. Act mode (#111) is not part of this run, and neither is the
Ubuntu 24.04 image.

The run had three parts:

- **Rounds through GARM.** The gate provider entry's config set
  `[host_gc] mode = "log"` with its defaults and `[logging]` at `debug` to a
  file. GARM's own calls to that entry, and `host-gc run` by hand, started the
  rounds for the host's real controller, across several windows.
- **A second controller.** Cases that plant fixtures, kill processes or change
  the config ran against a second controller ID that GARM does not know, with
  its own config and log file. The binary was invoked by hand with GARM's
  environment (`ListInstances`, `ValidatePoolInfo`) and through `host-gc run`
  and `host-gc status`. Every fixture carried that controller's labels, so
  the real controller's volumes and images were never touched.
- **The script.** Release mode with `LOCAL_PROVIDER_BIN`, `-y`: `none` and
  `--dind` on a scale set, `--pool --non-jit` on a temporary pool. Its
  preflight rewrites the gate config, so these rounds ran with the
  `[host_gc]` defaults and without `[logging]`, and their results carried the
  `no_log_file` notice.

Evidence came from the result containers' `garm.docker/gc.*` labels, the
`host GC round` lines, `host-gc status`, `docker ps` and `docker volume ls` by
label, the production provider's log and GARM's journal.

**Provider build**

Cross-compiled for linux/amd64 with Go 1.27.4 from a clean tree
(`-trimpath`, `CGO_ENABLED=0`, version stamped with `-X main.Version`) and
passed with `LOCAL_PROVIDER_BIN` and `LOCAL_PROVIDER_SHA256`. The VM's
checkout, which the script ran from, was the same commit. #110 does not change
`scripts/`.

| Commit | `GetVersion` | sha256 | Cases run on it |
|---|---|---|---|
| 2930558 | `gate-2930558` | `48f55b40ab70676b0cd35fd85d552501a7bdbff032b19791453693a4e25478d9` | every case except the downgrade, which ran the `v0.2.14` binary |

**What was released**

- 2930558 is the last head of #110. It was merged as cb0bebb with the same
  tree, and `v0.2.15` is tagged on the changelog commit after it.
- No published release asset was run.

**Environment**

- GARM v0.2.2, one controller. The host's production provider entry, on
  `v0.2.14`, shares that controller and ran jobs throughout.
- Docker Engine 29.10.1, amd64.
- Runner image: `ghcr.io/tzuh-hsu/garm-runner-resolute:v0.2.14`, resolved by
  the preflight to
  `sha256:3224b7c7dcbf877e9601477f8e1fd8fcd43a1f525c543ec9107da92495f3e3f5`.
- The `--dind` `verify` used the Docker Hub pull-through mirror of earlier
  runs.
- A case ran only while no production runner was active or being created,
  IO pressure was low and at least 20 GiB was free. Production CI kept the
  host busy for about 2 h 45 min before the `--dind` and `--pool --non-jit`
  runs.

**Results: rounds through GARM**

| Case | Result |
|---|---|
| Install | `ValidatePoolInfo` with `{}` and with a DinD spec, and `host-gc status`, exited 0; the staged binary matched the build |
| Protection record | one `garm-gcprot-*` record for the gate config; its contents matched that config (cache generation, pnpm major, runner image digest, OS, DinD image) |
| Result and line | `mode=log`, `reads=ok`, `protection=ok`, `volumes=decided`, `images=decided`, `wiped=0`, `images_removed=0`, `deadline_hit=false`, `active_controllers=1`, `provider_entries=1`, no notices; the per-volume `debug` lines were in the log file |
| One round per window | five windows in a row, one `host GC round` line each; the first round was started by a GARM call and the rest by `host-gc run`. At every check the controller had one claim and one result. No window boundary raced a GARM call, so contention is covered by the second controller's case below |
| Superseded decision | `superseded=21`: 19 externals volumes of older runner images, and two test caches of an older OS. The current runner image's externals volume was not superseded |
| Disk probe | free and total bytes matched `df` within 1 MB, and `build_cache_bytes` matched `docker system df`. **Deviation:** see the filesystem bug below |
| Records and duration | `records` went from 2 to 23 after the first round that decided, then stayed the same; `duration_ms` 232 to 521; `guard=held` only on rounds whose probe was due, `not_needed` otherwise |
| GARM's calls | on the idle gate entry, GARM called `ListInstances` 8 times in about 18 minutes and `CreateInstance` not at all |
| Coexistence with production | the production provider's log had 1,986 lines and 0 at `level=ERROR` over the whole run, and GARM's journal had no provider errors. The production throttle stamps were renewed on their usual schedule, and every production cache volume and image present before the run was present after it |

**Results: the second controller**

| Case | Result |
|---|---|
| `mode = "off"` | no claim, result or protection record appeared; the inline housekeeping ran (its throttle stamps appeared) and removed a leaked helper. `host-gc run` printed `mode is off; nothing to do` and exited 0, and `host-gc status` printed `no host GC result found`. **Deviation:** the plan missed that `off` also runs the inline idle-slot GC and diagnostic-log prune, which claimed their throttle stamps; those stamps were removed and the slot fixture recreated before the next cases |
| Call bound | the first log-mode call of a window, with the probe and the slot GC due, took 203 ms; ten more calls took 112 ms median and 124 ms at most, against the 5 s bound. No call logged `observation stopped early` |
| Diagnostic-log prune | in a round, with its stamp removed: `housekeeping=reaper,diag_prune`, and none of the five concurrent calls in that window printed prune output |
| One round per window | five concurrent `ListInstances` calls and one `host-gc run` in one window: `host-gc run` won the claim and ran the round; the calls ran none and exited 0 in 282 to 329 ms. The window had one claim, one result and one line |
| `host-gc run` | without a controller ID: exit 2, `no controller ID; pass --controller or set GARM_CONTROLLER_ID`; with an unreachable daemon: exit 3, `cannot start a round: reading the daemon's time: ...`; otherwise `round of window N done`, exit 0 |
| `host-gc status` | printed the controller, the result's name, its fields and its notices; without `--controller` it listed every controller. It changed no object |
| Leaked-helper reaper | the round logged `reaped leaked cache-helper container(s) count=2` for two exited helpers without an instance name, both older than 2 minutes by then; a helper with an instance name was kept |
| Idle-slot GC | a slot fixture without a marker: `slots_probed=1`, `slots_wiped=1`, `DinD slot GC: wiped a slot ... reason=no_marker`; the volume was kept and was not counted as superseded |
| Superseded fixtures, log mode | first round: `superseded=2`, `in_grace=2`, `volume_records_written=2` for an old-generation toolcache volume and an old externals volume; a current one and one without an OS label were not listed. A round 60 minutes later: `eligible=2`, `in_grace=0`, `wiped=0`, and the four fixtures' creation times and contents were unchanged |
| Caller killed | **Deviation:** the first attempt was void, because the round finished in 0.56 s, before the check. On the retry the round ran in its own session (its process group and session ID differed from the caller's), stayed alive after the caller was killed, and wrote a full result |
| Guard left by a killed round | **Deviation:** the first attempt was void, because the probe helper lives for milliseconds and 0.2 s polling missed it. On the retry, driven by Docker events, `host-gc run` was killed with SIGKILL as soon as it created the burst guard. The next two windows logged `guard=busy probe=cached` with the guard still present; the first window after the guard's deadline logged `guard=recovered probe=fresh`, the `guard_recovered` notice and `DinD slot: reaped a stale burst guard left by a dead holder`, and the guard was gone |
| No init | the provider as PID 1 in a container with the host's Docker socket and no network: exit 0, a placeholder result with `round=not_started reason=no_reaper` and the `no_reaper` notice, and no claim. A second call the same day left the notice's time unchanged. With `--init`, the call started the round and a full result followed |
| Config changed within a window | the next call replaced the protection record at once; there was still one record. Reverting did the same |
| Anonymous volumes | the count of dangling anonymous volumes on the host was the same before and after every phase |

**Results: the script, as a regression check**

| Variant | Result |
|---|---|
| `none`, scale set | `verify` 28 PASS, 0 FAIL; job succeeded; `postjob` 2 PASS, 0 FAIL; the round result read `mode=log reads=ok` |
| `--dind` + registry mirror, scale set | `verify` 59 PASS, 0 FAIL; job succeeded; `postjob` 2 PASS, 0 FAIL; `mode=log reads=ok` |
| `--pool --non-jit` | `verify` 30 PASS, 0 FAIL, including the registration token absent and `.delivered` present; job succeeded; `postjob` 2 PASS, 0 FAIL; `mode=log reads=ok`. **Deviation:** the first attempt was void, because the harness skipped `watch` before dispatch, so `verify` read stale instances and reported `verification window missed`. As at 950607f, GARM kept the non-JIT runner `pending` and deleted it at its bootstrap timeout, about 23 minutes after the job |

GARM's journal had no provider errors during any of the three.

**Results: downgrade**

The gate binary was replaced with `v0.2.14` and the log-mode config kept.
`ValidatePoolInfo` with `{}` and with a DinD spec, and `ListInstances`, exited
0: `v0.2.14` ignores `[host_gc]`. Over 10 minutes of GARM's calls, no claim,
result, probe or protection record changed; only the two throttle stamps that
`v0.2.14` itself renews (`garm-cachegc-stamp`, `garm-sweep-stamp`) were
recreated. No provider errors.

**Bugs found during the run**

- **One filesystem seen as two.** The probe compares the filesystem ID of the
  helper's `/` with that of the probe volume to decide whether image layers
  and volumes share a disk (`both`). The helper's `/` is an overlay mount,
  whose filesystem ID differs per mount, so `both` is never detected: on this
  host, where both are on one disk, each probe reported two filesystems with
  the same numbers and a different `layers` ID every time. The pressure level
  is unchanged, since both readings are the same. Not fixed in `v0.2.15`.
- **Gate plan gaps.** `mode = "off"` runs the idle-slot GC and the
  diagnostic-log prune inline, so a case that turns `off` on claims their
  stamps for the cases after it. Recorded under `mode = "off"` above.

**Teardown**

The gate binary and config were restored, and the binary again matched the
one production runs. The real controller's host GC objects (claims, results,
probe readings, protection records, `garm-gcrecord-*` and `garm-gc-probe-*`
volumes) were removed by name after their labels and controller ID were
checked; the throttle stamps that `v0.2.14` uses were kept. The second
controller's fixtures were removed, the temporary pool was deleted, and the
test repository's workflow was restored. No burst guard and no round process
was left.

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

- Published ports on the runner's `localhost` under `sysbox-runc`, whose
  sidecar keeps its own network namespace (ADR-001, 2026-10-12 amendment).
- The registry mirror check of `scripts/live-gate.sh` on an arm64 host.
- A pnpm store damaged by a real pnpm run rather than a planted file, and the
  hook finding a damaged store under the DinD modes.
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
- The trust gate of the Go dependency cache with a pull request from a real fork
  and with a real Dependabot run. The live test used `pull_request_target` and an
  account listed in `untrusted_actors` instead; the fork check itself ran only
  with simulated events. On amd64 the cache ran only in the live test suite, not in
  a real job, and it has not run with the Ubuntu 26.04 image.
- A proxy and a CA bundle that come from a live GARM. The live test suite passes
  both with simulated GARM calls.
- A restart of the Docker daemon while a new runner is watched.
- Host GC act mode for a controller that GARM knows, and `refuse` through GARM.
  The act mode run used made-up controllers and invoked the binary by hand.
- Disk pressure and a full disk with the containerd image store. The act mode
  run filled a daemon with the classic image store.
- Host GC rounds on a slow disk, across a runner image
  upgrade or a flavor change, and `host-gc run` from a timer as the user GARM
  runs as.
