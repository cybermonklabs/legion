package main

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	searchKeyAlone      = "key alone"
	searchKeyAmongWords = "key among words"
)

type searchCell struct {
	Scope string `json:"scope,omitempty"`
	Form  string `json:"form"`
	Words int    `json:"words,omitempty"`
	Class int    `json:"heaviest_word_class"`
}

type searchProfileRow struct {
	searchCell
	Kinds     string `json:"kinds,omitempty"`
	WordClass int    `json:"word_class,omitempty"`
	Searches  int    `json:"searches"`
}

type searchProjectWeight struct {
	Size  json.RawMessage `json:"share_of_all_items"`
	Share float64         `json:"share_of_one_project_searches"`
}

func (s searchProjectWeight) size() (share float64, below bool, err error) {
	if err := json.Unmarshal(s.Size, &share); err == nil {
		return share, false, nil
	}
	var group string
	if err := json.Unmarshal(s.Size, &group); err != nil {
		return 0, false, err
	}
	if strings.HasPrefix(group, "no item") {
		return 0, false, nil
	}
	_, err = fmt.Sscanf(group, "under %f", &share)
	return share, true, err
}

type searchProfile struct {
	Version     int                        `json:"version"`
	Sample      int                        `json:"sample"`
	Source      string                     `json:"source"`
	Definitions map[string]json.RawMessage `json:"definitions"`
	Limits      []float64                  `json:"class_limits_as_share_of_all_items"`
	Mix         []searchProfileRow         `json:"mix"`
	Words       []searchProfileRow         `json:"words_by_form"`
	Joint       []searchProfileRow         `json:"mix_joint_with_words"`
	Other       []searchProfileRow         `json:"other_word_classes,omitempty"`
	Projects    []searchProjectWeight      `json:"one_project_searches_by_project_size"`
	Quotes      *searchQuotes              `json:"quotes,omitempty"`
	Repeats     *searchRepeats             `json:"repeats,omitempty"`
}

type searchProfileInput struct {
	Name    string        `json:"name"`
	SHA256  string        `json:"sha256"`
	Profile searchProfile `json:"profile"`
}

var searchForms = []string{searchKeyAlone, searchKeyAmongWords, "one other word", "words"}

func readSearchProfile(path string) (*searchProfileInput, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-search-profile: %w", err)
	}
	var p searchProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("-search-profile: %w", err)
	}
	if err := p.check(); err != nil {
		return nil, fmt.Errorf("-search-profile: %w", err)
	}
	return &searchProfileInput{Name: filepath.Base(path), SHA256: sha256Hex(b), Profile: p}, nil
}

func checkClassLimits(limits []float64) error {
	if len(limits) != searchWordClasses-1 {
		return fmt.Errorf("four class limits are required")
	}
	for i, v := range limits {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v >= 1 || (i > 0 && v <= limits[i-1]) {
			return fmt.Errorf("invalid class limit %g", v)
		}
	}
	return nil
}

