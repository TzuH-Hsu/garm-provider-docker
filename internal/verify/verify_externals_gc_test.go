//go:build dockerverify

package verify

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// runnerNodeDir is the Node runtime directory in the pinned runner's externals
// (NODE24_VERSION in actions/runner's src/Misc/externals.sh).
const runnerNodeDir = "node24"

// TestVerifyExternalsGCDiag proves the ADR-003 externals, GC and diagnostics
// contract on a real daemon, using the real provider binary:
//
//   - The externals volume is seeded once (Node runtimes present) from the runner
//     image's own externals, mounted read-only (a `touch` in it fails), and shared
//     across two allocations with the same image digest.
//   - A different runner-image digest gets a separate externals volume.
//   - The opportunistic GC is non-destructive: a superseded-generation cache is
//     logged for operator pruning but survives the pass.
//   - The diagnostic-log prune helper deletes an aged file in a diag volume with
//     full identity labels and keeps a recent one, but does not prune a same-shaped
//     diag volume with incomplete identity.
//   - The prune is throttled: a pass inside the interval prunes nothing and leaves
//     the stamp alone.
//   - The built runner image has a working pnpm that honors the provider's store.
//
// Only a real daemon shows volume labels, read-only mounts, and what survives a GC
// pass.
//
// The controller ID and repo_url are unique per run, so cache volume names cannot
// collide with existing volumes. Cleanup is label-scoped to the controller ID plus
// removal of this run's cache volumes, and a before/after volume snapshot checks
// that no foreign volume was removed.
//
// Run with: go test -tags dockerverify -v -run TestVerifyExternalsGCDiag ./internal/verify/
func TestVerifyExternalsGCDiag(t *testing.T) {
	root := repoRoot(t)
	controllerID := randControllerID(t)
	token := randHex(t)
	repoURL := "https://github.com/garm-externals-verify/repo-" + token
	repoKey := spec.RepoKey(repoURL)

	// Foreign snapshot.
	canaries := ensureForeignCanaries(t)
	assertForeignPresent(t, canaries[0])
	assertForeignPresent(t, canaries[1])
	volsBefore := volumeSet(t)

	// Build the noble runner image (with externals and pnpm), then two sleep-entrypoint
	// variants, so the runner stays up for inspection while still carrying the real
	// /actions-runner/externals payload. Variant B has an extra label, so its content
	// digest differs from A's and it gets a distinct externals key.
	nobleTag := "garm-externals-noble:" + token
	buildNobleRunnerImage(t, root, nobleTag)
	imageA := "garm-externals-runner-a:" + token
	imageB := "garm-externals-runner-b:" + token
	buildSleepVariant(t, nobleTag, imageA, "")
	buildSleepVariant(t, nobleTag, imageB, "LABEL garm.externals.variant=b")

	bin := filepath.Join(t.TempDir(), "garm-provider-docker")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build provider: %v\n%s", err, out)
	}

	configFor := func(image string) string {
		f := filepath.Join(t.TempDir(), "config.toml")
		writeFile(t, f, fmt.Sprintf(`docker_host = "unix:///var/run/docker.sock"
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
		return f
	}
	configA := configFor(imageA)
	configB := configFor(imageB)

	srv := newMetadataServer(t)
	defer srv.Close()
	caBundle := caBundlePEM(t, srv)

	digestA := imageDigestHex(t, imageA)
	digestB := imageDigestHex(t, imageB)
	extVolA := spec.ExternalsVolumeName(digestA)
	extVolB := spec.ExternalsVolumeName(digestB)
	diagVol := spec.DiagVolumeName(repoKey)
	t.Logf("[setup] controller=%s repoKey=%s\n  extVolA=%s\n  extVolB=%s", controllerID, repoKey, extVolA, extVolB)

	defer func() {
		cleanupController(t, controllerID)
		for _, v := range []string{extVolA, extVolB, diagVol} {
			_, _ = dockerTry("volume", "rm", "-f", v)
		}
		for _, img := range []string{imageA, imageB, nobleTag} {
			_, _ = dockerTry("rmi", "-f", img)
		}
		assertForeignPresent(t, canaries[0])
		assertForeignPresent(t, canaries[1])
		volsAfter := volumeSet(t)
		for name := range volsBefore {
			if !volsAfter[name] {
				t.Errorf("[cleanup] foreign volume %q was removed by this test — cleanup must be label-scoped", name)
			}
		}
	}()

	// (1) Externals are seeded once, read-only, and shared across two allocations with
	// the same digest.
	bA1 := cacheBootstrapPayload("externals-job-a1", repoURL, srv.URL, caBundle)
	if out, code := runProvider(t, bin, configA, controllerID, "CreateInstance", "", &bA1); code != 0 {
		t.Fatalf("job a1 CreateInstance exit=%d, want 0; stdout=%s", code, out)
	}
	bA2 := cacheBootstrapPayload("externals-job-a2", repoURL, srv.URL, caBundle)
	if _, code := runProvider(t, bin, configA, controllerID, "CreateInstance", "", &bA2); code != 0 {
		t.Fatalf("job a2 CreateInstance exit=%d, want 0", code)
	}

	// The externals volume exists with the ADR-003 externals label set and NO
	// instance-name (so teardown/sweep never touches it) and NO repo label
	// (shared across repos).
	extLabels := dockerOut(t, "volume", "inspect", extVolA, "-f",
		"cache={{index .Labels \"garm.docker/cache\"}} kind={{index .Labels \"garm.docker/cache-kind\"}} digest={{index .Labels \"garm.docker/image-digest\"}} inst={{index .Labels \"garm.docker/instance-name\"}} repo={{index .Labels \"garm.docker/repo\"}}")
	t.Logf("[1] externals labels: %s", extLabels)
	if !strings.Contains(extLabels, "cache=true") || !strings.Contains(extLabels, "kind=externals") || !strings.Contains(extLabels, "digest="+digestA) {
		t.Errorf("(1) externals volume labels missing/incorrect: %s", extLabels)
	}
	for _, forbidden := range []string{"inst=externals-job", "repo=" + repoKey} {
		if strings.Contains(extLabels, forbidden) {
			t.Errorf("(1) externals volume must not carry %q: %s", forbidden, extLabels)
		}
	}

	// Seeded once: the volume holds the runner's Node runtimes and the .garm-seeded
	// marker, copied from the image's own /actions-runner/externals.
	seededLs := dockerOut(t, "run", "--rm", "-v", extVolA+":/x:ro", "alpine:3.20", "ls", "-A", "/x")
	t.Logf("[1] externals volume contents: %s", strings.ReplaceAll(seededLs, "\n", " "))
	if !strings.Contains(seededLs, runnerNodeDir) || !strings.Contains(seededLs, ".garm-seeded") {
		t.Errorf("(1) externals volume not seeded with Node runtimes + marker: %s", seededLs)
	}

	// Both allocations mount the SAME externals volume, READ-ONLY.
	for _, runner := range []string{"externals-job-a1", "externals-job-a2"} {
		if src := mountSource(t, runner, spec.RunnerExternalsDir); src != extVolA {
			t.Errorf("(1) %s externals mount = %q, want the shared %q", runner, src, extVolA)
		}
	}
	// The runner must not be able to write the externals: a touch fails.
	if out, err := dockerTry("exec", "externals-job-a1", "sh", "-c", "touch "+spec.RunnerExternalsDir+"/evil 2>&1"); err == nil {
		t.Errorf("(1) runner WROTE to the read-only externals mount — cross-repo RCE guard breached: %s", out)
	} else {
		t.Logf("[1] runner write to externals correctly denied (read-only): %s", strings.TrimSpace(out))
	}

	// Exactly one externals volume for digest A (seeded once, shared).
	if n := len(lines(dockerOut(t, "volume", "ls", "-q", "--filter", "name="+extVolA))); n != 1 {
		t.Errorf("(1) found %d externals volumes for digest A, want exactly 1 (seeded once, shared)", n)
	}

	// (2) A different image digest gets a separate externals volume.
	bB1 := cacheBootstrapPayload("externals-job-b1", repoURL, srv.URL, caBundle)
	if _, code := runProvider(t, bin, configB, controllerID, "CreateInstance", "", &bB1); code != 0 {
		t.Fatalf("job b1 CreateInstance exit=%d, want 0", code)
	}
	if digestA == digestB {
		t.Fatal("(2) image A and B share a content digest — the variant build failed to differ")
	}
	if _, err := dockerTry("volume", "inspect", extVolB); err != nil {
		t.Errorf("(2) a different image digest did NOT get its own externals volume %q: %v", extVolB, err)
	} else {
		t.Logf("[2] distinct digest B got a separate externals volume %s", extVolB)
	}
	if src := mountSource(t, "externals-job-b1", spec.RunnerExternalsDir); src != extVolB {
		t.Errorf("(2) job b1 externals mount = %q, want its own %q", src, extVolB)
	}

	// (3) Log-only GC: a superseded-generation cache is logged but survives. Cache GC
	// is non-destructive because Docker has no atomic label-qualified volume delete, so
	// an opportunistic by-name delete could hit a foreign volume. A superseded cache is
	// logged for the operator, with the exact `docker volume prune` command, and never
	// auto-deleted. Pre-create a superseded, full-identity toolcache (generation "old",
	// created 2h ago, past the 30-minute grace) for the same controller and repo.
	supersededVol := "garm-cache-toolcache-" + repoKey + "-old"
	twoHoursAgo := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	if out, err := dockerTry("volume", "create",
		"--label", "garm.docker/managed=true",
		"--label", "garm.docker/controller-id="+controllerID,
		"--label", "garm.docker/cache=true",
		"--label", "garm.docker/cache-kind=toolcache",
		"--label", "garm.docker/repo="+repoKey,
		"--label", "garm.docker/repo-url-digest="+spec.RepoURLDigest(repoURL),
		"--label", "garm.docker/generation=old",
		"--label", "garm.docker/last-used="+twoHoursAgo,
		supersededVol); err != nil {
		t.Fatalf("(3) seed superseded volume: %v\n%s", err, out)
	}
	currentVol := spec.ToolcacheVolumeName(repoKey, imageOSKey(t, imageA), "1")

	expireCacheGCStamp(controllerID) // the create above claimed this interval's GC pass
	// Trigger an opportunistic GC pass via ListInstances (it runs runCacheGC) and
	// capture the provider's stderr, where the stale-cache operator log line goes.
	_, gcStderr, gcCode := runProviderIO(t, bin, configA, controllerID, "ListInstances", "", nil)
	if gcCode != 0 {
		t.Fatalf("(3) ListInstances exit=%d, want 0", gcCode)
	}
	// The superseded cache SURVIVES the GC pass (log-only, never evicted).
	if _, err := dockerTry("volume", "inspect", supersededVol); err != nil {
		t.Errorf("(3) the log-only GC REMOVED the superseded-generation volume %q — cache GC must be non-destructive: %v", supersededVol, err)
	} else {
		t.Logf("[3] the superseded-generation cache %s SURVIVED the GC pass (log-only)", supersededVol)
	}
	// ...and it is LOGGED for operator pruning, with the purge command named.
	if !strings.Contains(gcStderr, supersededVol) || !strings.Contains(gcStderr, "eligible for operator pruning") {
		t.Errorf("(3) the superseded cache %q was not logged for operator pruning; stderr:\n%s", supersededVol, gcStderr)
	} else if !strings.Contains(gcStderr, "docker volume prune") {
		t.Errorf("(3) the stale-cache log did not name the operator purge command; stderr:\n%s", gcStderr)
	} else {
		t.Logf("[3] the superseded cache was logged for operator pruning with a docker-volume-prune command")
	}
	if _, err := dockerTry("volume", "inspect", currentVol); err != nil {
		t.Errorf("(3) GC removed the CURRENT-generation toolcache %q — it must survive: %v", currentVol, err)
	} else {
		t.Logf("[3] the current-generation toolcache %s survived GC", currentVol)
	}

	// (4) The diag-prune helper deletes an aged file and keeps a recent one.
	if _, err := dockerTry("volume", "inspect", diagVol); err != nil {
		t.Fatalf("(4) no diag volume %q was created by the repo-scoped allocation: %v", diagVol, err)
	}
	// Write an OLD file, FIFO and empty directory (mtime 10 days ago, past the 7-day
	// retention) and a RECENT file into the diag volume. Busybox `touch -t` takes an absolute [[CC]YY]
	// MMDDhhmm stamp (it does not parse relative "10 days ago"), so compute the
	// stamp here rather than in the container.
	oldStamp := time.Now().AddDate(0, 0, -10).Format("200601021504")
	if out, err := dockerTry("run", "--rm", "-v", diagVol+":/logs", "alpine:3.20", "sh", "-c",
		"mkfifo /logs/old.fifo && mkdir /logs/old.dir && touch -t "+oldStamp+" /logs/old.log /logs/old.fifo /logs/old.dir && touch /logs/recent.log && ls -la /logs"); err != nil {
		t.Fatalf("(4) seed diag files: %v\n%s", err, out)
	}
	// Trigger the GC and prune pass again. The pass in step (3) already ran this
	// interval's diag-prune round, so expire the stamp first (ADR-003, Garbage
	// collection).
	expireDiagPruneStamp(t, controllerID, "(4)")
	if _, code := runProvider(t, bin, configA, controllerID, "ListInstances", "", nil); code != 0 {
		t.Fatalf("(4) ListInstances exit=%d, want 0", code)
	}
	diagLs := dockerOut(t, "run", "--rm", "-v", diagVol+":/logs", "alpine:3.20", "ls", "-A", "/logs")
	t.Logf("[4] diag volume after prune: %s", strings.ReplaceAll(diagLs, "\n", " "))
	if strings.Contains(diagLs, "old.") {
		t.Errorf("(4) the diag prune did NOT delete the aged old.log, old.fifo and old.dir: %s", diagLs)
	}
	if !strings.Contains(diagLs, "recent.log") {
		t.Errorf("(4) the diag prune wrongly deleted the recent file recent.log: %s", diagLs)
	}

	// (4b) A diag-named volume with incomplete identity is not pruned. A diag volume
	// for this controller that lacks a required identity key (no repo-url-digest) is
	// not provably ours: the strict kind-aware enumeration excludes it, so the
	// destructive find-delete never runs against it. Seed one with an aged file and
	// confirm the file survives a GC pass. cleanupController removes it by label,
	// since it carries this controller ID.
	incompleteDiagVol := spec.DiagVolumeName("incomplete-" + token)
	if out, err := dockerTry("volume", "create",
		"--label", "garm.docker/managed=true",
		"--label", "garm.docker/controller-id="+controllerID,
		"--label", "garm.docker/cache=true",
		"--label", "garm.docker/cache-kind=diag-logs",
		"--label", "garm.docker/repo=incomplete-"+token,
		// deliberately NO repo-url-digest → incomplete identity, not a prune target
		"--label", "garm.docker/last-used="+time.Now().UTC().Format(time.RFC3339),
		incompleteDiagVol); err != nil {
		t.Fatalf("(4b) seed incomplete diag volume: %v\n%s", err, out)
	}
	oldStamp2 := time.Now().AddDate(0, 0, -10).Format("200601021504")
	if out, err := dockerTry("run", "--rm", "-v", incompleteDiagVol+":/logs", "alpine:3.20", "sh", "-c",
		"touch -t "+oldStamp2+" /logs/old-incomplete.log && ls -la /logs"); err != nil {
		t.Fatalf("(4b) seed incomplete diag file: %v\n%s", err, out)
	}
	// Expire the stamp so this pass runs a real prune round; a throttled pass
	// would leave the file in place whatever the identity check decided.
	expireDiagPruneStamp(t, controllerID, "(4b)")
	if _, code := runProvider(t, bin, configA, controllerID, "ListInstances", "", nil); code != 0 {
		t.Fatalf("(4b) ListInstances exit=%d, want 0", code)
	}
	incompleteLs := dockerOut(t, "run", "--rm", "-v", incompleteDiagVol+":/logs", "alpine:3.20", "ls", "-A", "/logs")
	t.Logf("[4b] incomplete-identity diag volume after GC: %s", strings.ReplaceAll(incompleteLs, "\n", " "))
	if !strings.Contains(incompleteLs, "old-incomplete.log") {
		t.Errorf("(4b) the diag prune deleted a file in an INCOMPLETE-identity volume %q — strict validation must exclude it from the destructive prune: %s", incompleteDiagVol, incompleteLs)
	} else {
		t.Logf("[4b] the incomplete-identity diag volume's aged file SURVIVED — strict validation excluded it from the destructive prune")
	}

	// (4c) The diag prune is throttled: a pass inside the interval prunes nothing. The
	// (4b) pass claimed this interval's round, so an aged file written into the
	// complete diag volume now survives a further GC pass, and the stamp container is
	// unchanged (ADR-003, Garbage collection).
	stampName := spec.DiagPruneStampName(controllerID)
	stampBefore := strings.TrimSpace(dockerOut(t, "inspect", "-f", "{{.Id}}", stampName))
	expireCacheGCStamp(controllerID) // let the GC pass run so only the diag-prune stamp throttles it
	if out, err := dockerTry("run", "--rm", "-v", diagVol+":/logs", "alpine:3.20", "sh", "-c",
		"touch -t "+oldStamp+" /logs/old-throttled.log"); err != nil {
		t.Fatalf("(4c) seed diag file: %v\n%s", err, out)
	}
	if _, code := runProvider(t, bin, configA, controllerID, "ListInstances", "", nil); code != 0 {
		t.Fatalf("(4c) ListInstances exit=%d, want 0", code)
	}
	throttledLs := dockerOut(t, "run", "--rm", "-v", diagVol+":/logs", "alpine:3.20", "ls", "-A", "/logs")
	if !strings.Contains(throttledLs, "old-throttled.log") {
		t.Errorf("(4c) a GC pass inside the diag-prune interval pruned the diag volume: %s", throttledLs)
	} else {
		t.Logf("[4c] a GC pass inside the interval left the diag volume alone (throttled)")
	}
	if stampAfter := strings.TrimSpace(dockerOut(t, "inspect", "-f", "{{.Id}}", stampName)); stampAfter != stampBefore {
		t.Errorf("(4c) a throttled pass replaced the diag-prune stamp (%s -> %s)", stampBefore, stampAfter)
	}

	// (5) The built runner image has a working pnpm that honors the store env.
	// --platform is passed so an amd64 image on an arm64 host does not print a platform
	// warning to stderr, which dockerOut merges into stdout. lastLine takes the
	// command's real output regardless of daemon noise.
	pnpmVer := lastLine(dockerOut(t, "run", "--rm", "--platform", "linux/amd64", "--entrypoint", "pnpm", imageA, "--version"))
	if pnpmVer == "" {
		t.Error("(5) `pnpm --version` produced no output in the runner image")
	} else {
		t.Logf("[5] runner image pnpm --version = %s", pnpmVer)
	}
	storeDir := lastLine(dockerOut(t, "run", "--rm", "--platform", "linux/amd64", "-e", "npm_config_store_dir=/opt/pnpm-store",
		"--entrypoint", "pnpm", imageA, "config", "get", "store-dir"))
	if storeDir != "/opt/pnpm-store" {
		t.Errorf("(5) pnpm config get store-dir = %q, want /opt/pnpm-store", storeDir)
	} else {
		t.Logf("[5] pnpm honors the provider store: config get store-dir = /opt/pnpm-store")
	}

	// Tear the allocations down (their caches survive; the deferred cleanup
	// removes this run's cache volumes explicitly).
	for _, name := range []string{"externals-job-a1", "externals-job-a2", "externals-job-b1"} {
		if _, code := runProvider(t, bin, configA, controllerID, "DeleteInstance", name, nil); code != 0 {
			t.Errorf("DeleteInstance %s exit=%d, want 0", name, code)
		}
	}
	// The externals volumes must survive DeleteInstance (they carry no instance-name).
	for _, v := range []string{extVolA, extVolB} {
		if _, err := dockerTry("volume", "inspect", v); err != nil {
			t.Errorf("externals volume %q was removed by DeleteInstance — caches must outlive allocations: %v", v, err)
		}
	}
}

// buildNobleRunnerImage builds the repo's real noble runner image (with the
// externals payload and pnpm) at the given tag, linux/amd64.
func buildNobleRunnerImage(t *testing.T, root, tag string) {
	t.Helper()
	args := append([]string{"build", "--platform", "linux/amd64", "-t", tag}, runnerImageBuildArgs(root, "noble")...)
	cmd := exec.Command("docker", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build noble runner image: %v\n%s", err, out)
	}
}

// buildSleepVariant builds a sleep-entrypoint image FROM baseTag (so it inherits
// the real /actions-runner/externals payload and pnpm) that stays running for
// inspection. extraLine, when non-empty, is inserted so a caller can perturb the
// image's content digest (a distinct externals key).
func buildSleepVariant(t *testing.T, baseTag, newTag, extraLine string) {
	t.Helper()
	dir := t.TempDir()
	df := "FROM " + baseTag + "\n"
	if extraLine != "" {
		df += extraLine + "\n"
	}
	df += "ENTRYPOINT [\"sleep\", \"infinity\"]\n"
	writeFile(t, filepath.Join(dir, "Dockerfile"), df)
	cmd := exec.Command("docker", "build", "--platform", "linux/amd64", "-t", newTag, dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build sleep variant %s: %v\n%s", newTag, err, out)
	}
}

// lastLine returns the last non-empty line of s (trimmed), so a command's real
// output survives any leading daemon warning dockerOut merged from stderr.
func lastLine(s string) string {
	ls := lines(s)
	if len(ls) == 0 {
		return ""
	}
	return strings.TrimSpace(ls[len(ls)-1])
}

// imageDigestHex returns a local image's content-ID hex (the "sha256:" prefix
// stripped) — the exact token the provider keys the externals volume on.
func imageDigestHex(t *testing.T, image string) string {
	t.Helper()
	id := strings.TrimSpace(dockerOut(t, "image", "inspect", image, "-f", "{{.Id}}"))
	if i := strings.IndexByte(id, ':'); i >= 0 {
		id = id[i+1:]
	}
	if id == "" {
		t.Fatalf("image %q has no content ID", image)
	}
	return id
}

// expireDiagPruneStamp removes the controller's diag-prune stamp, standing in
// for the throttle interval elapsing, so the next GC pass runs a prune round. An
// earlier pass must have claimed a round, so a missing stamp is an error.
func expireDiagPruneStamp(t *testing.T, controllerID, step string) {
	t.Helper()
	expireCacheGCStamp(controllerID)
	stamp := spec.DiagPruneStampName(controllerID)
	if _, err := dockerTry("inspect", stamp); err != nil {
		t.Errorf("%s no diag-prune stamp %q after an earlier GC pass ran a prune round: %v", step, stamp, err)
		return
	}
	if out, err := dockerTry("rm", "-f", stamp); err != nil {
		t.Fatalf("%s remove the diag-prune stamp %q: %v\n%s", step, stamp, err, out)
	}
}

// expireCacheGCStamp removes the controller's cache-GC stamp, standing in for its
// throttle interval elapsing, so the next ListInstances or CreateInstance runs a GC
// pass (ADR-003, Garbage collection). A missing stamp is fine: no earlier pass may
// have claimed one.
func expireCacheGCStamp(controllerID string) {
	_, _ = dockerTry("rm", "-f", spec.ThrottleStampName(controllerID, spec.StampCacheGC))
}
