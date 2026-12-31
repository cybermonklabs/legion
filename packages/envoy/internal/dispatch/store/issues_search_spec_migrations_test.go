package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	beforeIssuesSearchSpec     = 20261103070013
	issuesSearchSpec           = 20261105145242
	issuesSearchLatest         = 20261124034909
	embeddingsEnqueueLatest    = 20261128062654
	issuesSearchSpecTriggerOff = 20261231101500
)

func seedIssueWithSpec(t *testing.T, ctx context.Context, store *Store, number int, title, spec string) string {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name)
		select 'CORE', 'Core' where not exists (select 1 from projects where key = 'CORE')
	`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	key := fmt.Sprintf("CORE-%d", number)
	if _, err := store.Pool.Exec(ctx, `
		with i as (
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'CORE', $2, $3, '{"kind":"user","id":"alice"}', $4) returning key
		),
		a as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select $1, 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id
		)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, $5, '[]' from a
	`, key, number, title, fmt.Sprintf("%d", number), spec); err != nil {
		t.Fatalf("seed issue %s: %v", key, err)
	}
	return key
}

func matchesIssue(t *testing.T, ctx context.Context, store *Store, key, query string) bool {
	t.Helper()
	var matches bool
	if err := store.Pool.QueryRow(ctx,
		`select search @@ websearch_to_tsquery('english', $2) from issues where key = $1`, key, query,
	).Scan(&matches); err != nil {
		t.Fatalf("match %q against %s: %v", query, key, err)
	}
	return matches
}

func rankIssue(t *testing.T, ctx context.Context, store *Store, key, query string) float32 {
	t.Helper()
	var rank float32
	if err := store.Pool.QueryRow(ctx,
		`select ts_rank_cd(search, websearch_to_tsquery('english', $2)) from issues where key = $1`, key, query,
	).Scan(&rank); err != nil {
		t.Fatalf("rank %q against %s: %v", query, key, err)
	}
	return rank
}

func TestIssuesSearchSpecMigrationReindexesTheIssuesStoredBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeIssuesSearchSpec)
	const spec = "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.\n"
	key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", spec)
	bare := seedIssueWithSpec(t, ctx, store, 2, "Sailing directions", "   \n")

	if matchesIssue(t, ctx, store, key, "Tyrrhenian") {
		t.Fatal("the issue already matched a word only its spec holds before the migration")
	}
	var beforeBare string
	if err := store.Pool.QueryRow(ctx, `select search::text from issues where key = $1`, bare).Scan(&beforeBare); err != nil {
		t.Fatalf("read the spec-less issue's vector: %v", err)
	}

	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("apply the issue-spec search migrations: %v", err)
	}

	if !matchesIssue(t, ctx, store, key, "Tyrrhenian") {
		t.Error("the re-index did not give the issue the words of its primary document")
	}
	if !matchesIssue(t, ctx, store, key, "equinox") {
		t.Error("the re-index dropped the issue's own title from its vector")
	}
	if spec, title := rankIssue(t, ctx, store, key, "Tyrrhenian"), rankIssue(t, ctx, store, key, "equinox"); spec >= title {
		t.Errorf("a spec word ranks %v and a title word %v on the same issue; the spec must rank below the title", spec, title)
	}
	var afterBare string
	if err := store.Pool.QueryRow(ctx, `select search::text from issues where key = $1`, bare).Scan(&afterBare); err != nil {
		t.Fatalf("read the spec-less issue's vector: %v", err)
	}
	if afterBare != beforeBare {
		t.Errorf("an issue whose document holds no text was re-indexed:\n before %s\n after  %s", beforeBare, afterBare)
	}
}

func writeSpecVersion(t *testing.T, ctx context.Context, db interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}, key string, number int, markdown string, createdAt *time.Time) {
	t.Helper()
	if _, err := db.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		select a.id, $2, $3, '[]', coalesce($4::timestamptz, now())
		from artifacts a where a.issue_key = $1 and a.is_primary
	`, key, number, markdown, createdAt); err != nil {
		t.Fatalf("write version %d of the spec of %s: %v", number, key, err)
	}
}

func TestANewSpecVersionDoesNotBuildItsIssuesSearchWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", "Nothing of note.\n")
	words := func() (vector string, queued int) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `
			select search::text, (select count(*) from search_term_queue where kind = 'issue' and issue_key = $1)
			from issues where key = $1`, key).Scan(&vector, &queued); err != nil {
			t.Fatalf("read the issue's words: %v", err)
		}
		return vector, queued
	}

	vector, queued := words()
	writeSpecVersion(t, ctx, store.Pool, key, 2, "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.", nil)
	if after, afterQueued := words(); after != vector || afterQueued != queued {
		t.Errorf("the version changed the issue's words from %s to %s and queued them %d times, want neither", vector, after, afterQueued-queued)
	}

	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Tide tables for the solstice' where key = $1`, key); err != nil {
		t.Fatalf("retitle the issue: %v", err)
	}
	for _, word := range []string{"solstice", "Tyrrhenian"} {
		if !matchesIssue(t, ctx, store, key, word) {
			t.Errorf("a new title did not build the issue's words from the title and its newest version: %q is not there", word)
		}
	}
}

