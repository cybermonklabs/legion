package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// c-shaped's live sets compare paired instances of the head and the base: loadgen cshaped-plan
// draws the Job's schedule from a seed, loadgen cshaped-start turns one server start's client
// reads and log into read records, and loadgen cshaped-judge assembles the pairs and judges each
// set. The Job's script runs the schedule; none of these reads a server.

const (
	cshapedFirst   = "first"
	cshapedUntil   = "until"
	cshapedComment = "comment"
	cshapedWarm    = "warm"
	cshapedMinute  = "minute"
)

// Read kinds that hold no instance of their own: a start's reads after its first reads, of which
// the reads until the count are the ones before the cut, and the warm-ups.
const (
	cshapedLoop      = "loop"
	cshapedWarmUp    = "warmup"
	cshapedWarmStart = "warmstart"
)

// A comment start's comment cites each of the three issues in turn and the start reads each one's
// instance after its comment ("all"), or it cites one issue and the start reads that one instance
// ("one"), so that no issue's reads run beside the mark loop's count of the issue cited before it.
const (
	cshapedCommentAll = "all"
	cshapedCommentOne = "one"
)

var (
	cshapedSetKinds = []string{cshapedFirst, cshapedUntil, cshapedComment, cshapedWarm, cshapedMinute}
	// One start of the first reads also gives the reads until the count, so a Job runs four kinds.
	cshapedRunKinds = []string{cshapedFirst, cshapedComment, cshapedWarm, cshapedMinute}
	cshapedForms    = []string{"stored_or_live", "noform", "landing"}
	cshapedRoles    = []string{"record", "rerun", "control", "calibration", "diagnostic"}
)

// cshapedSizes is how many pairs and reads each kind holds and how long the base reads when its
// start goes first.
type cshapedSizes struct {
	FirstPairsPerForm   int `json:"first_pairs_per_form"`
	CommentPairsPerForm int `json:"comment_pairs_per_form"`
	WarmPairs           int `json:"warm_pairs"`
	WarmUps             int `json:"warm_ups"`
	WarmReads           int `json:"warm_reads"`
	MinutePairs         int `json:"minute_pairs"`
	MinuteReads         int `json:"minute_reads"`
	MinuteSeconds       int `json:"minute_seconds"`
	CommentReads        int `json:"comment_reads"`
	BaseFirstSeconds    int `json:"base_first_seconds"`
	WarmUpStartReads    int `json:"warm_up_start_reads"`
}

var cshapedRecordSizes = cshapedSizes{
	FirstPairsPerForm: 32, CommentPairsPerForm: 16, WarmPairs: 16, WarmUps: 5, WarmReads: 30,
	MinutePairs: 12, MinuteReads: 10, MinuteSeconds: 60, CommentReads: 5, BaseFirstSeconds: 180, WarmUpStartReads: 5,
}

// A dry run walks every step of the schedule on a small database in minutes; its verdicts mean
// nothing, since no set reaches cshapedMinPairs.
var cshapedDrySizes = cshapedSizes{
	FirstPairsPerForm: 2, CommentPairsPerForm: 1, WarmPairs: 2, WarmUps: 1, WarmReads: 3,
	MinutePairs: 1, MinuteReads: 2, MinuteSeconds: 5, CommentReads: 5, BaseFirstSeconds: 10, WarmUpStartReads: 1,
}

const (
	cshapedMinPairs    = 10
	cshapedFamilyAlpha = 0.05
	// Both halves at or below this many reads take the exact rank-sum distribution.
	cshapedRankSumExactMax = 25
	cshapedReadBound       = 200
)

// cshapedCutRun is one recorded run's cuts of the three issues, in ms after /healthz, in the
// issues' order: the base in the head's place reads until them.
type cshapedCutRun struct {
	Run  string
	Cuts []int64
}

var cshapedRecordedCuts = []cshapedCutRun{
	{Run: "H6", Cuts: []int64{1386, 1617, 1834}},
	{Run: "b00709fd", Cuts: []int64{1848, 2263, 2612}},
}

type cshapedStartPair struct {
	Pair      int    `json:"pair"`
	Form      string `json:"form"`
	HeadFirst bool   `json:"head_first"`
	// HeadSlot is the instance that hosts the head in the pair where the plan alternates slots
	// (cshapedSlotA or cshapedSlotB), and "" where it does not.
	HeadSlot string `json:"head_slot,omitempty"`
	// Issue is the one issue a comment start cites where the plan has one a start.
	Issue  string  `json:"issue,omitempty"`
	CutRun string  `json:"cut_run,omitempty"`
	Cuts   []int64 `json:"cuts,omitempty"`
}

// issues is the issues the start reads: its one issue where it has one, else all.
func (p cshapedStartPair) issues(all []string) []string {
	if p.Issue != "" {
		return []string{p.Issue}
	}
	return all
}

type cshapedHeldPair struct {
	Pair      int    `json:"pair"`
	Issue     string `json:"issue"`
	Form      string `json:"form"`
	HeadFirst bool   `json:"head_first"`
	HeadSlot  string `json:"head_slot,omitempty"`
}

// cshapedMinuteRound is one minute of one pair: every judged set's head read and base read.
type cshapedMinuteRound struct {
	Pair     int    `json:"pair"`
	Minute   int    `json:"minute"`
	HeadSlot string `json:"head_slot,omitempty"`
	// Assignment is the attribution Job's assignment of the pair (cshapedAssignBB, H1 or H2).
	Assignment string            `json:"assignment,omitempty"`
	Reads      []cshapedHeldPair `json:"reads"`
}

type cshapedPlan struct {
	Seed            uint64                    `json:"seed"`
	Role            string                    `json:"role"`
	Issues          []string                  `json:"issues"`
	Forms           []string                  `json:"forms"`
	Kinds           []string                  `json:"kinds"`
	CommentPerStart string                    `json:"comment_per_start"`
	M               int                       `json:"m"`
	Alpha           float64                   `json:"alpha"`
	DryRun          bool                      `json:"dry_run"`
	Sizes           cshapedSizes              `json:"sizes"`
	First           []cshapedStartPair        `json:"first,omitempty"`
	Comment         []cshapedStartPair        `json:"comment,omitempty"`
	Warm            []cshapedHeldPair         `json:"warm,omitempty"`
	Minute          []cshapedMinuteRound      `json:"minute,omitempty"`
	Delays          map[string]map[string]int `json:"delays,omitempty"`
	MaxPassing      int                       `json:"max_passing,omitempty"`
	DelaysSource    string                    `json:"delays_source,omitempty"`
	// AlternateSlots is whether the head's instance changes from pair to pair (alternateSlots).
	AlternateSlots bool `json:"alternate_slots,omitempty"`
	// AttributionBlocks is the attribution Job's blocks of three minute pairs (attribute), 0 in
	// every other plan.
	AttributionBlocks int `json:"attribution_blocks,omitempty"`
	// Split and Part are the check's split and the part this Job runs (cshapedSplitPlan); nil and ""
	// where one Job runs the whole check.
	Split *cshapedSplit `json:"split,omitempty"`
	Part  string        `json:"part,omitempty"`
}

// The two instances a pair's sides run on: slot a is the head on the first Postgres (/work/pg) and
// the base on the second (/work/pg-b), as every Job before the alternation ran; slot b is the head
// on the second and the base on the first.
const (
	cshapedSlotA = "a"
	cshapedSlotB = "b"
)

// cshapedSlots is n pairs' head slots: half a and half b (the odd one by a coin), in an order drawn
// from r, so each instance hosts the head in as many pairs as the other.
func cshapedSlots(r *rand.Rand, n int) []string {
	slots := make([]string, n)
	for i := range slots {
		slots[i] = cshapedSlotA
		if i >= n/2 {
			slots[i] = cshapedSlotB
		}
	}
	if n%2 == 1 && cshapedCoin(r) {
		slots[n-1] = cshapedSlotA
	}
	r.Shuffle(n, func(i, j int) { slots[i], slots[j] = slots[j], slots[i] })
	return slots
}

// alternateSlots gives each pair of each kind its head slot, from a stream of its own a kind, so the
// pairs' order and their within-pair order stay what the seed gave them without the alternation:
// a start pair's two starts, a warm pair's instances and a minute pair's ten rounds share the slot.
func (p *cshapedPlan) alternateSlots() {
	p.AlternateSlots = true
	slots := cshapedSlots(cshapedStream(p.Seed, 7), len(p.First))
	for i := range p.First {
		p.First[i].HeadSlot = slots[i]
	}
	slots = cshapedSlots(cshapedStream(p.Seed, 8), len(p.Comment))
	for i := range p.Comment {
		p.Comment[i].HeadSlot = slots[i]
	}
	slots = cshapedSlots(cshapedStream(p.Seed, 9), p.Sizes.WarmPairs)
	for i := range p.Warm {
		p.Warm[i].HeadSlot = slots[p.Warm[i].Pair]
	}
	slots = cshapedSlots(cshapedStream(p.Seed, 10), p.Sizes.MinutePairs)
	for i := range p.Minute {
		p.Minute[i].HeadSlot = slots[p.Minute[i].Pair]
		for j := range p.Minute[i].Reads {
			p.Minute[i].Reads[j].HeadSlot = p.Minute[i].HeadSlot
		}
	}
}

// cshapedDelayFile is the second control's table: for each m, each kind's delay of each issue in
// the issues' order at each of the two recorded runs, and the most judged sets that may pass.
type cshapedDelayFile struct {
	Source string `json:"source"`
	M      map[string]struct {
		MaxPassing int                 `json:"max_passing"`
		Delays     map[string][][2]int `json:"delays"`
	} `json:"m"`
}

// cshapedStream gives each kind its own draw, so one kind's schedule is the same whatever other
// kinds a Job runs.
func cshapedStream(seed, stream uint64) *rand.Rand {
	return rand.New(rand.NewPCG(seed, stream))
}

func cshapedCoin(r *rand.Rand) bool { return r.IntN(2) == 0 }

func cshapedDistinctIn(name string, values, allowed []string) error {
	if len(values) == 0 {
		return fmt.Errorf("no %s given", name)
	}
	for i, v := range values {
		if allowed != nil && !slices.Contains(allowed, v) {
			return fmt.Errorf("%s %q is none of %v", name, v, allowed)
		}
		if slices.Contains(values[:i], v) {
			return fmt.Errorf("%s %q is given twice", name, v)
		}
	}
	return nil
}

