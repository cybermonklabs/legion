package delivery

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func headEvidenceRevision(t *testing.T, ctx context.Context, pool *store.Pool, issue string) [2]int64 {
	t.Helper()
	var revision [2]int64
	if err := pool.QueryRow(ctx, `
		select last_seq, (select count(*) from events where issue_key = $1) from issues where key = $1
	`, issue).Scan(&revision[0], &revision[1]); err != nil {
		t.Fatal(err)
	}
	return revision
}

func requireHeadEvidenceMove(t *testing.T, ctx context.Context, pool *store.Pool, owner, from, to, repo string, number int) {
	t.Helper()
	found := attributionEvents(t, ctx, pool, owner)
	if len(found) != 1 {
		t.Fatalf("%s has %d attribution events, want one", owner, len(found))
	}
	event := found[0]
	if creditedTo(event.Payload.From) != from || creditedTo(event.Payload.To) != to || event.Payload.Repo != repo || event.Payload.Number != number ||
		event.Payload.URL == "" || event.Payload.Source == "" || event.Payload.Reason == "" ||
		event.Actor != (model.Actor{Kind: "system", ID: "delivery-attribution"}) || event.Notify || event.Seq <= 0 {
		t.Fatalf("%s's move = %+v, want %q -> %q for %s#%d by the quiet attribution actor", owner, event, from, to, repo, number)
	}
	if revision := headEvidenceRevision(t, ctx, pool, owner); revision != [2]int64{int64(event.Seq), 1} {
		t.Fatalf("%s's revision = %v, want [%d 1]", owner, revision, event.Seq)
	}
}

func requireNoHeadEvidencePublication(t *testing.T, published <-chan model.Event) {
	t.Helper()
	select {
	case event := <-published:
		t.Fatalf("unexpected published event: %+v", event)
	default:
	}
}

func serveHeadEvidenceRefresh(t *testing.T, fake *fakeGitHub, head PullRequestHead) {
	t.Helper()
	payload := parentPullJSON(head.Number, head.Title, head.HeadRef, head.HeadSHA, head.State)
	payload["id"], payload["html_url"] = head.PullRequestID, head.URL
	payload["updated_at"] = head.EventAt.Format(time.RFC3339)
	payload["head"].(map[string]any)["repo"] = repositoryJSON(head.Repo, head.PullRepositoryID)
	payload["base"].(map[string]any)["repo"] = repositoryJSON(head.Repo, head.PullRepositoryID)
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", head.Repo, head.Number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, payload)
	})
	fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", head.Repo, head.Number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"sha": head.HeadSHA, "commit": map[string]any{"message": "Do the work"}}})
	})
}