func versionTriggersFunction(t *testing.T, ctx context.Context, store *Store) (definition string) {
	t.Helper()
	if err := store.Pool.QueryRow(ctx, `select pg_get_functiondef('artifact_versions_issues_search()'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatalf("read the trigger's function: %v", err)
	}
	return definition
}

func TestTheSpecTriggersDownFileBuildsTheWordsWrittenWhileItWasOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff-1)
	seedCoreWithADefaultAssignee(t, store)
	unedited := seedIssueWithSpec(t, ctx, store, 1, "Sailing directions", "The lee shore of Gallura.\n")
	edited := seedIssueWithSpec(t, ctx, store, 2, "Tide tables for the equinox", "Nothing of note.\n")
	straddled := seedIssueWithSpec(t, ctx, store, 3, "Pilot book", "The roads of Porto Torres.\n")
	imported := seedIssueWithSpec(t, ctx, store, 4, "List of lights", "The mole at Alghero.\n")
	working := versionTriggersFunction(t, ctx, store)
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write before the migration: %v", err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	migrateThrough(t, store, issuesSearchSpecTriggerOff)
	off := versionTriggersFunction(t, ctx, store)

	writeSpecVersion(t, ctx, store.Pool, edited, 2, "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.", nil)
	if matchesIssue(t, ctx, store, edited, "Tyrrhenian") {
		t.Fatal("the issue has the version's words before the down file ran")
	}
	rowOf := func(key string) (row string) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `select ctid::text || ' ' || xmin::text || ' ' || xmax::text from issues where key = $1`, key).Scan(&row); err != nil {
			t.Fatalf("read the row version of %s: %v", key, err)
		}
		return row
	}
	uneditedRow := rowOf(unedited)

	createdAt := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	writeSpecVersion(t, ctx, store.Pool, imported, 2, "Leading marks for the Asinara channel.", &createdAt)
	if matchesIssue(t, ctx, store, imported, "Asinara") {
		t.Fatal("the issue has the imported version's words before the down file ran")
	}
	writeSpecVersion(t, ctx, writer, straddled, 2, "Anchorage off the Tavolara light.", nil)

	name := downCommitsInItsDo
	text := readMigrationText(t, name)
	conn := connectForTest(t, ctx, store)
	if err := runDownFile(ctx, conn, name, text); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("%s beside an open write of a version answered %v, want it to give up its wait for the table", name, err)
	}
	if left := versionTriggersFunction(t, ctx, store); left != off {
		t.Errorf("%s gave up and left the trigger's function as\n%s\nwant it unchanged:\n%s", name, left, off)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the write that began before the migration: %v", err)
	}
	if err := runDownFile(ctx, conn, name, text); err != nil {
		t.Fatalf("run %s: %v", name, err)
	}

	if slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Errorf("%s left the migration recorded, so the next release would not apply it again", name)
	}
	if restored := versionTriggersFunction(t, ctx, store); restored != working {
		t.Errorf("the down file left the trigger's function as\n%s\nwant the one the migration replaced:\n%s", restored, working)
	}
	if !matchesIssue(t, ctx, store, edited, "Tyrrhenian") {
		t.Error("the down file did not build the words of the version written while the trigger was off")
	}
	if !matchesIssue(t, ctx, store, straddled, "Tavolara") {
		t.Error("the down file did not build the words of the version whose transaction began before the migration")
	}
	if !matchesIssue(t, ctx, store, imported, "Asinara") {
		t.Error("the down file did not build the words of the version imported with an older date after the migration")
	}
	if row := rowOf(unedited); row != uneditedRow {
		t.Errorf("the down file wrote an issue whose search words were current: its row was %s and is %s", uneditedRow, row)
	}
	writeSpecVersion(t, ctx, store.Pool, edited, 3, "Soundings off the Dalmatian coast.", nil)
	if !matchesIssue(t, ctx, store, edited, "Dalmatian") || matchesIssue(t, ctx, store, edited, "Tyrrhenian") {
		t.Error("a version written after the down file did not replace the issue's words")
	}
}

func TestTheSpecTriggersDownFileCommitsItsSwitchBeforeReadingIssueText(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff-1)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables", "The lee shore of Gallura.")
	working := versionTriggersFunction(t, ctx, store)
	migrateThrough(t, store, issuesSearchSpecTriggerOff)
	writeSpecVersion(t, ctx, store.Pool, key, 2, "The Tyrrhenian portolan.", nil)
	conn := connectForTest(t, ctx, store)
	interceptSpecReads(t, ctx, store, fmt.Sprintf(`if pg_backend_pid() = %d then
		    if exists (select 1 from pg_locks where pid = pg_backend_pid()
		               and relation = 'artifact_versions'::regclass and granted
		               and mode in ('ShareRowExclusiveLock', 'AccessExclusiveLock')) then
		      raise exception 'issue text read while version writers are excluded';
		    end if;
		    perform pg_advisory_xact_lock(736409);
		  end if;`, conn.PgConn().PID()))
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(736409)"); err != nil {
		t.Fatal(err)
	}
	name := downCommitsInItsDo
	text := readMigrationText(t, name)
	ran := make(chan error, 1)
	go func() { ran <- runDownFile(ctx, conn, name, text) }()
	if err, early := awaitBlockedBy(t, store, holder.Conn().PgConn().PID(), conn.PgConn().PID(), ran); early {
		t.Fatalf("rollback answered before reaching its unlocked comparison: %v", err)
	}
	if restored := versionTriggersFunction(t, ctx, store); restored != working {
		t.Fatalf("the switch was not committed before reading issue text: the trigger's function is\n%s\nwant the one the migration replaced:\n%s", restored, working)
	}
	if !slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Fatal("the incomplete repair removed its migration row")
	}
	writeSpecVersion(t, ctx, store.Pool, key, 3, "Soundings off the Dalmatian coast.", nil)
	if !matchesIssue(t, ctx, store, key, "Dalmatian") {
		t.Fatal("a version writer did not use the restored function while repair was stopped")
	}
	if _, err := store.Pool.Exec(ctx, "select pg_cancel_backend($1)", conn.PgConn().PID()); err != nil {
		t.Fatal(err)
	}
	if err := <-ran; !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("stopped repair answered %v, want cancellation", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Fatal("the stopped repair removed its migration row")
	}
	if err := runDownFile(ctx, conn, name, text); err != nil {
		t.Fatalf("resume after the switch: %v", err)
	}
	if !matchesIssue(t, ctx, store, key, "Dalmatian") || matchesIssue(t, ctx, store, key, "Tyrrhenian") {
		t.Fatal("the repair overwrote a version committed after its first comparison")
	}
}

func TestTheSpecTriggersFilesKeepTheRightsOfItsFunction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff-1)
	phase := time.Now()
	seedQueueRows(t, store)
	rights := func() string {
		t.Helper()
		settings, _, _ := strings.Cut(versionTriggersFunction(t, ctx, store), "\nAS ")
		return publicFunctionRights(t, store, `p.proname = 'artifact_versions_issues_search'`) + "\n" + settings
	}
	want := rights()
	if !strings.Contains(want, "SECURITY DEFINER") {
		t.Fatalf("the function runs with its caller's rights before the migration, so nothing is compared:\n%s", want)
	}
	phase = storeTemplatePhase(t, "seed-and-read-initial-rights", phase)
	migrateThrough(t, store, issuesSearchSpecTriggerOff)
	if got := rights(); got != want {
		t.Errorf("the migration leaves the function as\n%s\nwant its owner, rights, settings and grants unchanged:\n%s", got, want)
	}
	phase = storeTemplatePhase(t, "up-file-and-rights", phase)
	if err := runDownFile(ctx, connectForTest(t, ctx, store), downCommitsInItsDo, readMigrationText(t, downCommitsInItsDo)); err != nil {
		t.Fatalf("run %s: %v", downCommitsInItsDo, err)
	}
	if got := rights(); got != want {
		t.Errorf("the down file leaves the function as\n%s\nwant its owner, rights, settings and grants unchanged:\n%s", got, want)
	}
	phase = storeTemplatePhase(t, "down-file-and-rights", phase)
	defer func() { storeTemplatePhase(t, "trigger-behavior-comparisons", phase) }()

	builds := func(statements ...string) (built bool) {
		t.Helper()
		inQueueTx(t, store, "", func(tx pgx.Tx) {
			for _, statement := range append([]string{"drop policy issue_viewer on issues"}, statements...) {
				queueExec(t, tx, statement)
			}
			queueRequest(t, tx)
			var seen int
			if err := tx.QueryRow(ctx, "select count(*) from issues").Scan(&seen); err != nil || seen != 0 {
				t.Fatalf("the writer sees %d issues: %v, want none", seen, err)
			}
			queueExec(t, tx, `insert into artifact_versions (artifact_id, number, markdown) values ('@d1', 1, 'The Tyrrhenian portolan.')`)
			queueExec(t, tx, "reset role")
			if err := tx.QueryRow(ctx, `select search @@ websearch_to_tsquery('english', 'Tyrrhenian') from issues where key = 'CORE-1'`).Scan(&built); err != nil {
				t.Fatal(err)
			}
		})
		return built
	}
	if !builds() {
		t.Error("after the down file, a version from a writer who cannot see the issue does not build the issue's words")
	}
	if builds("alter function artifact_versions_issues_search() security invoker") {
		t.Error("control: the version builds the words of an issue that its writer cannot see with the writer's rights too")
	}
}

func TestTheSpecTriggersDownFileKeepsARefusedSwitchRecordedInBothPsqlModes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff)
	seedCoreWithADefaultAssignee(t, store)
	holdLock(t, store, "artifact_versions", "row exclusive")
	before := versionTriggersFunction(t, ctx, store)
	name := strings.TrimSuffix(downCommitsInItsDo, ".down.sql")
	for _, run := range psqlRuns {
		t.Run(run.name, func(t *testing.T) {
			if err := runDownScript(t, store, name, run); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("switch answered %v, want lock timeout", err)
			}
			if versionTriggersFunction(t, ctx, store) != before || !slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
				t.Fatal("a refused switch changed the function or deleted the migration row")
			}
		})
	}
}

func TestTheSpecTriggersDownFileReadsAgainAfterWaitingForAnIssue(t *testing.T) {
	t.Parallel()
	for _, edit := range []string{"title", "version"} {
		t.Run(edit, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := openMigratedTestStore(t, issuesSearchSpecTriggerOff)
			seedCoreWithADefaultAssignee(t, store)
			key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables", "The Tyrrhenian portolan.")
			writer := holdOwnerRow(t, store, IssueOwner(key))
			conn := connectForTest(t, ctx, store)
			if _, err := conn.Exec(ctx, "set default_transaction_isolation = 'repeatable read'"); err != nil {
				t.Fatal(err)
			}
			name := downCommitsInItsDo
			text := readMigrationText(t, name)
			patient := strings.Replace(text, "set local lock_timeout = '500ms'", "set local lock_timeout = '1min'", 1)
			if patient == text {
				t.Fatal("the file does not set its lock_timeout for an issue where this test lengthens it")
			}
			ran := make(chan error, 1)
			go func() { ran <- runDownFile(ctx, conn, name, patient) }()
			if err, early := awaitBlockedBy(t, store, writer.Conn().PgConn().PID(), conn.PgConn().PID(), ran); early {
				t.Fatalf("rollback answered before waiting for the stale issue: %v", err)
			}
			if edit == "title" {
				if _, err := writer.Exec(ctx, "update issues set title = 'Dalmatian soundings' where key = $1", key); err != nil {
					t.Fatal(err)
				}
			} else {
				writeSpecVersion(t, ctx, writer, key, 2, "Dalmatian soundings.", nil)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-ran; err != nil {
				t.Fatal(err)
			}
			if !matchesIssue(t, ctx, store, key, "Dalmatian") {
				t.Fatal("the repair overwrote the edit that committed during its issue-lock wait")
			}
		})
	}
}

func TestTheSpecTriggersDownFileDoesNotQueueVersionWritersForFiveSeconds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff)
	setup := time.Now()
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Pilot book", "The Tyrrhenian portolan.")
	holder := holdLock(t, store, "artifact_versions", "row exclusive")
	conn := connectForTest(t, ctx, store)
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := writer.Exec(ctx, "set local lock_timeout = '4s'"); err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	text := readMigrationText(t, downCommitsInItsDo)
	var downStart, downEnd time.Time
	go func() {
		downStart = time.Now()
		err := runDownFile(ctx, conn, downCommitsInItsDo, text)
		downEnd = time.Now()
		ran <- err
	}()
	awaitStart := time.Now()
	if err, early := awaitBlockedBy(t, store, holder, conn.PgConn().PID(), ran); early {
		t.Fatalf("rollback answered before waiting for the version writer: %v", err)
	}
	insertStart := time.Now()
	_, writeErr := writer.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, 2, 'Soundings off the Dalmatian coast.', '[]' from artifacts where issue_key = $1 and is_primary`, key)
	insertEnd := time.Now()
	if err := <-ran; !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("switch answered %v, want lock timeout", err)
	}
	received := time.Now()
	t.Logf("STORE7377_PHASE case=%q phase=seed-and-prepare-writer seconds=%.9f", t.Name(), awaitStart.Sub(setup).Seconds())
	t.Logf("STORE7377_PHASE case=%q phase=observe-down-file-blocker seconds=%.9f", t.Name(), insertStart.Sub(awaitStart).Seconds())
	t.Logf("STORE7377_PHASE case=%q phase=insert-version seconds=%.9f", t.Name(), insertEnd.Sub(insertStart).Seconds())
	t.Logf("STORE7377_PHASE case=%q phase=receive-down-file-result seconds=%.9f", t.Name(), received.Sub(insertEnd).Seconds())
	t.Logf("STORE7377_PHASE case=%q phase=down-file-until-observed-blocker seconds=%.9f", t.Name(), insertStart.Sub(downStart).Seconds())
	t.Logf("STORE7377_PHASE case=%q phase=down-file-total seconds=%.9f", t.Name(), downEnd.Sub(downStart).Seconds())
	if writeErr != nil {
		t.Fatalf("the switch exhausted another version writer's four-second lock budget: %v", writeErr)
	}
}

