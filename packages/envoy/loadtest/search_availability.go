package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
)

const searchPreparedPlanFile = "search-plan.json"

type searchAvailability struct {
	Scope         string  `json:"scope"`
	TrialsPerCell int     `json:"trials_per_cell"`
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
		result := searchAvailability{Scope: scope, TrialsPerCell: trials}
		if scopeCount == 0 {
			continue
		}
		for i, cell := range p.Joint {
			if cell.Scope != scope {
				continue
			}
			r := rand.New(rand.NewPCG(uint64(i+1), 157))
			weight := float64(cell.Searches) / float64(scopeCount*trials)
			for range trials {
				draw := searchDraw{searchCell: cell.searchCell, Kinds: "all"}
				if scope == "one" {
					weights := make([]float64, len(p.Projects))
					for j, row := range p.Projects {
						weights[j] = row.Share
					}
					row := p.Projects[pickSearchWeight(r, weights)]
					draw.ProjectSize = string(row.Size)
					choices := s.pools.projectMatch(row)
					if len(choices) == 0 && s.replaceMissing {
						choices = s.pools.nearestProject(row)
						if len(choices) > 0 {
							draw.Replaced = "project-size group unavailable"
						}
					}
					if len(choices) == 0 {
						result.UnsentShare += weight
						continue
					}
					draw.Project = s.pools.projects[choices[r.IntN(len(choices))]].key
				}
				actual := s.materialize(r, draw, cell.Class, float64(cell.Searches))
				if actual.Missing != "" && s.replaceMissing {
					for distance := 1; distance <= 4 && actual.Missing != ""; distance++ {
						for _, class := range []int{cell.Class + distance, cell.Class - distance} {
							if class < 1 || class > 5 {
								continue
							}
							candidate := s.materialize(r, draw, class, float64(cell.Searches))
							if candidate.Missing == "" {
								candidate.Replaced = joinSearchReplacement(candidate.Replaced, actual.Missing)
								actual = candidate
								break
							}
						}
					}
				}
				if actual.Missing != "" {
					result.UnsentShare += weight
				} else if actual.Replaced != "" {
					result.ReplacedShare += weight
				}
			}
		}
		out = append(out, result)
	}
	return out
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
