//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestIssueActivityRespectsTheChildsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	patch := func(fields map[string]any) *httptest.ResponseRecorder {
		return rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, fields)
	}
	apitest.RequireTaken(t, "link the child", patch(map[string]any{"parent": parent}), http.StatusOK)
	apitest.RequireTaken(t, "change the child's status", patch(map[string]any{"status": "in_progress"}), http.StatusOK)
	apitest.RequireTaken(t, "unlink the child", patch(map[string]any{"parent": nil}), http.StatusOK)

	paths := []string{
		"/api/v1/issues/" + parent + "/events",
		"/api/v2/issues/" + parent + "/events",
	}
	tags := make([]string, len(paths))
	assertChild := func(t *testing.T, response *httptest.ResponseRecorder) {
		t.Helper()
		apitest.RequireTaken(t, "read the visible child's events", response, http.StatusOK)
		for _, text := range []string{child, `"in_progress"`, `"child.added"`, `"child.removed"`, `"child.status"`} {
			if !strings.Contains(response.Body.String(), text) {
				t.Fatalf("visible child activity lacks %q: %s", text, response.Body)
			}
		}
	}
	for i, path := range paths {
		open := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		assertChild(t, open)
		tags[i] = open.Header().Get("ETag")
		if tags[i] == "" {
			t.Fatalf("public activity feed %s has no validator", path)
		}
	}
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "read the private child without access",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+child, nil), http.StatusNotFound)
	for i, path := range paths {
		t.Run(path, func(t *testing.T) {
			assertChild(t, rig.AsPerson(t, http.MethodGet, path, nil))
			request := rig.Caller.Presenting(t, http.MethodGet, path, apitest.ScopedToken, nil)
			request.Header.Set("If-None-Match", tags[i])
			conditional := rig.Serve(request)
			if conditional.Code != http.StatusOK || conditional.Header().Get("ETag") == tags[i] {
				t.Errorf("after closing the child's project, %s answered %d with ETag %q; want a fresh page",
					path, conditional.Code, conditional.Header().Get("ETag"))
			}
			v2 := strings.HasPrefix(path, "/api/v2/")
			assertParentOnly := func(response *httptest.ResponseRecorder) {
				t.Helper()
				apitest.RequireTaken(t, "read the parent's visible activity", response, http.StatusOK)
				var items []model.Event
				if v2 {
					page := apitest.DecodeBody[core.PageForTest[model.Event]](t, response)
					items = page.Items
					if page.Total != 1 {
						t.Errorf("parent-only activity total = %d; want 1", page.Total)
					}
				} else {
					items = apitest.DecodeBody[[]model.Event](t, response)
				}
				if len(items) != 1 || items[0].Type != "issue.created" ||
					strings.Contains(response.Body.String(), child) || strings.Contains(response.Body.String(), `"in_progress"`) {
					t.Errorf("parent-only activity reader got %s; want only the parent's creation", response.Body)
				}
			}
			assertParentOnly(rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil))
			assertParentOnly(conditional)
			sort := "?order=desc"
			if v2 {
				sort = "?sort=-seq"
			}
			assertParentOnly(rig.Send(t, apitest.ScopedToken, http.MethodGet, path+sort+"&limit=1", nil))
		})
	}
	batch := "/api/v2/events/pages?issue=" + parent + "&events_limit=1"
	inside := rig.AsPerson(t, http.MethodGet, batch, nil)
	if inside.Code != http.StatusOK || !strings.Contains(inside.Body.String(), `"child.removed"`) {
		t.Fatalf("latest activity of the parent for the authorized reader: %d %s", inside.Code, inside.Body)
	}
	outside := rig.Send(t, apitest.ScopedToken, http.MethodGet, batch, nil)
	if outside.Code != http.StatusOK || !strings.Contains(outside.Body.String(), `"issue.created"`) {
		t.Errorf("latest activity in the projected page: got %d %s, want the parent's creation",
			outside.Code, outside.Body)
	}
}

func TestAParentSubscriptionRespectsTheChildsProject(t *testing.T) {
	t.Parallel()
	published := &apitest.RecordingOutboxPublisher{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{OutboxPublisher: published, Relay: true})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent issue", nil)
	nextParent := rig.Issue(t, apitest.BrokerTestProject, "Another parent issue", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Child issue", map[string]any{"parent": parent})
	rig.MakePrivate(t)

	type childEvent struct {
		ID       int64  `json:"id"`
		Type     string `json:"type"`
		IssueKey string `json:"issue_key"`
		Project  string `json:"project"`
		Payload  struct {
			ChildKey string `json:"child_key"`
			To       string `json:"to"`
		} `json:"payload"`
	}
	handedAfter := func(t *testing.T, head int64) map[string][]contracts.Envelope {
		t.Helper()
		published.Mu.Lock()
		defer published.Mu.Unlock()
		handed := map[string][]contracts.Envelope{}
		for _, item := range published.Items {
			var event childEvent
			if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
				t.Fatalf("decode the envelope handed on %s: %v", item.Topic, err)
			}
			if event.ID > head && strings.HasPrefix(event.Type, "child.") {
				handed[item.Topic] = append(handed[item.Topic], item)
			}
		}
		return handed
	}
	for _, row := range []struct {
		name   string
		write  map[string]any
		status string
		want   map[string]string
	}{
		{"status", map[string]any{"status": "in_progress"}, "in_progress", map[string]string{parent: "child.status"}},
		{"unlink", map[string]any{"parent": nil}, "", map[string]string{parent: "child.removed"}},
		{"link", map[string]any{"parent": parent}, "", map[string]string{parent: "child.added"}},
		{"move", map[string]any{"parent": nextParent}, "", map[string]string{parent: "child.removed", nextParent: "child.added"}},
		{"close", map[string]any{"status": "done"}, "done", map[string]string{nextParent: "child.status"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			head := apitest.EventHead(t, rig.Database)
			apitest.RequireTaken(t, row.name, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, row.write), http.StatusOK)
			awaitEventsPublished(t, rig.Database, head)
			handed := handedAfter(t, head)
			var want []string
			for issue, kind := range row.want {
				want = append(want, contracts.LegacyDispatchIssueSubject(issue, kind), contracts.DispatchIssueSubject(apitest.BrokerTestProject, issue, kind))
			}
			slices.Sort(want)
			if got := slices.Sorted(maps.Keys(handed)); !slices.Equal(got, want) {
				t.Fatalf("the outbox handed child events of the write on %v, want them on %v alone", got, want)
			}
			for issue, kind := range row.want {
				subjects := []string{contracts.LegacyDispatchIssueSubject(issue, kind), contracts.DispatchIssueSubject(apitest.BrokerTestProject, issue, kind)}
				eventID := ""
				for _, subject := range subjects {
					if len(handed[subject]) != 1 {
						t.Fatalf("the outbox handed %d copies of %s's %s on %s, want one", len(handed[subject]), issue, kind, subject)
					}
					item := handed[subject][0]
					var event childEvent
					if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
						t.Fatalf("decode the envelope handed on %s: %v", subject, err)
					}
					if eventID == "" {
						eventID = item.EventID
					}
					if item.EventID != fmt.Sprintf("dispatch-%d", event.ID) || item.EventID != eventID || item.DedupeKey != item.EventID || item.Source != "dispatch" ||
						event.Type != kind || event.IssueKey != issue || event.Project != apitest.BrokerTestProject || event.Payload.ChildKey != child || event.Payload.To != row.status {
						t.Errorf("the copy on %s is event %s (dedupe key %s, source %s) carrying %s; want the one event of %s's %s from dispatch, project %s, naming the child %s with status %q",
							subject, item.EventID, item.DedupeKey, item.Source, item.Payload, issue, kind, apitest.BrokerTestProject, child, row.status)
					}
				}
			}
		})
	}
}

