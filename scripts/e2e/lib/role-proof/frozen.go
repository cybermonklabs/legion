//go:build ignore

package main

import (
	"fmt"
	"go/types"
	"maps"
	"math/bits"
	"slices"
)

const smallSet = 16

type part int

const (
	everything part = iota
	values
	sockets
	conns
	funcs
	typed
)

func (k part) holds(o *object) bool {
	switch k {
	case values:
		return o.kind != objType
	case sockets:
		return o.socketLike()
	case conns:
		return o.kind == objConn
	case funcs:
		return o.kind == objFunc || o.kind == objLit
	case typed:
		return o.kind == objType
	}
	return true
}

type frozen struct {
	set         *objectSet
	objects     []*object
	parts       [typed + 1]*frozen
	leastSocket string
}

func (f *frozen) covers(g *frozen) bool {
	return f == g || len(f.objects) >= len(g.objects) && f.set.covers(g.set)
}

func (f *frozen) into(n *node) *frozen {
	if n.socketOnly {
		f = f.parts[sockets]
	}
	if f != nil && !types.IsInterface(n.typ) {
		f = f.parts[values]
	}
	return f
}

func (s *objectSet) covers(t *objectSet) bool {
	for i, page := range t.pages {
		if page == nil {
			continue
		}
		if i >= len(s.pages) || s.pages[i] == nil {
			return false
		}
		for j, word := range page {
			if word&^s.pages[i][j] != 0 {
				return false
			}
		}
	}
	return true
}

func (s *objectSet) hash() uint64 {
	const prime = 1099511628211
	h := uint64(14695981039346656037)
	for i, page := range s.pages {
		if page == nil {
			continue
		}
		h = (h ^ uint64(i)) * prime
		for _, word := range page {
			h = (h ^ word) * prime
			h ^= h >> 32
		}
	}
	return h
}

type frozenSets map[uint64][]*frozen

func (sets frozenSets) of(set *objectSet, objects []*object) *frozen {
	h := set.hash()
	for _, f := range sets[h] {
		if len(f.objects) == len(objects) && f.set.covers(set) {
			return f
		}
	}
	f := &frozen{set: set, objects: slices.Clip(objects)}
	sets[h] = append(sets[h], f)
	f.parts[everything] = f
	for k := values; k <= typed; k++ {
		f.parts[k] = sets.part(f, k)
	}
	for _, o := range f.only(sockets) {
		if o.kind == objSocket {
			f.leastSocket = firstText(f.leastSocket, o.why)
		}
	}
	return f
}

func (sets frozenSets) part(f *frozen, k part) *frozen {
	var objects []*object
	for _, o := range f.objects {
		if k.holds(o) {
			objects = append(objects, o)
		}
	}
	switch len(objects) {
	case 0:
		return nil
	case len(f.objects):
		return f
	}
	set := &objectSet{}
	for _, o := range objects {
		set.add(o)
	}
	return sets.of(set, objects)
}

func (s *state) freeze() {
	sets := frozenSets{}
	for _, n := range slices.SortedFunc(maps.Keys(s.held), func(x, y *node) int { return x.id - y.id }) {
		s.shares[n] = append(s.shares[n], sets.of(s.pts[n], s.held[n]))
	}
	s.pts, s.held = nil, nil
}

func (s *state) share(n *node, f *frozen) {
	if f = f.into(n); f == nil {
		return
	}
	if len(f.objects) <= smallSet {
		for _, o := range f.objects {
			s.add(n, o)
		}
		return
	}
	for l := s; l != nil; l = l.parent {
		if slices.ContainsFunc(l.shares[n], func(g *frozen) bool { return g.covers(f) }) {
			return
		}
	}
	s.shares[n] = append(slices.DeleteFunc(s.shares[n], f.covers), f)
	s.work = append(s.work, pending{n: n, f: f})
}

