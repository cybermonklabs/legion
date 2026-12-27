package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/poolguard"
)

// The copy of the moved posts carries every message and each row that names one to the comment
// side, by storetest.MovedPairs' rules, as the mirror triggers carry a write: every message becomes
// the comment of the same id, and each pair's rows their comment-side twins. It runs after every
// migration of release 1, in committed batches, as the release pass moved-posts-copy
// (cmd/dispatch's releasePasses), so it holds no lock on a base row for longer than one batch: each
// batch reads its source rows `for share` (or `for update`, where it writes them), so a base write
// of a row in the batch either committed before the batch locked it, which the batch then reads as
// it stands, or waits for the batch to commit and then reaches the comment side through the mirror.
// The mirror triggers and their arm (20261224170109) are migrations before it, so a base write
// between two batches, or to a row no batch has reached yet, is carried by the mirror, a message
// whole with its thread first. Each batch writes only rows whose two sides differ (`is distinct
// from`), so a row a trigger carried first is made equal, an equal one is not written, and a batch
// that runs again changes nothing.
//
// Each batch runs under the mirroring guard (dispatch.mirroring, transaction-local), so it fires no
// mirror and rewrites no message-side row, and the comments' owed-record triggers owe nothing for a
// carried comment: a base tick between two steps indexes and re-windows no moved post. A batch takes
// the copy's record (moved_posts_copy) `for update` before any base row, which orders batches of
// processes that run the pass at once, and reads its step and cursor there; it records its last key
// in the same transaction, so a process stopped between two batches leaves the next one to the next
// run. Half a second of lock_timeout, shorter than deadlock_timeout, ends a lock cycle with a base
// transaction as a lock timeout (55P03), not a deadlock; the batch rolls back and runs again.
//
// The steps run in order, each to its end before the next starts: the copy of messages first, by
// depth in each thread, roots first, since reply_to and answers are foreign keys that cannot be
// deferred and a message's created_at is its writer's transaction start, which can precede its
// parent's; then the park and twins of the pending windows, which need each twin's comment; then the
// copy of each other pair, the block states before the blocks, whose changed_revision they give.

// MovedPostsCopyStep names one step of the copy, as moved_posts_copy.step records it.
type MovedPostsCopyStep string

// The steps a caller stops at by name (MovedPostsCopyStop): the copy of the messages' comments,
// the last step of the copy of messages, the park and twins of the pending windows, the last step
// of the copy of the attempts, and the copy of the block states, which queues the texts each
// copied revision owes.
const (
	MovedPostsCopyComments    MovedPostsCopyStep = "comments"
	MovedPostsCopyMessages    MovedPostsCopyStep = "comment_block_texts_of_deleted"
	MovedPostsCopyWindows     MovedPostsCopyStep = "embeddings_park_and_twin"
	MovedPostsCopyAttempts    MovedPostsCopyStep = "comment_delivery_aliases"
	MovedPostsCopyBlockStates MovedPostsCopyStep = "comment_block_state"
)

// A batch that meets a held lock (55P03 past its lock_timeout) or ends a deadlock (40P01) rolls back
// and runs again from the copy's last commit, after movedPostsCopyLockRetry, doubled for each further
// try up to movedPostsCopyLockRetryMax. A batch that fails so copyBatchRetries times in a row, or
// fails any other way, fails the run.
const (
	movedPostsCopyLockRetry    = 20 * time.Millisecond
	movedPostsCopyLockRetryMax = time.Second
	copyBatchRetries           = 10
)

// movedPostsCopyHold is how long a batch of the copy is to hold its rows, since a base write to a
// row a batch holds waits for that batch to commit. Each step's first batch reads its measured
// size (copyStep.batch), the most any of its batches reads; each later batch's size follows the
// hold of the one before (nextMovedPostsCopyBatch), never below the step's floor
// (movedPostsCopyFloor).
const movedPostsCopyHold = 500 * time.Millisecond

// nextMovedPostsCopyBatch is the size of a step's next batch after one of rows rows held them for
// held: half after a hold past target, never below floor; up to double after a hold under half of
// target, never above ceiling; and rows after any other.
func nextMovedPostsCopyBatch(rows int, held, target time.Duration, floor, ceiling int) int {
	switch {
	case held > target:
		return max(rows/2, floor)
	case held < target/2:
		return min(rows*2, ceiling)
	}
	return rows
}

// movedPostsCopyFloor is the floor of the batch size of a step whose measured size is ceiling: a
// sixteenth of it, four halvings, and at least one row. A hold past the target that four halvings
// do not end is a wait for a base writer's lock, which the batch's lock_timeout ends, not a cost a
// smaller batch saves.
func movedPostsCopyFloor(ceiling int) int {
	return max(ceiling/16, 1)
}

// copyStep is one step of the copy. A step with keys runs its statement in batches by keyset: the
// statement takes the cursor's keys as $1..$n (all null before the first batch) and the batch's size
// as $n+1, and answers one row, the count of the batch's source rows with the batch's last key as
// text, or no row where the batch read none. A batch that read fewer rows than its size ends the
// step: a source row past its snapshot was written after the arm, so the mirror carries it, as it
// carries a write to a row no batch has reached. A step with no keys runs its statement once.
type copyStep struct {
	name  MovedPostsCopyStep
	keys  int
	batch int
	sql   string
}

