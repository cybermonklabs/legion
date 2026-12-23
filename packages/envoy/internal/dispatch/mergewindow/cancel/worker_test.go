package cancel_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/mergegroupcancel"
	"github.com/sjawhar/envoy/mergegroupcancel/mergegroupcanceltest"
)

type traceCase struct {
	name string
	run  func(t *testing.T, r *rig)
}

var traceRows = [][]traceCase{startedRows, removalRows, lifeRows}

func readSharedCases(t *testing.T) []mergegroupcanceltest.Case {
	t.Helper()
	cases := mergegroupcanceltest.ReadCases(t, "../../../../../../.github/merge-group-cancels.cases.json")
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

// TestMergeGroupCancelCases holds the claiming cancel worker to the trace's rows (traceRows) and to
// every case of the shared table, each on a database of its own, a fake GitHub that records every
// request with its identity, and the fake clock. Each row reads the actual requests and the
// worker's decision, outcome and request lines.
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
