package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	textLinksCompareTarget = 500 * time.Millisecond
	textLinksMostCounted   = 50_000
)

type textLinksComparePlace struct {
	Kind    string        `json:"kind,omitempty"`
	ID      string        `json:"id,omitempty"`
	Counted *referenceKey `json:"counted,omitempty"`
}

type referenceKey struct {
	FromKind string `json:"from_kind"`
	FromID   string `json:"from_id"`
	ToKind   string `json:"to_kind"`
	ToID     string `json:"to_id"`
}

// Compare compares the next batch of texts after place: what text_links has of them with what the five
// old tables, the facts and the events say. One statement reads both, so a save that runs beside it
// makes no difference. It states again what a row of text_links holds and does not call
// text_links_follow, whose mistakes it has to find. After the last text it counts the rows of refs that
// start at no text, in slices of the key of refs. A batch that ran into the time limit of a statement comes
// again with half the texts or rows.
//
// The statement brings two lists of links that have no index together by full joins and groups alone. For
// another join the planner can pick a nested loop, which takes minutes for a large text.
func (c *TextLinks) Compare(ctx context.Context, tx pgx.Tx, place json.RawMessage) (store.TableCopyCompared, error) {
	compared, err := c.compareBatch(ctx, tx, place)
	if store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) && ctx.Err() == nil {
		c.compareSize, c.countSize = c.compareSize/2, c.countSize/2
	}
	return compared, err
}

func (c *TextLinks) compareBatch(ctx context.Context, tx pgx.Tx, place json.RawMessage) (store.TableCopyCompared, error) {
	at := textLinksComparePlace{}
	if len(place) > 0 {
		if err := json.Unmarshal(place, &at); err != nil {
			return store.TableCopyCompared{}, fmt.Errorf("read the place of the comparison of text_links: %w", err)
		}
	}
	if at.Counted != nil {
		return c.countUnknownTexts(ctx, tx, *at.Counted)
	}
	if at.Kind == "" {
		at.Kind = textLinkSources[0].kind
	}
	source, err := textLinkSourceOf(at.Kind)
	if err != nil {
		return store.TableCopyCompared{}, err
	}
	c.compareSize = max(c.compareSize, 1)
	started := clock.Real().Now()
	ids, err := source.textsAfter(ctx, tx, at.ID, c.compareSize, true)
	if err != nil {
		return store.TableCopyCompared{}, err
	}
	compared, err := source.compare(ctx, tx, ids)
	if err != nil {
		return store.TableCopyCompared{}, err
	}
	compared.Counts["texts"] = int64(len(ids))
	if len(ids) == c.compareSize {
		at.ID = ids[len(ids)-1]
	} else {
		at.Kind, at.ID = kindAfter(at.Kind), ""
		if at.Kind == "" {
			at.Counted = &referenceKey{}
		}
	}
	c.compareSize = store.NextTimedBatch(c.compareSize, textLinksMostTexts, clock.Real().Now().Sub(started), textLinksCompareTarget, at.ID == "")
	compared.Next, err = json.Marshal(at)
	return compared, err
}