func TestHeadEvidenceRecordsUnfencedMovesWithoutFinalizing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDefaultBranch(t, ctx, pool)
	closing, left, reached := seedHeadIssue(t, ctx, pool, 91), seedHeadIssue(t, ctx, pool, 92), seedHeadIssue(t, ctx, pool, 93)
	before := headEvidenceRevision(t, ctx, pool, closing)
	head := attributedHeadRow(2191, &left, sourceTitleBody)
	head.State, head.MergeCommitSHA = "merged", finalizedMerge
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	seedMergedPullRequest(t, ctx, pool, head.Repo, head.Number, time.Now().Add(-time.Hour), left)
	head.IssueKey, head.AttributionSource, head.AttributionReason = &reached, "branch", "the head branch legion/HEAD-93"
	broker := events.NewBroker()
	published, cancel := broker.Subscribe()
	defer cancel()
	pulls := CommitPulls{Heads: []PullRequestHead{head}}
	for attempt := range 2 {
		if accepted, err := StoreHeadEvidence(ctx, pool, broker, pulls, []string{closing}); err != nil || accepted != 1 {
			t.Fatalf("evidence attempt %d = %d, %v; want one accepted row", attempt, accepted, err)
		}
	}
	for _, owner := range []string{left, reached} {
		requireHeadEvidenceMove(t, ctx, pool, owner, left, reached, head.Repo, head.Number)
		found := attributionEvents(t, ctx, pool, owner)[0].Payload
		if found.Source != "branch" || found.Reason != "the head branch legion/HEAD-93" || found.URL != head.URL {
			t.Fatalf("move payload = %+v, want the ordinary branch attribution payload", found)
		}
		if found := finalizedPayloads(t, ctx, pool, owner); len(found) != 0 {
			t.Fatalf("evidence finalized %s: %+v", owner, found)
		}
	}
	var deliveryIssue string
	if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo = $1 and number = $2`, head.Repo, head.Number).Scan(&deliveryIssue); err != nil || deliveryIssue != reached {
		t.Fatalf("delivery credit = %q, %v; want %s", deliveryIssue, err, reached)
	}
	if after := headEvidenceRevision(t, ctx, pool, closing); after != before {
		t.Fatalf("closing revision = %v, want %v", after, before)
	}
	for range 2 {
		select {
		case event := <-published:
			var committed bool
			if err := pool.QueryRow(ctx, `select exists(select from events where id = $1)`, event.ID).Scan(&committed); err != nil || !committed {
				t.Fatalf("published event %d is not committed: %v", event.ID, err)
			}
		default:
			t.Fatal("the committed move was not published")
		}
	}
	requireNoHeadEvidencePublication(t, published)
}

func TestHeadEvidenceCreditsAnUnfencedAbsentHeadExactlyOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	closing, reached := seedHeadIssue(t, ctx, pool, 100), seedHeadIssue(t, ctx, pool, 101)
	before := headEvidenceRevision(t, ctx, pool, closing)
	head := attributedHeadRow(2196, &reached, sourceBranch)
	broker := events.NewBroker()
	for range 2 {
		if accepted, err := StoreHeadEvidence(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{head}}, []string{closing}); err != nil || accepted != 1 {
			t.Fatalf("absent unfenced evidence = %d, %v; want one accepted row", accepted, err)
		}
	}
	requireHeadEvidenceMove(t, ctx, pool, reached, "", reached, head.Repo, head.Number)
	if after := headEvidenceRevision(t, ctx, pool, closing); after != before {
		t.Fatalf("closing revision = %v, want %v", after, before)
	}
}

func TestHeadEvidenceDefersEveryFencedCreditEndpointUntilRefresh(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		from, to               int
		fenced                 []int
		absent, delivery, held bool
		incomplete             bool
	}{
		{name: "from", from: 94, to: 95, fenced: []int{94}, delivery: true},
		{name: "to", from: 94, to: 95, fenced: []int{95}},
		{name: "group member", from: 94, to: 95, fenced: []int{96, 95}},
		{name: "uncredit", from: 94, fenced: []int{94}},
		{name: "absent", to: 95, fenced: []int{95}, absent: true, held: true},
		{name: "delivery without head", from: 94, to: 95, fenced: []int{94}, absent: true, delivery: true},
		{name: "incomplete other pull", from: 94, fenced: []int{94}, incomplete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := map[int]string{}
			before := map[string][2]int64{}
			for _, number := range []int{94, 95, 96} {
				issue := seedHeadIssue(t, ctx, pool, number)
				issues[number], before[issue] = issue, headEvidenceRevision(t, ctx, pool, issue)
			}
			var from, to *string
			if tc.from != 0 {
				from = new(issues[tc.from])
			}
			if tc.to != 0 {
				to = new(issues[tc.to])
			}
			oldAt, newAt, checked := time.Date(2026, 12, 10, 5, 13, 16, 0, time.UTC), time.Date(2026, 12, 10, 5, 13, 18, 0, time.UTC), time.Now()
			old := attributedHeadRow(2192, from, sourceTitleBody)
			old.EventAt, old.CheckedAt = &oldAt, &checked
			if !tc.absent {
				if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(old)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.delivery {
				seedMergedPullRequest(t, ctx, pool, old.Repo, old.Number, oldAt, *from)
			}
			proposed := attributedHeadRow(old.Number, to, sourceBranch)
			proposed.EventAt, proposed.CheckedAt = &newAt, &checked
			if to != nil {
				proposed.HeadRef = "legion/" + *to
			} else {
				proposed.HeadRef, proposed.AttributionSource = "topic", "none"
			}
			if tc.incomplete {
				proposed.AttributionComplete = false
				proposed.PullRequestID++
			}
			if tc.held {
				if _, err := pool.Exec(ctx, `insert into commit_pull_reads (repo, sha, not_before, answered) values ($1, $2, now() + interval '1 hour', false)`, old.Repo, old.HeadSHA); err != nil {
					t.Fatal(err)
				}
			}
			fenced := make([]string, 0, len(tc.fenced))
			for _, number := range tc.fenced {
				fenced = append(fenced, issues[number])
			}
			broker := events.NewBroker()
			published, cancel := broker.Subscribe()
			defer cancel()
			evidence := func() string {
				var row string
				if err := pool.QueryRow(ctx, `select (to_jsonb(h) - 'checked_at' - 'unread_marks')::text
					from pull_request_heads h where repo = $1 and number = $2`, old.Repo, old.Number).Scan(&row); err != nil {
					t.Fatal(err)
				}
				return row
			}
			var preserved string
			if !tc.absent {
				preserved = evidence()
			}
			for attempt := range 2 {
				began, err := unreadMarksMade(ctx, pool)
				if err != nil {
					t.Fatal(err)
				}
				if accepted, err := StoreHeadEvidence(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{proposed}}, fenced); err != nil || accepted != 0 {
					t.Fatalf("fenced evidence = %d, %v; want zero accepted rows", accepted, err)
				}
				var mark int64
				if err := pool.QueryRow(ctx, `select unread_marks from pull_request_heads where repo = $1 and number = $2`,
					old.Repo, old.Number).Scan(&mark); err != nil || mark <= began {
					t.Fatalf("deferral %d left mark %d after read boundary %d, %v; want a newer mark even when already unread", attempt+1, mark, began, err)
				}
				if err := MarkPullRequestHeadChecked(ctx, pool, old.Repo, old.Number, began, checked); err != nil {
					t.Fatal(err)
				}
				row, found := readParentRow(t, ctx, pool, old.Repo, old.Number)
				if !found || row.checkedAt != nil {
					t.Fatalf("a read before deferral %d consumed its mark: %+v, found %t", attempt+1, row, found)
				}
				if tc.absent && attempt == 0 {
					preserved = evidence()
				}
				if got := evidence(); got != preserved {
					t.Fatalf("deferral %d changed protected evidence:\nbefore %s\nafter %s", attempt+1, preserved, got)
				}
			}
			var effects int
			if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries`).Scan(&effects); err != nil || effects != 0 {
				t.Fatalf("deferred delivery effects = %d, %v; want none", effects, err)
			}
			row, found := readParentRow(t, ctx, pool, old.Repo, old.Number)
			if !found || creditedTo(row.issueKey) != creditedTo(from) || row.complete == tc.absent || row.checkedAt != nil {
				t.Fatalf("deferred row = %+v, found %v; want previous credit %q, its previous completeness and unread", row, found, creditedTo(from))
			}
			if !tc.absent && readHead(t, ctx, pool, old.Repo, old.Number).HeadRef != old.HeadRef {
				t.Fatal("the deferred write replaced the existing head metadata")
			}
			if !tc.absent {
				var factsAt *time.Time
				if err := pool.QueryRow(ctx, `select facts_at from pull_request_heads where repo = $1 and number = $2`, old.Repo, old.Number).Scan(&factsAt); err != nil || factsAt == nil {
					t.Fatalf("deferred facts timestamp = %v, %v; want the previous observation retained", factsAt, err)
				}
			}
			if tc.delivery {
				var credit string
				if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo = $1 and number = $2`, old.Repo, old.Number).Scan(&credit); err != nil || credit != *from {
					t.Fatalf("deferred delivery credit = %q, %v; want %s", credit, err, *from)
				}
			}
			if tc.held {
				var held bool
				if err := pool.QueryRow(ctx, `select exists(select from commit_pull_reads where repo = $1 and sha = $2 and not answered)`, old.Repo, old.HeadSHA).Scan(&held); err != nil || !held {
					t.Fatalf("another request's claim survived = %v, %v; want true", held, err)
				}
			}
			for issue, revision := range before {
				if got := headEvidenceRevision(t, ctx, pool, issue); got != revision {
					t.Fatalf("%s's deferred revision = %v, want %v", issue, got, revision)
				}
			}
			requireNoHeadEvidencePublication(t, published)
			stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
			if err != nil || len(stale) != 1 || stale[0].Repo != old.Repo || stale[0].Number != old.Number {
				t.Fatalf("unread recovery targets = %+v, %v; want the deferred row", stale, err)
			}
			fake := newFakeGitHub(t)
			serveHeadEvidenceRefresh(t, fake, proposed)
			client, attributor := fake.newTestClient(), NewAttributor()
			for range 2 {
				if err := attributor.RefreshPullRequestHead(ctx, pool, client, broker, nil, old.Repo, old.Number, checked); err != nil {
					t.Fatalf("ordinary recovery refresh: %v", err)
				}
			}
			row, _ = readParentRow(t, ctx, pool, old.Repo, old.Number)
			if creditedTo(row.issueKey) != creditedTo(to) || !row.complete || row.checkedAt == nil {
				t.Fatalf("recovered row = %+v, want complete, checked credit %q", row, creditedTo(to))
			}
			if tc.delivery {
				var credit *string
				if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo = $1 and number = $2`, old.Repo, old.Number).Scan(&credit); err != nil || creditedTo(credit) != creditedTo(to) {
					t.Fatalf("recovered delivery credit = %q, %v; want %q", creditedTo(credit), err, creditedTo(to))
				}
			}
			for _, owner := range []*string{from, to} {
				if owner != nil {
					requireHeadEvidenceMove(t, ctx, pool, *owner, creditedTo(from), creditedTo(to), old.Repo, old.Number)
				}
			}
		})
	}
}

