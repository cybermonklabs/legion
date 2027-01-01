package main

import (
	"encoding/json"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRouteMixRendersEachPlaceholder(t *testing.T) {
	mix, err := parseRouteMix("seed", `# comment

5 browser person GET /api/v2/issues/{key}
1 browser person GET /api/v1/issues?project={project}
2 pod agent GET /api/v2/artifacts/{artifact_id}?include=text
3 cli agent GET /api/v2/references?to={key_ref}`)
	if err != nil {
		t.Fatal(err)
	}
	issue := seedIssue{Key: "LGA-7", ArtifactID: "artifact-1"}
	want := map[string]struct {
		path   string
		person bool
	}{
		"browser GET /api/v2/issues/{key}":                     {"/api/v2/issues/LGA-7", true},
		"browser GET /api/v1/issues?project={project}":         {"/api/v1/issues?project=LGB", true},
		"pod GET /api/v2/artifacts/{artifact_id}?include=text": {"/api/v2/artifacts/artifact-1?include=text", false},
		"cli GET /api/v2/references?to={key_ref}":              {"/api/v2/references?to=dispatch%3A%2F%2FLGA-7", false},
	}
	for _, route := range mix.Routes {
		path := route.render(issue, "LGB", rand.New(rand.NewPCG(1, 2)), "")
		expected, found := want[route.Name]
		if !found || path != expected.path || (route.Identity == identityPerson) != expected.person {
			t.Errorf("%s: observed request %q with person=%t, want %+v", route.Name, path, route.Identity == identityPerson, expected)
		}
		delete(want, route.Name)
	}
	if len(want) != 0 {
		t.Errorf("routes never rendered %v", want)
	}
}

func TestRouteMixRefusalsNameTheirLine(t *testing.T) {
	for name, line := range map[string]string{
		"write":               "1 cli agent POST /api/v2/issues/{key}/comments",
		"unknown option":      "1 cli agent GET-IF /api/v2/projects tree",
		"extra option":        "1 cli agent GET-IF /api/v2/projects trees trees",
		"unknown placeholder": "1 cli agent GET /api/v2/issues/{issue}",
		"missing field":       "1 cli agent GET",
		"zero weight":         "0 cli agent GET /api/v2/projects",
		"negative weight":     "-2 cli agent GET /api/v2/projects",
		"unknown identity":    "1 cli robot GET /api/v2/projects",
		"later page of what":  "1 cli agent GET /api/v2/projects?limit=200&offset={later_page}",
		"later page's limit":  "1 cli agent GET /api/v2/issues/{key}/comments?offset={later_page}",
	} {
		t.Run(name, func(t *testing.T) {
			const source = "custom-routes.txt"
			_, err := parseRouteMix(source, "# header\n1 other agent GET /api/v2/projects\n"+line+"\n2 cli agent GET /api/v2/agents\n")
			var lineErr *routeMixError
			if !errors.As(err, &lineErr) || lineErr.Source != source || lineErr.Line != 3 {
				t.Fatalf("refused %q with %v, want %s line 3", line, err, source)
			}
		})
	}
}

func TestARunOfTheLoopSeedAloneIsNotRefusedForTheMixItDoesNotSend(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LOADTEST_ROOT", dir)
	seed, err := json.Marshal(routeLoopSeed())
	if err != nil {
		t.Fatal(err)
	}
	loopSeedFile, token := filepath.Join(dir, "loopseed.seed.json"), filepath.Join(dir, "token")
	if err := errors.Join(os.WriteFile(loopSeedFile, seed, 0o600), os.WriteFile(token, []byte("fixture-token"), 0o600)); err != nil {
		t.Fatal(err)
	}
	const unreached = "http://127.0.0.1:1"
	err = runLoad([]string{"-allow-foreign", "-url", unreached, "-listener", unreached, "-nats", "nats://127.0.0.1:1", "-nats-mon", unreached,
		"-pprof", unreached, "-pg", "postgres://postgres@127.0.0.1:1/dispatch", "-token-file", token, "-listener-token-file", token,
		"-loop-seed", loopSeedFile, "-event-mix", "comment=1", "-events", "1", "-requests", "0", "-sessions", "1", "-live-stale", "-1",
		"-out", filepath.Join(dir, "step")})
	if err == nil || !strings.Contains(err.Error(), "-live-stale must be 0 to -live") {
		t.Errorf("the run ended with %v, want it past its seed and its mix, at the -live-stale that the test broke", err)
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
		path := route.render(seedIssue{Key: "LGA-1", ArtifactID: "artifact-1"}, "LGA", rand.New(rand.NewPCG(1, 2)), "")
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "{}") {
			t.Errorf("%s sends an unresolved request path %q", route.Name, path)
		}
	}
}

