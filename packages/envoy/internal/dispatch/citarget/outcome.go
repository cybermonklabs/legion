// Package citarget derives Verification checks from immutable Bazel observations.
// It never uses a CI job's conclusion as the outcome of a target or a case.
package citarget

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// MaxBaseLinks is deliberately conservative: twice the measured 1,997-commit
// main-history envelope is 3,994. The six available daily full runs did not yet
// cover fourteen days. A missing terminal pass at this bound proves nothing.
const MaxBaseLinks = 4096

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

// Header contains verified run facts. None of these fields is caller authority.
type Header struct {
	ID             string `json:"id"`
	Repository     string `json:"repository"`
	Commit         string `json:"commit"`
	TestedTree     string `json:"tested_tree"`
	Job            string `json:"job"`
	JobName        string `json:"job_name"`
	JobURL         string `json:"job_url,omitempty"`
	Unit           string `json:"unit"`
	Configuration  string `json:"configuration"`
	Invocation     string `json:"invocation"`
	RunID          int64  `json:"run_id"`
	RunAttempt     int64  `json:"run_attempt"`
	CheckRunID     int64  `json:"check_run_id"`
	EventName      string `json:"event_name"`
	Ref            string `json:"ref"`
	ComparisonHead string `json:"comparison_head,omitempty"`
	JobWorkflow    string `json:"job_workflow"`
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
type Selection struct {
	Repository    string           `json:"repository"`
	Commit        string           `json:"commit"`
	Base          string           `json:"base"`
	Configuration string           `json:"configuration"`
	Targets       []SelectedTarget `json:"targets"`
}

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
type headData struct {
	groups     map[groupKey][]Report
	selections []Selection
}

// Derive reads one in-memory snapshot, loaded by the store in a batched query.
// Attempt precedence is deliberately not report-arrival order and not a Bazel
// retry number. The latter is folded separately for each configured run/shard.
func Derive(reports []Report, selections []Selection, repository, commit, label, test, configuration string) Answer {
	label = NormalizeLabel(label)
	configuration = ConfigurationKey(configuration)
	heads := map[string]*headData{}
	head := func(commit string) *headData {
		if heads[commit] == nil {
			heads[commit] = &headData{groups: map[groupKey][]Report{}}
		}
		return heads[commit]
	}
	for _, report := range reports {
		if !strings.EqualFold(report.Repository, repository) || !hasTarget(report, label) {
			continue
		}
		key := groupKey{report.Job, report.Unit, report.Configuration}
		groups := head(report.Commit).groups
		held := groups[key]
		if len(held) == 0 || attemptOrder(report.Header, held[0].Header) > 0 {
			groups[key] = []Report{report}
		} else if attemptOrder(report.Header, held[0].Header) == 0 {
			groups[key] = append(held, report)
		}
	}
	for _, selection := range selections {
		if strings.EqualFold(selection.Repository, repository) {
			head(selection.Commit).selections = append(head(selection.Commit).selections, selection)
		}
	}
	answer := Answer{State: "no_result", Target: label, Test: test}
	seen := map[string]bool{}
	current, external := commit, false
	for links := 0; ; links++ {
		if seen[current] {
			answer.Detail = "selection base cycle at " + current
			return answer
		}
		seen[current] = true
		data := heads[current]
		if data == nil {
			answer.Detail = "no report or explicit nonselection at " + current
			return answer
		}
		for _, group := range data.groups {
			for _, report := range group {
				for _, record := range report.Records {
					if NormalizeLabel(record.ID.Label) == label && slices.Contains(record.Tags, "external") {
						external = true
					}
				}
			}
		}
		var bases []string
		selected := false
		for _, selection := range data.selections {
			for _, target := range selection.Targets {
				if NormalizeLabel(target.Label) != label {
					continue
				}
				external = external || slices.Contains(target.Tags, "external")
				if configuration != "" && selection.Configuration != configuration {
					continue
				}
				if target.Selected {
					selected = true
				} else if !slices.Contains(bases, selection.Base) {
					bases = append(bases, selection.Base)
				}
			}
		}
		var passes, failures []Answer
		var absent []string
		for key, group := range data.groups {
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
			return result
		}
		if len(absent) > 0 {
			slices.Sort(absent)
			answer.Detail = absent[0]
			return answer
		}
		if selected {
			answer.Detail = "selected target has no report at " + current
			return answer
		}
		if len(bases) != 1 {
			answer.Detail = "no explicit nonselection at " + current
			if len(bases) > 1 {
				answer.Detail = "conflicting selection bases at " + current
			}
			return answer
		}
		if links == MaxBaseLinks {
			answer.Detail = fmt.Sprintf("no terminal pass within the %d-link selection base bound", MaxBaseLinks)
			return answer
		}
		if answer.Base == "" {
			answer.Base = bases[0]
		}
		current = bases[0]
	}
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
func attemptOrder(a, b Header) int {
	if n := cmp.Compare(a.RunAttempt, b.RunAttempt); n != 0 {
		return n
	}
	return cmp.Compare(a.CheckRunID, b.CheckRunID)
}
func answerOrder(a, b Answer) int {
	if n := cmp.Compare(a.RunAttempt, b.RunAttempt); n != 0 {
		return n
	}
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
	for _, invocation := range byInvocation {
		answer := invocationOutcome(invocation, label, test, external)
		evidence = append(evidence, answer.Evidence...)
		for _, kind := range answer.Execution {
			if !slices.Contains(kinds, kind) {
				kinds = append(kinds, kind)
			}
		}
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
		if chosen == nil || rank(answer.State) > rank(chosen.State) ||
			rank(answer.State) == rank(chosen.State) && answerOrder(answer, *chosen) > 0 {
			copy := answer
			chosen = &copy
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
	newest := reports[0].Header
	for _, report := range reports {
		if report.ID > newest.ID {
			newest = report.Header
		}
	}
	answer := answerFrom(newest, label, test)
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
	keepFailure := func(header Header, status string) {
		candidate := answerFrom(header, label, test)
		candidate.State, candidate.Detail = "fail", "target "+label+" concluded "+status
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
			if held, present := summaries[summary.Configuration]; present && held != summary {
				answer.Detail = "contradictory immutable completed summaries for " + label
				return answer
			}
			if failed(summary.Status) {
				keepFailure(report.Header, summary.Status)
			}
			summaries[summary.Configuration] = summary
		}
		for _, record := range report.Records {
			if NormalizeLabel(record.ID.Label) != label {
				continue
			}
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
			keepFailure(final.source, final.record.Status)
		}
		if test != "" {
			matches, status := 0, ""
			for _, result := range final.record.Cases {
				if result.Name == test {
					matches++
					status = result.Status
				}
			}
			if matches == 1 && status == "fail" {
				candidate := answerFrom(final.source, label, test)
				candidate.State, candidate.Detail = "fail", fmt.Sprintf("target %s case %q failed", label, test)
				if failure == nil || answerOrder(candidate, *failure) > 0 {
					failure = &candidate
				}
			}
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
	for key, final := range effective {
		record := final.record
		if _, ok := summaries[key.configuration]; !ok || record.Status != "PASSED" {
			return answer
		}
		if !slices.Contains(answer.Execution, record.Execution) {
			answer.Execution = append(answer.Execution, record.Execution)
		}
		if record.Execution != "executed" && record.Execution != "reused-local" && record.Execution != "reused-remote" {
			return answer
		}
		if external && record.Execution != "executed" {
			answer.Detail = "external target " + label + " has a reused effective result"
			return answer
		}
		if test != "" {
			matches, status := 0, ""
			for _, result := range record.Cases {
				if result.Name == test {
					matches++
					status = result.Status
				}
			}
			if matches != 1 || status != "pass" {
				answer.Detail = fmt.Sprintf("target %s has no unique terminal pass of case %q", label, test)
				return answer
			}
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

func sameRecord(a, b Record) bool {
	return a.ID == b.ID && a.Status == b.Status && a.Execution == b.Execution &&
		slices.Equal(a.Tags, b.Tags) && slices.Equal(a.Cases, b.Cases)
}
