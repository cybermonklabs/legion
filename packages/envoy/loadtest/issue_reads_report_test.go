package main

import (
	"bytes"
	"cmp"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// rawField reads a logfmt line's fields with a pattern of its own, apart from parseAccessLine,
// so the report's reading of a line is held to the values the line's text holds.
var rawField = regexp.MustCompile(`(?:^| )([a-z_]+)=("(?:[^"\\]|\\.)*"|[^ ]*)`)

func rawFields(t *testing.T, text string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range rawField.FindAllStringSubmatch(text, -1) {
		value := m[2]
		if strings.HasPrefix(value, `"`) {
			unquoted, err := strconv.Unquote(value)
			if err != nil {
				t.Fatalf("%q: %v", value, err)
			}
			value = unquoted
		}
		out[m[1]] = value
	}
	return out
}

// fixtureSections reads a fixture's lines by the section each stands under: a header line "# <name>"
// opens a section; the lines before any are section "".
func fixtureSections(t *testing.T, name string) map[string][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(issueReadsFixtures, name))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	section := ""
	for _, line := range strings.Split(string(b), "\n") {
		switch {
		case strings.TrimSpace(line) == "":
		case strings.HasPrefix(line, "# "):
			if name, _, _ := strings.Cut(strings.TrimPrefix(line, "# "), ":"); !strings.Contains(name, " ") {
				section = name
			}
		default:
			out[section] = append(out[section], line)
		}
	}
	return out
}

// checkReportReads holds reportLineOf to each line: it reads every line, and each field it
// reads is the value the line's text holds.
func checkReportReads(t *testing.T, lines []string) []reportLine {
	t.Helper()
	var out []reportLine
	for n, text := range lines {
		l, err := parseAccessLine(text)
		if err != nil {
			t.Fatalf("line %d: %v", n+1, err)
		}
		if !l.isRequest() {
			t.Fatalf("line %d is no request line", n+1)
		}
		r, err := reportLineOf(l)
		if err != nil {
			t.Fatalf("line %d: the report cannot read it: %v", n+1, err)
		}
		raw := rawFields(t, text)
		at, err := time.Parse(time.RFC3339Nano, raw["time"])
		if err != nil {
			t.Fatal(err)
		}
		_, shaped := raw["read_shape"]
		for _, c := range []struct {
			field     string
			got, want any
		}{
			{"time", r.at, at}, {"route", r.route, raw["route"]}, {"path", r.path, raw["path"]},
			{"user_agent", r.userAgent, raw["user_agent"]}, {"status", strconv.Itoa(r.status), raw["status"]},
			{"elapsed_ms", strconv.Itoa(r.elapsed), raw["elapsed_ms"]}, {"bytes", strconv.Itoa(r.bytes), raw["bytes"]},
			{"read_shape", r.readShape, raw["read_shape"]},
			{"read_shape present", r.hasShape, shaped},
		} {
			if c.got != c.want {
				t.Errorf("line %d %s: the report reads %v, the line holds %v", n+1, c.field, c.got, c.want)
			}
		}
		if vals := lineValues(r); vals == nil {
			t.Errorf("line %d: its path %s does not align with its route %s", n+1, r.path, r.route)
		}
		out = append(out, r)
	}
	return out
}

// TestTheAccessReportReadsProductionsLines holds the report's reading of an access line to
// production's lines (access-production.log, redacted): every line parses into the fields the
// report reads, with the values the line holds, its path aligned with its route.
func TestTheAccessReportReadsProductionsLines(t *testing.T) {
	var lines []string
	for _, section := range fixtureSections(t, "access-production.log") {
		lines = append(lines, section...)
	}
	if len(lines) == 0 {
		t.Fatal("access-production.log holds no line")
	}
	checkReportReads(t, lines)
}

// TestTheAccessReportReadsTheStacksLines holds the report's reading to the stack's own lines
// (access-stack.log: one request of each variant of the committed workload and of each of its
// forms, at the base and at the head): every line parses into the fields the report reads, with
// the values the line holds; each variant's lines name it by their user agent at both; and the
// head's lines of a multi-form route name their read_shape (the boot read's exclude=artifacts
// alone), where the base's lines name none.
func TestTheAccessReportReadsTheStacksLines(t *testing.T) {
	sections := fixtureSections(t, "access-stack.log")
	var w issueReadsWorkload
	if err := readJSONFile("issue-reads-workload.json", &w); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"base", "head"} {
		t.Run(name, func(t *testing.T) {
			read := checkReportReads(t, sections[name])
			byVariant := map[string][]reportLine{}
			for _, r := range read {
				v := variantOfAgent(r.userAgent)
				if v == "" {
					t.Errorf("a line whose user agent %q names no variant", r.userAgent)
				}
				byVariant[v] = append(byVariant[v], r)
			}
			for _, v := range w.Variants {
				lines := byVariant[v.Name]
				if len(lines) == 0 {
					t.Errorf("no line of variant %s", v.Name)
					continue
				}
				for _, r := range lines {
					if r.route != v.Route {
						t.Errorf("a line of %s names route %s, not %s", v.Name, r.route, v.Route)
					}
				}
				shaped := slices.ContainsFunc(lines, func(r reportLine) bool { return r.hasShape })
				if name == "base" && shaped {
					t.Errorf("a base line of %s names a read_shape, which the base's line has no field of", v.Name)
				}
				if name == "head" && v.Route == "/api/v2/issues/{key}" && !v.HiddenQuery {
					want, err := readShapeOfQuery(v.Query)
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range lines {
						if r.readShape != want || r.hasShape != (want != "") {
							t.Errorf("a head line of %s names read_shape %q, and its query %q reads as %q", v.Name, r.readShape, v.Query, want)
						}
					}
				}
				if name == "head" && v.HiddenQuery && len(v.Forms) > 1 && v.Route != "/api/v2/artifacts/{id}/versions" && !shaped {
					t.Errorf("no head line of %s, a route read in %d forms, names its read_shape", v.Name, len(v.Forms))
				}
			}
		})
	}
}

// reportTemplates are the stack's lines by variant and read_shape ("<variant>|<read_shape>"), and
// each variant's first line by its name alone, at the base and at the head, which a row's lines
// are made from.
func reportTemplates(t *testing.T) (base, head map[string]accessLine) {
	t.Helper()
	sections := fixtureSections(t, "access-stack.log")
	read := func(lines []string) map[string]accessLine {
		out := map[string]accessLine{}
		for _, text := range lines {
			l, err := parseAccessLine(text)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{variantOfAgent(l.get("user_agent")) + "|" + l.get("read_shape"), variantOfAgent(l.get("user_agent"))} {
				if _, held := out[key]; !held {
					out[key] = l
				}
			}
		}
		return out
	}
	return read(sections["base"]), read(sections["head"])
}

// withField is l with key set to value, added at its end where l carries no such field.
func withField(l accessLine, key, value string) accessLine {
	c := l.clone()
	if c.has(key) {
		c.set(key, value)
	} else {
		c.fields = append(c.fields, accessField{key: key, value: value})
	}
	return c
}

// reportRowTargets is the targets.json of the report's rows: two issues, a document and a file
// of the first.
var reportRowTargets = issueReadsTargets{
	Issues: map[string]seededIssue{"PRJA-1": {Project: "PRJA"}, "PRJA-2": {Project: "PRJA"}},
	Artifacts: map[string]seededArtifact{
		"doc-1":  {ID: "00000000-0000-4000-8000-000000000001", OwnerKind: "issue", Owner: "PRJA-1", Slug: "doc-1", Filename: "doc-1.md", Newest: 3, Kind: "doc"},
		"file-2": {ID: "00000000-0000-4000-8000-000000000002", OwnerKind: "issue", Owner: "PRJA-1", Slug: "file-2", Filename: "file-2.pdf", Newest: 2, Kind: "file"},
	},
}

