//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestInheritedValuesSurviveHiddenAncestorsAndMaintainStoredRows(t *testing.T) {
	t.Parallel()
	fake := &apitest.FakeGitHubApp{
		Installations: map[string]string{"legion/arch": "read"},
		Repos:         map[string]*apitest.FakeArchitectureRepo{"legion/arch": {Commit: apitest.ShaOne, Files: apitest.ComponentTreeFiles()}},
	}
	rig := testserver.NewPrivateProjectRig(t, testserver.ArchitectureAppOptions(t, fake))
	token := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	rig.Broker.Says("priority-reader", token)
	root := rig.Issue(t, apitest.PrivateTestProject, "Hidden priority source", map[string]any{"priority": 1})
	middle := rig.Issue(t, apitest.PrivateTestProject, "Hidden intermediary", map[string]any{"parent": root})
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible inherited work", map[string]any{"parent": middle})
	leaf := rig.Issue(t, apitest.BrokerTestProject, "Visible map card", map[string]any{"parent": child})
	hiddenLeaf := rig.Issue(t, apitest.PrivateTestProject, "Hidden inheriting descendant", map[string]any{"parent": child})
	ask := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+child+"/asks", map[string]any{
		"question": "Is the inherited work ready?", "actor": map[string]any{"kind": "session", "id": "priority-author"},
	})
	apitest.RequireTaken(t, "open an ask", ask, http.StatusCreated)
	thread := apitest.SeedUnreadThread(t, rig.Handler, "/api/v1/issues/"+child+"/comments", "Priority thread")
	apitest.NameLegionDaemon(t, rig.Handler, apitest.BrokerTestProject, "http://daemon.example:13370")
	now := time.Now().UTC()
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, child, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	apitest.SeedLegionRead(t, rig.Database, apitest.BrokerTestProject, now, "")
	testserver.PutSource(t, rig.Handler, apitest.BrokerTestProject, "legion/arch", "main")
	if synced := testserver.SyncSource(t, rig.Handler, apitest.BrokerTestProject, "legion/arch"); synced.LastError != nil {
		t.Fatalf("sync the public architecture: %s", *synced.LastError)
	}
	apitest.RequireTaken(t, "attach the public work", patchComponents(t, rig.Handler, child, map[string]any{"mode": "explicit", "ids": []string{"daemon"}}), http.StatusOK)
	apitest.RequireTaken(t, "keep the public repository source", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"repo": "legion/arch"}), http.StatusOK)
	rig.MakePrivate(t)
	for _, key := range []string{root, middle} {
		apitest.RequireTaken(t, "keep the priority reader outside hidden ancestry",
			rig.Send(t, "priority-reader", http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
	}
	written := rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"title": "Visible renamed inherited work"})
	apitest.RequireTaken(t, "write the visible issue before the hidden mutation", written, http.StatusOK)
	cut := asof.CutAt(testserver.DatabaseNow(t, rig.Database.Pool))
	apitest.RequireTaken(t, "mutate the hidden priority", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3}), http.StatusOK)
	for _, expected := range []struct {
		key         string
		repo, owner *string
	}{
		{child, new("legion/arch"), &child},
		{leaf, new("legion/arch"), &child},
		{hiddenLeaf, nil, nil},
	} {
		var priority *int
		var source, repo, owner *string
		var tooDeep bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select priority, priority_source, repo, repo_too_deep, component_owner
			from issue_resolved where issue_key = $1`, expected.key).Scan(&priority, &source, &repo, &tooDeep, &owner); err != nil {
			t.Fatal(err)
		}
		if priority == nil || *priority != 3 || source == nil || *source != root ||
			!core.StringPointersEqual(repo, expected.repo) || !core.StringPointersEqual(owner, expected.owner) || tooDeep {
			t.Errorf("stored row %s lost numeric/repository/component truth: priority=%v source=%v repo=%v owner=%v deep=%t",
				expected.key, priority, source, repo, owner, tooDeep)
		}
	}
	type priorityRow struct {
		Key      string `json:"key"`
		ThreadID string `json:"thread_id"`
		Issue    struct {
			Key string `json:"key"`
		} `json:"issue"`
		Priority         *int    `json:"priority"`
		ResolvedPriority *int    `json:"resolved_priority"`
		PriorityFrom     *string `json:"priority_from"`
	}
	check := func(t *testing.T, own, resolved *int, source *string) {
		t.Helper()
		if own != nil || resolved == nil || *resolved != 3 || source != nil {
			t.Errorf("priority = %v resolved = %v source = %v; want no own, resolved 3, no source", own, resolved, source)
		}
	}
	read := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		response := rig.Send(t, "priority-reader", http.MethodGet, target, nil)
		apitest.RequireTaken(t, "read "+target, response, http.StatusOK)
		if strings.Contains(response.Body.String(), root) || strings.Contains(response.Body.String(), middle) {
			t.Errorf("answer contains a hidden ancestor: %s", response.Body)
		}
		return response
	}
	for _, target := range []string{
		"/api/v1/issues?project=" + apitest.BrokerTestProject + "&priority=3",
		"/api/v1/issues?project=" + apitest.BrokerTestProject + "&priority=3&limit=20",
		"/api/v2/issues?project=" + apitest.BrokerTestProject + "&priority=3",
		"/api/v2/projects/" + apitest.BrokerTestProject + "/issues?priority=3",
	} {
		t.Run(target, func(t *testing.T) {
			response := read(t, target)
			var rows []priorityRow
			switch {
			case strings.HasPrefix(target, "/api/v2/"):
				rows = apitest.DecodeBody[struct{ Items []priorityRow }](t, response).Items
			case strings.Contains(target, "limit="):
				rows = apitest.DecodeBody[struct{ Issues []priorityRow }](t, response).Issues
			default:
				rows = apitest.DecodeBody[[]priorityRow](t, response)
			}
			for _, key := range []string{child, leaf} {
				at := slices.IndexFunc(rows, func(row priorityRow) bool { return row.Key == key })
				if at < 0 {
					t.Fatalf("priority-filtered list omitted %s: %s", key, response.Body)
				}
				check(t, rows[at].Priority, rows[at].ResolvedPriority, rows[at].PriorityFrom)
			}
		})
	}
	t.Run("open asks", func(t *testing.T) {
		rows := apitest.DecodeBody[struct{ Asks []priorityRow }](t, read(t, "/api/v1/asks/open?author_session=priority-author")).Asks
		if len(rows) != 1 {
			t.Fatalf("got %d asks, want 1", len(rows))
		}
		check(t, rows[0].Priority, rows[0].ResolvedPriority, rows[0].PriorityFrom)
	})
	t.Run("Inbox", func(t *testing.T) {
		rows := apitest.DecodeBody[[]priorityRow](t, read(t, "/api/v1/inbox"))
		at := slices.IndexFunc(rows, func(row priorityRow) bool { return row.Issue.Key == child })
		if at < 0 {
			t.Fatal("Inbox omitted the visible issue's ask")
		}
		check(t, rows[at].Priority, rows[at].ResolvedPriority, rows[at].PriorityFrom)
	})
	t.Run("replies", func(t *testing.T) {
		page := apitest.DecodeBody[struct{ Rows []priorityRow }](t, read(t, "/api/v1/me/replies"))
		at := slices.IndexFunc(page.Rows, func(row priorityRow) bool { return row.ThreadID == thread })
		if at < 0 {
			t.Fatal("replies omitted the visible thread")
		}
		check(t, page.Rows[at].Priority, page.Rows[at].ResolvedPriority, page.Rows[at].PriorityFrom)
	})
	t.Run("unified Inbox", func(t *testing.T) {
		page := apitest.DecodeBody[struct {
			Items []struct{ Ask, Thread *priorityRow }
		}](t, read(t, "/api/v2/me/inbox"))
		var foundAsk, foundThread bool
		for _, item := range page.Items {
			if item.Ask != nil && item.Ask.Issue.Key == child {
				check(t, item.Ask.Priority, item.Ask.ResolvedPriority, item.Ask.PriorityFrom)
				foundAsk = true
			}
			if item.Thread != nil && item.Thread.ThreadID == thread {
				check(t, item.Thread.Priority, item.Thread.ResolvedPriority, item.Thread.PriorityFrom)
				foundThread = true
			}
		}
		if !foundAsk || !foundThread {
			t.Fatalf("unified Inbox found ask=%t thread=%t", foundAsk, foundThread)
		}
	})
	t.Run("map", func(t *testing.T) {
		response := apitest.DecodeBody[struct {
			Lanes []struct{ Cards []priorityRow }
		}](t, read(t, "/api/v2/issues/"+child+"/map"))
		var found bool
		for _, lane := range response.Lanes {
			for _, card := range lane.Cards {
				if card.Key == leaf {
					check(t, card.Priority, card.ResolvedPriority, card.PriorityFrom)
					found = true
				}
			}
		}
		if !found {
			t.Fatal("map omitted the visible leaf")
		}
	})
	t.Run("architecture", func(t *testing.T) {
		tree := apitest.DecodeBody[model.ArchitectureTree](t, read(t, "/api/v1/projects/"+apitest.BrokerTestProject+"/architecture"))
		component := treeComponent(t, tree, "daemon")
		at := slices.IndexFunc(component.Issues, func(row model.ArchitectureTreeIssue) bool { return row.Key == child })
		if at < 0 {
			t.Fatal("architecture omitted the visible issue")
		}
		check(t, component.Issues[at].Priority, component.Issues[at].ResolvedPriority, component.Issues[at].PriorityFrom)
	})
	t.Run("Legion board", func(t *testing.T) {
		board := apitest.DecodeBody[core.LegionBoardResponse](t, read(t, "/api/v1/projects/"+apitest.BrokerTestProject+"/legion/board"))
		card := testserver.LegionCard(t, board, child)
		check(t, card.Priority, card.ResolvedPriority, card.PriorityFrom)
	})
	for _, version := range []string{"v1", "v2"} {
		t.Run("historical issue and list of "+version, func(t *testing.T) {
			response := read(t, testserver.WithAsOf(t, "/api/"+version+"/issues/"+child, cut))
			issue := apitest.DecodeBody[priorityRow](t, response)
			if issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.PriorityFrom != nil {
				t.Errorf("historical issue lost priority 1 or disclosed its source: %s", response.Body)
			}
			response = read(t, testserver.WithAsOf(t, "/api/"+version+"/issues?project="+apitest.BrokerTestProject+"&priority=1", cut))
			var rows []priorityRow
			if version == "v2" {
				rows = apitest.DecodeBody[struct{ Items []priorityRow }](t, response).Items
			} else {
				rows = apitest.DecodeBody[[]priorityRow](t, response)
			}
			at := slices.IndexFunc(rows, func(row priorityRow) bool { return row.Key == child })
			if at < 0 || rows[at].ResolvedPriority == nil || *rows[at].ResolvedPriority != 1 || rows[at].PriorityFrom != nil {
				t.Errorf("historical filtered list lost priority 1 or disclosed its source: %s", response.Body)
			}
		})
	}
}
