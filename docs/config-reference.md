# Config and `extra_specs` reference

This document is the operator- and pool-admin-facing reference for
`garm-provider-docker`'s configuration and for the pool `extra_specs` contract
([ADR-005](adr/ADR-005-config-and-extra-specs-schema.md)). Both contracts are also
published as machine-readable JSON Schemas that the binary can emit (see below).
This page and the schemas are maintained by hand next to the code. If they
disagree with the binary's behaviour, the code wins; please report it.

## Trust tiers (why there are two contracts)

Three inputs feed every provider decision, in strict trust order (ADR-001/ADR-005):

1. **Provider config** (TOML), set by the host **operator**, the most trusted tier.
2. **Pool `extra_specs`** (JSON), set by a **GARM admin**, a narrower and more dynamic tier. Read from the stdin `BootstrapInstance.extra_specs` field, **never** `GARM_POOL_EXTRASPECS` (which GARM v0.2.1 sets to `base64("null")` for scale-set instances on every command except `CreateInstance`).
3. **The workflow payload**, controlled by anyone who can open a pull request; **never** consulted for a privileged decision.

`extra_specs` can select *within* what the operator config allows; it can never
escalate beyond it.

## Emitting the schemas from the binary (v0.1.1)

These commands are v0.1.1-only, but GARM v0.2.1 never invokes them; they are
for operators and tooling. They work regardless of the `interface_version`
GARM is configured with, because you set `GARM_INTERFACE_VERSION=v0.1.1` on
the command line yourself. On GARM <= v0.2.1 register the provider with
`interface_version = "v0.1.0"` (GARM v0.2.1's v0.1.1 `ListInstances` wrapper
misreports every successful list as an error; fixed upstream by
[cloudbase/garm#878](https://github.com/cloudbase/garm/pull/878), released in
GARM v0.2.2; see the README's [Compatibility](../README.md#compatibility) section).

```sh
# The extra_specs JSON Schema (draft-07)
GARM_INTERFACE_VERSION=v0.1.1 GARM_COMMAND=GetExtraSpecsJSONSchema \
  GARM_CONTROLLER_ID=x GARM_PROVIDER_CONFIG_FILE=/path/config.toml \
  ./garm-provider-docker

# The provider-config JSON Schema
GARM_INTERFACE_VERSION=v0.1.1 GARM_COMMAND=GetConfigJSONSchema \
  GARM_CONTROLLER_ID=x GARM_PROVIDER_CONFIG_FILE=/path/config.toml \
  ./garm-provider-docker

# Validate a pool's extra_specs early: exits non-zero with a descriptive error if it
# violates the schema, the allowed_dind_modes ceiling, a memory or CPU ceiling, the extra_env
# allowlist, or a hard-reserved env name.
GARM_INTERFACE_VERSION=v0.1.1 GARM_COMMAND=ValidatePoolInfo \
  GARM_CONTROLLER_ID=x GARM_PROVIDER_CONFIG_FILE=/path/config.toml \
  GARM_POOL_EXTRASPECS='{"dind_mode":"privileged-sidecar"}' \
  ./garm-provider-docker
```

## `extra_specs` allowlist (what a pool admin may set)

Only these keys are accepted. **Any other key is rejected** (`additionalProperties:
false`), which structurally keeps a raw image reference, `docker_host`,
and the `privileged` flag out of this channel: they have no field at all.

| Key | Type | Bound |
|---|---|---|
| `flavor` | string | Must name a `[flavors.<name>]` entry in the provider config. The **only** channel that varies the runner image ([ADR-002](adr/ADR-002-runner-image-and-jit-delivery.md)). `extra_specs` never accepts a raw image reference. |
| `dind_mode` | `none` \| `privileged-sidecar` \| `sysbox-runc` | Bounded by the operator's `allowed_dind_modes` **ceiling**: a mode outside that list is rejected. |
| `runner_memory` | byte-size string (`"4GiB"`, `"512MiB"`, `"2GB"`) | Bounded by the effective configured `runner_memory`. Must be **positive** (a zero value in any form is rejected). **Rejected if it exceeds the ceiling** (reject, not clamp). |
| `dind_memory` | byte-size string | Bounded by the effective configured `dind_memory`, same rules (positive only, rejected and not clamped). |
| `runner_cpus` | decimal number of CPUs in a string (`"2"`, `"1.5"`) | Bounded by the effective configured `runner_cpus`. At least `0.01`; zero is rejected. **Rejected if it exceeds the ceiling** (reject, not clamp). |
| `dind_cpus` | decimal number of CPUs in a string | Bounded by the effective configured `dind_cpus`, same rules. |
| `storage_driver` | `overlay2` \| `vfs` | Defaults to the configured `storage_driver`. |
| `job_hooks` | `fail` \| `warn` \| `off` | What the runner image's job-started hook does when a check finds damage. Overrides the configured `job_hooks` for this pool. No ceiling: turning a check off grants no privilege. See [Job hooks](#job-hooks-job_hooks). |
| `runner_labels` | array of strings | Appended to the runner's labels. **Non-JIT mode only.** With JIT, GARM bakes the label set server-side, so these are inert. |
| `extra_env` | object of string→string | Extra runner-container env. Governed by an **operator allowlist** and a **hard-reserved** set (see below). |
| `dind_cache` | boolean | Opts the pool into the DinD image cache. Needs the `[dind_cache]` ceiling and an effective `dind_mode` of `privileged-sidecar`; otherwise `ValidatePoolInfo` rejects it. See [`[dind_cache]`](#dind_cache-dind-image-cache). |
| `dep_cache` | array of tool names (`go`, `pip`, `uv`, `npm`) | **Experimental.** Opts the pool into the per-repository dependency cache for these tools. Needs the `[dep_cache]` ceiling and every tool in `allowed_tools`, and on the untrusted tier `[host_gc] mode = "act"` and no `pip` or `uv`, and an `extra_env` that does not replace the job-started hook; otherwise `ValidatePoolInfo` rejects it. Only `go` is available in this release. **On a trusted-tier pool the trust gate fails fork pull requests, `pull_request_target`, `issue_comment`, dependency bots and every event not in `trusted_events` before their first step.** See [`[dep_cache]`](#dep_cache-dependency-cache-experimental). |
| `cache_tier` | `"trusted"` or `"untrusted"` | The pool's cache trust tier. Default `"trusted"`. `"untrusted"` gives the pool its own toolcache, pnpm store and dependency cache, which no trusted-tier pool mounts. It separates nothing on a `privileged-sidecar` pool. See [Trust tiers](#dep_cache-dependency-cache-experimental). |

### GARM-reserved keys (accepted and ignored)

GARM itself writes some keys into `extra_specs`. Only these are
removed before the schema check, so they are accepted and have **no effect**
on this provider:

| Key | Why it appears | Effect here |
|---|---|---|
| `runner_install_template` | GARM v0.2.0+ injects its rendered userdata wrapper (base64) into every `CreateInstance` payload unless the admin set the key; GARM also *requires* an admin to set it on a pool/scale set with no install template. | None. It drives GARM's userdata install flow, which this provider does not use (prebuilt runner image, [ADR-002](adr/ADR-002-runner-image-and-jit-delivery.md)). Must be a JSON string. |

Every other unknown key is still rejected, including next to a reserved key.
GARM's other install-flow keys (`extra_context`, `pre_install_scripts`,
`enable_boot_debug`) are never injected by GARM and have no effect here, so
they are rejected rather than silently ignored.

### Ceilings, the `extra_env` allowlist and the hard-reserved set

- **`allowed_dind_modes` ceiling, fail-closed by default.** The operator's `allowed_dind_modes` is the final word on `dind_mode`, and it **defaults to `["none"]`**: DinD is unavailable on a host whose config never mentions it, so no pool's `extra_specs.dind_mode` can obtain a privileged sidecar by omission. To enable DinD you must widen the ceiling *and* set `dind_image`, for example `allowed_dind_modes = ["none", "privileged-sidecar"]`. Read ADR-001's "Residual risk" section first: a privileged sidecar is root-equivalent on the host for the jobs that run in it. `dind_mode` itself must be a member of this list, so widening the ceiling is also what makes a non-`none` `dind_mode` load at all. No pool's `extra_specs.dind_mode` can escalate past it.
- **A DinD mode with no `dind_image` is rejected before any Docker work.** Config load already requires `dind_image` when the *config's own* `dind_mode` is non-`none`, but that cannot see a pool's `extra_specs`. If a pool selects a DinD mode within a widened ceiling on a host that has no `dind_image` set, `CreateInstance` rejects it up front, before the orphan sweep, the claim network, the volumes or the credential fetch, rather than failing at the sidecar image pull with a partial allocation to roll back.
- **Registry mirrors for the sidecar are provider config only.** Unless its pool uses the [DinD image cache](#dind_cache-dind-image-cache), every DinD job starts with an empty image store. The operator sets `registry_mirrors` and `insecure_registries` in the provider config (see [Registry mirrors for the sidecar](#registry-mirrors-for-the-sidecar)); no `extra_specs` key carries them, so a pool admin cannot redirect a sidecar's pulls.
- **Memory and CPU limits are positive only and rejected, not clamped.** A `runner_memory`, `dind_memory`, `runner_cpus` or `dind_cpus` over the configured (or flavor-resolved) ceiling is rejected with a clear error; it is never silently reduced. A request at or below the ceiling is accepted, and an unset ceiling (unlimited) accepts any finite request. A **zero** value in any representation (`"0"`, `"0GiB"`, `"0 B"`, `"0.0"`) is rejected, because Docker treats a 0 limit as unset (unlimited), so accepting it would remove the operator's ceiling.
- **`extra_env` is fail-closed through an operator allowlist.** The operator lists the variable names a pool may set in `[extra_specs].allowed_env`, which is **empty** by default. A name not on the list is **rejected**, so by default a pool can inject no extra environment at all.
- **`extra_env` names must match `^[A-Za-z_][A-Za-z0-9_]*$`.** A key containing `=`, whitespace, non-ASCII characters or a leading digit is rejected. Otherwise the key `JIT_CONFIG_ENABLED=false` would reach Docker as `JIT_CONFIG_ENABLED=false=<value>` and set a reserved variable.
- **`extra_env` values must be a single line.** A value with a carriage return, a line feed or a NUL byte is rejected. Encode a multi-line value, for example as base64.
- **Hard-reserved `extra_env` names are always rejected, even if allowlisted (case-insensitive):**
  - prefixes `RUNNER_*`, `DOCKER_*`, `ACTIONS_RUNNER_INPUT_*`, `GARM_*`, `LD_*`
  - exact `JIT_CONFIG_ENABLED`, `GITHUB_URL`, `RUN_AS_ROOT`, `WAIT_FOR_DOCKER_SECONDS`, `BASH_ENV`, `ENV`, `IFS`, `PATH`, `NODE_OPTIONS`, `SHELLOPTS`, `BASHOPTS`, `PS4`, `DOTNET_STARTUP_HOOKS`
  - exact `PYTHONPATH`, `PYTHONHOME`, `PYTHONSTARTUP`, `PYTHONUSERBASE`, `PYTHONPLATLIBDIR`, `PYTHONPYCACHEPREFIX`, which say where Python loads code from; other `PYTHON*` names, such as `PYTHONUNBUFFERED`, are not reserved

  The provider, the runner-image entrypoint or the interpreter relies on these names. `RUNNER_EPHEMERAL=false` or `DOCKER_HOST=...` would break the single-job teardown model or the DinD socket guarantees. `RUN_AS_ROOT=true` would run the runner and its job as **root**. The entrypoint reads `GARM_CRED_WAIT_SECONDS` and `WAIT_FOR_DOCKER_SECONDS` into Bash arithmetic, where a crafted value is command substitution as root. `SHELLOPTS`, `BASHOPTS` and `PS4` change how Bash runs the entrypoint, tracing included. `BASH_ENV`, `LD_*`, `PATH`, `DOTNET_STARTUP_HOOKS` and the Python names make an interpreter or loader run other code. A non-reserved, allowlisted name that collides with another provider-injected variable is dropped in favour of the provider's value: **provider-injected environment always wins**.
- **`GARM_JOB_HOOKS` is reserved like every other `GARM_` name.** The runner image's job-started hook reads it, but the provider sets it from the typed `job_hooks` setting (next section), so `extra_env` cannot, even if you allowlist the name.
- **`ACTIONS_RUNNER_HOOK_JOB_STARTED` is not reserved, but it rules out the dependency cache.** An allowlisted value replaces the runner image's job-started hook, and with it the pnpm store check and the [dependency cache](#dep_cache-dependency-cache-experimental)'s trust gate. `ValidatePoolInfo` therefore rejects a pool that sets it to anything but `/opt/garm/hooks/job-started.sh` together with `dep_cache`, and a runner that would start with another hook, or none, gets no dependency-cache volume.

### Job hooks (`job_hooks`)

A job can leave a persistent cache, such as the pnpm store, in a state that makes later jobs of the same repository pass without doing their work. The runner images run a job-started hook that checks for this before the first step of every job (today: a 0-byte `pnpm` binary in a repository's pnpm store, see [`package-store-installs.md`](package-store-installs.md#pnpm-switching-its-own-version-pnpm-11-before-1122)). `job_hooks` chooses what the hook does when a check finds damage:

| Value | Effect |
|---|---|
| `fail` (default) | The job fails before its first step, with an error annotation that names the cause and the fix. GitHub then skips the job's steps, except those that also run in a failed job: steps with `if: always()` or `if: failure()`, and the `pre:` scripts of actions. |
| `warn` | The finding is printed as a warning annotation (never an error) and the job runs. |
| `off` | The checks do not run. |

Set the default for every pool with the top-level key `job_hooks` in the provider config, and override it for one pool with `{"job_hooks": "warn"}` in its `extra_specs`. The pool's value wins, then the config's, then `fail`. An unknown value is a config error at load and an `extra_specs` rejection. There is no `allowed_*` ceiling, because a pool that turns a check off gains no privilege and only loses a safety net. The provider always sets the resolved value in the runner container as `GARM_JOB_HOOKS`. Runner images that do not carry the hook ignore it, and a custom image that sets `GARM_JOB_HOOKS` itself gets the same behaviour ([`runner-images/README.md`](../runner-images/README.md#job-started-hook)).

### Never settable from `extra_specs` (structurally)

`docker_host`; any host-socket mount (no such field exists); the `privileged`
flag (derived from `dind_mode` only, capped by `allowed_dind_modes`); the
`garm.docker/*` managed-label set ([ADR-004](adr/ADR-004-teardown-and-orphan-cleanup.md)); a raw image reference; and the
reserved runner-contract env names above.

## Published `extra_specs` JSON Schema (draft-07)

This is the exact schema the binary validates against (`internal/extraspecs/schema.json`):

```json
{
  "$schema": "http://json-schema.org/draft-07/schema#",
  "$id": "https://github.com/TzuH-Hsu/garm-provider-docker/schemas/extra_specs.json",
  "title": "garm-provider-docker extra_specs",
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "flavor": { "type": "string", "minLength": 1 },
    "dind_mode": { "type": "string", "enum": ["none", "privileged-sidecar", "sysbox-runc"] },
    "runner_memory": { "type": "string", "pattern": "^[1-9][0-9]*\\s*(?i:b|kb|mb|gb|kib|mib|gib)?$" },
    "dind_memory": { "type": "string", "pattern": "^[1-9][0-9]*\\s*(?i:b|kb|mb|gb|kib|mib|gib)?$" },
    "runner_cpus": { "type": "string", "pattern": "^([1-9][0-9]*(\\.[0-9]{1,9})?|0\\.(0[1-9][0-9]{0,7}|[1-9][0-9]{0,8}))$" },
    "dind_cpus": { "type": "string", "pattern": "^([1-9][0-9]*(\\.[0-9]{1,9})?|0\\.(0[1-9][0-9]{0,7}|[1-9][0-9]{0,8}))$" },
    "storage_driver": { "type": "string", "enum": ["overlay2", "vfs"] },
    "job_hooks": { "type": "string", "enum": ["fail", "warn", "off"] },
    "runner_labels": { "type": "array", "items": { "type": "string", "minLength": 1 } },
    "dind_cache": { "type": "boolean" },
    "dep_cache": { "type": "array", "uniqueItems": true, "items": { "type": "string", "enum": ["go", "pip", "uv", "npm"] } },
    "cache_tier": { "type": "string", "enum": ["trusted", "untrusted"] },
    "extra_env": {
      "type": "object",
      "additionalProperties": { "type": "string" },
      "propertyNames": { "pattern": "^[A-Za-z_][A-Za-z0-9_]*$" }
    }
  }
}
```

The memory patterns are positive-only (`^[1-9][0-9]*…`, no leading-zero value), the
CPU patterns start at `0.01`, and
`extra_env.propertyNames.pattern` enforces the env-name charset; the operator
allowlist and hard-reserved set are enforced in Go (they cannot be expressed as a
case-insensitive prefix denylist in JSON Schema under RE2).

Field descriptions are carried inline in the emitted schema
(`GetExtraSpecsJSONSchema`); they are elided here for brevity.

### Examples

Select a bigger flavor and a DinD mode the operator allows:

```json
{ "flavor": "large", "dind_mode": "privileged-sidecar", "runner_memory": "12GiB" }
```

Add extra labels and a couple of environment variables (each name must be on the
operator's `[extra_specs].allowed_env` allowlist):

```json
{ "runner_labels": ["gpu", "cuda"], "extra_env": { "MY_CI_FLAG": "on", "TZ": "UTC" } }
```

Rejected examples (each fails closed, before any container is created):

```jsonc
{ "image": "attacker/evil:latest" }              // unknown key: a raw image is not a channel
{ "dind_mode": "privileged-sidecar" }            // if allowed_dind_modes = ["none"]
{ "runner_memory": "64GiB" }                     // if the ceiling is 8GiB
{ "runner_memory": "0GiB" }                      // zero is not a valid limit
{ "runner_cpus": 2 }                             // must be a string: "2"
{ "extra_env": { "RUNNER_EPHEMERAL": "false" } } // hard-reserved name
{ "extra_env": { "RUN_AS_ROOT": "true" } }       // hard-reserved: would run the job as root
{ "extra_env": { "MY_CI_FLAG": "on" } }          // if MY_CI_FLAG is not on [extra_specs].allowed_env
{ "extra_env": { "JIT_CONFIG_ENABLED=false": "x" } } // '=' in the key
```

## Environment variables

The provider reads its settings from the config file, not from the
environment, with the exceptions below. GARM does not hand its own environment
to a provider. It starts the provider with the `GARM_*` variables it sets for
every call ([garm-contract.md](garm-contract.md#invocation)), plus the
variables of its own process whose names start with an entry in the
`[provider.external]` `environment_variables` list (exact names or prefixes;
see GARM's [provider documentation](https://github.com/cloudbase/garm/blob/main/doc/providers.md)).
Two rules of GARM's apply, checked in the source of GARM v0.2.1 and v0.2.2 on
2026-12-06:

- GARM never passes a variable whose name starts with `GARM` this way, even
  when it is listed.
- GARM v0.2.2 also passes the proxy variables (`HTTP_PROXY`, `HTTPS_PROXY`,
  `NO_PROXY`, either case) without being asked. GARM v0.2.1 passes them only
  when they are listed.

```toml
[[provider]]
  name = "docker_local"
  provider_type = "external"
  [provider.external]
    provider_executable = "/opt/garm/providers.d/garm-provider-docker"
    config_file = "/etc/garm/garm-provider-docker.toml"
    interface_version = "v0.1.0"
    environment_variables = ["HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"]
```

| Variable | Effect |
|---|---|
| `GARM_PROVIDER_DOCKER_LOG_LEVEL` | Log level for stderr and the [`[logging]` file](#logging-persistent-log-file): `debug`, `info`, `warn` or `warning`, `error`, in any case. When set to one of these it overrides [`[logging] level`](#logging-persistent-log-file); unset, blank or any other value leaves the configured level, which defaults to `info`. The detached status watcher logs at the level of the call that started it. Because the name starts with `GARM`, GARM's `environment_variables` cannot pass it; it takes effect when you run the binary yourself, or through a wrapper script (below). |
| `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` (either case) | Go's standard proxy settings. They apply to the provider's requests to GARM's metadata and callback URLs, and to a `tcp://` `docker_host`; a `unix://` socket never goes through a proxy. They are passed on to the status watcher (see [`[status_report]`](#status_report-runner-status-reported-to-garm)). They do not reach runner containers; see [a proxy for the runners](#a-proxy-for-the-runners). |
| `SSL_CERT_FILE`, `SSL_CERT_DIR` | Go's system root CA locations on Linux, used to check GARM's metadata and callback URLs over HTTPS together with the `ca-cert-bundle` GARM sends. Passed on to the status watcher. |
| `GODEBUG` | Go runtime settings. Passed on to the status watcher. |

To change the level of every GARM call, set [`[logging] level`](#logging-persistent-log-file).
When the variable is needed instead, point `provider_executable` at a small
wrapper that sets it and replaces itself with the provider:

```sh
#!/bin/sh
GARM_PROVIDER_DOCKER_LOG_LEVEL=debug exec /opt/garm/providers.d/garm-provider-docker "$@"
```

The Docker client does not read `DOCKER_HOST`, `DOCKER_CERT_PATH` or any other
`DOCKER_*` variable: it is built from `docker_host` alone. Runner containers
never inherit the provider's environment; what they get is set by the provider
and, within the [`allowed_env`](#extra_specs-the-extra_env-allowlist) allowlist, by
`extra_specs.extra_env`.

### A proxy for the runners

When a pool or scale set has a proxy in GARM (v0.2.2 or later), the runner and
its DinD sidecar get it as `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`, each also
in lower case. These win over the same names in `extra_specs.extra_env`. The
provider adds `localhost` and `127.0.0.1` to `NO_PROXY`, so that a job still
reaches the services it starts itself.

- The runner uses the proxy to reach GitHub, and passes it on to container jobs
  and container actions. The sidecar's `dockerd` pulls through it. If you set
  `registry_mirrors` to a host on your network, list that host in the proxy's
  `no_proxy`.
- If the proxy inspects HTTPS traffic, set its CA in GARM as well; see
  [A private certificate authority](../runner-images/README.md#a-private-certificate-authority).
- Every job can read these variables, and so can anyone who can inspect
  containers on the host, including a password in the proxy's URL. The provider
  does not log them. If the host's Docker daemon uses a log driver with the
  option `env` or `env-regex`, make sure it does not match these names, or the
  password ends up in the log records.
- `sudo` drops them, so `sudo apt-get` in a job does not use the proxy unless
  the workflow passes them on, for example with
  `sudo --preserve-env=http_proxy,https_proxy,no_proxy`.
- Images that the host's own Docker daemon pulls, such as the runner image, do
  not use this proxy. Set that up in
  [the daemon](https://docs.docker.com/engine/daemon/proxy/).

## Provider config (TOML)

[`examples/config.full.toml`](../examples/config.full.toml) lists every key, with its default or, for the few keys its header names, an illustrative value, and
[`examples/config.minimal.toml`](../examples/config.minimal.toml) is the smallest valid file (only
`runner_image`). A test loads both. The loader ignores unknown keys, so a misspelled key does not take
effect in a real config. Every `CreateInstance` logs one warning that names the unknown keys, and so does
`GetVersion`, the [check to run](install.md#check-the-installed-version) after you edit the file. `GetConfigJSONSchema` emits the machine-readable schema.

| Key | Default | Notes |
|---|---|---|
| `docker_host` | `unix:///var/run/docker.sock` | The provider's own connection to the Docker host. Not settable from `extra_specs`. Use a local `unix://` socket. A `tcp://` address is accepted, but the provider has no TLS client settings, so it would talk plain, unauthenticated HTTP to a daemon listening on TCP, which [hosts.md](hosts.md#docker-daemon) rules out. |
| `runner_image` | required | Must be pinned by a `sha256` digest. |
| `allow_unpinned_runner_image`, `allow_unpinned_dind_image` | `false` | Development only. Each relaxes the digest rule for one image. |
| `dind_mode` | `none` | `none`, `privileged-sidecar` or `sysbox-runc`. Must be in `allowed_dind_modes`. |
| `allowed_dind_modes` | `["none"]` | The ceiling for pools. See above. |
| `dind_image` | unset | Required when `dind_mode` is not `none`, and checked at load whenever it is set. Digest-pinned. |
| `storage_driver` | `overlay2` | `overlay2` or `vfs`. |
| `job_hooks` | `fail` | `fail`, `warn` or `off`. What the runner image's job-started hook does when a check finds damage. A pool can override it with `extra_specs.job_hooks`. See [Job hooks](#job-hooks-job_hooks). |
| `registry_mirrors`, `insecure_registries` | empty | See the next section. |
| `[resources]` `runner_memory`, `dind_memory` | unset (unlimited) | Byte sizes such as `8GiB` or `512MiB`: a whole number with an optional `B`, `KB`, `MB`, `GB` (decimal) or `KiB`, `MiB`, `GiB` (binary) suffix, in any case. `8GB` and `8GiB` are different sizes, and fractions such as `1.5GiB` are rejected. They are the ceilings for `extra_specs`. |
| `[resources]` `runner_cpus`, `dind_cpus` | unset (unlimited) | A number of CPUs in quotes, such as `"2"` or `"1.5"`: at least `0.01`, at most nine decimals. `"0"` means unlimited, and in a `[flavors.<name>]` table it lifts the `[resources]` cap for that flavor. A hard cap, like Docker's `--cpus`. They are the ceilings for `extra_specs`. See [CPU limits](#cpu-limits). There are no PID limits. |
| `[network]` `internal` | `false` | Docker's `internal` flag on each job network. `true` leaves the job network without a route to other networks, but a job still reaches services on the Docker host that listen on all interfaces, through the network's gateway address. It is not a way to protect the host: see [traffic from jobs to the host](hosts.md#traffic-from-jobs-to-the-host) for a firewall rule and for what a runner needs with this setting. |
| `[network]` `enable_job_network` | `true` | Reserved. The network is always created, and a warning is logged if this is `false`. |
| `[cache]` `enabled` | `true` | Turns the persistent caches off, including the externals volume. JavaScript actions then cannot run in container jobs in DinD modes. |
| `[cache]` `generation`, `pnpm_major` | `"1"`, `"9"` | Salts in the volume names. A new value starts a new volume. `pnpm_major` must match the pnpm in the runner image. |
| `[cache]` `toolcache_path`, `pnpm_store_path` | `/opt/hostedtoolcache`, `/opt/pnpm-store` | Absolute, canonical, different from each other, and not under a reserved runner mount. |
| `[cache]` `allow_org_shared` | `false` | Allows organization and enterprise pools persistent caches. It treats the whole organization as one trust domain. |
| `[cache]` `stale_cache_eviction_days` | `30` | Age after which a cache volume is logged as stale. Nothing is deleted. `0` turns the age check off. |
| `[cache]` `diagnostic_log_retention_days` | `7` | Entries of the diagnostic-log volume older than this are deleted by the provider: files, any other entry that is not a directory, and empty directories. The age counts from the last modification or the last inode change, whichever is older, so a file dated in the future is deleted too. `0` deletes entries as soon as a prune round runs, whatever their age. The runner's own `pages` and `blocks` directories are kept, and with a retention below 6 days files in them are deleted only after 6 days: they hold the log of a running job until it is uploaded, and a job can run for 5 days. The `Runner_*.log` and `Worker_*.log` files of a running job have no such protection, so with a very short retention the runner diagnostic archive that `ACTIONS_RUNNER_DEBUG` uploads can lack them. A custom runner image needs a `find` that has `-cmin`: GNU findutils has it, Alpine's BusyBox does not. Without it nothing is deleted, and the provider's log has a warning. |
| `[extra_specs]` `allowed_env` | empty | See above. |
| `[status_report]` `timeout_seconds` | `90` | `0` to `600`. |
| `[dind_cache]` | off | The DinD image cache. See below. |
| `[host_gc]` | `mode = "log"` | Host space management. See below. |
| `[dep_cache]` | off | The per-repository dependency cache (experimental, Go only). See below. |
| `[logging]` `file` | unset | See below. |
| `[logging]` `level` | `info` | `debug`, `info`, `warn` (or `warning`), `error`. `GARM_PROVIDER_DOCKER_LOG_LEVEL` overrides it. See below. |
| `[flavors.<name>]` | none | `runner_image`, `runner_memory`, `dind_memory`, `runner_cpus`, `dind_cpus`. Unset fields use the top-level value. |

### CPU limits

Without `runner_cpus` and `dind_cpus`, a job can use every core of the host. To
keep some for other work:

```toml
[resources]
  runner_cpus = "4"
  dind_cpus   = "2"
```

- **Each value caps one container.** The job's steps run in the runner.
  `docker build`, container jobs, service containers and everything else the job
  starts through Docker run in the sidecar and share `dind_cpus`. One DinD job
  can therefore use up to `runner_cpus + dind_cpus`.
- **There is no cap across jobs.** For each pool, multiply that sum by the
  number of runners GARM may start, add the pools up, and keep the total below
  the host's CPU count by what the other work needs.
- **It is a ceiling, not a reservation.** A job at its cap is slowed down, not
  stopped, and it cannot borrow idle cores.
- **Most tools still see every core.** They report the host's CPU count, and so
  does `nproc` before GNU coreutils 9.8. `make -j$(nproc)` on a 16-core host then
  starts 16 compilers on a 4-CPU cap, which costs memory and can be slower than
  `-j4`. Set the parallelism in the workflow. Some runtimes, such as Go 1.25 and
  later and current JVMs, read the limit themselves.
- **`dind_cpus` needs a private cgroup namespace**, Docker's default on cgroup
  v2. If the host's daemon sets `default-cgroupns-mode` to `host`, the containers
  that a job starts can run outside the sidecar's cgroup and exceed the cap.
- **The value must fit the host.** Docker refuses to create a container with
  more CPUs than the host has, so every create of that pool fails (see
  [troubleshooting](troubleshooting.md#creates-fail-range-of-cpus)). The
  provider does not check this when it loads the config.
- **The provider's own helper containers are not capped.** They seed, clean and
  inspect volumes, mostly while a job starts or ends.

**Downgrading.** Remove `runner_cpus` and `dind_cpus` from every pool's
`extra_specs` first, then install a release without them: an older release
rejects the unknown keys, and every create on that pool fails. It ignores the
same keys in `[resources]` and `[flavors.<name>]`, so its containers have no CPU
limit.

### Registry mirrors for the sidecar

Two optional top-level keys, next to `dind_image` and `storage_driver`, configure
the registry settings of every DinD sidecar's `dockerd`. They are emitted as
typed flags appended after the fixed ones (`--host`, `--storage-driver`,
`--group`), in the configured order: one `--registry-mirror=<url>` per mirror,
then one `--insecure-registry=<entry>` per entry.

```toml
registry_mirrors    = ["http://mirror.lan.example:5000"]
insecure_registries = ["registry.lan.example:5001"]
```

| Key | Entries | Default |
|---|---|---|
| `registry_mirrors` | A bare origin: `http://` or `https://`, a host, an optional port, and no path (a single trailing `/` is allowed), query, fragment or userinfo. | empty (no flag) |
| `insecure_registries` | `host[:port]` (a DNS name, an IPv4 address, or an IPv6 address, bracketed when it carries a port) or a CIDR such as `192.168.0.0/16`. Never a URL. | empty (no flag) |

- **Config only, global only.** They are not `extra_specs` keys (`extra_specs`
  rejects them, as it rejects any key outside its allowlist) and not
  `[flavors.<name>]` fields. A provider config describes one Docker host, and a
  mirror is a property of that host's network, so a per-flavor override has no
  use that the global setting does not cover.
- **Validated at load**, whatever `dind_mode` is, so a typo fails at startup. A
  malformed entry, or a duplicate (mirrors compare case-insensitively and
  ignore one trailing `/`; CIDRs compare by their masked form), is rejected
  with an error that names the key and the entry. The rules follow dockerd's
  own registry configuration, a little stricter in five places: a mirror may
  not have a path, a mirror's scheme must be lowercase, an insecure registry
  may not carry a scheme, duplicates are rejected instead of dropped, and
  ports are 1-65535.
- **Address the mirror from inside the sidecar.** Use the Docker host's LAN IP
  or a DNS name, and not an address in `172.17.0.0/16` such as the host's
  `docker0` gateway `172.17.0.1`: the sidecar's own `dockerd` owns a `docker0`
  bridge with that range in the shared network namespace, so the address
  reaches the nested bridge, the dial is refused, and dockerd falls back to
  Docker Hub without any error (pulls succeed, but not through the mirror;
  check the mirror's access log). See
  [`dind-image-pulls.md`](dind-image-pulls.md#reachability).
- **Docker Hub only.** dockerd consults `registry_mirrors` only for Docker Hub
  images, tries the mirrors before Hub, and falls back to Hub when a mirror is
  unreachable or does not have the image. Pulls from other registries are not
  redirected; see [`dind-image-pulls.md`](dind-image-pulls.md).
- **An `http://` mirror needs no `insecure_registries` entry.** dockerd takes
  the scheme from the mirror URL, so a mirror configured as `http://host:5000`
  is contacted over plain HTTP whether or not it is also listed as insecure.
  This follows from Moby's registry code for the Engine 29.x line, for both the
  classic graph-driver and the containerd image-store pull paths, and was
  confirmed on Engine 29.9.2. An `insecure_registries` entry matters for an
  `https://` mirror whose certificate the sidecar does not trust (it turns off
  certificate verification for that host), and for non-mirror registries that
  jobs pull from by name over plain HTTP.
- **Logged.** When either list is non-empty, `CreateInstance` logs the
  effective values at sidecar creation.
- **Do not combine with a custom `dind_image` that sets the same options.** A
  `daemon.json` in the image with `registry-mirrors` or `insecure-registries`
  conflicts with these flags, and dockerd refuses to start ("the following
  directives are specified both as a flag and in the configuration file"), so
  every DinD job fails waiting for the daemon. Use either the config keys or
  the image's `daemon.json`, not both.

The keys appear in the machine-readable schema (`GetConfigJSONSchema`) and,
with illustrative values, in `examples/config.full.toml`. The setup around the
mirror itself (running a pull-through cache, reachability, TLS) is covered in
[`dind-image-pulls.md`](dind-image-pulls.md).

### Flavors

A `[flavors.<name>]` entry overrides `runner_image`, `runner_memory`,
`dind_memory`, `runner_cpus` and/or `dind_cpus` for the pools whose `extra_specs` select it by name. The usual
case is running some pools on the Ubuntu 26.04 runner image while the default
stays on Ubuntu 24.04 (see [`runner-images/README.md`](../runner-images/README.md)):

```toml
# Default for every pool: the Ubuntu 24.04 runner image.
runner_image = "ghcr.io/tzuh-hsu/garm-runner-noble@sha256:<digest>"

# Pools with extra_specs {"flavor": "resolute"} run the Ubuntu 26.04 image
# (GCC 15, LLVM 22).
[flavors.resolute]
  runner_image = "ghcr.io/tzuh-hsu/garm-runner-resolute@sha256:<digest>"
```

A flavor's `runner_image` must be digest-pinned like the top-level one. Pools
of one repository on the two images get separate toolcache and pnpm store
volumes (keyed on the image's `garm.docker/os-release` label,
[ADR-003](adr/ADR-003-cache-keying-and-lifecycle.md)) and share its diagnostic-log volume.

### `[extra_specs]` (the `extra_env` allowlist)

The `extra_env` allowlist is an operator opt-in. It defaults to empty (a pool can
set no extra env at all); add the names you trust a pool admin to set:

```toml
[extra_specs]
# Environment-variable NAMES a pool's extra_specs.extra_env may set. Default empty.
# Hard-reserved names (RUNNER_*, DOCKER_*, GARM_*, RUN_AS_ROOT, PATH, LD_*, ...) are
# rejected even if listed here.
allowed_env = ["MY_CI_FLAG", "TZ"]
```

### `[status_report]` (runner status reported to GARM)

After the runner container is started, its credentials are delivered, and it
is verified running, the provider reports the runner's status to GARM's
instance callback (`POST {callback-url}/status`, authenticated with the
instance token it already holds for the credential fetch):

1. `installing` right away;
2. `idle` once the runner's own stdout shows `Listening for Jobs` (read
   through the Docker logs API), waiting at most `timeout_seconds`.

Neither report is made inside `CreateInstance`: a detached watcher process
(the provider binary re-executed in its own session) makes both, so
`CreateInstance` returns as soon as the runner is started and the watcher has
received its request (a handoff bounded by 5 seconds). See "Interaction
   with GARM's provider timeouts" below.

Only **JIT** runners are reported (scale sets always use JIT; pools do unless
`disable_jit_config` is set). A non-JIT runner registers inside the container,
so GARM has no agent ID for it until its own bootstrap reports one with `idle`;
an ID-less report would leave GARM unable to remove the runner's GitHub
registration on delete. Non-JIT pools do not need the reports: pools move
runners to `active` with forced updates.

**Log driver.** Detection reads the runner's stdout through the Docker logs
API, which works with the daemon's default `json-file` and `local` drivers (and
remote drivers with dual logging enabled). With the `none` driver the daemon
refuses to return logs ("configured logging driver does not support reading"),
so the provider falls back to waiting for the runner's `Runner.Listener`
process (via `docker top`) to stay up for 5 seconds, within the same
`timeout_seconds`, and records that in the `idle` event message. The fallback is weaker evidence (the
listener process starts slightly before it is connected to GitHub), so prefer a
readable log driver. The provider never changes the container's log driver.

A readiness signal is confirmed against the container's state before `idle` is
reported: a stopped container's logs still replay a `Listening for Jobs` line
it printed before exiting, so a runner that is no longer running is reported
as an exit instead (below).

**Runner exits.** A runner that stops before it was reported `idle` is reported
`installing` again with a message such as `runner exited with code 1 before it
was listening for jobs, at <time>; last output: ...`. It has the exit code, "out
of memory" when Docker's OOM flag is set, how far the runner got, and up to 1000
bytes of the runner's last output, screened like the
[exited-runner line](#logging-persistent-log-file). Read it with
`garm-cli runner show` within a few minutes: the provider removes an exited
runner 2 minutes or more after its exit, GARM then deletes its own record of the
runner, and the message goes with it, roughly 2 to 10 minutes after the exit. The
lasting record is the provider's log, so set
[`[logging] file`](#logging-persistent-log-file) to keep it. A runner that missed `timeout_seconds` is still watched
for its exit until 10 minutes after the watcher started, because the image's
entrypoint gives up on the Docker daemon only after 120 seconds. A runner that was
deleted, or that finished its job, is not reported. The status stays `installing`:
`failed` would make a scale set replace the runner within seconds, again and
again if the image is broken. In a pool, an exit report postpones the removal of
the dead runner by up to 5 minutes.

An exit after `idle` is not reported to GARM: GARM (v0.2.1 and v0.2.2) refuses the
instance token once the runner is `idle`. Look for the exited-runner line in the
provider's log instead.

If the runner is not listening in time, it is left `installing`, so GARM's
`runner_bootstrap_timeout` still reaps it if it never comes up. `idle` is never
reported early for that reason. A Docker daemon that restarts in the meantime
with `live-restore` ends neither the runner nor the wait: the watcher asks again
until `timeout_seconds`. Both reports are best-effort: a callback error
never affects `CreateInstance`. If the watcher cannot be started, `CreateInstance`
logs a warning (token redacted) and still succeeds. If the `installing` report
fails, the watcher does not wait for the runner. A watcher that gives up
on `idle` (timeout, or the runner container stopped) reports `installing` once more
with a message saying why, so the outcome is visible in GARM's instance events
(`garm-cli runner show`). The watcher's stdout and stderr are `/dev/null`, so it
never holds GARM's pipes open. Its warnings (a failed status report, for
example) go to the [`[logging]` file](#logging-persistent-log-file) when one is
set; otherwise they are discarded, and GARM's events and the runner status are
where its result shows.

**Interaction with GARM's provider timeouts.** GARM v0.2.1 puts no deadline on
a provider's `CreateInstance` call. Newer GARM (from
[cloudbase/garm#817](https://github.com/cloudbase/garm/pull/817), released in
GARM v0.2.2) bounds it by the pool's or scale set's `runner_bootstrap_timeout`
and, if set, the smaller `[provider.external].exec_timeout_seconds`; on expiry
GARM kills the provider binary and marks the create failed. Because only the
watcher handoff runs inside `CreateInstance`, neither the callback's latency
nor `timeout_seconds` counts against either limit, and no coordination with
them is needed. The watcher
holds the instance token in memory until the runner is `idle` or has exited, and for
at most 10 minutes plus about 30 seconds for its final report, then exits; it receives the token over a private
stdin pipe, never through its command line or environment. The provider's
proxy settings (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, either case) travel the
same way, so the watcher's requests to GARM and to a `tcp://` Docker host take
the same network path as the provider's own; proxy credentials are never
logged. `SSL_CERT_FILE`, `SSL_CERT_DIR` and `GODEBUG` (when set) are the only
variables in the watcher's own environment: Go's Unix root-CA loader honours
the first two, so a GARM callback trusted through them rather than the
bootstrap CA bundle stays trusted, and the runtime reads `GODEBUG` at start-up.
They hold no secrets. If GARM (or its
service manager) is restarted while a watcher runs, the watcher may be stopped
with it; the runner then stays `installing` and GARM's bootstrap timeout
applies.

**GARM in a container: run it with an init.** When the provider exits, the
detached watcher is adopted by PID 1 of its PID namespace, which must wait for
it when it finishes. systemd (GARM as a service) does. In a container, PID 1 is
whatever the image starts. In GARM's own image that is `/bin/garm` (its
`ENTRYPOINT`), and GARM's Docker quickstart starts it without an init, and
GARM never waits for processes it did not start, so each finished watcher
would stay a zombie (one per runner) until the container restarts. Start GARM's
container with an init: `docker run --init`, or `init: true` for the service
in Docker Compose.

The provider checks this itself: it reads `/proc/1/comm` and detaches the
watcher only when PID 1 is a known init (`systemd`, `docker-init`, `tini`,
`dumb-init`, `catatonit`, `s6-svscan`, and similar). Otherwise it logs a
warning and runs the watcher inside `CreateInstance` instead, so
`CreateInstance` then takes up to `timeout_seconds` (plus the two reports)
longer. That watcher does not wait for an exit past `timeout_seconds`. GARM v0.2.1 does not bound `CreateInstance`; on GARM versions that do
(`exec_timeout_seconds`, `runner_bootstrap_timeout`), keep `timeout_seconds`
plus about a minute below that bound, or run GARM with an init.

This is required for **GARM v0.2.1 scale sets**: their job-started handler moves
a runner to `active` with a checked status transition that only `idle` (or
`offline`) may take, so a runner left at GARM's initial `pending` stalls the
scale-set listener until GARM removes the runner. Upstream relaxed this in
[cloudbase/garm#817](https://github.com/cloudbase/garm/pull/817) (commit
`1a9aeff2`), released in GARM v0.2.2. Pools work either
way and also get accurate status.

```toml
[status_report]
# Bound on the detached watcher's wait for "Listening for Jobs".
# Default 90; range 0-600. CreateInstance itself does not wait.
# 0 disables status reporting entirely (no callback is made).
timeout_seconds = 90
```

| Key | Type | Default | Bound |
|---|---|---|---|
| `timeout_seconds` | integer | `90` | `0`–`600`; `0` disables |

The callback URL gets the same transport rules as the metadata URL (https, or
plain http only to a loopback host; no userinfo; `ca-cert-bundle` honored), and
no redirect is followed. The runner container is unchanged: it never sees the
instance token or the callback URL, and `docker inspect` shows neither. This
key is config-only; `extra_specs` cannot change it.

### `[dind_cache]` (DinD image cache)

A pool that builds or pulls the same images in every job can keep the sidecar's
images and build cache between jobs. The provider then mounts a persistent,
per-pool **slot** as the sidecar's `/var/lib/docker` instead of a fresh per-job
volume, and scrubs the slot before each job: containers, volumes, networks and
the daemon's configuration state go, image layers and (by default) only pulled
images stay. The design, the scrub table and the failure handling are in
[ADR-006](adr/ADR-006-dind-image-cache.md). It is **off by default** and takes
two switches: the operator ceiling below, and `{"dind_cache": true}` in a pool's
`extra_specs`.

```toml
[dind_cache]
enabled = true          # operator ceiling; default false
slots_per_pool = 2      # 1-8; one slot is one concurrent job's data root
max_size_gib = 20       # images + build cache per slot before the scrub trims it
min_free_gib = 10       # below this free space, the scrub wipes the slot and the largest idle one
max_idle_days = 14      # slots unused this long are wiped by the GC round; 0 = never
retain = "pulled"       # "pulled" (default) or "all"
scrub_timeout_seconds = 300 # 30-600
untrusted = "wipe"      # "wipe" (default) or "keep"; see "Trusted refs" below
trusted_events = ["push", "schedule", "workflow_dispatch", "merge_group"]
untrusted_actors = ["dependabot[bot]", "renovate[bot]"]
```

| Key | Type | Default | Notes |
|---|---|---|---|
| `enabled` | bool | `false` | The ceiling. With it off, `ValidatePoolInfo` rejects `dind_cache`, and a pool that still has it gets a per-job data root. |
| `slots_per_pool` | integer | `1` | `1`–`8`. A job that finds every slot leased falls back to a per-job data root. |
| `max_size_gib` | integer | `20` | `>= 1`. Images and build cache above this are pruned at the scrub. |
| `min_free_gib` | integer | `10` | `>= 0`. When free space on the host's Docker data root is below this after the scrub, the leased slot is wiped and so is the largest idle slot of this provider that holds data (by recorded usage, then the oldest lease), unless the create is too close to the orphan sweep's in-flight deadline to finish that wipe, when it is skipped and logged as `low_free_idle_wipe_skipped_deadline`. `0` turns the check off. |
| `max_idle_days` | integer | `14` | `>= 0`. `0` turns the idle wipe off. A slot volume is never removed by the provider, only emptied. |
| `retain` | string | `"pulled"` | `pulled` keeps only images whose digest came from a registry. `all` also keeps the build cache of images the jobs built. Every tag is removed either way: a pulled image stays under a `garm-slot-hold-<image ID>` tag, and a job's `docker pull` resolves its usual tag again and reuses the image. |
| `scrub_timeout_seconds` | integer | `300` | `30`–`600`. The scrub helper is killed after this, and the job falls back to a per-job data root. |
| `untrusted` | string | `"wipe"` | `wipe`: a slot's state carries forward only from a job that attested a trusted ref; any other job's slot is wiped before the next job. `keep`: no trust check, every job's state carries forward. |
| `trusted_events` | array of strings | `["push", "schedule", "workflow_dispatch", "merge_group"]` | GitHub Actions events whose jobs may attest a trusted ref. Each must be one of `push`, `schedule`, `workflow_dispatch`, `merge_group`, `release` or `repository_dispatch`; with any other event the config fails to load. See "Which events may be listed" below. |
| `untrusted_actors` | array of strings | `["dependabot[bot]", "renovate[bot]"]` | Logins whose jobs never attest a trusted ref, matched without regard to case against both the actor and the triggering actor. At most 32 GitHub logins, optionally with `[bot]`. |

The table is validated only when `enabled = true`, and none of its keys can be
set from `extra_specs`.

Who may use it:

- **Only `privileged-sidecar` pools of a repository-scoped entity.** The
  slot is keyed on the repository, the pool, the storage driver and the DinD
  mode. `sysbox-runc`, `none`, and organization or enterprise pools always get
  a per-job data root.
- **Only pools whose jobs are all trusted.** A privileged sidecar is
  host-root-equivalent, and a job can leave an image under a tag that a later
  job of the same pool runs. The scrub removes every tag, so a job pulls its
  tags again through the registry, but it cannot judge content. Do not enable it on
  a pool that runs public-repository or fork pull-request jobs.
- **Route dependency-update and fork pull-request jobs elsewhere.** Give them
  a second pool without `dind_cache` and pick the label in the workflow:

  ```yaml
  runs-on: ${{ (github.actor == 'dependabot[bot]' || github.actor == 'renovate[bot]' || github.event_name == 'pull_request_target' || (github.event_name == 'pull_request' && github.event.pull_request.head.repo.fork)) && 'docker-ephemeral' || 'docker-cached' }}
  ```

  The labels are examples; use the labels of your two pools.
- **Keep `retain = "pulled"`** unless the jobs rebuild the same images, so the
  next job's build finds its layers in the build cache. With `all`, the build
  cache stays until the size cap or the idle wipe removes it. A built image does
  not stay under its name: the scrub removes its tags, Docker then deletes it,
  and the next build of it reuses the cached layers.

**Trusted refs (`untrusted = "wipe"`).** This is defense in depth, not a
security boundary: it narrows which jobs can leave state for later jobs of the
pool, but routing untrusted jobs to a pool without `dind_cache` stays the
primary control. It follows the cache scoping that hosted CI systems use: a
cache written by a pull-request or feature-branch job is not restored on the
default branch, and protected branches keep a cache of their own.

- At the lease, the provider marks the slot untrusted with a fresh per-job key
  and delivers a request (the key, the instance, its create nonce and the two
  lists) to the runner's filesystem.
- Before the first step, the runner image's `slot-trust.sh` hook reads the
  request, deletes it, and writes an attestation signed with the key
  (HMAC-SHA256 over the instance, the nonce and the verdict). A job is trusted
  when its event is in `trusted_events`, neither its actor nor its triggering
  actor is in `untrusted_actors`, and its ref is the repository's default
  branch (the merge queue's base for `merge_group`).
- **Which events may be listed.**
  `trusted_events` accepts only events that need write access to the repository
  to trigger, and `schedule`. The default branch alone does not make a job
  trusted: `pull_request_target`, `issue_comment`, `issues`, `workflow_run` and
  others run there for people without write access. `pull_request`,
  `pull_request_review` and `pull_request_review_comment` are refused as well:
  before the merge their ref is never the default branch, and after it their ref
  is the branch merged into, where the hook cannot tell a fork's pull request
  from the repository's own. `release` is accepted but has no effect, because
  its ref is a tag. List `repository_dispatch` only when whatever sends it does
  not pass on a pull request or a comment for the workflow to build.
- At teardown the provider reads both files. Only when the request is gone
  and the attestation says trusted with a valid signature does it replace the
  slot's mark with a trusted record, a never-started `garm-dind-trusted-*`
  container. A request still present (the hook never ran), a missing,
  malformed or forged attestation, or a runner already gone leaves no record.
- At the next lease, the slot keeps its state only when it has a trusted
  record and no mark; the lease removes the record, so every job must earn it
  again. Anything else (no record, a mark, a container the provider does not
  own under either name, a mark that cannot be looked up) wipes the slot
  first, and a record that cannot be looked up or removed makes the job use a
  per-job data root instead of the slot. Removing the
  mark or the record by hand, for example with `docker container prune`, only
  causes a wipe. A fresh or emptied slot has nothing to wipe.

The hook needs `openssl` or `python3` in the runner image, and `jq` or
`python3` to read the event payload; the shipped images have them. An image
without the hook never attests, so its slot is wiped before every job and the
cache does nothing: set `untrusted = "keep"` for such images only if every job
of the pool is trusted. Privileged job code can still defeat the check, for
example by reading the request before the hook runs.

What you see:

- Every DinD create logs one `CreateInstance: DinD data root` line with
  `dind_state=slot` or `dind_state=ephemeral`, the fallback reason, the slot,
  the scrub duration, image and build-cache usage before and after, the actions
  taken and the free space. With the trust check on, the actions include
  `trusted_record_consumed` (the last job attested) or `no_trusted_record`
  (it did not, so a slot holding data shows `wipe:untrusted`). A record that
  cannot be looked up or removed falls back with
  `fallback_reason=trust_record_not_cleared`.
- The sidecar carries the labels `garm.docker/dind-state` (`slot` or
  `ephemeral`) and, on a slot, `garm.docker/dind-slot` (the slot volume).
- At teardown, one `teardown: DinD slot trust` line per slot with
  `slot_trust` and `slot_trust_reason` (for example `hook_not_run`,
  `no_attestation`, `signature_mismatch`, or the hook's own reason such as
  `event_not_trusted`). The check gives up after 10 seconds, so a slow Docker
  daemon does not hold up the delete; the slot is then wiped before its next job.
- A slot whose job failed to start, or was rolled back, is wiped before the next
  job. A slot that fails twice in a row is skipped until the idle GC round or an
  operator clears it.

**Downgrading.** Remove `dind_cache` from every pool's `extra_specs` first, then
install a release without this feature: an older release rejects the unknown
`extra_specs` key, and every create of such a pool would fail. The slot volumes
(`garm-dind-slot-*`) stay behind; remove them with `docker volume rm` once no
sidecar uses them, and the trust check's `garm-dind-untrusted-*` and
`garm-dind-trusted-*` containers with `docker rm`.

### `[host_gc]` (host space management)

The provider keeps cache volumes and pulls runner and DinD images, and it never
reclaims them by itself. Host GC adds a **round** that measures the Docker
host's space and decides what the provider could reclaim: cache volumes that no
provider config still uses, and runner and DinD images that a config change
retired. The design is [ADR-007](adr/ADR-007-host-cleanup.md). The default,
**log only**, computes and logs every decision and writes only its own records;
it deletes no cache volume and no image. **`mode = "act"`** also wipes the
eligible cache volumes and removes the eligible images (see
[What `act` deletes](#what-act-deletes)). It is opt-in in this release.

```toml
[host_gc]
mode = "log"                    # "log" (default), "act" or "off"
volume_grace_minutes = 30       # 25-1440
image_grace_hours = 24          # 1-720
evidenced_image_grace_days = 7  # 1-90
keep_previous_images = 1        # 0-3 per lineage
probe_interval_minutes = 15     # 5-1440, or 0 to turn the disk probe off
soft_free_percent = 20          # soft: free < min(20% of the filesystem, soft_free_cap_gib)
soft_free_cap_gib = 50
hard_free_percent = 10          # hard: free < min(10%, hard_free_cap_gib)
hard_free_cap_gib = 20
soft_free_inodes_percent = 10
hard_free_inodes_percent = 5
job_reserve_gib = 2             # added per allocation created since the last probe
layer_filesystem = "advisory"   # "advisory", "use" or "ignore"
hard_pressure_action = "log"    # "log" (default) or "refuse" (needs mode = "act" and the probe)
evict_current_caches = "never"  # only "never" in this release
```

| Key | Type | Default | Notes |
|---|---|---|---|
| `mode` | string | `log` | `log` runs the rounds described below. `act` runs the same rounds and also wipes and removes what they find eligible ([What `act` deletes](#what-act-deletes)). `off` runs none: `ListInstances` and `CreateInstance` run the housekeeping inline as before, with no probe and no records. With `off`, the other keys are not checked. |
| `volume_grace_minutes` | integer | `30` | `25`–`1440`. How long a cache volume must stay superseded, from its first record, before it counts as eligible. |
| `image_grace_hours` | integer | `24` | `1`–`720`. How long a retired image is kept, from its retirement. |
| `evidenced_image_grace_days` | integer | `7` | `1`–`90`. The grace of an image that only an externals volume of this controller proves it ran. |
| `keep_previous_images` | integer | `1` | `0`–`3`. Retired images kept per lineage (the top-level runner image, each flavor's, the DinD image) for a rollback. |
| `probe_interval_minutes` | integer | `15` | `5`–`1440`, or `0` to turn the disk probe and every pressure level off. Under soft or hard pressure the round probes every time. |
| `soft_free_percent`, `soft_free_cap_gib` | integer | `20`, `50` | Soft pressure is free space under the smaller of the two, so a large disk is not held to a large percentage. Percentages are `1`–`90`. |
| `hard_free_percent`, `hard_free_cap_gib` | integer | `10`, `20` | The same for hard pressure. Each may not exceed its soft value. |
| `soft_free_inodes_percent`, `hard_free_inodes_percent` | integer | `10`, `5` | Free inodes under this percentage is pressure too. The hard value may not exceed the soft one. |
| `job_reserve_gib` | integer | `2` | `0`–`1024`. Added to each threshold for every allocation created since the last probe. |
| `layer_filesystem` | string | `advisory` | How a `/` reading on a different filesystem from the volumes counts: `advisory` logs it and warns when it would be under pressure, but sets no level; `use` counts it; `ignore` does not read it. Use `use` only where layers live on their own filesystem without a per-container `size` quota. |
| `hard_pressure_action` | string | `log` | What hard pressure does to new runners. `log` creates them as usual. `refuse` fails a `CreateInstance` while the newest probe reads hard pressure and the newest round tried to reclaim (below); GARM retries the create later. `refuse` needs `mode = "act"` and a `probe_interval_minutes` other than `0`. |
| `evict_current_caches` | string | `never` | Only `never` is accepted in this release. |

**What a round does.** At most once per controller every 5 minutes:

- `ListInstances` and `CreateInstance` no longer run the housekeeping
  themselves. Within 5 seconds a call publishes its provider entry's
  protection record when due (a never-started `garm-gcprot-*` container listing
  the images and cache salts this config file uses), claims the window's round
  (a never-started `garm-hostgc-*` container; a peer gets a conflict and does
  nothing), and starts the round as a detached process of the provider binary,
  released like the status watcher. A call never waits for the round, and past
  5 seconds it abandons the rest of its observation.
- The round runs the housekeeping the calls used to run (the leaked-helper
  reaper, the stale-cache and cruft reports, the diagnostic-log prune and the
  `[dind_cache]` idle-slot GC), each on its own interval as before. It then
  merges every controller's protection records, decides which cache volumes
  are superseded and which images are retired, writes the records that hold
  those times (empty `garm-gcrecord-*` volumes, never mounted), probes the
  disk, and stores its summary on a result container. It stops itself 12
  minutes after it starts.
- The orphan sweep and the create-path slot scrub stay in the calls.
- Volume decisions are made only when every read succeeded and every active
  controller (one with a managed container created in the last 24 hours) has a
  fresh, complete protection record; otherwise the round says why
  (`protection = stale`, `incomplete` or `unpublished`) and records nothing for
  volumes. A removed provider entry, or a controller on an older provider
  version, therefore keeps volume decisions log-only for up to 24 hours, or
  until it is upgraded. A protection record is fresh for 15 minutes, so a host
  whose calls are rare keeps them log-only between calls; a timer (below)
  closes that gap.

**Requirements.**

- **An init where the provider runs.** The round is a detached process, as the
  status watcher is. When GARM runs in a container, start it with an init
  (`docker run --init`, or `init: true` in Compose). Without one, calls keep the
  housekeeping inline as before, the host gets no disk probe, and the newest
  result carries the `no_reaper` notice. The same fallback applies when the
  round cannot be started (`start_failed`) or the runner image is not present
  locally. A call records either notice at most once a day. An entry without its
  `runner_image` still publishes its protection record while one of its flavor
  images or its DinD image is present.
- **A `[logging]` file.** Recommended whenever `mode` is not `off`: a round's
  lines, including per-volume and per-image detail at `debug`, reach only that
  file. Without it the round still stores its summary, and the result carries
  the `no_log_file` notice.

**Disk probe.** When due, the round runs one short helper from the runner
image with no network. It mounts a probe volume (`garm-gc-probe-*`) read-only,
reads `stat -f` for `/` and for that volume, and stores the reading on a
`garm-gcprobe-*` container. It also makes a few empty directories in its own
writable layer, to see whether both readings change together: if they do, image
layers and volumes share a filesystem and it is reported once, as `both`.
Otherwise it is reported as `volumes` and `layers`. That can also happen with one
filesystem: on btrfs, on a full disk, or while other writers are very busy. Free space is compared with each threshold plus the
job reserve; a level ends only when free space is 5% of the filesystem above its
threshold, so it does not flap. A helper that cannot be created because the
daemon reports no space left is hard pressure; any other failure keeps the
previous level for one more interval and then reports `unknown`. On a disk so
full that Docker cannot even create the container that claims a round, no round
runs and there is no reading: see "Where to read it" below.
Each probe also
reports the size of the daemon's build cache; under pressure, the round names
the build cache when it holds more than a quarter of the used space (see
[Disk space and the build cache](hosts.md#disk-space-and-the-build-cache)). The
round warns when `[dind_cache].min_free_gib` lies above the hard threshold.

#### What `act` deletes

With `mode = "act"`, a round that holds the burst guard (`garm-dind-slot-prune`,
the lock the `[dind_cache]` slot GC uses) acts on what it decided in the same
round. Nothing is deleted on a decision that `log` would not also have printed
as eligible.

- **Cache volumes are emptied, not removed.** An eligible superseded cache
  volume is wiped by a short helper (`garm-wipe-<hash>`) from the runner image,
  with no network and only that volume mounted, under `timeout -s KILL 300`. It
  moves the volume's entries into a trash directory and removes them, so a
  killed wipe leaves whole entries and `.garm-trash` only, which the next wipe
  or seed copes with. The empty volume stays (`shells` in the summary); remove
  it with `docker volume rm` when you want its name back.
- **Each wipe is claimed first.** Before its helper, the round creates a
  never-started tombstone container (`garm-reclaim-<hash>`, role
  `reclaim-tombstone`) named after the volume; a create that pins that volume
  checks for it afterwards and, if it exists, fails closed so GARM retries with a
  fresh lookup. The round then re-inspects the volume (same identity labels and
  creation time as its listing) and lists its users; any container other than
  the helper aborts the wipe. A toolcache or pnpm tombstone goes as soon as the
  helper is gone. An externals tombstone is kept for 30.5 minutes after the wipe
  began, since a partly wiped externals volume is not valid for a create that saw
  it before; a completed externals wipe lets new creates through at once. A wipe
  that stops before it moved anything (a live user, or the seed lock busy)
  releases its tombstone at once.
- **A create that runs too long fails closed.** When a runner create's post-pin
  check (after its cache pin and tombstone checks) runs more than 20 minutes (the
  in-flight create deadline) after its allocation's claim network, by the
  daemon's clock, the create fails closed and GARM retries. The limit applies to
  every create, also with `[host_gc]` and `[cache]` off, because past it the
  orphan sweep may remove an allocation whose runner has not started. **Keep each
  pool's `runner_bootstrap_timeout` at most 20 minutes**: GARM does not pass it
  to providers, and the wipe protocol's windows assume it. When the orphan sweep
  tears down an allocation whose runner was created but never started, its
  warning names `runner_bootstrap_timeout`.
- **Images are removed by reference, never forced.** An eligible image (one
  this provider recorded or an externals volume of this controller proves it
  ran, retired past its grace, beyond `keep_previous_images`) is removed with
  `docker image rm` semantics, children pruned, by each of its digest
  references. The round inspects the image again before each removal and skips
  one that gained a tag. ADR-007 (Image removal) says what happens to a tag or an
  image mount added in the moment after that check. `images_removed` counts
  only images the daemon reports as deleted: an image that another digest
  reference keeps loses only the provider's reference.
  An image with a tag, an image of unknown origin, and every provider image
  while an `allow_unpinned_*` key is set are never removed. A removal the daemon
  refuses (a container in any state still uses or mounts the image) is counted in
  `remove_refused`.
  Images are removed only while every controller's protection record is `ok` or
  `stale`.
- **Budgets.** At most 4 wipes (8 under hard pressure) and 2 image removals per
  round. A wipe starts only while at least 6.5 minutes of the round's 12 remain, and an
  image removal while 1 minute remains; what is left waits for the next round.
  Under pressure, images go first, since a removal frees space faster than a
  wipe.
- **Tombstones expire.** A later round that holds the guard releases the
  tombstones of earlier rounds, in `act` and in `log`. When no round releases
  one (`mode = "off"`, no init, rounds that keep failing to start), it stops
  blocking creates 30.5 minutes after its creation, by the daemon's clock, once
  no wipe helper of its volume exists: the next create of that volume logs
  `expired reclaim tombstone ignored; no round released it` and removes it. So
  leaving `act` for `log` or straight for `off` is safe; at worst a tombstone
  delays creates of one volume for its hold.

**Requirements of `act`.** Before any provider entry of a controller uses `act`,
upgrade every entry of that controller on the Docker host to a version that has
`act`, and set `mode` to `log` or `act` in each. Providers up to v0.2.17 do not
check wipe tombstones, so a create of theirs can mount a volume that is being
wiped. An entry with `mode = "off"` publishes no protection record, so its
current caches count as superseded and are wiped after the grace. A round
detects neither: `protection` is `ok` once each controller has one record.

If `generation`, `pnpm_major` or a runner image changed while `mode` was `off`,
drop the controller's old records before you leave `off`, or a volume that was
superseded before and is again now may be wiped without a new grace:

```sh
docker volume prune -a \
  --filter label=garm.docker/resource=gc-record \
  --filter label=garm.docker/controller-id=<id>
```

Every grace of this controller then starts again, and a retired image that only
a record proved stays until you remove it. Without the second filter the command
drops the records of every controller on the host. Do the same after a change
made while rounds reported a `protection` other than `ok`.

A single configured image that is never pulled on the host, for example a
top-level `runner_image` whose pools use only flavors, holds back the toolcache
and pnpm volumes of old OS releases in its `generation` and `pnpm_major`, and
the dependency cache volumes of old OS releases that its `[dep_cache]` selects,
for the whole host, under `log` and `act`: the provider cannot know which OS its
jobs will use. Pull it once, or remove it from the config, to end that. Each
round logs the entry's config key and the images it means.

The runner image must provide `sh`, `timeout`, `mv`,
`rm` and `mkdir`, and `flock` for externals volumes; the provider's runner
images do. Without them the wipe helper stops before it moves anything and the
wipe is skipped (`lock_busy`).

**`hard_pressure_action = "refuse"`.** A `CreateInstance` fails, with no
container created, when the newest disk probe of this controller reads hard
pressure from a real reading (a measurement, or a probe helper the daemon could
not create for want of space) **and** the newest round result has
`reclaim = tried` and `pressure = hard`. The error names the filesystems under
pressure with their free bytes, and the build cache when it holds more than a
quarter of the used space; GARM logs it and retries. Anything else fails open:
an unreadable result, an `unknown` level, soft pressure, or a round that did not
try (`reclaim` of `skipped:*` or `log_only`). A reading or a round result more
than 34 minutes old, by the daemon's clock, also counts as unknown: rounds renew
a hard reading every time they run, so an old one means that they stopped. The
create then goes through and logs a warning that names both ages; check why
rounds do not start or do not finish. Refusing stops new runners from
filling a full disk; it does not stop the jobs already running.

**Where to read it.**

- One `host GC round` line per round, at `info`, `warn` under soft pressure and
  `error` under hard pressure, with the summary fields below. It goes to the
  `[logging]` file.
- The newest result container of each controller,
  `garm-gcresult-<hash>-<window>`, holds the same fields as
  `garm.docker/gc.<field>` labels, and the notices of the last 7 days
  (`pressure_soft`, `pressure_hard`, `pressure_unknown`, `no_reaper`,
  `start_failed`, `deadline_hit`, `guard_recovered`, `untouched_images`,
  `inactive_controller`, `no_log_file`) with their first and last times.
- `garm-provider-docker host-gc status --config <file> [--controller <id>]`
  prints it. It only reads.
- On a disk with no space left, not even for the container that claims a round,
  there is neither: no round runs, nothing is reclaimed, and `host-gc status`
  keeps showing the last result from before, so check its `created` time. The
  calls log `host GC cannot run: Docker has no space left ...` at `warn`
  instead: every `CreateInstance`, which fails on that disk itself, so the line
  is in GARM's log; and `ListInstances` only in the first 5 minutes of each
  hour, to the `[logging]` file. `host-gc run` prints the same and exits 3. Free
  some space [by hand](troubleshooting.md#the-disk-is-full-and-host-gc-cannot-run);
  rounds then start again.

The summary fields: `mode`, `window`, `duration_ms`, `delete_ms`,
`deadline_hit`, `guard` (`held`, `busy`, `not_needed`, `recovered`),
`active_controllers`, `provider_entries`, `protection` (`ok`, `stale`,
`incomplete`, `unpublished`, `unknown`), `reads` (`ok` or the failed reads),
`pressure` (`none`, `soft`, `hard`, `unknown`, `off`), `probe` (`fresh`,
`cached`, `none`, `off`, `failed:<reason>`); per filesystem, keyed by what it
holds (`volumes`, `layers` or `both`), `<fs>.fsid`, `<fs>.free_bytes`,
`<fs>.total_bytes`, `<fs>.free_inodes`, `<fs>.total_inodes`, `<fs>.counts`
(`yes` or `advisory`) and `<fs>.level`; `build_cache_bytes`,
`new_allocations`; for volumes `volumes` (`decided` or `log_only`),
`superseded`, `in_grace`, `eligible`, `wiped` (always `0` under `log`),
`shells`, `volume_records_written`, `stale_caches`, `cruft`,
`inactive_controller`; for images `images` (`decided` or `log_only`),
`images_recorded`, `images_evidenced`, `images_retired`, `images_kept`,
`images_eligible`, `images_removed` (always `0` under `log`),
`remove_refused`, `images_untouched` (of unknown origin, never removed),
`images_blocked` (`allow_unpinned`, or `protection_<status>` when the protection
set is in doubt); for the act path `reclaim` (`log_only`, `tried`,
`skipped:guard_busy`, `skipped:reads` or `skipped:protection_<status>`),
`wipe_skipped` (counts by reason: `referenced`, `revalidation_failed`,
`tombstoned`, `lock_busy`, `helper_exists`, `failed`, `budget`, `cap`),
`tombstones` (left in place at the end of the round) and `tombstones_released`; and `records`,
`orphans_removed`, `slots_probed`, `slots_wiped`, `housekeeping`.

**Running rounds from a timer.** Rounds start from calls, so a host with few
calls gets few rounds. `garm-provider-docker host-gc run --config <file>
--controller <id>` runs one round in the foreground through the same code: it
claims the same window first, and when another process already owns it, it
says so and exits 0. It is optional;
[hosts](hosts.md#running-rounds-from-a-timer-optional) has a systemd timer and
a cron line, and says where to find the controller ID.

**What it leaves.** Per controller, one round stamp, one result container, one
probe result container and one probe volume; per provider entry, one
protection container; and record volumes, which grow with config changes and
image upgrades. The round never removes a record volume. To drop those of one
controller (its graces then restart from the next round), run the command under
"Requirements of `act`" above; each round logs it with the controller ID filled
in.

**Rollback.** From `act`, set `mode = "log"`: rounds keep releasing tombstones
and delete nothing else. Nothing `act` did needs undoing: emptied volumes refill
on use, and removed images are pulled again. Set `mode = "off"` to stop rounds
entirely; tombstones then expire on their own (above). Calls run the housekeeping inline
again; the round's containers and volumes stay until removed by hand.

### `[dep_cache]` (dependency cache, experimental)

**Experimental, off by default.** A pool whose jobs download and build the same
Go modules in every job can keep Go's module cache and build cache in a
persistent, per-repository volume instead. The provider mounts the volume at
`path` and sets `GOMODCACHE` and `GOCACHE` under it before the runner starts,
so `go` uses it with no workflow change beyond the inputs listed below. The
design is ADR-008 (per-repository language dependency caches). Only `go` is
implemented in this release; `pip`, `uv` and `npm` are specified but rejected
by the loader. It takes two switches: the operator ceiling below, and
`{"dep_cache": ["go"]}` in a pool's `extra_specs`.

```toml
[dep_cache]
enabled = true                # operator ceiling; default false
allowed_tools = ["go"]        # tools a pool may enable; only "go" in this release
path = "/opt/dep-cache"       # in-runner mount point
generation = "1"              # salt in the volume names; raise to replace every volume
rotate_days = 30              # trusted tier: 7-365; 0 turns rotation off
untrusted_rotate_days = 7     # untrusted tier: 7-365, never off
scope = "repository"          # or "pool"
allow_org_shared = false      # organization pools; needs [cache].allow_org_shared too
untrusted = "fail"            # the trust gate; "allow" turns it off
trusted_events = ["push", "schedule", "workflow_dispatch", "merge_group", "pull_request"]
untrusted_actors = ["dependabot[bot]", "renovate[bot]"]
```

| Key | Type | Default | Notes |
|---|---|---|---|
| `enabled` | bool | `false` | The ceiling. With it off, `ValidatePoolInfo` rejects `dep_cache`, and a pool that still has it gets no dependency cache. Needs `[cache].enabled = true`. |
| `allowed_tools` | array of strings | `["go"]` | Each of `go`, `pip`, `uv`, `npm`, at most once. Any tool other than `go` is rejected as not available in this release. |
| `path` | string | `"/opt/dep-cache"` | The same rules as `toolcache_path`, and never at, inside or around `toolcache_path`, `pnpm_store_path` or the runner's home directory (`/home/runner`). |
| `generation` | string | `"1"` | At most 32 characters, starting with a letter or digit, then letters, digits, `.`, `_` or `-`. It is part of every volume name: changing it starts every repository on a new, empty volume and supersedes the old ones. |
| `rotate_days` | integer | `30` | The trusted tier's period. `7`–`365`, or `0` for no rotation. Rotation on needs `[host_gc] mode = "act"`, so a rotated-out volume is always emptied. |
| `untrusted_rotate_days` | integer | `7` | The untrusted tier's period. `7`–`365`; it cannot be turned off, because the period is the only bound on what an untrusted job leaves for the next ones. A pool on the untrusted tier with `dep_cache` therefore needs `[host_gc] mode = "act"` (`ValidatePoolInfo` checks it). |
| `scope` | string | `"repository"` | `"repository"`: one volume per repository, OS release and tier. `"pool"` also keys it by pool, at the cost of a cold cache per pool. |
| `allow_org_shared` | bool | `false` | Gives organization and enterprise pools a dependency cache. Needs `[cache].allow_org_shared = true` as well, so sharing the toolcache across an organization does not also share every member's module and build caches. |
| `untrusted` | string | `"fail"` | The trust gate on trusted-tier pools (below). `"allow"` turns it off: untrusted jobs then run on the trusted tier and can write what later trusted jobs use, the risk ADR-003 accepts for the toolcache. |
| `trusted_events` | array of strings | `["push", "schedule", "workflow_dispatch", "merge_group", "pull_request"]` | Events whose jobs pass the gate, on any branch. At most 32 entries, each one of `push`, `schedule`, `workflow_dispatch`, `merge_group`, `release`, `repository_dispatch` (triggers that need write access to the repository) or `pull_request`, `pull_request_review`, `pull_request_review_comment` (whose payload carries the pull request the gate checks). Every other event is refused, among them `pull_request_target`, `issue_comment`, `issues`, `discussion`, `discussion_comment`, `watch`, `fork`, `check_run`, `check_suite`, `status`, `deployment_status` and `workflow_run`, which a non-collaborator or a fork's pull request can trigger. The runner image applies the same list. |
| `untrusted_actors` | array of strings | `["dependabot[bot]", "renovate[bot]"]` | Actors whose jobs never pass the gate, checked against both `GITHUB_ACTOR` and `GITHUB_TRIGGERING_ACTOR`. The comparison ignores case, as GitHub logins do. Same format as `[dind_cache]`'s list. Remove a bot to trust it. |

The table is validated only when `enabled = true`, and none of its keys can be
set from `extra_specs`. `[dind_cache]` keeps its own `trusted_events` and
`untrusted_actors`: its rule also requires the default branch.

**Trust tiers.** A pool's `extra_specs.cache_tier` is `"trusted"` (the
default) or `"untrusted"`. It keys the toolcache, the pnpm store and the
dependency cache: an untrusted-tier pool gets volumes of its own, named with a
`-u` suffix and labelled `garm.docker/cache-tier=untrusted`, and a
trusted-tier pool never mounts one of them, including when the untrusted one
was created first. Trusted-tier volumes keep the names and labels they had
before this release, so turning the feature on changes nothing for existing
pools. A tier is what the pool says it is: route only untrusted triggers to an
untrusted-tier pool. `pip` and `uv` cannot be enabled on the untrusted tier.
Both tiers on one host is a trade-off: a job in the other pool can cause the
resource shortage in which the gate cannot hold, so separate them where that
risk matters (["What the gate cannot do"](#dep_cache-dependency-cache-experimental),
below).

What the tiers do not separate:

- **Pools with `dind_mode = "privileged-sidecar"`.** Their jobs are
  root-equivalent on the host ([ADR-001](adr/ADR-001-dind-strategy.md),
  "Residual risk") and can reach every volume on it, whatever the tier and
  the repository. Do not run untrusted jobs on such a pool on a host that
  also holds trusted caches.
- **Diagnostic logs.** A repository's diagnostic-log volume is not tiered: the
  jobs of all its pools mount the same one read-write at
  `/actions-runner/_diag`, so an untrusted job can read, change or delete the
  logs of trusted ones. The externals volume is not tiered either, but jobs
  mount it read-only.

**The trust gate.** On a trusted-tier `dep_cache` pool, with the default
`untrusted = "fail"`, the runner image's `dep-cache.sh` decides before the
first step whether the job may use the shared cache, whatever `job_hooks`
says. A job passes when its event is in `trusted_events`, neither its actor nor
its triggering actor is in `untrusted_actors`, and its event payload is
readable; a `pull_request`, `pull_request_review` or
`pull_request_review_comment` payload must carry the pull request, and
whenever a payload carries one, its head repository must be the repository
itself. Any other job is refused.

Before it decides, the hook stops (`SIGSTOP`) the runner's `Runner.Worker`, the
process that would run the job's steps. It continues the Worker only for a job
that passes, and kills it for one that is refused. So once the hook has stopped
the Worker, no step of a refused job runs, whatever its condition: not
`actions/checkout`, not a step with `if: always()`, not the `pre:` script of an
action. GitHub shows the job as failed within seconds, with this annotation and
without step logs, and GARM removes the runner as after any job:

```text
Dependency cache trust gate: This pool shares a persistent dependency cache with the repository's trusted jobs, and this job is not trusted (<reason>), so the runner ends it before its first step, whatever the steps' conditions are. Run untrusted triggers on a pool with cache_tier = "untrusted" or without dep_cache.
```

`<reason>` is `event`, `actor`, `fork` or `payload`, or `check_failed` when the
gate itself failed (a timeout, a crash, a missing `dep-cache.sh` in an image
that still carries the capability label). Untrusted-tier pools are not gated.
If the hook does not find the runner's processes by name, which a changed
runner in a custom image could cause, it kills every process above it but
PID 1. That ends the container, and GitHub shows a runner that lost contact
instead of the reason.

What the gate cannot do:

- **Report a hook that was killed.** If something kills the hook itself before
  it lets the job go on, usually the kernel because memory ran out, the Worker
  stays stopped. No step runs, but the job looks busy in GitHub until you cancel
  it or it reaches its `timeout-minutes`; the runner then kills the Worker, and
  the job ends as cancelled. Cancel such a job, and look for an out-of-memory
  kill in the host's kernel log.
- **Act before it runs.** When the runner cannot start the hook, for example
  because the disk is full, or the hook dies before it has stopped the Worker,
  the runner fails the job but still runs its `if: always()` steps and `pre:`
  scripts, with the cache mounted. Putting a pool that takes untrusted jobs
  without the gate (an untrusted-tier pool, `untrusted = "allow"`, or no
  `dep_cache`) on the host of a trusted-tier `dep_cache` pool is therefore a
  trade-off: a job in the other pool can cause the resource shortage in which
  the gate cannot hold. Separate them where that risk matters.

The gate takes its settings (the mount point, the tier, `untrusted` and the two
lists) from `/etc/garm/dep-cache.conf`, which the runner image's entrypoint
writes as root before the runner starts, root-owned and read-only, and never
from the environment, so no workflow can switch it off. A missing, unreadable
or malformed file ends every job on the runner in the same way, with or without
a dependency cache, with an annotation that names the file; use the stock entrypoint, as
root.
A workflow that accepts fork or dependency-bot pull requests picks the pool
with a `runs-on` expression; see [How it works](how-it-works.md#dependency-cache-experimental).

**Who gets a cache.**

- **Repository-scoped entities**, and organization or enterprise ones only
  with both `allow_org_shared` switches.
- **Runner images that declare the capability.** The image must carry the
  label `garm.docker/dep-cache=1`, which also promises the stock
  entrypoint, `dep-cache.sh` and dispatcher; the images in
  [`runner-images/`](../runner-images/README.md) do. The volume's OS key
  follows the toolcache's rule: the `garm.docker/os-release` label, else the
  image's content ID.
- **Runners that run the stock job-started hook.** The hook holds the trust
  gate, so `ACTIONS_RUNNER_HOOK_JOB_STARTED` must be
  `/opt/garm/hooks/job-started.sh`, from the image or from the pool's
  `extra_env`, which wins. This holds on both tiers and with
  `untrusted = "allow"`, because the hook also creates and checks the cache
  directories. The provider cannot see `/actions-runner/.env` in the image, whose
  variables the runner applies over the container's: when that file sets
  `ACTIONS_RUNNER_HOOK_JOB_STARTED` and a dependency cache is mounted, the
  entrypoint exits with an error that names the file, and the runner never
  starts. Remove the line from the image. The same happens when the file holds a
  NUL byte, as UTF-16 text does: save it as UTF-8.

**When a pool gets no cache.** A create that may not use the cache goes on
without the mount and logs `dep_cache=ineligible` with one `reason` from the
table. A Docker error while the volume is made or checked, or a runner image tag
that moves during the create, fails the create instead, and GARM retries it.

| `reason` | Meaning |
|---|---|
| `ceiling` | `[cache]` or `[dep_cache]` is off, or a requested tool is no longer in `allowed_tools`. |
| `scope` | The entity is an organization or enterprise and one of the two `allow_org_shared` switches is off. |
| `no_pool_id` | `scope = "pool"` and the bootstrap names no pool. |
| `image_label` | The runner image lacks `garm.docker/dep-cache=1`. |
| `job_started_hook` | The pool's `extra_env` or the runner image sets `ACTIONS_RUNNER_HOOK_JOB_STARTED` to something other than the stock hook, or the image does not set it. |
| `host_gc_unavailable` | The tier rotates (always on the untrusted tier), but host GC rounds cannot run from this process: `mode` is not `act`, the provider has no config path to start a round with, or its PID 1 does not reap the round's detached process. Without rounds, each rotation would strand a full volume. |

A mounted create logs one INFO line, `CreateInstance: dependency cache
resolved`, with `dep_cache=mounted`, `tools`, `cache_tier`, `gate` (`fail`,
`allow`, or `none` on the untrusted tier), `scope`, `rotate_days`, `epoch`,
`hit` (the volume already existed) and a `workflow_requirements` pointer to
the section below. The volume name is logged at DEBUG.

**Volumes, rotation and generation.** A volume is keyed on the repository, the
runner image's OS release, the tier, `generation`, the tier's rotation and the
rotation epoch, plus the pool with `scope = "pool"`:
`garm-cache-deps-<repokey>-<oskey>-<generation>-r<rotate>-e<epoch>[-p<poolkey>][-u]`.
The epoch is `floor((day + offset) / rotate)`, where `day` comes from the
Docker daemon's clock and `offset` is derived from the repository URL, so
repositories roll over on different days. With rotation on, a repository moves
to a new, empty volume every period, which bounds how long a damaged or
poisoned cache lives and how far it grows. Each provider entry's protection
record carries one (generation, tier, rotation) tuple per tier, and the host GC
round (`act`) empties a superseded volume: one from an older epoch, another
`generation`, a rotation or tier no record names, an OS release no runner image
uses, or any `deps` volume once `[dep_cache]` is off. The current epoch and the
next one are protected, for every OS release while one of the entry's runner
images was never pulled on the host. As with every cache volume, the provider
empties volumes and never removes them by name.

To list them:

```bash
docker volume ls --filter label=garm.docker/cache-kind=deps
```

When superseded volumes are not being emptied, each round logs one WARN,
`host GC round: superseded dependency cache volumes are not being emptied`,
with `protection` and `mode`. With rotation on, it counts keys (repository, OS
release, tier, generation, rotation, pool) that hold more than one superseded
volume past the grace, or one at least two periods old (`affected_keys`,
`superseded_unemptied`, `worst_volume`, `oldest_epoch`); this happens when the
protection records cannot be trusted or wipes keep failing. Volumes with
`rotate_days = 0` that a round would empty but does not, because `mode` is not
`act`, are counted in `superseded_unemptied_no_rotation`. The round skips the
line when it could not read the volumes or the records.

**Damaged caches.** After the gate, `dep-cache.sh` checks the cache
directories. When one is a symlink, not a directory, not owned by the runner
user, not readable, writable and searchable by it, or holds another user's
entries where Go writes, that job uses a job-local cache under `$RUNNER_TEMP`
and the job log shows a warning annotation. The volume is replaced at the
repository's next rotation, or at once for every repository when you raise
`generation`. The usual cause is a step that runs Go as root with the runner's
environment (`sudo -E go test`): it leaves root-owned directories in the cache.
Use `sudo` without `-E`, or build as the runner user and run only the test
binary with `sudo`.

**Workflow requirements.** The provider cannot change a workflow, and a
`setup-*` action cannot tell that its cache directory is already persistent.
Every workflow that runs on a `dep_cache` pool needs:

| Action | Required | If missed |
|---|---|---|
| `actions/setup-go` | `cache: false` | It restores its archive over the read-only module directories, which fails as a miss, and its post step uploads the whole persistent cache. |
| `actions/cache` | no step whose `path` is inside `path` or names `GOMODCACHE` or `GOCACHE` | Same as a setup action's cache. |
| any step | no `go clean -modcache` or `go clean -cache` | Empties the cache under the repository's concurrent jobs; Go builds running at that moment can fail. |
| `go test` of anything outside the module, such as a database, an API or another container | `-count=1` | The test can pass without running; see below. |

`GOCACHE` holds test results as well as builds, so they persist across jobs
too. When the package, the flags, and the files in the module and the
environment variables that the test read have not changed, `go test ./...`
prints the earlier job's result, marked `(cached)`, and does not run the test.
Go cannot see that a service the test talks to has changed or is down. Run
such tests with `go test -count=1`, which never uses a cached result. Unit
tests that depend only on the module need nothing.

[How it works](how-it-works.md#dependency-cache-experimental) has the check
that finds a workflow that missed one.

**Mixed versions.** Upgrade every provider that uses the same Docker daemon
before you set `cache_tier = "untrusted"` on a pool: an older one does not tell
the tiers apart, as described next.

**Downgrades.** Older binaries reject unknown `extra_specs` keys, and do not
tell the tiers apart: an older release could mount an untrusted-tier toolcache
or pnpm store on a trusted pool when no trusted one exists. Before downgrading
below the release that adds this feature, remove `dep_cache` and `cache_tier`
from every pool, then remove the untrusted-tier volumes
(`docker volume ls --filter label=garm.docker/cache-tier=untrusted`), then
downgrade. The `deps` volumes stay until removed by hand:
`docker volume prune -a --filter label=garm.docker/cache-kind=deps`.

### `[logging]` (persistent log file)

The provider logs to stderr, and GARM keeps a provider's stderr only when the
call fails. A successful call's log lines are therefore lost, including the ones
that explain what happened after the fact: orphan-sweep teardowns, the
`orphan sweep: runner exited on its own` and
`teardown: runner was not running at delete` lines, a `DeleteInstance` that found
nothing to delete, `CreateInstance` progress and the `teardown: DinD sidecar IO`
line. Set `file` to also append every line to a file:

```toml
[logging]
# Absolute path. Unset (the default) means stderr only, exactly as before.
file = "/var/log/garm-provider-docker/provider.log"
```

| Key | Type | Default | Notes |
|---|---|---|---|
| `file` | string | unset | Absolute path; the directory must already exist and be writable by the user GARM runs the provider as |
| `level` | string | `info` | `debug`, `info`, `warn` (or its alias `warning`) or `error`, in lower case. Applies to stderr and `file` alike. Any other value fails every call when the config loads |

**Log level.** `level` takes the values of GARM's own `[logging] log_level`, so
both can be read the same way:

```toml
[logging]
level = "debug"
```

The environment variable `GARM_PROVIDER_DOCKER_LOG_LEVEL`, when set to one of
these levels in any case, overrides `level` (the environment overrides the
file). An empty, blank or unknown value counts as unset, so a typo there never
replaces the configured level. It is also the only
setting for the few lines logged before the config loads, which otherwise use
`info`. GARM never passes a variable whose name starts with `GARM` to an external
provider, even when it is listed in `[provider.external] environment_variables`,
so for GARM's calls `level` is the supported setting; the variable is for running
the binary by hand or from a wrapper script.

How it behaves:

- **Same lines as stderr.** The file gets the same slog text format, the same
  level (see **Log level** above) and the same
  redaction as stderr; stderr keeps receiving every line too. Each line starts
  with a `time=` field.
- **Opened per call.** The provider is exec'd once per GARM call, so it opens the
  file with `O_APPEND|O_CREATE` once the config has loaded and closes it at the
  end of the call. A new file is created with mode `0640` (narrowed further by
  the umask). An existing file keeps its mode and owner.
- **Never fails a call.** If the file cannot be opened (missing directory, no
  permission, a relative path), the provider logs one warning on stderr and
  carries on with stderr only. If a write fails mid-call, it logs one warning,
  stops writing to the file for the rest of that call, and carries on.
- **Early lines are stderr only.** The path lives in this config file, so it is
  known only after the config has loaded. The `starting garm-provider-docker`
  line and any failure to read GARM's environment or to load the config are
  logged before that point and go to stderr only. Every line after the config
  loads, including `command completed`, goes to both.
- **The status watcher logs here too.** The detached watcher (see
  `[status_report]`) never loads this config and has no environment, so
  `CreateInstance` hands it the `file` path and the log level over the same
  private pipe as the rest of its request. It appends to the file like any other
  provider process (same format, same `O_APPEND` writes, safe with
  `copytruncate`), at the level the creating call used. It never logs the
  instance token or the callback URL. If the file cannot be opened the watcher
  carries on without logging, and its results still appear in GARM's instance
  events. With `file` unset its output stays on `/dev/null`.
- **Host GC rounds log here too.** A detached round (see `[host_gc]`) gets
  the `file` path and the level from the call that started it, the same way,
  and `host-gc run` reads them from this config.
- **Concurrent calls.** GARM may run several provider processes at once. Each
  record is written with a single `write(2)` on an `O_APPEND` descriptor, which
  local Linux filesystems apply atomically, so lines from different processes do
  not interleave or split, whatever their length. Do not point `file` at a
  network filesystem (NFS does not give `O_APPEND` that guarantee).
- **Contents.** The file holds instance names, pool IDs and repository names, as
  stderr does. No credential is ever logged (see `internal/logging`). Keep its
  directory readable only by the people who should see them.

**Rotation.** The provider never rotates or prunes the file; use logrotate.
Rotate with `copytruncate`: the file is copied and then emptied in place, so a
provider process that has it open keeps writing to the live path.

```text
/var/log/garm-provider-docker/provider.log {
    weekly
    rotate 8
    compress
    delaycompress
    missingok
    notifempty
    copytruncate
}
```

`copytruncate` can lose lines written between the copy and the truncate, a
window of milliseconds. Rename-based rotation (without `copytruncate`) is also
safe, because every call reopens the path, but a call in flight during the
rename finishes its lines in the rotated file.

**Reading the DinD teardown line.** `teardown: DinD sidecar IO` is logged at
info, so it reaches stderr on every successful `DeleteInstance` and is then
discarded by GARM. It is available for the analysis in
[dind-image-pulls.md](dind-image-pulls.md#measuring-what-a-job-writes-the-teardown-log-line)
only when `[logging] file` is set.

**Reading the exited-runner line.** When a runner container exits on its own and
GARM has not deleted it within the exited-runner grace (about two minutes from
its `State.FinishedAt`), the next orphan sweep (run by `ListInstances` and at the
start of `CreateInstance`) tears the allocation down. Just before it does, it
logs one `orphan sweep: runner exited on its own` line with `instance`, `pool`,
the runner's `state`, `exit_code`, `finished_at` and `oom_killed`, the same
fields prefixed `dind_` when the DinD sidecar has stopped too (`dind_state`
alone while it still runs), `runner_phase`, and `log_tail`: the runner's last 20
lines of stdout and stderr. This is the record of why a runner that took a job
died before running it, so it is worth keeping with `file`.

If GARM reaches the runner first, as it does when a job's completed message
arrives after a mid-job crash or when scale-down picks a dead runner,
`DeleteInstance` logs the same fields just before it removes the container, on a
line of its own: `teardown: runner was not running at delete`. It logs at `debug`
for the normal end of an ephemeral runner (`runner_phase=job_completed`, exit code
0, not OOM-killed) and at `warn` otherwise. A running runner gets no line, and
neither does one that never started (`created`). Whichever
path runs first removes the container, so one exit is normally logged once; two
paths overlapping, or a removal that fails and is retried, can repeat the line.

`runner_phase` says how far the runner got, read from the listener's own lines in
the tail, the latest one deciding:

| `runner_phase` | The tail shows |
|---|---|
| `before_listening` | no `Listening for Jobs`, and the tail is short enough that it would show |
| `listening_no_job` | `Listening for Jobs` last |
| `job_started` | `Running job: ...` last |
| `job_completed` | `Job ... completed with result: ...` last |
| `unknown` | the phase cannot be told: 20 lines with no marker, a tail cut by the 64 KiB cap (it loses the newest lines) with anything short of `job_completed`, or logs that cannot be read |

The phase is read before the screen below, so a line withheld from `log_tail`
still counts, and only the phase's name reaches the log.

The tail is the runner's own output, so it is screened before it is logged: any
line that might carry a credential (a token, JIT config or `.credentials`
content, an authorization header or `Basic` credentials, a `pwd=` value, the
password flag of `docker login`, a metadata or callback URL, a URL with
userinfo or a query string, key material, or 20 or more letters, digits or
`+/=_-` in a row) is replaced whole by
`[line withheld: it may carry a credential]`, and `log_tail_withheld` counts
them. The run rule goes by length alone, so long paths, image digests and long
identifiers are withheld too; the runner's short status lines (`Listening for
Jobs`, `Running job: ...`, listener errors) come through. Each line is cut to
240 bytes, and at most
64 KiB is read (`log_tail_truncated=true` when that cut the tail short). The
report has a two-second budget. If the logs cannot be read (for example the
`none` log driver), the line is logged at `warn` with `log_tail_error` instead
of the tail, and the sweep or teardown carries on. On the `DeleteInstance` path
that budget is added to the call, only when a runner is not running, on top of
the DinD IO report's own.

This key is config-only; `extra_specs` cannot change it.
