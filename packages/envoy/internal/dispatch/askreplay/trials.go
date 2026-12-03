package askreplay

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// The record kinds of the trial file.
const (
	RecordTrial         = "trial"
	RecordSummary       = "summary"
	RecordSampleVerdict = "sample_verdict"
	RecordPairVerdict   = "pair_verdict"
)

// The kinds of item, as the gate names them.
const (
	ItemAsk      = "ask"
	ItemDecision = "decision"
)

// The verdicts a judge gives.
const (
	VerdictSettled       = "settled"
	VerdictUnsettled     = "unsettled"
	VerdictSettles       = "settles"
	VerdictDoesNotSettle = "does_not_settle"
)

// bars is the grid of bars the replay measures, written as decimals so that each is the float64
// the gate compares a score with.
var bars = [...]float64{0.95, 0.90, 0.85, 0.80, 0.75, 0.70, 0.65, 0.60, 0.55, 0.50}

// Bars is the grid of bars the replay measures, 0.95 down to 0.50 in steps of 0.05.
func Bars() [len(bars)]float64 { return bars }

// ItemName names an item as the gate names it (model.AskRepeatCandidate): an ask by its
// reference; a decision by its version's reference, its heading and its occurrence.
type ItemName struct {
	Kind       string `json:"kind"`
	Ref        string `json:"ref"`
	Heading    string `json:"heading,omitempty"`
	Occurrence int    `json:"occurrence,omitempty"`
}

// Trial is a trial record.
type Trial struct {
	Record     string     `json:"record"`
	Ask        string     `json:"ask"`
	Unresolved bool       `json:"unresolved"`
	TopScore   *float64   `json:"top_score,omitempty"`
	Bars       []BarMatch `json:"bars,omitempty"`
}

// BarMatch is the matches the gate returns at one bar.
type BarMatch struct {
	Bar     float64 `json:"bar"`
	Matches []Match `json:"matches"`
}

// Match is one item the gate returns, with its score.
type Match struct {
	ItemName
	Score float64 `json:"score"`
}

// Summary is the summary record.
type Summary struct {
	Record              string   `json:"record"`
	Trials              int      `json:"trials"`
	ReplayedAsks        int      `json:"replayed_asks"`
	NoTrialAsks         int      `json:"no_trial_asks"`
	ReservedItems       int      `json:"reserved_items"`
	BlocksUnestablished int      `json:"blocks_unestablished"`
	BlocksUnverified    int      `json:"blocks_unverified"`
	VersionsRefused     int      `json:"versions_refused"`
	Seed                uint64   `json:"seed"`
	Sample              []string `json:"sample"`
}

// Search is one search a judge ran with ask-repeat-items: its words and whether any one of them
// sufficed.
type Search struct {
	Query string `json:"query"`
	Any   bool   `json:"any,omitempty"`
}

// SampleVerdict is a sample_verdict record.
type SampleVerdict struct {
	Record   string    `json:"record"`
	Ask      string    `json:"ask"`
	Judge    string    `json:"judge"`
	Verdict  string    `json:"verdict"`
	Item     *ItemName `json:"item,omitempty"`
	Searches []Search  `json:"searches"`
	Reason   string    `json:"reason,omitempty"`
}

// PairVerdict is a pair_verdict record.
type PairVerdict struct {
	Record  string   `json:"record"`
	Ask     string   `json:"ask"`
	Item    ItemName `json:"item"`
	Judge   string   `json:"judge"`
	Verdict string   `json:"verdict"`
	Reason  string   `json:"reason"`
}

// Pair is a refused pair: a trial's ask and one item its matches list.
type Pair struct {
	Ask  string
	Item ItemName
}

