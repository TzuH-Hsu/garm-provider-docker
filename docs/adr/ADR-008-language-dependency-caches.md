# ADR-008: Per-repository language dependency caches and preinstalled CI tools

Status: Proposed

This is a design for a feature that is not implemented. Nothing here changes behaviour. If it is built, it amends
ADR-002 (a runner image capability label, an entrypoint step, and a fixed job-started pre-check that is the only
hook code allowed to write `$GITHUB_ENV`), ADR-003 (a new cache kind
keyed like the toolcache, with a rotation epoch), ADR-005 (a new config table and `extra_specs` key) and
[ADR-007](ADR-007-host-cleanup.md) (the new kind joins the superseded-volume wipe, and protection records carry
the new salt and rotation). ADR-004's teardown predicate is unchanged.

The decision is per tool. Go gets a provider-managed cache volume. pip, uv and npm are decided after a
measurement: a pull-through proxy, which needs no provider code, where downloads dominate, and the same volume
design only where local builds and extraction cost real time.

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
`astral-sh/setup-uv` v10.4.2, pip 26.3, uv 0.13.13, npm 11.21.3, Moby `docker-v29.9.2`, the Go, uv, pip and npm
documentation, and ADR-007's implementation in its open pull request (#111, head `bc56766`).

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
   `@actions/cache` 5.2.0 and 6.2.0 honour `ACTIONS_CACHE_MODE`.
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
     build does not. `GOCACHE` entries are keyed by a hash of their inputs and are not re-checked. The toolcache,
     already shared per repository and runner-writable, holds the Go compiler itself, so a hostile job can already
     replace what every later build runs; a planted `GOCACHE` entry is the same class of risk.
