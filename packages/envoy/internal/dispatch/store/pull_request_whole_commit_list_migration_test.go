package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commitPullReadsWholeAnswerVersion    = 20261224055601
	pullRequestHeadsWholeReadVersion     = 20261224055602
	deliveryPullRequestsWholeReadVersion = 20261224055603
)

// TestTheWholeCommitListMigrationsLockOneTableEach: the statements of each of the three
// migrations, and of each of their down files, name one table alone above ACCESS SHARE
// (pgmigrate.TouchedTables, which reads statement text; a down file's delete of its own version
// row aside), so neither the runner nor an operator's rollback holds two of the three. The test
// sees no lock a trigger takes: 20261224055602's one-time update fires one that takes ACCESS SHARE
// and ROW EXCLUSIVE on other tables, modes no writer conflicts with. The release before's writers
// take the three in orders that would close a cycle with a file that held two: a head write holds
// the pull request's advisory lock and then reads commit_pull_reads, the walk of the stored pull
// requests and the window's park read pull_request_heads and then wait for that advisory lock, and
// the walk's judgement reads delivery_pull_requests before pull_request_heads. delivery's
// TestTheWholeCommitListMigrationsRunBesideAHeadWriteTheWalkAndThePark and
// TestTheWholeCommitListMigrationsRunBesideTheWalk run them beside those writers.
func TestTheWholeCommitListMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	tables := map[int]string{
		commitPullReadsWholeAnswerVersion:    "commit_pull_reads",
		pullRequestHeadsWholeReadVersion:     "pull_request_heads",
		deliveryPullRequestsWholeReadVersion: "delivery_pull_requests",
	}
	for _, migration := range shippedMigrations(t) {
		table, named := tables[migration.Version]
		if !named {
			continue
		}
		delete(tables, migration.Version)
		if got := pgmigrate.TouchedTables(migration.SQL); !slices.Equal(got, []string{table}) {
			t.Errorf("%s locks %v, want %s alone", migration.Name, got, table)
		}
		down := slices.DeleteFunc(pgmigrate.TouchedTables(migration.Down), func(name string) bool { return name == "schema_migrations" })
		if !slices.Equal(down, []string{table}) {
			t.Errorf("the down file of %s, %q, locks %v beside schema_migrations, want %s alone", migration.Name, migration.DownName, down, table)
		}
	}
	for version, table := range tables {
		t.Errorf("the set holds no migration %d, the one that changes %s", version, table)
	}
}

