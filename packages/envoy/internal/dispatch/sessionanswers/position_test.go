package sessionanswers

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var (
	privateProjectMember    = model.Viewer{Person: "alice", Open: true, AnyPrivate: true, Sees: []string{"AN"}}
	privateProjectNonmember = model.Viewer{Person: "bob", Open: true, AnyPrivate: true}
)

func privateProjectFixture(t *testing.T) *answersFixture {
	t.Helper()
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee, visibility) values ('AN', 'Answers', 'alice', 'private')`)
	f.issue("AN-1", 1, "A private issue", nil, nil)
	return f
}

// openProject adds the public project OP and returns a reader who sees it and not the private AN.
func (f *answersFixture) openProject() model.Viewer {
	f.exec(`insert into projects (key, name, default_assignee) values ('OP', 'Open', 'alice')`)
	reader := privateProjectNonmember
	reader.Sees = []string{"OP"}
	return reader
}

func (f *answersFixture) hiddenSession() string {
	const session = "session-placed-in-an"
	f.exec(`insert into session_projects (session_id, project_key) values ($1, 'AN')`, session)
	return session
}

// hiddenSessionFile is a file of the conversation of a session that works in the private project AN.
func (f *answersFixture) hiddenSessionFile() eventOwner {
	const fileID = "3f1c7a52-6d0e-4b9a-8c55-91e2d7a4b680"
	session := f.hiddenSession()
	f.exec(`insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, $2, 'plan-png', 'plan.png', 'image', jsonb_build_object('kind', 'session', 'id', $2::text))`, fileID, session)
	return eventOwner{artifactID: new(fileID), key: fileID}
}

func (f *answersFixture) positionFor(t *testing.T, viewer model.Viewer) Position {
	t.Helper()
	position, err := PositionAt(t.Context(), f.database.Pool, viewer, f.newest(t), f.now.Add(-7*24*time.Hour))
	if err != nil {
		t.Fatalf("read %s's position: %v", viewer.Person, err)
	}
	return position
}

// A cursor tells its reader nothing of a person's event it may not read (positionQuery's event
// arms, readableEvent): after a comment.created event on a private project's issue, or on a file of
// a session that works in the project (OutOfSight), that the outbox has not published, one
// published past the catch-up cursor, and one published with no catch-up cursor, a reader who does
// not see the project gets the event in the cursor's first two numbers alone, and a reader who sees
// it gets the event's created_at as the cursor's Unsettled too. Of a direct message to that session,
// which has no owner, neither gets more.
func TestACursorCarriesNoTimeOfAnEventItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"unpublished", "published past the catch-up cursor", "published with no catch-up cursor"} {
		for _, on := range []string{"an issue", "a session's file", "a hidden agent's direct message"} {
			t.Run(arm+" on "+on, func(t *testing.T) {
				t.Parallel()
				f := privateProjectFixture(t)
				at := f.now.Add(-10 * time.Minute)
				owner, eventType, id, settles := issueOwner("AN-1"), "comment.created", uuid.NewString(), at
				switch on {
				case "a session's file":
					owner = f.hiddenSessionFile()
				case "a hidden agent's direct message":
					owner, eventType, settles = eventOwner{}, "message.created", time.Time{}
					id = f.message(fixtureMessage{author: alice, body: "Which queue is next?", target: new("session:" + f.hiddenSession()), at: at}).ID
				}
				var publishedAt *time.Time
				if arm != "unpublished" {
					publishedAt = new(at.Add(time.Second))
				}
				if arm == "published past the catch-up cursor" {
					f.exec(`insert into event_recipients_catch_up (published_at, event_id) values ($1, 0)`, at.Add(-time.Hour))
				}
				f.writeEvent(recipientsEvent{owner: owner, eventType: eventType, actor: alice,
					payload: map[string]any{"id": id}, at: at, publishedAt: publishedAt})
				f.send()
				outside, inside := f.positionFor(t, privateProjectNonmember), f.positionFor(t, privateProjectMember)
				if outside.ID == 0 || outside.ID != inside.ID || !outside.CreatedAt.Equal(inside.CreatedAt) {
					t.Fatalf("the readers' positions name events %d at %v and %d at %v, want the one event both", outside.ID, outside.CreatedAt, inside.ID, inside.CreatedAt)
				}
				if !outside.Unsettled.IsZero() {
					t.Errorf("a reader who does not see the project gets cursor %s, want no Unsettled from the private event", outside.Cursor())
				}
				if !inside.Unsettled.Equal(settles) {
					t.Errorf("a reader who sees the project gets Unsettled %v, want %v", inside.Unsettled, settles)
				}
			})
		}
	}
}

// A cursor waits for the oldest event of a person that the outbox has not published and that its
// reader may read, wherever older events and newer ones that the reader may not read stand beside
// it, and in whatever order they were written (positionQuery's walk of the unpublished events). A
// reader who sees them all waits for the oldest of all.
func TestACursorWaitsForTheOldestUnpublishedEventItsReaderMayRead(t *testing.T) {
	t.Parallel()
	f := privateProjectFixture(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('PU', 'Public answers', 'alice')`)
	f.exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('PU-1', 'PU', 1, 'A public issue', $1, 'U1')`, f.encode(alice))
	readable, private, file := issueOwner("PU-1"), issueOwner("AN-1"), f.hiddenSessionFile()
	ago := func(minutes int) time.Time { return f.now.Add(-time.Duration(minutes) * time.Minute) }
	for _, unpublished := range []struct {
		owner   eventOwner
		minutes int
	}{{readable, 3}, {file, 10}, {readable, 6}, {private, 8}, {readable, 5}, {file, 4}} {
		f.writeEvent(recipientsEvent{owner: unpublished.owner, eventType: "comment.created", actor: alice,
			payload: map[string]any{"id": uuid.NewString()}, at: ago(unpublished.minutes)})
	}
	f.send()
	outsider, member := privateProjectNonmember, privateProjectMember
	outsider.Sees, member.Sees = []string{"PU"}, []string{"AN", "PU"}
	if outside := f.positionFor(t, outsider); !outside.Unsettled.Equal(ago(6)) {
		t.Errorf("a reader who does not see the project gets Unsettled %v, want %v, the oldest event they may read", outside.Unsettled, ago(6))
	}
	if inside := f.positionFor(t, member); !inside.Unsettled.Equal(ago(10)) {
		t.Errorf("a reader who sees the project gets Unsettled %v, want %v, the oldest event of all", inside.Unsettled, ago(10))
	}
}
