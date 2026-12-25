package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type zzFinalReasonRead struct {
	at time.Time
	bounded bool
}

type zzFinalReasonTrace struct {
	once sync.Once
	read chan zzFinalReasonRead
}

func (tr *zzFinalReasonTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.TrimSpace(data.SQL) == strings.TrimSpace(texttrees.ReadStatement) {
		_, bounded := ctx.Deadline()
		tr.once.Do(func() { tr.read <- zzFinalReasonRead{time.Now(), bounded} })
	}
	return ctx
}

func (*zzFinalReasonTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestZZTesterColdFinalReasonCompletesWhileStoredTreesAreLocked(t *testing.T) {
	rawDB := storetest.Open(t)
	trace := &zzFinalReasonTrace{read: make(chan zzFinalReasonRead, 1)}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{store: rawDB, identity: headerIdentity(rawDB), tracer: trace})
	keys := seedSmallStreamIssues(t, rawDB, "FINAL", 3)
	reason := fmt.Sprintf("Cold **component** reason %s %d", t.Name(), time.Now().UnixNano())
	if _, err := rawDB.Pool.Exec(t.Context(), `insert into issue_components(issue_key, mode, reason) values ($1, 'none', $2)`, keys[len(keys)-1], reason); err != nil {
		t.Fatal(err)
	}
	const bound = 2 * time.Second
	setIssueStreamBound(served, bound)
	setIssueStreamBlockSize(served, 2)
	locked := make(chan struct{})
	var lockMu sync.Mutex
	var lockTx pgx.Tx
	lockClosed := false
	unlock := func() {
		lockMu.Lock()
		defer lockMu.Unlock()
		lockClosed = true
		if lockTx != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = lockTx.Rollback(ctx)
			lockTx = nil
		}
	}
	setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
		if fetch != 2 {
			return nil
		}
		lockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tx, err := rawDB.Pool.Begin(lockCtx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(lockCtx, "lock table public.text_trees in access exclusive mode"); err != nil {
			_ = tx.Rollback(lockCtx)
			return err
		}
		lockMu.Lock()
		if lockClosed {
			lockMu.Unlock()
			_ = tx.Rollback(lockCtx)
			return context.Canceled
		}
		lockTx = tx
		lockMu.Unlock()
		close(locked)
		return nil
	})
	logged := captureLog(t)
	ended := make(chan time.Time, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { ended <- time.Now() }()
		handler.ServeHTTP(w, r)
	}))
	defer func() {
		unlock()
		ts.CloseClientConnections()
		ts.Close()
	}()
	client := ts.Client()
	client.Timeout = 12 * time.Second
	request := func() *http.Request {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/api/v1/issues?project=FINAL", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set("Dispatch-Trees", "1")
		req.Header.Set("Accept-Encoding", "identity")
		return req
	}
	started := time.Now()
	response, err := client.Do(request())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("GET status=%d body=%s", response.StatusCode, body)
	}
	var first [1]byte
	if _, err := io.ReadFull(response.Body, first[:]); err != nil || first[0] != '[' {
		t.Fatalf("first streamed byte=%q err=%v", first, err)
	}
	type bodyResult struct {
		body []byte
		err error
	}
	drained := make(chan bodyResult, 1)
	go func() {
		body, err := io.ReadAll(response.Body)
		drained <- bodyResult{append([]byte{'['}, body...), err}
	}()
	select {
	case <-locked:
	case <-time.After(3 * time.Second):
		t.Fatal("second fetch did not acquire the text_trees lock")
	}
	var returned time.Time
	select {
	case returned = <-ended:
	case <-time.After(max(time.Until(started.Add(bound+time.Second)), 0)):
		select {
		case read := <-trace.read:
			t.Logf("unexpected final ReadKeys at %v, deadline present=%v", read.at.Sub(started), read.bounded)
		default:
		}
		t.Errorf("request did not finish while text_trees stayed locked: elapsed=%v bound=%v acquired=%d", time.Since(started), bound, database.Pool.Stat().AcquiredConns())
		unlock()
		select {
		case returned = <-ended:
			t.Logf("request returned at %v only after unlocking stored trees", returned.Sub(started))
		case <-time.After(5 * time.Second):
			t.Fatal("request did not return after releasing stored trees")
		}
	}
	if elapsed := returned.Sub(started); elapsed >= bound {
		t.Errorf("request completion %v exceeds stream bound %v", elapsed, bound)
	}
	select {
	case read := <-trace.read:
		t.Errorf("final block read stored trees at %v, deadline present=%v", read.at.Sub(started), read.bounded)
	default:
	}
	var got bodyResult
	select {
	case got = <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("client body did not finish")
	}
	if got.err != nil {
		t.Fatalf("streamed body did not complete: %v", got.err)
	}
	var issues []displaymodel.IssueSummary
	if err := json.Unmarshal(got.body, &issues); err != nil {
		t.Fatalf("streamed body is not a complete issue array: %v", err)
	}
	if len(issues) != len(keys) || issues[len(issues)-1].Key != keys[len(keys)-1] {
		t.Fatalf("streamed issues=%v, want ordered keys %v", issues, keys)
	}
	last := issues[len(issues)-1]
	if last.Components.Mode != "none" || last.Components.Reason == nil || *last.Components.Reason != reason || len(last.ComponentsReasonTree) == 0 {
		t.Fatalf("cold final reason/tree missing: %+v", last)
	}
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("request access lines=%d, want 1", len(lines))
	}
	line := lines[0]
	for name, want := range map[string]string{"status":"200", "stream_fetches":"2"} {
		if got, ok := horizontest.Field(line, name); !ok || got != want {
			t.Errorf("%s=%q present=%v, want %q in %s", name, got, ok, want, line)
		}
	}
	for _, name := range []string{"aborted", "stream_end"} {
		if value, present := horizontest.Field(line, name); present {
			t.Errorf("successful locked-tree request has %s=%q", name, value)
		}
	}
	if _, ok := horizontest.Field(line, "stream_hold_ms"); !ok {
		t.Error("request did not record its stream connection hold")
	}
	if count, ok := horizontest.Field(line, "bytes"); !ok || count != strconv.Itoa(len(got.body)) {
		t.Errorf("recorded bytes=%q present=%v, want %d", count, ok, len(got.body))
	}
	if acquired := database.Pool.Stat().AcquiredConns(); acquired != 0 {
		t.Errorf("server pool still holds %d connection(s) after completion under text_trees lock", acquired)
	}
	t.Logf("completed %d issues with cold final reason under stored-tree lock at %v: %s", len(issues), returned.Sub(started), line)
	unlock()
	requireStreamPoolClean(t, database, 0)
	setIssueStreamBeforeFetch(served, nil)
	setIssueStreamBuffered(served, true)
	reference, err := client.Do(request())
	if err != nil {
		t.Fatal(err)
	}
	defer reference.Body.Close()
	want, err := io.ReadAll(reference.Body)
	if err != nil || reference.StatusCode != http.StatusOK || !bytes.Equal(got.body, want) {
		t.Fatalf("locked stream differs from buffered response: status=%d read=%v streamed=%d buffered=%d", reference.StatusCode, err, len(got.body), len(want))
	}
	t.Logf("locked stream and buffered response are byte-identical (%d bytes)", len(want))
}
