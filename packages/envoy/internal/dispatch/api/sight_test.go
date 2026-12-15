package api

// sight_test.go holds the sight gate (sight.go) to its classes: register refuses a table whose
// classes the gate cannot hold, every row of the table answers a caller that does not see the row
// its path names as one nobody holds, the rows held until a project is private refuse every caller
// once one is, a prefix of a hidden row matches nothing, and a kept list answer is keyed by what its
// caller sees.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The fixture's projects and people. SEEN is public and its list names sightRestricted, a
// restricted member; HIDDEN is private, owned by alice, and its list names sightControl. Neither
// list names sightOutsider, a full member.
const (
	sightSeen       = "SEEN"
	sightHidden     = "HIDDEN"
	sightControl    = "control@example.com"
	sightOutsider   = "outsider@example.com"
	sightRestricted = "restricted@example.com"
)

// sightFixture is a server holding SEEN and HIDDEN, each with an issue, a project document, an ask,
// a comment and a message on its issue, and HIDDEN's issue with a check result. Two links cross
// from SEEN into HIDDEN: hiddenChild, an issue of HIDDEN whose parent is SEEN's issue, and
// seenWaiting, an issue of SEEN blocked by HIDDEN's issue. hiddenSession acted in HIDDEN
// (session_projects) and holds hiddenFile, a file of its conversation. empty is EMPTY's fixture,
// which the mounted walk alone builds (seedEmptyProject), and hiddenHandoff the handoff its seeds
// write on HIDDEN's issue (seedHiddenReads). walkValues and walkMarkers are what the seeds of
// sightWalkSeeds set: a value of HIDDEN's for one route's wildcard ("<method> <pattern>
// {<wildcard>}"), one query key ("?<key>"), or a row's whole query string ("<method> <pattern> ?")
// (value, sightQueryValue, rowQueries), and more of HIDDEN's rows an answer can name
// (hiddenMarkers).
type sightFixture struct {
	rig                       *brokerTokenRig
	seen, hidden, empty       projectFixture
	hiddenChild, seenWaiting  string
	hiddenSession, hiddenFile string
	hiddenHandoff             string
	// seenValues are the same values of SEEN's, which a test's own seed sets.
	walkValues, seenValues map[string]string
	walkMarkers            []string
	hiddenNoLonger         func(t *testing.T)
}

// sightHiddenSession is the session of the fixture that acted in HIDDEN.
const sightHiddenSession = "session-of-HIDDEN-0001"

// newSightFixture builds the fixture on a server with its test hooks in, so its table is the
// largest any server mounts.
func newSightFixture(t *testing.T) *sightFixture {
	t.Helper()
	return sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), nil)
}

// sightFixtureOn builds the fixture on rig's server, with seed, where it is not nil, run on the
// fixture before HIDDEN turns private, so its writes are made while every agent may make them.
func sightFixtureOn(t *testing.T, rig *brokerTokenRig, seed func(*sightFixture)) *sightFixture {
	t.Helper()
	fixture := &sightFixture{rig: rig, hiddenSession: sightHiddenSession, walkValues: map[string]string{}, seenValues: map[string]string{}}
	fixture.seen = seedProject(t, rig, sightSeen, "Seen")
	fixture.hidden = seedCheckResult(t, rig, seedProject(t, rig, sightHidden, "Hidden"))
	fixture.hiddenChild = createdIssue(t, "file HIDDEN's child of SEEN's issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightHidden, "title": "A HIDDEN child", "parent": fixture.seen.issue, "force": true})).Key
	fixture.seenWaiting = createdIssue(t, "file SEEN's issue blocked by HIDDEN's", rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Waiting on another", "blocked_by": []string{fixture.hidden.issue}, "force": true})).Key
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'hidden-png', 'HIDDEN.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, sightHiddenSession).Scan(&fixture.hiddenFile); err != nil {
		t.Fatalf("store HIDDEN's session's file: %v", err)
	}
	seedExec(t, rig.database, "place the session in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		sightHiddenSession, sightHidden)
	seedExec(t, rig.database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	if seed != nil {
		seed(fixture)
	}
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, rig.database, "make HIDDEN private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(ctx, tx, rig.deps.Events, sightHidden, "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, sightHidden, model.ProjectPrivate, by)
		return err
	})
	seedMember(t, rig.database, rig.deps, sightControl, "full", sightHidden)
	seedMember(t, rig.database, rig.deps, sightOutsider, "full", "")
	seedMember(t, rig.database, rig.deps, sightRestricted, "restricted", sightSeen)
	fixture.hiddenNoLonger = func(t *testing.T) {
		t.Helper()
		accessWrite(t, rig.database, "make HIDDEN public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, sightHidden, model.ProjectPublic, by)
			return err
		})
	}
	return fixture
}

