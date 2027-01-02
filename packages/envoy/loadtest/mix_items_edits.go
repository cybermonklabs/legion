package main

import (
	"cmp"
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const mixLargeDocument = 200_000

type mixSizedDocument struct {
	id    string
	bytes int64
}

type mixDocumentsBySize []mixSizedDocument

func newMixDocumentsBySize(documents []mixSizedDocument) mixDocumentsBySize {
	slices.SortFunc(documents, func(a, b mixSizedDocument) int {
		return cmp.Or(cmp.Compare(a.bytes, b.bytes), cmp.Compare(a.id, b.id))
	})
	return documents
}

func (d mixDocumentsBySize) nearest(bytes int64, free func(id string) bool) (string, bool) {
	up, _ := slices.BinarySearchFunc(d, bytes, func(document mixSizedDocument, bytes int64) int { return cmp.Compare(document.bytes, bytes) })
	down := up - 1
	for down >= 0 || up < len(d) {
		at := up
		if up == len(d) || down >= 0 && bytes-d[down].bytes < d[up].bytes-bytes {
			at = down
			down--
		} else {
			up++
		}
		if free(d[at].id) {
			return d[at].id, true
		}
	}
	return "", false
}

// mixEditSpread gives the edits of the items file to the copy's documents. A document takes at most its
// item's edits of the hour times the copy's replicas. The edits above that go to other documents that
// take an edit, each the nearest in size and each with the same limit.
type mixEditSpread struct {
	items     []mixItem
	cum       []int64
	bytes     []int64
	own       map[string]bool
	documents mixDocumentsBySize
	replicas  int64
	width     int
}

func (s *mixSetup) editItems(e *mixEntry) *mixItemsRoute {
	if e.Method+" "+e.Route != mixDocumentEditRoute || s.opt.phaseCopies > 0 {
		return nil
	}
	return s.itemRoute(e)
}

func (s *mixSetup) spreadsEdits(e *mixEntry) bool {
	return s.editSpread != nil && s.editItems(e) != nil
}

func loadMixEditSizes(ctx context.Context, conn *pgx.Conn, p *mixPools, s *mixSetup) error {
	at := slices.IndexFunc(s.entries, func(e *mixEntry) bool { return s.editItems(e) != nil })
	pool := p.targets[mixDocumentEditRoute]
	if at < 0 || pool == nil {
		return nil
	}
	form, err := versionForm(ctx, conn)
	if err != nil {
		return err
	}
	ids := slices.Clone(pool.sources.list)
	for _, item := range s.editItems(s.entries[at]).Items {
		ids = append(ids, item.values[0])
	}
	done := s.listing("the sizes of the documents to edit")
	rows, err := conn.Query(ctx, `select l.id, v.bytes from unnest($1::text[]) l(id) cross join lateral (
			select coalesce(`+form.DocumentSizeOf("x")+`, 0)::bigint as bytes from public.artifact_versions x
			where x.artifact_id = `+store.CastableUUID("l.id")+` and `+form.IsDocument("x")+` order by x.number desc limit 1) v`, ids)
	if err != nil {
		return err
	}
	p.editSizes = map[string]int64{}
	var id string
	var bytes int64
	if _, err := pgx.ForEachRow(rows, []any{&id, &bytes}, func() error {
		p.editSizes[id] = bytes
		return nil
	}); err != nil {
		return err
	}
	done(len(p.editSizes))
	return nil
}

func (s *mixSetup) newEditSpread(route *mixItemsRoute) *mixEditSpread {
	pool := s.pools.targets[mixDocumentEditRoute]
	if pool == nil {
		return nil
	}
	spread := &mixEditSpread{items: route.Items, own: map[string]bool{}, replicas: int64(s.copy.Multiple)}
	var total, heldTotal int64
	var heldAt []int
	var heldCum []int64
	for i, item := range route.Items {
		total += item.requests
		size, held := s.pools.editSizes[item.values[0]]
		spread.cum, spread.bytes = append(spread.cum, total), append(spread.bytes, size)
		if held {
			heldTotal += item.requests
			heldAt, heldCum = append(heldAt, i), append(heldCum, heldTotal)
			spread.own[item.values[0]] = pool.named[item.values[0]]
		}
	}
	if len(heldAt) == 0 {
		return nil
	}
	r := rand.New(rand.NewPCG(s.opt.rngSeed, mixItemsStream))
	for i, item := range route.Items {
		if _, held := s.pools.editSizes[item.values[0]]; !held {
			spread.bytes[i] = spread.bytes[heldAt[drawMixCount(heldCum, r)]]
		}
	}
	var documents []mixSizedDocument
	for _, id := range pool.sources.list {
		if size, held := s.pools.editSizes[id]; held {
			documents = append(documents, mixSizedDocument{id: id, bytes: size})
		}
	}
	spread.documents = newMixDocumentsBySize(documents)
	var perSecond float64
	for _, e := range s.entries {
		if s.editItems(e) != nil {
			perSecond += e.total
		}
	}
	const rounding = 1e-6
	spread.width = max(1, int(math.Ceil(perSecond*3600/float64(total)/float64(spread.replicas)-rounding)))
	return spread
}

func (spread *mixEditSpread) itemDraw(route *mixItemsRoute) routeItemDraw {
	row := route.itemDraw("", nil, mixNoItemHeld)
	if spread == nil {
		return row
	}
	row.FellBack = ""
	for _, item := range spread.items {
		if !spread.own[item.values[0]] {
			row.StandInItems++
			row.StandInRequests += item.requests
		}
	}
	return row
}

type mixEditUse struct {
	spread    *mixEditSpread
	documents [][]string
	uses      map[string]int64
}

func newMixEditUse(spread *mixEditSpread) *mixEditUse {
	u := &mixEditUse{spread: spread, documents: make([][]string, len(spread.items)), uses: map[string]int64{}}
	for i, item := range spread.items {
		if id := item.values[0]; spread.own[id] {
			u.documents[i] = []string{id}
		}
	}
	return u
}

func (u *mixEditUse) draw(r *rand.Rand, editable func(id string) bool) (id string, standIn, overLimit bool) {
	spread := u.spread
	at := drawMixCount(spread.cum, r)
	item, documents := spread.items[at], slices.DeleteFunc(u.documents[at], func(id string) bool { return !editable(id) })
	limit := item.requests * spread.replicas
	takes := limit
	if len(documents) < spread.width {
		takes = 1
	}
	if len(documents) > 0 {
		id = slices.MinFunc(documents, func(a, b string) int { return cmp.Compare(u.uses[a], u.uses[b]) })
	}
	if id == "" || u.uses[id] >= takes {
		free := func(id string) bool { return !spread.own[id] && u.uses[id] == 0 && editable(id) }
		if next, ok := spread.documents.nearest(spread.bytes[at], free); ok {
			id, documents = next, append(documents, next)
		}
	}
	u.documents[at] = documents
	u.uses[id]++
	return id, !spread.own[item.values[0]], u.uses[id] > limit
}

func (d *mixDrawer) drawEdit(r *rand.Rand) (id string, standIn bool) {
	if d.editUse == nil {
		d.editUse = newMixEditUse(d.s.editSpread)
	}
	id, standIn, overLimit := d.editUse.draw(r, d.s.edits.editable)
	if overLimit {
		d.s.edits.overLimit.Add(1)
	}
	return id, standIn
}

type mixEditPlace struct {
	source string
	bytes  int64
	own    bool
}

func (s *mixSetup) newEditWalks(pgURL string) *mixEditWalks {
	ws := newMixEditWalks(pgURL)
	if s.editSpread == nil {
		return ws
	}
	ws.places, ws.movedTo = map[string]mixEditPlace{}, map[string]bool{}
	var documents []mixSizedDocument
	for _, t := range s.pools.targets[mixDocumentEditRoute].held {
		place := mixEditPlace{source: t.source, bytes: s.pools.editSizes[t.source], own: s.editSpread.own[t.source]}
		ws.places[t.id] = place
		documents = append(documents, mixSizedDocument{id: t.id, bytes: place.bytes})
	}
	ws.bySize = newMixDocumentsBySize(documents)
	return ws
}

func (ws *mixEditWalks) nearestOther(id string) (string, bool) {
	from := ws.places[id]
	free := func(other string) bool {
		source := ws.places[other].source
		return source != from.source && !ws.noEdit[source] && !ws.movedTo[other]
	}
	other, ok := ws.bySize.nearest(from.bytes, free)
	if !ok {
		clear(ws.movedTo)
		other, ok = ws.bySize.nearest(from.bytes, free)
	}
	if ok {
		ws.movedTo[other] = true
	}
	return other, ok
}

func (ws *mixEditWalks) place(e *mixEdit) {
	place, placed := ws.places[e.id]
	if !placed {
		return
	}
	ws.placed.Add(1)
	if place.own && e.id == e.drawn {
		ws.onOwn.Add(1)
	}
	if place.bytes > mixLargeDocument {
		ws.onLarge.Add(1)
	}
}

// mixEditItems is where the sent edits of the items file went: to the document that production's edit
// named, to another one, and to one of more than LargeBytes as the copy's tables gave its text before
// the run. OverLimit is the edits that a document took above its limit because no other was free.
type mixEditItems struct {
	Edits              int64   `json:"edits"`
	OwnDocumentShare   float64 `json:"own_document_share"`
	OtherDocumentShare float64 `json:"other_document_share"`
	LargeBytes         int64   `json:"large_bytes"`
	LargeDocumentShare float64 `json:"large_document_share"`
	OverLimit          int64   `json:"over_limit"`
}

func (ws *mixEditWalks) itemCounts() *mixEditItems {
	if ws.places == nil {
		return nil
	}
	edits, own, large := ws.placed.Load(), ws.onOwn.Load(), ws.onLarge.Load()
	share := func(n int64) float64 { return float64(n) / float64(max(1, edits)) }
	return &mixEditItems{Edits: edits, OwnDocumentShare: share(own), OtherDocumentShare: share(edits - own),
		LargeBytes: mixLargeDocument, LargeDocumentShare: share(large), OverLimit: ws.overLimit.Load()}
}

type mixEditOperations struct {
	One           int64 `json:"one"`
	TwoToFive     int64 `json:"two_to_five"`
	SixToNineteen int64 `json:"six_to_nineteen"`
	TwentyOrMore  int64 `json:"twenty_or_more"`
}

type mixEditOperationCounts struct{ one, twoToFive, sixToNineteen, twentyOrMore atomic.Int64 }

func (c *mixEditOperationCounts) add(operations int) {
	switch {
	case operations >= 20:
		c.twentyOrMore.Add(1)
	case operations >= 6:
		c.sixToNineteen.Add(1)
	case operations >= 2:
		c.twoToFive.Add(1)
	default:
		c.one.Add(1)
	}
}

func (c *mixEditOperationCounts) counts() mixEditOperations {
	return mixEditOperations{One: c.one.Load(), TwoToFive: c.twoToFive.Load(), SixToNineteen: c.sixToNineteen.Load(), TwentyOrMore: c.twentyOrMore.Load()}
}
