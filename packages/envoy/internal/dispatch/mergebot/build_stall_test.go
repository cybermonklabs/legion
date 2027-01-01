package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// stallStore is the store that the bots of one rig share, as the replicas of a deployment share
// the database. Like mergebotstore, RecordBuildRead stamps the push with the database clock (the
// rig's now), and EndStalledStaging ends the staging only while it still holds the progress the
// caller judged from and the push's journal holds no start of a Job.
type stallStore struct {
	*buildStagings
	journal   *memJournal
	now       func() time.Time
	stalled   []string
	beforeEnd func()
	claimedAt time.Time
}

// ClaimStagingStep is mergebotstore's claim on the rig's clock: the first bot to ask at least
// interval after the last claim runs the repository's staging step.
func (s *stallStore) ClaimStagingStep(_ context.Context, _ string, interval time.Duration) (bool, error) {
	now := s.now()
	if !s.claimedAt.IsZero() && now.Sub(s.claimedAt) < interval {
		return false, nil
	}
	s.claimedAt = now
	return true, nil
}

func (s *stallStore) RecordBuildRead(_ context.Context, _ string, _ uuid.UUID, n int) error {
	if last := &s.staging.Pushes[len(s.staging.Pushes)-1]; last.N == n && !last.SentAt.IsZero() {
		stampBuildRead(last, s.now())
	}
	return nil
}

func (s *stallStore) EndStalledStaging(ctx context.Context, repo string, id uuid.UUID, expected StagingProgress, reason, _ string, _ map[int]string) (bool, error) {
	if s.beforeEnd != nil {
		s.beforeEnd()
	}
	if len(s.stalled)+len(s.ended) > 0 || expected != s.staging.Progress() {
		return false, nil
	}
	events, err := s.journal.BuildEvents(ctx, repo, id, expected.Push)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(events, func(e BuildEvent) bool { return slices.Contains(stallStartKinds, e.Kind) }) {
		return false, nil
	}
	s.stalled = append(s.stalled, reason)
	return true, nil
}

type stallGroups struct{ BotStore }

func (stallGroups) LastGroup(context.Context, string) (Group, bool, error) {
	return Group{}, false, nil
}

var errStallNoAnswer = errors.New("the manager gave no answer")

// unansweringManager is the build service's manager as a replica whose reads of it all fail sees it.
type unansweringManager struct{ BuildManager }

func (unansweringManager) CreateJob(context.Context, json.RawMessage) (string, string, error) {
	return "", "", errStallNoAnswer
}

func (unansweringManager) ListJobs(context.Context, string, string) ([]BuildJob, error) {
	return nil, errStallNoAnswer
}

func (unansweringManager) GetJob(context.Context, string) (BuildJob, bool, error) {
	return BuildJob{}, false, errStallNoAnswer
}

func (unansweringManager) Workload(context.Context, string) (BuildWorkload, bool, error) {
	return BuildWorkload{}, false, errStallNoAnswer
}

// sentStall gives the rig's push its send at the rig's now, and the store its bots share.
func (r *buildRig) sentStall() *stallStore {
	r.push.SentAt = r.now
	r.s.Pushes = []StagingPush{r.push}
	return &stallStore{buildStagings: &buildStagings{staging: &r.s}, journal: r.jr, now: func() time.Time { return r.now }}
}

// replica is a bot of the deployment that shares store, with tester as its build tester (nil for
// a bot that has none).
func (r *buildRig) replica(store *stallStore, tester *BuildTester) *Bot {
	return &Bot{Modes: Modes{r.s.Repo: ModeStage}, Store: stallGroups{}, Stagings: store, BuildTester: tester, NewStagingTester: TesterBuild}
}

// otherProcess is a second build tester beside the rig's, on the same journal and the same build
// service, with edit applied. It holds nothing of the rig's tester in memory.
func (r *buildRig) otherProcess(edit func(*BuildTester)) *BuildTester {
	old := r.tester
	tester := &BuildTester{Settings: old.Settings, Manager: old.Manager, Workers: old.Workers, Bucket: old.Bucket,
		Journal: old.Journal, Clock: old.Clock, PublishTargetReports: old.PublishTargetReports}
	if edit != nil {
		edit(tester)
	}
	return tester
}

