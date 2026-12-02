package api

import (
	"net/http"
	"slices"
	"strconv"
	"testing"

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
)

var unheldRoleCauses = []string{
	causeNewestAnswers, causeNoEntryAnswering, causeNoEntryNotAnswer, causeNewestNotAnswering,
	causeRegistryDown, causeController, causeNoLegionRole, causeConnectedOnly, causeOperatorHold,
	causeControllerHold, causeExitSuspended, causeHoldOfNoDaemon, causeMisspeltRole,
	causeIssueNotHeld, causeProjectNotHeld, causeOwnRoleClaimed,
}

// The outcomes of a role route no live session holds.
const (
	// toNewestSession is #6218's target for a role whose newest entry's project answers: that
	// session, which the listener hands the send to its daemon for, and no publish.
	toNewestSession = "sent to the newest session"
	// keptForTheRole is the send kept on the role's topic: one publish, kept, the attempt queued
	// with no session and the kept copy's envelope.
	keptForTheRole = "kept for the role"
	// failedAtTheRole is the failure the row names, recorded with no session, and nothing
	// published or sent.
	failedAtTheRole = "failed"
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

// TestARoleMentionWithNoHolderIsKeptAndHandedToLegion is the inventory of what a comment's mention
// and a targeted message do with a role no live session holds (unheldRoleTarget). A Legion
// workflow role whose newest registry entry's project answers goes to that entry's session, as
// cybermonklabs/legion#6218 sends it. Every other workflow role - no entry whether or not the role
// read says its project answers, a newest entry whose project does not answer, a registry read
// that does not answer - and a project controller's role, which is read from no registry, are kept
// for the role: Dispatch publishes each through the listener's publish route on the role's topic,
// from dispatch and naming the post it delivers, which the listener keeps on the role's kept lane
// and hands to Legion as the role's wake, and records the attempt queued, naming no session, no
// error and the kept copy's envelope, with no resolve error. A role that is no Legion role keeps
// the listener's no-holder answer.
//
// A keep is only for a role of Legion's that Dispatch holds (keptForRole). A misspelt role of an
// issue Dispatch holds whose daemon recorded no claim of it, a role of an issue Dispatch does not
// hold, and a controller of a project Dispatch does not hold each fail at once with the listener's
// no-holder answer and publish nothing; a role the deployment defines is kept once the daemon
// recorded a claim of it on the issue. A keep reads who holds the role's claim from the daemon's
// state as Dispatch's whole read records it (legion.ReadClaimRecord): a claim an operator or a
// controller holds fails with the hold's reason and publishes nothing, since only that holder's
// resume starts its agent; a claim whose hold was lifted and that its own exit suspended, and a
// hold an earlier daemon left in a project that names no daemon now, are kept. A connected-only
// send asks for a running session, which no keep gives, so it fails with the listener's no-holder
// answer and publishes nothing.
//
// The stand-in listener (stoppedAgentListener) holds two stopped planner sessions of
// legion-test-test-1-planner and no entry for legion-test-test-1-reviewer, and each row reads its
// registry as the row's cause says. Each row's Dispatch holds the project TEST and its issue
// TEST-1, and no other. The daemon's state is served by a stand-in daemon and recorded through the
// intake's own whole read (fakeLegionDaemon). No route makes a connected-only send to a role, so
// that row sends the role's resolved target as a connected-only send directly.
func TestARoleMentionWithNoHolderIsKeptAndHandedToLegion(t *testing.T) {
	t.Parallel()
	const controllerRole = "legion-test-controller"
	type row struct {
		cause                      string
		role                       string
		notAnswering, registryDown bool
		connectedOnly              bool
		// daemon records the daemon's state for the issue the role names before the sends, nil for
		// a project that names no daemon.
		daemon func(t *testing.T, handler http.Handler, database *store.Store)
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
			cause: causeIssueNotHeld, role: "legion-test-test-9-reviewer",
			want: failedAtTheRole, failure: "no holder for role legion-test-test-9-reviewer", readsRegistry: true,
		},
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
			if r.connectedOnly {
				// No route of the API makes a connected-only send to a role: only a person's own
				// issue-less switch asks for one (isSessionSwitch), and an issue-less message names a
				// session. So the row takes the target the route resolves to and sends it as such a
				// send would be sent (sendResolvedDelivery), which every message's attempt goes
				// through.
				handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
				createInteractionIssue(t, handler, "TEST", "A role nobody holds", "before")
				roleTarget := "role:" + r.role
				found := served.resolveDeliveryTarget(t.Context(), model.Route{Kind: "role", ID: r.role}, "aside")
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
			handler, database := newTargetedMessageHandler(t, listener.URL)
			issue := createInteractionIssue(t, handler, "TEST", "A role nobody holds", "before")
			if issue.Key != "TEST-1" {
				t.Fatalf("the issue is %s, want TEST-1, the issue the stand-in's role tokens name", issue.Key)
			}
			if r.daemon != nil {
				r.daemon(t, handler, database)
			}
			roleTarget := "role:" + r.role
			roleTopic := "notifications.role." + r.role

			// kept checks the publish of the post, the index-th the listener took, and answers the
			// envelope of the copy it kept.
			kept := func(what string, index int, kind, id string) string {
				t.Helper()
				published := listener.published()
				if len(published) != index+1 {
					t.Fatalf("%s: the listener took publishes %#v, want %d", what, published, index+1)
				}
				got := published[index]
				if post, _ := got["dispatch_post"].(map[string]any); got["topic"] != roleTopic || got["keep"] != true ||
					got["source"] != "dispatch" || post["kind"] != kind || post["id"] != id {
					t.Fatalf("%s: publish %#v, want it kept on %s, from dispatch, naming the %s %s", what, got, roleTopic, kind, id)
				}
				return "kept-" + strconv.Itoa(index+1)
			}

			message := createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": "Who holds this?", "target": roleTarget, "delivery": "aside", "connected_only": r.connectedOnly,
			}, "alice")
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
				envelope := kept("the role message", 0, "message", message.ID)
				if attempt.State != model.DeliveryStateQueued || attempt.SessionID != "" || attempt.Error != nil ||
					attempt.EnvelopeID == nil || *attempt.EnvelopeID != envelope {
					t.Fatalf("the role message's attempt = %#v (error %q), want it queued for the role with no session and the kept copy's envelope %s",
						attempt, deref(attempt.Error), envelope)
				}
			case failedAtTheRole:
				if attempt.State != model.DeliveryStateFailed || attempt.SessionID != "" || deref(attempt.Error) != r.failure || attempt.EnvelopeID != nil {
					t.Fatalf("the role message's attempt = %#v (error %q), want it failed %q with no session", attempt, deref(attempt.Error), r.failure)
				}
			}

			if !r.connectedOnly {
				comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
					"body": "Can the role explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": roleTarget}},
				}))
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
					envelope := kept("the role mention", 1, "comment", comment.ID)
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
				}
			}

			sent, published := listener.sent(), listener.published()
			switch r.want {
			case toNewestSession:
				if len(sent) != 2 || sent[0] != stoppedNewest || sent[1] != stoppedNewest || len(published) != 0 {
					t.Fatalf("the listener took sends %v and publishes %#v, want the message and the mention sent to %s and nothing published",
						sent, published, stoppedNewest)
				}
			case keptForTheRole:
				if len(sent) != 0 {
					t.Fatalf("the listener took sends %v, want none: the role is kept, not sent to a session", sent)
				}
			case failedAtTheRole:
				if len(sent) != 0 || len(published) != 0 {
					t.Fatalf("the listener took sends %v and publishes %#v, want none", sent, published)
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
