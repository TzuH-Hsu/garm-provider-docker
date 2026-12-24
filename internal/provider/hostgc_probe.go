package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/strslice"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

const (
	// hostGCProbeTimeout bounds the probe helper, which only runs `stat -f` and `mkdir`.
	hostGCProbeTimeout = time.Minute
	// hostGCProbeOutputLimit caps the probe output read from the helper's stdout.
	hostGCProbeOutputLimit = 4 << 10
	// buildCacheShareDivisor: the build cache is named when it holds more than a
	// quarter of the used space (ADR-007, Who owns what).
	buildCacheShareDivisor = 4
)

// Probe result labels, beside the per-filesystem fields.
const (
	probeLabelLevel       = hostgc.LabelProbePrefix + "level"
	probeLabelFailedSince = hostgc.LabelProbePrefix + "failed_since"
	probeLabelError       = hostgc.LabelProbePrefix + "error"
	probeLabelBuildCache  = hostgc.LabelProbePrefix + "build_cache_bytes"
)

// errNoSpace marks a call that failed because the daemon reported no space left.
var errNoSpace = errors.New("no space left on device")

// lastProbe is the newest stored probe result.
type lastProbe struct {
	ok          bool
	created     time.Time
	level       hostgc.Level
	failedSince time.Time
	labels      map[string]string
}

// readLastProbe reads this controller's newest probe result container.
func (r *hostGCRound) readLastProbe(ctx context.Context) (lastProbe, error) {
	list, err := r.p.listOwned(ctx, hostgc.RoleProbeResult, r.p.controllerID)
	if err != nil {
		return lastProbe{}, err
	}
	n := newestSummary(list)
	if n == nil {
		return lastProbe{}, nil
	}
	lp := lastProbe{ok: true, created: time.Unix(n.Created, 0), level: hostgc.Level(n.Labels[probeLabelLevel]), labels: n.Labels}
	if lp.level == "" {
		lp.level = hostgc.LevelUnknown
	}
	lp.failedSince, _ = hostgc.ParseTime(n.Labels[probeLabelFailedSince])
	return lp, nil
}

// probeDue reports whether this round probes: when the last probe is older than the
// interval, or in every round while the level is soft or hard. An interval of 0 turns
// the probe off (ADR-007, Disk probe and pressure).
func (r *hostGCRound) probeDue(last lastProbe) bool {
	interval := r.p.cfg.HostGC.ProbeInterval()
	if interval == 0 {
		return false
	}
	if !last.ok || last.level.Under() {
		return true
	}
	return r.o.now.Sub(last.created) >= interval
}

// reportCachedProbe puts the newest stored probe in the summary.
func (r *hostGCRound) reportCachedProbe(last lastProbe) {
	switch {
	case r.p.cfg.HostGC.ProbeInterval() == 0:
		r.sum.Set("probe", "off")
		r.sum.Set("pressure", "off")
		return
	case !last.ok:
		r.sum.Set("probe", "none")
		r.sum.Set("pressure", hostgc.LevelUnknown)
		return
	}
	r.sum.Set("probe", "cached")
	r.setPressure(last.level)
	for k, v := range last.labels {
		if f, ok := strings.CutPrefix(k, hostgc.LabelProbePrefix); ok && strings.Contains(f, ".") {
			r.sum.Set(f, v)
		}
	}
}

// setPressure records the level in the summary and its notice.
func (r *hostGCRound) setPressure(level hostgc.Level) {
	r.pressure = level
	r.sum.Set("pressure", level)
	switch level {
	case hostgc.LevelSoft:
		r.notice(hostgc.NoticePressureSoft)
	case hostgc.LevelHard:
		r.notice(hostgc.NoticePressureHard)
	case hostgc.LevelUnknown:
		r.notice(hostgc.NoticePressureUnknown)
	}
}

// probe takes a reading, decides the level and stores it on this window's probe
// result. A failed reading keeps the previous valid level for one more interval, then
// sets unknown; with no previous valid reading it is unknown at once. A helper that
// cannot be created for want of space is hard pressure.
func (r *hostGCRound) probe(ctx context.Context, last lastProbe) {
	prev := hostgc.LevelNone
	if last.ok && last.level != hostgc.LevelUnknown {
		prev = last.level
	}
	labels := map[string]string{}
	reading, err := r.runProbe(ctx)
	var level hostgc.Level
	if err == nil {
		pr := hostgc.EvaluatePressure(r.p.cfg.HostGC, reading, r.jobReserve(ctx, last), prev)
		level = pr.Level
		r.sum.Set("probe", "fresh")
		r.recordFilesystems(ctx, pr, labels)
		r.reportBuildCache(ctx, pr, labels)
		r.warnMinFree(ctx, pr)
	} else {
		level = r.failedProbeLevel(ctx, last, prev, err, labels)
	}
	labels[probeLabelLevel] = string(level)
	r.setPressure(level)
	if err := r.storeProbe(ctx, labels); err != nil {
		slog.WarnContext(ctx, "host GC round: could not store the probe result (continuing)", "error", err)
	}
}

