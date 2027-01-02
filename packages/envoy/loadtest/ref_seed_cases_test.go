package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestMakeRefPlan uses a small independent sample, not the production capture.
func TestMakeRefPlan(t *testing.T) {
	seed := seedFile{Issues: []seedIssue{
		{Key: "LGA-2", Project: "LGA"}, {Key: "LGB-2", Project: "LGB"},
		{Key: "LGA-1", Project: "LGA"}, {Key: "LGD-9", Project: "LGD"},
		{Key: "LGA-3", Project: "LGA"}, {Key: "LGC-7", Project: "LGC"},
		{Key: "LGA-4", Project: "LGA"}, {Key: "OTHER-1", Project: "OTHER"},
	}}
	sample := [][]int{{1, 3}, {2}, {}}
	plan, err := makeRefPlan(seed, sample)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.targets) < 3 || !slices.Equal(plan.lga, []string{"LGA-1", "LGA-2", "LGA-3", "LGA-4"}) || len(plan.sources) != 4 {
		t.Fatalf("plan: %d targets, source keys %v, %d source entries; want targets and the four LGA issues", len(plan.targets), plan.lga, len(plan.sources))
	}
	hosts := map[string]int{"LGB-2": 0, "LGC-7": 0, "LGD-9": 0}
	for i, target := range plan.targets {
		if _, ok := hosts[target.issue]; !ok || target.n != i {
			t.Fatalf("target %d points to index %d on %s, want its own index and one of the reference hosts", i, target.n, target.issue)
		}
		hosts[target.issue]++
		if target.versions < 1 || target.versions > 3 || len(target.writers) < 1 || len(target.writers) > 3 ||
			len(target.order) != target.versions || target.order[0] != target.writers[0] {
			t.Fatalf("target %d has versions %d, order %v, writers %v; want sampled versions and a first writer who creates the document", i, target.versions, target.order, target.writers)
		}
		for _, writer := range target.writers {
			if writer < 0 || writer >= refWriterPool {
				t.Fatalf("target %d selects writer %d outside the writer pool", i, writer)
			}
		}
		for _, writer := range target.order {
			if !slices.Contains(target.writers, writer) {
				t.Fatalf("target %d assigns writer %d outside its selected pool %v", i, writer, target.writers)
			}
		}
	}
	for host, count := range hosts {
		if count == 0 {
			t.Errorf("no target uses fixture host %s", host)
		}
	}
	for key, want := range map[string]int{"LGA-1": 2, "LGA-2": 1, "LGA-3": 0, "LGA-4": 2} {
		refs := plan.sources[key]
		if len(refs) != want {
			t.Errorf("%s cites %v, want %d targets", key, refs, want)
		}
		seen := map[int]bool{}
		for _, index := range refs {
			if index < 0 || index >= len(plan.targets) || seen[index] {
				t.Errorf("%s cites unavailable or repeated target %d", key, index)
			}
			seen[index] = true
		}
	}
	if again, err := makeRefPlan(seed, sample); err != nil || !reflect.DeepEqual(again, plan) {
		t.Fatalf("the same sample and issue keys produced a different seed: %v", err)
	}
}

// TestRefWriterAuthorBytes pins the padding: a version row's author list must encode to the bytes
// production's does, or the answers are smaller than production's.
func TestRefWriterAuthorBytes(t *testing.T) {
	for w := range refWriterPool {
		b, err := json.Marshal([]refActor{refWriter(w)})
		if err != nil {
			t.Fatal(err)
		}
		if len(b) != 231 {
			t.Fatalf("the author list of writer %d encodes to %d bytes, want %d", w, len(b), 231)
		}
	}
}

