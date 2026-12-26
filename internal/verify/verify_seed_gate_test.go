//go:build dockerverify

// Tests the consumer-side externals seed gate (ADR-003, Externals) against the
// production runner entrypoint. The image copies runner-images/common/entrypoint.sh,
// mostly sources it (its main does not run when sourced) and calls the real
// wait_for_externals_seeded under that file's own `set -euo pipefail`, so the
// behavior shown is the production code, not a reimplementation, as in the non-root
// tests.
//
//   - Marker present: the gate returns immediately and the runner proceeds.
//
//   - Marker absent: the gate fails closed after its bounded timeout with a clear
//     message, so the runner never starts against a half-seeded externals tree.
//
//   - Env unset: the gate is a no-op (cache disabled, no externals mount).
//
//   - The entrypoint itself, run as the ENTRYPOINT with a stub run.sh and fake
//     credentials, starts run.sh only when the marker is present.
//
//     go test -tags dockerverify -v -run TestVerifySeedGate ./internal/verify/
//
// It builds a small bash image, so it needs no GitHub access and no copy of the
// full externals tree, and it touches no foreign resource.
package verify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubRunnerStarted is what the image's stub run.sh prints, followed by the content of
// the .runner file that the entrypoint installed.
const stubRunnerStarted = "STUB_RUN_SH_STARTED"

// buildSeedGateImage builds a bash image that copies the production entrypoint.sh,
// sources it and calls wait_for_externals_seeded. It prints GATE_PASSED only if the
// gate returns: with the marker absent, the entrypoint's fail exits non-zero first.
func buildSeedGateImage(t *testing.T, root, tag string) {
	t.Helper()
	dir := t.TempDir()

	// Copy the real production entrypoint verbatim into the build context.
	realEntrypoint := realEntrypointPath(root)
	data, err := os.ReadFile(realEntrypoint)
	if err != nil {
		t.Fatalf("read real entrypoint.sh: %v", err)
	}
	writeFile(t, filepath.Join(dir, "entrypoint.sh"), string(data))

	// What the entrypoint's main needs from the runner image: a runner user, run.sh,
	// gosu and the delivered credentials. The stub gosu does not drop privileges.
	writeFile(t, filepath.Join(dir, "run.sh"), "#!/usr/bin/env bash\necho \""+stubRunnerStarted+" $(cat .runner)\"\n")
	writeFile(t, filepath.Join(dir, "gosu"), "#!/usr/bin/env bash\n[[ \"$1\" == runner ]] || exit 1\nshift\nexec \"$@\"\n")

	wrapper := "#!/usr/bin/env bash\n" +
		"set -euo pipefail\n" +
		"# shellcheck source=/dev/null\n" +
		"source /entrypoint.sh\n" +
		"wait_for_externals_seeded\n" +
		"echo GATE_PASSED\n"
	writeFile(t, filepath.Join(dir, "gate.sh"), wrapper)

	dockerfile := "FROM bash:5\n" +
		"COPY --chmod=0755 entrypoint.sh /entrypoint.sh\n" +
		"COPY --chmod=0755 gate.sh /gate.sh\n" +
		"COPY --chmod=0755 run.sh /actions-runner/run.sh\n" +
		"COPY --chmod=0755 gosu /usr/local/bin/gosu\n" +
		"RUN adduser -D -u 1001 runner && mkdir -p /run/garm && cd /run/garm" +
		" && echo FAKE-RUNNER-FILE > runner && touch credentials credentials_rsaparams .delivered\n" +
		"ENTRYPOINT [\"/gate.sh\"]\n"
	writeFile(t, filepath.Join(dir, "Dockerfile"), dockerfile)
	if out, err := dockerTry("build", "-t", tag, dir); err != nil {
		t.Fatalf("build seed-gate image: %v\n%s", err, out)
	}
}

