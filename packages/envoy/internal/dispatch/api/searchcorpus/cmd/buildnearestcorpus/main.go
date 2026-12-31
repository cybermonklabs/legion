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
		fmt.Fprintln(os.Stderr, "usage: buildnearestcorpus clock | <PostgreSQL socket directory> | compare <socket directory> <socket directory>")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "buildnearestcorpus: %v\n", err)
		os.Exit(1)
	}
}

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
	const uuidSeed = 9347
	var seed [32]byte
	seed[0], seed[1] = uuidSeed>>8, uuidSeed&0xff
	uuid.SetRand(&seededReader{random: rand.NewChaCha8(seed)})
	clock, err := searchcorpus.OpenSteppedClock(time.Unix(at.Unix(), 0))
	if err != nil {
		return err
	}
	began := time.Now()
	open, err := storetest.BuildBazelTemplate(argument)
	if err != nil {
		return err
	}
	fmt.Printf("buildnearestcorpus: built %s in %s\n", open, time.Since(began).Round(time.Millisecond))
	began = time.Now()
	name, err := storetest.BuildSnapshotFilled(argument, open, searchcorpus.NearestFilled(clock))
	if err != nil {
		return err
	}
	fmt.Printf("buildnearestcorpus: built %s in %s\n", name, time.Since(began).Round(time.Millisecond))
	began = time.Now()
	reader := searchcorpus.NearestFewFilled()
	checked, err := storetest.BuildSnapshotFilled(argument, name, reader)
	if err != nil {
		return err
	}
	reader.Key += ", fresh setup for the dump check"
	fresh, err := storetest.BuildSnapshotFilled(argument, name, reader)
	if err != nil {
		return err
	}
	if err := storetest.CheckSnapshotCopy(argument, os.Getenv("PG_SNAPSHOT_DUMP"), checked, fresh); err != nil {
		return err
	}
	fmt.Printf("buildnearestcorpus: built and checked %s in %s\n", checked, time.Since(began).Round(time.Millisecond))
	return nil
}
