package docs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// movedEmbeddingsBatchRows is the most vector rows one batch of the moved posts' window copy
// copies, as embedqueue's commitChunkRows bounds one embed commit: each copied vector is a graph
// insert into its project's HNSW index inside the batch's statement (59 ms a vector on the
// production prototype, 276 ms on a loaded host), so a batch holds its owners' keys and owner
// locks, which writers of those posts wait for, for a few graph inserts at most.
const movedEmbeddingsBatchRows = 3

// movedEmbeddingsBudget is how long one run of the copy (CopyMovedEmbeddings) goes on starting
// batches. The moved posts' tick runs it as an arm of its own (ReconcileMovedPosts), so a backlog
// holds the moved-posts lease this long a tick at most; a run that stops with rows left makes the
// tick full, and the next tick comes blockIndexStep later.
const movedEmbeddingsBudget = 5 * time.Second

// movedBatch is how one batch of the copy ended.
type movedBatch int

const (
	// movedBatchCopied copied the rows it listed and moved the cursor past them.
	movedBatchCopied movedBatch = iota
	// movedBatchHeld met an owner lock, a key or a park twin another transaction holds, and wrote
	// and kept nothing, so a writer of those posts never waits for it; the next tick tries again.
	movedBatchHeld
	// movedBatchEnded found no row past the cursor and recorded the copy's end (ended).
	movedBatchEnded
)

// selectMovedEmbeddingsBatch lists, past the cursor $1, at most $2 message_block rows holding a
// vector whose comment_block twin the comment side lacks or holds as a park twin (no vector and no
// embedded hash: the parking migration's twin of a window pending at the migration), in id order,
// which is (owner, window suffix) order since every owner key is 'message/' and a uuid's text. Each
// comes with whether its twin stands and its post's issue and document, from the post's comment
// row, which name the owner lock a writer of the post's windows takes. It takes no lock: what it
// lists is read again under the keys.
var selectMovedEmbeddingsBatch = `
	select m.id, t.id is not null, c.issue_key, c.artifact_id::text
	from embeddings m
	left join embeddings t on t.kind = 'comment_block' and t.id = 'comment/' || substr(m.id, 9)
	left join comments c on c.id = ` + store.CastableUUID(`substr(split_part(m.id, '#', 1), 9)`) + `
	where m.kind = 'message_block' and m.id > $1 and m.embedding is not null
	  and (t.id is null or (t.embedding is null and t.embedded_hash is null))
	order by m.id
	limit $2`

// tryMovedKeys tries, without waiting, each key of $1 exclusively, and answers how many another
// transaction holds.
const tryMovedKeys = `
	select count(*) filter (where not held)
	from (select pg_try_advisory_xact_lock(hashtextextended(k, 0)) as held from unnest($1::text[]) as k) tried`

// lockParkTwins locks, without waiting, the park twins of $1 the batch will fill, and answers how
// many it locked.
const lockParkTwins = `
	select count(*) from (
		select from embeddings where kind = 'comment_block' and id = any($1::text[])
		for update skip locked
	) locked`

// insertMovedTwins inserts, for each message_block row of $1 that still holds a vector, its
// comment_block twin with every column of the pair: its embedded_at among them, since a reader at
// a cut keeps a window only where embedded_at is at or before the cut, and a twin stamped at the
// copy would hide the post at every cut before it. A pending twin is due now. A twin a build wrote
// since the batch listed its rows is kept (on conflict do nothing), and a row a build removed is
// not there to copy.
const insertMovedTwins = `
	insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding,
		embedded_at, created_at, dead, dead_model, covers, project_key, next_attempt_at, pending_since)
	select 'comment_block', 'comment/' || substr(m.id, 9), m.text_snapshot, m.content_hash,
	       m.embedded_hash, m.model, m.embedding, m.embedded_at, m.created_at, m.dead, m.dead_model,
	       (select array_agg(regexp_replace(e, '^message/', 'comment/') order by o)
	        from unnest(m.covers) with ordinality as u (e, o)),
	       embeddings_owner_project_key('comment_block', 'comment/' || substr(m.id, 9)),
	       now(), m.pending_since
	from embeddings m
	where m.kind = 'message_block' and m.id = any($1::text[]) and m.embedding is not null
	on conflict (kind, id) do nothing`

// fillParkTwins writes onto each park twin of $1 that no embed has written since it was listed
// its message_block row's vector, model, embedded hash and embedded_at, as the copy writes every
// other copied vector; a twin an embed wrote first is left as it stands.
const fillParkTwins = `
	update embeddings t
	set embedding = m.embedding, model = m.model, embedded_hash = m.embedded_hash, embedded_at = m.embedded_at
	from embeddings m
	where t.kind = 'comment_block' and t.id = any($1::text[]) and t.embedding is null and t.embedded_hash is null
	  and m.kind = 'message_block' and m.id = 'message/' || substr(t.id, 9) and m.embedding is not null`

