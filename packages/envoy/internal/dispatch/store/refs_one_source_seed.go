package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RefsOneSourceSeedBatch is how many sources one call of WalkRefsOneSourceSeed takes of the kind
// it is on.
//
// What a batch holds until it commits is the (kind, id) keys of the sources it owes, so a write
// of one of those sources waits for that batch and for nothing longer: the write's trigger
// (20261203001001-20261203001009) meets a key the batch has inserted and not yet committed.
// Nothing else waits for a batch. That is the document_search fill's hazard, and its batch is
// this one's form - a fixed size, measured against the read of artifact_versions both make -
// rather than the search items fill's size scaled by the time each batch ran
// (nextSearchItemsFillBatch), which is sized that way because that fill holds the one advisory
// lock every write of search_items waits behind, so every person's write pays a batch's length.
//
// The document kind's batch reads the latest markdown version of each document it takes, the
// read the document_search fill measured at about 0.9 ms a document (35.5 s over 40,000
// documents, artifact_versions 3337 MB, 200,000 versions: DocumentSearchFillBatch's
// measurement). A thousand documents is therefore a transaction of about a second. A writer
// waits only for the batch that owes its source. When the batch itself waits on a writer, the
// batch gives way with 55P03 and the next pass retries it. The fixed costs of a commit, the
// cursor lock and one descent of the kind's primary key are paid once per batch. Batches of
// comments, asks or messages read only their own source table and finish sooner.
const RefsOneSourceSeedBatch = 1000

// refsOneSourceSeedLockTimeout is shorter than production's 1 s deadlock_timeout. A batch
// waiting on a writer gives way before Postgres can cancel the writer to break a deadlock.
const refsOneSourceSeedLockTimeout = `set local lock_timeout = '500ms'`

// refsOneSourceCodeMarkers is where a reference written in code stands, as the predicate below
// reads it: a backtick, a tab (the regular expression's \t), a run of three tildes, or four
// spaces in a row. It is a constant of its own because a Go raw string holds no backtick.
const refsOneSourceCodeMarkers = "`|\\t|~~~| {4}"

// refsOneSourceSeedArm is one kind's arm of the walk: the queue's kind, the cursor column of
// 20261203001010 that records how far the walk has read that kind's table, the keyset read one
// batch makes of that table, and the rows of that batch the predicate owes. statement is the
// whole batch, which refsOneSourceSeedStatements writes from the three.
type refsOneSourceSeedArm struct {
	kind      string
	cursor    string
	batch     string
	owed      string
	statement string
}

