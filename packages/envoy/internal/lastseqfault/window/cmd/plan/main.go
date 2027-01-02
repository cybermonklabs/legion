// Command plan prints the plan of the fault cases' hooked builds that a head's files decide
// (window.Plan, in its printed form), for packages/envoy/scripts/forced-order.sh:
//
//	plan -root <checkout> [-source <dir>] [-without-fix <path>@<version>] [-records <file>]
//
// -root is the checkout's root, and -source the directory of the module Envoy's go.mod links in
// place of nats-server, as go list -m -json gives it, whose server/const.go names the cut's base;
// a head whose go.mod replaces nats-server with a module version needs it. With -without-fix,
// plan prints nothing and answers whether the plan takes that module as its build (2), the build
// without the fix. -records is a file of window.Records as JSON, read in place of the records and
// hub rule this build compiles in: forced-order.sh never gives it, and its test does, to reach each
// window that shipped-fix records, General and the minimum decide. It exits 1 where the head's
// files decide no plan or the plan refuses the module, and 2 on a usage error or a records file it
// cannot read.
//
// packages/envoy/scripts/forced-order.test.sh runs forced-order.sh and this command on fixture
// checkouts; it needs go, jq and GNU patch. The hook fixtures of 2.15.6 and 2.15.7 keep the
// member's diff, and 2.15.6-rc.1 has a hook set, so only the rules of forced-order.sh and the
// planner skip the source read of the first two and refuse the third as build (2).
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

	"github.com/cybermonklabs/legion/packages/envoy/internal/lastseqfault/window"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("plan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "", "the checkout's root")
	source := flags.String("source", "", "the directory of the module that Envoy's go.mod links in place of nats-server")
	candidate := flags.String("without-fix", "", "a module, <path>@<version>, to check as the plan's build without the fix")
	recordsFile := flags.String("records", "", "a file of window.Records as JSON, in place of this build's records")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *root == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: plan -root <checkout> [-source <dir>] [-without-fix <path>@<version>] [-records <file>]")
		return 2
	}
	records := window.CurrentRecords()
	if *recordsFile != "" {
		data, err := os.ReadFile(*recordsFile)
		if err != nil {
			fmt.Fprintf(stderr, "plan: %v\n", err)
			return 2
		}
		records = window.Records{}
		if err := json.Unmarshal(data, &records); err != nil {
			fmt.Fprintf(stderr, "plan: %s: %v\n", *recordsFile, err)
			return 2
		}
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
