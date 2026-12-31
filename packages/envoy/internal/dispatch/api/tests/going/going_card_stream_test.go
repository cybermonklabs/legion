//go:build testhooks

package going_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func seedShortCardWithoutLocalWorker(t *testing.T, s *api.ServerForTest) string {
	t.Helper()
	run, err := api.ServerRecordGoingRequestForTest(s, t.Context(), model.Actor{Kind: "user", ID: "alice"}, "", "Where is the ferry?")
	if err != nil {
		t.Fatal(err)
	}
	return run.ID
}

func readShortCardOverHTTP(t *testing.T, ctx context.Context, host *httptest.Server, id string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+"/api/v2/going-requests/"+id+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Dispatch-User", "alice")
	res, err := host.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestShortCardStreamsCapReadersByRunAndPerson(t *testing.T) {
	t.Parallel()
	h, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	s := testserver.DirectServer(deps)
	host := httptest.NewServer(h)
	defer host.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var held []io.ReadCloser
	defer func() {
		for _, body := range held {
			_ = body.Close()
		}
	}()
	hold := func(id string) {
		t.Helper()
		res := readShortCardOverHTTP(t, ctx, host, id)
		held = append(held, res.Body)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("reader below limit: HTTP %d, want 200", res.StatusCode)
		}
	}
	refuse := func(id, reason string) {
		t.Helper()
		res := readShortCardOverHTTP(t, ctx, host, id)
		defer res.Body.Close()
		if res.StatusCode != http.StatusTooManyRequests {
			t.Errorf("%s: HTTP %d, want 429", reason, res.StatusCode)
			return
		}
		body, err := io.ReadAll(res.Body)
		if err != nil || !strings.Contains(string(body), reason) {
			t.Fatalf("refusal body %q, error %v, want %q", body, err, reason)
		}
	}
	first := seedShortCardWithoutLocalWorker(t, s)
	for range 4 {
		hold(first)
	}
	refuse(first, "this run already has 4 streams open")
	for range 4 {
		id := seedShortCardWithoutLocalWorker(t, s)
		for range 4 {
			hold(id)
		}
	}
	refuse(seedShortCardWithoutLocalWorker(t, s), "you already have 20 streams open")
}

func TestShortCardReaderClosesOnShutdownWithoutEndingRemoteRun(t *testing.T) {
	t.Parallel()
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	h, _, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Lifetime: lifetime})
	s := testserver.DirectServer(deps)
	id := seedShortCardWithoutLocalWorker(t, s)
	host := httptest.NewServer(h)
	defer host.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	res := readShortCardOverHTTP(t, ctx, host, id)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("reader: HTTP %d, want 200", res.StatusCode)
	}
	stop()
	body, err := io.ReadAll(res.Body)
	if err != nil || len(body) != 0 {
		t.Fatalf("reader did not close without a frame after shutdown: %q (%v)", body, err)
	}
	frames, state, err := api.ServerReadGoingStreamForTest(s, t.Context(), id, 0)
	if err != nil || len(frames) != 0 || state.Terminal != 0 {
		t.Fatalf("reader changed the remote run: %d frames, terminal=%d, error=%v", len(frames), state.Terminal, err)
	}
}
