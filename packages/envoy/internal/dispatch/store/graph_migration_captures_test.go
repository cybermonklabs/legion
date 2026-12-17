package store

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

//go:embed testdata/graph_counters
var graphCounterFixtures embed.FS

// Each F1 shape records the actual notices of its own backend(s). Raw SQL and complete replies
// stay in the test log. Only transaction UUID/xid/time and allocated sequence identifiers are
// normalized in the replay file, and the server's version to its major version, so a minor
// release passes and a major one fails; counter values, list order, multiplicity and modes stay
// exact.
func accountingCounterStore(t *testing.T, shape string, noticeObservers ...func(*pgconn.Notice)) *Store {
	t.Helper()
	var mu sync.Mutex
	var captures []string
	var captureErr error
	var serverMajor, trackCounts string
	db := accountingStore(t, func(notice *pgconn.Notice) {
		for _, observe := range noticeObservers {
			observe(notice)
		}
		const separator = " PostgreSQL: "
		at := strings.LastIndex(notice.Message, separator)
		if at < 0 {
			return
		}
		label, _, ok := strings.Cut(notice.Message[:at], " SQL: ")
		if !ok {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(shape, "carry_after_") && strings.HasPrefix(label, "before ") {
			// A backend can flush between transactions. Keep the successful observed carry
			// attempt in the fixture; raw replies from every earlier attempt stay in the log.
			captures = nil
		}
		decoder := json.NewDecoder(strings.NewReader(notice.Message[at+len(separator):]))
		decoder.UseNumber()
		var evidence map[string]any
		if err := decoder.Decode(&evidence); err != nil {
			captureErr = err
			return
		}
		version, _ := evidence["server_version_num"].(string)
		number, err := strconv.Atoi(version)
		if err != nil {
			captureErr = fmt.Errorf("server_version_num %q is no number: %w", version, err)
			return
		}
		serverMajor = strconv.Itoa(number / 10000)
		delete(evidence, "server_version_num")
		evidence["server_version_major"] = serverMajor
		trackCounts, _ = evidence["track_counts"].(string)
		evidence["pid"] = "<backend>"
		if identity, ok := evidence["identity"].(map[string]any); ok {
			for key, placeholder := range map[string]string{
				"id": "<transaction>", "xid": "<xid>", "opened_at": "<timestamp>",
				"seq_floor": "<sequence>", "event_floor": "<event>",
			} {
				identity[key] = placeholder
			}
		}
		if noted, ok := evidence["noted"].(string); ok && noted != "" {
			var sequences []int64
			if err := json.Unmarshal([]byte(noted), &sequences); err != nil {
				captureErr = err
				return
			}
			if len(sequences) != 0 {
				first := sequences[0]
				for i := range sequences {
					sequences[i] -= first
				}
			}
			evidence["noted_relative_to_first"] = sequences
			delete(evidence, "noted")
		}
		evidence["label"] = label
		encoded, err := json.Marshal(evidence)
		if err != nil {
			captureErr = err
			return
		}
		captures = append(captures, string(encoded))
	})
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if captureErr != nil {
			t.Fatalf("decode F1 PostgreSQL capture %s: %v", shape, captureErr)
		}
		if len(captures) == 0 || serverMajor == "" || trackCounts == "" {
			t.Fatalf("F1 shape %s captured no real server reply", shape)
		}
		if shape == "lost_speculative_head_insert_race" {
			// Which connection loses is immaterial. Keep both real replies, ordered by their
			// contents; the row's assertions still require two inserts and one deleted loser.
			slices.Sort(captures)
		}
		got := fmt.Sprintf("server_version_major=%s\ntrack_counts=%s\nSQL: %s\n%s\n", serverMajor, trackCounts, accountingEvidenceQuery, strings.Join(captures, "\n"))
		path := filepath.Join("testdata", "graph_counters", shape+".out")
		if os.Getenv("GRAPH_COUNTER_FIXTURES") == "record" {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
		want, err := graphCounterFixtures.ReadFile(filepath.ToSlash(path))
		if err != nil {
			t.Fatalf("read F1 capture %s; record with GRAPH_COUNTER_FIXTURES=record go test ./internal/dispatch/store -run '^TestTransactionEffectCounterSemanticsOnTheServerUnderTest$' -count=1: %v", path, err)
		}
		if !bytes.Equal(want, []byte(got)) {
			t.Fatalf("F1 capture %s differs from PostgreSQL:\n--- want\n%s\n--- got\n%s", path, want, got)
		}
	})
	return db
}

func accountingNoticeTupleCount(t *testing.T, notice string) int64 {
	t.Helper()
	_, reply, ok := strings.Cut(notice, " PostgreSQL: ")
	if !ok {
		t.Fatal("counter notice has no PostgreSQL reply")
	}
	var evidence struct {
		T int64 `json:"t"`
	}
	if err := json.Unmarshal([]byte(reply), &evidence); err != nil {
		t.Fatal(err)
	}
	return evidence.T
}

func accountingCompareJSONTextFixture(t *testing.T, db *Store) {
	t.Helper()
	text, err := graphCounterFixtures.ReadFile("testdata/graph_counters/json_text.sql")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, statement := range pgmigrate.Statements(string(text)) {
		var answer string
		if err := db.Pool.QueryRow(t.Context(), statement).Scan(&answer); err != nil {
			t.Fatal(err)
		}
		t.Logf("F2 SQL: %s\nPostgreSQL: %s", statement, strconv.Quote(answer))
		lines = append(lines, answer)
	}
	got := strings.Join(lines, "\n") + "\n"
	path := filepath.Join("testdata", "graph_counters", "json_text.out")
	want, err := graphCounterFixtures.ReadFile(filepath.ToSlash(path))
	if err != nil {
		t.Fatalf("read F2 capture %s; use the README's psql capture command: %v", path, err)
	}
	if !bytes.Equal(want, []byte(got)) {
		t.Fatalf("F2 JSON text capture differs from PostgreSQL:\n--- want\n%s\n--- got\n%s", want, got)
	}
}
