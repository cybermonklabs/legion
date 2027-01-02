//go:build testhooks

package artifacts_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

type unreadableRowCallers struct {
	every                                                            []apitest.UnreadableRowCaller
	browser, personalToken, namingPrivate, owner, ownerPersonalToken apitest.UnreadableRowCaller
	thirdPerson, fullMember, listingPod, sharedAgent, serviceAgent   apitest.UnreadableRowCaller
	approveOnly, unlistedApprove, personOnly                         apitest.UnreadableRowCaller
}

func newUnreadableRowSeeds(t *testing.T, issuer *apitest.ServiceTokenIssuer) (*testserver.PrivateProjectRig, *testserver.UnreadableRowSeeds) {
	t.Helper()
	rig := &testserver.PrivateProjectRig{BrokerTokenRig: testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: apitest.LiveSessionListener(t).URL, Oidc: issuer.Verifier(t), Register: apptest.RegisterModules}, apitest.ServeDelegationForTest),
		Caller: testserver.NewBrokerCaller(t)}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject, unreadableRowRestrictedProject} {
		apitest.RequireTaken(t, "create project "+project, rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnreadableRowRestricted, string(model.MemberRestricted), unreadableRowRestrictedProject)

	seeds := &testserver.UnreadableRowSeeds{T: t, Rig: rig}
	return rig, seeds
}

