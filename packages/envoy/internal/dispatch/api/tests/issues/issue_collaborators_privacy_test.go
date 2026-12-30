//go:build testhooks

package issues_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func seedStoredTitle(t *testing.T, rig *shownRosterRig, session, project, title string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "the title of "+session, `insert into session_titles (session_id, title, titled_at, writer_actor)
		values ($1, $2, now(), jsonb_build_object('kind', 'user', 'id', $3::text, 'project', $4::text))`, session, title, apitest.BrokerTestPerson, project)
}

func (rig *shownRosterRig) post(t *testing.T, issue, session, project string) {
	t.Helper()
	actor, err := json.Marshal(map[string]string{"kind": "session", "id": session, "project": project})
	if err != nil {
		t.Fatalf("encode the writer: %v", err)
	}
	insertIssueEvent(t, rig.Database, issue, "comment.created", string(actor), time.Now())
}

func TestAnIssuesCollaboratorsLeaveOutAHiddenAgent(t *testing.T) {
	t.Parallel()
	const hiddenTitle, visibleTitle = "Title of the private agent", "Title of the public agent"
	rig := newShownRosterRig(t)
	seedStoredTitle(t, rig, hiddenHolder, apitest.PrivateTestProject, hiddenTitle)
	seedStoredTitle(t, rig, visibleHolder, apitest.BrokerTestProject, visibleTitle)
	changes := []struct {
		name, first, second string
		issue               string
		visibleSince        time.Time
	}{
		{name: "a hidden architect gave way to a visible one", first: hiddenHolder, second: visibleHolder},
		{name: "a visible architect gave way to a hidden one", first: visibleHolder, second: hiddenHolder},
	}
	path := func(version, issue string) string { return "/api/" + version + "/issues/" + issue + "/collaborators" }
	public := map[string]string{}
	for index := range changes {
		change := &changes[index]
		change.issue = rig.Issue(t, apitest.BrokerTestProject, change.name, nil)
		rig.post(t, change.issue, hiddenHolder, apitest.PrivateTestProject)
		rig.post(t, change.issue, visibleHolder, apitest.BrokerTestProject)
		for _, session := range []string{change.first, change.second} {
			since := roleRecordedAt(t, testserver.PublishRoleHolders(t, rig.Handler, change.issue,
				[]api.IssueRoleHolderForTest{{Role: "architect", Session: session}}), "architect")
			if session == visibleHolder {
				change.visibleSince = since
			}
			apitest.AwaitDatabasePast(t, rig.Database, since)
		}
		for _, version := range []string{"v1", "v2"} {
			read := path(version, change.issue)
			public[read] = rig.read(t, read, apitest.BrokerTestPerson)
			for _, shown := range []string{hiddenHolder, hiddenTitle, visibleHolder, visibleTitle} {
				if !strings.Contains(public[read], shown) {
					t.Errorf("while everything is public, %s leaves out %q: %s", read, shown, public[read])
				}
			}
			if body := rig.read(t, read, fullOutsider); body != public[read] {
				t.Errorf("while everything is public, two full members read %s apart: %s / %s", read, public[read], body)
			}
		}
	}
	rig.MakePrivate(t)

	for _, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			for _, version := range []string{"v1", "v2"} {
				read := path(version, change.issue)
				if body := rig.read(t, read, apitest.BrokerTestPerson); body != public[read] {
					t.Errorf("the private project's member reads %s as %s, want the public answer %s", read, body, public[read])
				}
			}
			for _, login := range []string{fullOutsider, limitedOutsider} {
				first, second := rig.read(t, path("v1", change.issue), login), rig.read(t, path("v2", change.issue), login)
				for _, body := range []string{first, second} {
					if strings.Contains(body, hiddenHolder) || strings.Contains(body, hiddenTitle) {
						t.Errorf("the collaborators name the hidden agent to %s: %s", login, body)
					}
				}
				var answer collaboratorsAnswer
				if err := json.Unmarshal([]byte(first), &answer); err != nil {
					t.Fatalf("decode %s: %v", first, err)
				}
				if got := answer.sessionIDs(); !slices.Equal(got, []string{visibleHolder}) {
					t.Fatalf("%s reads the agents %q, want the visible one alone", login, got)
				}
				agent := answer.Agents[0]
				if agent.Title == nil || *agent.Title != visibleTitle || !slices.Equal(agent.Reasons, []string{"posted"}) {
					t.Errorf("%s reads the visible agent without its title or its reason: %s", login, first)
				}
				if held := agent.Legion; held == nil || held.Role != "architect" || held.StartedAt != apiform.Timestamp(change.visibleSince) ||
					held.ReplacedBy != nil || held.ReplacedAt != nil {
					t.Errorf("%s reads the visible architect as %+v, want its own start and nobody in its place", login, held)
				}
				var page struct {
					Items []struct {
						SessionID string `json:"session_id"`
					} `json:"items"`
					Total int `json:"total"`
				}
				if err := json.Unmarshal([]byte(second), &page); err != nil {
					t.Fatalf("decode %s: %v", second, err)
				}
				if page.Total != len(page.Items) || len(page.Items) != len(answer.People)+1 {
					t.Errorf("%s reads %d rows and a total of %d, want the %d people and the visible agent in both", login, len(page.Items), page.Total, len(answer.People))
				}
			}
		})
	}
}

