//go:build testhooks

package docs

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADocumentSocketRefusedAConnectionSaysToComeBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	service, _ := newHeldAppendsService(t, database)
	var handsOver atomic.Bool
	service.afterSocketAdmitted = func(room string) {
		if handsOver.Load() {
			service.failRoom(room, errors.New("the admission's room failed"))
			service.evictions.Wait()
		}
	}
	var refusedWait atomic.Int64
	refusals := make(chan *connwait.RefusedWait, 1)
	admission := accesslog.HandlerOn("/ws/doc/{room}", http.HandlerFunc(service.ServeHTTP), nil, slog.New(slog.DiscardHandler), nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, refusal := connwait.RefuseWait(r.Context(), int(refusedWait.Load()))
		refusals <- refusal
		admission.ServeHTTP(w, r.WithContext(ctx))
	}))
	testcleanup.Add(t, server.Close)

	opens := func(t *testing.T, url string, nth int) bool {
		t.Helper()
		refusedWait.Store(int64(nth))
		connection, response, err := documentDialer(t).Dial(url, http.Header{"X-Dispatch-User": []string{"alice"}})
		if connection != nil {
			defer leaveDocument(connection)
		}
		if response == nil {
			t.Fatalf("dial the document socket: %v, with no response", err)
		}
		if !testwait.Receive(t, "the upgrade's request", refusals).Reached() {
			if err != nil {
				t.Fatalf("the upgrade answered %s before it came to wait %d: %v", response.Status, nth, err)
			}
			return true
		}
		if err == nil {
			t.Fatalf("the socket opened, though wait %d of its upgrade was refused", nth)
		}
		var refusal struct {
			Code string `json:"code"`
		}
		decoded := json.NewDecoder(response.Body).Decode(&refusal)
		status, code := http.StatusServiceUnavailable, "DATABASE_BUSY"
		if nth == 1 {
			status, code = http.StatusTooManyRequests, "OVERLOADED"
		}
		retry := response.Header.Get("Retry-After")
		if response.StatusCode != status || refusal.Code != code || !slices.Contains([]string{"1", "2", "3"}, retry) {
			t.Errorf("a refused wait %d answered %d %q (%v) with Retry-After %q, want %d %s and 1 to 3 s",
				nth, response.StatusCode, refusal.Code, decoded, retry, status, code)
		}
		return false
	}

	opened := map[string]int{}
	for _, row := range []struct {
		name, url string
		handsOver bool
	}{
		{"an earlier page", socketURL(server.URL, artifactID), false},
		{"a page that counts deletes", countedSocketURL(server.URL, artifactID, ""), false},
		{"a page whose room hands over", countedSocketURL(server.URL, artifactID, ""), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			handsOver.Store(row.handsOver)
			nth := 1
			for !opens(t, row.url, nth) {
				nth++
			}
			if nth == 1 {
				t.Fatal("the upgrade waited for no connection, so no wait of it was refused")
			}
			opened[row.name] = nth
		})
	}
	if stays, handed := opened["a page that counts deletes"], opened["a page whose room hands over"]; stays != 0 && handed != 0 && handed <= stays {
		t.Errorf("the upgrade opened at wait %d where its room handed over and at %d where it did not, so it did not read its issue again", handed, stays)
	}
}

func TestAnOpenDocumentSocketWaitsForAConnectionHoweverLongItTakes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocuments(t, database, 1)[0]
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	bounded := storetest.WithConnectionWaits(t, database, bounds, 6)
	service, _ := newHeldAppendsService(t, bounded)
	server := httptest.NewServer(accesslog.HandlerOn("/ws/doc/{room}", http.HandlerFunc(service.ServeHTTP), nil, slog.New(slog.DiscardHandler), nil))
	testcleanup.Add(t, server.Close)
	if err := service.ArmSocketPause(artifactID, SocketPauseBeforeToken); err != nil {
		t.Fatal(err)
	}
	connection := admitSocketAt(t, countedSocketURL(server.URL, artifactID, ""), "a page that counts deletes")
	defer leaveDocument(connection)
	sendToken(t, connection, artifactID, "0")
	if err := service.AwaitSocketParked(testwait.Context(t), artifactID, SocketPauseBeforeToken); err != nil {
		t.Fatalf("the socket never came to read the document's deletes: %v", err)
	}
	release := storetest.HoldConnections(t, bounded.Pool, 0)
	if _, err := service.ReleaseSocketPause(artifactID, SocketPauseBeforeToken); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(4*bounds.Later, release)
	began := time.Now()
	readUntil(t, connection, 2)
	if waited := time.Since(began); waited < 2*bounds.Later {
		t.Errorf("the socket was answered after %s while the pool was held for %s", waited, 4*bounds.Later)
	}
}
