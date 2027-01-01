package codegraphsched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const (
	testRepo                      = "github.com/example/source"
	testRepositoryID        int64 = 123456789
	anotherTestRepositoryID int64 = 123456790
)

var (
	commitA = strings.Repeat("a", 40)
	commitB = strings.Repeat("b", 40)
	commitC = strings.Repeat("c", 40)
	commitD = strings.Repeat("d", 40)
	commitE = strings.Repeat("e", 40)
	commitF = strings.Repeat("f", 40)
	engineA = strings.Repeat("a", 64)
	engineB = strings.Repeat("b", 64)
	errStop = errors.New("simulated process stop")
)

type fakePorts struct {
	// head is the default branch's tip, as a builder Job's own fetch or the bundle fetch finds it.
	head string
	// onProbePrepare runs once, inside the next fetch probe preparation.
	onProbePrepare func()
	jobs              map[string]Job
	results           map[string]*Result
	indexes           map[string]*[2][]Entry
	indexRuns         map[string]string
	retired           [2][]Entry
	seedReceipts      SeedReceipts
	indexSeedErrors   [2]error
	duringSeedRead    func()
	withdrawn         map[string]*[2][]string
	missing           map[string]bool
	created           []JobRequest
	blockingResult    bool
	blind             [2]bool
	indexReadErrors   [2]error
	indexMissing      [2]bool
	failWrites        [2]bool
	stop              string
	failures          []string
	failureSnapshot   []ChainFailure
	probePrepareCalls int
	probePrepareErr   error
	probeCreateErr    error
	adoptErr          error
	adoptHook         func(JobRequest) error
	deleteMismatch    func(context.Context, JobRequest) error
	builderImage      string
	omitListedJob     string
	afterList         func()
	beforeCreate      func(JobRequest)
	// sent holds each build request as the scheduler sent it; created holds the Job's view, whose
	// Target is the commit the Job's own fetch found on the direct route.
	sent          []JobRequest
	sourceTargets map[string]SourceTarget
}

// fetchSourceTarget plays the direct-route builder Job: it fetches the default branch and
// records the tip it found once per run, before it builds; a later Job of the run keeps it.
func (f *fakePorts) fetchSourceTarget(request JobRequest) string {
	if f.sourceTargets == nil {
		f.sourceTargets = make(map[string]SourceTarget)
	}
	record, found := f.sourceTargets[request.RunID]
	if !found {
		record = SourceTarget{Commit: f.head, DefaultBranch: request.Source.DefaultBranch, RepositoryID: request.Source.RepositoryID, Run: request.RunID}
		f.sourceTargets[request.RunID] = record
	}
	return record.Commit
}

func (f *fakePorts) ReadSourceTarget(_ context.Context, request JobRequest) (SourceTarget, bool, error) {
	record, found := f.sourceTargets[request.RunID]
	return record, found, nil
}


func (f *fakePorts) ReadSeedReceipts(context.Context, Chain) (SeedReceipts, error) {
	if f.duringSeedRead != nil {
		read := f.duringSeedRead
		f.duringSeedRead = nil
		read()
	}
	receipts := f.seedReceipts
	for i := range receipts {
		if receipts[i] == nil {
			receipts[i] = make(map[string]string)
		}
	}
	return receipts, nil
}

func (f *fakePorts) ReadState(_ context.Context, chain Chain) ([2]BucketState, error) {
	var state [2]BucketState
	var errs []error
	entries := f.indexes[chain.ID]
	marks := f.withdrawn[chain.ID]
	for i := range state {
		if f.blind[i] {
			errs = append(errs, f.indexReadErrors[i])
			continue
		}
		state[i].Readable = true
		if f.indexMissing[i] {
			state[i].IndexMissing = true
			continue
		}
		state[i].RunSequences = make(map[string]int64)
		state[i].Index = &IndexObservation{
			Bucket: "fixture-" + regions[i],
			ReadSeedReceipts: func(context.Context) (map[string]string, error) {
				if err := f.indexSeedErrors[i]; err != nil {
					return nil, err
				}
				if f.seedReceipts[i] == nil {
					return map[string]string{}, nil
				}
				return f.seedReceipts[i], nil
			},
		}
		if marks != nil {
			state[i].Withdrawn = marks[i]
		}
		for _, retired := range f.retired[i] {
			state[i].RunSequences[retired.Generation] = retired.RunSequence
			state[i].HighestRunSequence = max(state[i].HighestRunSequence, retired.RunSequence)
			state[i].Index.Retired = append(state[i].Index.Retired, codegraphbases.RetiredEntry{Generation: retired.Generation, RunSequence: retired.RunSequence})
		}
		if entries == nil {
			state[i].Empty = true
			continue
		}
		state[i].Empty = len(entries[i]) == 0
		for _, entry := range entries[i] {
			state[i].RunSequences[entry.Generation] = entry.RunSequence
			state[i].HighestRunSequence = max(state[i].HighestRunSequence, entry.RunSequence)
			state[i].Index.Entries = append(state[i].Index.Entries, codegraphbases.Entry{
				Generation: entry.Generation, RunSequence: entry.RunSequence, Run: f.indexRuns[entry.Generation], Commit: entry.Commit,
			})
			if !f.missing[entry.Generation] && !slices.Contains(state[i].Withdrawn, entry.Generation) {
				state[i].Newest = &entry
			}
		}
	}
	return state, errors.Join(errs...)
}

func (f *fakePorts) ListJobs(context.Context) (map[string]struct{}, error) {
	jobs := make(map[string]struct{}, len(f.jobs))
	for name := range f.jobs {
		if name == f.omitListedJob {
			continue
		}
		jobs[name] = struct{}{}
	}
	if f.afterList != nil {
		afterList := f.afterList
		f.afterList = nil
		afterList()
	}
	return jobs, nil
}

func (f *fakePorts) AdoptJob(_ context.Context, request JobRequest, _ func() error) (Job, error) {
	job, exists := f.jobs[request.Name]
	if !exists {
		return Job{}, ErrJobMissing
	}
	if f.adoptHook != nil {
		return job, f.adoptHook(request)
	}
	return job, f.adoptErr
}

func (f *fakePorts) PrepareProbe(_ context.Context, request JobRequest) (JobRequest, error) {
	f.probePrepareCalls++
	if f.onProbePrepare != nil {
		prepare := f.onProbePrepare
		f.onProbePrepare = nil
		prepare()
	}
	if f.probePrepareErr != nil {
		return JobRequest{}, f.probePrepareErr
	}
	if request.Worker != "worker-1" {
		return JobRequest{}, fmt.Errorf("%w: worker %s is outside the inventory", ErrJobRefused, request.Worker)
	}
	request.ComputeClass = "pinned-class"
	request.ExpectedCluster = "pinned-cluster"
	return request, nil
}

func (f *fakePorts) RenderJob(request JobRequest) (json.RawMessage, error) {
	return json.RawMessage(fmt.Sprintf(`{"name":%q,"image":%q}`, request.Name, f.builderImage)), nil
}

func (f *fakePorts) CreateJob(ctx context.Context, request JobRequest, ownsLease func() error) (Job, error) {
	if err := ownsLease(); err != nil {
		return Job{}, err
	}
	if f.beforeCreate != nil {
		f.beforeCreate(request)
	}
	if request.Kind == KindFetchProbe && f.probeCreateErr != nil {
		err := f.probeCreateErr
		f.probeCreateErr = nil
		return Job{}, err
	}
	stop := ""
	if request.Kind == KindFull || request.Kind == KindUpdate {
		stop, f.stop = f.stop, ""
	}
	if stop == "before-create" {
		return Job{}, errStop
	}
	if _, exists := f.jobs[request.Name]; exists {
		return f.AdoptJob(ctx, request, ownsLease)
	}
	if buildKind(request.Kind) {
		f.sent = append(f.sent, request)
	}
	if (buildKind(request.Kind) || request.Kind == KindFetchProbe) && request.Bundle == nil && request.Target == "" {
		request.Target = f.fetchSourceTarget(request)
	}
	f.created = append(f.created, request)
	job := Job{UID: request.Name + "-uid"}
	f.jobs[request.Name] = job
	if stop == "after-create" {
		return Job{}, errStop
	}
	return job, nil
}

func (f *fakePorts) DeleteMismatchedJob(ctx context.Context, request JobRequest, ownsLease func() error) (MismatchRecheck, error) {
	if err := ownsLease(); err != nil {
		return MismatchRecheck{}, err
	}
	if f.deleteMismatch != nil {
		err := f.deleteMismatch(ctx, request)
		return MismatchRecheck{Deleted: err == nil}, err
	}
	return MismatchRecheck{}, errors.New("unexpected mismatched Job deletion")
}

