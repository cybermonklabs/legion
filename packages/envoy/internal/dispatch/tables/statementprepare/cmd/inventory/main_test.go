package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestInventoryCommandRequiresItsDeclaredInputs(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"-root", "."},
		{"-out", "inventory.json"},
		{"-root", ".", "-out", "inventory.json", "-exports", "exports.json"},
		{"-root", ".", "-out", "inventory.json", "-srcdir", "."},
		{"-root", ".", "-out", "inventory.json", "extra"},
	} {
		var stderr bytes.Buffer
		if err := run(context.Background(), args, &stderr); err == nil {
			t.Errorf("arguments %v were accepted", args)
		}
	}
}

func TestInventoryCommandDoesNotPublishAnUnreadableScope(t *testing.T) {
	root := t.TempDir()
	exports := filepath.Join(t.TempDir(), "exports.json")
	if err := os.WriteFile(exports, []byte(`{"packages":{},"stdlib":"unused"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "inventory.json")
	var stderr bytes.Buffer
	err := run(context.Background(), []string{"-root", root, "-out", output, "-exports", exports, "-srcdir", "."}, &stderr)
	if err == nil {
		t.Fatal("a repository with no ownership notes was accepted")
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("an unreadable scope published an inventory: %v", err)
	}
}