func TestTheSpecTriggersDownFileOutwaitsARoutineAutovacuum(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff)
	conn := connectForTest(t, ctx, store)
	var naptime string
	if err := conn.QueryRow(ctx, "show autovacuum_naptime").Scan(&naptime); err != nil {
		t.Fatal(err)
	}
	if naptime != "1s" {
		testdb.SkipOutsideCI(t, "autovacuum_naptime is %s: run this on a server that starts it with 1s, as store_autovacuum_test does", naptime)
	}
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Pilot book", "The Tyrrhenian portolan.")
	for _, statement := range []string{
		"alter table artifact_versions set (fillfactor = 10)",
		`insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, n, repeat('Soundings. ', 80) || 'The Dalmatian coast.', '[]'
			from artifacts, generate_series(2, 400) n where is_primary`,
		`alter table artifact_versions set (autovacuum_vacuum_insert_threshold = 0, autovacuum_vacuum_insert_scale_factor = 0,
			autovacuum_vacuum_cost_delay = 20, autovacuum_vacuum_cost_limit = 1)`,
		"select pg_stat_force_next_flush()",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	autovacuum := func() (pid int) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `select coalesce(max(v.pid), 0)
			from pg_stat_progress_vacuum v join pg_stat_activity a using (pid)
			where v.datname = current_database() and v.relid = 'artifact_versions'::regclass and a.backend_type = 'autovacuum worker'`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid
	}
	worker := testwait.Until(t, "an autovacuum of artifact_versions", func() (int, bool) {
		pid := autovacuum()
		return pid, pid != 0
	})
	text := readMigrationText(t, downCommitsInItsDo)
	impatient := strings.Replace(text, "'2s';\n  lock table", "'500ms';\n  lock table", 1)
	if impatient == text {
		t.Fatal("the switch does not set its lock_timeout where this test shortens it")
	}
	if err := runStatements(ctx, conn, impatient, psqlStops); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("beside an autovacuum, a switch that waits 500 ms answered %v, want lock timeout", err)
	}
	if now := autovacuum(); now != worker {
		t.Fatalf("autovacuum worker %d ended before the down file ran beside it; worker %d is there now", worker, now)
	}
	if err := runStatements(ctx, conn, text, psqlStops); err != nil {
		t.Fatalf("the down file did not get past an autovacuum: %v", err)
	}
	if !matchesIssue(t, ctx, store, key, "Dalmatian") || slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Error("the down file succeeded and left the issue out of date or the migration recorded")
	}
}

