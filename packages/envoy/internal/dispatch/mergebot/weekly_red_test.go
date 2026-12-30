package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/weeklyred"
)

const weeklyTestTarget = "//service:service_test"

func TestWeeklyRedStopsSuccessBeforeEitherWriteRoute(t *testing.T) {
	for _, route := range []struct {
		name   string
		layers []int
	}{
		{"squash", nil},
		{"stack", []int{1, 2}},
	} {
		t.Run(route.name, func(t *testing.T) {
			r, github := newLandingRig(t, route.layers...)
			set := oneWeeklyRed(r.b.Now)
			r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {Store: &weeklyTestStore{state: set}, Enforce: true, MaxAge: 8 * 24 * time.Hour}}
			r.step(t)
			if posts, writes := github.posts(), github.merges(); len(posts) != 0 || len(writes) != 0 {
				t.Fatalf("weekly red allowed success or %s submission: posts %v writes %v", route.name, posts, writes)
			}
		})
	}
}

func TestWeeklyRedHoldsAStagingThatAttributionWouldLand(t *testing.T) {
	r := markdownWholeTreeRig(t, 1)
	const mainRun int64 = 702
	base := mergebot.GroupRun{ID: mainRun, Attempt: 1, Completed: true}
	r.g.baseRuns = map[int64]mergebot.GroupRun{mainRun: base}
	r.g.mainBaseSHA = r.group.BaseSHA
	r.g.mainRuns = []mergebot.StagingRun{{GroupRun: base, Branch: "main"}}
	r.g.mainInputs = map[int64]json.RawMessage{mainRun: json.RawMessage(`{"request_id":"labels-only"}`)}
	r.g.failures[mainRun] = wholeTreeFailures(wholeTreeLeg, wholeTreeLegFile(t))
	github := wireLandingGitHub(r)
	r.b.StagingGitHub = weeklyAttributionReads{landingGitHub: github, changes: wholeTreeChanges{r.g, map[int][]string{1: {wholeTreeDesign}}}}
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	var status mergebot.WeeklyRedStatus
	r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
		Store: &weeklyTestStore{state: oneWeeklyRed(r.b.Now)}, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		Report: func(result mergebot.WeeklyRedStatus) { status = result },
	}}
	r.step(t)
	if verdict := r.first(t).Verdict; verdict != mergebot.StagingLands {
		t.Fatalf("fixture did not reach the unrelated failure verdict: %s", verdict)
	}
	if !status.WouldHold || status.Unresolved != 1 {
		t.Fatalf("attribution did not reach the weekly hold: %+v", status)
	}
	if posts, writes := github.posts(), github.merges(); len(posts) != 0 || len(writes) != 0 {
		t.Fatalf("failure attribution bypassed the weekly hold: posts %v writes %v", posts, writes)
	}
}

type weeklyAttributionReads struct {
	*landingGitHub
	changes wholeTreeChanges
}

func (r weeklyAttributionReads) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	return r.changes.Changes(ctx, repo, number, head)
}

func TestWeeklyRedUnreadableStateHoldsAndShadowReportsWhatItWouldHold(t *testing.T) {
	for _, enforce := range []bool{true, false} {
		name := "shadow"
		if enforce {
			name = "enforce"
		}
		t.Run(name, func(t *testing.T) {
			r, github := newLandingRig(t)
			var status mergebot.WeeklyRedStatus
			r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
				Store: &weeklyTestStore{err: errors.New("receipt is unreadable")}, Enforce: enforce, MaxAge: 8 * 24 * time.Hour,
				Report: func(s mergebot.WeeklyRedStatus) { status = s },
			}}
			r.step(t)
			if !status.WouldHold || status.Enforcing != enforce {
				t.Fatalf("status = %+v; want an unreadable receipt hold in %s", status, name)
			}
			if posts, writes := github.posts(), github.merges(); enforce == (len(posts) > 0 || len(writes) > 0) {
				t.Fatalf("%s reported hold but wrote posts %v and merges %v", name, posts, writes)
			}
		})
	}
}

