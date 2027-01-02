//go:build testhooks

package projects_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/lists"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	rankOutsider = "erin@example.com"
	rankLimited  = "carol@example.com"
)

type rankReader struct {
	login   string
	insider bool
}

var rankReaders = []rankReader{{apitest.BrokerTestPerson, true}, {rankOutsider, false}, {rankLimited, false}}

func newRankRig(t *testing.T) *testserver.PrivateProjectRig {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, rankOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, rankLimited, "restricted", apitest.BrokerTestProject)
	return rig
}

func rankOutsiderOn(t *testing.T, rig *testserver.PrivateProjectRig) (*store.Pool, store.Viewer) {
	t.Helper()
	return storetest.Request(t, rig.Database).Pool, store.Viewer{Person: rankOutsider, Sees: []string{apitest.BrokerTestProject}, Open: true}
}

func TestTheRankOrderReadCountsAnIssueThatItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	a := rig.Issue(t, apitest.BrokerTestProject, "First on the board", nil)
	b := rig.Issue(t, apitest.BrokerTestProject, "Second on the board", nil)
	c := rig.Issue(t, apitest.BrokerTestProject, "Last on the board", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden and first of all", map[string]any{"blocked_by": []string{c}})
	for key, rank := range map[string]string{a: "m", b: "n", c: "o", hidden: "a"} {
		apitest.SetBoardRank(t, rig.Database, key, rank)
	}
	apitest.SeedExec(t, rig.Database, "three issues to do", `update issues set status = 'todo' where key = any($1)`, []string{a, b, hidden})
	rig.MakePrivate(t)
	apitest.RequireTaken(t, "move the last issue to todo", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+c, map[string]any{"status": "todo"}), http.StatusOK)
	testserver.PublishRankOrders(t, rig.Database)
	published := apitest.RankOrderPublications(t, rig.Database, apitest.BrokerTestProject)
	if len(published) == 0 {
		t.Fatal("the move published no order")
	}
	committed := published[len(published)-1].Payload.RankOrder
	if want := []string{c, a, b}; !slices.Equal(committed.Keys, want) {
		t.Fatalf("the published order is %v, want %v", committed.Keys, want)
	}

	apitest.SeedExec(t, rig.Database, "close the stored revisions to requests", `alter table delivery_rank_project_revisions enable row level security`)
	handler := testserver.RoutesOnRequests(t, rig.Database, rig.Served, "GET /api/v2/projects/{key}/rank-order")
	for _, reader := range rankReaders {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+apitest.BrokerTestProject+"/rank-order", nil, reader.login)
		if reader.login == rankLimited {
			apitest.RequireRefused(t, answer, http.StatusForbidden, apicode.RestrictedMember.Name())
			continue
		}
		apitest.RequireTaken(t, "read the order as "+reader.login, answer, http.StatusOK)
		read := apitest.DecodeBody[issues.ProjectRankOrderAnswerForTest](t, answer)
		if read.Revision != committed.Revision || !slices.Equal(read.Keys, committed.Keys) {
			t.Errorf("%s reads %+v, want the published order %v at revision %d", reader.login, read, committed.Keys, committed.Revision)
		}
		if strings.Contains(answer.Body.String(), apitest.PrivateTestProject) {
			t.Errorf("%s reads the name of the private project: %s", reader.login, answer.Body)
		}
		own := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+apitest.PrivateTestProject+"/rank-order", nil, reader.login)
		if !reader.insider {
			apitest.RequireTaken(t, "read the private project's order as "+reader.login, own, http.StatusNotFound)
			continue
		}
		apitest.RequireTaken(t, "read the private project's order as "+reader.login, own, http.StatusOK)
		if read := apitest.DecodeBody[issues.ProjectRankOrderAnswerForTest](t, own); !slices.Equal(read.Keys, []string{hidden}) {
			t.Errorf("%s reads the private project's order %v, want %v", reader.login, read.Keys, []string{hidden})
		}
	}

	storetest.OpenTaskTables(t, rig.Database)
	requests, outsider := rankOutsiderOn(t, rig)
	ctx := store.WithViewer(t.Context(), outsider)
	if err := pgx.BeginFunc(ctx, requests, func(tx pgx.Tx) error {
		order, err := deliveryrank.ReadProjectOrder(ctx, tx, apitest.BrokerTestProject)
		if err == nil && slices.Equal(order.Keys, committed.Keys) {
			t.Errorf("with the reader's own rights the order is %v too, so this test cannot tell whose rights read it", order.Keys)
		}
		return err
	}); err != nil {
		t.Fatalf("read the order with the reader's own rights: %v", err)
	}
}

