package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
)

type fakeBuildJob struct {
	job      BuildJob
	workload BuildWorkload
	raw      json.RawMessage
}

type fakeManager struct {
	*fakeWatch
	mu               sync.Mutex
	jobs             map[string]*fakeBuildJob
	uids             int
	creates          []string
	deletes          []string
	reads            int
	noAnswer, refuse bool
	silent           bool
	beforeDelete     func()
	beforeWorkload   func()
	beforeGet        func()
	getError         error
}

func newFakeManager() *fakeManager {
	return &fakeManager{fakeWatch: newFakeWatch(), jobs: map[string]*fakeBuildJob{}}
}

// changed sends the Job's new version to the manager's watch.
func (m *fakeManager) changed(job BuildJob, deleted bool) {
	m.send(BuildWatchJobs, BuildWatchObject{Token: job.Labels[rigLabel], Job: &job}, deleted)
}

// remove deletes a Job as a person or another controller would, outside Dispatch.
func (m *fakeManager) remove(name string) {
	m.mu.Lock()
	j, ok := m.jobs[name]
	delete(m.jobs, name)
	m.mu.Unlock()
	if ok {
		m.changed(j.job, true)
	}
}

func (m *fakeManager) newUID() string { m.uids++; return fmt.Sprintf("uid-manager-%d", m.uids) }

