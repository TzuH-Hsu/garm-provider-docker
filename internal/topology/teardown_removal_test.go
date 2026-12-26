package topology

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// stalledTakeoverClient answers the first removal of one container with the daemon's 409
// and then never answers a removal of it, like a retry that takes over a removal that hangs.
type stalledTakeoverClient struct {
	*docker.FakeClient
	id    string
	calls int
}

func (c *stalledTakeoverClient) ContainerRemove(ctx context.Context, id string, opts container.RemoveOptions) error {
	if id != c.id {
		return c.FakeClient.ContainerRemove(ctx, id, opts)
	}
	c.calls++
	if c.calls == 1 {
		return c.FakeClient.ContainerRemove(ctx, id, opts)
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestRemovalWaitBoundsAStalledRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, fake := newManager(t)
		m.peerRemovalWait = 300 * time.Millisecond
		seedSlotAllocation(t, fake, "job-1")
		name := spec.DindContainerName("job-1")
		peerRemoving(fake, name, -1)
		info, err := fake.ContainerInspect(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		cli := &stalledTakeoverClient{FakeClient: fake, id: info.ID}
		m.cli = cli
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		_, err = m.TeardownAllocation(ctx, "job-1")

		if ctx.Err() != nil {
			t.Fatal("the teardown waited for the caller's deadline, not for its own")
		}
		if cli.calls < 2 {
			t.Fatalf("the removal was tried %d time(s), so no retry stalled", cli.calls)
		}
		if err == nil || !strings.Contains(err.Error(), "still not removed after") || !strings.Contains(err.Error(), "already in progress") {
			t.Errorf("TeardownAllocation = %v, want the daemon's 409 and the wait", err)
		}
		if !leaseExists(t, fake) {
			t.Error("the slot lease was released although the sidecar was not removed")
		}
	})
}

// partialListClient returns the containers together with an error, as the Docker SDK does
// when it cannot decode one field of the response, and drops the sidecar's labels.
type partialListClient struct{ *docker.FakeClient }

func (c *partialListClient) ContainerList(ctx context.Context, opts container.ListOptions) ([]container.Summary, error) {
	list, err := c.FakeClient.ContainerList(ctx, opts)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Labels[spec.LabelRole] == spec.RoleDind {
			list[i].Labels = nil
		}
	}
	return list, &json.UnmarshalTypeError{Value: "number", Field: "Labels"}
}

func TestTeardownRemovesNoContainerFromAPartialList(t *testing.T) {
	m, fake := newManager(t)
	seedSlotAllocation(t, fake, "job-1")
	m.cli = &partialListClient{FakeClient: fake}

	if _, err := m.TeardownAllocation(context.Background(), "job-1"); err == nil {
		t.Error("TeardownAllocation succeeded although the containers could not be listed")
	}
	if !leaseExists(t, fake) {
		t.Error("the slot lease was released although the sidecar is still there")
	}
}
