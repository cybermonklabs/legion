package textversions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ruleSet struct {
	version         int
	rules           map[string]rule
	post            postBodyRead
	history         bool
	types, askTypes []string
}

func newRuleSet(version int, rules map[string]rule, post postBodyRead, history bool) ruleSet {
	types := slices.Sorted(maps.Keys(rules))
	asks := slices.DeleteFunc(slices.Clone(types), func(eventType string) bool {
		return !strings.HasPrefix(eventType, "ask.")
	})
	return ruleSet{version: version, rules: rules, post: post, history: history, types: types, askTypes: asks}
}

var currentRules = newRuleSet(RulesVersion, versionRules, postBody, true)

var rulesAdded = map[int][]string{
	2: {"comment.deleted", "message.deleted", "message.edited"},
}

func rereadTypes(stored, current int) []string {
	var types []string
	for version := stored + 1; version <= current; version++ {
		types = append(types, rulesAdded[version]...)
	}
	slices.Sort(types)
	return slices.Compact(types)
}

func (r *ruleSet) changeTypes(again []string) []string {
	types := append(slices.Clone(again), r.post.laterTypes...)
	slices.Sort(types)
	return slices.Compact(types)
}

type rereadProgress struct {
	cursor, after int64
}

func (f *filler) rereadBatch(ctx context.Context, tx pgx.Tx, started time.Time, cursor int64, stored int) (batchResult, error) {
	if f.reread.cursor != cursor {
		f.reread = rereadProgress{cursor: cursor}
	}
	again := rereadTypes(stored, f.rules.version)
	changes := f.rules.changeTypes(again)
	read, candidates, err := f.readLog(ctx, tx, rereadEventsQuery, f.reread.after, math.MaxInt64, changes, nil)
	if err != nil {
		return batchResult{}, err
	}
	got, n, err := decideReread(ctx, tx, f.logger, f.rules, f.reads, read, cursor, again, f.bound)
	if err != nil && !errors.Is(err, errUnreadablePayload) {
		return batchResult{}, fmt.Errorf("keyword fill: read again: %w", err)
	}
	unreadable := err
	end := len(read) == candidates && candidates < f.maxEvents
	whole := n == len(read)
	read = read[:n]
	result := batchResult{
		reread: true, events: n, bytes: got.Bytes, entries: got.Entries, rows: len(got.Versions), cut: got.Cut,
		redone: len(got.redone), cursor: cursor,
	}
	if n > 0 {
		result.first = read[0].ID
	}
	raise := unreadable == nil && whole && end
	if _, err := tx.Exec(ctx, batchWriteQuery, statementTimeout(result.bytes)); err != nil {
		return batchResult{}, fmt.Errorf("keyword fill: bound the re-read's statements: %w", err)
	}
	if err := writeRedone(ctx, tx, got.redone); err != nil {
		return batchResult{gaveWay: lockNotAvailable(err), cursor: cursor}, fmt.Errorf("keyword fill: read again: %w", err)
	}
	if err := insertVersions(ctx, tx, f.reads, got.Versions, true); err != nil {
		return batchResult{gaveWay: lockNotAvailable(err), cursor: cursor}, fmt.Errorf("keyword fill: read again: %w", err)
	}
	if raise {
		if _, err := tx.Exec(ctx, raiseRulesQuery, f.rules.version); err != nil {
			return batchResult{}, fmt.Errorf("keyword fill: raise the rules version to %d: %w", f.rules.version, err)
		}
		result.raised = true
	}
	if err := tx.Commit(ctx); err != nil {
		return batchResult{}, fmt.Errorf("keyword fill: commit the re-read's batch: %w", err)
	}
	result.took = f.clock.Now().Sub(started)
	switch {
	case raise:
		f.reread = rereadProgress{}
	case n > 0:
		f.reread.after = read[n-1].ID
	}
	if unreadable != nil {
		return result, fmt.Errorf("keyword fill: read again: %w", unreadable)
	}
	return result, nil
}

type rereadDecided struct {
	decided
	redone []version
}

type rereadPost struct {
	key          item
	named, again bool
}

