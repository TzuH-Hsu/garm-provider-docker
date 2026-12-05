# ADR-008: Per-repository language dependency caches and preinstalled CI tools

Status: Proposed

This is a design for a feature that is not implemented. Nothing here changes behaviour. If it is built, it amends
ADR-002 (a runner image capability label and an entrypoint step), ADR-003 (a new cache kind keyed like the
toolcache, with a time epoch), ADR-005 (a new config table and `extra_specs` key) and ADR-007 (the new kind joins
the superseded-volume wipe, and its protection records carry the new salt and epoch). ADR-004's teardown
predicate is unchanged.

## Context

The provider already keeps three things across jobs of one repository ([ADR-003](ADR-003-cache-keying-and-lifecycle.md)):
the toolcache (`RUNNER_TOOL_CACHE`), the pnpm store, and the read-only externals. Everything else a job downloads
or builds is lost with the runner. Measured on the maintainer's host, on repositories whose pools already have a
warm toolcache:

- **A Go service repository.** `actions/setup-go` finds Go in the toolcache at once. Its built-in cache then
  restores about 87 MB from GitHub's cache service, at about 4 MB/s (about 20 s), and extracts it, on every job.
- **A Python machine-learning repository.** `astral-sh/setup-uv` takes about 20 s per job, and a `pip install` of
  the repository's dependency set about 175 s. Both repeat on every job. How those seconds split between version
  resolution, downloads and installation was not captured.
- **pnpm** already has a persistent store (ADR-003). Since the host moved to a filesystem with reflink, the store
  no longer copies `node_modules` across mounts ([`package-store-installs.md`](../package-store-installs.md)). npm,
  pip, uv and the Go module and build caches have nothing equivalent.

The download speed is the host's link to GitHub's cache storage. A self-hosted runner pays for every restore over
that link, where a GitHub-hosted runner sits next to the storage.

Constraints carried over from the earlier decisions:

- **The provider does not know the job.** Runners are JIT-configured and created before GitHub assigns a job. At
  `CreateInstance` the provider knows the repository URL, the pool, `extra_specs` and the flavor, not the workflow,
  event, ref or whether the job comes from a fork (ADR-006).
- **Cross-repository isolation is mandatory; same-repository sharing is the accepted boundary** (ADR-003).
- **A cache's identity is its label set**, it is never deleted by name, and its contents are reclaimed only by
  ADR-007's pinned, revalidated, tombstoned wipe.
- **The provider is a one-shot process** with no daemon (ADR-003, ADR-007). A design that needs a long-running
  service is outside the provider.
- **Workflows are not the provider's to change.** A design that works with no workflow edit is preferred, and any
  edit it does need must be stated.

## What the tools and the platform support

Checked against primary sources: the runner at tag `v2.338.2`, `@actions/cache` 6.3.0 (toolkit commit
`0c3a9c3`), `actions/setup-go` v7.1.0, `actions/setup-node` v7.2.0, `actions/setup-python` v7.1.0,
`astral-sh/setup-uv` v10.4.2, pip 26.3, and the Go, uv, pip and npm documentation.

