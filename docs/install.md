# Installation

GARM runs a provider by executing a file on disk, so whichever method you use,
the goal is the same: put the binary at the path set in `provider_executable`.

Each `vX.Y.Z` tag publishes:

- static `linux/amd64` and `linux/arm64` binaries with a `SHA256SUMS` file, on
  the [releases page](https://github.com/TzuH-Hsu/garm-provider-docker/releases)
- from v0.2.13 on, a signed build provenance attestation for those binaries,
  attached as `garm-provider-docker_<tag>.sigstore.json`
  ([how to check it](#verify-the-build-provenance))
- `ghcr.io/tzuh-hsu/garm-provider-docker`, which carries the binary
- `ghcr.io/tzuh-hsu/garm-runner-noble` (Ubuntu 24.04) and
  `ghcr.io/tzuh-hsu/garm-runner-resolute` (Ubuntu 26.04)

Images are multi-arch, with SBOM and provenance attestations, and tagged
`:<tag>`. `:latest` moves only when the tag's GitHub Release becomes a full
release. From v0.5.0 on, the images are also signed
([how to check them](#verify-an-image)).

Both architectures have passed the live gate, but `linux/arm64` is not run for
every release. See the README's
[verification status](../README.md#verification-status).

## From the release page

See the README's [quick start](../README.md#quick-start).

### Verify the build provenance

`SHA256SUMS` comes from the same release as the binary, so it catches a bad
download but does not prove who built the file. Releases from v0.2.13 on also
carry signed build provenance; earlier releases have none. Before you install
the binary, use the [GitHub CLI](https://cli.github.com/) to check that this
repository's release workflow built it from that version's tag. `VERSION` is the
release tag, and the file is the one you downloaded (`linux_arm64` on an arm64
host):

```sh
gh attestation verify "garm-provider-docker_${VERSION}_linux_amd64" \
  --repo TzuH-Hsu/garm-provider-docker \
  --signer-workflow TzuH-Hsu/garm-provider-docker/.github/workflows/release.yml \
  --source-ref "refs/tags/${VERSION}"
```

Keep the last two flags: with `--repo` alone, the command accepts an attestation
from any workflow and any ref in the repository.

The command needs `gh auth login`. On a machine without a login, download the
attestation and add
`--bundle "garm-provider-docker_${VERSION}.sigstore.json"` to the command:

```sh
curl -fsSLO "https://github.com/TzuH-Hsu/garm-provider-docker/releases/download/${VERSION}/garm-provider-docker_${VERSION}.sigstore.json"
```

## From the image

The provider image cannot run as a container. GARM executes a filesystem path
and has no way to run an image, and the image's non-root user could not open
the host's Docker socket. The image is only a way to get the binary without a
Go toolchain. A tag can be moved, so look up the digest of the release's tag
and copy from that digest. Run the commands as a user who may write to GARM's
provider directory, usually root:

```sh
docker buildx imagetools inspect ghcr.io/tzuh-hsu/garm-provider-docker:<tag> \
  --format '{{.Manifest.Digest}}'
mkdir -p /opt/garm/providers.d
cid="$(docker create ghcr.io/tzuh-hsu/garm-provider-docker@sha256:<digest>)"
docker cp "${cid}:/garm-provider-docker" /opt/garm/providers.d/garm-provider-docker
docker rm "${cid}"
chmod +x /opt/garm/providers.d/garm-provider-docker
```

If you build your own GARM image:

```dockerfile
COPY --from=ghcr.io/tzuh-hsu/garm-provider-docker@sha256:<digest> \
     /garm-provider-docker /opt/garm/providers.d/garm-provider-docker
```

The digest fixes which file you get, but it does not prove who built it. From
v0.5.0 on, [verify the image](#verify-an-image) for that. Earlier images are not
signed; for those versions, install the release binary and
[verify it](#verify-the-build-provenance).

## From source

You need Go 1.26.0 or newer. The `toolchain` line in [`go.mod`](../go.mod)
names the Go release that builds the published binaries, and the `go` command
downloads it on first use when your installed Go is older.

```sh
git clone https://github.com/TzuH-Hsu/garm-provider-docker
cd garm-provider-docker
go build -o garm-provider-docker .
```

## GARM in a container

The binary runs in GARM's process context, so GARM's container needs the host
Docker socket mounted. Treat that as root access to the host. Never mount the
socket into a runner or DinD sidecar.

GARM's image does not contain this provider, so mount the binary as well. For
example, with the binary installed on the host as in the
[quick start](../README.md#quick-start) and GARM's API on port 80:

```sh
docker run -d --init --name garm -p 127.0.0.1:80:80 \
  -v /etc/garm:/etc/garm \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -v /opt/garm/providers.d/garm-provider-docker:/opt/garm/providers.d/garm-provider-docker:ro \
  ghcr.io/cloudbase/garm:v0.2.2
```

This publishes GARM's API only on the host's loopback address, because jobs can
reach every service that listens on all interfaces
([traffic from jobs to the host](hosts.md#traffic-from-jobs-to-the-host)).
Publish it more widely only behind TLS, and only if you need webhooks or a
remote `garm-cli`.

Mount the file, not the whole `providers.d` directory, which would hide the
providers that GARM's image ships.

Start GARM with an init process (`docker run --init`, or `init: true` in Docker
Compose). The provider reports runner status from a short-lived background
process that PID 1 must reap, and GARM's own image runs `/bin/garm` as PID 1,
which does not reap it. Without an init, the provider detects this and waits for
the runner inside `CreateInstance`, which makes creates slower. See
[`[status_report]`](config-reference.md#status_report-runner-status-reported-to-garm).
Host GC rounds are detached the same way: without an init, the calls keep their
housekeeping inline and the host gets no disk probe. See
[`[host_gc]`](config-reference.md#host_gc-host-space-management).

## Pinning images

Pin `runner_image`, `dind_image` and any `[flavors.*].runner_image` by digest
(`name@sha256:<64-hex>`). `allow_unpinned_runner_image` and
`allow_unpinned_dind_image` are for development only.

```sh
docker buildx imagetools inspect ghcr.io/tzuh-hsu/garm-runner-noble:latest
docker buildx imagetools inspect ghcr.io/tzuh-hsu/garm-runner-resolute:latest
# or, without a local Docker daemon:
skopeo inspect docker://ghcr.io/tzuh-hsu/garm-runner-noble:latest
```

A pinned image also pins the GitHub runner inside it. GitHub
[stops assigning jobs](https://docs.github.com/en/actions/reference/runners/self-hosted-runners#runner-software-updates-on-self-hosted-runners)
to a runner that is not updated within 63 days of a newer version, so follow
the releases and re-pin in time.

### Verify an image

The images are signed from v0.5.0 on. Earlier images are not, and the command
below fails for them with `HTTP 404: Not Found`. Before you pin a digest, use the
[GitHub CLI](https://cli.github.com/) to check that this repository's image
workflow built it from that version's tag:

```sh
VERSION=v0.5.1
image=ghcr.io/tzuh-hsu/garm-runner-noble
digest="$(docker buildx imagetools inspect "${image}:${VERSION}" \
  --format '{{.Manifest.Digest}}')"
gh attestation verify "oci://${image}@${digest}" \
  --repo TzuH-Hsu/garm-provider-docker \
  --signer-workflow TzuH-Hsu/garm-provider-docker/.github/workflows/images.yml \
  --source-ref "refs/tags/${VERSION}" \
  && echo "verified: ${image}@${digest}"
```

Pin the image only if the last line says `verified`. The same command works for
`garm-runner-resolute` and `garm-provider-docker`. It needs `gh auth login`.
Keep the last two flags: with `--repo` alone, the command accepts an attestation
from any workflow and any ref in the repository.

The signature covers the digest of the multi-arch image, so one check is enough
for both architectures. Verify that digest, not the digest of a single platform.

What a passed check proves:

- `images.yml` in this repository built exactly this image, from the commit that
  the version's tag points to.
- Nobody changed the image after that.

What it does not prove:

- That the image is safe or free of vulnerabilities.
- Anything about the base image. The runner images build on
  `myoung34/github-runner`, a community image that is not signed. We pin it by
  digest, but we have not checked what is in it.

## Let jobs use Docker

> [!WARNING]
> With `privileged-sidecar`, any job can get root on the host. Enable it only for
> private repositories whose workflows you trust, and read
> [ADR-001](adr/ADR-001-dind-strategy.md) first.

By default a job has no Docker daemon and a `docker` call in it fails. In
`privileged-sidecar` mode each job gets a private daemon in a second container.

1. Pick a version of the official `docker` image, such as `29.10.2-dind`, and
   look up its digest:

   ```sh
   docker buildx imagetools inspect docker:<version>-dind \
     --format '{{.Manifest.Digest}}'
   ```

2. Add these keys to the provider config, above its first `[table]`:

   ```toml
   allowed_dind_modes = ["none", "privileged-sidecar"]
   dind_image = "docker:<version>-dind@<digest>"   # the printed sha256:... value
   ```

   `dind_mode` keeps its default, `none`, so existing scale sets do not change.
   GARM needs no restart.

3. Create a second scale set that asks for the mode:

   ```sh
   garm-cli scaleset add --repo <repo> --provider-name docker_local \
     --name docker-runners-dind --image unused --flavor unused \
     --min-idle-runners 0 --max-runners 2 \
     --os-type linux --os-arch amd64 --enabled \
     --extra-specs '{"dind_mode": "privileged-sidecar"}'
   ```

   `<repo>` is the `owner/name` or ID of a repository in GARM, and
   `docker_local` is the provider name from the
   [quick start](../README.md#quick-start). On an arm64 host, use
   `--os-arch arm64`.

4. Use `runs-on: docker-runners-dind` in the workflows that need Docker.

`allowed_dind_modes` is a ceiling for the whole provider config: once it is
widened, every pool and scale set that uses this config can select the mode
through its `extra_specs`. The second scale set keeps other jobs unprivileged,
but it does not protect the host from a workflow that names it in `runs-on`.

The sidecar has its own limits, `dind_memory` and `dind_cpus`, which are unset by
default ([config reference](config-reference.md#provider-config-toml)). For
registry mirrors, see [Image pulls in DinD jobs](dind-image-pulls.md).

## Inspecting image provenance and SBOMs

The images are built by [`images.yml`](../.github/workflows/images.yml) with
BuildKit, which attaches an SPDX SBOM and an SLSA provenance record to each
platform's image. Read them with `docker buildx imagetools inspect`:

```sh
ref=ghcr.io/tzuh-hsu/garm-runner-resolute:<tag>
docker buildx imagetools inspect "$ref" --format '{{json .Provenance}}'
docker buildx imagetools inspect "$ref" --format '{{json .SBOM}}'
# One platform only:
docker buildx imagetools inspect "$ref" --format '{{json (index .SBOM "linux/amd64")}}'
```

The provenance names the repository, the workflow and the commit the image was
built from. These records are not signed themselves, but they are part of the
multi-arch image. From v0.5.0 on, the signature that
[`gh attestation verify`](#verify-an-image) checks covers them too.

## Pools

Scale sets are the tested path. To create a pool instead:

```sh
garm-cli pool add --repo <repo> --provider-name docker_local \
  --min-idle-runners 0 --max-runners <n> --image unused \
  --flavor unused --tags <your-labels> --enabled
```

Without `--enabled` GARM creates the pool disabled and it never starts a
runner. GARM learns of jobs for a pool from GitHub webhooks, so the repository
also needs a [webhook](https://github.com/cloudbase/garm/blob/main/doc/webhooks.md)
that GitHub can deliver to GARM. Scale sets need none.

`--image` and `--flavor` are required by `garm-cli` but ignored by this provider.
GARM's `--flavor` is a different thing from this provider's flavors: to pick a
`[flavors.<name>]` entry from the provider config, set `"flavor"` in the
pool's `extra_specs` (for example `--extra-specs '{"flavor": "resolute"}'`).
Images and resources come from the provider config and, per pool,
`extra_specs.flavor`. See the [configuration reference](config-reference.md).

Keep `--runner-bootstrap-timeout` at 20 minutes, GARM's default, or less, for
pools and scale sets alike, also with host GC and the caches off. The provider's
cache cleanup assumes that a create mounts its caches within 20 minutes, and the
provider cannot check the value ([host GC rounds](hosts.md#host-gc-rounds)).

## Check the installed version

The provider has no `--version` flag. Ask it the way GARM would, with the
`GetVersion` command, as the user GARM runs as:

```sh
GARM_COMMAND=GetVersion \
GARM_INTERFACE_VERSION=v0.1.0 \
GARM_CONTROLLER_ID=check \
GARM_PROVIDER_CONFIG_FILE=/etc/garm/garm-provider-docker.toml \
  /opt/garm/providers.d/garm-provider-docker
```

It prints the version on stdout and its log lines on stderr. Release binaries
report their tag. A binary built with a plain `go build` reports
`v0.0.0-unknown`, because the version is stamped by the `-ldflags` in
[`release.yml`](../.github/workflows/release.yml).

The same call is also a config check. Like every GARM call, it loads and
validates the provider config before it runs the command, so a config the
binary rejects makes it exit `1` with a `failed to load provider config` line
that names the problem. It does not contact Docker or a registry, so it checks
neither socket access nor that the images exist. `GARM_CONTROLLER_ID` only has
to be non-empty here.

## Upgrade

GARM starts the provider once per call, and calls overlap, so there is no
service to stop. GARM also runs the file at `provider_executable` afresh each
time, so it picks up a new binary without a restart. Restart GARM only when
you change its own `config.toml`.

1. **Read the [changelog](../CHANGELOG.md)** for every release between yours
   and the new one. After v0.4.0, a patch release contains only fixes. A minor
   release adds features and, before `v1.0.0`, may include breaking changes.
   Several v0.2.x patch releases also added features, and v0.2.18 breaks some
   configs.
2. **Download the new binary** and check its checksum as in the README's
   [quick start](../README.md#quick-start), then
   [verify its build provenance](#verify-the-build-provenance). Do not install
   it yet.
3. **Check your config against the new binary** before it goes live: run the
   [version check](#check-the-installed-version) above with the downloaded
   file and your current config. A key the binary does not know, such as one a release
   renamed or removed, does not fail the check: a `WARN` line on stderr names
   it. Compare your file with the changelog and the
   [configuration reference](config-reference.md).
4. **Replace the binary atomically.** Overwriting the file in place can fail
   with `Text file busy` while GARM runs it, or let GARM start a half-written
   file. Install the new file next to the old one, then rename it over the
   old one; a rename within one filesystem is atomic:

   ```sh
   sudo install -m 0755 "garm-provider-docker_${VERSION}_linux_amd64" \
     /opt/garm/providers.d/.garm-provider-docker.new
   sudo mv -f /opt/garm/providers.d/.garm-provider-docker.new \
     /opt/garm/providers.d/garm-provider-docker
   ```

   Calls already running finish with the old binary. A runner status watcher
   started by the old binary also finishes on its own, within about 11 minutes.

   If GARM's container mounts the binary as a single file, it keeps the old
   file after the rename. Restart the container to pick up the new one.
5. **Re-pin the runner images.** Each release publishes runner images under
   its tag, and the live gate runs a release's binary with the runner images
   of the same tag. Look up the new digests
   ([Pinning images](#pinning-images)), [verify them](#verify-an-image) and
   update `runner_image` and every `[flavors.*].runner_image`. A new image
   digest gets a new externals cache volume, keyed on the image. Toolcache and
   pnpm store volumes are keyed on the image's Ubuntu release, so they carry
   over while the release stays the same.
6. **Leave the cache salts alone unless you mean it.** A new
   `[cache].generation` starts every repository on a new, empty toolcache
   volume. `[cache].pnpm_major` must match the pnpm major in the runner image
   (see [runner images](../runner-images/README.md)); change it only together
   with that. Neither change deletes the old volumes. See
   [How it works](how-it-works.md#caches) for reclaiming them.
7. **Run a job** and check the provider's log (see
   [Troubleshooting](troubleshooting.md#where-the-logs-are)).

## Uninstall

1. **Remove the provider's runners through GARM.** Disable each scale set and
   pool that uses this provider, scale it to zero, wait until GARM lists no
   runners for it, and delete it (`garm-cli scaleset update <id>
   --min-idle-runners 0 --enabled=false`, then `garm-cli scaleset delete <id>`;
   for pools, `garm-cli pool update <id> --min-idle-runners 0 --enabled=false`
   and `garm-cli pool delete <id>`). GARM does not scale down a disabled pool,
   so remove its idle runners with `garm-cli runner rm <runner name>`; GARM
   refuses to delete a pool or scale set that still has runners. GARM calls
   `DeleteInstance` for each runner, which removes its containers, network and
   job volumes. A non-JIT runner
   that never ran a job stays `pending`; remove it with `garm-cli runner rm`,
   and delete its offline registration on GitHub if one remains.
2. **Remove the `[[provider]]` entry** from GARM's `config.toml` and restart
   GARM.
3. **Remove what is left on the Docker host.** Everything the provider
   creates carries `garm.docker/managed=true` and
   `garm.docker/controller-id=<your-controller-id>` (`garm-cli controller show`
   prints the controller ID). After step 1 that is normally only the
   persistent cache volumes (toolcache, pnpm store, externals and diagnostic
   logs, named `garm-cache-*`), a few never-started stamp containers
   (`garm-diagprune-stamp-*`, `garm-sweep-stamp-*`, `garm-cachegc-stamp-*`)
   and the bookkeeping of host GC rounds: containers named `garm-hostgc-*`,
   `garm-gcresult-*`, `garm-gcprobe-*`, `garm-gcprot-*` and, with
   `mode = "act"`, `garm-reclaim-*`, and volumes named
   `garm-gcrecord-*` and `garm-gc-probe-*` (see
   [How it works](how-it-works.md#host-gc-rounds)). If you enabled the DinD
   image cache, also the slot volumes (`garm-dind-slot-*`) and the trust
   check's `garm-dind-untrusted-*` and `garm-dind-trusted-*` containers.
   List them first:

   ```sh
   id=<your-controller-id>
   docker ps -a --filter label=garm.docker/controller-id="$id"
   docker network ls --filter label=garm.docker/controller-id="$id"
   docker volume ls --filter label=garm.docker/controller-id="$id"
   ```

   Then remove them, containers first, because a volume in use cannot be
   removed. The cache volumes hold every repository's toolcache and pnpm
   store, and the runners' diagnostic logs:

   ```sh
   docker ps -aq --filter label=garm.docker/controller-id="$id" | xargs -r docker rm -f
   docker network ls -q --filter label=garm.docker/controller-id="$id" | xargs -r docker network rm
   docker volume ls -q --filter label=garm.docker/controller-id="$id" | xargs -r docker volume rm
   ```

   If several GARM controllers share the Docker host, the controller ID keeps
   resources the other controllers created out of these lists. A cache volume
   can serve more than one controller ([ADR-003](adr/ADR-003-cache-keying-and-lifecycle.md)),
   so removing one this controller created makes the others start that cache
   over; `docker volume rm` refuses a volume that a running job has mounted.
4. **Remove the files:** the binary at `provider_executable`, the provider
   config, the `[logging]` file if you set one, and the runner and DinD images
   you pulled (`docker image ls`, `docker image rm`).
