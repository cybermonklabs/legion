package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func refusedByTheGate(route apiRoute, response *httptest.ResponseRecorder) bool {
	refusal := gateRefusalOf(response)
	restricted, forbidden, _ := codePair(route.Version, apicode.RestrictedMember)
	if route.Sight == sightProjectSettings && response.Code == forbidden && refusal.Code == restricted {
		return true
	}
	if route.Sight == sightPath || route.Sight == sightProjectSettings {
		notFound, message := sightNotFound(route.ProjectOf, route.IDs)
		name, status, _ := codePair(route.Version, notFound)
		return response.Code == status && refusal.Code == name && refusal.Error == message
	}
	return response.Code == forbidden && refusal.Code == restricted
}

func sightWalkWant(route apiRoute, login string, hiddenPrivate bool) (refused bool) {
	switch route.Sight {
	case sightProjectSettings:
		if login == sightRestricted {
			return true
		}
		fallthrough
	case sightPath:
		if route.ProjectOf == projectPathSession {
			return hiddenPrivate || login == sightRestricted
		}
		return login != sightControl && (hiddenPrivate || login == sightRestricted)
	case sightUntilPrivate:
		return login == sightRestricted
	case sightOpenOnly:
		return login == sightRestricted
	}
	return false
}

func refusesEveryBrowser(rule callerRule) bool {
	switch rule.Kind {
	case callerBearer, callerLegionDaemon, callerRoleHolderDaemon, callerProjectRepositoryReader, callerServiceAlone,
		callerIssuePlan, callerNoticeDaemon:
		return true
	}
	return false
}

func answersEveryBrowserItsRule(route apiRoute) bool {
	return refusesEveryBrowser(route.Caller) || route.Sight == sightPath && callerKindFactsOf(route.Caller.Kind).browserLate
}

