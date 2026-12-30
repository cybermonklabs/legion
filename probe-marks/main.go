package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

type batches struct{ count, longest int64 }

func (b *batches) Enabled(context.Context, slog.Level) bool { return true }
func (b *batches) WithAttrs([]slog.Attr) slog.Handler       { return b }
func (b *batches) WithGroup(string) slog.Handler            { return b }
func (b *batches) Handle(_ context.Context, record slog.Record) error {
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "batch_ms" {
			b.count++
			b.longest = max(b.longest, attr.Value.Int64())
		}
		return true
	})
	if record.Level >= slog.LevelWarn {
		fmt.Println("MARKS the server says:", record.Message)
	}
	return nil
}

func main() {
	ctx := context.Background()
	stop := func(step string, err error) {
		if err != nil {
			fmt.Println("MARKS failed to", step+":", err)
			os.Exit(1)
		}
	}
	seen := &batches{}
	slog.SetDefault(slog.New(seen))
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
	fmt.Printf("MARKS swept: examined %d, narrowed %d, kept whole %d, left %d, changed %d, bytes %d before and %d after, %d batches, the longest %d ms, %.1f s\n",
		swept.Examined, swept.Narrowed, swept.KeptWhole, swept.Left, swept.Changed, swept.BytesBefore, swept.BytesAfter, seen.count, seen.longest, time.Since(started).Seconds())
	stop("sweep the replaced issue versions to the end", err)
	database.Pool.Close()
}
