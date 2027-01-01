//go:build testhooks

package sight_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func sightWalkWant(route core.ApiRouteForTest, login string, hiddenPrivate bool) (refused bool) {
	switch route.Sight {
	case core.SightProjectSettingsForTest:
		if login == apitest.SightRestricted {
			return true
		}
		fallthrough
	case core.SightPathForTest:
		return login != apitest.SightControl && (hiddenPrivate || login == apitest.SightRestricted)
	case core.SightUntilPrivateForTest:
		return login == apitest.SightRestricted
	case core.SightOpenOnlyForTest:
		return login == apitest.SightRestricted
	}
	return false
}

func closedToLimitedMembers(route core.ApiRouteForTest, login string) bool {
	return route.FullMembersOnly && login == apitest.SightRestricted && !refusesEveryBrowser(route.Caller)
}

func refusedAsLimitedMember(response *httptest.ResponseRecorder) bool {
	return response.Code == http.StatusForbidden && apitest.GateRefusalOf(response).Code == apicode.RestrictedMember.Name()
}

func refusesEveryBrowser(rule core.CallerRuleForTest) bool {
	switch rule.Kind {
	case core.CallerBearerForTest, core.CallerLegionDaemonForTest, core.CallerRoleHolderDaemonForTest, core.CallerProjectRepositoryReaderForTest, core.CallerServiceAloneForTest,
		core.CallerIssuePlanForTest, core.CallerNoticeDaemonForTest:
		return true
	}
	return false
}

func answersEveryBrowserItsRule(route core.ApiRouteForTest) bool {
	return refusesEveryBrowser(route.Caller) || route.Sight == core.SightPathForTest && core.CallerKindFactsBrowserLateOfForTest(core.CallerKindFactsOfForTest(route.Caller.Kind))
}

func refusesEveryBrowserLate(rule core.CallerRuleForTest) bool {
	switch rule.Kind {
	case core.CallerFenceRaiserForTest:
		return true
	case core.CallerExclusionRosterReaderForTest, core.CallerAccessAccountForTest, core.CallerAdminForTest, core.CallerAdminApproveForTest, core.CallerSessionMoveConsumerForTest, core.CallerBoxSessionForTest,
		core.CallerProvenSessionForTest, core.CallerPrivacyStoreForTest, core.CallerNamedSessionForTest, core.CallerWorkflowWaitSessionForTest,
		core.CallerReportSessionForTest:
		return true
	}
	return false
}

// TestEveryRowHoldsAHiddenViewerByItsClass builds every row's own chain as register does
// (routeHandler), test hooks in, with the row's handler replaced by a counter that notes the
// value of the path's row it was handed, and sends each, at HIDDEN's values, as sightRestricted,
// sightOutsider and sightControl, once while HIDDEN is private and once after it turned public,
// and again with the {id} the path's row is written as eight characters. A viewer a row's class
// refuses meets the gate's own answer and no handler: a sightPath row's 404 of a row nobody holds
// (sightNotFound), every other class's 403 RESTRICTED_MEMBER. A row that sets FullMembersOnly
// answers sightRestricted that 403 whatever its class (closedToLimitedMembers). Every other viewer
// meets no refusal of the gate, and a read's handler runs once, handed HIDDEN's value. A write behind the gate may
// be refused by its own decoder or keyed layer for the probe body, so a write it passes is held to
// meeting no refusal of the gate. A row where a person at a browser meets its caller rule's own
// refusal whatever row its path names answers each viewer that refusal, and no handler
// (answersEveryBrowserItsRule), or, where its late part refuses them, to each viewer the sight
// gate passes (refusesEveryBrowserLate). Each pass's count is held to the rows the server mounts.
func TestEveryRowHoldsAHiddenViewerByItsClass(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixtureServing(t, apptest.RegisterModules)
	table := testserver.ServedRoutes(fixture.Rig.Served)
	mounted := api.ServerMountedRoutesForTest(fixture.Rig.Served)
	walk := func(t *testing.T, hiddenPrivate bool) {
		t.Helper()
		walked, ran := map[string]bool{}, 0
		visits := apptest.VisitsOf(t, api.ServerDepsForTest(fixture.Rig.Served).TestHooks.Enabled, apptest.EveryRoute)
		for served, route := range testserver.ServedWithRows(table) {
			name := route.Method + " " + route.Pattern
			row, addressed := core.SightRowsForTest[route.ProjectOf]
			spellings := []bool{false}
			if addressed && core.SightRowKindForTest(&row) != "" && route.IDs != nil && route.IDs.Kind == core.SightRowKindForTest(&row) {
				spellings = append(spellings, true)
			}
			for _, short := range spellings {
				path := fixture.Path(route, fixture.Hidden, short)
				hiddenValue := ""
				if addressed {
					hiddenValue = fixture.Value(route, core.SightRowValueForTest(&row), fixture.Hidden)
				}
				for _, login := range []string{apitest.SightRestricted, apitest.SightOutsider, apitest.SightControl} {
					runs, handed, marked := 0, "", false
					probed := route
					probed.Handler = func(w http.ResponseWriter, r *http.Request) {
						runs++
						if addressed {
							handed = r.PathValue(core.SightRowValueForTest(&row))
						}
						marked = access.HidesTarget(r.Context(), r.PathValue("id"), r.PathValue("key"))
						w.WriteHeader(http.StatusNoContent)
					}
					mux := http.NewServeMux()
					mux.Handle(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(fixture.Rig.Served, probed))
					response := httptest.NewRecorder()
					mux.ServeHTTP(response, sightRequest(route, path, login))
					visits.Add(served)
					if closedToLimitedMembers(route, login) {
						if runs != 0 || !refusedAsLimitedMember(response) {
							t.Errorf("%s (%s, full members only) at %s as %s: ran %d times, answered %d %s; want 403 RESTRICTED_MEMBER",
								name, route.Sight, path, login, runs, response.Code, response.Body.String())
						}
						continue
					}
					if answersEveryBrowserItsRule(route) {
						if runs != 0 || !apitest.AnswersCode(apitest.GateRefusalOf(response).Code, core.CallerRuleRefusalCodeForTest(route.Caller)) {
							t.Errorf("%s (%s) at %s as %s: ran %d times, answered %d %s; want its caller rule's refusal, %s",
								name, route.Sight, path, login, runs, response.Code, response.Body.String(), core.CallerRuleRefusalCodeForTest(route.Caller))
						}
						continue
					}
					refused := sightWalkWant(route, login, hiddenPrivate)
					if !refused && refusesEveryBrowserLate(route.Caller) {
						if runs != 0 || !apitest.AnswersCode(apitest.GateRefusalOf(response).Code, core.CallerRuleRefusalCodeForTest(route.Caller)) {
							t.Errorf("%s (%s) at %s as %s: ran %d times, answered %d %s; want its caller rule's late refusal, %s",
								name, route.Sight, path, login, runs, response.Code, response.Body.String(), core.CallerRuleRefusalCodeForTest(route.Caller))
						}
						ran += runs
						continue
					}
					switch {
					case refused && short && route.Sight == core.SightPathForTest:
						if runs != 0 || response.Code != http.StatusNotFound {
							t.Errorf("%s at %s as %s: ran %d times, answered %d %s; want the 404 of an id nobody holds",
								name, path, login, runs, response.Code, response.Body.String())
						}
					case refused && route.Sight == core.SightPathForTest && api.ServerHeldByTheHiddenTargetCheckForTest(fixture.Rig.Served, route):
						// The hidden-target check outside the gate (WithinSeenTarget) is the one check
						if runs != 0 && !marked || testserver.RefusedByTheGate(route, response) {
							t.Errorf("%s (%s) at %s as %s: ran %d times (marked hidden %t), answered %d %s; want the hidden-target check's answer of a missing row",
								name, route.Sight, path, login, runs, marked, response.Code, response.Body.String())
						}
					case refused && route.Sight == core.SightProjectSettingsForTest && login == apitest.SightRestricted:
						if runs != 0 || !refusedAsLimitedMember(response) {
							t.Errorf("%s at %s as %s: ran %d times, answered %d %s; want 403 RESTRICTED_MEMBER",
								name, path, login, runs, response.Code, response.Body.String())
						}
					case refused:
						if runs != 0 || !testserver.RefusedByTheGate(route, response) {
							t.Errorf("%s (%s) at %s as %s: ran %d times, answered %d %s; want the gate's own answer",
								name, route.Sight, path, login, runs, response.Code, response.Body.String())
						}
					case testserver.RefusedByTheGate(route, response):
						t.Errorf("%s (%s) at %s as %s: the gate refused it (%d %s); want it passed on",
							name, route.Sight, path, login, response.Code, response.Body.String())
					case hiddenPrivate && login == apitest.SightOutsider && (route.Sight == core.SightUntilPrivateForTest || route.Sight == core.SightOpenOnlyForTest) &&
						testserver.DocumentPathOf(route) == core.ProjectPathArtifactForTest && !strings.Contains(route.Pattern, "{kind}"):
						// route the gate does not hold (WithinSeenDocument) answers a document it
						byID := requestkit.ReadsDocumentByIDForTest(route, usecases.DocumentRowOfForTest(route))
						if byID && (runs != 1 || !marked) || !byID && (runs != 0 || response.Code != http.StatusNotFound) {
							t.Errorf("%s (%s) at %s as %s: ran %d times (marked hidden %t), answered %d %s; want the document check's answer of a missing document",
								name, route.Sight, path, login, runs, marked, response.Code, response.Body.String())
						}
					case route.Method == http.MethodGet && (runs != 1 || !short && addressed && handed != hiddenValue):
						t.Errorf("%s (%s) at %s as %s: ran %d times handed %q, answered %d %s; want once, handed %q",
							name, route.Sight, path, login, runs, handed, response.Code, response.Body.String(), hiddenValue)
					}
					ran += runs
				}
			}
			walked[apptest.RouteName(served)] = true
		}
		if len(walked) == 0 || len(walked) != mounted {
			t.Fatalf("walked %d routes, want every one of the %d the server mounts", len(walked), mounted)
		}
		if ran == 0 {
			t.Fatal("no handler ran: a walk that every gate refused proves nothing of what it passes")
		}
		t.Logf("walked %d routes; %d handler runs", len(walked), ran)
	}
	t.Run("HIDDEN private", func(t *testing.T) { walk(t, true) })
	fixture.HiddenNoLonger(t)
	t.Run("no project private", func(t *testing.T) { walk(t, false) })
}

