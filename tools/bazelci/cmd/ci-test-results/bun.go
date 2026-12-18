package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bazelbuild/buildtools/build"
	"github.com/sjawhar/legion/tools/bazelci/bep"
	gh "github.com/sjawhar/legion/tools/bazelci/github"
)

// The Bun kept profile runs the pinned Bun reader, bun_test_reports.py, offline on each side's
// bound artifacts, and requires each test that passed at the base in a required file to pass at
// the head, under its own file and name or the ones its move names.
const (
	// bunWrapperPrefix and bunLegPrefix begin a wrapper artifact's name, followed by its job's id,
	// and a Bazel leg's, as the reader reads them.
	bunWrapperPrefix = "bun-test-reports-"
	bunLegPrefix     = "bazel-bep-"
	// A Bazel run's build events and its list of targets, at the root of an older leg's artifact; a
	// current leg's run directory holds its own (bunRunMembers).
	bunStream  = "bep.json"
	bunTargets = "targets.txt"
	// bunPattern is the suffix of a report's -t pattern file beside it.
	bunPattern = ".t"
	// bunResultsPrefix and bunCachePrefix begin the names of per-invocation Bazel results and cache
	// artifacts, which no ci.yaml job uploads and the reader does not read.
	bunResultsPrefix = "bazel-results-"
	bunCachePrefix   = "bazel-cache-"
	// bunEmptyPart is the file .github/scripts/ci-leg.sh validate writes at a leg's root where the
	// selection gave the leg no target: the leg runs no test, so its artifact holds this file and
	// no Bazel run (EMPTY_PART in bun_test_reports.py).
	bunEmptyPart = "empty-part"
	// bunRunnerTag is the tag bazel/bun/defs.bzl gives each Bun test target but the public test of
	// a bun_test with services, which it moves to that test's inner target.
	bunRunnerTag = "bun-runner"
)

// bunKinds are the BEP kinds of a bun_test target's public test (bazel/bun/defs.bzl): its sh_test,
// or with services the rules_itest service_test, which a deadline wraps in a timed_service_test
// (bazel/sh/defs.bzl's service_runner_test).
var bunKinds = []string{wrapperKind, "service_test rule", "timed_service_test rule"}

// bunLabel is a label of the main repository, with its package and its name, and bunTargetName
// the names defs.bzl gives a bun_test target: the reader reads a result of each such label.
var (
	bunLabel      = regexp.MustCompile(`^@{0,2}//([^:]*):(.+)$`)
	bunTargetName = regexp.MustCompile(`^bun_test(_.+)?$`)
)

// bunRuns are the directories of a current leg's Bazel runs (.github/scripts/ci-leg.sh): ordinary/
// for its ordinary run, and fresh/ for its run from nothing on a run that owes the daily pair. The
// older layout holds its one run at the artifact's root, which "" names here.
var bunRuns = []string{"ordinary", "fresh"}

// bunRunMembers gives the members of the artifact that hold a Bazel run's build events and its
// targets file, as run_members in bun_test_reports.py does: bep.json and targets.txt for the run at
// the root; for a run directory, its bep.json and the targets.txt of its Go ledger, which
// .github/scripts/leg-evidence.sh names for the artifact's name after bazel-bep-.
func bunRunMembers(artifact, run string) (events, targets string) {
	if run == "" {
		return bunStream, bunTargets
	}
	return run + "/" + bunStream, run + "/go-test-events/bazel/" + strings.TrimPrefix(artifact, bunLegPrefix) + "/" + bunTargets
}

// bunEvents says the member holds the build events of a run the reader reads: bep.json at the
// artifact's root or in a run directory. The copy of a run's build events in its Go ledger is none.
func bunEvents(member string) bool {
	return member == bunStream || slices.ContainsFunc(bunRuns, func(run string) bool { return member == run+"/"+bunStream })
}

// bunTarget gives the package of a label named as a bun_test target is, whose results the reader
// reads, and whether the label is so named, as bun_target in bun_test_reports.py does.
func bunTarget(label string) (pkg string, ok bool) {
	m := bunLabel.FindStringSubmatch(label)
	if m == nil || !bunTargetName.MatchString(m[2]) {
		return "", false
	}
	return m[1], true
}

// bunWrapper says the source is the wrapper artifact of its own job.
func bunWrapper(s sourceInput) bool {
	return s.Artifact != nil && s.Artifact.Name == bunWrapperPrefix+strconv.FormatInt(s.JobID, 10)
}

// bunLeg says the source is a Bazel leg's artifact that binds the build events of a run.
func bunLeg(s sourceInput) bool {
	return s.Artifact != nil && strings.HasPrefix(s.Artifact.Name, bunLegPrefix) &&
		slices.ContainsFunc(s.Artifact.Members, func(f memberInput) bool { return bunEvents(f.Path) })
}

// bunEmptyLeg says the source is a Bazel leg's artifact of a validated empty part: it binds
// empty-part and the build events of no run.
func bunEmptyLeg(s sourceInput) bool {
	return s.Artifact != nil && strings.HasPrefix(s.Artifact.Name, bunLegPrefix) && !bunLeg(s) &&
		slices.ContainsFunc(s.Artifact.Members, func(f memberInput) bool { return f.Path == bunEmptyPart })
}

// bunUnread says why the pinned reader does not read the source's artifact, or nil where it does:
// the wrapper artifact of its own job, a Bazel leg's artifact that binds the build events of a run,
// or one of a validated empty part. The reader reads artifacts of no other name (BAZEL_PREFIX,
// stored_artifacts and run_artifacts in bun_test_reports.py).
func bunUnread(s sourceInput) error {
	name := s.Artifact.Name
	switch {
	case bunWrapper(s), bunLeg(s), bunEmptyLeg(s):
		return nil
	case strings.HasPrefix(name, bunResultsPrefix), strings.HasPrefix(name, bunCachePrefix):
		return fmt.Errorf("source %s: %s is a per-invocation Bazel results or cache artifact, which no ci.yaml job uploads and the pinned reader does not read", s.Key, name)
	case strings.HasPrefix(name, bunWrapperPrefix):
		return fmt.Errorf("source %s: the reader reads %s as the wrapper artifact of job %s, and the source's job_id is %d", s.Key, name, strings.TrimPrefix(name, bunWrapperPrefix), s.JobID)
	case strings.HasPrefix(name, bunLegPrefix):
		return fmt.Errorf("source %s: the Bazel leg artifact %s declares no member bep.json, ordinary/bep.json or fresh/bep.json, the build events of a run the reader reads, and no %s, which marks a leg that ran no test", s.Key, name, bunEmptyPart)
	}
	return fmt.Errorf("source %s: the pinned reader reads only %s<job id> and %s* artifacts, not %s", s.Key, bunWrapperPrefix, bunLegPrefix, name)
}

// bunName says an artifact name can name a directory of a side's store: one path component, with
// no separator or NUL, that begins with a producer's prefix and names something after it.
func bunName(name string) bool {
	rest, ok := strings.CutPrefix(name, bunLegPrefix)
	if !ok {
		rest, ok = strings.CutPrefix(name, bunWrapperPrefix)
	}
	return ok && rest != "" && !strings.ContainsAny(name, "/\\\x00")
}

