//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type controllerFeed struct {
	id      int64
	payload model.ControllerFeedEventPayload
}

// feedsSince reads the controller.feed events written after the event id since, by project.
func feedsSince(t *testing.T, database *store.Store, since int64) map[string][]controllerFeed {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, project_key, notify, payload from events where type = 'controller.feed' and id > $1 order by id`, since)
	if err != nil {
		t.Fatalf("read the controller feeds: %v", err)
	}
	defer rows.Close()
	feeds := map[string][]controllerFeed{}
	for rows.Next() {
		var feed controllerFeed
		var project string
		var notify bool
		var raw []byte
		if err := rows.Scan(&feed.id, &project, &notify, &raw); err != nil {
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
		if !notify {
			t.Errorf("feed %d to %s is stored without notify, so no controller hears it", feed.id, project)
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

// requireChange holds that feed names issue's change of kind once, with field and after.
func requireChange(t *testing.T, what string, feed controllerFeed, kind, issue, field, after string) {
	t.Helper()
	var got []model.ControllerFeedChange
	for _, change := range feed.payload.Changes {
		if change.Kind == kind && change.Issue == issue {
			got = append(got, change)
		}
	}
	if len(got) != 1 || got[0].Field != field || got[0].After == nil || *got[0].After != after {
		t.Errorf("%s: %s's feed names the %s changes %+v of %s, want one with field %q and after %q", what, feed.payload.Project, kind, got, issue, field, after)
	}
}

// requireForeignWriteHidden holds that the feed of a project the write's issue is not in names
// none of the hidden issues and names the writer as the feed's system actor.
func requireForeignWriteHidden(t *testing.T, what string, feed controllerFeed, hidden ...string) {
	t.Helper()
	if actor := feed.payload.Write.Actor; actor.Kind != model.ControllerFeedActor.Kind || actor.ID != model.ControllerFeedActor.ID {
		t.Errorf("%s: %s's feed names the writer %+v of another project's issue, want %+v", what, feed.payload.Project, feed.payload.Write.Actor, model.ControllerFeedActor)
	}
	for _, key := range hidden {
		if strings.Contains(feed.payload.Text, key) {
			t.Errorf("%s: %s's feed text names %s of another project: %q", what, feed.payload.Project, key, feed.payload.Text)
		}
		for _, change := range feed.payload.Changes {
			if change.Issue == key {
				t.Errorf("%s: %s's feed names %s of another project in %+v", what, feed.payload.Project, key, change)
			}
		}
	}
}

func publishControllers(t *testing.T, database *store.Store, projects ...string) {
	t.Helper()
	for revision, project := range projects {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
			values ($1, null, now(), $2, null)`, project, revision+1); err != nil {
			t.Fatalf("publish the controller record of %s: %v", project, err)
		}
	}
}

// requireFeedText holds that feed's message reads want, which names the issue or the priority and
// what changed.
func requireFeedText(t *testing.T, what string, feed controllerFeed, want string) {
	t.Helper()
	if feed.payload.Text != want {
		t.Errorf("%s: %s's feed reads %q, want %q", what, feed.payload.Project, feed.payload.Text, want)
	}
}

// feedWrites makes the issue and priority writes of a controller feed test as alice.
type feedWrites struct {
	t       *testing.T
	handler http.Handler
}

func (w feedWrites) create(fields map[string]any) model.Issue {
	w.t.Helper()
	created := apitest.DispatchRequest(w.t, w.handler, http.MethodPost, "/api/v1/issues", fields, "alice")
	apitest.RequireTaken(w.t, "create "+fields["title"].(string), created, http.StatusCreated)
	return apitest.DecodeBody[model.Issue](w.t, created)
}

