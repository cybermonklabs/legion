package mergebotgithub

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/runner"
)

const bepZipLimit = 128 << 20

const bazelGuardBEP = "go-work-sum-bep.json"

type bazelPhase struct {
	Phase         string
	Text          string
	Label         string
	Configuration string
	Kind          string
	Status        string
}

type bazelOutcomeList []bazelPhase

func (list *bazelOutcomeList) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errors.New("null Bazel outcome list")
	}
	return json.Unmarshal(data, (*[]bazelPhase)(list))
}

func (p bazelPhase) outcome() mergebot.BazelFailureOutcome {
	label := p.Label
	if strings.HasPrefix(label, "@@//") {
		label = label[2:]
	}
	return mergebot.BazelFailureOutcome{Label: label, Configuration: p.Configuration, Status: p.Status}
}

type bazelSummary struct {
	Version      int
	Producer     string
	RunID        string `json:"run_id"`
	InvocationID string `json:"invocation_id"`
	HeadSHA      string `json:"head_sha"`
	BaseSHA      string `json:"base_sha"`
	Command      string
	Termination  string
	ExitCode     *int   `json:"exit_code"`
	EventFile    string `json:"event_file"`

	EventsRead    *bool            `json:"events_read"`
	FirstError    *bazelPhase      `json:"first_error"`
	OwnFirstError *bazelPhase      `json:"own_first_error"`
	FailedTargets bazelOutcomeList `json:"failed_targets"`
	TestSummaries bazelOutcomeList `json:"test_summaries"`

	present bool
	valid   bool
	bound   bool
}

// A test record can cite an earlier preparation failure, even when the test itself passed.
func (s bazelSummary) phasesMatch(phase string, prepared bool) bool {
	matches := func(p bazelPhase) bool {
		if phase == "guard" {
			return p.Phase == phase
		}
		return p.Phase == "" || p.Phase == phase || phase == "test" && p.Phase == "test-build" && prepared
	}
	if s.FirstError != nil && !matches(*s.FirstError) {
		return false
	}
	if s.OwnFirstError != nil && s.OwnFirstError.Phase != phase {
		return false
	}
	for _, target := range s.FailedTargets {
		if !matches(target) || target.Kind == "test_failure" &&
			(phase != "test" && phase != "guard" || target.Phase == "test-build") {
			return false
		}
	}
	return true
}

func (s bazelSummary) firstErrorFor(phase string) *bazelPhase {
	if s.OwnFirstError != nil && s.OwnFirstError.Phase == phase {
		return s.OwnFirstError
	}
	if s.FirstError != nil && s.FirstError.Phase == phase {
		return s.FirstError
	}
	return nil
}

func (s bazelSummary) matchesInvocation(stream *mergebot.BazelFailureStream) bool {
	return s.InvocationID == "" || s.InvocationID == stream.InvocationID
}

func (s bazelSummary) ownTestReport() bazelSummary {
	if s.FirstError != nil && s.FirstError.Phase == "test-build" {
		s.FirstError = nil
	}
	isPreparation := func(row bazelPhase) bool { return row.Phase == "test-build" }
	if slices.ContainsFunc(s.FailedTargets, isPreparation) {
		s.FailedTargets = slices.DeleteFunc(slices.Clone(s.FailedTargets), isPreparation)
	}
	return s
}

func (s bazelSummary) completed() bool {
	return s.valid && s.Termination == "exited" && s.EventFile == "complete" && s.ExitCode != nil &&
		(s.EventsRead == nil || *s.EventsRead)
}

// An observed exit can bind a saved diagnostic from an incomplete event stream.
func (s bazelSummary) matchesDiagnosticExit(stream *mergebot.BazelFailureStream) bool {
	if s.ExitCode == nil || *s.ExitCode != stream.ExitCode {
		return false
	}
	if stream.Complete {
		return s.completed()
	}
	return s.EventFile == "incomplete" && s.EventsRead != nil && *s.EventsRead
}

