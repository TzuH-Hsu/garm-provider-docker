package hostgc

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/distribution/reference"
)

// Image is one local image as the daemon reports it. The two image stores fill the
// fields differently. The containerd store lists a digest-only pull ("repo@sha256:...")
// in RepoTags too, and its image list names only one repository in RepoDigests, so read
// them through HasTag and DigestRefs.
type Image struct {
	ID          string
	RepoDigests []string
	RepoTags    []string
	Created     time.Time
}

// ImageOrigin is what proves, or fails to prove, that the provider pulled an image.
type ImageOrigin string

const (
	// OriginRecorded: an image-current record of this controller names it.
	OriginRecorded ImageOrigin = "recorded"
	// OriginEvidenced: an externals volume of this controller carries its content ID.
	OriginEvidenced ImageOrigin = "evidenced"
	// OriginUnknown: no provider evidence; never removed.
	OriginUnknown ImageOrigin = "unknown"
)

// ImageInput is everything EvaluateImages needs, at the daemon time Now.
type ImageInput struct {
	Images []Image
	// Records are this controller's image-current, lineage-removed and
	// image-evidenced-seen records.
	Records []Record
	// EvidenceIDs are the content IDs ("sha256:<hex>") of this controller's externals
	// volumes, emptied shells included.
	EvidenceIDs map[string]bool
	// Protected are the content IDs any live protection record lists.
	Protected map[string]bool
	// AllowUnpinned is set when a live record of this controller relaxes pinning.
	AllowUnpinned bool

	Now            time.Time
	Grace          time.Duration
	EvidencedGrace time.Duration
	Keep           int
}

// ImageDecision is the round's verdict on one untagged, digest-pulled image.
type ImageDecision struct {
	Image  Image
	Origin ImageOrigin
	// Refs are the digest references a removal would name, one call each.
	Refs      []string
	Protected bool
	// Retired is true once the image's grace after retirement has passed.
	Retired  bool
	Kept     bool
	Eligible bool
	// WriteSeen asks the round to write the image's image-evidenced-seen record.
	WriteSeen bool
}

// ImageReport is the outcome of EvaluateImages.
type ImageReport struct {
	Decisions []ImageDecision
	// Blocked is set when allow_unpinned_* keeps every image.
	Blocked bool

	Recorded, Evidenced, Retired, Kept, Eligible, Untouched int
}

// EvaluateImages decides which images the round could remove (ADR-007, Image
// removal). An image with a tag, or without a digest reference, is never considered.
func EvaluateImages(in ImageInput) ImageReport {
	rep := ImageReport{Blocked: in.AllowUnpinned}
	lineages := buildLineages(in.Records)
	seen := firstSeen(in.Records)

	var evidenced []int
	for _, img := range in.Images {
		if img.HasTag() || len(img.DigestRefs()) == 0 {
			continue
		}
		d := ImageDecision{Image: img, Protected: in.Protected[img.ID]}
		if refs := lineages.recordedRefs(img); len(refs) > 0 {
			d.Origin, d.Refs = OriginRecorded, refs
			d.Retired = lineages.retiredSince(img.ID, in.Now, in.Grace)
			d.Kept = lineages.kept(img.ID, in.Keep)
		} else if in.EvidenceIDs[img.ID] {
			d.Origin, d.Refs = OriginEvidenced, img.DigestRefs()
			s, ok := seen[img.ID]
			// The first sighting is recorded only while nothing protects the image, so
			// its grace never starts while the image is current.
			d.WriteSeen = !ok && !d.Protected
			d.Retired = ok && !d.Protected && in.Now.Sub(s.Created) >= in.EvidencedGrace
			if !d.Protected {
				evidenced = append(evidenced, len(rep.Decisions))
			}
		} else {
			d.Origin = OriginUnknown
		}
		rep.Decisions = append(rep.Decisions, d)
	}
	keepNewestEvidenced(rep.Decisions, evidenced, in.Keep)
	rep.tally(in.AllowUnpinned)
	return rep
}

// firstSeen returns the earliest image-evidenced-seen record per image.
func firstSeen(records []Record) map[string]Record {
	seen := map[string]Record{}
	for _, r := range records {
		if r.Kind != KindImageEvidencedSeen {
			continue
		}
		if cur, ok := seen[r.ImageID]; !ok || r.Created.Before(cur.Created) {
			seen[r.ImageID] = r
		}
	}
	return seen
}

// tally sets every decision's Eligible and counts the report.
func (r *ImageReport) tally(blocked bool) {
	for i := range r.Decisions {
		d := &r.Decisions[i]
		switch d.Origin {
		case OriginRecorded:
			r.Recorded++
		case OriginEvidenced:
			r.Evidenced++
		case OriginUnknown:
			if !d.Protected {
				r.Untouched++
			}
			continue
		}
		if d.Retired {
			r.Retired++
		}
		if d.Retired && d.Kept {
			r.Kept++
		}
		d.Eligible = d.Retired && !d.Kept && !d.Protected && !blocked
		if d.Eligible {
			r.Eligible++
		}
	}
}

// keepNewestEvidenced marks the newest keep images, by the image's Created, of the
// evidenced-only group at idx.
func keepNewestEvidenced(ds []ImageDecision, idx []int, keep int) {
	sort.SliceStable(idx, func(a, b int) bool {
		return ds[idx[a]].Image.Created.After(ds[idx[b]].Image.Created)
	})
	for i, j := range idx {
		if i < keep {
			ds[j].Kept = true
		}
	}
}

// lineageHistory is the image records of one (config key, lineage), oldest first.
type lineageHistory []Record

type lineageSet map[string]lineageHistory

