package mergebotgithub

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

const (
	ownCIEvent          = "pull_request"
	ownCIEventFile      = "event.json"
	ownCIBuildFile      = "build.json"
	ownCITestBuildFile  = "test-build.json"
	ownCIEventLimit     = 64 << 10
	ownCIBaseKind       = "pull-request"
	ownCIBaseKindOption = "--repo_env=LEGION_BASE_KIND="
	ownCIBaseSHAOption  = "--repo_env=LEGION_BASE_SHA="
	ownCIStreamLineMost = 64 << 20
	// The record CI writes of how each Bazel command of the job ended (version 1 of
	// docs/testing/which-tests-a-ci-job-ran.md), which ci.yaml writes as this producer.
	ownCIEndingVersion  = 1
	ownCIEndingProducer = "github-actions"
	ownCIEndingLimit    = FailedTargetsLimit
	ownCITimedOut       = "timed_out"
	ownCIExited         = "exited"
	ownCINotStarted     = "not_started"
	// Bazel's exit of a command its client cancelled, as the deadline does.
	ownCIStopExit     = "INTERRUPTED"
	ownCIStopExitCode = 8
)

// ownCIStopAborts is the reasons Bazel aborts the targets of a command its client cancelled:
// USER_INTERRUPTED, or INCOMPLETE where the command runs with --keep_going=0, as a pull request's
// last build does (Bazel's description of such an abort reads "Multiple abort reasons reported:
// [USER_INTERRUPTED, INCOMPLETE]"). A failure that stops a --keep_going=0 build also aborts the
// targets it leaves as INCOMPLETE, and shows itself as a failed target or action.
var ownCIStopAborts = []string{"USER_INTERRUPTED", "INCOMPLETE"}

