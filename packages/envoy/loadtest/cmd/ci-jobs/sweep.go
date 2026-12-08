package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/loadtest/cijobs"
)

type relayServices []string

func (s *relayServices) String() string { return strings.Join(*s, ",") }
func (s *relayServices) Set(value string) error {
	if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\n\r\"\\") {
		return errors.New("-relay-service needs an exact relay service name")
	}
	*s = append(*s, value)
	return nil
}
func sweepCommand(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("sweep-readings", flag.ContinueOnError)
	f.SetOutput(stderr)
	dir := f.String("dir", "", "private output directory for sweep-readings.json and raw source answers")
	project := f.String("project", "", "Google Cloud project to read with this pod's authorized identity")
	fromText := f.String("from", "", "inclusive RFC3339 window start")
	toText := f.String("to", "", "exclusive RFC3339 window end")
	var services relayServices
	f.Var(&services, "relay-service", "exact relay service name; repeat to include multiple relay services")
	if err := f.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	from, fromErr := time.Parse(time.RFC3339Nano, *fromText)
	to, toErr := time.Parse(time.RFC3339Nano, *toText)
	if f.NArg() != 0 || *dir == "" || *project == "" || len(services) == 0 || fromErr != nil || toErr != nil || !to.After(from) {
		fmt.Fprintln(stderr, "sweep-readings requires -dir, -project, -relay-service, and RFC3339 -from before -to")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 170*time.Second)
	defer cancel()
	result, err := (&cijobs.SweepReader{}).Read(ctx, cijobs.SweepOptions{Dir: *dir, Project: *project, RelayServices: services, Window: cijobs.ReadingWindow{From: from.UTC(), To: to.UTC()}})
	if encodeErr := json.NewEncoder(stdout).Encode(result); encodeErr != nil {
		fmt.Fprintln(stderr, encodeErr)
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if !result.Complete {
		fmt.Fprintf(stderr, "INCOMPLETE: %s\n", strings.Join(result.Causes, "; "))
		return 1
	}
	return 0
}
