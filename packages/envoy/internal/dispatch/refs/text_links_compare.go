package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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
	textLinksMostCompared  = 5_000

	compareWhole = "whole texts"
)

type textLinksCompareWalk struct {
	name, kind        string
	first             []string
	statement, ofText string
}

type textLinksComparePlace struct {
	Walk  string   `json:"walk"`
	After []string `json:"after,omitempty"`
}

// Compare compares the next rows after place: what text_links has with what the four old tables, the facts and the
// events say. It states again what a row of text_links holds and does not call text_links_follow, whose mistakes it
// has to find.
//
// A document can hold over 200,000 links, so it goes over rows and not over texts. Each of its walks takes the rows
// of one table in the order of its key, and looks up what belongs to each of them through a whole key. So a batch
// takes the same time in a text of any size. The first walks go over the old links of the blocks, the next one over
// refs, where it also counts the rows that start at no text, and the last ones over text_links for rows that nothing
// explains. A row of refs whose target a block of the text names needs no row of its own, and text_links says whether
// one does: the other walks find a row that is wrong there.
//
// One statement reads both sides of a row, so a save that runs beside it makes no difference. A batch that ran into
// the time limit of a statement comes again with half the rows.
//
// The release before walks over texts and keeps the kind and the id of the last one in the place. While both run, each
// finds no place that it knows in what the other one wrote, and begins the comparison anew.
func (c *TextLinks) Compare(ctx context.Context, tx pgx.Tx, place json.RawMessage) (store.TableCopyCompared, error) {
	var at textLinksComparePlace
	if len(place) > 0 {
		if err := json.Unmarshal(place, &at); err != nil {
			return store.TableCopyCompared{}, fmt.Errorf("read the place of the comparison of text_links: %w", err)
		}
	}
	index := max(slices.IndexFunc(textLinksCompareWalks, func(walk textLinksCompareWalk) bool { return walk.name == at.Walk }), 0)
	c.compareSize = max(c.compareSize, 1)
	started := clock.Real().Now()
	walk := textLinksCompareWalks[index]
	after := at.After
	if len(after) == 0 {
		after = walk.first
	}
	compared, last, err := walk.compare(ctx, tx, walk.statement, after, c.compareSize)
	if store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) && ctx.Err() == nil {
		c.compareSize /= 2
	}
	if err != nil {
		return store.TableCopyCompared{}, err
	}
	c.compareSize = store.NextTimedBatch(c.compareSize, textLinksMostCompared, clock.Real().Now().Sub(started), textLinksCompareTarget, last == nil)
	if last == nil {
		if index+1 == len(textLinksCompareWalks) {
			compared.Done = true
			return compared, nil
		}
		walk = textLinksCompareWalks[index+1]
	}
	compared.Next, err = json.Marshal(textLinksComparePlace{Walk: walk.name, After: last})
	return compared, err
}

