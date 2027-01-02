//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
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
			assertParentOnly := func(response *httptest.ResponseRecorder, want ...string) {
				t.Helper()
				apitest.RequireTaken(t, "read the parent's visible activity", response, http.StatusOK)
				var items []model.Event
				if v2 {
					page := apitest.DecodeBody[core.PageForTest[model.Event]](t, response)
					items = page.Items
					if page.Total != 4 {
						t.Errorf("parent-only activity total = %d; want 4, each event of the hidden child among them", page.Total)
					}
				} else {
					items = apitest.DecodeBody[[]model.Event](t, response)
				}
				var kinds []string
				for _, item := range items {
					kinds = append(kinds, item.Type)
				}
				if !slices.Equal(kinds, want) || strings.Contains(response.Body.String(), child) || strings.Contains(response.Body.String(), `"in_progress"`) {
					t.Errorf("parent-only activity reader got %s; want %v and nothing of the child", response.Body, want)
				}
			}
			const withheld = contracts.DispatchWithheldEvent
			assertParentOnly(rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil), "issue.created", withheld, withheld, withheld)
			assertParentOnly(conditional, "issue.created", withheld, withheld, withheld)
			sort := "?order=desc"
			if v2 {
				sort = "?sort=-seq"
			}
			assertParentOnly(rig.Send(t, apitest.ScopedToken, http.MethodGet, path+sort+"&limit=1", nil), withheld)
		})
	}
	batch := "/api/v2/events/pages?issue=" + parent + "&events_limit=1"
	inside := rig.AsPerson(t, http.MethodGet, batch, nil)
	if inside.Code != http.StatusOK || !strings.Contains(inside.Body.String(), `"child.removed"`) {
		t.Fatalf("latest activity of the parent for the authorized reader: %d %s", inside.Code, inside.Body)
	}
	outside := rig.Send(t, apitest.ScopedToken, http.MethodGet, batch, nil)
	if outside.Code != http.StatusOK || !strings.Contains(outside.Body.String(), `"`+contracts.DispatchWithheldEvent+`"`) || strings.Contains(outside.Body.String(), "child.") {
		t.Errorf("latest activity in the projected page: got %d %s, want a row that tells nothing of the child", outside.Code, outside.Body)
	}
}

func TestAParentSubscriptionRespectsTheChildsProject(t *testing.T) {
	t.Parallel()
	published := &apitest.RecordingOutboxPublisher{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{OutboxPublisher: published, Relay: true})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent issue", nil)
	nextParent := rig.Issue(t, apitest.BrokerTestProject, "Another parent issue", nil)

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
	for _, private := range []bool{false, true} {
		while := "while every project is public"
		if private {
			while = "while the child's project is private"
			rig.MakePrivate(t)
		}
		child := rig.Issue(t, apitest.PrivateTestProject, "Child issue", map[string]any{"parent": parent})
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
			t.Run(while+"/"+row.name, func(t *testing.T) {
				if private {
					row.want = nil
				}
				head := apitest.EventHead(t, rig.Database)
				apitest.RequireTaken(t, row.name, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, row.write), http.StatusOK)
				awaitEventsPublished(t, rig.Database, head)
				handed := handedAfter(t, head)
				var want []string
				for issue, kind := range row.want {
					want = append(want, contracts.DispatchIssueSubject(apitest.BrokerTestProject, issue, kind))
				}
				slices.Sort(want)
				if got := slices.Sorted(maps.Keys(handed)); !slices.Equal(got, want) {
					t.Fatalf("the outbox handed child events of the write on %v, want them on %v alone", got, want)
				}
				for issue, kind := range row.want {
					subject := contracts.DispatchIssueSubject(apitest.BrokerTestProject, issue, kind)
					if len(handed[subject]) != 1 {
						t.Fatalf("the outbox handed %d copies of %s's %s on %s, want one", len(handed[subject]), issue, kind, subject)
					}
					item := handed[subject][0]
					var event childEvent
					if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
						t.Fatalf("decode the envelope handed on %s: %v", subject, err)
					}
					if item.EventID != fmt.Sprintf("dispatch-%d", event.ID) || item.DedupeKey != item.EventID || item.Source != "dispatch" ||
						event.Type != kind || event.IssueKey != issue || event.Project != apitest.BrokerTestProject || event.Payload.ChildKey != child || event.Payload.To != row.status {
						t.Errorf("the copy on %s is event %s (dedupe key %s, source %s) carrying %s; want the one event of %s's %s from dispatch, project %s, naming the child %s with status %q",
							subject, item.EventID, item.DedupeKey, item.Source, item.Payload, issue, kind, apitest.BrokerTestProject, child, row.status)
					}
				}
			})
		}
	}
}

