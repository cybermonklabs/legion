package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

func main() {
	ctx := context.Background()
	stop := func(step string, err error) {
		if err != nil {
			fmt.Println("MARKS failed to", step+":", err)
			os.Exit(1)
		}
	}
	database, err := store.Open(ctx, os.Getenv("DSN_MADE"))
	stop("open the database", err)
	started := time.Now()
	if len(os.Args) > 1 && os.Args[1] == "restore" {
		restored, err := textversions.RestoreSpecVectors(ctx, database)
		stop("write the vectors whole again", err)
		fmt.Printf("MARKS taken back: %+v, %.1f s\n", restored, time.Since(started).Seconds())
		return
	}
	swept, err := textversions.SweepToEnd(ctx, database)
	stop("sweep the replaced issue versions", err)
	database.Pool.Close()
	fmt.Printf("MARKS swept: examined %d, narrowed %d, kept whole %d, left %d, changed %d, bytes %d before and %d after, %.1f s\n",
		swept.Examined, swept.Narrowed, swept.KeptWhole, swept.Left, swept.Changed, swept.BytesBefore, swept.BytesAfter, time.Since(started).Seconds())
}