// stallPass is one step of b on the rig's staging: up to StagingTransitionsPerStep moves, each
// from the staging the store holds, as Bot.Step reads it.
func (r *buildRig) stallPass(b *Bot) error {
	r.t.Helper()
	store := b.Stagings.(*stallStore)
	for range StagingTransitionsPerStep {
		moved, err := b.advanceStaging(r.t.Context(), r.s, r.now, &causeCache{})
		if err != nil || !moved || len(store.stalled)+len(store.ended) > 0 {
			return err
		}
	}
	return nil
}

// stallPasses steps each bot in turn, 2 minutes apart, for d. A pass of a bot in failing fails and
// a pass of any other bot does not, and no pass ends the staging.
func (r *buildRig) stallPasses(d time.Duration, bots []*Bot, failing ...*Bot) {
	r.t.Helper()
	store := bots[0].Stagings.(*stallStore)
	for end, i := r.now.Add(d), 0; r.now.Before(end); i++ {
		r.now = r.now.Add(2 * time.Minute)
		b := bots[i%len(bots)]
		err := r.stallPass(b)
		if len(store.stalled)+len(store.ended) > 0 {
			r.t.Fatalf("%s after the send the pass of bot %d ended the staging: stalled=%q ended=%v", r.now.Sub(r.push.SentAt), i%len(bots), store.stalled, store.ended)
		}
		if want := slices.Contains(failing, b); (err != nil) != want {
			r.t.Fatalf("%s after the send the pass of bot %d gave %v, want a failure %t", r.now.Sub(r.push.SentAt), i%len(bots), err, want)
		}
	}
}

// stallTicks runs the step of each bot every minute for d, as the ticker of Bot.Run does, in the
// order of bots and offset apart within each minute: a bot passes on the staging where it claims
// the staging step. It gives the passes of each bot, and stops at the first end.
func (r *buildRig) stallTicks(d, offset time.Duration, bots []*Bot) []int {
	r.t.Helper()
	store := bots[0].Stagings.(*stallStore)
	passes := make([]int, len(bots))
	start := r.now
	for minute := time.Minute; minute <= d; minute += time.Minute {
		for i, b := range bots {
			r.now = start.Add(minute + time.Duration(i)*offset)
			claimed, err := b.claimStagingStep(r.t.Context(), r.s.Repo)
			if err != nil {
				r.t.Fatal(err)
			}
			if !claimed {
				continue
			}
			passes[i]++
			_ = r.stallPass(b)
			if len(store.stalled)+len(store.ended) > 0 {
				return passes
			}
		}
	}
	return passes
}

func (r *buildRig) noJobAnswer() {
	r.mgr.mu.Lock()
	r.mgr.getError = errStallNoAnswer
	r.mgr.mu.Unlock()
	// A change of the Job makes the next read of it due at once.
	r.mgr.edit(r.jobName(r.jobsOf(BuildRolePlan)[0]), func(*fakeBuildJob) {})
}

func requireOneBuildStall(t *testing.T, store *stallStore, err error, when string) {
	t.Helper()
	if err != nil || len(store.stalled) != 1 || !strings.Contains(store.stalled[0], "30 minutes") || len(store.ended) != 0 {
		t.Fatalf("%s: error %v, stalls %q, ends %v; want one stall", when, err, store.stalled, store.ended)
	}
}

