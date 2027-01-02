//go:build testhooks

package issuestate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	envoystore "github.com/sjawhar/envoy/internal/store"
)

type controllerFeed struct {
	id      int64
	raw     []byte
	payload model.ControllerFeedEventPayload
}

// publishFeeds gives each project a published controller record, keeping a record the rig stored
// already, so that main's trigger writes the project's controller feeds.
func publishFeeds(t *testing.T, database *store.Store, projects ...string) {
	t.Helper()
	for _, project := range projects {
		apitest.SeedExec(t, database, "publish the controller record of "+project, `
			insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
			values ($1, null, now(), 1, null)
			on conflict (project_key) do update set publication_revision = coalesce(project_controllers.publication_revision, 1)`, project)
	}
}

// newTriggerFeedRig is a controller rig whose projects BRK and OTH both get controller feeds.
func newTriggerFeedRig(t *testing.T) *testserver.ControllerAPIRig {
	t.Helper()
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{Settle: time.Hour})
	publishFeeds(t, rig.Database, apitest.BrokerTestProject, apitest.OtherControllerProject)
	return rig
}

func createFeedPriority(t *testing.T, rig *testserver.ControllerAPIRig, id, title string) {
	t.Helper()
	apitest.RequireTaken(t, "create priority "+id, rig.AsPerson(t, http.MethodPost, "/api/v2/priorities", map[string]any{"id": id, "title": title}), http.StatusCreated)
}

func patchFeedIssue(t *testing.T, rig *testserver.ControllerAPIRig, what, key string, fields map[string]any) {
	t.Helper()
	apitest.RequireTaken(t, what, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, fields), http.StatusOK)
}

// feedsSince reads the controller.feed events written after the event id since, by project. Each
// is stored with notify, with the controller-feed system actor as its own actor, with no issue or
// artifact of its own, and names as its write an earlier event of the type it gives.
func feedsSince(t *testing.T, database *store.Store, since int64) map[string][]controllerFeed {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select f.id, f.project_key, f.notify, f.actor, f.issue_key, f.artifact_id::text, f.payload, source.type
		from events f left join events source on source.id = (f.payload->'write'->>'event_id')::bigint and source.id < f.id
		where f.type = 'controller.feed' and f.id > $1 order by f.id`, since)
	if err != nil {
		t.Fatalf("read the controller feeds: %v", err)
	}
	defer rows.Close()
	feeds := map[string][]controllerFeed{}
	for rows.Next() {
		var feed controllerFeed
		var project string
		var notify bool
		var actor model.Actor
		var issue, artifact, source *string
		if err := rows.Scan(&feed.id, &project, &notify, &actor, &issue, &artifact, &feed.raw, &source); err != nil {
			t.Fatalf("read a controller feed: %v", err)
		}
		decoder := json.NewDecoder(bytes.NewReader(feed.raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&feed.payload); err != nil {
			t.Fatalf("decode controller feed %d: %v", feed.id, err)
		}
		if feed.payload.Project != project || !notify || actor.Kind != model.ControllerFeedActor.Kind || actor.ID != model.ControllerFeedActor.ID || issue != nil || artifact != nil {
			t.Errorf("feed %d is stored for %s with notify %t, actor %+v, issue %v and artifact %v: %+v", feed.id, project, notify, actor, issue, artifact, feed.payload)
		}
		if source == nil || *source != feed.payload.Write.EventType {
			t.Errorf("feed %d names the write %s %d, which is no earlier event of that type", feed.id, feed.payload.Write.EventType, feed.payload.Write.EventID)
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

func latestPriorityWrite(t *testing.T, database *store.Store, id string) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select id from events where type = 'priority.updated' and payload->>'id' = $1 order by id desc limit 1`, id)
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
	one := map[string]controllerFeed{}
	for project, issues := range want {
		written := feeds[project]
		if len(written) != 1 {
			t.Fatalf("%s: %s got %d feeds, want 1: %+v", what, project, len(written), written)
		}
		feed := written[0]
		if feed.payload.Write.EventType != eventType || feed.payload.Write.EventID != eventID {
			t.Errorf("%s: %s's feed names the write %s %d, want %s %d", what, project, feed.payload.Write.EventType, feed.payload.Write.EventID, eventType, eventID)
		}
		issues = slices.Sorted(slices.Values(issues))
		if got := feedIssues(feed, kind); !slices.Equal(got, issues) {
			t.Errorf("%s: %s's feed names %s changes of %v, want %v: %+v", what, project, kind, got, issues, feed.payload)
		}
		one[project] = feed
	}
	return one
}

