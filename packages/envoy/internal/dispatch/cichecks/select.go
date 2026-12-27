package cichecks

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Run is one check run at a head, as the reader that selects took it: from GitHub's listing (the
// legacy results read), the listener's CI record (the legacy settler and gate) or Dispatch's (the
// event mode, cievents.SelectionInput).
type Run struct {
	ID          int64
	Name        string
	AppID       int64
	AppSlug     string
	SuiteID     int64
	Status      string
	Conclusion  string
	StartedAt   time.Time
	CompletedAt time.Time
	URL         string
}

// SuiteState is what the record holds of a GitHub Actions check suite.
type SuiteState int

const (
	// SuiteMissing is a suite the record holds no facts of. A suite absent from Head.Suites is
	// missing.
	SuiteMissing SuiteState = iota
	// SuiteKnown is a suite whose facts the record holds.
	SuiteKnown
	// SuiteListed is a suite that the CI reconcile's listing of the head's workflow runs did not
	// give: a later delivery can fill it, and no whole read is asked again for it.
	SuiteListed
)

// Attempt is one attempt of a suite's workflow run: its number, from 1, and its run_started_at,
// zero where none is recorded.
type Attempt struct {
	Number    int
	StartedAt time.Time
}

// Suite is the facts of one GitHub Actions check suite. Path, Event, WorkflowRunID and Attempts are
// read only where State is SuiteKnown.
type Suite struct {
	State         SuiteState
	Path          string
	Event         string
	WorkflowRunID int64
	Attempts      []Attempt
}

// FailedRead identifies a read of one GitHub CI object that the record holds as failed.
// Reason describes the failure but is not part of the read's identity.
type FailedRead struct {
	Kind       string
	ObjectID   int64
	Attempt    int
	ObjectName string
	Reason     string
}

// SameRead reports whether r and other name one read of one object, whatever their words.
func (r FailedRead) SameRead(other FailedRead) bool {
	return r.Kind == other.Kind && r.ObjectID == other.ObjectID && r.Attempt == other.Attempt && r.ObjectName == other.ObjectName
}

// DistinctFailedReads is reads with each read after the first of one object left out.
func DistinctFailedReads(reads []FailedRead) []FailedRead {
	var distinct []FailedRead
	for _, read := range reads {
		if !slices.ContainsFunc(distinct, read.SameRead) {
			distinct = append(distinct, read)
		}
	}
	return distinct
}

// Head is what Select reads at one head. Unread answers, for a name and the App its runs must
// carry, whether the record cannot decide the name (touched), why in words (reason), and every
// failed read of GitHub that left it unread, independently of the display reason.
type Head struct {
	Map         Map
	Runs        []Run
	Suites      map[int64]Suite
	OpenCurrent bool
	RunsWhole   bool
	Unread      func(name string, app int64) (reason string, failedReads []FailedRead, touched bool)
	Repo        string
	Place       string
}

// The cases of an Answer that no run decides. CaseReadFailed is the state unread; every other
// case is no_result.
const (
	CaseAmbiguous    = "ambiguous"
	CaseNotCompleted = "not_completed"
	CaseAbsent       = "absent"
	CaseReadFailed   = "read_failed"
)

// Answer is how Select decides one asked name at a head. FailedReads is, for an answer of
// CaseReadFailed, each distinct failed read of GitHub (Head.Unread) that left the name, or a
// name the CI checks map gives it, unread.
type Answer struct {
	Case               string
	Detail             string
	Runs               []Run
	Conclusion         string
	Mapped             bool
	AttemptsUnrecorded bool
	Missing            []int64
	CIOKProvesNothing  bool
	FailedReads        []FailedRead
	AbsenceEligible    bool
}

// RunNames is each name whose runs Select reads for names: each of them, and each name the map
// maps one of them to.
func (m Map) RunNames(names []string) map[string]struct{} {
	runNames := make(map[string]struct{}, len(names))
	for _, name := range names {
		runNames[name] = struct{}{}
		for _, mapped := range m.Checks[name] {
			runNames[mapped] = struct{}{}
		}
	}
	return runNames
}

// IsWholeSuiteJob reports whether a job judges a suite rather than an individual check.
func IsWholeSuiteJob(name string) bool {
	return name == "ci"
}

