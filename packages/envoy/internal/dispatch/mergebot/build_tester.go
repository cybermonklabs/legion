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

	mu      sync.Mutex
	watched buildWatched
	sending sync.Mutex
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

// BuildRead is a run's state after one step.
type BuildRead struct {
	State             BuildReadState
	Moved             bool
	Reason            string
	Failures          RunFailures
	Evidence          []BuildEvent
	TargetReports     *BuildTargetReportBatch
	Cause             *Cause
	MissingTestOutput string
	Replayed          bool
	ReadAgainAt       time.Time
	reportsRecorded   bool
}

func replayResult(events []BuildEvent) (BuildRead, bool) {
	for i, e := range events {
		if e.Kind != BuildResult {
			continue
		}
		read := BuildRead{Reason: e.Reason, Cause: e.Cause, MissingTestOutput: e.MissingTestOutput, Replayed: true,
			reportsRecorded: e.TargetReportsDigest != ""}
		switch e.Result {
		case "passed":
			read.State = BuildPassed
		case "failed":
			read.State = BuildFailed
			for _, part := range e.FailedParts {
				evidence := FailedTargetEvidence{File: part.File}
				if part.DecodeError != "" {
					evidence = FailedTargetEvidence{DecodeError: errors.New(part.DecodeError)}
				}
				read.Failures.Jobs = append(read.Failures.Jobs, FailedJob{Name: part.Job, Evidence: evidence})
			}
			for _, recorded := range events[i+1:] {
				if recorded.Kind == BuildEvidence && recorded.Job == "" && recorded.Cause != nil {
					read.Cause = recorded.Cause
					break
				}
			}
		default:
			read.State = BuildNoResult
		}
		return read, true
	}
	return BuildRead{}, false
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
		if object.Name == BuildFailedObject && object.Generation > 0 {
			event.FailedTargetsURL = failedTargetObjectLink(t.Settings, j.name, object)
			break
		}
	}
	return event
}

