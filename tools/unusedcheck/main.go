// Command unusedcheck runs the linter unused of golangci-lint 2.15.0 on one Go package at a time and
// joins the reports of many packages.
//
// "unusedcheck package" reads the package's source files and the export data that rules_go built for
// its direct imports and for the standard library. It keeps the files that go builds for the given
// platform without cgo and without tags, as `go list` does, type-checks them, and runs the same code
// as golangci-lint: honnef.co/go/tools/unused at the version golangci-lint 2.15.0 links, with
// golangci-lint's default settings for it, then golangci-lint's filter of generated files (strict)
// and of //nolint comments. It writes one finding a line, `<file>:<line>:<column>: <what> (unused)`,
// with the file's path from -base. A file that does not type-check fails it.
//
// "unusedcheck join" writes the findings of the packages' reports in order, and fails where a Go file
// of the trees that go builds is in no analyzed package, so that no package goes unread.
package main

import (
	"errors"
	"fmt"
	"os"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "unusedcheck:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	args, err := expandParams(args)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New("usage: unusedcheck package|join [flags]")
	}
	switch args[0] {
	case "package":
		return analyzePackage(args[1:])
	case "join":
		return join(args[1:])
	}
	return fmt.Errorf("unknown command %q: want package or join", args[0])
}
