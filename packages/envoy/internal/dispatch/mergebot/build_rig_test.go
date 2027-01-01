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

func (b *fakeBucket) replace(object string, data []byte) int64 {
	b.mu.Lock()
	b.objects[object] = nil
	b.mu.Unlock()
	return b.write(object, data)
}

func (b *fakeBucket) Read(_ context.Context, object string, generation, limit int64) (BuildObject, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reads = append(b.reads, object)
	gens := b.objects[object]
	if len(gens) == 0 {
		return BuildObject{}, false, nil
	}
	if generation == 0 {
		generation = slices.Max(slices.Collect(maps.Keys(gens)))
	}
	data, ok := gens[generation]
	if !ok {
		return BuildObject{}, false, nil
	}
	if int64(len(data)) > limit {
		return BuildObject{}, false, ErrBuildObjectTooLarge
	}
	return BuildObject{Data: data, Generation: generation}, true, nil
}

type memJournal struct {
	mu           sync.Mutex
	events       []BuildEvent
	readFail     bool
	afterAppend  func(BuildEvent)
	afterIntents func()
	afterEvents  func()
	refuseAppend func(BuildEvent) error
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
	after := j.afterAppend
	j.mu.Unlock()
	if after != nil {
		after(e)
	}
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
	after := j.afterEvents
	j.mu.Unlock()
	if after != nil {
		after()
	}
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
	listBlock     chan struct{}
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

func (w *fakeWatch) ListWatch(ctx context.Context, q BuildWatchQuery) (BuildWatchBatch, error) {
	w.mu.Lock()
	block := w.stream(q.Resource).listBlock
	w.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return BuildWatchBatch{}, ctx.Err()
		}
	}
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
"spec":{"template":{"metadata":{"labels":{"legion-remote-test/run":"legion-rt-template-run"}},"spec":{"initContainers":[{"name":"claim","env":[{"name":"RT_RUN","value":"legion-rt-template-run"},
{"name":"RT_CLAIM","value":"out/legion/legion-rt-template-run/one-shot-claim"}]}],
"containers":[{"name":"test","env":[{"name":"RT_REF","value":"ffffffffffffffffffffffffffffffffffffffff"},{"name":"RT_RUN","value":"legion-rt-template-run"},{"name":"RT_CMD","value":"x"},{"name":"RT_ONE_SHOT","value":"1"}]}]}}}}`)

var rigArmJob = json.RawMessage(strings.Replace(string(rigNativeJob), `,{"name":"RT_ONE_SHOT","value":"1"}`, "", 1))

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
			NativeJob: rigNativeJob, ArmJob: rigArmJob, Parts: 2}.WithDefaults(),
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
	objects        map[string][]byte
	upload         func(BuildPod, string) []byte
	manifest       func(*buildManifest)
	manifestBytes  func(buildManifest) []byte
	end            string
	afterPublish   func(r *buildRig, job string, m buildManifest)
	pods           []runPod
	claim          string
	workerToken    string
	workerCluster  string
	foreign        func(buildManifest) []byte
	message        func(string) string
	otherContainer bool
}

type runPod struct {
	name, owner                         string
	hidden, endHidden, fails, publishes bool
}

func rigPodProofEnv(pod BuildPod, workerUID string) []string {
	return []string{"PROOF_POD_NAME=" + pod.Name, "PROOF_POD_UID=" + pod.UID, "PROOF_JOB_UID=" + workerUID}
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
	workerToken := run.workerToken
	if workerToken == "" {
		workerToken = token
	}
	workerUID := "uid-worker-" + name
	worker, watched := r.tester.Workers[cluster].(*fakeWatch)
	if !watched {
		worker = newFakeWatch()
	}
	worker.send(BuildWatchJobs, BuildWatchObject{Token: workerToken, Job: &BuildJob{Name: jobName, UID: workerUID, Labels: map[string]string{rigLabel: workerToken}}}, false)
	pods := run.pods
	if len(pods) == 0 {
		pods = []runPod{{publishes: true}}
	}
	observed := make([]BuildPod, len(pods))
	var publisher BuildPod
	for i, pod := range pods {
		p := BuildPod{Name: pod.name, OwnerUID: pod.owner, Phase: "Running"}
		if p.Name == "" {
			p.Name = fmt.Sprintf("%s-pod-%d", name, i+1)
		}
		p.UID = "uid-" + p.Name
		if p.OwnerUID == "" {
			p.OwnerUID = workerUID
		}
		if pod.publishes {
			publisher = p
		}
		observed[i] = p
		if !pod.hidden {
			worker.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &p}, false)
		}
	}
	intent := r.jobEvent(name, BuildJobIntent)
	if claim := run.claim; claim != "-" && intent.Arch != BuildArchArm {
		if claim == "" {
			claim = publisher.Name
		}
		r.bkt.write(r.tester.Settings.object(name, "one-shot-claim"), []byte(claim+" 2026-12-25T12:00:00Z"))
	}
	m := buildManifest{Commit: r.s.SHA, TargetsSHA256: r.plan().TargetsSHA256,
		Pod: publisher.Name, PodUID: publisher.UID, JobUID: workerUID}
	if intent.Role == BuildRoleInventory {
		m.TargetsSHA256 = r.inventorySHA256(run.objects[BuildInventoryObject])
	}
	var data []byte
	if run.upload != nil {
		data = run.upload(publisher, workerUID)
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
	digest := sha256Hex(data)
	if run.foreign != nil {
		data = run.foreign(m)
	}
	r.bkt.write(r.tester.Settings.object(name, BuildManifestObject), data)
	if run.afterPublish != nil {
		run.afterPublish(r, name, m)
	}
	for i, pod := range pods {
		if pod.hidden || pod.endHidden || (!pod.publishes && !pod.fails) {
			continue
		}
		p := observed[i]
		if pod.fails {
			p.Phase = "Failed"
			p.Ended = []BuildContainerEnd{{Name: "test", ExitCode: 137}}
		} else {
			p.Phase = "Succeeded"
			message := "LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=" + digest + "\nLEGION_REMOTE_TEST_DISPATCHED=1\n"
			if run.otherContainer {
				p.Ended = append(p.Ended, BuildContainerEnd{Name: "sidecar", Message: message})
			}
			if run.message != nil {
				message = run.message(message)
			}
			p.Ended = append(p.Ended, BuildContainerEnd{Name: "test", Message: message})
		}
		worker.send(BuildWatchPods, BuildWatchObject{Token: token, Pod: &p}, false)
	}
}

func (r *buildRig) requireWorkerWitness(run string) {
	r.t.Helper()
	job := r.jobEvent(run, BuildJobWorker)
	end := r.jobEvent(run, BuildPodEnd)
	if job.Worker != rigWorker || job.Name != r.jobName(run) || job.UID != "uid-worker-"+run {
		r.t.Fatalf("worker copy of %s: %+v", run, job)
	}
	if end.Worker != rigWorker || end.Pod == nil || end.Pod.Name != run+"-pod-1" || end.Pod.UID != "uid-"+end.Pod.Name ||
		end.Pod.OwnerUID != job.UID || end.Pod.Phase != "Succeeded" || len(end.Pod.Ended) != 1 || end.Pod.Ended[0].Name != "test" ||
		!strings.Contains(end.Pod.Ended[0].Message, "LEGION_REMOTE_TEST_MANIFEST_SHA256=") {
		r.t.Fatalf("worker pod of %s: end %+v", run, end.Pod)
	}
}

func (r *buildRig) publishedEnd(run, phase string) BuildPod {
	r.t.Helper()
	object, found, err := r.bkt.Read(r.t.Context(), r.tester.Settings.object(run, BuildManifestObject), 0, maxBuildManifestBytes)
	if err != nil || !found {
		r.t.Fatalf("manifest of %s: present = %t, error = %v", run, found, err)
	}
	name := run + "-pod-1"
	return BuildPod{Name: name, UID: "uid-" + name, OwnerUID: "uid-worker-" + run, Phase: phase,
		Ended: []BuildContainerEnd{{Name: "test", Message: "LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=" + sha256Hex(object.Data) + "\n"}}}
}

func (r *buildRig) completeServiceJob(run string, objects map[string][]byte) {
	r.t.Helper()
	r.run(run, jobRun{objects: objects})
}

// inventory is the target inventory of r's plan: each listed target on the platform of the part
// the plan gives it, an Arm target on arm64 unless a Kata part runs it, each target dropped as
// incompatible on none, and each other dropped target, a manual target or a test suite, with no
// platform, as the inventory Job gives them.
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

// inventorySHA256 is the list digest that an inventory Job's manifest gives: that of the labels of
// the inventory the Job stores, or of r's inventory where it stores none that decodes.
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

// splitPlanObjects gives the plan Job every object of objects but the inventory, and the inventory
// Job the inventory alone, or nil where objects hold none.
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

// runPlan ends the run's planning with objects: the plan Job stores all of them but the inventory,
// which the inventory Job stores, and both complete.
func (r *buildRig) runPlan(objects map[string][]byte) {
	r.t.Helper()
	r.runPlanJob(jobRun{objects: objects})
}

// runPlanJob ends the run's plan Job with run, less the inventory among its objects, and then the
// run's inventory Job with that inventory, or with r's where run holds none.
func (r *buildRig) runPlanJob(run jobRun) {
	r.t.Helper()
	var inventory map[string][]byte
	if run.objects != nil {
		run.objects, inventory = splitPlanObjects(run.objects)
	}
	r.run(r.jobsOf(BuildRolePlan)[0], run)
	r.runInventory(jobRun{objects: inventory})
}

// planJobObjects is what r's plan Job stores: the plan alone.
func (r *buildRig) planJobObjects() map[string][]byte {
	return map[string][]byte{BuildPlanObject: mustJSON(r.plan())}
}

// runInventory ends the run's inventory Job with run, where run stores no objects with r's
// inventory.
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

// bepIdentityOn is bepIdentity of a Bazel command that tests on platform, or on Bazel's default
// platform where platform is empty.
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

func (r *buildRig) atReadAgain(read BuildRead) BuildRead {
	r.t.Helper()
	if read.State != BuildPending || read.ReadAgainAt.IsZero() {
		return read
	}
	r.now = read.ReadAgainAt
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

func TestBuildWaitsForTheSuccessfulReplacementPod(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	arm := r.armPart()
	parts := r.toParts(jobRun{})
	for i, part := range parts {
		run := jobRun{objects: r.partObjects(i+1, 0, nil)}
		if i+1 == arm {
			run.pods = []runPod{{fails: true}, {publishes: true, endHidden: true}}
		}
		r.run(part, run)
	}
	read := r.read()
	if want := r.now.Add(-time.Second).Add(r.tester.Settings.EndGrace); read.State != BuildPending || len(r.jr.kinds(BuildJobLost)) != 0 || !read.ReadAgainAt.Equal(want) {
		t.Fatalf("while the replacement's end is in flight: state %v, reason %q, read again at %v; want pending until %v", read.State, read.Reason, read.ReadAgainAt, want)
	}
	reads := r.mgr.managerReads()
	if read := r.read(); read.State != BuildPending || r.mgr.managerReads() != reads {
		t.Fatalf("a read with no change: state %v, %d manager reads; want pending and none", read.State, r.mgr.managerReads()-reads)
	}
	part := parts[arm-1]
	object, found, err := r.bkt.Read(t.Context(), r.tester.Settings.object(part, BuildManifestObject), 0, maxBuildManifestBytes)
	if err != nil || !found {
		t.Fatalf("replacement's manifest: present = %t, error = %v", found, err)
	}
	pod := BuildPod{Name: part + "-pod-2", UID: "uid-" + part + "-pod-2", OwnerUID: "uid-worker-" + part, Phase: "Succeeded",
		Ended: []BuildContainerEnd{{Name: "test", Message: "LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=" + sha256Hex(object.Data) + "\n"}}}
	r.workers.send(BuildWatchPods, BuildWatchObject{Token: r.token(part), Pod: &pod}, false)
	if read := r.read(); read.State != BuildPassed {
		t.Fatalf("after the replacement's end was saved: state %v, reason %q; want passed", read.State, read.Reason)
	}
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

// activeBuildParts counts the part Jobs of every run on the rig's manager that are created and
// not ended.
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

// withBuildCap gives the rig's tester remote execution with a cap of running part Jobs, as a new
// process's settings.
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
