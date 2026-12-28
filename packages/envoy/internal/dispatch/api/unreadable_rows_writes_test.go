package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type unreadableRowCallers struct {
	every                                                            []unreadableRowCaller
	browser, personalToken, namingPrivate, owner, ownerPersonalToken unreadableRowCaller
	thirdPerson, fullMember, listingPod, sharedAgent, serviceAgent   unreadableRowCaller
	approveOnly, unlistedApprove, personOnly                         unreadableRowCaller
}

func newUnreadableRowSeeds(t *testing.T, issuer *serviceTokenIssuer) (*privateProjectRig, *unreadableRowSeeds) {
	t.Helper()
	rig := &privateProjectRig{brokerTokenRig: newBrokerTokenRigOn(t, testServerOptions{envoyURL: liveSessionListener(t).URL, oidc: issuer.verifier(t)}, serveDelegationForTest),
		caller: newBrokerCaller(t)}
	for _, project := range []string{brokerTestProject, privateTestProject, unreadableRowRestrictedProject} {
		requireTaken(t, "create project "+project, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, unreadableRowRestricted, string(model.MemberRestricted), unreadableRowRestrictedProject)

	seeds := &unreadableRowSeeds{t: t, rig: rig}
	return rig, seeds
}

func newUnreadableRowCallers(t *testing.T, rig *privateProjectRig, issuer *serviceTokenIssuer) unreadableRowCallers {
	t.Helper()
	var by unreadableRowCallers
	personal := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	scoped := rig.namingTokenOf(unlistedPerson)
	const delegatedToken = "the unlisted person's delegated token of the private project"
	delegated := personScopedTokenAnswer(rig.caller.jkt)
	delegated.Person, delegated.Subject, delegated.Scope = unlistedPerson, brokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = ciphertoken.ProjectScopeDelegated, []string{privateTestProject}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + privateTestProject}
	rig.broker.Says(delegatedToken, delegated)
	namingPublic := func(token, person string) string {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Person = person
		rig.broker.Says(token, answer)
		return token
	}
	restricted := namingPublic("the restricted member's broker token naming the public project", unreadableRowRestricted)
	full := namingPublic("the unlisted person's broker token naming the public project", unlistedPerson)
	restrictedPrivate := rig.namingTokenOf(unreadableRowRestricted)
	const boxToken, podToken, listingPodToken = "the owner's box sign-in", "the owner's pod's token", "the owner's pod's token listing the private project"
	rig.broker.Says(boxToken, signInApproveAnswer(rig.caller.jkt))
	pod := personScopedTokenAnswer(rig.caller.jkt)
	pod.PersonPod = true
	rig.broker.Says(podToken, pod)
	listingPod := pod
	listingPod.Projects = []string{privateTestProject}
	rig.broker.Says(listingPodToken, listingPod)
	const ownerBrokerToken = "the owner's broker token, which names no project"
	rig.broker.Says(ownerBrokerToken, personScopedTokenAnswer(rig.caller.jkt))
	ownerPersonal := mintPersonalToken(t, rig.handler, brokerTestPerson, "the owner's personal token", nil).Token
	restrictedPersonal := mintListingToken(t, rig.handler, unreadableRowRestricted, "the restricted member's personal token", []string{unreadableRowRestrictedProject})
	by.browser = unreadableRowCaller{name: "the unlisted person at a browser", request: unreadableStateAtABrowser(unlistedPerson)}
	by.personalToken = unreadableRowCaller{name: "the unlisted person's personal token", namesSession: true, request: unreadableStateBearer(personal)}
	by.namingPrivate = unreadableRowCaller{name: "the unlisted person's broker token naming the private project", names: privateTestProject, request: unreadableStatePresenting(rig.caller, scoped)}
	by.ownerPersonalToken = unreadableRowCaller{name: "the owner's personal token, which lists no project", namesSession: true, request: unreadableStateBearer(ownerPersonal)}
	by.owner = unreadableRowCaller{name: "the owner at a browser", request: unreadableStateAtABrowser(brokerTestPerson)}
	by.thirdPerson = unreadableRowCaller{name: "a third full member at a browser", request: unreadableStateAtABrowser(listedPerson)}
	by.every = []unreadableRowCaller{
		by.browser,
		by.personalToken,
		by.namingPrivate,
		{name: "the unlisted person's delegated token of the private project", names: privateTestProject, delegated: true, request: unreadableStatePresenting(rig.caller, delegatedToken)},
		{name: "the restricted member's broker token naming the public project", names: brokerTestProject, public: true, request: unreadableStatePresenting(rig.caller, restricted)},
		{name: "the restricted member's broker token naming the private project, another than its rows' public one", names: privateTestProject, public: true, request: unreadableStatePresenting(rig.caller, restrictedPrivate)},
		{name: "the restricted member at a browser", public: true, restricted: true, request: unreadableStateAtABrowser(unreadableRowRestricted)},
		{name: "the restricted member's personal token", namesSession: true, public: true, restricted: true, request: unreadableStateBearer(restrictedPersonal)},
		{name: boxToken, request: unreadableStatePresenting(rig.caller, boxToken)},
		{name: podToken, personPod: true, request: unreadableStatePresenting(rig.caller, podToken)},
		by.ownerPersonalToken,
		{name: ownerBrokerToken, request: unreadableStatePresenting(rig.caller, ownerBrokerToken)},
	}
	by.fullMember = unreadableRowCaller{name: "the unlisted person's broker token naming the public project, a full member's", names: brokerTestProject, request: unreadableStatePresenting(rig.caller, full)}
	by.listingPod = unreadableRowCaller{name: listingPodToken, personPod: true, request: unreadableStatePresenting(rig.caller, listingPodToken)}
	const approveToken, unlistedApproveToken = "the owner's approve-only token", "the unlisted person's approve-only token"
	rig.broker.Says(approveToken, approveOnlyAnswer(rig.caller.jkt))
	by.approveOnly = unreadableRowCaller{name: approveToken, approveOnly: true, request: unreadableStatePresenting(rig.caller, approveToken)}
	unlistedApprove := approveOnlyAnswer(rig.caller.jkt)
	unlistedApprove.Person = unlistedPerson
	rig.broker.Says(unlistedApproveToken, unlistedApprove)
	by.unlistedApprove = unreadableRowCaller{name: unlistedApproveToken, approveOnly: true, request: unreadableStatePresenting(rig.caller, unlistedApproveToken)}
	personOnly := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token without approve", []string{model.ScopePerson}).Token
	by.personOnly = unreadableRowCaller{name: "the unlisted person's personal token without approve", namesSession: true, request: unreadableStateBearer(personOnly)}
	by.sharedAgent = unreadableRowCaller{name: "the shared agent token, naming another session", namesSession: true, scopeless: true, request: unreadableStateBearer("agent-token")}
	by.serviceAgent = unreadableRowCaller{name: "a service-account token of the bare issuer, naming another session", namesSession: true, scopeless: true,
		request: unreadableStateBearer(issuer.mint(t, serviceTokenAudience))}
	return by
}

