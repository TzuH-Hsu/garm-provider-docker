package provider

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// errNoRunnerImage means the top-level runner image is not present locally, so no host
// GC container can be created from it.
var errNoRunnerImage = errors.New("the runner image is not present locally")

// hostGCObservation is what a call or round knows at its start: the daemon's time,
// its window, and the image host GC containers are created from.
type hostGCObservation struct {
	now    time.Time
	window int64
	image  string
}

// daemonNow returns the daemon's time from /info. Every host GC age is measured
// against it, never against this process's clock (ADR-007, Protection records).
func (p *Provider) daemonNow(ctx context.Context) (time.Time, error) {
	info, err := p.cli.Info(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("reading the daemon's time: %w", err)
	}
	t, err := time.Parse(time.RFC3339Nano, info.SystemTime)
	if err != nil {
		return time.Time{}, fmt.Errorf("the daemon reported an unusable time %q: %w", info.SystemTime, err)
	}
	return t.UTC(), nil
}

// observeNow reads the daemon's time and checks that the runner image is present. With
// errNoRunnerImage, the observation is valid but for its image.
func (p *Provider) observeNow(ctx context.Context) (hostGCObservation, error) {
	now, err := p.daemonNow(ctx)
	if err != nil {
		return hostGCObservation{}, err
	}
	o := hostGCObservation{now: now, window: hostgc.Window(now), image: p.cfg.EffectiveRunnerImage("")}
	if _, _, err := p.cli.ImageInspectWithRaw(ctx, o.image); err != nil {
		if cerrdefs.IsNotFound(err) {
			return o, errNoRunnerImage
		}
		return o, fmt.Errorf("inspecting the runner image: %w", err)
	}
	return o, nil
}

// listOwned lists the never-started host GC containers of role. controllerID ""
// lists every controller's. extra adds label filters ("key=value"). Every returned
// container passed hostgc.IsOwned.
func (p *Provider) listOwned(ctx context.Context, role, controllerID string, extra ...string) ([]container.Summary, error) {
	f := filters.NewArgs(
		filters.Arg("label", spec.LabelManaged+"=true"),
		filters.Arg("label", spec.LabelRole+"="+role),
	)
	if controllerID != "" {
		f.Add("label", spec.LabelControllerID+"="+controllerID)
	}
	for _, e := range extra {
		f.Add("label", e)
	}
	list, err := p.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return nil, fmt.Errorf("listing %s containers: %w", role, err)
	}
	out := make([]container.Summary, 0, len(list))
	for _, c := range list {
		if hostgc.IsOwned(c.Labels, controllerID, role) {
			out = append(out, c)
		}
	}
	return out, nil
}

