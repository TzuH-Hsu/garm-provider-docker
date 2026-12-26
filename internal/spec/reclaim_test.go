package spec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/mount"
)

func wipeSpec(kind CacheKind) VolumeWipeContainerSpec {
	return VolumeWipeContainerSpec{
		Image: "runner@sha256:abc", VolumeName: "garm-toolcache-x", Kind: kind, TombstoneID: "fake-12",
		Labels: map[string]string{LabelRole: RoleCacheHelper}, Timeout: 300 * time.Second,
	}
}

func TestBuildVolumeWipeContainer(t *testing.T) {
	cfg, host, err := BuildVolumeWipeContainer(wipeSpec(CacheKindExternals))
	if err != nil {
		t.Fatal(err)
	}
	if host.NetworkMode != "none" {
		t.Errorf("network mode = %q, want none", host.NetworkMode)
	}
	want := []mount.Mount{{Type: mount.TypeVolume, Source: "garm-toolcache-x", Target: wipeMountDir}}
	if !slices.Equal(host.Mounts, want) {
		t.Errorf("mounts = %+v, want only the target volume", host.Mounts)
	}
	if host.Privileged || len(host.Binds) > 0 {
		t.Error("the wipe helper must not be privileged or bind anything")
	}
	ep := cfg.Entrypoint
	if len(ep) != 8 || ep[0] != "/bin/sh" || ep[2] != wipeOuterScript || ep[4] != "externals" || ep[5] != "fake-12" || ep[6] != "300" || ep[7] != wipeScript {
		t.Errorf("entrypoint = %q", ep)
	}
	if cfg.Labels[LabelRole] != RoleCacheHelper {
		t.Error("the helper must carry the labels it was given")
	}
	if cfg.User != wipeHelperUser {
		t.Errorf("user = %q, want %q: an image with a non-root USER cannot delete Go's read-only module directories", cfg.User, wipeHelperUser)
	}
}

