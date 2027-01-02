package refs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const mentionsCounted = 100

type summarySize struct{ shown, counted int }

type newestReach struct{ comments, documents, linksIn, nodes int }

var firstReach = newestReach{comments: 200, documents: 20, linksIn: 2000, nodes: 125}

const reachGrowth = 8

func (r newestReach) wider() newestReach {
	return newestReach{comments: reachGrowth * r.comments, documents: reachGrowth * r.documents, linksIn: reachGrowth * r.linksIn, nodes: reachGrowth * r.nodes}
}

type linkEnd struct {
	lookup [2]string
	newest time.Time
}

type linkEnds struct {
	deliberate          [][2]string
	out, in             []linkEnd
	former              [][2]string
	outUnread, inUnread time.Time
}

var linkEndsQuery = sync.OnceValue(func() string {
	ownItems := []string{`select 'comment', c.id from own_comments c`}
	sources := []string{`select 'artifact', d.id from newest_documents d`}
	everyOwn := func(test string) string {
		var lists []string
		for _, kind := range append([]string{"artifact"}, itemKindNames()...) {
			lists = append(lists, `select r.to_kind, r.to_id from text_links r
				where r.from_kind = '`+kind+`' and r.from_id = any(array(select o.id from own_texts o where o.kind = '`+kind+`')) and `+test)
		}
		return strings.Join(lists, `
				union all
				`)
	}
	ranges := []string{`select 'block', ` + nodeIDRange(`o.ref_key`) + ` from own_documents o`}
	targetKind := graphstore.FactKindSQL("r.to_kind", "r.to_id")
	arms := func(stated string) string {
		into := func(kind, ids string) string {
			return `select r.from_kind, r.from_id, r.created_at from text_links r
				where r.to_kind = '` + kind + `' and r.to_id collate "C" = any(array(` + ids + `)) and r.kind ` + stated + ` 'mentions'`
		}
		list := []string{into("issue", `select $1::text`), into("artifact", `select o.ref_key from own_documents o`)}
		for _, item := range itemKinds {
			list = append(list, into(string(item), `select o.id::text from own_items o where o.kind = '`+string(item)+`'`))
		}
		list = append(list, into(string(ItemMessage), `select c.id::text from own_comments c`))
		return strings.Join(append(list, `select p.from_kind, p.from_id, p.created_at from into_parts p where p.kind `+stated+` 'mentions'`), `
				union all
				`)
	}
	for _, item := range itemKinds {
		ranges = append(ranges, `select '`+graphstore.StoredLinkKind(item.BlockKind())+`', `+nodeIDRange(`'`+string(item)+`/' || o.id`)+` from own_items o where o.kind = '`+string(item)+`'`)
		if item != ItemComment {
			tables, _ := item.tables()
			ownItems = append(ownItems, `select '`+string(item)+`', x.id from `+tables.items+` x where x.issue_key = $1`)
			sources = append(sources, `select o.kind, o.id from own_items o where o.kind = '`+string(item)+`'`)
		}
	}
	ranges = append(ranges, `select '`+ItemMessage.BlockKind()+`', `+nodeIDRange(`'`+string(ItemMessage)+`/' || c.id`)+` from own_comments c`)
	return `
		with own_documents as materialized (
			select a.id, a.ref_key from artifacts a where a.issue_key = $1
		),
		own_comments as materialized (
			select c.id, c.created_at, c.edited_at from comments c where c.issue_key = $1
		),
		own_items (kind, id) as materialized (
			` + strings.Join(ownItems, `
			union all `) + `
		),
		own_texts (kind, id) as materialized (
			select 'artifact', o.id from own_documents o union all select o.kind, o.id from own_items o
		),
		ranges (kind, low, high) as materialized (
			` + strings.Join(ranges, `
			union all `) + `
		),
		into_parts as materialized (
			select r.* from ranges g
			cross join lateral (
				select r.from_kind, r.from_id, r.kind, r.created_at from text_links r
				where r.to_kind in ` + blockNodeKinds + ` and r.to_kind = g.kind
				  and r.to_id collate "C" >= g.low and r.to_id collate "C" < g.high
				offset 0
			) r
		),
		mentions_in as materialized (
			select r.from_kind, r.from_id, r.created_at from (
				` + arms("=") + `
			) r
			where r.from_id not in (select o.id from own_texts o)
			order by r.created_at desc limit $4
		),
		ends_in (kind, id, deliberate, newest) as (
			select r.from_kind, r.from_id, false, max(r.created_at) from mentions_in r
			group by r.from_kind, r.from_id
			union all
			select distinct r.from_kind, r.from_id, true, null::timestamptz from (
				` + arms("<>") + `
			) r
			where r.from_id not in (select o.id from own_texts o)
		),
		written_comments as materialized (
			select c.id, c.created_at as at from own_comments c order by c.created_at desc limit $2
		),
		edited_comments as materialized (
			select c.id, c.edited_at as at from own_comments c
			where c.edited_at is not null order by c.edited_at desc limit $2
		),
		newest_documents as materialized (
			select o.id, version.created_at as at from own_documents o
			cross join lateral (
				select v.created_at from artifact_versions v where v.artifact_id = o.id order by v.number desc limit 1
			) version
			order by version.created_at desc limit $3
		),
		sources (kind, id) as materialized (
			` + strings.Join(sources, `
			union all `) + `
			union all select 'comment', c.id from (select w.id from written_comments w union select e.id from edited_comments e) c
		),
		links_out (to_kind, to_id, deliberate, newest) as (
			select ` + targetKind + `, r.to_id, false, max(r.created_at)
			from sources s
			cross join lateral (
				select r.to_kind, r.to_id, r.created_at from text_links r
				where r.from_kind = s.kind and r.from_id = s.id and r.kind = 'mentions'
				offset 0
			) r
			group by r.to_kind, r.to_id
			union all
			select distinct ` + targetKind + `, r.to_id, true, null::timestamptz from (
				` + everyOwn(`r.kind <> 'mentions'`) + `
			) r
		),
		ends_out (kind, id, deliberate, newest) as (
			select ` + targetNode + `, r.deliberate, r.newest
			from links_out r
			` + documentBlockHeld + `
			` + itemBlockHeld + `
		)
		select 'out', e.kind, e.id, e.deliberate, max(e.newest) from ends_out e
		where e.id is not null and (e.kind, e.id) not in (
			select 'issue', $1::text
			union all select 'artifact', o.ref_key from own_documents o
			union all select o.kind, o.id::text from own_items o
		)
		group by e.kind, e.id, e.deliberate
		union all
		select 'in', e.kind, coalesce(source.ref_key, e.id::text), e.deliberate, e.newest from ends_in e
		left join lateral (select a.ref_key from artifacts a where e.kind = 'artifact' and a.id = e.id offset 0) source on true
		where e.kind <> 'artifact' or source.ref_key is not null
		union all
		select 'in unread', '', '', false, min(r.created_at) from mentions_in r having count(*) = $4
		union all
		select 'out unread', '', '', false, max(unread.at) from (
			select min(w.at) as at from written_comments w having count(*) = $2
			union all select min(e.at) from edited_comments e having count(*) = $2
			union all select min(d.at) from newest_documents d having count(*) = $3
		) unread
		having max(unread.at) is not null
		union all
		select 'former', r.to_kind, r.to_id, false, null from (
			select distinct r.to_kind, r.to_id from (
				` + everyOwn(`r.to_kind = 'block'`) + `
			) r
			offset 0
		) r
		where ` + targetKind + ` = 'block' and not exists (select from document_blocks d where d.node_id = r.to_id) and exists (
			select from graph_tuples moved where moved.from_kind = 'block' and moved.from_id = r.to_id
			  and moved.kind = '` + graphstore.TupleMovedTo + `' and moved.to_kind <> 'value'
		)`
})

