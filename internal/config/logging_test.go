package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xeipuuv/gojsonschema"
)

const loggingTestRunnerImage = `runner_image = "ghcr.io/example/runner@sha256:0000000000000000000000000000000000000000000000000000000000000000"` + "\n"

func loadLoggingTOML(t *testing.T, body string) Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(loggingTestRunnerImage+body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestLoggingFileUnsetByDefault(t *testing.T) {
	if got := loadLoggingTOML(t, "").Logging.File; got != "" {
		t.Errorf("Logging.File = %q, want empty when [logging] is omitted", got)
	}
	if got := loadLoggingTOML(t, "[logging]\n").Logging.File; got != "" {
		t.Errorf("Logging.File = %q, want empty when file is omitted", got)
	}
}

func TestLoggingFileIsRead(t *testing.T) {
	const want = "/var/log/garm-provider-docker/provider.log"
	got := loadLoggingTOML(t, "[logging]\nfile = \""+want+"\"\n").Logging.File
	if got != want {
		t.Errorf("Logging.File = %q, want %q", got, want)
	}
}

func TestLoggingLevelUnsetByDefault(t *testing.T) {
	if got := loadLoggingTOML(t, "").Logging.Level; got != "" {
		t.Errorf("Logging.Level = %q, want empty (info) when [logging] is omitted", got)
	}
	if got := loadLoggingTOML(t, "[logging]\nfile = \"/var/log/p.log\"\n").Logging.Level; got != "" {
		t.Errorf("Logging.Level = %q, want empty (info) when level is omitted", got)
	}
}

func TestLoggingLevelValidation(t *testing.T) {
	tests := []struct {
		level  string
		wantOK bool
	}{
		{level: "", wantOK: true},
		{level: "debug", wantOK: true},
		{level: "info", wantOK: true},
		{level: "warn", wantOK: true},
		{level: "warning", wantOK: true},
		{level: "error", wantOK: true},
		{level: "DEBUG", wantOK: false},
		{level: " info", wantOK: false},
		{level: "verbose", wantOK: false},
		{level: "trace", wantOK: false},
		{level: "fatal", wantOK: false},
	}
	for _, tt := range tests {
		t.Run("level="+tt.level, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			body := loggingTestRunnerImage + "[logging]\nlevel = \"" + tt.level + "\"\n"
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if tt.wantOK {
				if err != nil {
					t.Fatalf("Load with level %q: %v", tt.level, err)
				}
				if cfg.Logging.Level != tt.level {
					t.Errorf("Logging.Level = %q, want %q", cfg.Logging.Level, tt.level)
				}
				return
			}
			if err == nil {
				t.Fatalf("Load with level %q = nil error, want a config error", tt.level)
			}
			for _, want := range []string{"[logging]", "level", "debug, info, warn, warning, error"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q should contain %q", err, want)
				}
			}
		})
	}
}

func TestLoggingSchemaAcceptsFileAndRejectsUnknownKey(t *testing.T) {
	schema, err := gojsonschema.NewSchema(gojsonschema.NewStringLoader(JSONSchema()))
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	cases := map[string]bool{
		`{"runner_image":"x","logging":{"file":"/var/log/p.log"}}`: true,
		`{"runner_image":"x","logging":{}}`:                        true,
		`{"runner_image":"x","logging":{"file":5}}`:                false,
		`{"runner_image":"x","logging":{"fle":"/var/log/p.log"}}`:  false,
		`{"runner_image":"x","logging":{"level":"debug"}}`:         true,
		`{"runner_image":"x","logging":{"level":"info"}}`:          true,
		`{"runner_image":"x","logging":{"level":"warn"}}`:          true,
		`{"runner_image":"x","logging":{"level":"warning"}}`:       true,
		`{"runner_image":"x","logging":{"level":"error"}}`:         true,
		`{"runner_image":"x","logging":{"level":""}}`:              true,
		`{"runner_image":"x","logging":{"level":"DEBUG"}}`:         false,
		`{"runner_image":"x","logging":{"level":"verbose"}}`:       false,
		`{"runner_image":"x","logging":{"level":1}}`:               false,
	}
	for doc, wantValid := range cases {
		res, err := schema.Validate(gojsonschema.NewStringLoader(doc))
		if err != nil {
			t.Fatalf("validate %s: %v", doc, err)
		}
		if res.Valid() != wantValid {
			t.Errorf("schema validity of %s = %v, want %v (%v)", doc, res.Valid(), wantValid, res.Errors())
		}
	}
}
