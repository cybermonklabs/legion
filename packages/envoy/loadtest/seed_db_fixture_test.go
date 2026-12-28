//go:build bazel

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func seedTestDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	server := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if server == "" {
		t.Fatal("the loadtest_seed_db_test Bazel PostgreSQL service did not supply DISPATCH_TEST_DATABASE_URL")
	}
	dsn := testdb.DatabaseOn(t, server, "", "loadtest_seed")
	return seedTestPool(t, dsn), dsn
}

func seedTestPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatalf("open the seed test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func seedTestExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("seed test database: %v\n%s", err, sql)
	}
}

func shadowSeedTestDB(t *testing.T, pool *pgxpool.Pool, dsn string) (*pgxpool.Pool, string) {
	t.Helper()
	var login, database string
	if err := pool.QueryRow(t.Context(), `select current_user, current_database()`).Scan(&login, &database); err != nil {
		t.Fatal(err)
	}
	schema := pgx.Identifier{login}.Sanitize()
	seedTestExec(t, pool, "create schema "+schema)
	seedTestExec(t, pool, `alter database `+pgx.Identifier{database}.Sanitize()+` set search_path = "$user", public`)
	return seedTestPool(t, dsn), schema
}

const (
	loopSeedTestSHA  = "abababababababababababababababababababababababababababababababab"
	loopSeedTestID   = loopSeedTestSHA + ".11"
	loopSeedTestFile = "fixture.plan.json"
)

func loopSeedDBPlan() *loopPlan {
	return &loopPlan{
		Source: "fixture.tsv", SourceSHA256: loopSeedTestSHA, Seed: 11,
		Proposals: []loopProposal{
			{Index: 0, Name: "alpha", LiveInDriver: true, IDs: 4, LiveIDs: 2, Met: 2, ReplyLines: 4, ThreadBytes: 24_000,
				Parts: []loopPart{{Threads: 4, Replies: 4, SpareQuotes: 64, TextBytes: 3000}}},
			{Index: 1, Name: "beta", IDs: 2, Met: 2, ThreadBytes: 9_000,
				Parts: []loopPart{{Threads: 2, SpareQuotes: 64, TextBytes: 1200}}},
			{Index: 2, Name: "gamma", Parts: []loopPart{{SpareQuotes: 64, TextBytes: 700}}},
		},
		ReviewPages:   []loopReviewPage{{Proposal: 0, Index: 0, Bytes: 2000}, {Proposal: 0, Index: 1, Bytes: 2037}, {Proposal: 0, Index: 2, Bytes: 2074}},
		ReviewIndexes: []loopReviewIndex{{Proposal: 0, Pages: 3}},
		Totals: loopTotals{Issues: 3, Parts: 3, Threads: 6, Replies: 4, CommentRows: 10, ThreadBytes: 33_000,
			ReviewPages: 3, ReviewPageBytes: 6111, ReviewIndexes: 1},
	}
}

type seedDispatchBody struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Body    string `json:"body"`
	ReplyTo string `json:"reply_to"`
	Anchor  struct {
		Artifact string `json:"artifact"`
	} `json:"anchor"`
}

type seedDispatchWrite struct {
	key, kind, id string
	body          seedDispatchBody
}

type seedDispatch struct {
	url string
	mu  sync.Mutex
	log []seedDispatchWrite
}

func newSeedDispatch(t *testing.T, refuseReview bool) *seedDispatch {
	t.Helper()
	s := &seedDispatch{}
	mux := http.NewServeMux()
	handle := func(pattern, kind string) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			write := seedDispatchWrite{key: r.Header.Get(contracts.IdempotencyKeyHeader), kind: kind}
			if err := json.NewDecoder(r.Body).Decode(&write.body); err != nil {
				t.Errorf("decode %s: %v", r.URL.Path, err)
				http.Error(w, "invalid body", http.StatusBadRequest)
				return
			}
			if kind == "document" {
				switch {
				case write.body.Name == "review-index.md":
					write.kind = "index"
				case strings.HasPrefix(write.body.Name, "review-"):
					write.kind = "page"
				default:
					write.kind = "part"
				}
			} else if kind == "thread" && write.body.ReplyTo != "" {
				write.kind = "reply"
			}

			w.Header().Set("Content-Type", "application/json")
			s.mu.Lock()
			defer s.mu.Unlock()
			if refuseReview && (write.kind == "page" || write.kind == "index") {
				s.log = append(s.log, write)
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				_, _ = io.WriteString(w, `{"error":"document exceeds cap","code":"CAP_EXCEEDED"}`)
				return
			}
			n := len(s.log) + 1
			write.id = fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
			answer := map[string]any{"id": write.id}
			status := http.StatusCreated
			switch kind {
			case "project":
				write.id = write.body.Key
				answer = map[string]any{"key": write.id}
			case "issue":
				answer = map[string]any{"primary_artifact_id": write.id}
				write.id = fmt.Sprintf("LOOP-%d", n)
				answer["key"] = write.id
			case "document":
				answer = map[string]any{"artifact": map[string]string{"id": write.id}}
			case "resolve":
				write.id = r.PathValue("id")
				answer["id"] = write.id
				status = http.StatusOK
			}
			s.log = append(s.log, write)
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(answer); err != nil {
				t.Errorf("write %s response: %v", r.URL.Path, err)
			}
		})
	}
	handle("POST /api/v1/projects", "project")
	handle("POST /api/v1/issues", "issue")
	handle("POST /api/v1/issues/{issue}/artifacts", "document")
	handle("POST /api/v1/issues/{issue}/comments", "thread")
	handle("POST /api/v1/comments/{id}/resolve", "resolve")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" {
			t.Errorf("unexpected seed request: %s %s", r.Method, r.URL.Path)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