func cshapedMakePlan(seed uint64, role string, issues, forms, kinds []string, dry bool, delays *cshapedDelayFile, commentPerStart string) (cshapedPlan, error) {
	if !slices.Contains(cshapedRoles, role) {
		return cshapedPlan{}, fmt.Errorf("role %q is none of %v", role, cshapedRoles)
	}
	for _, check := range []error{
		cshapedDistinctIn("issue", issues, nil),
		cshapedDistinctIn("form", forms, cshapedForms),
		cshapedDistinctIn("kind", kinds, cshapedRunKinds),
		cshapedDistinctIn("comment per start", []string{commentPerStart}, []string{cshapedCommentAll, cshapedCommentOne}),
	} {
		if check != nil {
			return cshapedPlan{}, check
		}
	}
	if role == "calibration" {
		for _, run := range cshapedRecordedCuts {
			if len(run.Cuts) != len(issues) {
				return cshapedPlan{}, fmt.Errorf("the recorded cuts of %s name %d issues, and the plan %d", run.Run, len(run.Cuts), len(issues))
			}
		}
	}
	sizes := cshapedRecordSizes
	if dry {
		sizes = cshapedDrySizes
	}
	plan := cshapedPlan{Seed: seed, Role: role, Issues: issues, Forms: forms, Kinds: kinds, CommentPerStart: commentPerStart, DryRun: dry, Sizes: sizes}
	plan.M = len(cshapedSetKinds) * len(issues) * len(forms)
	plan.Alpha = cshapedFamilyAlpha / float64(plan.M)
	if role == "control" {
		if delays == nil {
			return cshapedPlan{}, errors.New("the control role needs the second control's delays (-delays)")
		}
		if err := plan.takeDelays(*delays); err != nil {
			return cshapedPlan{}, err
		}
	}
	if slices.Contains(kinds, cshapedFirst) {
		order, cuts := cshapedStream(seed, 1), cshapedStream(seed, 5)
		for i := range sizes.FirstPairsPerForm * len(forms) {
			pair := cshapedStartPair{Pair: i, Form: forms[i%len(forms)], HeadFirst: cshapedCoin(order)}
			if role == "calibration" {
				run := cshapedRecordedCuts[cuts.IntN(len(cshapedRecordedCuts))]
				pair.CutRun, pair.Cuts = run.Run, slices.Clone(run.Cuts)
			}
			plan.First = append(plan.First, pair)
		}
	}
	if slices.Contains(kinds, cshapedComment) {
		order := cshapedStream(seed, 2)
		if commentPerStart == cshapedCommentOne {
			// Each issue's starts in each form, drawn into one order that both sides follow.
			var draws []cshapedStartPair
			for _, issue := range issues {
				for _, form := range forms {
					for range sizes.CommentPairsPerForm {
						draws = append(draws, cshapedStartPair{Issue: issue, Form: form})
					}
				}
			}
			draw := cshapedStream(seed, 6)
			draw.Shuffle(len(draws), func(i, j int) { draws[i], draws[j] = draws[j], draws[i] })
			for i, pair := range draws {
				pair.Pair, pair.HeadFirst = i, cshapedCoin(order)
				plan.Comment = append(plan.Comment, pair)
			}
		} else {
			for i := range sizes.CommentPairsPerForm * len(forms) {
				plan.Comment = append(plan.Comment, cshapedStartPair{Pair: i, Form: forms[i%len(forms)], HeadFirst: cshapedCoin(order)})
			}
		}
	}
	if slices.Contains(kinds, cshapedWarm) {
		order := cshapedStream(seed, 3)
		for p := range sizes.WarmPairs {
			for _, issue := range issues {
				for _, form := range forms {
					plan.Warm = append(plan.Warm, cshapedHeldPair{Pair: p, Issue: issue, Form: form, HeadFirst: cshapedCoin(order)})
				}
			}
		}
	}
	if slices.Contains(kinds, cshapedMinute) {
		plan.Minute = cshapedMinuteRounds(seed, sizes, issues, forms)
	}
	return plan, nil
}

// cshapedMinuteRounds is the minute kind's rounds: each pair's minutes, each minute every judged
// set's head read and base read, in an order drawn from stream 4.
func cshapedMinuteRounds(seed uint64, sizes cshapedSizes, issues, forms []string) []cshapedMinuteRound {
	var rounds []cshapedMinuteRound
	order := cshapedStream(seed, 4)
	for p := range sizes.MinutePairs {
		for minute := range sizes.MinuteReads {
			round := cshapedMinuteRound{Pair: p, Minute: minute}
			for _, issue := range issues {
				for _, form := range forms {
					round.Reads = append(round.Reads, cshapedHeldPair{Pair: p, Issue: issue, Form: form, HeadFirst: cshapedCoin(order)})
				}
			}
			rounds = append(rounds, round)
		}
	}
	return rounds
}

// The attribution Job's three assignments of a pair: BB, the base over P1's base database (base_a)
// against the base over P2's (live_b); H1, the head over P1's head database (live) against the base
// over P2's; H2, the head over P2's head database (head_b) against the base over P1's. A pair's
// first side is the plan's head side whatever runs it, so its difference, the first side's p90 less
// the second's, is P1 less P2 in BB and the head less the base in H1 and H2. Each maps to the
// script's slot: bb, a and b.
const (
	cshapedAssignBB = "bb"
	cshapedAssignH1 = "h1"
	cshapedAssignH2 = "h2"
	cshapedSlotBB   = "bb"
)

var (
	cshapedAssignments = []string{cshapedAssignBB, cshapedAssignH1, cshapedAssignH2}
	cshapedAssignSlot  = map[string]string{cshapedAssignBB: cshapedSlotBB, cshapedAssignH1: cshapedSlotA, cshapedAssignH2: cshapedSlotB}
)

// attribute makes a minute-kind plan the attribution Job's: blocks of three pairs, each block one
// pair of each assignment in an order drawn from stream 11, the reads' order within each minute
// drawn as the minute kind's (stream 4), so the plan is fixed by the seed and the block count.
func (p *cshapedPlan) attribute(blocks int) error {
	if !slices.Equal(p.Kinds, []string{cshapedMinute}) {
		return fmt.Errorf("the attribution plan is the minute kind alone, not %v", p.Kinds)
	}
	if blocks < 1 {
		return fmt.Errorf("the attribution plan needs at least one block of three pairs, not %d", blocks)
	}
	p.Sizes.MinutePairs = 3 * blocks
	p.Minute = cshapedMinuteRounds(p.Seed, p.Sizes, p.Issues, p.Forms)
	p.AttributionBlocks, p.AlternateSlots = blocks, true
	order := cshapedStream(p.Seed, 11)
	assign := make([]string, 0, p.Sizes.MinutePairs)
	for range blocks {
		for _, k := range order.Perm(len(cshapedAssignments)) {
			assign = append(assign, cshapedAssignments[k])
		}
	}
	for i := range p.Minute {
		round := &p.Minute[i]
		round.Assignment = assign[round.Pair]
		round.HeadSlot = cshapedAssignSlot[round.Assignment]
		for j := range round.Reads {
			round.Reads[j].HeadSlot = round.HeadSlot
		}
	}
	return nil
}

// takeDelays sets each kind's delay of each issue to the larger of its two runs' at the plan's m.
func (p *cshapedPlan) takeDelays(file cshapedDelayFile) error {
	table, ok := file.M[strconv.Itoa(p.M)]
	if !ok {
		return fmt.Errorf("the delays (%s) hold no table for m = %d", file.Source, p.M)
	}
	p.Delays = map[string]map[string]int{}
	for _, kind := range cshapedSetKinds {
		rows := table.Delays[kind]
		if len(rows) != len(p.Issues) {
			return fmt.Errorf("the delays (%s) at m = %d give %d issues of %s, and the plan %d", file.Source, p.M, len(rows), kind, len(p.Issues))
		}
		p.Delays[kind] = map[string]int{}
		for i, issue := range p.Issues {
			p.Delays[kind][issue] = max(rows[i][0], rows[i][1])
		}
	}
	p.MaxPassing, p.DelaysSource = table.MaxPassing, file.Source
	return nil
}

func cshapedFields(s string) []string { return strings.Fields(s) }

