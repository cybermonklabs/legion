package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/logtest"
)

type fakeBuildJob struct {
	job      BuildJob
	workload BuildWorkload
	raw      json.RawMessage
}

type fakeManager struct {
	mu               sync.Mutex
	jobs             map[string]*fakeBuildJob
	uids             int
	creates          []string
	deletes          []string
	noAnswer, refuse bool
	beforeDelete     func()
	beforeWorkload   func()
	getError         error
}

func newFakeManager() *fakeManager { return &fakeManager{jobs: map[string]*fakeBuildJob{}} }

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
	defer m.mu.Unlock()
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
		return "", "", ErrBuildNoAnswer
	}
	return name, uid, nil
}

func (m *fakeManager) GetJob(_ context.Context, name string) (BuildJob, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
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
	defer m.mu.Unlock()
	m.deletes = append(m.deletes, name+"/"+uid)
	j, ok := m.jobs[name]
	if !ok {
		return errors.New("NotFound")
	}
	if j.job.UID != uid {
		return fmt.Errorf("%w: UID in precondition: %s, UID in object meta: %s", ErrBuildPreconditionFailed, uid, j.job.UID)
	}
	delete(m.jobs, name)
	return nil
}

func (m *fakeManager) Workload(_ context.Context, uid string) (BuildWorkload, bool, error) {
	if m.beforeWorkload != nil {
		m.beforeWorkload()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.job.UID == uid {
			return j.workload, j.workload != (BuildWorkload{}), nil
		}
	}
	return BuildWorkload{}, false, nil
}

func (m *fakeManager) put(job BuildJob) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[job.Name] = &fakeBuildJob{job: job}
}

func (m *fakeManager) edit(name string, f func(*fakeBuildJob)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j, ok := m.jobs[name]; ok {
		f(j)
	}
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
	mu       sync.Mutex
	events   []BuildEvent
	readFail bool
}

func (j *memJournal) AppendBuildEvent(_ context.Context, e BuildEvent) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, e)
	return nil
}

func (j *memJournal) BuildEvents(_ context.Context, repo string, staging uuid.UUID, push int) ([]BuildEvent, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.readFail {
		return nil, errors.New("the journal's database is unreachable")
	}
	var out []BuildEvent
	for _, e := range j.events {
		if e.Repo == repo && e.Staging == staging && e.Push == push {
			out = append(out, e)
		}
	}
	return out, nil
}

type fakeWorkerEvent struct {
	object  BuildWatchObject
	deleted bool
}

type fakeWorkerStream struct {
	events []fakeWorkerEvent
	starts []int
	ack    int
	lists  int
	expire bool
	active int
}

type fakeWorkers struct {
	mu      sync.Mutex
	done    <-chan struct{}
	changed chan struct{}
	streams map[BuildWatchQuery]*fakeWorkerStream
}

func (w *fakeWorkers) Clusters() []string { return []string{"dispatch", "other-worker"} }

func (w *fakeWorkers) stream(q BuildWatchQuery) *fakeWorkerStream {
	if w.streams[q] == nil {
		w.streams[q] = &fakeWorkerStream{}
	}
	return w.streams[q]
}

func (w *fakeWorkers) notify() {
	close(w.changed)
	w.changed = make(chan struct{})
}

func (w *fakeWorkers) ListWatch(_ context.Context, q BuildWatchQuery) (BuildWatchBatch, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.stream(q)
	s.lists++
	latest := map[string]BuildWatchObject{}
	for _, e := range s.events {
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
	batch := BuildWatchBatch{Version: strconv.Itoa(len(s.events)), Snapshot: true}
	for _, uid := range slices.Sorted(maps.Keys(latest)) {
		batch.Objects = append(batch.Objects, latest[uid])
	}
	return batch, nil
}

func (w *fakeWorkers) Watch(ctx context.Context, q BuildWatchQuery, version string, consume func(BuildWatchBatch) error) error {
	cursor, err := strconv.Atoi(version)
	if err != nil {
		return err
	}
	w.mu.Lock()
	s := w.stream(q)
	s.starts = append(s.starts, cursor)
	s.ack = max(s.ack, cursor)
	s.active++
	w.notify()
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		s.active--
		w.notify()
	}()
	for ctx.Err() == nil {
		w.mu.Lock()
		if s.expire {
			s.expire = false
			w.mu.Unlock()
			return ErrBuildWatchExpired
		}
		changed := w.changed
		if cursor >= len(s.events) {
			w.mu.Unlock()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-w.done:
				return context.Canceled
			case <-changed:
			}
			continue
		}
		o := s.events[cursor].object
		w.mu.Unlock()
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

func (w *fakeWorkers) emit(q BuildWatchQuery, o BuildWatchObject, deleted bool) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.stream(q)
	version := len(s.events) + 1
	o.Version = strconv.Itoa(version)
	s.events = append(s.events, fakeWorkerEvent{o, deleted})
	w.notify()
	return version
}

