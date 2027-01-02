package store

import (
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestACommentBelongsToExactlyOneIssueDocumentOrSession(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedQueueRows(t, database)
	const document = `'00000000-0000-4000-8000-0000000000d1'`
	for _, row := range []struct {
		name, issue, document, session string
		refused                        bool
	}{
		{name: "an issue", issue: `'CORE-1'`, document: "null", session: "null"},
		{name: "a document", issue: "null", document: document, session: "null"},
		{name: "a session", issue: "null", document: "null", session: `'ses_direct'`},
		{name: "none of the three", issue: "null", document: "null", session: "null", refused: true},
		{name: "an issue and a document", issue: `'CORE-1'`, document: document, session: "null", refused: true},
		{name: "an issue and a session", issue: `'CORE-1'`, document: "null", session: `'ses_direct'`, refused: true},
		{name: "a document and a session", issue: "null", document: document, session: `'ses_direct'`, refused: true},
		{name: "all three", issue: `'CORE-1'`, document: document, session: `'ses_direct'`, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := database.Pool.Exec(t.Context(), `insert into comments (issue_key, artifact_id, direct_session_id, author, body)
				values (`+row.issue+`, `+row.document+`, `+row.session+`, '{"kind":"user","id":"alice"}', 'A post.')`)
			if !row.refused {
				if err != nil {
					t.Fatalf("store the comment: %v", err)
				}
				return
			}
			if state := ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "comments_one_owner_or_session" {
				t.Fatalf("store the comment: %v, want a refusal by comments_one_owner_or_session", err)
			}
		})
	}
}
