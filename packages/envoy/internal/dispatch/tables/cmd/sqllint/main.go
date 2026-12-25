// Command sqllint checks and edits the lists of Dispatch's SQL sites.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqllint"
)

func main() {
	if err := sqllint.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "sqllint:", err)
		os.Exit(1)
	}
}