func buildJobsAdmission(raw json.RawMessage) error {
	var job struct {
		Metadata struct {
			Name         string `json:"name"`
			GenerateName string `json:"generateName"`
		} `json:"metadata"`
		Spec struct {
			ActiveDeadlineSeconds *int64 `json:"activeDeadlineSeconds"`
			Template              struct {
				Spec struct {
					ActiveDeadlineSeconds *int64 `json:"activeDeadlineSeconds"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &job); err != nil {
		return err
	}
	if job.Metadata.Name != "" || job.Metadata.GenerateName == "" {
		return errors.New("build-jobs denied request: a build Job's name is the API server's: set metadata.generateName and no metadata.name")
	}
	own, pod := job.Spec.ActiveDeadlineSeconds, job.Spec.Template.Spec.ActiveDeadlineSeconds
	if own == nil || pod == nil || *pod > *own {
		return errors.New("build-jobs denied request: a build Job's pod template sets activeDeadlineSeconds no longer than the Job's own")
	}
	return nil
}

func (m *fakeManager) CreateJob(_ context.Context, raw json.RawMessage) (string, string, error) {
	m.mu.Lock()
	name, uid, err := m.createLocked(raw)
	job, created := m.jobs[name]
	silent := m.silent
	m.mu.Unlock()
	if created && !silent {
		m.changed(job.job, false)
	}
	if err != nil {
		return "", "", err
	}
	return name, uid, nil
}

func (m *fakeManager) createLocked(raw json.RawMessage) (string, string, error) {
	if err := buildJobsAdmission(raw); err != nil {
		return "", "", err
	}
	var job struct {
		Metadata struct {
			GenerateName string            `json:"generateName"`
			Labels       map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &job); err != nil {
		return "", "", err
	}
	if m.refuse {
		return "", "", errors.New("admission webhook refused the Job")
	}
	uid := m.newUID()
	name := fmt.Sprintf("%sx%04d", job.Metadata.GenerateName, m.uids)
	m.creates = append(m.creates, name)
	m.jobs[name] = &fakeBuildJob{job: BuildJob{Name: name, UID: uid, Labels: job.Metadata.Labels}, raw: raw}
	if m.noAnswer {
		return name, "", ErrBuildNoAnswer
	}
	return name, uid, nil
}

func (m *fakeManager) GetJob(_ context.Context, name string) (BuildJob, bool, error) {
	if m.beforeGet != nil {
		m.beforeGet()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	if m.getError != nil {
		return BuildJob{}, false, m.getError
	}
	j, ok := m.jobs[name]
	if !ok {
		return BuildJob{}, false, nil
	}
	return j.job, true, nil
}

func (m *fakeManager) ListJobs(_ context.Context, key, value string) ([]BuildJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	var out []BuildJob
	for _, name := range slices.Sorted(maps.Keys(m.jobs)) {
		if j := m.jobs[name]; j.job.Labels[key] == value {
			out = append(out, j.job)
		}
	}
	return out, nil
}

func (m *fakeManager) DeleteJob(_ context.Context, name, uid string) error {
	if m.beforeDelete != nil {
		m.beforeDelete()
	}
	m.mu.Lock()
	m.deletes = append(m.deletes, name+"/"+uid)
	j, ok := m.jobs[name]
	if !ok {
		m.mu.Unlock()
		return errors.New("NotFound")
	}
	if j.job.UID != uid {
		m.mu.Unlock()
		return fmt.Errorf("%w: UID in precondition: %s, UID in object meta: %s", ErrBuildPreconditionFailed, uid, j.job.UID)
	}
	delete(m.jobs, name)
	m.mu.Unlock()
	m.changed(j.job, true)
	return nil
}

func (m *fakeManager) Workload(_ context.Context, uid string) (BuildWorkload, bool, error) {
	if m.beforeWorkload != nil {
		m.beforeWorkload()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	for _, j := range m.jobs {
		if j.job.UID == uid {
			return j.workload, j.workload != (BuildWorkload{}), nil
		}
	}
	return BuildWorkload{}, false, nil
}

func (m *fakeManager) put(job BuildJob) {
	m.mu.Lock()
	m.jobs[job.Name] = &fakeBuildJob{job: job}
	m.mu.Unlock()
	m.changed(job, false)
}

func (m *fakeManager) edit(name string, f func(*fakeBuildJob)) {
	m.mu.Lock()
	j, ok := m.jobs[name]
	if ok {
		f(j)
	}
	m.mu.Unlock()
	if ok {
		m.changed(j.job, false)
	}
}

func (m *fakeManager) managerReads() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads
}

type fakeBucket struct {
	mu      sync.Mutex
	objects map[string]map[int64][]byte
	gen     int64
	reads   []string
	refusal error
	refused string
}

func newFakeBucket() *fakeBucket { return &fakeBucket{objects: map[string]map[int64][]byte{}} }

func (b *fakeBucket) write(object string, data []byte) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.gen++
	if b.objects[object] == nil {
		b.objects[object] = map[int64][]byte{}
	}
	b.objects[object][b.gen] = data
	return b.gen
}

func (b *fakeBucket) writeGeneration(object string, generation int64, data []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.objects[object] == nil {
		b.objects[object] = map[int64][]byte{}
	}
	b.objects[object][generation] = data
	b.gen = max(b.gen, generation)
}

func (b *fakeBucket) refuse(err error, suffix string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refusal, b.refused = err, suffix
}

func (b *fakeBucket) Read(_ context.Context, object string, generation, limit int64) ([]byte, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads = append(b.reads, object)
	if b.refusal != nil && strings.HasSuffix(object, b.refused) {
		return nil, false, b.refusal
	}
	gens := b.objects[object]
	if len(gens) == 0 {
		return nil, false, nil
	}
	if generation == 0 {
		generation = slices.Max(slices.Collect(maps.Keys(gens)))
	}
	data, ok := gens[generation]
	if !ok {
		return nil, false, nil
	}
	if int64(len(data)) > limit {
		return nil, false, ErrBuildObjectTooLarge
	}
	return data, true, nil
}

type memJournal struct {
	mu           sync.Mutex
	sendMu       sync.Mutex
	events       []BuildEvent
	readFail     bool
	afterIntents func()
	refuseAppend func(BuildEvent) error
	sendLimit    time.Duration
}

func (j *memJournal) TryBuildSend(ctx context.Context, send func(context.Context) error) (bool, error) {
	if !j.sendMu.TryLock() {
		return false, nil
	}
	defer j.sendMu.Unlock()
	j.mu.Lock()
	limit := j.sendLimit
	j.mu.Unlock()
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	return true, send(ctx)
}

func (j *memJournal) AppendBuildEvent(_ context.Context, e BuildEvent) error {
	j.mu.Lock()
	if j.refuseAppend != nil {
		if err := j.refuseAppend(e); err != nil {
			j.mu.Unlock()
			return err
		}
	}
	kept, err := journaled(e)
	if err != nil {
		j.mu.Unlock()
		return err
	}
	j.events = append(j.events, kept)
	j.mu.Unlock()
	return nil
}

func journaled(e BuildEvent) (BuildEvent, error) {
	payload, err := json.Marshal(e)
	if err != nil {
		return BuildEvent{}, err
	}
	var kept BuildEvent
	err = json.Unmarshal(payload, &kept)
	return kept, err
}

func (j *memJournal) BuildEvents(_ context.Context, repo string, staging uuid.UUID, push int) ([]BuildEvent, error) {
	j.mu.Lock()
	if j.readFail {
		j.mu.Unlock()
		return nil, errors.New("the journal's database is unreachable")
	}
	var out []BuildEvent
	for _, e := range j.events {
		if e.Repo == repo && e.Staging == staging && e.Push == push {
			out = append(out, e)
		}
	}
	j.mu.Unlock()
	return out, nil
}

func (j *memJournal) UnfinishedBuildIntents(context.Context) ([]BuildEvent, error) {
	j.mu.Lock()
	if j.readFail {
		j.mu.Unlock()
		return nil, errors.New("the journal's database is unreachable")
	}
	finished := map[string]bool{}
	for _, e := range j.events {
		if e.Kind == BuildResult {
			finished[buildRunKey(e.Repo, e.Staging, e.Push)] = true
		}
	}
	var out []BuildEvent
	for _, e := range j.events {
		if e.Kind == BuildJobIntent && !finished[buildRunKey(e.Repo, e.Staging, e.Push)] {
			out = append(out, e)
		}
	}
	after := j.afterIntents
	j.mu.Unlock()
	if after != nil {
		after()
	}
	return out, nil
}

type fakeWatchEvent struct {
	object  BuildWatchObject
	deleted bool
}

type fakeWatchStream struct {
	events        []fakeWatchEvent
	starts        []int
	ack           int
	lists         int
	listErrors    []error
	endEmpty      int
	lose          bool
	active        int
	expiresBefore int
	openErrors    []error
	replayBlock   chan struct{}
	hold          chan struct{}
	holdAt        int
	listAt        int
}

type fakeWatch struct {
	mu      sync.Mutex
	t       *testing.T
	changed chan struct{}
	streams map[string]*fakeWatchStream
}

func newFakeWatch() *fakeWatch {
	return &fakeWatch{changed: make(chan struct{}), streams: map[string]*fakeWatchStream{}}
}

func (w *fakeWatch) stream(resource string) *fakeWatchStream {
	if w.streams[resource] == nil {
		w.streams[resource] = &fakeWatchStream{}
	}
	return w.streams[resource]
}

func (w *fakeWatch) notify() {
	close(w.changed)
	w.changed = make(chan struct{})
}

func (w *fakeWatch) ListWatch(_ context.Context, q BuildWatchQuery) (BuildWatchBatch, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.stream(q.Resource)
	s.lists++
	w.notify()
	if len(s.listErrors) != 0 {
		err := s.listErrors[0]
		s.listErrors = s.listErrors[1:]
		return BuildWatchBatch{}, err
	}
	listed := len(s.events)
	if s.listAt > 0 {
		listed, s.listAt = s.listAt, 0
	}
	latest := map[string]BuildWatchObject{}
	for _, e := range s.events[:listed] {
		var uid string
		if e.object.Pod != nil {
			uid = e.object.Pod.UID
		} else {
			uid = e.object.Job.UID
		}
		if e.deleted {
			delete(latest, uid)
		} else {
			latest[uid] = e.object
		}
	}
	batch := BuildWatchBatch{Version: strconv.Itoa(listed), Snapshot: true}
	for _, uid := range slices.Sorted(maps.Keys(latest)) {
		batch.Objects = append(batch.Objects, latest[uid])
	}
	return batch, nil
}

func (w *fakeWatch) Watch(ctx context.Context, q BuildWatchQuery, version string, consume func(BuildWatchBatch) error) error {
	cursor, err := strconv.Atoi(version)
	if err != nil {
		return err
	}
	w.mu.Lock()
	s := w.stream(q.Resource)
	s.starts = append(s.starts, cursor)
	if len(s.openErrors) != 0 {
		err := s.openErrors[0]
		s.openErrors = s.openErrors[1:]
		w.notify()
		w.mu.Unlock()
		return err
	}
	if cursor < s.expiresBefore {
		w.notify()
		w.mu.Unlock()
		return ErrBuildWatchExpired
	}
	s.ack = max(s.ack, cursor)
	s.active++
	replay := s.replayBlock
	w.notify()
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		s.active--
		w.notify()
	}()
	if replay != nil {
		select {
		case <-replay:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for ctx.Err() == nil {
		w.mu.Lock()
		switch {
		case s.lose:
			s.lose = false
			w.mu.Unlock()
			return io.ErrUnexpectedEOF
		case s.endEmpty > 0:
			s.endEmpty--
			w.mu.Unlock()
			return nil
		}
		changed := w.changed
		if cursor >= len(s.events) {
			w.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-changed:
			}
			continue
		}
		if hold := s.hold; hold != nil && cursor == s.holdAt {
			w.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-hold:
			}
			w.mu.Lock()
			s.hold = nil
			w.mu.Unlock()
			continue
		}
		e := s.events[cursor]
		w.mu.Unlock()
		o := e.object
		o.Deleted = e.deleted
		if err := consume(BuildWatchBatch{Version: o.Version, Objects: []BuildWatchObject{o}}); err != nil {
			return err
		}
		cursor++
		w.mu.Lock()
		s.ack = max(s.ack, cursor)
		w.notify()
		w.mu.Unlock()
	}
	return ctx.Err()
}

func (w *fakeWatch) emit(resource string, o BuildWatchObject, deleted bool) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.stream(resource)
	version := len(s.events) + 1
	o.Version = strconv.Itoa(version)
	s.events = append(s.events, fakeWatchEvent{o, deleted})
	w.notify()
	return version
}

func (w *fakeWatch) send(resource string, o BuildWatchObject, deleted bool) {
	version := w.emit(resource, o, deleted)
	w.mu.Lock()
	t, open := w.t, w.stream(resource).active > 0
	w.mu.Unlock()
	if t != nil && open {
		w.await(t, resource, func(s *fakeWatchStream) bool { return s.ack >= version })
	}
}

func (w *fakeWatch) await(t *testing.T, resource string, done func(*fakeWatchStream) bool) {
	t.Helper()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for {
		w.mu.Lock()
		s := w.stream(resource)
		ok, changed := done(s), w.changed
		w.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-changed:
		case <-timeout.C:
			t.Fatalf("the %s watch did not reach the expected state", resource)
		}
	}
}

func (w *fakeWatch) streamState(resource string) fakeWatchStream {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := *w.stream(resource)
	s.starts = slices.Clone(s.starts)
	return s
}

func (j *memJournal) BuildJobEvents(_ context.Context, repo, job string) ([]BuildEvent, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.readFail {
		return nil, errors.New("the journal's database is unreachable")
	}
	key := job
	for _, e := range j.events {
		if e.Repo == repo && e.Kind == BuildJobCreated && e.Name == job {
			key = e.Job
			break
		}
	}
	var out []BuildEvent
	for _, e := range j.events {
		if e.Repo == repo && (e.Job == job || e.Job == key) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (j *memJournal) RecordBuildCause(_ context.Context, e BuildEvent) (Cause, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, recorded := range j.events {
		if recorded.Repo == e.Repo && recorded.Staging == e.Staging && recorded.Push == e.Push && recorded.Cause != nil {
			return *recorded.Cause, nil
		}
	}
	e.Kind = BuildEvidence
	kept, err := journaled(e)
	if err != nil {
		return Cause{}, err
	}
	j.events = append(j.events, kept)
	return *kept.Cause, nil
}

func (j *memJournal) kinds(kind string) []BuildEvent {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []BuildEvent
	for _, e := range j.events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

const rigLabel = "example.invalid/run-token"

var rigNativeJob = json.RawMessage(`{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"legion-rt-template-run","labels":{"legion-remote-test/run":"legion-rt-template-run"},
"annotations":{"theorem.dev/run":"legion-rt-template-run"}},
"spec":{"template":{"metadata":{"labels":{"legion-remote-test/run":"legion-rt-template-run"}},"spec":{"initContainers":[],
"containers":[{"name":"test","env":[{"name":"RT_REF","value":"ffffffffffffffffffffffffffffffffffffffff"},{"name":"RT_RUN","value":"legion-rt-template-run"},{"name":"RT_CMD","value":"x"}]}]}}}}`)

const (
	rigWorker       = "dispatch"
	rigSecondWorker = "second-worker"
)

type buildReportPublication struct {
	batch  BuildTargetReportBatch
	digest string
}

type buildRig struct {
	t          *testing.T
	tester     *BuildTester
	stopWatch  func()
	wakes      atomic.Int64
	mgr        *fakeManager
	workers    *fakeWatch
	second     *fakeWatch
	bkt        *fakeBucket
	jr         *memJournal
	s          Staging
	push       StagingPush
	now        time.Time
	targets    []buildTarget
	armTargets []string
	extraArch  string
	baseFiles  map[string]string

	publications []buildReportPublication
}

func newBuildRig(t *testing.T) *buildRig {
	t.Helper()
	id := uuid.MustParse("01940000-0000-7000-8000-000000000001")
	r := &buildRig{
		t: t, mgr: newFakeManager(), bkt: newFakeBucket(), jr: &memJournal{}, workers: newFakeWatch(), second: newFakeWatch(),
		s: Staging{Repo: "acme/widgets", ID: id, BaseSHA: strings.Repeat("b", 40), SHA: strings.Repeat("c", 40), Tester: TesterBuild,
			Members: []Member{{Number: 1, Head: strings.Repeat("1", 40)}, {Number: 2, Head: strings.Repeat("2", 40)}}},
		push:      StagingPush{N: 1, Ref: "automation/merge-bot-build/x/1"},
		now:       time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC),
		targets:   []buildTarget{{Label: "//a:a_test", Test: true}, {Label: "//b:b_test", Test: true}},
		baseFiles: map[string]string{"go.mod": strings.Repeat("d", 64)},
	}
	watchClock := clocktest.New(r.now)
	watchClock.MoveAtEachArm(t)
	r.tester = &BuildTester{
		Settings: BuildSettings{Namespace: "builds", TokenLabel: rigLabel, Bucket: "bucket", Prefix: "out/legion/",
			NativeJob: rigNativeJob, ArmJob: rigNativeJob, Parts: 2}.WithDefaults(),
		Manager: r.mgr, Workers: map[string]BuildWatchSource{rigWorker: r.workers, rigSecondWorker: r.second},
		Bucket: r.bkt, Journal: r.jr, Clock: watchClock,
		PublishTargetReports: r.publishTargetReports,
	}
	r.mgr.t, r.workers.t, r.second.t = t, t, t
	r.startWatch()
	t.Cleanup(func() { r.stopWatch() })
	return r
}

func (r *buildRig) startWatch() {
	r.t.Helper()
	r.runWatch()
	r.awaitWatches(1)
}

func (r *buildRig) runWatch() {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	tester := r.tester
	go func() {
		defer close(stopped)
		tester.Watch(ctx, func() { r.wakes.Add(1) })
	}()
	r.stopWatch = func() {
		cancel()
		<-stopped
	}
}

func (r *buildRig) awaitWatches(open int) {
	r.t.Helper()
	r.tester.Manager.(*fakeManager).await(r.t, BuildWatchJobs, func(s *fakeWatchStream) bool { return s.active == open })
	for _, source := range r.tester.Workers {
		for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
			source.(*fakeWatch).await(r.t, resource, func(s *fakeWatchStream) bool { return s.active == open })
		}
	}
}

func (r *buildRig) restart(edit func(*BuildTester)) {
	r.t.Helper()
	r.restartWithoutWaiting(edit)
	r.awaitWatches(1)
}

func (r *buildRig) restartWithoutWaiting(edit func(*BuildTester)) {
	r.stopWatch()
	old := r.tester
	r.tester = &BuildTester{Settings: old.Settings, Manager: old.Manager, Workers: old.Workers, Bucket: old.Bucket,
		Journal: old.Journal, Log: old.Log, Clock: old.Clock, PublishTargetReports: old.PublishTargetReports,
		MainRunsAt: old.MainRunsAt}
	if edit != nil {
		edit(r.tester)
	}
	r.runWatch()
}

func (r *buildRig) publishTargetReports(_ context.Context, repo, run, commit string, body []byte) error {
	var batch BuildTargetReportBatch
	if err := json.Unmarshal(body, &batch); err != nil {
		return fmt.Errorf("decode published target reports: %w", err)
	}
	wantRun := fmt.Sprintf("%s/%d", r.s.ID, r.push.N)
	if repo != r.s.Repo || run != wantRun || commit != r.s.SHA || batch.Run != run || batch.Commit != commit {
		return fmt.Errorf("published %s %s %s with body for %s %s; want %s %s %s", repo, run, commit, batch.Run, batch.Commit, r.s.Repo, wantRun, r.s.SHA)
	}
	if batch.Reports == nil || batch.Selection == nil || batch.Selection.Commit != commit || batch.Selection.Base != r.s.BaseSHA {
		return fmt.Errorf("published target reports with the wrong selection for %s: %+v", run, batch)
	}
	r.publications = append(r.publications, buildReportPublication{batch: batch, digest: sha256Hex(body)})
	return nil
}

// NewBuildLandingRigForTest lets the landing fixtures publish build-service results.
func NewBuildLandingRigForTest(t *testing.T, journal BuildJournal, options []string, labels ...string) (*BuildTester, func(Staging, *FailedTargetsFile)) {
	t.Helper()
	return newBuildLandingRig(t, journal, options, "", labels...)
}

func newBuildLandingRig(t *testing.T, journal BuildJournal, options []string, missingOutput string, labels ...string) (*BuildTester, func(Staging, *FailedTargetsFile)) {
	t.Helper()
	r := newBuildRig(t)
	r.tester.Journal = journal
	r.tester.Settings.BazelOptions = options
	r.targets = nil
	for _, label := range labels {
		r.targets = append(r.targets, buildTarget{Label: label, Test: true})
	}
	landingRigs.Store(r.tester, r)
	finish := func(s Staging, failed *FailedTargetsFile) {
		t.Helper()
		if s.Tester != TesterBuild || s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() {
			t.Fatalf("waiting staging = %+v; want a sent build staging with no verdict yet", s)
		}
		r.s, r.push = s, s.Pushes[0]
		r.now = time.Now().UTC()
		for i, name := range r.toParts(jobRun{}) {
			results := map[string]string{}
			if failed != nil {
				for _, target := range failed.Targets {
					if slices.Contains(r.plan().Parts[i].Targets, target.Label) {
						results[target.Label] = "failed"
					}
				}
			}
			exit := 0
			if len(results) != 0 {
				exit = 3
			}
			objects := r.partObjects(i+1, exit, results)
			delete(objects, missingOutput)
			if exit == 3 {
				objects[BuildFailedObject] = mustJSON(failed)
			}
			r.run(name, jobRun{objects: objects})
		}
	}
	return r.tester, finish
}

var landingRigs sync.Map

// RestartBuildTesterForTest replaces tester, which a landing fixture returned, with a new process's:
// the old one's watches stop, and the new one's start with nothing in memory.
func RestartBuildTesterForTest(t *testing.T, tester *BuildTester) *BuildTester {
	t.Helper()
	rig, ok := landingRigs.Load(tester)
	if !ok {
		t.Fatal("the tester is not one that a landing fixture returned")
	}
	r := rig.(*buildRig)
	r.restart(nil)
	landingRigs.Store(r.tester, r)
	return r.tester
}

// BuildWatchForTest gives how many run tokens the watch of tester, which a landing fixture
// returned, reads, and how many wakes it gave.
func BuildWatchForTest(t *testing.T, tester *BuildTester) (tokens int, wakes int64) {
	t.Helper()
	rig, ok := landingRigs.Load(tester)
	if !ok {
		t.Fatal("the tester is not one that a landing fixture returned")
	}
	tester.mu.Lock()
	defer tester.mu.Unlock()
	return len(tester.watched.tokens), rig.(*buildRig).wakes.Load()
}

// RemoveBuildJobsForTest deletes each Job on the manager of tester, which a landing fixture
// returned, as a person would.
func RemoveBuildJobsForTest(t *testing.T, tester *BuildTester) {
	t.Helper()
	m := tester.Manager.(*fakeManager)
	m.mu.Lock()
	names := slices.Sorted(maps.Keys(m.jobs))
	m.mu.Unlock()
	for _, name := range names {
		m.remove(name)
	}
}

func NewBuildLandingRigWithoutTestOutputForTest(t *testing.T, journal BuildJournal, label, output string) (*BuildTester, func(Staging, *FailedTargetsFile)) {
	t.Helper()
	return newBuildLandingRig(t, journal, nil, output, label)
}

func BuildPlanCheckoutForTest(t *testing.T, tester *BuildTester, name string) (ref, command string) {
	t.Helper()
	manager := tester.Manager.(*fakeManager)
	manager.mu.Lock()
	defer manager.mu.Unlock()
	recorded := manager.jobs[name]
	if recorded == nil {
		t.Fatalf("no captured manager request for %q", name)
	}
	var job map[string]any
	if err := json.Unmarshal(recorded.raw, &job); err != nil {
		t.Fatal(err)
	}
	container, err := testContainer(job)
	if err != nil {
		t.Fatal(err)
	}
	env, _ := container["env"].([]any)
	for _, e := range env {
		entry := e.(map[string]any)
		switch entry["name"] {
		case "RT_REF":
			ref, _ = entry["value"].(string)
		case "RT_CMD":
			command, _ = entry["value"].(string)
		}
	}
	return ref, command
}

func (r *buildRig) read() BuildRead {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	read, err := r.tester.Read(context.Background(), r.s, r.push, r.now)
	if err != nil {
		r.t.Fatalf("read: %v", err)
	}
	return read
}

func (r *buildRig) jobsOf(role string) []string {
	var names []string
	events, err := r.tester.Journal.BuildEvents(r.t.Context(), r.s.Repo, r.s.ID, r.push.N)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range events {
		if e.Kind == BuildJobIntent && e.Role == role {
			names = append(names, e.Job)
		}
	}
	return names
}

func (r *buildRig) jobName(run string) string {
	return r.jobEvent(run, BuildJobCreated).Name
}

func (r *buildRig) jobUID(run string) string {
	j, _, _ := r.mgr.GetJob(context.Background(), r.jobName(run))
	return j.UID
}

func (r *buildRig) token(run string) string {
	return r.jobEvent(run, BuildJobIntent).Token
}

func (r *buildRig) jobEvent(run, kind string) BuildEvent {
	r.t.Helper()
	var events []BuildEvent
	if r.tester.Journal == r.jr {
		events = r.jr.kinds(kind)
	} else {
		var err error
		events, err = r.tester.Journal.BuildEvents(r.t.Context(), r.s.Repo, r.s.ID, r.push.N)
		if err != nil {
			r.t.Fatal(err)
		}
	}
	for _, event := range events {
		if event.Kind == kind && event.Job == run {
			return event
		}
	}
	return BuildEvent{}
}

func (r *buildRig) plan() buildPlan {
	labels := make([]string, len(r.targets))
	for i, t := range r.targets {
		labels[i] = t.Label
	}
	p := buildPlan{Commit: r.s.SHA, Base: r.s.BaseSHA, BazelOptions: r.tester.Settings.BazelOptions,
		BaseFiles: r.baseFiles, TargetsSHA256: targetsSHA256(labels), Platforms: r.tester.Settings.platforms(),
		Targets: r.targets, Dropped: []buildDropped{{Label: "//m:manual_library", Reason: droppedManual}}}
	for i := 1; i <= r.tester.Settings.Parts; i++ {
		p.Parts = append(p.Parts, buildPlanPart{Part: i, Arch: "amd64", Targets: []string{}})
	}
	sorted := slices.Clone(labels)
	slices.Sort(sorted)
	n := 0
	for _, l := range sorted {
		if slices.Contains(r.armTargets, l) {
			continue
		}
		p.Parts[n%len(p.Parts)].Targets = append(p.Parts[n%len(p.Parts)].Targets, l)
		n++
	}
	if len(r.armTargets) > 0 {
		arm := slices.Clone(r.armTargets)
		slices.Sort(arm)
		arch := r.extraArch
		if arch == "" {
			arch = BuildArchArm
		}
		p.Parts = append(p.Parts, buildPlanPart{Part: len(p.Parts) + 1, Arch: arch, Targets: arm})
	}
	return p
}

func (r *buildRig) armPart() int {
	r.targets = append(r.targets, buildTarget{Label: "//r:arm_only_test", Test: true})
	r.armTargets = append(r.armTargets, "//r:arm_only_test")
	return r.tester.Settings.Parts + 1
}

type jobRun struct {
	objects       map[string][]byte
	upload        func() []byte
	manifest      func(*buildManifest)
	manifestBytes func(buildManifest) []byte
	end           string
	afterPublish  func(r *buildRig, job string, m buildManifest)
	pods          []runPod
	workerCluster string
}

type runPod struct {
	fails, succeeds bool
}

func (r *buildRig) admit(name string) {
	r.mgr.edit(r.jobName(name), func(j *fakeBuildJob) {
		j.workload = BuildWorkload{Admitted: true, AdmittedAt: r.now, Cluster: rigWorker}
	})
}

func (r *buildRig) run(name string, run jobRun) {
	r.t.Helper()
	r.publish(name, run)
	r.finishJob(name, run)
}

func (r *buildRig) finishJob(name string, run jobRun) {
	r.mgr.edit(r.jobName(name), func(j *fakeBuildJob) {
		switch {
		case run.end == "":
			if j.workload == (BuildWorkload{}) {
				cluster := run.workerCluster
				if cluster == "" {
					cluster = rigWorker
				}
				j.workload = BuildWorkload{Admitted: true, AdmittedAt: r.now, Cluster: cluster}
			}
			j.job.Complete, j.job.CompletedAt = true, r.now
		case strings.HasPrefix(run.end, "failed:"):
			j.job.Failed, j.job.FailedReason = true, strings.TrimPrefix(run.end, "failed:")
		default:
			r.t.Fatalf("unexpected terminal condition %q", run.end)
		}
	})
}

func (r *buildRig) publish(name string, run jobRun) {
	r.t.Helper()
	r.publishForJob(name, r.jobName(name), run)
}

func (r *buildRig) publishForJob(name, jobName string, run jobRun) {
	r.t.Helper()
	cluster := run.workerCluster
	if cluster == "" {
		cluster = rigWorker
	}
	token := r.token(name)
	workerUID := "uid-worker-" + name
	worker, watched := r.tester.Workers[cluster].(*fakeWatch)
	if !watched {
		worker = newFakeWatch()
	}
	worker.send(BuildWatchJobs, BuildWatchObject{Token: token, Job: &BuildJob{Name: jobName, UID: workerUID, Labels: map[string]string{rigLabel: token}}}, false)
	pods := run.pods
	if len(pods) == 0 {
		pods = []runPod{{succeeds: true}}
	}
	observed := make([]BuildPod, len(pods))
	for i := range pods {
		p := BuildPod{Name: fmt.Sprintf("%s-pod-%d", name, i+1), OwnerUID: workerUID, Phase: "Running"}
		p.UID = "uid-" + p.Name
		observed[i] = p
		worker.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &p}, false)
	}
	m := buildManifest{Commit: r.s.SHA, TargetsSHA256: r.plan().TargetsSHA256}
	if r.jobEvent(name, BuildJobIntent).Role == BuildRoleInventory {
		m.TargetsSHA256 = r.inventorySHA256(run.objects[BuildInventoryObject])
	}
	var data []byte
	if run.upload != nil {
		data = run.upload()
	} else {
		for _, objName := range slices.Sorted(maps.Keys(run.objects)) {
			obj := run.objects[objName]
			gen := r.bkt.write(r.tester.Settings.object(name, objName), obj)
			m.Objects = append(m.Objects, buildManifestObject{Name: objName, Generation: gen, Size: int64(len(obj)), SHA256: sha256Hex(obj)})
		}
		if run.manifest != nil {
			run.manifest(&m)
		}
		data = mustJSON(m)
		if run.manifestBytes != nil {
			data = run.manifestBytes(m)
		}
	}
	r.bkt.write(r.tester.Settings.object(name, BuildManifestObject), data)
	if run.afterPublish != nil {
		run.afterPublish(r, name, m)
	}
	for i, pod := range pods {
		if !pod.fails && !pod.succeeds {
			continue
		}
		p := observed[i]
		if pod.fails {
			p.Phase = "Failed"
			p.Ended = []BuildContainerEnd{{Name: "test", ExitCode: 137}}
		} else {
			p.Phase = "Succeeded"
			p.Ended = []BuildContainerEnd{{Name: "test", Message: rigTestEnd}}
		}
		worker.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &p}, false)
	}
}

// rigTestEnd is the termination message that the launcher gives a test container that exited 0.
const rigTestEnd = "LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_DISPATCHED=1\n"

func (r *buildRig) requireWorkerWitness(run string) {
	r.t.Helper()
	job := r.jobEvent(run, BuildJobWorker)
	end := r.jobEvent(run, BuildPodEnd)
	if job.Worker != rigWorker || job.Name != r.jobName(run) || job.UID != "uid-worker-"+run {
		r.t.Fatalf("worker copy of %s: %+v", run, job)
	}
	if end.Worker != rigWorker || end.Pod == nil || end.Pod.Name != run+"-pod-1" || end.Pod.UID != "uid-"+end.Pod.Name ||
		end.Pod.OwnerUID != job.UID || end.Pod.Phase != "Succeeded" || len(end.Pod.Ended) != 1 || end.Pod.Ended[0].Name != "test" ||
		end.Pod.Ended[0].Message != rigTestEnd {
		r.t.Fatalf("worker pod of %s: end %+v", run, end.Pod)
	}
}

func (r *buildRig) publishedEnd(run, phase string) BuildPod {
	name := run + "-pod-1"
	return BuildPod{Name: name, UID: "uid-" + name, OwnerUID: "uid-worker-" + run, Phase: phase,
		Ended: []BuildContainerEnd{{Name: "test", Message: rigTestEnd}}}
}

func (r *buildRig) completeServiceJob(run string, objects map[string][]byte) {
	r.t.Helper()
	r.run(run, jobRun{objects: objects})
}

func (r *buildRig) inventory() []buildTarget {
	p := r.plan()
	inventory := make([]buildTarget, 0, len(p.Targets)+len(p.Dropped))
	for _, target := range p.Targets {
		target.Platform = BuildArchNative
		if slices.Contains(r.armTargets, target.Label) && r.extraArch != BuildArchKata {
			target.Platform = BuildArchArm
		}
		inventory = append(inventory, target)
	}
	for _, target := range p.Dropped {
		platform := ""
		if target.Reason == droppedIncompatible {
			platform = buildPlatformNone
		}
		inventory = append(inventory, buildTarget{Label: target.Label, Platform: platform})
	}
	return inventory
}

func (r *buildRig) planObjects() map[string][]byte {
	return map[string][]byte{BuildPlanObject: mustJSON(r.plan()), BuildInventoryObject: mustJSON(r.inventory())}
}

func (r *buildRig) inventorySHA256(object []byte) string {
	inventory := r.inventory()
	var stored []buildTarget
	if object != nil && json.Unmarshal(object, &stored) == nil {
		inventory = stored
	}
	labels := make([]string, len(inventory))
	for i, target := range inventory {
		labels[i] = target.Label
	}
	return targetsSHA256(labels)
}

func splitPlanObjects(objects map[string][]byte) (plan, inventory map[string][]byte) {
	plan = map[string][]byte{}
	for name, object := range objects {
		if name == BuildInventoryObject {
			inventory = map[string][]byte{name: object}
		} else {
			plan[name] = object
		}
	}
	return plan, inventory
}

func (r *buildRig) runPlan(objects map[string][]byte) {
	r.t.Helper()
	r.runPlanJob(jobRun{objects: objects})
}

func (r *buildRig) runPlanJob(run jobRun) {
	r.t.Helper()
	var inventory map[string][]byte
	if run.objects != nil {
		run.objects, inventory = splitPlanObjects(run.objects)
	}
	r.run(r.jobsOf(BuildRolePlan)[0], run)
	r.runInventory(jobRun{objects: inventory})
}

func (r *buildRig) planJobObjects() map[string][]byte {
	return map[string][]byte{BuildPlanObject: mustJSON(r.plan())}
}

func (r *buildRig) runInventory(run jobRun) {
	r.t.Helper()
	if run.objects == nil && run.upload == nil {
		run.objects = map[string][]byte{BuildInventoryObject: mustJSON(r.inventory())}
	}
	r.run(r.jobsOf(BuildRoleInventory)[0], run)
}

func bepCompletion(label, config string, success bool) string {
	return fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q,"configuration":{"id":%q}}},"completed":{"success":%t}}`+"\n", label, config, success)
}

func bepBuildFailure(label, config, detail string) string {
	return fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q,"configuration":{"id":%q}}},"completed":{"failureDetail":%s}}`+"\n", label, config, detail)
}

func bepFailedAction(label, config string, exit int, detail string) string {
	return fmt.Sprintf(`{"id":{"actionCompleted":{"label":%q,"configuration":{"id":%q},"primaryOutput":"out"}},"action":{"exitCode":%d,"failureDetail":%s}}`+"\n", label, config, exit, detail)
}

func bepHaltedTest(label, config string) string {
	return fmt.Sprintf(`{"id":{"testSummary":{"label":%q,"configuration":{"id":%q}}},"testSummary":{"overallStatus":"TOOL_HALTED_BEFORE_TESTING"}}`+"\n", label, config)
}

func bepAttempt(label, config, status, output string) string {
	return fmt.Sprintf(`{"id":{"testResult":{"label":%q,"configuration":{"id":%q},"run":1,"shard":1,"attempt":1}},"testResult":{"status":%q,"testActionOutput":[{"name":"test.xml","uri":%q}]}}`+"\n",
		label, config, status, "file:///worker/bazel-out/"+output)
}

func bepSummary(label, config, status string) string {
	return fmt.Sprintf(`{"id":{"testSummary":{"label":%q,"configuration":{"id":%q}}},"testSummary":{"overallStatus":%q,"totalRunCount":1,"runCount":1,"shardCount":1,"attemptCount":1}}`+"\n",
		label, config, status)
}

func bepTwoConfigurations(label, output string) string {
	firstOutput := strings.TrimSuffix(output, "test.xml") + "test_attempts/attempt_1.xml"
	return bepCompletion(label, "a", true) + bepAttempt(label, "a", "FAILED", firstOutput) + bepSummary(label, "a", "FAILED") +
		bepCompletion(label, "b", true) + bepAttempt(label, "b", "PASSED", output) + bepSummary(label, "b", "PASSED")
}

const (
	passingRigCase      = `<testcase classname="fixture.WorkerTest" name="TestReportCase"/>`
	failingRigCase      = `<testcase classname="fixture.WorkerTest" name="TestReportCase"><failure message="widget never became ready"/></testcase>`
	twoConfigurationXML = `<testsuites><testsuite name="failed">` + failingRigCase +
		`</testsuite><testsuite name="passed">` + passingRigCase + `</testsuite></testsuites>`
)

func (r *buildRig) partObjects(i int, exit int, results map[string]string) map[string][]byte {
	p := r.plan()
	part := p.Parts[i-1]
	own := buildPart{Commit: r.s.SHA, Base: p.Base, BazelOptions: p.BazelOptions, BaseFiles: p.BaseFiles,
		TargetsSHA256: p.TargetsSHA256, Part: i, Arch: part.Arch, Share: part.Targets}
	objects := map[string][]byte{BuildPartObject: mustJSON(own)}
	tags := map[string][]string{}
	var bep strings.Builder
	if len(part.Targets) == 0 {
		exit = 4
	} else {
		bep.WriteString(bepIdentityOn(r.s.SHA, p.Base, p.Platforms.of(part.Arch)))
	}
	for _, label := range part.Targets {
		isTest := slices.ContainsFunc(r.targets, func(target buildTarget) bool { return target.Label == label && target.Test })
		if isTest {
			tags[label] = []string{}
		}
		result := results[label]
		const config = "k8"
		switch result {
		case "missing":
			continue
		case "build_failed":
			bep.WriteString(bepCompletion(label, config, false))
			continue
		case "aborted":
			fmt.Fprintf(&bep, `{"id":{"targetCompleted":{"label":%q,"configuration":{"id":%q}}},"aborted":{"reason":"SKIPPED"}}`+"\n", label, config)
			continue
		}
		bep.WriteString(bepCompletion(label, config, true))
		if !isTest {
			continue
		}
		pkg, name, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
		output := path.Join("testlogs", pkg, name, "test.xml")
		status, testCase := "PASSED", passingRigCase
		if result == "failed" {
			status, testCase = "FAILED", failingRigCase
		}
		bep.WriteString(bepAttempt(label, config, status, output))
		bep.WriteString(bepSummary(label, config, status))
		objects[output] = []byte(`<testsuite name="worker">` + testCase + `</testsuite>`)
	}
	if len(part.Targets) != 0 {
		bep.WriteString(bepEnd(exit))
	}
	objects[BuildBEPObject] = []byte(bep.String())
	objects[BuildExitObject] = []byte(fmt.Sprintf("%d 0\n", exit))
	objects[buildTargetTags] = mustJSON(tags)
	return objects
}

func bepIdentity(commit, base string) string {
	return bepIdentityOn(commit, base, "")
}

func bepIdentityOn(commit, base, platform string) string {
	options := fmt.Sprintf(`{"optionName":"repo_env","optionValue":%q}`, "LEGION_BASE_SHA="+base)
	if platform != "" {
		options = fmt.Sprintf(`{"optionName":"platforms","optionValue":%q},`, platform) + options
	}
	return fmt.Sprintf(`{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":%q}}}
{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[%s]}}]}}
`, commit, options)
}

func bepEnd(exit int) string {
	return fmt.Sprintf(`{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":%d}}}`+"\n"+`{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}`+"\n", exit)
}

