package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The pre-filter of the one source seed: which stored text the rule that gives each mention one
// source can index differently from the release before (RefsOneSourceSeedOwed). Each predicate is
// a superset of the texts whose edges move, cheap to run in the batch's own read; the seed then
// parses each text a predicate holds for and owes only the ones whose edges do move
// (oneSourceMoves). The sampled count an operator runs on production reads the same words
// (testdata/refs_one_source_seed_sample.sql, TestTheSampledCountReadsTheSeedsOwnPredicates), so it
// counts the texts the seed parses, and TestTheSeedsPredicatesHoldEveryTextWhoseEdgesTheCodeRuleMoves
// holds the predicates to the readers.
//
// The code rule (text.Indexed) moves an edge of a text only where the text writes a bare key or a
// bare `#id` inside a code context, since an address written there is a reference still
// (text.Located.Address). So a text can owe the index only where it holds both a code marker and a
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
//   - OneSourceBareToken: what every bare candidate of mentions.Mentions holds, an issue key
//     (keyshape.IssueKeyShape) or `#` and a block-id character, standing where a candidate may start,
//     which is never after an ASCII letter or digit (mentionStart). A key need not name an issue
//     here: one the resolver finds today may have been written when it named none, and the reverse.
//   - OneSourceJSONCodeMarker and OneSourceJSONBareToken: the same of an ask's text, read as its
//     question followed by the JSON text of its options and answer, where each part's text starts
//     after a `"`, a line feed is written `\n` and a tab `\t`, a footnote label may carry JSON
//     escapes such as `\"` or `\\`, and a candidate may follow an escape, so the token stands
//     anywhere.
//   - OneSourceAskOpener: a document's markdown that can hold an old ask opener's answer, the two
//     tests DocumentIndexed makes before it scans any block. Any reference written in an opener's
//     answer moves, an address included, so it is not narrowed by a token.
//
// An ask whose block its document still holds (AskBlockHeldSQL) is owed whatever its text: the
// release before indexed its question and options as the ask's own edges beside the document's
// (AskIndexedText). An ask whose block has left its document is read whole by both rules, so only
// its code can move its edges, and it is parsed as any other ask is.
// kept for one release: one-source-ref-repair
const (
	OneSourceCodeMarker             = "'`|(^|\\n)\\ufeff?([ \\t>*+.)0-9-]|\\[\\^([^]\\\\\\n]|\\\\[^\\n])*\\]:)*( {4}|\\t|~~~)'"
	OneSourceJSONCodeMarker         = "'`|(\"|\\\\n)\\ufeff?([ >*+.)0-9-]|\\\\t|\\[\\^([^]\"\\\\]|\\\\.|\\\\\\\\\\])*\\]:)*( {4}|\\\\t|~~~)'"
	previousOneSourceJSONCodeMarker = "'`|(\"|\\\\n)\\ufeff?([ >*+.)0-9-]|\\\\t|\\[\\^[^]\"]*\\]:)*( {4}|\\\\t|~~~)'"
	OneSourceAskOpener              = "strpos(%[1]s, ':::') > 0 and (strpos(%[1]s, 'selected=') > 0 or strpos(%[1]s, 'answer=') > 0)"
)

