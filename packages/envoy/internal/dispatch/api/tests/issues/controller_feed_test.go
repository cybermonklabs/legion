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

// priorityChange is what a feed says of the issues that a change of a strategic priority, or of what an
// issue serves, touches: the kind and the field or after of the change that it holds for each issue, and
// its line for the issues, which says what changed and names no priority.
type priorityChange struct {
	kind, field, after string
	line               func(issues string, one bool) string
}

// holds reports whether change is this kind of change of its issue alone.
func (c priorityChange) holds(change model.ControllerFeedChange) bool {
	after := ""
	if change.After != nil {
		after = *change.After
	}
	return change.Kind == c.kind && change.Field == c.field && after == c.after && change.Issue != "" &&
		change.Title == "" && change.Priority == "" && change.Before == nil
}

func verb(one bool, single, plural string) string {
	if one {
		return single
	}
	return plural
}

// priorityEdit is what a feed says of the issues that serve a priority that a write renamed, moved or deleted.
func priorityEdit(field, done string) priorityChange {
	return priorityChange{kind: "priority", field: field, line: func(issues string, one bool) string {
		return "A strategic priority that " + issues + verb(one, " serves", " serve") + " was " + done
	}}
}

// servedChange is what a feed says of the issues whose strategic priorities a write changed.
func servedChange(after, single, plural string) priorityChange {
	return priorityChange{kind: "membership", after: after, line: func(issues string, one bool) string {
		return issues + verb(one, single, plural)
	}}
}

var (
	renamedPriority    = priorityEdit("title", "renamed")
	movedPriority      = priorityEdit("rank", "moved to another rank")
	deletedPriority    = priorityEdit("deleted", "deleted")
	servesAnother      = servedChange("serves", " now serves another strategic priority", " now serve another strategic priority")
	servesNoLonger     = servedChange("does not serve", " no longer serves a strategic priority", " no longer serve a strategic priority")
	servesDirectly     = servedChange("serves directly", " now serves directly a strategic priority that it served through an issue above it", "")
	servesThroughAbove = servedChange("serves through an issue above", " now serves through an issue above it a strategic priority that it served directly", "")
)