func TestWeeklyRedRechecksBaseBeforePostingSuccess(t *testing.T) {
	r, github := newLandingRig(t)
	state := oneWeeklyRed(r.b.Now)
	store := &weeklyTestStore{state: state}
	r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
		Store: store, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		ReadFix: func(_ context.Context, candidate weeklyred.Candidate, version int64) (weeklyred.Proof, error) {
			github.pushMain()
			return fixFrom(setRed(state), candidate, version), nil
		},
	}}
	r.step(t)
	if posts, writes := github.posts(), github.merges(); len(posts) != 0 || len(writes) != 0 {
		t.Fatalf("base changed before submission: posted %v and submitted %v", posts, writes)
	}
}

func TestWeeklyRedPendingStackOrdersTheNextSubmission(t *testing.T) {
	r, github := newLandingRig(t, 1, 2)
	github.pending = 10
	now := time.Now().UTC()
	r.b.Now = func() time.Time { return now }
	healthy := weeklyred.Record{ID: "week-1", Created: now, Complete: true}
	red := weeklyred.Record{ID: "week-2", Created: now.Add(time.Minute), Complete: true,
		Reds: []weeklyred.Key{setRed(oneWeeklyRed(r.b.Now)).Key}}
	records := []weeklyred.Record{healthy}
	r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
		Store: r.s, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		ReadRecords: func(_ context.Context, seen map[string]time.Time) ([]weeklyred.Record, error) {
			var unread []weeklyred.Record
			for _, record := range records {
				if _, known := seen[record.ID]; !known {
					unread = append(unread, record)
				}
			}
			return unread, nil
		},
	}}
	r.step(t)
	if writes := github.merges(); len(writes) != 1 || writes[0] != "merge-async #2 head-2" {
		t.Fatalf("initial async submission = %v", writes)
	}
	records = append(records, red)
	now = now.Add(2 * time.Minute)
	mergebot.ObserveWeeklyForTest(t.Context(), r.b, stagingRepo)
	state, err := r.s.WeeklyState(t.Context(), stagingRepo)
	if err != nil || state.Pending == nil || len(state.Reds) != 0 || len(state.Queued) != 1 || state.Queued[0].ID != red.ID {
		t.Fatalf("pending stack did not defer publication of the new receipt: %+v, %v", state, err)
	}
	github.pending = 0
	r.step(t)
	state, err = r.s.WeeklyState(t.Context(), stagingRepo)
	if err != nil || state.Pending != nil || state.Reds[red.Reds[0]].RunID != red.ID {
		t.Fatalf("stack settlement did not publish the queued red: %+v, %v", state, err)
	}
	if writes := github.merges(); len(writes) != 1 {
		t.Fatalf("next candidate passed after a red was published: %v", writes)
	}
}

func TestWeeklyRedHoldsStackBeforeReservingWhenCheckBudgetIsShort(t *testing.T) {
	r, github := newLandingRig(t, 1, 2)
	state := oneWeeklyRed(r.b.Now)
	state.Reds = nil
	store := &weeklyTestStore{state: state}
	var status mergebot.WeeklyRedStatus
	r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
		Store: store, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		CheckBudget: func(_ context.Context, posts int) (bool, error) {
			if posts != 4 {
				t.Fatalf("two layers need four success posts, got %d", posts)
			}
			return false, nil
		},
		Report: func(result mergebot.WeeklyRedStatus) { status = result },
	}}
	r.step(t)
	if !status.WouldHold || store.state.Pending != nil || len(github.posts()) != 0 || len(github.merges()) != 0 {
		t.Fatalf("short check budget allowed a reservation or write: %+v, %+v, %v", status, store.state.Pending, github.calls)
	}
}

