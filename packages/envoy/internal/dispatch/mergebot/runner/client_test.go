package runner

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// authorizations serves the runner's health and records each request's Authorization header.
func authorizations(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"arch":"x86_64","exclude_tags":[],"probes":{}}`)
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// The client reads its token file again for each call, since the kubelet rewrites a projected
// token before it expires: the runner sees the token the file held at each call.
func TestTheClientReadsItsTokenFileAtEachCall(t *testing.T) {
	t.Parallel()
	server, seen := authorizations(t)
	file := filepath.Join(t.TempDir(), "token")
	client := NewHTTPClient(server.URL, file, server.Client())
	tokens := []string{"token-one", "token-two"}
	var want []string
	for _, token := range tokens {
		if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := client.Health(context.Background()); err != nil {
			t.Fatal(err)
		}
		want = append(want, "Bearer "+token)
	}
	if got := seen(); !slices.Equal(got, want) {
		t.Fatalf("the runner saw %q, want %q", got, want)
	}
}

// A token file that cannot be read fails the call before it reaches the runner.
func TestAClientWithoutItsTokenFileCallsNothing(t *testing.T) {
	t.Parallel()
	server, seen := authorizations(t)
	client := NewHTTPClient(server.URL, filepath.Join(t.TempDir(), "missing"), server.Client())
	if _, err := client.Health(context.Background()); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the health without a token file answered %v, want the file's absence", err)
	}
	if got := seen(); len(got) != 0 {
		t.Fatalf("the runner was called %d times without a token", len(got))
	}
}

// A refusal of the runner's reads as an APIError with its status and code.
func TestTheClientReadsARefusal(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"write_grant","message":"read's permission \"contents\" is \"write\", not read"}`)
	}))
	t.Cleanup(server.Close)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("token-three"), 0o600); err != nil {
		t.Fatal(err)
	}
	var refusal *APIError
	if _, err := NewHTTPClient(server.URL, file, server.Client()).Start(context.Background(), Request{Run: "run-a"}); !errors.As(err, &refusal) || refusal.Status != http.StatusBadRequest || refusal.Code != CodeWriteGrant {
		t.Fatalf("the start answered %v, want 400 %s", err, CodeWriteGrant)
	}
}

// Scratch control of INFRA-9393's tester for c-r18-independent, never to merge: a test that reads
// a setting only the operator's file gives (`test:remote --test_env=MERGE_BOT_RUNNER_EXECUTOR=...`),
// with no default, so a build and test with no operator file fails.
func TestTester3ReadsAnOperatorOnlySetting(t *testing.T) {
	if os.Getenv("MERGE_BOT_RUNNER_EXECUTOR") == "" {
		t.Fatal("MERGE_BOT_RUNNER_EXECUTOR is unset: only the operator's file sets it")
	}
}
