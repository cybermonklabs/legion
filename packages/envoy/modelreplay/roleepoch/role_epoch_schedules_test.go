package roleepoch_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	requiredSchedules = "schedule|icv"
	firstSchedules    = "[a-g]"
	middleSchedules   = "R::|[h-q]"
)

var requiredVariants = []string{
	"schedule1LaterCopyBeforeEarlierDeadlineTest",
	"schedule2EarlierDeadlineBeforeLaterStoreTest",
	"schedule3EarlierCopyWithoutIndexTest",
	"schedule4ReplayPurgeKeepsEvidenceTest",
	"schedule5RestoreBelowOldMessagesTest",
	"schedule5RecreatedBucketTest",
	"schedule5PendingWinnerTest",
	"schedule5PendingWinnerFoundAgainTest",
	"schedule5FreshRetryTest",
	"schedule5RestoreBothClampsHostTest",
	"schedule5LostMarkerFoundAgainTest",
	"schedule5SweptWhilePendingKeepsUnreadTest",
	"schedule5SweptRefusalNeedsNoEvidenceTest",
	"schedule6OneSlotPerProjectTest",
	"schedule6SerialNoticesTest",
	"schedule6BoundedContinuationTest",
	"icv1ExpiryOrderingTest",
	"icv1ExpiryFirstTest",
	"icv2NativePersistenceCrashTest",
	"icv3ReplacementAndFailedClearTest",
	"icv4LostClearAnswerTest",
	"icv4ConflictingBindingTest",
	"icv5CancellationAndReadAheadTest",
	"icv5ProvedCancellationTest",
	"icv5InheritedExposureNeedsItsOwnProofTest",
	"icv6ConservatismWaitsForTheGateTest",
	"icv6ClosedGateStopsLegacyExposureTest",
	"icv6LegacyStallAndCutTest",
	"icv6RollbackRecordsTheGateAgainTest",
	"icv6CaptureWaitsForTheRecordedGateTest",
	"icv7FrozenNoticeReplayTest",
	"icv8PreClaimRestoreTest",
	"icv8PendingNoticeBlocksCompactionTest",
	"icv8CompactionKeepsPendingNoticeTest",
	"icv8LostExposureStillAdmitsTest",
	"icv8FullProofCancelsAfterRollbackTest",
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelSchedules(t *testing.T) {
	t.Parallel()
	traces := replaySchedules(t, requiredSchedules)
	if missing := missingSchedules(traces, requiredVariants); len(missing) > 0 {
		t.Fatalf("no schedule of the model replays %v", missing)
	}
	t.Run("a removed variant fails", func(t *testing.T) {
		const removed = "schedule6BoundedContinuationTest"
		kept := slices.DeleteFunc(slices.Clone(traces), func(trace modelreplay.Trace) bool { return trace.Name == removed })
		if missing := missingSchedules(kept, requiredVariants); !slices.Equal(missing, []string{removed}) {
			t.Fatalf("without the replay of %s, the schedules %v are missing", removed, missing)
		}
	})
	t.Run("another caller's record under the same id fails", func(t *testing.T) {
		schedule := scheduled(t, traces, "schedule1LaterCopyBeforeEarlierDeadlineTest")
		synctest.Test(t, func(t *testing.T) { anotherCallersRecordFails(t, schedule) })
	})
	t.Run("a copy with a time-to-live fails", func(t *testing.T) {
		impl, schedule := lrReal(), scheduled(t, traces, "schedule1LaterCopyBeforeEarlierDeadlineTest")
		impl.copy = func(record rolelease.SendRecord, streamID string, predecessor uint64) (rolelease.Publish, error) {
			p, err := rolelease.SendCopy(record, streamID, predecessor)
			for i, h := range p.Headers {
				if h.Name == native.HeaderNatsTTL {
					p.Headers[i].Value = "259200s"
				}
			}
			return p, err
		}
		faultFailsSchedule(t, schedule, impl, "publish", "259200s")
		synctest.Test(t, func(t *testing.T) { restartDropsTheCopy(t, schedule, impl) })
	})
	t.Run("a recovery that loses its pin", func(t *testing.T) {
		schedule, writes := scheduled(t, traces, "schedule5RecreatedBucketTest"), 0
		impl := lrReal()
		impl.disturb = func(w *lrWorld) {
			if writes++; writes%2 == 0 {
				w.leases.LoseNextAnswer()
				return
			}
			stamp, _ := w.leases.Peek(rolelease.StampKey)
			w.leases.Put(rolelease.StampKey, stamp.Value)
		}
		t.Run("follows the model under a new one", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if k, err := replayLeaseTrace(schedule, impl, map[lrOutcome]int{}); err != nil {
					t.Fatalf("state %d (%s): %v", schedule[k].index, schedule[k].step(), err)
				}
			})
			if writes < 10 {
				t.Fatalf("the schedule made %d pinned writes, too few to lose a pin in each phase", writes)
			}
		})
		t.Run("fails with the old one", func(t *testing.T) {
			impl := impl
			impl.keepPin = true
			faultFailsSchedule(t, schedule, impl, "recreateLeaseBucket", "no end in 200 steps")
		})
	})
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelSchedulesRest(t *testing.T) {
	t.Parallel()
	forwardSettlementFaultFails(t, replaySchedules(t, "(?!"+requiredSchedules+")(?:"+firstSchedules+")"))
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelSchedulesRest2(t *testing.T) {
	t.Parallel()
	traces := replaySchedules(t, "(?!"+requiredSchedules+"|"+firstSchedules+")(?:"+middleSchedules+")")
	t.Run("an old record that waits for its project's slot fails", func(t *testing.T) {
		impl := lrReal()
		impl.end = func(w *lrWorld, key string, read rolelease.Entry, now time.Time) (rolelease.SendRecord, *rolelease.Batch, error) {
			record, _, err := w.admission(key)
			if err != nil || w.projectState(record.Project).Pending != nil {
				return record, nil, err
			}
			return lrReal().end(w, key, read, now)
		}
		faultFailsSchedule(t, scheduled(t, traces, "oldSendEndsWithItsLossTest"), impl, "endSend", `the model "lost"`)
	})
	t.Run("an admission that reads the projects before the role's move fails", func(t *testing.T) {
		impl := lrReal()
		impl.admit = func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error) {
			if !slices.Contains(in.Sender.Caller.Projects, in.Project) {
				return rolelease.SendAdmission{
					Choice: rolelease.ChooseRefusal, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonForbiddenCaller},
				}, nil
			}
			return rolelease.DecideSendAdmission(in)
		}
		faultFailsSchedule(t, scheduled(t, traces, "movingRoleRecordsNoSendTest"), impl, "publishUnseen", "forbidden_caller")
	})
	forwardFaultsFail(t, traces)
}

