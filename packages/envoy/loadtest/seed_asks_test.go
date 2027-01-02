package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func readCommittedAsksCensus(t *testing.T) (asksCensus, []byte) {
	t.Helper()
	body, err := os.ReadFile("asks-census-2026-12-03.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := decodeAsksCensus(body, false)
	if err != nil {
		t.Fatal(err)
	}
	return c, body
}

const stackSeedWithStubbedServices = `
set -euo pipefail
source "$1/stack.sh"
running() { [ "$1" = postgres ]; }
postgres_locks_check() { :; }
stop_one() { :; }
start_dispatch() { :; }
sql() {
  case "$2" in
    "select count(*) from pg_database where datname = 'dispatch_seed'") grep -cx dispatch_seed "$ROOT/databases" || true ;;
    'drop database if exists '*) sed -i "/^${2##* }\$/d" "$ROOT/databases" ;;
    'create database '*) printf '%s\n' "${2##* }" >>"$ROOT/databases" ;;
    *) printf 'unexpected SQL: %s\n' "$*" >&2; return 1 ;;
  esac
}
cmd_seed --force --asks-census "$1/asks-census-2026-12-03.json"
`

func TestAStackKeepsItsSeedWhenItCannotStoreTheCensus(t *testing.T) {
	const asLoadgen = "STACK_SEED_TEST_AS_LOADGEN"
	if os.Getenv(asLoadgen) != "" {
		if err := runSeedAsks(flag.Args()[1:]); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Parallel()
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := runSeedAsks([]string{"--census", filepath.Join(here, "asks-census-2026-12-03.json"), "--plan-only"}); err != nil {
		t.Errorf("a plain --plan-only refused the committed census: %v", err)
	}
	record, err := os.ReadFile("testdata/build-record-migrate-step.json")
	if err != nil {
		t.Fatal(err)
	}
	var build map[string]any
	if err := json.Unmarshal(record, &build); err != nil {
		t.Fatal(err)
	}
	build["dispatch_binary_sha256"] = fmt.Sprintf("%x", sha256.Sum256(nil))
	if record, err = json.Marshal(build); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	seed := map[string]string{
		"databases": "dispatch\ndispatch_seed\n", "seed.meta.json": "{}\n", "seed.json": "{}\n",
		"seed-ask-ids.json": "{}\n", "seed-readers.txt": "reader\n",
	}
	files := maps.Clone(seed)
	files["stack.json"], files["bin/envoy-dispatch.json"], files["bin/envoy-dispatch"] = "{}\n", string(record), ""
	files["bin/loadgen"] = "#!/usr/bin/env bash\nif [ \"$1\" = seed-asks ]; then " + asLoadgen + "=1 exec '" + self +
		"' -test.run='^" + t.Name() + "$' -- \"$@\"; fi\n"
	for _, dir := range []string{"bin", "logs", "tmp"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-c", stackSeedWithStubbedServices, "stack.sh", here)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root, "TMPDIR=" + root, "LOADTEST_ROOT=" + root, "LOADTEST_PG_BINDIR=" + root}
	said, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(said), "nothing was written") {
		t.Errorf("stack.sh seed on the committed census: %v, want the refusal that nothing was written:\n%.2000s", err, said)
	}
	for name, want := range seed {
		if got, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(got) != want {
			t.Errorf("%s after the refusal = %q, %v, want the old seed's %q", name, got, err, want)
		}
	}
}

func TestTheAsksCensusReadsItsOneShape(t *testing.T) {
	t.Parallel()
	c, body := readCommittedAsksCensus(t)
	if c.Date != "2026-12-03" || c.Populations["ask_replies"].Max != 299 || c.Populations["issue_asks"].Members != 17663 || c.Populations["thread_body_bytes"].Max != 354018 || c.Open.Total != 162 || c.Open.Agent != 9 || c.Largest.Issue != 1261786 {
		t.Fatalf("wrong census values: %+v", c)
	}
	if c.References == nil || len(c.References.Largest) != 20 || c.References.Ordinary.Max != 91 || c.References.Largest[0].total() != 12881 {
		t.Fatalf("the committed census's references: %+v", c.References)
	}
	p, err := makeAskSeedPlan(c, previewAskSeed())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.ordinaryRefs) != 2000 || p.ordinaryRefs[len(p.ordinaryRefs)-1].count != 91 ||
		len(p.largestRefs) != 20 || p.issues[len(p.issues)-1].count.count != 324 {
		t.Fatal("committed census plan did not preserve the ordinary maximum, largest references or largest issue")
	}
	for _, row := range []struct {
		max     int
		refused bool
	}{
		{contracts.DispatchEventBodyMax - len(seedAnswerOption), false},
		{contracts.DispatchEventBodyMax - len(seedAnswerOption) + 1, true},
	} {
		longest := c
		longest.Populations = maps.Clone(c.Populations)
		questions := longest.Populations["ask_question_bytes"]
		questions.Max = row.max
		longest.Populations["ask_question_bytes"] = questions
		_, err := makeAskSeedPlan(longest, previewAskSeed())
		if refused := err != nil && strings.Contains(err.Error(), "ask_question_bytes"); refused != row.refused || !refused && err != nil {
			t.Fatalf("a census whose longest question is %d bytes: %v, want refused %v", row.max, err, row.refused)
		}
	}
	var full map[string]json.RawMessage
	if err := json.Unmarshal(body, &full); err != nil {
		t.Fatal(err)
	}
	full["references"] = json.RawMessage("null")
	unmeasured, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeAsksCensus(unmeasured, false); err == nil || !strings.Contains(err.Error(), "references") {
		t.Fatalf("a census without references: %v, want references refusal", err)
	}
	if _, err := decodeAsksCensus(unmeasured, true); err != nil {
		t.Fatalf("a census without references, for planning: %v", err)
	}
	for _, row := range []struct{ name, old, replacement, refusal string }{
		{"missing", `"references":null`, `"unknown":null`, "references"},
		{"unknown", `"references":null`, `"references":null,"unknown":1`, "unknown"},
		{"missing nested", `"members":13714,`, ``, "members"},
		{"unknown nested", `"members":13714,`, `"members":13714,"unknown":1,`, "unknown"},
		{"null number", `"members":13714,`, `"members":null,`, "members"},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := strings.Replace(string(unmeasured), row.old, row.replacement, 1)
			if changed == string(unmeasured) {
				t.Fatalf("the census holds no %s", row.old)
			}
			_, err := decodeAsksCensus([]byte(changed), true)
			if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("got %v, want refusal naming %s", err, row.refusal)
			}
		})
	}
	ref, err := json.Marshal(referenceCensus{Ordinary: censusDistribution{Members: 200, WithNone: 20, P25: 1, P50: 2, P75: 3, P90: 4, P99: 5, Max: 6}, Largest: slices.Repeat([]referenceCensusNode{{Edges: []referenceKindCount{{Kind: "comment", Count: 6}}}}, 20)})
	if err != nil {
		t.Fatal(err)
	}
	full["references"] = ref
	complete, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	c, err = decodeAsksCensus(complete, false)
	if err != nil || len(c.References.Largest) != 20 || c.References.Ordinary.Max != 6 {
		t.Fatalf("complete census: %+v, %v", c, err)
	}
	oversized := strings.Replace(string(complete), `"p99":5,"max":6}`, `"p99":5,"max":7}`, 1)
	if _, err := decodeAsksCensus([]byte(oversized), false); err == nil || !strings.Contains(err.Error(), "references.largest[0]") {
		t.Fatalf("ordinary maximum above the largest reference target: %v", err)
	}
}