// TrialFile is the trial file of the ask repeat replay read whole; once the judges' verdicts are
// appended to it, it is the replay's verdict file (dispatch://INFRA-7188, plan Step 5: "It writes
// the trial file" and "The verdicts").
//
// The format: JSON Lines, one record per line, each an object whose member "record" names its
// kind, written with the types of this file. TestAskRepeatRefusalReplay (internal/dispatch/api)
// writes the trial records and then the summary record; the judges append their verdicts after
// them; and ask-repeat-table (cmd/ask-repeat-table, WriteTable) computes the table from that file
// alone. ReadTrialFile refuses a record kind or a member the format does not name, a record that
// lacks a member it requires, a record out of that order and a record that breaks a rule below,
// naming the line: a verdict a judge mistyped is refused, never read as missing or as another
// item's.
//
// Every record names an item as the gate names it (model.AskRepeatCandidate; ItemName): an ask by
// its reference, {"kind":"ask","ref":"dispatch://KEY/ask/<id>"} (or, for an ask on a project
// document, "dispatch://PROJECT/artifact/<slug>/ask/<id>"); a decision by the reference of the
// version it was read from, its heading and its occurrence among the sections of that heading in
// that version, 0 for the first and left out for 0, {"kind":"decision","ref":
// "dispatch://KEY/artifact/<slug>@v<n>","heading":"<heading>","occurrence":<k>}. A replayed ask is
// named by its reference too (Corpus.AskRef). A score is the gate's.
//
//	trial           one for each trial, a replayed ask counted in the numerator and the
//	                denominator: "ask"; and either "unresolved": true, with no "top_score" and no
//	                "bars" (a trial that a text no record holds reaches: the table counts it as
//	                refused with no settling pair at every bar, and no score or verdict is
//	                invented for it), or "unresolved": false with "top_score", the best score of
//	                any item, and "bars", one entry for each bar of the grid (Bars) in its order,
//	                each {"bar","matches"}: the matches the gate returns at that bar, after the drop
//	                of a decision that names a listed ask and the limit of five, best first, each
//	                an item with its "score", at or above the bar and at most top_score. The matches
//	                are empty exactly where top_score is below the bar; the ask is refused at each
//	                bar where they are not, and each of them is one refused pair, the trial's ask
//	                and that item. A list at the lowest bar filtered by score cannot stand for them:
//	                a decision that cites an ask can be listed at one bar and dropped at a lower one,
//	                where the ask it cites is listed.
//	summary         one, after the trials: "trials", the count of trial records; "replayed_asks";
//	                "no_trial_asks", the replayed asks counted in neither the numerator nor the
//	                denominator (trials = replayed_asks - no_trial_asks); "reserved_items", the
//	                items reserved to their author that the export detected (its hidden records);
//	                "blocks_unestablished" and "blocks_unverified", the blocks it withheld for want
//	                of an established id and for an unverified id; "versions_refused", the versions
//	                it withheld whole for a refused block read; "seed"; and "sample", the sampled
//	                trials' asks, each a trial, each once.
//	sample_verdict  one for each sampled ask from each judge, after the summary: "ask"; "judge"
//	                (judge-a, judge-b); "verdict", settled or unsettled; "item", the item that
//	                settles the ask, for settled alone; "searches", each search of the items as they
//	                stood before the ask that the judge ran with ask-repeat-items, {"query","any"}
//	                ("any" left out where the search required every word), at least one; and
//	                "reason", required for unsettled.
//	pair_verdict    one for each distinct refused pair from each judge, after the summary: "ask",
//	                the trial's; "item", an item its matches list at some bar; "judge"; "verdict",
//	                settles or does_not_settle; and "reason". It is keyed by the pair alone, so one
//	                verdict covers that pair at every bar where the gate lists it.
//
// A judge gives one verdict on each sampled ask and on each pair; how the table reads them is
// WriteTable's.
type TrialFile struct {
	Trials         []Trial
	Summary        Summary
	SampleVerdicts []SampleVerdict
	PairVerdicts   []PairVerdict
}

// trialRequired are the members each record kind must hold with a value other than null.
var trialRequired = map[string][]string{
	RecordTrial:         {"ask", "unresolved"},
	RecordSummary:       {"trials", "replayed_asks", "no_trial_asks", "reserved_items", "blocks_unestablished", "blocks_unverified", "versions_refused", "seed", "sample"},
	RecordSampleVerdict: {"ask", "judge", "verdict", "searches"},
	RecordPairVerdict:   {"ask", "item", "judge", "verdict", "reason"},
}

// ReadTrialFile reads the trial file at path, refusing what the format does not name or breaks.
func ReadTrialFile(path string) (*TrialFile, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readTrialFile(file)
}

