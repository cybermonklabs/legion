// unreadable_rows_test.go holds every write route that shares a worker with a /api/v2 route, on
// both versions, to one rule: a caller who may not read a row's project learns nothing of the row.
// The same request, sent for an id no row holds and for a row of a private project its caller may
// not read, each named by its whole id, answers the same status, code and body. The rows it writes
// to are unreadable_rows_seeds_test.go's. The rig, the callers and the seeding helpers are
// private_project_writes_test.go's, private_project_document_credentials_test.go's,
// capability_check_test.go's and project_scope_test.go's.
package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds: each write route that
// shares a worker with a /api/v2 route, and each /api/v2 route that shares it, answers a caller who
// may not read a row's project for that row exactly as it answers the same request for an id no
// row holds. Four callers are the unlisted person, a full member whom the private project's access
// list does not name: at a browser; by a personal token, which names no project; by a broker token
// that names the private project, whose list covers the project while its person still may not
// read it; and by a delegated token of the private project, whose person is the unlisted person
// too. The fifth is a restricted member whom no access list names, by a broker token that names
// the public project: its list covers that project (access.CredentialCovers) while its person,
// being no full member and not on the list, may not read it. The sixth is the same member by a
// broker token that names the private project, another project than its rows' public one: both
// its answers are the gate's 403 PROJECT_SCOPE naming that project. Each request is one the route
// takes for a row its caller may write, a valid body, the session named in actor where a personal
// token must name one and an If-Match naming the comment body's ETag. Each row, a comment, a
// suggestion, a resolved comment, a message, a check result, a result on a public issue recorded
// against another issue's check, a question and an approval request, is seeded by the route that
// makes it, as the private project's owner, one row for each write in each project, before the
// private project turns private: the first four callers write to the private project's rows, and
// the restricted member's two tokens to the public project's. Each request names its row by its
// whole id, never a prefix, which the prefix layer would resolve on a read already limited to what
// the caller reads.
//
// The id no row holds answers the version's own not-found to a credential that names no project:
// 404 NOT_FOUND on /api/v1 (404 RESULT_NOT_FOUND for a result), never a code only /api/v2 declares,
// and on /api/v2 the object's own (COMMENT_NOT_FOUND, MESSAGE_NOT_FOUND, ASK_NOT_FOUND,
// RESULT_NOT_FOUND). It answers each broker token 403 PROJECT_SCOPE naming the project it names,
// but for POST /api/v1/asks/{id}/answer, /decline and PUT /api/v1/asks/{id}/asked-of, whose person
// scope refuses such a token first, 403 OAUTH_SCOPE_REQUIRED. It answers the delegated token the
// delegation's 403 DELEGATION_ONLY_TOKEN: the write that does not resolve within the delegated
// project on the two routes the delegation admits, the comment's resolve and PUT
// /api/v2/comments/{id}/state, and the route the delegation does not admit on every other
// (missingAnswer). The row answers the same status and body. The one part of a body read apart is
// the id itself, which a /api/v2 not-found names ("no comment has the id <id>"): the missing id is
// read as the row's in that answer before the two are compared.
//
// The project gate refuses a token that names the row's project, and whose person may not read
// it, before the body is decoded, so each of the three tokens also sends each route a body the
// decoder refuses, for the id no row holds and for the row: both answer the gate's refusal, as
// the valid request's pair does. A caller who reads the row is not answered as missing for the
// same valid request: the project's owner at a browser for the private project's rows, and for
// the public project's a full member's broker token that names that project, which reads it as
// every full member reads a public project, or the owner at a browser on the three /api/v1 routes
// whose person scope refuses that token whatever its row.
//
// Beside the routes' cases stand these. A hidden row already in a state a reader is refused a
// write for, an ask resolved or answered already, and so no longer open, and a result retracted
// already, answers the unlisted person at a browser and by a personal token as an id no row holds
// too, since the row's read comes before every rule over its state; so does a request a reader
// would be refused for its body or the row's state (a blank reason or body, a thread opened when
// it is open, a resolve of a suggestion accepted already), and an answer of a question answered
// already by the unlisted person's approve-only token and by its personal token without the
// approve scope; and so does a keyed write the unlisted person made while it read the project,
// repeated under its key once it reads it no longer, which the key does not replay. A result is
// read only by whoever reads both its own issue's project and its check's project, so a result
// recorded on a private issue against a public issue's check answers the unlisted person, at a
// browser and by a personal token, as a result that does not exist, 404 RESULT_NOT_FOUND on both
// versions, while the owner, who reads both projects, retracts it. A session that neither
// recorded a result nor holds its issue's claim, over the shared agent token, which lists no
// project, is refused the retraction of a result it reads, 403 RETRACTION_FORBIDDEN, and is
// answered that of a result it may not read (one recorded on a public issue against the private
// project's check, or one of the private project retracted already) as
// one of a result that does not exist. The owner's approve-only token reads as its person: it
// answers the private project's approval request on both versions, with no Idempotency-Key and
// under one, and is refused its resolve, on both, as it is an id no row holds. Every other
// credential is held to its own read (access.Resolve): the owner's box sign-in, the owner's pod's
// token and the owner's personal token list no project, so they write the private project's rows
// as an id no row holds, and the owner's pod's token that lists the project reads its rows. A row
// of no project, a direct message and a comment and an ask on an agent's conversation file, is
// read by whom its conversation's rule admits (access.MessageClause, access.ItemOwnerClause): the
// unlisted person, the owner at a browser, a party of the direct message and each row's author are
// refused it, and each row's session reads it by its own token. That rule is not a party's
// membership: a third full member reads the rows of a session that wrote in the public project
// alone and that a person who sees no private project proved, and a party is refused a direct
// message to a session whose person sees the private project that the party does not.
//
// The shared agent token and a service-account token of the bare issuer, which act as no person
// and list no project, read the public projects alone: each comment, message and ask write of the
// private project answers them as an id no row holds. A token that names a result's own public
// project and not its check's private project is refused its retraction 403 PROJECT_SCOPE, as an
// id no row holds is, also for a body the decoder refuses. A short id names only rows the caller
// reads: one that a readable row and a row of no project hidden from the unlisted person share
// answers as the readable row's whole id, and one only the hidden row carries as one no row
// carries.
func TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	// newPrivateProjectRig's rig on a verifier that serves the delegated token too, as Dispatch's
	// does (serveDelegationForTest), and with a stand-in Envoy listener for which matrixRecipient is
	// live, so a person's direct message to that session is sent as Dispatch sends one
	// (createAgentMessage). It verifies the service-account tokens of one bare issuer, as
	// capability_matrix_test.go's service-token class is built, and lists no project repository
	// reader, so such a token is served on every route (servesServiceToken).
	issuer := newServiceTokenIssuer(t)
	rig := &privateProjectRig{brokerTokenRig: newBrokerTokenRigOn(t, testServerOptions{envoyURL: matrixMessagesListener(t, nil).URL, oidc: issuer.verifier(t)}, serveDelegationForTest),
		caller: newBrokerCaller(t)}
	for _, project := range []string{brokerTestProject, privateTestProject} {
		requireTaken(t, "create project "+project, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, unreadableRowRestricted, string(model.MemberRestricted), "")

	// Each write's rows, and each group of writes beside the table's with its rows, seeded while
	// the private project is still public (unreadable_rows_seeds_test.go).
	seeds := &unreadableRowSeeds{t: t, rig: rig}
	private, public := seeds.place(privateTestProject), seeds.place(brokerTestProject)
	writes := seeds.routeWrites()
	rows := seeds.rows(writes, private, public)
	storedWrites, storedRows := seeds.stored(private)
	reverseWrites, reverseRows := seeds.reverse(private, public)
	approveWrites, approveRows := seeds.approve(private)
	orderWrites, orderRows := seeds.order(private)
	answeredWrites, answeredRows := seeds.answered(private)
	keyedWrites, keyedRows, keys := seeds.keyed(private)
	keyedApproveWrites, keyedApproveRows := seeds.keyedApprove(private)
	sharedWrites, sharedRows := seeds.shared(public)
	sharedHiddenWrites, sharedHiddenRows := seeds.sharedHidden(private)
	file := seeds.fileOf(unreadableRowConversation)
	noProjectWrites, noProjectRows := seeds.noProject(private, file)
	controlWrites, controlRows := seeds.control(private, file)
	seeds.sessions()
	admittedWrites, admittedRows := seeds.admitted(private)
	refusedPartyWrites, refusedPartyRows, refusedPartyControl, refusedPartyControlRow := seeds.refusedParty(private)
	shortWrites := seeds.short(public, file)
	rig.makePrivate(t)

	personal := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	scoped := rig.namingTokenOf(unlistedPerson)
	// The broker's registered-session delegation of the private project, as capabilityTwins'
	// delegated class is built, acting for the unlisted person: its subject is the session it
	// proves, and its act the Legion daemon of the one project it names.
	const delegatedToken = "the unlisted person's delegated token of the private project"
	delegated := personScopedTokenAnswer(rig.caller.jkt)
	delegated.Person, delegated.Subject, delegated.Scope = unlistedPerson, brokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = ciphertoken.ProjectScopeDelegated, []string{privateTestProject}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + privateTestProject}
	rig.broker.Says(delegatedToken, delegated)
	// Two broker tokens that name the public project, as liveNamedToken names it: the restricted
	// member's, and a full member's, the unlisted person's, who reads the public project.
	namingPublic := func(token, person string) string {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Person = person
		rig.broker.Says(token, answer)
		return token
	}
	restricted := namingPublic("the restricted member's broker token naming the public project", unreadableRowRestricted)
	full := namingPublic("the unlisted person's broker token naming the public project", unlistedPerson)
	// The restricted member's broker token that names the private project (namingTokenOf): a project
	// other than the public project whose rows it writes, which its access list does not name.
	restrictedPrivate := rig.namingTokenOf(unreadableRowRestricted)
	// The owner's box sign-in (signInApproveAnswer) and the owner's pod's token, whose lists name no
	// project, and the owner's pod's token that lists the private project: each a person-scope
	// broker token whose read is its own list's (access.Resolve), not its person's.
	const boxToken, podToken, listingPodToken = "the owner's box sign-in", "the owner's pod's token", "the owner's pod's token listing the private project"
	rig.broker.Says(boxToken, signInApproveAnswer(rig.caller.jkt))
	pod := personScopedTokenAnswer(rig.caller.jkt)
	pod.PersonPod = true
	rig.broker.Says(podToken, pod)
	listingPod := pod
	listingPod.Projects = []string{privateTestProject}
	rig.broker.Says(listingPodToken, listingPod)
	ownerPersonal := mintPersonalToken(t, rig.handler, brokerTestPerson, "the owner's personal token", nil).Token
	presenting := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return rig.caller.presenting(t, method, path, token, body)
		}
	}
	bearer := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return brokerRequest(t, method, path, body, "Bearer "+token, "")
		}
	}
	browser := unreadableRowCaller{name: "the unlisted person at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), unlistedPerson)
	}}
	personalToken := unreadableRowCaller{name: "the unlisted person's personal token", namesSession: true, request: bearer(personal)}
	owner := unreadableRowCaller{name: "the owner at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson)
	}}
	// A full member at a browser who is no party of the admitted rows and no person of their
	// session, and who may not read the private project either.
	thirdPerson := unreadableRowCaller{name: "a third full member at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), listedPerson)
	}}
	// The private project's hidden callers come before the ones whose rows are the public
	// project's, and the owner's credentials whose read is not their person's come last.
	callers := []unreadableRowCaller{
		browser,
		personalToken,
		{name: "the unlisted person's broker token naming the private project", names: privateTestProject, request: presenting(scoped)},
		{name: "the unlisted person's delegated token of the private project", names: privateTestProject, delegated: true, request: presenting(delegatedToken)},
		{name: "the restricted member's broker token naming the public project", names: brokerTestProject, public: true, request: presenting(restricted)},
		{name: "the restricted member's broker token naming the private project, another than its rows' public one", names: privateTestProject, public: true, request: presenting(restrictedPrivate)},
		{name: boxToken, request: presenting(boxToken)},
		{name: podToken, personPod: true, request: presenting(podToken)},
		{name: "the owner's personal token, which lists no project", namesSession: true, request: bearer(ownerPersonal)},
	}
	fullMember := unreadableRowCaller{name: "the unlisted person's broker token naming the public project, a full member's", names: brokerTestProject, request: presenting(full)}
	listingPodCaller := unreadableRowCaller{name: listingPodToken, personPod: true, request: presenting(listingPodToken)}
	// The owner's approve-only token, the broker's proxy for the person's approvals, which reads as
	// its person, and the unlisted person's, which reads as the unlisted person.
	const approveToken, unlistedApproveToken = "the owner's approve-only token", "the unlisted person's approve-only token"
	rig.broker.Says(approveToken, approveOnlyAnswer(rig.caller.jkt))
	approveOnly := unreadableRowCaller{name: approveToken, approveOnly: true, request: presenting(approveToken)}
	unlistedApprove := approveOnlyAnswer(rig.caller.jkt)
	unlistedApprove.Person = unlistedPerson
	rig.broker.Says(unlistedApproveToken, unlistedApprove)
	// The unlisted person's personal token that holds the person scope alone, without approve.
	personOnly := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token without approve", []string{model.ScopePerson}).Token
	// The deployment's shared agent token, which names its session in actor (unreadableRowSession):
	// a session that neither recorded a result nor holds its issue's claim.
	sharedAgent := unreadableRowCaller{name: "the shared agent token, naming another session", namesSession: true, scopeless: true, request: bearer("agent-token")}
	// A service-account token of the bare issuer, the service-token class's (credentialClasses),
	// which names its session in actor too.
	serviceAgent := unreadableRowCaller{name: "a service-account token of the bare issuer, naming another session", namesSession: true, scopeless: true,
		request: bearer(issuer.mint(t, serviceTokenAudience))}
	// The sessions of the rows of no project, each by a broker token of its own that proves it.
	sessionToken := func(session string) unreadableRowCaller {
		answer := personScopedTokenAnswer(rig.caller.jkt)
		answer.Session = session
		token := "the broker token of session " + session
		rig.broker.Says(token, answer)
		return unreadableRowCaller{name: token, request: presenting(token)}
	}
	controlCallers := []unreadableRowCaller{sessionToken(matrixRecipient), sessionToken(unreadableRowConversation), sessionToken(unreadableRowConversation)}

	sender := &unreadableRowSender{rig: rig, missing: uuid.NewString()}

	for index, write := range writes {
		t.Run(write.route, func(t *testing.T) {
			refused, err := json.Marshal(write.refusedBody)
			if err != nil {
				t.Fatalf("encode the refused body: %v", err)
			}
			for _, caller := range callers {
				row := rows[index].private
				if caller.public {
					row = rows[index].public
				}
				sender.pair(t, caller, write, "a valid request", write.body, row)
				if caller.names != "" {
					sender.pair(t, caller, write, "the body "+string(refused)+", which the body's decoder refuses", write.refusedBody, row)
				}
			}
			sender.notMissing(t, owner, write, rows[index].private)
			// The full member's token holds no person scope, so on a route that requires it the
			// route's own scope gate answers that token for every row alike (missingAnswer), and the
			// owner at a browser reads the public project's row there instead.
			reader := fullMember
			if write.personScope {
				reader = owner
			}
			sender.notMissing(t, reader, write, rows[index].public)
			// The pod's token that lists the private project reads its row (access.Resolve), on every
			// route but the three that refuse a pod's token its person's decision whatever the row.
			if !write.podDecision {
				sender.notMissing(t, listingPodCaller, write, rows[index].pod)
			}
		})
	}
	// The shared agent token and a service-account token of the bare issuer act as no person and
	// list no project, so each reads the public projects alone (access.Resolve, VisibleProjectsSQL):
	// a write of a private project's comment, message or ask answers each as the same write of an id
	// no row holds.
	for index, write := range writes {
		if write.missing == apicode.ResultNotFound {
			continue
		}
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{sharedAgent, serviceAgent} {
				sender.pair(t, caller, write, "a valid request", write.body, rows[index].private)
			}
		})
	}
	// A token that names a result's own public project and not its check's private project is
	// refused the retraction by the project gate, whose second project is the check's
	// (secondProjectResolverFor), as for an id no row holds, also for a body the decoder refuses.
	for index, write := range writes {
		if write.missing != apicode.ResultNotFound || !strings.HasSuffix(write.route, ", recorded on the public child against its parent's check") {
			continue
		}
		t.Run(write.route, func(t *testing.T) {
			refused, err := json.Marshal(write.refusedBody)
			if err != nil {
				t.Fatalf("encode the refused body: %v", err)
			}
			sender.pair(t, fullMember, write, "a valid request", write.body, rows[index].private)
			sender.pair(t, fullMember, write, "the body "+string(refused)+", which the body's decoder refuses", write.refusedBody, rows[index].private)
		})
	}
	const absentPrefix = "0bad1d00"
	for _, each := range shortWrites {
		write, rows := each.write, each.rows
		t.Run(write.route, func(t *testing.T) {
			both, hiddenOnly := rows.readable[:8], rows.hidden[:25]
			absent := absentPrefix + hiddenOnly[len(absentPrefix):]
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				status, code, _ := write.missingAnswer(caller)
				short := sender.send(t, caller, write, write.body, both, "")
				whole := sender.send(t, caller, write, write.body, rows.readable, "")
				if short.Code != whole.Code || short.Body.String() != whole.Body.String() {
					t.Errorf("%s, by the short id %s that the readable row %s and the hidden row %s share: %d %s, and by the readable row's whole id %d %s, want one answer",
						caller.name, both, rows.readable, rows.hidden, short.Code, strings.TrimSpace(short.Body.String()), whole.Code, strings.TrimSpace(whole.Body.String()))
				}
				if got, _ := unreadableRowRefusal(short); short.Code == status && got == code {
					t.Errorf("%s, by the short id %s that the readable row %s carries: %d %s, the answer for an id no row holds",
						caller.name, both, rows.readable, short.Code, strings.TrimSpace(short.Body.String()))
				}
				hidden := sender.send(t, caller, write, write.body, hiddenOnly, "")
				none := sender.send(t, caller, write, write.body, absent, "")
				if got, _ := unreadableRowRefusal(none); none.Code != status || got != code {
					t.Errorf("%s, by the short id %s that no row carries: %d %s, want %d %s",
						caller.name, absent, none.Code, strings.TrimSpace(none.Body.String()), status, code)
				}
				if want := strings.ReplaceAll(none.Body.String(), absent, hiddenOnly); hidden.Code != none.Code || hidden.Body.String() != want {
					t.Errorf("%s, by the short id %s that only the hidden row %s carries: %d %s, and by the short id %s that no row carries %d %s, want one answer",
						caller.name, hiddenOnly, rows.hidden, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent, none.Code, strings.TrimSpace(none.Body.String()))
				}
				for _, answer := range []*httptest.ResponseRecorder{short, hidden} {
					if strings.Contains(answer.Body.String(), rows.hidden) {
						t.Errorf("%s: an answer to a short id names the hidden row's id %s: %s", caller.name, rows.hidden, strings.TrimSpace(answer.Body.String()))
					}
				}
			}
		})
	}

	// The row's read is decided before every rule over the state it stands in, so a hidden row
	// that a reader would be refused for its state answers as an id no row holds.
	for index, write := range storedWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				sender.pair(t, caller, write, "a valid request", write.body, storedRows[index])
			}
		})
	}

	// The row's read comes before each rule over the request's body and the row's state, so a hidden
	// row answers as an id no row holds does for the same request.
	for index, write := range orderWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				sender.orderPair(t, caller, write, orderRows[index])
			}
		})
	}
	// An answer of a question answered already, which the unlisted person's approve-only token is
	// refused as no approval request and its personal token without approve would be held to
	// another's answer: the read of the row comes before both, and before the no-op rule.
	for index, write := range answeredWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{
				{name: unlistedApproveToken, approveOnly: true, request: presenting(unlistedApproveToken)},
				{name: "the unlisted person's personal token without approve", namesSession: true, request: bearer(personOnly)},
			} {
				sender.pair(t, caller, write, "a request of no Idempotency-Key", write.body, answeredRows[index])
			}
		})
	}
	// A write its caller made and the key kept while it read the project, repeated under the same
	// key once it reads it no longer: the read comes before the key's answer is replayed, so the
	// repeat answers as the same request of an id no row holds, under a key of its own.
	for index, write := range keyedWrites {
		t.Run(write.route, func(t *testing.T) {
			status, code, message := write.missingAnswer(browser)
			sender.answers(t, browser, write, "the request repeated under its key", keyedRows[index],
				sender.sendWith(t, browser, write, write.body, sender.missing, unreadableRowKeyed(uuid.NewString())),
				sender.sendWith(t, browser, write, write.body, keyedRows[index].id, unreadableRowKeyed(keys[index])), status, code, message)
		})
	}

	// A result is read only by whoever reads both its own issue's project and its check's project
	// (sightResultStatement): the unlisted person reads the public check's project but not the
	// private issue's, so each retraction of a result recorded on a private issue against a public
	// issue's check answers that person as one of a result that does not exist, 404
	// RESULT_NOT_FOUND on both versions, the same status, code and body. The owner, who reads both
	// projects, retracts each such result, 201 on /api/v1 and 200 on /api/v2, as a person may
	// retract any result (refuseRetractionBy).
	recordingProject := unreadableRowCaller{name: "the unlisted person's broker token naming the recording project",
		names: privateTestProject, request: presenting(scoped)}
	for index, write := range reverseWrites {
		t.Run(write.route, func(t *testing.T) {
			status := http.StatusOK
			if write.v1() {
				status = http.StatusCreated
			}
			check := func(caller unreadableRowCaller, row unreadableRowSeeded) {
				if write.v1() {
					return
				}
				class := credentialClass{name: caller.name, request: caller.request}
				policy := map[string]any{"reason": write.body["reason"]}
				if caller.namesSession {
					policy["actor"] = map[string]any{"kind": "session", "id": unreadableRowSession}
				}
				asking := capabilityRig{check: rig.brokerTokenRig}
				hidden := asking.ask(t, class, "dispatch_result", map[string]string{"retract": row.id}, policy)
				absent := asking.ask(t, class, "dispatch_result", map[string]string{"retract": sender.missing}, policy)
				if want := strings.ReplaceAll(absent.response.Body.String(), sender.missing, row.id); hidden.response.Body.String() != want {
					t.Errorf("%s, the capability check of the private recording %s: %s, and of an id no result holds: %s, want one answer",
						caller.name, row.id, hidden.response.Body.String(), absent.response.Body.String())
				}
				for _, answered := range []checked{hidden, absent} {
					steps := answered.answer.Steps
					if answered.answer.Decision != "at-call" || len(steps) != 1 || len(answered.answer.Gaps) != 0 {
						t.Errorf("%s, the capability check of a private recording: %+v, want one at-call step and no gaps", caller.name, answered.answer)
						continue
					}
					step := steps[0]
					if step.Method != http.MethodPut || step.Route != "/api/v2/results/{id}/state" ||
						step.Verdict != "at-call" || step.Reason != "TARGET_NOT_READABLE" ||
						step.Code != "" || step.Path != "" || step.Input != "" || step.Message != "" {
						t.Errorf("%s, the capability check of a private recording: %+v, want PUT /api/v2/results/{id}/state at-call TARGET_NOT_READABLE", caller.name, step)
					}
				}
			}
			sender.pair(t, recordingProject, write, "a valid request to a result whose check is public", write.body, reverseRows[index][0])
			sender.pair(t, recordingProject, write, "a refused body to a result whose check is public", write.refusedBody, reverseRows[index][0])
			want := write.codeName(apicode.ResultNotFound)
			for at, caller := range []unreadableRowCaller{browser, personalToken} {
				row := reverseRows[index][at]
				check(caller, row)
				hidden := sender.pair(t, caller, write, "a valid request", write.body, row)
				if code, _ := unreadableRowRefusal(hidden); hidden.Code != http.StatusNotFound || code != want {
					t.Errorf("%s, of the result %s on a private issue against a public check: %d %s, want 404 %s",
						caller.name, row.id, hidden.Code, strings.TrimSpace(hidden.Body.String()), want)
				}
				sender.taken(t, owner, write, row, status)
				sender.pair(t, caller, write, "a request to the result after its owner retracted it", write.body, row)
				check(caller, row)
			}
			sender.pair(t, recordingProject, write, "a valid request to the retracted result whose check is public", write.body, reverseRows[index][0])
			sender.pair(t, recordingProject, write, "a refused body to the retracted result whose check is public", write.refusedBody, reverseRows[index][0])
		})
	}
	// A session that neither recorded a result nor holds its issue's claim is refused the
	// retraction of a result it reads, 403 RETRACTION_FORBIDDEN on both versions: not holding the
	// result does not hide it (refuseRetractionBy).
	for index, write := range sharedWrites {
		t.Run(write.route, func(t *testing.T) {
			row := sharedRows[index]
			refused := sender.send(t, sharedAgent, write, write.body, row.id, row.ifMatch)
			want := write.codeName(apicode.RetractionForbidden)
			if code, _ := unreadableRowRefusal(refused); refused.Code != http.StatusForbidden || code != want {
				t.Errorf("%s, of the result %s it reads: %d %s, want 403 %s", sharedAgent.name, row.id, refused.Code, strings.TrimSpace(refused.Body.String()), want)
			}
		})
	}
	// The same token is answered the retraction of a result it may not read as one of a result
	// that does not exist, 404 RESULT_NOT_FOUND, the same status, code and body.
	for index, write := range sharedHiddenWrites {
		t.Run(write.route, func(t *testing.T) {
			sender.pair(t, sharedAgent, write, "a valid request", write.body, sharedHiddenRows[index])
		})
	}

	// The owner's approve-only token reads as its person, who reads the private project: it
	// answers the project's approval request, 200 on both versions, with no Idempotency-Key and
	// under one, and an id no row holds is answered the route's not-found. It may resolve none, on
	// either version, so both its requests answer the approve list's 403 APPROVE_ONLY_TOKEN.
	for index, write := range approveWrites {
		t.Run(write.route+", by "+approveToken, func(t *testing.T) {
			if !write.approveOnly {
				sender.pair(t, approveOnly, write, "a valid request", write.body, approveRows[index])
				return
			}
			status, code, _ := write.missingAnswer(approveOnly)
			if absent := sender.send(t, approveOnly, write, write.body, sender.missing, ""); absent.Code != status {
				t.Errorf("%s, for an id no row holds: %d %s, want %d %s", approveToken, absent.Code, strings.TrimSpace(absent.Body.String()), status, code)
			} else if got, _ := unreadableRowRefusal(absent); got != code {
				t.Errorf("%s, for an id no row holds: %d %s, want %d %s", approveToken, absent.Code, strings.TrimSpace(absent.Body.String()), status, code)
			}
			sender.taken(t, approveOnly, write, approveRows[index], http.StatusOK)
		})
	}
	for index, write := range keyedApproveWrites {
		t.Run(write.route+", by "+approveToken, func(t *testing.T) {
			row := keyedApproveRows[index]
			sender.takenAnswer(t, approveOnly, write, row, sender.sendWith(t, approveOnly, write, write.body, row.id, unreadableRowKeyed(uuid.NewString())), http.StatusOK)
		})
	}

	// A row of no project is read by whom its conversation's rule admits (access.MessageClause,
	// access.ItemOwnerClause), over the read access.Resolve gives each credential. Neither of these
	// rows' sessions has written in a project (a session_projects pair) or has a listener record
	// that lists projects, and while a project is private such a session passes no viewer but its
	// own (access.SessionClause), so the rule refuses the unlisted person, the owner at a browser, a
	// party of the direct message and the author of every row, and admits each row's session by its
	// own token. The direct message that names no parties passes no viewer but the server's. The
	// refused caller is answered as an id no row holds, a body that names no author.
	for index, write := range noProjectWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken, owner} {
				hidden := sender.pair(t, caller, write, "a valid request", write.body, noProjectRows[index])
				if strings.Contains(hidden.Body.String(), brokerTestPerson) {
					t.Errorf("%s: the row %s's answer names its author %s: %s", caller.name, noProjectRows[index].id, brokerTestPerson, strings.TrimSpace(hidden.Body.String()))
				}
			}
		})
	}
	for index, write := range controlWrites {
		t.Run(write.route, func(t *testing.T) {
			sender.notMissing(t, controlCallers[index], write, controlRows[index])
		})
	}
	// The rule is not a party's membership. A row whose session wrote in the public project alone
	// and was proved by the unlisted person alone, who sees no private project, is read by a third
	// full member who is none of its parties: an open viewer (access.PartyClause's open arm) that
	// both session rules admit (access.SessionClause, access.SessionContentClause).
	for index, write := range admittedWrites {
		t.Run(write.route, func(t *testing.T) {
			sender.notMissing(t, thirdPerson, write, admittedRows[index])
		})
	}
	// And a party, the author too, is hidden a row whose session party the session content rule
	// refuses it: the unlisted person's direct message to a session the owner proved, whose person
	// sees the private project that the unlisted person does not. The owner, who sees it, is not.
	for index, write := range refusedPartyWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				hidden := sender.pair(t, caller, write, "a valid request", write.body, refusedPartyRows[index])
				for _, party := range []string{unlistedPerson, unreadableRowSesPubOwner} {
					if strings.Contains(hidden.Body.String(), party) {
						t.Errorf("%s: the row %s's answer names its party %s: %s", caller.name, refusedPartyRows[index].id, party, strings.TrimSpace(hidden.Body.String()))
					}
				}
			}
		})
	}
	t.Run(refusedPartyControl.route, func(t *testing.T) {
		sender.notMissing(t, owner, refusedPartyControl, refusedPartyControlRow)
	})
}

