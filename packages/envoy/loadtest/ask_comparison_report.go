package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const (
	askComparisonP95Ms       = 500
	askComparisonP99Ms       = 2000
	askComparisonSearchP95Ms = 1000
	askComparisonBeyondBase  = 20

	askComparisonSearchP99Ms  = 2500
	askComparisonSlowSearchMs = 3000
)

const askComparisonShareRate = 18

const (
	needComparisonsMade     = "comparisons-made"
	needMadeButForTime      = "made-but-for-time"
	needRefusal             = "refusal"
	needSlowControlAtMedian = "slow-control-median"
	needSlowControlAtP95    = "slow-control-p95"
	needSlowBaseSearch      = "slow-base-search"
)

var askComparisonNeeds = []string{needComparisonsMade, needMadeButForTime, needRefusal, needSlowControlAtMedian, needSlowControlAtP95, needSlowBaseSearch}

type askComparisonSide struct {
	Side   string  `json:"side"`
	Build  string  `json:"build,omitempty"`
	Blocks int     `json:"blocks"`
	Rate   float64 `json:"rate_per_minute"`
	Lowest float64 `json:"lowest_reached_per_minute"`

	LowestP95Ms  int64 `json:"lowest_block_p95_ms"`
	HighestP95Ms int64 `json:"highest_block_p95_ms"`
	askComparisonCosts
}

func sideOfAskComparison(blocks []askComparisonBlock) askComparisonSide {
	side := askComparisonSide{Side: blocks[0].Side, Build: blocks[0].Build, Rate: blocks[0].RatePerMinute, Blocks: len(blocks), Lowest: blocks[0].ReachedPerMinute}
	side.NotMade, side.TrySearchRead = map[string]int{}, map[string]int{}
	var p95s []int64
	for _, block := range blocks {
		side.Lowest = min(side.Lowest, block.ReachedPerMinute)
		side.Asked += block.Asked
		side.Created += block.Created
		side.Late += block.Late
		side.LatestMs = max(side.LatestMs, block.LatestMs)
		side.PoolWaits += block.PoolWaits
		side.NoRelatedCheck += block.NoRelatedCheck
		side.Compared += block.Compared
		side.Named += block.Named
		side.Refusals += block.Refusals
		side.FailedRequests += block.FailedRequests
		side.TryMs = append(side.TryMs, block.TryMs...)
		side.TryEmbedMs = append(side.TryEmbedMs, block.TryEmbedMs...)
		side.TrySearchMs = append(side.TrySearchMs, block.TrySearchMs...)
		side.TryModelMs = append(side.TryModelMs, block.TryModelMs...)
		side.TryOwnMs = append(side.TryOwnMs, block.TryOwnMs...)
		side.Unanswered += block.Unanswered
		side.CreateMs = append(side.CreateMs, block.CreateMs...)
		side.CreateAloneMs = append(side.CreateAloneMs, block.CreateAloneMs...)
		if len(block.CreateAloneMs) > 0 {
			p95s = append(p95s, nearestRank(slices.Sorted(slices.Values(block.CreateAloneMs)), 95))
		}
		for reason, n := range block.NotMade {
			side.NotMade[reason] += n
		}
		for read, n := range block.TrySearchRead {
			side.TrySearchRead[read] += n
		}
		for _, failure := range block.Failures {
			side.fail("block %d: %s", block.Pair, failure)
		}
	}
	if len(p95s) > 0 {
		side.LowestP95Ms, side.HighestP95Ms = slices.Min(p95s), slices.Max(p95s)
	}
	for _, times := range [][]int64{side.TryMs, side.TryEmbedMs, side.TrySearchMs, side.TryModelMs, side.TryOwnMs, side.CreateMs, side.CreateAloneMs} {
		slices.Sort(times)
	}
	return side
}

func (s askComparisonSide) notMade() int { return sumOf(s.NotMade) }

func sumOf(counts map[string]int) int {
	n := 0
	for _, count := range counts {
		n += count
	}
	return n
}

func countsByName(counts map[string]int) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(counts)) {
		_, _ = fmt.Fprintf(&b, "; %s: %d", name, counts[name])
	}
	return b.String()
}

func percentileCell(sorted []int64, p int) string {
	if len(sorted) == 0 {
		return "-"
	}
	return num(float64(nearestRank(sorted, p)), 0)
}

