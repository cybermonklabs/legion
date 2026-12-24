package sessionanswers

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (f *answersFixture) positionFor(t *testing.T, viewer model.Viewer) Position {
	t.Helper()
	position, err := PositionAt(t.Context(), f.database.Pool, viewer, f.newest(t), answersReader, f.now.Add(-7*24*time.Hour))
	if err != nil {
		t.Fatalf("read %s's position: %v", viewer.Person, err)
	}
	return position
}

// A cursor tells its reader nothing of a pending intent whose post the reader may not read
// (positionQuery): after a pending intent to the session of a comment, and of a message, on a
// private project's issue, a reader who does not see the project gets the cursor it got before
// the intent, and a reader who sees the project gets the intent's created_at as the cursor's
// Unsettled.
func TestACursorCarriesNoPendingIntentWhosePostItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			f := privateProjectFixture(t)
			f.send()
			before := f.positionFor(t, privateProjectNonmember)
			at := f.now.Add(-10 * time.Minute)
			var post, reason string
			if kind == model.IntentPostComment {
				post, reason = f.comment(fixtureComment{issue: "AN-1", author: alice, body: "A private mention.", at: at}).ID, model.IntentReasonMention
			} else {
				target := "session:" + answersReader
				post, reason = f.message(fixtureMessage{issue: "AN-1", author: alice, body: "A private message.", target: &target, at: at}).ID, model.IntentReasonDirect
			}
			f.intent(kind, post, "session:"+answersReader, answersReader, reason, "steer", model.IntentPending, at, nil)
			f.send()
			if got := f.positionFor(t, privateProjectNonmember); got.Cursor() != before.Cursor() {
				t.Errorf("a reader who does not see the project gets cursor %s after the pending %s intent, want %s, the one before it", got.Cursor(), kind, before.Cursor())
			}
			if got := f.positionFor(t, privateProjectMember); !got.Unsettled.Equal(at) {
				t.Errorf("a reader who sees the project gets Unsettled %v, want the pending %s intent's created_at %v", got.Unsettled, kind, at)
			}
		})
	}
}

// A cursor tells its reader nothing of a person's event it may not read (positionQuery's event
// arms, readableEvent): after a private project's comment.created event that the outbox has not
// published, one published past the catch-up cursor, and one published with no catch-up cursor,
// a reader who does not see the project gets the event in the cursor's first two numbers alone,
// and a reader who sees it gets the event's created_at as the cursor's Unsettled too.
func TestACursorCarriesNoTimeOfAnEventItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"unpublished", "published past the catch-up cursor", "published with no catch-up cursor"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			f := privateProjectFixture(t)
			at := f.now.Add(-10 * time.Minute)
			var publishedAt *time.Time
			if arm != "unpublished" {
				publishedAt = new(at.Add(time.Second))
			}
			if arm == "published past the catch-up cursor" {
				f.exec(`insert into event_recipients_catch_up (published_at, event_id) values ($1, 0)`, at.Add(-time.Hour))
			}
			f.writeEvent(recipientsEvent{owner: issueOwner("AN-1"), eventType: "comment.created", actor: alice,
				payload: map[string]any{"id": uuid.NewString()}, at: at, publishedAt: publishedAt})
			f.send()
			outside, inside := f.positionFor(t, privateProjectNonmember), f.positionFor(t, privateProjectMember)
			if outside.ID == 0 || outside.ID != inside.ID || !outside.CreatedAt.Equal(inside.CreatedAt) {
				t.Fatalf("the readers' positions name events %d at %v and %d at %v, want the one event both", outside.ID, outside.CreatedAt, inside.ID, inside.CreatedAt)
			}
			if !outside.Unsettled.IsZero() {
				t.Errorf("a reader who does not see the project gets cursor %s, want no Unsettled from the private event", outside.Cursor())
			}
			if !inside.Unsettled.Equal(at) {
				t.Errorf("a reader who sees the project gets Unsettled %v, want the event's created_at %v", inside.Unsettled, at)
			}
		})
	}
}
