//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAPublicPriorityWriteKeepsCanonicalHiddenAncestry(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	root := rig.Issue(t, apitest.PrivateTestProject, "Hidden priority source", map[string]any{"priority": 1})
	middle := rig.Issue(t, apitest.PrivateTestProject, "Hidden intermediary", map[string]any{"parent": root})
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible inherited work", map[string]any{"parent": middle, "priority": 2})
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + child
		written := rig.Send(t, apitest.ScopedToken, http.MethodPatch, path, map[string]any{"priority": nil})
		apitest.RequireTaken(t, "clear the visible child's priority", written, http.StatusOK)
		got := apitest.DecodeBody[model.Issue](t, written)
		if got.ResolvedPriority == nil || *got.ResolvedPriority != 1 || got.PriorityFrom != nil || got.Parent != nil {
			t.Fatalf("write lost the inherited value or exposed hidden ancestry: %s", written.Body)
		}
		changed := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3})
		apitest.RequireTaken(t, "change the hidden source after the visible write", changed, http.StatusOK)
		read := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		apitest.RequireTaken(t, "read the visible child's changed inheritance", read, http.StatusOK)
		got = apitest.DecodeBody[model.Issue](t, read)
		if got.ResolvedPriority == nil || *got.ResolvedPriority != 3 || got.PriorityFrom != nil || strings.Contains(read.Body.String(), root) || strings.Contains(read.Body.String(), middle) {
			t.Fatalf("hidden mutation lost the numeric priority or exposed its source: %s", read.Body)
		}
		var raw []byte
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select payload from events where issue_key = $1 and type = 'issue.updated'
			order by seq desc limit 1`, child).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var payload model.IssueEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Parent == nil || *payload.Parent != middle || payload.PriorityFrom == nil || *payload.PriorityFrom != root || payload.ResolvedPriority == nil || *payload.ResolvedPriority != 3 {
			t.Errorf("canonical event lost owner-derived ancestry or priority: %s", raw)
		}
		apitest.RequireTaken(t, "restore the own priority", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"priority": 2}), http.StatusOK)
		apitest.RequireTaken(t, "restore the hidden source", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 1}), http.StatusOK)
	}
}

func TestAPriorityWriteReachesTheWorkBelowAHiddenIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	root := rig.Issue(t, apitest.BrokerTestProject, "Visible priority source", map[string]any{"priority": 2})
	middle := rig.Issue(t, apitest.PrivateTestProject, "Hidden inherited work", map[string]any{"parent": root})
	leaf := rig.Issue(t, apitest.BrokerTestProject, "Visible work below it", map[string]any{"parent": middle})
	rig.MakePrivate(t)
	written := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3}, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "change the priority above the hidden issue", written, http.StatusOK)
	if strings.Contains(written.Body.String(), middle) {
		t.Errorf("the write names the hidden issue %s: %s", middle, written.Body)
	}
	for _, key := range []string{middle, leaf} {
		var told int
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select count(*) from events where issue_key = $1 and type = 'issue.updated'
				and payload ->> 'resolved_priority' = '3' and payload ->> 'priority_from' = $2`, key, root).Scan(&told); err != nil {
			t.Fatal(err)
		}
		if told != 1 {
			t.Errorf("%s has %d events of the priority that it takes from %s, want 1", key, told, root)
		}
	}
}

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
	apitest.RequireTaken(t, "attach the public work", apitest.PatchComponents(t, rig.Handler, child, map[string]any{"mode": "explicit", "ids": []string{"daemon"}}), http.StatusOK)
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
		Key              string  `json:"key"`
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
		rows := apitest.DecodeBody[[]core.InboxAsk](t, read(t, "/api/v1/inbox"))
		at := slices.IndexFunc(rows, func(row core.InboxAsk) bool { return row.Issue != nil && row.Issue.Key == child })
		if at < 0 {
			t.Fatal("Inbox omitted the visible issue's ask")
		}
		check(t, rows[at].Priority, rows[at].ResolvedPriority, rows[at].PriorityFrom)
	})
	t.Run("replies", func(t *testing.T) {
		page := apitest.DecodeBody[displaymodel.MyRepliesResponse](t, read(t, "/api/v1/me/replies"))
		at := slices.IndexFunc(page.Rows, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == thread })
		if at < 0 {
			t.Fatal("replies omitted the visible thread")
		}
		check(t, page.Rows[at].Priority, page.Rows[at].ResolvedPriority, page.Rows[at].PriorityFrom)
	})
	t.Run("unified Inbox", func(t *testing.T) {
		page := apitest.DecodeBody[api.MeInboxForTest](t, read(t, "/api/v2/me/inbox"))
		var foundAsk, foundThread bool
		for _, item := range page.Items {
			if item.Ask != nil && item.Ask.Issue != nil && item.Ask.Issue.Key == child {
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
		response := apitest.DecodeBody[api.IssueMapResponseForTest](t, read(t, "/api/v2/issues/"+child+"/map"))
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
	t.Run("historical issue and list", func(t *testing.T) {
		response := read(t, testserver.WithAsOf(t, "/api/v1/issues/"+child, cut))
		issue := apitest.DecodeBody[model.Issue](t, response)
		if issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.PriorityFrom != nil {
			t.Errorf("historical issue lost priority 1 or disclosed its source: %s", response.Body)
		}
		target := testserver.WithAsOf(t, "/api/v1/issues?project="+apitest.BrokerTestProject+"&priority=1", cut)
		response = read(t, target)
		rows := apitest.DecodeBody[[]priorityRow](t, response)
		at := slices.IndexFunc(rows, func(row priorityRow) bool { return row.Key == child })
		if at < 0 || rows[at].ResolvedPriority == nil || *rows[at].ResolvedPriority != 1 || rows[at].PriorityFrom != nil {
			t.Errorf("historical filtered list lost priority 1 or disclosed its source: %s", response.Body)
		}
	})
	t.Run("v2 rejects historical issue and list queries", func(t *testing.T) {
		for _, target := range []string{
			"/api/v2/issues/" + child,
			"/api/v2/issues?project=" + apitest.BrokerTestProject + "&priority=1",
		} {
			response := rig.Send(t, "priority-reader", http.MethodGet, testserver.WithAsOf(t, target, cut), nil)
			apitest.RequireTaken(t, "reject unsupported historical "+target, response, http.StatusBadRequest)
			refusal := apitest.DecodeBody[core.QueryKeyUnknownBody](t, response)
			if refusal.Code != "QUERY_KEY_UNKNOWN" || refusal.Key != "as_of" ||
				strings.Contains(response.Body.String(), root) || strings.Contains(response.Body.String(), middle) {
				t.Errorf("historical v2 query was not refused without hidden ancestry: %s", response.Body)
			}
		}
	})
}

func TestPriorityFilteredInboxMutationsRetainHiddenAncestry(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	token := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	rig.Broker.Says("priority-marks", token)
	root := rig.Issue(t, apitest.PrivateTestProject, "Hidden source of the mark's priority", map[string]any{"priority": 1})
	middle := rig.Issue(t, apitest.PrivateTestProject, "Hidden intermediary", map[string]any{"parent": root})
	child := rig.Issue(t, apitest.BrokerTestProject, "Inherited thread", map[string]any{"parent": middle})
	control := rig.Issue(t, apitest.BrokerTestProject, "Own-priority thread", map[string]any{"priority": 2})
	thread := apitest.SeedUnreadThread(t, rig.Handler, "/api/v1/issues/"+child+"/comments", "Inherited priority thread")
	other := apitest.SeedUnreadThread(t, rig.Handler, "/api/v1/issues/"+control+"/comments", "Own priority thread")
	rig.MakePrivate(t)
	for _, key := range []string{root, middle} {
		apitest.RequireTaken(t, "keep the priority marker outside hidden ancestry",
			rig.Send(t, "priority-marks", http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
	}
	apitest.RequireTaken(t, "write the public issue", rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"title": "Written inherited thread"}), http.StatusOK)
	apitest.RequireTaken(t, "change the hidden source", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3}), http.StatusOK)
	request := func(target string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		response := rig.Send(t, "priority-marks", http.MethodPost, target, fields)
		apitest.RequireTaken(t, target, response, http.StatusOK)
		return response
	}
	marked := request("/api/v1/me/inbox/read", map[string]any{
		"read_through": testserver.DatabaseNow(t, rig.Database.Pool).UTC().Format(time.RFC3339Nano), "priority": []string{"P3"},
	})
	if got := apitest.DecodeBody[api.InboxReadResponseForTest](t, marked).Marked; got != 1 {
		t.Errorf("priority mark reached %d threads, want only the inherited thread", got)
	}
	if _, unread := apitest.ThreadMark(t, rig.Database, apitest.BrokerTestPerson, thread); unread {
		t.Error("priority mark left the inherited thread unread")
	}
	if _, unread := apitest.ThreadMark(t, rig.Database, apitest.BrokerTestPerson, other); !unread {
		t.Error("priority mark reached the P2 control thread")
	}
	dismissed := request("/api/v1/me/inbox/dismiss", map[string]any{
		"dismiss_through": testserver.DatabaseNow(t, rig.Database.Pool).UTC().Format(time.RFC3339Nano), "priority": []string{"P3"},
	})
	if got := apitest.DecodeBody[api.InboxDismissResponseForTest](t, dismissed).Dismissed; got != 1 {
		t.Errorf("priority dismiss reached %d threads, want only the inherited thread", got)
	}
	if at := apitest.ThreadDismissal(t, rig.Database, apitest.BrokerTestPerson, thread); at == nil {
		t.Error("priority dismiss left the inherited thread in the Inbox")
	}
	if at := apitest.ThreadDismissal(t, rig.Database, apitest.BrokerTestPerson, other); at != nil {
		t.Error("priority dismiss reached the P2 control thread")
	}
	restored := request("/api/v1/me/inbox/dismiss", map[string]any{
		"dismiss_through": testserver.DatabaseNow(t, rig.Database.Pool).UTC().Format(time.RFC3339Nano), "priority": []string{"P3"}, "restore": true,
	})
	if got := apitest.DecodeBody[api.InboxDismissResponseForTest](t, restored).Dismissed; got != 1 {
		t.Errorf("priority restore reached %d threads, want the inherited thread", got)
	}
	if at := apitest.ThreadDismissal(t, rig.Database, apitest.BrokerTestPerson, thread); at != nil {
		t.Error("priority restore left the inherited thread dismissed")
	}
}

func TestAClearToHiddenInheritedP0RefusesWithoutDisclosingItsSource(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	root := rig.Issue(t, apitest.PrivateTestProject, "Hidden P0 source", map[string]any{"priority": 0})
	middle := rig.Issue(t, apitest.PrivateTestProject, "Hidden P0 intermediary", map[string]any{"parent": root})
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible P2 work", map[string]any{"priority": 2, "parent": middle})
	rig.MakePrivate(t)
	before := rig.Written(t, child)
	for _, version := range []string{"v1", "v2"} {
		response := rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/"+version+"/issues/"+child, map[string]any{"priority": nil})
		apitest.RequireTaken(t, "clear to inherited P0 without scope", response, http.StatusForbidden)
		if strings.Contains(response.Body.String(), root) || strings.Contains(response.Body.String(), middle) {
			t.Errorf("P0 refusal disclosed its source: %s", response.Body)
		}
		if after := rig.Written(t, child); after != before {
			t.Errorf("refused P0 clear changed %s to %s", before, after)
		}
	}
}

func TestStoredPriorityListingsKeepTheValueAndRedactOnlyTheSource(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	priority := apitest.CreateTestPriority(t, rig.Handler, map[string]any{
		"id": "inherited-consumer-priority", "title": "Inherited consumer priority", "owner": apitest.BrokerTestPerson,
	}, apitest.BrokerTestPerson)
	root := rig.Issue(t, apitest.PrivateTestProject, "Hidden numeric source", map[string]any{"priority": 1})
	child := rig.Issue(t, apitest.BrokerTestProject, "Stored numeric consumer", map[string]any{
		"parent": root, "advances": []string{priority.ID},
	})
	target := "/api/v1/issues?project=" + apitest.BrokerTestProject + "&advances=" + priority.ID
	response := rig.AsPerson(t, http.MethodGet, target+"&priority=1", nil)
	apitest.RequireTaken(t, "read the public stored listing", response, http.StatusOK)
	rows := apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
	at := slices.IndexFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == child })
	if at < 0 || rows[at].ResolvedPriority == nil || *rows[at].ResolvedPriority != 1 || rows[at].PriorityFrom == nil || *rows[at].PriorityFrom != root {
		t.Errorf("the stored listing changed public inheritance: %s", response.Body)
	}
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "write the public consumer", rig.Send(t, apitest.ScopedToken, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"title": "Written stored consumer"}), http.StatusOK)
	apitest.RequireTaken(t, "mutate its hidden numeric source", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3}), http.StatusOK)
	response = rig.Send(t, apitest.ScopedToken, http.MethodGet, target+"&priority=3", nil)
	apitest.RequireTaken(t, "read retained numeric inheritance with filled projections", response, http.StatusOK)
	rows = apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
	at = slices.IndexFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == child })
	if at < 0 || rows[at].ResolvedPriority == nil || *rows[at].ResolvedPriority != 3 || rows[at].PriorityFrom != nil || strings.Contains(response.Body.String(), root) {
		t.Errorf("filled listing lost the numeric value or exposed the source: %s", response.Body)
	}
}

func TestVisibleIssueKeepsPriorityAfterHiddenAncestorMutation(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Hidden ancestor", map[string]any{"priority": 2})
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": parent})
	rig.MakePrivate(t)
	for _, priority := range []int{1, 3} {
		changed := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"priority": priority})
		apitest.RequireTaken(t, "change the hidden ancestor's priority", changed, http.StatusOK)
		for _, version := range []string{"v1", "v2"} {
			response := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/"+version+"/issues/"+child, nil)
			apitest.RequireTaken(t, "read the visible child", response, http.StatusOK)
			issue := apitest.DecodeBody[model.Issue](t, response)
			if issue.ResolvedPriority == nil || *issue.ResolvedPriority != priority || issue.PriorityFrom != nil {
				t.Errorf("visible child lost priority %d or disclosed its source: %s", priority, response.Body.String())
			}
		}
	}
}
