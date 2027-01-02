package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legionbench"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const usage = "usage: legionbench load [flags]; legionbench load -h lists its flags"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	command, args := os.Args[1], os.Args[2:]
	var err error
	switch command {
	case "load":
		err = load(args)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "legionbench %s: %v\n", command, err)
		os.Exit(1)
	}
}

func load(args []string) error {
	flags := flag.NewFlagSet("load", flag.ExitOnError)
	var spec legionbench.Spec
	var database, now string
	flags.StringVar(&database, "database", "", "the Postgres URL to write into (required); the server must have migrated it")
	flags.StringVar(&spec.StateURL, "state-url", "", "the daemon INFRA's legion_settings row names (required): the stand-in's URL")
	flags.Uint64Var(&spec.Seed, "seed", 5577, "the seed of every random draw")
	flags.Float64Var(&spec.Scale, "scale", 1, "the share of INFRA's stated rate to write, above 0 and at most 1")
	flags.BoolVar(&spec.TenTimes, "ten-times", false, "write ten times the stated run rate")
	flags.StringVar(&now, "now", "", "the moment every history ends at, RFC 3339; the current UTC midnight by default")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if database == "" {
		return errors.New("name the database with -database")
	}
	spec.Now = time.Now().UTC().Truncate(24 * time.Hour)
	if now != "" {
		at, err := time.Parse(time.RFC3339, now)
		if err != nil {
			return fmt.Errorf("read -now %q as a moment: %w", now, err)
		}
		spec.Now = at.UTC()
	}
	ctx := context.Background()
	opened, err := store.Open(ctx, database)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer opened.Pool.Close()
	started := time.Now()
	logf := func(format string, args ...any) {
		fmt.Fprintf(os.Stderr, "legionbench: "+format+"\n", args...)
	}
	logf("loading seed %d at scale %g (ten times the run rate: %t), ending at %s, INFRA's daemon at %s",
		spec.Seed, spec.Scale, spec.TenTimes, spec.Now.Format(time.RFC3339), spec.StateURL)
	counts, err := legionbench.Load(ctx, opened, spec, logf)
	if err != nil {
		return err
	}
	for _, line := range counts.Lines() {
		fmt.Printf("RESULT load %s\n", line)
	}
	fmt.Printf("RESULT load seconds=%.0f\n", time.Since(started).Seconds())
	return nil
}
