//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRetainedDocumentRevisionMigrationMatchesCanonicalSources(t *testing.T) {
	for _, direction := range []string{"up", "down"} {
		t.Run(direction, func(t *testing.T) {
			var rendered string
			var err error
			if direction == "up" {
				rendered, err = RowSecurityDocumentRevisionsSQL()
			} else {
				rendered, err = RowSecurityDocumentRevisionsDownSQL()
			}
			if err != nil {
				t.Fatal(err)
			}
			path := "migrations/20261229080223_retained_document_revisions." + direction + ".sql"
			var stored []byte
			if *updateContentRowSecurity {
				if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
					t.Fatal(err)
				}
				stored, err = os.ReadFile(path)
			} else {
				stored, err = migrationFiles.ReadFile(path)
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(stored) != rendered {
				t.Fatalf("%s differs from the canonical retained-document revision builder", path)
			}
		})
	}
}

func TestRetainedDocumentRevisionsFollowLiveScopeAndActualRemoval(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	ctx := t.Context()
	const document = "a1000000-0000-4000-8000-000000000001"
	contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'conversation', 'empty-revision-document', 'Empty revision document', 'doc', '{"kind":"user","id":"carol","project":"SEEDA"}')`, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, '', '[{"kind":"user","id":"carol","project":"SEEDA"}]')`, document)
	contentExec(t, database, `select question_owner_bump(null, $1::uuid)`, document)
	retainedRevisionKeys(t, database, document, "SEEDA", "")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA"}}, true)
	retainedRevisionRead(t, database, document, Viewer{Person: "dave", Sees: []string{"SEEDB"}}, false)
	before := retainedRevisionSums(t, database, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, '', '[{"kind":"user","id":"dave","project":"SEEDB"}]')`, document)
	moved := retainedRevisionSums(t, database, document)
	if moved != [3]int64{before[0] + 1, before[1] + 1, before[2]} {
		t.Fatalf("a second version changed revision sums from %v to %v", before, moved)
	}
	retainedRevisionKeys(t, database, document, "SEEDB", "")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA"}}, false)
	retainedRevisionRead(t, database, document, Viewer{Person: "dave", Sees: []string{"SEEDB"}}, true)
	for range 3 {
		contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	}
	folded := retainedRevisionSums(t, database, document)
	if folded != [3]int64{moved[0] + 3, moved[1] + 3, moved[2] + 3} {
		t.Fatalf("live identity-and-weight folds changed %v to %v", moved, folded)
	}
	retainedRevisionKeys(t, database, document, "SEEDB", "")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from artifact_versions where artifact_id = $1`, document); err != nil {
			return err
		}
		var premature int
		if err := tx.QueryRow(ctx, `select count(*) from question_document_removals where artifact_id = $1`, document).Scan(&premature); err != nil {
			return err
		}
		if premature != 0 {
			return fmt.Errorf("deleting a version recorded %d document removals", premature)
		}
		for _, table := range retainedDocumentRevisionTables {
			var misplaced int
			if err := tx.QueryRow(ctx, `select count(*) from public.`+table+` where artifact_id = $1 and (project_key is distinct from 'SEEDB' or owner is not null)`, document).Scan(&misplaced); err != nil {
				return err
			}
			if misplaced != 0 {
				return fmt.Errorf("%s lost live-document placement before the artifact delete", table)
			}
		}
		_, err := tx.Exec(ctx, `delete from artifacts where id = $1`, document)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	removed := retainedRevisionSums(t, database, document)
	if removed != [3]int64{folded[0] + 1, folded[1] + 2, folded[2]} {
		t.Fatalf("versions-then-artifact removal changed %v to %v", folded, removed)
	}
	contentWant(t, database, `select count(*)::text from question_document_removals where artifact_id = '`+document+`'`, "1")
	retainedRevisionKeys(t, database, document, "", "deployment")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}}, false)
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Open: true}, true)
	for range 3 {
		contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	}
	if got := retainedRevisionSums(t, database, document); got != [3]int64{removed[0] + 3, removed[1] + 3, removed[2] + 3} {
		t.Fatalf("removed identity-and-weight folds changed %v to %v", removed, got)
	}
	retainedRevisionKeys(t, database, document, "", "deployment")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Open: true}, true)
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}}, false)
}

