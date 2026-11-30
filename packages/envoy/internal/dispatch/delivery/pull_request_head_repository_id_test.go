package delivery

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

// The ids GitHub gives the two repositories of the pull requests below: acmeWidgetsID is
// acme/widgets', which was called oldco/widgets before its rename, and squatterID is the id of a
// repository someone created under the freed name oldco/widgets after the rename, a fork of
// acme/widgets.
const (
	acmeWidgetsID int64 = 9000
	squatterID    int64 = 9100
)

// A pull request from a fork created under a renamed repository's old name is a fork's, by the
// REST read of a commit's pull requests (ReadThroughCommitPulls, INFRA-6554). oldco/widgets is
// renamed to acme/widgets. #61's head is in the fork: GitHub names its head repository
// oldco/widgets, a name of acme/widgets through the pair, with the fork's own id, and the pull
// request's repository with acme/widgets' id. The ids differ, so #61 credits nobody and its head
// is no basis for a result. #62 is the control: its head repository is named oldco/widgets too,
// with acme/widgets' own id, as GitHub named the repository before its rename, and it is credited
// to the issue its title names. Where the head was judged by its name, #61 was credited too.
func TestAPullRequestFromAForkUnderARenamedRepositorysOldNameIsAForks(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 61)
	renameOldcoWidgets(t, ctx, pool)
	attributor := NewAttributor(renamesOf(t, ctx, pool))
	heads := map[int]string{61: fakeSHA("f", 61), 62: fakeSHA("f", 62)}

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		pull := func(number int, headRepoID int64) map[string]any {
			return map[string]any{
				"number": number, "title": issue + " the work", "body": "",
				"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
				"state":    "open", "merged": false, "updated_at": "2026-02-06T00:00:00Z",
				"head": map[string]any{"ref": "topic", "sha": heads[number],
					"repo": map[string]any{"id": headRepoID, "full_name": "oldco/widgets"}},
				"base": map[string]any{"ref": "main", "repo": map[string]any{"id": acmeWidgetsID, "full_name": "acme/widgets"}},
			}
		}
		mustEncode(t, w, []any{pull(61, squatterID), pull(62, acmeWidgetsID)})
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the read-through paged the commit messages of #%s: a fork's attribute nobody, and the control's title names its issue", r.PathValue("number"))
		mustEncode(t, w, []any{})
	})
	if _, _, err := attributor.ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), "acme/widgets", heads[61], time.Now()); err != nil {
		t.Fatalf("read through the commit's pull requests: %v", err)
	}

	fork := readHead(t, attributor, ctx, pool, "acme/widgets", 61)
	if fork.IssueKey != nil || fork.AttributionSource != "none" {
		t.Errorf("#61 = %s %s, want nobody: its head repository's id is not acme/widgets' id, whatever its name", describeIssue(fork.IssueKey), fork.AttributionSource)
	}
	if attributed, err := attributor.HeadAttributedTo(ctx, pool, issue, heads[61]); err != nil || attributed {
		t.Errorf("HeadAttributedTo(%s, #61's head) = %v, %v; want false", issue, attributed, err)
	}
	own := readHead(t, attributor, ctx, pool, "acme/widgets", 62)
	if own.IssueKey == nil || *own.IssueKey != issue || own.AttributionSource != string(sourceTitleBody) {
		t.Errorf("#62 = %s %s, want %s from its title: its head repository's id is acme/widgets' id", describeIssue(own.IssueKey), own.AttributionSource, issue)
	}
	if attributed, err := attributor.HeadAttributedTo(ctx, pool, issue, heads[62]); err != nil || !attributed {
		t.Errorf("HeadAttributedTo(%s, #62's head) = %v, %v; want true", issue, attributed, err)
	}
}