func newUnreadableRowCallers(t *testing.T, rig *testserver.PrivateProjectRig, issuer *apitest.ServiceTokenIssuer) unreadableRowCallers {
	t.Helper()
	var by unreadableRowCallers
	personal := apitest.MintPersonalToken(t, rig.Handler, apitest.UnlistedPerson, "the unlisted person's token", nil).Token
	scoped := rig.NamingTokenOf(apitest.UnlistedPerson)
	const delegatedToken = "the unlisted person's delegated token of the private project"
	delegated := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	delegated.Person, delegated.Subject, delegated.Scope = apitest.UnlistedPerson, apitest.BrokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = cipheroauth.ProjectScopeDelegated, []string{apitest.PrivateTestProject}
	delegated.Act = &cipheroauth.Actor{Subject: cipheroauth.LegionDaemonSessionPrefix + apitest.PrivateTestProject}
	rig.Broker.Says(delegatedToken, delegated)
	namingPublic := func(token, person string) string {
		answer := apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Person = person
		rig.Broker.Says(token, answer)
		return token
	}
	restricted := namingPublic("the restricted member's broker token naming the public project", apitest.UnreadableRowRestricted)
	full := namingPublic("the unlisted person's broker token naming the public project", apitest.UnlistedPerson)
	restrictedPrivate := rig.NamingTokenOf(apitest.UnreadableRowRestricted)
	const boxToken, podToken, listingPodToken = "the owner's box sign-in", "the owner's pod's token", "the owner's pod's token listing the private project"
	rig.Broker.Says(boxToken, apitest.SignInApproveAnswer(rig.Caller.Jkt))
	pod := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	pod.PersonPod = true
	rig.Broker.Says(podToken, pod)
	listingPod := pod
	listingPod.Projects = []string{apitest.PrivateTestProject}
	rig.Broker.Says(listingPodToken, listingPod)
	const ownerBrokerToken = "the owner's broker token, which names no project"
	rig.Broker.Says(ownerBrokerToken, apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))
	ownerPersonal := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "the owner's personal token", nil).Token
	restrictedPersonal := apitest.MintListingToken(t, rig.Handler, apitest.UnreadableRowRestricted, "the restricted member's personal token", []string{unreadableRowRestrictedProject})
	by.browser = apitest.UnreadableRowCaller{Name: "the unlisted person at a browser", Request: apitest.UnreadableStateAtABrowser(apitest.UnlistedPerson)}
	by.personalToken = apitest.UnreadableRowCaller{Name: "the unlisted person's personal token", NamesSession: true, Request: apitest.UnreadableStateBearer(personal)}
	by.namingPrivate = apitest.UnreadableRowCaller{Name: "the unlisted person's broker token naming the private project", Names: apitest.PrivateTestProject, Request: testserver.UnreadableStatePresenting(rig.Caller, scoped)}
	by.ownerPersonalToken = apitest.UnreadableRowCaller{Name: "the owner's personal token, which lists no project", NamesSession: true, Request: apitest.UnreadableStateBearer(ownerPersonal)}
	by.owner = apitest.UnreadableRowCaller{Name: "the owner at a browser", Request: apitest.UnreadableStateAtABrowser(apitest.BrokerTestPerson)}
	by.thirdPerson = apitest.UnreadableRowCaller{Name: "a third full member at a browser", Request: apitest.UnreadableStateAtABrowser(apitest.ListedPerson)}
	by.every = []apitest.UnreadableRowCaller{
		by.browser,
		by.personalToken,
		by.namingPrivate,
		{Name: "the unlisted person's delegated token of the private project", Names: apitest.PrivateTestProject, Delegated: true, Request: testserver.UnreadableStatePresenting(rig.Caller, delegatedToken)},
		{Name: "the restricted member's broker token naming the public project", Names: apitest.BrokerTestProject, Public: true, Request: testserver.UnreadableStatePresenting(rig.Caller, restricted)},
		{Name: "the restricted member's broker token naming the private project, another than its rows' public one", Names: apitest.PrivateTestProject, Public: true, Request: testserver.UnreadableStatePresenting(rig.Caller, restrictedPrivate)},
		{Name: "the restricted member at a browser", Public: true, Restricted: true, Request: apitest.UnreadableStateAtABrowser(apitest.UnreadableRowRestricted)},
		{Name: "the restricted member's personal token", NamesSession: true, Public: true, Restricted: true, Request: apitest.UnreadableStateBearer(restrictedPersonal)},
		{Name: boxToken, Request: testserver.UnreadableStatePresenting(rig.Caller, boxToken)},
		{Name: podToken, PersonPod: true, Request: testserver.UnreadableStatePresenting(rig.Caller, podToken)},
		by.ownerPersonalToken,
		{Name: ownerBrokerToken, Request: testserver.UnreadableStatePresenting(rig.Caller, ownerBrokerToken)},
	}
	by.fullMember = apitest.UnreadableRowCaller{Name: "the unlisted person's broker token naming the public project, a full member's", Names: apitest.BrokerTestProject, Request: testserver.UnreadableStatePresenting(rig.Caller, full)}
	by.listingPod = apitest.UnreadableRowCaller{Name: listingPodToken, PersonPod: true, Request: testserver.UnreadableStatePresenting(rig.Caller, listingPodToken)}
	const approveToken, unlistedApproveToken = "the owner's approve-only token", "the unlisted person's approve-only token"
	rig.Broker.Says(approveToken, apitest.ApproveOnlyAnswer(rig.Caller.Jkt))
	by.approveOnly = apitest.UnreadableRowCaller{Name: approveToken, ApproveOnly: true, Request: testserver.UnreadableStatePresenting(rig.Caller, approveToken)}
	unlistedApprove := apitest.ApproveOnlyAnswer(rig.Caller.Jkt)
	unlistedApprove.Person = apitest.UnlistedPerson
	rig.Broker.Says(unlistedApproveToken, unlistedApprove)
	by.unlistedApprove = apitest.UnreadableRowCaller{Name: unlistedApproveToken, ApproveOnly: true, Request: testserver.UnreadableStatePresenting(rig.Caller, unlistedApproveToken)}
	personOnly := apitest.MintPersonalToken(t, rig.Handler, apitest.UnlistedPerson, "the unlisted person's token without approve", []string{model.ScopePerson}).Token
	by.personOnly = apitest.UnreadableRowCaller{Name: "the unlisted person's personal token without approve", NamesSession: true, Request: apitest.UnreadableStateBearer(personOnly)}
	by.sharedAgent = apitest.UnreadableRowCaller{Name: "the shared agent token, naming another session", NamesSession: true, Scopeless: true, Request: apitest.UnreadableStateBearer("agent-token")}
	by.serviceAgent = apitest.UnreadableRowCaller{Name: "a service-account token of the bare issuer, naming another session", NamesSession: true, Scopeless: true,
		Request: apitest.UnreadableStateBearer(issuer.MintMethod(t, apitest.ServiceTokenAudience))}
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
	issuer := apitest.NewServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	private, public := seeds.Place(apitest.PrivateTestProject), seeds.Place(apitest.BrokerTestProject)
	var writes []testserver.UnreadableRowWrite
	for index, write := range seeds.RouteWrites() {
		if index%unreadableRowLanes == lane {
			writes = append(writes, write)
		}
	}
	rows := seeds.Rows(writes, private, public)
	rig.MakePrivate(t)
	by := newUnreadableRowCallers(t, rig, issuer)
	sender := &testserver.UnreadableRowSender{Rig: rig, Missing: uuid.NewString()}

	for index, write := range writes {
		t.Run(write.Route, func(t *testing.T) {
			refused, err := json.Marshal(write.RefusedBody)
			if err != nil {
				t.Fatalf("encode the refused body: %v", err)
			}
			for _, caller := range by.every {
				row := rows[index].Private
				if caller.Public {
					row = rows[index].Public
				}
				sender.Pair(t, caller, write, "a valid request", write.Body, row)
				if caller.Names != "" {
					sender.Pair(t, caller, write, "the body "+string(refused)+", which the body's decoder refuses", write.RefusedBody, row)
				}
			}
			sender.NotMissing(t, by.owner, write, rows[index].Private)
			reader := by.fullMember
			if write.PersonScope {
				reader = by.owner
			}
			sender.NotMissing(t, reader, write, rows[index].Public)
			if !write.PodDecision {
				sender.NotMissing(t, by.listingPod, write, rows[index].Pod)
			}
		})
	}
	for index, write := range writes {
		if write.Missing == apicode.ResultNotFound {
			continue
		}
		t.Run(write.Route, func(t *testing.T) {
			for _, caller := range []apitest.UnreadableRowCaller{by.sharedAgent, by.serviceAgent} {
				sender.Pair(t, caller, write, "a valid request", write.Body, rows[index].Private)
			}
		})
	}
	for index, write := range writes {
		if write.Missing != apicode.ResultNotFound || !strings.HasSuffix(write.Route, ", recorded on the public child against its parent's check") {
			continue
		}
		t.Run(write.Route, func(t *testing.T) {
			refused, err := json.Marshal(write.RefusedBody)
			if err != nil {
				t.Fatalf("encode the refused body: %v", err)
			}
			sender.Pair(t, by.fullMember, write, "a valid request", write.Body, rows[index].Private)
			sender.Pair(t, by.fullMember, write, "the body "+string(refused)+", which the body's decoder refuses", write.RefusedBody, rows[index].Private)
		})
	}
}

