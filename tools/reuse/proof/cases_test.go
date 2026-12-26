package proof

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/reuse"
)

type genAnswer struct {
	absent bool
	hash   string
}

func (a genAnswer) reuse() reuse.Answer { return reuse.Answer{Absent: a.absent, Hash: a.hash} }

func (a genAnswer) token() string {
	if a.absent {
		return "absent"
	}
	return "h_" + a.hash
}

type genRead struct {
	question string
	answer   genAnswer
}

type genForeign int

const (
	ownUnit genForeign = iota
	otherName
	otherKind
)

type genFault int

const (
	noFault genFault = iota
	dropForeignRecords
	foreignLast
	dropAbsentReads
)

type genRecord struct {
	complete   bool
	result     string
	resultKind reuse.ResultKind
	reads      []genRead
	foreign    genForeign
}

func (r genRecord) resultToken() string { return string(r.resultKind) + "~" + r.result }

func worldAnswer(world map[string]genAnswer, q string) genAnswer {
	if a, ok := world[q]; ok {
		return a
	}
	return genAnswer{absent: true}
}

type genCase struct {
	id      string
	kind    reuse.UnitKind
	name    []string
	world   map[string]genAnswer
	order   []string
	records []genRecord
	oneRun  bool
	fault   genFault
}

func (c genCase) runOf(i int) string {
	if c.oneRun {
		return "run-" + c.id
	}
	return "run-" + c.id + "-" + strconv.Itoa(i)
}

func (c genCase) unit() reuse.Unit { return reuse.Unit{Kind: c.kind, Name: c.name} }

func (c genCase) unitOf(r genRecord) reuse.Unit {
	switch r.foreign {
	case otherName:
		return reuse.Unit{Kind: c.kind, Name: foreignName(c.name)}
	case otherKind:
		return reuse.Unit{Kind: otherKindThan(c.kind), Name: c.name}
	default:
		return c.unit()
	}
}

func foreignName(name []string) []string {
	other := slices.Clone(name)
	if len(other) == 1 {
		return append(other, "other")
	}
	other[len(other)-2] = "other"
	return other
}

func otherKindThan(kind reuse.UnitKind) reuse.UnitKind {
	if kind == reuse.UnitTest {
		return reuse.UnitModuleBuild
	}
	return reuse.UnitTest
}

func (c genCase) wire() string {
	worlds := make([]string, 0, len(c.order))
	for _, q := range c.order {
		a := c.world[q]
		if a.absent {
			continue
		}
		worlds = append(worlds, q+"="+a.token())
	}
	sort.Strings(worlds)
	recStrs := make([]string, 0, len(c.records))
	for _, r := range c.records {
		if r.foreign != ownUnit {
			continue
		}
		rs := make([]string, 0, len(r.reads))
		for _, rd := range r.reads {
			rs = append(rs, rd.question+"="+rd.answer.token())
		}
		flag := "0"
		if r.complete {
			flag = "1"
		}
		recStrs = append(recStrs, flag+":"+r.resultToken()+":"+strings.Join(rs, ","))
	}
	return c.id + "\t" + strings.Join(worlds, ",") + "\t" + strings.Join(recStrs, ";")
}