const unreadableRowLanes = 2

func TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds1(t *testing.T) {
	t.Parallel()
	requireUnreadableRowsAnswerAsMissing(t, 0)
}

func TestAWriteToARowOfAProjectItsCallerMayNotReadAnswersAsAnIDNoRowHolds2(t *testing.T) {
	t.Parallel()
	requireUnreadableRowsAnswerAsMissing(t, 1)
}

func requireUnreadableRowsAnswerAsMissing(t *testing.T, lane int) {
	t.Helper()
	issuer := newServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	private, public := seeds.place(privateTestProject), seeds.place(brokerTestProject)
	var writes []unreadableRowWrite
	for index, write := range seeds.routeWrites() {
		if index%unreadableRowLanes == lane {
			writes = append(writes, write)
		}
	}
	rows := seeds.rows(writes, private, public)
	rig.makePrivate(t)
	by := newUnreadableRowCallers(t, rig, issuer)
	sender := &unreadableRowSender{rig: rig, missing: uuid.NewString()}

	for index, write := range writes {
		t.Run(write.route, func(t *testing.T) {
			refused, err := json.Marshal(write.refusedBody)
			if err != nil {
				t.Fatalf("encode the refused body: %v", err)
			}
			for _, caller := range by.every {
				row := rows[index].private
				if caller.public {
					row = rows[index].public
				}
				sender.pair(t, caller, write, "a valid request", write.body, row)
				if caller.names != "" {
					sender.pair(t, caller, write, "the body "+string(refused)+", which the body's decoder refuses", write.refusedBody, row)
				}
				sender.checkPair(t, caller, write, row)
			}
			sender.notMissing(t, by.owner, write, rows[index].private)
			reader := by.fullMember
			if write.personScope {
				reader = by.owner
			}
			sender.notMissing(t, reader, write, rows[index].public)
			if !write.podDecision {
				sender.notMissing(t, by.listingPod, write, rows[index].pod)
			}
		})
	}
	for index, write := range writes {
		if write.missing == apicode.ResultNotFound {
			continue
		}
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{by.sharedAgent, by.serviceAgent} {
				sender.pair(t, caller, write, "a valid request", write.body, rows[index].private)
			}
		})
	}
	for index, write := range writes {
		if write.missing != apicode.ResultNotFound || !strings.HasSuffix(write.route, ", recorded on the public child against its parent's check") {
			continue
		}
		t.Run(write.route, func(t *testing.T) {
			refused, err := json.Marshal(write.refusedBody)
			if err != nil {
				t.Fatalf("encode the refused body: %v", err)
			}
			sender.pair(t, by.fullMember, write, "a valid request", write.body, rows[index].private)
			sender.pair(t, by.fullMember, write, "the body "+string(refused)+", which the body's decoder refuses", write.refusedBody, rows[index].private)
			sender.checkPair(t, by.fullMember, write, rows[index].private)
		})
	}
}