func TestTheRoleEpochCodeFollowsTheOneHolderModelSchedulesRest3(t *testing.T) {
	t.Parallel()
	replaySchedules(t, "(?!"+requiredSchedules+"|"+firstSchedules+"|"+middleSchedules+")")
}

func forwardSettlementFaultFails(t *testing.T, traces []modelreplay.Trace) {
	t.Run("a settlement on another action's binding fails", func(t *testing.T) {
		impl := lrReal()
		impl.settleBinding = func(key string, read rolelease.Entry, binding rolelease.FenceBinding, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
			record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if err != nil {
				return nil, err
			}
			digest, err := rolelease.RecordDigest(*record.Send)
			if err != nil {
				return nil, err
			}
			binding.Digest = digest.String()
			return rolelease.SettleBinding(key, read, binding, s)
		}
		faultFailsSchedule(t, scheduled(t, traces, "forwardSettlesOnItsOwnEvidenceTest"), impl, "wrongForward", `the code answers "settled"`)
	})
}

func forwardFaultsFail(t *testing.T, traces []modelreplay.Trace) {
	t.Run("a switch that ignores the outstanding count fails", func(t *testing.T) {
		impl := lrReal()
		impl.switchForward = func(read rolelease.ForwardRead, now time.Time, evidence string) (rolelease.Batch, error) {
			read.Record.Outstanding = 0
			return rolelease.SwitchForward(read, now, evidence)
		}
		faultFailsSchedule(t, scheduled(t, traces, "outstandingForwardStopsTheSwitchTest"), impl, "switchForward", `the code answers "switched"`)
	})
	t.Run("a move that forgets its duplicate observation fails", func(t *testing.T) {
		impl := lrReal()
		impl.applyMove = func(key string, read rolelease.Entry, apply rolelease.MoveApply) (*rolelease.Batch, error) {
			batch, err := rolelease.ApplyMoveSend(key, read, apply)
			if err != nil || batch == nil {
				return batch, err
			}
			for n, op := range batch.Ops {
				info, err := rolelease.ParseKey(op.Key)
				if err != nil || info.Kind != rolelease.KindForward {
					continue
				}
				next, err := rolelease.DecodeForwardRecord(op.Key, op.Value)
				if err != nil {
					return nil, err
				}
				next.Barrier = apply.Forward.Record.Barrier
				if batch.Ops[n].Value, err = rolelease.EncodeForwardRecord(op.Key, next); err != nil {
					return nil, err
				}
			}
			return batch, nil
		}
		faultFailsSchedule(t, scheduled(t, traces, "movedForwardRaisesTheBarrierTest"), impl, "applyForwardMove", "barrier")
	})
	t.Run("a prefixed completion that raises the barrier fails", func(t *testing.T) {
		impl := lrReal()
		impl.settleBinding = func(key string, read rolelease.Entry, binding rolelease.FenceBinding, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
			batch, err := rolelease.SettleBinding(key, read, binding, s)
			if err != nil || batch == nil || len(batch.Ops) != 1 {
				return batch, err
			}
			next := s.Forward.Record
			next.Barrier = *s.DuplicateAt
			next.SwitchedAt = next.Barrier.Add(rolelease.ForwardSwitchWait)
			forwardKey, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindForward, Generation: next.Generation})
			if err != nil {
				return nil, err
			}
			value, err := rolelease.EncodeForwardRecord(forwardKey, next)
			if err != nil {
				return nil, err
			}
			raised := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition, rolelease.WriteForwardTransition},
				batch.Ops[0], rolelease.UpdateOp(forwardKey, value, s.Forward.Revision))
			return &raised, nil
		}
		faultFailsSchedule(t, scheduled(t, traces, "prefixedForwardLeavesTheRecordTest"), impl, "runForward", "barrier")
	})
}

