package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

type searchFillResult struct {
	Rows    int64   `json:"rows"`
	Seconds float64 `json:"seconds"`
}

func runSearchFill(args []string, out io.Writer) error {
	fs := newCommandFlagSet("fill-search-items", "-dsn-file <file> -target cloudsql|incluster [flags]",
		`Writes the copy's search_items, one row for each issue, document, comment, ask and message, through
the copy target guard, the one loadgen copy runs, for a Dispatch build that fills no search_items
itself. Run it once the build's migrations are done and before its first server starts. It keeps its
place in search_items_fill with each batch: a run after one that stopped goes on from there, and a
run on a finished fill writes nothing. A server that fills the table at the same time shares that
place and the lock of each batch, so each row is written once. It prints the rows this run wrote and
how long it took as one JSON line, {"rows", "seconds"}.`)
	target, err := parseGuardedTarget(fs, args)
	if err != nil {
		return err
	}
	result, err := fillCopySearchItems(context.Background(), target)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

func fillCopySearchItems(ctx context.Context, target copyTarget) (searchFillResult, error) {
	database, closeDatabase, err := openGuardedTarget(ctx, target)
	if err != nil {
		return searchFillResult{}, err
	}
	defer closeDatabase()
	started := time.Now()
	rows, err := database.FillSearchItems(ctx)
	result := searchFillResult{Rows: rows, Seconds: time.Since(started).Seconds()}
	if err != nil {
		return result, fmt.Errorf("fill search_items, %d rows written before it stopped: %w", rows, err)
	}
	return result, nil
}