func (w *fakeWorkers) await(t *testing.T, q BuildWatchQuery, done func(*fakeWorkerStream) bool) {
	t.Helper()
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for {
		w.mu.Lock()
		s := w.stream(q)
		ok, changed := done(s), w.changed
		w.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-changed:
		case <-timeout.C:
			t.Fatalf("worker watch did not reach the expected state for %+v", q)
		}
	}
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
	j.events = append(j.events, e)
	return *e.Cause, nil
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

const rigWorker = "dispatch"

type buildReportPublication struct {
	batch  BuildTargetReportBatch
	digest string
}

type buildRig struct {
	t          *testing.T
	tester     *BuildTester
	mgr        *fakeManager
	workers    *fakeWorkers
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
		t: t, mgr: newFakeManager(), bkt: newFakeBucket(), jr: &memJournal{},
		workers: &fakeWorkers{done: t.Context().Done(), changed: make(chan struct{}), streams: map[BuildWatchQuery]*fakeWorkerStream{}},
		s: Staging{Repo: "acme/widgets", ID: id, BaseSHA: strings.Repeat("b", 40), SHA: strings.Repeat("c", 40), Tester: TesterBuild,
			Members: []Member{{Number: 1, Head: strings.Repeat("1", 40)}, {Number: 2, Head: strings.Repeat("2", 40)}}},
		push:      StagingPush{N: 1, Ref: "automation/merge-bot-build/x/1"},
		now:       time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC),
		targets:   []buildTarget{{Label: "//a:a_test", Test: true}, {Label: "//b:b_test", Test: true}},
		baseFiles: map[string]string{"go.mod": strings.Repeat("d", 64)},
	}
	r.tester = &BuildTester{
		Settings: BuildSettings{Namespace: "builds", TokenLabel: rigLabel, Bucket: "bucket", Prefix: "out/legion/",
			NativeJob: rigNativeJob, ArmJob: rigArmJob, Parts: 2, Interval: time.Nanosecond,
			RemoteCache: "grpcs://cache.example.invalid"}.WithDefaults(),
		Manager: r.mgr, Workers: r.workers, Bucket: r.bkt, Journal: r.jr,
		PublishTargetReports: r.publishTargetReports,
	}
	t.Cleanup(func() { stopRigFollowers(r.tester) })
	return r
}

func stopRigFollowers(tester *BuildTester) {
	tester.mu.Lock()
	defer tester.mu.Unlock()
	for _, follower := range tester.followers {
		follower.cancel()
	}
	clear(tester.followers)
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
		clear(r.tester.lastRead)
	}
	return r.tester, finish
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
		BaseFiles: r.baseFiles, TargetsSHA256: targetsSHA256(labels),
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

func (r *buildRig) emitWorker(q BuildWatchQuery, o BuildWatchObject, deleted bool) {
	r.t.Helper()
	version := r.workers.emit(q, o, deleted)
	r.workers.await(r.t, q, func(s *fakeWorkerStream) bool { return s.ack >= version })
}

