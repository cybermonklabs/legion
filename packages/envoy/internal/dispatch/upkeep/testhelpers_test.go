package upkeep_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Run(func() int { return storetest.Main(m) })) }

type fixture struct {
	*store.Store
	handler   http.Handler
	documents *docs.Service
	reading   context.Context
}

func openFixture(t *testing.T, dropped bool) *fixture {
	t.Helper()
	f := &fixture{Store: storetest.Open(t), reading: testwait.ReadingContext(t)}
	exec(t, f.Pool, enqueuesTable)
	if dropped {
		exec(t, f.Pool, kepttriggers.DropSQL)
	}
	return f
}

const enqueuesTable = `create table enqueues (n bigint generated always as identity, write_xid xid8, written_at timestamptz,
	id text, content_hash text, outcome text)`

func recordEnqueue(ctx context.Context, tx pgx.Tx, key string, action upkeep.QueueAction) error {
	var mark *int64
	if action.Mark != nil {
		mark = &action.Mark.ID
	}
	_, err := tx.Exec(ctx, `insert into enqueues (write_xid, written_at, id, content_hash, outcome)
		select m.xid, coalesce(m.written_at, now()), $1, $2, $3 from (select) one left join search_upkeep_marks m on m.id = $4`,
		key, *action.Hash, action.Outcome, mark)
	return err
}

const upkeepSwitch = 20261230232000

func openBeforeUpkeepSwitch(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{Store: storetest.OpenWithout(t, upkeepSwitch), reading: testwait.ReadingContext(t)}
	exec(t, f.Pool, enqueuesTable)
	return f
}

func markingOff(t *testing.T, f *fixture) {
	t.Helper()
	exec(t, f.Pool, `update search_upkeep_state set marking = false, activated_at = null where id`)
}

func (f *fixture) api(t *testing.T, configure ...func(*api.DepsInput)) {
	t.Helper()
	f.registerAPI(t, configure...)
	f.request(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "UP", "name": "Upkeep"}, http.StatusCreated)
}

func (f *fixture) registerAPI(t *testing.T, configure ...func(*api.DepsInput)) {
	t.Helper()
	const serverURL = "https://dispatch.example"
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: f.Store, Events: broker, Origins: text.NewOrigins(serverURL), Settle: time.Hour})
	f.documents = documents
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	people := peoplestore.NewPgPeopleStore(f.Pool, auth.SingleSigningKey("signing-key"), nil)
	must(t, people.Record(t.Context(), "alice"))
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	must(t, err)
	input := api.DepsInput{
		Store: f.Store, Identity: identity.HeaderIdentity{People: people}, AgentTokens: tokens,
		ServerURL: serverURL, Docs: documents, Events: broker,
	}
	for _, cfg := range configure {
		cfg(&input)
	}
	deps, err := api.NewDeps(input)
	must(t, err)
	mux := http.NewServeMux()
	t.Cleanup(api.Register(mux, t.Context(), deps).Wait)
	f.handler = mux
}

func (f *fixture) request(t *testing.T, method, path string, body any, want int) []byte {
	t.Helper()
	req := request(t, method, path, body)
	res := httptest.NewRecorder()
	f.handler.ServeHTTP(res, req)
	return answered(t, res, want)
}

func request(t *testing.T, method, path string, body any) *http.Request {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		must(t, err)
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if m, ok := body.(map[string]any); ok && m["actor"] != nil {
		req.Header.Set("Authorization", "Bearer agent-token")
	} else {
		req.Header.Set("X-Dispatch-User", "alice")
	}
	return req
}

func answered(t *testing.T, res *httptest.ResponseRecorder, want int) []byte {
	t.Helper()
	if res.Code != want {
		t.Fatalf("HTTP %d, want %d: %s", res.Code, want, res.Body.String())
	}
	return res.Body.Bytes()
}

func (f *fixture) asyncRequest(t *testing.T, method, path string, body any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	req := request(t, method, path, body)
	return async(func() *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		f.handler.ServeHTTP(res, req)
		return res
	})
}

