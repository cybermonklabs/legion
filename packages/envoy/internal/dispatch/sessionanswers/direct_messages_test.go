package sessionanswers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (f *answersFixture) messageNode(message *writtenMessage) {
	f.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
		select 'message', id::text, 'message', 'project', 'live', created_at, author, 0, array['person:alice', target] from messages where id = $1::uuid`, message.ID)
}

// TestADirectMessageIsListedOnlyToWhoMayReadIt: an agent of the private project HID writes to the reader as the person it
// works for. At a cut the list asks who may see that agent now.
func TestADirectMessageIsListedOnlyToWhoMayReadIt(t *testing.T) {
	t.Parallel()
	const hiddenAgent = "session-of-hid"
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('HID', 'Hidden', 'alice', 'private'), ('AN', 'Answers', 'alice', 'public')`)
	f.exec(`insert into session_projects (session_id, project_key) values ($1, 'HID'), ($2, 'AN')`, hiddenAgent, answersReader)
	f.exec(`insert into session_owners (session_id, login) values ($1, 'alice'), ($2, 'bob')`, hiddenAgent, answersReader)
	at := f.now.Add(-time.Hour)
	write := func(author model.Actor, body string) string {
		message := f.message(fixtureMessage{author: author, body: body, target: new("session:" + answersReader), at: at})
		f.messageNode(message)
		f.messageCreated(message)
		f.messageDelivery(message, answersReader, "btw", "sent", at)
		f.event(message.owner, "message.delivery", author, model.MessageDeliveryEventPayload{
			MessageID: message.ID, Attempt: 1, Delivery: "btw", SessionID: answersReader, State: "sent",
		}, at)
		return message.ID
	}
	actingFor := alice
	actingFor.Act = &model.ActorAct{Session: hiddenAgent}
	hidden, open := write(actingFor, "From the hidden agent."), write(alice, "From alice.")
	f.send()

	member := model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN", "HID"}}
	outsider := model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"AN"}}
	reader := outsider
	reader.Session = answersReader
	for _, read := range []struct {
		name string
		ctx  context.Context
	}{
		{"at the present", t.Context()},
		{"at a cut", asof.WithCut(t.Context(), asof.CutAt(at.Add(time.Minute)))},
	} {
		for _, viewer := range []struct {
			name string
			of   model.Viewer
			want []string
		}{
			{"a member of HID", member, []string{hidden, open}},
			{"the addressed session", reader, []string{hidden, open}},
			{"an outsider", outsider, []string{open}},
			{"control: an outsider while nothing is private", model.Viewer{Person: "bob", Open: true, Sees: []string{"AN"}}, []string{hidden, open}},
		} {
			items, err := List(read.ctx, f.database.Pool, viewer.of, answersReader, at.Add(-time.Minute), false)
			if err != nil {
				t.Fatalf("%s, %s: %v", read.name, viewer.name, err)
			}
			listed := []string{}
			for _, item := range items {
				listed = append(listed, item.ID)
			}
			slices.Sort(listed)
			slices.Sort(viewer.want)
			if !slices.Equal(listed, viewer.want) {
				t.Errorf("%s, %s is listed %v, want %v (the hidden agent's message is %s)", read.name, viewer.name, listed, viewer.want, hidden)
			}
		}
	}
}