// TestRefSeedTakesALandedWriteAsMade: a write of the reference seed that landed before its answer
// was lost (409 KEY_COMMITTED) made its version, so the seed counts it and goes on to the next
// write; a refusal still stops the seed. The read of the document's token before each later
// version (refDocumentToken) is keyless, and the fake answers it as Dispatch does, so keys holds
// the keyed writes alone.
func TestRefSeedTakesALandedWriteAsMade(t *testing.T) {
	p := refPlan{
		targets: []refTarget{{n: 0, issue: "LGB-1", versions: 3, writers: []int{0}, order: []int{0, 0, 0}}},
		sources: map[string][]int{"LGA-1": {0}},
		lga:     []string{"LGA-1"},
	}
	landed := map[string]bool{"refs-t0-v2": true, "refs-s-LGA-1": true}
	var mu sync.Mutex
	var keys []string
	refused := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.String() == "/api/v2/artifacts/a?include=text" {
			_, _ = io.WriteString(w, `{"token":"t"}`)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		if key != "" {
			keys = append(keys, key)
		}
		refuse := key == refused
		mu.Unlock()
		switch {
		case landed[key]:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "landed", "code": "KEY_COMMITTED"})
		case refuse:
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "closed", "code": "ISSUE_CLOSED"})
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"artifact":{"id":"a"}}`)
		}
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "token", 2)
	ctx := t.Context()
	versions, err := writeRefTargets(ctx, a, p)
	if err != nil || versions != 3 {
		t.Fatalf("the targets wrote %d versions (%v), want all 3: the landed version 2 is made", versions, err)
	}
	issues, cites, err := writeRefSources(ctx, a, p)
	if err != nil || issues != 1 || cites != 1 {
		t.Fatalf("the sources wrote %d issues citing %d (%v), want the landed one", issues, cites, err)
	}
	if want := []string{"refs-t0-v1", "refs-t0-v2", "refs-t0-v3", "refs-s-LGA-1"}; !slices.Equal(keys, want) {
		t.Errorf("the seed sent %v, want each write once: %v", keys, want)
	}
	mu.Lock()
	refused = "refs-t0-v3"
	mu.Unlock()
	if _, err := writeRefTargets(ctx, a, p); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("a 409 ISSUE_CLOSED gave %v, want the seed stopped naming the status", err)
	}
}

// TestRefSeedReadsBackTheDocumentALandedFirstVersionMade: a first version that landed with no
// answer to give (409 KEY_COMMITTED) made the document, but no earlier version gave its id, so the
// seed reads the issue's documents back and takes the id of the one with the target's name. The
// later versions read their base from that document. The fake lists another document first, and
// answers a token read of no other id, so the seed can only go on with the id of the right name.
func TestRefSeedReadsBackTheDocumentALandedFirstVersionMade(t *testing.T) {
	p := refPlan{
		targets: []refTarget{{n: 0, issue: "LGB-1", versions: 3, writers: []int{0}, order: []int{0, 0, 0}}},
	}
	landed := map[string]bool{"refs-t0-v1": true}
	var mu sync.Mutex
	var writes, reads []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			mu.Lock()
			reads = append(reads, r.URL.RequestURI())
			mu.Unlock()
			switch r.URL.Path {
			case "/api/v2/artifacts":
				_, _ = io.WriteString(w, `{"items":[{"id":"other","name":"ref-target-0-md"},{"id":"d","name":"ref-target-0.md"}],"total":2,"next":null}`)
			case "/api/v2/artifacts/d":
				_, _ = io.WriteString(w, `{"token":"t"}`)
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":"no such document","code":"NOT_FOUND"}`)
			}
			return
		}
		if r.URL.RequestURI() != "/api/v2/artifacts?issue=LGB-1" {
			t.Errorf("a version was sent to %s, want the one address of uploads and its issue", r.URL.RequestURI())
		}
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		writes = append(writes, key)
		mu.Unlock()
		if landed[key] {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "landed", "code": "KEY_COMMITTED"})
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"artifact":{"id":"d"}}`)
	}))
	defer srv.Close()

	versions, err := writeRefTargets(t.Context(), newAPI(srv.URL, "token", 2), p)
	if err != nil || versions != 3 {
		t.Fatalf("the targets wrote %d versions (%v), want all 3: the landed version 1 is made, and versions 2 and 3 read the document it made", versions, err)
	}
	if want := []string{"refs-t0-v1", "refs-t0-v2", "refs-t0-v3"}; !slices.Equal(writes, want) {
		t.Errorf("the seed sent %v, want each version once: %v", writes, want)
	}
	if want := []string{"/api/v2/artifacts?issue=LGB-1&slug=ref-target-0.md", "/api/v2/artifacts/d?include=text", "/api/v2/artifacts/d?include=text"}; !slices.Equal(reads, want) {
		t.Errorf("the seed read %v, want the issue's documents read back once, then the token of the one named %s before versions 2 and 3: %v",
			reads, "ref-target-0.md", want)
	}
}

// A committed middle version gives no ID; the following write still uses the first document.
func TestRefSeedGoesOnPastALandedVersionToTheDocumentItAlreadyKnows(t *testing.T) {
	p := refPlan{
		targets: []refTarget{{n: 0, issue: "LGB-1", versions: 3, writers: []int{0}, order: []int{0, 0, 0}}},
	}
	landed := map[string]bool{"refs-t0-v2": true}
	var mu sync.Mutex
	var writes, reads []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			mu.Lock()
			reads = append(reads, r.URL.Path)
			mu.Unlock()
			_, _ = io.WriteString(w, `{"token":"t"}`)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		writes = append(writes, key)
		mu.Unlock()
		if landed[key] {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "landed", "code": "KEY_COMMITTED"})
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"artifact":{"id":"a"}}`)
	}))
	defer srv.Close()

	versions, err := writeRefTargets(t.Context(), newAPI(srv.URL, "token", 2), p)
	if err != nil || versions != 3 {
		t.Fatalf("the targets wrote %d versions (%v), want all 3: the landed version 2 is made, and version 3 reads the document version 1 created", versions, err)
	}
	if want := []string{"refs-t0-v1", "refs-t0-v2", "refs-t0-v3"}; !slices.Equal(writes, want) {
		t.Errorf("the seed sent %v, want each version once: %v", writes, want)
	}
	if want := []string{"/api/v2/artifacts/a", "/api/v2/artifacts/a"}; !slices.Equal(reads, want) {
		t.Errorf("the seed read %v, want the document's token read before versions 2 and 3: %v", reads, want)
	}
}

