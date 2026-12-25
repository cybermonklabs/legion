package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const historyWrittenRepo = "acme/widgets"

func historyWrittenCopy(t *testing.T) (*store.Store, seededHeads) {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", strings.Join(strings.Fields(sql), " "), err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	exec(`insert into projects (key, name, next_number, default_assignee) values ('WRI', 'Written fixture', 4, 'alice')`)
	rk := ""
	seeded := seededHeads{Multiple: 1, Heads: []prHead{}}
	for n := 1; n <= 3; n++ {
		key, number := "WRI-"+strconv.Itoa(n), 100+n
		sha := strings.Repeat("a", 32) + strconv.Itoa(1000+n) + "abcd"
		rk = rank.Between(rk, "")
		exec(`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ($1, 'WRI', $2, $1, 'todo', '{"kind":"user","id":"alice"}'::jsonb, $3, $4)`, key, n, rk, historyWrittenRepo)
		exec(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url)
			values ($1, $2, $3, $4, 'main', 'open', $5, 'body', $6, $7)`,
			historyWrittenRepo, number, sha, "branch-"+strconv.Itoa(number), key, key+": change",
			"https://github.com/"+historyWrittenRepo+"/pull/"+strconv.Itoa(number))
		seeded.Heads = append(seeded.Heads, prHead{Repo: historyWrittenRepo, Number: number, SHA: sha, State: "open", IssueKey: key})
	}
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&seeded.ReadAt); err != nil {
		t.Fatal(err)
	}
	seeded.ReadAt = seeded.ReadAt.UTC()
	return database, seeded
}

// loadgen results-history-written writes the run's left-out issue as production holds one: a new
// issue of the project of the repository with the most seeded heads, closed more than 30 days
// ago, with no explicit link; a Verification document whose checks include one carrying ci_check;
// and one merged pull_request_heads row above every head of that repository, merged more than 30
// days ago, with checked_at at the copy's clock and this build's attribution rule, no CI row, no
// check row and no unread row. The delivery reconcile skips that head
// (delivery.ListStalePullRequestHeads), while a head of the copy no read has stamped is offered.
// The record names what it wrote.
func TestTheWrittenIssueIsClosedUnlinkedAndOutOfEveryReadersReach(t *testing.T) {
	t.Parallel()
	database, seeded := historyWrittenCopy(t)
	ctx := context.Background()
	dir := t.TempDir()
	headsPath, outPath := filepath.Join(dir, "seeded-heads.json"), filepath.Join(dir, resultsHistoryWrittenFile)
	heads, err := json.Marshal(seeded)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(headsPath, heads, 0o644); err != nil {
		t.Fatal(err)
	}
	pgPath := filepath.Join(dir, "pg-url")
	if err := os.WriteFile(pgPath, []byte(isolatedTestDatabaseURL(t, ctx, database)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := delivery.ListStalePullRequestHeads(ctx, database.Pool, delivery.PullRequestHeadBatch)
	if err != nil {
		t.Fatal(err)
	}
	if err := runResultsHistoryWritten([]string{"-pg-file", pgPath, "-heads", headsPath, "-out", outPath}); err != nil {
		t.Fatalf("results-history-written: %v", err)
	}
	rec, _, err := readStepFile[historyWrittenRecord](outPath, "written record", "loadgen results-history-written's record", false)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Error != "" || rec.Key == "" || rec.Repo != historyWrittenRepo || rec.ArtifactID == "" || len(rec.Checks) == 0 {
		t.Fatalf("the record is %+v; want the issue it wrote in %s, its document and its checks", rec, historyWrittenRepo)
	}
	largest := 0
	for _, h := range seeded.Heads {
		largest = max(largest, h.Number)
	}
	if rec.Number <= largest {
		t.Errorf("the written pull request is #%d; want one above every seeded head of %s (#%d)", rec.Number, historyWrittenRepo, largest)
	}

	var status, document string
	var closedAt, mergedAt, checkedAt time.Time
	var rule, links, ci, checks, unread int
	var state, headSHA, mergeSHA string
	if err := database.Pool.QueryRow(ctx, `
		select i.status, i.closed_at,
			(select count(*) from issue_external_links l where l.issue_key = i.key),
			h.state, h.head_sha, h.merge_commit_sha, h.merged_at, h.checked_at, h.attribution_rule,
			(select count(*) from check_states s where s.issue_key = i.key),
			(select count(*) from check_results r where r.issue_key = i.key),
			(select count(*) from pull_request_heads p where p.repo = h.repo and p.number = h.number and p.ci_read_sha is not null),
			(select v.markdown from artifact_versions v join artifacts a on a.id = v.artifact_id
				where a.issue_key = i.key and a.role = 'verification' order by v.number desc limit 1)
		from issues i join pull_request_heads h on h.issue_key = i.key
		where i.key = $1`, rec.Key).Scan(&status, &closedAt, &links, &state, &headSHA, &mergeSHA, &mergedAt, &checkedAt, &rule, &checks, &ci, &unread, &document); err != nil {
		t.Fatalf("read the written issue %s: %v", rec.Key, err)
	}
	now := rec.WrittenAt
	switch {
	case status != "done" || closedAt.After(now.Add(-30*24*time.Hour)):
		t.Errorf("the written issue %s is %s, closed at %s; want it done and closed more than 30 days before %s", rec.Key, status, closedAt, now)
	case links != 0:
		t.Errorf("the written issue %s holds %d explicit links; want none", rec.Key, links)
	case state != "merged" || mergedAt.After(now.Add(-30*24*time.Hour)) || headSHA != rec.SHA || mergeSHA != rec.MergeCommit:
		t.Errorf("the written head is %s at %s (merge %s), merged at %s; want the record's merged head more than 30 days old", state, headSHA, mergeSHA, mergedAt)
	case checkedAt.Before(now.Add(-time.Hour)) || rule != delivery.AttributionRuleVersion:
		t.Errorf("the written head was checked at %s under the rule %d; want the copy's clock and this build's rule %d", checkedAt, rule, delivery.AttributionRuleVersion)
	case checks != 0 || ci != 0 || unread != 0:
		t.Errorf("the written issue holds %d check states, %d results and %d heads with a CI read; want none of them", checks, ci, unread)
	case !strings.Contains(document, "ci_check="):
		t.Errorf("the written issue's Verification document is %q; want a check carrying ci_check", document)
	}

	after, err := delivery.ListStalePullRequestHeads(ctx, database.Pool, delivery.PullRequestHeadBatch)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) || len(before) == 0 {
		t.Errorf("the reconcile offered %d heads before the write and %d after; want the copy's own unread heads both times, and never the written one", len(before), len(after))
	}
	for _, head := range after {
		if head.Repo == rec.Repo && head.Number == rec.Number {
			t.Errorf("the reconcile offers the written head %s#%d; want it skipped, since a read stamped it under this build's rule", head.Repo, head.Number)
		}
	}
}

// A second run writes a second issue, with its own number, head and merge commit, so each run of
// the harness leaves out an issue it wrote for that run.
func TestEachRunWritesItsOwnLeftOutIssue(t *testing.T) {
	t.Parallel()
	database, seeded := historyWrittenCopy(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	first, err := writeHistoryIssue(ctx, tx, seeded)
	if err != nil {
		t.Fatalf("the first run: %v", err)
	}
	second, err := writeHistoryIssue(ctx, tx, seeded)
	if err != nil {
		t.Fatalf("the second run: %v", err)
	}
	if first.Key == second.Key || first.Number == second.Number || first.SHA == second.SHA || first.MergeCommit == second.MergeCommit {
		t.Errorf("the second run wrote %+v after %+v; want an issue, a pull request, a head and a merge of its own", second, first)
	}
	var issues int
	if err := tx.QueryRow(ctx, `select count(*) from issues where key = any($1::text[])`, []string{first.Key, second.Key}).Scan(&issues); err != nil {
		t.Fatal(err)
	}
	if issues != 2 {
		t.Errorf("the copy holds %d of the two written issues", issues)
	}
}

// Where the copy already names the head the writer would use, it writes nothing, says so in the
// record and ends with an error, so a run that cannot write the issue fails its line by name.
func TestTheWriterWritesNothingWhereTheCopyAlreadyNamesItsHead(t *testing.T) {
	t.Parallel()
	database, seeded := historyWrittenCopy(t)
	ctx := context.Background()
	taken := historyPlanSHA(historyWrittenRepo, "written head of WRI-4")
	if _, err := database.Pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, state) values ($1, $2, $3, 'open')`,
		historyWrittenRepo, 900, taken); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rec, err := writeHistoryIssue(ctx, tx, seeded)
	if err == nil || !strings.Contains(err.Error(), taken) {
		t.Fatalf("the writer answered %+v, %v; want a refusal naming the head %s the copy already holds", rec, err, taken)
	}
	var issues int
	if err := tx.QueryRow(ctx, `select count(*) from issues where key = 'WRI-4'`).Scan(&issues); err != nil {
		t.Fatal(err)
	}
	if issues != 0 {
		t.Errorf("the refused run wrote %d issues; want none", issues)
	}
}
