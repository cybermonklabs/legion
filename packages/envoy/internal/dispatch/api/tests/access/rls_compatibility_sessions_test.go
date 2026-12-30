//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type compatibilitySessionExpected struct {
	check      bool
	status     int
	refused    bool
	code       string
	eventType  string
	maxEventID int64
	actorID    string
	storedSQL  string
	storedKey  string
}

type compatibilitySessionAdmit struct {
	admitSQL  string
	pathParam string
	idOnly    bool
	eventType string
	storedSQL string
}

var compatibilitySessionAdmits = map[string]compatibilitySessionAdmit{
	"DELETE /issues/{key}/claim": {
		admitSQL:  `update issues set claimed_by = $2::jsonb where key = $1 and claimed_by is not null`,
		pathParam: "key",
		eventType: "issue.released",
		storedSQL: `select claimed_by is null from issues where key = $1`,
	},
	"PATCH /asks/{id}": {
		admitSQL:  `update asks set author = $2::jsonb where id = $1`,
		pathParam: "id",
		eventType: "ask.edited",
		storedSQL: `select edited_at is not null from asks where id = $1`,
	},
	"DELETE /comments/{id}": {
		admitSQL:  `update comments set author = $2::jsonb where id = $1`,
		pathParam: "id",
		eventType: "comment.deleted",
		storedSQL: `select deleted_at is not null from comments where id = $1`,
	},
	"PATCH /comments/{id}": {
		admitSQL:  `update comments set author = $2::jsonb where id = $1`,
		pathParam: "id",
		eventType: "comment.edited",
		storedSQL: `select edited_at is not null and deleted_at is null from comments where id = $1`,
	},
	"PUT /comments/{id}/body": {
		admitSQL:  `update comments set author = $2::jsonb where id = $1`,
		pathParam: "id",
		eventType: "comment.edited",
		storedSQL: `select edited_at is not null and deleted_at is null from comments where id = $1`,
	},
	"DELETE /messages/{id}": {
		admitSQL:  `update messages set author = $2::jsonb where id = $1`,
		pathParam: "id",
		eventType: "message.deleted",
		storedSQL: `select deleted_at is not null from messages where id = $1`,
	},
	"PATCH /messages/{id}": {
		admitSQL:  `update messages set author = $2::jsonb where id = $1`,
		pathParam: "id",
		eventType: "message.edited",
		storedSQL: `select edited_at is not null and deleted_at is null from messages where id = $1`,
	},
	"POST /results/{id}/retract": {
		admitSQL:  `update check_results set session = $2 where id = $1`,
		pathParam: "id",
		idOnly:    true,
		eventType: "result.retracted",
		storedSQL: `select exists(select 1 from check_result_retractions where result_id = $1)`,
	},
	"PUT /results/{id}/state": {
		admitSQL:  `update check_results set session = $2 where id = $1`,
		pathParam: "id",
		idOnly:    true,
		eventType: "result.retracted",
		storedSQL: `select exists(select 1 from check_result_retractions where result_id = $1)`,
	},
}

func compatibilityProvenSessionCaller(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, sent testserver.TourRequest) testserver.TourCaller {
	t.Helper()
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	var project, session string
	switch route.Method + " " + path {
	case "POST /issues/{key}/close":
		return testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(sent.Path["key"]), nil).As
	case "PUT /results/{id}/supersession":
		if err := tour.Database.Pool.QueryRow(t.Context(), `select i.project_key from check_results r join issues i on i.key = r.issue_key where r.id = $1`, sent.Path["id"]).Scan(&project); err != nil {
			t.Fatalf("read the supersession review's project: %v", err)
		}
		session = "session-" + uuid.NewString()
	case "DELETE /issues/{key}/subscribers/{session_id}":
		project, session = core.LegionProjectOfForTest(sent.Path["key"]), sent.Path["session_id"]
	case "DELETE /artifacts/{id}/subscribers/{session_id}":
		if err := tour.Database.Pool.QueryRow(t.Context(), `select project_key from artifacts where id = $1`, sent.Path["id"]).Scan(&project); err != nil {
			t.Fatalf("read the subscription's project: %v", err)
		}
		session = sent.Path["session_id"]
	default:
		return testserver.TourBearer("agent-token")
	}
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects, answer.Session = []string{project}, session
	tour.BrokerSays(session, answer)
	return testserver.TourCaller{Token: session, Broker: caller}
}

func (world *compatibilityWorld) maxEventID(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := world.tour.Database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("read the latest event id: %v", err)
	}
	return id
}