// CopyMovedEmbeddings copies the moved posts' windows from the message side to the comment side,
// release 1's background pass over the embeddings rows, which no migration copies: each copied
// row with a vector fires meaning_vectors_sync, which takes one shared advisory key per owner until
// its transaction commits, out of the lock table every base session needs. It is the one Go reader
// of message-kind embeddings rows, until the message tables are deleted.
//
// It reads embeddings_copy.done first and answers done, sending no other statement, once it is
// set. Otherwise it runs batches (CopyMovedEmbeddingsBatch), each in a transaction of its own that
// it commits, so it holds at most one batch's keys and owner locks at a time, until a batch finds
// no row left, a batch meets a post a writer holds, or movedEmbeddingsBudget has passed. Once a batch
// finds no row left, it settles the copy (store.SettleMovedEmbeddingsCopy, over the search's bound of
// an exact read, store.MovedCommentVectorExactWindows), which sets done once no project above that
// bound is owed its index, and answers what that answers; otherwise it answers not done, and the next
// run, a tick later, goes on from the cursor.
func CopyMovedEmbeddings(ctx context.Context, pool *store.Pool) (done bool, err error) {
	done, _, err = copyMovedEmbeddings(ctx, pool, store.MovedCommentVectorExactWindows)
	return done, err
}

// copyMovedEmbeddings is CopyMovedEmbeddings settling over bound, also answering whether it left
// rows to copy (left): a run that ended with no row left and a project still owed its index is not
// done, yet leaves the moved posts' tick nothing to hurry, so the tick reads left, not done.
func copyMovedEmbeddings(ctx context.Context, pool *store.Pool, bound int) (done, left bool, err error) {
	if err := pool.QueryRow(ctx, `select done from embeddings_copy where singleton`).Scan(&done); err != nil {
		return false, false, fmt.Errorf("read whether the copy of the moved posts' windows is done: %w", err)
	}
	if done {
		return true, false, nil
	}
	deadline := time.Now().Add(movedEmbeddingsBudget)
	for {
		outcome, err := copyMovedEmbeddingsCommitted(ctx, pool)
		switch {
		case err != nil:
			return false, false, err
		case outcome == movedBatchEnded:
			done, err := store.SettleMovedEmbeddingsCopy(ctx, pool, bound)
			return done, false, err
		case outcome == movedBatchHeld, !time.Now().Before(deadline):
			return false, true, nil
		}
	}
}

// copyMovedEmbeddingsCommitted runs one batch in a transaction of its own and commits it.
func copyMovedEmbeddingsCommitted(ctx context.Context, pool *store.Pool) (movedBatch, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin a batch of the copy of the moved posts' windows: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	outcome, err := copyMovedEmbeddingsBatch(ctx, tx)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit a batch of the copy of the moved posts' windows: %w", err)
	}
	return outcome, nil
}

// CopyMovedEmbeddingsBatch is one batch of CopyMovedEmbeddings in tx, a transaction its caller
// holds and commits, and answers whether the copy has reached its end: no row is left past its
// cursor, which the batch records (embeddings_copy.ended). A batch that meets a post a writer holds
// writes nothing and keeps no lock it took, and answers not done.
//
// It takes, under a savepoint it rolls back where it ends early, embeddings_copy's row, then lists
// at most movedEmbeddingsBatchRows rows from the cursor (selectMovedEmbeddingsBatch) and tries,
// without waiting, each post's owner lock (store.TryLockOwners), the lock a window write of the post
// takes before its window statement (refs.WriteItemWindows) and a comment-route delete before it
// writes deleted_at, so the write either finishes before the batch or waits for it before its
// statement reads; then, in one statement, each post's comment-side and message-side keys of
// meaning_vectors_sync (tryMovedKeys), the message-side one being what the key triggers take shared
// before a window write of a moved post; then the park twins it fills, `for update skip locked`.
// Any of these another transaction holds ends the batch. A direct post has no owner lock. It takes
// no lock on a message_block row. Then, under the mirroring guard, so the copy fires no mirror, and
// in statements whose snapshots follow the keys, it inserts the missing twins (insertMovedTwins),
// fills the park twins (fillParkTwins), sets the guard back and moves the cursor to the last row it
// listed.
func CopyMovedEmbeddingsBatch(ctx context.Context, tx pgx.Tx) (done bool, err error) {
	outcome, err := copyMovedEmbeddingsBatch(ctx, tx)
	return outcome == movedBatchEnded, err
}

