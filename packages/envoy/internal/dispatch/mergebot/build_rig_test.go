package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	afterGet         func(string)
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
	j, ok := m.jobs[name]
	var job BuildJob
	if ok {
		job = j.job
	}
	afterGet := m.afterGet
	m.mu.Unlock()
	if afterGet != nil {
		afterGet(name)
	}
	return job, ok, nil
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
	mu     sync.Mutex
	copies map[string]BuildJob
	pods   map[string][]BuildPod
}

func newFakeWorker() *fakeWorker {
	return &fakeWorker{copies: map[string]BuildJob{}, pods: map[string][]BuildPod{}}
}

func (w *fakeWorker) GetJob(_ context.Context, cluster, name string) (BuildJob, bool, error) {
	if cluster != rigWorker && cluster != rigSecondWorker {
		return BuildJob{}, false, fmt.Errorf("%w %q", ErrBuildWorkerUnavailable, cluster)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	j, ok := w.copies[cluster+"/"+name]
	return j, ok, nil
}

func (w *fakeWorker) Pods(context.Context, string, string) ([]BuildPod, error) {
	return nil, errors.New("build fixtures observe worker pods through the watch")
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
	rigWorker       = "dispatch"
	rigSecondWorker = "worker-two"
	rigLabel        = "example.invalid/run-token"
)

var rigNativeJob = json.RawMessage(`{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"legion-rt-template-run","labels":{"legion-remote-test/run":"legion-rt-template-run"},
"annotations":{"theorem.dev/run":"legion-rt-template-run"}},
"spec":{"template":{"metadata":{"labels":{"legion-remote-test/run":"legion-rt-template-run"}},"spec":{"initContainers":[{"name":"claim","env":[{"name":"RT_RUN","value":"legion-rt-template-run"},
{"name":"RT_CLAIM","value":"out/legion/legion-rt-template-run/one-shot-claim"}]}],
"containers":[{"name":"test","env":[{"name":"RT_REF","value":"ffffffffffffffffffffffffffffffffffffffff"},{"name":"RT_RUN","value":"legion-rt-template-run"},{"name":"RT_CMD","value":"x"}]}]}}}}`)

type buildRig struct {
	t            *testing.T
	ctx          context.Context
	tester       *BuildTester
	mgr          *fakeManager
	wk           *fakeWorker
	watch        *fakeBuildWatchSource
	watchStreams map[BuildWatchQuery]*buildWatchStream
	watchVersion int
	bkt          *fakeBucket
	jr           *memJournal
	s            Staging
	push         StagingPush
	now          time.Time
	targets      []buildTarget
	armTargets   []string
	lastArch     string
	podN         int
}

func newBuildRig(t *testing.T) *buildRig {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), buildWatchTestTimeout)
	t.Cleanup(cancel)
	id := uuid.MustParse("01940000-0000-7000-8000-000000000001")
	r := &buildRig{
		t: t, ctx: ctx, wk: newFakeWorker(), bkt: newFakeBucket(), jr: &memJournal{},
		s: Staging{Repo: "acme/widgets", ID: id, BaseSHA: strings.Repeat("b", 40), SHA: strings.Repeat("c", 40), Tester: TesterBuild,
			Members: []Member{{Number: 1, Head: strings.Repeat("1", 40)}, {Number: 2, Head: strings.Repeat("2", 40)}}},
		push:     StagingPush{N: 1, Ref: "automation/merge-bot-build/x/1"},
		now:      time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC),
		targets:  []buildTarget{{Label: "//a:a_test", Test: true}, {Label: "//b:b_test", Test: true}},
		lastArch: BuildArchArm,
	}
	settings := BuildSettings{Namespace: "builds", TokenLabel: rigLabel, Bucket: "bucket", Prefix: "out/legion/",
		NativeJob: rigNativeJob, ArmJob: rigNativeJob, KataJob: rigNativeJob, Parts: 2, Interval: time.Nanosecond}.WithDefaults()
	r.setTester(settings, newFakeManager())
	t.Cleanup(func() { r.tester.stopWorkerWatches(r.s, r.push.N) })
	return r
}

func (r *buildRig) setTester(settings BuildSettings, manager *fakeManager) {
	r.mgr = manager
	r.watch = &fakeBuildWatchSource{
		ctx: r.ctx, manager: manager,
		lists:  make(map[BuildWatchQuery][]int),
		starts: make(map[BuildWatchQuery]chan *buildWatchStream),
	}
	r.watchStreams = make(map[BuildWatchQuery]*buildWatchStream)
	r.tester = &BuildTester{
		Settings: settings, Manager: manager, Worker: r.wk, Watcher: r.watch, Bucket: r.bkt, Journal: r.jr,
	}
}

