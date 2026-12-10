package provider

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
)

// refuseUnderHardPressure fails CreateInstance under hard_pressure_action = "refuse"
// while the last probe says hard with a known reading and the newest round saw hard
// pressure and tried to reclaim (ADR-007, Q3). It fails open: any read error, an
// unknown or failed reading, or a round that did not try lets the create through, so
// a broken probe cannot stop CI.
func (p *Provider) refuseUnderHardPressure(ctx context.Context, instanceName string) error {
	if !p.hostGCRounds() || p.cfg.HostGC.HardPressureAction != config.HardPressureActionRefuse || p.cfg.HostGC.ProbeInterval() == 0 {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, hostGCObserveTimeout)
	defer cancel()
	probe, err := p.newestOwnedLabels(rctx, hostgc.RoleProbeResult)
	if err != nil {
		slog.DebugContext(ctx, "CreateInstance: could not read the last disk probe; not refusing (fails open)", "error", err)
		return nil
	}
	if !hardKnownReading(probe) {
		return nil
	}
	result, err := p.newestOwnedLabels(rctx, hostgc.RoleResult)
	if err != nil {
		slog.DebugContext(ctx, "CreateInstance: could not read the last host GC result; not refusing (fails open)", "error", err)
		return nil
	}
	if result[hostgc.LabelSummaryPrefix+"reclaim"] != reclaimTried ||
		result[hostgc.LabelSummaryPrefix+"pressure"] != string(hostgc.LevelHard) {
		return nil
	}
	err = hardPressureError(instanceName, probe)
	slog.ErrorContext(ctx, "CreateInstance: refused under hard disk pressure", "instance", instanceName, "error", err)
	return err
}

// newestOwnedLabels returns the labels of this controller's newest container of role,
// or nil when there is none.
func (p *Provider) newestOwnedLabels(ctx context.Context, role string) (map[string]string, error) {
	list, err := p.listOwned(ctx, role, p.controllerID)
	if err != nil {
		return nil, err
	}
	if n := newestSummary(list); n != nil {
		return n.Labels, nil
	}
	return nil, nil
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
