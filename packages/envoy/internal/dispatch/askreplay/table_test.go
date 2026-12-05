package askreplay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// verdictFile is a verdict file the test builds: trials, a summary, and the judges' verdicts.
type verdictFile struct {
	summary Summary
	trials  []Trial
	samples []SampleVerdict
	pairs   []PairVerdict
}

// newVerdictFile is a file of replayed asks of which noTrial are no trials and the rest trials
// that matched nothing, the first sampled of them sampled and judged unsettled by judge-a and
// judge-b.
func newVerdictFile(replayed, noTrial, sampled int) *verdictFile {
	file := &verdictFile{summary: Summary{ReplayedAsks: replayed, NoTrialAsks: noTrial, Seed: 7}}
	for index := range replayed - noTrial {
		file.trials = append(file.trials, matched(trialAsk(index)))
	}
	for index := range sampled {
		file.summary.Sample = append(file.summary.Sample, trialAsk(index))
		file.judgeSample(trialAsk(index), "judge-a", nil)
		file.judgeSample(trialAsk(index), "judge-b", nil)
	}
	return file
}

func trialAsk(index int) string { return fmt.Sprintf("dispatch://ACME-1/ask/trial-%04d", index) }

func askItem(name string) ItemName {
	return ItemName{Kind: ItemAsk, Ref: "dispatch://ACME-2/ask/" + name}
}

// matched is a resolved trial whose matches at each bar are the items scoring at or above it,
// best first; with no item it matched nothing, its top score below every bar.
func matched(ask string, items ...Match) Trial {
	top := 0.2
	for _, item := range items {
		top = max(top, item.Score)
	}
	slices.SortStableFunc(items, func(a, b Match) int { return -compareFloat(a.Score, b.Score) })
	trial := Trial{Ask: ask, TopScore: &top}
	for _, bar := range Bars() {
		at := []Match{}
		for _, item := range items {
			if item.Score >= bar {
				at = append(at, item)
			}
		}
		trial.Bars = append(trial.Bars, BarMatch{Bar: bar, Matches: at})
	}
	return trial
}

func compareFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// judgeSample appends a judge's sample verdict: settled by item, or unsettled where item is nil.
func (f *verdictFile) judgeSample(ask, judge string, item *ItemName) {
	verdict := SampleVerdict{Ask: ask, Judge: judge, Verdict: VerdictUnsettled, Item: item,
		Searches: []Search{{Query: "harbour beacon"}, {Query: "beacon amber dusk", Any: true}}, Reason: "no item answers it"}
	if item != nil {
		verdict.Verdict, verdict.Reason = VerdictSettled, ""
	}
	f.samples = append(f.samples, verdict)
}

// judgePair appends a verdict on a pair from each judge given.
func (f *verdictFile) judgePair(ask string, item ItemName, settles bool, judges ...string) {
	for _, judge := range judges {
		verdict := PairVerdict{Ask: ask, Item: item, Judge: judge, Verdict: VerdictDoesNotSettle, Reason: "it answers another question"}
		if settles {
			verdict.Verdict, verdict.Reason = VerdictSettles, "it answers the question as asked"
		}
		f.pairs = append(f.pairs, verdict)
	}
}

// refuse makes trial index refused with the items given, and has both judges judge each pair.
func (f *verdictFile) refuse(index int, settles map[ItemName]bool, items ...Match) {
	f.trials[index] = matched(trialAsk(index), items...)
	for _, item := range items {
		f.judgePair(trialAsk(index), item.ItemName, settles[item.ItemName], "judge-a", "judge-b")
	}
}