func TestListedJobWithWrongSpecDoesNotMarkAttemptCreated(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.ports.stop = "after-create"
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
		t.Fatalf("did not reproduce a create whose response was lost: %v", err)
	}
	job := f.latest()
	f.restart()
	f.ports.adoptErr = fmt.Errorf("%w: Job has a different spec", ErrJobRefused)
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, f.ports.adoptErr) {
		t.Fatalf("the listed Job's spec refusal was lost: %v", err)
	}
	var created, finished *time.Time
	var outcome string
	requireOK(t, f.db.QueryRow(f.ctx, `select job_created_at, finished_at, outcome from codegraph_attempts where job_name = $1`, job.Name).Scan(&created, &finished, &outcome))
	if created != nil || finished == nil || outcome != "refused" || len(f.ports.builds()) != 1 {
		t.Fatalf("wrong Job was adopted: created=%v finished=%v outcome=%q builds=%+v", created, finished, outcome, f.ports.builds())
	}
}

func TestReplacementJobMustBeVerifiedEvenAfterCreatedMark(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	requireOK(t, f.scheduler().Tick(f.ctx))
	job := f.latest()
	f.restart()
	f.ports.adoptErr = fmt.Errorf("%w: job-spec-mismatch", ErrJobRefused)
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, f.ports.adoptErr) {
		t.Fatalf("replacement of recorded Job %s was trusted: %v", job.Name, err)
	}
	var finished *time.Time
	var outcome string
	requireOK(t, f.db.QueryRow(f.ctx, `select finished_at, outcome from codegraph_attempts where job_name = $1`, job.Name).Scan(&finished, &outcome))
	if finished == nil || outcome != "refused" {
		t.Fatalf("replacement Job was not failed: finished=%v outcome=%q", finished, outcome)
	}
}

func TestAdoptionUsesStatusFromTheVerifiedJob(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.ports.stop = "after-create"
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
		t.Fatalf("did not reproduce a lost create response: %v", err)
	}
	job := f.latest()
	f.restart()
	f.ports.jobs[job.Name] = Job{UID: "listed-uid", Finished: true}
	f.ports.afterList = func() {
		f.ports.jobs[job.Name] = Job{UID: "direct-get-uid"}
	}
	requireOK(t, f.scheduler().Tick(f.ctx))
	var stored JobRequest
	var created, finished *time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `select request, job_created_at, finished_at from codegraph_attempts where job_name = $1`, job.Name).Scan(&stored, &created, &finished))
	if created == nil || finished != nil || stored.JobUID != "direct-get-uid" {
		t.Fatalf("reconciled from deleted Job's status or UID: created=%v finished=%v UID=%q", created, finished, stored.JobUID)
	}
}

func TestSchedulerRejectsDifferentJobUIDWithoutDeletingReplacement(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		t.Run(fmt.Sprintf("spec-mismatch=%t", mismatch), func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			f.tick()
			job := f.latest()
			original := f.ports.jobs[job.Name]
			f.ports.finish(t, job, &Result{Outcome: "source"})
			f.ports.jobs[job.Name] = Job{UID: "replacement-uid", Finished: true}
			if mismatch {
				f.ports.adoptHook = func(request JobRequest) error {
					if request.Name != job.Name {
						return nil
					}
					return &JobSpecMismatch{UID: "replacement-uid", ExpectedHash: engineA, ObservedHash: engineB}
				}
			}
			f.ports.deleteMismatch = func(context.Context, JobRequest) error {
				t.Fatal("scheduler tried to delete an object with a different UID")
				return nil
			}
			f.restart()
			if err := f.scheduler().Tick(f.ctx); !errors.Is(err, ErrJobRefused) {
				t.Fatalf("scheduler did not refuse the replacement: %v", err)
			}
			var stored JobRequest
			var outcome string
			requireOK(t, f.db.QueryRow(f.ctx, `select request, outcome from codegraph_attempts where job_name = $1`, job.Name).Scan(&stored, &outcome))
			if outcome != "refused" || stored.JobUID != original.UID || stored.JobMismatch != nil {
				t.Fatalf("replacement changed the original attempt: outcome=%q UID=%q mismatch=%v", outcome, stored.JobUID, stored.JobMismatch)
			}
		})
	}
}

func TestJobManifestSurvivesRestartAndBuilderRollout(t *testing.T) {
	for _, stop := range []string{"before-create", "after-create"} {
		t.Run(stop, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			f.ports.builderImage = "builder:v1"
			f.ports.stop = stop
			if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
				t.Fatalf("did not stop during create: %v", err)
			}
			name, created := f.openBuild()
			sealed := f.storedRequest(name)
			var version *int
			requireOK(t, f.db.QueryRow(f.ctx, `select (request->>'JobNormalizationVersion')::integer from codegraph_attempts where job_name = $1`, name).Scan(&version))
			if version == nil || *version != 1 {
				t.Fatalf("sealed attempt %s has no version 1 Job normalization before create", name)
			}
			var manifest struct{ Image string }
			requireOK(t, json.Unmarshal(sealed.JobManifest, &manifest))
			if manifest.Image != "builder:v1" || created != nil || sealed.JobUID != "" {
				t.Fatalf("attempt after lost create response: manifest=%s mark=%v UID=%q", sealed.JobManifest, created, sealed.JobUID)
			}
			f.ports.builderImage = "builder:v2"
			f.ports.adoptHook = func(request JobRequest) error {
				if request.Name == name && string(request.JobManifest) != string(sealed.JobManifest) {
					t.Fatalf("adoption used %s, want %s", request.JobManifest, sealed.JobManifest)
				}
				return nil
			}
			f.restart()
			f.tick()
			if builds := f.ports.builds(); len(builds) != 1 || builds[0].Name != name || string(builds[0].JobManifest) != string(sealed.JobManifest) {
				t.Fatalf("rollout changed the attempt sent to Kubernetes: %+v", builds)
			}
			_, marked := f.openBuild()
			uid := f.storedRequest(name).JobUID
			if marked == nil || uid != name+"-uid" {
				t.Fatalf("attempt after recovery: mark=%v UID=%q", marked, uid)
			}
		})
	}
}

func TestLegacyCreatedJobReceivesUIDOnAdoption(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	job := f.latest()
	_, err := f.db.Exec(f.ctx, `update codegraph_attempts set request = request - 'JobManifest' - 'JobUID' where job_name = $1`, job.Name)
	requireOK(t, err)
	f.restart()
	f.tick()
	got := f.storedRequest(job.Name)
	if got.JobUID != f.ports.jobs[job.Name].UID || len(got.JobManifest) == 0 || len(f.ports.builds()) != 1 {
		t.Fatalf("legacy attempt was not bound to its existing Job: UID=%q manifest=%s builds=%d", got.JobUID, got.JobManifest, len(f.ports.builds()))
	}
}

func TestJobOmittedByListStillNeedsVerificationBeforeReceipt(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	requireOK(t, f.scheduler().Tick(f.ctx))
	job := f.latest()
	f.ports.finish(t, job, &Result{Outcome: "source"})
	f.restart()
	f.ports.omitListedJob = job.Name
	f.ports.adoptErr = fmt.Errorf("%w: Job exists with another owner", ErrJobRefused)
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, f.ports.adoptErr) {
		t.Fatalf("the result was trusted for a Job omitted by the list filter: %v", err)
	}
	var outcome string
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome from codegraph_attempts where job_name = $1`, job.Name).Scan(&outcome))
	if outcome != "refused" {
		t.Fatalf("attempt was closed from an unverified receipt: outcome=%q", outcome)
	}
}

func TestLostMismatchDeleteResponseCannotRecreateAnAttempt(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.ports.stop = "after-create"
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
		t.Fatalf("did not reproduce a lost create response: %v", err)
	}
	job := f.latest()
	f.restart()
	errLost := errors.New("mismatched Job deleted but the response was lost")
	mismatch := JobSpecMismatch{
		UID: f.ports.jobs[job.Name].UID, ExpectedHash: engineA, ObservedHash: engineB, ObservedAnnotation: engineB,
	}
	f.ports.adoptHook = func(request JobRequest) error {
		if request.Name == job.Name {
			return &mismatch
		}
		return nil
	}
	var deletes int
	f.ports.deleteMismatch = func(_ context.Context, request JobRequest) error {
		deletes++
		stored := f.storedRequest(request.Name)
		if request.JobMismatch == nil || *request.JobMismatch != mismatch ||
			stored.JobMismatch == nil || *stored.JobMismatch != mismatch {
			t.Fatalf("mismatch deletion lacks committed intent: sent=%v stored=%v", request.JobMismatch, stored.JobMismatch)
		}
		if _, exists := f.ports.jobs[request.Name]; exists {
			delete(f.ports.jobs, request.Name)
			return errLost
		}
		return nil
	}
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errLost) {
		t.Fatalf("did not reproduce a lost mismatch DELETE response: %v", err)
	}
	f.restart()
	f.tick()
	var creates int
	for _, created := range f.ports.builds() {
		if created.Name == job.Name {
			creates++
		}
	}
	var outcome string
	var finished *time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome, finished_at from codegraph_attempts where job_name = $1`, job.Name).Scan(&outcome, &finished))
	if creates != 1 || deletes != 2 || finished == nil || outcome != "job-spec-mismatch" {
		t.Fatalf("mismatched attempt after restart: creates=%d deletes=%d finished=%v outcome=%q", creates, deletes, finished, outcome)
	}
	f.now = f.now.Add(time.Minute)
	f.tick()
	retry := f.latest()
	if retry.RunID != job.RunID || retry.Name == job.Name || retry.Attempt != job.Attempt+1 {
		t.Fatalf("mismatched build did not retry the same run under a fresh name: previous=%s/%s retry=%s/%s", job.RunID, job.Name, retry.RunID, retry.Name)
	}
}