func TestDocumentRemovalProofRequiresAnActualDelete(t *testing.T) {
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	const document = "a1000000-0000-4000-8000-000000000008"
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'KEYCASE-1', 'SEEDA', 'canceled-removal', 'Canceled removal', 'doc', '{"kind":"user","id":"carol"}')`, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '')`, document)
	contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create function cancel_document_removal() returns trigger language plpgsql as $$
		begin return null; end $$;
		create trigger zzzz_cancel_document_removal before delete on artifacts
		for each row execute function cancel_document_removal()`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
		t.Fatal(err)
	}
	tag, err := tx.Exec(ctx, `delete from artifacts where id = $1`, document)
	if err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("canceled removal affected %d rows (%v), want zero", tag.RowsAffected(), err)
	}
	var proof int
	if err := tx.QueryRow(ctx, `select count(*) from question_document_removals where artifact_id = $1`, document).Scan(&proof); err != nil || proof != 0 {
		t.Fatalf("canceled removal recorded %d proofs (%v), want zero", proof, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	retainedRevisionKeys(t, database, document, "SEEDA", "")
	if _, err := database.Pool.Exec(ctx, `drop trigger zzzz_cancel_document_removal on artifacts; drop function cancel_document_removal()`); err != nil {
		t.Fatal(err)
	}
	contentExec(t, database, `insert into comments (artifact_id, author, body)
		values ($1, '{"kind":"user","id":"carol"}', 'Blocking document comment')`, document)
	_, err = database.Pool.Exec(ctx, `delete from artifacts where id = $1`, document)
	if !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Fatalf("referenced-document removal returned %v, want foreign-key refusal", err)
	}
	contentWant(t, database, `select count(*)::text from question_document_removals where artifact_id = '`+document+`'`, "0")
	retainedRevisionKeys(t, database, document, "SEEDA", "")
}

// TestAnIssueIsDeletedInOneStatementWithWhatItHolds: the browser tests' reset deletes an issue and its document, question,
// comment and message at once, so their triggers raise the revision of an issue whose row is gone. The control refuses
// that.
func TestAnIssueIsDeletedInOneStatementWithWhatItHolds(t *testing.T) {
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	const author = `{"kind":"user","id":"carol"}`
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('SEEDA-7', 'SEEDA', 7, 'A deleted issue', '00000000000000000007', $1)`, author)
	fill := func() {
		t.Helper()
		contentExec(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('SEEDA-7', 'SEEDA', 'spec', 'spec.md', 'doc', true, $1)`, author)
		contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) select id, 1, 'Words.' from artifacts where issue_key = 'SEEDA-7'`)
		contentExec(t, database, `insert into asks (issue_key, author, question) values ('SEEDA-7', $1, 'Ready?')`, author)
		contentExec(t, database, `insert into comments (issue_key, author, body) values ('SEEDA-7', $1, 'A comment.')`, author)
		contentExec(t, database, `insert into messages (issue_key, author, body) values ('SEEDA-7', $1, 'A message.')`, author)
	}
	revision := func() (sum int64) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(sum(weight), 0)::bigint from question_owner_revisions where issue_key = 'SEEDA-7'`).Scan(&sum); err != nil {
			t.Fatal(err)
		}
		return sum
	}
	fill()
	before := revision()
	remove := func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `with documents as (delete from artifacts where issue_key = 'SEEDA-7'),
				versions as (delete from artifact_versions where artifact_id in (select id from artifacts where issue_key = 'SEEDA-7')),
				counts as (delete from artifact_version_counts where artifact_id in (select id from artifacts where issue_key = 'SEEDA-7')),
				questions as (delete from asks where issue_key = 'SEEDA-7'),
				posts as (delete from comments where issue_key = 'SEEDA-7'),
				sent as (delete from messages where issue_key = 'SEEDA-7')
			delete from issues where key = 'SEEDA-7'`)
		return err
	}

	control, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer control.Rollback(context.WithoutCancel(t.Context()))
	if _, err := pgxConnOf(control).Exec(t.Context(), `do $control$
		declare source text := pg_get_functiondef('public.question_owner_bump(text, uuid)'::regprocedure);
		begin
			execute regexp_replace(source, '(where source\.key = \$1 for key share;\s+if not found then\s+)return;', '\1raise exception ''the issue is gone'';');
		end $control$`); err != nil {
		t.Fatal(err)
	}
	var postgres *pgconn.PgError
	if err := remove(control); !errors.As(err, &postgres) || postgres.Message != "the issue is gone" {
		t.Fatalf("the control's delete returned %v, want its refusal", err)
	}
	if err := control.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := pgx.BeginFunc(t.Context(), database.Pool, remove); err != nil {
		t.Fatalf("delete the issue with what it holds: %v", err)
	}
	contentWant(t, database, `select count(*)::text from issues where key = 'SEEDA-7'`, "0")
	for _, table := range retainedDocumentRevisionTables {
		contentWant(t, database, `select count(*)::text from public.`+table+` where project_key is null and owner is null`, "0")
	}
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('SEEDA-7', 'SEEDA', 7, 'The key taken again', '00000000000000000007', $1)`, author)
	fill()
	if after := revision(); before == 0 || after <= before {
		t.Errorf("the key's revision went from %d to %d, want it higher once the key is taken again", before, after)
	}
}