// Equal says whether both places hold the same links of one text, under the lock that a save of it
// takes. Where it cannot hold the text now, it says no.
func (c *TextLinks) Equal(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (bool, error) {
	_, held, err := c.holdText(ctx, tx, item)
	if err != nil || !held {
		return false, err
	}
	differs, err := differencesOf(ctx, tx, item)
	return len(differs) == 0 && err == nil, err
}

func differencesOf(ctx context.Context, tx pgx.Tx, item store.OpenTableCopyItem) (differs []store.OpenTableCopyItem, err error) {
	for _, walk := range textLinksCompareWalks {
		if walk.kind != "" && walk.kind != item.Kind {
			continue
		}
		after := []string{item.ID, "", "", "", ""}
		if walk.name == compareWhole {
			after = []string{item.Kind, item.ID, "", ""}
		}
		for after != nil {
			var compared store.TableCopyCompared
			if compared, after, err = walk.compare(ctx, tx, walk.ofText, after, textLinksMostCompared, item.ID); err != nil {
				return nil, err
			}
			if compared.Waits {
				return []store.OpenTableCopyItem{item}, nil
			}
			differs = append(differs, compared.Differs...)
		}
	}
	return differs, nil
}

func (w textLinksCompareWalk) compare(ctx context.Context, tx pgx.Tx, statement string, after []string, limit int, text ...any) (compared store.TableCopyCompared, last []string, err error) {
	compared.Counts = map[string]int64{}
	if _, err := tx.Exec(ctx, `select set_config(name, 'off', true) from unnest(array['enable_seqscan', 'enable_sort', 'enable_incremental_sort', 'enable_hashjoin', 'enable_mergejoin']) as name`); err != nil {
		return compared, nil, fmt.Errorf("keep the comparison of text_links to its indexes: %w", err)
	}
	fail := func(err error) (store.TableCopyCompared, []string, error) {
		return compared, nil, fmt.Errorf("compare %d rows of the walk %q over the links: %w", limit, w.name, err)
	}
	rows, err := tx.Query(ctx, statement, append([]any{TextLinksCopy, limit, after}, text...)...)
	if err != nil {
		return fail(err)
	}
	type line struct{ What, Kind, Name, Value string }
	lines, err := pgx.CollectRows(rows, pgx.RowToStructByPos[line])
	if err != nil {
		return fail(err)
	}
	for _, line := range lines {
		switch line.What {
		case "differs":
			compared.Differs = append(compared.Differs, store.OpenTableCopyItem{Kind: line.Kind, ID: line.Name, Why: store.TableCopyDiffers, Detail: line.Value})
		case "waits":
			compared.Waits = true
		case "count":
			if compared.Counts[line.Name], err = strconv.ParseInt(line.Value, 10, 64); err != nil {
				return fail(err)
			}
		case "last":
			if err := json.Unmarshal([]byte(line.Value), &last); err != nil {
				return fail(err)
			}
		default:
			return fail(fmt.Errorf("it answered a line %q", line.What))
		}
	}
	return compared, last, nil
}

var textLinksCompareWalks = func() (walks []textLinksCompareWalk) {
	first := []string{uuidAfter(""), "", "", "", ""}
	for _, source := range textLinkSources {
		walks = append(walks, textLinksCompareWalk{"blocks of " + source.kind, source.kind, first, source.compareBlocks(""), source.compareBlocks(" and l." + source.item + " = $4::uuid")})
	}
	walks = append(walks, textLinksCompareWalk{compareWhole, "", []string{"", "", "", ""}, compareWholeTexts(""), compareWholeTexts(" and r.from_kind = ($3::text[])[1] and r.from_id = $4")})
	for _, source := range textLinkSources {
		walks = append(walks, textLinksCompareWalk{"left of " + source.kind, source.kind, first, source.compareLeft(""), source.compareLeft(" and t.from_id = $4::uuid")})
	}
	return walks
}()

const (
	textStandsOpen = `exists (
			select from table_copy_open o
			where o.copy = $1 and o.kind = p.from_kind and o.id = p.from_id::text and o.why <> '` + store.TableCopyDiffers + `' offset 0)`

	causeOfPosition = `case when e.id is null then p.source_seq
				when e.type = 'references.published' then nullif((e.payload ->> 'version_event_id')::bigint, 0)
				else e.id end`

	wrongColumns = `case when held.created_at is null then array['missing'] else array_remove(array[
			case when p.created_at is distinct from held.created_at then 'created_at' end,
			case when p.created_version is distinct from held.created_version then 'created_version' end,
			case when p.source_seq is distinct from held.source_seq then 'source_seq' end,
			case when p.source_event is distinct from held.source_event then 'source_event' end], null) end`

	heldLink = `left join lateral (
			select r.created_at, r.created_version, r.source_seq, r.source_event from text_links r where ` + isNamedTextLink + ` limit 1
		) held on true`

	// isLinkToTheTarget finds the rows b of text_links that lead from the text of p to its target through the index
	// text_links_to. The planner takes a comparison of rows for one of their first column alone, so the target is
	// named by equality, and every other index looks worse.
	isLinkToTheTarget = `b.to_kind = p.to_kind and b.to_id collate "C" = p.to_id
				and (b.from_kind, b.from_id) >= (p.from_kind, p.from_id) and (b.from_kind, b.from_id) <= (p.from_kind, p.from_id)`
)

func comparedLines(last, counts string) string {
	return `
	select 'differs', w.from_kind, w.from_id::text, string_agg(distinct name, ', ' order by name)
	from wrong w cross join unnest(w.columns) as name where not w.waits group by w.from_kind, w.from_id
	union all
	select 'waits', w.from_kind, w.from_id::text, '' from wrong w where w.waits group by w.from_kind, w.from_id
	union all
	select 'last', '', '', to_json(array[` + last + `])::text from part p where p.place = $2
	union all
	select 'count', '', name, count::text from (` + counts + `) counted`
}

func (s textLinkSource) compareBlocks(ofText string) string {
	version, node, address := `null::integer`, `null::text`, `null::text`
	if s.kind == graphstore.KindArtifact {
		version, node, address = `l.created_version`, `l.node_kind`, `l.node_address`
	}
	key := `l.` + s.item + `, l.block_id, l.to_kind, l.to_id, l.kind`
	return `
	with part as materialized (
		select '` + s.kind + `' as from_kind, l.` + s.item + ` as from_id, l.block_id, l.kind, ` + graphstore.StoredLinkKindSQL(`l.to_kind`) + ` as to_kind, l.to_kind as old_kind, l.to_id, l.created_at, l.source_seq,
			` + version + ` as created_version, ` + node + ` as node_kind, ` + address + ` as node_address, row_number() over (order by ` + key + `) as place
		from ` + s.links + ` l
		where (` + key + `) > (($3::text[])[1]::uuid, ($3::text[])[2], ($3::text[])[3], ($3::text[])[4], ($3::text[])[5])` + ofText + `
		order by ` + key + ` limit $2
	),
	due as materialized (
		select p.from_kind, p.from_id, p.block_id, p.kind, p.to_kind, p.old_kind, p.to_id, p.created_version, p.node_kind is not null as names_node,
			fact.seq is not null as by_fact, fact.asserted,
			case when fact.seq is null then p.created_at else fact.at end as created_at,
			case when fact.seq is null then p.source_seq else fact.legacy_source_seq end as source_seq,
			case when fact.seq is null then ` + causeOfPosition + ` else nullif(fact.source_event, ` + strconv.FormatInt(graphstore.NoEvent, 10) + `) end as source_event,
			exists (select from ` + s.blocks + ` b where b.` + s.item + ` = p.from_id and b.block_id = p.block_id and ` + s.blockStands + `) as block_stands,
			p.node_kind is null or exists (
				select from graph_nodes n where n.kind = p.node_kind and n.id = p.node_address and n.state <> '` + graphstore.StateGone + `') as node_stands
		from part p
		left join lateral (
			` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`, `t.seq, t.at, t.source_event, t.legacy_source_seq, t.asserted`,
		`t.from_kind = p.node_kind and t.from_id = p.node_address and t.kind = p.kind and t.to_kind = p.old_kind and t.to_id = p.to_id
				and t.to_kind <> '`+graphstore.KindValue+`' and t.kind <> '`+graphstore.TupleDeliveredTo+`'`) + `
			limit 1
		) fact on fact.asserted or p.source_seq is not null
		left join events e on fact.seq is null and e.id = p.source_seq
		where p.kind <> '` + graphstore.TupleDecidedBy + `'
	),
	wrong as materialized (
		select p.from_kind, p.from_id, ` + textStandsOpen + ` as waits, ` + wrongColumns + ` as columns from due p ` + heldLink + `
	)` + comparedLines(`p.from_id::text, p.block_id, p.old_kind, p.to_id, p.kind`, `
		select 'links' as name, count(*) from due
		union all
		select 'block_gone', count(*) from due where not block_stands
		union all
		select 'fact_missing', count(*) from due where names_node and not by_fact
		union all
		select 'fact_taken_back', count(*) from due where not asserted
		union all
		select 'node_gone', count(*) from due where not node_stands`)
}

func compareWholeTexts(ofText string) string {
	return `
	with part as materialized (
		select r.from_kind, r.from_id, ` + graphstore.StoredLinkKindSQL(`r.to_kind`) + ` as to_kind, r.to_kind as old_kind, r.to_id, r.created_at, r.source_seq,
			r.from_kind in ('artifact', 'ask', 'comment') and r.from_id` + isTextID + ` as known,
			row_number() over (order by r.from_kind, r.from_id, r.to_kind, r.to_id) as place
		from refs r
		where (r.from_kind, r.from_id, r.to_kind, r.to_id) > (($3::text[])[1], ($3::text[])[2], ($3::text[])[3], ($3::text[])[4])` + ofText + `
		order by r.from_kind, r.from_id, r.to_kind, r.to_id limit $2
	),
	due as materialized (
		select p.from_kind, p.from_id, '' as block_id, '` + graphstore.LinkMentions.String() + `' as kind, p.to_kind, p.to_id, null::integer as created_version,
			p.created_at, p.source_seq, ` + causeOfPosition + ` as source_event
		from (select r.from_kind, case when r.known then r.from_id::uuid end as from_id, r.to_kind, r.to_id, r.created_at, r.source_seq from part r where r.known) p
		left join events e on e.id = p.source_seq
		where not exists (
			select from text_links b where ` + isLinkToTheTarget + ` and b.block_id <> '' offset 0)
	),
	wrong as materialized (
		select p.from_kind, p.from_id, ` + textStandsOpen + ` as waits, ` + wrongColumns + ` as columns from due p ` + heldLink + `
	)` + comparedLines(`p.from_kind, p.from_id, p.old_kind, p.to_id`, `
		select 'links' as name, count(*) from due
		union all
		select 'unknown_text', count(*) from part where not known and from_kind <> 'message'`)
}

func (s textLinkSource) compareLeft(ofText string) string {
	return `
	with part as materialized (
		select t.from_kind, t.from_id, t.block_id, t.kind, t.to_kind, ` + graphstore.FactKindSQL(`t.to_kind`, `t.to_id`) + ` as old_kind, t.to_id,
			row_number() over (order by t.from_id, t.block_id, t.kind, t.to_kind, t.to_id) as place
		from text_links t
		where t.from_kind = '` + s.kind + `'
			and (t.from_id, t.block_id, t.kind, t.to_kind, t.to_id) > (($3::text[])[1]::uuid, ($3::text[])[2], ($3::text[])[3], ($3::text[])[4], ($3::text[])[5])` + ofText + `
		order by t.from_id, t.block_id, t.kind, t.to_kind, t.to_id limit $2
	),
	wrong as materialized (
		select p.from_kind, p.from_id, ` + textStandsOpen + ` as waits, case
			when p.to_kind <> ` + graphstore.StoredLinkKindSQL(`p.to_kind`) + ` then array['old name']
			when p.block_id = '' and exists (
				select from refs r where (r.from_kind, r.from_id, r.to_kind, r.to_id) >= (p.from_kind, p.from_id::text, p.old_kind, p.to_id)
					and (r.from_kind, r.from_id, r.to_kind, r.to_id) <= (p.from_kind, p.from_id::text, p.old_kind, p.to_id) offset 0)
				and not exists (
				select from text_links b where ` + isLinkToTheTarget + ` and b.block_id <> '' offset 0)
				or p.block_id <> '' and p.kind <> '` + graphstore.TupleDecidedBy + `' and exists (
				select from ` + s.links + ` l where (l.` + s.item + `, l.block_id, l.to_kind, l.to_id, l.kind) >= (p.from_id, p.block_id, p.old_kind, p.to_id, p.kind)
					and (l.` + s.item + `, l.block_id, l.to_kind, l.to_id, l.kind) <= (p.from_id, p.block_id, p.old_kind, p.to_id, p.kind)
				order by l.` + s.item + `, l.block_id, l.to_kind, l.to_id, l.kind limit 1 offset 0)
			then '{}'::text[] else array['left over'] end as columns
		from part p
	)` + comparedLines(`p.from_id::text, p.block_id, p.kind, p.to_kind, p.to_id`, `
		select 'texts' as name, count(distinct p.from_id) filter (where p.from_id::text <> ($3::text[])[1]) from part p`)
}