func TestAHiddenRowNamedInAnotherSpellingAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	private := seeds.Place(apitest.PrivateTestProject)
	writes := seeds.RouteWrites()
	rows := seeds.Seed(writes, private)
	rig.MakePrivate(t)
	by := newUnreadableRowCallers(t, rig, issuer)
	sender := &testserver.UnreadableRowSender{Rig: rig, Missing: uuid.NewString()}
	for index, write := range writes {
		t.Run(write.Route, func(t *testing.T) {
			row := rows[index]
			for _, spelling := range apitest.DocumentIDSpellings {
				absentID, hiddenID := spelling.Spell(sender.Missing), spelling.Spell(row.Id)
				asHidden := strings.NewReplacer(absentID, hiddenID, sender.Missing, row.Id)
				for _, caller := range []apitest.UnreadableRowCaller{by.browser, by.personalToken, by.namingPrivate} {
					absent := sender.Send(t, caller, write, write.Body, absentID, row.IfMatch)
					hidden := sender.Send(t, caller, write, write.Body, hiddenID, row.IfMatch)
					if absent.Code < http.StatusBadRequest || hidden.Code != absent.Code || hidden.Body.String() != asHidden.Replace(absent.Body.String()) {
						t.Errorf("%s, by %s: the row %s the caller may not read answers %d %s, and an id no row holds %d %s, want one refusal",
							caller.Name, spelling.Name, hiddenID, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent.Code, strings.TrimSpace(absent.Body.String()))
					}
				}
			}
		})
	}
}

