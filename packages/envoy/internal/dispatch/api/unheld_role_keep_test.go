package api

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The causes the rule of a role route no live session holds tells apart (unheldRoleTarget,
// writerSeesProject, keptForRole), one for each row of its table and one for each thing its keep
// reads. The inventory test below walks this list, and fails for a cause it holds no row of and for
// a row of a cause the list does not name.
const (
	causeNotAnswering       = "a workflow role whose no-holder answer leaves out whether its project answers"
	causeNotAnsweringFalse  = "a workflow role whose no-holder answer says that its project does not answer"
	causeAnswering          = "a workflow role whose no-holder answer says that its project answers"
	causeController         = "a project controller's role, whose token its project's daemon reports"
	causeNoLegionRole       = "a role that is no Legion role"
	causeConnectedOnly      = "a connected-only send to a role whose project does not answer"
	causeOperatorHold       = "a role whose claim an operator holds"
	causeControllerHold     = "a role whose claim a controller holds"
	causeExitSuspended      = "a role whose claim its own exit suspended, the hold lifted"
	causeHoldOfNoDaemon     = "a role whose hold an earlier daemon left, its project naming no daemon now"
	causeMisspeltRole       = "a misspelt role of a held issue of a project with a daemon, with no claim of it recorded"
	causeMisspeltNoDaemon   = "a misspelt role of a held issue of a project that names no daemon"
	causeIssueNotHeld       = "a role of an issue Dispatch does not hold, in a project that names no daemon"
	causeIssueNotHeldDaemon = "a role of an issue Dispatch does not hold, in a project with a daemon"
	causeProjectNotHeld     = "a controller of a project Dispatch does not hold"
	causeOwnRoleClaimed     = "a role the deployment defines, with a claim of it recorded"
	causePrivateUnseen      = "a role of a private project its writer does not see"
	causeAnsweringUnseen    = "a role of a private project its writer does not see, whose no-holder answer says that its project answers"
	causePrivateSeen        = "a role of a private project its writer sees"
	causeRestrictedMember   = "a role of a public project that does not list its writer, a restricted member, from a post on another project"
	causeJobOwnIssue        = "a role of a private project, from a post on its issue by a writer that names no person"
	causeJobOwnDocument     = "a role of a private project, from a post on its issue's document by a writer that names no person"
	causeJobOtherProject    = "a role of a private project, from a post on another project by a writer that names no person"
	causeOtherProjectPart   = "a workflow role whose token's project part is not its issue's daemon's project token"
	causeOtherPartNoDaemon  = "a workflow role whose token's project part is not its project's, in a project that names no daemon"
	causeDaemonTokenNotKey  = "a workflow role of a daemon whose project token is not its Dispatch project's key"
	causeControllerOfToken  = "a controller of a daemon whose project token is not its Dispatch project's key"
	causePrivateController  = "a controller of a private project its writer does not see"
	causeControllerOfKey    = "a controller whose token spells its project's key, whose daemon reports another token"
	causeControllerOfPart   = "a controller whose token spells its project's key, the start of the token its daemon reports"
	causeControllerNoDaemon = "a controller whose token spells the key of a project that names no daemon"
	causeOtherPartUnread    = "a workflow role whose token's project part is another, of a daemon that reported no token"
	causeKeyPartUnread      = "a workflow role whose token's project part is its project's key, of a daemon that reported no token"
)

var unheldRoleCauses = []string{
	causeNotAnswering, causeNotAnsweringFalse, causeAnswering, causeController, causeNoLegionRole,
	causeConnectedOnly, causeOperatorHold, causeControllerHold, causeExitSuspended, causeHoldOfNoDaemon,
	causeMisspeltRole, causeMisspeltNoDaemon, causeIssueNotHeld, causeIssueNotHeldDaemon, causeProjectNotHeld,
	causeOwnRoleClaimed, causePrivateUnseen, causeAnsweringUnseen, causePrivateSeen, causeRestrictedMember,
	causeJobOwnIssue, causeJobOwnDocument, causeJobOtherProject, causeOtherProjectPart, causeOtherPartNoDaemon,
	causeDaemonTokenNotKey, causeControllerOfToken, causePrivateController, causeControllerOfKey,
	causeControllerOfPart, causeControllerNoDaemon, causeOtherPartUnread, causeKeyPartUnread,
}

// The outcomes of a role route no live session holds.
const (
	// keptForTheRole is the send kept on the role's topic: one publish, kept, the attempt queued
	// with no session and the kept copy's envelope.
	keptForTheRole = "kept for the role"
	// failedAtTheRole is the failure the row names, recorded with no session, and nothing
	// published or sent.
	failedAtTheRole = "failed"
	// handedOffAtThePublish is the send published on the role's topic that the listener handed to
	// the daemon of the role's newest stopped agent: one publish, the attempt sent to that session
	// with the publish's envelope, and that session's reply taken.
	handedOffAtThePublish = "handed to the newest session at the publish"
)

// legionStateReporting is a state document of project's daemon (legionStateOf) whose settings name
// legionProject as the daemon's own project, the setting whose token the daemon spells each of its
// role tokens with, so the daemon reports that project's token; where legionProject is empty its
// settings name no project, and the daemon reports no token. Its issues object holds issues.
func legionStateReporting(project, legionProject, issues string) string {
	settings := `{"dispatch_url":"http://dispatch.internal.example"}`
	if legionProject != "" {
		settings = fmt.Sprintf(`{"dispatch_url":"http://dispatch.internal.example","project":%q}`, legionProject)
	}
	return fmt.Sprintf(`{"daemon":{"project":%q,"stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
		"settings":%s,"issues":{%s}}`, project, settings, issues)
}

// heldClaimState is a state document of TEST's daemon, which reports the token test
// (legionStateReporting), whose issue TEST-1 has its reviewer's claim in state, held by hold where
// hold is not empty, as the daemon's claim view writes it (ClaimView.Hold, absent for no hold).
func heldClaimState(state, hold string) string {
	claim := `{"state":"` + state + `"}`
	if hold != "" {
		claim = `{"state":"` + state + `","hold":"` + hold + `"}`
	}
	return legionStateReporting("TEST", "TEST", `"TEST-1":{"key":"TEST-1","phase":"reviewing","workers":{"reviewer":{"claim":`+claim+`}}}`)
}

// legionStateNaming is a state document of TEST's daemon whose settings name legionProject as the
// daemon's own project, or no project where it is empty (legionStateReporting), and whose issue
// TEST-1 has a working reviewer.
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
// answers is published for the role with no further check: the listener hands the publish to the
// daemon of the role's newest stopped agent, naming that agent's session as its recipient, and the
// attempt records that session, sent, with the publish's envelope, and that session's reply to
// each attempt is taken. A role that is no Legion role keeps the listener's no-holder answer.
//
// Who may reach a role is one rule, judged before anything of the role is read (writerSeesProject),
// whether or not the role's no-holder answer says that its project answers: a writer reaches a role
// of the project of the post it writes, and a role of any other project only where it sees that
// project. A role's project is its issue's, and a controller's the project whose daemon reports its
// token. A role of a private project the post's writer does not see keeps the listener's no-holder
// answer before anything of the role is read: no read of the claim's hold - the project's daemon
// reports the role's token and holds the claim at a person's request, so a read of it would fail
// the attempt with that reason instead - and no publish, even where its no-holder answer says that
// its project answers; so does that project's controller, whose daemon reports its token. A writer
// who sees the project is kept as any other. A restricted member sees a public project only where
// the project lists it, so carol, listed on PRIV alone, gets the listener's no-holder answer for a
// role of the public TEST from a post on PRIV-1. A job's session that records no person sees only
// the public projects, and still keeps a role of the private PRIV from a post on PRIV-1, or on
// PRIV-1's document, since the write's own check let it write there, and gets the no-holder answer
// for that role from a post on the public TEST-1. Alice, a full member, writes every other row but
// where the row names another writer.
//
// A keep is only for a role of Legion's that Dispatch holds (keptForRole). In every project, with a
// daemon or with none, a role of an issue Dispatch does not hold and a misspelt role of an issue it
// holds, whose daemon recorded no claim of it, each fail at once with the listener's no-holder
// answer and publish nothing, as does a controller of a project Dispatch does not hold; a role the
// deployment defines is kept once the daemon recorded a claim of it on the issue. A token's project
// part is held to one rule, for a workflow role and a controller alike: it is the token the daemon
// of the role's project reports, the token of that daemon's own project setting, which need not be
// its Dispatch project's key. A role and a controller whose token is that daemon's are kept. A
// workflow role whose project part is another fails, and so does every project part, its project's
// key among them, while the daemon has reported no token, since no other spelling stands in for the
// token; a controller's token names no project where the project its key spells names no daemon, or
// where that project's daemon reports another token, one that starts with the controller's among
// them. A project that names no daemon gets no project-part check, so a workflow role whose project
// part is not its project's is kept there.
// A keep reads who holds the role's claim from the daemon's state as Dispatch's whole read records
// it (legion.ReadClaimRecord): a claim an operator or a controller holds fails with the hold's
// reason and publishes nothing, since only that holder's resume starts its agent; a claim whose
// hold was lifted and that its own exit suspended, and a hold an earlier daemon left in a project
// that names no daemon now, are kept. A connected-only send asks for a running session, which no
// keep gives, so it fails with the listener's no-holder answer and publishes nothing.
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
	// privateRole is PRIV-1's reviewer, a role of the project PRIV, which the private rows make
	// private.
	const privateRole = "legion-priv-priv-1-reviewer"
	// job is a job's session, an author that records no person; carol is a restricted member, whom
	// the private rows list on PRIV alone.
	job := model.Actor{Kind: "session", ID: "job-session-of-no-person"}
	carol := model.Actor{Kind: "user", ID: "carol@example.com"}
	// writtenPost is a post a row resolves the role's target for directly: its author and the issue
	// it is on, or that issue's document where onDocument is set.
	type writtenPost struct {
		author     model.Actor
		issue      string
		onDocument bool
	}
	type row struct {
		cause string
		role  string
		// answering has the listener's no-holder answer say that the role's project answers;
		// every other row's answer leaves that out, or, with writesFalse, writes it false.
		answering, writesFalse bool
		connectedOnly          bool
		// daemon records the daemon's state for the issue the role names before the sends, nil for
		// a project that names no daemon.
		daemon func(t *testing.T, handler http.Handler, database *store.Store)
		// private files PRIV-1 before the sends and makes PRIV private, owned by bob and listing
		// carol, with a daemon that reports the token priv and holds PRIV-1's reviewer claim by
		// privateHold where that is not empty.
		private     bool
		privateHold string
		// writer is who writes the message and the comment: alice where it is empty.
		writer string
		// post, where its author is set, is the post the role's target is resolved for directly,
		// with no message and no comment written.
		post writtenPost
		want string
		// failure is the failure a failedAtTheRole row records.
		failure string
	}
	operatorHolds := "The daemon suspended the agent of role:" + unstartedRole +
		" at a person's request, and resumes it only at a person's request. The Dispatch server sent nothing."
	controllerHolds := "The daemon suspended the agent of role:" + unstartedRole +
		" at the controller's request, and resumes it only at the request of the controller or of a person." +
		" The Dispatch server sent nothing."
	// held names TEST's daemon, which reports the token test, and reads each of its claims of the
	// reviewer in turn, as the daemon's state route serves it, through a whole read.
	type claim struct{ state, hold string }
	held := func(claims ...claim) func(*testing.T, http.Handler, *store.Store) {
		return func(t *testing.T, handler http.Handler, database *store.Store) {
			daemon := newFakeLegionDaemon(t, handler, "TEST")
			for _, c := range claims {
				daemon.read(t, database, heldClaimState(c.state, c.hold))
			}
		}
	}
	// naming names TEST's daemon and reads its state with settings that name legionProject as the
	// daemon's own project, or no project where it is empty (legionStateNaming), through a whole
	// read.
	naming := func(legionProject string) func(*testing.T, http.Handler, *store.Store) {
		return func(t *testing.T, handler http.Handler, database *store.Store) {
			newFakeLegionDaemon(t, handler, "TEST").read(t, database, legionStateNaming(legionProject))
		}
	}
	rows := []row{
		{cause: causeNotAnswering, role: unstartedRole, want: keptForTheRole},
		{cause: causeNotAnsweringFalse, role: unstartedRole, writesFalse: true, want: keptForTheRole},
		{cause: causeAnswering, role: handedOffRole, answering: true, want: handedOffAtThePublish},
		{cause: causeController, role: controllerRole, daemon: naming("test"), want: keptForTheRole},
		{cause: causeNoLegionRole, role: "reviewer", want: failedAtTheRole, failure: "no holder for role reviewer"},
		{
			cause: causeConnectedOnly, role: handedOffRole, connectedOnly: true,
			want: failedAtTheRole, failure: "no holder for role " + handedOffRole,
		},
		{
			cause: causeOperatorHold, role: unstartedRole, daemon: held(claim{"suspended", "operator"}),
			want: failedAtTheRole, failure: operatorHolds,
		},
		{
			cause: causeControllerHold, role: unstartedRole, daemon: held(claim{"suspended", "controller"}),
			want: failedAtTheRole, failure: controllerHolds,
		},
		{
			cause: causeExitSuspended, role: unstartedRole, daemon: held(claim{"suspended", "operator"}, claim{"suspended", ""}),
			want: keptForTheRole,
		},
		{
			cause: causeHoldOfNoDaemon, role: unstartedRole,
			daemon: func(t *testing.T, handler http.Handler, database *store.Store) {
				held(claim{"suspended", "operator"})(t, handler, database)
				if removed := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/TEST/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
					t.Fatalf("remove TEST's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
				}
			},
			want: keptForTheRole,
		},
		{
			cause: causeMisspeltRole, role: "legion-test-test-1-architec", daemon: held(claim{"working", ""}),
			want: failedAtTheRole, failure: "no holder for role legion-test-test-1-architec",
		},
		{
			cause: causeMisspeltNoDaemon, role: "legion-test-test-1-architec",
			want: failedAtTheRole, failure: "no holder for role legion-test-test-1-architec",
		},
		{
			cause: causeIssueNotHeld, role: "legion-test-test-9-reviewer",
			want: failedAtTheRole, failure: "no holder for role legion-test-test-9-reviewer",
		},
		{
			cause: causeIssueNotHeldDaemon, role: "legion-test-test-9-reviewer", daemon: naming("test"),
			want: failedAtTheRole, failure: "no holder for role legion-test-test-9-reviewer",
		},
		{
			cause: causeProjectNotHeld, role: "legion-acme-controller",
			want: failedAtTheRole, failure: "no holder for role legion-acme-controller",
		},
		{
			cause: causeOwnRoleClaimed, role: "legion-test-test-1-checker",
			daemon: func(t *testing.T, handler http.Handler, database *store.Store) {
				newFakeLegionDaemon(t, handler, "TEST").read(t, database, legionStateReporting("TEST", "TEST",
					`"TEST-1":{"key":"TEST-1","phase":"step","stepRole":"checker","workers":{"checker":{"claim":{"state":"idle"}}}}`))
			},
			want: keptForTheRole,
		},
		{
			cause: causePrivateUnseen, role: privateRole, private: true, privateHold: "operator",
			want: failedAtTheRole, failure: "no holder for role " + privateRole,
		},
		{
			cause: causeAnsweringUnseen, role: privateRole, private: true, answering: true,
			want: failedAtTheRole, failure: "no holder for role " + privateRole,
		},
		{cause: causePrivateSeen, role: privateRole, private: true, writer: "bob", want: keptForTheRole},
		{
			cause: causeRestrictedMember, role: unstartedRole, private: true, post: writtenPost{author: carol, issue: "PRIV-1"},
			want: failedAtTheRole, failure: "no holder for role " + unstartedRole,
		},
		{
			cause: causeJobOwnIssue, role: privateRole, private: true, post: writtenPost{author: job, issue: "PRIV-1"},
			want: keptForTheRole,
		},
		{
			cause: causeJobOwnDocument, role: privateRole, private: true, post: writtenPost{author: job, issue: "PRIV-1", onDocument: true},
			want: keptForTheRole,
		},
		{
			cause: causeJobOtherProject, role: privateRole, private: true, post: writtenPost{author: job, issue: "TEST-1"},
			want: failedAtTheRole, failure: "no holder for role " + privateRole,
		},
		{
			cause: causeOtherProjectPart, role: "legion-tes-test-1-reviewer", daemon: naming("test"),
			want: failedAtTheRole, failure: "no holder for role legion-tes-test-1-reviewer",
		},
		{cause: causeOtherPartNoDaemon, role: "legion-e2elegion-test-1-reviewer", want: keptForTheRole},
		{
			cause: causeOtherPartUnread, role: "legion-tes-test-1-reviewer", daemon: naming(""),
			want: failedAtTheRole, failure: "no holder for role legion-tes-test-1-reviewer",
		},
		{
			cause: causeKeyPartUnread, role: unstartedRole, daemon: naming(""),
			want: failedAtTheRole, failure: "no holder for role " + unstartedRole,
		},
		{cause: causeDaemonTokenNotKey, role: "legion-e2elegion-test-1-reviewer", daemon: naming("e2e-legion"), want: keptForTheRole},
		{cause: causeControllerOfToken, role: "legion-e2elegion-controller", daemon: naming("e2e-legion"), want: keptForTheRole},
		{
			cause: causePrivateController, role: "legion-priv-controller", private: true,
			want: failedAtTheRole, failure: "no holder for role legion-priv-controller",
		},
		{
			cause: causeControllerOfKey, role: controllerRole, daemon: naming("zed-lab"),
			want: failedAtTheRole, failure: "no holder for role " + controllerRole,
		},
		{
			cause: causeControllerOfPart, role: "legion-zed-controller",
			daemon: func(t *testing.T, handler http.Handler, database *store.Store) {
				if zed := createInteractionIssue(t, handler, "ZED", "ZED's own issue", "before"); zed.Key != "ZED-1" {
					t.Fatalf("ZED's issue is %s, want ZED-1", zed.Key)
				}
				newFakeLegionDaemon(t, handler, "ZED").read(t, database, legionStateReporting("ZED", "zed-lab",
					`"ZED-1":{"key":"ZED-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"working"}}}}`))
			},
			want: failedAtTheRole, failure: "no holder for role legion-zed-controller",
		},
		{
			cause: causeControllerNoDaemon, role: controllerRole,
			want: failedAtTheRole, failure: "no holder for role " + controllerRole,
		},
	}
	for _, r := range rows {
		if !slices.Contains(unheldRoleCauses, r.cause) {
			t.Fatalf("a row of the cause %q, which the rule's causes do not name", r.cause)
		}
	}
	for _, cause := range unheldRoleCauses {
		index := slices.IndexFunc(rows, func(r row) bool { return r.cause == cause })
		if index < 0 {
			t.Fatalf("the cause %q has no row", cause)
		}
		r := rows[index]
		t.Run(cause, func(t *testing.T) {
			listener := newStoppedAgentListener(t)
			listener.notAnswering.Store(!r.answering)
			listener.writesFalse.Store(r.writesFalse)
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
			issue := createInteractionIssue(t, handler, "TEST", "A role nobody holds", "before")
			if issue.Key != "TEST-1" {
				t.Fatalf("the issue is %s, want TEST-1, the issue the stand-in's role tokens name", issue.Key)
			}
			// documents is the document of each issue the row holds, by the issue's key.
			documents := map[string]string{issue.Key: issue.PrimaryArtifactID}
			if r.daemon != nil {
				r.daemon(t, handler, database)
			}
			if r.private {
				private := createInteractionIssue(t, handler, privateTestProject, "A private role nobody holds", "before")
				if private.Key != "PRIV-1" {
					t.Fatalf("the private issue is %s, want PRIV-1, the issue %s names", private.Key, privateRole)
				}
				documents[private.Key] = private.PrimaryArtifactID
				reviewer := `{"state":"working"}`
				if r.privateHold != "" {
					reviewer = `{"state":"suspended","hold":"` + r.privateHold + `"}`
				}
				newFakeLegionDaemon(t, handler, privateTestProject).read(t, database, legionStateReporting(privateTestProject, privateTestProject,
					`"PRIV-1":{"key":"PRIV-1","phase":"reviewing","workers":{"reviewer":{"claim":`+reviewer+`}}}`))
				seedExec(t, database, "bob, a full member, and carol, a restricted one", `insert into people (email, member_kind)
					values ('bob', 'full'), ($1, 'restricted')
					on conflict (email) do update set member_kind = excluded.member_kind`, carol.ID)
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatalf("begin the access writes: %v", err)
				}
				defer tx.Rollback(t.Context())
				by := model.Actor{Kind: "user", ID: "alice"}
				if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, privateTestProject, "bob", by); err != nil {
					t.Fatalf("give %s to bob: %v", privateTestProject, err)
				}
				if _, _, err := access.SetVisibility(t.Context(), tx, deps.Events, privateTestProject, model.ProjectPrivate, by); err != nil {
					t.Fatalf("make %s private: %v", privateTestProject, err)
				}
				if _, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, privateTestProject, access.PrincipalPerson, carol.ID, by); err != nil {
					t.Fatalf("list carol on %s: %v", privateTestProject, err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatalf("commit the access writes: %v", err)
				}
			}
			if r.connectedOnly {
				// No route of the API makes a connected-only send to a role: only a person's own
				// issue-less switch asks for one (isSessionSwitch), and an issue-less message names a
				// session. So the row takes the target the route resolves to and sends it as such a
				// send would be sent (sendResolvedDelivery), which every message's attempt goes
				// through.
				roleTarget := "role:" + r.role
				found := served.resolveDeliveryTarget(t.Context(), postWriter{author: model.Actor{Kind: "user", ID: "alice"}}, model.Route{Kind: "role", ID: r.role}, "aside")
				if found.redirect == nil || found.redirect.keepForRole != r.role || found.resolveError != "" {
					t.Fatalf("the role resolves to %+v, want it kept for %s", found, r.role)
				}
				outcome := served.sendResolvedDelivery(t.Context(), resolvedDelivery{
					target: resolvedMention(roleTarget, "aside", found), route: roleTarget, post: testDeliveredPost,
					body: "Who holds this?", idempotencyKey: "connected-only:aside", connectedOnly: true,
				})
				if outcome.failure != r.failure || outcome.envelopeID != nil || outcome.queued {
					t.Fatalf("the connected-only send = %+v, want it refused %q with nothing kept", outcome, r.failure)
				}
				if published := listener.published(); len(published) != 0 {
					t.Fatalf("the listener took publishes %#v, want none", published)
				}
				return
			}
			if r.post.author.ID != "" {
				// The row's post is judged by the target the route resolves for it
				// (resolveDeliveryTarget, as every attempt of a message or a comment resolves it),
				// which keeps the role or answers the listener's no-holder answer, the writer's reach
				// judged first.
				writer := postWriter{author: r.post.author, issueKey: new(r.post.issue)}
				if r.post.onDocument {
					writer = postWriter{author: r.post.author, artifactID: new(documents[r.post.issue])}
				}
				found := served.resolveDeliveryTarget(t.Context(), writer, model.Route{Kind: "role", ID: r.role}, "aside")
				switch r.want {
				case keptForTheRole:
					if found.redirect == nil || found.redirect.keepForRole != r.role || found.resolveError != "" {
						t.Fatalf("the role resolves to %+v, want it kept for %s", found, r.role)
					}
				case failedAtTheRole:
					if found.redirect != nil || found.resolveError != r.failure {
						t.Fatalf("the role resolves to %+v, want the listener's no-holder answer %q", found, r.failure)
					}
				default:
					t.Fatalf("the row wants %q, which a target resolved for a post does not show", r.want)
				}
				return
			}
			writer := cmp.Or(r.writer, "alice")
			roleTarget := "role:" + r.role
			roleTopic := "notifications.role." + r.role

			// published checks the publish of the post, the index-th the listener took, and
			// answers the envelope the listener named for it: the copy it kept, or the publish it
			// handed to the role's newest stopped agent.
			published := func(what string, index int, kind, id string) string {
				t.Helper()
				took := listener.published()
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

			message := createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Who holds this?", "target": roleTarget, "delivery": "aside", "connected_only": r.connectedOnly,
			}, writer)
			attempts := message.Deliveries
			if len(attempts) != 1 {
				t.Fatalf("the role message's attempts = %#v, want one", attempts)
			}
			attempt := attempts[0]
			switch r.want {
			case keptForTheRole:
				envelope := published("the role message", 0, "message", message.ID)
				if attempt.State != model.DeliveryStateQueued || attempt.SessionID != "" || attempt.Error != nil ||
					attempt.EnvelopeID == nil || *attempt.EnvelopeID != envelope {
					t.Fatalf("the role message's attempt = %#v (error %q), want it queued for the role with no session and the kept copy's envelope %s",
						attempt, deref(attempt.Error), envelope)
				}
			case failedAtTheRole:
				if attempt.State != model.DeliveryStateFailed || attempt.SessionID != "" || deref(attempt.Error) != r.failure || attempt.EnvelopeID != nil {
					t.Fatalf("the role message's attempt = %#v (error %q), want it failed %q with no session", attempt, deref(attempt.Error), r.failure)
				}
			case handedOffAtThePublish:
				envelope := published("the role message", 0, "message", message.ID)
				if attempt.State != model.DeliveryStateSent || attempt.SessionID != stoppedNewest || attempt.Error != nil ||
					attempt.EnvelopeID == nil || *attempt.EnvelopeID != envelope {
					t.Fatalf("the role message's attempt = %#v (error %q), want it sent to the newest session %s with the publish's envelope %s",
						attempt, deref(attempt.Error), stoppedNewest, envelope)
				}
			}

			if !r.connectedOnly {
				comment := decodeMentionedComment(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
					"body": "Can the role explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": roleTarget}},
				}, writer))
				settled := settledCommentDeliveries(t, database, comment.ID)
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
							mention, deref(mention.Error), deref(mention.ResolveError), envelope)
					}
					if row := commentAttemptRow(t, database, comment.ID, roleTarget, 1); row != model.DeliveryStateQueued+"///" {
						t.Fatalf("the role mention's attempt row = %q, want queued with no session", row)
					}
				case failedAtTheRole:
					if mention.State != model.DeliveryStateFailed || mention.SessionID != nil || deref(mention.Error) != r.failure || mention.EnvelopeID != nil {
						t.Fatalf("the role mention's attempt = %#v (error %q), want it failed %q with no session", mention, deref(mention.Error), r.failure)
					}
				case handedOffAtThePublish:
					envelope := published("the role mention", 1, "comment", comment.ID)
					if mention.State != model.DeliveryStateSent || deref(mention.SessionID) != stoppedNewest || mention.Error != nil ||
						mention.ResolveError != nil || mention.EnvelopeID == nil || *mention.EnvelopeID != envelope {
						t.Fatalf("the role mention's attempt = %#v (session %q, error %q, resolve error %q), want it sent to the newest session %s with the publish's envelope %s",
							mention, deref(mention.SessionID), deref(mention.Error), deref(mention.ResolveError), stoppedNewest, envelope)
					}
					if row := commentAttemptRow(t, database, comment.ID, roleTarget, 1); row != model.DeliveryStateSent+"///"+stoppedNewest {
						t.Fatalf("the role mention's attempt row = %q, want sent to %s", row, stoppedNewest)
					}
					// The daemon replies to each attempt as the session the listener handed it to,
					// which is the attempt's own.
					assertAnswered(t, "the role message", replyAs(t, handler, message.ID, stoppedNewest, "I planned it."), message.ID)
					answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
						"actor": map[string]any{"kind": "session", "id": stoppedNewest}, "attempt": 1, "target": roleTarget,
						"body": "Answered by " + stoppedNewest + "'s daemon.",
					})
					if answered.Code != http.StatusCreated {
						t.Fatalf("%s's reply to the role mention: status=%d body=%s, want 201", stoppedNewest, answered.Code, answered.Body.String())
					}
				}
			}

			sent, took := listener.sent(), listener.published()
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