func (r *buildRig) toParts(plan jobRun) []string {
	r.t.Helper()
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePlan)) != 1 || len(r.jobsOf(BuildRoleInventory)) != 1 {
		r.t.Fatalf("the first read made %d plan Jobs and %d inventory Jobs, state %v", len(r.jobsOf(BuildRolePlan)), len(r.jobsOf(BuildRoleInventory)), read.State)
	}
	if plan.objects == nil {
		plan.objects = r.planObjects()
	}
	var inventory map[string][]byte
	plan.objects, inventory = splitPlanObjects(plan.objects)
	r.run(r.jobsOf(BuildRolePlan)[0], plan)
	r.runInventory(jobRun{objects: inventory, workerCluster: plan.workerCluster})
	read := r.read()
	parts := r.jobsOf(BuildRolePart)
	if read.State != BuildPending || len(parts) != len(r.plan().Parts) {
		r.t.Fatalf("after the plan: state %v (%s), %d part Jobs", read.State, read.Reason, len(parts))
	}
	return parts
}

func (r *buildRig) partsRun(runs map[int]jobRun) BuildRead {
	r.t.Helper()
	parts := r.toParts(jobRun{})
	for i, name := range parts {
		run := runs[i+1]
		if run.objects == nil {
			run.objects = r.partObjects(i+1, 0, nil)
		}
		r.run(name, run)
	}
	return r.read()
}