func runCshapedPlan(args []string) error {
	fs := flag.NewFlagSet("cshaped-plan", flag.ExitOnError)
	seed := fs.Uint64("seed", 0, "the seed fixed before the run (required, not 0)")
	role := fs.String("role", "", "record, rerun, control or calibration")
	issues := fs.String("issues", "", "the three issues' keys, space-separated, most links first")
	forms := fs.String("forms", "stored_or_live noform", "the run's forms")
	kinds := fs.String("kinds", strings.Join(cshapedRunKinds, " "), "the kinds the Job runs")
	dry := fs.Bool("dry-run", false, "the dry run's sizes")
	delaysPath := fs.String("delays", "", "the second control's delays (the control role)")
	commentPerStart := fs.String("comment-per-start", cshapedCommentAll, "the issues a comment start comments on: all three in turn, or one")
	alternate := fs.Bool("alternate-slots", false, "give the head the other instance in about half the pairs, the order drawn from the seed")
	attribution := fs.Int("attribution-blocks", 0, "the attribution Job's blocks of three minute pairs (BB, H1, H2 in an order drawn from the seed); 0 for any other Job")
	splitPath := fs.String("split", "", "the check's split of its kinds into Jobs (cshaped/split.json's form); with -part, the Job runs that part's kinds")
	part := fs.String("part", "", "the split's part this Job runs")
	out := fs.String("out", "", "where the plan is written (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *seed == 0 || *out == "" {
		return errors.New("-seed and -out are required")
	}
	var delays *cshapedDelayFile
	if *delaysPath != "" {
		var file cshapedDelayFile
		if err := cshapedReadJSON(*delaysPath, &file); err != nil {
			return err
		}
		delays = &file
	}
	var plan cshapedPlan
	if *splitPath != "" || *part != "" {
		if *splitPath == "" || *part == "" {
			return errors.New("-split and -part go together")
		}
		kindsGiven := false
		fs.Visit(func(f *flag.Flag) { kindsGiven = kindsGiven || f.Name == "kinds" })
		if kindsGiven {
			return errors.New("a split's part names its kinds; give no -kinds")
		}
		if *attribution > 0 {
			return errors.New("the attribution Job is no part of a split")
		}
		split, err := cshapedReadSplit(*splitPath)
		if err != nil {
			return err
		}
		if plan, err = cshapedSplitPlan(*seed, *role, cshapedFields(*issues), cshapedFields(*forms), split, *part, *dry, delays, *commentPerStart); err != nil {
			return err
		}
	} else {
		var err error
		if plan, err = cshapedMakePlan(*seed, *role, cshapedFields(*issues), cshapedFields(*forms), cshapedFields(*kinds), *dry, delays, *commentPerStart); err != nil {
			return err
		}
	}
	if *alternate && *attribution > 0 {
		return errors.New("-alternate-slots and -attribution-blocks are two layouts; give one")
	}
	if *alternate {
		plan.alternateSlots()
	}
	if *attribution > 0 {
		if err := plan.attribute(*attribution); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(plan, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		return err
	}
	headFirst := func(pairs []cshapedStartPair) int {
		n := 0
		for _, p := range pairs {
			if p.HeadFirst {
				n++
			}
		}
		return n
	}
	fmt.Printf("PLAN seed=%d role=%s m=%d alpha=%.6g forms=%s kinds=%s dry_run=%t first_pairs=%d (head first %d) comment_per_start=%s comment_pairs=%d (head first %d) warm_pairs=%d minute_rounds=%d\n",
		plan.Seed, plan.Role, plan.M, plan.Alpha, strings.Join(plan.Forms, ","), strings.Join(plan.Kinds, ","), plan.DryRun,
		len(plan.First), headFirst(plan.First), plan.CommentPerStart, len(plan.Comment), headFirst(plan.Comment), len(plan.Warm), len(plan.Minute))
	if plan.Split != nil {
		parts := make([]string, 0, len(plan.Split.Parts))
		for _, p := range plan.Split.Parts {
			stored := ""
			if p.Stored {
				stored = "(stored)"
			}
			parts = append(parts, p.Name+":"+strings.Join(p.Kinds, ",")+stored)
		}
		fmt.Printf("PLAN split part=%s of %s: this Job runs kinds %s, each kind's order the whole plan's, judged at the check's m=%d\n",
			plan.Part, strings.Join(parts, " "), strings.Join(plan.Kinds, ","), plan.M)
	}
	if plan.AttributionBlocks > 0 {
		var blocks []string
		for b := range plan.AttributionBlocks {
			var parts []string
			for _, round := range plan.Minute {
				if round.Minute == 0 && round.Pair/3 == b {
					parts = append(parts, fmt.Sprintf("%d:%s/%s", round.Pair, round.Assignment, round.HeadSlot))
				}
			}
			blocks = append(blocks, fmt.Sprintf("[%s]", strings.Join(parts, " ")))
		}
		fmt.Printf("PLAN attribution blocks=%d minute_pairs=%d (pair:assignment/slot) %s\n", plan.AttributionBlocks, plan.Sizes.MinutePairs, strings.Join(blocks, " "))
		sets := make([]string, 0, len(plan.Minute[0].Reads))
		for _, r := range plan.Minute[0].Reads {
			sets = append(sets, r.Issue+"|"+r.Form)
		}
		fmt.Printf("PLAN attribution schedule: pair p's minute m at +(%d·p + m)·%d s after the first read, later by any pair boundary's overrun (the Job's SCHEDULE lines); each minute reads %s in that order, each set's two reads F (the first side first) or S (the second first)\n",
			plan.Sizes.MinuteReads, plan.Sizes.MinuteSeconds, strings.Join(sets, " "))
		sides := map[string]string{cshapedAssignBB: "first=base@P1 second=base@P2", cshapedAssignH1: "first=head@P1 second=base@P2", cshapedAssignH2: "first=head@P2 second=base@P1"}
		var minutes []string
		for _, round := range plan.Minute {
			order := make([]byte, len(round.Reads))
			for j, r := range round.Reads {
				order[j] = 'S'
				if r.HeadFirst {
					order[j] = 'F'
				}
			}
			minutes = append(minutes, string(order))
			if round.Minute == plan.Sizes.MinuteReads-1 {
				at := round.Pair * plan.Sizes.MinuteReads * plan.Sizes.MinuteSeconds
				fmt.Printf("PLAN attribution pair=%d block=%d assignment=%s %s slot=%s first_read=+%02d:%02d:%02d minutes=[%s]\n", round.Pair, round.Pair/3,
					round.Assignment, sides[round.Assignment], round.HeadSlot, at/3600, at/60%60, at%60, strings.Join(minutes, " "))
				minutes = nil
			}
		}
	} else if plan.AlternateSlots {
		var minute []string
		for _, round := range plan.Minute {
			if round.Minute == 0 {
				minute = append(minute, fmt.Sprintf("%d:%s", round.Pair, round.HeadSlot))
			}
		}
		slotB := func(pairs []cshapedStartPair) int {
			n := 0
			for _, p := range pairs {
				if p.HeadSlot == cshapedSlotB {
					n++
				}
			}
			return n
		}
		fmt.Printf("PLAN slots alternate: the head on the second instance in first %d of %d, comment %d of %d; minute pairs %s\n",
			slotB(plan.First), len(plan.First), slotB(plan.Comment), len(plan.Comment), strings.Join(minute, " "))
	}
	if plan.Delays != nil {
		for _, kind := range cshapedSetKinds {
			parts := make([]string, 0, len(plan.Issues))
			for _, issue := range plan.Issues {
				parts = append(parts, fmt.Sprintf("%s=%d", issue, plan.Delays[kind][issue]))
			}
			fmt.Printf("PLAN delay kind=%s %s source=%q max_passing=%d\n", kind, strings.Join(parts, " "), plan.DelaysSource, plan.MaxPassing)
		}
	}
	return nil
}

func cshapedReadJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// cshapedStartMeta is what the script knows of one server's start: its clocks are the epoch's ms
// of the client's host, the same clock the server's log lines carry.
type cshapedStartMeta struct {
	Kind          string           `json:"kind"`
	Pair          int              `json:"pair"`
	Side          string           `json:"side"`
	Form          string           `json:"form"`
	Name          string           `json:"name"`
	HealthzMs     int64            `json:"healthz_ms"`
	FirstEndMs    int64            `json:"first_end_ms"`
	CommentSentMs map[string]int64 `json:"comment_sent_ms"`
	Qnull         map[string]int64 `json:"qnull"`
	CutsFrom      string           `json:"cuts_from"`
	PlanCuts      []int64          `json:"plan_cuts"`
	DeadlineMs    int64            `json:"deadline_ms"`
	Ended         bool             `json:"ended"`
	// CommentWait names, for each issue a head comment start kept its process up for after its
	// reads, how the wait ended: "committed" (its count committed) or "none-in-2s".
	CommentWait map[string]string `json:"comment_wait"`
}

// cshapedStartRecord holds a start's times in ms after its /healthz answer.
type cshapedStartRecord struct {
	Kind                 string           `json:"kind"`
	Pair                 int              `json:"pair"`
	Side                 string           `json:"side"`
	Form                 string           `json:"form"`
	Name                 string           `json:"name"`
	HealthzMs            int64            `json:"healthz_ms"`
	FirstEndMs           int64            `json:"first_end_ms"`
	Cuts                 map[string]int64 `json:"cuts,omitempty"`
	CutSource            string           `json:"cut_source"`
	CommentSentMs        map[string]int64 `json:"comment_sent_ms,omitempty"`
	CountedBeforeComment map[string]bool  `json:"counted_before_comment,omitempty"`
	// CommentCount is each commented issue's first count committed after its comment, absent where
	// none committed before the process stopped.
	CommentCount map[string]cshapedCount `json:"comment_count,omitempty"`
	CommentWait  map[string]string       `json:"comment_wait,omitempty"`
	// Counts is every count a comment start's log names, for the counts of other issues that ran
	// beside an instance's reads.
	Counts     []cshapedCount   `json:"counts,omitempty"`
	Qnull      map[string]int64 `json:"qnull,omitempty"`
	DeadlineMs int64            `json:"deadline_ms,omitempty"`
	Reads      int              `json:"reads"`
	Unlogged   int              `json:"unlogged"`
	Ended      bool             `json:"ended"`
}

type cshapedRead struct {
	Side         string `json:"side"`
	Kind         string `json:"kind"`
	Pair         int    `json:"pair"`
	Issue        string `json:"issue"`
	Form         string `json:"form"`
	Seq          int    `json:"seq"`
	UA           string `json:"ua"`
	StartKind    string `json:"start_kind"`
	StartPair    int    `json:"start_pair"`
	StartMs      int64  `json:"start_ms"`
	EndMs        int64  `json:"end_ms"`
	Status       int    `json:"status"`
	Answer       string `json:"answer"`
	DelayMs      int    `json:"delay_ms"`
	Logged       bool   `json:"logged"`
	ElapsedMs    int    `json:"elapsed_ms"`
	CountSource  string `json:"count_source"`
	RosterWaitMs int    `json:"roster_wait_ms"`
	DbMs         int    `json:"db_ms"`
	DbCalls      int    `json:"db_calls"`
	DbWaitMs     int    `json:"db_wait_ms"`
	// RequestStartedAt is the access line's request_started_at (RFC 3339 with nanoseconds), the
	// start of the read's window over the statement log (cshapedAttribute).
	RequestStartedAt string `json:"request_started_at,omitempty"`
	// CurlUs is curl's time_total for the read in whole microseconds, a figure the attribution Job
	// records beside elapsed_ms; nothing is judged on it.
	CurlUs int64 `json:"curl_us,omitempty"`
}

// cshapedLogFields reads one slog text line's key=value pairs, a quoted value unquoted.
func cshapedLogFields(line string) map[string]string {
	fields := map[string]string{}
	i := 0
	for i < len(line) {
		for i < len(line) && line[i] == ' ' {
			i++
		}
		start := i
		for i < len(line) && line[i] != '=' && line[i] != ' ' {
			i++
		}
		if i >= len(line) || line[i] != '=' {
			continue
		}
		key := line[start:i]
		i++
		if i < len(line) && line[i] == '"' {
			quoted, err := strconv.QuotedPrefix(line[i:])
			if err != nil {
				fields[key] = line[i:]
				return fields
			}
			value, _ := strconv.Unquote(quoted)
			fields[key] = value
			i += len(quoted)
			continue
		}
		start = i
		for i < len(line) && line[i] != ' ' {
			i++
		}
		fields[key] = line[start:i]
	}
	return fields
}

type cshapedAccess struct {
	ElapsedMs, RosterWaitMs, DbMs, DbCalls, DbWaitMs int
	CountSource, RequestStartedAt                    string
}

func cshapedAtoi(fields map[string]string, key string) int {
	n, _ := strconv.Atoi(fields[key])
	return n
}

// cshapedCount is one committed count a server log names: its issue, who counted it (the mark
// loop, whose line names its oldest mark, or the fill, whose line names none) and its claim and
// commit, in epoch ms in the log and in ms after /healthz in a start record.
type cshapedCount struct {
	Issue       string `json:"issue"`
	By          string `json:"by"`
	ClaimedMs   int64  `json:"claimed_ms"`
	CommittedMs int64  `json:"committed_ms"`
}

// cshapedReadLog takes each request line by its user agent, each issue's first committed count,
// in epoch ms, and every committed count. A count that found its part set unchanged committed
// too, so it counts as a cut.
func cshapedReadLog(log io.Reader) (map[string]cshapedAccess, map[string]int64, []cshapedCount, error) {
	access := map[string]cshapedAccess{}
	commits := map[string]int64{}
	var counts []cshapedCount
	scanner := bufio.NewScanner(log)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<24)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.Contains(line, `msg="dispatch: request"`):
			f := cshapedLogFields(line)
			ua := f["user_agent"]
			if ua == "" {
				continue
			}
			if _, dup := access[ua]; dup {
				return nil, nil, nil, fmt.Errorf("two request lines name the user agent %q", ua)
			}
			access[ua] = cshapedAccess{ElapsedMs: cshapedAtoi(f, "elapsed_ms"),
				RosterWaitMs: cshapedAtoi(f, "roster_wait_ms"), DbMs: cshapedAtoi(f, "db_ms"), DbCalls: cshapedAtoi(f, "db_calls"),
				DbWaitMs: cshapedAtoi(f, "db_wait_ms"), CountSource: f["count_source"], RequestStartedAt: f["request_started_at"]}
		case strings.Contains(line, `msg="dispatch: backlink count stored"`), strings.Contains(line, `msg="dispatch: backlink count unchanged"`):
			f := cshapedLogFields(line)
			at, err := time.Parse(time.RFC3339Nano, f["committed_at"])
			if err != nil {
				return nil, nil, nil, fmt.Errorf("a count line's committed_at %q: %w", f["committed_at"], err)
			}
			claimed, err := time.Parse(time.RFC3339Nano, f["claimed_at"])
			if err != nil {
				return nil, nil, nil, fmt.Errorf("a count line's claimed_at %q: %w", f["claimed_at"], err)
			}
			ms := at.UnixMilli()
			if old, ok := commits[f["issue"]]; !ok || ms < old {
				commits[f["issue"]] = ms
			}
			by := "mark loop"
			if mark, ok := f["oldest_mark_at"]; !ok || mark == "none" {
				by = "fill"
			}
			counts = append(counts, cshapedCount{Issue: f["issue"], By: by, ClaimedMs: claimed.UnixMilli(), CommittedMs: ms})
		}
	}
	return access, commits, counts, scanner.Err()
}

