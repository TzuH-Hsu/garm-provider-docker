package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/strslice"
)

// DinD slot cache (ADR-006). A slot is a persistent DinD data root, keyed by
// (repository, pool, storage driver, DinD mode) plus an index. An allocation leases
// one slot exclusively, a quarantine helper scrubs it, and the sidecar mounts it at
// /var/lib/docker in place of a fresh dind-state volume.

// Values of LabelDindState on a DinD sidecar.
const (
	DindStateSlot      = "slot"
	DindStateEphemeral = "ephemeral"
)

// DindSlotStopTimeoutSeconds is a slot sidecar's StopTimeout: dockerd's own
// shutdown-timeout is 15 s, so 30 s lets it close its databases before the teardown
// releases the lease.
const DindSlotStopTimeoutSeconds = 30

const (
	dindSlotVolumePrefix = "garm-dind-slot-"
	dindSlotLeasePrefix  = "garm-dind-lease-"

	// dindPoolKeyLen and dindLeaseHashLen are hex lengths: 32 and 64 bits.
	dindPoolKeyLen   = 8
	dindLeaseHashLen = 16
)

// DindSlotPruneClaimName is the fixed name of the host-wide burst guard. Creating a
// container of this name is the claim, so at most one large delete in a slot runs on
// the host at a time. It carries no controller ID: the disk is shared by every
// controller on the daemon.
const DindSlotPruneClaimName = "garm-dind-slot-prune"

// DindPoolKey returns the first 8 hex characters of sha256 over the pool ID, the
// storage driver and the DinD mode, joined by NUL bytes. Keying on the pool keeps the
// trust levels an operator separates by pool apart; keying on the driver and mode
// keeps a data root from being opened under another layout.
func DindPoolKey(poolID, storageDriver, dindMode string) string {
	sum := sha256.Sum256([]byte(poolID + "\x00" + storageDriver + "\x00" + dindMode))
	return hex.EncodeToString(sum[:])[:dindPoolKeyLen]
}

// DindSlotVolumeName returns garm-dind-slot-<repokey>-<poolkey>-<index>.
func DindSlotVolumeName(repoKey, poolKey string, index int) string {
	return dindSlotVolumePrefix + repoKey + "-" + poolKey + "-" + strconv.Itoa(index)
}

// DindSlotLeaseName returns the lease container's name for a slot volume:
// garm-dind-lease-<first 16 hex of sha256(volume name)>. Docker refuses a second
// container of a name, so creating it is an atomic claim across provider processes
// and controllers. Derived from the volume actually leased, which may be a reconciled
// alternate of the preferred name.
func DindSlotLeaseName(slotVolume string) string {
	sum := sha256.Sum256([]byte(slotVolume))
	return dindSlotLeasePrefix + hex.EncodeToString(sum[:])[:dindLeaseHashLen]
}

// DindSlotIdentity is what a slot volume's labels derive from.
type DindSlotIdentity struct {
	ControllerID  string
	RepoKey       string
	RepoURLDigest string
	PoolKey       string
	StorageDriver string
	DindMode      string
	Index         int
}

// Labels returns the slot volume's labels: a cache volume of kind dind-state (ADR-003)
// with the slot's key and index. It has no instance-name, so no teardown, sweep or
// rollback can match it, and the provider never removes it.
func (s DindSlotIdentity) Labels(lastUsed time.Time) map[string]string {
	base := CacheVolumeIdentity{ControllerID: s.ControllerID, RepoKey: s.RepoKey, RepoURLDigest: s.RepoURLDigest}
	labels := base.baseCacheLabels(CacheKindDindState, lastUsed)
	labels[LabelPoolKey] = s.PoolKey
	labels[LabelStorageDriver] = s.StorageDriver
	labels[LabelDindMode] = s.DindMode
	labels[LabelSlot] = strconv.Itoa(s.Index)
	return labels
}

// DindSlotLeaseMountDir is where a lease mounts its slot, read-only.
const DindSlotLeaseMountDir = "/garm-slot"

// dindSlotLeaseMemoryBytes is the lease's memory limit: it runs a shell and sleep.
const dindSlotLeaseMemoryBytes = 16 << 20

// dindSlotLeaseScript sleeps until stopped. The trap makes a stop immediate, since a
// shell as PID 1 ignores SIGTERM by default.
const dindSlotLeaseScript = `trap 'exit 0' TERM INT
while :; do sleep 3600 & wait $!; done`

