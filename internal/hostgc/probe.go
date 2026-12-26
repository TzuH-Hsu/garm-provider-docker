package hostgc

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
)

// ProbeMountDir is where the probe helper mounts the probe volume.
const ProbeMountDir = "/garm-gc-probe"

// ProbeScript prints a `stat -f` line for the helper's root and one for the probe
// volume: path, filesystem ID, fundamental block size, total and available blocks,
// total and free inodes. It then makes eight empty directories in the helper's own
// writable layer and prints both lines again after each, so ParseProbe can see whether
// the two readings move together. One stat process reads both, which leaves other
// writers little time between them. Only a failed first reading fails the helper: on a
// full disk the directories cannot be made.
const ProbeScript = `s() { stat -f -c '%n %i %S %b %a %c %d' / ` + ProbeMountDir + `; }
s || exit 1
d=$(mktemp -d) || exit 0
for i in 1 2 3 4 5 6 7 8; do mkdir "$d/$i" && s || exit 0; done`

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

// sameCounters reports whether two readings describe the same space.
func (r FSReading) sameCounters(o FSReading) bool {
	return r.BlockSize == o.BlockSize && r.Blocks == o.Blocks && r.Avail == o.Avail &&
		r.Files == o.Files && r.FreeFiles == o.FreeFiles
}

// Probe is what the probe helper read.
type Probe struct {
	// Root and Volume are the first readings of / and of the probe volume.
	Root, Volume FSReading
	// OneFilesystem is true when the output shows that both are on one filesystem.
	// False means it was not shown, not that there are two.
	OneFilesystem bool
}

// ParseProbe reads the probe helper's output. The first reading of each path must be
// valid; a bad line after them only ends the evidence for OneFilesystem.
func ParseProbe(out string) (Probe, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return Probe{}, errors.New("probe output lacks a reading for / or the probe volume")
	}
	root, vol, err := parsePair(lines[0], lines[1])
	if err != nil {
		return Probe{}, err
	}
	pairs := [][2]FSReading{{root, vol}}
	for i := 2; i+1 < len(lines); i += 2 {
		r, v, err := parsePair(lines[i], lines[i+1])
		if err != nil {
			break
		}
		pairs = append(pairs, [2]FSReading{r, v})
	}
	// Some filesystems report 0, which identifies nothing.
	sameID := root.FSID == vol.FSID && strings.Trim(root.FSID, "0") != ""
	return Probe{Root: root, Volume: vol, OneFilesystem: sameID || moveTogether(pairs)}, nil
}

// moveTogether reports whether / and the volume showed equal counters at two moments
// between which the counters changed. Overlay can report a filesystem ID of its own,
// so differing IDs prove nothing, but its counters are those of the filesystem under
// it. Equal counters once could be two disks with the same content; the helper's
// writes to / would then move only one of them.
func moveTogether(pairs [][2]FSReading) bool {
	var first *FSReading
	for _, p := range pairs {
		root, vol := p[0], p[1]
		if !root.sameCounters(vol) {
			continue
		}
		if first == nil {
			first = &root
		} else if !first.sameCounters(root) {
			return true
		}
	}
	return false
}

func parsePair(rootLine, volLine string) (root, vol FSReading, err error) {
	if root, err = parseStatLine(rootLine); err != nil {
		return root, vol, err
	}
	if vol, err = parseStatLine(volLine); err != nil {
		return root, vol, err
	}
	if root.Path != "/" || vol.Path != ProbeMountDir {
		return root, vol, errors.New("probe output lacks a reading for / or the probe volume")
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
	if r.BlockSize == 0 || r.Blocks == 0 || r.Avail > r.Blocks || r.FreeFiles > r.Files || r.Blocks > math.MaxInt64/r.BlockSize {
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
// volume reading always counts. A root reading shown to be on the same filesystem is
// the same one, counted once; any other counts only with "use", is assessed but not
// counted with "advisory", and is not read with "ignore".
func EvaluatePressure(h config.HostGC, probe Probe, reserve int64, prev Level) Pressure {
	p := Pressure{Level: LevelNone}
	add := func(r FSReading, usedBy string, counts bool) {
		lvl := FilesystemLevel(r, h, reserve, prev)
		p.Filesystems = append(p.Filesystems, AssessedFS{Reading: r, UsedBy: usedBy, Counts: counts, Level: lvl})
		if counts && lvl.rank() > p.Level.rank() {
			p.Level = lvl
		}
	}
	if h.LayerFilesystem != config.LayerFilesystemIgnore && probe.OneFilesystem {
		add(probe.Volume, UsedByBoth, true)
		return p
	}
	add(probe.Volume, UsedByVolumes, true)
	switch h.LayerFilesystem {
	case config.LayerFilesystemUse:
		add(probe.Root, UsedByLayers, true)
	case config.LayerFilesystemAdvisory:
		add(probe.Root, UsedByLayers, false)
	}
	return p
}