func (w feedWrites) patch(what, key string, fields map[string]any) {
	w.t.Helper()
	apitest.RequireTaken(w.t, what, apitest.DispatchRequest(w.t, w.handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice"), http.StatusOK)
}

func (w feedWrites) priority(what, method, path string, fields map[string]any, status int) {
	w.t.Helper()
	apitest.RequireTaken(w.t, what, apitest.DispatchRequest(w.t, w.handler, method, path, fields, "alice"), status)
}

func (w feedWrites) serve(what, key string, priorities ...string) {
	w.t.Helper()
	w.patch(what, key, map[string]any{"advances": priorities, "advances_revision": apitest.ReadTestIssue(w.t, w.handler, key).AdvancesRevision})
}

// TestDispatchWritesOneControllerFeedPerAffectedProjectForEachCreationCloseAndPriorityChange: an
// issue created or closed, a change of an issue's own priority that issues below it in two
// projects take, a move under another parent that changes an issue's inherited priority, a change
// of which priorities an issue serves, a move under a parent that serves a priority, and a rename,
// a move and a deletion of a priority that open issues serve each write exactly one
// controller.feed to each project they touch, naming the write's event. A feed of another project
// names only that project's issues, and the writer as the feed's system actor. A title edit, an
// edit of a priority's description, a rename to the title a priority has, a project whose issues
// serve the priority already and a project nobody touched get none. QUIET, which has no controller
// record, gets the feed of an issue created in it like every other project.
//
// Negative controls: without the migration's trigger, every step that wants a feed fails on the
// projects it reaches; with its WHEN letting a quiet issue.updated through, the own-priority step
// fails on two feeds for OTHER; with the published-controller filter of
// 20261231161220_controller_feed_recipient_check, QUIET's create gets none.
func TestDispatchWritesOneControllerFeedPerAffectedProjectForEachCreationCloseAndPriorityChange(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "ACME", "OTHER", "UNRELATED", "SERVES", "QUIET")
	publishControllers(t, database, "ACME", "OTHER", "UNRELATED", "SERVES")
	w := feedWrites{t, handler}
	create, patch, priority, serve := w.create, w.patch, w.priority, w.serve
	alice := model.Actor{Kind: "user", ID: "alice"}

	since := newestEventID(t, database)
	root := create(map[string]any{"project": "ACME", "title": "A root of the board", "priority": 2})
	requireOneFeedEach(t, database, "a create", since, "issue.created", sourceEventID(t, database, root.Key, "issue.created"), "created",
		map[string][]string{"ACME": {root.Key}})

	sameChild := create(map[string]any{"project": "ACME", "title": "A child that takes the root's priority", "parent": root.Key})
	otherChild := create(map[string]any{"project": "OTHER", "title": "A child in another project", "parent": root.Key})
	ownChild := create(map[string]any{"project": "OTHER", "title": "A child with its own priority", "parent": root.Key, "priority": 3})
	servingChild := create(map[string]any{"project": "SERVES", "title": "A child that serves the board itself", "parent": root.Key, "priority": 3})
	loose := create(map[string]any{"project": "OTHER", "title": "An issue under no parent"})

	since = newestEventID(t, database)
	patch("a title edit", root.Key, map[string]any{"title": "The root of the board"})
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("a title edit wrote feeds %+v, want none", feeds)
	}

	since = newestEventID(t, database)
	patch("a change of the root's own priority", root.Key, map[string]any{"priority": 1})
	leveled := requireOneFeedEach(t, database, "an own priority change", since, "issue.updated", sourceEventID(t, database, root.Key, "issue.updated"), "level",
		map[string][]string{"ACME": {root.Key, sameChild.Key}, "OTHER": {otherChild.Key}})
	requireChange(t, "an own priority change", leveled["ACME"], "level", root.Key, "priority", "P1")
	requireChange(t, "an own priority change", leveled["ACME"], "level", sameChild.Key, "resolved_priority", "P1")
	requireChange(t, "an own priority change", leveled["OTHER"], "level", otherChild.Key, "resolved_priority", "P1")
	if actor := leveled["ACME"].payload.Write.Actor; actor.Kind != alice.Kind || actor.ID != alice.ID {
		t.Errorf("an own priority change: ACME's feed names the writer %+v, want %+v", leveled["ACME"].payload.Write.Actor, alice)
	}
	requireForeignWriteHidden(t, "an own priority change", leveled["OTHER"], root.Key)

	since = newestEventID(t, database)
	patch("a move under the root", loose.Key, map[string]any{"parent": root.Key})
	requireOneFeedEach(t, database, "an inherited priority change", since, "issue.updated", sourceEventID(t, database, loose.Key, "issue.updated"), "level",
		map[string][]string{"OTHER": {loose.Key}})

	priority("create a priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
	serve("the serving child serves the board", servingChild.Key, "board")
	since = newestEventID(t, database)
	serve("the root serves the board", root.Key, "board")
	served := requireOneFeedEach(t, database, "a membership change", since, "issue.updated", sourceEventID(t, database, root.Key, "issue.updated"), "membership",
		map[string][]string{"ACME": {root.Key}, "OTHER": {otherChild.Key, ownChild.Key, loose.Key}})
	requireForeignWriteHidden(t, "a membership change", served["OTHER"], root.Key)
	for _, key := range []string{otherChild.Key, ownChild.Key, loose.Key} {
		requireChange(t, "a membership change", served["OTHER"], "membership", key, "", "serves")
	}

	wanderer := create(map[string]any{"project": "ACME", "title": "An issue that moves under the board"})
	wandererChild := create(map[string]any{"project": "UNRELATED", "title": "A child that moves with it", "parent": wanderer.Key, "priority": 3})
	since = newestEventID(t, database)
	patch("a move under a parent that serves the board", wanderer.Key, map[string]any{"parent": root.Key})
	moved := requireOneFeedEach(t, database, "a move under a serving parent", since, "issue.updated", sourceEventID(t, database, wanderer.Key, "issue.updated"), "membership",
		map[string][]string{"ACME": {wanderer.Key}, "UNRELATED": {wandererChild.Key}})
	requireForeignWriteHidden(t, "a move under a serving parent", moved["UNRELATED"], wanderer.Key, root.Key)
	requireChange(t, "a move under a serving parent", moved["UNRELATED"], "membership", wandererChild.Key, "", "serves")

	since = newestEventID(t, database)
	priority("a description edit", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"description": "Ship the board."}, http.StatusOK)
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("a priority description edit wrote feeds %+v, want none", feeds)
	}

	priorityWrite := func() int64 {
		t.Helper()
		return apitest.CountRows(t, database, `select id from events where type = 'priority.updated' and payload->>'id' = 'board' order by id desc limit 1`)
	}
	servingProjects := map[string][]string{"ACME": {""}, "OTHER": {""}, "SERVES": {""}, "UNRELATED": {""}}
	since = newestEventID(t, database)
	priority("a rename", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"}, http.StatusOK)
	renamed := requireOneFeedEach(t, database, "a priority rename", since, "priority.updated", priorityWrite(), "priority", servingProjects)
	requirePriorityChange(t, "a priority rename", renamed, "title", "The board", "The release board")

	since = newestEventID(t, database)
	priority("a rename to the title it has", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"}, http.StatusOK)
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("a rename to the title the priority has wrote feeds %+v, want none", feeds)
	}

	priority("create a second priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "later", "title": "Later"}, http.StatusCreated)
	since = newestEventID(t, database)
	priority("a move", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"rank": map[string]any{"after": "later"}}, http.StatusOK)
	reordered := requireOneFeedEach(t, database, "a priority move", since, "priority.updated", priorityWrite(), "priority", servingProjects)
	for project, feed := range reordered {
		if changes := feed.payload.Changes; len(changes) != 1 || changes[0].Field != "rank" || changes[0].Before == nil ||
			changes[0].After == nil || *changes[0].Before == *changes[0].After {
			t.Errorf("a priority move: %s's feed names changes %+v, want board's rank from its old to its new value", project, changes)
		}
	}

	since = newestEventID(t, database)
	priority("a deletion", http.MethodDelete, "/api/v1/priorities/board", nil, http.StatusNoContent)
	deleted := requireOneFeedEach(t, database, "a priority deletion", since, "priority.updated", priorityWrite(), "priority", servingProjects)
	requirePriorityChange(t, "a priority deletion", deleted, "deleted", "false", "true")

	since = newestEventID(t, database)
	patch("a close", sameChild.Key, map[string]any{"status": "done"})
	requireOneFeedEach(t, database, "a close", since, "issue.closed", sourceEventID(t, database, sameChild.Key, "issue.closed"), "closed",
		map[string][]string{"ACME": {sameChild.Key}})

	since = newestEventID(t, database)
	quiet := create(map[string]any{"project": "QUIET", "title": "An issue of a project with no controller"})
	quietFeeds := requireOneFeedEach(t, database, "a create in a project with no controller record", since, "issue.created",
		sourceEventID(t, database, quiet.Key, "issue.created"), "created", map[string][]string{"QUIET": {quiet.Key}})
	requireFeedText(t, "a create in a project with no controller record", quietFeeds["QUIET"],
		"Created "+quiet.Key+": An issue of a project with no controller")
}

