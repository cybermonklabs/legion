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
	// The head's and the base's issue row statements both begin so: a backend that runs one inside a
	// read's window is a read's connection, and a count statement on any other backend is a loop's.
	cshapedIssueRowStatementStart = "with recursive subjects as ("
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

// cshapedStep is one logged step on one of the four databases.
type cshapedStep struct {
	DB      string
	Pid     int
	StartUs int64 // the log line's time less the step's duration
	DurUs   int64
	Text    int // its text's place in the list, -1 where it is none of the list's
	// Kind is parse, bind, execute or statement (simple protocol), one of cshapedStepKinds' own
	// strings, so a step holds no slice of its log line.
	Kind string
	// Exec is whether the step ran a statement, as db_calls counts them: an execute of the extended
	// protocol or a simple-protocol statement, not a parse or a bind. Row is whether its text is one
	// of the list's issue row statements.
	Exec, Row bool
}

var cshapedStepKinds = map[string]string{"parse": "parse", "bind": "bind", "execute": "execute", "statement": "statement"}

// cshapedLoopStep is one logged step that may be the fill's, the sweep's or the mark loop's: a step
// of a transaction that sends the count statement or a loop's write, or such a statement outside
// one. cshapedLoopsByPair keeps those that are a loop's.
type cshapedLoopStep struct {
	Log     string `json:"log"`
	Line    int    `json:"line"`
	DB      string `json:"db"`
	Pid     int    `json:"pid"`
	Kind    string `json:"kind"`
	StartUs int64  `json:"start_us"`
	DurUs   int64  `json:"dur_us"`
	Text    string `json:"text"`
	// Pair is the pair whose span holds the step; CountedFor the read it counted for, if any.
	Pair       int    `json:"pair"`
	CountedFor string `json:"counted_for,omitempty"`
	// step is its place among the steps; count and write whether its transaction, or the step alone
	// outside one, sends the count statement and a loop's write.
	step         int
	count, write bool
}

// cshapedStatementLog is what the Postgres logs of the attribution Job's databases hold.
type cshapedStatementLog struct {
	Steps  []cshapedStep
	Loops  []cshapedLoopStep
	Parsed map[string]int // the logged steps of each database
	reuse  *cshapedReuseLog
}

