package identity

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
func TestEachRequestOfAJoinedReadHasItsWaitAsItsFirst(t *testing.T) {
	const held = 40 * time.Millisecond
	logged := &logtest.Buffer{}
	t.Cleanup(accesslog.SetOutput(logged))
	cache := NewCache(clocktest.New(cacheStart))
	hash := sha256.Sum256([]byte("dsp_joined"))
	entered, release := make(chan struct{}), make(chan struct{})
	lookUp := func(ctx context.Context, _ [sha256.Size]byte, _ Read) (KeptToken, bool, error) {
		wait := accesslog.SharedWaitOf(ctx)
		wait.Begin(time.Now())
		close(entered)
		<-release
		wait.End(time.Now(), true)
		return KeptToken{ID: "a-token"}, true, nil
	}
	served := make(chan struct{}, 3)
	serve := func(ctx context.Context, joining chan<- struct{}) {
		handle := func(_ http.ResponseWriter, r *http.Request) {
			close(joining)
			if _, _, err := cache.JoinToken(r.Context(), hash, lookUp); err != nil && ctx.Err() == nil {
				t.Errorf("join the token's lookup: %v", err)
			}
		}
		accesslog.HandlerOn("/r", http.HandlerFunc(handle), nil, nil, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/r", nil))
		served <- struct{}{}
	}
	leaving, leave := context.WithCancel(t.Context())
	defer leave()
	for _, ctx := range []context.Context{t.Context(), t.Context(), leaving} {
		joining := make(chan struct{})
		go serve(ctx, joining)
		testwait.Receive(t, "a request to ask for the token", joining)
		testwait.Receive(t, "the token's lookup to start", entered)
	}
	testwait.Pause(held)
	leave()
	testwait.Receive(t, "the request that leaves", served)
	close(release)
	testwait.Receive(t, "one request that stays", served)
	testwait.Receive(t, "the other request that stays", served)
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 3 {
		t.Fatalf("%d request lines, want 3:\n%s", len(lines), logged.String())
	}
	for _, line := range lines {
		if ms, err := strconv.ParseInt(accesslogtest.Field(line, "db_first_wait_ms"), 10, 64); err != nil || ms < held.Milliseconds()/2 {
			t.Errorf("the line %q has not the wait of the lookup that the requests shared (%v)", line, err)
		}
	}
}
