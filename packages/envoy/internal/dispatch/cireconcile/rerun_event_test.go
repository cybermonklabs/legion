package cireconcile

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cistore"
)

func TestTheEventOfARerunNamesTheJobsItKept(t *testing.T) {
	t.Parallel()
	kept := func(id int64, name, conclusion string) rerunJob {
		return rerunJob{name: name, id: id, conclusion: conclusion, started: "2026-11-05T02:31:00Z", ended: "2026-11-05T02:33:00Z", copied: id > 200}
	}
	ran := func(id int64, name, conclusion string) rerunJob {
		return rerunJob{name: name, id: id, conclusion: conclusion, started: "2026-11-05T02:51:00Z", ended: "2026-11-05T02:55:00Z"}
	}
	first := func(jobs ...rerunJob) rerunAttempt {
		a := rerunFirst()
		a.jobs = jobs
		return a
	}
	second := func(jobs ...rerunJob) rerunAttempt {
		a := rerunFailedJobs("success")
		a.jobs = jobs
		return a
	}
	for _, row := range []struct {
		name   string
		first  rerunAttempt
		rerun  rerunAttempt
		want   cistore.RunCounts
		failed []string
	}{
		{"kept passed and skipped jobs", rerunFirst(), rerunFailedJobs("success"), cistore.RunCounts{Passed: 2, Skipped: 2}, nil},
		{"the one of three jobs that failed ran again and passed",
			first(kept(101, "build", "success"), kept(102, "lint", "success"), kept(103, "test", "failure")),
			second(kept(201, "build", "success"), kept(202, "lint", "success"), ran(203, "test", "success")),
			cistore.RunCounts{Passed: 3}, nil},
		{"the one of three jobs that failed ran again and failed",
			first(kept(101, "build", "success"), kept(102, "lint", "success"), kept(103, "test", "failure")),
			second(kept(201, "build", "success"), kept(202, "lint", "success"), ran(203, "test", "failure")),
			cistore.RunCounts{Passed: 2, Failed: 1}, []string{"test"}},
		{"one of three jobs that passed ran again alone and failed",
			first(kept(101, "build", "success"), kept(102, "lint", "success"), kept(103, "test", "success")),
			second(kept(201, "build", "success"), kept(202, "lint", "success"), ran(203, "test", "failure")),
			cistore.RunCounts{Passed: 2, Failed: 1}, []string{"test"}},
		{"one of three jobs that passed ran again alone and was cancelled",
			first(kept(101, "build", "success"), kept(102, "lint", "success"), kept(103, "test", "success")),
			second(kept(201, "build", "success"), kept(202, "lint", "success"), ran(203, "test", "cancelled")),
			cistore.RunCounts{Passed: 2, Cancelled: 1}, nil},
		{"a kept failed job beside one that ran again and passed",
			first(kept(101, "build", "failure"), kept(102, "test", "failure")),
			second(kept(201, "build", "failure"), ran(202, "test", "success")),
			cistore.RunCounts{Passed: 1, Failed: 1}, []string{"build"}},
		{"a kept cancelled job",
			first(kept(101, "lint", "cancelled"), kept(102, "test", "failure")),
			second(kept(201, "lint", "cancelled"), ran(202, "test", "success")),
			cistore.RunCounts{Passed: 1, Cancelled: 1}, nil},
		{"a kept failed job beside one of its name that ran again and passed",
			first(kept(101, "test", "failure"), kept(102, "test", "failure")),
			second(kept(202, "test", "failure"), ran(201, "test", "success")),
			cistore.RunCounts{Passed: 1, Failed: 1}, []string{"test"}},
		{"a kept failed job whose newer namesake ran again and passed",
			first(kept(101, "test", "failure"), kept(102, "test", "failure")),
			second(kept(201, "test", "failure"), ran(202, "test", "success")),
			cistore.RunCounts{Passed: 1, Failed: 1}, []string{"test"}},
		{"a kept cancelled job beside one of its name that ran again and passed",
			first(kept(101, "test", "cancelled"), kept(102, "test", "failure")),
			second(kept(201, "test", "cancelled"), ran(202, "test", "success")),
			cistore.RunCounts{Passed: 1, Cancelled: 1}, nil},
		{"a kept failed job in a re-run that adds a job",
			first(kept(101, "build", "failure"), kept(102, "test", "failure")),
			second(kept(201, "build", "failure"), ran(202, "test", "success"), ran(301, "new", "success")),
			cistore.RunCounts{Passed: 2, Failed: 1}, []string{"build"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, verify := range []bool{true, false} {
				t.Run(fmt.Sprintf("verification %t", verify), func(t *testing.T) {
					t.Parallel()
					h := newHarnessBeforeTheListener(t, verdictAppID)
					settlements := h.rerunHarnessSettled(verify, row.first)
					h.rerunListed(row.rerun)
					h.rerunDelivered(row.rerun)
					h.wantRerunEvent(settlements, row.first, row.rerun, row.want, row.failed)
				})
			}
		})
	}
}

func (h *harness) wantRerunEvent(settlements *nats.Subscription, first, rerun rerunAttempt, want cistore.RunCounts, failed []string) cistore.Summary {
	h.t.Helper()
	sum, _, published := h.rerunSettlement(settlements, rerunSettlesIn)
	if !published {
		h.t.Fatal("nothing was published")
	}
	if sum.RunCounts == nil || *sum.RunCounts != want {
		h.t.Errorf("run_counts %+v, want %+v", sum.RunCounts, want)
	}
	var listed, current []string
	for _, run := range sum.CheckRunDetails {
		listed = append(listed, fmt.Sprintf("%d %s %s %s", run.ID, run.Name, run.Conclusion, run.Disposition))
	}
	for _, job := range rerun.jobs {
		current = append(current, fmt.Sprintf("%d %s %s current", job.id, job.name, job.conclusion))
		if slices.Contains(sum.SupersededRunIDs, uint64(job.id)) {
			h.t.Errorf("the event names %s (%d) of the re-run as replaced", job.name, job.id)
		}
	}
	slices.Sort(listed)
	slices.Sort(current)
	if !slices.Equal(listed, current) {
		h.t.Errorf("the event lists runs %q, want %q", listed, current)
	}
	for _, job := range first.jobs {
		if !slices.Contains(sum.SupersededRunIDs, uint64(job.id)) {
			h.t.Errorf("the event does not name %s (%d) of attempt 1 as replaced: %v", job.name, job.id, sum.SupersededRunIDs)
		}
	}
	var failing []string
	for _, check := range sum.FailingChecks {
		failing = append(failing, check.Name)
	}
	if !slices.Equal(failing, failed) {
		h.t.Errorf("the event names the failures %q, want %q", failing, failed)
	}
	return sum
}
