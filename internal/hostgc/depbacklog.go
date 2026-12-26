package hostgc

import (
	"strconv"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// depBacklogPeriods is how many epochs behind the current one a single superseded
// deps volume must be before it alone warrants the warning.
const depBacklogPeriods = 2

// DepBacklog summarises the superseded deps volumes with rotation on that a round has
// not emptied (ADR-008, Rotation and reclaim). The round logs one WARN line from it.
type DepBacklog struct {
	// Keys counts the (repository, OS release, tier, generation, rotation, pool) keys
	// that warrant the warning: more than one unemptied volume, or one at least two
	// epochs behind.
	Keys int
	// Total counts the unemptied superseded volumes of those keys.
	Total int
	// WorstVolume is the volume furthest behind its key's current epoch, and
	// WorstEpoch its epoch.
	WorstVolume string
	WorstEpoch  int64

	worstLag int64
}

// depBacklogKey is a deps volume's key without the epoch.
type depBacklogKey struct {
	repo, osKey, tier, generation, poolKey string
	rotate                                 int
}

// depBacklogEntry is one key's unemptied superseded volumes.
type depBacklogEntry struct {
	count  int
	maxLag int64
	worst  string
	epoch  int64
}

// EvaluateDepBacklog finds the deps volumes with rotation on whose epoch is behind the
// current one at the daemon time now, that are past grace counted from the start of
// the epoch that replaced them, that are not a shell (their latest event is not
// volume-reclaimed), and that this round does not plan to wipe. It needs no
// protection set: an epoch behind the current one is superseded whatever the set
// says, which is what makes the warning useful while the set is not OK.
func EvaluateDepBacklog(vols []CacheVolume, events map[string]Record, now time.Time, grace time.Duration, planned map[string]bool) DepBacklog {
	byKey := map[depBacklogKey]*depBacklogEntry{}
	for _, v := range vols {
		key, epoch, lag, ok := depBacklogCandidate(v, events, now, grace, planned)
		if !ok {
			continue
		}
		e := byKey[key]
		if e == nil {
			e = &depBacklogEntry{}
			byKey[key] = e
		}
		e.count++
		if lag > e.maxLag || (lag == e.maxLag && v.Name < e.worst) {
			e.maxLag, e.worst, e.epoch = lag, v.Name, epoch
		}
	}
	var b DepBacklog
	for _, e := range byKey {
		if e.count < 2 && e.maxLag < depBacklogPeriods {
			continue
		}
		b.Keys++
		b.Total += e.count
		if e.maxLag > b.worstLag || (e.maxLag == b.worstLag && (b.WorstVolume == "" || e.worst < b.WorstVolume)) {
			b.worstLag, b.WorstVolume, b.WorstEpoch = e.maxLag, e.worst, e.epoch
		}
	}
	return b
}

// depBacklogCandidate reports whether v counts towards the backlog, with its key, its
// epoch and how many epochs it is behind the current one.
func depBacklogCandidate(v CacheVolume, events map[string]Record, now time.Time, grace time.Duration, planned map[string]bool) (depBacklogKey, int64, int64, bool) {
	l := v.Labels
	if spec.CacheKind(l[spec.LabelCacheKind]) != spec.CacheKindDeps || planned[v.Name] {
		return depBacklogKey{}, 0, 0, false
	}
	if latest, ok := events[volumeKey(v.Name, v.CreatedAt)]; ok && latest.Kind == KindVolumeReclaimed {
		return depBacklogKey{}, 0, 0, false
	}
	rotate, rerr := strconv.Atoi(l[spec.LabelDepRotate])
	epoch, eerr := strconv.ParseInt(l[spec.LabelDepEpoch], 10, 64)
	digest := l[spec.LabelRepoURLDigest]
	if rerr != nil || eerr != nil || rotate <= 0 {
		return depBacklogKey{}, 0, 0, false
	}
	current, err := spec.DepEpoch(now, digest, rotate)
	if err != nil || epoch >= current {
		return depBacklogKey{}, 0, 0, false
	}
	replaced, err := spec.DepEpochStart(epoch+1, digest, rotate)
	if err != nil || now.Sub(replaced) < grace {
		return depBacklogKey{}, 0, 0, false
	}
	key := depBacklogKey{
		repo: l[spec.LabelRepo], osKey: l[spec.LabelOSRelease], tier: l[spec.LabelCacheTier],
		generation: l[spec.LabelDepGeneration], poolKey: l[spec.LabelPoolKey], rotate: rotate,
	}
	return key, epoch, current - epoch, true
}
