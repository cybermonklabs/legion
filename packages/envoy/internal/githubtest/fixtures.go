package githubtest

import (
	"embed"
	"testing"
)

//go:embed testdata/*
var fixtures embed.FS

// ReadFixture reads a file from the shared testdata directory, independent of the test's working directory.
func ReadFixture(t testing.TB, name string) []byte {
	t.Helper()
	data, err := fixtures.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read GitHub fixture %q: %v", name, err)
	}
	return data
}