func TestAnIssueWriteFindsTheOrderOfAProjectThatItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	blocker := rig.Issue(t, apitest.BrokerTestProject, "Blocks an issue of the private project", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Waits for the blocker", map[string]any{"blocked_by": []string{blocker}})
	apitest.SeedExec(t, rig.Database, "two issues to do", `update issues set status = 'todo' where key = any($1)`, []string{blocker, hidden})
	rig.MakePrivate(t)
	requests, outsider := rankOutsiderOn(t, rig)
	ctx := store.WithViewer(t.Context(), outsider)
	if err := pgx.BeginFunc(ctx, requests, func(tx pgx.Tx) error {
		found, err := deliveryrank.AffectedProjects(ctx, tx, []deliveryrank.Seed{{Issue: blocker, Gate: true, Moves: true}})
		if err != nil {
			return err
		}
		want := []string{apitest.BrokerTestProject, apitest.PrivateTestProject}
		slices.Sort(want)
		if !slices.Equal(found.Moved, want) {
			t.Errorf("a close of %s finds the orders of %v, want those of %v, since %s waits for it", blocker, found.Moved, want, hidden)
		}
		var seen int
		if err := tx.QueryRow(ctx, `select count(*) from issues where key = $1`, hidden).Scan(&seen); err != nil {
			return err
		}
		if seen != 0 {
			t.Errorf("the writer sees %s, so this test cannot tell whose rights found its project", hidden)
		}
		return nil
	}); err != nil {
		t.Fatalf("find the orders that a close of %s moves: %v", blocker, err)
	}
}

func TestARankOrderReadHoldsItsProjectToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/projects/" + apitest.PrivateTestProject + "/rank-order"
	for _, test := range []struct {
		login       string
		neverSigned bool
	}{
		{"the server's login", false}, {"a request", false},
		{"the server's login", true}, {"a request", true},
	} {
		name := test.login + " for a member"
		if test.neverSigned {
			name = test.login + " for the token of a person who never signed in"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
			token := ""
			if test.neverSigned {
				token = testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.SnapshotReader, model.ScopePerson)
			} else {
				apitest.SeedSnapshotReader(t, rig.Database)
			}
			key := rig.Issue(t, apitest.PrivateTestProject, "In the order that the reader loses", nil)
			apitest.SeedExec(t, rig.Database, "an issue to do", `update issues set status = 'todo' where key = $1`, key)
			handler := rig.Handler
			if test.login == "a request" {
				handler = testserver.RoutesOnRequests(t, rig.Database, rig.Served, "GET /api/v2/projects/{key}/rank-order")
			}
			read := func(reader string) *httptest.ResponseRecorder {
				if reader == apitest.SnapshotReader && test.neverSigned {
					return apitest.TokenRequest(t, handler, http.MethodGet, path, nil, token, "")
				}
				return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, reader)
			}
			requireOrder := func(reader string) {
				t.Helper()
				answer := read(reader)
				apitest.RequireTaken(t, "read the order as "+reader, answer, http.StatusOK)
				if order := apitest.DecodeBody[issues.ProjectRankOrderAnswerForTest](t, answer); !slices.Equal(order.Keys, []string{key}) {
					t.Fatalf("%s reads the order %v, want %v", reader, order.Keys, []string{key})
				}
			}
			requireOrder(apitest.SnapshotReader)

			hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
			hook.Armed.Store(true)
			lost := read(apitest.SnapshotReader)
			if !hook.Ran.Load() {
				t.Fatalf("the read asked nothing of what its caller sees, so nothing was taken from it: %d %s", lost.Code, lost.Body)
			}
			if lost.Code != http.StatusNotFound || !strings.Contains(lost.Body.String(), "PROJECT_NOT_FOUND") || strings.Contains(lost.Body.String(), key) {
				t.Errorf("%s, who lost %s after the gate, reads %d %s, want 404 PROJECT_NOT_FOUND", apitest.SnapshotReader, apitest.PrivateTestProject, lost.Code, lost.Body)
			}
			requireOrder(apitest.BrokerTestPerson)
		})
	}
}

