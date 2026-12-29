package legionbench

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const DefaultCards = 1000

const standInSlots = 8

const (
	standInStateSeq    = 1
	standInStateID     = "5577b3c1-7e2a-4d0f-9b6e-1c8a2f4d5577"
	standInDispatchURL = "http://dispatch.invalid"
)

func StandInState(ctx context.Context, pool *store.Pool, project string, cards int) (legion.State, error) {
	current, err := legion.ReadCurrent(ctx, pool, project)
	if err != nil {
		return legion.State{}, err
	}
	fields := map[string]map[string]json.RawMessage{}
	for _, one := range current.Newest {
		if one.IssueKey == legion.AdmissionKey {
			continue
		}
		if fields[one.IssueKey] == nil {
			fields[one.IssueKey] = map[string]json.RawMessage{}
		}
		fields[one.IssueKey][one.Field] = one.Value
	}
	rows, err := pool.Query(ctx, `
		select key, number, coalesce(parent_key, '')
		from issues
		where project_key = $1 and closed_at is null and key = any($2)
		order by number desc`, project, slices.Sorted(maps.Keys(fields)))
	if err != nil {
		return legion.State{}, fmt.Errorf("read the open issues the observations name: %w", err)
	}
	type candidate struct {
		key, parent string
		number      int
	}
	var open []candidate
	for rows.Next() {
		var one candidate
		if err := rows.Scan(&one.key, &one.number, &one.parent); err != nil {
			rows.Close()
			return legion.State{}, fmt.Errorf("read the open issues the observations name: %w", err)
		}
		open = append(open, one)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return legion.State{}, fmt.Errorf("read the open issues the observations name: %w", err)
	}

	state := legion.State{
		Issues:    map[string]legion.Issue{},
		Admission: &legion.Admission{Cap: new(standInSlots)},
		Settings:  map[string]json.RawMessage{"dispatch_url": json.RawMessage(strconv.Quote(standInDispatchURL))},
		Daemon:    &legion.Daemon{Project: project, StateSeq: new(int64(standInStateSeq)), StateID: standInStateID},
	}
	trees := map[string]bool{}
	var waiting []candidate
	for _, one := range open {
		if len(state.Issues) == cards {
			break
		}
		observed := fields[one.key]
		phase := legion.JSONString(observed[legion.FieldPhase])
		if !slices.Contains(rolePhases, phase) {
			continue
		}
		root := one.key
		if one.parent != "" {
			root = one.parent
		}
		issue := legion.Issue{Key: one.key, Phase: phase, Tree: new(root), Workers: map[string]legion.Worker{}}
		if slot, err := strconv.Atoi(string(observed[legion.FieldSlot])); err == nil {
			issue.Slot = &legion.Slot{Index: slot}
			state.Admission.Active = append(state.Admission.Active, one.key)
		} else if phase == legion.PhaseAdmitted {
			waiting = append(waiting, one)
		}
		for field, value := range observed {
			role, isClaim := strings.CutPrefix(field, legion.ClaimFieldPrefix)
			claim := legion.Claim{State: legion.JSONString(value)}
			if !isClaim || claim.State == "" {
				continue
			}
			if inTurn, said := observed[legion.InTurnFieldPrefix+role]; said {
				claim.InTurn = new(legion.InTurnObserved(inTurn))
			}
			if role == "architect" {
				issue.Architect = &claim
				continue
			}
			issue.Workers[role] = legion.Worker{Claim: claim}
		}
		state.Issues[one.key] = issue
		if !trees[root] {
			trees[root] = true
			state.Admission.Trees = append(state.Admission.Trees, root)
		}
	}
	slices.SortFunc(waiting, func(a, b candidate) int { return a.number - b.number })
	for _, one := range waiting {
		state.Admission.Waiting = append(state.Admission.Waiting, one.key)
	}
	slices.Sort(state.Admission.Active)
	slices.Sort(state.Admission.Trees)
	return state, nil
}

func StandIn(state legion.State) (http.Handler, error) {
	body, err := json.Marshal(state)
	if err != nil {
		return nil, fmt.Errorf("encode the stand-in's state: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+legion.StatePath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	return mux, nil
}