func (s bazelSummary) matchesOutcomes(stream, preparation *mergebot.BazelFailureStream) bool {
	if s.TestSummaries == nil && s.FailedTargets == nil {
		return true
	}
	testSummaries := make(map[mergebot.BazelFailureOutcome]bool)
	for _, test := range s.TestSummaries {
		if !stream.MatchesTestSummary(test.Label, test.Configuration, test.Status) {
			return false
		}
		if test.Status != "PASSED" {
			testSummaries[test.outcome()] = true
		}
	}
	failedTargets := make(map[mergebot.BazelFailureOutcome]bool)
	for _, target := range s.FailedTargets {
		switch target.Kind {
		case "test_failure":
			if (target.Status != "FAILED" && target.Status != "TIMEOUT") ||
				!stream.MatchesTestSummary(target.Label, target.Configuration, target.Status) {
				return false
			}
			failedTargets[target.outcome()] = true
		case "build_failure":
			build := stream
			if target.Phase == "test-build" {
				build = preparation
			}
			if target.Status != "FAILED_TO_BUILD" || !build.MatchesBuildFailure(target.Label, target.Configuration) {
				return false
			}
			if build == stream {
				failedTargets[target.outcome()] = true
			}
		default:
			return false
		}
	}
	for outcome := range stream.FailureOutcomes {
		if outcome.Status != "FAILED_TO_BUILD" && s.TestSummaries != nil && !testSummaries[outcome] {
			return false
		}
		// The recorder lists flaky tests in test_summaries only.
		if outcome.Status != "FLAKY" && s.FailedTargets != nil && !failedTargets[outcome] {
			return false
		}
	}
	return true
}

// For stopped commands the recorder read only the bytes present at shutdown.
// Later events in the same ZIP can describe teardown, even a closed failure.
func (s bazelSummary) stoppedFile(phase string) *mergebot.FailedTargetsFile {
	if s.EventsRead == nil || !*s.EventsRead || s.EventFile != "incomplete" {
		return nil
	}
	file := &mergebot.FailedTargetsFile{Version: mergebot.FailedTargetsVersion, TargetsOnly: true}
	if first := s.firstErrorFor(phase); first != nil {
		file.Infrastructure = first.Text
	}
	for _, target := range s.FailedTargets {
		if target.Phase != phase || !runner.ValidBazelLabel(target.Label) {
			continue
		}
		build := target.Kind == "build_failure" && target.Status == "FAILED_TO_BUILD"
		test := phase == "test" && target.Kind == "test_failure" && (target.Status == "FAILED" || target.Status == "TIMEOUT")
		if build || test {
			file.Targets = append(file.Targets, mergebot.FailedTarget{Label: target.Label, Status: target.Status, Infrastructure: true})
		}
	}
	if len(file.Targets) == 0 && file.Infrastructure == "" {
		return nil
	}
	return file
}

type bazelArchive struct {
	zip               *zip.Reader
	canonical         bazelSummary
	buildSummary      bazelSummary
	prepSummary       bazelSummary
	guardSummary      bazelSummary
	preparation       mergebot.BazelFailureStream
	build             mergebot.BazelFailureStream
	tests             mergebot.BazelFailureStream
	guard             mergebot.BazelFailureStream
	streamErr         error
	verifiedBase      string
	checkoutUnbound   bool
	baseUnbound       bool
	guardStageUnbound bool
}

func (a bazelArchive) has(name string) bool {
	return slices.ContainsFunc(a.zip.File, func(f *zip.File) bool { return f.Name == name })
}

// The original recorder wrote a single summary for the last command.
// Newer recorders separate the build and retain a failed PR preparation.
func readBazelArchive(archive *zip.Reader, runID string) bazelArchive {
	a := bazelArchive{zip: archive}
	read := func(name string) bazelSummary {
		if !a.has(name) {
			return bazelSummary{}
		}
		s := bazelSummary{present: true}
		err := delivery.VisitArtifactEntry(archive, name, FailedTargetsLimit, func(input io.Reader) error {
			data, err := io.ReadAll(input)
			if err != nil {
				return err
			}
			return json.Unmarshal(data, &s)
		})
		s.valid = err == nil && s.Version == 1 && s.Producer == "github-actions" &&
			commitid.Valid(s.HeadSHA) && (s.BaseSHA == "" || commitid.Valid(s.BaseSHA)) &&
			(s.Command == "test" || s.Command == "build")
		s.bound = s.valid && s.RunID == runID
		return s
	}
	a.canonical = read("ci-failed-targets.json")
	a.buildSummary = read("ci-failed-targets-build.json")
	a.prepSummary = read("ci-failed-targets-test-build.json")
	a.guardSummary = read("ci-failed-targets-guard.json")
	if a.has(bazelGuardBEP) {
		a.guard = a.readStream(bazelGuardBEP, "test")
	}
	if a.has("test-build.json") {
		a.preparation = a.readStream("test-build.json", "build")
	}
	if a.has(ownCIBuildFile) {
		a.build = a.readStream(ownCIBuildFile, "build")
		a.tests = a.readStream(runner.BazelBEPFile, "test")
	} else {
		// The recorder can promote the only build stream to bep.json.
		stream := a.readStream(runner.BazelBEPFile, "")
		if stream.Command == "build" {
			a.build = stream
		} else {
			a.tests = stream
		}
	}
	return a
}