const specLoopRouteFixture = "routes-spec-loop-2026-11-03.txt"

func TestSpecLoopRouteMixParses(t *testing.T) {
	mix, err := loadRouteMix(specLoopRouteFixture)
	if err != nil {
		t.Fatal(err)
	}
	seed := routeLoopSeed()
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"GET /api/v2/issues/{key}/comments?limit=200":                             137,
		"GET /api/v2/search-results?q={search_term}&project={project}":            137,
		"GET /api/v2/search-results?q={status_term}&project={project}":            136,
		"GET /api/v2/artifacts/{review_page_artifact_id}?include=text":            240,
		"GET /api/v2/issues/{key}/comments?artifact={part_artifact_id}&limit=200": 210,
		"GET /api/v2/artifacts/{review_index_artifact_id}?include=text":           100,
		"GET /api/v2/issues/{key}/artifacts?slug={part_slug}&include=text":        30,
	}
	const draws = 990
	counts := make(map[string]int, len(want))
	for i := range draws {
		route := mix.pick((float64(i) + 0.5) / draws)
		if route.Caller != "loop" || route.Identity != identityAgent {
			t.Fatalf("route %s did not select the loop driver's agent identity", route.Name)
		}
		counts["GET "+route.Template]++
	}
	if !maps.Equal(counts, want) {
		t.Fatalf("observed route draws %v, want D1's shares %v", counts, want)
	}
}

func routeLoopSeed() *loopSeed {
	seed := &loopSeed{
		Project:     "LOOP",
		SearchTerms: []string{"alpha beta", "beta", "gamma"},
		StatusTerms: []string{"resolved", "needs review"},
		Proposals: []loopSeedProposal{{
			Key:         "LOOP-1",
			IDs:         3,
			Parts:       []loopSeedPart{{ArtifactID: "part-1", Slug: "intro.md"}, {ArtifactID: "part-2", Slug: "details.md"}},
			ReviewPages: []loopSeedPage{{ArtifactID: "review-page"}, {ArtifactID: "review-page-2"}},
			ReviewIndex: "review-index",
		}},
	}
	seed.prepare()
	return seed
}

