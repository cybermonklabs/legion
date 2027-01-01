package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func TestSourceBundleLegacyAttemptRetriesWithoutAccessingTheOldKey(t *testing.T) {
	for _, tc := range []struct {
		name      string
		submitted bool
	}{
		{name: "unsubmitted"},
		{name: "already submitted", submitted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
			scheduler := f.scheduler().WithSourceBundles(bundles)
			t.Cleanup(scheduler.StopBundleStage)
			f.tick()
			awaitSourceBundleSignal(t, scheduler.BundleStageDone())
			request := onlyStagedSourceBundle(t, bundles)
			scheduler.StopBundleStage()
			delete(bundles.objects, *request.Bundle)
			legacy := SourceBundle{Bucket: fixtureSourceBucket, Object: "codegraph-source/attempts/" + request.RunID + "/1.bundle"}
			request.Bundle = &legacy
			bundles.objects[legacy] = BundleObject{SourceBundle: legacy, Generation: 19, Created: f.now}
			_, err := f.db.Exec(f.ctx, `update codegraph_attempts set request = $2 where job_name = $1`, request.Name, request)
			requireOK(t, err)
			if tc.submitted {
				f.ports.jobs[request.Name] = Job{UID: request.Name + "-uid", Finished: true}
				f.ports.results[request.Name] = regionalSuccess()
			}
			bundles.afterInspect = func() { t.Error("legacy name-only bundle was inspected") }

			_ = scheduler.Tick(f.ctx)
			var finished *time.Time
			var outcome string
			requireOK(t, f.db.QueryRow(f.ctx, `select outcome, finished_at from codegraph_attempts where job_name = $1`, request.Name).Scan(&outcome, &finished))
			if outcome != "source" || finished == nil || !finished.Equal(f.now) || len(bundles.stagedRequests()) != 1 || len(f.ports.builds()) != 0 {
				t.Fatalf("legacy attempt outcome=%q, want source; finished=%v stages=%d Jobs=%+v", outcome, finished, len(bundles.stagedRequests()), f.ports.builds())
			}
			bundles.afterInspect = nil
			f.now = f.now.Add(time.Minute)
			f.tick()
			awaitSourceBundleSignal(t, scheduler.BundleStageDone())
			stages := bundles.stagedRequests()
			if len(stages) != 2 || stages[1].Bundle == nil || !ValidSourceBundleObject(stages[1].Bundle.Object) ||
				stages[1].Target != request.Target || stages[1].Attempt != 2 {
				t.Fatalf("next attempt did not stage its pinned bundle at a repository-bound key: %+v", stages)
			}
		})
	}
}

const fixtureSourceBucket = "example-codegraph-source"

