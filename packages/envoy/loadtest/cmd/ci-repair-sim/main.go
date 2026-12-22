// Command ci-repair-sim is W2-E4 Step 6's rig (loadtest/cievents/README.md, "Step 6"): it drives
// a simulated GitHub CI through the real listener to Dispatch, withholds deliveries and records
// each one it withholds, serves a GitHub stand-in that answers the CI repair's reads from the true
// state, seeds Dispatch's CI record, and reports what the repair read against what it was owed.
//
//	ci-repair-sim keygen -out <file>      the App's private key, which Dispatch signs with
//	ci-repair-sim run [flags]             the stand-in, the traffic and the observers
//	ci-repair-sim seed [flags]            30 days of the CI record, the askable heads, given-up rows
//	ci-repair-sim explain [flags]         the repair step's query over the record, EXPLAIN ANALYZE
//	ci-repair-sim report [flags]          report.json and report.md from a run's files
//	ci-repair-sim d7bench [flags]         plan D7's bounded-marks candidate measured over the seed
package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: ci-repair-sim keygen|run|seed|explain|query|report|d7bench [flags]")
	}
	switch args[0] {
	case "keygen":
		return keygen(args[1:])
	case "run":
		return runCmd(ctx, args[1:])
	case "seed":
		return seedCmd(ctx, args[1:])
	case "explain":
		return explainCmd(ctx, args[1:])
	case "query":
		return queryCmd(args[1:], os.Stdout)
	case "report":
		return reportCmd(args[1:])
	case "d7bench":
		return d7benchCmd(ctx, args[1:])
	}
	return fmt.Errorf("unknown command %q: want keygen, run, seed, explain, query, report or d7bench", args[0])
}

// keygen writes a new 2048-bit RSA key in PKCS1 PEM to -out, as GitHub's "Generate a private key"
// gives an App's.
func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	out := fs.String("out", "", "the PEM file to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("keygen needs -out")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	return os.WriteFile(*out, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), 0o600)
}
