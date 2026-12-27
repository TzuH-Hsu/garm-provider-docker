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

GARM handles GitHub authentication, scale sets and scheduling. This provider
is the small executable GARM runs to create and remove runners. Give it a
machine with Docker and you have self-hosted runners with fresh resources for
every job.

**Status:** pre-1.0, with one maintainer. The live gate runs real GitHub jobs
through GARM v0.2.1 and v0.2.2 on `linux/amd64`; see
[verification status](#verification-status). The provider creates Linux runners
for GitHub; Gitea is not supported.

## Highlights

- **A fresh set of resources for every job.** Each job gets its own bridge
  network, runner container and workspace volume, removed together when the
  job ends.
- **Docker-in-Docker only when you ask for it.** `allowed_dind_modes` defaults
  to `["none"]`, so a pool cannot get a privileged sidecar until you widen it.
- **Credentials are delivered in memory.** Just-in-time runner credentials
  arrive through a memory-backed `tmpfs`, not environment variables, and are
  never written to the container's writable layer. Pools without just-in-time
  configuration and hosts with swap have
  [exceptions](docs/how-it-works.md#credentials). The host Docker socket is
  never mounted into a job.
- **Caches that survive between jobs.** Toolcache and pnpm store volumes persist
  per repository, and are never deleted automatically.
- **An opt-in DinD image cache.** Off by default. A repository's
  `privileged-sidecar` pool can keep its Docker daemon's pulled images, and
  with `retain = "all"` its build cache, in persistent slots between jobs.
  Each slot is scrubbed of the previous job's containers, volumes and networks
  before the next job, and by default only a job on the default branch, with
  a trusted event and actor, carries state forward; any other job's slot is
  wiped. See the
  [config reference](docs/config-reference.md#dind_cache-dind-image-cache).
- **Ready-made runner images.** Ubuntu 24.04 and 26.04 images are published for
  `linux/amd64` and `linux/arm64`, with SBOM and provenance attestations.
- **No extra services.** One static binary that GARM runs when it needs it.

## Why Docker?

Pick this provider when you have one machine with Docker, you run jobs from
your own repositories, and you want fresh resources for every job without
operating a hypervisor or a cluster.

> [!WARNING]
> **Containers are not a security boundary against malicious job code.**
> Runners share the host's kernel, unlike VM-based providers. With
> `privileged-sidecar`, any job can get root on the host. Use this provider only
> for repositories whose workflows you trust, and never for public repositories
> or fork pull requests. See [Security and trust boundary](#security-and-trust-boundary).

| Provider type | What separates a job from the host | Good fit |
|---|---|---|
| **Docker container (this provider)** | Shares the host's kernel. `privileged-sidecar` gives jobs a route to the host | One machine, repositories you control |
| Kubernetes pod ([garm-provider-k8s](https://github.com/mercedes-benz/garm-provider-k8s)) | Shares the node's kernel, unless the cluster uses a sandboxed runtime | An existing Kubernetes cluster |
| VM ([LXD](https://github.com/cloudbase/garm-provider-lxd) or [Incus](https://github.com/cloudbase/garm-provider-incus) VMs, [cloud providers](https://github.com/cloudbase/garm/blob/main/doc/providers.md)) | Its own kernel, behind a hypervisor | Stronger isolation, or capacity beyond one machine |

## Quick start

You need a running [GARM](https://github.com/cloudbase/garm) with
[credentials](https://github.com/cloudbase/garm/blob/main/doc/credentials.md)
set up and your repository [added](https://github.com/cloudbase/garm/blob/main/doc/first-steps.md#3-add-a-repository),
and Docker Engine on the same Linux machine. GARM's user must be able to reach
the Docker socket, usually by [being in the `docker` group](docs/hosts.md#docker-daemon).

GARM's metadata and callback URLs must use `https`, or `http` to a loopback
address. The `http://garm.example.com` setup in GARM's own quickstarts makes
every create fail; see
[how to change the URLs](docs/troubleshooting.md#creates-fail-metadata-url-uses-cleartext-http).

**1. Install the binary.** Pick a version from the
[releases page](https://github.com/TzuH-Hsu/garm-provider-docker/releases).

```sh
VERSION=<version>   # a release tag from that page, in the form vX.Y.Z
BASE=https://github.com/TzuH-Hsu/garm-provider-docker/releases/download/$VERSION
curl -fsSLO "$BASE/garm-provider-docker_${VERSION}_linux_amd64"
curl -fsSLO "$BASE/SHA256SUMS"
sha256sum --check --ignore-missing SHA256SUMS
```

On an arm64 host, use `linux_arm64` here and below, and `--os-arch arm64` in
step 4.

Releases from v0.2.13 on also carry signed build provenance, attached as a
`.sigstore.json` file; earlier releases have none. Before you install the
binary, use the [GitHub CLI](https://cli.github.com/) to check that this
repository's release workflow built it from that version's tag:

```sh
gh attestation verify "garm-provider-docker_${VERSION}_linux_amd64" \
  --repo TzuH-Hsu/garm-provider-docker \
  --signer-workflow TzuH-Hsu/garm-provider-docker/.github/workflows/release.yml \
  --source-ref "refs/tags/${VERSION}"
```

Keep the last two flags: with `--repo` alone, the command accepts an
attestation from any workflow and any ref in the repository. The command needs
`gh auth login`. On a machine without a login, download the attestation with
`curl -fsSLO "$BASE/garm-provider-docker_${VERSION}.sigstore.json"` and add
`--bundle "garm-provider-docker_${VERSION}.sigstore.json"`. If both checks
pass, install the binary:

```sh
sudo install -D -m 0755 "garm-provider-docker_${VERSION}_linux_amd64" \
  /opt/garm/providers.d/garm-provider-docker
```

**2. Write the provider config.** A pinned runner image is the only required
setting. Everything else has a default. Look up the digest of the image with
the same tag as the binary:

```sh
docker buildx imagetools inspect "ghcr.io/tzuh-hsu/garm-runner-resolute:${VERSION}" \
  --format '{{.Manifest.Digest}}'
```

```toml
# /etc/garm/garm-provider-docker.toml
runner_image = "ghcr.io/tzuh-hsu/garm-runner-resolute@<digest>"   # the printed sha256:... value
```

Pull it now with `docker pull` and the same reference. It is about 1 GB to
download, and otherwise the first job waits for it. You can also
[check the config](docs/install.md#check-the-installed-version) without GARM.

**3. Register it in GARM's `config.toml`,** then restart GARM.
`garm-cli provider list` should then show `docker_local`.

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

**4. Create a scale set.** `<repo>` is the `owner/name` or ID of a repository
you added to GARM. `--image` and `--flavor` are required by `garm-cli` but
ignored by this provider.

```sh
garm-cli scaleset add --repo <repo> --provider-name docker_local \
  --name docker-runners --image unused --flavor unused \
  --min-idle-runners 0 --max-runners 4 \
  --os-type linux --os-arch amd64 --enabled
```

**5. Use it in a workflow** with `runs-on: docker-runners`. If no runner picks
up the job, see [Troubleshooting](docs/troubleshooting.md).

Running GARM in a container, or choosing another way to install? See
[Installation](docs/install.md).

## Security and trust boundary

**Use this provider only with repositories you control.** Do not attach public
repositories, or anything that runs workflows from fork pull requests. Runners
are containers, so they share the host's kernel.

| `dind_mode` | What job code gets | Containment |
|---|---|---|
| `none` (default) | An unprivileged container, no Docker daemon | Container isolation only |
| `privileged-sidecar` | A private Docker daemon in a privileged container | **None against malicious job code: it can get root on the host** |
| `sysbox-runc` | A private Docker daemon without `--privileged`; needs Sysbox on the host | Narrower than privileged; not covered by the live gate |

Keep these in mind too:

- A host compromise reaches every job on the host, and GARM and its GitHub
  credentials if they run there. Keep high-value secrets off this host.
- Jobs have passwordless `sudo` inside their own container, and outbound
  network access by default. Even with `[network].internal = true` they reach
  services on the host that listen on all interfaces; see
  [traffic from jobs to the host](docs/hosts.md#traffic-from-jobs-to-the-host).
- Jobs for the same repository share caches, so one job can affect a later one.
- With the opt-in DinD image cache, a pool's later jobs also see the images an
  earlier job left in its daemon. Only jobs on a trusted ref carry this state
  forward, but a trusted job can still plant an image the next one runs, so
  enable it only on pools whose jobs are all trusted.
- Runner and DinD containers have memory and CPU limits only if you
  [set them](docs/config-reference.md#cpu-limits), and never PID limits, so by
  default one job can starve the others on the host.
- Never let the host Docker daemon listen on TCP. The provider has no TLS
  client settings, so `docker_host` should be the local Unix socket.

Read [ADR-001](docs/adr/ADR-001-dind-strategy.md) before enabling DinD. To report
a vulnerability, see [SECURITY.md](SECURITY.md).

## Verification status

The [live gate](docs/live-gate.md) runs real GitHub jobs through a real GARM, and
its results are in the [recorded runs](docs/live-gate-runs.md). I also run this
provider for my own private repositories, on the first row's setup.

| Setup | Status |
|---|---|
| GARM v0.2.2, scale sets, GitHub App, `interface_version` v0.1.0, amd64, Ubuntu 26.04 image, `none` and `privileged-sidecar` | Live-tested with the assets and images of v0.4.0-rc.1, the commit of v0.4.0 |
| GARM v0.2.1, same setup | Last live-tested on a local build of the v0.2.11 code |
| Ubuntu 24.04 image, `none` | Live-tested with v0.4.0-rc.1 |
| Container jobs in `privileged-sidecar` | Live-tested with v0.4.0-rc.1 |
| CPU limits (`runner_cpus`, `dind_cpus`), `privileged-sidecar`, Ubuntu 26.04 image | Live-tested with v0.4.0-rc.1 |
| A proxy or a CA bundle set in GARM | Tested against a live Docker daemon with simulated GARM calls. Not tested with a live GARM |
| DinD image cache (`[dind_cache]`), `privileged-sidecar`, Ubuntu 26.04 image | Live-tested on local builds of the change before it was merged. Later changes to it are unit-tested only, and no published release or runner image with the cache was run. Not tested on a production pool |
| Go dependency cache (`[dep_cache]`, experimental) and cache trust tiers | Live-tested on an earlier build of the change, on arm64 with the Ubuntu 24.04 image. On amd64 it passed the live test suite with simulated jobs at the commit of v0.4.0. Not tested: a pull request from a real fork, a real Dependabot run, a real job on amd64, the Ubuntu 26.04 image. No published release or runner image with it was run |
| Host GC rounds, `[host_gc] mode = "log"` (the default) | Live-tested on a local build of the change before it was merged, on the Ubuntu 26.04 image. No published release was run, and `host-gc run` from a timer is not tested |
| Host GC rounds, `mode = "act"` (opt-in), and `hard_pressure_action = "refuse"` | Live-tested on a local build of the change before it was merged, with made-up controllers and the provider binary run by hand, including disk pressure and a full disk. The full disk was tested again with v0.2.18-rc.1. Not tested for a controller that GARM knows |
| `linux/arm64` | `v0.3.0-rc.1` passed the live gate with GARM v0.2.2 on both runner images, without DinD and with a privileged sidecar, and on a non-JIT pool with the Ubuntu 24.04 image |
| `sysbox-runc` | Unit tests only |
| Pool with non-JIT runners (`disable_jit_config`), no webhook | Live-tested with v0.4.0-rc.1 and the Ubuntu 26.04 image; GARM lists the runner as `pending` for its whole life |
| Job-started hook and `job_hooks` (`fail` and `warn` through `extra_specs`), Ubuntu 26.04 image, scale sets and a non-JIT pool | Live-tested on a local build of the change before the Go 1.27.4 update, with a locally built runner image. The hook also ran in every job of the v0.2.18-rc.1 gate |
| Pools with webhooks, `interface_version` v0.1.1 with GARM | Not tested end to end |
| GitHub Enterprise Server | Not tested; every live run used github.com |

## Compatibility

The live gate has run only on GARM v0.2.1 and v0.2.2. Use
`interface_version = "v0.1.0"` on GARM v0.2.1 and earlier. GARM v0.2.1 has a
bug in its v0.1.1 `ListInstances` wrapper, fixed by
[cloudbase/garm#878](https://github.com/cloudbase/garm/pull/878) in GARM v0.2.2.
The provider supports both interface versions. The live gate still registers
it with `v0.1.0`, also on GARM v0.2.2, so `v0.1.1` with GARM has not been tested
end to end.

On GARM v0.2.1, scale sets stall on a runner left at `pending`. The provider
narrows this by reporting runner status itself, and the upstream fix,
[cloudbase/garm#817](https://github.com/cloudbase/garm/pull/817), is in GARM
v0.2.2. See
[How it works](docs/how-it-works.md#runner-status).

## Documentation

- [How it works](docs/how-it-works.md): job resources, DinD modes, caches, runner status
- [Installation](docs/install.md): binary, images, building from source, GARM in a container,
  [upgrading](docs/install.md#upgrade) and [uninstalling](docs/install.md#uninstall)
- [Host requirements](docs/hosts.md): Docker access, filesystems, address pools, capacity
- [Troubleshooting](docs/troubleshooting.md): common errors and where the logs are
- [Configuration reference](docs/config-reference.md) and [full example](examples/config.full.toml)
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