func (r *buildRig) restart(manager *fakeManager) {
	r.tester.stopWorkerWatches(r.s, r.push.N)
	r.setTester(r.tester.Settings, manager)
}

func (r *buildRig) observe(name, cluster, resource string, object BuildWatchObject) {
	r.t.Helper()
	if !slices.Contains(r.watch.Clusters(), cluster) {
		return
	}
	query := BuildWatchQuery{Cluster: cluster, Resource: resource, Label: rigLabel, Token: r.token(name)}
	stream := r.watchStreams[query]
	if stream == nil {
		select {
		case stream = <-r.watch.watchStarts(query):
			r.watchStreams[query] = stream
		case <-r.ctx.Done():
			r.t.Fatalf("waiting for WATCH %+v: %v", query, r.ctx.Err())
		}
	}
	r.watchVersion++
	object.Version = fmt.Sprintf("event-%d", r.watchVersion)
	stream.deliver(r.t, BuildWatchBatch{Version: object.Version, Objects: []BuildWatchObject{object}})
}

func (r *buildRig) observePod(name, cluster string, pod BuildPod) {
	r.t.Helper()
	r.observe(name, cluster, BuildWatchPods, BuildWatchObject{Token: r.token(name), Pod: &pod})
}

func (r *buildRig) setWorkerJob(name, cluster string, job BuildJob) {
	r.t.Helper()
	r.wk.mu.Lock()
	r.wk.copies[cluster+"/"+job.Name] = job
	r.wk.mu.Unlock()
	r.observe(name, cluster, BuildWatchJobs, BuildWatchObject{Token: job.Labels[rigLabel], Job: &job})
}

func (r *buildRig) read() BuildRead {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	read, err := r.tester.Read(r.ctx, r.s, r.push, r.now)
	if err != nil {
		r.t.Fatalf("read: %v", err)
	}
	return read
}

func (r *buildRig) jobsOf(role string) []string {
	var names []string
	for _, e := range r.jr.kinds(BuildJobIntent) {
		if e.Role == role && e.Push == r.push.N {
			names = append(names, e.Job)
		}
	}
	return names
}

func (r *buildRig) jobName(run string) string {
	for _, e := range r.jr.kinds(BuildJobCreated) {
		if e.Job == run {
			return e.Name
		}
	}
	return ""
}

func (r *buildRig) jobUID(run string) string {
	j, _, _ := r.mgr.GetJob(context.Background(), r.jobName(run))
	return j.UID
}

func (r *buildRig) token(name string) string {
	for _, e := range r.jr.kinds(BuildJobIntent) {
		if e.Job == name {
			return e.Token
		}
	}
	return ""
}

func (r *buildRig) plan() buildPlan {
	labels := make([]string, len(r.targets))
	for i, t := range r.targets {
		labels[i] = t.Label
	}
	p := buildPlan{Commit: r.s.SHA, Base: r.s.BaseSHA, BaseFiles: map[string]string{"go.mod": strings.Repeat("d", 64)},
		TargetsSHA256: targetsSHA256(labels), Targets: r.targets,
		Dropped: []buildDropped{{Label: "//m:manual_test", Reason: droppedManual}}}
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
		p.Parts = append(p.Parts, buildPlanPart{Part: len(p.Parts) + 1, Arch: r.lastArch, Targets: arm})
	}
	return p
}

func (r *buildRig) armPart() int {
	r.targets = append(r.targets, buildTarget{Label: "//r:arm_only_test", Test: true})
	r.armTargets = append(r.armTargets, "//r:arm_only_test")
	return r.tester.Settings.Parts + 1
}

func (r *buildRig) kataPart() int {
	r.lastArch = BuildArchKata
	return r.armPart()
}

func (r *buildRig) renameRun(from, to string) {
	r.jr.mu.Lock()
	for i := range r.jr.events {
		if r.jr.events[i].Job == from {
			r.jr.events[i].Job = to
		}
	}
	r.jr.mu.Unlock()
	r.bkt.mu.Lock()
	defer r.bkt.mu.Unlock()
	for object, gens := range r.bkt.objects {
		if old := r.tester.Settings.Prefix + from + "/"; strings.HasPrefix(object, old) {
			r.bkt.objects[r.tester.Settings.Prefix+to+"/"+strings.TrimPrefix(object, old)] = gens
			delete(r.bkt.objects, object)
		}
	}
}

