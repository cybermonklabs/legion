package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Part B step 7: the largest issues, ranked apart on the clone and on the copy by the bytes
// GET /api/v1/issues/{key} answers the service identity with no query.

// copyLargestCount is how many largest issues copy.json keeps of each side.
const copyLargestCount = 20

// copyLargestRule is the ranking's rule as copy.json and the report state it.
const copyLargestRule = "the 20 issues whose GET /api/v1/issues/{key}, read through a server built at the head as the " +
	"service identity with no query, answers the most bytes, among the candidates: the issues with the most stored text " +
	"(their documents' newest versions' markdown, comments, asks and messages, summed by SQL) together with the issues " +
	"with the most comments plus references (comments rows plus refs and block_refs rows naming the issue); the copy's " +
	"20 largest each within 10% of the clone issue it copies, and those clone issues the clone's ceil(20 / m) largest"

// copyRankDatabase is the ranking copy: a file copy of the source, on the source's server, that a
// server of the head reads the source's answers through. No server starts on the source itself
// before it multiplies, since a start writes.
const copyRankDatabase = "dispatch_rank"

// rankCopyDatabase drops copyRankDatabase from the server dsn names and, with create, makes it
// again as a file copy of from. Both run on a connection to the server's postgres database, since
// Postgres copies a database no session is connected to.
func rankCopyDatabase(ctx context.Context, dsn, from string, create bool, logger *log.Logger) error {
	if dsn == "" {
		return errors.New("the ranking copy is made on a server a DSN names")
	}
	if from == copyRankDatabase {
		return fmt.Errorf("the ranking copy is made from the source, not from %s itself", copyRankDatabase)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("the target DSN does not parse: %w", err)
	}
	cfg.Database = "postgres"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect to the server's postgres database: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rank := pgx.Identifier{copyRankDatabase}.Sanitize()
	if _, err := conn.Exec(ctx, "drop database if exists "+rank); err != nil {
		return fmt.Errorf("drop the ranking copy %s: %w", copyRankDatabase, err)
	}
	if !create {
		logger.Printf("dropped the ranking copy %s", copyRankDatabase)
		return nil
	}
	if _, err := conn.Exec(ctx, "create database "+rank+" template "+pgx.Identifier{from}.Sanitize()+" strategy file_copy"); err != nil {
		return fmt.Errorf("make the ranking copy %s from %s: %w", copyRankDatabase, from, err)
	}
	logger.Printf("made the ranking copy %s from %s", copyRankDatabase, from)
	return nil
}

// copyStoredTextCandidatesSQL is the $1 issues with the most stored text, the probe projects left
// out. A version's bytes are its text's (versions.Form.DocumentSizeOf), read in form, the
// database's (versionForm).
func copyStoredTextCandidatesSQL(form versions.Form) string {
	return `
	select i.key from issues i
	where i.project_key <> all($2::text[])
	order by
		coalesce((select sum(v.bytes) from artifacts a
			join lateral (select ` + form.DocumentSizeOf("x") + ` as bytes from artifact_versions x where x.artifact_id = a.id order by x.number desc limit 1) v on true
			where a.issue_key = i.key), 0)
		+ coalesce((select sum(octet_length(body)) from comments where issue_key = i.key), 0)
		+ coalesce((select sum(octet_length(question)) from asks where issue_key = i.key), 0)
		+ coalesce((select sum(octet_length(body)) from messages where issue_key = i.key), 0) desc,
		i.key
	limit $1`
}

// copyTalkCandidatesSQL is the $1 issues with the most comments plus references.
const copyTalkCandidatesSQL = `
	select i.key from issues i
	where i.project_key <> all($2::text[])
	order by
		(select count(*) from comments where issue_key = i.key)
		+ (select count(*) from refs where to_kind = 'issue' and to_id = i.key)
		+ (select count(*) from block_refs where to_kind = 'issue' and to_id = i.key) desc,
		i.key
	limit $1`

// copyAnswerReader answers the bytes of GET /api/v1/issues/{key} as the service identity.
type copyAnswerReader func(ctx context.Context, key string) (int64, error)

// httpAnswerReader reads each answer from the server at base with header (the service
// identity's credential), no query. An answer's bytes are its uncompressed body: the request asks
// for identity, which also turns off Go's own gzip, and an answer the server compressed anyway is
// refused rather than counted at its compressed size.
func httpAnswerReader(client *http.Client, base string, header http.Header) copyAnswerReader {
	return func(ctx context.Context, key string) (int64, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/v1/issues/"+url.PathEscape(key), nil)
		if err != nil {
			return 0, err
		}
		for name, values := range header {
			for _, v := range values {
				req.Header.Add(name, v)
			}
		}
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer func() { _ = resp.Body.Close() }()
		n, err := io.Copy(io.Discard, resp.Body)
		if err != nil {
			return 0, err
		}
		if resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("GET /api/v1/issues/%s answered %d", key, resp.StatusCode)
		}
		if enc := resp.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
			return 0, fmt.Errorf("GET /api/v1/issues/%s answered Content-Encoding %s to Accept-Encoding identity, so its body's bytes are not the answer's", key, enc)
		}
		return n, nil
	}
}