10. **Docker copies image content into a volume only while the volume is empty.** At every mount the daemon checks
    whether the volume's directory has entries, and copies the image's directory (content and ownership) only when
    it has none ([`copyExistingContents`](https://github.com/moby/moby/blob/docker-v29.9.2/daemon/container/container_unix.go#L384-L400)).
    That applies to a fresh volume and to one ADR-007 has emptied. A toolcache preinstalled in a runner image
    therefore reaches a toolcache volume only while it is empty.
11. **Hooks can change later steps' environment, but nothing sees step inputs or keeps step logs.** Job-started
    hooks "can also use environment files"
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
13. **ADR-007 as implemented.** In pull request #111:
    - The protection set is a flat union over live records: generations, pnpm majors and OS keys are separate sets,
      so a toolcache volume is protected when its generation is in any record and its OS key is in any record.
    - A volume of a cache kind the round does not know counts as protected, and the wipe helper refuses any kind
      other than toolcache, pnpm and externals, so a release without this ADR never wipes a `deps` volume.
    - `[host_gc].mode` defaults to `log`, which writes records and wipes nothing.
    - A volume is wiped only while the protection set's status is OK, which needs a fresh, complete record from
      every active controller; otherwise every volume stays log-only.
    - The wipe helper runs as `User "0:0"` explicitly, so an image with a non-root `USER` can still remove
      read-only directories such as Go's module cache (`wipeHelperUser`, commit `bc56766`).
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
  `setup-go` and `package-manager-cache: false` on `setup-node`
  ([caching](https://namespace.so/docs/solutions/github-actions/caching),
  [cache volumes](https://namespace.so/docs/architecture/storage/cache-volumes),
  [`nscloud-cache-action`](https://github.com/namespacelabs/nscloud-cache-action)).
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

- **(a) Provider-managed dependency cache volumes.** A cache volume per repository and OS release, like the
  toolcache, mounted into the runner, with each tool pointed into it. Nothing is downloaded or extracted at
  restore, because there is no restore: Go reads its caches in place, uv and pip reuse downloads and built wheels,
  npm reuses tarballs. Every tool in fact 8 is built for concurrent use. Workflows must not run their own cache
  for the same paths (the full list is under Decision), because those still restore from GitHub into the volume
  and, on a miss, upload the whole persistent directory. It cannot reproduce GitHub's ref scoping (Security).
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
| Trust: who can write what later jobs use | any job of the repository on an opted-in pool, without ref scoping | GitHub's ref scoping, if the server verifies tokens | the image publisher | nobody but the proxy and its upstream; clients verify by lockfile, `go.sum` or `--require-hashes`; unhashed pip installs trust the proxy |
| Shared across repositories | no | no, if the server scopes | yes | yes |
| Concurrency | the tools' own (fact 8) | one archive per key; last save wins | read-only | the proxy's |
| Disk growth | per repository and OS; bounded by rotation and ADR-007 | the service's own eviction | image size per release | the proxy's own eviction |
| Operator complexity | a config table and a pool key | a service, a patched runner, network reachability | none | a service per ecosystem, an `allowed_env` entry |
| Maintenance | the variable or file per tool | runner patch per release; follows a private protocol | toolchain versions per release | the proxy software |

## Decision

Decide per tool, on measurements:

- **Go: option (a)**, opt-in, with a time-based rotation that ADR-007 reclaims through its existing
  superseded-volume path. Go's build cache is most of the gain and only (a) keeps it, and Go's module cache is
  documented for concurrent use.
- **pip, uv and npm: decided after phase 0.** Where downloads dominate a tool's step time, use (e): document the
  proxies and the `allowed_env` entries in [`hosts.md`](../hosts.md), with no provider code. Where source builds
  or extraction cost real time, add that tool to (a) with the layout below. The layout is specified now so the
  choice is only whether to turn it on.
- **Reject (b)** as a built-in feature, and **(c)** for toolchains.

The required workflow inputs are a workaround for a platform limit, described below.

### Cache kind and keys

A new cache kind, `deps`, one volume per **(repository, OS release, generation, rotation, epoch)**:

`garm-cache-deps-<repokey>-<oskey>-<generation>-r<rotate_days>-e<epoch>`

- **Repository** and **OS release** are ADR-003's `repokey` and `oskey`, with ADR-003's eligibility: repository
  pools, and organization or enterprise pools only with `[cache].allow_org_shared`. An unclassifiable URL gets no
  volume. pip and uv keep wheels built against the release's glibc, so the OS key is needed.
- **Generation** is `[dep_cache].generation`, an operator salt like `[cache].generation`. Changing it starts every
  repository on a new, empty volume and supersedes the old ones.
- **Rotation** is the effective `rotate_days`. It is in the name and the labels because two provider entries that
  serve one repository with different rotations compute different epochs; each gets its own volume, and ADR-007
  protects each by its own rotation.
- **Epoch** bounds growth and the life of anything a job planted. With rotation on,
  `epoch = floor((d + offset) / rotate_days)`, where `d` is the claim network's daemon `Created` in whole days
  since the Unix epoch (fact 13) and `offset` is the first 8 hex characters of the volume's `repo-url-digest`
  label read as a number, modulo `rotate_days`, so repositories roll over on different days. With rotation off the
  epoch is `0`.
- **Not keyed by pool**, for consistency with the toolcache: a pool-keyed dependency cache would separate nothing
  while the same repository's toolcache, which holds the Go compiler those caches feed, is shared by all its pools.
  Keying every same-repository cache by pool is open question 1.

Labels are ADR-003's: `managed`, `controller-id`, `cache=true`, `cache-kind=deps`, `repo`, `repo-url-digest`,
`os-release` and `last-used`, plus `dep-generation`, `dep-rotate` and `dep-epoch`, and never `instance-name`. The
three new labels join `cacheIdentityLabelKeys` and are required for `deps` in `requiredCacheIdentityKeys`
(`internal/spec/cache.go`), so post-pin revalidation fails closed on a volume that lacks one. Discovery is by label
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

### Mount and environment

The volume is mounted at `[dep_cache].path` (default `/opt/dep-cache`). Each enabled tool gets a sub-directory and
is pointed at it in the way its setup action leaves alone or overrides harmlessly:

| Tool | How the tool is pointed at the volume | Sub-directory | Why this way |
|---|---|---|---|
| `go` | `GOMODCACHE`, `GOCACHE` set by the provider | `go/mod`, `go/build` | Go reads only `go env`; `setup-go` with `cache: false` leaves them alone |
| `pip` | `PIP_CACHE_DIR` set by the provider | `pip` | pip reads only its config and environment |
| `uv` | `cache-dir` in `/etc/uv/uv.toml`, written by the entrypoint as root in the container layer, only when no other system file would win (below) | `uv` | not `UV_CACHE_DIR`: `setup-uv` v7 and later adopt a preset `UV_CACHE_DIR` and with caching on would prune and upload it (fact 6). With the system file, `setup-uv` v7 and later without caching export nothing and uv uses the volume; with caching on they export their own `$HOME/.cache/uv`, which beats the system file (fact 7), so the prune and upload touch only a job-local directory |
| `npm` | `$HOME/.npm/_cacache` is a symlink to the volume's `npm/_cacache`; no variable | `npm/_cacache` | only the verified tarball store is shared; `_npx` and `_tuf` (fact 9) stay in the job's home |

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

`UV_LINK_MODE` is left unset at first: uv falls back to copying across mounts. Phase 0 measures `clone` on a
reflink host against `copy` (open question 4). `GOFLAGS`, `GOPROXY` and the indexes are left to option (e) and the
workflow.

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
  `job_hooks = "off"` before it runs any drop-in, and only the fixed pre-checks run ahead of that switch. For each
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
    dispatcher prints the fixed line `Dependency cache: pre-check timed out; tools run on the volume unchecked`.
    Any other status is ignored.

  The dispatcher contract for drop-ins (`0`, `10`, anything else) is unchanged; no new status is added.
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
  pre-check tries again.

### Workflow inputs, and the platform limit behind them

These are requirements on every workflow that runs on a pool with `dep_cache`:

| Action | Required | If missed | Gate case |
|---|---|---|---|
| `actions/setup-go` | `cache: false` | expected: a partial extraction fails over read-only module directories, is treated as a miss (fact 2), and the post step uploads the whole persistent cache (fact 4); the restore costs its download | yes |
| `actions/setup-node` | `package-manager-cache: false` when `packageManager` names npm, and no `cache: npm` | restores into `~/.npm`, through the shared symlink or replacing it; uploads on a miss | yes |
| `actions/setup-python` | no `cache: pip` | restores into `PIP_CACHE_DIR` on the volume; uploads on a miss | yes |
| `astral-sh/setup-uv` | v7 or later; no `enable-cache: true`; no `cache-local-path` pointing into the volume with caching on. On v6 and earlier: `cache-local-path: <path>/uv` with caching off | v7+ with `enable-cache: true`: harmless to the volume (it uses a job-local directory), but the job is uncached. v6 and earlier with default inputs: uv silently uses `$HOME/.cache/uv`, uncached. `cache-local-path` into the volume with caching on and `prune-cache: true` (the default from v4 through v8.3.2): `uv cache prune --ci --force` on the shared cache | yes |
| `actions/cache` | no step whose `path` is inside the volume or names `GOMODCACHE`, `GOCACHE`, `PIP_CACHE_DIR`, `~/.npm` or uv's cache | same as a setup action's cache | no |
| any step | no `go clean -modcache`, `go clean -cache`, `uv cache clean`, `uv cache prune`, `pip cache purge`, `npm cache verify` (`npm cache clean --force` only removes the job's symlink and is safe) | empties the cache under concurrent jobs of the repository; Go builds running at that moment can fail | yes (`go clean -modcache`) |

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

The epoch moves every `rotate_days` (default 30, minimum 7). New creates compute the new epoch and get a new, empty
volume; the previous one is no longer selected and becomes **superseded**. ADR-007 then reclaims it:

- **Ownership and the helper:** `cache-kind=deps` joins `toolcache`, `pnpm` and `externals` in the round's
  ownership check and in `BuildVolumeWipeContainer`'s kind switch. The helper already runs as `0:0` (fact 13),
  which it needs: Go's module directories are read-only, and the helper must not depend on the image's `USER`.
- **Protection records carry tuples, not salts.** Each record gains, when `[dep_cache].enabled` is true, the pair
  `(dep_generation, effective rotate_days)`. The set keeps these pairs as pairs. Unlike the flat generation set
  (fact 13), a pair cannot be assembled from two entries: a `deps` volume is protected only when its
  `dep-generation` and `dep-rotate` are one record's pair, its `os-release` is in the set's OS keys, and its
  `dep-epoch` equals the epoch the round computes for its `repo-url-digest` and rotation at the round's daemon
  time, or the one after it (Clock steps). A repository served by entries with different rotations has one volume
  per rotation, each protected by its own pair. The pair is per provider entry, not per pool: removing
  `dep_cache` from a repository's pools leaves the current volume protected until its epoch ends, and with
  `rotate_days = 0` it never ends, so only turning the ceiling off or raising `generation` releases it. Turning
  `[dep_cache]` off in every provider entry removes the pairs and supersedes every `deps` volume at once.
- **Old releases.** A round from a release without this ADR treats `deps` as an unknown kind, which counts as
  protected, and its helper refuses the kind (fact 13); mixed versions on one host never wipe a `deps` volume
  early.
- **Grace and in-flight creates:** a create that computed the old epoch just before the boundary pins it within
  `inflightCreateGrace` or fails closed (fact 13); ADR-007's grace starts at the first `volume-superseded` record
  and is at least `inflightCreateGrace` plus 5 minutes, so no special case is needed. A job that outlives the grace
  keeps its volume referenced, and the wipe refuses a referenced volume.
- **The wipe:** ADR-007's move-then-delete helper moves the tool directories into `.garm-trash` and deletes it.
  Every partial state is valid: each tool directory is whole or absent, and every tool rebuilds a missing cache.
  Moby's copy-up into the emptied shell (fact 10) copies nothing, because the image's `/opt/dep-cache` is empty.
- **Shells and records:** per repository, OS release and rotation, each period leaves one empty shell of a few
  kilobytes and two or three record volumes. At the default 30 days that is about 12 shells and 25 to 37 records a
  year; at the 7-day minimum about 52 shells and 104 to 156 records. Ten repository and OS pairs at 30 days add
  about 370 to 490 small volumes a year. ADR-007 lists them in the round's log with the operator command that
  removes them, and the minimum keeps that list from growing faster.
- **Pressure:** a current `deps` volume is a current cache. Under ADR-007's open question on evicting current
  caches, its recommendation would reclaim it under hard pressure like the others.

The disk bound is, per active repository, OS release and rotation, what its jobs download and build in one period,
plus `GOCACHE`'s own trimming, plus a superseded volume while it is in grace or referenced. That bound holds only
while rounds can wipe. While the protection set is not OK (fact 13), nothing is wiped and each period leaves one
more full volume per active repository, OS release and rotation; the epoch in the name keeps those stale volumes
out of use, but not off the disk. The round therefore logs a WARN when it finds superseded `deps` volumes it has
not emptied:

- it counts only volumes past their grace, so a generation change that coincides with an epoch rollover, which
  briefly supersedes two volumes of one repository, does not warn;
- it warns when a repository, OS release, generation and rotation key has more than one such volume, or any older
  than two periods;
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
rotate_days = 30                  # 7-365; 0 turns rotation off and must be explicit
```

The loader rejects:

- a `generation` longer than 32 characters or outside `cacheSegmentPattern` (`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`,
  `internal/config/cache.go`). `[cache].generation` has no length limit today; this one needs one because of the
  name length. The longest name is `garm-cache-deps-` (16) + repokey (40-character slug, `-`, 32 hex: 73) + `-` and
  an OS key (up to 64) + `-` and the generation + `-r` and up to 3 digits + `-e` and up to 5 digits + ADR-003's
  reconcile suffix `-x` and 8 hex (10): 177 bytes plus the generation, so 209 at 32 characters, under the 255-byte
  file-name limit that the local volume driver's directory names are bound by.
- `enabled = true` with `[cache].enabled = false`. The dependency cache uses ADR-003's eligibility, discovery and
  revalidation, and a provider entry with caches off must mean "nothing of this repository persists", which is
  what an operator relies on for untrusted pools (Security).
- `enabled = true` with rotation on (`rotate_days` not `0`) unless `[host_gc].mode = "act"`. Rejecting is chosen
  over running without rotation, which would leave growth unbounded and planted entries permanent while the
  operator believes they rotate, and over rotating without wipes, which would strand a full volume every period
  under `log`. An operator who wants no rotation says so with `rotate_days = 0`, and the cache then grows until
  pruned, as ADR-003's caches do.
- `rotate_days` outside `0` or `7`-`365`. Under 7 days the shells and records above grow faster than an operator
  reviews them, and the cache is cold too often to pay for itself.
- `allowed_tools` names outside `go`, `pip`, `uv` and `npm`.
- a `path` equal to, inside, or containing `toolcache_path` or `pnpm_store_path`, or `/` or the runner's work or
  home directory, with the same rules as `toolcache_path` otherwise.

Pool `extra_specs` gains `"dep_cache": ["go"]`, a set of tool names. `ValidatePoolInfo` rejects it when
`[dep_cache].enabled` is false or a name is not in `allowed_tools`, and its error and the documentation both say
that a `dep_cache` pool must not run fork pull requests or other untrusted triggers. Scope, the image label, and
whether rounds can run at all (ADR-007's `no_reaper` case: no reaping init, so no wipes) are known only at create
time, so an ineligible create falls back to no volume with an INFO line and never fails, as ADR-006's opt-ins do.
A create with rotation on where rounds cannot run is ineligible with reason `host_gc_unavailable`.

### Observability

One field set on the existing create log line: `dep_cache=mounted|off|ineligible`, the reason when ineligible
(`scope`, `image_label`, `ceiling`, `host_gc_unavailable`), the tools, the rotation and epoch, and the volume name
at DEBUG. `deps` volumes are listed with `docker volume ls --filter label=garm.docker/cache-kind=deps`. ADR-007's
round counts them with the other cache kinds. A redirect by the pre-check shows one warning annotation in the job,
from the dispatcher's fixed template, that names the tools and both remedies. A pre-check timeout shows the fixed
line `Dependency cache: pre-check timed out; tools run on the volume unchecked` in the job log.

## Security

- **Forks and untrusted triggers lose GitHub's ref scoping. This is the regression, and the requirement that
  follows is the primary control.** GitHub keeps a pull request's writes on its merge ref and gives untrusted
  default-branch triggers a read-only token (fact 3). One directory mounted read-write into concurrent jobs cannot
  do either: the provider does not know the job's ref when it mounts, and ADR-006's trusted-ref attestation needs
  an exclusive lease that a shared cache does not have. So:
  - a pool with `dep_cache` must not run fork pull requests, `pull_request_target`, `issue_comment` or any other
    trigger a non-collaborator controls; `ValidatePoolInfo`'s message and the documentation say so;
  - untrusted jobs of the same repository run on a provider entry with `[cache].enabled = false`, which also turns
    `[dep_cache]` off (Configuration), because the repository's toolcache is shared across its pools and is
    already as dangerous (fact 9). Open question 1 would allow a pool-level split instead.
- **Same-repository boundary, per tool.** Any job of the repository on an opted-in pool can write the volume, and
  later jobs use what it wrote:
  - **Go.** A planted `GOCACHE` entry becomes part of a later build's binary, and a changed module tree is not
    noticed until `go mod verify`. Both are the same class as replacing the compiler in the shared toolcache, which
    a job can already do (fact 9).
  - **pip.** A planted built wheel with a forged `origin.json` is installed even under `--require-hashes` (fact 9),
    and a planted HTTP cache entry is served for any download that is not hash-checked. pip's cache gives a hostile
    job a direct path into later jobs' environments.
  - **uv.** Its cache holds downloaded and built distributions; whether a cached entry is re-checked against
    `uv.lock` hashes was not verified, so it is treated like pip.
  - **npm.** Shared tarballs are verified on read against the lockfile's integrity (fact 9), so a planted tarball is
    not used for a locked dependency. `_npx`, which `npx` runs unchecked, and `_tuf`, which decides what signatures
    verify, stay job-local by the layout above; sharing the whole `npm_config_cache` would have shared both.
- **Rotation is defense in depth, not a boundary.** It bounds how long a planted entry survives to one period, and
  raising `generation` empties every repository at once after an incident.
- **Cross-repository isolation** is structural, as for the toolcache: the key, the labels and the revalidation
  carry the repository.
- **The pre-check guards against accidental structural damage; it is not a security boundary.** A concurrent job
  of the same repository can swap a directory right after the check passes, which the same-repository trust
  boundary already allows.
- **Root never acts inside the volume.** The entrypoint changes only the mount root and writes `/etc/uv/uv.toml` in
  the container layer, so a planted symlink or file in the volume cannot steer a root operation. The wipe helper
  runs as root but with no network, a fixed script and only the target volume (ADR-007).
- **No new input from a workflow** reaches mounts or environment names. `extra_specs.dep_cache` selects among
  operator-allowed tools only.
- **Jobs with the host's Docker socket** can mount any volume as root, so on such pools this feature adds nothing
  an attacker lacks.
- **Option (e)** adds no writable shared state: jobs only read from the proxy. Its risk is the proxy itself, which
  every repository on the host trusts for unhashed pip installs, and leaking private packages if it is given
  registry credentials; the documentation restricts it to public upstreams.
- **Option (b)** would put a patched runner binary in every image and a service holding every repository's cache,
  and its cross-repository isolation would rest on verifying the job token, which the provider cannot check (Not
  verified).

## Consequences

- Opted-in Go jobs stop downloading and extracting their module and build caches. If phase 0 adds them, uv, pip
  and npm jobs reuse downloads and built wheels; installing into a virtual environment or `node_modules` still
  copies from the cache, across mounts, as the pnpm store does (reflink hosts clone; ext4 copies).
- Workflows on opted-in pools follow the input table above.
- Container jobs (`container:`) get neither the volume nor the provider's variables (fact 11) and run uncached, as
  today. After a redirect they do get the pre-check's `$GITHUB_ENV` values, which point at runner-side paths under
  `$RUNNER_TEMP`; the tool creates that directory inside the job container, which is harmless.
- One more cache volume per repository, OS release and rotation, emptied and replaced every period, leaving one
  shell and a few records per period.
- The runner images gain a directory, a label, an entrypoint step and a fixed job-started pre-check. A
  derived image built `FROM` them inherits all of them.
- Same-repository state crosses jobs in more places, behind two explicit opt-ins and a loader rule that ties
  rotation to ADR-007's act mode.
- The images' policy stands: toolchains come from `setup-*` through the persistent toolcache.

## Rollout

0. **Measure first.** For each affected repository, per step: bytes and seconds of `setup-go`'s restore; for
   `setup-uv`, version resolution, toolcache hit and any Python download; for the `pip install`, download versus
   source builds versus install time (`pip install --report` or `-v`); for npm, `npm ci` with a cold and a warm
   `~/.npm`. Also measure `UV_LINK_MODE=clone` against `copy` on a reflink host. The maintainer decides per tool:
   (e), (a), or nothing.
1. Implement Go behind the ceiling, default off, with unit tests and live tests on a development daemon, not a
   production host. Release the runner images with the directory, the label, the entrypoint step and the check in
   the same or an earlier release. pip, uv and npm follow as separate changes if phase 0 chose (a) for them.
2. The implementation PR must pass these live-gate cases, each with its expected outcome:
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
   - **Planted damage:** a job replaces `go/mod` with a symlink, `pip` with a file, and `uv` with a directory owned
     by another uid. The next job shows one warning annotation from the fixed template naming `go pip uv`, runs
     those tools on
     job-local directories (`go env GOMODCACHE`, `pip cache dir` and `uv cache dir` in a later step point under
     `$RUNNER_TEMP`), and passes; the entrypoint log shows no root operation inside the volume; with
     `job_hooks = "off"` the redirect still happens. A pre-check held past its timeout leaves the job on the
     volume, unredirected, and the job's log shows `Dependency cache: pre-check timed out; tools run on the volume
     unchecked`. A pre-check that prints an extra line, or a tool name outside the fixed set, produces no
     annotation. A drop-in under `job-started.d` sees no `GITHUB_ENV` or `GITHUB_PATH`.
   - **Eligibility:** a pool without `dep_cache`, an organization pool without `allow_org_shared`, a runner image
     without the label, and a host without a reaping init (with rotation on) all get no volume and no variables,
     with the reason in the create line.
   - **Validation:** `ValidatePoolInfo` rejects `dep_cache` with the ceiling off and a tool outside
     `allowed_tools`; the loader rejects `enabled = true` with `[cache].enabled = false`, with `mode = "log"` and
     rotation on, with `rotate_days = 3`, with a 33-character `generation`, and with `path` inside `toolcache_path`; it accepts `mode = "log"` with
     `rotate_days = 0`.
   - **Overrides:** an `extra_env` entry naming `GOMODCACHE` is overridden by the provider's value.
   - **Keys:** two OS releases of one repository get two volumes; two provider entries serving one repository with
     `rotate_days` 7 and 30 get two volumes, and a round with both entries' records protects both current ones.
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
3. Release in a minor version with matching updates to ADR-002, ADR-003, ADR-005, ADR-007,
   [`config-reference.md`](../config-reference.md), [`how-it-works.md`](../how-it-works.md), the runner images'
   README, and [`hosts.md`](../hosts.md) for option (e), including the workflow input table and the
   `gh cache list` check.
4. Enable for one Go repository, compare with the phase 0 numbers, then decide on others.

Rollback has two levels:

- **Remove `dep_cache` from a repository's pools.** New creates of those pools mount nothing at once. The
  provider entry's protection record still carries its pair, so the repository's current volume stays protected
  and full until its epoch ends, then is superseded and wiped like any other. With `rotate_days = 0` the epoch
  never ends: only turning the ceiling off or raising `[dep_cache].generation` releases the volume.
- **Turn the ceiling off** (`[dep_cache].enabled = false`) in every provider entry on the host. The records lose
  their pairs, the next round sees every `deps` volume as superseded, and, since the ceiling required
  `mode = "act"` while rotation was on, it empties them after the grace.

With `rotate_days = 0` and `mode` not `act`, the volumes stay until an operator prunes them.

## Open questions

1. **Key every same-repository cache by pool?** Today a repository's toolcache, pnpm store and (here) dependency
   cache are shared by all its pools, so an operator cannot separate untrusted and trusted runs of one repository
   except by turning caches off for the untrusted provider entry. Recommendation: one opt-in ADR-003 amendment for
   all three kinds (`[cache].scope = "repository" | "pool"`), at the cost of colder caches and one cold start when
   a scale set's ID changes. Not a blocker for this ADR.
2. **Default `rotate_days`.** Recommendation: 30, with a minimum of 7, and rotation in the volume's identity as
   above. Shorter costs more cold starts and more shells; GitHub evicts entries unused for 7 days, but a rotation
   empties used entries too.
3. **uv-managed Pythons (`UV_PYTHON_INSTALL_DIR`).** uv locks its managed-Python directory exclusively (fact 8).
   Recommendation: if phase 0 shows `setup-uv`'s time is a Python download, put the directory in the toolcache
   volume, which already holds interpreters, not in the dependency cache.
4. **`UV_LINK_MODE`.** uv falls back to copying across mounts. Recommendation: measure in phase 0 and set `copy`
   explicitly unless `clone` proves faster and reliable on reflink hosts.
5. **More tools** (Cargo, Gradle, Maven, Yarn). Recommendation: later, one at a time, each with its concurrency
   and trust documented first.
6. **Document options (b) and (e) for operators?** Recommendation: both in [`hosts.md`](../hosts.md). (e) as the
   supported way to cut downloads, with the `allowed_env` entries and the public-upstream rule. (b) as a short
   note that names the runner patch, the 63-day update rule and the fact that it must not serve tools this feature
   covers, without support from the provider.

Follow-ups, outside this ADR: cap `[cache].generation` and `pnpm_major`, which have no length limit today, as
`[dep_cache].generation` is capped here (an ADR-003 and ADR-005 change).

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
- **`GOPROXY=file://` over a shared download directory**, mounted read-only for untrusted pools and read-write for
  trusted ones. Go verifies downloads from a file proxy against `go.sum`, so untrusted jobs could share without
  writing. It needs a writer that fills the directory in the proxy layout, which `go mod download` does not do by
  itself, and it saves no build cache. Kept for later, after open question 1.
- **A per-job overlay fork**, as Namespace does: mount the volume as an overlay's lower layer and commit the
  upper layer back only from a trusted job. The local volume driver can mount an overlay, but the commit needs a
  last-writer-wins swap under a lock and a trusted signal per job; on ext4 a copy-based fork copies the whole tree
  per job. Kept for later; it fits after open question 1 and ADR-006's attestation.
- **Attestation-driven epoch bumps.** With ADR-006's trusted-ref attestation, a job on a `dep_cache` pool that does
  not attest a trusted ref could leave a host-side mark that moves its repository to a new epoch at the next
  create, so a misrouted untrusted job's entries live only until then. It does not protect jobs running at the
  same time, and the primary control already keeps untrusted jobs off these pools. Kept as defense in depth for
  after ADR-006's attestation ships.
- **Redirecting the variables from the job-started hook for untrusted refs** through `$GITHUB_ENV` (fact 11). It
  stops only cooperative tools; hostile code writes the mounted path directly. Rejected.
- **A size cap measured with `du`.** A walk of a large module cache is slow on the disks this project targets,
  and rotation plus ADR-007's pressure handling bound growth without it. Rejected for now.

## References

- ADR-002 (runner images, entrypoint, job-started hooks, flavors), ADR-003 (cache identity, OS key,
  same-repository boundary), ADR-004 (teardown predicate, claim networks), ADR-005 (`extra_specs`, `allowed_env`,
  provider-injected environment), ADR-006 (pool keying, trusted-ref attestation, opt-in fallbacks), ADR-007
  (superseded-volume wipe, protection records, tombstones, records, rounds) and its implementation in pull request
  #111 (`internal/hostgc/protection.go`, `internal/hostgc/volumes.go`, `internal/hostgc/records.go`,
  `internal/spec/reclaim.go`, `internal/config/host_gc.go`).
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
  [`uv` `lib.rs`](https://github.com/astral-sh/uv/blob/0.13.13/crates/uv/src/lib.rs).
- pip: [caching](https://pip.pypa.io/en/stable/topics/caching/),
  [secure installs](https://pip.pypa.io/en/stable/topics/secure-installs/); 26.3
  [`network/cache.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/network/cache.py),
  [`wheel_builder.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/wheel_builder.py),
  [`operations/prepare.py`](https://github.com/pypa/pip/blob/26.3/src/pip/_internal/operations/prepare.py).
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
(phase 0); what `setup-go`'s restore does over a warm, read-only module cache (a gate case); whether uv re-checks a
cached entry against `uv.lock` hashes; whether pip's cache is safe for concurrent writers beyond its atomic
replaces, which pip does not document; whether GitHub's service sends `actions_cache_mode` to jobs that declare no
`cache-mode`; how `setup-node` and `setup-python` behave when their cache directory is a symlink or shared (gate
cases); the exact uv setting that lets an existing `uv.lock` use a proxy index, which is a preview feature; how
RunsOn, Ubicloud and Blacksmith get the runner to use their URL, which they do not document; whether the job token
can be verified by a third party, which the cache server's documentation says it does; the cost estimate for
option (b), which is arithmetic, not a measurement; whether setup-uv v5 behaves like v6, which was checked only
at v6.0.0; and BuildJet's shutdown, which is cited from a competitor's
post.
