package provider

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// HostGCStatus prints the newest host GC result of each controller on the daemon, or
// of controllerID only when it is set: the round's summary fields and the notices of
// the last seven days (ADR-007, Observability). It only reads.
func HostGCStatus(ctx context.Context, cli docker.Client, controllerID string, w io.Writer) error {
	p := &Provider{cli: cli}
	list, err := p.listOwned(ctx, hostgc.RoleResult, controllerID)
	if err != nil {
		return err
	}
	newest := newestPerController(list)
	if len(newest) == 0 {
		_, err := fmt.Fprintln(w, "no host GC result found; rounds start from provider calls or `garm-provider-docker host-gc run`")
		return err
	}
	for i, c := range newest {
		if i > 0 {
			fmt.Fprintln(w)
		}
		printHostGCResult(w, c)
	}
	return nil
}

// newestPerController returns the newest container of each controller, sorted by
// controller ID.
func newestPerController(list []container.Summary) []container.Summary {
	byCtrl := map[string][]container.Summary{}
	for _, c := range list {
		id := c.Labels[spec.LabelControllerID]
		byCtrl[id] = append(byCtrl[id], c)
	}
	out := make([]container.Summary, 0, len(byCtrl))
	for _, cs := range byCtrl {
		out = append(out, *newestSummary(cs))
	}
	slices.SortFunc(out, func(a, b container.Summary) int {
		return cmp.Compare(a.Labels[spec.LabelControllerID], b.Labels[spec.LabelControllerID])
	})
	return out
}

// printHostGCResult prints one result container.
func printHostGCResult(w io.Writer, c container.Summary) {
	fmt.Fprintf(w, "controller %s\n", c.Labels[spec.LabelControllerID])
	fmt.Fprintf(w, "  result     %s (created %s)\n", summaryName(c), hostgc.FormatTime(time.Unix(c.Created, 0)))
	summary, notices := hostgc.ResultFields(c.Labels)
	for _, kv := range summary {
		fmt.Fprintf(w, "  %-28s %s\n", kv[0], kv[1])
	}
	if len(notices) == 0 {
		fmt.Fprintln(w, "  notices    none in the last 7 days")
		return
	}
	fmt.Fprintln(w, "  notices")
	for _, kv := range notices {
		fmt.Fprintf(w, "    %-26s %s\n", kv[0], kv[1])
	}
}
