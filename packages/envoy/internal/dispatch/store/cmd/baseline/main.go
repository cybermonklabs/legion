// Command baseline makes, judges and proves the baseline of Dispatch's migration set: the file
// from which an empty database builds the schema and rows of the files it covers
// (pgmigrate.Baseline). The set can lack those files: cut then reads them from Git history.
//
//	baseline cut [--database-url <server> --recorded <name>=<file> ...] [--calibrate] [--calibration <directory>]
//	baseline inventory --recorded <file> [--migrations <dir>] [--label <name>]
//	baseline prove --database-url <server> --repo <checkout>
//
// cut is the one way to make the next baseline. A run fetches main and the release tags from
// origin, reads from the checkout how far the cut is, takes the next step and prints what is left,
// so the same command goes on after a stop. An older copy of main would give a smaller cut, or hide
// that main changed a covered file, so a run whose fetch fails stops. The first step takes the rows
// of schema_migrations of each deployed database. The baseline covers the files of the newest
// commit of main that all of them ran, and it is proved in a scratch directory before a file of the
// checkout changes. The calibration of a cold migration that starts from the new baseline follows,
// since it measures a pushed commit.
//
// inventory judges a deployed database's schema_migrations, read as the COPY text of its version,
// name, checksum and applied_checksum, with the runner's own judgment and plan against this
// binary's embedded set or the set in --migrations (inventory.go).
//
// prove compares a database each baseline of this binary's set builds with one the runner of the
// commit it was cut from built, and a database the newest baseline's release migrated and this
// binary moved forward with one this binary migrated from empty; the commits are the ones each
// baseline's header pins, so the proof reads no variable (prove.go).
//
// It exits 0 when it took or printed the next step of a cut, the database is eligible or the proof
// holds; 1 on a finding: a database that is not eligible, a cut that would add no file, or a proof
// that fails; and 2 when it has no answer: a flag missing or wrong, a server it cannot reach, or a
// set or a cut it refuses. Each failure prints a line that names its cause. No line holds a
// login: only --database-url takes one, and no line prints its value.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
)

const (
	exitDone     = 0
	exitFinding  = 1
	exitNoAnswer = 2
)

const urlFlag = "--database-url"

const holdsLogin = " has a value in the form of a login, and only " + urlFlag + " takes one"

var loginForm = regexp.MustCompile(`(?i)://|password\s*=|:[^/@ ]*@`)

const usage = `usage:
  baseline cut [--database-url <server> --recorded <name>=<file> ...] [--calibrate] [--calibration <directory>]
  baseline inventory --recorded <file> [--migrations <dir>] [--label <name>]
  baseline prove --database-url <server> --repo <checkout>`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "cut":
			return runNext(args[1:], stdout, stderr)
		case "inventory":
			return runInventory(args[1:], stdout, stderr)
		case "prove":
			return runProve(args[1:], stdout, stderr, embeddedHead)
		}
	}
	_, _ = fmt.Fprintf(stderr, "baseline: the first argument names no subcommand; give cut, inventory or prove\n%s\n", usage)
	return exitNoAnswer
}

func parseFlags(flags *flag.FlagSet, args []string, stderr io.Writer) bool {
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		if err != flag.ErrHelp {
			_, _ = fmt.Fprintf(stderr, "%s: a flag is unknown, missing its value, or has a value of the wrong type\n", flags.Name())
		}
		flags.SetOutput(stderr)
		flags.PrintDefaults()
		return false
	}
	taken := true
	flags.Visit(func(f *flag.Flag) {
		if name := "--" + f.Name; name != urlFlag && loginForm.MatchString(f.Value.String()) {
			_, _ = fmt.Fprintf(stderr, "%s: %s%s\n", flags.Name(), name, holdsLogin)
			taken = false
		}
	})
	return taken
}