func TestProjectIssuePageWithholdsPrivateCardsAndCountFromFullOutsider(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	path := "/api/v2/projects/" + f.Hidden.Key + "/issues?limit=1"
	visible := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightControl)
	if visible.Code != http.StatusOK {
		t.Fatalf("private project member read: %d %s", visible.Code, visible.Body.String())
	}
	answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, visible)
	if answer.Total < 2 || len(answer.Items) != 1 {
		t.Fatalf("private project member read returned %d cards, total %d; want one card and at least two matches", len(answer.Items), answer.Total)
	}
	hidden := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightOutsider)
	if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), `"items"`) || strings.Contains(hidden.Body.String(), `"total"`) {
		t.Fatalf("private project on a full outsider's Board: %d %s; want 404 without cards or count", hidden.Code, hidden.Body.String())
	}
}

// TestAWriteToAHiddenRowAnswersAsMissing: sightOutsider's cookie and personal token, comment on
// HIDDEN's issue and reply to its message, and its cookie writes every row that admits a bearer
// alone at HIDDEN's values, and each gets the status and code the same write gets at a row nobody
// holds; sightControl's comment is taken.
func TestAWriteToAHiddenRowAnswersAsMissing(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixtureServing(t, apptest.RegisterModules)
	handler := fixture.Rig.Handler
	token := apitest.MintPersonalToken(t, handler, apitest.SightOutsider, "a writer", []string{model.ScopePerson}).Token
	writes := []struct{ hidden, missing string }{
		{"/api/v2/issues/" + fixture.Hidden.Issue + "/comments", "/api/v2/issues/" + apitest.SightHidden + "-404/comments"},
		{"/api/v2/messages/" + fixture.Hidden.Message + "/replies", "/api/v2/messages/" + uuid.NewString() + "/replies"},
	}
	body := map[string]any{"body": "A write that reaches nothing."}
	admitsABearerAlone := func(route core.ApiRouteForTest) bool {
		return requestkit.CallerRuleAuthForTest(route.Caller) == "bearer" && route.Sight == core.SightPathForTest
	}
	visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(fixture.Rig.Served).TestHooks.Enabled, admitsABearerAlone)
	bearerOnly, table := 0, testserver.ServedRoutes(fixture.Rig.Served)
	for _, route := range core.RoutesAndEntries(table) {
		if !admitsABearerAlone(route) {
			continue
		}
		bearerOnly++
		hidden := fixture.Path(route, fixture.Hidden, false)
		missing := strings.Replace(hidden, fixture.Hidden.Issue, apitest.SightHidden+"-404", 1)
		if strings.Contains(route.Pattern, "{id}") {
			missing = strings.Replace(missing, fixture.Value(route, "id", fixture.Hidden), uuid.NewString(), 1)
		}
		send := func(target string) *httptest.ResponseRecorder {
			asked := testserver.AtPublicAddress(t, table, route, target, body)
			return apitest.DispatchRequest(t, handler, asked.Method, asked.Target, asked.Body, apitest.SightOutsider)
		}
		hiddenAnswer, missingAnswer := send(hidden), send(missing)
		visits.Add(route)
		if hiddenAnswer.Code != missingAnswer.Code || apitest.GateRefusalOf(hiddenAnswer).Code != apitest.GateRefusalOf(missingAnswer).Code {
			t.Errorf("%s %s by %s's cookie: %d %s, and at a row nobody holds %d %s; want one refusal", route.Method, hidden,
				apitest.SightOutsider, hiddenAnswer.Code, hiddenAnswer.Body.String(), missingAnswer.Code, missingAnswer.Body.String())
		}
	}
	if bearerOnly == 0 {
		t.Fatal("no row admits a bearer alone, so no browser's write of one was compared")
	}
	for _, write := range writes {
		for name, send := range map[string]func(path string) *httptest.ResponseRecorder{
			"cookie": func(path string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, path, body, apitest.SightOutsider)
			},
			"personal token": func(path string) *httptest.ResponseRecorder {
				return apitest.TokenRequest(t, handler, http.MethodPost, path, body, token, "")
			},
		} {
			hidden, missing := send(write.hidden), send(write.missing)
			if hidden.Code != missing.Code || apitest.GateRefusalOf(hidden).Code != apitest.GateRefusalOf(missing).Code || hidden.Code < http.StatusBadRequest {
				t.Errorf("%s by %s's %s: %d %s, and at a row nobody holds %d %s; want one refusal",
					write.hidden, apitest.SightOutsider, name, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
			}
		}
	}
	if taken := apitest.DispatchRequest(t, handler, http.MethodPost, writes[0].hidden, body, apitest.SightControl); taken.Code != http.StatusCreated {
		t.Fatalf("%s by %s, who sees HIDDEN: %d %s, want 201", writes[0].hidden, apitest.SightControl, taken.Code, taken.Body.String())
	}
	files := func() string {
		return fixture.Lookup(`select count(*)::text from artifacts where session_id = $1`, apitest.SightHiddenSession)
	}
	before := files()
	upload := func(session, login string) *httptest.ResponseRecorder {
		return apitest.MultipartRequest(t, handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": "shot.png"},
			"shot.png", "image/png", apitest.PngBytes("a shot"), login)
	}
	hidden, missing := upload(apitest.SightHiddenSession, apitest.SightOutsider), upload("session-nobody-has-used-0001", apitest.SightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() {
		t.Errorf("an upload into HIDDEN's session's conversation by %s: %d %s, and into a session nobody has used %d %s; want one 404",
			apitest.SightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	if after := files(); after != before {
		t.Errorf("%s's refused upload wrote into HIDDEN's session's conversation: %s files, %s before", apitest.SightOutsider, after, before)
	}
	for session, owner := range map[string]string{"session-of-SEEN-tied-hidden": apitest.SightControl, "session-of-SEEN-tied-outsider": apitest.SightOutsider} {
		apitest.SeedExec(t, fixture.Rig.Database, "place "+session+" in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightSeen)
		apitest.SeedExec(t, fixture.Rig.Database, "tie "+session+" to "+owner, `insert into session_owners (session_id, login) values ($1, $2)`, session, owner)
	}
	for _, session := range []string{"session-of-SEEN-tied-hidden", "session-of-SEEN-tied-outsider"} {
		if taken := upload(session, apitest.SightOutsider); taken.Code != http.StatusCreated {
			t.Errorf("an upload by %s into %s: %d %s, want 201", apitest.SightOutsider, session, taken.Code, taken.Body.String())
		}
	}
	fixture.HiddenNoLonger(t)
	if taken := upload(apitest.SightHiddenSession, apitest.SightOutsider); taken.Code != http.StatusCreated {
		t.Errorf("an upload into HIDDEN's session's conversation by %s once no project is private: %d %s, want 201",
			apitest.SightOutsider, taken.Code, taken.Body.String())
	}
}

// TestTheGateRefusesBeforeTheRouteDecodesOrClaimsAKey: on a write the gate judges, sightOutsider's
// rename of HIDDEN's issue with a body the route's decoder refuses (a number where the title goes)
// is answered the gate's 404, as the same rename of an issue nobody holds is, and not the
// decoder's 400. A comment's create is judged by the hidden-target check alone (WithinSeenTarget),
// which hands the same kind of undecodable comment on HIDDEN's issue on marked, so the decoder's
// 400 answers it as it answers the comment on an issue nobody holds: one answer for both. Neither
// refusal claims its idempotency key: the key, sent again with a body the route takes on SEEN's
// issue, is a key nobody claimed, and the write is taken. The same undecodable body on SEEN's
// issue reaches the decoder, the control that it is undecodable.
func TestTheGateRefusesBeforeTheRouteDecodesOrClaimsAKey(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	for _, write := range []struct {
		name, method, suffix, undecodable, taken string
		gate                                     bool
		takenStatus                              int
	}{
		{"a rename", http.MethodPatch, "", `{"title": 7}`, `{"title": "Seen work, renamed under a key nobody claimed"}`, true, http.StatusOK},
		{"a comment", http.MethodPost, "/comments", `{"body": 7}`, `{"body": "A comment under a key nobody claimed."}`, false, http.StatusCreated},
	} {
		at := func(issue string) string { return "/api/v2/issues/" + issue + write.suffix }
		key := uuid.NewString()
		hidden := f.KeyedWrite(write.method, at(f.Hidden.Issue), write.undecodable, key, apitest.SightOutsider)
		missing := f.KeyedWrite(write.method, at(apitest.SightHidden+"-1999999999"), write.undecodable, uuid.NewString(), apitest.SightOutsider)
		gateCode, _, _ := apirefusal.VersionPair(apirefusal.V2, apicode.IssueNotFound)
		answered, want := hidden.Code == http.StatusNotFound && apitest.GateRefusalOf(hidden).Code == gateCode, "the gate's 404"
		if !write.gate {
			answered, want = hidden.Code == http.StatusBadRequest, "the decoder's 400"
		}
		if !answered || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("%s undecodable on HIDDEN's issue as %s: %d %s, and on an issue nobody holds %d %s; want one answer for both, %s",
				write.name, apitest.SightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String(), want)
		}
		if decoded := f.KeyedWrite(write.method, at(f.Seen.Issue), write.undecodable, uuid.NewString(), apitest.SightOutsider); decoded.Code != http.StatusBadRequest {
			t.Errorf("%s undecodable on SEEN's issue as %s: %d %s, want the decoder's 400", write.name, apitest.SightOutsider, decoded.Code, decoded.Body.String())
		}
		if taken := f.KeyedWrite(write.method, at(f.Seen.Issue), write.taken, key, apitest.SightOutsider); taken.Code != write.takenStatus {
			t.Errorf("%s on SEEN's issue under the key HIDDEN's refusal was sent with: %d %s, want %d", write.name, taken.Code, taken.Body.String(), write.takenStatus)
		}
	}
}

// TestAViewerWhoSeesARowWritesIt: sightControl, on HIDDEN's list, comments on HIDDEN's issue and
// renames it, and sightRestricted, who sees SEEN alone, comments on SEEN's issue, each while HIDDEN
// is private, and each write is stored.
func TestAViewerWhoSeesARowWritesIt(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	count := func(issue string) string {
		return f.Lookup(`select count(*)::text from comments where issue_key = $1`, issue)
	}
	for _, write := range []struct{ login, issue string }{{apitest.SightControl, f.Hidden.Issue}, {apitest.SightRestricted, f.Seen.Issue}} {
		before := count(write.issue)
		path := "/api/v2/issues/" + write.issue + "/comments"
		if taken := f.KeyedWrite(http.MethodPost, path, `{"body": "A comment by a viewer who sees the issue."}`, uuid.NewString(), write.login); taken.Code != http.StatusCreated {
			t.Errorf("POST %s as %s: %d %s, want 201", path, write.login, taken.Code, taken.Body.String())
		}
		if after := count(write.issue); after == before {
			t.Errorf("POST %s as %s stored no comment: %s before and after", path, write.login, after)
		}
	}
	path := "/api/v1/issues/" + f.Hidden.Issue
	if renamed := f.KeyedWrite(http.MethodPatch, path, `{"title": "Hidden work, renamed"}`, uuid.NewString(), apitest.SightControl); renamed.Code != http.StatusOK {
		t.Errorf("PATCH %s as %s: %d %s, want 200", path, apitest.SightControl, renamed.Code, renamed.Body.String())
	}
	if title := f.Lookup(`select title from issues where key = $1`, f.Hidden.Issue); title != "Hidden work, renamed" {
		t.Errorf("HIDDEN's issue is titled %q after %s renamed it", title, apitest.SightControl)
	}
}

// TestAPrefixOfAHiddenRowMatchesNothing: eight characters of HIDDEN's comment's id answer
// sightOutsider exactly as eight characters no comment's id starts with, and sightControl reads the
// comment through them.
func TestAPrefixOfAHiddenRowMatchesNothing(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixture(t)
	handler := fixture.Rig.Handler
	nobody := "ffffffff"
	if strings.HasPrefix(fixture.Hidden.Comment, nobody) {
		nobody = "00000000"
	}
	hidden := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+fixture.Hidden.Comment[:8], nil, apitest.SightOutsider)
	missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+nobody, nil, apitest.SightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || apitest.GateRefusalOf(hidden).Code != apitest.GateRefusalOf(missing).Code ||
		strings.Contains(hidden.Body.String(), fixture.Hidden.Comment) {
		t.Errorf("a prefix of HIDDEN's comment as %s: %d %s; a prefix nobody's id starts with: %d %s; want one 404",
			apitest.SightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	if seen := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+fixture.Hidden.Comment[:8], nil, apitest.SightControl); seen.Code != http.StatusOK ||
		!strings.Contains(seen.Body.String(), fixture.Hidden.Comment) {
		t.Fatalf("a prefix of HIDDEN's comment as %s: %d %s, want the comment", apitest.SightControl, seen.Code, seen.Body.String())
	}
}

// TestEachSightRuleRefusesTheRowThatBreaksIt holds each rule of SightClassRefusals to the made-up
// row that breaks it, and to a row of the same shape that keeps it.
func TestEachSightRuleRefusesTheRowThatBreaksIt(t *testing.T) {
	t.Parallel()
	row := func(method, pattern string, caller core.CallerKindForTest, scope core.WriteScopeForTest, sight core.SightClassForTest) core.ApiRouteForTest {
		return requestkit.MountRowForTest(core.RouteRowForTest{Method: method, Pattern: pattern, Caller: core.CallerRuleForTest{Kind: caller}, Scope: scope, Sight: sight, Versions: core.OnlyV2ForTest})[0]
	}
	session := func(route core.ApiRouteForTest) core.ApiRouteForTest {
		route.ProjectOf = core.ProjectPathSessionForTest
		return route
	}
	reach := func(pattern string, admins bool) core.ApiRouteForTest {
		return requestkit.MountRowForTest(core.RouteRowForTest{Method: http.MethodGet, Pattern: pattern, Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Sight: core.SightPathForTest,
			AdminsReach: admins, AccessAccountsReach: !admins, Versions: core.OnlyV2ForTest})[0]
	}
	fullMembersOnly := func(route core.ApiRouteForTest) core.ApiRouteForTest {
		route.FullMembersOnly = true
		return route
	}
	privacyReach := func(method, pattern string, caller core.CallerKindForTest) core.ApiRouteForTest {
		return requestkit.MountRowForTest(core.RouteRowForTest{Method: method, Pattern: pattern, Caller: core.CallerRuleForTest{Kind: caller}, Sight: core.SightPathForTest,
			PrivacyStoresReach: true, Versions: core.OnlyV2ForTest})[0]
	}
	inSnapshot := func(route core.ApiRouteForTest) core.ApiRouteForTest {
		route.SightInSnapshot = true
		return route
	}
	targetsIssue := row(http.MethodGet, "/issues/{key}/widgets", core.CallerSignedInForTest, "", core.SightPathForTest)
	targetsIssue.TargetsPathIssue = true
	roster := row(http.MethodGet, "/projects/{key}/exclusion-roster", core.CallerExclusionRosterReaderForTest, "", core.SightPathForTest)
	rosterV1 := requestkit.MountRowForTest(core.RouteRowForTest{Method: http.MethodGet, Pattern: "/projects/{key}/exclusion-roster",
		Caller: core.CallerRuleForTest{Kind: core.CallerExclusionRosterReaderForTest}, Sight: core.SightPathForTest})[0]
	for _, rule := range []struct {
		name          string
		breaks, keeps core.ApiRouteForTest
		says          string
	}{
		{"a row states a class", row(http.MethodGet, "/widgets", core.CallerSignedInForTest, "", requestkit.SightUnsetForTest),
			row(http.MethodGet, "/widgets", core.CallerSignedInForTest, "", core.SightUntilPrivateForTest), "no sight class"},
		{"a path row's path names a row", row(http.MethodGet, "/widgets/{id}", core.CallerSignedInForTest, "", core.SightPathForTest),
			row(http.MethodGet, "/issues/{key}/widgets", core.CallerSignedInForTest, "", core.SightPathForTest), "names no row"},
		{"a public row reads no project's row", row(http.MethodGet, "/widgets", core.CallerNoneForTest, "", core.SightOwnForTest),
			row(http.MethodGet, "/widgets", core.CallerNoneForTest, "", core.SightDeploymentForTest), "a public route"},
		{"a project's write holds its row", row(http.MethodPost, "/issues/{key}/widgets", core.CallerSignedInForTest, core.ScopeProjectForTest, core.SightFilteredForTest),
			row(http.MethodPost, "/issues/{key}/widgets", core.CallerSignedInForTest, core.ScopeProjectForTest, core.SightPathForTest), "a project's write"},
		{"a project's write is held by no until-private class", row(http.MethodPost, "/issues/{key}/widgets", core.CallerSignedInForTest, core.ScopeProjectForTest, core.SightUntilPrivateForTest),
			row(http.MethodPost, "/issues/{key}/widgets", core.CallerSignedInForTest, core.ScopeProjectForTest, core.SightPathForTest), "a project's write states sightUntilPrivate"},
		{"an own row reads no project's row", row(http.MethodGet, "/comments/{id}/widgets", core.CallerSignedInForTest, "", core.SightOwnForTest),
			row(http.MethodGet, "/me/widgets", core.CallerSignedInForTest, "", core.SightOwnForTest), "its path names a project's row"},
		{"an open-only row names no row", session(row(http.MethodPost, "/agents/{session_id}/artifacts", core.CallerSignedInForTest, core.ScopeSessionForTest, core.SightOpenOnlyForTest)),
			session(row(http.MethodPost, "/agents/{session_id}/artifacts", core.CallerSignedInForTest, core.ScopeSessionForTest, core.SightPathForTest)), "which sightOpenOnly serves"},
		{"a filtered row names no row", row(http.MethodGet, "/comments/{id}/widgets", core.CallerSignedInForTest, "", core.SightFilteredForTest),
			row(http.MethodGet, "/comments/{id}/widgets", core.CallerSignedInForTest, "", core.SightPathForTest), "which sightFiltered serves"},
		{"a row for full members alone states it once", fullMembersOnly(row(http.MethodGet, "/widgets", core.CallerSignedInForTest, "", core.SightOpenOnlyForTest)),
			fullMembersOnly(row(http.MethodGet, "/widgets", core.CallerSignedInForTest, "", core.SightFilteredForTest)), "FullMembersOnly repeats what sightOpenOnly says"},
		{"an administrator reaches a project's access record alone", reach("/projects/{key}/issues", true),
			reach("/projects/{key}/access", true), "this route is not a project's access record"},
		{"an access account reaches a project's membership answer alone", reach("/projects/{key}/issues", false),
			reach("/projects/{key}/membership", false), "this route is not a project's membership answer"},
		{"an exclusion roster's service reaches a project's roster alone", row(http.MethodGet, "/projects/{key}/issues", core.CallerExclusionRosterReaderForTest, "", core.SightPathForTest),
			roster, "this route is not the read of a project's exclusion roster"},
		{"an exclusion roster's service writes no roster", row(http.MethodPost, "/projects/{key}/exclusion-roster", core.CallerExclusionRosterReaderForTest, "", core.SightPathForTest),
			roster, "this route is not the read of a project's exclusion roster"},
		{"an exclusion roster's service reads the roster at v2 alone", rosterV1, roster, "this route is not the read of a project's exclusion roster"},
		{"a privacy store reaches only privacy-state routes", privacyReach(http.MethodGet, "/projects/{key}/issues", core.CallerPrivacyStoreForTest),
			privacyReach(http.MethodGet, apiaccess.ProjectPrivacyStatePatternForTest, core.CallerPrivacyStoreForTest), "PrivacyStoresReach is permitted only"},
		{"only a privacy store's caller kind reaches privacy-state routes", privacyReach(http.MethodGet, apiaccess.ProjectPrivacyStatePatternForTest, core.CallerSignedInForTest),
			privacyReach(http.MethodGet, apiaccess.ProjectPrivacyStatePatternForTest, core.CallerPrivacyStoreForTest), "PrivacyStoresReach is permitted only"},
		{"a privacy store writes no privacy state", privacyReach(http.MethodPut, apiaccess.ProjectPrivacyStatePatternForTest, core.CallerPrivacyStoreForTest),
			privacyReach(http.MethodGet, apiaccess.ProjectPrivacyStatePatternForTest, core.CallerPrivacyStoreForTest), "PrivacyStoresReach is permitted only"},
		{"a privacy store reads no acknowledgement", privacyReach(http.MethodGet, apiaccess.ProjectPrivacyAckPatternForTest, core.CallerPrivacyStoreForTest),
			privacyReach(http.MethodPut, apiaccess.ProjectPrivacyAckPatternForTest, core.CallerPrivacyStoreForTest), "PrivacyStoresReach is permitted only"},
		{"a row with no method and another path reaches nothing", privacyReach("", "/projects/{key}/issues", core.CallerPrivacyStoreForTest),
			privacyReach(http.MethodPut, apiaccess.ProjectPrivacyAckPatternForTest, core.CallerPrivacyStoreForTest), "PrivacyStoresReach is permitted only"},
		{"only a read makes the gate's reading in its snapshot", inSnapshot(row(http.MethodPost, "/issues/{key}/widgets", core.CallerSignedInForTest, core.ScopeProjectForTest, core.SightPathForTest)),
			inSnapshot(row(http.MethodGet, "/issues/{key}/widgets", core.CallerSignedInForTest, "", core.SightPathForTest)), "SightInSnapshot moves the reading"},
		{"only a path row has a reading to make in a snapshot", inSnapshot(row(http.MethodGet, "/issues/{key}/widgets", core.CallerSignedInForTest, "", core.SightUntilPrivateForTest)),
			row(http.MethodGet, "/issues/{key}/widgets", core.CallerSignedInForTest, "", core.SightUntilPrivateForTest), "SightInSnapshot moves the reading"},
		{"an administrator's reach needs the gate's own reading", inSnapshot(reach("/projects/{key}/access", true)),
			reach("/projects/{key}/access", true), "SightInSnapshot asks every caller"},
		{"an access account's reach needs the gate's own reading", inSnapshot(reach("/projects/{key}/membership", false)),
			reach("/projects/{key}/membership", false), "SightInSnapshot asks every caller"},
		{"a privacy store's reach needs the gate's own reading", inSnapshot(privacyReach(http.MethodGet, apiaccess.ProjectPrivacyStatePatternForTest, core.CallerPrivacyStoreForTest)),
			privacyReach(http.MethodGet, apiaccess.ProjectPrivacyStatePatternForTest, core.CallerPrivacyStoreForTest), "SightInSnapshot asks every caller"},
		{"an exclusion roster's reach needs the gate's own reading", inSnapshot(roster), roster, "SightInSnapshot asks every caller"},
		{"a target that the hidden-target check reads is not read in a snapshot", inSnapshot(targetsIssue), targetsIssue, "SightInSnapshot asks about one row"},
	} {
		if refused := usecases.SightClassRefusalsForTest([]core.ApiRouteForTest{rule.breaks}); len(refused) != 1 || !strings.Contains(refused[0], rule.says) {
			t.Errorf("%s: the row that breaks it was refused %q, want one refusal saying %q", rule.name, refused, rule.says)
		}
		if refused := usecases.SightClassRefusalsForTest([]core.ApiRouteForTest{rule.keeps}); len(refused) != 0 {
			t.Errorf("%s: the row that keeps it was refused %q", rule.name, refused)
		}
	}
}

// TestTheListAnswerKeyNamesTheViewersSight: a kept list answer's key names no sight for a viewer
// that sees every row, one hash for two viewers that see the same projects, and another for a
// viewer that sees others, and keys a request that carries no viewer apart from all of them.
func TestTheListAnswerKeyNamesTheViewersSight(t *testing.T) {
	t.Parallel()
	with := func(viewer model.Viewer) context.Context {
		return core.WithHeldViewerForTest(context.Background(), viewer)
	}
	open := core.ListAnswerSightForTest(with(model.Viewer{Open: true, Sees: []string{"A"}}))
	one := core.ListAnswerSightForTest(with(model.Viewer{Restricted: true, Sees: []string{"A", "B"}}))
	same := core.ListAnswerSightForTest(with(model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"A", "B"}}))
	other := core.ListAnswerSightForTest(with(model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"A"}}))
	none := core.ListAnswerSightForTest(context.Background())
	if open != "" || one == "" || one != same || one == other || none == "" || none == one || none == other {
		t.Fatalf("sights: open %q, restricted A,B %q, open A,B %q, open A %q, no viewer %q", open, one, same, other, none)
	}
}

