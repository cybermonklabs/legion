// Command release-order is the check before merge that a change takes a marked build's index out
// of the owed set only after a release that lists the index as no longer owed. The release before
// the head may still serve while the head rolls out, and its job builds and its check reports each
// index its own set owes. So a retirement (store.RetiredIndexes), a rename or schema move of the
// index's table, a rename or drop of a column its statement names, a table made again under its
// dropped table's name, and a drop, rename, alter index, reindex, cluster … using or using index of
// the index itself each wait until a released build lists the index in no_longer_owed_indexes.txt
// (store.ReleaseOrderRefusals).
//
//	go build -o release-order ./internal/dispatch/store/cmd/release-order && ./release-order --previous-release <commit>
//
// The previous release is the newest legion-envoy-v* release in the base's history. CI's targets
// job resolves it (dispatch-build-prepare.sh resolve previous) and each test leg passes it as
// LEGION_PREVIOUS_RELEASE_SHA, since //packages/envoy:edited_migrations, which runs this command
// after edited-migrations (scripts/edited-migrations-step.sh), runs without network. The command
// reads that release's list with git and judges this build's whole migration set and retired list
// against it, so a name stays on the list for as long as a migration of the set changes its index.
// It is store's command, not pgmigrate's, so that pgmigrate imports nothing of Dispatch.
//
// It prints "release-order: against <commit>: <k> refused" and a "release-order: REFUSED
// <refusal>" line for each refusal, and exits 0 where there is none, 1 where there is any, and 2
// where it could not check: an empty --previous-release, a commit the repository does not hold, or
// a list git could not read. Built and run, as above, it keeps those codes; go run reports every
// failure as exit 1.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const usage = "usage: release-order --previous-release <commit>"

func main() {
	set, err := store.EmbeddedMigrations()
	if err != nil {
		fmt.Fprintf(os.Stderr, "release-order: load this build's migrations: %v\n", err)
		os.Exit(2)
	}
	os.Exit(run(os.Args[1:], set, store.RetiredIndexes(), git, os.Stdout, os.Stderr))
}

// run is the command over args: it judges set and retired against the list of the release that
// args name, which it reads through git, and answers the exit.
func run(args []string, set []pgmigrate.Migration, retired []string, git func(args ...string) ([]byte, error), stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("release-order", flag.ContinueOnError)
	flags.SetOutput(stderr)
	previous := flags.String("previous-release", "", "the commit of the newest legion-envoy-v* release in the base's history")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	commit := *previous
	if strings.TrimSpace(commit) == "" {
		fmt.Fprintln(stderr, "release-order: --previous-release is empty: CI passes the previous release's commit as LEGION_PREVIOUS_RELEASE_SHA, which the targets job writes to previous-release.txt")
		return 2
	}
	// From a subdirectory, ls-tree and show would read the list's path as relative to it and find
	// nothing, so git runs at the repository's top level.
	top, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintf(stderr, "release-order: find the repository: %v\n", err)
		return 2
	}
	root := strings.TrimSpace(string(top))
	if _, err := git("-C", root, "cat-file", "-e", commit+"^{commit}"); err != nil {
		fmt.Fprintf(stderr, "release-order: the repository holds no commit %s, the previous release LEGION_PREVIOUS_RELEASE_SHA names: %v\n", commit, err)
		return 2
	}
	text, err := releasedList(git, root, commit)
	if err != nil {
		fmt.Fprintf(stderr, "release-order: read %s at the previous release %s: %v\n", store.NoLongerOwedIndexesFile, commit, err)
		return 2
	}
	refusals := store.ReleaseOrderRefusals(set, retired, store.NoLongerOwedIndexesIn(text))
	fmt.Fprintf(stdout, "release-order: against %s: %d refused\n", commit, len(refusals))
	for _, refusal := range refusals {
		fmt.Fprintf(stdout, "release-order: REFUSED %s\n", refusal)
	}
	if len(refusals) > 0 {
		return 1
	}
	return 0
}

// releasedList reads store.NoLongerOwedIndexesFile at commit in the repository at root, or "" where
// commit holds no such file. ls-tree reads trees alone, which CI's partial clone holds, so a commit
// without the file is told apart from a blob git could not fetch, whose error stops the check
// rather than reading as an empty list.
func releasedList(git func(args ...string) ([]byte, error), root, commit string) (string, error) {
	entry, err := git("-C", root, "ls-tree", commit, "--", store.NoLongerOwedIndexesFile)
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(entry)) == 0 {
		return "", nil
	}
	text, err := git("-C", root, "show", commit+":"+store.NoLongerOwedIndexesFile)
	if err != nil {
		return "", err
	}
	return string(text), nil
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
