// Package citarget derives Verification checks from immutable Bazel observations.
// It never uses a CI job's conclusion as the outcome of a target or a case.
package citarget

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// MaxBaseLinks bounds the explicit nonselection links one derivation follows. It comes from a
// substitute measurement of main's history, because fourteen days of daily full runs did not yet
// exist: the enclosing range of main from 83927ddfc65210bfceaf3358865d31da95510e2a to
// f6e969538d9747d457ad3cf40e39593b7e7e07c6, which spans the daily runs rather than one interval
// between two consecutive runs, held 1,997 commits; twice that is 3,994, and the next power of
// two is 4,096. Repeating the read found seven daily full runs, whose consecutive intervals were
// 51, 57, 134, 117, 96 and 217 commits, and 2,214 commits from
// 83927ddfc65210bfceaf3358865d31da95510e2a to ecd205863fe5f5778b4f87bb82027163b295f310; that is
// still fewer than fourteen days, so the bound stays 4,096. It rises, to the next power of two
// above twice the largest interval, only once fourteen days of intervals exist and twice the
// largest exceeds 4,096; it is never lowered. A missing terminal pass at this bound proves
// nothing.
const MaxBaseLinks = 4096

// MaxTargetRows (N_t) bounds the target rows the store holds for one (repository, commit,
// target), across every job, unit, configuration, invocation and attempt. The recorded producer
// census counted 48 jobs, 69 configured test-producer groups and 441 test targets, and at most 6
// (job, unit, bazel_configuration) groups report one target at one commit:
// //packages/contracts:build is reported by contracts, envoy-client, envoy-session-stall,
// pi-envoy, pi-legion and pi-legion-build, each in its plain configuration. Eight times 6 is 48,
// and the next power of two is 64. To recount, read .github/workflows/ci.yaml,
// ci-job-*.yaml and large-pr-lanes.yaml through `bazel/bazel-select.sh units`, including direct
// bazel-test-direct.sh invocations as TestEveryBazelTestInvocationReportsTargets inventories.
// Group by job, unit and sorted declared configuration set (excluding ci), expand each group's
// test patterns with the existing captured_universe `tests(...)` query, and count distinct
// groups per normalized target in that Bazel test universe.
const MaxTargetRows = 64

// MaxSelectionReports (N_s) bounds the selection reports the store holds for one (repository,
// commit), across configuration profiles. The same recorded census counted 10 profiles emitted
// by changes in .github/workflows/ci.yaml and relayed by selection-report: plain (the empty
// configuration), e2e, memory, multiprocess, natslive, pulumilive, race, serverchange, smoke and
// twobuild. Eight times 10 is 80, and the next power of two is 128. Recount the distinct sorted
// declared configuration sets (excluding ci) from the same workflow/unit inventory using
// bazel/bazel-select.sh's configuration_groups; each set gives one selection header.
const MaxSelectionReports = 128

type ConfigurationID struct {
	ID string `json:"id"`
}
type ResultID struct {
	Label         string          `json:"label"`
	Configuration ConfigurationID `json:"configuration"`
	Run           int             `json:"run"`
	Shard         int             `json:"shard"`
	Attempt       int             `json:"attempt"`
}
type Case struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}
type Record struct {
	ID        ResultID `json:"id"`
	Status    string   `json:"status"`
	Execution string   `json:"execution"`
	Tags      []string `json:"tags"`
	Cases     []Case   `json:"cases"`
}

// Canonical is the record's one stored spelling: Bazel's main-repository label spelling
// normalized, and an absent tag or case list written as an empty one. Validation, derivation and
// the store's contradiction check all compare this spelling, so a canonical label and an absent
// list never read as a contradiction of an identical observation.
func (r Record) Canonical() Record {
	r.ID.Label = NormalizeLabel(r.ID.Label)
	if r.Tags == nil {
		r.Tags = []string{}
	}
	if r.Cases == nil {
		r.Cases = []Case{}
	}
	return r
}