// TestEveryProjectGetsItsControllerFeedsWhateverItsControllerRecord: LONE, whose controller record
// a session wrote before any daemon published one, or whose published record was withdrawn after
// it got a feed, gets exactly one controller.feed for an issue created, a priority it takes from an
// issue of another project, a change of its own priority alone, a priority it starts to serve
// through its parent, a rename of that priority and an issue closed, each naming the issue or the
// priority and what changed.
//
// Negative control: with the published-controller check of
// 20261231161220_controller_feed_recipient_check, LONE's create gets no feed in either case.
func TestEveryProjectGetsItsControllerFeedsWhateverItsControllerRecord(t *testing.T) {
	t.Parallel()
	for _, record := range []struct {
		name  string
		write func(t *testing.T, database *store.Store, w feedWrites)
	}{
		{"never published", func(t *testing.T, database *store.Store, _ feedWrites) {
			if _, err := database.Pool.Exec(t.Context(), `
				insert into project_controllers (project_key, session, written_at) values ('LONE', 'ses_before_publication', now())`); err != nil {
				t.Fatalf("record a controller of LONE that no daemon published: %v", err)
			}
		}},
		{"released after publication", func(t *testing.T, database *store.Store, w feedWrites) {
			publishControllers(t, database, "LONE")
			since := newestEventID(t, database)
			published := w.create(map[string]any{"project": "LONE", "title": "An issue while the controller is published"})
			requireOneFeedEach(t, database, "a create while LONE's controller is published", since, "issue.created",
				sourceEventID(t, database, published.Key, "issue.created"), "created", map[string][]string{"LONE": {published.Key}})
			if _, err := database.Pool.Exec(t.Context(), `
				update project_controllers set session = null, published_session = null, publication_revision = null
				where project_key = 'LONE'`); err != nil {
				t.Fatalf("withdraw the published controller record of LONE: %v", err)
			}
		}},
	} {
		t.Run(record.name, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "HUB", "LONE")
			publishControllers(t, database, "HUB")
			w := feedWrites{t, handler}
			record.write(t, database, w)
			requireFeedsOfEveryKind(t, database, w)
		})
	}
}