func (p searchProfile) check() error {
	for _, rows := range [][]searchProfileRow{p.Mix, p.Words, p.Joint, p.Other} {
		for _, row := range rows {
			if !slices.Contains(searchForms, row.Form) {
				return fmt.Errorf("unknown form %q", row.Form)
			}
			if row.Class < 0 || row.Class > 5 || row.WordClass < 0 || row.WordClass > 5 {
				return fmt.Errorf("unknown class %d or word class %d", row.Class, row.WordClass)
			}
			if row.Scope != "" && row.Scope != "every" && row.Scope != "one" {
				return fmt.Errorf("unknown scope %q", row.Scope)
			}
			if row.Searches <= 0 || row.Words < 0 || row.Words > 16 {
				return fmt.Errorf("invalid searches or words for %s", row.Form)
			}
		}
	}
	if p.Version < 2 || p.Version > 4 {
		return fmt.Errorf("version %d is not 2, 3 or 4", p.Version)
	}
	if (p.Version == 4) != (p.Quotes != nil) {
		return fmt.Errorf("version %d has quotes %t, and version 4 alone has them", p.Version, p.Quotes != nil)
	}
	if p.Repeats != nil {
		if err := p.Repeats.check(); err != nil {
			return err
		}
	}
	if err := checkClassLimits(p.Limits); err != nil {
		return err
	}
	if p.Sample <= 0 || len(p.Mix) == 0 || len(p.Words) == 0 || len(p.Joint) == 0 || len(p.Projects) == 0 {
		return fmt.Errorf("sample, mix, words_by_form, mix_joint_with_words and project sizes are required")
	}
	for _, key := range []string{"day", "population", "not_in_it"} {
		if len(p.Definitions[key]) == 0 {
			return fmt.Errorf("definitions.%s is required", key)
		}
	}
	sum := 0
	for _, row := range p.Mix {
		if row.Scope == "" || row.Class == 0 || (row.Kinds != "all" && row.Kinds != "some") {
			return fmt.Errorf("mix row needs scope, kinds and class")
		}
		sum += row.Searches
	}
	if p.Quotes != nil {
		if err := p.Quotes.check(); err != nil {
			return err
		}
	}
	if sum += p.Quotes.searches(); sum != p.Sample {
		return fmt.Errorf("mix and quotes hold %d searches, sample is %d", sum, p.Sample)
	}
	for _, row := range p.Joint {
		if row.Class == 0 || row.Words == 0 || row.Scope == "" {
			return fmt.Errorf("joint row needs scope, words and class")
		}
	}
	for _, row := range p.Words {
		n := 0
		for _, j := range p.Joint {
			if j.Scope == row.Scope && j.Form == row.Form && j.Words == row.Words {
				n += j.Searches
			}
		}
		if n != row.Searches {
			return fmt.Errorf("joint count %d differs from word count %d for %s/%s/%d", n, row.Searches, row.Scope, row.Form, row.Words)
		}
	}
	for i, row := range p.Other {
		if row.WordClass < 1 || row.WordClass > row.Class || row.Words == 0 {
			return fmt.Errorf("invalid other word class %d for maximum class %d", row.WordClass, row.Class)
		}
		for _, prev := range p.Other[:i] {
			if prev.Form == row.Form && prev.Words == row.Words && prev.Class == row.Class && prev.WordClass == row.WordClass && (prev.Scope == row.Scope || prev.Scope == "" || row.Scope == "") {
				return fmt.Errorf("other word class %d has duplicate scoped or pooled rows for %s/%d/%d", row.WordClass, row.Form, row.Words, row.Class)
			}
		}
	}
	total := 0.0
	for _, row := range p.Projects {
		if math.IsNaN(row.Share) || math.IsInf(row.Share, 0) || row.Share <= 0 {
			return fmt.Errorf("invalid project search share %g", row.Share)
		}
		total += row.Share
	}
	if math.Abs(total-1) > .001 {
		return fmt.Errorf("project search shares sum to %g", total)
	}
	return nil
}

func pickSearchWeight(r *rand.Rand, weights []float64) int {
	total := 0.0
	for _, w := range weights {
		total += w
	}
	if total <= 0 {
		return -1
	}
	at := r.Float64() * total
	for i, w := range weights {
		at -= w
		if at < 0 {
			return i
		}
	}
	return len(weights) - 1
}

func (p searchProfile) otherWeights(cell searchCell) (weights [5]float64) {
	scoped := [2]float64{}
	for _, row := range p.Other {
		if row.Form == cell.Form && row.Words == cell.Words && row.Class == cell.Class {
			if row.Scope == "every" {
				scoped[0] += float64(row.Searches)
			}
			if row.Scope == "one" {
				scoped[1] += float64(row.Searches)
			}
		}
	}
	fraction := .5
	if scoped[0]+scoped[1] > 0 {
		fraction = scoped[0] / (scoped[0] + scoped[1])
		if cell.Scope == "one" {
			fraction = 1 - fraction
		}
	}
	for _, row := range p.Other {
		if row.Form != cell.Form || row.Words != cell.Words || row.Class != cell.Class {
			continue
		}
		if row.Scope == cell.Scope {
			weights[row.WordClass-1] += float64(row.Searches)
		}
		if row.Scope == "" {
			weights[row.WordClass-1] += fraction * float64(row.Searches)
		}
	}
	return weights
}

func (p searchProfile) scopeSearches(scope string) (quoted, plain float64) {
	for _, row := range p.Mix {
		if row.Scope == scope {
			plain += float64(row.Searches)
		}
	}
	if p.Quotes != nil {
		for _, row := range p.Quotes.Searches {
			if row.Scope == scope {
				quoted += float64(row.Searches)
			}
		}
	}
	return quoted, plain
}
