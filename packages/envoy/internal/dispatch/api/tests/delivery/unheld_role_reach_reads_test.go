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
// never recorded, and the stored failure says only what the writer was told, which Dispatch's own
// refusals of a Legion role and a role's own no-holder answer share word for word. Each check is
// therefore asked again as such an attempt resumes: carol's resumed attempt for the reviewer of
// PRIV-1, which she does not see, carries the writer rule's refusal with the mark that holds it back
// from every send, and so does bob's for the reviewer of TEST-999999, an issue Dispatch does not
// hold, so no Legion role Dispatch holds. Bob's, resumed from the same stored row as carol's,
// carries the stored failure unmarked, so an attempt for a role nobody holds still reaches the role
// service.
func TestAResumedAttemptForARoleAsksTheWriterRuleAgain(t *testing.T) {
	t.Parallel()
	listener := apitest.NewQueueingListener(t, apitest.PrivateAndPublicHolders())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
	apitest.SeedRestrictedCarol(t, handler, database, deps)
	served := testserver.DirectServer(deps)
	for _, row := range []struct {
		writer, role string
		held         bool
	}{
		{writer: "bob", role: privateReachRole},
		{writer: apitest.RestrictedCarol, role: privateReachRole, held: true},
		{writer: "bob", role: "legion-test-test-999999-reviewer", held: true},
	} {
		t.Run(row.writer+" to "+row.role, func(t *testing.T) {
			stored := listenerwire.NoRoleHolderError(row.role)
			target := conversations.ResolvedMention{Target: "role:" + row.role, Delivery: "aside"}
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

// A token that is no Legion role Dispatch holds keeps the listener's no-holder answer on every way a post can go, whatever the
// listener's no-holder answer says of the role's project: Dispatch checks the token before the listener's role publish or the role
// service takes the post (unheldRoleTarget), fails the post at once with the no-holder text, and marks the failure, so no path sends
// it. Bob, who sees TEST, writes a message to, and mentions in a comment, the reviewer of TEST-999999, an issue Dispatch does not
// hold: through the listener's way and through the role service, with the listener's no-holder answer saying that the role's project
// answers and not saying so, and through the role service with no listener. Each post fails with the no-holder text and keeps
// nothing: the listener takes no publish for the role, and the role service no request. The control, sent first through the same
// server: bob's message to, and mention of, the reviewer of TEST-1, a role Dispatch holds, are each kept for the role, by the
// listener's role publish or by the role service.
func TestARoleDispatchDoesNotHoldReachesNeitherWayASendGoes(t *testing.T) {
	t.Parallel()
	const unheldRole = "legion-test-test-999999-reviewer"
	refused := listenerwire.NoRoleHolderError(unheldRole)
	for _, row := range []struct {
		name                           string
		atService, answers, noListener bool
	}{
		{name: "the listener's way, whose no-holder answer does not say that the project answers"},
		{name: "the listener's way, whose no-holder answer says that the project answers", answers: true},
		{name: "the role service, where the listener's no-holder answer does not say that the project answers", atService: true},
		{name: "the role service, where the listener's no-holder answer says that the project answers", atService: true, answers: true},
		{name: "the role service, with no listener", atService: true, noListener: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewStoppedAgentListener(t)
			listener.NotAnswering.Store(!row.answers)
			sender := &toldRoleSender{}
			options := testserver.TestServerOptions{EnvoyURL: listener.URL}
			if row.noListener {
				options.EnvoyURL = ""
			}
			if row.atService {
				options.RoleSender, options.RolesAtService = sender, true
			}
			handler, database, deps := testserver.NewTestServer(t, options)
			apitest.SeedRestrictedCarol(t, handler, database, deps)
			stored := rolesend.Answer{Outcome: rolesend.Stored}
			sender.tell(stored, stored, stored, stored)
			kept := func() int {
				if row.atService {
					return len(sender.requests())
				}
				return len(apitest.RolePublishes(t, listener, apitest.UnstartedRole))
			}

			_, message := testserver.MessageRole(t, handler, database, "TEST-1", apitest.UnstartedRole, "bob")
			_, mention := testserver.MentionRole(t, handler, database, "TEST-1", apitest.UnstartedRole, "bob")
			if message.State != model.DeliveryStateQueued || mention.State != model.DeliveryStateQueued || kept() != 2 {
				t.Fatalf("control: bob's message to and mention of role:%s are %s (error %q) and %s (error %q), with %d posts kept, want both queued by two keeps",
					apitest.UnstartedRole, message.State, core.DerefForTest(message.Error), mention.State, core.DerefForTest(mention.Error), kept())
			}

			_, message = testserver.MessageRole(t, handler, database, "TEST-1", unheldRole, "bob")
			_, mention = testserver.MentionRole(t, handler, database, "TEST-1", unheldRole, "bob")
			for _, attempt := range []struct {
				what, state       string
				failure, envelope *string
			}{
				{"message", message.State, message.Error, message.EnvelopeID},
				{"mention", mention.State, mention.Error, mention.EnvelopeID},
			} {
				if attempt.state != model.DeliveryStateFailed || core.DerefForTest(attempt.failure) != refused || attempt.envelope != nil {
					t.Errorf("bob's %s of role:%s is %s (error %q, envelope %q), want it failed %q with nothing kept",
						attempt.what, unheldRole, attempt.state, core.DerefForTest(attempt.failure), core.DerefForTest(attempt.envelope), refused)
				}
			}
			if published := apitest.RolePublishes(t, listener, unheldRole); len(published) != 0 || kept() != 2 {
				t.Errorf("the listener took the publishes %v for role:%s, and %d posts were kept in all, want none and the control's two",
					published, unheldRole, kept())
			}
		})
	}
}

// A project controller's role (legion-<project>-controller) of a project that Dispatch holds and whose settings name no Legion
// daemon is kept for the role on every way a post can go, as every controller's role is: such a project gets no project-part check
// (the spec's R3), so the token's project is the one whose key it spells (legion.ControllerProject). That project is still the one
// the writer rule judges. Bob, a full member who owns the private PRIV, writes a message to, and mentions in a comment on TEST-1,
// the controllers of TEST and of PRIV, neither of which names a daemon, through the listener's way, through the role service, and
// through the role service with no listener: each post is queued by one keep for its role. Controls, on the same server: carol,
// restricted and listed on TEST alone, does the same for the controller of PRIV, which she does not see, and bob for the
// controller of ACME, a project Dispatch does not hold; each of their posts fails with the no-holder text and nothing is kept.
func TestAControllerOfAProjectThatNamesNoDaemonIsKeptEitherWayASendGoes(t *testing.T) {
	t.Parallel()
	const ofTest, ofPrivate, ofNone = "legion-test-controller", "legion-priv-controller", "legion-acme-controller"
	for _, row := range []struct {
		name                  string
		atService, noListener bool
	}{
		{name: "the listener's way"},
		{name: "the role service", atService: true},
		{name: "the role service, with no listener", atService: true, noListener: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewStoppedAgentListener(t)
			listener.NotAnswering.Store(true)
			sender := &toldRoleSender{}
			options := testserver.TestServerOptions{EnvoyURL: listener.URL}
			if row.noListener {
				options.EnvoyURL = ""
			}
			if row.atService {
				options.RoleSender, options.RolesAtService = sender, true
			}
			handler, database, deps := testserver.NewTestServer(t, options)
			apitest.SeedRestrictedCarol(t, handler, database, deps)
			stored := rolesend.Answer{Outcome: rolesend.Stored}
			sender.tell(stored, stored, stored, stored)
			kept := func(role string) int {
				if !row.atService {
					return len(apitest.RolePublishes(t, listener, role))
				}
				count := 0
				for _, request := range sender.requests() {
					if request.Role == role {
						count++
					}
				}
				return count
			}
			for _, send := range []struct {
				name, role, writer string
				keeps              bool
			}{
				{"bob's posts to the controller of TEST", ofTest, "bob", true},
				{"bob's posts to the controller of PRIV, which he owns", ofPrivate, "bob", true},
				{"control: carol's posts to the controller of PRIV, which she does not see", ofPrivate, apitest.RestrictedCarol, false},
				{"control: bob's posts to the controller of ACME, a project Dispatch does not hold", ofNone, "bob", false},
			} {
				before := kept(send.role)
				_, message := testserver.MessageRole(t, handler, database, "TEST-1", send.role, send.writer)
				_, mention := testserver.MentionRole(t, handler, database, "TEST-1", send.role, send.writer)
				took := kept(send.role) - before
				refused := listenerwire.NoRoleHolderError(send.role)
				for _, attempt := range []struct {
					what, state       string
					failure, envelope *string
				}{
					{"message", message.State, message.Error, message.EnvelopeID},
					{"mention", mention.State, mention.Error, mention.EnvelopeID},
				} {
					switch {
					case send.keeps && (attempt.state != model.DeliveryStateQueued || attempt.envelope == nil):
						t.Errorf("%s: the %s of role:%s is %s (error %q), want it queued under its kept copy's envelope",
							send.name, attempt.what, send.role, attempt.state, core.DerefForTest(attempt.failure))
					case !send.keeps && (attempt.state != model.DeliveryStateFailed || core.DerefForTest(attempt.failure) != refused || attempt.envelope != nil):
						t.Errorf("%s: the %s of role:%s is %s (error %q, envelope %q), want it failed %q with nothing kept",
							send.name, attempt.what, send.role, attempt.state, core.DerefForTest(attempt.failure), core.DerefForTest(attempt.envelope), refused)
					}
				}
				if want := map[bool]int{true: 2, false: 0}[send.keeps]; took != want {
					t.Errorf("%s: %d posts were kept for role:%s, want %d", send.name, took, send.role, want)
				}
			}
		})
	}
}