func wantNoResult(t *testing.T, read BuildRead, reason string) {
	t.Helper()
	if read.State != BuildNoResult {
		t.Fatalf("state %v, reason %q; want no result", read.State, read.Reason)
	}
	if !strings.Contains(read.Reason, reason) {
		t.Fatalf("reason %q does not say %q", read.Reason, reason)
	}
}

func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

func TestBuildAdmissionBindsTheWorker(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, placement, reason string
		refused                 bool
	}{
		{name: "placement is not reported yet"},
		{name: "unknown worker", placement: "unconfigured", refused: true,
			reason: `is refused: the manager placed the Job on cluster "unconfigured", which is not one of the workers Dispatch reads (dispatch, second-worker)`},
		{name: "placement changed", placement: "other-worker", reason: "the manager Workload's admission changed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.admit(plan)
			if row.name == "placement changed" {
				r.read()
				r.runPlan(r.planObjects())
			}
			r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) { j.workload.Cluster = row.placement })
			read := r.read()
			if row.reason != "" {
				wantNoResult(t, read, row.reason)
				refused, lost, deleted := r.jr.kinds(BuildJobRefused), r.jr.kinds(BuildJobLost), r.jr.kinds(BuildJobDeleted)
				var names []string
				for _, e := range deleted {
					names = append(names, e.Name)
				}
				slices.Sort(names)
				want := []string{r.jobName(plan), r.jobName(r.jobsOf(BuildRoleInventory)[0])}
				slices.Sort(want)
				if row.refused && (len(refused) != 1 || len(lost) != 0 || !slices.Equal(names, want)) {
					t.Fatalf("a Job placed outside the workers: refusals %+v, losses %+v, deletes %+v; want one refusal, no loss and the run's plan and inventory Jobs deleted", refused, lost, deleted)
				}
			} else if read.State != BuildPending || len(r.jr.kinds(BuildJobAdmitted)) != 0 {
				t.Fatalf("Workload with no worker gave state %v and admission events %v", read.State, r.jr.kinds(BuildJobAdmitted))
			}
		})
	}
}

