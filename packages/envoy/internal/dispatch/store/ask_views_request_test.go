//go:build testhooks

package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// TestEachViewOfAQuestionsFactsIsReadByTheRuleOfItsQuestion reads ask_answers and ask_follows as a request.
func TestEachViewOfAQuestionsFactsIsReadByTheRuleOfItsQuestion(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	changeRow(t, database, `insert into people (email, member_kind) values ('inside', 'full'), ('outside', 'full')`)
	changeRow(t, database, `insert into projects (key, name, default_assignee, owner, visibility) values
		('ASKSQ', 'A private project', 'inside', 'inside', 'private'), ('ASKSP', 'A public project', 'inside', 'inside', 'public')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('ASKSQ-1', 'ASKSQ', 1, 'A private issue', 'a', '{"kind":"user","id":"inside"}'), ('ASKSP-1', 'ASKSP', 1, 'A public issue', 'a', '{"kind":"user","id":"inside"}')`)
	for issue, words := range map[string]string{"ASKSQ-1": "private words", "ASKSP-1": "public words"} {
		var ask string
		if err := database.Pool.QueryRow(t.Context(), `insert into asks (issue_key, author, question) values ($1, '{"kind":"session","id":"asks"}', 'Which?') returning id::text`, issue).Scan(&ask); err != nil {
			t.Fatal(err)
		}
		facts.Settle(t, database.Pool, ask, "answered", map[string]any{"user": "inside", "selected": []string{}, "text": words, "at": "2027-01-01T00:00:00Z"}, nil)
		facts.FollowAsk(t, database.Pool, ask, words)
	}

	requireViewsReadAsTheirViewer(t, database, "ASKSP", "ASKSQ", map[string]string{"ask_answers": "answer->>'text'", "ask_follows": "session_id"}, "true", nil)
}
