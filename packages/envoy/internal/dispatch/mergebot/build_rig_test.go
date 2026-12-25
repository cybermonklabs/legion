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

// Stand-ins for the build service: a manager, a worker, a bucket and the journal.

type fakeBuildJob struct {
	job      BuildJob
	workload BuildWorkload
	raw      json.RawMessage
}

type fakeManager struct {
	mu      sync.Mutex
	jobs    map[string]*fakeBuildJob
	uids    int
	creates []string
	deletes []string
	// noAnswer makes a create send the Job and return ErrBuildNoAnswer; refuse refuses it.
	noAnswer, refuse bool
	// beforeDelete runs before a delete reaches the stand-in, as a replacement could.
	beforeDelete func()
}

func newFakeManager() *fakeManager { return &fakeManager{jobs: map[string]*fakeBuildJob{}} }

func (m *fakeManager) newUID() string { m.uids++; return fmt.Sprintf("uid-manager-%d", m.uids) }

func (m *fakeManager) CreateJob(_ context.Context, raw json.RawMessage) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var job struct {
		Metadata struct {
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &job); err != nil {
		return "", err
	}
	if m.refuse {
		return "", errors.New("admission webhook refused the Job")
	}
	m.creates = append(m.creates, job.Metadata.Name)
	if _, exists := m.jobs[job.Metadata.Name]; exists {
		if m.noAnswer {
			return "", ErrBuildNoAnswer
		}
		return "", errors.New("AlreadyExists")
	}
	uid := m.newUID()
	m.jobs[job.Metadata.Name] = &fakeBuildJob{job: BuildJob{Name: job.Metadata.Name, UID: uid, Labels: job.Metadata.Labels}, raw: raw}
	if m.noAnswer {
		return "", ErrBuildNoAnswer
	}
	return uid, nil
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
		return fmt.Errorf("Conflict: precondition failed: UID in precondition: %s, UID in object meta: %s", uid, j.job.UID)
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

// put places a Job of another sender on the manager.
func (m *fakeManager) put(job BuildJob) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs[job.Name] = &fakeBuildJob{job: job}
}

// edit changes the manager's Job name; a Job that Dispatch already deleted is left gone.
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
	pods   map[string][]BuildPod // by owner UID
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
	return slices.Clone(w.pods[jobUID]), nil
}

type fakeBucket struct {
	mu      sync.Mutex
	objects map[string]map[int64][]byte
	gen     int64
}

func newFakeBucket() *fakeBucket { return &fakeBucket{objects: map[string]map[int64][]byte{}} }

// write stores data as a new generation of object and returns it.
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

// replace leaves only a new generation of object, as an overwrite without versioning does.
func (b *fakeBucket) replace(object string, data []byte) int64 {
	b.mu.Lock()
	b.objects[object] = nil
	b.mu.Unlock()
	return b.write(object, data)
}

func (b *fakeBucket) Read(_ context.Context, object string, generation int64) (BuildObject, bool, error) {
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
	var out []BuildEvent
	for _, e := range j.events {
		if e.Repo == repo && e.Job == job {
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
	rigWorker = "dispatch"
	rigLabel  = "example.invalid/run-token"
)

var rigNativeJob = json.RawMessage(`{"apiVersion":"batch/v1","kind":"Job","metadata":{"name":"template","labels":{"legion-remote-test/run":"template"}},
"spec":{"template":{"spec":{"containers":[{"name":"test","env":[{"name":"RT_REF","value":"x"},{"name":"RT_RUN","value":"x"},{"name":"RT_CMD","value":"x"}]}]}}}}`)

// buildRig drives one build-service run against the stand-ins.
type buildRig struct {
	t       *testing.T
	tester  *BuildTester
	mgr     *fakeManager
	wk      *fakeWorker
	bkt     *fakeBucket
	jr      *memJournal
	s       Staging
	push    StagingPush
	now     time.Time
	targets []buildTarget
	arm     map[int]bool
	podN    int
}

func newBuildRig(t *testing.T) *buildRig {
	t.Helper()
	id := uuid.MustParse("01940000-0000-7000-8000-000000000001")
	r := &buildRig{
		t: t, mgr: newFakeManager(), wk: newFakeWorker(), bkt: newFakeBucket(), jr: &memJournal{},
		s: Staging{Repo: "acme/widgets", ID: id, BaseSHA: strings.Repeat("b", 40), SHA: strings.Repeat("c", 40), Tester: TesterBuild,
			Members: []Member{{Number: 1, Head: strings.Repeat("1", 40)}, {Number: 2, Head: strings.Repeat("2", 40)}}},
		push:    StagingPush{N: 1, Ref: "automation/merge-bot-build/x/1"},
		now:     time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC),
		targets: []buildTarget{{Label: "//a:a_test", Test: true}, {Label: "//b:b_test", Test: true}},
		arm:     map[int]bool{},
	}
	r.tester = &BuildTester{
		Settings: BuildSettings{Namespace: "builds", Worker: rigWorker, TokenLabel: rigLabel, Bucket: "bucket", Prefix: "out/legion/",
			NativeJob: rigNativeJob, ArmJob: rigNativeJob, Parts: 2, Interval: time.Nanosecond}.WithDefaults(),
		Manager: r.mgr, Worker: r.wk, Bucket: r.bkt, Journal: r.jr,
	}
	return r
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
	for _, e := range r.jr.kinds(BuildJobIntent) {
		if e.Role == role && e.Push == r.push.N {
			names = append(names, e.Job)
		}
	}
	return names
}

func (r *buildRig) jobUID(name string) string {
	j, _, _ := r.mgr.GetJob(context.Background(), name)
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
		TargetsSHA256: targetsSHA256(labels), Targets: r.targets}
	for i := 1; i <= r.tester.Settings.Parts; i++ {
		arch := "amd64"
		if r.arm[i] {
			arch = "arm64"
		}
		p.Parts = append(p.Parts, buildPlanPart{Part: i, Arch: arch, Targets: []string{}})
	}
	sorted := slices.Clone(labels)
	slices.Sort(sorted)
	for i, l := range sorted {
		p.Parts[i%len(p.Parts)].Targets = append(p.Parts[i%len(p.Parts)].Targets, l)
	}
	return p
}