func TestBuildVolumeWipeContainerRejects(t *testing.T) {
	for name, mut := range map[string]func(*VolumeWipeContainerSpec){
		"dind state kind":  func(s *VolumeWipeContainerSpec) { s.Kind = CacheKindDindState },
		"diag kind":        func(s *VolumeWipeContainerSpec) { s.Kind = CacheKindDiagLogs },
		"empty kind":       func(s *VolumeWipeContainerSpec) { s.Kind = "" },
		"shell in the ID":  func(s *VolumeWipeContainerSpec) { s.TombstoneID = "x; rm -rf /" },
		"path in the ID":   func(s *VolumeWipeContainerSpec) { s.TombstoneID = "../x" },
		"empty ID":         func(s *VolumeWipeContainerSpec) { s.TombstoneID = "" },
		"no timeout":       func(s *VolumeWipeContainerSpec) { s.Timeout = 0 },
		"sub-second limit": func(s *VolumeWipeContainerSpec) { s.Timeout = time.Millisecond },
	} {
		t.Run(name, func(t *testing.T) {
			s := wipeSpec(CacheKindToolcache)
			mut(&s)
			if _, _, err := BuildVolumeWipeContainer(s); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestWipeScriptSyntax(t *testing.T) {
	t.Parallel()
	for _, sh := range []string{"sh", "dash", "bash"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		for name, script := range map[string]string{"outer": wipeOuterScript, "wipe": wipeScript} {
			if out, err := exec.Command(sh, "-n", "-c", script).CombinedOutput(); err != nil {
				t.Errorf("%s -n rejects the %s script: %v\n%s", sh, name, err, out)
			}
		}
	}
}

// runWipe runs the wipe script against dir in place of the volume.
func runWipe(t *testing.T, dir string, kind CacheKind, id string) int {
	t.Helper()
	script := strings.ReplaceAll(wipeScript, wipeMountDir, dir)
	out, err := exec.Command("/bin/sh", "-c", script, "garm-wipe", string(kind), id).CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		t.Logf("wipe output: %s", out)
		return ee.ExitCode()
	default:
		t.Fatalf("run wipe: %v\n%s", err, out)
		return -1
	}
}

func writeTree(t *testing.T, dir string, files ...string) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestWipeScriptEmptiesAToolcacheVolume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTree(t, dir, "node/20.1.0/x64/bin/node", "node/20.1.0/x64.complete", ".hidden", "..odd", "-dash",
		wipeTrashDir+"/old-wipe/leftover")
	if err := os.Symlink("/nonexistent", filepath.Join(dir, "dangling")); err != nil {
		t.Fatal(err)
	}
	if code := runWipe(t, dir, CacheKindToolcache, "fake-1"); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	if got := entries(t, dir); len(got) != 0 {
		t.Fatalf("volume after the wipe = %v, want empty (the trash of an earlier wipe too)", got)
	}
}

func TestWipeScriptAbortsBeforeMovingWhenTheTrashCannotBeMade(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTree(t, dir, "keep")
	// A file where the wipe's own directory goes makes mkdir -p fail before any rename.
	writeTree(t, dir, filepath.Join(wipeTrashDir, "fake-1"))
	if code := runWipe(t, dir, CacheKindPnpm, "fake-1"); code != WipeExitAborted {
		t.Fatalf("exit = %d, want %d", code, WipeExitAborted)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep")); err != nil {
		t.Fatal("an aborted wipe must leave every entry in place")
	}
}

// A job can write a cache volume, so it can leave anything at the names the script uses.
func TestWipeScriptEmptiesAVolumeWithPlantedNames(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	writeTree(t, outside, "keep")
	for name, plant := range map[string]func(path string) error{
		"file":             func(p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
		"symlink":          func(p string) error { return os.Symlink(outside, p) },
		"dangling symlink": func(p string) error { return os.Symlink(filepath.Join(outside, "none"), p) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTree(t, dir, "data", filepath.Join(externalsSeedLockBasename, "hidden"))
			if err := plant(filepath.Join(dir, wipeTrashDir)); err != nil {
				t.Fatal(err)
			}
			if code := runWipe(t, dir, CacheKindDeps, "fake-1"); code != 0 {
				t.Fatalf("exit = %d, want 0", code)
			}
			if left := entries(t, dir); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
			if got := entries(t, outside); len(got) != 1 {
				t.Errorf("the symlink's target holds %v, want only its own file", got)
			}
		})
	}
}

func TestWipeScriptExternalsKeepsTheLockAndWritesTheIDLast(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock is not installed")
	}
	dir := t.TempDir()
	writeTree(t, dir, externalsSeededMarkerBasename, "bin/Runner.Listener", "node20/bin/node", externalsSeedLockBasename)
	if code := runWipe(t, dir, CacheKindExternals, "fake-7"); code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	got := entries(t, dir)
	slices.Sort(got)
	want := []string{externalsWipeIDBasename, externalsSeedLockBasename}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("volume after the wipe = %v, want %v", got, want)
	}
	id, err := os.ReadFile(filepath.Join(dir, externalsWipeIDBasename))
	if err != nil || string(id) != "fake-7\n" {
		t.Fatalf("wipe ID = %q, %v", id, err)
	}
}

func TestWipeOuterScriptAbortsWithoutItsTools(t *testing.T) {
	t.Parallel()
	empty := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", wipeOuterScript, "garm-wipe", "toolcache", "fake-1", "300", "exit 0")
	cmd.Env = []string{"PATH=" + empty}
	err := cmd.Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != WipeExitAborted {
		t.Fatalf("outer script without timeout/mv/rm/mkdir: %v, want exit %d", err, WipeExitAborted)
	}
}

func TestParseSeedWipeID(t *testing.T) {
	tests := map[string]string{
		"":                           "",
		"seeded\n":                   "",
		SeedWipeIDPrefix + "abc\n":   "abc",
		SeedWipeIDPrefix + "abc\r\n": "abc",
		"x\n" + SeedWipeIDPrefix + "a\n" + SeedWipeIDPrefix + "b\n": "b",
		"prefix " + SeedWipeIDPrefix + "abc":                        "",
	}
	for in, want := range tests {
		if got := ParseSeedWipeID(in); got != want {
			t.Errorf("ParseSeedWipeID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExternalsSeedPrintsTheWipeIDUnderItsLock(t *testing.T) {
	cfg, host := BuildExternalsSeedContainer(ExternalsSeedContainerSpec{Image: "runner@sha256:abc", VolumeName: "garm-externals-x"})
	if host.LogConfig.Type != HelperLogDriver {
		t.Errorf("seed helper log driver = %q, want %q so its stdout can be read back", host.LogConfig.Type, HelperLogDriver)
	}
	script := strings.Join(cfg.Entrypoint, "\n")
	lock := strings.Index(script, "flock")
	printAt := strings.Index(script, SeedWipeIDPrefix)
	if lock < 0 || printAt < 0 || printAt < lock {
		t.Fatalf("the seed must print the wipe ID after taking its lock:\n%s", script)
	}
}
