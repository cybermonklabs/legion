package main

import (
	"fmt"
	"io"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: natsfloor VERSION...")
		return 2
	}
	for _, version := range args {
		var err error
		if refusal := natsversion.ListenerRefusal(version); refusal != nil {
			_, err = fmt.Fprintf(stdout, "refused\t%s\t%s\n", version, refusal)
		} else {
			_, err = fmt.Fprintf(stdout, "taken\t%s\n", version)
		}
		if err != nil {
			return writeFailed(stderr, err)
		}
	}
	return 0
}

func writeFailed(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintf(stderr, "natsfloor: could not write the answer: %v\n", err)
	return 1
}