// bunIdentity says s names a test as `<file>: <name>`: a member path cannot hold a colon, so the
// first ": " ends the file.
func bunIdentity(s string) bool {
	file, name, ok := strings.Cut(s, ": ")
	return ok && validMember(file) && name != "" && !strings.ContainsAny(s, "\r\n")
}

// bunSide is the side a commit's artifacts are read on: head_sha's on the head, base_sha's and the
// bound measurement commit's on the base; none for any other commit.
func (m *proofManifest) bunSide(commit string) string {
	switch {
	case commit == m.HeadSHA:
		return "head"
	case commit == m.BaseSHA, commit != "" && commit == m.Binding.MeasurementCommit:
		return "base"
	}
	return ""
}

// bunJob is a job as the reader's jobs.json holds it (bun_test_reports.run_jobs).
type bunJob struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Attempt     int       `json:"attempt"`
	Conclusion  *string   `json:"conclusion"`
	Steps       []gh.Step `json:"steps"`
	StartedAt   *string   `json:"started_at"`
	CompletedAt *string   `json:"completed_at"`
}

// bunJobOf is a source's job as the live job listing of its attempt gives it. A diagnostic has no
// listing: its job has no conclusion, steps or times, so the reader matches no artifact to it and
// prints an unknown line that says so.
func bunJobOf(files *sourceFiles, s sourceInput) bunJob {
	j := bunJob{ID: s.JobID, Name: s.JobName, Attempt: s.Attempt, Steps: []gh.Step{}}
	for _, o := range files.jobs[runKey{s.RunID, s.Attempt}] {
		if o.ID != s.JobID {
			continue
		}
		started, completed := o.StartedAt.UTC().Format(time.RFC3339), o.CompletedAt.UTC().Format(time.RFC3339)
		j.Conclusion, j.StartedAt, j.CompletedAt = &o.Conclusion, &started, &completed
		if o.Steps != nil {
			j.Steps = o.Steps
		}
	}
	return j
}

// bunArtifact is an artifact as the reader's artifacts.json holds it: its id, and no refusal.
type bunArtifact struct {
	ID      int64   `json:"id"`
	Refusal *string `json:"refusal"`
}

// bunInput is an input a read takes: a wrapper artifact whole, the empty-part of a leg that ran no
// test, or one bound executed Bazel result with the member of the run's build events that holds it,
// since one leg's artifact can hold two runs. noTests says the result's test.xml declares
// tests="0", so the reader prints no line of it.
type bunInput struct {
	Side      string        `json:"side"`
	Source    string        `json:"source"`
	RunID     int64         `json:"run_id"`
	Attempt   int           `json:"attempt"`
	JobID     int64         `json:"job_id"`
	Commit    string        `json:"commit"`
	Artifact  string        `json:"artifact"`
	EmptyPart bool          `json:"empty_part,omitempty"`
	Events    string        `json:"events,omitempty"`
	Report    string        `json:"report,omitempty"`
	Result    *bep.ResultID `json:"result,omitempty"`
	noTests   bool
}

func bunInputOf(s sourceInput) bunInput {
	return bunInput{Source: s.Key, RunID: s.RunID, Attempt: s.Attempt, JobID: s.JobID, Commit: s.HeadSHA, Artifact: s.Artifact.Name}
}

func (in bunInput) line() string {
	line := fmt.Sprintf("REPORT side=%s run=%d/%d job=%d commit=%s artifact=%s", in.Side, in.RunID, in.Attempt, in.JobID, in.Commit, in.Artifact)
	r := in.Result
	switch {
	case in.EmptyPart:
		return line + " " + bunEmptyPart
	case r == nil:
		return line + " wrapper"
	}
	return line + fmt.Sprintf(" events=%s report=%s result=%s configuration=%s bazel_run=%d shard=%d bazel_attempt=%d executed", in.Events, in.Report, r.Label, r.Configuration, r.Run, r.Shard, r.Attempt)
}

// readerReport is the report the reader names the input's result by (run_lines in
// bun_test_reports.py): `<artifact> <label>` for the run at the artifact's root and
// `<artifact>/<run> <label>` for a run directory, then ` (run r, shard s, attempt a)` unless all
// three are 1.
func (in bunInput) readerReport() string {
	report := in.Artifact
	if run := path.Dir(in.Events); run != "." {
		report += "/" + run
	}
	k := readerKey(*in.Result)
	report += " " + k.Label
	if k.Run != 1 || k.Shard != 1 || k.Attempt != 1 {
		report += fmt.Sprintf(" (run %d, shard %d, attempt %d)", k.Run, k.Shard, k.Attempt)
	}
	return report
}

// bunRefusal is an UNSUPPORTED row: a refused source or report, an unknown line of the reader, or
// a row the reader read from a result Bazel reused.
type bunRefusal struct {
	Side    string `json:"side"`
	Subject string `json:"subject"`
	Reason  string `json:"reason"`
}

func (u bunRefusal) line() string {
	return fmt.Sprintf("UNSUPPORTED %s %s: %s", u.Side, u.Subject, u.Reason)
}

// bunArtifactRead is what checking one artifact gives: the inputs it supplies, the members the
// reader reads of it, the labels whose packages' BUILD files the reader reads, and its refusals.
type bunArtifactRead struct {
	inputs  []bunInput
	members []inputRef
	labels  []string
	refused []bunRefusal
}

// wrapperInput takes a wrapper artifact whole: the reader reads every run it holds, so each of its
// files must be bound.
func wrapperInput(files *sourceFiles, s sourceInput) bunArtifactRead {
	r := bunArtifactRead{inputs: []bunInput{bunInputOf(s)}}
	declared := make(map[string]bool, len(s.Artifact.Members))
	for _, f := range s.Artifact.Members {
		declared[f.Path] = true
		r.members = append(r.members, inputRef{s.Key, f.Path})
	}
	for _, name := range files.archived[s.Key] {
		if !declared[name] {
			r.refused = append(r.refused, bunRefusal{Subject: s.Key, Reason: fmt.Sprintf("the artifact holds %q, which the manifest does not bind: the reader reads a wrapper artifact whole", name)})
		}
	}
	return r
}

// emptyLegInput takes a leg of a validated empty part as the reader reads one (empty_part_alone):
// its archive holds empty-part and no other entry, a directory included, so the reader reads no run
// of it and prints nothing for it, and the store holds that file alone. An archive that holds any
// other entry beside it is refused, since the reader then reads its root as a run.
func emptyLegInput(files *sourceFiles, s sourceInput) bunArtifactRead {
	for _, name := range slices.Concat(files.archived[s.Key], files.directories[s.Key]) {
		if name != bunEmptyPart {
			return bunArtifactRead{refused: []bunRefusal{{Subject: s.Key, Reason: fmt.Sprintf("the manifest binds the artifact as the leg of an empty part, and it holds %s beside empty-part, so the reader reads its root as a run", name)}}}
		}
	}
	in := bunInputOf(s)
	in.EmptyPart = true
	return bunArtifactRead{inputs: []bunInput{in}, members: []inputRef{{s.Key, bunEmptyPart}}}
}

