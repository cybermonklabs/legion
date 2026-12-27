//go:build ignore

package main

import (
	"go/types"
	"maps"
	"slices"
)

const smallSet = 16

type frozen struct {
	set     *objectSet
	objects []*object
	funcs   []*object
	typed   []*object
	values  *frozen
	sockets *frozen
}

func (f *frozen) covers(g *frozen) bool {
	return f == g || len(f.objects) >= len(g.objects) && f.set.covers(g.set)
}

func (f *frozen) into(n *node) *frozen {
	if n.socketOnly {
		f = f.sockets
	}
	if f != nil && !types.IsInterface(n.typ) {
		f = f.values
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
	for _, o := range objects {
		switch o.kind {
		case objFunc, objLit:
			f.funcs = append(f.funcs, o)
		case objType:
			f.typed = append(f.typed, o)
		}
	}
	f.values = sets.part(f, func(o *object) bool { return o.kind != objType })
	f.sockets = sets.part(f, (*object).socketLike)
	return f
}

func (sets frozenSets) part(f *frozen, in func(o *object) bool) *frozen {
	var objects []*object
	for _, o := range f.objects {
		if in(o) {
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

func (s *state) spread(n *node, f *frozen) {
	if !slices.Contains(s.shares[n], f) {
		return
	}
	for l := s; l != nil; l = l.parent {
		for _, to := range l.copies[n] {
			s.share(to, f)
		}
		if f.sockets != nil {
			for _, to := range l.sockFlows[n] {
				s.share(to, f.sockets)
			}
		}
		for _, site := range l.sites[n] {
			for _, o := range f.objects {
				s.dispatch(site, o)
			}
		}
		for _, to := range l.escs[n] {
			s.escapeAll(f, to)
		}
		for _, q := range l.quiets[n] {
			for _, o := range f.objects {
				s.quietObject(o, q)
			}
		}
		for _, site := range l.recvSites[n] {
			for _, o := range f.typed {
				s.ifaceDispatch(site, o.typ)
			}
		}
	}
}

func (s *state) escapeAll(f *frozen, to escapeTo) {
	escaping := f.funcs
	if to.iface != nil {
		escaping = f.typed
	}
	for _, o := range escaping {
		s.escape(o, to)
	}
}

func (s *state) each(n *node, shared func(f *frozen), own func(o *object)) {
	for l := s; l != nil; l = l.parent {
		for _, f := range slices.Clone(l.shares[n]) {
			shared(f)
		}
		for _, o := range slices.Clip(l.held[n]) {
			own(o)
		}
	}
}

func (s *state) objects(n *node) []*object {
	s.track.node(n)
	var out []*object
	var seen []*frozen
	for l := s; l != nil; l = l.parent {
		for _, f := range l.shares[n] {
			if len(seen) == 0 {
				out = f.objects
			} else {
				out = appendUnseen(out, f.objects, seen)
			}
			seen = append(seen, f)
		}
	}
	for l := s; l != nil; l = l.parent {
		switch own := l.held[n]; {
		case len(own) == 0:
		case len(out) == 0:
			out = slices.Clip(own)
		default:
			out = appendUnseen(out, own, seen)
		}
	}
	return out
}

func appendUnseen(out, objects []*object, seen []*frozen) []*object {
	for _, o := range objects {
		if !slices.ContainsFunc(seen, func(f *frozen) bool { return f.set.has(o) }) {
			out = append(out, o)
		}
	}
	return out
}
