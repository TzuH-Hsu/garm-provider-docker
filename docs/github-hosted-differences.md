# Differences from GitHub-hosted runners

A workflow written for `ubuntu-latest` often needs small changes to run on this
project's runners. A GitHub-hosted runner is a virtual machine with many tools
preinstalled. A runner here is a container on your own machine, with a smaller
set of tools.

This page describes the [runner images](../runner-images/README.md) of v0.5.0
and later. Older images have fewer tools.

| On a GitHub-hosted runner | Here | What to do |
|---|---|---|
| Docker is ready to use | No Docker daemon by default | Use a scale set [with a DinD mode](#docker-and-services) |
| `services:` and `container:` work | They need a Docker daemon | The same |
| `systemctl` starts services | No systemd | Use [`service`](#systemd), or run the program yourself |
| `sudo sysctl` and `sudo modprobe` work | The kernel belongs to the host | [Change it on the host](#kernel-settings-and-modules) |
| Go, Java, .NET, PHP, Ruby and Rust are installed | They are not | Use [a `setup-*` action](#languages-and-tools) |
| `apt-get install` works at once | There are no package lists | Run [`apt-get update`](#installing-packages) first |
| Browsers are installed | They are not | [Install one](#browsers) in the job |
| The label selects x64 or arm64 | The host's CPU decides | Check [the architecture](#architecture) |
| A new machine for each job | A new container, but some caches stay | See [caches](#new-container-shared-caches) |
| `ImageOS` is set | It is not | Set it [for the step that needs it](#imageos) |

Some things are the same: jobs can use `sudo` without a password, `pip install`
works without a virtual environment, and commands installed with `pip`, `pipx`
or `cargo` are on `PATH`.

## Docker and services

By default a job has no Docker daemon. These fail:

- `docker` commands that need a daemon, such as `docker build`
- `services:` and `container:` in a job
- actions that run in a Docker container

To use them, the operator must
[enable a Docker-in-Docker (DinD) mode](install.md#let-jobs-use-docker) and
create a scale set for it. Read the warning there first: with
`privileged-sidecar`, any job can get root on the host. Then choose that scale
set in the workflow:

```yaml
jobs:
  test:
    runs-on: docker-runners-dind   # your scale set with a DinD mode
    services:
      postgres:
        image: postgres:18
        env:
          POSTGRES_PASSWORD: test
        ports: ["5432:5432"]
        options: >-
          --health-cmd pg_isready --health-interval 5s --health-retries 10
    steps:
      - run: psql -h 127.0.0.1 -U postgres -c 'select 1'
        env:
          PGPASSWORD: test
```

With `privileged-sidecar`, published ports are on `127.0.0.1`, as on a
GitHub-hosted runner. With `sysbox-runc` they are
[at another address](how-it-works.md#dind-modes).

Each job starts without images and pulls them again, unless the operator
[sets up a cache](dind-image-pulls.md).

`podman` is in the images, but it cannot start containers in a job.

## systemd

`systemctl` does not exist in the images. A package that you install does not
start its service. If the package has an init script, use `service`:

```yaml
- run: |
    sudo apt-get update
    sudo apt-get install -y postgresql
    sudo service postgresql start
```

If it has none, start the program in the background yourself. A database can
also run in `services:`, with a DinD mode.

## Kernel settings and modules

All runners share the host's kernel. A job cannot change its settings, load
modules, mount filesystems or create user namespaces, even with `sudo`.

> [!NOTE]
> `sudo sysctl -w vm.max_map_count=...` prints
> `ignoring: Read-only file system` but exits with 0. The step is green, and the
> value has not changed.

The operator sets the value or loads the module on the host. This changes it
for every job and for everything else on that machine.

`/dev/kvm` and `/dev/fuse` are not in the container, and the provider has no
setting to add devices. Run jobs that need them, such as an Android emulator
with hardware acceleration, on a GitHub-hosted runner or a VM.

## Languages and tools

Both images have Node.js 24 with `npm`, `npx`, `yarn`, `corepack` and `pnpm`,
Python 3, GCC, Clang, CMake, the GitHub and AWS command line tools, and
[common small tools](../runner-images/README.md#what-is-in-the-images). The
versions can differ from GitHub's and change between releases, so set the
version that your project needs:

```yaml
- uses: actions/setup-node@v7
  with:
    node-version: 24
```

These are not installed:

| Missing | Use |
|---|---|
| Go | `actions/setup-go` |
| Java | `actions/setup-java` |
| Maven, Gradle | The project's `./mvnw` or `./gradlew`. `setup-java` installs only the JDK |
| .NET | `actions/setup-dotnet` |
| PHP, Composer | `shivammathur/setup-php`, with `env: runner: self-hosted` on the step, as its documentation recommends |
| Ruby | `ruby/setup-ruby`. Its documentation lists what a self-hosted runner needs |
| Rust | `dtolnay/rust-toolchain`, which also installs `rustup` |
| `kubectl`, Helm, Terraform | `azure/setup-kubectl`, `azure/setup-helm`, `hashicorp/setup-terraform` |
| Azure and Google Cloud CLI | The vendor's action or installer |
| Homebrew | `apt-get`, or the tool's own release file |

If many jobs need the same tool, build your own image `FROM` one of these and
select it with a [flavor](config-reference.md#flavors).

## Installing packages

The images hold no package lists. Without them, `apt-get install` fails with
`Unable to locate package`. Update first, in the same step:

```yaml
- run: sudo apt-get update && sudo apt-get install -y graphviz
```

## Browsers

The images have the system libraries and fonts for headless Chrome, but no
browser. Install one in the job, for example with Playwright:

```yaml
- run: npx playwright install chromium
```

For other tools, use `browser-actions/setup-chrome`. Two container limits
matter if you start Chrome yourself:

- Chrome's sandbox needs user namespaces, which the container does not allow. If
  Chrome stops with `No usable sandbox!`, start it with `--no-sandbox`, and open
  only pages that you trust. Playwright does this by default.
- `/dev/shm` is 64 MB. Start Chrome with `--disable-dev-shm-usage`. Playwright
  and Puppeteer do this by default.

For a browser with a window, use `xvfb-run`, which is in the images.

## Architecture

The images exist for x64 (`linux/amd64`) and arm64 (`linux/arm64`). A job gets
the architecture of the host. On an arm64 host, a script that downloads an x64
binary fails, often with `Exec format error`. Choose the file by `RUNNER_ARCH`,
which is `X64` or `ARM64`:

```yaml
- run: |
    case "$RUNNER_ARCH" in
      X64) arch=amd64 ;;
      ARM64) arch=arm64 ;;
    esac
    curl -fsSLO "https://example.com/tool_linux_${arch}.tar.gz"
```

## New container, shared caches

Each job gets a new container, and it is removed after the job. Files, installed
packages and background programs do not reach the next job. Use artifacts to
pass files on, as on a GitHub-hosted runner.

By default, when the pool or scale set belongs to a repository, two directories
stay on the host and are shared by that repository's jobs:

- the tool cache, `/opt/hostedtoolcache`, where most `setup-*` actions install
- the pnpm store

Pools and scale sets of an organization or enterprise keep neither, unless you
set [`allow_org_shared`](config-reference.md).

With these caches, the first job downloads a tool, and later jobs reuse it. One
job can also affect a later one. `actions/cache` still stores its files at
GitHub, not on your machine. See [Caches](how-it-works.md#caches).

## ImageOS

GitHub's images set the variable `ImageOS`, for example to `ubuntu24`. These
images do not. Most actions do not need it. `erlef/setup-beam` stops with an
error without it, so set it on that step:

```yaml
- uses: erlef/setup-beam@v1
  env:
    ImageOS: ubuntu24   # ubuntu26 on the Resolute image
  with:
    otp-version: "27"
    elixir-version: "1.18"
```

`actions/setup-go` works without it, but its cache keys then contain
`undefined`.

## Smaller differences

- **Paths.** The workspace is under `/actions-runner/_work`, not
  `/home/runner/work`. Use `$GITHUB_WORKSPACE`, not a fixed path.
- **CPU count.** Many tools see all cores of the host, even with a
  [CPU limit](config-reference.md#cpu-limits). Set the number of parallel
  processes yourself, for example `make -j4`.
- **IPv6.** It is off in the runner. `localhost` is `127.0.0.1`, and a program that
  uses `::1` fails.
- **One workflow for both.** `runner.environment` is `self-hosted` here:

  ```yaml
  - if: runner.environment == 'self-hosted'
    run: sudo apt-get update
  ```

## Trust

GitHub builds and maintains the images of its own runners. The images here are
built on
[`myoung34/github-runner`](https://github.com/myoung34/docker-github-actions-runner),
a community image. Its version is pinned by digest, but we have not audited what
is in it. If that is not acceptable for you, use
[your own image](config-reference.md#flavors).

A container also separates a job from the host less than a virtual machine
does. Read the [security model](security-model.md) before you choose which
repositories may use these runners.
