//go:build modellive

package changeplan_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var (
	issuePathLive     = regexp.MustCompile(`^/api/v2/issues/([A-Z]+-[0-9]+)$`)
	documentsPathLive = regexp.MustCompile(`^/api/v2/issues/([A-Z]+-[0-9]+)/artifacts$`)
	documentPathLive  = regexp.MustCompile(`^/api/v2/artifacts/([^/]+)$`)
	keyLive           = regexp.MustCompile(`\b[A-Z]+-[0-9]+\b`)
	rolesLive         = []string{"architect", "planner", "tester", "reviewer", "maintainer"}
	kindsLive         = []string{"spec", "plan", "notes", "design"}
)

const documentLive = "# Export\n\n## Summary\n\nThe export writes every open issue of a project to one file.\n\n" +
	"## Schedule\n\nThe export runs every week, on Monday at 02:00.\n\n## Retries\n\nA failed export is tried again three times, " +
	"an hour apart.\n\n## Rollout\n\nThe rollout starts on March 1, project by project.\n\n## Cache\n\nThe cache is shared by every region.\n"

type lostLive struct {
	words     string
	keys      []string
	decider   agentloop.Model
	writer    *changeplan.Writer
	mu        sync.Mutex
	notes     []string
	reads     []string
	lost      float64
	judged    bool
	lostMS    int64
	lostState string
	choices   []string
	dists     []map[string]any
	quoteMS   int64
	documents []map[string]string
	quote     string
	decided   []string
	asked     map[string]any
}

