# Security policy

## Reporting a vulnerability

Please report vulnerabilities through
[private vulnerability reporting](https://github.com/TzuH-Hsu/garm-provider-docker/security/advisories/new).
Do not open a public issue or discussion. If you cannot use that, email
security@tzuhsuan.dev.

Include the affected version, your configuration (`dind_mode` in particular),
steps to reproduce, and the impact you expect.

I aim to reply within 14 days. This is a one-maintainer project, so a fix may
take longer. I will tell you where it stands and credit you in the advisory
unless you prefer otherwise.

## Supported versions

Fixes go into the latest release only. Before `v1.0.0`, upgrade to get a fix.

## What counts as a vulnerability

Please report anything that breaks a boundary this project says it keeps. For
example:

- The host Docker socket is exposed to a runner or DinD sidecar.
- Runner credentials leak through the environment, `docker inspect`, logs or
  host disk.
- `extra_specs` gets past an operator's ceilings.
- Cleanup removes resources the provider does not own.
- One job reaches another job's workspace or network in a way the docs say it
  cannot.

## Known limits

These are documented and are not vulnerabilities by themselves:

- Runners are containers and share the host's kernel. A kernel or container
  runtime vulnerability can let job code out of its container, which a
  VM-based provider would contain.
- `privileged-sidecar` gives job code a path to root on the host.
- Jobs have passwordless `sudo` inside their own container.
- Jobs have outbound network access by default, including to your LAN and, on a
  cloud VM, to its metadata service. With `[network].internal = true`
  they have no route to other networks, but still reach services on the host
  that listen on all interfaces.
- On pools with `disable_jit_config`, registration writes the runner's
  credentials to the container's writable layer for a short time before they
  move to a memory-backed `tmpfs`. On a host with swap, `tmpfs` contents can be
  swapped to disk.
- Jobs for the same repository share caches, so one job can affect a later one.
  They also share the runner's diagnostic logs, across cache trust tiers: any of
  them can read, change or delete the logs of the others.
- Nothing limits how much disk a job uses while it runs, in its workspace, its
  containers' writable layers, its Docker-in-Docker data or the shared cache
  volumes. One job can fill the host's disk and stop the other jobs.
- The opt-in [DinD image cache](docs/config-reference.md#dind_cache-dind-image-cache)
  and [dependency cache](docs/config-reference.md#dep_cache-dependency-cache-experimental),
  both experimental, keep state between jobs. By default, a pool's DinD cache
  keeps state only from a job on a trusted ref, and a trusted-tier dependency
  cache pool refuses jobs from forks, listed bots and other untrusted triggers.
  These checks are defense in depth, not a boundary: a trusted job can still
  poison later ones. Enable the DinD cache only on pools whose jobs are all
  trusted. Pools with `cache_tier = "untrusted"` get caches of their own, but on
  a `privileged-sidecar` pool that separates nothing.
- Runner and DinD containers have memory and CPU limits only when the operator
  sets them (`[resources]`), and never PID limits. Without them, one job can slow
  down or starve the other jobs on the host.

The [security model](docs/security-model.md) lists the threats, what remains and
what you can do about it. This provider is meant for repositories you control,
not for untrusted code.

Problems in GARM itself belong in
[cloudbase/garm](https://github.com/cloudbase/garm).
