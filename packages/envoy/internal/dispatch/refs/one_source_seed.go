package refs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

// The predicates of the one source seed: which stored text the rule that gives each mention one
// source can index differently from the release before (RefsOneSourceSeedOwed). Each is a
// superset of the texts whose edges move: the drain indexes a text again by this build's rule, and
// a text whose edges that rule leaves as they are is written as it was. The sampled count an
// operator runs on production reads the same words (testdata/refs_one_source_seed_sample.sql,
// TestTheSampledCountReadsTheSeedsOwnPredicates), and
// TestTheSeedsPredicatesHoldEveryTextWhoseEdgesTheCodeRuleMoves holds them to the readers.
//
// The code rule (text.Indexed) moves an edge of a text only where the text writes a bare key or a
// bare `#id` inside a code context, since an address written there is a reference still
// (text.Located.Address). So a text owes the index only where it holds both a code marker and a
// bare candidate (OneSourceCodeOwed):
//
//   - OneSourceCodeMarker: what opens each of the three code contexts text.CodeRanges reads. A
//     backtick anywhere opens a code span or a backtick fence. A tilde fence and an indented
//     block open only at a line's start past its containers' markers (codeBlocks): spaces and
//     tabs, a quote's `>`, a list item's `-`, `+`, `*` or digits and `.` or `)`, and a footnote
//     definition's `[^label]:`, after the byte order mark the text may start with. There a fence
//     is `~~~`, and an indented block is four columns of indentation, which is four spaces in a
//     row or a tab, a tab reaching the next four-column stop. Four spaces after any other
//     character open nothing.
//   - OneSourceBareToken: what every bare candidate of mentions.Mentions holds, an issue key's
//     shape (an uppercase letter, one to nine uppercase letters or digits, `-` and a digit from
//     1) or `#` and a block-id character, standing where a candidate may start, which is never
//     after an ASCII letter or digit (mentionStart). A key need not name an issue here: one the
//     resolver finds today may have been written when it named none, and the reverse.
//   - OneSourceJSONCodeMarker and OneSourceJSONBareToken: the same of an ask's text, read as its
//     question followed by the JSON text of its options and answer, where each part's text starts
//     after a `"`, a line feed is written `\n` and a tab `\t`, and a candidate may follow an
//     escape, so the token stands anywhere.
//   - OneSourceAskOpener: a document's markdown that can hold an old ask opener's answer, the two
//     tests DocumentIndexed makes before it scans any block. Any reference written in an opener's
//     answer moves, an address included, so it is not narrowed by a token.
//
// An ask a document block holds (block_id) is owed whatever its text: the release before indexed
// its question and options as the ask's own edges beside the document's (AskIndexedText).
// kept for one release: one-source-ref-repair
const (
	OneSourceCodeMarker     = "'`|(^|\\n)\\ufeff?([ \\t>*+.)0-9-]|\\[\\^[^]\\n]*\\]:)*( {4}|\\t|~~~)'"
	OneSourceBareToken      = "'(^|[^A-Za-z0-9])([A-Z][A-Z0-9]{1,9}-[1-9]|#[A-Za-z0-9_-])'"
	OneSourceJSONCodeMarker = "'`|(\"|\\\\n)\\ufeff?([ >*+.)0-9-]|\\\\t|\\[\\^[^]\"]*\\]:)*( {4}|\\\\t|~~~)'"
	OneSourceJSONBareToken  = "'[A-Z][A-Z0-9]{1,9}-[1-9]|#[A-Za-z0-9_-]'"
	OneSourceAskOpener      = "strpos(%[1]s, ':::') > 0 and (strpos(%[1]s, 'selected=') > 0 or strpos(%[1]s, 'answer=') > 0)"
)

// OneSourceCodeOwed is the code rule's test of the text column holds: a code marker and a bare
// candidate.
func OneSourceCodeOwed(column string) string {
	return "(" + column + " ~ " + OneSourceCodeMarker + " and " + column + " ~ " + OneSourceBareToken + ")"
}

// oneSourceAskJSON is an ask's options and answer as the JSON text of their columns.
const oneSourceAskJSON = "(coalesce(options::text, '') || coalesce(answer::text, ''))"

