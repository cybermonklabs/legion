package citargets

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/junit"
)

const (
	xmlIndexFile  = "test-xml-index.json"
	xmlIndexLimit = 64 << 20
	reportLimit   = 64 << 20
	receiptKey    = "LEGION_PACKAGE_RECEIPT"
	eventsPerPoll = 4096
)

var reportBudget uint64 = 256 << 20

var errUnreadable = errors.New("the artifact's records cannot be read")

var failedStatus = []string{"FAILED", "TIMEOUT", "REMOTE_FAILURE", "FAILED_TO_BUILD", "FLAKY"}

var completeExits = []string{"SUCCESS", "TESTS_FAILED", "NO_TESTS_FOUND"}

var wholeSummaries = []string{"PASSED", "FAILED", "FLAKY"}

type labelID struct {
	Label string `json:"label"`
}

type idLabels struct {
	TargetConfigured *labelID `json:"targetConfigured"`
	TargetCompleted  *struct {
		Label  string `json:"label"`
		Aspect string `json:"aspect"`
	} `json:"targetCompleted"`
	TestResult        *labelID `json:"testResult"`
	TestSummary       *labelID `json:"testSummary"`
	ConfiguredLabel   *labelID `json:"configuredLabel"`
	UnconfiguredLabel *labelID `json:"unconfiguredLabel"`
}

type eventID struct {
	key uint64
	idLabels
}

func (id *eventID) UnmarshalJSON(raw []byte) error {
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return err
	}
	sum := fnv.New64a()
	_, _ = sum.Write(compact.Bytes())
	id.key = sum.Sum64()
	return json.Unmarshal(raw, &id.idLabels)
}

func (id idLabels) labels() []string {
	var labels []string
	for _, named := range []*labelID{id.TargetConfigured, id.TestResult, id.TestSummary, id.ConfiguredLabel, id.UnconfiguredLabel} {
		if named != nil {
			labels = append(labels, named.Label)
		}
	}
	if id.TargetCompleted != nil {
		labels = append(labels, id.TargetCompleted.Label)
	}
	return labels
}

type bepEvent struct {
	runner.BazelBEPFrame
	ID            eventID   `json:"id"`
	Children      []eventID `json:"children"`
	BuildMetadata *struct {
		Metadata map[string]string `json:"metadata"`
	} `json:"buildMetadata"`
	Completed *struct {
		Success bool `json:"success"`
	} `json:"completed"`
	Aborted *struct {
		Reason      string `json:"reason"`
		Description string `json:"description"`
	} `json:"aborted"`
	TestResult *struct {
		Status           string `json:"status"`
		CachedLocally    bool   `json:"cachedLocally"`
		TestActionOutput []struct {
			Name string `json:"name"`
			URI  string `json:"uri"`
		} `json:"testActionOutput"`
		ExecutionInfo struct {
			CachedRemotely bool `json:"cachedRemotely"`
		} `json:"executionInfo"`
	} `json:"testResult"`
	TestSummary *struct {
		OverallStatus string `json:"overallStatus"`
	} `json:"testSummary"`
}

type stream struct {
	command  string
	complete bool
	exit     string
	receipt  string
	unposted int
	labels   map[string]*labelFacts
}

type labelFacts struct {
	summary  string
	broke    bool
	aborted  string
	failed   bool
	cached   bool
	reports  []string
	unlinked bool
	indexGap string
	overRead bool
}

type caseFacts struct {
	passed, failed, skipped int
}

type parsedReport struct {
	cases []junit.Case
	err   error
}

