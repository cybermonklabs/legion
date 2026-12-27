package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

type s3Forward struct {
	s3Impl
	start    func(uint64, time.Time, *rolelease.ForwardRead) (*rolelease.Batch, error)
	rebuild  func(rolelease.ForwardRebuild) (rolelease.ForwardRecord, rolelease.Batch, error)
	switchTo func(rolelease.ForwardRead, time.Time, string) (rolelease.Batch, error)

	moveForward func(rolelease.GenerationCopy, uint64, rolelease.Listing, rolelease.RecoveryBasis) (rolelease.CopyPlan, error)
}

func realForward() s3Forward {
	return s3Forward{s3Impl: realS3(), start: rolelease.StartForward, rebuild: rolelease.RebuildForward, switchTo: rolelease.SwitchForward, moveForward: rolelease.MoveCopy}
}

func fwdWith(base s3Forward, change func(*s3Forward)) s3Forward {
	change(&base)
	return base
}

const s3Evidence1 = "deploy:dispatch@c0ffee"

func (w *s3World) switchForward(ctx context.Context, f s3Forward, generation uint64, at time.Time, evidence string) error {
	read := w.forwardRead(generation)
	if read == nil {
		return fmt.Errorf("fwd.%d is absent", generation)
	}
	batch, err := f.switchTo(*read, at, evidence)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *s3World) terminal(ctx context.Context, key, path string, duplicateAt *time.Time) (*rolelease.Batch, error) {
	info, _ := rolelease.ParseKey(key)
	record, read, err := w.record(key)
	if err != nil {
		return nil, err
	}
	fwd := w.forwardRead(info.Generation)
	settlement := rolelease.ActionSettlement{Forward: fwd, DuplicateAt: duplicateAt}
	at := time.Now().UTC()
	copy := rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: 50, StoredAt: at, KeepUntil: at.Add(72 * time.Hour)}
	move := func(d rolelease.MoveDecision) (*rolelease.Batch, error) {
		if record.State == rolelease.SendAccepting && !record.Converted {
			d.ActivationID, d.Digest = recActivation, s3OwnDigest(record)
			value, err := rolelease.EncodeMoveDecision(s3StageKey(key), d)
			if err != nil {
				return nil, err
			}
			w.leases.Put(s3StageKey(key), value)
		}
		return w.stagedBatch(key, read, nil)
	}
	var batch *rolelease.Batch
	switch path {
	case "own-copy":
		batch, err = w.impl.settleOwnCopy(key, read, rolelease.StoredCopy{StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt}, settlement)
	case "stored-result":
		digest, digestErr := rolelease.RecordDigest(record)
		if digestErr != nil {
			return nil, digestErr
		}
		batch, err = w.impl.applyResult(key, read, rolelease.ExecutionResult{Outcome: rolelease.ExecutionStored, DigestOK: true, Copy: &rolelease.MailboxCopy{
			StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt, Subject: record.Action.Target, MsgID: record.Action.MessageID, Digest: digest,
		}}, settlement)
	case "repeat", "foreign-duplicate":
		kind := rolelease.BindingRepeat
		if path == "foreign-duplicate" {
			kind = rolelease.BindingForeignDuplicate
		}
		batch, err = w.impl.settleBinding(key, read, rolelease.FenceBinding{Digest: s3OwnDigest(record), Kind: kind, Copy: &copy}, settlement)
	case "refused":
		batch, err = w.impl.settleBinding(key, read, *s3OwnBinding(record, s3Bound(rolelease.BindingRefused, 0)), settlement)
	case "move-stored":
		batch, err = move(rolelease.MoveDecision{Stored: &rolelease.StoredCopy{StreamID: copy.StreamID, Sequence: copy.Sequence, StoredAt: copy.StoredAt}})
	case "move-foreign":
		batch, err = move(rolelease.MoveDecision{Stored: &copy, DuplicateAt: *duplicateAt})
	case "move-canonical":
		batch, err = move(rolelease.MoveDecision{Canonical: rolelease.ModeOrdinary})
	case "move-lost":
		batch, err = move(rolelease.MoveDecision{Lost: true})
	default:
		return nil, fmt.Errorf("no terminal path %q", path)
	}
	if err != nil {
		return nil, err
	}
	return batch, w.applyOptional(ctx, batch)
}

var s3TerminalPaths = []string{"own-copy", "stored-result", "repeat", "foreign-duplicate", "refused", "move-stored", "move-foreign", "move-canonical", "move-lost"}

