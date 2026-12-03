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
// keptForRole), one for each row of its table and one for each thing its keep reads. The
// inventory test below walks this list, and fails for a cause it holds no row of and for a row of
// a cause the list does not name.
const (
	causeNewestAnswers      = "a workflow role whose newest entry's project answers"
	causeNoEntryAnswering   = "a workflow role with no entry, whose project answers"
	causeNoEntryNotAnswer   = "a workflow role with no entry, whose project does not answer"
	causeNewestNotAnswering = "a workflow role whose newest entry's project does not answer"
	causeRegistryDown       = "a workflow role whose registry read does not answer"
	causeController         = "a project controller's role"
	causeNoLegionRole       = "a role that is no Legion role"
	causeConnectedOnly      = "a connected-only send to a role whose project does not answer"
	causeOperatorHold       = "a role whose claim an operator holds"
	causeControllerHold     = "a role whose claim a controller holds"
	causeExitSuspended      = "a role whose claim its own exit suspended, the hold lifted"
	causeHoldOfNoDaemon     = "a role whose hold an earlier daemon left, its project naming no daemon now"
	causeMisspeltRole       = "a misspelt role of a held issue, with no claim of it recorded"
	causeIssueNotHeld       = "a role of an issue Dispatch does not hold"
	causeProjectNotHeld     = "a controller of a project Dispatch does not hold"
	causeOwnRoleClaimed     = "a role the deployment defines, with a claim of it recorded"
	causePrivateUnseen      = "a role of a private project its writer does not see"
	causePrivateSeen        = "a role of a private project its writer sees"
	causeOtherProjectPart   = "a workflow role whose token's project part is not its issue's daemon's project token"
	causeRegistryDownHanded = "a workflow role whose registry read does not answer, handed to its newest agent at the publish"
	causeDaemonTokenNotKey  = "a workflow role of a daemon whose project token is not its Dispatch project's key"
	causeControllerOfToken  = "a controller of a daemon whose project token is not its Dispatch project's key"
	causePrivateController  = "a controller of a private project its writer does not see"
	causeControllerOfKey    = "a controller whose token spells its project's key, whose daemon reported another token"
	causeOtherPartUnread    = "a workflow role whose token's project part is not its issue's project's key, whose daemon reported no token"
	causeIssueNotHeldUnread = "a role of an issue Dispatch does not hold, in a project whose settings name no daemon"
	causeOwnRoleUnread      = "a role the deployment defines, in a project whose settings name no daemon"
)

var unheldRoleCauses = []string{
	causeNewestAnswers, causeNoEntryAnswering, causeNoEntryNotAnswer, causeNewestNotAnswering,
	causeRegistryDown, causeController, causeNoLegionRole, causeConnectedOnly, causeOperatorHold,
	causeControllerHold, causeExitSuspended, causeHoldOfNoDaemon, causeMisspeltRole,
	causeIssueNotHeld, causeProjectNotHeld, causeOwnRoleClaimed, causePrivateUnseen, causePrivateSeen,
	causeOtherProjectPart, causeRegistryDownHanded, causeDaemonTokenNotKey, causeControllerOfToken,
	causePrivateController, causeControllerOfKey, causeOtherPartUnread, causeIssueNotHeldUnread,
	causeOwnRoleUnread,
}

// The outcomes of a role route no live session holds.
const (
	// toNewestSession is the target for a role whose newest entry's project answers: that
	// session, which the listener hands the send to its daemon for, and no publish.
	toNewestSession = "sent to the newest session"
	// keptForTheRole is the send kept on the role's topic: one publish, kept, the attempt queued
	// with no session and the kept copy's envelope.
	keptForTheRole = "kept for the role"
	// failedAtTheRole is the failure the row names, recorded with no session, and nothing
	// published or sent.
	failedAtTheRole = "failed"
	// handedOffAtThePublish is the send kept on the role's topic that the listener handed to the
	// daemon of the role's newest stopped agent: one publish, the attempt sent to that session with
	// the publish's envelope, and that session's reply taken.
	handedOffAtThePublish = "handed to the newest session at the publish"
)

