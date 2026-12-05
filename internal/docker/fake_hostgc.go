package docker

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/system"
)

// hostGCFakeState is the part of FakeClient that host GC (ADR-007) reads: the daemon's
// clock and system info, the image list and the build cache.
type hostGCFakeState struct {
	// InfoErr, when set, is returned by Info. InfoHook, when set, runs first without
	// the fake's lock; a non-nil result is returned, so a test can block on ctx to
	// model a slow daemon.
	InfoErr  error
	InfoHook func(ctx context.Context) error

	// ImageListErr, when set, is returned by ImageList.
	ImageListErr error

	// ContainerListErr, when set, is returned by ContainerList.
	ContainerListErr error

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
}

// now is the daemon's clock. Callers hold f.mu.
func (f *FakeClient) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// imageID is the content ID reported for ref. Callers hold f.mu.
func (f *FakeClient) imageID(ref string) string {
	if id, ok := f.ImageIDs[ref]; ok {
		return id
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

// ImageList groups the present refs by content ID. A ref with "@" is a digest
// reference, any other a tag, as the daemon reports RepoDigests and RepoTags.
func (f *FakeClient) ImageList(_ context.Context, _ image.ListOptions) ([]image.Summary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ImageListErr != nil {
		return nil, f.ImageListErr
	}
	byID := map[string]*image.Summary{}
	for ref, present := range f.PresentImages {
		if !present {
			continue
		}
		id := f.imageID(ref)
		s, ok := byID[id]
		if !ok {
			s = &image.Summary{ID: id, RepoDigests: []string{}, RepoTags: []string{}, Created: f.ImageCreated[id].Unix()}
			byID[id] = s
		}
		if strings.Contains(ref, "@") {
			s.RepoDigests = append(s.RepoDigests, ref)
		} else {
			s.RepoTags = append(s.RepoTags, ref)
		}
	}
	out := make([]image.Summary, 0, len(byID))
	for _, s := range byID {
		sort.Strings(s.RepoDigests)
		sort.Strings(s.RepoTags)
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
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
