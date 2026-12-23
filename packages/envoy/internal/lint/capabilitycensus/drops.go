package capabilitycensus

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// drops is the fault of each walk or route stop with no kind, and of each way the signature of a
// Drops stop's function can carry an error out (carriesOut): a Drops stop's reason holds only
// while its function cannot hand a refusal beneath it to its caller, which its signature shows.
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
	kindAdvice = "make it Drops (capabilitycensus.Stops) where its reason is that a refusal beneath it is logged, recorded or dropped and the call answers on, " +
		"or Holds where no input of a step and no stored row can make the refusals beneath it refuse"
	dropsAdvice = "a Drops stop holds only while its function's signature can carry no error out, so answer the value alone and log the dropped error inside the " +
		"function (slog.Warn with docs.LoggedError), or make the stop Holds (capabilitycensus.Stops) where no input of a step and no stored row can make the " +
		"refusals beneath it refuse"
)

// kindFaults is the fault of a stop of name, named as a finding names it, with no kind, and for a
// Drops stop each fault of its function's signature.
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

// stopAt is a finding of check about the stop of name: at the declaration of the function it
// names, or, where the program holds none, where staleAt puts it.
func (c *checker) stopAt(name, check, message string) finding {
	if nodes := c.named[name]; len(nodes) > 0 {
		return c.findingAt(nodes[0], check, message)
	}
	return c.staleAt(name, check, message)
}

// carriesOut is the fault of each way the signature of n, the function of a Drops stop named
// named, can carry an error out (program.CarriesOut): read from its types for a declared function
// of package api, and from its summary for a function of another package, where the summary read
// its signature (Function.Signed). A literal of package api, and a function whose signature no
// summary read, are a fault of their own.
func (c *checker) carriesOut(n *node, named string) []finding {
	var ways []string
	switch {
	case n.api && n.object != nil:
		ways = program.CarriesOut(n.object.Signature(), c.pass.Pkg)
	case !n.api && n.fn != nil && n.fn.Function.Signed:
		ways = n.fn.Function.CarriesOut
	default:
		return []finding{c.findingAt(n, checkDrops, named+" is Drops, and the census keeps no signature of it: point the stop at a declared "+
			"function that drops the error, or make it Holds (capabilitycensus.Stops) where no input of a step and no stored row can make the "+
			"refusals beneath it refuse")}
	}
	faults := make([]finding, 0, len(ways))
	for _, way := range ways {
		faults = append(faults, c.findingAt(n, checkDrops, named+" is Drops, and "+way+": "+dropsAdvice))
	}
	return faults
}

// unreadWriteFaults is, for a stop that sets UnreadWrites, the fault of each function whose item
// of items, what the stop holds, is "<function> writes unread" and whose code the stop does not
// pin as it hashes now (unreadWriteCode), and of each pin that names no such function, each at
// the stop's function.
func (r *run) unreadWriteFaults(stop heldStop, items map[string]int) []finding {
	if stop.unreadWrites == nil {
		return nil
	}
	now := map[string][]string{}
	for item := range items {
		name, unread := strings.CutSuffix(item, " writes unread")
		if !unread {
			continue
		}
		now[name] = nil
		for _, n := range r.c.named[name] {
			if hash := r.unreadWriteCode(n); hash != "" && !slices.Contains(now[name], hash) {
				now[name] = append(now[name], hash)
			}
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
			"(capabilitycensus.Stops) where the reason holds for it", stop.named, was, orNone(now[name]))))
	}
	for _, name := range slices.Sorted(maps.Keys(stop.unreadWrites)) {
		if _, held := now[name]; !held {
			faults = append(faults, r.c.findingAt(stop.nodes[0], checkStop, stop.named+" pins the code of "+name+" in UnreadWrites, which writes "+
				"nothing beneath it that the census cannot read: take the pin out"))
		}
	}
	return faults
}

// unreadWriteCode is the hash of n's code an UnreadWrites pin reads: a literal's own code, or a
// declared function's code and the code that builds each statement its QueryRows build at run
// time (builtCode.siteCode), its code alone where the program keeps no text of it.
func (r *run) unreadWriteCode(n *node) string {
	if hash := r.c.literalCode(n); hash != "" {
		return hash
	}
	if r.c.code == nil {
		r.c.code = newBuiltCode(r.c.prog)
	}
	if hash := r.c.code.siteCode(n); hash != "" {
		return hash
	}
	return r.c.code.hashes[textName(n)]
}