func (a *bazelArchive) readStream(name, command string) mergebot.BazelFailureStream {
	var stream mergebot.BazelFailureStream
	var scanErr error
	err := delivery.VisitArtifactEntry(a.zip, name, runner.BazelBEPMaxBytes, func(input io.Reader) error {
		stream, scanErr = mergebot.ReadBazelFailureStream(input)
		if scanErr != nil {
			// A stopped command can leave a partial JSON line. Check the
			// ZIP checksum before keeping its identity for the recorder.
			_, err := io.Copy(io.Discard, input)
			return err
		}
		return nil
	})
	if err == nil && command != "" && stream.Command != command {
		err = runner.ErrIncompleteBazelBEP
	}
	if err != nil {
		a.streamErr = errors.Join(a.streamErr, fmt.Errorf("%s: %w", name, err))
		return mergebot.BazelFailureStream{}
	}
	if scanErr != nil {
		a.streamErr = errors.Join(a.streamErr, fmt.Errorf("%s: %w", name, scanErr))
	}
	return stream
}

func (a *bazelArchive) phase(s *bazelSummary) (*mergebot.BazelFailureStream, string) {
	switch {
	case s == &a.prepSummary:
		return &a.preparation, "test-build"
	case s == &a.buildSummary || s.Command == "build":
		return &a.build, "build"
	default:
		return &a.tests, "test"
	}
}

// Only complete and consistent commands can explain a staging failure.
func (a bazelArchive) uncertainty(head string, staging bool) string {
	build, tests := a.build, a.tests
	if a.streamErr != nil {
		return "a Bazel event stream is missing or unusable"
	}
	if a.has("ci-failed-targets.part") || a.has("ci-failed-targets-build.part") ||
		a.has("ci-failed-targets-test-build.part") || a.has("ci-failed-targets-guard.part") {
		return "the Bazel recorder left an unfinished summary"
	}
	// A successful preparation deletes its event file. An older trusted
	// helper can leave the failed stream without a separate summary.
	if a.preparation.Command != "" || a.prepSummary.present {
		if staging || a.preparation.File == nil || tests.Command == "" || build.Command == "" {
			return "the pull request preparation does not match the recorded commands"
		}
	}
	if staging && a.has(ownCIEventFile) {
		return "a push contains a pull request event"
	}
	base := a.verifiedBase
	for _, stream := range []mergebot.BazelFailureStream{a.preparation, tests, build} {
		if !bazelCommandMatchesRoute(&stream, staging) {
			return "the Bazel command does not match the workflow trigger"
		}
		if staging && a.verifiedBase != "" && stream.Command != "" && (stream.HeadSHA == "" || stream.BaseSHA == "") {
			return "a Bazel command does not identify its tested commit and staging base"
		}
		sha := stream.BaseSHA
		if base == "" {
			base = sha
		} else if sha != "" && sha != base {
			return "the Bazel commands name different comparison bases"
		}
	}
	for _, s := range []*bazelSummary{&a.canonical, &a.buildSummary, &a.prepSummary} {
		if !s.present {
			continue
		}
		stream, phase := a.phase(s)
		if !s.matchesInvocation(stream) {
			return "the Bazel summary names a different invocation"
		}
		if !s.completed() {
			return "the Bazel summary is incomplete or invalid"
		}
		if !s.bound {
			return "the Bazel summary does not belong to this job and attempt"
		}
		if s.HeadSHA != head {
			return "the Bazel summary names a different tested commit"
		}
		if base == "" {
			base = s.BaseSHA
		} else if s.BaseSHA != "" && s.BaseSHA != base {
			return "the Bazel summary names a different comparison base"
		}
		if !s.phasesMatch(phase, a.prepSummary.present) {
			return "the Bazel summary names an unverified command phase"
		}
		if s.Command != stream.Command {
			return "the recorded Bazel command has no matching event stream"
		}
		if *s.ExitCode != stream.ExitCode {
			return "the Bazel summary does not confirm the command result"
		}
		if !s.matchesOutcomes(stream, &a.preparation) {
			return "the Bazel summary contradicts the target outcomes in its event stream"
		}
	}
	if staging && build.Command != "" && tests.Command != "" && (!a.canonical.present || !a.buildSummary.present) {
		return "the split Bazel archive is missing a command summary"
	}
	if a.buildSummary.present && (a.buildSummary.Command != "build" || a.canonical.present && a.canonical.Command != "test") {
		return "the split Bazel summaries name the wrong commands"
	}
	// Staging builds first and stops on failure. Pull requests can run
	// tests first, then report a second failure from the final build.
	if build.Command == "" && tests.BuildTestsOnly {
		return "the split Bazel test has no build result"
	}
	if staging && build.Command != "" && tests.Command != "" {
		if build.Started.IsZero() || tests.Started.IsZero() {
			return "a Bazel command is missing its start time"
		}
		if build.ExitCode != 0 || !build.Started.Before(tests.Started) {
			return "the staging test did not follow a successful build"
		}
	}
	if build.Command == "" || tests.Command == "" {
		if a.buildSummary.present ||
			build.Command == "" && a.has("build-exec.binpb.zst") ||
			tests.Command == "" && a.has("test-exec.binpb.zst") {
			return "the other Bazel event stream is missing"
		}
	}
	// A closed stream can report interruption without any target labels.
	// Exit 4 on a test means no eligible targets.
	if build.File == nil && build.ExitCode != 0 {
		return "the build has no usable result"
	}
	if tests.File == nil && tests.ExitCode != 0 && tests.ExitCode != 4 {
		return "the test command has no usable result"
	}
	if a.baseUnbound {
		return "the run has no independently recorded staging base"
	}
	if a.checkoutUnbound {
		return "GitHub does not identify the tested merge for this pull request attempt"
	}
	return ""
}

