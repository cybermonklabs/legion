package main

import (
	"bufio"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// loadgen issue-reads-report is the issue-read run's report (dispatch://INFRA-7290, plan task 6
// step 4). It reads one step directory: the stack's dispatch.log, the driver's
// issue-reads-driver.json and meta.json, and the workload, targets.json and forms.json the driver
// sent (copies in the step directory, or -workload, -targets, -forms). It judges every request
// line of the driver's user agents (P5: loadgen-issue-reads/<variant>) inside the window by the
// server's own time, elapsed_ms, and writes issue-reads-report.json and ISSUE-READS.md beside them.
//
// Its rows, each with its count, its p50, p95 and p99 by nearest rank (⌈p/100 × n⌉), its 5xx count
// and its largest wire bytes (the lines' bytes field, gzip where the client asked). Only the rows
// c-limits names are judged, with no minimum count of requests:
//   - each route as the access log names it, all its lines: p95 at most 300 ms, p99 at most
//     1,000 ms, and its 5xx at most 1 in 1,000 of its requests (R1), but legacyProjectList, whose
//     route, variant and form rows are reported and judged only within its family, the Documents
//     family;
//   - the Documents family (documentsFamilyRoutes), all the lines of its routes, downloads among
//     them, at the same limits, with each of its routes' count of lines;
//   - each issue of the cohort, R1's 20 largest issues and each dimension's largest: the p99 of its
//     v1 issue reads and of all its reads at most 1,000 ms (P2);
//   - the boot read's variant, at p95 300 ms and p99 50 ms (R3, check c-boot-read).
//
// These rows are printed as figures and judged on no limit: each other variant, its lines but its
// downloads; on the head's lines, which name the form each read was read in (read_shape), each form
// of a variant read in more than one; and the downloads (a version read in its download=true form,
// and every version of a file or an image; the copy's file store is a local S3-compatible server in
// the Job's pod, dispatch://INFRA-7290/comment/929d3773-10d8-4a7b-b42a-ecbd5970eaa4).
//
// The run itself is judged too: every status below 500 other than a variant's expected one fails;
// each variant whose query is fixed is held to the read_shape its query reads as (the boot read's
// exclude=artifacts alone); an achieved rate more than 5% under the offered one fails, as does a
// sent request with no access line, and a variant with a rate that received no request.
//
// The v1 issue read's lines are judged three times, each at the route's limits: as the route, and
// in each part the driver splits them into (partShares), the reads at the present, which read the
// issue's backlink count, and the reads at a cut, which read none. A part with no read fails, and
// each cohort issue's reads of a part are held to p99 1,000 ms on their own. The head's lines name
// where each count came from (count_source), whose rows are figures.
//
// Each judged row says how many reads it rests on and what their lines name: the route, the form
// (read_shape), the part and the count_source (readSplit). A judged row with no read is held to no
// limit: it is none planned, and passes, where the driver's plan had no request of it come due in
// the window, and otherwise it is no reading, and fails.
//
// At a head that carries the backlink count, the step's log also says what the count's fill did
// (reportFill): the definition the process holds, the passes its fill runs at once and the time
// that definition's fill ended. With -fill the step is the fill window, from the server's start
// with no stored counts until the fill ended: its lines are judged as every window's, the report
// gives the passes and the time the fill ended, and the fill verdict fails where that end does not
// lie inside the window. The fill window's length is the fill's, which no run chooses, so it fails
// no variant that its rate expected less than one request of in it; that verdict passes and still
// gives the expected requests. It also gives when the window's first request began and, for each of
// the cohort's issues, when its count was stored and how many reads began before that. Without
// -fill, a step whose log holds the fill's end is a window after the fill, and the fill verdict
// fails where that window started before the fill ended.
//
// The exit status is non-zero on any limit missed.

// The limits the report holds the run to.
const (
	limitP95Ms      = 300
	limitP99Ms      = 1000
	limitBootP99Ms  = 50
	limit5xxPer1000 = 1
	limitRateShort  = 0.05
	bootVariant     = "v2-boot-read"
	v1IssueVariant  = "v1-issue-read"
)

// legacyProjectList is the one route the report judges otherwise: R1 judges the legacy list that
// answers every document of a project with every version only with its family, since no change
// meets 300 ms alone while its answer stays complete. Its route row, and the rows of its variants
// and of their forms, give its count, p50, p95, p99, 5xx count and largest wire bytes and carry no
// p95, p99 or 5xx verdict of their own, since its lines are judged only on the Documents family's
// row. Its status, rate, lines and read_shape verdicts stay.
const legacyProjectList = "GET /api/v1/projects/{key}/artifacts"

// documentsFamily is the family row's name, and documentsSubject the subject of its verdicts.
const (
	documentsFamily  = "Documents"
	documentsSubject = "family " + documentsFamily
)

// judgedWithOf is the subject whose verdicts judge a route's lines in the stead of its own rows:
// documentsSubject for legacyProjectList, "" for every other route.
func judgedWithOf(route string) string {
	if route == legacyProjectList {
		return documentsSubject
	}
	return ""
}

// documentsFamilyRoutes are the routes of the baseline's Documents family that the workload drives:
// each route of an artifact read, which among R1's reads (issueReadVariants) is each route whose
// pattern holds /artifacts, the issue, project and session document lists, rows, versions and text
// reads in v1 and v2 and the reads by artifact id. No source records the baseline's own classifier
// of the family, so the set is this run's reading of it, and the family's row names each of its
// routes with its count of lines, so that another run can read the same set or say where it
// differs.
func documentsFamilyRoutes(w issueReadsWorkload) map[string]bool {
	family := map[string]bool{}
	for _, v := range w.Variants {
		if strings.Contains(v.Route, "/artifacts") {
			family["GET "+v.Route] = true
		}
	}
	return family
}

// fileStoreNote is the report's sentence on the downloads' times (the architect's decision on the
// copy's bytes).
const fileStoreNote = "The copy's file store is a local S3-compatible server in the Job's pod, which the stack's Dispatch opens as its bucket, so the download row holds no time of Cloud Storage's (dispatch://INFRA-7290/comment/929d3773-10d8-4a7b-b42a-ecbd5970eaa4)."

// reportLine is an access line as the report reads it.
type reportLine struct {
	at                     time.Time
	route, path, userAgent string
	status, elapsed, bytes int
	readShape, countSource string
	hasShape               bool
}

// reportLineOf reads the fields the report judges and reports from one request line.
func reportLineOf(l accessLine) (reportLine, error) {
	at, err := time.Parse(time.RFC3339Nano, l.get("time"))
	if err != nil {
		return reportLine{}, fmt.Errorf("field time: %w", err)
	}
	status, err := l.intField("status")
	if err != nil {
		return reportLine{}, err
	}
	elapsed, err := l.intField("elapsed_ms")
	if err != nil {
		return reportLine{}, err
	}
	bytes, err := l.intField("bytes")
	if err != nil {
		return reportLine{}, err
	}
	return reportLine{at: at, route: l.get("route"), path: l.get("path"), userAgent: l.get("user_agent"),
		status: status, elapsed: elapsed, bytes: bytes, readShape: l.get("read_shape"), hasShape: l.has("read_shape"),
		countSource: l.get("count_source")}, nil
}

// countSourceLive is the count_source of a v1 issue read that counted the issue's links itself
// (accesslog.CountSourceLive, which a base before the backlink count does not hold).
const countSourceLive = "live"

// variantOfAgent is the variant a driver's user agent names, without the part a split variant's
// agent ends in, "" for another user agent.
func variantOfAgent(ua string) string {
	name, ok := strings.CutPrefix(ua, issueReadsAgentProduct+"/")
	if !ok {
		return ""
	}
	name, _, _ = strings.Cut(name, ".")
	return name
}

// partOfAgent is the part a split variant's user agent ends in (driverVariant.agent), "" for any
// other user agent.
func partOfAgent(ua string) string {
	name, ok := strings.CutPrefix(ua, issueReadsAgentProduct+"/")
	if !ok {
		return ""
	}
	_, part, _ := strings.Cut(name, ".")
	return part
}

// addLatency adds a line to the row kept under two keys.
func addLatency(rows map[string]map[string]*latency, a, b string, r reportLine) {
	if rows[a] == nil {
		rows[a] = map[string]*latency{}
	}
	if rows[a][b] == nil {
		rows[a][b] = &latency{}
	}
	rows[a][b].add(r)
}

// readShapeOfQuery is the read_shape a query reads as (api/read_shape.go's rule for the v2 issue
// read's members): each member name=value, joined by ; in the order of their names, a list's
// values sorted and each once, joined by ,; an empty query notes none.
func readShapeOfQuery(query string) (string, error) {
	values, err := url.ParseQuery(query)
	if err != nil {
		return "", err
	}
	var members []string
	for _, name := range slices.Sorted(maps.Keys(values)) {
		var list []string
		for _, v := range values[name] {
			for _, item := range strings.Split(v, ",") {
				if item != "" && !slices.Contains(list, item) {
					list = append(list, item)
				}
			}
		}
		slices.Sort(list)
		if len(list) > 0 {
			members = append(members, name+"="+strings.Join(list, ","))
		}
	}
	return strings.Join(members, ";"), nil
}

// readSplit is how many of a row's reads came by each route, form (read_shape), part and
// count_source that its lines name.
type readSplit struct {
	Route       map[string]int `json:"route"`
	Form        map[string]int `json:"form"`
	Part        map[string]int `json:"part"`
	CountSource map[string]int `json:"count_source"`
}

// noName stands in a readSplit for the lines that name no value.
const noName = "(none)"

func (s *readSplit) add(r reportLine) {
	if s.Route == nil {
		*s = readSplit{Route: map[string]int{}, Form: map[string]int{}, Part: map[string]int{}, CountSource: map[string]int{}}
	}
	s.Route["GET "+r.route]++
	s.Form[cmp.Or(r.readShape, noName)]++
	s.Part[cmp.Or(partOfAgent(r.userAgent), noName)]++
	s.CountSource[cmp.Or(r.countSource, noName)]++
}

// splitText is a split's values, the most reads first, each with its count.
func splitText(split map[string]int) string {
	names := slices.SortedFunc(maps.Keys(split), func(a, b string) int {
		return cmp.Or(cmp.Compare(split[b], split[a]), strings.Compare(a, b))
	})
	for i, name := range names {
		names[i] = fmt.Sprintf("%s ×%d", name, split[name])
	}
	return strings.Join(names, ", ")
}

func (s readSplit) sentence(count int) string {
	if count == 0 {
		return "0"
	}
	return fmt.Sprintf("%d; route %s; form %s; part %s; count_source %s", count, splitText(s.Route), splitText(s.Form), splitText(s.Part), splitText(s.CountSource))
}

// latency is one row's elapsed_ms, its statuses and the largest bytes of its lines.
type latency struct {
	times    []int
	statuses map[int]int
	maxBytes int
	reads    readSplit
}

func (l *latency) add(r reportLine) {
	l.times = append(l.times, r.elapsed)
	if l.statuses == nil {
		l.statuses = map[int]int{}
	}
	l.statuses[r.status]++
	l.maxBytes = max(l.maxBytes, r.bytes)
	l.reads.add(r)
}

// reportRow is one row of the report.
type reportRow struct {
	Kind     string         `json:"kind"`
	Name     string         `json:"name"`
	Count    int            `json:"count"`
	P50      int            `json:"p50_ms"`
	P95      int            `json:"p95_ms"`
	P99      int            `json:"p99_ms"`
	Count5xx int            `json:"count_5xx"`
	Statuses map[string]int `json:"statuses"`
	// MaxBytes is the row's largest wire bytes (gzip where the client asked): the largest bytes
	// field of its lines, the bytes the server wrote on the wire, gzip-encoded where the request
	// asked for gzip (api/response_compression.go's compressAnswers).
	MaxBytes int    `json:"max_bytes"`
	Window   string `json:"window,omitempty"`
	// JudgedWith is the subject whose verdicts judge the row's lines in its stead, family Documents
	// for the rows of legacyProjectList; "" for a row judged by its own verdicts.
	JudgedWith string `json:"judged_with,omitempty"`
	// Figure is whether the row is printed as figures and judged on no limit: a variant's row but
	// the boot read's, a form's, a count_source's and the downloads'.
	Figure bool `json:"figure,omitempty"`
	// Members are a family row's routes, each with its count of lines; nil on any other row.
	Members map[string]int `json:"members,omitempty"`
	// Reads is what the row's lines name, on a judged row; nil on a row of figures.
	Reads *readSplit `json:"reads,omitempty"`
}

func newReportRow(kind, name string, l *latency) reportRow {
	sorted := make([]int64, len(l.times))
	for i, t := range l.times {
		sorted[i] = int64(t)
	}
	slices.Sort(sorted)
	row := reportRow{Kind: kind, Name: name, Count: len(sorted), Statuses: map[string]int{}, MaxBytes: l.maxBytes, Reads: &l.reads}
	if len(sorted) > 0 {
		row.P50, row.P95, row.P99 = int(nearestRank(sorted, 50)), int(nearestRank(sorted, 95)), int(nearestRank(sorted, 99))
	}
	for status, n := range l.statuses {
		row.Statuses[strconv.Itoa(status)] = n
		if status >= 500 {
			row.Count5xx += n
		}
	}
	return row
}

// reportVerdict is one limit judged.
type reportVerdict struct {
	Pass    bool   `json:"pass"`
	Check   string `json:"check"`
	Subject string `json:"subject"`
	Detail  string `json:"detail"`
}

func (v reportVerdict) String() string {
	word := "PASS"
	if !v.Pass {
		word = "FAIL"
	}
	return word + " " + v.Check + " " + v.Subject + ": " + v.Detail
}

// rateRow is one variant's requests: the driver's counts, the lines found and its rate's count.
type rateRow struct {
	Variant          string  `json:"variant"`
	RatePerSecond    float64 `json:"rate_per_second"`
	RunFloorRequests int     `json:"run_floor_requests,omitempty"`
	Offered          int64   `json:"offered"`
	Sent             int64   `json:"sent"`
	Answered         int64   `json:"answered"`
	Dropped          int64   `json:"dropped_at_in_flight_cap"`
	Transport        int64   `json:"failed_on_transport"`
	Lines            int     `json:"lines"`
	// Parts is a split variant's lines by part, nil for any other variant.
	Parts  map[string]int `json:"parts,omitempty"`
	Window string         `json:"count_window"`
}

// issueReadsReportFile is issue-reads-report.json.
type issueReadsReportFile struct {
	WindowStart string          `json:"window_start"`
	WindowEnd   string          `json:"window_end"`
	LinesUntil  string          `json:"lines_until"`
	HeadFormat  bool            `json:"head_format"`
	Rows        []reportRow     `json:"rows"`
	Rates       []rateRow       `json:"rates"`
	Verdicts    []reportVerdict `json:"verdicts"`
	Missed      int             `json:"missed"`
	FileStore   string          `json:"file_store"`
	Skipped     int             `json:"unreadable_log_lines"`
	Fill        *reportFill     `json:"fill,omitempty"`
}

// The backlink count's lines of a step's dispatch.log the report reads: the definition the process
// registers (refs.BacklinkIdentity.Refresh) or drops as unverifiable, the passes its fill runs at
// once (cmd/dispatch's backlinkFillPasses) and the end of a definition's fill (refs.RunBacklinkFill).
const (
	backlinkLinePrefix          = "dispatch: backlink count "
	backlinkRegisteredMessage   = "dispatch: backlink count definition registered"
	backlinkUnverifiableMessage = "dispatch: backlink count definition unverifiable"
	backlinkFillPassesMessage   = "dispatch: backlink count fill passes"
	backlinkFillEndedMessage    = "dispatch: backlink count fill ended"
	backlinkStoredMessage       = "dispatch: backlink count stored"
	fillSubject                 = "backlink count fill"
)

// reportFill is what a step's log says of the backlink count's fill: the definition the process
// holds by its last identity line ("" after an unverifiable one), the passes its fill runs at once
// (0 where no line says), and when that definition's fill ended ("" where it has not). Window is
// "fill" for the fill window and "after" for a window after the fill.
type reportFill struct {
	Window     string `json:"window"`
	Definition string `json:"definition"`
	Passes     int    `json:"passes,omitempty"`
	EndedAt    string `json:"ended_at,omitempty"`
	// HealthyAt is the server's first healthy answer, by the driver that waited for it;
	// FirstRequestAt is when the fill window's first request began, by the server's clock on the
	// same machine, and FirstRequestSeconds the seconds between the two.
	HealthyAt           string  `json:"healthy_at,omitempty"`
	FirstRequestAt      string  `json:"first_request_at,omitempty"`
	FirstRequestSeconds float64 `json:"first_request_after_healthy_s,omitempty"`
	// Cohort is, in the fill window, each of the cohort's issues.
	Cohort []fillIssue `json:"cohort,omitempty"`
}

// fillIssue is one of the cohort's issues in the fill window: when its count was first stored
// under the definition the process holds, "" where the log holds no such line, its v1 issue reads at
// the present that began before that, all of them where it was not stored, and its reads that
// answered a live count.
type fillIssue struct {
	Issue       string `json:"issue"`
	StoredAt    string `json:"stored_at,omitempty"`
	ReadsBefore int    `json:"present_reads_before_stored"`
	LiveReads   int    `json:"live_reads"`
}

// definitionIssue is one issue under one definition of the backlink count.
type definitionIssue struct{ definition, issue string }

// fillLog follows a log's backlink count lines in their order. stored is when each issue's count
// was first stored under each definition.
type fillLog struct {
	held   string
	passes int
	ended  map[string]time.Time
	stored map[definitionIssue]time.Time
}

func (f *fillLog) read(l accessLine) error {
	switch l.get("msg") {
	case backlinkRegisteredMessage:
		f.held = l.get("definition")
	case backlinkUnverifiableMessage:
		f.held = ""
	case backlinkFillPassesMessage:
		passes, err := l.intField("passes")
		if err != nil {
			return err
		}
		f.passes = passes
	case backlinkFillEndedMessage:
		at, err := time.Parse(time.RFC3339Nano, l.get("time"))
		if err != nil {
			return fmt.Errorf("field time: %w", err)
		}
		if f.ended == nil {
			f.ended = map[string]time.Time{}
		}
		f.ended[l.get("definition")] = at
	case backlinkStoredMessage:
		at, err := time.Parse(time.RFC3339Nano, l.get("committed_at"))
		if err != nil {
			return fmt.Errorf("field committed_at: %w", err)
		}
		key := definitionIssue{l.get("definition"), l.get("issue")}
		if f.stored == nil {
			f.stored = map[definitionIssue]time.Time{}
		}
		if _, held := f.stored[key]; !held {
			f.stored[key] = at
		}
	}
	return nil
}

// endOfHeld is when the fill of the definition the process holds ended, the zero time where it
// has not or the process holds none: another definition's end never counts.
func (f *fillLog) endOfHeld() time.Time {
	if f.held == "" {
		return time.Time{}
	}
	return f.ended[f.held]
}

// reportInputs is a step directory read.
type reportInputs struct {
	driver   driverFile
	workload issueReadsWorkload
	targets  issueReadsTargets
	forms    issueReadsForms
	from, to time.Time
	// until is the last instant a line of the window may carry: the driver's drain, with a
	// margin for the line the server writes after the last answer.
	until time.Time
}

// readReportInputs reads the step's files.
func readReportInputs(step, workloadFile, targetsFile, formsFile string) (reportInputs, error) {
	var in reportInputs
	var meta struct {
		WindowStart string `json:"window_start"`
		WindowEnd   string `json:"window_end"`
	}
	for _, f := range []struct {
		path string
		v    any
	}{
		{filepath.Join(step, "meta.json"), &meta}, {filepath.Join(step, "issue-reads-driver.json"), &in.driver},
		{workloadFile, &in.workload}, {targetsFile, &in.targets}, {formsFile, &in.forms},
	} {
		if err := readJSONFile(f.path, f.v); err != nil {
			return in, fmt.Errorf("%w (the report reads the step's meta.json and issue-reads-driver.json, and the workload, targets.json and forms.json the driver sent)", err)
		}
	}
	var err error
	if in.from, err = time.Parse(time.RFC3339Nano, meta.WindowStart); err != nil {
		return in, fmt.Errorf("meta.json window_start: %w", err)
	}
	if in.to, err = time.Parse(time.RFC3339Nano, meta.WindowEnd); err != nil {
		return in, fmt.Errorf("meta.json window_end: %w", err)
	}
	in.until = in.to
	if drained, err := time.Parse(time.RFC3339Nano, in.driver.DrainedAt); err == nil && drained.After(in.until) {
		in.until = drained
	}
	in.until = in.until.Add(30 * time.Second)
	return in, nil
}

// readReportLines reads dispatch.log: every request line of a driver's user agent inside the
// window, and the backlink count's lines. A line of the log that is no access line (a panic's
// trace, a line of another writer) is counted and passed over.
func readReportLines(file string, in reportInputs) (lines []reportLine, fill fillLog, skipped int, err error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fill, 0, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; sc.Scan(); n++ {
		text := sc.Text()
		if strings.Contains(text, backlinkLinePrefix) {
			l, perr := parseAccessLine(text)
			if perr != nil {
				return nil, fill, skipped, fmt.Errorf("%s line %d: %w", file, n, perr)
			}
			if rerr := fill.read(l); rerr != nil {
				return nil, fill, skipped, fmt.Errorf("%s line %d: %w", file, n, rerr)
			}
			continue
		}
		if !strings.Contains(text, accesslog.Message) {
			continue
		}
		l, perr := parseAccessLine(text)
		if perr != nil || !l.isRequest() {
			skipped++
			continue
		}
		if variantOfAgent(l.get("user_agent")) == "" {
			continue
		}
		r, rerr := reportLineOf(l)
		if rerr != nil {
			return nil, fill, skipped, fmt.Errorf("%s line %d: %w", file, n, rerr)
		}
		if r.at.Before(in.from) || r.at.After(in.until) {
			continue
		}
		lines = append(lines, r)
	}
	return lines, fill, skipped, sc.Err()
}

// reportIndex resolves a line's path to what it read: the artifact (by id, or by owner and
// reference) and the issue it belongs to, and, for a hidden-query variant, the form the dry pass
// chose for the target the path names.
type reportIndex struct {
	byID    map[string]seededArtifact
	byOwner map[ownerRef]seededArtifact
	chosen  map[string]map[string]string
}

func newReportIndex(in reportInputs) (*reportIndex, error) {
	x := &reportIndex{byID: map[string]seededArtifact{}, byOwner: map[ownerRef]seededArtifact{}, chosen: map[string]map[string]string{}}
	for name, a := range in.targets.Artifacts {
		x.byID[a.ID] = a
		x.byOwner[ownerRef{a.OwnerKind, a.Owner, name}] = a
		if a.Filename != "" {
			x.byOwner[ownerRef{a.OwnerKind, a.Owner, a.Filename}] = a
		}
	}
	variants := map[string]workloadVariant{}
	for _, v := range in.workload.Variants {
		variants[v.Name] = v
	}
	for _, c := range in.forms.Choices {
		v, ok := variants[c.Variant]
		if !ok {
			continue
		}
		path, _, err := fillPath(v.Path, v.TargetKind, c.Target, in.targets)
		if err != nil {
			return nil, fmt.Errorf("forms.json: %s %s: %w", c.Variant, targetText(c.Target), err)
		}
		if x.chosen[c.Variant] == nil {
			x.chosen[c.Variant] = map[string]string{}
		}
		x.chosen[c.Variant][path] = c.Query
	}
	return x, nil
}

// values are a line's path values by its route's wildcards, decoded.
func lineValues(r reportLine) map[string]string {
	vals, ok := routeValues(r.route, r.path)
	if !ok {
		return nil
	}
	for k, v := range vals {
		if raw, err := url.PathUnescape(v); err == nil {
			vals[k] = raw
		}
	}
	return vals
}

// artifactOf is the seeded artifact a line read, where its path names one.
func (x *reportIndex) artifactOf(r reportLine, vals map[string]string) (seededArtifact, bool) {
	if id, ok := vals["id"]; ok {
		a, held := x.byID[id]
		return a, held
	}
	if ref, ok := vals["slug"]; ok {
		o := ownerOf(r.route, vals)
		a, held := x.byOwner[ownerRef{o.ownerKind, o.owner, ref}]
		return a, held
	}
	return seededArtifact{}, false
}

// issueOf is the issue a line reads: its path's issue, or its artifact's owner where that is one.
func (x *reportIndex) issueOf(r reportLine, vals map[string]string) string {
	if key, ok := vals["key"]; ok && strings.Contains(r.route, "/issues/{key}") {
		return key
	}
	if a, ok := x.artifactOf(r, vals); ok && a.OwnerKind == "issue" {
		return a.Owner
	}
	return ""
}

// isDownload is whether a line of a version route served a download: its download=true form (the
// head's read_shape names it; the base's lines take the form the dry pass chose for the target),
// or a version of a file or an image, which every form serves as its bytes.
func (x *reportIndex) isDownload(variant string, r reportLine, vals map[string]string) bool {
	if !strings.Contains(r.route, "/versions/{number}") {
		return false
	}
	if r.hasShape {
		if slices.Contains(strings.Split(r.readShape, ";"), "download=true") {
			return true
		}
	} else if q, err := url.ParseQuery(x.chosen[variant][r.path]); err == nil && q.Get("download") == "true" {
		return true
	}
	a, ok := x.artifactOf(r, vals)
	return ok && (a.Kind == "file" || a.Kind == "image")
}

// countWindow names the window a variant's rate was counted over.
func countWindow(v workloadVariant, w issueReadsWorkload) string {
	if v.Count == nil {
		return "the baseline day " + w.Baseline.From + " to " + w.Baseline.To
	}
	text := v.Count.Window
	if v.Count.From != "" {
		text += " " + v.Count.From + " to " + v.Count.To
	}
	if v.Count.Floored {
		text += ", raised to the floor"
	}
	return text
}

// buildIssueReadsReport judges the lines of a step, the fill window where fillWindow is set (-fill),
// and the fill its log records.
func buildIssueReadsReport(in reportInputs, lines []reportLine, fill fillLog, fillWindow bool) (issueReadsReportFile, error) {
	out := issueReadsReportFile{WindowStart: in.from.UTC().Format(time.RFC3339Nano), WindowEnd: in.to.UTC().Format(time.RFC3339Nano),
		LinesUntil: in.until.UTC().Format(time.RFC3339Nano), FileStore: fileStoreNote, Rows: []reportRow{}, Rates: []rateRow{}, Verdicts: []reportVerdict{}}
	x, err := newReportIndex(in)
	if err != nil {
		return out, err
	}
	variants := map[string]workloadVariant{}
	for _, v := range in.workload.Variants {
		variants[v.Name] = v
	}
	expected := map[string]int{}
	for _, d := range in.driver.Variants {
		expected[d.Name] = d.ExpectedStatus
		if _, ok := variants[d.Name]; !ok {
			return out, fmt.Errorf("the driver sent variant %s, which the workload does not hold", d.Name)
		}
	}
	for _, r := range lines {
		if r.hasShape {
			out.HeadFormat = true
		}
	}
	verdict := func(pass bool, check, subject, format string, args ...any) {
		out.Verdicts = append(out.Verdicts, reportVerdict{Pass: pass, Check: check, Subject: subject, Detail: fmt.Sprintf(format, args...)})
		if !pass {
			out.Missed++
		}
	}
	// read is whether a judged row holds a read. A row with none is judged here, on no limit: none
	// planned, where no request of it came due in the window, passes; else it is no reading, and fails.
	read := func(row reportRow, subject, reads string, planned int64) bool {
		if row.Count > 0 {
			return true
		}
		if planned == 0 {
			verdict(true, "reads", subject, "%s: none planned", reads)
		} else {
			verdict(false, "reads", subject, "%s: no reading, with %d planned in the window and no access line", reads, planned)
		}
		return false
	}
	// judge holds a row to the latency limits and judge5xx to the 5xx limit; a row whose lines
	// another subject judges in its stead (JudgedWith), or a row of figures, gets neither verdict.
	judge := func(row reportRow, subject string, p99Limit int) {
		if row.JudgedWith != "" || row.Figure {
			return
		}
		verdict(row.P95 <= limitP95Ms, "p95", subject, "%d ms over %d requests, limit %d ms", row.P95, row.Count, limitP95Ms)
		verdict(row.P99 <= p99Limit, "p99", subject, "%d ms over %d requests, limit %d ms", row.P99, row.Count, p99Limit)
	}
	judge5xx := func(row reportRow, subject string) {
		if row.JudgedWith != "" {
			return
		}
		verdict(row.Count5xx*1000 <= limit5xxPer1000*row.Count, "5xx", subject, "%d of %d requests, at most %d in 1,000", row.Count5xx, row.Count, limit5xxPer1000)
	}

	routes := map[string]*latency{}
	family, familyLines := documentsFamilyRoutes(in.workload), &latency{}
	byVariant := map[string]*latency{}
	forms := map[string]map[string]*latency{}
	downloads := &latency{}
	cohortV1, cohortAll := map[string]*latency{}, map[string]*latency{}
	cohort := map[string]bool{}
	for _, key := range in.workload.Cohort {
		cohort[key] = true
		cohortV1[key], cohortAll[key] = &latency{}, &latency{}
	}
	lineCount := map[string]int{}
	statuses := map[string]map[int]int{}
	otherShape := map[string]map[string]int{}
	parts, sources, cohortParts := map[string]map[string]*latency{}, map[string]map[string]*latency{}, map[string]map[string]*latency{}
	presentBegan, liveReads := map[string][]time.Time{}, map[string]int{}
	var firstRequest time.Time
	for _, r := range lines {
		name := variantOfAgent(r.userAgent)
		v, ok := variants[name]
		if _, sent := expected[name]; !ok || !sent {
			continue
		}
		lineCount[name]++
		if statuses[name] == nil {
			statuses[name] = map[int]int{}
		}
		statuses[name][r.status]++
		route := "GET " + r.route
		if routes[route] == nil {
			routes[route] = &latency{}
		}
		routes[route].add(r)
		if family[route] {
			familyLines.add(r)
		}
		vals := lineValues(r)
		key := x.issueOf(r, vals)
		if cohort[key] {
			cohortAll[key].add(r)
			if name == v1IssueVariant {
				cohortV1[key].add(r)
			}
		}
		began := r.at.Add(-time.Duration(r.elapsed) * time.Millisecond)
		if firstRequest.IsZero() || began.Before(firstRequest) {
			firstRequest = began
		}
		if part := partOfAgent(r.userAgent); part != "" {
			addLatency(parts, name, part, r)
			if r.countSource != "" {
				addLatency(sources, name, r.countSource, r)
			}
			if cohort[key] {
				addLatency(cohortParts, key, part, r)
			}
			if part == partPresent {
				presentBegan[key] = append(presentBegan[key], began)
			}
			if r.countSource == countSourceLive {
				liveReads[key]++
			}
		}
		if out.HeadFormat && !v.HiddenQuery && v.Route == "/api/v2/issues/{key}" {
			want, err := readShapeOfQuery(v.Query)
			if err != nil {
				return out, fmt.Errorf("variant %s: its query: %w", name, err)
			}
			if r.readShape != want {
				if otherShape[name] == nil {
					otherShape[name] = map[string]int{}
				}
				otherShape[name][cmp.Or(r.readShape, "(none)")]++
			}
		}
		if x.isDownload(name, r, vals) {
			downloads.add(r)
			continue
		}
		if byVariant[name] == nil {
			byVariant[name] = &latency{}
		}
		byVariant[name].add(r)
		if out.HeadFormat {
			if forms[name] == nil {
				forms[name] = map[string]*latency{}
			}
			shape := cmp.Or(r.readShape, "(none)")
			if forms[name][shape] == nil {
				forms[name][shape] = &latency{}
			}
			forms[name][shape].add(r)
		}
	}

	offered, familyOffered := map[string]int64{}, int64(0)
	for _, d := range in.driver.Variants {
		route := "GET " + variants[d.Name].Route
		offered[route] += d.Offered
		if routes[route] == nil {
			routes[route] = &latency{}
		}
		if family[route] {
			familyOffered += d.Offered
		}
	}
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		row := newReportRow("route", route, routes[route])
		row.JudgedWith = judgedWithOf(route)
		out.Rows = append(out.Rows, row)
		subject := "route " + route
		if read(row, subject, "its reads", offered[route]) {
			judge(row, subject, limitP99Ms)
			judge5xx(row, subject)
		}
	}
	if len(family) > 0 {
		row := newReportRow("family", documentsFamily, familyLines)
		row.Members = map[string]int{}
		for route := range family {
			n := 0
			if l := routes[route]; l != nil {
				n = len(l.times)
			}
			row.Members[route] = n
		}
		out.Rows = append(out.Rows, row)
		if read(row, documentsSubject, "its reads", familyOffered) {
			judge(row, documentsSubject, limitP99Ms)
			judge5xx(row, documentsSubject)
		}
	}
	for _, d := range in.driver.Variants {
		v := variants[d.Name]
		subject := "variant " + d.Name
		window := countWindow(v, in.workload)
		judgedWith := judgedWithOf("GET " + v.Route)
		l := byVariant[d.Name]
		if l == nil && d.Name == bootVariant {
			l = &latency{}
		}
		if l != nil {
			row := newReportRow("variant", d.Name, l)
			row.Window = window
			row.JudgedWith = judgedWith
			row.Figure = d.Name != bootVariant
			out.Rows = append(out.Rows, row)
			if d.Name != bootVariant || read(row, subject, "its reads", d.Offered) {
				limit := limitP99Ms
				if d.Name == bootVariant {
					limit = limitBootP99Ms
				}
				judge(row, subject, limit)
			}
		}
		var others []string
		for status, n := range statuses[d.Name] {
			if status < 500 && status != d.ExpectedStatus {
				others = append(others, fmt.Sprintf("%d×%d", status, n))
			}
		}
		slices.Sort(others)
		verdict(len(others) == 0, "status", subject, "expected %d; other statuses below 500: %s", d.ExpectedStatus, cmp.Or(strings.Join(others, ", "), "none"))
		if shapes := otherShape[d.Name]; len(shapes) > 0 {
			want, _ := readShapeOfQuery(v.Query)
			var parts []string
			for _, s := range slices.Sorted(maps.Keys(shapes)) {
				parts = append(parts, fmt.Sprintf("%s×%d", s, shapes[s]))
			}
			verdict(false, "read_shape", subject, "its user agent's lines must read as %q, and these read otherwise: %s", cmp.Or(want, "(none)"), strings.Join(parts, ", "))
		}
		if len(forms[d.Name]) > 1 {
			for _, shape := range slices.Sorted(maps.Keys(forms[d.Name])) {
				row := newReportRow("form", d.Name+" "+shape, forms[d.Name][shape])
				row.JudgedWith = judgedWith
				row.Figure = true
				out.Rows = append(out.Rows, row)
				limit := limitP99Ms
				if d.Name == bootVariant {
					limit = limitBootP99Ms
				}
				judge(row, "form "+d.Name+" "+shape, limit)
			}
		}
		rr := rateRow{Variant: d.Name, RatePerSecond: d.RatePerSecond, RunFloorRequests: d.RunFloorRequests,
			Offered: d.Offered, Sent: d.Sent, Answered: d.Answered, Dropped: d.Dropped,
			Transport: d.TransportFailed, Lines: lineCount[d.Name], Window: window}
		for _, part := range slices.Sorted(maps.Keys(d.Parts)) {
			l := parts[d.Name][part]
			if l == nil {
				l = &latency{}
			}
			row := newReportRow("part", d.Name+" "+part, l)
			out.Rows = append(out.Rows, row)
			subject := "part " + d.Name + " " + part
			if row.Count > 0 {
				judge(row, subject, limitP99Ms)
				judge5xx(row, subject)
			}
			unexpected := fillWindow && d.Parts[part].Sent == 0 && d.RatePerSecond*in.to.Sub(in.from).Seconds() < 1
			reading := ""
			if row.Count == 0 && !unexpected {
				reading = ": no reading"
			}
			verdict(unexpected || row.Count > 0 && int64(row.Count) >= d.Parts[part].Sent, "part", subject,
				"%d sent, %d access lines in the window, at least one read of each part%s", d.Parts[part].Sent, row.Count, reading)
			if rr.Parts == nil {
				rr.Parts = map[string]int{}
			}
			rr.Parts[part] = row.Count
		}
		for _, source := range slices.Sorted(maps.Keys(sources[d.Name])) {
			row := newReportRow("count-source", d.Name+" count_source="+source, sources[d.Name][source])
			row.Figure = true
			out.Rows = append(out.Rows, row)
		}
		out.Rates = append(out.Rates, rr)
		switch {
		case fillWindow && d.RatePerSecond > 0 && d.Offered == 0 && d.RatePerSecond*in.to.Sub(in.from).Seconds() < 1:
			verdict(true, "rate", subject, "a rate of %g/s expects %.2f requests in the fill window's %s, and none was offered",
				d.RatePerSecond, d.RatePerSecond*in.to.Sub(in.from).Seconds(), in.to.Sub(in.from).Round(time.Millisecond))
		case d.RatePerSecond > 0 && d.Offered == 0:
			verdict(false, "rate", subject, "a rate of %g/s and no request offered in the window", d.RatePerSecond)
		case d.Offered > 0:
			verdict(float64(d.Answered) >= (1-limitRateShort)*float64(d.Offered), "rate", subject,
				"%d answered of %d offered (%d dropped at the in-flight cap, %d failed on transport): at most %.0f%% under", d.Answered, d.Offered, d.Dropped, d.TransportFailed, limitRateShort*100)
		}
		if d.Sent > 0 || lineCount[d.Name] > 0 {
			missing := d.Sent - int64(lineCount[d.Name])
			verdict(missing <= 0, "lines", subject, "%d sent, %d access lines in the window: %d sent requests have no line", d.Sent, lineCount[d.Name], max(missing, 0))
		}
	}
	if downloads.times != nil {
		row := newReportRow("download", "downloads", downloads)
		row.Figure = true
		out.Rows = append(out.Rows, row)
	}
	cohortPlans := map[string]cohortRecord{}
	for _, c := range in.driver.Cohort {
		cohortPlans[c.Issue] = c
	}
	for _, key := range in.workload.Cohort {
		v1, all := newReportRow("cohort-v1", key, cohortV1[key]), newReportRow("cohort-all", key, cohortAll[key])
		out.Rows = append(out.Rows, v1, all)
		subject := "cohort " + key
		plan, planned := cohortPlans[key]
		if !planned {
			verdict(false, "reads", subject, "no reading: the driver recorded no plan for it")
			continue
		}
		for _, part := range []string{partCut, partPresent} {
			l, n := cohortParts[key][part], int64(plan.PlannedParts[part])
			if _, split := plan.PlannedParts[part]; !split && l == nil {
				continue
			}
			row := newReportRow("cohort-part", key+" "+part, cmp.Or(l, &latency{}))
			out.Rows = append(out.Rows, row)
			if read(row, subject, "v1 issue reads of the part "+part, n) {
				verdict(row.P99 <= limitP99Ms, "cohort-p99", subject, "v1 issue reads of the part %s p99 %d ms over %d, limit %d ms", part, row.P99, row.Count, limitP99Ms)
			}
		}
		offered := int64(0)
		for _, counts := range plan.ByVariant {
			offered += counts.Offered
		}
		if read(v1, subject, "v1 issue reads", plan.ByVariant[v1IssueVariant].Offered) {
			verdict(v1.P99 <= limitP99Ms, "cohort-p99", subject, "v1 issue reads p99 %d ms over %d, limit %d ms", v1.P99, v1.Count, limitP99Ms)
		}
		if read(all, subject, "all its reads", offered) {
			verdict(all.P99 <= limitP99Ms, "cohort-p99", subject, "all its reads p99 %d ms over %d, limit %d ms", all.P99, all.Count, limitP99Ms)
		}
	}
	ended := fill.endOfHeld()
	switch {
	case fillWindow:
		out.Fill = &reportFill{Window: "fill", Definition: fill.held, Passes: fill.passes}
		out.Fill.HealthyAt = in.driver.HealthyAt
		if !firstRequest.IsZero() {
			out.Fill.FirstRequestAt = firstRequest.UTC().Format(time.RFC3339Nano)
			if in.driver.HealthyAt != "" {
				healthy, err := time.Parse(time.RFC3339Nano, in.driver.HealthyAt)
				if err != nil {
					return out, fmt.Errorf("the driver's healthy_at: %w", err)
				}
				out.Fill.FirstRequestSeconds = firstRequest.Sub(healthy).Seconds()
			}
		}
		for _, key := range in.workload.Cohort {
			issue := fillIssue{Issue: key, LiveReads: liveReads[key]}
			stored := fill.stored[definitionIssue{fill.held, key}]
			if !stored.IsZero() {
				issue.StoredAt = stored.UTC().Format(time.RFC3339Nano)
			}
			for _, began := range presentBegan[key] {
				if stored.IsZero() || began.Before(stored) {
					issue.ReadsBefore++
				}
			}
			out.Fill.Cohort = append(out.Fill.Cohort, issue)
		}
		switch {
		case fill.held == "":
			verdict(false, "fill", fillSubject, "the log names no backlink count definition the process holds, so the window holds no fill")
		case ended.IsZero():
			verdict(false, "fill", fillSubject, "the fill of definition %s did not end by the window's last line, at %s", fill.held, out.LinesUntil)
		case ended.Before(in.from):
			verdict(false, "fill", fillSubject, "the fill of definition %s ended at %s, before the window's start at %s: no read of the window ran while it did",
				fill.held, ended.UTC().Format(time.RFC3339Nano), out.WindowStart)
		case ended.After(in.until):
			verdict(false, "fill", fillSubject, "the fill of definition %s ended at %s, after the window's last line, at %s", fill.held, ended.UTC().Format(time.RFC3339Nano), out.LinesUntil)
		default:
			verdict(true, "fill", fillSubject, "the fill of definition %s ended at %s, %s after the window's start", fill.held, ended.UTC().Format(time.RFC3339Nano), ended.Sub(in.from).Round(time.Millisecond))
		}
	case !ended.IsZero():
		out.Fill = &reportFill{Window: "after", Definition: fill.held, Passes: fill.passes}
		verdict(!ended.After(in.from), "fill", fillSubject, "the fill of definition %s ended at %s, and the window starts at %s: the window starts after the fill ends",
			fill.held, ended.UTC().Format(time.RFC3339Nano), out.WindowStart)
	}
	if out.Fill != nil && !ended.IsZero() {
		out.Fill.EndedAt = ended.UTC().Format(time.RFC3339Nano)
	}
	for i := range out.Rows {
		if out.Rows[i].Figure {
			out.Rows[i].Reads = nil
		}
	}
	return out, nil
}

