//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestIssueTimelineShowsRestoredDocument(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	doc := tour.IssueDocument(t, issue.Key, "restored-notes.md", "# Notes\n")
	visible := func() bool {
		return slices.ContainsFunc(timelineAnswer(t, tour, issue.Key, "alice").Outputs, func(output timelineTestOutput) bool {
			return output.Kind == "document" && output.Name == doc.Name
		})
	}
	if !visible() {
		t.Fatal("the live notes are absent from the issue timeline before deletion")
	}
	apitest.SeedExec(t, tour.Database, "a delete mark an earlier build wrote", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, doc.ID)
	if visible() {
		t.Fatal("the deleted notes appear in the issue timeline")
	}
	apitest.SeedExec(t, tour.Database, "an earlier restore cleared the mark but kept the row", `
		update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid`, doc.ID)
	if !visible() {
		t.Fatal("the restored notes are absent from the issue timeline")
	}
}

func TestIssueTimelineAssignsEachDocumentVersionToTheLatestMatchingRun(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key)+`
:::plan_task{#collaborate steps="implementer"}
Help with the document
:::
`)
	base := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	const session = "overlapping-document-writer"
	const collaborator = "collaborating-document-writer"
	timelineRun(t, tour, issue, "ready", session, base, map[string]any{"role": "planner", "type": "planning"})
	timelineRun(t, tour, issue, "work", session, base.Add(10*time.Minute), nil)
	timelineRun(t, tour, issue, "collaborate", collaborator, base.Add(10*time.Minute+time.Second), nil)
	const shared = "shared-notes.md"
	const overlap = "overlap-only.md"
	const outside = "another-author.md"
	before, during := base.Add(5*time.Minute), base.Add(11*time.Minute)
	latest, afterward := base.Add(12*time.Minute), base.Add(13*time.Minute)
	sharedDoc := tour.IssueDocument(t, issue.Key, shared, "# First version\n")
	overlapDoc := tour.IssueDocument(t, issue.Key, overlap, "# Written in the overlap\n")
	outsideDoc := tour.IssueDocument(t, issue.Key, outside, "# Written by a different session\n")
	owner := "/api/v1/issues/" + issue.Key + "/artifacts"
	for _, content := range []string{"# Second version\n", "# Third version\n", "# Fourth version\n"} {
		apitest.WantStatus(t, "upload the next version", apitest.DispatchRequest(t, tour.Handler, http.MethodPost, owner, map[string]any{
			"name": shared, "content": content, "precondition": apitest.UploadBaseNamed(t, tour.Handler, owner, shared),
		}, "alice"), http.StatusCreated)
	}
	for _, version := range []struct {
		artifactID string
		number     int
		at         time.Time
		authors    string
	}{
		{sharedDoc.ID, 1, before, `[{"kind":"session","id":"overlapping-document-writer"}]`},
		{sharedDoc.ID, 2, during, `[{"kind":"session","id":"overlapping-document-writer"}]`},
		{sharedDoc.ID, 3, latest, `[{"act":{"session":"overlapping-document-writer"}}]`},
		{sharedDoc.ID, 4, afterward, `[{"kind":"session","id":"another-writer"}]`},
		{overlapDoc.ID, 1, during, `[{"kind":"session","id":"overlapping-document-writer"},{"act":{"session":"collaborating-document-writer"}}]`},
		{outsideDoc.ID, 1, afterward, `[{"kind":"session","id":"another-writer"}]`},
	} {
		apitest.SeedExec(t, tour.Database, "date a document version and name its author", `
			update artifact_versions set created_at = $3, authors = $4::jsonb
			where artifact_id = $1::uuid and number = $2`, version.artifactID, version.number, version.at, version.authors)
	}
	answer := timelineAnswer(t, tour, issue.Key, "alice")
	if len(answer.Tasks) != 3 || answer.Tasks[0].Key != "ready" || answer.Tasks[1].Key != "work" || answer.Tasks[2].Key != "collaborate" {
		t.Fatalf("expected ready, work and collaborate in plan order, got %+v", answer.Tasks)
	}
	for i, wantSession := range []string{session, session, collaborator} {
		task := answer.Tasks[i]
		if len(task.Runs) != 1 || task.Runs[0].Session != wantSession || string(task.Runs[0].EndedAt) != "null" {
			t.Fatalf("%s needs one open run by %s, got %+v", task.Key, wantSession, task.Runs)
		}
	}
	wantDocuments := func(owner string, outputs []timelineTestOutput, want map[string]time.Time) {
		t.Helper()
		seen := make(map[string]bool)
		for _, output := range outputs {
			if output.Name != shared && output.Name != overlap && output.Name != outside {
				continue
			}
			at, expected := want[output.Name]
			if !expected || seen[output.Name] || output.Kind != "document" || !output.At.Equal(at) {
				t.Errorf("%s received %+v, want only one of each document in %v", owner, output, want)
			}
			seen[output.Name] = true
		}
		for name := range want {
			if !seen[name] {
				t.Errorf("%s did not receive %s in %+v", owner, name, outputs)
			}
		}
	}
	wantDocuments("the earlier run", answer.Tasks[0].Outputs, map[string]time.Time{shared: before})
	wantDocuments("the later run", answer.Tasks[1].Outputs, map[string]time.Time{shared: latest, overlap: during})
	wantDocuments("the collaborator's run", answer.Tasks[2].Outputs, map[string]time.Time{overlap: during})
	wantDocuments("the issue", answer.Outputs, map[string]time.Time{outside: afterward})
}