// requireFeedsOfEveryKind holds that LONE gets one feed for each kind of write that touches it,
// beside HUB, whose issue is the parent of LONE's.
func requireFeedsOfEveryKind(t *testing.T, database *store.Store, w feedWrites) {
	t.Helper()
	root := w.create(map[string]any{"project": "HUB", "title": "A root in another project", "priority": 3})
	w.priority("create a priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)

	since := newestEventID(t, database)
	child := w.create(map[string]any{"project": "LONE", "title": "A child of the root", "parent": root.Key})
	feeds := requireOneFeedEach(t, database, "a create", since, "issue.created",
		sourceEventID(t, database, child.Key, "issue.created"), "created", map[string][]string{"LONE": {child.Key}})
	requireFeedText(t, "a create", feeds["LONE"], "Created "+child.Key+": A child of the root")

	since = newestEventID(t, database)
	w.patch("a change of the root's own priority", root.Key, map[string]any{"priority": 2})
	feeds = requireOneFeedEach(t, database, "an inherited priority change", since, "issue.updated", sourceEventID(t, database, root.Key, "issue.updated"), "level",
		map[string][]string{"HUB": {root.Key}, "LONE": {child.Key}})
	requireFeedText(t, "an inherited priority change", feeds["LONE"], "The priority of "+child.Key+" is now P2")

	since = newestEventID(t, database)
	w.patch("an own priority equal to the inherited one", child.Key, map[string]any{"priority": 2})
	feeds = requireOneFeedEach(t, database, "an own priority change", since, "issue.updated",
		sourceEventID(t, database, child.Key, "issue.updated"), "level", map[string][]string{"LONE": {child.Key}})
	requireFeedText(t, "an own priority change", feeds["LONE"], "The own priority of "+child.Key+" is now P2")

	since = newestEventID(t, database)
	w.serve("the root serves the board", root.Key, "board")
	feeds = requireOneFeedEach(t, database, "a membership change", since, "issue.updated", sourceEventID(t, database, root.Key, "issue.updated"), "membership",
		map[string][]string{"HUB": {root.Key}, "LONE": {child.Key}})
	requireFeedText(t, "a membership change", feeds["LONE"], child.Key+" now serves The board")

	since = newestEventID(t, database)
	w.priority("a rename", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"}, http.StatusOK)
	feeds = requireOneFeedEach(t, database, "a priority rename", since, "priority.updated",
		apitest.CountRows(t, database, `select id from events where type = 'priority.updated' and payload->>'id' = 'board' order by id desc limit 1`),
		"priority", map[string][]string{"HUB": {""}, "LONE": {""}})
	requireFeedText(t, "a priority rename", feeds["LONE"], "Renamed priority The board to The release board")

	since = newestEventID(t, database)
	w.patch("a close", child.Key, map[string]any{"status": "done"})
	feeds = requireOneFeedEach(t, database, "a close", since, "issue.closed",
		sourceEventID(t, database, child.Key, "issue.closed"), "closed", map[string][]string{"LONE": {child.Key}})
	requireFeedText(t, "a close", feeds["LONE"], "Closed "+child.Key+": A child of the root")
}

// TestAPriorityChangeReachesAProjectWhoseOnlyServingIssueIsClosed: a rename, a move and a deletion
// of a priority each give exactly one controller.feed to DONE, whose only issue that serves the
// priority is closed, as to OPEN, whose issue that serves it is open, each naming the priority and
// what changed.
//
// Negative control: with the open-issue filter of 20261231161220_controller_feed_recipient_check
// on the projects a priority.updated reaches, each step's feeds go to OPEN alone.
func TestAPriorityChangeReachesAProjectWhoseOnlyServingIssueIsClosed(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		what, method string
		fields       map[string]any
		status       int
		text         string
	}{
		{"a rename", http.MethodPatch, map[string]any{"title": "The release board"}, http.StatusOK, "Renamed priority The board to The release board"},
		{"a move", http.MethodPatch, map[string]any{"rank": map[string]any{"after": "later"}}, http.StatusOK, "Moved priority The board in the priority order"},
		{"a deletion", http.MethodDelete, nil, http.StatusNoContent, "Deleted priority The board"},
	} {
		t.Run(step.what, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "DONE", "OPEN")
			publishControllers(t, database, "DONE", "OPEN")
			w := feedWrites{t, handler}
			w.priority("create a priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
			w.priority("create a second priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "later", "title": "Later"}, http.StatusCreated)
			closed := w.create(map[string]any{"project": "DONE", "title": "A served issue that is done"})
			open := w.create(map[string]any{"project": "OPEN", "title": "A served issue that is open"})
			w.serve("the closed issue serves the board", closed.Key, "board")
			w.serve("the open issue serves the board", open.Key, "board")
			w.patch("close the issue that serves the board", closed.Key, map[string]any{"status": "done"})

			since := newestEventID(t, database)
			w.priority(step.what, step.method, "/api/v1/priorities/board", step.fields, step.status)
			feeds := requireOneFeedEach(t, database, step.what, since, "priority.updated",
				apitest.CountRows(t, database, `select id from events where type = 'priority.updated' and payload->>'id' = 'board' order by id desc limit 1`),
				"priority", map[string][]string{"DONE": {""}, "OPEN": {""}})
			for project, feed := range feeds {
				requireFeedText(t, step.what+" for "+project, feed, step.text)
			}
		})
	}
}

// TestAnAdvancesWriteThatChangesNoMembershipGivesNoControllerFeed: an issue that starts to serve
// itself a priority it serves through its parent, or stops serving it itself while its parent still
// serves it, changes its `advances` and no priority's issues, and no project gets a
// controller.feed. Serving a priority it did not serve then gives its project one, naming the issue
// and the priorities it serves.
//
// Negative control: with the membership line of 20261231161220_controller_feed_recipient_check,
// written for each change of `advances`, each no-op write gives TEAM a feed.
func TestAnAdvancesWriteThatChangesNoMembershipGivesNoControllerFeed(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		what           string
		before, serves []string
	}{
		{"the child serves the board itself", nil, []string{"board"}},
		{"the child stops serving the board itself", []string{"board"}, []string{}},
	} {
		t.Run(step.what, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "BOARD", "TEAM")
			publishControllers(t, database, "BOARD", "TEAM")
			w := feedWrites{t, handler}
			w.priority("create a priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
			w.priority("create a second priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "later", "title": "Later"}, http.StatusCreated)
			parent := w.create(map[string]any{"project": "BOARD", "title": "A parent that serves the board"})
			w.serve("the parent serves the board", parent.Key, "board")
			child := w.create(map[string]any{"project": "TEAM", "title": "A child that serves the board through its parent", "parent": parent.Key})
			if step.before != nil {
				w.serve("the child first serves the board itself", child.Key, step.before...)
			}

			since := newestEventID(t, database)
			w.serve(step.what, child.Key, step.serves...)
			if wrote := apitest.CountRows(t, database, `select count(*) from events
				where issue_key = $1 and type = 'issue.updated' and id > $2 and payload->'changed' ? 'advances'`, child.Key, since); wrote != 1 {
				t.Fatalf("%s wrote %d issue.updated events that change advances, want 1", step.what, wrote)
			}
			if feeds := feedsSince(t, database, since); len(feeds) != 0 {
				t.Fatalf("%s changed no priority's issues but wrote feeds %+v, want none", step.what, feeds)
			}

			since = newestEventID(t, database)
			w.serve("the child serves a second priority", child.Key, append(slices.Clone(step.serves), "later")...)
			feeds := requireOneFeedEach(t, database, "a membership change", since, "issue.updated", sourceEventID(t, database, child.Key, "issue.updated"), "membership",
				map[string][]string{"TEAM": {child.Key, child.Key}})
			requireFeedText(t, "a membership change", feeds["TEAM"], child.Key+" now serves Later, The board")
		})
	}
}

// TestAFeedToAnotherProjectAndACreateInItCommitAtOnce: a write that changes what an issue of
// another project serves, and a create in that project that numbered its issue first, both commit,
// whether or not a daemon published the projects' controllers. The create holds its project's row
// from its numbering to its commit, and its commit takes the advisory lock of priority_members,
// which the write's commit takes before its feed numbers the same project. The feed's row is taken
// when the write appends its event, so the write waits for the create there, holding nothing the
// create's commit needs.
//
// Negative control: without events_controller_feed_lock the write's commit holds the advisory lock
// and waits for the project's row, the create's commit waits for the advisory lock, and one of the
// two ends in a deadlock (SQLSTATE 40P01).
func TestAFeedToAnotherProjectAndACreateInItCommitAtOnce(t *testing.T) {
	t.Parallel()
	for _, published := range []bool{true, false} {
		name := "published controllers"
		if !published {
			name = "no controller records"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireAFeedAndACreateCommitAtOnce(t, published)
		})
	}
}