func TestHeadEvidenceChecksDroppedAliasCreditBeforeCollapse(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	left, reached := seedGadgetsIssue(t, ctx, pool, 91), seedGadgetsIssue(t, ctx, pool, 92)
	at, checked := time.Date(2026, 12, 10, 5, 13, 16, 0, time.UTC), time.Now()
	const number = 2193
	surviving, dropped := collidingSpellings(t, ctx, pool, number, at)
	for repo, issue := range map[string]string{surviving: reached, dropped: left} {
		if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3, attribution_source = 'branch', checked_at = $4, url = $5 where repo = $1 and number = $2`, repo, number, issue, checked, firstSourceURL(number)); err != nil {
			t.Fatal(err)
		}
	}
	seedMergedPullRequest(t, ctx, pool, dropped, number, at, left)
	head := attributedHeadRow(number, &reached, sourceBranch)
	head.Repo, head.HeadRef, head.EventAt, head.CheckedAt = dropped, "legion/"+reached, &at, &checked
	head.URL = fmt.Sprintf("https://github.com/%s/pull/%d", gadgetsRepo, number)
	head.PullRepositoryID, head.PullRequestID = testRepositoryID(gadgetsRepo), testPullRequestID(gadgetsRepo, number)
	broker := events.NewBroker()
	if accepted, err := StoreHeadEvidence(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{head}}, []string{left}); err != nil || accepted != 0 {
		t.Fatalf("alias evidence = %d, %v; want zero accepted rows", accepted, err)
	}
	for repo, issue := range map[string]string{surviving: reached, dropped: left} {
		row, found := readParentRow(t, ctx, pool, repo, number)
		if !found || creditedTo(row.issueKey) != issue || row.checkedAt != nil {
			t.Fatalf("deferred alias %s = %+v, found %v; want its old credit %s unread", repo, row, found, issue)
		}
		if revision := headEvidenceRevision(t, ctx, pool, issue); revision != [2]int64{} {
			t.Fatalf("deferred alias moved %s's revision to %v", issue, revision)
		}
	}
	var deliveryIssue string
	if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo = $1 and number = $2`, dropped, number).Scan(&deliveryIssue); err != nil || deliveryIssue != left {
		t.Fatalf("deferred alias delivery credit = %q, %v; want %s", deliveryIssue, err, left)
	}
	at = at.Add(time.Second)
	fake := newFakeGitHub(t)
	serveHeadEvidenceRefresh(t, fake, head)
	client, attributor := fake.newTestClient(), NewAttributor()
	for range 2 {
		if err := attributor.RefreshPullRequestHead(ctx, pool, client, broker, nil, dropped, number, checked); err != nil {
			t.Fatal(err)
		}
	}
	if _, found := readParentRow(t, ctx, pool, dropped, number); found {
		t.Fatal("ordinary recovery kept the dropped spelling")
	}
	if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo = $1 and number = $2`, dropped, number).Scan(&deliveryIssue); err != nil || deliveryIssue != reached {
		t.Fatalf("recovered alias delivery credit = %q, %v; want %s", deliveryIssue, err, reached)
	}
	for _, owner := range []string{left, reached} {
		requireHeadEvidenceMove(t, ctx, pool, owner, left, reached, surviving, number)
	}
}

func TestHeadEvidenceRecordsAnUnfencedAliasMoveBeforeCollapse(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	closing := seedGadgetsIssue(t, ctx, pool, 93)
	left, reached := seedGadgetsIssue(t, ctx, pool, 94), seedGadgetsIssue(t, ctx, pool, 95)
	const number = 2199
	at := time.Date(2026, 12, 10, 5, 13, 18, 0, time.UTC)
	surviving, dropped := collidingSpellings(t, ctx, pool, number, at)
	for repo, issue := range map[string]string{surviving: reached, dropped: left} {
		if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3, attribution_source = 'branch', url = $4 where repo = $1 and number = $2`, repo, number, issue, firstSourceURL(number)); err != nil {
			t.Fatal(err)
		}
	}
	head := attributedHeadRow(number, &reached, sourceBranch)
	head.Repo, head.EventAt = dropped, &at
	broker := events.NewBroker()
	for range 2 {
		if accepted, err := StoreHeadEvidence(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{head}}, []string{closing}); err != nil || accepted != 1 {
			t.Fatalf("unfenced alias evidence = %d, %v; want one accepted row", accepted, err)
		}
	}
	if _, found := readParentRow(t, ctx, pool, dropped, number); found {
		t.Fatal("unfenced evidence retained the dropped alias")
	}
	for _, owner := range []string{left, reached} {
		requireHeadEvidenceMove(t, ctx, pool, owner, left, reached, surviving, number)
	}
	if revision := headEvidenceRevision(t, ctx, pool, closing); revision != [2]int64{} {
		t.Fatalf("alias evidence changed the closing revision to %v", revision)
	}
}