func TestIssueTimelineKeepsIssueDocumentsOffTasks(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	plan := tour.IssueDocument(t, issue.Key, "widget-work.md", ":::plan_task{#ready steps=\"planner\"}\nPrepare the work\n:::\n")
	tour.WritePlan(t, issue, "83cad223-7243-460c-a6bb-fece93940316", map[string]any{
		"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": 1,
		"tasks": []map[string]any{{"id": "ready", "steps": []string{"planner"}}},
	})
	verification := tour.IssueDocument(t, issue.Key, "verification.md", "# Verification\n")
	notes := tour.IssueDocument(t, issue.Key, "widget-notes.md", "# Working notes\n")
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	timelineRun(t, tour, issue, "ready", "widget-planner", start, map[string]any{"role": "planner", "type": "planning"})
	apitest.SeedExec(t, tour.Database, "the task's planning session authored the issue documents and notes", `
		update artifact_versions v set created_at = $3, authors = '[{"kind":"session","id":"widget-planner"}]'::jsonb
		from artifacts a where a.id = v.artifact_id and a.issue_key = $1
			and (a.is_primary or a.id::text = any($2))`, issue.Key, []string{plan.ID, verification.ID, notes.ID}, start.Add(time.Minute))

	answer := timelineAnswer(t, tour, issue.Key, "alice")
	task := timelineTaskByKey(t, answer, "ready")
	if len(task.Outputs) != 1 || task.Outputs[0].Name != notes.Name {
		t.Errorf("only working notes belong to the planning task, got %+v", task.Outputs)
	}
	documents := make([]string, 0, len(answer.Outputs))
	for _, output := range answer.Outputs {
		if output.Kind == "document" {
			documents = append(documents, output.Name)
		}
	}
	slices.Sort(documents)
	if !slices.Equal(documents, []string{"spec.md", "verification.md", "widget-work.md"}) {
		t.Errorf("issue documents = %v, want spec, verification and selected plan", documents)
	}
}

const timelineReviewRepo = "Example/Timeline-Review"
const timelineReviewHeadRepo = "EXAMPLE/timeline-review"

type timelineReviewOutput struct {
	Kind          string          `json:"kind"`
	Number        int             `json:"number"`
	State         string          `json:"state"`
	Draft         bool            `json:"draft"`
	FirstReviewAt json.RawMessage `json:"first_review_at"`
	AwaitsReview  *bool           `json:"awaits_first_review"`
}

func timelineReviewTour(t *testing.T) (*testserver.RouteTour, string, []string) {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{timelineReviewRepo}},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TIME", "Timeline review facts", "# Spec\n")
	return &testserver.RouteTour{Handler: handler, Database: database}, issue.Key, deps.MergeWindowRepos
}

