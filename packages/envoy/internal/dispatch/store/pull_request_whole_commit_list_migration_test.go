package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// pullRequestWholeCommitListVersion is the migration that marks the pull_request_heads,
// delivery_pull_requests and commit_pull_reads rows a whole read of a pull request's commits
// wrote, stores the commit keys of the history that proved a head row, and takes an at-risk
// attribution no whole read wrote out of trust.
const pullRequestWholeCommitListVersion = 20261220230601

// TestThePullRequestWholeCommitListMigration: a complete head row of an at-risk source that is
// open or merged reads incomplete after the migration, keeping its issue, its source and its rule,
// and owes its issue's check states; a row of a safe source stays complete and, judged by rule 14,
// reads rule 15; a closed row stays as it was. After it, the release before's writes, which name
// no marker, leave an at-risk attribution untrusted, and this build's writes, which write the
// marker, keep it. The delivery row's and the commit-pulls row's markers go with a write of the
// release before. The stored commit keys never outlive the head and base they were read at, and
// the check constraint refuses a set the writers cannot mean.
func TestThePullRequestWholeCommitListMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, pullRequestWholeCommitListVersion-1)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("store rows before the migration", `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('ACME-2', 'ACME', 2, 'Two', '{"kind":"user","id":"alice"}', 'V'),
			('ACME-3', 'ACME', 3, 'Three', '{"kind":"user","id":"alice"}', 'W');
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			event_at, checked_at, attribution_rule, attribution_complete)
		values
			('acme/widgets', 1, 'h1', 'main', 'open', 'ACME-1', 'title_body', now(), now(), 14, true),
			('acme/widgets', 2, 'h2', 'main', 'merged', 'ACME-1', 'commit_message', now(), now(), 14, true),
			('acme/widgets', 3, 'h3', 'main', 'open', null, 'none', now(), now(), 14, true),
			('acme/widgets', 4, 'h4', 'main', 'open', 'ACME-3', 'branch', now(), now(), 14, true),
			('acme/widgets', 5, 'h5', 'main', 'merged', 'ACME-3', 'external_link', now(), now(), 14, true),
			('acme/widgets', 6, 'h6', 'main', 'open', 'ACME-3', 'github_issue_link', now(), now(), 12, true),
			('acme/widgets', 7, 'h7', 'main', 'closed', 'ACME-3', 'title_body', now(), now(), 14, true),
			('acme/widgets', 8, 'h8', 'main', 'open', 'ACME-2', 'a_source_no_build_names', now(), now(), 14, true),
			('acme/widgets', 9, 'h9', 'main', 'merged', 'ACME-2', 'title_body', now(), null, 14, false);
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo)
		values ('acme/widgets', 2, 'two', 'https://github.com/acme/widgets/pull/2', 'octocat', now(),
			'{}', '{}', '{}', '{ACME-1}', '{}', '{}', 'acme/widgets');
		delete from check_states_owed;
	`)
	if err := store.migrate(ctx, migrationsThrough(t, pullRequestWholeCommitListVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", pullRequestWholeCommitListVersion, err)
	}

	type head struct {
		complete, marked bool
		rule             int
		issue, source    string
	}
	read := func(number int) head {
		t.Helper()
		var got head
		if err := store.Pool.QueryRow(ctx, `
			select attribution_complete, attribution_whole_read_at is not null, attribution_rule,
				coalesce(issue_key, ''), attribution_source
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&got.complete, &got.marked, &got.rule, &got.issue, &got.source); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		return got
	}
	for _, kase := range []struct {
		number int
		why    string
		want   head
	}{
		{1, "an open row a title or body credited", head{rule: 14, issue: "ACME-1", source: "title_body"}},
		{2, "a merged row a commit credited", head{rule: 14, issue: "ACME-1", source: "commit_message"}},
		{3, "an open row that credits nobody", head{rule: 14, source: "none"}},
		{4, "an open row its branch credited", head{complete: true, rule: 15, issue: "ACME-3", source: "branch"}},
		{5, "a merged row a link credited", head{complete: true, rule: 15, issue: "ACME-3", source: "external_link"}},
		{6, "an open row a cited issue credited under rule 12", head{complete: true, rule: 12, issue: "ACME-3", source: "github_issue_link"}},
		{7, "a closed row", head{complete: true, rule: 14, issue: "ACME-3", source: "title_body"}},
		{8, "an open row of a source no build names", head{rule: 14, issue: "ACME-2", source: "a_source_no_build_names"}},
		{9, "a merged row already incomplete", head{rule: 14, issue: "ACME-2", source: "title_body"}},
	} {
		if got := read(kase.number); got != kase.want {
			t.Errorf("#%d, %s, after the migration = %+v, want %+v", kase.number, kase.why, got, kase.want)
		}
	}
	owed := func() []string {
		t.Helper()
		rows, err := store.Pool.Query(ctx, `select distinct issue_key from check_states_owed order by issue_key`)
		if err != nil {
			t.Fatalf("read the owed check states: %v", err)
		}
		defer rows.Close()
		var issues []string
		for rows.Next() {
			var issue string
			if err := rows.Scan(&issue); err != nil {
				t.Fatalf("read the owed check states: %v", err)
			}
			issues = append(issues, issue)
		}
		return issues
	}
	if got := owed(); !slices.Equal(got, []string{"ACME-1", "ACME-2"}) {
		t.Errorf("the check states owed after the migration = %v, want the issues the flip took trust from, [ACME-1 ACME-2]", got)
	}

	// The release before's upsert names no marker and no key column.
	const releaseBeforeUpsert = `
		insert into pull_request_heads as stored (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at,
			head_before_sha, attribution_complete)
		values ('acme/widgets', $1, $2, '', $3, 'open', $4, $5, '', '', now(), now(), 14, '', null, null, true)
		on conflict (repo, number) do update set
			(head_sha, base_ref, state, issue_key, event_at, checked_at, attribution_rule, attribution_complete) =
			(excluded.head_sha, excluded.base_ref, excluded.state, excluded.issue_key, excluded.event_at,
				excluded.checked_at, excluded.attribution_rule, excluded.attribution_complete),
			attribution_source = excluded.attribution_source, title = excluded.title`
	// This build's form writes a fresh marker beside a complete attribution, and the keys of the
	// history it read with the head they were read at.
	const thisBuildsUpsert = `
		insert into pull_request_heads as stored (repo, number, head_sha, base_ref, state, issue_key,
			attribution_source, event_at, checked_at, attribution_rule, attribution_complete,
			attribution_whole_read_at, attribution_commit_trailer_keys, attribution_commit_keys,
			attribution_commit_keys_head, attribution_history_decided)
		values ('acme/widgets', $1, $2, $3, 'open', $4, $5, now(), now(), 15, true, clock_timestamp(), $6, $7, $8, $9)
		on conflict (repo, number) do update set
			(head_sha, base_ref, issue_key, attribution_source, checked_at, attribution_rule, attribution_complete,
				attribution_whole_read_at, attribution_commit_trailer_keys, attribution_commit_keys,
				attribution_commit_keys_head, attribution_history_decided) =
			(excluded.head_sha, excluded.base_ref, excluded.issue_key, excluded.attribution_source,
				excluded.checked_at, excluded.attribution_rule, true,
				greatest(clock_timestamp(), stored.attribution_whole_read_at + interval '1 microsecond'),
				excluded.attribution_commit_trailer_keys, excluded.attribution_commit_keys,
				excluded.attribution_commit_keys_head, excluded.attribution_history_decided)`

	exec("the release before writes a complete row of an at-risk source", releaseBeforeUpsert, 20, "h20", "main", "ACME-1", "title_body")
	if got := read(20); got != (head{rule: 14, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#20, the release before's complete write of a title credit, = %+v, want incomplete at rule 14, which this build's rule arm offers", got)
	}
	exec("the release before writes a complete row of a safe source", releaseBeforeUpsert, 21, "h21", "main", "ACME-1", "branch")
	if got := read(21); got != (head{complete: true, rule: 14, issue: "ACME-1", source: "branch"}) {
		t.Errorf("#21, the release before's complete write of a branch credit, = %+v, want it complete: no history could change it", got)
	}
	exec("this build writes a complete row of an at-risk source", thisBuildsUpsert, 22, "h22", "main", "ACME-1", "title_body", nil, nil, nil, false)
	if got := read(22); got != (head{complete: true, marked: true, rule: 15, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#22, this build's complete write of a title credit, = %+v, want it complete with its marker", got)
	}
	exec("the release before writes the same facts", releaseBeforeUpsert, 22, "h22", "main", "ACME-1", "title_body")
	if got := read(22); !got.complete || !got.marked {
		t.Errorf("#22 after the release before wrote the facts it holds = %+v, want it complete with its marker: no attribution fact changed", got)
	}
	exec("the release before's walk moves the pull request", `
		update pull_request_heads set issue_key = 'ACME-2', attribution_source = 'title_body' where repo = 'acme/widgets' and number = 22`)
	if got := read(22); got != (head{rule: 14, issue: "ACME-2", source: "title_body"}) {
		t.Errorf("#22 after the release before's walk moved it = %+v, want incomplete with no marker at rule 14, offered again", got)
	}
	exec("the release before stamps an unproven row", `
		update pull_request_heads set checked_at = now(), attribution_rule = 14 where repo = 'acme/widgets' and number = 1`)
	if got := read(1); got != (head{rule: 14, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#1 after the release before's stamp = %+v, want it incomplete at rule 14, offered once more", got)
	}

	// The delivery row's marker: this build writes it with the inputs; a write of other inputs
	// that names none takes it away; the same inputs keep it; and a write of the marker alone logs
	// no change.
	deliveryMarked := func() bool {
		t.Helper()
		var marked bool
		if err := store.Pool.QueryRow(ctx, `
			select attribution_whole_read_at is not null from delivery_pull_requests where repo = 'acme/widgets' and number = 2
		`).Scan(&marked); err != nil {
			t.Fatalf("read the delivery row: %v", err)
		}
		return marked
	}
	changes := func() int {
		t.Helper()
		var count int
		if err := store.Pool.QueryRow(ctx, `select count(*) from delivery_changes`).Scan(&count); err != nil {
			t.Fatalf("count the change log: %v", err)
		}
		return count
	}
	if deliveryMarked() {
		t.Error("the delivery row stored before the migration holds a marker, want none: no whole read stored its inputs")
	}
	logged := changes()
	exec("this build marks the delivery row", `
		update delivery_pull_requests set attribution_whole_read_at = clock_timestamp() where repo = 'acme/widgets' and number = 2`)
	if !deliveryMarked() {
		t.Error("the delivery row after this build wrote its marker holds none")
	}
	if got := changes(); got != logged {
		t.Errorf("a write of the marker alone logged %d changes, want none", got-logged)
	}
	exec("the release before stores the same inputs", `
		update delivery_pull_requests set attribution_commit_keys = '{ACME-1}', attribution_inputs_stale = false
		where repo = 'acme/widgets' and number = 2`)
	if !deliveryMarked() {
		t.Error("the delivery row after the release before stored the inputs it holds lost its marker, want it kept")
	}
	exec("the release before stores other inputs", `
		update delivery_pull_requests set attribution_commit_keys = '{ACME-2}', attribution_inputs_stale = false
		where repo = 'acme/widgets' and number = 2`)
	if deliveryMarked() {
		t.Error("the delivery row after the release before stored other inputs holds its marker, want it cleared: unread, read again whole")
	}
	var definition string
	if err := store.Pool.QueryRow(ctx, `select pg_get_indexdef('delivery_pull_requests_attribution_unread'::regclass)`).Scan(&definition); err != nil {
		t.Fatalf("read the definition of delivery_pull_requests_attribution_unread: %v", err)
	}
	if !strings.Contains(definition, "attribution_whole_read_at IS NULL") {
		t.Errorf("delivery_pull_requests_attribution_unread = %s, want its predicate to take a row with no marker", definition)
	}

	// commit_pull_reads: this build's answer carries its marker; the release before's upsert of the
	// same pair takes it away.
	exec("this build records an answer", `
		insert into commit_pull_reads (repo, sha, not_before, answered, answered_whole_at)
		values ('acme/widgets', 'c1', now() + interval '1 hour', true, clock_timestamp())`)
	exec("the release before records the same pair", `
		insert into commit_pull_reads (repo, sha, not_before, answered) values ('acme/widgets', 'c1', now() + interval '1 hour', true)
		on conflict (repo, sha) do update set not_before = greatest(commit_pull_reads.not_before, excluded.not_before), answered = true`)
	var settled bool
	if err := store.Pool.QueryRow(ctx, `
		select answered_whole_at is not null from commit_pull_reads where repo = 'acme/widgets' and sha = 'c1'
	`).Scan(&settled); err != nil {
		t.Fatalf("read the commit pulls row: %v", err)
	}
	if settled {
		t.Error("the commit pulls row after the release before's upsert holds its marker, want it cleared: a settle of cut lists holds no read off GitHub")
	}

	// The keys of the history that proved a row.
	type keys struct {
		trailers, mentions []string
		head               *string
		decided            *bool
	}
	readKeys := func(number int) keys {
		t.Helper()
		var got keys
		if err := store.Pool.QueryRow(ctx, `
			select attribution_commit_trailer_keys, attribution_commit_keys, attribution_commit_keys_head, attribution_history_decided
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&got.trailers, &got.mentions, &got.head, &got.decided); err != nil {
			t.Fatalf("read the keys of #%d: %v", number, err)
		}
		return got
	}
	cleared := func(got keys) bool {
		return got.trailers == nil && got.mentions == nil && got.head == nil && got.decided == nil
	}
	held := func(got keys, head string) bool {
		return got.trailers != nil && got.mentions != nil && got.head != nil && *got.head == head && got.decided != nil && *got.decided
	}
	prove := func(head, base string, trailers, mentions []string) {
		t.Helper()
		exec("this build proves #30", thisBuildsUpsert, 30, head, base, "ACME-1", "commit_message", trailers, mentions, head, true)
	}
	prove("k1", "main", []string{"ACME-1"}, []string{"ACME-1"})
	if got := readKeys(30); !held(got, "k1") {
		t.Fatalf("#30 after this build's proving write = %+v, want its keys read at k1", got)
	}
	exec("the release before moves the base at the same head", `
		update pull_request_heads set base_ref = 'release' where repo = 'acme/widgets' and number = 30`)
	if got := readKeys(30); !cleared(got) {
		t.Errorf("#30 after the release before moved its base = %+v, want all four key columns cleared", got)
	}
	if got := read(30); got.marked || got.complete {
		t.Errorf("#30 after the release before moved its base = %+v, want it unproven", got)
	}
	prove("k1", "release", []string{"ACME-1"}, []string{"ACME-1"})
	exec("the release before moves the head", `
		update pull_request_heads set head_sha = 'k2' where repo = 'acme/widgets' and number = 30`)
	if got := readKeys(30); !cleared(got) {
		t.Errorf("#30 after the release before moved its head = %+v, want all four key columns cleared", got)
	}
	prove("k3", "release", []string{"ACME-1"}, []string{"ACME-1"})
	prove("k4", "release", []string{"ACME-2"}, []string{})
	if got := readKeys(30); !held(got, "k4") || !slices.Equal(got.trailers, []string{"ACME-2"}) {
		t.Errorf("#30 after this build's write of new keys at a new head = %+v, want the new keys at k4", got)
	}
	prove("k5", "release", []string{}, []string{})
	prove("k6", "release", []string{}, []string{})
	if got := readKeys(30); !held(got, "k6") || len(got.trailers) != 0 || len(got.mentions) != 0 {
		t.Errorf("#30 after this build's write of empty keys over empty keys at a new head = %+v, want empty keys at k6", got)
	}
	exec("the release before writes at the same head and base", `
		update pull_request_heads set title = 'retitled', checked_at = now() where repo = 'acme/widgets' and number = 30`)
	if got := readKeys(30); !held(got, "k6") {
		t.Errorf("#30 after a write at its head and base = %+v, want its keys kept", got)
	}

	refused := func(why, statement string) {
		t.Helper()
		_, err := store.Pool.Exec(ctx, statement)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "pull_request_heads_commit_keys_check" {
			t.Errorf("%s: %v, want the check pull_request_heads_commit_keys_check to refuse it", why, err)
		}
	}
	refused("half of the key columns null", `
		update pull_request_heads set attribution_commit_keys = null where repo = 'acme/widgets' and number = 30`)
	refused("keys read at another head", `
		update pull_request_heads set attribution_commit_keys_head = 'k5' where repo = 'acme/widgets' and number = 30`)
	refused("a history decided credit with no keys", `
		update pull_request_heads set attribution_history_decided = true where repo = 'acme/widgets' and number = 1`)
}
