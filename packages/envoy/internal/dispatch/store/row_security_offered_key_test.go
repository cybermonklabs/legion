package store

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const offeredNoProject = "94000000-0000-4000-8000-000000000005"
const offeredOtherProject = "94000000-0000-4000-8000-000000000006"

var offeredBlockTables = []string{"comment_blocks", "comment_block_texts"}

func offeredBlockInsert(table, source string) string {
	var columns, values string
	if table == "comment_blocks" {
		columns = "node_id, position, type, text_sha256, excerpt, changed_revision, changed_at"
		values = "'comment/' || t.comment_id::text || '#' || t.block_id, 1, 'paragraph', repeat('0', 64), 'x', 1, now()"
	} else {
		columns, values = "revision, text", "1, 'x'"
	}
	return "insert into " + table + " (comment_id, block_id, project_key, " + columns + ")" +
		" select t.comment_id, t.block_id, t.project_key, " + values + " from (" + source + ") t(comment_id, block_id, project_key)"
}

func seedOfferedComments(t *testing.T, database *Store) {
	t.Helper()
	seedRacedChildren(t, database)
	plant(t, database, "issues", map[string]any{"key": "BETA-1", "project_key": "BETA", "number": 1})
	changeRow(t, database, `insert into comments (id, issue_key, direct_session_id, author, body) values
		($1, null, 'direct-session', '{"kind":"user","id":"carol"}', 'direct'),
		($2, 'BETA-1', null, '{"kind":"user","id":"carol"}', 'second')`, offeredNoProject, offeredOtherProject)
}

