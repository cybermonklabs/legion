//go:build testhooks

package github_test

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
)

const collaboratorsParityGoldenPath = "../../testdata/collaborators_parity.json"

const (
	collaboratorsParityV1Route = "GET /api/v1/issues/{key}/collaborators"
	collaboratorsParityV2Route = "GET /api/v2/issues/{key}/collaborators"
)

const collaboratorsParityKey = "TEST-1"

type collaboratorsParityGolden struct {
	BaseCommit string                       `json:"base_commit"`
	RecordedBy string                       `json:"recorded_by"`
	Cases      map[string]map[string]string `json:"cases"`
}

type collaboratorsParityPublication struct {
	at      time.Time
	holders []issues.IssueRoleHolderForTest
}

type collaboratorsParityEvent struct {
	at        time.Time
	eventType string
	actor     model.Actor
}

type collaboratorsParityCase struct {
	name         string
	listener     *testserver.CollaboratorsListener
	publications []collaboratorsParityPublication
	events       []collaboratorsParityEvent
}

func collaboratorsParityAt(hour, minute int) time.Time {
	return time.Date(2026, time.October, 26, hour, minute, 0, 0, time.UTC)
}

func collaboratorsParityPerson(login string) model.Actor {
	return model.Actor{Kind: "user", ID: login}
}

func collaboratorsParitySession(id, title string) model.Actor {
	actor := model.Actor{Kind: "session", ID: id}
	if title != "" {
		actor.Origin = &model.ActorOrigin{SessionTitle: title}
	}
	return actor
}

func collaboratorsParityTesterCase(name string, listener *testserver.CollaboratorsListener) collaboratorsParityCase {
	return collaboratorsParityCase{
		name:     name,
		listener: listener,
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(1, 0), "comment.created", collaboratorsParityPerson("bob")},
			{collaboratorsParityAt(1, 10), "comment.created", collaboratorsParitySession("ses-tester", "Legion tester")},
		},
	}
}

