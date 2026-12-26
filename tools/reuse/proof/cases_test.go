package proof

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/reuse"
)

// The difference test feeds the same cases to the shipped reuse.Decide and to the proved rule
// (the Lean oracle). A case renders to the oracle's wire line and to a reuse.Request that drops
// the record-run gates (trust, invalidation, freshness), so Decide reduces to the rule the
// theorems speak about. Tokens hold none of the wire separators tab, comma, equals, semicolon or
// colon; the generator builds them from a fixed alphabet so none can.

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

type genCase struct {
	id      string
	kind    reuse.UnitKind
	world   map[string]genAnswer
	order   []string
	records []genRecord
	class   string
	combos  []string
}

// wire renders the case as one oracle input line: "<id>\t<world>\t<records>".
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
		recStrs = append(recStrs, flag+":"+r.result+":"+strings.Join(rs, ","))
	}
	return c.id + "\t" + strings.Join(worlds, ",") + "\t" + strings.Join(recStrs, ";")
}

// request renders the case as the Decide input, with every record-run gate neutralised.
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
		rec := reuse.NewRecord(
			reuse.Unit{Kind: c.kind, Name: []string{c.id, fmt.Sprintf("rec%d", i)}},
			result, "run-"+c.id, "commit-"+c.id, "trusted-writer", reads, r.complete,
		)
		records = append(records, rec)
	}
	return reuse.Request{
		Unit:      reuse.Unit{Kind: c.kind, Name: []string{c.id}},
		Records:   reuse.RecordSetOf(records...),
		Answers:   answers,
		Trust:     reuse.AllTrusted(),
		Invalid:   reuse.NoInvalidations(),
		Freshness: freshNow(),
	}
}

func questionOf(token string) reuse.Question {
	kind, name, _ := strings.Cut(token, "_")
	return reuse.Question{Kind: kind, Name: name}
}

var genKinds = []reuse.UnitKind{reuse.UnitTest, reuse.UnitModuleBuild, reuse.UnitPipelineStage, reuse.UnitAnalysisStep}

// generateCases builds n cases. Class rotates on i%4 (so each of the four classes gets n/4);
// unit kind rotates on (i/4)%4, independent of class, so every kind appears with records, not
// only in the no-record class. The stream is deterministic in the fixed seed.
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
		c := genCase{id: fmt.Sprintf("c%d", i), kind: kind, world: map[string]genAnswer{}, class: class}
		nq := 1 + rng.IntN(3)
		for j := range nq {
			qi++
			q := fmt.Sprintf("decl_q%d", qi)
			c.order = append(c.order, q)
			// Every third case leaves its first question unanswered, so the difference test
			// compares the absence path of the shipped answer set and of the oracle's world too.
			if i%3 == 0 && j == 0 {
				c.world[q] = genAnswer{absent: true}
				c.combos = append(c.combos, "absent-answer")
				continue
			}
			c.world[q] = newAnswer()
		}
		if nq >= 2 {
			c.combos = append(c.combos, "several-questions")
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
		differAfterMatch := func() []genRead {
			rs := holdReads()
			rs[nq-1] = genRead{question: c.order[nq-1], answer: newAnswer()}
			if nq >= 2 {
				c.combos = append(c.combos, "differ-after-match")
			}
			return rs
		}
		result := fmt.Sprintf("res%d", i)
		switch class {
		case "no-record":
			c.combos = append(c.combos, "no-record")
		case "incomplete":
			k := 1 + rng.IntN(2)
			for range k {
				c.records = append(c.records, genRecord{complete: false, result: result, resultKind: resultKind, reads: holdReads()})
			}
			if k >= 2 {
				c.combos = append(c.combos, "several-records")
			}
		case "answer-differs":
			k := 1 + rng.IntN(2)
			for range k {
				c.records = append(c.records, genRecord{complete: true, result: result, resultKind: resultKind, reads: differAfterMatch()})
			}
			if k >= 2 {
				c.combos = append(c.combos, "several-records")
			}
		case "reused":
			switch rng.IntN(3) {
			case 0:
				c.records = append(c.records, genRecord{complete: false, result: "lead1", resultKind: reuse.ResultPass, reads: holdReads()})
				c.combos = append(c.combos, "incomplete-before-holds")
			case 1:
				c.records = append(c.records, genRecord{complete: true, result: "lead1", resultKind: reuse.ResultPass, reads: differAfterMatch()})
				c.combos = append(c.combos, "stale-before-holds")
			case 2:
				c.records = append(c.records, genRecord{complete: false, result: "lead1", resultKind: reuse.ResultPass, reads: holdReads()})
				c.records = append(c.records, genRecord{complete: true, result: "lead2", resultKind: reuse.ResultPass, reads: differAfterMatch()})
				c.combos = append(c.combos, "incomplete-before-holds", "stale-before-holds")
			}
			c.records = append(c.records, genRecord{complete: true, result: result, resultKind: resultKind, reads: holdReads()})
			if len(c.records) >= 2 {
				c.combos = append(c.combos, "several-records")
			}
		}
		if len(c.records) > 0 {
			c.combos = append(c.combos, "kind-"+string(kind))
			if valueResult {
				c.combos = append(c.combos, "result-value")
			}
		}
		cases = append(cases, c)
	}
	return cases
}

// requiredClasses and requiredCombos name what c-core-proof demands occur; the difference test
// is incomplete when any is missing or under its floor.
var requiredClasses = []string{"reused", "answer-differs", "incomplete", "no-record"}

var requiredCombos = []string{
	"several-records",
	"several-questions",
	"incomplete-before-holds",
	"stale-before-holds",
	"differ-after-match",
	"kind-test",
	"kind-module-build",
	"kind-pipeline-stage",
	"kind-analysis-step",
	"result-value",
	"no-record",
	"absent-answer",
}

// verdict is what c-core-proof reports: pass, fail or incomplete, with the reason. The difference
// test and its negative controls read the same judgement through judgeCounts and compare, so a
// control exercises the gate the real run uses, not a copy of it.
type verdict struct {
	state  string
	reason string
}

func (v verdict) String() string { return v.state + ": " + v.reason }

// judgeCounts applies the check's incomplete conditions to a set of cases, before any comparison:
// too few cases, a class under the floor, or a required combination that never occurred.
func judgeCounts(cases []genCase) verdict {
	if len(cases) < diffCaseMinimum {
		return verdict{"incomplete", fmt.Sprintf("fewer than %d cases", diffCaseMinimum)}
	}
	classCount := map[string]int{}
	comboCount := map[string]int{}
	for _, c := range cases {
		classCount[c.class]++
		for _, combo := range c.combos {
			comboCount[combo]++
		}
	}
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

// compare runs decide over the cases against the proved answers and reports the check's verdict.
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
