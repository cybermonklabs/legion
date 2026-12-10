package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenameDirectory(t *testing.T) {
	root := t.TempDir()
	source, destination := filepath.Join(root, "source"), filepath.Join(root, "destination")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, ".hidden"), []byte("complete\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".hidden", filepath.Join(source, "link")); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if status := run([]string{source, destination}, &stderr); status != 0 || stderr.Len() != 0 {
		t.Fatalf("status %d, stderr %q", status, &stderr)
	}
	after, err := os.Stat(destination)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("directory identity changed: %v", err)
	}
	if _, err := os.Lstat(source); !os.IsNotExist(err) {
		t.Fatalf("source remains: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(destination, ".hidden")); err != nil || string(got) != "complete\n" {
		t.Fatalf("hidden file = %q: %v", got, err)
	}
	if got, err := os.Readlink(filepath.Join(destination, "link")); err != nil || got != ".hidden" {
		t.Fatalf("link = %q: %v", got, err)
	}
}

func TestRenameErrors(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{nil, {"source"}, {"source", "destination", "extra"}} {
		var stderr bytes.Buffer
		if status := run(args, &stderr); status != 2 || !strings.Contains(stderr.String(), "usage:") {
			t.Fatalf("args %q: status %d, stderr %q", args, status, &stderr)
		}
	}
	source, destination := filepath.Join(root, "source"), filepath.Join(root, "missing", "destination")
	if err := os.Mkdir(source, 0o755); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if status := run([]string{source, destination}, &stderr); status != 1 || stderr.Len() == 0 {
		t.Fatalf("status %d, stderr %q", status, &stderr)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("failed rename removed source: %v", err)
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		t.Fatalf("failed rename created destination: %v", err)
	}
}

func TestRenamePreservesExistingDirectoryOnError(t *testing.T) {
	root := t.TempDir()
	source, destination := filepath.Join(root, "source"), filepath.Join(root, "destination")
	for _, path := range []string{source, destination} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "keep"), []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var stderr bytes.Buffer
	if status := run([]string{source, destination}, &stderr); status != 1 || stderr.Len() == 0 {
		t.Fatalf("status %d, stderr %q", status, &stderr)
	}
	for _, path := range []string{source, destination} {
		if got, err := os.ReadFile(filepath.Join(path, "keep")); err != nil || string(got) != path {
			t.Fatalf("failed rename changed %s: %q: %v", path, got, err)
		}
	}
}