// Read moves the run of the staging's push one step and gives its state.
func (t *BuildTester) Read(ctx context.Context, s Staging, push StagingPush, now time.Time) (result BuildRead, err error) {
	if len(t.Workers) == 0 {
		return BuildRead{}, errors.New("build service: no worker reader; the tester watches each worker for the copies and pods of its Jobs")
	}
	key := buildRunKey(s.Repo, s.ID, push.N)
	events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
	if err != nil {
		return BuildRead{}, err
	}
	run := foldBuildEvents(events)
	if read, ok := replayResult(events); ok {
		t.forget(key, run)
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
	plan := run.plan()
	if plan == nil {
		job := preparedBuildJob{req: buildJobRequest{Role: BuildRolePlan, Arch: "amd64"}}
		if err := t.Settings.bindJobRequest(s, push.N, &job.req); err != nil {
			return BuildRead{}, err
		}
		job.body, err = t.Settings.renderJob(job.req)
		if err != nil {
			return BuildRead{}, err
		}
		if err := t.launch(ctx, s, push.N, &job, now); err != nil {
			return BuildRead{}, err
		}
		return BuildRead{Moved: true}, nil
	}
	due, again, observed := t.due(key, run, now)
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
	pending := func() (BuildRead, error) {
		again := t.jobLimit(jobs, seen)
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
			sent, hold, err := t.sendHeldParts(ctx, s, push, plan, jobs[1:], seen, now)
			if errors.Is(err, errBuildSendBusy) {
				return t.sendBusy(key, moved), nil
			}
			if err != nil {
				return BuildRead{}, err
			}
			if err := t.recordHold(ctx, s, push.N, run, sent, hold, now); err != nil {
				return BuildRead{}, err
			}
			if sent {
				t.readAgain(key)
				return BuildRead{Moved: true}, nil
			}
			read, err := pending()
			if hold.waiting > 0 {
				t.hold(key)
			}
			return read, err
		}
	}
	parts := run.parts()
	budget := t.Settings.MaxRunBytes
	resultsBy := t.resultReadLimit(jobs, seen)
	readResult := func(j *buildJobState, need []string) (buildJobResult, string, error) {
		result, why, err := t.readJobResult(ctx, s, j, need, &budget)
		by := resultsBy
		if j.role == BuildRolePlan && t.Settings.MaxRunningParts > 0 && ctx.Err() == nil {
			if err == nil {
				t.planReadAnswered(key)
			} else if since := t.planReadRefused(key, now).Add(t.Settings.EndGrace); since.After(by) {
				by = since
			}
		}
		if err == nil || ctx.Err() != nil || now.Before(by) {
			return result, why, err
		}
		events, journalErr := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
		if journalErr != nil {
			return result, why, errors.Join(err, journalErr)
		}
		if _, decided := replayResult(events); decided || len(foldBuildEvents(events).parts()) != len(parts) {
			return result, why, err
		}
		return buildJobResult{}, fmt.Sprintf("the bucket still refused to read the Job's results at %s, the run's limit for refused reads: %v",
			by.UTC().Format(time.RFC3339), err), nil
	}
	planRead, err := t.readPlan(s, plan, readResult)
	if err != nil {
		return BuildRead{}, err
	}
	if planRead.lost != "" {
		return t.lose(ctx, s, push.N, jobs, plan, planRead.lost, now)
	}
	planEvidence, p := planRead.evidence, planRead.plan
	rejectPlan := func(reason string) (BuildRead, error) {
		read, err := t.abandon(ctx, s, push.N, jobs, reason)
		if err == nil {
			read.Evidence = []BuildEvent{t.evidenceOf(plan, planEvidence)}
		}
		return read, err
	}
	if planRead.rejected != "" {
		return rejectPlan(planRead.rejected)
	}
	if len(parts) == 0 || t.Settings.MaxRunningParts > 0 && len(parts) < len(p.Parts) {
		sent, hold, rejected, err := t.sendParts(ctx, s, push, plan.name, planRead, parts, now)
		if errors.Is(err, errBuildSendBusy) {
			return t.sendBusy(key, moved), nil
		}
		if err != nil {
			return BuildRead{}, err
		}
		if rejected != "" {
			return rejectPlan(rejected)
		}
		if err := t.recordHold(ctx, s, push.N, run, sent, hold, now); err != nil {
			return BuildRead{}, err
		}
		if hold.waiting > 0 && !sent {
			read, err := pending()
			t.hold(key)
			return read, err
		}
		t.readAgain(key)
		return BuildRead{Moved: true}, nil
	}
	if len(parts) != len(p.Parts) {
		return t.abandon(ctx, s, push.N, jobs, fmt.Sprintf("the journal holds %d part Jobs for a plan of %d parts", len(parts), len(p.Parts)))
	}
	evidence := make([]buildJobResult, len(parts))
	for i, j := range parts {
		result, why, err := readResult(j, []string{BuildPartObject, BuildBEPObject, BuildExitObject, buildTargetTags})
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
			failures.Jobs = append(failures.Jobs, FailedJob{Name: j.name, Evidence: outcome.evidence})
			if outcome.setupClass != "" {
				if setupFailures == 0 {
					firstSetupPart, firstSetupClass, firstSetupPhase = j.part, outcome.setupClass, outcome.setupPhase
				}
				setupFailures++
			}
		}
		reports = append(reports, outcome.reports...)
	}
	if setupFailures > 0 && setupFailures == len(failures.Jobs) {
		return BuildRead{State: BuildNoResult, Moved: moved, Evidence: recorded, Failures: failures,
			Reason: fmt.Sprintf("part %d failed before any test attempt (%s): %s", firstSetupPart, firstSetupClass, firstSetupPhase)}, nil
	}
	read := BuildRead{State: BuildPassed, Moved: moved, Evidence: recorded, TargetReports: buildTargetBatch(s, push.N, p.Targets, reports)}
	if len(failures.Jobs) > 0 {
		read.State, read.Failures = BuildFailed, failures
	}
	return read, nil
}

type buildPlanRead struct {
	evidence  buildJobResult
	plan      buildPlan
	inventory []buildTarget
	lost      string
	rejected  string
}

