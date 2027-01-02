// Command quinttrace writes the ITF traces of one `quint run` with the runner that the model replay
// tests use, and the record of that run, for a build action that archives them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/cybermonklabs/legion/packages/envoy/modelreplay/quintrun"
)

const usage = "usage: quinttrace --quint=<quint> --home=<QUINT_HOME> --model=<model> [--module=<module>] " +
	"--seed=<seed> --traces=<n> --samples=<n> --steps=<n> --out=<dir> --record=<file>"

func main() {
	log.SetFlags(log.Lshortfile)
	log.SetPrefix("quinttrace: ")
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	var opts quintrun.Options
	quint := flag.String("quint", "", "the pinned quint executable")
	home := flag.String("home", "", "QUINT_HOME, the directory that holds the pinned evaluator")
	out := flag.String("out", "", "the directory that the traces go to")
	record := flag.String("record", "", "the file that the record of the run goes to")
	flag.StringVar(&opts.Main, "model", "", "the model file, relative to the working directory")
	flag.StringVar(&opts.Module, "module", "", "the module to run")
	flag.StringVar(&opts.Seed, "seed", "", "the seed of the run")
	flag.IntVar(&opts.Traces, "traces", 0, "the number of traces")
	flag.IntVar(&opts.Samples, "samples", 0, "the most samples")
	flag.IntVar(&opts.Steps, "steps", 0, "the most steps of a trace")
	flag.Parse()
	if flag.NArg() != 0 || *quint == "" || *home == "" || *out == "" || *record == "" {
		return errors.New(usage)
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	paths := []*string{quint, home, out}
	for _, path := range paths {
		if *path, err = filepath.Abs(*path); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if _, err := quintrun.RunTo(ctx, os.Stderr, *quint, quintrun.Environment(os.Environ(), *home), root, opts, *out); err != nil {
		return fmt.Errorf("%s: %w", quintrun.Record(opts), err)
	}
	return os.WriteFile(*record, []byte(quintrun.Record(opts)+"\n"), 0o644)
}
