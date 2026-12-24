package main

import (
	"fmt"
	"os"
)

const (
	manifestFile = "internal/dispatch/pmdoc/schema/blocks.json"
	outputFile   = "internal/dispatch/pmdoc/block_views_generated.go"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "genviews:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	manifestPath, outputPath := manifestFile, outputFile
	switch len(args) {
	case 0:
	case 2:
		manifestPath, outputPath = args[0], args[1]
	default:
		return fmt.Errorf("usage: %s [manifest output]", generateCommand)
	}
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	views, err := generate(manifest)
	if err != nil {
		return fmt.Errorf("generate from %s: %w", manifestPath, err)
	}
	return os.WriteFile(outputPath, views, 0o644)
}