func TestAHiddenRowNamedInAnotherSpellingAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	private := seeds.place(privateTestProject)
	writes := seeds.routeWrites()
	rows := seeds.seed(writes, private)
	rig.makePrivate(t)
	by := newUnreadableRowCallers(t, rig, issuer)
	sender := &unreadableRowSender{rig: rig, missing: uuid.NewString()}
	for index, write := range writes {
		t.Run(write.route, func(t *testing.T) {
			row := rows[index]
			for _, spelling := range documentIDSpellings {
				absentID, hiddenID := spelling.spell(sender.missing), spelling.spell(row.id)
				asHidden := strings.NewReplacer(absentID, hiddenID, sender.missing, row.id)
				for _, caller := range []unreadableRowCaller{by.browser, by.personalToken, by.namingPrivate} {
					absent := sender.send(t, caller, write, write.body, absentID, row.ifMatch)
					hidden := sender.send(t, caller, write, write.body, hiddenID, row.ifMatch)
					if absent.Code < http.StatusBadRequest || hidden.Code != absent.Code || hidden.Body.String() != asHidden.Replace(absent.Body.String()) {
						t.Errorf("%s, by %s: the row %s the caller may not read answers %d %s, and an id no row holds %d %s, want one refusal",
							caller.name, spelling.name, hiddenID, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent.Code, strings.TrimSpace(absent.Body.String()))
					}
				}
			}
		})
	}
}