// cshapedReadStatementLog reads one Postgres log written with log_line_prefix '%m [%p] %d %e ' into
// the steps of the databases named, each with its normalized text's place in the list, and the
// steps that may be a loop's. A statement's continuation lines carry no prefix and join it.
func (s *cshapedStatementLog) read(r io.Reader, name string, dbs map[string]bool, list cshapedStatementList) error {
	if s.Parsed == nil {
		s.Parsed = map[string]int{}
	}
	// A step keeps its database's name from here, not a slice of its log line, which it would hold.
	names := make(map[string]string, len(dbs))
	for db := range dbs {
		names[db] = db
	}
	type backend struct {
		db  string
		pid int
	}
	type tx struct {
		steps        []cshapedLoopStep
		count, write bool
	}
	open := map[backend]*tx{}
	var prepared map[cshapedReuseKey]cshapedReuseState
	if s.reuse != nil {
		prepared = map[cshapedReuseKey]cshapedReuseState{}
	}
	flush := func(key backend) {
		if t := open[key]; t != nil && (t.count || t.write) {
			for _, step := range t.steps {
				step.count, step.write = t.count, t.write
				s.Loops = append(s.Loops, step)
			}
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
		pid, err := strconv.Atoi(head[2])
		if err != nil {
			return fmt.Errorf("%s line %d: pid %q: %w", name, headLine, head[2], err)
		}
		db, kind := names[head[3]], m[2]
		dur := int64(math.Round(ms * 1000))
		text := cshapedNormalizeSQL(msg.String()[len(m[0]):])
		s.Parsed[db]++
		started := at.UnixMicro() - dur
		i, listed := list.index[text]
		if !listed {
			i = -1
		}
		step := cshapedLoopStep{Log: name, Line: headLine, DB: db, Pid: pid, Kind: kind, StartUs: started, DurUs: dur, Text: text, step: len(s.Steps)}
		s.Steps = append(s.Steps, cshapedStep{DB: db, Pid: pid, StartUs: started, DurUs: dur, Text: i, Kind: cshapedStepKinds[kind],
			Exec: kind == "execute" || kind == "statement", Row: listed && strings.HasPrefix(text, cshapedIssueRowStatementStart)})
		if s.reuse != nil {
			preparedName := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(m[0], "duration: "+m[1]+" ms  "+kind), ": "))
			s.reuse.add(prepared, name, headLine, db, pid, preparedName, cshapedStepKinds[kind], text, i, len(s.Steps)-1, at.UnixMicro(), started, dur)
		}
		if utf8.RuneCountInString(text) > 120 {
			step.Text = string([]rune(text)[:120]) + "…"
		}
		key := backend{db, pid}
		word := strings.Fields(text + " -")[0]
		count := strings.Contains(text, cshapedCountStatementEnd)
		write := cshapedLoopWrite.MatchString(text)
		// pgx's Begin and Commit send a simple-protocol statement; a batch or a Query sends begin and
		// commit through the extended protocol, logged as an execute (the servers' batches do).
		control := kind == "statement" || kind == "execute"
		switch {
		case control && (word == "begin" || strings.HasPrefix(text, "start transaction")):
			flush(key)
			open[key] = &tx{steps: []cshapedLoopStep{step}}
		case open[key] != nil:
			t := open[key]
			t.steps = append(t.steps, step)
			t.count, t.write = t.count || count, t.write || write
			if control && (word == "commit" || word == "end" || word == "abort" || (word == "rollback" && !strings.HasPrefix(text, "rollback to"))) {
				flush(key)
			}
		case count || write:
			step.count, step.write = count, write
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
	Execs     int    `json:"execs"`
	DbCalls   int    `json:"db_calls"`
	Unlisted  int    `json:"unlisted_steps"`
	CurlUs    int64  `json:"curl_us"`
	ElapsedMs int    `json:"elapsed_ms"`
	db        string
	instance  string
	read      cshapedRead
	// conns is its own connections: the backends that ran its issue row statement.
	conns []int
}

// ok is whether the read counts toward its instance's 10: it answered 200, has an access line, so a
// window, and its matched execute steps are as many as its access line's db_calls, so its judged
// time is whole.
func (r *cshapedAttribRead) ok() bool { return r.Status == 200 && r.Windowed && r.Execs == r.DbCalls }

func cshapedJudged(reads []*cshapedAttribRead) []int {
	var out []int
	for _, r := range reads {
		if r.ok() {
			out = append(out, r.JudgedUs)
		}
	}
	return out
}

// cshapedWindows is reads by the start of their windows, to find those whose window, widened 1 ms
// each side, holds a step's start.
type cshapedWindows struct {
	reads   []*cshapedAttribRead
	longest int64
}

func (w *cshapedWindows) add(r *cshapedAttribRead) {
	w.reads = append(w.reads, r)
	w.longest = max(w.longest, r.ToUs-r.FromUs)
}

func (w *cshapedWindows) sort() {
	slices.SortStableFunc(w.reads, func(a, b *cshapedAttribRead) int { return cmp.Compare(a.FromUs, b.FromUs) })
}

// holding visits each read whose widened window holds at, the latest window first.
func (w *cshapedWindows) holding(at int64, visit func(*cshapedAttribRead)) {
	// The first read whose widened window begins after at; any read that holds it begins before that
	// one, and no earlier than the longest window allows.
	end, _ := slices.BinarySearchFunc(w.reads, at, func(r *cshapedAttribRead, at int64) int {
		if r.FromUs-cshapedAttribWidenUs > at {
			return 1
		}
		return -1
	})
	for i := end - 1; i >= 0 && w.reads[i].FromUs >= at-w.longest-cshapedAttribWidenUs; i-- {
		if at <= w.reads[i].ToUs+cshapedAttribWidenUs {
			visit(w.reads[i])
		}
	}
}

// cshapedAssignSteps gives each step of a listed text to the read it belongs to, and returns that
// read for each step (nil for none): on the read's database, inside its window widened 1 ms each
// side; where two such windows hold it, the read whose window holds it unwidened, else the read
// whose window's edge is nearer, else the earlier read.
func cshapedAssignSteps(reads []*cshapedAttribRead, steps []cshapedStep) []*cshapedAttribRead {
	assigned := make([]*cshapedAttribRead, len(steps))
	byDB := map[string]*cshapedWindows{}
	for _, r := range reads {
		if r.Windowed {
			if byDB[r.db] == nil {
				byDB[r.db] = &cshapedWindows{}
			}
			byDB[r.db].add(r)
		}
	}
	for _, w := range byDB {
		w.sort()
	}
	for n, s := range steps {
		w := byDB[s.DB]
		if s.Text < 0 || w == nil {
			continue
		}
		var best *cshapedAttribRead
		var bestGap int64
		w.holding(s.StartUs, func(r *cshapedAttribRead) {
			gap := max(r.FromUs-s.StartUs, s.StartUs-r.ToUs, 0)
			if best == nil || gap < bestGap || (gap == bestGap && r.FromUs <= best.FromUs) {
				best, bestGap = r, gap
			}
		})
		if best != nil {
			best.JudgedUs += int(s.DurUs)
			best.Steps++
			if s.Exec {
				best.Execs++
			}
			if s.Row && !slices.Contains(best.conns, s.Pid) {
				best.conns = append(best.conns, s.Pid)
			}
			assigned[n] = best
		}
	}
	return assigned
}

// cshapedBackend is a Postgres backend: its database and process.
type cshapedBackend struct {
	db  string
	pid int
}

// cshapedConnWindows is each read connection's reads: the backends that ran a read's issue row
// statement inside its window, each with the windows of the reads it served.
func cshapedConnWindows(reads []*cshapedAttribRead) map[cshapedBackend]*cshapedWindows {
	on := map[cshapedBackend]*cshapedWindows{}
	for _, r := range reads {
		for _, pid := range r.conns {
			k := cshapedBackend{r.db, pid}
			if on[k] == nil {
				on[k] = &cshapedWindows{}
			}
			on[k].add(r)
		}
	}
	for _, w := range on {
		w.sort()
	}
	return on
}

// cshapedCountUnlisted gives each read the number of logged steps of no listed text that started
// inside its widened window on one of its connections: a figure that gates nothing, since the
// identity timer can borrow a read's connection between its statements.
func cshapedCountUnlisted(reads []*cshapedAttribRead, steps []cshapedStep) {
	on := cshapedConnWindows(reads)
	for _, s := range steps {
		if w := on[cshapedBackend{s.DB, s.Pid}]; s.Text < 0 && w != nil {
			w.holding(s.StartUs, func(r *cshapedAttribRead) { r.Unlisted++ })
		}
	}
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
	Block int `json:"block"`
	DBB   int `json:"d_bb_us"`
	DH1   int `json:"d_h1_us"`
	DH2   int `json:"d_h2_us"`
	// O6 and C6 are o_k and c_k exactly, in sixths of a microsecond.
	O6      int    `json:"o_sixths_us"`
	C6      int    `json:"c_sixths_us"`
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
	// Result is whether the test gives a result: its 15 blocks, in a Job that does not run again;
	// Found whether it does and its p is at most 0.025.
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
	Blocks int  `json:"blocks"`
	Result bool `json:"result"`
	// Estimate is null in a Job that gives no cost result.
	Estimate *cshapedAttribCostEstimate `json:"estimate"`
	// Tolerance is the smaller of the two instances' tolerances.
	Tolerance  int                      `json:"tolerance_us"`
	Tolerances []cshapedAttribTolerance `json:"tolerances"`
}

type cshapedAttribCostEstimate struct {
	HL float64 `json:"hl_us"`
	// Low and High are the 95% interval's ends, null on a side where the test refuses no shift.
	Low       *float64        `json:"ci95_low_us"`
	High      *float64        `json:"ci95_high_us"`
	Interval  cshapedInterval `json:"ci95"`
	POneSided float64         `json:"p_cost_above_0"`
	Nonzero   int             `json:"nonzero"`
	// hl24 is the estimate in 24ths of a microsecond, exact.
	hl24 int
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
	// reads and assigned are the judge's reads and, for each logged step, the read it gave the step
	// (nil for none), which the per-text split reuses.
	reads, assigned []*cshapedAttribRead
}

// cshapedAttribBoundary is what the Job script's BOUNDARY line says of the boundary before a pair:
// whether autovacuum went quiet before the pair's servers started, and how long it waited.
type cshapedAttribBoundary struct {
	Quiet  bool
	Waited string
}

// cshapedReadBoundaries reads the BOUNDARY lines the Job script writes, one before each pair.
func cshapedReadBoundaries(r io.Reader) (map[int]cshapedAttribBoundary, error) {
	out := map[int]cshapedAttribBoundary{}
	scanner := bufio.NewScanner(r)
	for n := 1; scanner.Scan(); n++ {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		if fields[0] != "BOUNDARY" {
			return out, fmt.Errorf("line %d is no BOUNDARY line", n)
		}
		pair, quiet := "", ""
		var b cshapedAttribBoundary
		for _, f := range fields[1:] {
			switch k, v, _ := strings.Cut(f, "="); k {
			case "pair":
				pair = v
			case "waited":
				b.Waited = v
			case "quiet":
				quiet = v
			}
		}
		p, err := strconv.Atoi(pair)
		if err != nil || (quiet != "yes" && quiet != "no") {
			return out, fmt.Errorf("line %d: pair %q quiet %q", n, pair, quiet)
		}
		if _, dup := out[p]; dup {
			return out, fmt.Errorf("line %d: a second BOUNDARY line for pair %d", n, p)
		}
		b.Quiet = quiet == "yes"
		out[p] = b
	}
	return out, scanner.Err()
}

// cshapedAttribute judges the attribution Job: every read's judged time from the steps, each pair's
// d, each block's o_k and c_k for each set, the failing set's and the pooled tests of an offset, the
// head's cost on the failing set, its tolerance, the noise test on each instance, and the loops'
// statements by pair.
func cshapedAttribute(plan cshapedPlan, records []cshapedRead, log cshapedStatementLog, list cshapedStatementList, dbs cshapedAttribDBs,
	boundaries map[int]cshapedAttribBoundary,
) (cshapedAttribution, error) {
	a := cshapedAttribution{Seed: plan.Seed, Blocks: plan.AttributionBlocks, PairsPlanned: plan.Sizes.MinutePairs,
		Statements: list.Texts, StepsParsed: log.Parsed}
	for _, s := range log.Steps {
		if s.Text >= 0 {
			a.StepsListed++
		}
	}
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
		r := &cshapedAttribRead{UA: rec.UA, Status: rec.Status, DbCalls: rec.DbCalls, CurlUs: rec.CurlUs, ElapsedMs: rec.ElapsedMs, db: db, instance: instance, read: rec}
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
	for _, p := range slices.Sorted(maps.Keys(sides)) {
		if sides[p]["head"] && sides[p]["base"] {
			a.PairsWithReads++
		}
		if _, ok := boundaries[p]; !ok {
			return a, fmt.Errorf("pair %d has reads but no BOUNDARY line", p)
		}
	}
	a.ScheduleEnded = a.PairsWithReads == a.PairsPlanned
	assigned := cshapedAssignSteps(reads, log.Steps)
	cshapedCountUnlisted(reads, log.Steps)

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
					short = append(short, fmt.Sprintf("the first side (%s) holds %d reads answering 200 with an access line and as many execute steps as db_calls", firstDB, len(first)))
				}
				if len(second) < want {
					short = append(short, fmt.Sprintf("the second side (%s) holds %d", secondDB, len(second)))
				}
				switch b, ok := boundaries[p]; {
				case ok && !b.Quiet:
					pair.Lost = fmt.Sprintf("autovacuum not quiet: its boundary waited %s and the pair started anyway", b.Waited)
				case len(short) > 0:
					pair.Lost = strings.Join(short, "; ") + fmt.Sprintf(", fewer than %d", want)
				default:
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
					block.O6 = 2 * (block.DBB + block.DH1 - block.DH2)
					block.C6 = 3 * (block.DH1 + block.DH2)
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
			failingO = append(failingO, float64(b.O6))
			failingC = append(failingC, b.C6)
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
			sum += float64(s.Blocks[k].O6) / 6 / (sigma * sigma)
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

	a.Cost = cshapedAttribCost{Blocks: len(failingC)}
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
	a.reads, a.assigned = reads, assigned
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
	// A Job that runs again gives no result: no offset verdict, no offset decision and no cost.
	again := len(a.Rerun) > 0
	a.OffsetMeasured = !again && a.FailingTest.Result && (a.FailingTest.Found || (a.PooledTest.Result && a.PooledTest.Found))
	if again {
		for _, t := range []*cshapedAttribTest{&a.FailingTest, &a.PooledTest} {
			t.Result, t.Found = false, false
		}
	}
	a.Cost.Result = !again && len(failingC) >= cshapedAttribMinBlocks
	if a.Cost.Result {
		a.Cost.Estimate = cshapedAttribCostOf(failingC)
	}
	return a, nil
}

// cshapedAttribCostOf is the cost's estimate from the failing set's c_k, in sixths of a microsecond:
// the Hodges-Lehmann estimate, its 95% interval and the one-sided p of a cost above 0.
func cshapedAttribCostOf(c6 []int) *cshapedAttribCostEstimate {
	e := &cshapedAttribCostEstimate{hl24: cshapedAttribHL24(c6)}
	e.HL = float64(e.hl24) / 24
	e.Interval = cshapedAttribInterval(c6, cshapedAttribConfidence)
	if iv := e.Interval; iv.Kept && iv.LowOK {
		low := float64(iv.Low24) / 24
		e.Low = &low
	}
	if iv := e.Interval; iv.Kept && iv.HighOK {
		high := float64(iv.High24) / 24
		e.High = &high
	}
	values := make([]float64, len(c6))
	for i, c := range c6 {
		values[i] = float64(c)
	}
	_, e.POneSided, e.Nonzero = cshapedSignedRankTails(values)
	return e
}

func cshapedAttribTestOf(values []float64) cshapedAttribTest {
	t := cshapedAttribTest{Blocks: len(values), Result: len(values) >= cshapedAttribMinBlocks}
	t.P, t.Nonzero = cshapedSignedRankP(values)
	t.Found = t.Result && t.P <= cshapedAttribAlpha
	return t
}

// cshapedSignedRankP is the exact two-sided Wilcoxon signed-rank p of the values, zeros left out and
// tied magnitudes at their mean rank: twice the smaller tail.
func cshapedSignedRankP(values []float64) (p float64, nonzero int) {
	lower, upper, n := cshapedSignedRankTails(values)
	return min(1, 2*min(lower, upper)), n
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

// cshapedAttribHL24 is the Hodges-Lehmann estimate of c6, given in sixths of a microsecond: the
// median of its Walsh averages, exactly, in 24ths of a microsecond.
func cshapedAttribHL24(c6 []int) int {
	sums := make([]int, 0, len(c6)*(len(c6)+1)/2)
	for i := range c6 {
		for j := i; j < len(c6); j++ {
			sums = append(sums, c6[i]+c6[j])
		}
	}
	slices.Sort(sums)
	m := len(sums)
	if m%2 == 1 {
		return 2 * sums[m/2]
	}
	return sums[m/2-1] + sums[m/2]
}

// cshapedInterval is a confidence interval by inverting a test, its ends in 24ths of a microsecond.
type cshapedInterval struct {
	Low24  int `json:"low_24ths_us"`
	High24 int `json:"high_24ths_us"`
	// LowOK and HighOK are false where the test refuses no shift on that side; Kept is whether it
	// keeps any shift; Convex whether it keeps every shift tried between the ends.
	LowOK  bool `json:"low_bounded"`
	HighOK bool `json:"high_bounded"`
	Kept   bool `json:"kept"`
	Convex bool `json:"convex"`
}

// cshapedAttribInterval is the cost's interval at conf: every shift δ at which the offset tests'
// signed-rank test of c_k − δ (two-sided, exact, zeros left out, tied magnitudes at their mean rank)
// gives p > 1 − conf. The test's p changes only at the Walsh averages, so it is tried at each, between
// each two and beyond both ends. c6 is in sixths of a microsecond; in 24ths every average and every
// midpoint between two is whole.
func cshapedAttribInterval(c6 []int, conf float64) cshapedInterval {
	x := make([]int, len(c6))
	for i, c := range c6 {
		x[i] = 4 * c
	}
	var averages []int
	for i := range x {
		for j := i; j < len(x); j++ {
			averages = append(averages, (x[i]+x[j])/2)
		}
	}
	slices.Sort(averages)
	averages = slices.Compact(averages)
	// shifts[0] lies below every average and the last above; an odd index is an average, an even
	// one between it and the next.
	shifts := []int{averages[0] - 2}
	for i, v := range averages {
		shifts = append(shifts, v)
		if i+1 < len(averages) {
			shifts = append(shifts, (v+averages[i+1])/2)
		}
	}
	shifts = append(shifts, averages[len(averages)-1]+2)
	kept := make([]bool, len(shifts))
	values := make([]float64, len(x))
	first, last := -1, -1
	for k, d := range shifts {
		for i, v := range x {
			values[i] = float64(v - d)
		}
		if p, _ := cshapedSignedRankP(values); p > 1-conf {
			kept[k] = true
			if first < 0 {
				first = k
			}
			last = k
		}
	}
	iv := cshapedInterval{Kept: first >= 0, Convex: true}
	if !iv.Kept {
		return iv
	}
	for k := first; k <= last; k++ {
		iv.Convex = iv.Convex && kept[k]
	}
	switch {
	case first == 0:
	case first%2 == 1:
		iv.Low24, iv.LowOK = shifts[first], true
	default:
		iv.Low24, iv.LowOK = shifts[first-1], true
	}
	switch {
	case last == len(shifts)-1:
	case last%2 == 1:
		iv.High24, iv.HighOK = shifts[last], true
	default:
		iv.High24, iv.HighOK = shifts[last+1], true
	}
	return iv
}

// cshapedFrac is n/d microseconds exactly: the whole part and any fraction, as 233+1/3 or -1-1/6.
func cshapedFrac(n, d int) string {
	sign, join := "", "+"
	if n < 0 {
		sign, join, n = "-", "-", -n
	}
	whole, rest := n/d, n%d
	if rest == 0 {
		return sign + strconv.Itoa(whole)
	}
	g, b := rest, d
	for b != 0 {
		g, b = b, g%b
	}
	if whole == 0 {
		return fmt.Sprintf("%s%d/%d", sign, rest/g, d/g)
	}
	return fmt.Sprintf("%s%d%s%d/%d", sign, whole, join, rest/g, d/g)
}

// cshapedLoopsByPair keeps the steps that are a loop's: those of a transaction, or alone outside
// one, that send a loop's write, and those that send the count statement outside the windows of
// the reads whose connection their backend is (a backend that ran a read's issue row statement
// inside its window is that read's connection inside its window only). It gives each its pair, the
// pair whose span holds its start (from the end of the previous pair's reads to the end of its
// own), and the read it counted for, if any.
func cshapedLoopsByPair(loops []cshapedLoopStep, reads, assigned []*cshapedAttribRead) []cshapedLoopStep {
	on := cshapedConnWindows(reads)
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
	var out []cshapedLoopStep
	for _, s := range loops {
		if w := on[cshapedBackend{s.DB, s.Pid}]; !s.write && w != nil {
			read := false
			w.holding(s.StartUs, func(*cshapedAttribRead) { read = true })
			if read {
				continue
			}
		}
		s.Pair = -1
		for _, pe := range order {
			s.Pair = pe.pair
			if s.StartUs <= pe.end {
				break
			}
		}
		if r := assigned[s.step]; r != nil {
			s.CountedFor = r.UA
		}
		out = append(out, s)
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
		parts[i] = fmt.Sprintf("%s/%d/%d/%d/%d/%d/%d/%d", judged, r.Steps, r.Execs, r.DbCalls, r.Unlisted, r.CurlUs, r.ElapsedMs, r.Status)
	}
	return strings.Join(parts, " ")
}

// cshapedSixths is values, in sixths of a microsecond, as exact microseconds.
func cshapedSixths(values []int) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = cshapedFrac(v, 6)
	}
	return strings.Join(parts, ",")
}