// Equal says whether both places hold the same links of one text, under the lock that a save of it
// takes. Where it cannot hold the text now, it says no.
func (c *TextLinks) Equal(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (bool, error) {
	source, held, err := holdLinkedText(ctx, tx, item)
	if err != nil || !held {
		return false, err
	}
	compared, err := source.compare(ctx, tx, []string{item.ID})
	return len(compared.Differs) == 0 && !compared.Waits && err == nil, err
}

func (c *TextLinks) countUnknownTexts(ctx context.Context, tx pgx.Tx, after referenceKey) (store.TableCopyCompared, error) {
	c.countSize = max(c.countSize, 1)
	started := clock.Real().Now()
	var rows int
	var unknown int64
	last := after
	if err := tx.QueryRow(ctx, `
		with slice as materialized (
			select from_kind, from_id, to_kind, to_id from refs
			where (from_kind, from_id, to_kind, to_id) > ($1, $2, $3, $4)
			order by from_kind, from_id, to_kind, to_id limit $5
		),
		counted as (
			select count(*) as rows,
				count(*) filter (where from_kind not in ('artifact', 'ask', 'comment', 'message') or not from_id`+isTextID+`) as unknown
			from slice
		)
		select counted.rows, counted.unknown, coalesce(last.from_kind, ''), coalesce(last.from_id, ''), coalesce(last.to_kind, ''), coalesce(last.to_id, '')
		from counted left join lateral (
			select * from slice order by from_kind desc, from_id desc, to_kind desc, to_id desc limit 1
		) last on true`, after.FromKind, after.FromID, after.ToKind, after.ToID, c.countSize).
		Scan(&rows, &unknown, &last.FromKind, &last.FromID, &last.ToKind, &last.ToID); err != nil {
		return store.TableCopyCompared{}, fmt.Errorf("count the references of an unknown text: %w", err)
	}
	compared := store.TableCopyCompared{Counts: map[string]int64{"unknown_text": unknown}, Done: rows < c.countSize}
	c.countSize = store.NextTimedBatch(c.countSize, textLinksMostCounted, clock.Real().Now().Sub(started), textLinksCompareTarget, compared.Done)
	if compared.Done {
		return compared, nil
	}
	var err error
	compared.Next, err = json.Marshal(textLinksComparePlace{Counted: &last})
	return compared, err
}

func (s textLinkSource) compare(ctx context.Context, tx pgx.Tx, ids []string) (store.TableCopyCompared, error) {
	compared := store.TableCopyCompared{Counts: map[string]int64{}}
	if len(ids) == 0 {
		return compared, nil
	}
	rows, err := tx.Query(ctx, s.compareStatement(), ids, s.kind, TextLinksCopy)
	if err != nil {
		return compared, fmt.Errorf("compare the links of %d %ss: %w", len(ids), s.kind, err)
	}
	type line struct{ What, Name, Value string }
	lines, err := pgx.CollectRows(rows, pgx.RowToStructByPos[line])
	if err != nil {
		return compared, fmt.Errorf("compare the links of %d %ss: %w", len(ids), s.kind, err)
	}
	for _, line := range lines {
		item := store.OpenTableCopyItem{Kind: s.kind, ID: line.Name, Why: store.TableCopyDiffers, Detail: line.Value}
		switch line.What {
		case "differs":
			compared.Differs = append(compared.Differs, item)
		case "waits":
			compared.Waits = true
		case "count":
			count, err := strconv.ParseInt(line.Value, 10, 64)
			if err != nil {
				return compared, fmt.Errorf("read the count %s of a comparison: %w", line.Name, err)
			}
			compared.Counts[line.Name] = count
		default:
			return compared, fmt.Errorf("a comparison answered a line %q", line.What)
		}
	}
	return compared, nil
}

func (s textLinkSource) compareStatement() string {
	version, node, address := `null::integer`, `null::text`, `null::text`
	if s.kind == graphstore.KindArtifact {
		version, node, address = `l.created_version`, `l.node_kind`, `l.node_address`
	}
	return `
	with open as (
		select o.id::uuid as id from table_copy_open o
		where o.copy = $3 and o.kind = $2 and o.id = any($1::text[]) and o.why <> '` + store.TableCopyDiffers + `'
	),
	block_link as materialized (
		select l.` + s.item + ` as id, l.block_id, l.kind, l.to_kind, l.to_id, l.created_at, l.source_seq,
			` + version + ` as created_version, ` + node + ` as node_kind, ` + address + ` as node_address
		from ` + s.links + ` l where l.` + s.item + ` = any($1::uuid[]) and l.kind <> '` + graphstore.TupleDecidedBy + `'
	),
	fact as materialized (
		` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`,
		`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.at, t.source_event, t.legacy_source_seq, t.asserted`,
		`(t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id) in (
				select b.node_kind, b.node_address, b.kind, b.to_kind, b.to_id from block_link b where b.node_kind is not null)
			and t.to_kind <> '`+graphstore.KindValue+`' and t.kind <> '`+graphstore.TupleDeliveredTo+`'`) + `
	),
	old as (
		select b.id, b.block_id, b.kind, b.to_kind, b.to_id, b.created_version,
			b.node_kind is not null as names_node, fact.from_id is not null as by_fact, fact.asserted, b.created_at, b.source_seq,
			fact.at as fact_at, fact.legacy_source_seq as fact_seq, fact.source_event as fact_event
		from block_link b
		full join fact on fact.from_kind = b.node_kind and fact.from_id = b.node_address and fact.kind = b.kind
			and fact.to_kind = b.to_kind and fact.to_id = b.to_id
		union all
		select m.id, '', 'mentions', m.to_kind, m.to_id, null, false, false, null, max(m.created_at), max(m.source_seq), null, null, null
		from (
			select r.from_id::uuid as id, r.to_kind, r.to_id, r.created_at, r.source_seq, false as in_block
			from refs r where r.from_kind = $2 and r.from_id = any($1::text[])
			union all
			select b.id, b.to_kind, b.to_id, null, null, true from block_link b
		) m
		group by m.id, m.to_kind, m.to_id having not bool_or(m.in_block)
	),
	due as (
		select o.id, o.block_id, o.kind, o.to_kind, o.to_id, o.created_version,
			case when o.by_fact then o.fact_at else o.created_at end as created_at,
			case when o.by_fact then o.fact_seq else o.source_seq end as source_seq,
			case when o.by_fact then nullif(o.fact_event, ` + strconv.FormatInt(graphstore.NoEvent, 10) + `)
				when e.id is null then o.source_seq
				when e.type = 'references.published' then (e.payload ->> 'version_event_id')::bigint
				else e.id end as source_event
		from old o left join events e on not o.by_fact and e.id = o.source_seq
	),
	pair as (
		select coalesce(due.id, t.from_id) as id,
			case when t.from_id is null then array['missing'] when due.id is null then array['left over']
				else array_remove(array[
					case when due.created_at is distinct from t.created_at then 'created_at' end,
					case when due.created_version is distinct from t.created_version then 'created_version' end,
					case when due.source_seq is distinct from t.source_seq then 'source_seq' end,
					case when due.source_event is distinct from t.source_event then 'source_event' end], null) end as columns
		from due full join (select * from text_links where from_kind = $2 and from_id = any($1::uuid[])) t
			on t.from_id = due.id and t.block_id = due.block_id and t.kind = due.kind and t.to_kind = due.to_kind and t.to_id = due.to_id
	),
	differs as (
		select pair.id, string_agg(distinct name, ', ' order by name) as columns
		from pair cross join unnest(pair.columns) as name
		where not exists (select from open where open.id = pair.id)
		group by pair.id
	)
	select 'differs', id::text, columns from differs
	union all
	select 'waits', open.id::text, '' from open
	union all
	select 'count', name, count::text from (
		select 'links' as name, count(*) from old
		union all
		select 'block_gone', count(*) from block_link l where not exists (
			select from ` + s.blocks + ` b where b.` + s.item + ` = l.id and b.block_id = l.block_id and ` + s.blockStands + `)
		union all
		select 'fact_missing', count(*) from old where names_node and not by_fact
		union all
		select 'fact_taken_back', count(*) from old where not asserted
		union all
		select 'node_gone', count(*) from block_link b where b.node_kind is not null and not exists (
			select from graph_nodes n where n.kind = b.node_kind and n.id = b.node_address and n.state <> '` + graphstore.StateGone + `')
	) counted`
}
