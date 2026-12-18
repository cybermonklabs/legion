package store

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"
)

// The versions of the migrations that give delivery records their new places while the old tables
// stay written beside them.
const (
	mergeBotMarksVersion        = 20261217063946
	deployIDVersion             = 20261217063950
	deployIDFillVersion         = 20261217063951
	queueReadEntryStatesVersion = 20261217063953
)

// textRows answers the one text column of each row sql reads from store, in its order.
func textRows(t *testing.T, store *Store, sql string, args ...any) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return read
}

// TestTheMarksMigrationCopiesEveryMarkerRow: 20261217063946 copies each row of the four marker
// tables to merge_bot_marks, a judgement's number and each claim's time and a staging claim's walk
// of pending halves with it, and writes no other row. Six rows over two repositories, every kind
// and both a set and an empty cursor, are written before it runs, and merge_bot_marks holds exactly
// those six after it.
func TestTheMarksMigrationCopiesEveryMarkerRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, mergeBotMarksVersion-1)
	for _, seed := range []string{
		`insert into merge_bot_judgements (repo, judgement) values ('acme/widgets', 7), ('acme/gadgets', 3)`,
		`insert into merge_bot_outcome_claims (repo, claimed_at) values ('acme/widgets', '2026-12-01T10:00:00Z')`,
		`insert into merge_bot_staging_claims (repo, claimed_at, half_cursor_at, half_cursor_id, half_cursor_ordinal) values
			('acme/widgets', '2026-12-01T11:00:00Z', '2026-12-01T09:00:00Z', '0193b3a0-0000-7000-8000-000000000001', 2),
			('acme/gadgets', '2026-12-01T12:00:00Z', null, null, null)`,
		`insert into merge_bot_tree_claims (repo, claimed_at) values ('acme/gadgets', '2026-12-01T13:00:00Z')`,
	} {
		if _, err := store.Pool.Exec(ctx, seed); err != nil {
			t.Fatalf("%s: %v", seed, err)
		}
	}
	if err := store.migrate(ctx, migrationsThrough(t, mergeBotMarksVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", mergeBotMarksVersion, err)
	}
	old := textRows(t, store, `
		select concat_ws(' ', repo, 'judgement', judgement::text, '-', '-', '-', '-') from merge_bot_judgements
		union all select concat_ws(' ', repo, 'outcome_claim', '-', claimed_at::text, '-', '-', '-') from merge_bot_outcome_claims
		union all select concat_ws(' ', repo, 'staging_claim', '-', claimed_at::text, coalesce(half_cursor_at::text, '-'),
			coalesce(half_cursor_id::text, '-'), coalesce(half_cursor_ordinal::text, '-')) from merge_bot_staging_claims
		union all select concat_ws(' ', repo, 'tree_claim', '-', claimed_at::text, '-', '-', '-') from merge_bot_tree_claims
		order by 1`)
	if len(old) != 6 {
		t.Fatalf("the four marker tables hold %d rows, %v; want the 6 the test wrote, or the comparison below shows nothing", len(old), old)
	}
	marks := textRows(t, store, `
		select concat_ws(' ', repo, kind, coalesce(number::text, '-'), coalesce(claimed_at::text, '-'), coalesce(half_cursor_at::text, '-'),
			coalesce(half_cursor_id::text, '-'), coalesce(half_cursor_ordinal::text, '-'))
		from merge_bot_marks order by 1`)
	for _, row := range old {
		if !slices.Contains(marks, row) {
			t.Errorf("merge_bot_marks lacks the marker row %q", row)
		}
	}
	for _, row := range marks {
		if !slices.Contains(old, row) {
			t.Errorf("merge_bot_marks holds %q, which no marker table holds", row)
		}
	}
}