func awaitEventsPublished(t *testing.T, database *store.Store, head int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the outbox to record every event after %d as published (the count still unpublished)", head), func() (int64, bool) {
		unpublished := apitest.CountRows(t, database, `select count(*) from event_delivery where id > $1 and published_at is null`, head)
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
	for _, private := range []bool{false, true} {
		if private {
			rig.MakePrivate(t)
		}
		head := apitest.EventHead(t, rig.Database)
		issue := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with relationships", map[string]any{
			"parent": parent, "blocked_by": []string{blocker, public},
			"spec": fmt.Sprintf("See %s and %s.\n", cited, public),
		})
		awaitEventsPublished(t, rig.Database, head)
		handed := map[string]contracts.Envelope{}
		published.Mu.Lock()
		for _, item := range published.Items {
			if _, seen := handed[item.Topic]; !seen {
				handed[item.Topic] = item
			}
		}
		published.Mu.Unlock()
		subject := contracts.DispatchIssueSubject(apitest.BrokerTestProject, issue, "issue.created")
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
			if row.found == private {
				t.Errorf("%s on %s names an issue of the other project: %t, want %t", row.field, subject, row.found, !private)
			}
		}
		if !slices.Contains(data.BlockedBy, public) || !slices.Contains(data.Needs, public) || !apitest.NamesReference(data.ReferencesChanged, "issue", public) {
			t.Errorf("public relationships missing: %s", raw)
		}
	}
}

const listenerFrames = "packages/envoy/cmd/listener/testdata/dispatch-frames.json"

func comparableEvent(t *testing.T, event string) string {
	t.Helper()
	var members map[string]any
	if err := json.Unmarshal([]byte(event), &members); err != nil {
		t.Fatalf("decode the event %s: %v", event, err)
	}
	payload, _ := members["payload"].(map[string]any)
	if last, held := payload["last_seq"]; held && last != members["seq"] {
		t.Errorf("the event has the sequence number %v, and its issue's last is %v: %s", members["seq"], last, event)
	}
	for _, given := range []struct {
		object map[string]any
		names  []string
	}{
		{members, []string{"id", "seq", "created_at"}},
		{payload, []string{"created_at", "updated_at", "closed_at", "primary_artifact_id", "last_seq", "rank_revision"}},
	} {
		for _, name := range given.names {
			if value := given.object[name]; value != nil && value != "" {
				given.object[name] = "differs on each run"
			}
		}
	}
	encoded, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func requireListenerFrame(t *testing.T, published contracts.Envelope, name string, renamed *strings.Replacer) {
	t.Helper()
	var kept struct {
		Frames map[string]string `json:"frames"`
	}
	var frame contracts.Envelope
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), listenerFrames))
	if err == nil {
		err = json.Unmarshal(data, &kept)
	}
	if err == nil {
		err = json.Unmarshal([]byte(kept.Frames[name]), &frame)
	}
	if err != nil {
		t.Fatalf("read the frame %q of %s: %v", name, listenerFrames, err)
	}
	if got, want := comparableEvent(t, renamed.Replace(published.Payload)), comparableEvent(t, frame.Payload); got != want {
		t.Errorf("the copy on %s is not the event of the frame %q, which the listener's test of the same name reads:\n got %s\nwant %s\nIf Dispatch is right, correct the frame in listener_fixtures_test.go or listener_fixture_events_test.go of packages/envoy/internal/dispatch/envoy, and run that package's TestTheListenersDispatchFramesAreWhatDispatchWrites with -update.",
			published.Topic, name, got, want)
	}
}