func TestAWriteToARowInAGivenStateThatItsCallerMayNotReadAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	private, public := seeds.place(privateTestProject), seeds.place(brokerTestProject)
	seeds.routeWrites()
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
	by := newUnreadableRowCallers(t, rig, issuer)
	browser, personalToken, namingPrivate, owner := by.browser, by.personalToken, by.namingPrivate, by.owner
	sharedAgent, approveOnly := by.sharedAgent, by.approveOnly
	controlCallers := []unreadableRowCaller{rig.unreadableRowSession(unreadableRowRecipient), rig.unreadableRowSession(unreadableRowConversation),
		rig.unreadableRowSession(unreadableRowConversation)}
	sender := &unreadableRowSender{rig: rig, missing: uuid.NewString()}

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

	for index, write := range storedWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken, namingPrivate} {
				sender.pair(t, caller, write, "a valid request", write.body, storedRows[index])
				sender.checkPair(t, caller, write, storedRows[index])
			}
		})
	}

	for index, write := range orderWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				sender.orderPair(t, caller, write, orderRows[index])
			}
		})
	}
	for index, write := range answeredWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{by.unlistedApprove, by.personOnly} {
				sender.pair(t, caller, write, "a request of no Idempotency-Key", write.body, answeredRows[index])
			}
		})
	}
	for index, write := range keyedWrites {
		t.Run(write.route, func(t *testing.T) {
			status, code, message := write.missingAnswer(browser)
			sender.answers(t, browser, write, "the request repeated under its key", keyedRows[index],
				sender.sendWith(t, browser, write, write.body, sender.missing, unreadableRowKeyed(uuid.NewString())),
				sender.sendWith(t, browser, write, write.body, keyedRows[index].id, unreadableRowKeyed(keys[index])), status, code, message)
		})
	}

	recordingProject := namingPrivate
	recordingProject.name = "the unlisted person's broker token naming the recording project"
	for index, write := range reverseWrites {
		t.Run(write.route, func(t *testing.T) {
			status := http.StatusOK
			if write.v1() {
				status = http.StatusCreated
			}
			recorded := reverseRows[index][0]
			sender.pair(t, recordingProject, write, "a valid request to a result whose check is public", write.body, recorded)
			sender.pair(t, recordingProject, write, "a refused body to a result whose check is public", write.refusedBody, recorded)
			sender.checkPair(t, recordingProject, write, recorded)
			unretracted := sender.scopeDenial(t, recordingProject, write, "the unretracted result "+recorded.id, recorded.id)
			want := write.codeName(apicode.ResultNotFound)
			for at, caller := range []unreadableRowCaller{browser, personalToken} {
				row := reverseRows[index][at]
				sender.checkPair(t, caller, write, row)
				hidden := sender.pair(t, caller, write, "a valid request", write.body, row)
				if code, _ := unreadableRowRefusal(hidden); hidden.Code != http.StatusNotFound || code != want {
					t.Errorf("%s, of the result %s on a private issue against a public check: %d %s, want 404 %s",
						caller.name, row.id, hidden.Code, strings.TrimSpace(hidden.Body.String()), want)
				}
				sender.taken(t, owner, write, row, status)
				sender.pair(t, caller, write, "a request to the result after its owner retracted it", write.body, row)
				sender.checkPair(t, caller, write, row)
			}
			sender.pair(t, recordingProject, write, "a valid request to the retracted result whose check is public", write.body, recorded)
			sender.pair(t, recordingProject, write, "a refused body to the retracted result whose check is public", write.refusedBody, recorded)
			sender.checkPair(t, recordingProject, write, recorded)
			requireOneScopeDenial(t, recordingProject.name+", "+write.route, write, unretracted,
				sender.scopeDenial(t, recordingProject, write, "the retracted result "+recorded.id, recorded.id),
				sender.scopeDenial(t, recordingProject, write, "a full id no result holds", sender.missing))
		})
	}
	for index, write := range sharedWrites {
		t.Run(write.route, func(t *testing.T) {
			row := sharedRows[index]
			want := write.codeName(apicode.RetractionForbidden)
			for _, caller := range []unreadableRowCaller{sharedAgent, by.serviceAgent} {
				refused := sender.send(t, caller, write, write.body, row.id, row.ifMatch)
				if code, _ := unreadableRowRefusal(refused); refused.Code != http.StatusForbidden || code != want {
					t.Errorf("%s, of the result %s it reads: %d %s, want 403 %s", caller.name, row.id, refused.Code, strings.TrimSpace(refused.Body.String()), want)
				}
			}
		})
	}
	for index, write := range sharedHiddenWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{sharedAgent, by.serviceAgent} {
				sender.pair(t, caller, write, "a valid request", write.body, sharedHiddenRows[index])
				sender.checkPair(t, caller, write, sharedHiddenRows[index])
			}
		})
	}

	for index, write := range approveWrites {
		t.Run(write.route+", by "+approveOnly.name, func(t *testing.T) {
			sender.pair(t, approveOnly, write, "a request of no Idempotency-Key", write.body, approveRows[index])
			sender.notMissing(t, owner, write, approveRows[index])
		})
	}
	for index, write := range keyedApproveWrites {
		t.Run(write.route+", by "+approveOnly.name, func(t *testing.T) {
			row := keyedApproveRows[index]
			status, code, message := write.missingAnswer(approveOnly)
			sender.answers(t, approveOnly, write, "a request under an Idempotency-Key", row,
				sender.sendWith(t, approveOnly, write, write.body, sender.missing, unreadableRowKeyed(uuid.NewString())),
				sender.sendWith(t, approveOnly, write, write.body, row.id, unreadableRowKeyed(uuid.NewString())), status, code, message)
			sender.notMissing(t, owner, write, row)
		})
	}

	for index, write := range noProjectWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken, owner, by.ownerPersonalToken} {
				hidden := sender.pair(t, caller, write, "a valid request", write.body, noProjectRows[index])
				if strings.Contains(hidden.Body.String(), brokerTestPerson) {
					t.Errorf("%s: the row %s's answer names its author %s: %s", caller.name, noProjectRows[index].id, brokerTestPerson, strings.TrimSpace(hidden.Body.String()))
				}
				sender.checkPair(t, caller, write, noProjectRows[index])
			}
		})
	}
	for index, write := range controlWrites {
		t.Run(write.route, func(t *testing.T) {
			sender.notMissing(t, controlCallers[index], write, controlRows[index])
		})
	}
	for index, write := range admittedWrites {
		t.Run(write.route, func(t *testing.T) {
			sender.notMissing(t, by.thirdPerson, write, admittedRows[index])
		})
	}
	for index, write := range refusedPartyWrites {
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{browser, personalToken} {
				hidden := sender.pair(t, caller, write, "a valid request", write.body, refusedPartyRows[index])
				for _, party := range []string{unlistedPerson, unreadableRowSesPubOwner} {
					if strings.Contains(hidden.Body.String(), party) {
						t.Errorf("%s: the row %s's answer names its party %s: %s", caller.name, refusedPartyRows[index].id, party, strings.TrimSpace(hidden.Body.String()))
					}
				}
				sender.checkPair(t, caller, write, refusedPartyRows[index])
			}
		})
	}
	t.Run(refusedPartyControl.route, func(t *testing.T) {
		sender.notMissing(t, owner, refusedPartyControl, refusedPartyControlRow)
	})
}

