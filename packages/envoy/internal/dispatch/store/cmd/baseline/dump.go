package main

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"github.com/pmezard/go-difflib/difflib"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var dumpFlags = []string{
	"--no-owner", "--no-comments", "--no-statistics", "--column-inserts",
	"--exclude-table=public.schema_migrations", "--exclude-table=public." + declarationsTable,
}

const declarationsTable = "index_build_declarations"

var runnerTables = []string{"schema_migrations", declarationsTable}

var sessionLine = regexp.MustCompile(`^(?:SET (?:statement_timeout|lock_timeout|idle_in_transaction_session_timeout|transaction_timeout|client_encoding|standard_conforming_strings|check_function_bodies|xmloption|client_min_messages|row_security|default_tablespace|default_table_access_method) = .*;|SELECT pg_catalog\.set_config\('search_path', '', false\);|\\(?:restrict|unrestrict) ` + dbcompare.RestrictKey + `|-- Dumped (?:from database|by pg_dump) version .*)$`)

func dumpSection(ctx context.Context, databaseURL, section string) (string, error) {
	dump, err := dbcompare.Dump(ctx, databaseURL, append(slices.Clone(dumpFlags), "--section="+section)...)
	if err != nil {
		return "", err
	}
	return withoutSessionLines(dump)
}

func withoutSessionLines(dump string) (string, error) {
	scanned, err := pgquery.Scan(dump)
	if err != nil {
		return "", fmt.Errorf("scan the dump's SQL: %w", err)
	}
	var kept strings.Builder
	from, statement, parens, bodies := 0, -1, 0, 0
	commented := false
	previous := pg_query.Token_NUL
	remove := func(start, end int) {
		if end < len(dump) && dump[end] == '\n' {
			end++
		}
		kept.WriteString(dump[from:start])
		from = end
	}
	for _, token := range scanned.GetTokens() {
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < from {
			continue
		}
		kind := token.GetToken()
		switch kind {
		case pg_query.Token_SQL_COMMENT:
			commented = commented || statement >= 0
			if statement < 0 && (start == 0 || dump[start-1] == '\n') && sessionLine.MatchString(dump[start:end]) {
				remove(start, end)
			}
			continue
		case pg_query.Token_C_COMMENT:
			commented = commented || statement >= 0
			continue
		case pg_query.Token_ASCII_92:
			if statement < 0 && (start == 0 || dump[start-1] == '\n') {
				lineEnd := len(dump)
				if newline := strings.IndexByte(dump[start:], '\n'); newline >= 0 {
					lineEnd = start + newline
				}
				if sessionLine.MatchString(dump[start:lineEnd]) {
					remove(start, lineEnd)
					continue
				}
			}
		}
		if statement < 0 {
			statement = start
		}
		switch kind {
		case pg_query.Token_ASCII_40:
			parens++
		case pg_query.Token_ASCII_41:
			parens--
		case pg_query.Token_ATOMIC:
			if previous == pg_query.Token_BEGIN_P {
				bodies++
			}
		case pg_query.Token_CASE:
			if bodies > 0 {
				bodies++
			}
		case pg_query.Token_END_P:
			if bodies > 0 {
				bodies--
			}
		case pg_query.Token_ASCII_59:
			if parens == 0 && bodies == 0 {
				if !commented && (statement == 0 || dump[statement-1] == '\n') && sessionLine.MatchString(dump[statement:end]) {
					remove(statement, end)
				}
				statement = -1
				commented = false
			}
		}
		previous = kind
	}
	if from == 0 {
		return dump, nil
	}
	kept.WriteString(dump[from:])
	return kept.String(), nil
}

var (
	rightsEntry = regexp.MustCompile(`(?m)^--\n-- Name: .*; Type: ACL; `)
	dumpedRight = regexp.MustCompile(`^(?:GRANT|REVOKE)\b`)
)

