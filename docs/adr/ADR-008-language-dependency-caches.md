# ADR-008: Per-repository language dependency caches and preinstalled CI tools

Status: Proposed; phase 1 is implemented in pull request
[#117](https://github.com/TzuH-Hsu/garm-provider-docker/pull/117)

Phase 1 is the Go cache with the trust tiers and the trust gate, experimental and off by default. The caches for
pip, uv and npm are not implemented, and the loader rejects them. This ADR amends ADR-002 (a runner image
capability label, an entrypoint step, and a fixed job-started pre-check that is the only hook code allowed to write
`$GITHUB_ENV` and that ends untrusted jobs on trusted-tier pools), ADR-003 (a new cache kind keyed like the
toolcache, with a rotation epoch, and a trust tier in the key of the toolcache and the pnpm store as well; see [Trust tiers](#trust-tiers-and-the-amendment-to-adr-003)), ADR-005 (a new config table
and the `extra_specs` keys `dep_cache` and `cache_tier`) and [ADR-007](ADR-007-host-cleanup.md) (the new kind
joins the superseded-volume wipe, and protection records carry the new salt, tier and rotation). It reuses
ADR-006's `trusted_events` and `untrusted_actors` semantics without changing ADR-006. ADR-004's teardown
predicate is unchanged. The [Amendments](#amendments) section records what changed between the proposal and the
implementation; where it and the sections above disagree, the Amendments section wins.

The decision is per tool. Go gets a provider-managed cache volume, keyed by repository, OS release and trust tier,
behind a fail-closed trust gate. uv is proposed as the second tool on that volume, on the trusted tier only. pip and
npm are proposed to get no volume: a pull-through proxy, which needs no provider code, saves the upstream downloads
that a volume would, though not the wheels that pip builds from source in each job. [uv, npm and pip](#uv-npm-and-pip) has the measurements and the uv design.

### Revisions

**2026-12-25.** Phase 0 was run for uv, npm and pip with public sample projects, and the per-tool choice it was meant
to settle is proposed in [uv, npm and pip](#uv-npm-and-pip): uv joins the volume, npm and pip do not. The section also
answers whether uv re-checks cached files (it does not), resolves open question 4, and adds the capability check that
a second tool needs. Where the earlier text left uv, npm or pip open "after phase 0", that section wins.

**2026-12-10.** After a review against how other CI systems scope caches by trust (What others do), the maintainer
decided: the cache is keyed by trust tier as well as repository and OS release, with per-pool keying as an
optional scope, and the same tier split becomes an amendment to ADR-003's toolcache and pnpm store; the
job-started pre-check gains a fail-closed trust gate that stops untrusted triggers, dependency-update bots
included, on trusted-tier pools before checkout; the untrusted tier rotates every 7 days by default; organization
pools need their own opt-in; and pip defaults to a package proxy. Open questions 1 and 2 are resolved. Fact 13
now states the dependency on ADR-007's phase 2 instead of pinning a commit of its pull request, and the
`GOPROXY=file://` alternative is corrected.

## Context

The provider already keeps three things across jobs of one repository ([ADR-003](ADR-003-cache-keying-and-lifecycle.md)):
the toolcache (`RUNNER_TOOL_CACHE`), the pnpm store, and the read-only externals. Everything else a job downloads
or builds is lost with the runner. Measured on the maintainer's host, on repositories whose pools already have a
warm toolcache:

- **A Go service repository.** `actions/setup-go` finds Go in the toolcache at once. Its built-in cache then
  restores about 87 MB from GitHub's cache service, at about 4 MB/s (about 20 s), and extracts it, on every job.
- **A Python machine-learning repository.** `astral-sh/setup-uv` takes about 20 s per job, and a `pip install` of
  the repository's dependency set about 175 s. Both repeat on every job. How those seconds split between version
  resolution, downloads, source builds and installation was not captured.
- **pnpm** already has a persistent store (ADR-003). Since the host moved to a filesystem with reflink, the store
  no longer copies `node_modules` across mounts ([`package-store-installs.md`](../package-store-installs.md)). npm,
  pip, uv and the Go module and build caches have nothing equivalent.

The download speed is the host's link to GitHub's cache storage. A self-hosted runner pays for every restore over
that link, where a GitHub-hosted runner sits next to the storage.

Constraints carried over from the earlier decisions:

- **The provider does not know the job.** Runners are JIT-configured and created before GitHub assigns a job. At
  `CreateInstance` the provider knows the repository URL, the pool, `extra_specs` and the flavor, not the workflow,
  event, ref or whether the job comes from a fork (ADR-006).
- **Cross-repository isolation is mandatory; same-repository sharing is the accepted boundary** (ADR-003). This
  ADR narrows it to the same repository and trust tier.
- **The audience is self-hosters on modest hardware**: small companies, individuals and small studios, often on
  one host with a consumer SSD, where disk writes and wear matter, and running public repositories as well as
  private ones. Docker isolates jobs less than a VM does. Every default has to balance isolation from public
  repositories and untrusted triggers, job speed, and the writes it saves, and none may rest on one operator's
  setup.
- **A cache's identity is its label set**, it is never deleted by name, and its contents are reclaimed only by
  ADR-007's pinned, revalidated, tombstoned wipe.
- **The provider is a one-shot process** with no daemon (ADR-003, ADR-007). A design that needs a long-running
  service is outside the provider.
- **Workflows are not the provider's to change.** A design that works with no workflow edit is preferred, and any
  edit it does need must be stated.

## What the tools and the platform support

Checked against primary sources: the runner at tag `v2.338.2`, `@actions/cache` 6.3.0 (toolkit commit
`0c3a9c3`), `actions/setup-go` v7.1.0, `actions/setup-node` v7.2.0, `actions/setup-python` v7.1.0,
`astral-sh/setup-uv` v10.4.2, pip 26.3, uv 0.13.13, npm 11.21.3, Moby `docker-v29.9.2`, the Go, uv, pip and npm
documentation, ADR-007's phase 1 (released in `v0.2.15`), and its phase 2 (pull request #111, released in
`v0.2.18`).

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
   A restore that fails for any reason other than a validation error is logged as a warning and reported as a
   miss. The legacy service was retired on 1 February 2025, which every compatible server had to follow
   ([actions/cache README](https://github.com/actions/cache#readme)).
3. **GitHub scopes caches by ref, and now by trust.** A run restores caches of its own branch and the default
   branch; a pull request's cache lives on its merge ref
   ([dependency caching](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching)).
   Since June 2026, events that a non-collaborator can trigger on the default branch's scope get a read-only cache
   token ([changelog](https://github.blog/changelog/2026-06-26-read-only-actions-cache-for-untrusted-triggers/)),
   and since September 2026 a workflow or job can declare `cache-mode: read | write | write-only | none`
   ([changelog](https://github.blog/changelog/2026-09-10-control-github-actions-cache-access-with-cache-mode)).
   `@actions/cache` 5.2.0 and 6.2.0 honour `ACTIONS_CACHE_MODE`. GitHub removes entries not accessed in over
   7 days and caps a repository at 10 GB by default, evicting by last access: a storage-cost control, not a bound
   on how long a used entry lives.
4. **`setup-go` caches by default and writes into whatever `go env` reports.** `cache` defaults to `true`; the
   paths come from `go env GOMODCACHE` and `go env GOCACHE`; the post step saves when the primary key missed
   ([`action.yml`](https://github.com/actions/setup-go/blob/v7.1.0/action.yml),
   [`package-managers.ts`](https://github.com/actions/setup-go/blob/v7.1.0/src/package-managers.ts),
   [`cache-save.ts`](https://github.com/actions/setup-go/blob/v7.1.0/src/cache-save.ts)). Go creates module
   directories read-only, so extracting an archive over a warm module cache is expected to fail part-way; by
   fact 2 that is then a miss, and the post step uploads the whole persistent directory. The exact outcome is a
   gate case below.
5. **`setup-node` caches npm automatically** when `packageManager` or `devEngines.packageManager` names npm
   (`package-manager-cache`, default `true`), and otherwise only with `cache:`
   ([`action.yml`](https://github.com/actions/setup-node/blob/v7.2.0/action.yml)). **`setup-python`** caches only
   with `cache:` ([`action.yml`](https://github.com/actions/setup-python/blob/v7.1.0/action.yml)). Both ask the
   tool for its cache directory, so they restore into whatever the environment points at.
6. **What `setup-uv` does with the cache directory depends on its major version.**
   - **v7 and later** pick the directory from four sources: the `cache-local-path` input; `cache-dir` in the
     project's `uv.toml` or `pyproject.toml`; a `UV_CACHE_DIR` already in the environment; and, only when caching
     is on, a default, which on a self-hosted runner is `$HOME/.cache/uv`
     ([v10.4.2 `inputs.ts`](https://github.com/astral-sh/setup-uv/blob/v10.4.2/src/utils/inputs.ts#L272-L320)).
     They export `UV_CACHE_DIR` for later steps unless the source was the project file
     ([v10.4.2 `setup-uv.ts`](https://github.com/astral-sh/setup-uv/blob/v10.4.2/src/setup-uv.ts#L318-L329)); v7.0.0
     exports only when caching is on
     ([v7.0.0 `setup-uv.ts`](https://github.com/astral-sh/setup-uv/blob/v7.0.0/src/setup-uv.ts#L228-L240)). With
     `enable-cache: auto` (the default) caching is off unless `RUNNER_ENVIRONMENT` is `github-hosted`
     ([v10.4.2 `inputs.ts`](https://github.com/astral-sh/setup-uv/blob/v10.4.2/src/utils/inputs.ts#L198-L215)), so
     on a self-hosted runner with default inputs v7, v8.3.2 and v10.4.2 export nothing.
   - **v6 and earlier** export `UV_CACHE_DIR` on every run, caching on or off: the `cache-local-path` input, or
     else `$HOME/.cache/uv` on a self-hosted runner
     ([v6.0.0 `setup-uv.ts`](https://github.com/astral-sh/setup-uv/blob/v6.0.0/src/setup-uv.ts#L53),
     [`setCacheDir`](https://github.com/astral-sh/setup-uv/blob/v6.0.0/src/setup-uv.ts#L192-L195),
     [v6.0.0 `inputs.ts`](https://github.com/astral-sh/setup-uv/blob/v6.0.0/src/utils/inputs.ts#L62-L79)).
   - **Pruning.** With caching on, the post step runs `uv cache prune --ci --force` on a key miss when
     `prune-cache` is true
     ([v10.4.2 `save-cache.ts`](https://github.com/astral-sh/setup-uv/blob/v10.4.2/src/save-cache.ts#L59-L125)).
     `prune-cache` defaults to `true` from v4 through v8.3.2 and to `false` from v9.0.0
     ([v8.3.2 `action.yml`](https://github.com/astral-sh/setup-uv/blob/v8.3.2/action.yml),
     [v10.4.2 `action.yml`](https://github.com/astral-sh/setup-uv/blob/v10.4.2/action.yml#L68-L70)). `--force`
     skips uv's cache lock, and `--ci` removes pre-built wheels and unzipped source distributions: on a shared
     directory that empties what concurrent jobs are using.
   - setup-uv looks up the uv binary in `RUNNER_TOOL_CACHE`
     ([`setup-uv.ts`](https://github.com/astral-sh/setup-uv/blob/v10.4.2/src/setup-uv.ts#L144-L181)).
7. **uv reads one system-wide configuration file.** On Linux it looks for `uv/uv.toml` in each directory of
   `XDG_CONFIG_DIRS` (default `/etc/xdg`) and uses the first it finds; only if there is none does it read
   `/etc/uv/uv.toml`. Only one system file is ever used
   ([`uv-dirs` `lib.rs`](https://github.com/astral-sh/uv/blob/0.13.13/crates/uv-dirs/src/lib.rs#L129-L190)).
   Project configuration beats user configuration, which beats system configuration, and environment variables
   and command-line flags beat every file
   ([configuration files](https://docs.astral.sh/uv/concepts/configuration-files/)). `--no-config` and
   `UV_NO_CONFIG` skip every configuration file, the system file included, and `--config-file` replaces them
   all with the named file ([`uv` `lib.rs`](https://github.com/astral-sh/uv/blob/0.13.13/crates/uv/src/lib.rs#L313-L348)).
8. **Concurrent use, per tool.** The tools are built for concurrent readers and writers; their maintenance
   commands are not.

   | Tool | Where | Concurrent jobs on one directory | Growth | Maintenance commands unsafe on a shared directory |
   |---|---|---|---|---|
   | Go modules | `GOMODCACHE` | "Multiple instances of the go command may safely access the same module cache at the same time." Files are created read-only. ([Go modules reference](https://go.dev/ref/mod#module-cache)) | "no maximum size", never removed automatically | `go clean -modcache` removes the tree under running builds |
   | Go build | `GOCACHE` | "safe for concurrent invocations of the go command" ([`go` command](https://pkg.go.dev/cmd/go#hdr-Build_and_test_caching)) | entries not used recently are trimmed | `go clean -cache` |
   | uv | `UV_CACHE_DIR` | "multiple concurrent readers and writers"; cache-modifying commands take a lock ([uv cache](https://docs.astral.sh/uv/concepts/cache/)). Managed Python installs take an exclusive lock on their directory ([`managed.rs`](https://github.com/astral-sh/uv/blob/0.13.13/crates/uv-python-managed/src/managed.rs#L114-L123)). | unbounded | `uv cache clean`, `uv cache prune --force` (fact 6) |
   | pip | `PIP_CACHE_DIR` | not documented. Built wheels are written to a temporary directory and moved with `os.replace`, which the code calls "necessary to avoid concurrency issues" ([`wheel_builder.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/wheel_builder.py#L184-L188)); HTTP cache entries go through `adjacent_tmp_file` and a replace ([`network/cache.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/network/cache.py)) | unbounded | `pip cache purge`, `pip cache remove` |
   | npm | `<cache>/_cacache` | cacache: "Lockless, high-concurrency cache access", full verification on read ([cacache](https://github.com/npm/cacache)) | unbounded | `npm cache verify`, which works through the symlink and whose garbage collection removes content no index entry names yet, and whose cleanup removes `tmp`, both racing with concurrent writers (cacache 20.0.4, as bundled with npm 11.21.3, [`verify.js`](https://github.com/npm/cacache/blob/v20.0.4/lib/verify.js#L143-L147), [#L171](https://github.com/npm/cacache/blob/v20.0.4/lib/verify.js#L171), [#L242-L245](https://github.com/npm/cacache/blob/v20.0.4/lib/verify.js#L242-L245)). `npm cache clean --force` removes `<cache>/_cacache` ([`cache.js`](https://github.com/npm/cli/blob/v11.21.3/lib/commands/cache.js#L143)), which in the layout below is only the job's own symlink |

9. **What each tool trusts in its cache.**
   - **pip** reuses a wheel it built earlier if the entry's `origin.json` records a source-archive hash that the
     current install requires; it does not hash the wheel itself, "because the wheel is not the original"
     ([`prepare.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/operations/prepare.py#L690-L713)).
     `origin.json` is a plain file in the cache, so anyone who can write the cache can make a planted wheel pass
     `--require-hashes`.
   - **npm**'s `cache` setting is a parent directory: `_cacache` holds the content-addressed tarballs, `_npx` holds
     the package trees `npx` installs and runs, and `_tuf` holds the sigstore trust metadata used to verify
     registry signatures
     ([`definitions.js`](https://github.com/npm/cli/blob/v11.21.3/workspaces/config/lib/definitions/definitions.js#L430-L432)).
     `_cacache` content is verified against its integrity on read; an `_npx` tree is run as it is.
   - **Go** records module hashes against `go.sum` when it downloads, and `go mod verify` re-checks the tree; a
     build does not. The module cache's `cache/download` directory has the layout of the GOPROXY protocol, so it
     "may be used as a proxy when served by an HTTP file server or when referenced with a `file://` URL", and what
     Go takes from any proxy is authenticated with `go.sum` and, by default, the checksum database
     ([module cache](https://go.dev/ref/mod#module-cache), [`GOPROXY`](https://go.dev/ref/mod#goproxy-protocol)).
     That covers module `.mod` and `.zip` content, not the version lists a version query reads. `GOCACHE` entries
     are keyed by a hash of their inputs and are not re-checked. The toolcache,
     already shared per repository and runner-writable, holds the Go compiler itself, so a hostile job can already
     replace what every later build runs; a planted `GOCACHE` entry is the same class of risk.
10. **Docker copies image content into a volume only while the volume is empty.** At every mount the daemon checks
    whether the volume's directory has entries, and copies the image's directory (content and ownership) only when
    it has none ([`copyExistingContents`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/container/container_unix.go#L384-L400)).
    That applies to a fresh volume and to one ADR-007 has emptied. A toolcache preinstalled in a runner image
    therefore reaches a toolcache volume only while it is empty.
11. **Hooks can stop a job and change later steps' environment, but nothing sees step inputs or keeps step logs.**
    If a job-started script exits non-zero, "the job will not run and will be marked as failed", and
    `continue-on-error` does not apply to it. The first half is not what the runner does: it queues the hook as an
    ordinary step ([`JobExtension.cs`](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Worker/JobExtension.cs#L303-L313)),
    and after a failed step it still evaluates the condition of every later one
    ([`StepsRunner.cs`](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Worker/StepsRunner.cs#L200-L240)).
    So an `if: always()` step runs after a failed hook, and so does an action's `pre:` script, whose condition
    defaults to `always()`
    ([`ActionManifestManager.cs`](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Worker/ActionManifestManager.cs#L458)).
    The dispatcher's damage checks accept that; the trust gate does not (Trust gate). Job-started hooks "can also use
    environment files"
    ([run scripts](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/run-scripts)): the
    runner sets up the file commands before the hook and processes them after it, as for any step
    ([`JobHookProvider.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/JobHookProvider.cs#L81-L91)),
    so a variable a job-started hook writes to `$GITHUB_ENV` reaches every later step. It does not reach the
    variables in fact 1, which the handlers set last. A container job (`container:`) runs its steps in a container
    the runner creates with its own mounts and environment, so it gets neither the volume nor the variables the
    provider gave the runner container. It does get what a hook wrote to `$GITHUB_ENV`, which the runner passes to
    container steps (`ProcessFiles(..., Global.Container)` above). A hook sees neither the job's steps nor their
    inputs. The runner writes step logs to page files under `_diag/pages` and deletes each page once it is uploaded
    ([`JobServerQueue.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Common/JobServerQueue.cs#L918-L926)),
    so the provider cannot read them afterwards either.
12. **A self-hosted runner must stay current.** With automatic updates off, the runner must be updated within
    63 days of a newer release, or GitHub stops assigning it jobs
    ([self-hosted runners reference](https://docs.github.com/en/actions/reference/runners/self-hosted-runners)).
13. **This ADR depends on ADR-007's phase 2.** Phase 1, log only, was released in `v0.2.15`; its loader rejects
    `[host_gc].mode = "act"`. Phase 2, which adds `act`, the volume wipe and the wipe helper, was merged in pull
    request [#111](https://github.com/TzuH-Hsu/garm-provider-docker/pull/111) and first released in `v0.2.18`.
    Rotation needs `[host_gc].mode = "act"`. What this ADR relies on:
    - The protection set is a flat union over live records: generations, pnpm majors and OS keys are separate sets,
      so a toolcache volume is protected when its generation is in any record and its OS key is in any record.
    - A round considers only the cache kinds it knows (toolcache, pnpm, externals), and the wipe helper refuses any
      other kind, so a release without this ADR never wipes a `deps` volume.
    - `[host_gc].mode` defaults to `log`, which writes records and wipes nothing.
    - A volume is wiped only while the protection set's status is OK, which needs a fresh, complete record from
      every active controller; otherwise every volume stays log-only.
    - The wipe helper runs as `User "0:0"` explicitly, so with an image whose `USER` is not root it can still
      remove read-only directories such as Go's module cache.
    - Each superseded volume leaves an empty shell and create-once record volumes (`volume-superseded`, then
      `volume-reclaimed`, and `volume-protected` if it is selected again); neither shells nor records are removed
      automatically.
    - A create's time is the daemon's `Created` of its claim network, which is made before any cache lookup, and a
      runner pinned more than `inflightCreateGrace` (20 minutes) after it fails closed.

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
  `setup-go` and `package-manager-cache: false` on `setup-node`. A generation that outgrows the volume's size is
  committed but not cloned for the next job, which starts a fresh, empty lineage, and idle generations are evicted
  ([caching](https://namespace.so/docs/solutions/github-actions/caching),
  [cache volumes](https://namespace.so/docs/architecture/storage/cache-volumes),
  [`nscloud-cache-action`](https://github.com/namespacelabs/nscloud-cache-action)).
- **Caches split by trust.** Hosted CI systems keep what untrusted builds write away from what trusted builds
  restore:
  - GitHub scopes caches by ref and gives untrusted default-branch triggers read-only access (fact 3).
  - GitLab keeps protected and unprotected branches on separate caches by default (`-protected` and
    `-non_protected` key suffixes), calls it "a security feature", and says to turn it off only where every
    Developer is highly trusted ([caching](https://docs.gitlab.com/ci/caching/)). A public report against GitLab
    Runner's Docker executor describes the reverse: its default `/cache` volume is reused across all refs a runner
    handles, so an unprotected branch can plant files a protected-branch job runs
    ([#547332](https://gitlab.com/gitlab-org/gitlab/-/work_items/547332)); the report's resolution is not shown
    publicly.
  - Buildkite: "Don't allow untrusted builds to save caches that trusted builds can restore", and "Branch names
    aren't trust boundaries", because a fork's `master` matches the pipeline's `master` scope
    ([cache](https://buildkite.com/docs/pipelines/configure/cache)).
  - CircleCI keeps caches for at most 15 days, configurable down to one day
    ([caching](https://circleci.com/docs/guides/optimize/caching/)). Like GitHub's 7-day eviction, that controls
    storage; neither bounds how long a cache in steady use keeps an entry.

  A shared Docker volume has none of these by itself. This ADR gets the same split from a tier in the volume's key
  and a gate that keeps untrusted jobs off the trusted tier.
- **Package proxies.** Every one of these ecosystems has a documented way to fetch through a proxy that the
  client does not have to trust for content:
  - Go fetches modules through `GOPROXY` and checks every downloaded module against `go.sum` and the checksum
    database (`GOSUMDB`); modules matched by `GOPRIVATE` bypass both
    ([GOPROXY protocol](https://go.dev/ref/mod#goproxy-protocol),
    [checksum database](https://go.dev/ref/mod#checksum-database)).
  - npm takes `registry`, checks each tarball against the lockfile's `integrity`, and by default rewrites
    lockfile URLs on `registry.npmjs.org` to the configured registry (`replace-registry-host`, default `npmjs`,
    [`definitions.js`](https://github.com/npm/cli/blob/v11.21.3/workspaces/config/lib/definitions/definitions.js#L1939)).
  - pip takes `index-url` (`PIP_INDEX_URL`) and checks downloads only in hash-checking mode
    ([secure installs](https://pip.pypa.io/en/stable/topics/secure-installs/)).
  - uv takes an index URL and checks hashes recorded in `uv.lock`; the lock also records each package's index
    URL, so pointing an existing lock at a proxy needs uv's proxy-index support, which is a preview setting
    ([package indexes](https://docs.astral.sh/uv/concepts/indexes/)).
- **GitHub-hosted images preinstall toolchains** in the toolcache: three Go minors, three Node LTS lines and five
  Python lines on Ubuntu 24.04, updated weekly, chosen by popularity and by "how much time is saved and how much
  space is used" ([runner-images README](https://github.com/actions/runner-images#readme),
  [`toolset-2404.json`](https://github.com/actions/runner-images/blob/main/images/ubuntu/toolsets/toolset-2404.json)).
  Python builds are made per Ubuntu release ([python-versions manifest](https://github.com/actions/python-versions/blob/main/versions-manifest.json)),
  and a Go release is about 70 MB compressed ([go.dev/dl](https://go.dev/dl/)).

## Options

- **(a) Provider-managed dependency cache volumes.** A cache volume per repository, OS release and trust tier,
  like the toolcache, mounted into the runner, with each tool pointed into it. Nothing is downloaded or extracted at
  restore, because there is no restore: Go reads its caches in place, uv and pip reuse downloads and built wheels,
  npm reuses tarballs. Every tool in fact 8 is built for concurrent use. Workflows must not run their own cache
  for the same paths (the full list is under Decision), because those still restore from GitHub into the volume
  and, on a miss, upload the whole persistent directory. It cannot reproduce GitHub's ref scoping; a trust tier
  and a gate take its place (Security).
- **(b) A local cache service behind `actions/cache`.** Every action built on `@actions/cache` hits a server on
  the host, with no workflow change, and the server can keep GitHub's ref scoping. But: the stock runner cannot be
  pointed at it (fact 1), so every runner image would carry a patched or forked runner binary, rebuilt for every
  runner release within the 63-day window (fact 12); the service is long-running, stateful and reachable from
  every job network, which the provider's one-shot model does not provide and an operator would have to run; it
  speaks a private protocol that GitHub has already replaced once (fact 2); it becomes a proxy for all results
  traffic, so an outage also breaks artifacts and logs. Jobs still download and extract an archive per restore
  and upload one per miss: for the Go repository's 87 MB that is under a second of transfer on a gigabit LAN
  instead of 20 s, plus zstd decompression and the extraction of tens of thousands of small files, an estimated
  few seconds per job against none for (a). It helps only jobs that already cache: a `pip install` with no cache
  step, and `setup-uv` on a self-hosted runner (fact 6), gain nothing.
- **(c) Preinstall toolchains in the runner images.** Put Go, Python and Node under `/opt/hostedtoolcache` in the
  images, as GitHub-hosted images do. Here the persistent toolcache already makes `setup-*` find a toolchain
  instantly from the second job on, which is what the measurements show for Go. Image content reaches a toolcache
  volume only while the volume is empty (fact 10), so a preinstalled version does not reach a warm repository's
  toolcache, and keeping versions current would tie every toolchain release to this project's image releases.
  Each Go release adds about 70 MB compressed and several times that extracted, per image and per release line,
  and a Python build per Ubuntu release. The gain is one download per repository and OS release.
- **(d) Hybrids.** (b) for dependency caches with (c) for toolchains takes on (b)'s costs and adds (c)'s for a gain
  the toolcache already gives. (a) with (b) as an operator's own add-on works only for tools that (a) does not
  cover, since both would write one directory. (a) with (e) is the per-tool split decided below.
- **(e) Pull-through package proxies, configured through `extra_env`.** An operator runs a proxy for each public
  upstream on or near the host and allows the clients' variables in `[extra_specs].allowed_env` (`GOPROXY`,
  `PIP_INDEX_URL`, `npm_config_registry`, uv's index variables); pools set them in `extra_env`. No provider code,
  no runner patch, no workflow change. Clients verify what the proxy serves (What others do), and the proxy is
  only read by jobs, so a job cannot plant anything in it; one proxy can serve every repository on the host. It
  saves only downloads: no Go build cache, no built wheels, no extraction, and `setup-go` still restores
  GitHub's archive unless `cache: false`. Private modules (`GOPRIVATE`) and private registries bypass it, and it
  must not hold credentials for private registries, or it would serve one repository's packages to every other.

| | (a) volumes | (b) cache service | (c) preinstall | (e) package proxies |
|---|---|---|---|---|
| Workflow changes | the setup-* inputs listed under Decision | none | none | none; `setup-go` `cache: false` to drop its restore |
| Per-job cost on a hit | none | download and extract the archive locally | none | install and build from local downloads |
| Saves builds (Go build cache, built wheels) | yes | if the job caches them | no | no |
| pip without a cache step, uv on self-hosted | covered | not covered | not applicable | covered |
| Trust: who can write what later jobs use | any trusted job of the repository on a trusted-tier pool, without ref scoping; untrusted triggers fail there and write only the untrusted tier | GitHub's ref scoping, if the server verifies tokens | the image publisher | nobody but the proxy and its upstream; clients verify by lockfile, `go.sum` or `--require-hashes`; unhashed pip installs trust the proxy |
| Shared across repositories | no | no, if the server scopes | yes | yes |
| Concurrency | the tools' own (fact 8) | one archive per key; last save wins | read-only | the proxy's |
| Disk growth | per repository, OS and tier; bounded by rotation and ADR-007 | the service's own eviction | image size per release | the proxy's own eviction |
| Operator complexity | a config table and a pool key | a service, a patched runner, network reachability | none | a service per ecosystem, an `allowed_env` entry |
| Maintenance | the variable or file per tool | runner patch per release; follows a private protocol | toolchain versions per release | the proxy software |

## Decision

Decide per tool, on measurements:

- **Go: option (a)**, opt-in, keyed by repository, OS release and trust tier, behind the fail-closed trust gate,
  with a time-based rotation that ADR-007 reclaims through its existing superseded-volume path. Go's build cache
  is most of the gain and only (a) keeps it, and Go's module cache is documented for concurrent use.
- **uv: option (a), on the trusted tier only** (proposed). It is the one of the three whose cache holds unpacked and
  built packages, so a volume saves writes and builds and not only downloads.
- **pip: option (e), no volume** (proposed). pip installs a wheel it built earlier without re-checking it, on the
  strength of a plain file in the cache (fact 9), so a shared pip cache hands any job that can write it a path into
  later jobs, and pip still copies and unpacks every wheel on every job.
- **npm: option (e), no volume for now** (proposed). Its cache holds compressed tarballs, so a volume saves the
  download and leaves the extraction, which is most of what `npm ci` writes. The layout below stays specified.

  The reasons, the numbers and the uv design are in [uv, npm and pip](#uv-npm-and-pip).
- **Trust tiers and the gate.** Each pool declares a tier; the trusted tier's pre-check fails untrusted triggers
  before checkout (Trust gate), and the untrusted tier gets its own volumes and a shorter rotation.
- **Reject (b)** as a built-in feature, and **(c)** for toolchains.

The required workflow inputs are a workaround for a platform limit, described below.

### uv, npm and pip

*Proposed 2026-12-25. Not implemented: `allowed_tools` still accepts only `go`.*

**What phase 0 measured.** Public sample projects, each installed with an empty cache and with a full one. npm: the
lockfiles of
[`actions/setup-node`](https://github.com/actions/setup-node/blob/ebcb37d84df9ac7f6d8499870d7b519060d3c7f1/package-lock.json)
and [`github/docs`](https://github.com/github/docs/blob/4810584fb4e8cbac9a162cda0bdcad0b35de0dea/package-lock.json),
`npm ci --ignore-scripts` for linux/x64. Python 3.14: a *web* set (FastAPI, SQLModel, boto3, mypy, ruff; 85 packages),
a *data* set (NumPy, SciPy, pandas, scikit-learn, Matplotlib, PyArrow, Polars; 21 packages) and a *source build* set
(regex, PyYAML, psutil, MarkupSafe, no binary wheels). uv 0.14.0, npm 11.20.0, pip 26.3.1.

| Sample | Tool | Downloaded, empty cache | Stored: cache + installed | Seconds, empty cache | Seconds, full cache |
|---|---|---|---|---|---|
| `setup-node`, 477 packages | npm | 29 MB | 34 + 190 MB | 25, 33, 69 | 43, 39, 12 |
| `github/docs`, about 1,170 packages | npm | 169 MB | 173 + 860 MB | 22, 12 | 38, 14 |
| web | uv, copy | 65 MB | 198 + 205 MB | 35, 9, 11 | 4, 6, 11 |
| web | uv, clone | | | | 0.4, 0.3, 0.4 |
| web | pip | 76 MB | 75 + 269 MB | 62, 62, 69 | 31, 41, 31 |
| data | uv, copy | 152 MB | 522 + 531 MB | 14, 14, 19 | 12, 22, 20 |
| data | uv, clone | | | | 0.7, 0.7, 0.7 |
| data | pip | 155 MB | 152 + 668 MB | 103, 57, 126 | 103, 59, 32 |
| source build | uv, copy | 6 MB | 36 + 10 MB | 18, 25, 22 | 0.2, 0.2, 0.2 |
| source build | pip | 7 MB | 8 + 11 MB | 44, 25, 23 | 1.3, 1.4, 1.3 |

With a full cache every run downloaded nothing. For pip that includes the index only because the runs followed each
other closely: PyPI lets a client reuse an index page for 10 minutes, and a later job asks again. The operating
system's count of what the process wrote is higher than the stored size, and shows the same pattern for the Python
tools. For the data set it was about 1,270 to 1,370 MB with an empty cache, 750 to 790 MB with a full cache and
copying, and 20 MB with cloning. For pip it was 1,390 to 1,530 MB and 980 to 1,210 MB. For npm it varied more between
two equal runs than between an empty and a full cache.

How to read it:

- **Downloaded** is counted on the wire by a local proxy, and carries over between machines, except that the Python
  sets used macOS wheels. For Linux x86-64 the web set is about 59 MB and the data set about 212 MB, summed from the
  sizes in `uv.lock`.
- **Stored** is what the install leaves on disk (allocated size): the cache, and `node_modules` or the virtual
  environment. It is the lower bound of what a job writes.
- **Seconds** come from a development machine that was busy and short of memory, so they spread widely. Only large
  differences mean anything, and none of them is a prediction for a runner.
- Measured on macOS (APFS), not in a runner. Whether uv's clone works between a cache volume and the job's workspace
  volume is a gate case below. For pnpm it does ([`package-store-installs.md`](../package-store-installs.md)).

**What a warm volume would save, and what stays.**

| | Saved on every job | Stays on every job |
|---|---|---|
| uv | the download, unpacking into the cache, source builds; on a reflink host also the copy into the virtual environment | on ext4, one copy of every package into the virtual environment |
| npm | the download and the write of the compressed tarballs | extracting every tarball into `node_modules`, install scripts |
| pip | the download, the cache write, source builds | index requests (once a page is older than 10 minutes), a temporary copy of every wheel, unpacking, byte-compiling |

The runner's home directory and the job's workspace are on different mounts, so uv cannot hard-link between them and
is expected to write every package twice today: once into its cache and once into the virtual environment. A volume
removes the first write everywhere, and the second one where the filesystem can clone.

**Decision per tool.**

- **uv: a volume, trusted tier only.** Half of what an install stores is the cache, and source builds disappear. The
  time is another matter: with copying, a full cache made the data set no faster on the test machine, and the web set
  only somewhat faster. The expected gain on ext4 is therefore the download and about half of the writes, and on a
  reflink host nearly everything. The saving grows with the size of the packages. A Linux environment with the default
  CUDA build of PyTorch, torchvision and ONNX Runtime downloads about 3.3 GB (summed from `uv.lock`, not installed),
  on every job. A repository that only needs PyTorch on the CPU should first switch to the CPU index ([uv with
  PyTorch](https://docs.astral.sh/uv/guides/integration/pytorch/)), which saves more than any cache.
- **npm: no volume for now.** The tarballs are 15 to 17% of what `npm ci` stores, and a full cache made neither sample
  measurably faster. A registry proxy (option (e), `npm_config_registry`) saves the same download for every repository
  on the host, and `setup-node`'s own cache moves about the same bytes from GitHub instead of the registry. A
  repository for which `node_modules` is the cost gets more from pnpm, whose store already persists (ADR-003) and
  holds unpacked files. The npm layout in this ADR stays specified. Build it if an operator who cannot run a proxy
  shows that the tarball download dominates a job.
- **pip: no volume.** The saving is smaller than uv's for the same packages, the cache is the least safe one to share
  (fact 9), and pip does not document concurrent use: its source describes a race between processes that write the
  same entry, and relies on a URL always returning the same data
  ([`network/cache.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/network/cache.py)). Two things need no
  provider code:
  - `uv pip install -r requirements.txt` installs the same requirements through uv, and so uses the volume;
  - without a persistent cache, pip's cache write is thrown away with the runner. `PIP_NO_CACHE_DIR=1` in `extra_env`
    (allowed through `[extra_specs].allowed_env`) skips it. Do not set it for jobs that use `setup-python` with
    `cache: pip`, which asks `pip cache dir`: with the cache off, that command fails.

  `pip` stays a reserved name in `allowed_tools` and keeps being rejected.

**The proxies.** `PIP_INDEX_URL` and `npm_config_registry` are enough for pip and npm. uv records each package's URL
in `uv.lock`, so a plain `UV_DEFAULT_INDEX` does not redirect an existing lock. Since 0.13.13 uv has proxy indexes,
still a preview feature, set with `UV_PREVIEW_FEATURES=proxy-index`, `UV_PROXY_INDEX=<name>=<simple URL>`,
`UV_PROXY_INDEX_<NAME>_PROXY_FOR=https://pypi.org/simple/` and `UV_PROXY_INDEX_<NAME>_ARTIFACT_BASE_URL=<files URL>`
([package indexes](https://docs.astral.sh/uv/concepts/indexes/)). A proxy saves the external download and no disk
write.

#### uv on the volume

- **How uv finds it.** As specified in [Mount and environment](#mount-and-environment): the entrypoint, as root,
  writes `/etc/uv/uv.toml` with one line, `cache-dir = "<path>/uv"`. The provider sets no uv variable.
- **Link mode.** Unset. uv has tried `clone` first on Linux since 0.10.5, then a hard link, then a copy
  ([`link-mode`](https://docs.astral.sh/uv/reference/settings/#link-mode), [0.10
  changelog](https://github.com/astral-sh/uv/blob/0.14.0/changelogs/0.10.x.md)). A hard link never works between two
  mounts, so the expected result is a clone on a reflink host and a copy on ext4. An older uv goes from the hard link
  straight to a copy, which the kernel may still turn into a clone on a reflink host (as it does for pnpm).
- **Eligibility.** Everything that holds for Go, and in addition:
  - the pool is on the trusted tier. `ValidatePoolInfo` already rejects `uv` elsewhere, and the allocation checks it
    again and drops `uv` with a reason, because GARM may create a runner without that call;
  - the runner image can prepare it. `garm.docker/dep-cache=1` is on images that know only Go, and on such an image uv
    would silently stay uncached. The images gain a second label, `garm.docker/dep-cache-tools="go uv"`. The provider
    enables the tools that are both requested and listed, reads a missing label as `go`, and logs what it dropped with
    the reason `image_label`;
  - no other configuration wins over the system file (the list under Mount and environment). The entrypoint then
    leaves uv out of the `tools=` line of `/etc/garm/dep-cache.conf` and logs why, so the pre-check does not prepare a
    directory nobody uses.
- **Its own volume name.** A pool with `uv` appends `-uv` to the volume name under [Cache kind and
  keys](#cache-kind-and-keys). Without it, a Go volume that was filled while `untrusted = "allow"` was set, or by a
  pool without the gate, would become the uv cache after a config change, and uv would install what an ungated job left
  there. The loader accepts `uv` only with the gate on, so every job that ever wrote a `-uv` volume passed the gate.
  The price is a cold Go cache once, when `uv` is added to a pool.
- **Workflows.** `setup-uv` v7 or later without `enable-cache: true`. With it, the action exports its own
  `UV_CACHE_DIR`, and the job goes back to GitHub's cache without a warning. No `uv cache prune` or `uv cache clean`
  step: uv's own CI guide recommends `uv cache prune --ci` for caches that get uploaded, and on the volume it would
  delete the wheels every later job needs.
- **Failure behaviour.** The pre-check creates `<path>/uv` as the runner user and applies Go's checks: a real
  directory, owned, readable and writable. It also looks for another user's entries, which a `sudo uv` leaves behind,
  in the top level and the bucket directories only, not in the unpacked files below them, within the same 2-second
  limit. If a check fails, it writes `UV_CACHE_DIR=$RUNNER_TEMP/garm-dep-cache/uv` to `$GITHUB_ENV`, which beats the
  system file. The job then runs uncached, with the warning annotation, and does not fail.
- **Concurrency.** uv documents that its "cache supports multiple concurrent readers and writers", and that commands
  which modify the cache wait for running ones ([cache](https://docs.astral.sh/uv/concepts/cache/)). That lock is a
  file in the cache, so it has to work between containers that share the volume (a gate case). Buckets are versioned,
  so jobs with different uv versions can share it.
- **Trust.** uv does not re-check unpacked files. It compares the hash recorded at download time with `uv.lock`
  ([`hash.rs`](https://github.com/astral-sh/uv/blob/0.14.0/crates/uv-distribution/src/hash.rs),
  [`registry_wheel_index.rs`](https://github.com/astral-sh/uv/blob/0.14.0/crates/uv-distribution/src/index/registry_wheel_index.rs)).
  Tested with 0.14.0: after one line was added to a package file in the cache, `uv sync --frozen` installed the
  changed file without a message. So any job that can write the volume can run code in every later uv job of the
  repository until the epoch ends. The tier and the gate are the control. `untrusted = "allow"` removes the gate, so
  the loader rejects `uv` in `allowed_tools` together with it. npm behaves differently: a tarball changed in the same
  way was detected and downloaded again.
- **Size.** uv never shrinks its cache by itself, and its documentation warns that on a self-hosted runner it "can
  grow unbounded" ([uv in GitHub Actions](https://docs.astral.sh/uv/guides/integration/github/)). Here the epoch
  bounds it, unless `rotate_days = 0` turns rotation off: then the operator has to raise `generation` or remove the
  volume by hand. Plan for the unpacked size of every package version a repository uses in one period. For CUDA builds that
  is several gigabytes per PyTorch version, and `rotate_days = 7` suits such a repository better than 30. uv-managed
  Python installs are not in the cache directory (open question 3).

#### Live gate for uv

In addition to the uv cases under [Rollout](#rollout):

1. **Reuse.** Job A fills an empty volume. Job B (`needs: A`) runs `uv sync --frozen` and downloads nothing. In both
   jobs `uv cache dir` is under the mount.
2. **Writes.** The runner container's `io.stat` for job B, on ext4 and on a reflink filesystem, next to a pool without
   the cache. Expected: about one copy of the environment on ext4, and close to none with reflink. This decides
   whether the documentation may promise more than the download on ext4.
3. **Source build.** A package without a wheel is built in job A and reused in job B, with no compiler run in B.
4. **Concurrency.** Three jobs sync different locks into one empty volume at once, and all pass. A `uv cache prune` in
   a fourth job waits for them.
5. **Two uv versions** share the volume, one of them older than 0.10.5, and both pass.
6. **`enable-cache: true`** leaves the volume unchanged (already under Rollout), and `uv cache dir` in a later step
   shows the directory in use.
7. **`uv cache prune --ci`** in a job: record what the next job downloads again, and check that the documentation says
   so.
8. **An older image** with `garm.docker/dep-cache=1` and no tools label gets Go only, with the reason in the create
   line. An image with an ineligible configuration has no `uv` in `dep-cache.conf`.
9. **Damage.** `<path>/uv` replaced by a symlink, made read-only, and holding root-owned entries after `sudo uv sync`:
   each time the next job is redirected, warns and passes.
10. **Trust.** A fork pull request on the trusted tier fails before checkout and leaves the `uv` directory unchanged.
    The loader rejects `uv` with `untrusted = "allow"`, and `ValidatePoolInfo` rejects it on an untrusted-tier pool. A
    create that skips `ValidatePoolInfo` gets no uv cache on that tier. After a switch from `untrusted = "allow"` with
    Go to `"fail"` with Go and uv, the first job starts on an empty volume.
11. **Go unaffected.** The Go cases pass on a pool with `["go", "uv"]`, on the same volume.

### Cache kind and keys

A new cache kind, `deps`, one volume per **(repository, OS release, trust tier, generation, rotation, epoch)**,
and with the optional pool scope also per pool:

`garm-cache-deps-<repokey>-<oskey>-<generation>-r<rotate_days>-e<epoch>[-p<poolkey>][-u]`

- **Repository** and **OS release** are ADR-003's `repokey` and `oskey`, with ADR-003's eligibility narrowed for
  organizations: repository pools get a volume; organization and enterprise pools only when both
  `[cache].allow_org_shared` and `[dep_cache].allow_org_shared` are true. The second switch, default `false`, keeps
  an operator who shares the toolcache across an organization from also sharing every member repository's
  dependency and build caches without deciding to. An unclassifiable URL gets no volume. pip and uv keep wheels
  built against the release's glibc, so the OS key is needed.
- **Trust tier** is the pool's `extra_specs.cache_tier`: `trusted` (the default) or `untrusted`. The trusted tier
  keeps the name above with no suffix, so nothing is migrated; the untrusted tier appends `-u`. A trusted-tier
  pool runs the trust gate and fails untrusted triggers (Trust gate); an untrusted-tier pool lets them run on a
  volume no trusted-tier pool mounts. The same split applies to the toolcache and the pnpm store
  ([Trust tiers](#trust-tiers-and-the-amendment-to-adr-003)).
- **Generation** is `[dep_cache].generation`, an operator salt like `[cache].generation`. Changing it starts every
  repository on a new, empty volume and supersedes the old ones.
- **Rotation** is the tier's effective rotation: `rotate_days` for the trusted tier, `untrusted_rotate_days` for
  the untrusted tier. It is in the name and the labels because two provider entries that serve one repository with
  different rotations compute different epochs; each gets its own volume, and ADR-007 protects each by its own
  rotation.
- **Epoch** bounds growth and the life of anything a job planted. With rotation on,
  `epoch = floor((d + offset) / rotation)`, where `d` is the claim network's daemon `Created` in whole days since
  the Unix epoch (fact 13) and `offset` is the first 8 hex characters of the volume's `repo-url-digest` label read
  as a number, modulo the rotation, so repositories roll over on different days. With rotation off, which only the
  trusted tier allows, the epoch is `0`.
- **Scope** is `[dep_cache].scope`: `repository` (the default) or `pool`. With `pool`, the name gains `-p` and
  ADR-006's pool key, here the first 8 hex characters of `sha256(pool ID)`, and the volume a `pool-key` label, so
  each pool of a repository has its own dependency cache. It is not the default: the trust split is the tier's
  job, the toolcache that holds the Go compiler is still shared by the repository's pools of one tier, and every
  pool would start cold, again whenever a scale set's ID changes (ADR-006). It suits an operator who wants pools of
  one repository with different workloads not to grow one cache.

Labels are ADR-003's: `managed`, `controller-id`, `cache=true`, `cache-kind=deps`, `repo`, `repo-url-digest`,
`os-release` and `last-used`, plus `cache-tier` (`trusted` or `untrusted`), `dep-generation`, `dep-rotate` and
`dep-epoch`, `pool-key` with the pool scope, and never `instance-name`. The new labels join
`cacheIdentityLabelKeys`; `cache-tier`, `dep-generation`, `dep-rotate` and `dep-epoch` are required for `deps` in
`requiredCacheIdentityKeys` (`internal/spec/cache.go`), and `pool-key` is required when the scope is `pool`, so
post-pin revalidation fails closed on a volume that lacks one or carries the other tier. Discovery is by label
with ADR-003's route-around rule and post-pin revalidation, and ADR-007's tombstone and window checks cover the new
volume at the same three points. ADR-004's predicate cannot match it.

**Why the epoch stays in the name rather than two alternating slots.** Two slots (`-s0`, `-s1`) would bound the
number of shells at two per repository, but not the records, which ADR-007 writes per transition either way
(fact 13). Docker volume labels cannot change, and a wiped shell carries no mark the create path can check
cheaply, so a create cannot tell an emptied slot from one whose wipe never ran. Wipes stop whenever the protection
set is not OK (fact 13), which can last longer than a rotation period on a host with a stale record, and a reused
slot would then bring back a cache, and anything planted in it, from two periods earlier. With the epoch in the
name a missed wipe costs disk, never freshness.

**Clock steps.** Epochs come from daemon time, so the provider host's clock does not matter. If the daemon's clock
steps back across a boundary, creates compute the previous epoch and find either its full volume (not yet wiped),
its emptied shell (a cold cache, which ADR-007 sees protected again) or a tombstone, on which the create fails
closed and GARM retries. ADR-007's wipe never empties a volume a container references, and its grace starts only
at the first `volume-superseded` record. The previous epoch is therefore not protected separately: that would keep
two full volumes per repository at all times for a case whose worst outcome is a cold cache. **The next epoch is
protected**, because that costs nothing in steady state, where its volume does not exist yet. If the clock steps
forward across a boundary and back, a volume created for the next epoch is kept until that epoch arrives instead
of being superseded and wiped in between. It also helps the backward step above: the volume that was current
before the step is the next epoch's from the stepped-back clock's view, so it stays protected and is not wiped
while the clock is behind.

### Trust tiers and the amendment to ADR-003

A repository's toolcache and pnpm store are shared by all its pools today (ADR-003), so a dependency cache split
by tier would separate nothing while an untrusted job could still replace the Go compiler in the shared toolcache
(fact 9). This ADR therefore amends ADR-003: `extra_specs.cache_tier` keys the toolcache and the pnpm store by tier
too. It applies to every pool with persistent caches, with or without `dep_cache`.

- **Trusted tier: unchanged.** The names, the labels and the selection of today's toolcache and pnpm volumes stay
  as they are, and an existing volume without a `cache-tier` label is a trusted-tier volume. No volume is migrated
  and no cache goes cold.
- **Untrusted tier: new volumes.** `garm-cache-toolcache-<repokey>-<oskey>-<generation>-u` and
  `garm-cache-pnpm-<repokey>-<oskey>-<pnpm major>-u`, labelled `cache-tier=untrusted`, which joins their
  identity keys.
- **Never crossed.** Docker's label filters cannot express "no such label", so a trusted-tier create filters the
  candidates it finds and refuses any volume labelled `cache-tier=untrusted`, both when it selects and in post-pin
  revalidation; an untrusted-tier create requires the label. A squatter on either name is routed around as before.
- **Not tiered.** The externals volume holds no repository data and is mounted read-only. The diagnostic-log
  volume is not part of this amendment: jobs of both tiers mount the repository's one volume read-write, so an
  untrusted job can read, change or delete the logs of trusted ones. Nothing runs from it.
- **Not a boundary on `privileged-sidecar` pools.** Their jobs are root-equivalent on the host (ADR-001, "Residual
  risk") and can reach every volume there, so an untrusted-tier pool in that mode can write the trusted tier's
  caches. Untrusted jobs do not belong on such a pool on a host with trusted caches.
- **What a tier is not.** A tier is what the pool says it is. Only the trust gate checks the job against it, and
  only on `dep_cache` pools; a trusted-tier pool without `dep_cache` keeps ADR-003's accepted risk, and extending
  the gate to it is open question 7.

ADR-003 has an amendment that points here.

### Mount and environment

The volume is mounted at `[dep_cache].path` (default `/opt/dep-cache`). Each enabled tool gets a sub-directory and
is pointed at it in the way its setup action leaves alone or overrides harmlessly:

| Tool | How the tool is pointed at the volume | Sub-directory | Why this way |
|---|---|---|---|
| `go` | `GOMODCACHE`, `GOCACHE` set by the provider | `go/mod`, `go/build` | Go reads only `go env`; `setup-go` with `cache: false` leaves them alone |
| `pip` (not planned) | `PIP_CACHE_DIR` set by the provider; trusted tier only | `pip` | pip reads only its config and environment |
| `uv` | trusted tier only; `cache-dir` in `/etc/uv/uv.toml`, written by the entrypoint as root in the container layer, only when no other system file would win (below) | `uv` | not `UV_CACHE_DIR`: `setup-uv` v7 and later adopt a preset `UV_CACHE_DIR` and with caching on would prune and upload it (fact 6). With the system file, `setup-uv` v7 and later without caching export nothing and uv uses the volume; with caching on they export their own `$HOME/.cache/uv`, which beats the system file (fact 7), so the prune and upload touch only a job-local directory |
| `npm` (not planned for now) | `$HOME/.npm/_cacache` is a symlink to the volume's `npm/_cacache`; no variable | `npm/_cacache` | only the verified tarball store is shared; `_npx` and `_tuf` (fact 9) stay in the job's home |

Provider-injected names win over `extra_env` (ADR-005), so a pool cannot point `GOMODCACHE`, `GOCACHE` or
`PIP_CACHE_DIR` elsewhere. A pool that enables no tool gets no volume. The tool list is not part of the identity:
one repository's pools share the volume whatever subset each enables. npm's directory is separate from the pnpm
store and its `cache-dir` (ADR-003), and pnpm reads neither `npm_config_cache` nor `~/.npm`; a gate case confirms
it for pnpm 10 and 11. A project that sets uv's `cache-dir` in its own `uv.toml` or `pyproject.toml` uses that
directory instead (fact 7), which is an opt-out, not a hazard; so are `--no-config`, `UV_NO_CONFIG` and
`--config-file`, which skip the system file.

**Where the uv layout does not apply.**

- **`setup-uv` v6 and earlier** export `UV_CACHE_DIR=$HOME/.cache/uv` on every run (fact 6). That beats the
  system file, so uv silently stops using the volume; nothing breaks, the job is uncached. The remedy is v7 or
  later, or on v6 `cache-local-path: <path>/uv` with caching off, which points uv at the volume and is safe
  because v6 prunes only with caching on.
- **Another system file.** uv uses only the first system file it finds, and one under `XDG_CONFIG_DIRS` (default
  `/etc/xdg`) wins over `/etc/uv/uv.toml` (fact 7). The entrypoint therefore checks every directory in
  `XDG_CONFIG_DIRS` as the container starts, or `/etc/xdg` when it is unset or empty, and if any holds
  `uv/uv.toml` it leaves uv out and logs `dep_cache uv ineligible: system config <path> takes precedence`. It also
  refuses, with a logged reason, to overwrite an `/etc/uv/uv.toml` the image already has, since that file is the
  image builder's. A later step that sets `XDG_CONFIG_DIRS` itself is the workflow's choice, like `--no-config`.
- **A relative entry in `XDG_CONFIG_DIRS`.** uv resolves it against the working directory of each uv command, which
  is the job's checkout, so a repository could supply a system file. The entrypoint treats any relative entry as
  making uv ineligible, with the entry in the logged reason.
- **A user-level file.** User configuration beats system configuration
  ([`uv` `lib.rs`](https://github.com/astral-sh/uv/blob/0.13.13/crates/uv/src/lib.rs#L340-L347)), so a
  `cache-dir` in `~/.config/uv/uv.toml` or `$XDG_CONFIG_HOME/uv/uv.toml` baked into the image wins. The entrypoint
  marks uv ineligible when either file exists in the image at start, with the path in the logged reason.
- **`UV_CACHE_DIR` or `UV_NO_CONFIG` in the environment**, from the image's `ENV` or a pool's `extra_env`. Both beat
  the system file (fact 7). The entrypoint marks uv ineligible when either is set at start, with the name in the
  logged reason.

In each of these cases the other tools are unaffected, uv uses its own default or the configured directory, and
the job runs uncached; nothing breaks.

In the v6 remedy, `<path>` is `[dep_cache].path` as the job sees it, the mount point inside the runner container
(default `/opt/dep-cache`). Action inputs do not expand environment variables, so the workflow writes the path out,
for example `cache-local-path: /opt/dep-cache/uv`.

`UV_LINK_MODE` is left unset: uv clones where the filesystem can and copies otherwise (open question 4). `GOFLAGS`,
`GOPROXY` and the indexes are left to option (e) and the workflow.

### Directory preparation

A fresh volume mounts with the ownership of the image's directory (fact 10). The runner images create
`[dep_cache].path`'s default, `/opt/dep-cache`, owned by the runner user, and carry a capability label
`garm.docker/dep-cache=1`. An image without the label gets no volume and the create logs why, so an older or
derived image never runs a job on a cache it cannot use safely.

- **The entrypoint, as root, touches only the mount root.** When the provider sets `GARM_DEP_CACHE_DIR`, it checks
  that the path is a directory and a mount point, `chown`s that one directory (not recursively, not following
  symlinks) to the runner user, and, when `uv` is enabled (`GARM_DEP_CACHE_TOOLS`) and eligible (Mount and
  environment), writes `/etc/uv/uv.toml`. Root never creates, follows or repairs anything inside the volume, which
  every job of the repository can write.
- **Sub-directories are created as the runner user**, by a fixed job-started pre-check, `hooks/dep-cache.sh`,
  next to ADR-006's `slot-trust.sh`. It is not a `job-started.d` drop-in: the dispatcher exits on
  `job_hooks = "off"` before it runs any drop-in, and only the fixed pre-checks run ahead of that switch. It runs
  the trust gate first (next section) and touches the volume only after the gate passes. For each
  enabled tool it creates the sub-directory if missing, then checks that it is a real directory (not a symlink,
  not a file) owned by the runner user; for npm it also creates the `$HOME/.npm/_cacache` symlink.
- **Damage is redirected, never repaired.** If a tool's directory fails the check, the pre-check points that tool
  at a fresh directory under `$RUNNER_TEMP` for this job (through `$GITHUB_ENV`, which reaches later steps,
  fact 11; for npm by replacing its own symlink). The job runs uncached instead of failing, so a repository
  cannot be stopped by one bad job. The message names two remedies: the repository's next rotation replaces its
  volume within one period, and raising `[dep_cache].generation` replaces every repository's volume at once.
- **What the pre-check prints.** Nothing when every tool passes. After a redirect, exactly one line:
  `Dependency cache: redirected <tools>`, where `<tools>` is a space-separated list of the redirected tools.
- **How the dispatcher runs it.** Like `slot-trust.sh`: before the `job_hooks` switch, whatever `job_hooks` says,
  under its own timeout. The dispatcher reads only the first output line and parses it, never prints it:
  - if it is `Dependency cache: redirected ` followed by tokens that are each one of `go`, `pip`, `uv` or `npm`,
    the dispatcher emits one warning annotation from a fixed template, `::warning title=Dependency cache::The
    persistent <tools> cache of this repository is damaged; this job uses a job-local cache. It is replaced at the
    repository's next rotation, or at once for every repository when the operator raises [dep_cache].generation.`,
    with `<tools>` rebuilt from the validated tokens, so nothing the pre-check or a planted file name produced
    reaches the annotation;
  - any other output is dropped;
  - the pre-check's own exit status is read from a status file (or `PIPESTATUS` when it runs outside the output
    pipe), because `timeout ... | head -c` would hide it. On `124` or `137`, a timeout or the kill after it, the
    dispatcher prints the fixed line `Dependency cache: pre-check timed out; tools run on the volume unchecked`,
    and any other status is ignored. The trust gate is a separate run of the script with its own time limit, and
    its status decides whether the job runs at all (Trust gate).

  The dispatcher contract for drop-ins (`0`, `10`, anything else) is unchanged; the gate's status belongs to the
  fixed pre-check, not to the drop-in contract.
- **The one new power.** Today a check's output is only an escaped message. The amendment to ADR-002 lets
  `dep-cache.sh`, and no other check, write `$GITHUB_ENV`, and only the names `GOMODCACHE`, `GOCACHE`,
  `PIP_CACHE_DIR` and `UV_CACHE_DIR`, each set to a directory under `$RUNNER_TEMP`. Two measures back this up:
  - the dispatcher runs every `job-started.d` drop-in under `env -u GITHUB_ENV -u GITHUB_PATH`, so a drop-in does
    not get the file names;
  - a unit test pins `dep-cache.sh`: it writes only those four names, each value lies under `$RUNNER_TEMP` and has
    no newline, each line is written with `printf '%s=%s\n'`, and it writes nothing when `RUNNER_TEMP` is unset.

  This is review plus a test, not a sandbox: a drop-in running as the runner user can still find the file under
  the runner's `_runner_file_commands` directory.
- **If the pre-check times out** or crashes, nothing is redirected: the job runs on the volume, unchecked, as it
  would without the pre-check. A damaged directory then makes the tool fail or run uncached, and the next job's
  pre-check tries again. This holds with the trust gate active too: by then the gate has already passed the job.

### Trust gate

GitHub's ref scoping and read-only tokens (fact 3) cannot be reproduced on a shared read-write volume, and the
provider does not know the job when it mounts one. What the runner image can do is end an untrusted job before the
job runs any step, from the job-started hook, which runs before everything the job brings with it. A hook that only
exits non-zero is not enough, because steps with `if: always()` and `pre:` scripts run after it (fact 11). So the
hook stops the process that would run them before it decides, and ends that process when it refuses. The volume is
already mounted by then, because the provider mounts it before GitHub assigns the job. Everything below holds from the
moment the hook runs; what can happen before that is listed under Gaps.

- **Where it runs.** The dispatcher runs `dep-cache.sh gate` before anything else, whatever `job_hooks` says.
  It is active when the pool's tier is `trusted` and `[dep_cache].untrusted` is `"fail"`, the default. The provider
  passes the mount point, the tier, the mode and the two lists below to the container, and the entrypoint, as root and
  before the runner starts, writes them to `/etc/garm/dep-cache.conf`, root-owned and read-only. The gate reads only
  that file, never the environment (Amendments). The payload is read with the image's `jq` or `python3` under a fixed
  `PATH`, as `slot-trust.sh` does.
- **The rule.** ADR-006's `trusted_events` and `untrusted_actors` semantics, without its default-branch condition.
  A job is trusted when all of these hold:
  - `GITHUB_EVENT_NAME` is in `[dep_cache].trusted_events` (default `push`, `schedule`, `workflow_dispatch`,
    `merge_group` and `pull_request`) and in the runner image's own list of events that may be trusted;
  - neither `GITHUB_ACTOR` nor `GITHUB_TRIGGERING_ACTOR` is in `[dep_cache].untrusted_actors` (default
    `dependabot[bot]` and `renovate[bot]`), compared without regard to case, as GitHub logins are;
  - the event payload at `GITHUB_EVENT_PATH` is readable, it carries a pull request if the event is
    `pull_request`, `pull_request_review` or `pull_request_review_comment`, and when it carries one,
    `pull_request.head.repo.full_name` equals the payload's `repository.full_name`. A fork's pull request fails
    this, and so does one whose head repository no longer exists (`head.repo` is null): a missing field is
    untrusted.

  Any branch of the repository passes. The volume is shared by every ref of the repository by design, and anyone
  who can push a branch can already write the toolcache. ADR-006 also requires the default branch because it keeps
  a privileged daemon's state between jobs; this cache's boundary is the repository and its tier.
- **Untrusted by default:** `pull_request_target`, `issue_comment`, `workflow_run`, `pull_request_review`,
  `pull_request_review_comment` and every other event not listed. Only events whose trigger needs write access to the
  repository, and the three pull request events the fork test covers, can be listed; the loader, the JSON schema and
  the runner image refuse the rest (Amendments). `pull_request_target`, for example, runs with the base repository's
  rights for a pull request that may come from a fork, and `issue_comment` lets anyone who can comment start a job.
- **Fail closed.** While the gate is active, the dispatcher lets the job run only when `dep-cache.sh` exits `0`.
  Exit `20` means untrusted, with the first line `Dependency cache: untrusted <reason>`, where `<reason>` is one of
  `config`, `event`, `actor`, `fork` or `payload`. A timeout (`124`, `137`), a crash, any other status, a missing
  `dep-cache.sh`, a process that cannot be started, and an error or a signal that would end the dispatcher itself
  before the gate has decided refuse the job as well. A missing or malformed settings file refuses every job, with
  or without a dependency cache (reason `config`). The dispatcher then ends the job without running a drop-in, with
  one message from a fixed template, the reason rebuilt from the fixed set or `check_failed` for anything else:
  `Dependency cache trust gate: This pool shares a persistent dependency cache with the repository's trusted jobs,
  and this job is not trusted (<reason>), so the runner ends it before its first step, whatever the steps' conditions
  are. Run untrusted triggers on a pool with cache_tier = "untrusted" or without dep_cache.`
- **How the hook controls the job.** The runner is two processes: `Runner.Listener` takes one job from GitHub and
  starts `Runner.Worker` for it, and the Worker runs the hook and then the job's steps. The hook runs as the same
  user, and nothing of the job has run yet that could interfere.
  1. Before it does anything else, it walks up from its parent to the Listener and stops the Worker, and anything
     between the Worker and itself, with `SIGSTOP`. It leaves this out only when the settings file says that there is
     no gate: no mount point, the untrusted tier, or `untrusted = "allow"`.
  2. The gate decides. When the job passes, the hook runs ADR-006's `slot-trust.sh`, which deletes a key that no step
     may read, and then lets the Worker go on with `SIGCONT`. Nothing that goes wrong with that script refuses the job.
  3. When it does not, the hook writes the reason to the Worker's stderr, sends `SIGKILL`, which ends a stopped
     process too, and returns only when these processes are dead.

  Steps 1 and 3 use only what bash does itself. When memory or PIDs have run out, no process can be started, and bash
  ends a script at the first fork that fails; that must not keep the hook from refusing.
  - **The guarantee:** from the moment the hook has stopped the Worker, no step, no `pre:` or `post:` script and no
    container of the job runs unless the gate has let the job pass, whatever their conditions are and however the hook
    ends. This does not depend on how the runner treats a failed hook or a condition. It says nothing about a runner
    that never gets as far as running the hook (Gaps).
  - **When the names are not the expected ones:** without a `Runner.Listener` above it, the hook stops and kills the
    topmost `Runner.Worker` above it and everything below that, and whatever started the Worker stays. Without either,
    it does so with every ancestor but PID 1, which in the runner images is `run.sh`, so the container ends; GitHub
    then only sees the runner disappear.
  - **When the hook dies before it has let the Worker go on,** the Worker stays stopped. The likely cause is the
    kernel's OOM killer: the runner gives the processes it starts an `oom_score_adj` of 500, but not the Worker
    ([`ProcessInvoker.cs`](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Sdk/ProcessInvoker.cs#L569-L590)),
    so the hook goes first, and no trap runs on `SIGKILL`. The job then looks busy until someone cancels it or GitHub
    cancels it at its `timeout-minutes`. The Listener passes the cancellation on, gets no reaction, and after the
    cancellation timeout, at least 45 seconds, kills the Worker with `SIGKILL`
    ([`JobDispatcher.cs`](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Listener/JobDispatcher.cs#L621-L697)).
    A stopped process never runs again that way, so no step does. A job that hangs is the price: the other outcome is
    an untrusted job on the trusted cache.
  - **While the gate decides and `slot-trust.sh` runs,** for well under a second as a rule, the Worker handles nothing,
    a cancellation included. It handles one after the hook has let it go on, or the Listener kills it as above. It
    also does not read the hook's output, so the hook prints nothing in that time: a full pipe would block it.
  - **What GitHub shows:** the Listener stays alive, sees the Worker exit with a status that is no job result, and
    completes the job as failed within seconds, with what the Worker wrote to stderr as an annotation of the job
    ([`JobDispatcher.cs`](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Listener/JobDispatcher.cs#L545-L592)).
    The hook writes the reason there before the kill, so the annotation reads `Dependency cache trust gate: This pool
    shares ...`. The Worker's own record of the job, its "Set up runner" log and the hook's `::error` line included,
    is lost.
  - **What GARM sees:** a runner that finished one failed job. The Listener exits after its one job, the container
    stops, and GARM removes the instance.
- **`untrusted = "allow"`** turns the gate off for a provider entry. Untrusted jobs then run on the trusted tier and
  can write what later trusted jobs use, which is ADR-003's accepted risk. The create log line records the mode.
- **Untrusted-tier pools are not gated**: running untrusted triggers is what they are for. Their volumes are
  separate and rotate faster, and pip and uv cannot be enabled on them (Configuration). A trusted job routed to an
  untrusted-tier pool runs and uses whatever untrusted jobs left there; whether to warn about or stop that is open
  question 8.
- **Dependency-update bots are untrusted by default**, as in ADR-006: their pull requests bring in third-party
  code, often before anyone reviews it. Their CI has to run on an untrusted-tier pool or a pool without
  `dep_cache`; on a trusted-tier pool it fails at the gate. The same holds for a push the bot makes itself, such
  as a merge it performs (the actor is the bot), while a merge by a person is trusted. An operator who trusts a
  bot removes it from `untrusted_actors`.
- **Routing is the workflow's.** GARM picks a pool by the job's `runs-on` labels. A workflow that accepts fork or
  bot pull requests picks the tier with an expression, for example, with labels of the operator's choosing:

  ```yaml
  runs-on: >-
    ${{
      contains(fromJSON('["push", "schedule", "workflow_dispatch", "merge_group", "pull_request"]'), github.event_name)
      && (github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository)
      && !contains(fromJSON('["dependabot[bot]", "renovate[bot]"]'), github.actor)
      && !contains(fromJSON('["dependabot[bot]", "renovate[bot]"]'), github.triggering_actor)
      && 'deps-trusted' || 'deps-untrusted'
    }}
  ```

  The predicate mirrors the gate: the default `trusted_events`, the fork test, and both default `untrusted_actors`
  checked against the actor and the triggering actor, so a rerun by someone else routes the way the gate decides.
  A workflow keeps the two lists in step with `[dep_cache]` when the operator changes them. A workflow that does
  not do this keeps working for trusted triggers and fails for untrusted ones, visibly,
  instead of sharing the trusted cache with them.
- **Gaps.** The gate covers job code that starts after it. It does not cover:
  - a runner that fails before the hook has stopped the Worker. The runner prepares the hook like any step: it checks
    that the script exists, writes the event payload and starts bash
    ([`JobHookProvider.cs`](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Worker/JobHookProvider.cs#L41-L92)).
    When that fails, for example on a full disk, or when something kills bash in its first milliseconds, the hook's
    step fails and the runner goes on to the `if: always()` steps and `pre:` scripts, with the volume mounted. No code
    in the hook can help there. The job cannot bring this about itself, because none of it has run yet, but another
    job on the same host can fill the disk or use up the memory. Putting a pool that takes untrusted jobs without the
    gate (an untrusted-tier pool, a pool with `untrusted = "allow"`, or one without `dep_cache`) on the host of a
    trusted-tier `dep_cache` pool is therefore a trade-off: a job in the other pool can cause the resource shortage in
    which the gate cannot hold. Separate them where that risk matters;
  - code an image runs before the hook. A runner container hook (`ACTIONS_RUNNER_CONTAINER_HOOKS`) is not such
    code: the runner calls it when it starts the job's containers, a step that comes after the job-started hook
    ([`JobExtension.cs`](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Worker/JobExtension.cs#L315-L332));
  - an image without the hook. The capability label blocks this: an image without `garm.docker/dep-cache=1` gets
    no volume, and neither does a runner whose `ACTIONS_RUNNER_HOOK_JOB_STARTED`, from the pool's `extra_env` or else
    from the image, is not the stock dispatcher's path. The runner also sets the variables in its `.env` file, over
    the container's, and the provider cannot see that file: the entrypoint refuses to start a runner with a dependency
    cache whose `.env` sets the hook or, like UTF-16 text, holds a NUL byte. A derived image that keeps the label and
    the path but removes or replaces the files behind them, or the entrypoint, is beyond what either can check; the
    documentation says the label promises all of them. A missing `dep-cache.sh` under the stock dispatcher refuses the job;
  - untrusted code inside a trusted job: a dependency a collaborator merges, or a third-party action. That is the
    same-repository boundary;
  - `untrusted = "allow"`, and a pool an operator labels with the wrong tier.
- **Retiring a touched cache is not part of this decision.** The gate stops untrusted jobs; it does not empty a
  cache that one may have written through a gap or under `allow`. That is follow-up work (taint-and-retire, under
  Open questions).

### Workflow inputs, and the platform limit behind them

These are requirements on every workflow that runs on a pool with `dep_cache`:

| Action | Required | If missed | Gate case |
|---|---|---|---|
| `actions/setup-go` | `cache: false` | expected: a partial extraction fails over read-only module directories, is treated as a miss (fact 2), and the post step uploads the whole persistent cache (fact 4); the restore costs its download | yes |
| `actions/setup-node` | `package-manager-cache: false` when `packageManager` names npm, and no `cache: npm` | restores into `~/.npm`, through the shared symlink or replacing it; uploads on a miss | yes |
| `actions/setup-python` | no `cache: pip` | restores into `PIP_CACHE_DIR` on the volume; uploads on a miss | yes |
| `astral-sh/setup-uv` | v7 or later; no `enable-cache: true`; no `cache-local-path` pointing into the volume with caching on. On v6 and earlier: `cache-local-path: <path>/uv` with caching off | v7+ with `enable-cache: true`: harmless to the volume (it uses a job-local directory), but the job is uncached. v6 and earlier with default inputs: uv silently uses `$HOME/.cache/uv`, uncached. `cache-local-path` into the volume with caching on and `prune-cache: true` (the default from v4 through v8.3.2): `uv cache prune --ci --force` on the shared cache | yes |
| `actions/cache` | no step whose `path` is inside the volume or names `GOMODCACHE`, `GOCACHE`, `PIP_CACHE_DIR`, `~/.npm` or uv's cache | same as a setup action's cache | no |
| `uv cache prune --ci` as a last step | leave it out on a pool with the `uv` tool | uv's documentation recommends it for CI, for caches that are uploaded; on the volume it removes the downloaded wheels every later job would have reused | yes |
| any step | no `go clean -modcache`, `go clean -cache`, `uv cache clean`, `uv cache prune`, `pip cache purge`, `npm cache verify` (`npm cache clean --force` only removes the job's symlink and is safe) | empties the cache under concurrent jobs of the repository; Go builds running at that moment can fail | yes (`go clean -modcache`) |
| `go test` of anything outside the module | `-count=1` | `GOCACHE` keeps test results too, and Go does not see external services, so the test can pass as `(cached)` without running | no |

- **The limit.** A `setup-*` action cannot tell that its cache directory is already persistent. The runner sets
  the cache variables after the job's environment (fact 1), so the provider cannot redirect or switch off one
  action's cache; the one variable that could switch caching off, `ACTIONS_CACHE_MODE`, switches off every cache
  step of the job (Alternatives).
- **Detection.** The provider cannot see that a workflow broke a requirement: a hook sees no step inputs, and the
  runner deletes step logs after uploading them (fact 11), so neither a job-started check nor a scan at
  `DeleteInstance` has anything to read. What is observable is the result: a duplicated setup-* cache appears in
  the repository's GitHub cache list (keys starting `setup-go-`, `node-cache-`, `setup-python-`, `setup-uv-`).
  - **Who runs it.** The operator, with `gh cache list --repo <owner>/<repo>` and a token that has `actions:read`.
    The provider holds no GitHub credential and does not run it. The documentation gives the check, and the
    create log line carries a pointer to it.
  - **False positives.** Jobs of the same repository on other pools, or on GitHub-hosted runners, legitimately
    write the same key prefixes.
  - **Telling them apart for `setup-go`.** Its key embeds `${ImageOS}-` on Linux
    ([`cache-restore.ts`](https://github.com/actions/setup-go/blob/v7.1.0/src/cache-restore.ts#L33-L35)).
    GitHub-hosted images set `ImageOS`; this project's images do not, so keys written from them contain
    `-undefined-`, which identifies a self-hosted writer.
  - uv, the one case that could damage the shared cache through normal inputs, is neutralised by the system-file
    layout on `setup-uv` v7 and later.
- **Pros of living with it.** A few inputs in the workflows that opt in; every other job and every other cache step
  keeps GitHub's cache; nothing is patched.
- **Cons.** A workflow that misses an input still passes, but wastes the download and may upload a large archive
  that counts against the repository's 10 GB of GitHub cache.
- **What would remove it.** Either `setup-*` actions skipping their own cache when told the runner provides one,
  for example through a documented variable a self-hosted runner can set, or an officially supported way for a
  self-hosted runner to name its own cache service, which would also remove option (b)'s binary patch.

### Rotation and reclaim (ADR-007)

The epoch moves every `rotate_days` on the trusted tier (default 30, minimum 7) and every `untrusted_rotate_days`
on the untrusted tier (default 7, minimum 7, never off). New creates compute the new epoch and get a new, empty
volume; the previous one is no longer selected and becomes **superseded**. ADR-007 then reclaims it.

Rotation is an absolute time-to-live: a volume is replaced when its period ends, however often it is used, so it
bounds how long anything planted in it can live. GitHub's eviction of entries unused for 7 days and CircleCI's
15-day retention (What others do) are storage-cost controls that a cache in steady use never meets. The untrusted
tier's shorter period bounds what one untrusted job can leave for the next ones to a week. A size-triggered early
epoch, as Namespace resets an oversized generation, is added only if measurement shows a period's growth matters;
it needs a size measurement that rotation avoids (Alternatives).


- **Ownership and the helper:** `cache-kind=deps` joins `toolcache`, `pnpm` and `externals` in the round's
  ownership check and in `BuildVolumeWipeContainer`'s kind switch. The helper already runs as `0:0` (fact 13),
  which it needs: Go's module directories are read-only, and the helper must not depend on the image's `USER`.
- **Protection records carry tuples, not salts.** Each record gains, when `[dep_cache].enabled` is true, one tuple
  per tier, `(dep_generation, tier, effective rotation)`. The set keeps these tuples whole. Unlike the flat
  generation set (fact 13), a tuple cannot be assembled from two entries: a `deps` volume is protected only when
  its `dep-generation`, `cache-tier` and `dep-rotate` are one record's tuple, its `os-release` is in the set's OS
  keys or that record has a runner image of unknown OS (ADR-007), and its `dep-epoch` equals the epoch the round
  computes for its `repo-url-digest` and rotation at the round's daemon time, or the one after it (Clock steps).
  The pool scope adds nothing to the tuple: a pool-scoped volume is protected like the others and becomes
  superseded at its epoch's end. A repository served by entries with different rotations has one volume per
  rotation, each protected by its own tuple. The tuple is per provider entry, not per pool: removing `dep_cache`
  from a repository's pools leaves the current volume protected until its epoch ends, and with `rotate_days = 0` it
  never ends, so only turning the ceiling off or raising `generation` releases it. Turning `[dep_cache]` off in
  every provider entry removes the tuples and supersedes every `deps` volume at once.
- **Old releases.** A round from a release without this ADR does not consider the `deps` kind, and its helper
  refuses it (fact 13); mixed versions on one host never wipe a `deps` volume early.
- **Grace and in-flight creates:** a create that computed the old epoch just before the boundary pins it within
  `inflightCreateGrace` or fails closed (fact 13); ADR-007's grace starts at the first `volume-superseded` record
  and is at least `inflightCreateGrace` plus 5 minutes, so no special case is needed. A job that outlives the grace
  keeps its volume referenced, and the wipe refuses a referenced volume.
- **The wipe:** ADR-007's move-then-delete helper moves the tool directories into `.garm-trash` and deletes it.
  Every partial state is valid: each tool directory is whole or absent, and every tool rebuilds a missing cache.
  Moby's copy-up into the emptied shell (fact 10) copies nothing, because the image's `/opt/dep-cache` is empty.
- **Shells and records:** per repository, OS release, tier and rotation, each period leaves one empty shell of a few
  kilobytes and two or three record volumes. At the default 30 days that is about 12 shells and 25 to 37 records a
  year; at 7 days, the untrusted tier's default, about 52 shells and 104 to 156 records. Ten repository and OS pairs
  on the trusted tier at 30 days add about 370 to 490 small volumes a year, and each of them that also has an
  untrusted-tier pool adds about 160 to 210 more. ADR-007 lists them in the round's log with the operator command that
  removes them, and the minimum keeps that list from growing faster.
- **Pressure:** a current `deps` volume is a current cache. Under ADR-007's open question on evicting current
  caches, its recommendation would reclaim it under hard pressure like the others.

The disk bound is, per active repository, OS release, tier and rotation, what its jobs download and build in one
period, plus `GOCACHE`'s own trimming, plus a superseded volume while it is in grace or referenced. That bound holds
only while rounds can wipe. While the protection set is not OK (fact 13), nothing is wiped and each period leaves one
more full volume per active repository, OS release, tier and rotation; the epoch in the name keeps those stale volumes
out of use, but not off the disk. The round therefore logs a WARN when it finds superseded `deps` volumes it has not
emptied:

- it counts only volumes past their grace, so a generation change that coincides with an epoch rollover, which
  briefly supersedes two volumes of one repository, does not warn;
- it warns when a repository, OS release, tier, generation and rotation key has more than one such volume, or any
  older than two periods;
- it logs one line per round, not one per key: the number of affected keys, the total, the worst example (its
  volume name and oldest epoch), and the protection status that is holding the wipes back;
- with `rotate_days = 0` there are no periods: the line reports only the count of superseded, unemptied volumes,
  and is expected when `mode` is not `act`.

### Configuration

```toml
[dep_cache]
enabled = false                   # ceiling; no volume unless true
allowed_tools = ["go"]            # what a pool may enable: "go", "pip", "uv", "npm"
path = "/opt/dep-cache"
generation = "1"                  # up to 32 characters, [cache].generation's character set
rotate_days = 30                  # trusted tier: 7-365; 0 turns rotation off and must be explicit
untrusted_rotate_days = 7         # untrusted tier: 7-365; never off
scope = "repository"              # or "pool": one volume per pool of a repository
allow_org_shared = false          # organization and enterprise pools; also needs [cache].allow_org_shared
untrusted = "fail"                # trusted tier: "fail" stops untrusted triggers before checkout; "allow"
trusted_events = ["push", "schedule", "workflow_dispatch", "merge_group", "pull_request"]
untrusted_actors = ["dependabot[bot]", "renovate[bot]"]
```

The loader rejects:

- a `generation` longer than 32 characters or outside `cacheSegmentPattern` (`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`,
  `internal/config/cache.go`). `[cache].generation` has no length limit today; this one needs one because of the
  name length. The longest name is `garm-cache-deps-` (16) + repokey (40-character slug, `-`, 32 hex: 73) + `-` and
  an OS key (up to 64) + `-` and the generation + `-r` and up to 3 digits + `-e` and up to 5 digits + `-p` and a
  pool key (10) + the tier suffix `-u` (2) + ADR-003's reconcile suffix `-x` and 8 hex (10): 189 bytes plus the
  generation, so 221 at 32 characters, under the 255-byte file-name limit that the local volume driver's
  directory names are bound by.
- `enabled = true` with `[cache].enabled = false`. The dependency cache uses ADR-003's eligibility, discovery and
  revalidation, and a provider entry with caches off must mean "nothing of this repository persists", which is
  what an operator relies on for untrusted pools (Security).
- `enabled = true` with rotation on (`rotate_days` not `0`) unless `[host_gc].mode = "act"`. Rejecting is chosen
  over running without rotation, which would leave growth unbounded and planted entries permanent while the
  operator believes they rotate, and over rotating without wipes, which would strand a full volume every period
  under `log`. An operator who wants no rotation says so with `rotate_days = 0`, and the cache then grows until
  pruned, as ADR-003's caches do.
- `rotate_days` outside `0` or `7`-`365`, and `untrusted_rotate_days` outside `7`-`365`. Under 7 days the shells
  and records above grow faster than an operator reviews them, and the cache is cold too often to pay for itself.
  The untrusted tier cannot turn rotation off, because its period is the only bound on what an untrusted job
  leaves for the next ones.
- `allow_org_shared = true` with `[cache].allow_org_shared = false`, which could never take effect.
- `untrusted` other than `"fail"` or `"allow"`; `scope` other than `"repository"` or `"pool"`.
- `trusted_events` and `untrusted_actors` that break ADR-006's rules for its lists of the same names (at most 32
  entries, GitHub logins optionally with `[bot]`, and events from an allowlist: the ones that need write access to
  trigger, plus `schedule`). This list may also name `pull_request`, `pull_request_review` and
  `pull_request_review_comment`, which `[dind_cache]` refuses, because this gate compares the pull request's head
  repository with the job's own (Trust gate, Amendments). The lists are separate from `[dind_cache]`'s because
  their defaults differ: this one trusts same-repository pull requests.
- `allowed_tools` names outside `go`, `pip`, `uv` and `npm`.
- a `path` equal to, inside, or containing `toolcache_path` or `pnpm_store_path`, or `/` or the runner's work or
  home directory, with the same rules as `toolcache_path` otherwise.

Pool `extra_specs` gains `"dep_cache": ["go"]`, a set of tool names, and `"cache_tier": "trusted"` or `"untrusted"`,
which also keys the toolcache and the pnpm store ([Trust tiers](#trust-tiers-and-the-amendment-to-adr-003)) and
defaults to `trusted`. `ValidatePoolInfo` rejects:

- `dep_cache` when `[dep_cache].enabled` is false or a name is not in `allowed_tools`;
- `pip` or `uv` in `dep_cache` on an untrusted-tier pool (Decision);
- `dep_cache` on an untrusted-tier pool unless `[host_gc].mode = "act"`, since that tier always rotates;
- `dep_cache` next to an `extra_env` that sets `ACTIONS_RUNNER_HOOK_JOB_STARTED` to anything but the stock
  dispatcher, which holds the trust gate;
- a `cache_tier` other than `trusted` or `untrusted`.

Its message for a trusted-tier `dep_cache` pool, and the documentation, say that untrusted triggers fail there
unless the provider entry sets `untrusted = "allow"`, and how to route them (Trust gate). The URL's scope
(repository or organization), the image label, the image's own job-started hook, and
whether rounds can run at all (ADR-007's `no_reaper` case: no reaping init, so no wipes) are known only at create
time, so an ineligible create falls back to no volume with an INFO line and never fails, as ADR-006's opt-ins do.
A create with rotation on where rounds cannot run is ineligible with reason `host_gc_unavailable`.

### Observability

One field set on the existing create log line: `dep_cache=mounted|off|ineligible`, the reason when ineligible
(`scope`, `no_pool_id`, `image_label`, `job_started_hook`, `ceiling`, `host_gc_unavailable`), the tools, the tier, the gate mode (`fail`, `allow`, or
`none` on the untrusted tier), the rotation and epoch, and the volume name at DEBUG. A job the gate ends fails within
seconds, with the gate's reason as an annotation of the job, and has no step logs; the provider sees only an instance
that ran no step. `deps` volumes are listed with `docker volume ls --filter
label=garm.docker/cache-kind=deps`. ADR-007's round counts them with the other cache kinds. A redirect by the
pre-check shows one warning annotation in the job, from the dispatcher's fixed template, that names the tools and both
remedies. A pre-check timeout shows the fixed line `Dependency cache: pre-check timed out; tools run on the volume
unchecked` in the job log; a gate timeout refuses the job with the reason `check_failed`.

## Security

- **Forks and untrusted triggers lose GitHub's ref scoping. This is the regression; the tier and the gate are the
  controls.** GitHub keeps a pull request's writes on its merge ref and gives untrusted default-branch triggers a
  read-only token (fact 3). One directory mounted read-write into concurrent jobs cannot do either: the provider
  does not know the job's ref when it mounts, and ADR-006's trusted-ref attestation needs an exclusive lease that
  a shared cache does not have. So, as GitLab and Buildkite advise (What others do), what untrusted jobs write is
  kept from what trusted jobs read:
  - untrusted triggers run on untrusted-tier pools, whose toolcache, pnpm store and dependency cache no
    trusted-tier pool mounts (Trust tiers), or on a pool without persistent caches;
  - on a trusted-tier `dep_cache` pool the trust gate fails fork pull requests, `pull_request_target`,
    `issue_comment`, `workflow_run` and every other unlisted trigger, and jobs of untrusted actors, before checkout,
    and fails closed when it cannot decide (Trust gate). A misrouted untrusted job therefore fails visibly instead
    of writing the trusted cache;
  - a provider entry with `[cache].enabled = false` still means nothing of a repository persists, and remains the
    simplest choice for a host that runs only untrusted work.
- **Dependency-update bots** are untrusted by default (Trust gate). Their pull requests bring in new third-party
  code, often before review, and an automerging bot can push it to the default branch itself, so their jobs
  belong on the untrusted tier. This costs their CI the trusted tier's warm cache, which is the point.
- **Same-repository boundary, per tool.** Any job of the repository on an opted-in pool can write the volume, and
  later jobs use what it wrote:
  - **Go.** A planted `GOCACHE` entry becomes part of a later build's binary, and a changed module tree is not
    noticed until `go mod verify`. Both are the same class as replacing the compiler in the shared toolcache, which
    a job can already do (fact 9).
  - **pip.** A planted built wheel with a forged `origin.json` is installed even under `--require-hashes` (fact 9,
    read in pip 26.3's source: the hash in `origin.json` is compared, the wheel is not), and a planted HTTP cache
    entry is served for any download that is not hash-checked. pip's cache gives a hostile job a direct path into
    later jobs' environments, which is why pip defaults to (e) and is never shared on the untrusted tier.
  - **uv.** Its cache holds unpacked downloaded and built distributions. uv compares the hash it recorded when it
    downloaded the archive with the one in `uv.lock`, and does not hash the unpacked files again, so a changed file in
    the cache is installed into later jobs (tested, [uv, npm and pip](#uv-npm-and-pip)). It is therefore on the
    trusted tier only, for good and not until a check.
  - **npm.** Shared tarballs are verified on read against the lockfile's integrity (fact 9), so a planted tarball is
    not used for a locked dependency. `_npx`, which `npx` runs unchecked, and `_tuf`, which decides what signatures
    verify, stay job-local by the layout above; sharing the whole `npm_config_cache` would have shared both.
- **Rotation is defense in depth, not a boundary.** It is an absolute time-to-live: it bounds how long a planted
  entry survives to one period, 30 days on the trusted tier and 7 on the untrusted tier by default, however often
  the cache is used. Raising `generation` empties every repository at once after an incident.
- **Cross-repository isolation** is structural, as for the toolcache: the key, the labels and the revalidation
  carry the repository. Organization and enterprise pools share across repositories only with two switches,
  `[cache].allow_org_shared` and `[dep_cache].allow_org_shared`.
- **The pre-check's directory checks guard against accidental structural damage; they are not a security
  boundary.** A concurrent job of the same repository and tier can swap a directory right after the check passes,
  which the same-repository trust boundary already allows. The trust gate is a control on which jobs run, with the
  gaps listed under Trust gate.
- **Root never acts inside the volume.** The entrypoint changes only the mount root and writes `/etc/uv/uv.toml` in
  the container layer, so a planted symlink or file in the volume cannot steer a root operation. The wipe helper
  runs as root but with no network, a fixed script and only the target volume (ADR-007).
- **No new input from a workflow** reaches mounts or environment names. `extra_specs.dep_cache` selects among
  operator-allowed tools only, and `extra_specs.cache_tier` between two fixed tiers. The gate reads the event
  payload the runner wrote before the job, and its output reaches the log only through a fixed template.
- **Jobs with the host's Docker socket or a privileged DinD sidecar** can mount any volume as root, so on such pools
  this feature adds nothing an attacker lacks, and the tiers separate nothing.
- **Option (e)** adds no writable shared state: jobs only read from the proxy. Its risk is the proxy itself, which
  every repository on the host trusts for unhashed pip installs, and leaking private packages if it is given
  registry credentials; the documentation restricts it to public upstreams.
- **Option (b)** would put a patched runner binary in every image and a service holding every repository's cache,
  and its cross-repository isolation would rest on verifying the job token, which the provider cannot check (Not
  verified).

## Consequences

- Opted-in Go jobs stop downloading and extracting their module and build caches. Once uv is
  added, uv jobs on the trusted tier reuse downloads, unpacked packages and built wheels; installing into a virtual
  environment still copies from the cache, across mounts, as the pnpm store does (ext4 copies; reflink hosts are
  expected to clone).
- Workflows on opted-in pools follow the input table above, and workflows that accept fork or bot pull requests
  route them to an untrusted-tier pool (Trust gate); otherwise the gate ends those jobs.
- Dependency-update bots' pull requests, and pushes the bots make themselves, fail on trusted-tier `dep_cache`
  pools by default and need an untrusted-tier pool or a pool without the cache.
- pip and npm get no volume; a package proxy (e) saves their downloads ([uv, npm and pip](#uv-npm-and-pip)).
- ADR-003 gains a dated amendment: the toolcache and the pnpm store are keyed by tier. Existing volumes are the
  trusted tier's and keep their names; an untrusted-tier pool starts its own caches cold.
- Container jobs (`container:`) get neither the volume nor the provider's variables (fact 11) and run uncached, as
  today. After a redirect they do get the pre-check's `$GITHUB_ENV` values, which point at runner-side paths under
  `$RUNNER_TEMP`; the tool creates that directory inside the job container, which is harmless.
- One more cache volume per repository, OS release, tier and rotation, emptied and replaced every period,
  leaving one shell and a few records per period. A repository with an untrusted-tier pool also gets an untrusted
  toolcache and pnpm store.
- The runner images gain a directory, a label, an entrypoint step and a fixed job-started pre-check. A
  derived image built `FROM` them inherits all of them.
- Same-repository state crosses jobs of one tier in more places, behind two explicit opt-ins, a fail-closed gate
  on the trusted tier, and a loader rule that ties rotation to ADR-007's act mode, which came with ADR-007's
  phase 2 (#111).
- The images' policy stands: toolchains come from `setup-*` through the persistent toolcache.

## Rollout

0. **Measure first.** For each affected repository, per step: bytes and seconds of `setup-go`'s restore; for
   `setup-uv`, version resolution, toolcache hit and any Python download; for the `pip install`, download versus
   source builds versus install time (`pip install --report` or `-v`); for npm, `npm ci` with a cold and a warm
   `~/.npm`. Also measure `UV_LINK_MODE=clone` against `copy` on a reflink host. The maintainer decides per tool:
   (e), (a), or nothing; for pip, (a) only on the trusted tier and only if builds dominate. For uv, npm and pip this was
   done with public samples on 2026-12-25 ([uv, npm and pip](#uv-npm-and-pip)); the `setup-uv` and `setup-go` steps
   were not measured there.
1. Implement Go behind the ceiling, default off, after ADR-007's phase 2 (#111) has shipped `act`, with unit tests and
   live tests on a development daemon, not a production host. Release the runner images with the directory, the label,
   the entrypoint step and the check, including the trust gate, in the same or an earlier release. The tier for the
   toolcache and the pnpm store ships in the same release. uv follows as a separate change with its own gate ([Live
   gate for uv](#live-gate-for-uv)). The pip and npm cases below apply only if one of them is added later.
2. The implementation PR must pass these live-gate cases, each with its expected outcome:
   - **Trust gate, untrusted triggers.** On a trusted-tier `dep_cache` pool, with the default `untrusted = "fail"`:
     a pull request from a fork, and a `pull_request_target` job, each fail within a minute with the gate's text as
     the job's annotation (reasons `fork` and `event`). The workflow has an `if: always()` step that writes a file to
     `/opt/dep-cache`, an action with a `pre:` script that does the same, and `actions/checkout`: none of them runs,
     and the volume's contents are unchanged. The runner's container stops and GARM removes the instance. With
     `job_hooks = "off"` the gate still ends them. The same workflow on a `push` runs all of its steps.
   - **Trust gate, trusted triggers.** A pull request from a branch of the same repository, a `push` and a
     `workflow_dispatch` pass the gate and run on the volume.
   - **Trust gate, bots.** A Dependabot pull request fails on the trusted-tier pool (reason `actor`) and passes on
     an untrusted-tier pool; with `dependabot[bot]` removed from `untrusted_actors` it passes on the trusted tier.
   - **Trust gate, failing closed.** A missing event payload, a gate held past its timeout, and an image whose
     `dep-cache.sh` was removed while the label stays each end the job with reason `payload` or `check_failed`. A
     first line that names a reason outside the fixed set produces `check_failed`. With `untrusted = "allow"` a
     fork pull request runs on the trusted tier, and the create line shows `allow`.
   - **Trust gate, the hook dies.** `SIGKILL` to the hook while the gate decides leaves the Worker stopped and the job
     in progress. Cancelling the job ends it as cancelled within the cancellation timeout, no `if: always()` step and
     no `pre:` script runs, and the volume's contents are unchanged. A job the gate lets pass afterwards shows that a
     Worker that was stopped and continued runs its steps and uploads its logs as usual.
   - **Tiers.** An untrusted-tier pool of a repository gets its own `deps` volume, named with `-u` and labelled
     `cache-tier=untrusted`, and its own toolcache and pnpm volumes; a trusted-tier pool of the same repository
     keeps the existing toolcache and pnpm volumes unchanged and never mounts an untrusted one, including when an
     untrusted volume is created first. The untrusted tier's epoch moves at `untrusted_rotate_days`.
   - **Basic reuse.** A Go repository with `cache: false`: job B (`needs: A`) builds with no module download and
     with build-cache hits, and `go env GOMODCACHE` is under the mount.
   - **Concurrency.** Two Go jobs of one repository at once on one volume both pass, and `go mod verify` passes
     afterwards. A `go clean -modcache` in one job while another builds: record what the second job does, and
     document it as a requirement violation.
   - **`setup-go` with `cache: true`** on a warm volume: record the restore's log (expected: a failed or partial
     extraction treated as a miss) and whether the post step uploads; the job still passes; the documented cost
     matches.
   - **`setup-uv` with `enable-cache: true`**, on v10 and on a pinned v8 with its default `prune-cache: true`:
     `UV_CACHE_DIR` points into `$HOME`, the post step's prune and upload touch only that directory, and the
     volume's `uv` directory is unchanged. Without it, uv's cache is the volume's. Each case checks `uv cache dir`
     in a step after `setup-uv`, not before.
   - **`setup-uv` pinned at v6:** with default inputs, `uv cache dir` after it is `$HOME/.cache/uv` and the job
     passes uncached; with `cache-local-path: <path>/uv` and caching off, it is the volume's.
   - **Another system file:** an image with `/etc/xdg/uv/uv.toml` gets no `/etc/uv/uv.toml`, the entrypoint logs
     uv as ineligible with the path, the other tools still mount, and uv uses a job-local cache. An image with its
     own `/etc/uv/uv.toml` keeps it unchanged, with the refusal logged.
   - **`setup-python` with `cache: pip`** and **`setup-node` with `cache: npm`**: record restore and upload
     behaviour, and confirm the volume is still usable by the next job.
   - **pnpm unaffected:** pnpm 10 and pnpm 11 on a pool with the `npm` tool keep using the pnpm store and its
     `cache-dir`, and write nothing under `~/.npm`.
   - **npm layout:** `npm ci` twice fetches no tarball the second time; `npx <package>` leaves `_npx` in the job's
     home, not in the volume; `_tuf` is not in the volume.
   - **pip and uv:** a uv job and a pip job of one repository at once both pass, and the second run of each
     downloads nothing it already has.
   - **Planted damage:** a job replaces `go/mod` with a symlink, `pip` with a file, and `uv` with a directory owned by
     another uid. The next job shows one warning annotation from the fixed template naming `go pip uv`, runs those
     tools on job-local directories (`go env GOMODCACHE`, `pip cache dir` and `uv cache dir` in a later step point
     under `$RUNNER_TEMP`), and passes; the entrypoint log shows no root operation inside the volume; with
     `job_hooks = "off"` the redirect still happens. A pre-check held past its timeout leaves the job on the volume,
     unredirected, and the job's log shows `Dependency cache: pre-check timed out; tools run on the volume unchecked`,
     whether the gate is on or off. A pre-check that prints an extra line, or a tool
     name outside the fixed set, produces no annotation. A drop-in under `job-started.d` sees no `GITHUB_ENV` or
     `GITHUB_PATH`.
   - **Eligibility:** a pool without `dep_cache`, an organization pool without either `allow_org_shared`, a runner
     image without the label, and a host without a reaping init (with rotation on) all get no volume and no variables,
     with the reason in the create line.
   - **Validation:** `ValidatePoolInfo` rejects `dep_cache` with the ceiling off, a tool outside `allowed_tools`,
     `pip` on an untrusted-tier pool, and `cache_tier = "public"`; the loader rejects `enabled = true` with
     `[cache].enabled = false`, with `mode = "log"` and rotation on, with `rotate_days = 3`, with
     `untrusted_rotate_days = 0`, with a 33-character `generation`, with `path` inside `toolcache_path`, and with
     `pull_request_target` in `trusted_events`; it accepts `mode = "log"` with `rotate_days = 0`.
   - **Overrides:** an `extra_env` entry naming `GOMODCACHE` is overridden by the provider's value.
   - **Keys:** two OS releases of one repository get two volumes; two provider entries serving one repository with
     `rotate_days` 7 and 30 get two volumes, and a round with both entries' records protects both current ones;
     with `scope = "pool"` two pools of one repository get two volumes with `pool-key` labels.
   - **Rotation:** with a test hook that shortens the period, the next create gets a new epoch's volume, and
     ADR-007's round wipes the old one after the grace, including Go's read-only module directories, with a runner
     image whose `USER` is not root. A wipe while a runner still references the old volume aborts and removes its
     tombstone. A job that runs past the grace on the old epoch's volume is not disturbed. A volume created for the
     next epoch (by stepping the test daemon's clock) is protected, not wiped.
   - **Wipes held back:** with a stale protection record, two test periods leave two superseded full volumes, the
     round wipes neither, and it logs the WARN with the count, the oldest epoch and the protection status.
   - **Container job:** a job with `container:` on an opted-in pool passes, with no mount and none of the
     provider's variables; after a planted redirect, the redirected variables point at a directory that the tool
     creates inside the job container.
   - **Epoch boundary:** a create whose claim network is made just before the boundary and whose runner is held
     until after it either pins the old epoch's volume within `inflightCreateGrace` or fails closed on the window
     check, and the round does not wipe a volume it pinned.
   - **Turning off:** turning `[dep_cache]` off supersedes every `deps` volume, and the round wipes them.
   - **Counts:** after three test periods, the round's log reports the shells and records this ADR predicts.
3. Release in a minor version with matching updates to ADR-002, ADR-003 (the tier amendment), ADR-005, ADR-007,
   [`config-reference.md`](../config-reference.md), [`how-it-works.md`](../how-it-works.md), the runner images'
   README, and [`hosts.md`](../hosts.md) for option (e), including the workflow input table, the `runs-on`
   routing for fork and bot pull requests, and the `gh cache list` check.
4. Enable for one Go repository, compare with the phase 0 numbers, then decide on others.

Rollback has two levels:

- **Remove `dep_cache` from a repository's pools.** New creates of those pools mount nothing at once. The
  provider entry's protection record still carries its tuple, so the repository's current volume stays protected
  and full until its epoch ends, then is superseded and wiped like any other. With `rotate_days = 0` the epoch
  never ends: only turning the ceiling off or raising `[dep_cache].generation` releases the volume.
- **Turn the ceiling off** (`[dep_cache].enabled = false`) in every provider entry on the host. The records lose
  their tuples, the next round sees every `deps` volume as superseded, and, since the ceiling required
  `mode = "act"` while rotation was on, it empties them after the grace.

With `rotate_days = 0` and `mode` not `act`, the volumes stay until an operator prunes them. An untrusted-tier
toolcache or pnpm store whose pools are gone stays protected while its salt is current, as any ADR-003 cache does;
the operator removes it, or a raised `[cache].generation` or `pnpm_major` supersedes it.

## Open questions

1. **Key every same-repository cache by pool?** *Resolved 2026-12-10:* no. The caches are keyed by repository,
   OS release and trust tier, which is the separation an operator needs between untrusted and trusted runs of one
   repository, and the tier applies to the toolcache and the pnpm store too (Trust tiers). Per-pool keying is
   offered for the dependency cache as `[dep_cache].scope = "pool"`, not as the default; whether to offer it for
   the toolcache and the pnpm store is question 10.
2. **Default `rotate_days`.** *Resolved 2026-12-10:* 30 days with a minimum of 7 on the trusted tier, and 7 days,
   never off, on the untrusted tier (`untrusted_rotate_days`), with rotation in the volume's identity as above.
   Rotation is an absolute time-to-live, which GitHub's 7-day eviction of unused entries is not (Rotation and
   reclaim).
3. **uv-managed Pythons (`UV_PYTHON_INSTALL_DIR`).** uv locks its managed-Python directory exclusively (fact 8).
   Recommendation: if phase 0 shows `setup-uv`'s time is a Python download, put the directory in the toolcache
   volume, which already holds interpreters, not in the dependency cache.
4. **`UV_LINK_MODE`.** *Resolved 2026-12-25 (proposed):* leave it unset. uv has tried `clone` first on Linux since
   0.10.5, then a hard link, then a copy, so one default suits a reflink host and ext4
   ([uv, npm and pip](#uv-npm-and-pip)). Forcing `copy` would give up the clone.
5. **More tools** (Cargo, Gradle, Maven, Yarn). Recommendation: later, one at a time, each with its concurrency
   and trust documented first.
6. **Document options (b) and (e) for operators?** Recommendation: both in [`hosts.md`](../hosts.md). (e) as the
   supported way to cut downloads, with the `allowed_env` entries and the public-upstream rule. (b) as a short
   note that names the runner patch, the 63-day update rule and the fact that it must not serve tools this feature
   covers, without support from the provider.
7. **Extend the trust gate to every trusted-tier pool with a persistent cache?** A trusted-tier pool without
   `dep_cache` still shares its toolcache and pnpm store with every job it runs, untrusted ones included, as
   ADR-003 accepts. Recommendation: yes, as a separate change to ADR-003 with its own switch defaulting to `fail`
   for new installs, once this gate has run in production; it would fail untrusted jobs on pools where they run
   today, so it needs a release note and a migration path.
8. **Trusted jobs on an untrusted-tier pool.** A `push` routed to an untrusted-tier pool uses caches any untrusted
   job could have written, and its artifacts inherit that. Recommendation: a warning annotation from the same
   pre-check, not a failure, since the routing is the workflow's and the job's own risk is visible in its labels.
9. **Go on the untrusted tier: own volume or a read-only file proxy?** The decision gives the untrusted tier its
   own read-write volume. The alternative (Alternatives, `GOPROXY=file://`) shares the trusted tier's downloads
   read-only, at the cost of the build cache, a module extraction per job and exposing every module the trusted
   tier downloaded. Recommendation: keep the volume; revisit if phase 0 shows untrusted-tier Go jobs are frequent
   and their module downloads dominate.
10. **Pool scope for the toolcache and the pnpm store?** Recommendation: not until an operator asks; the tier
    already separates what matters for trust, and pool scope costs a cold cache per pool.
11. **One trust list for ADR-006 and ADR-008?** `[dind_cache]` and `[dep_cache]` each have `trusted_events` and
    `untrusted_actors`, with different defaults because ADR-006 also needs the default branch. Recommendation:
    keep them separate, and document both together.

Follow-ups, outside this ADR:

- Cap `[cache].generation` and `pnpm_major`, which have no length limit today, as `[dep_cache].generation` is
  capped here (an ADR-003 and ADR-005 change).
- **Taint-and-retire.** With ADR-006-style attestation, a job on a `dep_cache` pool that does not attest as
  trusted, which can happen only under `untrusted = "allow"` or through a gap of the gate, leaves a host-side mark,
  and the next create moves the repository's tier to a new epoch, so the touched volume is superseded and wiped by
  ADR-007 instead of living to the end of its period. It does not protect jobs running at the same time. Not part
  of this decision; it is designed once the gate has run in production.

## Alternatives considered

- **Option (b) built in.** Rejected for the reasons in Options: a patched runner, a long-running service, a
  private protocol, a proxy for all results traffic, and a per-job archive cost.
- **Option (c) for toolchains.** Rejected: the persistent toolcache already gives the gain, and volume copy-up
  reaches only empty volumes (fact 10).
- **Setting `ACTIONS_CACHE_MODE=none` in the runner's environment** to stop `setup-*` from using GitHub's cache.
  It would reach actions only when the service sends no mode of its own (fact 1), which was not verified, and it
  disables every cache step of the job, not only the duplicated ones. Rejected.
- **`UV_CACHE_DIR` instead of the system file.** `setup-uv` adopts it, and with caching on would prune and upload
  the shared directory (fact 6). Rejected for the system file.
- **Sharing all of `npm_config_cache`.** It shares `_npx` and `_tuf` (fact 9). Rejected for the `_cacache`
  symlink.
- **Mounting the volume at the tools' default paths** (`~/go/pkg/mod`, `~/.cache`) instead of setting variables.
  `setup-go` reads `go env`, so it behaves the same, and the home directory is the runner image's. Rejected.
- **One volume per tool.** Several volumes, mounts and lifecycles per repository for a separation no tool needs; a
  per-tool reset is a `generation` change. Rejected.
- **Two alternating slots per repository.** Rejected under Cache kind and keys: it bounds shells but not records,
  and it can reinstate an unwiped cache.
- **Protecting the previous epoch as well as the current one** against daemon clock steps. Doubles the steady-state
  disk for a case whose worst outcome is a cold cache. Rejected.
- **`GOCACHEPROG`**, Go's protocol for an external build-cache program. It could put the build cache behind a
  process that checks what it serves, but it needs a program in every image or a service, and it covers only
  `GOCACHE`. Kept for later if the build cache's trust becomes the concern.
- **`GOPROXY=file://` over the trusted tier's downloads, read-only, for the untrusted tier.** The module cache's
  `cache/download` directory already has the GOPROXY layout and can be used with a `file://` URL (fact 9), so
  trusted-tier jobs fill it as a side effect of every build and `go mod download`, and no separate writer is
  needed. An untrusted-tier pool would mount the trusted tier's `go/mod/cache/download` read-only, set
  `GOPROXY=file://<mount>,https://proxy.golang.org`, and keep `GOMODCACHE` and `GOCACHE` job-local. Go still checks
  what it takes against `go.sum` and the checksum database, so an untrusted job could read the trusted downloads
  but neither write them nor get a tampered module past those checks. The cost is no build cache, an extraction of
  every module into the job's own module cache on every job, which is the write the feature means to save, and the
  exposure of everything the trusted tier downloaded, private (`GOPRIVATE`) modules included, to untrusted code.
  An option for the untrusted tier, not the decision (open question 9).
- **Gating write-back with a per-job fork**, as Namespace does: each job works on a private copy of the cache, and
  only a trusted job's copy is committed back. The local volume driver can mount an overlay with the volume as the
  lower layer, but the commit needs a last-writer-wins swap under a lock and a trusted signal per job, and on a
  filesystem without reflink, such as ext4, a fork copies the whole tree per job. That copy is the disk write the
  feature exists to save, so per-job forks defeat it on the modest hosts this project targets.
  Rejected; the tier and the gate keep untrusted writes away without a copy.
- **Attestation-driven epoch bumps** (taint-and-retire). Moved to follow-up work (Open questions): the gate already
  keeps untrusted jobs off the trusted tier, and the bump only shortens the life of what a job that got past it
  wrote.
- **Keying by pool as the trust boundary** (the earlier open question 1). It separates nothing while the
  repository's toolcache is shared, and pools are not trust levels unless an operator makes them so. Rejected as
  the default in favour of an explicit tier; offered as `[dep_cache].scope = "pool"`.
- **Trusting only the default branch, as ADR-006 does.** The cache is shared by every ref of the repository by
  design, and a same-repository branch's author can already push to it; requiring the default branch would fail
  every same-repository pull request on trusted-tier pools. Rejected; forks and listed actors are the line.
- **Redirecting the variables from the job-started hook for untrusted refs** through `$GITHUB_ENV` (fact 11). It
  stops only cooperative tools; hostile code writes the mounted path directly. Rejected.
- **A size cap measured with `du`**, or a size-triggered early epoch as Namespace resets an oversized
  generation. A walk of a large module cache is slow on the disks this project targets, and rotation plus
  ADR-007's pressure handling bound growth without it. Rejected for now; reconsidered only if measurement shows
  that a period's growth matters.

## References

- ADR-002 (runner images, entrypoint, job-started hooks, flavors), ADR-003 (cache identity, OS key,
  same-repository boundary), ADR-004 (teardown predicate, claim networks), ADR-005 (`extra_specs`, `allowed_env`,
  provider-injected environment), ADR-006 (pool keying, trusted-ref attestation, `trusted_events` and
  `untrusted_actors`, opt-in fallbacks), ADR-007 (superseded-volume wipe, protection records, tombstones, records,
  rounds): phase 1 on `main` (`internal/hostgc/protection.go`, `internal/hostgc/volumes.go`,
  `internal/hostgc/records.go`, `internal/config/host_gc.go`) and phase 2 from pull request
  [#111](https://github.com/TzuH-Hsu/garm-provider-docker/pull/111) (`internal/spec/reclaim.go`,
  `internal/provider/hostgc_wipe.go`). The job-started dispatcher and ADR-006's hook:
  [`job-started.sh`](../../runner-images/common/hooks/job-started.sh),
  [`slot-trust.sh`](../../runner-images/common/hooks/slot-trust.sh).
  [`package-store-installs.md`](../package-store-installs.md) (cross-mount copies and reflink).
- GitHub Actions runner, tag `v2.338.2`:
  [`NodeScriptActionHandler.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/Handlers/NodeScriptActionHandler.cs),
  [`ContainerActionHandler.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/Handlers/ContainerActionHandler.cs),
  [`ActionRunner.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/ActionRunner.cs),
  [`JobServerQueue.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Common/JobServerQueue.cs),
  [`JobHookProvider.cs`](https://github.com/actions/runner/blob/v2.338.2/src/Runner.Worker/JobHookProvider.cs).
- `@actions/cache` 6.3.0:
  [`config.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/internal/config.ts),
  [`cache.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/cache.ts),
  [`cache.twirp-client.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/generated/results/api/v1/cache.twirp-client.ts),
  [`uploadUtils.ts`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/src/internal/uploadUtils.ts),
  [`RELEASES.md`](https://github.com/actions/toolkit/blob/0c3a9c332b678ff1e776f93d728a4ad279803abe/packages/cache/RELEASES.md);
  [actions/cache README](https://github.com/actions/cache#readme).
- Setup actions: [`setup-go` v7.1.0](https://github.com/actions/setup-go/tree/v7.1.0) and its
  [`cache-restore.ts`](https://github.com/actions/setup-go/blob/v7.1.0/src/cache-restore.ts),
  [`setup-node` v7.2.0](https://github.com/actions/setup-node/blob/v7.2.0/action.yml),
  [`setup-python` v7.1.0](https://github.com/actions/setup-python/blob/v7.1.0/action.yml),
  [`setup-uv` v10.4.2](https://github.com/astral-sh/setup-uv/tree/v10.4.2),
  [v8.3.2](https://github.com/astral-sh/setup-uv/tree/v8.3.2), [v7.0.0](https://github.com/astral-sh/setup-uv/tree/v7.0.0)
  and [v6.0.0](https://github.com/astral-sh/setup-uv/tree/v6.0.0).
- GitHub documentation and changelog:
  [dependency caching](https://docs.github.com/en/actions/reference/workflows-and-actions/dependency-caching),
  [read-only cache for untrusted triggers](https://github.blog/changelog/2026-06-26-read-only-actions-cache-for-untrusted-triggers/),
  [`cache-mode`](https://github.blog/changelog/2026-09-10-control-github-actions-cache-access-with-cache-mode),
  [self-hosted runners reference](https://docs.github.com/en/actions/reference/runners/self-hosted-runners),
  [running scripts before or after a job](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/run-scripts).
- Cache trust in other CI systems: [GitLab caching](https://docs.gitlab.com/ci/caching/),
  [GitLab #547332](https://gitlab.com/gitlab-org/gitlab/-/work_items/547332) (Docker executor `/cache` volume),
  [Buildkite cache](https://buildkite.com/docs/pipelines/configure/cache),
  [CircleCI caching](https://circleci.com/docs/guides/optimize/caching/).
- Go: [modules reference, module cache](https://go.dev/ref/mod#module-cache),
  [GOPROXY protocol](https://go.dev/ref/mod#goproxy-protocol),
  [checksum database](https://go.dev/ref/mod#checksum-database),
  [`go` command, build and test caching](https://pkg.go.dev/cmd/go#hdr-Build_and_test_caching).
- uv: [cache](https://docs.astral.sh/uv/concepts/cache/),
  [configuration files](https://docs.astral.sh/uv/concepts/configuration-files/),
  [package indexes](https://docs.astral.sh/uv/concepts/indexes/),
  [environment variables](https://docs.astral.sh/uv/reference/environment/),
  0.13.13 [`managed.rs`](https://github.com/astral-sh/uv/blob/0.13.13/crates/uv-python-managed/src/managed.rs),
  [`uv-dirs` `lib.rs`](https://github.com/astral-sh/uv/blob/0.13.13/crates/uv-dirs/src/lib.rs) and
  [`uv` `lib.rs`](https://github.com/astral-sh/uv/blob/0.13.13/crates/uv/src/lib.rs);
  [settings](https://docs.astral.sh/uv/reference/settings/),
  [GitHub Actions guide](https://docs.astral.sh/uv/guides/integration/github/),
  [PyTorch guide](https://docs.astral.sh/uv/guides/integration/pytorch/); 0.14.0
  [`hash.rs`](https://github.com/astral-sh/uv/blob/0.14.0/crates/uv-distribution/src/hash.rs) and
  [`registry_wheel_index.rs`](https://github.com/astral-sh/uv/blob/0.14.0/crates/uv-distribution/src/index/registry_wheel_index.rs).
- pip: [caching](https://pip.pypa.io/en/stable/topics/caching/),
  [secure installs](https://pip.pypa.io/en/stable/topics/secure-installs/); 26.3
  [`network/cache.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/network/cache.py),
  [`wheel_builder.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/wheel_builder.py),
  [`operations/prepare.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/operations/prepare.py),
  [`cache.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/cache.py) (`origin.json`).
- npm: [cacache](https://github.com/npm/cacache) and its 20.0.4
  [`verify.js`](https://github.com/npm/cacache/blob/v20.0.4/lib/verify.js); npm 11.21.3
  [`definitions.js`](https://github.com/npm/cli/blob/v11.21.3/workspaces/config/lib/definitions/definitions.js) and
  [`commands/cache.js`](https://github.com/npm/cli/blob/v11.21.3/lib/commands/cache.js).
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

Not verified: how the measured `setup-uv` and `pip install` times split between downloads, builds and installation
(phase 0); what `setup-go`'s restore does over a warm, read-only module cache (a gate case); whether uv can clone from
a cache volume into the workspace volume, whether its cache lock works between containers, and how much a uv job on a
runner writes today (gate cases); whether GitHub's service sends `actions_cache_mode` to jobs that declare no
`cache-mode`; how `setup-node` and `setup-python` behave when their cache directory is a symlink or shared (gate
cases); how RunsOn, Ubicloud and Blacksmith get the runner to use their URL, which they do not document; whether the
job token can be verified by a third party, which the cache server's documentation says it does; the cost estimate for
option (b), which is arithmetic, not a measurement; whether setup-uv v5 behaves like v6, which was checked only at
v6.0.0; BuildJet's shutdown, which is cited from a competitor's post; how GitLab resolved issue #547332, whose state
its public page does not show; what GitHub shows of a job whose Worker the gate killed, or whose Worker stays stopped
because the hook died, which is read from the runner's source and is a gate case; and whether GitHub ever sends a
`pull_request` payload without `head.repo` other than for a deleted fork, which the gate treats as untrusted either
way.

## Amendments

- **The runner images set a default `UV_CACHE_DIR`.** The entrypoint points uv at `.uv-cache` on the job's workspace
  volume when the variable has no value, so that uv can hard-link into the job's environment
  ([`package-store-installs.md`](../package-store-installs.md#uv)). That directory is job-local, so `setup-uv` may prune
  and upload it. The variable beats the system file, so when uv joins the dependency cache, the entrypoint has to check
  uv's eligibility before it sets this default, and leave it unset on a runner whose uv cache is on the volume. A
  pre-check redirect still wins, because `$GITHUB_ENV` overrides the container's environment.
- **The gate's settings come from a root-owned file, not the environment (phase 1).** Trust gate said the provider
  passes the tier, the mode and the two lists as provider-injected variables. The provider still sets them on the
  container, but the gate no longer reads them: the runner entrypoint, as root and before the runner starts, writes
  them with the mount point and the tools to `/etc/garm/dep-cache.conf`, root-owned, mode `0444`, in a root-owned
  `0755` directory, on every runner (with empty values when there is no dependency cache), and refuses to start
  when a value holds a line break or the file cannot be written. The dispatcher and `dep-cache.sh` read only that
  file, with the same reader. The actions/runner job-started hook does not receive the workflow's or the job's
  `env:` (the hook handler starts from an empty environment map and adds only the `github` and `runner` context
  variables, over the runner process's own environment), so no job could override the variables today; the file
  makes the gate independent of that runner behaviour. A missing or unreadable file, one not owned by root or
  writable by anyone else, one in a directory anyone else can write, one over 8 KiB, and one with a wrong header,
  a missing, extra or reordered line or a value outside its charset all end the job before its first step, with
  or without a dependency cache, with an annotation naming the file (reason `config`). Environment and file cannot
  disagree in effect, because the environment is never read: the file wins. Failing closed on a disagreement was
  rejected because it would let anything that can set a variable in the hook's environment fail jobs, while
  ignoring the environment removes that input altogether.
- **`trusted_events` is an allowlist (phase 1).** Trust gate and Configuration refused only `pull_request_target`
  and `issue_comment`, so an operator could list an event a non-collaborator can trigger (`issues`, `discussion`,
  `discussion_comment`, `watch`, `fork`, `check_run`, `check_suite`, `status`, `deployment_status`, ...). The loader
  and the JSON schema now accept only `push`, `schedule`, `workflow_dispatch`, `merge_group`, `release` and
  `repository_dispatch`, whose triggers need write access to the repository, and `pull_request`,
  `pull_request_review` and `pull_request_review_comment`, whose payload carries the pull request the fork test
  checks. `workflow_run` is no longer accepted: a fork pull request's workflow can trigger it and it runs with the
  base repository's rights, so the `workflow_run.head_repository` test is gone. The runner image's gate also
  refuses any event outside the same list, whatever the file says.
- **A pull request event without a pull request fails closed (phase 1).** For `pull_request`,
  `pull_request_review` and `pull_request_review_comment` the payload must carry a `pull_request` object;
  otherwise the reason is `payload`. Before, such a payload (`{}`, or one GitHub sends without the pull request)
  passed the fork test, which only ran when a pull request was present. A pull request whose head repository is
  missing or differs is still `fork`.
- **The pre-check also tests access (phase 1).** Directory preparation checked the type and the owner of each
  directory. A job of the repository could still leave a cache the next jobs cannot write, and they then failed in
  the tool, instead of running uncached, until the next rotation. Two ways were seen on a real runner. A `chmod`
  takes the write or search right from a directory: the pre-check now also requires that the runner user can read,
  write and search each directory it prepares, which a read-only file system fails too. And `sudo -E go build`,
  since runner images have passwordless sudo, leaves root-owned directories below them: the pre-check now also
  looks for another user's entry where the go command writes, that is in `go/mod` down to the extracted modules,
  which are only read, and the first level of `go/build`. Each of the two searches is limited to 2 seconds, and one
  that runs out counts as finding nothing: a cache too large to search in time is not a damaged one.
- **The gate and the pre-check have separate time limits (phase 1).** Both ran in one call of `dep-cache.sh` with
  one limit of 10 seconds, and while the gate was active a timeout failed the job with `check_failed`. The limits on
  the two owner searches did not rule that out: `timeout` ends a search with a signal, and a process that waits for
  a stalled disk does not act on one, so a very large cache or a slow disk could fail a job the gate had already
  found trusted. The dispatcher now runs `dep-cache.sh gate` (30 seconds) and then `dep-cache.sh precheck` (10
  seconds). The gate reads only the settings file and the event payload, never the volume, and a timeout there
  still refuses the job. A pre-check that times out leaves the job on the volume, unchecked.
- **No volume without the stock hook (phase 1).** An operator can allowlist `ACTIONS_RUNNER_HOOK_JOB_STARTED` for
  `extra_env`, and a pool that then set its own hook got the trusted volume with no gate in front of it. Such a pool
  is now rejected by `ValidatePoolInfo`, and a create whose runner would not run the stock dispatcher, because of the
  pool or because of the image, falls back to no volume with reason `job_started_hook`, as every other ineligible
  create does. Reserving the name was rejected: replacing the hook is documented and harmless without this cache. No
  other variable a pool can set gets around the gate: `BASH_ENV`, `ENV`, `IFS`, `PATH`, `LD_*`, `NODE_OPTIONS`,
  `RUNNER_*` and `GARM_*` are hard-reserved (ADR-005), the runner sets the `GITHUB_*` names over the container's, and
  the settings come from a file.
- **The hook stops the runner's Worker, and a refusal ends it (phase 1).** The gate exited 1 and relied on the
  runner to run no step after a failed hook. The runner does not do that (fact 11), so a fork's pull request could run
  an `if: always()` step on the mounted trusted volume and leave whatever it liked for the next trusted build. Killing
  the Worker only on a refusal was not enough either: a hook that was itself killed first, or that could not start a
  process any more, left the Worker to go on. Trust gate now describes what the hook does. The alternatives, and why
  they were not taken:
  - *Make the cache unreachable from the hook.* The container has no right to unmount, and jobs have passwordless
    sudo in it, so whatever the hook changed in the container a later step could change back.
  - *Mount the cache only once trust is known.* Docker cannot add a mount to a running container, GitHub assigns the
    job after the container has started, and the provider is not running then.
  - *Mount it read-only, or not at all, where untrusted triggers can arrive.* That is what the untrusted tier and a
    pool without `dep_cache` are for. The provider cannot know which triggers reach a pool, so this cannot replace a
    check of the job itself, and a trusted tier that cannot write its cache has none.
  - *Hold the job when the Worker cannot be found.* That leaves the process alive that runs the steps, and it is then
    up to the runner that it starts none when the held hook is stopped.
  - *End the whole runner, the Listener included.* The guarantee is the same, but nothing is left to report the job:
    GitHub shows it as running until it gives up on the runner, with no reason. This is only the last resort, for a
    runner whose processes have other names.
  - *Watch the hook from a second process that kills the Worker when the hook dies.* The job would then fail at once
    instead of looking busy. But the kernel can kill the second process as well, so the Worker has to be stopped
    anyway, and the second process is one more thing to get right for a rare case.
