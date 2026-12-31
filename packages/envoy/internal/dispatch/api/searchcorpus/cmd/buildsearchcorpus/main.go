// buildsearchcorpus is the builder of //bazel/postgres:search_corpus_snapshot. On the snapshot
// action's private PostgreSQL server (bazel/postgres/pg_snapshot.sh), whose fixed clock it steps
// (postgres_snapshot's stepped_clock), it makes Open's migrated template and the search-at-a-cut
// corpora's templates (searchcorpus), each written through a Dispatch API server of its own, so
// the action's archive holds them and a test of a server restored from it clones them. Its compare
// command compares two built servers (storetest.CompareSnapshotServers); the target's check is off,
// since PostgreSQL's random ids make two builds differ.
package main

import (
	"fmt"
	"math/rand/v2"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/searchcorpus"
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
		fmt.Fprintln(os.Stderr, "usage: buildsearchcorpus clock | <PostgreSQL socket directory> | compare <socket directory> <socket directory>")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "buildsearchcorpus: %v\n", err)
		os.Exit(1)
	}
}

// uuidSeed seeds the ids the API draws (uuid.NewString), so two builds that send the same requests
// in the same order draw the same ids.
const uuidSeed = 9347

// seededReader is a source of random bytes from a seed, safe for the API's goroutines.
type seededReader struct {
	mu     sync.Mutex
	random *rand.ChaCha8
}

func (r *seededReader) Read(bytes []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.random.Read(bytes)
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
	var seed [32]byte
	seed[0], seed[1] = uuidSeed>>8, uuidSeed&0xff
	uuid.SetRand(&seededReader{random: rand.NewChaCha8(seed)})
	// The action's servers read FIXED_CLOCK, the whole seconds of the clock command's answer, at the
	// file's zero.
	clock, err := searchcorpus.OpenSteppedClock(time.Unix(at.Unix(), 0))
	if err != nil {
		return err
	}
	began := time.Now()
	open, err := storetest.BuildBazelTemplate(argument)
	if err != nil {
		return err
	}
	fmt.Printf("buildsearchcorpus: built %s for the Bazel snapshot in %s\n", open, time.Since(began).Round(time.Millisecond))
	for _, filled := range []storetest.Filled{searchcorpus.PhraseFilled(startServer, clock)} {
		began := time.Now()
		name, err := storetest.BuildSnapshotFilled(argument, open, filled)
		if err != nil {
			return err
		}
		fmt.Printf("buildsearchcorpus: built %s, %q, in %s\n", name, filled.Key, time.Since(began).Round(time.Millisecond))
	}
	return nil
}