// One replica whose every read of the build fails does not end a build that its peer reads: the
// peer records each good read in the shared store, and the stall counts from the last one.
func TestMergeBotBuildStallWaitsWhileAnotherReplicaReadsTheBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		faulty func(*buildRig) *BuildTester
	}{
		{"a replica whose reads of the manager get no answer", func(r *buildRig) *BuildTester {
			return r.otherProcess(func(t *BuildTester) { t.Manager = unansweringManager{t.Manager} })
		}},
		{"a replica with no build tester", func(*buildRig) *BuildTester { return nil }},
		{"a replica with no worker reader", func(r *buildRig) *BuildTester {
			return r.otherProcess(func(t *BuildTester) { t.Workers = nil })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			store := r.sentStall()
			healthy, faulty := r.replica(store, r.tester), r.replica(store, tc.faulty(r))
			// The healthy replica launches the plan Job, which then waits for its admission: the
			// manager admits a Job in up to 60 minutes (admit_limit).
			r.stallPasses(50*time.Minute, []*Bot{healthy, faulty}, faulty)
			plan := r.jobsOf(BuildRolePlan)[0]
			r.admit(plan)
			r.stallPasses(20*time.Minute, []*Bot{healthy, faulty}, faulty)
			r.run(plan, jobRun{objects: r.planObjects()})
			r.stallPasses(4*time.Minute, []*Bot{healthy, faulty}, faulty)
			for i, part := range r.jobsOf(BuildRolePart) {
				r.run(part, jobRun{objects: r.partObjects(i+1, 0, nil)})
			}
			r.now = r.now.Add(2 * time.Minute)
			if err := r.stallPass(healthy); err != nil || !slices.Equal(store.ended, []StagingVerdict{StagingPassed}) || len(store.stalled) != 0 {
				t.Fatalf("the finished build gave %v, verdicts %v, stalls %q; want it passed", err, store.ended, store.stalled)
			}
		})
	}
}

// A build that no replica can read, and that no replica saw start, ends stalled 30 minutes after
// its send or after the last good read of it, whichever is later. A manager that answers no Job
// create is not such a build: the tester records the Job as lost and the push runs again.
func TestMergeBotBuildStallEndsABuildThatNoReplicaReads(t *testing.T) {
	t.Parallel()
	withoutTester := func(*buildRig, *Bot) {}
	for _, tc := range []struct {
		name  string
		read  time.Duration
		fault func(*buildRig, *Bot)
	}{
		{"no build tester", 0, withoutTester},
		{"no worker reader", 0, func(r *buildRig, b *Bot) { b.BuildTester = r.otherProcess(func(t *BuildTester) { t.Workers = nil }) }},
		{"a Job template that does not decode", 0, func(r *buildRig, b *Bot) {
			b.BuildTester = r.otherProcess(func(t *BuildTester) { t.Settings.NativeJob = []byte("{") })
		}},
		{"no answer to the read of a created Job after 40 minutes of good reads", 40 * time.Minute, func(r *buildRig, _ *Bot) { r.noJobAnswer() }},
		{"no build tester after 40 minutes of good reads", 40 * time.Minute, func(_ *buildRig, b *Bot) { b.BuildTester = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			store := r.sentStall()
			b := r.replica(store, r.tester)
			if tc.read > 0 {
				r.stallPasses(tc.read, []*Bot{b})
			} else {
				b.BuildTester = nil
			}
			tc.fault(r, b)
			r.stallPasses(StagingStallAfter-2*time.Minute, []*Bot{b}, b)
			r.now = r.now.Add(2 * time.Minute)
			requireOneBuildStall(t, store, r.stallPass(b), "30 minutes after the last good read or the send")
		})
	}
}

