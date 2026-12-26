package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func FuzzLoad(f *testing.F) {
	for _, name := range []string{"config.full.toml", "config.minimal.toml"} {
		seed, err := os.ReadFile(filepath.Join("..", "..", "examples", name))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(seed)
	}
	f.Add([]byte("runner_image = \"r@sha256:" + strings.Repeat("0", 64) + "\"\n[resources]\nrunner_memory = \"8GiB\"\n"))
	f.Add([]byte("allow_unpinned_runner_image = true\nrunner_image = \"r\"\n[flavors.x]\nrunner_memory = \"1\"\n"))
	path := filepath.Join(f.TempDir(), "config.toml")

	f.Fuzz(func(t *testing.T, body []byte) {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			return
		}
		if err := cfg.Validate(); err != nil {
			t.Errorf("Load accepted a config that Validate rejects: %v", err)
		}
		for name := range cfg.Flavors {
			if _, err := cfg.EffectiveRunnerMemoryBytes(name); err != nil {
				t.Errorf("Load accepted flavor %q without a usable memory ceiling: %v", name, err)
			}
		}
	})
}

func FuzzParseCPUs(f *testing.F) {
	for _, seed := range []string{"2", "1.5", "0", "0.00", "0.001", "9223372036.854775807", "99999999999", "-1", "1e3"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if n, err := ParseCPUs(s); err == nil && n < 0 {
			t.Errorf("ParseCPUs(%q) = %d", s, n)
		}
		if n, err := ParsePositiveCPUs(s); err == nil && n <= 0 {
			t.Errorf("ParsePositiveCPUs(%q) = %d, which Docker takes for unlimited", s, n)
		}
	})
}

func FuzzParseByteSize(f *testing.F) {
	for _, seed := range []string{"8GiB", "512 mib", "0", "9223372036854775807", "8796093022208MiB", "1.5GiB", "-1"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if n, err := ParseByteSize(s); err == nil && n < 0 {
			t.Errorf("ParseByteSize(%q) = %d", s, n)
		}
		if n, err := ParsePositiveByteSize(s); err == nil && n <= 0 {
			t.Errorf("ParsePositiveByteSize(%q) = %d, which Docker takes for unlimited", s, n)
		}
	})
}
