package outbox

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type slowNamedRoleHolders struct{}

func (slowNamedRoleHolders) Holder(context.Context, string) (envoy.RoleHolder, error) {
	time.Sleep(time.Second)
	return envoy.RoleHolder{SessionID: roleHolder}, nil
}

func TestSimpleSessionCopiesReadSixteenClaimsAtOnce(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		deps := withHeldRoles(Deps{})
		deps.RoleHolders, deps.Sessions = slowNamedRoleHolders{}, silentHolderSessions{}
		reader := newOwedReader(deps, nil)
		events := make([]*batchEvent, 40)
		for index := range events {
			role := fmt.Sprintf("reader-%d", index)
			events[index] = &batchEvent{
				item:           contracts.Envelope{SourceSession: "ses_writer"},
				destinationsOf: []destination{{role: role, subject: contracts.RoleTopicPrefix + role}},
			}
		}
		for _, want := range []time.Duration{3 * time.Second, 0} {
			began := time.Now()
			reader.holders.resolveCopies(t.Context(), reader.deps, events)
			if took := time.Since(began); took != want {
				t.Fatalf("read 40 simple session routes in %s, want %s", took, want)
			}
		}
	})
}

func TestAMentionCopyStillNeedsTheOtherHoldersSession(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("role:reviewer"))
	author := backlogAlice
	comment := seedThreadComment(t, database, "T-1", "", author, nil)
	event := appendCommentEvent(t, database, events.NewBroker().RecordRecipients(), "comment.created", author, model.Comment{ID: comment}, roleHolder)
	if !event.Notify {
		t.Fatal("control: the comment does not notify its route")
	}
	var routed bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (
		select 1 from event_recipients where event_id = $1 and addressee_kind = 'role' and addressee = 'reviewer'
	)`, event.ID).Scan(&routed); err != nil {
		t.Fatal(err)
	}
	if !routed {
		t.Fatal("control: the comment has no recorded reviewer role recipient")
	}
	seedMentionDelivery(t, database, comment, roleHolder, model.DeliveryStatePending)
	seedIntents(t, database, event, comment)
	deps := withHeldRoles(Deps{Store: database})
	silent := &observedSilentHolderSessions{}
	deps.Sessions = silent
	read, registry := servedBacklog(250 * time.Millisecond)
	read.readAt(t.Context(), deps, read.clock.Now())
	if !silent.called.Load() {
		t.Fatal("control: the read ended without asking for the holder's session")
	}
	requireBacklogSample(t, registry, "with the mention holder's session silent", false, 1)
	deps = withHeldRoles(Deps{Store: database})
	requireUnsent(t, deps, "with the mention holder answered", map[string]int64{sendOwnerTopic: 1, sendIntent: 1})
}

type observedSilentHolderSessions struct {
	silentHolderSessions
	called atomic.Bool
}

func (s *observedSilentHolderSessions) Session(ctx context.Context, id string) (envoy.Session, error) {
	s.called.Store(true)
	return s.silentHolderSessions.Session(ctx, id)
}
