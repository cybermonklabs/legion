//go:build measure

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// shape is what one busy issue of production holds, as its plans of 28 December count it.
type shape struct {
	Name                              string
	OwnComments, OwnDocuments, OwnAsk int
	DocumentCitations                 int
	OutIssues, OutComments, OutDocs   int
	InComments, InDocs                int
	Key                               string
}

var shapes = []shape{
	{"INFRA-6469", 4698, 439, 199, 9179, 957, 2010, 540, 13014, 2300, ""},
	{"BET-59", 1728, 299, 94, 51134, 2426, 1864, 865, 10443, 3680, ""},
	{"INFRA-6722", 2321, 84, 273, 5579, 949, 1813, 550, 14000, 2330, ""},
	{"LINUX-1863", 2562, 280, 106, 11961, 1599, 3160, 400, 11283, 1715, ""},
	{"LINUX-1301", 3612, 252, 107, 7804, 1003, 1180, 530, 9630, 2270, ""},
	{"SAMI-1", 2044, 146, 144, 17819, 4, 7400, 1300, 5900, 2400, ""},
	{"INFRA-898", 1800, 120, 120, 5000, 1337, 932, 566, 6751, 2362, ""},
	{"OSSV-286", 900, 60, 60, 4000, 1364, 662, 196, 13146, 2065, ""},
}

func shapedEach(t *testing.T, count, workers int, post func(n int)) {
	t.Helper()
	var done sync.WaitGroup
	for worker := range workers {
		done.Go(func() {
			for n := worker; n < count && !t.Failed(); n += workers {
				post(n)
			}
		})
	}
	done.Wait()
	if t.Failed() {
		t.FailNow()
	}
}

func spread(random *rand.Rand, wanted []int, each int) [][]int {
	left := slices.Clone(wanted)
	var out [][]int
	for {
		var open []int
		for index, count := range left {
			if count > 0 {
				open = append(open, index)
			}
		}
		if len(open) == 0 {
			return out
		}
		slices.SortFunc(open, func(a, b int) int { return left[b] - left[a] })
		if len(open) > each {
			first := open[:1]
			rest := slices.Clone(open[1:])
			random.Shuffle(len(rest), func(a, b int) { rest[a], rest[b] = rest[b], rest[a] })
			open = append(slices.Clone(first), rest[:each-1]...)
		}
		for _, index := range open {
			left[index]--
		}
		out = append(out, open)
	}
}

