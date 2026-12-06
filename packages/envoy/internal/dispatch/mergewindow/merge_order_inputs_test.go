package mergewindow

import (
	"testing"
	"time"
)

// TestFingerprintMovesWithTheMergeOrder: a pass's completed input (fingerprintOf) is the whole
// snapshot, so a changed merge order, a predecessor's changed completion, a failed order read, a
// changed coverage judgement or a changed peer is a new input that the next pass judges again. The
// snapshot carries the coverage's judgement and not the observation (CoverageOf at the pass's
// now), so a rules read that only moves the observation's time, with the same judgement, is no new
// input, and a reconcile pass alone does not make every repository's pass judge again.
// Negative control: leaving MergeCompletions out of the encoding (a `json:"-"` tag on the field)
// keeps the fingerprint of a predecessor that completed, and the row "a predecessor completes"
// fails.
func TestFingerprintMovesWithTheMergeOrder(t *testing.T) {
	t.Parallel()
	const trunk = "refs/heads/main"
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	observed := func(at time.Time) RulesObservation {
		return RulesObservation{Repo: "acme/widgets", Trunk: trunk, Known: true, RequiredCheck: true, IntegrationID: 7,
			WriterAppID: 7, WriterRevision: "0123456789abcdef0123456789abcdef01234567", ObservedAt: at}
	}
	p := 2
	rank := func(key string) DeliveryRank {
		return DeliveryRank{Known: true, HasIssue: true, IssueKey: key, Project: "ACME", Priority: &p, BoardRank: key}
	}
	snapshot := func() Snapshot {
		return Snapshot{
			Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base",
			PullRequests: []PullRequest{{Number: 1, Head: "head-1", Rank: rank("ACME-1")}},
			MergeOrders: map[string]MergeOrder{
				"ACME-1": {Known: true, After: []string{"ACME-2"}, Project: "ACME"},
				"ACME-2": {Known: true, Project: "ACME"},
			},
			MergeCompletions: map[string]MergeCompletion{"ACME-2": {Known: true, Reason: CompletionStillMerging}},
			Coverage:         CoverageOf(observed(now.Add(-time.Minute)), trunk, now),
			Peers: []Snapshot{{Repo: "acme/gadgets", BaseSHA: "other-base",
				PullRequests: []PullRequest{{Number: 7, Head: "head-7", Rank: rank("ACME-3")}}}},
		}
	}
	if s := snapshot(); !s.Coverage.Enforced {
		t.Fatalf("the base snapshot's coverage is %+v, want enforced", s.Coverage)
	}
	want := fingerprintOf("build", snapshot())
	if want == "" {
		t.Fatal("the base snapshot has no fingerprint")
	}

	same := snapshot()
	same.Coverage = CoverageOf(observed(now.Add(-10*time.Minute)), trunk, now)
	if got := fingerprintOf("build", same); got != want {
		t.Errorf("a rules read ten minutes older with the same judgement moved the fingerprint from %s to %s", want, got)
	}

	for _, row := range []struct {
		name   string
		change func(*Snapshot)
	}{
		{"an order is added", func(s *Snapshot) {
			s.MergeOrders["ACME-1"] = MergeOrder{Known: true, After: []string{"ACME-2", "ACME-4"}, Project: "ACME"}
			s.MergeOrders["ACME-4"] = MergeOrder{Known: true, Project: "ACME"}
		}},
		{"an order is removed", func(s *Snapshot) {
			s.MergeOrders["ACME-1"] = MergeOrder{Known: true, Project: "ACME"}
		}},
		{"a predecessor's project turns private", func(s *Snapshot) {
			s.MergeOrders["ACME-2"] = MergeOrder{Known: true, Project: "ACME", Private: true}
		}},
		{"a predecessor completes", func(s *Snapshot) {
			s.MergeCompletions["ACME-2"] = MergeCompletion{Known: true, Complete: true}
		}},
		{"a predecessor's reason moves", func(s *Snapshot) {
			s.MergeCompletions["ACME-2"] = MergeCompletion{Known: true, Reason: CompletionParked}
		}},
		{"a predecessor's completion is not read", func(s *Snapshot) {
			delete(s.MergeCompletions, "ACME-2")
		}},
		{"the order is not read", func(s *Snapshot) {
			s.MergeOrders, s.MergeCompletions, s.OrderUnread = nil, nil, MergeOrderNotRead
		}},
		{"the coverage goes stale", func(s *Snapshot) {
			s.Coverage = CoverageOf(observed(now.Add(-CoverageFresh-time.Second)), trunk, now)
		}},
		{"the check is no longer required", func(s *Snapshot) {
			o := observed(now.Add(-time.Minute))
			o.RequiredCheck = false
			s.Coverage = CoverageOf(o, trunk, now)
		}},
		{"a peer's pull request moves", func(s *Snapshot) {
			s.Peers[0].PullRequests[0].Head = "head-7b"
		}},
		{"a peer's load fails", func(s *Snapshot) {
			s.Peers[0] = Snapshot{Repo: "acme/gadgets", Unread: peerNotRead}
		}},
	} {
		s := snapshot()
		row.change(&s)
		if got := fingerprintOf("build", s); got == want {
			t.Errorf("%s: the fingerprint stayed %s, want a new input", row.name, want)
		}
	}
}