func requireAFeedAndACreateCommitAtOnce(t *testing.T, published bool) {
	ctx := testwait.Context(t)
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "SECRET", "TEAM")
	if published {
		publishControllers(t, database, "SECRET", "TEAM")
	}
	w := feedWrites{t, handler}
	parent := w.create(map[string]any{"project": "SECRET", "title": "A parent in one project"})
	child := w.create(map[string]any{"project": "TEAM", "title": "A child in another project", "parent": parent.Key})
	w.priority("create a priority", http.MethodPost, "/api/v1/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
	alice := model.Actor{Kind: "user", ID: "alice"}
	since := newestEventID(t, database)

	made, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the create: %v", err)
	}
	defer made.Rollback(ctx)
	var number int
	if err := made.QueryRow(ctx, `update projects set next_number = next_number + 1 where key = 'TEAM' returning next_number - 1`).Scan(&number); err != nil {
		t.Fatalf("number the create: %v", err)
	}
	madeKey := fmt.Sprintf("TEAM-%d", number)
	if _, err := made.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'TEAM', $2, 'A root made at the same time', '{"kind":"user","id":"alice"}', $3)`,
		madeKey, number, fmt.Sprintf("z%08d", number)); err != nil {
		t.Fatalf("insert %s: %v", madeKey, err)
	}
	if _, err := events.NewBroker().Append(ctx, made, model.Event{IssueKey: &madeKey, Type: model.IssueCreated.Type(), Actor: alice,
		Payload: model.IssueEventPayload{Issue: model.Issue{Key: madeKey, Project: "TEAM", Title: "A root made at the same time", Status: "triage"}}}); err != nil {
		t.Fatalf("append the create of %s: %v", madeKey, err)
	}

	write, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer write.Rollback(ctx)
	if err := prioritystore.Advance(ctx, write, parent.Key, "board", alice, time.Now().UTC()); err != nil {
		t.Fatalf("%s serves the board: %v", parent.Key, err)
	}
	parentKey := parent.Key
	written := make(chan error, 1)
	go func() {
		_, err := events.NewBroker().Append(ctx, write, model.Event{IssueKey: &parentKey, Type: model.IssueUpdated.Type(), Actor: alice,
			Payload: model.IssueEventPayload{
				Issue:   model.Issue{Key: parentKey, Project: "SECRET", Title: parent.Title, Status: parent.Status, Advances: []model.IssueAdvance{{ID: "board"}}},
				Changed: []string{"advances"},
			}})
		if err == nil {
			err = write.Commit(ctx)
		}
		written <- err
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, made, write.Conn().PgConn().PID(), written); early {
		t.Fatalf("the write ended before the create committed, without waiting for TEAM's row: %v", answer)
	}
	if err := made.Commit(ctx); err != nil {
		t.Fatalf("the create's commit: %v", err)
	}
	if err := testwait.Receive(t, "the write", written); err != nil {
		t.Fatalf("the write: %v", err)
	}

	feeds := feedsSince(t, database, since)
	var kinds []string
	for _, feed := range feeds["TEAM"] {
		for _, change := range feed.payload.Changes {
			kinds = append(kinds, change.Kind+" "+change.Issue)
		}
	}
	slices.Sort(kinds)
	if want := []string{"created " + madeKey, "membership " + child.Key}; !slices.Equal(kinds, want) {
		t.Fatalf("TEAM's feeds name %v, want %v: %+v", kinds, want, feeds)
	}
}

func newTriggerFeedRig(t *testing.T) *testserver.ControllerAPIRig {
	t.Helper()
	return testserver.NewControllerAPIRig(t, testserver.TestServerOptions{Settle: time.Hour})
}

func createFeedPriority(t *testing.T, rig *testserver.ControllerAPIRig, id, title string) {
	t.Helper()
	apitest.RequireTaken(t, "create priority "+id, rig.AsPerson(t, http.MethodPost, "/api/v1/priorities", map[string]any{"id": id, "title": title}), http.StatusCreated)
}

func patchFeedIssue(t *testing.T, rig *testserver.ControllerAPIRig, what, key string, fields map[string]any) {
	t.Helper()
	apitest.RequireTaken(t, what, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, fields), http.StatusOK)
}

func requireNoFeeds(t *testing.T, database *store.Store, what string, since int64) {
	t.Helper()
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("%s wrote feeds %+v, want none", what, feeds)
	}
}

func latestPriorityWrite(t *testing.T, database *store.Store, id string) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select id from events where type = 'priority.updated' and payload->>'id' = $1 order by id desc limit 1`, id)
}

func priorityRank(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var rank string
	if err := database.Pool.QueryRow(t.Context(), `select attributes->>'rank' from priority_nodes where id = $1 and kind = 'priority'`, id).Scan(&rank); err != nil {
		t.Fatalf("read the rank of priority %s: %v", id, err)
	}
	return rank
}

func requireOneIssueFeed(t *testing.T, database *store.Store, what string, since int64, eventType, project, issue, kind, text string) {
	t.Helper()
	feeds := requireOneFeedEach(t, database, what, since, eventType, sourceEventID(t, database, issue, eventType), kind, map[string][]string{project: {issue}})
	requireFeedText(t, what, feeds[project], text)
}

func requirePriorityFeeds(t *testing.T, database *store.Store, what string, since int64, id, text string, projects ...string) map[string]controllerFeed {
	t.Helper()
	want := map[string][]string{}
	for _, project := range projects {
		want[project] = []string{""}
	}
	feeds := requireOneFeedEach(t, database, what, since, "priority.updated", latestPriorityWrite(t, database, id), "priority", want)
	for _, feed := range feeds {
		requireFeedText(t, what, feed, text)
	}
	return feeds
}

// TestAnIssueCreatedUnderAnotherProjectsParentGivesOnlyItsProjectOneFeed: an issue created in BRK
// under a parent of OTH that has a priority and serves a priority, the new issue serving two
// priorities itself, gives BRK exactly one controller.feed, naming the new issue and its creation
// and neither the parent nor its title, and gives OTH none.
func TestAnIssueCreatedUnderAnotherProjectsParentGivesOnlyItsProjectOneFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	createFeedPriority(t, rig, "parent-work", "Parent work")
	createFeedPriority(t, rig, "child-work", "Child work")
	parent := rig.Issue(t, apitest.OtherControllerProject, "Parent in the other project", map[string]any{"priority": 2, "advances": []string{"parent-work"}})
	since := newestEventID(t, rig.Database)
	issue := rig.Issue(t, apitest.BrokerTestProject, "New child in this project", map[string]any{"parent": parent.Key, "advances": []string{"parent-work", "child-work"}})
	requireOneIssueFeed(t, rig.Database, "a create under another project's parent", since, "issue.created", apitest.BrokerTestProject, issue.Key, "created",
		"Created "+issue.Key+": New child in this project")
}

