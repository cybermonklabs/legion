package main

import (
	"bytes"
	"os"
	"testing"
)

func TestTheBlockViewsAreTheGeneratorsOutput(t *testing.T) {
	t.Parallel()
	manifest, err := os.ReadFile("../schema/blocks.json")
	if err != nil {
		t.Fatal(err)
	}
	want, err := generate(manifest)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("../block_views_generated.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("block_views_generated.go differs from the manifest; from packages/envoy run %s", generateCommand)
	}
}