// movedPostsCopySteps is the copy, in order. Each step's batch size, its first batch's and the
// most any of its batches reads, is the size measured to hold its rows for movedPostsCopyHold over
// 100,000 messages and 250,000 other comments (store README, "Every stored message is a comment
// with the same id"); nextMovedPostsCopyBatch sizes each later batch by the hold of the one before.
var movedPostsCopySteps = []copyStep{
	{name: "message_threads", sql: `
		insert into moved_posts_copy_threads (id, depth, created_at)
		with recursive thread (id, depth) as (
		  select m.id, 0 from messages m where m.in_reply_to is null
		  union all
		  select r.id, t.depth + 1 from messages r join thread t on r.in_reply_to = t.id
		)
		select t.id, t.depth, m.created_at from thread t join messages m on m.id = t.id
		on conflict (id) do nothing`},
	// A comment takes answers as its message's parent and reply_to as the head of its thread: its
	// root, or for a message more than 64 replies deep the message 64 steps up, where the mirror's
	// walk (mirror_thread_head) and the base's thread record stop, so the carried reply's thread
	// record names the thread the base's does. Its owner comes from the head through the functions
	// the mirror uses (20261224170020). comments.moved is set on every carried row, also on a comment
	// the mirror inserted first, and a comment with no issue whose owner the mirror already moved
	// keeps it.
	{name: "comments", keys: 3, batch: 500, sql: `
		with batch as (
		  select t.depth, t.created_at, t.id from moved_posts_copy_threads t
		  where $1::integer is null or (t.depth, t.created_at, t.id) > ($1::integer, $2::timestamptz, $3::uuid)
		  order by t.depth, t.created_at, t.id
		  limit $4
		),
		source as (
		  select m.id, m.issue_key, m.author, m.body, m.created_at, m.in_reply_to, mirror_thread_head(m.id) as head,
		         m.broadcast_id, m.broadcast_position, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by,
		         m.replies_to_quote, m.replies_to_occurrence, m.target, b.depth
		  from batch b join messages m on m.id = b.id
		  for share of m
		),
		written as (
		  insert into comments as c (id, issue_key, author, body, created_at, answers, reply_to, direct_session_id, carried_role,
		                             broadcast_id, broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by,
		                             replies_to_quote, replies_to_occurrence, moved, send_key_form, attempt_import_target,
		                             attempt_import_through)
		  select s.id, s.issue_key, s.author, s.body, s.created_at, s.in_reply_to, nullif(s.head, s.id),
		         mirror_message_owner(s.head), mirror_message_carried_role(s.head),
		         s.broadcast_id, s.broadcast_position, regexp_replace(s.replies_to_block, '^message/', 'comment/'),
		         s.edited_at, s.deleted_at, s.deleted_by, s.replies_to_quote, s.replies_to_occurrence, true, 'message',
		         s.target,
		         coalesce((select max(d.attempt) from message_deliveries d where d.message_id = s.id), 0)
		  from source s
		  order by s.depth, s.created_at, s.id
		  on conflict (id) do update set
		    issue_key = excluded.issue_key, author = excluded.author, body = excluded.body, created_at = excluded.created_at,
		    answers = excluded.answers, reply_to = excluded.reply_to,
		    direct_session_id = case when excluded.issue_key is null then coalesce(c.direct_session_id, excluded.direct_session_id) end,
		    carried_role = excluded.carried_role,
		    broadcast_id = excluded.broadcast_id, broadcast_position = excluded.broadcast_position,
		    replies_to_block = excluded.replies_to_block, edited_at = excluded.edited_at, deleted_at = excluded.deleted_at,
		    deleted_by = excluded.deleted_by, replies_to_quote = excluded.replies_to_quote,
		    replies_to_occurrence = excluded.replies_to_occurrence, moved = true
		  where (c.issue_key, c.author, c.body, c.created_at, c.answers, c.reply_to, c.direct_session_id, c.carried_role,
		         c.broadcast_id, c.broadcast_position, c.replies_to_block, c.edited_at, c.deleted_at, c.deleted_by,
		         c.replies_to_quote, c.replies_to_occurrence, c.moved)
		        is distinct from
		        (excluded.issue_key, excluded.author, excluded.body, excluded.created_at, excluded.answers, excluded.reply_to,
		         case when excluded.issue_key is null then coalesce(c.direct_session_id, excluded.direct_session_id) end,
		         excluded.carried_role, excluded.broadcast_id,
		         excluded.broadcast_position, excluded.replies_to_block, excluded.edited_at, excluded.deleted_at,
		         excluded.deleted_by, excluded.replies_to_quote, excluded.replies_to_occurrence, true)
		)
		select count(*) over (), depth::text, created_at::text, id::text from batch
		order by depth desc, created_at desc, id desc limit 1`},
	{name: "comments_without_root", keys: 1, batch: 1000, sql: movedRootlessComments},
	{name: "comments_without_root_answers", keys: 1, batch: 1000, sql: movedThreadWalk + `,
		batch as (
		  select m.id, m.in_reply_to from messages m
		  where not exists (select from thread t where t.id = m.id) and ($1::uuid is null or m.id > $1::uuid)
		  order by m.id limit $2
		),
		answered as (
		  update comments c set answers = b.in_reply_to, reply_to = null
		  from batch b
		  where c.id = b.id and (c.answers, c.reply_to) is distinct from (b.in_reply_to, null::uuid)
		)
		select count(*) over (), id::text from batch order by id desc limit 1`},
	// For a message deleted before the copy, the comment's recorded block texts are cleared and its
	// queued revisions deleted, as refs.TombstoneItem does.
	{name: MovedPostsCopyMessages, keys: 1, batch: 5000, sql: `
		with batch as (
		  select m.id from messages m
		  where m.deleted_at is not null and ($1::uuid is null or m.id > $1::uuid)
		  order by m.id limit $2
		),
		cleared as (update comment_block_texts t set text = null from batch b where t.comment_id = b.id and t.text is not null),
		dropped as (delete from comment_block_texts_owed o using batch b where o.comment_id = b.id)
		select count(*) over (), id::text from batch order by id desc limit 1`},
	// Parks the pending message-side windows that stand and gives each pending message_block row of
	// a moved post a comment_block twin with no vector, its dead state copied; its comment stands, so
	// its project_key is labelled from it (embeddings_owner_project_key). The parking trigger
	// (20261224170054) parks each pending row written since it stands, and the windows' mirror twins
	// a window written on either side of a moved post; a twin that stands is kept. The batch holds
	// the pending rows `for update`, which the base's embed scan skips (`for update skip locked`), so
	// no embed of a parked row's text commits while its twin is made. The embedded rows are copied by
	// the vector copy of this release (docs.CopyMovedEmbeddings), since each copied vector takes a key
	// and a graph insert of meaning_vectors.
	{name: MovedPostsCopyWindows, keys: 2, batch: 1000, sql: `
		with pending as (
		  select e.kind, e.id, e.text_snapshot, e.content_hash, e.covers, e.dead, e.dead_model, e.created_at, e.next_attempt_at
		  from embeddings e
		  where e.kind in ('message', 'message_block') and e.embedded_hash is distinct from e.content_hash
		    and ($1::text is null or (e.kind, e.id) > ($1::text, $2::text))
		  order by e.kind, e.id limit $3
		  for update of e
		),
		parked as (
		  update embeddings e set next_attempt_at = '9999-12-31 00:00:00+00'
		  from pending p
		  where e.kind = p.kind and e.id = p.id and e.next_attempt_at is distinct from '9999-12-31 00:00:00+00'
		),
		twins as (
		  insert into embeddings (kind, id, text_snapshot, content_hash, covers, dead, dead_model, created_at, next_attempt_at)
		  select 'comment_block', mirror_window_twin(p.id, 'comment'), p.text_snapshot, p.content_hash,
		         (select array_agg(mirror_window_twin(c.e, 'comment') order by c.o) from unnest(p.covers) with ordinality as c(e, o)),
		         p.dead, p.dead_model, p.created_at, greatest(now(), p.next_attempt_at)
		  from pending p
		  join comments k on k.id = mirror_window_owner(p.id) and k.moved
		  where p.kind = 'message_block'
		  on conflict (kind, id) do nothing
		)
		select count(*) over (), kind, id from pending order by kind desc, id desc limit 1`},
	// A message with a target and an attempt gives its comment the mention of that target, with the
	// delivery of its first attempt and, for session:<id>, that session as resolved_session_id.
	{name: "comment_mentions", keys: 1, batch: 5000, sql: `
		with batch as (
		  select m.id, m.target from messages m
		  where m.target is not null and ($1::uuid is null or m.id > $1::uuid)
		  order by m.id limit $2
		  for share of m
		),
		written as (
		  insert into comment_mentions as c (comment_id, target, delivery, resolved_session_id)
		  select b.id, b.target, f.delivery, case when b.target like 'session:%' then substring(b.target from 9) end
		  from batch b
		  cross join lateral (
		    select d.delivery from message_deliveries d join comments k on k.id = d.message_id
		    where d.message_id = b.id and (d.comment_target = b.target
		      or (d.comment_target is null and d.comment_attempt is null
		        and k.attempt_import_target = b.target and d.attempt <= k.attempt_import_through))
		    order by d.attempt limit 1
		  ) f
		  on conflict (comment_id, target) do update
		    set delivery = excluded.delivery, resolved_session_id = coalesce(excluded.resolved_session_id, c.resolved_session_id)
		    where (c.delivery, c.resolved_session_id)
		          is distinct from (excluded.delivery, coalesce(excluded.resolved_session_id, c.resolved_session_id))
		)
		select count(*) over (), id::text from batch order by id desc limit 1`},
	{name: "comment_deliveries", keys: 2, batch: 2500, sql: `
		with batch as (
		  select d.message_id, d.attempt from message_deliveries d
		  where $1::uuid is null or (d.message_id, d.attempt) > ($1::uuid, $2::integer)
		  order by d.message_id, d.attempt limit $3
		  for share of d
		),
		copied as materialized (
		  select d.message_id, d.attempt, public.mirror_message_delivery_to_comment(d.message_id, d.attempt)
		  from batch d order by d.message_id, d.attempt
		)
		select count(*) over (), message_id::text, attempt::text from copied
		order by message_id desc, attempt desc limit 1`},
	{name: MovedPostsCopyAttempts, keys: 1, batch: 32, sql: `
		select batch.comment_id::text from (
		  select distinct d.comment_id from comment_deliveries d
		  join comments c on c.id = d.comment_id
		  where d.post_attempt is null
		    and ($1::uuid is null or d.comment_id > $1::uuid and c.id > $1::uuid)
		    and (d.target = c.attempt_import_target and d.attempt <= c.attempt_import_through) is not true
		  order by d.comment_id limit $2
		) batch order by batch.comment_id`},
	// Each message's block state becomes its comment's, owed_at, windows_owed_at and body_sha256 with
	// it, so a moved post's comment owes an index or windows exactly while its message does. revision
	// is 1 at the copy for a post the base indexed (body_sha256 set, or a block held), 0 for one it
	// never indexed; a state an earlier trigger carried and a later index missed, whose body_sha256 or
	// blocks differ from the message's, takes the next revision; next_block is one past the highest
	// block number either side holds, removed blocks included, so a later comment index takes no
	// carried id. A revision the copy makes of a post that is indexed and not deleted queues its row
	// of comment_block_texts_owed (20261224170020): the sum of the body at the copy, and the blocks
	// that revision writes or removes, each block_id with its text_sha256, null for a removed one.
	// Release 1's texts arm, and the pass's drain after the copy (docs.DrainCopiedBlockTexts), record
	// each listed block's text from that body, since SQL cannot split a body as itemblocks.Split
	// does. A revision already queued stands. Each post's changed blocks are aggregated once and
	// joined by its id: a subquery for each post would read all of changed for each post.
	{name: "comment_block_state", keys: 1, batch: 5000, sql: `
		with source as (
		  select s.message_id, s.body_sha256, s.owed_at, s.windows_owed_at
		  from message_block_state s
		  where $1::uuid is null or s.message_id > $1::uuid
		  order by s.message_id limit $2
		  for share of s
		),
		changed as (
		  select b.message_id, b.block_id, case when b.removed_at is null then b.text_sha256 end as text_sha256
		  from source s
		  join message_blocks b on b.message_id = s.message_id
		  left join comment_blocks cb on cb.comment_id = b.message_id and cb.block_id = b.block_id
		  where cb.comment_id is null
		     or (b.removed_at is null and (cb.removed_at is not null or cb.text_sha256 is distinct from b.text_sha256))
		     or (b.removed_at is not null and cb.removed_at is null)
		),
		listed as (
		  select k.message_id,
		         jsonb_agg(jsonb_build_object('block_id', k.block_id, 'text_sha256', k.text_sha256) order by k.block_id) as blocks
		  from changed k
		  group by k.message_id
		),
		planned as (
		  select s.message_id, s.body_sha256, s.owed_at, s.windows_owed_at, cs.revision as stood_revision, l.blocks,
		         case
		           when cs.comment_id is null then
		             case when s.body_sha256 is not null or exists (select from message_blocks b where b.message_id = s.message_id)
		                  then 1 else 0 end
		           when (s.body_sha256 is not null and cs.body_sha256 is distinct from s.body_sha256)
		                or l.message_id is not null then cs.revision + 1
		           else greatest(cs.revision, case when s.body_sha256 is not null then 1 else 0 end)
		         end as revision,
		         greatest(coalesce(cs.next_block, 1),
		                  1 + coalesce((select max(substring(b.block_id from '^b([0-9]+)$')::integer)
		                                from message_blocks b where b.message_id = s.message_id), 0),
		                  1 + coalesce((select max(substring(b.block_id from '^b([0-9]+)$')::integer)
		                                from comment_blocks b where b.comment_id = s.message_id), 0)) as next_block
		  from source s
		  left join comment_block_state cs on cs.comment_id = s.message_id
		  left join listed l on l.message_id = s.message_id
		),
		written as (
		  insert into comment_block_state as c (comment_id, revision, next_block, body_sha256, owed_at, windows_owed_at)
		  select p.message_id, p.revision, p.next_block, p.body_sha256, p.owed_at, p.windows_owed_at from planned p
		  on conflict (comment_id) do update set
		    revision = excluded.revision, next_block = excluded.next_block, body_sha256 = excluded.body_sha256,
		    owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at
		  where (c.revision, c.next_block, c.body_sha256, c.owed_at, c.windows_owed_at)
		        is distinct from
		        (excluded.revision, excluded.next_block, excluded.body_sha256, excluded.owed_at, excluded.windows_owed_at)
		  returning c.comment_id
		),
		queued as (
		  insert into comment_block_texts_owed (comment_id, revision, body_sha256, blocks)
		  select p.message_id, p.revision, encode(sha256(convert_to(m.body, 'UTF8')), 'hex'), coalesce(p.blocks, '[]'::jsonb)
		  from written w
		  join planned p on p.message_id = w.comment_id
		  join messages m on m.id = p.message_id
		  where p.revision > coalesce(p.stood_revision, 0) and p.body_sha256 is not null and m.deleted_at is null
		  on conflict (comment_id, revision) do nothing
		)
		select count(*) over (), message_id::text from source order by message_id desc limit 1`},
	// Each block of a message becomes the block of its comment with the same id and every column of
	// the pair, node_id as comment/<id>#<block>. A new block, one whose text changed, and one restored
	// takes as its changed_revision the revision the copy of the block states gave the comment, which
	// owes its text; a block whose text stands keeps its own, as the comment side's own index keeps an
	// unchanged block's. A block of a moved post's comment that the message no longer holds is deleted.
	{name: "comment_blocks", keys: 2, batch: 10000, sql: `
		with batch as (
		  select b.message_id, b.block_id, b.node_id, b.position, b.type, b.text_sha256, b.excerpt, b.created_at, b.made_at,
		         b.changed_at, b.removed_at
		  from message_blocks b
		  where $1::uuid is null or (b.message_id, b.block_id) > ($1::uuid, $2::text)
		  order by b.message_id, b.block_id limit $3
		  for share of b
		),
		written as (
		  insert into comment_blocks as c (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
		                                   changed_revision, changed_at, removed_at)
		  select b.message_id, b.block_id, regexp_replace(b.node_id, '^message/', 'comment/'), b.position, b.type, b.text_sha256,
		         b.excerpt, b.created_at, b.made_at,
		         case
		           when cb.comment_id is null
		                or (b.removed_at is null and (cb.removed_at is not null or cb.text_sha256 is distinct from b.text_sha256))
		             then greatest(coalesce(s.revision, 1), 1)
		           else cb.changed_revision
		         end,
		         b.changed_at, b.removed_at
		  from batch b
		  left join comment_blocks cb on cb.comment_id = b.message_id and cb.block_id = b.block_id
		  left join comment_block_state s on s.comment_id = b.message_id
		  on conflict (comment_id, block_id) do update set
		    node_id = excluded.node_id, position = excluded.position, type = excluded.type, text_sha256 = excluded.text_sha256,
		    excerpt = excluded.excerpt, created_at = excluded.created_at, made_at = excluded.made_at,
		    changed_revision = excluded.changed_revision, changed_at = excluded.changed_at, removed_at = excluded.removed_at
		  where (c.node_id, c.position, c.type, c.text_sha256, c.excerpt, c.created_at, c.made_at, c.changed_revision, c.changed_at,
		         c.removed_at)
		        is distinct from
		        (excluded.node_id, excluded.position, excluded.type, excluded.text_sha256, excluded.excerpt, excluded.created_at,
		         excluded.made_at, excluded.changed_revision, excluded.changed_at, excluded.removed_at)
		)
		select count(*) over (), message_id::text, block_id from batch order by message_id desc, block_id desc limit 1`},
	{name: "comment_blocks_dropped", keys: 2, batch: 5000, sql: `
		with batch as (
		  select c.comment_id, c.block_id from comment_blocks c
		  join messages m on m.id = c.comment_id
		  where $1::uuid is null or (c.comment_id, c.block_id) > ($1::uuid, $2::text)
		  order by c.comment_id, c.block_id limit $3
		),
		dropped as (
		  delete from comment_blocks c using batch b
		  where c.comment_id = b.comment_id and c.block_id = b.block_id
		    and not exists (select from message_blocks mb where mb.message_id = b.comment_id and mb.block_id = b.block_id)
		)
		select count(*) over (), comment_id::text, block_id from batch order by comment_id desc, block_id desc limit 1`},
	// Each block reference of a message on an issue becomes its comment's, from_node as
	// comment/<id>#<block>; one of a moved post's comment that the message no longer holds is deleted.
	{name: "comment_block_refs", keys: 5, batch: 5000, sql: `
		with batch as (
		  select r.message_id, r.block_id, r.from_node, r.to_kind, r.to_id, r.kind, r.created_at, r.source_seq
		  from message_block_refs r
		  join messages m on m.id = r.message_id and m.issue_key is not null
		  where $1::uuid is null
		     or (r.message_id, r.block_id, r.to_kind, r.to_id, r.kind) > ($1::uuid, $2::text, $3::text, $4::text, $5::text)
		  order by r.message_id, r.block_id, r.to_kind, r.to_id, r.kind limit $6
		  for share of r
		),
		written as (
		  insert into comment_block_refs as c (comment_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
		  select r.message_id, r.block_id, regexp_replace(r.from_node, '^message/', 'comment/'), r.to_kind, r.to_id, r.kind,
		         r.created_at, r.source_seq
		  from batch r
		  on conflict (comment_id, block_id, to_kind, to_id, kind) do update set
		    from_node = excluded.from_node, created_at = excluded.created_at, source_seq = excluded.source_seq
		  where (c.from_node, c.created_at, c.source_seq) is distinct from (excluded.from_node, excluded.created_at, excluded.source_seq)
		)
		select count(*) over (), message_id::text, block_id, to_kind, to_id, kind from batch
		order by message_id desc, block_id desc, to_kind desc, to_id desc, kind desc limit 1`},
	{name: "comment_block_refs_dropped", keys: 5, batch: 5000, sql: `
		with batch as (
		  select c.comment_id, c.block_id, c.to_kind, c.to_id, c.kind from comment_block_refs c
		  join messages m on m.id = c.comment_id and m.issue_key is not null
		  where $1::uuid is null
		     or (c.comment_id, c.block_id, c.to_kind, c.to_id, c.kind) > ($1::uuid, $2::text, $3::text, $4::text, $5::text)
		  order by c.comment_id, c.block_id, c.to_kind, c.to_id, c.kind limit $6
		),
		dropped as (
		  delete from comment_block_refs c using batch b
		  where (c.comment_id, c.block_id, c.to_kind, c.to_id, c.kind) = (b.comment_id, b.block_id, b.to_kind, b.to_id, b.kind)
		    and not exists (select from message_block_refs r
		                    where r.message_id = b.comment_id and r.block_id = b.block_id and r.to_kind = b.to_kind
		                      and r.to_id = b.to_id and r.kind = b.kind)
		)
		select count(*) over (), comment_id::text, block_id, to_kind, to_id, kind from batch
		order by comment_id desc, block_id desc, to_kind desc, to_id desc, kind desc limit 1`},
	// Each message's window state becomes its comment's, comment/<id>, block_state and written_at
	// with it; one of a moved post's comment that the message no longer holds is deleted. Each batch
	// takes its window states by the keyset alone and then finds each one's post by its uuid key, so
	// it reads a batch's rows, not every state past the cursor; a state with no moved comment moves
	// the cursor on and writes nothing.
	{name: "embedding_window_states", keys: 1, batch: 5000, sql: `
		with keyed as (
		  select w.owner_key, w.block_state, w.written_at,
		         substring(w.owner_key from '^message/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$')::uuid as post
		  from embedding_window_states w
		  where w.kind = 'message_block' and ($1::text is null or w.owner_key > $1::text)
		  order by w.owner_key limit $2
		  for share of w
		),
		batch as (
		  select k.block_state, k.written_at, m.id from keyed k join comments m on m.id = k.post and m.moved
		),
		written as (
		  insert into embedding_window_states as c (kind, owner_key, block_state, written_at)
		  select 'comment_block', 'comment/' || b.id::text, b.block_state, b.written_at from batch b
		  on conflict (kind, owner_key) do update set block_state = excluded.block_state, written_at = excluded.written_at
		  where (c.block_state, c.written_at) is distinct from (excluded.block_state, excluded.written_at)
		)
		select count(*) over (), owner_key from keyed order by owner_key desc limit 1`},
	{name: "embedding_window_states_dropped", keys: 1, batch: 5000, sql: `
		with keyed as (
		  select c.owner_key,
		         substring(c.owner_key from '^comment/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$')::uuid as post
		  from embedding_window_states c
		  where c.kind = 'comment_block' and ($1::text is null or c.owner_key > $1::text)
		  order by c.owner_key limit $2
		),
		batch as (
		  select k.owner_key, m.id from keyed k join messages m on m.id = k.post
		),
		dropped as (
		  delete from embedding_window_states c using batch b
		  where c.kind = 'comment_block' and c.owner_key = b.owner_key
		    and not exists (select from embedding_window_states w where w.kind = 'message_block' and w.owner_key = 'message/' || b.id::text)
		)
		select count(*) over (), owner_key from keyed order by owner_key desc limit 1`},
	// Each message's history row becomes its comment's, where the comment holds none of that edit.
	{name: "post_body_history", keys: 1, batch: 5000, sql: `
		with batch as (
		  select h.id, h.message_id, h.body, h.edited_by, h.edited_at from post_body_history h
		  where h.message_id is not null and ($1::bigint is null or h.id > $1::bigint)
		  order by h.id limit $2
		  for share of h
		),
		written as (
		  insert into post_body_history (comment_id, body, edited_by, edited_at)
		  select h.message_id, h.body, h.edited_by, h.edited_at from batch h
		  where not exists (select from post_body_history c
		                    where c.comment_id = h.message_id and c.edited_at = h.edited_at and c.edited_by = h.edited_by)
		)
		select count(*) over (), id::text from batch order by id desc limit 1`},
	{name: "going_request_posts", keys: 2, batch: 5000, sql: `
		with batch as (
		  select g.request_id, g.message_id from going_request_posts g
		  where g.message_id is not null
		    and ($1::uuid is null or (g.request_id, g.message_id) > ($1::uuid, $2::uuid))
		  order by g.request_id, g.message_id limit $3
		  for share of g
		),
		written as (
		  insert into going_request_posts (request_id, comment_id)
		  select distinct b.request_id, b.message_id from batch b
		  where not exists (select from going_request_posts c where c.request_id = b.request_id and c.comment_id = b.message_id)
		)
		select count(*) over (), request_id::text, message_id::text from batch order by request_id desc, message_id desc limit 1`},
	// A person named on a message is named on its comment, with the writer the message's row holds.
	{name: "item_person_mentions", keys: 2, batch: 5000, sql: `
		with batch as (
		  select p.message_id, p.login, p.writer from item_person_mentions p
		  where p.message_id is not null
		    and ($1::uuid is null or (p.message_id, p.login) > ($1::uuid, $2::text))
		  order by p.message_id, p.login limit $3
		  for share of p
		),
		written as (
		  insert into item_person_mentions as c (comment_id, login, writer)
		  select b.message_id, b.login, b.writer from batch b
		  on conflict (comment_id, login) where comment_id is not null do update set writer = excluded.writer
		  where c.writer is distinct from excluded.writer
		)
		select count(*) over (), message_id::text, login from batch order by message_id desc, login desc limit 1`},
	{name: "user_agent_comment_thread_dismissed", keys: 2, batch: 5000, sql: `
		with batch as (
		  select d.message_id, d.login, d.dismissed_at from user_agent_thread_dismissed d
		  where $1::uuid is null or (d.message_id, d.login) > ($1::uuid, $2::text)
		  order by d.message_id, d.login limit $3
		  for share of d
		),
		written as (
		  insert into user_agent_comment_thread_dismissed as c (comment_id, login, dismissed_at)
		  select b.message_id, b.login, b.dismissed_at from batch b
		  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at
		  where c.dismissed_at is distinct from excluded.dismissed_at
		)
		select count(*) over (), message_id::text, login from batch order by message_id desc, login desc limit 1`},
	{name: "user_agent_comment_thread_dismissed_dropped", keys: 2, batch: 5000, sql: `
		with batch as (
		  select c.comment_id, c.login from user_agent_comment_thread_dismissed c
		  join messages m on m.id = c.comment_id
		  where $1::uuid is null or (c.comment_id, c.login) > ($1::uuid, $2::text)
		  order by c.comment_id, c.login limit $3
		),
		dropped as (
		  delete from user_agent_comment_thread_dismissed c using batch b
		  where c.comment_id = b.comment_id and c.login = b.login
		    and not exists (select from user_agent_thread_dismissed d where d.message_id = b.comment_id and d.login = b.login)
		)
		select count(*) over (), comment_id::text, login from batch order by comment_id desc, login desc limit 1`},
	{name: "comment_send_request_keys", keys: 1, batch: 5000, sql: `
		with batch as (
		  select s.message_id, s.send_request_key from message_send_request_keys s
		  join comments k on k.id = s.message_id
		  where $1::uuid is null or s.message_id > $1::uuid
		  order by s.message_id limit $2
		  for share of s
		),
		written as (
		  insert into comment_send_request_keys as c (comment_id, send_request_key)
		  select b.message_id, b.send_request_key from batch b
		  on conflict (comment_id) do update set send_request_key = excluded.send_request_key
		  where c.send_request_key is distinct from excluded.send_request_key
		)
		select count(*) over (), message_id::text from batch order by message_id desc limit 1`},
	{name: "comment_send_request_keys_dropped", keys: 1, batch: 5000, sql: `
		with batch as (
		  select c.comment_id from comment_send_request_keys c
		  join messages m on m.id = c.comment_id
		  where $1::uuid is null or c.comment_id > $1::uuid
		  order by c.comment_id limit $2
		),
		dropped as (
		  delete from comment_send_request_keys c using batch b
		  where c.comment_id = b.comment_id
		    and not exists (select from message_send_request_keys k where k.message_id = b.comment_id)
		)
		select count(*) over (), comment_id::text from batch order by comment_id desc limit 1`},
	{name: "ask_rewrites", keys: 1, batch: 5000, sql: `
		with batch as (
		  select a.ask_id from ask_rewrites a
		  where a.question_message is not null and a.question_comment is distinct from a.question_message
		    and ($1::uuid is null or a.ask_id > $1::uuid)
		  order by a.ask_id limit $2
		  for update of a
		),
		written as (
		  update ask_rewrites a set question_comment = question_message from batch b where a.ask_id = b.ask_id
		)
		select count(*) over (), ask_id::text from batch order by ask_id desc limit 1`},
	{name: "outbox_role_undelivered_notes", keys: 2, batch: 5000, sql: `
		with batch as (
		  select o.event_id, o.role from outbox_role_undelivered_notes o
		  where o.message_id is not null and o.comment_id is distinct from o.message_id
		    and ($1::bigint is null or (o.event_id, o.role) > ($1::bigint, $2::text))
		  order by o.event_id, o.role limit $3
		  for update of o
		),
		written as (
		  update outbox_role_undelivered_notes o set comment_id = message_id
		  from batch b where o.event_id = b.event_id and o.role = b.role
		)
		select count(*) over (), event_id::text, role from batch order by event_id desc, role desc limit 1`},
	{name: "kept_delivery_expiries", keys: 3, batch: 5000, sql: `
		with batch as (
		  select k.envelope_id, k.role, k.post_id, k.forward_unconfirmed, k.recorded_at from kept_delivery_expiries k
		  where k.post_kind = 'message'
		    and ($1::text is null or (k.envelope_id, k.role, k.post_id) > ($1::text, $2::text, $3::uuid))
		  order by k.envelope_id, k.role, k.post_id limit $4
		  for share of k
		),
		written as (
		  insert into kept_delivery_expiries as c (envelope_id, role, post_kind, post_id, forward_unconfirmed, recorded_at)
		  select b.envelope_id, b.role, 'comment', b.post_id, b.forward_unconfirmed, b.recorded_at from batch b
		  on conflict (envelope_id, role, post_kind, post_id) do update
		    set forward_unconfirmed = excluded.forward_unconfirmed, recorded_at = excluded.recorded_at
		    where (c.forward_unconfirmed, c.recorded_at) is distinct from (excluded.forward_unconfirmed, excluded.recorded_at)
		)
		select count(*) over (), envelope_id, role, post_id::text from batch
		order by envelope_id desc, role desc, post_id desc limit 1`},
	{name: "kept_delivery_expiries_dropped", keys: 3, batch: 5000, sql: `
		with batch as (
		  select c.envelope_id, c.role, c.post_id from kept_delivery_expiries c
		  join messages m on m.id = c.post_id
		  where c.post_kind = 'comment'
		    and ($1::text is null or (c.envelope_id, c.role, c.post_id) > ($1::text, $2::text, $3::uuid))
		  order by c.envelope_id, c.role, c.post_id limit $4
		),
		dropped as (
		  delete from kept_delivery_expiries c using batch b
		  where c.post_kind = 'comment' and (c.envelope_id, c.role, c.post_id) = (b.envelope_id, b.role, b.post_id)
		    and not exists (select from kept_delivery_expiries k
		                    where k.post_kind = 'message' and k.envelope_id = b.envelope_id and k.role = b.role and k.post_id = b.post_id)
		)
		select count(*) over (), envelope_id, role, post_id::text from batch
		order by envelope_id desc, role desc, post_id desc limit 1`},
	{name: "request_keys", keys: 2, batch: 5000, sql: `
		with batch as (
		  select r.login, r.idempotency_key from request_keys r
		  where r.recovery ? 'message_id' and r.recovery->'comment_id' is distinct from r.recovery->'message_id'
		    and ($1::text is null or (r.login, r.idempotency_key) > ($1::text, $2::text))
		  order by r.login, r.idempotency_key limit $3
		  for update of r
		),
		written as (
		  update request_keys r set recovery = recovery || jsonb_build_object('comment_id', recovery->'message_id')
		  from batch b where r.login = b.login and r.idempotency_key = b.idempotency_key
		)
		select count(*) over (), login, idempotency_key from batch order by login desc, idempotency_key desc limit 1`},
	// Each reference of a moved message on an issue becomes its comment's, from_kind comment; one
	// of such a comment that the message no longer holds is deleted.
	{name: "refs", keys: 3, batch: 5000, sql: `
		with batch as (
		  select r.from_id, r.to_kind, r.to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id, r.excerpt_text,
		         r.excerpt_version
		  from refs r
		  join comments m on m.id::text = r.from_id and m.moved and m.issue_key is not null
		  where r.from_kind = 'message' and ($1::text is null or (r.from_id, r.to_kind, r.to_id) > ($1::text, $2::text, $3::text))
		  order by r.from_id, r.to_kind, r.to_id limit $4
		  for share of r
		),
		written as (
		  insert into refs as c (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text,
		                         excerpt_version)
		  select 'comment', r.from_id, r.to_kind, r.to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id, r.excerpt_text,
		         r.excerpt_version
		  from batch r
		  on conflict (from_kind, from_id, to_kind, to_id) do update set
		    kind = excluded.kind, created_at = excluded.created_at, source_seq = excluded.source_seq,
		    excerpt_block_id = excluded.excerpt_block_id, excerpt_text = excluded.excerpt_text, excerpt_version = excluded.excerpt_version
		  where (c.kind, c.created_at, c.source_seq, c.excerpt_block_id, c.excerpt_text, c.excerpt_version)
		        is distinct from
		        (excluded.kind, excluded.created_at, excluded.source_seq, excluded.excerpt_block_id, excluded.excerpt_text,
		         excluded.excerpt_version)
		)
		select count(*) over (), from_id, to_kind, to_id from batch order by from_id desc, to_kind desc, to_id desc limit 1`},
	{name: "refs_dropped", keys: 3, batch: 5000, sql: `
		with batch as (
		  select c.from_id, c.to_kind, c.to_id from refs c
		  join messages m on c.from_id = m.id::text and m.issue_key is not null
		  where c.from_kind = 'comment' and ($1::text is null or (c.from_id, c.to_kind, c.to_id) > ($1::text, $2::text, $3::text))
		  order by c.from_id, c.to_kind, c.to_id limit $4
		),
		dropped as (
		  delete from refs c using batch b
		  where c.from_kind = 'comment' and (c.from_id, c.to_kind, c.to_id) = (b.from_id, b.to_kind, b.to_id)
		    and not exists (select from refs r
		                    where r.from_kind = 'message' and r.from_id = b.from_id and r.to_kind = b.to_kind and r.to_id = b.to_id)
		)
		select count(*) over (), from_id, to_kind, to_id from batch order by from_id desc, to_kind desc, to_id desc limit 1`},
	// A person's pin of a message becomes the pin of its comment, and a pin of a moved post's comment
	// whose message pin the person dropped is dropped.
	{name: "user_issue_state", keys: 2, batch: 5000, sql: `
		with batch as (
		  select u.login, u.issue_key from user_issue_state u
		  where u.dismissed::text like '%pinned_items:%'
		    and (exists (select from jsonb_array_elements_text(u.dismissed) p
		                 where p like 'pinned_items:message:%' and not u.dismissed ? ('pinned_items:comment:' || substring(p from 22)))
		         or exists (select from jsonb_array_elements_text(u.dismissed) p
		                    where p like 'pinned_items:comment:%'
		                      and not u.dismissed ? ('pinned_items:message:' || substring(p from 22))
		                      and exists (select from messages m where m.id::text = substring(p from 22))))
		    and ($1::text is null or (u.login, u.issue_key) > ($1::text, $2::text))
		  order by u.login, u.issue_key limit $3
		  for update of u
		),
		written as (
		  update user_issue_state u
		  set dismissed =
		    (select coalesce(jsonb_agg(e.v order by e.o), '[]'::jsonb)
		     from jsonb_array_elements(u.dismissed) with ordinality as e(v, o)
		     where not (e.v #>> '{}' like 'pinned_items:comment:%'
		                and not u.dismissed ? ('pinned_items:message:' || substring(e.v #>> '{}' from 22))
		                and exists (select from messages m where m.id::text = substring(e.v #>> '{}' from 22))))
		    ||
		    (select coalesce(jsonb_agg(to_jsonb('pinned_items:comment:' || substring(e.v #>> '{}' from 22)) order by e.o), '[]'::jsonb)
		     from jsonb_array_elements(u.dismissed) with ordinality as e(v, o)
		     where e.v #>> '{}' like 'pinned_items:message:%'
		       and not u.dismissed ? ('pinned_items:comment:' || substring(e.v #>> '{}' from 22)))
		  from batch b
		  where u.login = b.login and u.issue_key = b.issue_key
		)
		select count(*) over (), login, issue_key from batch order by login desc, issue_key desc limit 1`},
	// A word question whose answer is a message gets its twin answered by the comment, the text_key's
	// :message suffix dropped (or :comment added); a twin whose message question is gone is deleted.
	{name: "word_questions", keys: 1, batch: 5000, sql: `
		with batch as (
		  select q.id, q.source, q.text_key, q.event_id, q.person, q.project, q.written_at, q.day, q.kind, q.answers, q.verdict,
		         q.words, q.model, q.state, q.attempts, q.next_attempt_at, q.last_error, q.created_at
		  from word_questions q
		  where q.answers like 'message:%' and ($1::bigint is null or q.id > $1::bigint)
		  order by q.id limit $2
		  for share of q
		),
		written as (
		  insert into word_questions as c (source, text_key, event_id, person, project, written_at, day, kind, answers, verdict,
		                                   words, model, state, attempts, next_attempt_at, last_error, created_at)
		  select q.source, case when q.text_key like '%:message' then left(q.text_key, -8) else q.text_key || ':comment' end,
		         q.event_id, q.person, q.project, q.written_at, q.day, q.kind, 'comment:' || substring(q.answers from 9), q.verdict,
		         q.words, q.model, q.state, q.attempts, q.next_attempt_at, q.last_error, q.created_at
		  from batch q
		  on conflict (text_key) do update set
		    source = excluded.source, event_id = excluded.event_id, person = excluded.person, project = excluded.project,
		    written_at = excluded.written_at, day = excluded.day, kind = excluded.kind, verdict = excluded.verdict,
		    words = excluded.words, model = excluded.model, state = excluded.state, attempts = excluded.attempts,
		    next_attempt_at = excluded.next_attempt_at, last_error = excluded.last_error, created_at = excluded.created_at
		  where c.answers = excluded.answers
		    and (c.source, c.event_id, c.person, c.project, c.written_at, c.day, c.kind, c.verdict, c.words, c.model, c.state,
		         c.attempts, c.next_attempt_at, c.last_error, c.created_at)
		        is distinct from
		        (excluded.source, excluded.event_id, excluded.person, excluded.project, excluded.written_at, excluded.day,
		         excluded.kind, excluded.verdict, excluded.words, excluded.model, excluded.state, excluded.attempts,
		         excluded.next_attempt_at, excluded.last_error, excluded.created_at)
		)
		select count(*) over (), id::text from batch order by id desc limit 1`},
	{name: "word_questions_dropped", keys: 1, batch: 5000, sql: `
		with batch as (
		  select c.id, m.id as message_id from word_questions c
		  join messages m on m.id::text = substring(c.answers from 9)
		  where c.answers like 'comment:%' and ($1::bigint is null or c.id > $1::bigint)
		  order by c.id limit $2
		),
		dropped as (
		  delete from word_questions c using batch b
		  where c.id = b.id and not exists (select from word_questions q where q.answers = 'message:' || b.message_id::text)
		)
		select count(*) over (), id::text from batch order by id desc limit 1`},
}

