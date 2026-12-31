//go:build testhooks

package routes_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
)

// TestTheDriveAllowsTheContinuationInsertOnTheTwoIssueListsAlone holds readMayWrite to the read
// class of the continued issue lists (issueContinuationWriteNote): the drive reads each key
// statement the builder writes (v2IssueListBuiltByKey's continued texts), and the statement that
// keeps a route_status read's kept keys, as the insert into issue_continuations and the insert into
// issue_continuation_keys and no other write, and each key statement's routes form, which reads a
// route_status read's candidates, as no write; and of every GET row of the table with its test
// hooks in (readOnlyTable) and of "", the name of a window that is no row's, the rows under which a
// read may make each of the two inserts are the GET rows whose read class the table declares with
// issueContinuationWriteNote, read off the table, and no other: a row that gains or loses that
// note fails here until readMayWrite follows it. GET /api/v1/issues, whose core the two lists share
// and which keeps no continuation, is one of the others, and must be a row of the table, so the
// walk shows it refused rather than missing. An update or a delete of either table is a read's
// write under no row.
func TestTheDriveAllowsTheContinuationInsertOnTheTwoIssueListsAlone(t *testing.T) {
	t.Parallel()
	inserts := []string{"insert issue_continuations", "insert issue_continuation_keys"}
	var statements []string
	for key, text := range core.V2IssueListBuiltByKeyForTest {
		if !core.V2IssueListTextKeyContinuedForTest(&key) {
			continue
		}
		want := inserts
		if core.V2IssueListTextKeyRoutesForTest(&key) {
			want = nil
		} else {
			statements = append(statements, text)
		}
		if writes, readable := apitest.DriveWritesOf(text); !readable || !slices.Equal(writes, want) {
			t.Errorf("the drive reads the key statement %s as the writes %v (every write word placed: %v), want %v", core.V2IssueListTextKeyNameForTest(key), writes, readable, want)
		}
	}
	if len(statements) == 0 {
		t.Fatal("the builder writes no key statement, so no read keeps a continuation")
	}
	const v1Issues = "GET /api/v1/issues"
	rows := []string{""}
	var inserting []string
	for _, route := range apptest.ReadOnlyTable() {
		if route.Method != http.MethodGet {
			continue
		}
		row := route.Method + " " + route.Pattern
		rows = append(rows, row)
		if route.Read.WriteNote == api.IssueContinuationWriteNoteForTest {
			inserting = append(inserting, row)
		}
	}
	if !slices.Contains(rows, v1Issues) {
		t.Fatalf("%s is no GET row of the table, so the walk cannot show that it keeps no continuation", v1Issues)
	}
	slices.Sort(inserting)
	for _, table := range []string{"issue_continuations", "issue_continuation_keys"} {
		for _, verb := range []string{"insert", "update", "delete"} {
			var allowed []string
			for _, row := range rows {
				if slices.ContainsFunc(statements, func(statement string) bool { return apitest.ReadMayWrite(row, verb, table, statement) }) {
					allowed = append(allowed, row)
				}
			}
			var want []string
			if verb == "insert" {
				want = inserting
			}
			slices.Sort(allowed)
			if !slices.Equal(allowed, want) {
				t.Errorf("readMayWrite allows %s %s under the rows %q of %d, want %q, the rows the table declares with issueContinuationWriteNote", verb, table, allowed, len(rows), want)
			}
		}
	}
	t.Logf("walked %d GET rows and the window of no row against %d key statements", len(rows)-1, len(statements))
}
