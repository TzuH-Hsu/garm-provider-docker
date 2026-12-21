package hostgc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
// present it is the lineage's last known key, if any.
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
}

// OSKey returns the OS key the record has for lineage, or "".
func (p Protection) OSKey(lineage string) string {
	for _, img := range p.Images {
		if img.Lineage == lineage {
			return img.OSKey
		}
	}
	return ""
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
	// ImageIDs are content IDs, "sha256:<hex>".
	ImageIDs map[string]bool
	// AllowUnpinned lists the controllers with a live record that relaxes pinning.
	AllowUnpinned map[string]bool
}

// MergeProtection builds the protection set at now from the listed records and the
// controllers that created a managed container in the last LiveAge.
func MergeProtection(records []ListedProtection, activeControllers []string, now time.Time) ProtectionSet {
	set := ProtectionSet{
		Status:        ProtectionOK,
		Generations:   map[string]bool{},
		PnpmMajors:    map[string]bool{},
		OSKeys:        map[string]bool{},
		ImageIDs:      map[string]bool{},
		AllowUnpinned: map[string]bool{},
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
}

// ProtectsVolume reports whether a cache volume's identity is still selected by some
// live entry: a toolcache by its generation and OS key, a pnpm store by its major
// and OS key, an externals volume by its image's content ID. Any other kind, or a
// label set missing its identity, counts as protected, so it is never superseded.
func (s ProtectionSet) ProtectsVolume(labels map[string]string) bool {
	switch spec.CacheKind(labels[spec.LabelCacheKind]) {
	case spec.CacheKindToolcache:
		return s.bothKnown(s.Generations, labels[spec.LabelGeneration], labels[spec.LabelOSRelease])
	case spec.CacheKindPnpm:
		return s.bothKnown(s.PnpmMajors, labels[spec.LabelPnpmMajor], labels[spec.LabelOSRelease])
	case spec.CacheKindExternals:
		d := labels[spec.LabelImageDigest]
		return d == "" || s.ImageIDs["sha256:"+d]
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
