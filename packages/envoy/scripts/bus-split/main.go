// Command bus-split splits packages/envoy/internal/bus/nats.go into files of package bus by
// reason to change, as split.json, embedded in the program, names a file for each declaration;
// carries the split onto another branch; and checks a change that holds it. Run from
// packages/envoy (scripts/README.md, "bus-split", says how a branch's owner carries the split):
//
//	go run ./scripts/bus-split split <repository root>
//	go run ./scripts/bus-split check <before> <after>
//	go run ./scripts/bus-split replay --base <B> --head <H> [--onto <U>]
//	go run ./scripts/bus-split added <base> <head>
//
// split moves each top-level declaration of nats.go, its doc comment and the comment lines above
// it byte for byte, to the file split.json names for it, each file with the imports its
// declarations name and gofmt'ed, and writes the srcs of the package's BUILD.bazel as Gazelle
// would. A declaration split.json names no file for stays in nats.go and prints
// "unassigned <key>"; a key nats.go lacks prints "absent <key>" and is no error.
//
// check, replay and added read git revisions of the repository the working directory is in.
// check compares two of them: package bus's declarations, each with its text, and every other
// file but the package's BUILD.bazel. replay splits a branch's base B and head H into T(B) and
// T(H), checks the change kept, and with --onto merges T(H) into U. added lists the exported
// declarations of internal/bus and envoybus that head adds, with each bus one's callers.
//
// It exits 0 on success; 1 where check finds a difference, replay a change not kept, or added an
// addition without a caller; 2 where replay --onto meets a conflict; and 3 where it cannot run.
// `go run` reports each of those but 0 as exit 1, after the line "exit status <code>".
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	exitDifferent = 1
	exitConflict  = 2
	exitFailed    = 3
)

const usage = `usage:
  bus-split split <repository root>
  bus-split check <before> <after>
  bus-split replay --base <B> --head <H> [--onto <U>]
  bus-split added <base> <head>
`

func main() {
	os.Exit(run(".", os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the command of args from dir: a split's root is read from dir, and check, replay and
// added read the git repository of the checkout dir is in.
func run(dir string, args []string, stdout, stderr io.Writer) int {
	t, err := readTable(splitJSON)
	if err != nil {
		fmt.Fprintf(stderr, "bus-split: split.json: %v\n", err)
		return exitFailed
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitFailed
	}
	var r repository
	open := func() error {
		var err error
		r, err = openRepository(dir)
		return err
	}
	command, args := args[0], args[1:]
	code := 0
	switch {
	case command == "split" && len(args) == 1:
		root := args[0]
		if !filepath.IsAbs(root) {
			root = filepath.Join(dir, root)
		}
		err = split(root, t, stdout)
	case command == "check" && len(args) == 2:
		var same bool
		if err = open(); err == nil {
			if same, err = check(r, args[0], args[1], stdout); !same {
				code = exitDifferent
			}
		}
	case command == "replay":
		flags := flag.NewFlagSet("replay", flag.ContinueOnError)
		flags.SetOutput(stderr)
		base := flags.String("base", "", "the commit the branch starts from")
		head := flags.String("head", "", "the branch's head commit")
		onto := flags.String("onto", "", "the commit to merge the split head into")
		if flags.Parse(args) != nil || *base == "" || *head == "" || flags.NArg() > 0 {
			fmt.Fprint(stderr, usage)
			return exitFailed
		}
		if err = open(); err == nil {
			code, err = replay(r, *base, *head, *onto, t, stdout)
		}
	case command == "added" && len(args) == 2:
		var ok bool
		if err = open(); err == nil {
			if ok, err = added(r, args[0], args[1], stdout); !ok {
				code = exitDifferent
			}
		}
	default:
		fmt.Fprint(stderr, usage)
		return exitFailed
	}
	if err != nil {
		fmt.Fprintf(stderr, "bus-split %s: %v\n", command, err)
		return exitFailed
	}
	return code
}
