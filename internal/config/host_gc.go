package config

import (
	"fmt"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
)

// [host_gc] modes (ADR-007, Configuration).
const (
	// HostGCModeAct does everything log does, and also wipes superseded cache
	// volumes and removes retired images (ADR-007, Rollout phase 2).
	HostGCModeAct = "act"
	// HostGCModeLog runs the detached round, computes and logs every decision, and
	// writes only records and tombstone releases. It is the default.
	HostGCModeLog = "log"
	// HostGCModeOff runs no round, no probe and no records; the housekeeping runs
	// inside ListInstances and CreateInstance as it did before host GC.
	HostGCModeOff = "off"
)

// [host_gc].layer_filesystem values: how a `/` reading on a different filesystem
// from the volumes counts towards the pressure level.
const (
	LayerFilesystemAdvisory = "advisory"
	LayerFilesystemUse      = "use"
	LayerFilesystemIgnore   = "ignore"
)

// The two open-question switches (ADR-007, Q2 and Q3). evict_current_caches accepts
// only "never" in this release.
const (
	HardPressureActionLog    = "log"
	HardPressureActionRefuse = "refuse"
	EvictCurrentCachesNever  = "never"
	EvictCurrentCachesPress  = "pressure"
)

// Ranges of the [host_gc] keys.
const (
	maxVolumeGraceMinutes      = 24 * 60
	maxImageGraceHours         = 720
	maxEvidencedImageGraceDays = 90
	maxKeepPreviousImages      = 3
	minProbeIntervalMinutes    = 5
	maxProbeIntervalMinutes    = 24 * 60
	maxFreePercent             = 90
	maxFreeCapGiB              = 1 << 20
	maxJobReserveGiB           = 1024
)

// HostGC is the [host_gc] table (ADR-007): the detached housekeeping round that
// measures the Docker host's space and reports what it could reclaim.
//
// Load applies defaultHostGC before decoding. A Config built without Load has an
// empty Mode, which means off: hand-built configs keep the inline housekeeping.
type HostGC struct {
	Mode string `toml:"mode"`

	VolumeGraceMinutes      int `toml:"volume_grace_minutes"`
	ImageGraceHours         int `toml:"image_grace_hours"`
	EvidencedImageGraceDays int `toml:"evidenced_image_grace_days"`
	KeepPreviousImages      int `toml:"keep_previous_images"`

	// ProbeIntervalMinutes 0 turns the disk probe, and every pressure behaviour, off.
	ProbeIntervalMinutes int `toml:"probe_interval_minutes"`

	// Pressure thresholds: free space below min(percent of the filesystem, cap), or
	// free inodes below the inode percent.
	SoftFreePercent       int `toml:"soft_free_percent"`
	SoftFreeCapGiB        int `toml:"soft_free_cap_gib"`
	HardFreePercent       int `toml:"hard_free_percent"`
	HardFreeCapGiB        int `toml:"hard_free_cap_gib"`
	SoftFreeInodesPercent int `toml:"soft_free_inodes_percent"`
	HardFreeInodesPercent int `toml:"hard_free_inodes_percent"`

	// JobReserveGiB is added to a threshold for each allocation created since the
	// last probe.
	JobReserveGiB int `toml:"job_reserve_gib"`

	LayerFilesystem    string `toml:"layer_filesystem"`
	HardPressureAction string `toml:"hard_pressure_action"`
	EvictCurrentCaches string `toml:"evict_current_caches"`
}

// defaultHostGC is applied before decoding, so any explicit key overrides it.
func defaultHostGC() HostGC {
	return HostGC{
		Mode:                    HostGCModeLog,
		VolumeGraceMinutes:      30,
		ImageGraceHours:         24,
		EvidencedImageGraceDays: 7,
		KeepPreviousImages:      1,
		ProbeIntervalMinutes:    15,
		SoftFreePercent:         20,
		SoftFreeCapGiB:          50,
		HardFreePercent:         10,
		HardFreeCapGiB:          20,
		SoftFreeInodesPercent:   10,
		HardFreeInodesPercent:   5,
		JobReserveGiB:           2,
		LayerFilesystem:         LayerFilesystemAdvisory,
		HardPressureAction:      HardPressureActionLog,
		EvictCurrentCaches:      EvictCurrentCachesNever,
	}
}

// DefaultHostGC returns the [host_gc] defaults Load applies, for callers that build a
// Config by hand.
func DefaultHostGC() HostGC { return defaultHostGC() }

// EffectiveMode is Mode, with an empty value (a Config built without Load) as off.
func (h HostGC) EffectiveMode() string {
	if h.Mode == "" {
		return HostGCModeOff
	}
	return h.Mode
}

// VolumeGrace is the grace before a superseded cache volume becomes eligible.
func (h HostGC) VolumeGrace() time.Duration {
	return time.Duration(h.VolumeGraceMinutes) * time.Minute
}

// ImageGrace is the grace after a recorded image's lineage retires it.
func (h HostGC) ImageGrace() time.Duration {
	return time.Duration(h.ImageGraceHours) * time.Hour
}

// EvidencedImageGrace is the grace of an image proven only by an externals volume.
func (h HostGC) EvidencedImageGrace() time.Duration {
	return time.Duration(h.EvidencedImageGraceDays) * 24 * time.Hour
}

// ProbeInterval is the least time between two disk probes; 0 means no probe.
func (h HostGC) ProbeInterval() time.Duration {
	return time.Duration(h.ProbeIntervalMinutes) * time.Minute
}