// readerKey is a result as the reader names it: its label, run, shard and attempt, with no
// configuration, each number the build event leaves out read as 1.
func readerKey(id bep.ResultID) bep.ResultID {
	one := func(n int32) int32 {
		if n == 0 {
			return 1
		}
		return n
	}
	return bep.ResultID{Label: id.Label, Run: one(id.Run), Shard: one(id.Shard), Attempt: one(id.Attempt)}
}

// bunResult finds the executed result of a target configured as one of bunKinds and its completed
// build.
func bunResult(stream *bep.Stream, id bep.ResultID) (*bep.TestResult, error) {
	r, err := executedResult(stream, id)
	if err != nil {
		return nil, err
	}
	configured := slices.ContainsFunc(stream.Configured, func(c bep.Configured) bool {
		return c.Label == id.Label && slices.Contains(bunKinds, c.TargetKind)
	})
	if _, _, completed := targetKinds(stream, id); !configured || !completed {
		return nil, fmt.Errorf("BEP result has no configured bun_test target (%s)/completed target binding", strings.Join(bunKinds, ", "))
	}
	return r, nil
}

// legInput checks a Bazel leg's artifact run by run, for each run the reader reads of it, as
// leg_lines in bun_test_reports.py finds them: the run at the artifact's root where the archive
// holds a bep.json or a targets.txt there or no entry in a run directory, and each run directory
// the archive holds an entry in, fresh/ only beside ordinary/. Each such run's bep.json is bound, a
// complete invocation and holds no id of other than one key. Each result the reader reads of the
// run, the result of each label named as a bun_test target's but a harness (isHarness), has one
// report of its own and no other result of its name in that run, and each such label the run's
// build events name in a configuration has a result there. Each report's result is an executed
// result of a target of bunKinds so named, and each report's test.xml is that result's own output
// under the run's directory, at a URI the reader reads as Go does. A refusal of one run refuses the
// whole artifact.
func legInput(m *proofManifest, files *sourceFiles, s sourceInput, harness bunHarness) (bunArtifactRead, error) {
	var r bunArtifactRead
	refuse := func(subject, format string, args ...any) {
		r.refused = append(r.refused, bunRefusal{Subject: subject, Reason: fmt.Sprintf(format, args...)})
	}
	archived := make(map[string]bool, len(files.archived[s.Key]))
	for _, member := range files.archived[s.Key] {
		archived[member] = true
	}
	declared := make(map[string]bool, len(s.Artifact.Members))
	for _, f := range s.Artifact.Members {
		declared[f.Path] = true
	}
	// A file the reader reads of a run, its targets file, or beside a test.xml, its pattern, where
	// the artifact holds one.
	beside := func(member string) bool {
		if !archived[member] {
			return false
		}
		if !declared[member] {
			refuse(s.Key, "the artifact holds %s, which the reader reads and the manifest does not bind", member)
			return false
		}
		r.members = append(r.members, inputRef{s.Key, member})
		return true
	}
	checkRun := func(run string) error {
		events, targets := bunRunMembers(s.Artifact.Name, run)
		which := "the run at the artifact's root"
		if run != "" {
			which = "the run " + run + "/"
		}
		// The reader reads each run it finds, and without the run's build events it knows the
		// bun_test targets the run took from its targets file alone.
		if !archived[events] {
			refuse(s.Key, "the reader reads %s, and the artifact holds no %s, the run's build events", which, events)
			return nil
		}
		if !declared[events] {
			refuse(s.Key, "the reader reads %s, and the manifest does not bind %s, the run's build events", which, events)
			return nil
		}
		ref := inputRef{s.Key, events}
		r.members = append(r.members, ref)
		name, err := files.get(ref)
		if err != nil {
			return err
		}
		stream, err := bep.ReadFile(name)
		if err != nil {
			refuse(s.Key, "%s does not parse: %v", events, err)
			return nil
		}
		// The reader reads a bun_test target the run took whether or not a report binds it, so the
		// run itself, and not only each bound result, must be a complete invocation.
		if incompleteInvocation(stream) {
			refuse(s.Key, "BEP invocation is incomplete in %s", events)
			return nil
		}
		announced, err := bunAnnounced(name)
		if err != nil {
			refuse(s.Key, "%s %v", events, err)
			return nil
		}
		// A target configured with the tag bun-runner, or as the public test of a bun_test with
		// services, is a Bun test whatever any file declares.
		isHarness := func(label string) (bool, error) {
			if harness == nil || slices.ContainsFunc(stream.Configured, func(c bep.Configured) bool {
				return c.Label == label && (slices.Contains(c.Tags, bunRunnerTag) || c.TargetKind != wrapperKind && slices.Contains(bunKinds, c.TargetKind))
			}) {
				return false, nil
			}
			return harness(label)
		}
		var reports []reportInput
		bound := make(map[bep.ResultID]string)
		for _, report := range m.Reports {
			if report.BEP.Stream != ref {
				continue
			}
			if first, ok := bound[report.BEP.Result]; ok {
				refuse(report.Name, "it binds the result that report %s binds", first)
				continue
			}
			bound[report.BEP.Result] = report.Name
			reports = append(reports, report)
		}
		named := make(map[bep.ResultID]bep.ResultID)
		resulted := make(map[bep.TargetID]bool)
		for _, t := range stream.TestResults {
			if _, ok := bunTarget(t.ID.Label); !ok {
				continue
			}
			resulted[bep.TargetID{Label: t.ID.Label, Configuration: t.ID.Configuration}] = true
			_, reported := bound[t.ID]
			if !reported {
				other, err := isHarness(t.ID.Label)
				if err != nil {
					return err
				}
				if other {
					continue
				}
			}
			key := readerKey(t.ID)
			if other, ok := named[key]; ok {
				refuse(s.Key, "BEP results %+v and %+v of %s differ only in their configuration, which the reader's name of a result leaves out", other, t.ID, events)
			}
			named[key] = t.ID
			if !reported {
				refuse(s.Key, "the reader reads the BEP result %+v of %s, and no report binds it", t.ID, events)
			}
		}
		// A configuration the build events name a label in that holds no result of it is refused
		// here, since no report can bind one.
		for _, id := range announced {
			if _, ok := bunTarget(id.Label); !ok || resulted[id] {
				continue
			}
			other, err := isHarness(id.Label)
			if err != nil {
				return err
			}
			if !other {
				refuse(s.Key, "the build events of %s announce or complete %s in the configuration %q and hold no result of it there", events, id.Label, id.Configuration)
			}
		}
		if beside(targets) {
			content, err := files.get(inputRef{s.Key, targets})
			if err != nil {
				return err
			}
			listed, err := os.ReadFile(content)
			if err != nil {
				return err
			}
			r.labels = append(r.labels, strings.Fields(string(listed))...)
		}
		for _, report := range reports {
			result, err := bunResult(stream, report.BEP.Result)
			if _, ok := bunTarget(report.BEP.Result.Label); err == nil && !ok {
				err = fmt.Errorf("%s is no bun_test target: a target named bun_test or bun_test_<lane>", report.BEP.Result.Label)
			}
			if err == nil {
				other, herr := isHarness(report.BEP.Result.Label)
				if herr != nil {
					return herr
				}
				if other {
					err = fmt.Errorf("it binds the result of %s, a harness the reader leaves out and prints no line of", report.BEP.Result.Label)
				}
			}
			if err == nil {
				err = bunURIs(result)
			}
			if err == nil {
				err = verifyOutputBinding(files, ref, report.Data, result, "test.xml")
			}
			if err != nil {
				refuse(report.Name, "%v", err)
				continue
			}
			testXML, err := files.get(report.Data)
			if err != nil {
				return err
			}
			in := bunInputOf(s)
			if in.noTests, err = bunNoTests(testXML); err != nil {
				return err
			}
			r.members = append(r.members, report.Data)
			beside(report.Data.Member + bunPattern)
			in.Events, in.Report, in.Result = events, report.Name, &report.BEP.Result
			r.inputs = append(r.inputs, in)
		}
		for _, c := range stream.Configured {
			r.labels = append(r.labels, c.Label)
		}
		for _, id := range announced {
			r.labels = append(r.labels, id.Label)
		}
		return nil
	}
	var runs []string
	for _, run := range bunRuns {
		if slices.ContainsFunc(files.archived[s.Key], func(member string) bool { return strings.HasPrefix(member, run+"/") }) {
			runs = append(runs, run)
		}
	}
	if slices.Contains(runs, "fresh") && !slices.Contains(runs, "ordinary") {
		refuse(s.Key, "the artifact holds fresh/ and no ordinary/: a leg's ordinary run holds the tests the leg took, so its fresh run alone does not show them")
	}
	if archived[bunStream] || archived[bunTargets] || len(runs) == 0 {
		runs = slices.Insert(runs, 0, "")
	}
	for _, run := range runs {
		if err := checkRun(run); err != nil {
			return r, err
		}
	}
	return r, nil
}