func TestPublicTaskWakeSubscriptionConcealsThePrivateActor(t *testing.T) {
	t.Parallel()
	published := &apitest.RecordingOutboxPublisher{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{OutboxPublisher: published, Relay: true})
	source := rig.Issue(t, apitest.BrokerTestProject, "Public source for a private team", nil)
	const kind = "workflow.task.changed"
	private := apitest.PrivateTestProject
	actor := model.Actor{Kind: "session", ID: "legion-daemon:" + private, Project: &private, Proven: true,
		Act: &model.ActorAct{Session: "legion-daemon:" + private, SessionProven: true}}
	subject := contracts.DispatchIssueSubject(apitest.BrokerTestProject, source, kind)
	wake := func() (contracts.Envelope, model.Actor) {
		t.Helper()
		head := apitest.EventHead(t, rig.Database)
		ctx := t.Context()
		tx, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		event, err := rig.Deps.Events.Append(ctx, tx, model.Event{Type: kind, IssueKey: &source, Actor: actor, Payload: report.TaskChanged{Task: "default/work"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		awaitEventsPublished(t, rig.Database, head)
		published.Mu.Lock()
		defer published.Mu.Unlock()
		at := slices.IndexFunc(published.Items, func(item contracts.Envelope) bool {
			return item.Topic == subject && item.EventID == fmt.Sprintf("dispatch-%d", event.ID)
		})
		if at < 0 || published.Items[at].Source != "dispatch" {
			t.Fatalf("the outbox handed no task wake from dispatch on %s: %+v", subject, published.Items)
		}
		raw := published.Items[at].Payload
		var seen struct {
			ID       int64             `json:"id"`
			Type     string            `json:"type"`
			IssueKey string            `json:"issue_key"`
			Project  string            `json:"project"`
			Actor    model.Actor       `json:"actor"`
			Payload  map[string]string `json:"payload"`
		}
		if err := json.Unmarshal([]byte(raw), &seen); err != nil || seen.ID != event.ID || seen.Type != kind || seen.IssueKey != source || seen.Project != apitest.BrokerTestProject || seen.Payload["task"] != "default/work" {
			t.Fatalf("the copy on %s lost the exact visible source wake: %s, %v", subject, raw, err)
		}
		return published.Items[at], seen.Actor
	}
	whole, author := wake()
	if author.Kind != actor.Kind || author.ID != actor.ID || !author.Proven || author.Project == nil || *author.Project != private ||
		author.Act == nil || author.Act.Session != actor.Act.Session || !author.Act.SessionProven {
		t.Errorf("while every project is public, the copy on %s lost the original actor, which the listener conceals from a limited subscriber: %s", subject, whole.Payload)
	}
	requireListenerFrame(t, whole, kind+" on ALPHA-1, by PRIV's daemon", strings.NewReplacer(source, "ALPHA-1", apitest.BrokerTestProject, "ALPHA"))

	rig.MakePrivate(t)
	if short, author := wake(); !reflect.DeepEqual(author, model.Actor{Kind: "system", ID: "dispatch"}) {
		t.Errorf("the copy on %s names the author %+v, an agent of a private project, want Dispatch itself: %s", subject, author, short.Payload)
	}
}

func TestASessionReceivesAReasonOnlyWithAccessToTheIssueItWasGivenOn(t *testing.T) {
	t.Parallel()
	const reason = "The words of this reason belong to one issue."
	published := &apitest.RecordingOutboxPublisher{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{OutboxPublisher: published, Relay: true})
	for _, private := range []bool{false, true} {
		if private {
			rig.MakePrivate(t)
		}
		parent := rig.Issue(t, apitest.PrivateTestProject, "Private parent", nil)
		child := rig.Issue(t, apitest.BrokerTestProject, "Public child", map[string]any{"parent": parent})
		head := apitest.EventHead(t, rig.Database)
		apitest.RequireTaken(t, "close the parent and its child with a reason", rig.AsPerson(t, http.MethodPut, "/api/v2/issues/"+parent+"/state",
			map[string]any{"state": "done", "reason": reason, "include_children": true}), http.StatusOK)
		awaitEventsPublished(t, rig.Database, head)
		published.Mu.Lock()
		items := slices.Clone(published.Items)
		published.Mu.Unlock()
		for _, kind := range []string{"issue.closed", "issue.updated"} {
			var id int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `select min(id) from events where issue_key = $1 and type = $2 and id > $3`, child, kind, head).Scan(&id); err != nil {
				t.Fatalf("read the id of the child's %s: %v", kind, err)
			}
			subject := contracts.DispatchIssueSubject(apitest.BrokerTestProject, child, kind)
			at := slices.IndexFunc(items, func(item contracts.Envelope) bool { return item.Topic == subject })
			if at < 0 || items[at].Source != "dispatch" {
				t.Fatalf("the outbox handed no %s of the child from dispatch on %s: %+v", kind, subject, items)
			}
			var event struct {
				ID      int64
				Type    string
				Payload model.IssueEventPayload
			}
			if err := json.Unmarshal([]byte(items[at].Payload), &event); err != nil {
				t.Fatalf("decode the child's event on %s: %v", subject, err)
			}
			payload := event.Payload
			if event.Type != kind || payload.Key != child || payload.Status != "done" {
				t.Errorf("the copy on %s does not carry the child's own move: %s", subject, items[at].Payload)
			}
			if event.ID != id || items[at].EventID != fmt.Sprintf("dispatch-%d", id) {
				t.Errorf("the copy on %s is the event %d in the envelope %s, want the child's event %d", subject, event.ID, items[at].EventID, id)
			}
			if private {
				if told := items[at].Payload; payload.Reason != nil || payload.Cause != nil || strings.Contains(told, reason) || strings.Contains(told, parent) {
					t.Errorf("the copy on %s tells of the issue of a private project that the reason was given on: %s", subject, told)
				}
				continue
			}
			if payload.Reason == nil || *payload.Reason != reason || payload.Cause == nil ||
				*payload.Cause != (model.IssueEventCause{Kind: model.IssueEventCauseStatus, Issue: parent}) {
				t.Errorf("the copy on %s lost the reason or its issue, which the listener conceals from a limited subscriber: %s", subject, items[at].Payload)
			}
			requireListenerFrame(t, items[at], kind+" on ALPHA-1, closed for a reason with its parent PRIV-2",
				strings.NewReplacer(child, "ALPHA-1", parent, "PRIV-2", apitest.BrokerTestProject, "ALPHA"))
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

func TestNearCopyCheckReadsConcealPrivateParent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Private parent", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Public child", map[string]any{"parent": parent})
	localParent := rig.Issue(t, apitest.BrokerTestProject, "Public parent", nil)
	localChild := rig.Issue(t, apitest.BrokerTestProject, "Another public child", map[string]any{"parent": localParent})
	rig.MakePrivate(t)

	path := "/api/v2/projects/" + apitest.BrokerTestProject + "/near-copy-checks"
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
		rows := apitest.DecodeBody[core.PageForTest[model.NearCopyCheck]](t, response).Items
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
			byID := apitest.DecodeBody[model.NearCopyCheck](t, read("/api/v2/near-copy-checks/"+rows[at].ID, authorized))
			for _, row := range []model.NearCopyCheck{rows[at], byID} {
				if row.Issue == nil || *row.Issue != want.issue ||
					want.visible && (row.Parent == nil || *row.Parent != want.parent) ||
					!want.visible && row.Parent != nil {
					t.Errorf("wrong check for %s (authorized=%t): issue=%v parent=%v",
						want.issue, authorized, row.Issue, row.Parent)
				}
			}
		}
	}
}

type ownAnswers struct{ seenIssue, seen, hidden string }

func seedOwnAnswers(t *testing.T, f *routedrives.SightFixture, login string) ownAnswers {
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
	answers := ownAnswers{seenIssue: child, seen: answer(child), hidden: answer(f.Hidden.Issue)}
	f.WalkMarkers = append(f.WalkMarkers, answers.hidden)
	return answers
}

func TestAPersonsOwnAnswersOnV2LeaveOutAPrivateProject(t *testing.T) {
	t.Parallel()
	answers := map[string]ownAnswers{}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *routedrives.SightFixture) {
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
	for login, root := range map[string]string{apitest.SightOutsider: outsider.seenIssue, apitest.SightControl: f.Hidden.Issue} {
		if listed, body := read(login, "?project="+apitest.SightSeen); len(listed.Items) != 1 || listed.Items[0].Root != root {
			t.Errorf("SEEN's answer as %s: %s, want the root %q", login, body, root)
		}
	}
}

type ownReviews struct{ issue, seen, byParent, hidden string }

var hiddenArchitect = model.Actor{Kind: "session", ID: apitest.SightHiddenSession, Project: new(apitest.SightHidden)}

func seedOwnReviews(t *testing.T, f *routedrives.SightFixture, login string) ownReviews {
	t.Helper()
	filed := func(project string) model.Issue {
		return apitest.CreatedIssue(t, "file an issue of "+project+" under HIDDEN's", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "Reviewed by " + login, "spec": "# Reviewed\n", "parent": f.Hidden.Issue, "assignee": login, "force": true,
		}))
	}
	seen, hidden := filed(apitest.SightSeen), filed(apitest.SightHidden)
	reviews := ownReviews{
		issue:  seen.Key,
		seen:   apitest.ReviewDocument(t, f.Rig.Handler, seen.PrimaryArtifactID, login, "approved", "").ID,
		hidden: apitest.ReviewDocument(t, f.Rig.Handler, hidden.PrimaryArtifactID, login, "approved", "").ID,
	}
	apitest.SeedExec(t, f.Rig.Database, "place HIDDEN's architect in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		hiddenArchitect.ID, apitest.SightHidden)
	if err := f.Rig.Database.Pool.QueryRow(t.Context(), `
		insert into artifact_reviews (artifact_id, version, state, kind, actor, parent_issue_key)
		values ($1, 1, 'approved', 'parent_owner', $3, $2) returning id::text`,
		seen.PrimaryArtifactID, f.Seen.Issue, hiddenArchitect).Scan(&reviews.byParent); err != nil {
		t.Fatalf("store the approval of HIDDEN's architect: %v", err)
	}
	f.WalkMarkers = append(f.WalkMarkers, reviews.hidden)
	return reviews
}

