// Command migrateset runs the invocations supplied as a JSON array on stdin against
// DISPATCH_TEST_DATABASE_URL, using one Store. Each entry names a Directory and an optional
// IndexBuildTimeout in nanoseconds. It continues after a failed invocation so the test can check
// a later ordinary call on that same Store, then exits nonzero if any invocation failed.
// It is standalone so no child links the store test binary's container runtime.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		slog.Error("migration invocations failed", "error", err.Error())
		os.Exit(1)
	}
}

func run() error {
	var invocations []struct {
		Directory         string
		IndexBuildTimeout time.Duration
	}
	if err := json.NewDecoder(os.Stdin).Decode(&invocations); err != nil {
		return fmt.Errorf("read invocations: %w", err)
	}
	ctx := context.Background()
	database, err := store.Open(ctx, os.Getenv("DISPATCH_TEST_DATABASE_URL"))
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	var failures error
	for _, invocation := range invocations {
		var options []store.MigrateOptions
		if invocation.IndexBuildTimeout != 0 {
			options = []store.MigrateOptions{{IndexBuildTimeout: invocation.IndexBuildTimeout}}
		}
		if err := database.MigrateSet(ctx, os.DirFS(invocation.Directory), options...); err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}