func readsTheViewer(route core.ApiRouteForTest) bool {
	for _, row := range testserver.ServedWithRows([]core.ApiRouteForTest{route}) {
		if row.Sight != core.SightOwnForTest && row.Sight != core.SightDeploymentForTest && row.Caller.Kind != core.CallerBearerForTest {
			return true
		}
	}
	return false
}

func tableWithAnUntilPrivateRead(t *testing.T) []core.ApiRouteForTest {
	t.Helper()
	table := apptest.ReadOnlyTable()
	signedIn := slices.IndexFunc(table, func(route core.ApiRouteForTest) bool {
		return route.Method == http.MethodGet && route.Sight == core.SightFilteredForTest && route.Caller.Kind == core.CallerSignedInForTest
	})
	if signedIn < 0 {
		t.Fatal("the table holds no sightFiltered read for a signed-in caller")
	}
	untilPrivate := table[signedIn]
	untilPrivate.Sight = core.SightUntilPrivateForTest
	return append(table, untilPrivate)
}

// TestTheGateRefusesACallerWhoseLookupFails: every row of the table whose class reads the caller's
// viewer (all but sightOwn and sightDeployment; a bearer-only row refuses a browser first), its
// handler replaced by a counter, is sent its probe at a browser while every read of the sign-in
// fails (flakyIdentity): no handler runs, and the gate answers the lookup's own 503
// SIGNIN_UNAVAILABLE (requestViewerOf) on at least one row of each such class. A gate that takes a
// failed lookup for a caller that did not authenticate passes the request on for a layer behind to
// refuse, and a handler that reads no caller of its own serves it.
func TestTheGateRefusesACallerWhoseLookupFails(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules})
	apitest.CreateArtifactIssue(t, handler)
	flaky := &testserver.FlakyIdentity{Inner: api.ServerDepsForTest(served).Identity}
	api.ServerDepsForTest(served).Identity = flaky
	refusedBy := map[core.SightClassForTest]int{}
	visits := apptest.VisitsOf(t, true, readsTheViewer)
	for mounted, route := range testserver.ServedWithRows(tableWithAnUntilPrivateRead(t)) {
		if !readsTheViewer(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		var ran atomic.Int32
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
		alone := http.NewServeMux()
		alone.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
		path := apitest.RouteProbePath(route.Pattern)
		if _, member, arm, union := testserver.UnionProbe(route, nil); union && member == "kind" {
			path = strings.ReplaceAll(path, "{kind}", arm)
		}
		var body io.Reader
		if route.Method != http.MethodGet {
			body = strings.NewReader(testserver.RouteProbeBody(route))
		}
		request := httptest.NewRequest(route.Method, path, body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		flaky.Failures.Store(1 << 30)
		alone.ServeHTTP(response, request)
		flaky.Failures.Store(0)
		visits.Add(mounted)
		if ran.Load() != 0 {
			t.Errorf("%s (%s) at %s: the handler ran while the caller's lookup failed (answered %d %s), want the gate to refuse",
				name, route.Sight, path, response.Code, response.Body.String())
		}
		if response.Code == http.StatusServiceUnavailable && strings.Contains(response.Body.String(), apicode.SigninUnavailable.Name()) {
			refusedBy[route.Sight]++
		}
	}
	for _, class := range []core.SightClassForTest{core.SightPathForTest, core.SightFilteredForTest, core.SightOpenOnlyForTest, core.SightUntilPrivateForTest} {
		if refusedBy[class] == 0 {
			t.Errorf("no %s row answered the lookup's 503 SIGNIN_UNAVAILABLE, so the walk shows nothing of that arm: %v", class, refusedBy)
		}
	}
	t.Logf("rows the gate refused with the lookup's 503, by class: %v", refusedBy)
}

// TestTheGateRefusesACallerThatCarriesNoCredential: a request whose caller is already decided
// (resolvedCallerKey), and whose actor carries no credential, is what access.Resolve refuses
// before it reads a row (access.ErrUnresolvedActor). No credential of the server resolves to such
// an actor today, so the case is reached here through that decided caller, as a layer that
// resolves its own would hand it on. No row whose class reads the viewer runs its handler for it,
// and the gate answers 401 NO_IDENTITY on rows of each such class: the gate passes no request on
// with a viewer nobody read. A row whose caller rule refuses such a credential (the scopes it
// implies, or a rule's code of its own) answers that refusal at the caller gate in front of the
// sight gate, and runs no handler either.
func TestTheGateRefusesACallerThatCarriesNoCredential(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules})
	apitest.CreateArtifactIssue(t, handler)
	nobody := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "alice"}})
	classes := map[core.SightClassForTest]int{}
	visits := apptest.VisitsOf(t, true, readsTheViewer)
	for mounted, route := range testserver.ServedWithRows(tableWithAnUntilPrivateRead(t)) {
		if !readsTheViewer(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		var ran atomic.Int32
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
		alone := http.NewServeMux()
		alone.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
		path := apitest.RouteProbePath(route.Pattern)
		if _, member, arm, union := testserver.UnionProbe(route, nil); union && member == "kind" {
			path = strings.ReplaceAll(path, "{kind}", arm)
		}
		var body io.Reader
		if route.Method != http.MethodGet {
			body = strings.NewReader(testserver.RouteProbeBody(route))
		}
		request := httptest.NewRequestWithContext(context.WithValue(context.Background(), core.ResolvedCallerKeyForTest{}, nobody), route.Method, path, body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		alone.ServeHTTP(response, request)
		visits.Add(mounted)
		switch {
		case ran.Load() != 0:
			t.Errorf("%s (%s) at %s with a caller that carries no credential: the handler ran %d times (answered %d %s), want no run",
				name, route.Sight, path, ran.Load(), response.Code, response.Body.String())
		case response.Code == http.StatusUnauthorized && strings.Contains(response.Body.String(), apicode.NoIdentity.Name()):
			classes[route.Sight]++
		case response.Code == http.StatusForbidden && strings.Contains(response.Body.String(), apicode.OAuthScopeRequired.Name()),
			response.Code == http.StatusForbidden && !core.CallerRuleRefusalCodeForTest(route.Caller).IsZero() && strings.Contains(response.Body.String(), core.CallerRuleRefusalCodeForTest(route.Caller).Name()):
		default:
			t.Errorf("%s (%s) at %s with a caller that carries no credential: answered %d %s, want 401 %s or the caller gate's 403 %s or its rule's own code",
				name, route.Sight, path, response.Code, response.Body.String(), apicode.NoIdentity.Name(), apicode.OAuthScopeRequired.Name())
		}
	}
	for _, class := range []core.SightClassForTest{core.SightPathForTest, core.SightFilteredForTest, core.SightOpenOnlyForTest, core.SightUntilPrivateForTest} {
		if classes[class] == 0 {
			t.Errorf("no %s row answered the gate's 401 NO_IDENTITY, so the walk shows nothing of that arm: %v", class, classes)
		}
	}
	t.Logf("rows the gate refused 401 NO_IDENTITY for a caller that carries no credential, by class: %v", classes)
}

// TestAProjectScopedCredentialsWriteIsTheProjectChecksAndEveryOtherRequestTheGates: a
// project-scoped credential's write of a project's row (scopeProject) is the project check's
// (F0's R-35), not the sight gate's class, though the gate reads its viewer in front of that check
// for the handler's holds (holdToSight); every read by that credential, and every write by a
// credential that names no project, stays under the gate. Each request runs the route's own chain,
// its handler replaced by a counter (throughChain):
//   - the unlisted person's token naming the private project is held at the project check when it
//     comments on the private project's document by id, which its person does not read;
//   - the owner's token naming the private project comments on that document through to its
//     handler;
//   - the same unlisted token's read of the private issue is the gate's 404 of a row nobody holds,
//     and the owner's token reads it;
//   - the unlisted person's person-scoped token, which names no project, and the unlisted
//     person's sign-in are each answered the gate's 404 on the rename.
func TestAProjectScopedCredentialsWriteIsTheProjectChecksAndEveryOtherRequestTheGates(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{Tracer: reads})
	unlisted := rig.NamingTokenOf(apitest.UnlistedPerson)
	const personScoped = "the unlisted person's token naming no project"
	answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	answer.Person = apitest.UnlistedPerson
	rig.Broker.Says(personScoped, answer)
	issue := "/api/v1/issues/" + rig.Private.Issue
	comments := "/api/v1/artifacts/" + rig.Private.Document + "/comments"
	rename := map[string]any{"title": "Renamed by whoever may"}
	note := map[string]any{"body": "A note on the handbook."}
	keyed := func(request *http.Request) *http.Request {
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return request
	}
	sign := func(method, path, token string, body any) *http.Request {
		return keyed(rig.Caller.Presenting(t, method, path, token, body))
	}
	for _, c := range []struct {
		name, route string
		request     *http.Request
		ran, status int
	}{
		{"the unlisted person's token naming the private project comments on its document by id", "POST /api/v1/artifacts/{id}/comments",
			sign(http.MethodPost, comments, unlisted, note), 0, http.StatusForbidden},
		{"the owner's token naming the private project comments on its document by id", "POST /api/v1/artifacts/{id}/comments",
			sign(http.MethodPost, comments, apitest.NamingToken, note), 1, http.StatusNoContent},
		{"the unlisted person's token naming the private project reads its issue", "GET /api/v1/issues/{key}",
			sign(http.MethodGet, issue, unlisted, nil), 0, http.StatusNotFound},
		{"the owner's token naming the private project reads its issue", "GET /api/v1/issues/{key}",
			sign(http.MethodGet, issue, apitest.NamingToken, nil), 1, http.StatusNoContent},
		{"the unlisted person's token naming no project renames the private issue", "PATCH /api/v1/issues/{key}",
			sign(http.MethodPatch, issue, personScoped, rename), 0, http.StatusNotFound},
		{"the unlisted person's sign-in renames the private issue", "PATCH /api/v1/issues/{key}",
			keyed(apitest.NewDispatchRequest(t, http.MethodPatch, issue, rename, apitest.UnlistedPerson)), 0, http.StatusNotFound},
	} {
		got, ran, _ := throughChain(t, rig.Served, reads, c.route, c.request)
		if ran != c.ran || got.Code != c.status {
			t.Errorf("%s: ran the handler %d times and answered %d %s; want %d runs and %d",
				c.name, ran, got.Code, strings.TrimSpace(got.Body.String()), c.ran, c.status)
		}
		if c.status == http.StatusNotFound && !testserver.RefusedByTheGate(testserver.TableRoute(t, c.route), got) {
			t.Errorf("%s: answered %d %s, want the gate's own 404 of a row nobody holds", c.name, got.Code, strings.TrimSpace(got.Body.String()))
		}
	}
}

