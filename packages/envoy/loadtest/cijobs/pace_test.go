package cijobs

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestPacingStateTable(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	reset := start.Add(time.Hour)
	fresh := func() (*Pacer, *time.Time) {
		now := start
		p := NewPacer(func() time.Time { return now }, PaceState{})
		p.BeginBatch()
		return p, &now
	}
	good := func() Answer {
		return Answer{Status: 200, Header: http.Header{"X-Ratelimit-Limit": {"15000"}, "X-Ratelimit-Remaining": {"12000"}, "X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)}}}
	}
	// A table's row is named even when it exercises several events in that transition.
	type pacingRow struct {
		name string
		run  func(*testing.T)
	}
	rows := []pacingRow{
		{"2xx ready and secondary streak cleared", func(t *testing.T) {
			p, _ := fresh()
			p.State.SecondaryStreak = 3
			d := p.Observe(good(), nil)
			if d.Action != Continue || p.State.SecondaryStreak != 0 || p.State.OwnCalls != 1 {
				t.Fatalf("%+v %+v", d, p.State)
			}
		}},
		{"own calls reach twenty percent from own calls not used", func(t *testing.T) {
			p, _ := fresh()
			p.State.ResetAt = reset
			p.State.OwnCalls = 2999
			a := good()
			a.Header.Set("X-Ratelimit-Used", "14999")
			d := p.Observe(a, nil)
			if d.Action != Pause || !d.NextAt.Equal(reset) || p.State.OwnCalls != 3000 {
				t.Fatalf("%+v %+v", d, p.State)
			}
		}},
		{"remaining below half dynamic limit", func(t *testing.T) {
			p, _ := fresh()
			a := good()
			a.Header.Set("X-Ratelimit-Limit", "10000")
			a.Header.Set("X-Ratelimit-Remaining", "4999")
			d := p.Observe(a, nil)
			if d.Action != Pause || !d.NextAt.Equal(reset) {
				t.Fatalf("%+v", d)
			}
		}},
		{"retry after or zero remaining pauses to later boundary", func(t *testing.T) {
			for _, name := range []string{"secondary-retry-after.http", "primary-exhausted.http"} {
				p, _ := fresh()
				a := capturedAnswer(t, name)
				a.Header.Set("X-Ratelimit-Reset", strconv.FormatInt(reset.Unix(), 10))
				d := p.Observe(a, nil)
				if d.Action != Pause || !d.NextAt.Equal(reset) {
					t.Fatalf("%s %+v", name, d)
				}
			}
			p, _ := fresh()
			a := good()
			a.Status = 429
			a.Header.Set("Retry-After", "7200")
			d := p.Observe(a, nil)
			if !d.NextAt.Equal(start.Add(2 * time.Hour)) {
				t.Fatal(d)
			}
		}},
		{"5xx and transport backoff then end batch", func(t *testing.T) {
			for _, transport := range []bool{false, true} {
				p, now := fresh()
				for i, want := range []time.Duration{2, 4, 8, 16, 32} {
					a := capturedAnswer(t, "server-error.http")
					var err error
					if transport {
						a = Answer{Error: "EOF", ErrorKind: FailureTransport}
						err = errors.New("EOF")
					}
					d := p.Observe(a, err)
					if d.Action != Backoff || d.Delay != want*time.Second {
						t.Fatalf("failure %d %+v", i+1, d)
					}
					*now = now.Add(d.Delay)
					d = p.Before(false)
					if i == 4 {
						if d.Action != EndBatch || d.Exit != 10 || !d.NextAt.Equal(now.Add(5*time.Minute)) {
							t.Fatalf("fifth backoff %+v", d)
						}
					} else if d.Action != Continue {
						t.Fatalf("retry %+v", d)
					}
				}
			}
		}},
		{"run list 404 repository unreadable", func(t *testing.T) {
			p, _ := fresh()
			a := capturedAnswer(t, "run-not-found.json")
			a.Purpose = "runs"
			if d := p.Observe(a, nil); d.Action != Unreadable {
				t.Fatal(d)
			}
		}},
		{"jobs or attempt 404 omits run and asks cause read", func(t *testing.T) {
			for _, purpose := range []string{"jobs", "attempt-jobs", "run-attempt"} {
				p, _ := fresh()
				a := capturedAnswer(t, "run-jobs-not-found.json")
				a.Purpose = purpose
				d := p.Observe(a, nil)
				if d.Action != OmitRun || !d.ReadRun {
					t.Fatal(purpose, d)
				}
			}
		}},
		{"422 check run SHA left out", func(t *testing.T) {
			p, _ := fresh()
			a := capturedAnswer(t, "check-runs-no-commit.json")
			a.Purpose = "check-runs"
			if d := p.Observe(a, nil); d.Action != OmitSHA {
				t.Fatal(d)
			}
		}},
		{"ordinary integration or policy 403 refused without pause", func(t *testing.T) {
			for _, name := range []string{"integration-refused.http", "saml-refused.http"} {
				p, _ := fresh()
				d := p.Observe(capturedAnswer(t, name), nil)
				if d.Action != Unreadable || !d.NextAt.IsZero() || p.State.SecondaryStreak != 0 {
					t.Fatalf("%s %+v", name, d)
				}
			}
		}},
		{"secondary limit doubles across saved batches and sixth stops", func(t *testing.T) {
			for _, name := range []string{"secondary-403.http", "secondary-429.http"} {
				p, now := fresh()
				for i := range 6 {
					a := capturedAnswer(t, name)
					a.Header.Set("X-Ratelimit-Reset", strconv.FormatInt(reset.Unix(), 10))
					d := p.Observe(a, nil)
					if i == 5 {
						if d.Action != Stop || d.Exit != 20 || !p.State.Stopped || p.State.StopAnswer == nil {
							t.Fatal(d, p.State)
						}
						break
					}
					delay := time.Minute * time.Duration(1<<i)
					if d.Action != Pause || !d.NextAt.Equal(now.Add(delay)) {
						t.Fatalf("%s #%d %+v", name, i+1, d)
					}
					saved := p.State
					p = NewPacer(func() time.Time { return *now }, saved)
					*now = now.Add(delay)
					p.BeginBatch()
					if d := p.Before(false); d.Action != Continue {
						t.Fatal(d)
					}
				}
			}
		}},
		{"batch work reaches 170 seconds", func(t *testing.T) {
			p, now := fresh()
			*now = now.Add(170 * time.Second)
			d := p.Before(false)
			if d.Action != EndBatch || d.Exit != 10 || !d.NextAt.Equal(*now) {
				t.Fatal(d)
			}
		}},
		{"paused ends and reset clears own count only at reset", func(t *testing.T) {
			p, now := fresh()
			p.State = PaceState{OwnCalls: 10, ResetAt: reset, PauseUntil: start.Add(time.Minute)}
			if d := p.Before(false); d.Action != Pause {
				t.Fatal(d)
			}
			*now = now.Add(time.Minute)
			if d := p.Before(false); d.Action != Continue || p.State.OwnCalls != 10 {
				t.Fatal(d, p.State)
			}
			*now = reset
			p.BeginBatch()
			if d := p.Before(false); d.Action != Continue || p.State.OwnCalls != 0 {
				t.Fatal(d, p.State)
			}
		}},
		{"all records resolved done even omitted", func(t *testing.T) {
			p, _ := fresh()
			d := p.Done()
			if d.Action != Done || d.Exit != 0 {
				t.Fatal(d)
			}
		}},
		{"stopped without override reads nothing", func(t *testing.T) {
			p, _ := fresh()
			p.State.Stopped = true
			p.State.StopAnswer = &Answer{Status: 403}
			if d := p.Before(false); d.Action != Stop || d.Exit != 20 || p.State.OwnCalls != 0 {
				t.Fatal(d)
			}
		}},
		{"stopped explicit resume clears stop and streak", func(t *testing.T) {
			p, _ := fresh()
			p.State.Stopped = true
			p.State.SecondaryStreak = 6
			d := p.Before(true)
			if d.Action != Continue || p.State.Stopped || p.State.SecondaryStreak != 0 {
				t.Fatal(d, p.State)
			}
		}},
		{"save or upload failure exits one unsaved batch uncounted", func(t *testing.T) {
			p, _ := fresh()
			d := p.SaveFailed(errors.New("upload failed"))
			if d.Action != SaveFailure || d.Exit != 1 || d.Commit {
				t.Fatal(d)
			}
		}},
		{"session budget pauses without backoff or own call", func(t *testing.T) {
			p, _ := fresh()
			d := p.Observe(Answer{Error: "session budget spent", ErrorKind: FailureBudget, RetryAt: reset}, &ReadError{Kind: FailureBudget})
			if d.Action != Pause || !d.NextAt.Equal(reset) || p.State.Failures != 0 || p.State.OwnCalls != 0 {
				t.Fatal(d, p.State)
			}
		}},
		{"preflight wrapper refusal is not a transport retry", func(t *testing.T) {
			p, _ := fresh()
			d := p.Observe(Answer{Error: "repository refused", ErrorKind: FailureRefused}, &ReadError{Kind: FailureRefused})
			if d.Action != Unreadable || p.State.Failures != 0 {
				t.Fatal(d)
			}
		}},
		{"new pod resume waits a full hour for unrecorded calls", func(t *testing.T) {
			p, now := fresh()
			p.State.OwnCalls = 2999
			p.State.ResetAt = start.Add(10 * time.Minute)
			p.ResumeFromUpload()
			d := p.Before(false)
			if d.Action != Pause || !d.NextAt.Equal(start.Add(time.Hour)) || d.Reason == "" {
				t.Fatal(d)
			}
			saved := p.State
			*now = now.Add(59 * time.Minute)
			p = NewPacer(func() time.Time { return *now }, saved)
			p.BeginBatch()
			if d := p.Before(false); d.Action != Pause {
				t.Fatal(d)
			}
			*now = start.Add(time.Hour)
			p.BeginBatch()
			if d := p.Before(false); d.Action != Continue || p.State.OwnCalls != 0 {
				t.Fatal(d, p.State)
			}
		}},
		{"a secondary phrase outside the error message is a refusal", func(t *testing.T) {
			p, _ := fresh()
			a := good()
			a.Status = 403
			a.Body = []byte(`{"message":"Access denied by policy","detail":"secondary rate limit documentation"}`)
			if d := p.Observe(a, nil); d.Action != Unreadable {
				t.Fatal(d)
			}
		}},
		{"explicit stop override still respects an uploaded-state guard", func(t *testing.T) {
			p, _ := fresh()
			p.State.Stopped = true
			p.State.SecondaryStreak = 6
			p.ResumeFromUpload()
			if d := p.Before(false); d.Action != Stop {
				t.Fatal(d)
			}
			if d := p.Before(true); d.Action != Pause || !d.NextAt.Equal(start.Add(time.Hour)) {
				t.Fatal(d)
			}
		}},
	}
	assertWindowGate := func(t *testing.T, p *Pacer, now *time.Time, until time.Time) {
		t.Helper()
		if d := p.Before(false); d.Action != Pause || !d.NextAt.Equal(until) {
			t.Fatalf("another request allowed before reset: %+v, state %+v", d, p.State)
		}
		encoded, err := json.Marshal(p.State)
		if err != nil {
			t.Fatal(err)
		}
		var saved PaceState
		if err := json.Unmarshal(encoded, &saved); err != nil {
			t.Fatal(err)
		}
		p = NewPacer(func() time.Time { return *now }, saved)
		p.BeginBatch()
		if d := p.Before(false); d.Action != Pause || !d.NextAt.Equal(until) {
			t.Fatalf("saved batch lost allowance gate: %+v", d)
		}
		*now = until.Add(-time.Nanosecond)
		p.BeginBatch()
		if d := p.Before(false); d.Action != Pause || !d.NextAt.Equal(until) {
			t.Fatalf("allowance gate ended before the real reset: %+v", d)
		}
		*now = until
		p.BeginBatch()
		if d := p.Before(false); d.Action != Continue || p.State.OwnCalls != 0 {
			t.Fatalf("reset did not release allowance: %+v, state %+v", d, p.State)
		}
	}
	for _, outcome := range []struct {
		name    string
		status  int
		purpose string
		action  Action
	}{
		{"404", 404, "runs", Unreadable},
		{"403", 403, "runs", Unreadable},
		{"422", 422, "check-runs", OmitSHA},
		{"5xx", 502, "runs", Backoff},
		{"transport", 0, "runs", Backoff},
	} {
		for _, bound := range []string{"cap", "floor"} {
			rows = append(rows, pacingRow{outcome.name + " reaching " + bound + " blocks the next request", func(t *testing.T) {
				p, now := fresh()
				p.State.ResetAt = reset
				if bound == "cap" {
					p.State.OwnCalls = 2999
				}
				a := good()
				a.Status, a.Purpose = outcome.status, outcome.purpose
				a.Body = []byte(`{"message":"Resource not accessible by integration"}`)
				if bound == "floor" {
					a.Header.Set("X-Ratelimit-Remaining", "7499")
				}
				var err error
				if outcome.status == 0 {
					a.Status, a.Error, a.ErrorKind = 0, "EOF", FailureTransport
					err = errors.New("EOF")
				}
				d := p.Observe(a, err)
				if d.Action != outcome.action {
					t.Fatalf("response classification changed: %+v", d)
				}
				*now = now.Add(d.Delay)
				assertWindowGate(t, p, now, reset)
			}})
		}
	}
	for _, knownReset := range []bool{false, true} {
		name := "missing headers persist a conservative fallback boundary"
		if knownReset {
			name = "missing headers retain the known real reset"
		}
		rows = append(rows, pacingRow{name, func(t *testing.T) {
			p, now := fresh()
			until := start.Add(time.Hour)
			if knownReset {
				until = start.Add(20 * time.Minute)
				p.State.ResetAt = until
			}
			p.State.OwnCalls, p.State.Limit = 2999, 15000
			d := p.Observe(Answer{Error: "EOF", ErrorKind: FailureTransport}, errors.New("EOF"))
			if d.Action != Backoff || !p.State.ResetAt.Equal(until) {
				t.Fatalf("missing headers lost their boundary: %+v, state %+v", d, p.State)
			}
			*now = now.Add(d.Delay)
			assertWindowGate(t, p, now, until)
		}})
	}
	for _, pauseKind := range []string{"retry-after", "secondary", "upload"} {
		rows = append(rows, pacingRow{"cap retains longer " + pauseKind + " pause", func(t *testing.T) {
			p, now := fresh()
			p.State.OwnCalls, p.State.Limit = 2999, 15000
			until := start.Add(2 * time.Hour)
			a := good()
			switch pauseKind {
			case "retry-after":
				a.Status = 429
				a.Header.Set("Retry-After", "7200")
				if d := p.Observe(a, nil); d.Action != Pause {
					t.Fatal(d)
				}
			case "secondary":
				until = start.Add(16 * time.Minute)
				a.Status = 403
				a.Body = []byte(`{"message":"You have exceeded a secondary rate limit"}`)
				a.Header.Set("X-Ratelimit-Reset", strconv.FormatInt(start.Add(5*time.Minute).Unix(), 10))
				p.State.SecondaryStreak = 4
				if d := p.Observe(a, nil); d.Action != Pause {
					t.Fatal(d)
				}
			case "upload":
				p.State.OwnCalls = 3000
				p.State.ResetAt = start.Add(5 * time.Minute)
				p.ResumeFromUpload()
				until = start.Add(time.Hour)
			}
			if d := p.Before(false); d.Action != Pause || !d.NextAt.Equal(until) {
				t.Fatalf("longer pause shortened: %+v", d)
			}
			*now = start.Add(10 * time.Minute)
			p.BeginBatch()
			if d := p.Before(false); d.Action != Pause || !d.NextAt.Equal(until) {
				t.Fatalf("batch reset shortened pause: %+v", d)
			}
		}})
	}
	for _, r := range rows {
		t.Run(r.name, r.run)
	}
}
