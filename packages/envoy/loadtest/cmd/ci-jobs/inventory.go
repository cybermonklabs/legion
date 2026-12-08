package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/loadtest/cijobs"
)

type paths []string

func (p *paths) String() string { return strings.Join(*p, ",") }
func (p *paths) Set(value string) error {
	if value == "" {
		return errors.New("name a file")
	}
	*p = append(*p, value)
	return nil
}

func summarizeCommand(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("summarize", flag.ContinueOnError)
	f.SetOutput(stderr)
	dir := f.String("dir", "", "private collection directory: population.json, each installation's state and its parts")
	parts := f.String("parts", "", "directory of the uploaded parts; default -dir")
	var states paths
	f.Var(&states, "state", "an installation's collection state; repeat for each; default each population installation's state in -dir")
	sweep := f.String("sweep", "", "sweep-readings.json of the inventory's window")
	sweepHour := f.String("sweep-hour", "", "optional sweep-readings.json of the combined busiest hour")
	proof := f.String("producer-proof", "", "the operator's JSON record of the deployed complete-list producer's check pass and image")
	out := f.String("out", "", "directory for the inventory, private map, Markdown and bounded raw-distribution/source-evidence files; default -dir")
	keyFrom := f.String("key-from", "", "an earlier ci-inventory-private.json whose opaque ids to keep; default the one in -out")
	if err := f.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *dir == "" || f.NArg() != 0 {
		fmt.Fprintln(stderr, "summarize requires -dir; -sweep and -producer-proof are needed for a complete inventory")
		return 2
	}
	if *out == "" {
		*out = *dir
	}
	keyPath := *keyFrom
	if keyPath == "" {
		keyPath = filepath.Join(*out, cijobs.PrivateInventoryFile)
	}
	var key []byte
	if raw, err := os.ReadFile(keyPath); err == nil {
		var private cijobs.PrivateInventory
		if err = json.Unmarshal(raw, &private); err != nil {
			fmt.Fprintln(stderr, "decode", keyPath, err)
			return 1
		}
		if key, err = hex.DecodeString(private.Key); err != nil {
			fmt.Fprintln(stderr, "the earlier private map's key:", err)
			return 1
		}
	} else if *keyFrom != "" || !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(stderr, err)
		return 1
	}
	s, err := cijobs.Summarize(cijobs.SummaryOptions{Dir: *dir, Parts: *parts, States: states, Sweep: *sweep, SweepHour: *sweepHour, ProducerProof: *proof, Out: *out, Key: key, Command: append([]string{"ci-jobs"}, args...)})
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, s.Inventory.FirstLine())
	for _, name := range []string{cijobs.InventoryFile, cijobs.PrivateInventoryFile, cijobs.InventoryDocument} {
		fmt.Fprintln(stdout, filepath.Join(*out, name))
	}
	for _, part := range s.Inventory.ReferencedFiles() {
		fmt.Fprintln(stdout, filepath.Join(*out, part.Path))
	}
	return 0
}

func verifyCommand(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("verify", flag.ContinueOnError)
	f.SetOutput(stderr)
	var o cijobs.VerifyOptions
	f.StringVar(&o.Inventory, "inventory", "", "the ci-inventory.json to verify")
	f.StringVar(&o.Private, "private", "", "its ci-inventory-private.json")
	f.StringVar(&o.Dir, "dir", "", "private collection directory: population.json, each installation's state and its parts")
	f.StringVar(&o.Parts, "parts", "", "directory of the uploaded parts; default -dir")
	var states, rereads paths
	f.Var(&states, "state", "an installation's collection state; repeat for each; default each population installation's state in -dir")
	f.StringVar(&o.Sweep, "sweep", "", "the window's sweep-readings.json")
	f.StringVar(&o.SweepHour, "sweep-hour", "", "the combined busiest hour's sweep-readings.json, where the inventory used one")
	f.StringVar(&o.ProducerProof, "producer-proof", "", "the producer proof the inventory was built with")
	f.Var(&rereads, "reread", "a ci-jobs reread result to hold the inventory to; repeat for each")
	if err := f.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if o.Inventory == "" || o.Private == "" || o.Dir == "" || f.NArg() != 0 {
		fmt.Fprintln(stderr, "verify requires -inventory, -private and -dir")
		return 2
	}
	o.States, o.Rereads = states, rereads
	findings, err := cijobs.Verify(o)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	for _, finding := range findings {
		fmt.Fprintf(stdout, "FAIL %s: %s\n", finding.Code, finding.Detail)
	}
	if len(findings) > 0 {
		fmt.Fprintf(stderr, "%d failed conditions\n", len(findings))
		return 1
	}
	fmt.Fprintln(stdout, "PASS: the inventory matches its population, every installation's state and its uploaded raw answers")
	return 0
}
