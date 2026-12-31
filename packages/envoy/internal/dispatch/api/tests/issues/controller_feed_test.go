//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type controllerFeed struct {
	id      int64
	payload model.ControllerFeedEventPayload
}

// feedsSince reads the controller.feed events written after the event id since, by project.
func feedsSince(t *testing.T, database *store.Store, since int64) map[string][]controllerFeed {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, project_key, payload from events where type = 'controller.feed' and id > $1 order by id`, since)
	if err != nil {
		t.Fatalf("read the controller feeds: %v", err)
	}
	defer rows.Close()
	feeds := map[string][]controllerFeed{}
	for rows.Next() {
		var feed controllerFeed
		var project string
		var raw []byte
		if err := rows.Scan(&feed.id, &project, &raw); err != nil {
			t.Fatalf("read a controller feed: %v", err)
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&feed.payload); err != nil {
			t.Fatalf("decode controller feed %d: %v", feed.id, err)
		}
		if feed.payload.Project != project {
			t.Errorf("feed %d is owned by %s but names project %s", feed.id, project, feed.payload.Project)
		}
		feeds[project] = append(feeds[project], feed)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the controller feeds: %v", err)
	}
	return feeds
}

func newestEventID(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select coalesce(max(id), 0) from events`)
}

func sourceEventID(t *testing.T, database *store.Store, issue, kind string) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select id from events where issue_key = $1 and type = $2 order by seq desc limit 1`, issue, kind)
}

func feedIssues(feed controllerFeed, kind string) []string {
	var issues []string
	for _, change := range feed.payload.Changes {
		if change.Kind == kind {
			issues = append(issues, change.Issue)
		}
	}
	slices.Sort(issues)
	return issues
}

// requireOneFeedEach holds that the write since wrote exactly one feed to each project of want and
// none to any other project, that each names the write's own event, and that each reads the issues
// of want's kind for its project.
func requireOneFeedEach(t *testing.T, database *store.Store, what string, since int64, eventType string, eventID int64, kind string, want map[string][]string) map[string]controllerFeed {
	t.Helper()
	feeds := feedsSince(t, database, since)
	if got, wanted := slices.Sorted(maps.Keys(feeds)), slices.Sorted(maps.Keys(want)); !slices.Equal(got, wanted) {
		t.Fatalf("%s: feeds went to %v, want one each to %v: %+v", what, got, wanted, feeds)
	}
	for project, issues := range want {
		written := feeds[project]
		if len(written) != 1 {
			t.Fatalf("%s: %s got %d feeds, want 1: %+v", what, project, len(written), written)
		}
		feed := written[0]
		if feed.payload.Write.EventType != eventType || feed.payload.Write.EventID != eventID {
			t.Errorf("%s: %s's feed names the write %s %d, want %s %d", what, project, feed.payload.Write.EventType, feed.payload.Write.EventID, eventType, eventID)
		}
		slices.Sort(issues)
		if got := feedIssues(feed, kind); !slices.Equal(got, issues) {
			t.Errorf("%s: %s's feed names %s changes of %v, want %v: %+v", what, project, kind, got, issues, feed.payload)
		}
		if strings.TrimSpace(feed.payload.Text) == "" {
			t.Errorf("%s: %s's feed carries no text: %+v", what, project, feed.payload)
		}
	}
	one := map[string]controllerFeed{}
	for project, written := range feeds {
		one[project] = written[0]
	}
	return one
}

// requirePriorityChange holds that each feed names the one priority change of field on board,
// from before to after.
func requirePriorityChange(t *testing.T, what string, feeds map[string]controllerFeed, field, before, after string) {
	t.Helper()
	for project, feed := range feeds {
		var got []model.ControllerFeedChange
		for _, change := range feed.payload.Changes {
			if change.Kind == "priority" {
				got = append(got, change)
			}
		}
		if len(got) != 1 || got[0].Priority != "board" || got[0].Field != field ||
			got[0].Before == nil || *got[0].Before != before || got[0].After == nil || *got[0].After != after {
			t.Errorf("%s: %s's feed names priority changes %+v, want board's %s from %q to %q", what, project, got, field, before, after)
		}
	}
}

// TestDispatchWritesOneControllerFeedPerAffectedProjectForEachCreationCloseAndPriorityChange: an
// issue created or closed, a change of an issue's own priority that issues below it in two
// projects take, a move under another parent that changes an issue's inherited priority, a change
// of which priorities an issue serves, and a rename, a move and a deletion of a priority that open
// issues serve each write exactly one controller.feed to each project they touch whose controller a
// daemon published, naming the write's event. A title edit, an edit of a priority's description,
// a project nobody touched and a project with no published controller get none.
//
// Negative controls: without the migration's trigger, every step that wants a feed fails on the
// projects it reaches; with its WHEN letting a quiet issue.updated through, the own-priority step
// fails on two feeds for OTHER; without the published-controller filter, QUIET's create gets one.
func TestDispatchWritesOneControllerFeedPerAffectedProjectForEachCreationCloseAndPriorityChange(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "ACME", "OTHER", "UNRELATED", "QUIET")
	for revision, project := range []string{"ACME", "OTHER", "UNRELATED"} {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
			values ($1, null, now(), $2, null)`, project, revision+1); err != nil {
			t.Fatalf("publish the controller record of %s: %v", project, err)
		}
	}
	create := func(fields map[string]any) model.Issue {
		t.Helper()
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		apitest.RequireTaken(t, "create "+fields["title"].(string), created, http.StatusCreated)
		return apitest.DecodeBody[model.Issue](t, created)
	}
	patch := func(what, key string, fields map[string]any) {
		t.Helper()
		apitest.RequireTaken(t, what, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice"), http.StatusOK)
	}
	priority := func(what, method, path string, fields map[string]any, status int) {
		t.Helper()
		apitest.RequireTaken(t, what, apitest.DispatchRequest(t, handler, method, path, fields, "alice"), status)
	}

	since := newestEventID(t, database)
	root := create(map[string]any{"project": "ACME", "title": "A root of the board", "priority": 2})
	requireOneFeedEach(t, database, "a create", since, "issue.created", sourceEventID(t, database, root.Key, "issue.created"), "created",
		map[string][]string{"ACME": {root.Key}})

	sameChild := create(map[string]any{"project": "ACME", "title": "A child that takes the root's priority", "parent": root.Key})
	otherChild := create(map[string]any{"project": "OTHER", "title": "A child in another project", "parent": root.Key})
	create(map[string]any{"project": "OTHER", "title": "A child with its own priority", "parent": root.Key, "priority": 3})
	loose := create(map[string]any{"project": "OTHER", "title": "An issue under no parent"})

	since = newestEventID(t, database)
	patch("a title edit", root.Key, map[string]any{"title": "The root of the board"})
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("a title edit wrote feeds %+v, want none", feeds)
	}

	since = newestEventID(t, database)
	patch("a change of the root's own priority", root.Key, map[string]any{"priority": 1})
	requireOneFeedEach(t, database, "an own priority change", since, "issue.updated", sourceEventID(t, database, root.Key, "issue.updated"), "level",
		map[string][]string{"ACME": {root.Key, sameChild.Key}, "OTHER": {otherChild.Key}})

	since = newestEventID(t, database)
	patch("a move under the root", loose.Key, map[string]any{"parent": root.Key})
	requireOneFeedEach(t, database, "an inherited priority change", since, "issue.updated", sourceEventID(t, database, loose.Key, "issue.updated"), "level",
		map[string][]string{"OTHER": {loose.Key}})

	priority("create a priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
	since = newestEventID(t, database)
	patch("the root serves the board", root.Key, map[string]any{
		"advances": []string{"board"}, "advances_revision": apitest.ReadTestIssue(t, handler, root.Key).AdvancesRevision,
	})
	requireOneFeedEach(t, database, "a membership change", since, "issue.updated", sourceEventID(t, database, root.Key, "issue.updated"), "membership",
		map[string][]string{"ACME": {root.Key}, "OTHER": {root.Key}})

	since = newestEventID(t, database)
	priority("a description edit", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"description": "Ship the board."}, http.StatusOK)
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("a priority description edit wrote feeds %+v, want none", feeds)
	}

	priorityWrite := func() int64 {
		t.Helper()
		return apitest.CountRows(t, database, `select id from events where type = 'priority.updated' and payload->>'id' = 'board' order by id desc limit 1`)
	}
	since = newestEventID(t, database)
	priority("a rename", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"}, http.StatusOK)
	renamed := requireOneFeedEach(t, database, "a priority rename", since, "priority.updated", priorityWrite(), "priority",
		map[string][]string{"ACME": {""}, "OTHER": {""}})
	requirePriorityChange(t, "a priority rename", renamed, "title", "The board", "The release board")

	priority("create a second priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "later", "title": "Later"}, http.StatusCreated)
	since = newestEventID(t, database)
	priority("a move", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"rank": map[string]any{"after": "later"}}, http.StatusOK)
	moved := requireOneFeedEach(t, database, "a priority move", since, "priority.updated", priorityWrite(), "priority",
		map[string][]string{"ACME": {""}, "OTHER": {""}})
	for project, feed := range moved {
		if changes := feed.payload.Changes; len(changes) != 1 || changes[0].Field != "rank" || changes[0].Before == nil ||
			changes[0].After == nil || *changes[0].Before == *changes[0].After {
			t.Errorf("a priority move: %s's feed names changes %+v, want board's rank from its old to its new value", project, changes)
		}
	}

	since = newestEventID(t, database)
	priority("a deletion", http.MethodDelete, "/api/v1/priorities/board", nil, http.StatusNoContent)
	deleted := requireOneFeedEach(t, database, "a priority deletion", since, "priority.updated", priorityWrite(), "priority",
		map[string][]string{"ACME": {""}, "OTHER": {""}})
	requirePriorityChange(t, "a priority deletion", deleted, "deleted", "false", "true")

	since = newestEventID(t, database)
	patch("a close", sameChild.Key, map[string]any{"status": "done"})
	requireOneFeedEach(t, database, "a close", since, "issue.closed", sourceEventID(t, database, sameChild.Key, "issue.closed"), "closed",
		map[string][]string{"ACME": {sameChild.Key}})

	since = newestEventID(t, database)
	create(map[string]any{"project": "QUIET", "title": "An issue of a project with no controller"})
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("a create in a project with no published controller wrote feeds %+v, want none", feeds)
	}
}