func TestWeeklyRedPublishedDuringProofReadStopsSubmission(t *testing.T) {
	r, github := newLandingRig(t)
	state := oneWeeklyRed(r.b.Now)
	store := &weeklyTestStore{state: state}
	r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
		Store: store, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		ReadFix: func(_ context.Context, candidate weeklyred.Candidate, version int64) (weeklyred.Proof, error) {
			store.state.Version++
			return fixFrom(setRed(state), candidate, version), nil
		},
	}}
	r.step(t)
	if posts, writes := github.posts(), github.merges(); len(posts) != 0 || len(writes) != 0 {
		t.Fatalf("publication won before admission: posted %v and submitted %v", posts, writes)
	}
}

func TestWeeklyRedUploadedDuringProofReadStopsSubmission(t *testing.T) {
	r, github := newLandingRig(t)
	state := oneWeeklyRed(r.b.Now)
	timing := state.Latest.Add(-time.Second)
	key := setRed(state).Key
	key.Name = "TestOther"
	receipt := weeklyred.Record{ID: "week-2", Created: timing, Complete: true, Reds: []weeklyred.Key{key}}
	var uploaded bool
	r.b.WeeklyRed = map[string]*mergebot.WeeklyRedGate{stagingRepo: {
		Store: &weeklyTestStore{state: state}, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		ReadRecords: func(_ context.Context, seen map[string]time.Time) ([]weeklyred.Record, error) {
			if _, found := seen[receipt.ID]; uploaded && !found {
				return []weeklyred.Record{receipt}, nil
			}
			return nil, nil
		},
		ReadFix: func(_ context.Context, candidate weeklyred.Candidate, version int64) (weeklyred.Proof, error) {
			uploaded = true
			return fixFrom(setRed(state), candidate, version), nil
		},
	}}
	r.step(t)
	if !uploaded {
		t.Fatal("the fixture never supplied the receipt during the proof read")
	}
	if posts, writes := github.posts(), github.merges(); len(posts) != 0 || len(writes) != 0 {
		t.Fatalf("a new receipt before reservation allowed posts %v and writes %v", posts, writes)
	}
}

func oneWeeklyRed(now func() time.Time) weeklyred.State {
	at := time.Now()
	if now != nil {
		at = now()
	}
	key := weeklyred.Key{Target: weeklyTestTarget, Configuration: "linux", Shard: 1, Classname: "service", Name: "TestRed"}
	return weeklyred.State{Version: 1, Latest: at, Reds: map[weeklyred.Key]weeklyred.Red{key: {Key: key, RunID: "week-1"}}}
}

func setRed(state weeklyred.State) weeklyred.Red {
	for _, red := range state.Reds {
		return red
	}
	panic("weekly test state has no red")
}

func fixFrom(red weeklyred.Red, candidate weeklyred.Candidate, version int64) weeklyred.Proof {
	return weeklyred.Proof{Candidate: candidate, Version: version, Complete: true, Fixes: []weeklyred.Fix{{
		Red: red, At: red.Key,
		Base: []weeklyred.Execution{{Uncached: true, Executed: true, Status: "FAILED", TestXML: `<testsuite><testcase classname="service" name="TestRed"><failure/></testcase></testsuite>`}},
		Tree: []weeklyred.Execution{{Uncached: true, Executed: true, Status: "PASSED", TestXML: `<testsuite><testcase classname="service" name="TestRed"/></testsuite>`}},
	}}}
}

type weeklyTestStore struct {
	state weeklyred.State
	err   error
}

func (s *weeklyTestStore) WeeklyState(context.Context, string) (weeklyred.State, error) {
	return s.state, s.err
}

func (s *weeklyTestStore) SaveWeeklyState(_ context.Context, _ string, version int64, state weeklyred.State) (bool, error) {
	if s.state.Version != version {
		return false, nil
	}
	s.state = state
	return true, nil
}