func awaitEventsPublished(t *testing.T, database *store.Store, head int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the outbox to record every event after %d as published (the count still unpublished)", head), func() (int64, bool) {
		unpublished := apitest.CountRows(t, database, `select count(*) from events where id > $1 and published_at is null`, head)
		return unpublished, unpublished == 0
	})
}

func TestAnIssueSubscriptionConcealsPrivateRelationships(t *testing.T) {
	t.Parallel()
	published := &apitest.RecordingOutboxPublisher{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{OutboxPublisher: published, Relay: true})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Private parent", nil)
	blocker := rig.Issue(t, apitest.PrivateTestProject, "Private dependency", nil)
	cited := rig.Issue(t, apitest.PrivateTestProject, "Private citation", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "Public dependency and citation", nil)
	rig.MakePrivate(t)
	head := apitest.EventHead(t, rig.Database)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with relationships", map[string]any{
		"parent": parent, "blocked_by": []string{blocker, public},
		"spec": fmt.Sprintf("See %s and %s.\n", cited, public),
	})
	subjects := []string{contracts.LegacyDispatchIssueSubject(issue, "issue.created"), contracts.DispatchIssueSubject(apitest.BrokerTestProject, issue, "issue.created")}
	awaitEventsPublished(t, rig.Database, head)
	handed := map[string]contracts.Envelope{}
	published.Mu.Lock()
	for _, item := range published.Items {
		if _, seen := handed[item.Topic]; !seen {
			handed[item.Topic] = item
		}
	}
	published.Mu.Unlock()
	for _, subject := range subjects {
		item, sent := handed[subject]
		if !sent || item.Source != "dispatch" {
			t.Fatalf("the outbox handed %+v on %s, want the visible issue's event from dispatch", item, subject)
		}
		raw := item.Payload
		var event struct {
			Type    string                  `json:"type"`
			Payload model.IssueEventPayload `json:"payload"`
		}
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatalf("decode issue event: %v", err)
		}
		data := event.Payload
		if event.Type != "issue.created" || data.Key != issue {
			t.Fatalf("the copy on %s carries %s, want %s's issue.created", subject, raw, issue)
		}
		for _, row := range []struct {
			field string
			found bool
		}{
			{"parent", data.Parent != nil && *data.Parent == parent},
			{"ancestors", slices.Contains(data.Ancestors, parent)},
			{"blocked_by", slices.Contains(data.BlockedBy, blocker)},
			{"needs", slices.Contains(data.Needs, blocker)},
			{"references_changed", apitest.NamesReference(data.ReferencesChanged, "issue", cited)},
		} {
			if !row.found {
				t.Errorf("%s on %s contains a private issue: %t, want true", row.field, subject, row.found)
			}
		}
		if !slices.Contains(data.BlockedBy, public) || !slices.Contains(data.Needs, public) || !apitest.NamesReference(data.ReferencesChanged, "issue", public) {
			t.Errorf("public relationships missing: %s", raw)
		}
	}
}

func TestReadTokenGetsOnlyTheEffectiveBillingOwnerOfVisiblePublicIssues(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedPeople(t, rig.Database, "assigned@example.test", "default@example.test", "private@example.test")
	apitest.PutDefaultAssignee(t, rig.Handler, apitest.BrokerTestProject, "default@example.test")
	assigned := rig.Issue(t, apitest.BrokerTestProject, "Assigned billing issue", map[string]any{"assignee": "assigned@example.test"})
	unassigned := rig.Issue(t, apitest.BrokerTestProject, "Unassigned billing issue", map[string]any{"unassigned": true})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private billing issue", map[string]any{"assignee": "private@example.test"})
	rig.MakePrivate(t)
	const token = "billing-read"
	rig.Broker.Says(token, apitest.ReadOnlyToken(rig.Caller.Jkt))

	type issue struct {
		Key          string          `json:"key"`
		Assignee     *string         `json:"assignee"`
		BillingOwner json.RawMessage `json:"billing_owner_email"`
	}
	path := "/api/v2/issues?include=billing_owner_email"
	answer := rig.Send(t, token, http.MethodGet, path, nil)
	apitest.RequireTaken(t, "list visible issues with their billing owners", answer, http.StatusOK)
	found := make(map[string]issue)
	for _, item := range apitest.DecodeBody[core.PageForTest[issue]](t, answer).Items {
		found[item.Key] = item
	}
	for key, email := range map[string]string{assigned: `"assigned@example.test"`, unassigned: `"default@example.test"`} {
		if item, ok := found[key]; !ok || string(item.BillingOwner) != email {
			t.Errorf("billing owner of %s = %s (present %t), want %s", key, item.BillingOwner, ok, email)
		}
	}
	if item := found[unassigned]; item.Assignee != nil {
		t.Errorf("unassigned issue's assignee = %q, want null", *item.Assignee)
	}
	if item, visible := found[hidden]; visible && string(item.BillingOwner) != "null" {
		t.Fatalf("read token got a billing owner for the private issue: %s", answer.Body)
	}
	plain := rig.Send(t, token, http.MethodGet, "/api/v2/issues", nil)
	apitest.RequireTaken(t, "list the same page without billing owners", plain, http.StatusOK)
	withoutOwners := apitest.DecodeBody[core.PageForTest[issue]](t, plain)
	if len(withoutOwners.Items) != len(found) {
		t.Fatalf("billing owner include changed the page size: got %d, want %d", len(found), len(withoutOwners.Items))
	}
	for _, item := range withoutOwners.Items {
		if _, visible := found[item.Key]; !visible || item.BillingOwner != nil {
			t.Fatalf("billing owner include changed issue visibility or returned a field without opting in: %s", plain.Body)
		}
	}
	member := rig.AsPerson(t, http.MethodGet, "/api/v2/projects/"+apitest.PrivateTestProject+"/issues?include=billing_owner_email", nil)
	apitest.RequireTaken(t, "list a private project as its member", member, http.StatusOK)
	items := apitest.DecodeBody[core.PageForTest[issue]](t, member).Items
	if len(items) != 1 || items[0].Key != hidden || string(items[0].BillingOwner) != "null" {
		t.Fatalf("private project member's list = %s, want the issue with no billing owner", member.Body)
	}
	defaults := rig.Send(t, token, http.MethodGet, "/api/v2/projects?include=default_assignee", nil)
	apitest.RequireTaken(t, "read the project defaults with a read token", defaults, http.StatusForbidden)
	if !strings.Contains(defaults.Body.String(), `"OAUTH_SCOPE_REQUIRED"`) {
		t.Fatalf("project defaults refusal = %s, want OAUTH_SCOPE_REQUIRED", defaults.Body)
	}
}

