package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

func TestTheSearchFromTheChainsAgreedPairsReadsTheWholeSearchesReadings(t *testing.T) {
	t.Parallel()
	type sample struct{ name, live, upload string }
	var samples []sample
	for _, group := range alignRowGroups() {
		for _, row := range group.rows {
			samples = append(samples, sample{"ids/" + group.name + "/" + row.name, row.live, row.upload})
		}
	}
	for _, row := range alignStandRows() {
		samples = append(samples, sample{"alignment stand-ins/" + row.name, row.live, row.upload})
	}
	for _, row := range standInRows {
		if !row.noBlocks {
			samples = append(samples, sample{"decided stand-ins/" + row.name, row.live, row.upload})
		}
	}
	for seed := range uint64(192) {
		if live, upload, shaped := oracleDrawnPair(rand.New(rand.NewPCG(seed, 7439))); shaped {
			samples = append(samples, sample{fmt.Sprintf("draw %d", seed), live, upload})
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
		samples = append(samples, sample{fmt.Sprintf("capped draw %d", seed), drawn, alignGenUnnamed.ReplaceAllString(upload, "")})
	}
	compared := 0
	for _, s := range samples {
		if strings.Contains(s.upload, "<<id ") {
			continue
		}
		live, err := Parse(s.live)
		if err != nil {
			t.Fatalf("%s: parse live: %v", s.name, err)
		}
		EnsureBlockIDs(live)
		compare := func(unrestricted bool) (*alignedUpload, int) {
			next, err := parseUnstamped(s.upload, NewWriteBudget())
			if err != nil {
				t.Fatalf("%s: parse upload: %v", s.name, err)
			}
			presets := 0
			got := alignProbedForTest(StripAnchorMarks(live), next, writtenBlockIDs(next), 4*alignBudget,
				readingProbe{unrestricted: unrestricted, preset: func(pairs int) { presets += pairs }})
			return got, presets
		}
		got, presets := compare(false)
		if presets == 0 {
			continue
		}
		whole, _ := compare(true)
		if whole.fellBack || whole.degraded > 0 {
			continue
		}
		compared++
		if got.fellBack || got.degraded > 0 {
			t.Errorf("%s: the preset search fell back or degraded where the whole search did not", s.name)
			continue
		}
		if failure := presetPairsDiffer(got, whole); failure != "" {
			t.Errorf("%s: %s", s.name, failure)
		}
	}
	t.Logf("compared %d uploads that read the search from agreed pairs", compared)
	if compared < 20 {
		t.Errorf("only %d uploads read the search from agreed pairs", compared)
	}
}

func presetPairsDiffer(got, whole *alignedUpload) string {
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
			return fmt.Sprintf("live %s: preset search %+v (paired %t), whole search %+v (paired %t)", path, have, had, want, wanted)
		}
		if whole.unread[held] != got.unread[gotLive[path]] {
			return fmt.Sprintf("live %s: unread %t, whole search %t", path, got.unread[gotLive[path]], whole.unread[held])
		}
	}
	return ""
}