func TestAPersonsOwnReviewsOnV2LeaveOutAPrivateProject(t *testing.T) {
	t.Parallel()
	reviews := map[string]ownReviews{}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *routedrives.SightFixture) {
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, login, "full", "")
			reviews[login] = seedOwnReviews(t, f, login)
		}
	})
	read := func(login, query string) (core.PageForTest[documents.MyReviewRead], string) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/me/reviews"+query, nil, login)
		apitest.RequireTaken(t, query+" as "+login, response, http.StatusOK)
		return apitest.DecodeBody[core.PageForTest[documents.MyReviewRead]](t, response), response.Body.String()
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
	require(apitest.SightOutsider, "?root="+f.Hidden.Issue, 0)
	require(apitest.SightControl, "", 3, control.byParent, control.hidden, control.seen)
	require(apitest.SightControl, "?limit=1&offset=3", 3)
	require(apitest.SightControl, "?root="+f.Hidden.Issue, 3, control.byParent, control.hidden, control.seen)

	_, hidden := read(apitest.SightOutsider, "?root="+f.Hidden.Issue)
	if _, unknown := read(apitest.SightOutsider, "?root="+apitest.SightHidden+"-1999999999"); hidden != unknown {
		t.Errorf("root= of HIDDEN's issue as %s: %s, and of one nobody holds: %s", apitest.SightOutsider, hidden, unknown)
	}
	for _, want := range []struct {
		login, root string
		approver    model.Actor
	}{
		{apitest.SightOutsider, outsider.issue, model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}},
		{apitest.SightControl, f.Hidden.Issue, hiddenArchitect},
	} {
		listed, body := read(want.login, "?project="+apitest.SightSeen)
		if len(listed.Items) != 2 {
			t.Fatalf("SEEN's reviews as %s: %s, want 2", want.login, body)
		}
		if listed.Items[0].Root != want.root || listed.Items[1].Root != want.root {
			t.Errorf("SEEN's reviews as %s: %s, want the root %q", want.login, body, want.root)
		}
		if got := listed.Items[0].Actor; !reflect.DeepEqual(got, want.approver) {
			t.Errorf("SEEN's approval by HIDDEN's architect names %+v as %s, want %+v: %s", got, want.login, want.approver, body)
		}
	}
}

