// Command genbytealg writes genbytealg's overlay for pmdoc_counted_binary, whose
// go_coverage_test_binary action runs it as its overlay_tool in pmdoc's directory of the build's
// tree, with the SDK's GOROOT:
//
//	genbytealg GOROOT OVERLAY
//
// It writes OVERLAY, the JSON go test -c then reads by -overlay, and beside it the files that JSON
// names (genbytealg.Write).
package main

import (
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/genbytealg"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: genbytealg GOROOT OVERLAY")
		os.Exit(2)
	}
	pmdoc, err := os.Getwd()
	if err == nil {
		err = genbytealg.Write(os.Args[1], os.Args[1], pmdoc, os.Args[2])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "genbytealg:", err)
		os.Exit(1)
	}
}
