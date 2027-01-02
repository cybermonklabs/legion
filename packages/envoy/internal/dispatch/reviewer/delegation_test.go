package reviewer

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestDelegatedSessionRemainsTheReviewerWriter(t *testing.T) {
	database := storetest.Open(t)
	seeded := seedRecords(t, database)
	actor := model.Actor{Kind: "session", ID: "s-writer", Proven: true,
		Act: &model.ActorAct{Session: "legion-daemon:PRJ", SessionProven: true}}
	facts.SetAuthor(t, database.Pool, "ask", seeded.ask, actor)
	subject, err := AskSubject(t.Context(), database, seeded.ask)
	if err != nil {
		t.Fatal(err)
	}
	if subject.Writer != "s-writer" {
		t.Errorf("stored delegated ask writer = %q, want subject s-writer", subject.Writer)
	}
	for _, test := range []struct {
		writer string
		want   string
	}{
		{"s-writer", "the writer agent"},
		{"legion-daemon:PRJ", "another agent"},
		{"s-other", "another agent"},
	} {
		if got := Author(actor, test.writer); got != test.want {
			t.Errorf("delegated author for writer %q = %q, want %q", test.writer, got, test.want)
		}
	}
	person := model.Actor{Kind: "user", ID: "carol", Act: &model.ActorAct{Session: "s-writer"}}
	if got := writerOf(person); got != "s-writer" || Author(person, "s-writer") != "the writer agent" {
		t.Errorf("person-agent attribution changed: writer %q, author %q", got, Author(person, "s-writer"))
	}

	for _, table := range []string{"comments", "messages"} {
		facts.ExecItems(t, database.Pool, `update `+table+` set author = author || '{"act":{"session":"legion-daemon:PRJ","session_proven":true},"proven":true}'::jsonb where author->>'kind' = 'session'`)
	}
	for _, test := range []struct {
		writer string
		want   []string
	}{
		{"s-writer", []string{
			"comment, the writer agent: It has the least load.",
			"comment, the writer agent: I moved the store.",
			"comment, the writer agent: Status: the tests pass.",
			"comment, the writer agent: The store is the database.",
		}},
		{"s-other", []string{"comment, the writer agent: Another agent's comment."}},
		{"legion-daemon:PRJ", nil},
	} {
		record, err := BuildRecord(t.Context(), database, doctext.Go(), Subject{IssueKey: "PRJ-1", Writer: test.writer, At: recordAt})
		if err != nil {
			t.Fatal(err)
		}
		if got := entriesOf(record.WriterTexts); !reflect.DeepEqual(got, test.want) {
			t.Errorf("texts of %q = %q, want %q", test.writer, got, test.want)
		}
	}
}
