// Package timing holds the windows that several packages derive from one constant,
// so a change to one moves the rest (ADR-007, "One constant sets the windows").
package timing

import "time"

// InflightCreateGrace is ADR-004's in-flight create deadline: the longest a create may
// take from its claim network to its post-pin check. Past it, the orphan sweep
// reclaims the allocation, and the post-pin window check fails the create closed. It
// matches GARM's default runner_bootstrap_timeout.
const InflightCreateGrace = 20 * time.Minute

// MinVolumeGrace is the least [host_gc].volume_grace_minutes: a create that started
// under an older protection set has ended before its volume can be reclaimed.
const MinVolumeGrace = InflightCreateGrace + 5*time.Minute

// WipeHelperTimeout is the volume wipe helper's own limit (`timeout -s KILL` around
// its script), and WipeWaitSlack how much longer the provider waits for it. Their sum,
// WipeDeadline, stays below the leaked-helper reaper's bound for a running helper.
const (
	WipeHelperTimeout = 5 * time.Minute
	WipeWaitSlack     = 30 * time.Second
	WipeDeadline      = WipeHelperTimeout + WipeWaitSlack
)

// TombstoneHold is how long an externals volume's reclaim tombstone is kept once its
// wipe may have begun moving: an allocation that looked the volume up before the wipe
// reaches its post-pin check within InflightCreateGrace, so it always sees the
// tombstone (30.5 minutes).
const TombstoneHold = InflightCreateGrace + WipeDeadline + 5*time.Minute