// value is the value of the fixture that a route's wildcard names, of HIDDEN's or of SEEN's: the
// value a seed set for that route's wildcard at of's values (valuesAt, keyed "<method> <pattern>
// {<wildcard>}"), the project's key where the path names a project, the issue's key for every
// other {key}, for an {id} the row of the kind the path names or the route's ID resolves, and
// HIDDEN's session for a {session_id} of HIDDEN's.
func (f *sightFixture) value(route apiRoute, wildcard string, of projectFixture) string {
	if set, held := f.valuesAt(of)[route.Method+" "+route.Pattern+" {"+wildcard+"}"]; held {
		return set
	}
	if set, held := f.readsPathValue(route, wildcard, of); held {
		return set
	}
	switch wildcard {
	case "session_id":
		if of.key == sightHidden {
			return f.hiddenSession
		}
	case "key":
		if route.ProjectOf == projectPathProject {
			return of.key
		}
		return of.issue
	case "id":
		kind := ""
		if route.IDs != nil {
			kind = route.IDs.Kind
		}
		switch {
		case (route.ProjectOf == projectPathArtifact || kind == "artifact") && sightSpecOnly(route.Pattern):
			return f.lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, of.issue)
		case route.ProjectOf == projectPathArtifact || kind == "artifact":
			return of.document
		case route.ProjectOf == projectPathAsk || kind == "ask":
			return of.ask
		case route.ProjectOf == projectPathComment || kind == "comment":
			return of.comment
		case route.ProjectOf == projectPathMessage || kind == "message":
			return of.message
		case route.ProjectOf == projectPathResult:
			return of.result
		}
	case "slug":
		if strings.Contains(route.Pattern, "/issues/{key}/artifacts/") {
			return f.lookup(`select slug from artifacts where issue_key = $1 order by created_at limit 1`, of.issue)
		}
		return f.lookup(`select slug from artifacts where id::text = $1`, of.document)
	case "block_id":
		return f.lookup(`select block_id from document_blocks where artifact_id::text = $1 order by block_id limit 1`, of.document)
	case "number":
		return "1"
	case "phase":
		return sightHandoffPhase
	}
	return "x"
}

// sightHandoffPhase is the phase of the handoff the mounted walk's seeds write on HIDDEN's issue.
const sightHandoffPhase = "plan"

// lookup is the one text value query answers for arg, or x where it answers none.
func (f *sightFixture) lookup(query, arg string) string {
	var value string
	if err := f.rig.database.Pool.QueryRow(context.Background(), query, arg).Scan(&value); err != nil {
		return "x"
	}
	return value
}

// sightSpecOnly reports whether pattern is a document row that reads an issue's spec alone (its
// form, its reviews), so the walk names it the issue's spec rather than the project's document.
func sightSpecOnly(pattern string) bool {
	return strings.HasSuffix(pattern, "/spec-form") || strings.HasSuffix(pattern, "/reviews")
}

// path is route's pattern with each wildcard filled from of (value), and the {id} the path's row
// is written as its first eight characters where short is set.
func (f *sightFixture) path(route apiRoute, of projectFixture, short bool) string {
	path := route.Pattern
	for _, name := range patternWildcards(route.Pattern) {
		value := f.value(route, name, of)
		if short && name == "id" {
			value = sightPrefix(value)
		}
		path = strings.ReplaceAll(path, "{"+name+"}", value)
		path = strings.ReplaceAll(path, "{"+name+"...}", value)
	}
	return path
}

// sightPrefix is id's first eight characters, the shortest id the prefix layer resolves, and id
// itself where it is shorter: a value no row holds (x).
func sightPrefix(id string) string {
	if len(id) < 8 {
		return id
	}
	return id[:8]
}

