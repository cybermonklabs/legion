// Command ask-repeat-table computes the table of the ask repeat replay from its verdict file alone,
// with no database (dispatch://INFRA-7188, plan Step 5): the stops of the bar's choice, the
// sample's settled share, the denominator, each bar's counts and share, and the bar chosen.
// askreplay.WriteTable says how each is computed.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/askreplay"
)

func main() {
	err := askreplay.RunTable(os.Args[1:], os.Stdout, os.Stderr)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	default:
		fmt.Fprintln(os.Stderr, "ask-repeat-table:", err)
		os.Exit(1)
	}
}
