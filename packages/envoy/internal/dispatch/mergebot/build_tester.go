package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// BuildTester submits plan and part Jobs to the build service and reads their published results.
// SecondRuns turns on the second run of a failed group's failed targets at the same staging commit
// (R5, DISPATCH_MERGE_BOT_SECOND_RUN); off, the tester judges each failed run at once and makes no
// named push, as the release before second runs does.
type BuildTester struct {
	Settings             BuildSettings
	Manager              BuildManager
	Workers              map[string]BuildWatchSource
	Bucket               BuildBucket
	Journal              BuildJournal
	Log                  *slog.Logger
	PublishTargetReports func(ctx context.Context, repo, run, commit string, body []byte) error

	MainRunsAt func(context.Context, string, string) ([]BuildRunRef, error)
	Clock      clock.Clock
	SecondRuns bool

	mu      sync.Mutex
	watched buildWatched
}

func (t *BuildTester) Kind() string { return TesterBuild }

func (t *BuildTester) log() *slog.Logger {
	if t.Log != nil {
		return t.Log
	}
	return slog.Default()
}

// BuildReadState is how far a run is.
type BuildReadState int

const (
	BuildPending BuildReadState = iota
	BuildPassed
	BuildFailed
	// BuildNoResult is a run without accepted results, including a lost Job or a
	// confirmed transport failure before its tests started.
	BuildNoResult
)

// BuildRead is a run's state after one step. MissingTestOutputs is each test of the run with
// missing output, and MissingTestOutput the first of them; a result recorded before results listed
// them gives only the one. TargetsUnlisted marks an older result without a complete list of
// failed and blocked targets. ResultAt is when a replayed result was recorded.
type BuildRead struct {
	State              BuildReadState
	Moved              bool
	Reason             string
	Failures           RunFailures
	Evidence           []BuildEvent
	TargetReports      *BuildTargetReportBatch
	Cause              *Cause
	MissingTestOutput  string
	MissingTestOutputs []string
	TargetsUnlisted    bool
	Replayed           bool
	ReadAgainAt        time.Time
	ResultAt           time.Time
	reportsRecorded    bool
}

func (read BuildRead) missingUnlisted() bool {
	return read.MissingTestOutput != "" && len(read.MissingTestOutputs) == 0
}

func replayResult(events []BuildEvent) (BuildRead, bool) {
	for i, e := range events {
		if !e.ReplayableResult() {
			continue
		}
		read := BuildRead{Reason: e.Reason, Cause: e.Cause, MissingTestOutput: e.MissingTestOutput, MissingTestOutputs: e.MissingTestOutputs,
			Replayed: true, ResultAt: e.At, reportsRecorded: e.TargetReportsDigest != ""}
		switch e.Result {
		case "passed":
			read.State = BuildPassed
		case "failed":
			read.State = BuildFailed
			read.TargetsUnlisted = len(e.FailedParts) == 0
			for _, part := range e.FailedParts {
				read.TargetsUnlisted = read.TargetsUnlisted || len(part.Failed)+len(part.Blocked) == 0
				evidence := FailedTargetEvidence{File: part.File}
				if part.DecodeError != "" {
					evidence = FailedTargetEvidence{DecodeError: errors.New(part.DecodeError)}
				}
				failed, blocked := part.targets()
				read.Failures.Jobs = append(read.Failures.Jobs, FailedJob{Name: part.Job, Evidence: evidence, Failed: failed, Blocked: blocked, Tests: part.Tests})
			}
			for _, recorded := range events[i+1:] {
				if recorded.Kind == BuildEvidence && recorded.Job == "" && recorded.Cause != nil {
					if recorded.Cause.Unknown != BuildCausePendingSecondRun {
						read.Cause = recorded.Cause
						break
					}
					if read.Cause == nil {
						read.Cause = recorded.Cause
					}
				}
			}
		default:
			read.State = BuildNoResult
		}
		return read, true
	}
	return BuildRead{}, false
}

// ForeignBuildPlan says why a push's accepted result does not come from its own plan: a plan Job
// whose intent names other targets than the push, or for a second run or its repeat (NamedOf)
// another commit than the staging's, or such a push with no plan Job's intent. It is empty for a
// result of the push's own plan.
func ForeignBuildPlan(events []BuildEvent, s Staging, push StagingPush) string {
	return foreignPlan(events, s, push, true)
}

func foreignPlan(events []BuildEvent, s Staging, push StagingPush, result bool) string {
	want := slices.Sorted(slices.Values(push.Named))
	found := false
	for _, e := range events {
		if e.Kind != BuildJobIntent || e.Role != BuildRolePlan {
			continue
		}
		found = true
		if !slices.Equal(slices.Sorted(slices.Values(e.Named)), want) {
			return fmt.Sprintf("plan Job %s was started for the named targets %q, and push %d names %q", e.Job, e.Named, push.N, push.Named)
		}
		if push.NamedOf > 0 && e.Commit != s.SHA {
			return fmt.Sprintf("plan Job %s was started for commit %q, and the staging's commit is %s", e.Job, e.Commit, s.SHA)
		}
	}
	if result && !found && push.NamedOf > 0 {
		return fmt.Sprintf("push %d runs push %d's failed tests once more, and no plan Job's intent names its targets and commit", push.N, push.NamedOf)
	}
	return ""
}