type jobRun struct {
	objects        map[string][]byte
	manifest       func(*buildManifest)
	foreign        func(buildManifest) []byte
	pods           []runPod
	message        func(digest string) string
	otherContainer bool
	end            string
	afterPublish   func(r *buildRig, job string, m buildManifest)
	workerToken    string
	worker         string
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

func (r *buildRig) admit(name, worker string) BuildJob {
	r.t.Helper()
	jn := r.jobName(name)
	if jn == "" {
		r.t.Fatalf("cannot admit %q without a created manager Job", name)
	}
	r.mgr.edit(jn, func(j *fakeBuildJob) {
		j.workload = BuildWorkload{Admitted: true, AdmittedAt: r.now, Cluster: worker}
	})
	job := BuildJob{Name: jn, UID: "uid-worker-" + name, Labels: map[string]string{rigLabel: r.token(name)}, CreatedAt: r.now}
	r.setWorkerJob(name, worker, job)
	return job
}

func (r *buildRig) run(name string, run jobRun) BuildRead {
	r.t.Helper()
	worker := run.worker
	if worker == "" {
		worker = rigWorker
	}
	job := r.admit(name, worker)
	workerUID := job.UID
	if run.workerToken != "" {
		job.Labels = map[string]string{rigLabel: run.workerToken}
		r.setWorkerJob(name, worker, job)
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
		if !p.hidden {
			r.observePod(name, worker, pod)
		}
		if read := r.read(); read.State != BuildPending {
			return read
		}
		if p.publishes {
			publisher = pod
		}
		ended := pod
		if p.fails {
			ended.Phase = "Failed"
			ended.Ended = []BuildContainerEnd{{Name: buildTestContainer, ExitCode: 137}}
			if !p.hidden && !p.endHidden {
				r.observePod(name, worker, ended)
			}
			if read := r.read(); read.State != BuildPending {
				return read
			}
		}
	}
	m := buildManifest{Pod: publisher.Name, PodUID: publisher.UID, JobUID: workerUID, Commit: r.s.SHA, TargetsSHA256: r.plan().TargetsSHA256}
	for _, objName := range slices.Sorted(maps.Keys(run.objects)) {
		gen := r.bkt.write(r.tester.Settings.object(name, objName), run.objects[objName])
		m.Objects = append(m.Objects, buildManifestObject{Name: objName, Generation: gen, Size: int64(len(run.objects[objName])), SHA256: sha256Hex(run.objects[objName])})
	}
	if run.manifest != nil {
		run.manifest(&m)
	}
	data, _ := json.Marshal(m)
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
	digest := sha256Hex(data)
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
		r.observePod(name, worker, running)
		if read := r.read(); read.State != BuildPending {
			return read
		}
	}
	if !hidden {
		r.observePod(name, worker, ended)
	}
	if run.afterPublish != nil {
		run.afterPublish(r, name, m)
	}
	read := r.read()
	if read.State != BuildPending {
		return read
	}
	r.mgr.edit(job.Name, func(j *fakeBuildJob) {
		switch {
		case run.end == "" || run.end == "complete":
			j.job.Complete, j.job.CompletedAt = true, r.now
		case strings.HasPrefix(run.end, "failed:"):
			j.job.Failed, j.job.FailedReason = true, strings.TrimPrefix(run.end, "failed:")
		}
	})
	r.wk.mu.Lock()
	delete(r.wk.copies, worker+"/"+job.Name)
	r.wk.mu.Unlock()
	return read
}

func (r *buildRig) planObjects() map[string][]byte {
	data, _ := json.Marshal(r.plan())
	return map[string][]byte{BuildPlanObject: data}
}

func bepLine(label, result string) string {
	switch result {
	case "failed":
		return fmt.Sprintf(`{"id":{"testSummary":{"label":%q}},"testSummary":{"overallStatus":"FAILED"}}`, label)
	case "build_failed":
		return fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q}},"completed":{"success":false}}`, label)
	case "aborted":
		return fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q}},"aborted":{"reason":"SKIPPED"}}`, label)
	}
	return fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q}},"completed":{"success":true}}`+"\n"+
		`{"id":{"testSummary":{"label":%q}},"testSummary":{"overallStatus":"PASSED"}}`, label, label)
}

func (r *buildRig) partObjects(i int, exit int, results map[string]string) map[string][]byte {
	p := r.plan()
	part := p.Parts[i-1]
	own := buildPart{Commit: r.s.SHA, Base: p.Base, BaseFiles: p.BaseFiles, TargetsSHA256: p.TargetsSHA256, Part: i, Arch: part.Arch, Share: part.Targets}
	data, _ := json.Marshal(own)
	var bep []string
	for _, l := range part.Targets {
		result := results[l]
		if result == "" {
			result = "passed"
		}
		if result != "missing" {
			bep = append(bep, bepLine(l, result))
		}
	}
	return map[string][]byte{BuildPartObject: data, BuildBEPObject: []byte(strings.Join(bep, "\n") + "\n" + bepEnd(exit)), BuildExitObject: []byte(fmt.Sprintf("%d 0\n", exit))}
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
		if read := r.run(name, run); read.State != BuildPending {
			return read
		}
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
