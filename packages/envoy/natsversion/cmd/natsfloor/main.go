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
	"strings"

	"github.com/sjawhar/envoy/natsversion"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "-releases" {
		return answer(stdout, stderr, natsversion.FixedReleases+"\n")
	}
	if len(args) == 0 {
		// Exit 2 says the call named nothing, whether or not stderr takes the usage line.
		_, _ = fmt.Fprintln(stderr, "usage: natsfloor VERSION... | natsfloor -releases")
		return 2
	}
	var answers strings.Builder
	for _, version := range args {
		if err := natsversion.Refusal(version); err != nil {
			fmt.Fprintf(&answers, "refused\t%s\t%s\n", version, err)
			continue
		}
		fmt.Fprintf(&answers, "taken\t%s\n", version)
	}
	return answer(stdout, stderr, answers.String())
}

// answer writes text, the whole answer, on stdout and exits 0, or exits 1 when stdout does not take
// it: a caller reads the answer and not the exit, so a 0 would pass a missing or cut answer off as
// whole.
func answer(stdout, stderr io.Writer, text string) int {
	if _, err := io.WriteString(stdout, text); err != nil {
		// Exit 1 says the answer is not whole, whether or not stderr takes this line.
		_, _ = fmt.Fprintf(stderr, "natsfloor: could not write the answer: %v\n", err)
		return 1
	}
	return 0
}