func (rig *privateProjectRig) unreadableRowSession(session string) unreadableRowCaller {
	answer := personScopedTokenAnswer(rig.caller.jkt)
	answer.Session = session
	token := "the broker token of session " + session
	rig.broker.Says(token, answer)
	return unreadableRowCaller{name: token, request: unreadableStatePresenting(rig.caller, token)}
}

func TestEachHandlerOfARouteThatHidesRowsAsksForTheRowWithNoGateBeforeIt(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	private := seeds.place(privateTestProject)
	writes := seeds.routeWrites()
	blankEdit := seeds.as("PATCH /api/v2/messages/{id}", "with a blank body", seeds.message("A note the blank edit names."))
	blankEdit.body = map[string]any{"body": " "}
	writes = append(writes, blankEdit,
		seeds.as("PUT /api/v2/comments/{id}/state open", "of a comment that is open already", seeds.comment("A remark that is open already.")),
		seeds.as("PUT /api/v2/comments/{id}/state accepted", "of a suggestion accepted already", seeds.acceptedSuggestion("echo")))
	rows := seeds.seed(writes, private)
	rig.makePrivate(t)
	by := newUnreadableRowCallers(t, rig, issuer)

	chains := http.NewServeMux()
	unsent := map[string]bool{}
	for _, route := range rig.served.routes() {
		if route.HidesRow == nil {
			continue
		}
		route.Sight = sightFiltered
		if rig.served.heldByTheHiddenTargetCheck(route) {
			ids := *route.IDs
			ids.Kind = ""
			route.IDs = &ids
		}
		name := route.Method + " " + route.Pattern
		if rig.served.heldByTheHiddenTargetCheck(route) {
			t.Fatalf("the hidden-target check still holds %s", name)
		}
		chains.Handle(name, rig.served.routeHandler(route))
		unsent[name] = true
	}
	sender := &unreadableRowSender{rig: rig, chains: chains, missing: uuid.NewString()}
	for index, write := range writes {
		delete(unsent, write.method+" "+write.path)
		t.Run(write.route, func(t *testing.T) {
			for _, caller := range []unreadableRowCaller{by.browser, by.personalToken} {
				sender.pair(t, caller, write, "a request that no gate before the handler holds", write.body, rows[index])
			}
		})
	}
	if len(unsent) != 0 {
		t.Errorf("no write of this test names the routes %v, which hide rows", slices.Sorted(maps.Keys(unsent)))
	}
}