// requireNoPriorityNamed holds that each feed says said's line of the issues of its changes of said's kind,
// that each of those changes is said's change of its issue alone, and that nothing in the stored payload
// names board or a title it has had.
func requireNoPriorityNamed(t *testing.T, what string, feeds map[string]controllerFeed, said priorityChange) {
	t.Helper()
	for project, feed := range feeds {
		issues := feedIssues(feed, said.kind)
		want := said.line(strings.Join(issues, ", "), len(issues) == 1)
		if !slices.Contains(strings.Split(feed.payload.Text, "\n"), want) {
			t.Errorf("%s: %s's feed says %q, want the line %q", what, project, feed.payload.Text, want)
		}
		for _, change := range feed.payload.Changes {
			if change.Kind == said.kind && !said.holds(change) {
				t.Errorf("%s: %s's feed holds the %s change %+v, want its issue alone with field %q and after %q", what, project, said.kind, change, said.field, said.after)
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

// TestDispatchWritesOneControllerFeedPerAffectedProjectForEachCreationCloseAndPriorityChange: an
// issue created or closed, a change of an issue's own priority that issues below it in two
// projects take, a move under another parent that changes an issue's inherited priority, a change
// of which priorities an issue serves, a move under a parent that serves a priority, an issue that
// stops serving a priority, an issue that comes to serve directly a priority that it served through
// its parent and the reverse, and a rename, a move and a deletion of a priority that open issues
// serve each write exactly one controller.feed to each project they touch whose controller a daemon
// published, naming the write's event. A feed of another project names only that project's issues,
// and the writer as the feed's system actor. No feed names a priority: for a change of one, or of
// those an issue serves, it names the issues of its project that the change touches, and says what
// changed, in its line and in the change that it holds for each issue. The process that made the
// write counts each feed once. A title edit, an edit of a priority's description, a rename to the
// title a priority has, a project whose issues serve the priority already, a project nobody
// touched and a project with no published controller get none.
//
// Negative controls: without the migration's trigger, every step that wants a feed fails on the
// projects it reaches; with its WHEN letting a quiet issue.updated through, the own-priority step
// fails on two feeds for OTHER; without the published-controller filter, QUIET's create gets one.
func TestDispatchWritesOneControllerFeedPerAffectedProjectForEachCreationCloseAndPriorityChange(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "ACME", "OTHER", "UNRELATED", "SERVES", "QUIET")
	apitest.PublishControllers(t, database, "ACME", "OTHER", "UNRELATED", "SERVES")
	tally, end := apitest.TallyEvents(t, deps.Events, database)
	t.Cleanup(end)
	counted := func(what string) {
		t.Helper()
		tally.AwaitCounted(t, what)
	}
	create := func(fields map[string]any) model.Issue {
		t.Helper()
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		apitest.RequireTaken(t, "create "+fields["title"].(string), created, http.StatusCreated)
		counted("create " + fields["title"].(string))
		return apitest.DecodeBody[model.Issue](t, created)
	}
	patch := func(what, key string, fields map[string]any) {
		t.Helper()
		apitest.RequireTaken(t, what, apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice"), http.StatusOK)
		counted(what)
	}
	priority := func(what, method, path string, fields map[string]any, status int) {
		t.Helper()
		apitest.RequireTaken(t, what, apitest.DispatchRequest(t, handler, method, path, fields, "alice"), status)
		counted(what)
	}
	serve := func(what, key string, priorities ...string) {
		t.Helper()
		patch(what, key, map[string]any{"advances": append([]string{}, priorities...), "advances_revision": apitest.ReadIssue(t, handler, key, "alice").AdvancesRevision})
	}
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
	requireNoPriorityNamed(t, "a membership change", served, servesAnother)

	wanderer := create(map[string]any{"project": "ACME", "title": "An issue that moves under the board"})
	wandererChild := create(map[string]any{"project": "UNRELATED", "title": "A child that moves with it", "parent": wanderer.Key, "priority": 3})
	since = newestEventID(t, database)
	patch("a move under a parent that serves the board", wanderer.Key, map[string]any{"parent": root.Key})
	moved := requireOneFeedEach(t, database, "a move under a serving parent", since, "issue.updated", sourceEventID(t, database, wanderer.Key, "issue.updated"), "membership",
		map[string][]string{"ACME": {wanderer.Key}, "UNRELATED": {wandererChild.Key}})
	requireForeignWriteHidden(t, "a move under a serving parent", moved["UNRELATED"], wanderer.Key, root.Key)
	requireNoPriorityNamed(t, "a move under a serving parent", moved, servesAnother)

	since = newestEventID(t, database)
	serve("the root stops serving the board", root.Key)
	left := requireOneFeedEach(t, database, "a membership loss", since, "issue.updated", sourceEventID(t, database, root.Key, "issue.updated"), "membership",
		map[string][]string{"ACME": {root.Key}, "OTHER": {otherChild.Key, ownChild.Key, loose.Key}, "UNRELATED": {wandererChild.Key}})
	requireForeignWriteHidden(t, "a membership loss", left["OTHER"], root.Key)
	requireForeignWriteHidden(t, "a membership loss", left["UNRELATED"], wanderer.Key, root.Key)
	requireNoPriorityNamed(t, "a membership loss", left, servesNoLonger)
	serve("the root serves the board again", root.Key, "board")

	since = newestEventID(t, database)
	serve("the same child serves the board directly", sameChild.Key, "board")
	direct := requireOneFeedEach(t, database, "a direct membership", since, "issue.updated", sourceEventID(t, database, sameChild.Key, "issue.updated"), "membership",
		map[string][]string{"ACME": {sameChild.Key}})
	requireNoPriorityNamed(t, "a direct membership", direct, servesDirectly)

	since = newestEventID(t, database)
	serve("the same child serves the board through the root again", sameChild.Key)
	inherited := requireOneFeedEach(t, database, "an inherited membership", since, "issue.updated", sourceEventID(t, database, sameChild.Key, "issue.updated"), "membership",
		map[string][]string{"ACME": {sameChild.Key}})
	requireNoPriorityNamed(t, "an inherited membership", inherited, servesThroughAbove)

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
	requireNoPriorityNamed(t, "a priority rename", renamed, renamedPriority)

	since = newestEventID(t, database)
	priority("a rename to the title it has", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"title": "The release board"}, http.StatusOK)
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("a rename to the title the priority has wrote feeds %+v, want none", feeds)
	}

	priority("create a second priority", http.MethodPost, "/api/v2/priorities", map[string]any{"id": "later", "title": "Later"}, http.StatusCreated)
	since = newestEventID(t, database)
	priority("a move", http.MethodPatch, "/api/v1/priorities/board", map[string]any{"rank": map[string]any{"after": "later"}}, http.StatusOK)
	reordered := requireOneFeedEach(t, database, "a priority move", since, "priority.updated", priorityWrite(), "priority", serving)
	requireNoPriorityNamed(t, "a priority move", reordered, movedPriority)

	since = newestEventID(t, database)
	priority("a deletion", http.MethodDelete, "/api/v2/priorities/board", nil, http.StatusNoContent)
	deleted := requireOneFeedEach(t, database, "a priority deletion", since, "priority.updated", priorityWrite(), "priority", serving)
	requireNoPriorityNamed(t, "a priority deletion", deleted, deletedPriority)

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

// TestAFeedToAnotherProjectAndACreateInItCommitAtOnce: a write that changes what an issue of
// another project serves, and a create in that project that numbered its issue first, both commit.
// The create holds its project's row from its numbering to its commit, and its commit takes the
// advisory lock of priority_members, which the write's commit takes before its feed numbers the
// same project. The feed's row is taken when the write appends its event, so the write waits for
// the create there, holding nothing the create's commit needs.
//
// Negative control: without events_controller_feed_lock the write's commit holds the advisory lock
// and waits for the project's row, the create's commit waits for the advisory lock, and one of the
// two ends in a deadlock (SQLSTATE 40P01).
func TestAFeedToAnotherProjectAndACreateInItCommitAtOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "SECRET", "TEAM")
	apitest.PublishControllers(t, database, "SECRET", "TEAM")
	create := func(fields map[string]any) model.Issue {
		t.Helper()
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		apitest.RequireTaken(t, "create "+fields["title"].(string), created, http.StatusCreated)
		return apitest.DecodeBody[model.Issue](t, created)
	}
	parent := create(map[string]any{"project": "SECRET", "title": "A parent in one project"})
	child := create(map[string]any{"project": "TEAM", "title": "A child in another project", "parent": parent.Key})
	apitest.RequireTaken(t, "create a priority", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/priorities",
		map[string]any{"id": "board", "title": "The board"}, "alice"), http.StatusCreated)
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