func TestMismatchedListJobRetriesTheSameRevision(t *testing.T) {
	f := setup(t)
	f.add(true)
	f.tick()
	if len(f.ports.created) != 1 || f.ports.created[0].Kind != KindList {
		t.Fatalf("expected one list Job, got %v", f.ports.created)
	}
	first := f.ports.created[0]
	if first.List.Revision != 1 || len(first.List.Sources) != 1 {
		t.Fatalf("expected a revisioned source feed, got %+v", first.List)
	}
	mismatch := &JobSpecMismatch{UID: f.ports.jobs[first.Name].UID, ExpectedHash: engineA, ObservedHash: engineB}
	f.ports.adoptHook = func(request JobRequest) error {
		if request.Name == first.Name {
			return mismatch
		}
		return nil
	}
	f.ports.deleteMismatch = func(_ context.Context, request JobRequest) error {
		if request.Name != first.Name || request.JobMismatch == nil || request.JobMismatch.UID != mismatch.UID {
			t.Fatalf("list deletion lacked the original Job identity: %+v", request)
		}
		delete(f.ports.jobs, request.Name)
		return nil
	}
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, mismatch) {
		t.Fatalf("did not observe the mismatched list Job: %v", err)
	}
	f.now = f.now.Add(time.Minute)
	f.tick()
	if len(f.ports.created) != 2 {
		t.Fatalf("mismatched list Job did not retry: %d creations", len(f.ports.created))
	}
	retry := f.ports.created[1]
	if retry.Kind != KindList || retry.Name == first.Name || retry.RunID != first.RunID ||
		retry.Attempt != first.Attempt+1 || retry.List.Revision != first.List.Revision ||
		!slices.Equal(retry.List.Sources, first.List.Sources) {
		t.Fatalf("list retry = %+v; want a fresh attempt for the same run and source feed as %+v", retry, first)
	}
}

func (f *fakePorts) RunResult(ctx context.Context, job JobRequest) (*Result, error) {
	result := f.results[job.Name]
	if f.blockingResult && result == nil {
		return nil, errors.New("bucket result read did not finish")
	}
	if result == nil || job.Kind != KindInitializeIndex {
		if result != nil && (buildKind(job.Kind) || job.Kind == KindFetchProbe) && job.Target == "" {
			if record, found := f.sourceTargets[job.RunID]; found {
				copied := *result
				copied.Target = record.Commit
				return &copied, nil
			}
		}
		return result, nil
	}
	state, _ := f.ReadState(ctx, Chain{ID: job.ChainID, Source: job.Source, Engine: job.Engine})
	return initializerReceiptWithObservations(result, state), nil
}

func initializerReceiptWithObservations(receipt *Result, state [2]BucketState) *Result {
	if receipt == nil {
		return nil
	}
	result := *receipt
	result.Buckets = maps.Clone(receipt.Buckets)
	for i, region := range indexRegions {
		bucket := result.Buckets[region]
		if bucket.Result == "ok" && bucket.ObservedIndex == nil {
			bucket.ObservedIndex = state[i].Index
			result.Buckets[region] = bucket
		}
	}
	return &result
}

func emptyInitializerReceipt(receipt *Result) *Result {
	return initializerReceiptWithObservations(receipt, [2]BucketState{
		{Index: &IndexObservation{Bucket: "fixture-us-west1"}},
		{Index: &IndexObservation{Bucket: "fixture-us-central1"}},
	})
}

func (*fakePorts) ObserveLag(context.Context, Chain, string, [2]BucketState) error { return nil }
func (f *fakePorts) ObserveFailure(_ Chain, reason string)                         { f.failures = append(f.failures, reason) }
func (f *fakePorts) ObserveFailures(snapshot []ChainFailure)                       { f.failureSnapshot = snapshot }

func (f *fakePorts) finish(t *testing.T, job JobRequest, result *Result) {
	t.Helper()
	current, exists := f.jobs[job.Name]
	if !exists {
		t.Fatalf("job %s was never created", job.Name)
	}
	current.Finished = true
	f.jobs[job.Name] = current
	f.results[job.Name] = result
}

var regions = [2]string{"us-west1", "us-central1"}

func (f *fakePorts) publish(t *testing.T, job JobRequest) *Result {
	t.Helper()
	result := &Result{Buckets: make(map[string]BucketResult)}
	if job.Kind != KindUpdate && job.Kind != KindFull {
		t.Fatalf("unexpected publication kind %s", job.Kind)
	}
	state, _ := f.ReadState(context.Background(), Chain{ID: job.ChainID})
	if job.Kind == KindUpdate {
		for i, bucket := range state {
			if bucket.Newest != nil && bucket.Newest.Generation == job.Predecessor {
				result.Parent, result.ParentBucket = bucket.Newest.Generation, regions[i]
				break
			}
		}
		if result.Parent == "" {
			var sequence int64
			for i, bucket := range state {
				if bucket.Newest != nil && bucket.Newest.RunSequence > sequence {
					result.Parent, result.ParentBucket = bucket.Newest.Generation, regions[i]
					sequence = bucket.Newest.RunSequence
				}
			}
		}
		if result.Parent == "" {
			result.Outcome = "parent-missing"
			f.finish(t, job, result)
			return result
		}
	}
	entries := f.indexes[job.ChainID]
	if entries == nil {
		entries = new([2][]Entry)
		f.indexes[job.ChainID] = entries
	}
	if f.indexRuns == nil {
		f.indexRuns = make(map[string]string)
	}
	for i, region := range regions {
		if f.failWrites[i] || f.blind[i] {
			result.Buckets[region] = BucketResult{Result: "upload"}
			continue
		}
		if state[i].Newest != nil && state[i].Newest.Commit == job.Target {
			result.Buckets[region] = BucketResult{Result: "skipped"}
			continue
		}
		entry := Entry{Generation: fmt.Sprintf("%s-%d", job.Name, i), Commit: job.Target, RunSequence: job.RunSequence}
		entries[i] = append(entries[i], entry)
		f.indexRuns[entry.Generation] = job.RunID
		result.Buckets[region] = BucketResult{Result: "ok", Entry: entry.Generation}
	}
	f.finish(t, job, result)
	return result
}

func (f *fakePorts) builds() []JobRequest {
	var builds []JobRequest
	for _, job := range f.created {
		if job.Kind == KindFull || job.Kind == KindUpdate {
			builds = append(builds, job)
		}
	}
	return builds
}

type fixture struct {
	t       *testing.T
	ctx     context.Context
	db      DB
	admin   *Admin
	ports   *fakePorts
	now     time.Time
	current *Scheduler
}

func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, ctx: t.Context(), db: storetest.Open(t).Pool, now: time.Unix(1000000, 0).UTC(), ports: &fakePorts{
		head:          commitA,
		jobs:          make(map[string]Job),
		results:       make(map[string]*Result),
		indexes:       make(map[string]*[2][]Entry),
		withdrawn:     make(map[string]*[2][]string),
		missing:       make(map[string]bool),
		sourceTargets: make(map[string]SourceTarget),
		builderImage:  "builder:v1",
	}}
	f.admin = NewAdmin(f.db, f.clock)
	f.restart()
	f.ports.beforeCreate = func(request JobRequest) {
		var stored JobRequest
		var created *time.Time
		err := f.db.QueryRow(f.ctx, `select request, job_created_at from codegraph_attempts where job_name = $1`, request.Name).Scan(&stored, &created)
		if err != nil || created != nil || len(stored.JobManifest) == 0 || string(stored.JobManifest) != string(request.JobManifest) {
			t.Fatalf("create %s lacks the committed uncreated manifest: sent=%s stored=%s stamp=%v error=%v", request.Name, request.JobManifest, stored.JobManifest, created, err)
		}
	}
	return f
}

