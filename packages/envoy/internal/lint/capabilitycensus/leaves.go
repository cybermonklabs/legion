package capabilitycensus

import (
	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// leaves is each panic and each channel send of a value that can hold an error in the body of a
// function stop names, a Drops stop, the function literals the body declares included
// (program.LeavesError), by function, how, type and channel ("<function> leaves <how> <type>
// <target>"), with its count. A Drops stop's signature carries no error out (drops), but its body
// can still hand one to its caller by unwinding into it or by a channel the caller receives from,
// so the stop holds each such place only as Census.Held pins it. The functions beneath the stop are
// not read: what they hand back reaches the stop's body, whose signature drops it, and an error
// they leave in a field, a variable or a channel is read where it reaches a refusal.
func (r *run) leaves(stop heldStop) map[string]int {
	items := map[string]int{}
	for _, n := range stop.nodes {
		if n.fn == nil {
			continue
		}
		for _, body := range append([]*program.Func{n.fn}, r.c.declares[n.fn]...) {
			for _, site := range body.Function.Census {
				if site.Kind == program.LeavesError {
					items[heldName(r.c.nodes[body])+" leaves "+body.Package.Leaving(site)]++
				}
			}
		}
	}
	return items
}