func TestSourceBundleDoesNotAdoptAnObjectForDifferentInputs(t *testing.T) {
	first := JobRequest{
		RunID:   "6bc80ba9-ba74-46c9-98ab-f024a2b37d97",
		Attempt: 1,
		Source:  Source{Repo: testRepo, RepositoryID: 123456789},
		Target:  commitA,
		Engine:  engine(engineA, true),
	}
	requireOK(t, first.setSourceBundle(fixtureSourceBucket))
	bundles := &fakeSourceBundles{objects: map[SourceBundle]BundleObject{
		*first.Bundle: {SourceBundle: *first.Bundle, Generation: 17},
	}}
	scheduler := New(nil, nil, nil).WithSourceBundles(bundles)
	if generation, err := scheduler.inspectSourceBundle(t.Context(), first); err != nil || generation != 17 {
		t.Fatalf("the first attempt must resume its own generation 17: got %d, %v", generation, err)
	}

	for _, tc := range []struct {
		name   string
		change func(*JobRequest)
	}{
		{"pinned commit", func(request *JobRequest) { request.Target = commitB }},
		{"repository", func(request *JobRequest) { request.Source.Repo = "github.com/example/second-source" }},
		{"repository id", func(request *JobRequest) { request.Source.RepositoryID++ }},
		{"engine", func(request *JobRequest) { request.Engine = engine(engineB, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := first
			tc.change(&changed)
			requireOK(t, changed.setSourceBundle(fixtureSourceBucket))
			if changed.Bundle.Object == first.Bundle.Object {
				t.Errorf("changing the %s kept the old object key %s", tc.name, first.Bundle.Object)
			}
			if generation, err := scheduler.inspectSourceBundle(t.Context(), changed); err != nil || generation != 0 {
				t.Fatalf("the changed request observed the old object: generation=%d err=%v", generation, err)
			}
		})
	}
}

type fakeSourceBundles struct {
	fixture       *fixture
	mu            sync.Mutex
	staged        []JobRequest
	objects       map[SourceBundle]BundleObject
	probeOnly     bool
	beforeStage   func(context.Context) error
	afterInspect  func()
	inspectErr    error
	inspectErrFor string
	stageErr      error
	deleteErr     error
	listErr       error
	beforeDelete  func(SourceBundle, int64)
	writeOnError  bool
	lists         int
	// fetched holds each tip a first attempt's fetch of the default branch found.
	fetched []string
}

func (b *fakeSourceBundles) BundleBucket(request JobRequest) string {
	if request.Source.Repo == testRepo && (!b.probeOnly && buildKind(request.Kind) || request.Kind == KindFetchProbe && request.Target != "") {
		return fixtureSourceBucket
	}
	return ""
}

func (b *fakeSourceBundles) PrepareBundle(ctx context.Context, request JobRequest, record TargetRecorder) (func(context.Context) error, error) {
	t := b.fixture.t
	t.Helper()
	var stored JobRequest
	var created, finished *time.Time
	if err := b.fixture.db.QueryRow(ctx, `select request, job_created_at, finished_at from codegraph_attempts where job_name = $1`, request.Name).Scan(&stored, &created, &finished); err != nil {
		t.Errorf("read committed staging request: %v", err)
		return nil, err
	}
	fetching := request.Target == ""
	want := SourceBundle{Bucket: fixtureSourceBucket, Object: SourceBundleObjectName(stored)}
	if fetching != (want.Object == "") || request.Bundle == nil || stored.Bundle == nil || *request.Bundle != want || *stored.Bundle != want || created != nil || finished != nil || stored.Target != request.Target || stored.ExpectedCluster != request.ExpectedCluster {
		err := fmt.Errorf("staging lacks an open, committed and pinned request: given=%+v stored=%+v bundle=%v created=%v finished=%v", request, stored, stored.Bundle, created, finished)
		t.Error(err)
		return nil, err
	}
	tip := b.fixture.ports.head
	return func(ctx context.Context) error {
		b.mu.Lock()
		index := len(b.staged)
		b.staged = append(b.staged, request)
		b.mu.Unlock()
		if b.beforeStage != nil {
			if err := b.beforeStage(ctx); err != nil {
				return err
			}
		}
		if fetching {
			b.mu.Lock()
			b.fetched = append(b.fetched, tip)
			b.mu.Unlock()
			sealed, err := record(ctx, tip)
			if err != nil {
				return err
			}
			var target string
			if err := b.fixture.db.QueryRow(ctx, `select coalesce(request->>'Target', '') from codegraph_runs where run_id = $1`, request.RunID).Scan(&target); err != nil || target != tip || sealed.Target != tip || sealed.Bundle == nil {
				t.Errorf("the bundle would be written before the run records the fetched tip %s: run target %q, sealed %+v, error %v", tip, target, sealed, err)
				return errors.New("target not recorded")
			}
			want = *sealed.Bundle
			b.mu.Lock()
			b.staged[index] = sealed
			b.mu.Unlock()
		}
		if b.stageErr == nil || b.writeOnError {
			b.mu.Lock()
			b.objects[want] = BundleObject{SourceBundle: want, Generation: 17, Created: b.fixture.clock()}
			b.mu.Unlock()
		}
		return b.stageErr
	}, nil
}

func (b *fakeSourceBundles) stagedRequests() []JobRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]JobRequest(nil), b.staged...)
}

func (b *fakeSourceBundles) InspectBundle(_ context.Context, request JobRequest) (BundleEvidence, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.afterInspect != nil {
		b.afterInspect()
	}
	if b.inspectErr != nil && (b.inspectErrFor == "" || b.inspectErrFor == request.Name) {
		return BundleEvidence{}, b.inspectErr
	}
	object, found := b.objects[*request.Bundle]
	if !found {
		return BundleEvidence{}, nil
	}
	return BundleEvidence{Generation: object.Generation, Size: 9, CRC32C: 3808858755}, nil
}

func (b *fakeSourceBundles) ListBundles(context.Context) ([]BundleObject, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lists++
	var out []BundleObject
	for _, object := range b.objects {
		out = append(out, object)
	}
	return out, b.listErr
}

func (b *fakeSourceBundles) DeleteBundle(_ context.Context, bundle SourceBundle, generation int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.beforeDelete != nil {
		b.beforeDelete(bundle, generation)
	}
	if b.deleteErr != nil {
		return b.deleteErr
	}
	delete(b.objects, bundle)
	return nil
}

func awaitSourceBundleSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	if signal == nil {
		t.Fatal("scheduler has no tracked staging task")
	}
	select {
	case <-signal:
	case <-time.After(15 * time.Second):
		t.Fatal("source bundle task did not signal")
	}
}

func onlyStagedSourceBundle(t *testing.T, bundles *fakeSourceBundles) JobRequest {
	t.Helper()
	staged := bundles.stagedRequests()
	if len(staged) != 1 {
		t.Fatalf("staged %d bundle requests, want one", len(staged))
	}
	return staged[0]
}

func assertSourceBundleUnsubmitted(t *testing.T, f *fixture, name string) {
	t.Helper()
	var created, finished *time.Time
	var outcome string
	requireOK(t, f.db.QueryRow(f.ctx, `select job_created_at, finished_at, outcome from codegraph_attempts where job_name = $1`, name).Scan(&created, &finished, &outcome))
	if created != nil || finished != nil || outcome != "" || f.runState(name) != "open" {
		t.Fatalf("worker changed attempt %s: created=%v finished=%v outcome=%v state=%s", name, created, finished, outcome, f.runState(name))
	}
	if _, exists := f.ports.jobs[name]; exists {
		t.Fatalf("worker created Job %s", name)
	}
}