func scheduled(t *testing.T, traces []modelreplay.Trace, name string) []decodedState {
	t.Helper()
	i := slices.IndexFunc(traces, func(trace modelreplay.Trace) bool { return trace.Name == name })
	if i < 0 {
		t.Fatalf("the model has no schedule %s", name)
	}
	return decodeVariables(t, traces[i], leaseVariables)
}

func faultFailsSchedule(t *testing.T, states []decodedState, impl lrImpl, step, reason string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		k, err := replayLeaseTrace(states, impl, map[lrOutcome]int{})
		if err == nil {
			t.Fatal("the schedule passes")
		}
		if states[k].Outcome.Name != step || !strings.Contains(err.Error(), reason) {
			t.Fatalf("the schedule fails at state %d (%s): %v; want a failure of %s that names %q", states[k].index, states[k].step(), err, step, reason)
		}
	})
}

func anotherCallersRecordFails(t *testing.T, states []decodedState) {
	first := states[1].Outcome
	w, err := newLRWorld(states, lrReal())
	if err != nil {
		t.Fatal(err)
	}
	w.k = 1
	if err := w.replayStep(first); err != nil || first.Name != "publish" {
		t.Fatalf("the schedule starts with %s: %v", first.Name, err)
	}
	send := lrSend(first.Pub, lrProject(first.Project), w.now())
	send.Caller.Identity, send.Caller.Session, send.StatedSender = "agent-2", "ses_03sender", "ses_03sender"
	send.OriginSubject = "envoy.roles.v1.send.session.ses_03sender"
	lease, err := w.record()
	if err != nil {
		t.Fatal(err)
	}
	sender := lrVerified([]string{send.Project})
	sender.Caller.Identity, sender.Caller.Session = send.Caller.Identity, send.Caller.Session
	lookup, err := rolelease.LookUpSend(w.ctx, w.leases, lease, rolelease.SendIdentity{Sender: sender, PublicationID: send.PublicationID, StatedSender: send.StatedSender, At: w.now()})
	if err != nil || lookup.Step != rolelease.LookupNew {
		t.Fatalf("the other caller's lookup finds %s: %v", lookup.Step, err)
	}
	_, batch, err := rolelease.AdmitSend(send, lookup, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.apply(&batch); err != nil {
		t.Fatal(err)
	}
	if err := w.compare(); err == nil || !strings.Contains(err.Error(), lookup.Key) {
		t.Fatalf("the comparison of two callers' records under one id with the model's one answers %v, want it to name %s", err, lookup.Key)
	}
}

func restartDropsTheCopy(t *testing.T, states []decodedState, impl lrImpl) {
	w, err := newLRWorld(states, impl)
	if err != nil {
		t.Fatal(err)
	}
	for w.k = 1; w.k < len(states); w.k++ {
		o := states[w.k].Outcome
		if _, err := lrSteps[o.Name](w, o); err != nil {
			t.Fatalf("state %d (%s): %v", states[w.k].index, o.Name, err)
		}
		if o.Name != "fileStoreRestart" {
			continue
		}
		if copies := w.mailbox.Stored(); len(copies) != 1 || copies[0].Sequence != 2 {
			t.Fatalf("after the restart the stream holds %+v, want the later copy alone", copies)
		}
		return
	}
	t.Fatal("the schedule restarts no file store")
}

func missingSchedules(traces []modelreplay.Trace, required []string) []string {
	return slices.DeleteFunc(slices.Clone(required), func(name string) bool {
		return slices.ContainsFunc(traces, func(trace modelreplay.Trace) bool { return trace.Name == name })
	})
}

func replaySchedules(t *testing.T, prefix string) []modelreplay.Trace {
	t.Helper()
	entry := readModelEntry(t, repositoryRoot(t))
	traces := modelreplay.Quint(t).Schedules(t, modelreplay.ScheduleOptions{Main: entry.Dir + "/lease_schedules.qnt", Prefix: prefix, Seed: leaseReplaySeed})
	replayed, claims := map[lrOutcome]int{}, map[string]map[string]int{}
	for _, trace := range traces {
		t.Run(trace.Name, func(t *testing.T) {
			if !slices.Contains(trace.Vars, "lease") {
				claims[trace.Name] = map[string]int{}
				if trace.Refused {
					t.Fatal("the schedule of today's claims ends in a step that the model refuses, which no replay step takes")
				}
				replayTrace(t, testnats.URL(t), decodeVariables(t, trace, claimVariables), scheduledClaimSteps, claims[trace.Name])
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
	const adopting = "R::keepsAndRaisesTest"
	if taken, replayed := claims[adopting]; replayed && taken["adoption"] != 1 {
		t.Errorf("%s replays %v, want its one adoption", adopting, taken)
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
		rec, held := after.Store[changed[0]], before.Store[changed[0]]
		if held.Kind == "claim" && !held.HandedBack && held.Process == "" && held.Session == rec.Session && rec.Process != "" {
			return []claimStep{{action: "adopt", role: changed[0], process: rec.Process}}, nil
		}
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