// request is route's probe at path as login at a browser, with its probe body and a key of its own.
func sightRequest(route apiRoute, path, login string) *http.Request {
	request := httptest.NewRequest(route.Method, path, strings.NewReader(routeProbeBody(route)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return request
}

// refusedByTheGate reports whether response is the gate's own answer to a caller route's class
// refuses: on a sightPath route the 404 of a row the caller does not see or nobody holds
// (sightNotFound), and on every other class 403 RESTRICTED_MEMBER.
func refusedByTheGate(route apiRoute, response *httptest.ResponseRecorder) bool {
	code, message := apicode.RestrictedMember, ""
	if route.Sight == sightPath {
		notFound, noun := sightNotFound(route)
		code, message = notFound, noun+" not found"
	}
	name, status, _ := codePair(route.Version, code)
	refusal := gateRefusalOf(response)
	return response.Code == status && refusal.Code == name && (message == "" || refusal.Error == message)
}

// sightWalkWant is what one viewer, at a browser, is to meet on one row: the gate's refusal, or
// the gate passing it on to what lies behind. A row that admits a bearer alone is passed on to,
// since the row refuses a browser whatever row its path names. A row whose path names HIDDEN's
// session is held to the content rule of a session's files (access.PartyClause), which the
// fixture's session, tied to no person, meets for no viewer while HIDDEN is private, and for no
// restricted member at all.
func sightWalkWant(route apiRoute, login string, hiddenPrivate bool) (refused bool) {
	switch route.Sight {
	case sightPath:
		if route.ProjectOf == projectPathSession {
			return hiddenPrivate || login == sightRestricted
		}
		return route.Auth != authBearer && login != sightControl && (hiddenPrivate || login == sightRestricted)
	case sightUntilPrivate:
		// The gate admits every full member, whatever is private, and refuses a restricted member
		// alone, so a full member meets what lies behind it, which holds what its own reads hold.
		return login == sightRestricted
	case sightOpenOnly:
		return login == sightRestricted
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
// meeting no refusal of the gate. Each pass's count is held to the rows the server mounts.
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
					runs, handed := 0, ""
					probed := route
					probed.Handler = func(w http.ResponseWriter, r *http.Request) {
						runs++
						if addressed {
							handed = r.PathValue(row.value)
						}
						w.WriteHeader(http.StatusNoContent)
					}
					// On a mux of its own, so the path's values are set as the server sets them.
					mux := http.NewServeMux()
					mux.Handle(route.Method+" "+route.Pattern, fixture.rig.served.routeHandler(probed))
					response := httptest.NewRecorder()
					mux.ServeHTTP(response, sightRequest(route, path, login))
					refused := sightWalkWant(route, login, hiddenPrivate)
					switch {
					case refused && short && route.Sight == sightPath:
						// A prefix of a row the caller does not see matches nothing in the prefix
						// layer, which answers the route's own 404 for an id nobody holds.
						if runs != 0 || response.Code != http.StatusNotFound {
							t.Errorf("%s at %s as %s: ran %d times, answered %d %s; want the 404 of an id nobody holds",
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
		if route.Auth != authBearer || route.Sight != sightPath {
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
	// A file sent into the conversation of HIDDEN's session answers sightOutsider as one sent into
	// a session nobody has used, and writes nothing; once no project is private, the same upload
	// is written, so the 404 was the session's sight. (While HIDDEN is private the session's files
	// are held to the content rule, access.PartyClause, which the fixture's session, tied to no
	// person, meets for no viewer but its own.)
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
	// A session that acted in SEEN alone but is tied to sightControl, a person on HIDDEN's list,
	// may hold what its person read, so the rule that reads its files refuses sightOutsider: the
	// upload answers as into a session nobody has used. The same shape tied to sightOutsider itself
	// is taken, so the refusal is the tie's and not the session's.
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

// keyedWrite is method at path as login at a browser, with body sent as it stands and key as its
// idempotency key.
func (f *sightFixture) keyedWrite(method, path, body, key, login string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	f.rig.handler.ServeHTTP(response, request)
	return response
}

// TestTheGateRefusesBeforeTheRouteDecodesOrClaimsAKey: sightOutsider's comment on HIDDEN's issue,
// with a body the route's decoder refuses (a number where the text goes), is answered the gate's
// 404 as the same comment on an issue nobody holds is, and not the decoder's 400; and its
// idempotency key, sent again with a body the route takes on SEEN's issue, is a key nobody claimed:
// the comment is written.
func TestTheGateRefusesBeforeTheRouteDecodesOrClaimsAKey(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	key := uuid.NewString()
	const undecodable = `{"body": 7}`
	hidden := f.keyedWrite(http.MethodPost, "/api/v2/issues/"+f.hidden.issue+"/comments", undecodable, key, sightOutsider)
	missing := f.keyedWrite(http.MethodPost, "/api/v2/issues/"+sightHidden+"-1999999999/comments", undecodable, uuid.NewString(), sightOutsider)
	want, _, _ := codePair(apiV2, apicode.IssueNotFound)
	if hidden.Code != http.StatusNotFound || gateRefusalOf(hidden).Code != want || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("an undecodable comment on HIDDEN's issue as %s: %d %s, and on an issue nobody holds %d %s; want the gate's 404 for both",
			sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	// Control: the same body on SEEN's issue, which sightOutsider sees, reaches the decoder.
	if decoded := f.keyedWrite(http.MethodPost, "/api/v2/issues/"+f.seen.issue+"/comments", undecodable, uuid.NewString(), sightOutsider); decoded.Code != http.StatusBadRequest {
		t.Fatalf("an undecodable comment on SEEN's issue as %s: %d %s, want the decoder's 400", sightOutsider, decoded.Code, decoded.Body.String())
	}
	if taken := f.keyedWrite(http.MethodPost, "/api/v2/issues/"+f.seen.issue+"/comments", `{"body": "A comment under a key nobody claimed."}`, key, sightOutsider); taken.Code != http.StatusCreated {
		t.Fatalf("a comment on SEEN's issue under the key HIDDEN's refusal was sent with: %d %s, want 201", taken.Code, taken.Body.String())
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

// TestTheConversationFileIsReadByWhoSeesItsSession: while HIDDEN is private, the file of HIDDEN's
// session's conversation answers sightOutsider with the 404 of a document nobody holds; once no
// project is private, it answers both sightOutsider and sightControl with itself, so the 404 is the
// file's sight and not a route that serves no conversation file. (While a project is private an
// open viewer reads a session's content only where the access package's content rule admits it,
// SessionContentClause, which this fixture's session, tied to no person, does not meet.)
func TestTheConversationFileIsReadByWhoSeesItsSession(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	path := "/api/v2/artifacts/" + f.hiddenFile
	hidden := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, sightOutsider)
	missing := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/artifacts/"+uuid.NewString(), nil, sightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("GET %s as %s: %d %s, and a document nobody holds %d %s; want one 404", path, sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	f.hiddenNoLonger(t)
	for _, login := range []string{sightOutsider, sightControl} {
		if read := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), f.hiddenFile) {
			t.Fatalf("GET %s as %s once no project is private: %d %s, want the file", path, login, read.Code, read.Body.String())
		}
	}
}

// TestAHiddenCheckAWriteNamesAnswersAsAMissingOne: the check k1 of HIDDEN's verification document,
// named as a risk's or a pointer's far end on SEEN's issue (pointerEnd, which both routes read
// their check through), answers a viewer that sees SEEN alone with the 404 of an address nobody
// holds, before the store's rule of projects could name it; named in a pre-mortem conversion's map
// (premortemChecks), it is absent for that viewer, as an address nobody holds is, with no owed
// index named; a viewer that sees HIDDEN, and a request that carries no viewer, read the check.
func TestAHiddenCheckAWriteNamesAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	verification := f.lookup(`select ref_key from artifacts where issue_key = $1 and name = 'verification.md'`, f.hidden.issue)
	// The check k1's block, by the node id the routes read a block by: `<ref_key>#<block id>`.
	block := f.lookup(`select d.block_id from document_blocks d join artifacts a on a.id = d.artifact_id
		where a.ref_key = $1 and d.block_id like '%k1' order by d.block_id limit 1`, verification)
	hiddenCheck, missingCheck := verification+"#"+block, verification+"-nobody#"+block
	who := model.Actor{Kind: "user", ID: sightOutsider}
	resolve := func(viewer *model.Viewer, address string) error {
		ctx := context.Background()
		if viewer != nil {
			ctx = context.WithValue(ctx, viewerKey{}, *viewer)
		}
		_, _, err := pointerEnd(ctx, f.rig.database.Pool, who, f.seen.issue, graphstore.TuplePreventedBy, address)
		return err
	}
	outsider := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}
	hidden, missing := resolve(outsider, hiddenCheck), resolve(outsider, missingCheck)
	if hidden == nil || missing == nil || hidden.Error() != nodeNotFound(f.seen.issue, hiddenCheck).Error() ||
		missing.Error() != nodeNotFound(f.seen.issue, missingCheck).Error() {
		t.Fatalf("HIDDEN's check as a far end for a viewer that sees SEEN alone: %v; an address nobody holds: %v; want each the 404 of an address nobody holds", hidden, missing)
	}
	insider := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen, sightHidden}}
	if err := resolve(insider, hiddenCheck); err != nil {
		t.Fatalf("HIDDEN's check as a far end for a viewer that sees HIDDEN: %v, want the check", err)
	}
	if err := resolve(nil, hiddenCheck); err != nil {
		t.Fatalf("HIDDEN's check as a far end for a request that carries no viewer: %v, want the check", err)
	}
	convert := func(viewer *model.Viewer) (map[string]premortemCheck, map[string]error) {
		ctx := context.WithValue(context.Background(), viewerKey{}, *viewer)
		checks, owed, err := premortemChecks(ctx, f.rig.database.Pool, who, []PremortemEntry{{Checks: []string{hiddenCheck, missingCheck}}})
		if err != nil {
			t.Fatalf("read a pre-mortem map's checks: %v", err)
		}
		return checks, owed
	}
	if checks, owed := convert(outsider); len(checks) != 0 || len(owed) != 0 {
		t.Fatalf("a pre-mortem map naming HIDDEN's check, for a viewer that sees SEEN alone: checks %v, owed %v; want both absent", checks, owed)
	}
	if checks, _ := convert(insider); checks[hiddenCheck].node.ID == "" {
		t.Fatalf("a pre-mortem map naming HIDDEN's check, for a viewer that sees HIDDEN: checks %v, want the check", checks)
	}
}

// TestAReferencesReadOfASeenRowNamesNoHiddenRow: SEEN's issue holds comments citing HIDDEN's issue,
// HIDDEN's document and the file of HIDDEN's session's conversation, and SEEN's document a version
// citing HIDDEN's document and that file; the references reads of SEEN's issue and of SEEN's
// document, both versions, answer sightOutsider and sightRestricted nothing of HIDDEN's issue,
// document or file but the citing text itself, while sightControl, who sees HIDDEN, is answered
// HIDDEN's issue or document.
func TestAReferencesReadOfASeenRowNamesNoHiddenRow(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	hiddenDocument := "dispatch://" + sightHidden + "/artifact/" + f.lookup(`select slug from artifacts where id::text = $1`, f.hidden.document)
	hiddenFile := "dispatch://agent/" + f.hiddenSession + "/artifact/" + f.lookup(`select slug from artifacts where id::text = $1`, f.hiddenFile)
	createReferenceAPIComment(t, handler, f.seen.issue, "dispatch://"+f.hidden.issue)
	createReferenceAPIComment(t, handler, f.seen.issue, hiddenDocument)
	createReferenceAPIComment(t, handler, f.seen.issue, hiddenFile)
	createProjectDocument(t, handler, sightSeen, "notes.md", "# Notes\n\nSEEN's notes cite "+hiddenDocument+" and "+hiddenFile+".\n")
	title := f.lookup(`select title from issues where key = $1`, f.hidden.issue)
	reads := []string{
		"/api/v1/issues/" + f.seen.issue + "/references", "/api/v2/issues/" + f.seen.issue + "/references",
		"/api/v1/artifacts/" + f.seen.document + "/references", "/api/v2/artifacts/" + f.seen.document + "/references?direction=out",
	}
	seenByControl := false
	for _, path := range reads {
		for _, login := range []string{sightOutsider, sightRestricted} {
			read := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
			body := strings.ReplaceAll(read.Body.String(), hiddenFile, "")
			if read.Code != http.StatusOK || strings.Contains(body, f.hidden.document) || strings.Contains(body, title) ||
				strings.Contains(body, f.hiddenFile) || strings.Contains(body, "HIDDEN.png") {
				t.Errorf("GET %s as %s: %d %.800s; want the references without HIDDEN's document %s, its issue %q or its session's file %s",
					path, login, read.Code, read.Body.String(), f.hidden.document, title, f.hiddenFile)
			}
		}
		control := dispatchRequest(t, handler, http.MethodGet, path, nil, sightControl)
		seenByControl = seenByControl || strings.Contains(control.Body.String(), f.hidden.document) || strings.Contains(control.Body.String(), title)
	}
	if !seenByControl {
		t.Fatal("no references read named HIDDEN's document or issue to a member who sees HIDDEN, so the reads above could not have shown a leak")
	}
}

// TestTheLegionReadOfASeenIssueNamesNoHiddenIssue: SEEN's daemon reports SEEN's issue blocked by
// HIDDEN's issue, by an issue of HIDDEN that no row holds, and by a key of no project at all, and
// waiting in a line it shares with HIDDEN's issue; the Legion read of SEEN's issue, v1 and the v2
// member, names sightOutsider and sightRestricted neither HIDDEN key and no place in the line, and
// keeps the key of no project, while sightControl, who sees HIDDEN, is named all three and its
// place.
func TestTheLegionReadOfASeenIssueNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	unheld, foreign := sightHidden+"-404", "NOPROJECT-7"
	daemon := newFakeLegionDaemon(t, handler, sightSeen)
	daemon.read(t, f.rig.database, fmt.Sprintf(`{"daemon":{"project":%[1]q,"stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"admission":{"cap":1,"active":[],"waiting":[%[3]q,%[2]q],"blocked":[{"issue":%[2]q,"blockedBy":[%[3]q,%[4]q,%[5]q]}]},
		"issues":{%[2]q:{"key":%[2]q,"phase":"implementing"}}}`,
		sightSeen, f.seen.issue, f.hidden.issue, unheld, foreign))
	for _, path := range []string{"/api/v1/issues/" + f.seen.issue + "/legion", "/api/v2/issues/" + f.seen.issue + "?include=legion"} {
		named := func(login string) []string {
			read := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
			if read.Code != http.StatusOK {
				t.Fatalf("GET %s as %s: %d %s", path, login, read.Code, read.Body.String())
			}
			var blockers []string
			for _, key := range []string{f.hidden.issue, unheld, foreign} {
				if strings.Contains(read.Body.String(), key) {
					blockers = append(blockers, key)
				}
			}
			return blockers
		}
		if control := named(sightControl); !slices.Equal(control, []string{f.hidden.issue, unheld, foreign}) {
			t.Fatalf("GET %s as %s, who sees HIDDEN, names %v, want all three blockers", path, sightControl, control)
		}
		for _, login := range []string{sightOutsider, sightRestricted} {
			if blockers := named(login); !slices.Equal(blockers, []string{foreign}) {
				t.Errorf("GET %s as %s names %v, want only %s, the key of no project", path, login, blockers, foreign)
			}
		}
	}
	// The daemon's line holds HIDDEN's issue before SEEN's, so SEEN's issue is second in the whole
	// line and first in the line a viewer that does not see HIDDEN may read. Each viewer is given
	// its own place and its own length, and no caller loses the field.
	for _, held := range []struct {
		what          string
		viewer        *model.Viewer
		place, length int
	}{
		{"a viewer that sees every row", &model.Viewer{Open: true}, 2, 2},
		{"a viewer that sees HIDDEN", &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen, sightHidden}}, 2, 2},
		{"a viewer that sees SEEN alone", &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}, 1, 1},
	} {
		state := &legionIssueState{WaitingLine: &legionIssueWaitingLine{Place: 2, Length: 2}}
		ctx := context.WithValue(context.Background(), viewerKey{}, *held.viewer)
		if err := holdLegionIssueToSight(ctx, f.rig.database.Pool, f.seen.issue, []string{f.hidden.issue, f.seen.issue}, state); err != nil {
			t.Fatalf("hold the Legion state for %s: %v", held.what, err)
		}
		if state.WaitingLine == nil || state.WaitingLine.Place != held.place || state.WaitingLine.Length != held.length {
			t.Errorf("the Legion state of %s holds the waiting line %+v, want place %d of %d", held.what, state.WaitingLine, held.place, held.length)
		}
	}
	// The wait: an ask of HIDDEN's issue is a wait only for a viewer that sees HIDDEN, and an ask
	// id no ask holds is a wait for none of them, since a daemon names an ask Dispatch may have
	// dropped and a reader is told no more than it may read.
	hiddenAsk := f.lookup(`select id::text from asks where issue_key = $1 order by created_at limit 1`, f.hidden.issue)
	if hiddenAsk == "x" {
		t.Fatal("HIDDEN's issue holds no ask, so the wait below would be judged against nothing")
	}
	for _, wait := range []struct {
		what   string
		ask    string
		viewer *model.Viewer
		kept   bool
	}{
		{"HIDDEN's ask for a viewer that sees every row", hiddenAsk, &model.Viewer{Open: true}, true},
		{"HIDDEN's ask for a viewer that sees HIDDEN", hiddenAsk, &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen, sightHidden}}, true},
		{"HIDDEN's ask for a viewer that sees SEEN alone", hiddenAsk, &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}, false},
		{"an ask id no ask holds, for a viewer that sees SEEN alone", uuid.NewString(), &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}, false},
	} {
		state := &legionIssueState{WaitingOn: &legionIssueWaitingOn{Ask: wait.ask}}
		ctx := context.WithValue(context.Background(), viewerKey{}, *wait.viewer)
		if err := holdLegionIssueToSight(ctx, f.rig.database.Pool, f.seen.issue, nil, state); err != nil {
			t.Fatalf("hold the Legion state for %s: %v", wait.what, err)
		}
		if (state.WaitingOn != nil) != wait.kept {
			t.Errorf("the Legion state of %s holds a wait %t, want %t", wait.what, state.WaitingOn != nil, wait.kept)
		}
	}
}