// TestEachCloseOfAnIssueGivesItsProjectOneFeed: a close gives the issue's project exactly one
// controller.feed naming the issue and its close, a reopen gives none, and a second close gives one
// more.
func TestEachCloseOfAnIssueGivesItsProjectOneFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	parent := rig.Issue(t, apitest.OtherControllerProject, "Parent of the closed issue", nil)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Close this child", map[string]any{"parent": parent.Key})
	text := "Closed " + issue.Key + ": Close this child"

	since := newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "a close", issue.Key, map[string]any{"status": "done"})
	requireOneIssueFeed(t, rig.Database, "a close", since, "issue.closed", apitest.BrokerTestProject, issue.Key, "closed", text)

	since = newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "a reopen", issue.Key, map[string]any{"status": "todo"})
	requireNoFeeds(t, rig.Database, "a reopen", since)
	patchFeedIssue(t, rig, "a second close", issue.Key, map[string]any{"status": "done"})
	requireOneIssueFeed(t, rig.Database, "a reopen and a second close", since, "issue.closed", apitest.BrokerTestProject, issue.Key, "closed", text)
}

// TestALevelChangeGivesEachProjectOneFeedForTheWholeCascade: an issue that leaves the parent its
// priority came from gives one controller.feed to each project whose open issues take the change:
// BRK's names the issue and its three children, OTH's names only OTH's grandchild and no issue of
// BRK, and neither names the child of OTH with a priority of its own.
func TestALevelChangeGivesEachProjectOneFeedForTheWholeCascade(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	ancestor := rig.Issue(t, apitest.BrokerTestProject, "Source of the priority level", map[string]any{"priority": 2})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Root of the cascade", map[string]any{"parent": ancestor.Key})
	var children []string
	for _, title := range []string{"First inheritor", "Second inheritor", "Third inheritor"} {
		children = append(children, rig.Issue(t, apitest.BrokerTestProject, title, map[string]any{"parent": parent.Key}).Key)
	}
	foreign := rig.Issue(t, apitest.OtherControllerProject, "Foreign inheritor", map[string]any{"parent": children[1]})
	own := rig.Issue(t, apitest.OtherControllerProject, "Not an inheritor", map[string]any{"parent": parent.Key, "priority": 3})

	const what = "a level change"
	since := newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "a move out from under the ancestor", parent.Key, map[string]any{"parent": nil})
	feeds := requireOneFeedEach(t, rig.Database, what, since, "issue.updated", sourceEventID(t, rig.Database, parent.Key, "issue.updated"), "level",
		map[string][]string{apitest.BrokerTestProject: append([]string{parent.Key}, children...), apitest.OtherControllerProject: {foreign.Key}})
	requireFeedText(t, what, feeds[apitest.BrokerTestProject],
		"The priority of "+parent.Key+" is now none\nThe priority of "+strings.Join(slices.Sorted(slices.Values(children)), ", ")+" is now none")
	requireFeedText(t, what, feeds[apitest.OtherControllerProject], "The priority of "+foreign.Key+" is now none")
	requireForeignWriteHidden(t, what, feeds[apitest.OtherControllerProject], append([]string{ancestor.Key, parent.Key, own.Key}, children...)...)
}