func readLinkEnds(ctx context.Context, q store.Queryer, issueKey string, reach newestReach) (ends linkEnds, err error) {
	rows, err := q.Query(ctx, linkEndsQuery(), issueKey, reach.comments, reach.documents, reach.linksIn)
	if err != nil {
		return ends, err
	}
	var side string
	var end linkEnd
	var deliberate bool
	var newest *time.Time
	_, err = pgx.ForEachRow(rows, []any{&side, &end.lookup[0], &end.lookup[1], &deliberate, &newest}, func() error {
		if newest != nil {
			end.newest = *newest
		}
		switch {
		case side == "out unread":
			ends.outUnread = end.newest
		case side == "in unread":
			ends.inUnread = end.newest
		case side == "former":
			ends.former = append(ends.former, end.lookup)
		case deliberate:
			ends.deliberate = append(ends.deliberate, end.lookup)
		case side == "out":
			ends.out = append(ends.out, end)
		default:
			ends.in = append(ends.in, end)
		}
		return nil
	})
	for _, list := range [...][]linkEnd{ends.out, ends.in} {
		slices.SortFunc(list, func(left, right linkEnd) int { return right.newest.Compare(left.newest) })
	}
	return ends, err
}

type nodeSet map[[2]string]struct{}

func (set nodeSet) add(lookup [2]string) { set[lookup] = struct{}{} }