// bunAnnounced reads the run's build events at name as the reader does, one event a line, each id
// by its own keys: the label and configuration of each targetCompleted, testSummary and testResult
// id, an event's or one an event announces, sorted. An id of other than one key is refused, as the
// reader refuses it.
func bunAnnounced(name string) ([]bep.TargetID, error) {
	content, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	found := make(map[bep.TargetID]bool)
	for i, line := range bytes.Split(content, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event map[string]json.RawMessage
		if err := json.Unmarshal(line, &event); err != nil {
			return nil, fmt.Errorf("does not parse at line %d: %w", i+1, err)
		}
		ids := []json.RawMessage{event["id"]}
		if children, ok := event["children"]; ok {
			var announced []json.RawMessage
			if err := json.Unmarshal(children, &announced); err != nil {
				return nil, fmt.Errorf("holds at line %d children that are no list of ids: %w", i+1, err)
			}
			ids = append(ids, announced...)
		}
		for _, raw := range ids {
			var id map[string]json.RawMessage
			if err := json.Unmarshal(raw, &id); err != nil {
				return nil, fmt.Errorf("holds at line %d an id that is no object: %w", i+1, err)
			}
			if len(id) != 1 {
				return nil, fmt.Errorf("holds at line %d an id of %d keys, where a build event's id has one, which the reader refuses", i+1, len(id))
			}
			for kind, value := range id {
				if kind != "targetCompleted" && kind != "testSummary" && kind != "testResult" {
					continue
				}
				var target struct {
					Label         string `json:"label"`
					Configuration struct {
						ID string `json:"id"`
					} `json:"configuration"`
				}
				if err := json.Unmarshal(value, &target); err != nil {
					return nil, fmt.Errorf("holds at line %d a %s id that does not parse: %w", i+1, kind, err)
				}
				found[bep.TargetID{Label: target.Label, Configuration: target.Configuration.ID}] = true
			}
		}
	}
	return slices.SortedFunc(maps.Keys(found), func(a, b bep.TargetID) int {
		return cmp.Or(strings.Compare(a.Label, b.Label), strings.Compare(a.Configuration, b.Configuration))
	}), nil
}

// bunURIs refuses a test.xml output whose URI is not a file:/// URI as written, or holds a percent
// escape, a .. segment, a ? or a #: url.Parse decodes the escape, takes the part after file:// as
// a host where no third slash follows, and cuts a query or fragment, and path.Join folds the
// segment, where the reader takes the URI as written, so the two would name different files.
func bunURIs(result *bep.TestResult) error {
	for _, o := range result.Outputs {
		if o.Name == "test.xml" && (!strings.HasPrefix(o.URI, "file:///") || strings.ContainsAny(o.URI, "%?#") || slices.Contains(strings.Split(o.URI, "/"), "..")) {
			return fmt.Errorf("test.xml URI %q is no file:/// URI without a percent escape, a .. segment, a ? or a #, which the reader reads as written", o.URI)
		}
	}
	return nil
}

// bunNoTests says the test.xml at name declares no test on its <testsuites> root, as the reader's
// read_report reads the count: a decimal of at most 64 digits, here all zeros (tests="0" or
// tests="00"), so the reader prints no line of it.
func bunNoTests(name string) (bool, error) {
	f, err := os.Open(name)
	if err != nil {
		return false, err
	}
	defer f.Close()
	d := xml.NewDecoder(f)
	for {
		token, err := d.Token()
		if err != nil {
			// A report that does not parse is the reader's unknown line of it.
			return false, nil
		}
		if root, ok := token.(xml.StartElement); ok {
			if root.Name != (xml.Name{Local: "testsuites"}) {
				return false, nil
			}
			for _, a := range root.Attr {
				if a.Name == (xml.Name{Local: "tests"}) {
					return a.Value != "" && len(a.Value) <= 64 && strings.Trim(a.Value, "0") == "", nil
				}
			}
			return false, nil
		}
	}
}

// bunStoreRead is a side's store: the inputs it holds, its refusals, and the packages whose BUILD
// files the reader reads.
type bunStoreRead struct {
	inputs   []bunInput
	refused  []bunRefusal
	packages []string
}