func (c genCase) request() reuse.Request {
	answers := reuse.AnswerMap{}
	for q, a := range c.world {
		if a.absent {
			continue
		}
		answers[questionOf(q)] = a.reuse()
	}
	records := make([]reuse.Record, 0, len(c.records))
	last := make([]reuse.Record, 0, len(c.records))
	for i, r := range c.records {
		if r.foreign != ownUnit && c.fault == dropForeignRecords {
			continue
		}
		reads := make([]reuse.Read, 0, len(r.reads))
		for _, rd := range r.reads {
			if rd.answer.absent && c.fault == dropAbsentReads {
				continue
			}
			reads = append(reads, reuse.Read{Question: questionOf(rd.question), Answer: rd.answer.reuse()})
		}
		result := reuse.Result{Kind: r.resultKind, Hash: r.result}
		rec := reuse.NewRecord(c.unitOf(r), result, c.runOf(i), "commit-"+c.id, "trusted-writer", reads, r.complete)
		if r.foreign != ownUnit && c.fault == foreignLast {
			last = append(last, rec)
			continue
		}
		records = append(records, rec)
	}
	return reuse.Request{
		Unit:      c.unit(),
		Records:   reuse.RecordSetOf(append(records, last...)...),
		Answers:   answers,
		Trust:     reuse.TrustedWriters{"trusted-writer"},
		Invalid:   reuse.NoInvalidations(),
		Freshness: freshNow(),
	}
}

func (c genCase) class() string { return sentCaseOf(c.request()).class() }

type sentCase struct {
	id      string
	unit    reuse.Unit
	world   map[string]genAnswer
	records []sentRecord
}

type sentRecord struct {
	unit     reuse.Unit
	run      string
	result   string
	complete bool
	reads    []genRead
}

func sentCaseOf(req reuse.Request) sentCase {
	answers, ok := req.Answers.(reuse.AnswerMap)
	if !ok {
		panic("a generated request carries no answer map, so the world it sends cannot be read back")
	}
	sent := sentCase{id: req.Unit.Name[0], unit: req.Unit, world: map[string]genAnswer{}}
	for q, a := range answers {
		sent.world[tokenOf(q)] = genAnswer{absent: a.Absent, hash: a.Hash}
	}
	for _, rec := range req.Records.Records() {
		held := sentRecord{
			unit:     rec.Unit,
			run:      rec.Run,
			result:   string(rec.Result.Kind) + "~" + rec.Result.Hash,
			complete: rec.Complete,
		}
		for _, read := range rec.Reads {
			held.reads = append(held.reads, genRead{
				question: tokenOf(read.Question),
				answer:   genAnswer{absent: read.Answer.Absent, hash: read.Answer.Hash},
			})
		}
		sent.records = append(sent.records, held)
	}
	return sent
}

func (s sentCase) wire() string {
	worlds := make([]string, 0, len(s.world))
	for q, a := range s.world {
		if a.absent {
			continue
		}
		worlds = append(worlds, q+"="+a.token())
	}
	sort.Strings(worlds)
	own := s.own()
	recStrs := make([]string, 0, len(own))
	for _, r := range own {
		rs := make([]string, 0, len(r.reads))
		for _, rd := range r.reads {
			rs = append(rs, rd.question+"="+rd.answer.token())
		}
		flag := "0"
		if r.complete {
			flag = "1"
		}
		recStrs = append(recStrs, flag+":"+r.result+":"+strings.Join(rs, ","))
	}
	return s.id + "\t" + strings.Join(worlds, ",") + "\t" + strings.Join(recStrs, ";")
}

func sameNamedUnit(a, b reuse.Unit) bool {
	return a.Kind == b.Kind && slices.Equal(a.Name, b.Name)
}

func (s sentCase) own() []sentRecord {
	own := make([]sentRecord, 0, len(s.records))
	for _, r := range s.records {
		if sameNamedUnit(r.unit, s.unit) {
			own = append(own, r)
		}
	}
	return own
}

func (r sentRecord) holds(world map[string]genAnswer) bool {
	for _, rd := range r.reads {
		if rd.answer != worldAnswer(world, rd.question) {
			return false
		}
	}
	return true
}

func (r sentRecord) wouldWin(world map[string]genAnswer) bool {
	return r.complete && r.holds(world)
}

func (r sentRecord) mismatchAt(world map[string]genAnswer) (int, bool) {
	for k, rd := range r.reads {
		if rd.answer != worldAnswer(world, rd.question) {
			return k, true
		}
	}
	return 0, false
}

