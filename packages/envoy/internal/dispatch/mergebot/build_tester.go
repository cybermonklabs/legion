package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
)

// BuildTester tests a staging commit on the build service: one plan Job, then the part Jobs
// (spec R3, "Testing a group on the build service"). It takes a result only from Jobs that it
// created for that staging, tied to the pods that it saw on the worker, and deletes only its own
// Jobs (R18).
type BuildTester struct {
	Settings BuildSettings
	Manager  BuildManager
	Worker   BuildWorker
	Bucket   BuildBucket
	Journal  BuildJournal
	Log      *slog.Logger

	mu       sync.Mutex
	lastRead map[string]time.Time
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
	// BuildNoResult is a run with no result: a lost Job, evidence that does not match its plan,
	// or evidence that Dispatch cannot tie to a Job that it created.
	BuildNoResult
)

// BuildRead is a run's state after one step.
type BuildRead struct {
	State BuildReadState
	// Moved says that the step wrote an event or sent a Job.
	Moved bool
	// Reason says why the run has no result.
	Reason string
	// Failures are the failed parts, for R5.
	Failures RunFailures
}

func (t *BuildTester) append(ctx context.Context, s Staging, push int, e BuildEvent) error {
	e.Repo, e.Staging, e.Push = s.Repo, s.ID, push
	if e.At.IsZero() {
		e.At = time.Now().UTC()
	}
	return t.Journal.AppendBuildEvent(ctx, e)
}

// due says whether the run's Jobs are due a read: at most once each Interval.
func (t *BuildTester) due(s Staging, push int, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.lastRead == nil {
		t.lastRead = map[string]time.Time{}
	}
	key := fmt.Sprintf("%s/%s/%d", s.Repo, s.ID, push)
	if last, ok := t.lastRead[key]; ok && now.Sub(last) < t.Settings.Interval {
		return false
	}
	t.lastRead[key] = now
	return true
}

// Read moves the run of the staging's push one step and gives its state.
func (t *BuildTester) Read(ctx context.Context, s Staging, push StagingPush, now time.Time) (BuildRead, error) {
	events, err := t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
	if err != nil {
		return BuildRead{}, err
	}
	run := foldBuildEvents(events)
	if run.lost != "" {
		return BuildRead{State: BuildNoResult, Reason: run.lost}, nil
	}
	plan := run.plan()
	if plan == nil {
		if err := t.launch(ctx, s, push.N, buildJobRequest{Role: BuildRolePlan, Arch: "amd64"}, now); err != nil {
			return BuildRead{}, err
		}
		return BuildRead{Moved: true}, nil
	}
	if !t.due(s, push.N, now) {
		return BuildRead{}, nil
	}
	moved := false
	jobs := append([]*buildJobState{plan}, run.parts()...)
	for _, j := range jobs {
		m, err := t.witness(ctx, s, push.N, j, now)
		if err != nil {
			return BuildRead{}, err
		}
		moved = moved || m
	}
	if moved {
		events, err = t.Journal.BuildEvents(ctx, s.Repo, s.ID, push.N)
		if err != nil {
			return BuildRead{}, err
		}
		run = foldBuildEvents(events)
		plan = run.plan()
		jobs = append([]*buildJobState{plan}, run.parts()...)
	}
	if run.lost != "" {
		return t.abandon(ctx, s, push.N, jobs, run.lost)
	}
	planJob, ended, err := t.ended(ctx, plan)
	if err != nil || !ended {
		return BuildRead{Moved: moved}, err
	}
	planEvidence, why, err := t.trustJob(ctx, s, plan, []string{BuildPlanObject}, nil)
	if err != nil {
		return BuildRead{}, err
	}
	if why != "" {
		return t.lose(ctx, s, push.N, jobs, plan, why)
	}
	_ = planJob
	var p buildPlan
	if err := json.Unmarshal(planEvidence.objects[BuildPlanObject], &p); err != nil {
		return t.lose(ctx, s, push.N, jobs, plan, "plan.json does not decode: "+err.Error())
	}
	if why := checkPlan(s, t.Settings, p, t.Settings.Parts); why != "" {
		return t.abandon(ctx, s, push.N, jobs, "the plan is inconsistent: "+why)
	}
	if planEvidence.manifest.TargetsSHA256 != p.TargetsSHA256 {
		return t.abandon(ctx, s, push.N, jobs, "the plan's manifest gives another list digest than plan.json")
	}
	parts := run.parts()
	if len(parts) == 0 {
		for _, part := range p.Parts {
			if err := t.launch(ctx, s, push.N, buildJobRequest{Role: BuildRolePart, Part: part.Part, Parts: len(p.Parts), Arch: part.Arch, PlanJob: plan.name}, now); err != nil {
				return BuildRead{}, err
			}
		}
		return BuildRead{Moved: true}, nil
	}
	if len(parts) != len(p.Parts) {
		return t.abandon(ctx, s, push.N, jobs, fmt.Sprintf("the journal holds %d part Jobs for a plan of %d parts", len(parts), len(p.Parts)))
	}
	evidence := make([]buildTrusted, len(parts))
	for i, j := range parts {
		_, ended, err := t.ended(ctx, j)
		if err != nil || !ended {
			return BuildRead{Moved: moved}, err
		}
		trusted, why, err := t.trustJob(ctx, s, j, []string{BuildPartObject, BuildBEPObject, BuildExitObject}, []string{BuildFailedObject})
		if err != nil {
			return BuildRead{}, err
		}
		if why != "" {
			return t.lose(ctx, s, push.N, jobs, j, why)
		}
		evidence[i] = trusted
	}
	tests := map[string]bool{}
	for _, target := range p.Targets {
		tests[target.Label] = target.Test
	}
	var failures RunFailures
	for i, j := range parts {
		planPart := p.Parts[slices.IndexFunc(p.Parts, func(pp buildPlanPart) bool { return pp.Part == j.part })]
		if j.arch != planPart.Arch {
			return t.abandon(ctx, s, push.N, jobs, fmt.Sprintf("part Job %s ran on %s, and the plan gives part %d to %s", j.name, j.arch, j.part, planPart.Arch))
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
		}
	}
	if len(failures.Jobs) > 0 {
		return BuildRead{State: BuildFailed, Moved: moved, Failures: failures}, nil
	}
	return BuildRead{State: BuildPassed, Moved: moved}, nil
}