func TestSourceBundleAttemptStagesAfterCommitAndRecoversTheSamePinnedProbe(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	jobName, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1")
	requireOK(t, err)
	bundles := &fakeSourceBundles{fixture: f, probeOnly: true, objects: make(map[SourceBundle]BundleObject), stageErr: errors.Join(errStop, ErrSourceBundleWriteUnconfirmed)}
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
		t.Fatalf("lost staging failure: %v", err)
	}
	if probes := jobsOf(f.ports, KindFetchProbe, ""); len(probes) != 0 {
		t.Fatalf("staging failure reached the manager: %+v", probes)
	}
	var first JobRequest
	requireOK(t, f.db.QueryRow(f.ctx, `select request from codegraph_attempts where job_name = $1`, jobName).Scan(&first))
	if first.Bundle == nil || first.Target != commitA || first.ExpectedCluster != "pinned-cluster" || first.ComputeClass != "pinned-class" {
		t.Fatalf("first staging lost the sealed pin or object: %+v", first)
	}
	bundles.stageErr = nil
	f.ports.head = commitB
	f.restart()
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	f.tick()
	probes := jobsOf(f.ports, KindFetchProbe, "")
	if len(probes) != 1 || probes[0].Bundle == nil || *probes[0].Bundle != *first.Bundle || probes[0].Name != jobName || probes[0].Target != commitA || probes[0].ExpectedCluster != "pinned-cluster" || probes[0].ComputeClass != "pinned-class" {
		t.Fatalf("restart lost the attempt, worker or commit: %+v", probes)
	}
	var count int
	for _, request := range bundles.staged {
		if request.Name == jobName {
			count++
		}
	}
	if count != 2 || f.ports.probePrepareCalls != 1 {
		t.Fatalf("probe staging calls=%d, pin resolutions=%d, want 2 and 1", count, f.ports.probePrepareCalls)
	}
	bundles.beforeDelete = func(bundle SourceBundle, generation int64) {
		if bundle != *first.Bundle {
			return
		}
		var finished *time.Time
		if generation != 17 {
			t.Fatalf("closed probe cleanup used generation %d, want 17", generation)
		}
		requireOK(t, f.db.QueryRow(f.ctx, `select finished_at from codegraph_attempts where job_name = $1`, jobName).Scan(&finished))
		if finished == nil {
			t.Fatal("deleted the probe bundle before the attempt committed closed")
		}
	}
	f.ports.finish(t, probes[0], regionalSuccess())
	bundles.inspectErr = errors.New("could not verify finished probe source bundle")
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, bundles.inspectErr) || f.runState(jobName) != "open" {
		t.Fatalf("unfinished source observation closed the probe: state=%s err=%v", f.runState(jobName), err)
	}
	if _, exists := bundles.objects[*first.Bundle]; !exists {
		t.Fatal("unverified cleanup removed the probe bundle")
	}
	bundles.inspectErr = nil
	f.tick()
	if _, exists := bundles.objects[*first.Bundle]; exists {
		t.Fatal("closed probe kept its staged bundle")
	}
}

// A staging failure defers the build; a push while it waits marks the chain due again and nothing
// else (ruling 213 item 1): the retry builds the run's recorded target, and the next run fetches the tip.
func TestSourceBundleFailureDefersBuildAndANewPushWaitsForItsRetry(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	refused := errors.New("source storage refused the bundle upload")
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject), stageErr: refused}
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	first := onlyStagedSourceBundle(t, bundles)
	jobName := first.Name
	assertSourceBundleUnsubmitted(t, f, jobName)
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, refused) {
		t.Fatalf("staging error was lost: %v", err)
	}
	if len(bundles.staged) != 1 || len(f.ports.builds()) != 0 {
		t.Fatalf("staging refusal reached the manager or missed the build: staged=%d builds=%d", len(bundles.staged), len(f.ports.builds()))
	}
	var outcome *string
	var finished *time.Time
	var retryAt time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `
		select a.outcome, a.finished_at, r.next_attempt_at
		from codegraph_attempts a join codegraph_runs r using (run_id)
		where a.job_name = $1`, jobName).Scan(&outcome, &finished, &retryAt))
	if finished == nil || outcome == nil || *outcome != "source" || !retryAt.Equal(f.now.Add(time.Minute)) {
		t.Fatalf("staging refusal did not settle as source with a one-minute retry: outcome=%v finished=%v retry=%v", outcome, finished, retryAt)
	}
	f.now = f.now.Add(30 * time.Second)
	bundles.stageErr = nil
	f.push(commitB)
	f.tick()
	if f.runState(jobName) != "open" || len(bundles.stagedRequests()) != 1 || len(f.ports.builds()) != 0 {
		t.Fatalf("a new push replaced the waiting run: state=%s stages=%d builds=%d", f.runState(jobName), len(bundles.stagedRequests()), len(f.ports.builds()))
	}
	f.now = f.now.Add(30 * time.Second)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	f.tick()
	retry := f.latest()
	if retry.RunID != first.RunID || retry.Attempt != 2 || retry.Target != commitA || len(bundles.fetched) != 1 {
		t.Fatalf("the waiting run's retry did not build its recorded target: %+v, branch fetches %v", retry, bundles.fetched)
	}
	f.ports.publish(t, retry)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	f.tick()
	if next := f.latest(); next.RunID == first.RunID || next.Target != commitB || len(bundles.fetched) != 2 || bundles.fetched[1] != commitB {
		t.Fatalf("the next run did not fetch the tip after the waiting run ended: %+v, branch fetches %v", next, bundles.fetched)
	}
}

