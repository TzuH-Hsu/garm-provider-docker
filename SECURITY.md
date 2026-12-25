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
- Jobs have outbound network access by default. With `[network].internal = true`
  they have no route to other networks, but still reach services on the host
  that listen on all interfaces.
- On pools with `disable_jit_config`, registration writes the runner's
  credentials to the container's writable layer for a short time before they
  move to a memory-backed `tmpfs`. On a host with swap, `tmpfs` contents can be
  swapped to disk.
- Jobs for the same repository share caches, so one job can affect a later one.
- Nothing limits how much disk a job uses while it runs, in its workspace, its
  containers' writable layers, its Docker-in-Docker data or the shared cache
  volumes. One job can fill the host's disk and stop the other jobs.
- With the opt-in DinD image cache (`[dind_cache]` and a pool's
  `"dind_cache": true`, off by default), a `privileged-sidecar` pool's jobs
  share a persistent Docker data root per slot. The scrub before each job
  removes the previous job's containers, volumes, networks, plugins, swarm
  state and tags; pulled images stay, and with `retain = "all"` so does the
  build cache. Under the default `untrusted = "wipe"`, state carries forward
  only from a job whose runner image's job-started hook attests a trusted ref
  (an event in `trusted_events`, an actor and triggering actor not in
  `untrusted_actors`, and the default branch) with an HMAC keyed by a per-job
  secret; any other job, a job whose hook did not run, or a missing or
  invalid attestation leaves the slot to be wiped before the next job.
  `trusted_events` accepts only `push`, `schedule`, `workflow_dispatch`,
  `merge_group`, `release` and `repository_dispatch`. The config fails to load
  with any other event, because people without write access can trigger many of
  them on the default branch (`pull_request_target`, `issue_comment`,
  `workflow_run`) and the hook cannot tell a fork's pull request apart. This
  is defense in depth, not a boundary: job code that runs before the hook can
  read the key and sign anything, and a trusted job can still leave poisoned
  images or build cache for later trusted jobs of the same repository and
  pool. The outcome is recorded in never-started containers on the host, out
  of every job's reach: an untrusted marker (`garm-dind-untrusted-*`) for the
  running job, and a trusted record (`garm-dind-trusted-*`) only for a slot
  whose last job attested. A slot keeps its state only while its trusted
  record is present, and each lease consumes it, so removing either container
  by hand (for example with `docker container prune`) only causes a wipe.
  Enable the cache only on pools
  whose jobs are all trusted; see the
  [config reference](docs/config-reference.md#dind_cache-dind-image-cache).
- Runner and DinD containers have memory and CPU limits only when the operator
  sets them (`[resources]`), and never PID limits. Without them, one job can slow
  down or starve the other jobs on the host.

The README's [security section](README.md#security-and-trust-boundary) and
[ADR-001](docs/adr/ADR-001-dind-strategy.md) explain the trust model. This
provider is meant for repositories you control, not for untrusted code.

Problems in GARM itself belong in
[cloudbase/garm](https://github.com/cloudbase/garm).
