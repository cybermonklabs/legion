//go:build testhooks

package timesearch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// The whole package on a small database, its start script included: TIMED_PACKAGE holds the two binaries and the
// script. Every secret word of the planted items, and every word of a search, must be absent from what leaves.
func TestTimedProof(t *testing.T) {
	from := os.Getenv("TIMED_PACKAGE")
	if os.Getenv("TIMED_ROLE") != "seed" || from == "" {
		t.Skip("TIMED_ROLE is not seed")
	}
	embedder := &apitest.FakeEmbedder{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder}})
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "LAMPS", "name": "Lamps"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", response.Code, response.Body.String())
	}
	parent := ""
	for n := range 12 {
		parent = apitest.CreateSearchIssue(t, handler, "LAMPS", fmt.Sprintf("Harrier count %d", n), fmt.Sprintf("The harrier survey %d counts nests along the shore.", n))
	}
	testserver.AwaitBackgroundWrites(t, served)
	apitest.SeedExec(t, database, "write comments of two authors", `
		insert into comments (id, issue_key, author, body)
		select gen_random_uuid(), $1, jsonb_build_object('kind', 'user', 'id', case when n % 4 = 0 then 'bob' else 'alice' end), 'The harrier lamp needs a new wick, note '||n
		  from generate_series(1, 400) n`, parent)
	apitest.DrainSearchItems(t, t.Context(), database)
	apitest.ProcessAllPending(t, database, embedder)
	config := database.Pool.Config().ConnConfig
	plain, err := pgconn.ConnectConfig(t.Context(), config.Config.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close(context.Background())
	run := func(what, sql string) {
		if _, err := plain.Exec(t.Context(), sql).ReadAll(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	run("a login that only reads", `create role timed_reader login bypassrls password 'timed'; grant pg_read_all_data to timed_reader`)

	root := t.TempDir()
	for _, dir := range []string{"bin", "searches", "search-vectors", "compare/timesearch", "authorfilter", "results", "compare-stay"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"timesearch-before", "timesearch-after", "timesearch-repaired"} {
		if err := os.Symlink(filepath.Join(from, name), filepath.Join(root, "bin", name)); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name string, lines ...any) {
		var text bytes.Buffer
		for _, line := range lines {
			raw, _ := json.Marshal(line)
			text.Write(append(raw, '\n'))
		}
		if err := os.WriteFile(filepath.Join(root, name), text.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type line = map[string]any
	words := map[string]string{"s-one": "harrier wick", "s-two": "nests shore", "s-three": "harrier", "s-four": `"harrier lamp" wick`}
	var texts, args, vectors []any
	for _, id := range []string{"s-one", "s-two", "s-three", "s-four"} {
		texts = append(texts, line{"id": id, "text": words[id]})
		args = append(args, line{"id": id, "ranked": "yes"})
		vectors = append(vectors, line{"id": id, "vector": apitest.QueryVector()})
	}
	texts, args = append(texts, line{"id": "s-left", "text": "left out"}), append(args, line{"id": "s-left"})
	write("searches/searches.jsonl", texts...)
	write("searches/args.jsonl", args...)
	write("search-vectors/vectors.jsonl", vectors...)
	write("authorfilter/author-searches-all.jsonl", line{"id": "a-1", "q": "harrier wick", "author": "bob", "kinds": []string{"comment", "message"}},
		line{"id": "a-2", "q": "harrier", "author": "alice", "project": "LAMPS", "since": "2020-01-01T00:00:00Z"},
		line{"id": "a-3", "q": "wick", "author": "bob", "kinds": "comment", "keywords_only": true})
	write("authorfilter/phrase-searches.jsonl", line{"id": "p-1", "q": `"harrier lamp"`, "drawn": "slow"}, line{"id": "p-2", "q": `"new wick" harrier`, "project": "LAMPS", "drawn": "random"},
		line{"id": "p-left", "q": `harrier "`})
	run("take away the function that the copy does not have", `drop function public.search_author_words`)
	added, err := os.ReadFile(filepath.Join(from, "timesearch_add.sql"))
	if err != nil {
		t.Fatal(err)
	}
	run("add it in its own schema", string(added))

	values := url.Values{"host": {config.Host}, "user": {"timed_reader"}, "password": {"timed"}}
	if config.Port != 0 {
		values.Set("port", fmt.Sprint(config.Port))
	}
	address := "postgres:///" + config.Database + "?" + strings.ReplaceAll(values.Encode(), "+", "%20")
	var raw []byte
	groups := []string{"author", "saved", "plans"}
	if _, err := os.Stat(filepath.Join(from, "timesearch-repaired")); err == nil {
		groups = append(groups, "phrase")
	}
	for _, group := range groups {
		command := exec.Command("bash", filepath.Join(from, "timesearch.sh"), group, time.Now().Add(4*time.Minute).UTC().Format(time.RFC3339), "a-2,a-1")
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "DATABASE_URL=" + address, "TIMED_ROOT=" + root, "TIMED_ROUNDS=4"}
		said, err := command.CombinedOutput()
		t.Logf("%s: the script said:\n%s", group, said)
		if err != nil {
			kept, _ := filepath.Glob(filepath.Join(root, "compare-stay/timesearch", "*"))
			for _, path := range kept {
				if text, readErr := os.ReadFile(path); readErr == nil {
					t.Logf("%s:\n%s", filepath.Base(path), text[:min(len(text), 3000)])
				}
			}
			t.Fatalf("the script failed: %v", err)
		}
		left, err := os.ReadFile(filepath.Join(root, "results/timesearch-"+group+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, left...)
	}
	for _, word := range []string{"harrier", "wick", "nests", "shore", "alice", "bob", "lamps", "lamp", "survey", "timed_reader"} {
		if bytes.Contains(bytes.ToLower(raw), []byte(word)) {
			t.Errorf("the files that leave hold the word %q", word)
		}
	}
	type key struct{ group, search, mode, list string }
	rows, reads, asked := map[key]map[string]answered{}, map[string]map[string]bool{}, 0
	countPlans, readPlans, lookupPlans, authorPlans, byTimePlans, lookups := 0, 0, 0, 0, 0, map[string]int{}
	lines := bufio.NewScanner(bytes.NewReader(raw))
	lines.Buffer(nil, 1<<24)
	for lines.Scan() {
		var one struct {
			Group, Search, Mode, List, Side, Stopped string
			PlansStopped                             string `json:"plans_stopped"`
			PlanOf                                   string `json:"plan_of"`
			Plans                                    map[string][]map[string]any
			Got                                      answered
		}
		if err := json.Unmarshal(lines.Bytes(), &one); err != nil {
			t.Fatal(err)
		}
		if one.Stopped+one.PlansStopped != "" {
			t.Errorf("the run stopped early: %s%s", one.Stopped, one.PlansStopped)
		}
		if one.PlanOf != "" {
			if one.Got.Counts != len(one.Plans["count"]) || one.Got.Counts != len(one.Plans["count_with_workers"]) || one.Got.Lookups != len(one.Plans["lookup"]) || len(one.Plans["read"]) == 0 || strings.Contains(lines.Text(), `"failed":"`) {
				t.Errorf("the plans of %s are not whole: %s", one.PlanOf, lines.Text()[:min(len(lines.Text()), 2000)])
			}
			if len(one.Plans["count"]) > 0 && !strings.Contains(fmt.Sprint(one.Plans["count"]), "search_items_") {
				t.Errorf("the plan of the count of %s names no index: %v", one.PlanOf, one.Plans["count"])
			}
			countPlans, readPlans, lookupPlans = countPlans+len(one.Plans["count"]), readPlans+len(one.Plans["read"]), lookupPlans+len(one.Plans["lookup"])
			authorPlans += len(one.Plans["author_words"])
			for at, byTime := range one.Plans["count_by_time"] {
				if whole := one.Plans["count"][at]; matchedRows(byTime) != matchedRows(whole) || matchedRows(whole) < 0 {
					t.Errorf("%s: the count with an indexed time finds %v rows, the count %v", one.PlanOf, matchedRows(byTime), matchedRows(whole))
				}
				byTimePlans++
			}
		}
		if one.Search == "" {
			t.Logf("%s", lines.Text()[:min(len(lines.Text()), 1500)])
			continue
		}
		asked++
		if one.Got.Code != http.StatusOK || one.Got.Hits == 0 || one.Got.Pages != 1 || one.Got.PageReadyMS <= 0 || one.Got.ReadMS <= 0 || one.Got.Counts > 1 {
			t.Errorf("an answer is not whole: %s", lines.Text())
		}
		if strings.HasPrefix(one.Search, "p-") {
			lookups[one.List+" "+one.Side] += one.Got.Lookups
		}
		at := key{one.Group, one.Search, one.Mode, one.List}
		if rows[at] == nil {
			rows[at] = map[string]answered{}
		}
		rows[at][one.Side] = one.Got
		if one.Side != "delayed" {
			if reads[one.List] == nil {
				reads[one.List] = map[string]bool{}
			}
			reads[one.List][one.Search+one.Mode+one.Got.ReadText] = true
		}
	}
	if want := 4*4*2*2*2 + 4 + 4*(2*2*2+2) + 3 + 4*3*2*2*2 + 3; asked != want {
		t.Errorf("the driver asked %d times, want %d", asked, want)
	}
	counted, late := map[string]int{}, 0
	for at, sides := range rows {
		before, after := sides["before"], sides["after"]
		counted[at.search[:1]] += after.Counts
		if planted, asked := sides["delayed"]; asked && planted.Counts == 1 {
			late++
			if author := strings.HasPrefix(at.search, "a-"); planted.CountMS < 50 || !author && planted.MS < planted.PageReadyMS+50 || author && planted.PageReadyMS < 50 {
				t.Errorf("%v: the planted delay is not in the count, or the count is not where this search has it: %+v", at, planted)
			}
		}
		if strings.HasPrefix(at.search, "a-") {
			continue
		}
		if before.HitsHash != after.HitsHash || before.RanksHash != after.RanksHash || before.Total != after.Total || before.Reachable != after.Reachable || before.Capped != after.Capped {
			t.Errorf("%v answers other hits before and after: %+v, %+v", at, before, after)
		}
		if repaired := at.group == "phrase" && at.list == "one"; repaired == (before.ReadText == after.ReadText) {
			t.Errorf("%v: the two builds read by one statement: %t; only the repair of the one list for a phrase changes it", at, !repaired)
		}
	}
	for read := range reads["one"] {
		if reads["kinds"][read] {
			t.Errorf("the one list and the list for each kind read by the same statement: %s", read)
		}
	}
	if counted["s"] == 0 || counted["a"] == 0 || counted["p"] == 0 || late == 0 {
		t.Errorf("UNKNOWN: no count was timed for a saved search, a search by author or a phrase (%v), or with the planted delay (%d)", counted, late)
	}
	if countPlans == 0 || readPlans == 0 || lookupPlans == 0 {
		t.Errorf("UNKNOWN: plans of counts %d, of reads %d, of lookups %d", countPlans, readPlans, lookupPlans)
	}
	if byTimePlans == 0 {
		t.Error("UNKNOWN: no count with an indexed time was explained")
	}
	if authorPlans != 4 {
		t.Errorf("plans of the lookup of an author's items: %d, want 4", authorPlans)
	}
	if lookups["one after"] == 0 || lookups["one before"]+lookups["kinds before"]+lookups["kinds after"] > 0 {
		t.Errorf("only the repaired one list looks the rows of a phrase up first: %v", lookups)
	}
	removed, err := os.ReadFile(filepath.Join(from, "timesearch_remove.sql"))
	if err != nil {
		t.Fatal(err)
	}
	run("take the schema away", string(removed))
	t.Logf("asked %d times; counts timed: %v, with the delay: %d", asked, counted, late)
}

// The rows below the limit of a count.
func matchedRows(answer map[string]any) float64 {
	plan, _ := answer["plan"].(map[string]any)
	below, _ := plan["Plans"].([]any)
	if len(below) == 0 {
		return -1
	}
	limit, _ := below[0].(map[string]any)
	rows, held := limit["Actual Rows"].(float64)
	if !held {
		return -1
	}
	return rows
}
