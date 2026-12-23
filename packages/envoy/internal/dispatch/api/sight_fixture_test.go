package api

// sight_fixture_test.go holds the fixture every sight test reads (sightFixture): SEEN, HIDDEN and
// the people who see each, the values a route's path is filled with at either project's rows, and
// the probe a walk sends.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	// Exercise visibility after the Force start scope check, without changing each caller's
	// project access. A missing scope would refuse every issue before the visibility check.
	for _, login := range []string{sightControl, sightOutsider, sightRestricted} {
		if _, err := rig.database.SeedForceStartOwner(t.Context(), login); err != nil {
			t.Fatal(err)
		}
	}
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