// failedProbeLevel decides the level after a failed reading and records why.
func (r *hostGCRound) failedProbeLevel(ctx context.Context, last lastProbe, prev hostgc.Level, err error, labels map[string]string) hostgc.Level {
	reason := "helper"
	level := prev
	switch {
	case errors.Is(err, errNoSpace):
		reason, level = "no_space", hostgc.LevelHard
	case !last.ok || last.level == hostgc.LevelUnknown:
		// Nothing was ever measured, or the last level is already unknown: there is
		// no reading to keep, so do not report the zero level as healthy.
		level = hostgc.LevelUnknown
		since := r.o.now
		if last.ok && !last.failedSince.IsZero() {
			since = last.failedSince
		}
		labels[probeLabelFailedSince] = hostgc.FormatTime(since)
	default:
		since := r.o.now
		if last.ok && !last.failedSince.IsZero() {
			since = last.failedSince
		}
		labels[probeLabelFailedSince] = hostgc.FormatTime(since)
		if r.o.now.Sub(since) >= r.p.cfg.HostGC.ProbeInterval() {
			level = hostgc.LevelUnknown
		}
	}
	labels[probeLabelError] = reason
	r.sum.Set("probe", "failed:"+reason)
	logFn := slog.DebugContext
	if !last.ok || level != last.level {
		logFn = slog.WarnContext
	}
	logFn(ctx, "host GC round: disk probe failed", "reason", reason, "level", level, "error", err)
	return level
}

// runProbe runs the probe helper and parses its output.
func (r *hostGCRound) runProbe(ctx context.Context) (hostgc.Probe, error) {
	p := r.p
	volName := hostgc.ProbeVolumeName(p.controllerID)
	_, err := p.cli.VolumeCreate(ctx, volume.CreateOptions{Name: volName, Labels: map[string]string{
		spec.LabelManaged: "true", spec.LabelControllerID: p.controllerID, spec.LabelResource: hostgc.ResourceProbe,
	}})
	if err != nil {
		return hostgc.Probe{}, withNoSpace("creating the probe volume", err)
	}
	nonce, err := newCreateNonce()
	if err != nil {
		return hostgc.Probe{}, err
	}
	cfg := &container.Config{
		Image: r.o.image, Labels: p.helperLabels(),
		Entrypoint: strslice.StrSlice{"/bin/sh", "-c", hostgc.ProbeScript}, Cmd: strslice.StrSlice{},
	}
	hostCfg := &container.HostConfig{
		NetworkMode: network.NetworkNone,
		Mounts:      []mount.Mount{{Type: mount.TypeVolume, Source: volName, Target: hostgc.ProbeMountDir, ReadOnly: true}},
		// The result is read back through ContainerLogs, so the helper pins the
		// built-in json-file driver instead of inheriting a daemon default (none,
		// or a remote driver) that cannot be read.
		LogConfig: container.LogConfig{Type: hostGCProbeLogDriver},
	}
	var out string
	code, err := p.runHelperContainerThen(ctx, cfg, hostCfg, "garm-gcprobe-helper-"+nonce, hostGCProbeTimeout, nil,
		func(ctx context.Context, id string) error {
			s, rerr := p.readHelperStdout(ctx, id, hostGCProbeOutputLimit)
			out = s
			return rerr
		})
	if err != nil {
		return hostgc.Probe{}, withNoSpace("running the probe helper", err)
	}
	if code != 0 {
		return hostgc.Probe{}, fmt.Errorf("the probe helper exited %d", code)
	}
	return hostgc.ParseProbe(out)
}

