package store

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	pullRequestHeadsWholeReadVersion      = 20261230052446
	deliveryPullRequestsWholeReadVersion  = 20261230052447
	pullRequestHeadsReadFailedVersion     = 20261230052449
	pullRequestHeadsWholeReadFactsVersion = 20261230052450
)

// TestTheWholeCommitListMigrationsLockOneTableEach: the statements of each whole-commit-list
// migration, and of each of their down files, name one table alone above ACCESS SHARE
// (pgmigrate.TouchedTables, which reads statement text; a down file's delete of its own version
// row aside), so neither the runner nor an operator's rollback holds two of the tables they change.
// The test sees no lock that a trigger takes during 20261230052446's one-time update. The release
// before's writers can close a cycle with a file that held two:
// the walk's judgement reads delivery_pull_requests before pull_request_heads, and the walk of the
// stored pull requests and the window's park read pull_request_heads and then wait for the pull
// request's advisory lock, which a head write holds while it reads pull_request_heads. delivery's
// TestTheWholeCommitListMigrationsRunBesideAHeadWriteTheWalkAndThePark and
// TestTheWholeCommitListMigrationsRunBesideTheWalk run them beside those writers.
func TestTheWholeCommitListMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	tables := map[int]string{
		pullRequestHeadsWholeReadVersion:      "pull_request_heads",
		deliveryPullRequestsWholeReadVersion:  "delivery_pull_requests",
		pullRequestIncompleteStampVersion:     "pull_request_heads",
		pullRequestHeadsReadFailedVersion:     "pull_request_heads",
		pullRequestHeadsWholeReadFactsVersion: "pull_request_heads",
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
// open or merged reads incomplete after the whole-read migrations, keeping its issue, its source
// and its rule, and owes its issue's check states; a complete row of a safe source stays complete
// and moves to rule 21 if it has both GitHub IDs and rule 16, 18 or 20. An incomplete row of a
// safe source keeps its rule and remains due. A closed row stays as it was. The release before's
// writes can leave at-risk attribution untrusted. The release before's upsert takes the marker even where
// it writes the facts the row holds, since the row holds no body the read behind it met, and its
// stamp keeps the marker; a write that changes the title alone takes it. The delivery row's marker
// goes with a write of the release before. The stored commit keys
// never outlive the head and base they were read at, and the check constraint refuses a set the
// writers cannot mean.
func TestThePullRequestWholeCommitListMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, pullRequestHeadsWholeReadVersion-1)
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
		update pull_request_heads set pull_repository_id = 31, pull_request_id = number
			where repo = 'acme/widgets' and number in (4, 5, 10);
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo)
		values ('acme/widgets', 2, 'two', 'https://github.com/acme/widgets/pull/2', 'octocat', now(),
			'{}', '{}', '{}', '{ACME-1}', '{}', '{}', 'acme/widgets');
		delete from check_states_owed;
	`)
	if err := store.migrate(ctx, migrationsThrough(t, pullRequestHeadsWholeReadFactsVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", pullRequestHeadsWholeReadFactsVersion, err)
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
		{4, "an open row its branch credited", head{complete: true, rule: 21, issue: "ACME-3", source: "branch"}},
		{5, "a merged row a link credited", head{complete: true, rule: 21, issue: "ACME-3", source: "external_link"}},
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
		values ('acme/widgets', $1, $2, '', $3, 'open', $4, $5, '', '', now(), now(), 20, '', null, null, true, now())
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
		values ('acme/widgets', $1, $2, $3, 'open', $4, $5, now(), now(), 21, true, clock_timestamp(), $6, $7, $8, $9)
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
	if got := read(20); got != (head{rule: 20, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#20, the release before's complete write of a title credit, = %+v, want incomplete at rule 20, which this build's rule arm offers and the release before's does not", got)
	}
	exec("the release before writes a complete row of a safe source", releaseBeforeUpsert, 21, "h21", "main", "ACME-1", "branch")
	if got := read(21); got != (head{complete: true, rule: 20, issue: "ACME-1", source: "branch"}) {
		t.Errorf("#21, the release before's complete write of a branch credit, = %+v, want it complete: no history could change it", got)
	}
	exec("this build writes a complete row of an at-risk source", thisBuildsUpsert, 22, "h22", "main", "ACME-1", "title_body", nil, nil, nil, false)
	if got := read(22); got != (head{complete: true, marked: true, rule: 21, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#22, this build's complete write of a title credit, = %+v, want it complete with its marker", got)
	}
	exec("the release before stamps #22 read", `
		update pull_request_heads set checked_at = now(), attribution_rule = 20 where repo = 'acme/widgets' and number = 22`)
	if got := read(22); got != (head{complete: true, marked: true, rule: 20, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#22 after the release before's stamp = %+v, want it complete with its marker: a stamp changes no attribution input", got)
	}
	exec("the release before's walk moves the pull request", `
		update pull_request_heads set issue_key = 'ACME-2', attribution_source = 'title_body' where repo = 'acme/widgets' and number = 22`)
	if got := read(22); got != (head{rule: 20, issue: "ACME-2", source: "title_body"}) {
		t.Errorf("#22 after the release before's walk moved it = %+v, want incomplete with no marker at rule 20, offered again", got)
	}
	exec("the release before stamps an unproven row", `
		update pull_request_heads set checked_at = now(), attribution_rule = 20 where repo = 'acme/widgets' and number = 1`)
	if got := read(1); got != (head{rule: 20, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#1 after the release before's stamp = %+v, want it incomplete at rule 20, offered once more", got)
	}
	exec("this build writes #23 complete", thisBuildsUpsert, 23, "h23", "main", "ACME-1", "title_body", nil, nil, nil, false)
	exec("the release before writes the facts #23 holds", releaseBeforeUpsert, 23, "h23", "main", "ACME-1", "title_body")
	if got := read(23); got != (head{rule: 20, issue: "ACME-1", source: "title_body"}) {
		t.Errorf("#23 after the release before wrote the facts it holds = %+v, want incomplete with no marker at rule 20: "+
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
	if got := read(30); got != (head{rule: 20, issue: "ACME-1", source: "commit_message"}) {
		t.Errorf("#30 after the release before retitled it = %+v, want incomplete with no marker at rule 20, offered again", got)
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

// TestTheWholeReadFactsMigrationCapsUnmarkedIncompleteRowsAfterRollback verifies that reapplying
// the migrations caps an unmarked incomplete row left at rule 21 after a lasting rollback.
// It keeps a rule-20 incomplete row and complete whole-read rows at their recorded rules.
func TestTheWholeReadFactsMigrationCapsUnmarkedIncompleteRowsAfterRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const judged = "judged before the whole commit-history read"

	seeded := openMigratedTestStore(t, pullRequestHeadsWholeReadVersion-1)
	exec := func(t *testing.T, what, statement string, args ...any) {
		t.Helper()
		if _, err := seeded.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec(t, "store rows before the migrations", `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('ACME-2', 'ACME', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			title, event_at, checked_at, attribution_rule, attribution_complete)
		values
			('acme/widgets', 1, 'h1', 'main', 'open', 'ACME-1', 'github_issue_link', 'One', now(), now(), 20, false),
			('acme/widgets', 2, 'h2', 'main', 'merged', 'ACME-1', 'title_body', 'Two', now(), now(), 21, true)`)
	if err := seeded.migrate(ctx, migrationsThrough(t, pullRequestIncompleteStampVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", pullRequestIncompleteStampVersion, err)
	}

	type head struct {
		complete  bool
		rule      int
		markedAt  *time.Time
		by, cause *string
		at        *time.Time
	}
	read := func(t *testing.T, number int) head {
		t.Helper()
		var got head
		if err := seeded.Pool.QueryRow(ctx, `
			select attribution_complete, attribution_rule, attribution_whole_read_at,
				attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&got.complete, &got.rule, &got.markedAt, &got.by, &got.cause, &got.at); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		return got
	}
	for number, rule := range map[int]int{1: 20, 2: 21} {
		if got := read(t, number); got.complete || got.markedAt != nil || got.rule != rule {
			t.Fatalf("premise: #%d after %d = complete %v, marked %v, rule %d; want it incomplete with no marker at rule %d",
				number, pullRequestIncompleteStampVersion, got.complete, got.markedAt != nil, got.rule, rule)
		}
	}
	provedAt := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	exec(t, "this build proves #3 and #4", `
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			title, event_at, checked_at, attribution_rule, attribution_complete, attribution_whole_read_at)
		values
			('acme/widgets', 3, 'h3', 'main', 'open', 'ACME-2', 'commit_message', 'Three', now(), now(), 21, true, $1),
			('acme/widgets', 4, 'h4', 'main', 'open', 'ACME-2', 'commit_message', 'Four', now(), now(), 21, true, $1)`, provedAt)

	if err := seeded.Migrate(ctx); err != nil {
		t.Fatalf("migrate the seeded database through the embedded set: %v", err)
	}
	for _, kase := range []struct {
		number int
		why    string
	}{
		{1, "an already incomplete row of a safe source under rule 20"},
		{2, "an at-risk rule-21 row a lasting rollback left complete"},
	} {
		if got := read(t, kase.number); got.complete || got.markedAt != nil || got.rule != 20 {
			t.Errorf("#%d, %s, after the migrations = complete %v, marked %v, rule %d; want it incomplete with no marker at rule 20",
				kase.number, kase.why, got.complete, got.markedAt != nil, got.rule)
		}
	}
	for _, number := range []int{3, 4} {
		if got := read(t, number); !got.complete || got.rule != 21 || got.markedAt == nil || !got.markedAt.Equal(provedAt) || got.cause != nil {
			t.Errorf("#%d, proved, after the migrations = complete %v, rule %d, marked at %v, cause %v; want it as it was: complete at rule 21, marked at %v",
				number, got.complete, got.rule, got.markedAt, got.cause, provedAt)
		}
	}
	for _, kase := range []struct {
		number      int
		name, write string
	}{
		{3, "names its title unchanged", `update pull_request_heads set title = title where repo = 'acme/widgets' and number = $1`},
		{4, "changes its title", `update pull_request_heads set title = 'Four, retitled' where repo = 'acme/widgets' and number = $1`},
	} {
		exec(t, "a write that "+kase.name, kase.write, kase.number)
		if got := read(t, kase.number); got.complete || got.markedAt != nil || got.rule != 20 || got.by != nil ||
			got.cause == nil || *got.cause != judged || got.at == nil {
			t.Errorf("#%d after a write that %s = complete %v, marked %v, rule %d, stamp %v, %v, %v; "+
				"want it incomplete with no marker at rule 20, stamped with no id, %q",
				kase.number, kase.name, got.complete, got.markedAt != nil, got.rule, got.by, got.cause, got.at, judged)
		}
	}

	t.Run("an old-build incomplete update over a proven row caps rule 21 to 20", func(t *testing.T) {
		exec(t, "this build proves #5", `
			insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
				title, event_at, checked_at, attribution_rule, attribution_complete, attribution_whole_read_at)
			values ('acme/widgets', 5, 'h5', 'main', 'open', 'ACME-2', 'commit_message', 'Five', $1, $1, 21, true, $1)`, provedAt)
		exec(t, "an old-build equal-time edited webhook fails history", `
			update pull_request_heads set title = title, attribution_complete = false
			where repo = 'acme/widgets' and number = 5`)
		if got := read(t, 5); got.complete || got.markedAt != nil || got.rule != 20 {
			t.Errorf("#5 after old-build incomplete write = complete %v, marked %v, rule %d; want incomplete, unmarked, rule 20",
				got.complete, got.markedAt != nil, got.rule)
		}
		exec(t, "this build stamps #6 refused for good at rule 21", `
			insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
				title, event_at, checked_at, attribution_rule, attribution_complete,
				attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at)
			values ('acme/widgets', 6, 'h6', 'main', 'open', 'ACME-2', 'commit_message', 'Six', $1, $1, 21, false,
				'read-6', 'Not Found', $1)`, provedAt)
		if got := read(t, 6); got.complete || got.markedAt != nil || got.rule != 21 {
			t.Errorf("#6 permanent refusal stamp = complete %v, marked %v, rule %d; want incomplete, unmarked, rule 21",
				got.complete, got.markedAt != nil, got.rule)
		}
	})
	t.Run("its schema is a fresh database's", func(t *testing.T) {
		fresh := openEmptyTestStore(t)
		if err := fresh.Migrate(ctx); err != nil {
			t.Fatalf("migrate a fresh database: %v", err)
		}
		if diff := dbcompare.SchemaDiff(schemaDump(t, fresh.Pool.Config().ConnString()), schemaDump(t, seeded.Pool.Config().ConnString())); diff != "" {
			t.Errorf("the seeded database's schema differs from a fresh database's; the fresh one's (-) against the seeded one's (+):\n%s", diff)
		}
	})
}