// cshapedReadClient reads the script's line of each read: user agent, kind, pair, issue, form,
// sequence, start and end in epoch ms, status, answered count, the delay the read named and, where
// the attribution Job writes it, curl's time_total in microseconds.
func cshapedReadClient(client io.Reader) ([]cshapedRead, error) {
	var reads []cshapedRead
	scanner := bufio.NewScanner(client)
	n := 0
	for scanner.Scan() {
		n++
		cols := strings.Split(scanner.Text(), "\t")
		if len(cols) != 11 && len(cols) != 12 {
			return nil, fmt.Errorf("client line %d holds %d fields, want 11, or 12 with curl's time_total in microseconds", n, len(cols))
		}
		ints := make([]int64, 0, 6)
		for _, i := range []int{2, 5, 6, 7, 8, 10} {
			v, err := strconv.ParseInt(cols[i], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("client line %d field %d: %w", n, i+1, err)
			}
			ints = append(ints, v)
		}
		r := cshapedRead{UA: cols[0], Kind: cols[1], Pair: int(ints[0]), Issue: cols[3], Form: cols[4],
			Seq: int(ints[1]), StartMs: ints[2], EndMs: ints[3], Status: int(ints[4]), Answer: cols[9], DelayMs: int(ints[5])}
		if len(cols) == 12 {
			us, err := strconv.ParseInt(cols[11], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("client line %d field 12: %w", n, err)
			}
			r.CurlUs = us
		}
		reads = append(reads, r)
	}
	return reads, scanner.Err()
}

func cshapedMakeStart(meta cshapedStartMeta, issues []string, client, log io.Reader) (cshapedStartRecord, []cshapedRead, error) {
	access, commits, counts, err := cshapedReadLog(log)
	if err != nil {
		return cshapedStartRecord{}, nil, err
	}
	reads, err := cshapedReadClient(client)
	if err != nil {
		return cshapedStartRecord{}, nil, err
	}
	if meta.HealthzMs <= 0 {
		return cshapedStartRecord{}, nil, errors.New("the start names no /healthz answer")
	}
	record := cshapedStartRecord{Kind: meta.Kind, Pair: meta.Pair, Side: meta.Side, Form: meta.Form, Name: meta.Name,
		HealthzMs: meta.HealthzMs, CutSource: meta.CutsFrom, Qnull: meta.Qnull, DeadlineMs: meta.DeadlineMs, Ended: meta.Ended}
	if meta.FirstEndMs > 0 {
		record.FirstEndMs = meta.FirstEndMs - meta.HealthzMs
	}
	switch meta.CutsFrom {
	case "log":
		record.Cuts = map[string]int64{}
		for _, issue := range issues {
			if at, ok := commits[issue]; ok {
				record.Cuts[issue] = at - meta.HealthzMs
			}
		}
	case "plan":
		if len(meta.PlanCuts) != len(issues) {
			return cshapedStartRecord{}, nil, fmt.Errorf("the plan gives %d cuts for %d issues", len(meta.PlanCuts), len(issues))
		}
		record.Cuts = map[string]int64{}
		for i, issue := range issues {
			record.Cuts[issue] = meta.PlanCuts[i]
		}
	case "", "none":
	default:
		return cshapedStartRecord{}, nil, fmt.Errorf("cuts_from %q is none of log, plan or none", meta.CutsFrom)
	}
	if len(meta.CommentSentMs) > 0 {
		record.CommentSentMs = map[string]int64{}
		record.CountedBeforeComment = map[string]bool{}
		record.CommentCount = map[string]cshapedCount{}
		record.CommentWait = meta.CommentWait
		for issue, sent := range meta.CommentSentMs {
			record.CommentSentMs[issue] = sent - meta.HealthzMs
			at, counted := commits[issue]
			record.CountedBeforeComment[issue] = counted && at <= sent
		}
		for _, c := range counts {
			c.ClaimedMs -= meta.HealthzMs
			c.CommittedMs -= meta.HealthzMs
			record.Counts = append(record.Counts, c)
			sent, cited := record.CommentSentMs[c.Issue]
			if own, ok := record.CommentCount[c.Issue]; cited && c.CommittedMs > sent && (!ok || c.CommittedMs < own.CommittedMs) {
				record.CommentCount[c.Issue] = c
			}
		}
	}
	for i := range reads {
		r := &reads[i]
		r.Side, r.StartKind, r.StartPair = meta.Side, meta.Kind, meta.Pair
		r.StartMs -= meta.HealthzMs
		r.EndMs -= meta.HealthzMs
		if a, ok := access[r.UA]; ok {
			r.Logged, r.ElapsedMs, r.CountSource = true, a.ElapsedMs, a.CountSource
			r.RosterWaitMs, r.DbMs, r.DbCalls, r.DbWaitMs = a.RosterWaitMs, a.DbMs, a.DbCalls, a.DbWaitMs
			r.RequestStartedAt = a.RequestStartedAt
		} else {
			record.Unlogged++
		}
	}
	record.Reads = len(reads)
	return record, reads, nil
}

func cshapedAppendJSONLines(path string, values ...any) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, v := range values {
		if err := enc.Encode(v); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func runCshapedStart(args []string) error {
	fs := flag.NewFlagSet("cshaped-start", flag.ExitOnError)
	metaPath := fs.String("meta", "", "the start's meta JSON (required)")
	clientPath := fs.String("client", "", "the client's read lines (required)")
	logPath := fs.String("log", "", "the server's log (required)")
	issues := fs.String("issues", "", "the three issues' keys, most links first")
	startsOut := fs.String("starts", "", "the start records, appended to (required)")
	readsOut := fs.String("reads", "", "the read records, appended to (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *metaPath == "" || *clientPath == "" || *logPath == "" || *startsOut == "" || *readsOut == "" {
		return errors.New("-meta, -client, -log, -starts and -reads are required")
	}
	var meta cshapedStartMeta
	if err := cshapedReadJSON(*metaPath, &meta); err != nil {
		return err
	}
	client, err := os.Open(*clientPath)
	if err != nil {
		return err
	}
	defer client.Close()
	log, err := os.Open(*logPath)
	if err != nil {
		return err
	}
	defer log.Close()
	record, reads, err := cshapedMakeStart(meta, cshapedFields(*issues), client, log)
	if err != nil {
		return fmt.Errorf("start %s: %w", meta.Name, err)
	}
	values := make([]any, 0, len(reads))
	for _, r := range reads {
		values = append(values, r)
	}
	if err := cshapedAppendJSONLines(*readsOut, values...); err != nil {
		return err
	}
	if err := cshapedAppendJSONLines(*startsOut, record); err != nil {
		return err
	}
	cuts := make([]string, 0, len(record.Cuts))
	for _, issue := range cshapedFields(*issues) {
		if at, ok := record.Cuts[issue]; ok {
			cuts = append(cuts, fmt.Sprintf("%s=%d", issue, at))
		}
	}
	before := make([]string, 0, len(record.CountedBeforeComment))
	for _, issue := range cshapedFields(*issues) {
		if counted, ok := record.CountedBeforeComment[issue]; ok {
			before = append(before, fmt.Sprintf("%s=%t", issue, counted))
		}
	}
	fmt.Printf("START %s kind=%s pair=%d side=%s form=%s reads=%d unlogged=%d first_end_ms=%d cuts_from=%s cuts=[%s] counted_before_comment=[%s] ended=%t\n",
		record.Name, record.Kind, record.Pair, record.Side, record.Form, record.Reads, record.Unlogged, record.FirstEndMs,
		record.CutSource, strings.Join(cuts, " "), strings.Join(before, " "), record.Ended)
	return nil
}

// cshapedNearestRank is the q-th percentile by nearest rank: the ceil(q·n/100)-th smallest.
func cshapedNearestRank(values []int, q int) int {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := max((q*len(sorted)+99)/100, 1)
	return sorted[rank-1]
}

// cshapedMidRanks2 is each value's rank among values, tied values at their mean rank, doubled so
// every rank is a whole number.
func cshapedMidRanks2[T cmp.Ordered](values []T) []int {
	order := make([]int, len(values))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(values[a], values[b]) })
	ranks := make([]int, len(values))
	for i := 0; i < len(order); {
		j := i
		for j+1 < len(order) && values[order[j+1]] == values[order[i]] {
			j++
		}
		for k := i; k <= j; k++ {
			ranks[order[k]] = i + j + 2
		}
		i = j + 1
	}
	return ranks
}