// bunStore writes the side's offline reader store: jobs.json with each of its sources' jobs,
// artifacts.json, and a directory for each accepted artifact that holds only the bound members the
// reader reads. A refused source or report is an UNSUPPORTED row and leaves its artifact out. A nil
// harness says no target is one another rule declares.
func bunStore(m *proofManifest, files *sourceFiles, side, store string, harness bunHarness) (bunStoreRead, error) {
	var p bunStoreRead
	if err := os.MkdirAll(store, 0o700); err != nil {
		return p, err
	}
	jobs := []bunJob{}
	listed := make(map[int64]bool)
	inventory := make(map[string]bunArtifact)
	packages := make(map[string]bool)
	for _, s := range m.Sources {
		if m.bunSide(s.HeadSHA) != side {
			continue
		}
		if !listed[s.JobID] {
			listed[s.JobID] = true
			jobs = append(jobs, bunJobOf(files, s))
		}
		var a bunArtifactRead
		switch {
		case bunWrapper(s):
			a = wrapperInput(files, s)
		case bunEmptyLeg(s):
			a = emptyLegInput(files, s)
		default:
			var err error
			if a, err = legInput(m, files, s, harness); err != nil {
				return p, err
			}
		}
		for _, u := range a.refused {
			u.Side = side
			p.refused = append(p.refused, u)
		}
		if len(a.refused) > 0 {
			continue
		}
		for _, ref := range a.members {
			from, err := files.get(ref)
			if err != nil {
				return p, err
			}
			to, err := bunPlace(store, s.Artifact.Name+"/"+ref.Member)
			if err != nil {
				return p, err
			}
			if err := copyPrivate(from, to); err != nil {
				return p, err
			}
		}
		inventory[s.Artifact.Name] = bunArtifact{ID: s.Artifact.ID}
		for _, in := range a.inputs {
			in.Side = side
			p.inputs = append(p.inputs, in)
		}
		for _, label := range a.labels {
			if pkg, ok := bunTarget(label); ok && validMember(pkg) {
				packages[pkg] = true
			}
		}
	}
	for name, v := range map[string]any{"jobs.json": jobs, "artifacts.json": inventory} {
		content, err := json.Marshal(v)
		if err != nil {
			return p, err
		}
		to, err := bunPlace(store, name)
		if err != nil {
			return p, err
		}
		if err := writePrivate(to, content); err != nil {
			return p, err
		}
	}
	p.packages = slices.Sorted(maps.Keys(packages))
	return p, nil
}

// bunPlace gives the path of rel, a slash-separated path, under root, with its directories made.
// Each file of a store or root is written at such a path, and a rel that is not local to root is
// refused, so no artifact name or member path a manifest supplies names a file outside it.
func bunPlace(root, rel string) (string, error) {
	local := filepath.FromSlash(rel)
	if !filepath.IsLocal(local) {
		return "", fmt.Errorf("%q names a path outside %s", rel, root)
	}
	name := filepath.Join(root, local)
	return name, os.MkdirAll(filepath.Dir(name), 0o700)
}

func copyPrivate(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	out, err := openPrivate(to)
	if err != nil {
		return errors.Join(err, in.Close())
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, in.Close(), out.Close())
}

// bunHarness says whether a label named as a bun_test target is names one its package declares
// with another rule (bunDeclarations.harness), whose result the reader leaves out.
type bunHarness func(label string) (bool, error)

// bunDeclared is what one package declares at a commit, as the pinned reader's bun_calls reads it:
// the literal names its BUILD file, and each .bzl file of the main repository that BUILD file
// loads, give to bun_test calls and to calls of other functions; whether any bun_test call of those
// files gives a name that is no literal (opaque); and the files themselves, each at its repository
// path, which the reader reads under its root.
type bunDeclared struct {
	bun, other map[string]bool
	opaque     bool
	files      []buildFile
}

// bunDeclarations reads the packages of one side at its commit, each once: the store asks which
// bun_test-named targets another rule declares, and the root holds the files the reader reads.
type bunDeclarations struct {
	ctx      context.Context
	src      *sourceRepo
	commit   string
	packages map[string]*bunDeclared
}

func newBunDeclarations(ctx context.Context, src *sourceRepo, commit string) *bunDeclarations {
	return &bunDeclarations{ctx: ctx, src: src, commit: commit, packages: make(map[string]*bunDeclared)}
}

// bunLoaded is the repository path of the .bzl file a BUILD file of pkg loads by label, as the
// reader resolves it: `:<file>` in the package, `//<package>:<file>` (also after `@` or `@@`)
// anywhere in the main repository; "" for a label of another repository or any other form.
func bunLoaded(pkg, label string) string {
	var file string
	switch {
	case strings.HasPrefix(label, ":"):
		file = path.Join(pkg, label[1:])
	case strings.HasPrefix(label, "//"), strings.HasPrefix(label, "@//"), strings.HasPrefix(label, "@@//"):
		dir, name, ok := strings.Cut(strings.TrimLeft(label, "@")[2:], ":")
		if !ok {
			return ""
		}
		file = path.Join(dir, name)
	}
	if !validMember(file) {
		return ""
	}
	return file
}

// names adds the literal names the file gives to bun_test calls and to calls of other functions,
// wherever the call is, as the reader's walk of a file's calls finds them, and marks the package
// opaque for a bun_test call with no name that is a literal string. A bun_test call is a call of
// bun_test, or of a name a load statement of the file binds to bun_test.
func (d *bunDeclared) names(f *build.File) {
	bunNames := map[string]bool{"bun_test": true}
	for _, stmt := range f.Stmt {
		if load, ok := stmt.(*build.LoadStmt); ok {
			// From holds each name as the loaded module defines it, To the name the load binds in
			// this file (load(m, alias = "bun_test") gives From bun_test, To alias), whatever the
			// field comments of build.LoadStmt say.
			for i, from := range load.From {
				if from.Name == "bun_test" {
					bunNames[load.To[i].Name] = true
				}
			}
		}
	}
	build.Walk(f, func(x build.Expr, _ []build.Expr) {
		call, ok := x.(*build.CallExpr)
		if !ok {
			return
		}
		fn, _ := call.X.(*build.Ident)
		bun, literal := fn != nil && bunNames[fn.Name], false
		for _, arg := range call.List {
			assign, ok := arg.(*build.AssignExpr)
			if !ok {
				continue
			}
			key, ok := assign.LHS.(*build.Ident)
			value, isString := assign.RHS.(*build.StringExpr)
			if !ok || key.Name != "name" || !isString {
				continue
			}
			literal = true
			if bun {
				d.bun[value.Value] = true
			} else {
				d.other[value.Value] = true
			}
		}
		if bun && !literal {
			d.opaque = true
		}
	})
}

