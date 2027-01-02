package main

import (
	"fmt"
	"strings"
	"time"
)

const (
	searchArmKeywords = "keywords only"
	searchArmMeaning  = "by meaning"
	searchArmBoth     = "both"
)

var (
	searchRepeatDimension = [2]string{"repeat", "a search of the minutes before"}
	searchTimeKinds       = []string{searchKeyAlone, "one word", "several words", searchQuotesOrOR, "all"}
)

type searchKindTimes struct {
	Kind     string  `json:"kind"`
	Arm      string  `json:"arm"`
	Answered int     `json:"answered"`
	P50ms    float64 `json:"p50_ms"`
	P95ms    float64 `json:"p95_ms"`
	P99ms    float64 `json:"p99_ms"`
}

func (d *searchDraw) kind() string {
	switch d.Form {
	case searchKeyAlone, searchQuotesOrOR:
		return d.Form
	case "one other word":
		return "one word"
	}
	return "several words"
}

func (d *searchDraw) arm() string {
	if d.KeywordsOnly {
		return searchArmKeywords
	}
	return searchArmMeaning
}

func (d *searchDraw) dimensions() [][2]string {
	out := [][2]string{{"scope", d.Scope}, {"form", d.Form}, {"kinds", d.Kinds}}
	if d.Repeat {
		out = append(out, searchRepeatDimension)
	}
	if d.Quotes == nil {
		return append(out, [2]string{"words", fmt.Sprint(d.Words)}, [2]string{"class", fmt.Sprint(d.Class)})
	}
	out = append(out, d.Quotes.dimensions()...)
	for _, phrase := range d.Phrases {
		out = append(out, [2]string{"words of a quoted part", fmt.Sprint(len(phrase.Words))}, [2]string{"class of a quoted part", fmt.Sprint(phrase.PhraseClass)})
	}
	return out
}

func (r searchQuoteRow) dimensions() [][2]string {
	return [][2]string{{"quoted parts", fmt.Sprint(r.Parts)}, {"OR", fmt.Sprint(r.OR)}, {"words outside the quotes", fmt.Sprint(r.WordsOutside)}}
}

func (l *searchLedger) expectQuotes(q searchQuotes, sample int) {
	for _, row := range q.Searches {
		share := float64(row.Searches) / float64(sample)
		for _, kv := range append(row.dimensions(), [2]string{"scope", row.Scope}, [2]string{"form", searchQuotesOrOR}, [2]string{"kinds", row.Kinds}) {
			l.row(kv).ProductionShare += share
		}
	}
	parts := 0
	for _, part := range q.Parts {
		parts += part.Parts
	}
	for _, part := range q.Parts {
		share := float64(part.Parts) / float64(parts)
		l.row([2]string{"words of a quoted part", fmt.Sprint(part.Words)}).ProductionShare += share
		l.row([2]string{"class of a quoted part", fmt.Sprint(part.PhraseClass)}).ProductionShare += share
	}
}

func (p searchProfile) quotesQualification(pools *searchPools) string {
	if p.Quotes == nil {
		return ""
	}
	out := " Searches with words in quotes or an OR follow the profile's counts of parts and of words outside. Each part is drawn independently of the others, and an OR stands between all pieces of its search, since the profile records neither."
	if pools != nil {
		out += fmt.Sprintf(" The phrases are runs of words of the copy's own items, and a sample of %d items gives their classes. The shares of a quoted part are shares of all parts.", pools.PhraseItems)
	}
	return out
}

func (l *searchLedger) answered(d *searchDraw, took time.Duration) {
	if l == nil || d == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, kind := range []string{d.kind(), "all"} {
		for _, arm := range []string{d.arm(), searchArmBoth} {
			l.times[[2]string{kind, arm}] = append(l.times[[2]string{kind, arm}], took.Microseconds())
		}
	}
}

func (l *searchLedger) kindTimes() (out []searchKindTimes) {
	for _, kind := range searchTimeKinds {
		for _, arm := range []string{searchArmKeywords, searchArmMeaning, searchArmBoth} {
			took := l.times[[2]string{kind, arm}]
			if len(took) == 0 {
				continue
			}
			ms := func(q float64) float64 { return float64(quantileInt(took, q)) / 1000 }
			out = append(out, searchKindTimes{Kind: kind, Arm: arm, Answered: len(took), P50ms: ms(.5), P95ms: ms(.95), P99ms: ms(.99)})
		}
	}
	return out
}

func renderSearchTimes(b *strings.Builder, rows []searchKindTimes) {
	if len(rows) == 0 {
		return
	}
	fmt.Fprintln(b, "\n| kind of search | arm | answered | p50 ms | p95 ms | p99 ms |")
	fmt.Fprintln(b, "| --- | --- | ---: | ---: | ---: | ---: |")
	for _, row := range rows {
		fmt.Fprintf(b, "| %s | %s | %d | %.0f | %.0f | %.0f |\n", row.Kind, row.Arm, row.Answered, row.P50ms, row.P95ms, row.P99ms)
	}
}
