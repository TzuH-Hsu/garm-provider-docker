# Verification

What has been tested, on which version, and what has not. The
[live gate](live-gate.md) runs real GitHub jobs through a real GARM, and the
[recorded runs](live-gate-runs.md) hold the evidence and what is
[still unverified](live-gate-runs.md#still-unverified). The maintainer also runs
this provider for private repositories, on the first row's setup.

## Tested setups

| Setup | Status |
|---|---|
| GARM v0.2.2, scale sets, GitHub App, `interface_version` v0.1.0, amd64, Ubuntu 26.04 image, `none` and `privileged-sidecar` | Live-tested with the assets and images of v0.5.0 |
| GARM v0.2.1, same setup | Last live-tested on a local build of the v0.2.11 code |
| Ubuntu 24.04 image, `none` | Live-tested with v0.5.0 |
| Container jobs and `services:` in `privileged-sidecar` | Live-tested with v0.5.0 |
| CPU limits (`runner_cpus`, `dind_cpus`), `privileged-sidecar`, Ubuntu 26.04 image | Live-tested with v0.4.0-rc.1 |
| A proxy or a CA bundle set in GARM | Tested against a live Docker daemon with simulated GARM calls. Not tested with a live GARM |
| DinD image cache (`[dind_cache]`), `privileged-sidecar`, Ubuntu 26.04 image | Live-tested on local builds of the change before it was merged. On a local build of the v0.3.0 changes, on arm64 with the Ubuntu 24.04 image, a second job reused a slot's images. Other later changes are unit-tested only, and no published release or runner image with the cache was run. Not tested on a production pool |
| Go dependency cache (`[dep_cache]`, experimental) and cache trust tiers | Live-tested on an earlier build of the change, on arm64 with the Ubuntu 24.04 image. On amd64 it passed the live test suite with simulated jobs at the commit of v0.4.0. Not tested: a pull request from a real fork, a real Dependabot run, a real job on amd64, the Ubuntu 26.04 image. No published release or runner image with it was run |
| Host GC rounds, `[host_gc] mode = "log"` (the default) | Live-tested on a local build of the change before it was merged, on the Ubuntu 26.04 image. Rounds with the disk probe also ran in the v0.3.0-rc.1 gate on arm64. Host GC was off in the gates from v0.4.0-rc.1 on, and `host-gc run` from a timer is not tested |
| Host GC rounds, `mode = "act"` (opt-in), and `hard_pressure_action = "refuse"` | Live-tested on a local build of the change before it was merged, with made-up controllers and the provider binary run by hand, including disk pressure and a full disk. The full disk was tested again with v0.2.18-rc.1, and in `act` mode with v0.3.0-rc.1. Not tested for a controller that GARM knows |
| `linux/arm64` | v0.3.0-rc.1 passed the live gate with GARM v0.2.2 on both runner images, without DinD and with a privileged sidecar, and on a non-JIT pool with the Ubuntu 24.04 image. The host was a container on Docker Desktop for Mac. The gate was not run again on arm64 for v0.4.0, v0.4.1 or v0.5.0 |
| `sysbox-runc` | Unit tests only |
| Pool with non-JIT runners (`disable_jit_config`), no webhook | Live-tested with v0.5.0 and the Ubuntu 26.04 image; GARM lists the runner as `pending` for its whole life |
| Job-started hook and `job_hooks` (`fail` and `warn` through `extra_specs`), Ubuntu 26.04 image, scale sets and a non-JIT pool | Live-tested on a local build of the change before the Go 1.27.4 update, with a locally built runner image. The hook also ran in every job of the v0.2.18-rc.1 gate. `job_hooks` in the provider config was live-tested with v0.3.0-rc.1 on arm64, with the Ubuntu 24.04 image |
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
v0.2.2. See [How it works](how-it-works.md#runner-status).
