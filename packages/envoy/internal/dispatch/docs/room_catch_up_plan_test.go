package docs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// catchUpReads are the two statements of the catch-up's read (readCatchUp). A session prepares
// each and keeps one plan of it for every room and cursor.
var catchUpReads = []struct {
	name, sql string
}{
	{"catchUpStatement", catchUpStatement},
	{"guardedCatchUpStatement", guardedCatchUpStatement},
}

// A session runs each statement of the catch-up's read on one generic plan for every room and
// cursor (catchUpStatement), so that plan must read each table it touches through an index: one
// that scanned doc_updates or doc_guarded_ranges whole would read every document's rows on each
// catch-up of any room.
func TestTheGenericPlanOfTheCatchUpReadReadsEachTableThroughAnIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	room := createIssueDocument(t, database, 1, "A paragraph.\n")
	for _, read := range catchUpReads {
		t.Run(read.name, func(t *testing.T) {
			plan := explaintest.ExplainAfter(t, ctx, database.Pool, []explaintest.Statement{{SQL: "set local enable_seqscan = off"}},
				explaintest.Statement{SQL: read.sql, Args: []any{room, int64(0)}}, "force_generic_plan", "json")
			if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
				t.Errorf("the generic plan of %s reads %v, which no index condition keys:\n%s", read.name, unkeyed, plan)
			}
		})
	}
}

// A session keeps one plan of a statement of the catch-up's read only while a plan made for the
// values a catch-up binds costs no less than the generic plan (catchUpStatement). Priced from the
// bound cursor, a cursor one row behind the head of a long history would make the custom plan the
// cheaper, and the session would plan the read again on every catch-up. The history's last row
// holds a guarded range of the room, so the part of guardedCatchUpStatement that resolves the
// ranges has a row past the cursor to plan. Another document holds 100 guarded ranges: priced
// from the bound room, the room's one range would make that part of a custom plan the cheaper,
// where the generic plan prices it for an average document's ranges.
func TestACustomPlanOfTheCatchUpReadCostsWhatItsGenericPlanCosts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	room := createIssueDocument(t, database, 1, "A paragraph.\n")
	versioned := NewPgVersioned(database)
	updates := make([][]byte, 400)
	for index := range updates {
		updates[index] = paragraphUpdate()
	}
	appendUpdates(t, versioned, room, updates...)
	if _, _, err := versioned.AppendGuardedUpdate(ctx, room, makeGuardedHistory(t, false).update); err != nil {
		t.Fatalf("store the room's guarded range: %v", err)
	}
	neighbour := createIssueDocument(t, database, 1, "A paragraph.\n")
	for index := range 100 {
		if _, _, err := versioned.AppendGuardedUpdate(ctx, neighbour, paragraphUpdate()); err != nil {
			t.Fatalf("store guarded range %d of another document: %v", index+1, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, "analyze doc_updates, doc_guarded_ranges"); err != nil {
		t.Fatalf("analyze the stored rows: %v", err)
	}
	through := storedHead(t, database, room) - 1
	var holds bool
	_, _, rows, err := queryCatchUp(ctx, database.Pool, guardedCatchUpStatement, room, through, func(row *storedRow) any { return &row.markers }, &holds)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].markers == nil || !holds {
		t.Fatalf("the guarded statement read %d rows past %d and says the room holds a guarded range: %t; want one row with the room's markers, and true",
			len(rows), through, holds)
	}
	for _, read := range catchUpReads {
		t.Run(read.name, func(t *testing.T) {
			cost := func(mode string) float64 {
				raw := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: read.sql, Args: []any{room, through}}, mode, "json")
				var plan struct {
					TotalCost float64 `json:"Total Cost"`
				}
				if err := json.Unmarshal(raw, &plan); err != nil {
					t.Fatalf("read the plan of %s under %s: %v\n%s", read.name, mode, err, raw)
				}
				return plan.TotalCost
			}
			if generic, custom := cost("force_generic_plan"), cost("force_custom_plan"); custom != generic {
				t.Errorf("a custom plan of %s from one row behind the head of %d rows costs %.2f, the generic plan %.2f; want the same cost",
					read.name, len(updates)+1, custom, generic)
			}
		})
	}
}