func (t *BuildTester) append(ctx context.Context, s Staging, push int, e BuildEvent) error {
	e.Repo, e.Staging, e.Push = s.Repo, s.ID, push
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	return t.Journal.AppendBuildEvent(ctx, e)
}

func (t *BuildTester) evidenceOf(j *buildJobState, result buildJobResult) BuildEvent {
	exit := strings.TrimSpace(string(result.objects[BuildExitObject]))
	event := BuildEvent{Kind: BuildEvidence, Job: j.name, Digest: result.digest, Objects: result.manifest.Objects, GroupExit: exit}
	for _, object := range event.Objects {
		switch {
		case object.Generation <= 0:
		case object.Name == BuildFailedObject && event.FailedTargetsURL == "":
			event.FailedTargetsURL = failedTargetObjectLink(t.Settings, j.name, object)
		case object.Name == BuildBEPObject && event.BEPURL == "":
			event.BEPURL = failedTargetObjectLink(t.Settings, j.name, object)
		}
	}
	return event
}

// Read moves the run of the staging's push one step and gives its state.
func (t *BuildTester) Read(ctx context.Context, s Staging, push StagingPush, now time.Time) (result BuildRead, err error) {
	if len(t.Workers) == 0 {
		return BuildRead{}, errors.New("build service: no worker reader; a result needs the worker pod's termination message")
	}
	key := buildRunKey(s.Repo, s.ID, push.N)
	events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
	if err != nil {
		return BuildRead{}, err
	}
	run := foldBuildEvents(events)
	if read, ok := replayResult(events); ok {
		t.forget(key, run)
		if foreign := foreignPlan(events, s, push, read.State == BuildPassed || read.State == BuildFailed); foreign != "" {
			return BuildRead{State: BuildNoResult, Replayed: true, Reason: foreign, ResultAt: read.ResultAt}, nil
		}
		return read, nil
	}
	t.track(key, run)
	defer func() {
		if err == nil && result.State != BuildPending {
			t.readAgain(key)
		}
	}()
	if run.lost != "" {
		return t.cleanupLost(ctx, s, push.N, run, now)
	}
	if foreign := foreignPlan(events, s, push, false); foreign != "" {
		jobs := append([]*buildJobState{run.plan()}, run.parts()...)
		if plan := run.plan(); plan != nil {
			return t.lose(ctx, s, push.N, jobs, plan, foreign, now)
		}
		return t.abandon(ctx, s, push.N, jobs, foreign)
	}
	plan := run.plan()
	if plan == nil {
		job := preparedBuildJob{req: buildJobRequest{Role: BuildRolePlan, Arch: "amd64", Named: push.Named, SecondRun: push.NamedOf > 0}}
		if job.req.SecondRun {
			if job.req.NamedBase, err = t.namedRunBase(ctx, s, push); err != nil {
				return BuildRead{}, err
			}
		}
		if err := t.Settings.bindJobRequest(s, push.N, &job.req); err != nil {
			return BuildRead{}, err
		}
		job.body, job.oneShot, err = t.Settings.renderJob(job.req)
		if err != nil {
			return BuildRead{}, err
		}
		if err := t.launch(ctx, s, push.N, &job, now); err != nil {
			return BuildRead{}, err
		}
		return BuildRead{Moved: true}, nil
	}
	due, again, observed, workersListed := t.due(key, run, now)
	if due {
		defer func() {
			if err != nil {
				t.readAgain(key)
			}
		}()
	}
	moved, err := t.recordWorker(ctx, s, push.N, run, observed)
	if err != nil {
		return BuildRead{}, err
	}
	if moved {
		if events, err = t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N); err != nil {
			return BuildRead{}, err
		}
		run = foldBuildEvents(events)
		plan = run.plan()
	}
	if !due {
		return BuildRead{Moved: moved, ReadAgainAt: again}, nil
	}
	seen := map[string]BuildJob{}
	jobs := append([]*buildJobState{plan}, run.parts()...)
	managerMoved := false
	for _, j := range jobs {
		m, err := t.readManagerJob(ctx, s, push.N, j, now, seen)
		if err != nil {
			return BuildRead{}, err
		}
		managerMoved = managerMoved || m
	}
	moved = moved || managerMoved
	pending := func(unbound *buildJobState) (BuildRead, error) {
		again := t.jobLimit(jobs, seen, unbound)
		t.setReadAgainAt(key, again)
		return BuildRead{Moved: moved, ReadAgainAt: again}, nil
	}
	if managerMoved {
		events, err = t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
		if err != nil {
			return BuildRead{}, err
		}
		run = foldBuildEvents(events)
		plan = run.plan()
		jobs = append([]*buildJobState{plan}, run.parts()...)
	}
	if run.lost != "" {
		return t.cleanupLost(ctx, s, push.N, run, now)
	}
	if j, why := deletedWorkerCopy(run, observed, seen); j != nil {
		return t.lose(ctx, s, push.N, jobs, j, why, now)
	}
	for _, j := range jobs {
		if !t.ended(seen, j) {
			return pending(nil)
		}
	}
	events, err = t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
	if err != nil {
		return BuildRead{}, err
	}
	run = foldBuildEvents(events)
	if run.lost != "" {
		return t.cleanupLost(ctx, s, push.N, run, now)
	}
	plan = run.plan()
	parts := run.parts()
	jobs = append([]*buildJobState{plan}, parts...)
	bindings := make(map[string]buildResultBinding, len(jobs))
	for _, j := range jobs {
		managerJob := seen[j.name]
		if !t.ended(seen, j) {
			return pending(nil)
		}
		binding, why, err := t.bindJobResult(ctx, j)
		if err != nil {
			return BuildRead{}, err
		}
		if why != "" {
			if !managerJob.CompletedAt.IsZero() && now.Before(managerJob.CompletedAt.Add(t.Settings.EndGrace)) || t.changedSinceDue(run) {
				return pending(j)
			}
			if limit := j.admittedAt.Add(t.Settings.Deadline + t.Settings.EndGrace); now.Before(limit) && !workersListed {
				t.setReadAgainAt(key, limit)
				return BuildRead{Moved: moved, ReadAgainAt: limit}, nil
			}
			return t.lose(ctx, s, push.N, jobs, j, why, now)
		}
		bindings[j.name] = binding
	}
	budget := t.Settings.MaxRunBytes
	planEvidence, why, err := t.readJobResult(ctx, s, plan, bindings[plan.name], []string{BuildPlanObject, BuildInventoryObject}, &budget)
	if err != nil {
		return BuildRead{}, err
	}
	if why != "" {
		return t.lose(ctx, s, push.N, jobs, plan, why, now)
	}
	rejectPlan := func(reason string) (BuildRead, error) {
		read, err := t.abandon(ctx, s, push.N, jobs, reason)
		if err == nil {
			read.Evidence = []BuildEvent{t.evidenceOf(plan, planEvidence)}
		}
		return read, err
	}
	var p buildPlan
	if err := json.Unmarshal(planEvidence.objects[BuildPlanObject], &p); err != nil {
		return rejectPlan("plan.json does not decode: " + err.Error())
	}
	var inventory []buildTarget
	if err := json.Unmarshal(planEvidence.objects[BuildInventoryObject], &inventory); err != nil {
		return rejectPlan("target inventory does not decode: " + err.Error())
	}
	if planEvidence.manifest.TargetsSHA256 != p.TargetsSHA256 {
		return rejectPlan("the plan's manifest gives another list digest than plan.json")
	}
	if why := checkPlan(s, t.Settings, p, inventory, t.Settings.Parts, push.Named); why != "" {
		return rejectPlan("the plan is inconsistent: " + why)
	}
	if len(parts) == 0 {
		prepared := make([]preparedBuildJob, len(p.Parts))
		for i, part := range p.Parts {
			job := &prepared[i]
			job.req = buildJobRequest{Role: BuildRolePart, Part: part.Part, Arch: part.Arch, PlanJob: plan.name,
				Ref: push.Ref, TargetsSHA256: p.TargetsSHA256, Labels: part.Targets, Named: push.Named, SecondRun: push.NamedOf > 0}
			if err := t.Settings.bindJobRequest(s, push.N, &job.req); err != nil {
				return BuildRead{}, err
			}
			job.body, job.oneShot, err = t.Settings.renderJob(job.req)
			if err != nil {
				return rejectPlan(fmt.Sprintf("part %d (%s) cannot be rendered; affected tests %q: %v",
					part.Part, part.Arch, buildPartTests(part, inventory), err))
			}
		}
		for i := range prepared {
			if err := t.launch(ctx, s, push.N, &prepared[i], now); err != nil {
				return BuildRead{}, err
			}
		}
		t.readAgain(key)
		return BuildRead{Moved: true}, nil
	}
	if len(parts) != len(p.Parts) {
		return t.abandon(ctx, s, push.N, jobs, fmt.Sprintf("the journal holds %d part Jobs for a plan of %d parts", len(parts), len(p.Parts)))
	}
	evidence := make([]buildJobResult, len(parts))
	for i, j := range parts {
		result, why, err := t.readJobResult(ctx, s, j, bindings[j.name], []string{BuildPartObject, BuildBEPObject, BuildExitObject, buildTargetTags}, &budget)
		if err != nil {
			return BuildRead{}, err
		}
		if why != "" {
			return t.lose(ctx, s, push.N, jobs, j, why, now)
		}
		evidence[i] = result
	}
	tests := map[string]bool{}
	for _, target := range p.Targets {
		tests[target.Label] = target.Test
	}
	var failures RunFailures
	recorded := make([]BuildEvent, 1, len(parts)+1)
	recorded[0] = t.evidenceOf(plan, planEvidence)
	for i, j := range parts {
		recorded = append(recorded, t.evidenceOf(j, evidence[i]))
	}
	reports := []BuildTargetReport{}
	var setupFailures, firstSetupPart int
	var firstSetupClass, firstSetupPhase string
	for i, j := range parts {
		partIndex := slices.IndexFunc(p.Parts, func(pp buildPlanPart) bool { return pp.Part == j.part })
		if partIndex < 0 {
			return t.abandon(ctx, s, push.N, jobs, fmt.Sprintf("part Job %s names part %d outside the plan", j.name, j.part))
		}
		planPart := p.Parts[partIndex]
		if j.arch != planPart.Arch {
			return t.abandon(ctx, s, push.N, jobs, fmt.Sprintf("part Job %s ran on %s, and the plan gives part %d to %s", j.name, j.arch, j.part, planPart.Arch))
		}
		if prefix := buildRunKeyPrefix(j.arch); !strings.HasPrefix(j.name, prefix) ||
			j.arch != BuildArchKata && strings.HasPrefix(j.name, buildRunKeyPrefix(BuildArchKata)) {
			return t.abandon(ctx, s, push.N, jobs, fmt.Sprintf("part Job %s runs on %s, whose run keys begin %s", j.name, j.arch, prefix))
		}
		if evidence[i].manifest.TargetsSHA256 != p.TargetsSHA256 {
			return t.abandon(ctx, s, push.N, jobs, fmt.Sprintf("part %d's manifest gives another list digest than the plan", j.part))
		}
		outcome, why := checkPart(s, p, planPart, tests, evidence[i].objects)
		if why != "" {
			return t.abandon(ctx, s, push.N, jobs, "a part is inconsistent: "+why)
		}
		if len(outcome.failed) > 0 {
			job := FailedJob{Name: j.name, Evidence: outcome.evidence, Tests: outcome.attempted}
			for _, label := range outcome.failed {
				if slices.Contains(outcome.blocked, label) {
					job.Blocked = append(job.Blocked, label)
				} else {
					job.Failed = append(job.Failed, label)
				}
			}
			failures.Jobs = append(failures.Jobs, job)
			if outcome.setupClass != "" {
				if setupFailures == 0 {
					firstSetupPart, firstSetupClass, firstSetupPhase = j.part, outcome.setupClass, outcome.setupPhase
				}
				setupFailures++
			}
		}
		reports = append(reports, outcome.reports...)
	}
	if setupFailures > 0 && (setupFailures == len(failures.Jobs) || push.NamedOf > 0) {
		return BuildRead{State: BuildNoResult, Moved: moved, Evidence: recorded, Failures: failures,
			Reason: fmt.Sprintf("part %d failed before any test attempt (%s): %s", firstSetupPart, firstSetupClass, firstSetupPhase)}, nil
	}
	var universe []string
	if len(push.Named) > 0 {
		universe = testUniverse(inventory, p.Dropped)
	}
	read := BuildRead{State: BuildPassed, Moved: moved, Evidence: recorded, TargetReports: buildTargetBatch(s, push.N, p.Targets, universe, reports)}
	if len(failures.Jobs) > 0 {
		read.State, read.Failures = BuildFailed, failures
	}
	return read, nil
}