func (f *fixture) clock() time.Time      { return f.now }
func (f *fixture) scheduler() *Scheduler { return f.current }
func (f *fixture) restart()              { f.current = New(f.db, f.ports, f.clock) }
func (f *fixture) tick()                 { f.t.Helper(); requireOK(f.t, f.scheduler().Tick(f.ctx)) }
func (f *fixture) repair()               { f.t.Helper(); requireOK(f.t, f.scheduler().Repair(f.ctx)) }

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func engine(hash string, test bool) Engine {
	return Engine{Hash: hash, ArchiveSHA256: strings.Repeat("1", 64), Release: "v1.0.0-fork.1", JSON: []byte(`{"version":"1.0.0"}`), Test: test}
}

func (f *fixture) add(test bool, hashes ...string) {
	f.t.Helper()
	requireOK(f.t, f.admin.AddSource(f.ctx, Source{Repo: testRepo, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: test}))
	for _, hash := range hashes {
		requireOK(f.t, f.admin.AddEngine(f.ctx, engine(hash, test)))
	}
}

func (f *fixture) push(commit string) {
	f.t.Helper()
	f.ports.head = commit
	count, err := f.admin.MarkDue(f.ctx, "Example/Source", "main", testRepositoryID)
	requireOK(f.t, err)
	if count == 0 {
		f.t.Fatal("push marked no configured chain")
	}
}

func (f *fixture) latest() JobRequest {
	f.t.Helper()
	builds := f.ports.builds()
	if len(builds) == 0 {
		f.t.Fatal("scheduler created no build")
	}
	return builds[len(builds)-1]
}

func (f *fixture) storedRequest(name string) JobRequest {
	f.t.Helper()
	var request JobRequest
	requireOK(f.t, f.db.QueryRow(f.ctx, `select request from codegraph_attempts where job_name = $1`, name).Scan(&request))
	return request
}

func (f *fixture) openBuild() (name string, created *time.Time) {
	f.t.Helper()
	requireOK(f.t, f.db.QueryRow(f.ctx, `select a.job_name, a.job_created_at from codegraph_attempts a join codegraph_runs r using (run_id) where a.finished_at is null and r.kind in ('full','update')`).Scan(&name, &created))
	return name, created
}

func (f *fixture) runState(name string) string {
	f.t.Helper()
	var state string
	requireOK(f.t, f.db.QueryRow(f.ctx, `select r.state from codegraph_runs r join codegraph_attempts a using (run_id) where a.job_name = $1`, name).Scan(&state))
	return state
}

func (f *fixture) latestPair(target string, sequence int64) []JobRequest {
	f.t.Helper()
	builds := f.ports.builds()
	if len(builds) < 2 {
		f.t.Fatalf("need two builds, saw %d", len(builds))
	}
	pair := builds[len(builds)-2:]
	if pair[0].Engine.Hash == pair[1].Engine.Hash {
		f.t.Fatalf("scheduler created two jobs of one engine: %+v", pair)
	}
	for _, job := range pair {
		if job.Target != target || job.RunSequence != sequence || job.Source.Repo != testRepo {
			f.t.Fatalf("job %s: commit %s sequence %d repo %s, want %s/%d/%s", job.Name, job.Target, job.RunSequence, job.Source.Repo, target, sequence, testRepo)
		}
	}
	return pair
}

func TestC_R17RestartAdoptsAndComparesAttempts(t *testing.T) {
	for _, tc := range []struct {
		stop string
		age  bool
	}{
		{}, {stop: "before-create"}, {stop: "after-create"}, {stop: "after-create", age: true}, {age: true},
	} {
		t.Run(fmt.Sprintf("%s/aged=%t", tc.stop, tc.age), func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.ports.stop = tc.stop
			err := f.scheduler().Tick(f.ctx)
			if tc.stop != "" && !errors.Is(err, errStop) || tc.stop == "" && err != nil {
				t.Fatalf("initial create: %v", err)
			}
			name, stamp := f.openBuild()
			if (stamp == nil) != (tc.stop != "") {
				t.Fatalf("unexpected created mark %v", stamp)
			}
			if tc.stop != "" || tc.age {
				f.restart()
			}
			if tc.age {
				f.now = f.now.Add(25 * time.Hour)
				delete(f.ports.jobs, name)
			} else {
				f.tick()
				adopted, created := f.openBuild()
				if adopted != name || created == nil {
					t.Fatalf("adopted %s (%v), want %s with created mark", adopted, created, name)
				}
				f.ports.finish(t, f.latest(), nil)
			}
			f.tick()
			if len(f.ports.builds()) != 1 {
				t.Fatalf("restart created another job before retry: %+v", f.ports.builds())
			}
			f.now = f.now.Add(time.Minute)
			f.tick()
			retry := f.latest()
			if retry.Attempt != 2 || retry.RunSequence != 1 || retry.Target != commitA || retry.Name == name {
				t.Fatalf("retry %+v, want attempt 2 of original run with a fresh name", retry)
			}
			f.ports.publish(t, retry)
			f.tick()
			if got := f.runState(name); got != "done" || len(f.ports.builds()) != 2 {
				t.Fatalf("uninterrupted/reset equivalence: state %q, %d builds; want done and 2 builds", got, len(f.ports.builds()))
			}
		})
	}
}

func TestC_R17NeverRecreatesAnOldUnsubmittedAttempt(t *testing.T) {
	for _, last := range []bool{false, true} {
		t.Run(fmt.Sprintf("last=%t", last), func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			if last {
				f.tick()
				waits := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
				for index, delay := range waits {
					f.ports.finish(t, f.latest(), nil)
					f.tick()
					f.now = f.now.Add(delay - time.Second)
					f.tick()
					if got := f.latest().Attempt; got != index+1 {
						t.Fatalf("attempt %d started before delay %v", got, delay)
					}
					f.now = f.now.Add(time.Second)
					if index == len(waits)-1 {
						break
					}
					f.tick()
				}
			}
			f.ports.stop = "before-create"
			if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
				t.Fatalf("expected stop before creation: %v", err)
			}
			name, _ := f.openBuild()
			f.now = f.now.Add(23 * time.Hour)
			f.restart()
			f.tick()
			if _, exists := f.ports.jobs[name]; exists {
				t.Fatalf("created stale attempt %s", name)
			}
			if last {
				if got := f.runState(name); got != "failed" || len(f.ports.failures) != 1 {
					t.Fatalf("last attempt state=%s alerts=%v", got, f.ports.failures)
				}
				f.repair()
				f.tick()
				if got := f.latest(); got.Attempt != 1 || got.RunSequence != 2 {
					t.Fatalf("repair did not start a new run: %+v", got)
				}
			} else {
				f.now = f.now.Add(time.Minute)
				f.tick()
				if got := f.latest(); got.Attempt != 2 || got.RunSequence != 1 {
					t.Fatalf("old attempt did not consume one retry: %+v", got)
				}
			}
		})
	}
}