func TestHeadEvidenceRejectsOlderFencedCreditWithoutDeferring(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	left, reached := seedHeadIssue(t, ctx, pool, 102), seedHeadIssue(t, ctx, pool, 103)
	newer, older, checked := time.Now(), time.Now().Add(-time.Hour), time.Now().UTC().Truncate(time.Microsecond)
	head := attributedHeadRow(2197, &left, sourceTitleBody)
	head.EventAt, head.CheckedAt = &newer, &checked
	if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(head)); err != nil {
		t.Fatal(err)
	}
	head.EventAt, head.IssueKey, head.State, head.MergeCommitSHA = &older, &reached, "merged", finalizedMerge
	broker := events.NewBroker()
	published, cancel := broker.Subscribe()
	defer cancel()
	if accepted, err := StoreHeadEvidence(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{head}}, []string{reached}); err != nil || accepted != 0 {
		t.Fatalf("older fenced evidence = %d, %v; want zero accepted rows", accepted, err)
	}
	row, found := readParentRow(t, ctx, pool, head.Repo, head.Number)
	if !found || creditedTo(row.issueKey) != left || !row.complete || row.checkedAt == nil || !row.checkedAt.Equal(checked) || row.state != "open" || row.mergeCommit != "" {
		t.Fatalf("guard-rejected evidence left %+v, found %v; want the checked, complete, open original", row, found)
	}
	var seeds int
	if err := pool.QueryRow(ctx, `select count(*) from branch_commits where sha = $1`, finalizedMerge).Scan(&seeds); err != nil || seeds != 0 {
		t.Fatalf("guard-rejected branch seeds = %d, %v; want none", seeds, err)
	}
	requireNoHeadEvidencePublication(t, published)
}