func activeBuildParts(r *buildRig) int {
	r.t.Helper()
	n := 0
	for _, e := range r.jr.kinds(BuildJobIntent) {
		if e.Role != BuildRolePart {
			continue
		}
		if j, found, err := r.mgr.GetJob(r.t.Context(), r.jobName(e.Job)); err != nil {
			r.t.Fatal(err)
		} else if found && !j.Complete && !j.Failed {
			n++
		}
	}
	return n
}

func withBuildCap(r *buildRig, parts, running int) {
	r.t.Helper()
	settings := r.tester.Settings
	settings.Parts = parts
	settings = withRemoteExecution(r.t, settings, running)
	if err := settings.Validate(); err != nil {
		r.t.Fatal(err)
	}
	r.restart(func(t *BuildTester) { t.Settings = settings })
}

// TestBuildRunsAtMostMaxRunningPartsAtOnce: with remote execution, a run of 4 native parts and an
// Arm part under a cap of 2 has at most 2 part Jobs created and not ended after each read, sends
// the rest in the plan's order as they end, and holds the same parts back across a restart.
func TestBuildRunsAtMostMaxRunningPartsAtOnce(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	withBuildCap(r, 4, 2)
	r.targets = append(r.targets, buildTarget{Label: "//c:c_test", Test: true}, buildTarget{Label: "//d:d_test", Test: true})
	arm := r.armPart()
	sent := func() []int {
		var parts []int
		for _, name := range r.jobsOf(BuildRolePart) {
			parts = append(parts, r.jobEvent(name, BuildJobIntent).Part)
		}
		return parts
	}
	read := func(want ...int) {
		t.Helper()
		if read := r.read(); read.State != BuildPending {
			t.Fatalf("state %v (%s), want pending", read.State, read.Reason)
		}
		if got := sent(); !slices.Equal(got, want) {
			t.Fatalf("the run sent parts %v, want %v", got, want)
		}
		if n := activeBuildParts(r); n > 2 {
			t.Fatalf("%d part Jobs are created and not ended, want at most 2", n)
		}
	}
	finish := func(part int) {
		t.Helper()
		for _, name := range r.jobsOf(BuildRolePart) {
			if r.jobEvent(name, BuildJobIntent).Part == part {
				r.run(name, jobRun{objects: r.partObjects(part, 0, nil)})
				return
			}
		}
		t.Fatalf("no Job of part %d", part)
	}
	read()
	r.runPlan(r.planObjects())
	read(1, 2)
	read(1, 2)
	r.restart(nil)
	read(1, 2)
	finish(1)
	r.restart(nil)
	read(1, 2, 3)
	finish(2)
	finish(3)
	read(1, 2, 3, 4, arm)
	finish(4)
	read(1, 2, 3, 4, arm)
	finish(arm)
	if read := r.read(); read.State != BuildPassed {
		t.Fatalf("after every part ended: state %v (%s), want passed", read.State, read.Reason)
	}
}