func TestLegacyForwardBarrierDecisionsAreConservative(t *testing.T) {
	real := realForward()
	rows := []recRow[s3Forward]{
		{"F1", func(f s3Forward) error {
			return s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
				refused, err := f.start(s3Gen, time.Now().UTC(), nil)
				if err != nil || refused == nil {
					return fmt.Errorf("the first serving attempt wrote %v: %v", refused, err)
				}
				if class, kinds := refused.Describe(); class != "" || !slices.Equal(kinds, []rolelease.WriteKind{rolelease.WriteForwardStart}) {
					return fmt.Errorf("the creation of fwd.%d describes itself as %q %v, want a forward start outside the registry, with no class", s3Gen, class, kinds)
				}
				w.leases.SetMaxBytes(w.leases.StoredBytes() + 1)
				if err := w.apply(ctx, *refused); !errors.Is(err, rolelease.ErrStoreFull) || w.forwardRead(s3Gen) != nil {
					return fmt.Errorf("a full store answers the creation %v and leaves %v; want it refused with nothing stored", err, w.forwardRead(s3Gen))
				}
				w.leases.SetMaxBytes(0)
				synctest.Sleep(time.Minute)
				start := time.Now().UTC()
				first, err := f.start(s3Gen, start, w.forwardRead(s3Gen))
				if err != nil || first == nil {
					return fmt.Errorf("the serving attempt after the refused creation wrote %v: %v", first, err)
				}
				if err := w.apply(ctx, *first); err != nil {
					return err
				}
				again, err := f.start(s3Gen, start.Add(time.Minute), w.forwardRead(s3Gen))
				record := w.forwardRead(s3Gen).Record
				early := w.switchForward(ctx, f, s3Gen, start.Add(71*time.Hour), s3Evidence1)
				synctest.Sleep(time.Hour)
				later := time.Now().UTC()
				second, err2 := f.start(s3Gen+1, later, w.forwardRead(s3Gen+1))
				if err2 != nil || second == nil {
					return fmt.Errorf("a later generation's first serving attempt wrote %v: %v", second, err2)
				}
				if err := w.apply(ctx, *second); err != nil {
					return err
				}
				next := w.forwardRead(s3Gen + 1)
				onTime := w.switchForward(ctx, f, s3Gen, start.Add(72*time.Hour), s3Evidence1)
				return s3Check(err,
					s3Expect(again == nil, "a second serving attempt wrote %v", again),
					s3Expect(record.Barrier.Equal(start) && record.Outstanding == 0 && !record.Switched(), "the first attempt created %+v", record),
					s3Expect(errors.Is(early, rolelease.ErrSwitchRefused), "a switch 71 hours after the start answered %v", early),
					s3Expect(next != nil && next.Record.Barrier.Equal(later) && next.Record.Outstanding == 0, "the later generation's record is %+v", next),
					onTime)
			})
		}},
		{"F2", func(f s3Forward) error { return s3F2(f) }},
		{"F3", func(f s3Forward) error {
			return s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
				old := time.Now().UTC()
				synctest.Sleep(10 * time.Hour)
				recovery := time.Now().UTC()
				_, batch, err := f.rebuild(rolelease.ForwardRebuild{Generation: s3Gen, Source: &rolelease.ForwardRecord{Generation: s3Gen - 1, Barrier: old}, Lossy: true, RecoveryStart: recovery})
				if err != nil {
					return err
				}
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				early := w.switchForward(ctx, f, s3Gen, old.Add(72*time.Hour), s3Evidence1)
				onTime := w.switchForward(ctx, f, s3Gen, recovery.Add(72*time.Hour), s3Evidence1)
				return s3Check(s3Expect(errors.Is(early, rolelease.ErrSwitchRefused), "a switch 72 hours after the restored barrier answered %v", early), onTime)
			})
		}},
		{"F4", func(f s3Forward) error {
			return s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
				recovery := time.Now().UTC()
				record, batch, err := f.rebuild(rolelease.ForwardRebuild{Generation: s3Gen, Outstanding: 1, Lossy: true, RecoveryStart: recovery})
				if err != nil {
					return err
				}
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				if err := w.openAction(ctx, s3Key(1), "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
					return err
				}
				action, _, _ := w.record(s3Key(1))
				early := w.switchForward(ctx, f, s3Gen, recovery.Add(71*time.Hour), s3Evidence1)
				return s3Check(
					s3Expect(record.Barrier.Equal(recovery) && !record.Switched() && record.Outstanding == 1, "the recovery created %+v", record),
					s3Expect(action.Action.IDForm == rolelease.ForwardIDLegacy, "a forward after the recovery took the %s form", action.Action.IDForm),
					s3Expect(errors.Is(early, rolelease.ErrSwitchRefused), "an early switch answered %v", early))
			})
		}},
		{"F5", func(f s3Forward) error {
			var errs []error
			for _, stale := range []uint64{5, 0} {
				errs = append(errs, s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
					if err := w.startForward(ctx, s3Gen); err != nil {
						return err
					}
					barrier := w.forwardRead(s3Gen).Record.Barrier
					keys := []string{s3Key(1), s3Key(2)}
					for n, key := range keys {
						if err := w.openAction(ctx, key, fmt.Sprintf("pub-%d", n+1), rolelease.ActionForward, rolelease.CallerSession); err != nil {
							return err
						}
					}
					source := w.forwardRead(s3Gen).Record
					source.Outstanding = stale
					var moved []string
					for _, key := range keys {
						e, _ := w.leases.Peek(key)
						copied, value, _, err := rolelease.CopyRecordToGeneration(key, e.Value, s3Gen+1)
						if err != nil {
							return err
						}
						w.leases.Put(copied, value)
						moved = append(moved, copied)
					}
					_, batch, err := f.rebuild(rolelease.ForwardRebuild{Generation: s3Gen + 1, Source: &source, Outstanding: uint64(len(moved)), RecoveryStart: time.Now().UTC()})
					if err != nil {
						return err
					}
					if err := w.apply(ctx, batch); err != nil {
						return err
					}
					synctest.Sleep(72 * time.Hour)
					early := w.switchForward(ctx, f, s3Gen+1, time.Now().UTC(), s3Evidence1)
					for _, key := range moved {
						if _, err := w.terminal(ctx, key, "own-copy", nil); err != nil {
							return err
						}
					}
					after := w.forwardRead(s3Gen + 1).Record
					onTime := w.switchForward(ctx, f, s3Gen+1, time.Now().UTC(), s3Evidence1)
					return s3Check(
						s3Expect(errors.Is(early, rolelease.ErrSwitchRefused), "with a stored count of %d the switch before the copied actions completed answered %v", stale, early),
						s3Expect(after.Outstanding == 0 && after.Barrier.Equal(barrier), "completing the copied actions left %+v", after),
						onTime)
				}))
			}
			errs = append(errs, s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
				barrier := time.Now().UTC()
				switched := rolelease.ForwardRecord{Generation: s3Gen, Barrier: barrier, Evidence: s3Evidence1, SwitchedAt: barrier.Add(73 * time.Hour)}
				record, _, err := f.rebuild(rolelease.ForwardRebuild{Generation: s3Gen + 1, Source: &switched, RecoveryStart: barrier.Add(80 * time.Hour)})
				return s3Check(err, s3Expect(record.Switched() && record.SwitchedAt.Equal(switched.SwitchedAt) && record.Evidence == s3Evidence1 && record.Barrier.Equal(barrier), "the move kept %+v of the switched record", record))
			}))
			for _, c := range []struct {
				name    string
				lossy   bool
				barrier time.Duration
				want    time.Duration
			}{
				{"a recovery that can lose writes", true, -48 * time.Hour, 0},
				{"a recovery that starts before the barrier", true, time.Hour, time.Hour},
				{"a move that loses nothing", false, -48 * time.Hour, -48 * time.Hour},
			} {
				errs = append(errs, s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
					start := time.Now().UTC()
					from := s3Gen
					value, err := rolelease.EncodeForwardRecord(rolelease.ForwardKey(from), rolelease.ForwardRecord{Generation: from, Barrier: start.Add(c.barrier)})
					if err != nil {
						return err
					}
					copy := rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: s3Gen + 1, RecoveryID: rolelease.BootstrapRecoveryID, State: rolelease.GenerationMoving, From: &from}}
					plan, err := f.moveForward(copy, 0, rolelease.Listing{Entries: []rolelease.Entry{{Key: rolelease.ForwardKey(from), Value: value, Revision: 1}}, LastSequence: 1}, rolelease.RecoveryBasis{Generation: s3Gen + 1, Lossy: c.lossy, Start: start})
					if err != nil {
						return err
					}
					moved, err := rolelease.DecodeForwardRecord(rolelease.ForwardKey(s3Gen+1), plan.Batches[0].Ops[0].Value)
					return s3Check(err, s3Expect(moved.Barrier.Equal(start.Add(c.want)), "%s moved a barrier %v from its start to %v, want %v", c.name, c.barrier, moved.Barrier.Sub(start), c.want))
				}))
			}
			return s3Check(errs...)
		}},
		{"move-meets-a-foreign-copy", func(f s3Forward) error {
			foreign := s3Evidence(21, s3OtherStamp)
			return s3Check(s3MoveMeets(f, 21, foreign), s3MoveMeets(f, 22, foreign, s3Evidence(22, recDigest)), s3MoveMeets(f, 22, s3Evidence(22, recDigest), foreign))
		}},
		{"duplicate-with-no-time", func(f s3Forward) error {
			var errs []error
			for _, path := range []string{"repeat", "foreign-duplicate"} {
				for name, at := range map[string]*time.Time{"no": nil, "a zero": {}} {
					errs = append(errs, s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
						key := s3Key(1)
						if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
							return err
						}
						before := *w.forwardRead(s3Gen)
						_, err := w.terminal(ctx, key, path, at)
						open, _, _ := w.record(key)
						return s3Expect(errors.Is(err, rolelease.ErrInvalidRequest) && open.State == rolelease.SendAccepting && *w.forwardRead(s3Gen) == before, "a %s binding with %s time of its duplicate answered %v and left the action %s under %+v", path, name, err, open.State, w.forwardRead(s3Gen).Record)
					}))
				}
			}
			for name, ev := range map[string]rolelease.MoveSendEvidence{"a foreign copy": {Copies: []rolelease.EvidenceCopy{s3Evidence(21, s3OtherStamp)}}, "no copy": {}} {
				errs = append(errs, s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
					key := s3Key(1)
					if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
						return err
					}
					record, _, _ := w.record(key)
					decision, err := w.impl.decideMoveSend(s3MoveAt(time.Time{}), record, ev)
					return s3Expect(errors.Is(err, rolelease.ErrMoveRefused), "a move on %s of a scan with no capture time decided %+v, %v", name, decision, err)
				}))
			}
			errs = append(errs, s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
					return err
				}
				record, _, _ := w.record(key)
				foreign := s3Evidence(21, s3OtherStamp).Copy
				err := s3StageDecision(w, ctx, key, rolelease.MoveDecision{ActivationID: recActivation, Digest: s3OwnDigest(record), Stored: &foreign})
				return s3Expect(errors.Is(err, rolelease.ErrInvalidRequest) && s3Stages(w.leases) == 0, "a stage on another writer's copy with no time of the duplicate answered %v and left %d stages", err, s3Stages(w.leases))
			}))
			return s3Check(errs...)
		}},
		{"own-duplicate-raises-the-barrier", func(f s3Forward) error {
			return s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
					return err
				}
				w.exec.script = []laneAnswer{{lose: true}}
				if _, err := w.execute(ctx, key, rolelease.CauseCreation, true); err != nil {
					return err
				}
				synctest.Sleep(time.Minute)
				duplicateAt := time.Now().UTC()
				result, err := w.execute(ctx, key, rolelease.CausePass, true)
				if err != nil {
					return err
				}
				if err := w.deliver(ctx, key, result, s3Listener); err != nil {
					return err
				}
				_, err = s3Stored(w, key)
				forward := w.forwardRead(s3Gen).Record
				return s3Check(err,
					s3Expect(len(w.lane.Stored()) == 1, "the lane holds %d copies of the forward", len(w.lane.Stored())),
					s3Expect(forward.Outstanding == 0 && forward.Barrier.Equal(duplicateAt), "the forward's own duplicate at %s left count %d and barrier %s", duplicateAt, forward.Outstanding, forward.Barrier),
					s3Expect(errors.Is(w.switchForward(ctx, f, s3Gen, duplicateAt.Add(72*time.Hour-time.Millisecond), s3Evidence1), rolelease.ErrSwitchRefused), "the switch landed 1ms before 72 hours after the duplicate"))
			})
		}},
		{"F6", func(f s3Forward) error {
			var errs []error
			for _, creationFirst := range []bool{true, false} {
				errs = append(errs, s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
					if err := w.startForward(ctx, s3Gen); err != nil {
						return err
					}
					barrier := w.forwardRead(s3Gen).Record.Barrier
					synctest.Sleep(72 * time.Hour)
					read := w.forwardRead(s3Gen)
					_, creation, err := w.impl.admitAction(s3Key(1), s3Legacy("pub-1", rolelease.ActionForward), legacyRoute(w.leases, s3Gen), read)
					if err != nil {
						return err
					}
					switchBatch, err := f.switchTo(*read, time.Now().UTC(), s3Evidence1)
					if err != nil {
						return err
					}
					first, second := creation, switchBatch
					if !creationFirst {
						first, second = switchBatch, creation
					}
					if err := w.apply(ctx, first); err != nil {
						return err
					}
					lost := w.apply(ctx, second)
					var retried error
					if creationFirst {
						retried = w.switchForward(ctx, f, s3Gen, time.Now().UTC(), s3Evidence1)
					} else {
						retried = w.openAction(ctx, s3Key(1), "pub-1", rolelease.ActionForward, rolelease.CallerSession)
					}
					record := w.forwardRead(s3Gen).Record
					action, _, _ := w.record(s3Key(1))
					errs := []error{s3Expect(errors.Is(lost, rolelease.ErrConditionFailed), "the second write on the same forward revision answered %v", lost)}
					if creationFirst {
						return s3Check(append(errs, s3Expect(errors.Is(retried, rolelease.ErrSwitchRefused) && !record.Switched() && record.Outstanding == 1, "a switch over an outstanding action answered %v over %+v", retried, record))...)
					}
					return s3Check(append(errs, retried,
						s3Expect(record.Switched() && record.Outstanding == 0 && action.Action.IDForm == rolelease.ForwardIDPrefixed, "after the switch the creation took %s over %+v", action.Action.IDForm, record),
						s3Expect(!record.SwitchedAt.Before(barrier.Add(rolelease.ForwardSwitchWait)), "the switch came at %s", record.SwitchedAt))...)
				}))
			}
			errs = append(errs, s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
				if err := w.startForward(ctx, s3Gen); err != nil {
					return err
				}
				barrier := w.forwardRead(s3Gen).Record.Barrier
				noEvidence := w.switchForward(ctx, f, s3Gen, barrier.Add(73*time.Hour), "")
				tooEarly := w.switchForward(ctx, f, s3Gen, barrier.Add(72*time.Hour-time.Millisecond), s3Evidence1)
				return s3Check(s3Expect(errors.Is(noEvidence, rolelease.ErrSwitchRefused), "a switch without evidence answered %v", noEvidence),
					s3Expect(errors.Is(tooEarly, rolelease.ErrSwitchRefused), "a switch 1ms before 72 hours answered %v", tooEarly))
			}))
			return s3Check(errs...)
		}},
		{"F7", func(f s3Forward) error { return s3F7(f) }},
	}
	faults := s3ForwardFaults(real)
	recRunRows(t, real, rows, faults)
}