// TestUnknownDocumentRevisionCannotClaimRemoval: a revision of a document or an issue that nobody stores is taken, and it is
// closed. An owner that its writer gives does not open it, since no removal of the document is recorded.
func TestUnknownDocumentRevisionCannotClaimRemoval(t *testing.T) {
	database := openTestStore(t)
	const unknown = "a1000000-0000-4000-8000-000000000002"
	for _, statement := range []string{
		`select question_document_bump($1::uuid)`,
		`select question_version_bump($1::uuid, 1)`,
		`select question_owner_bump(null, $1::uuid)`,
		`insert into question_document_revisions (artifact_id, weight, owner, parties) values ($1, 1, 'deployment', '{}')`,
	} {
		contentExec(t, database, statement, unknown)
	}
	contentExec(t, database, `insert into question_owner_revisions (issue_key, weight, owner, parties) values ('UNKNOWN-1', 1, 'deployment', '{}')`)
	contentExec(t, database, `select question_owner_bump('UNKNOWN-1', null)`)
	contentWant(t, database, `select count(*)::text from question_document_removals`, "0")
	for _, table := range retainedDocumentRevisionTables {
		contentWant(t, database, `select string_agg(distinct concat_ws(' ', coalesce(project_key, 'no project'), owner, parties::text), ', ') from public.`+table, NobodyTarget)
	}
}