// TestBuildCapsThePartJobsOfEveryStagingTogether: the cap counts the tester's part Jobs of every
// run. A second staging's run, whose plan ends while the first run's parts fill the cap, sends no
// part until one of them ends, also across a restart, and then sends one part per freed slot.
// A plan Job takes no slot.
func TestBuildCapsThePartJobsOfEveryStagingTogether(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	withBuildCap(r, 2, 2)
	first, firstPush := r.s, r.push
	second := r.s
	second.ID = uuid.MustParse("01940000-0000-7000-8000-000000000002")
	secondPush := StagingPush{N: 1, Ref: "automation/merge-bot-build/y/1"}
	on := func(s Staging, push StagingPush) { r.s, r.push = s, push }
	read := func(s Staging, push StagingPush, parts int) BuildRead {
		t.Helper()
		on(s, push)
		read := r.read()
		if got := len(r.jobsOf(BuildRolePart)); got != parts {
			t.Fatalf("staging %s: %d part Jobs after the read (state %v, %s), want %d", s.ID, got, read.State, read.Reason, parts)
		}
		if n := activeBuildParts(r); n > 2 {
			t.Fatalf("%d part Jobs of the two stagings are created and not ended, want at most 2", n)
		}
		return read
	}
	runPlan := func(s Staging, push StagingPush) {
		t.Helper()
		on(s, push)
		r.runPlan(r.planObjects())
	}
	runPart := func(s Staging, push StagingPush, i int) {
		t.Helper()
		on(s, push)
		r.run(r.jobsOf(BuildRolePart)[i-1], jobRun{objects: r.partObjects(i, 0, nil)})
	}
	read(first, firstPush, 0)
	read(second, secondPush, 0)
	runPlan(first, firstPush)
	read(first, firstPush, 2)
	runPlan(second, secondPush)
	if got := read(second, secondPush, 0); got.State != BuildPending {
		t.Fatalf("a run held by the cap: state %v (%s), want pending", got.State, got.Reason)
	}
	read(second, secondPush, 0)
	runPart(first, firstPush, 1)
	read(second, secondPush, 1)
	r.restart(nil)
	read(second, secondPush, 1)
	read(first, firstPush, 2)
	runPart(first, firstPush, 2)
	if got := read(first, firstPush, 2); got.State != BuildPassed {
		t.Fatalf("the first run after its parts ended: state %v (%s), want passed", got.State, got.Reason)
	}
	read(second, secondPush, 2)
	runPart(second, secondPush, 1)
	runPart(second, secondPush, 2)
	if got := read(second, secondPush, 2); got.State != BuildPassed {
		t.Fatalf("the second run after its parts ended: state %v (%s), want passed", got.State, got.Reason)
	}
}

