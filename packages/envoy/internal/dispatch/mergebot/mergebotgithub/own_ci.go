package mergebotgithub

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

const (
	ownCIEvent          = "pull_request"
	ownCITimeoutLevel   = "failure"
	ownCITimeoutMessage = "The action '" + runner.BazelBuildStep + "' has timed out after 20 minutes."
	ownCIEventFile      = "event.json"
	ownCIBuildFile      = "build.json"
	ownCIEventLimit     = 64 << 10
	ownCIBaseKind       = "pull-request"
	ownCIBaseKindOption = "--repo_env=LEGION_BASE_KIND="
	ownCIBaseSHAOption  = "--repo_env=LEGION_BASE_SHA="
	ownCIStreamLineMost = 64 << 20
)

const ownCIKeptMost = 4096

type ownCIKept struct {
	mu    sync.Mutex
	facts map[ownCIKey]ownCIRunRead
	order []ownCIKey
}

type ownCIRunRead struct {
	fact         mergebot.OwnCI
	draftSkipped bool
}

type ownCIKey struct {
	repo, head, baseRef string
	number              int
	run                 int64
	attempt             int
	conclusion          string
}

func (k *ownCIKept) get(key ownCIKey) (ownCIRunRead, bool) {
	if k == nil {
		return ownCIRunRead{}, false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	fact, ok := k.facts[key]
	return fact, ok
}

func (k *ownCIKept) keep(key ownCIKey, fact ownCIRunRead) {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.facts == nil {
		k.facts = map[ownCIKey]ownCIRunRead{}
	}
	if _, held := k.facts[key]; !held {
		k.order = append(k.order, key)
		if len(k.order) > ownCIKeptMost {
			delete(k.facts, k.order[0])
			k.order = slices.Delete(k.order, 0, 1)
		}
	}
	k.facts[key] = fact
}

// OwnCI implements mergebot.OwnCIReader. It reads ci.yaml's pull_request runs at the head from
// newest to oldest. GitHub keeps ci results at the commit, so the head branch and the pull
// request named by the run do not limit the read. It passes over a completed skipped run when
// its attempt has at least one job, every job of that attempt at head is completed and skipped,
// and none is the ci job. If every run was skipped this way, the newest gives no_ci_job. The
// first other run decides the fact. Its latest completed attempt and ci job must agree.
//
// A failed job ci is a stop at the limit only where every fact holds, each read from that run's
// own records:
//
//   - the jobs of the attempt (GET .../runs/<run>/attempts/<attempt>/jobs) hold one job ci of that
//     attempt at head, which concluded failure. Every step completed, Build and test failed
//     and all other steps succeeded or were skipped;
//   - its check run's annotations (GET .../check-runs/<check run>/annotations) hold exactly one
//     failure: GitHub's report that Build and test timed out after 20 minutes;
//   - the run has one attempt: a rerun's artifact cannot be tied to one attempt, so a timeout of a
//     run with more than one attempt is unread;
//   - one artifact bazel-bep, which GitHub's listing ties to that run at head and made after the
//     attempt started, holds ownCIEventFile, which names this pull request and baseRef, and
//     GitHub still answers the run's attempt 1 once the artifact is read;
//   - its Bazel streams, read each to its last whole line: build.json where the test invocation
//     started and bep.json for the last invocation (ci.yaml's Collect test reports renames
//     build.json to bep.json where the test invocation never started). A test stream with no build
//     stream before it is unread. A stream before the last ends with a finished event of success,
//     the last has no finished event, and no stream shows a failed or aborted target or a failed
//     test;
//   - the first stream's optionsParsed holds the comparison kind pull-request and a base that is
//     the merge base of head with the base commit the event's record names, the base at the
//     event, not at the read.
//
// A passed job ci, and a stop at the limit, pass only where the run keeps the rules of a copy of
// its workflow file (its path) that no pull request can write. GitHub's listing gives a step that
// continue-on-error let fail the conclusion success, and GitHub runs the pull request's own copy
// of the file, which the pull request can edit. The rules copy is the default branch's (ref
// HEAD); where the run breaks its rules, the run is judged again against the copy at the head's
// merge base with the default branch, which serves a branch that forked before the default
// branch's copy changed, such as a stack layer on an older base. Where the head's copy is the
// merge base's copy, the branch left the file alone, and only the run's listing is judged.
//
// The reader cannot tell whether a step's work (its run:, uses:, with: and env:, and job ci's env:)
// does what it says, and that work is the one thing a head may change without refusal. Everything
// else stands as in the rules copy: the workflow's keys but jobs:, env: and concurrency: (which
// decides which run GitHub cancels, and which no context exposes), job ci's id and every other key
// of it, and every other key of each of its steps, in the same order and parallel: groups, also a
// key GitHub adds later (ownCIWorkFree, ownCIJobFree and ownCIWorkflowFree are the whole list of
// what may differ). Values compare with their YAML tags, since an expression reads them, and a
// mapping's keys in any order; an if: compares as the expression it holds.
// So a pull request cannot run a step's work skipped, tolerated, under another shell, runner or
// container, in another directory, beside another step or reading another step's outputs without
// changing that work. What is not judged: the work itself, the files it calls, an env: that sets
// BASH_ENV (bash reads that file before each script), a key whose expression reads env or a
// step's outputs (it follows the work it reads), values another job gives job ci through needs:,
// and work moved to another job.
//
// In job ci of the rules copy, its parallel groups' steps included, a step that sets
// continue-on-error may fail, and a step with a literal name and no if: other than always() must
// run. A step's key is its literal name or, for a step with no name, its id, action or script; a
// step named by an expression has none. Each step of the rules copy stands in the head's: by its
// name or id, and a step with neither in order with the head's next step with neither
// (ownCIKeepsSteps). The reader checks the rules in this order, and the fact names the first that
// fails:
//
//   - job ci lists each name of a step that must run as often, and in the order, that the rules
//     copy holds it, each a success, as GitHub lists a step that ran under continue-on-error
//     (required_step). A place of that name whose step has another if: may be skipped. On a stop
//     at the limit, the failed step that reached its limit may fail, and a step listed after it
//     that has no if: may be skipped;
//   - some job of the head's copy can be named ci (workflow_job): by its key ci, its literal name
//     ci, spaces around it aside, or a name expression whose surrounding text does not rule ci out;
//   - no such job sets continue-on-error where the rules copy's job ci does not (tolerated_job);
//   - each mapping under such a job's steps, at any depth, that sets continue-on-error, also by an
//     alias, is a tolerance of the rules copy (tolerated_step): a step with the same key, at the
//     same place among the steps of that key, and every key but its work the same as one of its
//     steps that sets it; a step without a key the same YAML node as such a step there; and another
//     mapping, such as an action's inputs, the same text as such a mapping there. Where the rules copy holds a job of the same key, other than
//     job ci, with every key but steps: and env: the same, and its name reads no needs output, that
//     job is the one compared, and its tolerances count too, except for the names of steps that
//     must run;
//   - the workflow's keys but jobs:, env: and concurrency: are the rules copy's, and each such job
//     has the id of the job it is compared with, holds every key of it but steps: and env:, and
//     keeps its steps (ownCIKeepsSteps); no added step does the work of a step that must run but as
//     one such step runs (required_step).
//
// A continue-on-error other than the boolean false lets a step or job fail. The reads are two
// contents calls (GET .../contents/<path>?ref=), and a comparison and a third contents call only
// where the first judgment fails; ownCIKept keeps the fact. On the stop, the workflow is judged
// before the annotation and artifact reads. A copy or comparison that cannot be read, a copy of
// more than ownCIWorkflowBytesMost bytes, that is not YAML, holds more than one YAML document, a
// merge key (<<, which GitHub does not run) or more than ownCIWorkflowNodesMost nodes once its
// aliases are resolved (each 64 bytes of a node's text one more), or repeats a key in a mapping the
// reader reads (ownCIRepeatedKey), or a default branch's copy without exactly one job named ci, is
// mergebot.OwnCIUnread.
//
// A read that fails, and a timeout these records do not tie to this pull request, is
// mergebot.OwnCIUnread. Each read is the bot's call to GitHub (botRepo), and a complete read of a
// finished run's attempt is kept (ownCIKept). A read that fails is logged and not kept: the next
// call reads the run again, so a failed read never stands for a pass.
func (r Reads) OwnCI(ctx context.Context, repo string, number int, head, baseRef string) mergebot.OwnCI {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return r.ownCIReadFailed(ctx, repo, number, head, ownCIFact(mergebot.OwnCIUnread, 0, "repository"), err)
	}
	runs, err := delivery.ListRunsAt(ctx, r.clock, r.client, owner, name, ownCIEvent, head)
	if err != nil {
		return r.ownCIReadFailed(ctx, repo, number, head, ownCIFact(mergebot.OwnCIUnread, 0, "runs"), err)
	}
	runs, ordered := pullRequestRunsNewestFirst(runs, head)
	if !ordered {
		return ownCIFact(mergebot.OwnCIUnread, 0, "run_order")
	}
	fallback := ownCIFact(mergebot.OwnCINotPassed, 0, "no_run")
	for i, run := range runs {
		read := r.readOwnCIRun(ctx, repo, owner, name, run, number, head, baseRef)
		if !read.draftSkipped {
			return read.fact
		}
		if i == 0 {
			fallback = read.fact
		}
	}
	return fallback
}