func TestLegacyUnknownDocumentRevisionsRemainIncompleteAndCounted(t *testing.T) {
	database := openTestStore(t)
	ctx := t.Context()
	const unknown = "a1000000-0000-4000-8000-000000000003"
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, table := range retainedDocumentRevisionTables {
			columns, values := "artifact_id, weight, owner, parties", "$1, 7, 'deployment', '{}'"
			if table == "question_version_revisions" {
				columns += ", number"
				values += ", 1"
			}
			if _, err := tx.Exec(ctx, `insert into public.`+table+` (`+columns+`) values (`+values+`)`, unknown); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range retainedDocumentRevisionTables {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		var total, incomplete, closed int
		statement := `select count(*), count(*) filter (where (` + metadata.Complete + `) is not true),
			count(*) filter (where expected.key_project_key = '` + NobodyTarget + `' and expected.key_owner is null)
			from public.` + table + ` t left join lateral (` + metadata.ExpectedKeys + `) expected on true`
		if err := database.Pool.QueryRow(ctx, statement).Scan(&total, &incomplete, &closed); err != nil {
			t.Fatal(err)
		}
		if total != 1 || incomplete != 1 || closed != 1 {
			t.Fatalf("%s: of the rows without a stamp, total/incomplete/closed by the fill = %d/%d/%d, want 1/1/1", table, total, incomplete, closed)
		}
	}
	for _, table := range retainedDocumentRevisionTables {
		contentExec(t, database, `update public.`+table+` set weight = weight + 1 where artifact_id = '`+unknown+`'`)
		contentWant(t, database, `select count(*)::text from public.`+table+` where weight = 8`, "1")
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		contentWant(t, database, `select count(*)::text from public.`+table+` t where weight = 8 and (`+metadata.Complete+`) is not true`, "1")
	}
	contentWant(t, database, `select count(*)::text from question_document_removals`, "0")
}

// A deletion before the release has left its event alone, and the payload of an event can hold any word.
func TestTheRevisionsOfADocumentRemovedBeforeTheReleaseGetAHome(t *testing.T) {
	t.Parallel()
	const release = 20261229080024
	const document = "a1000000-0000-4000-8000-000000000006"
	started := time.Now()
	database := openMigratedTestStore(t, release)
	t.Logf("retained-document phase=historical-fixture ns=%d", time.Since(started).Nanoseconds())
	started = time.Now()
	seedContentProjects(t, database)
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'KEYCASE-1', 'SEEDA', 'removed-document', 'Removed document', 'doc', '{"kind":"user","id":"carol"}')`, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '')`, document)
	contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	contentExec(t, database, `delete from artifact_versions where artifact_id = $1`, document)
	contentExec(t, database, `delete from artifacts where id = $1`, document)
	contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'KEYCASE-1', 100 + place, 'artifact.removed', '{"kind":"user","id":"carol"}', payload, false
		from unnest(array[jsonb_build_object('artifact', jsonb_build_object('id', $1::text)), '{"artifact":{"id":"no document"}}', '{}'])
			with ordinality removed(payload, place)`, document)
	t.Logf("retained-document phase=seed-before-release ns=%d", time.Since(started).Nanoseconds())

	started = time.Now()
	timings := make(map[string]retainedSuffixPhase)
	migrationCtx := context.WithValue(context.Background(), retainedSuffixTimingKey{}, timings)
	var compared, active, changed int
	compare := func(ctx context.Context, tx pgx.Tx, migration string) {
		compared++
		commands, trial, made := retainedRolePlans(t, ctx, tx, "")
		if !made {
			return
		}
		active++
		if !slices.Equal(commands, trial) {
			t.Fatalf("role changes for %s: normalized query produced %q, want %q", migration, trial, commands)
		}
		if len(commands) != 0 {
			changed++
		}
	}
	migrationCtx = context.WithValue(migrationCtx, retainedRoleCompareKey{}, compare)
	if err := applyAboveWith(migrationCtx, database, shippedMigrations(t), release, latestVersion, (*Store).applyMigration); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"attempt", "version-ledger", "sql", "role-reconciliation", "nontransactional-build", "nontransactional-sql"} {
		value := timings[phase]
		t.Logf("retained-document-suffix phase=%s calls=%d ns=%d", phase, value.calls, value.spent.Nanoseconds())
	}
	t.Logf("retained-document phase=migrate-after-release ns=%d", time.Since(started).Nanoseconds())
	if compared != timings["role-reconciliation"].calls || active == 0 || changed == 0 {
		t.Fatalf("incomplete role comparison: compared %d of %d reconciliations, %d with the function, %d with changes",
			compared, timings["role-reconciliation"].calls, active, changed)
	}
	t.Logf("RETAINED_ROLE_REPLAY compared=%d active=%d changed=%d", compared, active, changed)
	started = time.Now()
	contentWant(t, database, `select string_agg(artifact_id::text, ' ') from question_document_removals`, document)
	t.Logf("retained-document phase=check-removed-id ns=%d", time.Since(started).Nanoseconds())
	started = time.Now()
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	t.Logf("retained-document phase=fill-keys ns=%d", time.Since(started).Nanoseconds())
	started = time.Now()
	retainedRevisionKeys(t, database, document, "", "deployment")
	t.Logf("retained-document phase=check-keys ns=%d", time.Since(started).Nanoseconds())
	retainedRoleMissingChanges(t, database)
}

func retainedRolePlans(t *testing.T, ctx context.Context, outer pgx.Tx, omit string) (original, trial []string, made bool) {
	t.Helper()
	tx, err := outer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local search_path = pg_catalog, pg_temp`); err != nil {
		t.Fatal(err)
	}
	var definition string
	if err := tx.QueryRow(ctx, `select coalesce(pg_get_functiondef(to_regprocedure('public.dispatch_equal_request_roles()')), '')`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if definition == "" {
		return nil, nil, false
	}
	_, body, found := strings.Cut(definition, "for change in\n")
	query, _, closed := strings.Cut(body, "\n  loop")
	const begin = "with served as materialized ("
	const policy = `false = any(array[public.dispatch_rule_is_false(p.polqual), public.dispatch_rule_is_false(p.polwithcheck)])`
	if !found || !closed || strings.Count(query, begin) != 1 || strings.Count(query, policy) != 1 {
		t.Fatal("cannot identify the live role reconciliation query")
	}
	const known = `with known_false as materialized (
		select regexp_replace(proargdefaults::text, ':location -?\d+', '') as expression
		from pg_proc where oid = 'public.dispatch_rule_is_false(pg_node_tree, boolean)'::regprocedure
	), served as materialized (`
	const normalized = `('(' || regexp_replace(p.polqual::text, ':location -?\d+', '') || ')' <> (select expression from known_false)
		or '(' || regexp_replace(p.polwithcheck::text, ':location -?\d+', '') || ')' <> (select expression from known_false))`
	variant := strings.Replace(strings.Replace(query, begin, known, 1), policy, normalized, 1)
	served := func(statement string) string {
		cte, _, ok := strings.Cut(statement, "), closed as materialized (")
		if !ok {
			t.Fatal("cannot identify the served relations in the live role query")
		}
		return cte + ") select distinct id::text from served"
	}
	rows := func(statement string) string {
		return `select coalesce(array_agg(q.value order by q.value), '{}'::text[]) from (` + statement + `) q(value)`
	}
	filtered := rows(variant)
	if omit != "" {
		filtered += ` where q.value <> $1`
	}
	selectPlans := `select (` + rows(query) + `), (` + filtered + `), (` + rows(served(query)) + `), (` + rows(served(variant)) + `)`
	args := []any{pgx.QueryExecModeExec}
	if omit != "" {
		args = append(args, omit)
	}
	var originalServed, trialServed []string
	if err := tx.QueryRow(ctx, selectPlans, args...).Scan(&original, &trial, &originalServed, &trialServed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(originalServed, trialServed) {
		t.Fatalf("normalized query served %q, want %q", trialServed, originalServed)
	}
	return original, trial, true
}

func retainedRoleMissingChanges(t *testing.T, database *Store) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	const missingPolicy = "create policy dispatch_open_role on public.issues to dispatch_open using (true) with check (true)"
	isCommentsGrant := func(command string) bool {
		return strings.HasPrefix(command, "revoke all on table public.comments from dispatch_open; grant ") && strings.Contains(command, "INSERT")
	}
	before, baseline, made := retainedRolePlans(t, ctx, tx, "")
	if !made || !slices.Equal(before, baseline) || slices.Contains(before, missingPolicy) || slices.ContainsFunc(before, isCommentsGrant) {
		t.Fatalf("the grant and policy control need existing rights, plans are %q and %q", before, baseline)
	}
	for _, mutation := range []string{
		"revoke insert on public.comments from dispatch_open",
		"drop policy dispatch_open_role on public.issues",
	} {
		if _, err := tx.Exec(ctx, mutation); err != nil {
			t.Fatal(err)
		}
	}
	original, suppressed, _ := retainedRolePlans(t, ctx, tx, missingPolicy)
	if !slices.Contains(original, missingPolicy) || slices.Contains(suppressed, missingPolicy) || slices.Equal(original, suppressed) {
		t.Fatalf("omitting the real missing policy did not break comparison: %q and %q", original, suppressed)
	}
	original, trial, _ := retainedRolePlans(t, ctx, tx, "")
	if !slices.ContainsFunc(original, isCommentsGrant) || !slices.Contains(original, missingPolicy) || !slices.Equal(original, trial) {
		t.Fatalf("role comparison with a missing grant and policy: %q, want %q with both repairs", trial, original)
	}
	t.Logf("RETAINED_ROLE_CONTROL grant=comments.insert policy=issues.dispatch_open_role omitted-policy-rejected=true commands=%d", len(original))
}

