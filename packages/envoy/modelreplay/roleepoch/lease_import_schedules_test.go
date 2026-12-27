package roleepoch_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
)

func replayImport(states []importTraceState, impl imImpl) error {
	w, err := newIMWorld(states, impl)
	if err != nil {
		return fmt.Errorf("fixture: %w", err)
	}
	if err := w.compare(); err != nil {
		return fmt.Errorf("fixture: %w", err)
	}
	for w.k = 1; w.k < len(states); w.k++ {
		o := states[w.k].Outcome
		at := fmt.Sprintf("state %d (%s %d/%s)", w.k, o.Name, o.Pub, o.Result)
		edited := false
		if o == states[w.k-1].Outcome {
			if edited, err = w.edited(o); err != nil {
				return fmt.Errorf("%s: the schedule's edit: %w", at, err)
			}
		}
		if !edited {
			answer, err := w.step(o)
			switch {
			case o.Refused && err == nil && answer != "refused":
				return fmt.Errorf("%s: the model refuses it, and the code answers %q", at, answer)
			case o.Refused:
				continue
			case err != nil:
				return fmt.Errorf("%s: %w", at, err)
			case answer != o.Result:
				return fmt.Errorf("%s: the code answers %q", at, answer)
			}
		}
		if err := w.compare(); err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
	}
	return nil
}

func importSchedules(t *testing.T, prefix string) map[string][]importTraceState {
	t.Helper()
	schedules := map[string][]importTraceState{}
	for _, trace := range modelreplay.Quint(t).Schedules(t, modelreplay.ScheduleOptions{Main: imSchedules, Prefix: prefix, Seed: modelSeed}) {
		if _, imports := trace.States[0].Vars["imports"]; imports {
			schedules[trace.Name] = decodeImportTrace(t, trace)
		}
	}
	return schedules
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelImportSchedules(t *testing.T) {
	schedules := importSchedules(t, "")
	if len(schedules) != 86 {
		t.Errorf("the model has %d import schedules, want 86", len(schedules))
	}
	for _, name := range slices.Sorted(maps.Keys(schedules)) {
		states := schedules[name]
		t.Run(name, func(t *testing.T) {
			if err := replayImport(states, imImpl{}); err != nil {
				t.Error(err)
			}
		})
	}
}

// Each fault stands between the stores and the core, and the replay of its schedule must fail for it.
func TestTheRoleEpochImportReplayCatchesEachFault(t *testing.T) {
	faults := []struct {
		name, schedule, want string
		impl                 imImpl
	}{
		{"copy-id-names-wrong-activation", "importMovesTheRoleTest", "activation", imImpl{copy: func(p *rolelease.Publish) {
			if digest, _, ok := native.ParseRoleCopyMsgID(p.MsgID); ok {
				p.MsgID, _ = native.RoleCopyMsgID(digest, imActivation(9999))
			}
		}}},
		{"recovery-appends-without-join", "sameGenerationStagedCopyCanBeReusedTest", "target", imImpl{plan: func(plans []rolelease.PlannedImport) {
			for i := range plans {
				plans[i].Existing, plans[i].Target, plans[i].Join = nil, nil, false
			}
		}}},
		{"guard-dropped-at-no-lease-decision", "noLeaseDecisionKeepsGuardTest", "lease: the code has absent, the model guard", imImpl{guard: func(b *rolelease.Batch) {
			for i, op := range b.Ops {
				if info, err := rolelease.ParseKey(op.Key); err == nil && info.Kind == rolelease.KindLease {
					b.Ops[i] = rolelease.DeleteOp(op.Key, op.Revision)
				}
			}
		}}},
		{"recovery-drops-uncertain-debt", "missingRecordOwesOneNoticeTest", "decide_unleased", imImpl{decide: func(in *rolelease.RecoveryInput) {
			in.Lanes.LostNothingSince = lrBase.AddDate(-10, 0, 0)
		}}},
		{"complete-omitted-from-generation", "noLeaseDecisionKeepsGuardTest", "complete key", imImpl{complete: func(b *rolelease.Batch) {
			b.Ops = nil
		}}},
		{"recovery-clears-possible-loss", "recoveryAfterUnfinishedRecoveryRemainsLossyTest", "possible loss", imImpl{afterCapture: func(basis *rolelease.RecoveryBasis) {
			basis.Lossy = false
		}}},
		{"stage-loss-ignores-end-notice", "endedStageOwesNoSecondNoticeTest", "lost", imImpl{stageLoss: func(in *rolelease.StageLossInput) {
			in.Ended, in.Lanes = nil, nil
		}}},
		{"recovery-imports-ended-copy", "importLeavesOutAnEndedCopyTest", "planned imports", imImpl{scan: func(lanes *rolelease.RecoveryLanes) {
			for i := range lanes.Candidates {
				for j := range lanes.Candidates[i].Evidence.Occurrences {
					lanes.Candidates[i].Evidence.Occurrences[j].Left = ""
				}
			}
		}}},
	}
	var names []string
	for _, fault := range faults {
		names = append(names, strings.TrimSuffix(fault.schedule, "Test"))
	}
	schedules := importSchedules(t, "(?:"+strings.Join(names, "|")+")")
	for _, fault := range faults {
		t.Run(fault.name, func(t *testing.T) {
			var ran bool
			for name, states := range schedules {
				if !slices.Contains([]string{fault.schedule}, name) {
					continue
				}
				ran = true
				if err := replayImport(states, fault.impl); err == nil || !strings.Contains(err.Error(), fault.want) {
					t.Errorf("the replay answers %v, want a difference in %q", err, fault.want)
				}
			}
			if !ran {
				t.Errorf("no trace of %s in %d schedules", fault.schedule, len(schedules))
			}
		})
	}
}