// launch writes a Job's name and run token in the journal, then creates the Job, then binds the
// manager Job's UID from the create's answer. A create with no answer is recorded as unknown: a
// Job of that name and token is then not Dispatch's.
func (t *BuildTester) launch(ctx context.Context, s Staging, push int, req buildJobRequest, now time.Time) error {
	stem, err := buildJobStem(s, push)
	if err != nil {
		return err
	}
	if req.Role == BuildRolePlan {
		req.Name = stem + "-plan"
	} else {
		req.Name = strings.TrimSuffix(req.PlanJob, "-plan") + fmt.Sprintf("-p%d", req.Part)
	}
	if req.Token, err = newBuildToken(); err != nil {
		return err
	}
	req.Commit, req.Base = s.SHA, s.BaseSHA
	if req.Parts == 0 {
		req.Parts = t.Settings.Parts
	}
	job, err := t.Settings.renderJob(req)
	if err != nil {
		return err
	}
	if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobIntent, Job: req.Name, Token: req.Token, Role: req.Role, Part: req.Part, Arch: req.Arch, At: now}); err != nil {
		return err
	}
	uid, err := t.Manager.CreateJob(ctx, job)
	switch {
	case err == nil && uid != "":
		return t.append(ctx, s, push, BuildEvent{Kind: BuildJobCreated, Job: req.Name, UID: uid, At: now})
	case err == nil || errors.Is(err, ErrBuildNoAnswer):
		reason := "the create got no answer"
		if err == nil {
			reason = "the create's answer gave no UID"
		}
		return t.append(ctx, s, push, BuildEvent{Kind: BuildJobUnknown, Job: req.Name, Reason: reason, At: now})
	default:
		return t.append(ctx, s, push, BuildEvent{Kind: BuildJobLost, Job: req.Name, Reason: "the manager refused the create: " + err.Error(), At: now})
	}
}