// BuildDindSlotLeaseContainer returns the config of a lease: a minimal running
// container from the dind image with no network, unprivileged, 16 MiB, and the slot
// mounted read-only. It runs, unlike a stamp, because `docker container prune` removes
// stopped containers; the mount pins the slot against `docker volume prune`.
func BuildDindSlotLeaseContainer(image string, labels map[string]string, slotVolume string) (*container.Config, *container.HostConfig) {
	cfg := &container.Config{
		Image:      image,
		Labels:     labels,
		Entrypoint: strslice.StrSlice{"/bin/sh", "-c", dindSlotLeaseScript},
		Cmd:        strslice.StrSlice{},
	}
	host := &container.HostConfig{
		NetworkMode: "none",
		Mounts: []mount.Mount{{
			Type:     mount.TypeVolume,
			Source:   slotVolume,
			Target:   DindSlotLeaseMountDir,
			ReadOnly: true,
		}},
	}
	host.Resources.Memory = dindSlotLeaseMemoryBytes
	return cfg, host
}

// Files the scrub helper keeps at the top of a slot's data root. dockerd ignores them.
const (
	// dindSlotMarkerFile holds "engine=<major.minor> driver=<driver>". Its mtime is
	// the slot's last lease.
	dindSlotMarkerFile = ".garm-slot"

	// dindSlotAttemptsFile counts leases whose sidecar has not confirmed a start.
	// The scrub writes it, and a create that succeeds removes it, so a crashed or
	// rolled-back create leaves the slot dirty (ADR-006, Amendments).
	dindSlotAttemptsFile = ".garm-slot-attempts"

	// dindSlotUsageFile holds the bytes of images plus build cache after the last scrub,
	// for picking the largest idle slot to wipe.
	dindSlotUsageFile = ".garm-slot-usage"
)

// DindSlotClearAttemptsCmd is run in a slot sidecar once the create succeeds, so the
// next lease does not treat the slot as dirty.
var DindSlotClearAttemptsCmd = []string{"rm", "-f", DindStateDir + "/" + dindSlotAttemptsFile}

// dindSlotProbeScript reads a slot's bookkeeping through a lease's read-only mount
// without starting a daemon. It prints one line:
//
//	slot <marker mtime epoch or -> <attempts> <usage bytes or -1> <empty|used>
const dindSlotProbeScript = `cd ` + DindSlotLeaseMountDir + ` || exit 3
m=-
[ -f ` + dindSlotMarkerFile + ` ] && m=$(stat -c %Y ` + dindSlotMarkerFile + `)
a=0
[ -f ` + dindSlotAttemptsFile + ` ] && a=$(head -c 16 ` + dindSlotAttemptsFile + ` | tr -cd 0-9)
u=-1
[ -f ` + dindSlotUsageFile + ` ] && u=$(head -c 32 ` + dindSlotUsageFile + ` | tr -cd 0-9)
e=empty
[ -n "$(ls -A | grep -v '^\.garm-slot')" ] && e=used
echo "slot ${m:--} ${a:-1} ${u:--1} $e"`

// DindSlotProbeCmd is the exec that reads a slot's bookkeeping through its lease.
var DindSlotProbeCmd = []string{"/bin/sh", "-c", dindSlotProbeScript}

// DindSlotProbe is what DindSlotProbeCmd reports.
type DindSlotProbe struct {
	// HasMarker reports a marker; LastLease is its mtime.
	HasMarker bool
	LastLease time.Time

	// Attempts counts leases with no confirmed sidecar start since the last success.
	Attempts int

	// UsageBytes is images plus build cache at the last scrub, -1 when unknown.
	UsageBytes int64

	// Used reports a data root with anything besides the provider's own files.
	Used bool
}

// ParseDindSlotProbe decodes DindSlotProbeCmd's output.
func ParseDindSlotProbe(out string) (DindSlotProbe, error) {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 5 || f[0] != "slot" {
			continue
		}
		var p DindSlotProbe
		if f[1] != "-" {
			sec, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				return DindSlotProbe{}, fmt.Errorf("slot probe: bad marker mtime %q: %w", f[1], err)
			}
			p.HasMarker, p.LastLease = true, time.Unix(sec, 0)
		}
		a, err := strconv.Atoi(f[2])
		if err != nil {
			return DindSlotProbe{}, fmt.Errorf("slot probe: bad attempts %q: %w", f[2], err)
		}
		p.Attempts = a
		u, err := strconv.ParseInt(f[3], 10, 64)
		if err != nil {
			return DindSlotProbe{}, fmt.Errorf("slot probe: bad usage %q: %w", f[3], err)
		}
		p.UsageBytes = u
		switch f[4] {
		case "used":
			p.Used = true
		case "empty":
		default:
			return DindSlotProbe{}, fmt.Errorf("slot probe: bad state %q", f[4])
		}
		return p, nil
	}
	return DindSlotProbe{}, fmt.Errorf("slot probe: no record in output %q", truncateForError(out))
}

// truncateForError keeps an error message short.
func truncateForError(s string) string {
	const limit = 200
	if len(s) > limit {
		return s[:limit] + "..."
	}
	return s
}