var collaboratorsParityCases = []collaboratorsParityCase{
	{
		name:     "every source",
		listener: &testserver.CollaboratorsListener{},
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}}},
			{collaboratorsParityAt(1, 0), []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}, {Role: "reviewer", Session: "ses-old-reviewer"}}},
			{collaboratorsParityAt(2, 0), []issues.IssueRoleHolderForTest{{Role: "reviewer", Session: "ses-new-reviewer"}, {Role: "tester", Session: "ses-tester"}}},
			{collaboratorsParityAt(2, 30), []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}, {Role: "reviewer", Session: "ses-new-reviewer"}}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(3, 0), "issue.claimed", collaboratorsParitySession("ses-claimer", "Implementer worker")},
			{collaboratorsParityAt(3, 10), "comment.created", collaboratorsParityPerson("bob")},
			{collaboratorsParityAt(3, 20), "message.created", collaboratorsParityPerson("carol")},
			{collaboratorsParityAt(3, 30), "message.created", collaboratorsParitySession("ses-tester", "stamped tester title")},
			{collaboratorsParityAt(3, 40), "message.created", collaboratorsParitySession(core.LegionDaemonSessionOfForTest(collaboratorsParityKey), "")},
			{collaboratorsParityAt(3, 50), "ask.opened", collaboratorsParitySession("ses-asker", "")},
			{collaboratorsParityAt(4, 0), "ask.answered", collaboratorsParityPerson("alice")},
			{collaboratorsParityAt(4, 10), "artifact.version", collaboratorsParitySession("ses-editor", "")},
		},
	},
	collaboratorsParityTesterCase("listener errors", &testserver.CollaboratorsListener{Kind: apitest.ListenerFailing}),
	collaboratorsParityTesterCase("listener times out", &testserver.CollaboratorsListener{Kind: apitest.ListenerHolding}),
	collaboratorsParityTesterCase("no listener configured", nil),
	{
		name:     "planner and implementer",
		listener: &testserver.CollaboratorsListener{},
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issues.IssueRoleHolderForTest{{Role: "planner", Session: "ses-planner"}}},
			{collaboratorsParityAt(1, 0), []issues.IssueRoleHolderForTest{{Role: "planner", Session: "ses-planner"}, {Role: "implementer", Session: "ses-implementer"}}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(1, 10), "ask.opened", collaboratorsParitySession("ses-planner", "Legion planner")},
			{collaboratorsParityAt(1, 20), "comment.created", collaboratorsParityPerson("bob")},
			{collaboratorsParityAt(1, 30), "message.created", collaboratorsParitySession("ses-implementer", "Legion implementer")},
		},
	},
	{
		name:     "roles the plan defines",
		listener: &testserver.CollaboratorsListener{},
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issues.IssueRoleHolderForTest{{Role: "code-checker", Session: "ses-code-checker"}}},
			{collaboratorsParityAt(1, 0), []issues.IssueRoleHolderForTest{{Role: "code-checker", Session: "ses-code-checker"}, {Role: "architect", Session: "ses-architect"}}},
			{collaboratorsParityAt(1, 30), []issues.IssueRoleHolderForTest{
				{Role: "code-checker", Session: "ses-code-checker"}, {Role: "architect", Session: "ses-architect"}, {Role: "checker", Session: "ses-checker"},
			}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(2, 0), "message.created", collaboratorsParitySession("ses-code-checker", "Legion code-checker")},
			{collaboratorsParityAt(2, 10), "comment.created", collaboratorsParityPerson("bob")},
			{collaboratorsParityAt(2, 20), "comment.created", collaboratorsParitySession("ses-visitor", "A visitor")},
		},
	},
	{
		name:     "a role held, released, then held by another",
		listener: &testserver.CollaboratorsListener{},
		publications: []collaboratorsParityPublication{
			{collaboratorsParityAt(0, 30), []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-architect"}, {Role: "reviewer", Session: "ses-first-reviewer"}}},
			{collaboratorsParityAt(1, 0), []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-architect"}}},
			{collaboratorsParityAt(2, 0), []issues.IssueRoleHolderForTest{{Role: "architect", Session: "ses-architect"}, {Role: "reviewer", Session: "ses-second-reviewer"}}},
		},
		events: []collaboratorsParityEvent{
			{collaboratorsParityAt(0, 45), "comment.created", collaboratorsParitySession("ses-first-reviewer", "First reviewer")},
			{collaboratorsParityAt(2, 30), "comment.created", collaboratorsParitySession("ses-second-reviewer", "Second reviewer")},
			{collaboratorsParityAt(2, 40), "comment.created", collaboratorsParityPerson("bob")},
		},
	},
}

func seedCollaboratorsParityCase(t *testing.T, c collaboratorsParityCase, options testserver.TestServerOptions) (http.Handler, string) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, options)
	key := apitest.CreateInteractionIssue(t, handler, "TEST", "Collaborators parity", "The quick brown fox").Key
	if key != collaboratorsParityKey {
		t.Fatalf("the case's issue is %s, want %s: the golden's bodies and the base's registry entries name that key", key, collaboratorsParityKey)
	}

	type write struct {
		at        time.Time
		eventType string
		actor     model.Actor
		payload   any
	}
	writes := make([]write, 0, len(c.publications)+len(c.events))
	daemon := model.Actor{Kind: "session", ID: core.LegionDaemonSessionOfForTest(key)}
	stored := []model.IssueRoleHolderRecord{}
	for _, publication := range c.publications {
		next := make([]model.IssueRoleHolderRecord, 0, len(publication.holders))
		for _, holder := range publication.holders {
			recordedAt := publication.at
			if kept := slices.IndexFunc(stored, func(pair model.IssueRoleHolderRecord) bool {
				return pair.Role == holder.Role && pair.Session == holder.Session
			}); kept >= 0 {
				recordedAt = stored[kept].RecordedAt
			}
			next = append(next, model.IssueRoleHolderRecord{Role: holder.Role, Session: holder.Session, RecordedAt: recordedAt})
		}
		slices.SortFunc(next, func(left, right model.IssueRoleHolderRecord) int {
			return legionclaim.CompareRoles(left.Role, right.Role)
		})
		if !issues.SameRoleHoldersForTest(stored, next) {
			writes = append(writes, write{publication.at, "issue.role_holders_changed", daemon,
				model.IssueRoleHoldersChangedEventPayload{Key: key, Holders: next, PreviousHolders: stored}})
		}
		stored = next
	}
	for _, event := range c.events {
		writes = append(writes, write{event.at, event.eventType, event.actor, struct{}{}})
	}
	slices.SortStableFunc(writes, func(left, right write) int { return left.at.Compare(right.at) })
	for _, written := range writes {
		apitest.InsertEventAt(t, database, key, written.eventType, written.actor, written.payload, written.at)
	}

	ctx := context.Background()
	for _, pair := range stored {
		if _, err := database.Pool.Exec(ctx, `
			insert into issue_role_holders (issue_key, role, session, recorded_at) values ($1, $2, $3, $4)
		`, key, pair.Role, pair.Session, pair.RecordedAt); err != nil {
			t.Fatalf("store %s's %s %s: %v", key, pair.Role, pair.Session, err)
		}
	}
	return handler, key
}

func readCollaboratorsParityBodies(t *testing.T, handler http.Handler, key string) map[string]string {
	t.Helper()
	bodies := readGoldenBodies(t, handler, map[string]string{
		collaboratorsParityV1Route: "/api/v1/issues/" + key + "/collaborators",
	})
	target := "/api/v2/issues/" + key + "/collaborators?limit=" + strconv.Itoa(core.MaxListLimitForTest)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, collaboratorsParityV2Route), response)
	if page := apitest.DecodeBody[issues.IssueCollaboratorsV2ForTest](t, response); len(page.Items) != page.Total {
		t.Fatalf("%s answered %d of %d rows in one page, want the whole list", collaboratorsParityV2Route, len(page.Items), page.Total)
	}
	bodies[collaboratorsParityV2Route] = response.Body.String()
	return bodies
}