func TestVerifySeedGate(t *testing.T) {
	root := repoRoot(t)
	canaries := ensureForeignCanaries(t)
	assertForeignPresent(t, canaries[0])
	assertForeignPresent(t, canaries[1])

	tag := "garm-seedgate:" + randHex(t)
	buildSeedGateImage(t, root, tag)
	defer func() { _, _ = dockerTry("rmi", "-f", tag) }()

	// marker PRESENT (a path that always exists) → gate proceeds immediately.
	t.Run("marker_present_proceeds", func(t *testing.T) {
		out, err := dockerTry("run", "--rm",
			"-e", "GARM_EXTERNALS_SEEDED_MARKER=/etc/hostname",
			tag)
		if err != nil {
			t.Fatalf("[seed-gate] gate failed with the marker PRESENT: %v\n%s", err, out)
		}
		if !strings.Contains(out, "GATE_PASSED") {
			t.Errorf("[seed-gate] gate did not proceed with the marker present: %s", out)
		}
		if !strings.Contains(out, "fully seeded") {
			t.Errorf("[seed-gate] gate did not log seed completion: %s", out)
		}
		t.Logf("[seed-gate] marker present → runner proceeds")
	})

	// marker ABSENT with a short timeout → fail closed with a clear message.
	t.Run("marker_absent_fails_closed", func(t *testing.T) {
		out, err := dockerTry("run", "--rm",
			"-e", "GARM_EXTERNALS_SEEDED_MARKER=/nonexistent/.garm-seeded",
			"-e", "GARM_EXTERNALS_WAIT_SECONDS=2",
			tag)
		if err == nil {
			t.Fatalf("[seed-gate] gate PASSED with the marker ABSENT; want a fail-closed timeout. out=%s", out)
		}
		if strings.Contains(out, "GATE_PASSED") {
			t.Errorf("[seed-gate] the runner proceeded despite a missing marker: %s", out)
		}
		if !strings.Contains(out, "timed out waiting for the externals cache to be seeded") {
			t.Errorf("[seed-gate] fail-closed message missing/unclear: %s", out)
		}
		t.Logf("[seed-gate] marker absent → fail closed after the bounded timeout")
	})

	// env UNSET → the gate is a no-op (no externals mount to wait on).
	t.Run("env_unset_noop", func(t *testing.T) {
		out, err := dockerTry("run", "--rm", tag)
		if err != nil {
			t.Fatalf("[seed-gate] gate errored with the env UNSET (should be a no-op): %v\n%s", err, out)
		}
		if !strings.Contains(out, "GATE_PASSED") {
			t.Errorf("[seed-gate] gate did not no-op with the env unset: %s", out)
		}
		if strings.Contains(out, "waiting up to") {
			t.Errorf("[seed-gate] gate waited despite the env being unset: %s", out)
		}
		t.Logf("[seed-gate] env unset → no-op")
	})

	// The cases above call the gate themselves. These run the entrypoint as a runner
	// container does, so they fail if its main does not call the gate before run.sh.
	runEntrypoint := func(marker string) (string, error) {
		return dockerTry("run", "--rm", "--entrypoint", "/entrypoint.sh",
			"-e", "JIT_CONFIG_ENABLED=true",
			"-e", "GARM_EXTERNALS_SEEDED_MARKER="+marker,
			"-e", "GARM_EXTERNALS_WAIT_SECONDS=2",
			tag)
	}
	t.Run("entrypoint_marker_present_starts_runner", func(t *testing.T) {
		out, err := runEntrypoint("/etc/hostname")
		if err != nil || !strings.Contains(out, stubRunnerStarted+" FAKE-RUNNER-FILE") {
			t.Errorf("[seed-gate] the entrypoint did not start run.sh with the credentials (err %v):\n%s", err, out)
		}
	})
	t.Run("entrypoint_marker_absent_never_starts_runner", func(t *testing.T) {
		out, err := runEntrypoint("/nonexistent/.garm-seeded")
		if strings.Contains(out, stubRunnerStarted) {
			t.Errorf("[seed-gate] the entrypoint started run.sh without the seed marker:\n%s", out)
		}
		if err == nil || !strings.Contains(out, "timed out waiting for the externals cache to be seeded") {
			t.Errorf("[seed-gate] the entrypoint did not fail closed at the seed gate (err %v):\n%s", err, out)
		}
	})

	assertForeignPresent(t, canaries[0])
	assertForeignPresent(t, canaries[1])
}
