package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
)

// CacheKindDeps is a per-repository language dependency cache (ADR-008): one volume
// per repository, OS release, trust tier, generation, rotation and epoch, and with the
// pool scope also per pool.
const CacheKindDeps CacheKind = "deps"

// Labels of a deps volume (ADR-008, Cache kind and keys). They are identity labels,
// and a deps volume must carry all three, and LabelCacheTier.
//
//   - LabelDepGeneration is [dep_cache].generation.
//   - LabelDepRotate is the tier's effective rotation in days, in decimal; "0" is no
//     rotation.
//   - LabelDepEpoch is the rotation epoch the volume was created for, in decimal.
const (
	LabelDepGeneration = "garm.docker/dep-generation"
	LabelDepRotate     = "garm.docker/dep-rotate"
	LabelDepEpoch      = "garm.docker/dep-epoch"
)

// LabelDepCacheCapability is the runner image label that says the image prepares a
// dependency cache: it has the mount point, the entrypoint step and the job-started
// pre-check with its trust gate. Only the value "1" counts. An image without it gets
// no volume.
const LabelDepCacheCapability = "garm.docker/dep-cache"

// Environment of a runner with a dependency cache. The entrypoint, as root and
// before the runner starts, copies the GARM_DEP_CACHE_* variables into the
// root-owned, read-only /etc/garm/dep-cache.conf, the only place the job-started
// trust gate and pre-check read them from, so nothing a job can set reaches the
// gate. The tool variables point each tool at its sub-directory. All are
// provider-injected, so extra_env cannot override them.
const (
	DepCacheDirEnv             = "GARM_DEP_CACHE_DIR"
	DepCacheToolsEnv           = "GARM_DEP_CACHE_TOOLS"
	DepCacheTierEnv            = "GARM_DEP_CACHE_TIER"
	DepCacheUntrustedEnv       = "GARM_DEP_CACHE_UNTRUSTED"
	DepCacheTrustedEventsEnv   = "GARM_DEP_CACHE_TRUSTED_EVENTS"
	DepCacheUntrustedActorsEnv = "GARM_DEP_CACHE_UNTRUSTED_ACTORS"
	GoModCacheEnv              = "GOMODCACHE"
	GoBuildCacheEnv            = "GOCACHE"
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

// depPoolKeyLen is the hex length of a deps volume's pool key: 32 bits.
const depPoolKeyLen = 8

// DepPoolKey returns the first 8 hex characters of sha256 over the pool ID, the pool
// key of a deps volume with [dep_cache].scope = "pool" (ADR-008, Cache kind and keys).
func DepPoolKey(poolID string) string {
	sum := sha256.Sum256([]byte(poolID))
	return hex.EncodeToString(sum[:])[:depPoolKeyLen]
}

// DepsKey is what a deps volume's name and labels add to its repository identity.
// PoolKey is empty unless the scope is "pool".
type DepsKey struct {
	Generation string
	RotateDays int
	Epoch      int64
	PoolKey    string
}

// DepsVolumeName returns
// garm-cache-deps-<repokey>-<oskey>-<generation>-r<rotate>-e<epoch>[-p<poolkey>][-u].
func DepsVolumeName(id CacheVolumeIdentity, k DepsKey) string {
	name := cacheVolumeNamePrefix + string(CacheKindDeps) + "-" + id.RepoKey + "-" + id.OSKey + "-" + k.Generation +
		"-r" + strconv.Itoa(k.RotateDays) + "-e" + strconv.FormatInt(k.Epoch, 10)
	if k.PoolKey != "" {
		name += "-p" + k.PoolKey
	}
	return TieredVolumeName(name, id.Tier)
}

// DepsLabels returns a deps volume's labels. The OS key and the tier are always set:
// a deps volume is never shared across OS releases or tiers. The pool key is set only
// with the pool scope.
func (c CacheVolumeIdentity) DepsLabels(k DepsKey, lastUsed time.Time) map[string]string {
	labels := c.baseCacheLabels(CacheKindDeps, lastUsed)
	c.addOSKey(labels)
	labels[LabelCacheTier] = c.Tier.String()
	labels[LabelDepGeneration] = k.Generation
	labels[LabelDepRotate] = strconv.Itoa(k.RotateDays)
	labels[LabelDepEpoch] = strconv.FormatInt(k.Epoch, 10)
	if k.PoolKey != "" {
		labels[LabelPoolKey] = k.PoolKey
	}
	return labels
}

// validateDepsPoolScope returns an error unless a deps volume (got) has exactly the
// pool key want expects, absent included. A repository-scoped create must not adopt a
// pool-scoped volume, which the label filter, matching only the labels want sets,
// would otherwise return.
func validateDepsPoolScope(name string, got, want map[string]string) error {
	if CacheKind(want[LabelCacheKind]) != CacheKindDeps {
		return nil
	}
	if got[LabelPoolKey] != want[LabelPoolKey] {
		return fmt.Errorf("deps cache volume %q already exists but its %s=%q does not match the expected %q; refusing to cross dependency cache scopes", name, LabelPoolKey, got[LabelPoolKey], want[LabelPoolKey])
	}
	return nil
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

// JobStartedHookEnv is the variable that names the script the runner runs before a
// job's first step, and JobStartedHookPath the runner images' own dispatcher, which
// their ENV points it at (ADR-002). The dispatcher runs the dependency cache's trust
// gate and pre-check.
const (
	JobStartedHookEnv  = "ACTIONS_RUNNER_HOOK_JOB_STARTED"
	JobStartedHookPath = "/opt/garm/hooks/job-started.sh"
)

// RunsStockJobStartedHook reports whether a runner with this image environment and
// this pool environment, which wins over the image's as it does in Docker, runs the
// images' dispatcher. With any other hook, or none, nothing gates the dependency cache.
func RunsStockJobStartedHook(imageEnv []string, poolEnv map[string]string) bool {
	if v, ok := poolEnv[JobStartedHookEnv]; ok {
		return v == JobStartedHookPath
	}
	hook := ""
	for _, kv := range imageEnv {
		if v, ok := strings.CutPrefix(kv, JobStartedHookEnv+"="); ok {
			hook = v
		}
	}
	return hook == JobStartedHookPath
}

// DepCacheGate is what the job-started trust gate needs (ADR-008, Trust gate): the
// pool's tier, [dep_cache].untrusted ("fail" or "allow") and the two trust lists. The
// gate is active on the trusted tier unless Untrusted is "allow".
type DepCacheGate struct {
	Tier            CacheTier
	Untrusted       string
	TrustedEvents   []string
	UntrustedActors []string
}

// DepCacheEnv returns the runner variables of a dependency cache mounted at mountPath
// with tools enabled, or nil when either is empty: the mount and tools, the trust
// gate's inputs, and each tool's own variables. Only Go sets variables of its own in
// this release. The caller merges extra_env after these, so a pool can neither point a
// tool elsewhere nor change the gate.
func DepCacheEnv(mountPath string, tools []string, gate DepCacheGate) []string {
	if mountPath == "" || len(tools) == 0 {
		return nil
	}
	env := []string{
		DepCacheDirEnv + "=" + mountPath,
		DepCacheToolsEnv + "=" + strings.Join(tools, " "),
		DepCacheTierEnv + "=" + gate.Tier.String(),
		DepCacheUntrustedEnv + "=" + gate.Untrusted,
		DepCacheTrustedEventsEnv + "=" + strings.Join(gate.TrustedEvents, " "),
		DepCacheUntrustedActorsEnv + "=" + strings.Join(gate.UntrustedActors, " "),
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
