//go:build testhooks

package asks_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// requireListedAsTheEventsGive holds the columns that a list of open asks chooses and orders by at a past time
// (asof.ListedThen) to the same columns of the shadows. The first takes an ask or an issue that has not changed since from
// its row, and the second builds each from its events. It compares them at the time of each event that an ask or an issue
// has in the database, so right before, at and after every write. It answers, for each column, at how many of those times
// a row of today holds another value than then.
func requireListedAsTheEventsGive(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select distinct created_at from events where type = any($1) or type = any($2) order by created_at`,
		asof.AskStateTypes(), asof.IssueStateTypes())
	times, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		t.Fatalf("read the times of the events of asks and issues: %v", err)
	}
	differ := map[string]int{}
	for _, at := range times {
		cut := asof.CutAt(at)
		for _, table := range []struct {
			name, id, chosen string
			columns          []string
		}{
			{"asks", "id::text", ` where id = ` + asof.AnyOpenThen, []string{"issue_key", "artifact_id::text", "author::text", "kind", "created_at::text", "turn::text",
				"project_key", "node_kind", "state", "approval::text", "asked_of", "block_id", "block_artifact_id::text", "handed_back_reply_id::text"}},
			{"issues", "key", ``, []string{"project_key", "title", "status::text", "assignee", "priority::text", "(closed_at is null)::text"}},
		} {
			read := `select ` + table.id + ` as id, array[` + strings.Join(table.columns, ", ") + `]::text[] as held from `
			sql, err := asof.Bind(`with `+asof.OpenThen(cut.Literal())+`,
				listed as (with `+asof.ListedThen(cut.Literal())+` `+read+table.name+`),
				built as (`+read+table.name+table.chosen+`),
				present as (`+read+`public.`+table.name+`)
				select coalesce(listed.id, built.id), listed.held, built.held, present.held
				from built full join listed on listed.id = built.id
				left join present on present.id = built.id`, cut)
			if err != nil {
				t.Fatalf("bind the comparison of %s at %s: %v", table.name, cut, err)
			}
			compared, err := database.Pool.Query(t.Context(), sql)
			if err != nil {
				t.Fatalf("compare %s at %s: %v", table.name, cut, err)
			}
			var id string
			var listed, built, present []*string
			if _, err := pgx.ForEachRow(compared, []any{&id, &listed, &built, &present}, func() error {
				if len(listed) == 0 || len(built) == 0 {
					t.Errorf("at %s the list reads %d columns of %s %s and its events give %d", cut, len(listed), table.name, id, len(built))
					return nil
				}
				for index, column := range table.columns {
					if !sameText(listed[index], built[index]) {
						t.Errorf("at %s the list reads %s of %s %s as %s, and its events give %s", cut, column, table.name, id, textOr(listed[index]), textOr(built[index]))
					}
					if !sameText(present[index], built[index]) {
						differ[table.name+" "+column]++
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("compare %s at %s: %v", table.name, cut, err)
			}
		}
	}
	return differ
}

func sameText(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b }

func textOr(value *string) string {
	if value == nil {
		return "nothing"
	}
	return fmt.Sprintf("%q", *value)
}

func (f *askScopeFixture) changeEachColumnOfTheIssue(t *testing.T) {
	t.Helper()
	for _, change := range []map[string]any{
		{"title": "Another title"}, {"assignee": "bob"}, {"priority": 1}, {"status": "in_progress"}, {"assignee": nil}, {"priority": nil},
	} {
		if changed := apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/"+f.issue, change, "alice"); changed.Code != http.StatusOK {
			t.Fatalf("change %s by %v: status=%d body=%s", f.issue, change, changed.Code, changed.Body.String())
		}
	}
}

// handARequestBackAfterAReply leaves an approval request that names the reply it was handed back after.
func (f *askScopeFixture) handARequestBackAfterAReply(t *testing.T) {
	t.Helper()
	doc := apitest.UploadDocument(t, f.handler, "/api/v1/issues/"+f.issue, "handed-back.md", "# Handed back\n\nOne.\n").Artifact.ID
	testserver.AwaitSettled(t, f.database, doc)
	request := apitest.RequestApproval(t, f.handler, doc).ID
	if replied := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
		"body": "Say two.", "ask_id": request,
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("reply to the request: status=%d body=%s", replied.Code, replied.Body.String())
	}
	apitest.ReviseDocument(t, f.handler, doc, "One.", "Two.", 2)
	if handedBack := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+doc+"/approval-requests",
		map[string]any{"actor": apitest.SessionActor()}); handedBack.Code != http.StatusCreated {
		t.Fatalf("hand the request back: status=%d body=%s", handedBack.Code, handedBack.Body.String())
	}
}

// columnsThatAWriteChanges are those of requireListedAsTheEventsGive that some write changes while the ask stays.
var columnsThatAWriteChanges = []string{
	"asks state", "asks approval::text", "asks asked_of", "asks handed_back_reply_id::text",
	"issues title", "issues status::text", "issues assignee", "issues priority::text", "issues (closed_at is null)::text",
}

func requireEachColumnDiffered(t *testing.T, differ map[string]int) {
	t.Helper()
	if missing := slices.DeleteFunc(slices.Clone(columnsThatAWriteChanges), func(column string) bool { return differ[column] > 0 }); len(missing) > 0 {
		t.Errorf("at no time does a row of today hold another value of %q than then, so this test shows nothing of them: %v", missing, differ)
	}
}