func async[T any](work func() T) <-chan T {
	result := make(chan T, 1)
	go func() { result <- work() }()
	return result
}

func (f *fixture) create(t *testing.T, title, body string) model.Issue {
	t.Helper()
	data := f.request(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "UP", "title": title, "spec": body, "force": true,
	}, http.StatusCreated)
	var issue model.Issue
	must(t, json.Unmarshal(data, &issue))
	if issue.Key == "" {
		t.Fatalf("create did not return an issue key: %s", data)
	}
	return issue
}

func (f *fixture) title(t *testing.T, key, title string) {
	t.Helper()
	f.request(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": title}, http.StatusOK)
}

func (f *fixture) upload(t *testing.T, key, name, body string) {
	t.Helper()
	upload := map[string]any{"name": name, "content": body}
	var replaced string
	err := f.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = $2`, key, name).Scan(&replaced)
	if !errors.Is(err, pgx.ErrNoRows) {
		must(t, err)
		_, token, err := f.documents.TextWithToken(t.Context(), replaced)
		must(t, err)
		upload["precondition"] = map[string]string{"document": token}
	}
	f.request(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", upload, http.StatusCreated)
}

func (f *fixture) named(t *testing.T, issue model.Issue) {
	t.Helper()
	f.request(t, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions", map[string]any{"summary": "Checkpoint"}, http.StatusCreated)
}

func (f *fixture) worker(t *testing.T) (*upkeep.TestWorker, *duty.Hold) {
	t.Helper()
	leases := storetest.RawLeases(t, f.Pool)
	id := uuid.New()
	hold, err := duty.TryHold(t.Context(), leases, upkeep.HoldName, id, duty.HoldOptions{
		TTL: time.Minute, Renew: 5 * time.Second, Margin: 2 * time.Second,
	})
	must(t, err)
	if hold == nil {
		t.Fatal("search upkeep hold was not available")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	w := upkeep.NewTestWorker(leases, id)
	w.OnEnqueue(recordEnqueue)
	return w, hold
}

func (f *fixture) start(t *testing.T, logger *slog.Logger) {
	t.Helper()
	callers, err := f.Pool.Leases()
	must(t, err)
	leases, err := callers.ForAll(upkeep.LeaseCallers()...)
	must(t, err)
	cfg := upkeep.Config{Leases: leases, Logger: logger}
	cfg.OnEnqueue(recordEnqueue)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, cfg)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "search upkeep to stop", done)
	})
}

func drain(t *testing.T, worker *upkeep.TestWorker, f *fixture) {
	t.Helper()
	for {
		more, err := worker.Batch(t.Context())
		must(t, err)
		if !more {
			break
		}
	}
	requireNoMarkLeft(t, f)
}

func requireNoMarkLeft(t *testing.T, f *fixture) {
	t.Helper()
	if n := number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources); n != 0 {
		t.Fatalf("search upkeep left %d owned marks after draining", n)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type executer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func exec(t *testing.T, db executer, statement string, args ...any) {
	t.Helper()
	_, err := db.Exec(t.Context(), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func number(t *testing.T, f *fixture, sql string, args ...any) int {
	t.Helper()
	var n int
	must(t, f.Pool.QueryRow(f.reading, sql, args...).Scan(&n))
	return n
}

func textAt(t *testing.T, f *fixture, sql string, args ...any) string {
	t.Helper()
	var text string
	must(t, f.Pool.QueryRow(f.reading, sql, args...).Scan(&text))
	return text
}

func currentText(t *testing.T, f *fixture, key string) string {
	t.Helper()
	return textAt(t, f, `select issue_embedding_text(title, issue_embedding_spec(key)) from issues where key = $1`, key)
}

func requireQueue(t *testing.T, f *fixture, key, want string) {
	t.Helper()
	got := textAt(t, f, `select text_snapshot from embedding_queue where kind = 'issue' and id = $1`, key)
	if got != want {
		t.Fatalf("queued %q = %q, want %q", key, got, want)
	}
}

func saveVector(t *testing.T, f *fixture, key, body string) {
	t.Helper()
	exec(t, f.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
		values ('issue', $1, $2, $3, $3, 'test-model', $4::text::vector)
		on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, model = excluded.model,
		content_hash = excluded.content_hash, embedded_hash = excluded.embedded_hash, embedding = excluded.embedding`, key, body, hash(body), vector)
	exec(t, f.Pool, `delete from embedding_queue where kind = 'issue' and id = $1`, key)
}

