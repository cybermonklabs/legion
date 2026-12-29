package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	planBindingBaselineVersion      = 20261223055711
	planBindingBaselineChecksum     = "3e01a9dffbfb16abd9eba85877a73befc4fec17619cb114a094a0ad5e75cc9b0"
	planBindingPreOriginal          = 20261225214125
	planBindingMigrationVersion     = 20261225215433
	planBindingMigrationName        = "20261225215433_search_omit_plan_bindings.up.sql"
	planBindingLegacyChecksum       = "9f883bad60915d86bc281102fd6ba5761eb5a482e88de0c8c3d4419665472d80"
	planBindingForwardMigration     = 20261229061041
	planBindingForwardMigrationName = "20261229061041_search_plan_values_before_asks.up.sql"
	planBindingForwardChecksum      = "3750cdcad1bacdc61f2921f55452e72ac2a1f9ec56bb239effe1c122efdf2e02"
	planBindingCursorMigration      = 20261229061454
)

func originalPlanBindingMigration(t *testing.T) pgmigrate.Migration {
	t.Helper()
	sql, err := os.ReadFile("testdata/20261225215433_search_omit_plan_bindings.original.sql")
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := pgmigrate.Load(fstest.MapFS{planBindingMigrationName: {Data: sql}}, ".")
	if err != nil || len(migrations) != 1 {
		t.Fatalf("read the shipped original search migration: found %d, %v", len(migrations), err)
	}
	original := migrations[0]
	if original.Version != planBindingMigrationVersion || original.Checksum != planBindingLegacyChecksum {
		t.Fatalf("shipped original migration is %d with checksum %s", original.Version, original.Checksum)
	}
	return original
}

func planBindingMigrationsWithOriginal(t *testing.T) []pgmigrate.Migration {
	t.Helper()
	migrations, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	historical := slices.Clone(migrations)
	for i, migration := range historical {
		if migration.Version == planBindingMigrationVersion {
			historical[i] = originalPlanBindingMigration(t)
			return historical
		}
	}
	t.Fatal("embedded migration set lacks the plan binding installer")
	return nil
}

func planBindingLockEdit(t *testing.T, original pgmigrate.Migration) pgmigrate.Migration {
	t.Helper()
	edited := original
	edited.SQL = strings.Replace(original.SQL, "lock table public.artifact_versions in share row exclusive mode;\n", "", 1)
	if edited.SQL == original.SQL {
		t.Fatal("the exact original has no lock statement for the edit control")
	}
	edited.Checksum = pgmigrate.Checksum([]byte(edited.SQL))
	return edited
}