// BazelArchiveRun identifies a workflow run independently of its downloaded archive.
// A staging push supplies StagingHeadSHA and BaseSHA from the saved stage.
type BazelArchiveRun struct {
	ID, Event      string
	HeadSHA        string
	BaseSHA        string
	StagingHeadSHA string
	PullRequest    int
	// MainCache marks a main-cache push whose diagnostics provide context.
	MainCache bool
}

// FailedTargets reads diagnostics against GitHub's run and checkout identity.
// For a staging push, BaseSHA is the staging record's comparison base.
func (run BazelArchiveRun) FailedTargets(archive *zip.Reader, pullBase func(int) (string, error), parents func(string) ([]string, error)) (*mergebot.FailedTargetsFile, error) {
	if !commitid.Valid(run.HeadSHA) {
		return nil, fmt.Errorf("%w: no workflow run head", delivery.ErrArtifactShape)
	}
	a := readBazelArchive(archive, run.ID)
	switch run.Event {
	case ownCIEvent:
		head, err := run.pullRequestTestedSHA(&a, pullBase, parents)
		if err != nil {
			return nil, err
		}
		return a.failedTargets(head, false)
	case mergebot.StagingRunEvent:
		a.verifiedBase = run.BaseSHA
		a.baseUnbound = !run.MainCache && !commitid.Valid(run.BaseSHA)
		a.guardStageUnbound = run.StagingHeadSHA != run.HeadSHA
		return a.failedTargets(run.HeadSHA, true)
	default:
		return nil, fmt.Errorf("%w: unrecognized workflow event %q", delivery.ErrArtifactShape, run.Event)
	}
}

func (a *bazelArchive) removeGuardCopies(bound bool) bool {
	valid := true
	if first := a.canonical.FirstError; first != nil && first.Phase == "guard" {
		valid = bound && a.guardSummary.FirstError != nil && *first == *a.guardSummary.FirstError
		a.canonical.FirstError = nil
	}
	isGuard := func(row bazelPhase) bool { return row.Phase == "guard" }
	if slices.ContainsFunc(a.canonical.FailedTargets, isGuard) {
		a.canonical.FailedTargets = slices.DeleteFunc(slices.Clone(a.canonical.FailedTargets), func(row bazelPhase) bool {
			if !isGuard(row) {
				return false
			}
			valid = valid && bound && slices.Contains(a.guardSummary.FailedTargets, row)
			return true
		})
	}
	return valid
}

func bazelCommandMatchesRoute(stream *mergebot.BazelFailureStream, staging bool) bool {
	kind, mode := "pull-request", "head"
	if staging {
		kind, mode = "merged-range", "merged-range"
	}
	return (stream.BaseKind == "" || stream.BaseKind == kind) && (stream.RegistryMode == "" || stream.RegistryMode == mode)
}

func (a *bazelArchive) commandMatchesCheckout(stream *mergebot.BazelFailureStream, head string, staging bool) bool {
	return stream.Command != "" && stream.HeadSHA == head && commitid.Valid(a.verifiedBase) && stream.BaseSHA == a.verifiedBase &&
		bazelCommandMatchesRoute(stream, staging)
}

