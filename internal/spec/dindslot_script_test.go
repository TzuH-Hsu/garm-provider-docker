package spec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The slot helper script is run here against stub docker and dockerd binaries and a
// temporary data root, so its decisions (dirty, quarantine, marker, tag shadowing,
// retain modes, cap, low free space) are tested without a daemon.

const stubDockerd = `#!/bin/sh
[ "$1" = --version ] && { echo "Docker version 27.3.1, build abcdef"; exit 0; }
exec sleep 60
`

// stubDocker answers the commands the script runs from files in $STUB_STATE: df (the
// system df output), ps (container IDs) and inspect (one "id|digests|tags" line per
// image). rmi edits inspect, so the script's verification pass sees the result.
const stubDocker = `#!/bin/sh
S="$STUB_STATE"
echo "$*" >> "$S/calls"
case "$1" in
version|volume|network|builder|swarm|plugin) exit 0 ;;
system) cat "$S/df" ;;
ps) cat "$S/ps" 2>/dev/null ;;
rm) : > "$S/ps" ;;
info) echo inactive ;;
image)
  [ -f "$S/inspect" ] || exit 0
  case "$2" in
  ls) cut -d'|' -f1 "$S/inspect" ;;
  inspect) cat "$S/inspect" ;;
  esac ;;
rmi)
  shift
  [ "$1" = -f ] && shift
  for r in "$@"; do
    awk -F'|' -v r="$r" 'BEGIN { OFS = "|" } $1 == r { next } { n = split($3, a, " "); s = ""; for (i = 1; i <= n; i++) if (a[i] != r) s = s (s == "" ? "" : " ") a[i]; $3 = s; print }' "$S/inspect" > "$S/inspect.new"
    mv "$S/inspect.new" "$S/inspect"
  done ;;
esac
exit 0
`

type scriptRun struct {
	code    int
	summary DindSlotSummary
	out     string
}

// scriptEnv prepares a data root, a run dir, stub binaries and the stub state.
func scriptEnv(t *testing.T) (root, run, bin, state string) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	root, run, bin, state = filepath.Join(dir, "root"), filepath.Join(dir, "run"), filepath.Join(dir, "bin"), filepath.Join(dir, "state")
	for _, d := range []string{root, bin, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(bin, "dockerd"), stubDockerd, 0o755)
	writeFile(t, filepath.Join(bin, "docker"), stubDocker, 0o755)
	writeFile(t, filepath.Join(state, "df"), "1.5GB Images\n0B Containers\n200MB Build Cache\n", 0o644)
	return root, run, bin, state
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func runScript(t *testing.T, s DindSlotHelperSpec, root, run, bin, state string) scriptRun {
	t.Helper()
	script := DindSlotHelperScript(s)
	script = strings.Replace(script, "D="+DindStateDir+"\n", "D="+root+"\n", 1)
	script = strings.Replace(script, "RUN="+dindSlotHelperSocketDir+"\n", "RUN="+run+"\n", 1)
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "STUB_STATE="+state)
	outB, err := cmd.CombinedOutput()
	r := scriptRun{out: string(outB)}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		r.code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("script did not run: %v", err)
	}
	sum, err := ParseDindSlotSummary(r.out)
	if err != nil {
		t.Fatalf("no summary in output:\n%s", r.out)
	}
	r.summary = sum
	return r
}

func scrubSpec(retain string, allow bool) DindSlotHelperSpec {
	s := validHelperSpec()
	s.Retain = retain
	s.AllowDelete = allow
	s.MaxBytes = 10 << 30
	s.TimeoutSeconds = 40
	return s
}