// TestAPriorityRenameGivesEachMemberProjectOneFeed: a rename of a priority that an issue of BRK
// serves, with children in BRK and OTH that serve it through that issue, gives each project one
// controller.feed naming the priority's old and new titles. The priority.updated event itself has
// no project, no issue and no notification.
func TestAPriorityRenameGivesEachMemberProjectOneFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	const id, what = "release", "a priority rename"
	createFeedPriority(t, rig, id, "Release candidate")
	parent := rig.Issue(t, apitest.BrokerTestProject, "Select a candidate", map[string]any{"advances": []string{id}})
	rig.Issue(t, apitest.OtherControllerProject, "Package the candidate", map[string]any{"parent": parent.Key})
	rig.Issue(t, apitest.BrokerTestProject, "Publish the candidate", map[string]any{"parent": parent.Key})

	since := newestEventID(t, rig.Database)
	apitest.RequireTaken(t, what, rig.AsPerson(t, http.MethodPatch, "/api/v1/priorities/"+id, map[string]any{"title": "Stable release"}), http.StatusOK)
	feeds := requirePriorityFeeds(t, rig.Database, what, since, id, "Renamed priority Release candidate to Stable release",
		apitest.BrokerTestProject, apitest.OtherControllerProject)
	for _, feed := range feeds {
		requireChange(t, what, feed, "priority", "", "title", "Stable release")
	}
	var ownerless, quiet bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select project_key is null and issue_key is null, not notify from events where id = $1`,
		latestPriorityWrite(t, rig.Database, id)).Scan(&ownerless, &quiet); err != nil || !ownerless || !quiet {
		t.Fatalf("the rename's priority.updated: without project and issue %t, without notification %t, err %v", ownerless, quiet, err)
	}
}

// TestAMoveUnderAnotherParentGivesOnlyTheMovedIssuesProjectOneFeed: an issue of BRK that moves from
// one parent of OTH to another changes the priority that it and its grandchild in BRK serve. BRK
// gets one controller.feed naming the issue and the priority it now serves, and no second copy for
// the grandchild; OTH, whose issues serve what they served, gets none. The issue serving the old
// priority itself then gives BRK one more feed, naming both priorities.
func TestAMoveUnderAnotherParentGivesOnlyTheMovedIssuesProjectOneFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	createFeedPriority(t, rig, "old-work", "Work before the move")
	createFeedPriority(t, rig, "new-work", "Work after the move")
	old := rig.Issue(t, apitest.OtherControllerProject, "Former parent", map[string]any{"advances": []string{"old-work"}})
	next := rig.Issue(t, apitest.OtherControllerProject, "New parent", map[string]any{"advances": []string{"new-work"}})
	child := rig.Issue(t, apitest.BrokerTestProject, "Moved child", map[string]any{"parent": old.Key})
	rig.Issue(t, apitest.BrokerTestProject, "Grandchild stays with child", map[string]any{"parent": child.Key})

	since := newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "a move under another parent", child.Key, map[string]any{"parent": next.Key})
	feeds := requireOneFeedEach(t, rig.Database, "a move under another parent", since, "issue.updated", sourceEventID(t, rig.Database, child.Key, "issue.updated"), "membership",
		map[string][]string{apitest.BrokerTestProject: {child.Key}})
	requireFeedText(t, "a move under another parent", feeds[apitest.BrokerTestProject], child.Key+" now serves Work after the move")

	since = newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "the moved issue serves the old priority itself", child.Key, map[string]any{"advances": []string{"old-work", "new-work"}})
	feeds = requireOneFeedEach(t, rig.Database, "a priority served again", since, "issue.updated", sourceEventID(t, rig.Database, child.Key, "issue.updated"), "membership",
		map[string][]string{apitest.BrokerTestProject: {child.Key, child.Key}})
	requireFeedText(t, "a priority served again", feeds[apitest.BrokerTestProject], child.Key+" now serves Work after the move, Work before the move")
}

// TestAPriorityDeletionReachesAProjectWhoseOnlyMemberIsAClosedInheritor: the deletion of a priority
// that an open issue of BRK serves gives one controller.feed to BRK and one to OTH, whose only issue
// serving the priority serves it through BRK's issue and is closed, each naming the deleted
// priority. Both issues stay recorded as the priority's issues.
func TestAPriorityDeletionReachesAProjectWhoseOnlyMemberIsAClosedInheritor(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	const id, what = "retire", "a priority deletion"
	createFeedPriority(t, rig, id, "Retire this priority")
	parent := rig.Issue(t, apitest.BrokerTestProject, "Own member", map[string]any{"advances": []string{id}})
	child := rig.Issue(t, apitest.OtherControllerProject, "Inherited member", map[string]any{"parent": parent.Key})
	patchFeedIssue(t, rig, "close the inherited member", child.Key, map[string]any{"status": "done"})

	since := newestEventID(t, rig.Database)
	apitest.RequireTaken(t, what, rig.AsPerson(t, http.MethodDelete, "/api/v1/priorities/"+id, nil), http.StatusNoContent)
	feeds := requirePriorityFeeds(t, rig.Database, what, since, id, "Deleted priority Retire this priority", apitest.BrokerTestProject, apitest.OtherControllerProject)
	for _, feed := range feeds {
		requireChange(t, what, feed, "priority", "", "deleted", "true")
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from priority_members where priority_id = $1`, id); got != 2 {
		t.Fatalf("the deleted priority keeps %d issues, want 2", got)
	}
}

// TestStatusRankCommentPlanAndPriorityDetailEditsGiveNoFeed: a status change that keeps an issue's
// priority, a move of the issue in its project's order, a comment, a plan, and an edit of a
// priority's owner and description that keeps its title give no project a controller.feed.
func TestStatusRankCommentPlanAndPriorityDetailEditsGiveNoFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	const id = "quiet"
	createFeedPriority(t, rig, id, "Quiet priority")
	issue := rig.Issue(t, apitest.BrokerTestProject, "Ordinary issue updates", map[string]any{"advances": []string{id}, "priority": 1})
	neighbour := rig.Issue(t, apitest.BrokerTestProject, "The next issue on the board", nil)

	since := newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "a status change that keeps the priority", issue.Key, map[string]any{"status": "in_progress", "priority": 1})
	patchFeedIssue(t, rig, "a move in the project's order", issue.Key, map[string]any{"rank": map[string]string{"after": neighbour.Key}})
	apitest.RequireTaken(t, "comment", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Work continues."}), http.StatusCreated)
	apitest.RequireTaken(t, "write the plan", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "plan.md", "content": "# Plan\n"}), http.StatusCreated)
	apitest.RequireTaken(t, "edit the priority's details", rig.AsPerson(t, http.MethodPatch, "/api/v1/priorities/"+id,
		map[string]any{"title": "Quiet priority", "owner": "bob", "description": "Just details."}), http.StatusOK)
	requireNoFeeds(t, rig.Database, "writes that create, close or change no priority", since)
}

// TestACloseThatChangesTheIssuesPriorityGivesOneFeed: a close that also sets the issue's own
// priority gives its project one controller.feed naming the close and the new priority.
func TestACloseThatChangesTheIssuesPriorityGivesOneFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	const what = "a close with a priority change"
	issue := rig.Issue(t, apitest.BrokerTestProject, "Close and reprioritize", map[string]any{"priority": 3})
	since := newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, what, issue.Key, map[string]any{"status": "done", "priority": 1})
	feeds := requireOneFeedEach(t, rig.Database, what, since, "issue.closed", sourceEventID(t, rig.Database, issue.Key, "issue.closed"), "closed",
		map[string][]string{apitest.BrokerTestProject: {issue.Key}})
	requireFeedText(t, what, feeds[apitest.BrokerTestProject], "Closed "+issue.Key+": Close and reprioritize\nThe own priority of "+issue.Key+" is now P1")
	requireChange(t, what, feeds[apitest.BrokerTestProject], "level", issue.Key, "priority", "P1")
}

