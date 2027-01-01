package sessionanswers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (f *answersFixture) messageNode(message *writtenMessage) {
	f.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
		select 'message', id::text, 'message', 'project', 'live', created_at, author, 0, array['person:alice', target] from messages where id = $1::uuid`, message.ID)
}

// TestADirectMessageIsListedOnlyToWhoMayReadIt: an agent of the private project HID writes to the reader as the person it
// works for. At a cut the list asks who may see that agent now. A list as of a cursor and an after read ask the same, and
// an after read names a message removed only to who may read it.
func TestADirectMessageIsListedOnlyToWhoMayReadIt(t *testing.T) {
	t.Parallel()
	const hiddenAgent = "session-of-hid"
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('HID', 'Hidden', 'alice', 'private'), ('AN', 'Answers', 'alice', 'public')`)
	f.exec(`insert into session_projects (session_id, project_key) values ($1, 'HID'), ($2, 'AN')`, hiddenAgent, answersReader)
	f.exec(`insert into session_owners (session_id, login) values ($1, 'alice'), ($2, 'bob')`, hiddenAgent, answersReader)
	at := f.now.Add(-time.Hour)
	var written []*writtenMessage
	write := func(author model.Actor, body string) string {
		message := f.message(fixtureMessage{author: author, body: body, target: new("session:" + answersReader), at: at})
		f.messageNode(message)
		f.messageCreated(message)
		f.messageDelivery(message, answersReader, "btw", "sent", at)
		f.event(message.owner, "message.delivery", author, model.MessageDeliveryEventPayload{
			MessageID: message.ID, Attempt: 1, Delivery: "btw", SessionID: answersReader, State: "sent",
		}, at)
		written = append(written, message)
		return message.ID
	}
	actingFor := alice
	actingFor.Act = &model.ActorAct{Session: hiddenAgent}
	hidden, open := write(actingFor, "From the hidden agent."), write(alice, "From alice.")
	f.send()
	start, newest := at.Add(-time.Minute), f.newest(t)

	member := model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN", "HID"}}
	outsider := model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"AN"}}
	reader := outsider
	reader.Session = answersReader
	viewers := []struct {
		name string
		of   model.Viewer
		want []string
	}{
		{"a member of HID", member, []string{hidden, open}},
		{"the addressed session", reader, []string{hidden, open}},
		{"an outsider", outsider, []string{open}},
		{"control: an outsider while nothing is private", model.Viewer{Person: "bob", Open: true, Sees: []string{"AN"}}, []string{hidden, open}},
	}
	require := func(read, viewer string, got, want []string) {
		t.Helper()
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s, %s is given %v, want %v (the hidden agent's message is %s)", read, viewer, got, want, hidden)
		}
	}
	listed := func(items []model.SessionAnswer) []string {
		ids := []string{}
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		return ids
	}
	cursors := map[string]Position{}
	for _, viewer := range viewers {
		for _, read := range []struct {
			name string
			ctx  context.Context
		}{
			{"at the present", t.Context()},
			{"at a cut", asof.WithCut(t.Context(), asof.CutAt(at.Add(time.Minute)))},
		} {
			items, err := List(read.ctx, f.database.Pool, viewer.of, answersReader, start, false)
			if err != nil {
				t.Fatalf("%s, %s: %v", read.name, viewer.name, err)
			}
			require(read.name, viewer.name, listed(items), viewer.want)
		}
		cursor, items, err := ListAsOf(t.Context(), f.database.Pool, viewer.of, answersReader, newest, start, start, false)
		if err != nil {
			t.Fatalf("as of a cursor, %s: %v", viewer.name, err)
		}
		require("as of a cursor", viewer.name, listed(items), viewer.want)
		cursors[viewer.name] = cursor
		change, err := Changes(t.Context(), f.database.Pool, viewer.of, answersReader, false, Position{}, newest, start, false)
		if err != nil {
			t.Fatalf("after the start of the log, %s: %v", viewer.name, err)
		}
		require("after the start of the log", viewer.name, listed(change.Changed), viewer.want)
		if len(change.Removed) != 0 {
			t.Errorf("after the start of the log, %s is told that %v were removed, want nothing", viewer.name, change.Removed)
		}
	}

	edited := f.now.Add(-time.Minute)
	for _, message := range written {
		f.editMessage(message, "In other words.", edited)
	}
	f.send()
	newest = f.newest(t)
	for _, viewer := range viewers {
		change, err := Changes(t.Context(), f.database.Pool, viewer.of, answersReader, false, cursors[viewer.name], newest, at.Add(time.Minute), false)
		if err != nil {
			t.Fatalf("once the messages are too old for the list, %s: %v", viewer.name, err)
		}
		removed := []string{}
		for _, ref := range change.Removed {
			removed = append(removed, ref.ID)
		}
		require("once the messages are too old for the list, as removed", viewer.name, removed, viewer.want)
		if len(change.Changed) != 0 {
			t.Errorf("once the messages are too old for the list, %s is given %v as changed, want nothing", viewer.name, listed(change.Changed))
		}
	}
}