// witness reads one Job on the manager and on its worker, records what Dispatch saw, and records
// the Job lost where it is not the Job that Dispatch created, or where a limit passed.
func (t *BuildTester) witness(ctx context.Context, s Staging, push int, j *buildJobState, now time.Time) (bool, error) {
	if j.lost != "" {
		return false, nil
	}
	lose := func(reason string) (bool, error) {
		return true, t.append(ctx, s, push, BuildEvent{Kind: BuildJobLost, Job: j.name, Reason: reason})
	}
	if j.unknown || !j.created {
		// A create that never answered, also one that a restart cut off, is not a confirmed
		// submission. Dispatch cannot prove who made a Job of that name and token.
		return lose("the create's outcome is unknown, so a Job of its name and token is not Dispatch's")
	}
	byToken, err := t.Manager.ListJobs(ctx, t.Settings.TokenLabel, j.token)
	if err != nil {
		return false, err
	}
	if len(byToken) != 1 || byToken[0].Name != j.name || byToken[0].UID != j.uid {
		names := make([]string, len(byToken))
		for i, b := range byToken {
			names[i] = b.Name + "/" + b.UID
		}
		if len(byToken) == 0 {
			return lose("the manager holds no Job with its run token")
		}
		return lose(fmt.Sprintf("the manager holds %d Jobs with its run token: %s", len(byToken), strings.Join(names, ", ")))
	}
	job, found, err := t.Manager.GetJob(ctx, j.name)
	if err != nil {
		return false, err
	}
	switch {
	case !found:
		return lose("the Job is gone from the manager")
	case job.UID != j.uid:
		return lose(fmt.Sprintf("the manager's Job %s has UID %s, and Dispatch created %s", j.name, job.UID, j.uid))
	case job.Labels[t.Settings.TokenLabel] != j.token:
		return lose("the manager's Job carries another run token")
	case job.Failed:
		return lose(fmt.Sprintf("the Job ended Failed (%s)", job.FailedReason))
	}
	moved := false
	if !j.admitted {
		w, found, err := t.Manager.Workload(ctx, j.uid)
		if err != nil {
			return false, err
		}
		if !found || !w.Admitted {
			if now.Sub(j.createdAt) > t.Settings.AdmitLimit {
				if _, err := t.deleteOwn(ctx, s, push, j.name); err != nil {
					return false, err
				}
				return lose(fmt.Sprintf("the Job was not admitted within %s of its creation", t.Settings.AdmitLimit))
			}
			return false, nil
		}
		at := w.AdmittedAt
		if at.IsZero() {
			at = now
		}
		if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobAdmitted, Job: j.name, Worker: w.Cluster, At: at}); err != nil {
			return false, err
		}
		j.admitted, j.admittedAt, j.worker = true, at, w.Cluster
		moved = true
	}
	if j.worker != t.Settings.Worker {
		return lose(fmt.Sprintf("the Workload names worker %q, and Dispatch reads pods only on %q", j.worker, t.Settings.Worker))
	}
	copyJob, found, err := t.Worker.GetJob(ctx, j.worker, j.name)
	if err != nil {
		return moved, err
	}
	if !found {
		if j.workerUID == "" && !job.Complete {
			return moved, nil
		}
	} else {
		switch {
		case copyJob.Labels[t.Settings.TokenLabel] != j.token:
			return lose("the worker's copy of the Job carries another run token")
		case j.workerUID == "":
			if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobWorker, Job: j.name, Worker: j.worker, UID: copyJob.UID}); err != nil {
				return moved, err
			}
			j.workerUID = copyJob.UID
			moved = true
		case copyJob.UID != j.workerUID:
			return lose(fmt.Sprintf("the worker's copy of the Job has UID %s, and Dispatch bound %s", copyJob.UID, j.workerUID))
		}
	}
	if j.workerUID != "" {
		pods, err := t.Worker.Pods(ctx, j.worker, j.workerUID)
		if err != nil {
			return moved, err
		}
		for _, p := range pods {
			if p.OwnerUID != j.workerUID {
				continue
			}
			old, seen := j.pods[p.UID]
			terminal := p.Phase == "Succeeded" || p.Phase == "Failed"
			if _, ok := p.end(buildTestContainer); ok {
				terminal = true
			}
			kind := ""
			switch {
			case !seen:
				kind = BuildPodSeen
				if terminal {
					kind = BuildPodEnd
				}
			case terminal && !j.ended[p.UID]:
				kind = BuildPodEnd
			case !terminal && old.Phase != p.Phase:
				kind = BuildPodSeen
			}
			if kind == "" {
				continue
			}
			pod := p
			if err := t.append(ctx, s, push, BuildEvent{Kind: kind, Job: j.name, Pod: &pod}); err != nil {
				return moved, err
			}
			if !seen {
				j.podOrder = append(j.podOrder, p.UID)
			}
			j.pods[p.UID] = p
			if kind == BuildPodEnd {
				j.ended[p.UID] = true
			}
			moved = true
		}
	}
	if !job.Complete && now.Sub(j.admittedAt) > t.Settings.Deadline+t.Settings.EndGrace {
		if _, err := t.deleteOwn(ctx, s, push, j.name); err != nil {
			return moved, err
		}
		return lose(fmt.Sprintf("the Job had no terminal condition %s after its deadline", t.Settings.EndGrace))
	}
	return moved, nil
}

// ended says whether a Job ended Complete on the manager. A Job that ended Failed is lost, and
// witness records it.
func (t *BuildTester) ended(ctx context.Context, j *buildJobState) (BuildJob, bool, error) {
	job, found, err := t.Manager.GetJob(ctx, j.name)
	if err != nil || !found {
		return BuildJob{}, false, err
	}
	return job, job.Complete && !job.Failed && job.UID == j.uid, nil
}