func (l *lostLive) Issue(_ context.Context, key string) (changeplan.Issue, bool, error) {
	project, _, _ := strings.Cut(key, "-")
	return changeplan.Issue{Key: key, Project: project, Title: "Export the board to one file"}, true, nil
}
func (l *lostLive) Issues(context.Context, changeplan.Filter) ([]changeplan.Issue, int, error) {
	return nil, 0, nil
}
func (l *lostLive) Labels(context.Context, string) ([]string, error) {
	return []string{"bug", "urgent", "export", "platform", "legion"}, nil
}
func (l *lostLive) Closest(context.Context, string, string) ([]string, error) { return nil, nil }
func (l *lostLive) Text(context.Context, string) (string, error)              { return documentLive, nil }
func (l *lostLive) People(context.Context) ([]changeplan.Person, bool, error) {
	return []changeplan.Person{{Email: "sam@example.com", Name: "Sam"}, {Email: "dana@example.com", Name: "Dana"}, {Email: "ana@example.com", Name: "Ana"}}, true, nil
}
func (l *lostLive) Projects(context.Context) ([]string, bool, error) {
	return []string{"DEMO", "OPS"}, true, nil
}
func (l *lostLive) Read(_ context.Context, path string, query url.Values) (json.RawMessage, bool, error) {
	l.mu.Lock()
	l.reads = append(l.reads, path+"?"+query.Encode())
	l.mu.Unlock()
	if match := issuePathLive.FindStringSubmatch(path); match != nil {
		project, _, _ := strings.Cut(match[1], "-")
		raw, _ := json.Marshal(map[string]any{"key": match[1], "project": project, "title": "Export the board to one file", "status": "in_progress"})
		return raw, true, nil
	}
	if match := documentsPathLive.FindStringSubmatch(path); match != nil {
		var items []map[string]any
		for at, kind := range kindsLive {
			items = append(items, map[string]any{"id": fmt.Sprintf("7d3c1a52-5a4e-4f0e-9a51-2b1f0c6e9d1%d", at), "slug": kind, "kind": kind,
				"title": strings.ToUpper(kind[:1]) + kind[1:], "issue_key": match[1]})
		}
		raw, _ := json.Marshal(map[string]any{"items": items, "total": len(items)})
		return raw, true, nil
	}
	if match := documentPathLive.FindStringSubmatch(path); match != nil {
		raw, _ := json.Marshal(map[string]any{"id": match[1], "markdown": documentLive, "version": 3, "token": "t"})
		return raw, true, nil
	}
	if path == "/api/v2/agents" {
		var items []map[string]any
		for _, key := range l.keys {
			roles := slices.DeleteFunc(slices.Clone(rolesLive), func(role string) bool { return !strings.Contains(l.words, role) })
			if len(roles) == 0 {
				roles = []string{"worker"}
			}
			for _, role := range roles {
				id := "session-" + role + "-" + strings.ToLower(key)
				items = append(items, map[string]any{"session_id": id, "title": "the " + role + " of " + key, "name": "the " + role + " of " + key, "role": role, "issue_key": key, "issue": key, "state": "live"})
			}
		}
		for _, alone := range [][2]string{{"session-maint-02", "session-maint-02"}, {"session-oncall", "the on-call agent"}, {"session-security", "the security agent"}, {"session-payments", "the payments session"}} {
			items = append(items, map[string]any{"session_id": alone[0], "title": alone[1], "name": alone[1], "role": "agent", "state": "live"})
		}
		raw, _ := json.Marshal(map[string]any{"items": items, "total": len(items)})
		return raw, true, nil
	}
	return nil, false, nil
}
func (l *lostLive) Write(ctx context.Context, system, input string) (string, error) {
	started := time.Now()
	written, err := l.writer.Write(ctx, going.Bound{OutputTokens: 4000, Effort: "off"}, system, input)
	if strings.HasPrefix(system, "You write the new words of a change") {
		l.mu.Lock()
		l.documents = append(l.documents, map[string]string{"input": input, "output": written.Words})
		l.mu.Unlock()
	}
	if strings.Contains(system, "Copy exactly, word for word, the words of `request`") {
		l.mu.Lock()
		l.quoteMS, l.quote = time.Since(started).Milliseconds(), written.Words
		l.mu.Unlock()
	}
	return written.Words, err
}
func (l *lostLive) Starts(context.Context, string) error { return nil }
func (l *lostLive) Note(_ context.Context, label string) error {
	l.mu.Lock()
	l.notes = append(l.notes, label)
	l.mu.Unlock()
	return nil
}
func (l *lostLive) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	started := time.Now()
	result, err := agentloop.Decide(ctx, agentloop.DecideRequest{Model: l.decider, State: state, Questions: questions, Bounds: agentloop.Bounds{Time: 120 * time.Second}})
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, change := questions["change:2"]; change && l.asked == nil {
		l.asked = map[string]any{"state": string(state), "questions": questions}
	}
	for id := range questions {
		l.decided = append(l.decided, id)
		if answer := result.Answers[id]; strings.HasPrefix(id, "route") || strings.HasPrefix(id, "change:") {
			var top []string
			for name, p := range answer.Probabilities {
				if p >= 0.05 {
					top = append(top, fmt.Sprintf("%s=%.2f", name, p))
				}
			}
			slices.Sort(top)
			l.choices = append(l.choices, id+" -> "+answer.Choice+" "+strings.Join(top, " "))
		}
		if question := questions[id]; question.Type == "choice" {
			var offered map[string]string
			_ = json.Unmarshal(question.Criteria, &offered)
			answer := result.Answers[id]
			l.dists = append(l.dists, map[string]any{"id": id, "choice": answer.Choice, "confidence": answer.Confidence,
				"probabilities": answer.Probabilities, "offered": slices.Sorted(maps.Keys(offered))})
		}
	}
	if _, held := questions["lost"]; held {
		l.judged, l.lost, l.lostMS, l.lostState = true, result.Answers["lost"].Noul, time.Since(started).Milliseconds(), string(state)
	}
	return result.Answers, nil
}

func lostRows(catalogue goingapi.Catalogue, proposal *agentwire.PlanProposal) []string {
	if proposal == nil {
		return nil
	}
	var rows []string
	for _, change := range proposal.Changes {
		var call goingapi.Call
		if json.Unmarshal(change.Arguments, &call) != nil {
			rows = append(rows, change.Tool)
			continue
		}
		operation, _, found := catalogue.Match(call.Method, call.Path, call.Body)
		name := call.Method + " " + call.Path
		if found {
			name = operation.Name
		}
		if _, suggests := call.Body["suggestion"]; suggests {
			name = "text of a document"
		}
		rows = append(rows, name)
	}
	return rows
}

