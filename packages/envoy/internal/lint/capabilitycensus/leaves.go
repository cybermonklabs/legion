package capabilitycensus

import (
	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func (r *run) leaves(stop heldStop) map[string]int {
	items := map[string]int{}
	for _, n := range stop.nodes {
		if n.fn == nil {
			continue
		}
		for _, body := range append([]*program.Func{n.fn}, r.c.declares[n.fn]...) {
			for _, site := range body.Function.Census {
				if site.Kind == program.LeavesError {
					items[r.c.nodes[body].name+" leaves "+body.Package.Leaving(site)]++
				}
			}
		}
	}
	return items
}