func s3MoveMeets(f s3Forward, settles uint64, copies ...rolelease.EvidenceCopy) error {
	return s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
		if err := w.startForward(ctx, s3Gen); err != nil {
			return err
		}
		key := s3Key(1)
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
			return err
		}
		record, _, _ := w.record(key)
		synctest.Sleep(10 * time.Hour)
		in := s3MoveAt(time.Now().UTC())
		decision, err := w.impl.decideMoveSend(in, record, rolelease.MoveSendEvidence{Copies: s3OwnCopies(record, copies)})
		if err != nil {
			return err
		}
		other := decision
		other.Digest = recDigest
		misapplied := s3StageDecision(w, ctx, key, other)
		if err := s3Check(s3StageDecision(w, ctx, key, decision), w.applyStaged(ctx, key, nil)); err != nil {
			return err
		}
		stored, err := s3Stored(w, key)
		if err != nil {
			return err
		}
		forward := w.forwardRead(s3Gen).Record
		return s3Check(
			s3Expect(errors.Is(misapplied, rolelease.ErrInvalidRequest), "the decision of another action answers %v", misapplied),
			s3Expect(stored.Copy.Sequence == settles, "over %d copies the move settled on the copy at %d, want %d", len(copies), stored.Copy.Sequence, settles),
			s3Expect(forward.Outstanding == 0 && forward.Barrier.Equal(in.Scan.CapturedAt), "over %d copies the move left count %d and barrier %s, want 0 and the scan's %s", len(copies), forward.Outstanding, forward.Barrier, in.Scan.CapturedAt))
	})
}

