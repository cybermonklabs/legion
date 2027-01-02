//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	answersUnknown = "unknown@example.com"
	answersListed  = "listed@example.com" // reads callerfixture.CallerOtherProject alone of the private projects
)

// Every caller reads a row at the old addresses and at /answers, so that they do not agree only because none of them would take
// the caller. These are the exceptions.
var (
	// answersRefused are told one thing at every address.
	answersRefused = map[string]string{
		"none": "401 NO_IDENTITY", "none-unkeyed": "401 NO_IDENTITY", "session-none": "401 BROKER_TOKEN_NOT_A_SESSION",
		"service-account-listed": "401 UNAUTHORIZED", "service-account-unlisted": "401 UNAUTHORIZED",
		"results": "403 RESULTS_ONLY_TOKEN", "approve-only": "403 APPROVE_ONLY_TOKEN", "read-only-cut": "403 AS_OF_TOKEN_NOT_SERVED",
	}
	// answersWithoutRow read no row in the private world, by the reason beside each, and rows in the public one.
	answersWithoutRow = map[string]string{
		"shared": "it names no project", "personal-person": "it names no project", "personal-person-login": "it names no project",
		"personal-noscope": "it names no project", "personal-person-approve": "it names no project",
		"service-only": "it names no project", "service-only-login": "it names no project",
		"account-entry": "it names no project", "roster-reader": "it names no project",
		"outsider": "its person reads no private project", "person-pod-hidden": "its person reads no private project", "agent-of-outsider": "its person reads no private project",
		"unknown": "its person reads no private project", "agent-of-unknown": "its person reads no private project",
	}
)

// reviewedAt is an artifact of a new issue in project that four persons reviewed.
func reviewedAt(t *testing.T, w *callerfixture.CallerWorld, project string) string {
	t.Helper()
	created := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": project, "title": "Reviewed by four", "spec": "# Spec\n\nA passage.", "force": true}, "alice")
	apitest.RequireTaken(t, "create an issue of "+project, created, http.StatusCreated)
	artifact := apitest.DecodeBody[apitest.TourIssue](t, created).Document
	apitest.ReviewDocument(t, w.Handler, artifact, "alice", "approved", "")
	for _, person := range []string{callerfixture.CallerOutsider, answersListed, answersUnknown} {
		apitest.ReviewDocument(t, w.Handler, artifact, person, "changes_requested", "Shorten it.")
	}
	testserver.AwaitSettled(t, w.Database, artifact)
	return artifact
}

// reviewsIn is the ids of the reviews in a list of them, or in the answers about an artifact.
func reviewsIn(t *testing.T, body []byte) []string {
	t.Helper()
	type row struct {
		ID        string
		Artifacts []struct {
			Review string `json:"review_id"`
		}
	}
	var page struct{ Items []row }
	if json.Unmarshal(body, &page.Items) != nil {
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("read a list from %s: %v", apitest.CutBody(string(body)), err)
		}
	}
	ids := []string{}
	for _, listed := range page.Items {
		if listed.Artifacts == nil {
			ids = append(ids, listed.ID)
		}
		for _, artifact := range listed.Artifacts {
			ids = append(ids, artifact.Review)
		}
	}
	slices.Sort(ids)
	return ids
}

func signedInCaller(t *testing.T) callerfixture.CapturedCaller {
	t.Helper()
	callers := callerfixture.CapturedCallers()
	at := slices.IndexFunc(callers, func(caller callerfixture.CapturedCaller) bool { return caller.Id == "cookie" })
	if at < 0 {
		t.Fatal("no captured caller is the cookie's")
	}
	return callers[at]
}

// answersCallers are each kind of caller (callerfixture.CapturedCallers), and those that no other walk needs: two more
// persons, an agent of each of four, and two headers.
func answersCallers(t *testing.T, w *callerfixture.CallerWorld) []callerfixture.CapturedCaller {
	t.Helper()
	cookie := signedInCaller(t)
	headed := func(name, header, value string) callerfixture.CapturedCaller {
		return callerfixture.CapturedCaller{Id: name, Present: func(t *testing.T, w *callerfixture.CallerWorld, send callerfixture.CallerSend, target callerfixture.CallerTarget) *http.Request {
			request := cookie.Present(t, w, send, target)
			request.Header.Set(header, value)
			return request
		}}
	}
	agentOf := func(name, session, person string) callerfixture.CapturedCaller {
		return callerfixture.CapturedCaller{Id: name, Present: callerfixture.CallerBrokered(func(_ *testing.T, w *callerfixture.CallerWorld, target callerfixture.CallerTarget) string {
			return w.PersonSessionToken(session, person, slices.Sorted(slices.Values([]string{target.Project, callerfixture.CallerOtherProject})), false)
		})}
	}
	apitest.SeedExec(t, w.Database, "the seed of "+answersUnknown, `delete from people where email = $1`, answersUnknown)
	unknown := testserver.PersonalTokenOwnedBy(t, w.Database, answersUnknown, model.ScopePerson)
	return append(slices.Clone(callerfixture.CapturedCallers()),
		headed("cookie-if-match", "If-Match", `"another"`), headed("cookie-run", contracts.GoingRunHeader, uuid.NewString()),
		agentOf("agent-of-restricted", "ses_caller_limited01", callerfixture.CallerRestricted), agentOf("agent-of-outsider", "ses_caller_outside01", callerfixture.CallerOutsider),
		agentOf("agent-of-unknown", "ses_caller_unknown01", answersUnknown), agentOf("agent-of-listed", "ses_caller_listed001", answersListed),
		callerfixture.CapturedCaller{Id: "unknown", Present: callerfixture.CallerPresentsBearer(func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerTarget) string { return unknown })})
}

