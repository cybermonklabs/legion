package main

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type pollFixtureTransport func(*http.Request) (*http.Response, error)

func (f pollFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func readPollFixture(t *testing.T) *pollsSeed {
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
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "polls-seed.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ps, err := readPollsSeed(path)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

func TestThePollsMixDrivesBothPollsAtTenTimesTheirRates(t *testing.T) {
	mix, err := loadRouteMix("routes-polls.txt")
	if err != nil {
		t.Fatal(err)
	}
	ps := readPollFixture(t)
	if err := checkRouteMixPolls(mix, ps); err != nil {
		t.Fatal(err)
	}
	if err := checkRouteMixPolls(mix, nil); err == nil || !strings.Contains(err.Error(), "polls-seed.json") {
		t.Fatalf("missing seed: %v, want refusal naming polls-seed.json", err)
	}
	_, err = parseRouteMix("fixture", "1 browser person GET /api/v1/references/questions?kind=artifact&id={qmap_unknown}")
	var lineErr *routeMixError
	if !errors.As(err, &lineErr) || lineErr.Line != 1 || !strings.Contains(lineErr.Reason, "unknown placeholder") {
		t.Fatalf("unknown placeholder: %v, want refusal on line 1", err)
	}

	classByID := map[string]string{
		"11111111-1111-4111-8111-111111111111": "artifact with blocks",
		"11111111-1111-4111-8111-111111111112": "artifact with blocks",
		"22222222-2222-4222-8222-222222222221": "artifact copy",
		"33333333-3333-4333-8333-333333333331": "artifact plain",
		"44444444-4444-4444-8444-444444444441": "ask",
		"55555555-5555-4555-8555-555555555551": "comment",
		"66666666-6666-4666-8666-666666666661": "message",
	}
	seen := make(map[string]bool)
	var questionRate, answerRate, cursorRate float64
	for _, rt := range mix.Routes {
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			var class string
			var count int
			client := &api{base: "http://dispatch.example", token: "fixture", client: &http.Client{Transport: pollFixtureTransport(func(req *http.Request) (*http.Response, error) {
				mu.Lock()
				defer mu.Unlock()
				count++
				var got string
				person, bearer := req.Header.Get("X-Dispatch-User"), req.Header.Get("Authorization")
				query := req.URL.Query()
				switch req.URL.Path {
				case "/api/v1/references/questions":
					got = classByID[query.Get("id")]
					kind, _, _ := strings.Cut(got, " ")
					if got == "" || query.Get("kind") != kind || !strings.HasPrefix(person, "person-") || bearer != "" {
						t.Errorf("question-map poll %s has class %q, person %q, bearer present %t", req.URL, got, person, bearer != "")
					}
				case "/api/v1/agents/ses-lg-0000/answers", "/api/v1/agents/ses-lg-0001/answers":
					got = "empty answers"
					if req.URL.Path == "/api/v1/agents/ses-lg-0000/answers" {
						got = "full answers"
					}
					switch {
					case !query.Has("max_chars"):
						got += " with a cursor"
					case query.Get("max_chars") != "8000":
						t.Errorf("answers poll %s sent a page limit other than 8000", req.URL)
					}
					if query.Has("since") || person != "" || bearer != "Bearer fixture" {
						t.Errorf("answers poll %s did not send the default window and agent identity", req.URL)
					}
				default:
					t.Errorf("unexpected poll route %s", req.URL)
				}
				if req.Method != "GET" || req.Header.Get("If-None-Match") != "" || (count > 1 && class != got) {
					t.Errorf("poll %s %s switched class from %q to %q or sent a conditional request", req.Method, req.URL, class, got)
				}
				class = got
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})}}
			start := time.Now()
			st := step{start: start, winStart: start, winEnd: start.Add(time.Second)}
			pop := population{routes: routeMix{Routes: []route{rt}, total: rt.Weight}, polls: ps, requests: 50, active: 1,
				sf: seedFile{Projects: []string{"LGA"}, Issues: []seedIssue{{Key: "LGA-1"}}}}
			_, done := st.runRequests(t.Context(), client, &pop)
			<-done
			if count == 0 || class == "" {
				t.Fatalf("route %s sent no recognized request", rt.Name)
			}
			seen[class] = true
			switch {
			case strings.HasSuffix(class, "with a cursor"):
				cursorRate += rt.Weight
				answerRate += rt.Weight
			case strings.Contains(class, "answers"):
				answerRate += rt.Weight
			default:
				questionRate += rt.Weight
			}
		})
	}
	for _, want := range []string{"artifact with blocks", "artifact copy", "artifact plain", "ask", "comment", "message", "empty answers", "full answers", "empty answers with a cursor", "full answers with a cursor"} {
		if !seen[want] {
			t.Errorf("polls never sent the %q class", want)
		}
	}
	if math.Abs(questionRate-641.7) > 0.1 || math.Abs(answerRate-374.1) > 0.1 || math.Abs(cursorRate-37.41) > 0.01 {
		t.Errorf("question-map, answers and cursor answers configured rates = %.3f/s, %.3f/s and %.3f/s, want 641.7/s, 374.1/s and 37.41/s", questionRate, answerRate, cursorRate)
	}
}
