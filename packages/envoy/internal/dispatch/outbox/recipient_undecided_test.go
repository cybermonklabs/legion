package outbox

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A copy that nobody can judge yet goes to the listener, which judges it again and keeps it: on the session's own subject, or
// on the role's kept lane, and to no holder. Its event is published, so it holds back no later one. Control: return the error
// from recipientDestination, and the event backs off with nothing sent.
func TestAnUndecidedCopyGoesToTheListenerToWait(t *testing.T) {
	t.Parallel()
	const role, recipient = "undecided-reviewer", "undecided-recipient"
	for _, row := range []struct {
		route     string
		own, kept int
	}{
		{route: "session:" + recipient, own: 1},
		{route: "role:" + role, kept: 1},
	} {
		t.Run(row.route, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRig(t)
			durable := newRecipientConsumer(t, rig, recipient)
			seedIssue(t, rig.database, "T-1", &row.route)
			for _, statement := range []string{
				`update projects set visibility = 'private' where key = 'TT'`,
				`insert into people(email, member_kind) values ('recipient@example.com', 'full')`,
				`insert into project_access(project_key, principal_kind, principal, added_by) values ('TT','person','recipient@example.com','{"kind":"user","id":"alice"}')`,
			} {
				if _, err := rig.database.Pool.Exec(t.Context(), statement); err != nil {
					t.Fatal(err)
				}
			}
			rig.claim(t, role, recipient, recipientRegistration("recipient@example.com", "registration", "TT"))
			author := model.Actor{Kind: "user", ID: "alice"}
			comment := seedComment(t, rig.database, "T-1", author, "Undecided delivery", nil)
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"),
				Type:     "comment.created",
				Actor:    author,
				Payload:  model.CommentEventPayload{Comment: model.Comment{ID: comment, IssueKey: new("T-1"), Body: "Undecided delivery"}},
			})
			deps := rig.deps()
			deps.RecipientCredential = rigRecipientCredential(rig)
			box := holding(t, deps)
			var judged atomic.Int64
			box.deps.RecipientMayReadStored = func(context.Context, store.Queryer, model.Actor, string, string, string) (bool, error) {
				judged.Add(1)
				return false, fmt.Errorf("judge the row: %w", bus.ErrItemUndecided)
			}
			box.scan(t.Context(), unfenced{})
			if judged.Load() == 0 {
				t.Fatal("no copy was judged, so this run shows nothing about an undecided one")
			}
			if publishedAt(t, rig.database, event.ID) == nil {
				t.Fatalf("event %d waits for its undecided copy, want it published", event.ID)
			}
			durable.take(t, row.own)
			if kept := keptCopies(t, rig.client, role); len(kept) != row.kept {
				t.Fatalf("the role's kept lane holds %+v, want %d copies", kept, row.kept)
			}
		})
	}
}