1. **The runner overwrites the cache service URL on every step.** The Node and container action handlers set
   `ACTIONS_RUNTIME_TOKEN`, `ACTIONS_CACHE_URL`, `ACTIONS_RESULTS_URL` and, when the service sends them,
   `ACTIONS_CACHE_SERVICE_V2` and `ACTIONS_CACHE_MODE` from the job message
   ([`NodeScriptActionHandler.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/Handlers/NodeScriptActionHandler.cs#L54-L84),
   [`ContainerActionHandler.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/Handlers/ContainerActionHandler.cs#L220-L240)).
   They do it after the step's `env` context is applied
   ([`ActionRunner.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/ActionRunner.cs#L239-L252)),
   so neither the runner's own environment, a job's `env:` nor `$GITHUB_ENV` can redirect the cache. There is no
   configuration for it.
2. **Cache service v2 is a Twirp API plus Azure Blob uploads.** `@actions/cache` calls `CreateCacheEntry`,
   `FinalizeCacheEntryUpload` and `GetCacheEntryDownloadURL` on `github.actions.results.api.v1.CacheService` at
   `ACTIONS_RESULTS_URL`, and uploads the archive to the returned URL with the Azure Storage SDK
   (`BlockBlobClient.uploadFile`). With `ACTIONS_RESULTS_URL` unset, `isFeatureAvailable()` returns false and cache
   steps are skipped with a warning
   ([`config.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/internal/config.ts),
   [`cache.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/cache.ts#L123)).
   The legacy service was retired on 1 February 2025, which every compatible server had to follow
   ([actions/cache README](https://github.com/actions/cache#readme)).
3. **GitHub scopes caches by ref, and now by trust.** A run restores caches of its own branch and the default
   branch; a pull request's cache lives on its merge ref
   ([dependency caching](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching)).
   Since June 2026, events that a non-collaborator can trigger on the default branch's scope get a read-only cache
   token ([changelog](https://github.blog/changelog/2026-06-26-read-only-actions-cache-for-untrusted-triggers/)),
   and since September 2026 a workflow or job can declare `cache-mode: read | write | write-only | none`
   ([changelog](https://github.blog/changelog/2026-09-10-control-github-actions-cache-access-with-cache-mode)).
   `@actions/cache` 5.2.0 and 6.2.0 honour `ACTIONS_CACHE_MODE`.
4. **`setup-go` caches by default and writes into whatever `go env` reports.** `cache` defaults to `true`; the
   paths come from `go env GOMODCACHE` and `go env GOCACHE`; the post step saves when the primary key missed
   ([`action.yml`](https://github.com/actions/setup-go/blob/v7.1.0/action.yml),
   [`package-managers.ts`](https://github.com/actions/setup-go/blob/v7.1.0/src/package-managers.ts),
   [`cache-save.ts`](https://github.com/actions/setup-go/blob/v7.1.0/src/cache-save.ts)).
5. **`setup-node` caches npm automatically** when `packageManager` or `devEngines.packageManager` names npm
   (`package-manager-cache`, default `true`), and otherwise only with `cache:`
   ([`action.yml`](https://github.com/actions/setup-node/blob/v7.2.0/action.yml)). **`setup-python`** caches only
   with `cache:` ([`action.yml`](https://github.com/actions/setup-python/blob/v7.1.0/action.yml)).
6. **`setup-uv` keeps a preset `UV_CACHE_DIR` and caches nothing on self-hosted runners by default.** With
   `enable-cache: auto` (the default) caching is off unless `RUNNER_ENVIRONMENT` is `github-hosted`, and a
   `UV_CACHE_DIR` already in the environment is used as is
   ([`inputs.ts`](https://github.com/astral-sh/setup-uv/blob/v10.4.2/src/utils/inputs.ts#L198-L215),
   [`inputs.ts`](https://github.com/astral-sh/setup-uv/blob/v10.4.2/src/utils/inputs.ts#L285-L295)). It looks
   up the uv binary in `RUNNER_TOOL_CACHE` after resolving the version
   ([`setup-uv.ts`](https://github.com/astral-sh/setup-uv/blob/v10.4.2/src/setup-uv.ts#L144-L181)), and on a
   self-hosted runner puts uv-managed Pythons under `~/.local/share/uv/python`, which is lost with the runner.
7. **Concurrent use, per tool.**

   | Tool | Variable | Concurrent jobs on one directory | Growth | Source |
   |---|---|---|---|---|
   | Go modules | `GOMODCACHE` | "Multiple instances of the go command may safely access the same module cache at the same time." Files are created read-only. | "no maximum size", never removed automatically | [Go modules reference](https://go.dev/ref/mod#module-cache) |
   | Go build | `GOCACHE` | "safe for concurrent invocations of the go command" | trimmed automatically of entries not used recently | [`go` command](https://pkg.go.dev/cmd/go#hdr-Build_and_test_caching) |
   | uv | `UV_CACHE_DIR` | "multiple concurrent readers and writers"; cache-modifying commands take a lock | unbounded; `uv cache prune` | [uv cache](https://docs.astral.sh/uv/concepts/cache/) |
   | pip | `PIP_CACHE_DIR` | not documented; HTTP cache entries and built wheels are written to a temporary file and renamed into place | unbounded; `pip cache purge` | [pip caching](https://pip.pypa.io/en/stable/topics/caching/), [`network/cache.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/network/cache.py), [`wheel_builder.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/wheel_builder.py) |
   | npm | `npm_config_cache` | cacache: "Lockless, high-concurrency cache access", full verification on read | unbounded; `npm cache verify` | [cacache](https://github.com/npm/cacache) |

8. **Docker copies image content into a volume only while the volume is empty.** At mount time the daemon copies
   the image's directory into the volume only when the volume's directory has no entries
   ([`copyExistingContents`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/container/container_unix.go#L384-L400)).
   A toolcache preinstalled in the runner image therefore reaches a toolcache volume once, when the volume is
   created, and never again.
9. **A hook can change later steps' environment.** Job-started hooks "can also use environment files"
   ([run scripts](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/run-scripts)), so
   a hook can write `$GITHUB_ENV`. This does not reach the variables in fact 1, which the handlers set last.
10. **A self-hosted runner must stay current.** With automatic updates off, the runner must be updated within
    63 days of a newer release, or GitHub stops assigning it jobs
    ([self-hosted runners reference](https://docs.github.com/en/actions/reference/runners/self-hosted-runners)).

### What others do

- **Self-hosted cache servers.** `falcondev-oss/github-actions-cache-server` implements cache service v2 and the
  blob upload and download paths, and forwards other results-service traffic (artifacts, logs) to GitHub. Because
  of fact 1 it needs either its forked runner or a binary patch that renames the string `ACTIONS_RESULTS_URL` in
  `Runner.Worker.dll`, plus `--disableupdate` so an update does not restore the stock binary and silently send
  caches back to GitHub. Its documentation says it verifies the job token's signature and applies GitHub's branch
  scoping ([getting started](https://github.com/falcondev-oss/github-actions-cache-server/blob/dev/website/src/content/docs/getting-started.md),
  [how it works](https://github.com/falcondev-oss/github-actions-cache-server/blob/dev/website/src/content/docs/how-it-works.md)).
- **Vendors with a "transparent" cache.** RunsOn's Magic Cache writes `ACTIONS_CACHE_URL` and
  `ACTIONS_RESULTS_URL` to `$GITHUB_ENV`, pointing at an agent on the instance that stores entries in S3
  ([Magic Cache](https://runs-on.com/caching/magic-cache/)). Given fact 1 this needs a runner that does not
  overwrite them; RunsOn ships its own images, and its documentation does not say how. Ubicloud and Blacksmith
  serve `actions/cache` and `setup-*` caches from a cache next to their runners with no workflow change, keep
  GitHub's branch scoping, and do not document the mechanism
  ([Ubicloud](https://www.ubicloud.com/docs/github-actions-integration/ubicloud-cache),
  [Blacksmith](https://docs.blacksmith.sh/blacksmith-caching/dependencies-actions)). All of them control the
  runner binary or the VM image. WarpBuild and BuildJet ship forks of `actions/cache` that workflows switch to
  ([WarpBuild](https://docs.warpbuild.com/ci/caching)); BuildJet has announced its shutdown (reported by
  competitors; not confirmed against BuildJet's own notice).
- **Persistent local volumes.** Namespace attaches a cache volume per workspace, runner profile and repository
  (or a custom tag), and `nscloud-cache-action` mounts tool directories from it. Each job gets a private fork of
  the last committed generation, a generation is committed only when the job ends cleanly, writes can be limited
  to chosen branches while other branches and pull requests read only, and Namespace recommends `cache: false` on
  `setup-go` and `package-manager-cache: false` on `setup-node`
  ([caching](https://namespace.so/docs/solutions/github-actions/caching),
  [cache volumes](https://namespace.so/docs/architecture/storage/cache-volumes),
  [`nscloud-cache-action`](https://github.com/namespacelabs/nscloud-cache-action)).
- **GitHub-hosted images preinstall toolchains** in the toolcache: three Go minors, three Node LTS lines and five
  Python lines on Ubuntu 24.04, updated weekly, chosen by popularity and by "how much time is saved and how much
  space is used" ([runner-images README](https://github.com/actions/runner-images#readme),
  [`toolset-2404.json`](https://github.com/actions/runner-images/blob/main/images/ubuntu/toolsets/toolset-2404.json)).
  Python builds are made per Ubuntu release ([python-versions manifest](https://github.com/actions/python-versions/blob/main/versions-manifest.json)),
  and a Go release is about 70 MB compressed ([go.dev/dl](https://go.dev/dl/)).

## Options

- **(a) Provider-managed dependency cache volumes and environment variables.** A cache volume per repository and
  OS release, like the toolcache, mounted into the runner, with the tools' own variables pointing into it:
  `GOMODCACHE`, `GOCACHE`, `PIP_CACHE_DIR`, `UV_CACHE_DIR`, `npm_config_cache`. Each tool is opted in per pool.
  Nothing is downloaded or extracted at restore, because there is no restore: Go reads its caches in place, uv
  and pip reuse downloads and built wheels, npm reuses tarballs. Every tool in fact 7 is designed or written for
  concurrent use. It needs no workflow change for pip, uv, npm without `packageManager`, and Go builds that do not
  use `setup-go`'s cache. It needs one for `setup-go` (`cache: false`) and for `setup-node` with an npm
  `packageManager` (`package-manager-cache: false`), because those still restore from GitHub into the same paths
  and, on a miss, upload the whole persistent directory (fact 4). It cannot reproduce GitHub's ref scoping (see
  Security).
- **(b) A local cache service behind `actions/cache`.** Every action built on `@actions/cache` hits a server on
  the host, with no workflow change, and the server can keep GitHub's ref scoping. But: the stock runner cannot be
  pointed at it (fact 1), so every runner image would carry a patched or forked runner binary, rebuilt for every
  runner release within the 63-day window (fact 10); the service is long-running, stateful and reachable from
  every job network, which the provider's one-shot model does not provide and an operator would have to run; it
  speaks a private protocol that GitHub has already replaced once (fact 2); it becomes a proxy for all results
  traffic, so an outage also breaks artifacts and logs; and jobs still download and extract an archive per
  restore and upload one per miss, only faster. It helps only jobs that already cache: a `pip install` with no
  cache step, and `setup-uv` on a self-hosted runner (fact 6), gain nothing.
- **(c) Preinstall toolchains in the runner images.** Put Go, Python and Node under `/opt/hostedtoolcache` in the
  images, as GitHub-hosted images do. Here the persistent toolcache already makes `setup-*` find a toolchain
  instantly from the second job on, which is what the measurements show for Go. Image content reaches a toolcache
  volume only when the volume is created (fact 8), so a preinstalled version never reaches an existing
  repository's toolcache, and keeping versions current would tie every toolchain release to this project's image
  releases. Each Go release adds about 70 MB compressed and several times that extracted, per image and per
  release line, and a Python build per Ubuntu release. The gain is one download per repository and OS release.
- **(d) Hybrids.** (b) for dependency caches with (c) for toolchains takes on (b)'s costs and adds (c)'s for a gain
  the toolcache already gives. (a) with (b) as an operator's own add-on works only for tools that (a) does not
  cover, since both would write one directory.

| | (a) volumes | (b) cache service | (c) preinstall |
|---|---|---|---|
| Workflow changes | `setup-go` `cache: false`; `setup-node` `package-manager-cache: false` with an npm `packageManager` | none | none |
| Per-job cost on a hit | none | download and extract the archive locally | none |
| pip without a cache step, uv on self-hosted | covered | not covered | not applicable |
| Ref scoping, fork pull requests | same repository; no ref scoping | GitHub's ref scoping, if the server verifies tokens | not applicable |
| Concurrency | the tools' own (fact 7) | one archive per key; last save wins | read-only |
| Disk growth | per repository and OS; bounded by rotation and ADR-007 | the service's own eviction | image size per release |
| Operator complexity | a config table and a pool key | a service, a patched runner, network reachability | none |
| Maintenance | env names per tool | runner patch per release; follows a private protocol | toolchain versions per release |

## Decision

Adopt option (a), opt-in, with a time-based rotation that ADR-007 reclaims through its existing superseded-volume
path. Reject (b) as a built-in feature and (c) for toolchains. The `setup-go` and `setup-node` changes are a
workaround for a platform limit, described below.

### Cache kind and keys

A new cache kind, `deps`, one volume per **(repository, OS release, generation, epoch)**:

`garm-cache-deps-<repokey>-<oskey>-<generation>-e<epoch>`

- **Repository** and **OS release** are ADR-003's `repokey` and `oskey`, with ADR-003's eligibility: repository
  pools, and organization or enterprise pools only with `[cache].allow_org_shared`. An unclassifiable URL gets no
  volume. pip and uv keep wheels built against the release's glibc, so the OS key is needed.
- **Generation** is `[dep_cache].generation`, an operator salt like `[cache].generation`. Changing it starts every
  repository on a new, empty volume and supersedes the old ones.
- **Epoch** bounds growth and the life of anything a job planted. With rotation on, `epoch =
  floor((t + offset) / rotate_days)`, where `t` is the daemon's time in days (`SystemTime` from `/info`, as in
  ADR-007) and `offset` is the first 8 hex characters of `sha256(repokey)` modulo `rotate_days`, so repositories
  roll over on different days and not all at once. With rotation off, the epoch is `0`.
- **Not keyed by pool**, for consistency with the toolcache: a pool-keyed dependency cache would separate nothing
  while the same repository's toolcache, which holds the Go and Python binaries those caches feed, is shared by
  all its pools. Keying every same-repository cache by pool is open question 1.

Labels are ADR-003's: `managed`, `controller-id`, `cache=true`, `cache-kind=deps`, `repo`, `repo-url-digest`,
`os-release`, `dep-generation`, `dep-epoch` and `last-used`, and never `instance-name`. Discovery is by label with
ADR-003's route-around rule and post-pin revalidation, and ADR-007's tombstone check covers the new volume at
the same three points. ADR-004's predicate cannot match it.

### Mount and environment

The volume is mounted at `[dep_cache].path` (default `/opt/dep-cache`), with the same path rules as
`toolcache_path`. The provider sets, for the tools the pool enabled:

| Tool | Variables | Sub-directory |
|---|---|---|
| `go` | `GOMODCACHE`, `GOCACHE` | `go/mod`, `go/build` |
| `pip` | `PIP_CACHE_DIR` | `pip` |
| `uv` | `UV_CACHE_DIR` | `uv` |
| `npm` | `npm_config_cache` | `npm` |

Provider-injected names win over `extra_env` (ADR-005), so a pool cannot point one of them elsewhere. A pool that
enables no tool gets no volume. The tool list is not part of the identity: one repository's pools share the volume
whatever subset each enables. `npm_config_cache` is npm's `cache`, not the `cache-dir` the provider already sets
for pnpm (ADR-003); the two do not collide. `GOFLAGS`, `GOPROXY` and pip's index settings are left to the
workflow.

**The runner image prepares the directories.** A fresh volume mounts root-owned unless the image has the path
(ADR-002, the pnpm store). The images create `/opt/dep-cache` owned by the runner user and carry a capability
label `garm.docker/dep-cache=1`. The provider sets `GARM_DEP_CACHE_DIR`, and the entrypoint creates and chowns
the enabled sub-directories as root before it drops privileges, as it does for the toolcache. An image without the
label gets no volume and the create logs why, so an older or derived image never runs a job on a cache it cannot
write.

### Workflow changes, and the platform limit behind them

`setup-go` with its default `cache: true` still restores GitHub's archive into the volume (fact 4): it pays the
download it was meant to save, and when its key misses it uploads the whole persistent module and build cache,
which grows with every branch and counts against the repository's 10 GB of GitHub cache. `setup-node` does the
same for npm when `package.json` names npm in `packageManager`. Workflows on an opted-in pool therefore set:

```yaml
- uses: actions/setup-go@v7
  with:
    cache: false
- uses: actions/setup-node@v7
  with:
    package-manager-cache: false   # only needed when packageManager names npm
```

`setup-python` (no cache unless `cache:` is set) and `setup-uv` on a self-hosted runner (fact 6) need nothing, and
must not enable their own cache on these pools.

- **The limit.** A `setup-*` action cannot tell that its cache directory is already persistent. The runner sets
  the cache variables after the job's environment (fact 1), so the provider cannot redirect or switch off one
  action's cache; the one variable that could switch caching off, `ACTIONS_CACHE_MODE`, switches off every cache
  step of the job (see Alternatives).
- **Pros of living with it.** Two inputs in the workflows that opt in; every other job and every other cache step
  keeps GitHub's cache; nothing is patched.
- **Cons.** A workflow that forgets the input still works, but wastes the download and may upload a large
  archive. The provider cannot see action inputs, so it cannot warn in the job.
- **What would remove it.** Either `setup-*` actions skipping their own cache when told the runner provides one,
  for example through a documented variable a self-hosted runner can set, or an officially supported way for a
  self-hosted runner to name its own cache service, which would also remove option (b)'s binary patch.

### Rotation and reclaim (ADR-007)

The epoch moves every `rotate_days` (default 30). New creates compute the new epoch and get a new, empty volume;
the previous one is no longer selected by any config and becomes **superseded**. ADR-007 then reclaims it with no
new machinery:

- **Ownership:** `cache-kind=deps` joins `toolcache`, `pnpm` and `externals` in the wipe's ownership check.
- **Protection:** the protection record gains `dep_cache_enabled`, `dep_generation` and `rotate_days`. A `deps`
  volume is protected when its `dep-generation` and `os-release` are in the protection set and its `dep-epoch` is
  the current epoch for its `repo` at the round's daemon time. Turning `[dep_cache]` off in every provider entry
  supersedes every `deps` volume.
- **Grace and in-flight creates:** a create that computed the old epoch just before the boundary pins it within
  `inflightCreateGrace`, and ADR-007's grace starts at the first `volume-superseded` record and is at least
  `inflightCreateGrace` plus 5 minutes, so no special case is needed.
- **The wipe:** ADR-007's move-then-delete helper moves `go`, `pip`, `uv` and `npm` into `.garm-trash` and
  deletes it. Go creates module directories read-only, so the helper must run as root with its default
  capabilities (`CAP_DAC_OVERRIDE`), which the runner image's default user gives. Every partial state is valid:
  each tool directory is whole or absent, and every tool rebuilds a missing cache.
- **Shells:** one empty volume shell per repository and OS release per epoch, a few kilobytes each, listed by the
  round with the operator command, as ADR-007 does for other shells.
- **Without act mode:** rotation is computed only when `[host_gc].mode = "act"`. With `log` or `off` the epoch is
  fixed at `0`, so rotation never strands full volumes that nothing reclaims, and the cache grows until an operator
  prunes it, as ADR-003's caches do. The create log says so.
- **Pressure:** a current `deps` volume is a current cache. Under ADR-007's open question on evicting current
  caches, recommendation (c) would reclaim it under hard pressure like the others.

The disk bound is, per active repository and OS release, what its jobs download and build in one rotation period,
plus `GOCACHE`'s own trimming, plus up to one superseded volume per repository in grace.

### Configuration

```toml
[dep_cache]
enabled = false                         # ceiling; no volume unless true
tools = ["go", "pip", "uv", "npm"]      # what a pool may enable
path = "/opt/dep-cache"
generation = "1"
rotate_days = 30                        # 1-365; 0 turns rotation off
```

Pool `extra_specs` gains `"dep_cache": ["go", "uv"]`, a set of tool names. `ValidatePoolInfo` rejects it when
`[dep_cache].enabled` is false or a name is not in `tools`. Scope eligibility and the image label are known only
at create time, so an ineligible create falls back to no volume with an INFO line and never fails, as ADR-006's
opt-ins do.

### Observability

One field set on the existing create log line: `dep_cache=mounted|off|ineligible`, the reason when ineligible
(`scope`, `image_label`, `ceiling`), the tools, the epoch and the volume name at DEBUG. `deps` volumes are listed
with `docker volume ls --filter label=garm.docker/cache-kind=deps`. ADR-007's round counts them with the other
cache kinds.

## Security

- **Same-repository boundary.** Any job of the repository, on any of its pools, can write the volume, and later
  jobs use what it wrote. This is ADR-003's accepted risk, now over more paths. How much a planted entry can do
  differs by tool:
  - `GOCACHE` stores compiled outputs keyed by a hash of their inputs and does not re-check them, so a planted
    entry becomes part of a later build's binary. This is the most direct path from a hostile job to a release
    artifact.
  - `GOMODCACHE` directories are not re-verified on use; `go mod verify` detects changes against `go.sum`.
  - uv and pip reuse cached wheels, including wheels they built from source. Whether either re-checks a cached
    entry against the hashes in a lock or requirements file was not verified.
  - npm's cacache verifies content on read against the integrity it was stored under, and a lockfile names that
    integrity, so a planted tarball is not used for a locked dependency.
- **Weaker than GitHub's scoping.** GitHub keeps a pull request's writes on its merge ref and gives untrusted
  default-branch triggers a read-only token (fact 3). One directory mounted read-write into concurrent jobs cannot
  do either: the provider does not know the job's ref when it mounts, and ADR-006's trusted-ref attestation
  depends on an exclusive lease that a shared cache does not have. The control stays the operator's: enable
  `dep_cache` only on pools whose workflows are trusted, and run fork pull requests on pools without it. Because
  the toolcache is shared across a repository's pools, that separation is complete only if the repository's
  untrusted jobs run with caches off (`[cache].enabled = false` on that provider entry) or open question 1 is
  adopted.
- **Rotation is defense in depth, not a boundary.** It bounds how long a planted entry survives to one period, and
  raising `generation` empties every repository at once after an incident.
- **Cross-repository isolation** is structural, as for the toolcache: the key, the labels and the revalidation
  carry the repository.
- **No new input from a workflow** reaches mounts or environment names. `extra_specs.dep_cache` selects among
  operator-allowed tools only.
- **Option (b)** would put a patched runner binary in every image and a service holding every repository's cache,
  and its cross-repository isolation would rest on verifying the job token, which the provider cannot check
  (see "Not verified").

## Consequences

- Opted-in Go jobs stop downloading and extracting their module and build caches; uv, pip and npm jobs reuse
  downloads and built wheels. Installing into a virtual environment or `node_modules` still copies from the cache,
  across mounts, as the pnpm store does (reflink hosts clone; ext4 copies).
- Workflows on opted-in pools set `cache: false` on `setup-go`, and `package-manager-cache: false` on `setup-node`
  where `packageManager` names npm.
- One more cache volume per repository and OS release, emptied and replaced every rotation period, and one shell
  left per period.
- The runner images gain a directory, a label and an entrypoint step. A derived image built `FROM` them inherits
  all three.
- Same-repository state crosses jobs in more places, behind two explicit opt-ins.
- The images' policy stands: toolchains come from `setup-*` through the persistent toolcache.

## Rollout

0. **Measure first.** For each affected repository, per step: bytes and seconds of `setup-go`'s restore; for
   `setup-uv`, version resolution, toolcache hit and any Python download; for the `pip install`, download versus
   install time (`pip install --report` or `-v`). Proceed for a tool when downloads and extraction are a large
   share of its step time; the maintainer decides on the numbers.
1. Implement behind the ceiling, default off, with unit tests and live tests on a development daemon, not a
   production host. Release the runner images with the directory, the label and the entrypoint step in the same
   or an earlier release.
2. The implementation PR must pass these live-gate cases, each with its expected outcome:
   - a Go repository with `cache: false`: job B (`needs: A`) builds with no module download and with build-cache
     hits, and `go env GOMODCACHE` is under the mount;
   - two Go jobs of one repository at once on one volume both pass, and `go mod verify` passes afterwards;
   - a uv job and a pip job of one repository at once both pass, and the second run of each downloads nothing it
     already has;
   - `npm ci` twice: the second fetches no tarball from the registry;
   - a pool without `dep_cache`, an organization pool without `allow_org_shared`, and a runner image without the
     label all get no volume and no variables, with the reason in the create line;
   - `ValidatePoolInfo` rejects `dep_cache` with the ceiling off and a tool outside `tools`;
   - an `extra_env` entry naming `GOMODCACHE` is overridden by the provider's value;
   - two OS releases of one repository get two volumes;
   - with a short test rotation, the next create gets a new epoch's volume, and ADR-007's round wipes the old one
     after the grace, including Go's read-only module directories; a wipe while a runner still references the old
     volume aborts and removes its tombstone;
   - turning `[dep_cache]` off supersedes every `deps` volume, and the round wipes them;
   - `setup-go` with `cache: true` on an opted-in pool still passes, and its log shows the restore; the expected
     cost is written down in the documentation.
3. Release in a minor version with matching updates to ADR-002, ADR-003, ADR-005, ADR-007,
   [`config-reference.md`](../config-reference.md), [`how-it-works.md`](../how-it-works.md) and the runner images'
   README, including the workflow inputs above.
4. Enable for one Go repository and one Python repository, compare with the phase 0 numbers, then decide on others.

Rollback: remove `dep_cache` from the pools or turn the ceiling off. New creates mount nothing, and with
`[host_gc].mode = "act"` the round empties the volumes.

## Open questions

1. **Key every same-repository cache by pool?** Today a repository's toolcache, pnpm store and (here) dependency
   cache are shared by all its pools, so an operator cannot separate fork pull requests from trusted runs of one
   repository, which ADR-006 does for DinD slots. Recommendation: yes, as one ADR-003 amendment for all three
   kinds, opt-in (`[cache].scope = "repository" | "pool"`), at the cost of colder caches and one cold start when a
   scale set's ID changes.
2. **Default `rotate_days`.** Recommendation: 30. Shorter costs more cold starts and bounds poisoning and growth
   more tightly; GitHub evicts entries unused for 7 days, but a rotation empties used entries too.
3. **uv-managed Pythons (`UV_PYTHON_INSTALL_DIR`).** If phase 0 shows that `setup-uv`'s time is a Python
   download, add the directory to the `uv` tool. Recommendation: only after confirming that uv locks concurrent
   installs into one directory, which its documentation does not state.
4. **`UV_LINK_MODE`.** uv falls back to copying across mounts. Recommendation: leave it unset in phase 1 and
   measure `clone` on a reflink host before setting it.
5. **More tools** (Cargo, Gradle, Maven, Yarn). Recommendation: later, one by one, each with its concurrency
   documented first.
6. **Document option (b) for operators?** Recommendation: a short section in [`hosts.md`](../hosts.md) that names
   the runner patch, the 63-day update rule and the fact that it must not serve tools this feature covers, without
   support from the provider.

## Alternatives considered

- **Option (b) built in.** Rejected for the reasons in Options: a patched runner, a long-running service, a
  private protocol, a proxy for all results traffic, and a per-job archive cost.
- **Option (c) for toolchains.** Rejected: the persistent toolcache already gives the gain, and volume copy-up
  reaches only new volumes (fact 8).
- **Setting `ACTIONS_CACHE_MODE=none` in the runner's environment** to stop `setup-*` from using GitHub's cache.
  It would reach actions only when the service sends no mode of its own (fact 1), which was not verified, and it
  disables every cache step of the job, not only the duplicated ones. Rejected.
- **Mounting the volume at the tools' default paths** (`~/go/pkg/mod`, `~/.cache`) instead of setting variables.
  `setup-go` reads `go env`, so it behaves the same, and the home directory is the runner image's. Rejected.
- **One volume per tool.** Five volumes, mounts and lifecycles per repository for a separation no tool needs; a
  per-tool reset is a `generation` change. Rejected.
- **Per-job forks committed only from trusted jobs**, as Namespace does: copy the cache per job (`cp --reflink`
  on a reflink host) and commit it back at teardown when ADR-006's attestation says the ref was trusted. It would
  restore GitHub-like write scoping, but it copies the whole tree per job on ext4, and a commit needs a
  last-writer-wins swap under a lock. Kept for later; it fits after open question 1.
- **Redirecting the variables from the job-started hook for untrusted refs** through `$GITHUB_ENV` (fact 9). It
  stops only cooperative tools; hostile code writes the mounted path directly. Rejected.
- **A size cap measured with `du`.** A walk of a large module cache is slow on the disks this project targets,
  and rotation plus ADR-007's pressure handling bound growth without it. Rejected for now.

## References

- ADR-002 (runner images, entrypoint, flavors), ADR-003 (cache identity, OS key, same-repository boundary),
  ADR-004 (teardown predicate), ADR-005 (`extra_specs`, provider-injected environment), ADR-006 (pool keying,
  trusted-ref attestation, opt-in fallbacks), ADR-007 (superseded-volume wipe, protection records, tombstones,
  rounds). [`package-store-installs.md`](../package-store-installs.md) (cross-mount copies and reflink).
- GitHub Actions runner, tag `v2.338.2`:
  [`NodeScriptActionHandler.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/Handlers/NodeScriptActionHandler.cs),
  [`ContainerActionHandler.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/Handlers/ContainerActionHandler.cs),
  [`ActionRunner.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/ActionRunner.cs).
- `@actions/cache` 6.3.0:
  [`config.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/internal/config.ts),
  [`cache.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/cache.ts),
  [`cache.twirp-client.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/generated/results/api/v1/cache.twirp-client.ts),
  [`uploadUtils.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/internal/uploadUtils.ts),
  [`RELEASES.md`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/RELEASES.md);
  [actions/cache README](https://github.com/actions/cache#readme).
- Setup actions: [`setup-go` v7.1.0](https://github.com/actions/setup-go/tree/v7.1.0),
  [`setup-node` v7.2.0](https://github.com/actions/setup-node/blob/v7.2.0/action.yml),
  [`setup-python` v7.1.0](https://github.com/actions/setup-python/blob/v7.1.0/action.yml),
  [`setup-uv` v10.4.2](https://github.com/astral-sh/setup-uv/tree/v10.4.2).
- GitHub documentation and changelog:
  [dependency caching](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching),
  [read-only cache for untrusted triggers](https://github.blog/changelog/2026-06-26-read-only-actions-cache-for-untrusted-triggers/),
  [`cache-mode`](https://github.blog/changelog/2026-09-10-control-github-actions-cache-access-with-cache-mode),
  [self-hosted runners reference](https://docs.github.com/en/actions/reference/runners/self-hosted-runners),
  [running scripts before or after a job](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/run-scripts).
- Tools: [Go modules reference, module cache](https://go.dev/ref/mod#module-cache),
  [`go` command, build and test caching](https://pkg.go.dev/cmd/go#hdr-Build_and_test_caching),
  [uv cache](https://docs.astral.sh/uv/concepts/cache/), [uv environment variables](https://docs.astral.sh/uv/reference/environment/),
  [pip caching](https://pip.pypa.io/en/stable/topics/caching/), pip 26.3
  [`network/cache.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/network/cache.py) and
  [`wheel_builder.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/wheel_builder.py),
  [cacache](https://github.com/npm/cacache).
- Moby, tag `docker-v29.9.2`:
  [`daemon/container/container_unix.go`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/container/container_unix.go).
- Cache services and vendors:
  [`github-actions-cache-server`](https://github.com/falcondev-oss/github-actions-cache-server),
  [RunsOn Magic Cache](https://runs-on.com/caching/magic-cache/),
  [Ubicloud cache](https://www.ubicloud.com/docs/github-actions-integration/ubicloud-cache),
  [Blacksmith dependency caching](https://docs.blacksmith.sh/blacksmith-caching/dependencies-actions),
  [WarpBuild caching](https://docs.warpbuild.com/ci/caching),
  [BuildJet shutdown, as reported by WarpBuild](https://warpbuild.com/blog/buildjet-shutting-down),
  [Namespace caching](https://namespace.so/docs/solutions/github-actions/caching),
  [Namespace cache volumes](https://namespace.so/docs/architecture/storage/cache-volumes),
  [`nscloud-cache-action`](https://github.com/namespacelabs/nscloud-cache-action).
- GitHub-hosted images: [runner-images README](https://github.com/actions/runner-images#readme),
  [`toolset-2404.json`](https://github.com/actions/runner-images/blob/main/images/ubuntu/toolsets/toolset-2404.json),
  [python-versions manifest](https://github.com/actions/python-versions/blob/main/versions-manifest.json),
  [Go downloads](https://go.dev/dl/).

Not verified: how the measured `setup-uv` and `pip install` times split between downloads and installation (phase
0); whether pip or uv re-check a cached wheel against lock or requirements hashes; whether uv serialises
concurrent Python installs into one `UV_PYTHON_INSTALL_DIR`; whether pip's cache is safe for concurrent writers
beyond its atomic renames, which pip does not document; whether GitHub's service sends `actions_cache_mode` to
jobs that declare no `cache-mode`; how RunsOn, Ubicloud and Blacksmith get the runner to use their URL, which they
do not document; whether the job token can be verified by a third party, which the cache server's documentation
says it does; and BuildJet's shutdown, which is cited from a competitor's post.
