//go:build modellive

package changeplan_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type routeLiveCase struct {
	ID      string `json:"id"`
	Words   string `json:"words"`
	Want    string `json:"want"`
	Path    string `json:"path"`
	Project string `json:"project"`
	Issue   string `json:"issue"`
}

type routeLiveChange struct {
	Lead    *string `json:"lead"`
	First   *string `json:"first"`
	Example *string `json:"example"`
	Row     *string `json:"row"`
}

type routeLiveVariant struct {
	Name   string                     `json:"name"`
	Routes map[string]routeLiveChange `json:"routes"`
}

var errRouteAsked = errors.New("route asked")

type routeLive struct {
	model   agentloop.Model
	route   agentloop.Decision
	asked   bool
	full    bool
	several float64
	later   []string
}

func (r *routeLive) Issue(_ context.Context, key string) (changeplan.Issue, bool, error) {
	return changeplan.Issue{Key: key, Project: "DEMO", Title: "Reorder the board's columns"}, true, nil
}
func (r *routeLive) Issues(context.Context, changeplan.Filter) ([]changeplan.Issue, int, error) {
	return nil, 0, nil
}
func (r *routeLive) Labels(context.Context, string) ([]string, error)          { return nil, nil }
func (r *routeLive) Closest(context.Context, string, string) ([]string, error) { return nil, nil }
func (r *routeLive) Text(context.Context, string) (string, error)              { return "", nil }
func (r *routeLive) People(context.Context) ([]changeplan.Person, bool, error) {
	return nil, true, nil
}
func (r *routeLive) Projects(context.Context) ([]string, bool, error) {
	return []string{"DEMO"}, true, nil
}
func (r *routeLive) Read(context.Context, string, url.Values) (json.RawMessage, bool, error) {
	return nil, false, nil
}
func (r *routeLive) Write(context.Context, string, string) (string, error) {
	return "", errors.New("no writing")
}
func (r *routeLive) Starts(context.Context, string) error { return nil }
func (r *routeLive) Note(context.Context, string) error   { return nil }
func (r *routeLive) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	result, err := agentloop.Decide(ctx, agentloop.DecideRequest{Model: r.model, State: state, Questions: questions, Bounds: agentloop.Bounds{Time: 120 * time.Second}})
	if err != nil {
		return nil, err
	}
	if _, held := questions["route"]; held {
		r.route, r.asked, r.several = result.Answers["route"], true, result.Answers["several"].Noul
		if !r.full {
			return nil, errRouteAsked
		}
	}
	for id, answer := range result.Answers {
		if strings.HasPrefix(id, "change:") {
			names := slices.SortedFunc(maps.Keys(answer.Probabilities), func(x, y string) int {
				return cmp.Compare(answer.Probabilities[y], answer.Probabilities[x])
			})
			said := id + "="
			for _, name := range names[:min(8, len(names))] {
				said += fmt.Sprintf(" %s %.2f;", name, answer.Probabilities[name])
			}
			r.later = append(r.later, said)
		}
	}
	return result.Answers, nil
}

func routeLiveCatalogue(t *testing.T, base goingapi.Catalogue, variant routeLiveVariant) goingapi.Catalogue {
	t.Helper()
	if len(variant.Routes) == 0 {
		return base
	}
	operations := slices.Clone(base.Operations())
	for at, operation := range operations {
		change, held := variant.Routes[operation.Name]
		if !held {
			continue
		}
		if change.Lead != nil {
			operation.Lead = *change.Lead
		}
		if change.Row != nil {
			operation.Row = *change.Row
		}
		if change.Example != nil {
			operation.Example = *change.Example
		}
		if change.First != nil {
			end := strings.Index(operation.Description, ". ")
			operation.Description = *change.First + operation.Description[end+1:]
		}
		operations[at] = operation
	}
	catalogue, err := goingapi.New(operations, base.LeftOut(), base.Definitions())
	if err != nil {
		t.Fatalf("variant %s: %v", variant.Name, err)
	}
	return catalogue
}

func TestRouteChoiceOnTheRealDecisionModel(t *testing.T) {
	tokenFile, casesFile, variantsFile, outFile := os.Getenv("LIVE_DECISION_TOKEN_FILE"), os.Getenv("LIVE_CASES"), os.Getenv("LIVE_VARIANTS"), os.Getenv("LIVE_OUT")
	if tokenFile == "" || casesFile == "" || variantsFile == "" || outFile == "" {
		t.Skip("set LIVE_DECISION_TOKEN_FILE, LIVE_CASES, LIVE_VARIANTS and LIVE_OUT")
	}
	tries, _ := strconv.Atoi(os.Getenv("LIVE_TRIES"))
	tries = max(tries, 1)
	var cases []routeLiveCase
	var variants []routeLiveVariant
	for file, into := range map[string]any{casesFile: &cases, variantsFile: &variants} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatal(err)
		}
	}
	base := realCatalogue(t)
	model := agentloop.Model{ID: "jev-latest", Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: "https://api.typesafe.ai", Token: going.FileTokenSource{Path: tokenFile}.Token}}
	const lensRun = "POST /api/v2/issues/{key}/lenses"
	const pointer = "POST /api/v2/issues/{key}/nodes/{id}/pointers"
	const issueMessage = "POST /api/v2/issues/{key}/messages"
	const agentMessage = "POST /api/v2/agents/{session_id}/messages"
	var mu sync.Mutex
	var lines []string
	var wg sync.WaitGroup
	sem := make(chan struct{}, 3)
	for _, variant := range variants {
		catalogue := routeLiveCatalogue(t, base, variant)
		for _, c := range cases {
			for try := range tries {
				wg.Add(1)
				go func() {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					run := &routeLive{model: model, full: os.Getenv("LIVE_FULL") != ""}
					page := going.Page{Path: c.Path, Project: c.Project, Issue: c.Issue}
					if page == (going.Page{}) {
						page = going.Page{Issue: "DEMO-7", Project: "DEMO"}
					}
					request := changeplan.Request{Words: c.Words, Page: page}
					chosen, err := changeplan.ChooseOperations(t.Context(), run, request, catalogue)
					line := map[string]any{"variant": variant.Name, "case": c.ID, "try": try, "several": run.several}
					if run.full {
						slices.Sort(run.later)
						line["chosen"], line["later"] = chosen, run.later
						if err != nil {
							line["full_error"] = err.Error()
						}
					}
					if !run.asked {
						line["error"] = errors.Join(err).Error()
					} else {
						p := run.route.Probabilities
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
						line["choice"], line["want"], line["p_want"] = run.route.Choice, c.Want, p[c.Want]
						line["p_lens_run"], line["p_pointer"] = p[lensRun], p[pointer]
						line["p_issue_message"], line["p_agent_message"] = p[issueMessage], p[agentMessage]
						line["top"] = ranked[:min(3, len(ranked))]
						line["p_top"] = []float64{}
						for _, name := range ranked[:min(3, len(ranked))] {
							line["p_top"] = append(line["p_top"].([]float64), p[name])
						}
					}
					raw, _ := json.Marshal(line)
					mu.Lock()
					lines = append(lines, string(raw))
					mu.Unlock()
				}()
			}
		}
	}
	wg.Wait()
	slices.Sort(lines)
	if err := os.WriteFile(outFile, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