const (
	OneSourceBareToken     = "'(^|[^A-Za-z0-9])(" + keyshape.IssueKeyShape + "|#[A-Za-z0-9_-])'"
	OneSourceJSONBareToken = "'" + keyshape.IssueKeyShape + "|#[A-Za-z0-9_-]'"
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

const oneSourceAskCatchUpOwed = "block_id is null and not coalesce(question ~ " + OneSourceCodeMarker + ", false) and " +
	oneSourceAskJSON + " ~ " + OneSourceJSONCodeMarker + " and not (" +
	oneSourceAskJSON + " ~ " + previousOneSourceJSONCodeMarker + ") and (coalesce(question, '') || " +
	oneSourceAskJSON + ") ~ " + OneSourceJSONBareToken

// oneSourceSeedKind is how the seed reads one kind of source: its batch statement from the kind's
// start, and past a key.
type oneSourceSeedKind struct {
	first, after string
}

// oneSourceSeedRead builds a kind's two batch statements around read, which selects the kind's
// next rows in primary key order with the columns its predicate reads (filtered past $2, a key,
// in the statement past a key, and limited by $1). Each answers one row for every source the
// batch read, in key order: its id, whether the kind's predicate holds for it (a candidate), and,
// for a candidate alone, the text columns the seed parses (columns, over the candidate flag c):
// a text, an ask's options and answer as JSON, and whether a document block holds the ask. The
// predicate is a cheap pre-filter, a superset of the texts whose edges move; the seed parses each
// candidate's text in Go and owes only the ones whose edges do (oneSourceMoves).
func oneSourceSeedRead(read, predicate, columns string) oneSourceSeedKind {
	statement := func(past string) string {
		return `
			select b.id::text, c.candidate, ` + columns + `
			  from (` + fmt.Sprintf(read, past) + `) b
			  cross join lateral (select coalesce(` + predicate + `, false) as candidate) c
			 order by b.id`
	}
	return oneSourceSeedKind{first: statement(""), after: statement("where id > $2::uuid")}
}

// oneSourceTextColumns is a comment's or an issue message's candidate columns: its text, and no
// options, answer or block.
const oneSourceTextColumns = `case when c.candidate then b.%s end, null::jsonb, null::jsonb, false`

// oneSourceSeedKinds is each kind's batch statements (oneSourceSeedRead). A message without an
// issue is indexed by nothing, so its batch reads it and owes nothing for it. A document's batch
// reads the artifacts' keys alone and then, for each, its latest markdown version, the one the
// drain indexes (docs.Service.latestDocumentVersion), by artifact_versions' primary key; an
// artifact with no markdown version owes nothing.
var oneSourceSeedKinds = map[string]oneSourceSeedKind{
	"ask": oneSourceSeedRead(
		`select id, block_id, block_artifact_id, question, options, answer from asks %s order by id limit $1`,
		OneSourceAskOwed,
		`case when c.candidate then b.question end, case when c.candidate then coalesce(b.options, '[]'::jsonb) end,
		 case when c.candidate then b.answer end, coalesce(`+AskBlockHeldSQL("b")+`, false)`),
	"comment": oneSourceSeedRead(
		`select id, body from comments %s order by id limit $1`,
		OneSourceCodeOwed("body"),
		fmt.Sprintf(oneSourceTextColumns, "body")),
	"message": oneSourceSeedRead(
		`select id, issue_key, body from messages %s order by id limit $1`,
		`issue_key is not null and `+OneSourceCodeOwed("body"),
		fmt.Sprintf(oneSourceTextColumns, "body")),
	"artifact": oneSourceSeedRead(
		`select a.id, v.markdown
		   from (select id from artifacts %s order by id limit $1) a
		   left join lateral (
		     select `+versions.TextOf("stored")+` as markdown from artifact_versions stored
		     where stored.artifact_id = a.id and `+versions.IsDocument("stored")+`
		     order by stored.number desc limit 1
		   ) v on true`,
		OneSourceCodeOwed("markdown")+` or (`+fmt.Sprintf(OneSourceAskOpener, "markdown")+`)`,
		`case when c.candidate then b.markdown end, null::jsonb, null::jsonb, coalesce(`+
			fmt.Sprintf(OneSourceAskOpener, "b.markdown")+`, false)`),
}

var oneSourceAskCatchUpRead = oneSourceSeedRead(
	`select id, block_id, block_artifact_id, question, options, answer from asks %s order by id limit $1`,
	oneSourceAskCatchUpOwed,
	`case when c.candidate then b.question end, case when c.candidate then coalesce(b.options, '[]'::jsonb) end,
	 case when c.candidate then b.answer end, false`)

// oweOneSourceQuery inserts into RefsOneSourceSeedOwed the sources of kind $1 whose ids $2 holds.
const oweOneSourceQuery = `
	insert into refs_one_source_seed_owed (kind, id)
	select $1, unnest($2::uuid[])
	on conflict (kind, id) do nothing`

const oweOneSourceLiveQuery = `
	insert into refs_one_source_owed (kind, id)
	select $1, unnest($2::uuid[])
	on conflict (kind, id) do nothing`

// oneSourceCandidate is a source a batch's pre-filter holds for, with the columns its text is
// parsed from (oneSourceSeedRead). unparsed is that the source is owed whatever its text: an ask
// whose block its document still holds, and a document that can hold an old ask opener's answer.
type oneSourceCandidate struct {
	id              string
	text            string
	options, answer []byte
	unparsed        bool
}

// oneSourceEveryCandidate is the mention resolver the seed parses a text with: it resolves every
// bare key the text writes to an issue and every `#id` to a question block, whether or not one
// stands under it now, since the rule before indexed the keys that named an issue when the text
// was written, and an issue or a block made or gone since moves nothing the seed can see. So the
// parse answers every reference any resolution could give the text, and the seed owes the text
// where any of them is one the code rule drops. A short id stays as the text writes it: it stands
// in an address, and an address is a reference wherever it is written.
type oneSourceEveryCandidate struct{ body string }

func (r oneSourceEveryCandidate) Issues(keys []string) (map[string]bool, error) {
	found := make(map[string]bool, len(keys))
	for _, key := range keys {
		found[key] = true
	}
	return found, nil
}

// Questions answers each run of block-id bytes after a `#` in the text as a question block, the
// run mentions.Mentions reads as a `#id` (bareCandidates).
func (r oneSourceEveryCandidate) Questions() (map[string]text.Ref, error) {
	ids := map[string]text.Ref{}
	for index := 0; index < len(r.body); index++ {
		if r.body[index] != '#' {
			continue
		}
		end := index + 1
		for end < len(r.body) && mentions.IsBlockIDByte(r.body[end]) {
			end++
		}
		if end > index+1 {
			id := r.body[index+1 : end]
			ids[id] = text.Ref{Kind: "ask", ID: id}
		}
		index = end - 1
	}
	return ids, nil
}

func (r oneSourceEveryCandidate) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }

