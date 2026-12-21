package docker

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/system"
)

// hostGCFakeState is the part of FakeClient that host GC (ADR-007) reads: the daemon's
// clock and system info, the image list and the build cache.
type hostGCFakeState struct {
	// ContainerdStore makes the image doubles answer like a daemon on the containerd
	// image store, the default of a fresh Engine 29, instead of the graph-driver one.
	ContainerdStore bool

	// InfoErr, when set, is returned by Info. InfoHook, when set, runs first without
	// the fake's lock; a non-nil result is returned, so a test can block on ctx to
	// model a slow daemon.
	InfoErr  error
	InfoHook func(ctx context.Context) error

	// ImageListErr, when set, is returned by ImageList, and ImageInspectErr by
	// ImageInspectWithRaw.
	ImageListErr    error
	ImageInspectErr error

	// ContainerListErr, when set, is returned by ContainerList. ContainerListHook, when
	// set, runs first without the fake's lock; a non-nil result is returned.
	ContainerListErr  error
	ContainerListHook func(options container.ListOptions) error

	// ImageIDs maps a ref to the content ID ImageInspectWithRaw and ImageList report,
	// so two refs can name one image. A ref without an entry gets fakeImageID(ref).
	ImageIDs map[string]string

	// ImageCreated is an image's Created time, by content ID.
	ImageCreated map[string]time.Time

	// BuildCacheBytes is what BuildCacheUsage reports. BuildCacheUnknown models an
	// API older than 1.42, and BuildCacheErr a failed call.
	BuildCacheBytes   int64
	BuildCacheUnknown bool
	BuildCacheErr     error

	// ImageRemoveErr, when set, is returned by ImageRemove. ImageRemoveHook, when
	// set, runs at the start of every ImageRemove with the reference, without the
	// fake's lock, so a test can land a change first.
	ImageRemoveErr  error
	ImageRemoveHook func(ref string)

	// RemovedImages records every reference ImageRemove removed, in order, and
	// ImageRemoveCalls every call with its options.
	RemovedImages    []string
	ImageRemoveCalls []ImageRemoveCall
}

// ImageRemoveCall is one recorded ImageRemove call.
type ImageRemoveCall struct {
	Ref     string
	Options image.RemoveOptions
}

// fakeRef is an image reference split into its parts. The digests of test refs need not
// be valid, so it does not use the reference package.
type fakeRef struct{ repo, tag, digest string }

func splitFakeRef(ref string) fakeRef {
	var r fakeRef
	r.repo, r.digest, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(r.repo, ":"); i > strings.LastIndex(r.repo, "/") {
		r.repo, r.tag = r.repo[:i], r.repo[i+1:]
	}
	return r
}

// listedAs is how the daemon names a present ref: a pull by tag and digest keeps only
// the digest.
func (r fakeRef) listedAs() string {
	if r.digest != "" {
		return r.repo + "@" + r.digest
	}
	return r.repo + ":" + r.tag
}

// minShortID is the length of the image IDs that docker prints.
const minShortID = 12

// findImage resolves ref, or a full or short image ID, to a present ref. Like the
// daemon, it ignores a tag beside a digest. Callers hold f.mu.
func (f *FakeClient) findImage(ref string) (string, bool) {
	if f.PresentImages[ref] {
		return ref, true
	}
	want := splitFakeRef(ref)
	for _, key := range f.presentRefs() {
		if f.imageID(key) == ref || (len(ref) >= minShortID && strings.HasPrefix(f.imageID(key), "sha256:"+ref)) || (want.digest != "" && splitFakeRef(key).listedAs() == want.listedAs()) {
			return key, true
		}
	}
	return "", false
}

// presentRefs returns the refs in PresentImages, sorted. Callers hold f.mu.
func (f *FakeClient) presentRefs() []string {
	var out []string
	for ref, present := range f.PresentImages {
		if present {
			out = append(out, ref)
		}
	}
	sort.Strings(out)
	return out
}

// refsOfImage returns the present refs with content ID id, sorted. Callers hold f.mu.
func (f *FakeClient) refsOfImage(id string) []string {
	return slices.DeleteFunc(f.presentRefs(), func(ref string) bool { return f.imageID(ref) != id })
}