// ownCIEndingFiles is the record of how each Bazel command ended, by the stream of that command.
var ownCIEndingFiles = []struct{ stream, ending string }{
	{ownCITestBuildFile, "ci-failed-targets-test-build.json"},
	{runner.BazelBEPFile, "ci-failed-targets.json"},
	{ownCIBuildFile, "ci-failed-targets-build.json"},
}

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
//     attempt at head, which concluded failure. Every step completed, one step failed and all
//     other steps succeeded or were skipped;
//   - one artifact bazel-bep, which GitHub's listing ties to that run at head and made after the
//     attempt started and still holds, and GitHub still answers the run's same attempt once the
//     artifact is read. An attempt that left no such artifact, or whose artifact GitHub no longer
//     holds, did not pass;
//   - CI's own record of how each Bazel command of the job ended (ownCIEndingFiles), one for each
//     stream and always one for bep.json. Each is version 1 of the producer github-actions and
//     names this repository, run, attempt and job. Exactly one says that its command timed out,
//     which only the job's own deadline records, and no record names a failed target: an attempt
//     whose records show no such stop did not pass. That record read the events its stream held
//     when the step ended. Each other record says that its command exited or did not start. The
//     stream of each command that started is there and holds the command its record names, and
//     no command that did not start has one;
//   - the artifact's ownCIEventFile names this pull request and baseRef, and the commit the job
//     tested, which each record of an ending names too;
//   - its Bazel streams, each read to its last whole line, whatever order the job wrote them in:
//     bep.json, the bazel test invocation, or the bazel build of a run that built first and started
//     no test (the job then renames build.json to bep.json); build.json, the bazel build; and
//     test-build.json, the build of the small tests that a pull request's job ran before them and
//     kept because that build did not succeed. No stream shows a failed target, action or test,
//     or a target aborted for a reason other than the stop's own (ownCIStopAborts) in the stream
//     the deadline stopped. Every other stream finished with success (for bazel test, also with
//     no eligible test, which ci.yaml passes). The stopped one has no finished event or Bazel's
//     interrupted one, and started after each other stream. A build.json with no bep.json is
//     unread: the test invocation, which runs before a test-first build, left no stream;
//   - each stream's optionsParsed holds the comparison kind pull-request and the same base, which
//     each record of an ending names. The commit the job tested is GitHub's merge of head into
//     the base branch: its parents are that base and head. The base commit the event's record
//     names is that base or comes before it: the base at the event or later, not at the read.
//
// A read that fails, and a timeout these records do not tie to this pull request, is
// mergebot.OwnCIUnread. Each read is the bot's call to GitHub (botRepo), and a complete read of a
// finished run's attempt is kept (ownCIKept).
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
	stepFailed := false
	for _, step := range job.Steps {
		if step.Status != "completed" || step.Conclusion == nil || !cievidence.Conclusion(*step.Conclusion).Ended() {
			return fact(mergebot.OwnCIUnread, "steps"), errors.New("the completed ci job has an unfinished step")
		}
		if *step.Conclusion == "success" || *step.Conclusion == "skipped" {
			continue
		}
		if passed {
			return fact(mergebot.OwnCIUnread, "steps"), errors.New("a step contradicts the ci job's success")
		}
		if stepFailed || !failedExactly(step.Conclusion) {
			return fact(mergebot.OwnCINotPassed, "other_step"), nil
		}
		stepFailed = true
	}
	if passed {
		return fact(mergebot.OwnCIPassed, ""), nil
	}
	if !stepFailed {
		return fact(mergebot.OwnCIUnread, "steps"), errors.New("the failed ci job has no unsuccessful step")
	}
	if run.RunStartedAt == nil {
		return fact(mergebot.OwnCIUnread, "attempt_start"), errors.New("the run's listing holds no run_started_at")
	}
	artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run.RunID, runner.BazelBEPArtifact)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "artifact"), err
	}
	var tied []delivery.FetchedArtifact
	untied, expired := false, 0
	for _, a := range artifacts {
		switch {
		case a.Name != runner.BazelBEPArtifact:
		case !a.CreatedAt.IsZero() && a.CreatedAt.Before(*run.RunStartedAt):
			// An earlier attempt's.
		case a.Expired:
			// GitHub no longer holds its bytes, and may list it with no run or head.
			expired++
		case a.RunID == run.RunID && a.HeadSHA == head && !a.CreatedAt.IsZero():
			tied = append(tied, a)
		default:
			untied = true
		}
	}
	switch {
	case untied || len(tied)+expired > 1:
		return fact(mergebot.OwnCIUnread, "artifact"), errors.New("GitHub's listing holds a bazel-bep artifact of the attempt that it does not tie to the run at the head, or more than one")
	case expired > 0:
		return fact(mergebot.OwnCINotPassed, "record_expired"), nil
	case len(tied) == 0:
		// The attempt left no record that could show a stop at the limit.
		return fact(mergebot.OwnCINotPassed, "no_record"), nil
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
	state, why := records.ended(fmt.Sprintf("%s/%s/%d/%d/%s", owner, name, run.RunID, attempt, job.Name), number, baseRef)
	if state != mergebot.OwnCIStoppedAtLimit {
		return fact(state, why), nil
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "tested_commit"), err
	}
	// The job tested GitHub's merge of head into the base branch, whose first parent is the base the
	// streams and records name, and the base commit the event's record names comes before it.
	tested, err := r.client.GitCommit(ctx, token, owner, name, records.event.HeadSHA)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "tested_commit"), err
	}
	if !slices.Equal(tested.Parents, []string{records.base, head}) {
		return fact(mergebot.OwnCIUnread, "tested_commit"), nil
	}
	base, err := r.client.MergeBase(ctx, token, owner, name, records.event.BaseSHA, records.base)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "merge_base"), err
	}
	if base != records.event.BaseSHA {
		return fact(mergebot.OwnCIUnread, "base"), nil
	}
	return fact(mergebot.OwnCIStoppedAtLimit, ""), nil
}

type ownCIRecords struct {
	event        ownCIEventRecord
	hasEvent     bool
	bazel        []ownCIStream
	unreadStream bool
	endings      map[string]ownCIEnding
	unreadEnding bool
	base         string
}

type ownCIEventRecord struct {
	PullRequest int    `json:"pull_request"`
	BaseRef     string `json:"base_ref"`
	BaseSHA     string `json:"base_sha"`
	HeadSHA     string `json:"head_sha"`
}

