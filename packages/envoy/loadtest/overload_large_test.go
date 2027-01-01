package main

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
)

func TestTheLargeIssuesAreAsLargeAsTheOnesProductionReads(t *testing.T) {
	t.Parallel()
	var comments, texts, specTexts, specs float64
	for i, is := range largePlan() {
		comments += float64(is.Comments)
		texts += float64(is.Texts)
		if is.EditedSpec {
			specs++
			specTexts += float64(is.Comments - is.Texts + is.Asks)
		}
		if is.Comments < is.Texts {
			t.Errorf("issue %d has %d comments, %d of them on its document", i, is.Comments, is.Texts)
		}
		if is.Documents > largeDocumentsMost || is.Blocks < 3 {
			t.Errorf("issue %d has %d documents and a document of %d blocks", i, is.Documents, is.Blocks)
		}
	}
	for _, of := range []struct {
		name      string
		got, want float64
	}{
		{"comments of an issue that is read", comments / largeCount, 952},
		{"texts on a document that is edited or uploaded again", texts / largeCount, 18.7},
		{"texts of a spec that is edited", specTexts / specs, 574},
	} {
		if math.Abs(of.got-of.want) > of.want/10 {
			t.Errorf("%s: %.1f on average, and production's are %.1f", of.name, of.got, of.want)
		}
	}
}

func TestALargeDocumentHasItsBlocksAndOneChangeBetweenItsVersions(t *testing.T) {
	t.Parallel()
	for _, blocks := range []int{15, 2663} {
		first, second := strings.Split(strings.TrimSpace(largeDocument("LGE-7", blocks, 1)), "\n\n"), strings.Split(strings.TrimSpace(largeDocument("LGE-7", blocks, 2)), "\n\n")
		if len(first) != blocks || len(second) != blocks {
			t.Fatalf("a document of %d blocks has %d, and %d in its second version", blocks, len(first), len(second))
		}
		changed := 0
		for i := range first {
			if first[i] != second[i] {
				changed++
			}
		}
		if changed != 1 {
			t.Errorf("%d of %d blocks change between the versions, want 1", changed, blocks)
		}
		for _, point := range []int{1, blocks - 2} {
			if n := strings.Count(strings.Join(first, "\n"), largeQuote("LGE-7", point)); n != 1 {
				t.Errorf("the quote of point %d stands %d times in %d blocks, want once", point, n, blocks)
			}
		}
		if size := len(strings.Join(first, "\n\n")); size >= mixMarkdownMax {
			t.Errorf("%d blocks are %d bytes, over the %d that a write may hold", blocks, size, mixMarkdownMax)
		}
	}
}