func assertOfferedKeys(t *testing.T, database *Store, table string, want string) {
	t.Helper()
	var have string
	err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(block_id || '=' || coalesce(project_key, '-'), ',' order by block_id), '') from `+table).Scan(&have)
	if err != nil || have != want {
		t.Fatalf("%s keys = %q, want %q (%v)", table, have, want, err)
	}
}

func TestOfferedCommentKeysCoverEveryInsertedRow(t *testing.T) {
	t.Parallel()
	for _, table := range offeredBlockTables {
		t.Run(table, func(t *testing.T) {
			database := openTestStore(t)
			seedOfferedComments(t, database)
			insert := offeredBlockInsert(table, `values ($1::uuid, $2::text, $3::text)`)
			wrong := offeredBlockInsert(table, `values ($1::uuid, 'b1', 'ALPHA'), ($2::uuid, 'b2', $3::text)`)
			for _, parent := range []string{racedComment, offeredNoProject, offeredOtherProject} {
				_, err := database.Pool.Exec(t.Context(), wrong, racedComment, parent, "GAMMA")
				if !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
					t.Errorf("wrong offered key was not rejected as a check violation: %v", err)
				}
				assertOfferedKeys(t, database, table, "")
			}
			changeRow(t, database, offeredBlockInsert(table, `values ($1::uuid, 'b1', 'ALPHA'), ($2::uuid, 'b2', 'BETA'), ($3::uuid, 'b3', null)`), racedComment, offeredOtherProject, offeredNoProject)
			conflict := " on conflict (comment_id, block_id) do update set project_key = excluded.project_key"
			if table == "comment_block_texts" {
				conflict = " on conflict (comment_id, block_id, revision) do update set project_key = excluded.project_key"
			}
			changeRow(t, database, insert+conflict, racedComment, "b1", "GAMMA")
			changeRow(t, database, `update `+table+` set project_key = 'GAMMA' where block_id = 'b2'`)
			columns := []string{"comment_id", "block_id", "project_key", "revision", "text"}
			row := []any{racedComment, "b4", "GAMMA", 1, "x"}
			if table == "comment_blocks" {
				columns = []string{"comment_id", "block_id", "project_key", "node_id", "position", "type", "text_sha256", "excerpt", "changed_revision", "changed_at"}
				row = []any{racedComment, "b4", "GAMMA", "comment/" + racedComment + "#b4", 1, "paragraph", strings.Repeat("0", 64), "x", 1, time.Now()}
			}
			_, err := database.Pool.CopyFrom(t.Context(), pgx.Identifier{table}, columns, pgx.CopyFromRows([][]any{row}))
			if !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
				t.Fatalf("COPY with a wrong offered key was not rejected: %v", err)
			}
			row[2] = "ALPHA"
			if count, err := database.Pool.CopyFrom(t.Context(), pgx.Identifier{table}, columns, pgx.CopyFromRows([][]any{row})); err != nil || count != 1 {
				t.Fatalf("COPY with the parent's key stored %d rows: %v", count, err)
			}
			assertOfferedKeys(t, database, table, "b1=ALPHA,b2=BETA,b3=-,b4=ALPHA")
			const missing = "94000000-0000-4000-8000-000000000099"
			changeRow(t, database, "alter table "+table+" drop constraint "+table+"_comment_id_fkey")
			if _, err := database.Pool.Exec(t.Context(), insert, missing, "b5", "GAMMA"); !ReadSQLState(err).Is(pgerrcode.CheckViolation) {
				t.Fatalf("a non-sentinel key for a missing parent was not refused: %v", err)
			}
			changeRow(t, database, insert, missing, "b5", nil)
			changeRow(t, database, insert, missing, "b6", NobodyTarget)
			assertOfferedKeys(t, database, table, "b1=ALPHA,b2=BETA,b3=-,b4=ALPHA,b5=!,b6=!")
		})
	}
}

func TestOfferedAndUnstampedCommentWritesCoexist(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedOfferedComments(t, database)
	for _, table := range offeredBlockTables {
		changeRow(t, database, offeredBlockInsert(table, `values ($1::uuid, 'b1', 'ALPHA'), ($1::uuid, 'b2', null)`), racedComment)
		changeRow(t, database, offeredBlockInsert(table, `values ($1::uuid, 'b3', 'ALPHA')`), racedComment)
		legacy := insertRacedBlock
		if table == "comment_block_texts" {
			legacy = insertRacedText
		}
		changeRow(t, database, strings.ReplaceAll(legacy, "b1", "b4"), racedComment)
		assertOfferedKeys(t, database, table, "b1=ALPHA,b2=ALPHA,b3=ALPHA,b4=ALPHA")
	}
}

func TestOfferedKeyCheckAndConditionalStampAreInstalledTogether(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, table := range offeredBlockTables {
		var conditioned, checked, updated bool
		err := database.Pool.QueryRow(t.Context(), `select
			count(*) filter (where tgname = 'zz_row_security_stamp_insert' and tgtype = 7 and tgqual is not null and tgenabled = 'O') = 1,
			count(*) filter (where tgname = 'zz_row_security_check_insert' and tgtype = 4 and tgqual is null and not tgdeferrable and tgconstraint = 0 and tgenabled = 'O' and tgnewtable is not null) = 1,
			count(*) filter (where tgname in ('zz_row_security_stamp', 'zz_row_security_stamp_unfilled') and tgtype = 19 and tgenabled = 'O') = 2
			from pg_trigger where tgrelid = $1::regclass`, table).Scan(&conditioned, &checked, &updated)
		if err != nil || !conditioned || !checked || !updated {
			t.Errorf("%s trigger catalogue: conditioned insert=%t, statement check=%t, update stamps=%t (%v)", table, conditioned, checked, updated, err)
		}
	}
	if t.Failed() {
		return
	}
	const down = "migrations/" + offeredProjectKeyMigration + ".down.sql"
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), heldMigration(t, down)); err != nil {
			return err
		}
		for _, table := range offeredBlockTables {
			var restored bool
			err := tx.QueryRow(t.Context(), `select
				count(*) filter (where tgname = 'zz_row_security_stamp' and tgtype = 23 and tgqual is null and tgenabled = 'O') = 1
				and count(*) filter (where tgname in ('zz_row_security_stamp_insert', 'zz_row_security_check_insert')) = 0
				from pg_trigger where tgrelid = $1::regclass`, table).Scan(&restored)
			if err != nil || !restored {
				return fmt.Errorf("%s did not restore its unconditional stamp: %v", table, err)
			}
		}
		var recorded bool
		if err := tx.QueryRow(t.Context(), `select exists (select from schema_migrations where version = 20270101022508)`).Scan(&recorded); err != nil || recorded {
			return fmt.Errorf("down migration left its version recorded: %t (%v)", recorded, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOfferedKeyErrorOmitsTheParentAndKey(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedOfferedComments(t, database)
	for _, table := range offeredBlockTables {
		_, err := database.Pool.Exec(t.Context(), offeredBlockInsert(table, `values ($1::uuid, 'b1', $2::text)`), racedComment, "GAMMA")
		reported := ReadSQLState(err).PgError()
		if reported == nil {
			t.Fatalf("%s did not reject the offered key: %v", table, err)
		}
		for _, diagnostic := range []string{reported.Message, reported.Detail, reported.Hint, reported.Where} {
			for _, private := range []string{racedComment, "ALPHA", "GAMMA"} {
				if strings.Contains(diagnostic, private) {
					t.Errorf("%s disclosed a key or parent in a PostgreSQL diagnostic: %q", table, diagnostic)
				}
			}
		}
	}
}

func TestOfferedCommentKeysUseTheOwnerForHiddenParents(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedOfferedComments(t, database)
	changeRow(t, database, `alter table public.comments enable row level security;
		create policy hide_test_comment on public.comments to dispatch_app using (false)`)
	for _, table := range offeredBlockTables {
		changeRow(t, database, "alter table public."+table+" enable row level security; create policy test_block_scope on public."+table+`
			to dispatch_app using (project_key = public.dispatch_viewer_project())`)
	}
	for _, table := range offeredBlockTables {
		attempt := func(project, source string) error {
			return pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local role dispatch_app; set local row_security = on`); err != nil {
					return err
				}
				if err := SetViewer(t.Context(), tx, Viewer{Person: "visitor", HeldTo: project, Sees: []string{project}, Open: true}); err != nil {
					return err
				}
				var seen bool
				if err := tx.QueryRow(t.Context(), `select exists (select from comments where id = $1)`, racedComment).Scan(&seen); err != nil || seen {
					return fmt.Errorf("hidden comment was visible: %t (%v)", seen, err)
				}
				_, err := tx.Exec(t.Context(), offeredBlockInsert(table, source), racedComment)
				return err
			})
		}
		const legacyWrite = `values ($1::uuid, 'legacy', null)`
		const offeredWrite = `select $1::uuid, 'offered', p.project_key
			from (values (1)) b left join (select project_key from comments where id = $1) p on true`
		legacy, offered := attempt("BETA", legacyWrite), attempt("BETA", offeredWrite)
		if !ReadSQLState(legacy).Is(pgerrcode.InsufficientPrivilege) || !ReadSQLState(offered).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("%s hidden comment writes in the wrong project: legacy=%v, offered=%v", table, legacy, offered)
		}
		legacy, offered = attempt("ALPHA", legacyWrite), attempt("ALPHA", offeredWrite)
		if legacy != nil || offered != nil {
			t.Fatalf("%s hidden comment writes in its project: legacy=%v, offered=%v", table, legacy, offered)
		}
		assertOfferedKeys(t, database, table, "legacy=ALPHA,offered=ALPHA")
	}
}