func s3F2(f s3Forward) error {
	var errs []error
	for _, path := range s3TerminalPaths {
		err := s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
			if err := w.startForward(ctx, s3Gen); err != nil {
				return err
			}
			key := s3Key(1)
			if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
				return err
			}
			if err := w.openAction(ctx, s3Key(2), "pub-2", rolelease.ActionForward, rolelease.CallerSession); err != nil {
				return err
			}
			barrier := w.forwardRead(s3Gen).Record.Barrier
			synctest.Sleep(10 * time.Hour)
			observed := time.Now().UTC()
			var duplicateAt *time.Time
			want := barrier
			if path == "own-copy" || path == "stored-result" || path == "repeat" || path == "foreign-duplicate" || path == "move-foreign" {
				duplicateAt, want = &observed, observed
			}
			racing := w.switchForward(ctx, f, s3Gen, barrier.Add(72*time.Hour), s3Evidence1)
			w.leases.SetMaxBytes(1)
			_, crashed := w.terminal(ctx, key, path, duplicateAt)
			w.leases.SetMaxBytes(0)
			open, _, _ := w.record(key)
			outstanding := w.forwardRead(s3Gen).Record.Outstanding
			w.leases.LoseNextAnswer()
			if _, err := w.terminal(ctx, key, path, duplicateAt); !errors.Is(err, rolelease.ErrAnswerLost) {
				return fmt.Errorf("the terminal batch answered %v, want its lost answer", err)
			}
			settled, _, _ := w.record(key)
			duplicate, err := w.terminal(ctx, key, path, duplicateAt)
			if err != nil {
				return err
			}
			again, _, _ := w.record(key)
			record := w.forwardRead(s3Gen).Record
			if _, err := w.terminal(ctx, s3Key(2), "own-copy", nil); err != nil {
				return err
			}
			var early error = rolelease.ErrSwitchRefused
			if duplicateAt != nil {
				early = w.switchForward(ctx, f, s3Gen, barrier.Add(72*time.Hour), s3Evidence1)
			}
			onTime := w.switchForward(ctx, f, s3Gen, want.Add(72*time.Hour), s3Evidence1)
			return s3Check(
				s3Expect(errors.Is(racing, rolelease.ErrSwitchRefused), "a switch beside the outstanding action answered %v", racing),
				s3Expect(errors.Is(crashed, rolelease.ErrStoreFull) && open.State == rolelease.SendAccepting && outstanding == 2, "before its batch the action is %s with count %d (%v)", open.State, outstanding, crashed),
				s3Expect(settled.State != rolelease.SendAccepting || settled.Converted, "the terminal batch left %s", settled.State),
				s3Expect(duplicate == nil && again.State == settled.State, "the duplicate completion wrote %v", duplicate),
				s3Expect(record.Outstanding == 1 && record.Barrier.Equal(want), "the terminal path left %+v, want count 1 and barrier %s", record, want),
				s3Expect(errors.Is(early, rolelease.ErrSwitchRefused), "the switch 72 hours after the old barrier answered %v", early),
				onTime)
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("path %s: %w", path, err))
		}
	}
	return s3Check(errs...)
}