func TestHeadEvidenceJudgesCreditAgainBeforeItsFence(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	left, fenced := seedHeadIssue(t, ctx, pool, 104), seedHeadIssue(t, ctx, pool, 105)
	head := attributedHeadRow(2198, &left, sourceBranch)
	at, checked := time.Date(2026, 12, 10, 5, 13, 18, 0, time.UTC), time.Now()
	head.HeadRef, head.EventAt, head.CheckedAt = "legion/"+left, &at, &checked
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	serveHeadEvidenceRefresh(t, fake, head)
	pulls, err := NewAttributor().ReadPullRequestHead(ctx, pool, fake.newTestClient(), nil, head.Repo, head.Number, checked, HeadAnswers{})
	if err != nil || len(pulls.Heads) != 1 || creditedTo(pulls.Heads[0].IssueKey) != left {
		t.Fatalf("fetched evidence = %+v, %v; want credit %s", pulls, err, left)
	}
	pulls.Heads[0].IssueKey = &fenced
	broker := events.NewBroker()
	if accepted, err := StoreHeadEvidence(ctx, pool, broker, pulls, []string{fenced}); err != nil || accepted != 1 {
		t.Fatalf("overtaken attribution evidence = %d, %v; want the ordinary incomplete write, not a deferred move", accepted, err)
	}
	row, found := readParentRow(t, ctx, pool, head.Repo, head.Number)
	if !found || creditedTo(row.issueKey) != left || row.complete || row.checkedAt != nil {
		t.Fatalf("rejudged evidence = %+v, found %v; want the old credit incomplete and unread", row, found)
	}
	for _, issue := range []string{left, fenced} {
		if revision := headEvidenceRevision(t, ctx, pool, issue); revision != [2]int64{} {
			t.Fatalf("rejected attribution moved %s's revision to %v", issue, revision)
		}
	}
}