// copyCandidateLists are the two candidate lists of a ranking.
type copyCandidateLists struct {
	StoredText []string
	Talk       []string
}

func readCopyCandidates(ctx context.Context, pool *store.Pool, n int) (copyCandidateLists, error) {
	var lists copyCandidateLists
	form, err := versionForm(ctx, pool)
	if err != nil {
		return lists, fmt.Errorf("read candidates: %w", err)
	}
	excluded := []string{probeProjectA, probeProjectB}
	for _, q := range []struct {
		sql string
		out *[]string
	}{{copyStoredTextCandidatesSQL(form), &lists.StoredText}, {copyTalkCandidatesSQL, &lists.Talk}} {
		rows, err := pool.Query(ctx, q.sql, n, excluded)
		if err != nil {
			return lists, fmt.Errorf("read candidates: %w", err)
		}
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				rows.Close()
				return lists, err
			}
			*q.out = append(*q.out, key)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return lists, err
		}
	}
	return lists, nil
}

// union is both lists, each key once, in the order first met.
func (l copyCandidateLists) union() []string {
	out := slices.Clone(l.StoredText)
	for _, key := range l.Talk {
		if !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out
}

// copyRankConcurrency bounds how many answer reads a ranking runs at once.
const copyRankConcurrency = 16

// readAnswerSlots reads read(key) for every key with at most copyRankConcurrency workers, each
// answer in its own slot so the result matches keys in order. The first error ends the reads.
func readAnswerSlots(ctx context.Context, keys []string, read copyAnswerReader) ([]int64, error) {
	out := make([]int64, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	idx := make(chan int)
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for range min(copyRankConcurrency, len(keys)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				n, err := read(ctx, keys[i])
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					mu.Unlock()
					return
				}
				out[i] = n
			}
		}()
	}