func TestSourceBundleStagingPolicyRefusalClosesTheProbe(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	jobName, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1")
	requireOK(t, err)
	bundles := &fakeSourceBundles{
		fixture: f, probeOnly: true, objects: make(map[SourceBundle]BundleObject),
		stageErr: fmt.Errorf("%w: the pinned worker is no longer in the inventory", ErrJobRefused),
	}
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, ErrJobRefused) {
		t.Fatalf("the worker's placement refusal was lost: %v", err)
	}
	var outcome string
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome from codegraph_attempts where job_name = $1`, jobName).Scan(&outcome))
	if _, exists := f.ports.jobs[jobName]; exists || outcome != "refused" || f.runState(jobName) != "failed" {
		t.Fatalf("a refused probe was submitted or left pending: created=%v outcome=%q state=%q", exists, outcome, f.runState(jobName))
	}
}

func TestSourceBundleSweepRetriesAfterAnIncompleteList(t *testing.T) {
	f := setup(t)
	old := orphanSourceBundle("11111111-1111-4111-8111-111111111111")
	refused := errors.New("source storage refused the next list page")
	bundles := &fakeSourceBundles{
		fixture: f, listErr: refused,
		objects: map[SourceBundle]BundleObject{old: {old, 21, f.now.Add(-25 * time.Hour)}},
	}
	f.scheduler().WithSourceBundles(bundles)
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, refused) {
		t.Fatalf("incomplete listing lost its error: %v", err)
	}
	if _, exists := bundles.objects[old]; !exists || bundles.lists != 1 {
		t.Fatalf("incomplete listing affected the orphan or repeated itself: exists=%v lists=%d", exists, bundles.lists)
	}
	bundles.listErr = nil
	f.tick()
	if bundles.lists != 1 {
		t.Fatalf("swept again before the retry interval: lists=%d", bundles.lists)
	}
	f.now = f.now.Add(5 * time.Minute)
	f.tick()
	if _, exists := bundles.objects[old]; exists || bundles.lists != 2 {
		t.Fatalf("restored listing did not collect the orphan: exists=%v lists=%d", exists, bundles.lists)
	}
}

func TestSourceBundleDailySweepRetriesClosedAndOldOrphanButKeepsOpen(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	f.tick()
	closed := f.latest()
	if closed.Bundle == nil {
		t.Fatal("build did not stage a bundle")
	}
	bundles.deleteErr = errStop
	f.ports.finish(t, closed, regionalSuccess())
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) || f.runState(closed.Name) != "done" {
		t.Fatalf("failed cleanup undid closure or hid error: state=%s err=%v", f.runState(closed.Name), err)
	}
	bundles.deleteErr = nil
	f.push(commitB)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	f.tick()
	open := f.latest()
	if open.Bundle == nil || *open.Bundle == *closed.Bundle {
		t.Fatalf("next open attempt lacks a distinct bundle address: %v", open.Bundle)
	}
	old := orphanSourceBundle("11111111-1111-4111-8111-111111111111")
	oldInput := orphanSourceBundle("33333333-3333-4333-8333-333333333333")
	fresh := orphanSourceBundle("22222222-2222-4222-8222-222222222222")
	other := SourceBundle{fixtureSourceBucket, "acceptance/probe.txt"}
	legacy := SourceBundle{fixtureSourceBucket, "codegraph-source/attempts/44444444-4444-4444-8444-444444444444/1.bundle"}
	f.now = f.now.Add(24 * time.Hour)
	bundles.objects[old] = BundleObject{old, 21, f.now.Add(-25 * time.Hour)}
	bundles.objects[oldInput] = BundleObject{oldInput, 24, f.now.Add(-25 * time.Hour)}
	bundles.objects[fresh] = BundleObject{fresh, 22, f.now.Add(-23 * time.Hour)}
	bundles.objects[other] = BundleObject{other, 23, f.now.Add(-25 * time.Hour)}
	bundles.objects[legacy] = BundleObject{legacy, 24, f.now.Add(-25 * time.Hour)}
	bundles.beforeDelete = func(bundle SourceBundle, generation int64) {
		if generation != bundles.objects[bundle].Generation {
			t.Fatalf("sweep of %v used generation %d", bundle, generation)
		}
	}
	f.tick()
	for _, bundle := range []SourceBundle{*closed.Bundle, old, oldInput} {
		if _, exists := bundles.objects[bundle]; exists {
			t.Errorf("sweep kept collectible bundle %v", bundle)
		}
	}
	for _, bundle := range []SourceBundle{*open.Bundle, fresh, other, legacy} {
		if _, exists := bundles.objects[bundle]; !exists {
			t.Errorf("sweep removed protected bundle %v", bundle)
		}
	}
	f.tick()
	if bundles.lists != 2 {
		t.Fatalf("swept %d times, want once at start and once after a day", bundles.lists)
	}
}

func orphanSourceBundle(run string) SourceBundle {
	return SourceBundle{fixtureSourceBucket, SourceBundlePrefix + "github.com/example/orphan/repositories/123456789/" + run + "/1/" + strings.Repeat("1", 64) + ".bundle"}
}

func TestSourceBundleTestOnlySchedulerCannotStage(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	scheduler := NewTestOnly(f.db, f.ports, f.clock).WithSourceBundles(bundles)
	requireOK(t, scheduler.Tick(f.ctx))
	if f.latest().Bundle != nil || len(bundles.staged) != 0 || bundles.lists != 0 {
		t.Fatalf("isolated scheduler accessed source-bundle storage: staged=%+v lists=%d", bundles.staged, bundles.lists)
	}
}

func TestSourceBundleChecksTheSourceAgainAfterStaging(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	bundles.beforeStage = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-release
		return nil
	}
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	f.tick()
	awaitSourceBundleSignal(t, started)
	request := onlyStagedSourceBundle(t, bundles)
	requireOK(t, f.admin.RemoveSource(f.ctx, request.Source.Repo, true))
	f.tick()
	awaitSourceBundleSignal(t, cancelled)
	assertSourceBundleUnsubmitted(t, f, request.Name)
	close(release)
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	assertSourceBundleUnsubmitted(t, f, request.Name)
	f.tick()
	if len(bundles.staged) != 1 || len(f.ports.builds()) != 0 || len(bundles.objects) != 0 {
		t.Fatalf("removed source affected staging, Job creation or cleanup: staged=%d builds=%d objects=%d", len(bundles.staged), len(f.ports.builds()), len(bundles.objects))
	}
	if state := f.runState(bundles.staged[0].Name); state != "superseded" {
		t.Fatalf("removed source left its build in state %q", state)
	}
}

func TestJobMismatchWaitsForStagingBeforeDeleteEvenAfterSourceDisabled(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	started, cancelled := make(chan struct{}), make(chan struct{})
	release, finishStage := context.WithCancel(f.ctx)
	bundles.beforeStage = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-release.Done()
		return ctx.Err()
	}
	scheduler := f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(scheduler.StopBundleStage)
	defer finishStage()
	f.tick()
	awaitSourceBundleSignal(t, started)
	request := onlyStagedSourceBundle(t, bundles)
	mismatch := JobSpecMismatch{UID: "mismatched-uid", ExpectedHash: engineA, ObservedHash: engineB}
	f.ports.jobs[request.Name] = Job{UID: mismatch.UID}
	f.ports.adoptHook = func(candidate JobRequest) error {
		if candidate.Name == request.Name {
			return &mismatch
		}
		return nil
	}
	var deletes int
	f.ports.deleteMismatch = func(_ context.Context, candidate JobRequest) error {
		deletes++
		delete(f.ports.jobs, candidate.Name)
		return nil
	}
	var observed *JobSpecMismatch
	if err := scheduler.Tick(f.ctx); !errors.As(err, &observed) {
		t.Fatalf("same-owner spec mismatch was not reported: %v", err)
	}
	awaitSourceBundleSignal(t, cancelled)
	var stored JobRequest
	var created, finished *time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `select request, job_created_at, finished_at from codegraph_attempts where job_name = $1`, request.Name).Scan(&stored, &created, &finished))
	if deletes != 0 || created != nil || finished != nil || stored.JobMismatch == nil || *stored.JobMismatch != mismatch {
		t.Fatalf("mismatch while stage stops: deletes=%d created=%v finished=%v intent=%v", deletes, created, finished, stored.JobMismatch)
	}
	requireOK(t, f.admin.RemoveSource(f.ctx, request.Source.Repo, true))
	f.ports.results[request.Name] = &Result{Outcome: "source"}
	f.tick()
	if deletes != 0 {
		t.Fatalf("disabled source bypassed staging cancellation: deletes=%d", deletes)
	}
	finishStage()
	awaitSourceBundleSignal(t, scheduler.BundleStageDone())
	f.tick()
	var outcome string
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome from codegraph_attempts where job_name = $1`, request.Name).Scan(&outcome))
	if deletes != 1 || outcome != "job-spec-mismatch" || len(f.ports.builds()) != 0 {
		t.Fatalf("disabled attempt with mismatch: deletes=%d outcome=%q builds=%d", deletes, outcome, len(f.ports.builds()))
	}
}

