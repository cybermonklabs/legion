package searchkit

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

type longFilesProbe struct {
	lexemes []string
	query   string
	pattern string
	phrase  bool
}

type longFilesQuery struct {
	probes    []longFilesProbe
	ranked    []int
	sought    []int
	weight    []float64
	condition *longFilesCondition
}

type longFilesCondition struct {
	operator byte
	held     longFilesProbe
	probe    int
	parts    []longFilesCondition
}

func newLongFilesQuery(ranked []string, conditions string) (longFilesQuery, error) {
	var q longFilesQuery
	for _, lexeme := range ranked {
		q.ranked = append(q.ranked, q.probe(longFilesWord(lexeme)))
	}
	if conditions == "" {
		q.sought = q.ranked
		return q, nil
	}
	reader := longFilesConditionReader{text: conditions}
	condition := reader.either()
	if reader.skipBlanks(); reader.failed || reader.at != len(conditions) {
		return longFilesQuery{}, fmt.Errorf("read the search's conditions at character %d of %d", reader.at, len(conditions))
	}
	q.number(&condition, true)
	q.condition = &condition
	return q, nil
}

func (q *longFilesQuery) number(condition *longFilesCondition, wanted bool) {
	if condition.operator == 0 {
		condition.probe = q.probe(condition.held)
		if wanted && !slices.Contains(q.sought, condition.probe) {
			q.sought = append(q.sought, condition.probe)
		}
	}
	for at := range condition.parts {
		q.number(&condition.parts[at], wanted != (condition.operator == '!'))
	}
}

func longFilesWord(lexeme string) longFilesProbe {
	quoted := strings.NewReplacer(`'`, `''`, `\`, `\\`).Replace(lexeme)
	return longFilesProbe{lexemes: []string{lexeme}, query: `'` + quoted + `'`, pattern: longFilesWordStart(lexeme)}
}

func (q *longFilesQuery) probe(probe longFilesProbe) int {
	at := slices.IndexFunc(q.probes, func(known longFilesProbe) bool { return known.query == probe.query })
	if at < 0 {
		at = len(q.probes)
		q.probes = append(q.probes, probe)
	}
	return at
}

func (q *longFilesQuery) hasPhrase() bool {
	return slices.ContainsFunc(q.probes, func(probe longFilesProbe) bool { return probe.phrase })
}

type longFilesHeld struct{ first, behind []bool }

func (h longFilesHeld) anywhere(probe int) bool { return h.first[probe] || h.behind[probe] }

func (h longFilesHeld) added(probe int) bool { return h.behind[probe] && !h.first[probe] }

func (q *longFilesQuery) lists(held longFilesHeld) bool {
	return slices.ContainsFunc(q.sought, held.added) &&
		(q.condition == nil || q.condition.holds(func(probe int, _ bool) bool { return held.anywhere(probe) }))
}

func (q *longFilesQuery) mayList(held longFilesHeld) bool {
	return slices.ContainsFunc(q.sought, func(probe int) bool {
		return held.added(probe) || q.probes[probe].phrase && held.behind[probe]
	}) && (q.condition == nil || q.condition.holds(func(probe int, wanted bool) bool {
		return held.anywhere(probe) && (wanted || !q.probes[probe].phrase)
	}))
}

func (q *longFilesQuery) weigh(files []longFile) {
	q.weight = make([]float64, len(q.probes))
	for probe := range q.weight {
		holding := 0
		for _, file := range files {
			if file.held.anywhere(probe) {
				holding++
			}
		}
		q.weight[probe] = math.Log1p(float64(len(files)) / float64(max(holding, 1)))
	}
}

func (c *longFilesCondition) holds(held func(probe int, wanted bool) bool) bool {
	return c.holdsAs(held, true)
}

func (c *longFilesCondition) holdsAs(held func(probe int, wanted bool) bool, wanted bool) bool {
	part := func(c longFilesCondition) bool { return c.holdsAs(held, wanted) }
	switch c.operator {
	case '!':
		return !c.parts[0].holdsAs(held, !wanted)
	case '&':
		return !slices.ContainsFunc(c.parts, func(c longFilesCondition) bool { return !part(c) })
	case '|':
		return slices.ContainsFunc(c.parts, part)
	}
	return held(c.probe, wanted)
}

type longFilesConditionReader struct {
	text   string
	at     int
	failed bool
}

func (r *longFilesConditionReader) either() longFilesCondition {
	return r.joined('|', func() longFilesCondition { return r.joined('&', r.phrase) })
}

func (r *longFilesConditionReader) joined(operator byte, part func() longFilesCondition) longFilesCondition {
	parts := []longFilesCondition{part()}
	for r.takes(operator) {
		parts = append(parts, part())
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return longFilesCondition{operator: operator, parts: parts}
}

func (r *longFilesConditionReader) phrase() longFilesCondition {
	r.skipBlanks()
	start := r.at
	condition := r.single()
	distance, more := r.takesDistance()
	if !more {
		return condition
	}
	var pattern longFilesPhrasePattern
	pattern.add(0, condition)
	for more {
		pattern.add(distance, r.single())
		distance, more = r.takesDistance()
	}
	text := strings.TrimRight(r.text[start:r.at], " ")
	return longFilesCondition{held: longFilesProbe{lexemes: longFilesLexemes(text), query: text, pattern: pattern.longest, phrase: true}}
}

func (r *longFilesConditionReader) single() longFilesCondition {
	switch {
	case r.takes('!'):
		return longFilesCondition{operator: '!', parts: []longFilesCondition{r.single()}}
	case r.takes('('):
		condition := r.either()
		r.failed = !r.takes(')') || r.failed
		return condition
	}
	lexeme, ok := longFilesLexemeAt(r.text, &r.at)
	r.failed = !ok || r.failed
	return longFilesCondition{held: longFilesWord(lexeme)}
}

func (r *longFilesConditionReader) skipBlanks() {
	for r.at < len(r.text) && r.text[r.at] == ' ' {
		r.at++
	}
}

func (r *longFilesConditionReader) takes(symbol byte) bool {
	r.skipBlanks()
	if r.failed || r.at == len(r.text) || r.text[r.at] != symbol {
		return false
	}
	r.at++
	return true
}

func (r *longFilesConditionReader) takesDistance() (distance int, ok bool) {
	r.skipBlanks()
	if r.failed || r.at == len(r.text) || r.text[r.at] != '<' {
		return 0, false
	}
	written, _, closed := strings.Cut(r.text[r.at+1:], ">")
	distance = 1
	if written != "-" {
		var err error
		distance, err = strconv.Atoi(written)
		closed = closed && err == nil
	}
	if !closed {
		r.failed = true
		return 0, false
	}
	r.at += len(written) + len("<>")
	return distance, true
}

func longFilesLexemeAt(text string, at *int) (string, bool) {
	if *at == len(text) || text[*at] != '\'' {
		return "", false
	}
	var lexeme strings.Builder
	for next := *at + 1; next < len(text); next++ {
		doubled := next+1 < len(text) && text[next+1] == text[next]
		switch {
		case text[next] == '\'' && !doubled:
			*at = next + 1
			return lexeme.String(), true
		case text[next] == '\'' || text[next] == '\\' && doubled:
			next++
		}
		lexeme.WriteByte(text[next])
	}
	return "", false
}

func longFilesLexemes(text string) []string {
	var lexemes []string
	for at := 0; at < len(text); {
		if lexeme, ok := longFilesLexemeAt(text, &at); ok {
			if !slices.Contains(lexemes, lexeme) {
				lexemes = append(lexemes, lexeme)
			}
			continue
		}
		at++
	}
	return lexemes
}
