package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legionbench"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const usage = "usage: legionbench load|standin|drive|compare [flags]; legionbench <subcommand> -h lists its flags"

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
	case "standin":
		err = standin(args)
	case "drive":
		err = drive(args)
	case "compare":
		err = compare(args)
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
	flags.BoolVar(&spec.FirstRead, "first-read", false, "leave issue_facts empty and no build in issue_facts_computed, and refuse to finish otherwise")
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
	logf("loading seed %d at scale %g (ten times the run rate: %t, first read: %t), ending at %s, INFRA's daemon at %s",
		spec.Seed, spec.Scale, spec.TenTimes, spec.FirstRead, spec.Now.Format(time.RFC3339), spec.StateURL)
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

func standin(args []string) error {
	flags := flag.NewFlagSet("standin", flag.ExitOnError)
	var database, listen, project string
	var cards int
	flags.StringVar(&database, "database", "", "the loaded database (required)")
	flags.StringVar(&listen, "listen", "127.0.0.1:13370", "the address to serve on")
	flags.StringVar(&project, "project", legionbench.Project, "the project whose daemon the stand-in is")
	flags.IntVar(&cards, "cards", legionbench.DefaultCards, "how many cards the state puts on the board")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if database == "" {
		return errors.New("name the database with -database")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	opened, err := store.Open(ctx, database)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	state, err := legionbench.StandInState(ctx, opened.Pool, project, cards)
	opened.Pool.Close()
	if err != nil {
		return err
	}
	handler, err := legionbench.StandIn(state)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	slots := len(state.Admission.Active)
	fmt.Printf("STANDIN serving %s's state at http://%s: %d cards, %d holding a slot, %d waiting, %d trees\n",
		project, listener.Addr(), len(state.Issues), slots, len(state.Admission.Waiting), len(state.Admission.Trees))
	if len(state.Issues) < cards {
		fmt.Printf("STANDIN the loaded history holds %d open issues with a working phase, fewer than the %d cards asked for\n",
			len(state.Issues), cards)
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
