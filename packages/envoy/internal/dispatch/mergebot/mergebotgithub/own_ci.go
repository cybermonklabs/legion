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
	"strconv"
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
	ownCIEvent         = "pull_request"
	ownCITimeoutLevel  = "failure"
	ownCITimeoutPrefix = "The action '" + runner.BazelBuildStep + "' has timed out after "
	ownCITimeoutSuffix = " minutes."
	ownCIEventFile     = "event.json"
	ownCIBuildFile     = "build.json"
	ownCITestBuildFile = "test-build.json"
	ownCIGuardFile     = "go-work-sum-bep.json"
	// ci-build-and-test.sh records the guard's invocation wherever that phase started, so this
	// record can be there where Bazel ended before it opened the stream above.
	ownCIGuardRecordFile = "ci-failed-targets-guard.json"
	ownCIEventLimit      = 64 << 10
	// An ending record holds a row for each test the invocation judged and each attempt it kept,
	// so a run of some thousands of tests writes one of some megabytes. One real record of 125
	// tests was 96,234 bytes, which the event bound above would refuse.
	ownCIRecordLimit    = 32 << 20
	ownCIBaseKind       = "pull-request"
	ownCIBaseKindOption = "--repo_env=LEGION_BASE_KIND="
	ownCIBaseSHAOption  = "--repo_env=LEGION_BASE_SHA="
	ownCIStreamLineMost = 64 << 20
)

const ownCIKeptMost = 4096

// OwnCIDefaultLimitMinutes is the limit of the Bazel build step where a deployment sets none. Each
// operator gives that step its own limit: cybermonklabs/legion's ci.yaml gave it 20 minutes at
// a1e28d8b and gives it 60 now, so a deployment of the bot states its own value in its setting
// (DISPATCH_MERGE_BOT_CI_TIMEOUT_MINUTES) and no operator's number is written here.
const OwnCIDefaultLimitMinutes = 20