// withNoSpace wraps err, marking a daemon "no space left on device" with errNoSpace.
func withNoSpace(what string, err error) error {
	if strings.Contains(strings.ToLower(err.Error()), errNoSpace.Error()) {
		return fmt.Errorf("%s: %w: %w", what, errNoSpace, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// hostGCProbeLogDriver is the probe helper's log driver: built into every daemon and
// readable by ContainerLogs. The helper's output is a few hundred bytes.
const hostGCProbeLogDriver = "json-file"

// readHelperStdout reads at most limit bytes of a helper's stdout; stderr is dropped.
func (p *Provider) readHelperStdout(ctx context.Context, id string, limit int64) (string, error) {
	rc, err := p.cli.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true})
	if err != nil {
		return "", fmt.Errorf("failed to open helper logs: %w", err)
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := stdcopy.StdCopy(&buf, io.Discard, &io.LimitedReader{R: rc, N: limit}); err != nil {
		return "", fmt.Errorf("failed to read helper logs: %w", err)
	}
	return buf.String(), nil
}

// jobReserve is job_reserve_gib for each claim network, of any controller, created
// since the last probe; allocations older than that are already in the reading.
func (r *hostGCRound) jobReserve(ctx context.Context, last lastProbe) int64 {
	if !last.ok {
		return 0
	}
	f := filters.NewArgs(
		filters.Arg("label", spec.LabelManaged+"=true"),
		filters.Arg("label", spec.LabelResource+"="+spec.ResourceJobNetwork),
	)
	nets, err := r.p.cli.NetworkList(ctx, network.ListOptions{Filters: f})
	if err != nil {
		slog.DebugContext(ctx, "host GC round: could not count new allocations; no job reserve this probe", "error", err)
		return 0
	}
	n := int64(0)
	for _, nw := range nets {
		if nw.Created.After(last.created) {
			n++
		}
	}
	r.sum.Set("new_allocations", n)
	return n * r.p.cfg.HostGC.JobReserveBytes()
}

// recordFilesystems adds each assessed filesystem to the summary and the probe result,
// and warns when an advisory `/` reading would be under pressure on its own.
func (r *hostGCRound) recordFilesystems(ctx context.Context, pr hostgc.Pressure, labels map[string]string) {
	for _, fs := range pr.Filesystems {
		counts := "yes"
		if !fs.Counts {
			counts = "advisory"
		}
		fields := [][2]string{
			{"fsid", fs.Reading.FSID},
			{"free_bytes", strconv.FormatInt(fs.Reading.FreeBytes(), 10)},
			{"total_bytes", strconv.FormatInt(fs.Reading.TotalBytes(), 10)},
			{"free_inodes", strconv.FormatInt(fs.Reading.FreeFiles, 10)},
			{"total_inodes", strconv.FormatInt(fs.Reading.Files, 10)},
			{"counts", counts},
			{"level", string(fs.Level)},
		}
		for _, kv := range fields {
			key := fs.UsedBy + "." + kv[0]
			r.sum.Set(key, kv[1])
			labels[hostgc.LabelProbePrefix+key] = kv[1]
		}
		if !fs.Counts && fs.Level.Under() {
			slog.WarnContext(ctx, "host GC round: the filesystem holding container layers reads low on space, but it is advisory (layer_filesystem) and sets no level; check it by hand",
				"fsid", fs.Reading.FSID, "free_bytes", fs.Reading.FreeBytes(), "total_bytes", fs.Reading.TotalBytes(), "level", fs.Level)
		}
	}
}

// reportBuildCache reads the build cache's size and, under pressure, names it when it
// holds more than a quarter of the used space of a filesystem under pressure.
func (r *hostGCRound) reportBuildCache(ctx context.Context, pr hostgc.Pressure, labels map[string]string) {
	size, known, err := r.p.cli.BuildCacheUsage(ctx)
	value := "unknown"
	if err != nil {
		slog.DebugContext(ctx, "host GC round: could not read the build cache's size", "error", err)
	} else if known {
		value = strconv.FormatInt(size, 10)
	}
	r.sum.Set("build_cache_bytes", value)
	labels[probeLabelBuildCache] = value
	if !known || err != nil || !pr.Level.Under() {
		return
	}
	for _, fs := range pr.Filesystems {
		used := fs.Reading.TotalBytes() - fs.Reading.FreeBytes()
		if fs.Counts && fs.Level.Under() && used > 0 && size > used/buildCacheShareDivisor {
			r.logArgs = append(r.logArgs, "build_cache_hint",
				"the build cache holds more than a quarter of the used space; the daemon's builder GC owns it: set builder.gc in daemon.json (docs/hosts.md, Disk space and the build cache)")
			return
		}
	}
}

// warnMinFree warns when [dind_cache].min_free_gib lies above the hard threshold's
// absolute value, so the create path's wipe would act before the round (ADR-007,
// Configuration).
func (r *hostGCRound) warnMinFree(ctx context.Context, pr hostgc.Pressure) {
	dc := r.p.cfg.DindCache
	if !dc.Enabled || dc.MinFreeGiB == 0 {
		return
	}
	for _, fs := range pr.Filesystems {
		if !fs.Counts {
			continue
		}
		hard := r.p.cfg.HostGC.HardFreeBytes(fs.Reading.TotalBytes())
		if int64(dc.MinFreeGiB)<<30 > hard {
			slog.WarnContext(ctx, "host GC round: [dind_cache].min_free_gib is above the hard pressure threshold, so the create path's low-space wipe acts before the round; lower it",
				"min_free_gib", dc.MinFreeGiB, "hard_threshold_bytes", hard)
			return
		}
	}
}

// storeProbe creates this window's probe result and removes the older ones by ID.
func (r *hostGCRound) storeProbe(ctx context.Context, fields map[string]string) error {
	labels := hostgc.OwnedLabels(r.p.controllerID, hostgc.RoleProbeResult)
	maps.Copy(labels, fields)
	name := hostgc.ProbeResultName(r.p.controllerID, r.o.window)
	won, err := r.p.createOwned(ctx, name, r.o.image, labels)
	if err != nil {
		return err
	}
	if !won {
		return fmt.Errorf("a probe result for window %d already exists", r.o.window)
	}
	list, err := r.p.listOwned(ctx, hostgc.RoleProbeResult, r.p.controllerID)
	if err != nil {
		return err
	}
	return r.p.replaceOlder(ctx, list, name)
}
