package hostgc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// Lineages: the config field an image reference came from.
const (
	LineageRunnerImage = "runner_image"
	LineageDindImage   = "dind_image"
	lineageFlavorPref  = "flavor:"
)

// FlavorLineage is the lineage of a flavor's runner image.
func FlavorLineage(name string) string { return lineageFlavorPref + name }

// ProtectedImage is one configured image of a provider entry. ImageID is set only when
// the image is present locally. OSKey is set only for runner images; for one that is not
// present it is the key last known for the same reference, or empty: OS unknown.
type ProtectedImage struct {
	Lineage string `json:"lineage"`
	Ref     string `json:"ref"`
	ImageID string `json:"image_id,omitempty"`
	OSKey   string `json:"os_key,omitempty"`
}

// Protection is what one provider entry's current config can select (ADR-007,
// Protection records). Incomplete means an image inspect failed with an error other
// than NotFound, so the record cannot vouch for every identity.
type Protection struct {
	Generation          string           `json:"generation"`
	PnpmMajor           string           `json:"pnpm_major"`
	AllowUnpinnedRunner bool             `json:"allow_unpinned_runner_image,omitempty"`
	AllowUnpinnedDind   bool             `json:"allow_unpinned_dind_image,omitempty"`
	Images              []ProtectedImage `json:"images"`
	Incomplete          bool             `json:"incomplete,omitempty"`
	// DepCache is the entry's dependency cache tuples, one per tier, set only when
	// [dep_cache] is enabled (ADR-008, Rotation and reclaim). A record without them
	// protects no deps volume.
	DepCache []DepCacheTuple `json:"dep_cache,omitempty"`
}

// DepCacheTuple is one entry's dependency cache generation, tier and that tier's
// effective rotation. The set keeps tuples whole, so a deps volume is protected only
// by one entry's tuple, never by a generation from one entry and a rotation from
// another.
type DepCacheTuple struct {
	Generation string `json:"generation"`
	Tier       string `json:"tier"`
	RotateDays int    `json:"rotate_days"`
}

// OSKey returns the OS key the record has for the image ref of lineage, or "".
func (p Protection) OSKey(lineage, ref string) string {
	for _, img := range p.Images {
		if img.Lineage == lineage && img.Ref == ref {
			return img.OSKey
		}
	}
	return ""
}

// UnknownOS returns the lineages of the runner images whose OS the record does not
// know. A DinD image never has an OS key and mounts no toolcache, pnpm or
// deps volume.
func (p Protection) UnknownOS() []string {
	var out []string
	for _, img := range p.Images {
		if img.OSKey == "" && img.Lineage != LineageDindImage {
			out = append(out, img.Lineage)
		}
	}
	return out
}

// Fingerprint identifies the record's contents, so a config edit under the same path
// publishes a new record at once.
func (p Protection) Fingerprint() string {
	b, _ := json.Marshal(p.canonical())
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:shortHashLen]
}

// canonical returns p with its images in a fixed order.
func (p Protection) canonical() Protection {
	c := p
	c.Images = slices.Clone(p.Images)
	c.DepCache = slices.Clone(p.DepCache)
	slices.SortFunc(c.DepCache, func(a, b DepCacheTuple) int {
		return strings.Compare(a.Tier+"\x00"+a.Generation+"\x00"+strconv.Itoa(a.RotateDays),
			b.Tier+"\x00"+b.Generation+"\x00"+strconv.Itoa(b.RotateDays))
	})
	slices.SortFunc(c.Images, func(a, b ProtectedImage) int {
		return strings.Compare(a.Lineage+"\x00"+a.Ref, b.Lineage+"\x00"+b.Ref)
	})
	return c
}

// Labels returns the record container's labels.
func (p Protection) Labels(controllerID, configKey string) map[string]string {
	b, _ := json.Marshal(p.canonical())
	labels := OwnedLabels(controllerID, RoleProtection)
	labels[LabelConfigKey] = configKey
	labels[LabelFingerprint] = p.Fingerprint()
	labels[LabelProtection] = string(b)
	return labels
}