// OneSourceAskOwed is the seed's test of an ask: held by a document block, or holding a code
// marker in its question or in its options and answer and a bare candidate anywhere in them.
const OneSourceAskOwed = "block_id is not null or ((question ~ " + OneSourceCodeMarker + " or " +
	oneSourceAskJSON + " ~ " + OneSourceJSONCodeMarker + ") and (question || " + oneSourceAskJSON +
	") ~ " + OneSourceJSONBareToken + ")"

// oneSourceSeedKind is how the seed reads one kind of source: its batch statement from the kind's
// start, and past a key.
type oneSourceSeedKind struct {
	first, after string
}

// oneSourceSeedBatch builds a kind's two batch statements around batch, which selects the kind's
// next rows in primary key order with the columns its predicate reads (filtered by $2, a key, in
// the statement past a key, and limited by $1): owed inserts the ids that predicate holds for into
// RefsOneSourceSeedOwed, and the statement answers how many rows the batch read, the last key it
// read, null where it read none, and how many rows it owed.
func oneSourceSeedBatch(kind, read, predicate string) oneSourceSeedKind {
	statement := func(past string) string {
		return `
			with batch as (` + fmt.Sprintf(read, past) + `),
			owed as (
				insert into refs_one_source_seed_owed (kind, id)
				select '` + kind + `', id from batch where ` + predicate + `
				on conflict (kind, id) do nothing
				returning 1
			)
			select (select count(*) from batch)::int,
			       (select id::text from batch order by id desc limit 1),
			       (select count(*) from owed)::bigint`
	}
	return oneSourceSeedKind{first: statement(""), after: statement("where id > $2::uuid")}
}

// oneSourceSeedKinds is each kind's batch statements (oneSourceSeedBatch). A message without an
// issue is indexed by nothing, so its batch reads it and owes nothing for it. A document's batch
// reads the artifacts' keys alone and then, for each, its latest markdown version, the one the
// drain indexes (docs.Service.latestDocumentVersion), by artifact_versions' primary key; an
// artifact with no markdown version owes nothing.
var oneSourceSeedKinds = map[string]oneSourceSeedKind{
	"ask": oneSourceSeedBatch("ask",
		`select id, block_id, question, options, answer from asks %s order by id limit $1`,
		OneSourceAskOwed),
	"comment": oneSourceSeedBatch("comment",
		`select id, body from comments %s order by id limit $1`,
		OneSourceCodeOwed("body")),
	"message": oneSourceSeedBatch("message",
		`select id, issue_key, body from messages %s order by id limit $1`,
		`issue_key is not null and `+OneSourceCodeOwed("body")),
	"artifact": oneSourceSeedBatch("artifact",
		`select a.id, v.markdown
		   from (select id from artifacts %s order by id limit $1) a
		   left join lateral (
		     select markdown from artifact_versions
		     where artifact_id = a.id and markdown is not null
		     order by number desc limit 1
		   ) v on true`,
		OneSourceCodeOwed("markdown")+` or (`+fmt.Sprintf(OneSourceAskOpener, "markdown")+`)`),
}

// oneSourceSeedCursorQuery takes the cursor row of the first kind the seed has not finished, in
// the order the seed reads the kinds, locked to the batch's commit.
const oneSourceSeedCursorQuery = `
	select kind, after_id::text from refs_one_source_seed_cursor
	where done_at is null order by position limit 1 for update`

// moveOneSourceSeedCursorQuery moves the kind $1's cursor to the last key the batch read ($2, the
// key it stood at where the batch read none), and marks the kind finished where $3 says so.
const moveOneSourceSeedCursorQuery = `
	update refs_one_source_seed_cursor
	   set after_id = coalesce($2::uuid, after_id), done_at = case when $3 then now() end
	 where kind = $1`

// oneSourceSeedLeftQuery answers whether any kind is left to seed after this batch's move.
const oneSourceSeedLeftQuery = `select exists (select 1 from refs_one_source_seed_cursor where done_at is null)`