func TestTheSpecTriggersDownFileNamesTheIssueAWriterKeepsLocked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff)
	seedCoreWithADefaultAssignee(t, store)
	locked := seedIssueWithSpec(t, ctx, store, 1, "Pilot book", "The Tyrrhenian portolan.")
	free := seedIssueWithSpec(t, ctx, store, 2, "List of lights", "The Dalmatian coast.")
	writer := holdOwnerRow(t, store, IssueOwner(locked))
	conn := connectForTest(t, ctx, store)
	if _, err := conn.Exec(ctx, "set statement_timeout = '1s'"); err != nil {
		t.Fatal(err)
	}
	text := readMigrationText(t, downCommitsInItsDo)
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := runDownFile(bounded, conn, downCommitsInItsDo, text)
	if !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), locked) || strings.Contains(err.Error(), free) {
		t.Fatalf("the down file beside a writer of %s answered %v, want an error that names that issue alone", locked, err)
	}
	if !matchesIssue(t, ctx, store, free, "Dalmatian") {
		t.Error("the locked issue kept the down file from building the words of another")
	}
	if !slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Error("the down file removed the migration's row with an issue left out of date")
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runDownFile(ctx, conn, downCommitsInItsDo, text); err != nil {
		t.Fatalf("run the down file again once the writer ended: %v", err)
	}
	if !matchesIssue(t, ctx, store, locked, "Tyrrhenian") || slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Error("the second run did not finish the issue the first one left")
	}
}