func (a *bazelArchive) guardEvidence(head string, staging bool) (bool, string) {
	if a.has("ci-failed-targets-guard.part") {
		return false, "the Bazel recorder left an unfinished workspace guard summary"
	}
	if !a.guardSummary.present && !a.has(bazelGuardBEP) {
		return false, ""
	}
	s, stream := a.guardSummary, &a.guard
	if stream.ConflictingTestSummaries {
		return false, "the workspace guard has conflicting configured test summaries"
	}
	if a.guardStageUnbound || !s.bound || s.Command != "test" || stream.Command != "test" ||
		!a.commandMatchesCheckout(stream, head, staging) || s.HeadSHA != head || s.BaseSHA != a.verifiedBase ||
		s.InvocationID == "" || !s.matchesInvocation(stream) || !s.phasesMatch("guard", false) {
		return false, "the workspace guard does not match the verified checkout, base, attempt and invocation"
	}
	if !stream.Complete || !s.completed() || s.EventsRead == nil ||
		s.TestSummaries == nil || s.FailedTargets == nil || *s.ExitCode != stream.ExitCode ||
		!s.matchesOutcomes(stream, &a.preparation) {
		return false, "the workspace guard result is incomplete or disagrees with its event stream"
	}
	if stream.File == nil && stream.ExitCode != 0 && (s.FirstError == nil || s.FirstError.Text == "") {
		return true, "the workspace guard has no usable failure"
	}
	if staging {
		return true, "the workspace guard does not run on the staging workflow"
	}
	return true, ""
}

type bazelCommandOrder int

const (
	bazelOrderUnknown bazelCommandOrder = iota
	bazelBuildFirst
	bazelTestFirst
)

type bazelArchiveDecision struct {
	rejected        map[*mergebot.BazelFailureStream]bool
	order           bazelCommandOrder
	guardBound      bool
	contextBase     string
	contextEligible bool
	reasons         []string
}

func (a *bazelArchive) decideCommands(head string, staging bool) bazelArchiveDecision {
	decision := bazelArchiveDecision{rejected: make(map[*mergebot.BazelFailureStream]bool)}
	phases := []*mergebot.BazelFailureStream{&a.preparation, &a.tests, &a.guard, &a.build}
	for _, phase := range phases {
		if phase.ConflictingBuildCompletions {
			decision.rejected[phase] = true
			decision.reasons = append(decision.reasons, "a Bazel command has conflicting completions for a configured target")
		}
		if phase == &a.guard {
			continue
		}
		if phase.HeadSHA != "" && phase.HeadSHA != head || phase == &a.preparation && phase.Command != "" && phase.HeadSHA == "" {
			a.streamErr = errors.Join(a.streamErr, fmt.Errorf("%s: %w: different tested commit", phase.Command, runner.ErrIncompleteBazelBEP))
			decision.rejected[phase] = true
		}
		if !phase.Complete && phase.File != nil &&
			(phase.HeadSHA != head || !commitid.Valid(a.verifiedBase) || phase.BaseSHA != a.verifiedBase) {
			decision.rejected[phase] = true
		}
	}
	var guardWhy string
	if !decision.rejected[&a.guard] {
		decision.guardBound, guardWhy = a.guardEvidence(head, staging)
	}
	bound := func(phase *mergebot.BazelFailureStream) bool {
		return !decision.rejected[phase] && (phase != &a.guard || decision.guardBound) &&
			a.commandMatchesCheckout(phase, head, staging)
	}
	invocations := make(map[string]*mergebot.BazelFailureStream)
	var repeated bool
	for _, phase := range phases {
		if phase.InvocationID == "" || !bound(phase) {
			continue
		}
		if prior := invocations[phase.InvocationID]; prior != nil {
			decision.rejected[prior], decision.rejected[phase] = true, true
			repeated = true
		}
		invocations[phase.InvocationID] = phase
	}
	if repeated {
		decision.reasons = append(decision.reasons, "more than one Bazel command claims the same invocation")
	}
	decision.guardBound = decision.guardBound && !decision.rejected[&a.guard]
	if !staging && decision.guardBound {
		var previous *mergebot.BazelFailureStream
		for _, phase := range phases {
			if !bound(phase) || phase.Started.IsZero() {
				continue
			}
			if previous != nil && !previous.Started.Before(phase.Started) {
				decision.guardBound, guardWhy = false, "the workspace guard is out of command order"
				break
			}
			previous = phase
		}
	}
	if guardWhy != "" {
		decision.reasons = append(decision.reasons, guardWhy)
	}
	decision.rejected[&a.guard] = !decision.guardBound
	if a.verifiedBase == "" && !a.baseUnbound {
		decision.contextEligible = true
		for _, phase := range phases {
			if decision.rejected[phase] || phase.HeadSHA != head || phase.BaseSHA == "" ||
				!bazelCommandMatchesRoute(phase, staging) {
				continue
			}
			if !commitid.Valid(phase.BaseSHA) || decision.contextBase != "" && decision.contextBase != phase.BaseSHA {
				decision.contextEligible = false
				break
			}
			decision.contextBase = phase.BaseSHA
		}
	}
	canOrder := func(phase *mergebot.BazelFailureStream) bool {
		return !decision.rejected[phase] && !phase.Started.IsZero() &&
			(a.verifiedBase == "" || phase.BaseSHA == "" || phase.BaseSHA == a.verifiedBase) &&
			bazelCommandMatchesRoute(phase, staging)
	}
	switch {
	case !staging && decision.guardBound:
		decision.order = bazelTestFirst
	case canOrder(&a.tests) && canOrder(&a.build) &&
		(a.tests.BaseSHA == "" || a.build.BaseSHA == "" || a.tests.BaseSHA == a.build.BaseSHA):
		if a.tests.Started.Before(a.build.Started) {
			decision.order = bazelTestFirst
		} else if a.build.Started.Before(a.tests.Started) {
			decision.order = bazelBuildFirst
		}
	}
	if decision.order == bazelOrderUnknown && a.tests.Command != "" && a.build.Command != "" {
		decision.reasons = append(decision.reasons, "the Bazel command order is unknown")
	}
	return decision
}

