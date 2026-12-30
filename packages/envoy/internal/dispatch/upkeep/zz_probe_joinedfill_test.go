package upkeep_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type onlyVersions struct{ slog.Handler }

func (h onlyVersions) Handle(ctx context.Context, record slog.Record) error {
	keep := false
	record.Attrs(func(attr slog.Attr) bool {
		keep = keep || strings.Contains(attr.Value.String(), "artifact_versions")
		return true
	})
	if !keep && record.Level < slog.LevelWarn {
		return nil
	}
	return h.Handler.Handle(ctx, record)
}

func init() {
	log := slog.New(onlyVersions{slog.NewTextHandler(os.Stderr, nil)})
	joinedKeep = "artifacts"
	joinedFill = func(ctx context.Context, database *store.Store) (string, error) {
		if _, err := database.Pool.Exec(ctx, `delete from key_fills`); err != nil {
			return "start again", err
		}
		count := func(when string, took time.Duration) error {
			var line string
			if err := database.Pool.QueryRow(ctx, `select 'versions ' || count(*) || ', without keys ' || count(*) filter (where project_key is null and owner is null) || '; '
				|| coalesce((select 'its step: filled ' || filled || ', stale ' || stale || ', ended ' || (done_at is not null) from key_fills where table_name = 'artifact_versions'), 'no step')
				from artifact_versions`).Scan(&line); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "FILLROUND %s %s: %s\n", when, took.Round(time.Millisecond), line)
			return nil
		}
		if err := count("before", 0); err != nil {
			return "count", err
		}
		began := time.Now()
		err := database.FillKeys(ctx, log)
		if counted := count("after", time.Since(began)); counted != nil {
			return "count", counted
		}
		return "whole fill", err
	}
}
