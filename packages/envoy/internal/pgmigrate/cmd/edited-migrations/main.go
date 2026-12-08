// Command edited-migrations is the check before merge that a change edits no migration a database
// may already have run in a way such a database refuses: for each store, Dispatch's and the
// broker's, it compares every forward migration file the base commit holds with this tree's file
// of the same version (pgmigrate.CheckEdits). A head file that differs from the base's must begin
// its replaces lines with the base's, in the base's order, then one naming the base file itself,
// each line the same file name and checksum: its first line is then the base's first identity
// (the base file itself, where the base declares none), and it accepts every identity and text
// the base's file is or names. A base file whose version the head has no file for is refused.
//
// Each store is compared under its own rule (pgmigrate.EditRule). Dispatch's takes the statement
// rule, which also refuses, before it reads those replaces lines, a head file that changes a
// statement of the base's file, token for token as Postgres reads it, or one of its -- pgmigrate:
// directive lines, a -- pgmigrate:supersedes line among them, compared whole and byte for byte,
// or the line it stands on, whatever replaces lines it holds: a database that applied the base's
// text keeps what that text made, while a fresh database applies this tree's, so such a change is
// written as a new migration, and the refusal names the -- pgmigrate:supersedes line that makes a
// database that has not applied the base's text skip it, for a landed migration a database must
// not run, or, where the base's file supersedes another or another file already supersedes it,
// says that no such line can name it. An edit of a comment or of the space between tokens that
// leaves every directive line as it is, on the same line, passes with its replaces lines. The
// broker's takes the replaces rule, which refuses what the replaces lines above refuse and,
// before it reads them, a head file whose -- pgmigrate:supersedes lines differ from the base
// file's, each compared whole and byte for byte wherever it stands, whatever replaces lines it
// holds: a database the base migrated skipped or applied each migration as the base's lines say.
// Neither rule compares a file of a version the base holds none of, so a new migration that
// supersedes a landed one passes.
//
//	go build -o edited-migrations ./internal/pgmigrate/cmd/edited-migrations && ./edited-migrations --base <commit>
//
// The base is the commit the change is merged onto: its merge base with main, or, in CI, the first
// parent of the commit the run checked out, or the bypass run's migration-base. The command reads
// the base's files with git, so the base commit must be in the repository (CI fetches it). It
// exits 0 when both stores compared at least one file and refused none, 1 when a file was refused
// or a store compared nothing, and 2 when the check could not be taken. Built and run, as above,
// it keeps those codes; `go run` reports every failure as exit 1.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/gitfs"
)

// stores are the migration sets the check compares, each a directory of the repository, with the
// rule its landed migrations are held to (pgmigrate.EditRule). former is the directory a store's
// set had before it moved, which a base commit from before the move holds it under; "" for a store
// that never moved.
var stores = []struct {
	name, dir, former string
	rule              pgmigrate.EditRule
}{
	{"dispatch", "packages/envoy/internal/dispatch/store/migrations", "", pgmigrate.StatementRule},
	{"broker", "packages/envoy/internal/cipher/store/migrations", "packages/envoy/internal/broker/store/migrations", pgmigrate.ReplacesRule},
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("edited-migrations", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "", "the commit the change is merged onto")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*base) == "" || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: edited-migrations --base <commit>")
		return 2
	}
	root, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintf(stderr, "edited-migrations: find the repository: %v\n", err)
		return 2
	}
	repository := strings.TrimSpace(string(root))
	failed := false
	for _, store := range stores {
		check, err := checkStore(repository, *base, store.name, store.dir, store.former, store.rule)
		if err != nil {
			fmt.Fprintf(stderr, "edited-migrations: %s: %v\n", store.name, err)
			return 2
		}
		check.Write(stdout)
		if check.Compared == 0 || len(check.Refusals) > 0 {
			failed = true
		}
	}
	if failed {
		fmt.Fprintln(stdout, "edited-migrations: NOT OK")
		return 1
	}
	fmt.Fprintln(stdout, "edited-migrations: ok")
	return 0
}

// checkStore loads the base's set of dir, every file of dir as the base commit holds it
// (gitfs.Read), and this tree's, both with pgmigrate.Load, and compares them under the store's
// rule. A base that has no dir but has former, the store's directory before it moved, holds the
// set there. The base's set was merged, so Load accepts it; a refusal of it is reported, as a
// check that could not be taken.
func checkStore(repository, base, store, dir, former string, rule pgmigrate.EditRule) (*pgmigrate.EditCheck, error) {
	baseDir := dir
	if former != "" {
		if _, err := git("-C", repository, "rev-parse", "--verify", "--quiet", base+":"+dir); err != nil {
			baseDir = former
		}
	}
	files, err := gitfs.Read(repository, base, baseDir)
	if err != nil {
		return nil, err
	}
	// Load names each migration by its file name alone, so the set read under former is the one a
	// base that holds it under dir gives.
	baseSet, err := pgmigrate.Load(files, baseDir)
	if err != nil {
		return nil, fmt.Errorf("load the base's %s: %w", baseDir, err)
	}
	head, err := pgmigrate.Load(os.DirFS(repository), dir)
	if err != nil {
		return nil, fmt.Errorf("load this tree's %s: %w", dir, err)
	}
	return pgmigrate.CheckEdits(store, rule, baseSet, head), nil
}

// git runs git with args and answers its standard output, or an error carrying its standard error.
func git(args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