func appendBazelFirstError(stream *mergebot.BazelFailureStream, first *bazelPhase) {
	if first == nil || first.Text == "" {
		return
	}
	if stream.File == nil {
		stream.File = &mergebot.FailedTargetsFile{Version: mergebot.FailedTargetsVersion, TargetsOnly: true}
	}
	if stream.File.Infrastructure != "" {
		stream.File.Infrastructure += ": "
	}
	stream.File.Infrastructure += first.Text
}

func (a bazelArchive) failedTargets(testedSHA string, staging bool) (*mergebot.FailedTargetsFile, error) {
	decision := a.decideCommands(testedSHA, staging)
	if !a.removeGuardCopies(decision.guardBound) {
		decision.reasons = append(decision.reasons, "the test record names an unverified workspace guard failure")
	}
	for stream, rejected := range decision.rejected {
		if rejected {
			stream.File = nil
		}
	}
	if decision.guardBound && a.guard.ExitCode != 0 {
		appendBazelFirstError(&a.guard, a.guardSummary.FirstError)
	}
	matchesCommand := func(report bazelSummary, stream *mergebot.BazelFailureStream, phase string) bool {
		return report.bound && report.HeadSHA == testedSHA && stream.HeadSHA == testedSHA &&
			report.BaseSHA == stream.BaseSHA && report.Command == stream.Command &&
			report.matchesInvocation(stream) && report.phasesMatch(phase, a.prepSummary.present)
	}
	competingBuilds := matchesCommand(a.canonical, &a.build, "build") && matchesCommand(a.buildSummary, &a.build, "build")
	sameBuildStamp := a.canonical.InvocationID == a.buildSummary.InvocationID
	for _, summary := range []*bazelSummary{&a.prepSummary, &a.canonical, &a.buildSummary} {
		stream, phase := a.phase(summary)
		if decision.rejected[stream] ||
			phase == "build" && competingBuilds && (sameBuildStamp || summary.InvocationID == "") {
			continue
		}
		report := *summary
		ownTestError := phase == "test" && report.firstErrorFor(phase) != nil
		if ownTestError {
			report = report.ownTestReport()
		}
		if !matchesCommand(report, stream, phase) {
			continue
		}
		baseBound := a.commandMatchesCheckout(stream, testedSHA, staging)
		switch report.Termination {
		case "interrupted", "timed_out":
			if baseBound {
				stream.File = report.stoppedFile(phase)
			}
		case "exited":
			savedBuildFailure := (stream.File == nil || !stream.Complete) && stream.BuildFailed
			savedCommandFailure := (ownTestError || a.guardSummary.present || a.has(bazelGuardBEP)) &&
				stream.ExitCode != 0 && report.matchesOutcomes(stream, &a.preparation)
			unverifiedContext := savedBuildFailure && stream.Complete && decision.contextEligible &&
				bazelCommandMatchesRoute(stream, staging) && stream.BaseSHA == decision.contextBase &&
				report.matchesOutcomes(stream, &a.preparation)
			if (baseBound && (savedBuildFailure || savedCommandFailure) || unverifiedContext) && report.matchesDiagnosticExit(stream) {
				first := report.firstErrorFor(phase)
				appendBazelFirstError(stream, first)
				if unverifiedContext && first != nil && first.Text != "" {
					decision.reasons = append(decision.reasons, "the Bazel comparison base is not independently verified")
				}
			}
		}
	}
	var file *mergebot.FailedTargetsFile
	if decision.order == bazelTestFirst {
		if staging {
			file = combineBazelFailures(combineBazelFailures(a.tests.File, a.build.File), a.guard.File)
		} else {
			file = combineBazelFailures(combineBazelFailures(a.tests.File, a.guard.File), a.build.File)
		}
	} else {
		file = combineBazelFailures(combineBazelFailures(a.build.File, a.tests.File), a.guard.File)
	}
	if !staging {
		file = combineBazelFailures(a.preparation.File, file)
	}
	reasons := decision.reasons
	if uncertainty := a.uncertainty(testedSHA, staging); uncertainty != "" {
		reasons = append([]string{uncertainty}, reasons...)
	}
	why := strings.Join(reasons, ": ")
	if file == nil && why != "" {
		return nil, errors.Join(a.streamErr, fmt.Errorf("%w: %s", delivery.ErrArtifactShape, why))
	}
	if file == nil {
		return nil, a.streamErr
	}
	if why != "" {
		if file.Infrastructure != "" {
			why += ": " + file.Infrastructure
		}
		file.Infrastructure = why
	}
	return file, nil
}