func s3F7(f s3Forward) error {
	var errs []error
	errs = append(errs, s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
		if err := w.startForward(ctx, s3Gen); err != nil {
			return err
		}
		stale := w.forwardRead(s3Gen)
		if err := w.openAction(ctx, s3Key(1), "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
			return err
		}
		_, retried, err := w.impl.admitAction(s3Key(2), s3Legacy("pub-2", rolelease.ActionForward), legacyRoute(w.leases, s3Gen), stale)
		if err != nil {
			return err
		}
		if staleCreation := w.apply(ctx, retried); !errors.Is(staleCreation, rolelease.ErrConditionFailed) {
			return fmt.Errorf("a creation on a stale forward revision answered %v", staleCreation)
		}
		if err := w.openAction(ctx, s3Key(2), "pub-2", rolelease.ActionForward, rolelease.CallerSession); err != nil {
			return err
		}
		counted := w.forwardRead(s3Gen).Record.Outstanding
		for _, key := range []string{s3Key(1), s3Key(2)} {
			if _, err := w.terminal(ctx, key, "own-copy", nil); err != nil {
				return err
			}
		}
		synctest.Sleep(72 * time.Hour)
		if err := w.switchForward(ctx, f, s3Gen, time.Now().UTC(), s3Evidence1); err != nil {
			return err
		}
		if err := w.openAction(ctx, s3Key(3), "pub-3", rolelease.ActionForward, rolelease.CallerSession); err != nil {
			return err
		}
		legacy, _, _ := w.record(s3Key(1))
		prefixed, _, _ := w.record(s3Key(3))
		w.exec.always = rolelease.ExecutionNoResponders
		var ids []string
		for range 2 {
			synctest.Sleep(time.Minute)
			if _, err := w.execute(ctx, s3Key(3), rolelease.CausePass, true); err != nil {
				return err
			}
		}
		for _, call := range w.exec.Calls() {
			ids = append(ids, call.MsgID)
		}
		return s3Check(
			s3Expect(counted == 2, "two legacy-form creations counted %d", counted),
			s3Expect(legacy.Action.IDForm == rolelease.ForwardIDLegacy && legacy.Action.MessageID == "legacy-pub-1", "the creation before the switch recorded %s %s", legacy.Action.IDForm, legacy.Action.MessageID),
			s3Expect(prefixed.Action.IDForm == rolelease.ForwardIDPrefixed && prefixed.Action.MessageID == "role-forward:"+recDigest, "the creation after the switch recorded %s %s", prefixed.Action.IDForm, prefixed.Action.MessageID),
			s3Expect(len(ids) == 2 && ids[0] == prefixed.Action.MessageID && ids[1] == prefixed.Action.MessageID, "the executions went out as %v, not the recorded id", ids))
	}))
	for _, path := range s3TerminalPaths {
		err := s3Bubble(f.s3Impl, func(ctx context.Context, w *s3World) error {
			if err := w.startForward(ctx, s3Gen); err != nil {
				return err
			}
			barrier := w.forwardRead(s3Gen).Record.Barrier
			synctest.Sleep(73 * time.Hour)
			if err := w.switchForward(ctx, f, s3Gen, time.Now().UTC(), s3Evidence1); err != nil {
				return err
			}
			key := s3Key(1)
			if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
				return err
			}
			before, _ := w.leases.Peek(rolelease.ForwardKey(s3Gen))
			observed := barrier.Add(30 * time.Minute)
			if _, err := w.terminal(ctx, key, path, &observed); err != nil {
				return err
			}
			if _, err := w.terminal(ctx, key, path, &observed); err != nil {
				return err
			}
			after, _ := w.leases.Peek(rolelease.ForwardKey(s3Gen))
			settled, _, _ := w.record(key)
			return s3Check(
				s3Expect(slices.Equal(before.Value, after.Value) && before.Revision == after.Revision, "the prefixed %s path changed fwd from %s to %s", path, before.Value, after.Value),
				s3Expect(settled.State != rolelease.SendAccepting || settled.Converted, "the prefixed %s path left %s", path, settled.State))
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("prefixed path %s: %w", path, err))
		}
	}
	return s3Check(errs...)
}

