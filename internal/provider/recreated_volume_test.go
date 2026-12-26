package provider

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// killedCreateClient ends a create as a killed process does: it runs before, creates the
// container named victim and panics with killed, so no rollback runs. The created-at
// labels of that request are set an hour back, past the sweep's in-flight deadline.
type killedCreateClient struct {
	*docker.FakeClient
	victim string
	before func()
}

type killed struct{}

func (c *killedCreateClient) ContainerCreate(ctx context.Context, cfg *container.Config, hostCfg *container.HostConfig, netCfg *network.NetworkingConfig, plat *ocispec.Platform, name string) (container.CreateResponse, error) {
	if name != c.victim {
		return c.FakeClient.ContainerCreate(ctx, cfg, hostCfg, netCfg, plat, name)
	}
	c.before()
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	cfg.Labels[spec.LabelCreatedAt] = old
	for _, m := range hostCfg.Mounts {
		if m.VolumeOptions != nil {
			m.VolumeOptions.Labels[spec.LabelCreatedAt] = old
		}
	}
	if resp, err := c.FakeClient.ContainerCreate(ctx, cfg, hostCfg, netCfg, plat, name); err != nil {
		return resp, err
	}
	panic(killed{})
}

// TestKilledCreateLeavesNoVolume: an allocation is torn down just before its create makes
// a container, which recreates the missing volumes, and the create is killed before its
// rollback. The next cleanup must still find those volumes by label.
func TestKilledCreateLeavesNoVolume(t *testing.T) {
	const name = "Test-Instance-01"
	victims := map[string]string{
		"runner":  spec.RunnerContainerName(name),
		"sidecar": spec.DindContainerName(name),
	}
	cleanups := map[string]func(*Provider) error{
		"SweepOrphans": func(p *Provider) error { return p.topo.SweepOrphans(context.Background()) },
		"TeardownAll":  func(p *Provider) error { return p.topo.TeardownAll(context.Background()) },
	}
	for role, victim := range victims {
		for cleanupName, cleanup := range cleanups {
			t.Run(role+"/"+cleanupName, func(t *testing.T) {
				srv := newJITMetadataServer(t)
				defer srv.Close()
				p, fake := newDindTestProvider(t)
				p.cli = &killedCreateClient{FakeClient: fake, victim: victim, before: func() {
					if _, err := p.topo.TeardownAllocation(context.Background(), name); err != nil {
						t.Errorf("teardown during the create: %v", err)
					}
				}}
				func() {
					defer func() {
						if r := recover(); r != (killed{}) {
							t.Fatalf("the create was not killed at the %s: %v", role, r)
						}
					}()
					_, err := p.CreateInstance(context.Background(), jitBootstrap(srv.URL))
					t.Errorf("CreateInstance returned %v", err)
				}()
				if n := len(allVolumes(t, fake)); n == 0 {
					t.Fatal("the killed create recreated no volume")
				}

				if err := cleanup(p); err != nil {
					t.Fatalf("%s returned unexpected error: %v", cleanupName, err)
				}
				for _, v := range allVolumes(t, fake) {
					t.Errorf("%s left volume %s with labels %v", cleanupName, v.Name, v.Labels)
				}
				if n := listAll(t, p); n != 0 {
					t.Errorf("%s left %d container(s)", cleanupName, n)
				}
			})
		}
	}
}

func allVolumes(t *testing.T, fake *docker.FakeClient) []*volume.Volume {
	t.Helper()
	list, err := fake.VolumeList(context.Background(), volume.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return list.Volumes
}

// TestVolumeMountLabels: a per-job volume's mount carries the labels its explicit
// creation gave it, and the mount of any volume that outlives the job carries none, so a
// recreated one is never taken for a validated cache or slot.
func TestVolumeMountLabels(t *testing.T) {
	const name = "Test-Instance-01"
	tests := []struct {
		name       string
		provider   func(*testing.T) (*Provider, *docker.FakeClient)
		extraSpecs string
		wantPerJob int
	}{
		{"caches and a per-job data root", func(t *testing.T) (*Provider, *docker.FakeClient) {
			p, fake := newCacheProvider(t, false)
			p.cfg.DindMode = config.DindModePrivilegedSidecar
			p.cfg.DindImage = "docker:dind@sha256:beefdead"
			p.cfg.StorageDriver = "overlay2"
			return p, fake
		}, "", 5},
		{"a DinD slot", func(t *testing.T) (*Provider, *docker.FakeClient) {
			p, fake := newSlotTestProvider(t)
			(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
			return p, fake
		}, `{"dind_cache": true}`, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newJITMetadataServer(t)
			defer srv.Close()
			p, fake := tt.provider(t)
			b := jitBootstrap(srv.URL)
			if tt.extraSpecs != "" {
				b.ExtraSpecs = []byte(tt.extraSpecs)
			}
			if _, err := p.CreateInstance(context.Background(), b); err != nil {
				t.Fatalf("CreateInstance returned unexpected error: %v", err)
			}

			perJob, lasting := 0, 0
			// The sidecar's name extends the runner's, so this finds both.
			for _, c := range createdNamed(fake, spec.RunnerContainerName(name)) {
				for _, m := range c.Mounts {
					if m.Type != mount.TypeVolume {
						continue
					}
					v, err := fake.VolumeInspect(context.Background(), m.Source)
					if err != nil {
						t.Fatal(err)
					}
					if v.Labels[spec.LabelInstanceName] == "" {
						lasting++
						if m.VolumeOptions != nil {
							t.Errorf("%s: the mount of the lasting volume %s has options %+v, want none", c.Name, m.Source, m.VolumeOptions)
						}
						continue
					}
					perJob++
					if m.VolumeOptions == nil {
						t.Errorf("%s: the mount of the per-job volume %s has no labels", c.Name, m.Source)
						continue
					}
					got, want := maps.Clone(m.VolumeOptions.Labels), maps.Clone(v.Labels)
					if _, err := time.Parse(time.RFC3339, got[spec.LabelCreatedAt]); err != nil {
						t.Errorf("%s: created-at of the mount of %s: %v", c.Name, m.Source, err)
					}
					delete(got, spec.LabelCreatedAt) // each creation has its own time
					delete(want, spec.LabelCreatedAt)
					if !maps.Equal(got, want) {
						t.Errorf("%s: mount labels of %s = %v, want the volume's %v", c.Name, m.Source, got, want)
					}
				}
			}
			if perJob != tt.wantPerJob || lasting == 0 {
				t.Errorf("%d per-job and %d lasting volume mounts, want %d and at least 1", perJob, lasting, tt.wantPerJob)
			}
		})
	}
}