func TestAPersonsOwnReviewsNameNoParentOrArchitectTheyMayNotRead(t *testing.T) {
	t.Parallel()
	reviews := map[string]ownReviews{}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *routedrives.SightFixture) {
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, login, "full", "")
			reviews[login] = seedOwnReviews(t, f, login)
			apitest.SeedExec(t, f.Rig.Database, "hang the approval of HIDDEN's architect on HIDDEN's issue",
				`update artifact_reviews set parent_issue_key = $2 where id::text = $1`, reviews[login].byParent, f.Hidden.Issue)
		}
	})
	outsider, control := reviews[apitest.SightOutsider], reviews[apitest.SightControl]
	for _, path := range []string{"/api/v1/me/reviews", "/api/v2/me/reviews"} {
		for _, want := range []struct {
			login, root string
			ids         []string
			parent      *string
			approver    model.Actor
		}{
			{apitest.SightOutsider, outsider.issue, []string{outsider.byParent, outsider.seen}, nil,
				model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}},
			{apitest.SightControl, f.Hidden.Issue, []string{control.byParent, control.hidden, control.seen}, &f.Hidden.Issue, hiddenArchitect},
		} {
			response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, want.login)
			apitest.RequireTaken(t, path+" as "+want.login, response, http.StatusOK)
			listed := apitest.DecodeBody[struct {
				Rows, Items []documents.MyReviewRead
				Total       int
			}](t, response)
			var ids []string
			rows := append(listed.Rows, listed.Items...)
			for _, row := range rows {
				ids = append(ids, row.ID)
			}
			if !slices.Equal(ids, want.ids) || listed.Total != len(want.ids) {
				t.Errorf("%s as %s: reviews %v of %d, want %v", path, want.login, ids, listed.Total, want.ids)
			}
			at := slices.Index(ids, want.ids[0])
			if at < 0 {
				t.Fatalf("%s as %s leaves out the approval of SEEN's document: %s", path, want.login, response.Body.String())
			}
			approval := rows[at]
			if approval.Root != want.root || !reflect.DeepEqual(approval.ParentIssueKey, want.parent) || !reflect.DeepEqual(approval.Actor, want.approver) {
				t.Errorf("%s as %s: %s, want the approval of SEEN's document with the root %q, the parent %v and the actor %+v",
					path, want.login, response.Body.String(), want.root, want.parent, want.approver)
			}
		}
	}
}

