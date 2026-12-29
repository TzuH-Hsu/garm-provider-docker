<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/logo-dark.svg">
    <img src="docs/images/logo-light.svg" alt="" width="128" height="128">
  </picture>
</p>

<h1 align="center">garm-provider-docker</h1>

<p align="center">
  Ephemeral GitHub Actions runners on a single Docker host, managed by
  <a href="https://github.com/cloudbase/garm">GARM</a>.<br>
  No Kubernetes or VMs needed.
</p>

<p align="center">
  <a href="https://github.com/TzuH-Hsu/garm-provider-docker/actions/workflows/ci.yml"><img src="https://github.com/TzuH-Hsu/garm-provider-docker/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://github.com/TzuH-Hsu/garm-provider-docker/actions/workflows/github-code-scanning/codeql"><img src="https://github.com/TzuH-Hsu/garm-provider-docker/actions/workflows/github-code-scanning/codeql/badge.svg" alt="CodeQL"></a>
  <a href="https://github.com/TzuH-Hsu/garm-provider-docker/releases/latest"><img src="https://img.shields.io/github/v/release/TzuH-Hsu/garm-provider-docker?sort=semver" alt="Latest release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/TzuH-Hsu/garm-provider-docker" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/TzuH-Hsu/garm-provider-docker" alt="License"></a>
  <a href="https://github.com/TzuH-Hsu?tab=packages&repo_name=garm-provider-docker"><img src="https://img.shields.io/badge/images-ghcr.io-blue" alt="Images on GHCR"></a>
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#why-docker">Why Docker</a> ·
  <a href="#security-and-trust-boundary">Security</a> ·
  <a href="#documentation">Docs</a>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/architecture-dark.svg">
    <img src="docs/images/architecture-light.svg" alt="GitHub sends jobs to GARM, GARM runs the provider, and the provider creates one isolated set of Docker resources per job on a single host.">
  </picture>
</p>