// refsOneSourceSeedArms are the queue's four kinds in the order the walk takes them, which is the
// order 20261203001010's cursor columns are written in. Each kind walks its own table by its own
// keyset, so a batch reads the rows it takes and no more: its length is the length of a batch of
// sources, and not of however much of a table stands between two sources the predicate selects.
// WalkRefsOneSourceSeed's doc comment holds the predicate itself, arm by arm.
//
// An ask's parts are read as JSON rather than as `options::text`, which spells a tab as the two
// characters \t, and its selected labels through
// `case when jsonb_typeof(answer->'selected') = 'array' then answer->'selected' else '[]'::jsonb end`,
// since an answer stored before answers wrote an empty list holds JSON null there, as
// 0019_ask_search_options guards the same read. A document is read at its latest markdown
// version alone, as FillDocumentSearch reads one and as the drain indexes one, so an older
// version's marker owes nothing.
var refsOneSourceSeedArms = refsOneSourceSeedStatements([]refsOneSourceSeedArm{
	{
		kind:   "comment",
		cursor: "comment_id",
		batch: `select c.id, c.body
		          from comments c
		         where c.id > (select comment_id from progress)
		         order by c.id
		         limit $1`,
		owed: `select 'comment', b.id from batch b where b.body ~ '` + refsOneSourceCodeMarkers + `'`,
	},
	{
		kind:   "ask",
		cursor: "ask_id",
		batch: `select k.id, k.block_id, k.question, k.options, k.answer
		          from asks k
		         where k.id > (select ask_id from progress)
		         order by k.id
		         limit $1`,
		owed: `select 'ask', b.id from batch b
		        where b.block_id is not null
		           or exists (
		             select 1 from (
		               select b.question as part
		               union all
		               select b.answer->>'text'
		               union all
		               select option->>'label' from jsonb_array_elements(b.options) as option
		               union all
		               select option->>'description' from jsonb_array_elements(b.options) as option
		               union all
		               select selected from jsonb_array_elements_text(
		                 case when jsonb_typeof(b.answer->'selected') = 'array' then b.answer->'selected' else '[]'::jsonb end
		               ) as selected
		             ) as parts
		             where parts.part ~ '` + refsOneSourceCodeMarkers + `')`,
	},
	{
		kind:   "message",
		cursor: "message_id",
		batch: `select m.id, m.body, m.issue_key
		          from messages m
		         where m.id > (select message_id from progress)
		         order by m.id
		         limit $1`,
		owed: `select 'message', b.id from batch b
		        where b.issue_key is not null and b.body ~ '` + refsOneSourceCodeMarkers + `'`,
	},
	{
		kind:   "artifact",
		cursor: "document_id",
		batch: `select a.id
		          from artifacts a
		         where a.id > (select document_id from progress)
		         order by a.id
		         limit $1`,
		owed: `select 'artifact', b.id from batch b
		        cross join lateral (
		          select v.markdown from artifact_versions v
		           where v.artifact_id = b.id and v.markdown is not null
		           order by v.number desc limit 1
		        ) as latest
		        where latest.markdown ~ '` + refsOneSourceCodeMarkers + `'
		           or latest.markdown ~ ':::ask\{[^\n]*(answer=|selected=)'`,
	},
})

// refsOneSourceSeedStatements writes each arm's batch statement and answers the arms.
//
// One batch is one statement: it reads the cursor row `for update`, takes the next $1 ids of the
// kind's table above that kind's cursor, owes the queue those the predicate selects
// (`on conflict (kind, id) do nothing`, so a row a trigger wrote keeps the enqueued_at that write
// gave it), and moves the kind's cursor to the last id it took. The cursor comes from the batch
// and never from the insert's `returning`: a row the conflict clause skips returns nothing, so a
// cursor taken from the write would stall on the first source a trigger had already owed.
//
// A batch that took nothing has read its kind to the end, and the kind's cursor becomes null,
// which is what moves the walk to the next kind: `(select b.id from batch b order by b.id desc
// limit 1)` is null over an empty batch. The last arm records the walk done in the same way, so
// the statement answers the cursor row's done whatever arm ran it.
//
// The cursor row is read `for update`, which is what makes two processes walking at once take
// different batches rather than the same one. The second either reads the cursor the first
// committed or retries on a lock timeout. One process walks at a time under the reference
// drains' lease (docs.RefsDrainsLease). The statement takes no row lock on the source tables:
// it reads comments, asks, messages, artifacts and artifact_versions under ACCESS SHARE and
// writes refs_one_source_owed and refs_one_source_seed.
func refsOneSourceSeedStatements(arms []refsOneSourceSeedArm) []refsOneSourceSeedArm {
	for index := range arms {
		arm := &arms[index]
		done := ""
		if index == len(arms)-1 {
			done = `,
			       done = (select b.id from batch b order by b.id desc limit 1) is null`
		}
		arm.statement = `
	with progress as (
		select ` + arm.cursor + ` from refs_one_source_seed for update
	), batch as (
		` + arm.batch + `
	), owed as (
		insert into refs_one_source_owed (kind, id)
		` + arm.owed + `
		on conflict (kind, id) do nothing
	), moved as (
		update refs_one_source_seed
		   set ` + arm.cursor + ` = (select b.id from batch b order by b.id desc limit 1)` + done + `
		returning done
	)
	select done from moved
`
	}
	return arms
}