func buildPartTests(part buildPlanPart, inventory []buildTarget) []string {
	assigned := make(map[string]struct{}, len(part.Targets))
	for _, label := range part.Targets {
		assigned[label] = struct{}{}
	}
	var tests []string
	for _, target := range inventory {
		if _, ok := assigned[target.Label]; ok && target.Test {
			tests = append(tests, target.Label)
		}
	}
	slices.Sort(tests)
	return tests
}

func (t *BuildTester) jobLimit(jobs []*buildJobState, seen map[string]BuildJob, unbound *buildJobState) time.Time {
	var at time.Time
	for _, j := range jobs {
		var limit time.Time
		switch {
		case j == unbound:
			limit = seen[j.name].CompletedAt.Add(t.Settings.EndGrace)
		case t.ended(seen, j) || !j.created:
			continue
		case j.admitted:
			limit = j.admittedAt.Add(t.Settings.Deadline + t.Settings.EndGrace)
		default:
			limit = j.createdAt.Add(t.Settings.AdmitLimit)
		}
		if at.IsZero() || limit.Before(at) {
			at = limit
		}
	}
	return at
}

func (t *BuildTester) namedRunBase(ctx context.Context, s Staging, push StagingPush) (*BuildRunRef, error) {
	events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.NamedOf)
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		if e.Kind == BuildEvidence && e.Job == "" && e.Cause != nil && e.Cause.Unknown == BuildCausePendingSecondRun {
			return e.Base, nil
		}
	}
	return nil, nil
}