func requireNoFeeds(t *testing.T, database *store.Store, what string, since int64) {
	t.Helper()
	if feeds := feedsSince(t, database, since); len(feeds) != 0 {
		t.Fatalf("%s wrote feeds %+v, want none", what, feeds)
	}
}

func requireFeedText(t *testing.T, what string, feed controllerFeed, text string) {
	t.Helper()
	if feed.payload.Text != text {
		t.Errorf("%s: %s's feed says %q, want %q", what, feed.payload.Project, feed.payload.Text, text)
	}
}

// requireFeedOmits holds that nothing in the stored feed names any of hidden.
func requireFeedOmits(t *testing.T, what string, feed controllerFeed, hidden ...string) {
	t.Helper()
	for _, secret := range hidden {
		if bytes.Contains(feed.raw, []byte(secret)) {
			t.Errorf("%s: %s's feed names %q: %s", what, feed.payload.Project, secret, feed.raw)
		}
	}
}

// TestACreateUnderAParentInAnotherProjectFeedsItsOwnProjectAlone: an issue created under a parent
// of another project, serving the parent's priority and one of its own, writes one controller.feed,
// to its own project. The feed reads "Created KEY: title" and names neither the parent nor a
// priority. The parent's project gets none.
func TestACreateUnderAParentInAnotherProjectFeedsItsOwnProjectAlone(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	createFeedPriority(t, rig, "parent-work", "Parent work")
	createFeedPriority(t, rig, "child-work", "Child work")
	parent := rig.Issue(t, apitest.OtherControllerProject, "Parent in the other project", map[string]any{"priority": 2, "advances": []string{"parent-work"}})
	since := newestEventID(t, rig.Database)
	child := rig.Issue(t, apitest.BrokerTestProject, "New child in this project", map[string]any{"parent": parent.Key, "advances": []string{"parent-work", "child-work"}})
	const what = "a create under another project's parent"
	feeds := requireOneFeedEach(t, rig.Database, what, since, "issue.created", sourceEventID(t, rig.Database, child.Key, "issue.created"), "created",
		map[string][]string{apitest.BrokerTestProject: {child.Key}})
	requireFeedText(t, what, feeds[apitest.BrokerTestProject], "Created "+child.Key+": "+child.Title)
	requireFeedOmits(t, what, feeds[apitest.BrokerTestProject], parent.Key, parent.Title, "parent-work", "child-work", "Parent work", "Child work")
}

// TestAReopenAndOtherIssueEditsWriteNoFeedAndEachCloseWritesOne: closing an issue whose parent is
// in another project writes one controller.feed, to the issue's project. A reopen, a status move
// that closes nothing, a rank move, a comment, a plan and an edit of a priority's owner and
// description write none, and a second close writes one more, naming its own event.
func TestAReopenAndOtherIssueEditsWriteNoFeedAndEachCloseWritesOne(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	const id = "quiet"
	createFeedPriority(t, rig, id, "Quiet priority")
	parent := rig.Issue(t, apitest.OtherControllerProject, "Parent of the closed issue", nil)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Close this child", map[string]any{"parent": parent.Key, "advances": []string{id}, "priority": 1})
	neighbour := rig.Issue(t, apitest.BrokerTestProject, "The next issue on the board", nil)
	closed := func(what string) {
		t.Helper()
		since := newestEventID(t, rig.Database)
		patchFeedIssue(t, rig, what, issue.Key, map[string]any{"status": "done"})
		feeds := requireOneFeedEach(t, rig.Database, what, since, "issue.closed", sourceEventID(t, rig.Database, issue.Key, "issue.closed"), "closed",
			map[string][]string{apitest.BrokerTestProject: {issue.Key}})
		requireFeedText(t, what, feeds[apitest.BrokerTestProject], "Closed "+issue.Key+": "+issue.Title)
	}
	closed("the first close")
	since := newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "reopen the issue", issue.Key, map[string]any{"status": "todo"})
	patchFeedIssue(t, rig, "start the work again", issue.Key, map[string]any{"status": "in_progress", "priority": 1})
	patchFeedIssue(t, rig, "move the issue on the board", issue.Key, map[string]any{"rank": map[string]string{"after": neighbour.Key}})
	apitest.RequireTaken(t, "comment", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Work continues."}), http.StatusCreated)
	apitest.RequireTaken(t, "write the plan", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "plan.md", "content": "# Plan\n"}), http.StatusCreated)
	apitest.RequireTaken(t, "edit the priority's owner and description", rig.AsPerson(t, http.MethodPatch, "/api/v1/priorities/"+id,
		map[string]any{"title": "Quiet priority", "owner": "bob", "description": "Just details."}), http.StatusOK)
	requireNoFeeds(t, rig.Database, "a reopen and edits that close nothing", since)
	closed("the second close")
}

