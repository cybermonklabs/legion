package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/storesites"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] == "" {
		fmt.Fprintln(os.Stderr, "indexgen: expected the semantic_index action's output path")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "indexgen:", err)
		os.Exit(1)
	}
}

func run(out string) error {
	list, err := storesites.Load()
	if err != nil {
		return err
	}
	index, err := produce(".", list)
	if err != nil {
		return err
	}
	if err := storesites.WriteIndex(out, index); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "indexgen: wrote %d obligations from %d packages to %s\n", len(index.Sites), len(index.Packages), out)
	return nil
}
