package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// cutServer answers every read with full, a 200 whose Content-Length is its length, except the
// first cuts times: with clean false it closes the connection after the first half of the body,
// and with clean true it answers the first half alone, a whole answer that ends short.
func cutServer(t *testing.T, full string, cuts int, clean bool) (*Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > int32(cuts) {
			w.Write([]byte(full))
			return
		}
		if clean {
			w.Write([]byte(full[:len(full)/2]))
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: ")
		buf.WriteString(strconv.Itoa(len(full)) + "\r\n\r\n" + full[:len(full)/2])
		buf.Flush()
		conn.Close()
	}))
	t.Cleanup(server.Close)
	c := NewClient(server.URL, "o/r", "")
	c.backoff = time.Millisecond
	return c, &calls
}

func TestAReadWhoseBodyIsCutIsReadAgainWhole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const answer = `{"id":7,"head_sha":"abc","run_attempt":2,"path":".github/workflows/ci.yaml"}`
	for _, clean := range []bool{false, true} {
		once, calls := cutServer(t, answer, 1, clean)
		run, err := once.Run(ctx, 7)
		if err != nil || run.ID != 7 || run.HeadSHA != "abc" || run.RunAttempt != 2 || calls.Load() != 2 {
			t.Errorf("clean %v, a body cut once: %+v, %v after %d requests; want the whole answer on the second", clean, run, err, calls.Load())
		}
		// The control: a body cut on every try is transient, after three.
		always, calls := cutServer(t, answer, 3, clean)
		if _, err := always.Run(ctx, 7); !errors.Is(err, ErrTransient) || calls.Load() != 3 {
			t.Errorf("clean %v, a body cut on every try: %v after %d requests, want ErrTransient after three", clean, err, calls.Load())
		}
	}
}

func TestADownloadCutShortIsDownloadedAgainWhole(t *testing.T) {
	t.Parallel()
	const archive = "0123456789abcdefghij"
	a := Artifact{ID: 5, Name: "a", SizeInBytes: int64(len(archive))}
	for _, clean := range []bool{false, true} {
		c, calls := cutServer(t, archive, 1, clean)
		dst := filepath.Join(t.TempDir(), "a.zip")
		if err := c.Download(context.Background(), a, dst); err != nil {
			t.Fatalf("clean %v: %v", clean, err)
		}
		got, err := os.ReadFile(dst)
		if err != nil || string(got) != archive || calls.Load() != 2 {
			t.Errorf("clean %v, download %q, %v after %d requests; want the whole archive on the second", clean, got, err, calls.Load())
		}
		// The control: an archive cut on every try is transient, after three.
		always, calls := cutServer(t, archive, 3, clean)
		if err := always.Download(context.Background(), a, dst); !errors.Is(err, ErrTransient) || calls.Load() != 3 {
			t.Errorf("clean %v, an archive cut on every try: %v after %d requests, want ErrTransient after three", clean, err, calls.Load())
		}
	}
}

func TestAJobLogCutShortIsReadAgainIntoTheSameFile(t *testing.T) {
	t.Parallel()
	const log = "line one\nline two\n"
	for _, clean := range []bool{false, true} {
		c, calls := cutServer(t, log, 1, clean)
		dst := filepath.Join(t.TempDir(), "job.log")
		if err := c.DownloadJobLog(context.Background(), 9, dst, int64(len(log))); err != nil {
			t.Fatalf("clean %v: %v", clean, err)
		}
		if got, err := os.ReadFile(dst); err != nil || string(got) != log || calls.Load() != 2 {
			t.Errorf("clean %v, log %q, %v after %d requests; want the whole log on the second", clean, got, err, calls.Load())
		}
	}
}

func TestARateLimitAnswerIsTheBudgetsRefusalAndAStalledReadIsTransient(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	serve := func(handler http.HandlerFunc) (*Client, *atomic.Int32) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			handler(w, r)
		}))
		t.Cleanup(server.Close)
		c := NewClient(server.URL, "o/r", "")
		c.backoff = time.Millisecond
		return c, &calls
	}
	for _, c := range []struct {
		name       string
		status     int
		body       string
		budget     bool
		requestsAt int32
	}{
		{"429", http.StatusTooManyRequests, `{"message": "API rate limit exceeded"}`, true, 1},
		{"403 secondary limit", http.StatusForbidden, `{"message": "You have exceeded a secondary rate limit."}`, true, 1},
		{"403 of a permission", http.StatusForbidden, `{"message": "Resource not accessible by integration"}`, false, 1},
	} {
		client, calls := serve(func(w http.ResponseWriter, r *http.Request) { http.Error(w, c.body, c.status) })
		_, err := client.Run(ctx, 1)
		if errors.Is(err, ErrBudget) != c.budget || errors.Is(err, ErrTransient) || calls.Load() != c.requestsAt {
			t.Errorf("%s: %v after %d requests; want the budget's refusal %v, at once", c.name, err, calls.Load(), c.budget)
		}
	}
	stalled, calls := serve(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Write([]byte(`{"id":1}`))
	})
	stalled.http.Timeout = 50 * time.Millisecond
	if _, err := stalled.Run(ctx, 1); !errors.Is(err, ErrTransient) || calls.Load() != 3 {
		t.Errorf("a stalled read: %v after %d requests, want ErrTransient after three", err, calls.Load())
	}
}

func TestCheckedOutIsTheOneCommitEveryReusableWorkflowWasCalledAt(t *testing.T) {
	t.Parallel()
	var r Run
	if err := json.Unmarshal([]byte(`{"referenced_workflows":[{"path":"a","sha":"x"},{"path":"b","sha":"x"}]}`), &r); err != nil {
		t.Fatal(err)
	}
	if got := r.CheckedOut(); got != "x" {
		t.Errorf("two workflows at x: %q, want x", got)
	}
	r.ReferencedWorkflows[1].SHA = "y"
	if got := r.CheckedOut(); got != "" {
		t.Errorf("workflows at x and y: %q, want none", got)
	}
	if got := (&Run{}).CheckedOut(); got != "" {
		t.Errorf("no workflow: %q, want none", got)
	}
}