func (r *buildRig) publishForJob(name, jobName string, run jobRun) {
	r.t.Helper()
	cluster := run.workerCluster
	if cluster == "" {
		cluster = rigWorker
	}
	token := r.token(name)
	jobQuery := BuildWatchQuery{Cluster: cluster, Resource: BuildWatchJobs, Label: rigLabel, Token: token}
	workerToken := run.workerToken
	if workerToken == "" {
		workerToken = token
	}
	workerUID := "uid-worker-" + name
	r.emitWorker(jobQuery, BuildWatchObject{Token: workerToken, Job: &BuildJob{Name: jobName, UID: workerUID, Labels: map[string]string{rigLabel: workerToken}}}, false)
	podQuery := jobQuery
	podQuery.Resource = BuildWatchPods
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
			r.emitWorker(podQuery, BuildWatchObject{Token: token, Pod: &p}, false)
		}
	}
	arch := r.jobEvent(name, BuildJobIntent).Arch
	if claim := run.claim; claim != "-" && arch != BuildArchArm {
		if claim == "" {
			claim = publisher.Name
		}
		r.bkt.write(r.tester.Settings.object(name, "one-shot-claim"), []byte(claim+" 2026-12-25T12:00:00Z"))
	}
	m := buildManifest{Commit: r.s.SHA, TargetsSHA256: r.plan().TargetsSHA256,
		Pod: publisher.Name, PodUID: publisher.UID, JobUID: workerUID}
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
		r.emitWorker(podQuery, BuildWatchObject{Token: token, Pod: &p}, false)
	}
}

func (r *buildRig) requireWorkerWitness(run string) {
	r.t.Helper()
	job := r.jobEvent(run, BuildJobWorker)
	seen := r.jobEvent(run, BuildPodSeen)
	end := r.jobEvent(run, BuildPodEnd)
	if job.Worker != rigWorker || job.Name != r.jobName(run) || job.UID != "uid-worker-"+run {
		r.t.Fatalf("worker copy of %s: %+v", run, job)
	}
	if seen.Worker != rigWorker || end.Worker != rigWorker || seen.Pod == nil || end.Pod == nil ||
		seen.Pod.Name != run+"-pod-1" || seen.Pod.UID != "uid-"+seen.Pod.Name || seen.Pod.OwnerUID != job.UID ||
		seen.Pod.Phase != "Running" || seen.Pod.UID != end.Pod.UID || end.Pod.OwnerUID != job.UID ||
		end.Pod.Phase != "Succeeded" || len(end.Pod.Ended) != 1 || end.Pod.Ended[0].Name != "test" ||
		!strings.Contains(end.Pod.Ended[0].Message, "LEGION_REMOTE_TEST_MANIFEST_SHA256=") {
		r.t.Fatalf("worker pod of %s: seen %+v, end %+v", run, seen.Pod, end.Pod)
	}
}

func (r *buildRig) completeServiceJob(run string, objects map[string][]byte) {
	r.t.Helper()
	r.run(run, jobRun{objects: objects})
}

func (r *buildRig) planObjects() map[string][]byte {
	p := r.plan()
	inventory := slices.Clone(p.Targets)
	for _, target := range p.Dropped {
		inventory = append(inventory, buildTarget{Label: target.Label})
	}
	return map[string][]byte{BuildPlanObject: mustJSON(p), BuildInventoryObject: mustJSON(inventory)}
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
		bep.WriteString(bepIdentity(r.s.SHA, p.Base))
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
	return fmt.Sprintf(`{"id":{"buildMetadata":{}},"buildMetadata":{"metadata":{"COMMIT_SHA":%q}}}
{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"sectionLabel":"command options","optionList":{"option":[{"optionName":"repo_env","optionValue":%q}]}}]}}
`, commit, "LEGION_BASE_SHA="+base)
}

func bepEnd(exit int) string {
	return fmt.Sprintf(`{"id":{"buildFinished":{}},"finished":{"exitCode":{"code":%d}}}`+"\n"+`{"id":{"buildMetrics":{}},"buildMetrics":{},"lastMessage":true}`+"\n", exit)
}

func (r *buildRig) toParts(plan jobRun) []string {
	r.t.Helper()
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePlan)) != 1 {
		r.t.Fatalf("the first read made %d plan Jobs, state %v", len(r.jobsOf(BuildRolePlan)), read.State)
	}
	if plan.objects == nil {
		plan.objects = r.planObjects()
	}
	r.run(r.jobsOf(BuildRolePlan)[0], plan)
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

