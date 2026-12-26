package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/mod/modfile"
)

func TestGeneratedModuleGoVersionFloor(t *testing.T) {
	for _, tc := range []struct{ name, detected, want string }{
		{"missing", "", "1.26"},
		{"invalid", "not-a-version", "1.26"},
		{"old", "1.25.9", "1.26"},
		{"floor", "1.26", "1.26"},
		{"newer-patch", "1.26.5", "1.26.5"},
		{"newer", "1.27.5", "1.27.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := generatedModuleGoVersion(tc.detected); got != tc.want {
				t.Fatalf("detected %q: got %q, want %q", tc.detected, got, tc.want)
			}
		})
	}
}

func TestGeneratedModulePreservesExistingManifest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "go.mod")
	original := "module example.invalid/existing\n\ngo 1.26\n\nrequire github.com/GoCodeAlone/modular v1.15.0\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := generateGoModFile(dir, &ModuleOptions{PackageName: "existing"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatal("existing explicit manifest was overwritten")
	}
}

func TestGeneratedGoldenModuleSharesSupportedPin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "go.mod")
	if err := generateGoldenGoMod(&ModuleOptions{PackageName: "goldenmodule"}, path); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := modfile.Parse(path, contents, nil)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Go == nil || manifest.Go.Version != generatedModuleGoFloor {
		t.Fatal("golden Go floor differs from standalone floor")
	}
	for _, dep := range manifest.Require {
		if dep.Mod.Path == generatedModularModulePath && dep.Mod.Version == generatedModularVersion {
			return
		}
	}
	t.Fatal("golden module does not share supported standalone pin")
}
