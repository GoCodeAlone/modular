package contract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func extractIdentityFixture(t *testing.T, e *Extractor, code string) *Contract {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sample.go"), []byte("package sample\n"+code), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := e.ExtractFromDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDirectoryContractDeclarationIdentity(t *testing.T) {
	e := NewExtractor()
	old := extractIdentityFixture(t, e, `
// Store implements the Reader interface.
type Store struct{}
type (
  Reader interface{ Read() string }
  GroupConcrete struct{}
)
func (*Store) Read() string { return "" }
`)
	next := extractIdentityFixture(t, e, `
// Store implements Reader.
type Store struct{}
type (
  Reader interface{ Read() string }
  GroupConcrete struct{}
)
func (*Store) Read() string { return "" }
`)
	for _, c := range []*Contract{old, next} {
		if len(c.Interfaces) != 1 || c.Interfaces[0].Name != "Reader" {
			t.Errorf("actual declaration, not comment or sibling, must define interface: %+v", c.Interfaces)
		}
		if len(c.Types) != 2 || c.Types[0].Name != "GroupConcrete" || c.Types[1].Name != "Store" {
			t.Errorf("concrete types missing: %+v", c.Types)
		}
	}
	diff, err := NewDiffer().Compare(old, next)
	if err != nil || diff.Summary.HasBreakingChanges {
		t.Errorf("doc-only change falsely breaking: %+v, %v", diff, err)
	}
	changed := extractIdentityFixture(t, e, `type Store struct{}; type Reader struct{}; func (*Store) Read() string { return "" }`)
	diff, err = NewDiffer().Compare(next, changed)
	if err != nil || !diff.Summary.HasBreakingChanges {
		t.Errorf("real changed/removed declarations lost: %+v, %v", diff, err)
	} else {
		breaks := map[string]string{}
		for _, change := range diff.BreakingChanges {
			breaks[change.Item] = change.Type
		}
		if breaks["Reader"] != "removed_interface" || breaks["GroupConcrete"] != "removed_type" {
			t.Errorf("actual changed and removed type classes missing: %v", breaks)
		}
	}
}

func TestDirectoryContractConstructorDiscovery(t *testing.T) {
	e := NewExtractor()
	before := extractIdentityFixture(t, e, `
type Store struct{}
type Generic[T any] struct{}
type hidden struct{}
func NewStore(value string) *Store { return nil }
func NewGeneric[T any](value T) *Generic[T] { return nil }
func BuildHidden() hidden { return hidden{} }
func Ordinary() int { return 0 }
func privateFunc() {}
func (*Store) Method() {}
`)
	names := map[string]int{}
	for _, f := range before.Functions {
		names[f.Name]++
	}
	for _, name := range []string{"NewStore", "NewGeneric", "BuildHidden", "Ordinary"} {
		if names[name] != 1 {
			t.Errorf("expected exactly one package function %s, got %d", name, names[name])
		}
	}
	if names["privateFunc"] != 0 || names["Method"] != 0 {
		t.Fatalf("private function or method leaked: %v", names)
	}
	e.IncludePrivate = true
	private := extractIdentityFixture(t, e, `type Store struct{}; func privateFunc() {}; func init() {}; func init() {}; func _() {}; func (*Store) Method(){}`)
	if len(private.Functions) != 1 || private.Functions[0].Name != "privateFunc" {
		t.Errorf("explicit private function policy not preserved: %+v", private.Functions)
	}
	e.IncludePrivate = false
	after := extractIdentityFixture(t, e, `
type Store struct{}
type Generic[T any] struct{}
type hidden struct{}
func NewStore(value int) *Store { return nil }
func BuildHidden() hidden { return hidden{} }
func Ordinary() int { return 0 }
func NewAdded() *Store { return nil }
func (*Store) Method() {}
`)
	diff, err := NewDiffer().Compare(before, after)
	if err != nil {
		t.Fatal(err)
	}
	breaks := map[string]bool{}
	for _, b := range diff.BreakingChanges {
		breaks[b.Item] = true
	}
	if !breaks["NewStore"] || !breaks["NewGeneric"] {
		t.Errorf("constructor signature/removal not detected: %+v", diff.BreakingChanges)
	}
	found := false
	for _, a := range diff.AddedItems {
		if a.Item == "NewAdded" {
			found = true
		}
	}
	if !found {
		t.Errorf("constructor addition not detected: %+v", diff.AddedItems)
	}
}