func (t *BuildTester) launch(ctx context.Context, s Staging, push int, job *preparedBuildJob, now time.Time) error {
	req := &job.req
	intent := BuildEvent{Kind: BuildJobIntent, Job: req.Name, Token: req.Token, Role: req.Role, Part: req.Part, Arch: req.Arch, At: now}
	if req.SecondRun {
		intent.Named, intent.Commit, intent.Base = req.Named, req.Commit, req.NamedBase
	}
	if err := t.append(ctx, s, push, intent); err != nil {
		if errors.Is(err, ErrBuildJobIntentExists) {
			return nil
		}
		return err
	}
	t.trackToken(buildRunKey(s.Repo, s.ID, push), req.Token)
	name, uid, err := t.Manager.CreateJob(ctx, job.body)
	switch {
	case err == nil && uid != "" && strings.HasPrefix(name, req.Name+"-"):
		return t.append(ctx, s, push, BuildEvent{Kind: BuildJobCreated, Job: req.Name, Name: name, UID: uid, OneShot: &job.oneShot, At: now})
	case err == nil || errors.Is(err, ErrBuildNoAnswer):
		reason := "the create got no answer"
		if err == nil {
			reason = fmt.Sprintf("the create's answer gave name %q and UID %q, not a name of prefix %s- and a UID", name, uid, req.Name)
		}
		return t.append(ctx, s, push, BuildEvent{Kind: BuildJobUnknown, Job: req.Name, Reason: reason, At: now})
	default:
		return t.append(ctx, s, push, BuildEvent{Kind: BuildJobLost, Job: req.Name, Reason: "the manager refused the create: " + err.Error(), At: now})
	}
}