// cshapedSignedRankUpperP is the exact one-sided p-value of the Wilcoxon signed-rank test that the
// differences lean above zero: zero differences left out, tied magnitudes at their mean rank, and
// the null distribution of the positive ranks' sum given those ranks.
func cshapedSignedRankUpperP(diffs []int) (p float64, nonzero int) {
	var abs []int
	var positive []bool
	for _, d := range diffs {
		if d == 0 {
			continue
		}
		abs = append(abs, max(d, -d))
		positive = append(positive, d > 0)
	}
	if len(abs) == 0 {
		return 1, 0
	}
	ranks := cshapedMidRanks2(abs)
	total, observed := 0, 0
	for i, r := range ranks {
		total += r
		if positive[i] {
			observed += r
		}
	}
	dist := make([]float64, total+1)
	dist[0] = 1
	for _, r := range ranks {
		next := make([]float64, total+1)
		for s, w := range dist {
			if w == 0 {
				continue
			}
			next[s] += w / 2
			next[s+r] += w / 2
		}
		dist = next
	}
	for s := observed; s <= total; s++ {
		p += dist[s]
	}
	return min(p, 1), len(abs)
}

// cshapedHodgesLehmann is the median of the means of every two differences, each difference
// paired with itself included.
func cshapedHodgesLehmann(diffs []int) float64 {
	means := make([]float64, 0, len(diffs)*(len(diffs)+1)/2)
	for i := range diffs {
		for j := i; j < len(diffs); j++ {
			means = append(means, float64(diffs[i]+diffs[j])/2)
		}
	}
	slices.Sort(means)
	n := len(means)
	if n%2 == 1 {
		return means[n/2]
	}
	return (means[n/2-1] + means[n/2]) / 2
}

// cshapedRankSumP is the two-sided p-value of the Wilcoxon rank-sum test of a against b: exact
// where each holds at most cshapedRankSumExactMax values, else the normal approximation with its
// tie correction.
func cshapedRankSumP(a, b []int) (p float64, exact bool) {
	if len(a) == 0 || len(b) == 0 {
		return 1, true
	}
	if len(a) <= cshapedRankSumExactMax && len(b) <= cshapedRankSumExactMax {
		return cshapedRankSumExactP(a, b), true
	}
	return cshapedRankSumNormalP(a, b), false
}

func cshapedRankSumExactP(a, b []int) float64 {
	ranks := cshapedMidRanks2(append(slices.Clone(a), b...))
	observed, total := 0, 0
	for i, r := range ranks {
		total += r
		if i < len(a) {
			observed += r
		}
	}
	// ways[j][s] counts the j-subsets of the ranks whose doubled ranks sum to s.
	ways := make([][]float64, len(a)+1)
	for j := range ways {
		ways[j] = make([]float64, total+1)
	}
	ways[0][0] = 1
	for _, r := range ranks {
		for j := len(a); j >= 1; j-- {
			for s := total; s >= r; s-- {
				ways[j][s] += ways[j-1][s-r]
			}
		}
	}
	var all, lower, upper float64
	for s, w := range ways[len(a)] {
		all += w
		if s <= observed {
			lower += w
		}
		if s >= observed {
			upper += w
		}
	}
	return min(1, 2*min(lower, upper)/all)
}

func cshapedRankSumNormalP(a, b []int) float64 {
	combined := append(slices.Clone(a), b...)
	ranks := cshapedMidRanks2(combined)
	n1, n2 := float64(len(a)), float64(len(b))
	n := n1 + n2
	w := 0.0
	for i := range a {
		w += float64(ranks[i]) / 2
	}
	counts := map[int]int{}
	for _, v := range combined {
		counts[v]++
	}
	ties := 0.0
	for _, t := range counts {
		ties += float64(t*t*t - t)
	}
	variance := n1 * n2 / 12 * ((n + 1) - ties/(n*(n-1)))
	if variance <= 0 {
		return 1
	}
	z := (w - n1*(n+1)/2) / math.Sqrt(variance)
	return math.Erfc(math.Abs(z) / math.Sqrt2)
}

// cshapedInstance is one side's reads of one set in one pair.
type cshapedInstance struct {
	Reads []cshapedRead
}

func (in cshapedInstance) elapsed() []int {
	out := make([]int, 0, len(in.Reads))
	for _, r := range in.Reads {
		if r.Logged {
			out = append(out, r.ElapsedMs)
		}
	}
	return out
}

type cshapedPair struct {
	Pair       int
	Head, Base cshapedInstance
}

type cshapedSetKey struct{ Kind, Issue, Form string }

func (k cshapedSetKey) String() string { return k.Kind + "|" + k.Issue + "|" + k.Form }

type cshapedSetResult struct {
	Kind        string  `json:"kind"`
	Issue       string  `json:"issue"`
	Form        string  `json:"form"`
	Planned     int     `json:"planned"`
	Pairs       int     `json:"pairs"`
	Finished    bool    `json:"finished"`
	Diffs       []int   `json:"diffs"`
	BaseReads   int     `json:"base_reads"`
	BaseP90     int     `json:"base_p90"`
	BaseP50     int     `json:"base_p50"`
	Tolerance   int     `json:"tolerance"`
	P           float64 `json:"p"`
	Nonzero     int     `json:"nonzero"`
	HL          float64 `json:"hl"`
	NoiseP      float64 `json:"noise_p"`
	NoiseExact  bool    `json:"noise_exact"`
	Noisy       bool    `json:"noisy"`
	Verdict     string  `json:"verdict"`
	DelayMs     int     `json:"delay_ms,omitempty"`
	OverV25     []int   `json:"over_v25_pairs,omitempty"`
	V25Bound    int     `json:"v25_bound"`
	pairs       []cshapedPair
	baseAllRead []int
}

const (
	cshapedPass       = "pass"
	cshapedFail       = "FAIL"
	cshapedNoisy      = "no-verdict:too-noisy"
	cshapedFewPairs   = "no-verdict:fewer-than-10-pairs"
	cshapedUnfinished = "no-verdict:unfinished"
)

// cshapedCommentCount is one head instance after a comment, in ms after its start's /healthz: its
// comment and reads, its own issue's first count committed after the comment (nil where the
// process stopped first), how the start's wait for it after the reads ended, and the counts of the
// others of the three issues whose claim to commit overlapped its reads.
type cshapedCommentCount struct {
	Issue       string         `json:"issue"`
	Form        string         `json:"form"`
	Pair        int            `json:"pair"`
	SentMs      int64          `json:"sent_ms"`
	ReadsFromMs int64          `json:"reads_from_ms"`
	ReadsToMs   int64          `json:"reads_to_ms"`
	OwnCount    *cshapedCount  `json:"own_count"`
	Wait        string         `json:"wait,omitempty"`
	OtherCounts []cshapedCount `json:"other_counts"`
}

func cshapedCommentCountOf(start cshapedStartRecord, three []string, issue, form string, pair int, reads []cshapedRead) cshapedCommentCount {
	c := cshapedCommentCount{Issue: issue, Form: form, Pair: pair, SentMs: start.CommentSentMs[issue],
		ReadsFromMs: reads[0].StartMs, ReadsToMs: reads[0].EndMs, Wait: start.CommentWait[issue], OtherCounts: []cshapedCount{}}
	for _, r := range reads[1:] {
		c.ReadsFromMs, c.ReadsToMs = min(c.ReadsFromMs, r.StartMs), max(c.ReadsToMs, r.EndMs)
	}
	if own, ok := start.CommentCount[issue]; ok {
		c.OwnCount = &own
	}
	for _, n := range start.Counts {
		if n.Issue != issue && slices.Contains(three, n.Issue) && n.ClaimedMs <= c.ReadsToMs && n.CommittedMs >= c.ReadsFromMs {
			c.OtherCounts = append(c.OtherCounts, n)
		}
	}
	return c
}

type cshapedJudgement struct {
	Role         string             `json:"role"`
	M            int                `json:"m"`
	Alpha        float64            `json:"alpha"`
	Sets         []cshapedSetResult `json:"sets"`
	Non200       []string           `json:"non200"`
	Unlogged     []string           `json:"unlogged"`
	NoSource     []string           `json:"no_source"`
	NotQnull     []string           `json:"not_qnull"`
	NotLive      []string           `json:"not_live_before_cut"`
	Over200      []string           `json:"over200"`
	Passing      int                `json:"passing"`
	MaxPassing   int                `json:"max_passing,omitempty"`
	ControlOK    *bool              `json:"control_as_required,omitempty"`
	Architect    []string           `json:"to_the_architect"`
	RerunKinds   []string           `json:"rerun_kinds"`
	TracesFailed bool               `json:"traces_failed"`
	DryRun       bool               `json:"dry_run"`
	// CommentCounts gives each judged head instance after a comment its own count and the counts of
	// the others of the three beside its reads; it gates no verdict.
	CommentCounts []cshapedCommentCount `json:"comment_counts,omitempty"`
	// Part is the split's part this Job judged, and Parts the Jobs of every part (cshaped-judge-split).
	Part  string              `json:"part,omitempty"`
	Parts []cshapedJudgedPart `json:"parts,omitempty"`
}

type cshapedStartKey struct {
	Kind string
	Pair int
	Side string
}

type cshapedReadKey struct {
	Kind      string
	Pair      int
	Side      string
	Issue     string
	Form      string
	StartKind string
	StartPair int
}