func TestSearchPlanBindingsAreRemovedFromStoredLexicalInputs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openEmptyTestStore(t)
	baselineRuns := 0
	db.beforeBaseline = func(context.Context) error {
		baselineRuns++
		return nil
	}
	if err := db.MigrateThrough(ctx, planBindingBaselineVersion); err != nil || baselineRuns != 1 {
		t.Fatalf("run the stock baseline from an empty database: runs=%d, %v", baselineRuns, err)
	}
	var baselineChecksum string
	var originalRecorded bool
	if err := db.Pool.QueryRow(ctx, `select checksum,
		exists (select from schema_migrations where version = $2)
		from schema_migrations where version = $1`, planBindingBaselineVersion, planBindingMigrationVersion).
		Scan(&baselineChecksum, &originalRecorded); err != nil || baselineChecksum != planBindingBaselineChecksum || originalRecorded {
		t.Fatalf("the merged baseline has the wrong identity or covered the original: %q, %t, %v", baselineChecksum, originalRecorded, err)
	}
	original := originalPlanBindingMigration(t)
	originalRuns := 0
	db.beforeStep = func(_ context.Context, migration pgmigrate.Migration) error {
		if migration.RecordedIdentity() == original.Identity() && migration.AppliedChecksum() == original.Checksum {
			originalRuns++
		}
		return nil
	}
	if err := db.MigrateThrough(ctx, planBindingPreOriginal); err != nil {
		t.Fatal(err)
	}
	applied, err := db.applyPending(ctx, planBindingMigrationsWithOriginal(t), func(version int) bool {
		return version == planBindingMigrationVersion
	})
	if err != nil || !slices.Equal(applied, []int{planBindingMigrationVersion}) || originalRuns != 1 || baselineRuns != 1 {
		t.Fatalf("run the exact original after the merged baseline: applied=%v original=%d baseline=%d, %v", applied, originalRuns, baselineRuns, err)
	}
	t.Logf("cold history ran baseline %d with checksum %s and then the original %d", planBindingBaselineVersion,
		baselineChecksum, planBindingMigrationVersion)
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Existing task plan")
	document := seedSearchItemsRow(t, db, "primary plan", `insert into artifacts
		(issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'SRCH', 'plan', 'plan.md', 'doc', true, $2) returning id::text`, issue, searchItemsAlice)
	const dependencyWord = "umbraflint"
	const childStem = "hushkey"
	const prose = "Search the cinnabar compass."
	const markdown = ":::plan_task{#build needs=\"dispatch://PRIV-1/artifact/plan-md#b-umbraflint\" owner=\"literal issue=\" issue=\"dispatch://HUSHKEY-2\" role=\"implementer\"}\n" + prose + "\n:::\n"
	const literalAskBeforePlan = "The literal :::ask{ appears in prose.\n"
	seedSearchItemsVersion(t, db, document, 1, literalAskBeforePlan+markdown)
	seedSearchItemsVersion(t, db, document, 2, "A later revision.\n\n"+literalAskBeforePlan+markdown)
	sum := sha256.Sum256([]byte(literalAskBeforePlan + markdown))
	seedSearchItemsExec(t, db, "compact first version", `
		with form as (
		  insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
		  select id, 2, 2, $2::jsonb, $3, $4 from artifact_versions where artifact_id = $1 and number = 1
		  on conflict (version_id) do update set text_form = 2, delta_base = 2, delta = excluded.delta,
		    text_sha256 = excluded.text_sha256, text_length = excluded.text_length
		  returning version_id
		)
		update artifact_versions v set markdown = null from form where v.id = form.version_id`,
		document, string(versions.Encode("A later revision.\n\n"+literalAskBeforePlan+markdown, literalAskBeforePlan+markdown)),
		sum[:], len(literalAskBeforePlan+markdown))
	stale := seedSearchItemsRow(t, db, "plan awaiting an index refresh", `insert into artifacts
		(issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'SRCH', 'stale', 'stale.md', 'doc', $2) returning id::text`, issue, searchItemsAlice)
	seedSearchItemsVersion(t, db, stale, 1, literalAskBeforePlan+markdown)
	clean := seedSearchItemsRow(t, db, "unaffected document", `insert into artifacts
		(issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'SRCH', 'unaffected', 'unaffected.md', 'doc', $2) returning id::text`, issue, searchItemsAlice)
	seedSearchItemsVersion(t, db, clean, 1, "The untouched tourmaline document.")
	drainSearchItems(t, db)
	cleanWrites := func() string {
		t.Helper()
		var written string
		if err := db.Pool.QueryRow(ctx, `select concat_ws('/', v.xmin, d.xmin, s.xmin)
			from artifact_versions v join document_search d using (artifact_id, number)
			join search_items s on s.kind = 'document' and s.id = d.artifact_id::text
			where v.artifact_id = $1`, clean).Scan(&written); err != nil {
			t.Fatal(err)
		}
		return written
	}
	unaffected := cleanWrites()
	seedSearchItemsVersion(t, db, stale, 2, "The newest revision has no binding. Search larch needles.")
	checkStale := func(before bool) {
		t.Helper()
		var version int
		var indexed, vector string
		if err := db.Pool.QueryRow(ctx, `select d.number, s.text, s.search::text
			from document_search d join search_items s on s.kind = 'document' and s.id = d.artifact_id::text
			where d.artifact_id = $1::uuid`, stale).Scan(&version, &indexed, &vector); err != nil {
			t.Fatal(err)
		}
		if version != 2 || strings.Contains(indexed, dependencyWord) != before ||
			strings.Contains(vector, dependencyWord) != before || strings.Contains(indexed, "larch") == before ||
			strings.Contains(vector, "larch") == before {
			t.Errorf("queued new revision (before rebuild=%t) left the old shared search text or vector: version=%d text=%q search=%q",
				before, version, indexed, vector)
		}
	}
	checkStale(true)
	seedSearchItemsExec(t, db, "whole and compact historical issue rows", `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
		select 'issue', i.key, i.key, i.project_key, v.number, v.number, v.created_at, i.title, 'event', v.artifact_id, v.number,
		       ts_filter(i.search, '{a}') || case when v.number = 1 then strip(v.search) else setweight(v.search, 'C') end
		from issues i, artifact_versions v where i.key = $1 and v.artifact_id = $2::uuid`, issue, document)
	seedSearchItemsExec(t, db, "historical fill cursor", `insert into search_text_versions_fill (id, event_id, rules)
		values (1, 0, 1) on conflict do nothing`)
	seedSearchItemsExec(t, db, "compact historical issue mark", `
		insert into search_text_versions_spec (id, event_seq, spec_vector, spec_vector_bytes, fill_token)
		select $1::text, 1, 'version', pg_column_size(v.search), f.token
		from artifact_versions v, search_text_versions_fill f where v.artifact_id = $2 and v.number = 1 and f.id = 1`, issue, document)

	assertInputs := func(phase string, bindings bool, versions int) {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `
			select 'artifact_versions/' || number, search::text from artifact_versions where artifact_id = $1::uuid
			union all select 'document_search', search::text from document_search where artifact_id = $1::uuid
			union all select 'issues', search::text from issues where key = $2
			union all select 'search_items/' || kind || '/text', text from search_items
				where (kind, id) in (('document', $1::text), ('issue', $2))
			union all select 'search_items/' || kind || '/vector', search::text from search_items
				where (kind, id) in (('document', $1::text), ('issue', $2))
			union all select 'search_text_versions/' || event_seq, search::text from search_text_versions
				where kind = 'issue' and id = $2`, document, issue)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		seen := make(map[string]bool)
		for rows.Next() {
			var location, value string
			if err := rows.Scan(&location, &value); err != nil {
				t.Fatal(err)
			}
			if seen[location] {
				t.Fatalf("%s: duplicate %s", phase, location)
			}
			seen[location] = true
			lower := strings.ToLower(value)
			t.Logf("%s %s: cinnabar=%t hushkey=%t umbraflint=%t", phase, location,
				strings.Contains(lower, "cinnabar"), strings.Contains(lower, childStem), strings.Contains(lower, dependencyWord))
			if !strings.Contains(lower, "cinnabar") || strings.Contains(lower, dependencyWord) != bindings ||
				strings.Contains(lower, childStem) != bindings {
				t.Errorf("%s: %s has wrong plan binding or prose lexemes: %s", phase, location, value)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(seen) != versions+8 {
			t.Fatalf("%s: checked %d representations, want %d: %v", phase, len(seen), versions+8, seen)
		}
	}
	assertInputs("old corpus", true, 2)
	if t.Failed() {
		t.FailNow()
	}
	applied, err = db.MigrateVersions(ctx, nil, []int{planBindingMigrationVersion, planBindingForwardMigration, planBindingCursorMigration})
	if err != nil || !slices.Equal(applied, []int{planBindingForwardMigration, planBindingCursorMigration}) || originalRuns != 1 {
		t.Fatalf("stage the forward migrations without replaying the original: applied=%v original=%d, %v", applied, originalRuns, err)
	}
	var checksum, appliedChecksum string
	if err := db.Pool.QueryRow(ctx, `select checksum, applied_checksum from schema_migrations
		where version = $1 and name = $2`, planBindingMigrationVersion, planBindingMigrationName).
		Scan(&checksum, &appliedChecksum); err != nil || checksum != planBindingLegacyChecksum || appliedChecksum != planBindingLegacyChecksum {
		t.Fatalf("the baseline history changed the original's registry identity: %q, %q, %v", checksum, appliedChecksum, err)
	}
	assertInputs("omitted-backfill control after migration", true, 2)
	checkStale(true)
	if t.Failed() {
		t.FailNow()
	}
	oldHistory, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer oldHistory.Rollback(ctx)
	if _, err := oldHistory.Exec(ctx, `update search_text_versions set search = search
		where kind = 'issue' and id = $1 and event_seq = 1`, issue); err != nil {
		t.Fatal(err)
	}
	if busy, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 1); !planBindingLockBusy(err) || busy.phase != "fence" {
		t.Fatalf("cutover passed an open historical writer: %+v, %v", busy, err)
	}
	if err := oldHistory.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	fence, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 1)
	if err != nil || fence.next != "current" {
		t.Fatalf("fence gave %+v, %v", fence, err)
	}
	first, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 1)
	if err != nil || first.phase != "current" || first.rows != 1 {
		t.Fatalf("first batch gave %+v, %v", first, err)
	}
	var committed string
	if err := db.Pool.QueryRow(ctx, `select after_key from plan_binding_search_backfill`).Scan(&committed); err != nil || committed == "" {
		t.Fatalf("first committed position = %q, %v", committed, err)
	}
	seedSearchItemsExec(t, db, "pause the pass", `update plan_binding_search_backfill set paused = true`)
	if err := db.RebuildPlanBindingSearch(ctx); err == nil || !strings.Contains(err.Error(), "is paused") {
		t.Fatalf("a paused pass returned %v", err)
	}
	var pausedAt string
	if err := db.Pool.QueryRow(ctx, `select after_key from plan_binding_search_backfill`).Scan(&pausedAt); err != nil || pausedAt != committed {
		t.Fatalf("paused position = %q, want %q: %v", pausedAt, committed, err)
	}
	seedSearchItemsExec(t, db, "resume the pass", `update plan_binding_search_backfill set paused = false`)
	current, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 20)
	if err != nil || current.next != "history" {
		t.Fatalf("finish the resumed current pass: %+v, %v", current, err)
	}
	history, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 20)
	if err != nil || history.phase != "history" || history.next != "versions" {
		t.Fatalf("the history pass must run before changing its version vectors: %+v, %v", history, err)
	}
	var historical, version string
	var marked bool
	if err := db.Pool.QueryRow(ctx, `select h.search::text, v.search::text,
		exists (select from search_text_versions_spec s where (s.id, s.event_seq) = (h.id, h.event_seq))
		from search_text_versions h join artifact_versions v on (v.artifact_id, v.number) = (h.spec_artifact_id, h.spec_version)
		where h.kind = 'issue' and h.id = $1 and h.event_seq = 1`, issue).Scan(&historical, &version, &marked); err != nil ||
		marked || strings.Contains(historical, dependencyWord) || !strings.Contains(version, dependencyWord) {
		t.Fatalf("compact row changed out of order: history=%q version=%q marked=%t, %v", historical, version, marked, err)
	}
	if err := db.RebuildPlanBindingSearch(ctx); err != nil {
		t.Fatal(err)
	}
	var done bool
	if err := db.Pool.QueryRow(ctx, `select phase = 'done' and after_key is null and after_seq = 0
		from plan_binding_search_backfill where singleton`).Scan(&done); err != nil || !done {
		t.Fatalf("read the committed completion row: done=%t %v", done, err)
	}
	t.Log("durable cursor reached done with an empty key and zero sequence")
	assertInputs("after backfill before queue drain", false, 2)
	checkStale(false)
	drainSearchItems(t, db)
	assertInputs("after queue drain", false, 2)
	if err := db.RebuildPlanBindingSearch(ctx); err != nil {
		t.Fatal(err)
	}
	if after := cleanWrites(); after != unaffected {
		t.Fatalf("the pass rewrote the unaffected document's rows: %s became %s", unaffected, after)
	}

	var stored string
	var compact bool
	if err := db.Pool.QueryRow(ctx, `select artifact_version_text(v.artifact_id, v.number), v.markdown is null
		from artifact_versions v where artifact_id = $1::uuid and number = 1`, document).Scan(&stored, &compact); err != nil ||
		stored != literalAskBeforePlan+markdown || !compact {
		t.Fatalf("backfill changed the stored compact document: compact=%t %v", compact, err)
	}
	seedSearchItemsVersion(t, db, document, 3, ":::ask{#question}\nOmit calcedony.\n:::\nFuture revision.\n\n"+markdown)
	drainSearchItems(t, db)
	assertInputs("after a future write", false, 3)
	var text string
	if err := db.Pool.QueryRow(ctx, `select text from search_items where kind = 'document' and id = $1`, document).Scan(&text); err != nil ||
		strings.Contains(text, "calcedony") || !strings.Contains(text, "cinnabar") {
		t.Fatalf("a real ask and the following plan produced the wrong search text: %q, %v", text, err)
	}
}

