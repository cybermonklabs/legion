package sessionanswers

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const serverVisibility = `{"all":true}`

// legacyReader and commandReader are the readers of a plugin built before release 1, without and
// with command outcomes, whose statements the plan tests explain.
var legacyReader, commandReader = readerFlags{}, readerFlags{commandOutcomes: true}

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.MainEager, which makes the answers fixture's template (answersTemplate) before the
// tests, so the tests that clone it pay for none of its writes.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	storetest.SetDefaultDecorators(asof.Decorate)
	os.Exit(storetest.MainEager(m, answersTemplate))
}

// A post the listener stored for a session that is not running (state 'queued') is a person's
// words the session owes an answer for exactly as a sent one is: it reaches that session when it
// runs again, so the delivery arm reads the two states alike. An attempt that failed, and one
// still pending, reach nobody and are left out. The base writes the message, which the bridge
// carries to the comment of the same id, and the list reads that comment once.
func TestAQueuedDeliveryIsListedAsASentOneIs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for state, want := range map[string]int{"sent": 1, "queued": 1, "failed": 0, "pending": 0} {
		t.Run(state, func(t *testing.T) {
			var messageID string
			if err := database.Pool.QueryRow(ctx, `
				insert into messages (author, body, target)
				values ('{"kind":"user","id":"alice"}', $1, 'session:reader-' || $2::text)
				returning id::text
			`, "A person wrote this ("+state+").", state).Scan(&messageID); err != nil {
				t.Fatalf("seed the message: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state)
				values ($1::uuid, 1, 'steer', 'reader-' || $2::text, $2)
			`, messageID, state); err != nil {
				t.Fatalf("seed the %s delivery: %v", state, err)
			}
			items, err := List(ctx, database.Pool, *model.ServerViewer, "reader-"+state, time.Now().Add(-time.Hour), false, false)
			if err != nil {
				t.Fatalf("list what reached the session: %v", err)
			}
			if len(items) != want {
				t.Fatalf("a %s delivery listed %d items, want %d: %#v", state, len(items), want, items)
			}
			if want == 1 && (items[0].Kind != model.SessionAnswerKindComment || items[0].ID != messageID) {
				t.Fatalf("a %s delivery listed %#v, want comment %s", state, items[0], messageID)
			}
		})
	}
}

func TestSessionAnswersAtCutUseProjectOfOwnerMissingFromShadow(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{agentTopic(answersReader), "notifications.dispatch.agent.AN.session-reader"} {
		t.Run(topic, func(t *testing.T) {
			f := newCommandAnswersFixture(t)
			f.exec(`insert into projects (key, name, default_assignee, visibility) values ('AN', 'Answers', 'alice', 'private')`)
			at := f.now.Add(-time.Hour)
			f.issue("AN-1", 1, "An issue from a seed", nil, nil)
			issue := f.ask(issueOwner("AN-1"), alice, "What did the issue import find?", at)
			// The import keeps older post history; the document row itself has the import time.
			document := f.document(nil, "imported", "Imported notes", answersReader)
			doc := f.ask(document.owner(), alice, "What did the document import find?", at)
			const fileID = "48e00fd9-1ee1-489a-b4e8-8bebf3827e63"
			f.exec(`insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, $2, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $2::text))`,
				fileID, answersReader)
			conversation := f.ask(eventOwner{artifactID: new(fileID), key: fileID}, alice, "What did the conversation import find?", at)
			f.answer(issue, alice, "A private issue report.", at.Add(time.Second), topic)
			f.answer(doc, alice, "A private document report.", at.Add(time.Second), topic)
			f.answer(conversation, alice, "A conversation report.", at.Add(time.Second), topic)
			f.send()

			cut := asof.CutAt(at.Add(2 * time.Second))
			for _, tc := range []struct {
				name   string
				viewer model.Viewer
				want   map[string]string
			}{
				{"member", model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN"}},
					map[string]string{issue.ID: "A private issue report.", doc.ID: "A private document report.", conversation.ID: "A conversation report."}},
				{"nonmember", model.Viewer{Person: "bob", Open: true, AnyPrivate: true},
					map[string]string{conversation.ID: "A conversation report."}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					items, err := List(asof.WithCut(t.Context(), cut), f.database.Pool, tc.viewer, answersReader, at.Add(-time.Minute), false, false)
					if err != nil {
						t.Fatal(err)
					}
					got := make(map[string]string, len(items))
					for _, item := range items {
						got[item.ID] = item.Text
					}
					if len(items) != len(tc.want) || !maps.Equal(got, tc.want) {
						t.Fatalf("got answers %v, want %v", got, tc.want)
					}
				})
			}
			f.exec(`update events set published_at = $1 where type = 'ask.answered' and payload->>'id' in ($2, $3)`,
				cut.Time().Add(time.Second), issue.ID, doc.ID)
			f.send()
			for _, viewer := range []struct {
				person string
				sees   []string
				want   error
			}{
				{"alice", []string{"AN"}, ErrPublicationAtCutUnknown},
				{"bob", nil, nil},
			} {
				_, err := List(asof.WithCut(t.Context(), cut), f.database.Pool,
					model.Viewer{Person: viewer.person, Open: true, AnyPrivate: true, Sees: viewer.sees},
					answersReader, at.Add(-time.Minute), false, false)
				if !errors.Is(err, viewer.want) {
					t.Errorf("%s's publication check answered %v, want %v", viewer.person, err, viewer.want)
				}
			}
		})
	}
}

// The read at the present shows the caller's viewer only the items it sees, whether they reached
// the session on its topic or only on Dispatch's form of its copy: a member of the private project
// lists the answers on its issue, on its document and on the session's conversation file, and the
// message on its issue, and a viewer outside the project lists only the conversation file's
// answer, which names no project.
func TestTheListShowsAViewerOnlyTheItemsItSeesOnDispatchsFormAsOnTheTopic(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{agentTopic(answersReader), "notifications.dispatch.agent.AN.session-reader"} {
		t.Run(topic, func(t *testing.T) {
			t.Parallel()
			f := newCommandAnswersFixture(t)
			f.exec(`insert into projects (key, name, default_assignee, visibility) values ('AN', 'Answers', 'alice', 'private')`)
			at := f.now.Add(-time.Hour)
			f.issue("AN-1", 1, "The queue's database", nil, nil)
			issue := f.ask(issueOwner("AN-1"), alice, "Which database backs the queue?", at)
			document := f.document(nil, "queue-notes", "Queue notes", answersReader)
			doc := f.ask(document.owner(), alice, "Should the notes list each queue?", at)
			const fileID = "8d0b5f0e-7c1a-4b8e-9f43-2a6d1c5e7b90"
			f.exec(`insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, $2, 'queue-png', 'queue.png', 'image', jsonb_build_object('kind', 'session', 'id', $2::text))`,
				fileID, answersReader)
			conversation := f.ask(eventOwner{artifactID: new(fileID), key: fileID}, alice, "What does the screenshot show?", at)
			f.answer(issue, alice, "A private issue report.", at.Add(time.Second), topic)
			f.answer(doc, alice, "A private document report.", at.Add(time.Second), topic)
			f.answer(conversation, alice, "A conversation report.", at.Add(time.Second), topic)
			message := f.message(fixtureMessage{issue: "AN-1", author: alice, body: "A private message.", at: at.Add(2 * time.Second)})
			f.messageCreated(message, topic)
			f.send()

			for _, tc := range []struct {
				name   string
				viewer model.Viewer
				want   map[string]string
			}{
				{"member", model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN"}}, map[string]string{
					issue.ID: "A private issue report.", doc.ID: "A private document report.", conversation.ID: "A conversation report.",
					message.ID: "A private message.",
				}},
				{"nonmember", model.Viewer{Person: "bob", Open: true, AnyPrivate: true},
					map[string]string{conversation.ID: "A conversation report."}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					items, err := List(t.Context(), f.database.Pool, tc.viewer, answersReader, at.Add(-time.Minute), false, false)
					if err != nil {
						t.Fatal(err)
					}
					got := make(map[string]string, len(items))
					for _, item := range items {
						got[item.ID] = item.Text
					}
					if len(items) != len(tc.want) || !maps.Equal(got, tc.want) {
						t.Fatalf("got answers %v, want %v", got, tc.want)
					}
				})
			}
		})
	}
}

// A reader that does not declare targetedComments is given each message the base delivered to the
// session as the base gives it, a message marked targeted (model.SessionAnswer.Targeted), whatever
// its target names: a person's direct message, the session's broadcast copy, a message to another
// session that a delivery to this one lists all the same, and one on an issue; each sent to the
// session or to a role the session holds, with a person's reply in the role's thread. A message
// that reached the session through its issue's route alone, and a comment, come as comments with
// no mark. The base writes each of these posts but the comment as a message, which the bridge
// carries to the comment of the same id, and each delivery's receipt as a message.delivery. Each
// session's list marks its own: the other recipient's copy is marked in that recipient's list and
// is in none of the reader's. The read at a cut marks each item as the read of the present does.
func TestTheListMarksEveryMessageTheSessionsOwnDeliveryReached(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	toReader, toAsker, toRole := "session:"+answersReader, "session:"+answersAsker, "role:reviewer"
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Routed to the reader", &toReader, nil)
	f.event(issueOwner("AN-1"), "issue.created", alice, map[string]any{"title": "Routed to the reader", "status": "backlog"}, at.Add(-time.Second))
	deliver := func(m *writtenMessage, session, state string) {
		f.baseDelivery(m, session, "btw", state, m.CreatedAt)
	}
	written := func(m fixtureMessage, topics ...string) *writtenMessage {
		message := f.message(m)
		f.messageCreated(message, topics...)
		return message
	}
	direct := written(fixtureMessage{author: alice, body: "Are you free?", target: &toReader, at: at})
	deliver(direct, answersReader, "sent")
	onIssue := written(fixtureMessage{issue: "AN-1", author: alice, body: "Please resize the pool.", target: &toReader, at: at.Add(time.Second)})
	deliver(onIssue, answersReader, "queued")
	broadcast := f.broadcast(alice, "Stand down.", "btw")
	readerCopy := written(fixtureMessage{author: alice, body: "Stand down.", target: &toReader, at: at.Add(2 * time.Second), broadcast: broadcast})
	askerCopy := written(fixtureMessage{author: alice, body: "Stand down.", target: &toAsker, at: at.Add(2 * time.Second), broadcast: broadcast, position: 1})
	deliver(readerCopy, answersReader, "sent")
	deliver(askerCopy, answersAsker, "sent")
	routed := written(fixtureMessage{issue: "AN-1", author: alice, body: "Ship it today.", at: at.Add(3 * time.Second)}, agentTopic(answersReader))
	comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The queue needs an index.", at: at.Add(4 * time.Second)})
	f.commentCreated(comment, agentTopic(answersReader))
	elsewhere := written(fixtureMessage{author: alice, body: "For the asker.", target: &toAsker, at: at.Add(5 * time.Second)})
	deliver(elsewhere, answersReader, "sent")
	roleOnIssue := written(fixtureMessage{issue: "AN-1", author: alice, body: "Review the pool change.", target: &toRole, at: at.Add(6 * time.Second)})
	deliver(roleOnIssue, answersReader, "sent")
	roleReplyOnIssue := written(fixtureMessage{issue: "AN-1", author: alice, body: "The diff is up.", target: &toRole, inReplyTo: roleOnIssue, at: at.Add(7 * time.Second)})
	deliver(roleReplyOnIssue, answersReader, "sent")
	roleDirect := written(fixtureMessage{author: alice, body: "Review the queue.", target: &toRole, at: at.Add(8 * time.Second)})
	deliver(roleDirect, answersReader, "queued")
	roleDirectReply := written(fixtureMessage{author: alice, body: "Any news on the queue?", target: &toRole, inReplyTo: roleDirect, at: at.Add(9 * time.Second)})
	deliver(roleDirectReply, answersReader, "sent")
	f.send()

	readerMarks := map[string]bool{
		direct.ID: true, readerCopy.ID: true, elsewhere.ID: true, roleDirect.ID: true, roleDirectReply.ID: true,
		onIssue.ID: true, roleOnIssue.ID: true, roleReplyOnIssue.ID: true, routed.ID: false, comment.ID: false,
	}
	cut := asof.CutAt(at.Add(10 * time.Second))
	for _, read := range []struct {
		name    string
		ctx     context.Context
		session string
		since   time.Time
		want    map[string]bool
	}{
		{"the reader's list", t.Context(), answersReader, f.now.Add(-72 * time.Hour), readerMarks},
		{"the reader's list at a cut", asof.WithCut(t.Context(), cut), answersReader, cut.Time().Add(-72 * time.Hour), readerMarks},
		{"the other recipient's list", t.Context(), answersAsker, f.now.Add(-72 * time.Hour), map[string]bool{askerCopy.ID: true}},
	} {
		t.Run(read.name, func(t *testing.T) {
			items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, read.session, read.since, false, false)
			if err != nil {
				t.Fatal(err)
			}
			got := make(map[string]bool, len(items))
			for _, item := range items {
				got[item.ID] = item.Targeted
				if (item.Kind == model.SessionAnswerKindMessage) != item.Targeted {
					t.Errorf("%s comes as kind %s with targeted %t, want the mark on a message alone", item.ID, item.Kind, item.Targeted)
				}
				wire, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				// The mark is sent as true where it holds, and left out where it does not.
				if strings.Contains(string(wire), `"targeted"`) != item.Targeted {
					t.Errorf("%s %s is sent as %s, want targeted present only as true", item.Kind, item.ID, wire)
				}
			}
			if !maps.Equal(got, read.want) {
				t.Errorf("the list marks %v targeted, want %v", got, read.want)
			}
		})
	}
}

// A post with no issue and no document reaches a session only through an attempt to it, as a
// direct message did, and no project owns it. So the answers view lists it to every viewer, as main
// lists a direct message, though the deployment holds a private project and the viewer reads no
// project. Each post is a person's, and the session's own attempt of it is sent or queued: the
// direct post and the broadcast copy that release 1 writes, and a post the base wrote to a role,
// which the bridge carried and whose attempt release 1's relay sent to the session. A second post
// to the role, whose attempt the relay sent to another holder, is in that holder's list alone. A
// person's comment on the private project's issue reached the session too, and only the project's
// member is shown it. Release 1's relay sent each as a comment, so a reader that does not declare
// targetedComments is told of comments with no mark, at the present and at a cut.
func TestTheAnswersViewListsADirectPostAsADirectMessage(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	const holder, role = "session-holder", "role:reviewer"
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('AN', 'Answers', 'alice', 'private')`)
	f.issue("AN-1", 1, "The private plan", nil, nil)
	f.event(issueOwner("AN-1"), "issue.created", alice, map[string]any{"title": "The private plan", "status": "backlog"}, at.Add(-time.Second))
	private := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The plan is ready.", at: at})
	f.commentCreated(private, agentTopic(answersReader))
	// The receipt of a post with no owner is an event of no owner, and a read at a cut takes the
	// attempt's session and state from it.
	receipt := func(id, target, session, state string, at time.Time) {
		f.event(eventOwner{}, "comment.delivery", alice, model.CommentDeliveryEventPayload{
			CommentID: id, Target: target, Attempt: 1, Delivery: "btw", SessionID: &session, State: state,
			DirectSessionID: &session,
		}, at)
	}
	direct := func(body string, broadcast *string, state string, at time.Time) string {
		post := model.Comment{
			ID: uuid.NewString(), DirectSessionID: new(answersReader), BroadcastID: broadcast, Author: alice, Body: body,
			CreatedAt: at, Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
		}
		var position *int
		if broadcast != nil {
			position = new(0)
		}
		f.exec(`insert into comments (id, direct_session_id, broadcast_id, broadcast_position, author, body, created_at)
			values ($1, $2, $3, $4, $5, $6, $7)`, post.ID, answersReader, broadcast, position, f.encode(alice), body, at)
		f.event(eventOwner{}, "comment.created", alice, model.CommentEventPayload{Comment: post}, at)
		target := "session:" + answersReader
		f.exec(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
			values ($1, $2, 1, 'btw', $3, $4, $5)`, post.ID, target, answersReader, state, at)
		receipt(post.ID, target, answersReader, state, at)
		return post.ID
	}
	// The base writes a post to a role with its first attempt naming no session, and the bridge
	// carries both to the comment side. Release 1's relay then sends that attempt, and the session it
	// reached becomes the post's owner, as api's moveCarriedOwner makes it.
	carried := func(body, session string, at time.Time) string {
		m := f.message(fixtureMessage{author: alice, body: body, target: new(role), at: at})
		f.messageCreated(m)
		f.exec(`insert into message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
			values ($1, 1, 'btw', '', 'pending', $2)`, m.ID, at)
		f.exec(`update comment_deliveries set session_id = $3, state = 'sent'
			where comment_id = $1 and target = $2 and attempt = 1`, m.ID, role, session)
		f.exec(`update comments set direct_session_id = $2 where id = $1`, m.ID, session)
		receipt(m.ID, role, session, "sent", at.Add(time.Second))
		return m.ID
	}
	toReader := direct("Are you free?", nil, "sent", at)
	broadcast := uuid.NewString()
	f.exec(`insert into broadcasts (id, author, body, delivery, created_at) values ($1, $2, 'Stand down.', 'btw', $3)`,
		broadcast, f.encode(alice), at.Add(time.Second))
	readerCopy := direct("Stand down.", &broadcast, "queued", at.Add(time.Second))
	toRole := carried("Review the queue.", answersReader, at.Add(2*time.Second))
	toHolder := carried("Review the pool.", holder, at.Add(3*time.Second))
	f.send()

	noProject := model.Viewer{Person: "bob", Open: true, AnyPrivate: true}
	member := model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN"}}
	cut := asof.CutAt(at.Add(10 * time.Second))
	for _, when := range []struct {
		name  string
		ctx   context.Context
		since time.Time
	}{
		{"at the present", t.Context(), f.now.Add(-72 * time.Hour)},
		{"at a cut", asof.WithCut(t.Context(), cut), cut.Time().Add(-72 * time.Hour)},
	} {
		for _, read := range []struct {
			name    string
			viewer  model.Viewer
			session string
			want    map[string]bool
		}{
			{"the reader's list to a viewer that reads no project", noProject, answersReader,
				map[string]bool{toReader: false, readerCopy: false, toRole: false}},
			{"the reader's list to the private project's member", member, answersReader,
				map[string]bool{toReader: false, readerCopy: false, toRole: false, private.ID: false}},
			{"the other holder's list to a viewer that reads no project", noProject, holder,
				map[string]bool{toHolder: false}},
		} {
			t.Run(read.name+" "+when.name, func(t *testing.T) {
				items, err := List(when.ctx, f.database.Pool, read.viewer, read.session, when.since, false, false)
				if err != nil {
					t.Fatal(err)
				}
				got := make(map[string]bool, len(items))
				for _, item := range items {
					got[item.ID] = item.Targeted
				}
				if !maps.Equal(got, read.want) {
					t.Errorf("the list marks %v targeted, want %v", got, read.want)
				}
			})
		}
	}
}

func TestCommandAnswersUseRecordedAttemptOutcomes(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	target := "session:" + answersReader
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "Not a direct Send", &target, nil)
	broadcast := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at, broadcast: f.broadcast(alice, "/cost", "steer")})
	f.commandDelivery(broadcast, 1, commandAttempt{mode: "steer", state: "sent", receiptAt: at})
	// These are literal examples of what the hosts store, not output produced by the reader.
	const hardStop = "The message was not sent: this session closed before the command ran."
	const waiting = "/cost is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply."
	const tokenlessRefusal = "This message was not run: the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command's name without the slash)"
	cases := []struct {
		name, line, reply string
		mode, failure     string
		unaccepted        bool
		otherReplyAuthor  bool
		scope             string
		retry             string
		followUp          string
		afterFollowUp     string
		notListed         bool
		want              model.SessionAnswerCommandOutcome
		id                string
	}{
		{name: "Oh My Pi model pick wins over an unaccepted retry", line: "/model test/dummy",
			reply: "Model set to test/dummy.", retry: "aside", want: "ran"},
		{name: "an accepted Aside cannot become a Send on retry", line: "/effort high", mode: "aside",
			reply: "Thinking set to high.", retry: "steer", want: "ran"},
		{name: "an Aside shell ran", line: "!true", mode: "aside",
			reply: "!true\n\nThe command printed nothing.", want: "ran"},
		{name: "an Aside slash was refused", line: "/new", mode: "aside",
			reply: "/new runs only in the session's own terminal; nothing was sent.", want: "refused"},
		{name: "an Aside failed before handoff", line: "/cost", mode: "aside", failure: hardStop, want: "not_sent"},
		{name: "an Aside has no reported outcome", line: "!printf hi", mode: "aside", want: "not_known"},
		{name: "an Aside waiting notice is not a completed run", line: "/cost", mode: "aside",
			reply: waiting, want: "not_known"},
		{name: "an Aside completion follows a waiting notice", line: "/cost", mode: "aside", reply: waiting,
			followUp: "/cost ran in this session and printed nothing.", want: "ran"},
		{name: "an Aside replacement reply is not this session's outcome", line: "/cost", mode: "aside",
			reply: "/cost ran in this session and printed nothing.", otherReplyAuthor: true, want: "not_known"},
		{name: "an unaccepted Aside proves no outcome", line: "/cost", mode: "aside",
			reply: "/cost ran in this session and printed nothing.", unaccepted: true, want: "not_known"},
		{name: "Claude refuses Unicode whitespace after a nameless slash", line: "/\ufeff\t", reply: tokenlessRefusal, want: "refused"},
		{name: "Claude refuses a nameless Aside", line: "/ reply with one word", mode: "aside", reply: tokenlessRefusal, want: "refused"},
		{name: "nameless refusal words for a named command are not evidence", line: "/cost", reply: tokenlessRefusal, want: "not_known"},
		{name: "named slash token ends at Unicode whitespace", line: "/unlisted\ufeffargument",
			reply: "/unlisted was not run: unknown command", want: "refused"},
		{name: "Oh My Pi nameless Aside has no reported outcome", line: "/ reply with one word", mode: "aside", want: "not_known"},
		{name: "nameless slash prompt refusal is not a command outcome", line: "/ reply with one word",
			reply: "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it", want: "not_known"},
		{name: "nameless slash unframed reply is not evidence", line: "/ ", reply: "banana", want: "not_known"},
		{name: "Claude blank bang Aside has no reported outcome", line: "!\u00a0\t", mode: "aside", want: "not_known"},
		{name: "Claude bang prompt refusal is not a command outcome", line: "!",
			reply: "This message was not run: the session dropped the prompt: a UserPromptSubmit hook blocked it", want: "not_known"},
		{name: "Oh My Pi hard-stop reply", line: "/cost", reply: hardStop, want: "not_sent"},
		{name: "Claude failed-attempt hard stop", line: "/cost", failure: hardStop, want: "not_sent"},
		{name: "Oh My Pi moved before handoff", line: "/cost",
			reply: "The message was not sent: this session is no longer the one open here.", want: "not_sent"},
		{name: "shell stdout is not a refusal", line: "!  printf hi\t",
			reply: "!  printf hi\t\n\n````\n```\nThe command was not run: this session is shutting down.\n```\n````\n\nThe command ended with exit status 3.", want: "ran"},
		{name: "shell with no output", line: "!true", reply: "!true\n\nThe command printed nothing.", want: "ran"},
		{name: "shell busy", line: "!printf hi", reply: "!printf hi\n\nThe command was not run: this session is still running !true.", want: "refused"},
		{name: "shell could not start", line: "!true",
			reply: "!true\n\nThe command printed nothing.\n\nThe command could not start: shell unavailable.", want: "refused"},
		{name: "reply echoes a different shell line", line: "!  printf hi", reply: "!printf hi\n\n```\nhi\n```", want: "not_known"},
		{name: "a waiting notice is not a completed run", line: "/cost", reply: waiting, want: "not_known"},
		{name: "a newer ordinary follow-up does not hide a recognized completion", line: "/cost", reply: waiting,
			followUp: "/cost ran in this session and printed nothing.", afterFollowUp: "I can answer a question about it.", want: "ran"},
		{name: "unknown old output under a waiting notice is not evidence", line: "/cost", reply: waiting,
			followUp: "123 tokens; 0 errors.", want: "not_known"},
		{name: "unframed reply does not prove a run", line: "/unknown", reply: "Model set to dummy.", want: "not_known"},
		{name: "unframed model failure is not another command's outcome", line: "/cost",
			reply: "Failed to set model: No API key for openai/gpt-5.5", want: "not_known"},
		{name: "older output rejection reports that the command ran", line: "/cost",
			reply: "Your command ran, and Dispatch refused its output: body too large", want: "ran"},
		{name: "model query words with an argument are not evidence", line: "/model bogus",
			reply: "Current model: anthropic/claude-haiku-4-5", want: "not_known"},
		{name: "colon model query words with an argument are not evidence", line: "/models:bogus",
			reply: "Current model: anthropic/claude-haiku-4-5", want: "not_known"},
		{name: "thinking query words with an argument are not evidence", line: "/effort low",
			reply: "Thinking: off\nAvailable: off, auto, minimal, low, medium, high, xhigh", want: "not_known"},
		{name: "model query trims every JavaScript whitespace character",
			line:  "/models:\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff",
			reply: "Current model: anthropic/claude-haiku-4-5", want: "ran"},
		{name: "thinking query trims every JavaScript whitespace character",
			line:  "/effort:\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff",
			reply: "Thinking: off\nAvailable: off, auto, minimal, low, medium, high, xhigh", want: "ran"},
		{name: "model query does not trim non-JavaScript whitespace", line: "/model:\u0085",
			reply: "Current model: anthropic/claude-haiku-4-5", want: "not_known"},
		{name: "thinking query does not trim non-JavaScript whitespace", line: "/effort:\u0085",
			reply: "Thinking: off\nAvailable: off, auto, minimal, low, medium, high, xhigh", want: "not_known"},
		{name: "Claude effort refusal words are not another command's outcome", line: "/cost",
			reply: "Invalid argument: bogus. Valid options are: low, medium, high, xhigh, max, auto", want: "not_known"},
		{name: "Claude effort refusal words do not classify a colon command", line: "/effort:bogus",
			reply: "Invalid argument: bogus. Valid options are: low, medium, high, xhigh, max, auto", want: "not_known"},
		{name: "a refusal names a different slash command", line: "/cost", reply: "/other was not run: unknown command", want: "not_known"},
		{name: "reply by a replacement is not this session's outcome", line: "/cost",
			reply: "/cost ran in this session and printed nothing.", otherReplyAuthor: true, want: "not_known"},
		{name: "unaccepted Send does not take credit for a reply", line: "/cost",
			reply: "/cost ran in this session and printed nothing.", unaccepted: true, want: "not_known"},
		{name: "an unaccepted delivery failure stays out", line: "/cost", failure: hardStop, unaccepted: true, notListed: true},
		{name: "generic failure stays out", line: "/cost", failure: "listener unreachable", notListed: true},
		{name: "a failed ordinary Send stays out even with the same failure text", line: "Please wait.", failure: hardStop, notListed: true},
		{name: "ordinary Send text is unmarked", line: "Please run /model later.", reply: hardStop},
		{name: "nameless slash stopped before handoff", line: "/\u00a0not a command", reply: hardStop, want: "not_sent"},
		{name: "blank bang stopped before handoff", line: "!\u00a0\t", reply: hardStop, want: "not_sent"},
		{name: "indented command-like text", line: " /model", reply: hardStop},
		{name: "BTW stays unmarked", line: "/cost", reply: hardStop, mode: "btw", unaccepted: true},
		{name: "issue message stays unmarked", line: "/cost", scope: "issue", unaccepted: true},
		{name: "broadcast thread reply stays unmarked", line: "/cost", scope: "broadcast", unaccepted: true},
		{name: "message written by an agent for a person stays unmarked", line: "/cost", scope: "act", unaccepted: true},
		{name: "delivery to a session other than the target stays unmarked", line: "/cost", scope: "target", unaccepted: true},
		{name: "another person's retry is a command with no known outcome", line: "/cost", scope: "requester", unaccepted: true, want: "not_known"},
	}
	for i := range cases {
		tc := &cases[i]
		message := fixtureMessage{author: alice, body: tc.line, target: &target, at: at}
		switch tc.scope {
		case "issue":
			message.issue = "AN-1"
		case "broadcast":
			message.inReplyTo = broadcast
		case "act":
			message.author.Act = &model.ActorAct{Session: answersAsker}
		case "target":
			message.target = new("session:" + answersAsker)
		}
		m := f.message(message)
		tc.id = m.ID
		a := commandAttempt{mode: tc.mode, state: "sent", failure: tc.failure, receiptAt: at}
		if a.mode == "" {
			a.mode = "steer"
		}
		if !tc.unaccepted {
			a.acceptedAt = new(at.Add(time.Second))
		}
		if tc.failure != "" {
			a.state, a.receiptAt = "failed", at.Add(2*time.Second)
		}
		if tc.reply != "" {
			author := reader
			if tc.otherReplyAuthor {
				author = asker
			}
			a.reply = f.message(fixtureMessage{author: author, body: tc.reply, target: &target, inReplyTo: m, at: at.Add(2 * time.Second)})
		}
		f.commandDelivery(m, 1, a)
		if tc.followUp != "" {
			f.message(fixtureMessage{author: reader, body: tc.followUp, target: &target, inReplyTo: a.reply, at: at.Add(3 * time.Second)})
		}
		if tc.afterFollowUp != "" {
			f.message(fixtureMessage{author: reader, body: tc.afterFollowUp, target: &target, inReplyTo: a.reply, at: at.Add(4 * time.Second)})
		}
		if tc.scope == "requester" {
			f.exec(`update message_deliveries set requested_by = $2 where message_id = $1`, m.ID, f.encode(bob))
		}
		if tc.retry != "" {
			// A later delivery exists but does not run the command; its reply is not evidence.
			retry := f.message(fixtureMessage{author: reader, body: hardStop, target: &target, inReplyTo: m, at: at.Add(3 * time.Second)})
			f.commandDelivery(m, 2, commandAttempt{mode: tc.retry, state: "sent", reply: retry, receiptAt: retry.CreatedAt})
		}
	}
	f.send()
	items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, f.now.Add(-72*time.Hour), true, false)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]model.SessionAnswer, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	if item, listed := byID[broadcast.ID]; !listed || item.CommandOutcome != "" {
		t.Fatalf("broadcast should be listed without a command outcome: %+v", item)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item, listed := byID[tc.id]
			if tc.notListed {
				if listed {
					t.Fatalf("undelivered item was listed: %+v", item)
				}
				return
			}
			if !listed || item.Text != tc.line || item.CommandOutcome != tc.want {
				t.Fatalf("listed = %t, text = %q, outcome = %q; want %q, %q", listed, item.Text, item.CommandOutcome, tc.line, tc.want)
			}
			wire, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(wire), `"command_outcome"`) != (tc.want != "") {
				t.Fatalf("unexpected command_outcome presence in %s", wire)
			}
		})
	}
}

func TestCommandReplyOutcomesMatchHostFixture(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../../contracts/fixtures/command-reply-outcomes.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string                            `json:"name"`
		Line    string                            `json:"line"`
		Reply   string                            `json:"reply"`
		Outcome model.SessionAnswerCommandOutcome `json:"outcome"`
		id      string
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("the shared command reply fixture is empty")
	}
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	target := "session:" + answersReader
	for i := range cases {
		tc := &cases[i]
		m := f.message(fixtureMessage{author: alice, body: tc.Line, target: &target, at: at})
		tc.id = m.ID
		var reply *writtenMessage
		if tc.Reply != "" {
			reply = f.message(fixtureMessage{author: reader, body: tc.Reply, target: &target, inReplyTo: m, at: at.Add(2 * time.Second)})
		}
		f.commandDelivery(m, 1, commandAttempt{
			mode: "steer", state: "sent", acceptedAt: new(at.Add(time.Second)),
			reply: reply, receiptAt: at.Add(2 * time.Second),
		})
	}
	f.send()
	items, err := List(t.Context(), f.database.Pool, *model.ServerViewer, answersReader, f.now.Add(-72*time.Hour), true, false)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]model.SessionAnswer, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			got, listed := byID[tc.id]
			if !listed || got.Text != tc.Line || got.CommandOutcome != tc.Outcome {
				t.Fatalf("%q replied %q: listed %t, got %+v, want outcome %q", tc.Line, tc.Reply, listed, got, tc.Outcome)
			}
		})
	}
}

func TestCommandAnswersRespectTheCut(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	at := f.now.Add(-time.Hour)
	acceptedAt, outcomeAt := at.Add(time.Second), at.Add(3*time.Second)
	target := "session:" + answersReader
	run := f.message(fixtureMessage{author: alice, body: "/effort high", target: &target, at: at})
	reply := f.message(fixtureMessage{author: reader, body: "Thinking set to high.", target: &target, inReplyTo: run, at: outcomeAt})
	f.commandDelivery(run, 1, commandAttempt{mode: "steer", state: "sent", acceptedAt: &acceptedAt, reply: reply, receiptAt: at})

	stopped := f.message(fixtureMessage{author: alice, body: "/cost", target: &target, at: at})
	f.event(stopped.owner, "message.delivery", alice, model.MessageDeliveryEventPayload{
		MessageID: stopped.ID, Attempt: 1, Delivery: "steer", SessionID: answersReader, State: "sent",
	}, at)
	f.commandDelivery(stopped, 1, commandAttempt{mode: "steer", state: "failed", acceptedAt: &acceptedAt,
		failure: "The message was not sent: this session closed before the command ran.", receiptAt: outcomeAt})
	f.send()

	for _, tc := range []struct {
		name string
		at   time.Time
		want [2]model.SessionAnswerCommandOutcome
	}{
		{"before acceptance", at, [2]model.SessionAnswerCommandOutcome{"not_known", "not_known"}},
		{"after acceptance but before the outcomes", at.Add(2 * time.Second), [2]model.SessionAnswerCommandOutcome{"not_known", "not_known"}},
		{"once both outcomes are recorded", outcomeAt, [2]model.SessionAnswerCommandOutcome{"ran", "not_sent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := List(asof.WithCut(t.Context(), asof.CutAt(tc.at)), f.database.Pool, *model.ServerViewer, answersReader, tc.at.Add(-72*time.Hour), true, false)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]model.SessionAnswerCommandOutcome{}
			for _, item := range items {
				got[item.ID] = item.CommandOutcome
			}
			if len(items) != 2 || got[run.ID] != tc.want[0] || got[stopped.ID] != tc.want[1] {
				t.Fatalf("outcomes at the cut: %v; want run = %q, stopped = %q", got, tc.want[0], tc.want[1])
			}
		})
	}
}

// An agent's answers at a cut list a post whose attempt to the agent had been sent by the cut: one
// whose attempt failed after it, which the present read leaves out, and one whose attempt began
// less than an hour before the window, on a comment written inside it. They leave out a post sent
// to another agent.
func TestTheAnswersAtACutListWhatHadReachedTheSessionByThen(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "What reached the session", nil, nil)
	cut := f.now.Add(-time.Hour)
	since := cut.Add(-72 * time.Hour)
	mention := func(session, state string, at, attempted time.Time) *writtenComment {
		comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "@" + session + ", look at this.", at: at})
		f.commentCreated(comment)
		f.commentDelivery(comment, session, state, attempted)
		f.commentReceipt(comment, session, "sent", attempted)
		return comment
	}
	sent := cut.Add(-10 * time.Minute)
	failedMention := mention(answersReader, "failed", sent, sent)
	f.commentReceipt(failedMention, answersReader, "failed", cut.Add(5*time.Minute))
	early := mention(answersReader, "sent", since.Add(10*time.Minute), since.Add(-30*time.Minute))
	mention(answersAsker, "sent", sent, sent)
	failedMessage := f.message(fixtureMessage{author: alice, body: "Are you free?", target: new("session:" + answersReader), at: sent})
	f.messageCreated(failedMessage)
	f.messageDelivery(failedMessage, answersReader, "steer", "failed", sent)
	for state, at := range map[string]time.Time{"sent": sent, "failed": cut.Add(5 * time.Minute)} {
		f.event(failedMessage.owner, "message.delivery", alice, model.MessageDeliveryEventPayload{
			MessageID: failedMessage.ID, Attempt: 1, Delivery: "steer", SessionID: answersReader, State: state,
		}, at)
	}
	f.send()

	for _, read := range []struct {
		name string
		ctx  context.Context
		want []string
	}{
		{"at the cut", asof.WithCut(t.Context(), asof.CutAt(cut)), []string{failedMention.ID, failedMessage.ID, early.ID}},
		{"at the present", t.Context(), []string{early.ID}},
	} {
		items, err := List(read.ctx, f.database.Pool, *model.ServerViewer, answersReader, since, false, false)
		if err != nil {
			t.Fatalf("%s: %v", read.name, err)
		}
		var listed []string
		for _, item := range items {
			listed = append(listed, item.ID)
		}
		slices.Sort(listed)
		slices.Sort(read.want)
		if !slices.Equal(listed, read.want) {
			t.Errorf("%s the answers list %v, want %v (the mention that failed later is %s, the message %s, the mention from before the window %s)",
				read.name, listed, read.want, failedMention.ID, failedMessage.ID, early.ID)
		}
	}
}

// Each statement of the read at a cut can use the same destination index as the present read, but
// with both bounds of the window: the read of the publication evidence (cutPublicationQuery) and
// the read of the items (cutQuery). A server viewer can read all projects and sessions, so the
// evidence needs no owner lookups for such a viewer.
func TestTheCutAnswersReadBoundsPublicationEvidenceByTopicAndWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const session = "session-reader"
	topic := contracts.LegacyAgentSubject(session)
	cut := asof.CutAt(time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC))
	since := cut.Time().Add(-72 * time.Hour)
	// The target topic has rows just outside both bounds. The window itself contains many
	// other sessions' events. Only one unconfirmed event matches both index keys, and every other
	// event is published, as in a deployment's log: with none published, an index on published_at
	// would be empty, and the cheapest read of any statement that bounds published_at.
	if _, err := database.Pool.Exec(ctx, `
		with project as (
			insert into projects (key, name, default_assignee, visibility)
			values ('PLAN', 'Plan checks', 'alice', 'private') returning key
		), issue as (
			insert into issues (key, project_key, number, title, created_by, rank, created_at)
			select 'PLAN-1', key, 1, 'Publication plan', '{"kind":"user","id":"alice"}', 'U1',
				$1::timestamptz - interval '1 hour' from project returning *
		), issue_event as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select key, 1, 'issue.created', created_by, to_jsonb(issue), false, created_at from issue
		), message as (
			insert into messages (issue_key, author, body, created_at)
			select key, created_by, 'The private publication.', $1 from issue returning *
		)
		insert into events (issue_key, type, actor, payload, notify, created_at, published_at, published_destinations, seq)
		select case when n = 6000 then message.issue_key end, 'message.created', message.author,
		       case when n = 6000 then to_jsonb(message) else '{}'::jsonb end, false, at.created,
		       case when n <> 6000 then at.created end,
		       array[case when n < 6000 or n = 6000 then $3::text else $3 || '-other-' || n % 80 end],
		       case when n = 6000 then 2 else 0 end
		from generate_series(0, 17999) n cross join message
		cross join lateral (select case when n < 3000 then $1::timestamptz - interval '1 microsecond'
		                                when n < 6000 then $2::timestamptz + interval '1 microsecond'
		                                else $1::timestamptz end as created) at
	`, since, cut.Time(), topic); err != nil {
		t.Fatalf("seed the window and surrounding events: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	const index = "events_person_words_destinations"
	for _, statement := range []struct {
		name, sql                      string
		args                           []any
		serverEvidence, memberEvidence bool
	}{
		{"cutPublicationQuery, server", cutPublicationQuery, []any{since, topic, cut.Time(), serverVisibility}, true, false},
		{"cutPublicationQuery, member", cutPublicationQuery, []any{since, topic, cut.Time(),
			`{"person":"alice","open":true,"private":true,"sees":["PLAN"]}`}, false, true},
		{"cutQuery", cutQueries.of(legacyReader), []any{session, since, topic, cut.Time(), serverVisibility}, false, false},
	} {
		bound, err := asof.Bind(statement.sql, cut)
		if err != nil {
			t.Fatal(err)
		}
		plan, _ := explaintest.AnalyzedPlan(t, ctx, database.Pool, bound, statement.args...)
		scans := 0
		ownerRead := false
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Index == index && node.Loops > 0 {
				scans++
				if node.Loops != 1 || node.Rows != 1 ||
					!strings.Contains(node.IndexCond, "published_destinations @>") ||
					!strings.Contains(node.IndexCond, "created_at >=") ||
					!strings.Contains(node.IndexCond, "created_at <=") {
					t.Errorf("%s did not read one matching row under both bounds: %+v", statement.name, node)
				}
			}
			ownerRead = ownerRead || (node.Relation == "issues" && node.Loops > 0 && node.Rows == 1)
			if statement.serverEvidence && node.Relation != "" && node.Relation != "events" {
				t.Errorf("the publication evidence read %s (%g loops)", node.Relation, node.Loops)
			}
		}
		if scans != 1 {
			t.Fatalf("%s should scan %s once, got %d:\n%s",
				statement.name, index, scans, explaintest.Outline(t, plan))
		}
		if statement.memberEvidence && !ownerRead {
			t.Errorf("%s did not read the message's project owner:\n%s", statement.name, explaintest.Outline(t, plan))
		}
	}
	items, err := List(asof.WithCut(ctx, cut), database.Pool, *model.ServerViewer, session, since, true, false)
	if !errors.Is(err, ErrPublicationAtCutUnknown) || items != nil {
		t.Fatalf("the unconfirmed event should leave the items unknown, got %#v, %v", items, err)
	}

	// A resolution that is not a decline is not S1 evidence, even on the exact topic.
	if _, err := database.Pool.Exec(ctx, `
		update events set type = 'ask.resolved', payload = '{"resolution":{"kind":"retracted"}}'
		where created_at = $1 and published_destinations @> array[$2::text]
	`, since, topic); err != nil {
		t.Fatalf("replace the one qualifying event with a retraction: %v", err)
	}
	items, err = List(asof.WithCut(ctx, cut), database.Pool, *model.ServerViewer, session, since, true, false)
	if err != nil || items == nil || len(items) != 0 {
		t.Fatalf("the retraction and out-of-window events should give an empty list, got %#v, %v", items, err)
	}
}

// The read of a session's comment deliveries (mentioned, and failed_receipt_ids in a read that
// marks commands) is a scan of comment_deliveries_session (0146) over the window's range, the
// session's entries created since an hour before the window's start, never a read of every
// delivery the session ever received: a long-lived session that receives every broadcast copy
// holds tens of thousands. A command's attempts are probed by the post's id, never by a read of the
// session's window for each command. It is explained twice: as the custom plan a statement's first
// runs get, and as the generic plan Postgres caches for it afterwards, which knows neither the
// session nor the window's start. The deliveries are 4,000 broadcast copies, each a direct post
// with its one attempt, over 20 sessions, one an hour back from the database's now.
func TestTheReadOfASessionsCommentDeliveriesReadsItsWindowsRange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		with posts as (
			insert into comments (author, body, direct_session_id, created_at)
			select '{"kind":"user","id":"alice"}', 'Broadcast.', 'session-' || n % 20, now() - n * interval '1 hour'
			from generate_series(1, 4000) n
			returning id, direct_session_id, created_at
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		select id, 'session:' || direct_session_id, 1, 'btw', direct_session_id, 'sent', created_at
		from posts
	`); err != nil {
		t.Fatalf("seed the deliveries: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze comments, comment_deliveries`); err != nil {
		t.Fatalf("analyze the deliveries: %v", err)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	explain := func(statement string, args ...any) json.RawMessage {
		t.Helper()
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+statement, args...).Scan(&raw); err != nil {
			t.Fatalf("explain %s: %v", statement, err)
		}
		return explaintest.OnePlan(t, raw)
	}

	since := time.Now().Add(-72 * time.Hour)
	const session, topic = "session-1", "notifications.agent.session-1"
	query, commandQuery := queries.of(legacyReader), queries.of(commandReader)
	requireCommentDeliveryPlan(t, explain(query, session, since, topic, serverVisibility), 1, "custom plan")
	requireCommentDeliveryPlan(t, explain(commandQuery, session, since, topic, serverVisibility), 2, "capable custom plan")
	// Move the post test outside the ordered subquery: the result is the same, but every command
	// reads the recipient's window again before checking post IDs.
	control := strings.NewReplacer(
		"select attempt, delivery, session_id, state, created_at",
		"select comment_id, attempt, delivery, session_id, state, created_at",
		"where comment_id = c.id and accepted.session_id is null and cmd.head is not null",
		"where accepted.session_id is null and cmd.head is not null"+
			" and session_id = $1 and state in "+model.DeliveryTakenStatesSQL+" and created_at >= $2 - interval '1 hour'",
		"where d.session_id = $1 and d.state in",
		"where d.comment_id = c.id and d.session_id = $1 and d.state in",
	).Replace(query)
	broad := explain(control, session, since, topic, serverVisibility)
	explaintest.RequireControlFails(t, "custom plan", "window scan on each command", "a window scan from a post-keyed probe",
		broad, func(t testing.TB) { requireCommentDeliveryPlan(t, broad, 1, "window scan on each command") })
	if _, err := tx.Exec(ctx, "prepare session_answers (text, timestamptz, text, jsonb) as "+query); err != nil {
		t.Fatalf("prepare the read: %v", err)
	}
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("force generic plans: %v", err)
	}
	requireCommentDeliveryPlan(t, explain(`execute session_answers('session-1', now() - interval '72 hours', 'notifications.agent.session-1', '`+serverVisibility+`')`),
		1, "generic plan")
	if _, err := tx.Exec(ctx, "prepare command_session_answers (text, timestamptz, text, jsonb) as "+commandQuery); err != nil {
		t.Fatalf("prepare the capable read: %v", err)
	}
	requireCommentDeliveryPlan(t, explain(`execute command_session_answers('session-1', now() - interval '72 hours', 'notifications.agent.session-1', '`+serverVisibility+`')`),
		2, "capable generic plan")
}

