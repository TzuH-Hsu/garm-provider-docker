package hostgc

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
)

// ProbeMountDir is where the probe helper mounts the probe volume.
const ProbeMountDir = "/garm-gc-probe"

// ProbeScript prints one `stat -f` line for the helper's root and one for the probe
// volume: path, filesystem ID, fundamental block size, total and available blocks,
// total and free inodes.
const ProbeScript = `for p in / ` + ProbeMountDir + `; do printf '%s ' "$p"; stat -f -c '%i %S %b %a %c %d' "$p"; done`

// FSReading is one filesystem's `stat -f` reading.
type FSReading struct {
	Path      string
	FSID      string
	BlockSize int64
	Blocks    int64
	Avail     int64
	Files     int64
	FreeFiles int64
}

// TotalBytes is the filesystem's size.
func (r FSReading) TotalBytes() int64 { return r.Blocks * r.BlockSize }

// FreeBytes is the space available to an unprivileged writer.
func (r FSReading) FreeBytes() int64 { return r.Avail * r.BlockSize }

// ParseProbe reads the probe helper's output into the root and volume readings.
func ParseProbe(out string) (root, vol FSReading, err error) {
	var haveRoot, haveVol bool
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		r, perr := parseStatLine(line)
		if perr != nil {
			return FSReading{}, FSReading{}, perr
		}
		switch r.Path {
		case "/":
			root, haveRoot = r, true
		case ProbeMountDir:
			vol, haveVol = r, true
		}
	}
	if !haveRoot || !haveVol {
		return FSReading{}, FSReading{}, errors.New("probe output lacks a reading for / or the probe volume")
	}
	return root, vol, nil
}

func parseStatLine(line string) (FSReading, error) {
	f := strings.Fields(line)
	if len(f) != 7 {
		return FSReading{}, fmt.Errorf("probe line %q: want 7 fields, got %d", line, len(f))
	}
	nums := make([]int64, 5)
	for i, s := range f[2:] {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return FSReading{}, fmt.Errorf("probe line %q: field %d is not a count", line, i+3)
		}
		nums[i] = n
	}
	r := FSReading{Path: f[0], FSID: f[1], BlockSize: nums[0], Blocks: nums[1], Avail: nums[2], Files: nums[3], FreeFiles: nums[4]}
	if r.BlockSize == 0 || r.Blocks == 0 || r.Avail > r.Blocks || r.FreeFiles > r.Files {
		return FSReading{}, fmt.Errorf("probe line %q: inconsistent counts", line)
	}
	return r, nil
}

// Level is the disk-pressure level.
type Level string

const (
	LevelNone    Level = "none"
	LevelSoft    Level = "soft"
	LevelHard    Level = "hard"
	LevelUnknown Level = "unknown"
)

func (l Level) rank() int {
	switch l {
	case LevelSoft:
		return 1
	case LevelHard:
		return 2
	}
	return 0
}

// Under reports whether l is soft or hard pressure.
func (l Level) Under() bool { return l.rank() > 0 }

// hysteresisPercent is how far above a threshold free space must rise to end a level.
const hysteresisPercent = 5

// FilesystemLevel is the level of one reading, with reserve bytes added to each
// threshold. A level held at prev ends only once free space is hysteresisPercent of
// the filesystem above its threshold, so it does not flap.
func FilesystemLevel(r FSReading, h config.HostGC, reserve int64, prev Level) Level {
	total := r.TotalBytes()
	hardFree, softFree := h.HardFreeBytes(total)+reserve, h.SoftFreeBytes(total)+reserve
	lvl := LevelNone
	switch {
	case r.FreeBytes() < hardFree || inodesBelow(r, h.HardFreeInodesPercent):
		lvl = LevelHard
	case r.FreeBytes() < softFree || inodesBelow(r, h.SoftFreeInodesPercent):
		lvl = LevelSoft
	}
	if prev == LevelHard && lvl != LevelHard && !clears(r, hardFree, h.HardFreeInodesPercent) {
		lvl = LevelHard
	}
	if lvl == LevelNone && prev.Under() && !clears(r, softFree, h.SoftFreeInodesPercent) {
		lvl = LevelSoft
	}
	return lvl
}

// inodesBelow reports free inodes under percent. A filesystem that reports no inode
// count (btrfs, for one) never trips it.
func inodesBelow(r FSReading, percent int) bool {
	return r.Files > 0 && r.FreeFiles*100 < int64(percent)*r.Files
}

// clears reports whether a reading is far enough above a threshold to end its level.
func clears(r FSReading, threshold int64, inodePercent int) bool {
	margin := r.TotalBytes() / 100 * hysteresisPercent
	if r.FreeBytes() <= threshold+margin {
		return false
	}
	return r.Files == 0 || r.FreeFiles*100 > int64(inodePercent+hysteresisPercent)*r.Files
}

// Filesystem roles in a pressure evaluation.
const (
	UsedByVolumes = "volumes"
	UsedByLayers  = "layers"
	UsedByBoth    = "both"
)

// AssessedFS is one filesystem in a pressure evaluation.
type AssessedFS struct {
	Reading FSReading
	UsedBy  string
	// Counts is false for an advisory `/` reading: it is logged but sets no level.
	Counts bool
	Level  Level
}

// Pressure is the outcome of EvaluatePressure.
type Pressure struct {
	Level       Level
	Filesystems []AssessedFS
}

// EvaluatePressure combines the volume and root readings per layer_filesystem. The
// volume reading always counts. A root reading on the same filesystem (equal f_fsid)
// is the same one, counted once; a different one counts only with "use", is assessed
// but not counted with "advisory", and is not read with "ignore".
func EvaluatePressure(h config.HostGC, root, vol FSReading, reserve int64, prev Level) Pressure {
	p := Pressure{Level: LevelNone}
	add := func(r FSReading, usedBy string, counts bool) {
		lvl := FilesystemLevel(r, h, reserve, prev)
		p.Filesystems = append(p.Filesystems, AssessedFS{Reading: r, UsedBy: usedBy, Counts: counts, Level: lvl})
		if counts && lvl.rank() > p.Level.rank() {
			p.Level = lvl
		}
	}
	if h.LayerFilesystem != config.LayerFilesystemIgnore && root.FSID == vol.FSID {
		add(vol, UsedByBoth, true)
		return p
	}
	add(vol, UsedByVolumes, true)
	switch h.LayerFilesystem {
	case config.LayerFilesystemUse:
		add(root, UsedByLayers, true)
	case config.LayerFilesystemAdvisory:
		add(root, UsedByLayers, false)
	}
	return p
}
