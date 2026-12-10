// Package timing holds the windows that several packages derive from one constant,
// so a change to one moves the rest (ADR-007, "One constant sets the windows").
package timing

import "time"

// InflightCreateGrace is ADR-004's in-flight create deadline: the longest a create may
// take from its claim network to its post-pin check. Past it, the orphan sweep
// reclaims the allocation. It matches GARM's default runner_bootstrap_timeout.
const InflightCreateGrace = 20 * time.Minute

// MinVolumeGrace is the least [host_gc].volume_grace_minutes: a create that started
// under an older protection set has ended before its volume can be reclaimed.
const MinVolumeGrace = InflightCreateGrace + 5*time.Minute
