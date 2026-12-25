package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

type zzTreeReadObservation struct {
	at time.Time
	deadline time.Time
	hasDeadline bool
	holds bool
}

type zzFinalTreeTrace struct {
	once sync.Once
	read chan zzTreeReadObservation
}

func (tr *zzFinalTreeTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.TrimSpace(data.SQL) == strings.TrimSpace(texttrees.ReadStatement) {
		deadline, bounded := ctx.Deadline()
		tr.once.Do(func() { tr.read <- zzTreeReadObservation{time.Now(), deadline, bounded, poolguard.HoldsPooledConnection(ctx)} })
	}
	return ctx
}

func (*zzFinalTreeTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestZZTesterColdFinalComponentReasonStaysWithinStreamBound(t *testing.T) {
	rawDB := storetest.Open(t)
	trace := &zzFinalTreeTrace{read: make(chan zzTreeReadObservation, 1)}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{store: rawDB, identity: headerIdentity(rawDB), tracer: trace})
	keys := seedSmallStreamIssues(t, rawDB, "FINAL", 501)
	reason := fmt.Sprintf("Cold component reason %s %d", t.Name(), time.Now().UnixNano())
	if _, err := rawDB.Pool.Exec(t.Context(), `insert into issue_components(issue_key, mode, reason) values ($1, 'none', $2)`, keys[len(keys)-1], reason); err != nil {
		t.Fatal(err)
	}
	const bound = 2 * time.Second
	setIssueStreamBound(served, bound)
	locked := make(chan struct{})
	var lockTx pgx.Tx
	var unlockOnce sync.Once
	unlock := func() {
		unlockOnce.Do(func() {
			if lockTx != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = lockTx.Rollback(ctx)
			}
		})
	}
	setIssueStreamBeforeFetch(served, func(_ context.Context, fetch int, _ pgx.Tx) error {
		if fetch != 2 {
			return nil
		}
		lockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var err error
		lockTx, err = rawDB.Pool.Begin(lockCtx)
		if err != nil {
			return err
		}
		if _, err := lockTx.Exec(lockCtx, "lock table public.text_trees in access exclusive mode"); err != nil {
			return err
		}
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
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/api/v1/issues?project=FINAL", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Dispatch-User", "alice")
	req.Header.Set("Dispatch-Trees", "1")
	req.Header.Set("Accept-Encoding", "identity")
	started := time.Now()
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("GET status=%d body=%s", response.StatusCode, body)
	}
	decoder := json.NewDecoder(response.Body)
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		t.Fatalf("first streamed token=%v err=%v", token, err)
	}
	var first json.RawMessage
	if err := decoder.Decode(&first); err != nil {
		t.Fatalf("first issue was not received: %v", err)
	}
	drained := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, response.Body)
		close(drained)
	}()
	select {
	case <-locked:
	case <-time.After(3 * time.Second):
		t.Fatal("second fetch did not acquire the text_trees lock")
	}
	select {
	case observed := <-trace.read:
		t.Logf("final-block text_trees.ReadKeys at %v: context deadline=%v present=%v pooled-connection mark=%v", observed.at.Sub(started), observed.deadline.Sub(started), observed.hasDeadline, observed.holds)
	case <-ended:
		unlock()
		t.Fatal("probe did not reach its cold final-block text_trees read")
	case <-time.After(3 * time.Second):
		t.Fatal("no final-block text_trees read or request completion observed")
	}
	until := time.Until(started.Add(bound + time.Second))
	if until < 0 {
		until = 0
	}
	select {
	case end := <-ended:
		t.Logf("request returned at %v while text_trees remained locked", end.Sub(started))
	case <-time.After(until):
		t.Errorf("request still holds a pooled connection after %v with stream bound %v; acquired=%d, access lines=%d while final text_trees.ReadKeys is locked", time.Since(started), bound, database.Pool.Stat().AcquiredConns(), len(accesslogtest.Lines(logged.String())))
		unlock()
		select {
		case end := <-ended:
			t.Logf("request returned at %v only after releasing text_trees lock", end.Sub(started))
		case <-time.After(5 * time.Second):
			t.Fatal("request did not return after the text_trees lock was released")
		}
	}
	unlock()
	select {
	case <-drained:
	case <-time.After(5 * time.Second):
		t.Fatal("client body reader did not return")
	}
	for _, line := range accesslogtest.Lines(logged.String()) {
		t.Logf("access log after unlock: %s", line)
	}
}