func TestOfferedCommentKeyWaitsForAProjectMove(t *testing.T) {
	t.Parallel()
	for _, table := range offeredBlockTables {
		t.Run(table, func(t *testing.T) {
			database := openTestStore(t)
			seedOfferedComments(t, database)
			ctx := testwait.Context(t)
			insert := offeredBlockInsert(table, `select id, 'b1', project_key from comments where id = $1`)
			mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			for _, step := range []string{lockRacedComment, moveRacedComment} {
				if _, err := mover.Exec(ctx, step, racedComment); err != nil {
					t.Fatal(err)
				}
			}
			writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			inserted := startRowSecurityStatement(t, ctx, writer, insert, racedComment)
			if err, early := awaitBlockedBy(t, database, moverPID, writerPID, inserted); early {
				t.Fatalf("unlocked writer did not wait for the move: %v", err)
			}
			if err := mover.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the unlocked write", inserted); !ReadSQLState(err).Is(pgerrcode.SerializationFailure) {
				t.Fatalf("the stale offer was not rejected as a retryable serialization failure: %v", err)
			}
			if err := writer.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			writer, writerPID = beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := writer.Exec(ctx, `select 1 from comments where id = $1 for key share`, racedComment); err != nil {
				t.Fatal(err)
			}
			mover, moverPID = beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			moved := startRowSecurityStatement(t, ctx, mover, `update comments set issue_key = 'ALPHA-1' where id = $1`, racedComment)
			if err, early := awaitBlockedBy(t, database, writerPID, moverPID, moved); early {
				t.Fatalf("project move did not wait for the writer's parent lock: %v", err)
			}
			if _, err := writer.Exec(ctx, insert, racedComment); err != nil {
				t.Fatal(err)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the move following the write", moved); err != nil {
				t.Fatal(err)
			}
			if err := mover.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			assertOfferedKeys(t, database, table, "b1=ALPHA")
		})
	}
}