// issueReadsMarkdown is ISSUE-READS.md.
func issueReadsMarkdown(rep issueReadsReportFile) string {
	var b strings.Builder
	format := "base (no line names its read_shape: each variant is told apart by its user agent)"
	if rep.HeadFormat {
		format = "head (each line of a multi-form route names its read_shape)"
	}
	fmt.Fprintf(&b, "# The issue-read run's report\n\nWindow %s to %s (lines until %s); the lines' form: %s.\n\n", rep.WindowStart, rep.WindowEnd, rep.LinesUntil, format)
	if rep.Fill != nil {
		b.WriteString(rep.Fill.sentence() + "\n\n")
		if start := rep.Fill.startSentence(); start != "" {
			b.WriteString(start + "\n\n")
		}
		for _, i := range rep.Fill.Cohort {
			b.WriteString("- " + i.sentence() + "\n")
		}
		if len(rep.Fill.Cohort) > 0 {
			b.WriteString("\n")
		}
	}
	if rep.Missed == 0 {
		b.WriteString("Every limit holds.\n\n")
	} else {
		fmt.Fprintf(&b, "%d limits missed:\n\n", rep.Missed)
		for _, v := range rep.Verdicts {
			if !v.Pass {
				fmt.Fprintf(&b, "- %s\n", v)
			}
		}
		b.WriteString("\n")
	}
	b.WriteString(rep.FileStore + "\n\n")
	for _, kind := range []struct{ kind, title string }{
		{"route", "Routes"}, {"family", "Families (each judged as one row over all the lines of its routes)"},
		{"variant", "Variants (their downloads in the download row)"}, {"part", "Parts of the v1 issue read (at the present and at a cut, each judged as the route is)"},
		{"count-source", "Where the v1 issue read's count came from (the head's count_source)"}, {"form", "Forms of a variant (the head's read_shape)"},
		{"download", "Downloads"}, {"cohort-v1", "Cohort issues: their v1 issue reads"}, {"cohort-part", "Cohort issues: their v1 issue reads in each part"}, {"cohort-all", "Cohort issues: all their reads"},
	} {
		var rows []reportRow
		for _, r := range rep.Rows {
			if r.Kind == kind.kind {
				rows = append(rows, r)
			}
		}
		if len(rows) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s\n\n| Name | Count | p50 ms | p95 ms | p99 ms | 5xx | Largest wire bytes (gzip where the client asked) | Statuses |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n", kind.title)
		for _, r := range rows {
			var statuses []string
			for _, s := range slices.Sorted(maps.Keys(r.Statuses)) {
				statuses = append(statuses, s+"×"+strconv.Itoa(r.Statuses[s]))
			}
			name := r.Name
			if r.JudgedWith != "" {
				name += " (judged only with " + r.JudgedWith + ")"
			}
			if r.Figure {
				name += " (figures only)"
			}
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d | %d | %s |\n", strings.ReplaceAll(name, "|", "\\|"), r.Count, r.P50, r.P95, r.P99, r.Count5xx, r.MaxBytes, strings.Join(statuses, " "))
		}
		for _, r := range rows {
			if r.Members == nil {
				continue
			}
			fmt.Fprintf(&b, "\nThe %s family's routes, every route of an artifact read the workload drives (no source records the baseline's own classifier of the family), and the lines of each:\n\n| Route | Lines |\n| --- | --- |\n", r.Name)
			for _, route := range slices.Sorted(maps.Keys(r.Members)) {
				fmt.Fprintf(&b, "| %s | %d |\n", route, r.Members[route])
			}
		}
		b.WriteString("\n")
	}
	b.WriteString("## The reads each judged row rests on\n\nBy the route, the form (read_shape), the part and the count_source each access line names; a base's line names no form and no count_source.\n\n| Row | Reads | By route | By form | By part | By count_source |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, r := range rep.Rows {
		if r.Reads == nil {
			continue
		}
		cells := []string{r.Kind + " " + r.Name, strconv.Itoa(r.Count), splitText(r.Reads.Route), splitText(r.Reads.Form), splitText(r.Reads.Part), splitText(r.Reads.CountSource)}
		for i, c := range cells {
			cells[i] = strings.ReplaceAll(c, "|", "\\|")
		}
		fmt.Fprintf(&b, "| %s |\n", strings.Join(cells, " | "))
	}
	b.WriteString("\n")
	b.WriteString("## Requests\n\nThe per-run floor adds load without changing the configured rate or its count's window. A dash means no per-run floor was recorded.\n\n| Variant | Configured rate /s | Its count's window | Per-run floor | Offered | Sent | Answered | Dropped | Transport | Lines |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range rep.Rates {
		floor := "—"
		if r.RunFloorRequests > 0 {
			floor = fmt.Sprintf("%d evenly spread requests", r.RunFloorRequests)
		}
		fmt.Fprintf(&b, "| %s | %.4f | %s | %s | %d | %d | %d | %d | %d | %d |\n", r.Variant, r.RatePerSecond, r.Window, floor, r.Offered, r.Sent, r.Answered, r.Dropped, r.Transport, r.Lines)
	}
	return b.String()
}

