//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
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
	raw     []byte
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
		if err := rows.Scan(&feed.id, &project, &notify, &feed.raw); err != nil {
			t.Fatalf("read a controller feed: %v", err)
		}
		decoder := json.NewDecoder(bytes.NewReader(feed.raw))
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

// requireNoPriorityNamed holds that each feed names in line only the issues of its changes of kind, that each of those
// changes holds an issue alone, and that nothing in the stored payload names board or a title it has had.
func requireNoPriorityNamed(t *testing.T, what string, feeds map[string]controllerFeed, kind, line string) {
	t.Helper()
	for project, feed := range feeds {
		want := fmt.Sprintf(line, strings.Join(feedIssues(feed, kind), ", "))
		if !slices.Contains(strings.Split(feed.payload.Text, "\n"), want) {
			t.Errorf("%s: %s's feed says %q, want the line %q", what, project, feed.payload.Text, want)
		}
		for _, change := range feed.payload.Changes {
			if change.Kind == kind && change != (model.ControllerFeedChange{Kind: kind, Issue: change.Issue}) {
				t.Errorf("%s: %s's feed holds the %s change %+v, want an issue alone", what, project, kind, change)
			}
		}
		if bytes.Contains(feed.raw, []byte("board")) {
			t.Errorf("%s: %s's feed names the priority: %s", what, project, feed.raw)
		}
	}
}

