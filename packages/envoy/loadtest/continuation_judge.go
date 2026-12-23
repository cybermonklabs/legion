package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The judge's two groupings: by the cost run's forms (each line's User-Agent after
// continuationAgent), or by the continuation field of production's lines.
const (
	continuationByForm         = "form"
	continuationByContinuation = "continuation"
	// continuationNoField counts, under --by continuation, the lines that carry no continuation
	// field: an offset page, a page of another route.
	continuationNoField = "no continuation field"
)

// continuationForms are the cost run's nine timed groups, in the report's order: each list's first
// pages, its first pages on a heap a tenth of whose pages are dirtied (first-<list>-dirty10), the
// largest list's first pages in the one board order (first-issues-rank), and each list's second
// pages and its last pages.
var continuationForms = []string{
	"first-issues", "first-issues" + continuationDirtySuffix, "first-issues" + continuationRankSuffix, "second-issues", "last-issues",
	"first-project", "first-project" + continuationDirtySuffix, "second-project", "last-project",
}

// continuationGroup is one group of lines held to the read limits of dispatch://INFRA-6722: its
// lines, those of status 200, its 5xx (accessLine.fault), and the p50, p95 and p99 of elapsed_ms,
// by nearest rank (nearestRank), the definition every percentile of this harness takes.
type continuationGroup struct {
	Name      string   `json:"name"`
	Lines     int      `json:"lines"`
	Status200 int      `json:"status_200"`
	Faults    int      `json:"faults_5xx"`
	P50Ms     int64    `json:"p50_ms"`
	P95Ms     int64    `json:"p95_ms"`
	P99Ms     int64    `json:"p99_ms"`
	Failures  []string `json:"failures,omitempty"`
	// Checkpoints distinguishes log-confirmed overlap from sampled possible overlap.
	Checkpoints []string `json:"checkpoints,omitempty"`
}

func newContinuationGroup(name string, lines []accessLine) continuationGroup {
	g := continuationGroup{Name: name, Lines: len(lines)}
	elapsed := make([]int64, len(lines))
	for i, l := range lines {
		elapsed[i] = l.ElapsedMs
		if l.Status == http.StatusOK && !l.Aborted {
			g.Status200++
		}
		if l.fault() {
			g.Faults++
		}
	}
	p := percentilesOf(elapsed)
	g.P50Ms, g.P95Ms, g.P99Ms = p.P50, p.P95, p.P99
	return g
}

// judgeLatency adds the group's failures of p95 and p99 against the read limits, and of no line.
func (g *continuationGroup) judgeLatency() {
	if g.Lines == 0 {
		g.Failures = append(g.Failures, "no line")
		return
	}
	if g.P95Ms > limitP95Ms {
		g.Failures = append(g.Failures, fmt.Sprintf("p95 %d ms is over %d ms", g.P95Ms, limitP95Ms))
	}
	if g.P99Ms > limitP99Ms {
		g.Failures = append(g.Failures, fmt.Sprintf("p99 %d ms is over %d ms", g.P99Ms, limitP99Ms))
	}
}

// judgeFaults adds the group's failure of more than one 5xx in 1,000.
func (g *continuationGroup) judgeFaults() {
	if g.Faults*limitFaultsPer > g.Lines {
		g.Failures = append(g.Failures, fmt.Sprintf("%d 5xx in %d is over 1 in %d", g.Faults, g.Lines, limitFaultsPer))
	}
}

// continuationGrowth is the growth verdict of one list: what its second and its last page read of
// the continuation, and its failures, judged on the key table's reads alone (the header read is
// one row on every page and stays its own figure): the last page reads at most two key rows and
// at most one chunk row's bytes more than the second page. The counters count whole blocks, so a
// chunk row's bytes are allowed as the whole blocks of 8,192 bytes they fill.
type continuationGrowth struct {
	List          string   `json:"list"`
	Second        pageRead `json:"second"`
	Last          pageRead `json:"last"`
	ChunkRowBytes int64    `json:"chunk_row_bytes"`
	AllowedBytes  int64    `json:"allowed_bytes"`
	Failures      []string `json:"failures,omitempty"`
}

// judgeGrowth is list's growth verdict from its second and last pages' reads, chunkRowBytes the
// bytes of the largest key row of its largest continuation.
func judgeGrowth(list string, second, last pageRead, chunkRowBytes int64) continuationGrowth {
	allowed := (max(chunkRowBytes, 1) + continuationBlockBytes - 1) / continuationBlockBytes * continuationBlockBytes
	g := continuationGrowth{List: list, Second: second, Last: last, ChunkRowBytes: chunkRowBytes, AllowedBytes: allowed}
	if more := last.Keys.Rows - second.Keys.Rows; more > 2 {
		g.Failures = append(g.Failures, fmt.Sprintf("the last page read %d key rows more than the second page, over the 2 allowed", more))
	}
	if more := last.Keys.Bytes - second.Keys.Bytes; more > allowed {
		g.Failures = append(g.Failures, fmt.Sprintf("the last page read %d bytes of %s more than the second page, over the %d of one chunk row", more, keysTable, allowed))
	}
	return g
}

// keyRows is n key rows, as a report says it.
func keyRows(n int64) string {
	if n == 1 {
		return "1 key row"
	}
	return strconv.FormatInt(n, 10) + " key rows"
}

// line is the growth verdict as the report says it: each page's reads of each table, and the
// verdict.
func (g continuationGrowth) line() string {
	verdict := "pass"
	if len(g.Failures) > 0 {
		verdict = "FAIL: " + strings.Join(g.Failures, "; ")
	}
	return fmt.Sprintf("%s: the second page read %s and %d bytes of %s and %d header rows and %d bytes of %s; the last page read %s and %d bytes of %s and %d header rows and %d bytes of %s: %s",
		g.List, keyRows(g.Second.Keys.Rows), g.Second.Keys.Bytes, keysTable, g.Second.Header.Rows, g.Second.Header.Bytes, headerTable,
		keyRows(g.Last.Keys.Rows), g.Last.Keys.Bytes, keysTable, g.Last.Header.Rows, g.Last.Header.Bytes, headerTable, verdict)
}

// judgeContinuationGrowth is the growth verdict of the largest list and of the project's list,
// each from its measure-second-<list> and measure-last-<list> windows at their last try, which
// must have measured its request. A list missing either window is a harness failure, not a pass.
func judgeContinuationGrowth(windows []counterWindow, chunkRowBytes int64) ([]continuationGrowth, error) {
	last := map[string]counterWindow{}
	for _, w := range windows {
		last[w.Name] = w
	}
	var growth []continuationGrowth
	for _, list := range []string{continuationIssues.Name, continuationProjectName} {
		second, okSecond := last["measure-second-"+list]
		final, okLast := last["measure-last-"+list]
		if !okSecond || !okLast {
			return nil, fmt.Errorf("the counters require both windows measure-second-%s and measure-last-%s", list, list)
		}
		var reads [2]pageRead
		for i, w := range []counterWindow{second, final} {
			read, again, err := w.measure()
			if err != nil {
				return nil, err
			}
			if again != "" {
				return nil, fmt.Errorf("the window %s measured no request at its last try (%d): %s", w.Name, w.Try, again)
			}
			reads[i] = read
		}
		growth = append(growth, judgeGrowth(list, reads[0], reads[1], chunkRowBytes))
	}
	return growth, nil
}

// continuationVerdict is the judge's verdict over a file of access lines and, for the cost run,
// its measurements: each group, the two groups together under --by continuation, the lines in no
// group by their form or reason, each list's growth, its own failures outside the groups
// (requireIssueListTimes), where the checkpoints its groups name were read from and whether a poll
// of them stopped unsettled (checkpointPoll.run), and whether all of it passed.
type continuationVerdict struct {
	By                   string               `json:"by"`
	Groups               []continuationGroup  `json:"groups"`
	Failures             []string             `json:"failures,omitempty"`
	Together             *continuationGroup   `json:"together,omitempty"`
	Outside              map[string]int       `json:"outside_the_groups,omitempty"`
	Growth               []continuationGrowth `json:"growth,omitempty"`
	CheckpointsFrom      string               `json:"checkpoints_from,omitempty"`
	CheckpointsUnsettled string               `json:"checkpoints_unsettled,omitempty"`
	Passed               bool                 `json:"passed"`
}

// judgeContinuationLines groups lines and holds each group to the read limits. Under --by form
// (the cost run's) the groups are its nine forms, each passing only with exactly
// continuationRequests answers, every one of status 200, p95 at most 300 ms and p99 at most 1 s of
// elapsed_ms; a line of another form of the run (its walks, its measurements, its preflight) is
// counted outside the groups, and a line of no form of the run is passed over. The run sends at
// most continuationRequests pages of each of the nine forms and stops at the first that does not
// answer, before the judge, so a group's count of lines holds it to one line for each page sent: a
// group with a line missing, or with every line missing, fails, naming its count. Under --by
// continuation (production's) the groups are the first pages (continuation=first) and the later
// pages (continuation=later), each held to p95 and p99 and to at most one 5xx in 1,000, as are the
// two together; production's clients leave no count of the pages they sent, so these groups are
// judged by their lines alone. A line with no continuation field, such as an offset page whose
// query_keys name continuation, is in neither. The filtered groups, the limited caller's and the
// time windows' dirty groups among them, are addFilteredGroups'.
func judgeContinuationLines(lines []accessLine, by string) (continuationVerdict, error) {
	v := continuationVerdict{By: by, Outside: map[string]int{}}
	grouped := map[string][]accessLine{}
	var names []string
	switch by {
	case continuationByForm:
		names = continuationForms
		for _, l := range lines {
			form, ok := strings.CutPrefix(l.UserAgent, continuationAgent)
			switch {
			case !ok:
			case slices.Contains(names, form):
				grouped[form] = append(grouped[form], l)
			default:
				v.Outside[form]++
			}
		}
	case continuationByContinuation:
		names = []string{accesslog.ContinuationFirst, accesslog.ContinuationLater}
		for _, l := range lines {
			if slices.Contains(names, l.Continuation) {
				grouped[l.Continuation] = append(grouped[l.Continuation], l)
			} else {
				v.Outside[continuationNoField]++
			}
		}
	default:
		return v, fmt.Errorf("--by %q is neither %s nor %s", by, continuationByForm, continuationByContinuation)
	}
	for _, name := range names {
		g := newContinuationGroup(name, grouped[name])
		g.judgeLatency()
		if by == continuationByForm && (g.Lines != continuationRequests || g.Status200 != continuationRequests) {
			g.Failures = append(g.Failures, fmt.Sprintf("%d answers, %d of status 200, not exactly %d answers of status 200", g.Lines, g.Status200, continuationRequests))
		}
		if by == continuationByContinuation {
			g.judgeFaults()
		}
		v.Groups = append(v.Groups, g)
	}
	if by == continuationByContinuation {
		together := newContinuationGroup("first and later", slices.Concat(grouped[names[0]], grouped[names[1]]))
		together.judgeFaults()
		v.Together = &together
	}
	v.settle()
	return v, nil
}

// addGrowth adds each list's growth verdict to v, which then passes only where they pass too.
func (v *continuationVerdict) addGrowth(growth []continuationGrowth) {
	v.Growth = append(v.Growth, growth...)
	v.settle()
}

// continuationsMade answers, by its form, how many first pages of each first-page group of s made
// a continuation: each list's timed first pages (first-<list>), counted before any renewal, and
// each group outside the timed phases (first_page_group_wal).
func (s continuationCostSummary) continuationsMade() map[string]int {
	made := make(map[string]int, len(s.Lists)+len(s.GroupWAL))
	for _, list := range s.Lists {
		made["first-"+list.Name] = list.Made
	}
	for _, group := range s.GroupWAL {
		made[group.Phase] = group.Made
	}
	return made
}

// requireContinuations fails each group of v that made names where fewer than
// continuationRequests of its first pages made a continuation: a renewal makes the second pages'
// continuations again, so the second-page group's count alone does not show that every timed first
// page made one. v then passes only where none did.
func (v *continuationVerdict) requireContinuations(made map[string]int) {
	for i := range v.Groups {
		if n, ok := made[v.Groups[i].Name]; ok && n != continuationRequests {
			v.Groups[i].Failures = append(v.Groups[i].Failures, fmt.Sprintf("%d of its first pages made a continuation, not %d", n, continuationRequests))
		}
	}
	v.settle()
}

// requireIssueListTimes fails v for each reading of issue_list_times whose rows are not the count
// of issues: the triggers and the migration's fill keep one row for each issue.
func (v *continuationVerdict) requireIssueListTimes(readings []issueListTimesReading) {
	for _, t := range readings {
		if t.Rows != t.Issues {
			v.Failures = append(v.Failures, fmt.Sprintf("issue_list_times held %d rows for %d issues %s", t.Rows, t.Issues, t.At))
		}
	}
	v.settle()
}

// settle sets Passed: the verdict holds no failure of its own, and every group, the two together
// and every growth verdict passed.
func (v *continuationVerdict) settle() {
	v.Passed = len(v.Failures) == 0
	for _, g := range v.Groups {
		v.Passed = v.Passed && len(g.Failures) == 0
	}
	if v.Together != nil && len(v.Together.Failures) > 0 {
		v.Passed = false
	}
	for _, g := range v.Growth {
		v.Passed = v.Passed && len(g.Failures) == 0
	}
}

// failures names what failed, for the verdict's last line.
func (v continuationVerdict) failures() []string {
	failed := slices.Clone(v.Failures)
	for _, g := range v.Groups {
		if len(g.Failures) > 0 {
			failed = append(failed, g.Name+": "+strings.Join(g.Failures, ", "))
		}
	}
	if v.Together != nil && len(v.Together.Failures) > 0 {
		failed = append(failed, v.Together.Name+": "+strings.Join(v.Together.Failures, ", "))
	}
	for _, g := range v.Growth {
		if len(g.Failures) > 0 {
			failed = append(failed, "the growth of "+g.List+": "+strings.Join(g.Failures, ", "))
		}
	}
	return failed
}

// writeContinuationVerdict writes the verdict as Markdown: a row for each group, the lines outside
// the groups, each list's growth, and last the line `continuation-judge: PASS` or
// `continuation-judge: FAIL: <what failed>`.
func writeContinuationVerdict(w io.Writer, v continuationVerdict) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Grouped by %s; p50, p95 and p99 of elapsed_ms by nearest rank.\n\n", v.By)
	b.WriteString("| group | lines | status 200 | 5xx | p50 ms | p95 ms | p99 ms | verdict |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
	groups := v.Groups
	if v.Together != nil {
		groups = append(slices.Clone(groups), *v.Together)
	}
	for _, g := range groups {
		verdict := "pass"
		if len(g.Failures) > 0 {
			verdict = "FAIL: " + strings.Join(g.Failures, "; ")
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d | %d | %s |\n", g.Name, g.Lines, g.Status200, g.Faults, g.P50Ms, g.P95Ms, g.P99Ms, verdict)
	}
	var marked []string
	for _, g := range groups {
		if len(g.Checkpoints) > 0 {
			marked = append(marked, fmt.Sprintf("- %s: %s\n", g.Name, strings.Join(g.Checkpoints, "; ")))
		}
	}
	if len(marked) > 0 {
		b.WriteString("\nCheckpoint overlap by group, " + v.CheckpointsFrom + ". Log spans show logged times. Sampled spans mark possible overlap:\n\n" + strings.Join(marked, ""))
	}
	if v.CheckpointsUnsettled != "" {
		b.WriteString("\n" + v.CheckpointsUnsettled + "\n")
	}
	if len(v.Outside) > 0 {
		b.WriteString("\nOutside the groups:")
		for _, name := range slices.Sorted(maps.Keys(v.Outside)) {
			fmt.Fprintf(&b, " %s %d;", name, v.Outside[name])
		}
		b.WriteString("\n")
	}
	if len(v.Growth) > 0 {
		b.WriteString("\nThe growth, on the key table's reads alone:\n\n")
		for _, g := range v.Growth {
			fmt.Fprintf(&b, "- %s\n", g.line())
		}
	}
	if v.Passed {
		b.WriteString("\ncontinuation-judge: PASS\n")
	} else {
		fmt.Fprintf(&b, "\ncontinuation-judge: FAIL: %s\n", strings.Join(v.failures(), "; "))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// readContinuationLog reads the access lines of the file at path.
func readContinuationLog(path string) ([]accessLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	lines, err := readAccessLog(f, time.Time{}, time.Time{})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return lines, nil
}

// errContinuationVerdict is the error of a judge, a cost run or a check that ran and failed, after
// it printed its verdict.
var errContinuationVerdict = errors.New("the verdict failed")

// runContinuationJudge is `loadgen continuation-judge` (README.md, "The continuation cost run in a
// Job"): the verdict over a file of access lines, by the cost run's forms or by production's
// continuation field, with the cost run's measurements where -counters names them. It exits
// non-zero on a failed verdict.
func runContinuationJudge(args []string) error {
	fs := flag.NewFlagSet("continuation-judge", flag.ExitOnError)
	linesPath := fs.String("lines", "", "a file of Dispatch's access lines: a step's dispatch.log, or production's textPayload, one line each")
	by := fs.String("by", "", "form: the cost run's nine forms by User-Agent; continuation: production's first and later pages by the continuation field")
	countersPath := fs.String("counters", "", "with --by form: the cost run's table-counters.tsv, whose windows measure-second-<list> and measure-last-<list> the growth verdict reads")
	chunkRowBytes := fs.Int64("chunk-row-bytes", 0, "with -counters: the bytes of a chunk row the growth verdict allows (summary.json's largest_continuation.chunk_row_bytes)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if *linesPath == "" || fs.NArg() > 0 {
		return errors.New("continuation-judge takes -lines <file> and -by form|continuation, and no argument")
	}
	if *countersPath != "" && (*by != continuationByForm || *chunkRowBytes <= 0) {
		return errors.New("-counters is the cost run's, which takes --by form and a positive -chunk-row-bytes")
	}
	lines, err := readContinuationLog(*linesPath)
	if err != nil {
		return err
	}
	verdict, err := judgeContinuationLines(lines, *by)
	if err != nil {
		return err
	}
	if *countersPath != "" {
		f, err := os.Open(*countersPath)
		if err != nil {
			return err
		}
		readings, err := readCounterReadings(f)
		_ = f.Close()
		if err != nil {
			return err
		}
		growth, err := judgeContinuationGrowth(counterWindows(readings), *chunkRowBytes)
		if err != nil {
			return err
		}
		verdict.addGrowth(growth)
	}
	fmt.Printf("%s: %d access lines\n\n", *linesPath, len(lines))
	if err := writeContinuationVerdict(os.Stdout, verdict); err != nil {
		return err
	}
	if !verdict.Passed {
		return errContinuationVerdict
	}
	return nil
}
