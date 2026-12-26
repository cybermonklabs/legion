package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
)

func TestSearchItemsGeneratedStatementsDrawNoEventIDs(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	definition := searchItemsGeneratorDefinition(t, database)
	if offences := searchItemsGeneratedOffences(t, database, definition); len(offences) > 0 {
		t.Fatalf("search statement generator produces unsafe or unproven SQL:\n%s", strings.Join(offences, "\n"))
	}
	for _, mode := range []any{"event_id_guard_unsupported", nil} {
		var statement string
		err := database.Pool.QueryRow(t.Context(), `select public.dispatch_search_items_statement($1, '', false, false)`, mode).Scan(&statement)
		var pgerr *pgconn.PgError
		if !errors.As(err, &pgerr) || pgerr.Code != pgerrcode.InvalidParameterValue {
			t.Fatalf("unsupported mode %v returned %q, %v; want SQLSTATE 22023", mode, statement, err)
		}
	}
}

func TestSearchItemsGeneratedStatementProofRejectsANewDrawingMode(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	definition := searchItemsGeneratorDefinition(t, database)
	const guard = "mode not in ('body',"
	const entry = "  if mode in ('body', 'title') then"
	if strings.Count(definition, guard) != 1 || strings.Count(definition, entry) != 1 {
		t.Fatal("cannot add the drawing mode to the installed generator's mode guard and dispatch")
	}
	definition = strings.Replace(definition, guard, "mode not in ('event_id_guard_control', 'body',", 1)
	definition = strings.Replace(definition, entry, "  if mode = 'event_id_guard_control' then return 'select nextval(''events_id_seq'')'; end if;\n"+entry, 1)
	if _, err := database.Pool.Exec(t.Context(), definition); err != nil {
		t.Fatalf("install the newly accepted drawing mode: %v", err)
	}
	installed := searchItemsGeneratorDefinition(t, database)
	modes, _, err := eventidtest.SearchItemsStatementDomain(installed)
	if err != nil {
		t.Fatalf("the new mode must enter enumeration rather than fail domain parsing: %v", err)
	}
	found := false
	for _, mode := range modes {
		found = found || mode == "event_id_guard_control"
	}
	if !found {
		t.Fatal("the installed generator accepts a mode the proof does not enumerate")
	}
	offences := searchItemsGeneratedOffences(t, database, installed)
	for _, offence := range offences {
		if strings.Contains(offence, "event_id_guard_control") && strings.Contains(offence, "nextval") {
			return
		}
	}
	t.Fatalf("proof accepted a newly supported mode that draws an event ID: %v", offences)
}

func searchItemsGeneratorDefinition(t *testing.T, database *Store) string {
	t.Helper()
	var definition string
	var immutable bool
	var overloads int
	if err := database.Pool.QueryRow(t.Context(), `
		select pg_catalog.pg_get_functiondef(p.oid), p.provolatile = 'i',
			(select count(*) from pg_catalog.pg_proc other where other.pronamespace = p.pronamespace and other.proname = p.proname)
		from pg_catalog.pg_proc p
		where p.oid = 'public.dispatch_search_items_statement(text,text,boolean,boolean)'::regprocedure
	`).Scan(&definition, &immutable, &overloads); err != nil {
		t.Fatal(err)
	}
	if !immutable || overloads != 1 {
		t.Fatalf("search statement generator immutable = %t, overloads = %d; want one immutable function", immutable, overloads)
	}
	return definition
}

func searchItemsGeneratedOffences(t *testing.T, database *Store, definition string) []string {
	t.Helper()
	modes, indexes, err := eventidtest.SearchItemsStatementDomain(definition)
	if err != nil {
		return []string{err.Error()}
	}
	indexValues := make([]*string, 0, len(indexes)+2)
	for _, index := range indexes {
		indexValues = append(indexValues, &index)
	}
	empty := ""
	indexValues = append(indexValues, &empty, nil)
	no, yes := false, true
	flags := []*bool{&no, &yes, nil}
	var offences []string
	read := 0
	for _, mode := range modes {
		for _, index := range indexValues {
			for _, byItems := range flags {
				for _, byIDs := range flags {
					indexName := "NULL"
					if index != nil {
						indexName = *index
					}
					label := fmt.Sprintf("mode=%s index=%s by_items=%v by_ids=%v", mode, indexName, optionalSearchFlag(byItems), optionalSearchFlag(byIDs))
					var statement *string
					err := database.Pool.QueryRow(t.Context(), `select public.dispatch_search_items_statement($1, $2, $3, $4)`, mode, index, byItems, byIDs).Scan(&statement)
					if err != nil {
						var pgerr *pgconn.PgError
						if errors.As(err, &pgerr) && pgerr.Code == pgerrcode.InvalidParameterValue && (index == nil || *index == "") {
							continue
						}
						offences = append(offences, label+": generator failed: "+err.Error())
						continue
					}
					if statement == nil || strings.TrimSpace(*statement) == "" {
						offences = append(offences, label+": generator returned no statement")
						continue
					}
					read++
					analysis, err := eventidtest.Analyze(*statement)
					if err != nil {
						offences = append(offences, label+": cannot analyze generated SQL: "+err.Error())
						continue
					}
					if mode == "condition_words" {
						wrapped, err := eventidtest.Analyze("select s.kind, s.item from (" + *statement + ") s")
						if err != nil {
							offences = append(offences, label+": cannot analyze condition wrapper: "+err.Error())
							continue
						}
						analysis.Findings = append(analysis.Findings, wrapped.Findings...)
					}
					for _, finding := range analysis.Findings {
						if !finding.Safe {
							offences = append(offences, fmt.Sprintf("%s: %s %s: %s", label, finding.Kind, finding.Name, finding.Statement))
						}
					}
				}
			}
		}
	}
	if read == 0 {
		offences = append(offences, "analyzed no generated statement")
	}
	t.Logf("analyzed %d generated statements across %d modes, %d indexes plus empty/NULL, and true/false/NULL flags", read, len(modes), len(indexes))
	return offences
}

func optionalSearchFlag(value *bool) any {
	if value == nil {
		return nil
	}
	return *value
}