func TestSourceBundleWatchedTickCancelsStagingAndOtherWorkProgresses(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	unblockCtx, unblock := context.WithCancel(f.ctx)
	defer unblock()
	started := make(chan struct{})
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	bundles.beforeStage = func(ctx context.Context) error {
		close(started)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-unblockCtx.Done():
			return errStop
		}
	}
	scheduler := f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(scheduler.StopBundleStage)
	checkOwner := func(ctx context.Context) error { return ctx.Err() }
	ticked := make(chan error, 1)
	go func() { ticked <- scheduler.TickOwned(ctx, checkOwner) }()
	select {
	case err := <-ticked:
		requireOK(t, err)
	case <-time.After(15 * time.Second):
		cancel()
		unblock()
		<-ticked
		t.Fatal("leased Tick did not return while the stage was blocked")
	}
	awaitSourceBundleSignal(t, started)
	done := scheduler.BundleStageDone()
	if done == nil {
		t.Fatal("blocked staging task has no completion signal")
	}
	request := onlyStagedSourceBundle(t, bundles)
	assertSourceBundleUnsubmitted(t, f, request.Name)
	lists := jobsOf(f.ports, KindList, "")
	if len(lists) != 1 {
		t.Fatalf("Tick did not submit the source list while staging: %+v", lists)
	}
	f.ports.finish(t, lists[0], regionalSuccess())
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineB, true)))
	requireOK(t, scheduler.TickOwned(ctx, checkOwner))
	var pending int
	requireOK(t, f.db.QueryRow(f.ctx, `select count(*) from codegraph_attempts a join codegraph_runs r using (run_id) where r.kind = 'full' and r.test and a.finished_at is null`).Scan(&pending))
	if staged := len(bundles.stagedRequests()); staged != 1 || pending != 2 || f.runState(lists[0].Name) != "done" {
		t.Fatalf("Tick did not reconcile and scan with one stage running: staged=%d pending builds=%d list state=%s", staged, pending, f.runState(lists[0].Name))
	}
	cancel()
	awaitSourceBundleSignal(t, done)
	assertSourceBundleUnsubmitted(t, f, request.Name)
	scheduler.StopBundleStage()
	if scheduler.BundleStageDone() != nil {
		t.Fatal("stopped scheduler still tracks the cancelled task")
	}
}