// copyMovedEmbeddingsBatch is CopyMovedEmbeddingsBatch, answering how the batch ended.
func copyMovedEmbeddingsBatch(ctx context.Context, tx pgx.Tx) (movedBatch, error) {
	batch, err := tx.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("open a batch of the copy of the moved posts' windows: %w", err)
	}
	defer func() { _ = batch.Rollback(ctx) }()
	outcome, err := copyMovedEmbeddingsRows(ctx, batch)
	if err != nil {
		return 0, fmt.Errorf("copy a batch of the moved posts' windows: %w", err)
	}
	if outcome == movedBatchHeld {
		return outcome, nil
	}
	if err := batch.Commit(ctx); err != nil {
		return 0, fmt.Errorf("close a batch of the copy of the moved posts' windows: %w", err)
	}
	return outcome, nil
}

// copyMovedEmbeddingsRows is the batch's statements in tx, the batch's savepoint
// (CopyMovedEmbeddingsBatch).
func copyMovedEmbeddingsRows(ctx context.Context, tx pgx.Tx) (movedBatch, error) {
	var cursor string
	var ended bool
	if err := tx.QueryRow(ctx, `
		select coalesce(cursor, ''), ended from embeddings_copy where singleton for update`).Scan(&cursor, &ended); err != nil {
		return 0, fmt.Errorf("read the copy's cursor: %w", err)
	}
	if ended {
		return movedBatchEnded, nil
	}
	rows, err := tx.Query(ctx, selectMovedEmbeddingsBatch, cursor, movedEmbeddingsBatchRows)
	if err != nil {
		return 0, fmt.Errorf("list the rows past the cursor: %w", err)
	}
	var ids, parked, keys []string
	var owners []store.Owner
	posts := map[string]bool{}
	ownerSeen := map[store.Owner]bool{}
	for rows.Next() {
		var id string
		var twin bool
		var issueKey, artifactID *string
		if err := rows.Scan(&id, &twin, &issueKey, &artifactID); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read a row past the cursor: %w", err)
		}
		ids = append(ids, id)
		post := strings.TrimPrefix(id, "message/")
		if twin {
			parked = append(parked, "comment/"+post)
		}
		if post, _, _ = strings.Cut(post, "#"); !posts[post] {
			posts[post] = true
			keys = append(keys, movedWindowsKey("comment", post), movedWindowsKey("message", post))
		}
		if owner := store.OwnerOf(issueKey, artifactID); owner != nil && !ownerSeen[*owner] {
			ownerSeen[*owner] = true
			owners = append(owners, *owner)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("list the rows past the cursor: %w", err)
	}
	if len(ids) == 0 {
		if _, err := tx.Exec(ctx, `update embeddings_copy set ended = true where singleton`); err != nil {
			return 0, fmt.Errorf("record the copy's end: %w", err)
		}
		return movedBatchEnded, nil
	}

	taken, err := store.TryLockOwners(ctx, tx, owners...)
	if err != nil {
		return 0, err
	}
	if len(taken) < len(owners) {
		return movedBatchHeld, nil
	}
	var refused int
	if err := tx.QueryRow(ctx, tryMovedKeys, keys).Scan(&refused); err != nil {
		return 0, fmt.Errorf("try the posts' keys: %w", err)
	}
	if refused > 0 {
		return movedBatchHeld, nil
	}
	if len(parked) > 0 {
		var locked int
		if err := tx.QueryRow(ctx, lockParkTwins, parked).Scan(&locked); err != nil {
			return 0, fmt.Errorf("lock the park twins: %w", err)
		}
		if locked < len(parked) {
			return movedBatchHeld, nil
		}
	}

	var guard string
	if err := tx.QueryRow(ctx, `select coalesce(current_setting('dispatch.mirroring', true), '')`).Scan(&guard); err != nil {
		return 0, fmt.Errorf("read the mirroring guard: %w", err)
	}
	writes := &pgx.Batch{}
	writes.Queue(`select set_config('dispatch.mirroring', 'on', true)`)
	writes.Queue(insertMovedTwins, ids)
	writes.Queue(fillParkTwins, parked)
	writes.Queue(`select set_config('dispatch.mirroring', $1, true)`, guard)
	writes.Queue(`update embeddings_copy set cursor = $1 where singleton`, ids[len(ids)-1])
	if err := tx.SendBatch(ctx, writes).Close(); err != nil {
		return 0, fmt.Errorf("write the twins: %w", err)
	}
	return movedBatchCopied, nil
}

// movedWindowsKey is the text whose hashtextextended is the advisory key meaning_vectors_sync takes
// for the windows of post on side ("message" or "comment"): the key the copy tries exclusively and
// the key triggers take shared on the message side.
func movedWindowsKey(side, post string) string {
	return "meaning_vectors:" + side + "_block/" + side + "/" + post
}
