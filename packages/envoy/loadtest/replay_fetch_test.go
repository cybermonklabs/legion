package main

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const rfText = "# Plan\n\nAlpha bravo charlie.\n"

type rfServer struct {
	mu       sync.Mutex
	issues   []any
	moves    int
	events   map[string][]any
	listed   map[string][]any
	versions map[string][]any
	texts    map[string]string
	blocks   map[string]any
	requests []string
}

func (s *rfServer) page(w http.ResponseWriter, r *http.Request, rows []any) {
	limit, offset := 50, 0
	if text := r.URL.Query().Get("limit"); text != "" {
		limit, _ = strconv.Atoi(text)
	}
	if text := r.URL.Query().Get("offset"); text != "" {
		offset, _ = strconv.Atoi(text)
	}
	if limit < 1 || limit > 200 {
		http.Error(w, `{"code":"INVALID_LIMIT"}`, http.StatusBadRequest)
		return
	}
	from := min(offset, len(rows))
	_ = json.NewEncoder(w).Encode(map[string]any{"items": append([]any{}, rows[from:min(from+limit, len(rows))]...), "total": len(rows), "limit": limit, "offset": offset})
}

func (s *rfServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.URL.RequestURI())
	part := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v2/"), "/")
	switch {
	case !strings.HasPrefix(r.URL.Path, "/api/v2/"):
		http.Error(w, `{"code":"ROUTE_GONE"}`, http.StatusGone)
	case len(part) == 1 && part[0] == "issues":
		s.page(w, r, s.issues)
		if s.moves > 0 {
			s.moves--
			s.issues = append(slices.Clone(s.issues[1:]), s.issues[0])
		}
	case len(part) == 3 && part[2] == "events":
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		s.page(w, r, s.events[part[1]][after:])
	case len(part) == 3 && part[0] == "issues" && part[2] == "artifacts":
		s.page(w, r, s.listed[part[1]])
	case len(part) == 3 && part[2] == "versions":
		if s.versions[part[1]] == nil {
			http.Error(w, `{"code":"ARTIFACT_DELETED"}`, http.StatusGone)
			return
		}
		s.page(w, r, s.versions[part[1]])
	case len(part) == 4 && part[2] == "versions":
		_ = json.NewEncoder(w).Encode(map[string]any{"number": part[3], "markdown": s.texts[part[1]]})
	case len(part) == 2 && part[0] == "artifacts" && r.URL.RawQuery == "include=blocks":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": part[1], "kind": "doc", "latest_version": len(s.versions[part[1]]), "blocks": s.blocks[part[1]]})
	default:
		http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
	}
}

func rfVersions(sizes ...int) []any {
	rows := make([]any, 0, len(sizes))
	for i, size := range sizes {
		rows = append(rows, map[string]any{"number": i + 1, "size": size, "created_at": mins(-200 + float64(i)/2)})
	}
	return rows
}

func rfArtifact(id string, primary bool, latest int) map[string]any {
	return map[string]any{"id": id, "name": id, "slug": id, "kind": "doc", "primary": primary, "created_at": mins(-201),
		"latest_version": latest, "latest_version_size": len(rfText), "version_count": latest}
}

