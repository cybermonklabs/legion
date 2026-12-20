//go:build ignore

package main

import (
	"fmt"
	"go/token"
	"go/types"
	"os"
	"strings"
	"sync"
)

func explainPos(fn *funcNode) token.Pos {
	switch {
	case fn.decl != nil:
		return fn.decl.Pos()
	case fn.lit != nil:
		return fn.lit.Pos()
	case fn.spec != nil:
		return fn.spec.Pos()
	}
	return token.NoPos
}

var explainMu sync.Mutex

var explainSide string

func explainWanted(test *funcNode) bool {
	want := os.Getenv("ROLE_PROOF_EXPLAIN")
	return want != "" && test != nil && test.decl != nil && strings.Contains(","+want+",", ","+test.decl.Name.Name+",")
}

func explainLog(format string, args ...any) {
	path := os.Getenv("ROLE_PROOF_SCRATCH_LOG")
	if path == "" {
		return
	}
	explainMu.Lock()
	defer explainMu.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, format+"\n", args...)
}

// explainUnresolved prints, for a call the hidden-bubble rule flagged, the path from the use it
// names to a synctest start.
func (s *state) explainUnresolved(test string, site *callSite, uses []*funcNode) {
	sig := calleeSig(site)
	var found *funcNode
	for _, use := range uses {
		if use.sig == nil || !types.Identical(withoutRecv(use.sig), sig) || !s.startsBubble(use) {
			continue
		}
		if found == nil || use.id < found.id {
			found = use
		}
	}
	if found != nil {
		s.explainBubble(test, site, found)
	}
}

// explainBubble prints one path from n to a body that starts or names a synctest start, by the
// rules startsBubble follows.
func (s *state) explainBubble(test string, site *callSite, n *funcNode) {
	type step struct {
		from *funcNode
		how  string
	}
	parent := map[*funcNode]step{n: {}}
	queue := []*funcNode{n}
	describe := func(fn *funcNode) string {
		at := s.p.fset.Position(explainPos(fn))
		return fmt.Sprintf("%s (%s:%d)", fn.describe(s.p.fset), at.Filename, at.Line)
	}
	path := func(end *funcNode, last string) {
		lines := []string{last}
		for fn := end; fn != nil; {
			p := parent[fn]
			lines = append(lines, describe(fn)+" <- "+p.how)
			fn = p.from
		}
		explainLog("EXPLAIN test=%s site=%s use=%s\n  %s", test, s.p.fset.Position(site.call.Pos()), describe(n), strings.Join(lines, "\n  "))
	}
	push := func(from, next *funcNode, how string) {
		if next == nil {
			return
		}
		if _, ok := parent[next]; ok {
			return
		}
		parent[next] = step{from, how}
		queue = append(queue, next)
	}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		t := s.p.template(fn)
		if len(t.starts) > 0 {
			path(fn, "starts "+t.starts[0].FullName())
			return
		}
		for _, use := range t.uses {
			push(fn, use, "use")
		}
		for _, site := range t.calls {
			var objs []*object
			for _, src := range site.callee {
				if src.obj != nil {
					objs = append(objs, src.obj)
				}
			}
			objs = append(objs, s.siteCallees(site)...)
			for _, o := range objs {
				switch {
				case o.kind == objFunc && isSynctestStart(o.fn):
					path(fn, "calls "+o.fn.FullName()+" at "+s.p.fset.Position(site.call.Pos()).String())
					return
				case o.kind == objFunc:
					push(fn, s.p.decls[o.fn], "callee at "+s.p.fset.Position(site.call.Pos()).String())
				case o.kind == objLit:
					push(fn, o.lit, "callee at "+s.p.fset.Position(site.call.Pos()).String())
				}
			}
		}
		for _, next := range s.successors(fn) {
			push(fn, next, "edge")
		}
	}
	explainLog("EXPLAIN test=%s use=%s: no path found", test, describe(n))
}

// explainBubblePath prints, for a bubble, one path from its callback to each body whose holder
// names target, by the successors the bubble read follows.
func (r *reader) explainBubblePath(test string, b bubbleStart, target string) {
	if target == "" {
		return
	}
	s := r.s
	describe := func(fn *funcNode) string {
		at := s.p.fset.Position(explainPos(fn))
		return fmt.Sprintf("%s (%s:%d)", fn.describe(s.p.fset), at.Filename, at.Line)
	}
	parent := map[*funcNode]*funcNode{}
	var queue []*funcNode
	push := func(from, fn *funcNode) {
		if fn == nil {
			return
		}
		if _, ok := parent[fn]; ok {
			return
		}
		parent[fn] = from
		queue = append(queue, fn)
	}
	for _, fn := range s.callbackCandidates(b.site) {
		push(nil, fn)
	}
	for _, o := range s.sourceObjects(b.callback) {
		switch o.kind {
		case objLit:
			push(nil, o.lit)
		case objFunc:
			push(nil, s.p.decls[o.fn])
		}
	}
	printed := 0
	for len(queue) > 0 && printed < 3 {
		fn := queue[0]
		queue = queue[1:]
		if strings.Contains(holderName(fn), target) {
			var lines []string
			for at := fn; at != nil; at = parent[at] {
				lines = append(lines, describe(at))
			}
			explainLog("BUBBLEPATH side=%q test=%s bubble=%s target=%s\n  %s", explainSide, test, s.p.fset.Position(b.pos), target, strings.Join(lines, "\n  <- "))
			printed++
			continue
		}
		for _, next := range s.successors(fn) {
			push(fn, next)
		}
	}
	if printed == 0 {
		explainLog("BUBBLEPATH side=%q test=%s bubble=%s target=%s: none", explainSide, test, s.p.fset.Position(b.pos), target)
	}
}
