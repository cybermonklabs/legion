package main

import (
	cryptorand "crypto/rand"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/searchcorpus"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func main() {
	const uuidSeed = 9347
	var seed [32]byte
	seed[0], seed[1] = uuidSeed>>8, uuidSeed&0xff
	uuid.SetRand(&seededReader{random: rand.NewChaCha8(seed)})
	var err error
	switch {
	case len(os.Args) == 4 && os.Args[1] == "compare":
		err = storetest.CompareSnapshotServers(os.Args[2], os.Args[3])
	case len(os.Args) == 3 && os.Args[1] == "fill-copy":
		err = fillCopy(os.Args[2])
	case len(os.Args) == 2 && os.Args[1] == "dump-key":
		fmt.Println(cryptorand.Text())
	case len(os.Args) == 2:
		err = run(os.Args[1])
	default:
		fmt.Fprintln(os.Stderr, "usage: buildnearestcorpus clock | <socket directory> | compare <socket directory> <socket directory> | fill-copy <socket directory> | dump-key")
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
	if argument == "clock" {
		at, err := storetest.BazelTemplateTime()
		if err != nil {
			return err
		}
		fmt.Println(at.Unix())
		return nil
	}
	began := time.Now()
	open, err := storetest.BuildBazelTemplate(argument)
	if err != nil {
		return err
	}
	fmt.Printf("buildnearestcorpus: built %s in %s\n", open, time.Since(began).Round(time.Millisecond))
	return os.WriteFile(filepath.Join(argument, "nearest-migrated-template"), []byte(open), 0o600)
}

func fillCopy(socket string) error {
	source, err := os.ReadFile(filepath.Join(socket, "nearest-migrated-template"))
	if err != nil {
		return err
	}
	at, err := storetest.BazelTemplateTime()
	if err != nil {
		return err
	}
	clock, err := searchcorpus.OpenSteppedClock(time.Unix(at.Unix(), 0))
	if err != nil {
		return err
	}
	began := time.Now()
	base, err := storetest.BuildSnapshotFilled(socket, string(source), searchcorpus.NearestFilled(clock))
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "buildnearestcorpus: built %s in %s\n", base, time.Since(began).Round(time.Millisecond))
	began = time.Now()
	reader, err := storetest.BuildSnapshotFilled(socket, base, searchcorpus.NearestFewFilled())
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "buildnearestcorpus: built %s in %s\n", reader, time.Since(began).Round(time.Millisecond))
	fmt.Println(base, reader)
	return nil
}