func TestAWriteToARowInAGivenStateThatItsCallerMayNotReadAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	private, public := seeds.Place(apitest.PrivateTestProject), seeds.Place(apitest.BrokerTestProject)
	seeds.RouteWrites()
	storedWrites, storedRows := seeds.Stored(private)
	reverseWrites, reverseRows := seeds.Reverse(private, public)
	approveWrites, approveRows := seeds.Approve(private)
	orderWrites, orderRows := seeds.Order(private)
	answeredWrites, answeredRows := seeds.Answered(private)
	keyedWrites, keyedRows, keys := seeds.Keyed(private)
	keyedApproveWrites, keyedApproveRows := seeds.KeyedApprove(private)
	sharedWrites, sharedRows := seeds.Shared(public)
	sharedHiddenWrites, sharedHiddenRows := seeds.SharedHidden(private)
	file := seeds.FileOf(apitest.UnreadableRowConversation)
	noProjectWrites, noProjectRows := seeds.NoProject(private, file)
	controlWrites, controlRows := seeds.Control(private, file)
	seeds.Sessions()
	admittedWrites, admittedRows := seeds.Admitted(private)
	refusedPartyWrites, refusedPartyRows, refusedPartyControl, refusedPartyControlRow := seeds.RefusedParty(private)
	shortWrites := seeds.Short(public, file)
	rig.MakePrivate(t)
	by := newUnreadableRowCallers(t, rig, issuer)
	browser, personalToken, namingPrivate, owner := by.browser, by.personalToken, by.namingPrivate, by.owner
	sharedAgent, approveOnly := by.sharedAgent, by.approveOnly
	controlCallers := []apitest.UnreadableRowCaller{rig.UnreadableRowSession(apitest.UnreadableRowRecipient), rig.UnreadableRowSession(apitest.UnreadableRowConversation),
		rig.UnreadableRowSession(apitest.UnreadableRowConversation)}
	sender := &testserver.UnreadableRowSender{Rig: rig, Missing: uuid.NewString()}

	const absentPrefix = "0bad1d00"
	for _, each := range shortWrites {
		write, rows := each.Write, each.Rows
		t.Run(write.Route, func(t *testing.T) {
			both, hiddenOnly := rows.Readable[:8], rows.Hidden[:25]
			absent := absentPrefix + hiddenOnly[len(absentPrefix):]
			for _, caller := range []apitest.UnreadableRowCaller{browser, personalToken} {
				status, code, _ := write.MissingAnswer(caller)
				short := sender.Send(t, caller, write, write.Body, both, "")
				whole := sender.Send(t, caller, write, write.Body, rows.Readable, "")
				if short.Code != whole.Code || short.Body.String() != whole.Body.String() {
					t.Errorf("%s, by the short id %s that the readable row %s and the hidden row %s share: %d %s, and by the readable row's whole id %d %s, want one answer",
						caller.Name, both, rows.Readable, rows.Hidden, short.Code, strings.TrimSpace(short.Body.String()), whole.Code, strings.TrimSpace(whole.Body.String()))
				}
				if got, _ := apitest.UnreadableRowRefusal(short); short.Code == status && got == code {
					t.Errorf("%s, by the short id %s that the readable row %s carries: %d %s, the answer for an id no row holds",
						caller.Name, both, rows.Readable, short.Code, strings.TrimSpace(short.Body.String()))
				}
				hidden := sender.Send(t, caller, write, write.Body, hiddenOnly, "")
				none := sender.Send(t, caller, write, write.Body, absent, "")
				if got, _ := apitest.UnreadableRowRefusal(none); none.Code != status || got != code {
					t.Errorf("%s, by the short id %s that no row carries: %d %s, want %d %s",
						caller.Name, absent, none.Code, strings.TrimSpace(none.Body.String()), status, code)
				}
				if want := strings.ReplaceAll(none.Body.String(), absent, hiddenOnly); hidden.Code != none.Code || hidden.Body.String() != want {
					t.Errorf("%s, by the short id %s that only the hidden row %s carries: %d %s, and by the short id %s that no row carries %d %s, want one answer",
						caller.Name, hiddenOnly, rows.Hidden, hidden.Code, strings.TrimSpace(hidden.Body.String()), absent, none.Code, strings.TrimSpace(none.Body.String()))
				}
				for _, answer := range []*httptest.ResponseRecorder{short, hidden} {
					if strings.Contains(answer.Body.String(), rows.Hidden) {
						t.Errorf("%s: an answer to a short id names the hidden row's id %s: %s", caller.Name, rows.Hidden, strings.TrimSpace(answer.Body.String()))
					}
				}
			}
		})
	}

	for index, write := range storedWrites {
		t.Run(write.Route, func(t *testing.T) {
			for _, caller := range []apitest.UnreadableRowCaller{browser, personalToken, namingPrivate} {
				sender.Pair(t, caller, write, "a valid request", write.Body, storedRows[index])
			}
		})
	}

	for index, write := range orderWrites {
		t.Run(write.Route, func(t *testing.T) {
			for _, caller := range []apitest.UnreadableRowCaller{browser, personalToken} {
				sender.OrderPair(t, caller, write, orderRows[index])
			}
		})
	}
	for index, write := range answeredWrites {
		t.Run(write.Route, func(t *testing.T) {
			for _, caller := range []apitest.UnreadableRowCaller{by.unlistedApprove, by.personOnly} {
				sender.Pair(t, caller, write, "a request of no Idempotency-Key", write.Body, answeredRows[index])
			}
		})
	}
	for index, write := range keyedWrites {
		t.Run(write.Route, func(t *testing.T) {
			status, code, message := write.MissingAnswer(browser)
			sender.Answers(t, browser, write, "the request repeated under its key", keyedRows[index],
				sender.SendWith(t, browser, write, write.Body, sender.Missing, apitest.UnreadableRowKeyed(uuid.NewString())),
				sender.SendWith(t, browser, write, write.Body, keyedRows[index].Id, apitest.UnreadableRowKeyed(keys[index])), status, code, message)
		})
	}

	recordingProject := namingPrivate
	recordingProject.Name = "the unlisted person's broker token naming the recording project"
	for index, write := range reverseWrites {
		t.Run(write.Route, func(t *testing.T) {
			status := http.StatusOK
			if write.V1() {
				status = http.StatusCreated
			}
			recorded := reverseRows[index][0]
			sender.Pair(t, recordingProject, write, "a valid request to a result whose check is public", write.Body, recorded)
			sender.Pair(t, recordingProject, write, "a refused body to a result whose check is public", write.RefusedBody, recorded)
			denial := func(what, id string) scopeDenial {
				return scopeDenial{what: what, call: sender.Send(t, recordingProject, write, write.Body, id, "")}
			}
			unretracted := denial("the unretracted result "+recorded.Id, recorded.Id)
			want := write.CodeName(apicode.ResultNotFound)
			for at, caller := range []apitest.UnreadableRowCaller{browser, personalToken} {
				row := reverseRows[index][at]
				hidden := sender.Pair(t, caller, write, "a valid request", write.Body, row)
				if code, _ := apitest.UnreadableRowRefusal(hidden); hidden.Code != http.StatusNotFound || code != want {
					t.Errorf("%s, of the result %s on a private issue against a public check: %d %s, want 404 %s",
						caller.Name, row.Id, hidden.Code, strings.TrimSpace(hidden.Body.String()), want)
				}
				sender.Taken(t, owner, write, row, status)
				sender.Pair(t, caller, write, "a request to the result after its owner retracted it", write.Body, row)
			}
			sender.Pair(t, recordingProject, write, "a valid request to the retracted result whose check is public", write.Body, recorded)
			sender.Pair(t, recordingProject, write, "a refused body to the retracted result whose check is public", write.RefusedBody, recorded)
			requireOneScopeDenial(t, recordingProject.Name+", "+write.Route, write, unretracted,
				denial("the retracted result "+recorded.Id, recorded.Id),
				denial("a full id no result holds", sender.Missing))
		})
	}
	for index, write := range sharedWrites {
		t.Run(write.Route, func(t *testing.T) {
			row := sharedRows[index]
			want := write.CodeName(apicode.RetractionForbidden)
			for _, caller := range []apitest.UnreadableRowCaller{sharedAgent, by.serviceAgent} {
				refused := sender.Send(t, caller, write, write.Body, row.Id, row.IfMatch)
				if code, _ := apitest.UnreadableRowRefusal(refused); refused.Code != http.StatusForbidden || code != want {
					t.Errorf("%s, of the result %s it reads: %d %s, want 403 %s", caller.Name, row.Id, refused.Code, strings.TrimSpace(refused.Body.String()), want)
				}
			}
		})
	}
	for index, write := range sharedHiddenWrites {
		t.Run(write.Route, func(t *testing.T) {
			for _, caller := range []apitest.UnreadableRowCaller{sharedAgent, by.serviceAgent} {
				sender.Pair(t, caller, write, "a valid request", write.Body, sharedHiddenRows[index])
			}
		})
	}

	for index, write := range approveWrites {
		t.Run(write.Route+", by "+approveOnly.Name, func(t *testing.T) {
			sender.Pair(t, approveOnly, write, "a request of no Idempotency-Key", write.Body, approveRows[index])
			sender.NotMissing(t, owner, write, approveRows[index])
		})
	}
	for index, write := range keyedApproveWrites {
		t.Run(write.Route+", by "+approveOnly.Name, func(t *testing.T) {
			row := keyedApproveRows[index]
			status, code, message := write.MissingAnswer(approveOnly)
			sender.Answers(t, approveOnly, write, "a request under an Idempotency-Key", row,
				sender.SendWith(t, approveOnly, write, write.Body, sender.Missing, apitest.UnreadableRowKeyed(uuid.NewString())),
				sender.SendWith(t, approveOnly, write, write.Body, row.Id, apitest.UnreadableRowKeyed(uuid.NewString())), status, code, message)
			sender.NotMissing(t, owner, write, row)
		})
	}

	for index, write := range noProjectWrites {
		t.Run(write.Route, func(t *testing.T) {
			for _, caller := range []apitest.UnreadableRowCaller{browser, personalToken, owner, by.ownerPersonalToken} {
				hidden := sender.Pair(t, caller, write, "a valid request", write.Body, noProjectRows[index])
				if strings.Contains(hidden.Body.String(), apitest.BrokerTestPerson) {
					t.Errorf("%s: the row %s's answer names its author %s: %s", caller.Name, noProjectRows[index].Id, apitest.BrokerTestPerson, strings.TrimSpace(hidden.Body.String()))
				}
			}
		})
	}
	for index, write := range controlWrites {
		t.Run(write.Route, func(t *testing.T) {
			sender.NotMissing(t, controlCallers[index], write, controlRows[index])
		})
	}
	for index, write := range admittedWrites {
		t.Run(write.Route, func(t *testing.T) {
			sender.NotMissing(t, by.thirdPerson, write, admittedRows[index])
		})
	}
	for index, write := range refusedPartyWrites {
		t.Run(write.Route, func(t *testing.T) {
			for _, caller := range []apitest.UnreadableRowCaller{browser, personalToken} {
				hidden := sender.Pair(t, caller, write, "a valid request", write.Body, refusedPartyRows[index])
				for _, party := range []string{apitest.UnlistedPerson, apitest.UnreadableRowSesPubOwner} {
					if strings.Contains(hidden.Body.String(), party) {
						t.Errorf("%s: the row %s's answer names its party %s: %s", caller.Name, refusedPartyRows[index].Id, party, strings.TrimSpace(hidden.Body.String()))
					}
				}
			}
		})
	}
	t.Run(refusedPartyControl.Route, func(t *testing.T) {
		sender.NotMissing(t, owner, refusedPartyControl, refusedPartyControlRow)
	})
}