func (r Reads) readOwnCIRun(ctx context.Context, repo, owner, name string, run delivery.FetchedRun, number int, head, baseRef string) ownCIRunRead {
	switch {
	case run.Status != "completed":
		return ownCIRunRead{fact: ownCIFact(mergebot.OwnCINotPassed, run.RunID, "unfinished")}
	case run.RunAttempt == nil || *run.RunAttempt < 1:
		return ownCIRunRead{fact: ownCIFact(mergebot.OwnCIUnread, run.RunID, "attempt")}
	case run.Conclusion == nil || !cievidence.Conclusion(*run.Conclusion).Ended():
		return ownCIRunRead{fact: ownCIFact(mergebot.OwnCIUnread, run.RunID, "run_conclusion")}
	}
	key := ownCIKey{repo: repo, head: head, baseRef: baseRef, number: number, run: run.RunID, attempt: *run.RunAttempt, conclusion: *run.Conclusion}
	if fact, kept := r.ownCI.get(key); kept {
		return fact
	}
	jobs, err := delivery.ListWorkflowRunAttemptJobs(ctx, r.clock, r.client, owner, name, run.RunID, key.attempt)
	if err != nil {
		fact := ownCIFact(mergebot.OwnCIUnread, run.RunID, "jobs")
		return ownCIRunRead{fact: r.ownCIReadFailed(ctx, repo, number, head, fact, err)}
	}
	fact, err := r.readOwnCI(ctx, owner, name, run, jobs, number, head, baseRef)
	if err != nil {
		return ownCIRunRead{fact: r.ownCIReadFailed(ctx, repo, number, head, fact, err)}
	}
	read := ownCIRunRead{fact: fact, draftSkipped: draftSkippedRun(run, jobs)}
	r.ownCI.keep(key, read)
	return read
}