func TestMeasureShapesSeed(t *testing.T) {
	divide, err := strconv.Atoi(os.Getenv("MEASURE_DIVIDE"))
	if err != nil {
		t.Fatal(err)
	}
	database := measuredStore(t)
	handler, _, _ := newTestServer(t, testServerOptions{store: database, settle: 24 * time.Hour})
	random := rand.New(rand.NewPCG(7284, 1))
	begun := time.Now()
	told := func(format string, args ...any) {
		t.Logf("%s: "+format, append([]any{time.Since(begun).Round(time.Second)}, args...)...)
	}
	citing := measuredPick(t, database, `select key from issues where closed_at is null order by md5(key) limit 400`)
	project := strings.SplitN(citing[0], "-", 2)[0]
	seeds := map[string][]string{
		"issue":    measuredPick(t, database, `select 'dispatch://' || key from issues order by md5(key)`),
		"document": measuredPick(t, database, `select 'dispatch://' || issue_key || '/artifact/' || slug from artifacts where issue_key is not null order by md5(id::text)`),
		"comment":  measuredPick(t, database, `select 'dispatch://' || issue_key || '/comment/' || id from comments where issue_key is not null order by md5(id::text)`),
	}
	told("the corpus has %d issues, %d documents and %d comments", len(seeds["issue"]), len(seeds["document"]), len(seeds["comment"]))
	made := slices.Clone(shapes)
	for index := range made {
		hub := &made[index]
		for _, count := range []*int{&hub.OwnComments, &hub.OwnDocuments, &hub.OwnAsk, &hub.DocumentCitations, &hub.OutIssues, &hub.OutComments, &hub.OutDocs, &hub.InComments, &hub.InDocs} {
			*count = (*count + divide - 1) / divide
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": "MEASURED SHAPE " + hub.Name, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", hub.Name, response.Code, response.Body.String())
		}
		var created struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		hub.Key = created.Key
	}
	comment := func(n int, issue, body string) {
		answer := agentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": body,
			"actor": map[string]any{"kind": "session", "id": fmt.Sprintf("01a237b9-c296-7374-aac2-%012d", n%997), "origin": map[string]string{
				"host": "omp", "machine": "example-machine-" + strconv.Itoa(n%40), "cwd": "/work/example/" + issue, "session_title": "Example worker on " + issue,
			}},
		}, "agent-token")
		if answer.Code != http.StatusCreated {
			t.Errorf("comment %d on %s: %d %.300s", n, issue, answer.Code, answer.Body.String())
		}
	}
	document := func(n int, issue, content string) {
		answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": fmt.Sprintf("measured-%d.md", n), "content": content}, "alice")
		if answer.Code != http.StatusCreated {
			t.Errorf("document %d on %s: %d %.300s", n, issue, answer.Code, answer.Body.String())
		}
	}
	paragraphs := func(count int) string {
		return strings.Repeat("The run of the check named the same three files as the run before it, so the change reaches no other reader of the list.\n\n", count)
	}
	type post struct {
		kind, issue, body string
	}
	var posts []post
	for _, hub := range made {
		var cited []string
		take := func(kind string, count int) {
			pool := seeds[kind]
			from := random.IntN(len(pool))
			for n := range min(count, len(pool)) {
				cited = append(cited, pool[(from+n)%len(pool)])
			}
		}
		take("issue", hub.OutIssues)
		take("comment", hub.OutComments)
		take("document", hub.OutDocs)
		random.Shuffle(len(cited), func(a, b int) { cited[a], cited[b] = cited[b], cited[a] })
		at := 0
		next := func(count int) []string {
			var out []string
			for range count {
				out = append(out, cited[at%len(cited)])
				at++
			}
			return out
		}
		for n := range hub.OwnComments {
			posts = append(posts, post{"comment", hub.Key, fmt.Sprintf("Own comment %d. Seen in %s.\n\n%s", n, strings.Join(next(2+n%2), " and "), paragraphs(n%12))})
		}
		for n := range hub.OwnDocuments {
			each := hub.DocumentCitations / hub.OwnDocuments
			var content strings.Builder
			fmt.Fprintf(&content, "# Own document %d\n\n", n)
			for each > 0 {
				some := min(each, 3)
				fmt.Fprintf(&content, "It rests on %s.\n\n", strings.Join(next(some), ", "))
				each -= some
			}
			posts = append(posts, post{"document", hub.Key, content.String()})
		}
		for n := range hub.OwnAsk {
			posts = append(posts, post{"ask", hub.Key, fmt.Sprintf("Own question %d, after %s?", n, strings.Join(next(2), " and "))})
		}
	}
	random.Shuffle(len(posts), func(a, b int) { posts[a], posts[b] = posts[b], posts[a] })
	const workers = 24
	send := func(posts []post) {
		shapedEach(t, len(posts), workers, func(n int) {
			switch one := posts[n]; one.kind {
			case "comment":
				comment(n, one.issue, one.body)
			case "document":
				document(n, one.issue, one.body)
			case "ask":
				answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+one.issue+"/asks", map[string]any{
					"question": one.body, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
				}, "alice")
				if answer.Code != http.StatusCreated {
					t.Errorf("ask %d: %d %.300s", n, answer.Code, answer.Body.String())
				}
			}
		})
	}
	send(posts)
	told("%d items of the issues' own", len(posts))
	own := make([]map[string][]string, len(made))
	for index, hub := range made {
		own[index] = map[string][]string{
			"comment":  measuredPick(t, database, `select 'dispatch://' || issue_key || '/comment/' || id from comments where issue_key = $1 order by id`, hub.Key),
			"document": measuredPick(t, database, `select 'dispatch://' || issue_key || '/artifact/' || slug from artifacts where issue_key = $1 order by id`, hub.Key),
			"ask":      measuredPick(t, database, `select 'dispatch://' || issue_key || '/ask/' || id from asks where issue_key = $1 order by id`, hub.Key),
		}
	}
	target := func(index int) string {
		kind := ""
		switch chance := random.IntN(100); {
		case chance < 80:
			return "dispatch://" + made[index].Key
		case chance < 92:
			kind = "comment"
		case chance < 96:
			kind = "document"
		default:
			kind = "ask"
		}
		pool := own[index][kind]
		if len(pool) == 0 {
			return "dispatch://" + made[index].Key
		}
		return pool[random.IntN(len(pool))]
	}
	posts = nil
	for _, kind := range []string{"comment", "document"} {
		wanted := make([]int, len(made))
		for index, hub := range made {
			wanted[index] = hub.InComments
			if kind == "document" {
				wanted[index] = hub.InDocs
			}
		}
		for n, hubs := range spread(random, wanted, 4) {
			var targets []string
			for _, index := range hubs {
				targets = append(targets, target(index))
			}
			issue := citing[random.IntN(len(citing))]
			names := strings.Join(targets, " and ")
			if kind == "comment" {
				body := citingBody(n, names)
				if n%2 == 0 {
					body += "\n\nSo the next step stands in " + names + "."
				}
				posts = append(posts, post{kind, issue, body})
				continue
			}
			var content strings.Builder
			fmt.Fprintf(&content, "# Citing document %d\n\n", n)
			for part := range 4 {
				fmt.Fprintf(&content, "Part %d follows %s.\n\n%s", part, names, paragraphs(4))
			}
			posts = append(posts, post{kind, issue, content.String()})
		}
	}
	random.Shuffle(len(posts), func(a, b int) { posts[a], posts[b] = posts[b], posts[a] })
	send(posts)
	told("%d comments and documents that cite them", len(posts))
	encoded, err := json.Marshal(made)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("MEASURE_SHAPES"), encoded, 0o644); err != nil {
		t.Fatal(err)
	}
}