func TestAKeyedSuccessOfEveryRouteThatHidesRowsIsKeptAsMadeAfterItsReadCheck(t *testing.T) {
	t.Parallel()
	rig, seeds := newUnreadableRowSeeds(t, newServiceTokenIssuer(t))
	place := seeds.place(brokerTestProject)
	sent := seeds.routeWrites()
	sent = append(sent, seeds.as("PUT /api/v2/comments/{id}/state open", "of a comment that is open already", seeds.comment("A remark opened again under a key.")))
	writes := map[string][]unreadableRowWrite{}
	for _, write := range sent {
		name := write.method + " " + write.path
		writes[name] = append(writes[name], write)
	}
	owner := unreadableRowCaller{name: "the owner at a browser", request: unreadableStateAtABrowser(brokerTestPerson)}
	sender := &unreadableRowSender{rig: rig}
	guarded := 0
	for _, route := range rig.served.routes() {
		if route.HidesRow == nil || !keyedMethod(route) {
			continue
		}
		guarded++
		name := route.Method + " " + route.Pattern
		t.Run(name, func(t *testing.T) {
			if len(writes[name]) == 0 {
				t.Fatal("no write of routeWrites names this route")
			}
			for _, write := range writes[name] {
				id, ifMatch := write.seed(t, place)
				key := uuid.NewString()
				header := unreadableRowKeyed(key)
				if ifMatch != "" {
					header.Set("If-Match", ifMatch)
				}
				answer := sender.sendWith(t, owner, write, write.body, id, header)
				if answer.Code < http.StatusOK || answer.Code >= http.StatusMultipleChoices {
					t.Errorf("%s: %d %s, want a success", write.route, answer.Code, strings.TrimSpace(answer.Body.String()))
					continue
				}
				var before bool
				if err := rig.database.Pool.QueryRow(t.Context(), `select answered_before_read_check from request_keys where idempotency_key = $1 and status = $2`,
					key, answer.Code).Scan(&before); err != nil {
					t.Errorf("%s: read its kept answer: %v", write.route, err)
				} else if before {
					t.Errorf("%s: its success is kept as made before the read check, so a repeat replays it to a caller who may no longer read the row", write.route)
				}
			}
		})
	}
	if guarded == 0 {
		t.Fatal("the route table holds no keyed route that hides rows")
	}
}

func TestV2ReadChecksKeepUUIDAdmissionBeforeHandlerRules(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: liveSessionListener(t).URL})
	seeds := &unreadableRowSeeds{t: t, rig: rig}
	place := seeds.place(brokerTestProject)
	comment, etag := seeds.commentBody("A comment whose UUID spelling is checked.")(t, place)
	message, _ := seeds.message("A message whose UUID spelling is checked.")(t, place)
	ask, _ := seeds.question("Which UUID spelling names this ask?")(t, place)
	result, _ := seeds.result(false)(t, place)
	reader := unreadableRowCaller{name: "the author at a browser", request: func(t *testing.T, method, path string, body any) *http.Request {
		return withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson)
	}}
	sender := &unreadableRowSender{rig: rig, missing: uuid.NewString()}
	for _, test := range []struct {
		method, path string
		id, ifMatch  string
		body         map[string]any
		invalid      map[string]any
		missing      string
		invalidCode  string
	}{
		{method: http.MethodPatch, path: "/api/v2/comments/{id}", id: comment,
			body: map[string]any{"body": "A replacement comment."}, invalid: map[string]any{"body": " "},
			missing: "COMMENT_NOT_FOUND", invalidCode: "INVALID_COMMENT"},
		{method: http.MethodPut, path: "/api/v2/comments/{id}/body", id: comment, ifMatch: etag,
			body: map[string]any{"body": "A replacement comment."}, invalid: map[string]any{"body": " "},
			missing: "COMMENT_NOT_FOUND", invalidCode: "INVALID_COMMENT"},
		{method: http.MethodDelete, path: "/api/v2/comments/{id}", id: comment, missing: "COMMENT_NOT_FOUND"},
		{method: http.MethodPut, path: "/api/v2/comments/{id}/state", id: comment,
			body: map[string]any{"state": "resolved"}, missing: "COMMENT_NOT_FOUND"},
		{method: http.MethodPatch, path: "/api/v2/messages/{id}", id: message,
			body: map[string]any{"body": "A replacement message."}, invalid: map[string]any{"body": " "},
			missing: "MESSAGE_NOT_FOUND", invalidCode: "INVALID_MESSAGE"},
		{method: http.MethodDelete, path: "/api/v2/messages/{id}", id: message, missing: "MESSAGE_NOT_FOUND"},
		{method: http.MethodPatch, path: "/api/v2/asks/{id}", id: ask,
			body:    map[string]any{"question": "Which spelling now?"},
			invalid: map[string]any{"question": "Which spelling now?", "asked_of": brokerTestPerson},
			missing: "ASK_NOT_FOUND", invalidCode: "INVALID_ASK"},
		{method: http.MethodPut, path: "/api/v2/asks/{id}/state", id: ask,
			body: map[string]any{"state": "resolved", "reason": "The question is settled."}, missing: "ASK_NOT_FOUND"},
		{method: http.MethodPut, path: "/api/v2/results/{id}/state", id: result,
			body:    map[string]any{"state": "retracted", "reason": "The run named the wrong commit."},
			invalid: map[string]any{"state": "retracted", "reason": " "},
			missing: "RESULT_NOT_FOUND", invalidCode: "RETRACTION_INPUT"},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			write := unreadableRowWrite{method: test.method, path: test.path}
			if test.invalid != nil {
				control := sender.send(t, reader, write, test.invalid, test.id, test.ifMatch)
				if code, _ := unreadableRowRefusal(control); control.Code != http.StatusBadRequest || code != test.invalidCode {
					t.Fatalf("canonical UUID with invalid handler input: %d %s, want 400 %s",
						control.Code, control.Body.String(), test.invalidCode)
				}
			}
			bodies := []map[string]any{test.body}
			if test.invalid != nil {
				bodies = append(bodies, test.invalid)
			}
			for _, body := range bodies {
				for _, id := range []string{test.id, sender.missing} {
					spelled := hyphenatedEveryFour(id)
					answer := sender.send(t, reader, write, body, spelled, test.ifMatch)
					if code, _ := unreadableRowRefusal(answer); answer.Code != http.StatusNotFound || code != test.missing {
						t.Errorf("PostgreSQL-only UUID %s with body %v: %d %s, want 404 %s",
							spelled, body, answer.Code, answer.Body.String(), test.missing)
					}
				}
			}
			for _, malformed := range []struct {
				id     string
				status int
				code   string
			}{{"not-a-uuid", http.StatusNotFound, test.missing}, {"%ff", http.StatusBadRequest, "INVALID_UTF8"}} {
				answer := sender.send(t, reader, write, test.body, malformed.id, test.ifMatch)
				if code, _ := unreadableRowRefusal(answer); answer.Code != malformed.status || code != malformed.code {
					t.Errorf("the id %s: %d %s, want %d %s", malformed.id, answer.Code, answer.Body.String(), malformed.status, malformed.code)
				}
			}
		})
	}
}

