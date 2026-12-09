package spec

import (
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
)

// CacheKindDeps is a per-repository language dependency cache (ADR-008): one volume
// per repository, OS release, generation, rotation and epoch.
const CacheKindDeps CacheKind = "deps"

// Labels of a deps volume (ADR-008, Cache kind and keys). They are identity labels,
// and a deps volume must carry all three.
//
//   - LabelDepGeneration is [dep_cache].generation.
//   - LabelDepRotate is the effective rotate_days, in decimal; "0" is no rotation.
//   - LabelDepEpoch is the rotation epoch the volume was created for, in decimal.
const (
	LabelDepGeneration = "garm.docker/dep-generation"
	LabelDepRotate     = "garm.docker/dep-rotate"
	LabelDepEpoch      = "garm.docker/dep-epoch"
)

// LabelDepCacheCapability is the runner image label that says the image prepares a
// dependency cache: it has the mount point, the entrypoint step and the job-started
// pre-check. Only the value "1" counts. An image without it gets no volume.
const LabelDepCacheCapability = "garm.docker/dep-cache"

// Environment of a runner with a dependency cache. GARM_DEP_CACHE_DIR and
// GARM_DEP_CACHE_TOOLS drive the entrypoint and the job-started pre-check; the tool
// variables point each tool at its sub-directory.
const (
	DepCacheDirEnv   = "GARM_DEP_CACHE_DIR"
	DepCacheToolsEnv = "GARM_DEP_CACHE_TOOLS"
	GoModCacheEnv    = "GOMODCACHE"
	GoBuildCacheEnv  = "GOCACHE"
)

// Sub-directories of the Go tool under the mount.
const (
	depGoModSubdir   = "go/mod"
	depGoBuildSubdir = "go/build"
)

// depToolGo is the Go tool's name, duplicated from package config, which spec does
// not import.
const depToolGo = "go"

// secondsPerDay converts the daemon's time to whole days since the Unix epoch.
const secondsPerDay = 86400

// depOffsetHexLen is how many leading hex characters of repo-url-digest give a
// repository's rotation offset.
const depOffsetHexLen = 8

// DepsVolumeName returns
// garm-cache-deps-<repokey>-<oskey>-<generation>-r<rotateDays>-e<epoch>.
func DepsVolumeName(repoKey, osKey, generation string, rotateDays int, epoch int64) string {
	return cacheVolumeNamePrefix + string(CacheKindDeps) + "-" + repoKey + "-" + osKey + "-" + generation +
		"-r" + strconv.Itoa(rotateDays) + "-e" + strconv.FormatInt(epoch, 10)
}

// DepsLabels returns a deps volume's labels. The OS key is always set: a deps volume
// is never shared across OS releases.
func (c CacheVolumeIdentity) DepsLabels(generation string, rotateDays int, epoch int64, lastUsed time.Time) map[string]string {
	labels := c.baseCacheLabels(CacheKindDeps, lastUsed)
	c.addOSKey(labels)
	labels[LabelDepGeneration] = generation
	labels[LabelDepRotate] = strconv.Itoa(rotateDays)
	labels[LabelDepEpoch] = strconv.FormatInt(epoch, 10)
	return labels
}

// depOffset is the first depOffsetHexLen hex characters of repoURLDigest read as a
// number, modulo rotateDays, so repositories roll over on different days.
func depOffset(repoURLDigest string, rotateDays int) (int64, error) {
	if len(repoURLDigest) < depOffsetHexLen {
		return 0, fmt.Errorf("repo-url-digest %q is shorter than %d hex characters", repoURLDigest, depOffsetHexLen)
	}
	n, err := strconv.ParseUint(repoURLDigest[:depOffsetHexLen], 16, 32)
	if err != nil {
		return 0, fmt.Errorf("repo-url-digest %q does not start with %d hex characters: %w", repoURLDigest, depOffsetHexLen, err)
	}
	return int64(n % uint64(rotateDays)), nil
}

// DepEpoch returns the rotation epoch at the daemon time at:
// floor((days since the Unix epoch + offset) / rotateDays), or 0 with rotation off
// (ADR-008, Cache kind and keys).
func DepEpoch(at time.Time, repoURLDigest string, rotateDays int) (int64, error) {
	if rotateDays < 0 {
		return 0, fmt.Errorf("rotate_days %d is negative", rotateDays)
	}
	if rotateDays == 0 {
		return 0, nil
	}
	off, err := depOffset(repoURLDigest, rotateDays)
	if err != nil {
		return 0, err
	}
	return floorDiv(floorDiv(at.Unix(), secondsPerDay)+off, int64(rotateDays)), nil
}

// DepEpochStart returns the daemon time at which epoch begins for a repository. With
// rotation off there are no boundaries, and it returns an error.
func DepEpochStart(epoch int64, repoURLDigest string, rotateDays int) (time.Time, error) {
	if rotateDays <= 0 {
		return time.Time{}, fmt.Errorf("rotate_days %d has no epoch boundaries", rotateDays)
	}
	off, err := depOffset(repoURLDigest, rotateDays)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix((epoch*int64(rotateDays)-off)*secondsPerDay, 0).UTC(), nil
}

// floorDiv divides rounding towards negative infinity.
func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// RunnerDepCacheCapable reports whether a runner image's labels declare the
// dependency-cache capability.
func RunnerDepCacheCapable(imageLabels map[string]string) bool {
	return imageLabels[LabelDepCacheCapability] == "1"
}

// DepCacheEnv returns the runner variables of a dependency cache mounted at mountPath
// with tools enabled, or nil when either is empty. Only Go sets variables of its own in
// this release. The caller merges extra_env after these, so a pool cannot point a tool
// elsewhere.
func DepCacheEnv(mountPath string, tools []string) []string {
	if mountPath == "" || len(tools) == 0 {
		return nil
	}
	env := []string{
		DepCacheDirEnv + "=" + mountPath,
		DepCacheToolsEnv + "=" + strings.Join(tools, " "),
	}
	for _, t := range tools {
		if t == depToolGo {
			env = append(env,
				GoModCacheEnv+"="+path.Join(mountPath, depGoModSubdir),
				GoBuildCacheEnv+"="+path.Join(mountPath, depGoBuildSubdir))
		}
	}
	return env
}