// refsOneSourceSeedCursorQuery reads the one cursor row: each kind's cursor in the arms' order,
// and whether the walk is done. The id columns are read as text, which is how every reader of
// this package's uuid keys takes them.
var refsOneSourceSeedCursorQuery = refsOneSourceSeedCursorRead()

// lockRefsOneSourceSeedCursorQuery is that read inside a batch's transaction, which holds the row
// to the batch's commit.
var lockRefsOneSourceSeedCursorQuery = refsOneSourceSeedCursorQuery + ` for update`

func refsOneSourceSeedCursorRead() string {
	columns := make([]string, 0, len(refsOneSourceSeedArms)+1)
	for _, arm := range refsOneSourceSeedArms {
		columns = append(columns, arm.cursor+"::text")
	}
	columns = append(columns, "done")
	return `select ` + strings.Join(columns, ", ") + ` from refs_one_source_seed`
}

// scanRefsOneSourceSeedCursor reads one row of refsOneSourceSeedCursorQuery: each arm's cursor,
// nil for a kind the walk has read to its end, and whether the walk is done.
func scanRefsOneSourceSeedCursor(row pgx.Row) ([]*string, bool, error) {
	cursors := make([]*string, len(refsOneSourceSeedArms))
	dest := make([]any, 0, len(cursors)+1)
	for index := range cursors {
		dest = append(dest, &cursors[index])
	}
	var done bool
	dest = append(dest, &done)
	if err := row.Scan(dest...); err != nil {
		return nil, false, fmt.Errorf("read the one-source seed's cursor: %w", err)
	}
	return cursors, done, nil
}

// refsOneSourceSeedArmOn is the first arm whose cursor still holds an id. The last batch sets
// the final cursor to null and marks the walk done in the same update. The fallback handles a
// manually edited row with all cursors null and done false by letting the last arm mark it done.
func refsOneSourceSeedArmOn(cursors []*string) refsOneSourceSeedArm {
	for index, cursor := range cursors {
		if cursor != nil {
			return refsOneSourceSeedArms[index]
		}
	}
	return refsOneSourceSeedArms[len(refsOneSourceSeedArms)-1]
}

// RefsOneSourceSeedProgress is where the seed's walk stands: the kind it is on, empty once it is
// done, and whether it is done. It reads the one row 20261203001010 creates, by its only key and
// under no lock, which is what a pass of the reference drains' loop costs once the walk has
// finished (docs.Service.RunRefsFormsReconciliation).
func RefsOneSourceSeedProgress(ctx context.Context, pool *Pool) (string, bool, error) {
	cursors, done, err := scanRefsOneSourceSeedCursor(pool.QueryRow(ctx, refsOneSourceSeedCursorQuery))
	if err != nil {
		return "", false, err
	}
	if done {
		return "", true, nil
	}
	return refsOneSourceSeedArmOn(cursors).kind, false, nil
}