func TestTheSeedFollowsEachCensusDistribution(t *testing.T) {
	t.Parallel()
	d := censusDistribution{Members: 1000, WithNone: 30, P10: 2, P25: 4, P50: 8, P75: 16, P90: 24, P99: 52, Max: 100}
	for _, n := range []int{200, 1000} {
		t.Run(fmt.Sprintf("synthetic/%d", n), func(t *testing.T) {
			got, err := censusRanks(d, n)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != n || !slices.IsSorted(got) || got[n-1] != 100 || slices.IndexFunc(got, func(count int) bool { return count != 0 }) != 30*n/1000 {
				t.Fatalf("bad size, order, zeros or maximum: %v", got)
			}
			for _, q := range []struct{ pct, want int }{{10, 2}, {25, 4}, {50, 8}, {75, 16}, {90, 24}, {99, 52}} {
				if count := got[(q.pct*n+99)/100-1]; count != q.want {
					t.Errorf("p%d = %d, want %d", q.pct, count, q.want)
				}
			}
			if count := got[n*3/8-1]; count != 6 {
				t.Errorf("between p25 and p50: got %d, want 6", count)
			}
		})
	}
	c, _ := readCommittedAsksCensus(t)
	c.Populations["references"] = c.References.Ordinary
	for _, population := range append(slices.Clone(askCensusPopulations), "references") {
		t.Run(population, func(t *testing.T) {
			dist := c.Populations[population]
			ranks, err := censusRanks(dist, dist.Members)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.IsSorted(ranks) || censusDistributionOf(ranks) != dist {
				t.Fatalf("ranks produced %+v, want %+v in ascending order", censusDistributionOf(ranks), dist)
			}
		})
	}
	counts, err := censusRanks(d, 200)
	if err != nil {
		t.Fatal(err)
	}
	tenLargestOnly := func(i, count int) int {
		if i >= len(counts)-10 {
			return count
		}
		return 0
	}
	for _, row := range []struct {
		name, population, refusal string
		actual                    func(int, int) int
		bytes                     int
		largestBytes              int
	}{
		{"right maximum, ordinary short", "thread_replies", "thread_replies", func(i, count int) int {
			if i == 199 {
				return count
			}
			return max(0, count-1)
		}, 500, 0},
		{"ten largest threads only", "thread_replies", "thread_replies", tenLargestOnly, 500, 0},
		{"ten largest asks only", "ask_replies", "ask_replies", tenLargestOnly, 500, 0},
		{"ten largest issues only", "issue_asks", "issue_asks", tenLargestOnly, 500, 0},
		{"right counts, short bodies", "ask_replies", "bytes", func(i, count int) int { return count }, 1, 0},
		{"short largest thread", "thread_replies", "360319", func(i, count int) int { return count }, 500, 360319},
		{"right twenty largest references, short p90", "references", "p90", func(i, count int) int {
			if i == 179 {
				return count - 1
			}
			return count
		}, 500, 0},
		{"all ordinary at p99", "references", "references", func(i, count int) int {
			if i == 199 {
				return count
			}
			return 52
		}, 500, 0},
		{"one wrong node", "references", "member-91", func(i, count int) int {
			if i == 91 {
				return count + 1
			}
			return count
		}, 500, 0},
		{"at census quantiles", "references", "", func(i, count int) int { return count }, 500, 0},
		{"empty sample", "references", "empty", nil, 500, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var sample []seedObservation
			if row.actual != nil {
				for i, count := range counts {
					check := askSeedCheck{Member: fmt.Sprintf("member-%d", i), Counts: []seedCount{{Population: row.population, Field: "replies", Want: count, Rank: i + 1, Members: len(counts)}}, TextBytes: 500}
					if i == len(counts)-1 {
						check.MinBytes = row.largestBytes
					}
					sample = append(sample, seedObservation{Check: check, Counts: []int{row.actual(i, count)}, Bytes: 500, TextBytes: row.bytes})
				}
			}
			if row.name == "right twenty largest references, short p90" {
				for i := range 20 {
					check := askSeedCheck{Member: fmt.Sprintf("largest-%d", i), Largest: true,
						Counts: []seedCount{{Population: "references", Field: "links", Want: 100}}}
					sample = append(sample, seedObservation{Check: check, Counts: []int{100}, Bytes: 500})
				}
			}
			err := checkSeedSample(sample)
			if row.refusal == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("got %v, want refusal naming %s", err, row.refusal)
			}
		})
	}
}