func TestLoopRouteMixRendersEachPlaceholder(t *testing.T) {
	seed := routeLoopSeed()
	mix, err := loadRouteMix(specLoopRouteFixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"/api/v2/issues/{key}/comments?limit=200":                             {"/api/v2/issues/LOOP-1/comments?limit=200"},
		"/api/v2/search-results?q={search_term}&project={project}":            {"/api/v2/search-results?q=alpha+beta&project=LOOP", "/api/v2/search-results?q=beta&project=LOOP", "/api/v2/search-results?q=gamma&project=LOOP"},
		"/api/v2/search-results?q={status_term}&project={project}":            {"/api/v2/search-results?q=resolved&project=LOOP", "/api/v2/search-results?q=needs+review&project=LOOP"},
		"/api/v2/artifacts/{review_page_artifact_id}?include=text":            {"/api/v2/artifacts/review-page?include=text", "/api/v2/artifacts/review-page-2?include=text"},
		"/api/v2/issues/{key}/comments?artifact={part_artifact_id}&limit=200": {"/api/v2/issues/LOOP-1/comments?artifact=part-1&limit=200", "/api/v2/issues/LOOP-1/comments?artifact=part-2&limit=200"},
		"/api/v2/artifacts/{review_index_artifact_id}?include=text":           {"/api/v2/artifacts/review-index?include=text"},
		"/api/v2/issues/{key}/artifacts?slug={part_slug}&include=text":        {"/api/v2/issues/LOOP-1/artifacts?slug=intro.md&include=text", "/api/v2/issues/LOOP-1/artifacts?slug=details.md&include=text"},
	}
	for _, route := range mix.Routes {
		expected, found := want[route.Template]
		if !found {
			t.Fatalf("unexpected loop template %q", route.Template)
		}
		delete(want, route.Template)
		t.Run(route.Template, func(t *testing.T) {
			seen := make(map[string]bool, len(expected))
			for _, path := range expected {
				seen[path] = false
			}
			rng := rand.New(rand.NewPCG(3, 2))
			for range 64 {
				path := route.renderLoop(seed, 0, rng, "")
				if _, found := seen[path]; !found {
					t.Fatalf("request path %q, want one of %q", path, expected)
				}
				seen[path] = true
			}
			for path, reached := range seen {
				if !reached {
					t.Errorf("no draw reached %q", path)
				}
			}
		})
	}
	if len(want) != 0 {
		t.Errorf("missing loop templates: %v", want)
	}
}

func TestLoopRouteMixIsRefusedWithoutALoopSeed(t *testing.T) {
	for hole, path := range map[string]string{
		"part_artifact_id":         "/api/v2/issues/{key}/comments?artifact={part_artifact_id}&limit=200",
		"part_slug":                "/api/v2/issues/{key}/artifacts?slug={part_slug}&include=text",
		"review_page_artifact_id":  "/api/v2/artifacts/{review_page_artifact_id}?include=text",
		"review_index_artifact_id": "/api/v2/artifacts/{review_index_artifact_id}?include=text",
		"search_term":              "/api/v2/search-results?q={search_term}",
		"status_term":              "/api/v2/search-results?q={status_term}",
	} {
		t.Run(hole, func(t *testing.T) {
			mix, err := parseRouteMix("loop", "1 loop agent GET "+path)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkRouteMixSeed(mix, nil); err == nil || !strings.Contains(err.Error(), "{"+hole+"}") || !strings.Contains(err.Error(), "-loop-seed") {
				t.Fatalf("without a loop seed: %v, want refusal naming {%s} and -loop-seed", err, hole)
			}
			if err := checkRouteMixSeed(mix, routeLoopSeed()); err != nil {
				t.Fatal(err)
			}
		})
	}
	mix, err := loadRouteMix(specLoopRouteFixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkRouteMixSeed(mix, nil); err == nil || !strings.Contains(err.Error(), "{search_term}") || !strings.Contains(err.Error(), "-loop-seed") {
		t.Fatalf("committed loop mix without a seed: %v, want refusal naming {search_term} and -loop-seed", err)
	}
	seed := routeLoopSeed()
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatalf("committed loop profile with all required records: %v", err)
	}
	seed.Proposals[0].ReviewPages = nil
	seed.prepare()
	if err := checkRouteMixSeed(mix, seed); err == nil || !strings.Contains(err.Error(), "{review_page_artifact_id}") || !strings.Contains(err.Error(), "a review page") {
		t.Fatalf("without review pages: %v, want refusal naming the placeholder and missing record", err)
	}
}