// ImageRemove removes a digest reference without force, as measured on both image
// stores (fake_images_test.go). It refuses with Conflict while a container in
// any state uses the image and the call would remove its last reference, and reports
// Deleted only when no reference is left. The graph-driver store removes exactly the
// digest reference named. The containerd store removes every tag of that repository
// with it, unless ref also names a tag: then another tag of the repository makes it
// answer NotFound and remove nothing, and a container that only mounts the image does
// not count as using it. Removal by tag or by image ID is not modelled.
func (f *FakeClient) ImageRemove(_ context.Context, ref string, options image.RemoveOptions) ([]image.DeleteResponse, error) {
	if f.ImageRemoveHook != nil {
		f.ImageRemoveHook(ref)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ImageRemoveCalls = append(f.ImageRemoveCalls, ImageRemoveCall{Ref: ref, Options: options})
	if f.ImageRemoveErr != nil {
		return nil, f.ImageRemoveErr
	}
	want := splitFakeRef(ref)
	if want.digest == "" {
		return nil, fmt.Errorf("fake ImageRemove only models digest references, got %q", ref)
	}
	key, ok := f.findImage(ref)
	if !ok {
		return nil, notFoundf("No such image: %s", ref)
	}
	id := f.imageID(key)
	all := f.refsOfImage(id)
	remove, last := []string{key}, singleRepository(all)
	if f.ContainerdStore {
		remove = sameRepositoryRefs(want, all)
		last = len(remove) == len(all)
	}
	if len(remove) == 0 {
		return nil, notFoundf("No such image: %s", ref)
	}
	if last && !options.Force {
		for _, c := range f.containers {
			mounted := slices.Contains(c.mountedImages, id) && (!f.ContainerdStore || want.tag == "")
			if c.image == key || f.imageID(c.image) == id || mounted {
				return nil, conflictf("conflict: unable to delete %s (must be forced) - container %s is using its referenced image %s", ref, c.id, id)
			}
		}
	}
	var resp []image.DeleteResponse
	for _, r := range remove {
		delete(f.PresentImages, r)
		f.RemovedImages = append(f.RemovedImages, r)
		resp = append(resp, image.DeleteResponse{Untagged: splitFakeRef(r).listedAs()})
	}
	if len(remove) == len(all) {
		resp = append(resp, image.DeleteResponse{Deleted: id})
	}
	return resp, nil
}

// singleRepository is the graph-driver store's test for a last reference: every ref is
// of one repository, and at most one is a tag.
func singleRepository(refs []string) bool {
	tags := 0
	for _, r := range refs {
		s := splitFakeRef(r)
		if s.repo != splitFakeRef(refs[0]).repo {
			return false
		}
		if s.digest == "" {
			tags++
		}
	}
	return tags <= 1
}

// sameRepositoryRefs is what the containerd store removes for want: every ref of its
// repository, or, when want names a tag too, that tag and the digest references, and
// the digest references only while the repository has no other tag.
func sameRepositoryRefs(want fakeRef, refs []string) []string {
	var tagged, digests []string
	otherTag := false
	for _, r := range refs {
		s := splitFakeRef(r)
		switch {
		case s.repo != want.repo:
		case s.digest != "":
			digests = append(digests, r)
		case want.tag == "" || s.tag == want.tag:
			tagged = append(tagged, r)
		default:
			otherTag = true
		}
	}
	if otherTag {
		return tagged
	}
	return append(tagged, digests...)
}

// now is the daemon's clock. Callers hold f.mu.
func (f *FakeClient) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// imageID is the content ID reported for ref; on the containerd store that is the
// digest itself. Callers hold f.mu.
func (f *FakeClient) imageID(ref string) string {
	if id, ok := f.ImageIDs[ref]; ok {
		return id
	}
	if d := splitFakeRef(ref).digest; d != "" && f.ContainerdStore {
		return d
	}
	return fakeImageID(ref)
}

// Info reports SystemTime from Now, in the daemon's RFC3339Nano format.
func (f *FakeClient) Info(ctx context.Context) (system.Info, error) {
	if f.InfoHook != nil {
		if err := f.InfoHook(ctx); err != nil {
			return system.Info{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.InfoErr != nil {
		return system.Info{}, f.InfoErr
	}
	return system.Info{SystemTime: f.now().Format(time.RFC3339Nano)}, nil
}

// ImageList groups the present refs by content ID. The graph-driver store reports a
// digest reference in RepoDigests and a tag in RepoTags. The containerd store reports
// every ref in RepoTags, digest references included, and in RepoDigests only the last
// ref's repository with the image's digest, whether or not that reference exists.
func (f *FakeClient) ImageList(_ context.Context, _ image.ListOptions) ([]image.Summary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ImageListErr != nil {
		return nil, f.ImageListErr
	}
	var out []image.Summary
	for _, ref := range f.presentRefs() {
		id := f.imageID(ref)
		if slices.ContainsFunc(out, func(s image.Summary) bool { return s.ID == id }) {
			continue
		}
		digests, tags := f.repoFields(id)
		if f.ContainerdStore {
			digests = digests[len(digests)-1:]
		}
		out = append(out, image.Summary{ID: id, RepoDigests: digests, RepoTags: tags, Created: f.ImageCreated[id].Unix()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// repoFields returns the RepoDigests and RepoTags an inspect of image id reports. On
// the containerd store both are complete, unlike in its list. Callers hold f.mu.
func (f *FakeClient) repoFields(id string) (digests, tags []string) {
	digests, tags = []string{}, []string{}
	for _, ref := range f.refsOfImage(id) {
		s := splitFakeRef(ref)
		switch {
		case f.ContainerdStore:
			tags = append(tags, s.listedAs())
			if d := s.repo + "@" + id; !slices.Contains(digests, d) {
				digests = append(digests, d)
			}
		case s.digest != "":
			digests = append(digests, s.listedAs())
		default:
			tags = append(tags, s.listedAs())
		}
	}
	return digests, tags
}

// BuildCacheUsage reports BuildCacheBytes, or the configured failure.
func (f *FakeClient) BuildCacheUsage(_ context.Context) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.BuildCacheErr != nil {
		return 0, false, f.BuildCacheErr
	}
	if f.BuildCacheUnknown {
		return 0, false, nil
	}
	return f.BuildCacheBytes, true, nil
}
