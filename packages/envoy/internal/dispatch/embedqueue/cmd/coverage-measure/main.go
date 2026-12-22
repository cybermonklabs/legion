package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/pgdsn"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	const usage = "usage: coverage-measure {scale|reads} --database-url <url> [flags]"
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println(usage)
		return nil
	}
	if len(args) == 0 {
		return errors.New("--database-url is required; " + usage)
	}
	if args[0] != "scale" && args[0] != "reads" {
		return errors.New(usage)
	}
	mode := args[0]
	flags := flag.NewFlagSet("coverage-measure "+mode, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	databaseURL := flags.String("database-url", "", "PostgreSQL URL for this measurement (required)")
	timeout := flags.Duration("timeout", 3*time.Hour, "deadline for the measurement")
	var scales, repoRoot, identity *string
	var serve *bool
	if mode == "scale" {
		scales = flags.String("scales", "1 2", "space-separated positive scales (at least two)")
		repoRoot = flags.String("repo-root", ".", "checkout containing docs/ and skills/ (pass the checkout path with bazel run)")
		serve = flags.Bool("serve", false, "leave a copy of the largest corpus for dispatch-measure")
	} else {
		identity = flags.String("identity", "", "embedding identity (defaults to the seeded issue's model)")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stdout)
			flags.PrintDefaults()
			return nil
		}
		return errors.New(pgdsn.FlagRefusal(flags.Name(), err))
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments; give the database as --database-url")
	}
	if strings.TrimSpace(*databaseURL) == "" {
		if mode == "scale" {
			return errors.New("coverage-measure scale: --database-url must name a PostgreSQL server on which the command may create and drop databases; packages/envoy/scripts/coverage-scale.sh starts one")
		}
		return errors.New("coverage-measure reads: --database-url must name a measurement database seeded with cmd/dispatch-seed")
	}
	if *timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	if mode == "reads" {
		return embedqueue.MeasureCoverageReads(ctx, *databaseURL, *identity)
	}
	return embedqueue.MeasureCoverageScale(ctx, *databaseURL, *scales, *repoRoot, *serve)
}