func TestIssueEventsConcealPrivateIssueReferences(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	root := rig.Issue(t, apitest.PrivateTestProject, "Private ancestor", nil)
	parent := rig.Issue(t, apitest.PrivateTestProject, "Private parent", map[string]any{"parent": root})
	blocker := rig.Issue(t, apitest.PrivateTestProject, "Private dependency", nil)
	cited := rig.Issue(t, apitest.PrivateTestProject, "Private citation", map[string]any{"spec": "A private document.\n"})
	public := rig.Issue(t, apitest.BrokerTestProject, "Public citation and dependency", map[string]any{"spec": "A public document.\n"})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Issue with relationships", map[string]any{
		"parent": parent, "blocked_by": []string{blocker, public},
		"spec": fmt.Sprintf("See %s and %s. Read dispatch://%s/spec and dispatch://%s/spec.\n", cited, public, cited, public),
	})
	rig.MakePrivate(t)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/issues/" + issue + "/events"
			read := func(response *httptest.ResponseRecorder) model.IssueEventPayload {
				t.Helper()
				apitest.RequireTaken(t, "issue events", response, http.StatusOK)
				var rows []apitest.FeedEvent
				if version == "v1" {
					rows = apitest.DecodeBody[[]apitest.FeedEvent](t, response)
				} else {
					rows = apitest.DecodeBody[struct{ Items []apitest.FeedEvent }](t, response).Items
				}
				for _, row := range rows {
					if row.Type == "issue.created" {
						var payload model.IssueEventPayload
						if err := json.Unmarshal(row.Payload, &payload); err != nil || payload.Key != issue {
							t.Fatalf("decode issue.created for %s: %s (%v)", issue, row.Payload, err)
						}
						return payload
					}
				}
				t.Fatalf("issue.created for %s missing: %s", issue, response.Body)
				return model.IssueEventPayload{}
			}
			check := func(payload model.IssueEventPayload, authorized bool) {
				t.Helper()
				for _, row := range []struct {
					field string
					found bool
				}{
					{"parent", payload.Parent != nil && *payload.Parent == parent},
					{"ancestors (parent)", slices.Contains(payload.Ancestors, parent)},
					{"ancestors (root)", slices.Contains(payload.Ancestors, root)},
					{"blocked_by", slices.Contains(payload.BlockedBy, blocker)},
					{"needs", slices.Contains(payload.Needs, blocker)},
					{"references_changed", apitest.NamesReference(payload.ReferencesChanged, "issue", cited)},
					{"references_changed artifact", slices.ContainsFunc(payload.ReferencesChanged, func(ref model.ChangedReference) bool {
						return ref.Kind == "artifact" && ref.Ref == "dispatch://"+cited+"/spec"
					})},
				} {
					if row.found != authorized {
						t.Errorf("%s contains a private issue: %t, want %t", row.field, row.found, authorized)
					}
				}
				if !slices.Contains(payload.BlockedBy, public) || !slices.Contains(payload.Needs, public) ||
					!apitest.NamesReference(payload.ReferencesChanged, "issue", public) ||
					!slices.ContainsFunc(payload.ReferencesChanged, func(ref model.ChangedReference) bool {
						return ref.Kind == "artifact" && ref.Ref == "dispatch://"+public+"/spec"
					}) {
					t.Errorf("public relationships missing: %+v", payload)
				}
			}
			check(read(rig.AsPerson(t, http.MethodGet, path, nil)), true)
			outside := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
			check(read(outside), false)
			for _, key := range []string{root, parent, blocker, cited} {
				if strings.Contains(outside.Body.String(), key) {
					t.Errorf("issue events disclosed %q", key)
				}
			}
		})
	}
}

func TestIssueReadsConcealPrivateParentAndPriority(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Parent with priority", map[string]any{"priority": 1})
	const title = "Visible child of the parent"
	child := rig.Issue(t, apitest.BrokerTestProject, title, map[string]any{"parent": parent})
	visibleParent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent with priority", map[string]any{"priority": 2})
	const controlTitle = "Child of the visible parent"
	control := rig.Issue(t, apitest.BrokerTestProject, controlTitle, map[string]any{"parent": visibleParent})
	rig.MakePrivate(t)

	type row struct {
		Key              string  `json:"key"`
		Title            string  `json:"title"`
		Priority         *int    `json:"priority"`
		Parent           *string `json:"parent"`
		PriorityFrom     *string `json:"priority_from"`
		ResolvedPriority *int    `json:"resolved_priority"`
	}
	for _, endpoint := range []struct {
		path string
		rows func(*testing.T, *httptest.ResponseRecorder) []row
	}{
		{"/api/v1/issues/" + child, func(t *testing.T, r *httptest.ResponseRecorder) []row { return []row{apitest.DecodeBody[row](t, r)} }},
		{"/api/v2/issues/" + child, func(t *testing.T, r *httptest.ResponseRecorder) []row { return []row{apitest.DecodeBody[row](t, r)} }},
		{"/api/v1/issues?project=" + apitest.BrokerTestProject,
			func(t *testing.T, r *httptest.ResponseRecorder) []row { return apitest.DecodeBody[[]row](t, r) }},
		{"/api/v1/issues?project=" + apitest.BrokerTestProject + "&limit=20",
			func(t *testing.T, r *httptest.ResponseRecorder) []row {
				return apitest.DecodeBody[struct{ Issues []row }](t, r).Issues
			}},
		{"/api/v2/issues?project=" + apitest.BrokerTestProject,
			func(t *testing.T, r *httptest.ResponseRecorder) []row {
				return apitest.DecodeBody[struct{ Items []row }](t, r).Items
			}},
		{"/api/v2/projects/" + apitest.BrokerTestProject + "/issues",
			func(t *testing.T, r *httptest.ResponseRecorder) []row {
				return apitest.DecodeBody[struct{ Items []row }](t, r).Items
			}},
	} {
		t.Run(endpoint.path, func(t *testing.T) {
			for _, authorized := range []bool{true, false} {
				var response *httptest.ResponseRecorder
				if authorized {
					response = rig.AsPerson(t, http.MethodGet, endpoint.path, nil)
				} else {
					response = rig.Send(t, apitest.ScopedToken, http.MethodGet, endpoint.path, nil)
				}
				apitest.RequireTaken(t, "read the visible child", response, http.StatusOK)
				rows := endpoint.rows(t, response)
				check := func(key, title, parent string, priority int, visible bool) {
					t.Helper()
					at := slices.IndexFunc(rows, func(r row) bool { return r.Key == key })
					if at < 0 || rows[at].Title != title || rows[at].Priority != nil {
						t.Fatalf("missing visible child or its original data (authorized=%t): %s", authorized, response.Body)
					}
					got := rows[at]
					if got.ResolvedPriority == nil || *got.ResolvedPriority != priority {
						t.Errorf("inherited priority changed (authorized=%t): %s", authorized, response.Body)
					}
					if visible {
						if got.Parent == nil || *got.Parent != parent || got.PriorityFrom == nil || *got.PriorityFrom != parent {
							t.Errorf("visible parent or priority source missing (authorized=%t): %s", authorized, response.Body)
						}
					} else if got.Parent != nil || got.PriorityFrom != nil {
						t.Errorf("private parent or priority source disclosed: %s", response.Body)
					}
				}
				check(child, title, parent, 1, authorized)
				if strings.Contains(endpoint.path, "?project=") || strings.Contains(endpoint.path, "/projects/") {
					check(control, controlTitle, visibleParent, 2, true)
				}
			}
		})
	}
}

