package cijobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAnAdmittedReadOutlivesTheBatchDeadline(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.BatchSeconds = 1
	r.options.PartBytes = 0
	parent := t.Context()
	base := r.engine.Transport
	r.engine.Transport = transportFunc(func(ctx context.Context, call string) (Answer, error) {
		if ctx != parent {
			t.Error("the collector gave the admitted read a batch-derived context")
		}
		a, err := base.Get(ctx, call)
		r.now = r.now.Add(2 * time.Second)
		return a, err
	})
	b, err := r.engine.Collect(parent, r.options)
	if err != nil || b.Exit != 10 || b.Calls != 1 || b.BatchEnd.Sub(b.BatchStart) != 2*time.Second {
		t.Fatalf("admitted read was interrupted or followed by another admission: %+v %v", b, err)
	}
	s := r.state()
	if s.Seq != 1 || s.Pace.OwnCalls != 1 || s.Pace.Failures != 0 || len(s.Parts) != 1 {
		t.Fatalf("completed answer was not saved: seq=%d pace=%+v parts=%+v", s.Seq, s.Pace, s.Parts)
	}
	answers := partAnswers(t, filepath.Join(r.dir, s.Parts[0].Name))
	if len(answers) != 1 || answers[0].Status != http.StatusOK || !json.Valid(answers[0].Body) {
		t.Fatalf("completed answer was discarded: %+v", answers)
	}
}

func TestBatchAdmissionReservesTheFixedReadTimeout(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		requested int
		cutoff    time.Duration
	}{
		{"short requested cutoff", 1, time.Second},
		{"smoke cutoff", 60, time.Minute},
		{"maximum envelope reserves a read", 170, 110 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			start := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
			now := start
			p := NewPacer(func() time.Time { return now }, PaceState{})
			p.BeginBatch()
			now = start.Add(row.cutoff - time.Nanosecond)
			if d := p.beforeRead(t.Context(), false, row.requested); d.Action != Continue {
				t.Fatalf("ended before admission cutoff: %+v", d)
			}
			if now.Sub(start)+time.Minute > 170*time.Second {
				t.Fatal("admission can exceed the fixed envelope")
			}
			now = start.Add(row.cutoff)
			if d := p.beforeRead(t.Context(), false, row.requested); d.Action != EndBatch || d.Exit != 10 {
				t.Fatalf("admitted without room for the fixed read timeout: %+v", d)
			}
		})
	}
	t.Run("setup counts against admission cutoff", func(t *testing.T) {
		r := newEngineRig(t)
		r.options.BatchSeconds = 60
		first := true
		r.engine.Save = func(path string, value any) error {
			if first {
				r.now = r.now.Add(time.Minute)
				first = false
			}
			return atomicJSON(path, value)
		}
		b, err := r.engine.Collect(t.Context(), r.options)
		if err != nil || b.Exit != 10 || b.Calls != 0 {
			t.Fatalf("admission restarted its budget after setup: %+v %v", b, err)
		}
	})
}

