//go:build testhooks

package delivery_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

const privateReachRole = "legion-priv-priv-1-reviewer"

// A read that the writer rule of a Legion role needs may fail, and a failed read is not a refusal:
// the writer may well reach the role, and nothing was learnt. Dispatch tells the two apart. Carol,
// restricted and listed on the public TEST alone, writes to the reviewer of PRIV-1, which she does
// not see: that is the refusal, and it stands for good, so the attempt fails with the listener's
// no-holder text and no later pass asks again. The same send, made by a server whose store answers
// nothing, fails with the store text instead, which a later pass does retry
// (retryableDeliveryFailure), and in neither case does the post go to the role service.
//
// The refusal row is the control: it runs first, through the same call, and shows the reading can
// come out the other way.
func TestAReadTheRoleReachNeedsThatFailsIsRetriedAndNeverRefuses(t *testing.T) {
	t.Parallel()
	listener := apitest.NewQueueingListener(t, apitest.PrivateAndPublicHolders())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
	apitest.SeedRestrictedCarol(t, handler, database, deps)

	unread := storetest.Open(t)
	unread.Pool.Close()
	brokenDeps := deps
	brokenDeps.Store = unread
	brokenDeps.RoleSender, brokenDeps.RolesAtService = &toldRoleSender{}, true
	broken := testserver.DirectServer(brokenDeps)
	asking := deps
	asking.RoleSender, asking.RolesAtService = &toldRoleSender{}, true
	reading := testserver.DirectServer(asking)

	writer := *conversations.NewPostWriterForTest(conversations.PostWriterFieldsForTest{Author: model.Actor{Kind: "user", ID: apitest.RestrictedCarol}})
	route := model.Route{Kind: "role", ID: privateReachRole}
	refused := listenerwire.NoRoleHolderError(privateReachRole)
	for _, row := range []struct {
		name    string
		served  *api.ServerForTest
		want    string
		retried bool
	}{
		{name: "the writer does not see the role's project", served: reading, want: refused},
		{name: "the store answers nothing", served: broken, want: conversations.StoreReadPrefixForTest, retried: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := api.ServerResolveDeliveryTargetForTest(row.served, t.Context(), writer, route, "aside")
			held := conversations.ResolvedMentionForTest("role:"+privateReachRole, "aside", target)
			switch {
			case row.retried && !strings.HasPrefix(held.ResolveError, row.want):
				t.Fatalf("the attempt failed %q, want it to begin %q", held.ResolveError, row.want)
			case !row.retried && held.ResolveError != row.want:
				t.Fatalf("the attempt failed %q, want %q", held.ResolveError, row.want)
			}
			if !conversations.ResolvedMentionReachHeldForTest(&held) || held.SessionID != nil {
				t.Errorf("the attempt is for session %q and holds the reach mark %v, want no session and the mark",
					core.DerefForTest(held.SessionID), conversations.ResolvedMentionReachHeldForTest(&held))
			}
			if retried := conversations.RetryableDeliveryFailureForTest(held.ResolveError); retried != row.retried {
				t.Errorf("a later pass retries %q: %v, want %v", held.ResolveError, retried, row.retried)
			}
			audience := conversations.NewResolvedDeliveryForTest(conversations.ResolvedDeliveryFieldsForTest{
				Target: held, Route: "role:" + privateReachRole, ThroughRoleService: true,
				Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: "m-reach"},
			})
			*conversations.ResolvedDeliveryProjectForTest(audience) = apitest.PrivateTestProject
			prepared, outcome := api.ServerPrepareDeliveryAudienceForTest(row.served, t.Context(), *audience)
			if conversations.SendOutcomeFailureForTest(&outcome) != held.ResolveError || conversations.PreparedDeliveryThroughRoleServiceForTest(&prepared) {
				t.Errorf("the send of the post is %+v (through the role service: %v), want it held at %q",
					outcome, conversations.PreparedDeliveryThroughRoleServiceForTest(&prepared), held.ResolveError)
			}
		})
	}
}

