package main

import (
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

type searchDraw struct {
	searchCell
	Kinds        string
	ProjectSize  string
	ProjectShare float64
	Missing      string
	Replaced     string
	ActualClass  int
	Text         string
	Project      string
	Key          string
	Quotes       *searchQuoteRow
	Phrases      []searchPhrase
	Repeat       bool
	KeywordsOnly bool
}

type searchSampler struct {
	input          *searchProfileInput
	pools          *searchPools
	replaceMissing bool
}

func (s *searchSampler) draw(r *rand.Rand, scope string) searchDraw {
	p := s.input.Profile
	out := searchDraw{searchCell: searchCell{Scope: scope}}
	if p.Quotes != nil {
		if quoted, plain := p.scopeSearches(scope); pickSearchWeight(r, []float64{quoted, plain}) == 0 {
			return s.drawQuotes(r, scope)
		}
	}
	var forms [8]float64
	for _, row := range p.Mix {
		if row.Scope != scope {
			continue
		}
		for i, form := range searchForms {
			if row.Form == form {
				kind := 0
				if row.Kinds == "some" {
					kind = 1
				}
				forms[2*i+kind] += float64(row.Searches)
			}
		}
	}
	at := pickSearchWeight(r, forms[:])
	if at < 0 {
		out.Missing = "the profile holds no search of this scope"
		return out
	}
	out.Form, out.Kinds = searchForms[at/2], "all"
	if at%2 != 0 {
		out.Kinds = "some"
	}
	var words [16]float64
	for _, row := range p.Words {
		if row.Scope == scope && row.Form == out.Form {
			words[row.Words-1] += float64(row.Searches)
		}
	}
	if at = pickSearchWeight(r, words[:]); at < 0 {
		out.Missing = "the profile holds no number of words of this form"
		return out
	}
	out.Words = at + 1
	var classes [searchWordClasses]float64
	for _, row := range p.Joint {
		if row.Scope == scope && row.Form == out.Form && row.Words == out.Words {
			classes[row.Class-1] += float64(row.Searches)
		}
	}
	if at = pickSearchWeight(r, classes[:]); at < 0 {
		out.Missing = "the profile holds no heaviest-word class of this form and number of words"
		return out
	}
	out.Class = at + 1
	return s.fill(r, out, classes[at])
}

func (s *searchSampler) fill(r *rand.Rand, out searchDraw, cellSearches float64) searchDraw {
	if s.pools == nil {
		return out
	}
	if !s.drawProject(r, &out) {
		return out
	}
	actual := s.materialize(r, out, out.Class, cellSearches)
	reason := actual.Missing
	for distance := 1; s.replaceMissing && actual.Missing != "" && distance < searchWordClasses; distance++ {
		for _, class := range []int{out.Class + distance, out.Class - distance} {
			if class < 1 || class > searchWordClasses || actual.Missing == "" {
				continue
			}
			if other := s.materialize(r, out, class, cellSearches); other.Missing == "" {
				other.Replaced = joinSearchReplacement(other.Replaced, reason)
				actual = other
			}
		}
	}
	return actual
}

func (s *searchSampler) drawProject(r *rand.Rand, out *searchDraw) bool {
	if out.Scope == "one" {
		sizes := s.input.Profile.Projects
		weights := make([]float64, 0, 16)
		for _, row := range sizes {
			weights = append(weights, row.Share)
		}
		size := sizes[pickSearchWeight(r, weights)]
		out.ProjectSize = string(size.Size)
		choices := s.pools.projectMatch(size)
		if len(choices) == 0 && s.replaceMissing {
			choices = s.pools.nearestProject(size)
			out.Replaced = "the copy holds no project of this size group"
		}
		if len(choices) == 0 {
			out.Missing = "the copy holds no project of this size group"
			return false
		}
		project := s.pools.Projects[choices[r.IntN(len(choices))]]
		out.Project, out.ProjectShare = project.Key, s.pools.itemShare(project)
	}
	return true
}

func (s *searchSampler) materialize(r *rand.Rand, out searchDraw, class int, cellSearches float64) searchDraw {
	out.ActualClass = class
	used := make([]string, 0, 66)
	parts := make([]string, 0, 64)
	var key *searchKey
	if out.Form == searchKeyAlone || out.Form == searchKeyAmongWords {
		lightest := 1
		if out.Form == searchKeyAlone {
			lightest = class
		}
		if key = s.pools.key(r, lightest, class); key == nil {
			out.Missing = "the copy holds no issue key of the heaviest-word class"
			return out
		}
		out.Key, parts = key.Text, append(parts, key.Text)
		used = append(used, key.Lexemes...)
	}
	if out.Form == searchKeyAlone {
		out.Text = key.Text
		return out
	}
	if key == nil || key.Class != class {
		word := s.pools.word(r, class, used)
		if word == "" {
			out.Missing = "the copy holds no word of the heaviest-word class"
			return out
		}
		parts = append(parts, word)
		used = append(used, word)
	}
	others := out.Words - len(parts)
	weights, total := s.input.Profile.otherWeights(out.searchCell), 0.0
	for _, weight := range weights {
		total += weight
	}
	if total > 0 {
		mean := total / cellSearches
		lexemes := int(mean)
		if r.Float64() < mean-float64(lexemes) {
			lexemes++
		}
		others = max(others, lexemes)
	} else {
		for i := range class {
			weights[i] = float64(len(s.pools.Terms[i]))
		}
	}
	if key != nil && len(parts) == 1 {
		others = max(others, 1)
	}
	if others+len(parts) > 64 {
		out.Missing = "profile requires more than 64 distinct query lexemes"
		return out
	}
	for range others {
		wanted := pickSearchWeight(r, weights[:]) + 1
		word, replaced := s.otherWord(r, wanted, class, used)
		if word == "" {
			out.Missing = "the copy holds no unused word of an other word's class"
			return out
		}
		if replaced {
			out.Replaced = joinSearchReplacement(out.Replaced, "the copy holds no unused word of an other word's class")
		}
		parts = append(parts, word)
		used = append(used, word)
	}
	var text strings.Builder
	for i, word := range parts {
		if i > 0 {
			if i < out.Words {
				text.WriteByte(' ')
			} else {
				text.WriteByte(',')
			}
		}
		text.WriteString(word)
	}
	out.Text = text.String()
	out.boundText()
	return out
}

func (d *searchDraw) boundText() {
	if len(d.Text) > contracts.SearchQueryMax {
		d.Missing = fmt.Sprintf("the drawn text is longer than the server's %d characters", contracts.SearchQueryMax)
	}
}

func (s *searchSampler) otherWord(r *rand.Rand, wanted, heaviest int, used []string) (word string, replaced bool) {
	if wanted < 1 {
		return "", false
	}
	if word := s.pools.word(r, wanted, used); word != "" || !s.replaceMissing {
		return word, false
	}
	for distance := 1; distance < searchWordClasses; distance++ {
		for _, class := range []int{wanted + distance, wanted - distance} {
			if class < 1 || class > heaviest {
				continue
			}
			if word := s.pools.word(r, class, used); word != "" {
				return word, true
			}
		}
	}
	return "", false
}

func joinSearchReplacement(a, b string) string {
	if a == "" || a == b {
		return b
	}
	return a + "; " + b
}

func (d searchDraw) query(keyword bool) string {
	if d.Missing != "" {
		return ""
	}
	q := url.Values{"q": {d.Text}}
	if keyword {
		q.Set("keywords_only", "true")
	}
	if d.Project != "" {
		q.Set("project", d.Project)
	}
	if d.Kinds == "some" {
		q.Set("kind", "issue")
	}
	return q.Encode()
}
