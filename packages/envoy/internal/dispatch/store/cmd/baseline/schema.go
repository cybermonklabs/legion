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

// restrictKey is the key of each dump this command takes: PostgreSQL 18's pg_dump opens a plain
// dump with `\restrict <key>` and draws a random key where none is given, which two dumps of one
// database would then differ on.
const restrictKey = "baseline"

// dumpFlags are the flags of every pg_dump this command takes, so its bytes depend on no default of
// pg_dump's: no owner, privileges, comments or statistics, which the cut refuses a set to need
// (refuseWhatTheDumpDrops), rows as INSERTs with their columns, and none of the runner's own tables
// (runnerTables), which each runner creates itself.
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

// postgresClient runs program, one of PostgreSQL 18's client programs, with args, and answers its
// standard output. Its error names the run by shown, never by args, which can hold a URL with its
// password.
func postgresClient(ctx context.Context, program, shown string, args ...string) (string, error) {
	path, err := exec.LookPath(program)
	if err != nil {
		return "", fmt.Errorf("%w: install PostgreSQL 18's client (postgresql-client-18)", err)
	}
	var stdout, stderr bytes.Buffer
	run := exec.CommandContext(ctx, path, args...)
	run.Stdout, run.Stderr = &stdout, &stderr
	if err := run.Run(); err != nil {
		// The clients' messages name the server and the database, never the password.
		return "", fmt.Errorf("%s %s: %w\n%s", program, shown, err, stderr.String())
	}
	return stdout.String(), nil
}

// roundTrip is the schema of the database databaseURL names, labelled label, after one dump and
// load: pg_dump --schema-only with dumpFlags, its own session lines kept, check_function_bodies
// off among them, loaded whole into a scratch database by psql in one transaction, whose
// dbcompare.SchemaDump it answers. A load parses back some expressions pg_dump prints in another
// form of the same meaning (a row-wise `is distinct from` as flat ORs), and a dump of a database
// loaded from a dump equals that dump, so two databases compare equal after one trip each where
// they hold the same schema. It logs every line of the database's own SchemaDump the trip
// absorbed, and every line it added, the runner's own tables' among them.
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
