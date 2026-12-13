package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
)

// RefsOneSourceSeedBatch is how many sources one call of WalkRefsOneSourceSeed takes of the kind
// it is on.
//
// A write of a source the batch owes waits only once the batch inserts its (kind, id) key:
// the write's trigger meets that uncommitted key. The batch reads the source tables before
// it inserts anything. The document_search fill measures the same read of artifact_versions,
// so this walk takes a fixed batch size from that measurement,
// rather than the search items fill's size scaled by the time each batch ran
// (nextSearchItemsFillBatch), which is sized that way because that fill holds the one advisory
// lock every write of search_items waits behind, so every person's write pays a batch's length.
//
// The document kind's batch reads the latest markdown version of each document it takes, the
// read the document_search fill measured at about 0.9 ms a document (35.5 s over 40,000
// documents, artifact_versions 3337 MB, 200,000 versions: DocumentSearchFillBatch's
// measurement). Reading a thousand documents therefore takes about a second, without holding
// any owed keys. The cursor lock, a descent of the kind's primary key and the fixed cost of
// a commit are paid once per batch. Batches of comments, asks or messages read only their own
// source table and finish sooner.
const RefsOneSourceSeedBatch = 1000

// refsOneSourceSeedLockTimeout bounds each lock wait, including the first statement's
// wait for the cursor row.
const refsOneSourceSeedLockTimeout = `set local lock_timeout = '500ms'`

// refsOneSourceSeedStatementTimeout bounds the whole write statement, including all of
// its lock waits together. It is shorter than production's 1 s deadlock_timeout
// (internal/pgmigrate/lock.go), so the batch gives way before a writer waiting on a key
// it inserted reaches its deadlock check.
const refsOneSourceSeedStatementTimeout = `set local statement_timeout = '400ms'`

// refsOneSourceCodeMarkers is where a reference written in code stands, as the predicate below
// reads it: a backtick, a tab (the regular expression's \t), a run of three tildes, or four
// spaces in a row. It is a constant of its own because a Go raw string holds no backtick.
const refsOneSourceCodeMarkers = "`|\\t|~~~| {4}"