[GARM](https://github.com/cloudbase/garm) is an open source service that creates
and removes self-hosted GitHub Actions runners as jobs arrive. It handles GitHub
authentication, scale sets and scheduling, and calls a provider to create each
runner. This is a provider for Docker: every job gets its own container, network
and workspace on your machine, and all three are removed when the job ends. It is
one static binary that GARM runs when needed; there is no extra service.

- **For:** one Linux machine with Docker, running jobs from repositories you control.
- **Not for:** public repositories, fork pull requests, Windows or macOS jobs, or Gitea.
- **You also need:** a running GARM, v0.2.2 or newer. It can run on the same machine.

**Status:** pre-1.0, with one maintainer. The main setups are tested with real
GitHub jobs; see [verification status](#verification-status).

## Highlights

- **No idle runners.** With `--min-idle-runners 0`,
  runner containers exist only while there are jobs. Each job then waits for its
  container to start.
- **No inbound webhook.** Scale sets need only outbound HTTPS, so the machine can
  sit behind NAT.
- **Job leftovers are cleaned up.** The provider also removes what a failed create
  or a crash left behind. By default it reclaims no cache volume or image and only
  logs what it could; reclaiming them is [opt-in](#core-and-optional-features).
- **Docker-in-Docker only when you allow it.** The host's Docker socket is never
  mounted into a job.
- **Credentials are delivered in memory.** They reach the runner through a
  `tmpfs`, not environment variables or the container's writable layer, with
  [two exceptions](docs/how-it-works.md#credentials): pools without just-in-time
  configuration, and hosts with swap.
- **Caches between jobs.** Toolcache and pnpm store volumes persist per repository.
- **Ready-made runner images.** Ubuntu 24.04 and 26.04, for `linux/amd64` and
  `linux/arm64`, [signed](docs/install.md#verify-an-image), with SBOM and
  provenance attestations. They have fewer tools than GitHub-hosted runners
  ([differences](docs/github-hosted-differences.md)) and are built on a community
  image whose contents I have not audited.

## Why Docker?

> [!WARNING]
> **Containers are not a security boundary against malicious job code.**
> Runners share the host's kernel, unlike VMs. With `privileged-sidecar`, any job
> can get root on the host. Use this provider only for repositories whose
> workflows you trust, and never for public repositories or fork pull requests.
> See [Security](#security-and-trust-boundary).

| Option | What separates a job from the host | Good fit |
|---|---|---|
| **This provider** | A container on the host's kernel. `privileged-sidecar` gives jobs a route to root on the host | One machine with Docker, runners created per job |
| A plain runner container, such as [myoung34/docker-github-actions-runner](https://github.com/myoung34/docker-github-actions-runner) | A container on the host's kernel | A few runners you start yourself, without GARM. This project's images are built on it |
| [ARC](https://github.com/actions/actions-runner-controller), or GARM with [garm-provider-k8s](https://github.com/mercedes-benz/garm-provider-k8s) | A pod on the node's kernel, unless the cluster uses a sandboxed runtime | You already run Kubernetes |
| GARM with [LXD](https://github.com/cloudbase/garm-provider-lxd) or [Incus](https://github.com/cloudbase/garm-provider-incus) containers | A system container on the host's kernel | You already run LXD or Incus; both can also create VMs |
| VMs through [another GARM provider](https://github.com/cloudbase/garm/blob/main/doc/providers.md), or GitHub-hosted runners | A separate kernel, behind a hypervisor | Code you do not trust, or more capacity than one machine |

## Core and optional features

All optional features are off by default and can stay off.

| | Features |
|---|---|
| Core | Creating and removing runners, cleanup of leftovers, credential delivery, runner status, toolcache and pnpm store volumes, host GC in `log` mode |
| Optional | [Docker-in-Docker](docs/how-it-works.md#dind-modes) |
| Optional, experimental | [DinD image cache](docs/config-reference.md#dind_cache-dind-image-cache), only for pools whose jobs are all trusted; [Go dependency cache](docs/how-it-works.md#dependency-cache-experimental); [host GC in `act` mode](docs/hosts.md#host-gc-rounds), which empties superseded cache volumes and removes retired runner and DinD images |

In `log` mode, host GC keeps its records in containers that never start
(`garm-hostgc-*`, `garm-gcresult-*`, `garm-gcprobe-*` and `garm-gcprot-*` in
`docker ps -a`) and in empty volumes
([what they hold](docs/how-it-works.md#host-gc-rounds)). Set `mode = "off"` under
`[host_gc]` to stop creating them. That also stops the low-space warnings.
Containers and volumes that already exist stay until you remove them.

## Quick start

You need Docker Engine and a running GARM on the same Linux machine. GARM's user
must be able to reach the Docker socket, usually by
[being in the `docker` group](docs/hosts.md#docker-daemon). If GARM runs in a
container, read [GARM in a container](docs/install.md#garm-in-a-container) first.

Add your [GitHub credentials](https://github.com/cloudbase/garm/blob/main/doc/credentials.md)
to GARM, with permission to manage the repository's runners, and then the
repository. A scale set needs no webhook, but `garm-cli` still asks for a secret:

```sh
garm-cli repo add --owner <owner> --name <repo> \
  --credentials <credentials-name> --random-webhook-secret
```

GARM's metadata and callback URLs must use `https`, or `http` to a loopback
address. With `http://garm.example.com`, as in GARM's quickstarts,
[every create fails](docs/troubleshooting.md#creates-fail-metadata-url-uses-cleartext-http).
If GARM uses `http`, switch to loopback URLs:

```sh
garm-cli controller update \
  --metadata-url http://127.0.0.1:<port>/api/v1/metadata \
  --callback-url http://127.0.0.1:<port>/api/v1/callbacks
```

Do this only if this is GARM's only provider: the URLs apply to all of them, and
VM runners could no longer reach GARM. `<port>` is the port in GARM's
`[apiserver]` section, not a port published by its container.

**1. Install the binary.** On an arm64 host, use `linux_arm64` in this step and
`--os-arch arm64` in step 4.

```sh
# The latest release. To use another one, set VERSION to its tag.
VERSION=$(curl -fsSLI -o /dev/null -w '%{url_effective}' \
  https://github.com/TzuH-Hsu/garm-provider-docker/releases/latest | sed 's|.*/||')
BASE=https://github.com/TzuH-Hsu/garm-provider-docker/releases/download/$VERSION
curl -fsSLO "$BASE/garm-provider-docker_${VERSION}_linux_amd64"
curl -fsSLO "$BASE/SHA256SUMS"
sha256sum --check --ignore-missing SHA256SUMS
```

The checksum only catches a bad download. To check who built the binary, see
[Verify the build provenance](docs/install.md#verify-the-build-provenance) before
you install it. If the command above printed `OK`, install the binary:

```sh
sudo install -D -m 0755 "garm-provider-docker_${VERSION}_linux_amd64" \
  /opt/garm/providers.d/garm-provider-docker
```

**2. Pull the runner image and write the config.** The image is 1.0 to
1.2 GB to download. A pinned runner image is the only required setting.

```sh
docker pull "ghcr.io/tzuh-hsu/garm-runner-resolute:${VERSION}"
```

Replace `<digest>` with the whole `sha256:...` value from the `Digest:` line it
prints:

```toml
# /etc/garm/garm-provider-docker.toml
runner_image = "ghcr.io/tzuh-hsu/garm-runner-resolute@<digest>"
```

You can [check the config](docs/install.md#check-the-installed-version) without GARM.

**3. Register the provider** in GARM's `config.toml`:

```toml
[[provider]]
  name = "docker_local"
  provider_type = "external"
  description = "Single-host Docker provider"

  [provider.external]
    provider_executable = "/opt/garm/providers.d/garm-provider-docker"
    config_file = "/etc/garm/garm-provider-docker.toml"
    interface_version = "v0.1.0"
```

Restart GARM with `sudo systemctl restart garm`, or `docker restart <container>`
if it runs in a container. `garm-cli provider list` should then show `docker_local`.

**4. Create a scale set.** `garm-cli` requires `--image` and `--flavor`, but this
provider ignores them.

```sh
garm-cli scaleset add --repo <owner>/<repo> --provider-name docker_local \
  --name docker-runners --image unused --flavor unused \
  --min-idle-runners 0 --max-runners 4 \
  --os-type linux --os-arch amd64 --enabled
```

**5. Run a job.** Add this workflow to the repository's default branch and start
it from the Actions tab:

```yaml
# .github/workflows/docker-runners.yml
name: docker-runners
on: workflow_dispatch
jobs:
  test:
    runs-on: docker-runners
    steps:
      - run: echo "Hello from $(hostname)"
      - run: sleep 60
```

During the `sleep`, `docker ps` on the host shows the runner's container. The setup
works when the run turns green; the container goes away shortly after. If the job
does not start, see
[A job stays queued](docs/troubleshooting.md#a-job-stays-queued). Jobs have no
Docker daemon yet; to give them one, see
[Let jobs use Docker](docs/install.md#let-jobs-use-docker). Before you move other
workflows here, read
[Differences from GitHub-hosted runners](docs/github-hosted-differences.md).

## Security and trust boundary

**Use this provider only with repositories you control**, never with public ones or
workflows from fork pull requests.

| `dind_mode` | What job code gets | Containment |
|---|---|---|
| `none` (default) | A non-privileged container in which jobs can use `sudo` to become root. No Docker daemon | Container isolation only |
| `privileged-sidecar` | A private Docker daemon in a privileged container | **None against malicious job code: it can get root on the host** |
| `sysbox-runc` | A private Docker daemon without `--privileged`; needs Sysbox on the host | Narrower than privileged; not tested with a live GARM |

- A host compromise reaches every job, and GARM and its GitHub credentials if they
  are on that host. Keep high-value secrets off it.
- By default a job can reach the internet, your LAN and, on a cloud VM, the instance
  metadata service, which can hand out the VM's cloud credentials. With
  `[network].internal = true` it has no route to other networks, so the runner needs
  something like a proxy on the host to reach GitHub (not tested with a real
  runner). Either way, a job can reach
  [services on the host](docs/hosts.md#traffic-from-jobs-to-the-host) that listen
  on all interfaces.
- Jobs for the same repository share caches, so one job can affect a later one.
  With the DinD image cache, that includes the images the next job runs.
- Memory and CPU limits apply only if you
  [set them](docs/config-reference.md#cpu-limits), and there is no PID limit, so
  one job can starve the others.
- Never let the host's Docker daemon listen on TCP: a job that reaches it has root
  on the host. Keep `docker_host` on the local Unix socket.

See the [security model](docs/security-model.md) for each threat and what you can do
about it. Read [ADR-001](docs/adr/ADR-001-dind-strategy.md) before enabling
DinD. To report a vulnerability, see [SECURITY.md](SECURITY.md).

## Verification status

The [live gate](docs/live-gate.md) runs real GitHub jobs through a real GARM. I also
run this provider for my own private repositories.

- **Live-tested with v0.5.1**: GARM v0.2.2 on
  `linux/amd64` with `interface_version` v0.1.0; scale sets with the Ubuntu 26.04
  image, with and without `privileged-sidecar`, and with the Ubuntu 24.04 image
  without DinD only; container jobs and `services:` with the sidecar; a non-JIT pool
  without a webhook. CPU limits were last tested with v0.4.0-rc.1.
- **Live-tested only on an older version or an unreleased build:** `linux/arm64`
  (passed with v0.3.0-rc.1), GARM v0.2.1, `job_hooks`, host GC in `log` mode, and,
  on unreleased builds only, the DinD image cache and the Go dependency cache. Host
  GC in `act` mode ran only with the provider started by hand, without GARM.
- **Not tested with a live GARM:** a proxy or CA bundle set in GARM, pools with
  webhooks, `interface_version` v0.1.1, `sysbox-runc` and GitHub Enterprise Server.

Details, limits and GARM versions are in [Verification](docs/verification.md).

## Documentation

- [How it works](docs/how-it-works.md): job resources, DinD modes, caches, runner status
- [Installation](docs/install.md): binary, images, building from source, GARM in a container,
  [upgrading](docs/install.md#upgrade) and [uninstalling](docs/install.md#uninstall)
- [Host requirements](docs/hosts.md): Docker access, filesystems, address pools, capacity
- [Troubleshooting](docs/troubleshooting.md): common errors and where the logs are
- [Security model](docs/security-model.md) and [verification](docs/verification.md)
- [Configuration reference](docs/config-reference.md) and [full example](examples/config.full.toml)
- [Differences from GitHub-hosted runners](docs/github-hosted-differences.md): what to change in a workflow
- [Runner images](runner-images/README.md)
- [Image pulls in DinD jobs](docs/dind-image-pulls.md) and [package store installs](docs/package-store-installs.md)
- [GARM provider contract](docs/garm-contract.md) and [design decisions](docs/adr/README.md)
- [Changelog](CHANGELOG.md), [security policy](SECURITY.md) and [release process](RELEASING.md)

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md), and
[SUPPORT.md](SUPPORT.md) for where to ask questions.

Most of this code is written and reviewed with AI tools. I direct the design,
read the review findings and core code, test releases against a live GARM, and
decide what merges.

## License

[Apache-2.0](LICENSE)
