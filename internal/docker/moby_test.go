package docker

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestNewMobyClient(t *testing.T) {
	tests := []struct {
		name       string
		dockerHost string
		wantErr    bool
	}{
		{
			name:       "unix socket host",
			dockerHost: "unix:///var/run/docker.sock",
		},
		{
			name:       "tcp host",
			dockerHost: "tcp://127.0.0.1:2375",
		},
		{
			name:       "host with no scheme separator is rejected",
			dockerHost: "not-a-valid-host",
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, err := NewMobyClient(tt.dockerHost)
			if tt.wantErr {
				if err == nil {
					t.Fatal("NewMobyClient succeeded, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("NewMobyClient returned unexpected error: %v", err)
			}
			if cli == nil {
				t.Fatal("NewMobyClient returned a nil client with no error")
			}
		})
	}
}

// TestMobyClientErrorsOmitPassword: the Docker client repeats the host it was given
// in its connection errors, and the provider logs them.
func TestMobyClientErrorsOmitPassword(t *testing.T) {
	const marker = "synthetic-marker" // stands in for the password
	for _, host := range []string{
		"tcp://user:" + marker + "@127.0.0.1:1",
		"http://user:" + marker + "@127.0.0.1:1",
		"tcp://user:" + marker + "@127.0.0.1:bad",
		"tcp://user:" + marker + "%40127.0.0.1:1",
		"user:" + marker + "@127.0.0.1:1",
	} {
		t.Run(host, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			cli, err := NewMobyClient(host)
			if err == nil {
				_, err = cli.(*mobyClient).Ping(ctx)
			}
			if err == nil {
				t.Fatal("no error for an unreachable or malformed host")
			}
			if strings.Contains(err.Error(), marker) {
				t.Errorf("error shows the password: %v", err)
			}
		})
	}
}

// TestWithoutUserinfo: only userinfo is removed, and a socket path is never touched.
func TestWithoutUserinfo(t *testing.T) {
	tests := []struct{ host, want string }{
		{"unix:///var/run/docker.sock", "unix:///var/run/docker.sock"},
		{"unix:///run/user@1000/docker%2f.sock", "unix:///run/user@1000/docker%2f.sock"},
		{"tcp://192.0.2.1:2375", "tcp://192.0.2.1:2375"},
		{"tcp://user:pw@192.0.2.1:2375/base", "tcp://192.0.2.1:2375/base"},
		{"tcp://user@[2001:db8::1]:2375", "tcp://[2001:db8::1]:2375"},
	}
	for _, tt := range tests {
		if got := withoutUserinfo(tt.host); got != tt.want {
			t.Errorf("withoutUserinfo(%q) = %q, want %q", tt.host, got, tt.want)
		}
	}
}