func TestAPlanAnnouncesTheMergeThatItBindsToAnIssueThatItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		version            string
		onPlansIssue, busy bool
	}{
		{version: "v1"}, {version: "v2"},
		{version: "v1", onPlansIssue: true}, {version: "v2", onPlansIssue: true},
		{version: "v1", busy: true}, {version: "v2", onPlansIssue: true, busy: true},
	} {
		version, name := test.version, test.version
		if test.onPlansIssue {
			name += " blocked by the plan's issue"
		}
		if test.busy {
			name += " under another writer"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			apitest.EnablePlannedBlockerDelivery(t, rig.Database)
			rig.ServeRepositoryRead(apitest.ProtectedDeliveryRepo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOf(rig.Issue.Key), apitest.ProtectedDeliveryRepo)
			joined := testserver.NewRule7Issue(t, rig, "Merged into the bound pull request")
			apitest.SeedExec(t, rig.Database, "a private project", `
				insert into projects (key, name, default_assignee, visibility) values ('HID', 'Hidden', 'alice', 'private')`)
			apitest.SeedExec(t, rig.Database, "its issue to do", `
				insert into issues (key, project_key, number, title, status, created_by, rank)
				values ('HID-1', 'HID', 1, 'Hidden', 'todo', '{"kind":"user","id":"alice"}', 'a')`)
			blocker := joined
			if test.onPlansIssue {
				blocker = rig.Issue.Key
			}
			apitest.SeedExec(t, rig.Database, "its blocker", `insert into issue_links (issue_key, kind, target_key) values ('HID-1', 'blocked_by', $1)`, blocker)
			now := time.Now().UTC()
			bound := delivery.PullRequestHead{
				Repo: apitest.ProtectedDeliveryRepo, Number: 73, HeadSHA: apitest.DeliveryHeadSHA(73), HeadRef: "legion/work-73", BaseRef: "main",
				State: "merged", MergeCommitSHA: strings.Repeat("9b", 20), MergedAt: &now, AttributionSource: "none",
				VerifiedHeadRepository: apitest.ProtectedDeliveryRepo, EventAt: &now, CheckedAt: &now,
			}
			source := bound
			source.Number, source.HeadSHA, source.HeadRef, source.MergeCommitSHA = 74, apitest.DeliveryHeadSHA(74), "legion/work-74", bound.HeadSHA
			source.IssueKey, source.AttributionSource, source.AttributionComplete = &joined, "title", true
			for _, head := range []delivery.PullRequestHead{bound, source} {
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, rig.Served.Deps.Events, apitest.WithTestPullIDs(head)); err != nil {
					t.Fatalf("store %s#%d: %v", head.Repo, head.Number, err)
				}
			}
			rig.SetPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			apitest.WantStatus(t, "read the hidden issue as the plan's writer", rig.Serve(rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
				Method: http.MethodGet, Pattern: "/api/v2/issues/HID-1",
			}}), testserver.TourRequest{As: rig.Daemon}, "")), http.StatusNotFound)
			type hidden struct{ Revision, Notices int64 }
			readHidden := func() (read hidden) {
				t.Helper()
				if err := rig.Database.Pool.QueryRow(t.Context(), `select `+store.StoredProjectRankRevision("'HID'")+`,
					(select count(*) from events where issue_key = 'HID-1' and type = $1)`, model.IssueEligibilityChangedEventType).
					Scan(&read.Revision, &read.Notices); err != nil {
					t.Fatal(err)
				}
				return read
			}
			before := readHidden()

			handler := testserver.RoutesOnRequests(t, rig.Database, rig.Served, "PUT /api/"+version+"/issues/{key}/plans/{id}")
			storetest.OpenTaskTables(t, rig.Database)
			request := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
				Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.Issue.Key + "/plans/" + uuid.NewString(),
			}}), testserver.TourRequest{As: rig.Daemon, Body: map[string]any{
				"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": apitest.ProtectedDeliveryRepo, "pull_request": bound.Number}},
			}}, "")
			answers := make(chan *httptest.ResponseRecorder, 1)
			selectPlan := func() {
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, request)
				answers <- answer
			}
			if test.busy {
				if err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(holder pgx.Tx) error {
					if err := store.LockOwner(t.Context(), holder, store.IssueOwner("HID-1")); err != nil {
						return err
					}
					go selectPlan()
					early, answered, holdingXid := storetest.AwaitOwnerLockWaiter(t, rig.Database, "the plan", answers)
					if answered {
						t.Fatalf("the plan answered %d %s while another writer held the hidden issue, want it to wait", early.Code, early.Body)
					}
					if holdingXid != 0 {
						t.Error("the plan waits for the hidden issue with a transaction id, want it to have written nothing")
					}
					return nil
				}); err != nil {
					t.Fatalf("hold the hidden issue: %v", err)
				}
			} else {
				selectPlan()
			}
			answer := testwait.Receive(t, "the plan's answer", answers)
			apitest.WantStatus(t, "select a plan that binds the merge", answer, http.StatusOK)
			if strings.Contains(answer.Body.String(), "HID") {
				t.Errorf("the plan's answer names the hidden project: %s", answer.Body)
			}
			if after := readHidden(); after.Notices != before.Notices+1 || after.Revision <= before.Revision {
				t.Errorf("the hidden issue has %d notices and its project's order revision %d, want one more than %d and a later one than %d",
					after.Notices, after.Revision, before.Notices, before.Revision)
			}
		})
	}
}

