// Command ask-repeat-items is the judges' search of the ask repeat replay (dispatch://INFRA-7188,
// plan Step 5): over the replay's export alone, with no database, it lists the items that stood
// before an ask and hold given words, and prints one item whole as it stood then. Its help, and
// askreplay.RunItems, say how.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/askreplay"
)

func main() {
	err := askreplay.RunItems(os.Args[1:], os.Stdout, os.Stderr)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	default:
		fmt.Fprintln(os.Stderr, "ask-repeat-items:", err)
		os.Exit(1)
	}
}