// heldClaimState is a state document of TEST's daemon (legionStateOf) whose issue TEST-1 has its
// reviewer's claim in state, held by hold where hold is not empty, as the daemon's claim view
// writes it (ClaimView.Hold, absent for no hold).
func heldClaimState(state, hold string) string {
	claim := `{"state":"` + state + `"}`
	if hold != "" {
		claim = `{"state":"` + state + `","hold":"` + hold + `"}`
	}
	return legionStateOf("TEST", `"TEST-1":{"key":"TEST-1","phase":"reviewing","workers":{"reviewer":{"claim":`+claim+`}}}`)
}

// legionStateNaming is a state document of TEST's daemon (legionStateOf) whose settings name
// legionProject as the daemon's own project, the setting whose token the daemon spells each of its
// role tokens with, and whose issue TEST-1 has a working reviewer.
func legionStateNaming(legionProject string) string {
	return fmt.Sprintf(`{"daemon":{"project":"TEST","stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
		"settings":{"dispatch_url":"http://dispatch.internal.example","project":%q},
		"issues":{"TEST-1":{"key":"TEST-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"working"}}}}}}`, legionProject)
}

// TestARoleMentionWithNoHolderIsKeptAndHandedToLegion is the inventory of what a comment's mention
// and a targeted message do with a role no live session holds (unheldRoleTarget). A Legion
// workflow role whose newest registry entry's project answers goes to that entry's session. Every
// other workflow role - no entry whether or not the role read says its project answers, a newest
// entry whose project does not answer, a registry read that does not answer - and a project
// controller's role, which is read from no registry, are kept for the role: Dispatch publishes each
// through the listener's publish route on the role's topic, from dispatch and naming the post it
// delivers, which the listener keeps on the role's kept lane and hands to Legion as the role's
// wake, and records the attempt queued, naming no session, no error and the kept copy's envelope,
// with no resolve error. A publish the listener hands to the daemon of the role's newest stopped
// agent instead, naming that agent's session as its recipient - the registry read before it did not
// answer, and the role's project answers - records that session, sent, with the publish's
// envelope, and that session's reply to each attempt is taken. A role that is no Legion role keeps
// the listener's no-holder answer.
//
// A role of a private project the post's writer does not see keeps the listener's no-holder
// answer before anything of the role is read: no registry read, no read of the claim's hold - the
// project's daemon holds the claim at a person's request, so a read of it would fail the attempt
// with that reason instead - and no publish. A role's project is its issue's, and a controller's
// the project whose key its token spells where no daemon's settings name it. A writer who sees the
// project is kept as any other.
//
// A keep is only for a role of Legion's that Dispatch holds (keptForRole), and Dispatch checks
// that only in a project whose settings name a Legion daemon (spec R3): there a misspelt role of
// an issue Dispatch holds whose daemon recorded no claim of it, a token whose project part is not
// the Legion project token of its issue's project, and a role of an issue Dispatch does not hold
// each fail at once with the listener's no-holder answer and publish nothing, and a role the
// deployment defines is kept once the daemon recorded a claim of it on the issue. A project whose
// settings name no daemon gets no such check, as it gets no claim or hold read: a role of an issue
// Dispatch does not hold and a role the deployment defines are kept there, and the end-of-hour
// text tells the writer. A controller of a project Dispatch does not hold fails at once. A
// project's Legion token is the token of its daemon's own project setting, which need not be its
// Dispatch project's key, else, while its daemon reported none, the key lower-cased: a role and a
// controller whose token is that daemon's are kept, and a controller whose token its key spells is
// not kept once the daemon reported another token.
// A keep reads who holds the role's claim from the daemon's state as Dispatch's whole read records
// it (legion.ReadClaimRecord): a claim an operator or a controller holds fails with the hold's
// reason and publishes nothing, since only that holder's resume starts its agent; a claim whose
// hold was lifted and that its own exit suspended, and a hold an earlier daemon left in a project
// that names no daemon now, are kept. A connected-only send asks for a running session, which no
// keep gives, so it fails with the listener's no-holder answer and publishes nothing.
//
// The stand-in listener (stoppedAgentListener) holds two stopped planner sessions of
// legion-test-test-1-planner and no entry for legion-test-test-1-reviewer, and each row reads its
// registry as the row's cause says. Each row's Dispatch holds the project TEST and its issue
// TEST-1, and no other but in the rows of a private project, whose Dispatch holds PRIV and its
// issue PRIV-1 too, PRIV private and owned by bob, whom no other person is. Alice writes each
// row's message and comment but where the row names another writer. The daemon's state is served
// by a stand-in daemon and recorded through the intake's own whole read (fakeLegionDaemon). No
// route makes a connected-only send to a role, so that row sends the role's resolved target as a
// connected-only send directly.
func TestARoleMentionWithNoHolderIsKeptAndHandedToLegion(t *testing.T) {
	t.Parallel()
	const controllerRole = "legion-test-controller"
	// privateRole is PRIV-1's reviewer, a role of the project PRIV, which the private rows make
	// private.
	const privateRole = "legion-priv-priv-1-reviewer"
	type row struct {
		cause                      string
		role                       string
		notAnswering, registryDown bool
		connectedOnly              bool
		// handsOff has the listener hand each role publish to the daemon of the role's newest
		// stopped agent (stoppedAgentListener.handOffPublishes).
		handsOff bool
		// daemon records the daemon's state for the issue the role names before the sends, nil for
		// a project that names no daemon.
		daemon func(t *testing.T, handler http.Handler, database *store.Store)
		// private files PRIV-1 before the sends and makes PRIV private, owned by bob, with its
		// daemon holding PRIV-1's reviewer claim by privateHold where that is not empty.
		private     bool
		privateHold string
		// writer is who writes the message and the comment: alice where it is empty.
		writer string
		want   string
		// failure is the failure a failedAtTheRole row records.
		failure string
		// readsRegistry says the role's registry entries are read.
		readsRegistry bool
	}
	operatorHolds := "The daemon suspended the agent of role:" + unregisteredRole +
		" at a person's request, and resumes it only at a person's request. The Dispatch server sent nothing."
	controllerHolds := "The daemon suspended the agent of role:" + unregisteredRole +
		" at the controller's request, and resumes it only at the request of the controller or of a person." +
		" The Dispatch server sent nothing."
	// held names TEST's daemon and reads each of its claims of the reviewer in turn, as the
	// daemon's state route serves it, through a whole read.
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
	// daemon's own project (legionStateNaming), through a whole read.
	naming := func(legionProject string) func(*testing.T, http.Handler, *store.Store) {
		return func(t *testing.T, handler http.Handler, database *store.Store) {
			newFakeLegionDaemon(t, handler, "TEST").read(t, database, legionStateNaming(legionProject))
		}
	}
	rows := []row{
		{cause: causeNewestAnswers, role: registeredRole, want: toNewestSession, readsRegistry: true},
		{cause: causeNoEntryAnswering, role: unregisteredRole, want: keptForTheRole, readsRegistry: true},
		{cause: causeNoEntryNotAnswer, role: unregisteredRole, notAnswering: true, want: keptForTheRole, readsRegistry: true},
		{cause: causeNewestNotAnswering, role: registeredRole, notAnswering: true, want: keptForTheRole, readsRegistry: true},
		{cause: causeRegistryDown, role: registeredRole, registryDown: true, want: keptForTheRole, readsRegistry: true},
		{cause: causeController, role: controllerRole, want: keptForTheRole},
		{cause: causeNoLegionRole, role: "reviewer", want: failedAtTheRole, failure: "no holder for role reviewer"},
		{
			cause: causeConnectedOnly, role: registeredRole, notAnswering: true, connectedOnly: true,
			want: failedAtTheRole, failure: "no holder for role " + registeredRole, readsRegistry: true,
		},
		{
			cause: causeOperatorHold, role: unregisteredRole, daemon: held(claim{"suspended", "operator"}),
			want: failedAtTheRole, failure: operatorHolds, readsRegistry: true,
		},
		{
			cause: causeControllerHold, role: unregisteredRole, daemon: held(claim{"suspended", "controller"}),
			want: failedAtTheRole, failure: controllerHolds, readsRegistry: true,
		},
		{
			cause: causeExitSuspended, role: unregisteredRole, daemon: held(claim{"suspended", "operator"}, claim{"suspended", ""}),
			want: keptForTheRole, readsRegistry: true,
		},
		{
			cause: causeHoldOfNoDaemon, role: unregisteredRole,
			daemon: func(t *testing.T, handler http.Handler, database *store.Store) {
				held(claim{"suspended", "operator"})(t, handler, database)
				if removed := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/TEST/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
					t.Fatalf("remove TEST's daemon: status=%d body=%s, want 204", removed.Code, removed.Body.String())
				}
			},
			want: keptForTheRole, readsRegistry: true,
		},
		{
			cause: causeMisspeltRole, role: "legion-test-test-1-architec", daemon: held(claim{"working", ""}),
			want: failedAtTheRole, failure: "no holder for role legion-test-test-1-architec", readsRegistry: true,
		},
		{
			cause: causeIssueNotHeld, role: "legion-test-test-9-reviewer", daemon: held(claim{"working", ""}),
			want: failedAtTheRole, failure: "no holder for role legion-test-test-9-reviewer", readsRegistry: true,
		},
		{cause: causeIssueNotHeldUnread, role: "legion-test-test-9-reviewer", want: keptForTheRole, readsRegistry: true},
		{cause: causeOwnRoleUnread, role: "legion-test-test-1-checker", want: keptForTheRole, readsRegistry: true},
		{
			cause: causeProjectNotHeld, role: "legion-acme-controller",
			want: failedAtTheRole, failure: "no holder for role legion-acme-controller",
		},
		{
			cause: causeOwnRoleClaimed, role: "legion-test-test-1-checker",
			daemon: func(t *testing.T, handler http.Handler, database *store.Store) {
				newFakeLegionDaemon(t, handler, "TEST").read(t, database, legionStateOf("TEST",
					`"TEST-1":{"key":"TEST-1","phase":"step","stepRole":"checker","workers":{"checker":{"claim":{"state":"idle"}}}}`))
			},
			want: keptForTheRole, readsRegistry: true,
		},
		{
			cause: causePrivateUnseen, role: privateRole, private: true, privateHold: "operator",
			want: failedAtTheRole, failure: "no holder for role " + privateRole,
		},
		{cause: causePrivateSeen, role: privateRole, private: true, writer: "bob", want: keptForTheRole, readsRegistry: true},
		{
			cause: causeOtherProjectPart, role: "legion-tes-test-1-reviewer", daemon: naming("test"),
			want: failedAtTheRole, failure: "no holder for role legion-tes-test-1-reviewer", readsRegistry: true,
		},
		{
			cause: causeOtherPartUnread, role: "legion-tes-test-1-reviewer", daemon: held(claim{"working", ""}),
			want: failedAtTheRole, failure: "no holder for role legion-tes-test-1-reviewer", readsRegistry: true,
		},
		{
			cause: causeRegistryDownHanded, role: registeredRole, registryDown: true, handsOff: true,
			want: handedOffAtThePublish, readsRegistry: true,
		},
		{cause: causeDaemonTokenNotKey, role: "legion-e2elegion-test-1-reviewer", daemon: naming("e2e-legion"), want: keptForTheRole, readsRegistry: true},
		{cause: causeControllerOfToken, role: "legion-e2elegion-controller", daemon: naming("e2e-legion"), want: keptForTheRole},
		{
			cause: causePrivateController, role: "legion-priv-controller", private: true,
			want: failedAtTheRole, failure: "no holder for role legion-priv-controller",
		},
		{
			cause: causeControllerOfKey, role: controllerRole, daemon: naming("zed-lab"),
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
			listener.notAnswering.Store(r.notAnswering)
			listener.registryDown.Store(r.registryDown)
			listener.handOffPublishes.Store(r.handsOff)
			if r.connectedOnly {
				// No route of the API makes a connected-only send to a role: only a person's own
				// issue-less switch asks for one (isSessionSwitch), and an issue-less message names a
				// session. So the row takes the target the route resolves to and sends it as such a
				// send would be sent (sendResolvedDelivery), which every message's attempt goes
				// through.
				handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
				createInteractionIssue(t, handler, "TEST", "A role nobody holds", "before")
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
				if published, reads := listener.published(), listener.roleRegistryReads(); len(published) != 0 || len(reads) == 0 {
					t.Fatalf("the listener took publishes %#v and registry reads %v, want no publish and the role's registry read", published, reads)
				}
				return
			}
			handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL})
			issue := createInteractionIssue(t, handler, "TEST", "A role nobody holds", "before")
			if issue.Key != "TEST-1" {
				t.Fatalf("the issue is %s, want TEST-1, the issue the stand-in's role tokens name", issue.Key)
			}
			if r.daemon != nil {
				r.daemon(t, handler, database)
			}
			if r.private {
				if private := createInteractionIssue(t, handler, privateTestProject, "A private role nobody holds", "before"); private.Key != "PRIV-1" {
					t.Fatalf("the private issue is %s, want PRIV-1, the issue %s names", private.Key, privateRole)
				}
				if r.privateHold != "" {
					newFakeLegionDaemon(t, handler, privateTestProject).read(t, database, legionStateOf(privateTestProject,
						`"PRIV-1":{"key":"PRIV-1","phase":"reviewing","workers":{"reviewer":{"claim":{"state":"suspended","hold":"`+r.privateHold+`"}}}}`))
				}
				seedExec(t, database, "bob, a full member", `insert into people (email, member_kind) values ('bob', 'full')
					on conflict (email) do update set member_kind = excluded.member_kind`)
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
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatalf("commit the access writes: %v", err)
				}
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
				if r.handsOff {
					return "handed-off-publish-" + strconv.Itoa(index+1)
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
			case toNewestSession:
				if attempt.State != model.DeliveryStateSent || attempt.SessionID != stoppedNewest || attempt.Error != nil {
					t.Fatalf("the role message's attempt = %#v (error %q), want it sent to the newest session %s", attempt, deref(attempt.Error), stoppedNewest)
				}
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
				case toNewestSession:
					if mention.State != model.DeliveryStateSent || deref(mention.SessionID) != stoppedNewest || mention.Error != nil {
						t.Fatalf("the role mention's attempt = %#v (error %q), want it sent to the newest session %s", mention, deref(mention.Error), stoppedNewest)
					}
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
			case toNewestSession:
				if len(sent) != 2 || sent[0] != stoppedNewest || sent[1] != stoppedNewest || len(took) != 0 {
					t.Fatalf("the listener took sends %v and publishes %#v, want the message and the mention sent to %s and nothing published",
						sent, took, stoppedNewest)
				}
			case keptForTheRole, handedOffAtThePublish:
				if len(sent) != 0 {
					t.Fatalf("the listener took sends %v, want none: the role is published for, not sent to a session", sent)
				}
			case failedAtTheRole:
				if len(sent) != 0 || len(took) != 0 {
					t.Fatalf("the listener took sends %v and publishes %#v, want none", sent, took)
				}
			}
			reads := listener.roleRegistryReads()
			if !r.readsRegistry && len(reads) != 0 {
				t.Fatalf("the registry was read for roles %v, want no read for %s", reads, r.role)
			}
			if r.readsRegistry && (len(reads) == 0 || slices.ContainsFunc(reads, func(read string) bool { return read != r.role })) {
				t.Fatalf("the registry was read for roles %v, want reads of %s alone", reads, r.role)
			}
		})
	}
}

