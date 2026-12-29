package api

import (
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestNativeWorkflowCloseWaitSurvivesSchemaUpgrade(t *testing.T) {
	t.Parallel()
	const closeWaitMigration, savedTextMigration = 20261229031856, 20261229054329
	const closeWaitFile = "20261229031856_pull_request_attributed_open_since.up.sql"
	const repo, number, task = "acme/widgets", 70, "build"

	candidate := store.Migrations()
	entries, err := fs.ReadDir(candidate, "migrations")
	if err != nil {
		t.Fatalf("list candidate migrations: %v", err)
	}
	predecessor := make(fstest.MapFS, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if name == closeWaitFile {
			continue
		}
		body, err := fs.ReadFile(candidate, "migrations/"+name)
		if err != nil {
			t.Fatalf("read predecessor migration %s: %v", name, err)
		}
		predecessor[name] = &fstest.MapFile{Data: body}
	}
	if len(predecessor)+1 != len(entries) {
		t.Fatalf("candidate migrations must include %s", closeWaitFile)
	}

	for _, name := range []string{"verified-open", "stale-proof", "closed", "foreign-issue", "no-facts-bearing-read-time"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.OpenFrom(t, "before native close wait", func(databaseURL string) error {
				earlier, err := store.Open(ctx, databaseURL)
				if err != nil {
					return err
				}
				defer earlier.Pool.Close()
				storetest.WithBuildDeadline(earlier)
				if _, err := earlier.MigrateVersions(ctx, predecessor, nil); err != nil {
					return fmt.Errorf("apply the saved-task-text predecessor migrations: %w", err)
				}
				return nil
			})
			checkSchema := func(wantCloseWaitRecords int) time.Time {
				t.Helper()
				var savedTextRecords, closeWaitRecords int
				var savedTextApplied *time.Time
				if err := database.Pool.QueryRow(ctx, `select count(*) filter (where version = $1),
					count(*) filter (where version = $2), max(applied_at) filter (where version = $1)
					from public.schema_migrations where version in ($1, $2)`,
					savedTextMigration, closeWaitMigration).Scan(&savedTextRecords, &closeWaitRecords, &savedTextApplied); err != nil {
					t.Fatalf("read schema_migrations: %v", err)
				}
				if savedTextRecords != 1 || closeWaitRecords != wantCloseWaitRecords || savedTextApplied == nil {
					t.Fatalf("schema_migrations records %d %d times and %d %d times, want 1 and %d",
						savedTextMigration, savedTextRecords, closeWaitMigration, closeWaitRecords, wantCloseWaitRecords)
				}
				var savedTextTable, closeWaitColumn, closeWaitTrigger bool
				if err := database.Pool.QueryRow(ctx, `select
					to_regclass('public.workflow_launch_task_texts') is not null,
					exists (select from information_schema.columns where table_schema = 'public'
						and table_name = 'pull_request_heads' and column_name = 'attributed_open_since'),
					exists (select from pg_catalog.pg_trigger where tgrelid = 'public.pull_request_heads'::regclass
						and tgname = 'pull_request_attributed_open_since' and not tgisinternal)
				`).Scan(&savedTextTable, &closeWaitColumn, &closeWaitTrigger); err != nil {
					t.Fatalf("read the saved-text and close-wait schema: %v", err)
				}
				wantCloseWait := wantCloseWaitRecords == 1
				if !savedTextTable || closeWaitColumn != wantCloseWait || closeWaitTrigger != wantCloseWait {
					t.Fatalf("saved-text table=%t, close-wait column=%t and trigger=%t, want true, %t and %t",
						savedTextTable, closeWaitColumn, closeWaitTrigger, wantCloseWait, wantCloseWait)
				}
				t.Logf("schema_migrations records saved text %d once and close wait %d %d times",
					savedTextMigration, closeWaitMigration, closeWaitRecords)
				return *savedTextApplied
			}
			savedTextApplied := checkSchema(0)

			tour := newRouteTourOn(t, database, nil)
			issue := tour.issue(t)
			rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
			rig.serveTaskPullIdentity(repo, number)
			setDefaultRepository(t, rig.handler, legionProjectOf(issue.Key), repo)
			rig.setPlan(t, graphTask(task))
			team, teamRun := activeTaskTeam(t, tour)
			setDefaultRepository(t, rig.handler, legionProjectOf(team.issue.Key), repo)
			grant := decodeBody[report.TaskGrant](t, wantStatus(t, "take the native task", rig.call(t, http.MethodPost,
				"/tasks/"+task+"/take", team.daemon, outsideTaskTakeBody(team.issue.Key, teamRun, rig.revision(t, task), repo, "implementer")), http.StatusOK))
			worker := team.worker(t, "session-native-close-wait-upgrade-worker")
			binding := uuid.NewString()
			wantStatus(t, "confirm the native task's launch", rig.call(t, http.MethodPut,
				"/runs/"+grant.Attempt+"/launches/1"+durableReportBind, team.daemon, report.Binding{
					TeamRun: teamRun, Session: worker.Token, BindingID: binding, ReadinessRevision: rig.launchRevision(t, grant.Attempt),
				}), http.StatusOK)

			repoID, pullID := testPullIDs(repo, number)
			providerTime := databaseNow(t, database.Pool).Add(-time.Minute).Truncate(time.Second)
			observe := func(owner, state, title string, checked time.Time) {
				t.Helper()
				providerTime = providerTime.Add(time.Second)
				repository := map[string]any{"id": repoID, "full_name": repo}
				pull := map[string]any{
					"id": pullID, "number": number, "title": title, "state": state, "updated_at": providerTime,
					"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number),
					"head":     map[string]any{"sha": taskWorkflowHead, "ref": "legion/" + owner + "-upgrade", "repo": repository},
					"base":     map[string]any{"sha": strings.Repeat("c", 40), "ref": "main", "repo": repository},
				}
				tour.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
					WriteJSON(w, http.StatusOK, pull)
				})
				deps := rig.served.deps
				if err := deps.Attributor.RefreshPullRequestHead(ctx, database.Pool, deps.GitHub, nil, nil, repo, number, checked); err != nil {
					t.Fatalf("store the provider observation of %s#%d: %v", repo, number, err)
				}
			}
			observe(issue.Key, "open", "First complete observation", databaseNow(t, database.Pool))
			receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the exact native result before migration", rig.submit(t, grant.Attempt, binding, worker, report.Facts{
				Summary: "Prepared the implementation", Commit: taskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repoID, PullID: pullID},
			}), http.StatusOK))
			if receipt.ID == "" || receipt.Status != report.Accepted {
				t.Fatalf("the native report did not produce a standing receipt: %+v", receipt)
			}
			var acceptedAt time.Time
			if err := database.Pool.QueryRow(ctx, `select min(created_at) from events
				where issue_key = $1 and type = $2 and payload->>'receipt' = $3 and payload->>'run' = $4`,
				issue.Key, report.Event, receipt.ID, grant.Attempt).Scan(&acceptedAt); err != nil {
				t.Fatalf("read the original report's acceptance time: %v", err)
			}
			observedAt := databaseNow(t, database.Pool)
			if !observedAt.After(acceptedAt) {
				t.Fatalf("fixture needs distinct acceptance and observation times, got %v and %v", acceptedAt, observedAt)
			}
			owner, state := issue.Key, "open"
			switch name {
			case "closed":
				state = "closed"
			case "foreign-issue":
				owner = team.issue.Key
			}
			observe(owner, state, "Current complete observation", observedAt)
			checkedAt := observedAt
			verifiedAt := providerTime
			switch name {
			case "stale-proof":
				verifiedAt = verifiedAt.Add(-time.Second)
				seedExec(t, database, "store an older proof for the same SHA and repository", `update pull_request_heads
					set verified_repository_event_at = $3 where repo = $1 and number = $2`, repo, number, verifiedAt)
			case "no-facts-bearing-read-time":
				checkedAt = databaseNow(t, database.Pool)
				if !checkedAt.After(observedAt) {
					t.Fatalf("fixture needs a later check that supplied no facts, got %v after %v", checkedAt, observedAt)
				}
				if err := delivery.MarkPullRequestHeadChecked(ctx, database.Pool, repo, number, checkedAt); err != nil {
					t.Fatalf("record a refresh that supplied no facts: %v", err)
				}
			}

			var healthy bool
			if err := database.Pool.QueryRow(ctx, `select coalesce(issue_key = $3 and state = $4
				and head_sha = $5 and attribution_complete and verified_head_repository = repo
				and verified_repository_head_sha = head_sha and verified_repository_event_at = $6 and event_at = $7
				and facts_at = $8 and checked_at = $9 and pull_repository_id = $10 and pull_request_id = $11
				and attribution_rule = $12 and read_inputs_digest is not null and base_sha = $13
				and base_sha_head = head_sha and base_sha_ref = base_ref and base_sha_event_at = event_at and not base_sha_unordered, false)
				from pull_request_heads where repo = $1 and number = $2`, repo, number, owner, state,
				taskWorkflowHead, verifiedAt, providerTime, observedAt, checkedAt, repoID, pullID, delivery.AttributionRuleVersion,
				strings.Repeat("c", 40)).Scan(&healthy); err != nil || !healthy {
				t.Fatalf("prior schema did not retain the intended observation and ordered metadata, ready=%t, error=%v", healthy, err)
			}
			assertDue := func(want bool) {
				t.Helper()
				heads, err := delivery.ListStalePullRequestHeads(ctx, database.Pool, delivery.PullRequestHeadBatch)
				if err != nil {
					t.Fatal(err)
				}
				if due := slices.ContainsFunc(heads, func(head delivery.PullRequestHead) bool { return head.Repo == repo && head.Number == number }); due != want {
					t.Errorf("bounded reconciliation offers %s#%d=%t, want %t (batch %+v)", repo, number, due, want, heads)
				}
			}
			assertDue(false)
			metadata := func() (string, *time.Time) {
				t.Helper()
				var row string
				var checked *time.Time
				if err := database.Pool.QueryRow(ctx, `select (to_jsonb(h) - array['attributed_open_since', 'checked_at'])::text, checked_at
					from pull_request_heads h where repo = $1 and number = $2`, repo, number).Scan(&row, &checked); err != nil {
					t.Fatal(err)
				}
				return row, checked
			}
			before, _ := metadata()
			providerReads := tour.github.requests.Load()
			if providerReads == 0 {
				t.Fatal("fixture did not exercise the GitHub request counter")
			}
			if err := database.Migrate(ctx); err != nil {
				t.Fatalf("apply the candidate's embedded migration set: %v", err)
			}
			if recorded := checkSchema(1); !recorded.Equal(savedTextApplied) {
				t.Fatalf("candidate changed the saved-text migration's applied_at from %v to %v", savedTextApplied, recorded)
			}
			assertDue(name == "no-facts-bearing-read-time")
			if after, stamp := metadata(); after != before ||
				(name == "no-facts-bearing-read-time" && stamp != nil) ||
				(name != "no-facts-bearing-read-time" && (stamp == nil || !stamp.Equal(checkedAt))) {
				t.Errorf("upgrade changed the retained observation metadata: before=%s after=%s checked_at=%v", before, after, stamp)
			}

			read := func() []nativeCloseWaitHead {
				t.Helper()
				response := wantStatus(t, "read workflow without a new pull observation", rig.call(t, http.MethodGet, "/workflow", rig.daemon, nil), http.StatusOK)
				view := decodeBody[issueWorkflowSnapshot](t, response)
				if view.TaskWorkflow == nil || !view.Open {
					t.Fatalf("the source workflow must stay open: %s", response.Body)
				}
				attempt := taskAttemptIn(t, *view.TaskWorkflow, grant.Attempt)
				if slot := taskSlotIn(t, *view.TaskWorkflow, task); slot.Attempt != grant.Attempt || !attempt.PassStands || attempt.Delivered ||
					attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Report.Commit != taskWorkflowHead {
					t.Fatalf("workflow lost the selected undelivered result: slot=%+v attempt=%+v", slot, attempt)
				}
				return decodeBody[struct {
					CloseWait struct {
						InFlight []nativeCloseWaitHead `json:"inFlight"`
					} `json:"closeWait"`
				}](t, response).CloseWait.InFlight
			}
			holds := read()
			if after := tour.github.requests.Load(); after != providerReads {
				t.Errorf("upgrade and workflow read made %d GitHub requests", after-providerReads)
			}
			if name != "verified-open" {
				if len(holds) != 0 {
					t.Errorf("upgrade exposed an unqualified close wait: %+v", holds)
				}
				return
			}
			if len(holds) != 1 || holds[0].Task != task || holds[0].Head != taskWorkflowHead || !holds[0].Since.Equal(observedAt) {
				t.Fatalf("upgraded workflow closeWait.inFlight = %+v, want %s at %s since facts-bearing read %v", holds, task, taskWorkflowHead, observedAt)
			}
			observe(owner, state, "New metadata for the same verified open head", databaseNow(t, database.Pool))
			if after := read(); len(after) != 1 || !after[0].Since.Equal(observedAt) {
				t.Errorf("same-head refresh changed the backfilled wait start %v: %+v", observedAt, after)
			}
		})
	}
}