// seedAttributions writes three deploys and four merged pull requests into store, as the release
// before stores them, and answers the deploys' ids: acme/widgets#1 attributed to the first deploy,
// Acme/Widgets#2, a repository spelt in capitals as GitHub can name it, to the second, and acme/widgets#3
// to none; and an attribution of acme/gadgets#4, whose delivery row is written after it.
func seedAttributions(t *testing.T, store *Store) []int64 {
	t.Helper()
	ctx := context.Background()
	var deploys []int64
	for k := range 3 {
		var id int64
		if err := store.Pool.QueryRow(ctx, `insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
			values ('acme/widgets', 'widgets', lpad(to_hex($1::int), 40, '0'), $2, 'route', '{"kind":"system","id":"test"}') returning id`,
			k+1, time.Date(2026, 12, 1, k, 0, 0, 0, time.UTC)).Scan(&id); err != nil {
			t.Fatalf("record deploy %d: %v", k+1, err)
		}
		deploys = append(deploys, id)
	}
	for _, pr := range []struct {
		repo   string
		number int
	}{{"acme/widgets", 1}, {"Acme/Widgets", 2}, {"acme/widgets", 3}} {
		insertDeliveryPullRequest(t, store, pr.repo, pr.number)
	}
	for _, attribution := range []struct {
		repo   string
		number int
		deploy int64
	}{{"acme/widgets", 1, deploys[0]}, {"Acme/Widgets", 2, deploys[1]}, {"acme/gadgets", 4, deploys[2]}} {
		releaseBeforeAttributes(t, store, attribution.repo, attribution.number, attribution.deploy)
	}
	insertDeliveryPullRequest(t, store, "acme/gadgets", 4)
	return deploys
}

// insertDeliveryPullRequest writes a merged pull request's delivery row, naming its columns as the
// release before's writes do.
func insertDeliveryPullRequest(t *testing.T, store *Store, repo string, number int) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, merge_commit_sha)
		values ($1, $2, 'feat: a change', $3, 'octocat', '2026-11-30T00:00:00Z', lpad(to_hex($2::int), 40, '0'))`,
		repo, number, "https://github.com/"+repo+"/pull/"+strconv.Itoa(number)); err != nil {
		t.Fatalf("store %s#%d: %v", repo, number, err)
	}
}

// releaseBeforeAttributes stores deploy as repo#number's with the statement the release before's
// attribution step stores it with (delivery.attributePullRequest before deploy_id).
func releaseBeforeAttributes(t *testing.T, store *Store, repo string, number int, deploy int64) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		values (lower($1), $2, $3, $4) on conflict (repo, number) do nothing`, repo, number, "merge", deploy); err != nil {
		t.Fatalf("attribute %s#%d: %v", repo, number, err)
	}
}