var vector = "[1" + strings.Repeat(",0", embed.Dimension-1) + "]"

func hash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

type audit struct{ xid, key, hash, outcome string }

func queuedWrite(t *testing.T, f *fixture, key string) audit {
	t.Helper()
	return audit{
		xid: textAt(t, f, `select xid::text from search_upkeep_marks where source = any($1) and source = 'issue_text'
			and key = $2 order by id desc limit 1`, upkeep.OwnSources, key),
		key: key, hash: hash(currentText(t, f, key)), outcome: "queued",
	}
}

func requireAudits(t *testing.T, f *fixture, want ...audit) {
	t.Helper()
	rows, err := f.Pool.Query(t.Context(), `select coalesce(write_xid::text, ''), id, content_hash, outcome
		from enqueues order by n`)
	must(t, err)
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (audit, error) {
		var a audit
		err := row.Scan(&a.xid, &a.key, &a.hash, &a.outcome)
		return a, err
	})
	must(t, err)
	if !slices.Equal(got, want) {
		t.Fatalf("enqueues = %+v, want %+v", got, want)
	}
}

func treatAsAutovacuum(t *testing.T, w *upkeep.TestWorker, tx pgx.Tx) {
	t.Helper()
	w.ReadActivityFrom(fmt.Sprintf(`(select pid, datname, usesysid, application_name,
			case when pid = %d then 'autovacuum worker' else backend_type end as backend_type
		from pg_catalog.pg_stat_activity)`, txPID(t, tx)))
}

func begin(t *testing.T, f *fixture, level pgx.TxIsoLevel) pgx.Tx {
	t.Helper()
	tx, err := f.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
	must(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func sqlState(t *testing.T, err error, want string) {
	t.Helper()
	if !store.ReadSQLState(err).Is(want) {
		t.Fatalf("%v, want SQLSTATE %s", err, want)
	}
}

func holdEvent(t *testing.T, f *fixture, issue string) pgx.Tx {
	t.Helper()
	issue = strings.ReplaceAll(issue, "'", "''")
	exec(t, f.Pool, fmt.Sprintf(`create function test_hold_event() returns trigger language plpgsql as $$
		begin if new.issue_key = '%s' then perform pg_advisory_xact_lock(737301); end if; return null; end $$;
		create trigger zz_test_hold_event after insert on events for each row execute function test_hold_event()`, issue))
	tx := begin(t, f, pgx.ReadCommitted)
	exec(t, tx, `select pg_advisory_xact_lock(737301)`)
	return tx
}

func holdTitle(t *testing.T, f *fixture, title string, refuse bool) pgx.Tx {
	t.Helper()
	escaped := strings.ReplaceAll(title, "'", "''")
	failure := ""
	if refuse {
		failure = `raise exception 'test rolls back this write';`
	}
	exec(t, f.Pool, fmt.Sprintf(`create function test_hold_title() returns trigger language plpgsql as $$
		begin if new.title = '%s' then perform pg_advisory_xact_lock(737301); %s end if; return null; end $$;
		create trigger zz_test_hold_title after update of title on issues for each row execute function test_hold_title()`, escaped, failure))
	tx := begin(t, f, pgx.ReadCommitted)
	exec(t, tx, `select pg_advisory_xact_lock(737301)`)
	return tx
}

func txPID(t *testing.T, tx pgx.Tx) int32 {
	t.Helper()
	return int32(storetest.ConnOf(tx).PgConn().PID())
}