func (world *compatibilityWorld) prepareSessionDrive(
	t *testing.T, drive compatibilityDrive, sent *testserver.TourRequest, original testserver.TourCaller, caller string,
) compatibilitySessionExpected {
	t.Helper()
	if caller != "as-the-drive" {
		return compatibilitySessionExpected{}
	}
	if original.Login == "" && original.Token != "" {
		return compatibilitySessionExpected{check: true, status: drive.status}
	}
	path := strings.TrimPrefix(strings.TrimPrefix(drive.route.Pattern, "/api/v1"), "/api/v2")
	if api.CallerRuleAuthForTest(drive.route.Caller) == "browser" || api.CallerRuleAuthForTest(drive.route.Caller) == "sign-in" || len(api.CallerRuleScopesForTest(drive.route.Caller)) > 0 || strings.HasPrefix(path, "/me/") && path != "/me/capability-checks" {
		return compatibilitySessionExpected{check: true, status: http.StatusForbidden}
	}
	if _, upload := sent.Body.(apitest.TourUpload); upload {
		return compatibilitySessionExpected{check: true, status: drive.status}
	}
	body := compatibilityBody(t, sent.Body)
	for _, rule := range drive.route.Authorities {
		if rule.Where.In != core.PartBodyForTest {
			continue
		}
		value, present := body[rule.Where.Name]
		if rule.Absent && !present || !rule.Absent && present && (rule.Value == "" || value == rule.Value) {
			return compatibilitySessionExpected{check: true, status: http.StatusForbidden}
		}
	}
	key := drive.route.Method + " " + path
	switch key {
	case "PUT /going-requests/{id}/cancellation":
		return compatibilitySessionExpected{check: true, status: http.StatusNotFound}
	case "POST /going-requests", "POST /issues/{key}/nodes/{id}/settle",
		"POST /search-records/{id}/opened-hits", "PUT /projects/{key}/controller":
		return compatibilitySessionExpected{check: true, status: http.StatusForbidden}
	}
	if key == "POST /artifacts/{id}/edits" && strings.HasSuffix(drive.name, ": an answered question block taken out") {
		return compatibilitySessionExpected{check: true, status: http.StatusConflict, code: apicode.AnsweredAskKept.Name()}
	}
	actor, _ := body["actor"].(map[string]any)
	actorID, _ := actor["id"].(string)
	if key == "POST /projects" {
		if actor["kind"] != "session" || actorID == "" {
			t.Fatalf("the session project create names no session actor: %v", body)
		}
		body["default_assignee"] = "alice"
		sent.Body = body
		projectKey, _ := body["key"].(string)
		return compatibilitySessionExpected{
			check:      true,
			status:     drive.status,
			eventType:  "project.created",
			maxEventID: world.maxEventID(t),
			actorID:    actorID,
			storedSQL:  `select default_assignee = 'alice' from projects where key = $1`,
			storedKey:  projectKey,
		}
	}
	if key == "POST /issues/{key}/claim" || key == "PUT /issues/{key}/claim" {
		if actor["kind"] != "session" || actorID == "" {
			t.Fatalf("the session claim names no session actor: %v", body)
		}
		return compatibilitySessionExpected{
			check:      true,
			status:     drive.status,
			eventType:  "issue.claimed",
			maxEventID: world.maxEventID(t),
			actorID:    actorID,
			storedSQL:  `select claimed_by->>'kind' = 'session' from issues where key = $1`,
			storedKey:  sent.Path["key"],
		}
	}
	admit, ok := compatibilitySessionAdmits[key]
	if !ok {
		return compatibilitySessionExpected{check: true, status: drive.status}
	}
	if actor["kind"] != "session" || actorID == "" {
		t.Fatalf("the admitted session drive %s names no session actor: %v", key, body)
	}
	target := sent.Path[admit.pathParam]
	var arg any = actorID
	if !admit.idOnly {
		encoded, err := json.Marshal(actor)
		if err != nil {
			t.Fatalf("encode the session fixture actor: %v", err)
		}
		arg = string(encoded)
	}
	tag, err := world.tour.Database.Pool.Exec(t.Context(), admit.admitSQL, target, arg)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("align %s fixture %s for session %s: %d rows, %v", key, target, actorID, tag.RowsAffected(), err)
	}
	return compatibilitySessionExpected{
		check:      true,
		status:     drive.status,
		refused:    drive.status >= http.StatusBadRequest,
		eventType:  admit.eventType,
		maxEventID: world.maxEventID(t),
		actorID:    actorID,
		storedSQL:  admit.storedSQL,
		storedKey:  target,
	}
}

func (world *compatibilityWorld) requireSessionOutcome(
	t *testing.T, drive compatibilityDrive, expected compatibilitySessionExpected, answer *httptest.ResponseRecorder,
) {
	t.Helper()
	if !expected.check {
		return
	}
	if answer.Code != expected.status {
		t.Fatalf("the session drive %s answers %d %s, want its contract's %d", drive.name, answer.Code, apitest.CutBody(answer.Body.String()), expected.status)
	}
	if expected.code != "" && apitest.GateRefusalOf(answer).Code != expected.code {
		t.Fatalf("the session drive %s answers %s, want its contract's %s", drive.name, apitest.CutBody(answer.Body.String()), expected.code)
	}
	if expected.eventType != "" {
		want := 1
		if expected.refused {
			want = 0
		}
		var matched int
		if err := world.tour.Database.Pool.QueryRow(t.Context(), `
			select count(*) from events
			where id > $1 and type = $2 and actor->>'kind' = 'session' and actor->>'id' = $3`,
			expected.maxEventID, expected.eventType, expected.actorID).Scan(&matched); err != nil || matched != want {
			t.Fatalf("the session drive %s recorded %d %s events by session %s (%v), want %d",
				drive.name, matched, expected.eventType, expected.actorID, err, want)
		}
	}
	if expected.storedSQL != "" {
		var ok bool
		if err := world.tour.Database.Pool.QueryRow(t.Context(), expected.storedSQL, expected.storedKey).Scan(&ok); err != nil || ok == expected.refused {
			t.Fatalf("the session drive %s left its state for %s at %t (%v), want %t",
				drive.name, expected.storedKey, ok, err, !expected.refused)
		}
	}
}
