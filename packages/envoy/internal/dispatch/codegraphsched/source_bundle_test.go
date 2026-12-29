package codegraphsched

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

const fixtureSourceBucket = "example-codegraph-source"

type fakeSourceBundles struct {
	fixture      *fixture
	staged       []JobRequest
	objects      map[SourceBundle]BundleObject
	stageErr     error
	deleteErr    error
	beforeDelete func(SourceBundle, int64)
	afterStage   func(JobRequest)
	lists        int
}

func (*fakeSourceBundles) BundleBucket(request JobRequest) string {
	if request.Source.Repo == testRepo && (buildKind(request.Kind) || request.Kind == KindFetchProbe) {
		return fixtureSourceBucket
	}
	return ""
}

func (b *fakeSourceBundles) StageBundle(ctx context.Context, request JobRequest) error {
	t := b.fixture.t
	t.Helper()
	var stored JobRequest
	var created, finished *time.Time
	requireOK(t, b.fixture.db.QueryRow(ctx, `select request, job_created_at, finished_at from codegraph_attempts where job_name = $1`, request.Name).Scan(&stored, &created, &finished))
	want := SourceBundle{Bucket: fixtureSourceBucket, Object: "codegraph-source/attempts/" + stored.RunID + "/" + strconv.Itoa(stored.Attempt) + ".bundle"}
	if request.Bundle == nil || stored.Bundle == nil || *request.Bundle != want || *stored.Bundle != want || created != nil || finished != nil || stored.Target != request.Target || stored.ExpectedCluster != request.ExpectedCluster {
		t.Fatalf("staging lacks an open, committed and pinned request: given=%+v stored=%+v bundle=%v created=%v finished=%v", request, stored, stored.Bundle, created, finished)
	}
	b.staged = append(b.staged, request)
	b.objects[want] = BundleObject{SourceBundle: want, Generation: 17, Created: b.fixture.clock()}
	if b.afterStage != nil {
		b.afterStage(request)
	}
	return b.stageErr
}

func (b *fakeSourceBundles) ListBundles(context.Context) ([]BundleObject, error) {
	b.lists++
	var out []BundleObject
	for _, object := range b.objects {
		out = append(out, object)
	}
	return out, nil
}

func (b *fakeSourceBundles) DeleteBundle(_ context.Context, bundle SourceBundle, generation int64) error {
	if b.beforeDelete != nil {
		b.beforeDelete(bundle, generation)
	}
	if b.deleteErr != nil {
		return b.deleteErr
	}
	delete(b.objects, bundle)
	return nil
}

func TestSourceBundleAttemptStagesAfterCommitAndRecoversTheSamePinnedProbe(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	jobName, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1")
	requireOK(t, err)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject), stageErr: errStop}
	f.scheduler().WithSourceBundles(bundles)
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
		requireOK(t, f.db.QueryRow(f.ctx, `select finished_at from codegraph_attempts where job_name = $1`, jobName).Scan(&finished))
		if finished == nil {
			t.Fatal("deleted the probe bundle before the attempt committed closed")
		}
	}
	f.ports.finish(t, probes[0], regionalSuccess())
	f.tick()
	if _, exists := bundles.objects[*first.Bundle]; exists {
		t.Fatal("closed probe kept its staged bundle")
	}
}

func TestSourceBundleDailySweepRetriesClosedAndOldOrphanButKeepsOpen(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	f.scheduler().WithSourceBundles(bundles)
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
	open := f.latest()
	if open.Bundle == nil || *open.Bundle == *closed.Bundle {
		t.Fatalf("next open attempt lacks a distinct bundle address: %v", open.Bundle)
	}
	old := SourceBundle{fixtureSourceBucket, "codegraph-source/attempts/11111111-1111-4111-8111-111111111111/1.bundle"}
	fresh := SourceBundle{fixtureSourceBucket, "codegraph-source/attempts/22222222-2222-4222-8222-222222222222/1.bundle"}
	other := SourceBundle{fixtureSourceBucket, "codegraph-source/acceptance/probe.txt"}
	f.now = f.now.Add(24 * time.Hour)
	bundles.objects[old] = BundleObject{old, 21, f.now.Add(-25 * time.Hour)}
	bundles.objects[fresh] = BundleObject{fresh, 22, f.now.Add(-23 * time.Hour)}
	bundles.objects[other] = BundleObject{other, 23, f.now.Add(-25 * time.Hour)}
	bundles.beforeDelete = func(bundle SourceBundle, generation int64) {
		if generation != bundles.objects[bundle].Generation {
			t.Fatalf("sweep of %v used generation %d", bundle, generation)
		}
	}
	f.tick()
	for _, bundle := range []SourceBundle{*closed.Bundle, old} {
		if _, exists := bundles.objects[bundle]; exists {
			t.Errorf("sweep kept collectible bundle %v", bundle)
		}
	}
	for _, bundle := range []SourceBundle{*open.Bundle, fresh, other} {
		if _, exists := bundles.objects[bundle]; !exists {
			t.Errorf("sweep removed protected bundle %v", bundle)
		}
	}
	f.tick()
	if bundles.lists != 2 {
		t.Fatalf("swept %d times, want once at start and once after a day", bundles.lists)
	}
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
	bundles.afterStage = func(request JobRequest) {
		requireOK(t, f.admin.RemoveSource(f.ctx, request.Source.Repo, true))
	}
	f.scheduler().WithSourceBundles(bundles)
	f.tick()
	if len(bundles.staged) != 1 || len(f.ports.builds()) != 0 || len(bundles.objects) != 0 {
		t.Fatalf("removed source affected staging, Job creation or cleanup: staged=%d builds=%d objects=%d", len(bundles.staged), len(f.ports.builds()), len(bundles.objects))
	}
	if state := f.runState(bundles.staged[0].Name); state != "superseded" {
		t.Fatalf("removed source left its build in state %q", state)
	}
}