func wholeReadMainMigrations(t *testing.T, embedded []pgmigrate.Migration) ([]pgmigrate.Migration, string) {
	t.Helper()
	const mainCeiling = 20261229230807
	if revision := os.Getenv("DISPATCH_MIGRATION_BASE"); revision != "" {
		root := testbaseline.Git(t, testcheckout.Dir(t), "rev-parse", "--show-toplevel")
		commit := testbaseline.Git(t, root, "rev-parse", "--verify", revision+"^{commit}")
		cmd := exec.CommandContext(t.Context(), "git", "-C", root, "archive", "--format=tar", "--prefix=migrations/",
			commit+":packages/envoy/internal/dispatch/store/migrations")
		archive, err := cmd.Output()
		if err != nil {
			t.Fatalf("archive migrations from %s: %v", commit, err)
		}
		files := fstest.MapFS{}
		reader := tar.NewReader(bytes.NewReader(archive))
		for {
			entry, err := reader.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("read migrations archive from %s: %v", commit, err)
			}
			if entry.Typeflag == tar.TypeDir {
				continue
			}
			if entry.Typeflag != tar.TypeReg {
				t.Fatalf("unexpected migration archive entry %q (%c) in %s", entry.Name, entry.Typeflag, commit)
			}
			data, err := io.ReadAll(reader)
			if err != nil {
				t.Fatalf("read migration %s from %s: %v", entry.Name, commit, err)
			}
			files[entry.Name] = &fstest.MapFile{Data: data}
		}
		set, err := loadMigrationsWithTexts(files, "migrations", func([]pgmigrate.Migration) pgmigrate.EarlierTexts {
			return earlierTexts
		})
		if err != nil {
			t.Fatalf("load the full migration set from %s: %v", commit, err)
		}
		return set, commit
	}
	// The embedded files through main's ceiling include the results branch's earlier additions.
	// Remove those additions from the fixture when it runs without a Git checkout.
	set := slices.DeleteFunc(slices.Clone(embedded), func(m pgmigrate.Migration) bool {
		return m.Version > mainCeiling ||
			m.Version >= 20261225064829 && m.Version <= 20261225064834 ||
			m.Version == 20261225232431 || m.Version == 20261227175023
	})
	return set, "embedded main files through 20261229230807"
}