// summaryName returns a listed container's name without the leading slash.
func summaryName(c container.Summary) string {
	if len(c.Names) == 0 {
		return ""
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

// newestSummary returns the most recently created container of list, by the daemon's
// Created, then by name, or nil.
func newestSummary(list []container.Summary) *container.Summary {
	if len(list) == 0 {
		return nil
	}
	best := slices.MaxFunc(list, func(a, b container.Summary) int {
		if c := cmp.Compare(a.Created, b.Created); c != 0 {
			return c
		}
		return strings.Compare(summaryName(a), summaryName(b))
	})
	return &best
}

// createOwned creates a never-started container name from image with labels. won is
// false when a container of that name exists (409): a peer, or this window's earlier
// writer, got there first.
func (p *Provider) createOwned(ctx context.Context, name, image string, labels map[string]string) (won bool, err error) {
	cfg, hostCfg := spec.BuildStampContainer(image, labels)
	if _, err := p.cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, name); err != nil {
		if cerrdefs.IsConflict(err) {
			return false, nil
		}
		return false, fmt.Errorf("creating %s: %w", name, err)
	}
	return true, nil
}

// removeByID removes host GC containers by ID, never by name, so a slow process can
// never remove a successor's. It returns how many it removed.
func (p *Provider) removeByID(ctx context.Context, list []container.Summary) (int, error) {
	var errs []error
	removed := 0
	for _, c := range list {
		if err := p.cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("removing %s: %w", summaryName(c), err))
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

// replaceOlder removes, by ID, the containers of list whose window is older than
// keep's: a new stamp, record or result exists before an old one goes, and a slower
// process never removes a later window's container.
func (p *Provider) replaceOlder(ctx context.Context, list []container.Summary, keep string) error {
	kw, ok := hostgc.NameWindow(keep)
	if !ok {
		return fmt.Errorf("%s has no window", keep)
	}
	older := slices.DeleteFunc(slices.Clone(list), func(c container.Summary) bool {
		w, ok := hostgc.NameWindow(summaryName(c))
		return !ok || w >= kw
	})
	_, err := p.removeByID(ctx, older)
	return err
}

// latestResultLabels returns the labels of this controller's newest result container,
// or nil when there is none.
func (p *Provider) latestResultLabels(ctx context.Context) (map[string]string, error) {
	list, err := p.listOwned(ctx, hostgc.RoleResult, p.controllerID)
	if err != nil {
		return nil, err
	}
	if n := newestSummary(list); n != nil {
		return n.Labels, nil
	}
	return nil, nil
}

// resultRoundNotStarted is the summary's round field on a placeholder result that a
// provider call writes when it cannot start a round.
const resultRoundNotStarted = "not_started"

// writeResult stores a round's summary and notices on this window's result container,
// then removes the older ones by ID (ADR-007, Where the operator sees it). A completed
// round's result replaces this window's not-started placeholder, keeping its notices,
// so a foreground `host-gc run` on a host without a reaper is not lost to it; any
// other existing result for the window is kept and reported.
func (p *Provider) writeResult(ctx context.Context, o hostGCObservation, sum *hostgc.Summary, notices hostgc.Notices) error {
	name := hostgc.ResultName(p.controllerID, o.window)
	won, err := p.createResult(ctx, name, o.image, sum, notices)
	if err != nil {
		return err
	}
	if !won && sum.Get("round") != resultRoundNotStarted {
		won, err = p.replacePlaceholderResult(ctx, name, o.image, sum, notices)
		if err != nil {
			return err
		}
	}
	if !won {
		return fmt.Errorf("a result for window %d already exists", o.window)
	}
	list, err := p.listOwned(ctx, hostgc.RoleResult, p.controllerID)
	if err != nil {
		return err
	}
	return p.replaceOlder(ctx, list, name)
}

// createResult creates the result container name with the summary and notices.
func (p *Provider) createResult(ctx context.Context, name, image string, sum *hostgc.Summary, notices hostgc.Notices) (bool, error) {
	labels := hostgc.OwnedLabels(p.controllerID, hostgc.RoleResult)
	maps.Copy(labels, sum.Labels())
	maps.Copy(labels, notices.Labels())
	return p.createOwned(ctx, name, image, labels)
}

// replacePlaceholderResult removes the existing result container name, by ID, only
// when it is a not-started placeholder of this controller, then creates the completed
// result once, with the placeholder's notices merged in. won is false when the
// existing container is not a placeholder or another writer took the name again.
func (p *Provider) replacePlaceholderResult(ctx context.Context, name, image string, sum *hostgc.Summary, notices hostgc.Notices) (bool, error) {
	c, err := p.cli.ContainerInspect(ctx, name)
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return p.createResult(ctx, name, image, sum, notices)
		}
		return false, fmt.Errorf("inspecting %s: %w", name, err)
	}
	var labels map[string]string
	if c.Config != nil {
		labels = c.Config.Labels
	}
	if !hostgc.IsOwned(labels, p.controllerID, hostgc.RoleResult) ||
		labels[hostgc.LabelSummaryPrefix+"round"] != resultRoundNotStarted {
		return false, nil
	}
	merged := notices.Merge(hostgc.ParseNotices(labels))
	if err := p.cli.ContainerRemove(ctx, c.ID, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return false, fmt.Errorf("removing the placeholder %s: %w", name, err)
	}
	return p.createResult(ctx, name, image, sum, merged)
}