type failWorkerJournal struct {
	*memJournal
	failures       []string
	onFirstFailure func()
}

func (j *failWorkerJournal) AppendBuildEvent(ctx context.Context, e BuildEvent) error {
	if e.Kind == BuildPodEnd && len(j.failures) != 0 {
		msg := j.failures[0]
		j.failures = j.failures[1:]
		if j.onFirstFailure != nil {
			j.onFirstFailure()
			j.onFirstFailure = nil
		}
		return errors.New(msg)
	}
	return j.memJournal.AppendBuildEvent(ctx, e)
}

func TestBuildFollowerReplaysAndKeepsThePodEnd(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	journal := &failWorkerJournal{memJournal: r.jr, failures: []string{"the journal's first pod end write failed"}}
	r.tester.Journal = journal
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	token := r.token(plan)
	q := BuildWatchQuery{Cluster: rigWorker, Resource: BuildWatchPods, Label: rigLabel, Token: token}
	r.workers.await(t, q, func(s *fakeWorkerStream) bool { return len(s.starts) == 1 })
	r.workers.mu.Lock()
	r.workers.stream(q).expire = true
	r.workers.notify()
	r.workers.mu.Unlock()
	r.workers.await(t, q, func(s *fakeWorkerStream) bool { return s.lists == 2 && len(s.starts) == 2 })

	pod := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "worker-job-uid", Phase: "Running"}
	r.emitWorker(q, BuildWatchObject{Token: token, Pod: &pod}, false)
	end := pod
	end.Phase, end.Ended = "Succeeded", []BuildContainerEnd{{Name: "test", Message: "termination evidence"}}
	r.emitWorker(q, BuildWatchObject{Token: token, Pod: &end}, false)
	r.workers.await(t, q, func(s *fakeWorkerStream) bool { return slices.Equal(s.starts, []int{0, 0, 2}) && s.ack == 2 })
	r.emitWorker(q, BuildWatchObject{Token: token, Pod: &end}, true)
	r.emitWorker(q, BuildWatchObject{Token: token, Pod: &pod}, false)
	seen, ends := r.jr.kinds(BuildPodSeen), r.jr.kinds(BuildPodEnd)
	if len(journal.failures) != 0 || len(seen) != 1 || len(ends) != 1 || ends[0].Pod == nil ||
		ends[0].Pod.UID != pod.UID || !slices.Equal(ends[0].Pod.Ended, end.Ended) {
		t.Fatalf("pod observations after retry, deletion and a non-terminal state = %v, %+v", seen, ends)
	}
}

func TestBuildFollowerRetriesItsSnapshotWhenThePodIsGone(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	const run, token = "snapshot-run", "snapshot-token"
	q := BuildWatchQuery{Cluster: rigWorker, Resource: BuildWatchPods, Label: rigLabel, Token: token}
	pod := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "job-uid", Phase: "Succeeded",
		Ended: []BuildContainerEnd{{Name: "test", Message: "termination evidence"}}}
	object := BuildWatchObject{Token: token, Pod: &pod}
	r.workers.emit(q, object, false)
	r.tester.Journal = &failWorkerJournal{
		memJournal:     r.jr,
		failures:       []string{"journal temporarily unavailable", "journal temporarily unavailable", "journal connection lost"},
		onFirstFailure: func() { r.workers.emit(q, object, true) },
	}
	var logged logtest.Buffer
	r.tester.Log = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.tester.follow(t.Context(), r.s, r.push.N, run, token, rigWorker)
	r.workers.await(t, q, func(s *fakeWorkerStream) bool { return s.ack == 2 })

	r.workers.mu.Lock()
	stream := r.workers.stream(q)
	lists, starts := stream.lists, slices.Clone(stream.starts)
	r.workers.mu.Unlock()
	ends := r.jr.kinds(BuildPodEnd)
	if lists != 1 || !slices.Equal(starts, []int{1}) || len(ends) != 1 || ends[0].Pod == nil || ends[0].Pod.UID != pod.UID {
		t.Errorf("after pod deletion: lists = %d, resumes = %v, pod ends = %v; want one list, resume from its cursor and one end", lists, starts, ends)
	}
	logs := logged.String()
	if strings.Count(logs, "level=WARN") != 2 || strings.Count(logs, "level=DEBUG") != 1 ||
		strings.Count(logs, `error="journal temporarily unavailable"`) != 2 || strings.Count(logs, `error="journal connection lost"`) != 1 {
		t.Errorf("worker log = %q; want two warnings for distinct errors and one debug entry for the repeat", logs)
	}
}