// WalkRefsOneSourceSeed runs one batch of the seed of 20261203001000's refs_one_source_owed: it
// owes the queue the sources stored before the triggers of 20261203001001-20261203001009 went
// live whose edges the rule that gives a mention one source can change, batch sources of one
// kind at a time (refsOneSourceSeedArms, RefsOneSourceSeedBatch), and answers whether the walk
// is now done.
//
// One call is one short transaction, in the form of FillDocumentSearch's batch: it reads the
// cursor row of 20261203001010 `for update`, takes the next batch ids of the kind that row says
// the walk is on, owes those of them the predicate selects, and advances that kind's cursor,
// moves to the next kind, or records the walk done. So no key it owes stays uncommitted for
// longer than its own batch, and a write of a source it owes waits for that batch alone. It
// reads comments, asks, messages, artifacts and artifact_versions under ACCESS SHARE, locks the
// cursor row for update, and writes refs_one_source_owed and refs_one_source_seed.
//
// The reference drains' loop calls it once a pass while the walk is not done
// (docs.Service.RunRefsFormsReconciliation). Boot does not wait for the walk. One process walks
// at a time under the loop's lease. The drain works through the owed sources at its own batch
// size. The queue has converged when a drain line reports seed_done=true and owed_texts=0.
// A call on a walk already done reads the cursor row and no source table.
// The triggers are live before the first batch, so a source written after the walk has passed its
// kind's cursor is owed by its trigger, and a source a batch owes that a write then settles is
// owed again by that write.
//
// The predicate selects every stored source whose edges the rule that gives a mention one source
// can change, and can hold more sources than those and never fewer. How many rows it owes over
// the whole corpus is one read a person can take on production before the deploy, with a
// read-only login and no write:
//
//	select count(*) from (
//	  select 'ask' as kind, k.id from asks k
//	  where k.block_id is not null
//	     or exists (
//	       select 1 from (
//	         select k.question as part
//	         union all
//	         select k.answer->>'text'
//	         union all
//	         select option->>'label' from jsonb_array_elements(k.options) as option
//	         union all
//	         select option->>'description' from jsonb_array_elements(k.options) as option
//	         union all
//	         select selected from jsonb_array_elements_text(
//	           case when jsonb_typeof(k.answer->'selected') = 'array' then k.answer->'selected' else '[]'::jsonb end
//	         ) as selected
//	       ) as parts
//	       where parts.part ~ '`|\t|~~~| {4}')
//	  union all
//	  select 'comment', c.id from comments c where c.body ~ '`|\t|~~~| {4}'
//	  union all
//	  select 'message', m.id from messages m where m.issue_key is not null and m.body ~ '`|\t|~~~| {4}'
//	  union all
//	  select 'artifact', a.id from artifacts a
//	  cross join lateral (
//	    select v.markdown from artifact_versions v
//	    where v.artifact_id = a.id and v.markdown is not null
//	    order by v.number desc limit 1
//	  ) as latest
//	  where latest.markdown ~ '`|\t|~~~| {4}'
//	     or latest.markdown ~ ':::ask\{[^\n]*(answer=|selected=)'
//	) as owed
//
// The predicate, arm by arm:
//   - each ask a document block holds (block_id is set): this build leaves that ask's question
//     and options to the block, so the edges an older build wrote from them go;
//   - each document whose latest markdown version holds an ask opener carrying `answer=` or
//     `selected=`: those two values are a copy of the ask's answer, which this build reads as the
//     ask's alone, so the document's edges from their words go;
//   - each comment, ask, issue message and document at its latest markdown version whose text
//     holds a backtick, a run of three tildes, a tab, or four spaces in a row
//     (refsOneSourceCodeMarkers): a bare key written in code is held by no index now, and a key
//     in code stands in a code span (a backtick), a fence (backticks or tildes) or an indented
//     block, and an indented line holds a tab or four spaces in a row past its containers'
//     markers, a quote's or a list item's included (`>     CORE-1`), which a rule reading the
//     line's first character would miss.
func WalkRefsOneSourceSeed(ctx context.Context, pool *Pool, batch int) (bool, error) {
	// A batch is a transaction like any other, so it is marked like any other: nothing it runs
	// may take a second pooled connection while it is open.
	ctx = WithTransactionTracking(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin a one-source seed batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, refsOneSourceSeedLockTimeout); err != nil {
		return false, fmt.Errorf("set the one-source seed batch's lock timeout: %w", err)
	}
	cursors, done, err := scanRefsOneSourceSeedCursor(tx.QueryRow(ctx, lockRefsOneSourceSeedCursorQuery))
	if err != nil {
		return false, err
	}
	if done {
		return true, nil
	}
	arm := refsOneSourceSeedArmOn(cursors)
	if err := tx.QueryRow(ctx, arm.statement, batch).Scan(&done); err != nil {
		return false, fmt.Errorf("owe the one-source queue a batch of %s sources: %w", arm.kind, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit a one-source seed batch: %w", err)
	}
	return done, nil
}