// cshapedJudge assembles every planned pair from the starts and reads and judges each set.
func cshapedJudge(plan cshapedPlan, starts []cshapedStartRecord, reads []cshapedRead) cshapedJudgement {
	startOf := map[cshapedStartKey]cshapedStartRecord{}
	for _, s := range starts {
		startOf[cshapedStartKey{s.Kind, s.Pair, s.Side}] = s
	}
	byKey := map[cshapedReadKey][]cshapedRead{}
	for _, r := range reads {
		k := cshapedReadKey{r.Kind, r.Pair, r.Side, r.Issue, r.Form, r.StartKind, r.StartPair}
		byKey[k] = append(byKey[k], r)
	}
	ran := func(kind string, pair int) (cshapedStartRecord, cshapedStartRecord, bool) {
		h, hok := startOf[cshapedStartKey{kind, pair, "head"}]
		b, bok := startOf[cshapedStartKey{kind, pair, "base"}]
		return h, b, hok && bok && h.Ended && b.Ended
	}
	sets := map[cshapedSetKey]*cshapedSetResult{}
	set := func(kind, issue, form string) *cshapedSetResult {
		k := cshapedSetKey{kind, issue, form}
		if s, ok := sets[k]; ok {
			return s
		}
		s := &cshapedSetResult{Kind: kind, Issue: issue, Form: form, Finished: true}
		sets[k] = s
		return s
	}
	addPair := func(s *cshapedSetResult, pair int, head, base cshapedInstance) {
		if len(base.elapsed()) > 0 {
			s.baseAllRead = append(s.baseAllRead, base.elapsed()...)
		}
		if len(head.elapsed()) > 0 && len(base.elapsed()) > 0 {
			s.pairs = append(s.pairs, cshapedPair{Pair: pair, Head: head, Base: base})
		}
	}
	window := func(rs []cshapedRead, from, to int64) cshapedInstance {
		var in cshapedInstance
		for _, r := range rs {
			if r.StartMs >= from && r.StartMs < to {
				in.Reads = append(in.Reads, r)
			}
		}
		return in
	}
	for _, p := range plan.First {
		h, b, ok := ran(cshapedFirst, p.Pair)
		for _, issue := range plan.Issues {
			first := set(cshapedFirst, issue, p.Form)
			first.Planned++
			if !ok {
				first.Finished = false
			} else {
				addPair(first, p.Pair,
					cshapedInstance{byKey[cshapedReadKey{cshapedFirst, p.Pair, "head", issue, p.Form, cshapedFirst, p.Pair}]},
					cshapedInstance{byKey[cshapedReadKey{cshapedFirst, p.Pair, "base", issue, p.Form, cshapedFirst, p.Pair}]})
			}
			for _, form := range plan.Forms {
				until := set(cshapedUntil, issue, form)
				until.Planned++
				if !ok {
					until.Finished = false
					continue
				}
				cut, known := h.Cuts[issue]
				if !known {
					continue
				}
				hr := byKey[cshapedReadKey{cshapedLoop, p.Pair, "head", issue, form, cshapedFirst, p.Pair}]
				br := byKey[cshapedReadKey{cshapedLoop, p.Pair, "base", issue, form, cshapedFirst, p.Pair}]
				addPair(until, p.Pair, window(hr, h.FirstEndMs, cut), window(br, b.FirstEndMs, cut))
			}
		}
	}
	var commentCounts []cshapedCommentCount
	for _, p := range plan.Comment {
		h, _, ok := ran(cshapedComment, p.Pair)
		for _, issue := range p.issues(plan.Issues) {
			s := set(cshapedComment, issue, p.Form)
			s.Planned++
			if !ok {
				s.Finished = false
				continue
			}
			if h.CountedBeforeComment[issue] {
				continue
			}
			if hr := byKey[cshapedReadKey{cshapedComment, p.Pair, "head", issue, p.Form, cshapedComment, p.Pair}]; len(hr) > 0 {
				commentCounts = append(commentCounts, cshapedCommentCountOf(h, plan.Issues, issue, p.Form, p.Pair, hr))
			}
			addPair(s, p.Pair,
				cshapedInstance{byKey[cshapedReadKey{cshapedComment, p.Pair, "head", issue, p.Form, cshapedComment, p.Pair}]},
				cshapedInstance{byKey[cshapedReadKey{cshapedComment, p.Pair, "base", issue, p.Form, cshapedComment, p.Pair}]})
		}
	}
	// A held kind runs in one start a side, its start pair -1, or, where the plan alternates slots,
	// in one start a side for each pair, since each pair may put the head on the other instance.
	held := func(kind string, pairs []cshapedHeldPair) {
		for _, p := range pairs {
			start := -1
			if plan.AlternateSlots {
				start = p.Pair
			}
			_, _, ok := ran(kind, start)
			s := set(kind, p.Issue, p.Form)
			s.Planned++
			if !ok {
				s.Finished = false
				continue
			}
			addPair(s, p.Pair,
				cshapedInstance{byKey[cshapedReadKey{kind, p.Pair, "head", p.Issue, p.Form, kind, start}]},
				cshapedInstance{byKey[cshapedReadKey{kind, p.Pair, "base", p.Issue, p.Form, kind, start}]})
		}
	}
	held(cshapedWarm, plan.Warm)
	var minutePairs []cshapedHeldPair
	for _, round := range plan.Minute {
		if round.Minute == 0 {
			minutePairs = append(minutePairs, round.Reads...)
		}
	}
	held(cshapedMinute, minutePairs)

	j := cshapedJudgement{Role: plan.Role, M: plan.M, Alpha: plan.Alpha, MaxPassing: plan.MaxPassing, DryRun: plan.DryRun, CommentCounts: commentCounts, Part: plan.Part}
	rerun := map[string]bool{}
	for _, kind := range cshapedSetKinds {
		for _, issue := range plan.Issues {
			for _, form := range plan.Forms {
				s, ok := sets[cshapedSetKey{kind, issue, form}]
				if !ok {
					continue
				}
				s.evaluate(plan)
				if plan.Delays != nil {
					s.DelayMs = plan.Delays[kind][issue]
				}
				if s.Verdict == cshapedPass {
					j.Passing++
				}
				switch {
				case s.Verdict == cshapedNoisy:
					run := kind
					if kind == cshapedUntil {
						run = cshapedFirst
					}
					rerun[run] = true
				case s.Verdict == cshapedFewPairs:
					j.Architect = append(j.Architect, fmt.Sprintf("%s has %d pairs", cshapedSetKey{kind, issue, form}, s.Pairs))
				case s.Verdict == cshapedFail && plan.Role == "calibration":
					j.Architect = append(j.Architect, fmt.Sprintf("%s fails base against base", cshapedSetKey{kind, issue, form}))
				}
				j.Sets = append(j.Sets, *s)
			}
		}
	}
	for _, kind := range cshapedRunKinds {
		if rerun[kind] {
			j.RerunKinds = append(j.RerunKinds, kind)
		}
	}
	// A part's passing sets are a share of the check's, which cshaped-judge-split counts.
	if plan.Role == "control" && plan.Part == "" {
		ok := j.Passing <= plan.MaxPassing
		j.ControlOK = &ok
		if !ok {
			j.Architect = append(j.Architect, fmt.Sprintf("the second control: %d judged sets pass it, more than %d", j.Passing, plan.MaxPassing))
		}
	}
	j.checkReads(plan, starts, reads)
	return j
}

// evaluate judges the set: the pairs' differences of nearest-rank p90s, head minus base, against
// a tolerance of the base's p90 minus its median over the set's base reads, by the one-sided exact
// signed-rank test and the Hodges-Lehmann shift; the base's first half of pairs against its second
// by the rank-sum test, a Job too noisy for the set where that changed.
func (s *cshapedSetResult) evaluate(plan cshapedPlan) {
	s.Pairs = len(s.pairs)
	s.Diffs = make([]int, 0, s.Pairs)
	for _, p := range s.pairs {
		s.Diffs = append(s.Diffs, cshapedNearestRank(p.Head.elapsed(), 90)-cshapedNearestRank(p.Base.elapsed(), 90))
	}
	s.BaseReads = len(s.baseAllRead)
	if s.BaseReads > 0 {
		s.BaseP90, s.BaseP50 = cshapedNearestRank(s.baseAllRead, 90), cshapedNearestRank(s.baseAllRead, 50)
		s.Tolerance = s.BaseP90 - s.BaseP50
		s.V25Bound = s.BaseP90 + s.Tolerance
	}
	s.P, s.Nonzero = cshapedSignedRankUpperP(s.Diffs)
	if s.Pairs > 0 {
		s.HL = cshapedHodgesLehmann(s.Diffs)
	}
	var first, second []int
	for i, p := range s.pairs {
		if i < s.Pairs/2 {
			first = append(first, p.Base.elapsed()...)
		} else {
			second = append(second, p.Base.elapsed()...)
		}
	}
	s.NoiseP, s.NoiseExact = cshapedRankSumP(first, second)
	s.Noisy = s.Pairs >= 2 && s.NoiseP <= plan.Alpha
	for _, p := range s.pairs {
		if cshapedNearestRank(p.Head.elapsed(), 90) > s.V25Bound {
			s.OverV25 = append(s.OverV25, p.Pair)
		}
	}
	switch {
	case !s.Finished:
		s.Verdict = cshapedUnfinished
	case s.Noisy:
		s.Verdict = cshapedNoisy
	case s.Pairs < cshapedMinPairs:
		s.Verdict = cshapedFewPairs
	case s.P <= plan.Alpha && s.HL > float64(s.Tolerance):
		s.Verdict = cshapedFail
	default:
		s.Verdict = cshapedPass
	}
}

// checkReads holds every read of the live sets to the pass text's traces: each answers 200 and is
// logged; on the head, each line names its count source, each read the live statement answered
// gave Q(NULL), and each read of a start that began and ended before its issue's cut was live.
func (j *cshapedJudgement) checkReads(plan cshapedPlan, starts []cshapedStartRecord, reads []cshapedRead) {
	startOf := map[cshapedStartKey]cshapedStartRecord{}
	for _, s := range starts {
		startOf[cshapedStartKey{s.Kind, s.Pair, s.Side}] = s
	}
	headCounts := plan.Role != "calibration"
	for _, r := range reads {
		if !r.Logged {
			j.Unlogged = append(j.Unlogged, r.UA)
			continue
		}
		if r.Status != 200 {
			j.Non200 = append(j.Non200, fmt.Sprintf("%s status=%d", r.UA, r.Status))
		}
		if r.ElapsedMs > cshapedReadBound {
			j.Over200 = append(j.Over200, fmt.Sprintf("%s elapsed_ms=%d db_ms=%d db_calls=%d db_wait_ms=%d roster_wait_ms=%d count_source=%s delay_ms=%d",
				r.UA, r.ElapsedMs, r.DbMs, r.DbCalls, r.DbWaitMs, r.RosterWaitMs, r.CountSource, r.DelayMs))
		}
		if r.Side != "head" || !headCounts {
			continue
		}
		if r.CountSource == "" {
			j.NoSource = append(j.NoSource, r.UA)
			continue
		}
		start := startOf[cshapedStartKey{r.StartKind, r.StartPair, "head"}]
		if r.CountSource == "live" {
			if want, ok := start.Qnull[r.Issue]; !ok || r.Answer != strconv.FormatInt(want, 10) {
				j.NotQnull = append(j.NotQnull, fmt.Sprintf("%s answered %s, Q(NULL) %d (measured %t)", r.UA, r.Answer, want, ok))
			}
		}
		if cut, ok := start.Cuts[r.Issue]; ok && (r.Kind == cshapedFirst || r.Kind == cshapedLoop) && r.EndMs < cut && r.CountSource != "live" {
			j.NotLive = append(j.NotLive, fmt.Sprintf("%s count_source=%s ended %d ms before the cut", r.UA, r.CountSource, cut-r.EndMs))
		}
	}
	j.TracesFailed = len(j.Non200)+len(j.Unlogged)+len(j.NoSource)+len(j.NotQnull)+len(j.NotLive) > 0
}