func TestPlanBindingScanLetsDocumentSaveAndHeartbeatCommit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	db := openMigratedTestStore(t, planBindingPreOriginal)
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Existing task plan")
	document := seedSearchItemsRow(t, db, "document", `insert into artifacts
		(issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'SRCH', 'plan', 'plan.md', 'doc', true, $2) returning id::text`, issue, searchItemsAlice)
	seedSearchItemsVersion(t, db, document, 1, ":::plan_task{#build needs=\"dispatch://OLD-1\"}\nCinnabar held scan.\n:::\n")
	drainSearchItems(t, db)
	instance := seedSearchItemsRow(t, db, "previous process", `insert into server_processes
		(instance, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', $1, '2000-01-01') returning instance::text`, OwnerLockProtocol)
	sideDocument := seedSearchItemsRow(t, db, "older writer's document", `insert into artifacts
		(issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'SRCH', 'older-writer', 'older-writer.md', 'doc', $2) returning id::text`, issue, searchItemsAlice)
	oldWriter, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer oldWriter.Rollback(ctx)
	writeStarted := time.Now()
	if _, err := oldWriter.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, 'Saved by the earlier writer.', '[]')`, sideDocument); err != nil {
		t.Fatal(err)
	}
	if tag, err := oldWriter.Exec(ctx, `update server_processes set heartbeat_at = clock_timestamp() where instance = $1`, instance); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write older heartbeat before installation: %v, %v", tag, err)
	}

	original := originalPlanBindingMigration(t)
	legacy, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Rollback(context.WithoutCancel(ctx))
	legacyPID, writerPID := legacy.Conn().PgConn().PID(), oldWriter.Conn().PgConn().PID()
	legacyCtx, cancelLegacy := context.WithCancel(ctx)
	lockResult := make(chan error, 1)
	lockDone := make(chan struct{})
	go func() {
		defer close(lockDone)
		_, err := legacy.Exec(legacyCtx, original.SQL)
		lockResult <- err
	}()
	defer func() {
		cancelLegacy()
		<-lockDone
	}()
	testwait.Until(t, "the exact original to wait for artifact_versions behind the previous writer", func() (bool, bool) {
		select {
		case err := <-lockResult:
			t.Fatalf("the original returned before the table lock was observed: %v", err)
		default:
		}
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select exists (
			select from pg_locks where pid = $1 and relation = 'public.artifact_versions'::regclass
			and mode = 'ShareRowExclusiveLock' and not granted and $2::integer = any(pg_blocking_pids(pid)))`,
			legacyPID, writerPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	err = testwait.Receive(t, "the exact original's lock timeout", lockResult)
	var lockError *pgconn.PgError
	if !errors.As(err, &lockError) || lockError.Code != "55P03" {
		t.Fatalf("the exact original did not time out behind the held version writer: %v", err)
	}
	if err := legacy.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("the unmodified original timed out behind the held artifact_versions writer: %v", lockError)

	originalPlanned, letOriginalContinue := make(chan struct{}), make(chan struct{})
	replayCtx, cancelReplay := context.WithTimeout(ctx, 10*time.Second)
	replayDone := make(chan struct{})
	type migrationResult struct {
		applied []int
		err     error
	}
	replayResult := make(chan migrationResult, 1)
	db.beforeStep = func(ctx context.Context, migration pgmigrate.Migration) error {
		if migration.Version != planBindingMigrationVersion {
			return nil
		}
		close(originalPlanned)
		select {
		case <-letOriginalContinue:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	go func() {
		defer close(replayDone)
		applied, err := db.applyPending(replayCtx, []pgmigrate.Migration{original}, pgmigrate.Through(planBindingMigrationVersion))
		replayResult <- migrationResult{applied, err}
	}()
	defer func() {
		cancelReplay()
		<-replayDone
	}()
	testwait.Receive(t, "the original-only runner to choose the pending version", originalPlanned)

	installStarted := time.Now()
	installCtx, cancelInstall := context.WithTimeout(ctx, 5*time.Second)
	defer cancelInstall()
	applied, err := db.MigrateVersions(installCtx, nil, []int{planBindingMigrationVersion, planBindingForwardMigration})
	if err != nil || !slices.Equal(applied, []int{planBindingForwardMigration}) {
		t.Fatalf("the forward installer did not supersede the pending rebuild beside the previous writer: %v, %v", applied, err)
	}
	close(letOriginalContinue)
	result := testwait.Receive(t, "the original-only runner to see the committed forward installer", replayResult)
	if result.err != nil || len(result.applied) != 0 {
		t.Fatalf("an earlier plan replayed the original after the forward installer committed: %v, %v", result.applied, result.err)
	}
	var normalized string
	if err := db.Pool.QueryRow(installCtx, `select public.search_document_text($1)`,
		"Literal :::ask{ in prose.\n\n[^footnote]: :::plan_task{#build needs=\"dispatch://OLD-1#umbraflint\"}\nCinnabar compass.\n:::\n").
		Scan(&normalized); err != nil || !strings.Contains(strings.ToLower(normalized), "cinnabar") || strings.Contains(normalized, "umbraflint") {
		t.Fatalf("the forward migration did not install working search functions before the cursor: %q, %v", normalized, err)
	}
	if applied, err := db.MigrateVersions(installCtx, nil, []int{planBindingCursorMigration}); err != nil ||
		!slices.Equal(applied, []int{planBindingCursorMigration}) {
		t.Fatalf("the cursor installation could not get through the previous writer: %v, %v", applied, err)
	}
	cancelInstall()
	t.Logf("stock installer committed the forward functions and cursor in %s beside the open previous-schema writer", time.Since(installStarted))
	requirePlanBindingForwardWithoutOriginal(t, ctx, db)
	if blocked, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 1); blocked.phase != "fence" || !planBindingLockBusy(err) {
		t.Fatalf("the later fence crossed the previous writer: %+v, %v", blocked, err)
	}
	if err := oldWriter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("held earlier document and heartbeat committed after installation, open for %s", time.Since(writeStarted))
	if _, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 1); err != nil {
		t.Fatal(err)
	}

	seedSearchItemsExec(t, db, "hold just a marked source's normalization", `
		do $do$ begin
		  execute replace(pg_get_functiondef('public.search_without_plan_bindings(text)'::regprocedure),
		    'FUNCTION public.search_without_plan_bindings(', 'FUNCTION public.plan_binding_test_normalizer(');
		end $do$;
		create or replace function public.search_without_plan_bindings(markdown text) returns text
		language plpgsql immutable strict as $function$
		begin
		  if strpos(markdown, 'Cinnabar held scan') > 0 then
		    perform pg_advisory_xact_lock(119810, 991);
		  end if;
		  return public.plan_binding_test_normalizer(markdown);
		end $function$`)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var holderPID int
	if err := holder.QueryRow(ctx, `select pg_backend_pid() from pg_advisory_xact_lock(119810, 991)`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	scanStarted := time.Now()
	go func() {
		_, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 20)
		finished <- err
	}()
	waiting := testwait.Until(t, "the backfill's Markdown scan to reach the held normalizer", func() (int, bool) {
		select {
		case err := <-finished:
			t.Fatalf("scan finished before it reached the held normalizer: %v", err)
		default:
		}
		var pid int
		err := db.Pool.QueryRow(ctx, `select pid from pg_stat_activity where datname = current_database()
			and query like '%with page as materialized%' and $1::integer = any(pg_blocking_pids(pid))`, holderPID).Scan(&pid)
		if err == pgx.ErrNoRows {
			return 0, false
		}
		if err != nil {
			t.Fatal(err)
		}
		return pid, true
	})
	t.Logf("scan backend %d reached the held normalizer after %s", waiting, time.Since(scanStarted))
	var blockingLocks bool
	if err := db.Pool.QueryRow(ctx, `select exists (
		select from pg_locks where pid = $1::integer and granted and (
		  (locktype = 'relation' and relation in ('artifact_versions'::regclass, 'search_items'::regclass, 'server_processes'::regclass)
		   and mode <> 'AccessShareLock')
		  or (locktype = 'advisory' and classid = hashtext('dispatch-search-items')::oid and objid = 0)))`, waiting).
		Scan(&blockingLocks); err != nil || blockingLocks {
		t.Fatalf("scan backend %d held a write-blocking lock: %t, %v", waiting, blockingLocks, err)
	}
	writeCtx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	saveStarted := time.Now()
	if _, err := db.Pool.Exec(writeCtx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, 'A new lupine draft.', '[]')`, document); err != nil {
		t.Fatalf("save while the scan is held: %v", err)
	}
	t.Logf("newer document version committed during the held scan in %s", time.Since(saveStarted))
	heartbeatStarted := time.Now()
	if tag, err := db.Pool.Exec(writeCtx, `update server_processes set heartbeat_at = clock_timestamp() where instance = $1`, instance); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("older heartbeat while the scan is held: %v, %v", tag, err)
	}
	t.Logf("previous-schema heartbeat committed during the held scan in %s", time.Since(heartbeatStarted))
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	var number int
	var vector string
	if err := db.Pool.QueryRow(ctx, `select number, search::text from document_search where artifact_id = $1`, document).Scan(&number, &vector); err != nil ||
		number != 2 || !strings.Contains(vector, "lupin") || strings.Contains(vector, "cinnabar") {
		t.Fatalf("the stale batch overwrote the latest document/its vector: %d %q %v", number, vector, err)
	}
	if err := db.RebuildPlanBindingSearch(ctx); err != nil {
		t.Fatal(err)
	}
	drainSearchItems(t, db)
	var text string
	if err := db.Pool.QueryRow(ctx, `select text from search_items where kind = 'document' and id = $1`, document).Scan(&text); err != nil ||
		!strings.Contains(text, "lupine") || strings.Contains(text, "cinnabar") {
		t.Fatalf("wrong shared search projection after the save: %q %v", text, err)
	}
}

func TestPlanBindingMigrationAcceptsCompletedOriginalWithoutReplayingIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openEmptyTestStore(t)
	var ordinaryPrefix []int
	for _, migration := range shippedMigrations(t) {
		if migration.Version <= planBindingPreOriginal && migration.Baseline == nil {
			ordinaryPrefix = append(ordinaryPrefix, migration.Version)
		}
	}
	applied, err := db.MigrateVersions(ctx, nil, ordinaryPrefix)
	if len(ordinaryPrefix) == 0 || err != nil || !slices.Equal(applied, ordinaryPrefix) {
		t.Fatalf("run the ordinary prefix without a baseline: applied=%d, want %d, %v", len(applied), len(ordinaryPrefix), err)
	}
	t.Logf("ordinary history committed %d migrations without any baseline", len(applied))
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Existing task plan")
	document := seedSearchItemsRow(t, db, "document", `insert into artifacts
		(issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'SRCH', 'plan', 'plan.md', 'doc', true, $2) returning id::text`, issue, searchItemsAlice)
	seedSearchItemsVersion(t, db, document, 1, ":::plan_task{#build needs=\"dispatch://OLD-1#umbraflint\"}\nCinnabar compass.\n:::\n")
	vector := func(number int) string {
		t.Helper()
		var value string
		if err := db.Pool.QueryRow(ctx, `select search::text from artifact_versions
			where artifact_id = $1 and number = $2`, document, number).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if before := vector(1); !strings.Contains(before, "umbraflint") {
		t.Fatalf("original corpus control lacks the old search term: %q", before)
	}
	historical := planBindingMigrationsWithOriginal(t)
	applied, err = db.applyPending(ctx, historical, func(version int) bool { return version == planBindingMigrationVersion })
	if err != nil || !slices.Equal(applied, []int{planBindingMigrationVersion}) {
		t.Fatalf("run and record the exact original migration: applied=%v, %v", applied, err)
	}
	if after := vector(1); strings.Contains(after, "umbraflint") || !strings.Contains(after, "cinnabar") {
		t.Fatalf("original migration did not finish its rebuild: %q", after)
	}
	seedSearchItemsVersion(t, db, document, 2,
		"Read the footnote[^a-b_c].\n\n[^a-b_c]: :::plan_task{#build needs=\"dispatch://OLD-1#umbraflint\" issue=\"dispatch://HUSHKEY-2\"}\nCinnabar compass.\n:::\n")
	if got := vector(2); !strings.Contains(got, "umbraflint") {
		t.Fatalf("the original normalizer must admit the footnote control: %q", got)
	}
	drainSearchItems(t, db)
	seedSearchItemsExec(t, db, "legacy historical issue projection", `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
		select 'issue', i.key, i.key, i.project_key, 2, 2, v.created_at, i.title, 'event', v.artifact_id, 2, i.search
		from issues i join artifact_versions v on v.artifact_id = $1 and v.number = 2 where i.key = $2`, document, issue)
	checkLegacyProjections := func(bindings bool) {
		t.Helper()
		rows, err := db.Pool.Query(ctx, `
			select 'artifact_versions', search::text from artifact_versions where artifact_id = $1::uuid and number = 2
			union all select 'document_search', search::text from document_search where artifact_id = $1::uuid
			union all select 'issues', search::text from issues where key = $2
			union all select 'search_items/' || kind || '/text', text from search_items
				where (kind, id) in (('document', $1::text), ('issue', $2))
			union all select 'search_items/' || kind || '/vector', search::text from search_items
				where (kind, id) in (('document', $1::text), ('issue', $2))
			union all select 'search_text_versions', search::text from search_text_versions
				where kind = 'issue' and id = $2 and event_seq = 2`, document, issue)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		seen := make(map[string]bool)
		for rows.Next() {
			var location, value string
			if err := rows.Scan(&location, &value); err != nil {
				t.Fatal(err)
			}
			value = strings.ToLower(value)
			t.Logf("completed-original history bindings=%t %s: cinnabar=%t hushkey=%t umbraflint=%t", bindings, location,
				strings.Contains(value, "cinnabar"), strings.Contains(value, "hushkey"), strings.Contains(value, "umbraflint"))
			if seen[location] || !strings.Contains(value, "cinnabar") ||
				strings.Contains(value, "umbraflint") != bindings || strings.Contains(value, "hushkey") != bindings {
				t.Fatalf("legacy projection %s with bindings=%t carried %q", location, bindings, value)
			}
			seen[location] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(seen) != 8 {
			t.Fatalf("legacy projection evidence checked %d rows, want 8: %v", len(seen), seen)
		}
	}
	checkLegacyProjections(true)
	var beforeApplied time.Time
	if err := db.Pool.QueryRow(ctx, `select applied_at from schema_migrations where version = $1`,
		planBindingMigrationVersion).Scan(&beforeApplied); err != nil {
		t.Fatal(err)
	}
	applied, err = db.MigrateVersions(ctx, nil, []int{planBindingMigrationVersion})
	if err != nil || len(applied) != 0 {
		t.Fatalf("the repaired migrator replayed or refused the completed original: applied %v, %v", applied, err)
	}
	editedSet := slices.Clone(historical)
	for i, migration := range editedSet {
		if migration.Version == planBindingMigrationVersion {
			editedSet[i] = planBindingLockEdit(t, migration)
		}
	}
	applied, err = db.applyPending(ctx, editedSet, pgmigrate.Through(planBindingCursorMigration))
	var refusal *pgmigrate.Refusal
	if len(applied) != 0 || !errors.As(err, &refusal) || refusal.Recorded.Version != planBindingMigrationVersion ||
		refusal.Recorded.Identity.Checksum != planBindingLegacyChecksum {
		t.Fatalf("the stock runner accepted the conflicting original identity: applied=%v, %v", applied, err)
	}
	t.Logf("stock runner refused the edited original checksum before applying any forward migration: %v", err)
	if err := db.RebuildPlanBindingSearch(ctx); err == nil || !strings.Contains(err.Error(), "no backfill cursor") {
		t.Fatalf("an old migration record by itself must not certify the repaired search projections: %v", err)
	}
	var before, actual string
	var afterApplied time.Time
	var hasCursor bool
	if err := db.Pool.QueryRow(ctx, `select checksum, applied_checksum, applied_at,
		to_regclass('public.plan_binding_search_backfill') is not null
		from schema_migrations where version = $1`, planBindingMigrationVersion).Scan(&before, &actual, &afterApplied, &hasCursor); err != nil ||
		before != planBindingLegacyChecksum || actual != planBindingLegacyChecksum || !beforeApplied.Equal(afterApplied) || hasCursor {
		t.Fatalf("completed original registry or cursor changed: %q %q %v %t, %v", before, actual, afterApplied, hasCursor, err)
	}
	applied, err = db.MigrateVersions(ctx, nil, []int{planBindingMigrationVersion, planBindingForwardMigration, planBindingCursorMigration})
	if err != nil || !slices.Equal(applied, []int{planBindingForwardMigration, planBindingCursorMigration}) {
		t.Fatalf("apply the forward function before the cursor without replaying the original: applied=%v, %v", applied, err)
	}
	checkLegacyProjections(true)
	forward, err := migrationFiles.ReadFile("migrations/" + planBindingForwardMigrationName)
	if err != nil {
		t.Fatal(err)
	}
	if got := pgmigrate.Checksum(forward); got != planBindingForwardChecksum {
		t.Fatalf("the independently owned forward migration has digest %q, want %q", got, planBindingForwardChecksum)
	}
	if err := db.Pool.QueryRow(ctx, `select name, applied_checksum from schema_migrations where version = $1`,
		planBindingForwardMigration).Scan(&before, &actual); err != nil ||
		before != planBindingForwardMigrationName || actual != pgmigrate.Checksum(forward) {
		t.Fatalf("record the actual forward correction bytes: %q %q, %v", before, actual, err)
	}
	if err := db.RebuildPlanBindingSearch(ctx); err != nil {
		t.Fatal(err)
	}
	checkLegacyProjections(false)
	if after := vector(2); strings.Contains(after, "umbraflint") || !strings.Contains(after, "cinnabar") {
		t.Fatalf("the forward correction did not repair the version written by the original normalizer: %q", after)
	}
	if err := db.Pool.QueryRow(ctx, `select checksum, applied_checksum, applied_at
		from schema_migrations where version = $1`, planBindingMigrationVersion).Scan(&before, &actual, &afterApplied); err != nil ||
		before != planBindingLegacyChecksum || actual != planBindingLegacyChecksum || !beforeApplied.Equal(afterApplied) {
		t.Fatalf("the forward correction changed the prior original registry: %q %q %v, %v", before, actual, afterApplied, err)
	}
}

func TestSuppliedSearchMigrationKeepsItsOwnIdentityAcrossRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, planBindingPreOriginal)
	callerMigrations, err := pgmigrate.Load(fstest.MapFS{planBindingForwardMigrationName: {Data: []byte("select 1;\n")}}, ".")
	if err != nil {
		t.Fatal(err)
	}
	original := originalPlanBindingMigration(t)
	migrations := append([]pgmigrate.Migration{original}, callerMigrations...)
	both := pgmigrate.Through(planBindingForwardMigration)
	if !planBindingInstallation(migrations, nil, both)(original.Version) {
		t.Fatal("a different file with the same version and name suppressed the original")
	}
	forwardOnly := func(version int) bool { return version == planBindingForwardMigration }
	if applied, err := db.applyPending(ctx, migrations, forwardOnly); err != nil ||
		!slices.Equal(applied, []int{planBindingForwardMigration}) {
		t.Fatalf("apply the explicitly selected caller input: %v, %v", applied, err)
	}
	if applied, err := db.applyPending(ctx, migrations, forwardOnly); err != nil || len(applied) != 0 {
		t.Fatalf("retry the same caller input: %v, %v", applied, err)
	}
	if applied, err := db.applyPending(ctx, migrations, both); err != nil ||
		!slices.Equal(applied, []int{original.Version}) {
		t.Fatalf("the recorded caller input suppressed the original: %v, %v", applied, err)
	}
}

func TestPlanBindingServingSelectsThePendingInstallerAndSkipsARecordedOriginal(t *testing.T) {
	t.Parallel()
	migrations, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	db := openMigratedTestStore(t, planBindingPreOriginal)
	recorded := make(map[int]bool)
	for _, version := range recordedVersions(t, db) {
		recorded[version] = true
	}
	if len(recorded) == 0 || recorded[planBindingMigrationVersion] {
		t.Fatal("the pending control did not read a migrated registry with the installer still absent")
	}
	selection := func(recorded map[int]bool) func(int) bool {
		serves := servingSelection(migrations, recorded)
		return planBindingInstallation(migrations, recorded, func(version int) bool {
			return serves(version) &&
				(version == planBindingMigrationVersion || version == planBindingForwardMigration || version == planBindingCursorMigration)
		})
	}
	plan := pgmigrate.PlanRun(migrations, recorded, selection(recorded))
	if len(plan.Steps) != 2 || plan.Steps[0].Version != planBindingForwardMigration ||
		plan.Steps[1].Version != planBindingCursorMigration {
		t.Fatalf("the serving plan did not select the forward installation without the pending rebuild: %+v", plan)
	}
	pending := openMigratedTestStore(t, planBindingPreOriginal)
	var rebuildRuns, installerRuns int
	pending.beforeStep = func(_ context.Context, migration pgmigrate.Migration) error {
		switch migration.Version {
		case planBindingMigrationVersion:
			rebuildRuns++
		case planBindingForwardMigration:
			installerRuns++
		}
		return nil
	}
	if err := pending.MigrateForServing(t.Context()); err != nil || rebuildRuns != 0 || installerRuns != 1 {
		t.Fatalf("serving migration chose the wrong search installation: rebuild=%d installer=%d, %v", rebuildRuns, installerRuns, err)
	}
	requirePlanBindingForwardWithoutOriginal(t, t.Context(), pending)
	if applied, err := pending.MigrateVersions(t.Context(), nil, []int{planBindingMigrationVersion}); err != nil || len(applied) != 0 {
		t.Fatalf("the explicit pending version was replayed after the forward installation: %v, %v", applied, err)
	}

	applied, err := db.applyPending(t.Context(), planBindingMigrationsWithOriginal(t), func(version int) bool {
		return version == planBindingMigrationVersion
	})
	if err != nil || !slices.Equal(applied, []int{planBindingMigrationVersion}) {
		t.Fatalf("run the exact original before simulating a later start: applied=%v, %v", applied, err)
	}
	for _, version := range recordedVersions(t, db) {
		recorded[version] = true
	}
	plan = pgmigrate.PlanRun(migrations, recorded, selection(recorded))
	if len(plan.Steps) != 2 || plan.Steps[0].Version != planBindingForwardMigration ||
		plan.Steps[1].Version != planBindingCursorMigration {
		t.Fatalf("the later serving plan would replay a recorded original: %+v", plan)
	}

	applied, err = db.MigrateVersions(t.Context(), nil, []int{planBindingCursorMigration})
	if err != nil || !slices.Equal(applied, []int{planBindingCursorMigration}) {
		t.Fatalf("set up the isolated omitted-forward control: %v, %v", applied, err)
	}
	if err := db.RebuildPlanBindingSearch(t.Context()); err == nil || !strings.Contains(err.Error(), "must omit plan bindings in footnotes") {
		t.Fatalf("the operator accepted an original normalizer with only the cursor installed: %v", err)
	}
	var beforeApplied time.Time
	if err := db.Pool.QueryRow(t.Context(), `select applied_at from schema_migrations where version = $1`,
		planBindingMigrationVersion).Scan(&beforeApplied); err != nil {
		t.Fatal(err)
	}
	rebuildRuns, installerRuns = 0, 0
	db.beforeStep = pending.beforeStep
	if err := db.MigrateForServing(t.Context()); err != nil || rebuildRuns != 0 || installerRuns != 1 {
		t.Fatalf("serving migration refused the recorded original or chose the wrong steps: rebuild=%d installer=%d, %v", rebuildRuns, installerRuns, err)
	}
	var afterIdentity, afterApplied string
	var afterTime time.Time
	if err := db.Pool.QueryRow(t.Context(), `select checksum, applied_checksum, applied_at from schema_migrations where version = $1`,
		planBindingMigrationVersion).Scan(&afterIdentity, &afterApplied, &afterTime); err != nil ||
		afterIdentity != planBindingLegacyChecksum || afterApplied != planBindingLegacyChecksum || !afterTime.Equal(beforeApplied) {
		t.Fatalf("serving changed the recorded original: %q %q %v, %v", afterIdentity, afterApplied, afterTime, err)
	}
}

func requirePlanBindingForwardWithoutOriginal(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	var originalRecorded bool
	var name, checksum, applied string
	if err := db.Pool.QueryRow(ctx, `select name, checksum, applied_checksum,
		exists (select from schema_migrations where version = $2)
		from schema_migrations where version = $1`, planBindingForwardMigration, planBindingMigrationVersion).
		Scan(&name, &checksum, &applied, &originalRecorded); err != nil || originalRecorded ||
		name != planBindingForwardMigrationName || checksum != planBindingForwardChecksum || applied != planBindingForwardChecksum {
		t.Fatalf("forward installation must record only its own executed text: %q %q %q, original=%t, %v",
			name, checksum, applied, originalRecorded, err)
	}
}

func TestPlanBindingHistoryIndexOutlastsTheNormalStatementTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, planBindingMigrationVersion)
	forward := []int{planBindingForwardMigration, planBindingCursorMigration}
	if applied, err := db.MigrateVersions(ctx, nil, forward); err != nil || !slices.Equal(applied, forward) {
		t.Fatalf("install the forward definitions and cursor: %v, %v", applied, err)
	}
	for _, phase := range []string{"current", "history", "versions"} {
		if batch, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 1); err != nil || batch.next != phase {
			t.Fatalf("advance the backfill to %s: %+v, %v", phase, batch, err)
		}
	}
	defaulted := storeWithPool(t, db.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["statement_timeout"] = "500ms"
	})
	var timeout string
	if err := defaulted.Pool.QueryRow(ctx, "show statement_timeout").Scan(&timeout); err != nil || timeout != "500ms" {
		t.Fatalf("ordinary session timeout = %q, %v; want 500ms", timeout, err)
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, "lock table public.search_text_versions in row exclusive mode"); err != nil {
		t.Fatal(err)
	}
	var writerPID int32
	if err := writer.QueryRow(ctx, "select pg_backend_pid()").Scan(&writerPID); err != nil {
		t.Fatal(err)
	}

	buildCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		done <- defaulted.preparePlanBindingSpecIndex(buildCtx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the historical index builder to return", stopped)
	})
	const index = "search_text_versions_plan_binding_spec"
	buildPID := awaitIndexBuildPhase(t, db, index, "waiting for writers before build")
	requireBlocker := func() {
		t.Helper()
		var blockers []int32
		if err := db.Pool.QueryRow(ctx, "select pg_blocking_pids($1)", buildPID).Scan(&blockers); err != nil || !slices.Contains(blockers, writerPID) {
			t.Fatalf("history index backend %d blockers = %v, want writer %d: %v", buildPID, blockers, writerPID, err)
		}
	}
	requireBlocker()
	if _, err := defaulted.Pool.Exec(ctx, "select pg_sleep(2)"); !ReadSQLState(err).Is("57014") {
		t.Fatalf("ordinary session did not hit its 500 ms timeout: %v", err)
	}
	t.Logf("ordinary statement reached SQLSTATE 57014 while writer backend %d remained open", writerPID)
	if _, building := indexBuilds(t, db, index)[buildPID]; !building {
		err := testwait.Receive(t, "the timed-out history index to report its error", done)
		t.Fatalf("history index backend %d inherited the ordinary statement timeout while writer %d was still open: %v", buildPID, writerPID, err)
	}
	requireBlocker()
	cancel()
	if err := testwait.Receive(t, "the cancelled historical build to report its result", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel history index behind its writer: %v", err)
	}
	waitForGoneBackend(t, db, buildPID, "the cancelled history index backend survived")
	requireSearchIndexKeyFree(t, db, "after historical index cancellation")
	abandoned, valid, found := indexValidity(t, db, index)
	if !found || valid {
		t.Fatalf("cancelled history index = (OID %d, found %t, valid %t); want its INVALID index", abandoned, found, valid)
	}
	var phase string
	if err := db.Pool.QueryRow(ctx, "select phase from public.plan_binding_search_backfill where singleton").Scan(&phase); err != nil || phase != "versions" {
		t.Fatalf("cursor after cancelled history index = %q, %v; want versions", phase, err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := defaulted.preparePlanBindingSpecIndex(ctx); err != nil {
		t.Fatalf("retry the interrupted history index: %v", err)
	}
	rebuilt, valid, found := indexValidity(t, db, index)
	if !found || !valid || rebuilt == abandoned {
		t.Fatalf("retried history index = (OID %d, found %t, valid %t); want a valid replacement of %d", rebuilt, found, valid, abandoned)
	}
	t.Logf("history index backend %d outlasted the normal timeout, cancelled with INVALID index %d, and retried as valid index %d", buildPID, abandoned, rebuilt)
}

func TestPlanBindingHistoryKeepsAnIncompatibleVectorWhole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, planBindingMigrationVersion)
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Previous title")
	document := seedSearchItemsRow(t, db, "primary", `insert into artifacts
		(issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'SRCH', 'plan', 'plan.md', 'doc', true, $2) returning id::text`, issue, searchItemsAlice)
	seedSearchItemsVersion(t, db, document, 1, ":::plan_task{#build needs=\"umbraflint\"}\nCinnabar needles.\n:::\n")
	seedSearchItemsExec(t, db, "the original spec vector kept only the prefix",
		`update artifact_versions set search = 'cinnabar:1'::tsvector where artifact_id = $1 and number = 1`, document)
	seedSearchItemsExec(t, db, "historical fill cursor", `insert into search_text_versions_fill (id, event_id, rules)
		values (1, 1, 1) on conflict do nothing`)
	writeNarrowed := func(sequence int, at time.Time) {
		t.Helper()
		seedSearchItemsExec(t, db, "compactor's stored representation", `insert into search_text_versions
			(kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
			select 'issue', $1::text, $1, 'SRCH', $3::integer, $3, $4, 'Previous title', 'event', artifact_id, 1,
			       setweight(to_tsvector('english', $1 || ' Previous title'), 'A') || strip(search)
			from artifact_versions where artifact_id = $2 and number = 1`, issue, document, sequence, at)
		seedSearchItemsExec(t, db, "compactor's mark", `insert into search_text_versions_spec
			(id, event_seq, spec_vector, spec_vector_bytes, fill_token)
			select $1::text, $3, 'version', pg_column_size(v.search), f.token
			from artifact_versions v, search_text_versions_fill f where v.artifact_id = $2 and v.number = 1 and f.id = 1`,
			issue, document, sequence)
	}
	firstAt := time.Now().Add(-time.Minute)
	secondAt := firstAt.Add(time.Second)
	firstCut := TextVersions{Cut: firstAt.Add(500 * time.Millisecond)}
	secondCut := TextVersions{Cut: secondAt.Add(500 * time.Millisecond)}
	readAt := func(cut TextVersions) string {
		t.Helper()
		var vector string
		if err := db.Pool.QueryRow(ctx, `select search::text from `+cut.SQL()+` h where h.kind = 'issue' and h.id = $1`,
			issue).Scan(&vector); err != nil {
			t.Fatalf("read the historical keyword relation: %v", err)
		}
		return vector
	}
	writeNarrowed(1, firstAt)
	before := readAt(firstCut)
	if !strings.Contains(before, "cinnabar") || strings.Contains(before, "needl") {
		t.Fatalf("the original compact source did not reconstruct its old prefix: %q", before)
	}
	applied, err := db.MigrateVersions(ctx, nil, []int{planBindingForwardMigration, planBindingCursorMigration})
	if err != nil || !slices.Equal(applied, []int{planBindingForwardMigration, planBindingCursorMigration}) {
		t.Fatalf("stage the forward migration and cursor for the historical vector case: %v, %v", applied, err)
	}
	seedSearchItemsExec(t, db, "plant the vector truncation shape without a megabyte fixture", `
		create or replace function public.issue_search_vector(p_key text, p_title text, p_spec text)
		returns tsvector language sql immutable as $$
		  select setweight(to_tsvector('english', p_key || ' ' || p_title), 'A') || 'cinnabar:1C'::tsvector
		$$`)
	for _, next := range []string{"current", "history", "versions"} {
		if batch, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 20); err != nil || batch.next != next {
			t.Fatalf("reach %s before planting a late compact row: %+v, %v", next, batch, err)
		}
	}
	if err := db.preparePlanBindingSpecIndex(ctx); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, db, "reset the historical fill cursor", `delete from search_text_versions_fill where id = 1`)
	firstFill, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer firstFill.Rollback(ctx)
	if _, err := firstFill.Exec(ctx, `insert into search_text_versions_fill (id, event_id, rules) values (1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if blocked, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 1); blocked.phase != "versions" || !planBindingLockBusy(err) {
		t.Fatalf("version publication crossed a fill recreating an absent cursor: %+v, %v", blocked, err)
	}
	if err := firstFill.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	t.Log("the version batch yielded while a previous historical fill recreated its missing cursor")
	movedTo := seedSearchItemsIssue(t, db, 2, "Current owner")
	seedSearchItemsExec(t, db, "move the primary artifact", `update artifacts set issue_key = $1 where id = $2`, movedTo, document)
	writeNarrowed(2, secondAt)
	if late := readAt(secondCut); late != before {
		t.Fatalf("the late compactor control reconstructed %q, want the exact old prefix %q", late, before)
	}
	partial, err := db.rebuildPlanBindingBatch(ctx, versions.HeadForm, 1)
	if err != nil || partial.next != "versions" || partial.written != 1 {
		t.Fatalf("restore one moved historical reference before replacing its artifact vector: %+v, %v", partial, err)
	}
	if late := readAt(secondCut); late != before {
		t.Fatalf("the bounded restore changed the previous owner's as-of result: %q, want %q", late, before)
	}
	if err := db.RebuildPlanBindingSearch(ctx); err != nil {
		t.Fatal(err)
	}
	var whole, doc, mark string
	var active bool
	if err := db.Pool.QueryRow(ctx, `select h.search::text, v.search::text, s.spec_vector, s.fill_token = f.token
		from search_text_versions h
		join artifact_versions v on (v.artifact_id, v.number) = (h.spec_artifact_id, h.spec_version)
		join search_text_versions_spec s on (s.id, s.event_seq) = (h.id, h.event_seq)
		join search_text_versions_fill f on f.id = 1
		where h.kind = 'issue' and h.id = $1 and h.event_seq = 2`, issue).Scan(&whole, &doc, &mark, &active); err != nil ||
		mark != "row" || !active || !strings.Contains(whole, "cinnabar") || strings.Contains(whole, "needl") ||
		strings.Contains(whole, "umbraflint") || !strings.Contains(doc, "needl") || strings.Contains(doc, "umbraflint") {
		t.Fatalf("wrong whole-version protection: %q %q %q %t, %v", whole, doc, mark, active, err)
	}
	for _, cut := range []TextVersions{firstCut, secondCut} {
		if got := readAt(cut); got != before {
			t.Fatalf("historical read borrowed the corrected source instead of its whole vector: want %q, got %q", before, got)
		}
	}
	overflow, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer overflow.Rollback(ctx)
	if _, err := overflow.Exec(ctx, `update artifact_versions set search = array_to_tsvector(array(
		select rpad('spec' || n::text, 64, 'x') from generate_series(1, 9000) n))
		where artifact_id = $1 and number = 1`, document); err != nil {
		t.Fatal(err)
	}
	if _, err := overflow.Exec(ctx, `update search_text_versions set search = setweight(to_tsvector('simple', (
		select string_agg(rpad('head' || n::text, 64, 'x'), ' ') from generate_series(1, 9000) n)), 'A')
		where kind = 'issue' and id = $1 and event_seq = 2`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := overflow.Exec(ctx, `update search_text_versions_spec set spec_vector = 'version'
		where id = $1 and event_seq = 2`, issue); err != nil {
		t.Fatal(err)
	}
	err = overflow.QueryRow(ctx, `select search::text from `+secondCut.SQL()+` h where h.kind = 'issue' and h.id = $1`, issue).Scan(&whole)
	if !ReadSQLState(err).Is("54000") {
		t.Fatalf("the forced compact near-limit control did not expose a reconstruction overflow: %v", err)
	}
	t.Log("forced compact reconstruction reached SQLSTATE 54000 after both whole as-of reads passed")
}