// requireLevel holds that feed names issue's change of level once, with field and after.
func requireLevel(t *testing.T, what string, feed controllerFeed, issue, field, after string) {
	t.Helper()
	var got []model.ControllerFeedChange
	for _, change := range feed.payload.Changes {
		if change.Kind == "level" && change.Issue == issue {
			got = append(got, change)
		}
	}
	if len(got) != 1 || got[0].Field != field || got[0].After == nil || *got[0].After != after {
		t.Errorf("%s: %s's feed names the level changes %+v of %s, want one with field %q and after %q", what, feed.payload.Project, got, issue, field, after)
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

// requireFeedText holds that feed's message reads want, which names the issue and what changed.
func requireFeedText(t *testing.T, what string, feed controllerFeed, want string) {
	t.Helper()
	if feed.payload.Text != want {
		t.Errorf("%s: %s's feed reads %q, want %q", what, feed.payload.Project, feed.payload.Text, want)
	}
}

// feedWrites makes the issue and priority writes of a controller feed test as alice. With a tally,
// each write then waits until the process counted every event it stored, each feed among them.
type feedWrites struct {
	t       *testing.T
	handler http.Handler
	tally   *apitest.EventTally
}

func (w feedWrites) counted(what string) {
	w.t.Helper()
	if w.tally != nil {
		w.tally.AwaitCounted(w.t, what)
	}
}

func (w feedWrites) create(fields map[string]any) model.Issue {
	w.t.Helper()
	created := apitest.DispatchRequest(w.t, w.handler, http.MethodPost, "/api/v1/issues", fields, "alice")
	apitest.RequireTaken(w.t, "create "+fields["title"].(string), created, http.StatusCreated)
	w.counted("create " + fields["title"].(string))
	return apitest.DecodeBody[model.Issue](w.t, created)
}

func (w feedWrites) patch(what, key string, fields map[string]any) {
	w.t.Helper()
	apitest.RequireTaken(w.t, what, apitest.DispatchRequest(w.t, w.handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice"), http.StatusOK)
	w.counted(what)
}

func (w feedWrites) priority(what, method, path string, fields map[string]any, status int) {
	w.t.Helper()
	apitest.RequireTaken(w.t, what, apitest.DispatchRequest(w.t, w.handler, method, path, fields, "alice"), status)
	w.counted(what)
}

func (w feedWrites) serve(what, key string, priorities ...string) {
	w.t.Helper()
	w.patch(what, key, map[string]any{"advances": priorities, "advances_revision": apitest.ReadIssue(w.t, w.handler, key, "alice").AdvancesRevision})
}

// TestDispatchWritesOneControllerFeedPerAffectedProjectForEachCreationCloseAndPriorityChange: an
// issue created or closed, a change of an issue's own priority that issues below it in two
// projects take, a move under another parent that changes an issue's inherited priority, a change
// of which priorities an issue serves, a move under a parent that serves a priority, and a rename,
// a move and a deletion of a priority that open issues serve each write exactly one
// controller.feed to each project they touch, naming the write's event. A feed of another project
// names only that project's issues, and the writer as the feed's system actor. No feed names a
// priority: for a change of one, or of those an issue serves, it names the issues of its project
// that the change touches. The process that made the write counts each feed once. A title edit, an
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
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "ACME", "OTHER", "UNRELATED", "SERVES", "QUIET")
	apitest.PublishControllers(t, database, "ACME", "OTHER", "UNRELATED", "SERVES")
	tally, end := apitest.TallyEvents(t, deps.Events, database)
	t.Cleanup(end)
	w := feedWrites{t: t, handler: handler, tally: tally}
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
	requireLevel(t, "an own priority change", leveled["ACME"], root.Key, "priority", "P1")
	requireLevel(t, "an own priority change", leveled["ACME"], sameChild.Key, "resolved_priority", "P1")
	requireLevel(t, "an own priority change", leveled["OTHER"], otherChild.Key, "resolved_priority", "P1")
	if actor := leveled["ACME"].payload.Write.Actor; actor.Kind != alice.Kind || actor.ID != alice.ID {
		t.Errorf("an own priority change: ACME's feed names the writer %+v, want %+v", leveled["ACME"].payload.Write.Actor, alice)
	}
	requireForeignWriteHidden(t, "an own priority change", leveled["OTHER"], root.Key)

	since = newestEventID(t, database)
	patch("a move under the root", loose.Key, map[string]any{"parent": root.Key})
	requireOneFeedEach(t, database, "an inherited priority change", since, "issue.updated", sourceEventID(t, database, loose.Key, "issue.updated"), "level",
		map[string][]string{"OTHER": {loose.Key}})

	priority("create a priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
	serve("the serving child serves the board", servingChild.Key, "board")
	since = newestEventID(t, database)
	serve("the root serves the board", root.Key, "board")
	served := requireOneFeedEach(t, database, "a membership change", since, "issue.updated", sourceEventID(t, database, root.Key, "issue.updated"), "membership",
		map[string][]string{"ACME": {root.Key}, "OTHER": {otherChild.Key, ownChild.Key, loose.Key}})
	requireForeignWriteHidden(t, "a membership change", served["OTHER"], root.Key)
	requireNoPriorityNamed(t, "a membership change", served, "membership", "The strategic priorities of %s changed")

	wanderer := create(map[string]any{"project": "ACME", "title": "An issue that moves under the board"})
	wandererChild := create(map[string]any{"project": "UNRELATED", "title": "A child that moves with it", "parent": wanderer.Key, "priority": 3})
	since = newestEventID(t, database)
	patch("a move under a parent that serves the board", wanderer.Key, map[string]any{"parent": root.Key})
	moved := requireOneFeedEach(t, database, "a move under a serving parent", since, "issue.updated", sourceEventID(t, database, wanderer.Key, "issue.updated"), "membership",
		map[string][]string{"ACME": {wanderer.Key}, "UNRELATED": {wandererChild.Key}})
	requireForeignWriteHidden(t, "a move under a serving parent", moved["UNRELATED"], wanderer.Key, root.Key)
	requireNoPriorityNamed(t, "a move under a serving parent", moved, "membership", "The strategic priorities of %s changed")

	since = newestEventID(t, database)
	priority("a description edit", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"description": "Ship the board."}, http.StatusOK)
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("a priority description edit wrote feeds %+v, want none", feeds)
	}

	priorityWrite := func() int64 {
		t.Helper()
		return apitest.CountRows(t, database, `select id from events where type = 'priority.updated' and payload->>'id' = 'board' order by id desc limit 1`)
	}
	serving := map[string][]string{
		"ACME": {root.Key, sameChild.Key, wanderer.Key}, "OTHER": {otherChild.Key, ownChild.Key, loose.Key},
		"SERVES": {servingChild.Key}, "UNRELATED": {wandererChild.Key},
	}
	since = newestEventID(t, database)
	priority("a rename", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"}, http.StatusOK)
	renamed := requireOneFeedEach(t, database, "a priority rename", since, "priority.updated", priorityWrite(), "priority", serving)
	requireNoPriorityNamed(t, "a priority rename", renamed, "priority", "A strategic priority of %s changed")

	since = newestEventID(t, database)
	priority("a rename to the title it has", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"}, http.StatusOK)
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("a rename to the title the priority has wrote feeds %+v, want none", feeds)
	}

	priority("create a second priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "later", "title": "Later"}, http.StatusCreated)
	since = newestEventID(t, database)
	priority("a move", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"rank": map[string]any{"after": "later"}}, http.StatusOK)
	reordered := requireOneFeedEach(t, database, "a priority move", since, "priority.updated", priorityWrite(), "priority", serving)
	requireNoPriorityNamed(t, "a priority move", reordered, "priority", "A strategic priority of %s changed")

	since = newestEventID(t, database)
	priority("a deletion", http.MethodDelete, "/api/v2/priorities/board", nil, http.StatusNoContent)
	deleted := requireOneFeedEach(t, database, "a priority deletion", since, "priority.updated", priorityWrite(), "priority", serving)
	requireNoPriorityNamed(t, "a priority deletion", deleted, "priority", "A strategic priority of %s changed")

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
// through its parent, a rename of that priority and an issue closed, each naming its issue and
// what changed.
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
			apitest.PublishControllers(t, database, "LONE")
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
			apitest.PublishControllers(t, database, "HUB")
			w := feedWrites{t: t, handler: handler}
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
	w.priority("create a priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)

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
	requireFeedText(t, "a membership change", feeds["LONE"], "The strategic priorities of "+child.Key+" changed")

	since = newestEventID(t, database)
	w.priority("a rename", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"}, http.StatusOK)
	feeds = requireOneFeedEach(t, database, "a priority rename", since, "priority.updated",
		apitest.CountRows(t, database, `select id from events where type = 'priority.updated' and payload->>'id' = 'board' order by id desc limit 1`),
		"priority", map[string][]string{"HUB": {root.Key}, "LONE": {child.Key}})
	requireFeedText(t, "a priority rename", feeds["LONE"], "A strategic priority of "+child.Key+" changed")

	since = newestEventID(t, database)
	w.patch("a close", child.Key, map[string]any{"status": "done"})
	feeds = requireOneFeedEach(t, database, "a close", since, "issue.closed",
		sourceEventID(t, database, child.Key, "issue.closed"), "closed", map[string][]string{"LONE": {child.Key}})
	requireFeedText(t, "a close", feeds["LONE"], "Closed "+child.Key+": A child of the root")
}

// TestAPriorityChangeReachesAProjectWhoseOnlyServingIssueIsClosed: a rename, a move and a deletion
// of a priority each give exactly one controller.feed to DONE, whose only issue that serves the
// priority is closed, as to OPEN, whose issue that serves it is open, each naming the issue of its
// project that serves the priority.
//
// Negative control: with the open-issue filter of 20261231161220_controller_feed_recipient_check
// on the projects a priority.updated reaches, each step's feeds go to OPEN alone.
func TestAPriorityChangeReachesAProjectWhoseOnlyServingIssueIsClosed(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		what, method, path string
		fields             map[string]any
		status             int
	}{
		{"a rename", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"}, http.StatusOK},
		{"a move", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"rank": map[string]any{"after": "later"}}, http.StatusOK},
		{"a deletion", http.MethodDelete, "/api/v2/priorities/board", nil, http.StatusNoContent},
	} {
		t.Run(step.what, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			apitest.CreateTestProject(t, handler, "DONE", "OPEN")
			apitest.PublishControllers(t, database, "DONE", "OPEN")
			w := feedWrites{t: t, handler: handler}
			w.priority("create a priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
			w.priority("create a second priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "later", "title": "Later"}, http.StatusCreated)
			closed := w.create(map[string]any{"project": "DONE", "title": "A served issue that is done"})
			open := w.create(map[string]any{"project": "OPEN", "title": "A served issue that is open"})
			w.serve("the closed issue serves the board", closed.Key, "board")
			w.serve("the open issue serves the board", open.Key, "board")
			w.patch("close the issue that serves the board", closed.Key, map[string]any{"status": "done"})

			since := newestEventID(t, database)
			w.priority(step.what, step.method, step.path, step.fields, step.status)
			feeds := requireOneFeedEach(t, database, step.what, since, "priority.updated",
				apitest.CountRows(t, database, `select id from events where type = 'priority.updated' and payload->>'id' = 'board' order by id desc limit 1`),
				"priority", map[string][]string{"DONE": {closed.Key}, "OPEN": {open.Key}})
			for project, key := range map[string]string{"DONE": closed.Key, "OPEN": open.Key} {
				requireFeedText(t, step.what+" for "+project, feeds[project], "A strategic priority of "+key+" changed")
			}
		})
	}
}

// TestAnAdvancesWriteThatChangesNoMembershipGivesNoControllerFeed: an issue that starts to serve
// itself a priority it serves through its parent, or stops serving it itself while its parent still
// serves it, changes its `advances` and no priority's issues, and no project gets a
// controller.feed. Serving a priority it did not serve then gives its project one, naming the
// issue.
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
			apitest.PublishControllers(t, database, "BOARD", "TEAM")
			w := feedWrites{t: t, handler: handler}
			w.priority("create a priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
			w.priority("create a second priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "later", "title": "Later"}, http.StatusCreated)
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
				map[string][]string{"TEAM": {child.Key}})
			requireFeedText(t, "a membership change", feeds["TEAM"], "The strategic priorities of "+child.Key+" changed")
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
		apitest.PublishControllers(t, database, "SECRET", "TEAM")
	}
	w := feedWrites{t: t, handler: handler}
	parent := w.create(map[string]any{"project": "SECRET", "title": "A parent in one project"})
	child := w.create(map[string]any{"project": "TEAM", "title": "A child in another project", "parent": parent.Key})
	w.priority("create a priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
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
	if answer, early := storetest.WaitForQueuedBehind(t, made, store.BackendPID(write), written); early {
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

// TestAPriorityEditThatGivesNoFeedWaitsForNoProjectRow: a description edit of a priority that an
// issue of TEAM serves gives no feed, so it commits while another write holds TEAM's row. A rename
// of the same priority, the control, waits for the row and then gives TEAM its feed.
func TestAPriorityEditThatGivesNoFeedWaitsForNoProjectRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TEAM")
	w := feedWrites{t: t, handler: handler}
	served := w.create(map[string]any{"project": "TEAM", "title": "An issue that serves the board"})
	w.priority("create a priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "board", "title": "The board"}, http.StatusCreated)
	w.serve(served.Key+" serves the board", served.Key, "board")
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, edit := range []struct {
		what  string
		patch prioritystore.AttributesPatch
		waits bool
		feeds int
	}{
		{"a description edit", prioritystore.AttributesPatch{Description: new("What the board is for")}, false, 0},
		{"a rename", prioritystore.AttributesPatch{Title: new("The renamed board")}, true, 1},
	} {
		since := newestEventID(t, database)
		held, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the write that holds TEAM's row: %v", edit.what, err)
		}
		defer held.Rollback(ctx)
		if _, err := held.Exec(ctx, `select 1 from projects where key = 'TEAM' for no key update`); err != nil {
			t.Fatalf("%s: hold TEAM's row: %v", edit.what, err)
		}
		write, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin: %v", edit.what, err)
		}
		defer write.Rollback(ctx)
		if err := prioritystore.SetAttributes(ctx, write, "board", edit.patch, alice, time.Now().UTC()); err != nil {
			t.Fatalf("%s: write the board: %v", edit.what, err)
		}
		written := make(chan error, 1)
		go func() {
			_, err := events.NewBroker().Append(ctx, write, model.PriorityUpdated.New(model.Event{}, alice,
				model.PriorityEventPayload{ID: "board", Change: model.PriorityChanged}))
			if err == nil {
				err = write.Commit(ctx)
			}
			written <- err
		}()
		answer, early := storetest.WaitForQueuedBehind(t, held, write.Conn().PgConn().PID(), written)
		switch {
		case early && edit.waits:
			t.Errorf("%s ended without waiting for TEAM's row: %v", edit.what, answer)
		case !early && !edit.waits:
			t.Errorf("%s gives no feed, yet it waited for TEAM's row", edit.what)
		}
		if err := held.Rollback(ctx); err != nil {
			t.Fatalf("%s: release TEAM's row: %v", edit.what, err)
		}
		if !early {
			answer = testwait.Receive(t, edit.what, written)
		}
		if answer != nil {
			t.Fatalf("%s: %v", edit.what, answer)
		}
		if feeds := feedsSince(t, database, since); len(feeds["TEAM"]) != edit.feeds || len(feeds) > 1 {
			t.Errorf("%s wrote the feeds %+v, want %d to TEAM alone", edit.what, feeds, edit.feeds)
		}
	}
}