func TestIssueWriteAnswersConcealPrivateParentAndPriority(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Private parent with priority", map[string]any{"priority": 1})
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		for _, authorized := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/authorized=%t", version, authorized), func(t *testing.T) {
				child := rig.Issue(t, apitest.BrokerTestProject, "Public child "+t.Name(), map[string]any{"parent": parent})
				path := "/api/" + version + "/issues/" + child
				send := func(method, path string, body any) *httptest.ResponseRecorder {
					if authorized {
						return rig.AsPerson(t, method, path, body)
					}
					return rig.Send(t, apitest.ScopedToken, method, path, body)
				}
				check := func(what string, issue model.Issue) {
					t.Helper()
					if issue.Key != child || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 {
						t.Errorf("%s lost the visible child or its inherited priority: %+v", what, issue)
					}
					if authorized {
						if issue.Parent == nil || *issue.Parent != parent || issue.PriorityFrom == nil || *issue.PriorityFrom != parent {
							t.Errorf("%s lost the authorized parent or priority source: %+v", what, issue)
						}
					} else if issue.Parent != nil || issue.PriorityFrom != nil {
						t.Errorf("%s disclosed the private parent or priority source: %+v", what, issue)
					}
				}
				patched := send(http.MethodPatch, path, map[string]any{"title": "Visible renamed child " + t.Name()})
				apitest.RequireTaken(t, "patch the visible issue", patched, http.StatusOK)
				check("patch", apitest.DecodeBody[model.Issue](t, patched))

				method := http.MethodPost
				if version == "v2" {
					method = http.MethodPut
				}
				claimed := send(method, path+"/claim", map[string]any{})
				apitest.RequireTaken(t, "claim the visible issue", claimed, http.StatusOK)
				check("claim", apitest.DecodeBody[model.Issue](t, claimed))

				method, statusPath := http.MethodPost, path+"/status-change"
				if version == "v2" {
					method, statusPath = http.MethodPatch, path
				}
				dry := send(method, statusPath, map[string]any{"status": "in_progress", "dry_run": true})
				apitest.RequireTaken(t, "plan the visible issue's status change", dry, http.StatusOK)
				checkStatus := func(what string, response *httptest.ResponseRecorder) {
					t.Helper()
					got := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, response)
					check(what, got.Issue)
					if len(got.Changed) != 1 || got.Changed[0].Key != child {
						t.Errorf("%s lost the visible status-change entry: %s", what, response.Body)
						return
					}
					entry := got.Changed[0]
					if authorized && (entry.Parent == nil || *entry.Parent != parent) || !authorized && entry.Parent != nil {
						t.Errorf("%s has the wrong parent in the status-change entry: %s", what, response.Body)
					}
					if entry.Issue != nil {
						check(what+" changed issue", *entry.Issue)
					}
				}
				checkStatus("dry run", dry)
				body := map[string]any{"status": "in_progress", "include_children": true}
				if authorized {
					changed := send(method, statusPath, body)
					apitest.RequireTaken(t, "change the visible issue's status", changed, http.StatusOK)
					checkStatus("status change", changed)
					return
				}
				key := uuid.NewString()
				for _, repeat := range []bool{false, true} {
					request := rig.Caller.Presenting(t, method, statusPath, apitest.ScopedToken, body)
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
					changed := rig.Serve(request)
					apitest.RequireTaken(t, "change the visible issue's status", changed, http.StatusOK)
					if replayed := changed.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"; replayed != repeat {
						t.Errorf("status change replayed = %t, want %t", replayed, repeat)
					}
					checkStatus(fmt.Sprintf("status change (replay=%t)", repeat), changed)
				}
			})
		}
	}
}

func TestCommittedIssueReplyOmitsUnverifiedRelationships(t *testing.T) {
	t.Parallel()
	lost := &apitest.FailingStatement{Marker: "select k.key from unnest($1::text[]) with ordinality"}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: lost})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Parent with priority", map[string]any{"priority": 1})
	patched := rig.Issue(t, apitest.BrokerTestProject, "Child to rename", map[string]any{"parent": parent})
	moved := rig.Issue(t, apitest.BrokerTestProject, "Child to start", map[string]any{"parent": parent})
	rig.MakePrivate(t)
	for _, tc := range []struct {
		name, issue, method, path string
		body                      map[string]any
		wantTitle, wantStatus     string
	}{
		{"patch", patched, http.MethodPatch, "/api/v1/issues/" + patched,
			map[string]any{"title": "Renamed child"}, "Renamed child", "triage"},
		{"status change", moved, http.MethodPost, "/api/v1/issues/" + moved + "/status-change",
			map[string]any{"status": "in_progress"}, "Child to start", "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := lost.Failed.Load()
			answer := rig.Send(t, apitest.ScopedToken, tc.method, tc.path, tc.body)
			if lost.Failed.Load() == before {
				t.Fatal("the relationship visibility query did not encounter the injected failure")
			}
			stored := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+tc.issue, nil)
			apitest.RequireTaken(t, "read the committed change", stored, http.StatusOK)
			if got := apitest.DecodeBody[model.Issue](t, stored); got.Title != tc.wantTitle || got.Status != tc.wantStatus {
				t.Fatalf("the write did not commit before the query failure: %s", stored.Body)
			}
			apitest.RequireTaken(t, "answer the committed write", answer, http.StatusOK)
			if strings.Contains(answer.Body.String(), parent) {
				t.Errorf("the reply disclosed an unverified relationship: %s", answer.Body)
			}
			issue := apitest.DecodeBody[model.Issue](t, answer)
			if tc.method == http.MethodPost {
				change := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, answer)
				issue = change.Issue
				if keys := testserver.ChangedKeys(change.Changed); !slices.Equal(keys, []string{tc.issue}) {
					t.Errorf("the reply says that %v changed, want the issue that the caller named", keys)
				}
			}
			if issue.Key != tc.issue || issue.Title != tc.wantTitle || issue.Status != tc.wantStatus ||
				issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.Parent != nil || issue.PriorityFrom != nil {
				t.Errorf("the reply did not keep the committed issue and inherited priority: %s", answer.Body)
			}
		})
	}
}