// ReadArchive reads the outcome of each selector from a bazel-bep artifact of the ci job whose
// run and attempt receipt names, "<run>:<attempt>:none": its test stream (bep.json), which must
// carry that receipt in its build metadata and end with Bazel's lastMessage, and, for a selector
// that names a case, the test.xml files that test-xml-index.json ties to the target's test results
// in that stream. A record that cannot be read is an error that wraps errUnreadable; ctx ending
// stops the read with its error.
func ReadArchive(ctx context.Context, archive *zip.Reader, asked []Selector, receipt string) (map[Selector]Outcome, error) {
	answers := make(map[Selector]Outcome, len(asked))
	all := func(o Outcome) map[Selector]Outcome {
		for _, s := range asked {
			answers[s] = o
		}
		return answers
	}
	if !holds(archive, bepFile) {
		return all(Outcome{State: NoResult, Detail: "the artifact holds no test stream (" + bepFile + ")"}), nil
	}
	wanted := map[string]bool{}
	for _, s := range asked {
		wanted[s.Label] = true
	}
	var s stream
	if err := delivery.VisitArtifactEntry(archive, bepFile, bepMaxBytes, func(input io.Reader) error {
		var err error
		s, err = readStream(ctx, input, wanted)
		return err
	}); err != nil {
		return nil, err
	}
	switch {
	case s.command != "test":
		return all(Outcome{State: NoResult, Detail: fmt.Sprintf("its event file is the stream of bazel %s, which runs no test", s.command)}), nil
	case s.exit == "":
		return all(Outcome{State: NoResult, Detail: "its test stream has no finished event: Bazel did not end it"}), nil
	case !s.complete:
		return all(Outcome{State: NoResult, Detail: "its test stream stops after Bazel's finished event, before the lastMessage that ends it: it was cut off"}), nil
	case s.receipt != receipt:
		return all(Outcome{State: NoResult, Detail: fmt.Sprintf("its test stream is of the ci job run and attempt %q, not %q", s.receipt, receipt)}), nil
	case s.unposted > 0:
		return all(Outcome{State: NoResult, Detail: fmt.Sprintf("its test stream announces %d events it never posts, so it is not whole", s.unposted)}), nil
	}
	cases := map[string]map[string]*caseFacts{}
	for _, sel := range asked {
		if sel.Case == "" || s.labels[sel.Label] == nil {
			continue
		}
		if cases[sel.Label] == nil {
			cases[sel.Label] = map[string]*caseFacts{}
		}
		cases[sel.Label][sel.Case] = &caseFacts{}
	}
	if len(cases) > 0 {
		if err := readReports(ctx, archive, s, cases); err != nil {
			return nil, err
		}
	}
	for _, sel := range asked {
		answers[sel] = s.outcome(sel, cases[sel.Label][sel.Case])
	}
	return answers, nil
}

func readReports(ctx context.Context, archive *zip.Reader, s stream, cases map[string]map[string]*caseFacts) error {
	index, indexGap := readIndex(archive)
	parsed := map[string]parsedReport{}
	var held uint64
	for _, label := range slices.Sorted(maps.Keys(cases)) {
		named, facts := cases[label], s.labels[label]
		if indexGap != "" {
			facts.indexGap = indexGap
			continue
		}
		var paths []string
		var need uint64
		for _, uri := range facts.reports {
			path, indexed := index[uri]
			entry := entryOf(archive, path)
			switch {
			case !indexed || entry == nil:
				facts.unlinked = true
			case !slices.Contains(paths, path):
				paths = append(paths, path)
				need += entry.UncompressedSize64
			}
		}
		if need > reportBudget {
			facts.overRead = true
			continue
		}
		if held+need > reportBudget {
			clear(parsed)
			held = 0
		}
		for _, path := range paths {
			report, read := parsed[path]
			if !read {
				if err := ctx.Err(); err != nil {
					return err
				}
				report = readReport(archive, path)
				parsed[path] = report
				held += entryOf(archive, path).UncompressedSize64
			}
			if report.err != nil {
				facts.unlinked = true
				continue
			}
			for _, c := range report.cases {
				for _, facts := range caseMatches(named, c) {
					switch {
					case c.Status == "FAILED" || c.Retried:
						facts.failed++
					case c.Status == "SKIPPED":
						facts.skipped++
					default:
						facts.passed++
					}
				}
			}
		}
	}
	return nil
}

func readIndex(archive *zip.Reader) (map[string]string, string) {
	if !holds(archive, xmlIndexFile) {
		return nil, "the artifact holds no " + xmlIndexFile
	}
	var index map[string]string
	if err := delivery.VisitArtifactEntry(archive, xmlIndexFile, xmlIndexLimit, func(input io.Reader) error {
		decoder := json.NewDecoder(input)
		if err := decoder.Decode(&index); err != nil {
			return err
		}
		if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
			return errors.New("it holds more than one JSON value")
		}
		return nil
	}); err != nil {
		return nil, fmt.Sprintf("its %s cannot be read: %v", xmlIndexFile, err)
	}
	return index, ""
}

