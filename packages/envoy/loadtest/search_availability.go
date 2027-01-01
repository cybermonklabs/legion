package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
)

const searchPreparedPlanFile = "search-plan.json"

type searchAvailability struct {
	Scope         string            `json:"scope"`
	TrialsPerCell int               `json:"trials_per_cell"`
	ReplacedShare float64           `json:"replaced_share"`
	UnsentShare   float64           `json:"unsent_share"`
	Shortfalls    []searchShortfall `json:"shortfalls,omitempty"`
}

type searchShortfall struct {
	searchCell
	Why           string  `json:"why"`
	ReplacedShare float64 `json:"replaced_share"`
	UnsentShare   float64 `json:"unsent_share"`
}

func (s *searchSampler) availability() []searchAvailability {
	const trials = 256
	p := s.input.Profile
	var out []searchAvailability
	for _, scope := range []string{"every", "one"} {
		scopeCount := 0
		for _, row := range p.Mix {
			if row.Scope == scope {
				scopeCount += row.Searches
			}
		}
		type trial struct {
			searchDraw
			searches int
		}
		var cells []trial
		for _, cell := range p.Joint {
			cells = append(cells, trial{searchDraw{searchCell: cell.searchCell, Kinds: "all"}, cell.Searches})
		}
		if p.Quotes != nil {
			scopeCount += p.Quotes.searches(scope)
			for _, row := range p.Quotes.Searches {
				cells = append(cells, trial{searchDraw{searchCell: searchCell{Scope: row.Scope, Form: searchFormQuotes, Words: row.Outside, Class: row.Class}, Kinds: row.Kinds}, row.Searches})
			}
		}
		if scopeCount == 0 {
			continue
		}
		result := searchAvailability{Scope: scope, TrialsPerCell: trials}
		for i, cell := range cells {
			if cell.Scope != scope {
				continue
			}
			r := rand.New(rand.NewPCG(uint64(i+1), 157))
			weight := float64(cell.searches) / float64(scopeCount*trials)
			shortfalls := map[string]*searchShortfall{}
			for range trials {
				actual := s.fill(r, cell.searchDraw, float64(cell.searches))
				reason := actual.Replaced
				if actual.Missing != "" {
					reason = actual.Missing
				}
				if reason == "" {
					continue
				}
				row := shortfalls[reason]
				if row == nil {
					row = &searchShortfall{searchCell: cell.searchCell, Why: reason}
					shortfalls[reason] = row
				}
				if actual.Missing != "" {
					row.UnsentShare += weight
					result.UnsentShare += weight
				} else {
					row.ReplacedShare += weight
					result.ReplacedShare += weight
				}
			}
			for _, reason := range sortedKeys(shortfalls) {
				result.Shortfalls = append(result.Shortfalls, *shortfalls[reason])
			}
		}
		out = append(out, result)
	}
	return out
}

func searchAvailabilityLine(rows []searchAvailability) string {
	var text strings.Builder
	text.WriteString("search text before any load: ")
	for i, row := range rows {
		if i > 0 {
			text.WriteString("; ")
		}
		fmt.Fprintf(&text, "%s: %.4f replaced, %.4f unsent", row.Scope, row.ReplacedShare, row.UnsentShare)
	}
	return text.String()
}

func (s *searchSampler) writePreparedPlan(dir string) (*searchRecord, error) {
	s.pools.availability = s.availability()
	if s.input.Profile.Quotes != nil {
		s.pools.phraseRows = s.phraseRows()
	}
	record := newSearchLedger(s.input).record(s.pools)
	bytes, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, searchPreparedPlanFile), append(bytes, '\n'), 0644); err != nil {
		return nil, fmt.Errorf("write prepared search plan: %w", err)
	}
	return record, nil
}
