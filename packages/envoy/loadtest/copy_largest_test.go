package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCopysLargestAreCopiesOfTheClonesLargest holds a clone ranking and a copy ranking at
// m = 3 and finds the rule of decision 5 passing when the copy's 20 largest are replicas of the
// clone's 7 largest at their sizes, and failing a copy that leaves out the clone's largest issue
// and one that stores it smaller.
func TestTheCopysLargestAreCopiesOfTheClonesLargest(t *testing.T) {
	clone := make([]copyLargeIssue, 20)
	for i := range clone {
		clone[i] = copyLargeIssue{Key: fmt.Sprintf("ACME-%d", i+1), AnswerBytes: int64(100000 - i*1000)}
	}
	spans := []copyProjectSpan{{Project: "ACME", Issues: 200}}
	// The copy's 20 largest: the 3 copies (replicas 0, 1, 2) of each of the clone's 6 largest and
	// 2 of its 7th, ACME-(n + r*200).
	var good []copyLargeIssue
	for i := range 7 {
		for r := 0; r < 3 && len(good) < 20; r++ {
			good = append(good, copyLargeIssue{Key: fmt.Sprintf("ACME-%d", i+1+r*200), AnswerBytes: clone[i].AnswerBytes, Source: clone[i].Key})
		}
	}
	rec := &copyRecord{Multiple: 3, ProjectSpans: spans, Largest: copyLargest{Clone: clone, Copy: good}}
	for _, issue := range good {
		source, _, err := copySourceOf(issue.Key, rec.projectSpans())
		if err != nil || source != issue.Source {
			t.Fatalf("copySourceOf(%s) = %s, %v; want %s", issue.Key, source, err, issue.Source)
		}
	}
	if err := checkCopyLargest(rec); err != nil {
		t.Fatalf("a copy of the clone's largest fails the rule: %v", err)
	}

	withoutLargest := make([]copyLargeIssue, 0, 20)
	for _, issue := range good {
		if issue.Source != "ACME-1" {
			withoutLargest = append(withoutLargest, issue)
		}
	}
	for len(withoutLargest) < 20 {
		withoutLargest = append(withoutLargest, copyLargeIssue{Key: "ACME-8", AnswerBytes: clone[7].AnswerBytes, Source: "ACME-8"})
	}
	rec.Largest.Copy = withoutLargest
	if err := checkCopyLargest(rec); err == nil || !strings.Contains(err.Error(), "ACME-1,") && !strings.Contains(err.Error(), "ACME-1 ") {
		t.Fatalf("a copy that leaves out the clone's largest passes the rule: %v", err)
	}

	smaller := append([]copyLargeIssue(nil), good...)
	smaller[0].AnswerBytes = clone[0].AnswerBytes * 8 / 10
	rec.Largest.Copy = smaller
	if err := checkCopyLargest(rec); err == nil || !strings.Contains(err.Error(), smaller[0].Key+" answers") {
		t.Fatalf("a copy that stores the clone's largest smaller passes the rule: %v", err)
	}
}

// tableChecksums is an md5 of every row of every base table of public, by table.
func tableChecksums(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `select table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE' order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	out := map[string]string{}
	for _, table := range tables {
		var sum string
		if err := pool.QueryRow(ctx, `select coalesce(md5(string_agg(md5(t::text), '' order by md5(t::text))), '') from `+quoteIdent(table)+` t`).Scan(&sum); err != nil {
			t.Fatalf("checksum %s: %v", table, err)
		}
		out[table] = sum
	}
	return out
}

// TestTheRankingWritesNothingToTheSource ranks a clone whose answers a server built at the head
// serves from a second database (the ranking clone), and finds every row of the source as it was:
// the ranking reads the source by SQL alone, and no server starts on it.
func TestTheRankingWritesNothingToTheSource(t *testing.T) {
	ctx := context.Background()
	source := storetest.Open(t)
	ranking := storetest.Open(t)
	for _, db := range []*store.Store{source, ranking} {
		writeSmallCopySource(t, db, "RNK", 4)
	}
	before := tableChecksums(t, ctx, source.Pool)
	handler := newCopyTestServer(t, ranking)
	read := func(ctx context.Context, key string) (int64, error) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+key, nil)
		req.Header.Set("X-Dispatch-User", "alice")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			return 0, fmt.Errorf("GET %s: %d", key, rec.Code)
		}
		return int64(rec.Body.Len()), nil
	}
	rec := &copyRecord{Multiple: 1}
	if err := rankCloneLargest(ctx, source.Pool, rec, 20, read); err != nil {
		t.Fatalf("rank the clone: %v", err)
	}
	if len(rec.Largest.Clone) != 4 || rec.Largest.Rule != copyLargestRule || rec.Largest.Candidates != 20 {
		t.Fatalf("the ranking holds %d issues, rule %q, candidates %d; want 4, the rule, 20", len(rec.Largest.Clone), rec.Largest.Rule, rec.Largest.Candidates)
	}
	after := tableChecksums(t, ctx, source.Pool)
	for table, sum := range before {
		if after[table] != sum {
			t.Errorf("the ranking changed the source's %s", table)
		}
	}
}
