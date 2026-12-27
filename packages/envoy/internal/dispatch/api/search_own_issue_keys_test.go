package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

// TestSearchOwnIssueKeysOnAnswersWhatTheServerAnswers holds searchOwnIssueKeysOn, read in the
// transaction ExplainSearch opens (presentSearchTx), and the server's own read under a search's
// deadline (searchReads) to the same keys for every form searchKeyForms reads: a key, a key in
// another case or with a space, compact key candidates, a bare number in every project and in one,
// a number in a project that holds none, a number no issue holds, and words that name no issue. An
// empty answer is a non-nil slice, which the statement binds as '{}' rather than NULL.
func TestSearchOwnIssueKeysOnAnswersWhatTheServerAnswers(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	ctx := t.Context()
	for _, project := range []string{"SRCH", "OTHER"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	if _, err := database.Pool.Exec(ctx, "update projects set next_number = 1042 where key in ('SRCH', 'OTHER')"); err != nil {
		t.Fatalf("move both projects to number 1042: %v", err)
	}
	if named, twin := createSearchIssue(t, handler, "SRCH", "Navigation instruments", ""),
		createSearchIssue(t, handler, "OTHER", "Harbour logbook", ""); named != "SRCH-1042" || twin != "OTHER-1042" {
		t.Fatalf("seeded issues are %q and %q, want SRCH-1042 and OTHER-1042", named, twin)
	}
	for _, row := range []struct {
		q, scope string
		want     []string
	}{
		{"SRCH-1042", "", []string{"SRCH-1042"}},
		{"srch 1042", "OTHER", []string{"SRCH-1042"}},
		{"srch1042", "", []string{"SRCH104-2", "SRCH10-42", "SRCH1-42", "SRCH-1042"}},
		{"1042", "", []string{"OTHER-1042", "SRCH-1042"}},
		{"1042", "SRCH", []string{"SRCH-1042"}},
		{"1042", "NONE", []string{}},
		{"7777", "", []string{}},
		{"harbour logbook", "", []string{}},
	} {
		parameters, err := served.startSearch(ctx, searchParameters{})
		if err != nil {
			t.Fatalf("start the server's search: %v", err)
		}
		server, err := searchOwnIssueKeysOn(ctx, served.searchReads(parameters), row.q, row.scope)
		if err != nil {
			t.Fatalf("the server's read of %q in %q: %v", row.q, row.scope, err)
		}
		tx, err := database.Pool.BeginTx(ctx, presentSearchTx)
		if err != nil {
			t.Fatal(err)
		}
		onTx, err := searchOwnIssueKeysOn(ctx, tx, row.q, row.scope)
		_ = tx.Rollback(context.Background())
		if err != nil {
			t.Fatalf("the transaction's read of %q in %q: %v", row.q, row.scope, err)
		}
		if !reflect.DeepEqual(server, row.want) || !reflect.DeepEqual(onTx, row.want) {
			t.Errorf("%q in %q: the server read %#v and the transaction read %#v, want %#v", row.q, row.scope, server, onTx, row.want)
		}
	}
}
