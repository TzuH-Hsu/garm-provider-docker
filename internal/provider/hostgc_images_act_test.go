package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

const (
	oldRunnerRef = "ghcr.io/example/runner@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	newRunnerRef = "ghcr.io/example/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	oldRunnerID  = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	newRunnerID  = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// onBothStores runs fn once per image store. The containerd store lists a digest-only
// pull in RepoTags too, and removes by digest reference differently.
func onBothStores(t *testing.T, fn func(t *testing.T, containerdStore bool)) {
	t.Helper()
	for name, containerdStore := range map[string]bool{"graph driver": false, "containerd": true} {
		t.Run(name, func(t *testing.T) { fn(t, containerdStore) })
	}
}

// presentImage makes ref a local image with the test OS label. id is its content ID on
// the graph-driver store; on the containerd store the digest in ref is.
func presentImage(fake *docker.FakeClient, ref, id string) {
	fake.PresentImages[ref] = true
	if !fake.ContainerdStore {
		fake.ImageIDs[ref] = id
	}
	fake.ImageLabels[ref] = map[string]string{spec.LabelOSRelease: "ubuntu-24.04"}
}

// tagImage gives the present image of ref the tag.
func tagImage(t *testing.T, fake *docker.FakeClient, tag, ref string) {
	t.Helper()
	insp, _, err := fake.ImageInspectWithRaw(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	fake.PresentImages[tag] = true
	fake.ImageIDs[tag] = insp.ID
}

// retireOldRunner records oldRunnerRef as the runner image, then newRunnerRef, so the
// old image is retired from now on. keep_previous_images is 0, so nothing keeps it.
func retireOldRunner(t *testing.T, containerdStore bool) (*Provider, *docker.FakeClient, *testClock, *wipeAnswers) {
	t.Helper()
	p, fake, clk, w := newActProvider(t)
	fake.ContainerdStore = containerdStore
	if fake.ImageIDs == nil {
		fake.ImageIDs = map[string]string{}
	}
	p.cfg.HostGC.KeepPreviousImages = 0
	presentImage(fake, oldRunnerRef, oldRunnerID)
	presentImage(fake, newRunnerRef, newRunnerID)
	p.cfg.RunnerImage = oldRunnerRef
	publishNow(t, p, clk)
	clk.advance(hostgc.Interval)
	p.cfg.RunnerImage = newRunnerRef
	publishNow(t, p, clk)
	return p, fake, clk, w
}

func TestHostGCActRemovesARetiredRecordedImageAfterItsGrace(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)

		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_eligible": "0", "images_removed": "0"})
		if !fake.PresentImages[oldRunnerRef] {
			t.Fatal("an image inside its grace must stay")
		}

		clk.advance(p.cfg.HostGC.ImageGrace())
		s = runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "1", "reclaim": reclaimTried})
		if !slices.Equal(fake.RemovedImages, []string{oldRunnerRef}) {
			t.Fatalf("removed = %v, want only the retired image", fake.RemovedImages)
		}
		call := fake.ImageRemoveCalls[0]
		if call.Options.Force || !call.Options.PruneChildren {
			t.Fatalf("remove options = %+v, want never forced, children pruned", call.Options)
		}
		if !fake.PresentImages[newRunnerRef] {
			t.Fatal("the current image must stay")
		}
	})
}

func TestHostGCActKeepsTheNewestRetiredImage(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		p.cfg.HostGC.KeepPreviousImages = 1
		clk.advance(p.cfg.HostGC.ImageGrace())
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_kept": "1", "images_removed": "0"})
		if len(fake.ImageRemoveCalls) != 0 {
			t.Fatal("a kept image must not be removed")
		}
	})
}

func TestHostGCActKeepsAnImageRolledBackToWithinTheGrace(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		clk.advance(p.cfg.HostGC.ImageGrace() / 2)
		p.cfg.RunnerImage = oldRunnerRef
		publishNow(t, p, clk)
		clk.advance(p.cfg.HostGC.ImageGrace())
		s := runRound(t, p, fake, clk)
		if !fake.PresentImages[oldRunnerRef] || slices.Contains(fake.RemovedImages, oldRunnerRef) {
			t.Fatalf("a rolled-back image must stay (summary %v)", s)
		}
	})
}