// Select decides each of names at head, by name.
func Select(head Head, names []string) map[string]Answer {
	s := newSelection(head)
	answers := make(map[string]Answer, len(names))
	for _, name := range names {
		if _, done := answers[name]; !done {
			answers[name] = s.answer(name)
		}
	}
	return answers
}

type FailedRuns struct {
	IDs        []int64
	Conclusion string
}

// SelectFailures finds jobs to report, not jobs that prove a check.
func SelectFailures(head Head, names []string) map[string]FailedRuns {
	s := newSelection(head)
	var failures map[string]FailedRuns
	for _, name := range names {
		own := s.choose(name)
		var failed FailedRuns
		failed.add(own.answer)
		if !own.held {
			for _, mapped := range head.Map.Checks[name] {
				failed.add(s.choose(mapped).answer)
			}
		}
		if len(failed.IDs) != 0 {
			slices.Sort(failed.IDs)
			failed.IDs = slices.Compact(failed.IDs)
			if failures == nil {
				failures = make(map[string]FailedRuns)
			}
			failures[name] = failed
		}
	}
	return failures
}

func (f *FailedRuns) add(answer Answer) {
	if answer.Case != "" {
		return
	}
	for _, run := range answer.Runs {
		if run.ID > 0 && completed(run) && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassFail {
			f.IDs = append(f.IDs, run.ID)
			if f.Conclusion == "" {
				f.Conclusion = run.Conclusion
			}
		}
	}
}

func newSelection(head Head) selection {
	s := selection{head: head, runs: make(map[string][]Run)}
	for _, run := range head.Runs {
		s.runs[run.Name] = append(s.runs[run.Name], run)
	}
	for _, runs := range s.runs {
		slices.SortFunc(runs, byID)
	}
	return s
}

type selection struct {
	head Head
	runs map[string][]Run
}

type choice struct {
	answer  Answer
	held    bool
	dropped bool
	app     int64
	others  []Run
}

func (s *selection) answer(name string) Answer {
	if !s.head.RunsWhole {
		return Answer{Case: CaseReadFailed, Detail: fmt.Sprintf(
			"The listener's CI record of %s does not hold every check run of the head, so Dispatch decides nothing from it until the CI reconcile reads the head whole.",
			s.head.Place)}
	}
	own := s.choose(name)
	own.answer.AbsenceEligible = s.absenceEligible(name, own)
	if mapped := s.head.Map.Checks[name]; !own.held && len(mapped) > 0 {
		answer := s.throughMap(name, own, mapped)
		answer.AbsenceEligible = answer.AbsenceEligible && own.answer.AbsenceEligible
		return answer
	}
	return own.answer
}

func (s *selection) absenceEligible(name string, c choice) bool {
	if c.answer.Case != CaseAbsent && (c.answer.Case != "" || c.answer.Conclusion != "skipped") {
		return false
	}
	return !slices.ContainsFunc(s.runs[name], func(run Run) bool { return !skipped(run) || run.AppID != c.app })
}

func (s *selection) choose(name string) choice {
	app := s.head.Map.AppOf(name)
	if s.head.Unread != nil {
		if reason, failedReads, touched := s.head.Unread(name, app); touched {
			answer := Answer{Case: CaseReadFailed, Detail: s.gapDetail(name, reason), FailedReads: DistinctFailedReads(failedReads)}
			return choice{answer: answer, held: true, app: app}
		}
	}
	var kept, others []Run
	for _, run := range s.runs[name] {
		if run.AppID == app {
			kept = append(kept, run)
		} else {
			others = append(others, run)
		}
	}
	if len(kept) == 0 {
		return choice{answer: Answer{Case: CaseAbsent, Detail: s.noRunDetail(name, app, others)}, app: app, others: others}
	}
	if contracts.NamesCIOK(name) {
		proving := slices.DeleteFunc(slices.Clone(kept), func(run Run) bool { return !contracts.CIOKRunProves(run.StartedAt) })
		if len(proving) == 0 {
			return choice{answer: Answer{Case: CaseAbsent, Detail: s.ciOKProvesNothingDetail(kept[len(kept)-1]), CIOKProvesNothing: true}, held: true, app: app, others: others}
		}
		kept = proving
	}
	if unknown := s.unknownNeeded(name, kept); len(unknown) > 0 {
		answer := Answer{Case: CaseReadFailed, Detail: s.unknownSuitesDetail(name, kept, unknown)}
		for _, suite := range unknown {
			if s.head.Suites[suite].State == SuiteMissing {
				answer.Missing = append(answer.Missing, suite)
			}
		}
		return choice{answer: answer, held: true, app: app, others: others}
	}
	workflow, named := s.head.Map.Workflows[name]
	var counted, dropped, unknownWorkflow []Run
	for _, run := range kept {
		suite, known := s.factsOf(run)
		switch {
		case named && known && suite.Path == workflow:
			counted = append(counted, run)
		case named && ((known && suite.Path != "") || skipped(run)):
			dropped = append(dropped, run)
		case named:
			unknownWorkflow = append(unknownWorkflow, run)
		case known && !contracts.CountedWorkflowEvent(suite.Event):
			dropped = append(dropped, run)
		default:
			counted = append(counted, run)
		}
	}
	switch {
	case len(unknownWorkflow) > 0:
		return choice{answer: Answer{Case: CaseReadFailed, Detail: s.unknownWorkflowDetail(name, workflow, unknownWorkflow)}, held: true, app: app, others: others}
	case len(counted) == 0:
		return choice{answer: Answer{Case: CaseAbsent, Detail: s.droppedDetail(name, workflow, named, dropped, others)}, dropped: true, app: app, others: others}
	}
	return choice{answer: s.decide(name, counted), held: true, app: app, others: others}
}