const gibBytes = int64(1) << 30

// SoftFreeBytes is the soft threshold for a filesystem of total bytes, before the job
// reserve: the smaller of its percentage and its cap.
func (h HostGC) SoftFreeBytes(total int64) int64 {
	return thresholdBytes(total, h.SoftFreePercent, h.SoftFreeCapGiB)
}

// HardFreeBytes is the hard threshold for a filesystem of total bytes, before the job
// reserve.
func (h HostGC) HardFreeBytes(total int64) int64 {
	return thresholdBytes(total, h.HardFreePercent, h.HardFreeCapGiB)
}

func thresholdBytes(total int64, percent, capGiB int) int64 {
	return min(total/100*int64(percent), int64(capGiB)*gibBytes)
}

// JobReserveBytes is the space reserved for one allocation created since the last
// probe.
func (h HostGC) JobReserveBytes() int64 {
	return int64(h.JobReserveGiB) * gibBytes
}

// validate checks the table. Off, or the empty mode of a hand-built Config, checks
// nothing else, so turning host GC off never fails a config load.
func (h HostGC) validate() error {
	switch h.EffectiveMode() {
	case HostGCModeOff:
		return nil
	case HostGCModeLog, HostGCModeAct:
	default:
		return fmt.Errorf(`mode = %q is invalid: must be "act", "log" or "off"`, h.Mode)
	}
	if err := h.validateGraces(); err != nil {
		return err
	}
	if err := h.validatePressure(); err != nil {
		return err
	}
	return h.validateSwitches()
}

func (h HostGC) validateGraces() error {
	minGrace := int(timing.MinVolumeGrace / time.Minute)
	if err := inRange("volume_grace_minutes", h.VolumeGraceMinutes, minGrace, maxVolumeGraceMinutes); err != nil {
		return fmt.Errorf("%w (the floor is the in-flight create deadline plus 5 minutes)", err)
	}
	if err := inRange("image_grace_hours", h.ImageGraceHours, 1, maxImageGraceHours); err != nil {
		return err
	}
	if err := inRange("evidenced_image_grace_days", h.EvidencedImageGraceDays, 1, maxEvidencedImageGraceDays); err != nil {
		return err
	}
	return inRange("keep_previous_images", h.KeepPreviousImages, 0, maxKeepPreviousImages)
}

func (h HostGC) validatePressure() error {
	if h.ProbeIntervalMinutes != 0 {
		if err := inRange("probe_interval_minutes", h.ProbeIntervalMinutes, minProbeIntervalMinutes, maxProbeIntervalMinutes); err != nil {
			return fmt.Errorf("%w, or 0 to turn the probe off", err)
		}
	}
	// The hard values may not exceed the soft ones, so hard is never reached first.
	checks := []struct {
		key         string
		val, lo, hi int
	}{
		{"soft_free_percent", h.SoftFreePercent, 1, maxFreePercent},
		{"hard_free_percent", h.HardFreePercent, 1, h.SoftFreePercent},
		{"soft_free_cap_gib", h.SoftFreeCapGiB, 1, maxFreeCapGiB},
		{"hard_free_cap_gib", h.HardFreeCapGiB, 1, h.SoftFreeCapGiB},
		{"soft_free_inodes_percent", h.SoftFreeInodesPercent, 1, maxFreePercent},
		{"hard_free_inodes_percent", h.HardFreeInodesPercent, 1, h.SoftFreeInodesPercent},
		{"job_reserve_gib", h.JobReserveGiB, 0, maxJobReserveGiB},
	}
	for _, c := range checks {
		if err := inRange(c.key, c.val, c.lo, c.hi); err != nil {
			return err
		}
	}
	return nil
}

func (h HostGC) validateSwitches() error {
	switch h.LayerFilesystem {
	case LayerFilesystemAdvisory, LayerFilesystemUse, LayerFilesystemIgnore:
	default:
		return fmt.Errorf(`layer_filesystem = %q is invalid: must be "advisory", "use" or "ignore"`, h.LayerFilesystem)
	}
	switch h.HardPressureAction {
	case HardPressureActionLog:
	case HardPressureActionRefuse:
		// Refusing is fair only after a round tried to reclaim, which a log-mode
		// round never does; and without a probe there is no level to act on.
		if h.EffectiveMode() != HostGCModeAct {
			return fmt.Errorf(`hard_pressure_action = "refuse" needs mode = "act": a create is refused only after a round has tried to reclaim space (ADR-007, Q3)`)
		}
		if h.ProbeIntervalMinutes == 0 {
			return fmt.Errorf(`hard_pressure_action = "refuse" needs the disk probe: set probe_interval_minutes above 0`)
		}
	default:
		return fmt.Errorf(`hard_pressure_action = %q is invalid: must be "log" or "refuse"`, h.HardPressureAction)
	}
	switch h.EvictCurrentCaches {
	case EvictCurrentCachesNever:
	case EvictCurrentCachesPress:
		return fmt.Errorf(`evict_current_caches = "pressure" is not available in this release: current caches are never evicted until the wipe protocol is proven (ADR-007, Q2)`)
	default:
		return fmt.Errorf(`evict_current_caches = %q is invalid: must be "never"`, h.EvictCurrentCaches)
	}
	return nil
}

// inRange reports a value outside [lo, hi] for key.
func inRange(key string, v, lo, hi int) error {
	if v < lo || v > hi {
		return fmt.Errorf("%s = %d is out of range: must be %d to %d", key, v, lo, hi)
	}
	return nil
}
