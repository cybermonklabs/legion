package outbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

type slowNamedBacklogClaims struct{}

func (slowNamedBacklogClaims) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	time.Sleep(time.Second)
	return roleresolution.RoleClaim{HolderSessionID: roleHolder}, nil
}

func TestSimpleSessionCopiesReadSixteenClaimsAtOnce(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		deps := withHeldRoles(Deps{})
		deps.RoleClaims, deps.Sessions = slowNamedBacklogClaims{}, silentHolderSessions{}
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

func (s *observedSilentHolderSessions) Holder(ctx context.Context, id string) (roleresolution.SessionEntry, error) {
	s.called.Store(true)
	return s.silentHolderSessions.Holder(ctx, id)
}

func TestTheBacklogCountsACopyWaitingOnARefusedRoleMention(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("session:s1"))
	role := strings.Repeat("a", 4001)
	target := "role:" + role
	comment := seedThreadComment(t, database, "T-1", "", backlogAlice, nil)
	event := appendCommentEvent(t, database, events.NewBroker().RecordRecipients(), "comment.created", backlogAlice, model.Comment{
		ID: comment, Mentions: []model.Mention{{Target: target, Delivery: "steer"}},
	})
	seedDelivery(t, database, comment, target, "", model.DeliveryStatePending)
	seedIntents(t, database, event, comment)
	var stored bool
	if err := database.Pool.QueryRow(t.Context(), `select
		exists (select 1 from event_recipients where event_id = $1 and addressee_kind = 'session' and addressee = 's1')
		and exists (select 1 from comment_deliveries where comment_id = $2 and target = $3 and state = 'pending' and session_id is null)
		and exists (select 1 from delivery_intents where event_id = $1 and post_id = $2 and target = $3 and state = 'pending')
	`, event.ID, comment, target).Scan(&stored); err != nil {
		t.Fatalf("control: read the stored long-role mention fixture: %v", err)
	}
	if !event.Notify || !stored {
		t.Fatal("control: the notifying comment, session copy or pending unpinned role mention was not stored")
	}
	_, buckets := farHolders(t, 0, map[string]string{"reviewer": roleHolder})
	if _, err := buckets.RoleClaim(t.Context(), role); !errors.Is(err, envoybustest.ErrRefused) {
		t.Fatalf("control: the actual role bucket returned %v, want refusal for the stored role mention", err)
	}
	deps := Deps{Store: database, RoleClaims: buckets, Sessions: buckets}
	read, registry := servedBacklog(ampleBudget)
	read.readAt(t.Context(), deps, read.clock.Now())
	requireBacklogSample(t, registry, "with a refused pending role mention", true, 0)
	requireUnsent(t, deps, "with a refused pending role mention", map[string]int64{
		sendOwnerTopic: 1, sendSession: 1, sendIntent: 1,
	})
	requireOldestOwed(t, deps, "with a refused pending role mention", &Owed{
		EventID: event.ID, Owner: "T-1", Since: event.CreatedAt,
		Destinations: []OwedDestination{
			{Kind: sendOwnerTopic, Key: model.OwedTopicFamily},
			{Kind: sendSession, Key: contracts.LegacyAgentSubject("s1")},
			{Kind: sendIntent, Key: contracts.RoleTopicPrefix + role},
		},
	})
	deps.RoleClaims = unreadableRoleClaims{}
	read.readAt(t.Context(), deps, read.clock.Now())
	requireBacklogSample(t, registry, "with an ordinary failed pending-role read", false, 1)
	if got, err := OldestOwed(t.Context(), deps); err == nil || got != nil {
		t.Fatalf("ordinary failed pending-role read returned %+v, %v; want no oldest item and an error", got, err)
	}
}