func (t *BuildTester) readManagerJob(ctx context.Context, s Staging, push int, j *buildJobState, now time.Time, seen map[string]BuildJob) (bool, error) {
	if j.lost != "" {
		return false, nil
	}
	lose := func(reason string) (bool, error) {
		return true, t.append(ctx, s, push, BuildEvent{Kind: BuildJobLost, Job: j.name, Reason: reason, At: now})
	}
	refuse := func(cluster string) (bool, error) {
		reason := fmt.Sprintf("the manager placed the Job on cluster %q, which is not one of the workers Dispatch reads (%s)",
			cluster, strings.Join(slices.Sorted(maps.Keys(t.Workers)), ", "))
		return true, t.append(ctx, s, push, BuildEvent{Kind: BuildJobRefused, Job: j.name, Reason: reason, At: now})
	}
	if j.unknown || !j.created {
		return lose("the create's outcome is unknown, so a Job of its name and token is not Dispatch's")
	}
	if _, known := t.Workers[j.worker]; j.admitted && !known {
		return refuse(j.worker)
	}
	byToken, err := t.Manager.ListJobs(ctx, t.Settings.TokenLabel, j.token)
	if err != nil {
		return false, err
	}
	var job BuildJob
	switch {
	case len(byToken) == 0:
		observed, completed := t.completedManagerJob(j)
		if !completed {
			return lose("the manager holds no Job with its run token")
		}
		job = observed
	case len(byToken) != 1 || byToken[0].Name != j.jobName || byToken[0].UID != j.uid:
		names := make([]string, len(byToken))
		for i, b := range byToken {
			names[i] = b.Name + "/" + b.UID
		}
		return lose(fmt.Sprintf("the manager holds %d Jobs with its run token: %s", len(byToken), strings.Join(names, ", ")))
	default:
		var found bool
		if job, found, err = t.Manager.GetJob(ctx, j.jobName); err != nil {
			return false, err
		}
		if !found {
			observed, completed := t.completedManagerJob(j)
			if !completed {
				return lose("the Job is gone from the manager")
			}
			job = observed
		}
	}
	switch {
	case job.UID != j.uid:
		return lose(fmt.Sprintf("the manager's Job %s has UID %s, and Dispatch created %s", j.jobName, job.UID, j.uid))
	case job.Labels[t.Settings.TokenLabel] != j.token:
		return lose("the manager's Job carries another run token")
	case job.Failed:
		return lose(fmt.Sprintf("the Job ended Failed (%s)", job.FailedReason))
	case !job.DeletionAt.IsZero() && (!job.Complete || job.DeletionAt.Before(job.CompletedAt)):
		return lose("the manager's Job was marked for deletion before it completed")
	}
	w, found, err := t.Manager.Workload(ctx, j.uid)
	if err != nil {
		return false, err
	}
	moved := false
	if j.admitted {
		switch {
		case !found && !job.Complete:
			return lose("the manager Workload is gone after admission")
		case found && (!w.Admitted || !w.AdmittedAt.Equal(j.admittedAt) || w.Cluster != j.worker):
			return lose("the manager Workload's admission changed")
		}
	} else {
		if !found || !w.Admitted || w.Cluster == "" {
			if now.Sub(j.createdAt) >= t.Settings.AdmitLimit {
				if _, err := t.deleteOwn(ctx, s, push, j.jobName); err != nil {
					return false, err
				}
				return lose(fmt.Sprintf("the Job was not admitted within %s of its creation", t.Settings.AdmitLimit))
			}
			return false, nil
		}
		at := w.AdmittedAt
		if at.IsZero() {
			return lose("the manager Workload is admitted without an admission timestamp")
		}
		if at.Sub(j.createdAt) > t.Settings.AdmitLimit {
			if _, err := t.deleteOwn(ctx, s, push, j.jobName); err != nil {
				return false, err
			}
			return lose(fmt.Sprintf("the Job was admitted %s after its creation, past the limit of %s", at.Sub(j.createdAt), t.Settings.AdmitLimit))
		}
		if _, known := t.Workers[w.Cluster]; !known {
			return refuse(w.Cluster)
		}
		if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobAdmitted, Job: j.name, Worker: w.Cluster, At: at}); err != nil {
			return false, err
		}
		j.admitted, j.admittedAt, j.worker = true, at, w.Cluster
		moved = true
	}
	deadline := j.admittedAt.Add(t.Settings.Deadline)
	var reason string
	switch {
	case job.Complete:
		afterDeadline := job.CompletedAt.Sub(deadline)
		if job.CompletedAt.IsZero() || afterDeadline <= t.Settings.EndGrace {
			seen[j.name] = job
			return moved, nil
		}
		reason = fmt.Sprintf("the Job reached its terminal condition %s after its deadline, past the limit of %s", afterDeadline, t.Settings.EndGrace)
	case now.Sub(deadline) >= t.Settings.EndGrace:
		reason = fmt.Sprintf("the Job had no terminal condition %s after its deadline", t.Settings.EndGrace)
	default:
		return moved, nil
	}
	if _, err := t.deleteOwn(ctx, s, push, j.jobName); err != nil {
		return moved, err
	}
	return lose(reason)
}