func decideReread(ctx context.Context, tx pgx.Tx, logger *slog.Logger, rules *ruleSet, reads *versionReads, events []event, cursor int64, again []string, bound batchBound) (rereadDecided, int, error) {
	decide := make(map[string]bool, len(again))
	for _, eventType := range again {
		decide[eventType] = true
	}
	posts := make([]rereadPost, len(events))
	last := map[item]int32{}
	var items []item
	var priors []priorKey
	read := len(events)
	var unreadable error
	for index, e := range events {
		if index > 0 && e.ID <= events[index-1].ID {
			return rereadDecided{}, 0, fmt.Errorf("read again: event %d comes after event %d, out of id order", e.ID, events[index-1].ID)
		}
		var post rereadPost
		if apply, ok := rules.rules[e.Type]; ok && e.ID <= cursor && decide[e.Type] {
			v, started, err := apply(e, noLatest)
			if err != nil {
				if !errors.Is(err, errUnreadablePayload) {
					return rereadDecided{}, 0, eventError(e, err)
				}
				read, unreadable = index, eventError(e, err)
				break
			}
			if started {
				post = rereadPost{key: item{v.Kind, v.ID}, named: true, again: true}
				priors = append(priors, priorKey{event: e.ID, post: post.key, seq: e.Seq})
			}
		} else if p, _, ok, err := decodePost(e); err == nil && ok {
			post = rereadPost{key: item{kindComment, p.ID}, named: true}
		}
		if !post.named {
			continue
		}
		posts[index] = post
		if seq, seen := last[post.key]; !seen {
			items = append(items, post.key)
		} else if seq > e.Seq {
			continue
		}
		last[post.key] = e.Seq
	}
	events, posts = events[:read], posts[:read]
	d := &decider{tx: tx, logger: logger, rules: rules, reads: reads, batch: map[item]*version{}, specs: map[specVersion]specText{},
		tokens: map[uint64]struct{}{}}
	var out rereadDecided
	redone, err := d.redo(ctx, items, last)
	if err != nil {
		return rereadDecided{}, 0, err
	}
	if d.before, err = priorVersions(ctx, tx, priors); err != nil {
		return rereadDecided{}, 0, err
	}
	for _, prior := range d.before {
		for _, row := range redone[item{prior.Kind, prior.ID}] {
			if row.EventSeq == prior.EventSeq {
				prior.Body, prior.BodyFrom = row.Body, row.BodyFrom
			}
		}
	}
	counted := map[item]bool{}
	for index, e := range events {
		post := posts[index]
		size := e.PayloadBytes + e.RowBodyBytes
		var entries int64
		var v version
		var starts bool
		if post.again {
			if v, starts, err = d.start(ctx, e); err != nil {
				return rereadDecided{}, 0, eventError(e, err)
			}
			if size, err = d.size(e, v, starts); err != nil {
				return rereadDecided{}, 0, eventError(e, err)
			}
			entries = d.entries(v, starts)
		}
		first := post.named && !counted[post.key]
		if first {
			for _, row := range redone[post.key] {
				size += int64(len(row.Body))
				entries += keywordEntries(d.tokens, row.Body)
			}
		}
		if !d.out.admit(bound, index, size, entries) {
			out.decided = d.out
			return out, index, nil
		}
		if first {
			counted[post.key] = true
			out.redone = append(out.redone, redone[post.key]...)
		}
		d.flush()
		if starts {
			d.keep(v)
		}
	}
	out.decided = d.out
	return out, read, unreadable
}

var redoRowsQuery = `
	select r.kind, r.id, r.event_seq,
	       e.id, e.type, e.issue_key, e.artifact_id::text, e.seq, e.created_at, coalesce(e.payload->>'body', '')
	  from unnest($1::text[], $2::text[], $3::integer[]) as p (kind, id, seq)
	  join public.search_text_versions r on r.kind = any(` + store.TextVersionKinds("p.kind") + `) and r.id = p.id and r.event_seq < p.seq
	  join public.events e on e.id = r.event_id
	 where r.body_from in ('row', 'blocks', 'cut')
	 order by r.kind, r.id, r.event_seq`

func (d *decider) redo(ctx context.Context, items []item, last map[item]int32) (map[item][]version, error) {
	if len(items) == 0 {
		return nil, nil
	}
	kinds, ids, seqs := make([]string, len(items)), make([]string, len(items)), make([]int32, len(items))
	for index, key := range items {
		kinds[index], ids[index], seqs[index] = key.kind, key.id, last[key]
	}
	type stale struct {
		row version
		e   event
	}
	rows, err := d.tx.Query(ctx, redoRowsQuery, kinds, ids, seqs)
	if err != nil {
		return nil, fmt.Errorf("read the rows to decide again of %d posts: %w", len(items), err)
	}
	var stales []stale
	for rows.Next() {
		var s stale
		if err := rows.Scan(&s.row.Kind, &s.row.ID, &s.row.EventSeq,
			&s.e.ID, &s.e.Type, &s.e.IssueKey, &s.e.ArtifactID, &s.e.Seq, &s.e.CreatedAt, &s.row.Body); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the rows to decide again of %d posts: %w", len(items), err)
		}
		stales = append(stales, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows to decide again of %d posts: %w", len(items), err)
	}
	redone := map[item][]version{}
	read := make([]version, 0, len(stales))
	for _, s := range stales {
		v := s.row
		v.BodyTruncated = true
		if err := d.wholeBody(ctx, s.e, &v); err != nil {
			return nil, err
		}
		read = append(read, v)
	}
	changed, err := changedVersions(ctx, d.tx, read)
	if err != nil {
		return nil, err
	}
	for _, v := range changed {
		key := item{v.Kind, v.ID}
		redone[key] = append(redone[key], v)
	}
	return redone, nil
}