func TestHostGCActNeverRemovesAnImageOfUnknownOrigin(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		const other = "docker.io/library/docker@sha256:3333333333333333333333333333333333333333333333333333333333333333"
		presentImage(fake, other, "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc")
		clk.advance(p.cfg.HostGC.ImageGrace())
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_untouched": "1", "images_removed": "1"})
		if !fake.PresentImages[other] || slices.Contains(fake.RemovedImages, other) {
			t.Fatal("an untagged digest-pulled image without provider evidence must stay")
		}
	})
}

func TestHostGCActNeverRemovesATaggedImage(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		const tag = "ghcr.io/example/runner:pinned-by-hand"
		tagImage(t, fake, tag, oldRunnerRef)
		clk.advance(p.cfg.HostGC.ImageGrace())
		runRound(t, p, fake, clk)
		if len(fake.ImageRemoveCalls) != 0 {
			t.Fatal("an image with a tag must never be removed")
		}
	})
}

func TestHostGCActSkipsAnImageTaggedSinceTheListing(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, w := retireOldRunner(t, containerdStore)
		clk.advance(p.cfg.HostGC.ImageGrace())
		// The probe runs after the listing and before the removal.
		const tag = "ghcr.io/example/runner:late-tag"
		w.onProbe = func() { tagImage(t, fake, tag, oldRunnerRef) }
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "0"})
		if len(fake.ImageRemoveCalls) != 0 {
			t.Fatal("an image tagged since the listing must not be removed")
		}
	})
}

func TestHostGCActRemovesNoImageWhileUnpinnedIsAllowed(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		p.cfg.AllowUnpinnedRunnerImage = true
		clk.advance(p.cfg.HostGC.ImageGrace())
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_blocked": "allow_unpinned", "images_removed": "0"})
		if len(fake.ImageRemoveCalls) != 0 {
			t.Fatal("allow_unpinned_* must keep every image")
		}
	})
}

func TestHostGCActCountsAnImageTheDaemonRefuses(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		// An exited runner from the old image still awaits its teardown.
		if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: oldRunnerRef}, &container.HostConfig{}, nil, nil, "exited-runner"); err != nil {
			t.Fatal(err)
		}
		clk.advance(p.cfg.HostGC.ImageGrace())
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_removed": "0", "remove_refused": "1"})
		if !fake.PresentImages[oldRunnerRef] {
			t.Fatal("the daemon's refusal must leave the image")
		}
	})
}

func TestImageRemovalNeedsAKnownProtectionSet(t *testing.T) {
	for status, want := range map[string]string{
		hostgc.ProtectionOK:          "",
		hostgc.ProtectionStale:       "",
		hostgc.ProtectionIncomplete:  "protection_incomplete",
		hostgc.ProtectionUnpublished: "protection_unpublished",
		"unknown":                    "protection_unknown",
	} {
		if got := imageRemovalBlock(hostgc.ProtectionSet{Status: status}); got != want {
			t.Errorf("imageRemovalBlock(%s) = %q, want %q", status, got, want)
		}
	}
}

func TestHostGCActRemovesImagesFirstUnderPressure(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, w := retireOldRunner(t, containerdStore)
		w.avail = availHard
		supersede(t, p, fake, "garm-toolcache-old")
		runRound(t, p, fake, clk)
		clk.advance(p.cfg.HostGC.ImageGrace())
		var order []string
		fake.ImageRemoveHook = func(string) { order = append(order, "image") }
		w.onWipe = func(string) { order = append(order, "wipe") }
		s := runRound(t, p, fake, clk)
		if s["pressure"] != "hard" || len(order) < 2 || order[0] != "image" || !strings.Contains(strings.Join(order, ","), "wipe") {
			t.Fatalf("order under pressure = %v (summary %v), want images first", order, s)
		}
	})
}

// digestOf is the digest in a reference.
func digestOf(ref string) string { return ref[strings.Index(ref, "@")+1:] }