// deliveryChanges is how many changes the delivery views' feed has logged.
func deliveryChanges(t *testing.T, store *Store) int {
	t.Helper()
	var n int
	if err := store.Pool.QueryRow(context.Background(), `select (select count(*) from delivery_changes) + (select count(*) from delivery_changes_pending)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// mismatchedDeploys lists each pull request whose deploy_id is not what pull_request_deploys
// attributes to it, matched as every reader matched them, the attribution's repository the pull
// request's in lower case, and each attribution whose pull request is missing.
func mismatchedDeploys(t *testing.T, store *Store) []string {
	t.Helper()
	return textRows(t, store, `
		select concat_ws(' ', coalesce(p.repo, a.repo), coalesce(p.number, a.number)::text, coalesce(p.deploy_id::text, '-'), coalesce(a.deploy_id::text, '-'))
		from delivery_pull_requests p full join pull_request_deploys a on a.repo = lower(p.repo) and a.number = p.number
		where p.deploy_id is distinct from a.deploy_id order by 1`)
}

// TestTheDeployIDFillCopiesEveryAttribution: 20261217063950 and 20261217063951, run over a database
// the release before wrote, leave each pull request's deploy_id the deploy pull_request_deploys
// attributes to it, a repository spelt in capitals among them, null where none is attributed, and
// log no change in the delivery views' feed.
func TestTheDeployIDFillCopiesEveryAttribution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, deployIDVersion-1)
	seedAttributions(t, store)
	changes := deliveryChanges(t, store)
	if err := store.migrate(ctx, migrationsThrough(t, deployIDFillVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", deployIDFillVersion, err)
	}
	if mismatched := mismatchedDeploys(t, store); len(mismatched) != 0 {
		t.Errorf("after the fill these pull requests (repository, number, deploy_id, attributed) disagree with pull_request_deploys: %v", mismatched)
	}
	attributed := textRows(t, store, `select repo || '#' || number from delivery_pull_requests where deploy_id is not null order by (repo || '#' || number) collate "C"`)
	if want := []string{"Acme/Widgets#2", "acme/gadgets#4", "acme/widgets#1"}; !slices.Equal(attributed, want) {
		t.Errorf("the pull requests with a deploy_id are %v, want %v", attributed, want)
	}
	if after := deliveryChanges(t, store); after != changes {
		t.Errorf("the fill logged %d changes in the delivery views' feed, want none", after-changes)
	}
}

// TestAnAttributionTheReleaseBeforeStoresReachesDeployID: on a database this release migrated, the
// release before's statements still reach deploy_id, so a reader of this release reads what one of
// the release before reads: its store of an attribution sets the pull request's deploy_id in the
// same transaction (pull_request_deploys_copy), and a delivery row it writes after its pull
// request's attribution takes that attribution (delivery_pull_requests_deploy_id_copy). Neither
// copy logs a change in the delivery views' feed, which the attribution step logs itself.
func TestAnAttributionTheReleaseBeforeStoresReachesDeployID(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	deploys := seedAttributions(t, store)
	if mismatched := mismatchedDeploys(t, store); len(mismatched) != 0 {
		t.Errorf("after the release before's writes these pull requests (repository, number, deploy_id, attributed) disagree with pull_request_deploys: %v", mismatched)
	}
	changes := deliveryChanges(t, store)
	releaseBeforeAttributes(t, store, "acme/widgets", 3, deploys[2])
	var deploy *int64
	if err := store.Pool.QueryRow(context.Background(), `select deploy_id from delivery_pull_requests where repo = 'acme/widgets' and number = 3`).Scan(&deploy); err != nil {
		t.Fatal(err)
	}
	if deploy == nil || *deploy != deploys[2] {
		t.Errorf("acme/widgets#3's deploy_id after the release before attributed it is %v, want %d", deploy, deploys[2])
	}
	if after := deliveryChanges(t, store); after != changes {
		t.Errorf("the copy logged %d changes in the delivery views' feed, want none", after-changes)
	}
}

// queueReadGroups is the groups the row of merge_bot_queue_reads for repo and readAt holds, as
// text, or "absent".
func queueReadGroups(t *testing.T, store *Store, repo string, readAt time.Time) string {
	t.Helper()
	rows := textRows(t, store, `select groups::text from merge_bot_queue_reads where repo = $1 and read_at = $2`, repo, readAt)
	if len(rows) == 0 {
		return "absent"
	}
	return rows[0]
}

// asQueueJSONB is text as Postgres writes it as jsonb, so two texts compare by value.
func asQueueJSONB(t *testing.T, store *Store, text string) string {
	t.Helper()
	return textRows(t, store, `select $1::text::jsonb::text`, text)[0]
}

// queueEntries is a read of acme/widgets' merge queue whose two entries GitHub builds no merge
// group for stand apart: #1 at place 1 and #3 at place 3, with #2's group between them; and
// queueGroups is that read's row of merge_bot_queue_reads as the release before writes it, and
// queueGroupsWithStates as this release writes it.
const (
	queueEntries = `[{"number": 1, "head": "h1", "position": 1, "state": "QUEUED"},
		{"number": 2, "head": "h2", "group": "g2", "position": 2, "state": "AWAITING_CHECKS", "against_held": true},
		{"number": 3, "head": "h3", "position": 3, "state": "QUEUED"}]`
	queueGroups = `[{"entries": [{"number": 1, "head": "h1", "position": 1}, {"number": 3, "head": "h3", "position": 3}]},
		{"group_sha": "g2", "entries": [{"number": 2, "head": "h2", "position": 2}]}]`
	queueGroupsWithStates = `[{"entries": [{"number": 1, "head": "h1", "position": 1, "state": "QUEUED", "place": 1},
			{"number": 3, "head": "h3", "position": 3, "state": "QUEUED", "place": 3}]},
		{"group_sha": "g2", "entries": [{"number": 2, "head": "h2", "position": 2, "state": "AWAITING_CHECKS", "against_held": true, "place": 2}]}]`
)

// TestTheQueueReadsMigrationWritesEachRepositorysLastRead: 20261217063953 writes each repository's
// last queue read in merge_bot_queue_reads with every entry's state, held mark and place, from its
// row of merge_window_queues: acme/widgets' read, whose row merge_bot_queue_reads held without them,
// and acme/gadgets', a read merge_bot_queue_reads never held; and it leaves an older read as it was.
func TestTheQueueReadsMigrationWritesEachRepositorysLastRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, queueReadEntryStatesVersion-1)
	older := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	read := older.Add(time.Hour)
	for _, seed := range []struct {
		sql  string
		args []any
	}{
		{`insert into merge_window_queues (repo, read_at, entries) values ('acme/widgets', $1, $2), ('acme/gadgets', $1, '[{"position": 1, "state": "QUEUED"}]')`, []any{read, json.RawMessage(queueEntries)}},
		{`insert into merge_bot_queue_reads (repo, read_at, groups) values ('acme/widgets', $1, $3), ('acme/widgets', $2, $3)`, []any{read, older, json.RawMessage(queueGroups)}},
	} {
		if _, err := store.Pool.Exec(ctx, seed.sql, seed.args...); err != nil {
			t.Fatalf("%s: %v", seed.sql, err)
		}
	}
	if err := store.migrate(ctx, migrationsThrough(t, queueReadEntryStatesVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", queueReadEntryStatesVersion, err)
	}
	for _, want := range []struct {
		repo   string
		readAt time.Time
		groups string
	}{
		{"acme/widgets", read, queueGroupsWithStates},
		{"acme/gadgets", read, `[{"entries": [{"position": 1, "state": "QUEUED", "place": 1}]}]`},
		{"acme/widgets", older, queueGroups},
	} {
		if got := queueReadGroups(t, store, want.repo, want.readAt); got != asQueueJSONB(t, store, want.groups) {
			t.Errorf("%s's queue read at %s holds %s, want %s", want.repo, want.readAt.Format(time.RFC3339), got, want.groups)
		}
	}
}

// TestAQueueReadTheReleaseBeforeWritesGetsItsEntriesStates: on a database this release migrated, a
// queue read the release before records, with its statements of delivery.recordWindowQueue and
// delivery.recordQueueRead in one transaction, holds every entry's state, held mark and place in
// merge_bot_queue_reads, written from that read's row of merge_window_queues
// (merge_bot_queue_reads_entry_states); and a row this release writes, which holds them already, is
// stored as written, even where it differs from merge_window_queues.
func TestAQueueReadTheReleaseBeforeWritesGetsItsEntriesStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	read := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		insert into merge_window_queues (repo, read_at, entries) values ($1, $2, $3)
		on conflict (repo) do update set read_at = excluded.read_at, entries = excluded.entries`, "acme/widgets", read, json.RawMessage(queueEntries)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		insert into merge_bot_queue_reads (repo, read_at, groups) values ($1, $2, $3)
		on conflict (repo, read_at) do update set groups = excluded.groups`, "acme/widgets", read, json.RawMessage(queueGroups)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := queueReadGroups(t, store, "acme/widgets", read), asQueueJSONB(t, store, queueGroupsWithStates); got != want {
		t.Errorf("the release before's queue read holds %s, want %s", got, want)
	}

	own := `[{"entries": [{"number": 1, "head": "h1", "position": 1, "state": "QUEUED", "place": 1}]}]`
	if _, err := store.Pool.Exec(ctx, `update merge_bot_queue_reads set groups = $3 where repo = $1 and read_at = $2`, "acme/widgets", read, json.RawMessage(own)); err != nil {
		t.Fatal(err)
	}
	if got, want := queueReadGroups(t, store, "acme/widgets", read), asQueueJSONB(t, store, own); got != want {
		t.Errorf("this release's queue read holds %s, want %s as it wrote it", got, want)
	}
}