// ownCITimedOut reports whether a check-run annotation is GitHub's own report that the Bazel build
// step reached the time limit of its step. GitHub writes the limit the step carries into the
// message, so the rule reads the whole number of minutes the message states and takes the stop only
// where that number is the limit the deployment sets.
func ownCITimedOut(message string, limit int) bool {
	minutes, ok := strings.CutPrefix(message, ownCITimeoutPrefix)
	if !ok {
		return false
	}
	minutes, ok = strings.CutSuffix(minutes, ownCITimeoutSuffix)
	if !ok || minutes == "" {
		return false
	}
	for _, digit := range minutes {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	stated, err := strconv.Atoi(minutes)
	return err == nil && stated == limit
}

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
//     failure: GitHub's report that Build and test timed out at the limit of its step, naming the
//     number of minutes the deployment's setting states (OwnCIDefaultLimitMinutes where it states
//     none);
//   - the run has one attempt: a rerun's artifact cannot be tied to one attempt, so a timeout of a
//     run with more than one attempt is unread;
//   - one artifact bazel-bep, which GitHub's listing ties to that run at head and made after the
//     attempt started, holds ownCIEventFile, which names this pull request and baseRef, and
//     GitHub still answers the run's attempt 1 once the artifact is read;
//   - its Bazel streams, read each to its last whole line: test-build.json, go-work-sum-bep.json,
//     build.json and bep.json, each of one invocation of ci.yaml's job (its Collect test reports
//     renames build.json to bep.json where the test invocation never started). The invocation that
//     started last is the one the limit stopped. A test invocation with no build invocation, and a
//     build.json with no bep.json, are unread. Every invocation before the stopped one ends with
//     success, the stopped one has no finished event or ends INTERRUPTED, and no stream shows a
//     failed target, a failed action or a failed test. Only the stopped stream may hold Bazel's own
//     USER_INTERRUPTED and INCOMPLETE aborts;
//   - the first stream's optionsParsed holds the comparison kind pull-request and a base that is
//     the merge base of head with the base commit the event's record names, the base at the
//     event, not at the read.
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
	buildFailed := false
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
		if buildFailed || step.Name != runner.BazelBuildStep || !failedExactly(step.Conclusion) {
			return fact(mergebot.OwnCINotPassed, "other_step"), nil
		}
		buildFailed = true
	}
	if passed {
		return fact(mergebot.OwnCIPassed, ""), nil
	}
	if !buildFailed {
		return fact(mergebot.OwnCIUnread, "steps"), errors.New("the failed ci job has no unsuccessful step")
	}
	token, err := r.client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "annotations"), err
	}
	annotations, err := r.client.CheckRunAnnotations(ctx, token, owner, name, job.CheckRunID)
	if err != nil {
		return fact(mergebot.OwnCIUnread, "annotations"), err
	}
	foundTimeout := false
	for _, annotation := range annotations {
		switch annotation.Level {
		case ownCITimeoutLevel:
			if foundTimeout || !ownCITimedOut(annotation.Message, r.ownCILimitMinutes()) {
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
	if state, why := records.unreadRecords(); state != mergebot.OwnCIStoppedAtLimit {
		return fact(state, why), nil
	}
	// ci.yaml takes the base it gives Bazel from the first parent of the commit GitHub tested
	// (its "Expected the pull request head as the second parent"), which is the base branch as it
	// stood when GitHub built that commit: the commit the event named, or one after it where the
	// branch moved between the two. So the event's base commit is the ancestor to require here.
	// A base outside that history is some other branch's, and ties the stop to another comparison.
	if records.base != records.event.BaseSHA {
		ancestor, err := r.client.MergeBase(ctx, token, owner, name, records.event.BaseSHA, records.base)
		if err != nil {
			return fact(mergebot.OwnCIUnread, "merge_base"), err
		}
		if ancestor != records.event.BaseSHA {
			return fact(mergebot.OwnCIUnread, "base"), nil
		}
	}
	return fact(mergebot.OwnCIStoppedAtLimit, ""), nil
}

type ownCIRecords struct {
	event        ownCIEventRecord
	hasEvent     bool
	endings      map[string]ownCIEndingRecord
	unreadRecord bool
	invocations  []ownCIStream
	unreadStream bool
	base         string
}

// unreadRecords judges the ending records ci-build-and-test.sh writes beside the streams. They hold
// what the workflow saw of each invocation: a failed target of a stream whose last event lost its
// newline, and the guard's invocation wherever that phase started, whose stream can be missing
// because Bazel ended before it opened its event file.
func (o *ownCIRecords) unreadRecords() (mergebot.OwnCIState, string) {
	if o.unreadRecord {
		return mergebot.OwnCIUnread, "record"
	}
	for _, record := range o.endings {
		if len(record.FailedTargets) > 0 {
			return mergebot.OwnCINotPassed, "bazel_failure"
		}
	}
	guard, held := o.endings[ownCIGuardFile]
	if !held {
		// ci-build-and-test.sh records the guard wherever that phase started, so its stream without
		// its record is an archive this reader cannot judge.
		if slices.ContainsFunc(o.invocations, func(s ownCIStream) bool { return s.file == ownCIGuardFile }) {
			return mergebot.OwnCIUnread, "guard_record"
		}
		return mergebot.OwnCIStoppedAtLimit, ""
	}
	if guard.ExitCode == nil || *guard.ExitCode != 0 {
		return mergebot.OwnCINotPassed, "bazel_failure"
	}
	if guard.Termination != "exited" || !guard.EventsRead {
		return mergebot.OwnCIUnread, "guard_record"
	}
	if !slices.ContainsFunc(o.invocations, func(s ownCIStream) bool { return s.file == ownCIGuardFile }) {
		return mergebot.OwnCIUnread, "guard_record"
	}
	return mergebot.OwnCIStoppedAtLimit, ""
}

// ownCIEndingRecord holds the fields of an ending record that decide a stop, as
// .github/scripts/ci-failed-targets.py writes them.
// ownCIRecordFiles names the ending record ci-build-and-test.sh writes for each stream.
var ownCIRecordFiles = map[string]string{
	ownCITestBuildFile:  "ci-failed-targets-test-build.json",
	runner.BazelBEPFile: "ci-failed-targets.json",
	ownCIGuardFile:      ownCIGuardRecordFile,
	ownCIBuildFile:      "ci-failed-targets-build.json",
}

type ownCIEndingRecord struct {
	Command       string            `json:"command"`
	Termination   string            `json:"termination"`
	ExitCode      *int              `json:"exit_code"`
	EventFile     string            `json:"event_file"`
	EventsRead    bool              `json:"events_read"`
	StoppedAt     *int              `json:"stopped_at"`
	FailedTargets []json.RawMessage `json:"failed_targets"`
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
	o.endings = map[string]ownCIEndingRecord{}
	for stream, name := range ownCIRecordFiles {
		if !held(name) {
			continue
		}
		if err := delivery.VisitArtifactEntry(archive, name, ownCIRecordLimit, func(input io.Reader) error {
			data, err := io.ReadAll(input)
			if err != nil {
				return err
			}
			var record ownCIEndingRecord
			if json.Unmarshal(data, &record) != nil {
				o.unreadRecord = true
				return nil
			}
			o.endings[stream] = record
			return nil
		}); err != nil {
			return err
		}
	}
	for _, name := range []string{ownCITestBuildFile, ownCIGuardFile, ownCIBuildFile, runner.BazelBEPFile} {
		if !held(name) {
			continue
		}
		if err := delivery.VisitArtifactEntry(archive, name, runner.BazelBEPMaxBytes, func(input io.Reader) error {
			// ci.yaml snapshots the stream's length before its cleanup, because Bazel can outlive the
			// step and the cleanup can make it report failures the invocation did not have. The record
			// counts to that bound, so this read takes the same events and no more.
			events := input
			if bound := o.endings[name].StoppedAt; bound != nil && *bound >= 0 {
				events = io.LimitReader(input, int64(*bound))
			}
			stream, err := readOwnCIStream(events)
			if err != nil {
				o.unreadStream = true
				_, err = io.Copy(io.Discard, input)
				return err
			}
			// The entry is read whole whatever the bound, so the archive's own checks still see it.
			if _, err := io.Copy(io.Discard, input); err != nil {
				return err
			}
			stream.file = name
			o.invocations = append(o.invocations, stream)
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

// streams reads the invocations of the attempt. ci.yaml's job ci runs them one after another and
// writes each to its own file: test-build.json for the build of the test targets, bep.json for the
// test invocation, and build.json for the build that follows it (Collect test reports renames
// build.json to bep.json where the test invocation never started). A later version of that job can
// order its phases differently, so the order here is the one each stream states: the invocation
// that started last is the one the limit stopped, and every earlier one must have ended with
// success. A test invocation with no build invocation before it is unread.
func (o *ownCIRecords) streams() (mergebot.OwnCIState, string) {
	if o.unreadStream || len(o.invocations) == 0 {
		return mergebot.OwnCIUnread, "streams"
	}
	streams := make([]*ownCIStream, 0, len(o.invocations))
	for i := range o.invocations {
		stream := &o.invocations[i]
		if stream.start.IsZero() && len(o.invocations) > 1 {
			return mergebot.OwnCIUnread, "streams"
		}
		tested := stream.file == runner.BazelBEPFile || stream.file == ownCIGuardFile
		if stream.command != "build" && !(stream.command == "test" && tested) {
			return mergebot.OwnCIUnread, "streams"
		}
		streams = append(streams, stream)
	}
	slices.SortStableFunc(streams, func(a, b *ownCIStream) int { return a.start.Compare(b.start) })
	// A test invocation builds what it runs, and ci.yaml builds the test targets in an invocation of
	// its own before it. Where the artifact holds the test stream alone, no stream shows that build,
	// so the stop is unread.
	built := slices.ContainsFunc(streams, func(s *ownCIStream) bool { return s.command == "build" })
	if !built {
		return mergebot.OwnCIUnread, "test_stream_without_build_stream"
	}
	// ci.yaml runs its final build after the tests, so build.json never stands without bep.json.
	held := func(file string) bool {
		return slices.ContainsFunc(streams, func(s *ownCIStream) bool { return s.file == file })
	}
	if held(ownCIBuildFile) && !held(runner.BazelBEPFile) {
		return mergebot.OwnCIUnread, "streams"
	}
	stopped := streams[len(streams)-1]
	if len(streams) > 1 && !streams[len(streams)-2].start.Before(stopped.start) {
		return mergebot.OwnCIUnread, "streams"
	}
	for _, stream := range streams {
		// The limit stops the last invocation, which leaves Bazel's own interruption in its stream.
		if stream.failure || stream.aborted && stream != stopped {
			return mergebot.OwnCINotPassed, "bazel_failure"
		}
		if stream == stopped {
			continue
		}
		switch {
		case !stream.finished:
			return mergebot.OwnCIUnread, "streams"
		case !stream.succeeded():
			return mergebot.OwnCINotPassed, "bazel_failure"
		}
	}
	if stopped.finished && !stopped.interrupted() {
		return mergebot.OwnCINotPassed, "bazel_finished"
	}
	first := streams[0]
	switch {
	case first.kind == "" || !commitid.Valid(first.base):
		return mergebot.OwnCIUnread, "base_record"
	case first.kind != ownCIBaseKind:
		return mergebot.OwnCIUnread, "base_kind"
	}
	for _, stream := range streams[1:] {
		// A stream that states another comparison, or none, ties the stop to no one base.
		if stream.kind != "" && stream.kind != first.kind || stream.base != "" && stream.base != first.base {
			return mergebot.OwnCIUnread, "base_record"
		}
	}
	o.base = first.base
	return mergebot.OwnCIStoppedAtLimit, ""
}

type ownCIStream struct {
	file, command    string
	start            time.Time
	finished         bool
	exitName         string
	exitCode         int
	aborted, failure bool
	kind, base       string
}

// succeeded reports Bazel's own report that the invocation ended well. Bazel's JSON leaves out a
// code of 0, and the test invocation that found no test to run ends with NO_TESTS_FOUND, which
// ci.yaml reads as a pass (its "Bazel exits 4 if none of the affected targets is an eligible test").
// ci.yaml maps that code in its own test phase alone, the one that writes bep.json, so the Go
// workspace guard's invocation keeps it as the failure Bazel means by it.
func (s *ownCIStream) succeeded() bool {
	return s.exitName == "SUCCESS" && s.exitCode == 0 ||
		s.command == "test" && s.file == runner.BazelBEPFile && s.exitName == "NO_TESTS_FOUND" && s.exitCode == 4
}

// interrupted reports the finish Bazel writes when something stops it, which the limit does.
func (s *ownCIStream) interrupted() bool {
	return s.exitName == "INTERRUPTED" && s.exitCode == 8
}

type ownCIBazelEvent struct {
	ID struct {
		TargetCompleted *struct {
			Aspect string `json:"aspect"`
		} `json:"targetCompleted"`
	} `json:"id"`
	Started *struct {
		Command string `json:"command"`
		// Bazel writes the start as RFC 3339 in startTime, and as a string or a number of
		// milliseconds in the older startTimeMillis. It writes at least one of the two.
		StartTime       string          `json:"startTime"`
		StartTimeMillis json.RawMessage `json:"startTimeMillis"`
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
			s.command = event.Started.Command
			start, err := ownCIStart(event.Started.StartTime, event.Started.StartTimeMillis)
			if err != nil {
				return ownCIStream{}, err
			}
			s.start = start
		}
		if f := event.Finished; f != nil {
			if s.finished {
				return ownCIStream{}, errors.New("the stream finishes its invocation more than once")
			}
			s.finished = true
			if f.ExitCode != nil {
				s.exitName, s.exitCode = f.ExitCode.Name, f.ExitCode.Code
			}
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
		if a := event.Aborted; a != nil {
			s.aborted = true
			// Bazel aborts what it had not finished when something stops it. Any other reason is
			// the build's own failure.
			if a.Reason != "USER_INTERRUPTED" && a.Reason != "INCOMPLETE" {
				s.failure = true
			}
		}
		switch {
		case event.Action != nil && !event.Action.Success,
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

// ownCIStart reads the moment a Bazel invocation started from its own BuildStarted event.
func ownCIStart(stated string, millis json.RawMessage) (time.Time, error) {
	if stated != "" {
		return time.Parse(time.RFC3339, stated)
	}
	text := strings.Trim(string(millis), `"`)
	if text == "" {
		return time.Time{}, nil
	}
	ms, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return time.Time{}, errors.New("the stream's start is no number of milliseconds")
	}
	return time.UnixMilli(ms).UTC(), nil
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
