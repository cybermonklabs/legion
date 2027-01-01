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
	// sending holds the count of running part Jobs and the creates that it allows together, so
	// two runs read at once do not both take the last slot of MaxRunningParts.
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
		if !e.ReplayableResult() {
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
	if run.plan() == nil || run.inventory() == nil {
		if err := t.launchPlanning(ctx, s, push.N, run, now); err != nil {
			return BuildRead{}, err
		}
		return BuildRead{Moved: true}, nil
	}
	plan, inventory := run.plan(), run.inventory()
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
		plan, inventory = run.plan(), run.inventory()
	}
	if !due {
		return BuildRead{Moved: moved, ReadAgainAt: again}, nil
	}
	seen := map[string]BuildJob{}
	jobs := run.planned()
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
		plan, inventory = run.plan(), run.inventory()
		jobs = run.planned()
	}
	if run.lost != "" {
		return t.cleanupLost(ctx, s, push.N, run, now)
	}
	if j, why := deletedWorkerCopy(run, observed, seen); j != nil {
		return t.lose(ctx, s, push.N, jobs, j, why, now)
	}
	for _, j := range jobs {
		if !t.ended(seen, j) {
			sent, hold, err := t.sendHeldParts(ctx, s, push, plan, inventory, run.parts(), seen, now)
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
			read, err := pending(nil)
			if hold.waiting > 0 {
				t.hold(key)
			}
			return read, err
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
	plan, inventory = run.plan(), run.inventory()
	parts := run.parts()
	jobs = run.planned()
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
	planRead, err := t.readPlan(ctx, s, plan, inventory, bindings, &budget)
	if err != nil {
		return BuildRead{}, err
	}
	if planRead.lost != "" {
		return t.lose(ctx, s, push.N, jobs, planRead.lostJob, planRead.lost, now)
	}
	p := planRead.plan
	planEvidence := []BuildEvent{t.evidenceOf(plan, planRead.evidence), t.evidenceOf(inventory, planRead.inventoryEvidence)}
	rejectPlan := func(reason string) (BuildRead, error) {
		read, err := t.abandon(ctx, s, push.N, jobs, reason)
		if err == nil {
			read.Evidence = planEvidence
		}
		return read, err
	}
	if planRead.rejected != "" {
		return rejectPlan(planRead.rejected)
	}
	if len(parts) == 0 || t.Settings.MaxRunningParts > 0 && len(parts) < len(p.Parts) {
		sent, hold, rejected, err := t.sendParts(ctx, s, push, plan.name, planRead, parts, now)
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
			read, err := pending(nil)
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
	recorded := make([]BuildEvent, 0, len(parts)+len(planEvidence))
	recorded = append(recorded, planEvidence...)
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

// buildPlanRead is the read result of the plan Job and the inventory Job. lost says why the result
// of lostJob is not that Job's, and rejected says why the plan is refused.
type buildPlanRead struct {
	evidence          buildJobResult
	inventoryEvidence buildJobResult
	plan              buildPlan
	inventory         []buildTarget
	lost              string
	lostJob           *buildJobState
	rejected          string
}

// readPlan reads the plan of the ended plan Job and the target inventory of the ended inventory
// Job, each bound in bindings, and checks the plan against the inventory.
func (t *BuildTester) readPlan(ctx context.Context, s Staging, plan, inventory *buildJobState, bindings map[string]buildResultBinding, budget *int64) (buildPlanRead, error) {
	var out buildPlanRead
	var err error
	if out.evidence, out.lost, err = t.readJobResult(ctx, s, plan, bindings[plan.name], []string{BuildPlanObject}, budget); err != nil || out.lost != "" {
		out.lostJob = plan
		return out, err
	}
	if out.inventoryEvidence, out.lost, err = t.readJobResult(ctx, s, inventory, bindings[inventory.name], []string{BuildInventoryObject}, budget); err != nil || out.lost != "" {
		out.lostJob = inventory
		return out, err
	}
	if err := json.Unmarshal(out.evidence.objects[BuildPlanObject], &out.plan); err != nil {
		out.rejected = "plan.json does not decode: " + err.Error()
		return out, nil
	}
	if err := json.Unmarshal(out.inventoryEvidence.objects[BuildInventoryObject], &out.inventory); err != nil {
		out.rejected = "target inventory does not decode: " + err.Error()
		return out, nil
	}
	if out.evidence.manifest.TargetsSHA256 != out.plan.TargetsSHA256 {
		out.rejected = "the plan's manifest gives another list digest than plan.json"
		return out, nil
	}
	labels := make([]string, len(out.inventory))
	for i, target := range out.inventory {
		labels[i] = target.Label
	}
	if out.inventoryEvidence.manifest.TargetsSHA256 != targetsSHA256(labels) {
		out.rejected = "the inventory's manifest gives another list digest than all-targets.json"
		return out, nil
	}
	if why := checkPlan(s, t.Settings, out.plan, out.inventory, t.Settings.Parts, t.Settings.platforms()); why != "" {
		out.rejected = "the plan is inconsistent: " + why
	}
	return out, nil
}

// buildHold is what a read held back for MaxRunningParts: running counts the tester's part Jobs
// that run on the manager with the ones the read sent, and waiting the run's parts it left unsent.
type buildHold struct {
	running, waiting int
}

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
			Ref: push.Ref, TargetsSHA256: pr.plan.TargetsSHA256, Labels: part.Targets, Platforms: pr.plan.Platforms}, planParts: len(pr.plan.Parts)}
		if err := t.Settings.bindJobRequest(s, push.N, &job.req); err != nil {
			return false, buildHold{}, "", err
		}
		if job.body, job.oneShot, err = t.Settings.renderJob(job.req); err != nil {
			return false, buildHold{}, fmt.Sprintf("part %d (%s) cannot be rendered; affected tests %q: %v",
				part.Part, part.Arch, buildPartTests(part, pr.inventory), err), nil
		}
		prepared = append(prepared, job)
	}
	if limit := t.Settings.MaxRunningParts; limit > 0 && len(prepared) > 0 {
		t.sending.Lock()
		defer t.sending.Unlock()
		var running int
		if running, err = t.runningParts(ctx); err != nil {
			return false, buildHold{}, "", err
		}
		free := min(max(limit-running, 0), len(prepared))
		hold = buildHold{running: running + free, waiting: len(prepared) - free}
		prepared = prepared[:free]
	}
	for i := range prepared {
		if err := t.launch(ctx, s, push.N, &prepared[i], now); err != nil {
			return false, hold, "", err
		}
	}
	return len(prepared) > 0, hold, "", nil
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