func (t *BuildTester) ended(seen map[string]BuildJob, j *buildJobState) bool {
	job, ok := seen[j.name]
	return ok && job.Complete && !job.Failed && job.UID == j.uid
}

func (t *BuildTester) lose(ctx context.Context, s Staging, push int, jobs []*buildJobState, j *buildJobState, reason string, now time.Time) (BuildRead, error) {
	if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobLost, Job: j.name, Reason: reason, At: now}); err != nil {
		return BuildRead{}, err
	}
	return t.abandon(ctx, s, push, jobs, fmt.Sprintf("job %s is lost: %s", j.name, reason))
}

func (t *BuildTester) cleanupLost(ctx context.Context, s Staging, push int, run buildRunState, now time.Time) (BuildRead, error) {
	jobs := append([]*buildJobState{run.plan()}, run.parts()...)
	read, err := t.abandon(ctx, s, push, jobs, run.lost)
	if err != nil && ctx.Err() == nil && !now.Before(run.lostAt.Add(t.Settings.EndGrace)) {
		t.log().Warn("merge bot: advancing a lost build run after cleanup grace", "repo", s.Repo, "staging", s.ID, "push", push, "error", err)
		return read, nil
	}
	return read, err
}

func (t *BuildTester) abandon(ctx context.Context, s Staging, push int, jobs []*buildJobState, reason string) (BuildRead, error) {
	var cleanupErrors []error
	for _, j := range jobs {
		if j == nil || !j.created || j.unknown || j.deleted {
			continue
		}
		job, found, err := t.Manager.GetJob(ctx, j.jobName)
		if err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("cleanup read for Job %s: %w", j.jobName, err))
			continue
		}
		if !found || job.Complete || job.Failed {
			continue
		}
		if _, err := t.deleteOwn(ctx, s, push, j.jobName); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("cleanup delete for Job %s: %w", j.jobName, err))
		}
	}
	return BuildRead{State: BuildNoResult, Moved: true, Reason: reason}, errors.Join(cleanupErrors...)
}

func (read BuildRead) forDecision() BuildRead {
	if read.TargetReports == nil {
		if read.Replayed && !read.reportsRecorded && (read.State == BuildPassed || read.State == BuildFailed) {
			read.State = BuildNoResult
			read.Reason = "the accepted build has no recorded target reports"
		}
		return read
	}
	read.MissingTestOutputs = nil
	for _, report := range read.TargetReports.Reports {
		if report.MissingOutput {
			read.MissingTestOutputs = append(read.MissingTestOutputs, report.Target)
		}
	}
	if len(read.MissingTestOutputs) > 0 {
		read.MissingTestOutput = read.MissingTestOutputs[0]
		if read.State == BuildPassed {
			read.State = BuildNoResult
			read.Reason = "missing test output for " + read.MissingTestOutput
		}
	}
	return read
}

func (t *BuildTester) recordBuildResult(ctx context.Context, s Staging, push int, read BuildRead, dbNow time.Time, main bool) error {
	result := map[BuildReadState]string{BuildPassed: "passed", BuildFailed: "failed", BuildNoResult: "none"}[read.State]
	if result == "" || read.Replayed {
		return nil
	}
	e := BuildEvent{Kind: BuildResult, Result: result, Reason: read.Reason, At: dbNow, MissingTestOutput: read.MissingTestOutput,
		MissingTestOutputs: read.MissingTestOutputs}
	e.Bound = read.State == BuildPassed || read.State == BuildFailed
	if main {
		e.MainCommit, e.MainBase, e.MainTree = s.SHA, s.BaseSHA, s.Tree
		if read.State == BuildFailed {
			cause := FindCause(read.Failures.Jobs, nil)
			cause.Complete = cause.Complete && read.MissingTestOutput == ""
			e.Cause = &cause
		}
	} else if read.TargetReports != nil && read.State != BuildNoResult {
		if t.PublishTargetReports == nil {
			return errors.New("the build tester has no CI publisher for target reports")
		}
		body, err := json.Marshal(read.TargetReports)
		if err != nil {
			return err
		}
		e.TargetReportsDigest = sha256Hex(body)
		if err := t.PublishTargetReports(ctx, s.Repo, read.TargetReports.Run, read.TargetReports.Commit, body); err != nil {
			return fmt.Errorf("publish build target reports: %w", err)
		}
	}
	for _, evidence := range read.Evidence {
		evidence.At = dbNow
		if err := t.append(ctx, s, push, evidence); err != nil {
			return err
		}
	}
	for _, job := range read.Failures.Jobs {
		part := BuildFailedPart{Job: job.Name, File: job.Evidence.File, Failed: job.Failed, Blocked: job.Blocked, Tests: job.Tests}
		if job.Evidence.DecodeError != nil {
			part.DecodeError = job.Evidence.DecodeError.Error()
		}
		e.FailedParts = append(e.FailedParts, part)
	}
	if err := t.append(ctx, s, push, e); err != nil {
		return err
	}
	t.forgetRun(buildRunKey(s.Repo, s.ID, push))
	return nil
}