// unreadableRowSender sends the test's requests on rig and holds their answers to one another;
// missing is the id no row holds.
type unreadableRowSender struct {
	rig     *privateProjectRig
	missing string
}

// sendWith is caller's request of write with body, nil for none, to the row id, carrying header.
func (s *unreadableRowSender) sendWith(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, body map[string]any, id string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	// An untyped nil, so a write that takes no body sends none rather than JSON null. A
	// credential of no person names its session in actor on every write, so it sends a body
	// that names it alone where the write takes none.
	var sent any
	if body == nil && caller.scopeless {
		body = map[string]any{}
	}
	if body != nil {
		named := maps.Clone(body)
		if write.namesSession && caller.namesSession || caller.scopeless {
			named["actor"] = map[string]any{"kind": "session", "id": unreadableRowSession}
		}
		sent = named
	}
	request := caller.request(t, write.method, strings.Replace(write.path, "{id}", id, 1), sent)
	for name, values := range header {
		request.Header[name] = values
	}
	return s.rig.serve(request)
}

// send is sendWith carrying the If-Match ifMatch names, where it names one.
func (s *unreadableRowSender) send(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, body map[string]any, id, ifMatch string) *httptest.ResponseRecorder {
	t.Helper()
	header := http.Header{}
	if ifMatch != "" {
		header.Set("If-Match", ifMatch)
	}
	return s.sendWith(t, caller, write, body, id, header)
}

