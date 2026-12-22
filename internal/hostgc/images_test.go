package hostgc

import (
	"slices"
	"testing"
	"time"
)

const (
	repo  = "ghcr.io/example/runner"
	digA  = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digB  = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	digC  = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	digE  = "sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	digE2 = "sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
)

func img(id, digest string, created time.Time) Image {
	return Image{ID: id, RepoDigests: []string{repo + "@" + digest}, Created: created}
}

func current(id, digest string, age time.Duration) Record {
	return Record{Kind: KindImageCurrent, ControllerID: "c1", ConfigKey: "k", Lineage: LineageRunnerImage,
		ImageID: id, ImageRef: repo + ":v1@" + digest, Created: t0.Add(-age), Name: id}
}

func decisionOf(rep ImageReport, id string) ImageDecision {
	for _, d := range rep.Decisions {
		if d.Image.ID == id {
			return d
		}
	}
	return ImageDecision{}
}

func TestEvaluateImagesRecordedLineage(t *testing.T) {
	in := ImageInput{
		Images: []Image{img("id-a", digA, t0), img("id-b", digB, t0), img("id-c", digC, t0),
			{ID: "id-tagged", RepoTags: []string{repo + ":v1"}, RepoDigests: []string{repo + "@" + digA}}},
		// a -> b -> c: c is current; b retired 2 h ago, a retired 30 h ago.
		Records: []Record{current("id-a", digA, 40*time.Hour), current("id-b", digB, 30*time.Hour), current("id-c", digC, 2*time.Hour)},
		Now:     t0, Grace: 24 * time.Hour, EvidencedGrace: 7 * 24 * time.Hour, Keep: 0,
	}
	rep := EvaluateImages(in)
	if len(rep.Decisions) != 3 {
		t.Fatalf("a tagged image must never be considered, got %d decisions", len(rep.Decisions))
	}
	a, b, c := decisionOf(rep, "id-a"), decisionOf(rep, "id-b"), decisionOf(rep, "id-c")
	if a.Origin != OriginRecorded || !a.Eligible || len(a.Refs) != 1 || a.Refs[0] != repo+"@"+digA {
		t.Fatalf("retired past grace must be eligible by its digest ref: %+v", a)
	}
	if b.Eligible || c.Eligible {
		t.Fatal("an image retired within grace, or current, must stay")
	}

	in.Keep = 1
	if b := decisionOf(EvaluateImages(in), "id-b"); b.Eligible || !b.Kept {
		t.Fatal("keep_previous_images must keep the newest retired image")
	}
	in.Keep = 0
	in.Protected = map[string]bool{"id-a": true}
	if decisionOf(EvaluateImages(in), "id-a").Eligible {
		t.Fatal("a protected image must never be eligible")
	}
	in.Protected = nil
	in.AllowUnpinned = true
	rep = EvaluateImages(in)
	if !rep.Blocked || rep.Eligible != 0 {
		t.Fatal("allow_unpinned must keep every image")
	}
}

func TestEvaluateImagesLineageRemovedRetiresLast(t *testing.T) {
	removed := Record{Kind: KindLineageRemoved, ControllerID: "c1", ConfigKey: "k", Lineage: LineageRunnerImage, Created: t0.Add(-25 * time.Hour), Name: "r"}
	in := ImageInput{
		Images:  []Image{img("id-a", digA, t0)},
		Records: []Record{current("id-a", digA, 48*time.Hour), removed},
		Now:     t0, Grace: 24 * time.Hour,
	}
	if !decisionOf(EvaluateImages(in), "id-a").Eligible {
		t.Fatal("an image whose lineage was removed past grace must be eligible")
	}
	// The same image still current in another config's lineage stays.
	other := current("id-a", digA, time.Hour)
	other.ConfigKey = "k2"
	in.Records = append(in.Records, other)
	if decisionOf(EvaluateImages(in), "id-a").Eligible {
		t.Fatal("every lineage naming the image must have retired it")
	}
}