func TestWeeklyRedHoldsTrainWritesWithoutEvidence(t *testing.T) {
	for _, row := range []struct {
		name  string
		state weeklyred.State
		err   error
	}{
		{"unresolved", oneWeeklyRed(nil), nil},
		{"unreadable", weeklyred.State{}, errors.New("unreadable receipt")},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, github := newLandingRig(t)
			gate := &mergebot.WeeklyRedGate{Store: &weeklyTestStore{state: row.state, err: row.err}, Enforce: true, MaxAge: 8 * 24 * time.Hour}
			request := mergebot.WeeklyExternal{Repo: stagingRepo, Number: 1, Head: "head-1", Branch: botBranch, Base: "base",
				Write: func(context.Context) error { t.Error("TRAIN submitted a squash without weekly admission"); return nil },
			}
			if err := gate.MergeExternal(t.Context(), r.s, github, request); err == nil {
				t.Fatal("TRAIN was admitted without readable fix evidence")
			}
		})
	}
}

func TestWeeklyRedPublishesSuccessOnlyForAReservedWrite(t *testing.T) {
	r, github := newLandingRig(t)
	github.members = 1
	state := oneWeeklyRed(nil)
	state.Reds = nil
	metrics := &timedWeeklyStore{WeeklyRedStore: r.s}
	var start time.Time
	var scans int
	var status string
	gate := &mergebot.WeeklyRedGate{Store: metrics, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		ReadRecords: func(context.Context, map[string]time.Time) ([]weeklyred.Record, error) {
			scans++
			return nil, nil
		},
		Publish: func(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
			if repo != stagingRepo || post.Name != mergebot.WeeklyRedCheck || post.HeadSHA != "head-1" {
				t.Fatalf("backstop check posted to the wrong head: %s %+v", repo, post)
			}
			if post.Conclusion == "success" {
				durable, err := r.s.WeeklyState(ctx, repo)
				if err != nil || durable.Pending == nil {
					t.Fatalf("GitHub could accept the head before a durable reservation existed: %v", err)
				}
			}
			status = post.Conclusion
			return 1, nil
		},
	}
	request := mergebot.WeeklyExternal{Repo: stagingRepo, Number: 1, Head: "head-1", Branch: botBranch, Base: "base",
		Tree: func(context.Context) (string, error) {
			t.Error("empty unresolved set requested fix evidence")
			return "", nil
		},
		Write: func(context.Context) error {
			if status != "success" {
				t.Fatalf("reserved write had check conclusion %s", status)
			}
			if metrics.reads != 1 || scans != 1 {
				t.Fatalf("admission read the database %d times and scanned receipt storage %d times", metrics.reads, scans)
			}
			t.Logf("empty-set admission before the squash: %s total, %s for the state lookup", time.Since(start), metrics.readTime)
			github.apply(1)
			return nil
		},
	}
	ran, err := r.b.WindowLease(t.Context(), func(ctx context.Context) error {
		saved, err := r.s.SaveWeeklyState(ctx, stagingRepo, 0, state)
		if err != nil || !saved {
			t.Fatalf("seed weekly state = %t, %v", saved, err)
		}
		start = time.Now()
		return gate.MergeExternal(ctx, r.s, github, request)
	})
	if err != nil || !ran {
		t.Fatalf("TRAIN lease = %t, %v", ran, err)
	}
	durable, err := r.s.WeeklyState(t.Context(), stagingRepo)
	if err != nil || status != "failure" || durable.Pending != nil {
		t.Fatalf("standing success after the reservation ended: status %s, reservation %+v, %v", status, durable.Pending, err)
	}
}

