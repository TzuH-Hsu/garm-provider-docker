package provider

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// slowClient is a daemon that does not answer the operation named slow: a call with a
// deadline waits it out. removeAnyway makes a slow remove take effect after the client
// gave up, as a real daemon's does.
type slowClient struct {
	docker.Client
	slow         string
	removeAnyway bool
}

func (c *slowClient) stall(ctx context.Context, op string) error {
	if op != c.slow {
		return nil
	}
	if _, ok := ctx.Deadline(); !ok {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func (c *slowClient) ContainerList(ctx context.Context, o container.ListOptions) ([]container.Summary, error) {
	if err := c.stall(ctx, "list"); err != nil {
		return nil, err
	}
	return c.Client.ContainerList(ctx, o)
}

func (c *slowClient) ContainerInspect(ctx context.Context, id string) (container.InspectResponse, error) {
	if err := c.stall(ctx, "inspect"); err != nil {
		return container.InspectResponse{}, err
	}
	return c.Client.ContainerInspect(ctx, id)
}

func (c *slowClient) CopyFromContainer(ctx context.Context, id, path string) (io.ReadCloser, container.PathStat, error) {
	if err := c.stall(ctx, "copy"); err != nil {
		return nil, container.PathStat{}, err
	}
	return c.Client.CopyFromContainer(ctx, id, path)
}

func (c *slowClient) ContainerRemove(ctx context.Context, id string, o container.RemoveOptions) error {
	if err := c.stall(ctx, "remove"); err != nil {
		if c.removeAnyway {
			_ = c.Client.ContainerRemove(context.WithoutCancel(ctx), id, o)
		}
		return err
	}
	return c.Client.ContainerRemove(ctx, id, o)
}

func (c *slowClient) ContainerCreate(ctx context.Context, cfg *container.Config, h *container.HostConfig, n *network.NetworkingConfig, pl *ocispec.Platform, name string) (container.CreateResponse, error) {
	if err := c.stall(ctx, "create"); err != nil {
		return container.CreateResponse{}, err
	}
	return c.Client.ContainerCreate(ctx, cfg, h, n, pl, name)
}

// A daemon that stalls anywhere in the trust check costs the delete no more than
// slotTrustTimeout, and leaves no trusted record, so the slot is wiped at its next lease.
func TestDeleteInstanceBoundsTheSlotTrustCheck(t *testing.T) {
	prev := slotTrustTimeout
	slotTrustTimeout = 50 * time.Millisecond
	t.Cleanup(func() { slotTrustTimeout = prev })

	for _, tt := range []struct {
		name string
		cli  slowClient
	}{
		{name: "list", cli: slowClient{slow: "list"}},
		{name: "marker inspect", cli: slowClient{slow: "inspect"}},
		{name: "attestation read", cli: slowClient{slow: "copy"}},
		{name: "marker remove", cli: slowClient{slow: "remove"}},
		{name: "marker remove that completes late", cli: slowClient{slow: "remove", removeAnyway: true}},
		{name: "record create", cli: slowClient{slow: "create"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := newTrustTestProvider(t)
			job := createOnSlot(t, p, fake)
			runnerFiles(fake, job, map[string][]byte{
				spec.SlotTrustAttestationPath: signed(t, markerKey(t, fake, job.slot), job.name, job.nonce),
			})
			cli := tt.cli
			cli.Client = fake
			p.cli = &cli

			logs := captureLogs(t)
			start := time.Now()
			if err := p.DeleteInstance(context.Background(), job.name); err != nil {
				t.Fatalf("DeleteInstance returned unexpected error: %v", err)
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("DeleteInstance took %s", took)
			}
			if containerExists(t, fake, spec.RunnerContainerName(job.name)) {
				t.Error("the allocation was not removed")
			}
			if containerExists(t, fake, spec.DindSlotTrustedName(job.slot)) {
				t.Error("a check that ran out of time left a trusted record")
			}
			if !strings.Contains(logs.String(), context.DeadlineExceeded.Error()) {
				t.Errorf("no log line says the check ran out of time:\n%s", logs)
			}
		})
	}
}
