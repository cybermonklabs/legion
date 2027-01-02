package main

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
)

const mixItemsStream = 0x6d69786974656d

// mixItemDraw draws a route's whole addresses from the file's items, each by its requests of the hour.
// sent is the item whose address goes out for each one: itself where the copy holds it, else its stand-in.
type mixItemDraw struct {
	items   []mixItem
	cum     []int64
	sent    []int
	extra   []string
	holes   []mixItemHole
	key     int
	oneCopy bool
	merges  map[string][]mixForwardMerge
}

type mixItemHole struct {
	name, resolver string
	replicated     bool
}

type mixItemSize struct {
	bytes int64
	at    int
}

func newMixItemDraw(items []mixItem, held func(mixItem) (extra string, held bool), r *rand.Rand) *mixItemDraw {
	d := &mixItemDraw{items: items, cum: make([]int64, len(items)), sent: make([]int, len(items)), extra: make([]string, len(items)), key: -1}
	var total, heldTotal int64
	var heldAt []int
	var heldCum []int64
	var sizes []mixItemSize
	for i, item := range items {
		total += item.requests
		d.cum[i], d.sent[i] = total, -1
		extra, ok := held(item)
		if !ok {
			continue
		}
		heldTotal += item.requests
		d.sent[i], d.extra[i] = i, extra
		heldAt, heldCum = append(heldAt, i), append(heldCum, heldTotal)
		if item.bytes != nil {
			sizes = append(sizes, mixItemSize{bytes: *item.bytes, at: i})
		}
	}
	if len(heldAt) == 0 {
		return nil
	}
	slices.SortStableFunc(sizes, func(a, b mixItemSize) int { return cmp.Compare(a.bytes, b.bytes) })
	for i, item := range items {
		switch {
		case d.sent[i] >= 0:
		case item.bytes == nil || len(sizes) == 0:
			d.sent[i] = heldAt[drawMixCount(heldCum, r)]
		default:
			d.sent[i] = nearestMixItem(sizes, *item.bytes)
		}
	}
	return d
}

func drawMixCount(cum []int64, r *rand.Rand) int {
	at, _ := slices.BinarySearch(cum, 1+r.Int64N(cum[len(cum)-1]))
	return at
}

func nearestMixItem(sizes []mixItemSize, bytes int64) int {
	first := func(bytes int64) int {
		at, _ := slices.BinarySearchFunc(sizes, bytes, func(size mixItemSize, bytes int64) int { return cmp.Compare(size.bytes, bytes) })
		return at
	}
	above := first(bytes)
	if above == 0 {
		return sizes[0].at
	}
	below := sizes[first(sizes[above-1].bytes)]
	if above == len(sizes) {
		return below.at
	}
	switch down, up := bytes-below.bytes, sizes[above].bytes-bytes; {
	case down < up:
		return below.at
	case up < down:
		return sizes[above].at
	}
	return min(below.at, sizes[above].at)
}

func (d *mixItemDraw) draw(r *rand.Rand) (at int, standIn bool) {
	drawn := drawMixCount(d.cum, r)
	return d.sent[drawn], d.sent[drawn] != drawn
}

func (d *mixItemDraw) drawKey(r *rand.Rand) (key string, standIn bool) {
	at, standIn := d.draw(r)
	return d.items[at].values[d.key], standIn
}

func (d *mixItemDraw) standIns() (items int, requests int64) {
	for i, at := range d.sent {
		if at != i {
			items++
			requests += d.items[i].requests
		}
	}
	return items, requests
}

func (s *mixSetup) newItemDraw(e *mixEntry, route *mixItemsRoute, held func(mixItem) (string, bool)) *mixItemDraw {
	d := newMixItemDraw(route.Items, held, rand.New(rand.NewPCG(s.opt.rngSeed, mixItemsStream)))
	if d == nil {
		return nil
	}
	for i, name := range route.Holes {
		hole := mixItemHole{name: name}
		var table mixIDTable
		hole.resolver, table = holeResolver(e.Route, name)
		how, _ := table.held()
		hole.replicated = hole.resolver == resolveUUID && how == mixIDReplicated
		d.oneCopy = d.oneCopy || (len(route.Holes) > 1 && hole.resolver == resolveUUID && !hole.replicated)
		if name == "key" {
			d.key = i
		}
		d.holes = append(d.holes, hole)
	}
	if e.correlation == correlateForwardMerge {
		d.merges = map[string][]mixForwardMerge{}
		for _, m := range s.pools.forwardMerges {
			d.merges[m.repo] = append(d.merges[m.repo], m)
		}
	}
	return d
}

func (s *mixSetup) itemEntries() []*mixEntry {
	if s.opt.items == nil {
		return nil
	}
	if !slices.ContainsFunc(s.entries, namesIssueInQuery) {
		return s.entries
	}
	return append(slices.Clip(s.entries), &mixEntry{Method: mixIssueItems.method, Route: mixIssueItems.route, Kind: kindRead,
		source: &mixRoute{Method: mixIssueItems.method, Route: mixIssueItems.route}})
}

