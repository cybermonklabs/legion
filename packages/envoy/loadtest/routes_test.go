package main

import (
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRouteMixRendersEachPlaceholder(t *testing.T) {
	mix, err := parseRouteMix("seed", `# comment

5 browser person GET /api/v1/issues/{key}
1 browser person GET /api/v1/issues?project={project}
2 pod agent GET /api/v1/artifacts/{artifact_id}/text
3 cli agent GET /api/v1/references?to={key_ref}`)
	if err != nil {
		t.Fatal(err)
	}
	issue := seedIssue{Key: "LGA-7", ArtifactID: "artifact-1"}
	want := map[string]bool{
		"/api/v1/issues/LGA-7":                         true,
		"/api/v1/issues?project=LGB":                   true,
		"/api/v1/artifacts/artifact-1/text":            false,
		"/api/v1/references?to=dispatch%3A%2F%2FLGA-7": false,
	}
	for _, route := range mix.Routes {
		path := route.render(issue, "LGB")
		person, found := want[path]
		if !found || route.Person != person {
			t.Errorf("observed request %q with person=%t, want one of %v", path, route.Person, want)
		}
		delete(want, path)
	}
	if len(want) != 0 {
		t.Errorf("routes never rendered %v", want)
	}
}

func TestRouteMixRefusalsNameTheirLine(t *testing.T) {
	for name, line := range map[string]string{
		"write":               "1 cli agent POST /api/v1/issues/{key}/comments",
		"unknown placeholder": "1 cli agent GET /api/v1/issues/{issue}",
		"missing field":       "1 cli agent GET",
		"zero weight":         "0 cli agent GET /api/v1/projects",
		"negative weight":     "-2 cli agent GET /api/v1/projects",
		"unknown identity":    "1 cli robot GET /api/v1/projects",
	} {
		t.Run(name, func(t *testing.T) {
			const source = "custom-routes.txt"
			_, err := parseRouteMix(source, "# header\n1 other agent GET /api/v1/projects\n"+line+"\n2 cli agent GET /api/v1/agents\n")
			var lineErr *routeMixError
			if !errors.As(err, &lineErr) || lineErr.Source != source || lineErr.Line != 3 {
				t.Fatalf("refused %q with %v, want %s line 3", line, err, source)
			}
		})
	}
}

func TestCommittedDefaultRouteMixParses(t *testing.T) {
	mix, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	if len(mix.Routes) == 0 {
		t.Fatal("the built-in route mix sends no requests")
	}
	if err := checkRouteMixSeed(mix, nil); err != nil {
		t.Fatalf("default mix needs more than an issue seed: %v", err)
	}
	for _, route := range mix.Routes {
		path := route.render(seedIssue{Key: "LGA-1", ArtifactID: "artifact-1"}, "LGA")
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "{}") {
			t.Errorf("%s sends an unresolved request path %q", route.Name, path)
		}
	}
}

func TestSpecLoopRouteMixParses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "loop-routes.txt")
	const config = "3 loop agent GET /api/v1/issues/{key}/comments\n1 loop agent GET /api/v1/artifacts/{review_index_artifact_id}/text\n"
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	mix, err := loadRouteMix(path)
	if err != nil {
		t.Fatal(err)
	}
	seed := routeLoopSeed()
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(3, 2))
	counts := make(map[string]int)
	for i := range 100 {
		route := mix.pick((float64(i) + 0.5) / 100)
		counts[route.renderLoop(seed, 0, rng)]++
	}
	if len(counts) != 2 || counts["/api/v1/issues/LOOP-1/comments"] != 75 || counts["/api/v1/artifacts/review-index/text"] != 25 {
		t.Fatalf("observed requests %v, want 75 issue reads and 25 review-index reads", counts)
	}
}

func routeLoopSeed() *loopSeed {
	seed := &loopSeed{
		Project:     "LOOP",
		SearchTerms: []string{"alpha beta"},
		StatusTerms: []string{"resolved"},
		Proposals: []loopSeedProposal{{
			Key:         "LOOP-1",
			IDs:         3,
			Parts:       []loopSeedPart{{ArtifactID: "part-1", Slug: "intro.md"}},
			ReviewPages: []loopSeedPage{{ArtifactID: "review-page"}},
			ReviewIndex: "review-index",
		}},
	}
	seed.prepare()
	return seed
}

