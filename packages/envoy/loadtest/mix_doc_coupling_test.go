package main

import (
	"cmp"
	"context"
	"crypto/md5"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const docReadRoute = "/api/v1/issues/{key}/artifacts/{slug}"

func docCouplingCopy(t *testing.T, holdings ...[]string) (http.Handler, []string, func(...mixRoute) *mixSetup) {
	t.Helper()
	database, handler, keys := copyWithIssues(t, len(holdings))
	for i, names := range holdings {
		for _, name := range names {
			copyTestPost(t, handler, "/api/v1/issues/"+keys[i]+"/artifacts", fmt.Sprintf(`{"name":%q,"content":"# %s\n\nHeld by %s.\n"}`, name, name, keys[i]))
		}
	}
	plan := func(routes ...mixRoute) *mixSetup {
		return planAsTheRunDoes(t, database, mixDocument{Schema: mixSchema, FamiliesVersion: familiesVersion, Routes: routes},
			copyRecord{Multiple: 1, Source: copySource{Kind: copySourceDump}, ProjectSpans: []copyProjectSpan{{Project: "ACME", Issues: len(holdings)}}})
	}
	return handler, keys, plan
}

func weighted(hole string, distinct int, rest float64, top ...mixKeyWeight) mixKeySpread {
	return mixKeySpread{Hole: hole, Top: top, Distinct: distinct, RestWeight: rest}
}

func drawDocReads(t *testing.T, s *mixSetup, name string, stream uint64, n int) (sent, unsent []mixRequest) {
	t.Helper()
	e := s.entry(name)
	if e == nil {
		t.Fatalf("the plan sends no %s (left out: %q)", name, leftOutWhy(s, name))
	}
	one := *s
	one.entries = []*mixEntry{e}
	d := newMixDrawer(&one, one.sessionIDs(), 1, func() int64 { return 1 })
	r := rand.New(rand.NewPCG(7159, stream))
	for range n {
		if req, drawn := d.draw(r); drawn {
			sent = append(sent, req)
		} else {
			unsent = append(unsent, req)
		}
	}
	return sent, unsent
}

func docPair(req mixRequest) string {
	segments := strings.Split(req.path, "/")
	return segments[4] + " " + segments[6]
}

func fractionOf(n, of int) float64 { return float64(n) / float64(of) }

const keptDayDocumentDraws = 40

func documentOwnerImage(s *mixSetup, route, key string) string {
	if stand, ok := s.pools.docRoutes[route].stand[key]; ok {
		return stand
	}
	if len(s.pools.docs[key]) > 0 {
		return key
	}
	return ""
}

func documentSlugImage(s *mixSetup, route, key string) string {
	slugs := s.pools.docSlugs[route]
	if stand, ok := slugs.stand[key]; ok {
		return stand
	}
	if key != "" && slices.Contains(slugs.list, key) {
		return key
	}
	return ""
}

func unsentDocumentClass(s *mixSetup, route string, req mixRequest) string {
	if len(req.sources) < 2 {
		return ""
	}
	owner, slug := documentOwnerImage(s, route, req.sources[0]), documentSlugImage(s, route, req.sources[1])
	switch {
	case owner == "":
		return "its owner identity has no image"
	case slug == "":
		return "its slug identity has no image"
	case !slices.ContainsFunc(s.pools.docs[owner], func(doc mixDoc) bool { return doc.slug == slug }):
		return "its owner's image holds no document of its slug's image"
	}
	return ""
}

func checkRepresentedDocumentSupport(t *testing.T, s *mixSetup, route *mixRoute) {
	t.Helper()
	for _, side := range []struct {
		hole  string
		image func(string) string
		tail  []string
	}{
		{"key", func(key string) string { return documentOwnerImage(s, route.Route, key) }, s.pools.docRoutes[route.Route].tail},
		{"slug", func(key string) string { return documentSlugImage(s, route.Route, key) }, s.pools.docSlugs[route.Route].tail},
	} {
		spread := holeSpread(route.Keys, side.hole)
		for _, kw := range spread.Top {
			if side.image(kw.Key) == "" {
				t.Errorf("the seed's copy holds no image of the kept day's top %s %s of %s", side.hole, kw.Key, route.Route)
			}
		}
		if spreadRest(spread) > 0 && len(side.tail) == 0 {
			t.Errorf("the seed's copy holds no image of the kept day's %s tail of %s, %.3f of its reads", side.hole, route.Route, spread.RestWeight)
		}
	}
}

func TestADocumentCouplingSendsAHeterogeneousFeasibleDayWhole(t *testing.T) {
	t.Parallel()
	handler, keys, plan := docCouplingCopy(t, []string{"a.md", "b.md"}, []string{"a.md"})
	const name = "GET " + docReadRoute
	s := plan(readRoute(http.MethodGet, docReadRoute, 2*mixRefuseAbove, spreadOf("key", keys), spreadOf("slug", []string{"a-md", "b-md"})))
	const draws = 4000
	sent, unsent := drawDocReads(t, s, name, 1, draws)
	if len(unsent) > 0 {
		t.Fatalf("a day whose demand the held pairs can carry whole left %d of %d arrivals unsent (first sources %q)", len(unsent), draws, unsent[0].sources)
	}
	pairs := map[string]int{}
	for _, req := range sent {
		pairs[docPair(req)]++
		if want := []string{strings.Split(req.path, "/")[4], strings.Split(req.path, "/")[6]}; !slices.Equal(req.sources, want) {
			t.Fatalf("%s went out with sources %q, want its own identities %q", req.path, req.sources, want)
		}
	}
	want := map[string]float64{keys[0] + " b-md": 0.5, keys[1] + " a-md": 0.5}
	for pair, n := range pairs {
		w, ok := want[pair]
		if !ok {
			t.Errorf("the coupling sent the pair %s %d times, which no coupling keeping both marginals sends (%v)", pair, n, pairs)
			continue
		}
		if share := fractionOf(n, draws); share < w-0.03 || share > w+0.03 {
			t.Errorf("the pair %s took %.3f of the reads, want %.1f (%v)", pair, share, w, pairs)
		}
	}
	for _, req := range sent[:10] {
		if answer := sendAsTheReplay(t, context.Background(), handler, req); answer.Code/100 != 2 {
			t.Fatalf("%s as the replay sends it answered %d: %.300s", req.path, answer.Code, answer.Body.String())
		}
	}
}

func TestADocumentCouplingKeepsTheExactResidualOfAnInfeasibleDayUnsent(t *testing.T) {
	t.Parallel()
	_, keys, plan := docCouplingCopy(t, []string{"a.md", "b.md"}, []string{"a.md"})
	const name = "GET " + docReadRoute
	s := plan(readRoute(http.MethodGet, docReadRoute, 2*mixRefuseAbove, spreadOf("key", keys),
		weighted("slug", 2, 0, mixKeyWeight{Key: "b-md", Weight: 0.8}, mixKeyWeight{Key: "a-md", Weight: 0.2})))
	const draws = 8000
	sent, unsent := drawDocReads(t, s, name, 2, draws)
	if share := fractionOf(len(unsent), draws); share < 0.28 || share > 0.32 {
		t.Errorf("%.3f of the arrivals stayed unsent, want the support's exact residual 0.3", share)
	}
	offeredOwners, offeredSlugs := map[string]int{}, map[string]int{}
	for _, req := range unsent {
		if !slices.Equal(req.sources, []string{keys[1], "b-md"}) {
			t.Fatalf("an unsent arrival carries sources %q, want the residual's identities %q", req.sources, []string{keys[1], "b-md"})
		}
		offeredOwners[req.sources[0]]++
		offeredSlugs[req.sources[1]]++
	}
	pairs := map[string]int{}
	for _, req := range sent {
		pairs[docPair(req)]++
		offeredOwners[req.sources[0]]++
		offeredSlugs[req.sources[1]]++
	}
	for pair, w := range map[string]float64{keys[0] + " b-md": 0.5, keys[1] + " a-md": 0.2} {
		if share := fractionOf(pairs[pair], draws); share < w-0.02 || share > w+0.02 {
			t.Errorf("the pair %s took %.3f of the arrivals, want %.1f (%v)", pair, share, w, pairs)
		}
	}
	if pairs[keys[0]+" a-md"]+pairs[keys[1]+" b-md"] > 0 {
		t.Errorf("the coupling sent pairs outside the maximum feasible support: %v", pairs)
	}
	for _, c := range []struct {
		of     map[string]int
		key    string
		weight float64
	}{{offeredOwners, keys[0], 0.5}, {offeredOwners, keys[1], 0.5}, {offeredSlugs, "b-md", 0.8}, {offeredSlugs, "a-md", 0.2}} {
		if share := fractionOf(c.of[c.key], draws); share < c.weight-0.02 || share > c.weight+0.02 {
			t.Errorf("the offered arrivals named %s in %.3f, want the day's %.1f", c.key, share, c.weight)
		}
	}
}

func TestAFullyEligibleDocumentCouplingDrawsTheIndependentProduct(t *testing.T) {
	t.Parallel()
	_, keys, plan := docCouplingCopy(t, []string{"a.md", "b.md"}, []string{"a.md", "b.md"})
	const name = "GET " + docReadRoute
	s := plan(readRoute(http.MethodGet, docReadRoute, 2*mixRefuseAbove,
		weighted("key", 2, 0, mixKeyWeight{Key: keys[0], Weight: 0.7}, mixKeyWeight{Key: keys[1], Weight: 0.3}),
		weighted("slug", 2, 0, mixKeyWeight{Key: "a-md", Weight: 0.6}, mixKeyWeight{Key: "b-md", Weight: 0.4})))
	const draws = 10000
	sent, unsent := drawDocReads(t, s, name, 3, draws)
	if len(unsent) > 0 {
		t.Fatalf("a fully eligible day left %d of %d arrivals unsent", len(unsent), draws)
	}
	pairs := map[string]int{}
	for _, req := range sent {
		pairs[docPair(req)]++
	}
	for pair, w := range map[string]float64{keys[0] + " a-md": 0.42, keys[0] + " b-md": 0.28, keys[1] + " a-md": 0.18, keys[1] + " b-md": 0.12} {
		if share := fractionOf(pairs[pair], draws); share < w-0.02 || share > w+0.02 {
			t.Errorf("the pair %s took %.3f of the reads, want the product's %.2f (%v)", pair, share, w, pairs)
		}
	}
}

func TestUnmappedAndUntailedDocumentIdentitiesStayUnsent(t *testing.T) {
	t.Parallel()
	handler, keys, plan := docCouplingCopy(t, []string{"a.md", "b.md"}, []string{"a.md", "b.md"})
	const (
		bySlug  = "GET " + docReadRoute
		byOwner = "GET " + docReadRoute + "/text"
	)
	s := plan(
		readRoute(http.MethodGet, docReadRoute, 2*mixRefuseAbove, spreadOf("key", keys),
			weighted("slug", 6, 0.1, mixKeyWeight{Key: "slug-1", Weight: 0.5}, mixKeyWeight{Key: "slug-2", Weight: 0.2},
				mixKeyWeight{Key: "slug-3", Weight: 0.1}, mixKeyWeight{Key: "slug-4", Weight: 0.1})),
		readRoute(http.MethodGet, docReadRoute+"/text", 2*mixRefuseAbove,
			weighted("key", 5, 0.2, mixKeyWeight{Key: keys[0], Weight: 0.5}, mixKeyWeight{Key: keys[1], Weight: 0.2},
				mixKeyWeight{Key: "ACME-9", Weight: 0.1}),
			spreadOf("slug", []string{"a-md"})))
	const draws = 8000

	sent, unsent := drawDocReads(t, s, bySlug, 4, draws)
	unmapped := map[string]int{}
	for _, req := range unsent {
		if len(req.sources) != 2 {
			t.Fatalf("an unsent arrival carries sources %q, want its owner and slug identities", req.sources)
		}
		unmapped[req.sources[1]]++
	}
	for source, w := range map[string]float64{"slug-4": 0.1, "": 0.1} {
		if share := fractionOf(unmapped[source], draws); share < w-0.02 || share > w+0.02 {
			t.Errorf("the slug identity %q stayed unsent in %.3f of the arrivals, want %.1f (%v)", source, share, w, unmapped)
		}
	}
	if len(unsent) != unmapped["slug-4"]+unmapped[""] {
		t.Errorf("arrivals of mapped slugs stayed unsent: %v", unmapped)
	}
	images, sources := map[string]string{}, map[string]string{}
	for _, req := range sent {
		source, image := req.sources[1], strings.Split(req.path, "/")[6]
		if source == "slug-4" || source == "" {
			t.Fatalf("the unmapped slug identity %q went out as %s", source, req.path)
		}
		if previous, held := images[source]; held && previous != image {
			t.Fatalf("the slug identity %s went out as both %s and %s", source, previous, image)
		}
		if previous, held := sources[image]; held && previous != source {
			t.Fatalf("the slug %s stood in for both %s and %s", image, previous, source)
		}
		images[source], sources[image] = image, source
	}
	if len(images) != 3 {
		t.Errorf("the three mapped top slugs went out as %v", images)
	}
	for _, req := range sent[:10] {
		if answer := sendAsTheReplay(t, context.Background(), handler, req); answer.Code/100 != 2 {
			t.Fatalf("%s as the replay sends it answered %d: %.300s", req.path, answer.Code, answer.Body.String())
		}
	}

	sent, unsent = drawDocReads(t, s, byOwner, 5, draws)
	owners := map[string]int{}
	for _, req := range unsent {
		if len(req.sources) != 2 {
			t.Fatalf("an unsent arrival carries sources %q, want its owner and slug identities", req.sources)
		}
		owners[req.sources[0]]++
	}
	for source, w := range map[string]float64{"ACME-9": 0.1, "": 0.2} {
		if share := fractionOf(owners[source], draws); share < w-0.02 || share > w+0.02 {
			t.Errorf("the owner identity %q stayed unsent in %.3f of the arrivals, want %.1f (%v)", source, share, w, owners)
		}
	}
	if len(unsent) != owners["ACME-9"]+owners[""] {
		t.Errorf("arrivals of held owners stayed unsent: %v", owners)
	}
	byKey := map[string]int{}
	for _, req := range sent {
		if req.sources[0] != strings.Split(req.path, "/")[4] {
			t.Fatalf("the owner identity %q went out as %s", req.sources[0], req.path)
		}
		byKey[req.sources[0]]++
	}
	for key, w := range map[string]float64{keys[0]: 0.5, keys[1]: 0.2} {
		if share := fractionOf(byKey[key], draws); share < w-0.02 || share > w+0.02 {
			t.Errorf("the held owner %s went out in %.3f of the arrivals, want %.1f (%v)", key, share, w, byKey)
		}
	}
}

func issuesInTheOrderOfTheirDigests(n int) []int {
	at := make([]int, n)
	for i := range at {
		at[i] = i
	}
	digest := func(i int) string { return fmt.Sprintf("%x", md5.Sum(fmt.Appendf(nil, "ACME-%d", i+1))) }
	slices.SortFunc(at, func(a, b int) int { return cmp.Compare(digest(a), digest(b)) })
	return at
}

func TestTheOwnersOfADaysDocumentsHoldTheirSlugs(t *testing.T) {
	t.Parallel()
	const name = "GET " + docReadRoute
	order := issuesInTheOrderOfTheirDigests(4)
	gone := func(hole string, n int) mixKeySpread {
		var top []mixKeyWeight
		for i := range n {
			top = append(top, mixKeyWeight{Key: fmt.Sprintf("GONE-%d", i+1), Weight: 1 / float64(n)})
		}
		return weighted(hole, n, 0, top...)
	}
	for _, tc := range []struct {
		name         string
		alone        int
		only         []string
		rest         []string
		owner, slugs mixKeySpread
	}{
		{"the first issue holds none of the slugs that most issues hold", order[0], []string{"z.md"}, []string{"a.md", "b.md", "c.md"}, gone("key", 3), gone("slug", 3)},
		{"the last issue alone holds a slug of the day", order[3], []string{"b.md"}, []string{"a.md"},
			weighted("key", 3, 0.8, mixKeyWeight{Key: "GONE-1", Weight: 0.2}),
			weighted("slug", 2, 0, mixKeyWeight{Key: "a-md", Weight: 0.6}, mixKeyWeight{Key: "b-md", Weight: 0.4})},
		{"the day names more issues than the copy holds", order[0], []string{"a.md", "b.md", "c.md"}, []string{"a.md", "b.md", "c.md"}, gone("key", 9), gone("slug", 3)},
		{"the day's named issues take every issue of the copy, and others were read beside them", order[0], []string{"a.md", "b.md", "c.md"}, []string{"a.md", "b.md", "c.md"},
			weighted("key", 9, 0.4, mixKeyWeight{Key: "GONE-1", Weight: 0.15}, mixKeyWeight{Key: "GONE-2", Weight: 0.15}, mixKeyWeight{Key: "GONE-3", Weight: 0.15}, mixKeyWeight{Key: "GONE-4", Weight: 0.15}), gone("slug", 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holdings := [][]string{tc.rest, tc.rest, tc.rest, tc.rest}
			holdings[tc.alone] = tc.only
			_, _, plan := docCouplingCopy(t, holdings...)
			const draws = 4000
			_, unsent := drawDocReads(t, plan(readRoute(http.MethodGet, docReadRoute, 2*mixRefuseAbove, tc.owner, tc.slugs)), name, 3, draws)
			if share := fractionOf(len(unsent), draws); share > 0.005 {
				t.Errorf("%.3f of the day's reads found no document, though the issues of the copy can carry them all", share)
			}
		})
	}
}