// requireCommentDeliveryPlan permits only window scans of the session's comment deliveries, each
// through comment_deliveries_session under both the session and the window's start, its own index
// condition or its bitmap's, and three probes keyed by the post's ID, two of a command's attempts
// and one of the attempt that reached the session, not a window scan for each post.
func requireCommentDeliveryPlan(t testing.TB, plan json.RawMessage, windows int, subject string) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	children := explaintest.Children(nodes)
	var windowScans, probes int
	for at, node := range nodes {
		if node.Relation != "comment_deliveries" {
			continue
		}
		index, cond := node.Index, node.IndexCond
		if node.Type == "Bitmap Heap Scan" && len(children[at]) == 1 && nodes[children[at][0]].Type == "Bitmap Index Scan" {
			index, cond = nodes[children[at][0]].Index, nodes[children[at][0]].IndexCond
		}
		source := node.Alias == "cd" || node.Alias == "failed"
		switch {
		case source && index == "comment_deliveries_session" &&
			strings.Contains(cond, "(session_id = ") && strings.Contains(cond, "(created_at >= "):
			windowScans++
		case !source && strings.Contains(cond, "(comment_id = "):
			probes++
		default:
			t.Errorf("%s: %s (alias %s) reads deliveries on %q, want a bounded source or a post ID probe:\n%s",
				subject, node, node.Alias, cond, plan)
		}
	}
	if windowScans != windows || probes != 3 {
		t.Errorf("%s: %d window scans, %d post ID probes; want %d and 3:\n%s", subject, windowScans, probes, windows, plan)
	}
}
