package provider

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"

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

// presentImage makes ref a local image with content ID id and the test OS label.
func presentImage(fake *docker.FakeClient, ref, id string) {
	fake.PresentImages[ref] = true
	fake.ImageIDs[ref] = id
	fake.ImageLabels[ref] = map[string]string{spec.LabelOSRelease: "ubuntu-24.04"}
}

// retireOldRunner records oldRunnerRef as the runner image, then newRunnerRef, so the
// old image is retired from now on. keep_previous_images is 0, so nothing keeps it.
func retireOldRunner(t *testing.T) (*Provider, *docker.FakeClient, *testClock, *wipeAnswers) {
	t.Helper()
	p, fake, clk, w := newActProvider(t)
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
	p, fake, clk, _ := retireOldRunner(t)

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
}

func TestHostGCActKeepsTheNewestRetiredImage(t *testing.T) {
	p, fake, clk, _ := retireOldRunner(t)
	p.cfg.HostGC.KeepPreviousImages = 1
	clk.advance(p.cfg.HostGC.ImageGrace())
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"images_kept": "1", "images_removed": "0"})
	if len(fake.ImageRemoveCalls) != 0 {
		t.Fatal("a kept image must not be removed")
	}
}

func TestHostGCActKeepsAnImageRolledBackToWithinTheGrace(t *testing.T) {
	p, fake, clk, _ := retireOldRunner(t)
	clk.advance(p.cfg.HostGC.ImageGrace() / 2)
	p.cfg.RunnerImage = oldRunnerRef
	publishNow(t, p, clk)
	clk.advance(p.cfg.HostGC.ImageGrace())
	s := runRound(t, p, fake, clk)
	if !fake.PresentImages[oldRunnerRef] || slices.Contains(fake.RemovedImages, oldRunnerRef) {
		t.Fatalf("a rolled-back image must stay (summary %v)", s)
	}
}

func TestHostGCActNeverRemovesAnImageOfUnknownOrigin(t *testing.T) {
	p, fake, clk, _ := retireOldRunner(t)
	const other = "docker.io/library/docker@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	presentImage(fake, other, "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc")
	clk.advance(p.cfg.HostGC.ImageGrace())
	s := runRound(t, p, fake, clk)
	// The provider's earlier test runner image is of unknown origin too.
	wantSummary(t, s, map[string]string{"images_untouched": "2", "images_removed": "1"})
	if !fake.PresentImages[other] || slices.Contains(fake.RemovedImages, other) {
		t.Fatal("an untagged digest-pulled image without provider evidence must stay")
	}
}

func TestHostGCActNeverRemovesATaggedImage(t *testing.T) {
	p, fake, clk, _ := retireOldRunner(t)
	const tag = "ghcr.io/example/runner:pinned-by-hand"
	presentImage(fake, tag, oldRunnerID)
	clk.advance(p.cfg.HostGC.ImageGrace())
	runRound(t, p, fake, clk)
	if len(fake.ImageRemoveCalls) != 0 {
		t.Fatal("an image with a tag must never be removed")
	}
}

func TestHostGCActSkipsAnImageTaggedSinceTheListing(t *testing.T) {
	p, fake, clk, w := retireOldRunner(t)
	clk.advance(p.cfg.HostGC.ImageGrace())
	// The probe runs after the listing and before the removal.
	const tag = "ghcr.io/example/runner:late-tag"
	w.onProbe = func() {
		fake.PresentImages[tag] = true
		fake.ImageIDs[tag] = oldRunnerID
	}
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"images_eligible": "1", "images_removed": "0"})
	if len(fake.ImageRemoveCalls) != 0 {
		t.Fatal("an image tagged since the listing must not be removed")
	}
}

func TestHostGCActRemovesNoImageWhileUnpinnedIsAllowed(t *testing.T) {
	p, fake, clk, _ := retireOldRunner(t)
	p.cfg.AllowUnpinnedRunnerImage = true
	clk.advance(p.cfg.HostGC.ImageGrace())
	s := runRound(t, p, fake, clk)
	wantSummary(t, s, map[string]string{"images_blocked": "allow_unpinned", "images_removed": "0"})
	if len(fake.ImageRemoveCalls) != 0 {
		t.Fatal("allow_unpinned_* must keep every image")
	}
}

func TestHostGCActCountsAnImageTheDaemonRefuses(t *testing.T) {
	p, fake, clk, _ := retireOldRunner(t)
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
	p, fake, clk, w := retireOldRunner(t)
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
}