func (s *selection) unknownNeeded(name string, kept []Run) []int64 {
	var suites, actions []int64
	for _, run := range kept {
		if !slices.Contains(suites, run.SuiteID) {
			suites = append(suites, run.SuiteID)
			if run.AppID == GitHubActionsAppID {
				actions = append(actions, run.SuiteID)
			}
		}
	}
	_, named := s.head.Map.Workflows[name]
	if !s.head.OpenCurrent && !named && len(suites) == 1 && concludedAlike(withoutSkipped(kept)) {
		return nil
	}
	var unknown []int64
	for _, suite := range actions {
		if s.head.Suites[suite].State != SuiteKnown {
			unknown = append(unknown, suite)
		}
	}
	slices.Sort(unknown)
	return unknown
}

func (s *selection) decide(name string, counted []Run) Answer {
	var ran []Run
	bySuite := map[int64][]Run{}
	for _, suite := range suitesOf(counted) {
		facts, _ := s.factsOf(suite[0])
		kept := withoutCopies(suite, recordedAttempts(facts.Attempts))
		bySuite[suite[0].SuiteID] = kept
		ran = append(ran, kept...)
	}
	slices.SortFunc(ran, byID)
	counting := withoutSkipped(ran)
	switch {
	case len(counting) == 0:
		return decided(ran[len(ran)-1])
	case len(counting) == 1:
		return decided(counting[0])
	}
	var pending []Run
	files := map[string]bool{}
	for _, run := range counting {
		if !completed(run) {
			pending = append(pending, run)
		}
		files[s.fileOf(run)] = true
	}
	switch {
	case len(pending) > 0:
		return Answer{Case: CaseNotCompleted, Detail: s.pendingDetail(name, pending)}
	case len(files) > 1:
		return Answer{Case: CaseAmbiguous, Detail: s.filesDetail(name, counting, len(files))}
	}
	if latest := counting[len(counting)-1]; latest.AppID != GitHubActionsAppID {
		return decided(latest)
	}
	newest := slices.MaxFunc(counting, func(a, b Run) int { return cmp.Compare(a.SuiteID, b.SuiteID) })
	latest := slices.MaxFunc(withoutSkipped(counted), byID)
	byLatest := s.suiteOutcome(name, bySuite[latest.SuiteID])
	if newest.SuiteID == latest.SuiteID {
		return byLatest
	}
	byNewest := s.suiteOutcome(name, bySuite[newest.SuiteID])
	if byLatest.Case == "" && byLatest.Conclusion == byNewest.Conclusion {
		return byLatest
	}
	return Answer{Case: CaseAmbiguous, Detail: s.readingsDetail(name, newest, byNewest, latest, byLatest),
		AttemptsUnrecorded: byNewest.AttemptsUnrecorded || byLatest.AttemptsUnrecorded}
}

