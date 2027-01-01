package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	otherStampComment = "94000000-0000-4000-8000-000000000005"
	moveStampComment  = `update comments set issue_key = 'BETA-1' where id = $1`
	setStampComment   = `select set_config('dispatch.stamp_comment', $1, true)`
)

type stampCommentBlockTable struct {
	name, insert, upsert, content string
}

var stampCommentBlockTables = []stampCommentBlockTable{
	{
		"comment_blocks", `insert into comment_blocks
			(comment_id, block_id, project_key, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			select id::uuid, block, $3, 'comment/' || id || '#' || block, 1, 'paragraph', repeat('0', 64), 'first', 1, now()
			from unnest($1::text[], $2::text[]) as rows(id, block)`,
		` on conflict (comment_id, block_id) do update set project_key = 'GAMMA', excerpt = 'updated'`, "excerpt",
	},
	{
		"comment_block_texts", `insert into comment_block_texts (comment_id, block_id, project_key, revision, text)
			select id::uuid, block, $3, 1, 'first' from unnest($1::text[], $2::text[]) as rows(id, block)`,
		` on conflict (comment_id, block_id, revision) do update set project_key = 'GAMMA', text = 'updated'`, "text",
	},
}

func seedStampComments(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	seedRacedChildren(t, database)
	plant(t, database, "issues", map[string]any{"key": "BETA-1", "project_key": "BETA", "number": 1})
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'BETA-1', '{"kind":"user","id":"carol"}', 'second')`, otherStampComment)
	return database
}

func stampCommentExec(t *testing.T, ctx context.Context, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func requireStampCommentKeys(t *testing.T, q Queryer, table string, want string) {
	t.Helper()
	var got string
	if err := q.QueryRow(t.Context(), `select coalesce(string_agg(block_id || '=' || coalesce(project_key, '<null>'), ',' order by block_id), '') from `+table).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s stores %q, want %q", table, got, want)
	}
}

func rejectedStampCommentKey(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23514" && pg.ConstraintName == "comment_block_project_key_matches_parent"
}

func TestCommentBlockInsertRefusesForgedProjectKeys(t *testing.T) {
	t.Parallel()
	for _, table := range stampCommentBlockTables {
		for _, forged := range []struct {
			name, value string
			mayReject   bool
		}{
			{"wrong key for this comment", racedComment + ":BETA", true},
			{"missing key for this comment", racedComment, true},
			{"right key for another comment", otherStampComment + ":BETA", false},
		} {
			t.Run(table.name+"/"+forged.name, func(t *testing.T) {
				ctx := t.Context()
				database := seedStampComments(t)
				writer, _ := beginCredentialTransaction(t, ctx, database, "carol", "ALPHA")
				stampCommentExec(t, ctx, writer, setStampComment, forged.value)
				_, err := writer.Exec(ctx, table.insert, []string{racedComment, racedComment}, []string{"a", "b"}, "GAMMA")
				if err != nil {
					if !forged.mayReject || !rejectedStampCommentKey(err) {
						t.Fatalf("insert with setting %q: %v", forged.value, err)
					}
					if err := writer.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					requireStampCommentKeys(t, database.Pool, table.name, "")
					return
				}
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				requireStampCommentKeys(t, database.Pool, table.name, "a=ALPHA,b=ALPHA")
			})
		}
	}
}

func TestCommentBlockInsertClearsTheKeyBeforeTheNextWrite(t *testing.T) {
	t.Parallel()
	for _, table := range stampCommentBlockTables {
		t.Run(table.name, func(t *testing.T) {
			ctx := t.Context()
			database := seedStampComments(t)
			tx, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			parents := []string{racedComment, racedComment}
			stampCommentExec(t, ctx, tx, table.insert, parents, []string{"a", "b"}, nil)
			requireStampCommentKeys(t, tx, table.name, "a=ALPHA,b=ALPHA")
			stampCommentExec(t, ctx, tx, moveStampComment, racedComment)
			stampCommentExec(t, ctx, tx, table.insert, parents, []string{"c", "d"}, nil)
			requireStampCommentKeys(t, tx, table.name, "a=BETA,b=BETA,c=BETA,d=BETA")
		})
	}
}

func TestCommentBlockInsertAfterARolledBackSavepoint(t *testing.T) {
	t.Parallel()
	for _, table := range stampCommentBlockTables {
		t.Run(table.name, func(t *testing.T) {
			ctx := t.Context()
			database := seedStampComments(t)
			tx, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			parents := []string{racedComment, racedComment}
			stampCommentExec(t, ctx, tx, table.insert, parents, []string{"a", "b"}, nil)
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			stampCommentExec(t, ctx, savepoint, moveStampComment, racedComment)
			stampCommentExec(t, ctx, savepoint, table.insert, parents, []string{"c", "d"}, nil)
			requireStampCommentKeys(t, savepoint, table.name, "a=BETA,b=BETA,c=BETA,d=BETA")
			if err := savepoint.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			stampCommentExec(t, ctx, tx, table.insert, parents, []string{"c", "d"}, nil)
			requireStampCommentKeys(t, tx, table.name, "a=ALPHA,b=ALPHA,c=ALPHA,d=ALPHA")
		})
	}
}

func TestCommentBlockUpsertStampsConflictsAsUpdates(t *testing.T) {
	t.Parallel()
	for _, table := range stampCommentBlockTables {
		t.Run(table.name, func(t *testing.T) {
			ctx := t.Context()
			database := seedStampComments(t)
			tx, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			stampCommentExec(t, ctx, tx, table.insert, []string{racedComment}, []string{"a"}, nil)
			stampCommentExec(t, ctx, tx, setStampComment, racedComment+":BETA")
			stampCommentExec(t, ctx, tx, table.insert+table.upsert, []string{racedComment, otherStampComment}, []string{"a", "b"}, "GAMMA")
			requireStampCommentKeys(t, tx, table.name, "a=ALPHA,b=BETA")
			var got string
			if err := tx.QueryRow(ctx, `select `+table.content+` from `+table.name+` where block_id = 'a'`).Scan(&got); err != nil || got != "updated" {
				t.Fatalf("upserted block holds %q, want updated: %v", got, err)
			}
		})
	}
}

func TestCommentBlockInsertStampsTwoParentsInOneStatement(t *testing.T) {
	t.Parallel()
	for _, table := range stampCommentBlockTables {
		t.Run(table.name, func(t *testing.T) {
			ctx := t.Context()
			database := seedStampComments(t)
			writer, _ := beginCredentialTransaction(t, ctx, database, "carol", "ALPHA")
			stampCommentExec(t, ctx, writer, table.insert, []string{otherStampComment, racedComment, racedComment, otherStampComment}, []string{"a", "b", "c", "d"}, nil)
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireStampCommentKeys(t, database.Pool, table.name, "a=BETA,b=ALPHA,c=ALPHA,d=BETA")
		})
	}
}

func TestCommentBlockInsertOrdersAConcurrentMove(t *testing.T) {
	t.Parallel()
	for _, table := range stampCommentBlockTables {
		for _, timing := range []string{"before", "during", "during a forged insert", "after"} {
			t.Run(table.name+"/"+timing, func(t *testing.T) {
				ctx := testwait.Context(t)
				database := seedStampComments(t)
				if timing == "during a forged insert" {
					dropStampCommentForeignKey(t, database, table.name)
				}
				mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				parents, blocks := []string{racedComment, racedComment}, []string{"a", "b"}
				if timing == "after" {
					stampCommentExec(t, ctx, writer, table.insert, parents, blocks, nil)
					moving := startRowSecurityStatement(t, ctx, mover, moveStampComment, racedComment)
					if err, early := awaitBlockedBy(t, database, writerPID, moverPID, moving); early {
						t.Fatalf("move did not wait for the insert: %v", err)
					}
					if err := writer.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if err := finishPropagationRequest(t, mover, moving, "move after the insert commits"); err != nil {
						t.Fatal(err)
					}
				} else {
					stampCommentExec(t, ctx, mover, moveStampComment, racedComment)
					if timing == "before" {
						if err := mover.Commit(ctx); err != nil {
							t.Fatal(err)
						}
						stampCommentExec(t, ctx, writer, table.insert, parents, blocks, nil)
						if err := writer.Commit(ctx); err != nil {
							t.Fatal(err)
						}
					} else {
						if timing == "during a forged insert" {
							stampCommentExec(t, ctx, writer, setStampComment, racedComment+":ALPHA")
						}
						inserting := startRowSecurityStatement(t, ctx, writer, table.insert, parents, blocks, nil)
						if err, early := awaitBlockedBy(t, database, moverPID, writerPID, inserting); early {
							t.Fatalf("insert did not wait for the move: %v", err)
						}
						if err := mover.Commit(ctx); err != nil {
							t.Fatal(err)
						}
						if timing == "during a forged insert" {
							err := testwait.Receive(t, "the check after the move commits", inserting)
							if !rejectedStampCommentKey(err) {
								t.Fatalf("a previously correct cached key was not rejected: %v", err)
							}
							requireStampCommentKeys(t, database.Pool, table.name, "")
							return
						}
						if err := finishPropagationRequest(t, writer, inserting, "insert after the move commits"); err != nil {
							t.Fatal(err)
						}
					}
				}
				requireStampCommentKeys(t, database.Pool, table.name, "a=BETA,b=BETA")
			})
		}
	}
}

func dropStampCommentForeignKey(t *testing.T, database *Store, table string) {
	t.Helper()
	changeRow(t, database, fmt.Sprintf(`alter table %s drop constraint %s_comment_id_fkey`, table, table))
}

func TestCommentBlockInsertDistinguishesAnUnfilledAndAMissingComment(t *testing.T) {
	t.Parallel()
	for _, table := range stampCommentBlockTables {
		t.Run(table.name, func(t *testing.T) {
			ctx := t.Context()
			database := seedStampComments(t)
			stripRowSecurityProtection(t, database, []string{"comments"})
			dropStampCommentForeignKey(t, database, table.name)
			const missing = "94000000-0000-4000-8000-000000000006"
			tx, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			stampCommentExec(t, ctx, tx, table.insert, []string{racedComment, racedComment, missing, missing}, []string{"a", "b", "c", "d"}, "GAMMA")
			requireStampCommentKeys(t, tx, table.name, "a=<null>,b=<null>,c=!,d=!")
		})
	}
}

func TestCommentProjectMovesConflictWithAKeyShareLock(t *testing.T) {
	t.Parallel()
	const document = `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, $2, 'stamp-document', 'Stamp document', 'doc', '{"kind":"user","id":"carol"}')`
	const documentID = "94000000-0000-4000-8000-000000000007"
	for _, path := range []string{"direct issue", "direct document", "document project", "file version", "active first fill", "before first fill starts"} {
		t.Run(path, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := seedStampComments(t)
			move, arg, want, locks := moveStampComment, racedComment, "BETA", true
			switch path {
			case "direct document":
				changeRow(t, database, document, documentID, "BETA")
				move = `update comments set issue_key = null, artifact_id = '` + documentID + `' where id = $1`
			case "document project":
				changeRow(t, database, document, documentID, "ALPHA")
				changeRow(t, database, `update comments set issue_key = null, artifact_id = $2 where id = $1`, racedComment, documentID)
				move, arg = `update artifacts set project_key = 'BETA' where id = $1`, documentID
			case "file version":
				changeRow(t, database, `update comments set issue_key = null, artifact_id = $2 where id = $1`, racedComment, racedFile)
				move, arg = `insert into artifact_versions (artifact_id, number, authors)
					values ($1, 2, '[{"kind":"user","id":"carol","project":"BETA"}]')`, racedFile
			case "active first fill", "before first fill starts":
				stripRowSecurityProtection(t, database, []string{"comments"})
				move, want = `update comments set project_key = project_key where id = $1`, "ALPHA"
				changeRow(t, database, `delete from key_fills`)
				if path == "active first fill" {
					changeRow(t, database, `insert into key_fills (table_name, started_at) values ('comment_blocks', now()), ('comment_block_texts', now())`)
				} else {
					locks = false
				}
			}
			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			stampCommentExec(t, ctx, holder, `select from comments where id = $1 for key share`, racedComment)
			mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if path == "file version" {
				if err := asCredential(ctx, mover, "carol", "BETA"); err != nil {
					t.Fatal(err)
				}
			}
			moved := startRowSecurityStatement(t, ctx, mover, move, arg)
			err, early := awaitBlockedBy(t, database, holderPID, moverPID, moved)
			if early == locks {
				t.Fatalf("the move finished before the key-share lock was released: %t, want %t (%v)", early, !locks, err)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !early {
				if err := testwait.Receive(t, "the move after the key-share lock is released", moved); err != nil {
					t.Fatal(err)
				}
			}
			if err := mover.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(c) from comments c where id = $1`, racedComment), `{"project_key":"`+want+`"}`)
		})
	}
}

func TestCommentBlockInsertCheckRunsAsTableOwner(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, table := range stampCommentBlockTables {
		var owns bool
		err := database.Pool.QueryRow(t.Context(), `select p.prosecdef and p.proowner = c.relowner
			from pg_trigger g join pg_class c on c.oid = g.tgrelid join pg_proc p on p.oid = g.tgfoid
			where g.tgrelid = $1::regclass and g.tgname = 'zz_row_security_check_insert'`, table.name).Scan(&owns)
		if err != nil || !owns {
			t.Errorf("%s check owned by its table owner = %t: %v", table.name, owns, err)
		}
	}
}