func (set nodeSet) holds(lookup [2]string) bool {
	_, found := set[lookup]
	return found
}

func (set nodeSet) columns() (kinds, ids []string) {
	for lookup := range set {
		kinds, ids = append(kinds, lookup[0]), append(ids, lookup[1])
	}
	return kinds, ids
}

func (set nodeSet) pick(ends []linkEnd, limit int, among nodeSet) (left time.Time) {
	for _, end := range ends {
		switch {
		case set.holds(end.lookup):
		case limit > 0 && (among == nil || among.holds(end.lookup)):
			set.add(end.lookup)
			limit--
		default:
			return end.newest
		}
	}
	return time.Time{}
}

func newestClosure(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, seen func(project string) bool, size summarySize) (out, in summaryList, err error) {
	for _, reach := range [...]newestReach{firstReach, firstReach.wider()} {
		out, in, done, wider, err := newestWithin(ctx, q, who, issueKey, seen, size, reach)
		if done || err != nil {
			return out, in, err
		}
		if !wider {
			break
		}
	}
	return splitClosure(ctx, q, who, issueKey, seen, timedClosureLinks)
}

func newestWithin(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, seen func(project string) bool, size summarySize, reach newestReach) (out, in summaryList, done, wider bool, err error) {
	ends, err := readLinkEnds(ctx, q, issueKey, reach)
	if err != nil {
		return out, in, false, false, fmt.Errorf("read which nodes the newest links of %s join: %w", issueKey, err)
	}
	if !ends.outUnread.IsZero() && len(ends.out) <= size.counted {
		return out, in, false, true, nil
	}
	picked := nodeSet{}
	for _, lookup := range ends.deliberate {
		picked.add(lookup)
	}
	var outRows []linkRow
	var askedOut nodeSet
	var outBound time.Time
	if outLeft := picked.pick(ends.out, reach.nodes, nil); outLeft.IsZero() && ends.outUnread.IsZero() {
		outRows, err = readLinkRows(ctx, q, timedLinksOutQuery(), closureArgs(issueKey, who))
	} else {
		askedOut = maps.Clone(picked)
		shown := ends.out[min(len(ends.out), (size.shown+reach.nodes)/2)-1].newest
		newer, _ := slices.BinarySearchFunc(ends.in, shown, func(end linkEnd, shown time.Time) int { return shown.Compare(end.newest) })
		inLeft := askedOut.pick(ends.in, max(2*reach.nodes, newer), nil)
		outBound = laterOf(laterOf(outLeft, ends.outUnread), laterOf(inLeft, ends.inUnread))
		for _, address := range ends.former {
			askedOut.add(address)
		}
		outRows, err = readAskedLinks(ctx, q, who, issueKey, askedOut, false)
	}
	if err != nil {
		return out, in, false, false, fmt.Errorf("read the newest links out of %s's own content: %w", issueKey, err)
	}

	for _, row := range outRows {
		picked.add([2]string{row.kind, row.id})
	}
	inBound := laterOf(picked.pick(ends.in, reach.nodes, askedOut), ends.inUnread)
	inRows, err := readAskedLinks(ctx, q, who, issueKey, picked, true)
	if err != nil {
		return out, in, false, false, fmt.Errorf("read the newest links into %s and its own content: %w", issueKey, err)
	}
	out, in, err = splitRows(ctx, q, who, seen, outRows, inRows)
	shows := func(list summaryList, bound time.Time) bool {
		if bound.IsZero() {
			return true
		}
		late := func(link summaryLink) bool { return !link.newest.After(bound) }
		return len(list.mentions) > size.counted && !slices.ContainsFunc(list.page(0, size.shown), late)
	}
	done, wider = true, true
	for _, side := range [...]struct {
		list  summaryList
		bound time.Time
	}{{out, outBound}, {in, inBound}} {
		if !shows(side.list, side.bound) {
			done = false
			wider = wider && reachGrowth*len(side.list.mentions) > size.counted
		}
	}
	return out, in, done, wider, err
}

func readAskedLinks(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, asked nodeSet, incoming bool) ([]linkRow, error) {
	argument, err := readerAccess(who)
	if err != nil {
		return nil, err
	}
	kinds, ids := asked.columns()
	args := append(closureArgs(issueKey, who), kinds, ids)
	switch {
	case !incoming:
		return readLinkRows(ctx, q, askedLinksOutQuery(), args)
	case argument == nil:
		return readLinkRows(ctx, q, askedLinksInQuery(), args)
	}
	return readLinkRows(ctx, q, heldAskedLinksInQuery(), append(args, argument))
}

func laterOf(left, right time.Time) time.Time {
	if right.After(left) {
		return right
	}
	return left
}
