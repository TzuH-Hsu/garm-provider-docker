package hostgc

import (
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
	root, vol, err := ParseProbe(out)
	if err != nil || root.FSID != "abc" || vol.Path != ProbeMountDir || vol.FreeBytes() != 500*4096 {
		t.Fatalf("parse: %+v %+v %v", root, vol, err)
	}
	for _, bad := range []string{
		"", "/ abc 4096 1000 500 100 50", "/ abc 4096 1000 x 100 50\n/garm-gc-probe abc 4096 1000 500 100 50",
		"/ abc 4096 1000 2000 100 50\n/garm-gc-probe abc 4096 1000 500 100 50",
		"/ abc 0 1000 500 100 50\n/garm-gc-probe abc 4096 1000 500 100 50",
	} {
		if _, _, err := ParseProbe(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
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
	if p := EvaluatePressure(testHostGC(config.LayerFilesystemAdvisory), rootLow, volOK, 0, LevelNone); p.Level != LevelNone || len(p.Filesystems) != 2 || p.Filesystems[1].Level != LevelHard {
		t.Fatalf("advisory root must be assessed but not counted: %+v", p)
	}
	if p := EvaluatePressure(testHostGC(config.LayerFilesystemUse), rootLow, volOK, 0, LevelNone); p.Level != LevelHard {
		t.Fatalf("use must count the root: %+v", p)
	}
	if p := EvaluatePressure(testHostGC(config.LayerFilesystemIgnore), rootLow, volOK, 0, LevelNone); len(p.Filesystems) != 1 {
		t.Fatalf("ignore must not read the root: %+v", p)
	}
	same := reading("/", "vol", 50)
	if p := EvaluatePressure(testHostGC(config.LayerFilesystemAdvisory), same, volOK, 0, LevelNone); len(p.Filesystems) != 1 || p.Filesystems[0].UsedBy != UsedByBoth {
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