// The same fork by the batched GraphQL read of the facts line (readFactsBatch), which names a
// repository's id databaseId: #63 is the fork's pull request and #64 the control, as #61 and #62
// above.
func TestABatchedReadOfAForkUnderARenamedRepositorysOldNameIsAForks(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 63)
	renameOldcoWidgets(t, ctx, pool)
	attributor := NewAttributor(renamesOf(t, ctx, pool))
	fake := newFakeGitHub(t)
	github := serveBatchGitHub(t, fake)
	const repo = "acme/widgets"
	second := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	for number, headRepoID := range map[int]int64{63: squatterID, 64: acmeWidgetsID} {
		pull := openPull(number, second)
		pull.title, pull.headRepo, pull.headRepoID, pull.baseRepoID = issue+" the work", "oldco/widgets", headRepoID, acmeWidgetsID
		github.set(repo, number, pull)
	}
	client := fake.newTestClient()
	refs := batchRefs(repo, 63, 64)
	answers := readBatchOrFail(t, attributor, ctx, pool, client, batchToken(t, ctx, client, repo), refs)
	for _, ref := range refs {
		answer := answers[ref]
		if answer.Head == nil {
			t.Fatalf("the answer of #%d holds no head row to write: %s", ref.Number, describeBatchAnswer(answer, true))
		}
		if _, err := attributor.upsertHeadUnderCanonicalName(ctx, pool, *answer.Head, ref.StoredUnder); err != nil {
			t.Fatalf("write the answer of #%d: %v", ref.Number, err)
		}
	}

	if fork := readHead(t, attributor, ctx, pool, repo, 63); fork.IssueKey != nil || fork.AttributionSource != "none" {
		t.Errorf("#63 = %s %s, want nobody: its head repository's id is not acme/widgets' id, whatever its name", describeIssue(fork.IssueKey), fork.AttributionSource)
	}
	if own := readHead(t, attributor, ctx, pool, repo, 64); own.IssueKey == nil || *own.IssueKey != issue || own.AttributionSource != string(sourceTitleBody) {
		t.Errorf("#64 = %s %s, want %s from its title: its head repository's id is acme/widgets' id", describeIssue(own.IssueKey), own.AttributionSource, issue)
	}
}

// Texts that hold no repository ids are judged by the head repository's name, as every texts row
// stored before migration 20261130033605 is until its next read of GitHub stores the ids: a rule
// of ids alone would judge each such row a fork's and credit it to nobody. #65's texts name
// acme/widgets, the pull request's own repository, as the head's and hold no ids, and #65 is
// credited to the issue its title names. The control is #66, whose texts name stranger/widgets and
// hold no ids: it is credited to nobody, so the name is what decides.
func TestTextsWithNoRepositoryIDsAreJudgedByTheHeadRepositorysName(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 65)
	at := time.Now().UTC().Truncate(time.Second)
	for number, headRepo := range map[int]string{65: "acme/widgets", 66: "stranger/widgets"} {
		title := issue + " the work"
		if err := unrenamed().UpsertPullRequestHead(ctx, pool, PullRequestHead{
			Repo: "acme/widgets", Number: number, HeadSHA: fakeSHA("n", number), HeadRef: "topic", BaseRef: "main",
			State: "open", Title: title, URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), EventAt: &at,
			Texts: &PullRequestTexts{HeadRepo: headRepo, BaseRef: "main", Title: title, CommitMessages: []string{}, MessagesRead: true},
		}); err != nil {
			t.Fatalf("store #%d with texts that hold no repository ids: %v", number, err)
		}
	}
	var withoutIDs int
	if err := pool.QueryRow(ctx, `
		select count(*) from pull_request_texts
		where repo = 'acme/widgets' and number in (65, 66) and head_repo_id is null and base_repo_id is null
	`).Scan(&withoutIDs); err != nil || withoutIDs != 2 {
		t.Fatalf("texts rows of #65 and #66 with no repository ids = %d (%v), want 2", withoutIDs, err)
	}
	if own := readHead(t, unrenamed(), ctx, pool, "acme/widgets", 65); own.IssueKey == nil || *own.IssueKey != issue || own.AttributionSource != string(sourceTitleBody) {
		t.Errorf("#65 = %s %s, want %s from its title: its texts name acme/widgets as the head's repository", describeIssue(own.IssueKey), own.AttributionSource, issue)
	}
	if fork := readHead(t, unrenamed(), ctx, pool, "acme/widgets", 66); fork.IssueKey != nil || fork.AttributionSource != "none" {
		t.Errorf("#66 = %s %s, want nobody: its texts name stranger/widgets as the head's repository", describeIssue(fork.IssueKey), fork.AttributionSource)
	}
}