func (s *selection) readingsDetail(name string, newest Run, byNewest Answer, latest Run, byLatest Answer) string {
	reading := func(of Run, answer Answer) string {
		where := fmt.Sprintf("check suite %d", of.SuiteID)
		if suite, known := s.factsOf(of); known {
			where = fmt.Sprintf("workflow run %d (check suite %d)", suite.WorkflowRunID, of.SuiteID)
		}
		if answer.Case == "" {
			run := answer.Runs[0]
			return fmt.Sprintf("%s, which gives check run %d (%s, %s).", where, run.ID, answer.Conclusion, run.URL)
		}
		read := fmt.Sprintf("%s, which reads %s: %s", where, answer.Case, answer.Detail)
		if !strings.HasSuffix(read, ".") {
			read += "."
		}
		return read
	}
	outcome, recovery := "do not give one outcome", ""
	if byNewest.Case == "" && byLatest.Case == "" {
		outcome, recovery = "give two outcomes", " Re-run the job in the newest workflow run, or push a new head."
	}
	return fmt.Sprintf("The CI runs named %s at %s, in check suites %s, %s. The newest suite is %s The suite of the latest run is %s%s",
		name, s.head.Place, s.workflowWords(latest), outcome, reading(newest, byNewest), reading(latest, byLatest), recovery)
}

func (s *selection) suiteOutcome(name string, ran []Run) Answer {
	counting := withoutSkipped(ran)
	latest := counting[len(counting)-1]
	if concludedAlike(counting) {
		return decided(latest)
	}
	suite, _ := s.factsOf(latest)
	attempts := recordedAttempts(suite.Attempts)
	numbers := make([]int, len(ran))
	held := map[int]int{}
	unplaced, twoJobs := false, false
	var newest Run
	newestAttempt := 0
	for index, run := range ran {
		numbers[index] = attemptOf(run, attempts)
		if numbers[index] == 0 {
			unplaced = true
			continue
		}
		held[numbers[index]]++
		twoJobs = twoJobs || held[numbers[index]] > 1
		if !skipped(run) && numbers[index] > newestAttempt {
			newest, newestAttempt = run, numbers[index]
		}
	}
	if !unplaced && !twoJobs {
		return decided(newest)
	}
	return Answer{Case: CaseAmbiguous, Detail: s.suiteDetail(name, suite, ran, numbers, unplaced), AttemptsUnrecorded: unplaced}
}

func recordedAttempts(attempts []Attempt) []Attempt {
	sorted := slices.SortedFunc(slices.Values(attempts), func(a, b Attempt) int { return a.Number - b.Number })
	for index, attempt := range sorted {
		if attempt.Number != index+1 || attempt.StartedAt.IsZero() {
			return nil
		}
	}
	return sorted
}

func attemptOf(run Run, attempts []Attempt) int {
	if run.StartedAt.IsZero() {
		return 0
	}
	for index, attempt := range attempts {
		next := index+1 < len(attempts)
		if !run.StartedAt.Before(attempt.StartedAt) && (!next || run.StartedAt.Before(attempts[index+1].StartedAt)) {
			return attempt.Number
		}
	}
	return 0
}

