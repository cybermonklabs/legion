package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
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
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.jobs {
		if j.job.UID == uid {
			return j.workload, true, nil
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

type fakeWorker struct {
	mu        sync.Mutex
	copies    map[string]BuildJob
	pods      map[string][]BuildPod
	afterPods func()
}

func newFakeWorker() *fakeWorker {
	return &fakeWorker{copies: map[string]BuildJob{}, pods: map[string][]BuildPod{}}
}

func (w *fakeWorker) GetJob(_ context.Context, cluster, name string) (BuildJob, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	j, ok := w.copies[cluster+"/"+name]
	return j, ok, nil
}

func (w *fakeWorker) Pods(_ context.Context, _ string, jobUID string) ([]BuildPod, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	pods := slices.Clone(w.pods[jobUID])
	if w.afterPods != nil {
		w.afterPods()
	}
	return pods, nil
}

type fakeBucket struct {
	mu      sync.Mutex
	objects map[string]map[int64][]byte
	gen     int64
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

const (
	rigWorker = "dispatch"
	rigLabel  = "example.invalid/run-token"
)

var rigNativeJob = json.RawMessage(`{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"legion-rt-template-run","labels":{"legion-remote-test/run":"legion-rt-template-run"},
"annotations":{"theorem.dev/run":"legion-rt-template-run"}},
"spec":{"template":{"metadata":{"labels":{"legion-remote-test/run":"legion-rt-template-run"}},"spec":{"initContainers":[{"name":"claim","env":[{"name":"RT_RUN","value":"legion-rt-template-run"},
{"name":"RT_CLAIM","value":"out/legion/legion-rt-template-run/one-shot-claim"}]}],
"containers":[{"name":"test","env":[{"name":"RT_REF","value":"ffffffffffffffffffffffffffffffffffffffff"},{"name":"RT_RUN","value":"legion-rt-template-run"},{"name":"RT_CMD","value":"x"}]}]}}}}`)

type buildReportPublication struct {
	batch  BuildTargetReportBatch
	digest string
}

type buildRig struct {
	t          *testing.T
	tester     *BuildTester
	mgr        *fakeManager
	wk         *fakeWorker
	bkt        *fakeBucket
	jr         *memJournal
	s          Staging
	push       StagingPush
	now        time.Time
	targets    []buildTarget
	armTargets []string
	baseFiles  map[string]string
	podN       int

	publications []buildReportPublication
}

func newBuildRig(t *testing.T) *buildRig {
	t.Helper()
	id := uuid.MustParse("01940000-0000-7000-8000-000000000001")
	r := &buildRig{
		t: t, mgr: newFakeManager(), wk: newFakeWorker(), bkt: newFakeBucket(), jr: &memJournal{},
		s: Staging{Repo: "acme/widgets", ID: id, BaseSHA: strings.Repeat("b", 40), SHA: strings.Repeat("c", 40), Tester: TesterBuild,
			Members: []Member{{Number: 1, Head: strings.Repeat("1", 40)}, {Number: 2, Head: strings.Repeat("2", 40)}}},
		push:      StagingPush{N: 1, Ref: "automation/merge-bot-build/x/1"},
		now:       time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC),
		targets:   []buildTarget{{Label: "//a:a_test", Test: true}, {Label: "//b:b_test", Test: true}},
		baseFiles: map[string]string{"go.mod": strings.Repeat("d", 64)},
	}
	r.tester = &BuildTester{
		Settings: BuildSettings{Namespace: "builds", Worker: rigWorker, TokenLabel: rigLabel, Bucket: "bucket", Prefix: "out/legion/",
			NativeJob: rigNativeJob, ArmJob: rigNativeJob, Parts: 2, Interval: time.Nanosecond}.WithDefaults(),
		Manager: r.mgr, Worker: r.wk, Bucket: r.bkt, Journal: r.jr,

		PublishTargetReports: r.publishTargetReports,
	}
	return r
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

// NewBuildLandingRigForTest lets the landing fixtures publish results through the worker's object interface.
func NewBuildLandingRigForTest(t *testing.T, journal BuildJournal, options []string, labels ...string) (*BuildTester, func(Staging, *FailedTargetsFile)) {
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
			if exit == 3 {
				objects[BuildFailedObject] = mustJSON(failed)
			}
			r.run(name, jobRun{objects: objects})
		}
		clear(r.tester.lastRead)
	}
	return r.tester, finish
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
		p.Parts = append(p.Parts, buildPlanPart{Part: len(p.Parts) + 1, Arch: "arm64", Targets: arm})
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
	upload         func(BuildPod) (manifest []byte, digest string)
	manifest       func(*buildManifest)
	foreign        func(buildManifest) []byte
	pods           []runPod
	message        func(digest string) string
	otherContainer bool
	end            string
	afterPublish   func(r *buildRig, job string, m buildManifest)
	workerToken    string
	claim          string
}

type runPod struct {
	name, owner string
	hidden      bool
	fails       bool
	endHidden   bool
	publishes   bool
	endsRunning bool
}

func (r *buildRig) admit(name string) (workerUID string) {
	jn := r.jobName(name)
	r.mgr.edit(jn, func(j *fakeBuildJob) {
		j.workload = BuildWorkload{Admitted: true, AdmittedAt: r.now, Cluster: rigWorker}
	})
	workerUID = "uid-worker-" + name
	r.wk.mu.Lock()
	r.wk.copies[rigWorker+"/"+jn] = BuildJob{Name: jn, UID: workerUID, Labels: map[string]string{rigLabel: r.token(name)}}
	r.wk.mu.Unlock()
	return workerUID
}

func (r *buildRig) run(name string, run jobRun) {
	r.t.Helper()
	workerUID := r.admit(name)
	jn := r.jobName(name)
	if run.workerToken != "" {
		r.wk.mu.Lock()
		c := r.wk.copies[rigWorker+"/"+jn]
		c.Labels = map[string]string{rigLabel: run.workerToken}
		r.wk.copies[rigWorker+"/"+jn] = c
		r.wk.mu.Unlock()
	}
	if len(run.pods) == 0 {
		run.pods = []runPod{{publishes: true}}
	}
	var publisher BuildPod
	for i := range run.pods {
		p := &run.pods[i]
		r.podN++
		if p.name == "" {
			p.name = fmt.Sprintf("%s-pod%d", name, r.podN)
		}
		owner := workerUID
		if p.owner != "" {
			owner = p.owner
		}
		pod := BuildPod{Name: p.name, UID: "uid-" + p.name, OwnerUID: owner, Phase: "Running"}
		r.wk.mu.Lock()
		if !p.hidden {
			r.wk.pods[workerUID] = append(r.wk.pods[workerUID], pod)
		}
		r.wk.mu.Unlock()
		r.read()
		if p.publishes {
			publisher = pod
		}
		ended := pod
		if p.fails {
			ended.Phase = "Failed"
			ended.Ended = []BuildContainerEnd{{Name: buildTestContainer, ExitCode: 137}}
			r.setPod(workerUID, ended, p.hidden || p.endHidden)
			r.read()
		}
	}
	m := buildManifest{Pod: publisher.Name, PodUID: publisher.UID, JobUID: workerUID, Commit: r.s.SHA, TargetsSHA256: r.plan().TargetsSHA256}
	var data []byte
	var digest string
	if run.upload != nil {
		data, digest = run.upload(publisher)
	} else {
		for _, objName := range slices.Sorted(maps.Keys(run.objects)) {
			gen := r.bkt.write(r.tester.Settings.object(name, objName), run.objects[objName])
			m.Objects = append(m.Objects, buildManifestObject{Name: objName, Generation: gen, Size: int64(len(run.objects[objName])), SHA256: sha256Hex(run.objects[objName])})
		}
		if run.manifest != nil {
			run.manifest(&m)
		}
		data, _ = json.Marshal(m)
		digest = sha256Hex(data)
	}
	if run.foreign != nil {
		r.bkt.write(r.tester.Settings.object(name, BuildManifestObject), run.foreign(m))
	} else {
		r.bkt.write(r.tester.Settings.object(name, BuildManifestObject), data)
	}
	claim := publisher.Name
	if run.claim != "" {
		claim = run.claim
	}
	if claim != "-" {
		r.bkt.write(r.tester.Settings.object(name, BuildClaimObject), []byte(claim+" 2026-12-25T12:00:00Z"))
	}
	msg := fmt.Sprintf("LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=%s\n", digest)
	if run.message != nil {
		msg = run.message(digest)
	}
	ended := publisher
	ended.Phase = "Succeeded"
	ended.Ended = []BuildContainerEnd{{Name: buildTestContainer, ExitCode: 0, Message: msg}}
	if run.otherContainer {
		ended.Ended = append(ended.Ended, BuildContainerEnd{Name: "postgres", Message: fmt.Sprintf("LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=%s\n", digest)})
	}
	hidden, endsRunning := false, false
	for _, p := range run.pods {
		if p.publishes {
			hidden, endsRunning = p.hidden || p.endHidden, p.endsRunning
		}
	}
	if endsRunning && !hidden {
		running := ended
		running.Phase = "Running"
		r.setPod(workerUID, running, false)
		r.read()
	}
	r.setPod(workerUID, ended, hidden)
	if run.afterPublish != nil {
		run.afterPublish(r, name, m)
	}
	r.read()
	r.mgr.edit(jn, func(j *fakeBuildJob) {
		switch {
		case run.end == "" || run.end == "complete":
			j.job.Complete = true
		case strings.HasPrefix(run.end, "failed:"):
			j.job.Failed, j.job.FailedReason = true, strings.TrimPrefix(run.end, "failed:")
		}
	})
	r.wk.mu.Lock()
	delete(r.wk.pods, workerUID)
	delete(r.wk.copies, rigWorker+"/"+jn)
	r.wk.mu.Unlock()
}

func (r *buildRig) setPod(owner string, pod BuildPod, hidden bool) {
	r.wk.mu.Lock()
	defer r.wk.mu.Unlock()
	pods := r.wk.pods[owner]
	i := slices.IndexFunc(pods, func(p BuildPod) bool { return p.UID == pod.UID })
	switch {
	case hidden && i >= 0:
		r.wk.pods[owner] = slices.Delete(pods, i, i+1)
	case hidden:
	case i >= 0:
		pods[i] = pod
	default:
		r.wk.pods[owner] = append(pods, pod)
	}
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
	passingRigCase       = `<testcase classname="fixture.WorkerTest" name="TestReportCase"/>`
	failingRigCase       = `<testcase classname="fixture.WorkerTest" name="TestReportCase"><failure message="widget never became ready"/></testcase>`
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
