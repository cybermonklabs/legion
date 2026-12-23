// Command release-order is the check before merge that a change takes a marked build's index out
// of the owed set only after a release that lists the index as no longer owed. The release before
// the head may still serve while the head rolls out, and its job builds and its check reports each
// index its own set owes. So a retirement (store.RetiredIndexes), a rename or schema move of the
// index's table, a rename or drop of a column its statement names, a table made again under its
// dropped table's name, and a drop, rename, alter index, reindex, cluster … using or using index of
// the index itself each wait until a released build lists the index in no_longer_owed_indexes.txt
// (store.ReleaseOrderRefusals).
//
//	LEGION_PREVIOUS_RELEASE_SHA=<commit> bazel test //packages/envoy:edited_migrations
//	release-order --previous-release-state <state file>
//
// The previous release is the newest legion-envoy-v* release in the base's history. CI's targets
// job resolves it (dispatch-build-prepare.sh resolve previous) and each test leg exports it as
// LEGION_PREVIOUS_RELEASE_SHA. A change-base repository (bazel/change_base.bzl), MODULE.bazel's
// previous_release_lists, reads that release's list at that commit, and --previous-release-state
// names its state file: under the state base, its files/ hold the list where the release holds
// one. //packages/envoy:edited_migrations runs this command after edited-migrations
// (scripts/edited-migrations-step.sh), in the sandbox, with no git and no network. It judges this
// build's whole migration set and retired list against that list, so a name stays on the list for
// as long as a migration of the set changes its index. It is store's command, not pgmigrate's, so
// that pgmigrate imports nothing of Dispatch.
//
// It prints "release-order: against the previous release: <k> refused" and a "release-order:
// REFUSED <refusal>" line for each refusal, and exits 0 where there is none, 1 where there is any,
// and 2 where it could not check: a state file it cannot read, a repository that does not read
// the list's path, or the state unset, a run that named no LEGION_PREVIOUS_RELEASE_SHA. Under the
// state none, the no-base fact CI_COMPARISON_KIND=none, it judges nothing, says so and exits 0.
// Built and run it keeps those codes; go run reports every failure as exit 1.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const usage = "usage: release-order --previous-release-state <the previous release's change-base state file>"

func main() {
	set, err := store.EmbeddedMigrations()
	if err != nil {
		fmt.Fprintf(os.Stderr, "release-order: load this build's migrations: %v\n", err)
		os.Exit(2)
	}
	os.Exit(run(os.Args[1:], set, store.RetiredIndexes(), os.Stdout, os.Stderr))
}

// run is the command over args: it judges set and retired against the list of the release whose
// change-base repository args name, and answers the exit.
func run(args []string, set []pgmigrate.Migration, retired []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("release-order", flag.ContinueOnError)
	flags.SetOutput(stderr)
	stateFile := flags.String("previous-release-state", "", "the state file of the change-base repository that holds the previous release's list")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || strings.TrimSpace(*stateFile) == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	text, released, err := releasedList(*stateFile)
	if err != nil {
		fmt.Fprintf(stderr, "release-order: %v\n", err)
		return 2
	}
	if !released {
		fmt.Fprintln(stdout, "release-order: no previous release to compare with (CI_COMPARISON_KIND=none): nothing judged")
		return 0
	}
	refusals := store.ReleaseOrderRefusals(set, retired, store.NoLongerOwedIndexesIn(text))
	fmt.Fprintf(stdout, "release-order: against the previous release: %d refused\n", len(refusals))
	for _, refusal := range refusals {
		fmt.Fprintf(stdout, "release-order: REFUSED %s\n", refusal)
	}
	if len(refusals) > 0 {
		return 1
	}
	return 0
}

// releasedList reads store.NoLongerOwedIndexesFile from the change-base repository whose state file
// is stateFile: the release's list, "" where the release holds no such file, and released false
// under the state none. The state unset or any other, and a repository whose paths do not name the
// list, are errors, so a list the command could not read is never judged as an empty one.
func releasedList(stateFile string) (text string, released bool, err error) {
	state, err := os.ReadFile(stateFile)
	if err != nil {
		return "", false, fmt.Errorf("read the previous release's change-base state file: %w", err)
	}
	switch s := strings.TrimSuffix(string(state), "\n"); s {
	case "base":
	case "none":
		return "", false, nil
	case "unset":
		return "", false, errors.New("no previous release: LEGION_PREVIOUS_RELEASE_SHA is unset in Bazel's environment, which the change-base repository previous_release_lists reads. CI's test legs export it (.github/scripts/ci-leg.sh) from the targets job's previous-release.txt; outside CI, run LEGION_PREVIOUS_RELEASE_SHA=<commit> bazel test //packages/envoy:edited_migrations")
	default:
		return "", false, fmt.Errorf("the change-base state file %s holds %q, not base, none or unset", stateFile, s)
	}
	dir := filepath.Dir(stateFile)
	paths, err := os.ReadFile(filepath.Join(dir, "paths"))
	if err != nil {
		return "", false, fmt.Errorf("read the previous release's change-base paths: %w", err)
	}
	if !slices.Contains(strings.Split(string(paths), "\n"), store.NoLongerOwedIndexesFile) {
		return "", false, fmt.Errorf("the change-base repository reads %q at the previous release and not %s: name it in the paths of MODULE.bazel's previous_release_lists", strings.TrimSpace(string(paths)), store.NoLongerOwedIndexesFile)
	}
	list, err := os.ReadFile(filepath.Join(dir, "files", filepath.FromSlash(store.NoLongerOwedIndexesFile)))
	if errors.Is(err, fs.ErrNotExist) {
		return "", true, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read %s at the previous release: %w", store.NoLongerOwedIndexesFile, err)
	}
	return string(list), true, nil
}