func TestLoopRouteMixRendersEachPlaceholder(t *testing.T) {
	seed := routeLoopSeed()
	for template, want := range map[string]string{
		"/api/v1/issues/{key}/comments":                             "/api/v1/issues/LOOP-1/comments",
		"/api/v1/search?q={search_term}&project={project}":          "/api/v1/search?q=alpha+beta&project=LOOP",
		"/api/v1/search?q={status_term}&project={project}":          "/api/v1/search?q=resolved&project=LOOP",
		"/api/v1/artifacts/{review_page_artifact_id}/text":          "/api/v1/artifacts/review-page/text",
		"/api/v1/issues/{key}/comments?artifact={part_artifact_id}": "/api/v1/issues/LOOP-1/comments?artifact=part-1",
		"/api/v1/artifacts/{review_index_artifact_id}/text":         "/api/v1/artifacts/review-index/text",
		"/api/v1/issues/{key}/artifacts/{part_slug}/text":           "/api/v1/issues/LOOP-1/artifacts/intro.md/text",
	} {
		t.Run(template, func(t *testing.T) {
			mix, err := parseRouteMix("loop", "1 loop agent GET "+template)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkRouteMixSeed(mix, seed); err != nil {
				t.Fatal(err)
			}
			if got := mix.pick(0.5).renderLoop(seed, 0, rand.New(rand.NewPCG(3, 2))); got != want {
				t.Fatalf("request path %q, want %q", got, want)
			}
		})
	}
}

func TestLoopRouteMixIsRefusedWithoutALoopSeed(t *testing.T) {
	for hole, path := range map[string]string{
		"part_artifact_id":         "/api/v1/issues/{key}/comments?artifact={part_artifact_id}",
		"part_slug":                "/api/v1/issues/{key}/artifacts/{part_slug}/text",
		"review_page_artifact_id":  "/api/v1/artifacts/{review_page_artifact_id}/text",
		"review_index_artifact_id": "/api/v1/artifacts/{review_index_artifact_id}/text",
		"search_term":              "/api/v1/search?q={search_term}",
		"status_term":              "/api/v1/search?q={status_term}",
	} {
		t.Run(hole, func(t *testing.T) {
			mix, err := parseRouteMix("loop", "1 loop agent GET "+path)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkRouteMixSeed(mix, nil); err == nil || !strings.Contains(err.Error(), "{"+hole+"}") {
				t.Fatalf("without a loop seed: %v, want refusal naming {%s}", err, hole)
			}
			if err := checkRouteMixSeed(mix, routeLoopSeed()); err != nil {
				t.Fatal(err)
			}
		})
	}
	mix, err := loadRouteMix("routes-spec-loop-2026-11-03.txt")
	if err != nil {
		t.Fatal(err)
	}
	seed := routeLoopSeed()
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatalf("committed loop profile with all required records: %v", err)
	}
	seed.Proposals[0].ReviewPages = nil
	seed.prepare()
	if err := checkRouteMixSeed(mix, seed); err == nil || !strings.Contains(err.Error(), "{review_page_artifact_id}") {
		t.Fatalf("without review pages: %v, want refusal naming the missing record", err)
	}
}

func TestArtifactIDIsDrawnForAPartUnderALoopSeed(t *testing.T) {
	mix, err := parseRouteMix("loop", "1 pod agent GET /api/v1/artifacts/{artifact_id}/text")
	if err != nil {
		t.Fatal(err)
	}
	route := mix.pick(0.5)
	if err := checkRouteMixSeed(mix, nil); err != nil {
		t.Fatalf("issue seed should suffice for {artifact_id}: %v", err)
	}
	if got := route.render(seedIssue{ArtifactID: "issue-artifact"}, "LOOP"); got != "/api/v1/artifacts/issue-artifact/text" {
		t.Fatalf("issue request path = %q", got)
	}
	seed := routeLoopSeed()
	seed.Proposals = append([]loopSeedProposal{{Key: "LOOP-2", IDs: 100}}, seed.Proposals...)
	seed.prepare()
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(5, 11))
	for _, draw := range []float64{0, 0.5, 0.99} {
		if got := route.renderLoop(seed, seed.pick(route.need, draw), rng); got != "/api/v1/artifacts/part-1/text" {
			t.Fatalf("draw %g picked request path %q, want the proposal with a part", draw, got)
		}
	}
	seed.Proposals = seed.Proposals[:1]
	seed.prepare()
	if err := checkRouteMixSeed(mix, seed); err == nil || !strings.Contains(err.Error(), "{artifact_id}") {
		t.Fatalf("without any part: %v, want refusal naming {artifact_id}", err)
	}
}