func TestEvaluateImagesEvidenced(t *testing.T) {
	seen := Record{Kind: KindImageEvidencedSeen, ControllerID: "c1", ImageID: "id-e", Created: t0.Add(-8 * 24 * time.Hour)}
	in := ImageInput{
		Images:      []Image{img("id-e", digE, t0.Add(-time.Hour)), img("id-e2", digE2, t0), img("id-u", digC, t0)},
		EvidenceIDs: map[string]bool{"id-e": true, "id-e2": true},
		Records:     []Record{seen},
		Now:         t0, Grace: 24 * time.Hour, EvidencedGrace: 7 * 24 * time.Hour, Keep: 0,
	}
	rep := EvaluateImages(in)
	e, e2, u := decisionOf(rep, "id-e"), decisionOf(rep, "id-e2"), decisionOf(rep, "id-u")
	if e.Origin != OriginEvidenced || !e.Eligible || e.WriteSeen {
		t.Fatalf("evidenced image seen 8 days ago must be eligible: %+v", e)
	}
	if !e2.WriteSeen || e2.Eligible {
		t.Fatalf("a first sighting must be recorded, not acted on: %+v", e2)
	}
	if u.Origin != OriginUnknown || rep.Untouched != 1 {
		t.Fatal("an image without provider evidence must stay untouched")
	}
	in.Protected = map[string]bool{"id-e2": true}
	if decisionOf(EvaluateImages(in), "id-e2").WriteSeen {
		t.Fatal("the first sighting must not be recorded while the image is protected")
	}
	in.Protected = nil
	in.Keep = 1
	in.Records = append(in.Records, Record{Kind: KindImageEvidencedSeen, ImageID: "id-e2", Created: t0.Add(-8 * 24 * time.Hour)})
	rep = EvaluateImages(in)
	if !decisionOf(rep, "id-e2").Kept || decisionOf(rep, "id-e2").Eligible || !decisionOf(rep, "id-e").Eligible {
		t.Fatal("keep must hold the newest evidenced image by Created")
	}
}

func TestSameDigestRefSpellings(t *testing.T) {
	if !sameDigestRef("ubuntu@"+digA, "docker.io/library/ubuntu:24.04@"+digA) {
		t.Fatal("familiar and canonical spellings must match")
	}
	if sameDigestRef("ubuntu@"+digA, "ubuntu@"+digB) || sameDigestRef("ubuntu:24.04", "ubuntu:24.04") {
		t.Fatal("different digests, or tags alone, must not match")
	}
}

func TestHasTagAndDigestRefs(t *testing.T) {
	const other = "registry.example.com/mirror/runner"
	for _, tt := range []struct {
		name          string
		digests, tags []string
		tagged        bool
		refs          []string
	}{
		{"graph driver, by digest", []string{repo + "@" + digA}, nil, false, []string{repo + "@" + digA}},
		{"containerd, by digest", []string{repo + "@" + digA}, []string{repo + "@" + digA}, false, []string{repo + "@" + digA}},
		{"containerd, two repositories", []string{other + "@" + digA}, []string{repo + "@" + digA, other + "@" + digA}, false, []string{repo + "@" + digA, other + "@" + digA}},
		{"only in RepoTags", nil, []string{repo + "@" + digA}, false, []string{repo + "@" + digA}},
		{"old API placeholders", []string{"<none>@<none>"}, []string{"<none>:<none>"}, false, nil},
		{"placeholder beside a digest", []string{repo + "@" + digA}, []string{"<none>:<none>"}, false, []string{repo + "@" + digA}},
		{"a tag", []string{repo + "@" + digA}, []string{repo + ":v1"}, true, []string{repo + "@" + digA}},
		{"containerd, tag and digest", []string{repo + "@" + digA}, []string{repo + ":v1", repo + "@" + digA}, true, []string{repo + "@" + digA}},
		{"a tag and digest in one name", []string{repo + "@" + digA}, []string{repo + ":v1@" + digA}, true, []string{repo + "@" + digA}},
		{"a registry port is not a tag", nil, []string{"localhost:5000/runner@" + digA}, false, []string{"localhost:5000/runner@" + digA}},
		{"a registry port with a tag", nil, []string{"localhost:5000/runner:v1"}, true, nil},
		{"a short digest", []string{repo + "@" + digA}, []string{repo + "@sha256:abc"}, true, []string{repo + "@" + digA}},
		{"an unreadable name", []string{repo + "@" + digA}, []string{"Not A Reference@" + digA}, true, []string{repo + "@" + digA}},
		{"an unreadable digest entry", []string{"%@" + digA}, nil, true, nil},
		{"an empty name", []string{repo + "@" + digA}, []string{""}, true, []string{repo + "@" + digA}},
		{"incomplete content, listed by ID", []string{digA}, []string{repo + "@" + digA}, true, []string{repo + "@" + digA}},
		{"nothing", nil, nil, false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			i := Image{ID: digA, RepoDigests: tt.digests, RepoTags: tt.tags}
			if got := i.HasTag(); got != tt.tagged {
				t.Errorf("HasTag = %v, want %v", got, tt.tagged)
			}
			if got := i.DigestRefs(); !slices.Equal(got, tt.refs) {
				t.Errorf("DigestRefs = %v, want %v", got, tt.refs)
			}
		})
	}
}