func TestAPersonWhoClosesAHiddenAskForASessionLearnsNothingOfItsAuthor(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	seed := seeds.Question("Which words may this caller not read?")
	hidden, _ := seed(t, seeds.Place(apitest.PrivateTestProject))
	readable, _ := seed(t, seeds.Place(apitest.BrokerTestProject))
	rig.MakePrivate(t)
	caller := newUnreadableRowCallers(t, rig, issuer).personalToken
	closing := http.NewServeMux()
	for _, route := range testserver.ServedRoutes(rig.Served) {
		if name := route.Method + " " + route.Pattern; name == "POST /api/v1/asks/{id}/resolve" {
			closing.Handle(name, rig.HandlerWithNoGate(t, route))
		}
	}
	resolve := func(ask string) (code, answer string) {
		response := httptest.NewRecorder()
		closing.ServeHTTP(response, caller.Request(t, http.MethodPost, "/api/v1/asks/"+ask+"/resolve?session=session-of-the-request",
			map[string]any{"kind": "resolved", "reason": apitest.UnreadableRowReason, "actor": map[string]any{"kind": "session", "id": "session-of-the-body"}}))
		code, _ = apitest.UnreadableRowRefusal(response)
		return code, response.Body.String()
	}
	if code, answer := resolve(readable); code != apicode.ActorSessionMismatch.V1Name() {
		t.Fatalf("an ask that %s reads, closed for two sessions at once, answers %s, want %s", caller.Name, answer, apicode.ActorSessionMismatch.V1Name())
	}
	missing := uuid.NewString()
	_, absent := resolve(missing)
	if _, answer := resolve(hidden); answer != strings.ReplaceAll(absent, missing, hidden) {
		t.Errorf("the ask that %s may not read answers %s, and an id that no ask has %s, want one answer", caller.Name, answer, absent)
	}
}

