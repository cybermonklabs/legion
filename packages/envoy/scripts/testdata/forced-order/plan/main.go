// Command plan is forced-order.test.sh's planner: internal/lastseqfault/window/cmd/plan's flags
// and printed plan, from the records and hub rule a fixture file gives (window.Records as JSON,
// -records) in place of the ones this build compiles in, so the test reaches every window that
// shipped-fix records, General and the minimum decide.
//
//	plan -records <file> -root <checkout> [-source <dir>] [-without-fix <path>@<version>]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/module"

	"github.com/sjawhar/envoy/internal/lastseqfault/window"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("plan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	recordsFile := flags.String("records", "", "a file of window.Records as JSON")
	root := flags.String("root", "", "the checkout's root")
	source := flags.String("source", "", "the directory of the module that Envoy's go.mod links in place of nats-server")
	candidate := flags.String("without-fix", "", "a module, <path>@<version>, to check as the plan's build without the fix")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *recordsFile == "" || *root == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: plan -records <file> -root <checkout> [-source <dir>] [-without-fix <path>@<version>]")
		return 2
	}
	data, err := os.ReadFile(*recordsFile)
	if err != nil {
		fmt.Fprintf(stderr, "plan: %v\n", err)
		return 2
	}
	var records window.Records
	if err := json.Unmarshal(data, &records); err != nil {
		fmt.Fprintf(stderr, "plan: %s: %v\n", *recordsFile, err)
		return 2
	}
	var without module.Version
	if *candidate != "" {
		path, version, ok := strings.Cut(*candidate, "@")
		if !ok || path == "" || version == "" {
			fmt.Fprintf(stderr, "plan: -without-fix %q is no module as path@version\n", *candidate)
			return 2
		}
		without = module.Version{Path: path, Version: version}
	}
	head, err := window.ReadHead(*root, func(m module.Version) ([]byte, error) {
		if *source == "" {
			return nil, fmt.Errorf("no -source names its directory")
		}
		return os.ReadFile(filepath.Join(*source, "server", "const.go"))
	})
	if err != nil {
		fmt.Fprintf(stderr, "plan: %v\n", err)
		return 1
	}
	plan, err := head.Plan(records)
	if err != nil {
		fmt.Fprintf(stderr, "plan: %v\n", err)
		return 1
	}
	if *candidate != "" {
		if err := plan.RefuseWithoutFix(without); err != nil {
			fmt.Fprintf(stderr, "plan: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprint(stdout, plan)
	return 0
}
