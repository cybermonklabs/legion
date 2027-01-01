//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	openPageRows    = 250
	openPageOnLast  = 230
	openPageAsker   = "Bob Harbour"
	openPageSession = "ses-240"
)

type openPagesRun struct {
	question.Run
	script *pathsRun
	mu     sync.Mutex
	paths  []string
	input  strings.Builder
}

func (r *openPagesRun) Get(ctx context.Context, label, path string) (question.Read, error) {
	r.mu.Lock()
	r.paths = append(r.paths, path)
	r.mu.Unlock()
	return r.Run.Get(ctx, label, path)
}

func (r *openPagesRun) GetEach(ctx context.Context, labels, paths []string) ([]question.Read, error) {
	r.mu.Lock()
	r.paths = append(r.paths, paths...)
	r.mu.Unlock()
	return r.Run.GetEach(ctx, labels, paths)
}

func (r *openPagesRun) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	return r.script.Decide(ctx, state, questions)
}

func (r *openPagesRun) Write(ctx context.Context, system, input string, onText func(string) error) (string, error) {
	r.mu.Lock()
	r.input.WriteString(input)
	r.mu.Unlock()
	return r.script.Write(ctx, system, input, onText)
}

func (r *openPagesRun) Draw(ctx context.Context, block going.RunBlock) (going.BlockData, error) {
	return r.script.Draw(ctx, block)
}

func (r *openPagesRun) Outside(ctx context.Context, label string, read question.OutsideRead) (question.Read, error) {
	return r.script.Outside(ctx, label, read)
}

func (r *openPagesRun) Show(context.Context, string, any) error { return nil }

func (r *openPagesRun) CallsLeft() (int, bool) { return 0, false }

func openPageList(pattern string) []map[string]any {
	rows := make([]map[string]any, openPageRows)
	for n := range rows {
		switch pattern {
		case "/api/v2/agents":
			rows[n] = map[string]any{"session_id": fmt.Sprintf("ses-%03d", n), "title": fmt.Sprintf("Session %03d", n), "state": "live", "last_seen": 1767171600000}
		case "/api/v2/users":
			rows[n] = map[string]any{"login": fmt.Sprintf("user-%03d@d.example", n), "name": fmt.Sprintf("User %03d", n)}
		case "/api/v2/projects":
			rows[n] = map[string]any{"key": fmt.Sprintf("P%03d", n), "name": fmt.Sprintf("Project %03d", n), "visibility": "public"}
		case "/api/v2/asks":
			rows[n] = map[string]any{"id": fmt.Sprintf("ask-%03d", n), "issue_key": fmt.Sprintf("%s-%d", apitest.CommandWitnessProject, 100+n),
				"question": fmt.Sprintf("Is crossing %03d on time", n), "state": "open", "created_at": "2026-12-30T09:00:00Z"}
		}
	}
	switch pattern {
	case "/api/v2/agents":
		rows[3] = map[string]any{"session_id": privateRow.session, "title": privateRow.words, "state": "live", "last_seen": 1767171600000}
	case "/api/v2/users":
		rows[openPageOnLast] = map[string]any{"login": apitest.CommandWitnessBob, "name": openPageAsker}
	case "/api/v2/projects":
		rows[3] = map[string]any{"key": privateRow.project, "name": "Vault", "visibility": "private"}
		rows[openPageOnLast] = map[string]any{"key": apitest.CommandWitnessProject, "name": "Ferry", "visibility": "public", "open_asks": openPageRows}
	case "/api/v2/asks":
		rows[3] = map[string]any{"id": "ask-vault", "issue_key": privateRow.issue, "question": privateRow.words, "state": "open", "created_at": "2026-12-30T09:00:00Z"}
	}
	return rows
}

func servedOpenPages(t *testing.T, w testserver.CommandWitness) {
	t.Helper()
	lists := map[string][]map[string]any{}
	for _, pattern := range []string{"/api/v2/agents", "/api/v2/users", "/api/v2/projects", "/api/v2/asks"} {
		lists[pattern] = openPageList(pattern)
	}
	reads := api.ServerAgentReadsForTest(w.Server)
	routes := *reads
	*reads = http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
		rows, crafted := lists[in.URL.Path]
		if !crafted {
			routes.ServeHTTP(out, in)
			return
		}
		query := in.URL.Query()
		if query.Get("sort") == "session_id" {
			rows = bySession(rows)
		}
		offset, _ := strconv.Atoi(query.Get("offset"))
		if after := query.Get("after"); after != "" {
			offset = sessionAfter(rows, after)
		}
		limit, err := strconv.Atoi(query.Get("limit"))
		if err != nil || limit <= 0 {
			limit = 50
		}
		from := min(max(offset, 0), len(rows))
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(map[string]any{"items": rows[from:min(from+limit, len(rows))], "total": len(rows), "limit": limit, "offset": offset})
	})
}

