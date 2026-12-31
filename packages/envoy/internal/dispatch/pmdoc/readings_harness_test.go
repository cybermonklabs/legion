//go:build testhooks

package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

type alignSample struct{ name, live, upload string }

func (s alignSample) trees(t *testing.T) (live, next *Node) {
	t.Helper()
	live, err := Parse(s.live)
	if err != nil {
		t.Fatalf("%s: parse live: %v", s.name, err)
	}
	EnsureBlockIDs(live)
	next, err = parseUnstamped(s.upload, NewWriteBudget())
	if err != nil {
		t.Fatalf("%s: parse upload: %v", s.name, err)
	}
	return StripAnchorMarks(live), next
}

func alignSamples() []alignSample {
	var samples []alignSample
	for _, group := range alignRowGroups() {
		for _, row := range group.rows {
			samples = append(samples, alignSample{"ids/" + group.name + "/" + row.name, row.live, row.upload})
		}
	}
	for _, row := range alignStandRows() {
		samples = append(samples, alignSample{"alignment stand-ins/" + row.name, row.live, row.upload})
	}
	for _, row := range standInRows {
		if !row.noBlocks {
			samples = append(samples, alignSample{"decided stand-ins/" + row.name, row.live, row.upload})
		}
	}
	for seed := range uint64(192) {
		if live, upload, shaped := oracleDrawnPair(rand.New(rand.NewPCG(seed, 7439))); shaped {
			samples = append(samples, alignSample{fmt.Sprintf("draw %d", seed), live, upload})
		}
	}
	for seed := range uint64(400) {
		g := &alignGen{rng: rand.New(rand.NewPCG(seed, 7440)), budget: 4 + int(seed%37), capped: alignGenCapped{places: 3, rows: 2}}
		drawn := g.cappedDocument()
		tree, err := Parse(drawn)
		if err != nil {
			continue
		}
		edited := cloneNode(tree)
		g.cappedEdit(edited)
		upload, err := Render(edited)
		if err != nil {
			continue
		}
		samples = append(samples, alignSample{fmt.Sprintf("capped draw %d", seed), drawn, alignGenUnnamed.ReplaceAllString(upload, "")})
	}
	return slices.DeleteFunc(samples, func(s alignSample) bool { return strings.Contains(s.upload, "<<id ") })
}

func alignedComplete(got *alignedUpload) bool {
	return got.prepared && !got.fellBack && got.degraded == 0
}

func walkFailure(walks *readingWalks, mustVisit bool) string {
	switch {
	case walks.overdrawn > 0:
		return fmt.Sprintf("the walks visited %d blocks past the units charged to them, of %d visited for %d charged", walks.overdrawn, walks.visited, walks.charged)
	case mustVisit && walks.visited == 0:
		return fmt.Sprintf("no walk visited a block, where the run must visit some, so no visit was held to a charge (%d units charged to walks)", walks.charged)
	}
	return ""
}

func alignedPairsDiffer(got, whole *alignedUpload) string {
	livePaths, nextPaths, gotPaths := blockPaths(whole.live), blockPaths(whole.next), blockPaths(got.next)
	gotLive := map[string]*Node{}
	for node, path := range blockPaths(got.live) {
		gotLive[path] = node
	}
	pathOf := func(paths map[*Node]string, node *Node) string {
		if node == nil {
			return "none"
		}
		return paths[node]
	}
	for held, path := range livePaths {
		want, wanted := whole.pairs[held]
		have, had := got.pairs[gotLive[path]]
		if wanted != had || wanted && (pathOf(nextPaths, want.next) != pathOf(gotPaths, have.next) ||
			pathOf(nextPaths, want.carry) != pathOf(gotPaths, have.carry) || want.standsIn != have.standsIn) {
			return fmt.Sprintf("live %s pairs with %s (paired %t, stands in %t, carries to %s), where the whole search pairs it with %s (paired %t, stands in %t, carries to %s)",
				path, pathOf(gotPaths, have.next), had, have.standsIn, pathOf(gotPaths, have.carry), pathOf(nextPaths, want.next), wanted, want.standsIn, pathOf(nextPaths, want.carry))
		}
	}
	return ""
}

func readingSetsDiffer(got, want *readingSet) string {
	switch {
	case got == nil && want == nil:
		return ""
	case got == nil || want == nil:
		return fmt.Sprintf("holds a reading %t, where the whole search holds one %t", got != nil, want != nil)
	}
	if got.found != want.found || got.unchanged != want.unchanged || got.edits != want.edits || got.moves != want.moves ||
		got.carried != want.carried || got.adjacent != want.adjacent || !slices.Equal(got.agreed, want.agreed) ||
		!slices.Equal(got.keptUnchanged, want.keptUnchanged) || !slices.Equal(got.inEveryRun, want.inEveryRun) ||
		!slices.Equal(got.chosen, want.chosen) || !slices.Equal(got.fixed, want.fixed) {
		return fmt.Sprintf("reads %+v, where the whole search reads %+v", *got, *want)
	}
	return ""
}

func alignedReadingsDiffer(got, whole *alignedUpload) string {
	for _, part := range whole.parts {
		at := slices.IndexFunc(got.parts, func(other alignedPart) bool { return other.id == part.id })
		if at < 0 {
			return fmt.Sprintf("part %d of the whole search is missing", part.id)
		}
		if failure := readingSetsDiffer(got.parts[at].strict, part.strict); failure != "" {
			return fmt.Sprintf("part %d's strict search %s", part.id, failure)
		}
		for _, phase := range part.phases {
			held := slices.IndexFunc(got.parts[at].phases, func(other alignedPhase) bool { return other.name == phase.name })
			if held < 0 {
				return fmt.Sprintf("part %d has no %s phase, where the whole search has one", part.id, phase.name)
			}
			if failure := readingSetsDiffer(got.parts[at].phases[held].reading, phase.reading); failure != "" {
				return fmt.Sprintf("part %d's %s search %s", part.id, phase.name, failure)
			}
		}
	}
	return ""
}

func shortcutStands(got *alignedUpload) map[string]string {
	livePaths, nextPaths := blockPaths(got.live), blockPaths(got.next)
	stands := map[string]string{}
	for held, pair := range got.pairs {
		if pair.standsIn {
			stands[livePaths[held]] = nextPaths[pair.next]
		}
	}
	return stands
}