func TestC_R4ChainsPushRepairAndRegionalFailure(t *testing.T) {
	f := setup(t)
	f.add(false, engineA, engineB)
	f.tick()
	initial := f.latestPair(commitA, 1)
	f.push(commitB)
	for _, job := range initial {
		f.ports.publish(t, job)
	}
	f.now = f.now.Add(30 * time.Second)
	f.tick()
	current := f.latestPair(commitB, 2)
	f.push(commitC)
	for _, job := range current {
		f.ports.publish(t, job)
	}
	f.ports.failWrites[1] = true
	f.tick()
	current = f.latestPair(commitC, 3)
	for _, job := range current {
		if got := f.ports.publish(t, job).Buckets[regions[0]].Result; got != "ok" {
			t.Fatalf("west did not publish: %s", got)
		}
	}
	f.tick()
	f.ports.failWrites[1] = false
	f.push(commitD)
	f.tick()
	// The push marks the chains due again, and nothing else (ruling 213 item 1): the open runs
	// keep their target, commit C, to their end, and the next runs fetch the tip, commit D.
	for _, job := range current {
		if got := f.runState(job.Name); got != "open" {
			t.Fatalf("run state = %s, want the open run kept", got)
		}
	}
	f.now = f.now.Add(time.Minute)
	f.tick()
	for _, job := range f.latestPair(commitC, 3) {
		if job.Attempt != 2 {
			t.Fatalf("the open run of commit C did not retry its own target: %+v", job)
		}
		f.ports.publish(t, job)
	}
	f.tick()
	for _, job := range f.latestPair(commitD, 4) {
		f.ports.publish(t, job)
	}
	f.tick()
	f.ports.failWrites[0] = true
	f.push(commitE)
	f.tick()
	for _, job := range f.latestPair(commitE, 5) {
		f.ports.publish(t, job)
	}
	f.tick()
	westParents := make(map[string]string)
	for _, job := range f.latestPair(commitE, 5) {
		state, err := f.ports.ReadState(f.ctx, Chain{ID: job.ChainID})
		requireOK(t, err)
		if state[0].Newest == nil || state[0].Newest.Commit != commitD ||
			state[1].Newest == nil || state[1].Newest.Commit != commitE {
			t.Fatalf("need a verified West parent and a newer Central-only generation: %+v", state)
		}
		westParents[job.ChainID] = state[0].Newest.Generation
	}
	f.ports.blind[1] = true
	f.ports.indexReadErrors[1] = errors.New("Central index read denied")
	f.push(commitF)
	// The open runs of commit E build E to the end of their retry budget while West refuses
	// writes and Central is unreadable; their end starts the runs that fetch the tip, commit F.
	for attempt := 2; attempt <= len(retryWait)+1; attempt++ {
		_ = f.scheduler().Tick(f.ctx) // settles the last attempt into its backoff
		f.now = f.now.Add(retryWait[attempt-2])
		_ = f.scheduler().Tick(f.ctx)
		for _, job := range f.latestPair(commitE, 5) {
			if job.Attempt != attempt {
				t.Fatalf("the open run of commit E did not retry its own target: %+v", job)
			}
			f.ports.publish(t, job)
		}
	}
	f.ports.failWrites[0] = false
	before := len(f.ports.builds())
	for range 2 {
		tickErr := f.scheduler().Tick(f.ctx)
		for _, job := range f.ports.builds()[before:] {
			result := f.ports.publish(t, job)
			if job.Target != commitF || job.RunSequence != 6 || job.Kind != KindUpdate ||
				job.Predecessor != westParents[job.ChainID] ||
				result.Parent != westParents[job.ChainID] || result.ParentBucket != regions[0] || result.Buckets[regions[0]].Result != "ok" {
				t.Errorf("West update did not publish the pushed commit from the verified West predecessor: job=%+v receipt=%+v", job, result)
			}
		}
		before = len(f.ports.builds())
		f.now = f.now.Add(TickInterval)
		if tickErr != nil {
			t.Logf("tick during Central outage: %v", tickErr)
		}
	}
	for chain := range westParents {
		west := f.ports.indexes[chain][0]
		if newest := west[len(west)-1]; newest.Commit != commitF || newest.RunSequence != 6 {
			t.Errorf("West did not list pushed commit %s at sequence 6 within two run windows with Central unreadable: chain=%s newest=%+v", commitF, chain, newest)
		}
	}
	if t.Failed() {
		return
	}
	f.ports.blind[1] = false
	f.restart()
	f.tick()
	f.now = f.now.Add(time.Minute)
	f.tick()
	for _, job := range f.latestPair(commitF, 6) {
		if job.Attempt != 2 {
			t.Fatalf("regional failure did not retry after restart: %+v", job)
		}
		if job.Engine.Hash == engineA {
			f.ports.finish(t, job, &Result{Outcome: "source"})
			continue
		}
		f.ports.publish(t, job)
	}
	f.tick()
	f.restart()
	f.now = f.now.Add(2 * time.Minute)
	f.tick()
	if got := f.latest(); got.Engine.Hash != engineA || got.Attempt != 3 || got.RunSequence != 6 {
		t.Fatalf("the successful engine should be idle while the failed engine retries: %+v", got)
	}
	f.ports.publish(t, f.latest())
	f.tick()
	for chain, indexes := range f.ports.indexes {
		for i, index := range indexes {
			if len(index) == 0 || index[len(index)-1].Commit != commitF {
				t.Fatalf("chain %s did not reach the newest commit in %s: %+v", chain, regions[i], index)
			}
		}
	}
	for chain, entries := range f.ports.indexes {
		f.ports.withdrawn[chain] = &[2][]string{{entries[0][len(entries[0])-1].Generation}, {entries[1][len(entries[1])-1].Generation}}
	}
	f.repair()
	f.tick()
	for _, job := range f.latestPair(commitF, 7) {
		if result := f.ports.publish(t, job); result.Parent == "" {
			t.Fatalf("repair did not use an older usable parent: %+v", result)
		}
	}
	f.tick()
	for _, entries := range f.ports.indexes {
		for _, bucket := range entries {
			f.ports.missing[bucket[len(bucket)-1].Generation] = true
		}
	}
	f.repair()
	f.tick()
	for _, job := range f.latestPair(commitF, 8) {
		result := f.ports.publish(t, job)
		if result.Parent == "" || result.Buckets[regions[0]].Result != "ok" || result.Buckets[regions[1]].Result != "ok" {
			t.Fatalf("repair did not replace missing objects: %+v", result)
		}
	}
}

func TestPushMarksOnlyTheExactDefaultBranch(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	// The repository ID names the source, so only the branch must match exactly; a push under
	// another name of the same ID is the renamed repository's and marks its chain (ruling 213
	// item 5; TestAPushUnderARenamedRepositorysNewNameMarksItsChains).
	for _, other := range []struct{ repo, branch string }{{testRepo, "MAIN"}, {"example/source-other", "Main"}} {
		count, err := f.admin.MarkDue(f.ctx, other.repo, other.branch, testRepositoryID)
		requireOK(t, err)
		if count != 0 {
			t.Fatalf("push for %+v marked %d chains", other, count)
		}
	}
	f.push(commitB) // the control: the exact branch marks the chain
}

func TestCodeGraphTenantsAndStableSourceKeys(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	before, err := f.admin.ListSources(f.ctx, false)
	requireOK(t, err)
	if err := f.admin.SetFault(f.ctx, testRepo, Fault{Kind: "invariant"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fault on production-only source returned %v", err)
	}
	f.add(true, engineA)
	requireOK(t, f.admin.SetFault(f.ctx, testRepo, Fault{Kind: "invariant"}))
	f.tick()
	builds := f.ports.builds()
	if len(builds) != 2 {
		t.Fatalf("two tenants and one engine hash should create two jobs, got %d", len(builds))
	}
	var testJob JobRequest
	for _, job := range builds {
		if job.Source.Test != job.Engine.Test || job.Source.Test != job.Test || (job.Fault.Kind != "") != job.Test || len(job.List.Sources) != 1 || job.List.Sources[0].Test != job.Test {
			t.Fatalf("job crosses tenants: %+v", job)
		}
		if job.Test {
			testJob = job
		}
		f.ports.publish(t, job)
	}
	f.tick()
	requireOK(t, f.admin.RemoveSource(f.ctx, testRepo, true))
	empty, err := f.admin.ListSources(f.ctx, true)
	requireOK(t, err)
	if empty.Revision != 2 || len(empty.Sources) != 0 {
		t.Fatalf("removed test source list = %+v", empty)
	}
	f.tick()
	if !slices.ContainsFunc(f.ports.created, func(j JobRequest) bool {
		return j.Kind == KindList && j.Test && j.List.Revision == 2 && len(j.List.Sources) == 0
	}) {
		t.Fatal("scheduler did not submit the new empty test list")
	}
	f.add(true)
	f.tick()
	if got := f.latest(); got.ChainID != testJob.ChainID || got.RunSequence != 2 || got.Fault.Kind != "" {
		t.Fatalf("reenrollment lost history or kept consumed fault: %+v", got)
	}
	after, err := f.admin.ListSources(f.ctx, false)
	requireOK(t, err)
	if after.Revision != before.Revision || !slices.Equal(before.Sources, after.Sources) {
		t.Fatalf("test writes changed production list: %v -> %v", before, after)
	}
	if _, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad probe returned %v", err)
	}
	name, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1")
	requireOK(t, err)
	f.tick()
	if !slices.ContainsFunc(f.ports.created, func(j JobRequest) bool {
		return j.Kind == KindFetchProbe && j.Test && j.ChainID == testJob.ChainID && j.Name == name && j.Worker == "worker-1" && j.ExpectedCluster == "pinned-cluster" && j.ComputeClass == "pinned-class" && j.Target == commitA
	}) {
		t.Fatal("scheduler did not send the pinned test probe to the job adapter")
	}
}