func timelineReviewOutputs(t *testing.T, tour *testserver.RouteTour, issue string) map[int]timelineReviewOutput {
	t.Helper()
	response := apitest.WantStatus(t, "read pull requests in the issue timeline", tour.Serve(timelineRequest(t, issue, "alice")), http.StatusOK)
	answer := timelineOf[struct {
		Outputs []timelineReviewOutput `json:"outputs"`
	}](t, response)
	pulls := make(map[int]timelineReviewOutput)
	for _, output := range answer.Outputs {
		if output.Kind == "pull_request" {
			if _, exists := pulls[output.Number]; exists {
				t.Fatalf("timeline repeats pull request #%d: %s", output.Number, response.Body)
			}
			pulls[output.Number] = output
		}
	}
	return pulls
}

func recordTimelineReview(t *testing.T, tour *testserver.RouteTour, repos []string, number int, reviewer string, id int, state string, at time.Time) {
	t.Helper()
	head := fmt.Sprintf("%040d", number)
	payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":"%s","number":"%d","head_sha":"%s","author":"%s","review_id":"%d","state":"%s","commit_id":"%s","submitted_at":"%s"}`,
		timelineReviewHeadRepo, number, head, reviewer, id, state, head, at.UTC().Format(time.RFC3339Nano))
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), tour.Database.Pool, repos, payload); err != nil || !wrote {
		t.Fatalf("record pull request #%d's review %d: wrote %t, %v", number, id, wrote, err)
	}
}