// OneSourceCodeRuleMoves reports whether the code rule moves an edge of body: whether its scan, as
// the indexer scans it (mentions.Mentions) with every candidate resolved (oneSourceEveryCandidate),
// holds a reference written bare in code, the one kind text.Indexed drops that the rule before
// indexed.
func OneSourceCodeRuleMoves(body string, origins text.Origins) (bool, error) {
	located, err := mentions.Mentions(body, origins, oneSourceEveryCandidate{body: body})
	if err != nil {
		return false, err
	}
	return len(text.Indexed(located)) != len(located), nil
}

// oneSourceMoves reports whether this build's rule moves an edge of the candidate, a source of
// kind. An ask whose block its document still holds and a document that can hold an old ask
// opener's answer are owed unparsed (oneSourceCandidate.unparsed): the rule before indexed the
// first's question and options as its own edges, which this one leaves to the document
// (AskIndexedText), and every reference in the second's answer moves, an address included
// (DocumentIndexed). Any other text is owed where the code rule moves an edge of it
// (OneSourceCodeRuleMoves), an ask whose block left its document among them; an ask is read part
// by part, as its index reads it (AskParts).
func oneSourceMoves(origins text.Origins, kind string, candidate oneSourceCandidate) (bool, error) {
	if candidate.unparsed {
		return true, nil
	}
	if kind != "ask" {
		return OneSourceCodeRuleMoves(candidate.text, origins)
	}
	ask := model.Ask{ID: candidate.id, Question: candidate.text}
	if err := json.Unmarshal(candidate.options, &ask.Options); err != nil {
		return false, fmt.Errorf("decode the options of ask %s: %w", candidate.id, err)
	}
	if len(candidate.answer) > 0 {
		var answer model.AskAnswer
		if err := json.Unmarshal(candidate.answer, &answer); err != nil {
			return false, fmt.Errorf("decode the answer of ask %s: %w", candidate.id, err)
		}
		ask.Answer = &answer
	}
	for _, part := range AskParts(ask) {
		if moved, err := OneSourceCodeRuleMoves(part.Text, origins); err != nil || moved {
			return moved, err
		}
	}
	return false, nil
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

const oneSourceAskCatchUpCursorQuery = `
	select after_id::text from refs_one_source_ask_catchup_cursor
	where done_at is null limit 1 for update`

const moveOneSourceAskCatchUpCursorQuery = `
	update refs_one_source_ask_catchup_cursor
	   set after_id = coalesce($1::uuid, after_id), done_at = case when $2 then now() end`

// OneSourceSeedBatch is what one batch of the one source seed did (SeedOneSourceBatch).
type OneSourceSeedBatch struct {
	// Kind is the kind the batch read, empty where every kind was seeded before it began.
	Kind string
	// Read is how many sources it read, Candidates how many of them its pre-filter held for and it
	// parsed, and Owed how many rows it inserted into the queue it owes: RefsOneSourceSeedOwed for
	// the seed, RefsOneSourceOwed for the ask catch-up.
	Read, Candidates int
	Owed             int64
	// NewKind is that the batch read its kind to its end, so the next batch reads another kind,
	// from its start; Done that no kind is left to seed.
	NewKind, Done bool
	// Held is how long the batch's transaction ran on the caller's clock, from its begin to its
	// commit.
	Held time.Duration
}

// SeedOneSourceBatch runs one batch of the one source seed in a transaction of its own and commits
// it: it takes the cursor of the first kind not yet seeded, reads up to limit sources of that kind past the cursor's key in primary key
// order, parses each the kind's pre-filter holds for (oneSourceMoves, reading with origins as the
// indexer does), inserts into RefsOneSourceSeedOwed each one whose edges this build's rule moves,
// and moves the cursor to the last key it read. A batch that reads fewer than limit has read the
// kind to its end and marks it finished. It answers what it did and how long its transaction ran on
// clk.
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
// Why parse. The drain indexes each owed source again, a write of its edges, its blocks and its
// queues' rows, and the pre-filter held for most stored comments (INFRA-4847's production sample).
// The write is many times the parse: measured on this repository's markdown, a 2.4 KB comment
// parses in 0.19 ms and its re-index writes in 5.76 ms, and a 6.9 KB document in 0.52 ms against
// 11.35 ms; the parse owed 200 of the 2,330 comments and 149 of the 1,387 documents the pre-filter
// held. The parse reads the text with the indexer's own scanner (OneSourceCodeRuleMoves) and needs no
// read beyond the batch's, so a text the pre-filter holds for whose code holds no bare candidate is
// owed nothing: a key or a `#id` written in prose beside a code span, one glued to a word, a code
// span holding an address alone. Resolution is the one thing it does not narrow: every bare
// candidate counts as resolved (oneSourceEveryCandidate), since an issue or a block made or gone
// since the text was written moves nothing the seed can see.
//
// A source written after its kind's cursor passed its key is not read again, nor need it be: the
// relay owes each text the release before indexes and settles, and this
// build indexes its own writes by its own rule. A source read twice, by the seed and the relay, is
// indexed once, and a complete index clears its row of each queue (settleRelayedFormsStatement).
func SeedOneSourceBatch(ctx context.Context, pool Pool, limit int, origins text.Origins, clk clock.Clock) (OneSourceSeedBatch, error) {
	if limit < 1 {
		limit = 1
	}
	began := clk.Now()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("begin a one source seed batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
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
	statement, args := statements.first, []any{limit}
	if after != nil {
		statement, args = statements.after, []any{limit, *after}
	}
	candidates, last, err := readOneSourceBatch(ctx, tx, statement, args, &batch)
	if err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("read a batch of %s sources the one source seed owes: %w", batch.Kind, err)
	}
	var owed []string
	for _, candidate := range candidates {
		moved, err := oneSourceMoves(origins, batch.Kind, candidate)
		if err != nil {
			return OneSourceSeedBatch{}, fmt.Errorf("parse %s %s for the one source seed: %w", batch.Kind, candidate.id, err)
		}
		if moved {
			owed = append(owed, candidate.id)
		}
	}
	if len(owed) > 0 {
		tag, err := tx.Exec(ctx, oweOneSourceQuery, batch.Kind, owed)
		if err != nil {
			return OneSourceSeedBatch{}, fmt.Errorf("owe %d %s sources the one source index: %w", len(owed), batch.Kind, err)
		}
		batch.Owed = tag.RowsAffected()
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

// CatchUpOneSourceAsksBatch runs one bounded transaction of the ask catch-up pass: it locks
// refs_one_source_ask_catchup_cursor, reads up to limit asks past its cursor in primary key order
// before filtering to the class newly admitted by OneSourceJSONCodeMarker, parses each candidate
// with oneSourceMoves before acquiring any live-queue row lock, inserts exact moved asks into
// RefsOneSourceOwed preserving existing timestamps, and commits the owed rows with the cursor move.
// kept for one release: one-source-ref-repair
func CatchUpOneSourceAsksBatch(ctx context.Context, pool Pool, limit int, origins text.Origins, clk clock.Clock) (OneSourceSeedBatch, error) {
	if limit < 1 {
		limit = 1
	}
	began := clk.Now()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("begin a one source ask catch-up batch: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var batch OneSourceSeedBatch
	var after *string
	switch err := tx.QueryRow(ctx, oneSourceAskCatchUpCursorQuery).Scan(&after); {
	case errors.Is(err, pgx.ErrNoRows):
		batch.Kind, batch.Done = "", true
		if err := tx.Commit(ctx); err != nil {
			return OneSourceSeedBatch{}, fmt.Errorf("commit a one source ask catch-up batch: %w", err)
		}
		batch.Held = clk.Now().Sub(began)
		return batch, nil
	case err != nil:
		return OneSourceSeedBatch{}, fmt.Errorf("take the one source ask catch-up cursor: %w", err)
	}
	batch.Kind = "ask"
	statement, args := oneSourceAskCatchUpRead.first, []any{limit}
	if after != nil {
		statement, args = oneSourceAskCatchUpRead.after, []any{limit, *after}
	}
	candidates, last, err := readOneSourceBatch(ctx, tx, statement, args, &batch)
	if err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("read a batch of asks the one source catch-up owes: %w", err)
	}
	var owed []string
	for _, candidate := range candidates {
		moved, err := oneSourceMoves(origins, "ask", candidate)
		if err != nil {
			return OneSourceSeedBatch{}, fmt.Errorf("parse ask %s for the one source catch-up: %w", candidate.id, err)
		}
		if moved {
			owed = append(owed, candidate.id)
		}
	}
	if len(owed) > 0 {
		tag, err := tx.Exec(ctx, oweOneSourceLiveQuery, "ask", owed)
		if err != nil {
			return OneSourceSeedBatch{}, fmt.Errorf("owe %d asks the one source index: %w", len(owed), err)
		}
		batch.Owed = tag.RowsAffected()
	}
	batch.Done = batch.Read < limit
	batch.NewKind = batch.Done
	if _, err := tx.Exec(ctx, moveOneSourceAskCatchUpCursorQuery, last, batch.Done); err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("move the one source ask catch-up cursor: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return OneSourceSeedBatch{}, fmt.Errorf("commit a one source ask catch-up batch: %w", err)
	}
	batch.Held = clk.Now().Sub(began)
	return batch, nil
}

// readOneSourceBatch runs a kind's batch statement and answers its candidates and the last key
// it read, nil where it read none, counting the rows read and the candidates in batch.
func readOneSourceBatch(ctx context.Context, tx pgx.Tx, statement string, args []any, batch *OneSourceSeedBatch) ([]oneSourceCandidate, *string, error) {
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var candidates []oneSourceCandidate
	var last *string
	for rows.Next() {
		var id string
		var candidate bool
		var body *string
		var options, answer []byte
		var unparsed bool
		if err := rows.Scan(&id, &candidate, &body, &options, &answer, &unparsed); err != nil {
			return nil, nil, err
		}
		batch.Read++
		last = &id
		if candidate && body != nil {
			candidates = append(candidates, oneSourceCandidate{id: id, text: *body, options: options, answer: answer, unparsed: unparsed})
		}
	}
	batch.Candidates = len(candidates)
	return candidates, last, rows.Err()
}