func (t *BuildTester) readPlan(s Staging, plan *buildJobState, read func(*buildJobState, []string) (buildJobResult, string, error)) (buildPlanRead, error) {
	var out buildPlanRead
	var err error
	out.evidence, out.lost, err = read(plan, []string{BuildPlanObject, BuildInventoryObject})
	if err != nil || out.lost != "" {
		return out, err
	}
	if err := json.Unmarshal(out.evidence.objects[BuildPlanObject], &out.plan); err != nil {
		out.rejected = "plan.json does not decode: " + err.Error()
		return out, nil
	}
	if err := json.Unmarshal(out.evidence.objects[BuildInventoryObject], &out.inventory); err != nil {
		out.rejected = "target inventory does not decode: " + err.Error()
		return out, nil
	}
	if out.evidence.manifest.TargetsSHA256 != out.plan.TargetsSHA256 {
		out.rejected = "the plan's manifest gives another list digest than plan.json"
		return out, nil
	}
	if why := checkPlan(s, t.Settings, out.plan, out.inventory, t.Settings.Parts); why != "" {
		out.rejected = "the plan is inconsistent: " + why
	}
	return out, nil
}

// buildHold is what a read held back for MaxRunningParts: running counts the tester's part Jobs
// that run on the manager with the ones the read sent, and waiting the run's parts it left unsent.
type buildHold struct {
	running, waiting int
}

func (t *BuildTester) sendBusy(key string, moved bool) BuildRead {
	t.readAgain(key)
	return BuildRead{Moved: moved}
}

var errBuildSendBusy = errors.New("another process sends part Jobs")

// sendParts creates the Jobs of the plan's parts that the run's journal holds no Job of, in the
// plan's order. It renders every part it has not sent before it sends any, and a part that cannot
// be rendered sends nothing and gives the reason the plan is refused. Where MaxRunningParts is set,
// it sends only while fewer than that many of the tester's part Jobs run on the manager, across
// every run and staging (BUILD's load cap, INFRA-7964), and hold gives the parts it left unsent.
// Each part's intent records the plan's number of parts, so a later read knows from the journal
// whether any part is left.
func (t *BuildTester) sendParts(ctx context.Context, s Staging, push StagingPush, planJob string, pr buildPlanRead, parts []*buildJobState, now time.Time) (sent bool, hold buildHold, rejected string, err error) {
	created := make(map[int]bool, len(parts))
	for _, j := range parts {
		created[j.part] = true
	}
	var prepared []preparedBuildJob
	for _, part := range pr.plan.Parts {
		if created[part.Part] {
			continue
		}
		job := preparedBuildJob{req: buildJobRequest{Role: BuildRolePart, Part: part.Part, Arch: part.Arch, PlanJob: planJob,
			Ref: push.Ref, TargetsSHA256: pr.plan.TargetsSHA256, Labels: part.Targets}, planParts: len(pr.plan.Parts)}
		if err := t.Settings.bindJobRequest(s, push.N, &job.req); err != nil {
			return false, buildHold{}, "", err
		}
		if job.body, err = t.Settings.renderJob(job.req); err != nil {
			return false, buildHold{}, fmt.Sprintf("part %d (%s) cannot be rendered; affected tests %q: %v",
				part.Part, part.Arch, buildPartTests(part, pr.inventory), err), nil
		}
		prepared = append(prepared, job)
	}
	if t.Settings.MaxRunningParts == 0 || len(prepared) == 0 {
		for i := range prepared {
			if err := t.launch(ctx, s, push.N, &prepared[i], now); err != nil {
				return false, buildHold{}, "", err
			}
		}
		return len(prepared) > 0, buildHold{}, "", nil
	}
	t.sending.Lock()
	defer t.sending.Unlock()
	took, err := t.Journal.TryBuildSend(ctx, func(ctx context.Context) error {
		sent, hold, err = t.sendWithinCap(ctx, s, push, prepared, now)
		return err
	})
	if err == nil && !took {
		err = errBuildSendBusy
	}
	return sent, hold, "", err
}

func (t *BuildTester) sendWithinCap(ctx context.Context, s Staging, push StagingPush, prepared []preparedBuildJob, now time.Time) (moved bool, hold buildHold, err error) {
	events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
	if err != nil {
		return false, buildHold{}, err
	}
	run := foldBuildEvents(events)
	if _, decided := replayResult(events); decided || run.lost != "" {
		return true, buildHold{}, nil
	}
	created := map[int]bool{}
	for _, j := range run.parts() {
		created[j.part] = true
	}
	unsent := slices.DeleteFunc(slices.Clone(prepared), func(job preparedBuildJob) bool { return created[job.req.Part] })
	running, err := t.runningParts(ctx)
	if err != nil {
		return false, buildHold{}, err
	}
	free := min(max(t.Settings.MaxRunningParts-running, 0), len(unsent))
	hold = buildHold{running: running + free, waiting: len(unsent) - free}
	for i := range unsent[:free] {
		if err := t.launch(ctx, s, push.N, &unsent[i], now); err != nil {
			return false, hold, err
		}
	}
	return len(unsent) < len(prepared) || free > 0, hold, nil
}

