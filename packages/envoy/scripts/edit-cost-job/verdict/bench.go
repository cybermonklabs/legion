package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
)

// benchSample is one line of Go's benchmark data format, read from an `output` event: the row's
// name with its GOMAXPROCS suffix cut, the iterations it ran, and each metric it reported, ns/op,
// B/op and allocs/op among them, beside the custom markdown-bytes BenchmarkAgentEdit reports.
type benchSample struct {
	Name    string
	Iters   int
	Metrics map[string]float64
}

// benchRuns is the number of samples each measured row of a tree carries. The head's rows hold the
// bounds, so job.sh runs each of them six times (-benchtime=6x -count=6) and the verdict takes the
// median of the six; another tree's rows hold no bound and are posted as they are, so they run once.
func benchRuns(tree string) int {
	if tree == "head" {
		return 6
	}
	return 1
}

// inOrderRuns is the number of samples each row of the in-order run carries in every tree: that
// run is a diagnostic, posted beside the measured rows and held to no bound.
const inOrderRuns = 1

// bytesPerOp and markdownBytes are the metrics the bounds read. compactBytes is the compaction an
// edit row runs after its edit, outside the timer, and reconcileBytes the block-index
// reconciliation the warm-owed row runs after its edit, outside the timer.
const (
	bytesPerOp     = "B/op"
	markdownBytes  = "markdown-bytes"
	compactBytes   = "compact-B/op"
	reconcileBytes = "reconcile-B/op"
)

// hundredKiBBound is the first allocation bound: the 100 KiB rows allocate at most 4,404,019
// bytes (4.2 MiB).
const hundredKiBBound = 4404019

// perMarkdownByte is the second allocation bound: a 1 MiB row allocates at most the 100 KiB
// figure plus four bytes for each byte by which the 1 MiB markdown is longer.
const perMarkdownByte = 4

// benchSizes are the two fixtures, smaller first, as the bounds read them.
var benchSizes = [2]string{"100KiB", "1MiB"}

// parseBenchLine reads one benchmark line, or answers false for a line that is not one.
func parseBenchLine(output string) (benchSample, bool) {
	fields := strings.Fields(output)
	if len(fields) < 4 || !strings.HasPrefix(fields[0], "Benchmark") || (len(fields)-2)%2 != 0 {
		return benchSample{}, false
	}
	iters, err := strconv.Atoi(fields[1])
	if err != nil {
		return benchSample{}, false
	}
	sample := benchSample{Name: cutProcs(fields[0]), Iters: iters, Metrics: map[string]float64{}}
	for at := 2; at < len(fields); at += 2 {
		value, err := strconv.ParseFloat(fields[at], 64)
		if err != nil {
			return benchSample{}, false
		}
		sample.Metrics[fields[at+1]] = value
	}
	return sample, true
}

// cutProcs cuts the -N suffix the testing package writes after a row's name, which names the
// GOMAXPROCS the row ran under and is no part of the row.
func cutProcs(name string) string {
	dash := strings.LastIndexByte(name, '-')
	if dash < 0 {
		return name
	}
	if _, err := strconv.Atoi(name[dash+1:]); err != nil {
		return name
	}
	return name[:dash]
}

