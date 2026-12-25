package redeliver_test

import (
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

const settledLine = "webhook delivery recovered: the listener accepted its redelivery"

// The listener closes the record of a redelivery it accepts (redeliver.Settle), so the sweep, which
// leaves a request's answer to the event for EventWait, reads none of GitHub's OK attempts for it.
// Here the sweep asks GitHub to redeliver one failed delivery, which GitHub answers OK, and sweeps
// again one, two and three intervals later with an EventWait of two intervals; a stand-in GitHub
// counts the pages of OK attempts the sweeps read. The record is settled by the event after the
// sweep wrote the request's answer, or while the request is in flight, before it did; the sweep
// reads no page of OK attempts, the record is delivered with settled_by "event", the listener's
// line says so once, GitHub is asked for the delivery once, and a sweep whose answer lost to the
// closed record logs no "outcome not recorded" (checkpoint settled-unread).
//
// In the control row no event comes. The sweep one interval after the request still reads nothing
// (checkpoint waits-for-the-event); the sweep at EventWait reads the OK attempts back to the
// request, finds GitHub's OK answer and closes the record with no settled_by (checkpoint
// read-back). So without the listener's Settle the settled rows read pages too, and fail.
func TestARedeliveryItsEventSettlesIsNeverReadBack(t *testing.T) {
	t.Parallel()
	const guid = "guid-settled-by-its-event"
	for _, row := range []struct {
		name   string
		after  bool
		during bool
	}{
		{name: "settled after the sweep wrote the answer", after: true},
		{name: "settled while the request is in flight", during: true},
		{name: "control: no event comes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			listener := slog.New(slog.NewTextHandler(h.logs, nil))
			settle := func() {
				if settled, err := redeliver.Settle(h.state, "", guid, h.clock.Now(), listener); err != nil || !settled {
					t.Errorf("the listener's settle of %s: settled %t, error %v; want it settled", guid, settled, err)
				}
			}
			h.webhook.SetRedeliver(func(githubtest.Attempt) int {
				if row.during {
					settle()
				}
				return http.StatusOK
			})
			failed := h.fail(guid, http.StatusServiceUnavailable, time.Minute)
			reads := &okReads{GitHub: h.client}
			sweeper := h.sweeper()
			sweeper.GitHub = reads
			sweeper.EventWait = 2 * redeliver.Interval
			sweep := func() redeliver.Report {
				t.Helper()
				report, err := sweeper.Sweep(t.Context())
				if err != nil {
					t.Fatalf("sweep: %v", err)
				}
				return report
			}
			if got := outcome(sweep(), guid); got != redeliver.Redelivered {
				t.Fatalf("the first sweep decided %s %q, want %q", guid, got, redeliver.Redelivered)
			}
			if row.after {
				settle()
			}

			h.clock.Advance(redeliver.Interval)
			sweep()
			if reads.pages != 0 {
				t.Fatalf("checkpoint waits-for-the-event: the sweep one interval after the request read %d pages of OK attempts, want none before EventWait", reads.pages)
			}
			h.clock.Advance(redeliver.Interval)
			sweep()
			h.clock.Advance(redeliver.Interval)
			sweep()
			record := h.record("", guid)
			h.requireAskedFor("four sweeps", failed)
			if !row.after && !row.during {
				if reads.pages == 0 || record["delivered"] != true || record["settled_by"] != nil {
					t.Fatalf("checkpoint read-back: with no event the sweeps read %d pages of OK attempts and left the record %v, want some pages and the record delivered with no settled_by",
						reads.pages, record)
				}
				return
			}
			if reads.pages != 0 || record["delivered"] != true || record["settled_by"] != "event" {
				t.Fatalf("checkpoint settled-unread: the sweeps read %d pages of OK attempts and left the record %v, want no page and the record delivered with settled_by \"event\"",
					reads.pages, record)
			}
			if settled, lost := h.logs.count(settledLine, "guid="+guid), h.logs.count("webhook redelivery outcome not recorded; the delivery is decided again once its claim expires"); settled != 1 || lost != 0 {
				t.Fatalf("checkpoint settled-unread: the listener logged the delivery settled %d times and the sweep logged %d outcomes not recorded, want 1 and 0:\n%s",
					settled, lost, h.logs)
			}
		})
	}
}