// recordHold journals parts_held, and logs one line with the count, the cap and the parts left,
// when the read starts to hold parts back: when it sent parts and left others, or when the run's
// journal does not yet say that it holds them. A read that holds the same parts again writes
// nothing, so a held run, which each end of a Job reads again, says so once per hold, also after
// a restart.
func (t *BuildTester) recordHold(ctx context.Context, s Staging, push int, run buildRunState, sent bool, hold buildHold, now time.Time) error {
	if hold.waiting == 0 || run.held && !sent {
		return nil
	}
	limit := t.Settings.MaxRunningParts
	if err := t.append(ctx, s, push, BuildEvent{Kind: BuildPartsHeld, Running: hold.running, MaxRunningParts: limit, Waiting: hold.waiting, At: now}); err != nil {
		return err
	}
	t.log().Info("merge bot: the build run holds part Jobs back for max_running_parts", "repo", s.Repo, "staging", s.ID, "push", push,
		"running", hold.running, "max_running_parts", limit, "waiting", hold.waiting)
	return nil
}

func (t *BuildTester) runningParts(ctx context.Context) (int, error) {
	intents, err := t.Journal.UnfinishedBuildIntents(ctx)
	if err != nil {
		return 0, err
	}
	plans := map[string]bool{}
	for _, e := range intents {
		if e.Role == BuildRolePlan && e.Token != "" {
			plans[e.Token] = true
		}
	}
	listed, err := t.Manager.ListWatch(ctx, BuildWatchQuery{Resource: BuildWatchJobs, Label: t.Settings.TokenLabel})
	if err != nil {
		return 0, err
	}
	running := 0
	for _, o := range listed.Objects {
		if j := o.Job; j != nil && o.Token != "" && !plans[o.Token] && j.holdsSlot() {
			running++
		}
	}
	return running, nil
}