// The stall ends no build that a replica saw start. Its store refuses the end while the push's
// journal holds an admission, a worker copy of a Job or a pod, also where a peer wrote it after the
// bot judged the stall; the bot then gives the failed pass's error and does not repeat the read in
// its step.
func TestMergeBotBuildStallEndsNoStartedBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(*buildRig, string)
		peer  bool
	}{
		{"an admitted build", func(r *buildRig, plan string) {
			r.admit(plan)
		}, false},
		{"a build seen only on its worker", func(r *buildRig, plan string) {
			r.workers.send(BuildWatchJobs, BuildWatchObject{Token: r.token(plan),
				Job: &BuildJob{Name: r.jobName(plan), UID: "uid-worker-1", Labels: map[string]string{rigLabel: r.token(plan)}}}, false)
		}, false},
		{"an admission a peer writes between the judgement and the end", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			store := r.sentStall()
			b := r.replica(store, r.tester)
			r.stallPasses(2*time.Minute, []*Bot{b})
			plan := r.jobsOf(BuildRolePlan)[0]
			if tc.start != nil {
				tc.start(r, plan)
				r.stallPasses(2*time.Minute, []*Bot{b})
			}
			r.noJobAnswer()
			if tc.peer {
				store.beforeEnd = func() {
					if err := r.jr.AppendBuildEvent(t.Context(), BuildEvent{Repo: r.s.Repo, Staging: r.s.ID, Push: r.push.N,
						Kind: BuildJobAdmitted, Job: plan, Worker: rigWorker, At: r.now}); err != nil {
						t.Fatal(err)
					}
					store.beforeEnd = nil
				}
			}
			r.stallPasses(time.Hour, []*Bot{b}, b)
			if tc.peer && store.beforeEnd != nil {
				t.Fatal("the bot asked the store for no stalled end in an hour of failed reads")
			}
		})
	}
}

// A replica whose passes fail does not keep its healthy peer from the build by claiming the
// staging step first at each tick: after a failed pass it waits longer for its next claim, so the
// peer claims the step and records its good reads. Where every replica fails, the build still
// ends stalled, within one such wait of 30 minutes after the send.
func TestMergeBotBuildStallLetsAHealthyReplicaClaimTheStagingStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		faulty func(*buildRig) *BuildTester
	}{
		{"a replica with no build tester", func(*buildRig) *BuildTester { return nil }},
		{"a replica with no worker reader", func(r *buildRig) *BuildTester {
			return r.otherProcess(func(t *BuildTester) { t.Workers = nil })
		}},
	} {
		t.Run(tc.name+" that ticks first", func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			store := r.sentStall()
			faulty, healthy := r.replica(store, tc.faulty(r)), r.replica(store, r.tester)
			passes := r.stallTicks(40*time.Minute, 20*time.Second, []*Bot{faulty, healthy})
			if len(store.stalled)+len(store.ended) > 0 || passes[1] == 0 {
				t.Fatalf("%s after the send: stalls %q, ends %v, passes %v (failing, healthy); want the healthy replica to pass and no end",
					r.now.Sub(r.push.SentAt), store.stalled, store.ended, passes)
			}
		})
		t.Run(tc.name+" beside another such replica", func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			store := r.sentStall()
			bots := []*Bot{r.replica(store, tc.faulty(r)), r.replica(store, tc.faulty(r))}
			r.stallTicks(40*time.Minute, 20*time.Second, bots)
			if since := r.now.Sub(r.push.SentAt); len(store.stalled) != 1 || since < StagingStallAfter || since > StagingStallAfter+5*time.Minute {
				t.Fatalf("%s after the send: stalls %q, ends %v; want one stall 30 to 35 minutes after the send", since, store.stalled, store.ended)
			}
		})
	}
}

// The longer wait for the staging step belongs to the build staging that the bot could not read: a
// bot whose failed passes ended its staging stalled claims the next step at the staging interval.
func TestMergeBotBuildStallEndsTheLongerClaimWithItsStaging(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	store := r.sentStall()
	b := r.replica(store, nil)
	r.stallPasses(StagingStallAfter-2*time.Minute, []*Bot{b}, b)
	r.now = r.now.Add(2 * time.Minute)
	requireOneBuildStall(t, store, r.stallPass(b), "30 minutes after the send")
	store.claimedAt = r.now
	r.now = r.now.Add(StagingInterval)
	if claimed, err := b.claimStagingStep(t.Context(), r.s.Repo); err != nil || !claimed {
		t.Fatalf("the staging interval after the stall, the bot's claim gave %t, %v; want the step", claimed, err)
	}
}