func TestContractExtractionProfileCompatibility(t *testing.T) {
	e := NewExtractor()
	current := extractIdentityFixture(t, e, "type Store struct{}")
	raw, err := json.Marshal(current)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if p, ok := m["extraction_profile"].(string); !ok || p == "" {
		t.Error("new artifact must carry extraction profile")
	}
	legacy := &Contract{PackageName: "sample"}
	if diff, err := NewDiffer().Compare(legacy, current); err == nil || diff != nil || !strings.Contains(err.Error(), "regenerate") {
		t.Errorf("legacy/current must refuse comparison with recovery advice: %+v, %v", diff, err)
	}
	if diff, err := NewDiffer().Compare(current, legacy); err == nil || diff != nil {
		t.Errorf("current/legacy must refuse comparison: %+v, %v", diff, err)
	}
	e.IncludePrivate = true
	private := extractIdentityFixture(t, e, "type Store struct{}")
	if diff, err := NewDiffer().Compare(current, private); err == nil || diff != nil {
		t.Errorf("scope mismatch comparison admitted: %+v, %v", diff, err)
	}
	e.IncludePrivate = false
	e.IncludeTests = true
	withTests := extractIdentityFixture(t, e, "type Store struct{}")
	if diff, err := NewDiffer().Compare(current, withTests); err == nil || diff != nil {
		t.Errorf("test visibility mismatch admitted: %+v, %v", diff, err)
	}
	var unknown Contract
	if err := json.Unmarshal([]byte(`{"package_name":"sample","extraction_profile":"unknown.v99"}`), &unknown); err != nil {
		t.Fatal(err)
	}
	if diff, err := NewDiffer().Compare(&unknown, &unknown); err == nil || diff != nil {
		t.Errorf("unknown profile admitted: %+v, %v", diff, err)
	}
	if diff, err := NewDiffer().Compare(current, current); err != nil || diff.Summary.HasBreakingChanges {
		t.Errorf("same-profile identical source refused: %+v, %v", diff, err)
	}
	if diff, err := NewDiffer().Compare(legacy, legacy); err != nil || diff.Summary.HasBreakingChanges {
		t.Errorf("legacy/legacy existing comparison changed: %+v, %v", diff, err)
	}
}

// The directory parser intentionally considers all platform files. Like
// go/doc's former output, equal logical function declarations must not yield
// duplicate names; unlike an unordered map, ambiguity must refuse extraction.
func TestDirectoryContractPlatformDeclarations(t *testing.T) {
	for _, differing := range []bool{false, true} {
		name := "equivalent"
		if differing {
			name = "differing"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			// Reverse creation order from the stable filename order.
			stub := "//go:build !unix\n\npackage sample\n// Stub implementation.\nfunc NewTarget(other string) int { return 0 }\n"
			if differing {
				stub = strings.Replace(stub, "other string", "other int", 1)
			}
			if err := os.WriteFile(filepath.Join(dir, "z_stub.go"), []byte(stub), 0600); err != nil {
				t.Fatal(err)
			}
			unix := "//go:build unix\n\npackage sample\n// Unix implementation.\nfunc NewTarget(value string) int { return 0 }\n"
			if err := os.WriteFile(filepath.Join(dir, "a_unix.go"), []byte(unix), 0600); err != nil {
				t.Fatal(err)
			}
			e := NewExtractor()
			for range 20 {
				c, err := e.ExtractFromDirectory(dir)
				if differing {
					if c != nil || err == nil || !strings.Contains(err.Error(), "ambiguous package function") {
						t.Fatalf("different platform signatures must refuse extraction: %+v, %v", c, err)
					}
					continue
				}
				if err != nil || c == nil || len(c.Functions) != 1 {
					t.Fatalf("equivalent platform declarations produced duplicate names: %+v, %v", c, err)
				}
				fn := c.Functions[0]
				if fn.Name != "NewTarget" || filepath.Base(fn.Position.Filename) != "a_unix.go" || fn.DocComment != "Unix implementation.\n" {
					t.Fatalf("platform observation is not stable by source identity: %+v", fn)
				}
			}
		})
	}
}