// movedThreadWalk is every message a root reaches, as a WITH list's first member, which a step
// that carries the messages no root reaches extends.
const movedThreadWalk = `
		with recursive thread (id) as (
		  select m.id from messages m where m.in_reply_to is null
		  union all
		  select r.id from messages r join thread t on r.in_reply_to = t.id
		)`

// The queues of owed records whose message rows the copy carries to their comments, each a pair
// of rows of one table by kind.
var movedOwedQueues = []string{
	"block_grammar_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed", "refs_forms_owed",
	"refs_grammar_owed", "refs_one_source_owed", "refs_one_source_seed_owed", "refs_result_forms_owed", "refs_store_forms_owed",
}

func init() {
	for _, queue := range movedOwedQueues {
		movedPostsCopySteps = append(movedPostsCopySteps, owedQueueSteps(queue)...)
	}
}

// owedQueueSteps copy queue's mark of each moved message on an issue to its comment, and delete a
// comment's mark whose message mark is gone: a moved post's comment owes exactly while its message
// owes.
func owedQueueSteps(queue string) []copyStep {
	return []copyStep{
		{name: MovedPostsCopyStep(queue), keys: 1, batch: 5000, sql: `
			with batch as (
			  select q.id, q.enqueued_at from ` + queue + ` q
			  join comments m on m.id = q.id and m.issue_key is not null and m.moved
			  where q.kind = 'message' and ($1::uuid is null or q.id > $1::uuid)
			  order by q.id limit $2
			  for share of q
			),
			written as (
			  insert into ` + queue + ` as c (kind, id, enqueued_at)
			  select 'comment', b.id, b.enqueued_at from batch b
			  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
			  where c.enqueued_at is distinct from excluded.enqueued_at
			)
			select count(*) over (), id::text from batch order by id desc limit 1`},
		{name: MovedPostsCopyStep(queue + "_dropped"), keys: 1, batch: 5000, sql: `
			with batch as (
			  select c.id from ` + queue + ` c
			  join messages m on m.id = c.id and m.issue_key is not null
			  where c.kind = 'comment' and ($1::uuid is null or c.id > $1::uuid)
			  order by c.id limit $2
			),
			dropped as (
			  delete from ` + queue + ` c using batch b
			  where c.kind = 'comment' and c.id = b.id
			    and not exists (select from ` + queue + ` q where q.kind = 'message' and q.id = b.id)
			)
			select count(*) over (), id::text from batch order by id desc limit 1`},
	}
}