// sentence says what the fill record holds: the fill window's definition, passes and end, or the
// end of the fill a window after it follows.
func (f reportFill) sentence() string {
	passes := "its passes unlogged"
	if f.Passes > 0 {
		passes = fmt.Sprintf("%d passes at once", f.Passes)
	}
	switch {
	case f.Window == "after":
		return fmt.Sprintf("The backlink count's fill of definition %s, %s, ended at %s, before this window.", f.Definition, passes, f.EndedAt)
	case f.Definition == "":
		return "This is the fill window: the log names no backlink count definition the process holds."
	case f.EndedAt == "":
		return fmt.Sprintf("This is the fill window: the backlink count's fill of definition %s, %s, did not end in it.", f.Definition, passes)
	}
	return fmt.Sprintf("This is the fill window: the backlink count's fill of definition %s, %s, ended at %s.", f.Definition, passes, f.EndedAt)
}

// startSentence says when the fill window's first request began and how long after the server's
// first healthy answer, "" where the window sent none.
func (f reportFill) startSentence() string {
	switch {
	case f.FirstRequestAt == "":
		return ""
	case f.HealthyAt == "":
		return fmt.Sprintf("Its first request began at %s; the driver recorded no first healthy answer.", f.FirstRequestAt)
	}
	return fmt.Sprintf("Its first request began at %s, %.3f s after the server's first healthy answer, at %s.", f.FirstRequestAt, f.FirstRequestSeconds, f.HealthyAt)
}