func TestNoResultReadErrorPreservesAttempt(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	f.tick()
	job := f.latest()
	f.ports.finish(t, job, nil)
	f.ports.blockingResult = true
	if err := f.scheduler().Tick(f.ctx); err == nil || !strings.Contains(err.Error(), "bucket result read did not finish") {
		t.Fatalf("finished owned Job did not surface the receipt read failure: %v", err)
	}
	if name, _ := f.openBuild(); name != job.Name {
		t.Fatal("unknown result settled the attempt")
	}
	f.ports.blockingResult = false
	f.tick()
	var outcome string
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome from codegraph_attempts where job_name = $1`, job.Name).Scan(&outcome))
	if outcome != "no result" {
		t.Fatalf("confirmed absence saved %q", outcome)
	}
}

func TestAllHeldOnlyCompletesTestRunsUntilDeadline(t *testing.T) {
	for _, test := range []bool{true, false} {
		t.Run(fmt.Sprintf("test=%t", test), func(t *testing.T) {
			f := setup(t)
			f.add(test, engineA)
			if test {
				requireOK(t, f.admin.SetFault(f.ctx, testRepo, Fault{Kind: "hold-publish-until", Seconds: 7200}))
			}
			deadline := f.now.Add(2 * time.Hour)
			f.tick()
			held := &Result{Buckets: map[string]BucketResult{regions[0]: {Result: "held"}, regions[1]: {Result: "held"}}}
			first := f.latest()
			f.ports.finish(t, first, held)
			f.tick()
			if !test {
				if got := f.runState(first.Name); got == "done" {
					t.Fatal("production all-held result counted as done")
				}
				retryAt := f.now.Add(time.Minute)
				f.now = retryAt
				f.tick()
				second := f.latest()
				if second.Attempt != 2 {
					t.Fatalf("production held outcome did not retry: %+v", second)
				}
				f.ports.finish(t, second, &Result{Outcome: "held"})
				f.tick()
				if got := f.runState(second.Name); got == "done" {
					t.Fatal("unrecognized whole-Job held outcome counted as done")
				}
				return
			}
			for i := 1; i <= 2; i++ {
				job := f.latest()
				if job.RunSequence != int64(i) || job.Fault.Until == nil || !job.Fault.Until.Equal(deadline) {
					t.Fatalf("run %d did not carry hold deadline: %+v", i, job)
				}
				if got := f.runState(job.Name); got != "done" {
					t.Fatalf("test hold ended in %q", got)
				}
				f.now = f.now.Add(time.Hour)
				f.repair()
				f.tick()
				if i < 2 {
					f.ports.finish(t, f.latest(), held)
					f.tick()
				}
			}
			job := f.latest()
			if job.RunSequence != 3 || job.Fault.Kind != "" {
				t.Fatalf("hold leaked past its deadline: %+v", job)
			}
			f.ports.publish(t, job)
			f.tick()
			if got := f.runState(job.Name); got != "done" {
				t.Fatalf("publication after hold ended in %q", got)
			}
		})
	}
}

func TestTestOnlySchedulerLeavesProductionStateUntouched(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	f.add(true, engineA)
	scheduler := NewTestOnly(f.db, f.ports, f.clock)
	requireOK(t, scheduler.Tick(f.ctx))
	requireOK(t, scheduler.Repair(f.ctx))
	if builds := f.ports.builds(); len(builds) != 1 || !builds[0].Test {
		t.Fatalf("test scheduler did not build only the test chain: %+v", builds)
	}
	for _, job := range f.ports.created {
		if !job.Test {
			t.Fatalf("test scheduler sent production Job %s", job.Name)
		}
	}
	var sequence int64
	requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains where not test`).Scan(&sequence))
	if sequence != 0 {
		t.Fatalf("test scheduler advanced production sequence to %d", sequence)
	}
	f.tick()
	if builds := f.ports.builds(); len(builds) != 2 || builds[1].Test || builds[1].RunSequence != 1 {
		t.Fatalf("ordinary scheduler did not recover untouched production work: %+v", builds)
	}
}

func TestChainFailureGaugeSurvivesRestartAndClearsOnSuccess(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	f.tick()
	f.ports.finish(t, f.latest(), &Result{Outcome: "engine-mismatch"})
	f.tick()
	f.ports.failureSnapshot = nil
	f.restart()
	f.tick()
	if got := f.ports.failureSnapshot; len(got) != 1 || got[0].Reason != "engine-mismatch" {
		t.Fatalf("fresh observer did not read persisted failure: %+v", got)
	}
	requireOK(t, f.admin.RetryEngine(f.ctx, engineA, false))
	f.tick()
	f.ports.publish(t, f.latest())
	f.tick()
	if got := f.ports.failureSnapshot; len(got) != 1 || got[0].Reason != "" {
		t.Fatalf("successful rebuild did not clear failure: %+v", got)
	}
}

func TestSeededIndexRaisesSequenceAboveAnUnusableEntry(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	var chainID string
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains`).Scan(&chainID))
	f.ports.indexes[chainID] = &[2][]Entry{
		{{Generation: "usable", Commit: commitB, RunSequence: 40}, {Generation: "missing", Commit: commitC, RunSequence: 42}},
		{},
	}
	f.ports.missing["missing"] = true
	f.tick()
	if got := f.latest(); got.Kind != KindUpdate || got.Predecessor != "usable" || got.RunSequence != 43 {
		t.Fatalf("new run did not advance past the unusable index entry: %+v", got)
	}
}

func TestSeededChainWaitsForBothBucketsBeforeAllocatingASequence(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	var chainID string
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains`).Scan(&chainID))
	f.ports.indexes[chainID] = &[2][]Entry{
		{{Generation: "west-parent", Commit: commitB, RunSequence: 40}},
		{{Generation: "central-missing", Commit: commitC, RunSequence: 42}},
	}
	f.ports.missing["central-missing"] = true
	f.ports.blind[1] = true
	if err := f.scheduler().Tick(f.ctx); err == nil || !strings.Contains(err.Error(), "regional index inventory incomplete") {
		t.Fatalf("unreadable index did not explain the initialization delay: %v", err)
	}
	var sequence int64
	requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains where chain_id = $1`, chainID).Scan(&sequence))
	if got := f.ports.builds(); len(got) != 0 || sequence != 0 {
		t.Fatalf("initial sequence was allocated with an unreadable bucket: sequence=%d jobs=%+v", sequence, got)
	}
	f.ports.blind[1] = false
	f.tick()
	if got := f.latest(); got.Kind != KindUpdate || got.Predecessor != "west-parent" || got.RunSequence != 43 {
		t.Fatalf("after both buckets became readable, got %+v; want update from west-parent at sequence 43", got)
	}
}

func TestNewChainInitializesIndexesBeforeAllocating(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.ports.indexMissing[1] = true
	f.tick()
	initKind := JobKind("initialize-index")
	jobs := jobsOf(f.ports, initKind, engineA)
	if len(jobs) != 1 || jobs[0].RunSequence != 0 || len(f.ports.builds()) != 0 {
		t.Fatalf("new chain did not queue only an unsequenced initialization Job: init=%+v builds=%+v", jobs, f.ports.builds())
	}
	job := jobs[0]
	f.ports.indexMissing[1] = false
	f.restart()
	f.tick()
	if len(f.ports.builds()) != 0 || len(jobsOf(f.ports, initKind, engineA)) != 1 {
		t.Fatal("the scheduler allocated a sequence or submitted a duplicate initializer while the owned Job was still running")
	}
	f.ports.finish(t, job, regionalSuccess())
	f.tick()
	if got := f.latest(); got.Kind != KindFull || got.RunSequence != 1 {
		t.Fatalf("after initialization, first build = %+v; want full at sequence 1", got)
	}
	var initialized string
	requireOK(t, f.db.QueryRow(f.ctx, `select coalesce(to_jsonb(c)->>'indexes_initialized_at', '') from codegraph_chains c where test`).Scan(&initialized))
	if initialized == "" {
		t.Fatal("first allocation left no durable index initialization fact")
	}
}

func TestInitializerSettlementPreventsReinitializationBeforeFirstAllocation(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.ports.indexMissing[1] = true
	f.tick()
	initializers := jobsOf(f.ports, KindInitializeIndex, engineA)
	if len(initializers) != 1 {
		t.Fatalf("want one initializer, got %+v", initializers)
	}
	f.ports.indexMissing[1] = false
	f.ports.finish(t, initializers[0], regionalSuccess())
	// The initializer settles in a timed pass, which starts no run; the Central index is lost
	// before the wake pass reads the indexes for the first allocation.
	requireOK(t, f.scheduler().ReconcileOwned(f.ctx, nil))
	f.ports.indexMissing[1] = true
	err := f.scheduler().Tick(f.ctx)
	if got := f.runState(initializers[0].Name); got != "done" {
		t.Fatalf("verified initializer did not settle: state=%s", got)
	}
	var sequence int64
	var initialized *time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence, indexes_initialized_at
		from codegraph_chains where test`).Scan(&sequence, &initialized))
	if got := len(jobsOf(f.ports, KindInitializeIndex, engineA)); initialized == nil || sequence != 0 || got != 1 || len(f.ports.builds()) != 0 {
		t.Fatalf("successful settlement left chain eligible for reinitialization: initialized=%v sequence=%d initializerJobs=%d", initialized, sequence, got)
	}
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "us-central1") {
		t.Fatalf("index loss after initializer settlement did not report UNKNOWN: %v", err)
	}
	f.ports.indexMissing[1] = false
	f.restart()
	f.now = f.now.Add(time.Minute)
	f.tick()
	if got := f.latest(); got.Kind != KindFull || got.RunSequence != 1 {
		t.Fatalf("restoration did not release the first allocation: %+v", got)
	}
	var recorded time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `select indexes_initialized_at from codegraph_chains where test`).Scan(&recorded))
	if !recorded.Equal(*initialized) {
		t.Fatalf("first allocation replaced the settlement time %v with %v", initialized, recorded)
	}
}