func TestDindSlotScriptSyntax(t *testing.T) {
	t.Parallel()
	for _, sh := range []string{"sh", "dash", "bash"} {
		if _, err := exec.LookPath(sh); err != nil {
			continue
		}
		for _, mode := range []DindSlotHelperMode{DindSlotModeScrub, DindSlotModeWipe, DindSlotModeGCWipe} {
			s := validHelperSpec()
			s.Mode = mode
			if out, err := exec.Command(sh, "-n", "-c", DindSlotHelperScript(s)).CombinedOutput(); err != nil {
				t.Errorf("%s -n rejects the %s script: %v\n%s", sh, mode, err, out)
			}
		}
	}
}

func TestDindSlotScriptFreshSlotIsScrubbedAndMarked(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	r := runScript(t, scrubSpec("pulled", false), root, run, bin, state)
	if r.code != DindSlotExitOK {
		t.Fatalf("exit = %d, want 0\n%s", r.code, r.out)
	}
	if got := readFile(t, filepath.Join(root, dindSlotMarkerFile)); got != "engine=27.3 driver=overlay2" {
		t.Errorf("marker = %q", got)
	}
	if got := readFile(t, filepath.Join(root, dindSlotAttemptsFile)); got != "1" {
		t.Errorf("attempts = %q, want 1 until the sidecar confirms", got)
	}
	if got := readFile(t, filepath.Join(root, dindSlotUsageFile)); got != "1700000000" {
		t.Errorf("usage = %q, want images plus build cache", got)
	}
	if r.summary.ImagesBefore != 1500000000 || r.summary.BuildCacheBefore != 200000000 {
		t.Errorf("summary = %+v", r.summary)
	}
	if !strings.Contains(readFile(t, filepath.Join(state, "calls")), "builder prune -af") {
		t.Error("retain=pulled did not prune the build cache")
	}
}

func TestDindSlotScriptQuarantinesAfterTwoFailures(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(root, dindSlotAttemptsFile), "2\n", 0o644)
	writeFile(t, filepath.Join(root, "image-data"), "x", 0o644)
	r := runScript(t, scrubSpec("pulled", true), root, run, bin, state)
	if r.code != DindSlotExitQuarantined {
		t.Fatalf("exit = %d, want %d\n%s", r.code, DindSlotExitQuarantined, r.out)
	}
	if readFile(t, filepath.Join(root, "image-data")) != "x" {
		t.Error("a quarantined slot was modified")
	}
}

func TestDindSlotScriptDirtySlotNeedsTheBurstGuard(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(root, dindSlotAttemptsFile), "1\n", 0o644)
	writeFile(t, filepath.Join(root, "image-data"), "x", 0o644)

	r := runScript(t, scrubSpec("pulled", false), root, run, bin, state)
	if r.code != DindSlotExitDeleteDeferred || readFile(t, filepath.Join(root, "image-data")) != "x" {
		t.Fatalf("without the guard: exit = %d, want %d and nothing deleted\n%s", r.code, DindSlotExitDeleteDeferred, r.out)
	}

	r = runScript(t, scrubSpec("pulled", true), root, run, bin, state)
	if r.code != DindSlotExitOK || !strings.Contains(r.summary.Actions, "wipe:dirty") {
		t.Fatalf("with the guard: exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
	}
	if _, err := os.Stat(filepath.Join(root, "image-data")); !os.IsNotExist(err) {
		t.Error("a dirty slot was not wiped")
	}
	if got := readFile(t, filepath.Join(root, dindSlotAttemptsFile)); got != "2" {
		t.Errorf("attempts = %q, want 2 so a second failure quarantines", got)
	}
}

func TestDindSlotScriptWipesOnMarkerMismatch(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(root, dindSlotMarkerFile), "engine=26.1 driver=overlay2\n", 0o644)
	writeFile(t, filepath.Join(root, ".hidden"), "x", 0o644)
	r := runScript(t, scrubSpec("pulled", true), root, run, bin, state)
	if r.code != DindSlotExitOK || !strings.Contains(r.summary.Actions, "wipe:marker_mismatch") {
		t.Fatalf("exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
	}
	if _, err := os.Stat(filepath.Join(root, ".hidden")); !os.IsNotExist(err) {
		t.Error("a dotfile survived the wipe")
	}
}