// ParseProtection decodes a record container's labels.
func ParseProtection(labels map[string]string) (Protection, error) {
	raw, ok := labels[LabelProtection]
	if !ok {
		return Protection{}, errors.New("protection record has no payload")
	}
	var p Protection
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return Protection{}, fmt.Errorf("protection record payload: %w", err)
	}
	return p, nil
}

// ListedProtection is a protection record container as a round listed it.
type ListedProtection struct {
	ID           string
	ControllerID string
	ConfigKey    string
	Created      time.Time
	Protection   Protection
	// Err is set when the payload could not be parsed; such a record counts as
	// incomplete.
	Err error
}

// Live reports whether the record counts towards the protection set at now.
func (l ListedProtection) Live(now time.Time) bool { return now.Sub(l.Created) < LiveAge }

// Fresh reports whether the record is recent enough for a safe merge.
func (l ListedProtection) Fresh(now time.Time) bool { return now.Sub(l.Created) <= FreshAge }

// Merge statuses (the summary's protection field).
const (
	ProtectionOK          = "ok"
	ProtectionStale       = "stale"
	ProtectionIncomplete  = "incomplete"
	ProtectionUnpublished = "unpublished"
)

// ProtectionSet is the union of every live protection record on the host.
type ProtectionSet struct {
	// Status is ProtectionOK only when every live record is fresh and complete and
	// every active controller has one. Anything else keeps volumes log-only. When
	// records are both stale and incomplete, Status is ProtectionIncomplete.
	Status string
	// Entries counts the live records, one per provider entry config.
	Entries int

	Generations map[string]bool
	PnpmMajors  map[string]bool
	OSKeys      map[string]bool
	// AnyOSGenerations and AnyOSPnpmMajors are those of the records with a runner image
	// of unknown OS (Protection.UnknownOS): its caches may be of any OS key.
	AnyOSGenerations map[string]bool
	AnyOSPnpmMajors  map[string]bool
	// AnyOSDepTuples are the dependency cache tuples of the same records.
	AnyOSDepTuples map[DepCacheTuple]bool
	// ImageIDs are content IDs, "sha256:<hex>".
	ImageIDs map[string]bool
	// AllowUnpinned lists the controllers with a live record that relaxes pinning.
	AllowUnpinned map[string]bool
	// DepTuples are the dependency cache tuples of the live records.
	DepTuples map[DepCacheTuple]bool
}

// MergeProtection builds the protection set at now from the listed records and the
// controllers that created a managed container in the last LiveAge.
func MergeProtection(records []ListedProtection, activeControllers []string, now time.Time) ProtectionSet {
	set := ProtectionSet{
		Status:           ProtectionOK,
		Generations:      map[string]bool{},
		PnpmMajors:       map[string]bool{},
		OSKeys:           map[string]bool{},
		AnyOSGenerations: map[string]bool{},
		AnyOSPnpmMajors:  map[string]bool{},
		AnyOSDepTuples:   map[DepCacheTuple]bool{},
		ImageIDs:         map[string]bool{},
		AllowUnpinned:    map[string]bool{},
		DepTuples:        map[DepCacheTuple]bool{},
	}
	published := map[string]bool{}
	stale, incomplete := false, false
	for _, r := range records {
		if !r.Live(now) {
			continue
		}
		set.Entries++
		published[r.ControllerID] = true
		if !r.Fresh(now) {
			stale = true
		}
		if r.Err != nil || r.Protection.Incomplete {
			incomplete = true
		}
		set.add(r)
	}
	for _, c := range activeControllers {
		if !published[c] {
			set.Status = ProtectionUnpublished
			return set
		}
	}
	// Incomplete wins over stale: image removal tolerates a stale record, whose
	// identities are still in the union, but never an unknown identity.
	switch {
	case incomplete:
		set.Status = ProtectionIncomplete
	case stale:
		set.Status = ProtectionStale
	}
	return set
}