func TestTheSpecTriggersDownFileWaitsLongerToCommitThanForAnIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Pilot book", "The Tyrrhenian portolan.")
	if _, err := store.Pool.Exec(ctx, `
		create function wait_at_commit() returns trigger language plpgsql as $body$
		begin
		  perform pg_advisory_xact_lock(736410);
		  return null;
		end $body$;
		create constraint trigger wait_at_commit after update of search on issues
		  deferrable initially deferred for each row execute function wait_at_commit()`); err != nil {
		t.Fatal(err)
	}
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(736410)"); err != nil {
		t.Fatal(err)
	}
	conn := connectForTest(t, ctx, store)
	ran := make(chan error, 1)
	text := readMigrationText(t, downCommitsInItsDo)
	go func() { ran <- runDownFile(ctx, conn, downCommitsInItsDo, text) }()
	testwait.UntilBeforeAnswer(t, "the repair's commit to wait for longer than the file waits for an issue", "the down file", ran, func() (bool, bool) {
		var waited bool
		if err := store.Pool.QueryRow(ctx, `select exists (select 1 from pg_locks
			where pid = $1 and not granted and clock_timestamp() - waitstart > interval '1 second')`,
			int32(conn.PgConn().PID())).Scan(&waited); err != nil {
			t.Fatal(err)
		}
		return waited, waited
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if !matchesIssue(t, ctx, store, key, "Tyrrhenian") || slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Fatal("the down file did not finish after its commit waited")
	}
}