func TestDindSlotScriptUntagsShadowingTagsUnderBothModes(t *testing.T) {
	t.Parallel()
	const images = "sha256:pulled|reg.example/app@sha256:1|reg.example/app:1 reg.example/other:latest\n" +
		"sha256:built||local/build:dev\n"
	for _, retain := range []string{"pulled", "all"} {
		t.Run(retain, func(t *testing.T) {
			t.Parallel()
			root, run, bin, state := scriptEnv(t)
			writeFile(t, filepath.Join(state, "inspect"), images, 0o644)
			r := runScript(t, scrubSpec(retain, false), root, run, bin, state)
			if r.code != DindSlotExitOK {
				t.Fatalf("exit = %d\n%s", r.code, r.out)
			}
			left := readFile(t, filepath.Join(state, "inspect"))
			if !strings.Contains(left, "sha256:pulled|reg.example/app@sha256:1|reg.example/app:1") || strings.Contains(left, "reg.example/other") {
				t.Errorf("pulled image state = %q, want its own tag kept and the shadow tag removed", left)
			}
			built := strings.Contains(left, "sha256:built")
			if retain == "pulled" && built {
				t.Errorf("retain=pulled kept a built image: %q", left)
			}
			if retain == "all" && (!built || strings.Contains(left, "local/build:dev")) {
				t.Errorf("retain=all must keep the built image by ID and remove its tag: %q", left)
			}
		})
	}
}

func TestDindSlotScriptCapNeedsTheBurstGuard(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(state, "inspect"), "sha256:a|reg.example/app@sha256:1|reg.example/app:1\n", 0o644)
	s := scrubSpec("all", false)
	s.MaxBytes = 1 << 20
	r := runScript(t, s, root, run, bin, state)
	if r.code != DindSlotExitOK || !strings.Contains(r.summary.Actions, "cap_deferred") {
		t.Fatalf("without the guard: exit = %d, actions %q", r.code, r.summary.Actions)
	}
	s.AllowDelete = true
	r = runScript(t, s, root, run, bin, state)
	if r.code != DindSlotExitOK || !strings.Contains(r.summary.Actions, "build_cache_trim") || !strings.Contains(r.summary.Actions, "cap_prune") {
		t.Fatalf("with the guard: exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
	}
}

func TestDindSlotScriptLowFreeSpaceWipes(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(root, "image-data"), "x", 0o644)
	writeFile(t, filepath.Join(root, dindSlotMarkerFile), "engine=27.3 driver=overlay2\n", 0o644)
	s := scrubSpec("pulled", true)
	s.MinFreeBytes = 1 << 62
	r := runScript(t, s, root, run, bin, state)
	if r.code != DindSlotExitOK || r.summary.LowFree != 1 || !strings.Contains(r.summary.Actions, "wipe:low_free") {
		t.Fatalf("exit = %d, summary %+v\n%s", r.code, r.summary, r.out)
	}
	if _, err := os.Stat(filepath.Join(root, "image-data")); !os.IsNotExist(err) {
		t.Error("low free space did not wipe the slot")
	}
}

func TestDindSlotScriptGCWipeEmptiesAndClearsQuarantine(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(root, dindSlotAttemptsFile), "2\n", 0o644)
	writeFile(t, filepath.Join(root, dindSlotMarkerFile), "engine=27.3 driver=overlay2\n", 0o644)
	writeFile(t, filepath.Join(root, "image-data"), "x", 0o644)
	s := scrubSpec("pulled", true)
	s.Mode = DindSlotModeGCWipe
	r := runScript(t, s, root, run, bin, state)
	if r.code != DindSlotExitOK {
		t.Fatalf("exit = %d\n%s", r.code, r.out)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Errorf("gcwipe left %d entries", len(entries))
	}
}