// TestAMoveBetweenParentsInAnotherProjectFeedsOnlyTheMovedIssuesProject: an issue moved from one
// parent to another, both in another project and each serving a priority of its own, changes what
// it and its child serve. Its own project gets one controller.feed that names the moved issue
// alone, once for the priority that it now serves and once for the one that it no longer serves:
// the child, in the same project, is not named. The parents' project gets none.
func TestAMoveBetweenParentsInAnotherProjectFeedsOnlyTheMovedIssuesProject(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	createFeedPriority(t, rig, "old-work", "Work before the move")
	createFeedPriority(t, rig, "new-work", "Work after the move")
	old := rig.Issue(t, apitest.OtherControllerProject, "Former parent", map[string]any{"advances": []string{"old-work"}})
	next := rig.Issue(t, apitest.OtherControllerProject, "New parent", map[string]any{"advances": []string{"new-work"}})
	child := rig.Issue(t, apitest.BrokerTestProject, "Moved child", map[string]any{"parent": old.Key})
	grandchild := rig.Issue(t, apitest.BrokerTestProject, "Grandchild stays with child", map[string]any{"parent": child.Key})
	since := newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "move the child to the new parent", child.Key, map[string]any{"parent": next.Key})
	const what = "a move between serving parents"
	feeds := requireOneFeedEach(t, rig.Database, what, since, "issue.updated", sourceEventID(t, rig.Database, child.Key, "issue.updated"), "membership",
		map[string][]string{apitest.BrokerTestProject: {child.Key, child.Key}})
	requireFeedText(t, what, feeds[apitest.BrokerTestProject],
		child.Key+" now serves another strategic priority\n"+child.Key+" no longer serves a strategic priority")
	requireFeedOmits(t, what, feeds[apitest.BrokerTestProject], grandchild.Key, old.Key, next.Key, "old-work", "new-work")
}

// TestAFeedToAPublicProjectCarriesNothingOfAPrivateWrite: a session's change of the own priority
// of an issue in a private project, which an issue of a public project below it takes, writes one
// controller.feed to each project. The public project's feed names its own issue alone and the
// controller-feed system actor as the writer; it holds neither the private issue's key or title,
// the private project's key nor the session's working directory. The private project's feed keeps
// the writer as its event has it, with the origin and project.
func TestAFeedToAPublicProjectCarriesNothingOfAPrivateWrite(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	rig.MakePrivate(t)
	publishFeeds(t, rig.Database, apitest.PrivateTestProject, apitest.BrokerTestProject)
	const title = "Private source plan"
	const cwd = "/workspace/private-plan"
	source := rig.Issue(t, apitest.PrivateTestProject, title, map[string]any{"priority": 1})
	child := rig.Issue(t, apitest.BrokerTestProject, "Public inheritor", map[string]any{"parent": source})
	since := newestEventID(t, rig.Database)
	response := rig.Send(t, apitest.NamingToken, http.MethodPatch, "/api/v1/issues/"+source, map[string]any{
		"priority": 2,
		"actor": map[string]any{
			"kind": "session", "id": apitest.BrokerTestSession,
			"origin": map[string]any{"cwd": cwd, "session_title": title},
		},
	})
	apitest.RequireTaken(t, "change the private issue's own priority", response, http.StatusOK)
	const what = "a private issue's priority change"
	feeds := requireOneFeedEach(t, rig.Database, what, since, "issue.updated", sourceEventID(t, rig.Database, source, "issue.updated"), "level",
		map[string][]string{apitest.PrivateTestProject: {source}, apitest.BrokerTestProject: {child}})
	public := feeds[apitest.BrokerTestProject]
	if actor := public.payload.Write.Actor; actor.Kind != model.ControllerFeedActor.Kind || actor.ID != model.ControllerFeedActor.ID || actor.Origin != nil || actor.Project != nil {
		t.Errorf("%s: the public feed names the writer %+v, want %+v alone", what, actor, model.ControllerFeedActor)
	}
	requireFeedOmits(t, what, public, source, title, cwd, apitest.PrivateTestProject)
	if actor := feeds[apitest.PrivateTestProject].payload.Write.Actor; actor.Kind != "session" || actor.ID != apitest.BrokerTestSession ||
		actor.Origin == nil || actor.Origin.Cwd != cwd || actor.Project == nil || *actor.Project != apitest.PrivateTestProject {
		t.Errorf("%s: the private feed lost its writer's provenance: %+v", what, actor)
	}
}

