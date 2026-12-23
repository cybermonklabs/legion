package main

import (
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCopysLargestAreCopiesOfTheClonesLargest holds a clone ranking and a copy ranking at
// m = 3 and finds the rule of decision 5 passing when the copy's 20 largest are replicas of the
// clone's 7 largest at their sizes, and failing a copy that leaves out the clone's largest issue
// and one that stores it smaller.
func TestTheCopysLargestAreCopiesOfTheClonesLargest(t *testing.T) {
	t.Parallel()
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
		source, err := copySourceOf(issue.Key, rec.projectSpans())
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
	t.Parallel()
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

// TestTheCandidatesHoldTheLargestAnswers builds a 200-issue fixture whose 20 largest
// GET /api/v1/issues/{key} answers are 10 issues large by stored text and 10 issues large by
// comments and references, reads every one of the 200 answers through a server built at the head,
// and proves at -candidates 20 that:
//   - all 20 largest answers are among the candidate union and match `loadgen copy -rank`;
//   - with the stored-text candidate list dropped, the 10 stored-text largest are missed;
//   - with the comments-and-references candidate list dropped, the 10 comments-and-references
//     largest are missed.
func TestTheCandidatesHoldTheLargestAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)

	const (
		totalIssues = 200
		candN       = 20
	)

	// Seed 200 issues in project RANK:
	//   1..10:   large by stored text (~12 KiB primary spec each, 0 comments, 0 refs).
	//   11..20:  large by comments & references (25 short comments + 25 refs = 50 each; ~18 KiB
	//            GET /api/v1/issues/{key} answer, large thanks to 2 open asks with short questions
	//            and a long option description each; stored text ~20 B, well below the
	//            stored-text decoys).
	//   21..50:  30 stored-text decoys (a ~4 KiB message body each — counted in stored text so they
	//            push 11..20 out of StoredText's top 20, while GET /api/v1/issues/{key} omits
	//            messages so their answer stays small).
	//   51..80:  30 talk decoys (20 short comments/refs each — push 1..10 out of Talk's top 20,
	//            while GET /api/v1/issues/{key} omits comments so their answer stays small).
	//   81..200: 120 small background issues.
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, `insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`); err != nil {
		t.Fatalf("insert alice: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into projects (key, name, next_number, default_assignee) values ('RANK', 'Ranking fixture', $1, 'alice')`, totalIssues+1); err != nil {
		t.Fatalf("insert RANK project: %v", err)
	}

	largeSpec := "# Large Specification\n\n" + strings.Repeat("stored text payload line for ranking candidate verification.\n", 200)
	smallSpec := "# Spec\n\nShort body.\n"
	decoyMsg := strings.Repeat("message body counted in stored text only.\n", 100)
	// The server holds a question to 1,000 UTF-16 units, so the stored-text group carries its ask
	// text as six questions of about 905 units each.
	longQuestion := strings.Repeat("Stored question detail for large issue answer verification. ", 15)
	longOptDesc := strings.Repeat("Option rationale detail for talk-heavy issue answer size. ", 45)
	rk := ""
	allKeys := make([]string, 0, totalIssues)
	storedGroup := map[string]bool{}
	talkGroup := map[string]bool{}

	for n := 1; n <= totalIssues; n++ {
		key := "RANK-" + strconv.Itoa(n)
		allKeys = append(allKeys, key)
		rk = rank.Between(rk, "")
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'RANK', $2, $3, 'triage', '{"kind":"user","id":"alice"}'::jsonb, $4)
		`, key, n, "Ranking issue "+strconv.Itoa(n), rk); err != nil {
			t.Fatalf("insert issue %s: %v", key, err)
		}
		spec := smallSpec
		if n <= 10 {
			spec = largeSpec
			storedGroup[key] = true
		}
		var artID string
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, ref_key, slug, name, kind, is_primary, created_by)
			values ($1, 'RANK', $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'::jsonb)
			returning id::text
		`, key, key+"/spec").Scan(&artID); err != nil {
			t.Fatalf("insert artifact for %s: %v", key, err)
		}
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, mime, size, named)
			values ($1::uuid, 1, $2, 'text/markdown', octet_length($2), true)
		`, artID, spec); err != nil {
			t.Fatalf("insert artifact_version for %s: %v", key, err)
		}

		switch {
		case n >= 11 && n <= 20:
			talkGroup[key] = true
			// 25 short comments + 25 refs = 50 comments+refs (ranks 1..10 in Talk).
			if _, err := tx.Exec(ctx, `
				insert into comments (issue_key, author, body)
				select $1, '{"kind":"user","id":"alice"}'::jsonb, 'c' || g
				from generate_series(1, 25) g
			`, key); err != nil {
				t.Fatalf("insert comments for %s: %v", key, err)
			}
			if _, err := tx.Exec(ctx, `
				insert into refs (from_kind, from_id, to_kind, to_id)
				select 'issue', 'RANK-' || (80 + g), 'issue', $1
				from generate_series(1, 25) g
			`, key); err != nil {
				t.Fatalf("insert refs for %s: %v", key, err)
			}
		case n >= 21 && n <= 50:
			// Stored-text decoy: a ~4 KiB message body (not returned by GET /api/v1/issues/{key}).
			if _, err := tx.Exec(ctx, `
				insert into messages (issue_key, author, body)
				values ($1, '{"kind":"user","id":"alice"}'::jsonb, $2)
			`, key, decoyMsg); err != nil {
				t.Fatalf("insert decoy message for %s: %v", key, err)
			}
		case n >= 51 && n <= 80:
			// Talk decoy: 20 short comments (not returned by GET /api/v1/issues/{key}).
			if _, err := tx.Exec(ctx, `
				insert into comments (issue_key, author, body)
				select $1, '{"kind":"user","id":"alice"}'::jsonb, 'd' || g
				from generate_series(1, 20) g
			`, key); err != nil {
				t.Fatalf("insert decoy comments for %s: %v", key, err)
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit ranking fixture: %v", err)
	}

	// Start a server built at the head, open asks on issues 1..20 through its API so every ask
	// carries its event and appears in GET /api/v1/issues/{key}, then read every one of the 200 answers.
	srv := httptest.NewServer(newCopyTestServer(t, database))
	defer srv.Close()
	apiClient := &probeAPIClient{base: srv.URL, client: srv.Client(), header: http.Header{"X-Dispatch-User": {"alice"}}}
	for n := 1; n <= 10; n++ {
		key := "RANK-" + strconv.Itoa(n)
		for k := 1; k <= 6; k++ {
			if err := apiClient.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": fmt.Sprintf("Q%d: %s?", k, longQuestion),
				"urgency":  "low",
				"options":  []map[string]string{{"label": "Yes", "description": "Proceed"}},
			}, nil); err != nil {
				t.Fatalf("open stored-text ask %d on %s: %v", k, key, err)
			}
		}
	}
	for n := 11; n <= 20; n++ {
		key := "RANK-" + strconv.Itoa(n)
		for k := 1; k <= 2; k++ {
			if err := apiClient.doJSON(ctx, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
				"question": fmt.Sprintf("Choice %d?", k),
				"urgency":  "low",
				"options":  []map[string]string{{"label": "Approve", "description": longOptDesc}},
			}, nil); err != nil {
				t.Fatalf("open talk-group ask %d on %s: %v", k, key, err)
			}
		}
	}

	read := httpAnswerReader(srv.Client(), srv.URL, http.Header{"X-Dispatch-User": {"alice"}})

	trueTop20, err := rankAnswers(ctx, allKeys, read)
	if err != nil {
		t.Fatalf("read all 200 issue answers: %v", err)
	}
	if len(trueTop20) != copyLargestCount {
		t.Fatalf("trueTop20 len = %d, want %d", len(trueTop20), copyLargestCount)
	}
	var gotStored, gotTalk int
	trueTopKeys := make([]string, len(trueTop20))
	for i, item := range trueTop20 {
		trueTopKeys[i] = item.Key
		if storedGroup[item.Key] {
			gotStored++
		}
		if talkGroup[item.Key] {
			gotTalk++
		}
	}
	if gotStored != 10 || gotTalk != 10 {
		t.Fatalf("fixture sanity check failed: true top 20 holds %d stored-text and %d comments+refs issues, want 10 and 10 (%v)", gotStored, gotTalk, trueTop20)
	}

	// Read the candidate lists at -candidates 20.
	lists, err := readCopyCandidates(ctx, database.Pool, candN)
	if err != nil {
		t.Fatalf("readCopyCandidates(%d): %v", candN, err)
	}
	union := lists.union()
	for _, key := range trueTopKeys {
		if !slices.Contains(union, key) {
			t.Errorf("largest answer %s is missing from candidate union at -candidates %d", key, candN)
		}
	}

	// Dropping either candidate list must lose part of the 20 largest answers.
	missedWithoutTalk := 0
	for _, key := range trueTopKeys {
		if !slices.Contains(lists.StoredText, key) {
			missedWithoutTalk++
		}
	}
	if missedWithoutTalk == 0 {
		t.Errorf("dropping the comments+references candidate list still held all 20 largest answers")
	}
	missedWithoutStored := 0
	for _, key := range trueTopKeys {
		if !slices.Contains(lists.Talk, key) {
			missedWithoutStored++
		}
	}
	if missedWithoutStored == 0 {
		t.Errorf("dropping the stored-text candidate list still held all 20 largest answers")
	}

	// Exercise the `loadgen copy -rank -server <url> -candidates 20` path end to end into copy.json.
	outDir := t.TempDir()
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Rank:       true,
		RankSide:   "clone",
		Candidates: candN,
		ServerURL:  srv.URL,
		OutDir:     outDir,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("copyDatabase -rank: %v", err)
	}
	diskRec, err := readCopyRecordFile(outDir)
	if err != nil {
		t.Fatalf("readCopyRecordFile: %v", err)
	}
	if diskRec.Largest.Candidates != candN || diskRec.Largest.Rule != copyLargestRule {
		t.Fatalf("copy.json largest metadata: candidates=%d rule=%q", diskRec.Largest.Candidates, diskRec.Largest.Rule)
	}
	if len(diskRec.Largest.Clone) != len(trueTop20) {
		t.Fatalf("copy.json largest.clone len = %d, want %d (%+v)", len(diskRec.Largest.Clone), len(trueTop20), rec.Largest.Clone)
	}
	for i := range trueTop20 {
		if diskRec.Largest.Clone[i].Key != trueTop20[i].Key || diskRec.Largest.Clone[i].AnswerBytes != trueTop20[i].AnswerBytes {
			t.Fatalf("copy.json largest.clone[%d] = %+v, want %+v", i, diskRec.Largest.Clone[i], trueTop20[i])
		}
	}

	// Verify CLI parsing for `loadgen copy -rank -server <url>` (default -candidates 500).
	dsnPath := filepath.Join(outDir, "dsn")
	if err := os.WriteFile(dsnPath, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, defaultOpts, err := parseCopyCLI([]string{
		"-dsn-file", dsnPath,
		"-target", "incluster",
		"-namespace", "loadtest-ns",
		"-rank",
		"-server", srv.URL,
		"-out", outDir,
	})
	if err != nil {
		t.Fatalf("parseCopyCLI -rank: %v", err)
	}
	if !defaultOpts.Rank || defaultOpts.Candidates != 500 || defaultOpts.ServerURL != srv.URL {
		t.Fatalf("parseCopyCLI -rank opts = %+v, want Rank=true Candidates=500 ServerURL=%s", defaultOpts, srv.URL)
	}
}

// TestCopyJSONCarriesTheCopyVerdict proves the copy's ranking writes the c-copy largest verdict into
// copy.json for c-copy to read: a copy that holds the rule records a pass that survives a write and
// read of copy.json, and a flawed copy records a fail naming the reason. Before loadgen copy computed
// the verdict, copy.json held no such result.
func TestCopyJSONCarriesTheCopyVerdict(t *testing.T) {
	t.Parallel()
	clone := make([]copyLargeIssue, 20)
	for i := range clone {
		clone[i] = copyLargeIssue{Key: fmt.Sprintf("ACME-%d", i+1), AnswerBytes: int64(100000 - i*1000)}
	}
	spans := []copyProjectSpan{{Project: "ACME", Issues: 200}}
	var good []copyLargeIssue
	for i := range 7 {
		for r := 0; r < 3 && len(good) < 20; r++ {
			good = append(good, copyLargeIssue{Key: fmt.Sprintf("ACME-%d", i+1+r*200), AnswerBytes: clone[i].AnswerBytes, Source: clone[i].Key})
		}
	}
	rec := &copyRecord{Multiple: 3, ProjectSpans: spans, Largest: copyLargest{Clone: clone, Copy: good}}
	rec.Checks = &copyChecks{Largest: copyCheckResultOf(checkCopyLargest(rec))}
	outDir := t.TempDir()
	if err := writeCopyRecordFile(outDir, rec); err != nil {
		t.Fatal(err)
	}
	back, err := readCopyRecordFile(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if back.Checks == nil || !back.Checks.Largest.Pass {
		t.Fatalf("copy.json largest verdict = %+v, want a recorded pass", back.Checks)
	}

	smaller := append([]copyLargeIssue(nil), good...)
	smaller[0].AnswerBytes = clone[0].AnswerBytes * 8 / 10
	rec.Largest.Copy = smaller
	verdict := copyCheckResultOf(checkCopyLargest(rec))
	if verdict.Pass || !strings.Contains(verdict.Detail, smaller[0].Key+" answers") {
		t.Fatalf("a flawed copy's largest verdict = %+v, want a fail naming %s", verdict, smaller[0].Key)
	}
}

// TestAnAnswersBytesAreItsUncompressedBody reads an issue from a server that compresses each
// answer a client accepts gzip for: the reader asks for identity and counts the body's own bytes,
// and it refuses a server that compresses the answer anyway, since the count would then be the
// compressed size.
func TestAnAnswersBytesAreItsUncompressedBody(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("an issue's answer, which compresses well. ", 400)
	var accepted []string
	alwaysGzip := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accepted = append(accepted, r.Header.Get("Accept-Encoding"))
		if !alwaysGzip && !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			_, _ = w.Write([]byte(body))
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte(body))
		_ = gz.Close()
	}))
	defer srv.Close()
	read := httpAnswerReader(srv.Client(), srv.URL, http.Header{"X-Dispatch-User": {"alice"}})
	n, err := read(context.Background(), "ACME-1")
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(body)) || accepted[0] != "identity" {
		t.Errorf("the reader counted %d bytes and sent Accept-Encoding %q; want %d bytes and identity", n, accepted[0], len(body))
	}
	alwaysGzip = true
	if n, err := read(context.Background(), "ACME-1"); err == nil || !strings.Contains(err.Error(), "gzip") {
		t.Errorf("a compressed answer read as %d bytes, err %v; want a refusal naming its gzip encoding", n, err)
	}
}
