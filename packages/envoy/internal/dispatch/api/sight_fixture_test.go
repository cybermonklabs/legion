package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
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

const sightMuteStatusPattern = "/me/inbox/dismissed/{kind}/{id}"

type sightFixture struct {
	rig                       *brokerTokenRig
	seen, hidden, empty       projectFixture
	hiddenChild, seenWaiting  string
	hiddenSession, hiddenFile string
	hiddenHandoff             string
	walkValues, seenValues    map[string]string
	walkMarkers               []string
	walkReadAs                map[string]tourCaller
	runReport                 sightRunReport
	hiddenNoLonger            func(t *testing.T)
}

type sightRunReport struct {
	worker, outsider tourCaller
	receipt          report.Receipt
	launch           sightLaunch
}

// sightLaunch is a confirmed launch whose attempt holds no report. A launch whose attempt holds a
// report is no longer current (authorizeTaskLaunch), so the launch row reads this one.
type sightLaunch struct {
	run    string
	worker tourCaller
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
	case "kind":
		if strings.HasSuffix(route.Pattern, sightMuteStatusPattern) {
			return myReplyKindReply
		}
	case "id":
		kind := ""
		if route.IDs != nil {
			kind = route.IDs.Kind
		}
		switch {
		case strings.HasSuffix(route.Pattern, sightMuteStatusPattern):
			return of.comment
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
	for _, name := range PatternWildcards(route.Pattern) {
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
