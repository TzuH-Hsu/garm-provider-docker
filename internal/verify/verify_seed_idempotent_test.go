//go:build dockerverify

// Cache ensure, seed, mount and GC coordination against a real daemon.
//
//   - A cache-enabled allocation reuses its warm caches, and a valid warm cache is
//     not deleted by the post-create revalidation. Failing closed on a transient
//     inspect error is unit-tested, because the CLI binary cannot inject one.
//
//   - The externals volume is fully seeded before the runner starts: the running
//     runner executes a Node binary through the read-only externals mount, which a
//     half-populated tree would fail. The flocked seed is idempotent: a second
//     allocation with the same digest does not re-copy, so the .garm-seeded
//     marker's mtime is unchanged and exactly one externals volume exists.
//
//   - The diagnostics prune helper does not wedge the deterministic diag volume
//     name: after a GC pass the diag volume still carries its identity labels, and
//     the next allocation for the repo gets a cache hit. The race with a volume
//     auto-created during the helper's create is unit-tested, because it cannot be
//     injected deterministically through the binary.
//
// Each run uses a unique controller ID and repo URL, cleans up by label plus
// explicit removal of its own cache volumes, and compares a before/after volume
// snapshot, so it never touches foreign volumes or containers.
//
// Run with: go test -tags dockerverify -v -run TestVerifySeedBeforeStart ./internal/verify/
package verify

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