func TestKeptIssueWriteAnswersMaskWhatWasMadePrivate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, version string
		body          map[string]any
	}{
		{"patch", "v1", map[string]any{"title": "Renamed visible child"}},
		{"status dry run", "v2", map[string]any{"status": "in_progress", "dry_run": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			parent := rig.Issue(t, apitest.PrivateTestProject, "Parent with priority", map[string]any{"priority": 1})
			blocker := rig.Issue(t, apitest.PrivateTestProject, "Open blocker", nil)
			child := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": parent, "blocked_by": []string{blocker}})
			path := "/api/" + tc.version + "/issues/" + child
			insideKey, outsideKey := uuid.NewString(), uuid.NewString()
			inside := func() *httptest.ResponseRecorder {
				body, err := json.Marshal(tc.body)
				if err != nil {
					t.Fatal(err)
				}
				request := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(string(body)))
				request.Header = apitest.AsUser(apitest.BrokerTestPerson)
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, insideKey)
				return rig.Serve(request)
			}
			outside := func() *httptest.ResponseRecorder {
				request := rig.Caller.Presenting(t, http.MethodPatch, path, apitest.ScopedToken, tc.body)
				request.Header.Set(contracts.IdempotencyKeyHeader, outsideKey)
				return rig.Serve(request)
			}
			full, public := inside(), outside()
			apitest.RequireTaken(t, "keep the authorized answer", full, http.StatusOK)
			apitest.RequireTaken(t, "keep the answer while the parent is public", public, http.StatusOK)
			if !strings.Contains(public.Body.String(), parent) {
				t.Fatalf("the first scoped answer did not carry the public parent: %s", public.Body)
			}
			unmet := func(response *httptest.ResponseRecorder) []string {
				if tc.version == "v2" {
					return apitest.DecodeBody[core.StatusChangeAnswerForTest](t, response).Issue.UnmetBlockers
				}
				return apitest.DecodeBody[model.Issue](t, response).UnmetBlockers
			}
			var named, masked []string
			if tc.version == "v2" {
				named, masked = []string{blocker}, []string{}
			}
			if got := unmet(public); !reflect.DeepEqual(got, named) {
				t.Fatalf("the first scoped answer names the unmet blockers %#v, want %#v", got, named)
			}

			rig.MakePrivate(t)
			apitest.RequireTaken(t, "the parent is now inaccessible",
				rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
			replayedFull, replayedScoped := inside(), outside()
			for _, response := range []*httptest.ResponseRecorder{replayedFull, replayedScoped} {
				apitest.RequireTaken(t, "replay the kept write answer", response, http.StatusOK)
				if response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Fatalf("the request did not replay its kept answer: %s", response.Body)
				}
			}
			if replayedFull.Body.String() != full.Body.String() {
				t.Errorf("the authorized replay changed: %s", replayedFull.Body)
			}
			if strings.Contains(replayedScoped.Body.String(), parent) {
				t.Errorf("the kept answer names the now-private parent: %s", replayedScoped.Body)
			}
			if got := unmet(replayedScoped); !reflect.DeepEqual(got, masked) {
				t.Errorf("the scoped replay names the unmet blockers %#v, want %#v", got, masked)
			}
			issue := apitest.DecodeBody[model.Issue](t, replayedScoped)
			if tc.version == "v2" {
				answer := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, replayedScoped)
				issue = answer.Issue
				if len(answer.Changed) != 1 || answer.Changed[0].Key != child || answer.Changed[0].Parent != nil {
					t.Errorf("the scoped replay lost or failed to project the visible plan entry: %s", replayedScoped.Body)
				}
			}
			if issue.Key != child || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 ||
				issue.Parent != nil || issue.PriorityFrom != nil {
				t.Errorf("the scoped replay changed the visible issue or exposed its priority source: %s", replayedScoped.Body)
			}
		})
	}
}

func TestARepeatedStatusWriteLeavesOutWhatItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	patch := func(key string) string { return "/api/v2/issues/" + key }
	change := func(key string) string { return "/api/v1/issues/" + key + "/status-change" }
	for _, route := range []struct {
		name, method string
		path         func(string) string
		body         map[string]any
		lost, nested bool
	}{
		{"PUT state", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "include_children": true, "reason": "Both are finished."}, false, false},
		{"PUT state, its answer lost", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "include_children": true, "reason": "Both are finished."}, true, false},
		{"PUT state, dry run", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "unlink_children": true, "dry_run": true}, false, false},
		{"PUT state, dry run, below the private child", http.MethodPut, apitest.IssueStatePath, map[string]any{"state": "done", "include_children": true, "dry_run": true}, false, true},
		{"PATCH", http.MethodPatch, patch, map[string]any{"status": "done", "include_children": true}, false, false},
		{"PATCH, dry run", http.MethodPatch, patch, map[string]any{"status": "done", "include_children": true, "dry_run": true}, false, false},
		{"status-change", http.MethodPost, change, map[string]any{"status": "done", "include_children": true}, false, false},
		{"status-change, dry run", http.MethodPost, change, map[string]any{"status": "done", "include_children": true, "dry_run": true}, false, false},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			parent := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
			const title = "Private child of a public parent"
			hidden := rig.Issue(t, apitest.PrivateTestProject, title, map[string]any{"parent": parent})
			above := parent
			if route.nested {
				above = hidden
			}
			child := rig.Issue(t, apitest.BrokerTestProject, "Public child", map[string]any{"parent": above})
			rig.MakePrivate(t)
			key := uuid.NewString()
			whole := func() *httptest.ResponseRecorder {
				return apitest.KeyedRequest(t, rig.Handler, route.method, route.path(parent), route.body, apitest.BrokerTestPerson, key)
			}
			first := whole()
			apitest.RequireTaken(t, "the person's own write", first, http.StatusOK)
			want := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, first)
			visible := slices.DeleteFunc(slices.Clone(want.Changed), func(entry core.StatusChangeEntryForTest) bool { return entry.Key == hidden })
			if len(want.Changed) != 3 || len(visible) != 2 {
				t.Fatalf("the person's own answer names %v, want the parent and both children", testserver.ChangedKeys(want.Changed))
			}
			if route.nested {
				below := slices.IndexFunc(visible, func(entry core.StatusChangeEntryForTest) bool { return entry.Key == child })
				if parent := visible[below].Parent; parent == nil || *parent != hidden {
					t.Fatalf("the person's own answer gives %s the parent %v, want %s", child, parent, hidden)
				}
				visible[below].Parent = nil
			}
			want.Changed = visible
			if route.lost {
				apitest.LoseAnswer(t, rig.Database, key)
				testserver.LapseRequestKeyLease(t, &testserver.KeyedRig{Database: rig.Database}, key)
			}

			request := rig.Caller.Presenting(t, route.method, route.path(parent), apitest.ScopedToken, route.body)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			scoped := rig.Serve(request)
			apitest.RequireTaken(t, "the repeat with a token for the public project", scoped, http.StatusOK)
			if scoped.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the request did not replay its kept answer: %s", scoped.Body)
			}
			if text := scoped.Body.String(); strings.Contains(text, hidden) || strings.Contains(text, title) {
				t.Errorf("the repeat names the private child: %s", text)
			}
			if got := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, scoped); !reflect.DeepEqual(got, want) {
				t.Errorf("the repeat = %+v, want the first answer without the private child, %+v", got, want)
			}
			if again := whole(); !route.lost && (again.Code != first.Code || again.Body.String() != first.Body.String()) {
				t.Errorf("the person's own repeat = %d %s, want the first answer whole", again.Code, again.Body)
			}
		})
	}
}

func TestARepeatedRefusalNamesNoIssueThatItsCallerMayNotSee(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, method, path string
		status             int
		code               string
	}{
		{"checks of the child, PUT state", http.MethodPut, "/api/v2/issues/%s/state", http.StatusConflict, apitest.CloseCheckNotPassing},
		{"checks of the child, status-change", http.MethodPost, "/api/v1/issues/%s/status-change", http.StatusConflict, apitest.CloseCheckNotPassing},
		{"authority over the child, PUT state", http.MethodPut, "/api/v2/issues/%s/state", http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED"},
		{"authority over the child, PATCH", http.MethodPatch, "/api/v2/issues/%s", http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.PrivateTestProject}})
			parent := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
			child := rig.Issue(t, apitest.PrivateTestProject, "Private child", map[string]any{"parent": parent, "labels": []string{"legion"}})
			apitest.SetIssueStatus(t, rig.Handler, child, "in_progress")
			token := apitest.NamingToken
			if row.code == apitest.CloseCheckNotPassing {
				token = ""
				apitest.CloseCheckDocument(t, rig.Handler, child, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
				apitest.CloseCheckStoredMerge(t, rig.Database, child)
			}
			rig.MakePrivate(t)
			body := map[string]any{"status": "done", "include_children": true}
			if row.method == http.MethodPut {
				body = map[string]any{"state": "done", "include_children": true}
			}
			path, key := fmt.Sprintf(row.path, parent), uuid.NewString()
			send := func(token string) *httptest.ResponseRecorder {
				if token == "" {
					return apitest.KeyedRequest(t, rig.Handler, row.method, path, body, apitest.BrokerTestPerson, key)
				}
				request := rig.Caller.Presenting(t, row.method, path, token, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			first := send(token)
			apitest.RequireTaken(t, "the first refusal", first, row.status)
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, first); refusal.Code != row.code || !strings.Contains(refusal.Error, child) {
				t.Fatalf("the first refusal = %s, want %s naming %s", first.Body, row.code, child)
			}

			scoped := send(apitest.ScopedToken)
			apitest.RequireTaken(t, "the repeat with a token for the public project", scoped, row.status)
			if scoped.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the request did not replay its kept refusal: %s", scoped.Body)
			}
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, scoped); refusal.Code != row.code || refusal.Error != "this request was refused because of an issue that you may not see." {
				t.Errorf("the repeat = %s, want %s and no word of the private child", scoped.Body, row.code)
			}
			if strings.Contains(scoped.Body.String(), child) {
				t.Errorf("the repeat names the private child: %s", scoped.Body)
			}
			if again := send(token); again.Code != first.Code || again.Body.String() != first.Body.String() {
				t.Errorf("the first caller's own repeat = %d %s, want the refusal whole", again.Code, again.Body)
			}
		})
	}
}