func (s *selection) throughMap(name string, own choice, mapped []string) Answer {
	answer := Answer{Mapped: true, AbsenceEligible: true}
	states := make([]string, 0, len(mapped))
	var notes []string
	var failedReads []FailedRead
	var failed, unproved string
	var ambiguous, unrecorded, unread, pending, absent, hasJob bool
	for _, mappedName := range mapped {
		if IsWholeSuiteJob(mappedName) {
			states = append(states, mappedName+" (whole-suite job; proves no individual check)")
			continue
		}
		hasJob = true
		sub := s.choose(mappedName)
		answer.AbsenceEligible = answer.AbsenceEligible && s.absenceEligible(mappedName, sub)
		answer.Missing = append(answer.Missing, sub.answer.Missing...)
		states = append(states, mappedState(mappedName, sub))
		switch sub.answer.Case {
		case CaseAmbiguous:
			ambiguous = true
			unrecorded = unrecorded || sub.answer.AttemptsUnrecorded
			notes = append(notes, sub.answer.Detail)
		case CaseReadFailed:
			unread = true
			notes = append(notes, sub.answer.Detail)
			failedReads = append(failedReads, sub.answer.FailedReads...)
		case CaseNotCompleted:
			pending = true
			notes = append(notes, sub.answer.Detail)
		case CaseAbsent:
			absent = true
			if sub.dropped {
				notes = append(notes, sub.answer.Detail)
			}
		default:
			run := sub.answer.Runs[0]
			if !completed(run) {
				pending = true
				continue
			}
			answer.Runs = append(answer.Runs, run)
			switch cievidence.Conclusion(run.Conclusion).Class() {
			case cievidence.ClassPass:
			case cievidence.ClassFail:
				if failed == "" {
					failed = run.Conclusion
				}
			default:
				if unproved == "" {
					unproved = run.Conclusion
				}
			}
		}
	}
	slices.Sort(answer.Missing)
	answer.Missing = slices.Compact(answer.Missing)
	counts := ""
	if own.dropped {
		counts = " that counts"
	}
	answer.Detail = fmt.Sprintf("No CI run named %s%s is on %s, and the CI checks map of %s names in its place %s.",
		name, counts, s.head.Place, s.head.Repo, joinAnd(states))
	if len(notes) > 0 {
		answer.Detail += " " + strings.Join(notes, " ")
	}
	switch {
	case failed != "":
		answer.Conclusion = failed
		return answer
	case ambiguous:
		answer.Case, answer.AttemptsUnrecorded = CaseAmbiguous, unrecorded
	case unread:
		answer.Case, answer.FailedReads = CaseReadFailed, DistinctFailedReads(failedReads)
	case pending:
		answer.Case = CaseNotCompleted
	case absent || !hasJob:
		answer.Case = CaseAbsent
	case unproved != "":
		answer.Conclusion = unproved
		return answer
	default:
		answer.Conclusion = string(cievidence.ConclusionSuccess)
		return answer
	}
	answer.Runs = nil
	return answer
}

func mappedState(name string, sub choice) string {
	switch sub.answer.Case {
	case CaseAmbiguous:
		return name + " (ambiguous)"
	case CaseReadFailed:
		return name + " (unread)"
	case CaseNotCompleted:
		return name + " (not concluded)"
	case CaseAbsent:
		switch {
		case sub.dropped:
			return name + " (no run that counts)"
		case len(sub.others) > 0:
			return fmt.Sprintf("%s (no run by App %d, only runs by %s, which prove nothing for it)", name, sub.app, appNames(sub.others))
		}
		return name + " (no run)"
	}
	run := sub.answer.Runs[0]
	if !completed(run) {
		return fmt.Sprintf("%s (%s, not concluded)", name, run.Status)
	}
	return fmt.Sprintf("%s (concluded %s)", name, run.Conclusion)
}

func (s *selection) noRunDetail(name string, app int64, others []Run) string {
	if len(others) == 0 {
		return fmt.Sprintf("No CI run named %s is on %s.", name, s.head.Place)
	}
	return fmt.Sprintf("No CI run named %s by App %d is on %s, only runs of it by %s, which prove nothing for it.",
		name, app, s.head.Place, appNames(others))
}

func (s *selection) ciOKProvesNothingDetail(run Run) string {
	end := contracts.CIOKEvidenceEnd.Format(time.RFC3339)
	if run.StartedAt.IsZero() {
		return fmt.Sprintf("CI run %s at %s holds no start, so nothing shows it started before %s, from when ci-ok proves no check: a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither.",
			run.Name, s.head.Place, end)
	}
	return fmt.Sprintf("CI run %s at %s started at %s, at or after %s, from when ci-ok proves no check: a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither.",
		run.Name, s.head.Place, run.StartedAt.UTC().Format(time.RFC3339), end)
}

func (s *selection) droppedDetail(name, workflow string, named bool, dropped, others []Run) string {
	items := make([]string, len(dropped))
	for index, run := range dropped {
		suite, known := s.factsOf(run)
		switch {
		case !known:
			items[index] = fmt.Sprintf("check run %d, skipped, of a workflow not known (%s)", run.ID, run.URL)
		case named:
			items[index] = fmt.Sprintf("check run %d %s (%s)", run.ID, s.workflowWords(run), run.URL)
		default:
			items[index] = fmt.Sprintf("check run %d %s, event %s (%s)", run.ID, s.workflowWords(run), suite.Event, run.URL)
		}
	}
	var detail string
	if named {
		detail = fmt.Sprintf("No CI run named %s of %s, the workflow that the repository's %s names for it, is on %s, only %s.",
			name, workflow, Path, s.head.Place, joinAnd(items))
	} else {
		detail = fmt.Sprintf("No CI run named %s that GitHub counts for a pull request is on %s, only %s. A run that GitHub does not count for the pull request proves a check only through a workflows entry of the repository's %s.",
			name, s.head.Place, joinAnd(items), Path)
	}
	if len(others) > 0 {
		detail += fmt.Sprintf(" Its runs by %s prove nothing for it.", appNames(others))
	}
	return detail
}