// TestARoleOfAProjectItsWriterMayNotReachKeepsTheNoHolderAnswer is who may reach a role no live
// session holds (writerSeesProject): the post's author sees the role's project, or the post is in
// that project. Each case resolves a role of no registry entry, which every writer that may reach
// it keeps for the role, and judges the answer and the registry read.
//
// A restricted member sees a public project only where the project lists it, so carol, listed on
// PRIV alone, gets the listener's no-holder answer for a role of the public TEST from a post on
// PRIV-1, with no registry read; alice, a full member, keeps it. A job's session that records no
// person sees only the public projects, and still keeps a role of the private PRIV from a post on
// PRIV-1, or on PRIV-1's document, since the write's own check let it write there, and gets the
// no-holder answer for that role from a post on the public TEST-1. With the post's own project
// taken away the job's rows fail, and with the read of what the author sees taken away carol's row
// fails.
func TestARoleOfAProjectItsWriterMayNotReachKeepsTheNoHolderAnswer(t *testing.T) {
	t.Parallel()
	const privateRole = "legion-priv-priv-1-reviewer"
	job := model.Actor{Kind: "session", ID: "job-session-of-no-person"}
	carol := model.Actor{Kind: "user", ID: "carol@example.com"}
	alice := model.Actor{Kind: "user", ID: "alice"}
	listener := newStoppedAgentListener(t)
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	if issue := createInteractionIssue(t, handler, "TEST", "A role nobody holds", "before"); issue.Key != "TEST-1" {
		t.Fatalf("the issue is %s, want TEST-1, the issue the stand-in's role tokens name", issue.Key)
	}
	private := createInteractionIssue(t, handler, privateTestProject, "A private role nobody holds", "before")
	if private.Key != "PRIV-1" {
		t.Fatalf("the private issue is %s, want PRIV-1, the issue %s names", private.Key, privateRole)
	}
	seedExec(t, database, "bob, a full member, and carol, a restricted one", `insert into people (email, member_kind)
		values ('bob', 'full'), ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, carol.ID)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, privateTestProject, "bob", alice); err != nil {
		t.Fatalf("give %s to bob: %v", privateTestProject, err)
	}
	if _, _, err := access.SetVisibility(t.Context(), tx, deps.Events, privateTestProject, model.ProjectPrivate, alice); err != nil {
		t.Fatalf("make %s private: %v", privateTestProject, err)
	}
	if _, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, privateTestProject, access.PrincipalPerson, carol.ID, alice); err != nil {
		t.Fatalf("list carol on %s: %v", privateTestProject, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
	onIssue := func(key string) *string { return &key }
	for _, tc := range []struct {
		name   string
		writer postWriter
		role   string
		kept   bool
	}{
		{"a restricted member, from a post on the project that lists it, for a role of a public project it is not listed on",
			postWriter{author: carol, issueKey: onIssue("PRIV-1")}, unregisteredRole, false},
		{"a full member, for a role of a public project", postWriter{author: alice, issueKey: onIssue("TEST-1")}, unregisteredRole, true},
		{"a job's session of no person, from a post on the private project's issue, for a role of that project",
			postWriter{author: job, issueKey: onIssue("PRIV-1")}, privateRole, true},
		{"a job's session of no person, from a post on the private project's document, for a role of that project",
			postWriter{author: job, artifactID: &private.PrimaryArtifactID}, privateRole, true},
		{"a job's session of no person, from a post on a public project's issue, for a role of the private project",
			postWriter{author: job, issueKey: onIssue("TEST-1")}, privateRole, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(listener.roleRegistryReads())
			found := served.resolveDeliveryTarget(t.Context(), tc.writer, model.Route{Kind: "role", ID: tc.role}, "aside")
			reads := listener.roleRegistryReads()[before:]
			if tc.kept {
				if found.redirect == nil || found.redirect.keepForRole != tc.role || found.resolveError != "" {
					t.Fatalf("the role resolves to %+v, want it kept for %s", found, tc.role)
				}
				if len(reads) != 1 || reads[0] != tc.role {
					t.Fatalf("the registry was read for roles %v, want one read of %s", reads, tc.role)
				}
				return
			}
			if found.redirect != nil || found.resolveError != "no holder for role "+tc.role {
				t.Fatalf("the role resolves to %+v, want the listener's no-holder answer for %s", found, tc.role)
			}
			if len(reads) != 0 {
				t.Fatalf("the registry was read for roles %v, want no read before the writer's reach is judged", reads)
			}
		})
	}
}
