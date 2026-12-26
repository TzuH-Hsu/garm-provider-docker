//go:build dockerverify

// Cache-safety behavior that needs a real daemon:
//
//   - An org-scoped repo_url without a scheme gets no persistent cache (fail safe).
//
//   - A non-canonical or reserved cache path is rejected at config load.
//
//   - A foreign volume squatting a deterministic cache name is neither adopted nor
//     deleted: CreateInstance reconciles around it to an alternate name and
//     succeeds. An unlabeled recreation of the name does not wedge a later create.
//
//   - ContainerCreate auto-creates a missing named volume without labels. The
//     provider's fail-closed handling of evicted caches depends on this (ADR-003,
//     "A cache's identity is its label set, not its name").
//
//     go test -tags dockerverify -v -run TestVerifyCacheSafety ./internal/verify/
//
// Everything is scoped to a unique controller ID and torn down by label, and the
// suite's foreign canary containers are checked to be untouched.
package verify

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

func TestVerifyCacheSafety(t *testing.T) {
	root := repoRoot(t)
	canaries := ensureForeignCanaries(t)
	assertForeignPresent(t, canaries[0])
	assertForeignPresent(t, canaries[1])

	imageTag := "garm-m2safety-sleep:latest"
	buildSleepImage(t, imageTag)

	bin := filepath.Join(t.TempDir(), "garm-provider-docker")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build provider: %v\n%s", err, out)
	}

	srv := newMetadataServer(t)
	defer srv.Close()
	caBundle := caBundlePEM(t, srv)

	cacheConfig := func(t *testing.T) string {
		f := filepath.Join(t.TempDir(), "config.toml")
		writeFile(t, f, strings.Join([]string{
			`docker_host = "unix:///var/run/docker.sock"`,
			`runner_image = "` + imageTag + `"`,
			`allow_unpinned_runner_image = true`,
			`[cache]`,
			`enabled = true`,
			`generation = "1"`,
			`pnpm_major = "9"`,
			`toolcache_path = "/opt/hostedtoolcache"`,
			`pnpm_store_path = "/opt/pnpm-store"`,
			// A detached host GC round could outlive the cleanup and leave its records.
			`[host_gc]`,
			`mode = "off"`,
			"",
		}, "\n"))
		return f
	}

	// The daemon auto-creates a missing named volume without labels. The provider's
	// cache identity rests on labels, so this is what lets it detect an evicted and
	// auto-recreated cache.
	t.Run("daemon_autocreates_missing_named_volume_unlabeled", func(t *testing.T) {
		vol := "garm-m2safety-missing-" + randHex(t)
		cname := "garm-m2safety-ac-" + randHex(t)
		defer func() {
			_, _ = dockerTry("rm", "-f", cname)
			_, _ = dockerTry("volume", "rm", "-f", vol)
		}()
		if out, err := dockerTry("create", "--name", cname, "-v", vol+":/data", imageTag); err != nil {
			t.Fatalf("docker create referencing a missing named volume failed: %v\n%s", err, out)
		}
		labels := strings.TrimSpace(dockerOut(t, "volume", "inspect", vol, "-f", "{{.Labels}}"))
		if labels != "map[]" && labels != "" && labels != "<no value>" {
			t.Errorf("auto-created volume carries labels %q, want none (real Moby copies no labels)", labels)
		} else {
			t.Logf("the daemon auto-created the missing named volume UNLABELED (%q) — the premise the fail-closed rests on", labels)
		}
	})

	// A bad cache path is rejected at config load, so any command fails.
	t.Run("bad_cache_path_rejected_at_load", func(t *testing.T) {
		controllerID := randControllerID(t)
		bad := filepath.Join(t.TempDir(), "config.toml")
		writeFile(t, bad, strings.Join([]string{
			`docker_host = "unix:///var/run/docker.sock"`,
			`runner_image = "` + imageTag + `"`,
			`allow_unpinned_runner_image = true`,
			`[cache]`,
			`enabled = true`,
			`pnpm_store_path = "/var/run"`, // aliases onto /run, so it must be rejected
			"",
		}, "\n"))
		out, code := runProvider(t, bin, bad, controllerID, "ListInstances", "", nil)
		if code == 0 {
			t.Errorf("provider accepted a cache path that aliases onto /run; want a config-load failure. stdout=%s", out)
		} else {
			t.Logf("provider rejected the /var/run cache path at config load (exit=%d)", code)
		}
	})

	// An org-scoped repo_url without a scheme gets no persistent cache.
	t.Run("schemeless_org_url_gets_no_cache", func(t *testing.T) {
		controllerID := randControllerID(t)
		cfg := cacheConfig(t)
		schemeless := "github.com/garm-schemeless-verify-org-" + randHex(t) // scheme-less org
		defer cleanupController(t, controllerID)

		b := cacheBootstrapPayload("schemeless-org", schemeless, srv.URL, caBundle)
		if _, code := runProvider(t, bin, cfg, controllerID, "CreateInstance", "", &b); code != 0 {
			t.Fatalf("CreateInstance with a scheme-less repo_url should still succeed (JIT), exit=%d", code)
		}
		// No REPO-KEYED cache volume of any kind for this controller (the shared
		// externals volume carries no repo label and may exist).
		repoKeyed := lines(dockerOut(t, "volume", "ls", "-q",
			"--filter", "label=garm.docker/controller-id="+controllerID,
			"--filter", "label=garm.docker/cache=true"))
		var withRepo []string
		for _, v := range repoKeyed {
			repo := strings.TrimSpace(dockerOut(t, "volume", "inspect", v, "-f", "{{index .Labels \"garm.docker/repo\"}}"))
			if repo != "" && repo != "<no value>" {
				withRepo = append(withRepo, v)
			}
		}
		if len(withRepo) != 0 {
			t.Errorf("scheme-less org repo_url produced repo-keyed cache volumes %v, want none (fail safe)", withRepo)
		} else {
			t.Logf("scheme-less org repo_url got NO persistent (repo-keyed) cache — fail safe")
		}
	})

	// reconciledExternalsByLabel returns this controller's externals cache volumes
	// found by label (cache-kind=externals and image-digest), as EnsureCacheVolume
	// finds them, so a reconciled alternate name is included.
	reconciledExternalsByLabel := func(t *testing.T, controllerID, digest string) []string {
		return lines(dockerOut(t, "volume", "ls", "-q",
			"--filter", "label=garm.docker/controller-id="+controllerID,
			"--filter", "label=garm.docker/cache-kind="+string(spec.CacheKindExternals),
			"--filter", "label=garm.docker/image-digest="+digest))
	}

	// A foreign volume squatting the deterministic externals name is neither adopted
	// nor deleted: CreateInstance reconciles around it to an alternate name and
	// succeeds, leaving the foreign volume untouched.
	t.Run("foreign_externals_squatter_reconciled_not_deleted", func(t *testing.T) {
		controllerID := randControllerID(t)
		cfg := cacheConfig(t)
		digest := imageDigestHex(t, imageTag)
		extName := spec.ExternalsVolumeName(digest)

		// Pre-create a FOREIGN, UNLABELED volume squatting the externals name.
		if out, err := dockerTry("volume", "create", extName); err != nil {
			t.Fatalf("seed foreign externals squatter: %v\n%s", err, out)
		}
		defer func() {
			cleanupController(t, controllerID)
			_, _ = dockerTry("volume", "rm", "-f", extName)
		}()

		repoURL := "https://github.com/garm-reconcile-verify/repo-" + randHex(t)
		b := cacheBootstrapPayload("reconcile-squatter", repoURL, srv.URL, caBundle)
		out, code := runProvider(t, bin, cfg, controllerID, "CreateInstance", "", &b)
		if code != 0 {
			t.Fatalf("[reconcile] CreateInstance must reconcile around a foreign squatter and SUCCEED, exit=%d\n%s", code, out)
		}
		t.Logf("[reconcile] CreateInstance succeeded by reconciling around the foreign squatter (exit=%d)", code)

		// The foreign volume must be preserved and still unlabeled: it is not ours to touch.
		if _, err := dockerTry("volume", "inspect", extName); err != nil {
			t.Fatalf("[reconcile] the foreign externals volume %q was DELETED — never delete a volume we cannot prove is ours", extName)
		}
		got := strings.TrimSpace(dockerOut(t, "volume", "inspect", extName, "-f", "{{index .Labels \"garm.docker/cache\"}}"))
		if got == "true" {
			t.Errorf("[reconcile] the foreign externals volume was relabeled as our cache — it must be left untouched")
		} else {
			t.Logf("[reconcile] the foreign externals volume was PRESERVED unlabeled (not adopted, not deleted)")
		}

		// Our externals cache exists under an ALTERNATE name, discoverable by label.
		ours := reconciledExternalsByLabel(t, controllerID, digest)
		if len(ours) != 1 {
			t.Fatalf("[reconcile] want exactly 1 reconciled externals cache by label, got %v", ours)
		}
		if ours[0] == extName {
			t.Errorf("[reconcile] our externals cache took the squatted name %q; want a reconciled alternate", extName)
		} else {
			t.Logf("[reconcile] our externals cache reconciled to alternate %q (foreign %q untouched)", ours[0], extName)
		}
		// The runner must execute from that volume. The squatter's content is not ours.
		if src := mountSource(t, spec.RunnerContainerName("reconcile-squatter"), spec.RunnerExternalsDir); src != ours[0] {
			t.Errorf("[reconcile] the runner mounts %q at %s, want our volume %q", src, spec.RunnerExternalsDir, ours[0])
		}
	})

	// An unlabeled recreation of the deterministic externals name, as Moby makes after
	// an eviction, must not block a later create: the provider reconciles around it
	// and succeeds.
	t.Run("unlabeled_reincarnation_does_not_wedge", func(t *testing.T) {
		controllerID := randControllerID(t)
		cfg := cacheConfig(t)
		digest := imageDigestHex(t, imageTag)
		extName := spec.ExternalsVolumeName(digest)

		if out, err := dockerTry("volume", "create", extName); err != nil {
			t.Fatalf("seed unlabeled reincarnation: %v\n%s", err, out)
		}
		defer func() {
			cleanupController(t, controllerID)
			_, _ = dockerTry("volume", "rm", "-f", extName)
		}()

		repoURL := "https://github.com/garm-nowedge-verify/repo-" + randHex(t)
		b := cacheBootstrapPayload("nowedge", repoURL, srv.URL, caBundle)
		if out, code := runProvider(t, bin, cfg, controllerID, "CreateInstance", "", &b); code != 0 {
			t.Fatalf("[no-wedge] CreateInstance WEDGED on an unlabeled deterministic externals name, exit=%d\n%s", code, out)
		}
		t.Logf("[no-wedge] CreateInstance reconciled around the unlabeled reincarnation and succeeded")

		// The unlabeled squatter is preserved; our cache is under an alternate name.
		got := strings.TrimSpace(dockerOut(t, "volume", "inspect", extName, "-f", "{{index .Labels \"garm.docker/cache\"}}"))
		if got == "true" {
			t.Errorf("[no-wedge] the unlabeled reincarnation was adopted/relabeled; must be left untouched")
		}
		ours := reconciledExternalsByLabel(t, controllerID, digest)
		if len(ours) != 1 || ours[0] == extName {
			t.Fatalf("[no-wedge] want exactly 1 reconciled externals cache under an alternate name, got %v", ours)
		}
		t.Logf("[no-wedge] our externals cache is under the alternate %q; the unlabeled name %q is left as cruft", ours[0], extName)
		if src := mountSource(t, spec.RunnerContainerName("nowedge"), spec.RunnerExternalsDir); src != ours[0] {
			t.Errorf("[no-wedge] the runner mounts %q at %s, want our volume %q", src, spec.RunnerExternalsDir, ours[0])
		}
	})

	assertForeignPresent(t, canaries[0])
	assertForeignPresent(t, canaries[1])
}
