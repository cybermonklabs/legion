package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	dispatchidentity "github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/pglisten"
)

func newCopyTestServer(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	handler, _ := newCopyTestServerWith(t, database, func(*dispatchapi.DepsInput) {})
	return handler
}

const settlesAtTheStop = time.Hour

func newStoppableCopyTestServer(t *testing.T, database *store.Store) (http.Handler, func()) {
	t.Helper()
	handler, _, stop := startCopyTestServer(t, database, settlesAtTheStop, func(*dispatchapi.DepsInput) {})
	return handler, stop
}

func stopBeforePlanting(t *testing.T, ctx context.Context, database *store.Store, stop func()) {
	t.Helper()
	stop()
	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from doc_settlements_pending`).Scan(&owed); err != nil || owed != 0 {
		t.Fatalf("the stopped server left %d documents to settle, and a settlement deletes rows a test plants: %v", owed, err)
	}
}

func newCopyTestServerWith(t *testing.T, database *store.Store, set func(*dispatchapi.DepsInput)) (http.Handler, dispatchapi.Background) {
	t.Helper()
	handler, background, stop := startCopyTestServer(t, database, docs.DefaultSettle, set)
	t.Cleanup(stop)
	return handler, background
}

func startCopyTestServer(t *testing.T, database *store.Store, settle time.Duration, set func(*dispatchapi.DepsInput)) (http.Handler, dispatchapi.Background, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	broker := events.NewBroker()
	ident := dispatchidentity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("copy-test-signing-key"), nil)}
	docSvc := docs.New(docs.Deps{
		Store:    database,
		Events:   broker,
		Identity: ident,
		Settle:   settle,
	})
	input := dispatchapi.DepsInput{
		Store:    database,
		Identity: ident,
		Docs:     docSvc,
		Events:   broker,
	}
	set(&input)
	if input.Notices == nil {
		input.Notices = &pglisten.Hub{Owner: "copy-test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
			return database.Pool.Dedicated(ctx, store.ListenerApplicationPrefix+"copy-test")
		}}
	}
	notices := input.Notices
	notices.SignalOnly(events.EventsChannel)
	wakes, err := database.Pool.EventWakes()
	if err != nil {
		t.Fatalf("open the event wakes' pool: %v", err)
	}
	waker := events.NewLogWaker(wakes)
	waker.Readers = func() { notices.Signal(events.EventsChannel) }
	deps, err := dispatchapi.NewDeps(input)
	if err != nil {
		cancel()
		_ = docSvc.Shutdown(context.Background())
		t.Fatalf("api.NewDeps: %v", err)
	}
	mux := http.NewServeMux()
	bg := dispatchapi.Register(mux, ctx, deps)
	var heard sync.WaitGroup
	heard.Go(func() { notices.Run(ctx) })
	heard.Go(func() { waker.Run(ctx) })
	var once sync.Once
	return mux, bg, func() {
		once.Do(func() {
			cancel()
			heard.Wait()
			bg.Wait()
			wakes.Close()
			if err := docSvc.Shutdown(context.Background()); err != nil {
				t.Errorf("shutdown docs service: %v", err)
			}
		})
	}
}

func copyTestPost(t *testing.T, handler http.Handler, path, body string) []byte {
	t.Helper()
	return copyTestSend(t, handler, http.MethodPost, path, body)
}

func copyTestSend(t *testing.T, handler http.Handler, method, path, body string) []byte {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("%s %s -> %d: %s", method, path, rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

// uploadTextFile uploads body as the file name through the server, and answers the artifact's id.
func uploadTextFile(t *testing.T, handler http.Handler, path, name, body string) string {
	t.Helper()
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	named := writer.WriteField("name", name)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	_, written := io.WriteString(part, body)
	if err := errors.Join(named, written, writer.Close()); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &form)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &uploaded); err != nil || rec.Code != http.StatusCreated || uploaded.Artifact.ID == "" {
		t.Fatalf("POST %s -> %d: %s (%v)", path, rec.Code, rec.Body.String(), err)
	}
	return uploaded.Artifact.ID
}

const copyTestMultiple = 3

func countTable(t testing.TB, ctx context.Context, pool *store.Pool, table string) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(ctx, `select count(*) from `+quoteIdent(table)).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

var copySmallTitles = []string{"Harbour crane calibration", "Glacier survey logistics", "Violin bridge repair", "Orchard pruning schedule"}

func writeSmallCopySource(t *testing.T, database *store.Store, key string, n int) {
	t.Helper()
	t.Run("write "+key, func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"`+key+`","name":"Copy source"}`)
		for i := 1; i <= n; i++ {
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"`+key+`","title":"`+copySmallTitles[i-1]+`","spec":"# Spec\n\nCopied text.\n"}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"-"+strconv.Itoa(i)+"/comments", `{"body":"A comment on the copied issue."}`)
		}
	})
}

func replicaKey(t testing.TB, key string, np, r int) string {
	t.Helper()
	i := strings.LastIndexByte(key, '-')
	n, err := strconv.Atoi(key[i+1:])
	if i < 0 || err != nil {
		t.Fatalf("%q is no issue key", key)
	}
	return key[:i] + "-" + strconv.Itoa(n+r*np)
}

func writeResumeCopySource(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	t.Run("write resume source", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"RES","name":"Resume source"}`)
		for i := 1; i <= 4; i++ {
			key := "RES-" + strconv.Itoa(i)
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"RES","title":"`+copySmallTitles[i-1]+`","spec":"# Spec\n\nCopied text.\n"}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/comments", `{"body":"A comment on the copied issue."}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/messages", `{"body":"A message on the copied issue."}`)
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/asks", `{"question":"Ship `+key+`?","urgency":"low","options":[{"label":"Yes","description":"Ship"}]}`)
			checkID := "k" + strconv.Itoa(i)
			verification := ":::check{#" + checkID + " surface=\"cli\" run=\"go test ./...\" negative_control=\"Break the fixture check.\"}\nResume verification check.\n:::\n"
			artifactBody, err := json.Marshal(map[string]any{"name": "verification.md", "content": verification})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/artifacts", string(artifactBody))
			resultBody, err := json.Marshal(map[string]any{
				"check": checkID, "surface": "cli", "run": "go test ./...",
				"observed":         "fixture check " + checkID + " passed",
				"commit":           fmt.Sprintf("%040x", i),
				"negative_control": "fails when broken", "verdict": "pass",
			})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues/"+key+"/results", string(resultBody))
		}
	})
	for i := 1; i <= 2; i++ {
		sid := "resume-session-" + strconv.Itoa(i)
		if _, err := database.Pool.Exec(ctx, `insert into session_titles (session_id, title, titled_at) values ($1, $2, now()) on conflict (session_id) do nothing`, sid, fmt.Sprintf("Resume session %d", i)); err != nil {
			t.Fatalf("insert session_titles: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into session_owners (session_id, login, first_at) values ($1, 'alice', now())`, sid); err != nil {
			t.Fatalf("insert session_owners: %v", err)
		}
	}
}
