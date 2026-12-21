package creationhold

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.Main.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// thisRelease is the schema version the rows read the fleet against, the version whose blocks a
// release of 19 cannot read.
const thisRelease = 20

const testRevision = "test-revision"

// start is where each row's fake clock starts.
var start = time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC)

func exec(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// project makes each project of keys, public.
func project(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	for _, key := range keys {
		exec(t, database, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, key)
	}
}

// name has legion_settings name each daemon of projects.
func name(t *testing.T, database *store.Store, projects ...string) {
	t.Helper()
	for _, key := range projects {
		exec(t, database, `insert into legion_settings (project, state_url, created_by) values ($1, 'https://daemon.example', '{"kind":"user","id":"alice"}')`, key)
	}
}

// declare records contract as project's daemon's declaration at now through q.
func declare(t *testing.T, q store.Queryer, log *slog.Logger, project string, contract *int, now time.Time) {
	t.Helper()
	if err := Record(context.Background(), q, log, testRevision, project, contract, now); err != nil {
		t.Fatalf("record %s's declaration: %v", project, err)
	}
}

func read(t *testing.T, q store.Queryer, now time.Time) Hold {
	t.Helper()
	hold, err := Read(context.Background(), q, thisRelease, now)
	if err != nil {
		t.Fatalf("read the hold: %v", err)
	}
	return hold
}

// discard is a logger for the rows that read no line.
var discard = slog.New(slog.DiscardHandler)

// lines is a JSON logger whose lines a row reads back.
type lines struct{ buffer bytes.Buffer }

func (l *lines) logger() *slog.Logger { return slog.New(slog.NewJSONHandler(&l.buffer, nil)) }

// take answers each line written since the last take, decoded.
func (l *lines) take(t *testing.T) []map[string]any {
	t.Helper()
	var taken []map[string]any
	for _, text := range strings.Split(strings.TrimSpace(l.buffer.String()), "\n") {
		if text == "" {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("decode the line %s: %v", text, err)
		}
		taken = append(taken, line)
	}
	l.buffer.Reset()
	return taken
}

func shownJSON(t *testing.T, shown Shown) string {
	t.Helper()
	text, err := json.Marshal(shown)
	if err != nil {
		t.Fatalf("marshal %+v: %v", shown, err)
	}
	return string(text)
}
