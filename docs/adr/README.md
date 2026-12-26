# Architecture decision records

Each record explains one design decision: the problem, what was decided, the
alternatives and the consequences. A record is not rewritten when things
change later. It gains a dated amendment instead, so read it together with any
amendment it carries.

| ADR | Decision | Status |
|---|---|---|
| [ADR-001](ADR-001-dind-strategy.md) | Docker-in-Docker strategy: `none` by default, `privileged-sidecar` and `sysbox-runc` as operator opt-ins, and the per-job network | Accepted |
| [ADR-002](ADR-002-runner-image-and-jit-delivery.md) | Runner images, and how JIT configuration and runner status reach GARM without exposing the instance token to the runner | Accepted |
| [ADR-003](ADR-003-cache-keying-and-lifecycle.md) | Cache volumes: how they are keyed and why they are never deleted automatically | Accepted |
| [ADR-004](ADR-004-teardown-and-orphan-cleanup.md) | Label-based ownership, teardown and the orphan sweep | Accepted |
| [ADR-005](ADR-005-config-and-extra-specs-schema.md) | The provider config and the `extra_specs` schema, and their trust tiers | Accepted |
| [ADR-006](ADR-006-dind-image-cache.md) | A cross-job image cache for DinD runners | Accepted |
| [ADR-007](ADR-007-host-cleanup.md) | Automatic Docker host space management | Accepted; phases 1 (log only) and 2 (`mode = "act"`, opt-in) implemented |
| [ADR-008](ADR-008-language-dependency-caches.md) | Per-repository language dependency caches, keyed by trust tier, with a fail-closed trust gate | Proposed; phase 1 (Go) implemented in #117 |

The status line at the top of each record is authoritative; update this table
when a record's status changes.
