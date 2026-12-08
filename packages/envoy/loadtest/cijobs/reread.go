package cijobs

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// RereadTolerance is the largest share of the inventory's count a re-read may differ by.
// A zero inventory count therefore agrees only with a zero re-read.
const RereadTolerance = 0.05

// RereadCounts are one repository's record counts of one day, by axis.
type RereadCounts struct {
	Repository string             `json:"repository"`
	Axes       map[string]float64 `json:"axes"`
}

// RereadComparison is one repository's axis on the re-read day beside the inventory's.
type RereadComparison struct {
	Repository string  `json:"repository"`
	Axis       string  `json:"axis"`
	Inventory  float64 `json:"inventory"`
	Reread     float64 `json:"reread"`
	Agree      bool    `json:"agree"`
}

// RereadResult is ci-reread-<installation>-<day>.json: the day's independent counts and their
// comparison with the inventory. It names opaque repository ids only.
type RereadResult struct {
	Schema      string             `json:"schema"`
	Day         time.Time          `json:"day"`
	Counts      []RereadCounts     `json:"counts"`
	Comparisons []RereadComparison `json:"comparisons"`
	Agree       bool               `json:"agree"`
	Basis       string             `json:"basis"`
	Causes      []string           `json:"causes"`
}

// RereadOptions is one paced batch of a re-read and the inventory it is compared with.
type RereadOptions struct {
	Collection Options
	Inventory  string
	Private    string
	Out        string
}

// rereadAxis is the part of an axis a one-day re-read reads again: every record count, but not
// the other-App check-run estimate, a sample over all retained history that a re-read does not
// draw again.
func rereadAxis(axis string, a RepoAxis) float64 {
	if axis == "check_run.created" || axis == "check_run.completed" {
		return a.Components[actionsJobs].Total
	}
	return a.Total
}

// CompareReread compares each re-read count with the inventory's for the same repository and day.
func CompareReread(inv Inventory, day time.Time, counts []RereadCounts) []RereadComparison {
	index := int(day.Sub(inv.Window.Start) / (24 * time.Hour))
	repos := map[string]RepositoryInventory{}
	for _, r := range inv.Repositories {
		repos[r.ID] = r
	}
	var out []RereadComparison
	for _, c := range counts {
		repo := repos[c.Repository]
		for _, axis := range CIAxes {
			stored := 0.0
			if a, ok := repo.Axes[axis]; ok && index >= 0 && index < len(a.Daily) {
				day := RepoAxis{Total: a.Daily[index], Components: map[string]RepoPart{}}
				for name, part := range a.Components {
					day.Components[name] = RepoPart{Total: part.Daily[index]}
				}
				stored = rereadAxis(axis, day)
			}
			n := c.Axes[axis]
			diff := n - stored
			if diff < 0 {
				diff = -diff
			}
			out = append(out, RereadComparison{Repository: c.Repository, Axis: axis, Inventory: stored, Reread: n, Agree: diff <= RereadTolerance*stored+1e-9})
		}
	}
	return out
}

// Reread runs one paced batch of a one-day collection of named repositories in the collection
// directory, so it shares the installation's request-charge ledger and recovery wait. Once its
// reads are settled it counts the day by the inventory's own rules and compares the counts.
func (e *Engine) Reread(ctx context.Context, o RereadOptions) (Batch, *RereadResult, error) {
	if o.Collection.Reread == nil || len(o.Collection.Reread.Repositories) < 1 {
		return Batch{Exit: 2}, nil, errors.New("name the re-read day and its repositories")
	}
	inv, _, err := ReadInventory(o.Inventory)
	if err != nil {
		return Batch{Exit: 2}, nil, err
	}
	var private PrivateInventory
	// ReadInventory verifies current distribution/source parts when present and
	// accepts original archival absence. The reread remains a numerical count
	// comparison, not a provenance or projected-storage certification.
	raw, err := os.ReadFile(o.Private)
	if err == nil {
		err = json.Unmarshal(raw, &private)
	}
	if err != nil {
		return Batch{Exit: 2}, nil, fmt.Errorf("read the private inventory: %w", err)
	}
	key, err := hex.DecodeString(private.Key)
	if err != nil {
		return Batch{Exit: 2}, nil, err
	}
	ids, err := newOpaqueIDs(key)
	if err != nil {
		return Batch{Exit: 2}, nil, err
	}
	day := o.Collection.Reread.Day.UTC()
	if day.Before(inv.Window.Start) || !day.Add(24*time.Hour).After(inv.Window.Start) || !day.Before(inv.Window.End) {
		return Batch{Exit: 2}, nil, errors.New("the re-read day is not a day of the inventory's window")
	}
	batch, err := e.Collect(ctx, o.Collection)
	if err != nil || batch.Exit != 0 {
		return batch, nil, err
	}
	state, err := LoadState(filepath.Join(o.Collection.Dir, RereadStateName(o.Collection.Installation)))
	if err != nil {
		return batch, nil, err
	}
	start, end, discovery, err := rereadWindow(state.Reread.Day)
	if err != nil {
		return batch, nil, err
	}
	ev := replayParts(o.Collection.Dir, state, ReadingWindow{From: start, To: end}, discovery, false, map[string]bool{})
	result := &RereadResult{Schema: "ci-reread-v1", Day: start, Counts: []RereadCounts{}, Causes: []string{}, Basis: fmt.Sprintf("Each record count of the day, read again by the collector's own discovery, attempt, approval and counting rules, against the inventory's count of that day; a count agrees when it is within %.0f%% of the inventory's, so a zero agrees only with zero. The other-App check-run estimate is a sample of all retained history and is not read again.", RereadTolerance*100)}
	result.Causes = append(result.Causes, ev.problems...)
	if !ev.done {
		result.Causes = append(result.Causes, "the re-read's own answers do not finish its reads")
	}
	for i, repo := range ev.derived.Repositories {
		if repo.Unreadable {
			result.Causes = append(result.Causes, repo.Name+" could not be read")
		}
		counts := RereadCounts{Repository: ids.id("repository", repo.Name), Axes: map[string]float64{}}
		for _, axis := range CIAxes {
			part := RepoAxis{Components: map[string]RepoPart{}}
			for _, spec := range componentSpecs {
				if spec.Axis != axis {
					continue
				}
				total := 0.0
				if t := ev.repos[i].parts[countKey{axis, spec.Name}]; t != nil {
					total = t.total()
				}
				part.Total += total
				part.Components[spec.Name] = RepoPart{Total: total}
			}
			counts.Axes[axis] = rereadAxis(axis, part)
		}
		for _, c := range ev.repos[i].runCauses {
			result.Causes = append(result.Causes, fmt.Sprintf("%s: run %d: %s", repo.Name, c.Run, c.Text))
		}
		result.Counts = append(result.Counts, counts)
	}
	result.Comparisons = CompareReread(inv, start, result.Counts)
	result.Agree = len(result.Causes) == 0 && !slices.ContainsFunc(result.Comparisons, func(c RereadComparison) bool { return !c.Agree })
	out := o.Out
	if out == "" {
		out = filepath.Join(o.Collection.Dir, fmt.Sprintf("ci-reread-%s-%s.json", o.Collection.Installation, start.Format(time.DateOnly)))
	}
	if err = atomicJSON(out, result); err != nil {
		return batch, result, err
	}
	return batch, result, nil
}