func bySession(rows []map[string]any) []map[string]any {
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(x, y map[string]any) int {
		return strings.Compare(fmt.Sprint(x["session_id"]), fmt.Sprint(y["session_id"]))
	})
	return sorted
}

func sessionAfter(rows []map[string]any, after string) int {
	return slices.IndexFunc(rows, func(row map[string]any) bool { return row["session_id"] == after }) + 1
}

func openPagesOffsets(paths []string) map[string][]int {
	read := map[string][]int{}
	for _, path := range paths {
		asked, err := url.Parse(path)
		if err != nil {
			continue
		}
		values := asked.Query()
		offset, _ := strconv.Atoi(values.Get("offset"))
		if after := values.Get("after"); after != "" {
			offset = sessionAfter(bySession(openPageList(asked.Path)), after)
		}
		values.Del("offset")
		values.Del("limit")
		values.Del("after")
		list := asked.Path + "?" + values.Encode()
		read[list] = append(read[list], offset)
	}
	return read
}

func TestAnOpenListOfTwoPagesWithoutATotalIsReadOnceThroughBothPages(t *testing.T) {
	t.Parallel()
	for _, asker := range []openRowsAsker{openRowsAskers[0], openRowsAskers[len(openRowsAskers)-1]} {
		for _, c := range []struct {
			name, words, project string
			issue                bool
			yes                  map[string]bool
			picks                map[string]string
			lists                []string
			holds                []string
		}{
			{name: "the people, the roster and the projects", words: "what is the agent doing on %s, and what is assigned to me", issue: true,
				yes:   map[string]bool{"this": true, "children": true, "discussion": true, "document": true, "asks": true, "work": true, "history": true, "blockers": true},
				picks: map[string]string{"read_group": "agents"}, lists: []string{"/api/v2/users", "/api/v2/agents", "/api/v2/projects"}, holds: []string{openPageAsker, openPageSession}},
			{name: "the open asks", words: "which asks are open in " + apitest.CommandWitnessProject, project: apitest.CommandWitnessProject,
				yes: map[string]bool{"ask_listing": true, "asks_named": true}, picks: map[string]string{"read_group": "asks"}, lists: []string{"/api/v2/asks"}},
		} {
			t.Run(asker.name+": "+c.name, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				key := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, publicRow.words)
				testserver.CreateTestIssue(t, w.Alice, privateRow.project, privateRow.words)
				w.SetVisibility(t, privateRow.project, model.ProjectPrivate, apitest.CommandWitnessAlice)
				apitest.SeedExec(t, w.Db, "place the session of VAULT", `insert into session_projects (session_id, project_key) values ($1, $2)`, privateRow.session, privateRow.project)
				if asker.set != nil {
					asker.set(t, w)
				}
				servedOpenPages(t, w)
				words, issue := c.words, ""
				if c.issue {
					words, issue = fmt.Sprintf(c.words, key), key
				}
				run := &openPagesRun{Run: w.Claimed(t, w.Bob, words).Run, script: &pathsRun{yes: c.yes, picks: c.picks}}
				request := question.Request{Words: words, Issue: issue, Project: c.project, Now: time.Now().UTC(), Level: "deep"}
				if _, err := question.Answer(t.Context(), run, request); err != nil {
					t.Fatalf("the answer ended with %v; it read %v", err, run.paths)
				}
				offsets := openPagesOffsets(run.paths)
				for _, pattern := range c.lists {
					lists := 0
					for list, read := range offsets {
						if !strings.HasPrefix(list, pattern+"?") {
							continue
						}
						lists++
						want := []int{0, 199}
						if strings.Contains(list, "sort=session_id") {
							want = []int{0, 200}
						}
						if !slices.Equal(read, want) {
							t.Errorf("%s read the %d rows of %s from the rows %v, want each of its two pages once, from the rows %v", asker.name, openPageRows, list, read, want)
						}
					}
					if lists == 0 {
						t.Errorf("the answer made no read of %s, so this case proves nothing: it read %v", pattern, run.paths)
					}
				}
				for _, held := range c.holds {
					if !strings.Contains(run.input.String(), held) {
						t.Errorf("the writer is not given %q, a row of the second page", held)
					}
				}
				if !asker.sees && strings.Contains(run.input.String(), privateRow.session) {
					t.Errorf("%s is given the session of private VAULT", asker.name)
				}
			})
		}
	}
}