func TestHeadEvidenceDefersParentCreditToItsForkRecoveryRoute(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 97)
	fake := newFakeGitHub(t)
	fake.answerInstallation(parentRepo, http.StatusNotFound)
	serveForkOf(t, fake, forkRepo, parentRepo)
	const number = 2194
	const sha = "38a8ce3c5f0000000000000000000000000000a1"
	payload := parentPullJSON(number, "Do the work", "legion/"+issue, sha, "open")
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{payload})
	})
	reads := &parentReads{}
	servePulls(t, fake, reads, map[string]map[string]any{fmt.Sprintf("%s#%d", parentRepo, number): payload})
	attributor, client, broker, now := NewAttributor(), fake.newTestClient(), events.NewBroker(), time.Now()
	pulls, err := attributor.ReadCommitPulls(ctx, pool, client, nil, forkRepo, sha, now)
	if err != nil || len(pulls.Heads) != 1 {
		t.Fatalf("parent discovery = %+v, %v; want one row", pulls, err)
	}
	if accepted, err := StoreHeadEvidence(ctx, pool, broker, pulls, []string{issue}); err != nil || accepted != 0 {
		t.Fatalf("parent evidence = %d, %v; want deferred", accepted, err)
	}
	row, found := readParentRow(t, ctx, pool, parentRepo, number)
	if !found || row.readViaText() != forkRepo || row.issueKey != nil || row.complete || row.checkedAt != nil {
		t.Fatalf("parent recovery stub = %+v, found %v; want unread, uncredited via %s", row, found, forkRepo)
	}
	due, err := listDueParentPullRequests(ctx, pool, now.Add(-ParentPullRequestReadEvery), ParentPullRequestBatch)
	if err != nil || len(due) != 1 || due[0].Repo != parentRepo || due[0].Number != number {
		t.Fatalf("parent recovery targets = %+v, %v; want the stub", due, err)
	}
	for range 2 {
		if err := attributor.RefreshPullRequestHead(ctx, pool, client, broker, nil, parentRepo, number, now); err != nil {
			t.Fatal(err)
		}
	}
	requireHeadEvidenceMove(t, ctx, pool, issue, "", issue, parentRepo, number)
	if got := reads.of(fmt.Sprintf("%s#%d", parentRepo, number)); len(got) != 2 || got[0] != fake.installID || got[1] != fake.installID {
		t.Fatalf("parent refresh installations = %v, want two reads through the fork's installation %d", got, fake.installID)
	}
}

func TestHeadEvidencePublishesNoMoveWhenItsTransactionFails(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	left, reached := seedHeadIssue(t, ctx, pool, 98), seedHeadIssue(t, ctx, pool, 99)
	head := attributedHeadRow(2195, &left, sourceTitleBody)
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `alter table events add constraint refuse_attribution_evidence check (type <> 'issue.pull_request_attribution_changed')`); err != nil {
		t.Fatal(err)
	}
	broker := events.NewBroker()
	published, cancel := broker.Subscribe()
	defer cancel()
	head.IssueKey = &reached
	if accepted, err := StoreHeadEvidence(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{head}}, nil); err == nil || accepted != 0 {
		t.Fatalf("failed evidence = %d, %v; want an error and zero accepted rows", accepted, err)
	}
	if row := readHead(t, ctx, pool, head.Repo, head.Number); creditedTo(row.IssueKey) != left {
		t.Fatalf("failed evidence changed credit to %q, want %s", creditedTo(row.IssueKey), left)
	}
	for _, issue := range []string{left, reached} {
		if revision := headEvidenceRevision(t, ctx, pool, issue); revision != [2]int64{} {
			t.Fatalf("failed evidence changed %s's revision to %v", issue, revision)
		}
	}
	requireNoHeadEvidencePublication(t, published)
}