type failingProjectReads struct{ projectReads }

type failedProjectReadKey struct{}

func (reads *failingProjectReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = reads.projectReads.TraceQueryStart(ctx, conn, data)
	if ctx.Value(failedProjectReadKey{}) == nil || !strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL") {
		return ctx
	}
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	cancel()
	return expired
}

// TestAScopedListWriteWhoseViewerReadFailsIsRefused: a project-scoped credential's write of a
// project's row waits on the sight gate's read of what its person reads (holdToSight). When that read fails - here past its deadline - the gate refuses the
// write with that failure, a server fault (5xx), with the status and refusal code it answers the
// token's read of the row under the same fault, and no handler runs: it never falls back to the
// list. The same write without the fault reaches its handler, so the fault is what refuses it.
func TestAScopedListWriteWhoseViewerReadFailsIsRefused(t *testing.T) {
	t.Parallel()
	reads := &failingProjectReads{}
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{Tracer: reads})
	issue := "/api/v1/issues/" + rig.Private.Issue
	rename := map[string]any{"title": "Renamed by whoever may"}
	keyed := func(request *http.Request) *http.Request {
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return request
	}
	failing := func(request *http.Request) *http.Request {
		return request.WithContext(context.WithValue(request.Context(), failedProjectReadKey{}, true))
	}
	const patch, get = "PATCH /api/v1/issues/{key}", "GET /api/v1/issues/{key}"
	write, ran, _ := throughChain(t, rig.Served, &reads.projectReads, patch,
		failing(keyed(rig.Caller.Presenting(t, http.MethodPatch, issue, apitest.NamingToken, rename))))
	read, readRan, _ := throughChain(t, rig.Served, &reads.projectReads, get,
		failing(rig.Caller.Presenting(t, http.MethodGet, issue, apitest.NamingToken, nil)))
	if ran != 0 || write.Code < http.StatusInternalServerError {
		t.Errorf("the owner's token renames the private issue while its viewer read fails: ran the handler %d times and answered %d %s; want no run and the read's failure",
			ran, write.Code, strings.TrimSpace(write.Body.String()))
	}
	if readRan != 0 || read.Code != write.Code || apitest.GateRefusalOf(read).Code != apitest.GateRefusalOf(write).Code {
		t.Errorf("the owner's token reads the private issue while its viewer read fails: ran the handler %d times and answered %d %s; want no run and the answer the scoped write got, %d %s",
			readRan, read.Code, strings.TrimSpace(read.Body.String()), write.Code, strings.TrimSpace(write.Body.String()))
	}
	if taken, takenRan, _ := throughChain(t, rig.Served, &reads.projectReads, patch,
		keyed(rig.Caller.Presenting(t, http.MethodPatch, issue, apitest.NamingToken, rename))); takenRan != 1 {
		t.Errorf("the same rename with its viewer read answered: ran the handler %d times and answered %d %s; want the handler once",
			takenRan, taken.Code, strings.TrimSpace(taken.Body.String()))
	}
}