func TestEachHandlerOfARouteThatHidesRowsAsksForTheRowWithNoGateBeforeIt(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	private := seeds.Place(apitest.PrivateTestProject)
	writes := seeds.RouteWrites()
	blankEdit := seeds.As("PATCH /api/v2/messages/{id}", "with a blank body", seeds.Message("A note the blank edit names."))
	blankEdit.Body = map[string]any{"body": " "}
	writes = append(writes, blankEdit,
		seeds.As("PUT /api/v2/comments/{id}/state open", "of a comment that is open already", seeds.Comment("A remark that is open already.")),
		seeds.As("PUT /api/v2/comments/{id}/state accepted", "of a suggestion accepted already", seeds.AcceptedSuggestion("echo")))
	rows := seeds.Seed(writes, private)
	rig.MakePrivate(t)
	by := newUnreadableRowCallers(t, rig, issuer)

	chains := http.NewServeMux()
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(rig.Served).TestHooks.Enabled, func(route core.ApiRouteForTest) bool { return route.HidesRow != nil })
	for _, route := range core.RoutesAndEntries(testserver.ServedRoutes(rig.Served)) {
		if route.HidesRow == nil || route.Ref.NamesOperation() {
			continue
		}
		chains.Handle(apptest.RouteName(route), rig.HandlerWithNoGate(t, route))
	}
	apptest.ServeOperations(t, rig.Served, chains, func(route core.ApiRouteForTest) http.Handler {
		if route.HidesRow == nil {
			return http.NotFoundHandler()
		}
		return rig.HandlerWithNoGate(t, route)
	})
	sender := &testserver.UnreadableRowSender{Rig: rig, Chains: chains, Missing: uuid.NewString()}
	for index, write := range writes {
		t.Run(write.Route, func(t *testing.T) {
			for _, caller := range []apitest.UnreadableRowCaller{by.browser, by.personalToken} {
				sender.Pair(t, caller, write, "a request that no gate before the handler holds", write.Body, rows[index])
			}
			visits.AddNamed(write.Method + " " + write.Path)
		})
	}
}

// TestEachWriteOfACheckInAsksForItsIssueWithNoGateBeforeIt checks that the handler of a check-in's
// write, a part of its issue's PATCH, answers an issue its caller may not read as it answers a key
// that no issue holds, with no gate in front of it.
func TestEachWriteOfACheckInAsksForItsIssueWithNoGateBeforeIt(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig, seeds := newUnreadableRowSeeds(t, issuer)
	writes := seeds.CheckInWrites()
	rows := seeds.Seed(writes, seeds.Place(apitest.PrivateTestProject))
	rig.MakePrivate(t)
	by := newUnreadableRowCallers(t, rig, issuer)
	chains := http.NewServeMux()
	for _, route := range testserver.ServedRoutes(rig.Served) {
		if route.Method == http.MethodPatch && route.Pattern == "/api/v2/issues/{key}" {
			chains.Handle(route.Method+" "+route.Pattern, rig.HandlerWithNoGate(t, route))
		}
	}
	sender := &testserver.UnreadableRowSender{Rig: rig, Chains: chains, Missing: apitest.PrivateTestProject + "-999999"}
	for index, write := range writes {
		t.Run(write.Route, func(t *testing.T) {
			for _, caller := range []apitest.UnreadableRowCaller{by.browser, by.personalToken} {
				sender.Pair(t, caller, write, "a request that no gate before the handler holds", write.Body, rows[index])
			}
		})
	}
}

