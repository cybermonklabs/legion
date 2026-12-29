// buildspeedcorpus is the builder of //bazel/postgres:speed_corpus_snapshot: on the snapshot action's
// private PostgreSQL server (bazel/postgres/pg_snapshot.sh), it makes Open's migrated template and
// the speed corpora's templates (speedcorpus), each dated from the clock the action's server runs
// at, so the action's archive holds them and a test of a server restored from it clones them. Its
// compare command is the action's check (bazel/postgres/pg_snapshot_check.sh): the restored archive
// against a second build.
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/speedcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 4 && os.Args[1] == "compare":
		err = storetest.CompareSnapshotServers(os.Args[2], os.Args[3])
	case len(os.Args) == 2:
		err = run(os.Args[1])
	default:
		fmt.Fprintln(os.Stderr, "usage: buildspeedcorpus clock | <PostgreSQL socket directory> | compare <socket directory> <socket directory>")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "buildspeedcorpus: %v\n", err)
		os.Exit(1)
	}
}

func run(argument string) error {
	at, err := storetest.BazelTemplateTime()
	if err != nil {
		return err
	}
	if argument == "clock" {
		fmt.Println(at.Unix())
		return nil
	}
	began := time.Now()
	open, err := storetest.BuildBazelTemplate(argument)
	if err != nil {
		return err
	}
	fmt.Printf("buildspeedcorpus: built %s for the Bazel snapshot in %s\n", open, time.Since(began).Round(time.Millisecond))
	for _, filled := range speedcorpus.Snapshots(func() time.Time { return at }) {
		began := time.Now()
		name, err := storetest.BuildSnapshotFilled(argument, open, filled)
		if err != nil {
			return err
		}
		fmt.Printf("buildspeedcorpus: built %s, %q, in %s\n", name, filled.Key, time.Since(began).Round(time.Millisecond))
	}
	return nil
}
