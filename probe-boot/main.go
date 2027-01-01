package main

import (
	"context"
	"fmt"
	"os"
	"reflect"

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
	if os.Getenv("PARTS") != "" { // what the servers of a release do each minute before they build graphs
		made := reflect.ValueOf(database).MethodByName("EnsureMeaningVectorPartitions").Call([]reflect.Value{reflect.ValueOf(ctx)})
		err, _ := made[0].Interface().(error)
		stop("give each project that is not private a partition of its vectors", err)
		database.Pool.Close()
		fmt.Println("BOOT made the partitions of the vectors")
		return
	}
	built, err := database.BuildSearchIndexes(ctx)
	stop("build the search indexes", err)
	dropped, err := database.RetireIndexes(ctx)
	stop("drop the retired indexes", err)
	if owed := reflect.ValueOf(database).MethodByName("BuildOwedIndexes"); owed.IsValid() { // the servers of a later main build these in the background
		answer := owed.Call([]reflect.Value{reflect.ValueOf(ctx), reflect.Zero(owed.Type().In(1)), reflect.Zero(owed.Type().In(2))})
		err, _ := answer[1].Interface().(error)
		stop("build the indexes that a migration owes", err)
		fmt.Println("BOOT built", answer[0].Len(), "owed indexes:", answer[0].Interface())
	}
	stop("make the partition of the display trees", store.EnsureTextTreePartition(ctx, database.Pool, pmdoc.DisplayTreeVersionNow()))
	database.Pool.Close()
	fmt.Println("BOOT built", len(built), "search indexes, dropped", dropped, "and made the partition of display tree version", pmdoc.DisplayTreeVersionNow())
}