// ownCIEnding is CI's record of how one Bazel command of the job ended, in the fields the bot
// reads. A field a record leaves out reads as nil, so a record of an older version is not read as
// one that read its events or named no failed target.
type ownCIEnding struct {
	Version       int                `json:"version"`
	Producer      string             `json:"producer"`
	RunID         string             `json:"run_id"`
	HeadSHA       string             `json:"head_sha"`
	BaseSHA       *string            `json:"base_sha"`
	Command       *string            `json:"command"`
	Termination   string             `json:"termination"`
	EventsRead    *bool              `json:"events_read"`
	FailedTargets *[]json.RawMessage `json:"failed_targets"`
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
	for _, name := range []string{ownCITestBuildFile, runner.BazelBEPFile, ownCIBuildFile} {
		if !held(name) {
			continue
		}
		if err := delivery.VisitArtifactEntry(archive, name, runner.BazelBEPMaxBytes, func(input io.Reader) error {
			stream, err := readOwnCIStream(input)
			if err != nil {
				o.unreadStream = true
				_, err = io.Copy(io.Discard, input)
				return err
			}
			stream.file = name
			o.bazel = append(o.bazel, stream)
			return nil
		}); err != nil {
			return err
		}
	}
	for _, f := range ownCIEndingFiles {
		if !held(f.ending) {
			continue
		}
		if err := delivery.VisitArtifactEntry(archive, f.ending, ownCIEndingLimit, func(input io.Reader) error {
			data, err := io.ReadAll(input)
			if err != nil {
				return err
			}
			var ending ownCIEnding
			if json.Unmarshal(data, &ending) != nil {
				o.unreadEnding = true
				return nil
			}
			if o.endings == nil {
				o.endings = map[string]ownCIEnding{}
			}
			o.endings[f.stream] = ending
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
	case !commitid.Valid(o.event.BaseSHA) || !commitid.Valid(o.event.HeadSHA):
		return "event_record"
	}
	return ""
}

// ended reads how the job's Bazel commands ended from CI's own record of each (ownCIEndingFiles),
// ties the records to pull request number at baseRef by the event's record, then reads the streams
// against the records. Each record must name runID, the repository, run, attempt and job. A stop
// is the one record whose command timed out, which ci.yaml records only where its own deadline
// stopped Bazel, where no record names a failed target: an attempt whose records show no such
// stop, or that holds no record, did not pass. The records of a stop must name the commit the
// event's record names, which the job tested, and the record of the stopped command must have read
// the events its stream held when the step ended.
func (o *ownCIRecords) ended(runID string, number int, baseRef string) (mergebot.OwnCIState, string) {
	if o.unreadEnding {
		return mergebot.OwnCIUnread, "ending_record"
	}
	stopped, failed := "", false
	for _, f := range ownCIEndingFiles {
		e, ok := o.endings[f.stream]
		switch {
		case !ok:
			continue
		case e.Version != ownCIEndingVersion || e.Producer != ownCIEndingProducer || e.RunID != runID || e.FailedTargets == nil:
			return mergebot.OwnCIUnread, "ending_record"
		case e.Termination == ownCITimedOut && stopped != "":
			return mergebot.OwnCIUnread, "ending_records"
		case e.Termination == ownCITimedOut:
			stopped = f.stream
		}
		failed = failed || len(*e.FailedTargets) > 0
	}
	switch {
	case failed:
		return mergebot.OwnCINotPassed, "failed_target"
	case stopped == "":
		return mergebot.OwnCINotPassed, "no_timeout"
	}
	if why := o.unreadEvent(number, baseRef); why != "" {
		return mergebot.OwnCIUnread, why
	}
	if _, ok := o.endings[runner.BazelBEPFile]; !ok {
		return mergebot.OwnCIUnread, "ending_record"
	}
	for _, e := range o.endings {
		if e.HeadSHA != o.event.HeadSHA {
			return mergebot.OwnCIUnread, "ending_record"
		}
	}
	if e := o.endings[stopped]; e.EventsRead == nil || !*e.EventsRead {
		return mergebot.OwnCINotPassed, "events_unread"
	}
	if o.unreadStream {
		return mergebot.OwnCIUnread, "streams"
	}
	for _, f := range ownCIEndingFiles {
		e, recorded := o.endings[f.stream]
		held := o.holds(f.stream)
		switch {
		case !recorded || e.Termination == ownCINotStarted:
			if held {
				return mergebot.OwnCIUnread, "ending_streams"
			}
		case e.Termination != ownCITimedOut && e.Termination != ownCIExited:
			return mergebot.OwnCIUnread, "ending_records"
		case !held && e.Termination == ownCIExited:
			// A command that exited and left no stream ended before Bazel wrote its events.
			return mergebot.OwnCINotPassed, "exited_without_stream"
		case !held || e.Command == nil || *e.Command != o.stream(f.stream).command:
			return mergebot.OwnCIUnread, "ending_streams"
		}
	}
	if state, why := o.streams(stopped); state != mergebot.OwnCIStoppedAtLimit {
		return state, why
	}
	for _, e := range o.endings {
		if e.BaseSHA == nil || *e.BaseSHA != o.base {
			return mergebot.OwnCIUnread, "ending_base"
		}
	}
	return mergebot.OwnCIStoppedAtLimit, ""
}

// ownCIStreamCommands is the commands the job writes to each stream file.
var ownCIStreamCommands = map[string][]string{
	runner.BazelBEPFile: {"build", "test"},
	ownCIBuildFile:      {"build"},
	ownCITestBuildFile:  {"build"},
}

// streams reads the run's Bazel streams by what each shows, not by the order the job wrote them in,
// where stopped is the stream of the command the deadline stopped. A failure in any stream, or a
// stream that finished without success, is a failure; in the stopped stream, targets aborted with
// the stop's own reason and Bazel's interrupted finish are the stop. The stopped stream started
// after each other stream, every other one finished with success, and each holds the same base
// record. A build.json with no bep.json is unread: in a test-first job the test invocation before
// the build left no stream, and a build-first job renames build.json to bep.json where it started
// no test.
func (o *ownCIRecords) streams(stopped string) (mergebot.OwnCIState, string) {
	if o.unreadStream || !o.holds(stopped) || slices.ContainsFunc(o.bazel, func(s ownCIStream) bool {
		return !slices.Contains(ownCIStreamCommands[s.file], s.command)
	}) {
		return mergebot.OwnCIUnread, "streams"
	}
	if slices.ContainsFunc(o.bazel, func(s ownCIStream) bool { return s.failed(s.file == stopped) }) {
		return mergebot.OwnCINotPassed, "bazel_failure"
	}
	last := o.stream(stopped)
	switch {
	case last.finished && !last.stopEnd:
		return mergebot.OwnCINotPassed, "bazel_finished"
	case slices.ContainsFunc(o.bazel, func(s ownCIStream) bool { return s.file != stopped && !s.finished }):
		return mergebot.OwnCIUnread, "streams"
	case o.holds(ownCIBuildFile) && !o.holds(runner.BazelBEPFile):
		return mergebot.OwnCIUnread, "build_stream_without_test_stream"
	}
	if len(o.bazel) > 1 && slices.ContainsFunc(o.bazel, func(s ownCIStream) bool {
		return s.started.IsZero() || s.file != stopped && !s.started.Before(last.started)
	}) {
		return mergebot.OwnCIUnread, "stopped_stream_not_last"
	}
	kind, base := o.bazel[0].kind, o.bazel[0].base
	for _, s := range o.bazel {
		switch {
		case s.kind == "" || !commitid.Valid(s.base):
			return mergebot.OwnCIUnread, "base_record"
		case s.kind != kind || s.base != base:
			return mergebot.OwnCIUnread, "base_records_differ"
		}
	}
	if kind != ownCIBaseKind {
		return mergebot.OwnCIUnread, "base_kind"
	}
	o.base = base
	return mergebot.OwnCIStoppedAtLimit, ""
}

func (o *ownCIRecords) holds(file string) bool {
	return slices.ContainsFunc(o.bazel, func(s ownCIStream) bool { return s.file == file })
}

// stream is the stream of file, which the records hold.
func (o *ownCIRecords) stream(file string) ownCIStream {
	return o.bazel[slices.IndexFunc(o.bazel, func(s ownCIStream) bool { return s.file == file })]
}

type ownCIStream struct {
	file, command                       string
	started                             time.Time
	finished, success, noTests, failure bool
	// interrupted is a target or test aborted with the stop's own reason; stopEnd is Bazel's
	// finish of an interrupted command.
	interrupted, stopEnd bool
	kind, base           string
}

// passed is a finished stream whose command succeeded. ci.yaml also passes bazel test's exit 4,
// where no selected target is an eligible test.
func (s ownCIStream) passed() bool {
	return s.success || s.command == "test" && s.noTests
}

// failed is a stream that shows a failure. In the stream the deadline stopped, targets aborted with
// the stop's own reason and Bazel's interrupted finish are the stop, not a failure.
func (s ownCIStream) failed(stopped bool) bool {
	switch {
	case s.failure, s.interrupted && !stopped:
		return true
	case !s.finished:
		return false
	case stopped && s.stopEnd:
		return false
	}
	return !s.passed()
}

type ownCIBazelEvent struct {
	ID struct {
		TargetCompleted *struct {
			Aspect string `json:"aspect"`
		} `json:"targetCompleted"`
	} `json:"id"`
	Started *struct {
		Command   string    `json:"command"`
		StartTime time.Time `json:"startTime"`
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
	Aborted *struct {
		Reason string `json:"reason"`
	} `json:"aborted"`
	Action *struct {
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
			s.command, s.started = event.Started.Command, event.Started.StartTime
		}
		if f := event.Finished; f != nil {
			s.finished = true
			s.success = f.ExitCode != nil && f.ExitCode.Name == "SUCCESS" && f.ExitCode.Code == 0
			s.noTests = f.ExitCode != nil && f.ExitCode.Name == "NO_TESTS_FOUND" && f.ExitCode.Code == 4
			s.stopEnd = f.ExitCode != nil && f.ExitCode.Name == ownCIStopExit && f.ExitCode.Code == ownCIStopExitCode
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
		case event.Aborted != nil && slices.Contains(ownCIStopAborts, event.Aborted.Reason):
			s.interrupted = true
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