// MovedPostsCopy is how CopyMovedPosts runs. The zero value is production's: each step's batches
// sized by their holds from its measured size (movedPostsCopyHold), to the copy's end, with no hook.
type MovedPostsCopy struct {
	// BatchRows, where above zero, is the most source rows each batch of every step reads, the
	// same for every batch.
	BatchRows int
	// StopAt, where its Step is set, stops the run inside that step: after StopAt.Batches batches
	// of it, or once it has ended where Batches is zero. A step already passed runs no batch.
	StopAt MovedPostsCopyStop
	// AfterBatch, where set, runs after each committed batch with the step it ran, the count of
	// that step's batches this run has committed, and the attempts the batch took (1 where its first
	// try committed); its error ends the run.
	AfterBatch func(ctx context.Context, step MovedPostsCopyStep, batches, attempts int) error
}

// MovedPostsCopyStop is where a run of the copy stops: inside Step, after Batches of its batches,
// or at its end where Batches is zero.
type MovedPostsCopyStop struct {
	Step    MovedPostsCopyStep
	Batches int
}

// movedPostsCopyEnded is the step moved_posts_copy records once every step of the copy has ended,
// until the release pass marks the copy done (MarkMovedPostsCopyDone).
const movedPostsCopyEnded = "ended"

// CopyMovedPosts runs the copy of the moved posts on pool, as options say: each step in order, each
// in batches that commit on their own, from where moved_posts_copy records the copy stands. It
// answers whether that record says the copy is done, which costs its one read and no other
// statement; otherwise it returns once every step has ended, or where options.StopAt says, and
// leaves the copy not done: the release pass then drains the block texts the copy queued and marks
// the copy done (MarkMovedPostsCopyDone), so readiness covers the drain.
func CopyMovedPosts(ctx context.Context, pool *Pool, options MovedPostsCopy) (done bool, err error) {
	var current string
	if err := pool.QueryRow(ctx, `select step, done from moved_posts_copy`).Scan(&current, &done); err != nil {
		return false, fmt.Errorf("read the record of the copy of the moved posts: %w", err)
	}
	if done || current == movedPostsCopyEnded {
		return done, nil
	}
	stop := options.StopAt
	if stop.Step != "" {
		if movedPostsCopyIndex(string(stop.Step)) < 0 {
			return false, fmt.Errorf("the copy of the moved posts has no step %q", stop.Step)
		}
		if movedPostsCopyIndex(current) > movedPostsCopyIndex(string(stop.Step)) {
			return false, nil
		}
	}
	started := time.Now()
	var batches, rows int64
	var longest time.Duration
	var step movedPostsCopyStepRun
	size := func(next copyStep) int {
		switch {
		case options.BatchRows > 0:
			return options.BatchRows
		case next.name == step.name:
			return step.next
		}
		return next.batch
	}
	ended := func() {
		if batches > 0 {
			slog.Info("dispatch: every step of the copy of the moved posts has ended",
				"batches", batches, "rows", rows, "longest_batch", longest, "duration", time.Since(started))
		}
	}
	lastStep := movedPostsCopySteps[len(movedPostsCopySteps)-1].name
	for {
		result, attempts, err := copyMovedPostsBatch(ctx, pool, size)
		if err != nil {
			return false, err
		}
		if result.step == "" {
			ended()
			return false, nil
		}
		batches++
		rows += result.rows
		longest = max(longest, result.held)
		if result.step != step.name {
			step = movedPostsCopyStepRun{name: result.step, smallest: result.size}
		}
		step.batches++
		step.smallest = min(step.smallest, result.size)
		step.largest = max(step.largest, result.size)
		step.longest = max(step.longest, result.held)
		step.next = nextMovedPostsCopyBatch(result.size, result.held, movedPostsCopyHold, movedPostsCopyFloor(result.ceiling), result.ceiling)
		if result.ended {
			slog.Info("dispatch: a step of the copy of the moved posts has ended", "step", step.name, "batches", step.batches,
				"smallest_batch", step.smallest, "largest_batch", step.largest, "longest_hold", step.longest)
		}
		if options.AfterBatch != nil {
			if err := options.AfterBatch(ctx, result.step, step.batches, attempts); err != nil {
				return false, err
			}
		}
		if result.ended && result.step == lastStep {
			ended()
			return false, nil
		}
		if result.step == stop.Step && (result.ended || (stop.Batches > 0 && step.batches >= stop.Batches)) {
			return false, nil
		}
	}
}

