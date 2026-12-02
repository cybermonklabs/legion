package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("tables", flag.ContinueOnError)
	lintPackages := flags.Bool("lint-packages", false, "write lint-packages.txt from the module notes")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *lintPackages {
		return writeLintPackages(ctx)
	}
	return errors.New("specify -lint-packages")
}

func writeLintPackages(ctx context.Context) error {
	patterns, err := tables.LintPackages(ctx, "../..")
	if err != nil {
		return err
	}
	const output = "internal/dispatch/tables/lint-packages.txt"
	return os.WriteFile(output, []byte(strings.Join(patterns, "\n")+"\n"), 0o644)
}
