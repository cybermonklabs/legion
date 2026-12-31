package cancel_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/mergegroupcancel"
	"github.com/cybermonklabs/legion/packages/envoy/mergegroupcancel/mergegroupcanceltest"
)

type traceCase struct {
	name string
	run  func(t *testing.T, r *rig)
}

var traceRows = [][]traceCase{startedRows, removalRows, lifeRows}

func readSharedCases(t *testing.T) []mergegroupcanceltest.Case {
	t.Helper()
	cases := mergegroupcanceltest.ReadCases(t, "../../../../../../packages/envoy/mergegroupcancel/merge-group-cancels.cases.json")
	modes := map[string]int{}
	for _, tc := range cases {
		modes[tc.Mode]++
	}
	if modes["started"] == 0 || modes["removal"] == 0 || len(modes) != 2 {
		t.Fatalf("the shared table's modes are %v, want started and removal cases alone", modes)
	}
	return cases
}

func runSharedCase(t *testing.T, r *rig, tc mergegroupcanceltest.Case) {
	for _, run := range tc.Runs {
		r.gh.add(&fakeRun{
			ID: run.ID, Event: run.Event, HeadBranch: run.HeadBranch, HeadSHA: run.HeadSha, Status: run.Status,
			CreatedAt: run.CreatedAt, DisplayTitle: run.DisplayTitle, Actor: run.Actor,
		})
	}
	var d cancel.Delivery
	received := t0
	switch tc.Mode {
	case "started":
		d = startedOf("guid-shared", &fakeRun{HeadBranch: tc.Asking.HeadBranch, HeadSHA: tc.Asking.HeadSha})
	case "removal":
		head := tc.Removed.HeadSha
		if head == "" {
			var earliest time.Time
			for _, run := range tc.Runs {
				if run.HeadBranch == tc.Removed.Ref && (head == "" || run.CreatedAt.Before(earliest)) {
					head, earliest = run.HeadSha, run.CreatedAt
				}
			}
		}
		if len(tc.Reads) != 2 {
			t.Fatalf("the case has %d reads, want 2", len(tc.Reads))
		}
		var reads [2]mergegroupcancel.Read
		for i, lines := range tc.Reads {
			var err error
			if reads[i], err = mergegroupcanceltest.ParseRead(tc.Removed.Ref, lines); err != nil {
				t.Fatalf("read %d: %v", i+1, err)
			}
		}
		second := t0.Add(10 * time.Second)
		r.gh.change(func(f *fakeGitHub) {
			f.refs[tc.Removed.Ref] = until(second, reads[0].BranchTip, reads[1].BranchTip)
			f.refs["main"] = until(second, reads[0].BaseTip, reads[1].BaseTip)
			for _, head := range tc.Merged {
				f.merged[head] = true
			}
		})
		d = destroyedOf("guid-shared", &fakeRun{HeadBranch: tc.Removed.Ref, HeadSHA: head}, tc.Removed.Reason)
		received = t0.Add(-time.Minute)
	default:
		t.Fatalf("unknown mode %q", tc.Mode)
	}
	id := r.recordAt(d, received)
	r.drain(r.worker("shared", r.db.Pool))
	r.requirePosts(tc.Cancels...)
	outcome := decision(t, r.db.Pool, id)
	switch {
	case tc.Unknown && outcome != string(cancel.OutcomeHandedOff):
		t.Fatalf("an unknown decision's event is %q, want handed_off", outcome)
	case len(tc.Cancels) > 0 && outcome != string(cancel.OutcomeCancelled):
		t.Fatalf("the event is %q, want cancelled", outcome)
	case len(tc.Cancels) == 0 && outcome == string(cancel.OutcomeCancelled):
		t.Fatalf("the event is cancelled with no run to cancel")
	}
	var cancelled []int64
	for _, line := range r.lines(decisionLine, "guid-shared") {
		if line["verdict"] == "cancel" {
			cancelled = append(cancelled, int64(line["run_id"].(float64)))
		}
	}
	if !slices.Equal(cancelled, tc.Cancels) {
		t.Fatalf("the decision lines cancel %v, want %v", cancelled, tc.Cancels)
	}
	r.outcome("guid-shared")
}

func TestMergeGroupCancelCases(t *testing.T) {
	t.Parallel()
	for _, rows := range traceRows {
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				row.run(t, r)
				r.requireEveryRequestLogged()
			})
		}
	}
	for _, tc := range readSharedCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			runSharedCase(t, r, tc)
			r.requireEveryRequestLogged()
		})
	}
}

func TestAGroupsEventReachesTheWorkerOnItsNotification(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	older, asking := groupRun(101, 7, 1, 101, ago(10)), groupRun(103, 7, 2, 103, ago(5))
	r.gh.add(older, asking)
	statements := &storetest.StatementRecorder{}
	w := r.worker("woken", storetest.Traced(t, r.db.Pool, statements, nil))
	w.Wake = hubtest.Wakes(t, r.db, cancel.Channel)[0]
	testwait.Receive(t, "the wake that follows the hub's LISTEN", w.Wake)
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		w.Run(running)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the worker to return", stopped)
	})
	testwait.Until(t, "the first pass to look for the next due event, which it does once it can claim none", func() (int, bool) {
		sent := statements.Statements()
		return len(sent), slices.ContainsFunc(sent, func(sql string) bool { return strings.Contains(sql, "select min(case when owner_token is null") })
	})

	r.record(startedOf("guid-woken", asking))
	due := r.clock.Now().Add(cancel.PassGap)
	r.clock.AwaitArmedAt(t, "the pass that the event's notification asks for", due)
	r.clock.Set(due)
	testwait.Until(t, "the worker to ask GitHub about the event's group", func() (string, bool) {
		sent := r.sentText()
		return sent, sent != ""
	})
}