type unreadableRowSender struct {
	rig     *privateProjectRig
	chains  http.Handler
	missing string
}

func (s *unreadableRowSender) sendWith(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, body map[string]any, id string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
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
	if s.chains == nil {
		return s.rig.serve(request)
	}
	response := httptest.NewRecorder()
	s.chains.ServeHTTP(response, request)
	return response
}

func (s *unreadableRowSender) send(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, body map[string]any, id, ifMatch string) *httptest.ResponseRecorder {
	t.Helper()
	header := http.Header{}
	if ifMatch != "" {
		header.Set("If-Match", ifMatch)
	}
	return s.sendWith(t, caller, write, body, id, header)
}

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

func (s *unreadableRowSender) pair(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, what string, body map[string]any, row unreadableRowSeeded) *httptest.ResponseRecorder {
	t.Helper()
	status, code, message := write.missingAnswer(caller)
	return s.answers(t, caller, write, what, row, s.send(t, caller, write, body, s.missing, row.ifMatch), s.send(t, caller, write, body, row.id, row.ifMatch),
		status, code, message)
}

func (s *unreadableRowSender) orderPair(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, row unreadableRowSeeded) {
	t.Helper()
	s.answers(t, caller, write, "a request refused its body or its state", row,
		s.send(t, caller, write, write.body, s.missing, row.ifMatch), s.send(t, caller, write, write.body, row.id, row.ifMatch), 0, "", "")
}