func (s *state) eachHeld(n *node, visit func(w pending)) {
	for l := s; l != nil; l = l.parent {
		for _, f := range slices.Clone(l.shares[n]) {
			visit(pending{f: f})
		}
		for _, o := range slices.Clip(l.held[n]) {
			visit(pending{o: [1]*object{o}})
		}
	}
}

func (s *state) pour(from, to *node, k part) {
	s.eachHeld(from, func(w pending) { s.move(w, to, k) })
}

func (s *state) move(w pending, to *node, k part) {
	if w.f == nil {
		if k.holds(w.o[0]) {
			s.add(to, w.o[0])
		}
		return
	}
	if f := w.f.parts[k]; f != nil {
		s.share(to, f)
	}
}

func (w *pending) only(k part) []*object {
	switch {
	case w.f != nil:
		return w.f.only(k)
	case k.holds(w.o[0]):
		return w.o[:]
	}
	return nil
}

func (to escapeTo) part() part {
	if to.iface != nil {
		return typed
	}
	return funcs
}

func (f *frozen) only(k part) []*object {
	if f = f.parts[k]; f == nil {
		return nil
	}
	return f.objects
}

func (s *state) objects(n *node) []*object { return s.only(n, everything) }

func (s *state) only(n *node, k part) []*object {
	s.track.node(n)
	var out []*object
	var seen []*frozen
	for l := s; l != nil; l = l.parent {
		for _, f := range l.shares[n] {
			if f = f.parts[k]; f == nil {
				continue
			}
			if len(seen) == 0 {
				out = f.objects
			} else {
				out = appendUnseen(out, f.objects, seen)
			}
			seen = append(seen, f)
		}
	}
	for l := s; l != nil; l = l.parent {
		own := l.held[n]
		if len(out) == 0 && k == everything {
			out = slices.Clip(own)
			continue
		}
		for _, o := range own {
			if k.holds(o) && !inAny(seen, o) {
				out = append(out, o)
			}
		}
	}
	return out
}

func appendUnseen(out, objects []*object, seen []*frozen) []*object {
	for _, o := range objects {
		if !inAny(seen, o) {
			out = append(out, o)
		}
	}
	return out
}

func inAny(sets []*frozen, o *object) bool {
	return slices.ContainsFunc(sets, func(f *frozen) bool { return f.set.has(o) })
}

func unionSize(sets []*frozen, k part) int {
	var held []*objectSet
	pages := 0
	for _, f := range sets {
		if f = f.parts[k]; f != nil {
			held = append(held, f.set)
			pages = max(pages, len(f.set.pages))
		}
	}
	n := 0
	for i := range pages {
		var union [8]uint64
		for _, set := range held {
			if i < len(set.pages) && set.pages[i] != nil {
				for j, word := range set.pages[i] {
					union[j] |= word
				}
			}
		}
		for _, word := range union {
			n += bits.OnesCount64(word)
		}
	}
	return n
}

type socketTally struct {
	sets    []*frozen
	alone   map[*object]bool
	origins map[string]bool
}

func (s *state) tally(t *socketTally, w pending) {
	switch {
	case w.f == nil && w.o[0].kind == objSocket:
		t.alone[w.o[0]] = true
	case w.f != nil && !slices.Contains(t.sets, w.f):
		t.sets = append(t.sets, w.f)
	}
	for _, o := range w.only(conns) {
		if origin := s.socketOrigin(o); origin != "" {
			t.origins[origin] = true
		}
	}
}

func (t *socketTally) text() string {
	least, n := "", unionSize(t.sets, sockets)-unionSize(t.sets, conns)+len(t.origins)
	for _, f := range t.sets {
		least = firstText(least, f.leastSocket)
	}
	for o := range t.alone {
		least = firstText(least, o.why)
		if !inAny(t.sets, o) {
			n++
		}
	}
	for origin := range t.origins {
		least = firstText(least, origin)
	}
	if n > 1 {
		least += fmt.Sprintf(" (and %d more)", n-1)
	}
	return least
}