// Summary is Bazel's completed TestSummary, not a job or reporter verdict.
// Total includes raw retry attempts; Runs and Shards describe the final grid.
type Summary struct {
	Label         string `json:"label"`
	Configuration string `json:"configuration"`
	Status        string `json:"status"`
	Runs          int    `json:"runs"`
	Shards        int    `json:"shards"`
	Total         int    `json:"total"`
}

// Canonical is the summary's one stored spelling, its label normalized as Record.Canonical's.
func (s Summary) Canonical() Summary {
	s.Label = NormalizeLabel(s.Label)
	return s
}

// Header contains verified run facts. None of these fields is caller authority.
type Header struct {
	ID                 string `json:"id"`
	Repository         string `json:"repository"`
	Commit             string `json:"commit"`
	TestedTree         string `json:"tested_tree"`
	Job                string `json:"job"`
	JobName            string `json:"job_name"`
	JobURL             string `json:"job_url,omitempty"`
	Unit               string `json:"unit"`
	Configuration      string `json:"configuration"`
	Invocation         string `json:"invocation"`
	RunID              int64  `json:"run_id"`
	RunAttempt         int64  `json:"run_attempt"`
	CheckRunID         int64  `json:"check_run_id"`
	ProducerJob        string `json:"producer_job,omitempty"`
	ProducerCheckRunID int64  `json:"producer_check_run_id,omitempty"`
	EventName          string `json:"event_name"`
	Ref                string `json:"ref"`
	ComparisonHead     string `json:"comparison_head,omitempty"`
	JobWorkflow        string `json:"job_workflow"`
}
type Report struct {
	Header
	Records   []Record  `json:"records"`
	Summaries []Summary `json:"summaries"`
}
type SelectedTarget struct {
	Label    string   `json:"label"`
	Selected bool     `json:"selected"`
	Tags     []string `json:"tags"`
}

// Selection is one selection report's rows. CheckRunID is the verified check run that reported
// it, the one order among selection reports at a head.
type Selection struct {
	Repository    string           `json:"repository"`
	Commit        string           `json:"commit"`
	Base          string           `json:"base"`
	Configuration string           `json:"configuration"`
	CheckRunID    int64            `json:"check_run_id"`
	Targets       []SelectedTarget `json:"targets"`
}

// Evidence is what the store holds for one target at one commit: the target's report rows, its
// selection rows, and whether a batch refused at a stored bound left that commit's permanent
// overflow mark for the target (TargetOverflow) or for the commit's selections
// (SelectionOverflow). The store holds at most MaxTargetRows report rows and
// MaxSelectionReports selection rows of one target at one commit.
type Evidence struct {
	Reports           []Report
	Selections        []Selection
	TargetOverflow    bool
	SelectionOverflow bool
}

// Source reads the Evidence of the target at one commit, already scoped to the canonical
// repository. Derive asks it for one commit at a time, the head first, and at most
// MaxBaseLinks+1 commits in all.
type Source func(commit string) (Evidence, error)

// Answer retains the deciding failure's real job metadata, never the target in
// its place. Evidence includes every effective source, not just the explanation.
type Answer struct {
	State        string   `json:"state"`
	Detail       string   `json:"detail"`
	Target       string   `json:"target"`
	Test         string   `json:"test,omitempty"`
	Execution    []string `json:"execution,omitempty"`
	Base         string   `json:"base,omitempty"`
	SourceCommit string   `json:"source_commit,omitempty"`
	ReportID     string   `json:"report_id,omitempty"`
	JobName      string   `json:"job_name,omitempty"`
	JobURL       string   `json:"job_url,omitempty"`
	RunID        int64    `json:"run_id,omitempty"`
	RunAttempt   int64    `json:"run_attempt,omitempty"`
	CheckRunID   int64    `json:"check_run_id,omitempty"`
	Evidence     []string `json:"evidence,omitempty"`
}