func (s ProtectionSet) add(r ListedProtection) {
	p := r.Protection
	if p.Generation != "" {
		s.Generations[p.Generation] = true
	}
	if p.PnpmMajor != "" {
		s.PnpmMajors[p.PnpmMajor] = true
	}
	for _, t := range p.DepCache {
		s.DepTuples[t] = true
	}
	if p.AllowUnpinnedRunner || p.AllowUnpinnedDind {
		s.AllowUnpinned[r.ControllerID] = true
	}
	for _, img := range p.Images {
		if img.ImageID != "" {
			s.ImageIDs[img.ImageID] = true
		}
		if img.OSKey != "" {
			s.OSKeys[img.OSKey] = true
		}
	}
	if len(p.UnknownOS()) > 0 {
		s.AnyOSGenerations[p.Generation] = true
		s.AnyOSPnpmMajors[p.PnpmMajor] = true
		for _, t := range p.DepCache {
			s.AnyOSDepTuples[t] = true
		}
	}
}

// ProtectsVolume reports whether a cache volume's identity is still selected by some
// live entry at the daemon time now: a toolcache by its generation and OS key, a pnpm
// store by its major and OS key, an externals volume by its image's content ID, a deps
// volume by its tuple, OS key and epoch (protectsDeps). An entry with a runner image of
// unknown OS selects every OS key. A cache tier on a toolcache or pnpm volume does not
// change how it is protected. Any other kind, or a label set missing its identity,
// counts as protected, so it is never superseded.
func (s ProtectionSet) ProtectsVolume(labels map[string]string, now time.Time) bool {
	switch spec.CacheKind(labels[spec.LabelCacheKind]) {
	case spec.CacheKindToolcache:
		g := labels[spec.LabelGeneration]
		return s.AnyOSGenerations[g] || s.bothKnown(s.Generations, g, labels[spec.LabelOSRelease])
	case spec.CacheKindPnpm:
		m := labels[spec.LabelPnpmMajor]
		return s.AnyOSPnpmMajors[m] || s.bothKnown(s.PnpmMajors, m, labels[spec.LabelOSRelease])
	case spec.CacheKindExternals:
		d := labels[spec.LabelImageDigest]
		return d == "" || s.ImageIDs["sha256:"+d]
	case spec.CacheKindDeps:
		return s.protectsDeps(labels, now)
	default:
		return true
	}
}

// bothKnown reports whether salt is in salts and osKey in the set's OS keys. A
// missing value cannot be matched, so the volume counts as protected.
func (s ProtectionSet) bothKnown(salts map[string]bool, salt, osKey string) bool {
	if salt == "" || osKey == "" {
		return true
	}
	return salts[salt] && s.OSKeys[osKey]
}

// protectsDeps reports whether a deps volume is still selected (ADR-008, Rotation and
// reclaim): its generation, tier and rotation are one live record's tuple, its OS key
// is in the set or that record has a runner image of unknown OS, and its epoch is the
// current one for its repository at now or the next. With rotation off there is one
// epoch, which is always current. The pool key adds nothing. A label that is missing or
// cannot be parsed cannot be matched, so the volume counts as protected.
func (s ProtectionSet) protectsDeps(labels map[string]string, now time.Time) bool {
	gen, osKey, digest := labels[spec.LabelDepGeneration], labels[spec.LabelOSRelease], labels[spec.LabelRepoURLDigest]
	tier := labels[spec.LabelCacheTier]
	rotate, rerr := strconv.Atoi(labels[spec.LabelDepRotate])
	epoch, eerr := strconv.ParseInt(labels[spec.LabelDepEpoch], 10, 64)
	if gen == "" || osKey == "" || digest == "" || rerr != nil || eerr != nil || rotate < 0 {
		return true
	}
	if tier != string(spec.CacheTierTrusted) && tier != string(spec.CacheTierUntrusted) {
		return true
	}
	tuple := DepCacheTuple{Generation: gen, Tier: tier, RotateDays: rotate}
	if !s.AnyOSDepTuples[tuple] && (!s.DepTuples[tuple] || !s.OSKeys[osKey]) {
		return false
	}
	if rotate == 0 {
		return true
	}
	current, err := spec.DepEpoch(now, digest, rotate)
	if err != nil {
		return true
	}
	return epoch == current || epoch == current+1
}

// OrphanProtections returns the records that are no longer live. A round removes them
// by ID: each pins the image it was created from.
func OrphanProtections(records []ListedProtection, now time.Time) []ListedProtection {
	var out []ListedProtection
	for _, r := range records {
		if !r.Live(now) {
			out = append(out, r)
		}
	}
	return out
}