func TestIssueTimelineKeepsFirstReviewWhenLatestReviewChanges(t *testing.T) {
	t.Parallel()
	tour, issue, repos := timelineReviewTour(t)
	const pull = 41
	first := apitest.DatabaseClock(t, tour.Database).Truncate(time.Second).Add(-time.Hour)
	firstObserved := first.Add(5 * time.Minute)
	latest := first.Add(40 * time.Minute)
	recordTimelineReview(t, tour, repos, pull, "alice", 4101, "approved", firstObserved)
	var headExists bool
	if err := tour.Database.Pool.QueryRow(t.Context(), `select exists (select from pull_request_heads where number = $1)`, pull).Scan(&headExists); err != nil || headExists {
		t.Fatalf("review arrived before the head, but head exists = %t, %v", headExists, err)
	}
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: timelineReviewHeadRepo, Number: pull, State: "open", Issue: issue})
	recordTimelineReview(t, tour, repos, pull, "bob", 4102, "approved", first.Add(20*time.Minute))
	recordTimelineReview(t, tour, repos, pull, "alice", 4103, "changes_requested", latest)
	expectTimelineFirstReview(t, tour, issue, pull, "open", firstObserved)
	recordTimelineReview(t, tour, repos, pull, "alice", 4100, "approved", first)
	var latestID int
	var latestAt time.Time
	var latestState string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select review_id, submitted_at, state from pull_request_reviews
		where repo = $1 and number = $2 and reviewer = 'alice'`, timelineReviewRepo, pull).Scan(&latestID, &latestAt, &latestState); err != nil ||
		latestID != 4103 || !latestAt.Equal(latest) || latestState != "CHANGES_REQUESTED" {
		t.Fatalf("delivery's latest review = %d %s %q, %v; want 4103 at %s with changes requested", latestID, latestAt, latestState, err, latest)
	}
	expectTimelineFirstReview(t, tour, issue, pull, "open", first)
}

// TestTheTimelineShowsFirstReviewsAsTheRoleOfARequest reads an issue's timeline as the role of a request, which has no right on the
// tables of the merge window. It gets a reviewed pull request with the time of its first review, and one that waits for its first. Of a
// pull request that only a record of an earlier delivery tells of, it gets no first review. Control: the read fails once one of the
// functions that it asks has the rights of its caller.
func TestTheTimelineShowsFirstReviewsAsTheRoleOfARequest(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{timelineReviewRepo}},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "TIME", "Timeline review facts", "# Spec\n").Key
	requests := testserver.RoutesOnRequests(t, database, served, "GET /api/v2/issues/{key}")
	storetest.OpenTaskTables(t, database)
	tour := &testserver.RouteTour{Handler: requests, Database: database}
	const reviewed, waiting, recorded = 61, 62, 63
	first := apitest.DatabaseClock(t, database).Truncate(time.Second).Add(-time.Hour)
	for _, number := range []int{reviewed, waiting} {
		apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: timelineReviewHeadRepo, Number: number, State: "open", Issue: issue})
		recordTimelineOpened(t, tour, deps.MergeWindowRepos, number)
	}
	apitest.SeedExec(t, database, "a record of an earlier delivery", `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
		values ($1, $2, 'An earlier delivery', '', 'alice', now(), now(), $3)`, timelineReviewHeadRepo, recorded, issue)
	for _, number := range []int{reviewed, recorded} {
		recordTimelineReview(t, tour, deps.MergeWindowRepos, number, "alice", 100*number, "approved", first)
	}
	expectTimelineFirstReview(t, tour, issue, reviewed, "open", first)
	outputs := timelineReviewOutputs(t, tour, issue)
	for number, awaits := range map[int]bool{waiting: true, recorded: false} {
		if output := outputs[number]; string(output.FirstReviewAt) != "null" || output.AwaitsReview == nil || *output.AwaitsReview != awaits {
			t.Errorf("pull #%d = %+v, want no first review and awaits_first_review = %t", number, output, awaits)
		}
	}
	for _, function := range []string{"pull_request_window_state(text, integer, text, text)", "pull_request_reviewed(text, integer)"} {
		apitest.SeedExec(t, database, "give a function the rights of its caller", "alter function public."+function+" security invoker")
		if refused := tour.Serve(timelineRequest(t, issue, "alice")); refused.Code == http.StatusOK {
			t.Errorf("the timeline answers 200 while %s has the rights of its caller", function)
		}
		apitest.SeedExec(t, database, "give it the owner's rights back", "alter function public."+function+" security definer")
	}
}

func expectTimelineFirstReview(t *testing.T, tour *testserver.RouteTour, issue string, pull int, state string, first time.Time) {
	t.Helper()
	output := timelineReviewOutputs(t, tour, issue)[pull]
	var got time.Time
	if err := json.Unmarshal(output.FirstReviewAt, &got); err != nil || !got.Equal(first) || output.State != state {
		t.Errorf("pull #%d is %q with first_review_at = %s, want %q and %s", pull, output.State, output.FirstReviewAt, state, first)
	}
	if output.AwaitsReview == nil || *output.AwaitsReview {
		t.Errorf("pull #%d awaits_first_review = %v, want present and false after a review", pull, output.AwaitsReview)
	}
}

func TestIssueTimelineRetainsFirstReviewWhenCurrentReviewsAreGone(t *testing.T) {
	t.Parallel()
	tour, issue, repos := timelineReviewTour(t)
	const pull = 47
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: timelineReviewHeadRepo, Number: pull, State: "open", Issue: issue})
	first := apitest.DatabaseClock(t, tour.Database).Truncate(time.Second).Add(-time.Hour)
	recordTimelineReview(t, tour, repos, pull, "alice", 4701, "approved", first)
	expectTimelineFirstReview(t, tour, issue, pull, "open", first)
	apitest.SeedExec(t, tour.Database, "a merge changed the pull request's head", `
		update pull_request_heads set state = 'merged', head_sha = 'new-head', merged_at = now()
		where repo = $1 and number = $2`, timelineReviewHeadRepo, pull)
	apitest.SeedExec(t, tour.Database, "the completed closed pull read cleared current opinions", `
		delete from pull_request_reviews where repo = $1 and number = $2 and state <> 'DISMISSED'`, timelineReviewRepo, pull)
	expectTimelineFirstReview(t, tour, issue, pull, "merged", first)
	apitest.SeedExec(t, tour.Database, "an open head with no current opinions after a reread", `
		update pull_request_heads set state = 'open', merged_at = null where repo = $1 and number = $2`, timelineReviewHeadRepo, pull)
	expectTimelineFirstReview(t, tour, issue, pull, "open", first)
}

func TestIssueTimelineDoesNotDateFirstReviewFromDismissalAlone(t *testing.T) {
	t.Parallel()
	tour, issue, repos := timelineReviewTour(t)
	const pull = 48
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: timelineReviewHeadRepo, Number: pull, State: "open", Issue: issue})
	first := apitest.DatabaseClock(t, tour.Database).Truncate(time.Second).Add(-time.Hour)
	payload := fmt.Sprintf(`{"kind":"review","action":"dismissed","repo":"%s","number":"%d","head_sha":"%040d","author":"alice","review_id":"4801","state":"dismissed","commit_id":"%040d","submitted_at":"%s"}`,
		timelineReviewHeadRepo, pull, pull, pull, first.UTC().Format(time.RFC3339))
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), tour.Database.Pool, repos, payload); err != nil || !wrote {
		t.Fatalf("record a dismissal: wrote %t, %v", wrote, err)
	}
	output := timelineReviewOutputs(t, tour, issue)[pull]
	if string(output.FirstReviewAt) != "null" || output.AwaitsReview == nil || *output.AwaitsReview {
		t.Errorf("pull #%d with a dismissal and no submitted review = %+v, want null first_review_at and awaits_first_review = false", pull, output)
	}
}

func TestIssueTimelineKeepsFirstReviewUnknownForLegacyReviewer(t *testing.T) {
	t.Parallel()
	tour, issue, repos := timelineReviewTour(t)
	const pull = 42
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: timelineReviewHeadRepo, Number: pull, State: "open", Issue: issue})
	base := apitest.DatabaseClock(t, tour.Database).Truncate(time.Second).Add(-time.Hour)
	apitest.SeedExec(t, tour.Database, "a review row an earlier recorder wrote without its first review time", `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values (lower($1), $2, 'alice', 4201, 'APPROVED', $3, $4)`, timelineReviewRepo, pull, fmt.Sprintf("%040d", pull), base)
	check := func(stage string) {
		t.Helper()
		output := timelineReviewOutputs(t, tour, issue)[pull]
		if string(output.FirstReviewAt) != "null" {
			t.Errorf("pull #%d %s, first_review_at = %s, want null", pull, stage, output.FirstReviewAt)
		}
		if output.AwaitsReview == nil || *output.AwaitsReview {
			t.Errorf("pull #%d %s, awaits_first_review = %v, want present and false with a legacy review", pull, stage, output.AwaitsReview)
		}
	}
	check("with a legacy review")
	recordTimelineReview(t, tour, repos, pull, "bob", 4202, "approved", base.Add(10*time.Minute))
	recordTimelineReview(t, tour, repos, pull, "alice", 4203, "changes_requested", base.Add(20*time.Minute))
	check("after another reviewer and the legacy reviewer both submit")
}

func recordTimelineOpened(t *testing.T, tour *testserver.RouteTour, repos []string, number int) {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"pr","action":"opened","repo":"%s","number":"%d","head_sha":"%040d","state":"open","draft":"false"}`,
		timelineReviewHeadRepo, number, number)
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), tour.Database.Pool, repos, payload); err != nil || !wrote {
		t.Fatalf("record pull request #%d's opening in the merge window: wrote %t, %v", number, wrote, err)
	}
}

