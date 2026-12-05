package extraspecs

import (
	"encoding/json"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
)

func TestParseAcceptsDindCache(t *testing.T) {
	s, err := Parse(json.RawMessage(`{"dind_cache": true}`))
	if err != nil || !s.DindCache {
		t.Fatalf("Parse = %+v, %v, want dind_cache true", s, err)
	}
	if _, err := Parse(json.RawMessage(`{"dind_cache": "yes"}`)); err == nil {
		t.Error("a non-boolean dind_cache was accepted")
	}
}

func TestCheckDindCache(t *testing.T) {
	enabled := testConfig()
	enabled.DindCache.Enabled = true
	disabled := testConfig()

	tests := []struct {
		name    string
		cfg     config.Config
		payload string
		wantErr bool
	}{
		{name: "not opted in", cfg: disabled, payload: `{}`},
		{name: "opted in, ceiling off", cfg: disabled, payload: `{"dind_cache": true, "dind_mode": "privileged-sidecar"}`, wantErr: true},
		{name: "opted in, no DinD", cfg: enabled, payload: `{"dind_cache": true}`, wantErr: true},
		{name: "opted in, privileged-sidecar", cfg: enabled, payload: `{"dind_cache": true, "dind_mode": "privileged-sidecar"}`},
		{name: "explicit false needs nothing", cfg: disabled, payload: `{"dind_cache": false}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Parse(json.RawMessage(tt.payload))
			if err != nil {
				t.Fatalf("Parse returned unexpected error: %v", err)
			}
			r, err := s.Resolve(tt.cfg)
			if err != nil {
				t.Fatalf("Resolve returned unexpected error: %v (dind_cache never fails Resolve)", err)
			}
			if err := CheckDindCache(tt.cfg, r); (err != nil) != tt.wantErr {
				t.Errorf("CheckDindCache = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestCheckDindCacheRejectsSysboxRunc(t *testing.T) {
	cfg := testConfig()
	cfg.DindCache.Enabled = true
	cfg.AllowedDindModes = append(cfg.AllowedDindModes, config.DindModeSysboxRunc)
	s, err := Parse(json.RawMessage(`{"dind_cache": true, "dind_mode": "sysbox-runc"}`))
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Resolve(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckDindCache(cfg, r); err == nil {
		t.Error("dind_cache was accepted with sysbox-runc")
	}
}
