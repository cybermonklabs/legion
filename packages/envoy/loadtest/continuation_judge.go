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

const (
	continuationByForm         = "form"
	continuationByContinuation = "continuation"
	continuationNoField        = "no continuation field"
)

var continuationForms = []string{
	"first-issues", "first-issues" + continuationDirtySuffix, "first-issues" + continuationRankSuffix, "second-issues", "last-issues",
	"first-project", "first-project" + continuationDirtySuffix, "second-project", "last-project",
}

type continuationGroup struct {
	Name        string   `json:"name"`
	Lines       int      `json:"lines"`
	Status200   int      `json:"status_200"`
	Faults      int      `json:"faults_5xx"`
	P50Ms       int64    `json:"p50_ms"`
	P95Ms       int64    `json:"p95_ms"`
	P99Ms       int64    `json:"p99_ms"`
	Failures    []string `json:"failures,omitempty"`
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

func (g *continuationGroup) judgeFaults() {
	if g.Faults*limitFaultsPer > g.Lines {
		g.Failures = append(g.Failures, fmt.Sprintf("%d 5xx in %d is over 1 in %d", g.Faults, g.Lines, limitFaultsPer))
	}
}

type continuationGrowth struct {
	List          string   `json:"list"`
	Second        pageRead `json:"second"`
	Last          pageRead `json:"last"`
	ChunkRowBytes int64    `json:"chunk_row_bytes"`
	AllowedBytes  int64    `json:"allowed_bytes"`
	Failures      []string `json:"failures,omitempty"`
}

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

func keyRows(n int64) string {
	if n == 1 {
		return "1 key row"
	}
	return strconv.FormatInt(n, 10) + " key rows"
}

func (g continuationGrowth) line() string {
	verdict := "pass"
	if len(g.Failures) > 0 {
		verdict = "FAIL: " + strings.Join(g.Failures, "; ")
	}
	return fmt.Sprintf("%s: the second page read %s and %d bytes of %s and %d header rows and %d bytes of %s; the last page read %s and %d bytes of %s and %d header rows and %d bytes of %s: %s",
		g.List, keyRows(g.Second.Keys.Rows), g.Second.Keys.Bytes, keysTable, g.Second.Header.Rows, g.Second.Header.Bytes, headerTable,
		keyRows(g.Last.Keys.Rows), g.Last.Keys.Bytes, keysTable, g.Last.Header.Rows, g.Last.Header.Bytes, headerTable, verdict)
}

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

func (v *continuationVerdict) addGrowth(growth []continuationGrowth) {
	v.Growth = append(v.Growth, growth...)
	v.settle()
}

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

func (v *continuationVerdict) requireContinuations(made map[string]int) {
	for i := range v.Groups {
		if n, ok := made[v.Groups[i].Name]; ok && n != continuationRequests {
			v.Groups[i].Failures = append(v.Groups[i].Failures, fmt.Sprintf("%d of its first pages made a continuation, not %d", n, continuationRequests))
		}
	}
	v.settle()
}

func (v *continuationVerdict) requireIssueListTimes(readings []issueListTimesReading) {
	for _, t := range readings {
		if t.Rows != t.Issues {
			v.Failures = append(v.Failures, fmt.Sprintf("issue_list_times held %d rows for %d issues %s", t.Rows, t.Issues, t.At))
		}
	}
	v.settle()
}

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

var errContinuationVerdict = errors.New("the verdict failed")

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
