//go:build modellive

package changeplan_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

type pathLiveCase struct {
	ID       string `json:"id"`
	Route    string `json:"route"`
	Words    string `json:"words"`
	Fixture  string `json:"fixture"`
	Question string `json:"question"`
	Want     string `json:"want"`
}

type pathLive struct {
	model    agentloop.Model
	lenses   string
	question string
	mu       sync.Mutex
	asked    []map[string]any
}

func (r *pathLive) Issue(_ context.Context, key string) (changeplan.Issue, bool, error) {
	return changeplan.Issue{Key: key, Project: "DEMO", Title: "Reorder the board's columns", Status: "in_progress"}, true, nil
}
func (r *pathLive) Issues(context.Context, changeplan.Filter) ([]changeplan.Issue, int, error) {
	return nil, 0, nil
}
func (r *pathLive) Labels(context.Context, string) ([]string, error)          { return nil, nil }
func (r *pathLive) Closest(context.Context, string, string) ([]string, error) { return nil, nil }
func (r *pathLive) Text(context.Context, string) (string, error)              { return "", nil }
func (r *pathLive) People(context.Context) ([]changeplan.Person, bool, error) {
	return nil, true, nil
}
func (r *pathLive) Projects(context.Context) ([]string, bool, error) {
	return []string{"DEMO"}, true, nil
}
func (r *pathLive) Read(_ context.Context, path string, query url.Values) (json.RawMessage, bool, error) {
	if path == "/api/v2/lenses" && query.Get("on") == "dispatch://DEMO-7" {
		return json.RawMessage(r.lenses), true, nil
	}
	return nil, false, nil
}
func (r *pathLive) Write(context.Context, string, string) (string, error) {
	return `{"text":"A person who cannot edit the board can still reorder its columns.","heading":"The saved column order is lost on a reload","early_warning":"Columns jump back","prevention":"Save the order on each drop"}`, nil
}
func (r *pathLive) Starts(context.Context, string) error { return nil }
func (r *pathLive) Note(context.Context, string) error   { return nil }
func (r *pathLive) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	result, err := agentloop.Decide(ctx, agentloop.DecideRequest{Model: r.model, State: state, Questions: questions, Bounds: agentloop.Bounds{Time: 120 * time.Second}})
	if err != nil {
		return nil, err
	}
	if question, held := questions[r.question]; held {
		r.mu.Lock()
		r.asked = append(r.asked, map[string]any{"criteria": json.RawMessage(question.Criteria), "decision": result.Answers[r.question], "state": json.RawMessage(state)})
		r.mu.Unlock()
	}
	return result.Answers, nil
}

func TestPathChoiceOnTheRealDecisionModel(t *testing.T) {
	tokenFile, casesFile, outFile := os.Getenv("LIVE_DECISION_TOKEN_FILE"), os.Getenv("LIVE_PATH_CASES"), os.Getenv("LIVE_OUT")
	if tokenFile == "" || casesFile == "" || outFile == "" {
		t.Skip("set LIVE_DECISION_TOKEN_FILE, LIVE_PATH_CASES and LIVE_OUT")
	}
	tries, _ := strconv.Atoi(os.Getenv("LIVE_TRIES"))
	tries = max(tries, 1)
	raw, err := os.ReadFile(casesFile)
	if err != nil {
		t.Fatal(err)
	}
	var cases []pathLiveCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	catalogue := realCatalogue(t)
	model := agentloop.Model{ID: "jev-latest", Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: "https://api.typesafe.ai", Token: going.FileTokenSource{Path: tokenFile}.Token}}
	var mu sync.Mutex
	var lines []string
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for _, c := range cases {
		fixture, err := os.ReadFile(c.Fixture)
		if err != nil {
			t.Fatal(err)
		}
		for try := range tries {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				run := &pathLive{model: model, lenses: string(fixture), question: c.Question}
				request := changeplan.Request{Words: c.Words, Page: going.Page{Issue: "DEMO-7", Project: "DEMO"}}
				said, err := changeplan.FillLiveForTest(t.Context(), run, catalogue, c.Route, request)
				line := map[string]any{"case": c.ID, "try": try, "said": said, "want": c.Want}
				if err != nil {
					line["error"] = errors.Join(err).Error()
				}
				if len(run.asked) > 0 {
					decision, _ := run.asked[0]["decision"].(agentloop.Decision)
					p := decision.Probabilities
					ranked := slices.SortedFunc(func(yield func(string) bool) {
						for name := range p {
							if !yield(name) {
								return
							}
						}
					}, func(a, b string) int {
						switch {
						case p[a] > p[b]:
							return -1
						case p[a] < p[b]:
							return 1
						}
						return strings.Compare(a, b)
					})
					line["choice"], line["p_want"], line["confidence"] = decision.Choice, p[c.Want], decision.Confidence
					var top []string
					for _, name := range ranked[:min(3, len(ranked))] {
						top = append(top, name+" "+strconv.FormatFloat(p[name], 'f', 2, 64))
					}
					line["top"] = top
					if try == 0 {
						line["criteria"] = run.asked[0]["criteria"]
					}
				}
				encoded, _ := json.Marshal(line)
				mu.Lock()
				lines = append(lines, string(encoded))
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	slices.Sort(lines)
	if err := os.WriteFile(outFile, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