// sentence says how many of the issue's reads the fill window timed before its count was stored.
func (i fillIssue) sentence() string {
	stored := "its count was not stored in the window's log"
	if i.StoredAt != "" {
		stored = "its count was stored at " + i.StoredAt
	}
	return fmt.Sprintf("%s: %s; %d v1 issue reads at the present began before that, and %d answered a live count", i.Issue, stored, i.ReadsBefore, i.LiveReads)
}

// issueReadsReport is loadgen issue-reads-report, its verdict lines to out.
func issueReadsReport(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("issue-reads-report", flag.ContinueOnError)
	workloadFile := fs.String("workload", "", "the workload the driver sent (default <step dir>/workload.json)")
	targetsFile := fs.String("targets", "", "targets.json the driver sent (default <step dir>/targets.json)")
	formsFile := fs.String("forms", "", "forms.json the driver sent (default <step dir>/forms.json)")
	fillWindow := fs.Bool("fill", false, "the step is the fill window, from the server's start with no stored counts until the backlink count's fill ended: the report gives the passes and the time the fill ended, which must lie inside the window")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: loadgen issue-reads-report [-workload f] [-targets f] [-forms f] [-fill] <step dir>")
	}
	step := fs.Arg(0)
	in, err := readReportInputs(step, cmp.Or(*workloadFile, filepath.Join(step, "workload.json")),
		cmp.Or(*targetsFile, filepath.Join(step, "targets.json")), cmp.Or(*formsFile, filepath.Join(step, "forms.json")))
	if err != nil {
		return err
	}
	lines, fill, skipped, err := readReportLines(filepath.Join(step, "dispatch.log"), in)
	if err != nil {
		return err
	}
	rep, err := buildIssueReadsReport(in, lines, fill, *fillWindow)
	if err != nil {
		return err
	}
	rep.Skipped = skipped
	if err := writeJSONOut(filepath.Join(step, "issue-reads-report.json"), rep, false); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(step, "ISSUE-READS.md"), []byte(issueReadsMarkdown(rep)), 0o644); err != nil {
		return err
	}
	verdicts := slices.Clone(rep.Verdicts)
	slices.SortStableFunc(verdicts, func(a, b reportVerdict) int { return cmp.Compare(boolRank(a.Pass), boolRank(b.Pass)) })
	for _, v := range verdicts {
		if _, err := fmt.Fprintln(out, v); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out, "issue-reads-report: %d lines of %d variants in the window, %d verdicts, %d missed; %s\n", len(lines), len(in.driver.Variants), len(rep.Verdicts), rep.Missed, fileStoreNote); err != nil {
		return err
	}
	for _, r := range rep.Rows {
		if r.Reads == nil {
			continue
		}
		if _, err := fmt.Fprintf(out, "issue-reads-report: reads %s %s: %s\n", r.Kind, r.Name, r.Reads.sentence(r.Count)); err != nil {
			return err
		}
	}
	if rep.Fill != nil {
		if _, err := fmt.Fprintf(out, "issue-reads-report: %s\n", rep.Fill.sentence()); err != nil {
			return err
		}
		if start := rep.Fill.startSentence(); start != "" {
			if _, err := fmt.Fprintf(out, "issue-reads-report: %s\n", start); err != nil {
				return err
			}
		}
		for _, i := range rep.Fill.Cohort {
			if _, err := fmt.Fprintf(out, "issue-reads-report: %s\n", i.sentence()); err != nil {
				return err
			}
		}
	}
	if skipped > 0 {
		if _, err := fmt.Fprintf(out, "issue-reads-report: %d lines of dispatch.log that name a request are no access line, and were passed over\n", skipped); err != nil {
			return err
		}
	}
	if rep.Missed > 0 {
		return fmt.Errorf("%d limits missed", rep.Missed)
	}
	return nil
}

func boolRank(pass bool) int {
	if pass {
		return 1
	}
	return 0
}

// runIssueReadsReport is loadgen issue-reads-report.
func runIssueReadsReport(args []string) error { return issueReadsReport(args, os.Stdout) }