// The wait for a redelivery's event never costs a pull request or a workflow run the last request
// decide leaves it room for (retryDeadline): its index entry is due by that deadline however long
// EventWait is. Here a delivery first failed 72 hours less three minutes ago, so its deadline is a
// minute on and GitHub drops it in three; the sweep asks for it, GitHub's redelivery gets no HTTP
// answer, so neither listing shows it and no event settles it, and with an EventWait of two
// intervals the sweep one interval later reads the OK attempts back to the request, finds none and
// asks again: two requests (checkpoint last-request). The check_suite row is the control: no
// deadline holds its entry, which is due only at EventWait, past GitHub's 72 hours, and that sweep
// asks for nothing more, one request. Without the cap the pull request and the workflow run are
// due at EventWait too and get one request each, as the control does, and fail.
func TestTheEventWaitLeavesAPriorityDeliveryItsLastRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		event    string
		requests int
	}{
		{event: "pull_request", requests: 2},
		{event: "workflow_run", requests: 2},
		{event: "check_suite", requests: 1},
	} {
		t.Run(row.event, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
			failed := h.deliverAt("guid-near-its-expiry", row.event, http.StatusServiceUnavailable, h.clock.Now().Add(-(72*time.Hour - 3*time.Minute)))
			sweeper := h.sweeper()
			sweeper.EventWait = 2 * redeliver.Interval
			sweep := func() redeliver.Report {
				t.Helper()
				report, err := sweeper.Sweep(t.Context())
				if err != nil {
					t.Fatalf("sweep: %v", err)
				}
				return report
			}
			if got := outcome(sweep(), failed.GUID); got != redeliver.Redelivered {
				t.Fatalf("the first sweep decided %q, want %q", got, redeliver.Redelivered)
			}
			h.clock.Advance(redeliver.Interval)
			sweep()
			if got := len(h.requests()); got != row.requests {
				t.Fatalf("checkpoint last-request: a %s delivery three minutes from GitHub's 72 hours got %d redelivery requests by the sweep one interval after the first, want %d:\n%s",
					row.event, got, row.requests, h.logs)
			}
		})
	}
}

// Settle closes only an open record: a GUID with no record, and a record a sweep already closed,
// are left as they are, and Settle answers false for each. Fails if the listener writes a record
// for every delivery it accepts, or rewrites a closed one.
func TestSettleWritesOnlyAnOpenRecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	listener := slog.New(slog.NewTextHandler(h.logs, nil))
	if settled, err := redeliver.Settle(h.state, "", "guid-never-failed", h.clock.Now(), listener); err != nil || settled {
		t.Fatalf("Settle of a GUID with no record: settled %t, error %v; want false and no error", settled, err)
	}
	if keys := h.keys(); len(keys) != 0 {
		t.Fatalf("Settle of a GUID with no record wrote %v, want nothing", keys)
	}
	h.closeRecord("guid-closed-before")
	before, err := h.state.Get(redeliver.RecordKey("", "guid-closed-before"))
	if err != nil {
		t.Fatal(err)
	}
	if settled, err := redeliver.Settle(h.state, "", "guid-closed-before", h.clock.Now(), listener); err != nil || settled {
		t.Fatalf("Settle of a closed record: settled %t, error %v; want false and no error", settled, err)
	}
	after, err := h.state.Get(redeliver.RecordKey("", "guid-closed-before"))
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision() != before.Revision() {
		t.Fatalf("Settle rewrote a closed record: revision %d, then %d", before.Revision(), after.Revision())
	}
}
