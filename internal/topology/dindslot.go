package topology

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// leaseCleanupTimeout bounds removing a lease that failed to start, under a context
// detached from the caller's.
const leaseCleanupTimeout = 30 * time.Second

// CreateSlotLease creates and starts a DinD slot lease named name (ADR-006, Lease).
// Docker answers a second container of one name with 409, so won=false with a nil
// error means another process holds the slot. A lease that was created but did not
// start is removed again. Any other error is returned; a lease the daemon may have
// recorded despite it carries the caller's labels, so the caller's cleanup finds it.
func (m *Manager) CreateSlotLease(ctx context.Context, name, image string, labels map[string]string, slotVolume string) (id string, won bool, err error) {
	cfg, hostCfg := spec.BuildDindSlotLeaseContainer(image, labels, slotVolume)
	created, err := m.cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, name)
	if err != nil {
		if cerrdefs.IsConflict(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("failed to create slot lease %q: %w", name, err)
	}
	if err := m.cli.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		startErr := fmt.Errorf("failed to start slot lease %q: %w", name, err)
		if rerr := m.RemoveSlotContainer(ctx, created.ID); rerr != nil {
			return "", false, errors.Join(startErr, rerr)
		}
		return "", false, startErr
	}
	return created.ID, true, nil
}

// RemoveSlotContainer force-removes a lease or claim container by ID under a detached,
// bounded context, with its anonymous volumes: the dind image declares
// VOLUME /var/lib/docker, so Docker gives every container of it one at create time,
// even one that never starts. NotFound counts as removed.
func (m *Manager) RemoveSlotContainer(ctx context.Context, id string) error {
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaseCleanupTimeout)
	defer cancel()
	if err := m.cli.ContainerRemove(rmCtx, id, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("failed to remove slot container %s: %w", id, err)
	}
	return nil
}

// OtherSlotReferences returns the names of every container, in any state, that
// references slotVolume, except selfID. A lease must be the slot's only reference
// before anything runs on it: another reference means the one-daemon-per-data-root
// invariant was broken out of band (ADR-006, Lease).
func (m *Manager) OtherSlotReferences(ctx context.Context, slotVolume, selfID string) ([]string, error) {
	f := filters.NewArgs(filters.Arg("volume", slotVolume))
	list, err := m.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return nil, fmt.Errorf("failed to list containers referencing slot %q: %w", slotVolume, err)
	}
	var others []string
	for _, c := range list {
		if c.ID == selfID {
			continue
		}
		// The daemon's volume filter also matches a mount destination of that name.
		// A summary that lists mounts and none of them is the slot is not a user;
		// one without mounts is counted, failing closed.
		if len(c.Mounts) > 0 && !mountsVolume(c.Mounts, slotVolume) {
			continue
		}
		others = append(others, containerDisplayName(c))
	}
	return others, nil
}

// mountsVolume reports whether mounts include the named volume.
func mountsVolume(mounts []container.MountPoint, name string) bool {
	for _, mp := range mounts {
		if mp.Type == mount.TypeVolume && mp.Name == name {
			return true
		}
	}
	return false
}

// containerDisplayName returns a container's first name without the slash, or its ID.
func containerDisplayName(c container.Summary) string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	return c.ID
}

// DindSlotRef is a slot volume of this controller with the labels it was listed with.
type DindSlotRef struct {
	Name   string
	Labels map[string]string
}

// ListDindSlotVolumes returns this controller's DinD slot volumes that carry their full
// identity, for the idle GC and the low-free-space wipe. A slot created by another
// controller is that controller's to collect.
func (m *Manager) ListDindSlotVolumes(ctx context.Context) ([]DindSlotRef, error) {
	f := m.cacheVolumeFilter()
	f.Add("label", spec.LabelCacheKind+"="+string(spec.CacheKindDindState))
	list, err := m.cli.VolumeList(ctx, volume.ListOptions{Filters: f})
	if err != nil {
		return nil, fmt.Errorf("failed to list DinD slot volumes: %w", err)
	}
	var refs []DindSlotRef
	for _, v := range list.Volumes {
		if v == nil {
			continue
		}
		if v.Labels[spec.LabelCacheKind] != string(spec.CacheKindDindState) || v.Labels[spec.LabelControllerID] != m.controllerID {
			continue
		}
		if spec.ValidateCacheVolumeKind(v.Labels) != nil {
			continue
		}
		refs = append(refs, DindSlotRef{Name: v.Name, Labels: cloneLabelMap(v.Labels)})
	}
	return refs, nil
}