// trialReader holds what the records read so far establish, which a later record must agree with.
type trialReader struct {
	file       TrialFile
	summarized bool
	trials     map[string]bool
	listed     map[Pair]bool
	sampled    map[string]bool
	// sampleBy and pairBy are the verdicts given, by what they judge and the judge.
	sampleBy map[[2]string]bool
	pairBy   map[judgedPair]bool
}

// judgedPair is a pair and the judge of one verdict on it.
type judgedPair struct {
	Pair
	judge string
}

func readTrialFile(input io.Reader) (*TrialFile, error) {
	reader := &trialReader{trials: map[string]bool{}, listed: map[Pair]bool{}, sampled: map[string]bool{},
		sampleBy: map[[2]string]bool{}, pairBy: map[judgedPair]bool{}}
	lines := bufio.NewReader(input)
	line := 0
	for {
		text, err := lines.ReadBytes('\n')
		if len(text) > 0 {
			line++
		}
		if len(bytes.TrimSpace(text)) > 0 {
			if err := reader.add(text); err != nil {
				return nil, fmt.Errorf("line %d: %w", line, err)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if !reader.summarized {
		return nil, errors.New("the file holds no summary record: the replay that wrote it did not finish")
	}
	return &reader.file, nil
}

// add reads one record.
func (r *trialReader) add(text []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(text, &members); err != nil {
		return fmt.Errorf("not a JSON object: %w", err)
	}
	var kind string
	if err := json.Unmarshal(members["record"], &kind); err != nil || kind == "" {
		return errors.New("field record: no record kind")
	}
	needs, known := trialRequired[kind]
	if !known {
		return fmt.Errorf("field record: no record kind %q in the format", kind)
	}
	for _, member := range needs {
		if value, held := members[member]; !held || string(bytes.TrimSpace(value)) == "null" {
			return fmt.Errorf("%s record: field %s is missing", kind, member)
		}
	}
	decode := func(into any) error {
		decoder := json.NewDecoder(bytes.NewReader(text))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(into); err != nil {
			return fmt.Errorf("%s record: %w", kind, err)
		}
		return nil
	}
	switch kind {
	case RecordTrial:
		var trial Trial
		if err := decode(&trial); err != nil {
			return err
		}
		return r.addTrial(trial)
	case RecordSummary:
		var summary Summary
		if err := decode(&summary); err != nil {
			return err
		}
		return r.addSummary(summary)
	case RecordSampleVerdict:
		var verdict SampleVerdict
		if err := decode(&verdict); err != nil {
			return err
		}
		return r.addSampleVerdict(verdict)
	default:
		var verdict PairVerdict
		if err := decode(&verdict); err != nil {
			return err
		}
		return r.addPairVerdict(verdict)
	}
}

func (r *trialReader) addTrial(trial Trial) error {
	if r.summarized {
		return fmt.Errorf("trial %s: a trial after the summary record", trial.Ask)
	}
	if err := checkAskRef(trial.Ask); err != nil {
		return fmt.Errorf("trial: field ask: %w", err)
	}
	if r.trials[trial.Ask] {
		return fmt.Errorf("trial %s: a second trial of that ask", trial.Ask)
	}
	if trial.Unresolved {
		if trial.TopScore != nil || trial.Bars != nil {
			return fmt.Errorf("trial %s: an unresolved trial holds a score or matches", trial.Ask)
		}
	} else if err := r.checkMatches(trial); err != nil {
		return fmt.Errorf("trial %s: %w", trial.Ask, err)
	}
	r.trials[trial.Ask] = true
	r.file.Trials = append(r.file.Trials, trial)
	return nil
}

// checkMatches holds a resolved trial's matches to the format: each bar of the grid once, in
// order, at most five matches each, best first, each at or above its bar and at most the top
// score, and none exactly where the top score is below the bar.
func (r *trialReader) checkMatches(trial Trial) error {
	if trial.TopScore == nil {
		return errors.New("field top_score is missing")
	}
	top := *trial.TopScore
	if len(trial.Bars) != len(bars) {
		return fmt.Errorf("field bars holds %d bars, want the %d of the grid", len(trial.Bars), len(bars))
	}
	for index, at := range trial.Bars {
		if at.Bar != bars[index] {
			return fmt.Errorf("field bars: entry %d is bar %v, want %v", index, at.Bar, bars[index])
		}
		if (len(at.Matches) > 0) != (top >= at.Bar) {
			return fmt.Errorf("bar %.2f: %d matches beside the top score %v", at.Bar, len(at.Matches), top)
		}
		if len(at.Matches) > 5 {
			return fmt.Errorf("bar %.2f: %d matches, more than the limit of five", at.Bar, len(at.Matches))
		}
		for place, match := range at.Matches {
			if err := match.ItemName.check(); err != nil {
				return fmt.Errorf("bar %.2f: match %d: %w", at.Bar, place, err)
			}
			if match.Score < at.Bar || match.Score > top {
				return fmt.Errorf("bar %.2f: match %s scores %v, outside the bar and the top score %v", at.Bar, match.Ref, match.Score, top)
			}
			if place > 0 && match.Score > at.Matches[place-1].Score {
				return fmt.Errorf("bar %.2f: match %s scores above the one before it: the matches are best first", at.Bar, match.Ref)
			}
			if slices.ContainsFunc(at.Matches[:place], func(other Match) bool { return other.ItemName == match.ItemName }) {
				return fmt.Errorf("bar %.2f: match %s is listed twice", at.Bar, match.Ref)
			}
			r.listed[Pair{Ask: trial.Ask, Item: match.ItemName}] = true
		}
	}
	return nil
}

func (r *trialReader) addSummary(summary Summary) error {
	if r.summarized {
		return errors.New("a second summary record")
	}
	for name, count := range map[string]int{"trials": summary.Trials, "replayed_asks": summary.ReplayedAsks,
		"no_trial_asks": summary.NoTrialAsks, "reserved_items": summary.ReservedItems,
		"blocks_unestablished": summary.BlocksUnestablished, "blocks_unverified": summary.BlocksUnverified,
		"versions_refused": summary.VersionsRefused} {
		if count < 0 {
			return fmt.Errorf("summary record: field %s is %d, below zero", name, count)
		}
	}
	if summary.Trials != len(r.file.Trials) {
		return fmt.Errorf("summary record: field trials is %d, and the file holds %d trial records", summary.Trials, len(r.file.Trials))
	}
	if summary.Trials != summary.ReplayedAsks-summary.NoTrialAsks {
		return fmt.Errorf("summary record: %d trials are not the %d replayed asks less the %d no-trial asks", summary.Trials, summary.ReplayedAsks, summary.NoTrialAsks)
	}
	for _, ask := range summary.Sample {
		if !r.trials[ask] {
			return fmt.Errorf("summary record: the sampled ask %s is no trial", ask)
		}
		if r.sampled[ask] {
			return fmt.Errorf("summary record: the ask %s is sampled twice", ask)
		}
		r.sampled[ask] = true
	}
	r.summarized = true
	r.file.Summary = summary
	return nil
}

func (r *trialReader) addSampleVerdict(verdict SampleVerdict) error {
	if !r.summarized {
		return fmt.Errorf("sample verdict on %s: a verdict before the summary record", verdict.Ask)
	}
	if !r.sampled[verdict.Ask] {
		return fmt.Errorf("sample verdict on %s: that ask is not sampled", verdict.Ask)
	}
	if strings.TrimSpace(verdict.Judge) == "" {
		return fmt.Errorf("sample verdict on %s: field judge is empty", verdict.Ask)
	}
	if len(verdict.Searches) == 0 {
		return fmt.Errorf("sample verdict on %s by %s: field searches is empty", verdict.Ask, verdict.Judge)
	}
	for _, search := range verdict.Searches {
		if strings.TrimSpace(search.Query) == "" {
			return fmt.Errorf("sample verdict on %s by %s: a search with no query", verdict.Ask, verdict.Judge)
		}
	}
	switch verdict.Verdict {
	case VerdictSettled:
		if verdict.Item == nil {
			return fmt.Errorf("sample verdict on %s by %s: settled names no item", verdict.Ask, verdict.Judge)
		}
		if err := verdict.Item.check(); err != nil {
			return fmt.Errorf("sample verdict on %s by %s: field item: %w", verdict.Ask, verdict.Judge, err)
		}
	case VerdictUnsettled:
		if verdict.Item != nil {
			return fmt.Errorf("sample verdict on %s by %s: unsettled names an item", verdict.Ask, verdict.Judge)
		}
		if strings.TrimSpace(verdict.Reason) == "" {
			return fmt.Errorf("sample verdict on %s by %s: unsettled gives no reason", verdict.Ask, verdict.Judge)
		}
	default:
		return fmt.Errorf("sample verdict on %s by %s: field verdict %q is neither %s nor %s", verdict.Ask, verdict.Judge, verdict.Verdict, VerdictSettled, VerdictUnsettled)
	}
	key := [2]string{verdict.Ask, verdict.Judge}
	if r.sampleBy[key] {
		return fmt.Errorf("sample verdict on %s: a second verdict of %s", verdict.Ask, verdict.Judge)
	}
	r.sampleBy[key] = true
	r.file.SampleVerdicts = append(r.file.SampleVerdicts, verdict)
	return nil
}

func (r *trialReader) addPairVerdict(verdict PairVerdict) error {
	if !r.summarized {
		return fmt.Errorf("pair verdict on %s: a verdict before the summary record", verdict.Ask)
	}
	if err := verdict.Item.check(); err != nil {
		return fmt.Errorf("pair verdict on %s: field item: %w", verdict.Ask, err)
	}
	pair := Pair{Ask: verdict.Ask, Item: verdict.Item}
	if !r.listed[pair] {
		return fmt.Errorf("pair verdict on %s and %s: no bar of that trial lists that item", verdict.Ask, verdict.Item.describe())
	}
	if strings.TrimSpace(verdict.Judge) == "" {
		return fmt.Errorf("pair verdict on %s and %s: field judge is empty", verdict.Ask, verdict.Item.describe())
	}
	if verdict.Verdict != VerdictSettles && verdict.Verdict != VerdictDoesNotSettle {
		return fmt.Errorf("pair verdict on %s and %s by %s: field verdict %q is neither %s nor %s", verdict.Ask, verdict.Item.describe(), verdict.Judge, verdict.Verdict, VerdictSettles, VerdictDoesNotSettle)
	}
	if strings.TrimSpace(verdict.Reason) == "" {
		return fmt.Errorf("pair verdict on %s and %s by %s: field reason is empty", verdict.Ask, verdict.Item.describe(), verdict.Judge)
	}
	key := judgedPair{Pair: pair, judge: verdict.Judge}
	if r.pairBy[key] {
		return fmt.Errorf("pair verdict on %s and %s: a second verdict of %s", verdict.Ask, verdict.Item.describe(), verdict.Judge)
	}
	r.pairBy[key] = true
	r.file.PairVerdicts = append(r.file.PairVerdicts, verdict)
	return nil
}

// check holds an item's name to its kind: an ask's reference and nothing else, or a decision's
// version reference with its heading.
func (n ItemName) check() error {
	switch n.Kind {
	case ItemAsk:
		if n.Heading != "" || n.Occurrence != 0 {
			return fmt.Errorf("the ask %s holds a heading or an occurrence", n.Ref)
		}
		return checkAskRef(n.Ref)
	case ItemDecision:
		if !strings.HasPrefix(n.Ref, "dispatch://") || !strings.Contains(n.Ref, "/artifact/") || !strings.Contains(n.Ref, "@v") {
			return fmt.Errorf("%q is no reference of a document version, dispatch://KEY/artifact/<slug>@v<n>", n.Ref)
		}
		if n.Heading == "" {
			return fmt.Errorf("the decision %s names no heading", n.Ref)
		}
		if n.Occurrence < 0 {
			return fmt.Errorf("the decision %s has occurrence %d, below zero", n.Ref, n.Occurrence)
		}
		return nil
	default:
		return fmt.Errorf("field kind %q is neither %s nor %s", n.Kind, ItemAsk, ItemDecision)
	}
}

// describe is how a message names the item.
func (n ItemName) describe() string {
	if n.Kind == ItemDecision {
		return fmt.Sprintf("decision %s heading %q occurrence %d", n.Ref, n.Heading, n.Occurrence)
	}
	return n.Kind + " " + n.Ref
}

// checkAskRef holds a reference to an ask's form.
func checkAskRef(ref string) error {
	if !strings.HasPrefix(ref, "dispatch://") || !strings.Contains(ref, "/ask/") {
		return fmt.Errorf("%q is no reference of an ask, dispatch://KEY/ask/<id>", ref)
	}
	return nil
}
