package main

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// loadgen cshaped-attribution judges c-shaped's attribution Job by the rule posted before it ran and
// the five readings agreed under it. Each 10-minute pair of the minute kind runs one assignment on
// the pod's two Postgres instances, P1 (the record's head side, /work/pg) and P2 (its base side,
// /work/pg-b): BB, the base over P1's base database against the base over P2's; H1, the head over
// P1's head database against the base over P2's; H2, the head over P2's head database against the
// base over P1's. The plan and the read records name a pair's first side "head" and its second
// "base" whatever binary runs it, so d, the first side's p90 less the second's, is P1 less P2 in BB
// and the head less the base in H1 and H2.

const (
	// The failing set, minute · INFRA-1098 · no form; the copy names INFRA-1098 PRJC-1.
	cshapedAttribFailingIssue = "PRJC-1"
	cshapedAttribFailingForm  = "noform"
	cshapedAttribMinBlocks    = 15
	cshapedAttribAlpha        = 0.025
	cshapedAttribConfidence   = 0.95
	// v29's too-noisy test at the m with which the record judged the failing set.
	cshapedAttribNoiseM = 30
	// A step's start may fall this far outside a read's window and still be the read's: the log
	// writes its times in whole milliseconds.
	cshapedAttribWidenUs = 1000
	cshapedPlaceholder   = "$?"
	// Every statement that counts an issue's links ends so (the script's issue_calls): the live
	// read's count and the fill's, the sweep's and the mark loop's counts send one text.
	cshapedCountStatementEnd = ") edge (to_id) group by to_id"
)

// cshapedAttribSigmaMs is each set's σ, fixed by the rule from the record Job pr95z: the copy's
// PRJA-1, PRJB-1 and PRJC-1 are INFRA-481, INFRA-1196 and INFRA-1098.
var cshapedAttribSigmaMs = map[string]float64{
	"PRJA-1|noform": 1.491, "PRJA-1|stored_or_live": 1.975,
	"PRJB-1|noform": 1.029, "PRJB-1|stored_or_live": 1.369,
	"PRJC-1|noform": 0.697, "PRJC-1|stored_or_live": 1.058,
}

func cshapedSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func cshapedDigit(c byte) bool { return c >= '0' && c <= '9' }

func cshapedIdentByte(c byte) bool {
	return c == '_' || c == '$' || cshapedDigit(c) || (c|0x20 >= 'a' && c|0x20 <= 'z') || c >= 0x80
}