func (s *mixSetup) planItems() {
	if s.opt.items == nil || !s.pools.dry && !s.pools.read {
		return
	}
	type of struct {
		route *mixItemsRoute
		mount string
		pool  *mixTargetPool
	}
	s.writtenIssues = s.issuesWithinSpans()
	made, rows := map[of]*mixItemDraw{}, map[[3]string]bool{}
	record := func(row routeItemDraw) {
		if name := [3]string{row.Method, row.Route, row.Kind}; !rows[name] {
			rows[name] = true
			s.itemDraws = append(s.itemDraws, row)
		}
	}
	plan := func(e *mixEntry, route *mixItemsRoute, pool *mixTargetPool, held func(mixItem) (string, bool)) *mixItemDraw {
		name := of{route, e.Method + " " + e.Route, pool}
		d, ok := made[name]
		if !ok {
			d = s.newItemDraw(e, route, held)
			made[name] = d
		}
		return d
	}
	entries := s.itemEntries()
	for i, e := range entries {
		route := s.itemRoute(e)
		if route == nil {
			continue
		}
		if gap := itemGap(e); gap != "" {
			record(route.itemDraw("", nil, gap))
			continue
		}
		if i == len(s.entries) {
			s.issueItems = plan(e, route, nil, s.itemHeld(e))
			continue
		}
		e.poolItems = map[*mixTargetPool]*mixItemDraw{}
		ofPool := func(kind string, pool *mixTargetPool) {
			d := plan(e, route, pool, s.itemHeldBy(e, pool))
			e.poolItems[pool] = d
			record(route.itemDraw(kind, d, mixNoItemHeld))
		}
		if e.correlation == correlateTarget {
			ofPool("", s.pools.targets[e.Method+" "+e.Route])
			continue
		}
		e.items = plan(e, route, nil, s.itemHeld(e))
		record(route.itemDraw("", e.items, mixNoItemHeld))
		for _, kind := range s.pools.weights.of(e.Method + " " + e.Route) {
			if kind.pool != nil && kind.notSent == "" {
				ofPool(kind.name, kind.pool)
			}
		}
	}
	for _, e := range s.entries {
		if len(entries) > len(s.entries) && !e.oneProject && namesIssueInQuery(e) {
			record(s.queryItemDraw(e))
		}
	}
}

func (s *mixSetup) itemHeldBy(e *mixEntry, pool *mixTargetPool) func(mixItem) (string, bool) {
	if pool == nil {
		return s.itemHeld(e)
	}
	key := slices.Index(routeHoles(e.Route), "key")
	return func(item mixItem) (string, bool) { return "", pool.named[item.values[key]] }
}

// poolItemKeys is the issues of the file's items for a write whose targets the issue's key names, which
// the pool reads before others.
func (s *mixSetup) poolItemKeys(e *mixEntry, spec mixTargetSpec) []string {
	route := s.itemRoute(e)
	if route == nil || e.Kind != kindWrite || spec.hole != "key" || itemGap(e) != "" {
		return nil
	}
	var keys []string
	for _, item := range route.Items {
		if key := item.values[slices.Index(route.Holes, "key")]; s.withinSpan(key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (d *mixDrawer) correlateItem(r *rand.Rand, e *mixEntry) (vals, srcs map[string]string, remapped int, issueKey string) {
	s, draw := d.s, e.items
	at, standIn := draw.draw(r)
	item := &draw.items[at]
	d.item = item
	if use := d.issueUse(e); use != nil {
		key := item.values[draw.key]
		if !use.free(key, key) {
			if vals, srcs, issueKey = d.otherIssue(r, e, use, key); vals != nil {
				return vals, srcs, 1, issueKey
			}
		}
		d.issueWrite = use.take(key, key, standIn)
	}
	replica := 0
	if !draw.oneCopy {
		replica = s.drawReplica(r)
	}
	if e.Kind == kindWrite {
		replica, _ = s.writtenReplica(e, item.values[draw.key], replica)
	}
	vals, srcs = make(map[string]string, len(draw.holes)), make(map[string]string, len(draw.holes))
	for i, hole := range draw.holes {
		value := item.values[i]
		srcs[hole.name] = value
		switch {
		case hole.resolver == resolveIssue:
			value = s.replicaIssue(value, replica)
			issueKey = value
		case hole.replicated:
			value = copyReplicaID(value, replica)
		}
		vals[hole.name] = value
	}
	switch extra := draw.extra[at]; e.correlation {
	case correlateNone:
		if after, limit, paged := strings.Cut(extra, mixEventPageApart); paged {
			vals[string(drawEventAfter)], vals[string(drawEventLimit)] = after, limit
		}
	case correlateHandoffs:
		ids := strings.Split(extra, ",")
		for i, id := range ids {
			ids[i] = copyReplicaID(id, replica)
		}
		vals[string(drawHandoffIDs)] = strings.Join(ids, ",")
	case correlateChange:
		to, _ := strconv.Atoi(extra)
		vals[string(drawFromVersion)], vals[string(drawToVersion)] = strconv.Itoa(to-1), extra
	case correlateForwardMerge:
		merges := draw.merges[vals["owner"]+"/"+vals["repo"]]
		if s.pools.dry {
			merges = []mixForwardMerge{mixDryForwardMerge}
		}
		m := merges[r.IntN(len(merges))]
		vals[string(drawBaseBranch)], vals[string(drawApprovedHead)], vals[string(drawNewHead)] = m.base, m.approved, m.head
	}
	if standIn {
		remapped = 1
	}
	return vals, srcs, remapped, issueKey
}
