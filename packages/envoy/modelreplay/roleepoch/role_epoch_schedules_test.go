package roleepoch_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/modelreplay"
)

const requiredSchedules = "schedule|icv"

var requiredScheduleIDs = []string{
	"schedule1", "schedule2", "schedule3", "schedule4", "schedule5", "schedule6",
	"icv1", "icv2", "icv3", "icv4", "icv5", "icv6", "icv7", "icv8",
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelSchedules(t *testing.T) {
	t.Parallel()
	traces := replaySchedules(t, requiredSchedules)
	if missing := missingSchedules(traces); len(missing) > 0 {
		t.Fatalf("no schedule of the model replays %v", missing)
	}
	t.Run("a removed schedule fails", func(t *testing.T) {
		kept := slices.DeleteFunc(slices.Clone(traces), func(trace modelreplay.Trace) bool { return strings.HasPrefix(trace.Name, "schedule3") })
		if missing := missingSchedules(kept); !slices.Equal(missing, []string{"schedule3"}) {
			t.Fatalf("without the replay of Schedule 3, the schedules %v are missing", missing)
		}
	})
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelSchedulesRest(t *testing.T) {
	t.Parallel()
	replaySchedules(t, "(?!"+requiredSchedules+")")
}

func missingSchedules(traces []modelreplay.Trace) []string {
	return slices.DeleteFunc(slices.Clone(requiredScheduleIDs), func(id string) bool {
		return slices.ContainsFunc(traces, func(trace modelreplay.Trace) bool { return strings.HasPrefix(trace.Name, id) })
	})
}

func replaySchedules(t *testing.T, prefix string) []modelreplay.Trace {
	t.Helper()
	entry := readModelEntry(t, repositoryRoot(t))
	traces := modelreplay.Quint(t).Schedules(t, modelreplay.ScheduleOptions{Main: entry.Dir + "/lease_schedules.qnt", Prefix: prefix, Seed: leaseReplaySeed})
	replayed := map[lrOutcome]int{}
	for _, trace := range traces {
		t.Run(trace.Name, func(t *testing.T) {
			if !slices.Contains(trace.Vars, "lease") {
				if trace.Refused {
					t.Fatal("the schedule of today's claims ends in a step that the model refuses, which no replay step takes")
				}
				replayTrace(t, testnats.URL(t), decodeVariables(t, trace, claimVariables), scheduledClaimSteps, map[string]int{})
				return
			}
			states := decodeVariables(t, trace, leaseVariables)
			if asked := states[len(states)-1].Outcome; asked.Refused != trace.Refused {
				t.Fatalf("the model refuses the last step of the schedule: %t; the schedule asks for a refused step: %t (%+v)", trace.Refused, asked.Refused, asked)
			}
			synctest.Test(t, func(t *testing.T) {
				if k, err := replayLeaseTrace(states, lrReal(), replayed); err != nil {
					t.Fatalf("state %d (%s): %v", states[k].index, states[k].step(), err)
				}
			})
		})
	}
	t.Logf("(action, outcome) pairs the schedules replayed: %s", lrCounts(replayed, replayed))
	return traces
}

func scheduledClaimSteps(before, after decodedState) ([]claimStep, error) {
	var changed []string
	for _, role := range slices.Sorted(maps.Keys(after.Store)) {
		if before.Store[role] != after.Store[role] {
			changed = append(changed, role)
		}
	}
	switch {
	case before.Phase == "serving" && after.Phase == "restored":
		return []claimStep{{action: "restore"}}, nil
	case before.Phase == "restored" && after.Phase == "serving":
		return []claimStep{{action: "raiseEpochs"}}, nil
	case len(changed) == 0 && !maps.Equal(before.Backup, after.Backup):
		return []claimStep{{action: "copyStore"}}, nil
	case len(changed) == 0:
		return keptClaimSteps(after), nil
	case len(changed) == 1 && after.Store[changed[0]].Kind == "claim":
		rec := after.Store[changed[0]]
		if rec.HandedBack {
			return []claimStep{{action: "handBack", role: changed[0]}}, nil
		}
		return []claimStep{{action: "claim", role: changed[0], session: rec.Session, process: rec.Process}}, nil
	}
	return nil, fmt.Errorf("no store operation of the replay takes %+v to %+v", before.Store, after.Store)
}

func keptClaimSteps(state decodedState) []claimStep {
	var steps []claimStep
	for _, role := range slices.Sorted(maps.Keys(state.Store)) {
		if rec := state.Store[role]; rec.Kind == "claim" && rec.Process != "" && !rec.HandedBack {
			steps = append(steps, claimStep{action: "renew", role: role})
		}
		steps = append(steps, claimStep{action: "readRole", role: role})
	}
	return steps
}
