// Command natsfloor answers, for each nats-server version it is given, whether the floor the Envoy
// listener and the Legion daemon refuse a server by takes it: natsversion.Refusal, the one rule.
// It is that rule for a caller that is not Go, so none holds a copy of it: the host smoke of
// claude-envoy (packages/claude-envoy/scripts/smoke-session-title.sh), which refuses to start a
// nats-server the listener would refuse.
//
//	natsfloor VERSION...  one line per version: "taken\tVERSION" or "refused\tVERSION\tREASON"
//	natsfloor -releases   natsversion.FixedReleases, the releases every refusal names
//
// It exits 0 once it has answered, whatever the answers, so a caller reads the answer and not the
// exit, 1 when stdout did not take the whole answer, and 2 when it is given nothing to answer.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/natsversion"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "-releases" {
		if _, err := fmt.Fprintln(stdout, natsversion.FixedReleases); err != nil {
			return writeFailed(stderr, err)
		}
		return 0
	}
	if len(args) == 0 {
		// Exit 2 says the call named nothing, whether or not stderr takes the usage line.
		_, _ = fmt.Fprintln(stderr, "usage: natsfloor VERSION... | natsfloor -releases")
		return 2
	}
	for _, version := range args {
		var err error
		if refusal := natsversion.Refusal(version); refusal != nil {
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
	// The failure exit does not depend on whether stderr accepts the diagnostic.
	_, _ = fmt.Fprintf(stderr, "natsfloor: could not write the answer: %v\n", err)
	return 1
}
