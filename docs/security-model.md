# Security model

**Use this provider only for repositories whose jobs you trust.** Public
repositories and workflows from fork pull requests are not supported. For
untrusted code, use a GARM provider that runs jobs in virtual machines.

Three parties have different rights:

- **The operator** writes the provider config. GARM and the provider use the
  host's Docker socket, so they are as powerful as root on the host.
- **A GARM admin** sets a pool's `extra_specs`, within the operator's ceilings.
  No field can set a raw image, `docker_host` or `privileged`.
- **A job** decides none of this. The table below is about what its code can
  reach.

## Threats

| Threat | What the provider does | What remains | What you can do |
|---|---|---|---|
| A job escapes through the kernel or the container runtime | Runs each job in its own container, which is removed after the job. The runner container is never privileged | All containers share the host's kernel, so one exploitable bug is enough | Keep the kernel and Docker patched. Use a VM-based provider for code you do not trust |
| A job uses Docker-in-Docker to take over the host | Keeps DinD off until the operator sets both `allowed_dind_modes` and a digest-pinned `dind_image` | With `privileged-sidecar`, a job controls a privileged daemon. **Treat it as root on the host**: no other row of this table holds against it | Leave `allowed_dind_modes = ["none"]`, or allow the sidecar only on a host where every job is trusted. `sysbox-runc` is narrower, but only unit-tested |
| A job reaches the host's Docker socket | Never mounts it into a runner or sidecar, in any mode | A daemon that listens on TCP is reachable over the network and gives root on the host | Never let the [host daemon](hosts.md#docker-daemon) listen on TCP |
| A job becomes root in its container | Runs the job as an ordinary user, in a container with Docker's default capabilities | The runner images give that user passwordless `sudo`, as GitHub-hosted runners do. Unless the daemon remaps user IDs, root in the container is uid 0 on the host, held back only by the container's restrictions | Build a derived image without the `sudo` rule. This does not contain a job on a `privileged-sidecar` pool |
| A job reaches your LAN or the host's services | Gives each job its own bridge network, so jobs cannot reach each other's containers directly | Outbound traffic is not filtered. A job can reach other machines on the LAN and every host service that listens on all interfaces. `[network].internal = true` removes the route to other networks, but not the one to the host | Put the host on a network segment of its own, and [firewall the host's services](hosts.md#traffic-from-jobs-to-the-host) |
| A job reads cloud credentials from the instance metadata service | Nothing by default | On a cloud VM, a job can reach any metadata endpoint the host can. `[network].internal = true` removes the route to other networks, but a runner then [needs a proxy on the host](hosts.md#traffic-from-jobs-to-the-host) to reach GitHub | Give the VM no instance role. If it needs one on AWS, [require IMDSv2 and set the hop limit to 1](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/configuring-instance-metadata-options.html); this does not stop a `privileged-sidecar` job |
| A job steals runner credentials | Keeps GARM's instance token out of the container. Delivers the runner's credentials to a memory-backed `tmpfs`, not through the environment or `docker inspect` | A job can read its own runner's credentials. With JIT they identify one single-job runner. With swap, or on pools with `disable_jit_config`, they [can reach the host's disk](how-it-works.md#credentials) | Use JIT, and encrypt swap or turn it off |
| A job tampers with a later job | Gives each job a new workspace, and keys the writable caches by repository. The runner's externals volume is shared by all repositories, but jobs mount it read-only. Organization and enterprise pools get no writable persistent caches unless you set `allow_org_shared`, which treats the whole organization as one trust domain | Jobs of one repository share a writable toolcache, pnpm store and, if enabled, dependency cache. A job can plant a tool there that a later job runs. The opt-in [DinD image cache](config-reference.md#dind_cache-dind-image-cache) (experimental) does the same for images | Set `[cache].enabled = false` to turn off the toolcache and pnpm store (JavaScript actions then [fail in container jobs](how-it-works.md#container-jobs)), and leave `[dep_cache]` and `[dind_cache]` off, their default. Or give less trusted jobs a pool with [`cache_tier = "untrusted"`](config-reference.md#dep_cache-dependency-cache-experimental). Tiers separate caches, not jobs from the host |
| A job reads or changes another job's runner logs | Keeps one diagnostic-log volume per repository | All jobs of the repository mount it read-write, in both cache tiers | Do not mix jobs of different trust in one repository, or set `[cache].enabled = false`: runners then share no log volume, with the same effect on container jobs as above |
| A job starves the host | Applies the memory and CPU limits you set in `[resources]` | None are set by default. The provider sets no PID limit and no disk quota, so one job can fill the disk | Set the limits, count [swap](hosts.md#memory-limits-and-swap), cap the number of runners, and watch free disk space |

A host compromise reaches every job on the host, and GARM and its GitHub
credentials if they run there. Keep high-value secrets off the host.

## GitHub's own controls

The provider does not know which job a runner will get, so it cannot turn a
fork's job away. The experimental dependency cache has a
[trust gate](config-reference.md#dep_cache-dependency-cache-experimental) that
does, but only on trusted-tier pools that use the cache, and it protects the
cache, not the host. It has not been tested with a pull request from a real fork,
and it [can fail](config-reference.md#dep_cache-dependency-cache-experimental)
when the host runs out of memory or disk. Limit what reaches your runners in
GitHub:

- **Runner groups.** For organization and enterprise runners, limit the group
  to [selected repositories](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/manage-access)
  and do not allow public ones.
- **Fork pull requests.** On private repositories, leave
  [workflows from fork pull requests](https://docs.github.com/en/repositories/managing-your-repositorys-settings-and-features/enabling-features-for-your-repository/managing-github-actions-settings-for-a-repository#enabling-workflows-for-forks-of-private-repositories)
  off. Public repositories can require
  [approval for outside contributors](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/approve-runs-from-forks),
  but approval does not cover `pull_request_target`, and an approved job runs
  with everything described above. It does not make a public repository safe to
  attach.
- **`GITHUB_TOKEN`.** Set the default to read-only and
  [grant more per job](https://docs.github.com/en/actions/reference/security/secure-use#restricting-permissions-for-tokens).

## Inherent to containers

These follow from running jobs in containers, and no setting removes them:

- Jobs share the host's kernel.
- A Docker daemon inside a job needs either a privileged container or an extra
  runtime such as Sysbox.
- Whoever controls the Docker socket controls the host.

Kubernetes has much the same limits by default. Pods share the node's kernel,
and the `dind` container of GitHub's Actions Runner Controller is
[privileged](https://github.com/actions/actions-runner-controller/blob/master/charts/gha-runner-scale-set/values.yaml)
too. Kubernetes also offers controls that this provider does not: NetworkPolicy
for egress, if the network plugin enforces it, Pod Security admission to refuse
privileged pods, and RuntimeClass to run pods in a sandboxed runtime.

## Not enforced yet

The provider has no setting for these:

- a filter for outbound traffic;
- a PID limit or a disk quota;
- `no-new-privileges`, dropped capabilities, or a custom seccomp or AppArmor
  profile. The provider sets none of them, so what applies is up to your Docker
  daemon and host;
- a check that the host's Docker daemon does not listen on TCP.

A rootless host daemon and one with `userns-remap` are untested.

## See also

- [ADR-001](adr/ADR-001-dind-strategy.md): DinD modes, job networks and residual
  risk
- [ADR-002](adr/ADR-002-runner-image-and-jit-delivery.md): credentials and
  privileges in the runner image
- [Host requirements](hosts.md)
- [Reporting a vulnerability](../SECURITY.md)
