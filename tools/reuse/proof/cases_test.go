package proof

import (
	"fmt"
	"math/rand/v2"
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

type genRecord struct {
	complete   bool
	result     string
	resultKind reuse.ResultKind
	reads      []genRead
}

func (r genRecord) resultToken() string { return string(r.resultKind) + "~" + r.result }

func (r genRecord) holds(world map[string]genAnswer) bool {
	for _, rd := range r.reads {
		if rd.answer != worldAnswer(world, rd.question) {
			return false
		}
	}
	return true
}

func (r genRecord) differsAfterMatch(world map[string]genAnswer) bool {
	for k, rd := range r.reads {
		if rd.answer == worldAnswer(world, rd.question) {
			continue
		}
		return k >= 1
	}
	return false
}

func worldAnswer(world map[string]genAnswer, q string) genAnswer {
	if a, ok := world[q]; ok {
		return a
	}
	return genAnswer{absent: true}
}

type genCase struct {
	id      string
	kind    reuse.UnitKind
	world   map[string]genAnswer
	order   []string
	records []genRecord
}

func (c genCase) unit() reuse.Unit { return reuse.Unit{Kind: c.kind, Name: []string{c.id}} }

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
	for i, r := range c.records {
		reads := make([]reuse.Read, 0, len(r.reads))
		for _, rd := range r.reads {
			reads = append(reads, reuse.Read{Question: questionOf(rd.question), Answer: rd.answer.reuse()})
		}
		result := reuse.Result{Kind: r.resultKind, Hash: r.result}
		rec := reuse.NewRecord(c.unit(), result, "run-"+c.id+"-"+strconv.Itoa(i), "commit-"+c.id, "trusted-writer", reads, r.complete)
		records = append(records, rec)
	}
	return reuse.Request{
		Unit:      c.unit(),
		Records:   reuse.RecordSetOf(records...),
		Answers:   answers,
		Trust:     reuse.TrustedWriters{"trusted-writer"},
		Invalid:   reuse.NoInvalidations(),
		Freshness: freshNow(),
	}
}

func (c genCase) chosen() (int, bool) {
	for i, r := range c.records {
		if r.complete && r.holds(c.world) {
			return i, true
		}
	}
	return -1, false
}

func (c genCase) class() string {
	if len(c.records) == 0 {
		return "no-record"
	}
	if _, ok := c.chosen(); ok {
		return "reused"
	}
	for _, r := range c.records {
		if r.complete {
			return "answer-differs"
		}
	}
	return "incomplete"
}

func (c genCase) combos() []string {
	combos := []string{}
	add := func(s string) { combos = append(combos, s) }
	if len(c.records) == 0 {
		add("no-record")
	}
	if len(c.records) >= 2 {
		add("several-records")
	}
	if len(c.order) >= 2 {
		add("several-questions")
	}
	for _, q := range c.order {
		if c.world[q].absent {
			add("absent-answer")
			break
		}
	}
	for _, r := range c.records {
		if r.resultKind == reuse.ResultValue {
			add("result-value")
			break
		}
	}
	if len(c.records) > 0 {
		add("kind-" + string(c.kind))
	}
	for _, r := range c.records {
		if r.differsAfterMatch(c.world) {
			add("differ-after-match")
			break
		}
	}
	chosen, ok := c.chosen()
	if !ok {
		return combos
	}
	incompleteBefore, staleBefore := false, false
	for i := range chosen {
		if c.records[i].complete {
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
	if len(c.records) >= 2 {
		switch {
		case chosen == 0:
			add("match-first-of-several")
		case chosen == len(c.records)-1:
			add("match-last-of-several")
		default:
			add("match-middle-of-several")
		}
	}
	for i := chosen + 1; i < len(c.records); i++ {
		r := c.records[i]
		if r.complete && r.holds(c.world) && r.resultToken() != c.records[chosen].resultToken() {
			add("two-holding-records-differ")
			break
		}
	}
	return combos
}

func questionOf(token string) reuse.Question {
	kind, name, _ := strings.Cut(token, "_")
	return reuse.Question{Kind: kind, Name: name}
}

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
		valueResult := i%7 == 0
		c := genCase{id: fmt.Sprintf("c%d", i), kind: kind, world: map[string]genAnswer{}}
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
		if valueResult {
			resultKind = reuse.ResultValue
		}
		holdReads := func() []genRead {
			rs := make([]genRead, nq)
			for j, q := range c.order {
				rs[j] = genRead{question: q, answer: c.world[q]}
			}
			return rs
		}
		differReads := func() []genRead {
			rs := holdReads()
			rs[nq-1] = genRead{question: c.order[nq-1], answer: newAnswer()}
			return rs
		}
		holding := func(tag string) genRecord {
			return genRecord{complete: true, result: tag, resultKind: resultKind, reads: holdReads()}
		}
		incomplete := func() genRecord {
			return genRecord{complete: false, result: "lead", resultKind: reuse.ResultPass, reads: holdReads()}
		}
		stale := func() genRecord {
			return genRecord{complete: true, result: "lead", resultKind: reuse.ResultPass, reads: differReads()}
		}
		result := fmt.Sprintf("res%d", i)
		switch class {
		case "no-record":
		case "incomplete":
			for range 1 + rng.IntN(2) {
				c.records = append(c.records, incomplete())
			}
		case "answer-differs":
			for range 1 + rng.IntN(2) {
				c.records = append(c.records, stale())
			}
		case "reused":
			switch (i / 4) % 6 {
			case 0:
				c.records = append(c.records, holding(result))
			case 1:
				c.records = append(c.records, incomplete(), holding(result))
			case 2:
				c.records = append(c.records, stale(), holding(result))
			case 3:
				c.records = append(c.records, holding(result), stale())
			case 4:
				c.records = append(c.records, holding(result), holding(result+"b"))
			case 5:
				c.records = append(c.records, incomplete(), holding(result), stale())
			}
		}
		cases = append(cases, c)
	}
	return cases
}

var requiredClasses = []string{"reused", "answer-differs", "incomplete", "no-record"}

var requiredCombos = []string{
	"several-records",
	"several-questions",
	"incomplete-before-holds",
	"stale-before-holds",
	"differ-after-match",
	"match-first-of-several",
	"match-middle-of-several",
	"match-last-of-several",
	"two-holding-records-differ",
	"kind-test",
	"kind-module-build",
	"kind-pipeline-stage",
	"kind-analysis-step",
	"result-value",
	"no-record",
	"absent-answer",
}

type verdict struct {
	state  string
	reason string
}

func (v verdict) String() string { return v.state + ": " + v.reason }

func countCases(cases []genCase) (map[string]int, map[string]int) {
	classCount := map[string]int{}
	comboCount := map[string]int{}
	for _, c := range cases {
		classCount[c.class()]++
		for _, combo := range c.combos() {
			comboCount[combo]++
		}
	}
	return classCount, comboCount
}

func judgeCounts(cases []genCase) verdict {
	if len(cases) < diffCaseMinimum {
		return verdict{"incomplete", fmt.Sprintf("fewer than %d cases", diffCaseMinimum)}
	}
	classCount, comboCount := countCases(cases)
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
