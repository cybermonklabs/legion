package embedqueue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// holdOwnerKey holds the meaning vector owner key of kind and owner exclusively at session level on
// a connection of its own, as the fill or an owner repair holds it, and answers its release.
func holdOwnerKey(t *testing.T, database *store.Store, kind, owner string) (release func()) {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const key = `hashtextextended('meaning_vectors:' || $1::text || '/' || $2::text, 0)`
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(`+key+`)`, kind, owner); err != nil {
		conn.Release()
		t.Fatal(err)
	}
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		if _, err := conn.Exec(ctx, `select pg_advisory_unlock(`+key+`)`, kind, owner); err != nil {
			t.Errorf("release the owner key: %v", err)
		}
		conn.Release()
	}
	t.Cleanup(release)
	return release
}

// A commit whose row's owner key the fill holds writes nothing and waits for nothing: the row stays
// pending under its claim, and a commit once the key is free writes it.
func TestACommitRefusedItsOwnersKeyLeavesTheRowPendingWithoutWaiting(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const owner = "comment/0c0c0c0c-0c0c-4c0c-8c0c-0c0c0c0c0c0c"
	mustExec(t, database.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, next_attempt_at)
		values ('comment_block', $1, 'A window of a comment', 'h1', '2020-01-01')`, owner+"#b1")
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
	claimed, _, err := scanPending(ctx, deps)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("scanPending = %v, %v; want the one row", claimed, err)
	}
	release := holdOwnerKey(t, database, "comment_block", owner)
	started := time.Now()
	written, permanent, err := commitEmbeddings(ctx, deps, claimed, fakeVectors(1), nil)
	if err != nil || written != 0 || len(permanent) != 0 {
		t.Fatalf("the commit beside the held key wrote %d (%d permanent), %v; want none and no error", written, len(permanent), err)
	}
	if took := time.Since(started); took > time.Second {
		t.Errorf("the commit beside the held key took %s, want no wait", took)
	}
	var pending bool
	if err := database.Pool.QueryRow(ctx, `select embedded_hash is distinct from content_hash from embeddings where id = $1`, owner+"#b1").Scan(&pending); err != nil || !pending {
		t.Fatalf("the row is pending %t (%v), want it left pending", pending, err)
	}
	release()
	if written, _, err := commitEmbeddings(ctx, deps, claimed, fakeVectors(1), nil); err != nil || written != 1 {
		t.Fatalf("the commit once the key is free wrote %d, %v; want the row", written, err)
	}
}

// A spec version whose issue's owner key the fill holds goes down the owed path: its transaction
// takes the key with a try, leaves the vectorless row as it was and records the issue owed. The
// control takes the try out of the trigger: the version's relabel of the row then waits for the key
// inside the version's transaction, until its lock_timeout.
func TestASpecVersionRefusedItsIssuesOwnerKeyLeavesTheIssueOwed(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		name := "the trigger tries the key"
		if control {
			name = "control: the trigger without its try"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			const key, title = "OWNK-1", "An issue whose owner key the fill holds"
			seedIssue(t, database, "OWNK", key, title)
			document := seedSpec(t, database.Pool, "OWNK", key, "The first spec.")
			// Unlabelled, so the version's enqueue writes its project_key, which runs the relabel's sync.
			mustExec(t, database.Pool, `update embeddings set project_key = null where kind = 'issue' and id = $1`, key)
			if control {
				var definition string
				if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.embeddings_enqueue_issue_spec()'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				const try = ` and pg_try_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || 'issue' || '/' || split_part(v_key, '#', 1), 0))`
				if !strings.Contains(definition, try) {
					t.Fatalf("embeddings_enqueue_issue_spec holds no try of the key:\n%s", definition)
				}
				mustExec(t, database.Pool, strings.Replace(definition, try, "", 1))
			}
			xmin, ctid := issueRowVersion(t, database, key)
			holdOwnerKey(t, database, "issue", key)
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			mustExec(t, tx, `set local lock_timeout = '2s'`)
			started := time.Now()
			_, err = tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'The spec beside the held key.', '[]')`, document)
			if control {
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
					t.Fatalf("control: the version beside the held key answered %v, want the key's wait ended at its lock_timeout (55P03)", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the version beside the held key: %v", err)
			}
			if took := time.Since(started); took > time.Second {
				t.Errorf("the version beside the held key took %s, want no wait", took)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if gotXmin, gotCtid := issueRowVersion(t, database, key); gotXmin != xmin || gotCtid != ctid {
				t.Errorf("the version wrote the row whose key was held: xmin %s ctid %s became %s %s", xmin, ctid, gotXmin, gotCtid)
			}
			if !issueOwed(t, database, key) {
				t.Fatal("the version beside the held key left the issue owed nothing")
			}
		})
	}
}
