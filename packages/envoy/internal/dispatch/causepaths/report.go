package causepaths

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// The verdicts of a Report.
const (
	// Pass is a fully covered span in which no transaction of an R1 path or a moved lock wait is
	// confirmed open past 5 s or left unresolved across it, of a release that holds the merge,
	// in the first qualifying hour.
	Pass = "pass"
	// Fail is a span in which such a transaction is confirmed open past 5 s.
	Fail = "fail"
	// Pending is a load with no qualifying hour yet.
	Pending = "pending"
	// Incomplete is any other span: one whose evidence does not prove it.
	Incomplete = "incomplete"
)

// ReaderRun is one run of the transaction log's reader, `envoy-dispatch long-transactions`, as the
// judge ran it: its arguments, its exit status and its verdict.
type ReaderRun struct {
	Command []string       `json:"command"`
	Exit    int            `json:"exit"`
	Verdict longtx.Verdict `json:"verdict"`
}

// Release is the serving release's commit as /healthz answers it, and whether it holds the merge.
type Release struct {
	Commit     string `json:"commit"`
	Merge      string `json:"merge"`
	HoldsMerge bool   `json:"holds_merge"`
	// Error is why the judge could not tell, "" where it could.
	Error string `json:"error,omitempty"`
}

// ReadHealthz answers the commit a /healthz body names, "" where it names none.
func ReadHealthz(body []byte) (string, error) {
	var health struct {
		Commit *string `json:"commit"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		return "", fmt.Errorf("the /healthz body is not JSON: %w", err)
	}
	if health.Commit == nil {
		return "", nil
	}
	return *health.Commit, nil
}

// Input is everything a Report judges.
type Input struct {
	From, To  time.Time
	Reader    ReaderRun
	Processes Enumeration
	// Local is a reading of a local stack: there is no release, load or Query Insights to judge,
	// and the report says so.
	Local    bool
	Release  Release
	Load     Load
	Insights Insights
	// HourRate is the access log's rate over [From, To) in the logs the reader read.
	HourRate Rate
}

// Transaction is one long transaction the reader confirmed, with the path it is classified by.
type Transaction struct {
	longtx.Transaction
	Class Classification `json:"class"`
}

// Coverage is one coverage record the reader holds, with the path it is classified by.
type Coverage struct {
	longtx.Line
	Class Classification `json:"class"`
}

// PathRecords is the long transactions of one path of the table.
type PathRecords struct {
	ID           string        `json:"id"`
	Title        string        `json:"title"`
	Role         Role          `json:"role"`
	Count        int           `json:"count"`
	LongestAgeMs int64         `json:"longest_age_ms"`
	Transactions []Transaction `json:"transactions"`
}

// CensusPath is one code path of the census: every long transaction whose record names it.
type CensusPath struct {
	Path         string `json:"path"`
	Class        string `json:"class"`
	Count        int    `json:"count"`
	LongestAgeMs int64  `json:"longest_age_ms"`
}

// CensusReading is what the issues under the check are filed from: every census path with a
// confirmed long transaction in the span, and every Query Insights family with calls over 4 s.
type CensusReading struct {
	Paths []CensusPath `json:"paths"`
	// Families is Query Insights' reading, nil for a local reading.
	Families []Family `json:"families"`
	// InsightsRead is whether Query Insights was read.
	InsightsRead bool `json:"insights_read"`
}

// ProcessRecord is one process's coverage of the span: what the enumeration found of it and what
// the reader read of its lifecycle.
type ProcessRecord struct {
	Source string `json:"source"`
	// Enumerated is whether the enumeration listed it; a process the reader alone read is one
	// the logs hold that rollout evidence and the lines in the span did not name.
	Enumerated bool     `json:"enumerated"`
	Evidence   []string `json:"evidence"`
	// Coverage is each lifecycle of it the reader read, one per process id.
	Coverage []longtx.ProcessCoverage `json:"coverage"`
	Gaps     []longtx.Gap             `json:"gaps"`
}

// Report is the judge's reading of the production check over one span, every record the check asks
// to record, and its verdict.
type Report struct {
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Local   bool      `json:"local"`
	Verdict string    `json:"verdict"`
	// Reasons says why the verdict is not a pass: each failing transaction, each gap in the
	// evidence.
	Reasons []string `json:"reasons"`
	// Release is the serving commit, nil for a local reading.
	Release *Release `json:"release"`
	// Load is the choice of the hour, nil for a local reading; HourRate the hour's own rate in
	// the logs the reader read.
	Load     *Load `json:"load"`
	HourRate Rate  `json:"hour_rate"`
	// Processes is the coverage of every process.
	Processes []ProcessRecord `json:"processes"`
	// ByPath is the long transactions by the table's path, every path with one.
	ByPath []PathRecords `json:"by_path"`
	// CoverageFailures is each coverage record of the span, and Acknowledgements the count of
	// covered records, the normal acknowledgements, apart from them.
	CoverageFailures []Coverage    `json:"coverage_failures"`
	Acknowledgements int           `json:"acknowledgements"`
	Gaps             []longtx.Gap  `json:"gaps"`
	Census           CensusReading `json:"census"`
	Reader           ReaderRun     `json:"reader"`
}

// longestAge is the longest the transaction is proven open: its largest supported age, or the
// least length its end record proves.
func longestAge(tx longtx.Transaction) int64 {
	return max(tx.AgeMs, tx.LengthMinMs)
}

// Build judges in. Its verdict is Fail where a transaction of an R1 path or a moved lock wait is
// confirmed long; else Pending where the load has no qualifying hour yet; else Incomplete where
// the evidence leaves anything unproven: a gap in the reader's coverage, a coverage record (a late
// or failed observation, an end straddling 5 s), a reader that judged another span, no process
// enumerated, a release that does not hold the merge, a load whose chosen hour is not the span or
// whose rate in the reader's logs is below the baseline's; else Pass. A census path's long
// transaction fails nothing.
func Build(in Input) Report {
	verdict := in.Reader.Verdict
	report := Report{
		From: in.From, To: in.To, Local: in.Local, HourRate: in.HourRate, Reasons: []string{},
		Acknowledgements: verdict.Acknowledgements, Gaps: nonNil(verdict.Gaps), Reader: in.Reader,
		CoverageFailures: []Coverage{}, ByPath: []PathRecords{},
		Census: CensusReading{Paths: []CensusPath{}, InsightsRead: !in.Local},
	}
	var failing, incomplete []string
	byPath := map[string]*PathRecords{}
	census := map[string]*CensusPath{}
	var censusOrder []string
	for _, tx := range verdict.Transactions {
		class := Classify(tx.Path)
		records, ok := byPath[class.ID]
		if !ok {
			records = &PathRecords{ID: class.ID, Title: class.Title, Role: class.Role, Transactions: []Transaction{}}
			byPath[class.ID] = records
		}
		records.Count++
		records.LongestAgeMs = max(records.LongestAgeMs, longestAge(tx))
		records.Transactions = append(records.Transactions, Transaction{Transaction: tx, Class: class})
		switch class.Role {
		case R1, MovedWait:
			failing = append(failing, fmt.Sprintf("%s %s tx=%s, at least %d ms open: %s %s (%s)", tx.Source, tx.Process, tx.Tx, longestAge(tx), class.Role, class.ID, class.Frame))
		default:
			entry, ok := census[tx.Path]
			if !ok {
				entry = &CensusPath{Path: tx.Path, Class: class.ID}
				census[tx.Path] = entry
				censusOrder = append(censusOrder, tx.Path)
			}
			entry.Count++
			entry.LongestAgeMs = max(entry.LongestAgeMs, longestAge(tx))
		}
	}
	for _, def := range Paths() {
		if records, ok := byPath[def.ID]; ok {
			report.ByPath = append(report.ByPath, *records)
		}
	}
	if records, ok := byPath[Held().ID]; ok {
		report.ByPath = append(report.ByPath, *records)
	}
	for _, path := range censusOrder {
		report.Census.Paths = append(report.Census.Paths, *census[path])
	}
	slices.SortStableFunc(report.Census.Paths, func(a, b CensusPath) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(b.LongestAgeMs, a.LongestAgeMs))
	})
	for _, line := range verdict.Coverage {
		class := Classify(line.Path)
		report.CoverageFailures = append(report.CoverageFailures, Coverage{Line: line, Class: class})
		incomplete = append(incomplete, fmt.Sprintf("coverage record %s %s at %s: %s, %s %s tx=%s", line.Source, line.Process, longtx.Stamp(line.Time), line.Reason, class.Role, class.ID, line.Tx))
	}
	for _, gap := range verdict.Gaps {
		incomplete = append(incomplete, fmt.Sprintf("gap %s %s %s to %s: %s", gap.Source, gap.Process, longtx.Stamp(gap.From), longtx.Stamp(gap.To), gap.Reason))
	}
	if !verdict.From.Equal(in.From) || !verdict.To.Equal(in.To) {
		incomplete = append(incomplete, fmt.Sprintf("the reader judged %s to %s, not %s to %s", longtx.Stamp(verdict.From), longtx.Stamp(verdict.To), longtx.Stamp(in.From), longtx.Stamp(in.To)))
	}
	if (in.Reader.Exit == 0) != verdict.Pass {
		incomplete = append(incomplete, fmt.Sprintf("the reader exited %d on a verdict of pass %t", in.Reader.Exit, verdict.Pass))
	}
	if len(in.Processes.Processes) == 0 {
		incomplete = append(incomplete, "rollout and lifecycle evidence name no serving process")
	}
	report.Processes = processRecords(in.Processes, verdict)
	pending := false
	if !in.Local {
		release := in.Release
		report.Release = &release
		switch {
		case release.Error != "":
			incomplete = append(incomplete, "the serving release's commit: "+release.Error)
		case !release.HoldsMerge:
			incomplete = append(incomplete, fmt.Sprintf("the serving commit %q does not hold the merge %s", release.Commit, release.Merge))
		}
		load := in.Load
		report.Load = &load
		hour, chosen := load.ChosenHour()
		switch {
		case load.Status == LoadPending || load.Status == LoadMore:
			pending = true
			incomplete = append(incomplete, fmt.Sprintf("no qualifying hour after the roll at %s (%s)", longtx.Stamp(load.Roll), load.Status))
		case load.Status != LoadQualified || !chosen:
			incomplete = append(incomplete, fmt.Sprintf("the load names no qualifying hour (%q)", load.Status))
		case !hour.Rate.From.Equal(in.From) || !hour.Rate.To.Equal(in.To):
			incomplete = append(incomplete, fmt.Sprintf("the qualifying hour is %s to %s, not the span judged", longtx.Stamp(hour.Rate.From), longtx.Stamp(hour.Rate.To)))
		case in.HourRate.PerSecond < load.Baseline.PerSecond:
			incomplete = append(incomplete, fmt.Sprintf("the span's logs hold %.3f requests per second, below the baseline's %.3f", in.HourRate.PerSecond, load.Baseline.PerSecond))
		}
		report.Census.Families = nonNil(in.Insights.Families)
	}
	report.Reasons = append(append(report.Reasons, failing...), incomplete...)
	switch {
	case len(failing) > 0:
		report.Verdict = Fail
	case pending:
		report.Verdict = Pending
	case len(incomplete) > 0:
		report.Verdict = Incomplete
	default:
		report.Verdict = Pass
	}
	return report
}

// processRecords joins each enumerated process with the reader's coverage of it, and adds each
// process the reader read that the enumeration did not list.
func processRecords(enumeration Enumeration, verdict longtx.Verdict) []ProcessRecord {
	records := []ProcessRecord{}
	index := map[string]int{}
	of := func(source string) *ProcessRecord {
		i, ok := index[source]
		if !ok {
			i = len(records)
			index[source] = i
			records = append(records, ProcessRecord{Source: source, Evidence: []string{}, Coverage: []longtx.ProcessCoverage{}, Gaps: []longtx.Gap{}})
		}
		return &records[i]
	}
	for _, process := range enumeration.Processes {
		record := of(process.Source)
		record.Enumerated = true
		record.Evidence = append(record.Evidence, process.Evidence...)
	}
	for _, coverage := range verdict.Processes {
		record := of(coverage.Source)
		record.Coverage = append(record.Coverage, coverage)
	}
	for _, gap := range verdict.Gaps {
		if gap.Source != "" {
			record := of(gap.Source)
			record.Gaps = append(record.Gaps, gap)
		}
	}
	return records
}

func nonNil[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}