func TestKeptIssueReplyOmitsUnverifiedRelationships(t *testing.T) {
	t.Parallel()
	lost := &apitest.FailingStatement{Marker: "select k.key from unnest($1::text[]) with ordinality"}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: lost})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Public parent at the original write", map[string]any{"priority": 1})
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": parent})
	path := "/api/v1/issues/" + child
	key := uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPatch, path, apitest.ScopedToken, map[string]string{"title": "Renamed child"})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	initial := send()
	apitest.RequireTaken(t, "keep the original issue answer", initial, http.StatusOK)
	if !strings.Contains(initial.Body.String(), parent) {
		t.Fatalf("the original answer did not hold the public parent: %s", initial.Body)
	}
	rig.MakePrivate(t)
	before := lost.Failed.Load()
	replayed := send()
	if lost.Failed.Load() != before+1 {
		t.Fatalf("injected visibility lookup failures during replay: %d, want 1", lost.Failed.Load()-before)
	}
	if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("the request did not replay its kept answer: %s", replayed.Body)
	}
	apitest.RequireTaken(t, "replay the committed issue answer", replayed, http.StatusOK)
	issue := apitest.DecodeBody[model.Issue](t, replayed)
	if issue.Key != child || issue.Title != "Renamed child" || issue.ResolvedPriority == nil ||
		*issue.ResolvedPriority != 1 || issue.Parent != nil || issue.PriorityFrom != nil {
		t.Errorf("the kept reply lost the committed issue or named its unverified priority source or parent: %s", replayed.Body)
	}
}

func TestKeptConflictOmitsUnverifiedBlockers(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			lost := &apitest.FailingStatement{Marker: "select k.key from unnest($1::text[]) with ordinality"}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
				Tracer: lost, ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject},
			})
			parent := rig.Issue(t, apitest.BrokerTestProject, "Parent to close", nil)
			const title = "Open child whose access must be checked"
			child := rig.Issue(t, apitest.PrivateTestProject, title, map[string]any{"parent": parent})
			apitest.SetIssueStatus(t, rig.Handler, child, "in_progress")
			key := uuid.NewString()
			send := func() *httptest.ResponseRecorder {
				request := rig.Caller.Presenting(t, http.MethodPatch, "/api/"+version+"/issues/"+parent, apitest.ScopedToken, map[string]string{"status": "done"})
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			initial := send()
			apitest.RequireParentStatusConflict(t, "keep the original conflict", initial, child)
			if !strings.Contains(initial.Body.String(), "in_progress") {
				t.Fatalf("the original conflict did not carry the child's status: %s", initial.Body)
			}
			rig.MakePrivate(t)
			before := lost.Failed.Load()
			replayed := send()
			if lost.Failed.Load() != before+1 {
				t.Fatalf("injected visibility lookup failures during replay: %d, want 1", lost.Failed.Load()-before)
			}
			if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the request did not replay its kept refusal: %s", replayed.Body)
			}
			apitest.RequireTaken(t, "replay the kept conflict without unverified blockers", replayed, http.StatusConflict)
			got := apitest.DecodeBody[core.ParentStatusConflictBodyForTest](t, replayed)
			if got.Code != "PARENT_STATUS_CONFLICT" || len(got.Issues) != 0 {
				t.Errorf("the kept refusal lost its code or kept unverified blockers: %s", replayed.Body)
			}
			requireNoneOf(t, replayed, child, title, "in_progress")
			if version == "v2" {
				requireConflictProblem(t, "the original conflict", initial)
				requireConflictProblem(t, "the replayed conflict", replayed)
			}
		})
	}
}

func TestKeptParentStatusConflictDoesNotNameAPrivateChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, suffix, body, code string
	}{
		{"patch", http.MethodPatch, "", `{"status":"done"}`, "PARENT_STATUS_CONFLICT"},
		{"status change", http.MethodPost, "/status-change", `{"status":"done","dry_run":true}`, "PARENT_STATUS_CONFLICT"},
		{"foreign child", http.MethodPatch, "", `{"status":"done","refuse_open_foreign_children":true}`, "FOREIGN_CHILD_OPEN"},
	} {
		for _, kept := range []struct {
			name             string
			v2, earlierBuild bool
		}{
			{name: "v1"},
			{name: "v2", v2: true},
			{name: "v2 full problem", v2: true},
			{name: "v2 kept by an earlier build", v2: true, earlierBuild: true},
		} {
			t.Run(tc.name+" over "+kept.name, func(t *testing.T) {
				opts := testserver.TestServerOptions{}
				if tc.code == "PARENT_STATUS_CONFLICT" {
					opts.ParentStatusRuleProjects = []string{apitest.BrokerTestProject, apitest.PrivateTestProject}
				}
				rig := testserver.NewPrivateProjectRig(t, opts)
				visibleProject := apitest.BrokerTestProject
				if tc.code == "FOREIGN_CHILD_OPEN" {
					visibleProject = "OPEN"
					apitest.RequireTaken(t, "create the other public project",
						rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": visibleProject, "name": visibleProject}), http.StatusCreated)
				}
				parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
				visible := rig.Issue(t, visibleProject, "Visible open child", map[string]any{"parent": parent})
				const hiddenTitle = "Open child whose project closes"
				hidden := rig.Issue(t, apitest.PrivateTestProject, hiddenTitle, map[string]any{"parent": parent})
				apitest.SetIssueStatus(t, rig.Handler, hidden, "in_progress")
				method, path := tc.method, "/api/v1/issues/"+parent+tc.suffix
				if kept.v2 {
					method, path = http.MethodPatch, "/api/v2/issues/"+parent
				}
				insideKey, outsideKey := uuid.NewString(), uuid.NewString()
				inside := func() *httptest.ResponseRecorder {
					request := httptest.NewRequest(method, path, strings.NewReader(tc.body))
					request.Header = apitest.AsUser(apitest.BrokerTestPerson)
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set(contracts.IdempotencyKeyHeader, insideKey)
					return rig.Serve(request)
				}
				outside := func() *httptest.ResponseRecorder {
					request := rig.Caller.Presenting(t, method, path, apitest.ScopedToken, json.RawMessage(tc.body))
					request.Header.Set(contracts.IdempotencyKeyHeader, outsideKey)
					return rig.Serve(request)
				}
				checkConflict := func(response *httptest.ResponseRecorder, keys ...string) {
					t.Helper()
					apitest.RequireTaken(t, "parent status conflict", response, http.StatusConflict)
					answer := apitest.DecodeBody[core.ParentStatusConflictBodyForTest](t, response)
					if answer.Code != tc.code || len(answer.Issues) != len(keys) {
						t.Errorf("wrong conflict shape: %s", response.Body)
					}
					for _, key := range keys {
						if !slices.ContainsFunc(answer.Issues, func(issue core.ParentStatusConflictIssueForTest) bool { return issue.Key == key }) ||
							!strings.Contains(answer.Error, key) {
							t.Errorf("conflict lost the visible issue %s: %s", key, response.Body)
						}
					}
					if kept.v2 {
						requireConflictProblem(t, "the conflict", response)
					}
				}
				authorized, public := inside(), outside()
				checkConflict(authorized, hidden, visible)
				checkConflict(public, hidden, visible)
				if answer := apitest.DecodeBody[core.ParentStatusConflictBodyForTest](t, public); !strings.Contains(answer.Error, "in_progress") {
					t.Fatalf("the first scoped conflict did not carry the private-to-be detail: %s", public.Body)
				}
				if kept.earlierBuild {
					rig.UnmarkKeptRefusals(t, insideKey, outsideKey)
				} else if kept.name == "v2 full problem" {
					rig.KeepFullProblemRefusals(t, map[string][]byte{
						insideKey: authorized.Body.Bytes(), outsideKey: public.Body.Bytes(),
					})
				}
				rig.MakePrivate(t)
				apitest.RequireTaken(t, "read the hidden child after revocation",
					rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/issues/"+hidden, nil), http.StatusNotFound)
				fullReplay, scopedReplay := inside(), outside()
				for _, response := range []*httptest.ResponseRecorder{fullReplay, scopedReplay} {
					if response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
						t.Fatalf("the request did not replay its kept conflict: %s", response.Body)
					}
				}
				if fullReplay.Body.String() != authorized.Body.String() ||
					fullReplay.Header().Get("Content-Type") != authorized.Header().Get("Content-Type") {
					t.Errorf("the authorized conflict changed on replay: %s %s", fullReplay.Header().Get("Content-Type"), fullReplay.Body)
				}
				checkConflict(scopedReplay, visible)
				requireNoneOf(t, scopedReplay, hidden, hiddenTitle, "in_progress")
			})
		}
	}
}

