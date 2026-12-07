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
// system df output), ps (container IDs), info (the swarm state, "inactive" when
// absent) and inspect (one "id|digests|tags" line per image). tag and rmi edit
// inspect as Moby does (daemon/images/image_delete.go): a tag moves between images,
// removing a repository's last tag drops its digests, and an image left with no tag
// and no digest is deleted, so the script's verification pass sees the result. A file
// fail.<cmd> or fail.<cmd>.<subcmd> makes that command exit 1 with no output.
const stubDocker = `#!/bin/sh
S="$STUB_STATE"
echo "$*" >> "$S/calls"
TAG_AWK='BEGIN { OFS = "|" }
{ n = split($3, a, " "); s = ""
  for (i = 1; i <= n; i++) if (a[i] != t) s = s (s == "" ? "" : " ") a[i]
  if ($1 == id) s = s (s == "" ? "" : " ") t
  $3 = s; print }'
RMI_AWK='function repo(x) { sub(/:[^:\/]*$/, "", x); return x }
BEGIN { OFS = "|" }
$1 == r { next }
{ n = split($3, a, " "); s = ""; hit = 0
  for (i = 1; i <= n; i++) if (a[i] == r) hit = 1; else s = s (s == "" ? "" : " ") a[i]
  if (hit) {
    left = 0; m = split(s, b, " ")
    for (i = 1; i <= m; i++) if (repo(b[i]) == repo(r)) left = 1
    if (!left) {
      k = split($2, c, " "); d = ""
      for (i = 1; i <= k; i++) { y = c[i]; sub(/@.*/, "", y); if (y != repo(r)) d = d (d == "" ? "" : " ") c[i] }
      $2 = d
    }
    if ($2 == "" && s == "") next
  }
  $3 = s; print }'
[ -f "$S/fail.$1" ] && exit 1
[ -n "$2" ] && [ -f "$S/fail.$1.$2" ] && exit 1
case "$1" in
version|volume|network|builder|swarm|plugin) exit 0 ;;
system) cat "$S/df" ;;
ps) cat "$S/ps" 2>/dev/null ;;
rm) : > "$S/ps" ;;
info) if [ -f "$S/info" ]; then cat "$S/info"; else echo inactive; fi ;;
image)
  [ -f "$S/inspect" ] || exit 0
  case "$2" in
  ls) cut -d'|' -f1 "$S/inspect" ;;
  inspect) cat "$S/inspect" ;;
  esac ;;
tag)
  awk -F'|' -v id="$2" -v t="$3" "$TAG_AWK" "$S/inspect" > "$S/inspect.new"
  mv "$S/inspect.new" "$S/inspect" ;;
rmi)
  shift
  [ "$1" = -f ] && shift
  for r in "$@"; do
    awk -F'|' -v r="$r" "$RMI_AWK" "$S/inspect" > "$S/inspect.new"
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

// TestDindSlotScriptRemovesEveryJobVisibleTag covers tag shadowing: another
// repository's name, and a same-repository retag (postgres:16 as postgres:17), which
// Docker cannot tell from a pull. Every tag goes; each pulled image stays, with its
// digests, under its hold tags only.
func TestDindSlotScriptRemovesEveryJobVisibleTag(t *testing.T) {
	t.Parallel()
	const images = "sha256:pg16|postgres@sha256:old|postgres:16 postgres:17\n" +
		"sha256:pulled|reg.example/app@sha256:1 mirror.example/app@sha256:1|reg.example/app:1 reg.example/other:latest\n" +
		"sha256:forged|reg.example/app@sha256:2|reg.example/app:" + dindSlotHoldTagPrefix + "pulled\n" +
		"sha256:built||local/build:dev\n"
	want := map[string]string{
		"sha256:pg16":   "sha256:pg16|postgres@sha256:old|postgres:" + dindSlotHoldTagPrefix + "pg16",
		"sha256:pulled": "sha256:pulled|reg.example/app@sha256:1 mirror.example/app@sha256:1|reg.example/app:" + dindSlotHoldTagPrefix + "pulled mirror.example/app:" + dindSlotHoldTagPrefix + "pulled",
		// A hold tag naming another image is removed before any hold is added. Here it
		// was the image's last tag in its repository, so Docker deletes the image:
		// a lost cache entry, never a kept forgery.
		"sha256:forged": "",
	}
	for _, retain := range []string{"pulled", "all"} {
		t.Run(retain, func(t *testing.T) {
			t.Parallel()
			root, run, bin, state := scriptEnv(t)
			writeFile(t, filepath.Join(state, "inspect"), images, 0o644)
			r := runScript(t, scrubSpec(retain, false), root, run, bin, state)
			if r.code != DindSlotExitOK {
				t.Fatalf("exit = %d\n%s", r.code, r.out)
			}
			rows := map[string]string{}
			for _, row := range strings.Split(readFile(t, filepath.Join(state, "inspect")), "\n") {
				id, _, _ := strings.Cut(row, "|")
				rows[id] = row
			}
			for id, w := range want {
				if rows[id] != w {
					t.Errorf("image %s = %q, want %q", id, rows[id], w)
				}
			}
			// Untagged and without a digest, Docker deletes the built image; under
			// "all" its layers stay in the build cache.
			if _, ok := rows["sha256:built"]; ok {
				t.Errorf("a built image kept a reference: %q", rows["sha256:built"])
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

// dindSlotExitScrubFailed is the script's exit code for a failed scrub or cap, which
// makes the provider wipe the slot with a second helper.
const dindSlotExitScrubFailed = 23

// failingTool is a stub for a system tool the script runs, which always fails.
const failingTool = "#!/bin/sh\nexit 2\n"

// TestDindSlotScriptChecksEveryDockerQuery guards the fail-closed rule in the script's
// text: every docker query whose output the scrub trusts is checked, so a failure
// cannot read as an empty, clean result.
func TestDindSlotScriptChecksEveryDockerQuery(t *testing.T) {
	t.Parallel()
	script := DindSlotHelperScript(scrubSpec("pulled", true))
	queries := 0
	for _, line := range strings.Split(script, "\n") {
		if !strings.Contains(line, "=$(docker ") {
			continue
		}
		queries++
		if !strings.HasSuffix(strings.TrimSpace(line), "|| return 1") {
			t.Errorf("docker query is not checked: %q", strings.TrimSpace(line))
		}
	}
	if queries < 7 {
		t.Errorf("found %d docker queries, want at least 7", queries)
	}
	for _, want := range []string{
		`if ! have=$(head -n 1 "$MARKER"); then`,
		`elif ! entries=$(ls -A "$D"); then`,
		`act free_unknown; finish 23`,
		`usage || { act usage_unknown; return 1; }`,
		`[ -z "$left" ] || { act cap_prune_incomplete; return 1; }`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q", want)
		}
	}
}

func TestDindSlotScriptFailsClosedWhenADockerQueryFails(t *testing.T) {
	t.Parallel()
	const pulled = "sha256:a|reg.example/app@sha256:1|reg.example/app:1\n"
	for _, tc := range []struct {
		name    string
		fail    string // the stub state file that makes the query fail
		info    *string
		actions string
	}{
		{name: "image inspect", fail: "fail.image.inspect", actions: "scrub_failed"},
		{name: "image list", fail: "fail.image.ls", actions: "scrub_failed"},
		{name: "container list", fail: "fail.ps", actions: "scrub_failed"},
		{name: "plugin list", fail: "fail.plugin.ls", actions: "scrub_failed"},
		{name: "swarm state", fail: "fail.info", actions: "scrub_failed"},
		{name: "empty swarm state", info: new(string), actions: "scrub_failed"},
		{name: "usage", fail: "fail.system.df", actions: "usage_unknown,cap_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, run, bin, state := scriptEnv(t)
			writeFile(t, filepath.Join(state, "inspect"), pulled, 0o644)
			if tc.fail != "" {
				writeFile(t, filepath.Join(state, tc.fail), "", 0o644)
			}
			if tc.info != nil {
				writeFile(t, filepath.Join(state, "info"), *tc.info, 0o644)
			}
			r := runScript(t, scrubSpec("pulled", true), root, run, bin, state)
			if r.code != dindSlotExitScrubFailed || !strings.Contains(r.summary.Actions, tc.actions) {
				t.Fatalf("exit = %d, actions %q; want %d and %q\n%s", r.code, r.summary.Actions, dindSlotExitScrubFailed, tc.actions, r.out)
			}
			if got := readFile(t, filepath.Join(root, dindSlotAttemptsFile)); got != "1" {
				t.Errorf("attempts = %q, want 1 so the slot stays dirty", got)
			}
			if readFile(t, filepath.Join(root, dindSlotMarkerFile)) != "" {
				t.Error("a failed scrub wrote the marker")
			}
		})
	}
}

func TestDindSlotScriptFailsWhenTheCapPruneLeavesImages(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	// Already scrubbed, so only the cap's own prune calls rmi.
	writeFile(t, filepath.Join(state, "inspect"), "sha256:a|reg.example/app@sha256:1|reg.example/app:"+dindSlotHoldTagPrefix+"a\n", 0o644)
	writeFile(t, filepath.Join(state, "fail.rmi"), "", 0o644)
	s := scrubSpec("pulled", true)
	s.MaxBytes = 1 << 20
	r := runScript(t, s, root, run, bin, state)
	if r.code != dindSlotExitScrubFailed || !strings.Contains(r.summary.Actions, "cap_prune_incomplete") {
		t.Fatalf("exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
	}
}

func TestDindSlotScriptFailsWhenFreeSpaceIsUnknown(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(bin, "df"), failingTool, 0o755)
	s := scrubSpec("pulled", true)
	s.MinFreeBytes = 1 << 30
	r := runScript(t, s, root, run, bin, state)
	if r.code != dindSlotExitScrubFailed || !strings.Contains(r.summary.Actions, "free_unknown") {
		t.Fatalf("with min_free set: exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
	}

	root, run, bin, state = scriptEnv(t)
	writeFile(t, filepath.Join(bin, "df"), failingTool, 0o755)
	r = runScript(t, scrubSpec("pulled", true), root, run, bin, state)
	if r.code != DindSlotExitOK {
		t.Fatalf("with min_free off, an unknown free space must not fail: exit = %d\n%s", r.code, r.out)
	}
}

func TestDindSlotScriptTreatsAnUnreadableSlotAsForeign(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tool, reason string
		marker             bool
	}{
		{name: "data root not listable", tool: "ls", reason: "unlistable"},
		{name: "marker not readable", tool: "head", reason: "marker_unreadable", marker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, run, bin, state := scriptEnv(t)
			writeFile(t, filepath.Join(bin, tc.tool), failingTool, 0o755)
			writeFile(t, filepath.Join(root, "image-data"), "x", 0o644)
			if tc.marker {
				writeFile(t, filepath.Join(root, dindSlotMarkerFile), "engine=27.3 driver=overlay2\n", 0o644)
			}
			r := runScript(t, scrubSpec("pulled", false), root, run, bin, state)
			if r.code != DindSlotExitDeleteDeferred || !strings.Contains(r.summary.Actions, "wipe_deferred:"+tc.reason) {
				t.Fatalf("without the guard: exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
			}
			if readFile(t, filepath.Join(root, "image-data")) != "x" {
				t.Error("a deferred wipe deleted data")
			}
			r = runScript(t, scrubSpec("pulled", true), root, run, bin, state)
			if !strings.Contains(r.summary.Actions, "wipe:"+tc.reason) {
				t.Fatalf("with the guard: exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
			}
			if _, err := os.Stat(filepath.Join(root, "image-data")); !os.IsNotExist(err) {
				t.Error("an unreadable slot was not wiped")
			}
		})
	}
}

func TestDindSlotScriptUntrustedSlotIsWipedUnderTheGuard(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(root, dindSlotMarkerFile), "engine=27.3 driver=overlay2\n", 0o644)
	writeFile(t, filepath.Join(root, "image-data"), "x", 0o644)
	s := scrubSpec("pulled", false)
	s.Untrusted = true

	r := runScript(t, s, root, run, bin, state)
	if r.code != DindSlotExitDeleteDeferred || !strings.Contains(r.summary.Actions, "wipe_deferred:untrusted") {
		t.Fatalf("without the guard: exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
	}
	if readFile(t, filepath.Join(root, "image-data")) != "x" {
		t.Error("a deferred wipe deleted data")
	}

	s.AllowDelete = true
	r = runScript(t, s, root, run, bin, state)
	if r.code != DindSlotExitOK || !strings.Contains(r.summary.Actions, "wipe:untrusted") {
		t.Fatalf("with the guard: exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
	}
	if _, err := os.Stat(filepath.Join(root, "image-data")); !os.IsNotExist(err) {
		t.Error("an untrusted slot was not wiped")
	}
	if got := readFile(t, filepath.Join(root, dindSlotAttemptsFile)); got != "1" {
		t.Errorf("attempts = %q, want 1: an untrusted slot is not a failed one", got)
	}
}

// TestDindSlotScriptUntrustedEmptySlotNeedsNoWipe: a fresh or GC-wiped slot has no
// trusted record, but nothing to carry forward either, so it needs no burst guard.
// Any entry, even only the slot's own bookkeeping, still needs the wipe.
func TestDindSlotScriptUntrustedEmptySlotNeedsNoWipe(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		files    []string
		wantCode int
		wantAct  string
	}{
		{name: "empty data root", wantCode: DindSlotExitOK},
		{name: "bookkeeping only", files: []string{dindSlotMarkerFile}, wantCode: DindSlotExitDeleteDeferred, wantAct: "wipe_deferred:untrusted"},
		{name: "hidden entry", files: []string{".x"}, wantCode: DindSlotExitDeleteDeferred, wantAct: "wipe_deferred:untrusted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root, run, bin, state := scriptEnv(t)
			for _, f := range tt.files {
				writeFile(t, filepath.Join(root, f), "engine=27.3 driver=overlay2\n", 0o644)
			}
			s := scrubSpec("pulled", false)
			s.Untrusted = true
			r := runScript(t, s, root, run, bin, state)
			if r.code != tt.wantCode {
				t.Fatalf("exit = %d, want %d; actions %q\n%s", r.code, tt.wantCode, r.summary.Actions, r.out)
			}
			if tt.wantAct != "" && !strings.Contains(r.summary.Actions, tt.wantAct) {
				t.Errorf("actions = %q, want %s", r.summary.Actions, tt.wantAct)
			}
			if tt.wantAct == "" && strings.Contains(r.summary.Actions, "wipe") {
				t.Errorf("actions = %q, want no wipe of an empty data root", r.summary.Actions)
			}
		})
	}
}

func TestDindSlotScriptTrustedSlotIsKept(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(root, dindSlotMarkerFile), "engine=27.3 driver=overlay2\n", 0o644)
	writeFile(t, filepath.Join(root, "image-data"), "x", 0o644)
	r := runScript(t, scrubSpec("pulled", true), root, run, bin, state)
	if r.code != DindSlotExitOK || strings.Contains(r.summary.Actions, "wipe") {
		t.Fatalf("exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
	}
	if readFile(t, filepath.Join(root, "image-data")) != "x" {
		t.Error("a trusted slot lost its data")
	}
}

func TestDindSlotScriptKeepsAnEmptySlotWithoutAWipe(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	r := runScript(t, scrubSpec("pulled", true), root, run, bin, state)
	if r.code != DindSlotExitOK || strings.Contains(r.summary.Actions, "wipe") {
		t.Fatalf("exit = %d, actions %q; an empty data root needs no wipe\n%s", r.code, r.summary.Actions, r.out)
	}
}

// TestDindSlotScriptLeavesTheSwarmBeforePruningNetworks: a job that ran `docker swarm
// init` leaves docker_gwbridge in use until the node leaves the swarm, so a network
// prune that runs first cannot remove it and the bridge carries into the next job.
func TestDindSlotScriptLeavesTheSwarmBeforePruningNetworks(t *testing.T) {
	t.Parallel()
	root, run, bin, state := scriptEnv(t)
	writeFile(t, filepath.Join(state, "info"), "active\n", 0o644)
	r := runScript(t, scrubSpec("pulled", true), root, run, bin, state)
	if r.code != DindSlotExitOK || !strings.Contains(r.summary.Actions, "swarm_leave") {
		t.Fatalf("exit = %d, actions %q\n%s", r.code, r.summary.Actions, r.out)
	}
	calls := readFile(t, filepath.Join(state, "calls"))
	leave, prune := strings.Index(calls, "swarm leave --force"), strings.LastIndex(calls, "network prune -f")
	if leave < 0 || prune < 0 || prune < leave {
		t.Fatalf("network prune must run after swarm leave; calls:\n%s", calls)
	}
}