// movedPostsCopyStepRun is what a run of the copy did in the step its last batch ran: the step,
// its batches, their smallest and largest size (zero for a step of one statement), the longest
// hold among them, and the size of the step's next batch.
type movedPostsCopyStepRun struct {
	name              MovedPostsCopyStep
	batches           int
	smallest, largest int
	longest           time.Duration
	next              int
}

// MarkMovedPostsCopyDone records the copy of the moved posts done, which readiness reads before a
// process of this build serves; it refuses a copy with a step that has not ended (CopyMovedPosts).
func MarkMovedPostsCopyDone(ctx context.Context, pool *Pool) error {
	var done bool
	if err := pool.QueryRow(ctx, `select done from moved_posts_copy`).Scan(&done); err != nil {
		return fmt.Errorf("read completion of the copy of the moved posts: %w", err)
	}
	if done {
		return nil
	}
	tag, err := pool.Exec(ctx, `
		update moved_posts_copy set done = true
		where step = $1
		  and not exists (select from comment_deliveries c where c.post_attempt is null)
		  and not exists (
		    select from message_deliveries m
		    where m.comment_target is null or m.comment_attempt is null or not exists (
		      select from comment_deliveries c
		      where c.comment_id = m.message_id and c.post_attempt = m.attempt
		        and c.target = m.comment_target and c.attempt = m.comment_attempt
		    )
		  )
		  and not exists (
		    select from comment_deliveries c join comments p on p.id = c.comment_id and p.moved
		    where not exists (
		      select from message_deliveries m
		      where m.message_id = c.comment_id and m.attempt = c.post_attempt
		        and m.comment_target = c.target and m.comment_attempt = c.attempt
		    )
		  )`, movedPostsCopyEnded)
	if err != nil {
		return fmt.Errorf("record the copy of the moved posts done: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return errors.New("record the copy of the moved posts done: a copy step or an attempt alias, witness, or twin is incomplete")
	}
	return nil
}

// movedPostsCopyIndex is the place of the step named name in the copy, or -1 for none.
func movedPostsCopyIndex(name string) int {
	if name == movedPostsCopyEnded {
		return len(movedPostsCopySteps)
	}
	for i, step := range movedPostsCopySteps {
		if string(step.name) == name {
			return i
		}
	}
	return -1
}

// copyBatchResult is what one batch did: the step it ran, none where every step had ended before
// it, the source rows it read, whether it ended its step, how long its transaction held its locks,
// the most source rows it could read (zero for a step of one statement), and its step's measured
// size.
type copyBatchResult struct {
	step          MovedPostsCopyStep
	rows          int64
	ended         bool
	held          time.Duration
	size, ceiling int
}

// copyMovedPostsBatch runs the next batch of the copy, of size(step) rows for the step it runs,
// trying it again from the copy's last commit while it meets a held lock or ends a deadlock, and
// answers it with the attempts it took.
func copyMovedPostsBatch(ctx context.Context, pool *Pool, size func(copyStep) int) (copyBatchResult, int, error) {
	pause := movedPostsCopyLockRetry
	for attempt := 1; ; attempt++ {
		result, err := tryCopyMovedPostsBatch(ctx, pool, size)
		if err == nil {
			return result, attempt, nil
		}
		state := ReadSQLState(err)
		if !state.Is(pgerrcode.LockNotAvailable) && !state.Is(pgerrcode.DeadlockDetected) {
			return copyBatchResult{}, attempt, err
		}
		if attempt >= copyBatchRetries {
			return copyBatchResult{}, attempt, fmt.Errorf("a batch of the copy of the moved posts met a held lock %d times: %w", attempt, err)
		}
		slog.Info("dispatch: a batch of the copy of the moved posts met a held lock; it runs again", "error", err, "attempt", attempt, "pause", pause)
		if err := clock.Real().Sleep(ctx, pause); err != nil {
			return copyBatchResult{}, attempt, err
		}
		pause = min(2*pause, movedPostsCopyLockRetryMax)
	}
}

// tryCopyMovedPostsBatch runs one batch in a transaction of its own: it takes the copy's record,
// runs the batch of the step the record names from its cursor, and records the batch's last key, or
// the next step where the batch read no row, or that every step has ended after the last one.
func tryCopyMovedPostsBatch(ctx context.Context, pool *Pool, size func(copyStep) int) (copyBatchResult, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return copyBatchResult{}, fmt.Errorf("begin a batch of the copy of the moved posts: %w", err)
	}
	defer tx.Rollback(ctx)
	// The record before the batch's lock_timeout: a second runner waits here for the first's batch
	// however long its statement runs, and the timeout bounds only the waits on base rows.
	var current string
	var cursor []*string
	var done bool
	if err := tx.QueryRow(ctx, `select step, cursor, done from moved_posts_copy for update`).Scan(&current, &cursor, &done); err != nil {
		return copyBatchResult{}, fmt.Errorf("read the record of the copy of the moved posts: %w", err)
	}
	if done || current == movedPostsCopyEnded {
		return copyBatchResult{}, nil
	}
	// One round trip sets the batch up: its 500 ms lock_timeout, the guard, and a custom plan for
	// each statement, which is prepared once and run with each batch's cursor, so its plan reads the
	// keys past the cursor at hand through the key's index.
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', '500ms', true),
		set_config('plan_cache_mode', 'force_custom_plan', true), set_config('dispatch.mirroring', 'on', true)`); err != nil {
		return copyBatchResult{}, fmt.Errorf("set up a batch of the copy of the moved posts: %w", err)
	}
	index := 0
	if current != "" {
		if index = movedPostsCopyIndex(current); index < 0 {
			return copyBatchResult{}, fmt.Errorf("the copy of the moved posts records a step this build does not have: %q", current)
		}
	}
	step := movedPostsCopySteps[index]
	began := time.Now()
	result := copyBatchResult{step: step.name, ceiling: step.batch}
	var last []*string
	if step.name == MovedPostsCopyAttempts {
		result.size = min(size(step), step.batch)
		var after *string
		if len(cursor) != 0 {
			after = cursor[0]
		}
		rows, err := tx.Query(ctx, step.sql, after, result.size)
		if err != nil {
			return copyBatchResult{}, fmt.Errorf("select posts for a batch of comment attempt aliases: %w", err)
		}
		posts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return copyBatchResult{}, fmt.Errorf("read posts for a batch of comment attempt aliases: %w", err)
		}
		result.rows = int64(len(posts))
		result.ended = len(posts) < result.size
		if len(posts) != 0 {
			if _, err := EnterPostAttemptWrite(ctx, tx, posts); err != nil {
				return copyBatchResult{}, fmt.Errorf("enter the posts of a batch of comment attempt aliases: %w", err)
			}
			type attemptAddress struct {
				post, target string
				attempt      int
				moved        bool
			}
			rows, err := tx.Query(ctx, `
				select d.comment_id::text, d.target, d.attempt, c.moved
				from comment_deliveries d join comments c on c.id = d.comment_id
				where d.comment_id = any($1::uuid[]) and d.post_attempt is null
				  and (d.target = c.attempt_import_target and d.attempt <= c.attempt_import_through) is not true
				order by d.comment_id, d.created_at, d.target, d.attempt for update of d`, posts)
			if err != nil {
				return copyBatchResult{}, fmt.Errorf("reread comment addresses for alias backfill: %w", err)
			}
			addresses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (attemptAddress, error) {
				var address attemptAddress
				err := row.Scan(&address.post, &address.target, &address.attempt, &address.moved)
				return address, err
			})
			if err != nil {
				return copyBatchResult{}, fmt.Errorf("read comment addresses for alias backfill: %w", err)
			}
			for _, address := range addresses {
				var alias int
				if err := tx.QueryRow(ctx, `select public.assign_comment_attempt_alias($1, $2, $3)`,
					address.post, address.target, address.attempt).Scan(&alias); err != nil {
					return copyBatchResult{}, fmt.Errorf("assign the alias of (%s,%s,%d): %w", address.post, address.target, address.attempt, err)
				}
				if address.moved {
					if _, err := tx.Exec(ctx, `select public.mirror_comment_delivery_to_message($1, $2, $3)`,
						address.post, address.target, address.attempt); err != nil {
						return copyBatchResult{}, fmt.Errorf("copy the assigned comment address (%s,%s,%d): %w", address.post, address.target, address.attempt, err)
					}
				}
			}
			last = []*string{&posts[len(posts)-1]}
		}
	} else if step.keys == 0 {
		tag, err := tx.Exec(ctx, step.sql)
		if err != nil {
			return copyBatchResult{}, fmt.Errorf("run step %s of the copy of the moved posts: %w", step.name, err)
		}
		result.rows, result.ended = tag.RowsAffected(), true
	} else {
		result.size = size(step)
		args := make([]any, 0, step.keys+1)
		for i := range step.keys {
			if i < len(cursor) {
				args = append(args, cursor[i])
			} else {
				args = append(args, (*string)(nil))
			}
		}
		args = append(args, result.size)
		last = make([]*string, step.keys)
		scan := make([]any, 0, step.keys+1)
		scan = append(scan, &result.rows)
		for i := range last {
			scan = append(scan, &last[i])
		}
		err := tx.QueryRow(ctx, step.sql, args...).Scan(scan...)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			result.ended = true
		case err != nil:
			return copyBatchResult{}, fmt.Errorf("run a batch of step %s of the copy of the moved posts: %w", step.name, err)
		case result.rows < int64(result.size):
			result.ended = true
		}
	}
	if result.ended {
		next := movedPostsCopyEnded
		if index+1 < len(movedPostsCopySteps) {
			next = string(movedPostsCopySteps[index+1].name)
		}
		_, err = tx.Exec(ctx, `update moved_posts_copy set step = $1, cursor = null`, next)
		if err == nil && step.name == MovedPostsCopyComments {
			_, err = tx.Exec(ctx, `delete from moved_posts_copy_threads`)
		}
	} else {
		_, err = tx.Exec(ctx, `update moved_posts_copy set step = $1, cursor = $2`, string(step.name), last)
	}
	if err != nil {
		return copyBatchResult{}, fmt.Errorf("record the progress of the copy of the moved posts: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return copyBatchResult{}, fmt.Errorf("commit a batch of step %s of the copy of the moved posts: %w", step.name, err)
	}
	result.held = time.Since(began)
	return result, nil
}

// MovedPostsCopyStepNames is the copy's steps, in order, for a test that names each.
func MovedPostsCopyStepNames() []MovedPostsCopyStep {
	names := make([]MovedPostsCopyStep, len(movedPostsCopySteps))
	for i, step := range movedPostsCopySteps {
		names[i] = step.name
	}
	return names
}
