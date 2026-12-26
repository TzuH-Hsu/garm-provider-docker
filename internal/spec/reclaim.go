package spec

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/strslice"
)

// WipeExitAborted is the wipe script's exit code when it stopped before its first
// rename, for example because it could not take the seed lock in time. Nothing in the
// volume changed, so the round removes the wipe's tombstone at once (ADR-007, Volume
// wipes).
const WipeExitAborted = 3

// HelperLogDriver is the log driver of a helper whose stdout the provider reads back:
// built into every daemon and readable by ContainerLogs.
const HelperLogDriver = "json-file"

// wipeMountDir is where the wipe helper mounts its one volume.
const wipeMountDir = "/garm-wipe"

// wipeTrashDir is the in-volume directory a wipe moves entries into before deleting
// them. A wipe cut short leaves it beside whole entries, and the next wipe deletes it.
const wipeTrashDir = ".garm-trash"

// externalsWipeIDBasename is the file an externals wipe writes last, under the seed
// lock: its tombstone's container ID. The seed step prints it, so an allocation whose
// seed ran after the wipe passes the tombstone check.
const externalsWipeIDBasename = ".garm-wipe-id"

// SeedWipeIDPrefix starts the seed step's line that carries .garm-wipe-id.
const SeedWipeIDPrefix = "garm-wipe-id "

// wipeIDPattern is what a tombstone ID handed to the wipe script may look like: a
// Docker container ID, or a test double's.
var wipeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// wipeOuterScript checks the tools the wipe needs, so a runner image without them
// aborts before anything moves, then runs the wipe under `timeout -s KILL`. $1 is the
// cache kind, $2 the tombstone ID, $3 the timeout in seconds and $4 the wipe script.
const wipeOuterScript = `for t in timeout mv rm mkdir; do command -v "$t" >/dev/null 2>&1 || exit 3; done
if [ "$1" = externals ]; then command -v flock >/dev/null 2>&1 || exit 3; fi
exec timeout -s KILL "$3" /bin/sh -c "$4" garm-wipe "$1" "$2"
`

// wipeScript empties one cache volume by moving every top-level entry into
// .garm-trash/<id>/ with rename, atomic within the filesystem, then deleting the trash.
// A tool directory moves with its completion markers inside it, so a tool is either
// whole or absent. A job can write every kind but externals, so anything at the trash
// path that is not a directory is unlinked first. For an externals volume it holds the seed's flock throughout, moves
// the seeded marker first, and writes .garm-wipe-id last. It exits 3 when it stops
// before its first rename, and 1 on any later failure.
const wipeScript = `T=` + wipeMountDir + `
KIND=$1
ID=$2
if [ "$KIND" = externals ]; then
  exec 9>"$T/` + externalsSeedLockBasename + `" || exit 3
  flock -w 60 9 || exit 3
fi
if [ -L "$T/` + wipeTrashDir + `" ] || { [ -e "$T/` + wipeTrashDir + `" ] && [ ! -d "$T/` + wipeTrashDir + `" ]; }; then
  rm -f -- "$T/` + wipeTrashDir + `" || exit 3
fi
mkdir -p "$T/` + wipeTrashDir + `/$ID" || exit 3
if [ "$KIND" = externals ] && [ -e "$T/` + externalsSeededMarkerBasename + `" ]; then
  mv -- "$T/` + externalsSeededMarkerBasename + `" "$T/` + wipeTrashDir + `/$ID/" || exit 1
fi
for e in "$T"/* "$T"/.[!.]* "$T"/..?*; do
  case "${e##*/}" in
    ` + wipeTrashDir + `) continue ;;
    ` + externalsSeedLockBasename + `) [ "$KIND" != externals ] || continue ;;
  esac
  if [ -e "$e" ] || [ -L "$e" ]; then
    mv -- "$e" "$T/` + wipeTrashDir + `/$ID/" || exit 1
  fi
done
rm -rf "$T/` + wipeTrashDir + `" || exit 1
if [ "$KIND" = externals ]; then
  printf '%s\n' "$ID" > "$T/` + externalsWipeIDBasename + `.tmp" || exit 1
  mv -f "$T/` + externalsWipeIDBasename + `.tmp" "$T/` + externalsWipeIDBasename + `" || exit 1
fi
exit 0
`

// VolumeWipeContainerSpec holds the inputs of BuildVolumeWipeContainer. Image is the
// runner image, Labels are cache-helper labels, and TombstoneID is the wipe's
// tombstone container ID, which an externals wipe writes last.
type VolumeWipeContainerSpec struct {
	Image       string
	VolumeName  string
	Kind        CacheKind
	TombstoneID string
	Labels      map[string]string
	Timeout     time.Duration
}

// wipeHelperUser is the wipe helper's user. It is pinned to root rather than
// inherited from the image: a runner image derived with a non-root USER could not
// delete directories a job left without write permission, such as Go's module cache.
const wipeHelperUser = "0:0"

// BuildVolumeWipeContainer returns the config of the helper that empties one
// superseded toolcache, pnpm, externals or deps volume (ADR-007, Volume wipes; ADR-008): no network,
// only the target volume mounted, and a fixed script under its own timeout. Creating
// it pins the volume, which the round then revalidates before starting it.
func BuildVolumeWipeContainer(s VolumeWipeContainerSpec) (*container.Config, *container.HostConfig, error) {
	switch s.Kind {
	case CacheKindToolcache, CacheKindPnpm, CacheKindExternals, CacheKindDeps:
	default:
		return nil, nil, fmt.Errorf("cache kind %q is never wiped", s.Kind)
	}
	if !wipeIDPattern.MatchString(s.TombstoneID) {
		return nil, nil, fmt.Errorf("tombstone ID %q is not a container ID", s.TombstoneID)
	}
	secs := int(s.Timeout / time.Second)
	if secs <= 0 {
		return nil, nil, fmt.Errorf("wipe timeout %s is not positive", s.Timeout)
	}
	cfg := &container.Config{
		Image:  s.Image,
		Labels: s.Labels,
		User:   wipeHelperUser,
		Entrypoint: strslice.StrSlice{"/bin/sh", "-c", wipeOuterScript, "garm-wipe",
			string(s.Kind), s.TombstoneID, strconv.Itoa(secs), wipeScript},
		Cmd: strslice.StrSlice{},
	}
	host := &container.HostConfig{
		NetworkMode: "none",
		Mounts: []mount.Mount{{
			Type:   mount.TypeVolume,
			Source: s.VolumeName,
			Target: wipeMountDir,
		}},
	}
	return cfg, host, nil
}

// ParseSeedWipeID returns the wipe ID the seed step printed, or "" when it printed
// none. The last such line wins.
func ParseSeedWipeID(stdout string) string {
	id := ""
	for _, line := range strings.Split(stdout, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), SeedWipeIDPrefix); ok {
			id = strings.TrimSpace(v)
		}
	}
	return id
}