type partTimes struct {
	mu    sync.Mutex
	parts map[string]float64
}

var firstTable = regexp.MustCompile(`(?:from|join) (artifacts|comments|asks|messages|issues|graph_tuples|graph_nodes|refs)\b`)

func partName(notice string) string {
	_, text, _ := strings.Cut(notice, "Query Text:")
	switch {
	case strings.Contains(text, "declared_targets (type"):
		return "links in"
	case strings.Contains(text, "with own_documents as"):
		return "links out"
	case strings.Contains(text, "set_config("), strings.Contains(text, "last_request_at"):
		return "other"
	}
	name := "rows of"
	if !strings.Contains(text, "stored_visible") {
		name = "read of"
	}
	found := firstTable.FindStringSubmatch(text)
	if found == nil {
		return "other"
	}
	return name + " " + found[1]
}

func (p *partTimes) note(_ *pgconn.PgConn, notice *pgconn.Notice) {
	found := explainedDuration.FindStringSubmatch(notice.Message)
	if found == nil {
		return
	}
	spent, _ := strconv.ParseFloat(found[1], 64)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.parts[partName(notice.Message)] += spent
	p.parts["all"] += spent
}

func (p *partTimes) take() map[string]float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	parts := p.parts
	p.parts = map[string]float64{}
	return parts
}