func TestPlansOnTheRealModels(t *testing.T) {
	tokenFile, casesFile, outFile := os.Getenv("LIVE_DECISION_TOKEN_FILE"), os.Getenv("LIVE_CASES"), os.Getenv("LIVE_OUT")
	if tokenFile == "" || casesFile == "" || outFile == "" {
		t.Skip("set LIVE_DECISION_TOKEN_FILE, LIVE_CASES and LIVE_OUT")
	}
	tries, _ := strconv.Atoi(os.Getenv("LIVE_TRIES"))
	tries = max(tries, 1)
	var cases []routeLiveCase
	raw, err := os.ReadFile(casesFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	catalogue := realCatalogue(t)
	decider := agentloop.Model{ID: "jev-latest", Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: "https://api.typesafe.ai", Token: going.FileTokenSource{Path: tokenFile}.Token}}
	writer := &changeplan.Writer{Model: agentloop.Model{ID: "claude-opus-5-5", Effort: "off", Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages,
		BaseURL: "http://model-gateway.model-gateway.svc.cluster.local:4000", Token: going.FileTokenSource{Path: "/var/run/operator/token"}.Token}}}
	var mu sync.Mutex
	var lines []string
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, c := range cases {
		for try := range tries {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				keys := keyLive.FindAllString(c.Words, -1)
				if c.Issue != "" {
					keys = append(keys, c.Issue)
				}
				run := &lostLive{words: c.Words, decider: decider, writer: writer, keys: slices.Compact(slices.Sorted(slices.Values(keys)))}
				page := going.Page{Path: c.Path, Project: c.Project, Issue: c.Issue}
				started := time.Now()
				outcome, err := changeplan.PlanChosen(t.Context(), run, changeplan.Request{Words: c.Words, Page: page}, catalogue)
				planned := time.Since(started).Milliseconds()
				line := map[string]any{"case": c.ID, "try": try, "ms": planned, "note_ms": time.Since(started).Milliseconds() - planned, "rows": lostRows(catalogue, outcome.Proposal),
					"question": outcome.Question, "judged": run.judged, "lost": run.lost, "lost_ms": run.lostMS, "lost_state": run.lostState, "quote_ms": run.quoteMS, "quote": run.quote, "documents": run.documents,
					"notes": run.notes, "choices": run.choices, "dists": run.dists, "decided": len(run.decided), "asked": run.asked, "calls": shownCalls(outcome.Proposal)}
				if outcome.Proposal != nil {
					line["summary"] = outcome.Proposal.Summary
				}
				if err != nil {
					line["error"] = err.Error()
				}
				if os.Getenv("LIVE_READS") != "" {
					line["reads"] = slices.Compact(slices.Sorted(slices.Values(run.reads)))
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
	fmt.Println("lines", len(lines))
}

func shownCalls(proposal *agentwire.PlanProposal) []string {
	if proposal == nil {
		return nil
	}
	var calls []string
	for _, change := range proposal.Changes {
		calls = append(calls, string(change.Arguments))
	}
	return calls
}

type askedAgain struct {
	Name      string                        `json:"name"`
	State     string                        `json:"state"`
	Questions map[string]agentloop.Question `json:"questions"`
}

func TestAskedAgainOnTheRealDecisionModel(t *testing.T) {
	tokenFile, inFile, outFile := os.Getenv("LIVE_DECISION_TOKEN_FILE"), os.Getenv("LIVE_ASK_IN"), os.Getenv("LIVE_OUT")
	if tokenFile == "" || inFile == "" || outFile == "" {
		t.Skip("set LIVE_DECISION_TOKEN_FILE, LIVE_ASK_IN and LIVE_OUT")
	}
	tries, _ := strconv.Atoi(os.Getenv("LIVE_TRIES"))
	raw, err := os.ReadFile(inFile)
	if err != nil {
		t.Fatal(err)
	}
	var asks []askedAgain
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ask askedAgain
		if err := json.Unmarshal([]byte(line), &ask); err != nil {
			t.Fatal(err)
		}
		asks = append(asks, ask)
	}
	decider := agentloop.Model{ID: "jev-latest", Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: "https://api.typesafe.ai", Token: going.FileTokenSource{Path: tokenFile}.Token}}
	out, err := os.Create(outFile)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	var mu sync.Mutex
	var wait sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, ask := range asks {
		for try := range max(tries, 1) {
			wait.Add(1)
			slots <- struct{}{}
			go func() {
				defer wait.Done()
				defer func() { <-slots }()
				result, err := agentloop.Decide(t.Context(), agentloop.DecideRequest{Model: decider, State: json.RawMessage(ask.State), Questions: ask.Questions, Bounds: agentloop.Bounds{Time: 120 * time.Second}})
				line := map[string]any{"name": ask.Name, "try": try}
				if err != nil {
					line["error"] = err.Error()
				} else {
					answers := map[string]any{}
					for id, answer := range result.Answers {
						answers[id] = map[string]any{"choice": answer.Choice, "probabilities": answer.Probabilities}
					}
					line["answers"] = answers
				}
				encoded, _ := json.Marshal(line)
				mu.Lock()
				defer mu.Unlock()
				fmt.Fprintln(out, string(encoded))
			}()
		}
	}
	wait.Wait()
}