func requireConflictProblem(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if got := response.Header().Get("Content-Type"); got != apirefusal.ProblemContentType {
		t.Errorf("%s is answered under %q, want %s: %s", what, got, apirefusal.ProblemContentType, response.Body)
	}
	if problem := apitest.DecodeBody[dispatchwire.Problem](t, response); problem.Detail != problem.Error {
		t.Errorf("%s has the detail %q, want its error %q: %s", what, problem.Detail, problem.Error, response.Body)
	}
}

func requireNoneOf(t *testing.T, response *httptest.ResponseRecorder, hidden ...string) {
	t.Helper()
	for _, text := range hidden {
		if strings.Contains(response.Body.String(), text) {
			t.Errorf("the replay discloses %q of the hidden child: %s", text, response.Body)
		}
	}
}

func TestKeptConflictMasksAnIssueNamedOnlyInItsReason(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible blocker", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private change subject", nil)
	rig.MakePrivate(t)
	conflict := core.ParentStatusConflictBodyForTest2((core.NewParentStatusConflictForTest(core.ParentStatusConflictFieldsForTest{Issues: []core.ParentStatusConflictIssueForTest{*core.NewParentStatusConflictIssueForTest(core.ParentStatusConflictIssueFieldsForTest{
		Key: visible, Title: "Visible blocker", Status: "done", Relation: core.RelationParentForTest, Of: hidden, Reason: "is done",
	})}})), "PARENT_STATUS_CONFLICT")
	original, err := json.Marshal(conflict)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conflict.Error, hidden) || conflict.Issues[0].Key == hidden {
		t.Fatal("the generated fixture must carry the hidden address only in its reason")
	}
	route := core.NewMountForTest(core.MountFieldsForTest{Route: core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Shape: core.RouteShapeForTest{
		Refusals: []core.RouteAnswerForTest{{Status: http.StatusConflict, Body: core.ParentStatusConflictBodyForTest{}}},
	}}})})
	ctx := context.WithValue(t.Context(), core.MountKeyForTest{}, route)
	for _, authorized := range []bool{true, false} {
		sees := []string{apitest.BrokerTestProject}
		if authorized {
			sees = append(sees, apitest.PrivateTestProject)
		}
		ctx := core.WithHeldViewerForTest(ctx, model.Viewer{Sees: sees, Open: true, AnyPrivate: true})
		got, changed, err := core.ProjectKeptIssueKeysForTest(ctx, rig.Database.Pool, http.StatusConflict, original)
		if err != nil {
			t.Fatal(err)
		}
		if authorized {
			if changed || string(got) != string(original) {
				t.Errorf("authorized replay changed: %s", got)
			}
		} else if !changed || strings.Contains(string(got), hidden) || !strings.Contains(string(got), visible) {
			t.Errorf("replay kept a hidden address in the reason or lost the visible blocker: %s", got)
		}
	}
}

func TestNearCopyCheckReadsConcealPrivateParent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Private parent", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Public child", map[string]any{"parent": parent})
	localParent := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
	localChild := rig.Issue(t, apitest.BrokerTestProject, "Another public child", map[string]any{"parent": localParent})
	rig.MakePrivate(t)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/v1/near-copy-checks?project=" + apitest.BrokerTestProject
			if version == "v2" {
				path = "/api/v2/projects/" + apitest.BrokerTestProject + "/near-copy-checks"
			}
			read := func(path string, authorized bool) *httptest.ResponseRecorder {
				t.Helper()
				var response *httptest.ResponseRecorder
				if authorized {
					response = rig.AsPerson(t, http.MethodGet, path, nil)
				} else {
					response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
				}
				apitest.RequireTaken(t, path, response, http.StatusOK)
				return response
			}
			for _, authorized := range []bool{true, false} {
				response := read(path, authorized)
				var rows []model.NearCopyCheck
				if version == "v1" {
					rows = apitest.DecodeBody[model.NearCopyChecksPage](t, response).Checks
				} else {
					rows = apitest.DecodeBody[core.PageForTest[model.NearCopyCheck]](t, response).Items
				}
				for _, want := range []struct {
					issue, parent string
					visible       bool
				}{
					{child, parent, authorized},
					{localChild, localParent, true},
				} {
					at := slices.IndexFunc(rows, func(row model.NearCopyCheck) bool { return row.Issue != nil && *row.Issue == want.issue })
					if at < 0 {
						t.Fatalf("missing the visible issue's check for %s: %s", want.issue, response.Body)
					}
					item := read("/api/"+version+"/near-copy-checks/"+rows[at].ID, authorized)
					for _, row := range []model.NearCopyCheck{rows[at], apitest.DecodeBody[model.NearCopyCheck](t, item)} {
						if row.Issue == nil || *row.Issue != want.issue ||
							want.visible && (row.Parent == nil || *row.Parent != want.parent) ||
							!want.visible && row.Parent != nil {
							t.Errorf("wrong check for %s (authorized=%t): issue=%v parent=%v",
								want.issue, authorized, row.Issue, row.Parent)
						}
					}
				}
			}
		})
	}
}

