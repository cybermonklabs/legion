package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	ctx := context.Background()
	database, err := store.Open(ctx, os.Getenv("DSN_MADE"))
	if err != nil {
		fmt.Println("PROVES NOTHING: open the database:", err)
		os.Exit(1)
	}
	began := time.Now()
	filling, err := store.StartSearchVectorsFill(ctx, database.Pool)
	if err != nil || !filling {
		fmt.Println("PROVES NOTHING: the fill does not start:", filling, err)
		os.Exit(1)
	}
	fmt.Printf("VECTORS the triggers stand after %.2f s\n", time.Since(began).Seconds())
	var written, wal int64
	var longest time.Duration
	batches := 0
	for {
		at := time.Now()
		batch, err := store.FillSearchVectorsBatch(ctx, database.Pool)
		if err != nil {
			fmt.Println("VECTORS failed after", batches, "batches:", err)
			os.Exit(1)
		}
		batches++
		written += batch.Written
		wal += batch.WALBytes
		longest = max(longest, time.Since(at))
		if batch.Done {
			break
		}
	}
	fmt.Printf("VECTORS filled: %d batches, %d rows, %.1f s, longest batch %.2f s, log %.0f MB, at least %d passes of 120 MB\n",
		batches, written, time.Since(began).Seconds(), longest.Seconds(), float64(wal)/(1<<20), wal/(120<<20)+1)
}
