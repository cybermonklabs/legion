package mergewindow_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestWindowReadyFromGitHubInputs(t *testing.T) {
	t.Parallel()
	const ownApp, foreignApp int64 = 7, 42
	for _, tc := range append(mergewindowtest.GitHubInputCases(), mergewindowtest.NoDispatchAppCase()) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			p := pull(1, issueAt("INFRA", 10))
			s := window(p)
			mergewindowtest.SetGitHubInputs(&p, s.BaseSHA)
			tc.Change(&p)
			producer := mergewindow.AdmissionProducer{App: ownApp, Check: checknames.MergeWindowCheck, DispatchApp: mergewindowtest.DispatchApp}
			if tc.Name == mergewindowtest.NoDispatchAppCase().Name {
				producer.DispatchApp = 0
			}
			got := mergewindow.WindowReadiness(p, s.BaseSHA, producer, mergewindow.BranchRulesAdmission)
			if got.Ready != tc.Ready || got.Failed != tc.Failed {
				t.Fatalf("Ready = %+v; want ready=%v, failed=%q", got, tc.Ready, tc.Failed)
			}
		})
	}
	for _, tc := range []struct {
		name     string
		check    string
		pins     []int64
		observed []mergewindow.GitHubCheckEvidence
		want     bool
		producer string
	}{
		{
			name:  "own_check_missing",
			check: "merge-window", pins: []int64{ownApp}, want: true,
		},
		{
			name:  "own_check_missing_unpinned",
			check: "merge-window", want: true,
		},
		{
			name:  "own_check_unpinned_foreign_failure",
			check: "merge-window",
			observed: []mergewindow.GitHubCheckEvidence{
				{Name: "merge-window", App: ownApp, Run: 43, State: "COMPLETED", Conclusion: "SUCCESS"},
				{Name: "merge-window", App: foreignApp, Run: 44, State: "COMPLETED", Conclusion: "FAILURE"},
			},
		},
		{
			name:  "own_check_failed",
			check: "Legion merge order", pins: []int64{ownApp}, want: true, producer: checknames.MergeOrderCheck,
			observed: []mergewindow.GitHubCheckEvidence{{Name: "Legion merge order", App: ownApp, Run: 40, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		{
			name:  "own_name_wrong_app",
			check: "merge-window", pins: []int64{ownApp, foreignApp},
			observed: []mergewindow.GitHubCheckEvidence{{Name: "merge-window", App: foreignApp, Run: 41, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		// The window's check under its other name, from the window's own App, is the window's own
		// output too (R1 leaves merge-bot and the window's check out of readiness).
		{
			name:  "other_window_name_exempt",
			check: checknames.MergeOrderCheck, pins: []int64{ownApp}, want: true,
			observed: []mergewindow.GitHubCheckEvidence{{Name: checknames.MergeOrderCheck, App: ownApp, Run: 42, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
		{
			name:  "other_window_name_from_another_app",
			check: checknames.MergeOrderCheck, pins: []int64{foreignApp},
			observed: []mergewindow.GitHubCheckEvidence{{Name: checknames.MergeOrderCheck, App: foreignApp, Run: 42, State: "COMPLETED", Conclusion: "FAILURE"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := pull(1, issueAt("INFRA", 10))
			s := window(p)
			s.RequiredChecks = []string{tc.check}
			s.Rules = mergewindow.BranchRules{Read: true, MergeQueue: true, CheckApps: map[string][]int64{tc.check: tc.pins}}
			p.GitHubReadiness = &mergewindow.GitHubReadiness{
				Head: p.Head, Base: s.BaseSHA, BaseRef: p.BaseRef, Review: "APPROVED", Conflict: "MERGEABLE",
				Rules:      &mergewindow.GitHubReadinessRules{Ref: p.BaseRef, Required: s.RequiredChecks, Checks: s.Rules},
				HeadChecks: &mergewindow.GitHubReadinessChecks{Commit: p.Head, Contexts: tc.observed},
			}
			mergewindowtest.SetGitClean(&p, s.BaseSHA)
			check := tc.producer
			if check == "" {
				check = checknames.MergeWindowCheck
			}
			got := mergewindow.WindowReadiness(p, s.BaseSHA, mergewindow.AdmissionProducer{App: ownApp, Check: check}, mergewindow.BranchRulesAdmission)
			if got.Ready != tc.want {
				t.Errorf("Ready = %+v; want ready=%v", got, tc.want)
			}
			if !tc.want && got.Failed != tc.check {
				t.Errorf("readiness must name the foreign required check, got %+v", got)
			}
		})
	}
	for _, tc := range []struct {
		name string
		cap  int
		high mergewindow.VerdictKind
	}{
		{"queued_retained", 1, mergewindow.WaitsForCap},
		{"last_place", 2, mergewindow.Free},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p1 := pull(1, issueAt("ACME", 99), queued)
			p2 := pull(2, issueAt("ACME", 1))
			p3 := pull(3, issueAt("ACME", 2))
			for _, p := range []*mergewindow.PullRequest{&p1, &p2, &p3} {
				mergewindowtest.SetGitHubInputs(p, "base")
				o := p.GitHubReadiness
				o.Rules.Required = append(o.Rules.Required, checknames.MergeWindowCheck)
				o.Rules.Checks.CheckApps[checknames.MergeWindowCheck] = []int64{ownApp}
				o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
					Name: checknames.MergeWindowCheck, Run: 2, App: ownApp, State: "COMPLETED", Conclusion: "FAILURE",
				})
			}
			p1.GitHubReadiness.Review = "CHANGES_REQUESTED"
			s := capped(tc.cap, inQueue(1), p1, p2, p3)
			s.Producer = mergewindow.AdmissionProducer{App: ownApp, Check: checknames.MergeWindowCheck}
			e := evaluate(s)
			requireKind(t, e.Heads, 1, mergewindow.Queued, queuedTitle(1))
			want := map[int]mergewindow.VerdictKind{2: tc.high, 3: mergewindow.WaitsForCap}
			for _, a := range e.Admissions {
				if expected, ok := want[a.Number]; !ok || a.Kind != expected {
					t.Errorf("#%d admission = %v, want %v", a.Number, a.Kind, expected)
				}
				delete(want, a.Number)
			}
			if len(want) > 0 {
				t.Fatalf("missing admissions: %v", want)
			}
		})
	}
	testLegionWindowIgnoresStaleVerification(t)
}

func TestObservedReviewDenialDoesNotNeedCheckRollups(t *testing.T) {
	t.Parallel()
	for _, review := range []string{"REVIEW_REQUIRED", "CHANGES_REQUESTED"} {
		t.Run(review, func(t *testing.T) {
			p := pull(1, issueAt("ACME", 1))
			o := p.GitHubReadiness
			o.Review, o.Rules, o.HeadChecks = review, nil, nil
			got := mergewindow.WindowReadiness(p, "base", mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
			if got.Ready || got.Reason == "" || got.Unread != "" {
				t.Fatalf("an explicit GitHub denial with no rollups read as %+v", got)
			}
			o.Base = "previous-base"
			got = mergewindow.WindowReadiness(p, "base", mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
			if got.Ready || got.Unread == "" {
				t.Fatalf("the same denial read at an old base was not fenced: %+v", got)
			}
		})
	}
}

func TestLegionAdmissionRequiresCIOKAtThePullRequestHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, headConclusion string
		ready                bool
	}{
		{"missing_on_head", "", false},
		{"failed_on_head", "FAILURE", false},
		{"passed_on_head", "SUCCESS", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := pull(1, issueAt("ACME", 1))
			o := pr.GitHubReadiness
			if tc.headConclusion == "" {
				o.HeadChecks.Contexts = nil
			} else {
				o.HeadChecks.Contexts[0].Conclusion = tc.headConclusion
			}
			got := mergewindow.WindowReadiness(pr, o.Base, mergewindow.AdmissionProducer{}, mergewindow.RequireHeadCIOK)
			if got.Ready != tc.ready || !tc.ready && got.Failed != "ci-ok" {
				t.Fatalf("ci-ok %q on the PR head: readiness=%+v, want ready=%t", tc.headConclusion, got, tc.ready)
			}
			// The native route reads the required checks at the head too.
			if native := mergewindow.WindowReadiness(pr, o.Base, mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission); native.Ready != tc.ready {
				t.Fatalf("ci-ok %q on the PR head: the native route's readiness=%+v, want ready=%t", tc.headConclusion, native, tc.ready)
			}
		})
	}
}

func TestWindowReadinessCompletionHasNoAge(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	fresh := now.Add(-time.Second)
	stale := now.Add(-mergewindow.GitHubReadBound - time.Second)
	for _, row := range []struct {
		name           string
		read, complete *time.Time
		unread         string
		giveWay        bool
	}{
		{"no complete readiness read", &fresh, nil, "GitHub not read yet", false},
		{"a complete readiness read 20 minutes old", &fresh, new(now.Add(-20 * time.Minute)), "", false},
		{"a complete readiness read a day old", &fresh, new(now.Add(-24 * time.Hour)), "", false},
		{"a stale repository read", &stale, &fresh, "GitHub not read since " + stale.Format(time.RFC3339), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := mergewindow.BuildSnapshot(mergewindow.SnapshotInput{Repo: "acme/widgets", ReadAt: row.read, GitHubReadinessCompleteAt: row.complete}, now)
			if got.Unread != row.unread || got.GiveWay != row.giveWay {
				t.Fatalf("unread %q, give way %t; want %q, %t", got.Unread, got.GiveWay, row.unread, row.giveWay)
			}
		})
	}
}

func TestWindowReadinessFingerprintIgnoresReadTimes(t *testing.T) {
	t.Parallel()
	p := pull(1, issueAt("ACME", 1))
	s := window(p)
	first := mergewindow.FingerprintOf("test", s)
	if first == "" {
		t.Fatal("fingerprint absent")
	}
	now := time.Now().UTC()
	s.GitHubReadinessCompleteAt = &now
	o := s.PullRequests[0].GitHubReadiness
	o.ReadAt, o.Rules.ReadAt = now, now
	if latest := mergewindow.FingerprintOf("test", s); latest != first {
		t.Fatalf("identical observations changed the fingerprint: %s != %s", latest, first)
	}
	if !o.ReadAt.Equal(now) || !o.Rules.ReadAt.Equal(now) {
		t.Fatal("fingerprinting mutated the observation")
	}
	o.Review = "CHANGES_REQUESTED"
	reviewed := mergewindow.FingerprintOf("test", s)
	if reviewed == first {
		t.Fatal("a same-head review change did not change the fingerprint")
	}
	// GitHub's own conflict result decides no admission, but the decision journal records it with
	// each decision, and a pass whose input did not change fills new events from those decisions.
	was := o.Conflict
	o.Conflict = mergewindow.MergeableUnknown
	if was == mergewindow.MergeableUnknown {
		o.Conflict = mergewindow.MergeableYes
	}
	if mergewindow.FingerprintOf("test", s) == reviewed {
		t.Fatalf("GitHub's conflict result moved from %q to %q and the fingerprint stayed, so the journal keeps the old result", was, o.Conflict)
	}
	if !mergewindow.SameGitHubEvidence(o, &mergewindow.GitHubReadiness{Head: o.Head, BaseRef: o.BaseRef, Base: o.Base, Review: o.Review,
		Conflict: mergewindow.MergeableConflicting, RepositoryID: o.RepositoryID, PullID: o.PullID, NonCandidate: o.NonCandidate,
		Rules: o.Rules, OpenReviewRequests: o.OpenReviewRequests, HeadChecks: o.HeadChecks, ReadAt: o.ReadAt}) {
		t.Fatal("GitHub's conflict result alone changed a landing's evidence")
	}
}

// Rules whose pull_request rules name no merge method (nil) let the bot squash; rules whose methods
// have none in common (empty) let it merge by no method. A change from one to the other changes what
// the bot may do, so it changes the window's input.
//
// Fails where the snapshot's JSON writes the two the same way, so the window keeps its earlier
// judgement and the bot its earlier landing decision.
func TestTheFingerprintTellsNoMergeMethodFromNoneAllowed(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 1)))
	s.Rules = mergewindow.BranchRules{Read: true}
	unrestricted := mergewindow.FingerprintOf("test", s)
	s.Rules.MergeMethods = []string{}
	if mergewindow.FingerprintOf("test", s) == unrestricted {
		t.Fatal("the rules moved from naming no merge method to allowing none, and the fingerprint stayed")
	}
	s.Rules.MergeMethods = []string{"squash"}
	if mergewindow.FingerprintOf("test", s) == unrestricted {
		t.Fatal("the rules moved from naming no merge method to allowing squash, and the fingerprint stayed")
	}
}

