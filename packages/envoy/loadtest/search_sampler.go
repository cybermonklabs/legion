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
	Kinds        string  `json:"kinds"`
	ProjectSize  string  `json:"project_size,omitempty"`
	ProjectShare float64 `json:"project_item_share"`
	Missing      string  `json:"missing,omitempty"`
	Replaced     string  `json:"replaced,omitempty"`
	ActualClass  int     `json:"actual_class,omitempty"`
	Text         string  `json:"-"`
	Project      string  `json:"-"`
	Key          string  `json:"-"`
}

type searchSampler struct {
	input          *searchProfileInput
	pools          *searchPools
	replaceMissing bool
}

func (s *searchSampler) draw(r *rand.Rand, scope string) searchDraw {
	p := s.input.Profile
	out := searchDraw{searchCell: searchCell{Scope: scope}}
	var formWeights [8]float64
	for _, row := range p.Mix {
		if row.Scope == scope {
			for i, form := range searchForms {
				if row.Form == form {
					kind := 0
					if row.Kinds == "some" {
						kind = 1
					}
					formWeights[2*i+kind] += float64(row.Searches)
				}
			}
		}
	}
	at := pickSearchWeight(r, formWeights[:])
	if at < 0 {
		out.Missing = "profile holds no form for scope"
		return out
	}
	out.Form = searchForms[at/2]
	out.Kinds = "all"
	if at%2 == 1 {
		out.Kinds = "some"
	}
	var wordWeights [16]float64
	for _, row := range p.Words {
		if row.Scope == scope && row.Form == out.Form {
			wordWeights[row.Words-1] += float64(row.Searches)
		}
	}
	at = pickSearchWeight(r, wordWeights[:])
	if at < 0 {
		out.Missing = "profile holds no word count"
		return out
	}
	out.Words = at + 1
	var classWeights [5]float64
	for _, row := range p.Joint {
		if row.Scope == scope && row.Form == out.Form && row.Words == out.Words {
			classWeights[row.Class-1] += float64(row.Searches)
		}
	}
	at = pickSearchWeight(r, classWeights[:])
	if at < 0 {
		out.Missing = "profile holds no maximum class"
		return out
	}
	out.Class = at + 1
	return s.fill(r, out, classWeights[out.Class-1])
}

func (s *searchSampler) fill(r *rand.Rand, out searchDraw, cellSearches float64) searchDraw {
	if s.pools == nil {
		return out
	}
	p := s.input.Profile
	if out.Scope == "one" {
		weights := make([]float64, len(p.Projects))
		for i, row := range p.Projects {
			weights[i] = row.Share
		}
		at := pickSearchWeight(r, weights)
		size := p.Projects[at]
		out.ProjectSize = string(size.Size)
		choices := s.pools.projectMatch(size)
		if len(choices) == 0 && s.replaceMissing {
			choices = s.pools.nearestProject(size)
			if len(choices) > 0 {
				out.Replaced = "project-size group unavailable"
			}
		}
		if len(choices) == 0 {
			out.Missing = "copy has no matching project size"
			return out
		}
		project := s.pools.projects[choices[r.IntN(len(choices))]]
		out.Project = project.key
		out.ProjectShare = float64(project.items) / float64(s.pools.total)
	}
	actual := s.materialize(r, out, out.Class, cellSearches)
	if actual.Missing == "" || !s.replaceMissing {
		return actual
	}
	reason := actual.Missing
	for distance := 1; distance <= 4; distance++ {
		for _, class := range []int{out.Class + distance, out.Class - distance} {
			if class < 1 || class > 5 {
				continue
			}
			replacement := s.materialize(r, out, class, cellSearches)
			if replacement.Missing == "" {
				replacement.Replaced = joinSearchReplacement(out.Replaced, reason)
				return replacement
			}
		}
	}
	return actual
}