// TestBuildHeldRunIsLostOnlyAfterEndGraceOfRefusedReads: a run that the cap holds back reads its plan
// and its inventory again when a slot frees, here end_grace and more after its planning Jobs ended.
// A refused read of either there loses the run only end_grace after the first refused read of that
// Job's objects since their last good one. After one refused read the next read sends the part, and
// a bucket that never answers still loses the run, at that limit, also where it refuses only the
// inventory's objects and answers each read of the plan.
func TestBuildHeldRunIsLostOnlyAfterEndGraceOfRefusedReads(t *testing.T) {
	t.Parallel()
	refused := errors.New("the bucket refuses the read")
	for object, objectName := range map[string]string{"": "every_object", BuildPlanObject: "plan", BuildInventoryObject: "inventory",
		"-inventory/" + BuildManifestObject: "inventory_manifest"} {
		for _, answers := range []bool{true, false} {
			name := map[bool]string{true: "one_refused_read", false: "the_bucket_never_answers"}[answers]
			t.Run(objectName+"/"+name, func(t *testing.T) {
				t.Parallel()
				r := newBuildRig(t)
				withBuildCap(r, 2, 2)
				first, firstPush := r.s, r.push
				second := r.s
				second.ID = uuid.MustParse("01940000-0000-7000-8000-000000000002")
				secondPush := StagingPush{N: 1, Ref: "automation/merge-bot-build/y/1"}
				on := func(s Staging, push StagingPush) { r.s, r.push = s, push }
				r.read()
				on(second, secondPush)
				r.read()
				on(first, firstPush)
				r.runPlan(r.planObjects())
				r.read()
				on(second, secondPush)
				r.runPlan(r.planObjects())
				if got := r.read(); got.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 0 {
					t.Fatalf("setup: the second run is not held: state %v (%s), %d parts", got.State, got.Reason, len(r.jobsOf(BuildRolePart)))
				}
				r.now = r.now.Add(r.tester.Settings.EndGrace + 5*time.Minute)
				on(first, firstPush)
				r.run(r.jobsOf(BuildRolePart)[0], jobRun{objects: r.partObjects(1, 0, nil)})
				on(second, secondPush)
				r.bkt.refuse(refused, object)
				refusedAt := r.now
				limit := refusedAt.Add(r.tester.Settings.EndGrace)
				for _, at := range []time.Time{refusedAt, limit.Add(-time.Second)} {
					if read, err := r.tester.Read(t.Context(), second, secondPush, at); !errors.Is(err, refused) {
						t.Fatalf("a read of the held run's planning objects at %v: state %v (%s), err %v; want the bucket's refusal before %v", at, read.State, read.Reason, err, limit)
					}
					if lost := r.jr.kinds(BuildJobLost); len(lost) != 0 {
						t.Fatalf("a refused read at %v lost the held run: %+v", at, lost)
					}
					if answers {
						break
					}
				}
				if answers {
					r.bkt.refuse(nil, "")
					if read, err := r.tester.Read(t.Context(), second, secondPush, refusedAt.Add(time.Minute)); err != nil || read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 1 {
						t.Fatalf("the read after one refused read: state %v (%s), err %v, %d parts; want the held part sent", read.State, read.Reason, err, len(r.jobsOf(BuildRolePart)))
					}
					return
				}
				read, err := r.tester.Read(t.Context(), second, secondPush, limit)
				if err != nil {
					t.Fatalf("read at the limit %v: %v", limit, err)
				}
				wantNoResult(t, read, refused.Error())
				if lost := r.jr.kinds(BuildJobLost); len(lost) != 1 || !strings.Contains(lost[0].Reason, refused.Error()) {
					t.Fatalf("lost events = %+v; want one that gives the bucket's refusal", lost)
				}
			})
		}
	}
}

func anotherBuildProcess(t *BuildTester) *BuildTester {
	return &BuildTester{Settings: t.Settings, Manager: t.Manager, Workers: t.Workers, Bucket: t.Bucket,
		Journal: t.Journal, Log: t.Log, Clock: t.Clock, PublishTargetReports: t.PublishTargetReports, MainRunsAt: t.MainRunsAt}
}

type meetingManager struct {
	BuildManager
	mu     sync.Mutex
	counts int
	both   chan struct{}
}

func (m *meetingManager) ListWatch(ctx context.Context, q BuildWatchQuery) (BuildWatchBatch, error) {
	listed, err := m.BuildManager.ListWatch(ctx, q)
	m.mu.Lock()
	if m.counts++; m.counts == 2 {
		close(m.both)
	}
	m.mu.Unlock()
	select {
	case <-m.both:
	case <-time.After(time.Second):
	case <-ctx.Done():
	}
	return listed, err
}

