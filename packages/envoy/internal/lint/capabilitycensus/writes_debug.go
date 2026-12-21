package capabilitycensus

import (
	"fmt"
	"os"
	"strings"
)

var debugNodes = map[finding]*node{}

func debugNote(f finding, n *node) { debugNodes[f] = n }

func (w *writesWalk) debugWrite() {
	out := os.Getenv("CAPABILITY_CENSUS_WRITES_DEBUG")
	if out == "" || w.drops {
		return
	}
	var b strings.Builder
	for _, f := range w.findings {
		fmt.Fprintf(&b, "FINDING %s %s: %.240s\n", w.debugPos(place{at: f.at, site: f.site}), f.subject, f.message)
		if n := debugNodes[f]; n != nil {
			for _, line := range w.debugPath(n) {
				fmt.Fprintf(&b, "  %s\n", line)
			}
		}
	}
	for key, held := range w.gate.pending {
		for _, each := range held {
			fmt.Fprintf(&b, "HELDCALL %s %s\n", key, each.callee.name)
		}
	}
	for _, name := range strings.Split(os.Getenv("CAPABILITY_CENSUS_WRITES_DEBUG_PATHS"), ",") {
		for _, n := range w.c.named[name] {
			fmt.Fprintf(&b, "PATH %s reached=%v\n", name, w.reached[n])
			if w.reached[n] {
				for _, line := range w.debugPath(n) {
					fmt.Fprintf(&b, "  %s\n", line)
				}
			}
		}
	}
	_ = os.WriteFile(out, []byte(b.String()), 0o644)
}

func (w *writesWalk) debugPos(p place) string {
	if p.at.IsValid() {
		return w.c.pass.Fset.Position(p.at).String()
	}
	return fmt.Sprintf("%v", p.site)
}

func (w *writesWalk) debugPath(n *node) []string {
	type step struct {
		next *node
		site writeSite
	}
	via := map[*node]step{n: {}}
	queue := []*node{n}
	var root *node
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if len(w.sites[cur]) == 0 {
			root = cur
			break
		}
		for _, s := range w.sites[cur] {
			if s.caller == nil {
				continue
			}
			if _, ok := via[s.caller]; ok {
				continue
			}
			via[s.caller] = step{next: cur, site: s}
			queue = append(queue, s.caller)
		}
	}
	if root == nil {
		return []string{"(no origin)"}
	}
	lines := []string{"origin " + root.name}
	for cur := root; cur != n; cur = via[cur].next {
		st := via[cur]
		lines = append(lines, fmt.Sprintf("-> %s at %s passed=%v", st.next.name, w.debugPos(st.site.at), st.site.passed))
	}
	return lines
}