func TestRefsReadsEveryPageOfAnIssuesReferences(t *testing.T) {
	t.Parallel()
	const members, links = 230, 3
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.URL.Path != "/api/v2/issues/LGA-1/references" {
			http.NotFound(w, r)
			return
		}
		rows := map[string]int{"members": members, "links": links, "linked_from": 0}[query.Get("relation")]
		limit, _ := strconv.Atoi(query.Get("limit"))
		offset, _ := strconv.Atoi(query.Get("offset"))
		if limit < 1 || limit > 200 {
			http.Error(w, `{"code":"INVALID_LIMIT"}`, http.StatusBadRequest)
			return
		}
		items := []map[string]any{}
		for n := offset; n < min(offset+limit, rows); n++ {
			row := map[string]any{"name": strconv.Itoa(n), "kinds": []string{"mentions"}}
			if query.Get("relation") == "members" {
				row["artifact"] = map[string]any{"version_count": 29}
			}
			items = append(items, row)
		}
		w.Header().Set("ETag", fmt.Sprintf("%q", query.Get("relation")+strconv.Itoa(offset)))
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": rows})
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "token", 1)
	sf := seedFile{Issues: []seedIssue{{Key: "LGA-1", Project: "LGA"}}}
	out := filepath.Join(t.TempDir(), "refs.tsv")
	if err := refsFetch(t.Context(), a, sf, out); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var pages []string
	for line := range strings.Lines(string(raw)) {
		fields := strings.Split(line, "\t")
		pages = append(pages, strings.Join(fields[:4], " "))
	}
	if want := []string{"LGA-1 members 0 200", "LGA-1 members 200 200", "LGA-1 links 0 200", "LGA-1 linked_from 0 200"}; !slices.Equal(pages, want) {
		t.Errorf("refs-fetch read %v, want %v", pages, want)
	}
	if err := refsShape(t.Context(), a, sf); (err == nil) != refWithin(members*29, refProdRows, refShapeBand) {
		t.Errorf("refs-shape over %d versions gave %v, want production's %d within %.0f%%", members*29, err, refProdRows, refShapeBand*100)
	}
	bare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"members":[],"links":[],"linked_from":[]}`)
	}))
	defer bare.Close()
	if err := refsFetch(t.Context(), newAPI(bare.URL, "token", 1), sf, out); err == nil || !strings.Contains(err.Error(), "the members of LGA-1: no items and total") {
		t.Errorf("refs-fetch over an answer that is no list gave %v", err)
	}
	if err := refsShape(t.Context(), newAPI(bare.URL, "token", 1), sf); err == nil || !strings.Contains(err.Error(), "no items and total") {
		t.Errorf("refs-shape over an answer that is no list gave %v", err)
	}
}