// reportStep is one row's step directory: its lines, the backlink count's lines of its log, the
// variants the driver sent, the cohort and, per variant, counts other than the lines' own
// (offered, sent and answered each the variant's count of lines).
type reportStep struct {
	lines     []accessLine
	backlink  []string
	cohort    []string
	counts    map[string]requestCounts
	runFloors map[string]int
	rates     map[string]float64
	// parts is the driver's counts of a part of the v1 issue read, in place of its lines' own.
	parts map[string]requestCounts
	// planned is the driver's planned reads of each part, by cohort issue.
	planned map[string]map[string]int
	// offered is the driver's counts of a cohort issue's requests, by variant.
	offered map[string]map[string]requestCounts
	// unrecorded is whether the driver's record leaves the cohort out.
	unrecorded bool
	healthyAt  string
}

// gen is n lines of variant from the template of its form, each at path with elapsed_ms ms, its
// bytes and the status; of a split variant's part, and with the count_source, where it names them.
type gen struct {
	variant, shape, path      string
	n, elapsed, bytes, status int
	part, source              string
}

var reportWindowStart = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

// add adds the lines of gens, made from the templates of one format, interleaved: the i-th line
// of every gen before the (i+1)-th of any. A head line takes its gen's read_shape, or none.
func (s *reportStep) add(t *testing.T, templates map[string]accessLine, head bool, gens ...gen) {
	t.Helper()
	most := 0
	for _, g := range gens {
		most = max(most, g.n)
	}
	for i := range most {
		for _, g := range gens {
			if i >= g.n {
				continue
			}
			tmpl, ok := templates[g.variant+"|"+g.shape]
			if !ok {
				tmpl, ok = templates[g.variant]
			}
			if !ok {
				t.Fatalf("access-stack.log holds no line of %s", g.variant)
			}
			at := reportWindowStart.Add(time.Duration(len(s.lines)+1) * time.Millisecond)
			l := withField(tmpl, "time", at.Format("2006-01-02T15:04:05.000Z07:00"))
			l = withField(l, "path", g.path)
			l = withField(l, "elapsed_ms", strconv.Itoa(g.elapsed))
			l = withField(l, "bytes", strconv.Itoa(g.bytes))
			l = withField(l, "status", strconv.Itoa(cmp.Or(g.status, 200)))
			if g.part != "" {
				l = withField(l, "user_agent", l.get("user_agent")+"."+g.part)
			}
			if g.source != "" {
				l = withField(l, "count_source", g.source)
			}
			if head {
				if g.shape != "" {
					l = withField(l, "read_shape", g.shape)
				} else {
					l = withoutField(l, "read_shape")
				}
			}
			s.lines = append(s.lines, l)
		}
	}
}

func withoutField(l accessLine, key string) accessLine {
	c := accessLine{}
	for _, f := range l.fields {
		if f.key != key {
			c.fields = append(c.fields, f)
		}
	}
	return c
}

