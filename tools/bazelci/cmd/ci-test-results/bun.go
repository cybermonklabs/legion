package main

import (
	"bytes"
	"context"
	"encoding/json"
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
// since one leg's artifact can hold two runs.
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

// emptyLegInput takes a leg of a validated empty part as the reader reads one (leg_lines): its
// archive holds empty-part, and no bep.json or targets.txt at its root and no entry under a run
// directory, so the reader reads no run of it and prints nothing for it. The store holds its
// empty-part alone. An archive that holds a run beside it is refused, since the reader reads that run.
func emptyLegInput(files *sourceFiles, s sourceInput) bunArtifactRead {
	for _, name := range files.archived[s.Key] {
		if name == bunStream || name == bunTargets || slices.ContainsFunc(bunRuns, func(run string) bool { return strings.HasPrefix(name, run+"/") }) {
			return bunArtifactRead{refused: []bunRefusal{{Subject: s.Key, Reason: fmt.Sprintf("the manifest binds the artifact as the leg of an empty part, and it holds %s, so the reader reads a run of it", name)}}}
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
// the archive holds an entry in. Each such run's bep.json is bound and a complete invocation; each
// result the reader reads of the run, the result of each label named as a bun_test target's but
// one that harness says its package declares with another rule, has one report of its own and no
// other result of its name in that run; each report's result is an executed result of a target of
// bunKinds so named; and each report's test.xml is that result's own output under the run's
// directory. A refusal of one run refuses the whole artifact.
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
		for _, t := range stream.TestResults {
			if _, ok := bunTarget(t.ID.Label); !ok {
				continue
			}
			_, reported := bound[t.ID]
			if !reported && harness != nil {
				// The reader leaves out a target its package declares with another rule.
				other, err := harness(t.ID.Label)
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
				err = verifyOutputBinding(files, ref, report.Data, result, "test.xml")
			}
			if err != nil {
				refuse(report.Name, "%v", err)
				continue
			}
			r.members = append(r.members, report.Data)
			beside(report.Data.Member + bunPattern)
			in := bunInputOf(s)
			in.Events, in.Report, in.Result = events, report.Name, &report.BEP.Result
			r.inputs = append(r.inputs, in)
		}
		for _, c := range stream.Configured {
			r.labels = append(r.labels, c.Label)
		}
		for _, t := range stream.TestResults {
			r.labels = append(r.labels, t.ID.Label)
		}
		for _, t := range stream.AnnouncedTargets {
			r.labels = append(r.labels, t.Label)
		}
		for _, t := range stream.AnnouncedTests {
			r.labels = append(r.labels, t.Label)
		}
		return nil
	}
	var runs []string
	for _, run := range bunRuns {
		if slices.ContainsFunc(files.archived[s.Key], func(member string) bool { return strings.HasPrefix(member, run+"/") }) {
			runs = append(runs, run)
		}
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
			to := filepath.Join(store, s.Artifact.Name, filepath.FromSlash(ref.Member))
			if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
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
		if err := writePrivate(filepath.Join(store, name), content); err != nil {
			return p, err
		}
	}
	p.packages = slices.Sorted(maps.Keys(packages))
	return p, nil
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
// loads, give to bun_test calls and to calls of other functions; and the files themselves, each at
// its repository path, which the reader reads under its root.
type bunDeclared struct {
	bun, other map[string]bool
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
// wherever the call is, as the reader's walk of a file's calls finds them.
func (d *bunDeclared) names(f *build.File) {
	build.Walk(f, func(x build.Expr, _ []build.Expr) {
		call, ok := x.(*build.CallExpr)
		if !ok {
			return
		}
		for _, arg := range call.List {
			assign, ok := arg.(*build.AssignExpr)
			if !ok {
				continue
			}
			key, ok := assign.LHS.(*build.Ident)
			value, literal := assign.RHS.(*build.StringExpr)
			if !ok || key.Name != "name" || !literal {
				continue
			}
			if fn, ok := call.X.(*build.Ident); ok && fn.Name == "bun_test" {
				d.bun[value.Value] = true
			} else {
				d.other[value.Value] = true
			}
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
// bun_test call, in its BUILD file or a .bzl file that file loads, as the reader's other_target
// does: such a target, such as //.github/scripts:bun_test_reports_test, is named as a bun_test's and
// is none.
func (d *bunDeclarations) harness(label string) (bool, error) {
	m := bunLabel.FindStringSubmatch(label)
	if m == nil || !validMember(m[1]) {
		return false, nil
	}
	decl, err := d.declared(m[1])
	if err != nil {
		return false, err
	}
	return decl.other[m[2]] && !decl.bun[m[2]], nil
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
			name := filepath.Join(root, filepath.FromSlash(b.path))
			if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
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

// parseBunRead splits a read's output into its test rows and its UNSUPPORTED rows: each unknown
// line, and each row of a result Bazel reused. The reader exits 1 exactly when it prints an
// unknown line; an exit 1 with none, a traceback, another exit or a line that is neither leaves the
// read incomplete.
func parseBunRead(status int, stdout, stderr []byte) ([]bunRow, []bunRefusal, error) {
	if bytes.Contains(stderr, []byte("Traceback (most recent call last):")) {
		return nil, nil, fmt.Errorf("the Bun reader raised an exception")
	}
	if status != 0 && status != 1 {
		return nil, nil, fmt.Errorf("the Bun reader exited %d", status)
	}
	var rows []bunRow
	var unsupported []bunRefusal
	unknown := 0
	for i, line := range bytes.Split(stdout, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(line, &fields); err != nil {
			return nil, nil, fmt.Errorf("the Bun reader's line %d is no JSON object: %w", i+1, err)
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
			return nil, nil, fmt.Errorf("the Bun reader's line %d is neither a test's row nor an unknown line", i+1)
		}
		if row.Execution != "" {
			unsupported = append(unsupported, bunRefusal{Subject: "reused", Reason: string(line)})
			continue
		}
		rows = append(rows, row)
	}
	switch {
	case status == 1 && unknown == 0:
		return nil, nil, fmt.Errorf("the Bun reader exited 1 and printed no unknown line")
	case status == 0 && unknown > 0:
		return nil, nil, fmt.Errorf("the Bun reader exited 0 and printed %d unknown lines", unknown)
	}
	return rows, unsupported, nil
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

func bunKey(r bunRow) string {
	return path.Clean(r.File) + ": " + r.Name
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

// keptBun gives each test that passed at the base in a required file its result at the head, and
// the moves whose from passed at the base in no row.
func keptBun(m *proofManifest, base, head []bunRow) ([]bunTest, []moveInput) {
	required := make(map[string]bool, len(m.RequireFiles))
	for _, f := range m.RequireFiles {
		required[f] = true
	}
	moves := make(map[string]string, len(m.Moves))
	for _, mv := range m.Moves {
		moves[mv.From] = mv.To
	}
	passed := make(map[string]bool)
	for _, r := range base {
		if r.Status == "pass" && required[path.Clean(r.File)] {
			passed[bunKey(r)] = true
		}
	}
	statuses, reports := make(map[string][]string), make(map[string][]string)
	for _, r := range head {
		key := bunKey(r)
		statuses[key] = append(statuses[key], r.Status)
		if r.Status == "pass" {
			reports[key] = append(reports[key], r.Report)
		}
	}
	var tests []bunTest
	for _, key := range slices.Sorted(maps.Keys(passed)) {
		t := bunTest{Base: key, Head: key, Result: "lost"}
		if to, ok := moves[key]; ok {
			t.Head, t.Moved = to, true
		}
		t.Statuses = append([]string{}, slices.Compact(slices.Sorted(slices.Values(statuses[t.Head])))...)
		t.Reports = append([]string{}, slices.Compact(slices.Sorted(slices.Values(reports[t.Head])))...)
		if slices.Contains(t.Statuses, "pass") && !slices.Contains(t.Statuses, "fail") {
			t.Result = "kept"
		}
		tests = append(tests, t)
	}
	var unused []moveInput
	for _, mv := range m.Moves {
		if !passed[mv.From] {
			unused = append(unused, mv)
		}
	}
	return tests, unused
}

// bunSideRead is one side's read: the inputs its store held, its UNSUPPORTED rows, the reader's
// exit status and the rows of tests it printed.
type bunSideRead struct {
	Side        string       `json:"side"`
	Inputs      []bunInput   `json:"inputs"`
	Unsupported []bunRefusal `json:"unsupported"`
	ReaderExit  int          `json:"reader_exit"`
	rows        []bunRow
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

// runKeptBun reads each side: it checks the side's sources and reports, writes its store and its
// root of BUILD files and the .bzl files they load at the side's commit, and runs the pinned reader
// with --require-file for each required file. Then it compares the two reads.
func runKeptBun(ctx context.Context, m *proofManifest, files *sourceFiles, src *sourceRepo, work, output string, record *invocation) (int, error) {
	if c := m.Binding.MeasurementCommit; c != "" && slices.ContainsFunc(m.Sources, func(s sourceInput) bool { return s.HeadSHA == c }) {
		if err := verifyMeasurement(ctx, m, src); err != nil {
			return -1, err
		}
	}
	script, err := writeBunReader(filepath.Join(work, ".github", "scripts"))
	if err != nil {
		return -1, err
	}
	record.Readers = bunPins
	record.Arguments = bunArguments(script, filepath.Join(work, "<side>", "store"), filepath.Join(work, "<side>", "root"), m.RequireFiles)
	if err := record.save(); err != nil {
		return -1, err
	}
	var reads []bunSideRead
	for _, side := range []string{"base", "head"} {
		dir := filepath.Join(work, side)
		commit := m.BaseSHA
		if side == "head" {
			commit = m.HeadSHA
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
		status, err := runBunReader(ctx, script, dir, m.RequireFiles, stdout, stderr)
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
		rows, unknown, err := parseBunRead(status, out, diagnostics)
		if err != nil {
			return -1, fmt.Errorf("%s read: %w; see %s", side, err, filepath.Base(stderr))
		}
		read := bunSideRead{Side: side, Inputs: store.inputs, Unsupported: store.refused, ReaderExit: status, rows: rows}
		for _, u := range unknown {
			u.Side = side
			read.Unsupported = append(read.Unsupported, u)
		}
		reads = append(reads, read)
	}
	return writeKeptBun(m, reads[0], reads[1], output, record)
}
