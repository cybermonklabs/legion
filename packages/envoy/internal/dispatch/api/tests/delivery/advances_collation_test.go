//go:build testhooks

package delivery_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	punctuatedPriority = "ci-fixes"
	letteredPriority   = "cicd"
	originPriority     = "docs"
)

func collatePriorityIDsAsADeploymentDoes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var icu bool
	if err := database.Pool.QueryRow(ctx, `select count(*) > 0 from pg_collation where collprovider = 'i'`).Scan(&icu); err != nil {
		t.Fatalf("ask whether this Postgres was built with ICU: %v", err)
	}
	if !icu {
		t.Skip("a PostgreSQL built with ICU must serve this test: ICU is what holds the priority ids under one known collation weighing punctuation last, an order the Go merge of the advances lists does not follow")
	}
	rows, err := database.Pool.Query(ctx, `select format('drop trigger %I on %s', tgname, tgrelid::regclass), pg_get_triggerdef(oid) from pg_trigger
		where tgrelid in ('priority_tuples'::regclass, 'priority_nodes'::regclass) and not tgisinternal order by oid`)
	if err != nil {
		t.Fatalf("read the triggers that name the priority ids: %v", err)
	}
	type trigger struct{ Drop, Make string }
	triggers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[trigger])
	if err != nil {
		t.Fatalf("read the triggers that name the priority ids: %v", err)
	}
	statements := []string{`create collation punctuation_last (provider = icu, locale = 'en-US-u-ka-shifted')`}
	for _, each := range triggers {
		statements = append(statements, each.Drop)
	}
	statements = append(statements,
		`alter table priority_tuples alter column to_id type text collate punctuation_last`,
		`alter table priority_nodes alter column id type text collate punctuation_last`)
	for _, each := range triggers {
		statements = append(statements, each.Make)
	}
	for _, statement := range statements {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("hold the priority ids under a deployment's own collation (%s): %v", statement, err)
		}
	}
	var lettersFirst bool
	if err := database.Pool.QueryRow(ctx, `select $1::text collate punctuation_last < $2::text collate punctuation_last`,
		letteredPriority, punctuatedPriority).Scan(&lettersFirst); err != nil {
		t.Fatalf("compare the two ids under the collation: %v", err)
	}
	if !lettersFirst {
		t.Fatalf("punctuation_last does not sort %q before %q, so it is not the order the defect turns on", letteredPriority, punctuatedPriority)
	}
}

func TestAdvancesListEachPriorityOnceHoweverTheDatabaseCollatesTheIDs(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	collatePriorityIDsAsADeploymentDoes(t, database)
	apitest.CreateTestProject(t, handler, "COLL")
	for _, id := range []string{punctuatedPriority, letteredPriority, originPriority} {
		apitest.CreateTestPriority(t, handler, map[string]any{"id": id, "title": id}, "alice")
	}
	parent := apitest.SeedPriorityIssue(t, handler, "COLL", "The parent stating both", "", "",
		[]string{punctuatedPriority, letteredPriority})
	child := apitest.SeedPriorityIssue(t, handler, "COLL", "The child stating two", "backlog", parent,
		[]string{punctuatedPriority, originPriority})

	want := map[string][]string{
		parent: {punctuatedPriority + " own", letteredPriority + " own"},
		child:  {punctuatedPriority + " own", letteredPriority + " inherited", originPriority + " own"},
	}
	for key, entries := range want {
		if got := apitest.AdvanceEntries(apitest.ReadIssue(t, handler, key, "alice").Advances); !slices.Equal(got, entries) {
			t.Errorf("the read of %s says it advances %v, want %v", key, got, entries)
		}
	}
	for _, target := range []string{
		"advances=any",
		"advances=" + punctuatedPriority,
		"advances=" + letteredPriority,
	} {
		for key, entries := range want {
			if got := apitest.AdvanceEntries(apitest.ListedIssue(t, handler, target, key).Advances); !slices.Equal(got, entries) {
				t.Errorf("%s says %s advances %v, want %v", target, key, got, entries)
			}
		}
	}
	body := apitest.ReadPriorities(t, handler, "")
	if got, entries := apitest.AdvanceEntries(apitest.BacklogRow(t, body, child).Advances), want[child]; !slices.Equal(got, entries) {
		t.Errorf("the backlog-or-icebox list says %s advances %v, want %v", child, got, entries)
	}
}