func ownCIFact(state mergebot.OwnCIState, run int64, why string) mergebot.OwnCI {
	return mergebot.OwnCI{State: state, Run: run, Why: why}
}

func (r Reads) ownCIReadFailed(ctx context.Context, repo string, number int, head string, fact mergebot.OwnCI, err error) mergebot.OwnCI {
	log := r.log
	if log == nil {
		log = slog.Default()
	}
	log.WarnContext(ctx, "dispatch: merge bot: the read of the pull request's own ci is not complete",
		"repo", repo, "number", number, "head", head, "run", fact.Run, "read", fact.Why, "error", err)
	return fact
}

func pullRequestRunsNewestFirst(runs []delivery.FetchedRun, head string) ([]delivery.FetchedRun, bool) {
	var ordered []delivery.FetchedRun
	for _, run := range runs {
		if run.HeadSHA != head || run.Event == nil || *run.Event != ownCIEvent {
			continue
		}
		if run.CreatedAt.IsZero() {
			return nil, false
		}
		ordered = append(ordered, run)
	}
	slices.SortFunc(ordered, func(a, b delivery.FetchedRun) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.RunID, a.RunID))
	})
	return ordered, true
}

func draftSkippedRun(run delivery.FetchedRun, jobs []delivery.FetchedJob) bool {
	if !cievidence.Conclusion(*run.Conclusion).RanNothing() || len(jobs) == 0 {
		return false
	}
	return !slices.ContainsFunc(jobs, func(job delivery.FetchedJob) bool {
		return job.Name == mergebot.CICheck || job.RunAttempt != *run.RunAttempt || job.HeadSHA != run.HeadSHA ||
			job.Status != "completed" || job.Conclusion == nil || !cievidence.Conclusion(*job.Conclusion).RanNothing()
	})
}

