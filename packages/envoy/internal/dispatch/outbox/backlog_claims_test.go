package outbox

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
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
	author := model.Actor{Kind: "session", ID: "ses_writer"}
	comment := seedThreadComment(t, database, "T-1", "", author, nil)
	event := appendCommentEvent(t, database, events.NewBroker(), "comment.created", author, model.Comment{ID: comment}, roleHolder)
	seedMentionDelivery(t, database, comment, roleHolder, model.DeliveryStatePending)
	seedIntents(t, database, event, comment)
	deps := withHeldRoles(Deps{Store: database})
	deps.Sessions = silentHolderSessions{}
	read, registry := servedBacklog(250 * time.Millisecond)
	read.readAt(t.Context(), deps, read.clock.Now())
	requireBacklogSample(t, registry, "with the mention holder's session silent", false, 1)
	deps = withHeldRoles(Deps{Store: database})
	requireUnsent(t, deps, "with the mention holder answered", map[string]int64{sendOwnerTopic: 1, sendIntent: 1})
}
