package delivery

import (
	"strings"
	"testing"
)

func TestTaskBindingProvesCreditWithoutAWholeHistoryRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openBeforeTheWholeCommitList(t, ctx)
	pool := database.Pool
	const repo = "acme/widgets"
	issue := "BIND-1"
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ('BIND', 'Binding', 'alice', 'acme/widgets');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('BIND-1', 'BIND', 1, 'Bound work', '{"kind":"user","id":"alice"}', 'U1');
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			checked_at, attribution_rule, attribution_complete, pull_repository_id, pull_request_id)
		values
			('acme/widgets', 41, repeat('a', 40), 'topic', 'main', 'open', 'BIND-1', 'task_binding', now(), 20, true, 31, 941),
			('acme/widgets', 42, repeat('b', 40), 'topic', 'main', 'open', 'BIND-1', 'commit_message', now(), 20, true, 31, 942),
			('acme/widgets', 43, repeat('c', 40), 'topic', 'main', 'open', null, 'none', now(), 20, false, 31, 943),
			('acme/widgets', 44, repeat('d', 40), 'topic', 'main', 'merged', 'BIND-1', 'branch', now(), 18, true, null, null),
			('acme/widgets', 45, repeat('e', 40), 'topic', 'main', 'merged', 'BIND-1', 'branch', now(), 18, true, 31, 945);
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
		values ('acme/widgets', 41, 'BIND-1', 'build');
	`); err != nil {
		t.Fatalf("seed the existing task binding and control heads: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the whole-history migrations: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests
		(repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
		values ($1, 43, $2, 'verify', 31, 943)`, repo, issue); err != nil {
		t.Fatalf("bind the identified pull request: %v", err)
	}
	if err := RecordTaskPullAttribution(ctx, tx, nil, repo, 43, issue); err != nil {
		t.Fatalf("record the task binding after migration: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatalf("read the stored head credits: %v", err)
	}
	if len(heads) != 5 {
		t.Fatalf("read %d heads, want the two task bindings and three control heads", len(heads))
	}
	rules := map[int]int{41: AttributionRuleVersion, 42: 20, 43: 20, 44: 18, 45: AttributionRuleVersion}
	for _, head := range heads {
		wantRule, found := rules[head.Number]
		if !found {
			t.Fatalf("read unexpected pull #%d", head.Number)
		}
		wantCredit := head.Number != 42
		var complete, wholeHistory bool
		if err := pool.QueryRow(ctx, `select attribution_complete, attribution_whole_read_at is not null
			from pull_request_heads where repo = $1 and number = $2`, repo, head.Number).Scan(&complete, &wholeHistory); err != nil {
			t.Fatal(err)
		}
		if head.Proven != wantCredit || complete != wantCredit || wholeHistory || head.AttributionRule != wantRule {
			t.Errorf("pull #%d proven=%t complete=%t whole-history=%t rule=%d, want %t, %t, false, %d",
				head.Number, head.Proven, complete, wholeHistory, head.AttributionRule, wantCredit, wantCredit, wantRule)
		}
	}

	// A later head write can keep the binding without supplying any history keys.
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: repo, Number: 43, HeadSHA: strings.Repeat("c", 40), HeadRef: "renamed-topic", BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: "task_binding", AttributionComplete: true, PullRepositoryID: 31, PullRequestID: 943,
	}); err != nil {
		t.Fatalf("write the bound pull request head: %v", err)
	}
	var ref string
	var complete, wholeHistory bool
	if err := pool.QueryRow(ctx, `select head_ref, attribution_complete, attribution_whole_read_at is not null
		from pull_request_heads where repo = $1 and number = 43`, repo).Scan(&ref, &complete, &wholeHistory); err != nil {
		t.Fatal(err)
	}
	if ref != "renamed-topic" || !complete || wholeHistory {
		t.Errorf("rewritten binding has head ref %q, complete=%t whole-history=%t, want renamed-topic, true, false", ref, complete, wholeHistory)
	}
}