func TestAKeyedSuccessOfEveryRouteThatHidesRowsIsKeptAsMadeAfterItsReadCheck(t *testing.T) {
	t.Parallel()
	rig, seeds := newUnreadableRowSeeds(t, apitest.NewServiceTokenIssuer(t))
	place := seeds.Place(apitest.BrokerTestProject)
	sent := seeds.RouteWrites()
	sent = append(sent, seeds.As("PUT /api/v2/comments/{id}/state open", "of a comment that is open already", seeds.Comment("A remark opened again under a key.")))
	writes := map[string][]testserver.UnreadableRowWrite{}
	for _, write := range sent {
		name := write.Method + " " + write.Path
		writes[name] = append(writes[name], write)
	}
	owner := apitest.UnreadableRowCaller{Name: "the owner at a browser", Request: apitest.UnreadableStateAtABrowser(apitest.BrokerTestPerson)}
	sender := &testserver.UnreadableRowSender{Rig: rig}
	keyedAndHidesRows := func(route core.ApiRouteForTest) bool {
		return route.HidesRow != nil && usecases.KeyedMethodForTest(route)
	}
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(rig.Served).TestHooks.Enabled, keyedAndHidesRows)
	for _, route := range core.RoutesAndEntries(testserver.ServedRoutes(rig.Served)) {
		if !keyedAndHidesRows(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		t.Run(name, func(t *testing.T) {
			if len(writes[name]) == 0 {
				t.Fatal("no write of routeWrites names this route")
			}
			for _, write := range writes[name] {
				id, ifMatch := write.Seed(t, place)
				key := uuid.NewString()
				header := apitest.UnreadableRowKeyed(key)
				if ifMatch != "" {
					header.Set("If-Match", ifMatch)
				}
				answer := sender.SendWith(t, owner, write, write.Body, id, header)
				if answer.Code < http.StatusOK || answer.Code >= http.StatusMultipleChoices {
					t.Errorf("%s: %d %s, want a success", write.Route, answer.Code, strings.TrimSpace(answer.Body.String()))
					continue
				}
				var before bool
				if err := rig.Database.Pool.QueryRow(t.Context(), `select answered_before_read_check from request_keys where idempotency_key = $1 and status = $2`,
					key, answer.Code).Scan(&before); err != nil {
					t.Errorf("%s: read its kept answer: %v", write.Route, err)
				} else if before {
					t.Errorf("%s: its success is kept as made before the read check, so a repeat replays it to a caller who may no longer read the row", write.Route)
				}
			}
			visits.Add(route)
		})
	}
}

// keyClaimGate holds the first claim of a request key, once armed, until release closes.
type keyClaimGate struct {
	armed            atomic.Bool
	started, release chan struct{}
}

func (g *keyClaimGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "insert into request_keys") && g.armed.CompareAndSwap(true, false) {
		g.started <- struct{}{}
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*keyClaimGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestAKeyedRepeatWhoseCallerLosesTheRowAfterItsGatesAnswersAsAnIDNoRowHolds: the gates before the
// handler read the caller's access before a repeat claims its key, so the repeat reads that access
// again before it shows the kept answer. A comment's author repeats its change while it reads the
// project and gets the kept answer; it repeats it again while the project turns private between the
// gates and the key's claim, and gets the status and code of an id that no row holds.
func TestAKeyedRepeatWhoseCallerLosesTheRowAfterItsGatesAnswersAsAnIDNoRowHolds(t *testing.T) {
	t.Parallel()
	gate := &keyClaimGate{started: make(chan struct{}, 1), release: make(chan struct{})}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: apitest.LiveSessionListener(t).URL, Tracer: gate})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	issue := rig.Issue(t, apitest.PrivateTestProject, "A remark changed under a key", nil)
	created := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A remark its author changes under a key."}, "", ""), apitest.UnlistedPerson))
	apitest.RequireTaken(t, "the unlisted person's comment", created, http.StatusCreated)
	comment := apitest.DecodeBody[model.Comment](t, created).ID
	changeOf := func(id, key string) *httptest.ResponseRecorder {
		request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v2/comments/"+id,
			map[string]any{"body": "The remark, changed under a key.", "words_revision": nil}, "", ""), apitest.UnlistedPerson)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	change := func(key string) *httptest.ResponseRecorder { return changeOf(comment, key) }

	const key = "change-the-remark"
	first := change(key)
	apitest.RequireTaken(t, "the author's change", first, http.StatusOK)
	if kept := change(key); kept.Code != http.StatusOK || kept.Header().Get(contracts.IdempotencyReplayedHeader) == "" ||
		!apitest.SameJSON(t, kept.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("the author's repeat while it reads the project answers %d %s, want the kept %s", kept.Code, kept.Body, first.Body)
	}

	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	gate.armed.Store(true)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- change(key) }()
	testwait.Receive(t, "the repeat at its key's claim", gate.started)
	rig.MakePrivate(t)
	release()
	repeat := testwait.Receive(t, "the repeat after the project turned private", answered)
	if fresh := change(uuid.NewString()); fresh.Code != http.StatusNotFound {
		t.Fatalf("a fresh change after the project turned private answers %d %s, want 404", fresh.Code, fresh.Body)
	}
	absent := changeOf(uuid.NewString(), uuid.NewString())
	got, _ := apitest.UnreadableRowRefusal(repeat)
	if want, _ := apitest.UnreadableRowRefusal(absent); repeat.Code != absent.Code || got != want {
		t.Fatalf("the repeat answers %d %s, want the status and code of an id no row holds, %d %s", repeat.Code, repeat.Body, absent.Code, absent.Body)
	}
	if strings.Contains(repeat.Body.String(), "remark") {
		t.Errorf("the refused repeat shows the comment: %s", repeat.Body)
	}
}