// A removal by digest on the containerd store drops the tags of that repository too, so
// a tag that lands between two removals must be seen before the second.
func TestHostGCActSeesATagThatLandsBetweenTwoRemovals(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		clk.advance(hostgc.Interval)
		const third = "ghcr.io/example/runner@sha256:4444444444444444444444444444444444444444444444444444444444444444"
		presentImage(fake, third, "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd")
		p.cfg.RunnerImage = third
		publishNow(t, p, clk)
		clk.advance(p.cfg.HostGC.ImageGrace())
		// While the round removes one retired image, an operator tags the other.
		const tag = "ghcr.io/example/runner:operator"
		tagged := false
		fake.ImageRemoveHook = func(ref string) {
			for _, other := range []string{oldRunnerRef, newRunnerRef} {
				if !tagged && digestOf(other) != digestOf(ref) {
					tagged = true
					tagImage(t, fake, tag, other)
				}
			}
		}
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_eligible": "2", "images_removed": "1"})
		if !fake.PresentImages[tag] || len(fake.ImageRemoveCalls) != 1 {
			t.Fatalf("the operator's tag must stay and its image get no removal call (calls %v)", fake.ImageRemoveCalls)
		}
	})
}

// A tag that lands after the last check, while the call is on its way, must survive the
// call itself, and the image must not count as removed.
func TestHostGCActKeepsATagThatLandsDuringTheRemovalCall(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		for _, tag := range []string{"ghcr.io/example/runner:operator", "ghcr.io/example/copy:operator"} {
			p, fake, clk, _ := retireOldRunner(t, containerdStore)
			clk.advance(p.cfg.HostGC.ImageGrace())
			fake.ImageRemoveHook = func(string) { tagImage(t, fake, tag, oldRunnerRef) }
			s := runRound(t, p, fake, clk)
			wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "0"})
			if len(fake.ImageRemoveCalls) != 1 || !fake.PresentImages[tag] {
				t.Fatalf("%s must survive the removal call (calls %v)", tag, fake.ImageRemoveCalls)
			}
		}
	})
}

// An operator pulled the same content by digest from another repository. Only the
// provider's own reference goes, and the image is still there, so none is counted. The
// containerd store's list names only the operator's repository in RepoDigests.
func TestHostGCActRemovesOnlyItsOwnDigestReference(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		operators := "registry.example.com/mirror/runner@" + digestOf(oldRunnerRef)
		presentImage(fake, operators, oldRunnerID)
		clk.advance(p.cfg.HostGC.ImageGrace())
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_recorded": "2", "images_eligible": "1", "images_removed": "0"})
		if !slices.Equal(fake.RemovedImages, []string{oldRunnerRef}) || !fake.PresentImages[operators] {
			t.Fatalf("removed = %v, want only the provider's reference", fake.RemovedImages)
		}
	})
}

// The daemon lets a reference go while another remains, whatever containers use the
// image, but refuses the last one.
func TestHostGCActKeepsTheLastReferenceOfAUsedImage(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		second := "registry.example.com/mirror/runner@" + digestOf(oldRunnerRef)
		presentImage(fake, second, oldRunnerID)
		clk.advance(hostgc.Interval)
		p.cfg.RunnerImage = second
		publishNow(t, p, clk)
		clk.advance(hostgc.Interval)
		p.cfg.RunnerImage = newRunnerRef
		publishNow(t, p, clk)
		if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: second}, &container.HostConfig{}, nil, nil, "exited-runner"); err != nil {
			t.Fatal(err)
		}
		clk.advance(p.cfg.HostGC.ImageGrace())
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "0", "remove_refused": "1"})
		if !fake.PresentImages[second] {
			t.Fatal("the last reference of a used image must stay")
		}
	})
}

// mountImage creates a container of another image that mounts source, and starts it when
// running is set.
func mountImage(t *testing.T, fake *docker.FakeClient, source string, running bool) {
	t.Helper()
	hc := &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeImage, Source: source, Target: "/x"}}}
	if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: "registry.example.com/tool:v1"}, hc, nil, nil, "operator-mounter"); err != nil {
		t.Fatal(err)
	}
	if !running {
		return
	}
	if err := fake.ContainerStart(context.Background(), "operator-mounter", container.StartOptions{}); err != nil {
		t.Fatal(err)
	}
}

