package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
)

const restrictKey = "baseline"

var dumpFlags = func() []string {
	flags := []string{
		"--no-owner", "--no-privileges", "--no-comments", "--no-statistics", "--column-inserts",
		"--restrict-key=" + restrictKey,
	}
	for _, table := range runnerTables {
		flags = append(flags, "--exclude-table=public."+table)
	}
	return flags
}()

func pgDump(ctx context.Context, databaseURL string, args ...string) (string, error) {
	return postgresClient(ctx, "pg_dump", strings.Join(args, " ")+" of the database", append(append(slices.Clone(dumpFlags), args...), "--dbname="+databaseURL)...)
}

func postgresClient(ctx context.Context, program, shown string, args ...string) (string, error) {
	path, err := exec.LookPath(program)
	if err != nil {
		return "", fmt.Errorf("%w: install PostgreSQL 18's client (postgresql-client-18)", err)
	}
	var stdout, stderr bytes.Buffer
	run := exec.CommandContext(ctx, path, args...)
	run.Stdout, run.Stderr = &stdout, &stderr
	if err := run.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", program, shown, err, stderr.String())
	}
	return stdout.String(), nil
}

func roundTrip(ctx context.Context, log io.Writer, label, databaseURL string) (string, error) {
	dump, err := pgDump(ctx, databaseURL, "--schema-only")
	if err != nil {
		return "", err
	}
	program, err := exec.LookPath("psql")
	if err != nil {
		return "", fmt.Errorf("%w: install PostgreSQL 18's client (postgresql-client-18)", err)
	}
	copied, err := createDatabase(ctx, databaseURL, "baseline_round_trip")
	if err != nil {
		return "", err
	}
	defer func() { _ = copied.drop(ctx, databaseURL) }()
	var stderr bytes.Buffer
	load := exec.CommandContext(ctx, program, "--no-psqlrc", "--quiet", "--single-transaction", "-v", "ON_ERROR_STOP=1", "--dbname="+copied.url)
	load.Stdin, load.Stdout, load.Stderr = strings.NewReader(dump), io.Discard, &stderr
	if err := load.Run(); err != nil {
		return "", fmt.Errorf("load the schema dump of %s into a scratch database: %w\n%s", label, err, stderr.String())
	}
	schema, err := dbcompare.SchemaDump(ctx, copied.url)
	if err != nil {
		return "", err
	}
	own, err := dbcompare.SchemaDump(ctx, databaseURL)
	if err != nil {
		return "", err
	}
	_, _ = fmt.Fprintf(log, "schema: the lines one dump-and-load round trip of %s absorbed (-) and added (+):\n", label)
	writeWholeDiff(log, label, own, label+" after the round trip", schema)
	return schema, nil
}

func writeWholeDiff(w io.Writer, aName, a, bName, b string) {
	if a == b {
		_, _ = fmt.Fprintln(w, "(none)")
		return
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(strings.TrimSuffix(a, "\n")), B: difflib.SplitLines(strings.TrimSuffix(b, "\n")),
		FromFile: aName, ToFile: bName, Context: 0,
	})
	if err != nil {
		_, _ = fmt.Fprintf(w, "the texts differ, and their diff failed: %v\n", err)
		return
	}
	_, _ = io.WriteString(w, diff)
}

func compareSchemas(ctx context.Context, log io.Writer, aLabel, a, bLabel, b string) []finding {
	aSchema, err := roundTrip(ctx, log, aLabel, a)
	if err != nil {
		return []finding{{"schema", err.Error()}}
	}
	bSchema, err := roundTrip(ctx, log, bLabel, b)
	if err != nil {
		return []finding{{"schema", err.Error()}}
	}
	if diff := dbcompare.SchemaDiff(aSchema, bSchema); diff != "" {
		return []finding{{"schema", fmt.Sprintf("the schemas of %s (-) and %s (+) differ after one round trip of each:\n%s", aLabel, bLabel, diff)}}
	}
	return nil
}