func combineBazelFailures(first, second *mergebot.FailedTargetsFile) *mergebot.FailedTargetsFile {
	if first == nil {
		return second
	}
	if second == nil {
		return first
	}
	// Both commands can report the same failed dependency. Preserve distinct
	// failures for that label, including a test failure or a later signal.
	seen := make(map[string]int, len(first.Targets))
	for i, target := range first.Targets {
		if target.Status == "FAILED_TO_BUILD" {
			seen[target.Label] = i
		}
	}
	for _, target := range second.Targets {
		if i, found := seen[target.Label]; !found || !reflect.DeepEqual(first.Targets[i], target) {
			first.Targets = append(first.Targets, target)
		}
	}
	if first.Infrastructure == "" {
		first.Infrastructure = second.Infrastructure
	} else if second.Infrastructure != "" && second.Infrastructure != first.Infrastructure {
		first.Infrastructure += ": " + second.Infrastructure
	}
	return first
}

// The workflow records the merge's first parent as base. The pull request
// event's base_sha can differ. GitHub names the branch head on the run.
func (run BazelArchiveRun) pullRequestTestedSHA(a *bazelArchive, pullBase func(int) (string, error), parents func(string) ([]string, error)) (string, error) {
	branch := run.HeadSHA
	if !a.has(ownCIEventFile) {
		// The pre-event workflow passed the checkout's first parent to
		// Bazel even when the optional recorder could not write a summary.
		var merge string
		var bases []string
		for _, stream := range []mergebot.BazelFailureStream{a.build, a.tests} {
			if stream.HeadSHA == "" || stream.HeadSHA == branch {
				continue
			}
			if merge != "" && stream.HeadSHA != merge {
				return "", fmt.Errorf("%w: inconsistent pull request checkout", delivery.ErrArtifactShape)
			}
			merge = stream.HeadSHA
			if stream.BaseSHA != "" {
				bases = append(bases, stream.BaseSHA)
			}
		}
		if merge == "" {
			a.checkoutUnbound = a.has(ownCIBuildFile) || a.tests.BuildTestsOnly || a.preparation.Command != ""
			return branch, nil
		}
		if s := a.canonical; len(bases) == 0 && s.bound && s.HeadSHA == merge {
			bases = append(bases, s.BaseSHA)
		}
		if !commitid.Valid(merge) || !slices.ContainsFunc(bases, commitid.Valid) {
			return "", fmt.Errorf("%w: missing pull request checkout identity", delivery.ErrArtifactShape)
		}
		return a.verifiedMerge(branch, merge, parents, bases...)
	}
	var event struct {
		ownCIEventRecord
		Kind    string
		Base    string
		HeadSHA string `json:"head_sha"`
	}
	err := delivery.VisitArtifactEntry(a.zip, ownCIEventFile, ownCIEventLimit, func(input io.Reader) error {
		data, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &event)
	})
	if err != nil || event.Kind != "pull-request" || !commitid.Valid(event.HeadSHA) || event.HeadSHA == branch {
		return "", fmt.Errorf("%w: no pull request merge commit", delivery.ErrArtifactShape)
	}
	if run.PullRequest <= 0 || run.PullRequest != event.PullRequest || event.BaseRef == "" {
		return "", fmt.Errorf("%w: event does not identify the run's pull request", delivery.ErrArtifactShape)
	}
	baseRef, err := pullBase(run.PullRequest)
	if err != nil {
		return "", err
	}
	if baseRef != event.BaseRef {
		return "", fmt.Errorf("%w: pull request base ref differs from the event", delivery.ErrArtifactShape)
	}
	return a.verifiedMerge(branch, event.HeadSHA, parents, event.Base)
}

