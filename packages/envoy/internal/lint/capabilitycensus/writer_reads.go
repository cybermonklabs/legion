package capabilitycensus

import (
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

const writerReadAdvice = "a writer's stop holds that it answers an error made elsewhere, and Census.RowIndependent admits a writer before a read check: " +
	"move the read out of the writer, or into a function named in Census.WriterReads (capabilitycensus.Stops) with why what it reads decides no " +
	"refusal and answers nothing of a row the caller may not read, wherever a writer runs it, and the hash of its code"

func (r *run) writerReadFaults(entries map[string]WriterRead) []finding {
	c := r.c
	writers := map[string]bool{}
	for _, name := range c.errorWriters {
		writers[name] = true
	}
	passes := func(n *node) bool {
		_, named := entries[n.name]
		return !named && !writers[n.name]
	}
	reads := c.readsBeneath(c.writerEdges, passes)
	met := map[string]bool{}
	seen := map[*node]bool{}
	var queue []*node
	var faults []finding
	for _, name := range c.errorWriters {
		for _, writer := range c.named[name] {
			if !writer.api || seen[writer] {
				continue
			}
			own := []*node{writer}
			for index := 0; index < len(own); index++ {
				own = append(own, own[index].literals...)
			}
			for _, n := range own {
				seen[n] = true
				if c.readsItself(n) {
					faults = append(faults, c.findingAt(n, checkStop, "it is an error writer (api."+writerListName+") and reads rows itself: "+writerReadAdvice))
				}
				for _, each := range n.calls {
					for _, callee := range c.writerCallees(each) {
						if slices.Contains(own, callee) || !passes(callee) || !reads[callee] {
							continue
						}
						fault := c.findingAt(n, checkStop, "it is an error writer (api."+writerListName+") and calls "+callee.name+", which reads rows: "+writerReadAdvice)
						fault.at = each.expr.Pos()
						faults = append(faults, fault)
					}
				}
			}
			queue = append(queue, own...)
		}
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for callee := range c.writerEdges(n) {
			if _, named := entries[callee.name]; named {
				met[callee.name] = met[callee.name] || reads[callee]
				continue
			}
			if !writers[callee.name] && !seen[callee] {
				seen[callee] = true
				queue = append(queue, callee)
			}
		}
	}
	if c.code == nil {
		c.code = newBuiltCode(c.prog)
	}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		named := c.named[name]
		if len(named) == 0 {
			faults = append(faults, c.staleAt(name, checkStop, "Census.WriterReads names it, and the program holds no such function: point the entry "+
				"at the function an error writer calls that reads rows, or take it out"))
			continue
		}
		if !met[name] {
			faults = append(faults, c.findingAt(named[0], checkStop, "Census.WriterReads names it, and no error writer runs it as a function that reads rows: "+
				"take the entry out"))
		}
		if fault, stale := r.pinFault(c.code, checkStop, "WriterReads of it", name, named, entries[name].Code); stale {
			faults = append(faults, fault)
		}
		faults = append(faults, r.beneathFaults(named, entries[name].Beneath, passes, reads)...)
	}
	return faults
}

func (r *run) beneathFaults(named []*node, pins map[string]string, passes func(*node) bool, reads map[*node]bool) []finding {
	c := r.c
	now := map[string][]string{}
	seen := map[*node]bool{}
	queue := slices.Clone(named)
	for _, n := range named {
		seen[n] = true
	}
	visit := func(callee *node) {
		if seen[callee] || !passes(callee) || !reads[callee] {
			return
		}
		seen[callee] = true
		queue = append(queue, callee)
		holder := callee
		if declaring := c.declaringOf(callee); len(declaring) > 0 {
			holder = declaring[len(declaring)-1]
		}
		if slices.Contains(named, holder) || !passes(holder) {
			return
		}
		hashes := now[holder.name]
		if hash := r.entryCode(c.code, holder); hash != "" && !slices.Contains(hashes, hash) {
			hashes = append(hashes, hash)
		}
		now[holder.name] = hashes
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, each := range n.calls {
			if !databaseCall(each.site) {
				for _, callee := range c.writerCallees(each) {
					visit(callee)
				}
			}
		}
		for _, literal := range n.literals {
			visit(literal)
		}
	}
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(now)) {
		pin, pinned := pins[name]
		if pinned && slices.Contains(now[name], pin) {
			continue
		}
		was := "pins no code of " + name + " in Beneath"
		if pinned {
			was = "pins the code of " + name + " in Beneath as " + pin
		}
		faults = append(faults, c.findingAt(named[0], checkStop, fmt.Sprintf("the entry of Census.WriterReads of it %s, a function beneath it that reads "+
			"rows, and that code now hashes to %s: read the entry's reason again against that code, and pin its hash in Beneath (capabilitycensus.Stops) "+
			"where the reason holds for it, or take the entry out", was, orNone(now[name]))))
	}
	for _, name := range slices.Sorted(maps.Keys(pins)) {
		if _, beneath := now[name]; !beneath {
			faults = append(faults, c.findingAt(named[0], checkStop, "the entry of Census.WriterReads of it pins the code of "+name+" in Beneath, which is "+
				"no function beneath it that reads rows: take the pin out"))
		}
	}
	return faults
}

func (r *reader) writerEdges(n *node) iter.Seq[*node] {
	return func(yield func(*node) bool) {
		for _, c := range n.calls {
			for _, callee := range r.writerCallees(c) {
				if !yield(callee) {
					return
				}
			}
		}
		for _, literal := range n.literals {
			if !yield(literal) {
				return
			}
		}
	}
}

func (r *reader) writerCallees(c *call) []*node {
	callees := c.callees
	if c.site == nil {
		return callees
	}
	add := func(fn *program.Func) {
		if n := r.nodes[fn]; n != nil && n.renders && !slices.Contains(callees, n) {
			callees = append(slices.Clip(callees), n)
		}
	}
	for fn := range c.site.Targets() {
		add(fn)
	}
	for _, hook := range c.site.Hooks {
		for _, fn := range hook.Funcs {
			add(fn)
		}
	}
	return callees
}

func databaseCall(site *program.CallSite) bool {
	if site == nil {
		return false
	}
	dot := strings.LastIndex(site.Callee.Name, ".")
	return dot >= 0 && slices.Contains(readReceivers, site.Callee.Path+"."+site.Callee.Name[:dot])
}