func TestARequestsMergePublishesTheOrderOfAProjectItDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, rights := range []struct {
		name, change string
		published    bool
	}{
		{"with the function's owner's rights", "", true},
		{"with the writer's rights", `alter function delivery_rank_queue_inputs() security invoker;
			grant execute on function delivery_rank_order_projects(text[]) to dispatch_app`, false},
	} {
		t.Run(rights.name, func(t *testing.T) {
			t.Parallel()
			rig := newRankRig(t)
			apitest.EnablePlannedBlockerDelivery(t, rig.Database)
			blocker := rig.Issue(t, apitest.BrokerTestProject, "Blocks a hidden issue", nil)
			first := rig.Issue(t, apitest.PrivateTestProject, "Hidden and waiting", map[string]any{"blocked_by": []string{blocker}})
			second := rig.Issue(t, apitest.PrivateTestProject, "Hidden and behind it", nil)
			for key, rank := range map[string]string{blocker: "c", first: "a", second: "b"} {
				apitest.SetBoardRank(t, rig.Database, key, rank)
			}
			apitest.SeedExec(t, rig.Database, "three issues to do", `update issues set status = 'todo' where key = any($1)`, []string{blocker, first, second})
			rig.MakePrivate(t)
			apitest.SeedExec(t, rig.Database, "forget the orders staged so far", `delete from delivery_rank_order_wakes`)
			if rights.change != "" {
				apitest.SeedExec(t, rig.Database, "give the trigger "+rights.name, rights.change)
			}
			before := len(apitest.RankOrderPublications(t, rig.Database, apitest.PrivateTestProject))

			requests, outsider := rankOutsiderOn(t, rig)
			if _, err := requests.Exec(store.WithViewer(t.Context(), outsider), `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, merge_commit_sha, issue_key, attribution_complete)
				values ($1, 7, $2, 'legion/work', 'main', 'merged', $3, $4, true)`,
				apitest.ProtectedDeliveryRepo, apitest.DeliveryHeadSHA(7), strings.Repeat("9b", 20), blocker); err != nil {
				t.Fatalf("store the merge as a request: %v", err)
			}
			deps := rig.Served.Deps
			deps.Store = storetest.Request(t, rig.Database)
			if err := api.ServerPublishRankOrdersForTest(testserver.DirectServer(deps), t.Context()); err != nil {
				t.Fatalf("publish the staged orders: %v", err)
			}

			published := apitest.RankOrderPublications(t, rig.Database, apitest.PrivateTestProject)[before:]
			if !rights.published {
				if len(published) != 0 {
					t.Fatalf("the merge published %+v for the private project, so this test cannot tell whose rights staged it", published)
				}
				return
			}
			if want := []string{first, second}; len(published) != 1 || !slices.Equal(published[0].Payload.RankOrder.Keys, want) {
				t.Fatalf("the merge published %+v for the private project, want one order %v", published, want)
			}
		})
	}
}

