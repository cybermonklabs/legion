package capabilitycensus

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func (r *run) drops(table Census) []finding {
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(table.Walk)) {
		faults = append(faults, r.c.kindFaults(name, "the walk stop of "+name, table.Walk[name].Kind)...)
	}
	for _, route := range slices.Sorted(maps.Keys(table.Routes)) {
		for _, name := range slices.Sorted(maps.Keys(table.Routes[route])) {
			faults = append(faults, r.c.kindFaults(name, route+": the route stop of "+name, table.Routes[route][name].Kind)...)
		}
	}
	return faults
}

const (
	kindAdvice = "make it Drops (Stops in internal/dispatch/api/capability_census*.go) where its reason is that a refusal beneath it is logged, recorded or dropped and the call answers on, " +
		"or Holds where no input of a step and no stored row can make the refusals beneath it refuse"
	dropsAdvice = "a Drops stop holds only while its function's signature can carry no error out, so answer the value alone and log the dropped error inside the " +
		"function (slog.Warn with docs.LoggedError), or make the stop Holds (Stops in internal/dispatch/api/capability_census*.go) where no input of a step and no stored row can make the " +
		"refusals beneath it refuse"
)

func (c *checker) kindFaults(name, named string, kind Kind) []finding {
	switch {
	case kind == Holds:
		return nil
	case kind != Drops:
		return []finding{c.stopAt(name, checkStop, named+" has no kind: "+kindAdvice)}
	}
	var faults []finding
	for _, n := range c.named[name] {
		faults = append(faults, c.carriesOut(n, named)...)
	}
	return faults
}

func (c *checker) stopAt(name, check, message string) finding {
	if nodes := c.named[name]; len(nodes) > 0 {
		return c.findingAt(nodes[0], check, message)
	}
	return c.staleAt(name, check, message)
}

func (c *checker) carriesOut(n *node, named string) []finding {
	var ways []string
	switch {
	case n.api && n.object != nil:
		ways = program.CarriesOut(n.object.Signature(), c.pass.Pkg)
	case !n.api && n.fn != nil && n.fn.Function.Signed:
		ways = n.fn.Function.CarriesOut
	default:
		return []finding{c.findingAt(n, checkDrops, named+" is Drops, and the census keeps no signature of it: point the stop at a declared "+
			"function that drops the error, or make it Holds (Stops in internal/dispatch/api/capability_census*.go) where no input of a step and no stored row can make the "+
			"refusals beneath it refuse")}
	}
	faults := make([]finding, 0, len(ways))
	for _, way := range ways {
		faults = append(faults, c.findingAt(n, checkDrops, named+" is Drops, and "+way+": "+dropsAdvice))
	}
	return faults
}

const writesUnread = " writes unread"

func (r *run) unreadWriteFaults(stop heldStop, items map[string]int) []finding {
	if stop.unreadWrites == nil {
		return nil
	}
	now := map[string][]string{}
	for item := range items {
		if name, unread := strings.CutSuffix(item, writesUnread); unread {
			now[name] = r.c.codesOf(name)
		}
	}
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(now)) {
		pin, pinned := stop.unreadWrites[name]
		if pinned && slices.Contains(now[name], pin) {
			continue
		}
		was := "pins no code of " + name
		if pinned {
			was = "pins the code of " + name + " as " + pin
		}
		faults = append(faults, r.c.findingAt(stop.nodes[0], checkStop, fmt.Sprintf("%s %s in UnreadWrites, which writes beneath it what the census "+
			"cannot read, and that code now hashes to %s: read the stop's reason again against that code, and pin its hash in UnreadWrites "+
			"(Stops in internal/dispatch/api/capability_census*.go) where the reason holds for it", stop.named, was, orNone(now[name]))))
	}
	for _, name := range slices.Sorted(maps.Keys(stop.unreadWrites)) {
		if _, held := now[name]; !held {
			faults = append(faults, r.c.findingAt(stop.nodes[0], checkStop, stop.named+" pins the code of "+name+" in UnreadWrites, which writes "+
				"nothing beneath it that the census cannot read: take the pin out"))
		}
	}
	return faults
}
