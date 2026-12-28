package verify

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestProductionCodeDoesNotImportOSExec needs no Docker daemon, so it carries no build
// tag. The provider talks to the daemon only through internal/docker.Client and never
// runs the docker CLI.
func TestProductionCodeDoesNotImportOSExec(t *testing.T) {
	got, err := productionFilesImporting(filepath.Join("..", ".."), "os/exec")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("production files import os/exec: %v; use internal/docker.Client instead", got)
	}
}

func TestProductionFilesImporting(t *testing.T) {
	const execSrc = "package p\n\nimport run \"os/exec\"\n\nvar _ = run.Command\n"
	tests := []struct {
		name    string
		files   map[string]string
		want    []string
		wantErr bool
	}{
		{name: "main.go", files: map[string]string{"main.go": execSrc}, want: []string{"main.go"}},
		{name: "cmd and internal", files: map[string]string{"cmd/a/a.go": execSrc, "internal/b/b.go": execSrc}, want: []string{"cmd/a/a.go", "internal/b/b.go"}},
		{name: "tests, testdata and other directories are skipped", files: map[string]string{"internal/b/b_test.go": execSrc, "internal/b/testdata/c.go": execSrc, "other/d.go": execSrc}},
		{name: "a mention that is not an import", files: map[string]string{"internal/b/b.go": "package p\n\n// os/exec\nconst s = \"os/exec\"\n"}},
		{name: "unparsable file", files: map[string]string{"internal/b/b.go": "not go"}, wantErr: true},
		{name: "missing main.go", files: map[string]string{"main.go": ""}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{"main.go": "package main\n", "internal/ok.go": "package internal\n"}
			for name, src := range tt.files {
				files[name] = src
			}
			for name, src := range files {
				if src == "" {
					continue
				}
				path := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			got, err := productionFilesImporting(root, "os/exec")
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

// productionFilesImporting returns the non-test Go files in main.go, cmd/ and internal/
// under root that import pkg, as slash-separated paths relative to root. Only cmd/ may
// be absent; any other file it cannot read or parse is an error.
func productionFilesImporting(root, pkg string) ([]string, error) {
	var found []string
	check := func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			name, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return fmt.Errorf("%s: import %s: %w", path, imp.Path.Value, err)
			}
			if name == pkg {
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				found = append(found, filepath.ToSlash(rel))
				break
			}
		}
		return nil
	}
	for _, name := range []string{"main.go", "cmd", "internal"} {
		path := filepath.Join(root, name)
		if _, err := os.Stat(path); name == "cmd" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := filepath.WalkDir(path, check); err != nil {
			return nil, err
		}
	}
	return found, nil
}
