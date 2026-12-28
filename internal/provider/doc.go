// Package provider implements garm-provider-common's ExternalProvider interface for a
// single Docker host.
//
// # Files
//
// Each GARM command has its own file (create.go, delete.go, get.go, list.go and so on);
// v011.go holds the methods that exist only in interface v0.1.1. Most of the rest is
// grouped by prefix:
//
//   - runner_start, dind, pull: starting the runner and its DinD sidecar.
//   - status_*: reporting the runner's state to GARM, usually from a detached process.
//     status.go maps a container's state to a GARM instance status.
//   - gc, throttle: housekeeping that runs during other commands.
//   - reclaim_check: guards a create against a host GC wipe of the same volume. It runs
//     in every mode.
//   - hostgc_*: host GC, on in log mode by default. Act mode is experimental.
//   - cache, externals: the persistent caches. Optional, on by default.
//   - dindslot*: the DinD image cache. Optional and experimental.
//   - depcache: the language dependency cache. Optional and experimental.
//
// # Exit codes
//
// main.go maps a returned error with garm-provider-common's ResolveErrorToExitCode. It
// matches with errors.Is, so wrapping with %w keeps the code:
//
//   - 30, not found: notFoundError, from DeleteInstance, GetInstance, Start and Stop when
//     the instance does not resolve. GARM treats 30 from DeleteInstance as success.
//   - 31, duplicate: only CreateInstance, from topology.CreateClaimNetwork.
//   - 1: any other error. An empty ListInstances result is a success.
//
// # ProviderFault
//
// execution.Run discards the ProviderInstance when a command returns an error, so a
// failed CreateInstance cannot carry a ProviderFault. It reaches GARM only from
// GetInstance and ListInstances, on a successful call reporting InstanceError status,
// and it holds only what the daemon reports about the container's state, never a
// credential.
package provider
