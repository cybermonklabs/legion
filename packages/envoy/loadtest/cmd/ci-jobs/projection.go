package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/loadtest/cijobs"
)

func projectionCommand(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("projection", flag.ContinueOnError)
	f.SetOutput(stderr)
	dir := f.String("dir", "", "private collection directory of the pinned uploaded evidence")
	inventory := f.String("inventory", "", "exact inventory JSON, with weighted distributions, use evidence and current framing")
	private := f.String("private", "", "private map bound to those exact inventory bytes")
	inputs := f.String("compact-inputs", "", "typed immutable input/evidence/source manifest")
	out := f.String("out", "", "fresh private directory for projection, compact distributions, execution evidence and short Markdown")
	check := f.String("check", "", "optional shaped projection claim to compare with this fresh computation (not the independent checker)")
	dispatch := f.String("dispatch", "dispatch", "Dispatch binary for fresh immutable artifact-version fetches")
	timeout := f.Duration("timeout", 165*time.Second, "bound of the whole invocation, its subprocesses included")
	budget := f.Duration("budget", 0, fmt.Sprintf("time after which the stream pass and the encoder gate each pause (default %s for the stream pass, %s for the gate)", cijobs.ProjectionStreamBudget, cijobs.DefaultEncoderBudget))
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *dir == "" || *inventory == "" || *private == "" || *inputs == "" || *out == "" || f.NArg() != 0 {
		fmt.Fprintln(stderr, "projection needs -dir, -inventory, -private, -compact-inputs and a fresh private -out")
		return 2
	}
	budgetSet := false
	f.Visit(func(fl *flag.Flag) { budgetSet = budgetSet || fl.Name == "budget" })
	if *timeout <= 0 || budgetSet && *budget <= 0 {
		fmt.Fprintln(stderr, "projection -timeout and -budget must be positive durations")
		return 2
	}
	var claim *cijobs.Projection
	if *check != "" {
		raw, err := os.ReadFile(*check)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err = cijobs.ValidateProjection(raw); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		claim = new(cijobs.Projection)
		if err = json.Unmarshal(raw, claim); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
	}
	// -timeout bounds real subprocesses too; a paused pass keeps hash-bound
	// stream/cache progress and cannot publish a partial projection.
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	p, err := cijobs.WriteProjection(ctx, cijobs.ProjectionOptions{Dir: *dir, Inventory: *inventory, Private: *private, CompactInputs: *inputs, Out: *out, Command: append([]string{"ci-jobs"}, args...), Fetch: cijobs.DispatchFetcher(*dispatch, os.Environ()), Claim: claim, Budget: *budget})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "PASS: projection of %s inventory version %d; three CI kinds; raw/count/source/provenance/coverage checks complete\n", p.Status, p.Inventory.Version)
	fmt.Fprintln(stdout, filepath.Join(*out, cijobs.ProjectionFile))
	fmt.Fprintln(stdout, filepath.Join(*out, cijobs.ProjectionDocument))
	for _, file := range p.Files {
		fmt.Fprintf(stdout, "%s sha256=%s\n", filepath.Join(*out, filepath.FromSlash(file.Path)), file.SHA256)
	}
	return 0
}