func newRFServer(t *testing.T) *rfServer {
	t.Helper()
	s := &rfServer{events: map[string][]any{}, listed: map[string][]any{}, versions: map[string][]any{}, texts: map[string]string{}, blocks: map[string]any{}}
	event := func(key, typ string, minutes float64, payload any) {
		seq := int64(len(s.events[key]) + 1)
		s.events[key] = append(s.events[key], json.RawMessage(mkEvent(t, seq, key, typ, mins(minutes), sess("s1"), payload).Raw))
	}
	for n := range 201 {
		key := "PRJ-" + strconv.Itoa(n+1)
		s.issues = append(s.issues, map[string]any{"key": key, "number": n + 1})
		event(key, "issue.created", -300, issueSnap(key, "first title", "open", nil))
	}
	event("PRJ-1", "artifact.created", -201, map[string]any{"artifact": map[string]any{"id": "D2", "kind": "doc"}})
	for range 200 {
		event("PRJ-1", "comment.anchor_refreshed", -200, comment("c1", nil))
	}
	event("PRJ-1", "issue.updated", -100, issueSnap("PRJ-1", "last title", "open", nil))
	event("PRJ-1", "comment.created", -90, comment("c2", map[string]any{"anchor": map[string]any{"artifact_id": "D201", "quote": "Alpha"}}))
	sizes := make([]int, 201)
	for i := range sizes {
		sizes[i] = 1000 + i
	}
	for n := range 201 {
		id := "D" + strconv.Itoa(n+1)
		s.versions[id], s.texts[id] = rfVersions(len(rfText)), rfText
		if n == 200 {
			s.versions[id] = rfVersions(sizes...)
		}
		s.listed["PRJ-1"] = append(s.listed["PRJ-1"], rfArtifact(id, n == 0, len(s.versions[id])))
	}
	s.blocks["D201"] = []any{map[string]any{"id": "b1", "type": "heading", "from": 0, "to": 6}}
	return s
}

func rfFetch(t *testing.T, s *rfServer, out string) (replayCounts, error) {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	f := &replayFetcher{api: newAPI(srv.URL, "tok", 4), raw: filepath.Join(out, bundleRawDir), conc: 4, lg: log.New(io.Discard, "", 0)}
	return f.run(t.Context(), "PRJ", tAt, tUntil, out, nil)
}

func TestReplayFetchReadsEachListToItsLastPage(t *testing.T) {
	t.Parallel()
	s := newRFServer(t)
	s.versions["D2"] = nil
	out := t.TempDir()
	counts, err := rfFetch(t, s, out)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Issues != 201 || counts.Placeholders != 0 || counts.Documents != 200 || counts.DocsUnreadable != 0 || counts.ArtifactsUnlisted != 1 ||
		counts.VersionSizesMissing != 0 || counts.BlockMaps != 1 || counts.BlockMapsUnavailable != 0 {
		t.Fatalf("counts %+v", counts)
	}
	b, err := readBundle(out)
	if err != nil {
		t.Fatal(err)
	}
	is := b.State.Issues[0]
	last := is.Artifacts[len(is.Artifacts)-1]
	if is.Title != "last title" || last.ID != "D201" || last.Version != 201 || last.VersionSizes[200] != 1200 || last.TextVersion != 201 {
		t.Fatalf("title %q, last artifact %+v", is.Title, last)
	}
	if bm := b.State.BlockMaps["D201"]; bm == nil || bm.Version != 201 || len(bm.Blocks) != 1 || bm.Blocks[0].Text != "# Plan" {
		t.Fatalf("block map %+v", bm)
	}

	sent := len(s.requests)
	again, err := rfFetch(t, s, out)
	if err != nil || again.Issues != counts.Issues || again.Documents != counts.Documents || again.BlockMaps != 1 {
		t.Fatalf("a fetch from the kept answers: %+v, %v", again, err)
	}
	if asked := s.requests[sent:]; len(asked) != 1 || !strings.HasPrefix(asked[0], "/api/v2/artifacts/D2/versions?") {
		t.Fatalf("a fetch from the kept answers asked %q, want the deleted document alone", asked)
	}
}

func TestReplayFetchReadsAListThatChangesAgain(t *testing.T) {
	t.Parallel()
	s := newRFServer(t)
	s.moves = 1
	counts, err := rfFetch(t, s, t.TempDir())
	if err != nil || counts.Issues != 201 {
		t.Fatalf("%d issues, want 201: %v", counts.Issues, err)
	}
	s.moves = 1 << 10
	if counts, err = rfFetch(t, s, t.TempDir()); err == nil || !strings.Contains(err.Error(), "/api/v2/issues: the list kept changing") {
		t.Fatalf("a list that never stands still: %d issues, %v", counts.Issues, err)
	}
}