func TestRouteNeedsOneRecordOfItsProposal(t *testing.T) {
	_, err := parseRouteMix("loop", "1 loop agent GET /api/v1/artifacts/{review_page_artifact_id}/text?part={part_artifact_id}")
	var lineErr *routeMixError
	if !errors.As(err, &lineErr) || lineErr.Line != 1 || !strings.Contains(lineErr.Reason, "different records") {
		t.Fatalf("conflicting record types: %v, want a refusal on line 1 naming the conflict", err)
	}
}

func TestAMixLineNamesAPollsSource(t *testing.T) {
	const question = "/api/v1/references/questions?kind="
	const answers = "/api/v1/agents/"
	seed := &pollsSeed{
		QmapDocBlocks:       []string{"doc-blocks-1"},
		QmapDocCopies:       []string{"doc-copy-1"},
		QmapDocPlain:        []string{"doc-plain-1"},
		QmapAsk:             []string{"ask-1"},
		QmapComment:         []string{"comment-1"},
		QmapMessage:         []string{"message-1"},
		AnswersSessionEmpty: []string{"ses-lg-0001"},
		AnswersSessionFull:  []string{"ses-lg-0000"},
	}
	for _, tc := range []struct {
		hole, template, want string
		person               bool
	}{
		{"qmap_doc_blocks", question + "artifact&id={qmap_doc_blocks}", question + "artifact&id=doc-blocks-1", true},
		{"qmap_doc_copies", question + "artifact&id={qmap_doc_copies}", question + "artifact&id=doc-copy-1", true},
		{"qmap_doc_plain", question + "artifact&id={qmap_doc_plain}", question + "artifact&id=doc-plain-1", true},
		{"qmap_ask", question + "ask&id={qmap_ask}", question + "ask&id=ask-1", true},
		{"qmap_comment", question + "comment&id={qmap_comment}", question + "comment&id=comment-1", true},
		{"qmap_message", question + "message&id={qmap_message}", question + "message&id=message-1", true},
		{"answers_session_empty", answers + "{answers_session_empty}/answers?max_chars=8000", answers + "ses-lg-0001/answers?max_chars=8000", false},
		{"answers_session_full", answers + "{answers_session_full}/answers?max_chars=8000", answers + "ses-lg-0000/answers?max_chars=8000", false},
	} {
		t.Run(tc.hole, func(t *testing.T) {
			caller := "host agent"
			if tc.person {
				caller = "browser person"
			}
			mix, err := parseRouteMix("polls", "1 "+caller+" GET "+tc.template)
			if err != nil {
				t.Fatal(err)
			}
			for _, missing := range []*pollsSeed{nil, {}} {
				if err := checkRouteMixPolls(mix, missing); err == nil || !strings.Contains(err.Error(), "{"+tc.hole+"}") {
					t.Errorf("missing poll class: %v, want refusal naming {%s}", err, tc.hole)
				}
			}
			if err := checkRouteMixPolls(mix, seed); err != nil {
				t.Fatal(err)
			}
			if err := checkRouteMixSeed(mix, routeLoopSeed()); err == nil || !strings.Contains(err.Error(), "{"+tc.hole+"}") {
				t.Errorf("wrong kind of seed: %v, want refusal naming {%s}", err, tc.hole)
			}
			route := mix.pick(0.5)
			got := route.renderPolls(seedIssue{}, "LGA", seed, rand.New(rand.NewPCG(1, 2)))
			if got != tc.want || route.Person != tc.person || !mix.usesPolls() {
				t.Errorf("request path=%q, person=%t, needs poll seed=%t; want %q, %t, true", got, route.Person, mix.usesPolls(), tc.want, tc.person)
			}
		})
	}
}