const changedVersionsQuery = `
	select r.place
	  from unnest($1::text[], $2::text[], $3::integer[], $4::text[], $5::text[]) with ordinality as r (kind, id, event_seq, body, body_from, place)
	  join public.search_text_versions t on t.kind = r.kind and t.id = r.id and t.event_seq = r.event_seq
	 where t.body_from <> r.body_from or t.search <> ` + ItemVectorSQL + `
	 order by r.place`

func changedVersions(ctx context.Context, tx pgx.Tx, rows []version) ([]version, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	places, err := tx.Query(ctx, changedVersionsQuery, versionTexts(rows)...)
	if err != nil {
		return nil, fmt.Errorf("compare %d rows decided again: %w", len(rows), err)
	}
	changed, err := pgx.CollectRows(places, func(row pgx.CollectableRow) (version, error) {
		var place int
		if err := row.Scan(&place); err != nil {
			return version{}, err
		}
		return rows[place-1], nil
	})
	if err != nil {
		return nil, fmt.Errorf("compare %d rows decided again: %w", len(rows), err)
	}
	return changed, nil
}

func versionTexts(rows []version) []any {
	n := len(rows)
	kinds, ids, bodies, froms, seqs := make([]string, n), make([]string, n), make([]string, n), make([]string, n), make([]int32, n)
	for index, v := range rows {
		kinds[index], ids[index], seqs[index], bodies[index], froms[index] = v.Kind, v.ID, v.EventSeq, v.Body, v.BodyFrom
	}
	return []any{kinds, ids, seqs, bodies, froms}
}

type priorKey struct {
	event int64
	post  item
	seq   int32
}

var priorVersionsQuery = `
	select k.event_id, l.kind, l.id, l.event_seq, coalesce(` + store.TextVersionWords("l") + `, ''), l.body_from
	  from unnest($1::bigint[], $2::text[], $3::text[], $4::integer[]) as k (event_id, kind, id, seq)
	  cross join lateral (
	        (select v.kind, v.id, v.event_id, v.event_seq, v.body_from, v.search
	           from public.search_text_versions v
	          where v.kind = k.kind and v.id = k.id and v.event_seq < k.seq
	          order by v.event_seq desc
	          limit 1)
	        union all
	        (select v.kind, v.id, v.event_id, v.event_seq, v.body_from, v.search
	           from public.search_text_versions v
	          where k.kind = 'comment' and v.kind = 'message' and v.id = k.id and v.event_seq < k.seq
	          order by v.event_seq desc
	          limit 1)
	        order by event_seq desc
	        limit 1) l`

func priorVersions(ctx context.Context, tx pgx.Tx, keys []priorKey) (map[int64]*version, error) {
	before := make(map[int64]*version, len(keys))
	if len(keys) == 0 {
		return before, nil
	}
	events, kinds, ids, seqs := make([]int64, len(keys)), make([]string, len(keys)), make([]string, len(keys)), make([]int32, len(keys))
	for index, key := range keys {
		events[index], kinds[index], ids[index], seqs[index] = key.event, key.post.kind, key.post.id, key.seq
	}
	rows, err := tx.Query(ctx, priorVersionsQuery, events, kinds, ids, seqs)
	if err != nil {
		return nil, fmt.Errorf("read the rows before %d events read again: %w", len(keys), err)
	}
	defer rows.Close()
	for rows.Next() {
		var event int64
		var v version
		if err := rows.Scan(&event, &v.Kind, &v.ID, &v.EventSeq, &v.Body, &v.BodyFrom); err != nil {
			return nil, fmt.Errorf("read the rows before %d events read again: %w", len(keys), err)
		}
		before[event] = &v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows before %d events read again: %w", len(keys), err)
	}
	return before, nil
}

const redoQuery = `
	select count(*) filter (where public.search_text_version_rewrite(r.kind, r.id, r.event_seq, r.body, r.body_from, ` + ItemVectorSQL + `))
	  from unnest($1::text[], $2::text[], $3::integer[], $4::text[], $5::text[]) as r (kind, id, event_seq, body, body_from)`

func writeRedone(ctx context.Context, tx pgx.Tx, rows []version) error {
	if len(rows) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, redoQuery, versionTexts(rows)...); err != nil {
		return fmt.Errorf("write %d rows decided again: %w", len(rows), err)
	}
	return nil
}
