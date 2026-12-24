# How GARM calls an external provider

What GARM sends to this provider and what it expects back, as implemented by `internal/` and
`garm-provider-common` v0.1.11. Statements about GARM itself were first written against GARM v0.2.1. GARM v0.2.2,
released on 2026-11-26, is the latest release when this page was last checked, on 2026-12-21. Where a statement
was rechecked against v0.2.2, by reading its source or by the live gate, the text says so; anything else is known
for v0.2.1 only. GARM's own description is
[`doc/external_provider.md`](https://github.com/cloudbase/garm/blob/main/doc/external_provider.md).

## Invocation

GARM starts the provider executable once per call. Nothing persists between calls, and calls can overlap.

| Command | Environment and input |
|---|---|
| every command | `GARM_COMMAND`, `GARM_CONTROLLER_ID`, `GARM_PROVIDER_CONFIG_FILE`, `GARM_INTERFACE_VERSION` (empty means `v0.1.0`) |
| `CreateInstance` | `GARM_POOL_ID`, and a `BootstrapInstance` JSON document on stdin |
| `ListInstances` | `GARM_POOL_ID` |
| `DeleteInstance`, `GetInstance`, `StartInstance`, `StopInstance` | `GARM_INSTANCE_ID` |
| `RemoveAllInstances`, `GetVersion` | nothing further |
| interface `v0.1.1` | adds `GARM_POOL_ID` and `GARM_POOL_EXTRASPECS` to the instance commands, and the commands `GetSupportedInterfaceVersions`, `ValidatePoolInfo`, `GetConfigJSONSchema`, `GetExtraSpecsJSONSchema` |

- The command names are `StartInstance` and `StopInstance`, although GARM's documentation says `Start` and `Stop`.
- GARM v0.2.1 never calls `GetVersion`, `StartInstance`, `StopInstance` or the four `v0.1.1` commands. This has
  not been rechecked for GARM v0.2.2. The provider implements all of them.
- Exit codes: `0` success, `30` not found, `31` duplicate, anything else `1`. GARM treats `30` from
  `DeleteInstance` as success. This provider returns `31` only from `CreateInstance`, when a claim network for
  the instance name already exists.
- Stdout carries only the result JSON. Logs go to stderr, and GARM keeps a provider's stderr only when the call
  fails (see [`[logging]`](config-reference.md#logging-persistent-log-file)).
- Besides the `GARM_*` variables above, GARM forwards only the variables whose names start with an entry in
  `[provider.external] environment_variables`, never one whose name starts with `GARM`, and from v0.2.2 also the
  proxy variables ([Environment variables](config-reference.md#environment-variables)). It runs
  `provider_executable` as a path, so the provider cannot run as a container (see [Installation](install.md#from-the-image)).

## The `CreateInstance` payload

The provider reads `name`, `os_type`, `arch`, `repo_url`, `metadata-url`, `callback-url`, `instance-token`,
`ca-cert-bundle`, `jit_config_enabled`, `extra_specs`, `pool_id`, and without JIT also `labels` and
`github-runner-group`. With JIT, GARM bakes the labels and group into the runner configuration. `image` and
`flavor` are ignored: the image comes from provider config and the flavor from `extra_specs.flavor`.

- `os_type` must be `linux` and `arch` `amd64` or `arm64`. Anything else is rejected before any Docker call,
  including the newer values garm-provider-common v0.1.10 and later define (`darwin`, `arm`, `i386`, `ppc64le`,
  `s390x`, `riscv64`).
- `arch` must also equal the Docker host's architecture, the `Arch` the daemon reports in its version. The daemon
  runs every image for its own architecture and the provider does not emulate another, so a mismatch is rejected
  before anything changes on the host, and so is a daemon whose architecture cannot be read.
- `repo_url` is the repository, organization or enterprise URL. It keys the caches and, without JIT, builds the
  registration URL. Only GitHub URL shapes are understood.
- `pool_id` is a pool UUID for pools. For scale sets it is a pseudo pool ID: `<scale set name>-<entity id>` on
  GARM v0.2.1, and a UUIDv5 derived from the entity and scale set IDs on GARM v0.2.2 (`ScaleSetPseudoPoolID`). It
  labels the allocation.
- No field carries the JIT configuration. The provider reads `extra_specs` from this stdin field and never from
  `GARM_POOL_EXTRASPECS`, which GARM v0.2.1 sends as `base64("null")` for scale-set instances on every command
  except `CreateInstance`.

## Credentials

GARM generates the JIT configuration itself and serves it per file, with `Authorization: Bearer {instance-token}`:
`GET {metadata-url}/credentials/runner`, `.../credentials` and `.../credentials_rsaparams`. Without JIT the
provider calls `GET {metadata-url}/runner-registration-token`. Pools use JIT unless `disable_jit_config` is set.
Scale sets always use it.

The provider makes these requests itself and never gives the instance token to the runner container. The
registration token it fetches without JIT is delivered into the container's tmpfs, and the entrypoint deletes
it as soon as it has read it, so it is not on the tmpfs while a job runs
([ADR-002](adr/ADR-002-runner-image-and-jit-delivery.md)). It requires https
(plain http only to a loopback host), refuses URLs with userinfo, trusts `ca-cert-bundle`, follows no
cross-origin redirect and removes the token from every error it reports. The fetch has a 60 second budget.

## Results

GARM passes `provider_id` as `GARM_INSTANCE_ID` and falls back to `name` when `provider_id` is empty. The
provider returns the instance name as `provider_id`, so both values are the same.

The result is a `ProviderInstance` (`provider_id`, `name`, `os_type`, `os_arch`, `addresses`, `status`,
`provider_fault`). GARM rejects a result with an empty `provider_id` or `name`, or an unknown `status`. The
provider maps Docker `running` to `running`, `exited` to `stopped`, `created` to `pending_create`, an OOM-killed
or dead container to `error`, and anything else to `unknown`. A failed `CreateInstance` returns an error and no
result, because the library discards the result on error.

## Callbacks and timeouts

A runner reports status with `POST {callback-url}/status` and the instance token. On GARM v0.2.1 a scale-set
runner must be `idle` before GARM can mark it `active`. This provider posts `installing` and `idle` from its own
process, so the runner never holds the token ([ADR-002](adr/ADR-002-runner-image-and-jit-delivery.md)).

GARM v0.2.1 and v0.2.2 accept the instance token only while the runner status is `pending` or `installing`, and for at
most `runner_bootstrap_timeout` plus 5 minutes. After `idle`, every callback is answered with 401. An exit before
`idle` is therefore reported as a message on a repeated `installing`, and an exit after it cannot be reported.

GARM's reaper runs every 5 minutes and removes instances that are not online after `runner_bootstrap_timeout`
(20 minutes by default), by calling `DeleteInstance`. The provider keeps no runner timeout of its own.
`DeleteInstance` only has to be idempotent.

## Known upstream issues

| GARM | Issue | Provider behaviour |
|---|---|---|
| 0.2.0 and later | GARM adds `runner_install_template` to the `extra_specs` of every `CreateInstance`. | Accepted and ignored. Any other unknown key is rejected ([ADR-005](adr/ADR-005-config-and-extra-specs-schema.md)). |
| 0.2.1 and 0.2.2, scale sets | Under `v0.1.1`, `GARM_POOL_ID` is empty on `DeleteInstance`, `GetInstance`, `StartInstance` and `StopInstance`, and `garm-provider-common` v0.1.9 through v0.1.11 reject that. GARM v0.2.2 still sends an empty pool for scale-set instances (read from its source on 2026-12-06; not exercised end to end, because the live gate registers the provider with `v0.1.0`). | `internal/garmenv` tolerates the empty value for those four commands only. |
| 0.2.1 | The `v0.1.1` `ListInstances` wrapper tests `err == nil` instead of `err != nil` and reports every successful list as an error. Fixed by [cloudbase/garm#878](https://github.com/cloudbase/garm/pull/878), released in GARM 0.2.2. | Register with `interface_version = "v0.1.0"` on GARM 0.2.1 and earlier. GARM does not call the `v0.1.1`-only commands, so nothing is lost. |
| 0.2.1, scale sets | A runner at `pending` or `installing` cannot become `active`, so the scale set stalls on the first job. Relaxed by [cloudbase/garm#817](https://github.com/cloudbase/garm/pull/817), released in GARM 0.2.2. | The status reports above narrow the window. See [`[status_report]`](config-reference.md#status_report-runner-status-reported-to-garm). |
| 0.2.1 | A pool with `extra_specs` of JSON `null` makes GARM panic before it calls the provider ([cloudbase/garm#787](https://github.com/cloudbase/garm/issues/787)). Fixed by [cloudbase/garm#788](https://github.com/cloudbase/garm/pull/788), released in GARM 0.2.2. | Set `extra_specs` to `{}`. |

GARM v0.2.2 replaces the scale-set pseudo pool ID with a UUIDv5. `ListInstances` is scoped to whatever pool ID
GARM sends, so both forms work; the live gate ran scale sets on GARM v0.2.2 on 2026-12-03 with `interface_version`
`v0.1.0` ([recorded runs](live-gate-runs.md)).

## What has been verified

The README's [verification status](../README.md#verification-status) table lists which GARM versions, dispatch
modes and DinD modes the live gate ([`live-gate.md`](live-gate.md)) has covered, and
[`live-gate-runs.md`](live-gate-runs.md) records each run and what is still unverified.
