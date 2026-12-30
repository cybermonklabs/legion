package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	ctx := context.Background()
	stop := func(step string, err error) {
		if err != nil {
			fmt.Println("BOOT failed to", step+":", err)
			os.Exit(1)
		}
	}
	database, err := store.Open(ctx, os.Getenv("DSN_MADE"))
	stop("open the database", err)
	built, err := database.BuildSearchIndexes(ctx)
	stop("build the search indexes", err)
	dropped, err := database.RetireIndexes(ctx)
	stop("drop the retired indexes", err)
	stop("make the partition of the display trees", store.EnsureTextTreePartition(ctx, database.Pool, pmdoc.DisplayTreeVersionNow()))
	database.Pool.Close()
	fmt.Println("BOOT built", len(built), "search indexes, dropped", dropped, "and made the partition of display tree version", pmdoc.DisplayTreeVersionNow())
}