// NormalizeLabel normalizes only Bazel's main-repository canonical spelling.
// In particular, @@rules_go+//x:y remains a different repository from //x:y.
func NormalizeLabel(label string) string {
	label = strings.TrimSpace(label)
	if strings.HasPrefix(label, "@@//") {
		return label[2:]
	}
	return label
}

// ValidLabel accepts one absolute, explicit target label, never a pattern.
func ValidLabel(label string) bool {
	label = NormalizeLabel(label)
	if strings.ContainsAny(label, " \t\r\n\\") {
		return false
	}
	if strings.HasPrefix(label, "@") {
		repository, rest, ok := strings.Cut(label, "//")
		if !ok || strings.Trim(repository, "@") == "" {
			return false
		}
		label = "//" + rest
	}
	if !strings.HasPrefix(label, "//") {
		return false
	}
	pkg, name, ok := strings.Cut(label[2:], ":")
	if !ok || name == "" || name == "all" || name == "*" || strings.ContainsAny(name, ":*") || strings.Contains(pkg, "...") {
		return false
	}
	for _, part := range strings.Split(pkg, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return !strings.Contains(name, "...")
}

func failed(status string) bool {
	switch status {
	case "FAILED", "TIMEOUT", "REMOTE_FAILURE", "INCOMPLETE", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING":
		return true
	}
	return false
}

type groupKey struct{ job, unit, configuration string }

// Derive walks the target's stored evidence one commit at a time, from commit back through
// explicit nonselection links, and holds only the current commit's evidence. Within one
// (job, unit, configuration) at a commit the highest verified check-run ID is newest, across
// workflow runs and reruns; run attempts and report arrival order decide nothing. Bazel's own
// retry number is folded separately for each configured run/shard.
func Derive(read Source, commit, label, test, configuration string) (Answer, error) {
	label = NormalizeLabel(label)
	configuration = ConfigurationKey(configuration)
	answer := Answer{State: "no_result", Target: label, Test: test}
	seen := map[string]bool{}
	current, external := commit, false
	for links := 0; ; links++ {
		if seen[current] {
			answer.Detail = "selection base cycle at " + current
			return answer, nil
		}
		seen[current] = true
		evidence, err := read(current)
		if err != nil {
			return Answer{}, err
		}
		groups := newestGroups(evidence.Reports, label)
		for _, group := range groups {
			for _, report := range group {
				for _, record := range report.Records {
					if NormalizeLabel(record.ID.Label) == label && slices.Contains(record.Tags, "external") {
						external = true
					}
				}
			}
		}
		selected, bases := newestSelection(evidence.Selections, label, configuration, &external)
		if len(groups) == 0 && len(evidence.Selections) == 0 && !evidence.TargetOverflow && !evidence.SelectionOverflow {
			answer.Detail = "no report or explicit nonselection at " + current
			return answer, nil
		}
		var passes, failures []Answer
		var absent []string
		for key, group := range groups {
			outcome := groupOutcome(group, label, test, external)
			switch outcome.State {
			case "fail":
				failures = append(failures, outcome)
			case "pass":
				if configuration == "" || key.configuration == configuration {
					passes = append(passes, outcome)
				}
			default:
				if configuration == "" || key.configuration == configuration {
					absent = append(absent, outcome.Detail)
				}
			}
		}
		// A refused target batch left this commit's evidence incomplete: a stored newest failure
		// still decides, and nothing else here gives a pass or permits a base.
		if len(failures) == 0 && evidence.TargetOverflow {
			answer.Detail = fmt.Sprintf("target reports at %s passed the per-target bound of %d rows, so %s gives no pass", current, MaxTargetRows, current)
			return answer, nil
		}
		if len(failures) > 0 || len(passes) > 0 {
			deciding := passes
			if len(failures) > 0 {
				deciding = failures
			}
			slices.SortFunc(deciding, func(a, b Answer) int { return -answerOrder(a, b) })
			result := deciding[0]
			result.Base, result.SourceCommit = answer.Base, current
			for _, outcome := range append(failures, passes...) {
				result.Evidence = append(result.Evidence, outcome.Evidence...)
			}
			slices.Sort(result.Evidence)
			result.Evidence = slices.Compact(result.Evidence)
			if current != commit && result.State == "fail" {
				result.State = "no_result"
				result.Detail = "base target failed at " + current + ": " + result.Detail
			}
			return result, nil
		}
		if len(absent) > 0 {
			slices.Sort(absent)
			answer.Detail = absent[0]
			return answer, nil
		}
		if evidence.SelectionOverflow {
			answer.Detail = fmt.Sprintf("selection reports at %s passed the per-commit bound of %d reports, so no nonselection there permits a base", current, MaxSelectionReports)
			return answer, nil
		}
		if selected {
			answer.Detail = "selected target has no report at " + current
			return answer, nil
		}
		if len(bases) != 1 {
			answer.Detail = "no explicit nonselection at " + current
			if len(bases) > 1 {
				answer.Detail = "conflicting selection bases at " + current
			}
			return answer, nil
		}
		if links == MaxBaseLinks {
			answer.Detail = fmt.Sprintf("no terminal pass within the %d-link selection base bound", MaxBaseLinks)
			return answer, nil
		}
		if answer.Base == "" {
			answer.Base = bases[0]
		}
		current = bases[0]
	}
}

// newestGroups keeps, for each (job, unit, configuration) that reports the target, only the
// reports of its highest check-run ID. GitHub numbers check runs in the order it creates them, a
// rerun's included, while a run attempt counts only within one workflow run.
func newestGroups(reports []Report, label string) map[groupKey][]Report {
	groups := map[groupKey][]Report{}
	for _, report := range reports {
		if !hasTarget(report, label) {
			continue
		}
		key := groupKey{report.Job, report.Unit, report.Configuration}
		held := groups[key]
		switch {
		case len(held) == 0 || report.CheckRunID > held[0].CheckRunID:
			groups[key] = []Report{report}
		case report.CheckRunID == held[0].CheckRunID:
			groups[key] = append(held, report)
		}
	}
	return groups
}

// newestSelection decides selection at one commit. Within each configuration only the selection
// rows of its highest check-run ID count, and older rows decide nothing, their graph tags
// included. For each configuration the check accepts, the newest rows decide whether the target
// was selected and which base it names; equally new rows that disagree name every base they
// hold, so a conflict gives no base. The newest rows of every configuration mark the target
// external where their graph tags say so, which only ever removes a reused pass.
func newestSelection(selections []Selection, label, configuration string, external *bool) (selected bool, bases []string) {
	type newest struct {
		checkRun           int64
		external, selected bool
		bases              []string
	}
	picks := map[string]*newest{}
	for _, selection := range selections {
		for _, target := range selection.Targets {
			if NormalizeLabel(target.Label) != label {
				continue
			}
			pick := picks[selection.Configuration]
			switch {
			case pick == nil || selection.CheckRunID > pick.checkRun:
				pick = &newest{checkRun: selection.CheckRunID}
				picks[selection.Configuration] = pick
			case selection.CheckRunID < pick.checkRun:
				continue
			}
			pick.external = pick.external || slices.Contains(target.Tags, "external")
			if configuration != "" && selection.Configuration != configuration {
				continue
			}
			if target.Selected {
				pick.selected = true
			} else if !slices.Contains(pick.bases, selection.Base) {
				pick.bases = append(pick.bases, selection.Base)
			}
		}
	}
	for _, pick := range picks {
		*external = *external || pick.external
		selected = selected || pick.selected
		for _, base := range pick.bases {
			if !slices.Contains(bases, base) {
				bases = append(bases, base)
			}
		}
	}
	return selected, bases
}

func hasTarget(report Report, label string) bool {
	for _, record := range report.Records {
		if NormalizeLabel(record.ID.Label) == label {
			return true
		}
	}
	for _, summary := range report.Summaries {
		if NormalizeLabel(summary.Label) == label {
			return true
		}
	}
	return false
}

// answerOrder is the explanation order: the greatest (check_run_id, report_id).
func answerOrder(a, b Answer) int {
	if n := cmp.Compare(a.CheckRunID, b.CheckRunID); n != 0 {
		return n
	}
	return strings.Compare(a.ReportID, b.ReportID)
}

// groupOutcome keeps independent invocations apart: Bazel attempt 3 in one
// invocation cannot supersede attempt 1 of another invocation.
func groupOutcome(reports []Report, label, test string, external bool) Answer {
	byInvocation := map[string][]Report{}
	for _, report := range reports {
		byInvocation[report.Invocation] = append(byInvocation[report.Invocation], report)
	}
	var chosen *Answer
	var evidence, kinds []string
	rank := func(state string) int {
		switch state {
		case "fail":
			return 2
		case "no_result":
			return 1
		default:
			return 0
		}
	}
	for _, invocation := range byInvocation {
		answer := invocationOutcome(invocation, label, test, external)
		evidence = append(evidence, answer.Evidence...)
		for _, kind := range answer.Execution {
			if !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
		}
		if chosen == nil || rank(answer.State) > rank(chosen.State) ||
			rank(answer.State) == rank(chosen.State) && answerOrder(answer, *chosen) > 0 {
			candidate := answer
			chosen = &candidate
		}
	}
	chosen.Evidence = evidence
	if chosen.State == "pass" {
		slices.Sort(kinds)
		chosen.Execution = kinds
	}
	return *chosen
}

// invocationOutcome folds raw retries only within their configured run/shard.
func invocationOutcome(reports []Report, label, test string, external bool) Answer {
	representative := reports[0].Header
	for _, report := range reports {
		if report.ID > representative.ID {
			representative = report.Header
		}
	}
	answer := answerFrom(representative, label, test)
	answer.Detail = "target " + label + " has incomplete Bazel records"
	type gridKey struct {
		configuration string
		run, shard    int
	}
	type effectiveRecord struct {
		record Record
		source Header
	}
	effective := map[gridKey]effectiveRecord{}
	raw := map[ResultID]Record{}
	summaries := map[string]Summary{}
	var failure *Answer
	keepFailure := func(header Header, detail string) {
		candidate := answerFrom(header, label, test)
		candidate.State, candidate.Detail = "fail", detail
		if failure == nil || answerOrder(candidate, *failure) > 0 {
			failure = &candidate
		}
	}
	for _, report := range reports {
		answer.Evidence = append(answer.Evidence, report.ID)
		for _, summary := range report.Summaries {
			if NormalizeLabel(summary.Label) != label {
				continue
			}
			summary = summary.Canonical()
			if held, present := summaries[summary.Configuration]; present && held != summary {
				answer.Detail = "contradictory immutable completed summaries for " + label
				return answer
			}
			if failed(summary.Status) {
				keepFailure(report.Header, "target "+label+" concluded "+summary.Status)
			}
			summaries[summary.Configuration] = summary
		}
		for _, record := range report.Records {
			if NormalizeLabel(record.ID.Label) != label {
				continue
			}
			record = record.Canonical()
			if held, ok := raw[record.ID]; ok && !sameRecord(held, record) {
				answer.Detail = "contradictory immutable Bazel result identities for " + label
				return answer
			}
			raw[record.ID] = record
			key := gridKey{record.ID.Configuration.ID, record.ID.Run, record.ID.Shard}
			held, ok := effective[key]
			if !ok || record.ID.Attempt > held.record.ID.Attempt ||
				record.ID.Attempt == held.record.ID.Attempt && report.ID > held.source.ID {
				effective[key] = effectiveRecord{record: record, source: report.Header}
			}
		}
	}
	for _, final := range effective {
		if failed(final.record.Status) {
			keepFailure(final.source, "target "+label+" concluded "+final.record.Status)
		}
		// A failing copy of the named case fails wherever it is, repeated or not.
		if test != "" && slices.ContainsFunc(final.record.Cases, func(c Case) bool { return c.Name == test && c.Status == "fail" }) {
			keepFailure(final.source, fmt.Sprintf("target %s case %q failed", label, test))
		}
	}
	if failure != nil {
		failure.Evidence = answer.Evidence
		return *failure
	}
	if len(summaries) == 0 || len(effective) == 0 {
		return answer
	}
	for configuration, summary := range summaries {
		if summary.Status != "PASSED" && summary.Status != "FLAKY" {
			answer.Detail = "target " + label + " concluded " + summary.Status + ", which establishes no pass"
			return answer
		}
		if summary.Runs < 1 || summary.Shards < 1 || summary.Total < 1 ||
			summary.Runs > MaxRecords || summary.Shards > MaxRecords ||
			summary.Runs > MaxRecords/summary.Shards {
			return answer
		}
		count, finals := 0, 0
		for id := range raw {
			if id.Configuration.ID == configuration {
				count++
			}
		}
		for key := range effective {
			if key.configuration == configuration {
				if key.run < 1 || key.run > summary.Runs || key.shard < 1 || key.shard > summary.Shards {
					return answer
				}
				finals++
			}
		}
		if count != summary.Total || finals != summary.Runs*summary.Shards {
			return answer
		}
	}
	type runKey struct {
		configuration string
		run           int
	}
	// cases counts, for each configured run, the effective records' copies of the named case
	// across that run's shards, and the status of the last copy seen.
	type caseCopies struct {
		count  int
		status string
	}
	cases := map[runKey]caseCopies{}
	for key, final := range effective {
		record := final.record
		if _, ok := summaries[key.configuration]; !ok || record.Status != "PASSED" {
			return answer
		}
		if !slices.Contains(answer.Execution, record.Execution) {
			answer.Execution = append(answer.Execution, record.Execution)
		}
		if !knownExecution(record.Execution) {
			return answer
		}
		if external && record.Execution != "executed" {
			answer.Detail = "external target " + label + " has a reused effective result"
			return answer
		}
		if test != "" {
			run := runKey{key.configuration, key.run}
			copies := cases[run]
			for _, result := range record.Cases {
				if result.Name == test {
					copies.count++
					copies.status = result.Status
				}
			}
			cases[run] = copies
		}
	}
	// The grid above is complete, so every configured run is a key here. Exactly one shard of
	// each run gives the case's one terminal pass; the other shards may lack the case.
	for _, copies := range cases {
		if copies.count != 1 || copies.status != "pass" {
			answer.Detail = fmt.Sprintf("target %s has no unique terminal pass of case %q in every configured run", label, test)
			return answer
		}
	}
	slices.Sort(answer.Execution)
	answer.State = "pass"
	answer.Detail = "target " + label + " passed from " + strings.Join(answer.Execution, ", ")
	return answer
}

func answerFrom(header Header, label, test string) Answer {
	return Answer{State: "no_result", Target: label, Test: test, ReportID: header.ID,
		JobName: header.JobName, JobURL: header.JobURL, RunID: header.RunID,
		RunAttempt: header.RunAttempt, CheckRunID: header.CheckRunID}
}

// sameRecord is the one comparison of two observations of one immutable result identity, in
// their canonical spelling (Record.Canonical): validation and derivation both use it.
func sameRecord(a, b Record) bool {
	a, b = a.Canonical(), b.Canonical()
	return a.ID == b.ID && a.Status == b.Status && a.Execution == b.Execution &&
		slices.Equal(a.Tags, b.Tags) && slices.Equal(a.Cases, b.Cases)
}
