package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	dsnFile := flag.String("dsn-file", "", "file that holds the DSN of the copy")
	private := flag.String("private-log", "", "file for the server's own log lines")
	backup := flag.String("backup", "", "name of the backup that the fill's record takes")
	rows := flag.Bool("rows", false, "fill the rows")
	graphs := flag.Bool("graphs", false, "build the graphs")
	memory := flag.Int64("graph-memory-gib", 1, "memory budget of all graph builds, in GiB")
	cpus := flag.Int("graph-cpus", 1, "processors of all graph builds")
	workers := flag.Int("graph-workers", 0, "parallel workers of one graph build")
	flag.Parse()
	if *dsnFile == "" || *private == "" || (*rows && *backup == "") {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *dsnFile, *private, *backup, *rows, *graphs, store.GraphBuildBudget{MemoryBytes: *memory << 30, CPUs: *cpus, Workers: *workers}); err != nil {
		code := "none"
		if s := store.ReadSQLState(err).PgError(); s != nil {
			code = s.Code
		}
		slog.Error("the run failed", "error", err)
		fmt.Printf("%s failed: SQLSTATE %s, context ended %t\n", stamp(), code, ctx.Err() != nil)
		os.Exit(1)
	}
}

func stamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }

func run(ctx context.Context, dsnFile, private, backup string, rows, graphs bool, budget store.GraphBuildBudget) error {
	dsn, err := os.ReadFile(dsnFile)
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(private, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logFile, nil)))
	database, err := store.Open(ctx, strings.TrimSpace(string(dsn)))
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	if rows {
		if err := fillRows(ctx, database, backup); err != nil {
			return fmt.Errorf("rows: %w", err)
		}
	}
	if graphs {
		if err := buildGraphs(ctx, database, budget); err != nil {
			return fmt.Errorf("graphs: %w", err)
		}
	}
	settled, err := database.MeaningVectorWorkSettled(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("%s the work on meaning vectors is settled: %t\n", stamp(), settled)
	return nil
}

func fillRows(ctx context.Context, database *store.Store, backup string) error {
	done, err := database.MeaningVectorsFillDone(ctx)
	if err != nil {
		return err
	}
	if done {
		fmt.Printf("%s rows: the fill is done already\n", stamp())
		return nil
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		return err
	}
	if _, err := database.Pool.Exec(ctx, `update public.meaning_vectors_fill set kind = case when paused then '' else kind end,
		id = case when paused then '' else id end, paused = false, backup_ref = coalesce(backup_ref, $1)`, backup); err != nil {
		return err
	}
	began, said := time.Now(), time.Now()
	var written, log, batches, yielded int64
	fmt.Printf("%s rows: begin\n", stamp())
	for !done {
		batch, err := database.FillMeaningVectorsBatch(ctx)
		if errors.Is(err, store.ErrMeaningVectorsFillPaused) && yielded < 1000 {
			yielded++
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
			continue
		}
		if err != nil {
			return err
		}
		written, log, batches, done = written+batch.Written, log+batch.WALBytes, batches+1, batch.Done
		if time.Since(said) > time.Minute {
			said = time.Now()
			fmt.Printf("%s rows: %d written, %d batches, %d bytes of log\n", stamp(), written, batches, log)
		}
	}
	fmt.Printf("%s rows: end, %d written in %.1f s, %d batches, %d bytes of log, %d times yielded\n", stamp(), written, time.Since(began).Seconds(), batches, log, yielded)
	return nil
}

func buildGraphs(ctx context.Context, database *store.Store, budget store.GraphBuildBudget) error {
	began, total := time.Now(), 0
	fmt.Printf("%s graphs: begin, %d GiB, %d processors, %d workers for one graph\n", stamp(), budget.MemoryBytes>>30, budget.CPUs, budget.Workers)
	for {
		pass := time.Now()
		built, err := database.BuildMeaningVectorIndexes(ctx, budget)
		total += len(built)
		fmt.Printf("%s graphs: %d built in %.1f s\n", stamp(), len(built), time.Since(pass).Seconds())
		if err != nil {
			return err
		}
		if len(built) == 0 {
			break
		}
	}
	fmt.Printf("%s graphs: end, %d built in %.1f s\n", stamp(), total, time.Since(began).Seconds())
	return nil
}