// TestThePullRequestWholeCommitListMigration: a complete head row of an at-risk source that is
// open or merged reads incomplete after the three migrations, keeping its issue, its source and
// its rule, and owes its issue's check states; a complete row of a safe source stays complete and,
// judged by rule 16 or 18, reads rule 20, and judged by an older rule keeps it; an incomplete row of
// a safe source keeps its rule, so this build's reconcile reads it again; a closed row stays as it
// was. After them, the release before's writes, which name no marker, leave an at-risk attribution
// untrusted, and this build's writes, which write the marker, keep it; the release before's upsert
// takes the marker even where it writes the facts the row holds, since the row holds no body the
// read behind it met, and its stamp keeps the marker; a write that changes the title alone takes
// it. The delivery row's and the commit-pulls row's markers go with a write of the release before.
// The stored commit keys never outlive the head and base they were read at, and the check
// constraint refuses a set the writers cannot mean.
func TestThePullRequestWholeCommitListMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, commitPullReadsWholeAnswerVersion-1)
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
			('acme/widgets', 4, 'h4', 'main', 'open', 'ACME-3', 'branch', now(), now(), 16, true),
			('acme/widgets', 5, 'h5', 'main', 'merged', 'ACME-3', 'external_link', now(), now(), 18, true),
			('acme/widgets', 6, 'h6', 'main', 'open', 'ACME-3', 'github_issue_link', now(), now(), 12, true),
			('acme/widgets', 7, 'h7', 'main', 'closed', 'ACME-3', 'title_body', now(), now(), 14, true),
			('acme/widgets', 8, 'h8', 'main', 'open', 'ACME-2', 'a_source_no_build_names', now(), now(), 14, true),
			('acme/widgets', 9, 'h9', 'main', 'merged', 'ACME-2', 'title_body', now(), null, 14, false),
			('acme/widgets', 10, 'h10', 'main', 'open', 'ACME-3', 'github_issue_link', now(), now(), 16, false);
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo)
		values ('acme/widgets', 2, 'two', 'https://github.com/acme/widgets/pull/2', 'octocat', now(),
			'{}', '{}', '{}', '{ACME-1}', '{}', '{}', 'acme/widgets');
		delete from check_states_owed;
	`)
	if err := store.migrate(ctx, migrationsThrough(t, deliveryPullRequestsWholeReadVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", deliveryPullRequestsWholeReadVersion, err)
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
		{4, "an open row its branch credited", head{complete: true, rule: 20, issue: "ACME-3", source: "branch"}},
		{5, "a merged row a link credited", head{complete: true, rule: 20, issue: "ACME-3", source: "external_link"}},
		{6, "an open row a cited issue credited under rule 12", head{complete: true, rule: 12, issue: "ACME-3", source: "github_issue_link"}},
		{7, "a closed row", head{complete: true, rule: 14, issue: "ACME-3", source: "title_body"}},
		{8, "an open row of a source no build names", head{rule: 14, issue: "ACME-2", source: "a_source_no_build_names"}},
		{9, "a merged row already incomplete", head{rule: 14, issue: "ACME-2", source: "title_body"}},
		{10, "an open row a cited issue credited under rule 16, incomplete", head{rule: 16, issue: "ACME-3", source: "github_issue_link"}},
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

	const releaseBeforeUpsert = `
		insert into pull_request_heads as stored (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at,
			head_before_sha, attribution_complete, facts_at)
		values ('acme/widgets', $1, $2, '', $3, 'open', $4, $5, '', '', now(), now(), 18, '', null, null, true, now())
		on conflict (repo, number) do update set
			(head_sha, base_ref, state, issue_key, event_at, checked_at, attribution_rule, attribution_complete) =
			(excluded.head_sha, excluded.base_ref, excluded.state, excluded.issue_key, excluded.event_at,
				excluded.checked_at, excluded.attribution_rule, excluded.attribution_complete),
			facts_at = excluded.checked_at, attribution_source = excluded.attribution_source, title = excluded.title`
	const thisBuildsUpsert = `
		insert into pull_request_heads as stored (repo, number, head_sha, base_ref, state, issue_key,
			attribution_source, event_at, checked_at, attribution_rule, attribution_complete,
			attribution_whole_read_at, attribution_commit_trailer_keys, attribution_commit_keys,
			attribution_commit_keys_head, attribution_history_decided)
		values ('acme/widgets', $1, $2, $3, 'open', $4, $5, now(), now(), 20, true, clock_timestamp(), $6, $7, $8, $9)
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
	if got := read(20); got != (head{rule: 18, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#20, the release before's complete write of a title credit, = %+v, want incomplete at rule 18, which this build's rule arm offers and the release before's does not", got)
	}
	exec("the release before writes a complete row of a safe source", releaseBeforeUpsert, 21, "h21", "main", "ACME-1", "branch")
	if got := read(21); got != (head{complete: true, rule: 18, issue: "ACME-1", source: "branch"}) {
		t.Errorf("#21, the release before's complete write of a branch credit, = %+v, want it complete: no history could change it", got)
	}
	exec("this build writes a complete row of an at-risk source", thisBuildsUpsert, 22, "h22", "main", "ACME-1", "title_body", nil, nil, nil, false)
	if got := read(22); got != (head{complete: true, marked: true, rule: 20, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#22, this build's complete write of a title credit, = %+v, want it complete with its marker", got)
	}
	exec("the release before stamps #22 read", `
		update pull_request_heads set checked_at = now(), attribution_rule = 18 where repo = 'acme/widgets' and number = 22`)
	if got := read(22); got != (head{complete: true, marked: true, rule: 18, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#22 after the release before's stamp = %+v, want it complete with its marker: a stamp changes no attribution input", got)
	}
	exec("the release before's walk moves the pull request", `
		update pull_request_heads set issue_key = 'ACME-2', attribution_source = 'title_body' where repo = 'acme/widgets' and number = 22`)
	if got := read(22); got != (head{rule: 18, issue: "ACME-2", source: "title_body"}) {
		t.Errorf("#22 after the release before's walk moved it = %+v, want incomplete with no marker at rule 18, offered again", got)
	}
	exec("the release before stamps an unproven row", `
		update pull_request_heads set checked_at = now(), attribution_rule = 18 where repo = 'acme/widgets' and number = 1`)
	if got := read(1); got != (head{rule: 18, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#1 after the release before's stamp = %+v, want it incomplete at rule 18, offered once more", got)
	}
	exec("this build writes #23 complete", thisBuildsUpsert, 23, "h23", "main", "ACME-1", "title_body", nil, nil, nil, false)
	exec("the release before writes the facts #23 holds", releaseBeforeUpsert, 23, "h23", "main", "ACME-1", "title_body")
	if got := read(23); got != (head{rule: 18, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#23 after the release before wrote the facts it holds = %+v, want incomplete with no marker at rule 18: "+
			"the row holds no body the read behind that write met", got)
	}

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
	exec("the release before retitles #30 at the same head and base", `
		update pull_request_heads set title = 'retitled', checked_at = now() where repo = 'acme/widgets' and number = 30`)
	if got := readKeys(30); !held(got, "k6") {
		t.Errorf("#30 after a write at its head and base = %+v, want its keys kept", got)
	}
	if got := read(30); got != (head{rule: 18, issue: "ACME-1", source: "commit_message"}) {
		t.Errorf("#30 after the release before retitled it = %+v, want incomplete with no marker at rule 18, offered again", got)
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

// TestThePullRequestWholeCommitListMigrationAppliesBesideAHeadWrite: a head write of the release
// before that holds commit_pull_reads when 20261224055601 starts finishes beside the three
// migrations. That write reads the commit's commit_pull_reads rows and deletes them
// (endCommitPullReads), then reads pull_request_heads (storedHeadSpelling), each of those
// statements as that release sends it, and writes the head row through a reduced lock witness of
// its upsert: an insert of the row at that release's rule, 18, which takes the lock the upsert
// takes. The runner waits for commit_pull_reads holding no lock on pull_request_heads or
// delivery_pull_requests that a read or a write waits for, since 20261224055601 changes
// commit_pull_reads alone in a transaction of its own, so the write's read of pull_request_heads
// waits for nothing, the write commits, and the runner applies the three over the row it stored,
// which keeps rule 18.
//
// Negative control: the three as one migration that changes commit_pull_reads last. The migration
// then waits for commit_pull_reads while it holds ACCESS EXCLUSIVE on pull_request_heads and
// delivery_pull_requests, which the read of its locks names, and the write's read of
// pull_request_heads closes a cycle: Postgres ends one side with 40P01 after deadlock_timeout,
// 1 s, short of the runner's 5 s lock_timeout, and the runner does not try a deadlock again.
func TestThePullRequestWholeCommitListMigrationAppliesBesideAHeadWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, commitPullReadsWholeAnswerVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into commit_pull_reads (repo, sha, not_before, answered) values ('acme/widgets', 'h1', now() + interval '1 hour', true)
	`); err != nil {
		t.Fatalf("record a hold of the commit the head write is at: %v", err)
	}
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the head write: %v", err)
	}
	defer writer.Rollback(ctx)
	var held bool
	if err := writer.QueryRow(ctx, `
		select exists (select 1 from commit_pull_reads where sha = $2 and lower(repo) = lower($1))
	`, "acme/widgets", "h1").Scan(&held); err != nil || !held {
		t.Fatalf("the head write's read of the holds of h1 = %t, %v; want the hold recorded above", held, err)
	}
	if _, err := writer.Exec(ctx, `delete from commit_pull_reads where sha = $2 and lower(repo) = lower($1)`, "acme/widgets", "h1"); err != nil {
		t.Fatalf("the head write's delete of the holds of h1: %v", err)
	}

	through := migrationsThrough(t, deliveryPullRequestsWholeReadVersion)
	migrated := make(chan error, 1)
	go func() { migrated <- store.migrate(ctx, through) }()
	waitForQueuedLock(t, store, "commit_pull_reads", "AccessExclusiveLock")
	var holds []string
	if err := store.Pool.QueryRow(ctx, `
		select coalesce(array_agg(distinct held.relation::regclass::text order by held.relation::regclass::text), '{}')
		from pg_locks waiting join pg_locks held on held.pid = waiting.pid
		where waiting.relation = 'commit_pull_reads'::regclass and not waiting.granted and held.granted
			and waiting.database = (select oid from pg_database where datname = current_database())
			and held.relation in ('pull_request_heads'::regclass, 'delivery_pull_requests'::regclass)
			and held.mode in ('ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock')
	`).Scan(&holds); err != nil {
		t.Fatalf("read pg_locks: %v", err)
	}
	if len(holds) != 0 {
		t.Errorf("the migration waits for commit_pull_reads while it holds %v, which a head write takes after commit_pull_reads", holds)
	}

	var spelling string
	if err := writer.QueryRow(ctx, `
		select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1
	`, "acme/widgets", 1).Scan(&spelling); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("the head write's read of pull_request_heads while the migration waits: %v", err)
	}
	if _, err := writer.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, attribution_source, event_at, checked_at, attribution_rule, attribution_complete)
		values ('acme/widgets', 1, 'h1', 'main', 'open', 'none', now(), now(), 18, false)
	`); err != nil {
		t.Fatalf("the head write's write of pull_request_heads while the migration waits: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the head write while the migration waits: %v", err)
	}
	if err := testwait.Receive(t, "the runner to return once the head write committed", migrated); err != nil {
		t.Fatalf("the runner beside a head write that held commit_pull_reads: %v, want the three migrations applied", err)
	}
	var left int
	var applied, stored bool
	var rule int
	if err := store.Pool.QueryRow(ctx, `
		select (select count(*) from commit_pull_reads where sha = 'h1'),
			(select count(*) from schema_migrations where version = any($1)) = 3,
			exists (select from pull_request_heads where number = 1 and head_sha = 'h1'),
			coalesce((select attribution_rule from pull_request_heads where number = 1), 0)
	`, []int{commitPullReadsWholeAnswerVersion, pullRequestHeadsWholeReadVersion, deliveryPullRequestsWholeReadVersion}).Scan(&left, &applied, &stored, &rule); err != nil {
		t.Fatalf("read what the write and the migration left: %v", err)
	}
	if left != 0 || !applied || !stored || rule != 18 {
		t.Errorf("after the head write and the migration, %d holds of h1 are left, the three applied is %t, #1 at h1 is stored %t at rule %d; "+
			"want none left, the three applied and the row the write stored at the release before's rule, 18", left, applied, stored, rule)
	}
}