func (t *BuildTester) lose(ctx context.Context, s Staging, push int, jobs []*buildJobState, j *buildJobState, reason string) (BuildRead, error) {
	if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobLost, Job: j.name, Reason: reason}); err != nil {
		return BuildRead{}, err
	}
	return t.abandon(ctx, s, push, jobs, fmt.Sprintf("job %s is lost: %s", j.name, reason))
}

// abandon ends a run with no result. It cancels each of the run's Jobs that Dispatch created and
// that has not ended, through the same check as any delete.
func (t *BuildTester) abandon(ctx context.Context, s Staging, push int, jobs []*buildJobState, reason string) (BuildRead, error) {
	for _, j := range jobs {
		if !j.created || j.unknown || j.deleted {
			continue
		}
		job, found, err := t.Manager.GetJob(ctx, j.name)
		if err != nil {
			return BuildRead{}, err
		}
		if !found || job.Complete || job.Failed {
			continue
		}
		if _, err := t.deleteOwn(ctx, s, push, j.name); err != nil {
			return BuildRead{}, err
		}
	}
	return BuildRead{State: BuildNoResult, Moved: true, Reason: reason}, nil
}

// step moves a build staging from its run's state: a pass ends it passed, a failure goes to R5,
// and a run with no result counts as a lost runner, so the same commit runs again under a new
// push, and the third such end ends the staging (spec, "A run with no result").
func (t *BuildTester) step(ctx context.Context, b *Bot, s Staging, push StagingPush, dbNow time.Time, cache *causeCache) (bool, error) {
	read, err := t.Read(ctx, s, push, dbNow)
	if err != nil {
		return false, err
	}
	if result := map[BuildReadState]string{BuildPassed: "passed", BuildFailed: "failed", BuildNoResult: "none"}[read.State]; result != "" {
		if err := t.append(ctx, s, push.N, BuildEvent{Kind: BuildResult, Result: result, Reason: read.Reason, At: dbNow}); err != nil {
			return false, err
		}
	}
	switch read.State {
	case BuildPassed:
		return b.endStaging(ctx, s, push.N, push.Run, StagingPassed, nil, nil)
	case BuildFailed:
		return b.endBuildFailure(ctx, s, push, read.Failures, dbNow, cache)
	case BuildNoResult:
		t.log().Warn("dispatch: merge bot: build-service run has no result", "repo", s.Repo, "staging", s.ID, "push", push.N, "reason", read.Reason)
		return b.cancelStaging(ctx, s, push, []string{BuildServiceWork}, PushRunsAgain)
	}
	return read.Moved, nil
}

// endBuildFailure applies R5 to a build-service failure, from the failed parts' evidence.
func (b *Bot) endBuildFailure(ctx context.Context, s Staging, push StagingPush, failures RunFailures, dbNow time.Time, cache *causeCache) (bool, error) {
	members := make([]QueueEntry, len(s.Members))
	for i, m := range s.Members {
		members[i] = QueueEntry{Number: m.Number, Head: m.Head}
	}
	var changes []MemberChange
	if failures.usesMemberChanges() {
		var err error
		if changes, err = causeMemberChanges(ctx, b.StagingGitHub, s.Repo, members, cache); err != nil {
			return false, err
		}
	}
	cause := failures.StagingCause(changes, nil)
	record, verdict := runCauseOf(RunCause{Repo: s.Repo, Run: push.Run, Attempt: max(push.N, 1), GroupSHA: s.SHA, At: dbNow}, cause)
	switch verdict {
	case CauseLands:
		return b.endStaging(ctx, s, push.N, push.Run, StagingLands, nil, nil)
	case CauseRunsAgain:
		return b.cancelStaging(ctx, s, push, []string{BuildServiceWork}, PushRunsAgain)
	case CauseLeaves:
		var left []StagingLeft
		for _, number := range record.Named {
			if m, ok := memberNumber(s.Members, number); ok {
				target := namingTarget(cause, number)
				l := stagingLeft(s, m, LeftOwnFailure, push.Run, target.Label)
				l.Log = target.Log
				left = append(left, l)
			}
		}
		return b.endStaging(ctx, s, push.N, push.Run, StagingLeaves, left, nil)
	}
	halves := splitStaging(s.Members)
	if len(halves) < 2 {
		reason := cause.Unknown
		if reason == "" {
			reason = "the failed targets do not identify a unique responsible member of this unit"
		}
		return stagingCAS(b.Stagings.EndUnknownStaging(ctx, s.Repo, s.ID, push.N, push.Run, reason, b.endMode(s)))
	}
	return b.endStaging(ctx, s, push.N, push.Run, StagingSplits, nil, halves)
}
