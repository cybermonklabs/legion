package sessionanswers

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const hiddenSession = "session-placed-in-an"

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
	f.exec(`insert into session_projects (session_id, project_key) values ($1, 'AN')`, hiddenSession)
	return hiddenSession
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
// a session that works in the project (OutOfSight), that the outbox has not published, or published
// a moment ago, a reader who does
// not see the project gets the event in the cursor's first two numbers alone, and a reader who sees
// it gets the event's created_at as the cursor's Unsettled too. Of a direct message to that session,
// which has no owner, neither gets more.
func TestACursorCarriesNoTimeOfAnEventItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"unpublished", "published a moment ago"} {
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
					publishedAt = new(time.Now())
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

// The outbox writes the row of a session's late copy once the copy's event is published
// (outbox's nameSessions), and no event names the item then: a position taken after the publish and
// before that row has to hold the event unsettled, so that the next after read lists the item.
func TestAnAfterReadFromAPositionBeforeALateCopysRowListsTheItem(t *testing.T) {
	t.Parallel()
	f := newCommandAnswersFixture(t)
	f.exec(`insert into projects (key, name, default_assignee) values ('AN', 'Answers', 'alice')`)
	f.issue("AN-1", 1, "The queue", nil, nil)
	published := time.Now().UTC().Truncate(time.Microsecond)
	comment := f.comment(fixtureComment{issue: "AN-1", author: alice, body: "The queue is drained.", at: published.Add(-time.Minute)})
	f.writeEvent(recipientsEvent{owner: comment.owner, eventType: "comment.created", actor: alice,
		payload: f.commentPayload(comment), at: comment.CreatedAt, publishedAt: &published})
	f.send()
	position := f.position(t)

	f.recipient("comment.created", comment.ID, model.RecipientKindSession, answersReader, model.RecipientReasonRoute, 1, false)
	f.send()

	change := f.changesSince(t, answersReader, position)
	f.requireChanged(t, answersReader, change.Changed, model.SessionAnswerRef{Kind: model.SessionAnswerKindComment, ID: comment.ID})

	f.exec(`update event_delivery_state set published_at = published_at - interval '1 minute' where published_at = $1`, published)
	f.send()
	settled := f.changesSince(t, answersReader, change.Next)
	if !settled.Next.Unsettled.IsZero() {
		t.Fatalf("a minute after the publish the next position %+v names something unsettled", settled.Next)
	}
	idle := f.changesSince(t, answersReader, settled.Next)
	if len(idle.Changed) != 0 || len(idle.Removed) != 0 || idle.Next != settled.Next {
		t.Fatalf("the after read from the settled position is %+v, want no changes and position %+v", idle, settled.Next)
	}
}

// TestAnOwnerQuestionOfSightGivesBackIdsAlone: both statements run as the tables' owner, so each answers one boolean about
// the session that it was asked about.
func TestAnOwnerQuestionOfSightGivesBackIdsAlone(t *testing.T) {
	t.Parallel()
	f := privateProjectFixture(t)
	f.hiddenSessionFile()
	f.send()
	for name, statement := range map[string]string{"outOfSightQuery": outOfSightQuery, "unfoundQuery": unfoundQuery} {
		rows, err := f.database.Pool.Query(t.Context(), statement, hiddenSession, access.VisibilityArgument(privateProjectNonmember))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := [][]any{{true}}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s answers the rows %v, want %v alone", name, got, want)
		}
	}
}

// TestARequestReadsAnswersWhereASessionsPlaceIsClosedToIt reads as a request, which may not read where a session worked. The
// list and the cursor ask about the place of a file's session inside their one statement, and the two judgements as the owner.
func TestARequestReadsAnswersWhereASessionsPlaceIsClosedToIt(t *testing.T) {
	t.Parallel()
	f := privateProjectFixture(t)
	f.writeEvent(recipientsEvent{owner: f.hiddenSessionFile(), eventType: "comment.created", actor: alice,
		payload: map[string]any{"id": uuid.NewString()}, at: f.now.Add(-10 * time.Minute)})
	f.exec(`insert into session_projects_filled default values`)
	f.send()
	newest, floor := f.newest(t), f.now.Add(-7*24*time.Hour)
	requests := storetest.Request(t, f.database)
	for _, reader := range []struct {
		viewer model.Viewer
		hidden bool
	}{{privateProjectMember, false}, {privateProjectNonmember, true}} {
		person := reader.viewer.Person
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Sees: reader.viewer.Sees, Open: reader.viewer.Open})
		for name, judge := range map[string]func(context.Context, store.Queryer, model.Viewer, string) (bool, error){
			"OutOfSight": OutOfSight, "Unfound": Unfound,
		} {
			if hidden, err := judge(ctx, requests.Pool, reader.viewer, hiddenSession); err != nil || hidden != reader.hidden {
				t.Errorf("%s of the session for %s = %t (error %v), want %t", name, person, hidden, err, reader.hidden)
			}
		}
		if _, err := List(ctx, requests.Pool, reader.viewer, hiddenSession, floor, false, false); err != nil {
			t.Errorf("list the session's answers for %s: %v", person, err)
		}
		if _, err := PositionAt(ctx, requests.Pool, reader.viewer, newest, floor); err != nil {
			t.Errorf("read %s's position: %v", person, err)
		}
	}
}
