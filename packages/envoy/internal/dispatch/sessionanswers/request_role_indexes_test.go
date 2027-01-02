package sessionanswers

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnswersAfterACursorKeepTheirIndexesUnderRowPolicies reads the position of an agent's answers, and what changed after an
// older one, as the tables' owner and as the role of requests. Each reader gets the same answer as both, and no statement loses
// an index.
func TestAnswersAfterACursorKeepTheirIndexesUnderRowPolicies(t *testing.T) {
	t.Parallel()
	f, asked, readers := limitedMembersEvents(t)
	at, topic, week := f.now.Add(-time.Minute), agentTopic(answersReader), f.now.Add(-7*24*time.Hour)
	before := f.positionFor(t, *model.ServerViewer)
	f.rewordAskBy(bob, asked, "Which database does alice want instead?", at)
	first := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "A comment.", at: at})
	f.commentCreated(first, topic)
	reply := f.comment(fixtureComment{issue: "AN-1", author: model.Actor{Kind: "session", ID: answersReader}, body: "An answer.", at: at, replyTo: first})
	f.commentCreated(reply)
	f.send()

	request := storetest.Request(t, f.database)
	judged, sent := storetest.WithOwnRequestStatements(t.Context())
	newest := f.newest(t)
	type answer struct {
		Position Position
		Change   Change
	}
	read := func(ctx context.Context, q *store.Pool, viewer model.Viewer) answer {
		t.Helper()
		position, err := PositionAt(ctx, q, viewer, newest, week)
		if err != nil {
			t.Fatal(err)
		}
		change, err := Changes(ctx, q, viewer, answersReader, false, before, newest, week, false, false)
		if err != nil {
			t.Fatal(err)
		}
		return answer{position, change}
	}
	for _, reader := range readers {
		want := read(t.Context(), f.database.Pool, reader.of)
		if want.Position.Unsettled.IsZero() {
			t.Errorf("%s: no time of an unsettled event in %+v, want one", reader.name, want.Position)
		}
		asReader := store.WithViewer(judged, store.Viewer{Person: reader.of.Person, Session: reader.of.Session, Sees: reader.of.Sees, Open: reader.of.Open})
		if got := read(asReader, request.Pool, reader.of); !reflect.DeepEqual(got, want) {
			t.Errorf("%s, as the role of requests: %+v, want the owner's answer, %+v", reader.name, got, want)
		}
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Function == "" && fault.SQL != "begin" && fault.SQL != "commit" {
			t.Error(fault)
		}
	}
}