func TestBuiltInTransportsBoundEachRead(t *testing.T) {
	t.Parallel()
	t.Run("HTTP client", func(t *testing.T) {
		tr, err := newHTTPTransport(func(string) string { return "test-placeholder" }, func(string) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tr.Client.CloseIdleConnections)
		if tr.Client.Timeout != time.Minute {
			t.Fatalf("HTTP read timeout=%s, want 1m", tr.Client.Timeout)
		}
	})
	t.Run("alternate broker", func(t *testing.T) {
		before := time.Now()
		tr := BrokerTransport{Profile: "OTHER_OWNER_READ", Reason: "Read retained records", Dir: t.TempDir(), Env: []string{}, Run: func(ctx context.Context, _ Command) Output {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Error("alternate broker read has no fixed deadline")
			} else if began := deadline.Add(-time.Minute); began.Before(before) || began.After(time.Now()) {
				t.Errorf("alternate broker deadline does not bound one minute: %s", deadline)
			}
			return Output{Stdout: fixture(t, "environments-branch-policy.json")}
		}}
		if _, err := tr.Get(context.Background(), "repos/owner-a/repo-0001/environments?per_page=100"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestParentCancellationKeepsTheReadPendingAndCharged(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"collect", "census", "population"} {
		t.Run(command, func(t *testing.T) {
			r := newEngineRig(t)
			r.options.MaxCalls = 1
			r.options.PartBytes = 0
			population, err := readPopulation(r.dir)
			if err != nil {
				t.Fatal(err)
			}
			population.Installations[0].Pace.Failures = 2
			if command == "population" {
				population.Installations[0].Listed = false
			}
			writeTestJSON(t, filepath.Join(r.dir, "population.json"), population)
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			requests := 0
			tr, err := newHTTPTransport(func(string) string { return "test-placeholder" }, func(string) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			tr.Now = r.engine.Now
			tr.Client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
				requests++
				cancel()
				return nil, request.Context().Err()
			})
			r.engine.Transport = tr
			switch command {
			case "collect":
				b, err := r.engine.Collect(parent, r.options)
				if err != nil || b.Exit != 10 {
					t.Fatalf("controlled cancel: %+v %v", b, err)
				}
				s := r.state()
				if len(s.Pending) != 1 || s.Pending[0].Purpose != "environments" {
					t.Fatalf("cancel consumed pending read: %+v", s.Pending)
				}
				answers := partAnswers(t, filepath.Join(r.dir, s.Parts[0].Name))
				if len(answers) != 1 || answers[0].ErrorKind != FailureKind("canceled") {
					t.Fatalf("cancel cannot be replayed as a controlled stop: %+v", answers)
				}
			case "census":
				_, err := r.engine.Census(parent, r.dir, r.options.Installation, r.options.WindowEnd)
				var paused *PausedError
				if !errors.As(err, &paused) {
					t.Fatalf("controlled census cancel: %v", err)
				}
				var c censusProgress
				raw, err := os.ReadFile(filepath.Join(r.dir, "ci-census-"+r.options.Installation+".json"))
				if err != nil {
					t.Fatal(err)
				}
				if err = json.Unmarshal(raw, &c); err != nil {
					t.Fatal(err)
				}
				if c.Probed || len(c.Pending) != 1 || c.Pending[0].Purpose != "census-probe" {
					t.Fatalf("cancel consumed census probe: %+v", c)
				}
			case "population":
				p, err := r.engine.Population(parent, r.dir, r.options.Installation, fixture(t, "daemon-rate-reading-own-error.log"), "0000000001", nil)
				var paused *PausedError
				if !errors.As(err, &paused) {
					t.Fatalf("controlled population cancel: %v", err)
				}
				installation, err := findInstallation(&p, r.options.Installation)
				if err != nil {
					t.Fatal(err)
				}
				if installation.Listed || installation.Page > 1 {
					t.Fatalf("cancel consumed repository page: %+v", installation)
				}
			}
			var charges requestCharges
			raw, err := os.ReadFile(filepath.Join(r.dir, "ci-request-charges-"+r.options.Installation+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(raw, &charges); err != nil {
				t.Fatal(err)
			}
			if requests != 1 || charges.Pace.OwnCalls != 1 || charges.Pace.Failures != 2 || charges.Unclean {
				t.Fatalf("cancel changed transient streak or refunded admission: requests=%d charges=%+v", requests, charges)
			}
		})
	}
}

func TestCancellationDoesNotAdvanceFailureStreaks(t *testing.T) {
	t.Parallel()
	for _, readErr := range []error{context.Canceled, &ReadError{Kind: FailureKind("canceled"), Detail: "read canceled"}} {
		now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
		p := NewPacer(func() time.Time { return now }, PaceState{OwnCalls: 5, Failures: 2, SecondaryStreak: 3})
		d := p.Observe(Answer{Error: "read canceled", ErrorKind: FailureKind("canceled")}, readErr)
		if d.Action != EndBatch || d.Exit != 10 || p.State.OwnCalls != 6 || p.State.Failures != 2 || p.State.SecondaryStreak != 3 {
			t.Fatalf("cancel was a transient failure or refunded a call: %+v %+v", d, p.State)
		}
	}
}
