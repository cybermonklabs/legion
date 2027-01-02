package refs

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const isNamedTextLink = `r.from_kind = any(array[p.from_kind]) and r.from_id = any(array[p.from_id]) and r.block_id = p.block_id
		  and (r.kind, r.to_kind, r.to_id) >= (p.kind, p.to_kind, p.to_id)
		  and (r.kind, r.to_kind, r.to_id) <= (p.kind, p.to_kind, p.to_id)
		  and (r.to_id || '') = p.to_id`

const isWholeTextLink = `r.from_kind = any(array[p.from_kind]) and r.from_id = any(array[p.from_id]) and r.block_id = ''
		  and (r.kind, r.to_kind, r.to_id) >= ('mentions', p.to_kind, p.to_id)
		  and (r.kind, r.to_kind, r.to_id) <= ('mentions', p.to_kind, p.to_id)
		  and (r.to_id || '') = p.to_id`

func namedTextLinks(arrays, columns string) string {
	return `with p as materialized (
			select $1::text as from_kind, $2::uuid as from_id, named.*
			from unnest($3::text[], $4::text[], $5::text[], $6::text[]` + arrays + `) as named (block_id, kind, to_kind, to_id` + columns + `)
		)`
}

func placesOf(names, isNamed string) string {
	return `any(array(select found.place from ` + names + ` p cross join lateral (
				select r.ctid as place from text_links r where ` + isNamed + ` offset 0) found))`
}

func queueDroppedTextLinks(b *store.WriteBatch, kind, id string, dropped []blockPair) {
	if len(dropped) == 0 {
		return
	}
	blockIDs, kinds, toKinds, toIDs := pairColumns(dropped)
	b.Queue(fmt.Sprintf("delete the links that the blocks of %s %s dropped", kind, id), `
		`+namedTextLinks("", "")+`
		delete from text_links r where r.ctid = `+placesOf("p", isNamedTextLink)+`
	`, kind, id, blockIDs, kinds, toKinds, toIDs)
}

func queueTextLinks(b *store.WriteBatch, kind, id string, version *int, links []indexedLink, inherits bool) {
	if len(links) == 0 {
		return
	}
	pairs := make([]blockPair, len(links))
	createdAts := make([]time.Time, len(links))
	sourceSeqs, sourceEvents := make([]*int64, len(links)), make([]*int64, len(links))
	for position, link := range links {
		pairs[position], createdAts[position] = link.blockPair, link.createdAt
		sourceSeqs[position], sourceEvents[position] = link.sourceSeq, link.sourceEvent
	}
	blockIDs, kinds, toKinds, toIDs := pairColumns(pairs)
	b.Queue(fmt.Sprintf("record the links of the blocks of %s %s", kind, id), `
		`+namedTextLinks(", $7::timestamptz[], $8::bigint[], $9::bigint[]", ", created_at, source_seq, source_event")+`,
		whole as (
			delete from text_links r
			where r.ctid = `+placesOf("(select distinct from_kind, from_id, to_kind, to_id from p)", isWholeTextLink)+`
			returning r.to_kind, r.to_id, r.created_at, r.source_seq, r.source_event
		),
		dated as (
			select b.*, max(b.created_at) filter (where b.taken) over target as taken_at, max(b.source_seq) filter (where b.taken) over target as taken_seq,
			       max(b.source_event) filter (where b.taken) over target as taken_event
			from (
				select false as taken, p.* from p
				union all
				select true, $1, $2, '', 'mentions', w.to_kind, w.to_id, w.created_at, w.source_seq, w.source_event from whole w where $11::boolean
			) b
			window target as (partition by b.to_kind, b.to_id)
		)
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_version, created_at, source_seq, source_event)
		select p.from_kind, p.from_id, p.block_id, p.kind, p.to_kind, p.to_id, $10,
		       coalesce(p.taken_at, p.created_at), coalesce(p.taken_seq, p.source_seq), coalesce(p.taken_event, p.source_event)
		from dated p
		where not p.taken and not exists (select from text_links r where `+isNamedTextLink+`)
		on conflict (from_kind, from_id, block_id, kind, to_kind, to_id) do nothing
	`, kind, id, blockIDs, kinds, toKinds, toIDs, createdAts, sourceSeqs, sourceEvents, version, inherits)
}

const isHeldByTheText = `h.to_kind = %[1]s.to_kind and h.to_id = (%[1]s.to_id collate "C")
				and (h.from_kind, h.from_id) >= ($1, $2::uuid) and (h.from_kind, h.from_id) <= ($1, $2::uuid)
				order by h.from_kind, h.from_id offset 0`

var settleWholeTextLinksStatement = `
		with p as materialized (
			select named.* from unnest($3::text[], $4::text[]) as named (to_kind, to_id)
		),
		gone as (
			delete from text_links r
			where r.from_kind = $1 and r.from_id = $2::uuid and r.block_id = '' and r.kind = 'mentions'
			  and ` + graphstore.FactKindSQL("r.to_kind", "r.to_id") + ` = any($6)
			  and ((r.to_kind, r.to_id) not in (select to_kind, to_id from p)
			       or exists (select from text_links h where h.block_id <> '' and ` + fmt.Sprintf(isHeldByTheText, "r") + `))
		)
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
		select $1, $2::uuid, '', 'mentions', p.to_kind, p.to_id, coalesce($5::timestamptz, now())
		from p where not exists (select from text_links h where ` + fmt.Sprintf(isHeldByTheText, "p") + `)
		on conflict (from_kind, from_id, block_id, kind, to_kind, to_id) do nothing
	`

const takesTheEvent = `source_seq = e.id, source_event = nullif(case when e.type = 'references.published'
			then coalesce((e.payload ->> 'version_event_id')::bigint, 0) else e.id end, 0)`

func stampTextLinksStatement(event string) string {
	return `
		update text_links l set ` + takesTheEvent + `
		from events e
		where e.id = ` + event + ` and l.from_kind = $1 and l.from_id = $2::uuid and l.source_seq is null`
}

func queueNamedTextLinksStamp(b *store.WriteBatch, kind, id string, pairs []blockPair) {
	if len(pairs) == 0 {
		return
	}
	blockIDs, kinds, toKinds, toIDs := pairColumns(pairs)
	b.Queue(fmt.Sprintf("give the links that a batch added to %s %s its event", kind, id), `
		`+namedTextLinks("", "")+`
		update text_links r set `+takesTheEvent+`
		from events e
		where e.id = `+store.LatestEventID+` and r.ctid = `+placesOf("p", isNamedTextLink)+` and r.source_seq is null
	`, kind, id, blockIDs, kinds, toKinds, toIDs)
}

const isLinkOfTheQuestion = `(h.block_id = '' or exists (
				select from text_editions e cross join unnest(e.part_ids, e.part_types) as part (id, type)
				where e.ask_id = $2::uuid and e.words_in = 'item' and part.id = h.block_id and part.type = '` + AskQuestionPart + `'))`

var heldTargetKind = graphstore.FactKindSQL("h.to_kind", "h.to_id")

var heldTargetsStatement = `
		select distinct ` + heldTargetKind + ` as to_kind, h.to_id from text_links_held($1, $2::uuid) h
		where ` + heldTargetKind + ` = any($3) and ($1 <> 'ask' or ` + isLinkOfTheQuestion + `)
		order by to_kind, h.to_id
	`