func (iv cshapedInterval) String() string {
	if !iv.Kept {
		return "none"
	}
	low, high := "-inf", "+inf"
	if iv.LowOK {
		low = cshapedFrac(iv.Low24, 24)
	}
	if iv.HighOK {
		high = cshapedFrac(iv.High24, 24)
	}
	if !iv.Convex {
		return "[" + low + ", " + high + "] (some shifts between refused)"
	}
	return "[" + low + ", " + high + "]"
}

func (a cshapedAttribution) print(w io.Writer) {
	fmt.Fprintf(w, "ATTRIBUTION-STATEMENTS texts=%d steps_of_the_list=%d", len(a.Statements), a.StepsListed)
	for _, db := range slices.Sorted(maps.Keys(a.StepsParsed)) {
		fmt.Fprintf(w, " steps_logged[%s]=%d", db, a.StepsParsed[db])
	}
	fmt.Fprintln(w)
	type tally struct{ reads, windowed, matched, fewer, more, withUnlisted, unlisted int }
	var sides [2]tally
	for _, s := range a.Sets {
		for _, p := range s.Pairs {
			fmt.Fprintf(w, "ATTRIBUTION-PAIR minute|%s pair=%d block=%d assignment=%s first=%s second=%s first_p90_us=%d second_p90_us=%d d_us=%d lost=%q first=[%s] second=[%s] (each read judged_us/steps/execs/db_calls/unlisted/curl_us/elapsed_ms/status)\n",
				s.key(), p.Pair, p.Block, p.Assignment, p.FirstDB, p.SecondDB, p.FirstP90, p.SecondP90, p.D, p.Lost, cshapedUsFigures(p.First), cshapedUsFigures(p.Second))
			for i, reads := range [][]*cshapedAttribRead{p.First, p.Second} {
				t := &sides[i]
				for _, r := range reads {
					t.reads++
					if !r.Windowed {
						continue
					}
					t.windowed++
					switch {
					case r.Execs < r.DbCalls:
						t.fewer++
					case r.Execs > r.DbCalls:
						t.more++
					default:
						t.matched++
					}
					if r.Unlisted > 0 {
						t.withUnlisted++
					}
					t.unlisted += r.Unlisted
				}
			}
		}
	}
	for i, side := range []string{"first", "second"} {
		t := sides[i]
		fmt.Fprintf(w, "ATTRIBUTION-READS side=%s reads=%d with_access_line=%d execs_as_db_calls=%d fewer_execs=%d more_execs=%d with_unlisted_steps=%d unlisted_steps=%d (unlisted: steps of no listed text on a read's own connection inside its window; a figure, gates nothing)\n",
			side, t.reads, t.windowed, t.matched, t.fewer, t.more, t.withUnlisted, t.unlisted)
	}
	for _, s := range a.Sets {
		for _, b := range s.Blocks {
			if b.Dropped != "" {
				fmt.Fprintf(w, "ATTRIBUTION-DROPPED minute|%s block=%d %s\n", s.key(), b.Block, b.Dropped)
				continue
			}
			fmt.Fprintf(w, "ATTRIBUTION-BLOCK minute|%s block=%d d_bb_us=%d d_h1_us=%d d_h2_us=%d o_us=%s c_us=%s\n", s.key(), b.Block, b.DBB, b.DH1, b.DH2, cshapedFrac(b.O6, 6), cshapedFrac(b.C6, 6))
		}
		fmt.Fprintf(w, "ATTRIBUTION-SET minute|%s whole_blocks=%d of %d sigma_ms=%g\n", s.key(), s.Whole, len(s.Blocks), cshapedAttribSigmaMs[s.key()])
	}
	for _, p := range a.Pooled {
		fmt.Fprintf(w, "ATTRIBUTION-POOLED block=%d o_us=%.3f\n", p.Block, p.O)
	}
	test := func(name string, t cshapedAttribTest) {
		verdict := "no-result: fewer than 15 blocks"
		switch {
		case len(a.Rerun) > 0:
			verdict = "no result: runs again in a new Job"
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
	estimate, decided := "hl_us=none ci95_us=none p_cost_above_0=none nonzero=none", "cost_hl_us=none ci95_us=none p_cost_above_0=none"
	if e := c.Estimate; e != nil {
		estimate = fmt.Sprintf("hl_us=%s ci95_us=%s p_cost_above_0=%.6g nonzero=%d", cshapedFrac(e.hl24, 24), e.Interval, e.POneSided, e.Nonzero)
		decided = fmt.Sprintf("cost_hl_us=%s ci95_us=%s p_cost_above_0=%.6g", cshapedFrac(e.hl24, 24), e.Interval, e.POneSided)
	}
	fmt.Fprintf(w, "ATTRIBUTION-COST minute|%s|%s blocks=%d result=%t %s tolerance_us=%d (%s)\n",
		cshapedAttribFailingIssue, cshapedAttribFailingForm, c.Blocks, c.Result, estimate, c.Tolerance, strings.Join(tols, " "))
	for _, s := range a.Sets {
		if s.key() == cshapedAttribFailingIssue+"|"+cshapedAttribFailingForm {
			continue
		}
		var cs []int
		for _, b := range s.Blocks {
			if b.Dropped == "" {
				cs = append(cs, b.C6)
			}
		}
		fmt.Fprintf(w, "ATTRIBUTION-FIGURE minute|%s c_us=[%s] (a figure; decides nothing)\n", s.key(), cshapedSixths(cs))
	}
	for _, n := range a.Noise {
		fmt.Fprintf(w, "ATTRIBUTION-NOISE minute|%s|%s instance=%s kept_pairs=%d first_reads=%d second_reads=%d p=%.6g exact=%t alpha=%.6g noisy=%t\n",
			cshapedAttribFailingIssue, cshapedAttribFailingForm, n.Instance, n.Pairs, n.FirstReads, n.SecondReads, n.P, n.Exact, cshapedFamilyAlpha/cshapedAttribNoiseM, n.Noisy)
	}
	perPair := map[int]int{}
	for _, l := range a.Loops {
		perPair[l.Pair]++
		fmt.Fprintf(w, "ATTRIBUTION-LOOP pair=%d %s:%d db=%s pid=%d %s start_us=%d dur_us=%d counted_for=%s text=%q\n",
			l.Pair, l.Log, l.Line, l.DB, l.Pid, l.Kind, l.StartUs, l.DurUs, cmp.Or(l.CountedFor, "none"), l.Text)
	}
	counts := make([]string, 0, a.PairsPlanned)
	for p := range a.PairsPlanned {
		counts = append(counts, fmt.Sprintf("%d:%d", p, perPair[p]))
	}
	fmt.Fprintf(w, "ATTRIBUTION-LOOPS statements=%d by pair=[%s] (the fill's, the sweep's and the mark loop's; the head's worker is off)\n", len(a.Loops), strings.Join(counts, " "))
	offset := "no offset measured: v29 stands"
	switch {
	case len(a.Rerun) > 0:
		offset = "no result: runs again in a new Job"
	case a.OffsetMeasured:
		offset = "an offset measured: v30"
	}
	fmt.Fprintf(w, "ATTRIBUTION-DECISION seed=%d pairs=%d of %d schedule_ended=%t offset=%q cost_result=%t %s tolerance_us=%d rerun=[%s]\n",
		a.Seed, a.PairsWithReads, a.PairsPlanned, a.ScheduleEnded, offset, c.Result, decided, c.Tolerance, strings.Join(a.Rerun, "; "))
}

// cshapedAttribReadsHeader heads the per-read table: each read's set, side, assignment, block,
// access-log start, elapsed_ms, window (unwidened, in µs), matched steps, matched execute steps (the
// count db_calls is held to), db_calls and judged time.
const cshapedAttribReadsHeader = "set\tside\tassignment\tblock\trequest_started_at\telapsed_ms\twindow_from_us\twindow_to_us\tmatched_steps\tmatched_execs\tdb_calls\tjudged_us"

// writeReads writes the per-read table, one line a read in set, pair and side order; a read with no
// access line has no start, window or judged time ("-").
func (a cshapedAttribution) writeReads(w io.Writer) error {
	bw := bufio.NewWriter(w)
	fmt.Fprintln(bw, cshapedAttribReadsHeader)
	for _, s := range a.Sets {
		for _, p := range s.Pairs {
			for i, reads := range [][]*cshapedAttribRead{p.First, p.Second} {
				for _, r := range reads {
					from, to, judged := "-", "-", "-"
					if r.Windowed {
						from, to, judged = strconv.FormatInt(r.FromUs, 10), strconv.FormatInt(r.ToUs, 10), strconv.Itoa(r.JudgedUs)
					}
					fmt.Fprintf(bw, "%s\t%s\t%s\t%d\t%s\t%d\t%s\t%s\t%d\t%d\t%d\t%s\n", s.key(), []string{"first", "second"}[i], p.Assignment, p.Block,
						cmp.Or(r.read.RequestStartedAt, "-"), r.ElapsedMs, from, to, r.Steps, r.Execs, r.DbCalls, judged)
				}
			}
		}
	}
	return bw.Flush()
}

// cshapedTextSum is one read's logged steps of one text and step kind: how many, and their summed
// time.
type cshapedTextSum struct {
	Text  int // the list's place; -1 for steps of no listed text that the unlisted figure counts
	Kind  string
	Steps int
	DurUs int64
}

// cshapedSplitByText gives each read its steps by text and kind: those the judge's assignment gave
// it, and the steps of no listed text that cshapedCountUnlisted counts for it, on one of its
// connections and starting inside its widened window.
func cshapedSplitByText(reads, assigned []*cshapedAttribRead, steps []cshapedStep) map[*cshapedAttribRead][]cshapedTextSum {
	type key struct {
		text int
		kind string
	}
	sums := map[*cshapedAttribRead]map[key]*cshapedTextSum{}
	add := func(r *cshapedAttribRead, s cshapedStep) {
		if sums[r] == nil {
			sums[r] = map[key]*cshapedTextSum{}
		}
		k := key{s.Text, s.Kind}
		if sums[r][k] == nil {
			sums[r][k] = &cshapedTextSum{Text: s.Text, Kind: s.Kind}
		}
		sums[r][k].Steps++
		sums[r][k].DurUs += s.DurUs
	}
	on := cshapedConnWindows(reads)
	for n, s := range steps {
		if r := assigned[n]; r != nil {
			add(r, s)
		} else if w := on[cshapedBackend{s.DB, s.Pid}]; s.Text < 0 && w != nil {
			w.holding(s.StartUs, func(r *cshapedAttribRead) { add(r, s) })
		}
	}
	place := func(t cshapedTextSum) int {
		if t.Text < 0 {
			return math.MaxInt
		}
		return t.Text
	}
	kinds := map[string]int{"parse": 0, "bind": 1, "execute": 2, "statement": 3}
	out := make(map[*cshapedAttribRead][]cshapedTextSum, len(sums))
	for r, m := range sums {
		for _, t := range m {
			out[r] = append(out[r], *t)
		}
		slices.SortFunc(out[r], func(x, y cshapedTextSum) int {
			return cmp.Or(cmp.Compare(place(x), place(y)), cmp.Compare(kinds[x.Kind], kinds[y.Kind]))
		})
	}
	return out
}

// cshapedAttribTextsHeader heads the per-text split: each read's set, side, assignment, block, pair,
// database and user agent, whether it counts toward its instance's 10 (ok), then one text and step
// kind, its steps and their summed time in µs.
const cshapedAttribTextsHeader = "set\tside\tassignment\tblock\tpair\tdb\tua\tok\ttext\tkind\tsteps\tdur_us"

// writeTexts writes the per-text split: for each read, in the per-read table's order, one line for
// each text and step kind among its steps; a text by its place in the list from 1, "unlisted" for
// the steps the unlisted figure counts. A read's listed lines sum to its judged time.
func (a cshapedAttribution) writeTexts(w io.Writer, steps []cshapedStep) error {
	split := cshapedSplitByText(a.reads, a.assigned, steps)
	bw := bufio.NewWriter(w)
	fmt.Fprintln(bw, cshapedAttribTextsHeader)
	for _, s := range a.Sets {
		for _, p := range s.Pairs {
			for i, reads := range [][]*cshapedAttribRead{p.First, p.Second} {
				for _, r := range reads {
					ok := 0
					if r.ok() {
						ok = 1
					}
					for _, t := range split[r] {
						text := "unlisted"
						if t.Text >= 0 {
							text = strconv.Itoa(t.Text + 1)
						}
						fmt.Fprintf(bw, "%s\t%s\t%s\t%d\t%d\t%s\t%s\t%d\t%s\t%s\t%d\t%d\n", s.key(), []string{"first", "second"}[i], p.Assignment, p.Block, p.Pair,
							r.db, r.UA, ok, text, t.Kind, t.Steps, t.DurUs)
					}
				}
			}
		}
	}
	return bw.Flush()
}

func runCshapedAttribution(args []string) error { return cshapedAttributionMain(args, os.Stdout) }

// cshapedAttributionMain judges the attribution Job and writes the per-read table and the JSON
// before it prints anything, so a failed write never leaves a printed decision without them.
func cshapedAttributionMain(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("cshaped-attribution", flag.ExitOnError)
	planPath := fs.String("plan", "", "the attribution plan (required)")
	readsPath := fs.String("reads", "", "the read records (required)")
	listPath := fs.String("statements", "", "the read's own statements, one text a line (required)")
	p1Head := fs.String("p1-head", "live", "P1's head database")
	p1Base := fs.String("p1-base", "base_a", "P1's base database")
	p2Head := fs.String("p2-head", "head_b", "P2's head database")
	p2Base := fs.String("p2-base", "live_b", "P2's base database")
	boundariesPath := fs.String("boundaries", "", "the Job script's BOUNDARY lines, one before each pair (required)")
	out := fs.String("out", "", "where the judgement is written as JSON")
	perText := fs.String("per-text", "", "where each read's steps by text and step kind are written (tab-separated)")
	readsTable := fs.String("reads-table", "", "where the per-read table is written (tab-separated)")
	reusePrefix := fs.String("reuse-prefix", "", "write separate row-event and read-coverage TSV files at this prefix")
	var logs []string
	fs.Func("pg-log", "a Postgres log of either instance with its statements logged (give each)", func(s string) error {
		logs = append(logs, s)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *planPath == "" || *readsPath == "" || *listPath == "" || *boundariesPath == "" || len(logs) == 0 {
		return errors.New("-plan, -reads, -statements, -boundaries and -pg-log are required")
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
	f, err = os.Open(*boundariesPath)
	if err != nil {
		return err
	}
	boundaries, err := cshapedReadBoundaries(f)
	f.Close()
	if err != nil {
		return fmt.Errorf("%s: %w", *boundariesPath, err)
	}
	dbs := cshapedAttribDBs{P1Head: *p1Head, P1Base: *p1Base, P2Head: *p2Head, P2Base: *p2Base}
	names := map[string]bool{dbs.P1Head: true, dbs.P1Base: true, dbs.P2Head: true, dbs.P2Base: true}
	if len(names) != 4 {
		return errors.New("the four databases need four names: a step's database names its instance")
	}
	var log cshapedStatementLog
	if *reusePrefix != "" {
		log.reuse = &cshapedReuseLog{}
	}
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
	a, err := cshapedAttribute(plan, reads, log, list, dbs, boundaries)
	if err != nil {
		return err
	}
	create := func(path string, write func(io.Writer) error) error {
		f, err := os.Create(path)
		if err != nil {
			return err
		}
		err = write(f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		return nil
	}
	var written []string
	if *readsTable != "" {
		if err := create(*readsTable, a.writeReads); err != nil {
			return err
		}
		written = append(written, "reads_table="+*readsTable)
	}
	if *perText != "" {
		if err := create(*perText, func(w io.Writer) error { return a.writeTexts(w, log.Steps) }); err != nil {
			return err
		}
	}
	if *reusePrefix != "" {
		events, err := os.Create(*reusePrefix + "-events.tsv")
		if err != nil {
			return err
		}
		reads, err := os.Create(*reusePrefix + "-reads.tsv")
		if err != nil {
			events.Close()
			return err
		}
		err = a.writeReuse(events, reads, log.reuse)
		err = errors.Join(err, events.Close(), reads.Close())
		if err != nil {
			return err
		}
	}
	if *out != "" {
		data, err := json.MarshalIndent(a, "", " ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
			return err
		}
		written = append(written, "json="+*out)
	}
	fmt.Fprintf(stdout, "ATTRIBUTION-WRITTEN %s\n", cmp.Or(strings.Join(written, " "), "none"))
	a.print(stdout)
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

type cshapedReuseKey struct {
	log, db string
	pid     int
	name    string
}

type cshapedReuseState struct {
	epoch   int
	history int
	text    int
}

type cshapedReuseHistory struct {
	log, db, name, coverage string
	pid, epoch, parseLine   int
	parseUs                 int64
	binds                   int
}

type cshapedReuseEvent struct {
	history, step, line, position, text int
	kind                                string
	rawName                             string
	endUs, startUs, durUs               int64
}

type cshapedReuseLog struct {
	histories []cshapedReuseHistory
	events    []cshapedReuseEvent
}

func (s *cshapedReuseLog) add(states map[cshapedReuseKey]cshapedReuseState, log string, line int, db string, pid int,
	name, kind, text string, textIndex, step int, endUs, startUs, durUs int64,
) {
	rawName := name
	if kind == "bind" || kind == "execute" {
		name, _, _ = strings.Cut(name, "/")
	}
	key := cshapedReuseKey{log, db, pid, name}
	state, exists := states[key]
	row := strings.HasPrefix(text, cshapedIssueRowStatementStart)
	if kind == "statement" {
		// A simple-query message destroys the unnamed prepared statement without a Parse record.
		unnamed := cshapedReuseKey{log, db, pid, "<unnamed>"}
		if old, ok := states[unnamed]; ok {
			old.history, old.text = -1, -1
			states[unnamed] = old
		}
		if row {
			s.histories = append(s.histories, cshapedReuseHistory{log: log, db: db, pid: pid, name: "<simple>", coverage: "unknown"})
			s.events = append(s.events, cshapedReuseEvent{history: len(s.histories) - 1, step: step, line: line, text: textIndex, kind: kind, rawName: strings.Clone(rawName), endUs: endUs, startUs: startUs, durUs: durUs})
		}
		return
	}
	if kind == "parse" {
		name = strings.Clone(name)
		key.name = name
		state.epoch = line
		state.history, state.text = -1, -1
		states[key] = state
		if !row {
			return
		}
	}
	if !row {
		return
	}
	if state.history >= 0 && exists {
		name = s.histories[state.history].name
	}
	coverage := "observed_parse"
	newHistory := kind == "parse"
	if !newHistory && (!exists || state.history < 0 || state.text != textIndex) {
		coverage = "unknown"
		if !exists {
			coverage = "left_censored"
		}
		state.epoch = line
		newHistory = true
	}
	if newHistory {
		if kind != "parse" {
			name = strings.Clone(name)
		}
		key.name = name
		h := cshapedReuseHistory{log: log, db: db, pid: pid, name: name, epoch: state.epoch, coverage: coverage}
		if kind == "parse" {
			h.parseLine, h.parseUs = line, endUs
		}
		s.histories = append(s.histories, h)
		state.history, state.text = len(s.histories)-1, textIndex
		states[key] = state
	}
	h := &s.histories[state.history]
	position := 0
	if kind == "bind" {
		h.binds++
	}
	if kind == "bind" || kind == "execute" {
		position = h.binds
	}
	s.events = append(s.events, cshapedReuseEvent{history: state.history, step: step, line: line, position: position, text: textIndex,
		kind: kind, rawName: strings.Clone(rawName), endUs: endUs, startUs: startUs, durUs: durUs})
}

func (a cshapedAttribution) writeReuse(events, reads io.Writer, log *cshapedReuseLog) error {
	type context struct {
		set, assignment, side, binary string
		block, pair                   int
		kept                          bool
	}
	contexts := map[*cshapedAttribRead]context{}
	for _, set := range a.Sets {
		for _, pair := range set.Pairs {
			for side, rs := range [][]*cshapedAttribRead{pair.First, pair.Second} {
				binary := "base"
				if side == 0 && pair.Assignment != cshapedAssignBB {
					binary = "head"
				}
				for _, r := range rs {
					contexts[r] = context{set: set.key(), assignment: pair.Assignment, side: []string{"first", "second"}[side],
						binary: binary, block: pair.Block, pair: pair.Pair, kept: pair.Lost == "" && set.Blocks[pair.Block].Dropped == ""}
				}
			}
		}
	}
	for _, r := range a.reads {
		if _, ok := contexts[r]; !ok {
			contexts[r] = context{set: r.read.Issue + "|" + r.read.Form, side: r.read.Side, pair: r.read.Pair}
		}
	}
	byRead := map[*cshapedAttribRead][]int{}
	for i, e := range log.events {
		if r := a.assigned[e.step]; r != nil && e.kind == "bind" {
			byRead[r] = append(byRead[r], i)
		}
	}
	bw := bufio.NewWriter(events)
	fmt.Fprintln(bw, "log_instance\tdb\tpid\tprepared_name\tepoch\tparse_coverage\tparse_line\tparse_end_us\tline\tend_us\tstart_us\tkind\ttext\tdur_us\tobserved_bind_position\tassignment_status\tua\tset\tassignment\tblock\tpair\tside\tbinary\tread_ok\tblock_kept\traw_prepared_name")
	for _, e := range log.events {
		h := log.histories[e.history]
		position := strconv.Itoa(e.position)
		if e.position == 0 {
			position = "unknown"
		}
		prefix := fmt.Sprintf("%s\t%s\t%d\t%s\t%d\t%s\t%d\t%d\t%d\t%d\t%d\t%s\t%d\t%d\t%s",
			h.log, h.db, h.pid, h.name, h.epoch, h.coverage, h.parseLine, h.parseUs, e.line, e.endUs, e.startUs, e.kind, e.text+1, e.durUs, position)
		if r := a.assigned[e.step]; r != nil {
			c := contexts[r]
			fmt.Fprintf(bw, "%s\tjudged\t%s\t%s\t%s\t%d\t%d\t%s\t%s\t%t\t%t\t%s\n",
				prefix, r.UA, c.set, c.assignment, c.block, c.pair, c.side, c.binary, r.ok(), c.kept, e.rawName)
		} else {
			fmt.Fprintf(bw, "%s\tunassigned\t-\t-\t-\t-\t-\t-\t-\t-\t-\t%s\n", prefix, e.rawName)
		}
	}
	rw := bufio.NewWriter(reads)
	fmt.Fprintln(rw, "set\tassignment\tblock\tpair\tside\tbinary\tdb\tinstance\tua\tread_ok\tblock_kept\tbind_match\trow_binds\tlog_instance\tpid\tprepared_name\tepoch\tparse_coverage\tobserved_bind_position")
	for _, r := range a.reads {
		c := contexts[r]
		matches := byRead[r]
		status := "ambiguous"
		if len(matches) == 0 {
			status = "missing"
		} else if len(matches) == 1 {
			status = "matched"
		}
		prefix := fmt.Sprintf("%s\t%s\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%t\t%t\t%s\t%d",
			c.set, c.assignment, c.block, c.pair, c.side, c.binary, r.db, r.instance, r.UA, r.ok(), c.kept, status, len(matches))
		if len(matches) == 0 {
			fmt.Fprintf(rw, "%s\t-\t-\t-\t-\tunknown\tunknown\n", prefix)
		}
		for _, i := range matches {
			e := log.events[i]
			h := log.histories[e.history]
			fmt.Fprintf(rw, "%s\t%s\t%d\t%s\t%d\t%s\t%d\n", prefix, h.log, h.pid, h.name, h.epoch, h.coverage, e.position)
		}
	}
	return errors.Join(bw.Flush(), rw.Flush())
}