// An answer names each role its text names that its answerer may reach, and a read that fails
// takes no name off it: dropping a party because one read did not answer would lose the notice for
// good, where keeping it leaves the send to the rule every message is held to. Carol answers an ask
// of TEST-1 naming the reviewers of TEST-1 and of PRIV-1. Read by a server whose store answers,
// the answer names the role of TEST alone, which is the control: the PRIV role is dropped there and
// the reading can come out either way. Read by a server whose store answers nothing, it names both.
func TestAnAnswerKeepsEveryPartyItNamesWhenAReachReadFails(t *testing.T) {
	t.Parallel()
	listener := apitest.NewQueueingListener(t, apitest.PrivateAndPublicHolders())
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
	apitest.SeedRestrictedCarol(t, handler, database, deps)
	unread := storetest.Open(t)
	unread.Pool.Close()
	brokenDeps := deps
	brokenDeps.Store = unread

	named := []string{"role:legion-test-test-1-reviewer", "role:" + privateReachRole}
	carol := model.Actor{Kind: "user", ID: apitest.RestrictedCarol}
	ask := apitest.CreateChangeableAsk(t, handler, "TEST-1")
	reading := api.ServerAnswerPartiesReachedForTest(testserver.DirectServer(deps), t.Context(), carol, ask.ID, slices.Clone(named))
	if want := named[:1]; !slices.Equal(reading, want) {
		t.Fatalf("a store that answers leaves the parties %v, want %v: the role of the project carol sees", reading, want)
	}
	broken := api.ServerAnswerPartiesReachedForTest(testserver.DirectServer(brokenDeps), t.Context(), carol, ask.ID, slices.Clone(named))
	if !slices.Equal(broken, named) {
		t.Fatalf("a store that answers nothing leaves the parties %v, want every one of %v", broken, named)
	}
}

// A comment attempt resumes from its stored row where its resolution was written and its send was
// never recorded, and the stored failure says only what the writer was told, which the writer rule's
// refusal and a role's own no-holder answer share word for word. The rule is therefore asked again
// as such an attempt resumes: carol's resumed attempt carries the refusal with the mark that holds
// it back from every send, where bob's, resumed from the same stored row, carries the stored
// failure unmarked, so an attempt for a role nobody holds still reaches the role service.
func TestAResumedAttemptForARoleAsksTheWriterRuleAgain(t *testing.T) {
	t.Parallel()
	listener := apitest.NewQueueingListener(t, apitest.PrivateAndPublicHolders())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
	apitest.SeedRestrictedCarol(t, handler, database, deps)
	served := testserver.DirectServer(deps)
	stored := listenerwire.NoRoleHolderError(privateReachRole)
	target := conversations.ResolvedMention{Target: "role:" + privateReachRole, Delivery: "aside"}
	for _, row := range []struct {
		writer string
		held   bool
	}{
		{writer: "bob"},
		{writer: apitest.RestrictedCarol, held: true},
	} {
		t.Run(row.writer, func(t *testing.T) {
			pending := &model.CommentDelivery{Delivery: "aside", ResolveError: &stored}
			resumed, failure := api.ServerMentionResolutionForForTest(served, t.Context(),
				*conversations.NewPostWriterForTest(conversations.PostWriterFieldsForTest{Author: model.Actor{Kind: "user", ID: row.writer}}), target, pending)
			if core.DerefForTest(failure) != stored || resumed.ResolveError != stored || resumed.SessionID != nil {
				t.Fatalf("the resumed attempt of %s is %q (failure %q, session %q), want the stored %q with no session",
					row.writer, resumed.ResolveError, core.DerefForTest(failure), core.DerefForTest(resumed.SessionID), stored)
			}
			if conversations.ResolvedMentionReachHeldForTest(&resumed) != row.held {
				t.Errorf("the resumed attempt of %s holds the reach mark %v, want %v", row.writer, conversations.ResolvedMentionReachHeldForTest(&resumed), row.held)
			}
		})
	}
}