func splitRights(preData string) (objects, rights string, err error) {
	objects = preData
	if at := rightsEntry.FindStringIndex(preData); at != nil {
		objects, rights = preData[:at[0]], preData[at[0]:]
	}
	for _, statement := range pgmigrate.Statements(objects) {
		if dumpedRight.MatchString(statement) {
			return "", "", fmt.Errorf("pg_dump writes a right before its entries of rights: %s", statement)
		}
	}
	for _, statement := range pgmigrate.Statements(rights) {
		if !dumpedRight.MatchString(statement) {
			return "", "", fmt.Errorf("pg_dump writes a statement among its entries of rights: %s", statement)
		}
	}
	return objects, rights, nil
}

var oneColumnGrant = regexp.MustCompile(`^GRANT ([A-Z]+)\(("(?:[^"]|"")+"|[^"(),]+)\) (ON TABLE .+ TO .+)$`)

func joinedRights(rights string) string {
	var statements []string
	type grant struct{ right, toWhom string }
	places, columns := map[grant]int{}, map[grant][]string{}
	for _, statement := range pgmigrate.Statements(rights) {
		if strings.HasPrefix(statement, "REVOKE ") {
			clear(places)
		}
		named := oneColumnGrant.FindStringSubmatch(statement)
		if named == nil {
			statements = append(statements, statement)
			continue
		}
		of := grant{named[1], named[3]}
		at, begun := places[of]
		if !begun {
			at = len(statements)
			places[of], columns[of] = at, nil
			statements = append(statements, "")
		}
		columns[of] = append(columns[of], named[2])
		statements[at] = fmt.Sprintf("GRANT %s(%s) %s", of.right, strings.Join(columns[of], ", "), of.toWhom)
	}
	if len(statements) == 0 {
		return ""
	}
	return strings.Join(statements, ";\n") + ";\n"
}

func commentsIn(schemaDump string) []string {
	return slices.DeleteFunc(pgmigrate.Statements(schemaDump), func(statement string) bool {
		return !strings.HasPrefix(statement, "COMMENT ON ") || strings.HasPrefix(statement, "COMMENT ON EXTENSION ")
	})
}

func roundTrip(ctx context.Context, log io.Writer, label, databaseURL string) (schema, comments string, err error) {
	dump, err := dbcompare.Dump(ctx, databaseURL, append(slices.Clone(dumpFlags), "--schema-only")...)
	if err != nil {
		return "", "", err
	}
	copied, err := testdb.CreateScratch(ctx, databaseURL, "template1", "baseline_round_trip")
	if err != nil {
		return "", "", err
	}
	defer dropScratch(ctx, log, databaseURL, copied)
	if _, err := dbcompare.Client(ctx, dbcompare.Command{
		Program: "psql", Shown: "load of the schema dump of " + label + " into a scratch database", DatabaseURL: copied.URL(),
		Stdin: strings.NewReader(dump), Args: []string{"--no-psqlrc", "--quiet", "--single-transaction", "-v", "ON_ERROR_STOP=1"},
	}); err != nil {
		return "", "", err
	}
	schema, err = dbcompare.SchemaDump(ctx, copied.URL())
	if err != nil {
		return "", "", err
	}
	own, err := dbcompare.SchemaDump(ctx, databaseURL)
	if err != nil {
		return "", "", err
	}
	_, _ = fmt.Fprintf(log, "schema: one dump and load of %s removed (-) and added (+) these lines. Each database of the comparison gets the same dump and load, so these lines are no failure:\n", label)
	writeWholeDiff(log, label, own, label+" after the round trip", schema)
	return schema, strings.Join(commentsIn(own), "\n"), nil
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
	aSchema, aComments, err := roundTrip(ctx, log, aLabel, a)
	if err != nil {
		return nil, err
	}
	bSchema, bComments, err := roundTrip(ctx, log, bLabel, b)
	if err != nil {
		return nil, err
	}
	var findings []finding
	if diff := dbcompare.SchemaDiff(aSchema, bSchema); diff != "" {
		findings = append(findings, finding{"schema", fmt.Sprintf("the schemas of %s (-) and %s (+) differ after one round trip of each:\n%s", aLabel, bLabel, diff)})
	}
	if diff := dbcompare.SchemaDiff(aComments, bComments); diff != "" {
		findings = append(findings, finding{"schema", fmt.Sprintf("the comments on the objects of %s (-) and %s (+) differ:\n%s", aLabel, bLabel, diff)})
	}
	return findings, nil
}