// notMissing fails t where reader's request of write to row is answered as reader's request of an
// id no row holds is, in status and code.
func (s *unreadableRowSender) notMissing(t *testing.T, reader unreadableRowCaller, write unreadableRowWrite, row unreadableRowSeeded) {
	t.Helper()
	read := s.send(t, reader, write, write.body, row.id, row.ifMatch)
	if status, code, _ := write.missingAnswer(reader); read.Code == status {
		if got, _ := unreadableRowRefusal(read); got == code {
			t.Errorf("%s, who reads the row %s: %d %s, the answer for an id no row holds",
				reader.name, row.id, read.Code, strings.TrimSpace(read.Body.String()))
		}
	}
}

// takenAnswer fails t unless got, reader's valid request of write to row, answers status, the write
// taken, rather than the answer for an id no row holds.
func (s *unreadableRowSender) takenAnswer(t *testing.T, reader unreadableRowCaller, write unreadableRowWrite, row unreadableRowSeeded, got *httptest.ResponseRecorder, status int) {
	t.Helper()
	missingStatus, missingCode, _ := write.missingAnswer(reader)
	if code, _ := unreadableRowRefusal(got); got.Code == missingStatus && code == missingCode {
		t.Errorf("%s, who reads the row %s: %d %s, the answer for an id no row holds", reader.name, row.id, got.Code, strings.TrimSpace(got.Body.String()))
	} else if got.Code != status {
		t.Errorf("%s, who reads the row %s: %d %s, want %d, the write taken", reader.name, row.id, got.Code, strings.TrimSpace(got.Body.String()), status)
	}
}