func TestMeasureShapes(t *testing.T) {
	encoded, err := os.ReadFile(os.Getenv("MEASURE_SHAPES"))
	if err != nil {
		t.Fatal(err)
	}
	var made []shape
	if err := json.Unmarshal(encoded, &made); err != nil {
		t.Fatal(err)
	}
	database := measuredStore(t)
	times := &partTimes{parts: map[string]float64{}}
	explained := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.OnNotice = times.note
		for name, value := range map[string]string{
			"session_preload_libraries": "auto_explain", "auto_explain.log_min_duration": "0", "auto_explain.log_analyze": "off",
			"auto_explain.log_level": "notice", "auto_explain.log_nested_statements": "off",
		} {
			config.ConnConfig.RuntimeParams[name] = value
		}
	})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: explained, settle: 24 * time.Hour})
	served.referencesBound = 5 * time.Minute
	serve := http.Handler(handler)
	if leanSummary != nil {
		lean := leanSummary(served)
		serve = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/lean" {
				lean(w, r)
				return
			}
			handler.ServeHTTP(w, r)
		})
	}
	ctx := context.Background()
	evict := func() {
		if _, err := database.Pool.Exec(ctx, `select pg_buffercache_evict_all()`); err != nil {
			t.Fatalf("empty the shared buffers: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `copy (select 1) to program 'cat > /dev/null; for f in $PGDATA/base/*/*; do dd if=$f iflag=nocache count=0 status=none; done'`); err != nil {
			t.Fatalf("empty the machine's cache: %v", err)
		}
	}
	reads := func() (blocks, spent float64) {
		if err := database.Pool.QueryRow(ctx, `select coalesce(sum(reads), 0)::float8, coalesce(sum(read_time), 0)::float8 from pg_stat_io where object = 'relation' and backend_type = 'client backend'`).Scan(&blocks, &spent); err != nil {
			t.Fatal(err)
		}
		return blocks, spent
	}
	only := os.Getenv("MEASURE_ONLY")
	for _, hub := range made {
		if only != "" && only != hub.Name {
			continue
		}
		v1, v2 := "/api/v1/issues/"+hub.Key+"/references", "/api/v2/issues/"+hub.Key+"/references"
		forms := []struct{ name, target string }{
			{"whole list", v1 + "?versions=latest"},
			{"count", v1 + "?counts=only"},
			{"page of 50, in", v1 + "?direction=in&limit=50"},
		}
		if leanSummary != nil {
			forms = append(forms, []struct{ name, target string }{
				{"page of 50, in, v2", v2 + "?relation=linked_from&limit=50"},
				{"summary as built", v1 + "?versions=latest&form=summary"},
				{"prototype", "/lean?issue=" + hub.Key},
				{"set on purpose alone", "/lean?deliberate&issue=" + hub.Key},
			}...)
		}
		for _, form := range forms {
			get := func() (*httptest.ResponseRecorder, float64, map[string]float64) {
				times.take()
				begun := time.Now()
				response := dispatchRequest(t, serve, http.MethodGet, form.target, nil, "alice")
				spent := float64(time.Since(begun).Microseconds()) / 1000
				return response, spent, times.take()
			}
			report := func(state string, count int, before func()) {
				var server []float64
				parts := map[string][]float64{}
				var response *httptest.ResponseRecorder
				blocks, spent := reads()
				for range count {
					before()
					var took float64
					var split map[string]float64
					response, took, split = get()
					server = append(server, took)
					for name, value := range split {
						parts[name] = append(parts[name], value)
					}
				}
				time.Sleep(1200 * time.Millisecond)
				blocksAfter, spentAfter := reads()
				names := make([]string, 0, len(parts))
				for name := range parts {
					if name != "all" && medianOf(parts[name]) >= 0.5 {
						names = append(names, name)
					}
				}
				slices.SortFunc(names, func(a, b string) int { return int(medianOf(parts[b])*1000) - int(medianOf(parts[a])*1000) })
				var split []string
				for _, name := range names {
					split = append(split, fmt.Sprintf("%s %.0f", name, medianOf(parts[name])))
				}
				t.Logf("| %s | %s | %s | %d | %.0f | %.0f | %s | %d | %.0f blocks, %.0f ms |", hub.Name, form.name, state, response.Code, medianOf(server), medianOf(parts["all"]), strings.Join(split, ", "), response.Body.Len(), (blocksAfter-blocks)/float64(count), (spentAfter-spent)/float64(count))
				if response.Code != http.StatusOK {
					t.Logf("answer: %.300s", response.Body.String())
				}
				if form.name == "whole list" && state == "warm" {
					var answer struct {
						Links, LinkedFrom []struct {
							Node struct{ Kind string }
						}
					}
					var raw map[string]json.RawMessage
					_ = json.Unmarshal(response.Body.Bytes(), &raw)
					_ = json.Unmarshal(raw["links"], &answer.Links)
					_ = json.Unmarshal(raw["linked_from"], &answer.LinkedFrom)
					kinds := map[string]int{}
					for _, link := range answer.Links {
						kinds["out "+link.Node.Kind]++
					}
					for _, link := range answer.LinkedFrom {
						kinds["in "+link.Node.Kind]++
					}
					t.Logf("shape of %s: out %d, in %d, %v", hub.Name, len(answer.Links), len(answer.LinkedFrom), kinds)
				}
			}
			for range 2 {
				get()
			}
			report("warm", 5, func() {})
			report("cold", 3, evict)
		}
	}
}