func (b *Bot) advanceMainBuild(ctx context.Context, store LandStore, repo string) error {
	intent, found, err := store.NextMainBuild(ctx, repo)
	if err != nil || !found {
		return err
	}
	ref := BuildRunRef{Staging: intent.Staging, Push: intent.Push}
	if intent.Kind != BuildMainIntent || intent.Repo != repo || intent.MainCommit == "" || intent.MainBase == "" ||
		intent.MainTree == "" || intent.MainCommit == intent.MainBase || !ref.valid() {
		return errors.New("the recorded main build has no exact commit, parent, tree or run")
	}
	s := Staging{Repo: repo, ID: intent.Staging, SHA: intent.MainCommit, BaseSHA: intent.MainBase, Tree: intent.MainTree}
	push := StagingPush{N: intent.Push, Ref: "refs/heads/main"}
	now := time.Now().UTC()
	t := b.BuildTester
	if t == nil {
		return errBuildTesterMissing
	}
	var read BuildRead
	for range StagingTransitionsPerStep {
		if read, err = t.Read(ctx, s, push, now); err != nil {
			return err
		}
		if read.State != BuildPending || !read.Moved {
			break
		}
	}
	read = read.forDecision()
	if err := t.recordBuildResult(ctx, s, push.N, read, now, true); err != nil {
		return err
	}
	if read.State == BuildNoResult && !read.Replayed {
		b.log().Warn("dispatch: merge bot: landed main build has no accepted result",
			"repo", repo, "commit", s.SHA, "base", s.BaseSHA, "tree", s.Tree, "staging", s.ID, "push", push.N,
			"outcome", "unknown", "reason", read.Reason)
	}
	return nil
}

func (t *BuildTester) step(ctx context.Context, b *Bot, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error) {
	read, err := t.Read(ctx, s, push, dbNow)
	if err != nil {
		return false, err
	}
	read = read.forDecision()
	if err := t.recordBuildResult(ctx, s, push.N, read, dbNow, false); err != nil {
		return false, err
	}
	if read.State != BuildPassed && read.State != BuildFailed && read.State != BuildNoResult {
		return read.Moved, nil
	}
	if !read.Replayed {
		read, err = t.Read(ctx, s, push, dbNow)
		if err != nil {
			return false, err
		}
		read = read.forDecision()
	}
	notReady, _, judged, pending := b.notReadyAtConclusion(ctx, s, push.Run)
	if pending {
		return false, errPeerReadPending
	}
	if !judged {
		return false, nil
	}
	result := GroupResult{Push: push, Attempt: push.N, At: dbNow, NotReady: notReady, Passed: read.State == BuildPassed,
		SecondRun: !t.SecondRuns || secondRunPushed(s, push), MissingOutput: read.MissingTestOutputs, MissingUnlisted: read.missingUnlisted(),
		TargetsUnlisted: read.TargetsUnlisted}
	if read.State != BuildPassed {
		result.RunAgain, result.RunAgainNamed = []string{BuildServiceWork}, []int{}
	}
	for _, job := range read.Failures.Jobs {
		result.Failed = append(append(result.Failed, job.Failed...), job.Blocked...)
	}
	switch read.State {
	case BuildFailed:
		if result.Cause, err = t.buildFailureCause(ctx, b.StagingGitHub, s, push, read, result, dbNow, cache); errors.Is(err, errPinnedBaseLost) {
			t.log().Warn("dispatch: merge bot: the base builds of a first run's cause stayed unreadable or changed; the staging stalls",
				"repo", s.Repo, "staging", s.ID, "push", push.N, "error", err)
			return b.endRun(ctx, s, GroupResult{Push: push, At: dbNow, Stalled: pinnedBaseStall})
		} else if errors.Is(err, ErrBuildCauseSuperseded) {
			return true, nil
		} else if err != nil {
			return false, err
		}
		if result.Cause.Unknown == BuildCausePendingSecondRun {
			if !secondRunDue(result) {
				return false, errPeerReadPending
			}
		} else {
			result.SecondRun = true
			if result.PriorUnknown, err = b.priorUnknown(ctx, s); err != nil {
				return false, err
			}
		}
	case BuildNoResult:
		t.log().Warn("dispatch: merge bot: build-service run has no result", "repo", s.Repo, "staging", s.ID, "push", push.N, "reason", read.Reason)
		result.NoResult = true
	}
	return b.endRun(ctx, s, result)
}

