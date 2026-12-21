package docker

import (
	"context"
	"slices"
	"testing"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
)

// These answers were measured on throwaway daemons: Engine 28.5.2, 29.0.0, 29.8.0 and
// 29.10.2 on the containerd store, and 29.10.2 on the graph-driver (overlay2) store.
// The removals name "repo@digest" or "repo:<a tag that does not exist>@digest".
const (
	fakeRepo   = "registry.example.com/a/runner"
	fakeOther  = "registry.example.com/b/runner"
	fakeDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	fakeConfig = "sha256:2222222222222222222222222222222222222222222222222222222222222222"

	byDigest      = fakeRepo + "@" + fakeDigest
	otherByDigest = fakeOther + "@" + fakeDigest
	withNoSuchTag = fakeRepo + ":no-such-tag@" + fakeDigest
	operatorTag   = fakeRepo + ":operator"
	otherTag      = fakeOther + ":operator"
)

// newFakeImage is a fake with one image under refs, on the given store.
func newFakeImage(containerdStore bool, refs ...string) (*FakeClient, string) {
	f := NewFakeClient()
	f.ContainerdStore = containerdStore
	id := fakeConfig
	if containerdStore {
		id = fakeDigest
	}
	f.ImageIDs = map[string]string{}
	for _, r := range refs {
		f.PresentImages[r] = true
		f.ImageIDs[r] = id
	}
	return f, id
}

func TestFakeImageListAndInspectPerStore(t *testing.T) {
	for _, tt := range []struct {
		name                                        string
		containerd                                  bool
		refs                                        []string
		listDigests, tags, inspectDigestsIfNotEqual []string
	}{
		{"graph driver, by digest", false, []string{byDigest}, []string{byDigest}, []string{}, nil},
		{"graph driver, two repositories", false, []string{byDigest, otherByDigest}, []string{byDigest, otherByDigest}, []string{}, nil},
		{"graph driver, a tag", false, []string{byDigest, operatorTag}, []string{byDigest}, []string{operatorTag}, nil},
		{"containerd, by digest", true, []string{byDigest}, []string{byDigest}, []string{byDigest}, nil},
		{"containerd, two repositories", true, []string{byDigest, otherByDigest}, []string{otherByDigest},
			[]string{byDigest, otherByDigest}, []string{byDigest, otherByDigest}},
		{"containerd, only a tag", true, []string{operatorTag}, []string{byDigest}, []string{operatorTag}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, id := newFakeImage(tt.containerd, tt.refs...)
			list, err := f.ImageList(context.Background(), image.ListOptions{})
			if err != nil || len(list) != 1 {
				t.Fatalf("list = %v, %v", list, err)
			}
			if !slices.Equal(list[0].RepoDigests, tt.listDigests) || !slices.Equal(list[0].RepoTags, tt.tags) {
				t.Errorf("list: digests %v tags %v", list[0].RepoDigests, list[0].RepoTags)
			}
			insp, _, err := f.ImageInspectWithRaw(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			want := tt.inspectDigestsIfNotEqual
			if want == nil {
				want = tt.listDigests
			}
			if insp.ID != id || !slices.Equal(insp.RepoDigests, want) || !slices.Equal(insp.RepoTags, tt.tags) {
				t.Errorf("inspect: %s digests %v tags %v", insp.ID, insp.RepoDigests, insp.RepoTags)
			}
		})
	}
}

func TestFakeImageRemovePerStore(t *testing.T) {
	for _, tt := range []struct {
		name   string
		refs   []string
		used   bool
		mounts string // the source of an image mount of a container
		remove string
		graph  []string // refs left on the graph-driver store, sorted
		ctd    []string // refs left on the containerd store, sorted
		errG   func(error) bool
		errC   func(error) bool
	}{
		{name: "the only reference", refs: []string{byDigest}, remove: byDigest},
		{name: "the only reference, with a tag that does not exist", refs: []string{byDigest}, remove: withNoSuchTag},
		{name: "a tag in the repository", refs: []string{byDigest, operatorTag}, remove: byDigest, graph: []string{operatorTag}},
		{name: "a tag in the repository, with a tag that does not exist", refs: []string{byDigest, operatorTag}, remove: withNoSuchTag,
			graph: []string{operatorTag}, ctd: []string{operatorTag, byDigest}, errC: cerrdefs.IsNotFound},
		{name: "a tag in another repository", refs: []string{byDigest, otherTag}, remove: withNoSuchTag, graph: []string{otherTag}, ctd: []string{otherTag}},
		{name: "a second repository, used", refs: []string{byDigest, otherByDigest}, used: true, remove: withNoSuchTag,
			graph: []string{otherByDigest}, ctd: []string{otherByDigest}},
		{name: "the last reference, used", refs: []string{byDigest}, used: true, remove: withNoSuchTag,
			graph: []string{byDigest}, ctd: []string{byDigest}, errG: cerrdefs.IsConflict, errC: cerrdefs.IsConflict},
		{name: "the last reference, mounted", refs: []string{byDigest}, mounts: byDigest, remove: byDigest,
			graph: []string{byDigest}, ctd: []string{byDigest}, errG: cerrdefs.IsConflict, errC: cerrdefs.IsConflict},
		{name: "the last reference, mounted, with a tag that does not exist", refs: []string{byDigest}, mounts: byDigest, remove: withNoSuchTag,
			graph: []string{byDigest}, errG: cerrdefs.IsConflict},
		{name: "a second repository, mounted", refs: []string{byDigest, otherByDigest}, mounts: otherByDigest, remove: byDigest,
			graph: []string{otherByDigest}, ctd: []string{otherByDigest}},
		{name: "not present", refs: []string{otherByDigest}, remove: byDigest,
			graph: []string{otherByDigest}, ctd: []string{otherByDigest}, errG: cerrdefs.IsNotFound, errC: cerrdefs.IsNotFound},
	} {
		for _, containerd := range []bool{false, true} {
			left, wantErr, store := tt.graph, tt.errG, "graph driver"
			if containerd {
				left, wantErr, store = tt.ctd, tt.errC, "containerd"
			}
			t.Run(tt.name+", "+store, func(t *testing.T) {
				ctx := context.Background()
				f, id := newFakeImage(containerd, tt.refs...)
				if tt.used {
					if _, err := f.ContainerCreate(ctx, &container.Config{Image: tt.refs[len(tt.refs)-1]}, &container.HostConfig{}, nil, nil, "user"); err != nil {
						t.Fatal(err)
					}
				}
				if tt.mounts != "" {
					hc := &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeImage, Source: tt.mounts, Target: "/x"}}}
					if _, err := f.ContainerCreate(ctx, &container.Config{Image: "registry.example.com/other:v1"}, hc, nil, nil, "mounter"); err != nil {
						t.Fatal(err)
					}
				}
				resp, err := f.ImageRemove(ctx, tt.remove, image.RemoveOptions{PruneChildren: true})
				if (wantErr == nil) != (err == nil) || (wantErr != nil && !wantErr(err)) {
					t.Fatalf("err = %v", err)
				}
				if got := f.refsOfImage(id); !slices.Equal(got, left) {
					t.Errorf("left %v, want %v", got, left)
				}
				deleted := slices.ContainsFunc(resp, func(r image.DeleteResponse) bool { return r.Deleted == id })
				if want := err == nil && len(left) == 0; deleted != want {
					t.Errorf("Deleted reported = %v, want %v", deleted, want)
				}
			})
		}
	}
}
