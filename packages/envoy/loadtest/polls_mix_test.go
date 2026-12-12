package main

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"
)

// pollsRouteMixName is the committed route mix of the two polls at ten times production's mean
// rates: GET /api/v1/references/questions at 641.7/s and GET /api/v1/agents/{session_id}/answers
// at 374.1/s.
const pollsRouteMixName = "routes-polls.txt"

func pollsTestSeedFixture(t *testing.T) *pollsSeed {
	t.Helper()
	fixture := pollsSeed{
		QmapDocBlocks:       []string{"11111111-1111-4111-8111-111111111111", "11111111-1111-4111-8111-111111111112"},
		QmapDocCopies:       []string{"22222222-2222-4222-8222-222222222221"},
		QmapDocPlain:        []string{"33333333-3333-4333-8333-333333333331"},
		QmapAsk:             []string{"44444444-4444-4444-8444-444444444441"},
		QmapComment:         []string{"55555555-5555-4555-8555-555555555551"},
		QmapMessage:         []string{"66666666-6666-4666-8666-666666666661"},
		AnswersSessionEmpty: []string{"ses-lg-0001"},
		AnswersSessionFull:  []string{"ses-lg-0000"},
	}
	// The page key as seed-polls writes it: a real id for every synthetic id of the embedded page
	// graph, the issue's key for the issue, and the session the page's writes went as.
	graph, err := parsePageGraph(pageGraphJSON)
	if err != nil {
		t.Fatalf("parsePageGraph: %v", err)
	}
	fixture.Page = &pollsPageSeed{GraphSHA256: sha256Hex(pageGraphJSON), Project: graph.Project.Key, IssueKey: "CORE-1", Writer: pollsPageWriter, IDs: map[string]string{}}
	for i, id := range graph.syntheticIDs() {
		fixture.Page.IDs[id] = fmt.Sprintf("77777777-7777-4777-8777-%012d", i)
	}
	fixture.Page.IDs[graph.Issue.ID] = fixture.Page.IssueKey
	path := filepath.Join(t.TempDir(), "polls-seed.json")
	writeFixtureJSON(t, path, fixture)
	ps, err := readPollsSeed(path)
	if err != nil {
		t.Fatalf("readPollsSeed: %v", err)
	}
	if err := ps.Page.check(graph, pageGraphJSON); err != nil {
		t.Fatalf("the fixture's page key: %v", err)
	}
	return ps
}

// TestThePollsMixDrivesBothPollsAtTenTimesTheirRates is the inventory of the polls load: every line
// of routes-polls.txt parses; each poll route's weights sum to ten times its baseline rate within
// 0.1/s; every question-map source kind and answers window class has a line; every placeholder
// renders from a polls-seed.json fixture; and an unknown placeholder is refused.
func TestThePollsMixDrivesBothPollsAtTenTimesTheirRates(t *testing.T) {
	mix, err := loadRouteMix(pollsRouteMixName)
	if err != nil {
		t.Fatalf("load %s: %v", pollsRouteMixName, err)
	}

	const (
		wantQuestionMapRate = 641.7
		wantAnswersRate     = 374.1
		tolerance           = 0.1
	)

	var qmapRate, answersRate float64
	seenClasses := map[string]bool{}
	for _, rt := range mix.Routes {
		switch {
		case strings.HasPrefix(rt.Template, "/api/v1/references/questions?"):
			qmapRate += rt.Weight
			if !rt.Person {
				t.Errorf("%s uses agent identity, want person", rt.Name)
			}
		case strings.HasPrefix(rt.Template, "/api/v1/agents/") && strings.Contains(rt.Template, "/answers"):
			answersRate += rt.Weight
			if rt.Person {
				t.Errorf("%s uses person identity, want agent", rt.Name)
			}
			if !strings.Contains(rt.Template, "max_chars=8000") {
				t.Errorf("%s does not send max_chars=8000", rt.Name)
			}
			if strings.Contains(rt.Template, "since=") {
				t.Errorf("%s sets since=, want the server default", rt.Name)
			}
		default:
			t.Errorf("unexpected route in %s: %s", pollsRouteMixName, rt.Name)
		}
		for _, hole := range rt.holes {
			seenClasses[hole] = true
		}
	}

	if math.Abs(qmapRate-wantQuestionMapRate) > tolerance {
		t.Errorf("question map weight sum = %.3f/s, want %.1f/s (±%.1f)", qmapRate, wantQuestionMapRate, tolerance)
	}
	if math.Abs(answersRate-wantAnswersRate) > tolerance {
		t.Errorf("answers poll weight sum = %.3f/s, want %.1f/s (±%.1f)", answersRate, wantAnswersRate, tolerance)
	}

	wantClasses := []string{
		"qmap_doc_blocks",
		"qmap_doc_copies",
		"qmap_doc_plain",
		"qmap_ask",
		"qmap_comment",
		"qmap_message",
		"answers_session_empty",
		"answers_session_full",
	}
	for _, class := range wantClasses {
		if !seenClasses[class] {
			t.Errorf("%s has no line using {%s}", pollsRouteMixName, class)
		}
	}

	ps := pollsTestSeedFixture(t)
	if err := checkRouteMixPolls(mix, ps); err != nil {
		t.Fatalf("checkRouteMixPolls with complete fixture: %v", err)
	}
	rng := rand.New(rand.NewPCG(7292, 1))
	is := seedIssue{Key: "LGA-1", ArtifactID: "00000000-0000-4000-8000-000000000001"}
	for _, rt := range mix.Routes {
		path := rt.renderPolls(is, "LGA", ps, rng)
		if strings.ContainsAny(path, "{}") {
			t.Errorf("%s left a placeholder in %q", rt.Name, path)
		}
		if strings.HasSuffix(path, "id=") || strings.Contains(path, "/agents//answers") {
			t.Errorf("%s rendered an empty id in %q", rt.Name, path)
		}
	}

	// Missing polls-seed.json is refused.
	if err := checkRouteMixPolls(mix, nil); err == nil || !strings.Contains(err.Error(), "polls-seed.json") {
		t.Fatalf("checkRouteMixPolls(mix, nil) = %v, want refusal naming polls-seed.json", err)
	}

	// An unknown placeholder is refused with its line number.
	_, err = parseRouteMix("test", "1 browser person GET /api/v1/references/questions?kind=artifact&id={qmap_unknown}")
	var lineErr *routeMixError
	if !errors.As(err, &lineErr) || lineErr.Line != 1 || !strings.Contains(lineErr.Reason, "unknown placeholder") {
		t.Fatalf("unknown placeholder refusal = %v, want routeMixError on line 1 naming unknown placeholder", err)
	}
}
