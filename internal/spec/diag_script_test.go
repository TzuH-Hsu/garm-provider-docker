package spec

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runDiagPrune runs the prune script for retentionDays against dir with the host's find.
func runDiagPrune(t *testing.T, dir string, retentionDays int) {
	t.Helper()
	script := strings.ReplaceAll(diagPruneScript(retentionDays), diagPruneMountDir, dir)
	if out, err := exec.Command("/bin/sh", "-ec", script).CombinedOutput(); err != nil {
		t.Fatalf("prune script failed: %v\n%s\nscript: %s", err, out, script)
	}
}

// seedDiagDir fills a directory with the entries a job can leave in its diag volume.
func seedDiagDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := time.Now().AddDate(0, 0, -30)
	future := time.Now().AddDate(70, 0, 0)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	for _, d := range []string{"pages", "blocks", "olddirs/a/b", "oldfull", "mixed"} {
		must(os.MkdirAll(path(d), 0o755))
	}
	for name, mtime := range map[string]time.Time{
		"old.log": old, "recent.log": time.Now(), "future.log": future,
		"pages/old_1.log": old, "oldfull/old.log": old, "mixed/old.log": old, "mixed/recent.log": time.Now(),
		"odd\nname": old,
	} {
		must(os.WriteFile(path(name), []byte("x"), 0o600))
		must(os.Chtimes(path(name), mtime, mtime))
	}
	must(syscall.Mkfifo(path("oldfifo"), 0o600))
	must(os.Chtimes(path("oldfifo"), old, old))
	must(os.Symlink("/etc", path("link")))
	for _, d := range []string{"olddirs/a/b", "olddirs/a", "olddirs", "oldfull", "mixed", "pages", "blocks"} {
		must(os.Chtimes(path(d), old, old))
	}
	return dir
}

// diagEntries lists everything below dir, sorted.
func diagEntries(t *testing.T, dir string) []string {
	t.Helper()
	var got []string
	err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err == nil && p != dir {
			got = append(got, strings.TrimPrefix(p, dir+"/"))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	return got
}

func TestDiagPruneScriptWithARetention(t *testing.T) {
	dir := seedDiagDir(t)
	runDiagPrune(t, dir, 7)
	// future.log and link stay for now: their change time, which decides next to the
	// modification time, is the moment the test made them.
	want := []string{"blocks", "future.log", "link", "mixed", "mixed/recent.log", "pages", "recent.log"}
	if got := diagEntries(t, dir); !slices.Equal(got, want) {
		t.Errorf("after the prune = %q, want %q", got, want)
	}
}

func TestDiagPruneScriptWithZeroRetentionDeletesEverything(t *testing.T) {
	dir := seedDiagDir(t)
	runDiagPrune(t, dir, 0)
	// The runner's own two directories stay: it creates them once at start and writes
	// to them later, so removing one would fail a running job.
	want := []string{"blocks", "pages"}
	if got := diagEntries(t, dir); !slices.Equal(got, want) {
		t.Errorf("after the prune = %q, want %q", got, want)
	}
}

// A job can set any modification time, but not the change time, so either one past the
// window is enough to delete an entry.
func TestDiagPruneScriptAlsoDecidesByChangeTime(t *testing.T) {
	if s := diagPruneScript(7); !strings.Contains(s, `\( -mmin +10080 -o -cmin +10080 \)`) {
		t.Errorf("script does not test the change time: %s", s)
	}
}

// The runner keeps a step's output in pages and blocks until it has uploaded it. Deleting
// it there loses the log of a running job, so no retention may take a file from these two
// directories while a job that wrote it can still run.
func TestDiagPruneScriptKeepsTheLogsOfRunningJobs(t *testing.T) {
	limit := diagRunnerDirsMinDays * 24 * time.Hour
	if limit <= 5*24*time.Hour {
		t.Fatalf("files are kept for %v, but a job can run for 5 days", limit)
	}
	// Only the modification time can be set here; the change time is now.
	files := map[string]struct {
		age  time.Duration
		kept bool
	}{
		"pages/quiet_1.log":     {limit - time.Hour, true},
		"blocks/quiet_1.1":      {limit - time.Hour, true},
		"blocks/nested/quiet.1": {limit - time.Hour, true},
		"pages/ended_1.log":     {limit + time.Hour, false},
		"blocks/ended_1.1":      {limit + time.Hour, false},
		// Only the runner's own two directories are special.
		"pages2/quiet_1.log":    {limit - time.Hour, false},
		"other/pages/quiet.log": {limit - time.Hour, false},
	}
	for days := range diagRunnerDirsMinDays {
		dir := t.TempDir()
		for name, f := range files {
			p := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			mtime := time.Now().Add(-f.age)
			if err := os.Chtimes(p, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
		runDiagPrune(t, dir, days)
		got := diagEntries(t, dir)
		for name, f := range files {
			if kept := slices.Contains(got, name); kept != f.kept {
				t.Errorf("retention %d: %s, %v old, kept = %v, want %v", days, name, f.age, kept, f.kept)
			}
		}
		if s := diagPruneScript(days); !strings.Contains(s, "-cmin +8640") {
			t.Errorf("retention %d: the script does not test the change time there: %s", days, s)
		}
	}
}
