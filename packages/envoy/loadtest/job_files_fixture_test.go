package main

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

type fakeJobLogging struct {
	lines   []string
	maxPage int
	at      time.Time
}

func (f *fakeJobLogging) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v2/entries:list" {
		http.Error(w, "no such route", http.StatusNotFound)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+cloudsqlTestToken {
		http.Error(w, "no credential", http.StatusUnauthorized)
		return
	}
	var req entriesListRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	size := req.PageSize
	if f.maxPage > 0 {
		size = min(size, f.maxPage)
	}
	offset := 0
	if req.PageToken != "" {
		offset, _ = strconv.Atoi(req.PageToken)
	}
	end := min(offset+size, len(f.lines))
	var entries []loggingEntry
	for _, line := range f.lines[min(offset, end):end] {
		entries = append(entries, loggingEntry{TextPayload: line, Timestamp: f.at})
	}
	page := entriesListPage{Entries: entries}
	if end < len(f.lines) {
		page.NextPageToken = strconv.Itoa(end)
	}
	_ = json.NewEncoder(w).Encode(page)
}