type controllerFeedClaims struct{ apitest.ClaimedRole }

func (controllerFeedClaims) RoleClaim(_ context.Context, role string) (envoystore.RoleClaim, error) {
	return envoystore.RoleClaim{HolderSessionID: role + "-holder"}, nil
}

// TestAWriteAnswerDoesNotReportTheControllerFeed: a priority change whose commit writes a
// controller.feed answers with the recipients of its own event, whether the recipient lookup
// answers or fails, and lists neither the feed's event nor the project's controller role.
func TestAWriteAnswerDoesNotReportTheControllerFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	source := rig.Issue(t, apitest.BrokerTestProject, "Issue with a controller feed", map[string]any{"priority": 1})
	claims := controllerFeedClaims{}
	for _, attempt := range []struct {
		name    string
		resolve core.WriteDestinationResolver
		level   int
	}{
		{"resolved", func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
			return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.Database, RoleClaims: claims, Sessions: claims}, ids)
		}, 2},
		{"unknown", func(context.Context, func() context.Context, []int64) ([]model.WriteEventDestinations, error) {
			return nil, fmt.Errorf("recipient lookup failed")
		}, 3},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = attempt.resolve
			since := newestEventID(t, rig.Database)
			written := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+source.Key, map[string]any{"priority": attempt.level})
			apitest.RequireTaken(t, "change the priority", written, http.StatusOK)
			var ordinaryID, feedID int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select (select id from events where id > $1 and issue_key = $2 and type = 'issue.updated'),
				       (select id from events where id > $1 and project_key = $3 and type = 'controller.feed')
			`, since, source.Key, apitest.BrokerTestProject).Scan(&ordinaryID, &feedID); err != nil {
				t.Fatalf("read the priority change and its controller feed: %v", err)
			}
			recipients := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, written).Recipients
			if recipients == nil || !slices.Contains(recipients.EventIDs, ordinaryID) {
				t.Fatalf("the write answer lost priority event %d: %s", ordinaryID, written.Body.String())
			}
			if slices.Contains(recipients.EventIDs, feedID) {
				t.Errorf("the write answer lists controller feed %d: %s", feedID, written.Body.String())
			}
			for _, item := range recipients.Items {
				if item.Kind == "role" && item.ID == "legion-brk-controller" {
					t.Errorf("the write answer lists the controller role: %s", written.Body.String())
				}
			}
		})
	}
}

// TestAMoveOutFromUnderAPriorityFeedsEachProjectItsWholeCascade: an issue that leaves the parent
// its priority came from loses it, and so does each issue below it that takes its priority, two
// levels down and across projects. Its project gets one controller.feed naming it and its three
// children; the other project gets one naming the grandchild there. An issue of its own priority
// below it is named nowhere.
func TestAMoveOutFromUnderAPriorityFeedsEachProjectItsWholeCascade(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	ancestor := rig.Issue(t, apitest.BrokerTestProject, "Source of the priority", map[string]any{"priority": 2})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Root of the cascade", map[string]any{"parent": ancestor.Key})
	children := []string{
		rig.Issue(t, apitest.BrokerTestProject, "First inheritor", map[string]any{"parent": parent.Key}).Key,
		rig.Issue(t, apitest.BrokerTestProject, "Second inheritor", map[string]any{"parent": parent.Key}).Key,
		rig.Issue(t, apitest.BrokerTestProject, "Third inheritor", map[string]any{"parent": parent.Key}).Key,
	}
	foreign := rig.Issue(t, apitest.OtherControllerProject, "Foreign inheritor", map[string]any{"parent": children[1]})
	own := rig.Issue(t, apitest.OtherControllerProject, "Not an inheritor", map[string]any{"parent": parent.Key, "priority": 3})
	since := newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "move the root out from under its ancestor", parent.Key, map[string]any{"parent": nil})
	const what = "a move out from under a priority"
	feeds := requireOneFeedEach(t, rig.Database, what, since, "issue.updated", sourceEventID(t, rig.Database, parent.Key, "issue.updated"), "level",
		map[string][]string{apitest.BrokerTestProject: append([]string{parent.Key}, children...), apitest.OtherControllerProject: {foreign.Key}})
	requireFeedText(t, what, feeds[apitest.BrokerTestProject],
		"The priority of "+parent.Key+" is now none\nThe priority of "+strings.Join(slices.Sorted(slices.Values(children)), ", ")+" is now none")
	requireFeedText(t, what, feeds[apitest.OtherControllerProject], "The priority of "+foreign.Key+" is now none")
	requireFeedOmits(t, what, feeds[apitest.OtherControllerProject], own.Key, parent.Key)
}

// TestACloseWithAPriorityEditIsOneFeed: a write that closes an issue and changes its own priority
// writes one controller.feed that names the close and then the new priority.
func TestACloseWithAPriorityEditIsOneFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Close and reprioritize", map[string]any{"priority": 3})
	since := newestEventID(t, rig.Database)
	patchFeedIssue(t, rig, "close the issue and change its priority", issue.Key, map[string]any{"status": "done", "priority": 1})
	const what = "a close with a priority edit"
	feeds := requireOneFeedEach(t, rig.Database, what, since, "issue.closed", sourceEventID(t, rig.Database, issue.Key, "issue.closed"), "closed",
		map[string][]string{apitest.BrokerTestProject: {issue.Key}})
	feed := feeds[apitest.BrokerTestProject]
	if got := feedIssues(feed, "level"); !slices.Equal(got, []string{issue.Key}) {
		t.Errorf("%s: the feed names level changes of %v, want %s alone: %+v", what, got, issue.Key, feed.payload)
	}
	requireFeedText(t, what, feed, "Closed "+issue.Key+": "+issue.Title+"\nThe own priority of "+issue.Key+" is now P1")
}

// TestAWriteRefusedAtCommitLeavesNoFeed: a close whose commit fails after main's trigger wrote its
// controller.feed leaves the issue open and no event, the feed included. Once the refusal is gone,
// the same close writes its one feed.
func TestAWriteRefusedAtCommitLeavesNoFeed(t *testing.T) {
	t.Parallel()
	rig := newTriggerFeedRig(t)
	issue := rig.Issue(t, apitest.BrokerTestProject, "Refuse this close at commit", nil)
	since := newestEventID(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "a refusal of the feed at commit", `
		create function refuse_feed_commit() returns trigger language plpgsql as $$
		begin raise exception 'test refuses the feed at commit'; end; $$`)
	apitest.SeedExec(t, rig.Database, "a deferred constraint on the new feed", `
		create constraint trigger refuse_feed_commit after insert on events
		deferrable initially deferred for each row when (new.type = 'controller.feed')
		execute function refuse_feed_commit()`)
	apitest.RequireTaken(t, "a close refused at commit", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"}), http.StatusInternalServerError)
	var status string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue.Key).Scan(&status); err != nil || status != "triage" {
		t.Fatalf("the issue's status after the refusal is %q, error %v; want triage", status, err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from events where id > $1 and issue_key = $2`, since, issue.Key); got != 0 {
		t.Fatalf("the refused close left %d events of its issue", got)
	}
	requireNoFeeds(t, rig.Database, "a close refused at commit", since)
	apitest.SeedExec(t, rig.Database, "remove the refusal", `drop trigger refuse_feed_commit on events`)
	patchFeedIssue(t, rig, "close the issue", issue.Key, map[string]any{"status": "done"})
	requireOneFeedEach(t, rig.Database, "the close after the refusal", since, "issue.closed", sourceEventID(t, rig.Database, issue.Key, "issue.closed"), "closed",
		map[string][]string{apitest.BrokerTestProject: {issue.Key}})
}