func TestArtifactIDIsDrawnForAPartUnderALoopSeed(t *testing.T) {
	mix, err := parseRouteMix("loop", "1 pod agent GET /api/v2/artifacts/{artifact_id}?include=text")
	if err != nil {
		t.Fatal(err)
	}
	route := mix.pick(0.5)
	if err := checkRouteMixSeed(mix, nil); err != nil {
		t.Fatalf("issue seed should suffice for {artifact_id}: %v", err)
	}
	if got := route.render(seedIssue{ArtifactID: "issue-artifact"}, "LOOP", rand.New(rand.NewPCG(1, 2)), ""); got != "/api/v2/artifacts/issue-artifact?include=text" {
		t.Fatalf("issue request path = %q", got)
	}
	seed := routeLoopSeed()
	seed.Proposals[0].Parts = seed.Proposals[0].Parts[:1]
	seed.Proposals = append([]loopSeedProposal{{Key: "LOOP-2", IDs: 100}}, seed.Proposals...)
	seed.prepare()
	if err := checkRouteMixSeed(mix, seed); err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(5, 11))
	for _, draw := range []float64{0, 0.5, 0.99} {
		if got := route.renderLoop(seed, seed.pick(route.need, draw), rng, ""); got != "/api/v2/artifacts/part-1?include=text" {
			t.Fatalf("draw %g picked request path %q, want the proposal with a part", draw, got)
		}
	}
	seed.Proposals = seed.Proposals[:1]
	seed.prepare()
	if err := checkRouteMixSeed(mix, seed); err == nil || !strings.Contains(err.Error(), "{artifact_id}") || !strings.Contains(err.Error(), "a part document") {
		t.Fatalf("without any part: %v, want refusal naming {artifact_id} and the missing part document", err)
	}
}

func TestRouteNeedsOneRecordOfItsProposal(t *testing.T) {
	_, err := parseRouteMix("loop", "1 loop agent GET /api/v2/artifacts/{review_page_artifact_id}?include=text&part={part_artifact_id}")
	var lineErr *routeMixError
	if !errors.As(err, &lineErr) || lineErr.Line != 1 || !strings.Contains(lineErr.Reason, "different records") {
		t.Fatalf("conflicting record types: %v, want a refusal on line 1 naming the conflict", err)
	}
}

func TestAMixLineNamesAPollsSource(t *testing.T) {
	const question = "/api/v2/asks?source="
	const answers = "/api/v2/agents/"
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
		{"qmap_doc_blocks", question + "artifact:{qmap_doc_blocks}", question + "artifact:doc-blocks-1", true},
		{"qmap_doc_copies", question + "artifact:{qmap_doc_copies}", question + "artifact:doc-copy-1", true},
		{"qmap_doc_plain", question + "artifact:{qmap_doc_plain}", question + "artifact:doc-plain-1", true},
		{"qmap_ask", question + "ask:{qmap_ask}", question + "ask:ask-1", true},
		{"qmap_comment", question + "comment:{qmap_comment}", question + "comment:comment-1", true},
		{"qmap_message", question + "message:{qmap_message}", question + "message:message-1", true},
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
			got := route.renderPolls(seedIssue{}, "LGA", seed, rand.New(rand.NewPCG(1, 2)), "")
			if got != tc.want || (route.Identity == identityPerson) != tc.person || !mix.usesPolls() {
				t.Errorf("request path=%q, person=%t, needs poll seed=%t; want %q, %t, true", got, route.Identity == identityPerson, mix.usesPolls(), tc.want, tc.person)
			}
		})
	}
}

func TestRouteMixKeepsConditionalAndTreeModes(t *testing.T) {
	t.Parallel()
	mix, err := parseRouteMix("test", "1 browser person GET-IF /api/v2/issues/{key}/events trees\n1 browser person GET /api/v2/issues/{key}/events trees")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"browser GET-IF /api/v2/issues/{key}/events", "browser GET /api/v2/issues/{key}/events"} {
		rt := mix.Routes[i]
		if rt.Name != want || !rt.Trees || rt.Conditional != (i == 0) {
			t.Errorf("route %+v, want %s with trees and conditional=%t", rt, want, i == 0)
		}
	}
	if _, err := parseRouteMix("test", "1 browser person GET-IF /api/v2/issues/{key}/events\n1 browser person GET-IF /api/v2/issues/{key}/events trees"); err == nil {
		t.Fatal("one route name with different tree headers is accepted twice")
	}
}