// refsOneSourceSeedArm is one kind's arm of the walk: the queue's kind, the cursor column of
// 20261203001010 that records how far the walk has read that kind's table, the keyset read one
// batch makes of that table, the rows of that batch the predicate owes, and the statement
// that owes those rows and moves the cursor.
type refsOneSourceSeedArm struct {
	kind   string
	cursor string
	batch  string
	owed   string
	write  string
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
var refsOneSourceSeedArms, refsOneSourceSeedRead, refsOneSourceSeedCursorQuery = refsOneSourceSeedStatements([]refsOneSourceSeedArm{
	{
		kind:   "comment",
		cursor: "comment_id",
		batch: `select c.id, c.body
		          from comments c
		         where c.id > p.comment_id
		         order by c.id
		         limit $1`,
		owed: `select b.id from batch b where b.body ~ '` + refsOneSourceCodeMarkers + `'`,
	},
	{
		kind:   "ask",
		cursor: "ask_id",
		batch: `select k.id, k.block_id, k.question, k.options, k.answer
		          from asks k
		         where k.id > p.ask_id
		         order by k.id
		         limit $1`,
		owed: `select b.id from batch b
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
		         where m.id > p.message_id
		         order by m.id
		         limit $1`,
		owed: `select b.id from batch b
		        where b.issue_key is not null and b.body ~ '` + refsOneSourceCodeMarkers + `'`,
	},
	{
		kind:   "artifact",
		cursor: "document_id",
		batch: `select a.id
		          from artifacts a
		         where a.id > p.document_id
		         order by a.id
		         limit $1`,
		owed: `select b.id from batch b
		        cross join lateral (
		          select v.markdown from artifact_versions v
		           where v.artifact_id = b.id and v.markdown is not null
		           order by v.number desc limit 1
		        ) as latest
		        where latest.markdown ~ '` + refsOneSourceCodeMarkers + `'
		           or latest.markdown ~ ':::ask\{[^\n]*(answer=|selected=)'`,
	},
})

// refsOneSourceSeedStatements builds the cursor read, the batch read and each arm's write.
//
// The batch read locks the cursor row for update so concurrent walkers take different batches.
// It takes up to $1 rows above the active kind's cursor, reads which ones the predicate owes,
// and returns those ids and the last id it took. It takes no lock on refs_one_source_owed and
// reads the source tables under ACCESS SHARE, with no row locks.
//
// The write inserts the owed ids in key order. A row a trigger already owed keeps its
// enqueued_at. The cursor comes from the batch read, never the insert's returning: an id the
// predicate or conflict clause skips must advance the cursor just like an inserted id.
// The last id is null for an empty batch, so the next batch takes the next kind. The last arm
// also marks the walk done when its batch is empty.
func refsOneSourceSeedStatements(arms []refsOneSourceSeedArm) ([]refsOneSourceSeedArm, string, string) {
	var active strings.Builder
	active.WriteString("case when done then -1")
	reads := make([]string, 0, len(arms))
	for index := range arms {
		arm := &arms[index]
		done := ""
		if index == len(arms)-1 {
			// With every cursor null, the last arm can still mark the walk done.
			fmt.Fprintf(&active, " else %d end", index)
			done = `, done = $2::uuid is null`
		} else {
			fmt.Fprintf(&active, " when %s is not null then %d", arm.cursor, index)
		}
		reads = append(reads, fmt.Sprintf(`
		(with batch as (
			%s
		)
		select array(%s) as owed_ids,
		       (select id from batch order by id desc limit 1) as last_id
		 where p.arm = %d)`, arm.batch, arm.owed, index))
		arm.write = `
	with owed as (
		insert into refs_one_source_owed (kind, id)
		select '` + arm.kind + `', id from unnest($1::uuid[]) as ids(id) order by id
		on conflict (kind, id) do nothing
	)
	update refs_one_source_seed set ` + arm.cursor + ` = $2::uuid` + done + `
	returning done
`
	}
	read := `
	with progress as (
		select *, ` + active.String() + ` as arm from refs_one_source_seed for update
	)
	select p.arm, b.owed_ids, b.last_id
	  from progress p left join lateral (
		` + strings.Join(reads, "\n\t\tunion all") + `
	  ) b on true
`
	return arms, read, `select ` + active.String() + ` from refs_one_source_seed`
}

// RefsOneSourceSeedProgress is where the seed's walk stands: the kind it is on, empty once it is
// done, and whether it is done. It reads the one row 20261203001010 creates, by its only key and
// under no lock, which is what a pass of the reference drains' loop costs once the walk has
// finished (docs.Service.RunRefsFormsReconciliation).
func RefsOneSourceSeedProgress(ctx context.Context, pool *Pool) (string, bool, error) {
	var arm int
	if err := pool.QueryRow(ctx, refsOneSourceSeedCursorQuery).Scan(&arm); err != nil {
		return "", false, fmt.Errorf("read the one-source seed's cursor: %w", err)
	}
	if arm == -1 {
		return "", true, nil
	}
	return refsOneSourceSeedArms[arm].kind, false, nil
}

// IsRefsOneSourceSeedGiveWay reports a lock or statement timeout from WalkRefsOneSourceSeed.
// A caller with a cancelled context should handle that first.
func IsRefsOneSourceSeedGiveWay(err error) bool {
	return sqlstate.ReadSQLState(err).Is(pgerrcode.LockNotAvailable, pgerrcode.QueryCanceled)
}

// WalkRefsOneSourceSeed runs one batch of the seed of 20261203001000's refs_one_source_owed: it
// owes the queue the sources stored before the triggers of 20261203001001-20261203001009 went
// live whose edges the rule that gives a mention one source can change, batch sources of one
// kind at a time (refsOneSourceSeedArms, RefsOneSourceSeedBatch), and answers whether the walk
// is now done.
//
// One call is one transaction. The first statement locks the cursor and reads the batch and
// its owed ids without touching the queue. The second inserts those ids in order and advances
// the cursor, moves to the next kind, or records the walk done. The write statement's 400 ms
// timeout counts all its waits, so if the batch waits on a writer, it gives way before a
// writer waiting on one of the batch's keys reaches its deadlock check. A timeout rolls back
// both the owed keys and the cursor update.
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
	var index int
	var owedIDs []pgtype.UUID
	var lastID pgtype.UUID
	if err := tx.QueryRow(ctx, refsOneSourceSeedRead, batch).Scan(&index, &owedIDs, &lastID); err != nil {
		return false, fmt.Errorf("read a one-source seed batch: %w", err)
	}
	if index == -1 {
		return true, nil
	}
	if _, err := tx.Exec(ctx, refsOneSourceSeedStatementTimeout); err != nil {
		return false, fmt.Errorf("set the one-source seed batch's statement timeout: %w", err)
	}
	arm := refsOneSourceSeedArms[index]
	var done bool
	if err := tx.QueryRow(ctx, arm.write, owedIDs, lastID).Scan(&done); err != nil {
		return false, fmt.Errorf("owe the one-source queue a batch of %s sources: %w", arm.kind, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit a one-source seed batch: %w", err)
	}
	return done, nil
}