type ownAnswers struct{ seen, hidden string }

func seedOwnAnswers(t *testing.T, f *testserver.SightFixture, login string) ownAnswers {
	t.Helper()
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, login, "full", "")
	child := apitest.CreatedIssue(t, "file SEEN's issue under HIDDEN's", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightSeen, "title": "Under another", "parent": f.Hidden.Issue, "force": true})).Key
	answer := func(issue string) string {
		asked := f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?", "asked_of": login})
		apitest.RequireTaken(t, "ask "+login, asked, http.StatusCreated)
		ask := apitest.DecodeBody[model.Ask](t, asked).ID
		apitest.RequireTaken(t, login+" answers", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
			map[string]any{"text": "This way."}, login), http.StatusOK)
		return ask
	}
	answers := ownAnswers{seen: answer(child), hidden: answer(f.Hidden.Issue)}
	f.WalkMarkers = append(f.WalkMarkers, answers.hidden)
	return answers
}

func TestAPersonsOwnAnswersOnV2LeaveOutAPrivateProject(t *testing.T) {
	t.Parallel()
	answers := map[string]ownAnswers{}
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *testserver.SightFixture) {
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			answers[login] = seedOwnAnswers(t, f, login)
		}
	})
	type page struct {
		Items []struct {
			AskID string `json:"ask_id"`
			Root  string `json:"root"`
		}
		Total int
	}
	read := func(login, query string) (page, string) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/me/answers"+query, nil, login)
		apitest.RequireTaken(t, query+" as "+login, response, http.StatusOK)
		return apitest.DecodeBody[page](t, response), response.Body.String()
	}
	require := func(login, query string, total int, want ...string) {
		t.Helper()
		listed, body := read(login, query)
		var got []string
		for _, item := range listed.Items {
			got = append(got, item.AskID)
		}
		if !slices.Equal(got, want) || listed.Total != total {
			t.Errorf("%s as %s: asks %v of %d, want %v of %d: %s", query, login, got, listed.Total, want, total, body)
		}
	}
	outsider, control := answers[apitest.SightOutsider], answers[apitest.SightControl]
	require(apitest.SightOutsider, "", 1, outsider.seen)
	require(apitest.SightOutsider, "?limit=1&offset=1", 1)
	require(apitest.SightOutsider, "?project="+apitest.SightHidden, 0)
	require(apitest.SightControl, "", 2, control.hidden, control.seen)
	require(apitest.SightControl, "?limit=1&offset=2", 2)
	require(apitest.SightControl, "?root="+f.Hidden.Issue, 2, control.hidden, control.seen)

	_, hidden := read(apitest.SightOutsider, "?root="+f.Hidden.Issue)
	if _, unknown := read(apitest.SightOutsider, "?root="+apitest.SightHidden+"-1999999999"); hidden != unknown {
		t.Errorf("root= of HIDDEN's issue as %s: %s, and of one nobody holds: %s", apitest.SightOutsider, hidden, unknown)
	}
	for login, root := range map[string]string{apitest.SightOutsider: "", apitest.SightControl: f.Hidden.Issue} {
		if listed, body := read(login, "?project="+apitest.SightSeen); len(listed.Items) != 1 || listed.Items[0].Root != root {
			t.Errorf("SEEN's answer as %s: %s, want the root %q", login, body, root)
		}
	}
}

type ownReviews struct{ seen, byParent, hidden string }

func seedOwnReviews(t *testing.T, f *testserver.SightFixture, login string) ownReviews {
	t.Helper()
	filed := func(project string) model.Issue {
		return apitest.CreatedIssue(t, "file an issue of "+project+" under HIDDEN's", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "Reviewed by " + login, "spec": "# Reviewed\n", "parent": f.Hidden.Issue, "assignee": login, "force": true,
		}))
	}
	seen, hidden := filed(apitest.SightSeen), filed(apitest.SightHidden)
	reviews := ownReviews{
		seen:   apitest.ReviewDocument(t, f.Rig.Handler, seen.PrimaryArtifactID, login, "approved", "").ID,
		hidden: apitest.ReviewDocument(t, f.Rig.Handler, hidden.PrimaryArtifactID, login, "approved", "").ID,
	}
	if err := f.Rig.Database.Pool.QueryRow(t.Context(), `
		insert into artifact_reviews (artifact_id, version, state, kind, actor, parent_issue_key)
		values ($1, 1, 'approved', 'parent_owner', '{"kind":"session","id":"ses-parent-architect"}', $2) returning id::text`,
		seen.PrimaryArtifactID, f.Hidden.Issue).Scan(&reviews.byParent); err != nil {
		t.Fatalf("store the approval of HIDDEN's architect: %v", err)
	}
	f.WalkMarkers = append(f.WalkMarkers, reviews.hidden)
	return reviews
}

func TestAPersonsOwnReviewsOnV2LeaveOutAPrivateProject(t *testing.T) {
	t.Parallel()
	reviews := map[string]ownReviews{}
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *testserver.SightFixture) {
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, login, "full", "")
			reviews[login] = seedOwnReviews(t, f, login)
		}
	})
	read := func(login, query string) (core.PageForTest[core.MyReviewRead], string) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/me/reviews"+query, nil, login)
		apitest.RequireTaken(t, query+" as "+login, response, http.StatusOK)
		return apitest.DecodeBody[core.PageForTest[core.MyReviewRead]](t, response), response.Body.String()
	}
	require := func(login, query string, total int, want ...string) {
		t.Helper()
		listed, body := read(login, query)
		var got []string
		for _, item := range listed.Items {
			got = append(got, item.ID)
		}
		if !slices.Equal(got, want) || listed.Total != total {
			t.Errorf("%s as %s: reviews %v of %d, want %v of %d: %s", query, login, got, listed.Total, want, total, body)
		}
	}
	outsider, control := reviews[apitest.SightOutsider], reviews[apitest.SightControl]
	require(apitest.SightOutsider, "", 2, outsider.byParent, outsider.seen)
	require(apitest.SightOutsider, "?limit=1&offset=2", 2)
	require(apitest.SightOutsider, "?project="+apitest.SightHidden, 0)
	require(apitest.SightControl, "", 3, control.byParent, control.hidden, control.seen)
	require(apitest.SightControl, "?limit=1&offset=3", 3)
	require(apitest.SightControl, "?root="+f.Hidden.Issue, 3, control.byParent, control.hidden, control.seen)

	_, hidden := read(apitest.SightOutsider, "?root="+f.Hidden.Issue)
	if _, unknown := read(apitest.SightOutsider, "?root="+apitest.SightHidden+"-1999999999"); hidden != unknown {
		t.Errorf("root= of HIDDEN's issue as %s: %s, and of one nobody holds: %s", apitest.SightOutsider, hidden, unknown)
	}
	for login, above := range map[string]string{apitest.SightOutsider: "", apitest.SightControl: f.Hidden.Issue} {
		listed, body := read(login, "?project="+apitest.SightSeen)
		if len(listed.Items) != 2 {
			t.Fatalf("SEEN's reviews as %s: %s, want 2", login, body)
		}
		var parent string
		if named := listed.Items[0].ParentIssueKey; named != nil {
			parent = *named
		}
		if parent != above || listed.Items[0].Root != above || listed.Items[1].Root != above {
			t.Errorf("SEEN's reviews as %s: %s, want the parent and the root %q", login, body, above)
		}
	}
}