func TestSourceBundleRestartAdoptsVerifiedObjectWithoutStagingAgain(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject), stageErr: ErrSourceBundleWriteUnconfirmed, writeOnError: true}
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	request := onlyStagedSourceBundle(t, bundles)
	assertSourceBundleUnsubmitted(t, f, request.Name)
	f.scheduler().StopBundleStage()
	f.restart()
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	f.tick()
	builds := f.ports.builds()
	if len(builds) != 1 || builds[0].Name != request.Name || builds[0].Bundle == nil || *builds[0].Bundle != *request.Bundle ||
		len(bundles.stagedRequests()) != 1 || f.scheduler().BundleStageDone() != nil {
		t.Fatalf("restart did not reuse the verified object of %s: builds=%+v stages=%+v", request.Name, builds, bundles.stagedRequests())
	}
}

func TestSourceBundleIncompleteInspectionAndLostOwnerPreserveAttempt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stageErr    error
		wantOutcome string
	}{
		{name: "verified object"},
		{name: "definitive source failure", stageErr: errors.New("upload failed without creating an object"), wantOutcome: "source"},
		{name: "permanent refusal", stageErr: fmt.Errorf("%w: staging was refused", ErrJobRefused), wantOutcome: "refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject), stageErr: tc.stageErr}
			scheduler := f.scheduler().WithSourceBundles(bundles)
			t.Cleanup(scheduler.StopBundleStage)
			f.tick()
			awaitSourceBundleSignal(t, scheduler.BundleStageDone())
			request := onlyStagedSourceBundle(t, bundles)
			bundles.inspectErr = errors.New("source object observation was incomplete")
			if err := scheduler.Tick(f.ctx); !errors.Is(err, bundles.inspectErr) {
				t.Fatalf("lost inspection failure: %v", err)
			}
			assertSourceBundleUnsubmitted(t, f, request.Name)
			bundles.inspectErr = nil
			var ownerErr error
			bundles.afterInspect = func() { ownerErr = errStop }
			checkOwner := func(context.Context) error { return ownerErr }
			if err := scheduler.TickOwned(f.ctx, checkOwner); !errors.Is(err, errStop) {
				t.Fatalf("lost owner check after inspection: %v", err)
			}
			assertSourceBundleUnsubmitted(t, f, request.Name)
			bundles.afterInspect = nil
			ownerErr = nil
			err := scheduler.TickOwned(f.ctx, checkOwner)
			if tc.stageErr == nil {
				requireOK(t, err)
				if job := f.latest(); job.Name != request.Name {
					t.Fatalf("created Job %s instead of %s", job.Name, request.Name)
				}
			} else {
				var outcome string
				var finished time.Time
				requireOK(t, f.db.QueryRow(f.ctx, `select outcome, finished_at from codegraph_attempts where job_name = $1`, request.Name).Scan(&outcome, &finished))
				if !errors.Is(err, tc.stageErr) || outcome != tc.wantOutcome || !finished.Equal(f.now) || len(f.ports.builds()) != 0 {
					t.Fatalf("authoritative Tick did not settle the failed attempt: error=%v outcome=%q (want %q) finished=%v builds=%+v", err, outcome, tc.wantOutcome, finished, f.ports.builds())
				}
			}
			if staged := len(bundles.stagedRequests()); staged != 1 {
				t.Fatalf("reconciliation staged %d times, want one", staged)
			}
		})
	}
}

