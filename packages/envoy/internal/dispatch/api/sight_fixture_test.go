package api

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

const (
	sightSeen       = "SEEN"
	sightHidden     = "HIDDEN"
	sightControl    = "control@example.com"
	sightOutsider   = "outsider@example.com"
	sightRestricted = "restricted@example.com"
)

type sightFixture struct {
	rig                       *brokerTokenRig
	seen, hidden, empty       projectFixture
	hiddenChild, seenWaiting  string
	hiddenSession, hiddenFile string
	seenSession, seenReading  string
	hiddenHandoff             string
	walkValues, seenValues    map[string]string
	walkMarkers               []string
	hiddenTexts               []string
	// alsoRead is one more id for each of these patterns.
	alsoRead       map[string]string
	hiddenNoLonger func(t *testing.T)
}

const sightHiddenSession = "session-of-HIDDEN-0001"

func newSightFixture(t *testing.T) *sightFixture {
	t.Helper()
	return sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), nil)
}

func sightFixtureOn(t *testing.T, rig *brokerTokenRig, seed func(*sightFixture)) *sightFixture {
	t.Helper()
	fixture := &sightFixture{rig: rig, hiddenSession: sightHiddenSession, walkValues: map[string]string{}, seenValues: map[string]string{}}
	fixture.seen = seedProject(t, rig, sightSeen, "Seen")
	fixture.hidden = seedCheckResult(t, rig, seedProject(t, rig, sightHidden, "Hidden"))
	fixture.hiddenChild = createdIssue(t, "file HIDDEN's child of SEEN's issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightHidden, "title": "A HIDDEN child", "parent": fixture.seen.issue, "force": true})).Key
	fixture.seenWaiting = createdIssue(t, "file SEEN's issue blocked by HIDDEN's", rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "Waiting on another", "blocked_by": []string{fixture.hidden.issue}, "force": true})).Key
	seedExec(t, rig.database, "place the session in HIDDEN", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		values ($1, $2, true, array[$2::text])`, sightHiddenSession, sightHidden)
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'hidden-png', 'HIDDEN.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, sightHiddenSession).Scan(&fixture.hiddenFile); err != nil {
		t.Fatalf("store HIDDEN's session's file: %v", err)
	}
	seedExec(t, rig.database, "store the version of HIDDEN's session's file", `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select $1::uuid, 1, png, 'image/png', length(png), encode(sha256(png), 'hex'), jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $2::text))
		from (values ('\x89504e470d0a1a0a'::bytea)) file (png)`, fixture.hiddenFile, sightHiddenSession)
	for _, place := range []struct {
		project string
		values  map[string]string
	}{
		{sightHidden, fixture.walkValues},
		{sightSeen, fixture.seenValues},
	} {
		var broadcast string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			insert into broadcasts (author, body, delivery)
			values (jsonb_build_object('kind', 'user', 'id', 'alice', 'project', $1::text), $1::text || ' broadcast source words.', 'btw')
			returning id::text`, place.project).Scan(&broadcast); err != nil {
			t.Fatalf("store %s's broadcast: %v", place.project, err)
		}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			place.values["GET "+version+"/broadcasts/{id} {id}"] = broadcast
		}
		if place.project == sightHidden {
			fixture.walkMarkers = append(fixture.walkMarkers, broadcast)
		}
	}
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
	seedSightMetadata(t, fixture)
	fixture.hiddenNoLonger = func(t *testing.T) {
		t.Helper()
		accessWrite(t, rig.database, "make HIDDEN public", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, sightHidden, model.ProjectPublic, by)
			return err
		})
	}
	return fixture
}

func (f *sightFixture) value(route apiRoute, wildcard string, of projectFixture) string {
	if set, held := f.valuesAt(of)[route.Method+" "+route.Pattern+" {"+wildcard+"}"]; held {
		return set
	}
	switch wildcard {
	case "session_id":
		if of.key == sightHidden {
			return f.hiddenSession
		}
		if of.key == sightSeen && f.seenSession != "" {
			return f.seenSession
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
		case route.ProjectOf == projectPathHandoff:
			return f.lookup(`select id::text from handoffs where issue_key = $1 order by created_at limit 1`, of.issue)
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

const sightHandoffPhase = "plan"

func (f *sightFixture) lookup(query, arg string) string {
	var value string
	if err := f.rig.database.Pool.QueryRow(context.Background(), query, arg).Scan(&value); err != nil {
		return "x"
	}
	return value
}

func sightSpecOnly(pattern string) bool {
	return strings.HasSuffix(pattern, "/spec-form") || strings.HasSuffix(pattern, "/reviews")
}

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

func sightPrefix(id string) string {
	if len(id) < 8 {
		return id
	}
	return id[:8]
}

func sightRequest(route apiRoute, path, login string) *http.Request {
	request := httptest.NewRequest(route.Method, path, strings.NewReader(routeProbeBody(route)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	return request
}