// TestAWriteOfARequestPublishesTheOrderOfAProjectItDoesNotSee ends an issue that a hidden issue blocks, as
// somebody who does not see the hidden issue's project. That project gets its new order all the same, and the writer's own
// project gets its own.
func TestAWriteOfARequestPublishesTheOrderOfAProjectItDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	first := rig.Issue(t, apitest.PrivateTestProject, "Hidden and blocks the public issue", nil)
	second := rig.Issue(t, apitest.PrivateTestProject, "Hidden and ranked before it", nil)
	waiting := rig.Issue(t, apitest.BrokerTestProject, "Waits for a hidden issue", map[string]any{"blocked_by": []string{first}})
	for key, rank := range map[string]string{waiting: "a", second: "b", first: "c"} {
		apitest.SetBoardRank(t, rig.Database, key, rank)
	}
	apitest.SeedExec(t, rig.Database, "three issues to do", `update issues set status = 'todo' where key = any($1)`, []string{first, second, waiting})
	rig.MakePrivate(t)
	published := func(project string) int { return len(apitest.RankOrderPublications(t, rig.Database, project)) }
	before, ownBefore := published(apitest.PrivateTestProject), published(apitest.BrokerTestProject)

	requests, outsider := rankOutsiderOn(t, rig)
	ctx := store.WithViewer(t.Context(), outsider)
	tx, err := requests.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	_, ledger := rig.Served.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	writer := issuekit.Of(rig.Served.Server)
	seeds := []deliveryrank.Seed{{Issue: waiting, Gate: true, Moves: true}}
	locked, err := writer.LockRankProjects(ctx, tx, seeds)
	if err != nil {
		t.Fatalf("lock the projects whose order the write moves: %v", err)
	}
	joined := issuekit.IssueWriteTransaction{RankSeeds: seeds, RankProjects: locked.All}
	moved, err := joined.MovedRankOrders(ctx, tx)
	if err != nil {
		t.Fatalf("find the orders that the write moves: %v", err)
	}
	if _, err := tx.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, waiting); err != nil {
		t.Fatalf("end the issue as the request: %v", err)
	}
	if err := writer.QueueRankOrderChanges(ledger, moved); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the write with the projects that it stages: %v", err)
	}
	testserver.PublishRankOrders(t, rig.Database)
	hidden := apitest.RankOrderPublications(t, rig.Database, apitest.PrivateTestProject)[before:]
	if want := []string{second, first}; len(hidden) != 1 || !slices.Equal(hidden[0].Payload.RankOrder.Keys, want) {
		t.Errorf("the write published %+v for the private project, want one order %v", hidden, want)
	}
	if own := published(apitest.BrokerTestProject) - ownBefore; own != 1 {
		t.Errorf("the write published %d orders of its own project, want 1", own)
	}
}