func TestIssueTimelineAwaitsFirstReviewOnlyForOpenPullsInConfiguredRepos(t *testing.T) {
	t.Parallel()
	tour, issue, repos := timelineReviewTour(t)
	const untracked = "example/untracked-reviews"
	apitest.SeedExec(t, tour.Database, "a repository whose window was read before it left the config", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now())`, untracked)
	for _, test := range []struct {
		name, repo, state string
		number            int
		opened, awaits    bool
	}{
		{"tracked open", timelineReviewHeadRepo, "open", 43, true, true},
		{"tracked open that the merge window holds no record of", timelineReviewHeadRepo, "open", 54, false, false},
		{"tracked closed", timelineReviewHeadRepo, "closed", 44, false, false},
		{"untracked open", untracked, "open", 45, false, false},
	} {
		apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: test.repo, Number: test.number, State: test.state, Issue: issue})
		if test.opened {
			recordTimelineOpened(t, tour, repos, test.number)
		}
		t.Run(test.name, func(t *testing.T) {
			output := timelineReviewOutputs(t, tour, issue)[test.number]
			if output.State != test.state || string(output.FirstReviewAt) != "null" || output.AwaitsReview == nil || *output.AwaitsReview != test.awaits {
				t.Errorf("pull #%d = %+v, want %q state, null first_review_at and awaits_first_review = %t", test.number, output, test.state, test.awaits)
			}
		})
	}
}

func TestIssueTimelineDoesNotAwaitAReviewSeenWithoutItsTime(t *testing.T) {
	t.Parallel()
	tour, issue, repos := timelineReviewTour(t)
	for _, test := range []struct {
		name, factsRepo string
		number          int
		seen, awaits    bool
	}{
		{"seen under the lower-case spelling", strings.ToLower(timelineReviewRepo), 50, true, false},
		{"seen under the configured spelling", timelineReviewRepo, 51, true, false},
		{"not seen", timelineReviewRepo, 52, false, true},
	} {
		apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: timelineReviewHeadRepo, Number: test.number, State: "open", Issue: issue})
		apitest.SeedExec(t, tour.Database, "a reconcile read that saw a review or none", `
			insert into pull_request_window_facts (repo, number, head_sha, review_seen) values ($1, $2, $3, $4)`,
			test.factsRepo, test.number, fmt.Sprintf("%040d", test.number), test.seen)
		t.Run(test.name, func(t *testing.T) {
			output := timelineReviewOutputs(t, tour, issue)[test.number]
			if string(output.FirstReviewAt) != "null" || output.AwaitsReview == nil || *output.AwaitsReview != test.awaits {
				t.Errorf("pull #%d = %+v, want null first_review_at and awaits_first_review = %t", test.number, output, test.awaits)
			}
		})
	}
	const pull = 53
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: timelineReviewHeadRepo, Number: pull, State: "open", Issue: issue})
	apitest.SeedExec(t, tour.Database, "a review seen under the lower-case spelling", `
		insert into pull_request_window_facts (repo, number, head_sha, review_seen) values ($1, $2, $3, true)`,
		strings.ToLower(timelineReviewRepo), pull, fmt.Sprintf("%040d", pull))
	recordTimelineReview(t, tour, repos, pull, "bob", 5301, "approved", apitest.DatabaseClock(t, tour.Database).Add(-time.Minute))
	if output := timelineReviewOutputs(t, tour, issue)[pull]; string(output.FirstReviewAt) != "null" || output.AwaitsReview == nil || *output.AwaitsReview {
		t.Errorf("pull #%d after a webhook under the configured spelling = %+v, want null first_review_at and awaits_first_review = false", pull, output)
	}
}

func TestIssueTimelineReadsDraftFromMixedCaseWindowFacts(t *testing.T) {
	t.Parallel()
	tour, issue, repos := timelineReviewTour(t)
	const pull = 46
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: timelineReviewHeadRepo, Number: pull, State: "open", Issue: issue})
	payload := fmt.Sprintf(`{"kind":"pr","action":"opened","repo":"%s","number":"%d","head_sha":"%040d","state":"open","draft":"true"}`,
		timelineReviewHeadRepo, pull, pull)
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), tour.Database.Pool, repos, payload); err != nil || !wrote {
		t.Fatalf("record draft in the merge window: wrote %t, %v", wrote, err)
	}
	var repo string
	var draft bool
	if err := tour.Database.Pool.QueryRow(t.Context(), `select repo, draft from pull_request_window_facts where number = $1`, pull).Scan(&repo, &draft); err != nil ||
		repo != timelineReviewRepo || !draft {
		t.Fatalf("stored window facts = %q with draft %t, %v; want %q with draft true", repo, draft, err, timelineReviewRepo)
	}
	if output := timelineReviewOutputs(t, tour, issue)[pull]; output.State != "open" || !output.Draft ||
		output.AwaitsReview == nil || *output.AwaitsReview {
		t.Errorf("pull #%d = %+v, want an open draft that is not awaiting review", pull, output)
	}
}

func TestIssueTimelineStillAwaitsFirstReviewAfterCommentOnlyReview(t *testing.T) {
	t.Parallel()
	tour, issue, repos := timelineReviewTour(t)
	const pull = 49
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: timelineReviewHeadRepo, Number: pull, State: "open", Issue: issue})
	recordTimelineOpened(t, tour, repos, pull)
	at := apitest.DatabaseClock(t, tour.Database).Add(-time.Minute)
	payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":"%s","number":"%d","state":"commented","author":"alice","review_id":"4901","submitted_at":"%s","head_sha":"%040d","commit_id":"%040d"}`,
		timelineReviewHeadRepo, pull, at.Format(time.RFC3339Nano), pull, pull)
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), tour.Database.Pool, repos, payload); err != nil || wrote {
		t.Fatalf("a comment-only review should leave review facts unchanged: wrote %t, error %v", wrote, err)
	}
	output := timelineReviewOutputs(t, tour, issue)[pull]
	if string(output.FirstReviewAt) != "null" || output.AwaitsReview == nil || !*output.AwaitsReview {
		t.Errorf("pull #%d should still await a first review after a comment-only review, got %+v", pull, output)
	}
}