// TestTheSpecFormNamesNoRootItsReaderMayNotRead: HIDDEN's issue is a spec root, and a SEEN issue
// stands under it with a spec of its own. The spec form of that SEEN document names the root to
// sightControl, who sees HIDDEN, and names no root to sightOutsider or sightRestricted, who do
// not, while each still reads the document's own texts: the judgment is every reader's and the
// answer is each reader's.
func TestTheSpecFormNamesNoRootItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true, specRoots: sightHidden + "-1"}), nil)
	handler := f.rig.handler
	if f.hidden.issue != sightHidden+"-1" {
		t.Fatalf("HIDDEN's issue is %s, and the server's spec root is %s-1", f.hidden.issue, sightHidden)
	}
	under := createdIssue(t, "file SEEN's issue under HIDDEN's root", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Under a hidden root", "parent": f.hidden.issue, "force": true,
			"spec": "# Spec\n\n## Requirements\n\n- r1: the work is done.\n"}, "alice")).Key
	document := f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary order by created_at limit 1`, under)
	if document == "x" {
		t.Fatalf("%s holds no spec document", under)
	}
	rootOf := func(login string) string {
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/spec-form", nil, login)
		if read.Code != http.StatusOK {
			t.Fatalf("GET the spec form of %s as %s: %d %s", document, login, read.Code, read.Body.String())
		}
		if root := decodeBody[specFormRead](t, read).Root; root != nil {
			return *root
		}
		return ""
	}
	if control := rootOf(sightControl); control != f.hidden.issue {
		t.Fatalf("the spec form of %s as %s, who sees HIDDEN, names the root %q, want %s", document, sightControl, control, f.hidden.issue)
	}
	for _, login := range []string{sightOutsider, sightRestricted} {
		if root := rootOf(login); root != "" {
			t.Errorf("the spec form of %s as %s names the root %q, which stands in a project that member may not read", document, login, root)
		}
	}
}

// TestTheIssueWalkStopsBelowAHiddenIssue holds seenDescendants, the walk the coverage read and the
// spec form's approved terms share, to what the caller sees: under SEEN's issue stand a SEEN child,
// a HIDDEN child and a SEEN grandchild of that HIDDEN child. A viewer that sees both projects is
// answered all three; one that sees SEEN alone is answered the SEEN child alone, since the walk
// does not pass below the hidden one; and a request that carries no viewer is answered the walk's
// own answer, unheld.
func TestTheIssueWalkStopsBelowAHiddenIssue(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	file := func(project, title, parent string) string {
		return createdIssue(t, "file "+title, dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": title, "parent": parent, "force": true}, "alice")).Key
	}
	seenChild := file(sightSeen, "A seen child", f.seen.issue)
	hiddenChild := file(sightHidden, "A hidden child", f.seen.issue)
	seenGrandchild := file(sightSeen, "A seen child of the hidden one", hiddenChild)
	whole := []string{f.hiddenChild, hiddenChild, seenChild, seenGrandchild}
	slices.Sort(whole)
	walk := func(viewer *model.Viewer) []string {
		ctx := context.Background()
		if viewer != nil {
			ctx = context.WithValue(ctx, viewerKey{}, *viewer)
		}
		under, err := refs.IssueDescendants(ctx, f.rig.database.Pool, model.Actor{Kind: "user", ID: "alice"}, f.seen.issue)
		if err != nil {
			t.Fatalf("read the issues under %s: %v", f.seen.issue, err)
		}
		held, err := seenDescendants(ctx, f.rig.database.Pool, f.seen.issue, under)
		if err != nil {
			t.Fatalf("hold the issues under %s to the viewer: %v", f.seen.issue, err)
		}
		return held
	}
	if every := walk(nil); !slices.Equal(every, whole) {
		t.Fatalf("the walk for a request that carries no viewer = %v, want %v", every, whole)
	}
	both := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen, sightHidden}}
	if sees := walk(both); !slices.Equal(sees, whole) {
		t.Fatalf("the walk for a viewer that sees both projects = %v, want %v", sees, whole)
	}
	seenOnly := &model.Viewer{Open: true, AnyPrivate: true, Sees: []string{sightSeen}}
	if sees := walk(seenOnly); !slices.Equal(sees, []string{seenChild}) {
		t.Fatalf("the walk for a viewer that sees SEEN alone = %v, want only %s: %s stands below %s",
			sees, seenChild, seenGrandchild, hiddenChild)
	}
}

// TestCoverageCountsNoCheckOfAHiddenChild: a check in HIDDEN's issue, a child of SEEN's, serves a
// requirement of SEEN's spec; the coverage of SEEN's issue counts it for sightControl, who sees
// HIDDEN, and for neither sightOutsider nor sightRestricted, who are told the requirement has no
// check.
func TestCoverageCountsNoCheckOfAHiddenChild(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	root := createdIssue(t, "file SEEN's covered issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Covered", "spec": twoRequirements}, "alice"))
	child := createdIssue(t, "file HIDDEN's child of SEEN's covered issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightHidden, "title": "A hidden child", "parent": root.Key, "force": true}, "alice")).Key
	uploadDocument(t, handler, "/api/v1/issues/"+child, "verification.md",
		checkServing("k1", "dispatch://"+root.Key+"/spec#b-r1"))
	checksOf := func(login string) int {
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+root.Key+"/coverage", nil, login)
		if read.Code != http.StatusOK {
			t.Fatalf("GET the coverage of %s as %s: %d %s", root.Key, login, read.Code, read.Body.String())
		}
		coverage := decodeBody[displaymodel.IssueCoverage](t, read)
		for _, requirement := range coverage.Requirements {
			if strings.HasSuffix(requirement.Ref, "#b-r1") {
				return requirement.Checks
			}
		}
		t.Fatalf("the coverage of %s as %s names no r1: %s", root.Key, login, read.Body.String())
		return 0
	}
	if control := checksOf(sightControl); control != 1 {
		t.Fatalf("the coverage of %s as %s, who sees HIDDEN, counts %d checks of r1, want the hidden child's one", root.Key, sightControl, control)
	}
	for _, login := range []string{sightOutsider, sightRestricted} {
		if checks := checksOf(login); checks != 0 {
			t.Errorf("the coverage of %s as %s counts %d checks of r1, want none: the only check is of a hidden child", root.Key, login, checks)
		}
	}
}

// TestAKeyCheckTellsNoHiddenIssueFromAMissingOne: on SEEN's issue and project, a rank neighbour and
// an exclude_issue naming HIDDEN's issue answer sightOutsider exactly as the same key of an issue
// nobody holds, while sightControl, who sees HIDDEN, is told that issue is of another project.
func TestAKeyCheckTellsNoHiddenIssueFromAMissingOne(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	missingKey := sightHidden + "-1999999999"
	rank := func(neighbour, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+f.seen.issue, map[string]any{"rank": map[string]any{"after": neighbour}}, login)
	}
	exclude := func(key, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+sightSeen+"/related?"+url.Values{
			"title": {"Seen work"}, "exclude_issue": {key},
		}.Encode(), nil, login)
	}
	for name, ask := range map[string]func(key, login string) *httptest.ResponseRecorder{"rank neighbour": rank, "exclude_issue": exclude} {
		hidden, missing := ask(f.hidden.issue, sightOutsider), ask(missingKey, sightOutsider)
		normalized := strings.ReplaceAll(hidden.Body.String(), f.hidden.issue, "<key>")
		if hidden.Code != http.StatusBadRequest || hidden.Code != missing.Code || normalized != strings.ReplaceAll(missing.Body.String(), missingKey, "<key>") {
			t.Errorf("a %s naming HIDDEN's issue as %s: %d %s, and an issue nobody holds %d %s; want one 400",
				name, sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
		// Control: a viewer that sees HIDDEN is told the issue is of another project.
		if seen := ask(f.hidden.issue, sightControl); !strings.Contains(seen.Body.String(), "project") || strings.Contains(seen.Body.String(), "not found") ||
			strings.Contains(seen.Body.String(), "does not exist") {
			t.Errorf("a %s naming HIDDEN's issue as %s, who sees HIDDEN: %d %s, want the other project's refusal", name, sightControl, seen.Code, seen.Body.String())
		}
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

// TestRegisterRefusesARouteWithNoSightClass: register refuses the table with one route's class
// taken away, naming that route, and mounts the table as it stands.
func TestRegisterRefusesARouteWithNoSightClass(t *testing.T) {
	// Not parallel: it writes the package variable routeRegistry, the declarations every server of
	// the package reads at Register (plantedRefusal, withRouteRegistry).
	if refusal := registerRefusal(t); refusal != "" {
		t.Fatalf("register refused the table as it stands: %s", refusal)
	}
	refusal := plantedRefusal(t, routeChange{route: "GET /api/v1/whoami", change: func(route *routeDecl) { route.Sight = sightUnset }})
	if !strings.Contains(refusal, "GET /api/v1/whoami: no sight class") {
		t.Fatalf("register with GET /api/v1/whoami unclassed refused %q, want the route named", refusal)
	}
}

// TestEachSightRuleRefusesTheRowThatBreaksIt holds each rule of sightClassRefusals to the made-up
// row that breaks it, and to a row of the same shape that keeps it.
func TestEachSightRuleRefusesTheRowThatBreaksIt(t *testing.T) {
	t.Parallel()
	row := func(method, pattern string, auth routeAuth, scope writeScope, sight sightClass) apiRoute {
		return mountRow(routeRow{Method: method, Pattern: pattern, Auth: auth, Scope: scope, Sight: sight, Versions: onlyV2})[0]
	}
	for _, rule := range []struct {
		name          string
		breaks, keeps apiRoute
		says          string
	}{
		{"a row states a class", row(http.MethodGet, "/widgets", authAny, "", sightUnset),
			row(http.MethodGet, "/widgets", authAny, "", sightUntilPrivate), "no sight class"},
		{"a path row's path names a row", row(http.MethodGet, "/widgets/{id}", authAny, "", sightPath),
			row(http.MethodGet, "/issues/{key}/widgets", authAny, "", sightPath), "names no row"},
		{"a public row reads no project's row", row(http.MethodGet, "/widgets", authPublic, "", sightOwn),
			row(http.MethodGet, "/widgets", authPublic, "", sightDeployment), "a public route"},
		{"a project's write holds its row", row(http.MethodPost, "/issues/{key}/widgets", authAny, scopeProject, sightFiltered),
			row(http.MethodPost, "/issues/{key}/widgets", authAny, scopeProject, sightPath), "a project's write"},
		{"an own row reads no project's row", row(http.MethodGet, "/comments/{id}/widgets", authAny, "", sightOwn),
			row(http.MethodGet, "/me/widgets", authAny, "", sightOwn), "its path names a project's row"},
		{"an open-only row names no row", row(http.MethodPost, "/agents/{session_id}/artifacts", authAny, scopeSession, sightOpenOnly),
			row(http.MethodPost, "/agents/{session_id}/artifacts", authAny, scopeSession, sightPath), "which sightOpenOnly serves"},
		{"a filtered row names no row", row(http.MethodGet, "/comments/{id}/widgets", authAny, "", sightFiltered),
			row(http.MethodGet, "/comments/{id}/widgets", authAny, "", sightPath), "which sightFiltered serves"},
	} {
		if refused := sightClassRefusals([]apiRoute{rule.breaks}); len(refused) != 1 || !strings.Contains(refused[0], rule.says) {
			t.Errorf("%s: the row that breaks it was refused %q, want one refusal saying %q", rule.name, refused, rule.says)
		}
		if refused := sightClassRefusals([]apiRoute{rule.keeps}); len(refused) != 0 {
			t.Errorf("%s: the row that keeps it was refused %q", rule.name, refused)
		}
	}
}

// TestACascadeOfASeenIssueLeavesItsHiddenChildAlone: a dry run that moves SEEN's issue and its
// children names HIDDEN's child to sightControl, who sees HIDDEN, and not to sightOutsider; and
// sightOutsider's cascade itself leaves that child as it was.
func TestACascadeOfASeenIssueLeavesItsHiddenChildAlone(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	handler, path := fixture.rig.handler, "/api/v1/issues/"+fixture.seen.issue+"/status-change"
	status := func() string { return fixture.lookup(`select status from issues where key = $1`, fixture.hiddenChild) }
	dryRun := map[string]any{"status": "todo", "include_children": true, "dry_run": true}
	if seen := dispatchRequest(t, handler, http.MethodPost, path, dryRun, sightControl); !strings.Contains(seen.Body.String(), fixture.hiddenChild) {
		t.Fatalf("POST %s as %s, who sees HIDDEN: %d %s, want a plan naming %s", path, sightControl, seen.Code, seen.Body.String(), fixture.hiddenChild)
	}
	before := status()
	for _, body := range []map[string]any{dryRun, {"status": "todo", "include_children": true}} {
		answered := dispatchRequest(t, handler, http.MethodPost, path, body, sightOutsider)
		if strings.Contains(answered.Body.String(), sightHidden) {
			t.Errorf("POST %s %v as %s: %d %s names HIDDEN", path, body, sightOutsider, answered.Code, answered.Body.String())
		}
	}
	if after := status(); after != before {
		t.Fatalf("%s's cascade moved %s from %s to %s", sightOutsider, fixture.hiddenChild, before, after)
	}
}

// TestAResultOfASeenIssueResolvesNoHiddenAncestorsCheck: a result recorded on a SEEN issue whose
// parent is HIDDEN's issue, naming the check k1 of HIDDEN's Verification document, is refused to a
// credential that does not see HIDDEN and records nothing on HIDDEN's issue.
func TestAResultOfASeenIssueResolvesNoHiddenAncestorsCheck(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	handler := fixture.rig.handler
	child := createdIssue(t, "file SEEN's child of HIDDEN's issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Under a hidden parent", "parent": fixture.hidden.issue}, "alice")).Key
	results := func() string {
		return fixture.lookup(`select count(*)::text from check_results where issue_key = $1 or check_issue_key = $1`, fixture.hidden.issue)
	}
	before := results()
	recorded := recordResult(t, handler, child, resultBody("k1", "pass", headCommit, nil))
	if recorded.Code == http.StatusCreated || strings.Contains(recorded.Body.String(), sightHidden) {
		t.Errorf("a result on %s naming HIDDEN's check k1: %d %s, want the refusal of a check no row holds", child, recorded.Code, recorded.Body.String())
	}
	if after := results(); after != before {
		t.Fatalf("HIDDEN's issue holds %s results, %s before", after, before)
	}
}

// TestAHiddenRowAnswersTheCodeOfAMissingOne holds the code the gate answers for a row a sightPath
// route's path names and the caller does not see or nobody holds (sightNotFound) to the code the
// route tour records the route answering for one nobody holds, wherever the tour names that row's
// value missing, so a viewer that sees every row and one that does not meet one code for it.
func TestAHiddenRowAnswersTheCodeOfAMissingOne(t *testing.T) {
	t.Parallel()
	mounted := map[string]apiRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		mounted[route.Method+" "+route.Pattern] = route
	}
	compared := 0
	for _, step := range tourSteps() {
		route, held := mounted[step.route()]
		if !held || route.Sight != sightPath {
			continue
		}
		for _, missing := range step.Missing {
			if missing.Param != sightStatements[route.ProjectOf].value {
				continue
			}
			compared++
			if code, _ := sightNotFound(route); code != missing.Code {
				t.Errorf("%s: the gate answers a hidden {%s} %s, and the route a missing one %s", step.route(), missing.Param, code, missing.Code)
			}
		}
	}
	if compared == 0 {
		t.Fatal("no tour step names a path's row missing, so nothing was compared")
	}
	t.Logf("compared %d missing rows", compared)
}

// TestTheListAnswerKeyNamesTheViewersSight: a kept list answer's key names no sight for a viewer
// that sees every row, one hash for two viewers every clause binds alike, another for a viewer that
// differs from them in anything a clause or the writer pass reads (the projects it sees, whether it
// is open, its person, its session), and keys a request that carries no viewer apart from all of
// them.
func TestTheListAnswerKeyNamesTheViewersSight(t *testing.T) {
	t.Parallel()
	with := func(viewer model.Viewer) context.Context {
		return context.WithValue(context.Background(), viewerKey{}, viewer)
	}
	one := listAnswerSight(with(model.Viewer{Person: "ann", Open: true, AnyPrivate: true, Sees: []string{"A", "B"}}))
	same := listAnswerSight(with(model.Viewer{Person: "ann", Open: true, AnyPrivate: true, Sees: []string{"A", "B"}}))
	if open := listAnswerSight(with(model.Viewer{Open: true, Sees: []string{"A"}})); open != "" || one == "" || one != same {
		t.Fatalf("sights: an open viewer of no private project %q, ann %q and again %q", open, one, same)
	}
	for name, other := range map[string]model.Viewer{
		"sees A alone":  {Person: "ann", Open: true, AnyPrivate: true, Sees: []string{"A"}},
		"is restricted": {Person: "ann", Restricted: true, AnyPrivate: true, Sees: []string{"A", "B"}},
		"is bob":        {Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"A", "B"}},
		"is a session":  {Person: "ann", Session: "s1", Open: true, AnyPrivate: true, Sees: []string{"A", "B"}},
	} {
		if sight := listAnswerSight(with(other)); sight == "" || sight == one {
			t.Errorf("a viewer that %s keys %q, want a sight of its own beside ann's %q", name, sight, one)
		}
	}
	if none := listAnswerSight(context.Background()); none == "" || none == one {
		t.Fatalf("a request with no viewer keys %q, want a sight apart from ann's %q", none, one)
	}
}