// ownCIBuildStep is whether name is the name of a step that runs the build: Build and test on the
// runner, or the build service's step in its place.
func ownCIBuildStep(name string) bool {
	return name == runner.BazelBuildStep || name == ownCIServiceBuildStep
}

// ownCIBuilt is whether the run's listing shows that the build ran: Build and test a success, or the
// build service's step run with any conclusion, whose result only the service's receipt gives.
func ownCIBuilt(steps []delivery.FetchedStep) bool {
	return slices.ContainsFunc(steps, func(step delivery.FetchedStep) bool {
		return step.Conclusion != nil && (step.Name == runner.BazelBuildStep && *step.Conclusion == "success" ||
			step.Name == ownCIServiceBuildStep && *step.Conclusion != "skipped")
	})
}

func (r Reads) readOwnCI(ctx context.Context, owner, name string, run delivery.FetchedRun, jobs []delivery.FetchedJob, number int, head, baseRef string) (mergebot.OwnCI, error) {
	attempt := *run.RunAttempt
	fact := func(state mergebot.OwnCIState, why string) mergebot.OwnCI { return ownCIFact(state, run.RunID, why) }
	var ci []delivery.FetchedJob
	for _, job := range jobs {
		if job.Name == mergebot.CICheck {
			ci = append(ci, job)
		}
	}
	switch {
	case len(ci) == 0:
		return fact(mergebot.OwnCINotPassed, "no_ci_job"), nil
	case len(ci) > 1 || ci[0].RunAttempt != attempt || ci[0].HeadSHA != head:
		return fact(mergebot.OwnCIUnread, "jobs_of_other_attempt"), errors.New("the attempt's jobs are not one job ci of that attempt at the head")
	case ci[0].Status != "completed" || ci[0].Conclusion == nil || *ci[0].Conclusion != *run.Conclusion:
		return fact(mergebot.OwnCIUnread, "job_conclusion"), errors.New("the run and its ci job have no matching completed result")
	}
	job := ci[0]
	passed := cievidence.Conclusion(*job.Conclusion) == cievidence.ConclusionSuccess
	if !passed && !failedExactly(job.Conclusion) {
		return fact(mergebot.OwnCINotPassed, *job.Conclusion), nil
	}
	buildFailed, onService := "", false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil || !cievidence.Conclusion(*step.Conclusion).Ended() {
			return fact(mergebot.OwnCIUnread, "steps"), errors.New("the completed ci job has an unfinished step")
		}
		onService = onService || step.Name == ownCIServiceBuildStep && *step.Conclusion != "skipped"
		if *step.Conclusion == "success" || *step.Conclusion == "skipped" {
			continue
		}
		if passed {
			return fact(mergebot.OwnCIUnread, "steps"), errors.New("a step contradicts the ci job's success")
		}
		if buildFailed != "" || step.Name != runner.BazelBuildStep && step.Name != ownCIServiceBuildStep || !failedExactly(step.Conclusion) {
			return fact(mergebot.OwnCINotPassed, "other_step"), nil
		}
		buildFailed = step.Name
	}
	// A run that took the build service's path has the service's result, which only a receipt the
	// reader can check gives. No such receipt reaches the reader yet: the jobs listing gives no job
	// id, the released receipt names no submitted manifest digest and no command mode, and no
	// transport carries the producer's custody. So such a run is unread, a timeout included, and
	// never the hosted timeout below.
	verdict := func() (mergebot.OwnCIState, string) {
		return ownCIReceiptVerdict(ownCIReceiptRun{repository: owner + "/" + name, run: run.RunID, attempt: attempt}, ownCIReceiptEvidence{})
	}
	if passed {
		token, err := r.client.RepositoryToken(ctx, owner, name)
		if err != nil {
			return fact(mergebot.OwnCIUnread, "workflow"), err
		}
		kept, err := r.ownCIWorkflowFact(ctx, token, owner, name, run, job, "", fact(mergebot.OwnCIPassed, ""))
		switch {
		case err != nil || kept.State != mergebot.OwnCIPassed:
			return kept, err
		case onService:
			state, why := verdict()
			return fact(state, why), nil
		}
		return kept, nil
	}
	if buildFailed == "" {
		return fact(mergebot.OwnCIUnread, "steps"), errors.New("the failed ci job has no unsuccessful step")
	}
	if buildFailed == ownCIServiceBuildStep {
		state, why := verdict()
		if state == mergebot.OwnCIPassed {
			return fact(mergebot.OwnCIUnread, "service_result"), errors.New("the service's receipt passes a run GitHub failed")
		}
		return fact(state, why), nil
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "annotations"), err
	}
	if kept, err := r.ownCIWorkflowFact(ctx, token, owner, name, run, job, runner.BazelBuildStep, fact(mergebot.OwnCIStoppedAtLimit, "")); kept.State != mergebot.OwnCIStoppedAtLimit {
		return kept, err
	}
	annotations, err := r.client.CheckRunAnnotations(ctx, token, owner, name, job.CheckRunID)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "annotations"), err
	}
	foundTimeout := false
	for _, annotation := range annotations {
		switch annotation.Level {
		case ownCITimeoutLevel:
			if foundTimeout || annotation.Message != ownCITimeoutMessage {
				return fact(mergebot.OwnCINotPassed, "other_failure_annotation"), nil
			}
			foundTimeout = true
		case "notice", "warning":
		default:
			return fact(mergebot.OwnCIUnread, "annotations"), errors.New("check-run annotation has no recognized level")
		}
	}
	if !foundTimeout {
		return fact(mergebot.OwnCINotPassed, "no_timeout"), nil
	}
	if attempt != 1 {
		return fact(mergebot.OwnCIUnread, "rerun"), nil
	}
	if run.RunStartedAt == nil {
		return fact(mergebot.OwnCIUnread, "attempt_start"), errors.New("the run's listing holds no run_started_at")
	}
	artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run.RunID, runner.BazelBEPArtifact)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "artifact"), err
	}
	var tied []delivery.FetchedArtifact
	for _, a := range artifacts {
		if a.Name == runner.BazelBEPArtifact && a.RunID == run.RunID && a.HeadSHA == head && !a.CreatedAt.IsZero() && !a.CreatedAt.Before(*run.RunStartedAt) {
			tied = append(tied, a)
		}
	}
	if len(tied) != 1 {
		return fact(mergebot.OwnCIUnread, "artifact"), errors.New("GitHub's listing ties no one bazel-bep artifact to the run at the head after the attempt started")
	}
	var records ownCIRecords
	if err := delivery.VisitArtifactArchive(ctx, r.clock, r.client, owner, name, tied[0], bepZipLimit, records.read); err != nil {
		return fact(mergebot.OwnCIUnread, "artifact"), err
	}
	latest, err := delivery.FetchWorkflowRun(ctx, r.clock, r.client, owner, name, run.RunID)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "artifact"), err
	}
	if latest.RunID != run.RunID || latest.RunAttempt == nil || *latest.RunAttempt != attempt {
		return fact(mergebot.OwnCIUnread, "rerun"), errors.New("the run has another attempt since the artifact was listed")
	}
	if latest.Status != "completed" || latest.HeadSHA != head || !failedExactly(latest.Conclusion) {
		return fact(mergebot.OwnCIUnread, "run_conclusion"), errors.New("the attempt no longer reports failure at the head")
	}
	if why := records.unreadEvent(number, baseRef); why != "" {
		return fact(mergebot.OwnCIUnread, why), nil
	}
	state, why := records.streams()
	if state != mergebot.OwnCIStoppedAtLimit {
		return fact(state, why), nil
	}
	base, err := r.client.MergeBase(ctx, token, owner, name, records.event.BaseSHA, head)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "merge_base"), err
	}
	if records.base != base {
		return fact(mergebot.OwnCIUnread, "base"), nil
	}
	return fact(mergebot.OwnCIStoppedAtLimit, ""), nil
}

