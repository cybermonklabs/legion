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
		quoted, plain := p.scopeSearches(scope)
		scopeCount := quoted + plain
		if scopeCount == 0 {
			continue
		}
		result := searchAvailability{Scope: scope, TrialsPerCell: trials}
		try := func(cell searchCell, searches int, draw func() searchDraw) {
			weight := float64(searches) / (scopeCount * trials)
			shortfalls := map[string]*searchShortfall{}
			for range trials {
				actual := draw()
				reason := actual.Replaced
				if actual.Missing != "" {
					reason = actual.Missing
				}
				if reason == "" {
					continue
				}
				row := shortfalls[reason]
				if row == nil {
					row = &searchShortfall{searchCell: cell, Why: reason}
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
		for i, cell := range p.Joint {
			if cell.Scope == scope {
				r := rand.New(rand.NewPCG(uint64(i+1), 157))
				try(cell.searchCell, cell.Searches, func() searchDraw {
					return s.fill(r, searchDraw{searchCell: cell.searchCell, Kinds: "all"}, float64(cell.Searches))
				})
			}
		}
		if p.Quotes != nil {
			for i, row := range p.Quotes.Searches {
				if row.Scope == scope {
					r := rand.New(rand.NewPCG(uint64(i+1), 173))
					try(searchCell{Scope: scope, Form: searchQuotesOrOR, Words: row.WordsOutside, Class: row.Class}, row.Searches, func() searchDraw { return s.fillQuotes(r, row) })
				}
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
