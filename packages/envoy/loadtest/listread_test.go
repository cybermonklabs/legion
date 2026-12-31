package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func pagedList(t *testing.T, rows, stopAt int) *api {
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
		for n := offset; n < min(offset+limit, rows, stopAt); n++ {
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
			got, err := readList[int](t.Context(), pagedList(t, rows, rows), path, who{})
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

func TestAListThatIsNoWholePageListIsRefused(t *testing.T) {
	t.Parallel()
	if got, err := readList[int](t.Context(), pagedList(t, 450, 300), "/api/v2/issues", who{}); err == nil || !strings.Contains(err.Error(), "300 of its 450 rows") {
		t.Errorf("a list that ends early read as %d rows: %v", len(got), err)
	}
	for _, body := range []string{`[1,2]`, `{"edges":[1,2]}`, `{"items":[1,2]}`, `{"items":null,"total":0}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		if got, err := readList[int](t.Context(), newAPI(srv.URL, "token", 1), "/api/v2/references", who{}); err == nil {
			t.Errorf("%s read as the rows %v", body, got)
		}
		srv.Close()
	}
}

func TestADocumentWithoutItsTokenIsNoText(t *testing.T) {
	t.Parallel()
	doc, err := readDocumentText(callResult{status: http.StatusOK, body: []byte(`{"id":"a","markdown":"# A","token":"tok","version":3}`)})
	if err != nil || doc != (documentText{Markdown: "# A", Token: "tok", Version: 3}) {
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