func TestReplayFetchRefusesTheAnswersOfAnOlderFetch(t *testing.T) {
	t.Parallel()
	for rel, body := range map[string]string{
		"issues.json":          `[{"key":"PRJ-1"}]`,
		"events/PRJ-1/0.json":  `[]`,
		"artifacts/PRJ-1.json": `[{"id":"D1","kind":"doc","versions":[{"number":1}]}]`,
		"blocks/D201.json":     `[{"id":"b1","from":0,"to":6}]`,
	} {
		out := t.TempDir()
		if err := writeFileAtomic(filepath.Join(out, bundleRawDir, filepath.FromSlash(rel)), []byte(body)); err != nil {
			t.Fatal(err)
		}
		_, err := rfFetch(t, newRFServer(t), out)
		if err == nil || !strings.Contains(err.Error(), rel) || !strings.Contains(err.Error(), "fetch again into an empty -out directory") {
			t.Errorf("%s of an older fetch: %v, want a refusal that names it", rel, err)
		}
		if _, err := os.Stat(filepath.Join(out, bundleMetaFile)); err == nil {
			t.Errorf("%s of an older fetch still made a bundle", rel)
		}
	}
}

func TestReplayFetchStopsAtAnEventPageThatDoesNotAdvance(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"total": 5, "items": []map[string]any{{"id": 1, "seq": 1, "issue_key": "PRJ-1",
			"type": "issue.updated", "actor": sessionActor("s"), "payload": map[string]any{}, "created_at": "2026-01-02T10:00:00Z"}}})
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := &replayFetcher{api: newAPI(srv.URL, "token", 1), raw: t.TempDir(), conc: 1, lg: log.New(io.Discard, "", 0)}
	if _, err := f.fetchLog(ctx, "PRJ-1", 1, time.Now()); err == nil || !strings.Contains(err.Error(), "its last event is 1, and the page starts after 1") {
		t.Errorf("a server that answers event 1 after event 1: %v, want a refusal that names both", err)
	}
}

func TestReplayFetchWritesNothingForAnIDThatIsAPath(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"", ".", "..", "../x", "a/b", "a/", "/a", "a/.."} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/versions") {
				_, _ = io.WriteString(w, `{"items":[],"total":0,"markdown":"text"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total": 1, "items": []map[string]any{{"id": id, "created_at": "2026-01-02T10:00:00Z"}}})
		}))
		defer srv.Close()
		out := t.TempDir()
		f := &replayFetcher{api: newAPI(srv.URL, "token", 1), raw: filepath.Join(out, "a", "b", bundleRawDir), conc: 1, lg: log.New(io.Discard, "", 0)}
		_, listed := f.artifactsAt(t.Context(), "PRJ-1", time.Now())
		_, _, read := f.docText(t.Context(), id, 1)
		anchored := &replayState{Issues: []replayIssue{{Comments: []replayComment{{Anchor: &replayAnchor{ArtifactID: id}}}}}}
		_, blocks := f.fetchBlockMaps(t.Context(), anchored, nil, nil)
		for what, err := range map[string]error{"the list of its versions": listed, "the text of a version": read, "its blocks": blocks} {
			if err == nil || !strings.Contains(err.Error(), "is no file name") {
				t.Errorf("%s of an artifact with the id %q: %v, want a refusal", what, id, err)
			}
		}
		var written []string
		if err := filepath.WalkDir(out, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				written = append(written, strings.TrimPrefix(path, f.raw+"/"))
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if want := []string{artifactsFile("PRJ-1")}; !slices.Equal(written, want) {
			t.Errorf("for the id %q the fetch wrote %q, want %q, the list that names it, alone", id, written, want)
		}
	}
}
