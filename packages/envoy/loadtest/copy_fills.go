package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchFillResult struct {
	Rows    int64   `json:"rows"`
	Seconds float64 `json:"seconds"`
}

func runCopyFills(args []string) error {
	target, opts, err := parseCopyFillsCLI(args)
	if err != nil {
		return err
	}
	_, err = fillCopySearchItems(context.Background(), target, opts, os.Stdout)
	return err
}

func parseCopyFillsCLI(args []string) (copyTarget, copyOptions, error) {
	fs := newCommandFlagSet("copy-fills", "-target cloudsql|incluster -dsn-file <file> -copy-id <id> -out <directory> [flags]", "Fills the scratch copy's search_items before a server starts. Uses the same target guard as loadgen copy.")
	var opts copyOptions
	fs.StringVar(&opts.CopyID, "copy-id", "", "identifier of the copy (required)")
	fs.StringVar(&opts.OutDir, "out", "", "directory for copy-fills.json (required)")
	fs.BoolVar(&opts.ImageMigrated, "image-migrated", false, "the target image already migrated the copy")
	fs.Func("after-copy-fill", "the explicit fill: search_items", func(name string) error {
		if name != "search_items" || len(opts.AfterCopyFills) != 0 {
			return fmt.Errorf("invalid or repeated -after-copy-fill %q", name)
		}
		opts.AfterCopyFills = append(opts.AfterCopyFills, name)
		return nil
	})
	target, err := parseGuardedTarget(fs, args)
	if err != nil {
		return nil, opts, err
	}
	if strings.TrimSpace(opts.CopyID) == "" {
		return nil, opts, errors.New("-copy-id is required")
	}
	if strings.TrimSpace(opts.OutDir) == "" {
		return nil, opts, errors.New("-out is required")
	}
	if len(opts.AfterCopyFills) > 0 && !opts.ImageMigrated {
		return nil, opts, errors.New("-after-copy-fill requires -image-migrated")
	}
	return target, opts, nil
}

func parseGuardedTarget(fs *flag.FlagSet, args []string) (copyTarget, error) {
	var cfg copyCLIConfig
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the copy's Postgres DSN (required)")
	copyTargetFlags(fs, &cfg, "")
	if err := parseCommandFlags(fs, args); err != nil {
		return nil, err
	}
	if fs.NArg() != 0 {
		return nil, fmt.Errorf("%s takes flags only", fs.Name())
	}
	if strings.TrimSpace(cfg.dsnFile) == "" {
		return nil, errors.New("-dsn-file is required")
	}
	var dsn string
	if err := readCredentials(credentialFile{"-dsn", "-dsn-file", cfg.dsnFile, &dsn}); err != nil {
		return nil, err
	}
	return buildCopyTargetFromConfig(cfg, strings.TrimSpace(dsn))
}

func openGuardedTarget(ctx context.Context, target copyTarget) (*store.Store, func(), error) {
	database, closeDatabase := target.existingStore(), func() {}
	if database == nil {
		opened, err := store.Open(ctx, target.targetDSN())
		if err != nil {
			return nil, nil, fmt.Errorf("open the copy's database: %w", err)
		}
		database, closeDatabase = opened, opened.Pool.Close
	}
	if _, err := target.guard(ctx, pgCopyProbe{pool: database.Pool}); err != nil {
		closeDatabase()
		return nil, nil, err
	}
	return database, closeDatabase, nil
}

func fillCopySearchItems(ctx context.Context, target copyTarget, opts copyOptions, out io.Writer) (searchFillResult, error) {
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
	return result, json.NewEncoder(out).Encode(result)
}