func TestEvaluateImagesOnTheContainerdStore(t *testing.T) {
	const other = "registry.example.com/mirror/runner"
	byDigest := func(d string) Image {
		return Image{ID: d, RepoDigests: []string{repo + "@" + d}, RepoTags: []string{repo + "@" + d}, Created: t0}
	}
	twoRepos := Image{ID: digB, RepoDigests: []string{other + "@" + digB}, RepoTags: []string{repo + "@" + digB, other + "@" + digB}}
	tagged := byDigest(digE)
	tagged.RepoTags = append(tagged.RepoTags, repo+":v1")
	rep := EvaluateImages(ImageInput{
		Images: []Image{byDigest(digA), twoRepos, byDigest(digC), tagged, byDigest(digE2)},
		Records: []Record{current(digE, digE, 60*time.Hour), current(digA, digA, 50*time.Hour),
			current(digB, digB, 40*time.Hour), current(digC, digC, 30*time.Hour)},
		Now: t0, Grace: 24 * time.Hour, EvidencedGrace: 7 * 24 * time.Hour,
	})
	if len(rep.Decisions) != 4 || rep.Recorded != 3 || rep.Untouched != 1 {
		t.Fatalf("decisions = %+v, want the three recorded and the unknown image, never the tagged one", rep)
	}
	if a := decisionOf(rep, digA); !a.Eligible || !slices.Equal(a.Refs, []string{repo + "@" + digA}) {
		t.Fatalf("a retired digest-pulled image must be eligible: %+v", a)
	}
	if b := decisionOf(rep, digB); !b.Eligible || !slices.Equal(b.Refs, []string{repo + "@" + digB}) {
		t.Fatalf("the provider's reference must be found in RepoTags: %+v", b)
	}
	if decisionOf(rep, digC).Eligible {
		t.Fatal("the current image must stay")
	}
}

func TestRemovalRef(t *testing.T) {
	for ref, want := range map[string]string{
		repo + "@" + digA:                  repo + ":" + noSuchTag + "@" + digA,
		"alpine@" + digA:                   "alpine:" + noSuchTag + "@" + digA,
		"localhost:5000/runner@" + digA:    "localhost:5000/runner:" + noSuchTag + "@" + digA,
		"docker.io/library/alpine@" + digA: "alpine:" + noSuchTag + "@" + digA,
	} {
		if got, err := RemovalRef(ref); err != nil || got != want {
			t.Errorf("RemovalRef(%s) = %q, %v, want %q", ref, got, err, want)
		}
	}
	for _, ref := range []string{"", repo, repo + ":v1", digA, "%@" + digA} {
		if got, err := RemovalRef(ref); err == nil {
			t.Errorf("RemovalRef(%q) = %q, want an error", ref, got)
		}
	}
}