func shareOf(part, whole int) string {
	if whole == 0 {
		return "of none"
	}
	return fmt.Sprintf("%d of %d (%s%%)", part, whole, strconv.FormatFloat(float64(part)*100/float64(whole), 'f', 1, 64))
}

func printAskComparisonSides(out io.Writer, sides []askComparisonSide) {
	var b strings.Builder
	b.WriteString("\n| Side | Build | Created / asked | Asked a minute | Lowest reached | Late | Create p95 / p99 | Create without the search p50 / p95 / p99 | Creates that waited for a connection |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	pair := func(times []int64) string { return percentileCell(times, 95) + " / " + percentileCell(times, 99) }
	for _, s := range sides {
		_, _ = fmt.Fprintf(&b, "| %s | %s | %d / %d | %s | %s | %d, the latest %d ms | %s | %s / %s | %d |\n",
			s.Side, s.Build, s.Created, s.Asked, num(s.Rate, 1), num(s.Lowest, 1), s.Late, s.LatestMs, pair(s.CreateMs),
			percentileCell(s.CreateAloneMs, 50), pair(s.CreateAloneMs), s.PoolWaits)
	}
	_, _ = fmt.Fprintf(&b, "\nTimes are the server's, in milliseconds. A create waited for a connection when db_wait_ms was %d or more.\n", poolWaitMs)
	for _, s := range sides {
		if s.NoRelatedCheck > 0 {
			_, _ = fmt.Fprintf(&b, "%s: %s no row in related_checks, and counts with its whole time.\n", s.Side, counted(s.NoRelatedCheck, "create has", "creates have"))
		}
		if s.Side == askComparisonBase && s.Blocks > 1 {
			_, _ = fmt.Fprintf(&b, "%s: the create without its search took %d to %d ms at p95 from block to block.\n", s.Side, s.LowestP95Ms, s.HighestP95Ms)
		}
		if s.Side != askComparisonHead && s.Compared == 0 {
			continue
		}
		_, _ = fmt.Fprintf(&b, "\n| A try (%s) | Tries that began it | p50 | p95 | p99 | Longest |\n| --- | --- | --- | --- | --- | --- |\n", s.Side)
		for _, part := range []struct {
			name  string
			times []int64
		}{{"whole", s.TryMs}, {"the embedder", s.TryEmbedMs}, {"the search and its wait for a turn", s.TrySearchMs}, {"the model", s.TryModelMs}, {"its own work", s.TryOwnMs}} {
			_, _ = fmt.Fprintf(&b, "| %s | %d | %s | %s | %s | %s |\n", part.name, len(part.times), percentileCell(part.times, 50), percentileCell(part.times, 95), percentileCell(part.times, 99), percentileCell(part.times, 100))
		}
		_, _ = fmt.Fprintf(&b, "\n%s: comparisons not made: %s%s", s.Side, shareOf(s.notMade(), s.Compared), countsByName(s.NotMade))
		_, _ = fmt.Fprintf(&b, ".\n%s: tries whose search said how it read: %d%s", s.Side, sumOf(s.TrySearchRead), countsByName(s.TrySearchRead))
		_, _ = fmt.Fprintf(&b, ".\n%s: tries that Dispatch did not answer within %s: %d", s.Side, askComparisonLimit, s.Unanswered)
		_, _ = fmt.Fprintf(&b, ".\n%s: refusals that came in time, of the verdicts that named a question: %s.\n", s.Side, shareOf(s.Refusals, s.Named))
	}
	_, _ = io.WriteString(out, b.String())
}

type askComparisonReport struct {
	Notes   []string            `json:"notes,omitempty"`
	Sides   []askComparisonSide `json:"sides"`
	Failed  []string            `json:"failed,omitempty"`
	Outside []string            `json:"outside,omitempty"`
	Near    []string            `json:"near_the_bound,omitempty"`
}

type askComparisonReportOptions struct {
	sides        map[string]int
	needs        []string
	judge        bool
	judgeOverlap bool
	judgeSearch  bool
	margin       int
	notes        []string
	out          string
	blocks       []askComparisonBlock
}

func runAskComparisonReport(args []string, stdout, stderr io.Writer) int {
	opts, code := askComparisonReportArgs(args, stdout, stderr)
	if code >= 0 {
		return code
	}
	report, err := reportAskComparison(opts)
	if err == nil && opts.out != "" {
		err = writeAskComparisonFile(opts.out, report)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "loadgen ask-comparison report: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "# What comparing a question costs")
	for _, note := range report.Notes {
		_, _ = fmt.Fprintf(stdout, "\n- %s", note)
	}
	_, _ = fmt.Fprintln(stdout)
	printAskComparisonSides(stdout, report.Sides)
	printAskComparisonOverlap(stdout, report.Sides)
	for _, list := range []struct {
		title   string
		reasons []string
	}{{"Failed", report.Failed}, {"Outside its bound", report.Outside}, {"Too near its bound to tell", report.Near}} {
		for _, reason := range list.reasons {
			_, _ = fmt.Fprintf(stdout, "\n%s: %s.", list.title, reason)
		}
	}
	switch {
	case len(report.Failed) > 0:
		_, _ = fmt.Fprintln(stdout, "\n\nResult: failed")
		return 1
	case len(report.Outside) > 0:
		_, _ = fmt.Fprintln(stdout, "\n\nResult: outside its bounds")
		return 3
	case len(report.Near) > 0:
		_, _ = fmt.Fprintln(stdout, "\n\nResult: more blocks must decide")
		return 5
	case opts.judge || opts.judgeOverlap || opts.judgeSearch:
		_, _ = fmt.Fprintln(stdout, "\nResult: pass, inside every bound")
	default:
		_, _ = fmt.Fprintln(stdout, "\nResult: pass; no bound was judged")
	}
	return 0
}

func askComparisonReportArgs(args []string, stdout, stderr io.Writer) (opts askComparisonReportOptions, code int) {
	opts.sides = map[string]int{}
	fs := flag.NewFlagSet("ask-comparison report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Func("side", "a side and how many questions its blocks asked together, as head=5000; repeatable, one for each side", func(value string) error {
		name, count, _ := strings.Cut(value, "=")
		n, err := strconv.Atoi(count)
		if err != nil || n <= 0 || !slices.Contains(askComparisonSides, name) {
			return fmt.Errorf("want one of %s, an = and a number above 0", strings.Join(askComparisonSides, ", "))
		}
		opts.sides[name] = n
		return nil
	})
	fs.Func("need", "what must hold beside each side's own rules, with commas between: "+strings.Join(askComparisonNeeds, ", "), func(value string) error {
		for _, need := range strings.Split(value, ",") {
			if !slices.Contains(askComparisonNeeds, need) {
				return fmt.Errorf("%q is none of %s", need, strings.Join(askComparisonNeeds, ", "))
			}
			opts.needs = append(opts.needs, need)
		}
		return nil
	})
	fs.BoolVar(&opts.judge, "judge", false, fmt.Sprintf("hold the head to its bounds: a try without its embedder, its search and its model, and the create without its search, to %d ms at p95 and %d ms at p99; the create to %d ms beyond the merge base at p95, whose own blocks may lie as far apart; and at %d a minute, in place of the merge base, a try's search to %d ms at p95, at most 1 in %d comparisons not made and at least 9 in 10 refusals in time",
		askComparisonP95Ms, askComparisonP99Ms, askComparisonBeyondBase, askComparisonShareRate, askComparisonSearchP95Ms, askComparisonMadeInShare))
	fs.IntVar(&opts.margin, "margin", 0, fmt.Sprintf("with -judge, how many ms under and over the %d ms beyond the merge base these blocks are too few to tell: within it the report decides nothing and exits 5", askComparisonBeyondBase))
	fs.BoolVar(&opts.judgeOverlap, "judge-overlap", false, fmt.Sprintf("hold the head to what its comparisons may cost the creates beside them: fewer than %d more creates than at the merge base that waited for a connection, and the create without its search at most %d ms slower at the median",
		askComparisonMoreWaits, askComparisonBeyondBase))
	fs.BoolVar(&opts.judgeSearch, "judge-search", false, fmt.Sprintf("hold a try's search at the head, with its wait for a turn, to %d ms at p95 and %d ms at p99, the comparisons not made to 1 in %d, and, as -judge does, the rest of a try and the create without its search to %d ms at p95 and %d ms at p99",
		askComparisonSearchP95Ms, askComparisonSearchP99Ms, askComparisonMadeInSearch, askComparisonP95Ms, askComparisonP99Ms))
	fs.Func("note", "a line that the report begins with; repeatable", func(value string) error {
		opts.notes = append(opts.notes, value)
		return nil
	})
	fs.StringVar(&opts.out, "out", "", "a file for the report as JSON")
	fs.Usage = askComparisonFlagsUsage(fs)
	refuse := func(err error) (askComparisonReportOptions, int) {
		_, _ = fmt.Fprintf(stderr, "loadgen ask-comparison report: %v\n", err)
		return opts, 2
	}
	if err := parseArgs(fs, args); errors.Is(err, flag.ErrHelp) {
		return opts, showAskComparisonHelp(fs, stdout)
	} else if err != nil {
		return opts, 2
	}
	if opts.margin < 0 || opts.margin > askComparisonBeyondBase || opts.margin > 0 && !opts.judge {
		return refuse(fmt.Errorf("-margin must be 0 to %d and needs -judge, not %d", askComparisonBeyondBase, opts.margin))
	}
	if len(opts.sides) == 0 || fs.NArg() == 0 {
		return refuse(errors.New("give each side as -side <name>=<questions>, and the file of each block"))
	}
	for _, path := range fs.Args() {
		var block askComparisonBlock
		if err := readJSONFile(path, &block); err != nil {
			return refuse(err)
		}
		if block.Side == "" || block.Asked == 0 {
			return refuse(fmt.Errorf("%s is no block of ask-comparison", path))
		}
		opts.blocks = append(opts.blocks, block)
	}
	return opts, -1
}

func reportAskComparison(opts askComparisonReportOptions) (askComparisonReport, error) {
	report := askComparisonReport{Notes: opts.notes}
	first := opts.blocks[0]
	bySide := map[string][]askComparisonBlock{}
	for _, block := range opts.blocks {
		held := bySide[block.Side]
		switch {
		case opts.sides[block.Side] == 0:
			return report, fmt.Errorf("a block is of the side %s, which no -side names", block.Side)
		case block.RatePerMinute != first.RatePerMinute || block.Embedder != first.Embedder || block.Project != first.Project || block.Answered != first.Answered:
			return report, fmt.Errorf("block %d of %s does not compare with the first: it ran at %v a minute with %d answered questions and %s, and the first at %v with %d and %s",
				block.Pair, block.Side, block.RatePerMinute, block.Answered, block.Embedder, first.RatePerMinute, first.Answered, first.Embedder)
		case len(held) > 0 && held[0].Build != block.Build:
			return report, fmt.Errorf("the blocks of %s are of two builds, %s and %s", block.Side, held[0].Build, block.Build)
		case slices.ContainsFunc(held, func(other askComparisonBlock) bool { return other.Pair == block.Pair }):
			return report, fmt.Errorf("block %d of %s is given twice", block.Pair, block.Side)
		}
		bySide[block.Side] = append(held, block)
	}
	report.Notes = append(report.Notes, fmt.Sprintf("%d answered questions, %d of them in %s, which has %d open issues", first.Answered, first.AnsweredInProject, first.Project, first.OpenIssues))
	sides := map[string]askComparisonSide{}
	for _, name := range askComparisonSides {
		want := opts.sides[name]
		if want == 0 {
			continue
		}
		if len(bySide[name]) == 0 {
			report.Failed = append(report.Failed, fmt.Sprintf("%s has no block, and %d questions were asked for", name, want))
			continue
		}
		side := sideOfAskComparison(bySide[name])
		side.Asked = want
		sides[name] = side
		report.Sides = append(report.Sides, side)
		for _, reason := range side.failed(want) {
			report.Failed = append(report.Failed, name+": "+reason)
		}
	}
	for _, need := range opts.needs {
		if reason := unmetAskComparisonNeed(need, sides); reason != "" {
			report.Failed = append(report.Failed, reason)
		}
	}
	if opts.judge {
		outside, near, err := judgeAskComparison(sides, first.RatePerMinute, int64(opts.margin))
		if err != nil {
			report.Failed = append(report.Failed, err.Error())
		}
		report.Outside, report.Near = outside, near
	}
	if opts.judgeOverlap {
		outside, err := judgeAskComparisonOverlap(sides)
		if err != nil {
			report.Failed = append(report.Failed, err.Error())
		}
		report.Outside = append(report.Outside, outside...)
	}
	if opts.judgeSearch {
		head := sides[askComparisonHead]
		outside, err := searchOfAskComparisonOutside(head, askComparisonMadeInSearch)
		if err != nil {
			report.Failed = append(report.Failed, err.Error())
		} else if took := nearestRank(head.TrySearchMs, 99); took > askComparisonSearchP99Ms {
			outside = append(outside, fmt.Sprintf("the search of a try took %d ms at p99, over %d", took, askComparisonSearchP99Ms))
		}
		beside, err := ownWorkOfAskComparisonOutside(head)
		if err != nil {
			report.Failed = append(report.Failed, err.Error())
		}
		report.Outside = slices.Concat(report.Outside, outside, beside)
	}
	return report, nil
}

func unmetAskComparisonNeed(need string, sides map[string]askComparisonSide) string {
	head, control := sides[askComparisonHead], sides[askComparisonControl]
	slow := func(p int) string {
		if len(control.CreateAloneMs) == 0 {
			return "the negative control was not measured"
		}
		if took := nearestRank(control.CreateAloneMs, p); took <= askComparisonP95Ms {
			return fmt.Sprintf("the negative control's create without its search took %d ms at p%d, not over %d, so this measurement would not show a create that waits for the comparison",
				took, p, askComparisonP95Ms)
		}
		return ""
	}
	switch need {
	case needComparisonsMade:
		if n := head.notMade(); n > 0 || head.Compared == 0 {
			return fmt.Sprintf("comparisons not made at the head: %s", shareOf(n, head.Compared))
		}
	case needMadeButForTime:
		if n := head.notMade() - head.NotMade["time"] - head.NotMade["unread"]; n > 0 || head.Compared == 0 {
			return fmt.Sprintf("comparisons not made at the head for another reason than time: %s", shareOf(n, head.Compared))
		}
	case needRefusal:
		if head.Named == 0 {
			return "no verdict named a question, so no refusal was seen"
		}
		if head.Refusals < head.Named {
			return fmt.Sprintf("a verdict that named a question gave no refusal: refusals %s", shareOf(head.Refusals, head.Named))
		}
	case needSlowControlAtMedian:
		return slow(50)
	case needSlowControlAtP95:
		return slow(95)
	case needSlowBaseSearch:
		base := sides[askComparisonBase]
		if len(base.TrySearchMs) == 0 {
			return "no try began a search at the merge base"
		}
		if took := nearestRank(base.TrySearchMs, 95); took < askComparisonSlowSearchMs || base.notMade()*2 <= base.Compared {
			return fmt.Sprintf("the search took %d ms at p95 at the merge base, and comparisons not made there are %s; under %d ms, or with most of them made, this measurement would not show a search that is too slow",
				took, shareOf(base.notMade(), base.Compared), askComparisonSlowSearchMs)
		}
	}
	return ""
}

func ownWorkOfAskComparisonOutside(head askComparisonSide) (outside []string, err error) {
	for _, part := range []struct {
		name  string
		times []int64
	}{{"own work of a try", head.TryOwnMs}, {"create without its search", head.CreateAloneMs}} {
		if len(part.times) == 0 {
			return nil, fmt.Errorf("the head has no time of the %s to judge", part.name)
		}
		for _, bound := range []struct {
			p    int
			most int64
		}{{95, askComparisonP95Ms}, {99, askComparisonP99Ms}} {
			if took := nearestRank(part.times, bound.p); took > bound.most {
				outside = append(outside, fmt.Sprintf("the %s took %d ms at p%d, over %d", part.name, took, bound.p, bound.most))
			}
		}
	}
	return outside, nil
}

func judgeAskComparison(sides map[string]askComparisonSide, rate float64, margin int64) (outside, near []string, err error) {
	head, base := sides[askComparisonHead], sides[askComparisonBase]
	outside, err = ownWorkOfAskComparisonOutside(head)
	if err != nil {
		return nil, nil, err
	}
	if rate == askComparisonShareRate {
		if head.Named == 0 {
			return nil, nil, errors.New("no verdict named a question, so the share of refusals that came in time is not known")
		}
		search, err := searchOfAskComparisonOutside(head, askComparisonMadeInShare)
		if err != nil {
			return nil, nil, err
		}
		outside = append(outside, search...)
		if head.Refusals*10 < head.Named*9 {
			outside = append(outside, fmt.Sprintf("refusals that came in time: %s, under 9 in 10", shareOf(head.Refusals, head.Named)))
		}
		return outside, nil, nil
	}
	if len(base.CreateAloneMs) == 0 {
		return nil, nil, errors.New("the merge base has no create to judge the head's against")
	}
	if apart := base.HighestP95Ms - base.LowestP95Ms; apart > askComparisonBeyondBase {
		return nil, nil, fmt.Errorf("the merge base was not steady: its create without its search took %d to %d ms at p95 from block to block, %d apart and not at most %d, so this run cannot show what the head adds",
			base.LowestP95Ms, base.HighestP95Ms, apart, askComparisonBeyondBase)
	}
	beyond := nearestRank(head.CreateAloneMs, 95) - nearestRank(base.CreateAloneMs, 95)
	said := fmt.Sprintf("the create without its search took %d ms more at the head than at the merge base at p95", beyond)
	switch {
	case beyond > askComparisonBeyondBase-margin && beyond < askComparisonBeyondBase+margin:
		near = append(near, fmt.Sprintf("%s, within %d of %d", said, margin, askComparisonBeyondBase))
	case beyond > askComparisonBeyondBase:
		outside = append(outside, fmt.Sprintf("%s, over %d", said, askComparisonBeyondBase))
	}
	return outside, near, nil
}

const (
	askComparisonMadeInShare  = 20
	askComparisonMadeInSearch = 100
)

func searchOfAskComparisonOutside(head askComparisonSide, oneIn int) (outside []string, err error) {
	if len(head.TrySearchMs) == 0 {
		return nil, errors.New("no try began a search, so the time of a search is not known")
	}
	if took := nearestRank(head.TrySearchMs, 95); took > askComparisonSearchP95Ms {
		outside = append(outside, fmt.Sprintf("the search of a try took %d ms at p95, over %d", took, askComparisonSearchP95Ms))
	}
	if n := head.notMade(); n*oneIn > head.Compared {
		outside = append(outside, fmt.Sprintf("comparisons not made: %s, over 1 in %d", shareOf(n, head.Compared), oneIn))
	}
	return outside, nil
}

const askComparisonMoreWaits = 3

func overlapOfAskComparison(head, base askComparisonSide) (waits int, median int64, measured bool) {
	if len(head.CreateAloneMs) == 0 || len(base.CreateAloneMs) == 0 {
		return 0, 0, false
	}
	return head.PoolWaits - base.PoolWaits, nearestRank(head.CreateAloneMs, 50) - nearestRank(base.CreateAloneMs, 50), true
}

func judgeAskComparisonOverlap(sides map[string]askComparisonSide) (outside []string, err error) {
	waits, median, measured := overlapOfAskComparison(sides[askComparisonHead], sides[askComparisonBase])
	if !measured {
		return nil, errors.New("the head or the merge base has no create, so what the comparisons cost the creates is not known")
	}
	const remedy = "bound how many reads of the nearest questions run at one time, and measure again"
	if waits >= askComparisonMoreWaits {
		outside = append(outside, fmt.Sprintf("%d more creates waited for a connection at the head than at the merge base, not fewer than %d: %s", waits, askComparisonMoreWaits, remedy))
	}
	if median > askComparisonBeyondBase {
		outside = append(outside, fmt.Sprintf("the create without its search took %d ms more at the head than at the merge base at the median, over %d: %s", median, askComparisonBeyondBase, remedy))
	}
	return outside, nil
}

func printAskComparisonOverlap(out io.Writer, sides []askComparisonSide) {
	bySide := map[string]askComparisonSide{}
	for _, side := range sides {
		bySide[side.Side] = side
	}
	if waits, median, measured := overlapOfAskComparison(bySide[askComparisonHead], bySide[askComparisonBase]); measured {
		_, _ = fmt.Fprintf(out, "Head less merge base: %+d creates that waited for a connection, %+d ms at the median of the create without its search.\n", waits, median)
	}
}