// TestTheKeyFillFinishesEveryDocumentRevision: a revision outlives its document. So an old row can name a document that is
// stored, one whose removal is recorded, or one that went before removals were recorded and left no event. Nobody can place
// the last, and it is closed. None may stay without its keys, or the fill has ended and the row is still open.
func TestTheKeyFillFinishesEveryDocumentRevision(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const (
		stored  = "a1000000-0000-4000-8000-000000000011"
		removed = "a1000000-0000-4000-8000-000000000012"
		lost    = "a1000000-0000-4000-8000-000000000013"
	)
	for _, document := range []string{stored, removed, lost} {
		contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, 'KEYCASE-1', 'SEEDA', 'document-' || right($1::uuid::text, 2), 'Document', 'doc', '{"kind":"user","id":"carol"}')`, document)
		contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '')`, document)
		contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	}
	contentExec(t, database, `select question_owner_bump('KEYCASE-2', null)`)
	contentExec(t, database, `delete from artifact_versions where artifact_id = any($1::uuid[])`, []string{removed, lost})
	contentExec(t, database, `delete from artifacts where id = any($1::uuid[])`, []string{removed, lost})
	contentExec(t, database, `delete from question_document_removals where artifact_id = $1`, lost)
	for _, table := range retainedDocumentRevisionTables {
		changeRow(t, database, `set session_replication_role = replica; update public.`+table+` set project_key = null, owner = null, parties = null; reset session_replication_role`)
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	retainedRevisionKeys(t, database, stored, "SEEDA", "")
	retainedRevisionKeys(t, database, removed, "", "deployment")
	retainedRevisionKeys(t, database, lost, NobodyTarget, "")
	contentWant(t, database, `select string_agg(distinct coalesce(project_key, '-') || ' ' || coalesce(owner, '-'), ', ') from question_owner_revisions where issue_key = 'KEYCASE-2'`, "SEEDB -")
	for _, table := range retainedDocumentRevisionTables {
		_, check, found := RowSecurityKeyCheck(RowSecurityClasses, table)
		if !found {
			t.Fatalf("%s has no check of its keys", table)
		}
		contentWant(t, database, `select bool_and((`+check+`) is true)::text from public.`+table, "true")
		contentWant(t, database, `select (done_at is not null and unsourced = (select count(*) from public.`+table+` where artifact_id = '`+lost+`') and unsourced > 0)::text
			from key_fills where table_name = '`+table+`'`, "true")
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
		t.Errorf("KeyFillsDone answers %t (%v), want true", done, err)
	}
}