// TestAWriteRefusedAtCommitLeavesNoFeed: a close whose commit a deferred constraint refuses on the
// controller.feed it writes answers 500 and leaves the issue open, with no new event and no feed.
// Once the constraint is gone, the same close writes exactly one feed.
func TestAWriteRefusedAtCommitLeavesNoFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Refuse this close at commit", nil)
	since := newestEventID(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "a function that refuses a feed", `
		create function refuse_feed_commit() returns trigger language plpgsql as $$
		begin raise exception 'test refuses the feed at commit'; end; $$`)
	apitest.SeedExec(t, rig.Database, "a deferred constraint on each feed", `
		create constraint trigger refuse_feed_commit after insert on events
		deferrable initially deferred for each row when (new.type = 'controller.feed')
		execute function refuse_feed_commit()`)
	apitest.RequireTaken(t, "a close refused at commit", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"}),
		http.StatusInternalServerError)
	var status string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue.Key).Scan(&status); err != nil || status != "triage" {
		t.Fatalf("the refused close left %s %q, err %v; want triage", issue.Key, status, err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and issue_key = $2`, since, issue.Key); got != 0 {
		t.Fatalf("the refused close left %d events of %s, want none", got, issue.Key)
	}
	requireNoFeeds(t, rig.Database, "a close refused at commit", since)

	apitest.SeedExec(t, rig.Database, "remove the deferred refusal", `drop trigger refuse_feed_commit on events`)
	patchFeedIssue(t, rig, "the close again", issue.Key, map[string]any{"status": "done"})
	requireOneIssueFeed(t, rig.Database, "the close again", since, "issue.closed", apitest.BrokerTestProject, issue.Key, "closed",
		"Closed "+issue.Key+": Refuse this close at commit")
}

// TestAPriorityRenameAndMoveInOneEditGivesOneFeedNamingBoth: one edit that renames a priority and
// moves it in the priority order gives BRK, whose issue serves it, one controller.feed naming the
// rename and the move, and gives OTH, whose issue serves another priority, none.
func TestAPriorityRenameAndMoveInOneEditGivesOneFeedNamingBoth(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	const what = "a rename and a move"
	createFeedPriority(t, rig, "first", "Already first")
	createFeedPriority(t, rig, "moved", "Old title")
	rig.Issue(t, apitest.BrokerTestProject, "Member of moved only", map[string]any{"advances": []string{"moved"}})
	rig.Issue(t, apitest.OtherControllerProject, "Member of first only", map[string]any{"advances": []string{"first"}})
	before := priorityRank(t, rig.Database, "moved")

	since := newestEventID(t, rig.Database)
	apitest.RequireTaken(t, what, rig.AsPerson(t, http.MethodPatch, "/api/v1/priorities/moved",
		map[string]any{"title": "New title", "rank": map[string]any{"before": "first"}}), http.StatusOK)
	after := priorityRank(t, rig.Database, "moved")
	if after == "" || after >= before {
		t.Fatalf("the priority's rank moved from %q to %q, want an earlier rank", before, after)
	}
	feeds := requireOneFeedEach(t, rig.Database, what, since, "priority.updated", latestPriorityWrite(t, rig.Database, "moved"), "priority",
		map[string][]string{apitest.BrokerTestProject: {"", ""}})
	feed := feeds[apitest.BrokerTestProject]
	requireFeedText(t, what, feed, "Renamed priority Old title to New title\nMoved priority New title in the priority order")
	want := []model.ControllerFeedChange{
		{Kind: "priority", Priority: "moved", Title: "New title", Field: "title", Before: new("Old title"), After: new("New title")},
		{Kind: "priority", Priority: "moved", Title: "New title", Field: "rank", Before: &before, After: &after},
	}
	if !reflect.DeepEqual(feed.payload.Changes, want) {
		t.Errorf("%s: BRK's feed names changes %+v, want %+v", what, feed.payload.Changes, want)
	}
}

// TestAFeedToAnotherProjectNamesNoPrivateSourceOrWriter: a change of the priority of an issue of a
// private project gives BRK, whose public child takes the change, a controller.feed that names only
// the child and the system writer, and nothing of the private issue, its title, the writer's
// working directory or the private project. The private project's own feed keeps the writer and its
// origin.
func TestAFeedToAnotherProjectNamesNoPrivateSourceOrWriter(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	rig.MakePrivate(t)
	const title, cwd, what = "Private source plan", "/workspace/private-plan", "a private issue's priority change"
	source := rig.Issue(t, apitest.PrivateTestProject, title, map[string]any{"priority": 1})
	child := rig.Issue(t, apitest.BrokerTestProject, "Public inheritor", map[string]any{"parent": source})

	since := newestEventID(t, rig.Database)
	apitest.RequireTaken(t, what, rig.Send(t, apitest.NamingToken, http.MethodPatch, "/api/v1/issues/"+source, map[string]any{
		"priority": 2,
		"actor": map[string]any{
			"kind": "session", "id": apitest.BrokerTestSession,
			"origin": map[string]any{"cwd": cwd, "session_title": title},
		},
	}), http.StatusOK)
	feeds := requireOneFeedEach(t, rig.Database, what, since, "issue.updated", sourceEventID(t, rig.Database, source, "issue.updated"), "level",
		map[string][]string{apitest.PrivateTestProject: {source}, apitest.BrokerTestProject: {child}})
	public := feeds[apitest.BrokerTestProject]
	requireFeedText(t, what, public, "The priority of "+child+" is now P2")
	requireForeignWriteHidden(t, what, public, source)
	encoded, err := json.Marshal(public.payload)
	if err != nil {
		t.Fatalf("encode BRK's feed: %v", err)
	}
	for _, secret := range []string{source, title, cwd, apitest.PrivateTestProject} {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("%s: BRK's feed names %q: %s", what, secret, encoded)
		}
	}
	private := feeds[apitest.PrivateTestProject]
	requireFeedText(t, what, private, "The own priority of "+source+" is now P2")
	if writer := private.payload.Write.Actor; writer.Kind != "session" || writer.ID != apitest.BrokerTestSession || writer.Origin == nil || writer.Origin.Cwd != cwd ||
		writer.Project == nil || *writer.Project != apitest.PrivateTestProject {
		t.Errorf("%s: the private project's own feed names the writer %+v, want session %s with cwd %s in %s", what, writer, apitest.BrokerTestSession, cwd, apitest.PrivateTestProject)
	}
}