// declared reads the package at the side's commit: its BUILD files, and the .bzl files of the main
// repository its BUILD.bazel, else its BUILD, loads directly. A loaded file the commit does not
// hold, or a file that does not parse, adds no name: the reader then names such a target unknown,
// and the store asks for its report.
func (d *bunDeclarations) declared(pkg string) (*bunDeclared, error) {
	if got, ok := d.packages[pkg]; ok {
		return got, nil
	}
	entries, err := d.src.entries(d.ctx, d.commit, pkg)
	if err != nil {
		return nil, err
	}
	var builds []treeEntry
	var oids []string
	for _, e := range entries {
		if name := path.Base(e.Path); e.Type == "blob" && (name == "BUILD.bazel" || name == "BUILD") {
			builds = append(builds, e)
			oids = append(oids, e.OID)
		}
	}
	if err := d.src.prefetch(d.ctx, oids); err != nil {
		return nil, err
	}
	files, err := d.src.buildFiles(d.ctx, builds)
	if err != nil {
		return nil, err
	}
	decl := &bunDeclared{bun: make(map[string]bool), other: make(map[string]bool), files: files}
	d.packages[pkg] = decl
	read := slices.IndexFunc(files, func(b buildFile) bool { return path.Base(b.path) == "BUILD.bazel" })
	if read < 0 {
		read = slices.IndexFunc(files, func(b buildFile) bool { return path.Base(b.path) == "BUILD" })
	}
	if read < 0 {
		return decl, nil
	}
	f, err := build.ParseBuild(files[read].path, files[read].content)
	if err != nil {
		return decl, nil
	}
	decl.names(f)
	for _, stmt := range f.Stmt {
		load, ok := stmt.(*build.LoadStmt)
		if !ok {
			continue
		}
		file := bunLoaded(pkg, load.Module.Value)
		if file == "" || slices.ContainsFunc(decl.files, func(b buildFile) bool { return b.path == file }) {
			continue
		}
		content, err := d.src.fileAt(d.ctx, d.commit, file)
		if err != nil {
			continue
		}
		decl.files = append(decl.files, buildFile{file, content})
		if loaded, err := build.ParseBzl(file, content); err == nil {
			decl.names(loaded)
		}
	}
	return decl, nil
}

// harness says whether the label's package gives its name to a call of another function and to no
// bun_test call, in its BUILD file or a .bzl file that file loads, where no bun_test call there
// gives a name that is no literal, as the reader's other_target does: such a target, such as
// //.github/scripts:bun_test_reports_test, is named as a bun_test's and is none. A bun_test call
// whose name is no literal, a list comprehension's or a macro's that passes its own name on, can
// name any target, so its package declares no harness.
func (d *bunDeclarations) harness(label string) (bool, error) {
	m := bunLabel.FindStringSubmatch(label)
	if m == nil || !validMember(m[1]) {
		return false, nil
	}
	decl, err := d.declared(m[1])
	if err != nil {
		return false, err
	}
	return !decl.opaque && decl.other[m[2]] && !decl.bun[m[2]], nil
}

// writeRoot writes under root each package's files the reader reads: its BUILD files, where it
// reads the directory each bun_test call gives bun to run in, and the .bzl files they load.
func (d *bunDeclarations) writeRoot(root string, packages []string) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	for _, pkg := range packages {
		decl, err := d.declared(pkg)
		if err != nil {
			return err
		}
		for _, b := range decl.files {
			name, err := bunPlace(root, b.path)
			if err != nil {
				return err
			}
			if err := writePrivate(name, b.content); err != nil {
				return err
			}
		}
	}
	return nil
}

// writeBunReader writes the pinned reader and the record module it imports from its own
// directory, side by side, and names the reader.
func writeBunReader(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	for i, source := range [][]byte{bunReports, bunRecord} {
		if err := validateReader(bunPins[i], source); err != nil {
			return "", err
		}
		if err := writePrivate(filepath.Join(dir, bunPins[i].Filename), source); err != nil {
			return "", err
		}
	}
	return filepath.Join(dir, bunPins[0].Filename), nil
}

func bunArguments(script, store, root string, require []string) []string {
	args := []string{"python3", "-I", script, "--store", store, "--offline", "--root", root}
	for _, f := range require {
		args = append(args, "--require-file", f)
	}
	return args
}

// runBunReader runs the pinned reader offline on the store and root under dir, writing its stdout
// and stderr to the named files. A normal exit is data, not a launch error.
func runBunReader(ctx context.Context, script, dir string, require []string, stdout, stderr string) (int, error) {
	for _, pin := range bunPins {
		content, err := os.ReadFile(filepath.Join(filepath.Dir(script), pin.Filename))
		if err == nil {
			err = validateReader(pin, content)
		}
		if err != nil {
			return -1, err
		}
	}
	out, err := openPrivate(stdout)
	if err != nil {
		return -1, err
	}
	diagnostics, err := openPrivate(stderr)
	if err != nil {
		return -1, errors.Join(err, out.Close())
	}
	args := bunArguments(script, filepath.Join(dir, "store"), filepath.Join(dir, "root"), require)
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, out, diagnostics
	cmd.Env = childEnv()
	status, err := readerExit(ctx, cmd.Run(), "the Bun reader")
	return status, errors.Join(err, out.Close(), diagnostics.Close())
}