func interceptSpecReads(t *testing.T, ctx context.Context, store *Store, before string) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `
		alter function issue_embedding_spec(text) rename to issue_embedding_spec_uninterrupted;
		create function issue_embedding_spec(p_issue_key text) returns text
		language plpgsql volatile as $body$
		begin
		  `+before+`
		  return issue_embedding_spec_uninterrupted(p_issue_key);
		end $body$`); err != nil {
		t.Fatal(err)
	}
}

func restoreSpecReads(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `
		drop function issue_embedding_spec(text);
		alter function issue_embedding_spec_uninterrupted(text) rename to issue_embedding_spec`); err != nil {
		t.Fatal(err)
	}
}

func TestTheSpecTriggersDownFileRepairsAnIssueItsWriterReleasesInTime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff)
	seedCoreWithADefaultAssignee(t, store)
	locked := seedIssueWithSpec(t, ctx, store, 1, "Pilot book", "The Tyrrhenian portolan.")
	free := seedIssueWithSpec(t, ctx, store, 2, "List of lights", "The Dalmatian coast.")
	interceptSpecReads(t, ctx, store, `if p_issue_key = 'CORE-2' then perform pg_advisory_xact_lock(736411); end if;`)
	writer := holdOwnerRow(t, store, IssueOwner(locked))
	gate, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := gate.Exec(ctx, "select pg_advisory_xact_lock(736411)"); err != nil {
		t.Fatal(err)
	}
	conn := connectForTest(t, ctx, store)
	ran := make(chan error, 1)
	text := readMigrationText(t, downCommitsInItsDo)
	go func() { ran <- runDownFile(ctx, conn, downCommitsInItsDo, text) }()
	if err, early := awaitBlockedBy(t, store, gate.Conn().PgConn().PID(), conn.PgConn().PID(), ran); early {
		t.Fatalf("the down file answered before it went on past the locked issue: %v", err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-ran; err != nil {
		t.Fatalf("the down file did not go back to the issue its writer released: %v", err)
	}
	if !matchesIssue(t, ctx, store, locked, "Tyrrhenian") || !matchesIssue(t, ctx, store, free, "Dalmatian") {
		t.Error("the down file succeeded and left an issue out of date")
	}
	if slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Error("the down file succeeded and left the migration recorded")
	}
}

func TestTheSpecTriggersDownFileFailsForAnIssueThatGoesStaleBehindIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff)
	seedCoreWithADefaultAssignee(t, store)
	passed := seedIssueWithSpec(t, ctx, store, 1, "Pilot book", "The Tyrrhenian portolan.")
	next := seedIssueWithSpec(t, ctx, store, 2, "List of lights", "The Dalmatian coast.")
	interceptSpecReads(t, ctx, store, `
		  if p_issue_key = 'CORE-2' then
		    update issues set search = ''::tsvector where key = 'CORE-1' and search <> ''::tsvector;
		  end if;`)
	conn := connectForTest(t, ctx, store)
	text := readMigrationText(t, downCommitsInItsDo)
	err := runDownFile(ctx, conn, downCommitsInItsDo, text)
	if !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), passed) || strings.Contains(err.Error(), next) {
		t.Fatalf("the down file with %s stale again behind it answered %v, want an error that names that issue alone", passed, err)
	}
	if !slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Fatal("the down file removed the migration's row with an issue left out of date")
	}
	restoreSpecReads(t, ctx, store)
	if err := runDownFile(ctx, conn, downCommitsInItsDo, text); err != nil {
		t.Fatalf("run the down file again: %v", err)
	}
	if !matchesIssue(t, ctx, store, passed, "Tyrrhenian") || slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Fatal("the second run did not finish the issue the first one left")
	}
}