func TestInitializerProofStaysWithItsRepositoryPath(t *testing.T) {
	for _, name := range []string{"rename-before-settlement", "rename-after-settlement", "rename-back"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			f.ports.indexMissing[1] = true
			f.tick()
			initializers := jobsOf(f.ports, KindInitializeIndex, engineA)
			if len(initializers) != 1 {
				t.Fatalf("want one initializer, got %+v", initializers)
			}
			f.ports.indexMissing[1] = false
			f.ports.finish(t, initializers[0], regionalSuccess())
			if name != "rename-before-settlement" {
				requireOK(t, f.scheduler().ReconcileOwned(f.ctx, nil))
				f.ports.indexMissing[1] = true
				err := f.scheduler().Tick(f.ctx)
				if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || f.runState(initializers[0].Name) != "done" {
					t.Fatalf("settlement before rename did not leave a proven initializer with pending first allocation: %v", err)
				}
			}
			const renamed = "github.com/example/renamed"
			requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: renamed, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true}))
			f.ports.indexMissing[1] = true
			if name == "rename-back" {
				requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: testRepo, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true}))
				err := f.scheduler().Tick(f.ctx)
				if got := len(jobsOf(f.ports, KindInitializeIndex, engineA)); got != 1 {
					t.Fatalf("renaming back restarted initialized storage: initializerJobs=%d", got)
				}
				if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || len(f.ports.builds()) != 0 {
					t.Fatalf("renaming back did not wait for Central restoration: %v", err)
				}
				f.ports.indexMissing[1] = false
				f.tick()
				if got := f.latest(); got.Source.Repo != testRepo || got.RunSequence != 1 {
					t.Fatalf("restoring original storage did not release the first allocation: %+v", got)
				}
				return
			}
			err := f.scheduler().Tick(f.ctx)
			var initialized bool
			requireOK(t, f.db.QueryRow(f.ctx, `select indexes_initialized_at is not null from codegraph_chains where test`).Scan(&initialized))
			initializers = jobsOf(f.ports, KindInitializeIndex, engineA)
			if initialized || len(initializers) != 2 || initializers[1].Source.Repo != renamed || len(f.ports.builds()) != 0 {
				t.Fatalf("initializer proof crossed a repository rename: initialized=%t initializerJobs=%d error=%v", initialized, len(initializers), err)
			}
			requireOK(t, err)
			f.ports.indexMissing[1] = false
			f.ports.finish(t, initializers[1], regionalSuccess())
			f.tick()
			if got := f.latest(); got.Source.Repo != renamed || got.RunSequence != 1 {
				t.Fatalf("verified renamed indexes did not release the first allocation: %+v", got)
			}
		})
	}
}

func TestPendingInitializerReadbackSurvivesRenameBack(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.ports.indexMissing[1] = true
	f.tick()
	initializers := jobsOf(f.ports, KindInitializeIndex, engineA)
	if len(initializers) != 1 {
		t.Fatalf("want one initializer, got %+v", initializers)
	}
	original := initializers[0]
	f.ports.finish(t, original, &Result{Buckets: map[string]BucketResult{
		"us-west1":    {Result: "ok"},
		"us-central1": {Result: "unresolved", InitializerReportedOK: true},
	}})
	if err := f.scheduler().Tick(f.ctx); err == nil || !strings.Contains(err.Error(), "awaiting initializer index readback") {
		t.Fatalf("want the original attempt waiting for Central readback: %v", err)
	}
	delete(f.ports.jobs, original.Name)
	delete(f.ports.results, original.Name)
	renamed := original.Source
	renamed.Repo = "github.com/example/renamed"
	requireOK(t, f.admin.AddSource(f.ctx, renamed))
	requireOK(t, f.admin.RemoveSource(f.ctx, renamed.Repo, true))
	f.restart()
	f.tick()
	if state := f.runState(original.Name); state != "superseded" {
		t.Fatalf("renamed source retained old active initializer: state=%q", state)
	}
	requireOK(t, f.admin.AddSource(f.ctx, original.Source))
	f.restart()
	err := f.scheduler().Tick(f.ctx)
	var sequence int64
	requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains where test`).Scan(&sequence))
	if jobs := len(jobsOf(f.ports, KindInitializeIndex, engineA)); jobs != 1 || sequence != 0 {
		t.Fatalf("rename back forgot pending initialization proof: initializerJobs=%d sequence=%d error=%v", jobs, sequence, err)
	}
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "us-central1") {
		t.Fatalf("returning to a missing index did not report Central as unknown: %v", err)
	}
	f.ports.indexMissing[1] = false
	f.tick()
	if got := f.latest(); got.Kind != KindFull || got.RunSequence != 1 {
		t.Fatalf("restoration did not release the first allocation: %+v", got)
	}
}

func TestInitializerRecoversAReceiptAfterTheJobExpires(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.ports.indexMissing[1] = true
	f.tick()
	jobs := jobsOf(f.ports, KindInitializeIndex, engineA)
	if len(jobs) != 1 {
		t.Fatalf("want one initializer before restart, got %+v", jobs)
	}
	f.ports.indexMissing[1] = false
	f.ports.finish(t, jobs[0], regionalSuccess())
	delete(f.ports.jobs, jobs[0].Name)
	f.now = f.now.Add(25 * time.Hour)
	f.restart()
	f.tick()
	if builds := f.ports.builds(); len(builds) != 1 || builds[0].RunSequence != 1 ||
		len(jobsOf(f.ports, KindInitializeIndex, engineA)) != 1 {
		t.Fatalf("retained receipt did not release first allocation: %+v", builds)
	}
}

func TestFirstAllocationRefusesCentralIndexLossDuringSeedScan(t *testing.T) {
	for _, tc := range []struct {
		name string
		lose func(*fakePorts)
	}{
		{"missing", func(f *fakePorts) { f.indexMissing[1] = true }},
		{"unreadable", func(f *fakePorts) { f.blind[1] = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			const seed = "8c4476c4-c498-450e-ae26-900d2a755e5b"
			f.ports.seedReceipts[0] = map[string]string{"gs://test-west/seed-receipts/" + seed + ".json": seed}
			f.ports.retired[0] = []Entry{{Generation: seed, RunSequence: 41}}
			f.ports.duringSeedRead = func() { tc.lose(f.ports) }
			err := f.scheduler().Tick(f.ctx)
			var sequence int64
			var initialized bool
			requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence, indexes_initialized_at is not null
				from codegraph_chains where test`).Scan(&sequence, &initialized))
			if sequence != 0 || initialized || len(f.ports.builds()) != 0 || len(jobsOf(f.ports, KindInitializeIndex, engineA)) != 0 {
				t.Fatalf("Central index loss during seed scan allowed allocation: sequence=%d initialized=%t jobs=%+v",
					sequence, initialized, f.ports.builds())
			}
			if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "us-central1") {
				t.Fatalf("Central index loss during seed scan did not report UNKNOWN: %v", err)
			}
			f.ports.indexMissing[1], f.ports.blind[1] = false, false
			var chainID string
			requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains where test`).Scan(&chainID))
			const replacement = "c03ee8c9-3326-432b-8951-543fdcbfbf3b"
			f.ports.duringSeedRead = func() {
				f.ports.indexes[chainID] = &[2][]Entry{{}, {{Generation: replacement, Commit: commitB, RunSequence: 57}}}
			}
			f.tick()
			if got := f.ports.builds(); len(got) != 1 || got[0].RunSequence != 58 || got[0].Predecessor != replacement {
				t.Fatalf("after Central was restored, want the newly observed predecessor and sequence 58: %+v", got)
			}
		})
	}
}

func exhaustInitializer(t *testing.T) *fixture {
	t.Helper()
	f := setup(t)
	f.add(true, engineA)
	f.ports.indexMissing[1] = true
	f.tick()
	for attempt := 1; attempt <= len(retryWait)+1; attempt++ {
		jobs := jobsOf(f.ports, KindInitializeIndex, engineA)
		if len(jobs) != attempt || jobs[attempt-1].Attempt != attempt {
			t.Fatalf("initializer attempt %d: %+v", attempt, jobs)
		}
		f.ports.finish(t, jobs[attempt-1], nil)
		f.tick()
		if attempt <= len(retryWait) {
			f.now = f.now.Add(retryWait[attempt-1])
			f.tick()
		}
	}
	var open, failed int
	requireOK(t, f.db.QueryRow(f.ctx, `select count(*) filter (where state = 'open'), count(*) filter (where state = 'failed')
		from codegraph_runs where test and kind = 'initialize-index'`).Scan(&open, &failed))
	if open != 0 || failed != 1 || len(f.ports.builds()) != 0 {
		t.Fatalf("exhausted initializer did not fail cleanly: open=%d failed=%d", open, failed)
	}
	return f
}

func TestInitializerStopsAfterTheRetryBudgetAndRepairReadsTheIndexes(t *testing.T) {
	f := exhaustInitializer(t)
	f.repair()
	f.tick()
	if got := jobsOf(f.ports, KindInitializeIndex, engineA); len(got) != len(retryWait)+1 {
		t.Fatalf("repair restarted the initializer while Central was still missing: %+v", got)
	}
	f.ports.indexMissing[1] = false
	f.repair()
	f.tick()
	if builds := f.ports.builds(); len(builds) != 1 || builds[0].RunSequence != 1 {
		t.Fatalf("repair did not use the restored empty indexes: %+v", builds)
	}
}

func TestInitializerRepairsAlreadyCurrentIndexesAfterExhaustion(t *testing.T) {
	f := exhaustInitializer(t)
	f.ports.indexMissing[1] = false
	var chainID string
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains where test`).Scan(&chainID))
	restored := Entry{Generation: "8c4476c4-c498-450e-ae26-900d2a755e5b", Commit: f.ports.head, RunSequence: 17}
	f.ports.indexes[chainID] = &[2][]Entry{{restored}, {restored}}
	f.repair()
	f.tick()
	if builds := f.ports.builds(); len(builds) != 1 || builds[0].RunSequence != 18 ||
		builds[0].Target != restored.Commit || builds[0].Predecessor != restored.Generation {
		t.Fatalf("repair skipped already-current indexes after initializer exhaustion: %+v", builds)
	}
	var initialized bool
	requireOK(t, f.db.QueryRow(f.ctx, `select indexes_initialized_at is not null from codegraph_chains where test`).Scan(&initialized))
	if !initialized {
		t.Fatal("repair did not record initialization after verifying both restored indexes")
	}
}