func (s *unreadableRowSender) checkPair(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, row unreadableRowSeeded) {
	t.Helper()
	tool, target, policy, mapped := write.check()
	if !mapped {
		return
	}
	if write.namesSession && caller.namesSession || caller.scopeless {
		policy["actor"] = map[string]any{"kind": "session", "id": unreadableRowSession}
	}
	asking := capabilityRig{check: s.rig.brokerTokenRig}
	class := credentialClass{name: caller.name, request: caller.request}
	what := caller.name + ", the capability check of " + tool + " for " + write.route
	hidden := asking.ask(t, class, tool, map[string]string{target: row.id}, policy)
	absent := asking.ask(t, class, tool, map[string]string{target: s.missing}, policy)
	if want := strings.ReplaceAll(absent.response.Body.String(), s.missing, row.id); hidden.response.Body.String() != want {
		t.Errorf("%s: the row %s the caller may not read answers %s, and an id no row holds %s, want one answer but for the id",
			what, row.id, strings.TrimSpace(hidden.response.Body.String()), strings.TrimSpace(absent.response.Body.String()))
	}
	if caller.names == "" && !caller.delegated {
		for _, answered := range []checked{hidden, absent} {
			requireUnreadableStep(t, what, answered.answer, write.method, write.path)
		}
		return
	}
	call := s.send(t, caller, write, write.body, s.missing, row.ifMatch)
	for _, answered := range []checked{hidden, absent} {
		requireDeniedAsItsCall(t, what, answered.answer, write.method, write.path, call)
	}
}

type unreadableRowDenial struct {
	what string
	step *capabilityStepForTest
	call *httptest.ResponseRecorder
}

func (s *unreadableRowSender) scopeDenial(t *testing.T, caller unreadableRowCaller, write unreadableRowWrite, what, id string) unreadableRowDenial {
	t.Helper()
	denial := unreadableRowDenial{what: what, call: s.send(t, caller, write, write.body, id, "")}
	if tool, target, policy, mapped := write.check(); mapped {
		asking := capabilityRig{check: s.rig.brokerTokenRig}
		step := oneStep(t, caller.name+", the capability check of "+tool+" for "+what,
			asking.ask(t, credentialClass{name: caller.name, request: caller.request}, tool, map[string]string{target: id}, policy).answer)
		denial.step = &step
	}
	return denial
}

func requireOneScopeDenial(t *testing.T, who string, write unreadableRowWrite, denials ...unreadableRowDenial) {
	t.Helper()
	want := write.codeName(apicode.ProjectScope)
	_, first := unreadableRowRefusal(denials[0].call)
	for _, denial := range denials {
		code, message := unreadableRowRefusal(denial.call)
		if denial.call.Code != http.StatusForbidden || code != want {
			t.Errorf("%s, of %s: the call answered %d %s, want 403 %s", who, denial.what, denial.call.Code, strings.TrimSpace(denial.call.Body.String()), want)
		}
		if message != first {
			t.Errorf("%s: the call of %s says %q, and the call of %s %q, want one message", who, denial.what, message, denials[0].what, first)
		}
		if denial.step == nil {
			continue
		}
		if step := *denial.step; step.Method != write.method || step.Route != write.path || step.Verdict != "denied" || step.Code != want || step.Message != message {
			t.Errorf("%s, of %s: the capability route answered %+v, want %s %s denied %s with its call's message %q", who, denial.what, step, write.method, write.path, want, message)
		}
	}
}

func requireUnreadableStep(t *testing.T, what string, answer capabilityAnswerForTest, method, route string) {
	t.Helper()
	if answer.Decision != "at-call" || len(answer.Steps) != 1 || len(answer.Gaps) != 0 {
		t.Errorf("%s: %+v, want one at-call step and no gaps", what, answer)
		return
	}
	if step := answer.Steps[0]; step.Method != method || step.Route != route || step.Verdict != "at-call" || step.Reason != "TARGET_NOT_READABLE" ||
		step.Code != "" || step.Path != "" || step.Input != "" || step.Message != "" {
		t.Errorf("%s: %+v, want %s %s at-call TARGET_NOT_READABLE with no path, code, input or message", what, step, method, route)
	}
}

func requireDeniedAsItsCall(t *testing.T, what string, answer capabilityAnswerForTest, method, route string, call *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Decision != "denied" || len(answer.Steps) != 1 || len(answer.Gaps) != 0 {
		t.Errorf("%s: %+v, want one denied step and no gaps", what, answer)
		return
	}
	code, message := unreadableRowRefusal(call)
	if step := answer.Steps[0]; call.Code < http.StatusBadRequest || call.Code >= http.StatusInternalServerError ||
		step.Method != method || step.Route != route || step.Verdict != "denied" || step.Code != code || step.Message != message {
		t.Errorf("%s: %+v, want %s %s denied with the code and message of its call for an id no row holds, which answers %d %s",
			what, step, method, route, call.Code, strings.TrimSpace(call.Body.String()))
	}
}

func unreadableRowKeyed(key string) http.Header {
	header := http.Header{}
	header.Set(contracts.IdempotencyKeyHeader, key)
	return header
}