func TestTheSpecTriggersDownFileResumesAfterARepairCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	first := seedIssueWithSpec(t, ctx, store, 1, "Pilot book", "The Tyrrhenian portolan.")
	second := seedIssueWithSpec(t, ctx, store, 2, "List of lights", "The Dalmatian coast.")
	interceptSpecReads(t, ctx, store, `if p_issue_key = 'CORE-2' then raise exception 'repair interrupted at the second issue'; end if;`)
	name := strings.TrimSuffix(downCommitsInItsDo, ".down.sql")
	if err := runDownScript(t, store, name, psqlGoesOn); !ReadSQLState(err).Is(pgerrcode.RaiseException) {
		t.Fatalf("interrupted repair answered %v, want the second issue's failure", err)
	}
	if !matchesIssue(t, ctx, store, first, "Tyrrhenian") {
		t.Fatal("the completed issue repair was not committed before the next issue")
	}
	if matchesIssue(t, ctx, store, second, "Dalmatian") || !slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Fatal("the incomplete repair wrote its unvisited issue or removed the migration row")
	}
	restoreSpecReads(t, ctx, store)
	if err := runDownScript(t, store, name, psqlStops); err != nil {
		t.Fatalf("resume after an issue repair: %v", err)
	}
	if !matchesIssue(t, ctx, store, second, "Dalmatian") || slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Fatal("the resumed repair did not finish")
	}
}

func TestTheSpecTriggersDownFileInvalidatesAnInsertsPreparedNoOp(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Pilot book", "The lee shore.")
	conn := connectForTest(t, ctx, store)
	if _, err := conn.Prepare(ctx, "write_spec", `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, $2::integer, $3::text, '[]' from artifacts where issue_key = $1 and is_primary`); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select 1 from artifact_versions v join artifacts a on a.id = v.artifact_id
		where a.issue_key = $1`, key); err != nil {
		t.Fatal(err)
	}
	const version, text = 2, "Soundings off the Dalmatian coast."
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := savepoint.Exec(ctx, "write_spec", key, version, text); err != nil {
		t.Fatal(err)
	}
	var built bool
	if err := savepoint.QueryRow(ctx, `select search @@ websearch_to_tsquery('english', 'Dalmatian') from issues where key = $1`, key).Scan(&built); err != nil || built {
		t.Fatalf("the prepared insert built the issue's words before the switch: %t, %v", built, err)
	}
	if err := savepoint.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := runDownScript(t, store, strings.TrimSuffix(downCommitsInItsDo, ".down.sql"), psqlStops); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "write_spec", key, version, text); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !matchesIssue(t, ctx, store, key, "Dalmatian") {
		t.Fatal("the transaction's prepared insert kept using the no-op after the switch")
	}
}

func TestAMultiVersionInsertReVectorsItsIssueOnce(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, setup, versions string
		want, wantAfter       int
	}{
		{"eight versions with markdown", "", `
			select a.id, n, case when n = 9 then 'The rhumb lines of the Tyrrhenian portolan.' else 'Draft ' || n || '.' end, null, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 8, 1},
		{"seven versions with markdown under an image", "", `
			select a.id, n, case when n < 9 then 'Draft ' || n || ' of the Tyrrhenian portolan.' end, case when n = 9 then 'image/png' end, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 7, 1},
		{"a version below the latest the document holds", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 3, 'Version three of the Tyrrhenian portolan.', '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, `
			select a.id, 2, 'Version two.', null, '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			insert := func(t *testing.T, version int) (vector string, reVectors int) {
				t.Helper()
				store := openMigratedTestStore(t, version)
				phase := time.Now()
				defer func() { storeTemplatePhase(t, fmt.Sprintf("seed-insert-and-compare-%d", version), phase) }()
				seedCoreWithADefaultAssignee(t, store)
				key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", "Nothing of note.\n")
				if test.setup != "" {
					if _, err := store.Pool.Exec(ctx, test.setup, key); err != nil {
						t.Fatalf("write the version the insert lands below: %v", err)
					}
				}
				var queued int
				count := `select count(*) from search_term_queue where kind = 'issue' and issue_key = $1`
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&queued); err != nil {
					t.Fatalf("count the issue's queued re-vectors: %v", err)
				}
				if _, err := store.Pool.Exec(ctx,
					`insert into artifact_versions (artifact_id, number, markdown, mime, authors)`+test.versions, key); err != nil {
					t.Fatalf("insert the versions in one statement: %v", err)
				}
				var after int
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&after); err != nil {
					t.Fatalf("count the issue's queued re-vectors: %v", err)
				}
				var current bool
				if err := store.Pool.QueryRow(ctx, `
					select search::text, search = issue_search_vector(key, title, issue_embedding_spec(key))
					from issues where key = $1`, key).Scan(&vector, &current); err != nil {
					t.Fatalf("read the issue's vector: %v", err)
				}
				if !current {
					t.Errorf("the issue's vector %s is not the one its latest version gives", vector)
				}
				return vector, after - queued
			}
			before, beforeCount := insert(t, issuesSearchLatest-1)
			after, afterCount := insert(t, issuesSearchSpecTriggerOff-1)
			if beforeCount != test.want {
				t.Errorf("before 20261124034909 the insert re-vectored the issue %d times, want %d, one for each version with markdown: the count this test reads does not count what it means to", beforeCount, test.want)
			}
			if afterCount != test.wantAfter {
				t.Errorf("the insert re-vectored the issue %d times, want %d", afterCount, test.wantAfter)
			}
			if after != before {
				t.Errorf("the issue's vector after the insert is\n%s\nwant the one the schema before 20261124034909 wrote,\n%s", after, before)
			}
		})
	}
}