func cshapedReadJSONLines[T any](path string) ([]T, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []T
	dec := json.NewDecoder(f)
	for {
		var v T
		if err := dec.Decode(&v); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, v)
	}
}

func cshapedInts(values []int) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ",")
}

func (j cshapedJudgement) print(w io.Writer) {
	for _, s := range j.Sets {
		for _, p := range s.pairs {
			fmt.Fprintf(w, "LIVE-INSTANCE %s|%s|%s pair=%d head_p90=%d base_p90=%d diff=%d head=[%s] base=[%s]\n",
				s.Kind, s.Issue, s.Form, p.Pair, cshapedNearestRank(p.Head.elapsed(), 90), cshapedNearestRank(p.Base.elapsed(), 90),
				cshapedNearestRank(p.Head.elapsed(), 90)-cshapedNearestRank(p.Base.elapsed(), 90), cshapedInts(p.Head.elapsed()), cshapedInts(p.Base.elapsed()))
		}
	}
	for _, s := range j.Sets {
		for _, pair := range s.OverV25 {
			for _, p := range s.pairs {
				if p.Pair != pair {
					continue
				}
				parts := make([]string, 0, len(p.Head.Reads))
				for _, r := range p.Head.Reads {
					parts = append(parts, fmt.Sprintf("%s:elapsed_ms=%d:db_ms=%d:db_calls=%d:db_wait_ms=%d:roster_wait_ms=%d:count_source=%s",
						r.UA, r.ElapsedMs, r.DbMs, r.DbCalls, r.DbWaitMs, r.RosterWaitMs, r.CountSource))
				}
				fmt.Fprintf(w, "LIVE-OVER-V25 %s|%s|%s pair=%d head_p90=%d bound=%d reads=%s\n", s.Kind, s.Issue, s.Form, pair,
					cshapedNearestRank(p.Head.elapsed(), 90), s.V25Bound, strings.Join(parts, " "))
			}
		}
	}
	for _, line := range j.Over200 {
		fmt.Fprintf(w, "LIVE-OVER200 %s\n", line)
	}
	beside, met := 0, 0
	waits := map[string]int{}
	for _, c := range j.CommentCounts {
		claimed, committed, before := "none-before-the-stop", "none-before-the-stop", true
		if c.OwnCount != nil {
			claimed, committed = strconv.FormatInt(c.OwnCount.ClaimedMs, 10), strconv.FormatInt(c.OwnCount.CommittedMs, 10)
			before = c.ReadsToMs < c.OwnCount.ClaimedMs
		}
		if !before {
			met++
		}
		wait := cmp.Or(c.Wait, "no")
		waits[wait]++
		fmt.Fprintf(w, "LIVE-COMMENT-OWN-COUNT comment|%s|%s pair=%d sent_ms=%d reads_ms=%d..%d own_count_claimed_ms=%s own_count_committed_ms=%s kept_up=%s reads_ended_before_its_claim=%t\n",
			c.Issue, c.Form, c.Pair, c.SentMs, c.ReadsFromMs, c.ReadsToMs, claimed, committed, wait, before)
		others := make([]string, 0, len(c.OtherCounts))
		for _, n := range c.OtherCounts {
			others = append(others, fmt.Sprintf("%s:%s:%d..%d", n.Issue, strings.ReplaceAll(n.By, " ", "-"), n.ClaimedMs, n.CommittedMs))
		}
		if len(others) > 0 {
			beside++
		}
		fmt.Fprintf(w, "LIVE-COMMENT-OTHER-COUNTS comment|%s|%s pair=%d n=%d counts=[%s] (beside the verdict; gates nothing)\n",
			c.Issue, c.Form, c.Pair, len(others), strings.Join(others, " "))
	}
	if len(j.CommentCounts) > 0 {
		kept := make([]string, 0, len(waits))
		for _, wait := range slices.Sorted(maps.Keys(waits)) {
			kept = append(kept, fmt.Sprintf("%s:%d", wait, waits[wait]))
		}
		fmt.Fprintf(w, "LIVE-COMMENT-COUNTS instances=%d own_count_met_by_reads=%d kept_up=[%s] with_another_of_the_three_beside=%d (the last beside the verdict; gates nothing)\n",
			len(j.CommentCounts), met, strings.Join(kept, " "), beside)
	}
	for _, s := range j.Sets {
		noise := "normal"
		if s.NoiseExact {
			noise = "exact"
		}
		delay := ""
		if j.Role == "control" {
			delay = fmt.Sprintf(" delay_ms=%d", s.DelayMs)
		}
		fmt.Fprintf(w, "LIVE-SET %s|%s|%s pairs=%d planned=%d finished=%t base_reads=%d base_p90=%d base_p50=%d tolerance=%d hl=%g p=%.6g nonzero=%d alpha=%.6g noise_p=%.6g noise=%s%s diffs=[%s] verdict=%s\n",
			s.Kind, s.Issue, s.Form, s.Pairs, s.Planned, s.Finished, s.BaseReads, s.BaseP90, s.BaseP50, s.Tolerance, s.HL, s.P, s.Nonzero,
			j.Alpha, s.NoiseP, noise, delay, cshapedInts(s.Diffs), s.Verdict)
	}
	for _, check := range []struct {
		name  string
		lines []string
	}{
		{"reads that answered other than 200", j.Non200},
		{"reads with no access line", j.Unlogged},
		{"head reads whose line names no count source", j.NoSource},
		{"head reads the live statement answered other than Q(NULL)", j.NotQnull},
		{"head reads ended before their issue's cut that were not live", j.NotLive},
	} {
		verdict := "pass"
		if len(check.lines) > 0 {
			verdict = "FAIL"
		}
		fmt.Fprintf(w, "LIVE-TRACE %s: %d %s\n", check.name, len(check.lines), verdict)
		for i, line := range check.lines {
			if i == 40 {
				fmt.Fprintf(w, "LIVE-TRACE ... %d more\n", len(check.lines)-40)
				break
			}
			fmt.Fprintf(w, "LIVE-TRACE | %s\n", line)
		}
	}
	counts := map[string]int{}
	for _, s := range j.Sets {
		counts[s.Verdict]++
	}
	part := ""
	if j.Part != "" {
		part = " part=" + j.Part + " (one part of a split: the check's verdict is cshaped-judge-split's)"
	}
	fmt.Fprintf(w, "LIVE-SUMMARY role=%s m=%d sets=%d pass=%d FAIL=%d too_noisy=%d fewer_than_10_pairs=%d unfinished=%d traces=%s rerun_kinds=[%s] dry_run=%t%s\n",
		j.Role, j.M, len(j.Sets), counts[cshapedPass], counts[cshapedFail], counts[cshapedNoisy], counts[cshapedFewPairs], counts[cshapedUnfinished],
		map[bool]string{true: "FAIL", false: "pass"}[j.TracesFailed], strings.Join(j.RerunKinds, " "), j.DryRun, part)
	if j.ControlOK != nil {
		verdict := "as required"
		if !*j.ControlOK {
			verdict = "MORE PASS THAN ALLOWED: to the architect with the run"
		}
		fmt.Fprintf(w, "LIVE-CONTROL second passing_sets=%d max_passing=%d %s\n", j.Passing, j.MaxPassing, verdict)
	}
	for _, line := range j.Architect {
		fmt.Fprintf(w, "LIVE-ARCHITECT %s\n", line)
	}
}

func runCshapedJudge(args []string) error {
	fs := flag.NewFlagSet("cshaped-judge", flag.ExitOnError)
	planPath := fs.String("plan", "", "the Job's plan (required)")
	startsPath := fs.String("starts", "", "the start records (required)")
	readsPath := fs.String("reads", "", "the read records (required)")
	out := fs.String("out", "", "where the judgement is written as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *planPath == "" || *startsPath == "" || *readsPath == "" {
		return errors.New("-plan, -starts and -reads are required")
	}
	var plan cshapedPlan
	if err := cshapedReadJSON(*planPath, &plan); err != nil {
		return err
	}
	starts, err := cshapedReadJSONLines[cshapedStartRecord](*startsPath)
	if err != nil {
		return err
	}
	reads, err := cshapedReadJSONLines[cshapedRead](*readsPath)
	if err != nil {
		return err
	}
	j := cshapedJudge(plan, starts, reads)
	j.print(os.Stdout)
	if *out != "" {
		data, err := json.MarshalIndent(j, "", " ")
		if err != nil {
			return err
		}
		return os.WriteFile(*out, append(data, '\n'), 0o644)
	}
	return nil
}

// cshapedStoredTrace is one start over the counts stored, judged by its server's own log: the fill,
// the sweep and the mark loop send the count statement a live read sends, so the start's calls of it
// may be no more than its limit, one for each logged count's public part and one for each of its
// issue's candidate readers (R). Only counts logged before the calls were read make the limit: a
// late count's calls can only push the start over, never hide a read's call, and the record names
// it. Fewer calls than the limit leave the rule unproven, since a read's call could hide in the gap.
// A sweep in the start leaves it unjudged, since a sweep's counts are not logged one by one.
type cshapedStoredTrace struct {
	Calls        int                  `json:"calls"`
	Limit        int                  `json:"limit"`
	Counts       map[string]int       `json:"counts"`
	Late         map[string]int       `json:"late"`
	Logged       []cshapedStoredCount `json:"logged"`
	Readers      map[string]int       `json:"readers"`
	Reads        int                  `json:"reads"`
	ReadFrom     time.Time            `json:"read_from"`
	ReadTo       time.Time            `json:"read_to"`
	Sweeps       []string             `json:"sweeps"`
	WorkerErrors []string             `json:"worker_errors"`
	Judged       bool                 `json:"judged"`
}

// cshapedStoredCount is one count the start's server logged.
type cshapedStoredCount struct {
	Issue, Line, Generation, CommittedAt string
	Late                                 bool
}

// Verdict is pass where the calls make the limit exactly, unproven below it, FAIL above it, and
// not-judged where a sweep ran in the start.
func (t cshapedStoredTrace) Verdict() string {
	switch {
	case !t.Judged:
		return "not-judged:a-sweep-ran"
	case t.Calls > t.Limit:
		return "FAIL"
	case t.Calls < t.Limit:
		return "unproven"
	}
	return "pass"
}

func cshapedLogTime(fields map[string]string, key string) (time.Time, error) {
	at, err := time.Parse(time.RFC3339Nano, fields[key])
	if err != nil {
		return time.Time{}, fmt.Errorf("%s %q: %w", key, fields[key], err)
	}
	return at, nil
}