type ownCIRecords struct {
	event        ownCIEventRecord
	hasEvent     bool
	build, last  *ownCIStream
	unreadStream bool
	base         string
}

type ownCIEventRecord struct {
	PullRequest int    `json:"pull_request"`
	BaseRef     string `json:"base_ref"`
	BaseSHA     string `json:"base_sha"`
}

func (o *ownCIRecords) read(archive *zip.Reader) error {
	held := func(name string) bool {
		return slices.ContainsFunc(archive.File, func(f *zip.File) bool { return f.Name == name })
	}
	if held(ownCIEventFile) {
		if err := delivery.VisitArtifactEntry(archive, ownCIEventFile, ownCIEventLimit, func(input io.Reader) error {
			data, err := io.ReadAll(input)
			if err != nil {
				return err
			}
			o.hasEvent = json.Unmarshal(data, &o.event) == nil
			return nil
		}); err != nil {
			return err
		}
	}
	for _, file := range []struct {
		name   string
		stream **ownCIStream
	}{{ownCIBuildFile, &o.build}, {runner.BazelBEPFile, &o.last}} {
		if !held(file.name) {
			continue
		}
		if err := delivery.VisitArtifactEntry(archive, file.name, runner.BazelBEPMaxBytes, func(input io.Reader) error {
			stream, err := readOwnCIStream(input)
			if err != nil {
				o.unreadStream = true
				_, err = io.Copy(io.Discard, input)
				return err
			}
			*file.stream = &stream
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func (o *ownCIRecords) unreadEvent(number int, baseRef string) string {
	switch {
	case !o.hasEvent:
		return "event_record"
	case o.event.PullRequest != number || o.event.BaseRef != baseRef:
		return "event_names_another"
	case !commitid.Valid(o.event.BaseSHA):
		return "event_record"
	}
	return ""
}

func (o *ownCIRecords) streams() (mergebot.OwnCIState, string) {
	if o.unreadStream || o.last == nil {
		return mergebot.OwnCIUnread, "streams"
	}
	streams := []*ownCIStream{o.last}
	switch {
	case o.build != nil && o.build.command == "build" && o.last.command == "test":
		streams = []*ownCIStream{o.build, o.last}
	case o.build == nil && o.last.command == "test":
		return mergebot.OwnCIUnread, "test_stream_without_build_stream"
	case o.build != nil || o.last.command != "build":
		return mergebot.OwnCIUnread, "streams"
	}
	if slices.ContainsFunc(streams, func(s *ownCIStream) bool { return s.failure }) {
		return mergebot.OwnCINotPassed, "bazel_failure"
	}
	for _, s := range streams[:len(streams)-1] {
		switch {
		case !s.finished:
			return mergebot.OwnCIUnread, "streams"
		case !s.success:
			return mergebot.OwnCINotPassed, "bazel_failure"
		}
	}
	if o.last.finished {
		return mergebot.OwnCINotPassed, "bazel_finished"
	}
	first := streams[0]
	switch {
	case first.kind == "" || !commitid.Valid(first.base):
		return mergebot.OwnCIUnread, "base_record"
	case first.kind != ownCIBaseKind:
		return mergebot.OwnCIUnread, "base_kind"
	}
	o.base = first.base
	return mergebot.OwnCIStoppedAtLimit, ""
}

type ownCIStream struct {
	command                    string
	finished, success, failure bool
	kind, base                 string
}

type ownCIBazelEvent struct {
	ID struct {
		TargetCompleted *struct {
			Aspect string `json:"aspect"`
		} `json:"targetCompleted"`
	} `json:"id"`
	Started *struct {
		Command string `json:"command"`
	} `json:"started"`
	Finished *struct {
		ExitCode *struct {
			Code int    `json:"code"`
			Name string `json:"name"`
		} `json:"exitCode"`
	} `json:"finished"`
	OptionsParsed *struct {
		CmdLine []string `json:"cmdLine"`
	} `json:"optionsParsed"`
	Completed *struct {
		Success bool `json:"success"`
	} `json:"completed"`
	Aborted *json.RawMessage `json:"aborted"`
	Action  *struct {
		Success bool `json:"success"`
	} `json:"action"`
	TestResult *struct {
		Status string `json:"status"`
	} `json:"testResult"`
	TestSummary *struct {
		OverallStatus string `json:"overallStatus"`
	} `json:"testSummary"`
}

var failedTestStatus = []string{"FAILED", "TIMEOUT", "REMOTE_FAILURE", "FAILED_TO_BUILD"}

func readOwnCIStream(input io.Reader) (ownCIStream, error) {
	var s ownCIStream
	lines := bufio.NewReaderSize(input, 1<<20)
	for {
		line, err := readWholeLine(lines)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ownCIStream{}, err
		}
		var event ownCIBazelEvent
		if err := json.Unmarshal(line, &event); err != nil {
			return ownCIStream{}, err
		}
		if event.Started != nil {
			if s.command != "" || event.Started.Command == "" {
				return ownCIStream{}, errors.New("the stream starts more than one invocation, or one with no command")
			}
			s.command = event.Started.Command
		}
		if f := event.Finished; f != nil {
			s.finished = true
			s.success = f.ExitCode != nil && f.ExitCode.Name == "SUCCESS" && f.ExitCode.Code == 0
		}
		if o := event.OptionsParsed; o != nil {
			for _, option := range o.CmdLine {
				if value, ok := strings.CutPrefix(option, ownCIBaseKindOption); ok {
					s.kind = value
				}
				if value, ok := strings.CutPrefix(option, ownCIBaseSHAOption); ok {
					s.base = value
				}
			}
		}
		if event.TestResult != nil && event.TestResult.Status == "" || event.TestSummary != nil && event.TestSummary.OverallStatus == "" {
			return ownCIStream{}, errors.New("a test result or summary of the stream holds no status")
		}
		switch {
		case event.Aborted != nil,
			event.Action != nil && !event.Action.Success,
			event.ID.TargetCompleted != nil && event.ID.TargetCompleted.Aspect == "" && event.Completed != nil && !event.Completed.Success,
			event.TestResult != nil && slices.Contains(failedTestStatus, event.TestResult.Status),
			event.TestSummary != nil && slices.Contains(failedTestStatus, event.TestSummary.OverallStatus):
			s.failure = true
		}
	}
	if s.command == "" {
		return ownCIStream{}, errors.New("the stream starts no invocation")
	}
	return s, nil
}

func readWholeLine(lines *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := lines.ReadSlice('\n')
		if len(line)+len(chunk) > ownCIStreamLineMost {
			return nil, errors.New("a line of the stream passes its bound")
		}
		line = append(line, chunk...)
		switch {
		case err == nil:
			return bytes.TrimSuffix(line, []byte("\n")), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		}
		return nil, err
	}
}