func readReport(archive *zip.Reader, path string) parsedReport {
	var report parsedReport
	report.err = delivery.VisitArtifactEntry(archive, path, reportLimit, func(input io.Reader) error {
		raw, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		report.cases, err = junit.Parse(raw)
		return err
	})
	return report
}

func caseMatches(named map[string]*caseFacts, c junit.Case) []*caseFacts {
	var matched []*caseFacts
	for _, asked := range []string{c.Name, c.Class + "." + c.Name} {
		if facts := named[asked]; facts != nil && !slices.Contains(matched, facts) {
			matched = append(matched, facts)
		}
	}
	return matched
}

func (s stream) outcome(sel Selector, c *caseFacts) Outcome {
	facts := s.labels[sel.Label]
	if facts == nil {
		if slices.Contains(completeExits, s.exit) {
			return Outcome{State: NotRun, Detail: fmt.Sprintf("its whole test stream, which Bazel ended with %s, names no event of %s: the run did not select it", s.exit, sel.Label)}
		}
		return Outcome{State: NoResult, Detail: fmt.Sprintf("its test stream ended with %s and names no event of %s, so it may have stopped before %s", s.exit, sel.Label, sel.Label)}
	}
	targetFailed := facts.broke || facts.failed || slices.Contains(failedStatus, facts.summary)
	if sel.Case == "" {
		switch {
		case facts.broke:
			return Outcome{State: Failed, Detail: fmt.Sprintf("%s did not build", sel.Label)}
		case targetFailed:
			return Outcome{State: Failed, Detail: fmt.Sprintf("the test of %s ended %s", sel.Label, strings.ToLower(cmpStatus(facts.summary, "with a failed attempt")))}
		case facts.aborted != "":
			return Outcome{State: NoResult, Detail: fmt.Sprintf("Bazel aborted %s (%s)", sel.Label, facts.aborted)}
		case facts.summary == "PASSED":
			return Outcome{State: Passed, Detail: fmt.Sprintf("the test of %s passed%s", sel.Label, facts.cachedNote())}
		}
		return Outcome{State: NoResult, Detail: fmt.Sprintf("the stream names %s but holds no passing summary of its test (%s)", sel.Label, cmpStatus(facts.summary, "none"))}
	}
	switch {
	case c != nil && c.failed > 0:
		return Outcome{State: Failed, Detail: fmt.Sprintf("case %s of %s failed", sel.Case, sel.Label)}
	case facts.broke || facts.summary == "FAILED_TO_BUILD":
		return Outcome{State: Failed, Detail: fmt.Sprintf("%s did not build, so case %s did not run", sel.Label, sel.Case)}
	case facts.aborted != "":
		return Outcome{State: NoResult, Detail: fmt.Sprintf("Bazel aborted %s (%s), so its reports may not hold case %s whole", sel.Label, facts.aborted, sel.Case)}
	case !slices.Contains(wholeSummaries, facts.summary):
		return Outcome{State: NoResult, Detail: fmt.Sprintf("the stream holds no whole outcome of %s (its summary is %s), so its reports may not hold case %s whole", sel.Label, cmpStatus(facts.summary, "missing"), sel.Case)}
	case facts.indexGap != "":
		return Outcome{State: NoResult, Detail: fmt.Sprintf("%s, so it reports nothing of case %s", facts.indexGap, sel.Case)}
	case facts.overRead:
		return Outcome{State: NoResult, Detail: fmt.Sprintf("the test.xml files of %s hold more than %d bytes, more than Dispatch reads of one target, so it reports nothing of case %s", sel.Label, reportBudget, sel.Case)}
	case facts.unlinked || len(facts.reports) == 0:
		return Outcome{State: NoResult, Detail: fmt.Sprintf("the artifact holds no readable test.xml of each test result of %s, so it reports nothing whole of case %s", sel.Label, sel.Case)}
	case c != nil && c.skipped > 0:
		return Outcome{State: NoResult, Detail: fmt.Sprintf("case %s of %s was skipped in a report", sel.Case, sel.Label)}
	case c != nil && c.passed > 0:
		return Outcome{State: Passed, Detail: fmt.Sprintf("case %s of %s passed%s", sel.Case, sel.Label, facts.cachedNote())}
	}
	return Outcome{State: NoResult, Detail: fmt.Sprintf("the test.xml files of %s report no case %s", sel.Label, sel.Case)}
}

