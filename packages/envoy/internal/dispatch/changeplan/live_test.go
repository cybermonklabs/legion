package changeplan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

type seedBoard struct {
	Now      string `json:"now"`
	People   []struct{ Login, Name string }
	Projects []struct{ Key, Name string }
	Issues   []struct {
		Key, Title, Status string
		Priority           *int
		Labels             []string
		Parent, Assignee   *string
		Claim              json.RawMessage
		ClaimedBy          json.RawMessage `json:"claimed_by"`
		Spec, Description  string
	}
	Comments []struct{ Owner, Author, Body string }
	Links    []struct{ From, Kind, To string }
}

type liveSource struct {
	board  *seedBoard
	issues map[string]Issue
	order  []string
	calls  int
	asked  int
	log    *bytes.Buffer
	slow   time.Duration
}

func (s *liveSource) Issue(_ context.Context, key string) (Issue, bool, error) {
	issue, ok := s.issues[key]
	return issue, ok, nil
}

func (s *liveSource) Issues(_ context.Context, f Filter) ([]Issue, bool, error) {
	var out []Issue
	for _, key := range s.order {
		i := s.issues[key]
		if f.Project != "" && i.Project != f.Project || f.Parent != "" && (i.Parent == nil || *i.Parent != f.Parent) ||
			f.Open && i.Status == "done" || len(f.Statuses) != 0 && !slices.Contains(f.Statuses, i.Status) {
			continue
		}
		if slices.ContainsFunc(f.Labels, func(l string) bool { return !slices.Contains(i.Labels, l) }) {
			continue
		}
		out = append(out, i)
	}
	return out, false, nil
}

func (s *liveSource) Text(_ context.Context, key string) (string, error) {
	var b strings.Builder
	for _, i := range s.board.Issues {
		if i.Key == key {
			b.WriteString(i.Spec + i.Description)
		}
	}
	for _, c := range s.board.Comments {
		if c.Owner == key {
			fmt.Fprintf(&b, "\ncomment by %s: %s", c.Author, c.Body)
		}
	}
	return b.String(), nil
}

func (s *liveSource) People(context.Context) ([]Person, error) {
	var out []Person
	for _, p := range s.board.People {
		out = append(out, Person{Email: p.Login, Name: p.Name})
	}
	return out, nil
}

func (s *liveSource) Projects(context.Context) ([]string, error) {
	var out []string
	for _, p := range s.board.Projects {
		out = append(out, p.Key+" "+p.Name)
	}
	return out, nil
}

func (s *liveSource) Decide(ctx context.Context, state json.RawMessage, q map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	s.calls++
	s.asked += len(q)
	began := time.Now()
	for try := 0; ; try++ {
		r, err := agentloop.Decide(ctx, agentloop.DecideRequest{
			Model: agentloop.Model{ID: "jev-latest", Endpoint: agentloop.Endpoint{Kind: agentloop.SystemOne, BaseURL: "https://api.typesafe.ai",
				Token: func(context.Context) (string, error) { return os.Getenv("TYPESAFE_API_KEY"), nil }}},
			State: state, Questions: q, Bounds: agentloop.Bounds{Time: 20 * time.Second}})
		if err == nil && r.Fault == "" {
			s.slow = max(s.slow, time.Since(began))
			for id, d := range r.Answers {
				if d.Noul > 0.1 || d.Type == "choice" {
					fmt.Fprintf(s.log, "      %s = %s %.2f %.2f\n", id, d.Choice, d.Noul, d.Confidence)
				}
			}
			return r.Answers, nil
		}
		if try == 3 {
			return nil, fmt.Errorf("decide: %v %s %s", err, r.Fault, r.Detail)
		}
		time.Sleep(time.Second)
	}
}