func TestInitializerDoesNotRestartWhenRestoredIndexDisappears(t *testing.T) {
	for _, name := range []string{"after-repair", "after-unjoined-seed"} {
		t.Run(name, func(t *testing.T) {
			f := exhaustInitializer(t)
			f.ports.indexMissing[1] = false
			f.repair()
			if name == "after-unjoined-seed" {
				const seed = "8c4476c4-c498-450e-ae26-900d2a755e5b"
				f.ports.seedReceipts[1] = map[string]string{"gs://test-central/seed-receipts/" + seed + ".json": seed}
				err := f.scheduler().Tick(f.ctx)
				if err == nil || !strings.Contains(err.Error(), "seed-receipt-unjoined") {
					t.Fatalf("restored indexes did not report the unjoined Central receipt: %v", err)
				}
				f.ports.seedReceipts[1] = nil
			}
			f.ports.indexMissing[1] = true
			err := f.scheduler().Tick(f.ctx)
			var runs, attempts int
			requireOK(t, f.db.QueryRow(f.ctx, `select count(distinct r.run_id), count(a.run_id)
				from codegraph_runs r left join codegraph_attempts a using (run_id)
				where r.test and r.kind = 'initialize-index'`).Scan(&runs, &attempts))
			if runs != 1 || attempts != 5 {
				t.Fatalf("repair restarted the exhausted initializer after Central disappeared: runs=%d attempts=%d", runs, attempts)
			}
			var sequence int64
			var initialized bool
			requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence, indexes_initialized_at is not null
				from codegraph_chains where test`).Scan(&sequence, &initialized))
			if sequence != 0 || initialized || len(f.ports.builds()) != 0 {
				t.Fatalf("repair allocated a build with Central missing: sequence=%d initialized=%t", sequence, initialized)
			}
			if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "us-central1") {
				t.Fatalf("repair did not report the missing Central index: %v", err)
			}
			f.ports.indexMissing[1] = false
			f.tick()
			if got := f.ports.builds(); len(got) != 1 || got[0].RunSequence != 1 {
				t.Fatalf("restoring Central did not release the first allocation: %+v", got)
			}
		})
	}
}

func TestInitializedChainRefusesAMissingIndex(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	first := f.latest()
	f.ports.publish(t, first)
	f.tick()
	f.push(commitB)
	f.ports.indexMissing[1] = true
	err := f.scheduler().Tick(f.ctx)
	if buildCount := len(f.ports.builds()); buildCount != 1 {
		t.Fatalf("initialized chain allocated another build with an absent index: %d builds", buildCount)
	}
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "us-central1") {
		t.Fatalf("missing initialized Central index did not report UNKNOWN: %v", err)
	}
	if jobs := jobsOf(f.ports, JobKind("initialize-index"), engineA); len(jobs) != 0 {
		t.Fatalf("initialized chain queued a replacement empty index: %+v", jobs)
	}
}

func TestSeededChainWaitsForAnUnjoinedReceipt(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	var chainID string
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains where test`).Scan(&chainID))
	const seed = "8c4476c4-c498-450e-ae26-900d2a755e5b"
	receipt := "gs://test-west/seed-receipts/" + seed + ".json"
	f.ports.seedReceipts[0] = map[string]string{receipt: seed}
	f.ports.indexes[chainID] = &[2][]Entry{
		{{Generation: "west-parent", Commit: commitB, RunSequence: 40}},
		{},
	}
	f.ports.withdrawn[chainID] = &[2][]string{{seed}, {}}
	f.ports.blind[1] = true
	err := f.scheduler().Tick(f.ctx)
	if err == nil || !strings.Contains(err.Error(), "regional index inventory incomplete") || strings.Contains(err.Error(), "seed-receipt-unjoined") {
		t.Fatalf("incomplete index read gave the wrong diagnostic: %v", err)
	}
	if got := f.ports.failureSnapshot; len(got) != 1 || got[0].Reason != "" {
		t.Fatalf("incomplete index read diagnosed a missing join: %+v", got)
	}
	f.ports.blind[1] = false
	err = f.scheduler().Tick(f.ctx)
	var sequence int64
	requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains where chain_id = $1`, chainID).Scan(&sequence))
	if got := f.ports.builds(); len(got) != 0 || sequence != 0 {
		t.Fatalf("unjoined seed receipt allocated sequence %d and %d build Jobs", sequence, len(got))
	}
	if err == nil || !strings.Contains(err.Error(), "seed-receipt-unjoined") || !strings.Contains(err.Error(), receipt) {
		t.Fatalf("missing seed receipt join diagnostic for %s: %v", receipt, err)
	}
	if got := f.ports.failureSnapshot; len(got) != 1 || got[0].Reason != "seed-receipt-unjoined" {
		t.Fatalf("unjoined receipt did not mark the chain failing: %+v", got)
	}

	f.ports.retired[0] = []Entry{{Generation: seed, RunSequence: 51}}
	f.ports.retired[1] = []Entry{{Generation: seed, RunSequence: 52}}
	err = f.scheduler().Tick(f.ctx)
	if got := f.ports.builds(); len(got) != 0 {
		t.Fatalf("conflicting seed sequences allocated %d build Jobs", len(got))
	}
	if err == nil || !strings.Contains(err.Error(), "conflicting index sequences") || !strings.Contains(err.Error(), receipt) {
		t.Fatalf("missing seed sequence conflict diagnostic for %s: %v", receipt, err)
	}

	f.ports.retired[0] = []Entry{{Generation: seed, RunSequence: 52}}
	f.ports.duringSeedRead = func() { f.ports.retired[0] = nil }
	err = f.scheduler().Tick(f.ctx)
	if got := f.ports.builds(); len(got) != 0 {
		t.Fatalf("restored West index without its seed witness allocated %d build Jobs", len(got))
	}
	if err == nil || !strings.Contains(err.Error(), "seed-receipt-unjoined") || !strings.Contains(err.Error(), receipt) {
		t.Fatalf("restored West index did not report its missing seed witness: %v", err)
	}
	f.ports.retired[0] = []Entry{{Generation: seed, RunSequence: 52}}
	f.tick()
	if got := f.latest(); got.Kind != KindUpdate || got.Predecessor != "west-parent" || got.RunSequence != 53 {
		t.Fatalf("after the retired seed record arrived, got %+v; want update from west-parent at sequence 53", got)
	}
	if got := f.ports.failureSnapshot; len(got) != 1 || got[0].Reason != "" {
		t.Fatalf("verified receipt did not clear the chain failure: %+v", got)
	}
}