func TestV2ReadChecksKeepUUIDAdmissionBeforeHandlerRules(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: apitest.LiveSessionListener(t).URL})
	seeds := &testserver.UnreadableRowSeeds{T: t, Rig: rig}
	place := seeds.Place(apitest.BrokerTestProject)
	comment, etag := seeds.CommentBody("A comment whose UUID spelling is checked.")(t, place)
	message, _ := seeds.Message("A message whose UUID spelling is checked.")(t, place)
	ask, _ := seeds.Question("Which UUID spelling names this ask?")(t, place)
	result, _ := seeds.Result(false)(t, place)
	reader := apitest.UnreadableRowCaller{Name: "the author at a browser", Request: func(t *testing.T, method, path string, body any) *http.Request {
		return apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.BrokerTestPerson)
	}}
	sender := &testserver.UnreadableRowSender{Rig: rig, Missing: uuid.NewString()}
	for _, test := range []struct {
		method, path string
		id, ifMatch  string
		body         map[string]any
		invalid      map[string]any
		missing      string
		invalidCode  string
	}{
		{method: http.MethodPatch, path: "/api/v2/comments/{id}", id: comment,
			body: map[string]any{"body": "A replacement comment.", "words_revision": nil}, invalid: map[string]any{"body": " "},
			missing: "COMMENT_NOT_FOUND", invalidCode: "INVALID_INPUT"},
		{method: http.MethodPut, path: "/api/v2/comments/{id}/body", id: comment, ifMatch: etag,
			body: map[string]any{"body": "A replacement comment.", "words_revision": nil}, invalid: map[string]any{"body": " ", "words_revision": nil},
			missing: "COMMENT_NOT_FOUND", invalidCode: "INVALID_INPUT"},
		{method: http.MethodDelete, path: "/api/v2/comments/{id}", id: comment, missing: "COMMENT_NOT_FOUND"},
		{method: http.MethodPut, path: "/api/v2/comments/{id}/state", id: comment,
			body: map[string]any{"state": "resolved"}, missing: "COMMENT_NOT_FOUND"},
		{method: http.MethodPatch, path: "/api/v2/messages/{id}", id: message,
			body: map[string]any{"body": "A replacement message."}, invalid: map[string]any{"body": " "},
			missing: "MESSAGE_NOT_FOUND", invalidCode: "INVALID_MESSAGE"},
		{method: http.MethodDelete, path: "/api/v2/messages/{id}", id: message, missing: "MESSAGE_NOT_FOUND"},
		{method: http.MethodPatch, path: "/api/v2/asks/{id}", id: ask,
			body:    map[string]any{"question": "Which spelling now?"},
			invalid: map[string]any{"question": "Which spelling now?", "asked_of": apitest.BrokerTestPerson},
			missing: "ASK_NOT_FOUND", invalidCode: "INVALID_ASK"},
		{method: http.MethodPut, path: "/api/v2/asks/{id}/state", id: ask,
			body: map[string]any{"state": "resolved", "reason": "The question is settled."}, missing: "ASK_NOT_FOUND"},
		{method: http.MethodPut, path: "/api/v2/results/{id}/state", id: result,
			body:    map[string]any{"state": "retracted", "reason": "The run named the wrong commit."},
			invalid: map[string]any{"state": "retracted", "reason": " "},
			missing: "RESULT_NOT_FOUND", invalidCode: "RETRACTION_INPUT"},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			write := testserver.UnreadableRowWrite{Method: test.method, Path: test.path}
			if test.invalid != nil {
				control := sender.Send(t, reader, write, test.invalid, test.id, test.ifMatch)
				if code, _ := apitest.UnreadableRowRefusal(control); control.Code != http.StatusBadRequest || code != test.invalidCode {
					t.Fatalf("canonical UUID with invalid handler input: %d %s, want 400 %s",
						control.Code, control.Body.String(), test.invalidCode)
				}
			}
			bodies := []map[string]any{test.body}
			if test.invalid != nil {
				bodies = append(bodies, test.invalid)
			}
			for _, body := range bodies {
				for _, id := range []string{test.id, sender.Missing} {
					spelled := apitest.HyphenatedEveryFour(id)
					answer := sender.Send(t, reader, write, body, spelled, test.ifMatch)
					if code, _ := apitest.UnreadableRowRefusal(answer); answer.Code != http.StatusNotFound || code != test.missing {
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
				answer := sender.Send(t, reader, write, test.body, malformed.id, test.ifMatch)
				if code, _ := apitest.UnreadableRowRefusal(answer); answer.Code != malformed.status || code != malformed.code {
					t.Errorf("the id %s: %d %s, want %d %s", malformed.id, answer.Code, answer.Body.String(), malformed.status, malformed.code)
				}
			}
		})
	}
}

type scopeDenial struct {
	what string
	call *httptest.ResponseRecorder
}

func requireOneScopeDenial(t *testing.T, who string, write testserver.UnreadableRowWrite, denials ...scopeDenial) {
	t.Helper()
	want := write.CodeName(apicode.ProjectScope)
	_, first := apitest.UnreadableRowRefusal(denials[0].call)
	for _, denial := range denials {
		code, message := apitest.UnreadableRowRefusal(denial.call)
		if denial.call.Code != http.StatusForbidden || code != want {
			t.Errorf("%s, of %s: the call answered %d %s, want 403 %s", who, denial.what, denial.call.Code, strings.TrimSpace(denial.call.Body.String()), want)
		}
		if message != first {
			t.Errorf("%s: the call of %s says %q, and the call of %s %q, want one message", who, denial.what, message, denials[0].what, first)
		}
	}
}