// The role service keeps what is for a role nobody holds, so a post whose target did not resolve
// still goes to it - but not one the writer rule refused, which reaches nobody of that role. Carol
// writes to the reviewer of PRIV-1, which she does not see, and both her message and her comment's
// mention fail with the no-holder text and reach the role service not at all. The control, sent
// first: bob, who owns PRIV, writes to the same role through the same server, and the role service
// takes his message and his mention and keeps each.
func TestAPostTheWriterRuleRefusesDoesNotReachTheRoleService(t *testing.T) {
	t.Parallel()
	listener := apitest.NewStoppedAgentListener(t)
	listener.NotAnswering.Store(true)
	sender := &toldRoleSender{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, RoleSender: sender, RolesAtService: true})
	apitest.SeedRestrictedCarol(t, handler, database, deps)
	refused := listenerwire.NoRoleHolderError(privateReachRole)
	sender.tell(rolesend.Answer{Outcome: rolesend.Stored}, rolesend.Answer{Outcome: rolesend.Stored})

	_, bobs := testserver.MessageRole(t, handler, database, "TEST-1", privateReachRole, "bob")
	if bobs.State != model.DeliveryStateQueued || core.DerefForTest(bobs.Error) != "" || len(sender.requests()) != 1 {
		t.Fatalf("bob's message to role:%s is %s (error %q) and the role service was asked %d times, want it queued by one ask",
			privateReachRole, bobs.State, core.DerefForTest(bobs.Error), len(sender.requests()))
	}
	_, bobsMention := testserver.MentionRole(t, handler, database, "TEST-1", privateReachRole, "bob")
	if bobsMention.State != model.DeliveryStateQueued || core.DerefForTest(bobsMention.Error) != "" || len(sender.requests()) != 2 {
		t.Fatalf("bob's mention of role:%s is %s (error %q) and the role service was asked %d times in all, want it queued by a second ask",
			privateReachRole, bobsMention.State, core.DerefForTest(bobsMention.Error), len(sender.requests()))
	}

	_, message := testserver.MessageRole(t, handler, database, "TEST-1", privateReachRole, apitest.RestrictedCarol)
	if message.State != model.DeliveryStateFailed || core.DerefForTest(message.Error) != refused || message.EnvelopeID != nil {
		t.Errorf("carol's message to role:%s is %s (error %q, envelope %q), want it failed %q with nothing kept",
			privateReachRole, message.State, core.DerefForTest(message.Error), core.DerefForTest(message.EnvelopeID), refused)
	}
	_, mention := testserver.MentionRole(t, handler, database, "TEST-1", privateReachRole, apitest.RestrictedCarol)
	if mention.State != model.DeliveryStateFailed || core.DerefForTest(mention.Error) != refused || mention.EnvelopeID != nil {
		t.Errorf("carol's mention of role:%s is %s (error %q, envelope %q), want it failed %q with nothing kept",
			privateReachRole, mention.State, core.DerefForTest(mention.Error), core.DerefForTest(mention.EnvelopeID), refused)
	}
	if asked := sender.requests(); len(asked) != 2 {
		t.Errorf("the role service was asked %+v, want bob's two asks and none of carol's", asked)
	}
}

// A server with a role service and no listener still holds a post the writer rule refuses: the rule
// is read before Dispatch finds it has no listener to ask, so the refusal carries its mark, where
// the missing listener's own failure does not. The control, sent first: bob, who owns PRIV, writes
// to the reviewer of PRIV-1, and the role service takes his message and his mention and keeps each.
// Carol's message and mention fail with the no-holder text and reach the role service not at all.
func TestAPostTheWriterRuleRefusesDoesNotReachTheRoleServiceWithNoListener(t *testing.T) {
	t.Parallel()
	sender := &toldRoleSender{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{RoleSender: sender, RolesAtService: true})
	apitest.SeedRestrictedCarol(t, handler, database, deps)
	refused := listenerwire.NoRoleHolderError(privateReachRole)
	sender.tell(rolesend.Answer{Outcome: rolesend.Stored}, rolesend.Answer{Outcome: rolesend.Stored})

	_, bobs := testserver.MessageRole(t, handler, database, "TEST-1", privateReachRole, "bob")
	if bobs.State != model.DeliveryStateQueued || core.DerefForTest(bobs.Error) != "" || len(sender.requests()) != 1 {
		t.Fatalf("bob's message to role:%s is %s (error %q) and the role service was asked %d times, want it queued by one ask",
			privateReachRole, bobs.State, core.DerefForTest(bobs.Error), len(sender.requests()))
	}
	_, bobsMention := testserver.MentionRole(t, handler, database, "TEST-1", privateReachRole, "bob")
	if bobsMention.State != model.DeliveryStateQueued || core.DerefForTest(bobsMention.Error) != "" || len(sender.requests()) != 2 {
		t.Fatalf("bob's mention of role:%s is %s (error %q) and the role service was asked %d times in all, want it queued by a second ask",
			privateReachRole, bobsMention.State, core.DerefForTest(bobsMention.Error), len(sender.requests()))
	}

	_, message := testserver.MessageRole(t, handler, database, "TEST-1", privateReachRole, apitest.RestrictedCarol)
	if message.State != model.DeliveryStateFailed || core.DerefForTest(message.Error) != refused || message.EnvelopeID != nil {
		t.Errorf("carol's message to role:%s is %s (error %q, envelope %q), want it failed %q with nothing kept",
			privateReachRole, message.State, core.DerefForTest(message.Error), core.DerefForTest(message.EnvelopeID), refused)
	}
	_, mention := testserver.MentionRole(t, handler, database, "TEST-1", privateReachRole, apitest.RestrictedCarol)
	if mention.State != model.DeliveryStateFailed || core.DerefForTest(mention.Error) != refused || mention.EnvelopeID != nil {
		t.Errorf("carol's mention of role:%s is %s (error %q, envelope %q), want it failed %q with nothing kept",
			privateReachRole, mention.State, core.DerefForTest(mention.Error), core.DerefForTest(mention.EnvelopeID), refused)
	}
	if asked := sender.requests(); len(asked) != 2 {
		t.Errorf("the role service was asked %+v, want bob's two asks and none of carol's", asked)
	}
}