// runningParts counts the tester's part Jobs that run on the manager, of every run and staging:
// each Job in the namespace that carries the run-token label, has not completed or failed, and is
// not being deleted, less the plan and inventory Jobs of the runs that have no result. A Job of the
// label that the journal does not place, such as one of a staging that ended, counts as a part
// until it ends.
func (t *BuildTester) runningParts(ctx context.Context) (int, error) {
	intents, err := t.Journal.UnfinishedBuildIntents(ctx)
	if err != nil {
		return 0, err
	}
	plans := map[string]bool{}
	for _, e := range intents {
		if (e.Role == BuildRolePlan || e.Role == BuildRoleInventory) && e.Token != "" {
			plans[e.Token] = true
		}
	}
	listed, err := t.Manager.ListWatch(ctx, BuildWatchQuery{Resource: BuildWatchJobs, Label: t.Settings.TokenLabel})
	if err != nil {
		return 0, err
	}
	running := 0
	for _, o := range listed.Objects {
		if j := o.Job; j != nil && o.Token != "" && !plans[o.Token] && !j.Complete && !j.Failed && j.DeletionAt.IsZero() {
			running++
		}
	}
	return running, nil
}

// sendHeldParts sends the plan's next parts while the run waits for its Jobs, where
// MaxRunningParts held them back. It counts from the journal and the manager's Jobs alone, so a
// new process holds the same parts back. Where the run's journal holds a Job of each of the plan's
// parts, it reads nothing. Otherwise it reads the results of the plan Job and the inventory Job,
// which ended before any part was sent, again; where those results or the plan are not accepted, it
// sends nothing, and the read after the run's Jobs end judges the plan. hold gives the parts left
// unsent because the tester's part Jobs fill MaxRunningParts.
func (t *BuildTester) sendHeldParts(ctx context.Context, s Staging, push StagingPush, plan, inventory *buildJobState, parts []*buildJobState, seen map[string]BuildJob, now time.Time) (sent bool, hold buildHold, err error) {
	limit := t.Settings.MaxRunningParts
	if limit == 0 || len(parts) == 0 || len(parts) > t.Settings.Parts || !buildPartsLeft(parts) || !t.ended(seen, plan) || !t.ended(seen, inventory) {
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
	bindings := make(map[string]buildResultBinding, 2)
	for _, j := range []*buildJobState{plan, inventory} {
		binding, why, err := t.bindJobResult(ctx, j)
		if err != nil || why != "" {
			return false, buildHold{}, err
		}
		bindings[j.name] = binding
	}
	budget := t.Settings.MaxRunBytes
	pr, err := t.readPlan(ctx, s, plan, inventory, bindings, &budget)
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

// launchPlanning submits the run's plan Job where the journal holds none, and then its inventory
// Job where the journal holds none, named after the plan Job's run key.
func (t *BuildTester) launchPlanning(ctx context.Context, s Staging, push int, run buildRunState, now time.Time) error {
	submit := func(req buildJobRequest) error {
		job := preparedBuildJob{req: req}
		if err := t.Settings.bindJobRequest(s, push, &job.req); err != nil {
			return err
		}
		var err error
		if job.body, job.oneShot, err = t.Settings.renderJob(job.req); err != nil {
			return err
		}
		return t.launch(ctx, s, push, &job, now)
	}
	if run.plan() == nil {
		if err := submit(buildJobRequest{Role: BuildRolePlan, Arch: BuildArchNative}); err != nil {
			return err
		}
		events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push)
		if err != nil {
			return err
		}
		run = foldBuildEvents(events)
	}
	plan := run.plan()
	if plan == nil || run.lost != "" || run.inventory() != nil {
		return nil
	}
	return submit(buildJobRequest{Role: BuildRoleInventory, Arch: BuildArchNative, PlanJob: plan.name})
}

func (t *BuildTester) launch(ctx context.Context, s Staging, push int, job *preparedBuildJob, now time.Time) error {
	req := &job.req
	if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobIntent, Job: req.Name, Token: req.Token, Role: req.Role, Part: req.Part, Arch: req.Arch, PlanParts: job.planParts, At: now}); err != nil {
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
	jobs := run.planned()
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

func (t *BuildTester) step(ctx context.Context, b *Bot, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error) {
	read, err := t.Read(ctx, s, push, dbNow)
	if err != nil {
		return false, err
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