func TestDocumentRemovalProofIsNotRequestReadableOrWritable(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	const document = "a1000000-0000-4000-8000-000000000004"
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'KEYCASE-1', 'SEEDA', 'proof-document', 'Proof document', 'doc', '{"kind":"user","id":"carol"}')`, document)
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(ctx, tx, Viewer{Person: "carol", Open: true, Sees: []string{"SEEDA"}}); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `delete from artifacts where id = $1`, document)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("authorized request deleted %d artifacts, want one", tag.RowsAffected())
		}
		requireClosedToRequest(t, tx, "question_document_removals")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select count(*)::text from question_document_removals where artifact_id = '`+document+`'`, "1")
	for _, statement := range []string{
		`insert into question_document_removals (artifact_id) values ('a1000000-0000-4000-8000-000000000005')`,
		`update question_document_removals set artifact_id = 'a1000000-0000-4000-8000-000000000005'`,
		`delete from question_document_removals`,
		`truncate question_document_removals`,
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := SetViewer(ctx, tx, Viewer{Person: "carol", Open: true, Sees: []string{"SEEDA"}}); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, statement)
		_ = tx.Rollback(ctx)
		if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("request proof mutation %s returned %v, want insufficient privilege", statement, err)
		}
	}
}

func retainedRevisionSums(t *testing.T, database *Store, document string) [3]int64 {
	t.Helper()
	var sums [3]int64
	for index, table := range retainedDocumentRevisionTables {
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(sum(weight), 0)::bigint from public.`+table+` where artifact_id = $1`, document).Scan(&sums[index]); err != nil {
			t.Fatal(err)
		}
	}
	return sums
}

func retainedRevisionKeys(t *testing.T, database *Store, document, project, owner string) {
	t.Helper()
	for _, table := range retainedDocumentRevisionTables {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		var rows, misplaced int
		statement := `select count(*), count(*) filter (where
			t.project_key is distinct from nullif($2, '') or t.owner is distinct from nullif($3, '')
			or (case when $3 = '' then t.parties is not null else t.parties is distinct from '{}'::text[] end)
			or (` + metadata.Complete + `) is not true
			or row(t.project_key, t.owner, t.parties) is distinct from
				(select row(expected.key_project_key, expected.key_owner, expected.key_parties) from (` + metadata.ExpectedKeys + `) expected))
			from public.` + table + ` t where t.artifact_id = $1`
		if err := database.Pool.QueryRow(t.Context(), statement, document, project, owner).Scan(&rows, &misplaced); err != nil {
			t.Fatal(err)
		}
		if rows == 0 || misplaced != 0 {
			t.Fatalf("%s has %d rows and %d misplaced rows, want nonempty independently complete placement project=%q owner=%q", table, rows, misplaced, project, owner)
		}
	}
}

func retainedRevisionRead(t *testing.T, database *Store, document string, viewer Viewer, visible bool) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(ctx, tx, viewer); err != nil {
			return err
		}
		for _, table := range retainedDocumentRevisionTables {
			var rows int
			if err := tx.QueryRow(ctx, `select count(*) from public.`+table+` where artifact_id = $1`, document).Scan(&rows); err != nil {
				return err
			}
			if (rows > 0) != visible {
				return fmt.Errorf("%s viewer %+v reads %d revision rows, want visible=%t", table, viewer, rows, visible)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRetainedDocumentRevisionExpectedKeysIgnoreForgedOutputs(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	const document = "a1000000-0000-4000-8000-000000000006"
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'KEYCASE-1', 'SEEDA', 'independent-document', 'Independent document', 'doc', '{"kind":"user","id":"carol"}')`, document)
	contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	contentExec(t, database, `delete from artifacts where id = $1`, document)
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, table := range retainedDocumentRevisionTables {
			if _, err := tx.Exec(ctx, `update public.`+table+` set project_key = 'SEEDA', owner = null, parties = null where artifact_id = $1`, document); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range retainedDocumentRevisionTables {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		var mismatches int
		statement := `select count(*) from public.` + table + ` t cross join lateral (` + metadata.ExpectedKeys + `) expected
			where t.artifact_id = $1 and expected.key_project_key is null and expected.key_owner = 'deployment'
			and row(t.project_key, t.owner, t.parties) is distinct from row(expected.key_project_key, expected.key_owner, expected.key_parties)`
		if err := database.Pool.QueryRow(ctx, statement, document).Scan(&mismatches); err != nil || mismatches == 0 {
			t.Fatalf("%s independent source detects %d forged output rows (%v), want at least one", table, mismatches, err)
		}
	}
}

func TestDocumentRemovalAndInFlightRevisionFoldsBothFinish(t *testing.T) {
	for _, scenario := range []struct {
		first   string
		primary bool
	}{
		{first: "fold"},
		{first: "delete"},
		{first: "fold", primary: true},
		{first: "delete", primary: true},
	} {
		t.Run(fmt.Sprintf("%s-first/primary=%t", scenario.first, scenario.primary), func(t *testing.T) {
			database := openTestStore(t)
			seedContentProjects(t, database)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var document string
			if err := database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('KEYCASE-1', 'SEEDA', 'concurrent-document', 'Concurrent revision document', 'doc', $1, '{"kind":"user","id":"carol"}') returning id::text`, scenario.primary).Scan(&document); err != nil {
				t.Fatal(err)
			}
			contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
			before := retainedRevisionSums(t, database, document)
			var ownerBefore int64
			if err := database.Pool.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_owner_revisions where issue_key = 'KEYCASE-1'`).Scan(&ownerBefore); err != nil {
				t.Fatal(err)
			}
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			follower, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer follower.Rollback(context.Background())
			var followerPID int32
			if err := follower.QueryRow(ctx, `select pg_backend_pid()`).Scan(&followerPID); err != nil {
				t.Fatal(err)
			}
			for _, tx := range []pgx.Tx{holder, follower} {
				if _, err := tx.Exec(ctx, `set local statement_timeout = '10s'`); err != nil {
					t.Fatal(err)
				}
			}
			const (
				fold   = `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`
				remove = `delete from artifacts where id = $1`
			)
			holderSQL, followerSQL := fold, remove
			if scenario.first == "delete" {
				holderSQL, followerSQL = remove, fold
			}
			if _, err := holder.Exec(ctx, holderSQL, document); err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{})
			result := make(chan error, 1)
			var running sync.WaitGroup
			running.Go(func() {
				close(started)
				_, err := follower.Exec(ctx, followerSQL, document)
				if err == nil {
					err = follower.Commit(ctx)
				}
				result <- err
			})
			defer func() {
				cancel()
				running.Wait()
			}()
			testwait.Receive(t, "the follower revision operation to start", started)
			testwait.UntilBeforeAnswer(t, "the follower to wait for the actual document parent lock", "the follower revision operation", result, func() (bool, bool) {
				var waiting bool
				if err := database.Pool.QueryRow(ctx, `select exists (
					select from pg_locks waiting join pg_stat_activity activity on activity.pid = waiting.pid
					where waiting.pid = $1 and not waiting.granted and activity.datname = current_database())`, followerPID).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting, waiting
			})
			if scenario.first == "fold" {
				if _, err := holder.Exec(ctx, fold, document); err != nil {
					t.Fatal(err)
				}
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the follower operation after its parent lock is released", result); err != nil {
				t.Fatal(err)
			}
			if got := retainedRevisionSums(t, database, document); got != [3]int64{before[0] + 2, before[1] + 1, before[2] + 1} {
				t.Fatalf("concurrent fold and removal changed %v to %v; want one fold per family and one removal document bump", before, got)
			}
			retainedRevisionKeys(t, database, document, "", "deployment")
			wantOwner := ownerBefore
			if scenario.primary {
				wantOwner++
			}
			contentWant(t, database, `select coalesce(sum(weight), 0)::text from question_owner_revisions where issue_key = 'KEYCASE-1'`, fmt.Sprint(wantOwner))
			contentWant(t, database, `select count(*)::text from question_owner_revisions where issue_key = 'KEYCASE-1' and owner = 'deployment'`, "0")
			contentWant(t, database, `select count(*)::text from question_document_removals where artifact_id = '`+document+`'`, "1")
		})
	}
}