func TestVerifySeedBeforeStartIdempotentDiagNoWedge(t *testing.T) {
	root := repoRoot(t)
	controllerID := randControllerID(t)
	token := randHex(t)
	repoURL := "https://github.com/garm-seed-verify/repo-" + token
	repoKey := spec.RepoKey(repoURL)

	canaries := ensureForeignCanaries(t)
	assertForeignPresent(t, canaries[0])
	assertForeignPresent(t, canaries[1])
	volsBefore := volumeSet(t)

	nobleTag := "garm-seed-noble:" + token
	buildNobleRunnerImage(t, root, nobleTag)
	image := "garm-seed-runner:" + token
	buildSleepVariant(t, nobleTag, image, "")

	bin := filepath.Join(t.TempDir(), "garm-provider-docker")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build provider: %v\n%s", err, out)
	}

	cfg := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, cfg, fmt.Sprintf(`docker_host = "unix:///var/run/docker.sock"
runner_image = %q
allow_unpinned_runner_image = true

[cache]
enabled = true
generation = "1"
pnpm_major = "9"
toolcache_path = "/opt/hostedtoolcache"
pnpm_store_path = "/opt/pnpm-store"
diagnostic_log_retention_days = 7
stale_cache_eviction_days = 30

# Run the housekeeping inside the call, where this test looks for its effects.
[host_gc]
mode = "off"
`, image))

	srv := newMetadataServer(t)
	defer srv.Close()
	caBundle := caBundlePEM(t, srv)

	digest := imageDigestHex(t, image)
	extVol := spec.ExternalsVolumeName(digest)
	diagVol := spec.DiagVolumeName(repoKey)
	osKey := imageOSKey(t, image)
	toolVol := spec.ToolcacheVolumeName(repoKey, osKey, "1")
	t.Logf("[setup] controller=%s repoKey=%s\n  extVol=%s\n  diagVol=%s", controllerID, repoKey, extVol, diagVol)

	defer func() {
		cleanupController(t, controllerID)
		for _, v := range []string{extVol, diagVol, toolVol, spec.PnpmVolumeName(repoKey, osKey, "9")} {
			_, _ = dockerTry("volume", "rm", "-f", v)
		}
		_, _ = dockerTry("rmi", "-f", image, nobleTag)
		assertForeignPresent(t, canaries[0])
		assertForeignPresent(t, canaries[1])
		volsAfter := volumeSet(t)
		for name := range volsBefore {
			if !volsAfter[name] {
				t.Errorf("[cleanup] foreign volume %q was removed by this test — cleanup must be label-scoped", name)
			}
		}
	}()

	// The runner must execute Node through the read-only externals mount.
	b1 := cacheBootstrapPayload("seed-job-a1", repoURL, srv.URL, caBundle)
	if out, code := runProvider(t, bin, cfg, controllerID, "CreateInstance", "", &b1); code != 0 {
		t.Fatalf("job a1 CreateInstance exit=%d, want 0; stdout=%s", code, out)
	}

	// The externals mount the runner got points at the shared, seeded volume.
	if src := mountSource(t, "seed-job-a1", spec.RunnerExternalsDir); src != extVol {
		t.Fatalf("(seed) seed-job-a1 externals mount = %q, want the seeded %q", src, extVol)
	}
	// Node must run through the read-only externals mount in the live runner. That
	// shows the volume was fully seeded before the runner started, since a
	// half-populated mount would have no node binary (cp -a keeps permissions).
	nodeVer, err := dockerTry("exec", "seed-job-a1", spec.RunnerExternalsDir+"/"+runnerNodeDir+"/bin/node", "--version")
	if err != nil {
		t.Errorf("(seed) the running runner could NOT execute node through the RO externals mount (a half-populated tree?): %v\n%s", err, nodeVer)
	} else {
		t.Logf("[seed] running runner executes node through the RO externals mount: %s (seeded before start)", strings.TrimSpace(nodeVer))
	}
	// The marker + node dirs are present in the seeded volume.
	seeded := dockerOut(t, "run", "--rm", "-v", extVol+":/x:ro", "alpine:3.20", "ls", "-A", "/x")
	if !strings.Contains(seeded, ".garm-seeded") || !strings.Contains(seeded, runnerNodeDir) {
		t.Errorf("(seed) externals volume not fully seeded: %s", seeded)
	}
	// The marker's mtime (epoch seconds) shows whether the volume was re-seeded: the
	// warm-path seeder never touches the marker.
	markerMtimeAfterA1 := strings.TrimSpace(dockerOut(t, "run", "--rm", "-v", extVol+":/x:ro", "alpine:3.20", "stat", "-c", "%Y", "/x/.garm-seeded"))
	t.Logf("[seed] .garm-seeded mtime after a1 = %s", markerMtimeAfterA1)

	// Idempotent second seed: a2 with the same digest reuses the externals volume, and
	// its seeder is a fast flock+marker no-op that does not re-copy.
	b2 := cacheBootstrapPayload("seed-job-a2", repoURL, srv.URL, caBundle)
	if _, code := runProvider(t, bin, cfg, controllerID, "CreateInstance", "", &b2); code != 0 {
		t.Fatalf("job a2 CreateInstance exit=%d, want 0", code)
	}
	// The warm caches were reused, not deleted: a2 mounts the same externals and
	// toolcache volumes as a1.
	if src := mountSource(t, "seed-job-a2", spec.RunnerExternalsDir); src != extVol {
		t.Errorf("(warm cache) a2 externals mount = %q, want the shared warm %q (warm cache must survive)", src, extVol)
	}
	if src := mountSource(t, "seed-job-a2", "/opt/hostedtoolcache"); src != toolVol {
		t.Errorf("(warm cache) a2 toolcache mount = %q, want the shared warm %q", src, toolVol)
	}
	// Exactly ONE externals volume for the digest (seeded once, shared).
	if n := len(lines(dockerOut(t, "volume", "ls", "-q", "--filter", "name="+extVol))); n != 1 {
		t.Errorf("(seed) found %d externals volumes for the digest, want exactly 1 (seeded once)", n)
	}
	// The marker mtime is UNCHANGED — the second seeder did not re-copy/re-touch.
	markerMtimeAfterA2 := strings.TrimSpace(dockerOut(t, "run", "--rm", "-v", extVol+":/x:ro", "alpine:3.20", "stat", "-c", "%Y", "/x/.garm-seeded"))
	if markerMtimeAfterA2 != markerMtimeAfterA1 {
		t.Errorf("(seed) .garm-seeded mtime changed %s -> %s — the second seeder RE-SEEDED (should be a fast no-op)", markerMtimeAfterA1, markerMtimeAfterA2)
	} else {
		t.Logf("[seed] second same-digest seeder was a fast no-op: .garm-seeded mtime unchanged (%s), one externals volume", markerMtimeAfterA2)
	}

	// The diag prune helper must not wedge the diag name: after a GC pass that runs it,
	// the diag volume still carries its identity labels, and a later allocation gets a
	// diag cache hit.
	expireCacheGCStamp(controllerID) // an earlier create claimed this interval's GC pass
	if _, code := runProvider(t, bin, cfg, controllerID, "ListInstances", "", nil); code != 0 {
		t.Fatalf("(diag) ListInstances exit=%d, want 0", code)
	}
	diagLabels := dockerOut(t, "volume", "inspect", diagVol, "-f",
		"managed={{index .Labels \"garm.docker/managed\"}} cache={{index .Labels \"garm.docker/cache\"}} kind={{index .Labels \"garm.docker/cache-kind\"}} ctrl={{index .Labels \"garm.docker/controller-id\"}}")
	t.Logf("[diag] diag labels after a prune pass: %s", diagLabels)
	if !strings.Contains(diagLabels, "managed=true") ||
		!strings.Contains(diagLabels, "cache=true") ||
		!strings.Contains(diagLabels, "kind=diag-logs") ||
		!strings.Contains(diagLabels, "ctrl="+controllerID) {
		t.Errorf("(diag) after the pin-then-validate prune the diag volume is NOT the labeled cache (an unlabeled orphan would wedge cache adoption): %s", diagLabels)
	}
	// A third allocation for the same repo gets a diag hit: the deterministic name is
	// still adoptable, not wedged by an unlabeled auto-created orphan.
	b3 := cacheBootstrapPayload("seed-job-a3", repoURL, srv.URL, caBundle)
	if _, code := runProvider(t, bin, cfg, controllerID, "CreateInstance", "", &b3); code != 0 {
		t.Fatalf("(diag) job a3 CreateInstance exit=%d, want 0 — the diag/externals names must not be wedged", code)
	}
	if _, err := dockerTry("volume", "inspect", diagVol); err != nil {
		t.Errorf("(diag) the diag volume was wedged/removed after the prune pass: %v", err)
	} else {
		t.Logf("[diag] diag name still a valid labeled cache after the prune pass; a3 create succeeded (not wedged)")
	}

	// Tear down; caches survive (they carry no instance-name).
	for _, name := range []string{"seed-job-a1", "seed-job-a2", "seed-job-a3"} {
		if _, code := runProvider(t, bin, cfg, controllerID, "DeleteInstance", name, nil); code != 0 {
			t.Errorf("DeleteInstance %s exit=%d, want 0", name, code)
		}
	}
	if _, err := dockerTry("volume", "inspect", extVol); err != nil {
		t.Errorf("externals volume %q was removed by DeleteInstance — caches must outlive allocations: %v", extVol, err)
	}
}