// TestAMainBaseDatabaseMigratesForwardThroughTheWholeReadMigrations upgrades the full main
// schema, preserves its recorded migrations, and compares the result with a fresh database.
// Demoting legacy credits advances delivery rank and owes check scope. Existing incomplete rows
// keep their blank proof inputs, and a verified task binding keeps its credit without history.
func TestAMainBaseDatabaseMigratesForwardThroughTheWholeReadMigrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const judged = "judged before the whole commit-history read"

	embedded, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("load the embedded migrations: %v", err)
	}
	baseSet, source := wholeReadMainMigrations(t, embedded)
	if len(baseSet) == 0 || baseSet[len(baseSet)-1].Version >= pullRequestHeadsWholeReadVersion {
		t.Fatalf("premise: %s must supply a full migration set below %d", source, pullRequestHeadsWholeReadVersion)
	}
	for _, version := range []int{20261227025657, 20261228132758, 20261229230807} {
		if !slices.ContainsFunc(baseSet, func(m pgmigrate.Migration) bool { return m.Version == version }) {
			t.Fatalf("premise: the full main set from %s omits migration %d", source, version)
		}
	}
	t.Logf("main source %s has %d forward migrations through %s", source, len(baseSet), baseSet[len(baseSet)-1].Name)

	database := openEmptyTestStore(t)
	if err := database.migrateSet(ctx, func() ([]pgmigrate.Migration, error) { return baseSet, nil }, math.MaxInt); err != nil {
		t.Fatalf("migrate an empty database through the main base: %v", err)
	}
	exec := func(t *testing.T, what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	records := func(t *testing.T) map[int]string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select version, s::text from schema_migrations s`)
		if err != nil {
			t.Fatalf("read schema_migrations: %v", err)
		}
		recorded := map[int]string{}
		var version int
		var record string
		if _, err := pgx.ForEachRow(rows, []any{&version, &record}, func() error {
			recorded[version] = record
			return nil
		}); err != nil {
			t.Fatalf("read schema_migrations: %v", err)
		}
		return recorded
	}
	versionsDiffer := func(got, want []int) string {
		var missing, extra []int
		for _, version := range want {
			if !slices.Contains(got, version) {
				missing = append(missing, version)
			}
		}
		for _, version := range got {
			if !slices.Contains(want, version) {
				extra = append(extra, version)
			}
		}
		if missing == nil && extra == nil {
			return ""
		}
		return fmt.Sprintf("it lacks %v and holds %v besides", missing, extra)
	}
	mainRecords := records(t)
	baseVersions := make([]int, 0, len(baseSet))
	for _, migration := range baseSet {
		baseVersions = append(baseVersions, migration.Version)
	}
	if differ := versionsDiffer(slices.Sorted(maps.Keys(mainRecords)), baseVersions); differ != "" {
		t.Fatalf("premise: schema_migrations differs from the main base's versions: %s", differ)
	}

	exec(t, "store rows as main's build writes them", `
		insert into projects (key, name, default_assignee) values
			('ACME', 'Acme', 'alice@example.com'),
			('WAIT', 'Waiting on a legacy credit', 'alice@example.com'),
			('KEEP', 'Waiting on a proven credit', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('ACME-2', 'ACME', 2, 'Two', '{"kind":"user","id":"alice"}', 'V'),
			('ACME-3', 'ACME', 3, 'Three', '{"kind":"user","id":"alice"}', 'W'),
			('WAIT-1', 'WAIT', 1, 'Waiting for attribution', '{"kind":"user","id":"alice"}', 'U'),
			('KEEP-1', 'KEEP', 1, 'Waiting for a proven credit', '{"kind":"user","id":"alice"}', 'U');
		insert into issue_links (issue_key, kind, target_key) values
			('WAIT-1', 'blocked_by', 'ACME-1'), ('KEEP-1', 'blocked_by', 'ACME-3');
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			title, event_at, checked_at, facts_at, attribution_rule, attribution_complete,
			commit_keys_head, commit_keys_base, commit_keys, commit_trailer_keys, commit_keys_version, read_inputs_digest)
		values ('acme/widgets', 1, 'h1', 'main', 'open', 'ACME-1', 'title_body', 'One', now(), now(), now(), 20, true,
			'h1', 'main', '{ACME-1}', '{}', 1, 'd1');
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			title, event_at, checked_at, attribution_rule, attribution_complete, read_via)
		values ('acme/widgets', 2, 'h2', 'main', 'merged', 'ACME-1', 'commit_message', 'Two', now(), now(), 20, true,
			'acme/widgets-fork');
		insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, attribution_source,
			title, event_at, checked_at, attribution_rule, attribution_complete)
		values
			('acme/widgets', 3, 'h3', 'main', 'open', null, 'none', 'Three', now(), now(), 18, true),
			('acme/widgets', 4, 'h4', 'main', 'open', 'ACME-3', 'branch', 'Four', now(), now(), 16, true),
			('acme/widgets', 5, 'h5', 'main', 'merged', 'ACME-3', 'external_link', 'Five', now(), now(), 18, true),
			('acme/widgets', 6, 'h6', 'main', 'open', 'ACME-3', 'github_issue_link', 'Six', now(), now(), 12, true),
			('acme/widgets', 7, 'h7', 'main', 'closed', 'ACME-3', 'title_body', 'Seven', now(), now(), 18, true),
			('acme/widgets', 8, 'h8', 'main', 'open', 'ACME-3', 'github_issue_link', 'Eight', now(), now(), 16, false),
			('acme/widgets', 9, 'h9', 'main', 'merged', 'ACME-2', 'title_body', 'Nine', now(), null, 14, false),
			('acme/widgets', 10, 'h10', 'main', 'open', 'ACME-2', 'commit_message', 'Ten', now(), now(), 20, true),
			('acme/widgets', 11, 'h11', 'main', 'closed', 'ACME-3', 'github_issue_link', 'Eleven', now(), now(), 18, false),
			('acme/widgets', 12, 'h12', 'main', 'open', 'ACME-3', 'branch', 'Twelve', now(), now(), 20, false),
			('acme/widgets', 13, 'h13', 'main', 'open', 'ACME-3', 'task_binding', 'Thirteen', now(), now(), 20, true);
		update pull_request_heads set pull_repository_id = 31, pull_request_id = number
			where repo = 'acme/widgets' and number in (4, 5, 8, 12, 13);
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_repository_id, original_pull_request_id)
		values ('acme/widgets', 13, 'ACME-3', 'verify', 31, 13);
		insert into commit_pull_reads (repo, sha, not_before, answered) values
			('acme/widgets', 'c1', now() + interval '1 hour', true),
			('acme/widgets', 'c2', now() + interval '1 hour', false);
		insert into delivery_pull_requests (repo, number, title, url, author, merged_at,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_head_repo)
		values
			('acme/widgets', 2, 'Two', 'https://github.com/acme/widgets/pull/2', 'octocat', now(),
				'{}', '{}', '{}', '{ACME-1}', '{}', '{}', 'acme/widgets'),
			('acme/widgets', 5, 'Five', 'https://github.com/acme/widgets/pull/5', 'octocat', now(),
				null, null, null, null, null, null, null);
		delete from check_states_owed;
		delete from check_state_pull_scope_owed;`)

	tables := []struct {
		name, key string
		added     []string
	}{
		{"pull_request_heads", "r.number::text", []string{"attribution_whole_read_at", "attribution_commit_trailer_keys",
			"attribution_commit_keys", "attribution_commit_keys_head", "attribution_history_decided", "attribution_incomplete_by",
			"attribution_incomplete_cause", "attribution_incomplete_at", "read_failed_at", "attribution_history_repo", "attribution_history_base"}},
		{"commit_pull_reads", "r.sha", nil},
		{"delivery_pull_requests", "r.number::text", []string{"attribution_whole_read_at"}},
		{"projects", "r.key", nil},
		{"issues", "r.key", nil},
		{"workflow_task_pull_requests", "r.repo || '#' || r.number::text", nil},
	}
	columnsOf := func(t *testing.T, table string) []string {
		t.Helper()
		var columns []string
		if err := database.Pool.QueryRow(ctx, `
			select array_agg(column_name::text order by ordinal_position)
			from information_schema.columns where table_schema = 'public' and table_name = $1
		`, table).Scan(&columns); err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
		return columns
	}
	rowsOf := func(t *testing.T, table, key string, columns []string) map[string]map[string]any {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select `+key+`, (select jsonb_object_agg(e.key, e.value) from jsonb_each(to_jsonb(r)) e where e.key = any($1))::text
			from `+table+` r`, columns)
		if err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		stored := map[string]map[string]any{}
		var id string
		var text *string
		if _, err := pgx.ForEachRow(rows, []any{&id, &text}, func() error {
			row := map[string]any{}
			if text != nil {
				decoder := json.NewDecoder(strings.NewReader(*text))
				decoder.UseNumber()
				if err := decoder.Decode(&row); err != nil {
					return fmt.Errorf("decode the row %s: %w", id, err)
				}
			}
			stored[id] = row
			return nil
		}); err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		return stored
	}
	encoded := func(t *testing.T, value any) string {
		t.Helper()
		text, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode %v: %v", value, err)
		}
		return string(text)
	}
	mainColumns := map[string][]string{}
	mainRows := map[string]map[string]map[string]any{}
	for _, table := range tables {
		columns := columnsOf(t, table.name)
		for _, column := range table.added {
			if slices.Contains(columns, column) {
				t.Fatalf("premise: main's %s holds %s, a column the whole-read migrations add", table.name, column)
			}
		}
		mainColumns[table.name] = columns
		mainRows[table.name] = rowsOf(t, table.name, table.key, columns)
		if len(mainRows[table.name]) == 0 {
			t.Fatalf("premise: main's %s holds no row", table.name)
		}
	}

	var rankGate string
	if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('issue_planned_blocker_delivery_enabled()'::regprocedure)`).Scan(&rankGate); err != nil {
		t.Fatalf("premise: main has no delivery-rank feature predicate: %v", err)
	}
	exec(t, "enable delivery-rank input wakes in the fixture", `
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$`)
	rankRevision := func(project string) int64 {
		t.Helper()
		var revision int64
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select revision from delivery_rank_project_revisions where project_key = $1), 0)
		`, project).Scan(&revision); err != nil {
			t.Fatalf("read delivery-rank revision of %s: %v", project, err)
		}
		return revision
	}
	waitingBefore, controlBefore := rankRevision("WAIT"), rankRevision("KEEP")

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the database the main base migrated through the embedded set: %v", err)
	}
	if got := rankRevision("WAIT"); got != waitingBefore+1 {
		t.Errorf("delivery_rank_pull_inputs left WAIT at revision %d, want %d for demoting its blocker ACME-1", got, waitingBefore+1)
	}
	if got := rankRevision("KEEP"); got != controlBefore {
		t.Errorf("delivery_rank_pull_inputs left KEEP at revision %d, want its previous revision %d for unchanged blocker ACME-3", got, controlBefore)
	}
	exec(t, "restore the main delivery-rank feature predicate", rankGate)
	var scopes []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(distinct issue_key order by issue_key), '{}') from check_state_pull_scope_owed
	`).Scan(&scopes); err != nil {
		t.Fatalf("read owed pull-request scopes: %v", err)
	}
	if want := []string{"ACME-1", "ACME-2"}; !slices.Equal(scopes, want) {
		t.Errorf("check_scope_owe_head_update left scope marks %v, want %v for the legacy credits the migration demoted", scopes, want)
	}

	migrated := records(t)
	for _, version := range baseVersions {
		if migrated[version] != mainRecords[version] {
			t.Errorf("schema_migrations records main's %d as %s after the migrations, want it as main's run left it, %s",
				version, migrated[version], mainRecords[version])
		}
	}
	versions := slices.Clone(baseVersions)
	var adds []string
	for _, migration := range embedded {
		if _, inBase := mainRecords[migration.Version]; !inBase {
			versions = append(versions, migration.Version)
			var identity pgmigrate.Identity
			var applied string
			if err := database.Pool.QueryRow(ctx, `select name, checksum, applied_checksum from schema_migrations where version = $1`, migration.Version).
				Scan(&identity.Name, &identity.Checksum, &applied); err != nil {
				t.Errorf("read the new migration %d: %v", migration.Version, err)
			} else if identity != migration.RecordedIdentity() || applied != migration.AppliedChecksum() {
				t.Errorf("migration %d was recorded as %s, applied %s, want %s, applied %s",
					migration.Version, identity, applied, migration.RecordedIdentity(), migration.AppliedChecksum())
			}
			adds = append(adds, migration.Name)
		}
	}
	t.Logf("main base: the embedded set adds %d forward migrations to it: %s", len(adds), strings.Join(adds, ", "))
	for _, version := range []int{pullRequestHeadsWholeReadVersion, deliveryPullRequestsWholeReadVersion,
		pullRequestIncompleteStampVersion, pullRequestHeadsReadFailedVersion, pullRequestHeadsWholeReadFactsVersion} {
		if !slices.ContainsFunc(embedded, func(migration pgmigrate.Migration) bool { return migration.Version == version }) {
			t.Errorf("the embedded set holds no migration %d", version)
		}
	}
	if differ := versionsDiffer(slices.Sorted(maps.Keys(migrated)), versions); differ != "" {
		t.Errorf("schema_migrations after the migrations differs from the main base's versions and the embedded set's: %s", differ)
	}

	heads := mainRows["pull_request_heads"]
	headsAfter := rowsOf(t, "pull_request_heads", "r.number::text", mainColumns["pull_request_heads"])
	cases := []struct {
		number, why string
		change      map[string]any
	}{
		{"1", "an open complete row a title or body credited", map[string]any{"attribution_complete": false}},
		{"2", "a merged complete row a commit credited, read through a fork", map[string]any{"attribution_complete": false}},
		{"3", "an open complete row that credits nobody", map[string]any{"attribution_complete": false}},
		{"4", "an open complete row its branch credited under rule 16", map[string]any{"attribution_rule": 21}},
		{"5", "a merged complete row a link credited under rule 18", map[string]any{"attribution_rule": 21}},
		{"6", "an open complete row a cited issue credited under rule 12", nil},
		{"7", "a closed complete row a title or body credited", nil},
		{"8", "an open incomplete row a cited issue credited under rule 16", nil},
		{"9", "a merged incomplete row a title or body credited under rule 14, never read", nil},
		{"10", "an open complete row a commit credited under main's rule 20", map[string]any{"attribution_complete": false}},
		{"11", "a closed incomplete row a cited issue credited under rule 18", nil},
		{"12", "an open incomplete row its branch credited under main's rule 20", nil},
		{"13", "an open complete row the identified task binding credited under main's rule 20", map[string]any{"attribution_rule": 21}},
	}
	if len(cases) != len(heads) || len(headsAfter) != len(heads) {
		t.Fatalf("main stored %d head rows, the migrations left %d and the test names %d; want one case for each", len(heads), len(headsAfter), len(cases))
	}
	for _, kase := range cases {
		stored, ok := heads[kase.number]
		if !ok {
			t.Fatalf("main stored no head row #%s", kase.number)
		}
		expected := maps.Clone(stored)
		maps.Copy(expected, kase.change)
		if got, want := encoded(t, headsAfter[kase.number]), encoded(t, expected); got != want {
			t.Errorf("#%s, %s, after the migrations holds, in main's columns, %s; want %s", kase.number, kase.why, got, want)
		}
	}
	for _, table := range tables[1:] {
		if got, want := encoded(t, rowsOf(t, table.name, table.key, mainColumns[table.name])), encoded(t, mainRows[table.name]); got != want {
			t.Errorf("%s after the migrations holds, in main's columns, %s; want the rows main stored, %s", table.name, got, want)
		}
	}
	for _, table := range tables {
		for id, row := range rowsOf(t, table.name, table.key, table.added) {
			for _, column := range table.added {
				value, ok := row[column]
				switch {
				case !ok:
					t.Errorf("%s's row %s holds no column %s after the migrations", table.name, id, column)
				case value != nil:
					t.Errorf("%s's row %s holds %s = %v after the migrations, want null: no write of this build stored it", table.name, id, column, value)
				}
			}
		}
	}
	var owed []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(distinct issue_key order by issue_key), '{}') from check_states_owed
	`).Scan(&owed); err != nil {
		t.Fatalf("read the owed check states: %v", err)
	}
	if !slices.Equal(owed, []string{"ACME-1", "ACME-2"}) {
		t.Errorf("the check states owed after the migrations = %v, want the issues of the rows the migrations made incomplete, [ACME-1 ACME-2]", owed)
	}

	t.Run("its schema is a fresh database's", func(t *testing.T) {
		fresh := openEmptyTestStore(t)
		if err := fresh.Migrate(ctx); err != nil {
			t.Fatalf("migrate a fresh database: %v", err)
		}
		if diff := dbcompare.SchemaDiff(schemaDump(t, fresh.Pool.Config().ConnString()), schemaDump(t, database.Pool.Config().ConnString())); diff != "" {
			t.Errorf("the database the main base migrated differs in its schema from a fresh database; the fresh one's (-) against it (+):\n%s", diff)
		}
	})

	type proof struct {
		complete, marked bool
		rule             int
		byRead           bool
		cause            string
		stamped          bool
	}
	readProof := func(t *testing.T, number int) proof {
		t.Helper()
		var got proof
		if err := database.Pool.QueryRow(ctx, `
			select attribution_complete, attribution_whole_read_at is not null, attribution_rule,
				attribution_incomplete_by is not null, coalesce(attribution_incomplete_cause, ''), attribution_incomplete_at is not null
			from pull_request_heads where repo = 'acme/widgets' and number = $1
		`, number).Scan(&got.complete, &got.marked, &got.rule, &got.byRead, &got.cause, &got.stamped); err != nil {
			t.Fatalf("read #%d: %v", number, err)
		}
		return got
	}
	exec(t, "this build proves #1", `
		update pull_request_heads set attribution_complete = true, attribution_rule = 21, attribution_whole_read_at = clock_timestamp()
		where repo = 'acme/widgets' and number = 1`)
	if got := readProof(t, 1); got != (proof{complete: true, marked: true, rule: 21}) {
		t.Fatalf("premise: #1 after this build proved it = %+v, want it complete with its marker at rule 21 and no stamp", got)
	}
	exec(t, "a write that names #1's title unchanged", `update pull_request_heads set title = title where repo = 'acme/widgets' and number = 1`)
	if got, want := readProof(t, 1), (proof{rule: 20, cause: judged, stamped: true}); got != want {
		t.Errorf("#1 after a write that names its title = %+v, want %+v: incomplete with no marker at rule 20, stamped with no id", got, want)
	}
}
