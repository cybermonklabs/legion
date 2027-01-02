//go:build testhooks

package conversations_test

import (
	"cmp"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	keptForTheRole        = "kept for the role"
	failedAtTheRole       = "failed"
	handedOffAtThePublish = "handed to the newest session at the publish"
)

var connectedOnlyPost = listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: "8f14e45f-ceea-467a-9c1e-000000000001"}

func keptFor(found *conversations.DeliveryTargetForTest) string {
	if redirect := conversations.DeliveryTargetRedirectForTest(found); redirect != nil {
		return conversations.HandoffRedirectKeepForRoleForTest(redirect)
	}
	return ""
}

func legionStateReporting(project, legionProject, issues string) string {
	settings := `{"dispatch_url":"http://dispatch.internal.example"}`
	if legionProject != "" {
		settings = fmt.Sprintf(`{"dispatch_url":"http://dispatch.internal.example","project":%q}`, legionProject)
	}
	return fmt.Sprintf(`{"daemon":{"project":%q,"stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
		"settings":%s,"issues":{%s}}`, project, settings, issues)
}

func legionStateNaming(legionProject string) string {
	return legionStateReporting("TEST", legionProject,
		`"TEST-1":{"key":"TEST-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"working"}}}}`)
}

// TestARoleMentionWithNoHolderIsKeptAndHandedToLegion is the inventory of what a comment's mention
// and a targeted message do with a role no live session holds (unheldRoleTarget). A Legion workflow
// role whose no-holder answer does not say that its project answers - the answer leaves the field
// out, or writes it false - and a project controller's role are kept for the role: Dispatch
// publishes each through the listener's publish route on the role's topic, from dispatch and
// naming the post it delivers, which the listener keeps on the role's kept lane and hands to Legion
// as the role's wake, and records the attempt queued, naming no session, no error and the kept
// copy's envelope, with no resolve error. A role whose no-holder answer says that its project
// answers is published for the role too: the listener hands the publish to the daemon of the
// role's newest stopped agent, naming that agent's session as its recipient, and the attempt
// records that session, sent, with the publish's envelope, and that session's reply to each
// attempt is taken. A role that is no Legion role keeps the listener's no-holder answer.
//
// Who may reach a role is one rule, judged before the listener is asked anything of the role
// (roleReach, writerSeesProject), whether or not the role's no-holder answer would say that its
// project answers: a writer reaches a role of the project of the post it writes, and a role of any
// other project only where it sees that project. A role's project is its issue's, and a
// controller's the project whose daemon reports its token, or where no daemon does, the project
// that names no daemon and whose key its token spells. A role of a private project the post's
// writer does not see gets the no-holder text (listenerwire.NoRoleHolderError), and nothing is read
// of the role or published, even where its no-holder answer would say that its project answers; so
// does that project's controller, whose daemon reports its token. A writer who sees the project is
// kept as any other. A restricted member sees a public project only where the project lists it, so
// carol, listed on PRIV alone, gets the no-holder text for a role of the public TEST from a post on
// PRIV-1. A job's session that records no person sees only the public projects, and still keeps a
// role of the private PRIV from a post on PRIV-1, or on PRIV-1's document, since the write's own
// check let it write there, and gets the no-holder text for that role from a post on the public
// TEST-1. Alice, a full member, writes every other row but where the row names another writer.
//
// A keep is only for a role of Legion's that Dispatch holds (unheldRoleTarget), whatever the role's
// no-holder answer says of its project. In every project, with a daemon or with none, a role of an
// issue Dispatch does not hold and a misspelt role of an issue it holds, whose daemon recorded no
// claim of it, each fail at once with the listener's no-holder answer and publish nothing, as does
// a controller of a project Dispatch does not hold, and as does a role of an issue Dispatch does not
// hold whose no-holder answer says that its project answers; a role the deployment defines is kept
// once the daemon recorded a claim of it on the issue. A token's project
// part is held to one rule, for a workflow role and a controller alike: it is the token the daemon
// of the role's project reports, the token of that daemon's own project setting, which need not be
// its Dispatch project's key. A role and a controller whose token is that daemon's are kept. A
// workflow role whose project part is another fails, and so does every project part, its project's
// key among them, while the daemon has reported no token, since no other spelling stands in for the
// token; a controller's token names no project where the project its key spells has a daemon that
// reports another token, one that starts with the controller's among them. A project that names no
// daemon gets no project-part check, so a workflow role whose project part is not its project's is
// kept there, and so is a controller whose token spells the key of such a project. A connected-only
// send asks for a running session, which no keep gives, so it fails with the listener's no-holder
// answer and publishes nothing.
//
// The stand-in listener (stoppedAgentListener) hands a publish for legion-test-test-1-planner to
// the daemon of that role's newest stopped agent while the role's project answers, and keeps every
// other publish; its no-holder answer says what each row's cause says of the project, and a request
// to any of its Legion routes fails the row, since Dispatch reads none. Each row's Dispatch holds the
// project TEST and its issue TEST-1, and no other but in the rows of a private project and in the
// row of ZED's controller. A private project's rows hold PRIV and its issue PRIV-1 too, PRIV
// private, owned by bob and listing carol, a restricted member, and no other person, with a daemon
// that reports the token priv; the row of ZED's controller holds ZED and its issue ZED-1, with a
// daemon that reports zed-lab. The daemon's state is served by a stand-in daemon and recorded
// through the intake's own whole read (fakeLegionDaemon). No route makes a connected-only send to a
// role, so that row sends the role's resolved target as a connected-only send directly; and the
// rows of a post by a restricted member or by a writer that names no person resolve the role's
// target for that post directly (resolveDeliveryTarget), and judge the answer.
func TestARoleMentionWithNoHolderIsKeptAndHandedToLegion(t *testing.T) {
	t.Parallel()
	const controllerRole = "legion-test-controller"
	const privateRole = "legion-priv-priv-1-reviewer"
	job := model.Actor{Kind: "session", ID: "job-session-of-no-person"}
	carol := model.Actor{Kind: "user", ID: "carol@example.com"}
	type writtenPost struct {
		author     model.Actor
		issue      string
		onDocument bool
	}
	type row struct {
		cause                  string
		role                   string
		answering, writesFalse bool
		connectedOnly          bool
		daemon                 func(t *testing.T, handler http.Handler, database *store.Store)
		private                bool
		writer                 string
		post                   writtenPost
		want                   string
		failure                string
	}
	naming := func(legionProject string) func(*testing.T, http.Handler, *store.Store) {
		return func(t *testing.T, handler http.Handler, database *store.Store) {
			apitest.NewFakeLegionDaemon(t, handler, "TEST").Read(t, database, legionStateNaming(legionProject))
		}
	}
	rows := []row{
		{cause: "a workflow role whose no-holder answer leaves out whether its project answers", role: apitest.UnstartedRole, want: keptForTheRole},
		{cause: "a workflow role whose no-holder answer says that its project does not answer", role: apitest.UnstartedRole, writesFalse: true, want: keptForTheRole},
		{cause: "a workflow role whose no-holder answer says that its project answers", role: apitest.HandedOffRole, answering: true, want: handedOffAtThePublish},
		{cause: "a project controller's role, whose token its project's daemon reports", role: controllerRole, daemon: naming("test"), want: keptForTheRole},
		{cause: "a role that is no Legion role", role: "reviewer", want: failedAtTheRole, failure: "no holder for role reviewer"},
		{
			cause: "a connected-only send to a role whose project does not answer", role: apitest.HandedOffRole, connectedOnly: true,
			want: failedAtTheRole, failure: "no holder for role " + apitest.HandedOffRole,
		},
		{
			cause: "a misspelt role of a held issue of a project with a daemon, with no claim of it recorded",
			role:  "legion-test-test-1-architec", daemon: naming("test"),
			want: failedAtTheRole, failure: "no holder for role legion-test-test-1-architec",
		},
		{
			cause: "a misspelt role of a held issue of a project that names no daemon", role: "legion-test-test-1-architec",
			want: failedAtTheRole, failure: "no holder for role legion-test-test-1-architec",
		},
		{
			cause: "a role of an issue Dispatch does not hold, in a project that names no daemon", role: "legion-test-test-9-reviewer",
			want: failedAtTheRole, failure: "no holder for role legion-test-test-9-reviewer",
		},
		{
			cause: "a role of an issue Dispatch does not hold, in a project with a daemon", role: "legion-test-test-9-reviewer",
			daemon: naming("test"), want: failedAtTheRole, failure: "no holder for role legion-test-test-9-reviewer",
		},
		{
			cause: "a role of an issue Dispatch does not hold, whose no-holder answer says that its project answers",
			role:  "legion-test-test-9-reviewer", answering: true,
			want: failedAtTheRole, failure: "no holder for role legion-test-test-9-reviewer",
		},
		{
			cause: "a controller of a project Dispatch does not hold", role: "legion-acme-controller",
			want: failedAtTheRole, failure: "no holder for role legion-acme-controller",
		},
		{
			cause: "a role the deployment defines, with a claim of it recorded", role: "legion-test-test-1-checker",
			daemon: func(t *testing.T, handler http.Handler, database *store.Store) {
				apitest.NewFakeLegionDaemon(t, handler, "TEST").Read(t, database, legionStateReporting("TEST", "TEST",
					`"TEST-1":{"key":"TEST-1","phase":"step","stepRole":"checker","workers":{"checker":{"claim":{"state":"idle"}}}}`))
			},
			want: keptForTheRole,
		},
		{
			cause: "a role of a private project its writer does not see", role: privateRole, private: true,
			want: failedAtTheRole, failure: "no holder for role " + privateRole,
		},
		{
			cause: "a role of a private project its writer does not see, whose no-holder answer says that its project answers",
			role:  privateRole, private: true, answering: true,
			want: failedAtTheRole, failure: "no holder for role " + privateRole,
		},
		{cause: "a role of a private project its writer sees", role: privateRole, private: true, writer: "bob", want: keptForTheRole},
		{
			cause: "a role of a public project that does not list its writer, a restricted member, from a post on another project",
			role:  apitest.UnstartedRole, private: true, post: writtenPost{author: carol, issue: "PRIV-1"},
			want: failedAtTheRole, failure: "no holder for role " + apitest.UnstartedRole,
		},
		{
			cause: "a role of a private project, from a post on its issue by a writer that names no person",
			role:  privateRole, private: true, post: writtenPost{author: job, issue: "PRIV-1"},
			want: keptForTheRole,
		},
		{
			cause: "a role of a private project, from a post on its issue's document by a writer that names no person",
			role:  privateRole, private: true, post: writtenPost{author: job, issue: "PRIV-1", onDocument: true},
			want: keptForTheRole,
		},
		{
			cause: "a role of a private project, from a post on another project by a writer that names no person",
			role:  privateRole, private: true, post: writtenPost{author: job, issue: "TEST-1"},
			want: failedAtTheRole, failure: "no holder for role " + privateRole,
		},
		{
			cause: "a workflow role whose token's project part is not its issue's daemon's project token",
			role:  "legion-tes-test-1-reviewer", daemon: naming("test"),
			want: failedAtTheRole, failure: "no holder for role legion-tes-test-1-reviewer",
		},
		{
			cause: "a workflow role whose token's project part is not its project's, in a project that names no daemon",
			role:  "legion-e2elegion-test-1-reviewer", want: keptForTheRole,
		},
		{
			cause: "a workflow role whose token's project part is another, of a daemon that reported no token",
			role:  "legion-tes-test-1-reviewer", daemon: naming(""),
			want: failedAtTheRole, failure: "no holder for role legion-tes-test-1-reviewer",
		},
		{
			cause: "a workflow role whose token's project part is its project's key, of a daemon that reported no token",
			role:  apitest.UnstartedRole, daemon: naming(""),
			want: failedAtTheRole, failure: "no holder for role " + apitest.UnstartedRole,
		},
		{
			cause: "a workflow role of a daemon whose project token is not its Dispatch project's key",
			role:  "legion-e2elegion-test-1-reviewer", daemon: naming("e2e-legion"), want: keptForTheRole,
		},
		{
			cause: "a controller of a daemon whose project token is not its Dispatch project's key",
			role:  "legion-e2elegion-controller", daemon: naming("e2e-legion"), want: keptForTheRole,
		},
		{
			cause: "a controller of a private project its writer does not see", role: "legion-priv-controller", private: true,
			want: failedAtTheRole, failure: "no holder for role legion-priv-controller",
		},
		{
			cause: "a controller whose token spells its project's key, whose daemon reports another token",
			role:  controllerRole, daemon: naming("zed-lab"),
			want: failedAtTheRole, failure: "no holder for role " + controllerRole,
		},
		{
			cause: "a controller whose token spells its project's key, the start of the token its daemon reports",
			role:  "legion-zed-controller",
			daemon: func(t *testing.T, handler http.Handler, database *store.Store) {
				if zed := apitest.CreateInteractionIssue(t, handler, "ZED", "ZED's own issue", "before"); zed.Key != "ZED-1" {
					t.Fatalf("ZED's issue is %s, want ZED-1", zed.Key)
				}
				apitest.NewFakeLegionDaemon(t, handler, "ZED").Read(t, database, legionStateReporting("ZED", "zed-lab",
					`"ZED-1":{"key":"ZED-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"working"}}}}`))
			},
			want: failedAtTheRole, failure: "no holder for role legion-zed-controller",
		},
		{
			cause: "a controller whose token spells the key of a project that names no daemon", role: controllerRole,
			want: keptForTheRole,
		},
	}
	for _, r := range rows {
		t.Run(r.cause, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewStoppedAgentListener(t)
			listener.NotAnswering.Store(!r.answering)
			listener.WritesFalse.Store(r.writesFalse)
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A role nobody holds", "before")
			if issue.Key != "TEST-1" {
				t.Fatalf("the issue is %s, want TEST-1, the issue the stand-in's role tokens name", issue.Key)
			}
			documents := map[string]string{issue.Key: issue.PrimaryArtifactID}
			if r.daemon != nil {
				r.daemon(t, handler, database)
			}
			if r.private {
				private := apitest.CreateInteractionIssue(t, handler, apitest.PrivateTestProject, "A private role nobody holds", "before")
				if private.Key != "PRIV-1" {
					t.Fatalf("the private issue is %s, want PRIV-1, the issue %s names", private.Key, privateRole)
				}
				documents[private.Key] = private.PrimaryArtifactID
				apitest.NewFakeLegionDaemon(t, handler, apitest.PrivateTestProject).Read(t, database, legionStateReporting(apitest.PrivateTestProject, apitest.PrivateTestProject,
					`"PRIV-1":{"key":"PRIV-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"working"}}}}`))
				apitest.SeedExec(t, database, "bob, a full member, and carol, a restricted one", `insert into people (email, member_kind)
					values ('bob', 'full'), ($1, 'restricted')
					on conflict (email) do update set member_kind = excluded.member_kind`, carol.ID)
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatalf("begin the access writes: %v", err)
				}
				defer tx.Rollback(t.Context())
				by := model.Actor{Kind: "user", ID: "alice"}
				if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, apitest.PrivateTestProject, "bob", by); err != nil {
					t.Fatalf("give %s to bob: %v", apitest.PrivateTestProject, err)
				}
				if _, _, err := access.SetVisibility(t.Context(), tx, deps.Events, apitest.PrivateTestProject, model.ProjectPrivate, by); err != nil {
					t.Fatalf("make %s private: %v", apitest.PrivateTestProject, err)
				}
				if _, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, carol.ID, by); err != nil {
					t.Fatalf("list carol on %s: %v", apitest.PrivateTestProject, err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatalf("commit the access writes: %v", err)
				}
			}
			if r.connectedOnly {
				roleTarget := "role:" + r.role
				alice := *conversations.NewPostWriterForTest(conversations.PostWriterFieldsForTest{Author: model.Actor{Kind: "user", ID: "alice"}})
				found := api.ServerResolveDeliveryTargetForTest(served, t.Context(), alice, model.Route{Kind: "role", ID: r.role}, "aside")
				if keptFor(&found) != r.role || conversations.DeliveryTargetResolveErrorForTest(&found) != "" {
					t.Fatalf("the role resolves to %+v, want it kept for %s", found, r.role)
				}
				resolved := conversations.NewResolvedDeliveryForTest(conversations.ResolvedDeliveryFieldsForTest{
					Target: conversations.ResolvedMentionForTest(roleTarget, "aside", found), Route: roleTarget, Post: connectedOnlyPost,
					Body: "Who holds this?", IdempotencyKey: "connected-only:aside",
				})
				*conversations.ResolvedDeliveryConnectedOnlyForTest(resolved) = true
				outcome := api.ServerSendResolvedDeliveryForTest(served, t.Context(), *conversations.NewPreparedDeliveryForTest(*resolved))
				if conversations.SendOutcomeFailureForTest(&outcome) != r.failure || conversations.SendOutcomeEnvelopeIDForTest(&outcome) != nil || conversations.SendOutcomeQueuedForTest(&outcome) {
					t.Fatalf("the connected-only send = %+v, want it refused %q with nothing kept", outcome, r.failure)
				}
				if published := listener.Published(); len(published) != 0 {
					t.Fatalf("the listener took publishes %#v, want none", published)
				}
				return
			}
			if r.post.author.ID != "" {
				fields := conversations.PostWriterFieldsForTest{Author: r.post.author, IssueKey: new(r.post.issue)}
				if r.post.onDocument {
					fields = conversations.PostWriterFieldsForTest{Author: r.post.author, ArtifactID: new(documents[r.post.issue])}
				}
				found := api.ServerResolveDeliveryTargetForTest(served, t.Context(), *conversations.NewPostWriterForTest(fields), model.Route{Kind: "role", ID: r.role}, "aside")
				switch r.want {
				case keptForTheRole:
					if keptFor(&found) != r.role || conversations.DeliveryTargetResolveErrorForTest(&found) != "" {
						t.Fatalf("the role resolves to %+v, want it kept for %s", found, r.role)
					}
				case failedAtTheRole:
					if conversations.DeliveryTargetRedirectForTest(&found) != nil || conversations.DeliveryTargetResolveErrorForTest(&found) != r.failure {
						t.Fatalf("the role resolves to %+v, want the listener's no-holder answer %q", found, r.failure)
					}
				default:
					t.Fatalf("the row wants %q, which a target resolved for a post does not show", r.want)
				}
				return
			}
			writer := cmp.Or(r.writer, "alice")
			roleTarget := "role:" + r.role
			roleTopic := subjectnamestest.RoleTopic(r.role)

			published := func(what string, index int, kind, id string) string {
				t.Helper()
				took := listener.Published()
				if len(took) != index+1 {
					t.Fatalf("%s: the listener took publishes %#v, want %d", what, took, index+1)
				}
				got := took[index]
				if post, _ := got["dispatch_post"].(map[string]any); got["topic"] != roleTopic || got["keep"] != true ||
					got["source"] != "dispatch" || post["kind"] != kind || post["id"] != id {
					t.Fatalf("%s: publish %#v, want it kept on %s, from dispatch, naming the %s %s", what, got, roleTopic, kind, id)
				}
				if r.want == handedOffAtThePublish {
					return "handed-off-" + strconv.Itoa(index+1)
				}
				return "kept-" + strconv.Itoa(index+1)
			}

			message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Who holds this?", "target": roleTarget, "delivery": "aside", "connected_only": r.connectedOnly,
			}, writer)
			if len(message.Deliveries) != 1 {
				t.Fatalf("the role message's attempts = %#v, want one", message.Deliveries)
			}
			attempt := testserver.SettledMessageDelivery(t, database, message.ID, 1)
			switch r.want {
			case keptForTheRole:
				envelope := published("the role message", 0, "message", message.ID)
				if attempt.State != model.DeliveryStateQueued || attempt.SessionID != "" || attempt.Error != nil ||
					attempt.EnvelopeID == nil || *attempt.EnvelopeID != envelope {
					t.Fatalf("the role message's attempt = %#v (error %q), want it queued for the role with no session and the kept copy's envelope %s",
						attempt, core.DerefForTest(attempt.Error), envelope)
				}
			case failedAtTheRole:
				if attempt.State != model.DeliveryStateFailed || attempt.SessionID != "" || core.DerefForTest(attempt.Error) != r.failure || attempt.EnvelopeID != nil {
					t.Fatalf("the role message's attempt = %#v (error %q), want it failed %q with no session", attempt, core.DerefForTest(attempt.Error), r.failure)
				}
			case handedOffAtThePublish:
				envelope := published("the role message", 0, "message", message.ID)
				if attempt.State != model.DeliveryStateSent || attempt.SessionID != apitest.StoppedNewest || attempt.Error != nil ||
					attempt.EnvelopeID == nil || *attempt.EnvelopeID != envelope {
					t.Fatalf("the role message's attempt = %#v (error %q), want it sent to the newest session %s with the publish's envelope %s",
						attempt, core.DerefForTest(attempt.Error), apitest.StoppedNewest, envelope)
				}
			}

			if !r.connectedOnly {
				comment := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "Can the role explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": roleTarget}},
				}, writer))
				settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
				if len(settled) != 1 {
					t.Fatalf("the role mention's attempts = %#v, want one", settled)
				}
				mention := settled[0]
				switch r.want {
				case keptForTheRole:
					envelope := published("the role mention", 1, "comment", comment.ID)
					if mention.State != model.DeliveryStateQueued || mention.SessionID != nil || mention.Error != nil ||
						mention.ResolveError != nil || mention.EnvelopeID == nil || *mention.EnvelopeID != envelope {
						t.Fatalf("the role mention's attempt = %#v (error %q, resolve error %q), want it queued for the role with no session, no resolve error and the kept copy's envelope %s",
							mention, core.DerefForTest(mention.Error), core.DerefForTest(mention.ResolveError), envelope)
					}
					if row := apitest.CommentAttemptRow(t, database, comment.ID, roleTarget, 1); row != model.DeliveryStateQueued+"///" {
						t.Fatalf("the role mention's attempt row = %q, want queued with no session", row)
					}
				case failedAtTheRole:
					if mention.State != model.DeliveryStateFailed || mention.SessionID != nil || core.DerefForTest(mention.Error) != r.failure || mention.EnvelopeID != nil {
						t.Fatalf("the role mention's attempt = %#v (error %q), want it failed %q with no session", mention, core.DerefForTest(mention.Error), r.failure)
					}
				case handedOffAtThePublish:
					envelope := published("the role mention", 1, "comment", comment.ID)
					if mention.State != model.DeliveryStateSent || core.DerefForTest(mention.SessionID) != apitest.StoppedNewest || mention.Error != nil ||
						mention.ResolveError != nil || mention.EnvelopeID == nil || *mention.EnvelopeID != envelope {
						t.Fatalf("the role mention's attempt = %#v (session %q, error %q, resolve error %q), want it sent to the newest session %s with the publish's envelope %s",
							mention, core.DerefForTest(mention.SessionID), core.DerefForTest(mention.Error), core.DerefForTest(mention.ResolveError), apitest.StoppedNewest, envelope)
					}
					if row := apitest.CommentAttemptRow(t, database, comment.ID, roleTarget, 1); row != model.DeliveryStateSent+"///"+apitest.StoppedNewest {
						t.Fatalf("the role mention's attempt row = %q, want sent to %s", row, apitest.StoppedNewest)
					}
					apitest.AssertAnswered(t, "the role message", apitest.ReplyAs(t, handler, message.ID, apitest.StoppedNewest, "I planned it."), message.ID)
					answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
						"actor": map[string]any{"kind": "session", "id": apitest.StoppedNewest}, "attempt": 1, "target": roleTarget,
						"body": "Answered by " + apitest.StoppedNewest + "'s daemon.",
					})
					if answered.Code != http.StatusCreated {
						t.Fatalf("%s's reply to the role mention: status=%d body=%s, want 201", apitest.StoppedNewest, answered.Code, answered.Body.String())
					}
				}
			}

			sent, took := listener.Sent(), listener.Published()
			switch r.want {
			case keptForTheRole, handedOffAtThePublish:
				if len(sent) != 0 {
					t.Fatalf("the listener took sends %v, want none: the role is published for, not sent to a session", sent)
				}
			case failedAtTheRole:
				if len(sent) != 0 || len(took) != 0 {
					t.Fatalf("the listener took sends %v and publishes %#v, want none", sent, took)
				}
			}
		})
	}
}