// BuildCausePendingSecondRun identifies an interim cause that records the base comparison.
const BuildCausePendingSecondRun = "the failed tests run once more at the same commit before a cause is judged"

// ErrBuildCauseSuperseded is the journal's refusal to finalize an interim cause after a later push
// of the staging: the second run, or another push, follows the run whose cause was to be finalized.
var ErrBuildCauseSuperseded = errors.New("a later push of the staging follows the run whose cause was to be finalized")

const pinnedBaseStall = "for 30 minutes after the first run's result, the base builds that its cause compared stayed unreadable or no longer gave the failures that it left out, so no cause could keep the failures that the base already has"

var errPinnedBaseLost = errors.New(pinnedBaseStall)

func pinnedBaseError(err error, age time.Duration) error {
	if age < StagingStallAfter {
		return err
	}
	return fmt.Errorf("%w: %w", errPinnedBaseLost, err)
}

func sameOmissions(a, b []OmittedTarget) bool {
	keys := func(list []OmittedTarget) []string {
		out := make([]string, len(list))
		for i, o := range list {
			out[i] = o.Job + "\x00" + o.Label
		}
		return slices.Compact(slices.Sorted(slices.Values(out)))
	}
	return slices.Equal(keys(a), keys(b))
}

func (t *BuildTester) buildFailureCause(ctx context.Context, reads CauseReads, s Staging, push StagingPush, read BuildRead, r GroupResult, dbNow time.Time, cache *causeCache) (Cause, error) {
	placeholder := read.Cause != nil && read.Cause.Unknown == BuildCausePendingSecondRun
	if read.Cause != nil {
		r.Cause = *read.Cause
		if !placeholder || secondRunDue(r) {
			return *read.Cause, nil
		}
	}
	var age time.Duration
	if !read.ResultAt.IsZero() {
		age = dbNow.Sub(read.ResultAt)
	}
	var base []BaseFile
	var baseBuild *BuildRunRef
	if read.Failures.hasFailureRecords() {
		var err error
		if placeholder {
			var unread []BuildRunRef
			if base, baseBuild, unread, err = t.baseFilesAt(ctx, s, read.Cause.BaseBuilds); err == nil && len(unread) > 0 {
				err = fmt.Errorf("the full build on main at the base %s (staging %s, push %d) that the first run's cause compared gives no result there", s.BaseSHA, unread[0].Staging, unread[0].Push)
			}
			if err != nil {
				return Cause{}, pinnedBaseError(err, age)
			}
		} else if base, baseBuild, err = t.buildBaseFiles(ctx, s); err != nil {
			if age < StagingStallAfter {
				return Cause{}, err
			}
			t.log().Warn("dispatch: merge bot: the base's full builds stayed unread; the cause leaves out no failure of the base",
				"repo", s.Repo, "staging", s.ID, "push", push.N, "error", err)
		}
	}
	if placeholder && !sameOmissions(read.Failures.StagingCause(nil, base).Omitted, read.Cause.Omitted) {
		return Cause{}, pinnedBaseError(errors.New("the base builds that the first run's cause names no longer give the failures that it left out"), age)
	}
	var changes []MemberChange
	changesRead := false
	readChanges := func() error {
		changesRead = true
		if !read.Failures.usesMemberChanges() {
			return nil
		}
		members := make([]QueueEntry, len(s.Members))
		for i, m := range s.Members {
			members[i] = QueueEntry{Number: m.Number, Head: m.Head}
		}
		var err error
		changes, err = causeMemberChanges(ctx, reads, s.Repo, members, cache)
		return err
	}
	causeOf := func() Cause {
		cause := read.Failures.StagingCause(changes, base)
		cause.Complete = cause.Complete && read.MissingTestOutput == ""
		return cause
	}
	if read.Failures.noResultNeedsMembers() {
		if err := readChanges(); err != nil {
			return Cause{}, err
		}
	}
	r.Cause = causeOf()
	cause := r.Cause
	switch {
	case secondRunDue(r):
		cause = Cause{Unknown: BuildCausePendingSecondRun, BaseRuns: r.Cause.BaseRuns, BaseBuilds: r.Cause.BaseBuilds, Omitted: r.Cause.Omitted}
	case !changesRead:
		if err := readChanges(); err != nil {
			return Cause{}, err
		}
		cause = causeOf()
	}
	return t.Journal.RecordBuildCause(ctx, BuildEvent{Repo: s.Repo, Staging: s.ID, Push: push.N, Cause: &cause, Base: baseBuild, At: dbNow,
		FinalizesCause: placeholder})
}

func (f RunFailures) noResultNeedsMembers() bool {
	return slices.ContainsFunc(f.Jobs, func(job FailedJob) bool {
		file := job.Evidence.File
		return file != nil && file.noResultReadsMembers()
	})
}