// A container that only mounts the image keeps it, whatever name the mount uses and
// whatever became of that name since: the daemon knows the image, its API shows the name.
func TestHostGCActKeepsAnImageAContainerMounts(t *testing.T) {
	const tag = "registry.example.com/x:keep"
	for name, tt := range map[string]struct {
		source func(id string) string
		after  func(t *testing.T, fake *docker.FakeClient)
	}{
		"by digest":   {source: func(string) string { return oldRunnerRef }},
		"by full ID":  {source: func(id string) string { return id }},
		"by short ID": {source: func(id string) string { return strings.TrimPrefix(id, "sha256:")[:12] }},
		"by a tag that moved": {source: func(string) string { return tag },
			after: func(t *testing.T, fake *docker.FakeClient) { tagImage(t, fake, tag, newRunnerRef) }},
		"by a tag that is gone": {source: func(string) string { return tag },
			after: func(_ *testing.T, fake *docker.FakeClient) { delete(fake.PresentImages, tag) }},
	} {
		for _, running := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, running %t", name, running), func(t *testing.T) {
				onBothStores(t, func(t *testing.T, containerdStore bool) {
					p, fake, clk, _ := retireOldRunner(t, containerdStore)
					insp, _, err := fake.ImageInspectWithRaw(context.Background(), oldRunnerRef)
					if err != nil {
						t.Fatal(err)
					}
					source := tt.source(insp.ID)
					if source == tag {
						tagImage(t, fake, tag, oldRunnerRef)
					}
					mountImage(t, fake, source, running)
					if tt.after != nil {
						tt.after(t, fake)
					}
					clk.advance(p.cfg.HostGC.ImageGrace())
					s := runRound(t, p, fake, clk)
					wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "0", "remove_refused": "1"})
					if !fake.PresentImages[oldRunnerRef] {
						t.Fatal("a mounted image must stay")
					}
				})
			})
		}
	}
}

// Volumes and binds are no image mounts: the removal keeps the form that spares a tag
// which lands during the call.
func TestHostGCActKeepsATagDuringTheRemovalWhileVolumesAreMounted(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		hc := &container.HostConfig{Mounts: []mount.Mount{
			{Type: mount.TypeVolume, Source: "operator-data", Target: "/data"},
			{Type: mount.TypeBind, Source: "/srv/data", Target: "/srv"},
		}}
		if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: "registry.example.com/tool:v1"}, hc, nil, nil, "operator-db"); err != nil {
			t.Fatal(err)
		}
		clk.advance(p.cfg.HostGC.ImageGrace())
		const tag = "ghcr.io/example/runner:operator"
		fake.ImageRemoveHook = func(string) { tagImage(t, fake, tag, oldRunnerRef) }
		runRound(t, p, fake, clk)
		want, err := hostgc.RemovalRef(oldRunnerRef)
		if err != nil {
			t.Fatal(err)
		}
		if len(fake.ImageRemoveCalls) != 1 || fake.ImageRemoveCalls[0].Ref != want || !fake.PresentImages[tag] {
			t.Fatalf("calls %v, want one for %s, and the tag kept: %t", fake.ImageRemoveCalls, want, fake.PresentImages[tag])
		}
	})
}

// A round makes at most two removal calls. A refused call counts; an image that a check
// keeps before any call does not. The order is random, so the checks fail by turn.
func TestHostGCActCapsTheRemovalCalls(t *testing.T) {
	for name, tt := range map[string]struct {
		used             bool // an exited container uses every retired image
		removed, refused string
	}{
		"removed": {removed: "2", refused: "0"},
		"refused": {used: true, removed: "0", refused: "2"},
	} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, containerdStore bool) {
				p, fake, clk, _ := newActProvider(t)
				fake.ContainerdStore = containerdStore
				fake.ImageIDs = map[string]string{}
				p.cfg.HostGC.KeepPreviousImages = 0
				for _, c := range "123456" { // the last one stays current
					hex := strings.Repeat(string(c), 64)
					p.cfg.RunnerImage = "ghcr.io/example/runner@sha256:" + hex
					presentImage(fake, p.cfg.RunnerImage, "sha256:"+strings.Repeat("a", 63)+string(c))
					publishNow(t, p, clk)
					clk.advance(hostgc.Interval)
					if !tt.used {
						continue
					}
					if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: p.cfg.RunnerImage}, &container.HostConfig{}, nil, nil, "exited-"+string(c)); err != nil {
						t.Fatal(err)
					}
				}
				clk.advance(p.cfg.HostGC.ImageGrace())
				unchecked := 2
				fake.ContainerListHook = func(o container.ListOptions) error {
					if o.Filters.Len() == 0 && unchecked > 0 {
						unchecked--
						return errors.New("daemon busy")
					}
					return nil
				}
				s := runRound(t, p, fake, clk)
				wantSummary(t, s, map[string]string{"images_eligible": "5", "images_removed": tt.removed, "remove_refused": tt.refused})
				if unchecked != 0 || len(fake.ImageRemoveCalls) != 2 {
					t.Fatalf("%d calls after %d failed checks, want 2 after 2", len(fake.ImageRemoveCalls), 2-unchecked)
				}
			})
		})
	}
}