func s3DropForwardOp(batch *rolelease.Batch, err error) (*rolelease.Batch, error) {
	if batch == nil || err != nil {
		return batch, err
	}
	b := *batch
	b.Ops = slices.DeleteFunc(slices.Clone(b.Ops), func(op rolelease.KeyOp) bool {
		return op.Key == rolelease.ForwardKey(s3Gen) || op.Key == rolelease.ForwardKey(s3Gen+1)
	})
	return &b, nil
}

func s3WritesForward(batch *rolelease.Batch) bool {
	return slices.ContainsFunc(batch.Ops, func(op rolelease.KeyOp) bool {
		info, err := rolelease.ParseKey(op.Key)
		return err == nil && info.Kind == rolelease.KindForward
	})
}

func s3ForwardAdded(batch *rolelease.Batch, err error, fwd *rolelease.ForwardRead, decrement bool, at *time.Time) (*rolelease.Batch, error) {
	if batch == nil || err != nil || fwd == nil || s3WritesForward(batch) {
		return batch, err
	}
	next := fwd.Record
	if decrement {
		next.Outstanding--
	}
	if at != nil && at.After(next.Barrier) {
		next.Barrier = *at
	}
	value, err := rolelease.EncodeForwardRecord(rolelease.ForwardKey(next.Generation), next)
	b := *batch
	b.Ops = append(slices.Clone(b.Ops), rolelease.UpdateOp(rolelease.ForwardKey(next.Generation), value, fwd.Revision))
	return &b, err
}