func TestWeeklyRedTrainRefusalSurvivesARevocationFailure(t *testing.T) {
	r, github := newLandingRig(t)
	state := oneWeeklyRed(nil)
	state.Reds = nil
	writeFailure := errors.New("lost the check writer before revocation")
	blockRevocation := true
	gate := &mergebot.WeeklyRedGate{Store: r.s, Enforce: true, MaxAge: 8 * 24 * time.Hour,
		Publish: func(_ context.Context, _ string, post githubapp.CheckRunPost) (int64, error) {
			if blockRevocation && post.Conclusion == "failure" {
				return 0, writeFailure
			}
			return 1, nil
		},
	}
	request := mergebot.WeeklyExternal{Repo: stagingRepo, Number: 1, Head: "head-1", Branch: botBranch, Base: "base",
		WriteReserved: func(context.Context) error { return &mergebot.MergeRefusal{Reason: "GitHub refused"} },
	}
	run := func(pass func(context.Context) error) error {
		t.Helper()
		ran, err := r.b.WindowLease(t.Context(), pass)
		if !ran {
			t.Fatalf("could not take the TRAIN lease: %v", err)
		}
		return err
	}
	if err := run(func(ctx context.Context) error {
		if saved, err := r.s.SaveWeeklyState(ctx, stagingRepo, 0, state); err != nil || !saved {
			t.Fatalf("seed weekly state = %t, %v", saved, err)
		}
		return gate.MergeExternal(ctx, r.s, github, request)
	}); !errors.Is(err, writeFailure) {
		t.Fatalf("first merge must see a refusal and an unfinished revocation: %v", err)
	}
	blockRevocation = false
	request.WriteReserved = func(context.Context) error {
		github.apply(1)
		return nil
	}
	if err := run(func(ctx context.Context) error { return gate.MergeExternal(ctx, r.s, github, request) }); err != nil {
		t.Fatalf("recorded refusal held the retry on the same head: %v", err)
	}
}

func TestWeeklyRedTrainUnknownOutcomeOrdersTheNextWrite(t *testing.T) {
	r, github := newLandingRig(t)
	state := oneWeeklyRed(nil)
	state.Reds = nil
	store := &weeklyTestStore{state: state}
	gate := &mergebot.WeeklyRedGate{Store: store, Enforce: true, MaxAge: 8 * 24 * time.Hour}
	request := mergebot.WeeklyExternal{Repo: stagingRepo, Number: 1, Head: "head-1", Branch: botBranch, Base: "base",
		WriteReserved: func(context.Context) error { return errors.New("the squash reply was lost") },
	}
	if err := gate.MergeExternal(t.Context(), r.s, github, request); err == nil || store.state.Pending == nil {
		t.Fatalf("a lost reply did not keep the reservation: %v", err)
	}
	request.Number, request.Head = 2, "head-2"
	writes := 0
	request.WriteReserved = func(context.Context) error {
		writes++
		github.apply(2)
		return nil
	}
	if err := gate.MergeExternal(t.Context(), r.s, github, request); err == nil || writes != 0 {
		t.Fatalf("a second squash overtook an unresolved first one: writes %d, %v", writes, err)
	}
	request.Base = github.apply(1)
	if err := gate.MergeExternal(t.Context(), r.s, github, request); err != nil || writes != 1 {
		t.Fatalf("a confirmed first squash failed to release the next one: writes %d, %v", writes, err)
	}
}

func TestWeeklyRedCheckCreateRecovery(t *testing.T) {
	for _, outcome := range []string{"not sent", "reply lost", "crash before send"} {
		t.Run(outcome, func(t *testing.T) {
			state := oneWeeklyRed(nil)
			state.Reds = nil
			remote := &landingGitHub{main: "base", members: 1, pulls: map[int]*landingPull{1: {head: "head-1", base: botBranch}},
				runs: make(map[postedRun]int64), commits: make(map[string]mergebot.Commit)}
			store := &weeklyTestStore{state: state}
			gate := &mergebot.WeeklyRedGate{Store: store, Enforce: true, MaxAge: 8 * 24 * time.Hour}
			request := mergebot.WeeklyExternal{Repo: stagingRepo, Number: 1, Head: "head-1", Branch: botBranch, Base: "base",
				WriteReserved: func(context.Context) error { t.Fatal("a missing check permitted a squash"); return nil },
			}
			gate.Publish = func(_ context.Context, _ string, post githubapp.CheckRunPost) (int64, error) {
				if outcome == "not sent" {
					return 0, &mergebot.CheckPostNotSent{Cause: errors.New("proxy refused before send")}
				}
				if outcome == "reply lost" {
					remote.runs[postedRun{post.HeadSHA, post.ExternalID, post.Conclusion}] = 1
				}
				return 0, errors.New("outcome of check creation is unknown")
			}
			if err := gate.MergeExternal(t.Context(), nil, remote, request); err == nil || store.state.Pending == nil {
				t.Fatalf("reservation after check error = %+v, %v", store.state.Pending, err)
			}
			if outcome == "crash before send" {
				store.state.Pending.PostingAt = time.Now().Add(-time.Hour)
			}
			first := true
			gate.Publish = func(_ context.Context, _ string, post githubapp.CheckRunPost) (int64, error) {
				if first && post.Conclusion != "failure" {
					t.Fatalf("another success preceded revoking the uncertain check: %+v", post)
				}
				first = false
				return 2, nil
			}
			request.WriteReserved = func(context.Context) error { remote.apply(1); return nil }
			if err := gate.MergeExternal(t.Context(), nil, remote, request); err != nil || first || store.state.Pending != nil {
				t.Fatalf("recovery did not revoke and release: first=%t, %+v, %v", first, store.state.Pending, err)
			}
		})
	}
}