// write writes the step directory: dispatch.log (the backlink count's lines before the access
// lines), meta.json, issue-reads-driver.json, and the workload (the committed one's variants the
// lines name, its cohort the step's), targets.json and forms.json the driver sent.
func (s *reportStep) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	var committed issueReadsWorkload
	if err := readJSONFile("issue-reads-workload.json", &committed); err != nil {
		t.Fatal(err)
	}
	lines, parts := map[string]int64{}, map[string]map[string]requestCounts{}
	var log strings.Builder
	log.WriteString(`time=2026-12-03T11:59:59.000Z level=INFO msg="dispatch: listening" addr=127.0.0.1:0` + "\n")
	for _, l := range s.backlink {
		log.WriteString(l + "\n")
	}
	for _, l := range s.lines {
		variant, part := variantOfAgent(l.get("user_agent")), partOfAgent(l.get("user_agent"))
		lines[variant]++
		if part != "" {
			if parts[variant] == nil {
				parts[variant] = map[string]requestCounts{}
			}
			n := parts[variant][part].Sent + 1
			parts[variant][part] = requestCounts{Offered: n, Sent: n, Answered: n}
		}
		log.WriteString(l.String() + "\n")
	}
	w := issueReadsWorkload{Baseline: committed.Baseline, Factor: committed.Factor, Cohort: s.cohort}
	if w.Cohort == nil {
		w.Cohort = []string{}
	}
	driver := driverFile{WindowStart: reportWindowStart.Format(time.RFC3339Nano), WindowEnd: reportWindowStart.Add(30 * time.Minute).Format(time.RFC3339Nano),
		DrainedAt: reportWindowStart.Add(30*time.Minute + time.Second).Format(time.RFC3339Nano), HealthyAt: s.healthyAt}
	for _, v := range committed.Variants {
		n, sent := lines[v.Name]
		counts, given := s.counts[v.Name]
		if !sent && !given {
			continue
		}
		w.Variants = append(w.Variants, v)
		if !given {
			counts = requestCounts{Offered: n, Sent: n, Answered: n}
		}
		rate, configured := s.rates[v.Name]
		if !configured {
			rate = float64(max(counts.Offered, 1)) / 1800
		}
		record := driverRecord{Name: v.Name, Route: v.Route, UserAgent: v.UserAgent,
			RatePerSecond: rate, ExpectedStatus: v.ExpectedStatus, RunFloorRequests: s.runFloors[v.Name], requestCounts: counts, Parts: parts[v.Name]}
		if v.Name == v1IssueVariant {
			for part, counts := range s.parts {
				record.Parts[part] = counts
			}
		}
		driver.Variants = append(driver.Variants, record)
	}
	for _, key := range s.cohort {
		if !s.unrecorded {
			driver.Cohort = append(driver.Cohort, cohortRecord{Issue: key, ByVariant: s.offered[key], PlannedParts: s.planned[key]})
		}
	}
	meta := map[string]string{"window_start": driver.WindowStart, "window_end": driver.WindowEnd}
	forms := issueReadsForms{Choices: []formChoice{}}
	for name, v := range map[string]any{"meta.json": meta, "issue-reads-driver.json": driver, "workload.json": w, "targets.json": reportRowTargets, "forms.json": forms} {
		if err := writeJSONOut(filepath.Join(dir, name), v, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "dispatch.log"), []byte(log.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// reportOf is the report the run wrote into the step directory.
func reportOf(t *testing.T, dir string) issueReadsReportFile {
	t.Helper()
	var rep issueReadsReportFile
	if err := readJSONFile(filepath.Join(dir, "issue-reads-report.json"), &rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

func reportRowNamed(rep issueReadsReportFile, kind, name string) (reportRow, bool) {
	for _, r := range rep.Rows {
		if r.Kind == kind && r.Name == name {
			return r, true
		}
	}
	return reportRow{}, false
}

// checksOn are the checks of the report's verdicts on subject, in the report's order, and those of
// them that fail.
func checksOn(rep issueReadsReportFile, subject string) (checks, failing []string) {
	for _, v := range rep.Verdicts {
		if v.Subject == subject {
			checks = append(checks, v.Check)
			if !v.Pass {
				failing = append(failing, v.String())
			}
		}
	}
	return checks, failing
}

// TestTheAccessReportJudgesEachLimit holds the report (plan task 6 step 4) to each limit, each row
// judged by the report's exit verdict over a step directory of the stack's own lines
// (access-stack.log's lines of each variant, at the base's line format or the head's): a route's
// p95 300 ms passes and 301 fails; p99 1,000 passes and 1,001 fails; 1 5xx in 1,000 requests of a
// route passes and 2 fail; a 404, or any status below 500 other than the variant's expected one,
// fails; an achieved rate more than 5% under the offered rate fails and 5% under passes; a sent
// request with no access line fails; a cohort issue's p99 of 1,001 fails among a variant whose own
// p99 passes, the 21st issue's as the first's and one part's where its v1 reads as a whole hold it,
// and no cohort issue needs a minimum of reads; the boot read's p99 of 51 fails and 50 passes; a slow
// variant under a route whose own row passes is printed as figures and fails no limit; interleaved
// boot and children lines of one route, of different times, are judged apart in the base's
// format, by user agent, and in the head's, by user agent with the read_shape cross-check, and
// pass; a head line whose user agent names the boot read with another read_shape fails; a slow
// include=text form among many fast plain v2 artifact rows is printed as figures and fails no
// limit; download lines are a row of figures beside the file store's sentence, and their route
// still holds them; GET /api/v1/projects/{key}/artifacts at p95 5,500 ms among fast lines of the
// Documents family passes, its rows reported and judged only with the family, and fails the
// family's p95 among too few; the paged v2 project list and a route outside the family keep their
// own limits; 2 5xx in 1,000 lines of the family fail and 1 passes; and each row's largest wire
// bytes is the largest bytes field of its lines. The fill window (-fill) gives its fill's passes and
// the time its fill ended, by the log's lines of the definition the process holds, and its lines
// are judged by the same limits; it fails where the fill did not end in it or ended before it, and
// where the definition that ended is not the one the process holds; it fails no variant its rate
// expected less than one request of; a window after the fill passes where the fill ended before
// its start and fails where it ended after. The v1 issue read's reads at the present and at a cut are
// each held to the route's limits where the route as a whole meets them, and to one read at least; the
// fill window gives its first request's time after the first healthy answer and, for each largest
// issue, its reads before its count was stored under the definition the process holds. A failing row's
// report names the check it fails.
func TestTheAccessReportJudgesEachLimit(t *testing.T) {
	base, head := reportTemplates(t)
	const (
		summary  = "/api/v1/issues/PRJA-1/summary"
		issue1   = "/api/v1/issues/PRJA-1"
		issue2   = "/api/v1/issues/PRJA-2"
		v2issue  = "/api/v2/issues/PRJA-1"
		v2row    = "/api/v2/artifacts/00000000-0000-4000-8000-000000000001"
		download = "/api/v1/artifacts/00000000-0000-4000-8000-000000000002/versions/2"
		boot     = "exclude=artifacts"
		children = "exclude=artifacts;include=children"
		legacy   = "/api/v1/projects/PRJA/artifacts"
		v2list   = "/api/v2/projects/PRJA/artifacts"
	)
	// The backlink count's lines of the head's log: the definition registered, the passes of its
	// fill, and the end of a definition's fill at a time.
	definition, other := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	registered := func(d string) string {
		return `time=2026-12-03T11:59:59.000Z level=INFO msg="dispatch: backlink count definition registered" process=p-1 definition=` + d + ` build=b catalog=c`
	}
	const passes = `time=2026-12-03T11:59:59.000Z level=INFO msg="dispatch: backlink count fill passes" passes=2 setting=DISPATCH_BACKLINK_COUNT_PASSES value=2 shared_pool=40`
	ended := func(at, d string) string {
		return `time=` + at + ` level=INFO msg="dispatch: backlink count fill ended" process=p-1 definition=` + d
	}
	stored := func(at, d, issue string) string {
		return `time=` + at + ` level=INFO msg="dispatch: backlink count stored" process=p-1 definition=` + d + ` issue=` + issue + ` generation=1 oldest_mark_at=none claimed_at=` + at + ` committed_at=` + at
	}
	type row struct {
		name string
		head bool
		gens []gen
		// fill is whether the step is the fill window (-fill), and backlink the backlink count's
		// lines of its log.
		fill     bool
		backlink []string
		// cohort and counts, where the row sets them.
		cohort    []string
		counts    map[string]requestCounts
		runFloors map[string]int
		rates     map[string]float64
		// parts, planned and healthyAt are the driver's counts of a part beside its lines' own, its
		// planned reads of each part by cohort issue, and the first healthy answer it waited for, where
		// the row sets them.
		parts     map[string]requestCounts
		planned   map[string]map[string]int
		healthyAt string
		// fails is the check and the subject the report fails, "" for a row that passes.
		fails, subject string
		check          func(t *testing.T, rep issueReadsReportFile)
		// offered is the driver's counts of a cohort issue's requests, by variant; unrecorded is
		// whether the driver's record leaves the cohort out.
		offered    map[string]map[string]requestCounts
		unrecorded bool
		// md are texts ISSUE-READS.md holds, and printed texts the report prints, where the row
		// names any.
		md, printed []string
	}
	// familyPasses holds the Documents family's row to its own p95, p99 and 5xx verdicts, each
	// passing.
	familyPasses := func(t *testing.T, rep issueReadsReportFile) {
		t.Helper()
		if checks, failing := checksOn(rep, "family Documents"); !slices.Equal(checks, []string{"p95", "p99", "5xx"}) || len(failing) > 0 {
			t.Errorf("the family's verdicts are %v, %v failing: want p95, p99 and 5xx, each passing", checks, failing)
		}
	}
	// judgedWithFamily holds the legacy project list's route row, its variant's row and the rows of
	// the forms named to no p95, p99 or 5xx verdict of their own, each naming the family that
	// judges its lines, and its variant to its status, rate and lines verdicts.
	judgedWithFamily := func(t *testing.T, rep issueReadsReportFile, forms ...string) {
		t.Helper()
		subjects := map[string]reportRow{}
		subjects["route GET /api/v1/projects/{key}/artifacts"], _ = reportRowNamed(rep, "route", "GET /api/v1/projects/{key}/artifacts")
		subjects["variant v1-project-artifacts"], _ = reportRowNamed(rep, "variant", "v1-project-artifacts")
		for _, form := range forms {
			subjects["form v1-project-artifacts "+form], _ = reportRowNamed(rep, "form", "v1-project-artifacts "+form)
		}
		for subject, r := range subjects {
			if r.JudgedWith != "family Documents" {
				t.Errorf("the row of %s is judged with %q, want family Documents", subject, r.JudgedWith)
			}
			checks, _ := checksOn(rep, subject)
			if want := []string{"status", "rate", "lines"}; subject == "variant v1-project-artifacts" && !slices.Equal(checks, want) ||
				subject != "variant v1-project-artifacts" && len(checks) > 0 {
				t.Errorf("%s holds the verdicts %v: want no p95, p99 or 5xx of its own", subject, checks)
			}
		}
	}
	rows := []row{
		{name: "p95 of 300 ms passes", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 949, elapsed: 10}, {variant: "v1-issue-summary", path: summary, n: 51, elapsed: 300}}},
		{name: "p95 of 301 ms fails", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 949, elapsed: 10}, {variant: "v1-issue-summary", path: summary, n: 51, elapsed: 301}},
			fails: "p95", subject: "route GET /api/v1/issues/{key}/summary"},
		{name: "p99 of 1,000 ms passes", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 989, elapsed: 10}, {variant: "v1-issue-summary", path: summary, n: 11, elapsed: 1000}}},
		{name: "p99 of 1,001 ms fails", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 989, elapsed: 10}, {variant: "v1-issue-summary", path: summary, n: 11, elapsed: 1001}},
			fails: "p99", subject: "route GET /api/v1/issues/{key}/summary"},
		{name: "1 5xx in 1,000 requests of a route passes", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 999, elapsed: 10}, {variant: "v1-issue-summary", path: summary, n: 1, elapsed: 10, status: 500}}},
		{name: "2 5xx in 1,000 requests of a route fail", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 998, elapsed: 10}, {variant: "v1-issue-summary", path: summary, n: 2, elapsed: 10, status: 503}},
			fails: "5xx", subject: "route GET /api/v1/issues/{key}/summary"},
		{name: "a 404 fails", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 999, elapsed: 10}, {variant: "v1-issue-summary", path: summary, n: 1, elapsed: 10, status: 404}},
			fails: "status", subject: "variant v1-issue-summary"},
		{name: "a status below 500 other than a recorded miss's expected 404 fails", gens: []gen{
			{variant: "v1-project-artifact-miss", path: "/api/v1/projects/PRJA/artifacts/doc-9", n: 99, elapsed: 2, status: 404},
			{variant: "v1-project-artifact-miss", path: "/api/v1/projects/PRJA/artifacts/doc-9", n: 1, elapsed: 2, status: 200}},
			fails: "status", subject: "variant v1-project-artifact-miss"},
		{name: "a recorded miss answering its expected 404 passes", gens: []gen{
			{variant: "v1-project-artifact-miss", path: "/api/v1/projects/PRJA/artifacts/doc-9", n: 100, elapsed: 2, status: 404}}},
		{name: "an achieved rate 5% under the offered passes", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 950, elapsed: 10}},
			counts: map[string]requestCounts{"v1-issue-summary": {Offered: 1000, Sent: 950, Answered: 950, Dropped: 50}}},
		{name: "an achieved rate more than 5% under the offered fails", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 949, elapsed: 10}},
			counts: map[string]requestCounts{"v1-issue-summary": {Offered: 1000, Sent: 949, Answered: 949, Dropped: 51}},
			fails:  "rate", subject: "variant v1-issue-summary"},
		{name: "a sent request with no access line fails", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 999, elapsed: 10}},
			counts: map[string]requestCounts{"v1-issue-summary": {Offered: 1000, Sent: 1000, Answered: 1000}},
			fails:  "lines", subject: "variant v1-issue-summary"},
		{name: "a variant with a rate and no request offered fails", gens: []gen{{variant: "v1-issue-summary", path: summary, n: 10, elapsed: 10}},
			counts: map[string]requestCounts{"v1-issue-steps": {}},
			fails:  "rate", subject: "variant v1-issue-steps"},
		{name: "a per-run floor leaves the configured rate and newest-window floor distinct",
			gens:      []gen{{variant: "v2-artifact", path: v2row, n: 30, elapsed: 5}},
			runFloors: map[string]int{"v2-artifact": 30},
			rates:     map[string]float64{"v2-artifact": 0.0001},
			check: func(t *testing.T, rep issueReadsReportFile) {
				if len(rep.Rates) != 1 || rep.Rates[0].RunFloorRequests != 30 || rep.Rates[0].RatePerSecond != 0.0001 ||
					!strings.HasPrefix(rep.Rates[0].Window, windowRecent) {
					t.Errorf("rates %+v, want run floor 30, configured rate 0.0001/s and the newest count window", rep.Rates)
				}
			}},
		{name: "a cohort issue's p99 of 1,001 ms fails though its variant's passes", cohort: []string{"PRJA-1"}, gens: []gen{
			{variant: "v1-issue-read", path: issue2, n: 1000, elapsed: 10},
			{variant: "v1-issue-read", path: issue1, n: 98, elapsed: 10}, {variant: "v1-issue-read", path: issue1, n: 2, elapsed: 1001}},
			fails: "cohort-p99", subject: "cohort PRJA-1",
			check: func(t *testing.T, rep issueReadsReportFile) {
				if r, _ := reportRowNamed(rep, "variant", "v1-issue-read"); r.P99 != 10 {
					t.Errorf("the variant's own p99 is %d ms, want 10: the row must fail on the cohort issue alone", r.P99)
				}
			}},
		{name: "a cohort issue's p99 of 1,000 ms passes", cohort: []string{"PRJA-1"}, gens: []gen{
			{variant: "v1-issue-read", path: issue2, n: 1000, elapsed: 10},
			{variant: "v1-issue-read", path: issue1, n: 98, elapsed: 10}, {variant: "v1-issue-read", path: issue1, n: 2, elapsed: 1000}}},
		{name: "a cohort issue of 29 v1 issue reads passes: no row needs a minimum of reads", cohort: []string{"PRJA-1"}, gens: []gen{{variant: "v1-issue-read", path: issue1, n: 29, elapsed: 10}},
			check: func(t *testing.T, rep issueReadsReportFile) {
				if checks, _ := checksOn(rep, "cohort PRJA-1"); !slices.Equal(checks, []string{"cohort-p99", "cohort-p99"}) {
					t.Errorf("the cohort issue's verdicts are %v, want its two p99 verdicts alone", checks)
				}
			}},
		{name: "the 21st cohort issue's p99 of 1,001 ms fails as the first's does",
			cohort: []string{"PRJB-1", "PRJB-2", "PRJB-3", "PRJB-4", "PRJB-5", "PRJB-6", "PRJB-7", "PRJB-8", "PRJB-9", "PRJB-10",
				"PRJB-11", "PRJB-12", "PRJB-13", "PRJB-14", "PRJB-15", "PRJB-16", "PRJB-17", "PRJB-18", "PRJB-19", "PRJB-20", "PRJA-1"},
			gens: []gen{
				{variant: "v1-issue-read", path: issue2, n: 1000, elapsed: 10},
				{variant: "v1-issue-read", path: issue1, n: 98, elapsed: 10}, {variant: "v1-issue-read", path: issue1, n: 2, elapsed: 1001}},
			fails: "cohort-p99", subject: "cohort PRJA-1"},
		{name: "a slow variant under a route whose own row passes is printed as figures and fails no limit",
			gens: []gen{{variant: "v2-boot-read", path: v2issue, n: 980, elapsed: 5}, {variant: "v2-children-read", path: v2issue, n: 20, elapsed: 400}},
			check: func(t *testing.T, rep issueReadsReportFile) {
				c, _ := reportRowNamed(rep, "variant", "v2-children-read")
				r, _ := reportRowNamed(rep, "route", "GET /api/v2/issues/{key}")
				if c.P95 != 400 || !c.Figure || r.P95 > limitP95Ms {
					t.Errorf("the children read's row: p95 %d, figures only %t; the route's p95 %d: want 400 printed as figures, the route passing", c.P95, c.Figure, r.P95)
				}
				if checks, _ := checksOn(rep, "variant v2-children-read"); !slices.Equal(checks, []string{"status", "rate", "lines"}) {
					t.Errorf("the children read holds the verdicts %v, want its status, rate and lines alone", checks)
				}
			}},
		{name: "the boot read's p99 of 51 ms fails", gens: []gen{{variant: "v2-boot-read", path: v2issue, n: 98, elapsed: 5}, {variant: "v2-boot-read", path: v2issue, n: 2, elapsed: 51}},
			fails: "p99", subject: "variant v2-boot-read"},
		{name: "the boot read's p99 of 50 ms passes", gens: []gen{{variant: "v2-boot-read", path: v2issue, n: 98, elapsed: 5}, {variant: "v2-boot-read", path: v2issue, n: 2, elapsed: 50}}},
		{name: "interleaved boot and children lines are judged apart by user agent at the base",
			gens: []gen{{variant: "v2-boot-read", path: v2issue, n: 200, elapsed: 5}, {variant: "v2-children-read", path: v2issue, n: 200, elapsed: 200}},
			check: func(t *testing.T, rep issueReadsReportFile) {
				b, _ := reportRowNamed(rep, "variant", "v2-boot-read")
				c, _ := reportRowNamed(rep, "variant", "v2-children-read")
				r, _ := reportRowNamed(rep, "route", "GET /api/v2/issues/{key}")
				if b.Count != 200 || b.P99 != 5 || c.Count != 200 || c.P99 != 200 || r.P99 != 200 {
					t.Errorf("boot %d lines p99 %d, children %d p99 %d, route p99 %d: want 200 at 5 ms and 200 at 200 ms, apart, the route's 200", b.Count, b.P99, c.Count, c.P99, r.P99)
				}
			}},
		{name: "interleaved boot and children lines are judged apart by user agent and read_shape at the head", head: true,
			gens: []gen{{variant: "v2-boot-read", shape: boot, path: v2issue, n: 200, elapsed: 5}, {variant: "v2-children-read", shape: children, path: v2issue, n: 200, elapsed: 200}},
			check: func(t *testing.T, rep issueReadsReportFile) {
				b, _ := reportRowNamed(rep, "variant", "v2-boot-read")
				c, _ := reportRowNamed(rep, "variant", "v2-children-read")
				if !rep.HeadFormat || b.P99 != 5 || c.P99 != 200 {
					t.Errorf("head format %t, boot p99 %d, children p99 %d: want the head's lines judged apart, 5 and 200", rep.HeadFormat, b.P99, c.P99)
				}
			}},
		{name: "a head line whose user agent names the boot read with another read_shape fails", head: true,
			gens:  []gen{{variant: "v2-boot-read", shape: boot, path: v2issue, n: 199, elapsed: 5}, {variant: "v2-boot-read", shape: children, path: v2issue, n: 1, elapsed: 5}},
			fails: "read_shape", subject: "variant v2-boot-read"},
		{name: "a slow include=text form among fast plain rows of one path is printed as figures and fails no limit", head: true,
			gens: []gen{{variant: "v2-artifact", path: v2row, n: 1000, elapsed: 5}, {variant: "v2-artifact", shape: "include=text", path: v2row, n: 98, elapsed: 5}, {variant: "v2-artifact", shape: "include=text", path: v2row, n: 2, elapsed: 1001}},
			check: func(t *testing.T, rep issueReadsReportFile) {
				r, _ := reportRowNamed(rep, "route", "GET /api/v2/artifacts/{id}")
				f, _ := reportRowNamed(rep, "form", "v2-artifact include=text")
				if r.Count != 1100 || r.P99 > limitP99Ms || f.P99 != 1001 || !f.Figure {
					t.Errorf("the path's %d lines p99 %d; the form's p99 %d, figures only %t: want the path to pass and the form's 1001 printed as figures", r.Count, r.P99, f.P99, f.Figure)
				}
				if checks, _ := checksOn(rep, "form v2-artifact include=text"); len(checks) > 0 {
					t.Errorf("the form holds the verdicts %v, want none", checks)
				}
			}},
		{name: "the same lines at the base, which names no form, pass", gens: []gen{{variant: "v2-artifact", path: v2row, n: 1098, elapsed: 5}, {variant: "v2-artifact", path: v2row, n: 2, elapsed: 1001}}},
		{name: "download lines are a row of their own", head: true,
			gens:  []gen{{variant: "v1-artifact-version", path: download, n: 100, elapsed: 900}, {variant: "v1-artifact-version", shape: "blocks=true", path: "/api/v1/artifacts/00000000-0000-4000-8000-000000000001/versions/2", n: 100, elapsed: 5}},
			fails: "p95", subject: "route GET /api/v1/artifacts/{id}/versions/{number}",
			check: func(t *testing.T, rep issueReadsReportFile) {
				d, _ := reportRowNamed(rep, "download", "downloads")
				v, _ := reportRowNamed(rep, "variant", "v1-artifact-version")
				if d.Count != 100 || !d.Figure || v.Count != 100 || v.P99 != 5 {
					t.Errorf("downloads %d lines (figures only %t), the variant's other lines %d at p99 %d: want the file's 100 versions, printed as figures, apart from the document's 100", d.Count, d.Figure, v.Count, v.P99)
				}
				if checks, _ := checksOn(rep, "downloads"); len(checks) > 0 {
					t.Errorf("the downloads row holds the verdicts %v, want none", checks)
				}
				if !strings.Contains(rep.FileStore, "local S3-compatible server") {
					t.Errorf("the report's file store sentence is %q", rep.FileStore)
				}
			}},
		{name: "the legacy project list at p95 5,500 ms among fast lines of its family passes, judged only with the family", head: true,
			gens: []gen{
				{variant: "v1-project-artifacts", path: legacy, n: 94, elapsed: 5, bytes: 2000},
				{variant: "v1-project-artifacts", shape: "as_of=set", path: legacy, n: 6, elapsed: 5500, bytes: 9000},
				{variant: "v2-artifact", path: v2row, n: 900, elapsed: 5, bytes: 700}},
			md: []string{
				"| GET /api/v1/projects/{key}/artifacts (judged only with family Documents) | 100 | 5 | 5500 | 5500 | 0 | 9000 | 200×100 |",
				"| Name | Count | p50 ms | p95 ms | p99 ms | 5xx | Largest wire bytes (gzip where the client asked) | Statuses |",
				"## Families", "| Documents | 1000 | 5 | 5 | 5 | 0 | 9000 | 200×1000 |",
				"| Route | Lines |\n| --- | --- |\n| GET /api/v1/projects/{key}/artifacts | 100 |\n| GET /api/v2/artifacts/{id} | 900 |\n",
			},
			check: func(t *testing.T, rep issueReadsReportFile) {
				r, _ := reportRowNamed(rep, "route", "GET /api/v1/projects/{key}/artifacts")
				if r.Count != 100 || r.P95 != 5500 || r.P99 != 5500 || r.MaxBytes != 9000 {
					t.Errorf("the legacy project list's row: %d lines, p95 %d ms, p99 %d ms, largest %d bytes: want 100, 5500, 5500 and 9000", r.Count, r.P95, r.P99, r.MaxBytes)
				}
				f, _ := reportRowNamed(rep, "family", "Documents")
				if f.Count != 1000 || f.P95 != 5 || f.P99 != 5 || f.MaxBytes != 9000 {
					t.Errorf("the family's row: %d lines, p95 %d ms, p99 %d ms, largest %d bytes: want 1000, 5, 5 and 9000", f.Count, f.P95, f.P99, f.MaxBytes)
				}
				if want := map[string]int{"GET /api/v1/projects/{key}/artifacts": 100, "GET /api/v2/artifacts/{id}": 900}; !maps.Equal(f.Members, want) {
					t.Errorf("the family's members are %v, want %v", f.Members, want)
				}
				familyPasses(t, rep)
				judgedWithFamily(t, rep, "(none)", "as_of=set")
			}},
		{name: "the slow legacy project list among too few fast lines of its family fails the family's p95",
			gens: []gen{
				{variant: "v1-project-artifacts", path: legacy, n: 94, elapsed: 5},
				{variant: "v1-project-artifacts", path: legacy, n: 6, elapsed: 5500},
				{variant: "v2-artifact", path: v2row, n: 10, elapsed: 5}},
			fails: "p95", subject: "family Documents",
			check: func(t *testing.T, rep issueReadsReportFile) {
				for _, v := range rep.Verdicts {
					if !v.Pass && v.Subject != "family Documents" {
						t.Errorf("a verdict other than the family's fails: %s", v)
					}
				}
				judgedWithFamily(t, rep)
			}},
		{name: "the slow paged v2 project list fails its own p95 though its family passes",
			gens: []gen{
				{variant: "v2-project-artifacts", path: v2list, n: 94, elapsed: 5},
				{variant: "v2-project-artifacts", path: v2list, n: 6, elapsed: 5500},
				{variant: "v2-artifact", path: v2row, n: 900, elapsed: 5}},
			fails: "p95", subject: "route GET /api/v2/projects/{key}/artifacts",
			check: func(t *testing.T, rep issueReadsReportFile) {
				if r, _ := reportRowNamed(rep, "route", "GET /api/v2/projects/{key}/artifacts"); r.JudgedWith != "" {
					t.Errorf("the paged v2 project list is judged with %q, want its own limits", r.JudgedWith)
				}
				familyPasses(t, rep)
			}},
		{name: "a slow route outside the family fails its own p95, and the family's row holds none of its lines",
			gens: []gen{
				{variant: "v1-issue-summary", path: summary, n: 94, elapsed: 10},
				{variant: "v1-issue-summary", path: summary, n: 6, elapsed: 5500},
				{variant: "v2-artifact", path: v2row, n: 50, elapsed: 5}},
			fails: "p95", subject: "route GET /api/v1/issues/{key}/summary",
			check: func(t *testing.T, rep issueReadsReportFile) {
				f, _ := reportRowNamed(rep, "family", "Documents")
				if want := map[string]int{"GET /api/v2/artifacts/{id}": 50}; f.Count != 50 || !maps.Equal(f.Members, want) {
					t.Errorf("the family's row: %d lines of %v, want 50 of %v", f.Count, f.Members, want)
				}
				familyPasses(t, rep)
			}},
		{name: "2 5xx in 1,000 lines of the family fail, all of them the legacy project list's, which is not judged alone",
			gens: []gen{
				{variant: "v1-project-artifacts", path: legacy, n: 98, elapsed: 5},
				{variant: "v1-project-artifacts", path: legacy, n: 2, elapsed: 5, status: 500},
				{variant: "v2-artifact", path: v2row, n: 900, elapsed: 5}},
			fails: "5xx", subject: "family Documents",
			check: func(t *testing.T, rep issueReadsReportFile) {
				if r, _ := reportRowNamed(rep, "route", "GET /api/v1/projects/{key}/artifacts"); r.Count5xx != 2 {
					t.Errorf("the legacy project list's row reports %d 5xx, want 2", r.Count5xx)
				}
				for _, v := range rep.Verdicts {
					if !v.Pass && (v.Subject != "family Documents" || v.Check != "5xx") {
						t.Errorf("a verdict other than the family's 5xx fails: %s", v)
					}
				}
				judgedWithFamily(t, rep)
			}},
		{name: "1 5xx in 1,000 lines of the family passes, though it is 1 in 100 of the legacy project list's",
			gens: []gen{
				{variant: "v1-project-artifacts", path: legacy, n: 99, elapsed: 5},
				{variant: "v1-project-artifacts", path: legacy, n: 1, elapsed: 5, status: 500},
				{variant: "v2-artifact", path: v2row, n: 900, elapsed: 5}},
			check: func(t *testing.T, rep issueReadsReportFile) {
				r, _ := reportRowNamed(rep, "route", "GET /api/v1/projects/{key}/artifacts")
				f, _ := reportRowNamed(rep, "family", "Documents")
				if r.Count5xx != 1 || f.Count5xx != 1 || f.Count != 1000 {
					t.Errorf("the legacy project list reports %d 5xx, the family %d of %d: want 1, and 1 of 1000", r.Count5xx, f.Count5xx, f.Count)
				}
				familyPasses(t, rep)
				judgedWithFamily(t, rep)
			}},
		{name: "each row's largest wire bytes is the largest bytes field of its lines", cohort: []string{"PRJA-1"},
			gens: []gen{
				{variant: "v1-issue-summary", path: summary, n: 99, elapsed: 10, bytes: 300},
				{variant: "v1-issue-summary", path: summary, n: 1, elapsed: 10, bytes: 4000},
				{variant: "v1-issue-read", path: issue1, n: 30, elapsed: 10, bytes: 3000},
				{variant: "v2-artifact", path: v2row, n: 10, elapsed: 5, bytes: 700},
				{variant: "v2-artifact", path: v2row, n: 1, elapsed: 5, bytes: 6000}},
			md: []string{"| GET /api/v1/issues/{key}/summary | 100 | 10 | 10 | 10 | 0 | 4000 | 200×100 |"},
			check: func(t *testing.T, rep issueReadsReportFile) {
				for _, c := range []struct {
					kind, name string
					want       int
				}{
					{"route", "GET /api/v1/issues/{key}/summary", 4000}, {"variant", "v1-issue-summary", 4000},
					{"route", "GET /api/v1/issues/{key}", 3000}, {"variant", "v1-issue-read", 3000},
					{"route", "GET /api/v2/artifacts/{id}", 6000}, {"variant", "v2-artifact", 6000},
					{"family", "Documents", 6000}, {"cohort-v1", "PRJA-1", 3000}, {"cohort-all", "PRJA-1", 6000},
				} {
					if r, ok := reportRowNamed(rep, c.kind, c.name); !ok || r.MaxBytes != c.want {
						t.Errorf("%s %s: largest %d bytes (row present %t), want %d", c.kind, c.name, r.MaxBytes, ok, c.want)
					}
				}
			}},
		{name: "the fill window gives its fill's passes and the time it ended, inside the window", fill: true,
			backlink: []string{registered(definition), passes, ended("2026-12-03T12:00:00.050Z", definition)},
			gens:     []gen{{variant: "v2-boot-read", path: v2issue, n: 100, elapsed: 5}},
			md:       []string{"This is the fill window: the backlink count's fill of definition " + definition + ", 2 passes at once, ended at 2026-12-03T12:00:00.05Z."},
			printed:  []string{"issue-reads-report: This is the fill window: the backlink count's fill of definition " + definition + ", 2 passes at once, ended at 2026-12-03T12:00:00.05Z."},
			check: func(t *testing.T, rep issueReadsReportFile) {
				want := &reportFill{Window: "fill", Definition: definition, Passes: 2, EndedAt: "2026-12-03T12:00:00.05Z", FirstRequestAt: "2026-12-03T11:59:59.996Z"}
				if !reflect.DeepEqual(rep.Fill, want) {
					t.Errorf("the report's fill is %+v, want %+v", rep.Fill, want)
				}
				if checks, failing := checksOn(rep, fillSubject); !slices.Equal(checks, []string{"fill"}) || len(failing) > 0 {
					t.Errorf("the fill's verdicts are %v, %v failing: want one fill verdict, passing", checks, failing)
				}
			}},
		{name: "the fill window's boot read p99 of 51 ms fails", fill: true,
			backlink: []string{registered(definition), ended("2026-12-03T12:00:00.050Z", definition)},
			gens:     []gen{{variant: "v2-boot-read", path: v2issue, n: 98, elapsed: 5}, {variant: "v2-boot-read", path: v2issue, n: 2, elapsed: 51}},
			fails:    "p99", subject: "variant v2-boot-read"},
		{name: "a fill window whose fill did not end in it fails", fill: true,
			backlink: []string{registered(definition), passes},
			gens:     []gen{{variant: "v2-boot-read", path: v2issue, n: 100, elapsed: 5}},
			fails:    "fill", subject: fillSubject,
			md: []string{"This is the fill window: the backlink count's fill of definition " + definition + ", 2 passes at once, did not end in it."}},
		{name: "a fill window whose fill ended before its start fails", fill: true,
			backlink: []string{registered(definition), ended("2026-12-03T11:59:59.500Z", definition)},
			gens:     []gen{{variant: "v2-boot-read", path: v2issue, n: 100, elapsed: 5}},
			fails:    "fill", subject: fillSubject},
		{name: "the end of a definition the process no longer holds is no end of the fill window's fill", fill: true,
			backlink: []string{registered(other), ended("2026-12-03T12:00:00.020Z", other), registered(definition)},
			gens:     []gen{{variant: "v2-boot-read", path: v2issue, n: 100, elapsed: 5}},
			fails:    "fill", subject: fillSubject},
		{name: "the fill window fails no variant its rate expected less than one request of", fill: true,
			cohort:   []string{"PRJA-1"},
			backlink: []string{registered(definition), ended("2026-12-03T12:00:00.003Z", definition)},
			gens:     []gen{{variant: "v1-issue-read", path: issue1, n: 5, elapsed: 10}},
			counts:   map[string]requestCounts{"v1-issue-steps": {}},
			rates:    map[string]float64{"v1-issue-steps": 0.0001},
			check: func(t *testing.T, rep issueReadsReportFile) {
				for _, want := range []struct{ check, subject, detail string }{
					{"rate", "variant v1-issue-steps", "a rate of 0.0001/s expects 0.18 requests in the fill window's 30m0s, and none was offered"},
				} {
					if !slices.ContainsFunc(rep.Verdicts, func(v reportVerdict) bool {
						return v.Pass && v.Check == want.check && v.Subject == want.subject && v.Detail == want.detail
					}) {
						t.Errorf("the report holds no passing %s verdict of %s that says %q: %v", want.check, want.subject, want.detail, rep.Verdicts)
					}
				}
			}},
		{name: "a window after the fill passes where the fill ended before its start",
			backlink: []string{registered(definition), passes, ended("2026-12-03T11:59:59.500Z", definition)},
			gens:     []gen{{variant: "v2-boot-read", path: v2issue, n: 100, elapsed: 5}},
			md:       []string{"The backlink count's fill of definition " + definition + ", 2 passes at once, ended at 2026-12-03T11:59:59.5Z, before this window."},
			printed:  []string{"issue-reads-report: The backlink count's fill of definition " + definition + ", 2 passes at once, ended at 2026-12-03T11:59:59.5Z, before this window."},
			check: func(t *testing.T, rep issueReadsReportFile) {
				if rep.Fill == nil || rep.Fill.Window != "after" {
					t.Errorf("the report's fill is %+v, want a window after the fill", rep.Fill)
				}
			}},
		{name: "the v1 issue read's cut part fails its p95 where the route holds it", head: true,
			gens: []gen{{variant: "v1-issue-read", part: partPresent, source: "stored", path: issue1, n: 1000, elapsed: 10},
				{variant: "v1-issue-read", part: partCut, path: issue1, n: 90, elapsed: 10}, {variant: "v1-issue-read", part: partCut, path: issue1, n: 10, elapsed: 301}},
			fails: "p95", subject: "part v1-issue-read cut"},
		{name: "the v1 issue read's present part fails its p99 where the route holds it, and each count_source has a row that is a figure", head: true,
			gens: []gen{{variant: "v1-issue-read", part: partCut, path: issue1, n: 1000, elapsed: 10},
				{variant: "v1-issue-read", part: partPresent, source: "stored", path: issue1, n: 98, elapsed: 10}, {variant: "v1-issue-read", part: partPresent, source: "live", path: issue1, n: 2, elapsed: 1001}},
			fails: "p99", subject: "part v1-issue-read present",
			check: func(t *testing.T, rep issueReadsReportFile) {
				for name, count := range map[string]int{"v1-issue-read count_source=stored": 98, "v1-issue-read count_source=live": 2} {
					if got, ok := reportRowNamed(rep, "count-source", name); !ok || got.Count != count || !got.Figure {
						t.Errorf("the row of %s is %+v (found %t), want a figure of %d lines", name, got, ok, count)
					}
				}
			}},
		{name: "a part of the v1 issue read with no read fails", head: true,
			gens:  []gen{{variant: "v1-issue-read", part: partCut, path: issue1, n: 100, elapsed: 10}},
			parts: map[string]requestCounts{partPresent: {}},
			fails: "part", subject: "part v1-issue-read present"},
		{name: "a cohort issue's reads at the present fail their p99 where all its v1 reads and the whole part hold it", head: true, cohort: []string{"PRJA-1"},
			gens: []gen{{variant: "v1-issue-read", part: partCut, path: issue1, n: 1000, elapsed: 10}, {variant: "v1-issue-read", part: partPresent, path: issue2, n: 1000, elapsed: 10},
				{variant: "v1-issue-read", part: partPresent, path: issue1, n: 49, elapsed: 10}, {variant: "v1-issue-read", part: partPresent, path: issue1, n: 1, elapsed: 1001}},
			fails: "cohort-p99", subject: "cohort PRJA-1",
			check: func(t *testing.T, rep issueReadsReportFile) {
				if checks, failing := checksOn(rep, "cohort PRJA-1"); len(checks) != 4 || len(failing) != 1 {
					t.Errorf("the cohort issue's verdicts are %v, %v failing: want its two parts, its v1 reads and all its reads, the part at the present alone failing", checks, failing)
				}
			}},
		{name: "a cohort issue's part whose plan holds no read is reported as none planned and fails nothing", head: true, cohort: []string{"PRJA-1"},
			gens:    []gen{{variant: "v1-issue-read", part: partCut, path: issue2, n: 100, elapsed: 10}, {variant: "v1-issue-read", part: partPresent, path: issue1, n: 100, elapsed: 10}},
			planned: map[string]map[string]int{"PRJA-1": {partCut: 0, partPresent: 100}},
			check: func(t *testing.T, rep issueReadsReportFile) {
				if !slices.ContainsFunc(rep.Verdicts, func(v reportVerdict) bool {
					return v.Pass && v.Check == "reads" && v.Subject == "cohort PRJA-1" && v.Detail == "v1 issue reads of the part cut: none planned"
				}) {
					t.Errorf("the report does not say that PRJA-1's part at a cut had none planned: %v", rep.Verdicts)
				}
			}},
		{name: "a judged row's reads are counted by route, form, part and count_source", head: true, cohort: []string{"PRJA-1"},
			gens: []gen{{variant: "v1-issue-read", shape: "artifacts=documents;versions=latest", part: partPresent, source: "stored", path: issue1, n: 60, elapsed: 10},
				{variant: "v1-issue-read", part: partPresent, source: "none", path: issue1, n: 25, elapsed: 10}, {variant: "v1-issue-read", part: partCut, path: issue1, n: 15, elapsed: 10}},
			printed: []string{"issue-reads-report: reads route GET /api/v1/issues/{key}: 100; route GET /api/v1/issues/{key} ×100; form artifacts=documents;versions=latest ×60, (none) ×40; part present ×85, cut ×15; count_source stored ×60, none ×25, (none) ×15\n",
				"issue-reads-report: reads cohort-part PRJA-1 cut: 15; route GET /api/v1/issues/{key} ×15; form (none) ×15; part cut ×15; count_source (none) ×15\n"},
			md: []string{"| part v1-issue-read present | 85 | GET /api/v1/issues/{key} ×85 | artifacts=documents;versions=latest ×60, (none) ×25 | present ×85 | stored ×60, none ×25 |"},
			check: func(t *testing.T, rep issueReadsReportFile) {
				for _, r := range rep.Rows {
					if r.Figure != (r.Reads == nil) {
						t.Errorf("row %s %s: figure %t, its reads %v: want the reads of each judged row and of no other", r.Kind, r.Name, r.Figure, r.Reads)
					}
				}
			}},
		{name: "a cohort issue whose planned reads left no line is no reading and fails", head: true, cohort: []string{"PRJA-1"},
			gens:    []gen{{variant: "v1-issue-read", part: partCut, path: issue2, n: 100, elapsed: 10}, {variant: "v1-issue-read", part: partPresent, path: issue2, n: 100, elapsed: 10}},
			planned: map[string]map[string]int{"PRJA-1": {partCut: 3, partPresent: 4}},
			offered: map[string]map[string]requestCounts{"PRJA-1": {"v1-issue-read": {Offered: 7, Sent: 7, Answered: 7}}},
			fails:   "reads", subject: "cohort PRJA-1",
			printed: []string{"FAIL reads cohort PRJA-1: v1 issue reads of the part cut: no reading, with 3 planned in the window and no access line\n"},
			check: func(t *testing.T, rep issueReadsReportFile) {
				if checks, failing := checksOn(rep, "cohort PRJA-1"); !slices.Equal(checks, []string{"reads", "reads", "reads", "reads"}) || len(failing) != 4 {
					t.Errorf("the verdicts of an issue with no read are %v, %v failing: want its two parts, its v1 reads and all its reads, each no reading", checks, failing)
				}
			}},
		{name: "a cohort issue the driver recorded no plan for is no reading and fails", head: true, cohort: []string{"PRJA-1"}, unrecorded: true,
			gens:  []gen{{variant: "v1-issue-read", part: partCut, path: issue1, n: 100, elapsed: 10}, {variant: "v1-issue-read", part: partPresent, path: issue1, n: 100, elapsed: 10}},
			fails: "reads", subject: "cohort PRJA-1"},
		{name: "a route whose requests left no line is no reading and gets no empty 5xx pass",
			gens:   []gen{{variant: "v2-boot-read", path: v2issue, n: 100, elapsed: 5}},
			counts: map[string]requestCounts{"v1-issue-summary": {Offered: 10, Sent: 10, Answered: 10}},
			fails:  "reads", subject: "route GET /api/v1/issues/{key}/summary",
			check: func(t *testing.T, rep issueReadsReportFile) {
				if checks, _ := checksOn(rep, "route GET /api/v1/issues/{key}/summary"); !slices.Equal(checks, []string{"reads"}) {
					t.Errorf("the verdicts of a route with no line are %v, want reads alone", checks)
				}
			}},
		{name: "a boot read whose requests left no line is no reading",
			gens:   []gen{{variant: "v1-issue-summary", path: summary, n: 100, elapsed: 5}},
			counts: map[string]requestCounts{"v2-boot-read": {Offered: 10, Sent: 10, Answered: 10}},
			fails:  "reads", subject: "variant v2-boot-read"},
		{name: "a Documents family whose requests left no line is no reading",
			gens:   []gen{{variant: "v1-issue-summary", path: summary, n: 100, elapsed: 5}},
			counts: map[string]requestCounts{"v1-artifact-version": {Offered: 10, Sent: 10, Answered: 10}},
			fails:  "reads", subject: "family Documents"},
		{name: "a route no request of which came due in the fill window is none planned and fails nothing", fill: true,
			backlink: []string{registered(definition), ended("2026-12-03T12:00:00.050Z", definition)},
			gens:     []gen{{variant: "v2-boot-read", path: v2issue, n: 100, elapsed: 5}},
			counts:   map[string]requestCounts{"v1-issue-summary": {}}, rates: map[string]float64{"v1-issue-summary": 0.0001},
			printed: []string{"PASS reads route GET /api/v1/issues/{key}/summary: its reads: none planned\n"}},
		{name: "the fill window gives its start after the first healthy answer and each cohort issue's reads before its count was stored", head: true, fill: true,
			cohort: []string{"PRJA-1", "PRJA-2"}, healthyAt: "2026-12-03T11:59:59.9Z",
			backlink: []string{registered(definition), stored("2026-12-03T12:00:00.001Z", other, "PRJA-1"), stored("2026-12-03T12:00:00.005Z", definition, "PRJA-1"),
				stored("2026-12-03T12:00:00.009Z", definition, "PRJA-1"), ended("2026-12-03T12:00:00.010Z", definition)},
			// The lines of the three interleave a millisecond apart: PRJA-1's reads at the present begin
			// at 1, 4, 7, 10 and 13 ms.
			gens: []gen{{variant: "v1-issue-read", part: partPresent, source: "live", path: issue1, n: 5},
				{variant: "v1-issue-read", part: partPresent, source: "live", path: issue2, n: 5}, {variant: "v1-issue-read", part: partCut, path: issue1, n: 5}},
			md: []string{"Its first request began at 2026-12-03T12:00:00.001Z, 0.101 s after the server's first healthy answer, at 2026-12-03T11:59:59.9Z."},
			printed: []string{"issue-reads-report: Its first request began at 2026-12-03T12:00:00.001Z, 0.101 s after the server's first healthy answer, at 2026-12-03T11:59:59.9Z.",
				"issue-reads-report: PRJA-1: its count was stored at 2026-12-03T12:00:00.005Z; 2 v1 issue reads at the present began before that, and 5 answered a live count"},
			check: func(t *testing.T, rep issueReadsReportFile) {
				want := []fillIssue{{Issue: "PRJA-1", StoredAt: "2026-12-03T12:00:00.005Z", ReadsBefore: 2, LiveReads: 5}, {Issue: "PRJA-2", ReadsBefore: 5, LiveReads: 5}}
				if rep.Fill == nil || !slices.Equal(rep.Fill.Cohort, want) {
					t.Errorf("the report's fill is %+v, want its cohort issues %+v", rep.Fill, want)
				}
			}},
		{name: "a window that starts before the fill ended fails",
			backlink: []string{registered(definition), ended("2026-12-03T12:00:00.050Z", definition)},
			gens:     []gen{{variant: "v2-boot-read", path: v2issue, n: 100, elapsed: 5}},
			fails:    "fill", subject: fillSubject},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			step := reportStep{backlink: r.backlink, cohort: r.cohort, counts: r.counts, runFloors: r.runFloors, rates: r.rates, parts: r.parts, planned: r.planned,
				offered: r.offered, unrecorded: r.unrecorded, healthyAt: r.healthyAt}
			templates := base
			if r.head {
				templates = head
			}
			step.add(t, templates, r.head, r.gens...)
			dir := step.write(t)
			args := []string{dir}
			if r.fill {
				args = []string{"-fill", dir}
			}
			var printed bytes.Buffer
			err := issueReadsReport(args, &printed)
			rep := reportOf(t, dir)
			for _, rate := range rep.Rates {
				if rate.RunFloorRequests != r.runFloors[rate.Variant] {
					t.Errorf("%s report floor %d, want driver-recorded %d; old records must not acquire a floor",
						rate.Variant, rate.RunFloorRequests, r.runFloors[rate.Variant])
				}
			}
			var failed []string
			for _, v := range rep.Verdicts {
				if !v.Pass {
					failed = append(failed, v.String())
				}
			}
			switch {
			case r.fails == "" && err != nil:
				t.Fatalf("the report exits %v, want a pass: %s", err, strings.Join(failed, "; "))
			case r.fails != "" && err == nil:
				t.Fatalf("the report passes, want it to fail %s of %s", r.fails, r.subject)
			case r.fails != "":
				named := slices.ContainsFunc(rep.Verdicts, func(v reportVerdict) bool { return !v.Pass && v.Check == r.fails && v.Subject == r.subject })
				if !named {
					t.Errorf("the report fails, but not %s of %s: %s", r.fails, r.subject, strings.Join(failed, "; "))
				}
			}
			if r.check != nil {
				r.check(t, rep)
			}
			md, rerr := os.ReadFile(filepath.Join(dir, "ISSUE-READS.md"))
			if rerr != nil || !strings.Contains(string(md), fileStoreNote) {
				t.Errorf("ISSUE-READS.md holds no file store sentence (%v)", rerr)
			}
			for _, text := range r.md {
				if !strings.Contains(string(md), text) {
					t.Errorf("ISSUE-READS.md holds no %q:\n%s", text, md)
				}
			}
			for _, text := range r.printed {
				if !strings.Contains(printed.String(), text) {
					t.Errorf("the report printed no %q:\n%s", text, printed.String())
				}
			}
		})
	}
	t.Run("a step with no meta.json is refused", func(t *testing.T) {
		dir := t.TempDir()
		meta := filepath.Join(dir, "meta.json")
		if err := issueReadsReport([]string{dir}, io.Discard); err == nil || !strings.Contains(err.Error(), meta) {
			t.Fatalf("the report of an empty directory = %v, want a refusal naming %s", err, meta)
		}
	})
}
