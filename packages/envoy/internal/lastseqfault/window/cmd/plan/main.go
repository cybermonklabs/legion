// Command plan prints the plan of the fault cases' hooked builds that a head's files decide
// (window.Plan, in its printed form), for packages/envoy/scripts/forced-order.sh:
//
//	plan -root <checkout> [-source <dir>] [-without-fix <path>@<version>]
//
// -root is the checkout's root, and -source the directory of the module Envoy's go.mod links in
// place of nats-server, as go list -m -json gives it, whose server/const.go names the cut's base;
// a head whose go.mod replaces nats-server with a module version needs it. With -without-fix,
// plan prints nothing and answers whether the plan takes that module as its build (2), the build
// without the fix. It exits 1 where the head's files decide no plan or the plan refuses the
// module, and 2 on a usage error.
package main

import (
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
	root := flags.String("root", "", "the checkout's root")
	source := flags.String("source", "", "the directory of the module that Envoy's go.mod links in place of nats-server")
	candidate := flags.String("without-fix", "", "a module, <path>@<version>, to check as the plan's build without the fix")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *root == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "usage: plan -root <checkout> [-source <dir>] [-without-fix <path>@<version>]")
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
	plan, err := head.Plan(window.CurrentRecords())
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
