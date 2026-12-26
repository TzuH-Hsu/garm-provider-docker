//go:build dockerverify

package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// TestLiveRecreatedVolumeGetsTheMountsLabels confirms what docker.FakeClient models and
// every label-scoped cleanup relies on (ADR-004): creating a container recreates a
// missing named volume, with the labels in the mount.
func TestLiveRecreatedVolumeGetsTheMountsLabels(t *testing.T) {
	ctx := context.Background()
	p := newLiveProvider(t)
	if err := p.ensureImage(ctx, liveImage); err != nil {
		t.Fatalf("ensureImage: %v", err)
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	name := "garm-volume-live-" + hex.EncodeToString(b[:])
	labels := map[string]string{"garm-live-test": name}

	t.Cleanup(func() { _ = p.cli.VolumeRemove(context.Background(), name, true) })
	created, err := p.cli.ContainerCreate(ctx, &container.Config{Image: liveImage},
		&container.HostConfig{Mounts: []mount.Mount{spec.NamedWorkspaceMount(name, labels)}}, nil, nil, name)
	if err != nil {
		t.Fatalf("ContainerCreate: %v", err)
	}
	t.Cleanup(func() {
		_ = p.cli.ContainerRemove(context.Background(), created.ID, container.RemoveOptions{Force: true})
	})

	v, err := p.cli.VolumeInspect(ctx, name)
	if err != nil {
		t.Fatalf("the daemon did not recreate the volume: %v", err)
	}
	if !maps.Equal(v.Labels, labels) {
		t.Errorf("recreated volume has labels %v, want %v", v.Labels, labels)
	}
}