func (s *selection) gapDetail(name, reason string) string {
	return fmt.Sprintf("Dispatch's CI record of %s does not hold every fact of the runs named %s: %s. It reads unread until a GitHub delivery, a repair or the backfill fills it.",
		s.head.Place, name, reason)
}

func (s *selection) unknownSuitesDetail(name string, kept []Run, unknown []int64) string {
	var missing, listed []string
	for _, suite := range unknown {
		var ids []string
		for _, run := range kept {
			if run.SuiteID == suite && run.AppID == GitHubActionsAppID {
				ids = append(ids, strconv.FormatInt(run.ID, 10))
			}
		}
		runs := "check run " + ids[0]
		if len(ids) > 1 {
			runs = "check runs " + joinAnd(ids)
		}
		item := fmt.Sprintf("check suite %d (%s)", suite, runs)
		if suite == 0 {
			item = fmt.Sprintf("the check suite of %s, which is not known", runs)
		}
		if s.head.Suites[suite].State == SuiteListed {
			listed = append(listed, item)
		} else {
			missing = append(missing, item)
		}
	}
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, "the CI record holds no facts of "+joinAnd(missing))
	}
	if len(listed) > 0 {
		parts = append(parts, "the CI reconcile's listing of the head's workflow runs did not give "+joinAnd(listed))
	}
	return fmt.Sprintf("The workflow and the event of the runs named %s at %s, are not known, so none decides there yet: %s.",
		name, s.head.Place, strings.Join(parts, "; "))
}

func (s *selection) unknownWorkflowDetail(name, workflow string, runs []Run) string {
	items := make([]string, len(runs))
	for index, run := range runs {
		items[index] = fmt.Sprintf("check run %d by %s (%s)", run.ID, appName(run), run.URL)
	}
	return fmt.Sprintf("The workflow of %s at %s, is not known, so Dispatch cannot tell whether it is %s, the workflow that the repository's %s names for %s.",
		joinAnd(items), s.head.Place, workflow, Path, name)
}

func (s *selection) pendingDetail(name string, pending []Run) string {
	items := make([]string, len(pending))
	for index, run := range pending {
		start := "with no start"
		if !run.StartedAt.IsZero() {
			start = "since " + run.StartedAt.UTC().Format(time.RFC3339)
		}
		items[index] = fmt.Sprintf("check run %d %s, %s %s (%s)", run.ID, s.workflowWords(run), run.Status, start, run.URL)
	}
	return fmt.Sprintf("A CI run named %s has not concluded at %s, beside another run of that name: %s.", name, s.head.Place, joinAnd(items))
}

func (s *selection) filesDetail(name string, counting []Run, files int) string {
	items := make([]string, len(counting))
	for index, run := range counting {
		if suite, known := s.factsOf(run); known && suite.Path != "" {
			items[index] = fmt.Sprintf("check run %d of %s (workflow run %d, %s, %s)", run.ID, suite.Path, suite.WorkflowRunID, run.Conclusion, run.URL)
		} else {
			items[index] = fmt.Sprintf("check run %d %s (%s, %s)", run.ID, s.workflowWords(run), run.Conclusion, run.URL)
		}
	}
	return fmt.Sprintf("The CI runs named %s at %s, are of %d workflow files, so none decides: %s. The repository's %s can name the workflow whose run proves %s under workflows.",
		name, s.head.Place, files, joinAnd(items), Path, name)
}

func (s *selection) suiteDetail(name string, suite Suite, ran []Run, numbers []int, unplaced bool) string {
	items := make([]string, len(ran))
	for index, run := range ran {
		attempt := "no recorded attempt"
		if numbers[index] != 0 {
			attempt = fmt.Sprintf("attempt %d", numbers[index])
		}
		items[index] = fmt.Sprintf("check run %d (%s, %s, %s)", run.ID, run.Conclusion, attempt, run.URL)
	}
	recovery := "One attempt holds two or more runs of that name, so the suite runs two or more jobs of it, and Dispatch cannot match these runs to a job: give the jobs distinct names, or push a new head."
	if unplaced {
		recovery = fmt.Sprintf("Earlier attempts of workflow run %d are not recorded, so Dispatch cannot tell a re-run from a second job of that name: a new head decides.", suite.WorkflowRunID)
	}
	return fmt.Sprintf("The CI runs named %s at %s, stand in one check suite of %s (workflow run %d) and did not all conclude alike, so none decides: %s. %s",
		name, s.head.Place, suite.Path, suite.WorkflowRunID, joinAnd(items), recovery)
}