func TestHeadEvidenceRejectsAHeadClosedAfterClassification(t *testing.T) {
	t.Parallel()
	for _, fenced := range []bool{false, true} {
		name := "unfenced"
		if fenced {
			name = "fenced"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			left, reached := seedHeadIssue(t, ctx, pool, 106), seedHeadIssue(t, ctx, pool, 107)
			oldAt := time.Date(2026, 12, 10, 5, 13, 16, 0, time.UTC)
			newAt, checked := oldAt.Add(2*time.Second), time.Now()
			head := attributedHeadRow(2200, &left, sourceTitleBody)
			head.EventAt, head.CheckedAt = &oldAt, &checked
			if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(head)); err != nil {
				t.Fatal(err)
			}
			var classified string
			if err := pool.QueryRow(ctx, `select state from pull_request_heads where repo = $1 and number = $2`,
				head.Repo, head.Number).Scan(&classified); err != nil || classified != "open" {
				t.Fatalf("classification = %q, %v; want open", classified, err)
			}
			closed := head
			closedAt := oldAt.Add(time.Second)
			closed.State, closed.EventAt = "closed", &closedAt
			if err := UpsertPullRequestHead(ctx, pool, nil, withReadInputs(closed)); err != nil {
				t.Fatal(err)
			}
			readRow := func() string {
				t.Helper()
				var row string
				if err := pool.QueryRow(ctx, `select to_jsonb(h)::text from pull_request_heads h where repo = $1 and number = $2`,
					head.Repo, head.Number).Scan(&row); err != nil {
					t.Fatal(err)
				}
				return row
			}
			before := readRow()
			head.IssueKey, head.EventAt = &reached, &newAt
			broker := events.NewBroker()
			published, cancel := broker.Subscribe()
			defer cancel()
			var fences []string
			if fenced {
				fences = []string{left}
			}
			if accepted, err := StoreHeadEvidence(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{head}}, fences); err != nil || accepted != 0 {
				t.Fatalf("evidence after the classified head closed = %d, %v; want zero accepted rows", accepted, err)
			}
			if after := readRow(); after != before {
				t.Fatalf("neutral evidence changed the concurrently closed row:\nbefore %s\nafter  %s", before, after)
			}
			for _, issue := range []string{left, reached} {
				if revision := headEvidenceRevision(t, ctx, pool, issue); revision != [2]int64{} {
					t.Fatalf("rejected neutral evidence moved %s's revision to %v", issue, revision)
				}
			}
			requireNoHeadEvidencePublication(t, published)
			if written, err := StoreCommitPulls(ctx, pool, broker, CommitPulls{Heads: []PullRequestHead{head}}); err != nil || written != 1 {
				t.Fatalf("ordinary reclassified write = %d, %v; want one written row", written, err)
			}
			row, found := readParentRow(t, ctx, pool, head.Repo, head.Number)
			if !found || row.state != "open" || creditedTo(row.issueKey) != reached || !row.complete || row.checkedAt == nil {
				t.Fatalf("ordinary reclassified row = %+v, found %t; want checked open credit %s", row, found, reached)
			}
			for _, issue := range []string{left, reached} {
				requireHeadEvidenceMove(t, ctx, pool, issue, left, reached, head.Repo, head.Number)
			}
		})
	}
}

func TestABranchObservationDistinguishesAnAbsentAnswerFromAnExpiredRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/{comparison}", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	const commit = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	client, now := fake.newTestClient(), time.Now()
	branches, carry := &Branches{}, &BranchCarry{}
	answer, _, observed := branches.ApplyCommitOnBranch(ctx, nil, pool, client, HeadAnswers{}, carry, "acme/widgets", "main", commit, now, nil)
	if answer != BranchCarries || !observed.Read || observed.Found || observed.Stored {
		t.Fatalf("absent branch observation = %v %+v; want live yes, found false, stored false", answer, observed)
	}
	if _, err := pool.Exec(ctx, `insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values ('acme/widgets', 'main', $1, false, $2)`, commit, now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	answer, _, observed = branches.ApplyCommitOnBranch(ctx, nil, pool, client, HeadAnswers{}, carry, "acme/widgets", "main", commit, now, nil)
	if answer != BranchCarries || !observed.Read || !observed.Found || observed.Stored || observed.Answer != BranchUnknown {
		t.Fatalf("expired branch observation = %v %+v; want live yes, found true, original unknown, stored false", answer, observed)
	}
}