func (s *seedDispatch) writes() []seedDispatchWrite {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}

func loopSeedDBStore(t *testing.T, pool *pgxpool.Pool, planID string) *loopIDStore {
	t.Helper()
	ids, err := loadLoopIDStore(t.Context(), pool, planID)
	if err != nil {
		t.Fatalf("load the persisted loop seed map: %v", err)
	}
	return ids
}

func loopSeedDBWriter(p *loopPlan, s *seedDispatch, ids loopIDMap) *loopWriter {
	return newLoopWriter(p, newAPI(s.url, "token", 8), ids, "LOOP", log.New(io.Discard, "", 0))
}

func writeLoopSeedDB(t *testing.T, pool *pgxpool.Pool, plan *loopPlan, s *seedDispatch) {
	t.Helper()
	ids := loopSeedDBStore(t, pool, loopSeedTestID)
	if err := loopSeedDBWriter(plan, s, ids).run(t.Context(), 3); err != nil {
		t.Fatalf("write loop seed: %v", err)
	}
}

func loopSeedWritesByPath(t *testing.T, writes []seedDispatchWrite) map[string]seedDispatchWrite {
	t.Helper()
	byPath := make(map[string]seedDispatchWrite, len(writes))
	for _, write := range writes {
		path, ok := strings.CutPrefix(write.key, loopSeedTestID+".")
		if !ok || path == "" {
			t.Fatalf("request key %q does not name a path in fixture plan %s", write.key, loopSeedTestID)
		}
		if _, exists := byPath[path]; exists {
			t.Fatalf("the writer sent %s more than once", path)
		}
		byPath[path] = write
	}
	return byPath
}

func TestEventHeadStaleCursorCountsRowsAcrossAnIDJump(t *testing.T) {
	t.Parallel()
	pool, dsn := seedTestDB(t)
	seedTestExec(t, pool, `create table events (id bigint primary key)`)
	seedTestExec(t, pool, `insert into events (id) values (1), (2), (3), (1800000000001), (1800000000002)`)
	eh := &eventHead{url: dsn}
	defer eh.close()

	head, since, err := eh.readStale(t.Context(), 3)
	if err != nil {
		t.Fatalf("readStale(3): %v", err)
	}
	if head != 1800000000002 || since != 2 {
		t.Fatalf("readStale(3) = (head %d, since %d), want (1800000000002, 2)", head, since)
	}

	head, since, err = eh.readStale(t.Context(), 5)
	if err != nil {
		t.Fatalf("readStale(5): %v", err)
	}
	if head != 1800000000002 || since != 0 {
		t.Fatalf("readStale(5) = (head %d, since %d), want (1800000000002, 0)", head, since)
	}
}

func TestStaleBacklogNeedsARowToResumeFrom(t *testing.T) {
	t.Parallel()
	pool, dsn := seedTestDB(t)
	seedTestExec(t, pool, `create table events (id bigint primary key);
		insert into events select generate_series(1, 12600)`)
	if err := checkStaleBacklog(t.Context(), dsn); err == nil {
		t.Error("exactly 12,600 rows were accepted without a row to resume from")
	}
	seedTestExec(t, pool, `insert into events values (1800000000000)`)
	if err := checkStaleBacklog(t.Context(), dsn); err != nil {
		t.Fatalf("12,601 rows: %v", err)
	}
	eh := &eventHead{url: dsn}
	defer eh.close()
	_, since, err := eh.readStale(t.Context(), 12600)
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		frame []byte
		err   error
	}
	received := make(chan result, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			received <- result{err: err}
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, frame, err := conn.ReadMessage()
		received <- result{frame: frame, err: err}
	}))
	defer server.Close()
	address, err := liveSocketURL(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	conn, _, err := websocket.DefaultDialer.Dial(address, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _ = readLive(conn, 0, since, time.Now, func(int64, bool) {}, func(liveFrame) {})
	got := <-received
	if got.err != nil {
		t.Fatal(got.err)
	}
	var subscription struct {
		Resume *struct {
			Since string `json:"since"`
		} `json:"resume"`
	}
	if err := json.Unmarshal(got.frame, &subscription); err != nil {
		t.Fatal(err)
	}
	if subscription.Resume == nil || subscription.Resume.Since != "1" {
		t.Fatalf("stale subscription frame = %s, want resume.since 1", got.frame)
	}
}

func legionPlanted865() {
	x := 865
	x = x // planted 865
	_ = x
}