func (s *selection) factsOf(run Run) (Suite, bool) {
	if run.AppID != GitHubActionsAppID {
		return Suite{}, false
	}
	suite := s.head.Suites[run.SuiteID]
	return suite, suite.State == SuiteKnown
}

func (s *selection) fileOf(run Run) string {
	if run.AppID != GitHubActionsAppID {
		return "app " + strconv.FormatInt(run.AppID, 10)
	}
	if suite, known := s.factsOf(run); known && suite.Path != "" {
		return "path " + suite.Path
	}
	return "suite " + strconv.FormatInt(run.SuiteID, 10)
}

func (s *selection) workflowWords(run Run) string {
	if run.AppID != GitHubActionsAppID {
		return "by " + appName(run)
	}
	if suite, known := s.factsOf(run); known && suite.Path != "" {
		return "of " + suite.Path
	}
	return "of a workflow not known"
}

func suitesOf(runs []Run) [][]Run {
	var suites [][]Run
	index := map[int64]int{}
	for _, run := range runs {
		at, held := index[run.SuiteID]
		if !held {
			at = len(suites)
			index[run.SuiteID] = at
			suites = append(suites, nil)
		}
		suites[at] = append(suites[at], run)
	}
	return suites
}

func withoutCopies(suite []Run, attempts []Attempt) []Run {
	type shared struct {
		start, end int64
		conclusion string
	}
	groups := map[shared][]int{}
	for index, run := range suite {
		if completed(run) && !run.StartedAt.IsZero() && !run.CompletedAt.IsZero() {
			key := shared{run.StartedAt.UnixNano(), run.CompletedAt.UnixNano(), run.Conclusion}
			groups[key] = append(groups[key], index)
		}
	}
	dropped := map[int]bool{}
	for _, members := range groups {
		first := attemptOf(suite[members[0]], attempts)
		last := first + len(members) - 1
		if len(members) < 2 || first == 0 {
			continue
		}
		alone := true
		for _, run := range suite {
			if at := attemptOf(run, attempts); at > first && at <= last {
				alone = false
				break
			}
		}
		if alone {
			for _, member := range members[1:] {
				dropped[member] = true
			}
		}
	}
	var kept []Run
	for index, run := range suite {
		if !dropped[index] {
			kept = append(kept, run)
		}
	}
	return kept
}

func withoutSkipped(runs []Run) []Run {
	var counting []Run
	for _, run := range runs {
		if !skipped(run) {
			counting = append(counting, run)
		}
	}
	return counting
}

func concludedAlike(runs []Run) bool {
	for _, run := range runs {
		if len(runs) > 1 && (!completed(run) || run.Conclusion != runs[0].Conclusion) {
			return false
		}
	}
	return true
}

func decided(run Run) Answer {
	answer := Answer{Runs: []Run{run}}
	if completed(run) {
		answer.Conclusion = run.Conclusion
	}
	return answer
}

func completed(run Run) bool {
	return run.Status == "completed" && cievidence.Conclusion(run.Conclusion).Class() != cievidence.ClassNotCompleted
}

func skipped(run Run) bool {
	return completed(run) && cievidence.Conclusion(run.Conclusion).RanNothing()
}

func byID(a, b Run) int { return cmp.Compare(a.ID, b.ID) }

func appNames(runs []Run) string {
	var ids []int64
	var names []string
	for _, run := range runs {
		if !slices.Contains(ids, run.AppID) {
			ids = append(ids, run.AppID)
			names = append(names, appName(run))
		}
	}
	return joinAnd(names)
}

func appName(run Run) string {
	if run.AppSlug == "" {
		return fmt.Sprintf("App %d", run.AppID)
	}
	return fmt.Sprintf("App %d (%s)", run.AppID, run.AppSlug)
}

func joinAnd(items []string) string {
	if len(items) == 1 {
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}