func TestARunOfAListReadsTheRankRevisionsOfItsReader(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	revised := rig.Issue(t, apitest.BrokerTestProject, "Holds a revision", nil)
	unrevised := rig.Issue(t, apitest.BrokerTestProject, "Holds no revision", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Holds a hidden revision", nil)
	rig.MakePrivate(t)
	storeRankRevisions(t, rig, map[string]int64{revised: 4100041, hidden: 9700097})
	requests := storetest.Request(t, rig.Database).Pool
	seen := map[string]int64{revised: 4100041, unrevised: 0}
	every := maps.Clone(seen)
	every[hidden] = 9700097
	for _, reader := range []struct {
		name   string
		pool   *store.Pool
		viewer store.Viewer
		want   map[string]int64
	}{
		{"a member off the private project", requests, store.Viewer{Person: rankOutsider, Sees: []string{apitest.BrokerTestProject}, Open: true}, seen},
		{"a member of the private project", requests, store.Viewer{Person: apitest.BrokerTestPerson, Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}, Open: true}, every},
		{"the server's own login", rig.Database.Pool, store.Viewer{}, every},
	} {
		ctx := store.WithViewer(t.Context(), reader.viewer)
		keys := slices.Sorted(maps.Keys(reader.want))
		run := lists.NewIssueRunForTest(ctx, keys)
		if err := reader.pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			batch := &pgx.Batch{}
			lists.IssueRunQueueForTest(&run, batch)
			return tx.SendBatch(ctx, batch).Close()
		}); err != nil {
			t.Fatalf("%s reads a run: %v", reader.name, err)
		}
		got := map[string]int64{}
		for index, key := range keys {
			var row lists.IssueSummaryRow
			lists.IssueRunFillForTest(&run, index+1, apitest.BrokerTestProject, &row)
			got[key] = *row.Issue.RankRevision
		}
		if !maps.Equal(got, reader.want) {
			t.Errorf("%s reads the revisions %v, want %v", reader.name, got, reader.want)
		}
	}
}

func TestIssueReadsAnswerTheRankRevisionsThatTheirReaderSees(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	revised := rig.Issue(t, apitest.BrokerTestProject, "Holds a revision", nil)
	unrevised := rig.Issue(t, apitest.BrokerTestProject, "Holds no revision", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Holds a hidden revision", nil)
	rig.MakePrivate(t)
	storeRankRevisions(t, rig, map[string]int64{revised: 4100041, hidden: 9700097})
	seen := map[string]int64{revised: 4100041, unrevised: 0}
	every := maps.Clone(seen)
	every[hidden] = 9700097
	storetest.OpenTaskTables(t, rig.Database)
	handler := testserver.RoutesOnRequests(t, rig.Database, rig.Served, "GET /api/v2/issues", "GET /api/v1/issues/{key}", "GET /api/v2/issues/{key}")
	for _, reader := range rankReaders {
		want := seen
		if reader.insider {
			want = every
		}
		for _, target := range []string{"/api/v2/issues", "/api/v2/issues?sort=rank", "/api/v2/issues?status=triage"} {
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, reader.login)
			apitest.RequireTaken(t, "read "+target+" as "+reader.login, answer, http.StatusOK)
			var listed struct{ Items []displaymodel.IssueSummary }
			if err := json.Unmarshal(answer.Body.Bytes(), &listed); err != nil {
				t.Fatalf("decode %s: %v", target, err)
			}
			got := map[string]int64{}
			for _, issue := range listed.Items {
				if issue.RankRevision == nil {
					t.Fatalf("%s answers %s with no revision: %s", target, issue.Key, answer.Body)
				}
				got[issue.Key] = *issue.RankRevision
			}
			if !maps.Equal(got, want) {
				t.Errorf("%s as %s answers the revisions %v, want %v", target, reader.login, got, want)
			}
		}
		for key, revision := range want {
			for _, version := range []string{"v1", "v2"} {
				target := "/api/" + version + "/issues/" + key
				answer := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, reader.login)
				apitest.RequireTaken(t, "read "+target+" as "+reader.login, answer, http.StatusOK)
				read := apitest.DecodeBody[struct {
					RankRevision *int64 `json:"rank_revision"`
				}](t, answer)
				if read.RankRevision == nil || *read.RankRevision != revision {
					t.Errorf("%s as %s answers %s, want the revision %d", target, reader.login, answer.Body, revision)
				}
			}
		}
	}
}

func storeRankRevisions(t *testing.T, rig *testserver.PrivateProjectRig, revisions map[string]int64) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "forget the revisions of the setup", `delete from delivery_rank_issue_revisions`)
	for key, revision := range revisions {
		apitest.SeedExec(t, rig.Database, "the revision of "+key, `insert into delivery_rank_issue_revisions (issue_key, revision) values ($1, $2)`, key, revision)
	}
	apitest.SeedExec(t, rig.Database, "close the stored revisions to requests", `alter table delivery_rank_issue_revisions enable row level security`)
}
