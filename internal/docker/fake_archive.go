package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"path"

	"github.com/docker/docker/api/types/container"
)

// CopyFromContainer serves a file from ContainerFiles as the daemon's archive
// endpoint does: a tar stream holding one entry named after the path's base. It works
// on a stopped container, like the real endpoint, and is NotFound for a missing
// container or path.
func (f *FakeClient) CopyFromContainer(_ context.Context, containerID, srcPath string) (io.ReadCloser, container.PathStat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.CopyFromContainerErr != nil {
		return nil, container.PathStat{}, f.CopyFromContainerErr
	}
	c := f.find(containerID)
	if c == nil {
		return nil, container.PathStat{}, notFoundf("container %s not found", containerID)
	}
	content, ok := f.ContainerFiles[c.name][srcPath]
	if !ok {
		return nil, container.PathStat{}, notFoundf("Could not find the file %s in container %s", srcPath, containerID)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	name := path.Base(srcPath)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
		return nil, container.PathStat{}, err
	}
	if _, err := tw.Write(content); err != nil {
		return nil, container.PathStat{}, err
	}
	if err := tw.Close(); err != nil {
		return nil, container.PathStat{}, err
	}
	return io.NopCloser(&buf), container.PathStat{Name: name, Size: int64(len(content)), Mode: 0o600}, nil
}
