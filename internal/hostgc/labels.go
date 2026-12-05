package hostgc

import (
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// Roles of host GC's never-started containers. None carries an instance name, so no
// teardown or orphan sweep matches one (ADR-004), and none is a cache helper, so the
// leaked-helper reaper leaves them alone.
const (
	RoleRoundStamp  = "hostgc-stamp"
	RoleResult      = "hostgc-result"
	RoleProbeResult = "hostgc-probe"
	RoleProtection  = "gc-protect"
)

// Resource kinds of host GC's volumes. Neither carries the cache label.
const (
	ResourceRecord = "gc-record"
	ResourceProbe  = "gc-probe"
)

// Label keys.
const (
	LabelConfigKey   = "garm.docker/config-key"
	LabelFingerprint = "garm.docker/fingerprint"
	LabelProtection  = "garm.docker/protection"

	LabelRecordKind    = "garm.docker/record-kind"
	LabelRecordID      = "garm.docker/record-id"
	LabelTargetVolume  = "garm.docker/target-volume"
	LabelTargetCreated = "garm.docker/target-created"
	LabelLineage       = "garm.docker/lineage"
	LabelImageID       = "garm.docker/image-id"
	LabelImageRef      = "garm.docker/image-ref"

	// LabelGuardDeadline is the daemon time after which the burst guard's holder has
	// certainly exited, so any process may remove the guard by ID.
	LabelGuardDeadline = "garm.docker/guard-deadline"

	// LabelNoticePrefix and LabelSummaryPrefix prefix the result container's notices
	// and summary fields; LabelProbePrefix the probe result's fields.
	LabelNoticePrefix  = "garm.docker/notice."
	LabelSummaryPrefix = "garm.docker/gc."
	LabelProbePrefix   = "garm.docker/probe."
)

// OwnedLabels returns the labels of a host GC container of role for controllerID:
// managed, the controller and the role, and no instance name.
func OwnedLabels(controllerID, role string) map[string]string {
	return map[string]string{
		spec.LabelManaged:      "true",
		spec.LabelControllerID: controllerID,
		spec.LabelRole:         role,
	}
}

// IsOwned reports whether labels are those of a host GC container of role. An empty
// controllerID accepts any controller.
func IsOwned(labels map[string]string, controllerID, role string) bool {
	if labels[spec.LabelManaged] != "true" || labels[spec.LabelRole] != role {
		return false
	}
	if controllerID != "" && labels[spec.LabelControllerID] != controllerID {
		return false
	}
	_, hasInst := labels[spec.LabelInstanceName]
	return !hasInst
}

// FormatTime formats a daemon time for a label.
func FormatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// ParseTime parses a label time written by FormatTime, or a daemon timestamp.
func ParseTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}