// jobRun is how the stand-in cluster runs one Job.
type jobRun struct {
	objects map[string][]byte
	// manifest edits the manifest before it is stored; foreign stores another manifest first.
	manifest func(*buildManifest)
	foreign  func(buildManifest) []byte
	// pods: the pods of the run; each is witnessed while it runs unless hidden.
	pods []runPod
	// message gives the command container's termination message from the manifest's digest.
	message func(digest string) string
	// otherContainer adds a sidecar whose message carries the digest.
	otherContainer bool
	// end is how the manager Job ends: "complete" by default, or "failed:<reason>".
	end string
	// afterPublish runs after the objects are stored, before Dispatch reads them.
	afterPublish func(r *buildRig, job string, m buildManifest)
	// workerToken overrides the token on the worker's copy.
	workerToken string
	// noClaim leaves no one-shot claim; claim names another pod.
	claim string
}

type runPod struct {
	name, owner string
	hidden      bool // the worker never lists it while it runs
	fails       bool // it ends Failed before publishing
	endHidden   bool // Kueue deletes it before Dispatch reads its end
	publishes   bool // its run of the command stores the objects
}

func (r *buildRig) admit(name string) (workerUID string) {
	r.mgr.edit(name, func(j *fakeBuildJob) {
		j.workload = BuildWorkload{Admitted: true, AdmittedAt: r.now, Cluster: rigWorker}
	})
	workerUID = "uid-worker-" + name
	r.wk.mu.Lock()
	r.wk.copies[rigWorker+"/"+name] = BuildJob{Name: name, UID: workerUID, Labels: map[string]string{rigLabel: r.token(name)}}
	r.wk.mu.Unlock()
	return workerUID
}

// run runs Job name on the stand-in cluster through Dispatch's reads, to its end.
func (r *buildRig) run(name string, run jobRun) {
	r.t.Helper()
	workerUID := r.admit(name)
	if run.workerToken != "" {
		r.wk.mu.Lock()
		c := r.wk.copies[rigWorker+"/"+name]
		c.Labels = map[string]string{rigLabel: run.workerToken}
		r.wk.copies[rigWorker+"/"+name] = c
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
	for _, objName := range slices.Sorted(maps.Keys(run.objects)) {
		gen := r.bkt.write(r.tester.Settings.object(name, objName), run.objects[objName])
		m.Objects = append(m.Objects, buildManifestObject{Name: objName, Generation: gen, SHA256: sha256Hex(run.objects[objName])})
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
	hidden := false
	for _, p := range run.pods {
		if p.publishes {
			hidden = p.hidden || p.endHidden
		}
	}
	r.setPod(workerUID, ended, hidden)
	if run.afterPublish != nil {
		run.afterPublish(r, name, m)
	}
	r.read()
	r.mgr.edit(name, func(j *fakeBuildJob) {
		switch {
		case run.end == "" || run.end == "complete":
			j.job.Complete = true
		case strings.HasPrefix(run.end, "failed:"):
			j.job.Failed, j.job.FailedReason = true, strings.TrimPrefix(run.end, "failed:")
		}
	})
	// Kueue deletes the worker's copy and its pods seconds after the end.
	r.wk.mu.Lock()
	delete(r.wk.pods, workerUID)
	delete(r.wk.copies, rigWorker+"/"+name)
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
	data, _ := json.Marshal(r.plan())
	return map[string][]byte{BuildPlanObject: data}
}

// bepLine is one target's BEP events: "passed", "failed", "build_failed" or "aborted".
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

// partObjects are part i's objects: each target of its share with results[label] ("passed" by
// default) and Bazel's exit.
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
	return map[string][]byte{BuildPartObject: data, BuildBEPObject: []byte(strings.Join(bep, "\n") + "\n"), BuildExitObject: []byte(fmt.Sprintf("%d 0\n", exit))}
}

// toParts runs the plan Job with plan and gives the part Jobs that the tester then created.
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
	if read.State != BuildPending || len(parts) != r.tester.Settings.Parts {
		r.t.Fatalf("after the plan: state %v (%s), %d part Jobs", read.State, read.Reason, len(parts))
	}
	return parts
}

// passedRun runs the plan and each part to a pass, with run applied to the part Job named.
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