func (s *unreadableRowSender) taken(t *testing.T, reader unreadableRowCaller, write unreadableRowWrite, row unreadableRowSeeded, status int) {
	t.Helper()
	s.takenAnswer(t, reader, write, row, s.send(t, reader, write, write.body, row.id, row.ifMatch), status)
}

// answers fails t unless hidden, caller's request of write to row, answers what absent, the same
// request of the id no row holds, answers, once the missing id is read as the row's in absent's
// body, and, where code is not "", unless absent answers status and code, and message where it is
// not "". It answers hidden.
func (s *unreadableRowSender) answers(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, what string, row unreadableRowSeeded, absent, hidden *httptest.ResponseRecorder,
	status int, code, message string) *httptest.ResponseRecorder {
	t.Helper()
	if got, said := unreadableRowRefusal(absent); code != "" && (absent.Code != status || got != code || (message != "" && said != message)) {
		t.Errorf("%s, %s, for an id no row holds: %d %s, want %d %s %q",
			caller.name, what, absent.Code, strings.TrimSpace(absent.Body.String()), status, code, message)
	}
	if want := strings.ReplaceAll(absent.Body.String(), s.missing, row.id); hidden.Code != absent.Code || hidden.Body.String() != want {
		t.Errorf("%s, %s: the row %s the caller may not read answers %d %s, and an id no row holds %d %s, want one answer",
			caller.name, what, row.id, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent.Code, strings.TrimSpace(absent.Body.String()))
	}
	return hidden
}

// pair sends caller's request of write with body to the id no row holds and to row, and fails t
// unless the first answers missingAnswer and the second the same. It answers the second.
func (s *unreadableRowSender) pair(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, what string, body map[string]any, row unreadableRowSeeded) *httptest.ResponseRecorder {
	t.Helper()
	status, code, message := write.missingAnswer(caller)
	return s.answers(t, caller, write, what, row, s.send(t, caller, write, body, s.missing, row.ifMatch), s.send(t, caller, write, body, row.id, row.ifMatch),
		status, code, message)
}

// orderPair is pair holding the two answers to one another alone: the id no row holds answers the
// route's own refusal of the body or its not-found, whichever the route reads first.
func (s *unreadableRowSender) orderPair(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, row unreadableRowSeeded) {
	t.Helper()
	s.answers(t, caller, write, "a request refused its body or its state", row,
		s.send(t, caller, write, write.body, s.missing, row.ifMatch), s.send(t, caller, write, write.body, row.id, row.ifMatch), 0, "", "")
}

// unreadableRowKeyed is a header carrying key as the request's Idempotency-Key.
func unreadableRowKeyed(key string) http.Header {
	header := http.Header{}
	header.Set(contracts.IdempotencyKeyHeader, key)
	return header
}
