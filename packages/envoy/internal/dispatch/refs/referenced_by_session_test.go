package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var referencedByRestricted = referencedByReader{"dave, a restricted member who reads ACME", model.Actor{Kind: "user", ID: "dave"},
	model.Viewer{Person: "dave", Sees: []string{"ACME"}, AnyPrivate: true}}

func (s *referencedBySeed) conversationDocument(session, slug string, at time.Time) string {
	s.t.Helper()
	return scanFixture(s.t, s.tx, "create document "+slug+" of the conversation of "+session, `
		insert into artifacts (session_id, slug, name, kind, created_by, created_at)
		values ($1, $2, $2, 'doc', jsonb_build_object('kind', 'session', 'id', $1::text), $3)
		returning id::text`, session, slug, at)
}

func readsTiedConversationNot(reader referencedByReader) bool {
	return !reader.viewer.All && !reader.viewer.Open
}

func readsUntiedConversationNot(reader referencedByReader) bool {
	return !reader.viewer.All
}

// The pages, the count and the footnote documents of a list whose row is the link of a block of an
// agent session's document answer each reader what R3 answers (referencedByR3). No route gives a
// conversation a document (api's agentOwnsFilesOnly), so the seed writes the row as the store writes
// a conversation's artifact (session_id alone, ref_key agent/<session>/<slug>) and indexes it
// through IndexBlocks with no event, as the upload route records a session's write
// (graphstore.NoEvent); both sessions acted in ACME, whose pairs are filled. The conversation of the
// session tied to erin (access.TieSession) is read by alice and bob, open viewers who see every
// project erin sees, and by alice's viewer that reads every row, but not
// by dave, a restricted member to whom erin's session is not his own; the conversation of a session
// tied to nobody is read only by the viewer that reads every row (access.SessionContentClause), so
// R3 takes that document away for alice too.
func TestReferencedByPagesAndCountReadAnAgentSessionsDocumentByItsConversation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	s.issue("ACME-1", nil, s.at(0))
	s.issue("ACME-2", nil, s.at(0))
	execFixture(t, s.tx, "place both sessions in ACME", `
		insert into session_projects (session_id, project_key) values ('session-of-erin', 'ACME'), ('session-of-nobody', 'ACME')`)
	execFixture(t, s.tx, "mark the sessions' projects filled", `insert into session_projects_filled default values`)

	tied := s.conversationDocument("session-of-erin", "notes-md", s.at(1))
	s.indexedBlockLinks(tied, 1, s.at(1), "A session note on dispatch://ACME-1.\n")
	if err := access.TieSession(s.ctx, s.tx, "session-of-erin", "erin@example.com"); err != nil {
		t.Fatalf("tie erin's session to her: %v", err)
	}
	untied := s.conversationDocument("session-of-nobody", "notes-md", s.at(2))
	s.indexedBlockLinks(untied, 1, s.at(2), "A session note on dispatch://ACME-2.\n")
	items := []referencedByItem{
		referencedByHiddenDocument("the document of erin's conversation", readsTiedConversationNot, tied, s.written[tied]...),
		referencedByHiddenDocument("the document of a conversation tied to nobody", readsUntiedConversationNot, untied, s.written[untied]...),
	}
	s.commit()

	ctx := context.Background()
	for _, list := range []struct {
		name, issue, row string
		hidden           func(referencedByReader) bool
	}{
		{"a block link of the document of a session tied to erin", "ACME-1", "agent/session-of-erin/notes-md#b1", readsTiedConversationNot},
		{"a block link of the document of a session tied to nobody", "ACME-2", "agent/session-of-nobody/notes-md#b1", readsUntiedConversationNot},
	} {
		whole, err := Edges(ctx, database.Pool, recordedReader(t, database.Pool, privateAuthor), Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: list.issue})
		if err != nil {
			t.Fatalf("read the whole list of %s: %v", list.issue, err)
		}
		if !slices.ContainsFunc(whole, func(edge Edge) bool { return edge.Node.ID == list.row }) {
			t.Fatalf("alice's whole read of %s answers %s; the seed means a row of %s", list.issue, edgeNames(whole), list.row)
		}
		for _, reader := range []referencedByReader{referencedByAlice, referencedByBob, referencedByRestricted, referencedByAllAlice} {
			t.Run(list.name+"/"+reader.name, func(t *testing.T) {
				query := referencedByQueryFor(list.issue, ReferencedByHeader, reader)
				want := referencedByR3(t, database.Pool, reader, query, 16, items...)
				if held := slices.ContainsFunc(want.list.edges, func(edge Edge) bool { return edge.Node.ID == list.row }); held == list.hidden(reader) {
					t.Fatalf("R3's list for %s holds %s; the seed means a row of %s %t", reader.name, edgeNames(want.list.edges), list.row, !list.hidden(reader))
				}
				requireR3(t, ctx, database.Pool, reader, query, 20, 16, want)
			})
		}
	}
}