func TestBuildFollowerKeepsTheDeliveredEndWhenResumeExpires(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	const run, token = "watch-run", "watch-token"
	q := BuildWatchQuery{Cluster: rigWorker, Resource: BuildWatchPods, Label: rigLabel, Token: token}
	pod := BuildPod{Name: "pod", UID: "pod-uid", OwnerUID: "job-uid", Phase: "Running"}
	end := pod
	end.Phase, end.Ended = "Succeeded", []BuildContainerEnd{{Name: "test", Message: "termination evidence"}}
	object := BuildWatchObject{Token: token, Pod: &end}
	r.tester.Journal = &failWorkerJournal{
		memJournal: r.jr,
		failures:   []string{"pod end append failed"},
		onFirstFailure: func() {
			r.workers.emit(q, object, true)
			r.workers.mu.Lock()
			r.workers.stream(q).expire = true
			r.workers.notify()
			r.workers.mu.Unlock()
		},
	}
	r.tester.follow(t.Context(), r.s, r.push.N, run, token, rigWorker)
	r.workers.await(t, q, func(s *fakeWorkerStream) bool { return len(s.starts) == 1 })
	r.emitWorker(q, BuildWatchObject{Token: token, Pod: &pod}, false)
	r.workers.emit(q, object, false)
	r.workers.await(t, q, func(s *fakeWorkerStream) bool { return s.lists == 2 && len(s.starts) == 3 && s.ack == 3 })

	r.workers.mu.Lock()
	starts := slices.Clone(r.workers.stream(q).starts)
	r.workers.mu.Unlock()
	ends := r.jr.kinds(BuildPodEnd)
	if len(ends) != 1 || ends[0].Pod == nil || ends[0].Pod.UID != pod.UID || !slices.Equal(ends[0].Pod.Ended, end.Ended) ||
		!slices.Equal(starts, []int{0, 2, 3}) {
		t.Fatalf("after pod deletion and cursor expiry: pod ends = %+v, resumes = %v; want one end before resume at version 2", ends, starts)
	}
}

func TestBuildFollowsOnlyTheAdmittedWorkerAfterAdmission(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
		for _, cluster := range r.workers.Clusters() {
			q := BuildWatchQuery{Cluster: cluster, Resource: resource, Label: rigLabel, Token: r.token(plan)}
			r.workers.await(t, q, func(s *fakeWorkerStream) bool { return s.active == 1 })
		}
	}
	r.admit(plan)
	r.read()
	for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
		q := BuildWatchQuery{Cluster: "other-worker", Resource: resource, Label: rigLabel, Token: r.token(plan)}
		r.workers.await(t, q, func(s *fakeWorkerStream) bool { return s.active == 0 })
		q.Cluster = rigWorker
		r.workers.await(t, q, func(s *fakeWorkerStream) bool { return s.active == 1 })
	}
}

func TestBuildFollowsOnlyThePinnedWorker(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.tester.Settings.Worker, r.tester.Settings.ClusterAnnotation = rigWorker, "example.invalid/cluster"
	r.read()
	plan := r.jobsOf(BuildRolePlan)[0]
	check := func(stage string) {
		t.Helper()
		for _, resource := range []string{BuildWatchJobs, BuildWatchPods} {
			q := BuildWatchQuery{Cluster: rigWorker, Resource: resource, Label: rigLabel, Token: r.token(plan)}
			r.workers.await(t, q, func(s *fakeWorkerStream) bool { return s.active == 1 })
		}
		r.tester.mu.Lock()
		defer r.tester.mu.Unlock()
		if len(r.tester.followers) != 1 || r.tester.followers[buildFollowerKey{r.s.Repo, r.s.ID, r.push.N, plan, rigWorker}] == nil {
			t.Fatalf("%s followers = %v, want only the pinned worker", stage, r.tester.followers)
		}
	}
	check("at launch")

	stopRigFollowers(r.tester)
	settings := r.tester.Settings
	r.tester = &BuildTester{Settings: settings, Manager: r.mgr, Workers: r.workers, Bucket: r.bkt, Journal: r.jr}
	r.read()
	check("after a restart before admission")
}