func buildLineages(records []Record) lineageSet {
	out := lineageSet{}
	for _, r := range records {
		if r.Kind != KindImageCurrent && r.Kind != KindLineageRemoved {
			continue
		}
		k := r.ConfigKey + "\x00" + r.Lineage
		out[k] = append(out[k], r)
	}
	for k := range out {
		h := out[k]
		sort.SliceStable(h, func(i, j int) bool { return newer(h[j], h[i]) })
	}
	return out
}

// lastNaming returns the index of the latest record in h naming imageID, or -1.
func (h lineageHistory) lastNaming(imageID string) int {
	for i := len(h) - 1; i >= 0; i-- {
		if h[i].Kind == KindImageCurrent && h[i].ImageID == imageID {
			return i
		}
	}
	return -1
}

// retiredNewestFirst returns the lineage's retired images, newest retirement first:
// every image it named except the one its latest record makes current.
func (h lineageHistory) retiredNewestFirst() []string {
	current := ""
	if n := len(h); n > 0 && h[n-1].Kind == KindImageCurrent {
		current = h[n-1].ImageID
	}
	var out []string
	for j := len(h) - 1; j >= 0; j-- {
		id := h[j].ImageID
		if h[j].Kind != KindImageCurrent || id == current || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
	}
	return out
}

// recordedRefs returns img's digest references that an image-current record names
// with img's content ID.
func (ls lineageSet) recordedRefs(img Image) []string {
	var refs []string
	for _, h := range ls {
		for _, r := range h {
			if r.Kind != KindImageCurrent || r.ImageID != img.ID {
				continue
			}
			for _, d := range img.DigestRefs() {
				if sameDigestRef(d, r.ImageRef) && !slices.Contains(refs, d) {
					refs = append(refs, d)
				}
			}
		}
	}
	sort.Strings(refs)
	return refs
}

// retiredSince reports whether every lineage that recorded imageID has retired it,
// each by a later record at least grace old.
func (ls lineageSet) retiredSince(imageID string, now time.Time, grace time.Duration) bool {
	named := false
	for _, h := range ls {
		i := h.lastNaming(imageID)
		if i < 0 {
			continue
		}
		named = true
		if i == len(h)-1 || now.Sub(h[i+1].Created) < grace {
			return false
		}
	}
	return named
}

// kept reports whether imageID is among the newest keep retired images of any lineage
// that recorded it, in grace or not, so a rollback to it needs no pull.
func (ls lineageSet) kept(imageID string, keep int) bool {
	for _, h := range ls {
		retired := h.retiredNewestFirst()
		if i := slices.Index(retired, imageID); i >= 0 && i < keep {
			return true
		}
	}
	return false
}

// HasTag reports whether img carries a tag, or a name that is neither a digest
// reference nor the daemon's placeholder for no name. Such an image is never removed.
// A name with both a tag and a digest counts as a tag: no pull creates one, and the
// containerd store treats it as a tag.
func (img Image) HasTag() bool {
	for _, names := range [][]string{img.RepoTags, img.RepoDigests} {
		for _, n := range names {
			if n == "<none>:<none>" || n == "<none>@<none>" {
				continue
			}
			if !isDigestRef(n) {
				return true
			}
		}
	}
	return false
}

// DigestRefs returns img's digest references from both fields, sorted.
func (img Image) DigestRefs() []string {
	var out []string
	for _, n := range slices.Concat(img.RepoDigests, img.RepoTags) {
		if isDigestRef(n) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// HasDigestRef reports whether img still carries the digest reference ref.
func (img Image) HasDigestRef(ref string) bool {
	return slices.ContainsFunc(img.DigestRefs(), func(d string) bool { return sameDigestRef(d, ref) })
}

// isDigestRef reports whether name is a repository and a digest, without a tag.
func isDigestRef(name string) bool {
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		return false
	}
	_, tagged := named.(reference.Tagged)
	_, digested := named.(reference.Digested)
	return digested && !tagged
}

// noSuchTag is the tag RemovalRef adds. Nothing ever creates it.
const noSuchTag = "garm-host-gc"

// RemovalRef is the form of the digest reference ref that ImageRemove is called with:
// the same repository and digest, with a tag that does not exist. The graph-driver
// store ignores the tag. The containerd store answers a plain "repo@digest" by removing
// every tag of that repository on the image, but with a tag it removes the digest
// reference only while the repository has no other tag, and else answers NotFound. So a
// tag created after the caller's last check survives the call.
func RemovalRef(ref string) (string, error) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", fmt.Errorf("parsing %q: %w", ref, err)
	}
	digested, ok := named.(reference.Digested)
	if !ok {
		return "", fmt.Errorf("%q is not a digest reference", ref)
	}
	tagged, err := reference.WithTag(reference.TrimNamed(named), noSuchTag)
	if err != nil {
		return "", fmt.Errorf("building the removal reference of %q: %w", ref, err)
	}
	out, err := reference.WithDigest(tagged, digested.Digest())
	if err != nil {
		return "", fmt.Errorf("building the removal reference of %q: %w", ref, err)
	}
	return reference.FamiliarString(out), nil
}

// sameDigestRef reports whether two references name the same repository and digest,
// whatever their spelling (a familiar name, a tag beside the digest).
func sameDigestRef(a, b string) bool {
	ca, okA := canonicalDigestRef(a)
	cb, okB := canonicalDigestRef(b)
	return okA && okB && ca == cb
}

func canonicalDigestRef(ref string) (string, bool) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", false
	}
	c, ok := named.(reference.Canonical)
	if !ok {
		return "", false
	}
	return reference.TrimNamed(named).String() + "@" + c.Digest().String(), true
}