func countEmbeddingsEnqueues(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `
		create table embedding_enqueues (kind text not null, id text not null);
		alter function embeddings_enqueue(text, text, text) rename to embeddings_enqueue_uncounted;
		create function embeddings_enqueue(p_kind text, p_id text, p_text text) returns void
		language plpgsql as $$
		begin
		  insert into embedding_enqueues (kind, id) values (p_kind, p_id);
		  perform embeddings_enqueue_uncounted(p_kind, p_id, p_text);
		end $$`); err != nil {
		t.Fatalf("count the calls of embeddings_enqueue: %v", err)
	}
}

func TestTheEnqueueOnceMigrationEnqueuesAMultiVersionInsertOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := openMigratedTestStore(t, embeddingsEnqueueLatest-1)
	after := openMigratedTestStore(t, latestVersion)
	for _, store := range []*Store{before, after} {
		seedCoreWithADefaultAssignee(t, store)
		countEmbeddingsEnqueues(t, ctx, store)
	}

	type embedding struct{ text, hash string }
	for i, test := range []struct {
		name, setup, versions string
		want, wantAfter       int
	}{
		{"eight versions with markdown", "", `
			select a.id, n, case when n = 9 then 'The rhumb lines of the Tyrrhenian portolan.' else 'Draft ' || n || '.' end, null, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 8, 1},
		{"seven versions with markdown under an image", "", `
			select a.id, n, case when n < 9 then 'Draft ' || n || ' of the Tyrrhenian portolan.' end, case when n = 9 then 'image/png' end, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 8, 1},
		{"a version below the latest the document holds", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 3, 'Version three of the Tyrrhenian portolan.', '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, `
			select a.id, 2, 'Version two.', null, '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			insert := func(t *testing.T, store *Store) (row embedding, enqueues int) {
				t.Helper()
				key := seedIssueWithSpec(t, ctx, store, i+1, "Tide tables for the equinox", "Nothing of note.\n")
				if test.setup != "" {
					if _, err := store.Pool.Exec(ctx, test.setup, key); err != nil {
						t.Fatalf("write the version the insert lands below: %v", err)
					}
				}
				count := `select count(*) from embedding_enqueues where kind = 'issue' and id = $1`
				var queued int
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&queued); err != nil {
					t.Fatalf("count the issue's enqueues: %v", err)
				}
				if _, err := store.Pool.Exec(ctx,
					`insert into artifact_versions (artifact_id, number, markdown, mime, authors)`+test.versions, key); err != nil {
					t.Fatalf("insert the versions in one statement: %v", err)
				}
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&enqueues); err != nil {
					t.Fatalf("count the issue's enqueues: %v", err)
				}
				var current bool
				if err := store.Pool.QueryRow(ctx, `
					select e.text_snapshot, e.content_hash, e.text_snapshot = issue_embedding_text(i.title, issue_embedding_spec(i.key))
					from embeddings e join issues i on i.key = e.id
					where e.kind = 'issue' and e.id = $1`, key).Scan(&row.text, &row.hash, &current); err != nil {
					t.Fatalf("read the issue's embeddings row: %v", err)
				}
				if !current {
					t.Errorf("the issue's embedding text %q is not the one its latest version gives", row.text)
				}
				return row, enqueues - queued
			}
			beforeRow, beforeCount := insert(t, before)
			afterRow, afterCount := insert(t, after)
			if beforeCount != test.want {
				t.Errorf("before 20261128062654 the insert enqueued the issue %d times, want %d, one for each version: the count this test reads does not count what it means to", beforeCount, test.want)
			}
			if afterCount != test.wantAfter {
				t.Errorf("the insert enqueued the issue %d times, want %d", afterCount, test.wantAfter)
			}
			if afterRow != beforeRow {
				t.Errorf("the issue's embeddings row after the insert is\n%+v\nwant the one the schema before 20261128062654 left,\n%+v", afterRow, beforeRow)
			}
		})
	}
}