// OneSourceSeedBatch is what one batch of the one source seed did (SeedOneSourceBatch).
type OneSourceSeedBatch struct {
	// Kind is the kind the batch read, empty where every kind was seeded before it began.
	Kind string
	// Read is how many sources it read, and Owed how many rows it inserted into
	// RefsOneSourceSeedOwed.
	Read int
	Owed int64
	// NewKind is that the batch read its kind to its end, so the next batch reads another kind,
	// from its start; Done that no kind is left to seed.
	NewKind, Done bool
	// Held is how long the batch's transaction ran on the caller's clock, from its begin to its
	// commit.
	Held time.Duration
}

// SeedOneSourceBatch runs one batch of the one source seed in a transaction of its own and commits
// it: it takes the cursor of the first kind not yet seeded (refs_one_source_seed_cursor, migration
// 20261219031707), reads up to limit sources of that kind past the cursor's key in primary key
// order, inserts into RefsOneSourceSeedOwed each one the kind's predicate holds for, and moves
// the cursor to the last key it read. A batch that reads fewer than limit has read the kind to its
// end and marks it finished. It answers what it did and how long its transaction ran on clk.
//
// Why batches by primary key, and why here. One statement over every stored text would hold the
// deploy's migrate step for as long as the corpus takes to read, regex tests and detoasting
// included, which grows with the data and which no bound of the migration runner covers safely
// (INFRA-4847's ruling on #10408). A batch is one short transaction that reads its rows by the
// primary key's index from where the last stopped, so its time is set by its limit, which the
// caller sizes by the time the batches before it held (docs.Service.seedOneSource). It writes
// only RefsOneSourceSeedOwed, which no writer of either build inserts into, and its cursor row, so
// no write waits for it, and it takes no lock on a source table beyond its read.
//
// A source written after its kind's cursor passed its key is not read again, nor need it be: the
// relay owes each text the release before indexes and settles (migration 20261219031706), and this
// build indexes its own writes by its own rule. A source read twice, by the seed and the relay, is
// indexed once, and a complete index clears its row of each queue (settleRelayedFormsStatement).
func SeedOneSourceBatch(ctx context.Context, pool Pool, limit int, clk clock.Clock) (OneSourceSeedBatch, error) {
	if limit < 1 {
		limit = 1
	}
	began := clk.Now()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("begin a one source seed batch: %w", err)
	}
	defer tx.Rollback(ctx)
	var batch OneSourceSeedBatch
	var after *string
	switch err := tx.QueryRow(ctx, oneSourceSeedCursorQuery).Scan(&batch.Kind, &after); {
	case errors.Is(err, pgx.ErrNoRows):
		batch.Kind, batch.Done = "", true
		if err := tx.Commit(ctx); err != nil {
			return OneSourceSeedBatch{}, fmt.Errorf("commit a one source seed batch: %w", err)
		}
		batch.Held = clk.Now().Sub(began)
		return batch, nil
	case err != nil:
		return OneSourceSeedBatch{}, fmt.Errorf("take the one source seed's cursor: %w", err)
	}
	statements, known := oneSourceSeedKinds[batch.Kind]
	if !known {
		return OneSourceSeedBatch{}, fmt.Errorf("the one source seed's cursor names %q, a kind it does not read", batch.Kind)
	}
	var last *string
	statement, args := statements.first, []any{limit}
	if after != nil {
		statement, args = statements.after, []any{limit, *after}
	}
	row := tx.QueryRow(ctx, statement, args...)
	if err := row.Scan(&batch.Read, &last, &batch.Owed); err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("seed a batch of %s sources owed the one source index: %w", batch.Kind, err)
	}
	batch.NewKind = batch.Read < limit
	if _, err := tx.Exec(ctx, moveOneSourceSeedCursorQuery, batch.Kind, last, batch.NewKind); err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("move the one source seed's %s cursor: %w", batch.Kind, err)
	}
	if batch.NewKind {
		var left bool
		if err := tx.QueryRow(ctx, oneSourceSeedLeftQuery).Scan(&left); err != nil {
			return OneSourceSeedBatch{}, fmt.Errorf("read whether the one source seed has a kind left: %w", err)
		}
		batch.Done = !left
	}
	if err := tx.Commit(ctx); err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("commit a one source seed batch: %w", err)
	}
	batch.Held = clk.Now().Sub(began)
	return batch, nil
}