type explicitSettlementCheck struct{}

type settlementRow func(...any) error

func (read settlementRow) Scan(dest ...any) error { return read(dest...) }

type settlementLeaseReader struct {
	db      duty.LeaseReader
	initial atomic.Bool
	release chan struct{}
}

func (r *settlementLeaseReader) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if r.initial.CompareAndSwap(false, true) || ctx.Value(explicitSettlementCheck{}) != nil {
		return r.db.QueryRow(ctx, sql, args...)
	}
	return settlementRow(func(dest ...any) error {
		select {
		case <-r.release:
			return r.db.QueryRow(ctx, sql, args...).Scan(dest...)
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

func TestSourceBundleCannotCloseAfterTheCheckedOwnerDies(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	stageErr := errors.New("staging failed without writing the object")
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject), stageErr: stageErr}
	scheduler := f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(scheduler.StopBundleStage)
	f.tick()
	awaitSourceBundleSignal(t, scheduler.BundleStageDone())
	request := onlyStagedSourceBundle(t, bundles)
	const name = "codegraph-close-on-owner"
	leases, ok := f.db.(duty.Leases)
	if !ok {
		t.Fatal("scheduler fixture does not provide real PostgreSQL sessions")
	}
	reader := &settlementLeaseReader{db: f.db, release: make(chan struct{})}
	lost := false
	duty.ExclusiveWatched(f.ctx, nil, leases, reader, name, f.now, 0,
		func(ctx context.Context, checkOwner func(context.Context) error) time.Time {
			defer close(reader.release)
			var owner int32
			requireOK(t, f.db.QueryRow(ctx, `
				select pid from pg_catalog.pg_locks where granted and locktype = 'advisory'
				and classid = $1::oid and objid = hashtext($2)::oid and objsubid = 2
				and database = (select oid from pg_catalog.pg_database where datname = current_database())`,
				advisorystore.LeaseNamespace, name).Scan(&owner))
			checkBeforeClosure := func(ctx context.Context) error {
				if lost {
					return errStop
				}
				if err := checkOwner(context.WithValue(ctx, explicitSettlementCheck{}, true)); err != nil {
					return err
				}
				requireOK(t, f.db.QueryRow(ctx, `select pg_terminate_backend($1, 4000)`, owner).Scan(&lost))
				if !lost || ctx.Err() != nil {
					t.Fatalf("did not terminate the exact owner with the watcher gated: lost=%t context=%v", lost, ctx.Err())
				}
				return nil
			}
			if err := scheduler.TickOwned(ctx, checkBeforeClosure); !errors.Is(err, stageErr) {
				t.Errorf("lost the staging result: %v", err)
			}
			assertSourceBundleUnsubmitted(t, f, request.Name)
			return time.Time{}
		})
	if !lost {
		t.Fatal("the Tick did not reach the ownership check before closure")
	}
	if !duty.ExclusiveWatched(f.ctx, nil, leases, f.db, name, f.now, 0,
		func(ctx context.Context, checkOwner func(context.Context) error) time.Time {
			if err := scheduler.TickOwned(ctx, checkOwner); !errors.Is(err, stageErr) {
				t.Fatalf("successor lost the staging result: %v", err)
			}
			return f.now
		}) {
		t.Fatal("the successor did not complete the Tick")
	}
	var outcome string
	var finished *time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome, finished_at from codegraph_attempts where job_name = $1`, request.Name).Scan(&outcome, &finished))
	if outcome != "source" || finished == nil || !finished.Equal(f.now) || len(f.ports.builds()) != 0 {
		t.Fatalf("successor left outcome=%q finished=%v Jobs=%+v", outcome, finished, f.ports.builds())
	}
}

func TestVerifiedFallbackSurvivesBundleInspectionError(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	f.ports.publish(t, f.latest())
	f.tick()
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	scheduler := f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(scheduler.StopBundleStage)
	f.push(commitB)
	f.tick()
	awaitSourceBundleSignal(t, scheduler.BundleStageDone())
	f.tick()
	job := f.latest()
	if job.Kind != KindUpdate || job.Bundle == nil {
		t.Fatalf("want a bundled update, got %+v", job)
	}
	bundles.inspectErr = errors.New("source bundle inventory unavailable")
	bundles.inspectErrFor = job.Name
	f.ports.finish(t, job, &Result{Outcome: "parent-missing"})
	if err := scheduler.Tick(f.ctx); !errors.Is(err, bundles.inspectErr) {
		t.Fatalf("update did not encounter the inspection outage: %v", err)
	}
	var outcome string
	var stored *Result
	var finished *time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome, result, finished_at from codegraph_attempts
		where job_name = $1`, job.Name).Scan(&outcome, &stored, &finished))
	if outcome != "parent-missing" || stored == nil || stored.Outcome != outcome || finished != nil || len(f.ports.builds()) != 2 {
		t.Fatalf("bundle outage lost the verified fallback: outcome=%q stored=%v finished=%v builds=%d", outcome, stored, finished, len(f.ports.builds()))
	}
}