func (r sentRecord) becameAnswered(world map[string]genAnswer) bool {
	for _, rd := range r.reads {
		if rd.answer.absent && !worldAnswer(world, rd.question).absent {
			return true
		}
	}
	return false
}

func (r sentRecord) recordsAnAbsence() bool {
	for _, rd := range r.reads {
		if rd.answer.absent {
			return true
		}
	}
	return false
}

func (s sentCase) chosen() (int, bool) {
	for i, r := range s.own() {
		if r.wouldWin(s.world) {
			return i, true
		}
	}
	return -1, false
}

func (s sentCase) winnerIgnoringTheUnit() (sentRecord, bool) {
	for _, r := range s.records {
		if r.wouldWin(s.world) {
			return r, true
		}
	}
	return sentRecord{}, false
}

func (s sentCase) examined() []sentRecord {
	own := s.own()
	if chosen, ok := s.chosen(); ok {
		return own[:chosen+1]
	}
	return own
}

func (s sentCase) class() string {
	own := s.own()
	if len(own) == 0 {
		return "no-record"
	}
	if _, ok := s.chosen(); ok {
		return "reused"
	}
	for _, r := range own {
		if r.complete {
			return "answer-differs"
		}
	}
	return "incomplete"
}

func (s sentCase) combos() []string {
	combos := []string{}
	named := map[string]bool{}
	add := func(s string) {
		if !named[s] {
			named[s] = true
			combos = append(combos, s)
		}
	}
	own := s.own()
	examined := s.examined()
	if len(own) == 0 {
		add("no-record")
	}
	if len(own) >= 2 {
		add("several-records")
		if s.runsOfOwnRecords() == len(own) {
			add("several-records-of-one-unit")
		}
	}
	for _, r := range examined {
		if len(r.reads) >= 2 {
			add("several-recorded-reads")
			break
		}
	}
	for _, r := range examined {
		if r.recordsAnAbsence() {
			add("absent-answer")
			break
		}
	}
	for _, r := range examined {
		if r.becameAnswered(s.world) {
			add("absent-read-now-answered")
			break
		}
	}
	for kind, combo := range map[reuse.ResultKind]string{reuse.ResultValue: "result-value", reuse.ResultFailure: "result-failure"} {
		for _, r := range own {
			if strings.HasPrefix(r.result, string(kind)+"~") {
				add(combo)
				break
			}
		}
	}
	if len(own) > 0 {
		add("kind-" + string(s.unit.Kind))
	}
	if winner, ok := s.winnerIgnoringTheUnit(); ok && !sameNamedUnit(winner.unit, s.unit) {
		switch {
		case winner.unit.Kind != s.unit.Kind:
			add("foreign-kind-would-win")
		case len(winner.unit.Name) == len(s.unit.Name):
			add("foreign-name-would-win")
			add("foreign-name-of-the-same-length-would-win")
		default:
			add("foreign-name-would-win")
		}
	}
	for _, r := range examined {
		at, moved := r.mismatchAt(s.world)
		if !moved {
			continue
		}
		switch {
		case at == 0:
			add("differ-at-the-first-read")
		case at == len(r.reads)-1:
			add("differ-at-the-last-read")
		default:
			add("differ-at-a-middle-read")
		}
	}
	chosen, ok := s.chosen()
	if !ok {
		return combos
	}
	incompleteBefore, staleBefore := false, false
	for i := range chosen {
		if own[i].complete {
			staleBefore = true
		} else {
			incompleteBefore = true
		}
	}
	if incompleteBefore {
		add("incomplete-before-holds")
	}
	if staleBefore {
		add("stale-before-holds")
	}
	if len(own) >= 2 {
		switch {
		case chosen == 0:
			add("match-first-of-several")
		case chosen == len(own)-1:
			add("match-last-of-several")
		default:
			add("match-middle-of-several")
		}
	}
	for i := chosen + 1; i < len(own); i++ {
		r := own[i]
		if r.wouldWin(s.world) && r.result != own[chosen].result {
			add("two-holding-records-differ")
			break
		}
	}
	return combos
}

