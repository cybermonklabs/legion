package askreplay

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strings"
)

// shareCeiling is the most a bar's share may be: at most 5% of the replayed asks that no earlier
// item settles are refused (R4 of the spec, the ceiling the issue check's bar holds).
const shareCeiling = 0.05

// wilsonZ is the 0.975 quantile of the standard normal distribution, which gives a 95% Wilson
// interval.
const wilsonZ = 1.959963984540054

// RunTable is the command ask-repeat-table: it reads the verdict file -verdicts names and writes
// its table (WriteTable) to stdout.
func RunTable(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("ask-repeat-table", flag.ContinueOnError)
	flags.SetOutput(stderr)
	verdicts := flags.String("verdicts", "", "the verdict file: the replay's trial file with the judges' verdicts appended")
	answer := flags.String("answer", "", "the dispatch:// reference of the architect's comment that answers a stop; with it the bar is chosen where a stop holds, and printed beside it")
	flags.Usage = func() {
		fmt.Fprint(flags.Output(), `usage: ask-repeat-table -verdicts <file> [-answer <dispatch:// comment ref>]

Computes the table of the ask repeat replay from its verdict file alone (dispatch://INFRA-7188,
plan Step 5): each stop of the bar's choice, the sample's settled share and its 95% Wilson
interval, the denominator, the asks refused at each bar from 0.95 down to 0.50 and, where every
refused pair at a bar holds verdicts of two judges, those with a settling pair, those with none and
the share; and the bar chosen, or why none is.

`)
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", flags.Args())
	}
	if *verdicts == "" {
		return errors.New("-verdicts names no file")
	}
	file, err := ReadTrialFile(*verdicts)
	if err != nil {
		return fmt.Errorf("read %s: %w", *verdicts, err)
	}
	return WriteTable(stdout, file, *answer)
}

// WriteTable writes the table of the replay from the trial file alone, as the plan's
// "ask-repeat-table" and "The share at bar b" say:
//
//   - a `stop:` line for each count that stops the choice of the bar: items reserved to their author
//     above zero, and no-trial asks more than a tenth of the replayed asks (R4 of the spec); and
//     blocks withheld for want of an established id or for an unverified id, and versions withheld
//     for a refused block read, above zero (the stop the plan adds beside R4's two, since those too
//     are text the replay does not read). Where one holds, no bar is chosen unless answer names the
//     architect's answer, a dispatch:// comment reference, which is printed beside the bar;
//   - the sample's settled share and its 95% Wilson interval: a sampled ask is settled where either
//     judge found an item that settles it, and the sample is judged where every sampled ask holds
//     verdicts of two different judges;
//   - the denominator, one for every bar: the trials times one less the upper end of that interval
//     (the trials are the one population of the sample, the numerator and the denominator; the
//     replayed asks serve only the stop for no-trial asks);
//   - for each bar of the grid, the asks refused: an unresolved trial at every bar, and a resolved
//     one where its matches at that bar are not empty. Where every refused pair at the bar holds
//     verdicts of two different judges, those asks with a settling pair (a pair settles only where
//     every judge of it says so), those with none, and the share, those with none over the
//     denominator; else "not judged" and no share, a missing verdict never counted as
//     does_not_settle. An unresolved trial lists no pair and counts with none;
//   - the bar: the lowest of the grid whose share is at most 5%, where the sample and every bar of
//     the grid are judged, since a lower bar can bring a refused ask a settling match and lower its
//     share; else the words that say why no bar is set.
func WriteTable(w io.Writer, file *TrialFile, answer string) error {
	if answer != "" && (!strings.HasPrefix(answer, "dispatch://") || !strings.Contains(answer, "/comment/")) {
		return fmt.Errorf("-answer %q is no dispatch:// comment reference, dispatch://KEY/comment/<id>", answer)
	}
	summary := file.Summary
	var lines []string
	add := func(format string, values ...any) { lines = append(lines, fmt.Sprintf(format, values...)) }

	add("trials: %d of %d replayed asks, %d no-trial asks", summary.Trials, summary.ReplayedAsks, summary.NoTrialAsks)
	add("items reserved to their author, detected by the export: %d", summary.ReservedItems)
	add("blocks withheld for want of an established id: %d; for an unverified id: %d", summary.BlocksUnestablished, summary.BlocksUnverified)
	add("versions withheld for a refused block read: %d", summary.VersionsRefused)
	stops := stopsOf(summary)
	for _, stop := range stops {
		add("stop: %s", stop)
	}

	// sampleWhy says why no share can be computed, "" where one can.
	denominator, sampleWhy := 0.0, ""
	settled, unjudged := sampleSettled(file)
	switch size := len(summary.Sample); {
	case size == 0:
		sampleWhy = "the summary samples no ask"
		add("sample: none: %s", sampleWhy)
		add("denominator: none: %s", sampleWhy)
	case unjudged > 0:
		sampleWhy = "the sample is not judged"
		add("sample: %d asks (seed %d): not judged: %s verdicts of two judges", size, summary.Seed,
			count(unjudged, "sampled ask lacks", "sampled asks lack"))
		add("denominator: none: %s", sampleWhy)
	default:
		low, high := wilson(settled, size)
		add("sample: %d asks (seed %d): %d settled, share %s, 95%% Wilson interval %s to %s",
			size, summary.Seed, settled, percent(float64(settled)/float64(size)), percent(low), percent(high))
		denominator = float64(summary.Trials) * (1 - high)
		add("denominator: %.2f = %d trials × (1 − %.6f)", denominator, summary.Trials, high)
		if denominator <= 0 {
			sampleWhy = "the denominator is 0"
		}
	}

	rows := barRows(file)
	notJudged, chosen := 0, -1
	for index, row := range rows {
		switch {
		case row.unjudged > 0:
			notJudged++
			add("bar %.2f: refused %d; not judged: %s verdicts of two judges", row.bar, row.refused,
				count(row.unjudged, "refused pair lacks", "refused pairs lack"))
		case sampleWhy != "":
			add("bar %.2f: refused %d; with a settling pair %d, with none %d; no share: %s", row.bar, row.refused, row.settling, row.none, sampleWhy)
		default:
			share := float64(row.none) / denominator
			add("bar %.2f: refused %d; with a settling pair %d, with none %d; share %s", row.bar, row.refused, row.settling, row.none, percent(share))
			if share <= shareCeiling {
				chosen = index
			}
		}
	}

	switch {
	case len(stops) > 0 && answer == "":
		add("bar: none: a stop holds, and no bar is chosen until the architect answers on the issue (-answer <dispatch:// comment ref>)")
	case sampleWhy != "":
		add("bar: none: %s", sampleWhy)
	case notJudged > 0:
		add("bar: none: %s not judged", count(notJudged, "bar is", "bars are"))
	case chosen < 0:
		add("bar: none: no bar of the grid holds 5%%")
	case answer != "":
		add("bar: %.2f, on the architect's answer %s", rows[chosen].bar, answer)
	default:
		add("bar: %.2f", rows[chosen].bar)
	}
	_, err := io.WriteString(w, strings.Join(lines, "\n")+"\n")
	return err
}