// sendHeldParts sends the plan's next parts while the run waits for its Jobs, where
// MaxRunningParts held them back. It counts from the journal and the manager's Jobs alone, so a
// new process holds the same parts back. Where the run's journal holds a Job of each of the plan's
// parts, it reads nothing. Otherwise it reads the plan's result, which ended before any part was
// sent, again; where that result or plan is not accepted, it sends nothing, and the read after the
// run's Jobs end judges the plan. hold gives the parts left unsent because the tester's part Jobs
// fill MaxRunningParts.
func (t *BuildTester) sendHeldParts(ctx context.Context, s Staging, push StagingPush, plan *buildJobState, parts []*buildJobState, seen map[string]BuildJob, now time.Time) (sent bool, hold buildHold, err error) {
	limit := t.Settings.MaxRunningParts
	if limit == 0 || len(parts) == 0 || len(parts) > t.Settings.Parts || !buildPartsLeft(parts) || !t.ended(seen, plan) {
		return false, buildHold{}, nil
	}
	running := 0
	for _, j := range parts {
		if !t.ended(seen, j) {
			running++
		}
	}
	if running >= limit {
		return false, buildHold{}, nil
	}
	budget := t.Settings.MaxRunBytes
	pr, err := t.readPlan(s, plan, func(j *buildJobState, need []string) (buildJobResult, string, error) {
		return t.readJobResult(ctx, s, j, need, &budget)
	})
	if err != nil || pr.lost != "" || pr.rejected != "" {
		return false, buildHold{}, err
	}
	sent, hold, _, err = t.sendParts(ctx, s, push, plan.name, pr, parts, now)
	return sent, hold, err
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

func (t *BuildTester) jobLimit(jobs []*buildJobState, seen map[string]BuildJob) time.Time {
	var at time.Time
	for _, j := range jobs {
		var limit time.Time
		switch {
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

func (t *BuildTester) resultReadLimit(jobs []*buildJobState, seen map[string]BuildJob) time.Time {
	var at time.Time
	for _, j := range jobs {
		completed := seen[j.name].CompletedAt
		if completed.IsZero() {
			completed = j.admittedAt.Add(t.Settings.Deadline)
		}
		if limit := completed.Add(t.Settings.EndGrace); limit.After(at) {
			at = limit
		}
	}
	return at
}

func (t *BuildTester) launch(ctx context.Context, s Staging, push int, job *preparedBuildJob, now time.Time) error {
	req := &job.req
	limits := t.Settings.WithDefaults().jobLimits()
	if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobIntent, Job: req.Name, Token: req.Token, Role: req.Role, Part: req.Part, Arch: req.Arch, PlanParts: job.planParts, At: now, Limits: &limits}); err != nil {
		if errors.Is(err, ErrBuildJobIntentExists) || errors.Is(err, ErrBuildRunEnded) {
			return nil
		}
		return err
	}
	t.trackToken(buildRunKey(s.Repo, s.ID, push), req.Token)
	name, uid, err := t.Manager.CreateJob(ctx, job.body)
	switch {
	case err == nil && uid != "" && strings.HasPrefix(name, req.Name+"-"):
		err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobCreated, Job: req.Name, Name: name, UID: uid, At: now})
		if errors.Is(err, ErrBuildRunEnded) {
			if err := t.Manager.DeleteJob(ctx, name, uid); err != nil {
				return fmt.Errorf("delete Job %s of a push whose run ended: %w", name, err)
			}
			return nil
		}
		return err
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
	return BuildRead{State: BuildNoResult, Moved: true, Reason: reason}, t.deleteUnended(ctx, s, push, jobs)
}

// deleteUnended deletes each of the run's Jobs that Dispatch created and that has not ended on
// the manager, by the own-Jobs rules of DeleteOwnJob, which refuse and journal any Job of the
// name that is not Dispatch's create.
func (t *BuildTester) deleteUnended(ctx context.Context, s Staging, push int, jobs []*buildJobState) error {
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
	return errors.Join(cleanupErrors...)
}

func (t *BuildTester) abandonUnended(ctx context.Context, s Staging, push int, run buildRunState) {
	if _, err := t.abandon(ctx, s, push, append([]*buildJobState{run.plan()}, run.parts()...), unendedBuildReason); err != nil {
		t.log().Warn("merge bot: a build run lost at its test limit kept Jobs that the bot could not delete",
			"repo", s.Repo, "staging", s.ID, "push", push, "error", err)
	}
	t.forgetRun(buildRunKey(s.Repo, s.ID, push))
}

const unendedBuildReason = "the build had no result within its test limit"

func (read BuildRead) forDecision() BuildRead {
	if read.TargetReports == nil {
		if read.Replayed && !read.reportsRecorded && (read.State == BuildPassed || read.State == BuildFailed) {
			read.State = BuildNoResult
			read.Reason = "the accepted build has no recorded target reports"
		}
		return read
	}
	for _, report := range read.TargetReports.Reports {
		if report.MissingOutput {
			read.MissingTestOutput = report.Target
			if read.State == BuildPassed {
				read.State = BuildNoResult
				read.Reason = "missing test output for " + report.Target
			}
			break
		}
	}
	return read
}

func (t *BuildTester) recordBuildResult(ctx context.Context, s Staging, push int, read BuildRead, dbNow time.Time, main bool) error {
	result := map[BuildReadState]string{BuildPassed: "passed", BuildFailed: "failed", BuildNoResult: "none"}[read.State]
	if result == "" || read.Replayed {
		return nil
	}
	e := BuildEvent{Kind: BuildResult, Result: result, Reason: read.Reason, At: dbNow, MissingTestOutput: read.MissingTestOutput}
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
		part := BuildFailedPart{Job: job.Name, File: job.Evidence.File}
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

// BuildReadStampEvery is how often at most the bots stamp a push with a good read of its build
// (RecordBuildRead): well inside StagingStallAfter, so that a build some bot reads never reaches
// its stall.
const BuildReadStampEvery = time.Minute

func (t *BuildTester) step(ctx context.Context, b *Bot, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error) {
	t.forgetEarlierPushes(s)
	read, err := t.Read(ctx, s, push, dbNow)
	if err != nil {
		return false, err
	}
	if dbNow.Sub(push.BuildReadAt) >= BuildReadStampEvery {
		if err := b.Stagings.RecordBuildRead(ctx, s.Repo, s.ID, push.N); err != nil {
			t.log().Warn("dispatch: merge bot: could not record a good read of the build", "repo", s.Repo, "staging", s.ID, "push", push.N, "error", err)
		}
	}
	read = read.forDecision()
	if err := t.recordBuildResult(ctx, s, push.N, read, dbNow, false); err != nil {
		return false, err
	}
	switch read.State {
	case BuildPassed:
		return b.endStaging(ctx, s, push.N, push.Run, StagingPassed, nil, nil)
	case BuildFailed:
		cause, err := t.buildFailureCause(ctx, b.StagingGitHub, s, push, read, dbNow, cache)
		if err != nil {
			return false, err
		}
		return b.endBuildFailure(ctx, s, push, cause, dbNow)
	case BuildNoResult:
		t.log().Warn("dispatch: merge bot: build-service run has no result", "repo", s.Repo, "staging", s.ID, "push", push.N, "reason", read.Reason)
		return b.cancelStaging(ctx, s, push, []string{BuildServiceWork}, []int{}, PushRunsAgain)
	}
	return read.Moved, nil
}

func (t *BuildTester) buildFailureCause(ctx context.Context, reads CauseReads, s Staging, push StagingPush, read BuildRead, dbNow time.Time, cache *causeCache) (Cause, error) {
	if read.Cause != nil {
		return *read.Cause, nil
	}
	members := make([]QueueEntry, len(s.Members))
	for i, m := range s.Members {
		members[i] = QueueEntry{Number: m.Number, Head: m.Head}
	}
	var changes []MemberChange
	if read.Failures.usesMemberChanges() {
		var err error
		if changes, err = causeMemberChanges(ctx, reads, s.Repo, members, cache); err != nil {
			return Cause{}, err
		}
	}
	var base []BaseFile
	if read.Failures.hasFailureRecords() {
		base = t.buildBaseFiles(ctx, s)
	}
	cause := read.Failures.StagingCause(changes, base)
	cause.Complete = cause.Complete && read.MissingTestOutput == ""
	return t.Journal.RecordBuildCause(ctx, BuildEvent{Repo: s.Repo, Staging: s.ID, Push: push.N, Cause: &cause, At: dbNow})
}

func (b *Bot) endBuildFailure(ctx context.Context, s Staging, push StagingPush, cause Cause, dbNow time.Time) (bool, error) {
	record, verdict := runCauseOf(RunCause{Repo: s.Repo, Run: push.Run, Attempt: max(push.N, 1), GroupSHA: s.SHA, At: dbNow}, cause)
	switch verdict {
	case CauseLands:
		return b.endStaging(ctx, s, push.N, push.Run, StagingLands, nil, nil)
	case CauseRunsAgain:
		return b.cancelStaging(ctx, s, push, []string{BuildServiceWork}, []int{}, PushRunsAgain)
	case CauseLeaves:
		var left []StagingLeft
		for _, number := range record.Named {
			if m, ok := memberNumber(s.Members, number); ok {
				target := namingTarget(cause, number)
				l := stagingLeft(s, m, LeftOwnFailure, push.Run, target.Label, nil)
				l.Log = target.Log
				left = append(left, l)
			}
		}
		return b.endStaging(ctx, s, push.N, push.Run, StagingLeaves, left, nil)
	}
	halves := splitStaging(s.Members)
	if len(halves) < 2 {
		if cause.Unknown == "" && !cause.Complete {
			numbers := make([]int, len(s.Members))
			for i, m := range s.Members {
				numbers[i] = m.Number
			}
			return b.endStaging(ctx, s, push.N, push.Run, StagingLeaves, stagingLefts(s, numbers, LeftFailedAlone, push.Run, strings.Join(record.Tests, ", "), nil), nil)
		}
		reason, namesOnlyMembers := cause.Unknown, cause.UnknownNamesOnlyMembers
		if reason == "" {
			reason, namesOnlyMembers = "the failed targets do not identify a unique responsible member of this unit", true
		}
		ended, err := b.Stagings.EndUnknownStaging(ctx, s.Repo, s.ID, push.N, push.Run, reason, namesOnlyMembers, b.endMode(s), b.departureIssueChanges(s))
		b.retireBuild(ctx, s, ended, err)
		return stagingCAS(ended, err)
	}
	return b.endStaging(ctx, s, push.N, push.Run, StagingSplits, nil, halves)
}