// TestEveryCallerReadsInTheAnswersAboutAnArtifactTheReviewsOfItsOldLists: for each kind of caller, the reviews in the answers
// about an artifact are exactly those of its two old lists, or all three refuse it with one status and one code. An artifact
// that is answered 404 is answered as one that does not exist, byte for byte and header for header.
func TestEveryCallerReadsInTheAnswersAboutAnArtifactTheReviewsOfItsOldLists(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for projects, server := range map[string]callerfixture.CallerServer{"private": {}, "public": {Public: true}} {
		t.Run(projects, func(t *testing.T) {
			t.Parallel()
			_, logs := apitest.ServerLog()
			w := callerfixture.NewCallerWrites(t, server, service, iap, logs)
			project := w.Tour.Project(t)
			testserver.SeedMember(t, w.Database, w.Deps, answersListed, "full", callerfixture.CallerOtherProject)
			for _, key := range w.Strings(t, `select key from projects where visibility = $1`, model.ProjectPrivate) {
				apitest.AccessWrite(t, w.Database, "open "+key+" for the reviews", func(tx pgx.Tx) error {
					_, _, err := access.SetVisibility(t.Context(), tx, w.Deps.Events, key, model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
					return err
				})
			}
			artifacts := []string{reviewedAt(t, w, project), reviewedAt(t, w, callerfixture.CallerOtherProject)}
			w.Privatize(t)
			w.Cut = apitest.DatabaseCut(t, w.Database).String()
			missing := uuid.NewString()
			for _, caller := range answersCallers(t, w) {
				ask := func(address string) (*httptest.ResponseRecorder, string, []string) {
					t.Helper()
					response := httptest.NewRecorder()
					w.Handler.ServeHTTP(response, caller.Present(t, w, callerfixture.CallerSend{Method: http.MethodGet, Target: address},
						callerfixture.CallerTarget{Project: project, Projects: []string{project}}))
					if response.Code != http.StatusOK {
						return response, fmt.Sprint(response.Code, " ", apitest.GateRefusalOf(response).Code), nil
					}
					return response, "taken", reviewsIn(t, response.Body.Bytes())
				}
				told, rows := map[string]bool{}, 0
				for _, artifact := range artifacts {
					answer, is, given := ask("/api/v2/answers?sort=-event_seq&artifact=" + artifact)
					told[is], rows = true, rows+len(given)
					for _, version := range []string{"v1", "v2"} {
						old, was, held := ask("/api/" + version + "/artifacts/" + artifact + "/reviews")
						if was != is || !slices.Equal(held, given) {
							t.Errorf("%s is told %s with the reviews %v by %s, and %s with %v by /answers: %s %s", caller.Id, was, held, version, is, given,
								apitest.CutBody(old.Body.String()), apitest.CutBody(answer.Body.String()))
						}
					}
					if answer.Code != http.StatusNotFound {
						continue
					}
					absent, _, _ := ask("/api/v2/answers?sort=-event_seq&artifact=" + missing)
					for _, response := range []*httptest.ResponseRecorder{answer, absent} {
						response.Header().Del("Date")
					}
					got, want := strings.ReplaceAll(answer.Body.String(), artifact, "the id"), strings.ReplaceAll(absent.Body.String(), missing, "the id")
					if got != want || absent.Code != answer.Code || !maps.EqualFunc(answer.Header(), absent.Header(), slices.Equal) {
						t.Errorf("%s is answered %v %s, and of an artifact that does not exist %v %s, want the same", caller.Id, answer.Header(), got, absent.Header(), want)
					}
				}
				says, refused := strings.Join(slices.Sorted(maps.Keys(told)), ", "), answersRefused[caller.Id]
				rowless := projects == "private" && answersWithoutRow[caller.Id] != ""
				if refused != "" && says != refused || refused == "" && (rows == 0) != rowless {
					t.Errorf("%s reads %d reviews and is told %s; the lists of exceptions say %q and %q", caller.Id, rows, says, refused, answersWithoutRow[caller.Id])
				}
				if caller.Id == "cookie" && rows != 8 {
					t.Errorf("the signed-in caller reads %d reviews, want the four of each artifact", rows)
				}
			}
			if recorded := w.Strings(t, `select email from people where email = $1`, answersUnknown); len(recorded) != 0 {
				t.Errorf("the walk recorded %v, want nobody", recorded)
			}
		})
	}
}
