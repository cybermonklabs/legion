package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// kept for one release: one-source-ref-repair
const (
	OneSourceCodeMarker     = "'`|(^|\\n)\\ufeff?([ \\t>*+.)0-9-]|\\[\\^[^]\\n]*\\]:)*( {4}|\\t|~~~)'"
	OneSourceBareToken      = "'(^|[^A-Za-z0-9])([A-Z][A-Z0-9]{1,9}-[1-9]|#[A-Za-z0-9_-])'"
	OneSourceJSONCodeMarker = "'`|(\"|\\\\n)\\ufeff?([ >*+.)0-9-]|\\\\t|\\[\\^[^]\"]*\\]:)*( {4}|\\\\t|~~~)'"
	OneSourceJSONBareToken  = "'[A-Z][A-Z0-9]{1,9}-[1-9]|#[A-Za-z0-9_-]'"
	OneSourceAskOpener      = "strpos(%[1]s, ':::') > 0 and (strpos(%[1]s, 'selected=') > 0 or strpos(%[1]s, 'answer=') > 0)"
)

func OneSourceCodeOwed(column string) string {
	return "(" + column + " ~ " + OneSourceCodeMarker + " and " + column + " ~ " + OneSourceBareToken + ")"
}

const oneSourceAskJSON = "(coalesce(options::text, '') || coalesce(answer::text, ''))"

const OneSourceAskOwed = "block_id is not null or ((question ~ " + OneSourceCodeMarker + " or " +
	oneSourceAskJSON + " ~ " + OneSourceJSONCodeMarker + ") and (question || " + oneSourceAskJSON +
	") ~ " + OneSourceJSONBareToken + ")"

type oneSourceSeedKind struct {
	first, after string
}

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

const oneSourceTextColumns = `case when c.candidate then b.%s end, null::jsonb, null::jsonb, false`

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

const oweOneSourceQuery = `
	insert into refs_one_source_seed_owed (kind, id)
	select $1, unnest($2::uuid[])
	on conflict (kind, id) do nothing`

type oneSourceCandidate struct {
	id              string
	text            string
	options, answer []byte
	unparsed        bool
}

type oneSourceEveryCandidate struct{ body string }

func (r oneSourceEveryCandidate) Issues(keys []string) (map[string]bool, error) {
	found := make(map[string]bool, len(keys))
	for _, key := range keys {
		found[key] = true
	}
	return found, nil
}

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

func OneSourceCodeRuleMoves(body string, origins text.Origins) (bool, error) {
	located, err := mentions.Mentions(body, origins, oneSourceEveryCandidate{body: body})
	if err != nil {
		return false, err
	}
	return len(text.Indexed(located)) != len(located), nil
}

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

const oneSourceSeedCursorQuery = `
	select kind, after_id::text from refs_one_source_seed_cursor
	where done_at is null order by position limit 1 for update`

const moveOneSourceSeedCursorQuery = `
	update refs_one_source_seed_cursor
	   set after_id = coalesce($2::uuid, after_id), done_at = case when $3 then now() end
	 where kind = $1`

const oneSourceSeedLeftQuery = `select exists (select 1 from refs_one_source_seed_cursor where done_at is null)`

type OneSourceSeedBatch struct {
	Kind             string
	Read, Candidates int
	Owed             int64
	NewKind, Done    bool
	Held             time.Duration
}

func SeedOneSourceBatch(ctx context.Context, pool Pool, limit int, origins text.Origins, clk clock.Clock) (OneSourceSeedBatch, error) {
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
