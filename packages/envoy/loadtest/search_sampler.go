package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"net/url"
	"strings"
)

type searchDraw struct {
	searchCell
	Kinds       string `json:"kinds"`
	ProjectSize string `json:"project_size,omitempty"`
	Missing     string `json:"missing,omitempty"`
	Text        string `json:"-"`
	Project     string `json:"-"`
	Key         string `json:"-"`
}

type searchSampler struct {
	input *searchProfileInput
	pools *searchPools
}

func (s *searchSampler) draw(r *rand.Rand, scope string) searchDraw {
	p := s.input.Profile
	out := searchDraw{searchCell: searchCell{Scope: scope}}
	var rows []searchProfileRow
	var weights []float64
	for _, row := range p.Mix {
		if row.Scope == scope {
			rows = append(rows, row)
			weights = append(weights, float64(row.Searches))
		}
	}
	at := pickSearchWeight(r, weights)
	if at < 0 {
		out.Missing = "profile holds no form for scope"
		return out
	}
	out.Form, out.Kinds = rows[at].Form, rows[at].Kinds
	rows, weights = nil, nil
	for _, row := range p.Words {
		if row.Scope == scope && row.Form == out.Form {
			rows = append(rows, row)
			weights = append(weights, float64(row.Searches))
		}
	}
	at = pickSearchWeight(r, weights)
	if at < 0 {
		out.Missing = "profile holds no word count"
		return out
	}
	out.Words = rows[at].Words
	rows, weights = nil, nil
	for _, row := range p.Joint {
		if row.Scope == scope && row.Form == out.Form && row.Words == out.Words {
			rows = append(rows, row)
			weights = append(weights, float64(row.Searches))
		}
	}
	at = pickSearchWeight(r, weights)
	if at < 0 {
		out.Missing = "profile holds no maximum class"
		return out
	}
	out.Class = rows[at].Class
	cellSearches := rows[at].Searches
	if s.pools == nil {
		out.Missing = "copy search pools have not been prepared"
		return out
	}
	project := -1
	if scope == "one" {
		weights = nil
		for _, row := range p.Projects {
			weights = append(weights, row.Share)
		}
		at = pickSearchWeight(r, weights)
		out.ProjectSize = string(p.Projects[at].Size)
		choices := s.pools.projectMatch(p.Projects[at])
		if len(choices) == 0 {
			out.Missing = "copy has no matching project size"
			return out
		}
		project = choices[r.IntN(len(choices))]
		out.Project = s.pools.projects[project].key
	}
	var key *searchKey
	if out.Form == "key alone" || out.Form == "key among words" {
		count := 0
		for i := range s.pools.projects {
			for ci := range out.Class {
				if out.Form == "key alone" && ci != out.Class-1 {
					continue
				}
				count += len(s.pools.projects[i].keys[ci])
			}
		}
		if count == 0 {
			out.Missing = "copy has no existing key at the required maximum class"
			return out
		}
		at := r.IntN(count)
		for i := range s.pools.projects {
			for ci := range out.Class {
				if out.Form == "key alone" && ci != out.Class-1 {
					continue
				}
				keys := s.pools.projects[i].keys[ci]
				if at < len(keys) {
					key = &keys[at]
					break
				}
				at -= len(keys)
			}
			if key != nil {
				break
			}
		}
		out.Key = key.text
	}
	if out.Form == "key alone" {
		out.Text = key.text
		return out
	}
	if len(s.pools.terms[out.Class-1]) == 0 && (key == nil || key.class != out.Class) {
		out.Missing = "copy has no stable word in the required maximum class"
		return out
	}
	var parts []string
	used := map[string]bool{}
	if key != nil {
		parts = append(parts, key.text)
		for _, w := range key.lexemes {
			used[w] = true
		}
	}
	choose := func(class int) string {
		terms := s.pools.terms[class-1]
		if len(terms) == 0 {
			return ""
		}
		start := r.IntN(len(terms))
		for j := range len(terms) {
			word := terms[(start+j)%len(terms)]
			if !used[word] {
				used[word] = true
				return word
			}
		}
		return ""
	}
	if searchNeedsWitness(key, out.Class) {
		witness := choose(out.Class)
		if witness == "" {
			out.Missing = "copy has no distinct maximum witness"
			return out
		}
		parts = append(parts, witness)
	}
	other := p.otherWeights(out.searchCell)
	otherTotal := 0.0
	for _, n := range other {
		otherTotal += n
	}
	remaining := max(0, out.Words-len(parts))
	if otherTotal > 0 {
		mean := otherTotal / float64(cellSearches)
		remaining = int(math.Floor(mean))
		if r.Float64() < mean-float64(remaining) {
			remaining++
		}
		remaining = max(remaining, out.Words-len(parts))
	}
	if key != nil && len(parts) == 1 {
		remaining = max(1, remaining)
	}
	for range remaining {
		class := 0
		if otherTotal > 0 {
			class = pickSearchWeight(r, other[:]) + 1
		} else {
			var sizes [5]float64
			for ci := range out.Class {
				sizes[ci] = float64(len(s.pools.terms[ci]))
			}
			class = pickSearchWeight(r, sizes[:]) + 1
			if class == 0 {
				out.Missing = "copy holds no remaining word"
				return out
			}
		}
		word := choose(class)
		if word == "" {
			out.Missing = fmt.Sprintf("copy has no unused word of other-word class %d", class)
			return out
		}
		parts = append(parts, word)
	}
	if len(parts) < out.Words {
		out.Missing = "copy cannot supply the number of words"
		return out
	}
	groups := make([]string, out.Words)
	for i, part := range parts {
		j := min(i, out.Words-1)
		if groups[j] != "" {
			groups[j] += ","
		}
		groups[j] += part
	}
	out.Text = strings.Join(groups, " ")
	return out
}

// The profile excludes key lexemes and one maximum of the whole query, including its key.
func searchNeedsWitness(key *searchKey, class int) bool {
	return key == nil || key.class != class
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
		q.Set("kinds", "issue")
	}
	return q.Encode()
}