feed:
	for i := range keys {
		select {
		case idx <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(idx)
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// rankAnswers reads the answer of every key and keeps the copyLargestCount largest, largest first.
func rankAnswers(ctx context.Context, keys []string, read copyAnswerReader) ([]copyLargeIssue, error) {
	answers, err := readAnswerSlots(ctx, keys, read)
	if err != nil {
		return nil, err
	}
	ranked := make([]copyLargeIssue, len(keys))
	for i, key := range keys {
		ranked[i] = copyLargeIssue{Key: key, AnswerBytes: answers[i]}
	}
	slices.SortStableFunc(ranked, func(a, b copyLargeIssue) int {
		if a.AnswerBytes != b.AnswerBytes {
			return int(b.AnswerBytes - a.AnswerBytes)
		}
		return strings.Compare(a.Key, b.Key)
	})
	if len(ranked) > copyLargestCount {
		ranked = ranked[:copyLargestCount]
	}
	return ranked, nil
}

// rankLargest reads the candidate lists and ranks their union's answers, the opening both rankers share.
func rankLargest(ctx context.Context, pool *store.Pool, candidates int, read copyAnswerReader) ([]copyLargeIssue, error) {
	lists, err := readCopyCandidates(ctx, pool, candidates)
	if err != nil {
		return nil, err
	}
	return rankAnswers(ctx, lists.union(), read)
}

// rankCloneLargest ranks the clone (the ranking clone, on which a server built at the head
// serves before anything multiplies) into rec.Largest.Clone.
func rankCloneLargest(ctx context.Context, pool *store.Pool, rec *copyRecord, candidates int, read copyAnswerReader) error {
	largest, err := rankLargest(ctx, pool, candidates, read)
	if err != nil {
		return err
	}
	rec.Largest.Rule = copyLargestRule
	rec.Largest.Candidates = candidates
	rec.Largest.Clone = largest
	return nil
}

// rankCopyLargest ranks the copy by the same rule into rec.Largest.Copy, each with the clone issue
// it copies, and reads each replica of the clone's largest into rec.Largest.Clone.
func rankCopyLargest(ctx context.Context, pool *store.Pool, rec *copyRecord, candidates int, read copyAnswerReader) error {
	largest, err := rankLargest(ctx, pool, candidates, read)
	if err != nil {
		return err
	}
	spans := rec.projectSpans()
	for i := range largest {
		source, err := copySourceOf(largest[i].Key, spans)
		if err != nil {
			return err
		}
		largest[i].Source = source
	}
	rec.Largest.Rule = copyLargestRule
	rec.Largest.Candidates = candidates
	rec.Largest.Copy = largest
	type replicaSlot struct {
		issue int
		key   string
	}
	var slots []replicaSlot
	for i, issue := range rec.Largest.Clone {
		project, n, err := splitIssueKey(issue.Key)
		if err != nil {
			return err
		}
		rec.Largest.Clone[i].Replicas = nil
		for r := 1; r < rec.Multiple; r++ {
			slots = append(slots, replicaSlot{issue: i, key: project + "-" + strconv.Itoa(n+r*spans[project])})
		}
	}
	keys := make([]string, len(slots))
	for j, s := range slots {
		keys[j] = s.key
	}
	answers, err := readAnswerSlots(ctx, keys, read)
	if err != nil {
		return err
	}
	for j, s := range slots {
		rec.Largest.Clone[s.issue].Replicas = append(rec.Largest.Clone[s.issue].Replicas, copyReplica{Key: s.key, AnswerBytes: answers[j]})
	}
	return nil
}

func (rec *copyRecord) projectSpans() map[string]int {
	out := make(map[string]int, len(rec.ProjectSpans))
	for _, s := range rec.ProjectSpans {
		out[s.Project] = s.Issues
	}
	return out
}

func splitIssueKey(key string) (string, int, error) {
	i := strings.LastIndexByte(key, '-')
	if i <= 0 {
		return "", 0, fmt.Errorf("%q is no issue key", key)
	}
	n, err := strconv.Atoi(key[i+1:])
	if err != nil || n < 1 {
		return "", 0, fmt.Errorf("%q is no issue key", key)
	}
	return key[:i], n, nil
}

// copySourceOf is the clone issue that issue key of the copy copies: P-k copies
// P-((k-1) mod N_P + 1).
func copySourceOf(key string, spans map[string]int) (string, error) {
	project, k, err := splitIssueKey(key)
	if err != nil {
		return "", err
	}
	np := spans[project]
	if np <= 0 {
		return key, nil
	}
	return project + "-" + strconv.Itoa((k-1)%np+1), nil
}

// checkCopyLargest is the largest-issue rule (decision 5): each of the copy's largest is within 10%
// of the clone issue it copies, and those clone issues are the clone's ceil(20 / m) largest. loadgen
// copy -rank -rank-side copy runs it and writes its verdict into copy.json's checks, which c-copy
// reads.
func checkCopyLargest(rec *copyRecord) error {
	if len(rec.Largest.Clone) == 0 || len(rec.Largest.Copy) == 0 {
		return fmt.Errorf("copy.json ranks %d clone and %d copy issues", len(rec.Largest.Clone), len(rec.Largest.Copy))
	}
	cloneBytes := map[string]int64{}
	for _, issue := range rec.Largest.Clone {
		cloneBytes[issue.Key] = issue.AnswerBytes
	}
	want := int(math.Ceil(float64(copyLargestCount) / float64(max(rec.Multiple, 1))))
	top := map[string]bool{}
	for _, issue := range rec.Largest.Clone[:min(want, len(rec.Largest.Clone))] {
		top[issue.Key] = true
	}
	var failures []string
	sources := map[string]bool{}
	for _, issue := range rec.Largest.Copy {
		source, ok := cloneBytes[issue.Source]
		switch {
		case !ok:
			failures = append(failures, fmt.Sprintf("%s copies %s, which is not among the clone's largest", issue.Key, issue.Source))
		case math.Abs(float64(issue.AnswerBytes-source)) > 0.1*float64(source):
			failures = append(failures, fmt.Sprintf("%s answers %d bytes, the clone's %s %d", issue.Key, issue.AnswerBytes, issue.Source, source))
		}
		sources[issue.Source] = true
	}
	for key := range top {
		if !sources[key] {
			failures = append(failures, fmt.Sprintf("the clone's %s, among its %d largest, has no replica among the copy's largest", key, want))
		}
	}
	for source := range sources {
		if !top[source] {
			failures = append(failures, fmt.Sprintf("the copy's largest copy %s, outside the clone's %d largest", source, want))
		}
	}
	if len(failures) > 0 {
		slices.Sort(failures)
		return fmt.Errorf("the copy's largest issues are not copies of the clone's largest: %s", strings.Join(failures, "; "))
	}
	return nil
}

// copyProjectNP is each project's N_P (its next_number - 1, or its largest issue number where that
// is larger), shared by the multiply's maps step and readProjectSpans so both compute it one way.
const copyProjectNP = `greatest(p.next_number - 1, coalesce(max(i.number), 0))::integer`

// readProjectSpans reads each project's N_P as the multiply's maps step computes it.
func readProjectSpans(ctx context.Context, pool *store.Pool) ([]copyProjectSpan, error) {
	rows, err := pool.Query(ctx, `
		select p.key, `+copyProjectNP+`
		from projects p left join issues i on i.project_key = p.key
		group by p.key order by p.key`)
	if err != nil {
		return nil, fmt.Errorf("read project spans: %w", err)
	}
	defer rows.Close()
	var out []copyProjectSpan
	for rows.Next() {
		var s copyProjectSpan
		if err := rows.Scan(&s.Project, &s.Issues); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
