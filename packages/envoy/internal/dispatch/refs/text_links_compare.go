package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const textLinksCompareTarget = 500 * time.Millisecond

type textLinksComparePlace struct {
	Kind string `json:"kind,omitempty"`
	ID   string `json:"id,omitempty"`
}

// Compare compares the next batch of texts after place: what text_links has of them with what the five
// old tables, the facts and the events say. One statement reads both, so a save that runs beside it
// makes no difference. It states again what a row of text_links holds and does not call
// text_links_follow, whose mistakes it has to find.
func (c *TextLinks) Compare(ctx context.Context, tx pgx.Tx, place json.RawMessage) (store.TableCopyCompared, error) {
	at := textLinksComparePlace{}
	if len(place) > 0 {
		if err := json.Unmarshal(place, &at); err != nil {
			return store.TableCopyCompared{}, fmt.Errorf("read the place of the comparison of text_links: %w", err)
		}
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
		compared.Done = at.Kind == ""
	}
	c.compareSize = store.NextTimedBatch(c.compareSize, textLinksMostTexts, clock.Real().Now().Sub(started), textLinksCompareTarget, at.ID == "")
	if compared.Done {
		var unknown int64
		if err := tx.QueryRow(ctx, `
			select count(*) from refs where from_kind not in ('artifact', 'ask', 'comment', 'message') or not from_id`+isTextID).Scan(&unknown); err != nil {
			return store.TableCopyCompared{}, fmt.Errorf("count the references of an unknown text: %w", err)
		}
		compared.Counts["unknown_text"] = unknown
	}
	compared.Next, err = json.Marshal(at)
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
		case "equal":
			compared.Equal = append(compared.Equal, item)
		case "waits":
			compared.Waits = true
		default:
			count, err := strconv.ParseInt(line.Value, 10, 64)
			if err != nil {
				return compared, fmt.Errorf("read the count %s of a comparison: %w", line.Name, err)
			}
			compared.Counts[line.Name] = count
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
	with text as (select id::uuid as id from unnest($1::text[]) as id),
	open as (
		select o.id::uuid as id, o.why from table_copy_open o where o.copy = $3 and o.kind = $2 and o.id = any($1::text[])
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
			fact.from_id is not null as by_fact, b.created_at, b.source_seq,
			fact.at as fact_at, fact.legacy_source_seq as fact_seq, fact.source_event as fact_event
		from block_link b
		left join fact on fact.from_kind = b.node_kind and fact.from_id = b.node_address and fact.kind = b.kind
			and fact.to_kind = b.to_kind and fact.to_id = b.to_id
		union all
		select m.id, '', 'mentions', m.to_kind, m.to_id, null, false, m.created_at, m.source_seq, null, null, null
		from (
			select r.from_id::uuid as id, r.to_kind, r.to_id, r.created_at, r.source_seq
			from refs r where r.from_kind = $2 and r.from_id = any($1::text[])
		) m
		left join (select distinct id, to_kind, to_id from block_link) b on b.id = m.id and b.to_kind = m.to_kind and b.to_id = m.to_id
		where b.id is null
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
		where not exists (select from open where open.id = pair.id and open.why <> '` + store.TableCopyDiffers + `')
		group by pair.id
	)
	select 'differs', id::text, columns from differs
	union all
	select case when open.why = '` + store.TableCopyDiffers + `' then 'equal' else 'waits' end, open.id::text, ''
		from open where not exists (select from differs where differs.id = open.id)
	union all
	select 'count', name, count::text from (
		select 'links' as name, count(*) from old
		union all
		select 'block_gone', count(*) from block_link l where not exists (
			select from ` + s.blocks + ` b where b.` + s.item + ` = l.id and b.block_id = l.block_id and ` + s.blockStands + `)
		union all
		select 'fact_missing', count(*) from block_link b where b.node_kind is not null and not exists (
			select from fact where fact.from_kind = b.node_kind and fact.from_id = b.node_address and fact.kind = b.kind
				and fact.to_kind = b.to_kind and fact.to_id = b.to_id)
		union all
		select 'fact_taken_back', count(*) from block_link b join fact on fact.from_kind = b.node_kind and fact.from_id = b.node_address
			and fact.kind = b.kind and fact.to_kind = b.to_kind and fact.to_id = b.to_id where not fact.asserted
		union all
		select 'node_gone', count(*) from block_link b where b.node_kind is not null and not exists (
			select from graph_nodes n where n.kind = b.node_kind and n.id = b.node_address and n.state <> '` + graphstore.StateGone + `')
	) counted`
}