func TestAMixSendsReadsAndEditsToTheLargeIssues(t *testing.T) {
	t.Parallel()
	issues := []largeIssue{
		{Key: "LGE-1", SpecID: "spec-1", DocumentID: "document-1"},
		{Key: "LGE-2", SpecID: "spec-2", DocumentID: "document-2", EditedSpec: true},
	}
	raw := `{"schema":1,"sockets":[{"kind":"kept"}],"routes":[
		{"method":"GET","route":"/api/v1/issues/{key}","db":"kept","keys":[{"hole":"key","top":[{"key":"OLD-1","weight":1}],"distinct":9,"rest_weight":0.5}]},
		{"method":"GET","route":"/api/v1/issues/{key}/comments"},
		{"method":"GET","route":"/api/v1/projects/{key}/issues","keys":[{"hole":"key","top":[{"key":"OLD","weight":1}],"distinct":1,"rest_weight":0}]},
		{"method":"GET","route":"/api/v1/issues/{key}/artifacts/{slug}"},
		{"method":"PATCH","route":"/api/v1/issues/{key}"},
		{"method":"POST","route":"/api/v1/issues/{key}/artifacts"},
		{"method":"POST","route":"/api/v1/issues/{key}/comments"},
		{"method":"POST","route":"/api/v1/artifacts/{id}/edits","keys":[{"hole":"id","top":[{"key":"old","weight":1}],"distinct":9,"rest_weight":0.5}]}]}`
	named, changed, err := largeMix([]byte(raw), issues)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Schema  int              `json:"schema"`
		Sockets []map[string]any `json:"sockets"`
		Routes  []struct {
			Method, Route, DB string
			Keys              []mixKeySpread
		} `json:"routes"`
	}
	if err := json.Unmarshal(named, &doc); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, route := range doc.Routes {
		var keys []string
		for _, spread := range route.Keys {
			for _, top := range spread.Top {
				keys = append(keys, fmt.Sprintf("%s %.3f", top.Key, top.Weight))
			}
			keys = append(keys, fmt.Sprintf("of %d, rest %g", spread.Distinct, spread.RestWeight))
		}
		got[route.Method+" "+route.Route] = strings.Join(keys, ", ")
	}
	both := "LGE-1 0.500, LGE-2 0.500, of 2, rest 0"
	for mount, want := range map[string]string{
		"GET /api/v1/issues/{key}":                  both,
		"GET /api/v1/issues/{key}/comments":         both,
		"POST /api/v1/issues/{key}/artifacts":       both,
		"POST /api/v1/issues/{key}/comments":        both,
		"GET /api/v1/projects/{key}/issues":         "OLD 1.000, of 1, rest 0",
		"GET /api/v1/issues/{key}/artifacts/{slug}": "",
		"PATCH /api/v1/issues/{key}":                "",
		"POST /api/v1/artifacts/{id}/edits":         "document-1 0.471, document-2 0.471, spec-2 0.058, of 3, rest 0",
	} {
		if got[mount] != want {
			t.Errorf("%s goes to %q, want %q", mount, got[mount], want)
		}
	}
	if changed != 5 || doc.Schema != 1 || len(doc.Sockets) != 1 || doc.Routes[0].DB != "kept" {
		t.Errorf("%d routes changed, want 5; the rest of the mix: schema %d, sockets %v, %q", changed, doc.Schema, doc.Sockets, doc.Routes[0].DB)
	}
	if _, _, err := largeMix([]byte(raw), nil); err == nil {
		t.Error("a mix without a large issue to name is written")
	}
}

func TestTheTextsOfADocumentCountForEachOfItsVersions(t *testing.T) {
	t.Parallel()
	page := textsMarkdown([]versionTexts{{Spec: true, Versions: 1, Texts: 700}, {Versions: 3, Texts: 20}, {Versions: 6, Texts: 0}})
	for _, want := range []string{"| specs | 1 | 700.0 | 700 |", "| other documents | 9 | 6.7 | 20 |", "| all | 10 | 76.0 | 700 |"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q:\n%s", want, page)
		}
	}
	if page := textsMarkdown(nil); !strings.Contains(page, "| all | 0 | 0.0 | 0 |") {
		t.Errorf("without a new version the page says:\n%s", page)
	}
}

func TestMostIssueReadsOfAgentsLeaveTheReferenceCountOut(t *testing.T) {
	t.Parallel()
	const reads, without = 20_000, "referenced_by_count=none"
	d := &mixDrawer{s: &mixSetup{}}
	r := rand.New(rand.NewPCG(1, 2))
	sent := func(route string, browser bool) map[string]int {
		got := map[string]int{}
		e := &mixEntry{Method: http.MethodGet, Route: route}
		for range reads {
			got[d.modeledQuery(r, e, "LGE-1", nil, "session", browser)]++
		}
		return got
	}
	agents := sent("/api/v1/issues/{key}", false)
	if share := float64(agents[without]) / reads; share < 0.87 || share > 0.89 || agents[without]+agents[""] != reads {
		t.Fatalf("agents send %v, want %q in 0.88 of the reads and no query in the rest", agents, without)
	}
	if people := sent("/api/v1/issues/{key}", true); people["artifacts=documents&versions=latest"] != reads {
		t.Fatalf("browsers send %v, want the browser's own query alone", people)
	}
	if other := sent("/api/v1/issues/{key}/comments", false); other[""] != reads {
		t.Fatalf("another read sends %v, want no query", other)
	}
}