func TestTheSeedTakesADocumentsTopicFromItsCreate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, artifact, topic string }{
		{"project and slug answered", `{"id":"document-1","slug":"stored-md","project":"LGB"}`, "notifications.dispatch.document.LGB.stored-md.>"},
		{"no project answered", `{"id":"document-1","slug":"stored-md"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v2/projects/LGA/artifacts" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				if _, err := fmt.Fprintf(w, `{"artifact":%s}`, tc.artifact); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			writer := askSeedWriter{api: newAPI(srv.URL, "test", 1)}
			got, err := writer.writeOwner(t.Context(), plannedAskOwner{project: "LGA", name: "ask-seed-document-0000"}, false, censusLargestBytes{})
			if (err != nil) != (tc.topic == "") || got.topic != tc.topic {
				t.Errorf("topic %q, error %v; want topic %q", got.topic, err, tc.topic)
			}
		})
	}
}

func TestTheReadBackFailsForAShortLargestObject(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/asks/ask-largest" || r.URL.Query().Get("include") != "thread" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		if _, err := fmt.Fprint(w, `{"id":"ask-largest","question":"x","thread":{"replies":[{"body":"x"},{"body":"x"}],"edits":[],"answers":[]}}`); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	err := verifySeedAsks(context.Background(), newAPI(srv.URL, "test", 1), []askSeedCheck{{
		Member: "ask-largest", Path: "/api/v2/asks/ask-largest?include=thread", Largest: true,
		Counts: []seedCount{{Population: "ask_replies", Field: "thread.replies", Want: 3}},
	}})
	for _, want := range []string{"ask-largest", "ask_replies", "got 2", "want 3"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want refusal naming %s", err, want)
		}
	}
	err = verifySeedAsks(context.Background(), newAPI(srv.URL, "test", 1), []askSeedCheck{{
		Member: "ask-largest", Path: "/api/v2/asks/ask-largest?include=thread", TextBytes: 30,
		Counts: []seedCount{{Population: "ask_replies", Field: "thread.replies", Want: 2}},
	}})
	if err == nil || !strings.Contains(err.Error(), "got 3 answer text bytes, want at least 27") {
		t.Fatalf("got %v, want short text refusal despite sufficient total response bytes", err)
	}
}

func TestTheReadBackCountsLargestReferenceKinds(t *testing.T) {
	t.Parallel()
	const ref = "dispatch://LGA/artifact/notes"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/references" || r.URL.Query().Get("to") != ref {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		answer := `{"to":{"kind":"artifact"},"total":null,"next":"/api/v2/references?page_token=second&to=dispatch%3A%2F%2FLGA%2Fartifact%2Fnotes","items":[{"node":{"kind":"comment"},"links":[{"kind":"mentions","node":{"kind":"block","parent":{"kind":"comment"}}},{"kind":"owned_by","node":{"kind":"comment"}}]}]}`
		if r.URL.Query().Get("page_token") == "second" {
			answer = `{"to":{"kind":"artifact"},"total":null,"next":null,"items":[{"node":{"kind":"artifact"},"links":[{"kind":"mentions","node":{"kind":"block","parent":{"kind":"artifact"}}}]}]}`
		}
		if _, err := fmt.Fprint(w, answer); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "test", 1)
	counts := []seedCount{
		{Population: "references", Field: "links", Want: 3},
		{Population: "references_comment_block", Field: "links:comment_block", Want: 1},
		{Population: "references_block", Field: "links:block", Want: 2},
		{Population: "references_comment", Field: "links:comment", Want: 1},
	}
	if err := verifySeedAsks(t.Context(), a, []askSeedCheck{seedReferenceCheck(ref, true, counts)}); err != nil {
		t.Fatal(err)
	}
	counts[1].Want = 2
	err := verifySeedAsks(t.Context(), a, []askSeedCheck{seedReferenceCheck(ref, true, counts)})
	for _, want := range []string{ref, "references_comment_block", "got 1, want 2"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, want refusal naming %s", err, want)
		}
	}
}

func TestTheReadBackReadsEveryPageOfAList(t *testing.T) {
	t.Parallel()
	const rows = 450
	served := rows
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		limit, start := 50, 0
		if text := query.Get("limit"); text != "" {
			limit, _ = strconv.Atoi(text)
		}
		if limit < 1 || limit > 200 {
			http.Error(w, `{"code":"INVALID_LIMIT"}`, http.StatusBadRequest)
			return
		}
		answer := map[string]any{"total": rows}
		switch before := query.Get("before"); {
		case query.Get("state") != "dismissed":
			start, _ = strconv.Atoi(query.Get("offset"))
		case before != "":
			at, id, _ := strings.Cut(before, ",")
			last, _ := strconv.Atoi(id)
			if at != fmt.Sprintf("at-%d", last) {
				t.Errorf("a page before %q, which no row has", before)
			}
			start = last + 1
			fallthrough
		default:
			answer["total"] = nil
		}
		items := []map[string]any{}
		for n := start; n < min(start+limit, served); n++ {
			items = append(items, map[string]any{"thread_id": strconv.Itoa(n), "dismissed_at": fmt.Sprintf("at-%d", n), "subject": "ten  bytes",
				"waiting_on": []string{"agent", "human"}[n%2], "waiting_on_person": fmt.Sprintf("person-%d", n%7)})
		}
		answer["items"] = items
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "test", 1)
	checks := []askSeedCheck{
		{Member: "every open ask", Path: "/api/v2/asks?state=open", Largest: true, TextBytes: 10 * rows, Counts: []seedCount{
			{Population: "open_asks", Field: "items", Want: rows}, {Population: "open_asks_human", Field: "waiting_on:human", Want: rows / 2},
			{Population: "open_asks_people", Field: "waiting_on_person", Want: 7}}},
		{Member: "reader", Path: "/api/v2/me/threads?state=dismissed", Largest: true, Counts: []seedCount{{Population: "reader_threads_dismissed", Field: "items", Want: rows}}},
	}
	if err := verifySeedAsks(t.Context(), a, checks); err != nil {
		t.Fatal(err)
	}
	served = 300
	if err := verifySeedAsks(t.Context(), a, checks[:1]); err == nil || !strings.Contains(err.Error(), "300 of its 450 rows") {
		t.Errorf("a list that ends early gave %v", err)
	}
	if err := verifySeedAsks(t.Context(), a, checks[1:]); err == nil || !strings.Contains(err.Error(), "got 300, want 450") {
		t.Errorf("a short list with no total gave %v", err)
	}
}
