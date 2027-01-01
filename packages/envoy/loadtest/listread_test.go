package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func pagedList(t *testing.T, rows int) *api {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		most := 200
		if strings.HasPrefix(r.URL.Query().Get("include"), "thread") {
			most = 20
		}
		if limit < 1 || limit > most {
			http.Error(w, `{"code":"INVALID_LIMIT"}`, http.StatusBadRequest)
			return
		}
		items := []int{}
		for n := offset; n < min(offset+limit, rows); n++ {
			items = append(items, n)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "total": rows, "limit": limit, "offset": offset})
	}))
	t.Cleanup(srv.Close)
	return newAPI(srv.URL, "token", 1)
}

func TestAListIsReadToItsLastPage(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/v2/issues/LS-1/comments?artifact=a", "/api/v2/issues/LS-1/asks?include=thread,mark"} {
		for _, rows := range []int{0, 1, 200, 201, 450} {
			got, err := readList[int](t.Context(), pagedList(t, rows), path, who{})
			if err != nil || len(got) != rows {
				t.Fatalf("%s: a list of %d rows read as %d: %v", path, rows, len(got), err)
			}
			for n, row := range got {
				if row != n {
					t.Fatalf("%s: row %d of %d reads %d", path, n, rows, row)
				}
			}
		}
	}
}

func TestEachReaderRefusesAListThatIsNotWhole(t *testing.T) {
	t.Parallel()
	const (
		served   = 2
		eventLog = "replay-fetch's event log"
		longer   = "longer than its total"
	)
	fetcher := func(t *testing.T, a *api) *replayFetcher {
		return &replayFetcher{api: a, raw: t.TempDir(), conc: 1, lg: log.New(io.Discard, "", 0)}
	}
	readers := map[string]func(t *testing.T, a *api, url string) error{
		"readList": func(t *testing.T, a *api, _ string) error {
			_, err := readList[json.RawMessage](t.Context(), a, "/api/v2/issues/LGA-1/comments", who{})
			return err
		},
		"refs-fetch": func(t *testing.T, a *api, _ string) error {
			return refsFetch(t.Context(), a, seedFile{Issues: []seedIssue{{Key: "LGA-1"}}}, filepath.Join(t.TempDir(), "refs.tsv"))
		},
		"refs-census": func(t *testing.T, a *api, address string) error {
			base, err := url.Parse(address)
			if err != nil {
				t.Fatal(err)
			}
			client := &refsCensusClient{base: base, http: a.client, limiter: rate.NewLimiter(rate.Inf, 1)}
			_, _, err = client.edges(t.Context(), "dispatch://LGA-1", nil)
			return err
		},
		"replay-fetch's lists": func(t *testing.T, a *api, _ string) error {
			_, err := fetcher(t, a).wholeList(t.Context(), "/api/v2/issues", "/api/v2/issues?project=PRJ&")
			return err
		},
		eventLog: func(t *testing.T, a *api, _ string) error {
			lg, err := fetcher(t, a).fetchLog(t.Context(), "PRJ-1", 1, time.Now())
			if err == nil && len(lg.Events) != served {
				t.Errorf("the log holds %d events, want the %d served", len(lg.Events), served)
			}
			return err
		},
	}
	for _, list := range []struct {
		name  string
		total any
		items bool
		want  string
	}{
		{"whole", served, true, ""},
		{"shorter than its total", served + 1, true, "2 of its 3 rows|kept changing"},
		{longer, served - 1, true, "2 of its 1 rows|kept changing"},
		{"without a total", nil, true, "no items and total"},
		{"without items", 0, false, "no items and total"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			offset, _ := strconv.Atoi(query.Get("offset"))
			after, _ := strconv.Atoi(query.Get("after"))
			answer := map[string]any{"total": list.total}
			if total, counted := list.total.(int); counted {
				answer["total"] = total - after
			}
			if list.items {
				items := []map[string]any{}
				for n := offset + after; n < served; n++ {
					row := map[string]any{"key": "PRJ-" + strconv.Itoa(n+1)}
					if query.Has("after") {
						row = map[string]any{"id": n + 1, "seq": n + 1, "issue_key": "PRJ-1", "type": "issue.updated", "actor": sessionActor("s"),
							"payload": map[string]any{}, "created_at": "2026-01-02T10:00:00Z"}
					}
					items = append(items, row)
				}
				answer["items"] = items
			}
			_ = json.NewEncoder(w).Encode(answer)
		}))
		t.Cleanup(srv.Close)
		for name, read := range readers {
			t.Run(name+" "+list.name, func(t *testing.T) {
				err := read(t, newAPI(srv.URL, "token", 1), srv.URL)
				grewAfterItsCount := name == eventLog && list.name == longer
				if list.want == "" || grewAfterItsCount {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if err == nil || !regexp.MustCompile(list.want).MatchString(err.Error()) {
					t.Errorf("read with %v, want a refusal that says %q", err, list.want)
				}
			})
		}
	}
}

func TestADocumentWithoutItsTokenIsNoText(t *testing.T) {
	t.Parallel()
	doc, err := readDocumentText(callResult{status: http.StatusOK, body: []byte(`{"id":"a","markdown":"# A","token":"tok","version":3}`)})
	if err != nil || doc != (documentText{Markdown: "# A", Token: "tok"}) {
		t.Errorf("the text read as %+v: %v", doc, err)
	}
	for _, res := range []callResult{
		{status: http.StatusOK, body: []byte(`{"id":"a","latest_version":3}`)},
		{status: http.StatusNotFound, body: []byte(`{"code":"ARTIFACT_NOT_FOUND"}`)},
	} {
		if doc, err := readDocumentText(res); err == nil {
			t.Errorf("%s read as the text %+v", res.body, doc)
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

func TestReplayFetchMakesNoDirectoryOfAnIDThatIsAPath(t *testing.T) {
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
		f := &replayFetcher{api: newAPI(srv.URL, "token", 1), raw: filepath.Join(t.TempDir(), "raw"), conc: 1, lg: log.New(io.Discard, "", 0)}
		_, listed := f.artifactsAt(t.Context(), "PRJ-1", time.Now())
		_, _, read := f.docText(t.Context(), id, 1)
		for what, err := range map[string]error{"the list of its versions": listed, "the text of a version": read} {
			if err == nil || !strings.Contains(err.Error(), "is no name for a directory") {
				t.Errorf("%s of an artifact with the id %q: %v, want a refusal", what, id, err)
			}
		}
	}
}