func (s sentCase) runsOfOwnRecords() int {
	runs := map[string]bool{}
	for _, r := range s.own() {
		runs[r.run] = true
	}
	return len(runs)
}

func questionOf(token string) reuse.Question {
	kind, name, _ := strings.Cut(token, "_")
	return reuse.Question{Kind: kind, Name: name}
}

func tokenOf(q reuse.Question) string { return q.Kind + "_" + q.Name }

var genKinds = []reuse.UnitKind{reuse.UnitTest, reuse.UnitModuleBuild, reuse.UnitPipelineStage, reuse.UnitAnalysisStep}

func generateCases(n int) []genCase {
	rng := rand.New(rand.NewPCG(0x9656, 0xC04E))
	classes := []string{"reused", "answer-differs", "incomplete", "no-record"}
	cases := make([]genCase, 0, n)
	ai, qi := 0, 0
	newAnswer := func() genAnswer { ai++; return genAnswer{hash: fmt.Sprintf("a%d", ai)} }
	for i := range n {
		class := classes[i%4]
		kind := genKinds[(i/4)%4]
		c := genCase{id: fmt.Sprintf("c%d", i), kind: kind, world: map[string]genAnswer{}}
		c.name = []string{c.id}
		if (i/16)%2 == 1 {
			c.name = []string{c.id, "here", "TestX"}
		}
		nq := 1 + rng.IntN(3)
		for j := range nq {
			qi++
			q := fmt.Sprintf("decl_q%d", qi)
			c.order = append(c.order, q)
			if i%3 == 0 && j == 0 {
				c.world[q] = genAnswer{absent: true}
				continue
			}
			c.world[q] = newAnswer()
		}
		resultKind := reuse.ResultPass
		switch {
		case i%7 == 0:
			resultKind = reuse.ResultValue
		case i%7 == 3:
			resultKind = reuse.ResultFailure
		}
		holdReads := func() []genRead {
			rs := make([]genRead, nq)
			for j, q := range c.order {
				rs[j] = genRead{question: q, answer: c.world[q]}
			}
			return rs
		}
		differAt := func(at int) []genRead {
			rs := holdReads()
			answer := newAnswer()
			if i%5 == 0 && !c.world[c.order[at]].absent {
				answer = genAnswer{absent: true}
			}
			rs[at] = genRead{question: c.order[at], answer: answer}
			return rs
		}
		differReads := func(where int) []genRead {
			switch {
			case where == 0 || nq == 1:
				return differAt(0)
			case where == 1 && nq >= 3:
				return differAt(1)
			default:
				return differAt(nq - 1)
			}
		}
		holding := func(tag string) genRecord {
			return genRecord{complete: true, result: tag, resultKind: resultKind, reads: holdReads()}
		}
		incomplete := func() genRecord {
			return genRecord{complete: false, result: "lead", resultKind: reuse.ResultPass, reads: holdReads()}
		}
		stale := func(where int) genRecord {
			return genRecord{complete: true, result: "lead", resultKind: reuse.ResultPass, reads: differReads(where)}
		}
		foreign := func(which genForeign, tag string) genRecord {
			r := holding(tag)
			r.foreign = which
			return r
		}
		result := fmt.Sprintf("res%d", i)
		where := (i / 4) % 3
		switch class {
		case "no-record":
			switch (i / 4) % 3 {
			case 1:
				c.records = append(c.records, foreign(otherName, "foreign"+result))
			case 2:
				c.records = append(c.records, foreign(otherKind, "foreign"+result))
			}
		case "incomplete":
			for range 1 + rng.IntN(2) {
				c.records = append(c.records, incomplete())
			}
		case "answer-differs":
			for range 1 + rng.IntN(2) {
				c.records = append(c.records, stale(where))
			}
		case "reused":
			switch (i / 4) % 8 {
			case 0:
				c.records = append(c.records, holding(result))
			case 1:
				c.records = append(c.records, incomplete(), holding(result))
			case 2:
				c.records = append(c.records, stale(where), holding(result))
			case 3:
				c.records = append(c.records, holding(result), stale(where))
			case 4:
				c.records = append(c.records, holding(result), holding(result+"b"))
			case 5:
				c.records = append(c.records, incomplete(), holding(result), stale(where))
			case 6:
				c.records = append(c.records, foreign(otherName, "foreign"+result), holding(result))
			case 7:
				c.records = append(c.records, foreign(otherKind, "foreign"+result), holding(result))
			}
		}
		cases = append(cases, c)
	}
	return cases
}