func s3ForwardFaults(real s3Forward) []recFault[s3Forward] {
	bypass := fwdWith(real, func(f *s3Forward) {
		f.settleOwnCopy = func(key string, read rolelease.Entry, c rolelease.StoredCopy, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
			return s3DropForwardOp(s3SettleOwn(key, read, c, s))
		}
		f.settleBinding = func(key string, read rolelease.Entry, b rolelease.FenceBinding, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
			return s3DropForwardOp(rolelease.SettleBinding(key, read, b, s))
		}
	})
	moveOutside := fwdWith(real, func(f *s3Forward) {
		f.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
			return s3DropForwardOp(rolelease.ApplyMoveSend(key, read, a))
		}
	})
	copyStoredCount := fwdWith(real, func(f *s3Forward) {
		f.rebuild = func(r rolelease.ForwardRebuild) (rolelease.ForwardRecord, rolelease.Batch, error) {
			if r.Source != nil && !r.Source.Switched() {
				r.Outstanding = r.Source.Outstanding
			}
			return rolelease.RebuildForward(r)
		}
	})
	return []recFault[s3Forward]{
		{"barrier-before-the-first-attempt", "F1", fwdWith(real, func(f *s3Forward) {
			f.start = func(g uint64, at time.Time, existing *rolelease.ForwardRead) (*rolelease.Batch, error) {
				return rolelease.StartForward(g, at.Add(-24*time.Hour), existing)
			}
		})},
		{"record-only-the-first-generation", "F1", fwdWith(real, func(f *s3Forward) {
			f.start = func(g uint64, at time.Time, existing *rolelease.ForwardRead) (*rolelease.Batch, error) {
				if g != s3Gen {
					return nil, nil
				}
				return rolelease.StartForward(g, at, existing)
			}
		})},
		{"bypass-the-terminal-batch", "F2", bypass},
		{"apply-a-move-decision-outside-the-batch", "F2", moveOutside},
		{"drop-the-moves-duplicate-observation", "move-meets-a-foreign-copy", fwdWith(real, func(f *s3Forward) {
			f.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				d, err := rolelease.DecideMoveSend(in, r, ev)
				d.DuplicateAt = time.Time{}
				return d, err
			}
		})},
		{"forget-the-foreign-copy-beside-the-actions-own", "move-meets-a-foreign-copy", fwdWith(real, func(f *s3Forward) {
			f.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				if own := slices.IndexFunc(ev.Copies, func(c rolelease.EvidenceCopy) bool { return c.Stamp == s3OwnDigest(r) }); own >= 0 {
					ev.Copies = ev.Copies[own : own+1]
				}
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"settle-on-a-duplicate-with-no-time", "duplicate-with-no-time", fwdWith(real, func(f *s3Forward) {
			f.settleBinding = func(key string, read rolelease.Entry, b rolelease.FenceBinding, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				if s.Forward != nil && (s.DuplicateAt == nil || s.DuplicateAt.IsZero()) {
					s.DuplicateAt = &s.Forward.Record.Barrier
				}
				return rolelease.SettleBinding(key, read, b, s)
			}
		})},
		{"decide-on-a-scan-with-no-capture-time", "duplicate-with-no-time", fwdWith(real, func(f *s3Forward) {
			f.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				if in.Scan.CapturedAt.IsZero() {
					in.Scan.CapturedAt = r.CreatedAt
				}
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"stage-a-duplicate-with-no-time", "duplicate-with-no-time", fwdWith(real, func(f *s3Forward) {
			f.stageMove = func(in rolelease.MoveStage, d rolelease.MoveDecision) (*rolelease.Batch, error) {
				if d.Stored != nil && d.DuplicateAt.IsZero() {
					d.DuplicateAt = d.Stored.StoredAt
				}
				return rolelease.StageMoveDecision(in, d)
			}
		})},
		{"drop-the-time-of-the-forwards-own-duplicate", "own-duplicate-raises-the-barrier", fwdWith(real, func(f *s3Forward) {
			f.applyResult = func(key string, read rolelease.Entry, result rolelease.ExecutionResult, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				result.DuplicateAt = nil
				return rolelease.ApplyExecutionResult(key, read, result, s)
			}
		})},
		{"apply-any-decision-to-the-action", "move-meets-a-foreign-copy", fwdWith(real, func(f *s3Forward) {
			f.stageMove = func(in rolelease.MoveStage, d rolelease.MoveDecision) (*rolelease.Batch, error) {
				record, err := rolelease.DecodeAdmissionRecord(in.Action.Key, in.Action.Value)
				if err != nil {
					return nil, err
				}
				d.Digest = s3OwnDigest(*record.Send)
				return rolelease.StageMoveDecision(in, d)
			}
		})},
		{"restart-the-barrier-at-every-move", "F5", fwdWith(real, func(f *s3Forward) {
			f.moveForward = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, basis rolelease.RecoveryBasis) (rolelease.CopyPlan, error) {
				basis.Lossy = true
				return rolelease.MoveCopy(copy, movingAck, listing, basis)
			}
		})},
		{"ignore-the-verified-duplicate", "F2", fwdWith(real, func(f *s3Forward) {
			f.settleOwnCopy = func(key string, read rolelease.Entry, c rolelease.StoredCopy, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				s.DuplicateAt = nil
				return s3SettleOwn(key, read, c, s)
			}
			f.settleBinding = func(key string, read rolelease.Entry, b rolelease.FenceBinding, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				s.DuplicateAt = nil
				return rolelease.SettleBinding(key, read, b, s)
			}
		})},
		{"decrement-on-a-duplicate-completion", "F2", fwdWith(real, func(f *s3Forward) {
			f.settleOwnCopy = func(key string, read rolelease.Entry, c rolelease.StoredCopy, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				batch, err := s3SettleOwn(key, read, c, s)
				fwd := s.Forward
				if batch != nil || err != nil || fwd == nil || fwd.Record.Outstanding == 0 {
					return batch, err
				}
				next := fwd.Record
				next.Outstanding--
				value, err := rolelease.EncodeForwardRecord(rolelease.ForwardKey(s3Gen), next)
				b := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteForwardTransition}, rolelease.UpdateOp(rolelease.ForwardKey(s3Gen), value, fwd.Revision))
				return &b, err
			}
		})},
		{"keep-the-restored-barrier", "F3", fwdWith(real, func(f *s3Forward) {
			f.rebuild = func(r rolelease.ForwardRebuild) (rolelease.ForwardRecord, rolelease.Batch, error) {
				r.Lossy = false
				return rolelease.RebuildForward(r)
			}
		})},
		{"start-a-missing-record-at-an-old-time", "F4", fwdWith(real, func(f *s3Forward) {
			f.rebuild = func(r rolelease.ForwardRebuild) (rolelease.ForwardRecord, rolelease.Batch, error) {
				r.RecoveryStart = r.RecoveryStart.Add(-72 * time.Hour)
				return rolelease.RebuildForward(r)
			}
		})},
		{"copy-the-stored-count", "F5", copyStoredCount},
		{"reset-the-switched-state-in-a-move", "F5", fwdWith(real, func(f *s3Forward) {
			f.rebuild = func(r rolelease.ForwardRebuild) (rolelease.ForwardRecord, rolelease.Batch, error) {
				if r.Source != nil && r.Source.Switched() {
					r.Source = nil
				}
				return rolelease.RebuildForward(r)
			}
		})},
		{"switch-past-its-conditions", "F6", fwdWith(real, func(f *s3Forward) {
			f.switchTo = func(read rolelease.ForwardRead, at time.Time, evidence string) (rolelease.Batch, error) {
				read.Record.Outstanding = 0
				if evidence == "" {
					evidence = "forged"
				}
				if early := read.Record.Barrier.Add(rolelease.ForwardSwitchWait); at.Before(early) {
					at = early
				}
				return rolelease.SwitchForward(read, at, evidence)
			}
		})},
		{"decrement-for-a-prefixed-action", "F7", fwdWith(real, func(f *s3Forward) {
			f.settleOwnCopy = func(key string, read rolelease.Entry, c rolelease.StoredCopy, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				batch, err := s3SettleOwn(key, read, c, s)
				return s3ForwardAdded(batch, err, s.Forward, true, nil)
			}
		})},
		{"advance-the-barrier-for-a-prefixed-action", "F7", fwdWith(real, func(f *s3Forward) {
			f.settleBinding = func(key string, read rolelease.Entry, b rolelease.FenceBinding, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
				batch, err := rolelease.SettleBinding(key, read, b, s)
				return s3ForwardAdded(batch, err, s.Forward, false, s.DuplicateAt)
			}
		})},
		{"create-without-the-forward-batch", "F7", fwdWith(real, func(f *s3Forward) {
			f.admitAction = func(key string, send rolelease.LegacySend, route rolelease.LegacyRoute, fwd *rolelease.ForwardRead) (rolelease.SendRecord, rolelease.Batch, error) {
				record, batch, err := rolelease.AdmitLegacyAction(key, send, route, fwd)
				batch.Ops = batch.Ops[:1]
				return record, batch, err
			}
		})},
		{"retry-under-another-id-form", "F7", fwdWith(real, func(f *s3Forward) {
			f.decideExecution = func(r rolelease.SendRecord, c rolelease.ExecutionContext) (*rolelease.ExecutorAction, error) {
				a, err := rolelease.DecideExecution(r, c)
				if a != nil && c.Cause == rolelease.CausePass {
					a.MsgID = "legacy-" + r.PublicationID
				}
				return a, err
			}
		})},
	}
}
