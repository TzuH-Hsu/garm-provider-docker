package provider

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
)

// hostGCPressureMaxAge bounds the age of a reading, and of the round result beside it,
// that may refuse a create. Under hard pressure every round probes again, so the age of
// the newest reading is at most two windows (a call may come at the start of one and at
// the end of the next) plus the time a round may run, and once more that time for a
// round that finds the guard held by a peer's. Anything older means that rounds have
// stopped, and says nothing about the disk now.
const hostGCPressureMaxAge = 2 * (hostgc.Interval + hostgc.RoundDeadline)

// refuseUnderHardPressure fails CreateInstance under hard_pressure_action = "refuse"
// while the last probe says hard with a known reading and the newest round saw hard
// pressure and tried to reclaim (ADR-007, Q3). It fails open: any read error, an
// unknown or failed reading, one older than hostGCPressureMaxAge, or a round that did
// not try lets the create through, so a broken probe cannot stop CI.
func (p *Provider) refuseUnderHardPressure(ctx context.Context, instanceName string) error {
	if !p.hostGCRounds() || p.cfg.HostGC.HardPressureAction != config.HardPressureActionRefuse || p.cfg.HostGC.ProbeInterval() == 0 {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, hostGCObserveTimeout)
	defer cancel()
	probe, probeCreated, err := p.newestOwnedLabels(rctx, hostgc.RoleProbeResult)
	if err != nil {
		slog.DebugContext(ctx, "CreateInstance: could not read the last disk probe; not refusing (fails open)", "error", err)
		return nil
	}
	if !hardKnownReading(probe) {
		return nil
	}
	result, resultCreated, err := p.newestOwnedLabels(rctx, hostgc.RoleResult)
	if err != nil {
		slog.DebugContext(ctx, "CreateInstance: could not read the last host GC result; not refusing (fails open)", "error", err)
		return nil
	}
	if result[hostgc.LabelSummaryPrefix+"reclaim"] != reclaimTried ||
		result[hostgc.LabelSummaryPrefix+"pressure"] != string(hostgc.LevelHard) {
		return nil
	}
	now, err := p.daemonNow(rctx)
	if err != nil {
		slog.DebugContext(ctx, "CreateInstance: could not read the daemon's time; not refusing (fails open)", "error", err)
		return nil
	}
	// The absolute age also ends a reading left in the future by a clock set back.
	probeAge, resultAge := now.Sub(probeCreated), now.Sub(resultCreated)
	if probeAge.Abs() > hostGCPressureMaxAge || resultAge.Abs() > hostGCPressureMaxAge {
		slog.WarnContext(ctx, "CreateInstance: the last hard disk pressure reading, or the round result beside it, is too old to refuse on; it counts as unknown and the create goes through. No host GC round has renewed it, so check why rounds do not run or do not finish",
			"instance", instanceName, "probe_age", probeAge.String(), "result_age", resultAge.String(), "max_age", hostGCPressureMaxAge.String())
		return nil
	}
	err = hardPressureError(instanceName, probe)
	slog.ErrorContext(ctx, "CreateInstance: refused under hard disk pressure", "instance", instanceName, "error", err)
	return err
}

// newestOwnedLabels returns the labels of this controller's newest container of role and
// its creation time by the daemon's clock, or nil labels when there is none.
func (p *Provider) newestOwnedLabels(ctx context.Context, role string) (map[string]string, time.Time, error) {
	list, err := p.listOwned(ctx, role, p.controllerID)
	if err != nil {
		return nil, time.Time{}, err
	}
	if n := newestSummary(list); n != nil {
		return n.Labels, time.Unix(n.Created, 0), nil
	}
	return nil, time.Time{}, nil
}

// hardKnownReading reports whether a probe result says hard from a reading: a
// measurement, or a helper the daemon could not create for want of space. A failed
// reading that only carries the previous level forward is not one.
func hardKnownReading(labels map[string]string) bool {
	if labels[probeLabelLevel] != string(hostgc.LevelHard) {
		return false
	}
	switch labels[probeLabelError] {
	case "", "no_space":
		return true
	default:
		return false
	}
}

// hardPressureError names the filesystems under hard pressure with their free space,
// and the build cache when it holds more than a quarter of one's used space.
func hardPressureError(instanceName string, probe map[string]string) error {
	var parts []string
	buildCache, bcErr := strconv.ParseInt(probe[probeLabelBuildCache], 10, 64)
	namesBuildCache := false
	for _, k := range slices.Sorted(maps.Keys(probe)) {
		usedBy, ok := strings.CutPrefix(k, hostgc.LabelProbePrefix)
		if !ok {
			continue
		}
		usedBy, ok = strings.CutSuffix(usedBy, ".level")
		if !ok || probe[k] != string(hostgc.LevelHard) || probe[hostgc.LabelProbePrefix+usedBy+".counts"] != "yes" {
			continue
		}
		free, _ := strconv.ParseInt(probe[hostgc.LabelProbePrefix+usedBy+".free_bytes"], 10, 64)
		total, _ := strconv.ParseInt(probe[hostgc.LabelProbePrefix+usedBy+".total_bytes"], 10, 64)
		parts = append(parts, fmt.Sprintf("%s filesystem: %d of %d bytes free", usedBy, free, total))
		if used := total - free; bcErr == nil && used > 0 && buildCache > used/buildCacheShareDivisor {
			namesBuildCache = true
		}
	}
	msg := fmt.Sprintf("refusing to create %q: the Docker host is under hard disk pressure after a host GC round tried to reclaim space", instanceName)
	if len(parts) > 0 {
		msg += " (" + strings.Join(parts, "; ") + ")"
	} else if probe[probeLabelError] == "no_space" {
		msg += " (the disk probe could not run: no space left on device)"
	}
	if namesBuildCache {
		msg += fmt.Sprintf("; the build cache holds %d bytes, more than a quarter of the used space, and the daemon's builder GC owns it (docs/hosts.md, Disk space and the build cache)", buildCache)
	}
	return fmt.Errorf("%s; GARM retries, and the create goes through once space returns (hard_pressure_action = \"refuse\")", msg)
}