func (s *searchSampler) materialize(r *rand.Rand, out searchDraw, class int, cellSearches float64) searchDraw {
	out.ActualClass = class
	var key *searchKey
	if out.Form == "key alone" || out.Form == "key among words" {
		count := 0
		for i := range s.pools.projects {
			for ci := range class {
				if out.Form == "key alone" && ci != class-1 {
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
			for ci := range class {
				if out.Form == "key alone" && ci != class-1 {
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
	if len(s.pools.terms[class-1]) == 0 && searchNeedsWitness(key, class) {
		out.Missing = "copy has no stable word in the required maximum class"
		return out
	}
	var parts [64]string
	used := make(map[string]bool, 32)
	n := 0
	if key != nil {
		parts[n] = key.text
		n++
		for _, word := range key.lexemes {
			used[word] = true
		}
	}
	choose := func(wanted int) (string, int) {
		class := wanted
		if s.replaceMissing {
			class = s.nearestTermClass(wanted, out.ActualClass, used)
		}
		if class == 0 {
			return "", 0
		}
		terms := s.pools.terms[class-1]
		if len(terms) == 0 {
			return "", 0
		}
		start := r.IntN(len(terms))
		for i := range len(terms) {
			word := terms[(start+i)%len(terms)]
			if !used[word] {
				used[word] = true
				return word, class
			}
		}
		return "", 0
	}
	if searchNeedsWitness(key, class) {
		terms := s.pools.terms[class-1]
		word := ""
		if len(terms) > 0 {
			start := r.IntN(len(terms))
			for i := range len(terms) {
				candidate := terms[(start+i)%len(terms)]
				if !used[candidate] {
					word = candidate
					used[word] = true
					break
				}
			}
		}
		if word == "" {
			out.Missing = "copy has no distinct maximum witness"
			return out
		}
		parts[n] = word
		n++
	}
	other := s.input.Profile.otherWeights(out.searchCell)
	otherTotal := 0.0
	for _, weight := range other {
		otherTotal += weight
	}
	remaining := max(0, out.Words-n)
	if otherTotal > 0 && cellSearches > 0 {
		mean := otherTotal / cellSearches
		remaining = int(math.Floor(mean))
		if r.Float64() < mean-float64(remaining) {
			remaining++
		}
		remaining = max(remaining, out.Words-n)
	}
	if key != nil && n == 1 {
		remaining = max(1, remaining)
	}
	if n+remaining > len(parts) {
		out.Missing = "profile requires more than 64 distinct query lexemes"
		return out
	}
	for range remaining {
		wanted := 0
		if otherTotal > 0 {
			wanted = pickSearchWeight(r, other[:]) + 1
		} else {
			var sizes [5]float64
			for ci := range class {
				sizes[ci] = float64(len(s.pools.terms[ci]))
			}
			wanted = pickSearchWeight(r, sizes[:]) + 1
		}
		if wanted == 0 {
			out.Missing = "copy holds no remaining word"
			return out
		}
		word, actual := choose(wanted)
		if word == "" {
			out.Missing = fmt.Sprintf("copy has no unused word of other-word class %d", wanted)
			return out
		}
		if actual != wanted {
			out.Replaced = joinSearchReplacement(out.Replaced, "other-word class unavailable")
		}
		parts[n] = word
		n++
	}
	if n < out.Words {
		out.Missing = "copy cannot supply the number of words"
		return out
	}
	var text strings.Builder
	for i, word := range parts[:n] {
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
	return out
}

func (s *searchSampler) nearestTermClass(wanted, maximum int, used map[string]bool) int {
	for distance := range 5 {
		for _, class := range []int{wanted + distance, wanted - distance} {
			if class < 1 || class > maximum {
				continue
			}
			for _, word := range s.pools.terms[class-1] {
				if !used[word] {
					return class
				}
			}
		}
	}
	return 0
}

func joinSearchReplacement(a, b string) string {
	if a == "" {
		return b
	}
	if strings.Contains(a, b) {
		return a
	}
	return a + "; " + b
}

// The profile excludes key lexemes and one maximum of the whole query, including its key.
func searchNeedsWitness(key *searchKey, class int) bool { return key == nil || key.class != class }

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