func TestBuildRefusesAdmissionOutsideThePin(t *testing.T) {
	t.Parallel()
	for _, recorded := range []bool{false, true} {
		name := "new admission"
		if recorded {
			name = "admission recorded before restart"
		}
		t.Run(name, func(t *testing.T) {
			r := newBuildRig(t)
			if !recorded {
				r.tester.Settings.Worker, r.tester.Settings.ClusterAnnotation = rigWorker, "example.invalid/cluster"
			}
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.admit(plan)
			r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) { j.workload.Cluster = "other-worker" })
			if recorded {
				r.read()
				stopRigFollowers(r.tester)
				settings := r.tester.Settings
				settings.Worker, settings.ClusterAnnotation = rigWorker, "example.invalid/cluster"
				r.tester = &BuildTester{Settings: settings, Manager: r.mgr, Workers: r.workers, Bucket: r.bkt, Journal: r.jr}
			}
			wantNoResult(t, r.read(), `Dispatch cannot read worker "other-worker", where the manager placed the Job`)
		})
	}
}

func TestBuildWaitsForTheSuccessfulReplacementPod(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	arm := r.armPart()
	parts := r.toParts(jobRun{})
	r.tester.Settings.Interval = 10 * time.Second
	clear(r.tester.lastRead)
	for i, part := range parts {
		run := jobRun{objects: r.partObjects(i+1, 0, nil)}
		if i+1 == arm {
			run.pods = []runPod{{fails: true}, {publishes: true, endHidden: true}}
		}
		r.run(part, run)
	}
	if read := r.read(); read.State != BuildPending || len(r.jr.kinds(BuildJobLost)) != 0 {
		t.Fatalf("while the replacement's end is in flight: state %v, reason %q; want pending", read.State, read.Reason)
	}
	part := parts[arm-1]
	object, found, err := r.bkt.Read(t.Context(), r.tester.Settings.object(part, BuildManifestObject), 0, maxBuildManifestBytes)
	if err != nil || !found {
		t.Fatalf("replacement's manifest: present = %t, error = %v", found, err)
	}
	pod := BuildPod{Name: part + "-pod-2", UID: "uid-" + part + "-pod-2", OwnerUID: "uid-worker-" + part, Phase: "Succeeded",
		Ended: []BuildContainerEnd{{Name: "test", Message: "LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=" + sha256Hex(object.Data) + "\n"}}}
	token := r.token(part)
	q := BuildWatchQuery{Cluster: rigWorker, Resource: BuildWatchPods, Label: rigLabel, Token: token}
	r.emitWorker(q, BuildWatchObject{Token: token, Pod: &pod}, false)
	r.now = r.now.Add(r.tester.Settings.Interval)
	if read := r.read(); read.State != BuildPassed {
		t.Fatalf("after the replacement's end was saved: state %v, reason %q; want passed", read.State, read.Reason)
	}
}

func TestBuildAdmissionBindsTheWorker(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, placement, reason string
	}{
		{name: "placement is not reported yet"},
		{name: "unknown worker", placement: "unconfigured", reason: `Dispatch cannot read worker "unconfigured"`},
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
				r.completeServiceJob(plan, r.planObjects())
			}
			r.mgr.edit(r.jobName(plan), func(j *fakeBuildJob) { j.workload.Cluster = row.placement })
			read := r.read()
			if row.reason != "" {
				wantNoResult(t, read, row.reason)
			} else if read.State != BuildPending || len(r.jr.kinds(BuildJobAdmitted)) != 0 {
				t.Fatalf("Workload with no worker gave state %v and admission events %v", read.State, r.jr.kinds(BuildJobAdmitted))
			}
		})
	}
}