// A title belongs to whoever wrote it, so a visible agent can have one that its reader may not see.
func TestAVisibleCollaboratorsHiddenTitleReadsAsNone(t *testing.T) {
	t.Parallel()
	const title, reaching, reachingTitle = "Title from a post in the private project", "agent-of-no-project", "Title of an agent that wrote in the private project"
	rig := newShownRosterRig(t)
	seedStoredTitle(t, rig, visibleHolder, apitest.PrivateTestProject, title)
	apitest.SeedExec(t, rig.Database, "an agent of no project that wrote in the private one",
		`insert into agent_sessions (id, placed_by_broker, person, target_project_keys) values ($1, true, $2, $3)`,
		reaching, apitest.BrokerTestPerson, []string{apitest.PrivateTestProject})
	apitest.SeedExec(t, rig.Database, "its title", `insert into session_titles (session_id, title, titled_at, writer_actor)
		values ($1, $2, now(), jsonb_build_object('kind', 'session', 'id', $1::text))`, reaching, reachingTitle)
	reached := rig.Issue(t, apitest.BrokerTestProject, "An agent that also wrote in the private project", nil)
	insertIssueEvent(t, rig.Database, reached, "comment.created", `{"kind":"session","id":"`+reaching+`"}`, time.Now())
	reads := "/api/v1/issues/" + reached + "/collaborators"
	if body := rig.read(t, reads, fullOutsider); !strings.Contains(body, reachingTitle) {
		t.Errorf("while everything is public, an outsider reads the collaborators %s, want the title %q", body, reachingTitle)
	}
	issue := rig.Issue(t, apitest.BrokerTestProject, "A visible agent with a hidden title", nil)
	rig.post(t, issue, visibleHolder, apitest.BrokerTestProject)
	titleShown := func(login string) *string {
		t.Helper()
		var answer collaboratorsAnswer
		body := rig.read(t, "/api/v1/issues/"+issue+"/collaborators", login)
		if err := json.Unmarshal([]byte(body), &answer); err != nil || !slices.Equal(answer.sessionIDs(), []string{visibleHolder}) {
			t.Fatalf("%s reads the collaborators %s (%v), want the visible agent alone", login, body, err)
		}
		return answer.Agents[0].Title
	}
	requireShown := func(when, login string) {
		t.Helper()
		if got := titleShown(login); got == nil || *got != title {
			t.Errorf("%s, %s reads the title %v, want %q", when, login, got, title)
		}
	}
	requireShown("while everything is public", fullOutsider)
	rig.MakePrivate(t)
	requireShown("with a private project", apitest.BrokerTestPerson)
	for _, login := range []string{fullOutsider, limitedOutsider} {
		if got := titleShown(login); got != nil {
			t.Errorf("%s reads the title %q, want none", login, *got)
		}
		if body := rig.read(t, "/api/v2/issues/"+issue+"/collaborators", login); !strings.Contains(body, visibleHolder) || strings.Contains(body, title) {
			t.Errorf("%s reads the v2 collaborators %s, want the visible agent without the title", login, body)
		}
	}
	if body := rig.read(t, reads, fullOutsider); !strings.Contains(body, reaching) || strings.Contains(body, reachingTitle) {
		t.Errorf("an outsider reads the collaborators %s, want the agent of no project without its title", body)
	}
}