// bunRow is a test's row as the reader prints it.
type bunRow struct {
	JobID     *int64 `json:"job_id"`
	Report    string `json:"report"`
	File      string `json:"file"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	Execution string `json:"execution"`
}

var bunStatuses = []string{"pass", "fail", "skip", "todo", "unselected"}

// bunPrinted is a report a line of the reader names, with the job the line names.
type bunPrinted struct {
	JobID  *int64
	Report string
}

// parseBunRead splits a read's output into its test rows, its UNSUPPORTED rows (each unknown line,
// and each row of a result Bazel reused) and the report each line names, a row's or an unknown
// line's, where it names one. The reader exits 1 exactly when it prints an unknown line; an exit 1
// with none, a traceback, another exit or a line that is neither leaves the read incomplete.
func parseBunRead(status int, stdout, stderr []byte) ([]bunRow, []bunRefusal, []bunPrinted, error) {
	if bytes.Contains(stderr, []byte("Traceback (most recent call last):")) {
		return nil, nil, nil, fmt.Errorf("the Bun reader raised an exception")
	}
	if status != 0 && status != 1 {
		return nil, nil, nil, fmt.Errorf("the Bun reader exited %d", status)
	}
	var rows []bunRow
	var unsupported []bunRefusal
	var printed []bunPrinted
	unknown := 0
	for i, line := range bytes.Split(stdout, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(line, &fields); err != nil {
			return nil, nil, nil, fmt.Errorf("the Bun reader's line %d is no JSON object: %w", i+1, err)
		}
		var named struct {
			JobID  *int64  `json:"job_id"`
			Report *string `json:"report"`
		}
		if err := json.Unmarshal(line, &named); err != nil {
			return nil, nil, nil, fmt.Errorf("the Bun reader's line %d names a job or a report that is neither a number, a string nor null: %w", i+1, err)
		}
		if named.Report != nil {
			printed = append(printed, bunPrinted{named.JobID, *named.Report})
		}
		if _, ok := fields["unknown"]; ok {
			unknown++
			unsupported = append(unsupported, bunRefusal{Subject: "reader", Reason: string(line)})
			continue
		}
		var row bunRow
		_, file := fields["file"]
		_, name := fields["name"]
		if err := json.Unmarshal(line, &row); err != nil || !file || !name || !slices.Contains(bunStatuses, row.Status) {
			return nil, nil, nil, fmt.Errorf("the Bun reader's line %d is neither a test's row nor an unknown line", i+1)
		}
		if row.Execution != "" {
			unsupported = append(unsupported, bunRefusal{Subject: "reused", Reason: string(line)})
			continue
		}
		rows = append(rows, row)
	}
	switch {
	case status == 1 && unknown == 0:
		return nil, nil, nil, fmt.Errorf("the Bun reader exited 1 and printed no unknown line")
	case status == 0 && unknown > 0:
		return nil, nil, nil, fmt.Errorf("the Bun reader exited 0 and printed %d unknown lines", unknown)
	}
	return rows, unsupported, printed, nil
}

// bunSeam compares the reports the reader printed on a side with the inputs the profile accepted
// there, so that a difference between the profile's checks and the reader's fails at one place. An
// accepted result is printed under its readerReport, and an accepted wrapper artifact, whose lines
// name the reports inside it, under its job; a report that begins as a Bazel leg's names one. Each
// printed report of no accepted input is refused, and so is each accepted input with no printed
// line, but a result whose test.xml declares tests="0", of which the reader prints nothing.
func bunSeam(inputs []bunInput, printed []bunPrinted) []bunRefusal {
	results := make(map[string]bunInput)
	wrappers := make(map[int64]bunInput)
	for _, in := range inputs {
		switch {
		case in.Result != nil:
			results[in.readerReport()] = in
		case !in.EmptyPart:
			wrappers[in.JobID] = in
		}
	}
	var refused []bunRefusal
	seen, seenJobs, unaccepted := make(map[string]bool), make(map[int64]bool), make(map[string]bool)
	for _, p := range printed {
		if _, ok := results[p.Report]; ok {
			seen[p.Report] = true
			continue
		}
		if p.JobID != nil && !strings.HasPrefix(p.Report, bunLegPrefix) {
			if _, ok := wrappers[*p.JobID]; ok {
				seenJobs[*p.JobID] = true
				continue
			}
		}
		if !unaccepted[p.Report] {
			unaccepted[p.Report] = true
			refused = append(refused, bunRefusal{Subject: fmt.Sprintf("reader report %q", p.Report), Reason: "the profile accepted no input of it"})
		}
	}
	for _, report := range slices.Sorted(maps.Keys(results)) {
		if in := results[report]; !seen[report] && !in.noTests {
			refused = append(refused, bunRefusal{Subject: in.Report, Reason: fmt.Sprintf("the profile accepted its result as the reader's report %q, and the reader printed no line of it, though its test.xml does not declare tests=\"0\"", report)})
		}
	}
	for _, job := range slices.Sorted(maps.Keys(wrappers)) {
		if in := wrappers[job]; !seenJobs[job] {
			refused = append(refused, bunRefusal{Subject: in.Source, Reason: fmt.Sprintf("the profile accepted the wrapper artifact %s whole, and the reader printed no line of its job %d", in.Artifact, job)})
		}
	}
	return refused
}

// bunTest is a test that passed at the base, with its result at the head: kept where a head row of
// it, under its own identity or the one its move names, passes and none fails, else lost.
type bunTest struct {
	Base     string   `json:"base"`
	Head     string   `json:"head"`
	Moved    bool     `json:"moved,omitempty"`
	Result   string   `json:"result"`
	Statuses []string `json:"head_statuses"`
	Reports  []string `json:"head_reports"`
}

// bunKey is a test by its file, from the repository's root, and its name.
type bunKey struct{ File, Name string }

func bunKeyOf(r bunRow) bunKey {
	return bunKey{path.Clean(r.File), r.Name}
}

// parseBunKey reads a test named `<file>: <name>`, as bunIdentity holds a move's from and to.
func parseBunKey(s string) bunKey {
	file, name, _ := strings.Cut(s, ": ")
	return bunKey{file, name}
}

func (k bunKey) String() string {
	return k.File + ": " + k.Name
}

func (t bunTest) line() string {
	name := strconv.Quote(t.Base)
	if t.Moved {
		name += " -> " + strconv.Quote(t.Head) + " moved"
	}
	if t.Result == "kept" {
		if t.Moved {
			return fmt.Sprintf("KEPT %s head_reports=%q", name, strings.Join(t.Reports, "|"))
		}
		return "KEPT " + name
	}
	head := "absent"
	if len(t.Statuses) > 0 {
		head = strings.Join(t.Statuses, ",")
	}
	return "LOST " + name + " head=" + head
}

// keptBun gives each test that passed at the base in a required file, a file of require_files or a
// move's from file, its result at the head, and the moves whose from passed at the base in no row.
func keptBun(m *proofManifest, base, head []bunRow) ([]bunTest, []moveInput) {
	required := make(map[string]bool, len(m.RequireFiles))
	for _, f := range m.RequireFiles {
		required[f] = true
	}
	for _, mv := range m.Moves {
		required[parseBunKey(mv.From).File] = true
	}
	moves := make(map[bunKey]bunKey, len(m.Moves))
	for _, mv := range m.Moves {
		moves[parseBunKey(mv.From)] = parseBunKey(mv.To)
	}
	passed := make(map[bunKey]bool)
	for _, r := range base {
		if r.Status == "pass" && required[path.Clean(r.File)] {
			passed[bunKeyOf(r)] = true
		}
	}
	statuses, reports := make(map[bunKey][]string), make(map[bunKey][]string)
	for _, r := range head {
		key := bunKeyOf(r)
		statuses[key] = append(statuses[key], r.Status)
		if r.Status == "pass" {
			reports[key] = append(reports[key], r.Report)
		}
	}
	var tests []bunTest
	for _, key := range slices.SortedFunc(maps.Keys(passed), func(a, b bunKey) int {
		return cmp.Or(strings.Compare(a.File, b.File), strings.Compare(a.Name, b.Name))
	}) {
		t := bunTest{Base: key.String(), Head: key.String(), Result: "lost"}
		at := key
		if to, ok := moves[key]; ok {
			at, t.Head, t.Moved = to, to.String(), true
		}
		t.Statuses = append([]string{}, slices.Compact(slices.Sorted(slices.Values(statuses[at])))...)
		t.Reports = append([]string{}, slices.Compact(slices.Sorted(slices.Values(reports[at])))...)
		if slices.Contains(t.Statuses, "pass") && !slices.Contains(t.Statuses, "fail") {
			t.Result = "kept"
		}
		tests = append(tests, t)
	}
	var unused []moveInput
	for _, mv := range m.Moves {
		if !passed[parseBunKey(mv.From)] {
			unused = append(unused, mv)
		}
	}
	return tests, unused
}

// bunSideRead is one side's read: the inputs its store held, the files its read required, its
// UNSUPPORTED rows, the reader's exit status and the rows of tests it printed.
type bunSideRead struct {
	Side         string       `json:"side"`
	Inputs       []bunInput   `json:"inputs"`
	RequireFiles []string     `json:"require_files"`
	Unsupported  []bunRefusal `json:"unsupported"`
	ReaderExit   int          `json:"reader_exit"`
	rows         []bunRow
}

// writeKeptBun writes report.txt and kept-bun.json: each side's inputs and UNSUPPORTED rows, a KEPT
// or LOST row for each test that passed at the base, each unused move, and the count line. It
// answers 0 only with no LOST and no UNSUPPORTED row.
func writeKeptBun(m *proofManifest, base, head bunSideRead, output string, record *invocation) (int, error) {
	tests, unused := keptBun(m, base.rows, head.rows)
	var lines []string
	unsupported, lost := 0, 0
	for _, side := range []bunSideRead{base, head} {
		for _, in := range side.Inputs {
			lines = append(lines, in.line())
		}
		for _, u := range side.Unsupported {
			lines = append(lines, u.line())
		}
		unsupported += len(side.Unsupported)
	}
	for _, t := range tests {
		lines = append(lines, t.line())
		if t.Result != "kept" {
			lost++
		}
	}
	for _, mv := range unused {
		lines = append(lines, fmt.Sprintf("MOVE-UNUSED %q -> %q: no base row of a required file passes as its from", mv.From, mv.To))
	}
	lines = append(lines, fmt.Sprintf("KEPT-BUN base_pass=%d kept=%d lost=%d unsupported=%d", len(tests), len(tests)-lost, lost, unsupported))
	model := struct {
		BaseSHA      string        `json:"base_sha"`
		HeadSHA      string        `json:"head_sha"`
		RequireFiles []string      `json:"require_files"`
		Moves        []moveInput   `json:"moves"`
		Sides        []bunSideRead `json:"sides"`
		Tests        []bunTest     `json:"tests"`
		UnusedMoves  []moveInput   `json:"unused_moves"`
	}{m.BaseSHA, m.HeadSHA, m.RequireFiles, m.Moves, []bunSideRead{base, head}, tests, unused}
	return writeModel(output, "kept-bun-model", "kept-bun.json", model, lines, lost+unsupported, record)
}

// bunRequired gives the files each side's read requires: at the base each file of require_files
// its commit holds and each move's from file, and at the head each file of require_files its
// commit holds and each move's to file. An entry of require_files that the base does not hold is
// refused unless it is a move's to file: a renamed file is listed by its base path or carried by
// its moves, and an added file holds no test that passed at the base.
func bunRequired(ctx context.Context, m *proofManifest, src *sourceRepo) (base, head []string, err error) {
	base, head = []string{}, []string{}
	targets := make(map[string]bool, len(m.Moves))
	for _, mv := range m.Moves {
		targets[parseBunKey(mv.To).File] = true
	}
	for _, f := range m.RequireFiles {
		atBase, err := bunHolds(ctx, src, m.BaseSHA, f)
		if err != nil {
			return nil, nil, err
		}
		atHead, err := bunHolds(ctx, src, m.HeadSHA, f)
		if err != nil {
			return nil, nil, err
		}
		if !atBase && !targets[f] {
			return nil, nil, fmt.Errorf("require_files entry %s is no file of base_sha and no move's to file: list a renamed file by its base path or carry it by its moves, and an added file not at all", f)
		}
		if atBase {
			base = append(base, f)
		}
		if atHead {
			head = append(head, f)
		}
	}
	for _, mv := range m.Moves {
		if from := parseBunKey(mv.From).File; !slices.Contains(base, from) {
			base = append(base, from)
		}
		if to := parseBunKey(mv.To).File; !slices.Contains(head, to) {
			head = append(head, to)
		}
	}
	return base, head, nil
}

// bunHolds says the commit's tree holds a file at the path.
func bunHolds(ctx context.Context, src *sourceRepo, commit, file string) (bool, error) {
	if err := src.have(ctx, commit); err != nil {
		return false, err
	}
	out, err := src.git(ctx, "--git-dir="+src.dir, "ls-tree", "-z", commit, "--", file)
	if err != nil {
		return false, err
	}
	meta, name, ok := strings.Cut(strings.TrimSuffix(string(out), "\x00"), "\t")
	fields := strings.Fields(meta)
	return ok && name == file && len(fields) == 3 && fields[1] == "blob", nil
}

// runKeptBun reads each side: it checks the side's sources and reports, writes its store and its
// root of BUILD files and the .bzl files they load at the side's commit, runs the pinned reader
// with --require-file for each file bunRequired gives the side, and compares the reports the
// reader printed with the inputs the side's store holds. Then it compares the two reads.
func runKeptBun(ctx context.Context, m *proofManifest, files *sourceFiles, src *sourceRepo, work, output string, record *invocation) (int, error) {
	if c := m.Binding.MeasurementCommit; c != "" && slices.ContainsFunc(m.Sources, func(s sourceInput) bool { return s.HeadSHA == c }) {
		if err := verifyMeasurement(ctx, m, src); err != nil {
			return -1, err
		}
	}
	baseRequired, headRequired, err := bunRequired(ctx, m, src)
	if err != nil {
		return -1, err
	}
	script, err := writeBunReader(filepath.Join(work, ".github", "scripts"))
	if err != nil {
		return -1, err
	}
	record.Readers = bunPins
	record.SideArguments = map[string][]string{
		"base": bunArguments(script, filepath.Join(work, "base", "store"), filepath.Join(work, "base", "root"), baseRequired),
		"head": bunArguments(script, filepath.Join(work, "head", "store"), filepath.Join(work, "head", "root"), headRequired),
	}
	if err := record.save(); err != nil {
		return -1, err
	}
	var reads []bunSideRead
	for _, side := range []string{"base", "head"} {
		dir := filepath.Join(work, side)
		commit, required := m.BaseSHA, baseRequired
		if side == "head" {
			commit, required = m.HeadSHA, headRequired
		}
		declared := newBunDeclarations(ctx, src, commit)
		store, err := bunStore(m, files, side, filepath.Join(dir, "store"), declared.harness)
		if err != nil {
			return -1, err
		}
		if err := declared.writeRoot(filepath.Join(dir, "root"), store.packages); err != nil {
			return -1, err
		}
		stdout, stderr := filepath.Join(output, "bun-"+side+".jsonl"), filepath.Join(output, "bun-"+side+".stderr")
		status, err := runBunReader(ctx, script, dir, required, stdout, stderr)
		if err != nil {
			return -1, err
		}
		if err := record.inventory("bun-reader-stdout", "", filepath.Base(stdout), stdout); err != nil {
			return -1, err
		}
		if err := record.inventory("bun-reader-stderr", "", filepath.Base(stderr), stderr); err != nil {
			return -1, err
		}
		out, err := os.ReadFile(stdout)
		if err != nil {
			return -1, err
		}
		diagnostics, err := os.ReadFile(stderr)
		if err != nil {
			return -1, err
		}
		rows, unknown, printed, err := parseBunRead(status, out, diagnostics)
		if err != nil {
			return -1, fmt.Errorf("%s read: %w; see %s", side, err, filepath.Base(stderr))
		}
		read := bunSideRead{Side: side, Inputs: store.inputs, RequireFiles: required, Unsupported: store.refused, ReaderExit: status, rows: rows}
		for _, u := range append(unknown, bunSeam(store.inputs, printed)...) {
			u.Side = side
			read.Unsupported = append(read.Unsupported, u)
		}
		reads = append(reads, read)
	}
	return writeKeptBun(m, reads[0], reads[1], output, record)
}