func TestWeeklyRedReconcilesTheBotJournal(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		action                           string
		stack, stackCall, merged, admits bool
	}{
		{"definitely unsent stack", mergebot.MergeFailurePosted, true, false, false, true},
		{"stack settled after losing reply", mergebot.MergeFailurePosted, true, true, false, true},
		{"stack still pending", mergebot.MergeSuccessPosted, true, true, false, false},
		{"uncertain synchronous squash", mergebot.MergeFailurePosted, false, false, false, false},
		{"synchronous squash seen after losing reply", mergebot.MergeFailurePosted, false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := oneWeeklyRed(nil)
			state.Reds = nil
			state.Pending = &weeklyred.Submission{Staging: "01234567-89ab-cdef-0123-456789abcdef", MergeID: 1, Stack: tc.stack}
			state.Pending.Permit.Base = "base"
			store := &weeklyTestStore{state: state}
			journal := weeklyJournal{row: mergebot.MergeAction{ID: 1, Action: tc.action, PostedAt: state.Latest, StackCall: tc.stackCall,
				Layers: []mergebot.MergeLayer{{Number: 1, Head: "head-1"}}}}
			remote := &landingGitHub{main: "base", members: 2, pulls: map[int]*landingPull{1: {head: "head-1", base: botBranch}, 2: {head: "head-2", base: botBranch}},
				runs: make(map[postedRun]int64), commits: make(map[string]mergebot.Commit)}
			if tc.merged {
				remote.apply(1)
			}
			gate := &mergebot.WeeklyRedGate{Store: store, Enforce: true, MaxAge: 8 * 24 * time.Hour}
			wrote := false
			request := mergebot.WeeklyExternal{Repo: stagingRepo, Number: 2, Head: "head-2", Branch: botBranch, Base: remote.main,
				WriteReserved: func(context.Context) error { wrote = true; remote.apply(2); return nil },
			}
			err := gate.MergeExternal(t.Context(), journal, remote, request)
			if (err == nil) != tc.admits || wrote != tc.admits {
				t.Fatalf("admission after journal read = %v, wrote=%t, want admission=%t", err, wrote, tc.admits)
			}
		})
	}
}

type weeklyJournal struct {
	mergebot.LandStore
	row mergebot.MergeAction
}

func (j weeklyJournal) Merges(context.Context, string, uuid.UUID) ([]mergebot.MergeAction, error) {
	return []mergebot.MergeAction{j.row}, nil
}

type timedWeeklyStore struct {
	mergebot.WeeklyRedStore
	reads    int
	readTime time.Duration
}

func (s *timedWeeklyStore) WeeklyState(ctx context.Context, repo string) (state weeklyred.State, err error) {
	start := time.Now()
	state, err = s.WeeklyRedStore.WeeklyState(ctx, repo)
	s.reads++
	s.readTime += time.Since(start)
	return state, err
}