func TestTheRootOfAPersonsOwnAnswersAndReviewsStopsAtAnIssueTheyMayNotRead(t *testing.T) {
	t.Parallel()
	const owner, outsider = apitest.BrokerTestPerson, apitest.SightOutsider
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	under := func(parent string) map[string]any {
		return map[string]any{"parent": parent, "spec": "# Spec\n\nA passage."}
	}
	top := rig.Issue(t, apitest.BrokerTestProject, "Over a hidden issue", map[string]any{"spec": "# Spec\n\nA passage."})
	middle := rig.Issue(t, apitest.PrivateTestProject, "Hidden between two", under(top))
	below := rig.Issue(t, apitest.BrokerTestProject, "Under the hidden issue", under(middle))
	lowest := rig.Issue(t, apitest.BrokerTestProject, "Lowest", under(below))
	hiddenTop := rig.Issue(t, apitest.PrivateTestProject, "Hidden over all", nil)
	second := rig.Issue(t, apitest.BrokerTestProject, "Under the hidden top", under(hiddenTop))
	third := rig.Issue(t, apitest.BrokerTestProject, "Lowest under the hidden top", under(second))
	for _, login := range []string{owner, outsider} {
		for _, issue := range []string{top, below, lowest, second, third} {
			asked := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?", "asked_of": login})
			apitest.RequireTaken(t, "ask "+login, asked, http.StatusCreated)
			apitest.RequireTaken(t, login+" answers", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
				"/api/v1/asks/"+apitest.DecodeBody[model.Ask](t, asked).ID+"/answer", map[string]any{"text": "This way."}, login), http.StatusOK)
			var spec string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1`, issue).Scan(&spec); err != nil {
				t.Fatalf("find the spec of %s: %v", issue, err)
			}
			apitest.RequireTaken(t, login+" reviews", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
				"/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, login), http.StatusCreated)
		}
	}
	rig.MakePrivate(t)

	for _, tc := range []struct {
		name, login, root string
		want              map[string]string
	}{
		{"the outsider, every answer", outsider, "", map[string]string{top: top, below: below, lowest: below, second: second, third: second}},
		{"the outsider, under the issue over the hidden one", outsider, top, map[string]string{top: top}},
		{"the outsider, under the hidden issue", outsider, middle, map[string]string{}},
		{"the outsider, under the issue below the hidden one", outsider, below, map[string]string{below: below, lowest: below}},
		{"the outsider, under the lowest issue", outsider, lowest, map[string]string{lowest: below}},
		{"the outsider, under the hidden top", outsider, hiddenTop, map[string]string{}},
		{"the owner, every answer", owner, "", map[string]string{top: top, below: top, lowest: top, second: hiddenTop, third: hiddenTop}},
		{"the owner, under the top", owner, top, map[string]string{top: top, below: top, lowest: top}},
		{"the owner, under the private issue", owner, middle, map[string]string{below: top, lowest: top}},
		{"the owner, under the private top", owner, hiddenTop, map[string]string{second: hiddenTop, third: hiddenTop}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, target := range []string{"/api/v2/me/answers", "/api/v1/me/answers", "/api/v1/me/reviews", "/api/v2/me/reviews"} {
				if tc.root != "" {
					target += "?root=" + tc.root
				}
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, tc.login)
				apitest.RequireTaken(t, "GET "+target, response, http.StatusOK)
				type row struct {
					Owner     struct{ Issue struct{ Key string } }
					Ref, Root string
				}
				listed := apitest.DecodeBody[struct {
					Items, Rows []row
					Total       int
				}](t, response)
				rows, roots := append(listed.Items, listed.Rows...), map[string]string{}
				for _, row := range rows {
					key := row.Owner.Issue.Key
					if key == "" {
						key, _, _ = strings.Cut(strings.TrimPrefix(row.Ref, "dispatch://"), "/")
					}
					roots[key] = row.Root
				}
				if !maps.Equal(roots, tc.want) || listed.Total != len(tc.want) || len(rows) != len(tc.want) {
					t.Errorf("GET %s: the root of each issue: %v of %d, want %v of %d", target, roots, listed.Total, tc.want, len(tc.want))
				}
			}
		})
	}
}

type askUnderAPrivateIssue struct{ Seen, Hidden, Child string }

func asksUnderAPrivateIssue(t *testing.T, asked func(f *routedrives.SightFixture, login, ask string)) (*routedrives.SightFixture, map[string]askUnderAPrivateIssue) {
	t.Helper()
	asks := map[string]askUnderAPrivateIssue{}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), func(f *routedrives.SightFixture) {
		apitest.RequireTaken(t, "give HIDDEN's issue P1", f.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+f.Hidden.Issue, map[string]any{"priority": 1}), http.StatusOK)
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, login, "full", "")
			made := askUnderAPrivateIssue{Child: apitest.CreatedIssue(t, "file SEEN's issue under HIDDEN's", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": apitest.SightSeen, "title": "Under another", "parent": f.Hidden.Issue, "force": true})).Key}
			for issue, ask := range map[string]*string{made.Child: &made.Seen, f.Hidden.Issue: &made.Hidden} {
				created := f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?", "asked_of": login})
				apitest.RequireTaken(t, "ask "+login, created, http.StatusCreated)
				*ask = apitest.DecodeBody[model.Ask](t, created).ID
				if asked != nil {
					asked(f, login, *ask)
				}
			}
			asks[login] = made
		}
	})
	return f, asks
}

func TestAskReadsNameNoPrivateIssueThatAPriorityComesFrom(t *testing.T) {
	t.Parallel()
	f, asks := asksUnderAPrivateIssue(t, nil)
	type row struct {
		ID               string  `json:"id"`
		Priority         *int    `json:"priority"`
		ResolvedPriority *int    `json:"resolved_priority"`
		PriorityFrom     *string `json:"priority_from"`
	}
	type rows struct {
		Items []row
		Asks  []row `json:"open_asks"`
	}
	list := func(t *testing.T, response *httptest.ResponseRecorder) []row {
		read := apitest.DecodeBody[rows](t, response)
		return append(read.Items, read.Asks...)
	}
	for login, made := range asks {
		for target, read := range map[string]func(*testing.T, *httptest.ResponseRecorder) []row{
			"/api/v2/asks?project=" + apitest.SightSeen:           list,
			"/api/v2/issues/" + made.Child + "/asks":              list,
			"/api/v2/issues/" + made.Child + "/ask-threads":       list,
			"/api/v2/issues/" + made.Child + "?include=open_asks": list,
			"/api/v2/asks/" + made.Seen: func(t *testing.T, response *httptest.ResponseRecorder) []row {
				return []row{apitest.DecodeBody[row](t, response)}
			},
		} {
			response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, login)
			apitest.RequireTaken(t, "GET "+target+" as "+login, response, http.StatusOK)
			found := read(t, response)
			at := slices.IndexFunc(found, func(r row) bool { return r.ID == made.Seen })
			if at < 0 {
				t.Errorf("GET %s as %s holds no ask %s: %s", target, login, made.Seen, response.Body)
				continue
			}
			ask := found[at]
			if ask.Priority != nil || ask.ResolvedPriority == nil || *ask.ResolvedPriority != 1 {
				t.Errorf("GET %s as %s: the ask has priority %v and resolved_priority %v, want none and 1: %s", target, login, ask.Priority, ask.ResolvedPriority, response.Body)
			}
			if named := ask.PriorityFrom != nil; named != (login == apitest.SightControl) || named && *ask.PriorityFrom != f.Hidden.Issue {
				t.Errorf("GET %s as %s: priority_from is %v, want HIDDEN's issue for %s alone: %s", target, login, ask.PriorityFrom, apitest.SightControl, response.Body)
			}
		}
	}
}