func (f *labelFacts) cachedNote() string {
	if !f.cached {
		return ""
	}
	return ", a result Bazel took from its cache, whose key covers the test's inputs at this commit"
}

func cmpStatus(status, none string) string {
	if status == "" {
		return none
	}
	return status
}

func holds(archive *zip.Reader, name string) bool {
	return entryOf(archive, name) != nil
}

func entryOf(archive *zip.Reader, name string) *zip.File {
	if name == "" {
		return nil
	}
	for _, f := range archive.File {
		if f.Name == name {
			return f
		}
	}
	return nil
}

func canonicalLabel(label string) string {
	if strings.HasPrefix(label, "@@//") {
		return label[2:]
	}
	return label
}

func readStream(ctx context.Context, input io.Reader, wanted map[string]bool) (stream, error) {
	s := stream{labels: map[string]*labelFacts{}}
	facts := func(label string) *labelFacts {
		label = canonicalLabel(label)
		if label == "" || !wanted[label] {
			return nil
		}
		if s.labels[label] == nil {
			s.labels[label] = &labelFacts{}
		}
		return s.labels[label]
	}
	events := 0
	posted, pending := map[uint64]bool{}, map[uint64]bool{}
	invocation, err := runner.ScanBazelBEP[bepEvent](input, func(event *bepEvent) error {
		if events++; events%eventsPerPoll == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if event.Finished != nil && event.Finished.ExitCode != nil {
			s.exit = event.Finished.ExitCode.Name
		}
		if event.BuildMetadata != nil {
			s.receipt = event.BuildMetadata.Metadata[receiptKey]
		}
		id := event.ID
		posted[id.key] = true
		delete(pending, id.key)
		for _, child := range event.Children {
			if !posted[child.key] {
				pending[child.key] = true
			}
			for _, label := range child.labels() {
				facts(label)
			}
		}
		for _, label := range id.labels() {
			facts(label)
		}
		if id.TargetCompleted != nil {
			if f := facts(id.TargetCompleted.Label); f != nil && id.TargetCompleted.Aspect == "" && event.Completed != nil && !event.Completed.Success {
				f.broke = true
			}
		}
		var f *labelFacts
		switch {
		case id.TestSummary != nil:
			f = facts(id.TestSummary.Label)
		case id.TestResult != nil:
			f = facts(id.TestResult.Label)
		case id.TargetCompleted != nil:
			f = facts(id.TargetCompleted.Label)
		case id.TargetConfigured != nil:
			f = facts(id.TargetConfigured.Label)
		case id.ConfiguredLabel != nil:
			f = facts(id.ConfiguredLabel.Label)
		case id.UnconfiguredLabel != nil:
			f = facts(id.UnconfiguredLabel.Label)
		}
		if f == nil {
			return nil
		}
		if event.Aborted != nil {
			f.aborted = strings.TrimSpace(event.Aborted.Reason + " " + event.Aborted.Description)
		}
		if event.TestSummary != nil {
			f.summary = event.TestSummary.OverallStatus
		}
		if event.TestResult != nil {
			if slices.Contains(failedStatus, event.TestResult.Status) {
				f.failed = true
			}
			f.cached = f.cached || event.TestResult.CachedLocally || event.TestResult.ExecutionInfo.CachedRemotely
			report := ""
			for _, output := range event.TestResult.TestActionOutput {
				if output.Name == "test.xml" {
					report = output.URI
				}
			}
			if report == "" {
				f.unlinked = true
			} else {
				f.reports = append(f.reports, report)
			}
		}
		return nil
	})
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
		return stream{}, err
	}
	if err != nil {
		return stream{}, fmt.Errorf("%w: %s: %w", errUnreadable, bepFile, err)
	}
	if invocation.Command == "" {
		return stream{}, fmt.Errorf("%w: %s starts no invocation", errUnreadable, bepFile)
	}
	s.command, s.complete, s.unposted = invocation.Command, invocation.Complete, len(pending)
	return s, nil
}
