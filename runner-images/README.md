# Runner images

`garm-provider-docker` publishes two GitHub Actions runner images. Both are built `FROM` a digest-pinned
`myoung34/github-runner` base, carry the same package set, and replace the base image's `config.sh` entrypoint
with the shared, JIT-aware [`common/entrypoint.sh`](common/entrypoint.sh). The design is in
[ADR-002](../docs/adr/ADR-002-runner-image-and-jit-delivery.md), and the Docker-in-Docker (DinD) wait in
[ADR-001](../docs/adr/ADR-001-dind-strategy.md).

The base is a community image. Its version is pinned, but we have not audited what is in it. For what a workflow
must change when it moves from a GitHub-hosted runner, see
[Differences from GitHub-hosted runners](../docs/github-hosted-differences.md).

| Image | Ubuntu | Default compilers | Directory |
|---|---|---|---|
| `ghcr.io/tzuh-hsu/garm-runner-noble` | 24.04 (Noble) | GCC 13, LLVM 18 (`clang`, `clang-format`, `clang-tidy`) | [`noble/`](noble/README.md) |
| `ghcr.io/tzuh-hsu/garm-runner-resolute` | 26.04 (Resolute) | GCC 15, LLVM 22 (`clang`, `clang-format`, `clang-tidy`) | [`resolute/`](resolute/README.md) |

## Choosing an image

Use the Resolute image for workflows that target Ubuntu 26.04 and its toolchain (GCC 15 as the default `gcc`,
LLVM 22 for formatting and static analysis, Python 3.14). Use the Noble image for workflows that target
Ubuntu 24.04. Both are published on every release.

The provider runs one image per pool. Set the config-wide default with `runner_image`, and give pools that need the
other release a [flavor](../docs/config-reference.md#flavors) whose `runner_image` points at it. A pool selects the
flavor through `extra_specs` (`{"flavor": "resolute"}`). Pin both images by digest.

Runners on different Ubuntu releases never share a toolcache or pnpm store, because the provider keys those
volumes on the image's `garm.docker/os-release` label (`ubuntu-24.04`, `ubuntu-26.04`;
[ADR-003](../docs/adr/ADR-003-cache-keying-and-lifecycle.md)). A derived image inherits the label from its base.
An image built from another base should set it too. Otherwise its caches are keyed on its exact image digest and
start cold whenever it is rebuilt.

### Image digests

`runner_image` must be pinned by digest. Resolve the digest of a published image with
`docker buildx imagetools inspect ghcr.io/tzuh-hsu/garm-runner-noble:<tag>` (or
`skopeo inspect docker://ghcr.io/tzuh-hsu/garm-runner-noble:<tag>`), and use the multi-arch index digest it
prints, so one reference works on `linux/amd64` and `linux/arm64`. Images for both have passed the
live gate, but `linux/arm64` is not run for every release; see the [verification status](../README.md#verification-status).

## Why a custom entrypoint

`myoung34/github-runner` has no JIT (just-in-time) registration support: its entrypoint only knows
`config.sh --token`. GARM's metadata service serves JIT credentials as three files (`.runner`, `.credentials`,
`.credentials_rsaparams`) and not as a single `--jitconfig` blob. The provider fetches the files itself over
HTTPS and delivers them into the container, which never talks to GARM and never receives the instance token. The
entrypoint waits for the delivery, installs the files (or, without JIT, registers with a token) and starts the
runner.

## How credentials arrive

The provider fetches the credential files before it creates anything, creates the runner with a memory-backed tmpfs
at `/run/garm` (`mode=0700`, uid and gid 1001), starts it, and streams the files into the tmpfs with a `docker
exec` of `tar -x`. The `runner` user is uid 1001 and its own group is gid 121; the mode gives access by uid. The
last entry is a `.delivered` marker, so the entrypoint never sees a partial set. `docker cp` cannot be used,
because Docker resolves its archive paths in a view that excludes a running container's user tmpfs mounts. The
entrypoint symlinks the files from `/run/garm` into `/actions-runner` and never copies them to the writable layer.
They are not in the image or in `docker inspect` output, and they reach the host's disk only if the host swaps the
tmpfs out, so encrypt or disable swap there. Without JIT, `config.sh` writes the files to the writable layer first,
and the entrypoint moves them to the tmpfs right after it succeeds. The job's user can read them, since they are
its own runner's credentials. The registration token that non-JIT pools receive is the exception: it is not scoped
to one runner, so the entrypoint deletes it as soon as it has read it, before `config.sh` runs and before any job
starts.

## Environment contract

Always set by the provider:

| Variable | Purpose |
|---|---|
| `JIT_CONFIG_ENABLED` | `true` or `false`. Selects the JIT or non-JIT path. |
| `RUNNER_WORKDIR` | The job work directory. The entrypoint creates and chowns it. |
| `GITHUB_URL` | The GitHub base URL. Informational with JIT, and the host part of the registration URL without it. |
| `DISABLE_RUNNER_UPDATE` | Always `true`. |
| `DOCKER_HOST`, `DOCKER_SOCK_GID` | DinD modes only. `DOCKER_HOST` starts the Docker readiness wait. `DOCKER_SOCK_GID` (fixed at `2000`) is the group the entrypoint adds the `runner` user to, so an unprivileged `docker` call reaches the sidecar's socket. Unset in `none` mode. |
| `RUNNER_TOOL_CACHE` | Set whenever `[cache].enabled` is true. The entrypoint creates and chowns the directory before dropping privileges. |
| `npm_config_store_dir`, `pnpm_config_store_dir` | The same path, only when a persistent pnpm store is mounted. pnpm 10 and earlier read the first name and pnpm 11 the second, and each ignores the other. |
| `npm_config_cache_dir`, `pnpm_config_cache_dir` | `<pnpm store path>/metadata-cache`, set exactly when the two store variables are. See [`package-store-installs.md`](../docs/package-store-installs.md#the-pnpm-metadata-cache). |
| `GARM_DIAG_DIR` | Set when a diagnostic-logs volume is mounted, so the entrypoint owns that directory before dropping privileges. |
| `GARM_EXTERNALS_SEEDED_MARKER` | Set only when the shared externals volume is mounted. The entrypoint waits for this marker before it starts the runner. |
| `GARM_JOB_HOOKS` | Always set: `fail`, `warn` or `off`, from the `job_hooks` setting. Read by the [job-started hook](#job-started-hook), not by the entrypoint. |
| `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, and the same in lower case | Set when the pool or scale set has a proxy in GARM. The DinD sidecar gets them too. See [A proxy for the runners](../docs/config-reference.md#a-proxy-for-the-runners). |

With npm 11, the `npm_config_` names make every npm or npx call print a harmless "Unknown env config" warning.

With JIT the provider sets nothing else. GARM bakes the runner's name, labels, group and ephemeral flag into the
credential files, so `RUNNER_ORG`, `RUNNER_REPO`, `RUNNER_ENTERPRISE`, `RUNNER_GROUP`, `RUNNER_NAME`,
`RUNNER_LABELS`, `RUNNER_NO_DEFAULT_LABELS` and `RUNNER_EPHEMERAL` are never set. Without JIT (pools with
`disable_jit_config`) the provider also sets whichever of `RUNNER_ORG`, `RUNNER_REPO` and `RUNNER_ENTERPRISE`
applies, plus `RUNNER_GROUP`, `RUNNER_NAME`, `RUNNER_LABELS`, `RUNNER_NO_DEFAULT_LABELS` and `RUNNER_EPHEMERAL`, all
consumed by `config.sh`. The instance token, the metadata URL and the callback URL are never in the container.

Entrypoint tuning, not part of the provider's contract:

| Variable | Default | Purpose |
|---|---|---|
| `GARM_CRED_WAIT_SECONDS` | `120` | How long to wait for the `.delivered` marker. |
| `WAIT_FOR_DOCKER_SECONDS` | `120` | How long to wait for the Docker daemon, in DinD modes. |
| `GARM_EXTERNALS_WAIT_SECONDS` | `600` | How long to wait for the externals marker. On a warm volume it is already there. |
| `UV_CACHE_DIR` | `<work directory>/.uv-cache` | uv's cache, on the job's workspace volume so that uv can hard-link or clone instead of copying. A value from the image, the pool or the workflow wins. See [`package-store-installs.md`](../docs/package-store-installs.md#uv). |
| `RUN_AS_ROOT` | unset | `true` runs the runner, and so the job, as root. If unset and `gosu` is missing, the entrypoint refuses to start. `extra_specs` cannot set it. |

## Entrypoint steps

1. **Waits.** Wait for `/run/garm/.delivered`, and in DinD modes (`DOCKER_HOST` set) poll `docker info` at the same
   time. If either fails the other is stopped. Then install the CA bundle set in GARM, if there is one
   ([A private certificate authority](#a-private-certificate-authority)).
2. **Root preparation.** Raise the open-file soft limit to 65536 or the hard limit, whichever is lower (best
   effort). Add the `runner` user to the DinD socket group. Create and chown the mounted cache and diagnostic
   directories, which a fresh named volume mounts as root-owned. Each step does nothing when its variable is unset.
   When the provider mounted a dependency cache (`GARM_DEP_CACHE_DIR`), hand that directory to the runner user
   only if it is a mount point and not a symlink; otherwise print a warning and go on. Then write the provider's
   dependency cache settings (`GARM_DEP_CACHE_DIR`, `_TOOLS`, `_TIER`, `_UNTRUSTED`, `_TRUSTED_EVENTS`,
   `_UNTRUSTED_ACTORS`) to `/etc/garm/dep-cache.conf`, root-owned, mode `0444`, in a root-owned `0755` directory, on
   every runner, with empty values when there is no dependency cache. A value with a line break, or a file that
   cannot be written, stops the entrypoint: the job-started hook ends every job without this file.
3. **Install credentials.**
   - With JIT, link `/actions-runner/.runner`, `.credentials` and `.credentials_rsaparams` to the tmpfs files. Run
     no `config.sh`.
   - Without JIT, first read `/run/garm/registration-token` and delete it, before any other step. The entrypoint
     fails if the token is missing, empty or unreadable, or if the file cannot be removed. Then run
     `./config.sh --unattended --ephemeral --disableupdate --url ... --name ...` as the runner user through `gosu`,
     with the token in that process's environment (`ACTIONS_RUNNER_INPUT_TOKEN`), and only after it succeeds move
     the generated files onto the tmpfs and replace them with symlinks. Linking before `config.sh` would leave
     dangling links, and the runner's `configure` step crashes on one (`FileNotFoundException`, exit 134). A trap
     removes credential files and the registration token if the read or `config.sh` fails. In the live gate of
     `v0.4.0-rc.1` this path ran in a real GARM pool with the Ubuntu 26.04 image, and the token was not passed as
     `--token` (see [recorded runs](../docs/live-gate-runs.md)).
4. **uv cache.** Set `UV_CACHE_DIR` to `.uv-cache` in the work directory, unless it already has a value.
5. **Externals wait.** If `GARM_EXTERNALS_SEEDED_MARKER` is set, wait for it, so the runner never starts on a
   half-seeded externals tree.
6. **Start.** Drop to the `runner` user with `gosu` and `exec ./run.sh` in the foreground, so it receives signals.
   The runner and its job steps get the tool directories in the user's home first on `PATH`
   ([Settings copied from GitHub's images](#settings-copied-from-githubs-images)); with `RUN_AS_ROOT=true` they do not.
   Without `gosu` and without `RUN_AS_ROOT`, the entrypoint exits with an error and does not run as root.

The script never echoes credential contents.

## What is in the images

**Jobs have passwordless sudo.** The `myoung34/github-runner` bases ship `%sudo ALL=(ALL) NOPASSWD: ALL` and put
the `runner` user in the `sudo` group, and the provider sets no `no-new-privileges`, so a job can run `sudo` as root
inside its own container, as on GitHub-hosted runners. The container is unprivileged and has no host socket in
`none` mode, but a job in a DinD mode also reaches a root-equivalent daemon
([ADR-001](../docs/adr/ADR-001-dind-strategy.md)). To remove sudo, use a derived image without the rule.
Installing system packages on every job is slow anyway. The policy:

- **Languages and toolchains** come from the `setup-*` actions at job time, through the toolcache. The images have
  one version of Python and of Node.js (24), because many workflows call `python` or `npm` without a setup step.
  Use `setup-python` or `setup-node` when a project needs a certain version.
- **Commonly needed apt-level dependencies live in the images.** They do not mirror GitHub-hosted runner images and
  carry only the system packages ordinary jobs assume.
- **Single-binary tools a job installs itself go into `/usr/local`.** CI scripts written for GitHub-hosted runners
  install pinned tools into `/usr/local/bin` and `/usr/local/lib` and use `sudo` only when those are not
  writable. Both directories are owned by the runner user, so such scripts work without root, and in a derived
  image without sudo. Only the two directories change owner, not the files the base ships in them, and each
  runner container serves one job and is removed with its writable layer.
- **Unusual needs get a derived image**, selected through a flavor: `FROM` one of these images, `apt-get install`
  what the repository needs, publish it, and point a flavor at it.

Already in the `myoung34/github-runner` bases, among others: `git`, `git-lfs`, `gh`, `curl`, `wget`, `jq`, `yq`,
`zip`, `unzip`, `xz-utils`, `zstd`, `bzip2`, `rsync`, `openssh-client`, `gnupg`, `build-essential` (gcc, g++, make,
libc6-dev), `libssl-dev`, `pkg-config`, `python3` with `venv` and `pip`, `perl`, `patch`, `tzdata`, `locales`, the
AWS CLI, Node and the Docker CLI with Compose. Both images add the following, for both `linux/amd64` and
`linux/arm64`:

| Packages | Why |
|---|---|
| `libnss3`, `libnspr4`, `libatk1.0-0t64`, `libatk-bridge2.0-0t64`, `libatspi2.0-0t64`, `libcups2t64`, `libdbus-1-3`, `libgbm1`, `libxkbcommon0`, `libasound2t64`, `libcairo2`, `libpango-1.0-0`, `libx11-6`, `libxcb1`, `libxext6`, `libxfixes3`, `libxcomposite1`, `libxdamage1`, `libxrandr2` | The shared libraries a headless Chrome or Chromium for Testing links against. Puppeteer, Playwright and Lighthouse CI download a browser at job time but not its system libraries. This is the set `ldd` reports as missing for Chrome for Testing on the Noble base, which matches Puppeteer's Debian and Ubuntu list. `libgbm1` brings Mesa and its own LLVM runtime. |
| `fontconfig`, `fonts-liberation`, `fonts-noto-color-emoji` | A minimal font set so headless pages render text and emoji (screenshots, visual tests, PDF output). It is not a full CJK or symbol font set. |
| `7zip`, `acl`, `aria2`, `autoconf`, `automake`, `bc`, `bind9-dnsutils`, `bison`, `brotli`, `dbus-bin`, `dbus-daemon`, `fakeroot`, `flex`, `ftp`, `gnupg2`, `iproute2`, `iputils-ping`, `less`, `libnss3-tools`, `libtool`, `lsof`, `lz4`, `m4`, `net-tools`, `netcat-openbsd`, `parallel`, `patchelf`, `pigz`, `rpm`, `shellcheck`, `sqlite3`, `sshpass`, `swig`, `telnet`, `texinfo`, `time`, `tree`, `upx-ucl`, `xxd`, `yamllint`, `zsync` | Small command-line tools that workflows written for GitHub-hosted runners call without installing them. |
| `xvfb`, `xauth` | A virtual display, so `xvfb-run` and `Xvfb` can run programs that need a screen. |
| `python3-dev`, `default-libmysqlclient-dev`, `libbz2-dev`, `libexpat1-dev`, `libffi-dev`, `libgdbm-dev`, `libgmp-dev`, `libicu-dev`, `liblzma-dev`, `libncurses-dev`, `libreadline-dev`, `libsqlite3-dev`, `libxml2-dev`, `libxslt1-dev`, `uuid-dev` | Headers and libraries that native Python, Node.js and Ruby extensions build against. |
| `postgresql-client`, `default-mysql-client` | `psql`, `pg_dump`, `mysql` and `mysqldump`, to talk to a database in a service container. |
| `file` | Not in the bases. Build and packaging scripts call it. |
| `pipx` | CI scripts install Python CLI tools with it into `~/.local/bin`, which is on a job's `PATH`. |
| `python-is-python3` | The `python` command, which is the system's Python 3. |
| `clang-<N>`, `clang-format-<N>`, `clang-tidy-<N>` | The Clang compiler, C and C++ formatting and static analysis, LLVM 18 on Noble and LLVM 22 on Resolute. The unversioned names, `clang++` included, point at them through `update-alternatives`, as on GitHub-hosted images. `cc` and `c++` stay GCC. About 300 MB per image for the LLVM libraries `clang-tidy` needs. |
| `cmake`, `ninja-build` | GitHub-hosted images carry both. Repositories that pin their own versions install them into `/usr/local`, which comes before `/usr/bin` on `PATH`. About 50 MB. |

**Git LFS.** The bases ship `git-lfs` but do not register its filters. Both images run
`git lfs install --system`, as GitHub-hosted images do, so `git lfs pull` works in any repository a job clones
without a per-repository `git lfs install`.

**No servers.** The database packages are clients only, and none of the packages above starts or enables a server.
The `dbus` commands are there without the system bus service, and the units of `sysstat`, which `parallel` depends
on, are switched off. Run a database as a service container or with `docker run`, which needs a DinD mode.

Not added: a browser, ImageMagick, `kubectl`, `helm`, a newer `git` than the Ubuntu release has, and LLVM releases
that are not in the Ubuntu archive of that release (no third-party apt repositories).

**Open-file limit.** Docker starts containers with a soft limit of 1024 open files, and a GitHub-hosted runner
gives jobs about 65536. The entrypoint raises the soft limit to 65536 (clamped to the hard limit) as root, before
the `gosu` drop, so `run.sh` and every step inherit it. A runner already at or above the target is left alone. It
is done in the entrypoint and not as a `HostConfig.Ulimits` entry so that images built `FROM` these also get it.

**Node.js.** Both images have Node.js 24 with `npm`, `npx`, `corepack` and `yarn` 1, so `npm ci`, `yarn` and
`pnpm install` work in a job without a setup step. The files come from the Docker Official Image `node`, pinned by
digest on a `FROM` line of each Dockerfile. That image's build checks the signatures of the Node.js and Yarn
releases. Renovate proposes new 24.x releases for both Dockerfiles in one pull request. A new major is changed by
hand, on both `FROM` lines and in `common/build/check-tools.sh`.

Node.js is in `/usr/local`, so it comes before the base image's own Node in `/usr/bin` (18 on Noble, 22 on
Resolute), which stays there. `actions/setup-node` puts the version it installs first on `PATH`, so it still wins.
The runner user owns `/usr/local/lib/node_modules`, so `npm install -g` works without `sudo` and can replace the
packages the image ships. It is not in the toolcache: a persistent toolcache volume would hide it.

Images up to `v0.4.1` had Node 18 (Noble) or 22 (Resolute) as `node`, and no `npm`, `npx` or `yarn`. A job that
needs the older version sets it up with `actions/setup-node`.

**pnpm.** The `myoung34/github-runner` bases do not ship `pnpm`, so the provider's persistent pnpm store would be
unused. Both images install a pinned pnpm (`ARG PNPM_VERSION`, default `9.15.9`): the registry tarball is extracted
to `/opt/pnpm`. The `pnpm` command ([`common/commands/pnpm`](common/commands/pnpm)) runs it with the first Node.js on `PATH`, so
after `actions/setup-node` with that version. pnpm keeps compiled addons in its store by Node.js version, and with
another Node.js a later job would get addons it cannot load. With a Node.js older than 18.12, which this pnpm does not
support, it runs with the image's own and does not keep the addons. `pnpm/action-setup` puts its own pnpm first on
`PATH`, so it still wins. The pnpm **major** version must match the provider's `[cache].pnpm_major` (default `9`),
because the store layout is tied to it. When you change one, change the other.

The build checks the tarball against `ARG PNPM_INTEGRITY` before it extracts it, and fails on a mismatch. A
version bump therefore changes both arguments, in both Dockerfiles; no bot does it. The same goes for a build
with `--build-arg PNPM_VERSION=...`. Take the hash from the registry:

```sh
curl -fsSL https://registry.npmjs.org/pnpm/<version> | jq -r .dist.integrity
```

Then confirm it another way. For example, in an empty directory, `npm install --ignore-scripts pnpm@<version>`
followed by `npm audit signatures` checks the registry's signature over that hash, which
`package-lock.json` records.

**The runner's own Node.** The `actions/runner` release bundles a Node (24 since runner 2.339.0) in
`/actions-runner/externals` to run JavaScript actions, and npm with it. Some actions call that npm:
`pnpm/action-setup` v6 does when the job has not set up Node.js before it. The `myoung34/github-runner` bases delete
`npm`, `npx` and `corepack` there, so both images put `npm` and `npx` back, in the version that Node release ships
(`ARG NPM_VERSION`, checked against `ARG NPM_INTEGRITY` like pnpm). When the base brings a new Node 24, look up its
npm version in <https://nodejs.org/dist/index.json> and change both arguments in both Dockerfiles. This npm is not on
a job's `PATH`: a job gets the `npm` in `/usr/local/bin`, and so does `pnpm/action-setup` v6.

**Tool check.** The last build step runs [`common/build/check-tools.sh`](common/build/check-tools.sh), which fails the
build when a tool listed above is missing, or when `npm`, `yarn`, `pnpm` or the bundled npm cannot install a
package. When you add a tool to the images, add it there.

**Dependency cache (experimental).** Both images carry the label `garm.docker/dep-cache=1`, which tells the
provider the image can take a per-repository dependency cache, and create `/opt/dep-cache` owned by the runner
user as its default mount point. The label also promises the stock `dep-cache.sh` and job-started dispatcher,
which hold the trust gate: a derived image that keeps the label keeps both. An image without the label never gets the cache: the
provider logs `reason=image_label` and starts the runner without it
([config reference](../docs/config-reference.md#dep_cache-dependency-cache-experimental)).

### Settings copied from GitHub's images

Workflows written for GitHub-hosted runners rely on these. Both images have them:

| Setting | Effect |
|---|---|
| `/etc/pip.conf` with `break-system-packages = true` | `pip install` works without a virtual environment. Without it, both Ubuntu releases refuse with `externally-managed-environment`. A job can overwrite Python packages that Ubuntu installed, but only in its own container. |
| `/etc/apt/apt.conf.d/90assumeyes` | `apt` and `apt-get` do not ask for confirmation. The package lists are not in the image, so a job still runs `sudo apt-get update` before it installs something. |
| `~/.local/bin`, `~/.cargo/bin` and `~/.dotnet/tools` first on `PATH` | A command that a job installs with `pip`, `pipx`, `cargo install` or `dotnet tool install --global` is found in the next step. |
| `/etc/ssh/ssh_known_hosts` with GitHub's host keys | `git clone git@github.com:...` does not stop at `Host key verification failed`. The job still needs its own SSH key. |

The entrypoint adds the three directories, for the `runner` user only. They are not in the image's `PATH`, because a
job can write to them and root must not look for commands there. `sudo` uses its own `secure_path`, so it does not
find a tool in them by name either.

**GitHub's SSH host keys.** [`common/etc/ssh_known_hosts`](common/etc/ssh_known_hosts) holds the keys that GitHub
publishes, and the tool check compares their fingerprints with the ones in
[GitHub's documentation](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/githubs-ssh-key-fingerprints).
No bot updates them. When GitHub changes a key, replace the lines in that file with the output of

```sh
curl -fsSL https://api.github.com/meta | jq -r '.ssh_keys[] | "github.com " + .'
```

and copy the new fingerprints from the documentation, not from that output, into
[`common/build/check-tools.sh`](common/build/check-tools.sh). Do not use `ssh-keyscan`: it trusts whatever answers.

## Job-started hook

A job can leave a directory that the provider persists (the pnpm store, the toolcache) in a state that makes
later jobs of the same repository pass without doing their work. The images set
`ACTIONS_RUNNER_HOOK_JOB_STARTED=/opt/garm/hooks/job-started.sh`, so the runner runs that script before the first
step of every job and shows its output in the job log. The script is a dispatcher: it runs every
`/opt/garm/hooks/job-started.d/*.sh` in name order, each as `bash <file>` under a 30 second timeout, and then decides what the job
does. The hook files are root-owned `0755`,
so a job cannot replace them. The step costs a few milliseconds when nothing is wrong.

The shipped check is `10-pnpm-store.sh`. It reads the store from `pnpm_config_store_dir` (else
`npm_config_store_dir`), does nothing if that is unset or not a directory, and reports damage if the store holds a
0-byte pnpm binary, the state that `pnpm/action-setup` before v6.1.0 can leave behind
([`package-store-installs.md`](../docs/package-store-installs.md#pnpm-switching-its-own-version-pnpm-11-before-1122)).

**What happens on damage: `GARM_JOB_HOOKS`.** The provider sets this variable on every runner from the `job_hooks` setting (provider config, overridable per pool in `extra_specs`; [config reference](../docs/config-reference.md#job-hooks-job_hooks)).

| Value | Effect |
|---|---|
| `fail` (default; also unset or empty) | Each finding is printed as an error annotation. After all checks have run, the hook exits 1. "Set up runner" fails and the job is red. Its steps are skipped, except those the runner also runs in a failed job: steps with `if: always()` or `if: failure()`, and the `pre:` scripts of actions. |
| `warn` | Each finding is printed as a warning annotation, and the job runs. |
| `off` | No check runs. |

An unknown value acts as `fail` and prints a warning that names the value, so a typo cannot switch the checks off quietly. An image built on these, or a runner started without the provider, can set `GARM_JOB_HOOKS` itself (for example with an `ENV` line) and gets the same behaviour. `extra_env` cannot set it, because the `GARM_` prefix is reserved.

**The drop-in contract.** A check is a file named `NN-name.sh` in `job-started.d/`, run as
`bash --noprofile --norc <file>` as the runner user, with the job's environment minus `GITHUB_ENV` and
`GITHUB_PATH`, so a check cannot change later steps' environment.

| Exit status | Meaning |
|---|---|
| `0` | Nothing wrong, or nothing to check. Anything the check printed is discarded. |
| `10` | Damage detected. The check prints a plain message on stdout: what is wrong, why it matters and how to fix it. |
| anything else, or a timeout (30 s) | The check itself malfunctioned. The dispatcher prints a `::warning::` that names the check, ignores the result and continues, so a buggy check cannot fail every job. |

**A check prints a plain message, never a workflow command.** The dispatcher owns the annotation level. It reads what the check printed (stdout and stderr, at most 4 KiB, longer output is cut and marked), and for exit status `10` it prints one annotation named after the file (`10-pnpm-store.sh` becomes the title "Job-started check failed: pnpm-store"). The annotation is an error in `fail` mode and a warning in `warn` mode, so a job that carries on never shows a failure-level annotation. The message is escaped (`%`, carriage return and line feed, and `:` and `,` in the title) and only ever printed inside that annotation, so a check cannot start a workflow command of its own (`::set-env`, `::add-mask`, ...), even by accident. Write the message as one short paragraph.

The runner executes the dispatcher as `bash --noprofile --norc -e -o pipefail <file>` and ignores its shebang. The
dispatcher guards its own commands for that. A check should stay read-only, cheap and silent when nothing is
wrong, and should treat a missing directory as "nothing to check". Keep every check's output to what the
developer reading the job log needs.

**The DinD image cache trust hook.** `slot-trust.sh` sits next to the dispatcher, outside `job-started.d/`, and the
dispatcher runs it before any check and whatever `GARM_JOB_HOOKS` says. It does nothing unless the provider
delivered a request to `/var/tmp/garm-slot-trust/request`, which only happens for a runner whose DinD sidecar uses
a cached slot under `[dind_cache].untrusted = "wipe"`. It then deletes the request, decides whether the job runs on
a trusted ref, and writes a signed attestation that the provider reads at teardown
([ADR-006](../docs/adr/ADR-006-dind-image-cache.md#amendments)). It needs `openssl` or `python3` to sign, and `jq`
or `python3` to read the event payload. It prints one plain line and never fails the job. An image without it
never attests, so the slot is wiped before every job. This is defense in depth, not a boundary.

**The dependency cache trust gate and pre-check (experimental).** `dep-cache.sh` also sits next to the
dispatcher, and the dispatcher runs it before any check and whatever `GARM_JOB_HOOKS` says: `dep-cache.sh gate`
first of all, under a 30 second timeout, and `dep-cache.sh precheck` after `slot-trust.sh`, under one of 10 seconds.
Both read their settings only from `/etc/garm/dep-cache.conf`, which the entrypoint wrote
as root before the runner started, never from the environment. The file must be a regular file owned by root that
no one else can write, in a directory no one else can write, at most 8 KiB, with the header `garm-dep-cache v1` and
exactly the six `key=value` lines in order, each value in its charset; otherwise the dispatcher ends the job at
once with a `Dependency cache trust gate` annotation that names the file, whether or not the runner has a
dependency cache. With no mount point in the file, `dep-cache.sh` does nothing
([config reference](../docs/config-reference.md#dep_cache-dependency-cache-experimental)).

First comes the trust gate. Unless the file's tier is `untrusted` or its mode is `allow`, the job must have an event
in the file's `trusted_events` and in the image's own list (`push`, `schedule`, `workflow_dispatch`,
`merge_group`, `release`, `repository_dispatch`, `pull_request`, `pull_request_review`,
`pull_request_review_comment`), an actor and a triggering actor outside `untrusted_actors` (compared without regard to case), and a readable event
payload. For `pull_request`, `pull_request_review` and `pull_request_review_comment` the payload must carry a
`pull_request` object, and whenever it carries one, its head repository must be the repository itself. It reads the
payload with `jq` or `python3` under a fixed `PATH`. The `GITHUB_*` variables it checks are set by the runner from
the job's `github` context; a workflow's `env:` does not reach the hook. An untrusted job makes it exit `20` with one
line, `Dependency cache: untrusted <reason>` (`config`, `event`, `actor`, `fork` or `payload`). While the gate is
active the dispatcher lets the job run only on exit `0`: exit `20`, a timeout, a crash, any other status, or a
missing `dep-cache.sh` prints one `::error title=Dependency cache trust gate::` annotation from a fixed template and
ends the job before any check.

Ending the job takes more than a non-zero exit. The runner treats the hook as an ordinary step, and after it fails
still runs every step whose condition holds: `if: always()` steps and the `pre:` scripts of actions. So the dispatcher
looks up its ancestors in `/proc` and, before it does anything else, stops everything between itself and
`Runner.Listener` with `SIGSTOP`; that is `Runner.Worker`, which would run the steps. When the gate lets the job pass, the
dispatcher runs `slot-trust.sh` and then continues them. When it does not, the dispatcher kills them and exits only when
they are dead. `Runner.Listener` then reports the job as failed, with the annotation's text, which the dispatcher also
wrote to the Worker's stderr, and exits as after any job. So once the hook has stopped the Worker, no step of a refused
job runs. If the dispatcher itself is killed after that, before it has continued the Worker, the Worker stays stopped,
and the job looks busy until it is cancelled or times out; no step runs either. On a runner whose settings file says
that there is no gate, the dispatcher does not stop the Worker.

An image that starts the runner another way must keep these two process names and run the hook as the runner's own user:
without a `Runner.Listener` above it the dispatcher stops and kills the topmost `Runner.Worker` above it, and without
either every ancestor but PID 1, so that the container ends and GitHub shows a runner that lost contact instead of the
reason.

Do not set `ACTIONS_RUNNER_HOOK_JOB_STARTED` in `/actions-runner/.env` in an image for a pool with `dep_cache`, not even
in a comment. The runner applies that file over the container's variables, which would replace this hook, so on a runner
with a dependency cache the entrypoint exits with an error that names the file. It does the same when the file holds a
NUL byte, as UTF-16 text does, because it cannot check such a file.

Then the pre-check. For Go it creates `go/mod` and `go/build` under the mount; if one is a symlink, not a directory,
not owned by the runner user, not readable, writable and searchable by it, or holds another user's entries where Go
writes (a step ran `sudo -E go`), it points that job's `GOMODCACHE` and `GOCACHE` at
`$RUNNER_TEMP/garm-dep-cache/go/` through `$GITHUB_ENV`, and the dispatcher prints one fixed warning annotation. The
owner search has a time limit, past which the cache counts as healthy. It is the only hook code that
receives `GITHUB_ENV`, and it writes only those two names, each to a directory under `$RUNNER_TEMP`; a unit test
pins this. The pre-check never fails the job. On a timeout the dispatcher prints
`Dependency cache: pre-check timed out; tools run on the volume unchecked`, whether the gate is on or off.

**Adding a check in a derived image.** Copy a file into the directory, root-owned and not writable by the runner
user, and leave the rest of the hook in place:

```dockerfile
FROM ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:...
COPY --chmod=0755 20-my-check.sh /opt/garm/hooks/job-started.d/20-my-check.sh
```

**Replacing the hook.** The path in `ACTIONS_RUNNER_HOOK_JOB_STARTED` must end in `.sh`, `.ps1` or `.js`. A value in
the container's environment (an `ENV` line in a derived image, or a name the operator allowlists in
`extra_env`) replaces ours, and then neither the dispatcher nor the pnpm check runs, unless your hook calls them. Such a runner
also gets no [dependency cache](../docs/config-reference.md#dep_cache-dependency-cache-experimental), even when your
hook calls the dispatcher, because the provider cannot see that the trust gate still runs. To add a check and keep
the cache, use a drop-in.
An image built from another base does not carry the hook until it copies `common/hooks/` and sets the variable.

## A private certificate authority

When GARM has a CA bundle, for the controller or for a set of credentials, the
provider uses it for its own requests and hands it to the runner. The
entrypoint installs it in the system's certificate store before the runner
connects to GitHub, so jobs trust it too. It also sets `NODE_EXTRA_CA_CERTS`,
because Node.js, which runs JavaScript actions, does not read the system store.
A value that the image sets for that variable stays. If the bundle cannot be
installed, the log has a warning and the runner starts without it.

Only certificates are handed over, up to 1 MiB: every job can read them, so
anything else in the bundle, such as a private key, stays with the provider. A
tool that brings its own list of CAs, such as Python's `requests`, still needs
its own setting.

This needs a runner image that is newer than v0.3.0. With an older one, or to
trust a CA that GARM does not know, build an image that has it:

```dockerfile
FROM ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:...
COPY my-ca.crt /usr/local/share/ca-certificates/my-ca.crt
RUN update-ca-certificates
ENV NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/my-ca.crt
```

The file must be PEM and its name must end in `.crt`. Push the image to a
registry the Docker host can pull from and set it as `runner_image`, pinned by
digest.

GARM's bundle does not reach two places:

- **A container job** uses its own image, which needs the CA.
- **Pulls inside DinD.** Add the CA to a copy of the `dind_image` in the same way
  (`docker:dind` is Alpine and has `update-ca-certificates`), or, for one
  registry, put it at `/etc/docker/certs.d/<host>/ca.crt` in that image.

## Build

The build context is this directory, so both Dockerfiles can copy the shared entrypoint from `common/`:

```sh
docker build -t garm-runner-noble:dev    -f runner-images/noble/Dockerfile    runner-images
docker build -t garm-runner-resolute:dev -f runner-images/resolute/Dockerfile runner-images
```

`docker build runner-images/noble` on its own does not work, because that context lacks `common/entrypoint.sh`.
