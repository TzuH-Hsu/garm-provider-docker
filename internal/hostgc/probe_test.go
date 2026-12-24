package hostgc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
)

const gib = int64(1) << 30

func testHostGC(layer string) config.HostGC {
	return config.HostGC{
		Mode: config.HostGCModeLog, SoftFreePercent: 20, SoftFreeCapGiB: 50, HardFreePercent: 10, HardFreeCapGiB: 20,
		SoftFreeInodesPercent: 10, HardFreeInodesPercent: 5, LayerFilesystem: layer,
	}
}

// reading is a 100 GiB filesystem with freeGiB free and plenty of inodes.
func reading(path, fsid string, freeGiB int64) FSReading {
	return FSReading{Path: path, FSID: fsid, BlockSize: 4096, Blocks: 100 * gib / 4096, Avail: freeGiB * gib / 4096, Files: 1000, FreeFiles: 900}
}

func TestParseProbe(t *testing.T) {
	out := "/ abc 4096 1000 500 100 50\n/garm-gc-probe abc 4096 1000 500 100 50\n"
	p, err := ParseProbe(out)
	if err != nil || p.Root.FSID != "abc" || p.Volume.Path != ProbeMountDir || p.Volume.FreeBytes() != 500*4096 || !p.OneFilesystem {
		t.Fatalf("parse: %+v %v", p, err)
	}
	for _, bad := range []string{
		"", "/ abc 4096 1000 500 100 50", "/ abc 4096 1000 x 100 50\n/garm-gc-probe abc 4096 1000 500 100 50",
		"/ abc 4096 1000 2000 100 50\n/garm-gc-probe abc 4096 1000 500 100 50",
		"/ abc 0 1000 500 100 50\n/garm-gc-probe abc 4096 1000 500 100 50",
	} {
		if _, err := ParseProbe(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

// TestParseProbeCapturedOutputs reads outputs of ProbeScript captured from Docker
// Engine 29.10 on Linux 7.0, with loopback filesystems under the data root and
// containerd's root.
func TestParseProbeCapturedOutputs(t *testing.T) {
	tests := []struct {
		file string
		want bool
	}{
		{"overlay2-xfs-one-disk", true},
		{"overlay2-xfs-one-disk-busy", true},
		{"overlay2-ext4-one-disk", true},
		{"containerd-xfs-one-disk", true},
		{"containerd-ext4-one-disk", true},
		{"vfs-ext4-one-disk", true},
		{"overlay2-xfs-two-disks", false},
		{"containerd-ext4-two-disks", false},
		{"containerd-ext4-two-disks-busy", false},
		// One disk, but the helper can write nothing, so nothing is proven.
		{"containerd-ext4-one-disk-full", false},
		// One pool, but btrfs shows a write in its counters only after a commit.
		{"containerd-btrfs-subvolumes", false},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			out, err := os.ReadFile(filepath.Join("testdata", "probe", tt.file+".txt"))
			if err != nil {
				t.Fatal(err)
			}
			p, err := ParseProbe(string(out))
			if err != nil {
				t.Fatal(err)
			}
			if p.OneFilesystem != tt.want {
				t.Fatalf("one filesystem: got %v want %v", p.OneFilesystem, tt.want)
			}
		})
	}
}

func TestParseProbeOneFilesystemNeedsCountersThatMoveTogether(t *testing.T) {
	// pair is both readings, with IDs that never match, as overlay reports them.
	pair := func(rootBlocks, rootAvail, rootInodes, volAvail, volInodes int) string {
		return fmt.Sprintf("/ a 4096 %d %d 1000 %d\n%s b 4096 1000 %d 1000 %d\n", rootBlocks, rootAvail, rootInodes, ProbeMountDir, volAvail, volInodes)
	}
	tests := []struct {
		name string
		out  string
		want bool
	}{
		{"one pair of equal counters", pair(1000, 500, 90, 500, 90), false},
		{"equal counters that never move", strings.Repeat(pair(1000, 500, 90, 500, 90), 9), false},
		{"identical disks, only / moves", pair(1000, 500, 90, 500, 90) + pair(1000, 499, 89, 500, 90) + pair(1000, 498, 88, 500, 90), false},
		{"a quota on /", pair(200, 150, 90, 500, 90) + pair(200, 149, 89, 499, 89), false},
		{"inodes move together", pair(1000, 500, 90, 500, 90) + pair(1000, 500, 89, 500, 89), true},
		{"blocks move together", pair(1000, 500, 0, 500, 0) + pair(1000, 499, 0, 499, 0), true},
		{"other writers split some pairs", pair(1000, 500, 90, 497, 90) + pair(1000, 496, 89, 496, 89) + pair(1000, 480, 88, 470, 88) + pair(1000, 460, 87, 460, 87), true},
		{"an ID of 0 is no ID", strings.NewReplacer(" a ", " 0 ", " b ", " 0 ").Replace(pair(1000, 500, 90, 300, 70)), false},
		{"a cut last line", pair(1000, 500, 90, 500, 90) + pair(1000, 499, 89, 499, 89) + "/ a 40", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := ParseProbe(tt.out)
			if err != nil {
				t.Fatal(err)
			}
			if p.OneFilesystem != tt.want {
				t.Fatalf("got %v want %v", p.OneFilesystem, tt.want)
			}
		})
	}
}