func (s *liveSource) Write(ctx context.Context, system, input string) (string, error) {
	body, _ := json.Marshal(map[string]any{"model": "claude-opus-5-5", "max_tokens": 1000, "system": system,
		"messages": []map[string]string{{"role": "user", "content": input}}})
	req, _ := http.NewRequestWithContext(ctx, "POST", os.Getenv("GATEWAY")+"/v1/messages", bytes.NewReader(body))
	token, _ := os.ReadFile("/var/run/operator/token")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("content-type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out struct{ Content []struct{ Text string } }
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Content) == 0 {
		return "", fmt.Errorf("write: %d %.300s", resp.StatusCode, raw)
	}
	text := ""
	for _, c := range out.Content {
		text += c.Text
	}
	fmt.Fprintf(s.log, "      wrote %s\n", text)
	return text, nil
}

func (s *liveSource) Note(context.Context, string) error { return nil }

func TestLive(t *testing.T) {
	if os.Getenv("LIVE") == "" {
		t.Skip()
	}
	var board seedBoard
	read := func(name string, into any) {
		raw, err := os.ReadFile(filepath.Join("../../../going/eval", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatal(err)
		}
	}
	read("seed.json", &board)
	var tasks []struct {
		ID, Kind, Words, Page string
		Grade                 struct {
			Approve  bool             `json:"approve"`
			EndState []map[string]any `json:"end_state"`
			Allowed  []map[string]any `json:"allowed"`
		}
	}
	read("tasks.json", &tasks)
	if extra := os.Getenv("EXTRA"); extra != "" {
		tasks = nil
		raw, _ := os.ReadFile(extra)
		if err := json.Unmarshal(raw, &tasks); err != nil {
			t.Fatal(err)
		}
	}
	base := map[string]Issue{}
	var order []string
	for _, i := range board.Issues {
		project, _, _ := strings.Cut(i.Key, "-")
		one := Issue{Key: i.Key, Project: project, Title: i.Title, Status: i.Status, Priority: i.Priority, Labels: i.Labels, Parent: i.Parent,
			Assignee: i.Assignee, Claimed: len(i.Claim) > 4 || len(i.ClaimedBy) > 4}
		for _, l := range board.Links {
			if l.Kind == "blocks" && l.To == i.Key {
				one.BlockedBy = append(one.BlockedBy, l.From)
			}
		}
		base[i.Key] = one
		order = append(order, i.Key)
	}
	now, _ := time.Parse(time.RFC3339, board.Now)
	type line struct {
		id, text string
		pass     bool
	}
	var mu sync.Mutex
	var lines []line
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, task := range tasks {
		if task.Kind != "change" && task.Kind != "new_issue" || os.Getenv("ONLY") != "" && !strings.Contains(os.Getenv("ONLY"), task.ID) {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			source := &liveSource{board: &board, issues: base, order: order, log: &bytes.Buffer{}}
			page := strings.Split(strings.Trim(task.Page, "/"), "/")
			request := Request{Words: task.Words, Person: "ana@example.com", Now: now}
			if page[0] == "issues" {
				request.Issue = page[1]
				request.Project, _, _ = strings.Cut(page[1], "-")
			} else {
				request.Project = page[1]
			}
			began := time.Now()
			out, err := Plan(context.Background(), source, request)
			took := time.Since(began)
			var wrong []string
			if err != nil {
				wrong = append(wrong, err.Error())
			}
			got := map[string]string{}
			var rows []string
			created := []map[string]any{}
			if out.Proposal != nil {
				for _, c := range out.Proposal.Changes {
					var a map[string]any
					_ = json.Unmarshal(c.Arguments, &a)
					rows = append(rows, c.Tool[9:]+" "+string(c.Arguments))
					key, _ := a["issue"].(string)
					switch c.Tool {
					case "dispatch_issue":
						created = append(created, a)
					case "dispatch_claim":
						got[key+".claim"] = "null"
					case "dispatch_issue_blocker_add":
						got[key+".blocked_by"] = text(append(slices.Clone(base[key].BlockedBy), strs(a["blocked_by"])...))
					case "dispatch_issue_blocker_remove":
						got[key+".blocked_by"] = text(slices.DeleteFunc(slices.Clone(base[key].BlockedBy), func(k string) bool { return slices.Contains(strs(a["blocked_by"]), k) }))
					default:
						for f, v := range a {
							switch f {
							case "issue":
							case "labels_add":
								got[key+".labels"] = text(append(slices.Clone(base[key].Labels), strs(v)...))
							default:
								got[key+"."+f] = text(v)
							}
						}
					}
				}
			}
			matchNew := func(w map[string]any) int {
				for n, c := range created {
					ok := w["project"] == nil || c["project"] == w["project"]
					if w["parent"] != nil {
						ok = ok && c["parent"] == w["parent"]
					}
					for _, h := range strs(w["title_holds"]) {
						ok = ok && strings.Contains(strings.ToLower(fmt.Sprint(c["title"])), strings.ToLower(h))
					}
					if ok {
						return n
					}
				}
				return -1
			}
			wanted := map[string]bool{}
			for _, e := range task.Grade.EndState {
				field := e["field"].(string)
				if e["new"] != nil {
					n := matchNew(e["new"].(map[string]any))
					if n < 0 {
						wrong = append(wrong, "missing new "+text(e["new"]))
						continue
					}
					if field == "priority" && text(created[n]["priority"]) != text(e["value"]) {
						wrong = append(wrong, "new priority")
					}
					if field == "labels" && !slices.Contains(strs(created[n]["labels"]), fmt.Sprint(strs(e["holds"])[0])) {
						wrong = append(wrong, "new labels")
					}
					continue
				}
				id := e["item"].(string) + "." + field
				wanted[id] = true
				if !task.Grade.Approve {
					if _, moved := got[id]; !moved {
						wrong = append(wrong, "should offer "+id)
					}
					continue
				}
				want := text(e["value"])
				if e["value_new"] != nil {
					want = text(fmt.Sprintf("$%d", matchNew(e["value_new"].(map[string]any))))
				}
				if field == "labels" || field == "blocked_by" {
					a, b := strs(e["value"]), []string{}
					_ = json.Unmarshal([]byte(got[id]), &b)
					slices.Sort(a)
					slices.Sort(b)
					if !slices.Equal(a, b) {
						wrong = append(wrong, id+" got "+got[id]+" want "+want)
					}
				} else if got[id] != want {
					wrong = append(wrong, id+" got "+got[id]+" want "+want)
				}
			}
			for id := range got {
				if !wanted[id] && task.Grade.EndState != nil {
					wrong = append(wrong, "extra "+id)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			text := fmt.Sprintf("%s %s  calls=%d q=%d slowest=%s took=%s\n   > %s", map[bool]string{true: "PASS", false: "FAIL"}[len(wrong) == 0], task.ID, source.calls, source.asked,
				source.slow.Round(time.Millisecond), took.Round(time.Millisecond), task.Words)
			if len(wrong) != 0 || os.Getenv("V") != "" {
				text += "\n   Q: " + out.Question + "\n   " + strings.Join(rows, "\n   ") + "\n   WRONG " + strings.Join(wrong, "; ")
				if os.Getenv("V") != "" {
					text += "\n" + source.log.String()
				}
			}
			lines = append(lines, line{task.ID, text, len(wrong) == 0})
		})
	}
	wg.Wait()
	slices.SortFunc(lines, func(a, b line) int { return strings.Compare(a.id, b.id) })
	passed := 0
	for _, l := range lines {
		fmt.Println(l.text)
		if l.pass {
			passed++
		}
	}
	fmt.Printf("%d of %d\n", passed, len(lines))
}

func text(v any) string { raw, _ := json.Marshal(v); return string(raw) }

func strs(v any) []string {
	var out []string
	switch v := v.(type) {
	case []any:
		for _, x := range v {
			out = append(out, fmt.Sprint(x))
		}
	case []string:
		return v
	}
	return out
}