func (a *bazelArchive) verifiedMerge(branch, merge string, lookup func(string) ([]string, error), bases ...string) (string, error) {
	parents, err := lookup(merge)
	if err != nil {
		return "", err
	}
	if len(parents) != 2 || !commitid.Valid(parents[0]) || !slices.Contains(bases, parents[0]) || parents[1] != branch {
		return "", fmt.Errorf("%w: merge parents disagree with the checkout base or pull request head", delivery.ErrArtifactShape)
	}
	a.verifiedBase = parents[0]
	a.checkoutUnbound = true
	return merge, nil
}

func (r Reads) readBEPFailure(ctx context.Context, owner, repo string, group mergebot.GroupRun, head string, a delivery.FetchedArtifact) (*mergebot.FailedTargetsFile, error) {
	run, attempt := group.ID, max(group.Attempt, 1)
	if a.ID <= 0 || a.RunID != 0 && a.RunID != run {
		return nil, fmt.Errorf("%w: no unique %s belonging to run %d", delivery.ErrArtifactNotFound, runner.BazelBEPArtifact, run)
	}
	var file *mergebot.FailedTargetsFile
	var opened bool
	if err := delivery.VisitArtifactArchive(ctx, r.clock, r.client, owner, repo, a, bepZipLimit, func(archive *zip.Reader) error {
		opened = true
		// The artifact listing is run-scoped. Recheck the attempt after
		// the download and use GitHub's event to select the tested commit.
		latest, err := delivery.FetchWorkflowRun(ctx, r.clock, r.client, owner, repo, run)
		if err != nil {
			return err
		}
		if latest.RunID != run || latest.RunAttempt == nil || *latest.RunAttempt != attempt {
			return fmt.Errorf("%w: no %s bound to run %d attempt %d", delivery.ErrArtifactNotFound, runner.BazelBEPArtifact, run, attempt)
		}
		if attempt > 1 && (latest.RunStartedAt == nil || latest.RunStartedAt.IsZero() || a.CreatedAt.IsZero() || a.CreatedAt.Before(*latest.RunStartedAt)) {
			return fmt.Errorf("%w: no artifact creation time tied to run %d attempt %d", delivery.ErrArtifactNotFound, run, attempt)
		}
		runID := fmt.Sprintf("%s/%s/%d/%d/%s", owner, repo, run, attempt, mergebot.CICheck)
		if latest.HeadSHA == "" || latest.Event == nil {
			return fmt.Errorf("%w: workflow run has no head or event", delivery.ErrArtifactShape)
		}
		event := *latest.Event
		if group.HeadSHA != "" && (event != mergebot.StagingRunEvent || group.HeadSHA != latest.HeadSHA) ||
			event == mergebot.StagingRunEvent && head != "" && head != latest.HeadSHA {
			return fmt.Errorf("%w: staging, job and run disagree on the workflow checkout", delivery.ErrArtifactShape)
		}
		if a.HeadSHA != "" && a.HeadSHA != latest.HeadSHA {
			return fmt.Errorf("%w: artifact and run name different commits", delivery.ErrArtifactShape)
		}
		scope := BazelArchiveRun{ID: runID, Event: event, HeadSHA: latest.HeadSHA, BaseSHA: group.BaseSHA, StagingHeadSHA: group.HeadSHA}
		if latest.PRNumber != nil {
			scope.PullRequest = *latest.PRNumber
		}
		repository := owner + "/" + repo
		file, err = scope.FailedTargets(archive, func(number int) (string, error) {
			pr, err := r.PullRequest(ctx, repository, number)
			return pr.Base, err
		}, func(sha string) ([]string, error) {
			commit, err := r.Commit(ctx, repository, sha)
			return commit.Parents, err
		})
		if err != nil || file == nil {
			return err
		}
		var counts mergebot.OOMReading
		err = delivery.VisitArtifactEntry(archive, runner.BazelOOMFile, 4<<10, func(input io.Reader) error {
			data, err := io.ReadAll(input)
			if err != nil {
				return err
			}
			return json.Unmarshal(data, &counts)
		})
		// Missing or unusable counts deny a known cause, but do not erase the target labels.
		if err == nil {
			file.OOMKills = counts.Kills()
			file.OOMControl = counts.Control
		}
		return nil
	}); err != nil {
		// A refused download is a terminal artifact failure. A refused run
		// or checkout lookup inside the visitor is a required read error.
		if !opened && errors.Is(err, delivery.ErrRunRefused) {
			return nil, fmt.Errorf("%w: %v", delivery.ErrArtifactNotFound, err)
		}
		return nil, err
	}
	return file, nil
}

func unusableArtifact(err error) bool {
	return errors.Is(err, runner.ErrIncompleteBazelBEP) || errors.Is(err, delivery.ErrArtifactNotFound) || errors.Is(err, delivery.ErrArtifactTooLarge) ||
		errors.Is(err, delivery.ErrArtifactDigestMismatch) || errors.Is(err, delivery.ErrArtifactShape)
}
