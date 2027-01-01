//go:build testhooks

package asks_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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

func TestAnAnswerKeepsAnUnchangedQuestionsReferencesAndSettlesItsQueues(t *testing.T) {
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
			oweAskEveryReferenceQueue(t, database, ask.ID)
			apitest.AnswerPartAsk(t, handler, ask, "alice", []string{"Monday"}, "")
			if after := askRefRows(t, database, ask.ID); !slices.Equal(after, before) {
				t.Fatalf("the answered ask's references = %#v, want them as they stood before the answer, %#v", after, before)
			}
			if owed := askOwedQueues(t, database, ask.ID); len(owed) != 0 {
				t.Fatalf("the answered ask is still owed by %v, want by none", owed)
			}
		})
	}
}

var askReferenceQueues = []string{
	refs.RefsGrammarOwed.Table(), refs.RefsFormsOwed.Table(), refs.RefsStoreFormsOwed.Table(),
	refs.RefsResultFormsOwed.Table(), refs.RefsOneSourceOwed.Table(), refs.RefsOneSourceSeedOwed.Table(),
	refs.RefsDecisionsFormsOwed.Table(), refs.RefsDecisionsFormsSeedOwed.Table(),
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

func oweAskEveryReferenceQueue(t *testing.T, database *store.Store, askID string) {
	t.Helper()
	for _, queue := range askReferenceQueues {
		if _, err := database.Pool.Exec(context.Background(),
			`insert into `+queue+` (kind, id) values ('ask', $1::uuid) on conflict do nothing`, askID); err != nil {
			t.Fatalf("owe ask %s in %s: %v", askID, queue, err)
		}
	}
}

func askOwedQueues(t *testing.T, database *store.Store, askID string) []string {
	t.Helper()
	var owed []string
	for _, queue := range askReferenceQueues {
		var holds bool
		if err := database.Pool.QueryRow(context.Background(),
			`select exists (select 1 from `+queue+` where kind = 'ask' and id = $1::uuid)`, askID).Scan(&holds); err != nil {
			t.Fatalf("read ask %s's row of %s: %v", askID, queue, err)
		}
		if holds {
			owed = append(owed, queue)
		}
	}
	return owed
}