// TestProbeScriptSurvivesAFullLayer runs the script with a mktemp that fails: the
// first readings must still come out, and the exit code must be 0.
func TestProbeScriptSurvivesAFullLayer(t *testing.T) {
	stat := "stat() { echo '/ a 4096 1000 0 1000 0'; echo '" + ProbeMountDir + " b 4096 1000 0 1000 0'; }\n"
	for name, stub := range map[string]string{
		"mktemp fails": "mktemp() { return 1; }\n",
		"mkdir fails":  "mktemp() { echo /nonexistent; }\nmkdir() { return 1; }\n",
	} {
		out, err := exec.Command("/bin/sh", "-c", stat+stub+ProbeScript).Output()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if p, err := ParseProbe(string(out)); err != nil || p.OneFilesystem {
			t.Fatalf("%s: %+v %v", name, p, err)
		}
	}
	if err := exec.Command("/bin/sh", "-c", "stat() { return 1; }\n"+ProbeScript).Run(); err == nil {
		t.Fatal("a failed first reading must fail the helper")
	}
}

func TestFilesystemLevelThresholdsAndHysteresis(t *testing.T) {
	h := testHostGC(config.LayerFilesystemAdvisory)
	// 100 GiB with a 2 GiB reserve: soft below 22 GiB free, hard below 12 GiB; a level
	// ends 5 GiB above its threshold.
	reserve := 2 * gib
	tests := []struct {
		free int64
		prev Level
		want Level
	}{
		{50, LevelNone, LevelNone},
		{21, LevelNone, LevelSoft},
		{11, LevelNone, LevelHard},
		{13, LevelHard, LevelHard},
		{18, LevelHard, LevelSoft},
		{23, LevelSoft, LevelSoft},
		{28, LevelSoft, LevelNone},
		{28, LevelHard, LevelNone},
	}
	for _, tt := range tests {
		if got := FilesystemLevel(reading("/", "a", tt.free), h, reserve, tt.prev); got != tt.want {
			t.Errorf("free %d GiB prev %q: got %q want %q", tt.free, tt.prev, got, tt.want)
		}
	}
	inodes := reading("/", "a", 90)
	inodes.FreeFiles = 40
	if FilesystemLevel(inodes, h, 0, LevelNone) != LevelHard {
		t.Fatal("inode exhaustion must count")
	}
	inodes.Files, inodes.FreeFiles = 0, 0
	if FilesystemLevel(inodes, h, 0, LevelNone) != LevelNone {
		t.Fatal("a filesystem without inode counts must not trip")
	}
}

func TestEvaluatePressureLayerFilesystem(t *testing.T) {
	volOK := reading(ProbeMountDir, "vol", 50)
	rootLow := reading("/", "root", 5)
	if p := EvaluatePressure(testHostGC(config.LayerFilesystemAdvisory), Probe{Root: rootLow, Volume: volOK}, 0, LevelNone); p.Level != LevelNone || len(p.Filesystems) != 2 || p.Filesystems[1].Level != LevelHard {
		t.Fatalf("advisory root must be assessed but not counted: %+v", p)
	}
	if p := EvaluatePressure(testHostGC(config.LayerFilesystemUse), Probe{Root: rootLow, Volume: volOK}, 0, LevelNone); p.Level != LevelHard {
		t.Fatalf("use must count the root: %+v", p)
	}
	if p := EvaluatePressure(testHostGC(config.LayerFilesystemIgnore), Probe{Root: rootLow, Volume: volOK}, 0, LevelNone); len(p.Filesystems) != 1 {
		t.Fatalf("ignore must not read the root: %+v", p)
	}
	same := Probe{Root: reading("/", "root", 50), Volume: volOK, OneFilesystem: true}
	if p := EvaluatePressure(testHostGC(config.LayerFilesystemAdvisory), same, 0, LevelNone); len(p.Filesystems) != 1 || p.Filesystems[0].UsedBy != UsedByBoth {
		t.Fatalf("one filesystem must be counted once: %+v", p)
	}
}

func TestNoticesCarryForwardSevenDays(t *testing.T) {
	n := Notices{}.Seen(NoticePressureSoft, t0.Add(-8*24*time.Hour)).Seen(NoticeNoReaper, t0.Add(-3*24*time.Hour))
	n = n.Seen(NoticeNoReaper, t0)
	parsed := ParseNotices(n.Labels())
	if !parsed[NoticeNoReaper].First.Equal(t0.Add(-3*24*time.Hour)) || !parsed[NoticeNoReaper].Last.Equal(t0) {
		t.Fatalf("first and last must survive: %+v", parsed[NoticeNoReaper])
	}
	carried := parsed.CarryForward(t0)
	if _, ok := carried[NoticePressureSoft]; ok || len(carried) != 1 {
		t.Fatalf("a notice last seen over 7 days ago must drop: %v", carried.Names())
	}
	if len(ParseNotices(map[string]string{LabelNoticePrefix + "x": "garbage"})) != 0 {
		t.Fatal("a malformed notice must be dropped")
	}
}

func TestSummaryOrderAndResultFields(t *testing.T) {
	var s Summary
	s.Set("mode", "log")
	s.Set("protection", "ok")
	s.Set("mode", "log")
	args := s.LogArgs()
	if len(args) != 4 || args[0] != "mode" || args[2] != "protection" {
		t.Fatalf("log args: %v", args)
	}
	labels := s.Labels()
	for k, v := range (Notices{}).Seen(NoticeDeadlineHit, t0).Labels() {
		labels[k] = v
	}
	summary, notices := ResultFields(labels)
	if len(summary) != 2 || summary[0][0] != "mode" || len(notices) != 1 || notices[0][0] != NoticeDeadlineHit {
		t.Fatalf("fields: %v %v", summary, notices)
	}
}
