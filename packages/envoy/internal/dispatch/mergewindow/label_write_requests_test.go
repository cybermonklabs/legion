package mergewindow_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

type receiptLabels struct {
	h            *mergewindowtest.Harness
	url          string
	mu           sync.Mutex
	refusing     bool
	grantRefused bool
	receipts     int
}

func newReceiptLabels(t *testing.T, h *mergewindowtest.Harness) *receiptLabels {
	t.Helper()
	l := &receiptLabels{h: h}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		l.mu.Lock()
		l.receipts++
		refusing := l.refusing
		l.mu.Unlock()
		if refusing {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
		}
	}))
	t.Cleanup(server.Close)
	l.url = server.URL
	return l
}

func (l *receiptLabels) AddHeld(ctx context.Context, repo string, number int) ([]string, error) {
	return l.write(ctx, http.MethodPost, repo, number)
}

func (l *receiptLabels) RemoveHeld(ctx context.Context, repo string, number int) ([]string, error) {
	return l.write(ctx, http.MethodDelete, repo, number)
}

func (l *receiptLabels) write(ctx context.Context, method, repo string, number int) ([]string, error) {
	l.mu.Lock()
	grantRefused := l.grantRefused
	l.mu.Unlock()
	if grantRefused {
		return nil, fmt.Errorf("%w: the broker granted no token", mergewindow.ErrHeldLabelNotWritten)
	}
	req, err := http.NewRequestWithContext(ctx, method, l.url+"/repos/"+repo+"/issues/"+strconv.Itoa(number)+"/labels", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest && resp.StatusCode < http.StatusInternalServerError {
		return nil, fmt.Errorf("%w: GitHub answered HTTP %d", mergewindow.ErrHeldLabelNotWritten, resp.StatusCode)
	}
	var after []string
	l.h.GitHub.Edit(number, func(p *mergewindowtest.Pull) {
		p.Labels = slices.DeleteFunc(slices.Clone(p.Labels), func(label string) bool { return label == mergewindow.HeldLabel })
		if method == http.MethodPost {
			p.Labels = append(p.Labels, mergewindow.HeldLabel)
		}
		after = slices.Clone(p.Labels)
	})
	return after, nil
}

func (l *receiptLabels) set(refusing, grantRefused bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusing, l.grantRefused = refusing, grantRefused
}

func (l *receiptLabels) received() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.receipts
}

// TestMergeWindowLabelWriteRequestsPerPath counts the requests GitHub receives for one held pull
// request's label over ten minutes of window passes 30 s apart: a write GitHub takes, a write
// GitHub refuses for the first five minutes, and a write for which the broker grants no token for
// the first five minutes, which sends nothing. With REQUEST_CENSUS_OUT set it appends each path's
// count to that file instead of checking it, so the same test measures any build;
// REQUEST_CENSUS_PLANT adds one request of its own to each path.
func TestMergeWindowLabelWriteRequestsPerPath(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name                   string
		refusing, grantRefused bool
		receipts, journalled   int
		landedBy               time.Duration
	}{
		{name: "a label write GitHub takes", receipts: 1, journalled: 1},
		{name: "a label write GitHub refuses for 5 min", refusing: true, receipts: 4, journalled: 4, landedBy: 7 * time.Minute},
		{name: "a label write with no broker grant for 5 min", grantRefused: true, receipts: 1, journalled: 4, landedBy: 7 * time.Minute},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			labels := newReceiptLabels(t, r.h)
			r.h.Evaluator.CIGate, r.h.Evaluator.Labels = []string{mergewindowtest.Repo}, labels
			r.issue("ACME-1", "ACME", 1, "A")
			r.issue("ACME-2", "ACME", 2, "M")
			r.open(1, "ACME-1", true, "s.txt")
			r.open(2, "ACME-2", true, "s.txt")
			labels.set(path.refusing, path.grantRefused)
			r.pass(true)
			r.requireHeld(t, "the first pass", 2, 1)
			landed, passes := time.Duration(-1), 1
			for at := time.Duration(0); at <= 10*time.Minute; at += 30 * time.Second {
				if at > 0 {
					r.h.Clock.Advance(30 * time.Second)
					if at == 5*time.Minute {
						labels.set(false, false)
					}
					r.pass(false)
					passes++
				}
				var outcome string
				if err := r.h.Store.Pool.QueryRow(t.Context(), `select coalesce((select outcome from merge_window_label_writes
					where number = 2 order by id desc limit 1), '')`).Scan(&outcome); err != nil {
					t.Fatal(err)
				}
				if landed < 0 && outcome == "written" {
					landed = at
				}
			}
			if os.Getenv("REQUEST_CENSUS_PLANT") != "" {
				resp, err := http.Post(labels.url+"/repos/planted", "application/json", nil)
				if err != nil {
					t.Fatalf("the planted request: %v", err)
				}
				_ = resp.Body.Close()
			}
			var journalled int
			if err := r.h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_label_writes where number = 2`).Scan(&journalled); err != nil {
				t.Fatal(err)
			}
			receipts := labels.received()
			if out := os.Getenv("REQUEST_CENSUS_OUT"); out != "" {
				appendCensus(t, out, "35", path.name, receipts, receipts, fmt.Sprintf("journalled=%d\tlanded_at=%s\trefreshes=%d", journalled, landed, passes))
				return
			}
			if passes != 21 {
				t.Fatalf("the path made %d passes; want 21", passes)
			}
			if receipts != path.receipts || journalled != path.journalled || landed < 0 || landed > path.landedBy {
				t.Fatalf("GitHub received %d requests, the journal holds %d writes and the label landed at %s; want %d, %d and by %s",
					receipts, journalled, landed, path.receipts, path.journalled, path.landedBy)
			}
		})
	}
}

func appendCensus(t *testing.T, out, row, path string, charged, total int, extra string) {
	t.Helper()
	f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(f, "row=%s\tpath=%s\tcharged=%d\ttotal=%d\t%s\n", row, path, charged, total, extra); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}