func TestSourceBundleInvalidObjectClosesOnlyUnderItsLease(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		outcome string
	}{
		{name: "recoverable attempt", outcome: "source"},
		{name: "attempt past its cutoff", elapsed: 24 * time.Hour, outcome: "no result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
			scheduler := f.scheduler().WithSourceBundles(bundles)
			t.Cleanup(scheduler.StopBundleStage)
			f.tick()
			awaitSourceBundleSignal(t, scheduler.BundleStageDone())
			request := onlyStagedSourceBundle(t, bundles)
			f.now = f.now.Add(tc.elapsed)
			bundles.inspectErr = ErrSourceBundleInvalid
			bundles.inspectErrFor = request.Name

			var ownerErr error
			bundles.afterInspect = func() { ownerErr = errStop }
			checkOwner := func(context.Context) error { return ownerErr }
			if err := scheduler.TickOwned(f.ctx, checkOwner); !errors.Is(err, errStop) {
				t.Errorf("lost lease after observing an invalid object: %v", err)
			}
			assertSourceBundleUnsubmitted(t, f, request.Name)

			bundles.afterInspect = nil
			ownerErr = nil
			if err := scheduler.TickOwned(f.ctx, checkOwner); !errors.Is(err, ErrSourceBundleInvalid) {
				t.Errorf("lost the invalid-object finding: %v", err)
			}
			var outcome string
			var finished *time.Time
			requireOK(t, f.db.QueryRow(f.ctx, `select outcome, finished_at from codegraph_attempts where job_name = $1`, request.Name).Scan(&outcome, &finished))
			if outcome != tc.outcome || finished == nil || !finished.Equal(f.now) || scheduler.BundleStageDone() != nil || len(f.ports.builds()) != 0 {
				t.Fatalf("completed invalid-object observation left outcome=%q (want %q) finished=%v stage=%v Jobs=%+v",
					outcome, tc.outcome, finished, scheduler.BundleStageDone(), f.ports.builds())
			}
		})
	}
}

func TestSourceBundleIncompleteInspectionDoesNotBlockAnotherStage(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	scheduler := f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(scheduler.StopBundleStage)
	f.tick()
	firstDone := scheduler.BundleStageDone()
	awaitSourceBundleSignal(t, firstDone)
	first := onlyStagedSourceBundle(t, bundles)
	bundles.inspectErr = errors.New("first bundle listing was incomplete")
	bundles.inspectErrFor = first.Name
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineB, true)))

	if err := scheduler.Tick(f.ctx); !errors.Is(err, bundles.inspectErr) {
		t.Fatalf("missing the first bundle's inspection failure: %v", err)
	}
	assertSourceBundleUnsubmitted(t, f, first.Name)
	secondDone := scheduler.BundleStageDone()
	if secondDone == nil || secondDone == firstDone {
		t.Fatal("the first bundle's completed stage kept the slot while its listing was incomplete")
	}
	awaitSourceBundleSignal(t, secondDone)
	stages := bundles.stagedRequests()
	if len(stages) != 2 || stages[1].Engine.Hash != engineB {
		t.Fatalf("scheduler staged %+v, want the second engine to stage after the first", stages)
	}
}

func TestSourceBundleMissingAttemptReleasesStagingSlot(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	started, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	bundles.beforeStage = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		close(cancelled)
		<-release
		return ctx.Err()
	}
	scheduler := f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(scheduler.StopBundleStage)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	f.tick()
	awaitSourceBundleSignal(t, started)
	request := onlyStagedSourceBundle(t, bundles)
	done := scheduler.BundleStageDone()
	_, err := f.db.Exec(f.ctx, `update codegraph_runs set state = 'superseded', outcome = 'new push', finished_at = $2 where run_id = $1`, request.RunID, f.now)
	requireOK(t, err)
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineB, true)))
	f.tick()
	awaitSourceBundleSignal(t, cancelled)
	if scheduler.BundleStageDone() != done || len(bundles.stagedRequests()) != 1 {
		t.Fatal("the vanished attempt released the slot before its worker stopped")
	}
	close(release)
	awaitSourceBundleSignal(t, done)
	bundles.beforeStage = nil
	f.tick()
	awaitSourceBundleSignal(t, scheduler.BundleStageDone())
	f.tick()
	if job := f.latest(); job.Name == request.Name || job.Engine.Hash != engineB || len(bundles.stagedRequests()) != 2 {
		t.Fatalf("stale slot blocked the remaining build or resubmitted the vanished attempt: job=%+v stages=%+v", job, bundles.stagedRequests())
	}
}