type sightRowReads struct{ statements []string }

func (reads *sightRowReads) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	reads.statements = append(reads.statements, sql)
	return seenSightRow{}
}

func (*sightRowReads) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("a sight row is read by one row")
}

func (*sightRowReads) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return *core.NewRefusedBatchForTest(core.RefusedBatchFieldsForTest{Err: errors.New("a sight row is read by one row")})
}

type seenSightRow struct{}

func (seenSightRow) Scan(dest ...any) error {
	*dest[0].(*bool) = true
	return nil
}

func TestEverySightRowKindReadsItsOwnStatement(t *testing.T) {
	t.Parallel()
	read := map[string]string{}
	for of, row := range core.SightRowsForTest {
		reads := &sightRowReads{}
		found, sees, err := core.ReadSightRowForTest(context.Background(), reads, of, core.StepPathForTest{core.SightRowValueForTest(&row): "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1e"}, model.Viewer{})
		if err != nil || !found || !sees || len(reads.statements) != 1 {
			t.Errorf("the %s row: read %v, found %t, sees %t, error %v; want one statement read, found and seen", core.SightRowNounForTest(&row), reads.statements, found, sees, err)
			continue
		}
		if other, shared := read[reads.statements[0]]; shared {
			t.Errorf("the %s row reads the statement the %s row reads: %s", core.SightRowNounForTest(&row), other, reads.statements[0])
		}
		read[reads.statements[0]] = core.SightRowNounForTest(&row)
	}
}