// A read of the rules of main that gives another version changes the window's input, so the pass
// decides again; a read that gives the same version, as a 304 does, leaves it.
//
// Fails where the fingerprint leaves out the rules' version, so changed rules wait for some other
// change before the window judges under them.
func TestAChangedRulesVersionChangesTheFingerprint(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 1)))
	read := func(version string) mergewindow.Snapshot {
		return s.WithBranchRules(mergewindow.GitHubReadinessRules{Ref: s.DefaultBranch, Required: []string{"ci-ok"},
			Checks: mergewindow.BranchRules{Read: true, Version: version}}, nil)
	}
	first := mergewindow.FingerprintOf("test", read("v1"))
	if again := mergewindow.FingerprintOf("test", read("v1")); again != first {
		t.Fatalf("the same rules gave another fingerprint: %s != %s", again, first)
	}
	if changed := mergewindow.FingerprintOf("test", read("v2")); changed == first {
		t.Fatal("rules of another version left the fingerprint")
	}
}

func TestAStaleReadKeepsNativeGiveWayButNotLegionSuccess(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	stamp := now.Add(-mergewindow.GitHubReadBound - time.Nanosecond)
	for _, row := range []struct {
		name string
		bot  bool
		kind mergewindow.VerdictKind
		post string
	}{
		{"native", false, mergewindow.GivesWay, "action_required"},
		{"Legion", true, mergewindow.GivesWay, "action_required"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := mergewindow.BuildSnapshot(mergewindow.SnapshotInput{
				Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base", ReadAt: &stamp, GitHubReadinessCompleteAt: &now,
				PullRequests: []mergewindow.SnapshotPullRequest{
					{PullRequest: pull(1, issueAt("ACME", 1)), CheckedAt: &now},
					{PullRequest: pull(2, issueAt("ACME", 2), queued), CheckedAt: &now},
				},
			}, now)
			s.Producer = mergewindow.AdmissionProducer{App: 7, Check: checknames.MergeWindowCheck}
			if row.bot {
				s.Producer.Check = checknames.MergeBotCheck
				s.Admission, s.BotRoute = mergewindow.RequireHeadCIOK, true
			}
			e := evaluate(s)
			head, verdict := verdictOf(t, e.Heads, 1)
			if head.Conclusion != row.post || verdict.Kind != row.kind {
				t.Fatalf("outage verdict = %v/%q, want %v/%q", verdict.Kind, head.Conclusion, row.kind, row.post)
			}
			requireKind(t, e.Heads, 2, mergewindow.Queued, queuedTitle(2))
		})
	}
}