// readBench reads every benchmark line out of one `go test -json` file's output events. Only the
// first of a row's six lines carries a Test field, so the lines are read whatever they carry. The
// testing package writes a row's name before the row runs and its numbers after, so output the row
// makes while it runs - the route benchmark's access-log lines - splits the line in two: a name
// left open with no line end, and later the numbers, which the reader joins to it.
func readBench(path string) (map[string][]benchSample, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	rows := map[string][]benchSample{}
	open := ""
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for lines.Scan() {
		if len(lines.Bytes()) == 0 {
			continue
		}
		var ev event
		if err := json.Unmarshal(lines.Bytes(), &ev); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if ev.Action != "output" {
			continue
		}
		if sample, ok := parseBenchLine(ev.Output); ok {
			rows[sample.Name] = append(rows[sample.Name], sample)
			open = ""
			continue
		}
		if fields := strings.Fields(ev.Output); len(fields) == 1 && strings.HasPrefix(fields[0], "Benchmark") && !strings.HasSuffix(ev.Output, "\n") {
			open = fields[0]
			continue
		}
		if open == "" {
			continue
		}
		if sample, ok := parseBenchLine(open + " " + ev.Output); ok {
			rows[sample.Name] = append(rows[sample.Name], sample)
			open = ""
		}
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rows, nil
}

// median of an even count of samples is the mean of the two middle ones.
func median(values []float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

// medians is each row's median metric over its runs. A row with another count of runs is refused:
// a missing benchmark row is no evidence.
func medians(rows map[string][]benchSample, runs int) (map[string]map[string]float64, error) {
	taken := make(map[string]map[string]float64, len(rows))
	var wrong []string
	for row, samples := range rows {
		if len(samples) != runs {
			wrong = append(wrong, fmt.Sprintf("%s ran %d times, not %d", row, len(samples), runs))
			continue
		}
		metrics := map[string][]float64{}
		for _, sample := range samples {
			for metric, value := range sample.Metrics {
				metrics[metric] = append(metrics[metric], value)
			}
		}
		middle := map[string]float64{}
		for metric, values := range metrics {
			if len(values) != runs {
				wrong = append(wrong, fmt.Sprintf("%s reported %s in %d of its %d runs", row, metric, len(values), runs))
				continue
			}
			middle[metric] = median(values)
		}
		taken[row] = middle
	}
	if len(wrong) > 0 {
		slices.Sort(wrong)
		return nil, fmt.Errorf("%d benchmark rows are not %d runs of one row:\n  %s", len(wrong), runs, strings.Join(wrong, "\n  "))
	}
	return taken, nil
}

// benchRef names one benchmark's row.
type benchRef struct{ Bench, Row string }

// key is the row's name in a benchmark reading, under the size's fixture.
func (r benchRef) key(size string) string {
	return r.Bench + "/size=" + size + "/" + r.Row
}

// boundTarget is a bounded row, with the rows whose medians come off it: a cold row pays for its
// fixture's load and render beside the edit, which its own benchmark measures on the same stored
// history.
type boundTarget struct {
	benchRef
	Subtract []benchRef
}

const (
	docsBench  = "BenchmarkAgentEdit"
	routeBench = "BenchmarkAgentEditRoute"
)

// boundTargets are the bounded rows, in the order the table prints them.
var boundTargets = []boundTarget{
	{benchRef{docsBench, "warm"}, nil},
	{benchRef{docsBench, "warm-anchored"}, nil},
	{benchRef{docsBench, "cold"}, []benchRef{{docsBench, "load"}, {docsBench, "render"}}},
	{benchRef{docsBench, "cold-anchored"}, []benchRef{{docsBench, "cold-anchored-load"}, {docsBench, "cold-anchored-render"}}},
	{benchRef{routeBench, "warm"}, nil},
	{benchRef{routeBench, "warm-anchored"}, nil},
	{benchRef{routeBench, "warm-named"}, nil},
	{benchRef{routeBench, "cold"}, []benchRef{{routeBench, "load"}, {routeBench, "render"}}},
	{benchRef{routeBench, "cold-anchored"}, []benchRef{{routeBench, "cold-anchored-load"}, {routeBench, "cold-anchored-render"}}},
	{benchRef{routeBench, "cold-named"}, []benchRef{{routeBench, "load"}, {routeBench, "render"}}},
}

// laterPass is a pass an edit leaves for later, read from one row of a tree's measurement: the
// metric that is its figure, and whether the head alone makes it.
type laterPass struct {
	benchRef
	Metric   string
	HeadOnly bool
}

// laterPasses are the passes whose allocation the head posts apart from the edit, in the order the
// table prints them: each room's settlement, run to its end, the row's own B/op; the block-index
// reconciliation the warm-owed edit leaves where its document holds more blocks than a write
// indexes in its own request, run after the edit, that row's reconcile-B/op; and the
// reconciliation that pays the index the owed-deferred row's edit left owed, that row's own B/op,
// which the head alone defers: the base's edit pays an owed index whatever its size.
var laterPasses = []laterPass{
	{benchRef{docsBench, "settle/warm"}, bytesPerOp, false},
	{benchRef{docsBench, "settle/cold"}, bytesPerOp, false},
	{benchRef{docsBench, "warm-owed"}, reconcileBytes, false},
	{benchRef{docsBench, "owed-deferred"}, bytesPerOp, true},
}

// measuredRows is every row the bounds read, each bounded row and each row its bound subtracts,
// once, in the order the targets name them. A row's figure moves with what its process ran
// before it, so job.sh runs each of these rows in a process of its own (benchRows).
func measuredRows(targets []boundTarget) []benchRef {
	var rows []benchRef
	for _, target := range targets {
		for _, ref := range append([]benchRef{target.benchRef}, target.Subtract...) {
			if !slices.Contains(rows, ref) {
				rows = append(rows, ref)
			}
		}
	}
	return rows
}

// benchRows is every row job.sh measures in a process of its own, which bench-rows prints: each
// row the bounds read, then each later pass's row the bounds do not read.
func benchRows() []benchRef {
	rows := measuredRows(boundTargets)
	for _, pass := range laterPasses {
		if !slices.Contains(rows, pass.benchRef) {
			rows = append(rows, pass.benchRef)
		}
	}
	return rows
}

func benchRowsMain(args []string) error {
	set, err := flagsOf("bench-rows", args, func(*flag.FlagSet) {})
	if err != nil {
		return err
	}
	if set.NArg() != 0 {
		return fmt.Errorf("%w: this mode takes no argument, and got %q", errUsage, set.Arg(0))
	}
	for _, row := range benchRows() {
		if _, err := fmt.Printf("%s %s\n", row.Bench, row.Row); err != nil {
			return err
		}
	}
	return nil
}

// boundReading is one target at one size: the row's own allocation, what came off it, the figure
// the bound holds, the markdown length the row reported, the bound and its verdict.
type boundReading struct {
	Target   boundTarget
	Size     string
	Row      float64
	Taken    float64
	Figure   float64
	Markdown float64
	Bound    float64
	Within   bool
}

// boundsOf reads each target at both sizes. The smaller fixture's bound is 4,404,019 bytes;
// the larger's is that row's own smaller figure plus four bytes for each byte by which the larger
// markdown is longer. A figure below zero is within no bound: the rows its bound subtracts
// allocated more than the row itself, so they measured work the row's edit does not make.
func boundsOf(taken map[string]map[string]float64, targets []boundTarget) ([]boundReading, error) {
	var readings []boundReading
	var missing []string
	// A row the reading does not hold and a figure the row did not report are named apart: a run
	// that took no -benchmem reports no B/op, and a figure read as a zero would be within every
	// bound rather than failing the Job, where a missing benchmark row is no evidence.
	rowOf := func(ref benchRef, size string) (map[string]float64, bool) {
		metrics, held := taken[ref.key(size)]
		if !held {
			missing = append(missing, ref.key(size))
		}
		return metrics, held
	}
	figureIn := func(metrics map[string]float64, ref benchRef, size, metric string) (float64, bool) {
		figure, reported := metrics[metric]
		if !reported {
			missing = append(missing, ref.key(size)+" reported no "+metric)
		}
		return figure, reported
	}
	for _, target := range targets {
		var figures [2]boundReading
		ok := true
		for at, size := range benchSizes {
			metrics, held := rowOf(target.benchRef, size)
			if !held {
				ok = false
				continue
			}
			row, reportedRow := figureIn(metrics, target.benchRef, size, bytesPerOp)
			markdown, reportedMarkdown := figureIn(metrics, target.benchRef, size, markdownBytes)
			if !reportedRow || !reportedMarkdown {
				ok = false
				continue
			}
			var off float64
			for _, subtract := range target.Subtract {
				taking, held := rowOf(subtract, size)
				if !held {
					ok = false
					continue
				}
				figure, reported := figureIn(taking, subtract, size, bytesPerOp)
				if !reported {
					ok = false
					continue
				}
				off += figure
			}
			figures[at] = boundReading{Target: target, Size: size, Row: row, Taken: off, Figure: row - off, Markdown: markdown}
		}
		if !ok {
			continue
		}
		figures[0].Bound = hundredKiBBound
		figures[1].Bound = figures[0].Figure + perMarkdownByte*(figures[1].Markdown-figures[0].Markdown)
		for at := range figures {
			figures[at].Within = 0 <= figures[at].Figure && figures[at].Figure <= figures[at].Bound
			readings = append(readings, figures[at])
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return readings, fmt.Errorf("%d figures the allocation bounds need are missing:\n  %s", len(missing), strings.Join(missing, "\n  "))
	}
	return readings, nil
}

// laterPassReading is one later pass at one size: its figure and the markdown length its row
// reported.
type laterPassReading struct {
	Pass     laterPass
	Size     string
	Figure   float64
	Markdown float64
}

// laterPassesOf reads each later pass of tree at both sizes, a pass the head alone makes only in
// the head's tree. A row the reading does not hold, and a metric its row did not report, is a
// missing figure, as a missing bounded row is.
func laterPassesOf(taken map[string]map[string]float64, tree string) ([]laterPassReading, error) {
	var readings []laterPassReading
	var missing []string
	for _, pass := range laterPasses {
		if pass.HeadOnly && tree != "head" {
			continue
		}
		for _, size := range benchSizes {
			metrics, held := taken[pass.key(size)]
			if !held {
				missing = append(missing, pass.key(size))
				continue
			}
			figure, reported := metrics[pass.Metric]
			if !reported {
				missing = append(missing, pass.key(size)+" reported no "+pass.Metric)
				continue
			}
			readings = append(readings, laterPassReading{Pass: pass, Size: size, Figure: figure, Markdown: metrics[markdownBytes]})
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return readings, fmt.Errorf("%d figures of the later passes are missing:\n  %s", len(missing), strings.Join(missing, "\n  "))
	}
	return readings, nil
}

func benchMain(args []string) error {
	var mode, out string
	set, err := flagsOf("bench", args, func(set *flag.FlagSet) {
		set.StringVar(&mode, "mode", "", "the Job's mode: baseline or acceptance")
		set.StringVar(&out, "out", "", "the directory holding runs.jsonl and each run's JSON")
	})
	if err != nil {
		return err
	}
	if mode != "baseline" && mode != "acceptance" {
		return fmt.Errorf("%w: --mode is baseline or acceptance, not %q", errUsage, mode)
	}
	if out == "" {
		return fmt.Errorf("%w: --out is required", errUsage)
	}
	if set.NArg() != 0 {
		return fmt.Errorf("%w: this mode takes no argument, and got %q", errUsage, set.Arg(0))
	}
	return bench(os.Stdout, mode, out)
}

// bench prints every benchmark row of every tree, each tree's bounded rows less the rows their
// bounds subtract, and each tree's later passes. At the head of an acceptance run it holds the
// bounded rows to their allocation bounds and requires every later pass. The base of an
// acceptance run is held to no bound, but every row the bounds read and every later pass it makes
// is required of it too, since a benchmark reports its numbers in both trees. A tree of a baseline
// run is held to neither, and what it lacks is printed. A run job.sh marks as a diagnostic, the
// whole benchmark in one process in its own order, is printed in a table of its own and read for
// no bound.
func bench(w io.Writer, mode, out string) error {
	runs, err := readRuns(out)
	if err != nil {
		return err
	}
	byTree := map[string]map[string][]benchSample{}
	inOrder := map[string]map[string][]benchSample{}
	for _, run := range runs {
		if run.Mode != mode || run.Bench == "" {
			continue
		}
		rows, err := readBench(filepath.Join(out, run.JSON))
		if err != nil {
			return err
		}
		into := byTree
		if run.Diagnostic {
			into = inOrder
		}
		if into[run.Tree] == nil {
			into[run.Tree] = map[string][]benchSample{}
		}
		for row, samples := range rows {
			into[run.Tree][row] = append(into[run.Tree][row], samples...)
		}
	}
	if len(byTree) == 0 {
		return fmt.Errorf("the Job's runs hold no benchmark command: there is nothing to measure")
	}
	// The allocation bounds are read at the head of an acceptance run, so an acceptance run whose
	// head made no benchmark row measured no bound, and a pass of it would say the bounds held.
	if mode == "acceptance" && byTree["head"] == nil {
		return fmt.Errorf("the acceptance run holds no benchmark row of the head tree, where the two allocation bounds are measured")
	}
	for _, tree := range slices.Sorted(maps.Keys(inOrder)) {
		taken, err := medians(inOrder[tree], inOrderRuns)
		if err != nil {
			return fmt.Errorf("the %s tree's in-order run: %w", tree, err)
		}
		title := fmt.Sprintf("the %s tree's in-order run, a diagnostic held to no bound: every row in one process, in the benchmark's order, %d run of each", tree, inOrderRuns)
		if err := printRows(w, title, taken); err != nil {
			return err
		}
	}
	var failures []error
	for _, tree := range slices.Sorted(maps.Keys(byTree)) {
		taken, err := medians(byTree[tree], benchRuns(tree))
		if err != nil {
			return fmt.Errorf("the %s tree: %w", tree, err)
		}
		title := fmt.Sprintf("the %s tree, each row in a process of its own, the median of %d runs of each row", tree, benchRuns(tree))
		if err := printRows(w, title, taken); err != nil {
			return err
		}
		held := tree == "head" && mode == "acceptance"
		readings, boundsErr := boundsOf(taken, boundTargets)
		passes, passesErr := laterPassesOf(taken, tree)
		if held {
			err = printBounds(w, readings)
		} else {
			err = printDifferences(w, tree, readings)
		}
		if err != nil {
			return err
		}
		if err := printLaterPasses(w, tree, passes); err != nil {
			return err
		}
		if !held {
			if _, err := fmt.Fprintf(w, "\nthe %s tree in the %s mode holds no bound: its rows are posted as they are\n", tree, mode); err != nil {
				return err
			}
			for _, lacking := range []error{boundsErr, passesErr} {
				if lacking == nil {
					continue
				}
				if mode == "acceptance" {
					failures = append(failures, fmt.Errorf("the %s tree's posting is short: %w", tree, lacking))
					continue
				}
				if _, err := fmt.Fprintf(w, "the %s tree's posting is short, which it is not held to: %v\n", tree, lacking); err != nil {
					return err
				}
			}
			continue
		}
		var refused []string
		for _, reading := range readings {
			switch {
			case reading.Within:
			case reading.Figure < 0:
				refused = append(refused, fmt.Sprintf("%s at %s: %.0f bytes, below zero: the rows its bound subtracts allocated %.0f, more than its own %.0f", reading.Target.key(reading.Size), reading.Size, reading.Figure, reading.Taken, reading.Row))
			default:
				refused = append(refused, fmt.Sprintf("%s at %s: %.0f bytes, past its bound of %.0f", reading.Target.key(reading.Size), reading.Size, reading.Figure, reading.Bound))
			}
		}
		failures = append(failures, boundsErr, passesErr)
		if len(refused) > 0 {
			failures = append(failures, fmt.Errorf("%d rows are not within the allocation bounds:\n  %s", len(refused), strings.Join(refused, "\n  ")))
		}
	}
	return errors.Join(failures...)
}

// printRows prints the rows of one reading under its title, each row's median over its runs, with
// "-" for a later pass's metric the row did not report.
func printRows(w io.Writer, title string, taken map[string]map[string]float64) error {
	if _, err := fmt.Fprintf(w, "\n%s\n", title); err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 2, 8, 2, ' ', tabwriter.AlignRight)
	if _, err := fmt.Fprint(table, "row\tns/op\tB/op\tallocs/op\tcompact-B/op\treconcile-B/op\tmarkdown-bytes\t\n"); err != nil {
		return err
	}
	reported := func(metrics map[string]float64, metric string) string {
		if figure, held := metrics[metric]; held {
			return strconv.FormatFloat(figure, 'f', 0, 64)
		}
		return "-"
	}
	for _, row := range slices.Sorted(maps.Keys(taken)) {
		metrics := taken[row]
		if _, err := fmt.Fprintf(table, "%s\t%.0f\t%.0f\t%.0f\t%s\t%s\t%.0f\t\n", row, metrics["ns/op"], metrics[bytesPerOp], metrics["allocs/op"],
			reported(metrics, compactBytes), reported(metrics, reconcileBytes), metrics[markdownBytes]); err != nil {
			return err
		}
	}
	return table.Flush()
}

// printBounds prints each bounded row: what it allocated, what came off it, the figure the bound
// holds and the bound itself.
func printBounds(w io.Writer, readings []boundReading) error {
	if _, err := fmt.Fprint(w, "\nthe allocation bounds at the head\n"); err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 2, 8, 2, ' ', tabwriter.AlignRight)
	if _, err := fmt.Fprint(table, "row\tsize\tB/op\tless\tfigure\tbound\tverdict\t\n"); err != nil {
		return err
	}
	for _, reading := range readings {
		verdict := "within"
		switch {
		case reading.Within:
		case reading.Figure < 0:
			verdict = "BELOW ZERO"
		default:
			verdict = "PAST"
		}
		if _, err := fmt.Fprintf(table, "%s\t%s\t%.0f\t%.0f\t%.0f\t%.0f\t%s\t\n",
			reading.Target.Bench+"/"+reading.Target.Row, reading.Size, reading.Row, reading.Taken, reading.Figure, reading.Bound, verdict); err != nil {
			return err
		}
	}
	return table.Flush()
}

// printDifferences prints, for a tree held to no bound, each bounded row: what it allocated, what
// came off it and the figure left, its cold differences among them.
func printDifferences(w io.Writer, tree string, readings []boundReading) error {
	if _, err := fmt.Fprintf(w, "\nthe %s tree's bounded rows, each less the rows its bound subtracts, held to no bound\n", tree); err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 2, 8, 2, ' ', tabwriter.AlignRight)
	if _, err := fmt.Fprint(table, "row\tsize\tB/op\tless\tfigure\t\n"); err != nil {
		return err
	}
	for _, reading := range readings {
		if _, err := fmt.Fprintf(table, "%s\t%s\t%.0f\t%.0f\t%.0f\t\n",
			reading.Target.Bench+"/"+reading.Target.Row, reading.Size, reading.Row, reading.Taken, reading.Figure); err != nil {
			return err
		}
	}
	return table.Flush()
}

// printLaterPasses prints each later pass of tree: the row that runs it, the metric that is its
// figure, the figure and the row's markdown length.
func printLaterPasses(w io.Writer, tree string, readings []laterPassReading) error {
	if _, err := fmt.Fprintf(w, "\nthe later passes at the %s, each run to its end and posted apart from the edit it follows\n", tree); err != nil {
		return err
	}
	table := tabwriter.NewWriter(w, 2, 8, 2, ' ', tabwriter.AlignRight)
	if _, err := fmt.Fprint(table, "row\tsize\tmetric\tfigure\tmarkdown-bytes\t\n"); err != nil {
		return err
	}
	for _, reading := range readings {
		if _, err := fmt.Fprintf(table, "%s\t%s\t%s\t%.0f\t%.0f\t\n",
			reading.Pass.Bench+"/"+reading.Pass.Row, reading.Size, reading.Pass.Metric, reading.Figure, reading.Markdown); err != nil {
			return err
		}
	}
	return table.Flush()
}
