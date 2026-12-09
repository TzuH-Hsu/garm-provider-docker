// Package hostgc holds the pure decisions of host GC (ADR-007): resource names,
// protection records and their merge, record volumes, volume and image retirement,
// the disk-pressure level and the round's notices and summary. Nothing here calls
// Docker or reads the clock; the provider passes in the daemon's time.
package hostgc

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// Interval is the round window: a round, a protection record and a probe are due at
// most once per window per controller (or provider entry).
const Interval = 5 * time.Minute

// Ages of protection records and controllers (ADR-007, Protection records).
const (
	// FreshAge is three intervals: a record older than this is stale.
	FreshAge = 3 * Interval
	// LiveAge bounds a live record, and the last create of an active controller.
	LiveAge = 24 * time.Hour
)

// RoundDeadline is the detached round's hard deadline from its start.
const RoundDeadline = 12 * time.Minute

// Name prefixes of host GC's resources. None of them starts with a cache volume's
// prefix, so no cache GC or cruft scan matches one.
const (
	roundStampPrefix  = "garm-hostgc-"
	resultPrefix      = "garm-gcresult-"
	probeResultPrefix = "garm-gcprobe-"
	protectionPrefix  = "garm-gcprot-"
	probeVolumePrefix = "garm-gc-probe-"
	recordPrefix      = "garm-gcrecord-"
)

const (
	shortHashLen  = 16
	recordHashLen = 32
)

// hashHex returns the first n hex characters of sha256 over parts, joined by NUL so
// that no two part lists hash alike.
func hashHex(n int, parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:n]
}

// Window is the round window that t falls in.
func Window(t time.Time) int64 {
	return t.Unix() / int64(Interval/time.Second)
}

func windowed(prefix, hash string, window int64) string {
	return prefix + hash + "-" + strconv.FormatInt(window, 10)
}

// NameWindow returns the window a windowed name ends with. ok is false for a name
// without one.
func NameWindow(name string) (window int64, ok bool) {
	i := strings.LastIndexByte(name, '-')
	if i < 0 {
		return 0, false
	}
	w, err := strconv.ParseInt(name[i+1:], 10, 64)
	if err != nil || w < 0 {
		return 0, false
	}
	return w, true
}

// ConfigKey names one provider config file: a hash of its absolute path. Two provider
// entries that share a file share a protection record.
func ConfigKey(absPath string) string {
	return hashHex(shortHashLen, "config", absPath)
}

// RoundStampName is the claim of a controller's round in window.
func RoundStampName(controllerID string, window int64) string {
	return windowed(roundStampPrefix, hashHex(shortHashLen, controllerID), window)
}

// ResultName is the container that stores a controller's round summary and notices.
func ResultName(controllerID string, window int64) string {
	return windowed(resultPrefix, hashHex(shortHashLen, controllerID), window)
}

// ProbeResultName is the container that stores a controller's latest disk probe.
func ProbeResultName(controllerID string, window int64) string {
	return windowed(probeResultPrefix, hashHex(shortHashLen, controllerID), window)
}

// ProtectionName is the protection record of one provider entry in window.
func ProtectionName(controllerID, configKey string, window int64) string {
	return windowed(protectionPrefix, hashHex(shortHashLen, controllerID, configKey), window)
}

// ProbeVolumeName is the volume a controller's probe helper mounts, so its reading
// covers the filesystem that holds volumes.
func ProbeVolumeName(controllerID string) string {
	return probeVolumePrefix + hashHex(shortHashLen, controllerID)
}

// recordVolumeName names a record volume from its kind and name key. A second create
// of the same name returns the first volume, so the first writer wins.
func recordVolumeName(kind RecordKind, key ...string) string {
	return recordPrefix + hashHex(recordHashLen, append([]string{string(kind)}, key...)...)
}