// cshapedJudgeStored reads the start's log: each committed count ("stored" or "unchanged") by issue,
// in Counts where its line ends within the log's first readBytes bytes (the log's size when the
// calls were read) and in Late after them; the read window from its request lines (each line's time
// less its elapsed_ms, to its time); each sweep placed against that window; and each error or
// warning line of the count's loops.
func cshapedJudgeStored(log io.Reader, readBytes int64, calls int, readers map[string]int) (cshapedStoredTrace, error) {
	trace := cshapedStoredTrace{Calls: calls, Counts: map[string]int{}, Late: map[string]int{}, Readers: readers}
	type sweep struct {
		started, ended time.Time
	}
	var sweeps []sweep
	var offset int64
	scanner := bufio.NewScanner(log)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<24)
	for scanner.Scan() {
		line := scanner.Text()
		offset += int64(len(line)) + 1
		switch {
		case (strings.Contains(line, " level=ERROR ") || strings.Contains(line, " level=WARN ")) && strings.Contains(line, `msg="dispatch: backlink count`):
			trace.WorkerErrors = append(trace.WorkerErrors, line)
		case strings.Contains(line, `msg="dispatch: backlink count stored"`), strings.Contains(line, `msg="dispatch: backlink count unchanged"`):
			f := cshapedLogFields(line)
			count := cshapedStoredCount{Issue: f["issue"], Line: strings.TrimPrefix(f["msg"], "dispatch: backlink count "),
				Generation: f["generation"], CommittedAt: f["committed_at"], Late: offset > readBytes}
			trace.Logged = append(trace.Logged, count)
			if count.Late {
				trace.Late[count.Issue]++
			} else {
				trace.Counts[count.Issue]++
			}
		case strings.Contains(line, `msg="dispatch: request"`):
			f := cshapedLogFields(line)
			at, err := cshapedLogTime(f, "time")
			if err != nil {
				return trace, err
			}
			from := at.Add(-time.Duration(cshapedAtoi(f, "elapsed_ms")) * time.Millisecond)
			if trace.Reads == 0 || from.Before(trace.ReadFrom) {
				trace.ReadFrom = from
			}
			if trace.Reads == 0 || at.After(trace.ReadTo) {
				trace.ReadTo = at
			}
			trace.Reads++
		case strings.Contains(line, `msg="dispatch: backlink count sweep started"`):
			at, err := cshapedLogTime(cshapedLogFields(line), "time")
			if err != nil {
				return trace, err
			}
			sweeps = append(sweeps, sweep{started: at})
		case strings.Contains(line, `msg="dispatch: backlink count sweep ended"`):
			at, err := cshapedLogTime(cshapedLogFields(line), "time")
			if err != nil {
				return trace, err
			}
			if len(sweeps) > 0 && sweeps[len(sweeps)-1].ended.IsZero() {
				sweeps[len(sweeps)-1].ended = at
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return trace, err
	}
	for issue, n := range trace.Counts {
		r, ok := readers[issue]
		if !ok {
			return trace, fmt.Errorf("issue %s has %d logged counts and no count of its candidate readers", issue, n)
		}
		trace.Limit += n * (1 + r)
	}
	for _, s := range sweeps {
		place := "during the reads"
		switch {
		case trace.Reads == 0:
			place = "with no read"
		case !s.ended.IsZero() && s.ended.Before(trace.ReadFrom):
			place = "before the reads"
		case s.started.After(trace.ReadTo):
			place = "after the reads"
		}
		ended := "not ended"
		if !s.ended.IsZero() {
			ended = s.ended.UTC().Format(time.RFC3339Nano)
		}
		trace.Sweeps = append(trace.Sweeps, fmt.Sprintf("%s..%s %s", s.started.UTC().Format(time.RFC3339Nano), ended, place))
	}
	trace.Judged = len(sweeps) == 0
	return trace, nil
}

// cshapedRetryStates are the SQLSTATEs the head's worker takes as a retry (refs.backlinkRetry): it
// rolls the count back and logs nothing, so a count that sent its 1 + R calls and then met one of
// these leaves an excess that only Postgres's log names.
var cshapedRetryStates = []string{"40001", "40P01", "23505"}

// cshapedPgLine is one line of a Postgres log written with log_line_prefix '%m [%p] %d %e '.
var cshapedPgLine = regexp.MustCompile(`^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)? \S+) \[(\d+)\] (\S*) ([0-9A-Z]{5}) ([A-Z]+):  (.*)$`)

// cshapedPgErrors reads a slice of the head's Postgres log and gives each ERROR or FATAL of db with
// its SQLSTATE, whether the worker retries it, and the DETAIL, CONTEXT (the statement's parameters,
// log_parameter_max_length_on_error = -1) and STATEMENT lines of the same backend after it.
func cshapedPgErrors(log io.Reader, db string) ([]string, error) {
	type field struct{ key, text string }
	type entry struct {
		head   string
		fields []field
	}
	var entries []*entry
	open := map[string]*entry{}
	var last *entry
	scanner := bufio.NewScanner(log)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<24)
	for scanner.Scan() {
		m := cshapedPgLine.FindStringSubmatch(scanner.Text())
		if m == nil {
			if last != nil {
				f := &last.fields[len(last.fields)-1]
				f.text += " " + strings.TrimSpace(scanner.Text())
			}
			continue
		}
		at, pid, lineDB, state, level, text := m[1], m[2], m[3], m[4], m[5], m[6]
		switch level {
		case "ERROR", "FATAL", "PANIC":
			delete(open, pid)
			last = nil
			if lineDB != db {
				continue
			}
			kind := "error"
			if slices.Contains(cshapedRetryStates, state) {
				kind = "retry"
			}
			e := &entry{head: fmt.Sprintf("at=%q pid=%s sqlstate=%s kind=%s", at, pid, state, kind), fields: []field{{strings.ToLower(level), text}}}
			entries, open[pid], last = append(entries, e), e, e
		case "DETAIL", "CONTEXT", "STATEMENT", "HINT":
			e, ok := open[pid]
			if !ok {
				last = nil
				continue
			}
			e.fields = append(e.fields, field{strings.ToLower(level), text})
			last = e
		default:
			delete(open, pid)
			last = nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		var b strings.Builder
		b.WriteString(e.head)
		for _, f := range e.fields {
			fmt.Fprintf(&b, " %s=%q", f.key, f.text)
		}
		out[i] = b.String()
	}
	return out, nil
}

// cshapedStoredTraceExit is cshaped-stored-trace's exit when a sweep ran in the start, which the
// script answers by running the start's set again.
const cshapedStoredTraceExit = 3

func runCshapedStoredTrace(args []string) error {
	fs := flag.NewFlagSet("cshaped-stored-trace", flag.ExitOnError)
	name := fs.String("name", "", "the start's name (required)")
	logPath := fs.String("log", "", "the start's server log (required)")
	logBytes := fs.Int64("log-bytes", -1, "the log's size in bytes taken before the calls were read (required)")
	calls := fs.Int("calls", -1, "the start's calls of the count statement (required)")
	readersPath := fs.String("readers", "", `"<issue> <candidate readers>" for each issue the log names a count of (required)`)
	pgLogPath := fs.String("pg-log", "", "the head's Postgres log from the start's beginning (required)")
	db := fs.String("db", "", "the start's database (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" || *logPath == "" || *logBytes < 0 || *calls < 0 || *readersPath == "" || *pgLogPath == "" || *db == "" {
		return errors.New("-name, -log, -log-bytes, -calls, -readers, -pg-log and -db are required")
	}
	readers := map[string]int{}
	data, err := os.ReadFile(*readersPath)
	if err != nil {
		return err
	}
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		cols := strings.Fields(line)
		if len(cols) == 0 {
			continue
		}
		r, err := strconv.Atoi(cols[len(cols)-1])
		if len(cols) != 2 || err != nil {
			return fmt.Errorf("%s line %d: want \"<issue> <readers>\", got %q", *readersPath, i+1, line)
		}
		readers[cols[0]] = r
	}
	log, err := os.Open(*logPath)
	if err != nil {
		return err
	}
	defer log.Close()
	trace, err := cshapedJudgeStored(log, *logBytes, *calls, readers)
	if err != nil {
		return fmt.Errorf("start %s: %w", *name, err)
	}
	pgLog, err := os.Open(*pgLogPath)
	if err != nil {
		return err
	}
	defer pgLog.Close()
	dbErrors, err := cshapedPgErrors(pgLog, *db)
	if err != nil {
		return fmt.Errorf("start %s: %w", *name, err)
	}
	retries := 0
	for _, e := range dbErrors {
		if strings.Contains(e, " kind=retry ") {
			retries++
		}
	}
	counts := make([]string, 0, len(trace.Counts))
	for _, issue := range slices.Sorted(maps.Keys(trace.Counts)) {
		counts = append(counts, fmt.Sprintf("%s:%d×(1+%d)", issue, trace.Counts[issue], readers[issue]))
	}
	late := make([]string, 0, len(trace.Late))
	for _, issue := range slices.Sorted(maps.Keys(trace.Late)) {
		late = append(late, fmt.Sprintf("%s:%d", issue, trace.Late[issue]))
	}
	window := "none"
	if trace.Reads > 0 {
		window = trace.ReadFrom.UTC().Format(time.RFC3339Nano) + ".." + trace.ReadTo.UTC().Format(time.RFC3339Nano)
	}
	fmt.Printf("STORED-TRACE %s count-statement calls=%d limit=%d gap=%d logged=[%s] late=[%s] reads=%d window=%s sweeps=[%s] worker_errors=%d db_errors=%d db_retries=%d verdict=%s\n",
		*name, trace.Calls, trace.Limit, trace.Limit-trace.Calls, strings.Join(counts, " "), strings.Join(late, " "), trace.Reads, window,
		strings.Join(trace.Sweeps, "; "), len(trace.WorkerErrors), len(dbErrors), retries, trace.Verdict())
	for _, c := range trace.Logged {
		share := "late, not in the limit"
		if !c.Late {
			share = fmt.Sprintf("1+R=%d", 1+readers[c.Issue])
		}
		fmt.Printf("STORED-TRACE-COUNT %s issue=%s %s generation=%s committed_at=%s %s\n", *name, c.Issue, c.Line, c.Generation, c.CommittedAt, share)
	}
	for _, line := range trace.WorkerErrors {
		fmt.Printf("STORED-TRACE-ERROR %s server %s\n", *name, line)
	}
	for _, e := range dbErrors {
		fmt.Printf("STORED-TRACE-ERROR %s postgres %s\n", *name, e)
	}
	if !trace.Judged {
		os.Exit(cshapedStoredTraceExit)
	}
	return nil
}
