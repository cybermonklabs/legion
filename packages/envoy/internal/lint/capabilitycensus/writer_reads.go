package capabilitycensus

import (
	"maps"
	"slices"
)

const writerReadAdvice = "a writer's stop holds that it answers an error made elsewhere, and Census.RowIndependent admits a writer before a read check: " +
	"move the read out of the writer, or into a function named in Census.WriterReads (capabilitycensus.Stops) with why what it reads decides no " +
	"refusal and answers nothing of a row the caller may not read, wherever a writer runs it, and the hash of its code"

func (r *run) writerReadFaults(entries map[string]CarryEntry) []finding {
	c := r.c
	writers := map[string]bool{}
	for _, name := range c.errorWriters {
		writers[name] = true
	}
	outside := r.readsOutside(writers, entries)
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
					for _, callee := range each.callees {
						if slices.Contains(own, callee) || writers[callee.name] || !outside[callee] {
							continue
						}
						if _, named := entries[callee.name]; named {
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
		next := slices.Clone(n.literals)
		for _, each := range n.calls {
			for _, callee := range each.callees {
				if _, named := entries[callee.name]; named {
					met[callee.name] = met[callee.name] || callee.reads
					continue
				}
				if !writers[callee.name] {
					next = append(next, callee)
				}
			}
		}
		for _, each := range next {
			if !seen[each] {
				seen[each] = true
				queue = append(queue, each)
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
	}
	return faults
}

func (r *run) readsOutside(writers map[string]bool, entries map[string]CarryEntry) map[*node]bool {
	callers := map[*node][]*node{}
	reads := map[*node]bool{}
	var queue []*node
	for _, n := range r.c.all {
		for _, each := range n.calls {
			for _, callee := range each.callees {
				callers[callee] = append(callers[callee], n)
			}
		}
		for _, literal := range n.literals {
			callers[literal] = append(callers[literal], n)
		}
		if r.c.readsItself(n) {
			reads[n] = true
			queue = append(queue, n)
		}
	}
	for len(queue) > 0 {
		reached := queue[0]
		queue = queue[1:]
		if _, named := entries[reached.name]; named || writers[reached.name] {
			continue
		}
		for _, caller := range callers[reached] {
			if !reads[caller] {
				reads[caller] = true
				queue = append(queue, caller)
			}
		}
	}
	return reads
}
