package main

import (
	"context"
	"log"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyFillGraphBudget is the servers' own budget on a copy with 32 processors and 208 GiB (prepare's --dispatch-env).
// It leaves the fill's sessions, and the builds of the word indexes after them, processors and memory of their own.
var copyFillGraphBudget = store.GraphBuildBudget{MemoryBytes: 44 << 30, CPUs: 10, Workers: 4}

// besideWalkGraphs gives a fill that has the server's own pass build the walk graphs of meaning_vectors meanwhile, and
// that ends once both have. A graph that the pass leaves fails nothing: the server builds each one that is missing. The
// pass leaves some where the fill is at a partial index by then, since a graph's last phase would wait for that build.
func besideWalkGraphs(ctx context.Context, db *store.Store, logger *log.Logger, fill func() error) func() error {
	return func() error {
		building, stop := context.WithCancel(ctx)
		defer stop()
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			began := time.Now()
			built, err := db.BuildMeaningVectorIndexes(building, copyFillGraphBudget)
			logger.Printf("built %d walk graphs of meaning_vectors beside the fill in %s", len(built), time.Since(began).Round(time.Millisecond))
			if err != nil {
				logger.Printf("the walk graphs that are left are the server's to build: %v", err)
			}
		}()
		err := fill()
		if err != nil {
			stop()
		}
		<-ended
		return err
	}
}