var requiredClasses = []string{"reused", "answer-differs", "incomplete", "no-record"}

var requiredCombos = []string{
	"several-records",
	"several-records-of-one-unit",
	"several-recorded-reads",
	"incomplete-before-holds",
	"stale-before-holds",
	"differ-at-the-first-read",
	"differ-at-a-middle-read",
	"differ-at-the-last-read",
	"match-first-of-several",
	"match-middle-of-several",
	"match-last-of-several",
	"two-holding-records-differ",
	"foreign-name-would-win",
	"foreign-name-of-the-same-length-would-win",
	"foreign-kind-would-win",
	"kind-test",
	"kind-module-build",
	"kind-pipeline-stage",
	"kind-analysis-step",
	"result-value",
	"result-failure",
	"no-record",
	"absent-answer",
	"absent-read-now-answered",
}

type verdict struct {
	state  string
	reason string
}

func (v verdict) String() string { return v.state + ": " + v.reason }

func sentCases(cases []genCase) []sentCase {
	sent := make([]sentCase, len(cases))
	for i, c := range cases {
		sent[i] = sentCaseOf(c.request())
	}
	return sent
}

func count(sent []sentCase) (map[string]int, map[string]int) {
	classCount := map[string]int{}
	comboCount := map[string]int{}
	for _, s := range sent {
		classCount[s.class()]++
		for _, combo := range s.combos() {
			comboCount[combo]++
		}
	}
	return classCount, comboCount
}

func countCases(cases []genCase) (map[string]int, map[string]int) { return count(sentCases(cases)) }

func judgeCounts(cases []genCase) verdict {
	if len(cases) < diffCaseMinimum {
		return verdict{"incomplete", fmt.Sprintf("fewer than %d cases", diffCaseMinimum)}
	}
	sent := sentCases(cases)
	for i, s := range sent {
		if line := cases[i].wire(); s.wire() != line {
			return verdict{"mismatched", fmt.Sprintf(
				"case %s sends the shipped decision and the proved rule different cases: %q against %q",
				cases[i].id, s.wire(), line)}
		}
	}
	classCount, comboCount := count(sent)
	for _, class := range requiredClasses {
		if classCount[class] < classFloor {
			return verdict{"incomplete", fmt.Sprintf("class %q has %d cases, under the floor of %d", class, classCount[class], classFloor)}
		}
	}
	for _, combo := range requiredCombos {
		if comboCount[combo] == 0 {
			return verdict{"incomplete", fmt.Sprintf("required combination %q never occurred", combo)}
		}
	}
	return verdict{"pass", "every class and combination present"}
}

func compare(cases []genCase, answers []Answer, decide func(genCase) (bool, string)) verdict {
	if len(answers) != len(cases) {
		return verdict{"incomplete", "the oracle answered a different number of cases"}
	}
	for i, c := range cases {
		reuseIt, result := decide(c)
		if reuseIt != answers[i].Reuse || result != answers[i].Result {
			return verdict{"fail", "case " + c.id + " disagreed with the proved rule"}
		}
	}
	return verdict{"pass", "every case agreed"}
}