// cshapedNormalizeSQL is a statement's text as the attribution Job compares texts: whitespace
// collapsed, and each $n parameter, quoted literal (an E'...' one with its backslash escapes) and
// number one placeholder, so a text logged with its constants and the same statement as
// pg_stat_statements writes it, $n in their place, read alike. A /* */ comment and a double-quoted
// name are copied as they stand: an apostrophe in a comment opens no literal, and a digit in a name
// is no number.
func cshapedNormalizeSQL(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	pending := false
	put := func() {
		if pending && b.Len() > 0 {
			b.WriteByte(' ')
		}
		pending = false
	}
	for i := 0; i < len(text); {
		c := text[i]
		ident := i > 0 && cshapedIdentByte(text[i-1])
		switch {
		case cshapedSpaceByte(c):
			pending = true
			i++
		case c == '/' && i+1 < len(text) && text[i+1] == '*':
			stop := len(text)
			if end := strings.Index(text[i+2:], "*/"); end >= 0 {
				stop = i + 2 + end + 2
			}
			put()
			b.WriteString(strings.Join(strings.Fields(text[i:stop]), " "))
			i = stop
		case c == '"':
			stop := cshapedQuoteEnd(text, i, '"', false)
			put()
			b.WriteString(text[i:stop])
			i = stop
		case c == '\'' || (!ident && i+1 < len(text) && text[i+1] == '\'' && strings.IndexByte("EeBbXxNn", c) >= 0):
			escapes := c == 'E' || c == 'e'
			if c != '\'' {
				i++
			}
			i = cshapedQuoteEnd(text, i, '\'', escapes)
			put()
			b.WriteString(cshapedPlaceholder)
		case c == '$' && i+1 < len(text) && cshapedDigit(text[i+1]):
			for i++; i < len(text) && cshapedDigit(text[i]); i++ {
			}
			put()
			b.WriteString(cshapedPlaceholder)
		case cshapedDigit(c) && !ident:
			i = cshapedNumberEnd(text, i)
			put()
			b.WriteString(cshapedPlaceholder)
		default:
			put()
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// cshapedQuoteEnd is where the quoted run opened at i ends: after its closing quote, a doubled
// quote inside it being one quote, or at the text's end where it is not closed.
func cshapedQuoteEnd(text string, i int, quote byte, escapes bool) int {
	for j := i + 1; j < len(text); j++ {
		switch {
		case escapes && text[j] == '\\':
			j++
		case text[j] == quote && j+1 < len(text) && text[j+1] == quote:
			j++
		case text[j] == quote:
			return j + 1
		}
	}
	return len(text)
}

// cshapedNumberEnd is where the number begun at i ends: its digits, a fraction and an exponent.
func cshapedNumberEnd(text string, i int) int {
	digits := func(j int) int {
		for j < len(text) && cshapedDigit(text[j]) {
			j++
		}
		return j
	}
	i = digits(i)
	if i+1 < len(text) && text[i] == '.' && cshapedDigit(text[i+1]) {
		i = digits(i + 1)
	}
	if i < len(text) && (text[i] == 'e' || text[i] == 'E') {
		j := i + 1
		if j < len(text) && (text[j] == '+' || text[j] == '-') {
			j++
		}
		if j < len(text) && cshapedDigit(text[j]) {
			i = digits(j)
		}
	}
	return i
}

// cshapedStatementList is the read's own statements: each text normalized, in the order given.
type cshapedStatementList struct {
	Texts []string
	index map[string]int
}

func cshapedReadStatementList(r io.Reader) (cshapedStatementList, error) {
	list := cshapedStatementList{index: map[string]int{}}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<24)
	for scanner.Scan() {
		text := cshapedNormalizeSQL(scanner.Text())
		if _, dup := list.index[text]; text == "" || dup {
			continue
		}
		list.index[text] = len(list.Texts)
		list.Texts = append(list.Texts, text)
	}
	if err := scanner.Err(); err != nil {
		return list, err
	}
	if len(list.Texts) == 0 {
		return list, errors.New("the statement list holds no statement")
	}
	return list, nil
}

// cshapedStepLine is a Postgres log message of one logged step: its duration in ms, its kind (a
// parse, bind or execute of the extended protocol, or a simple-protocol statement) and, after the
// match, its text.
var cshapedStepLine = regexp.MustCompile(`^duration: ([0-9]+(?:\.[0-9]+)?) ms  (parse|bind|execute|statement)[^:]*: `)

// cshapedLoopWrite matches a statement that only the fill, the sweep or the mark loop sends (refs'
// backlink_fill.go, backlink_sweep.go and backlink_worker.go at the tested head): a write of a
// count's claims, counts, marks or queue, the sweep's marking, the mark loop's take, or the fill's
// or the sweep's start or end. The reporter's and the identity's writes of the definition set other
// columns.
var cshapedLoopWrite = regexp.MustCompile(`\b(insert into|update|delete from) public\.issue_backlink_(count_claims|counts|issue_marks|mark_queue|marks)\b|` +
	`public\.issue_backlink_mark_issues\(|public\.issue_backlink_queue_take\(|\bset (fill_started_at|fill_ended_at|last_sweep_started_at|last_sweep_ended_at) =`)

// cshapedStep is one logged step whose text is one of the list's.
type cshapedStep struct {
	DB      string
	StartUs int64 // the log line's time less the step's duration
	DurUs   int64
	Text    int // its text's place in the list
}

// cshapedLoopStep is one logged step of the fill, the sweep or the mark loop: a step of a
// transaction that sends the count statement or a loop's write, or such a write outside one.
type cshapedLoopStep struct {
	Log     string `json:"log"`
	Line    int    `json:"line"`
	DB      string `json:"db"`
	Pid     string `json:"pid"`
	Kind    string `json:"kind"`
	StartUs int64  `json:"start_us"`
	DurUs   int64  `json:"dur_us"`
	Text    string `json:"text"`
	// Pair is the pair whose span holds the step; CountedFor the read it counted for, if any.
	Pair       int    `json:"pair"`
	CountedFor string `json:"counted_for,omitempty"`
	// step is its place among the list's steps, -1 where its text is none of the list's.
	step int
}

// cshapedStatementLog is what the Postgres logs of the attribution Job's databases hold.
type cshapedStatementLog struct {
	Steps  []cshapedStep
	Loops  []cshapedLoopStep
	Parsed map[string]int // the logged steps of each database
}

// cshapedReadStatementLog reads one Postgres log written with log_line_prefix '%m [%p] %d %e ' into
// the steps of the databases named: each step whose normalized text is one of the list's, and each
// loop step. A statement's continuation lines carry no prefix and join it.
func (s *cshapedStatementLog) read(r io.Reader, name string, dbs map[string]bool, list cshapedStatementList) error {
	if s.Parsed == nil {
		s.Parsed = map[string]int{}
	}
	type tx struct {
		steps []cshapedLoopStep
		loop  bool
	}
	open := map[string]*tx{}
	flush := func(key string) {
		if t := open[key]; t != nil && t.loop {
			s.Loops = append(s.Loops, t.steps...)
		}
		delete(open, key)
	}
	var head []string
	var msg strings.Builder
	line, headLine := 0, 0
	finish := func() error {
		if head == nil {
			return nil
		}
		m := cshapedStepLine.FindStringSubmatch(msg.String())
		if m == nil {
			return nil
		}
		ms, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return fmt.Errorf("%s line %d: duration %q: %w", name, headLine, m[1], err)
		}
		at, err := time.Parse("2006-01-02 15:04:05.999999999 MST", head[1])
		if err != nil {
			return fmt.Errorf("%s line %d: time %q: %w", name, headLine, head[1], err)
		}
		db, pid, kind := head[3], head[2], m[2]
		dur := int64(math.Round(ms * 1000))
		step := cshapedLoopStep{Log: name, Line: headLine, DB: db, Pid: pid, Kind: kind, StartUs: at.UnixMicro() - dur, DurUs: dur, step: -1}
		text := cshapedNormalizeSQL(msg.String()[len(m[0]):])
		s.Parsed[db]++
		if i, ok := list.index[text]; ok {
			step.step = len(s.Steps)
			s.Steps = append(s.Steps, cshapedStep{DB: db, StartUs: step.StartUs, DurUs: dur, Text: i})
		}
		step.Text = text
		if utf8.RuneCountInString(text) > 120 {
			step.Text = string([]rune(text)[:120]) + "…"
		}
		key := db + "|" + pid
		word := strings.Fields(text + " -")[0]
		count := strings.Contains(text, cshapedCountStatementEnd)
		write := cshapedLoopWrite.MatchString(text)
		switch {
		case kind == "statement" && (word == "begin" || strings.HasPrefix(text, "start transaction")):
			flush(key)
			open[key] = &tx{steps: []cshapedLoopStep{step}}
		case open[key] != nil:
			t := open[key]
			t.steps = append(t.steps, step)
			t.loop = t.loop || count || write
			if kind == "statement" && (word == "commit" || word == "end" || word == "abort" || (word == "rollback" && !strings.HasPrefix(text, "rollback to"))) {
				flush(key)
			}
		case write:
			// A count statement outside a transaction is a read's; a loop counts in one.
			s.Loops = append(s.Loops, step)
		}
		return nil
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<16), 1<<26)
	for scanner.Scan() {
		line++
		text := scanner.Text()
		if len(text) > 0 && cshapedDigit(text[0]) {
			if m := cshapedPgLine.FindStringSubmatch(text); m != nil {
				if err := finish(); err != nil {
					return err
				}
				head, headLine = nil, line
				msg.Reset()
				if m[5] == "LOG" && dbs[m[3]] {
					head = m
					msg.WriteString(m[6])
				}
				continue
			}
		}
		if head != nil {
			msg.WriteByte('\n')
			msg.WriteString(text)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := finish(); err != nil {
		return err
	}
	for key := range open {
		flush(key)
	}
	return nil
}

// cshapedAttribDBs names the four databases: each instance's head database and base database.
type cshapedAttribDBs struct{ P1Head, P1Base, P2Head, P2Base string }

// of is the database and instance a side of an assignment's pair reads.
func (d cshapedAttribDBs) of(assignment, side string) (db, instance string, err error) {
	switch assignment + "|" + side {
	case cshapedAssignBB + "|head":
		return d.P1Base, "P1", nil
	case cshapedAssignBB + "|base", cshapedAssignH1 + "|base":
		return d.P2Base, "P2", nil
	case cshapedAssignH1 + "|head":
		return d.P1Head, "P1", nil
	case cshapedAssignH2 + "|head":
		return d.P2Head, "P2", nil
	case cshapedAssignH2 + "|base":
		return d.P1Base, "P1", nil
	}
	return "", "", fmt.Errorf("no database for side %q of assignment %q", side, assignment)
}

// cshapedAttribRead is one read of the minute kind with its window and judged time.
type cshapedAttribRead struct {
	UA        string `json:"ua"`
	Status    int    `json:"status"`
	Windowed  bool   `json:"windowed"`
	FromUs    int64  `json:"from_us,omitempty"`
	ToUs      int64  `json:"to_us,omitempty"`
	JudgedUs  int    `json:"judged_us"`
	Steps     int    `json:"steps"`
	CurlUs    int64  `json:"curl_us"`
	ElapsedMs int    `json:"elapsed_ms"`
	db        string
	instance  string
	read      cshapedRead
}

// ok is whether the read counts toward its instance's 10: it answered 200 and has an access line,
// so a window and a judged time.
func (r *cshapedAttribRead) ok() bool { return r.Status == 200 && r.Windowed }

func cshapedJudged(reads []*cshapedAttribRead) []int {
	var out []int
	for _, r := range reads {
		if r.ok() {
			out = append(out, r.JudgedUs)
		}
	}
	return out
}

// cshapedAssignSteps gives each step to the read it belongs to, and returns that read for each step
// (nil for none): on the read's database, inside its window widened 1 ms each side; where two such
// windows hold it, the read whose window holds it unwidened, else the read whose window's edge is
// nearer, else the earlier read.
func cshapedAssignSteps(reads []*cshapedAttribRead, steps []cshapedStep) []*cshapedAttribRead {
	assigned := make([]*cshapedAttribRead, len(steps))
	byDB := map[string][]*cshapedAttribRead{}
	longest := map[string]int64{}
	for _, r := range reads {
		if r.Windowed {
			byDB[r.db] = append(byDB[r.db], r)
			longest[r.db] = max(longest[r.db], r.ToUs-r.FromUs)
		}
	}
	for db := range byDB {
		slices.SortStableFunc(byDB[db], func(a, b *cshapedAttribRead) int { return cmp.Compare(a.FromUs, b.FromUs) })
	}
	for n, s := range steps {
		on := byDB[s.DB]
		// The first read whose widened window begins after the step's start; any read that holds it
		// begins before that one, and no earlier than the longest window allows.
		end, _ := slices.BinarySearchFunc(on, s.StartUs, func(r *cshapedAttribRead, at int64) int {
			if r.FromUs-cshapedAttribWidenUs > at {
				return 1
			}
			return -1
		})
		var best *cshapedAttribRead
		var bestGap int64
		for i := end - 1; i >= 0 && on[i].FromUs >= s.StartUs-longest[s.DB]-cshapedAttribWidenUs; i-- {
			r := on[i]
			if s.StartUs > r.ToUs+cshapedAttribWidenUs {
				continue
			}
			gap := max(r.FromUs-s.StartUs, s.StartUs-r.ToUs, 0)
			if best == nil || gap < bestGap || (gap == bestGap && r.FromUs <= best.FromUs) {
				best, bestGap = r, gap
			}
		}
		if best != nil {
			best.JudgedUs += int(s.DurUs)
			best.Steps++
			assigned[n] = best
		}
	}
	return assigned
}

type cshapedAttribPair struct {
	Pair       int                  `json:"pair"`
	Block      int                  `json:"block"`
	Assignment string               `json:"assignment"`
	FirstDB    string               `json:"first_db"`
	SecondDB   string               `json:"second_db"`
	First      []*cshapedAttribRead `json:"first"`
	Second     []*cshapedAttribRead `json:"second"`
	FirstP90   int                  `json:"first_p90_us"`
	SecondP90  int                  `json:"second_p90_us"`
	D          int                  `json:"d_us"`
	// Lost says why the pair lost, empty where each instance holds its 10 reads.
	Lost string `json:"lost,omitempty"`
}

type cshapedAttribBlock struct {
	Block   int    `json:"block"`
	DBB     int    `json:"d_bb_us"`
	DH1     int    `json:"d_h1_us"`
	DH2     int    `json:"d_h2_us"`
	O       int    `json:"o_us"`
	C       int    `json:"c_us"`
	Dropped string `json:"dropped,omitempty"`
}

type cshapedAttribSet struct {
	Issue  string               `json:"issue"`
	Form   string               `json:"form"`
	Pairs  []cshapedAttribPair  `json:"pairs"`
	Blocks []cshapedAttribBlock `json:"blocks"`
	Whole  int                  `json:"whole_blocks"`
}

func (s cshapedAttribSet) key() string { return s.Issue + "|" + s.Form }

type cshapedAttribTest struct {
	Blocks  int     `json:"blocks"`
	Nonzero int     `json:"nonzero"`
	P       float64 `json:"p"`
	// Result is whether the test had its 15 blocks; Found whether its p is at most 0.025.
	Result bool `json:"result"`
	Found  bool `json:"found"`
}

type cshapedAttribTolerance struct {
	Instance  string `json:"instance"`
	Reads     int    `json:"reads"`
	P90       int    `json:"p90_us"`
	P50       int    `json:"p50_us"`
	Tolerance int    `json:"tolerance_us"`
}

type cshapedAttribCost struct {
	Blocks    int     `json:"blocks"`
	Result    bool    `json:"result"`
	HL        float64 `json:"hl_us"`
	Low       float64 `json:"ci95_low_us"`
	High      float64 `json:"ci95_high_us"`
	POneSided float64 `json:"p_cost_above_0"`
	Nonzero   int     `json:"nonzero"`
	// Tolerance is the smaller of the two instances' tolerances.
	Tolerance  int                      `json:"tolerance_us"`
	Tolerances []cshapedAttribTolerance `json:"tolerances"`
}

type cshapedAttribNoise struct {
	Instance    string  `json:"instance"`
	Pairs       int     `json:"pairs"`
	FirstReads  int     `json:"first_reads"`
	SecondReads int     `json:"second_reads"`
	P           float64 `json:"p"`
	Exact       bool    `json:"exact"`
	Noisy       bool    `json:"noisy"`
}

type cshapedAttribPooled struct {
	Block int     `json:"block"`
	O     float64 `json:"o_us"`
}

type cshapedAttribution struct {
	Seed           uint64                `json:"seed"`
	Blocks         int                   `json:"blocks"`
	PairsPlanned   int                   `json:"pairs_planned"`
	PairsWithReads int                   `json:"pairs_with_reads"`
	ScheduleEnded  bool                  `json:"schedule_ended"`
	Statements     []string              `json:"statements"`
	StepsParsed    map[string]int        `json:"steps_parsed"`
	StepsListed    int                   `json:"steps_listed"`
	Sets           []cshapedAttribSet    `json:"sets"`
	Pooled         []cshapedAttribPooled `json:"pooled"`
	FailingTest    cshapedAttribTest     `json:"failing_test"`
	PooledTest     cshapedAttribTest     `json:"pooled_test"`
	OffsetMeasured bool                  `json:"offset_measured"`
	Cost           cshapedAttribCost     `json:"cost"`
	Noise          []cshapedAttribNoise  `json:"noise"`
	Loops          []cshapedLoopStep     `json:"loops"`
	Rerun          []string              `json:"rerun"`
}

// cshapedRoundDiv is n/d in whole units, a half away from zero.
func cshapedRoundDiv(n, d int) int {
	if n < 0 {
		return -((-2*n + d) / (2 * d))
	}
	return (2*n + d) / (2 * d)
}

// cshapedAttribute judges the attribution Job: every read's judged time from the steps, each pair's
// d, each block's o_k and c_k for each set, the failing set's and the pooled tests of an offset, the
// head's cost on the failing set, its tolerance, the noise test on each instance, and the loops'
// statements by pair.
func cshapedAttribute(plan cshapedPlan, records []cshapedRead, log cshapedStatementLog, list cshapedStatementList, dbs cshapedAttribDBs) (cshapedAttribution, error) {
	a := cshapedAttribution{Seed: plan.Seed, Blocks: plan.AttributionBlocks, PairsPlanned: plan.Sizes.MinutePairs,
		Statements: list.Texts, StepsParsed: log.Parsed, StepsListed: len(log.Steps)}
	if plan.AttributionBlocks == 0 {
		return a, errors.New("the plan is no attribution plan (cshaped-plan -attribution-blocks)")
	}
	for _, issue := range plan.Issues {
		for _, form := range plan.Forms {
			if _, ok := cshapedAttribSigmaMs[issue+"|"+form]; !ok {
				return a, fmt.Errorf("the rule fixes no σ for the set %s|%s", issue, form)
			}
		}
	}
	if len(plan.Issues)*len(plan.Forms) != len(cshapedAttribSigmaMs) {
		return a, fmt.Errorf("the plan holds %d sets, the rule %d", len(plan.Issues)*len(plan.Forms), len(cshapedAttribSigmaMs))
	}
	assignment := map[int]string{}
	for _, round := range plan.Minute {
		assignment[round.Pair] = round.Assignment
	}
	type instanceKey struct {
		issue, form, side string
		pair              int
	}
	instances := map[instanceKey][]*cshapedAttribRead{}
	var reads []*cshapedAttribRead
	sides := map[int]map[string]bool{}
	for _, rec := range records {
		if rec.Kind != cshapedMinute || rec.StartKind != cshapedMinute {
			continue
		}
		as, ok := assignment[rec.Pair]
		if !ok {
			return a, fmt.Errorf("read %s names pair %d, which the plan does not hold", rec.UA, rec.Pair)
		}
		db, instance, err := dbs.of(as, rec.Side)
		if err != nil {
			return a, fmt.Errorf("read %s: %w", rec.UA, err)
		}
		r := &cshapedAttribRead{UA: rec.UA, Status: rec.Status, CurlUs: rec.CurlUs, ElapsedMs: rec.ElapsedMs, db: db, instance: instance, read: rec}
		if rec.Logged {
			started, err := time.Parse(time.RFC3339Nano, rec.RequestStartedAt)
			if err != nil {
				return a, fmt.Errorf("read %s: its access line's request_started_at: %w", rec.UA, err)
			}
			r.Windowed, r.FromUs = true, started.UnixMicro()
			r.ToUs = r.FromUs + int64(rec.ElapsedMs)*1000
		}
		reads = append(reads, r)
		k := instanceKey{rec.Issue, rec.Form, rec.Side, rec.Pair}
		instances[k] = append(instances[k], r)
		if sides[rec.Pair] == nil {
			sides[rec.Pair] = map[string]bool{}
		}
		sides[rec.Pair][rec.Side] = true
	}
	for _, s := range sides {
		if s["head"] && s["base"] {
			a.PairsWithReads++
		}
	}
	a.ScheduleEnded = a.PairsWithReads == a.PairsPlanned
	assigned := cshapedAssignSteps(reads, log.Steps)

	want := plan.Sizes.MinuteReads
	sets := map[string]*cshapedAttribSet{}
	for _, issue := range plan.Issues {
		for _, form := range plan.Forms {
			set := cshapedAttribSet{Issue: issue, Form: form}
			for p := range plan.Sizes.MinutePairs {
				as := assignment[p]
				firstDB, _, _ := dbs.of(as, "head")
				secondDB, _, _ := dbs.of(as, "base")
				pair := cshapedAttribPair{Pair: p, Block: p / 3, Assignment: as, FirstDB: firstDB, SecondDB: secondDB,
					First: instances[instanceKey{issue, form, "head", p}], Second: instances[instanceKey{issue, form, "base", p}]}
				first, second := cshapedJudged(pair.First), cshapedJudged(pair.Second)
				if len(first) > want || len(second) > want {
					return a, fmt.Errorf("%s|%s pair %d: %d and %d reads, more than the plan's %d", issue, form, p, len(first), len(second), want)
				}
				var short []string
				if len(first) < want {
					short = append(short, fmt.Sprintf("the first side (%s) holds %d reads answering 200 with an access line", firstDB, len(first)))
				}
				if len(second) < want {
					short = append(short, fmt.Sprintf("the second side (%s) holds %d", secondDB, len(second)))
				}
				if len(short) > 0 {
					pair.Lost = strings.Join(short, "; ") + fmt.Sprintf(", fewer than %d", want)
				} else {
					pair.FirstP90, pair.SecondP90 = cshapedNearestRank(first, 90), cshapedNearestRank(second, 90)
					pair.D = pair.FirstP90 - pair.SecondP90
				}
				set.Pairs = append(set.Pairs, pair)
			}
			for k := range plan.AttributionBlocks {
				block := cshapedAttribBlock{Block: k}
				var lost []string
				for _, pair := range set.Pairs[3*k : 3*k+3] {
					if pair.Lost != "" {
						lost = append(lost, fmt.Sprintf("pair %d (%s) lost: %s", pair.Pair, pair.Assignment, pair.Lost))
						continue
					}
					switch pair.Assignment {
					case cshapedAssignBB:
						block.DBB = pair.D
					case cshapedAssignH1:
						block.DH1 = pair.D
					case cshapedAssignH2:
						block.DH2 = pair.D
					}
				}
				if len(lost) > 0 {
					block.Dropped = strings.Join(lost, "; ")
				} else {
					block.O = cshapedRoundDiv(block.DBB+block.DH1-block.DH2, 3)
					block.C = cshapedRoundDiv(block.DH1+block.DH2, 2)
					set.Whole++
				}
				set.Blocks = append(set.Blocks, block)
			}
			a.Sets = append(a.Sets, set)
		}
	}
	for i := range a.Sets {
		sets[a.Sets[i].key()] = &a.Sets[i]
	}
	failing, ok := sets[cshapedAttribFailingIssue+"|"+cshapedAttribFailingForm]
	if !ok {
		return a, fmt.Errorf("the plan holds no failing set %s|%s", cshapedAttribFailingIssue, cshapedAttribFailingForm)
	}

	var failingO []float64
	var failingC []int
	for _, b := range failing.Blocks {
		if b.Dropped == "" {
			failingO = append(failingO, float64(b.O))
			failingC = append(failingC, b.C)
		}
	}
	a.FailingTest = cshapedAttribTestOf(failingO)
	for k := range plan.AttributionBlocks {
		var sum, weights float64
		whole := true
		for _, s := range a.Sets {
			if s.Blocks[k].Dropped != "" {
				whole = false
				break
			}
			sigma := cshapedAttribSigmaMs[s.key()]
			sum += float64(s.Blocks[k].O) / (sigma * sigma)
			weights += 1 / (sigma * sigma)
		}
		if whole {
			a.Pooled = append(a.Pooled, cshapedAttribPooled{Block: k, O: sum / weights})
		}
	}
	pooled := make([]float64, len(a.Pooled))
	for i, p := range a.Pooled {
		pooled[i] = p.O
	}
	a.PooledTest = cshapedAttribTestOf(pooled)
	a.OffsetMeasured = a.FailingTest.Result && (a.FailingTest.Found || (a.PooledTest.Result && a.PooledTest.Found))

	a.Cost = cshapedAttribCost{Blocks: len(failingC), Result: len(failingC) >= cshapedAttribMinBlocks}
	if len(failingC) > 0 {
		a.Cost.HL = cshapedHodgesLehmann(failingC)
		a.Cost.Low, a.Cost.High = cshapedSignedRankInterval(failingC, cshapedAttribConfidence)
		values := make([]float64, len(failingC))
		for i, c := range failingC {
			values[i] = float64(c)
		}
		_, a.Cost.POneSided, a.Cost.Nonzero = cshapedSignedRankTails(values)
	}
	// Each instance's base reads of the failing set: on P1 BB's first side and H2's second, on P2
	// BB's second side and H1's second.
	baseOn := func(instance string, pair cshapedAttribPair) []*cshapedAttribRead {
		if _, at, _ := dbs.of(pair.Assignment, "base"); at == instance {
			return pair.Second
		}
		if pair.Assignment == cshapedAssignBB {
			return pair.First
		}
		return nil
	}
	for _, instance := range []string{"P1", "P2"} {
		var all []int
		var kept [][]int
		for _, pair := range failing.Pairs {
			reads := baseOn(instance, pair)
			if reads == nil {
				continue
			}
			all = append(all, cshapedJudged(reads)...)
			if failing.Blocks[pair.Block].Dropped == "" {
				kept = append(kept, cshapedJudged(reads))
			}
		}
		tol := cshapedAttribTolerance{Instance: instance, Reads: len(all)}
		if len(all) > 0 {
			tol.P90, tol.P50 = cshapedNearestRank(all, 90), cshapedNearestRank(all, 50)
			tol.Tolerance = tol.P90 - tol.P50
		}
		a.Cost.Tolerances = append(a.Cost.Tolerances, tol)
		noise := cshapedAttribNoise{Instance: instance, Pairs: len(kept)}
		var first, second []int
		for i, reads := range kept {
			if i < len(kept)/2 {
				first = append(first, reads...)
			} else {
				second = append(second, reads...)
			}
		}
		noise.FirstReads, noise.SecondReads = len(first), len(second)
		noise.P, noise.Exact = cshapedRankSumP(first, second)
		noise.Noisy = len(kept) >= 2 && noise.P <= cshapedFamilyAlpha/cshapedAttribNoiseM
		a.Noise = append(a.Noise, noise)
	}
	a.Cost.Tolerance = min(a.Cost.Tolerances[0].Tolerance, a.Cost.Tolerances[1].Tolerance)

	a.Loops = cshapedLoopsByPair(log.Loops, reads, assigned)
	if !a.FailingTest.Result {
		a.Rerun = append(a.Rerun, fmt.Sprintf("the failing set has %d whole blocks, fewer than %d: no result, as a Job that ended early", failing.Whole, cshapedAttribMinBlocks))
	}
	if !a.ScheduleEnded {
		a.Rerun = append(a.Rerun, fmt.Sprintf("the schedule did not end: %d of %d pairs read", a.PairsWithReads, a.PairsPlanned))
	}
	for _, n := range a.Noise {
		if n.Noisy {
			a.Rerun = append(a.Rerun, "too noisy on "+n.Instance)
		}
	}
	return a, nil
}

func cshapedAttribTestOf(values []float64) cshapedAttribTest {
	t := cshapedAttribTest{Blocks: len(values), Result: len(values) >= cshapedAttribMinBlocks}
	lower, upper, n := cshapedSignedRankTails(values)
	t.Nonzero, t.P = n, min(1, 2*min(lower, upper))
	t.Found = t.Result && t.P <= cshapedAttribAlpha
	return t
}

// cshapedSignedRankTails is the exact Wilcoxon signed-rank distribution's two tails at the values'
// sum of positive ranks: zeros left out, tied magnitudes at their mean rank, and the null
// distribution the sign assignments of those ranks give.
func cshapedSignedRankTails(values []float64) (lower, upper float64, nonzero int) {
	var abs []float64
	var positive []bool
	for _, v := range values {
		if v != 0 {
			abs = append(abs, math.Abs(v))
			positive = append(positive, v > 0)
		}
	}
	if len(abs) == 0 {
		return 1, 1, 0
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
			if w != 0 {
				next[s] += w / 2
				next[s+r] += w / 2
			}
		}
		dist = next
	}
	for s, w := range dist {
		if s <= observed {
			lower += w
		}
		if s >= observed {
			upper += w
		}
	}
	return min(lower, 1), min(upper, 1), len(abs)
}

// cshapedSignedRankInterval is the exact confidence interval the signed-rank test gives the
// Hodges-Lehmann estimate: the Walsh averages from the k-th smallest to the k-th largest, k the
// smallest count at which the test's null distribution over n untied ranks reaches (1 - conf)/2.
func cshapedSignedRankInterval(values []int, conf float64) (low, high float64) {
	n := len(values)
	walsh := make([]float64, 0, n*(n+1)/2)
	for i := range values {
		for j := i; j < n; j++ {
			walsh = append(walsh, float64(values[i]+values[j])/2)
		}
	}
	slices.Sort(walsh)
	m := len(walsh)
	ways := make([]float64, m+1)
	ways[0] = 1
	for r := 1; r <= n; r++ {
		for s := m; s >= r; s-- {
			ways[s] += ways[s-r]
		}
	}
	all, below, k := math.Pow(2, float64(n)), 0.0, 0
	for ; k <= m; k++ {
		below += ways[k]
		if below/all >= (1-conf)/2 {
			break
		}
	}
	k = max(k, 1)
	return walsh[k-1], walsh[m-k]
}

// cshapedLoopsByPair gives each loop step its pair, the pair whose span holds its start (from the
// end of the previous pair's reads to the end of its own), and the read it counted for, if any.
func cshapedLoopsByPair(loops []cshapedLoopStep, reads, assigned []*cshapedAttribRead) []cshapedLoopStep {
	ends := map[int]int64{}
	for _, r := range reads {
		if r.Windowed {
			ends[r.read.Pair] = max(ends[r.read.Pair], r.ToUs)
		}
	}
	type pairEnd struct {
		pair int
		end  int64
	}
	var order []pairEnd
	for p, end := range ends {
		order = append(order, pairEnd{p, end})
	}
	slices.SortFunc(order, func(a, b pairEnd) int { return cmp.Compare(a.end, b.end) })
	out := slices.Clone(loops)
	for i := range out {
		s := &out[i]
		s.Pair = -1
		for _, pe := range order {
			s.Pair = pe.pair
			if s.StartUs <= pe.end {
				break
			}
		}
		if s.step >= 0 && assigned[s.step] != nil {
			s.CountedFor = assigned[s.step].UA
		}
	}
	return out
}

func cshapedUsFigures(reads []*cshapedAttribRead) string {
	parts := make([]string, len(reads))
	for i, r := range reads {
		judged := "-"
		if r.Windowed {
			judged = strconv.Itoa(r.JudgedUs)
		}
		parts[i] = fmt.Sprintf("%s/%d/%d/%d/%d", judged, r.Steps, r.CurlUs, r.ElapsedMs, r.Status)
	}
	return strings.Join(parts, " ")
}

func (a cshapedAttribution) print(w io.Writer) {
	fmt.Fprintf(w, "ATTRIBUTION-STATEMENTS texts=%d steps_of_the_list=%d", len(a.Statements), a.StepsListed)
	for _, db := range slices.Sorted(maps.Keys(a.StepsParsed)) {
		fmt.Fprintf(w, " steps_logged[%s]=%d", db, a.StepsParsed[db])
	}
	fmt.Fprintln(w)
	for _, s := range a.Sets {
		for _, p := range s.Pairs {
			fmt.Fprintf(w, "ATTRIBUTION-PAIR minute|%s pair=%d block=%d assignment=%s first=%s second=%s first_p90_us=%d second_p90_us=%d d_us=%d lost=%q first=[%s] second=[%s] (each read judged_us/steps/curl_us/elapsed_ms/status)\n",
				s.key(), p.Pair, p.Block, p.Assignment, p.FirstDB, p.SecondDB, p.FirstP90, p.SecondP90, p.D, p.Lost, cshapedUsFigures(p.First), cshapedUsFigures(p.Second))
		}
	}
	for _, s := range a.Sets {
		for _, b := range s.Blocks {
			if b.Dropped != "" {
				fmt.Fprintf(w, "ATTRIBUTION-DROPPED minute|%s block=%d %s\n", s.key(), b.Block, b.Dropped)
				continue
			}
			fmt.Fprintf(w, "ATTRIBUTION-BLOCK minute|%s block=%d d_bb_us=%d d_h1_us=%d d_h2_us=%d o_us=%d c_us=%d\n", s.key(), b.Block, b.DBB, b.DH1, b.DH2, b.O, b.C)
		}
		fmt.Fprintf(w, "ATTRIBUTION-SET minute|%s whole_blocks=%d of %d sigma_ms=%g\n", s.key(), s.Whole, len(s.Blocks), cshapedAttribSigmaMs[s.key()])
	}
	for _, p := range a.Pooled {
		fmt.Fprintf(w, "ATTRIBUTION-POOLED block=%d o_us=%.3f\n", p.Block, p.O)
	}
	test := func(name string, t cshapedAttribTest) {
		verdict := "no-result: fewer than 15 blocks"
		switch {
		case t.Found:
			verdict = "an offset found"
		case t.Result:
			verdict = "no offset found"
		}
		fmt.Fprintf(w, "ATTRIBUTION-OFFSET %s blocks=%d nonzero=%d p=%.6g alpha=%g %s\n", name, t.Blocks, t.Nonzero, t.P, cshapedAttribAlpha, verdict)
	}
	test("failing minute|"+cshapedAttribFailingIssue+"|"+cshapedAttribFailingForm, a.FailingTest)
	test("pooled (blocks whole in all six sets)", a.PooledTest)
	c := a.Cost
	tols := make([]string, len(c.Tolerances))
	for i, t := range c.Tolerances {
		tols[i] = fmt.Sprintf("%s:p90=%d,p50=%d,reads=%d,tolerance=%d", t.Instance, t.P90, t.P50, t.Reads, t.Tolerance)
	}
	fmt.Fprintf(w, "ATTRIBUTION-COST minute|%s|%s blocks=%d result=%t hl_us=%g ci95_us=[%g, %g] p_cost_above_0=%.6g nonzero=%d tolerance_us=%d (%s)\n",
		cshapedAttribFailingIssue, cshapedAttribFailingForm, c.Blocks, c.Result, c.HL, c.Low, c.High, c.POneSided, c.Nonzero, c.Tolerance, strings.Join(tols, " "))
	for _, s := range a.Sets {
		if s.key() == cshapedAttribFailingIssue+"|"+cshapedAttribFailingForm {
			continue
		}
		var cs []int
		for _, b := range s.Blocks {
			if b.Dropped == "" {
				cs = append(cs, b.C)
			}
		}
		fmt.Fprintf(w, "ATTRIBUTION-FIGURE minute|%s c_us=[%s] (a figure; decides nothing)\n", s.key(), cshapedInts(cs))
	}
	for _, n := range a.Noise {
		fmt.Fprintf(w, "ATTRIBUTION-NOISE minute|%s|%s instance=%s kept_pairs=%d first_reads=%d second_reads=%d p=%.6g exact=%t alpha=%.6g noisy=%t\n",
			cshapedAttribFailingIssue, cshapedAttribFailingForm, n.Instance, n.Pairs, n.FirstReads, n.SecondReads, n.P, n.Exact, cshapedFamilyAlpha/cshapedAttribNoiseM, n.Noisy)
	}
	perPair := map[int]int{}
	for _, l := range a.Loops {
		perPair[l.Pair]++
		fmt.Fprintf(w, "ATTRIBUTION-LOOP pair=%d %s:%d db=%s pid=%s %s start_us=%d dur_us=%d counted_for=%s text=%q\n",
			l.Pair, l.Log, l.Line, l.DB, l.Pid, l.Kind, l.StartUs, l.DurUs, cmp.Or(l.CountedFor, "none"), l.Text)
	}
	counts := make([]string, 0, a.PairsPlanned)
	for p := range a.PairsPlanned {
		counts = append(counts, fmt.Sprintf("%d:%d", p, perPair[p]))
	}
	fmt.Fprintf(w, "ATTRIBUTION-LOOPS statements=%d by pair=[%s] (the fill's, the sweep's and the mark loop's; the head's worker is off)\n", len(a.Loops), strings.Join(counts, " "))
	offset := "no offset measured: v29 stands"
	switch {
	case !a.FailingTest.Result:
		offset = "no result"
	case a.OffsetMeasured:
		offset = "an offset measured: v30"
	}
	fmt.Fprintf(w, "ATTRIBUTION-DECISION seed=%d pairs=%d of %d schedule_ended=%t offset=%q cost_hl_us=%g ci95_us=[%g, %g] p_cost_above_0=%.6g tolerance_us=%d rerun=[%s]\n",
		a.Seed, a.PairsWithReads, a.PairsPlanned, a.ScheduleEnded, offset, c.HL, c.Low, c.High, c.POneSided, c.Tolerance, strings.Join(a.Rerun, "; "))
}

func runCshapedAttribution(args []string) error {
	fs := flag.NewFlagSet("cshaped-attribution", flag.ExitOnError)
	planPath := fs.String("plan", "", "the attribution plan (required)")
	readsPath := fs.String("reads", "", "the read records (required)")
	listPath := fs.String("statements", "", "the read's own statements, one text a line (required)")
	p1Head := fs.String("p1-head", "live", "P1's head database")
	p1Base := fs.String("p1-base", "base_a", "P1's base database")
	p2Head := fs.String("p2-head", "head_b", "P2's head database")
	p2Base := fs.String("p2-base", "live_b", "P2's base database")
	out := fs.String("out", "", "where the judgement is written as JSON")
	var logs []string
	fs.Func("pg-log", "a Postgres log of either instance with its statements logged (give each)", func(s string) error {
		logs = append(logs, s)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *planPath == "" || *readsPath == "" || *listPath == "" || len(logs) == 0 {
		return errors.New("-plan, -reads, -statements and -pg-log are required")
	}
	var plan cshapedPlan
	if err := cshapedReadJSON(*planPath, &plan); err != nil {
		return err
	}
	reads, err := cshapedReadJSONLines[cshapedRead](*readsPath)
	if err != nil {
		return err
	}
	f, err := os.Open(*listPath)
	if err != nil {
		return err
	}
	list, err := cshapedReadStatementList(f)
	f.Close()
	if err != nil {
		return fmt.Errorf("%s: %w", *listPath, err)
	}
	dbs := cshapedAttribDBs{P1Head: *p1Head, P1Base: *p1Base, P2Head: *p2Head, P2Base: *p2Base}
	names := map[string]bool{dbs.P1Head: true, dbs.P1Base: true, dbs.P2Head: true, dbs.P2Base: true}
	if len(names) != 4 {
		return errors.New("the four databases need four names: a step's database names its instance")
	}
	var log cshapedStatementLog
	for _, path := range logs {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		err = log.read(f, path, names, list)
		f.Close()
		if err != nil {
			return err
		}
	}
	a, err := cshapedAttribute(plan, reads, log, list, dbs)
	if err != nil {
		return err
	}
	a.print(os.Stdout)
	if *out != "" {
		data, err := json.MarshalIndent(a, "", " ")
		if err != nil {
			return err
		}
		return os.WriteFile(*out, append(data, '\n'), 0o644)
	}
	return nil
}

// runCshapedStatementList writes the attribution Job's statement list, each text of -texts (one a
// line) normalized, and prints for each the trace lines (a live trace's "<calls> <total ms> <mean ms>
// <text cut at 200 characters>") whose normalized text begins it, a cut text's last word left out.
func runCshapedStatementList(args []string) error {
	fs := flag.NewFlagSet("cshaped-statement-list", flag.ExitOnError)
	textsPath := fs.String("texts", "", "the read's statements as logged, one a line (required)")
	out := fs.String("out", "", "where the list is written (required)")
	var traces []string
	fs.Func("trace", "a trace file of the record (repeat)", func(s string) error {
		traces = append(traces, s)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *textsPath == "" || *out == "" {
		return errors.New("-texts and -out are required")
	}
	f, err := os.Open(*textsPath)
	if err != nil {
		return err
	}
	list, err := cshapedReadStatementList(f)
	f.Close()
	if err != nil {
		return err
	}
	type traceLine struct {
		at, calls, total, mean string
		prefix                 string
	}
	var lines []traceLine
	for _, path := range traces {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			cols := strings.SplitN(line, " ", 4)
			if len(cols) != 4 {
				continue
			}
			prefix := cshapedNormalizeSQL(cols[3])
			if utf8.RuneCountInString(cols[3]) >= 200 {
				if cut := strings.LastIndexByte(prefix, ' '); cut >= 0 {
					prefix = prefix[:cut]
				}
			}
			lines = append(lines, traceLine{fmt.Sprintf("%s:%d", path[strings.LastIndexByte(path, '/')+1:], i+1), cols[0], cols[1], cols[2], prefix})
		}
	}
	var b strings.Builder
	traced := 0
	for n, text := range list.Texts {
		b.WriteString(text + "\n")
		var hits []traceLine
		for _, l := range lines {
			if strings.HasPrefix(text, l.prefix) {
				hits = append(hits, l)
			}
		}
		if len(hits) > 0 {
			traced++
		}
		shown := text
		if utf8.RuneCountInString(shown) > 160 {
			shown = string([]rune(shown)[:160]) + "…"
		}
		fmt.Printf("STATEMENT %d trace_lines=%d sha256=%s text=%q\n", n+1, len(hits), cshapedSha256(text)[:12], shown)
		for _, h := range hits {
			fmt.Printf("STATEMENT-TRACE %d %s calls=%s total_ms=%s mean_ms=%s\n", n+1, h.at, h.calls, h.total, h.mean)
		}
	}
	if err := os.WriteFile(*out, []byte(b.String()), 0o644); err != nil {
		return err
	}
	fmt.Printf("STATEMENT-LIST texts=%d with_a_trace_line=%d of_trace_lines=%d out=%s sha256=%s\n", len(list.Texts), traced, len(lines), *out, cshapedSha256(b.String()))
	return nil
}

func cshapedSha256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
