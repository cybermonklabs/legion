//go:build testhooks

package asks_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAnAnswerLinksTheIssueItsQuestionNamedBeforeTheIssueExisted(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	source := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	ask := apitest.CreatePartAsk(t, handler, source.Key, "Does CORE-1 ship first?", map[string]string{"label": "Yes"})
	if links := askRefs(t, database, ask.ID); len(links) != 0 {
		t.Fatalf("the links of the ask naming CORE-1 before it exists = %#v, want none", links)
	}
	if target := apitest.CreateReferenceAPIIssue(t, handler, "CORE"); target.Key != "CORE-1" {
		t.Fatalf("the created issue is %s, want CORE-1, the key the question names", target.Key)
	}
	if links := askRefs(t, database, ask.ID); len(links) != 0 {
		t.Fatalf("the links of the ask once CORE-1 exists = %#v, want none before the ask is written again", links)
	}
	apitest.AnswerPartAsk(t, handler, ask, "alice", []string{"Yes"}, "")
	if links := askRefs(t, database, ask.ID); !slices.Equal(links, []string{"issue CORE-1"}) {
		t.Fatalf("the links of the answered ask = %#v, want its question's edge to CORE-1", links)
	}
}

func TestAnAnswerKeepsAnUnchangedQuestionsReferencesAndLeavesItOwedNothing(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	apitest.CreateReferenceAPIProject(t, handler, "OPS")
	source := apitest.CreateReferenceAPIIssue(t, handler, "OPS")
	target := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	for _, tc := range []struct {
		name, question string
		links          []string
	}{
		{name: "a question naming nothing", question: "Which day do we ship?", links: []string{}},
		{name: "a question naming an issue", question: "Does dispatch://" + target.Key + " ship first?", links: []string{"issue " + target.Key}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ask := apitest.CreatePartAsk(t, handler, source.Key, tc.question, map[string]string{"label": "Monday"})
			if links := askRefs(t, database, ask.ID); !slices.Equal(links, tc.links) {
				t.Fatalf("the links of the asked question = %#v, want %#v", links, tc.links)
			}
			before := askRefRows(t, database, ask.ID)
			apitest.AnswerPartAsk(t, handler, ask, "alice", []string{"Monday"}, "")
			if after := askRefRows(t, database, ask.ID); !slices.Equal(after, before) {
				t.Fatalf("the answered ask's references = %#v, want them as they stood before the answer, %#v", after, before)
			}
			var owed bool
			if err := database.Pool.QueryRow(t.Context(),
				`select exists (select from refs_forms_owed where kind = 'ask' and id = $1::uuid)`, ask.ID).Scan(&owed); err != nil || owed {
				t.Fatalf("the answered ask is still owed an index: %t (%v)", owed, err)
			}
		})
	}
}

func askRefRows(t *testing.T, database *store.Store, askID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select r::text from refs r where r.from_kind = 'ask' and r.from_id = $1 order by r.to_kind, r.to_id
	`, askID)
	if err != nil {
		t.Fatalf("read the refs rows of ask %s: %v", askID, err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the refs rows of ask %s: %v", askID, err)
	}
	return written
}