func TestASightRowReadsTheSameInASnapshot(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	pool := f.Rig.Database.Pool
	for of, row := range core.SightRowsForTest {
		noun := core.SightRowNounForTest(&row)
		hidden := map[string]string{"issue": f.Hidden.Issue, "document": f.Hidden.Document, "ask": f.Hidden.Ask}[noun]
		seen := map[string]string{"issue": f.Seen.Issue, "document": f.Seen.Document, "ask": f.Seen.Ask}[noun]
		if core.SeesNow(of) != (hidden != "") {
			t.Errorf("a batch reads the sight of the %s rows: %t", noun, core.SeesNow(of))
		}
		if hidden == "" {
			continue
		}
		answers := map[bool]bool{}
		for _, login := range []string{apitest.SightControl, apitest.SightOutsider, apitest.SightRestricted} {
			caller := model.Actor{Kind: "user", ID: login, Credential: core.PersonCredentialForTest, Proven: true}
			viewer, err := access.Resolve(t.Context(), pool, caller)
			if err != nil {
				t.Fatalf("read what %s sees: %v", login, err)
			}
			asking := core.AdmitCallerForTest(httptest.NewRequest(http.MethodGet, "/", nil),
				*core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: caller, Human: true})).Context()
			for _, value := range []string{hidden, seen, "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1e", "no id at all"} {
				path := core.StepPathForTest{core.SightRowValueForTest(&row): value}
				found, sees, err := core.ReadSightRowForTest(t.Context(), pool, of, path, viewer)
				if err != nil {
					t.Fatalf("the %s %s as %s: %v", noun, value, login, err)
				}
				batch, asked := &pgx.Batch{}, false
				err = core.QueueSightNow(asking, batch, of, path, func(read model.Viewer, foundNow, seesNow bool) error {
					asked = true
					if foundNow != found || seesNow != (found && sees) || !slices.Equal(read.Sees, viewer.Sees) || read.Person != viewer.Person || read.Restricted != viewer.Restricted {
						t.Errorf("the %s %s as %s: the snapshot says %t, %t to %+v, and the gate %t, %t to %+v", noun, value, login, foundNow, seesNow, read, found, sees, viewer)
					}
					return nil
				})
				if err == nil {
					err = pool.SendBatch(t.Context(), batch).Close()
				}
				if err != nil || !asked {
					t.Errorf("the %s %s as %s in a snapshot: asked %t, %v", noun, value, login, asked, err)
				}
				answers[found && sees] = true
			}
		}
		if len(answers) != 2 {
			t.Errorf("the %s rows were all answered %v, want a yes and a no", noun, answers)
		}
	}
}
