package storesites

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSemanticIndexRefusesMissingOrChangedInputs(t *testing.T) {
	root := t.TempDir()
	if _, err := ReadIndex(filepath.Join(root, "absent.json"), root, List{}, AuditSelection()); err == nil || !strings.Contains(err.Error(), "semantic index") {
		t.Fatalf("absent index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "source.go"), []byte("package source\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	list := List{Sites: []Site{{SiteKey: SiteKey{Package: "example", Function: "read", Call: "example.Open", Store: "A"}}}}
	index := &Index{Version: IndexVersion, Selection: AuditSelection()}
	if err := index.Bind(root, list, []string{"source.go"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "index.json")
	if err := WriteIndex(path, index); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadIndex(path, root, list, AuditSelection()); err != nil {
		t.Fatal(err)
	}
	if err := WriteIndex(path, index); err == nil {
		t.Fatal("an existing immutable index was replaced")
	}
	if err := os.WriteFile(filepath.Join(root, "added.go"), []byte("package source\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadIndex(path, root, list, AuditSelection()); err == nil || !strings.Contains(err.Error(), "added.go") {
		t.Fatalf("added source: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "added.go")); err != nil {
		t.Fatal(err)
	}
	changed := List{Sites: []Site{{SiteKey: SiteKey{Package: "example", Function: "read", Call: "example.Open", Store: "B"}}}}
	if _, err := ReadIndex(path, root, changed, AuditSelection()); err == nil || !strings.Contains(err.Error(), "register") {
		t.Fatalf("changed register: %v", err)
	}
	selection := AuditSelection()
	selection.GOARCH = "wrong-architecture"
	if _, err := ReadIndex(path, root, list, selection); err == nil || !strings.Contains(err.Error(), "build selection") {
		t.Fatalf("changed selection: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "source.go"), []byte("package changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadIndex(path, root, list, AuditSelection()); err == nil || !strings.Contains(err.Error(), "source.go") {
		t.Fatalf("changed source: %v", err)
	}
	index.Version = "storesites-semantic-v4"
	path = filepath.Join(root, "obsolete.json")
	if err := WriteIndex(path, index); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadIndex(path, root, list, AuditSelection()); err == nil || !strings.Contains(err.Error(), "version") {
		t.Fatalf("obsolete index: %v", err)
	}
}