// TestBuildTwoProcessesKeepOneCap: two runs whose plans ended read at the same time under
// max_running_parts 2, in one process and in two processes that share the journal and the
// manager. Each count of the running part Jobs waits for the other count for up to a second. The
// two runs together create at most 2 part Jobs either way.
func TestBuildTwoProcessesKeepOneCap(t *testing.T) {
	t.Parallel()
	for _, processes := range []int{1, 2} {
		t.Run(map[int]string{1: "one_process", 2: "two_processes"}[processes], func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			withBuildCap(r, 2, 2)
			second := r.s
			second.ID = uuid.MustParse("01940000-0000-7000-8000-000000000002")
			runs := []struct {
				s    Staging
				push StagingPush
			}{{r.s, r.push}, {second, StagingPush{N: 1, Ref: "automation/merge-bot-build/y/1"}}}
			for _, run := range runs {
				r.s, r.push = run.s, run.push
				r.read()
				r.runPlan(r.planObjects())
			}
			testers := []*BuildTester{anotherBuildProcess(r.tester)}
			testers[0].Manager = &meetingManager{BuildManager: r.tester.Manager, both: make(chan struct{})}
			testers = append(testers, testers[0])
			if processes == 2 {
				testers[1] = anotherBuildProcess(testers[0])
			}
			at := r.now.Add(time.Second)
			var wg sync.WaitGroup
			for i, run := range runs {
				wg.Go(func() {
					if read, err := testers[i].Read(t.Context(), run.s, run.push, at); err != nil || read.State != BuildPending {
						t.Errorf("run %d: state %v (%s), err %v; want pending", i+1, read.State, read.Reason, err)
					}
				})
			}
			wg.Wait()
			total := 0
			for _, run := range runs {
				r.s, r.push = run.s, run.push
				total += len(r.jobsOf(BuildRolePart))
			}
			if total > 2 {
				t.Fatalf("%d part Jobs of the two runs, want at most 2 under max_running_parts 2", total)
			}
			if n := activeBuildParts(r); n != total {
				t.Fatalf("%d part Jobs run on the manager, want the %d that the journal holds", n, total)
			}
		})
	}
}

type slowPlanBucket struct {
	BuildBucket
	once   sync.Once
	during func()
}

func (b *slowPlanBucket) Read(ctx context.Context, object string, generation, limit int64) ([]byte, bool, error) {
	b.once.Do(b.during)
	return b.BuildBucket.Read(ctx, object, generation, limit)
}

// TestBuildSendsNoPartForARunDecidedDuringItsPlanRead: under max_running_parts 1, one process reads
// the plan of a run whose first part ended. While that read waits, another process loses the run
// and records its result. The read then answers well, and the first process creates no part Job
// for the run that has its result.
func TestBuildSendsNoPartForARunDecidedDuringItsPlanRead(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	withBuildCap(r, 2, 1)
	r.read()
	r.runPlan(r.planObjects())
	r.read()
	parts := r.jobsOf(BuildRolePart)
	if len(parts) != 1 {
		t.Fatalf("setup: %d parts sent under a cap of 1", len(parts))
	}
	r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil)})
	slow, other := anotherBuildProcess(r.tester), anotherBuildProcess(r.tester)
	at := r.now.Add(time.Second)
	var decided BuildRead
	slow.Bucket = &slowPlanBucket{BuildBucket: r.tester.Bucket, during: func() {
		if err := other.append(t.Context(), r.s, r.push.N, BuildEvent{Kind: BuildJobLost, Job: parts[0], Reason: "the other process saw the Job lost", At: at}); err != nil {
			t.Error(err)
			return
		}
		for range 5 {
			read, err := other.Read(t.Context(), r.s, r.push, at.Add(StagingInterval))
			if err != nil {
				t.Errorf("the other process's read: %v", err)
				return
			}
			if decided = read; read.State != BuildPending {
				break
			}
		}
		if err := other.recordBuildResult(t.Context(), r.s, r.push.N, decided.forDecision(), at.Add(StagingInterval), false); err != nil {
			t.Errorf("the other process's record: %v", err)
		}
	}}
	read, err := slow.Read(t.Context(), r.s, r.push, at)
	if err != nil {
		t.Fatalf("the slow process's read: %v", err)
	}
	if decided.State != BuildNoResult {
		t.Fatalf("setup: the other process decided %v (%s), want no result", decided.State, decided.Reason)
	}
	if late := slices.DeleteFunc(r.jobsOf(BuildRolePart), func(n string) bool { return slices.Contains(parts, n) }); len(late) != 0 {
		t.Fatalf("the slow process (state %v, moved %v) created part Jobs %v for a run that has its result", read.State, read.Moved, late)
	}
	if next, err := slow.Read(t.Context(), r.s, r.push, at.Add(StagingInterval)); err != nil || next.State != BuildNoResult || !next.Replayed {
		t.Fatalf("the slow process's next read: state %v (%s), replayed %v, err %v; want the recorded result", next.State, next.Reason, next.Replayed, err)
	}
}

// TestBuildSendStartsNoCreateInItsLastMinute: one create of a Job can take BuildManagerCallLimit,
// so a send with less time than that left starts no create, and no create runs past the send's
// limit. The run then holds no part for the cap and reads again, and the next send, with its whole
// limit ahead of it, creates the parts.
func TestBuildSendStartsNoCreateInItsLastMinute(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	withBuildCap(r, 2, 2)
	r.read()
	r.runPlan(r.planObjects())
	setLimit := func(limit time.Duration) {
		r.jr.mu.Lock()
		r.jr.sendLimit = limit
		r.jr.mu.Unlock()
	}
	setLimit(BuildManagerCallLimit - time.Second)
	read := r.read()
	if parts, held := r.jobsOf(BuildRolePart), r.jr.kinds(BuildPartsHeld); len(parts) != 0 || !read.Moved || len(held) != 0 {
		t.Fatalf("a send with %s left: part Jobs %v, moved %t, parts_held %+v; want no create, a read again and no hold", BuildManagerCallLimit-time.Second, parts, read.Moved, held)
	}
	setLimit(0)
	r.read()
	if parts := r.jobsOf(BuildRolePart); len(parts) != 2 {
		t.Fatalf("the next send with its whole limit: %d part Jobs, want 2", len(parts))
	}
}

// TestBuildHeldRunKeepsNoRefusalThatAnotherProcessReadPast: refused reads of a held run's plan
// lose the run end_grace after the first refused read since the last good read of any process.
// One process's read is refused; another process then reads the plan well while the cap is full;
// the first process's next refused read, end_grace after its first, starts a new count and loses
// nothing. A refused read end_grace after that one loses the run.
func TestBuildHeldRunKeepsNoRefusalThatAnotherProcessReadPast(t *testing.T) {
	t.Parallel()
	refused := errors.New("the bucket refuses the read")
	r := newBuildRig(t)
	withBuildCap(r, 2, 2)
	first, firstPush := r.s, r.push
	second := r.s
	second.ID = uuid.MustParse("01940000-0000-7000-8000-000000000002")
	secondPush := StagingPush{N: 1, Ref: "automation/merge-bot-build/y/1"}
	on := func(s Staging, push StagingPush) { r.s, r.push = s, push }
	r.read()
	on(second, secondPush)
	r.read()
	on(first, firstPush)
	r.runPlan(r.planObjects())
	r.read()
	on(second, secondPush)
	r.runPlan(r.planObjects())
	if got := r.read(); got.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 0 {
		t.Fatalf("setup: the second run is not held: state %v (%s), %d parts", got.State, got.Reason, len(r.jobsOf(BuildRolePart)))
	}
	refusing, answering := anotherBuildProcess(r.tester), anotherBuildProcess(r.tester)
	refusedAt := r.now.Add(r.tester.Settings.EndGrace + 5*time.Minute)
	r.bkt.refuse(refused, "")
	if read, err := refusing.Read(t.Context(), second, secondPush, refusedAt); !errors.Is(err, refused) {
		t.Fatalf("the first refused read: state %v (%s), err %v; want the bucket's refusal", read.State, read.Reason, err)
	}
	r.bkt.refuse(nil, "")
	if read, err := answering.Read(t.Context(), second, secondPush, refusedAt.Add(time.Minute)); err != nil || read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 0 {
		t.Fatalf("the other process's good read while the cap is full: state %v (%s), err %v, %d parts; want pending and no part", read.State, read.Reason, err, len(r.jobsOf(BuildRolePart)))
	}
	r.bkt.refuse(refused, "")
	again := refusedAt.Add(r.tester.Settings.EndGrace + time.Minute)
	if read, err := refusing.Read(t.Context(), second, secondPush, again); !errors.Is(err, refused) || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("a refused read end_grace after the first, with another process's good read between them: state %v (%s), err %v, losses %+v; want the refusal and no loss",
			read.State, read.Reason, err, r.jr.kinds(BuildJobLost))
	}
	read, err := refusing.Read(t.Context(), second, secondPush, again.Add(r.tester.Settings.EndGrace))
	if err != nil {
		t.Fatalf("a refused read end_grace after the new first one: %v", err)
	}
	wantNoResult(t, read, refused.Error())
}