// stopsOf is each count of the summary that stops the choice of the bar, as its stop line says it.
func stopsOf(summary Summary) []string {
	var stops []string
	if summary.ReservedItems > 0 {
		stops = append(stops, count(summary.ReservedItems, "item reserved to its author", "items reserved to their author")+
			" detected by the export, above zero (R4)")
	}
	if summary.NoTrialAsks*10 > summary.ReplayedAsks {
		stops = append(stops, fmt.Sprintf("%s of %d replayed asks, more than a tenth (R4)",
			count(summary.NoTrialAsks, "no-trial ask", "no-trial asks"), summary.ReplayedAsks))
	}
	const added = ", above zero (the stop the plan adds beside R4's two)"
	if summary.BlocksUnestablished > 0 {
		stops = append(stops, count(summary.BlocksUnestablished, "block", "blocks")+" withheld for want of an established id"+added)
	}
	if summary.BlocksUnverified > 0 {
		stops = append(stops, count(summary.BlocksUnverified, "block", "blocks")+" withheld for an unverified id"+added)
	}
	if summary.VersionsRefused > 0 {
		stops = append(stops, count(summary.VersionsRefused, "version", "versions")+" withheld for a refused block read"+added)
	}
	return stops
}

// sampleSettled counts the sampled asks that either judge found settled, and those that lack
// verdicts of two different judges.
func sampleSettled(file *TrialFile) (settled, unjudged int) {
	judges := map[string]map[string]bool{}
	for _, verdict := range file.SampleVerdicts {
		if judges[verdict.Ask] == nil {
			judges[verdict.Ask] = map[string]bool{}
		}
		judges[verdict.Ask][verdict.Judge] = verdict.Verdict == VerdictSettled
	}
	for _, ask := range file.Summary.Sample {
		if len(judges[ask]) < 2 {
			unjudged++
		}
		for _, found := range judges[ask] {
			if found {
				settled++
				break
			}
		}
	}
	return settled, unjudged
}

// barRow is one bar's counts: the asks refused, those with a settling pair and with none, and the
// refused pairs that lack verdicts of two different judges.
type barRow struct {
	bar                               float64
	refused, settling, none, unjudged int
}

// barRows counts each bar of the grid.
func barRows(file *TrialFile) []barRow {
	verdicts := map[Pair]map[string]string{}
	for _, verdict := range file.PairVerdicts {
		pair := Pair{Ask: verdict.Ask, Item: verdict.Item}
		if verdicts[pair] == nil {
			verdicts[pair] = map[string]string{}
		}
		verdicts[pair][verdict.Judge] = verdict.Verdict
	}
	rows := make([]barRow, len(bars))
	for index, bar := range bars {
		row := barRow{bar: bar}
		for _, trial := range file.Trials {
			if trial.Unresolved {
				row.refused++
				row.none++
				continue
			}
			matches := trial.Bars[index].Matches
			if len(matches) == 0 {
				continue
			}
			row.refused++
			settling := false
			for _, match := range matches {
				byJudge := verdicts[Pair{Ask: trial.Ask, Item: match.ItemName}]
				if len(byJudge) < 2 {
					row.unjudged++
					continue
				}
				settles := true
				for _, verdict := range byJudge {
					settles = settles && verdict == VerdictSettles
				}
				settling = settling || settles
			}
			if settling {
				row.settling++
			} else {
				row.none++
			}
		}
		rows[index] = row
	}
	return rows
}

// wilson is the 95% Wilson score interval of settled successes in n trials.
func wilson(settled, n int) (low, high float64) {
	size := float64(n)
	share, z2 := float64(settled)/size, wilsonZ*wilsonZ
	center := (share + z2/(2*size)) / (1 + z2/size)
	half := wilsonZ * math.Sqrt(share*(1-share)/size+z2/(4*size*size)) / (1 + z2/size)
	return max(0, center-half), min(1, center+half)
}

func percent(share float64) string { return fmt.Sprintf("%.2f%%", 100*share) }

// count writes n with the singular or the plural that follows it.
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
