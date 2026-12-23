package main

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// dumpFlags are the flags of every pg_dump this command takes, so its bytes depend on no default of
// pg_dump's: no owner, privileges, comments or statistics, which the cut refuses a set to need
// (refuseWhatTheDumpDrops), rows as INSERTs with their columns, and no version table, which each
// runner creates itself. A plain dump takes dbcompare.RestrictKey besides (dbcompare.Dump), which
// pg_dump refuses for an archive: PostgreSQL 18's pg_dump opens a plain dump with `\restrict <key>`
// and draws a random key where none is given, which two dumps of one database would differ on.
var dumpFlags = []string{
	"--no-owner", "--no-privileges", "--no-comments", "--no-statistics", "--column-inserts",
	"--exclude-table=public.schema_migrations",
}

// sessionLine matches, a whole line, each line pg_dump writes that names a session's setting, its
// restrict key or the servers' versions: the settings are the runner's, the key is no SQL, and the
// versions would make two cuts on two minor versions differ. A function's SET clause is indented,
// so it stays.
var sessionLine = regexp.MustCompile(`^(?:SET (?:statement_timeout|lock_timeout|idle_in_transaction_session_timeout|transaction_timeout|client_encoding|standard_conforming_strings|check_function_bodies|xmloption|client_min_messages|row_security|default_tablespace|default_table_access_method) = .*;|SELECT pg_catalog\.set_config\('search_path', '', false\);|\\(?:restrict|unrestrict) ` + dbcompare.RestrictKey + `|-- Dumped (?:from database|by pg_dump) version .*)$`)

func dumpSection(ctx context.Context, databaseURL, section string) (string, error) {
	dump, err := dbcompare.Dump(ctx, databaseURL, append(slices.Clone(dumpFlags), "--section="+section)...)
	if err != nil {
		return "", err
	}
	return withoutSessionLines(dump), nil
}

func withoutSessionLines(dump string) string {
	var kept strings.Builder
	for line := range strings.Lines(dump) {
		if !sessionLine.MatchString(strings.TrimSuffix(line, "\n")) {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

// roundTrip is the schema of the database databaseURL names, labelled label, after one dump and
// load: pg_dump --schema-only with dumpFlags (dbcompare.Dump), its own session lines kept,
// check_function_bodies off among them, loaded whole into a scratch database by psql in one
// transaction, whose dbcompare.SchemaDump it answers. A load parses back some expressions pg_dump
// prints in another form of the same meaning (a row-wise `is distinct from` as flat ORs), and a
// dump of a database loaded from a dump equals that dump, so two databases compare equal after one
// trip each where they hold the same schema. It logs every line of the database's own SchemaDump
// the trip absorbed, and every line it added, the version table's among them.
func roundTrip(ctx context.Context, log io.Writer, label, databaseURL string) (string, error) {
	dump, err := dbcompare.Dump(ctx, databaseURL, append(slices.Clone(dumpFlags), "--schema-only")...)
	if err != nil {
		return "", err
	}
	copied, err := testdb.CreateScratch(ctx, databaseURL, "template1", "baseline_round_trip")
	if err != nil {
		return "", err
	}
	defer func() { _ = copied.Drop(ctx, databaseURL) }()
	if _, err := dbcompare.Client(ctx, dbcompare.Command{
		Program: "psql", Shown: "load of the schema dump of " + label + " into a scratch database", DatabaseURL: copied.URL(),
		Stdin: strings.NewReader(dump), Args: []string{"--no-psqlrc", "--quiet", "--single-transaction", "-v", "ON_ERROR_STOP=1"},
	}); err != nil {
		return "", err
	}
	schema, err := dbcompare.SchemaDump(ctx, copied.URL())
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

func compareSchemas(ctx context.Context, log io.Writer, aLabel, a, bLabel, b string) ([]finding, error) {
	aSchema, err := roundTrip(ctx, log, aLabel, a)
	if err != nil {
		return nil, err
	}
	bSchema, err := roundTrip(ctx, log, bLabel, b)
	if err != nil {
		return nil, err
	}
	if diff := dbcompare.SchemaDiff(aSchema, bSchema); diff != "" {
		return []finding{{"schema", fmt.Sprintf("the schemas of %s (-) and %s (+) differ after one round trip of each:\n%s", aLabel, bLabel, diff)}}, nil
	}
	return nil, nil
}
