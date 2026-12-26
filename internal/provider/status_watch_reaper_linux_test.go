//go:build linux

package provider

import (
	"errors"
	"testing"
)

func TestOrphansAreReapedReadsPID1(t *testing.T) {
	prev := readPID1Comm
	t.Cleanup(func() { readPID1Comm = prev })
	for _, tt := range []struct {
		comm string
		err  error
		want bool
		name string
	}{
		{"docker-init\n", nil, true, "docker-init"},
		{"garm\n", nil, false, "garm"},
		{"", errors.New("no access"), true, ""},
	} {
		readPID1Comm = func() (string, error) { return tt.comm, tt.err }
		if got, name := orphansAreReaped(); got != tt.want || name != tt.name {
			t.Errorf("PID 1 %q (%v): orphansAreReaped = %v, %q, want %v, %q", tt.comm, tt.err, got, name, tt.want, tt.name)
		}
	}
}