func TestHostGCActRemovesAnImageWhileAnotherIsMounted(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		const tag = "registry.example.com/x:keep"
		tagImage(t, fake, tag, newRunnerRef)
		mountImage(t, fake, tag, true)
		clk.advance(p.cfg.HostGC.ImageGrace())
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "1", "remove_refused": "0"})
		if !slices.Equal(fake.RemovedImages, []string{oldRunnerRef}) {
			t.Fatalf("removed = %v, want only the retired image", fake.RemovedImages)
		}
	})
}

// While an image is mounted the removal names the plain digest reference, which takes a
// tag of the same repository with it, so a tag that lands during the list must be seen.
func TestHostGCActSeesATagThatLandsWhileItListsTheMounts(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		for _, mounted := range []bool{false, true} {
			p, fake, clk, _ := retireOldRunner(t, containerdStore)
			if mounted {
				mountImage(t, fake, newRunnerRef, true)
			}
			clk.advance(p.cfg.HostGC.ImageGrace())
			const tag = "ghcr.io/example/runner:operator"
			fake.ContainerListHook = func(o container.ListOptions) error {
				if o.Filters.Len() == 0 {
					tagImage(t, fake, tag, oldRunnerRef)
				}
				return nil
			}
			s := runRound(t, p, fake, clk)
			wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "0"})
			if !fake.PresentImages[tag] {
				t.Fatalf("the tag must survive (an image mounted: %t, calls %v)", mounted, fake.ImageRemoveCalls)
			}
		}
	})
}

func TestHostGCActRemovesNoImageWhenTheMountsAreUnknown(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		clk.advance(p.cfg.HostGC.ImageGrace())
		fake.ContainerListHook = func(o container.ListOptions) error {
			if o.All && o.Filters.Len() == 0 {
				return errors.New("daemon busy")
			}
			return nil
		}
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "0"})
		if len(fake.ImageRemoveCalls) != 0 {
			t.Fatal("no image may be removed while the image mounts are unknown")
		}
	})
}

func TestHostGCActRemovesNoImageItCannotReadAgain(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, w := retireOldRunner(t, containerdStore)
		clk.advance(p.cfg.HostGC.ImageGrace())
		w.onProbe = func() { fake.ImageInspectErr = errors.New("daemon busy") }
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "0"})
		if len(fake.ImageRemoveCalls) != 0 {
			t.Fatal("an image that cannot be inspected again must not be removed")
		}
	})
}

// Log mode takes the same decisions, so an operator can see them before choosing act.
func TestHostGCLogModeReportsTheEligibleImage(t *testing.T) {
	onBothStores(t, func(t *testing.T, containerdStore bool) {
		p, fake, clk, _ := retireOldRunner(t, containerdStore)
		p.cfg.HostGC.Mode = config.HostGCModeLog
		clk.advance(p.cfg.HostGC.ImageGrace())
		s := runRound(t, p, fake, clk)
		wantSummary(t, s, map[string]string{"images_recorded": "2", "images_retired": "1", "images_eligible": "1", "images_removed": "0"})
		if len(fake.ImageRemoveCalls) != 0 {
			t.Fatal("log mode must remove nothing")
		}
	})
}