// write writes the file, each record in its order, and answers its path.
func (f *verdictFile) write(t *testing.T) string {
	t.Helper()
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encode := func(record any) {
		if err := encoder.Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	for _, trial := range f.trials {
		trial.Record = RecordTrial
		encode(trial)
	}
	f.summary.Record, f.summary.Trials = RecordSummary, len(f.trials)
	encode(f.summary)
	for _, verdict := range f.samples {
		verdict.Record = RecordSampleVerdict
		encode(verdict)
	}
	for _, verdict := range f.pairs {
		verdict.Record = RecordPairVerdict
		encode(verdict)
	}
	path := filepath.Join(t.TempDir(), "verdicts.jsonl")
	if err := os.WriteFile(path, text.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// runTable runs ask-repeat-table over the file at path with args, and answers what it printed.
func runTable(t *testing.T, path string, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr strings.Builder
	err := RunTable(append([]string{"-verdicts", path}, args...), &stdout, &stderr)
	return stdout.String(), err
}

// table runs ask-repeat-table over the file and fails the test where it fails.
func table(t *testing.T, file *verdictFile, args ...string) string {
	t.Helper()
	out, err := runTable(t, file.write(t), args...)
	if err != nil {
		t.Fatalf("ask-repeat-table: %v", err)
	}
	return out
}

// lineOf is the line of the table that starts with prefix.
func lineOf(t *testing.T, table, prefix string) string {
	t.Helper()
	for _, line := range strings.Split(table, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	t.Fatalf("the table holds no line %q:\n%s", prefix, table)
	return ""
}

// requireLines fails the test for each line the table does not hold exactly.
func requireLines(t *testing.T, table string, lines ...string) {
	t.Helper()
	held := strings.Split(table, "\n")
	for _, line := range lines {
		if !slices.Contains(held, line) {
			t.Errorf("the table holds no line %q:\n%s", line, table)
		}
	}
}

// ask-repeat-table computes the table from the verdict file alone, as the plan's "ask-repeat-table"
// and "The share at bar b" say (dispatch://INFRA-7188, plan Step 5).
func TestAskRepeatTableFromAVerdictFile(t *testing.T) {
	t.Run("47 unsettled trials refused fail the bar over the trials, which the replayed asks would pass", func(t *testing.T) {
		// 1,000 replayed asks, 100 of them no trials: none of the 400 sampled settled, so the upper
		// end of the Wilson interval is 1.96²/(400 + 1.96²) = 0.9512%, and the denominator is
		// 900 × (1 − 0.009512) = 891.44. 47 over it is 5.27%, above 5%; over the 1,000 replayed asks
		// it would be 47 / 990.49 = 4.75%, which passes.
		file := newVerdictFile(1000, 100, 400)
		for index := 400; index < 447; index++ {
			file.refuse(index, nil, Match{ItemName: askItem(fmt.Sprint(index)), Score: 0.95})
		}
		out := table(t, file)
		requireLines(t, out,
			"trials: 900 of 1000 replayed asks, 100 no-trial asks",
			"sample: 400 asks (seed 7): 0 settled, share 0.00%, 95% Wilson interval 0.00% to 0.95%",
			"denominator: 891.44 = 900 trials × (1 − 0.009512)",
			"bar: none: no bar of the grid holds 5%",
		)
		for _, bar := range Bars() {
			requireLines(t, out, fmt.Sprintf("bar %.2f: refused 47; with a settling pair 0, with none 47; share 5.27%%", bar))
		}
		if strings.Contains(out, "stop:") || strings.Contains(out, "4.75%") {
			t.Errorf("100 no-trial asks of 1,000 stop the bar, or the share is counted over the replayed asks:\n%s", out)
		}
	})

	t.Run("a grid failing at 0.95 holds at 0.90, where a refused ask gains a settling match", func(t *testing.T) {
		// 45 asks refused at 0.95 with a match that does not settle: 45 / 891.44 = 5.05%. At 0.90 one
		// of them gains a match that settles it: 44 / 891.44 = 4.94%; another gains one that one judge
		// alone says settles, which settles nothing. From 0.85 two more asks are refused:
		// 46 / 891.44 = 5.16%. So 0.90 is the lowest bar that holds.
		file := newVerdictFile(1000, 100, 400)
		settling, disputed := askItem("settling"), askItem("disputed")
		for index := 400; index < 445; index++ {
			items := []Match{{ItemName: askItem(fmt.Sprint(index)), Score: 0.96}}
			if index == 400 {
				items = append(items, Match{ItemName: settling, Score: 0.92})
			}
			file.refuse(index, map[ItemName]bool{settling: true}, items...)
		}
		file.trials[401] = matched(trialAsk(401), Match{ItemName: askItem("401"), Score: 0.96}, Match{ItemName: disputed, Score: 0.91})
		file.judgePair(trialAsk(401), disputed, true, "judge-a")
		file.judgePair(trialAsk(401), disputed, false, "judge-b")
		file.refuse(445, nil, Match{ItemName: askItem("445"), Score: 0.86})
		file.refuse(446, nil, Match{ItemName: askItem("446"), Score: 0.86})
		out := table(t, file)
		requireLines(t, out,
			"bar 0.95: refused 45; with a settling pair 0, with none 45; share 5.05%",
			"bar 0.90: refused 45; with a settling pair 1, with none 44; share 4.94%",
			"bar 0.85: refused 47; with a settling pair 1, with none 46; share 5.16%",
			"bar 0.50: refused 47; with a settling pair 1, with none 46; share 5.16%",
			"bar: 0.90",
		)
	})

	t.Run("a bar lacking a verdict prints no share, and no bar is chosen", func(t *testing.T) {
		// Ten asks refused from 0.95 are judged; at 0.50 one more is refused, its pair judged by one
		// judge alone, so 0.50 is not judged though 0.55 holds, and the one verdict is never read
		// as both.
		file := newVerdictFile(1000, 100, 400)
		for index := 400; index < 410; index++ {
			file.refuse(index, nil, Match{ItemName: askItem(fmt.Sprint(index)), Score: 0.97})
		}
		lone := askItem("lone")
		file.trials[410] = matched(trialAsk(410), Match{ItemName: lone, Score: 0.50})
		file.judgePair(trialAsk(410), lone, false, "judge-a")
		out := table(t, file)
		requireLines(t, out,
			"bar 0.55: refused 10; with a settling pair 0, with none 10; share 1.12%",
			"bar 0.50: refused 11; not judged: 1 refused pair lacks verdicts of two judges",
			"bar: none: 1 bar is not judged",
		)
	})

	t.Run("an unresolved trial counts as refused with no settling pair at every bar, a trial that matched nothing at none", func(t *testing.T) {
		file := newVerdictFile(1000, 100, 400)
		file.trials[0] = Trial{Ask: trialAsk(0), Unresolved: true}
		nothing := 0.0
		file.trials[1] = matched(trialAsk(1))
		file.trials[1].TopScore = &nothing
		out := table(t, file)
		for _, bar := range Bars() {
			requireLines(t, out, fmt.Sprintf("bar %.2f: refused 1; with a settling pair 0, with none 1; share 0.11%%", bar))
		}
		requireLines(t, out, "bar: 0.50")
		if raw, err := os.ReadFile(file.write(t)); err != nil || strings.Contains(strings.SplitN(string(raw), "\n", 2)[0], "score") {
			t.Errorf("the unresolved trial's record holds a score: %s (%v)", strings.SplitN(string(raw), "\n", 2)[0], err)
		}
	})

	t.Run("a decision at 0.85 replaced at 0.70 by the ask it cites is judged at its own bars, the ask at its own", func(t *testing.T) {
		file := newVerdictFile(1000, 100, 400)
		decision := ItemName{Kind: ItemDecision, Ref: "dispatch://ACME-3/artifact/decisions-md@v2", Heading: "Ferry schedule", Occurrence: 1}
		cited := askItem("cited")
		top := 0.87
		trial := Trial{Ask: trialAsk(400), TopScore: &top}
		for _, bar := range Bars() {
			at := []Match{}
			switch {
			case bar <= 0.70:
				at = append(at, Match{ItemName: cited, Score: 0.72})
			case bar <= 0.85:
				at = append(at, Match{ItemName: decision, Score: 0.87})
			}
			trial.Bars = append(trial.Bars, BarMatch{Bar: bar, Matches: at})
		}
		file.trials[400] = trial
		file.judgePair(trialAsk(400), decision, true, "judge-a", "judge-b")
		judged := *file
		judged.pairs = slices.Clone(file.pairs)
		judged.judgePair(trialAsk(400), cited, false, "judge-a", "judge-b")
		out := table(t, &judged)
		requireLines(t, out,
			"bar 0.90: refused 0; with a settling pair 0, with none 0; share 0.00%",
			"bar 0.85: refused 1; with a settling pair 1, with none 0; share 0.00%",
			"bar 0.75: refused 1; with a settling pair 1, with none 0; share 0.00%",
			"bar 0.70: refused 1; with a settling pair 0, with none 1; share 0.11%",
			"bar 0.50: refused 1; with a settling pair 0, with none 1; share 0.11%",
			"bar: 0.50",
		)
		// With no verdict on the cited ask, the bars that list the decision alone stay judged.
		out = table(t, file)
		requireLines(t, out,
			"bar 0.75: refused 1; with a settling pair 1, with none 0; share 0.00%",
			"bar 0.70: refused 1; not judged: 1 refused pair lacks verdicts of two judges",
			"bar: none: 5 bars are not judged",
		)
	})

	t.Run("a sampled ask is settled where either judge found a settling item", func(t *testing.T) {
		file := newVerdictFile(1000, 100, 400)
		for index := range 80 {
			judge := "judge-a"
			if index >= 40 {
				judge = "judge-b"
			}
			for place := range file.samples {
				if file.samples[place].Ask == trialAsk(index) && file.samples[place].Judge == judge {
					item := askItem("earlier")
					file.samples[place] = SampleVerdict{Ask: trialAsk(index), Judge: judge, Verdict: VerdictSettled, Item: &item,
						Searches: []Search{{Query: "harbour beacon"}}}
				}
			}
		}
		out := table(t, file)
		// 80 of 400: 20.00%, its 95% Wilson interval 16.37% to 24.20%, and 900 × (1 − 0.241970).
		requireLines(t, out,
			"sample: 400 asks (seed 7): 80 settled, share 20.00%, 95% Wilson interval 16.37% to 24.20%",
			"denominator: 682.23 = 900 trials × (1 − 0.241970)",
		)
		file.samples = file.samples[:len(file.samples)-1]
		out = table(t, file)
		requireLines(t, out,
			"sample: 400 asks (seed 7): not judged: 1 sampled ask lacks verdicts of two judges",
			"denominator: none: the sample is not judged",
			"bar 0.95: refused 0; with a settling pair 0, with none 0; no share: the sample is not judged",
			"bar: none: the sample is not judged",
		)
	})
}

// A count that stops the choice of the bar prints a `stop:` line with the count, and no bar is
// chosen until -answer names the architect's answer, which the table prints beside the bar: items
// reserved to their author above zero, no-trial asks more than a tenth of the replayed asks (R4),
// and blocks or versions the export withheld above zero (the stop the plan adds).
func TestAskRepeatTableNamesEachStop(t *testing.T) {
	const answer = "dispatch://ACME-7/comment/2f0c51d4-9a43-4b8e-a8f5-6c1f5d0e2a11"
	// stopFile is a file of 500 replayed asks with 400 distinct trials sampled and judged twice,
	// 100 of them settled, whose bars hold from 0.95 to 0.70 and fail below.
	stopFile := func(noTrial int, counts func(*Summary)) *verdictFile {
		file := newVerdictFile(500, noTrial, 400)
		for place := range file.samples[:100] {
			item := askItem("earlier")
			file.samples[2*place].Verdict, file.samples[2*place].Item, file.samples[2*place].Reason = VerdictSettled, &item, ""
		}
		for index := 400; index < 403; index++ {
			file.refuse(index, nil, Match{ItemName: askItem(fmt.Sprint(index)), Score: 0.99})
		}
		for index := 403; index < 440; index++ {
			file.refuse(index, nil, Match{ItemName: askItem(fmt.Sprint(index)), Score: 0.66})
		}
		counts(&file.summary)
		return file
	}
	for _, c := range []struct {
		name  string
		file  *verdictFile
		stops []string
	}{
		{"one item reserved to its author", stopFile(0, func(s *Summary) { s.ReservedItems = 1 }),
			[]string{"stop: 1 item reserved to its author detected by the export, above zero (R4)"}},
		{"51 no-trial asks of 500", stopFile(51, func(*Summary) {}),
			[]string{"stop: 51 no-trial asks of 500 replayed asks, more than a tenth (R4)"}},
		{"exactly 50 no-trial asks of 500", stopFile(50, func(*Summary) {}), nil},
		{"withheld blocks and versions", stopFile(0, func(s *Summary) {
			s.BlocksUnestablished, s.BlocksUnverified, s.VersionsRefused = 2, 1, 1
		}), []string{
			"stop: 2 blocks withheld for want of an established id, above zero (the stop the plan adds beside R4's two)",
			"stop: 1 block withheld for an unverified id, above zero (the stop the plan adds beside R4's two)",
			"stop: 1 version withheld for a refused block read, above zero (the stop the plan adds beside R4's two)",
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := table(t, c.file)
			var stops []string
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, "stop:") {
					stops = append(stops, line)
				}
			}
			if !slices.Equal(stops, c.stops) {
				t.Errorf("the stops are %q, want %q:\n%s", stops, c.stops, out)
			}
			if lineOf(t, out, "bar 0.70:") == "" || !strings.HasSuffix(lineOf(t, out, "bar 0.65:"), "%") {
				t.Fatalf("the grid is not judged:\n%s", out)
			}
			if c.stops == nil {
				requireLines(t, out, "bar: 0.70")
				return
			}
			requireLines(t, out, "bar: none: a stop holds, and no bar is chosen until the architect answers on the issue (-answer <dispatch:// comment ref>)")
			requireLines(t, table(t, c.file, "-answer", answer), "bar: 0.70, on the architect's answer "+answer)
		})
	}

	t.Run("an answer that is no dispatch:// comment reference is refused", func(t *testing.T) {
		file := stopFile(0, func(s *Summary) { s.ReservedItems = 1 })
		if out, err := runTable(t, file.write(t), "-answer", "https://example.com/answer"); err == nil {
			t.Errorf("the table took the answer:\n%s", out)
		}
	})
}

// A verdict a judge mistyped is refused, naming its line, never read as missing or as another
// item's; so is a file the replay did not finish and a record the format does not name.
func TestReadTrialFileRefusesWhatTheFormatDoesNotName(t *testing.T) {
	file := newVerdictFile(3, 1, 2)
	file.refuse(0, nil, Match{ItemName: askItem("one"), Score: 0.9})
	raw, err := os.ReadFile(file.write(t))
	if err != nil {
		t.Fatal(err)
	}
	valid := strings.TrimRight(string(raw), "\n")
	if _, err := readTrialFile(strings.NewReader(valid)); err != nil {
		t.Fatalf("the file the test built is refused: %v", err)
	}
	trials := strings.SplitN(valid, "\n", 3)
	for _, c := range []struct{ name, text, want string }{
		{"a member the format does not name", valid + "\n" + `{"record":"pair_verdict","ask":"` + trialAsk(0) + `","item":{"kind":"ask","ref":"dispatch://ACME-2/ask/one"},"judge":"judge-c","verdict":"settles","reason":"r","note":"x"}`, "line 10"},
		{"a pair no bar lists", valid + "\n" + `{"record":"pair_verdict","ask":"` + trialAsk(1) + `","item":{"kind":"ask","ref":"dispatch://ACME-2/ask/one"},"judge":"judge-c","verdict":"settles","reason":"r"}`, "no bar of that trial lists that item"},
		{"a second verdict of one judge", valid + "\n" + `{"record":"pair_verdict","ask":"` + trialAsk(0) + `","item":{"kind":"ask","ref":"dispatch://ACME-2/ask/one"},"judge":"judge-a","verdict":"settles","reason":"r"}`, "a second verdict of judge-a"},
		{"a verdict that is no verdict", valid + "\n" + `{"record":"pair_verdict","ask":"` + trialAsk(0) + `","item":{"kind":"ask","ref":"dispatch://ACME-2/ask/one"},"judge":"judge-c","verdict":"settled","reason":"r"}`, "is neither settles nor does_not_settle"},
		{"settled naming no item", valid + "\n" + `{"record":"sample_verdict","ask":"` + trialAsk(0) + `","judge":"judge-c","verdict":"settled","searches":[{"query":"beacon"}]}`, "settled names no item"},
		{"a verdict on an ask not sampled", valid + "\n" + `{"record":"sample_verdict","ask":"` + trialAsk(5) + `","judge":"judge-c","verdict":"unsettled","searches":[{"query":"beacon"}],"reason":"r"}`, "that ask is not sampled"},
		{"a trial after the summary", valid + "\n" + trials[0], "a trial after the summary record"},
		{"no summary", trials[0] + "\n" + trials[1], "no summary record"},
		{"a trial listed twice", trials[0] + "\n" + valid, "a second trial of that ask"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := readTrialFile(strings.NewReader(c.text)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("read: %v, want an error naming %q", err, c.want)
			}
		})
	}
}

func TestReadTrialFileKeepsHeadinglessDecisionOccurrences(t *testing.T) {
	file := newVerdictFile(1, 0, 1)
	first := ItemName{Kind: ItemDecision, Ref: "dispatch://ACME-1/artifact/decisions-md@v2"}
	second := first
	second.Occurrence = 1
	file.refuse(0, map[ItemName]bool{second: true}, Match{ItemName: first, Score: 1}, Match{ItemName: second, Score: 1})
	out := table(t, file)
	requireLines(t, out, "bar 0.95: refused 1; with a settling pair 1, with none 0; share 0.00%")
}