func refusesEveryBrowserLate(rule callerRule) bool {
	switch rule.Kind {
	case callerExclusionRosterReader, callerAccessAccount, callerAdmin, callerAdminApprove, callerSessionMoveConsumer, callerBoxSession,
		callerProvenSession, callerPrivacyStore, callerNamedSession, callerWorkflowWaitSession:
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
// (sightNotFound), every other class's 403 RESTRICTED_MEMBER. Every other viewer meets no refusal
// of the gate, and a read's handler runs once, handed HIDDEN's value. A write behind the gate may
// be refused by its own decoder or keyed layer for the probe body, so a write it passes is held to
// meeting no refusal of the gate. A row where a person at a browser meets its caller rule's own
// refusal whatever row its path names answers each viewer that refusal, and no handler
// (answersEveryBrowserItsRule), or, where its late part refuses them, to each viewer the sight
// gate passes (refusesEveryBrowserLate). Each pass's count is held to the rows the server mounts.
func TestEveryRowHoldsAHiddenViewerByItsClass(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	table := fixture.rig.served.routes()
	mounted := len(fixture.rig.served.routeIndex) + len(fixture.rig.served.routeIndexV2)
	walk := func(t *testing.T, hiddenPrivate bool) {
		t.Helper()
		walked, ran := 0, 0
		for _, route := range table {
			name := route.Method + " " + route.Pattern
			row, addressed := sightStatements[route.ProjectOf]
			spellings := []bool{false}
			if addressed && row.kind != "" && route.IDs != nil && route.IDs.Kind == row.kind {
				spellings = append(spellings, true)
			}
			for _, short := range spellings {
				path := fixture.path(route, fixture.hidden, short)
				hiddenValue := ""
				if addressed {
					hiddenValue = fixture.value(route, row.value, fixture.hidden)
				}
				for _, login := range []string{sightRestricted, sightOutsider, sightControl} {
					runs, handed, marked := 0, "", false
					probed := route
					probed.Handler = func(w http.ResponseWriter, r *http.Request) {
						runs++
						if addressed {
							handed = r.PathValue(row.value)
						}
						marked = hidesPathTarget(r)
						w.WriteHeader(http.StatusNoContent)
					}
					mux := http.NewServeMux()
					mux.Handle(route.Method+" "+route.Pattern, fixture.rig.served.routeHandler(probed))
					response := httptest.NewRecorder()
					mux.ServeHTTP(response, sightRequest(route, path, login))
					if answersEveryBrowserItsRule(route) {
						if runs != 0 || !answersCode(gateRefusalOf(response).Code, callerRuleRefusalCode(route.Caller)) {
							t.Errorf("%s (%s) at %s as %s: ran %d times, answered %d %s; want its caller rule's refusal, %s",
								name, route.Sight, path, login, runs, response.Code, response.Body.String(), callerRuleRefusalCode(route.Caller))
						}
						continue
					}
					refused := sightWalkWant(route, login, hiddenPrivate)
					if !refused && refusesEveryBrowserLate(route.Caller) {
						if runs != 0 || !answersCode(gateRefusalOf(response).Code, callerRuleRefusalCode(route.Caller)) {
							t.Errorf("%s (%s) at %s as %s: ran %d times, answered %d %s; want its caller rule's late refusal, %s",
								name, route.Sight, path, login, runs, response.Code, response.Body.String(), callerRuleRefusalCode(route.Caller))
						}
						ran += runs
						continue
					}
					switch {
					case refused && short && route.Sight == sightPath:
						if runs != 0 || response.Code != http.StatusNotFound {
							t.Errorf("%s at %s as %s: ran %d times, answered %d %s; want the 404 of an id nobody holds",
								name, path, login, runs, response.Code, response.Body.String())
						}
					case refused && route.Sight == sightPath && fixture.rig.served.heldByTheHiddenTargetCheck(route):
						// The hidden-target check outside the gate (withinSeenTarget) is the one check
						if runs != 0 && !marked || refusedByTheGate(route, response) {
							t.Errorf("%s (%s) at %s as %s: ran %d times (marked hidden %t), answered %d %s; want the hidden-target check's answer of a missing row",
								name, route.Sight, path, login, runs, marked, response.Code, response.Body.String())
						}
					case refused && route.Sight == sightProjectSettings && login == sightRestricted:
						if runs != 0 || response.Code != http.StatusForbidden || gateRefusalOf(response).Code != apicode.RestrictedMember.Name() {
							t.Errorf("%s at %s as %s: ran %d times, answered %d %s; want 403 RESTRICTED_MEMBER",
								name, path, login, runs, response.Code, response.Body.String())
						}
					case refused:
						if runs != 0 || !refusedByTheGate(route, response) {
							t.Errorf("%s (%s) at %s as %s: ran %d times, answered %d %s; want the gate's own answer",
								name, route.Sight, path, login, runs, response.Code, response.Body.String())
						}
					case refusedByTheGate(route, response):
						t.Errorf("%s (%s) at %s as %s: the gate refused it (%d %s); want it passed on",
							name, route.Sight, path, login, response.Code, response.Body.String())
					case hiddenPrivate && login == sightOutsider && route.Sight == sightUntilPrivate &&
						documentPathOf(route) == projectPathArtifact && !strings.Contains(route.Pattern, "{kind}"):
						// route the gate does not hold (withinSeenDocument) answers a document it
						byID := readsDocumentByID(route, documentRowOf(route))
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
			walked++
		}
		if walked == 0 || walked != mounted {
			t.Fatalf("walked %d rows, want every one of the %d the server mounts", walked, mounted)
		}
		if ran == 0 {
			t.Fatal("no handler ran: a walk that every gate refused proves nothing of what it passes")
		}
		t.Logf("walked %d rows; %d handler runs", walked, ran)
	}
	t.Run("HIDDEN private", func(t *testing.T) { walk(t, true) })
	fixture.hiddenNoLonger(t)
	t.Run("no project private", func(t *testing.T) { walk(t, false) })
}

func TestRestrictedMemberGetsTheLandedSightRefusals(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	for _, target := range []string{
		"/api/v2/projects/HIDDEN/exclusion-roster",
		"/api/v1/agents/missing-session/messages?limit=bad",
		"/api/v2/agents/missing-session/messages",
		"/api/v1/me/replies?limit=bad",
		"/api/v2/me/threads",
		"/api/v2/asks",
	} {
		t.Run(target, func(t *testing.T) {
			got := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, sightRestricted)
			if got.Code != http.StatusForbidden || gateRefusalOf(got).Code != apicode.RestrictedMember.Name() {
				t.Fatalf("restricted caller got %d %s; want 403 RESTRICTED_MEMBER before the handler reads", got.Code, got.Body)
			}
		})
	}
}

func TestRestrictedMemberCannotProbeAsksWaitingOnLogin(t *testing.T) {
	t.Parallel()
	const (
		restricted = "carol@example.com"
		signedIn   = "bob@example.com"
		unknown    = "nobody-signed-in@example.com"
	)
	var lookups atomic.Int64
	handler, database, deps := newTestServer(t, testServerOptions{
		tracer: waitingOnLoginTracer{lookups: &lookups},
	})
	createTestProject(t, handler, "HOME")
	seedMember(t, database, deps, restricted, "restricted", "")
	seedMember(t, database, deps, signedIn, "full", "")

	target := func(login string) string { return "/api/v2/asks?waiting_on=" + login }
	known := dispatchRequest(t, handler, http.MethodGet, target(signedIn), nil, restricted)
	missing := dispatchRequest(t, handler, http.MethodGet, target(unknown), nil, restricted)
	for login, answer := range map[string]*httptest.ResponseRecorder{signedIn: known, unknown: missing} {
		if answer.Code != http.StatusForbidden || gateRefusalOf(answer).Code != apicode.RestrictedMember.Name() {
			t.Errorf("restricted waiting_on=%s: %d %s, want 403 RESTRICTED_MEMBER", login, answer.Code, answer.Body.String())
		}
	}
	if known.Body.String() != missing.Body.String() {
		t.Errorf("restricted answers differ: signed-in %q, unknown %q", known.Body.String(), missing.Body.String())
	}
	if got := lookups.Load(); got != 0 {
		t.Errorf("restricted filter looked up %d target logins in people, want none", got)
	}

	before := lookups.Load()
	fullKnown := dispatchRequest(t, handler, http.MethodGet, target(signedIn), nil, signedIn)
	if fullKnown.Code != http.StatusOK {
		t.Errorf("full member with a signed-in login: %d %s, want 200", fullKnown.Code, fullKnown.Body.String())
	}
	fullMissing := dispatchRequest(t, handler, http.MethodGet, target(unknown), nil, signedIn)
	if fullMissing.Code != http.StatusBadRequest || gateRefusalOf(fullMissing).Code != apicode.AssigneeNotAllowed.Name() {
		t.Errorf("full member with an unknown login: %d %s, want 400 ASSIGNEE_NOT_ALLOWED", fullMissing.Code, fullMissing.Body.String())
	}
	if got := lookups.Load() - before; got != 2 {
		t.Errorf("full member looked up %d target logins in people, want two (tracer control)", got)
	}
}

type waitingOnLoginTracer struct{ lookups *atomic.Int64 }

func (tr waitingOnLoginTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select exists(select 1 from people where email = $1)") {
		tr.lookups.Add(1)
	}
	return ctx
}

func (waitingOnLoginTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestProjectIssuePageWithholdsPrivateCardsAndCountFromFullOutsider(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	path := "/api/v2/projects/" + f.hidden.key + "/issues?limit=1"
	visible := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, sightControl)
	if visible.Code != http.StatusOK {
		t.Fatalf("private project member read: %d %s", visible.Code, visible.Body.String())
	}
	answer := decodeBody[page[displaymodel.IssueSummary]](t, visible)
	if answer.Total < 2 || len(answer.Items) != 1 {
		t.Fatalf("private project member read returned %d cards, total %d; want one card and at least two matches", len(answer.Items), answer.Total)
	}
	hidden := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, sightOutsider)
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
	fixture := newSightFixture(t)
	handler := fixture.rig.handler
	token := mintPersonalToken(t, handler, sightOutsider, "a writer", []string{model.ScopePerson}).Token
	writes := []struct{ hidden, missing string }{
		{"/api/v2/issues/" + fixture.hidden.issue + "/comments", "/api/v2/issues/" + sightHidden + "-404/comments"},
		{"/api/v2/messages/" + fixture.hidden.message + "/replies", "/api/v2/messages/" + uuid.NewString() + "/replies"},
	}
	body := map[string]any{"body": "A write that reaches nothing."}
	bearerOnly := 0
	for _, route := range fixture.rig.served.routes() {
		if callerRuleAuth(route.Caller) != "bearer" || route.Sight != sightPath {
			continue
		}
		bearerOnly++
		hidden := fixture.path(route, fixture.hidden, false)
		missing := strings.Replace(hidden, fixture.hidden.issue, sightHidden+"-404", 1)
		if strings.Contains(route.Pattern, "{id}") {
			missing = strings.Replace(missing, fixture.value(route, "id", fixture.hidden), uuid.NewString(), 1)
		}
		hiddenAnswer := dispatchRequest(t, handler, route.Method, hidden, body, sightOutsider)
		missingAnswer := dispatchRequest(t, handler, route.Method, missing, body, sightOutsider)
		if hiddenAnswer.Code != missingAnswer.Code || gateRefusalOf(hiddenAnswer).Code != gateRefusalOf(missingAnswer).Code {
			t.Errorf("%s %s by %s's cookie: %d %s, and at a row nobody holds %d %s; want one refusal", route.Method, hidden,
				sightOutsider, hiddenAnswer.Code, hiddenAnswer.Body.String(), missingAnswer.Code, missingAnswer.Body.String())
		}
	}
	if bearerOnly == 0 {
		t.Fatal("no row admits a bearer alone, so no browser's write of one was compared")
	}
	for _, write := range writes {
		for name, send := range map[string]func(path string) *httptest.ResponseRecorder{
			"cookie": func(path string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, path, body, sightOutsider)
			},
			"personal token": func(path string) *httptest.ResponseRecorder {
				return tokenRequest(t, handler, http.MethodPost, path, body, token, "")
			},
		} {
			hidden, missing := send(write.hidden), send(write.missing)
			if hidden.Code != missing.Code || gateRefusalOf(hidden).Code != gateRefusalOf(missing).Code || hidden.Code < http.StatusBadRequest {
				t.Errorf("%s by %s's %s: %d %s, and at a row nobody holds %d %s; want one refusal",
					write.hidden, sightOutsider, name, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
			}
		}
	}
	if taken := dispatchRequest(t, handler, http.MethodPost, writes[0].hidden, body, sightControl); taken.Code != http.StatusCreated {
		t.Fatalf("%s by %s, who sees HIDDEN: %d %s, want 201", writes[0].hidden, sightControl, taken.Code, taken.Body.String())
	}
	files := func() string {
		return fixture.lookup(`select count(*)::text from artifacts where session_id = $1`, sightHiddenSession)
	}
	before := files()
	upload := func(session, login string) *httptest.ResponseRecorder {
		return multipartRequest(t, handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": "shot.png"},
			"shot.png", "image/png", pngBytes("a shot"), login)
	}
	hidden, missing := upload(sightHiddenSession, sightOutsider), upload("session-nobody-has-used-0001", sightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() {
		t.Errorf("an upload into HIDDEN's session's conversation by %s: %d %s, and into a session nobody has used %d %s; want one 404",
			sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	if after := files(); after != before {
		t.Errorf("%s's refused upload wrote into HIDDEN's session's conversation: %s files, %s before", sightOutsider, after, before)
	}
	for session, owner := range map[string]string{"session-of-SEEN-tied-hidden": sightControl, "session-of-SEEN-tied-outsider": sightOutsider} {
		seedExec(t, fixture.rig.database, "place "+session+" in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, sightSeen)
		seedExec(t, fixture.rig.database, "tie "+session+" to "+owner, `insert into session_owners (session_id, login) values ($1, $2)`, session, owner)
	}
	if tied, missing := upload("session-of-SEEN-tied-hidden", sightOutsider), upload("session-nobody-has-used-0002", sightOutsider); tied.Code != http.StatusNotFound || tied.Body.String() != missing.Body.String() {
		t.Errorf("an upload by %s into a SEEN session tied to a person on HIDDEN's list: %d %s, and into a session nobody has used %d %s; want one 404",
			sightOutsider, tied.Code, tied.Body.String(), missing.Code, missing.Body.String())
	}
	if own := upload("session-of-SEEN-tied-outsider", sightOutsider); own.Code != http.StatusCreated {
		t.Errorf("an upload by %s into a SEEN session tied to itself: %d %s, want 201", sightOutsider, own.Code, own.Body.String())
	}
	fixture.hiddenNoLonger(t)
	if taken := upload(sightHiddenSession, sightOutsider); taken.Code != http.StatusCreated {
		t.Errorf("an upload into HIDDEN's session's conversation by %s once no project is private: %d %s, want 201",
			sightOutsider, taken.Code, taken.Body.String())
	}
}

func (f *sightFixture) keyedWrite(method, path, body, key, login string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	f.rig.handler.ServeHTTP(response, request)
	return response
}

// TestTheGateRefusesBeforeTheRouteDecodesOrClaimsAKey: on a write the gate judges, sightOutsider's
// rename of HIDDEN's issue with a body the route's decoder refuses (a number where the title goes)
// is answered the gate's 404, as the same rename of an issue nobody holds is, and not the
// decoder's 400. A comment's create is judged by the hidden-target check alone (withinSeenTarget),
// which hands the same kind of undecodable comment on HIDDEN's issue on marked, so the decoder's
// 400 answers it as it answers the comment on an issue nobody holds: one answer for both. Neither
// refusal claims its idempotency key: the key, sent again with a body the route takes on SEEN's
// issue, is a key nobody claimed, and the write is taken. The same undecodable body on SEEN's
// issue reaches the decoder, the control that it is undecodable.
func TestTheGateRefusesBeforeTheRouteDecodesOrClaimsAKey(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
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
		hidden := f.keyedWrite(write.method, at(f.hidden.issue), write.undecodable, key, sightOutsider)
		missing := f.keyedWrite(write.method, at(sightHidden+"-1999999999"), write.undecodable, uuid.NewString(), sightOutsider)
		gateCode, _, _ := codePair(apiV2, apicode.IssueNotFound)
		answered, want := hidden.Code == http.StatusNotFound && gateRefusalOf(hidden).Code == gateCode, "the gate's 404"
		if !write.gate {
			answered, want = hidden.Code == http.StatusBadRequest, "the decoder's 400"
		}
		if !answered || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("%s undecodable on HIDDEN's issue as %s: %d %s, and on an issue nobody holds %d %s; want one answer for both, %s",
				write.name, sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String(), want)
		}
		if decoded := f.keyedWrite(write.method, at(f.seen.issue), write.undecodable, uuid.NewString(), sightOutsider); decoded.Code != http.StatusBadRequest {
			t.Errorf("%s undecodable on SEEN's issue as %s: %d %s, want the decoder's 400", write.name, sightOutsider, decoded.Code, decoded.Body.String())
		}
		if taken := f.keyedWrite(write.method, at(f.seen.issue), write.taken, key, sightOutsider); taken.Code != write.takenStatus {
			t.Errorf("%s on SEEN's issue under the key HIDDEN's refusal was sent with: %d %s, want %d", write.name, taken.Code, taken.Body.String(), write.takenStatus)
		}
	}
}

// TestAViewerWhoSeesARowWritesIt: sightControl, on HIDDEN's list, comments on HIDDEN's issue and
// renames it, and sightRestricted, who sees SEEN alone, comments on SEEN's issue, each while HIDDEN
// is private, and each write is stored.
func TestAViewerWhoSeesARowWritesIt(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	count := func(issue string) string {
		return f.lookup(`select count(*)::text from comments where issue_key = $1`, issue)
	}
	for _, write := range []struct{ login, issue string }{{sightControl, f.hidden.issue}, {sightRestricted, f.seen.issue}} {
		before := count(write.issue)
		path := "/api/v2/issues/" + write.issue + "/comments"
		if taken := f.keyedWrite(http.MethodPost, path, `{"body": "A comment by a viewer who sees the issue."}`, uuid.NewString(), write.login); taken.Code != http.StatusCreated {
			t.Errorf("POST %s as %s: %d %s, want 201", path, write.login, taken.Code, taken.Body.String())
		}
		if after := count(write.issue); after == before {
			t.Errorf("POST %s as %s stored no comment: %s before and after", path, write.login, after)
		}
	}
	path := "/api/v1/issues/" + f.hidden.issue
	if renamed := f.keyedWrite(http.MethodPatch, path, `{"title": "Hidden work, renamed"}`, uuid.NewString(), sightControl); renamed.Code != http.StatusOK {
		t.Errorf("PATCH %s as %s: %d %s, want 200", path, sightControl, renamed.Code, renamed.Body.String())
	}
	if title := f.lookup(`select title from issues where key = $1`, f.hidden.issue); title != "Hidden work, renamed" {
		t.Errorf("HIDDEN's issue is titled %q after %s renamed it", title, sightControl)
	}
}

// TestAPrefixOfAHiddenRowMatchesNothing: eight characters of HIDDEN's comment's id answer
// sightOutsider exactly as eight characters no comment's id starts with, and sightControl reads the
// comment through them.
func TestAPrefixOfAHiddenRowMatchesNothing(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	handler := fixture.rig.handler
	nobody := "ffffffff"
	if strings.HasPrefix(fixture.hidden.comment, nobody) {
		nobody = "00000000"
	}
	hidden := dispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+fixture.hidden.comment[:8], nil, sightOutsider)
	missing := dispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+nobody, nil, sightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || gateRefusalOf(hidden).Code != gateRefusalOf(missing).Code ||
		strings.Contains(hidden.Body.String(), fixture.hidden.comment) {
		t.Errorf("a prefix of HIDDEN's comment as %s: %d %s; a prefix nobody's id starts with: %d %s; want one 404",
			sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	if seen := dispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+fixture.hidden.comment[:8], nil, sightControl); seen.Code != http.StatusOK ||
		!strings.Contains(seen.Body.String(), fixture.hidden.comment) {
		t.Fatalf("a prefix of HIDDEN's comment as %s: %d %s, want the comment", sightControl, seen.Code, seen.Body.String())
	}
}

// TestEachSightRuleRefusesTheRowThatBreaksIt holds each rule of sightClassRefusals to the made-up
// row that breaks it, and to a row of the same shape that keeps it.
func TestEachSightRuleRefusesTheRowThatBreaksIt(t *testing.T) {
	t.Parallel()
	row := func(method, pattern string, caller callerKind, scope writeScope, sight sightClass) apiRoute {
		return mountRow(routeRow{Method: method, Pattern: pattern, Caller: callerRule{Kind: caller}, Scope: scope, Sight: sight, Versions: onlyV2})[0]
	}
	session := func(route apiRoute) apiRoute {
		route.ProjectOf = projectPathSession
		return route
	}
	reach := func(pattern string, admins bool) apiRoute {
		return mountRow(routeRow{Method: http.MethodGet, Pattern: pattern, Caller: callerRule{Kind: callerSignedIn}, Sight: sightPath,
			AdminsReach: admins, AccessAccountsReach: !admins, Versions: onlyV2})[0]
	}
	privacyReach := func(method, pattern string, caller callerKind) apiRoute {
		return mountRow(routeRow{Method: method, Pattern: pattern, Caller: callerRule{Kind: caller}, Sight: sightPath,
			PrivacyStoresReach: true, Versions: onlyV2})[0]
	}
	for _, rule := range []struct {
		name          string
		breaks, keeps apiRoute
		says          string
	}{
		{"a row states a class", row(http.MethodGet, "/widgets", callerSignedIn, "", sightUnset),
			row(http.MethodGet, "/widgets", callerSignedIn, "", sightUntilPrivate), "no sight class"},
		{"a path row's path names a row", row(http.MethodGet, "/widgets/{id}", callerSignedIn, "", sightPath),
			row(http.MethodGet, "/issues/{key}/widgets", callerSignedIn, "", sightPath), "names no row"},
		{"a public row reads no project's row", row(http.MethodGet, "/widgets", callerNone, "", sightOwn),
			row(http.MethodGet, "/widgets", callerNone, "", sightDeployment), "a public route"},
		{"a project's write holds its row", row(http.MethodPost, "/issues/{key}/widgets", callerSignedIn, scopeProject, sightFiltered),
			row(http.MethodPost, "/issues/{key}/widgets", callerSignedIn, scopeProject, sightPath), "a project's write"},
		{"a project's write is held by no until-private class", row(http.MethodPost, "/issues/{key}/widgets", callerSignedIn, scopeProject, sightUntilPrivate),
			row(http.MethodPost, "/issues/{key}/widgets", callerSignedIn, scopeProject, sightPath), "a project's write states sightUntilPrivate"},
		{"an own row reads no project's row", row(http.MethodGet, "/comments/{id}/widgets", callerSignedIn, "", sightOwn),
			row(http.MethodGet, "/me/widgets", callerSignedIn, "", sightOwn), "its path names a project's row"},
		{"an open-only row names no row", session(row(http.MethodPost, "/agents/{session_id}/artifacts", callerSignedIn, scopeSession, sightOpenOnly)),
			session(row(http.MethodPost, "/agents/{session_id}/artifacts", callerSignedIn, scopeSession, sightPath)), "which sightOpenOnly serves"},
		{"a filtered row names no row", row(http.MethodGet, "/comments/{id}/widgets", callerSignedIn, "", sightFiltered),
			row(http.MethodGet, "/comments/{id}/widgets", callerSignedIn, "", sightPath), "which sightFiltered serves"},
		{"an administrator reaches a project's access record alone", reach("/projects/{key}/issues", true),
			reach("/projects/{key}/access", true), "this route is not a project's access record"},
		{"an access account reaches a project's membership answer alone", reach("/projects/{key}/issues", false),
			reach("/projects/{key}/membership", false), "this route is not a project's membership answer"},
		{"a privacy store reaches only privacy-state routes", privacyReach(http.MethodGet, "/projects/{key}/issues", callerPrivacyStore),
			privacyReach(http.MethodGet, projectPrivacyStatePattern, callerPrivacyStore), "PrivacyStoresReach is permitted only"},
		{"only a privacy store's caller kind reaches privacy-state routes", privacyReach(http.MethodGet, projectPrivacyStatePattern, callerSignedIn),
			privacyReach(http.MethodGet, projectPrivacyStatePattern, callerPrivacyStore), "PrivacyStoresReach is permitted only"},
		{"a privacy store writes no privacy state", privacyReach(http.MethodPut, projectPrivacyStatePattern, callerPrivacyStore),
			privacyReach(http.MethodGet, projectPrivacyStatePattern, callerPrivacyStore), "PrivacyStoresReach is permitted only"},
		{"a privacy store reads no acknowledgement", privacyReach(http.MethodGet, projectPrivacyAckPattern, callerPrivacyStore),
			privacyReach(http.MethodPut, projectPrivacyAckPattern, callerPrivacyStore), "PrivacyStoresReach is permitted only"},
		{"a row with no method and another path reaches nothing", privacyReach("", "/projects/{key}/issues", callerPrivacyStore),
			privacyReach(http.MethodPut, projectPrivacyAckPattern, callerPrivacyStore), "PrivacyStoresReach is permitted only"},
	} {
		if refused := sightClassRefusals([]apiRoute{rule.breaks}); len(refused) != 1 || !strings.Contains(refused[0], rule.says) {
			t.Errorf("%s: the row that breaks it was refused %q, want one refusal saying %q", rule.name, refused, rule.says)
		}
		if refused := sightClassRefusals([]apiRoute{rule.keeps}); len(refused) != 0 {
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
		return withHeldViewer(context.Background(), viewer)
	}
	open := listAnswerSight(with(model.Viewer{Open: true, Sees: []string{"A"}}))
	one := listAnswerSight(with(model.Viewer{Restricted: true, Sees: []string{"A", "B"}}))
	same := listAnswerSight(with(model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"A", "B"}}))
	other := listAnswerSight(with(model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"A"}}))
	none := listAnswerSight(context.Background())
	if open != "" || one == "" || one != same || one == other || none == "" || none == one || none == other {
		t.Fatalf("sights: open %q, restricted A,B %q, open A,B %q, open A %q, no viewer %q", open, one, same, other, none)
	}
}

// TestTheGateRefusesACallerWhoseLookupFails: every row of the table whose class reads the caller's
// viewer (all but sightOwn and sightDeployment; a bearer-only row refuses a browser first), its
// handler replaced by a counter, is sent its probe at a browser while every read of the sign-in
// fails (flakyIdentity): no handler runs, and the gate answers the lookup's own 503
// SIGNIN_UNAVAILABLE (requestViewerOf) on at least one row of each such class. Before the document
// check's own tests found it, the gate took a failed lookup for a caller that did not authenticate
// and passed the request on for a layer behind to refuse, so a handler that reads no caller of its
// own served it.
func TestTheGateRefusesACallerWhoseLookupFails(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	createArtifactIssue(t, handler)
	flaky := &flakyIdentity{inner: served.deps.Identity}
	served.deps.Identity = flaky
	refusedBy := map[sightClass]int{}
	for _, route := range readOnlyTable() {
		if route.Sight == sightOwn || route.Sight == sightDeployment || route.Caller.Kind == callerBearer {
			continue
		}
		name := route.Method + " " + route.Pattern
		var ran atomic.Int32
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
		alone := http.NewServeMux()
		alone.HandleFunc(name, served.routeHandler(route))
		path := routeProbePath(route.Pattern)
		if _, member, arm, union := unionProbe(route, nil); union && member == "kind" {
			path = strings.ReplaceAll(path, "{kind}", arm)
		}
		var body io.Reader
		if route.Method != http.MethodGet {
			body = strings.NewReader(routeProbeBody(route))
		}
		request := httptest.NewRequest(route.Method, path, body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		flaky.failures.Store(1 << 30)
		alone.ServeHTTP(response, request)
		flaky.failures.Store(0)
		if ran.Load() != 0 {
			t.Errorf("%s (%s) at %s: the handler ran while the caller's lookup failed (answered %d %s), want the gate to refuse",
				name, route.Sight, path, response.Code, response.Body.String())
		}
		if response.Code == http.StatusServiceUnavailable && strings.Contains(response.Body.String(), apicode.SigninUnavailable.Name()) {
			refusedBy[route.Sight]++
		}
	}
	for _, class := range []sightClass{sightPath, sightFiltered, sightOpenOnly, sightUntilPrivate} {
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
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	createArtifactIssue(t, handler)
	nobody := resolvedCaller{actor: model.Actor{Kind: "user", ID: "alice"}}
	classes := map[sightClass]int{}
	for _, route := range readOnlyTable() {
		if route.Sight == sightOwn || route.Sight == sightDeployment || route.Caller.Kind == callerBearer {
			continue
		}
		name := route.Method + " " + route.Pattern
		var ran atomic.Int32
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
		alone := http.NewServeMux()
		alone.HandleFunc(name, served.routeHandler(route))
		path := routeProbePath(route.Pattern)
		if _, member, arm, union := unionProbe(route, nil); union && member == "kind" {
			path = strings.ReplaceAll(path, "{kind}", arm)
		}
		var body io.Reader
		if route.Method != http.MethodGet {
			body = strings.NewReader(routeProbeBody(route))
		}
		request := httptest.NewRequestWithContext(context.WithValue(context.Background(), resolvedCallerKey{}, nobody), route.Method, path, body)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		alone.ServeHTTP(response, request)
		switch {
		case ran.Load() != 0:
			t.Errorf("%s (%s) at %s with a caller that carries no credential: the handler ran %d times (answered %d %s), want no run",
				name, route.Sight, path, ran.Load(), response.Code, response.Body.String())
		case response.Code == http.StatusUnauthorized && strings.Contains(response.Body.String(), apicode.NoIdentity.Name()):
			classes[route.Sight]++
		case response.Code == http.StatusForbidden && strings.Contains(response.Body.String(), apicode.OAuthScopeRequired.Name()),
			response.Code == http.StatusForbidden && !callerRuleRefusalCode(route.Caller).IsZero() && strings.Contains(response.Body.String(), callerRuleRefusalCode(route.Caller).Name()):
		default:
			t.Errorf("%s (%s) at %s with a caller that carries no credential: answered %d %s, want 401 %s or the caller gate's 403 %s or its rule's own code",
				name, route.Sight, path, response.Code, response.Body.String(), apicode.NoIdentity.Name(), apicode.OAuthScopeRequired.Name())
		}
	}
	for _, class := range []sightClass{sightPath, sightFiltered, sightOpenOnly, sightUntilPrivate} {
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
//   - the unlisted person's token naming the private project renames the private issue through
//     to its handler, by its list, and is held at the project check on a comment on the private
//     project's document by id, which its person does not read;
//   - the owner's token naming the private project comments on that document through to its
//     handler;
//   - the same unlisted token's read of the private issue is the gate's 404 of a row nobody holds,
//     and the owner's token reads it;
//   - the unlisted person's person-scoped token, which names no project, and the unlisted
//     person's sign-in are each answered the gate's 404 on the rename.
func TestAProjectScopedCredentialsWriteIsTheProjectChecksAndEveryOtherRequestTheGates(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := newPrivateDocumentRig(t, testServerOptions{tracer: reads})
	unlisted := rig.namingTokenOf(unlistedPerson)
	const personScoped = "the unlisted person's token naming no project"
	answer := personScopedTokenAnswer(rig.caller.jkt)
	answer.Person = unlistedPerson
	rig.broker.Says(personScoped, answer)
	issue := "/api/v1/issues/" + rig.private.issue
	comments := "/api/v1/artifacts/" + rig.private.document + "/comments"
	rename := map[string]any{"title": "Renamed by whoever may"}
	note := map[string]any{"body": "A note on the handbook."}
	keyed := func(request *http.Request) *http.Request {
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return request
	}
	sign := func(method, path, token string, body any) *http.Request {
		return keyed(rig.caller.presenting(t, method, path, token, body))
	}
	for _, c := range []struct {
		name, route string
		request     *http.Request
		ran, status int
	}{
		{"the unlisted person's token naming the private project renames its issue", "PATCH /api/v1/issues/{key}",
			sign(http.MethodPatch, issue, unlisted, rename), 1, http.StatusNoContent},
		{"the unlisted person's token naming the private project comments on its document by id", "POST /api/v1/artifacts/{id}/comments",
			sign(http.MethodPost, comments, unlisted, note), 0, http.StatusForbidden},
		{"the owner's token naming the private project comments on its document by id", "POST /api/v1/artifacts/{id}/comments",
			sign(http.MethodPost, comments, namingToken, note), 1, http.StatusNoContent},
		{"the unlisted person's token naming the private project reads its issue", "GET /api/v1/issues/{key}",
			sign(http.MethodGet, issue, unlisted, nil), 0, http.StatusNotFound},
		{"the owner's token naming the private project reads its issue", "GET /api/v1/issues/{key}",
			sign(http.MethodGet, issue, namingToken, nil), 1, http.StatusNoContent},
		{"the unlisted person's token naming no project renames the private issue", "PATCH /api/v1/issues/{key}",
			sign(http.MethodPatch, issue, personScoped, rename), 0, http.StatusNotFound},
		{"the unlisted person's sign-in renames the private issue", "PATCH /api/v1/issues/{key}",
			keyed(newDispatchRequest(t, http.MethodPatch, issue, rename, unlistedPerson)), 0, http.StatusNotFound},
	} {
		got, ran, _ := throughChain(t, rig.served, reads, c.route, c.request)
		if ran != c.ran || got.Code != c.status {
			t.Errorf("%s: ran the handler %d times and answered %d %s; want %d runs and %d",
				c.name, ran, got.Code, strings.TrimSpace(got.Body.String()), c.ran, c.status)
		}
		if c.status == http.StatusNotFound && !refusedByTheGate(tableRoute(t, c.route), got) {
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
// project's row, which its list decides (R-35), still waits on the sight gate's read of what its
// person reads (holdToSight). When that read fails - here past its deadline - the gate refuses the
// write with that failure, a server fault (5xx), with the status and refusal code it answers the
// token's read of the row under the same fault, and no handler runs: it never falls back to the
// list. The same write without the fault reaches its handler by the list, so the fault is what
// refuses it.
func TestAScopedListWriteWhoseViewerReadFailsIsRefused(t *testing.T) {
	t.Parallel()
	reads := &failingProjectReads{}
	rig := newPrivateDocumentRig(t, testServerOptions{tracer: reads})
	unlisted := rig.namingTokenOf(unlistedPerson)
	issue := "/api/v1/issues/" + rig.private.issue
	rename := map[string]any{"title": "Renamed by its list"}
	keyed := func(request *http.Request) *http.Request {
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return request
	}
	failing := func(request *http.Request) *http.Request {
		return request.WithContext(context.WithValue(request.Context(), failedProjectReadKey{}, true))
	}
	const patch, get = "PATCH /api/v1/issues/{key}", "GET /api/v1/issues/{key}"
	write, ran, _ := throughChain(t, rig.served, &reads.projectReads, patch,
		failing(keyed(rig.caller.presenting(t, http.MethodPatch, issue, unlisted, rename))))
	read, readRan, _ := throughChain(t, rig.served, &reads.projectReads, get,
		failing(rig.caller.presenting(t, http.MethodGet, issue, namingToken, nil)))
	if ran != 0 || write.Code < http.StatusInternalServerError {
		t.Errorf("the unlisted person's token renames the private issue by its list while its viewer read fails: ran the handler %d times and answered %d %s; want no run and the read's failure",
			ran, write.Code, strings.TrimSpace(write.Body.String()))
	}
	if readRan != 0 || read.Code != write.Code || gateRefusalOf(read).Code != gateRefusalOf(write).Code {
		t.Errorf("the owner's token reads the private issue while its viewer read fails: ran the handler %d times and answered %d %s; want no run and the answer the scoped write got, %d %s",
			readRan, read.Code, strings.TrimSpace(read.Body.String()), write.Code, strings.TrimSpace(write.Body.String()))
	}
	if taken, takenRan, _ := throughChain(t, rig.served, &reads.projectReads, patch,
		keyed(rig.caller.presenting(t, http.MethodPatch, issue, unlisted, rename))); takenRan != 1 {
		t.Errorf("the same rename with its viewer read answered: ran the handler %d times and answered %d %s; want the handler once, by its list",
			takenRan, taken.Code, strings.TrimSpace(taken.Body.String()))
	}
}
