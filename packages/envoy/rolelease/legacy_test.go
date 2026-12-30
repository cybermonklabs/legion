package rolelease_test

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const s3OtherStamp = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"

func s3MoveAt(capturedAt time.Time) rolelease.MoveInput {
	upper := rolelease.StreamPosition{StreamID: recStream, Sequence: 7}
	return rolelease.MoveInput{ActivationID: recActivation, Activating: s3ListenerFree(recActivation, upper.Sequence), Scan: rolelease.MoveScan{Complete: true, CapturedAt: capturedAt, Upper: upper}}
}

func s3Evidence(seq uint64, stamp string) rolelease.EvidenceCopy {
	at := time.Now().UTC()
	return rolelease.EvidenceCopy{Copy: rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: seq, StoredAt: at, KeepUntil: at.Add(72 * time.Hour)}, Stamp: stamp, SubjectOK: true, DigestOK: true, SameMessage: true}
}

func s3SameCopy(a, b rolelease.StoredCopy) bool {
	return a.StreamID == b.StreamID && a.Sequence == b.Sequence && a.StoredAt.Equal(b.StoredAt) && a.KeepUntil.Equal(b.KeepUntil)
}

func s3Bound(kind rolelease.BindingKind, seq uint64) *rolelease.FenceBinding {
	if kind == rolelease.BindingRefused {
		return &rolelease.FenceBinding{Digest: recDigest, Kind: kind, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSessionStopped, Holder: s3Observed(rolelease.HolderStopped)}}
	}
	c := s3Evidence(seq, "").Copy
	return &rolelease.FenceBinding{Digest: recDigest, Kind: kind, Copy: &c}
}

func s3OwnDigest(record rolelease.SendRecord) string {
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		panic(err)
	}
	return digest.String()
}

func s3OwnBinding(record rolelease.SendRecord, b *rolelease.FenceBinding) *rolelease.FenceBinding {
	if b == nil || b.Digest != recDigest {
		return b
	}
	own := *b
	own.Digest = s3OwnDigest(record)
	return &own
}

func s3OwnCopies(record rolelease.SendRecord, copies []rolelease.EvidenceCopy) []rolelease.EvidenceCopy {
	copies = slices.Clone(copies)
	for i := range copies {
		if copies[i].Stamp == recDigest {
			copies[i].Stamp = s3OwnDigest(record)
		}
	}
	return copies
}

func s3OwnMove(record rolelease.SendRecord, ev rolelease.MoveSendEvidence) rolelease.MoveSendEvidence {
	ev.Binding, ev.Copies = s3OwnBinding(record, ev.Binding), s3OwnCopies(record, ev.Copies)
	return ev
}

func s3OwnAct(record rolelease.SendRecord, ev rolelease.ExecutionEvidence) rolelease.ExecutionEvidence {
	ev.Binding, ev.Copies = s3OwnBinding(record, ev.Binding), s3OwnCopies(record, ev.Copies)
	return ev
}

func s3PastTurn(ev rolelease.ExecutionEvidence) rolelease.ExecutionEvidence {
	ev.Turn = rolelease.StreamPosition{StreamID: s3LaneStream, Sequence: 40}
	ev.Read = ev.Turn
	return ev
}

func s3SettleOwn(key string, read rolelease.Entry, copy rolelease.StoredCopy, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil {
		return nil, err
	}
	return rolelease.SettleOwnCopy(key, read, rolelease.EvidenceCopy{Copy: copy, Stamp: s3OwnDigest(*record.Send), SubjectOK: true, DigestOK: true}, s)
}

func (w *s3World) openAction(ctx context.Context, key, pub string, kind rolelease.ActionKind, sender rolelease.CallerKind) error {
	return w.openActionWithMode(ctx, key, pub, kind, sender, rolelease.ModeOrdinary)
}

func s3KeyFor(sender rolelease.CallerKind, pub string) string {
	if sender == rolelease.CallerDaemon {
		return rolelease.AdmissionKey(s3Gen, rolelease.SendKeyHash(rolelease.SendingCaller{Kind: sender, Identity: "daemon-1"}, pub))
	}
	return s3KeyOf(s3Send(pub))
}

func (w *s3World) openActionWithMode(ctx context.Context, key, pub string, kind rolelease.ActionKind, sender rolelease.CallerKind, mode rolelease.SendMode) error {
	if kind == rolelease.ActionForward && w.forwardRead(s3Gen) == nil {
		if err := w.startForward(ctx, s3Gen); err != nil {
			return err
		}
	}
	send := s3Legacy(pub, kind)
	send.Mode = mode
	if sender == rolelease.CallerDaemon {
		send.Send.SenderKind, send.Send.Caller = sender, &rolelease.SendingCaller{Kind: sender, Identity: "daemon-1"}
		send.Send.Notice = &rolelease.DaemonNotice{Topic: "notifications.legion.daemon.notice", Summary: "notice", Payload: "{}", DedupeKey: "dedupe-" + pub}
	}
	_, batch, err := w.impl.admitAction(key, send, legacyRoute(w.leases, s3Gen), w.forwardRead(s3Gen))
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *s3World) moveSend(ctx context.Context, key string, in rolelease.MoveInput, ev rolelease.MoveSendEvidence) error {
	record, _, err := w.record(key)
	if err != nil {
		return err
	}
	decision, err := w.impl.decideMoveSend(in, record, s3OwnMove(record, ev))
	if err != nil {
		return err
	}
	return w.impl.recordMove(w, ctx, key, decision)
}

func (w *s3World) controls() *ctlWorld {
	return &ctlWorld{impl: realCtl(), journal: w.journal, leases: w.leases, nctl: 3, acts: map[string]int{}, ended: map[string]bool{}}
}

func (w *s3World) startControl(ctx context.Context, n int, read rolelease.Entry) error {
	in, err := w.controls().startInput(ctx, rolelease.ControlOperation{ID: s3ID(n), Kind: rolelease.ControlOperationCaller, Executor: "conn-1"},
		&rolelease.ControlClaim{Key: ctlKey(n), Read: read, At: time.Now().UTC()})
	if err != nil {
		return err
	}
	batch, err := w.impl.startControl(in)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *s3World) openControl(ctx context.Context, n int, started bool) error {
	_, batch, err := w.impl.admitControl(ctlKey(n), ctlRequest(n), legacyRoute(w.leases, s3Gen))
	if err != nil {
		return err
	}
	if err := w.apply(ctx, batch); err != nil {
		return err
	}
	_, read, _ := w.admission(ctlKey(n))
	if _, batch, err = rolelease.ClaimControlDispatch(ctlKey(n), read, time.Now().UTC()); err != nil {
		return err
	}
	if err := w.apply(ctx, batch); err != nil || !started {
		return err
	}
	_, read, _ = w.admission(ctlKey(n))
	return w.startControl(ctx, n, read)
}

func (w *s3World) moveControl(ctx context.Context, n int, in rolelease.MoveInput) error {
	record, _, err := w.admission(ctlKey(n))
	if err != nil {
		return err
	}
	d, err := w.impl.decideMoveCtl(in, *record.Control)
	if err != nil {
		return err
	}
	return w.impl.recordMove(w, ctx, ctlKey(n), d)
}

func (w *s3World) controlRetry(ctx context.Context, n int) (rolelease.ControlReplay, error) {
	record, read, err := w.admission(ctlKey(n))
	if err != nil {
		return rolelease.ControlReplay{}, err
	}
	if err := rolelease.CheckControlRequest(record, ctlRequest(n)); err != nil {
		return rolelease.ControlReplay{}, err
	}
	replay := rolelease.ReplayControl(*record.Control)
	if replay.Step != rolelease.ControlStepFresh {
		return replay, nil
	}
	_, batch, err := w.impl.admitSuperseding(ctlKey(n), read, ctlRequest(n), legacyRoute(w.leases, s3Gen))
	if err != nil {
		return replay, err
	}
	return replay, w.apply(ctx, batch)
}

func (w *s3World) lateResult(ctx context.Context, n int, result string) error {
	in, err := w.controls().resultInput(s3Gen, n, ctlOpKey(s3ID(n)), ctlWinner(n, "conn-1"), result)
	if err != nil {
		return err
	}
	d, err := w.impl.controlResult(in)
	if err != nil {
		return err
	}
	return w.applyOptional(ctx, d.Batch)
}

func TestMoveDecidesEachOpenLegacyAction(t *testing.T) {
	real := realS3()
	rows := []recRow[s3Impl]{
		{"bound-to-commit", func(impl s3Impl) error { return s3BoundToCommit(impl) }},
		{"needs-the-commit", s3NeedsTheCommit},
		{"close-names-its-admission", s3CloseNamesItsAdmission},
		{"stale-close", s3StaleClose},
		{"stage-stands", s3StageStands},
		{"stale-application", s3StaleApplication},
		{"reused-id", s3ReusedID},
		{"answer-names-the-leases-holder", s3AnswerNamesTheHolder},
		{"control-never-executed", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				if err := w.openControl(ctx, 1, false); err != nil {
					return err
				}
				if err := w.moveControl(ctx, 1, s3MoveAt(time.Now())); err != nil {
					return err
				}
				if err := w.applyStaged(ctx, ctlKey(1), nil); err != nil {
					return err
				}
				closed, _, _ := w.admission(ctlKey(1))
				first, err := w.controlRetry(ctx, 1)
				if err != nil {
					return err
				}
				fresh, _, _ := w.admission(ctlKey(1))
				second, err := w.controlRetry(ctx, 1)
				if err != nil {
					return err
				}
				repeated := func(state rolelease.ControlState) error {
					if err := w.applyStaged(ctx, ctlKey(1), nil); err != nil {
						return err
					}
					retry, _, err := w.admission(ctlKey(1))
					return s3Check(err, s3Expect(retry.Control.State == state && retry.Control.ClosedBy == "", "a repeat of the close left the retry %s, closed by %q; want it %s and open", retry.Control.State, retry.Control.ClosedBy, state))
				}
				errs := []error{repeated(rolelease.ControlAdmitted)}
				_, read, _ := w.admission(ctlKey(1))
				_, claim, err := rolelease.ClaimControlDispatch(ctlKey(1), read, time.Now().UTC())
				if err != nil {
					return s3Check(append(errs, err)...)
				}
				if err := w.apply(ctx, claim); err != nil {
					return s3Check(append(errs, err)...)
				}
				return s3Check(append(errs, repeated(rolelease.ControlDispatched),
					s3Expect(closed.Control.State == rolelease.ControlNeverExecuted && closed.Control.ClosedBy == recActivation, "the close left %+v", closed.Control),
					s3Expect(first.Step == rolelease.ControlStepFresh && fresh.Control.State == rolelease.ControlAdmitted, "the same-id retry answered %+v over %s", first, fresh.Control.State),
					s3Expect(second.Step == rolelease.ControlStepInFlight, "the second retry answered %+v, not from the fresh record", second))...)
			})
		}},
		{"control-effect-unknown", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				if err := w.openControl(ctx, 1, true); err != nil {
					return err
				}
				if err := w.moveControl(ctx, 1, s3MoveAt(time.Now())); err != nil {
					return err
				}
				if err := w.applyStaged(ctx, ctlKey(1), nil); err != nil {
					return err
				}
				closed, _, _ := w.admission(ctlKey(1))
				replay, err := w.controlRetry(ctx, 1)
				after, _, _ := w.admission(ctlKey(1))
				fresh := w.openControl(ctx, 2, false)
				errs := []error{err,
					s3Expect(errors.Is(fresh, rolelease.ErrRoleLeased), "a new id after the commit answers %v, want the leased role's routing", fresh),
					s3Expect(closed.Control.State == rolelease.ControlEffectUnknown, "the close left %s", closed.Control.State),
					s3Expect(replay.Step == rolelease.ControlStepEffectUnknown && after.Control.State == rolelease.ControlEffectUnknown, "the same id answered %+v and left %s", replay, after.Control.State)}
				for _, between := range []bool{true, false} {
					errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
						if err := w.openControl(ctx, 1, true); err != nil {
							return err
						}
						if err := w.moveControl(ctx, 1, s3MoveAt(time.Now())); err != nil {
							return err
						}
						if between {
							if err := w.lateResult(ctx, 1, `{"released":true}`); err != nil {
								return err
							}
						}
						if err := w.applyStaged(ctx, ctlKey(1), nil); err != nil {
							return err
						}
						if !between {
							if err := w.lateResult(ctx, 1, `{"released":true}`); err != nil {
								return err
							}
						}
						replay, err := w.controlRetry(ctx, 1)
						return s3Check(err, s3Expect(replay.Step == rolelease.ControlStepResult && replay.Result == `{"released":true}`, "after the late result landed (between the decision and its application %t) the same id answers %+v", between, replay))
					}))
				}
				return s3Check(errs...)
			})
		}},
		{"send-held", func(impl s3Impl) error { return s3SendHeld(impl) }},
		{"send-not-held", func(impl s3Impl) error { return s3SendNotHeld(impl) }},
		{"deadline-boundary", func(impl s3Impl) error {
			var errs []error
			for _, offset := range []time.Duration{-time.Millisecond, 0, time.Millisecond} {
				errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
					key := s3Key(1)
					if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
						return err
					}
					record, _, _ := w.record(key)
					deadline := rolelease.LegacyActionDeadline(record.CreatedAt)
					synctest.Sleep(deadline.Add(offset + 2*time.Millisecond).Sub(time.Now()))
					if err := w.moveSend(ctx, key, s3MoveAt(deadline.Add(offset)), rolelease.MoveSendEvidence{}); err != nil {
						return err
					}
					if err := w.applyStaged(ctx, key, nil); err != nil {
						return err
					}
					applied, _, _ := w.record(key)
					if offset < 0 {
						return s3Expect(applied.Converted && applied.State == rolelease.SendAccepting, "the capture before the deadline left %s", applied.State)
					}
					landed := s3Landed(w)
					answer, err := w.retry(ctx, key, s3Retry())
					if err != nil {
						return err
					}
					anchored, _, err := w.record(key)
					if err != nil {
						return err
					}
					again, err := w.retry(ctx, key, s3Retry())
					return s3Check(err, s3Answer(answer, s3Lost()), s3Answer(again, s3Lost()),
						s3Expect(applied.State == rolelease.SendEnded, "the capture at %v from the deadline left %s", offset, applied.State),
						s3Expect(anchored.AnsweredAt.Equal(time.Now()) && s3Landed(w) == landed+1 && len(w.mailbox.Stored()) == 0, "the lost end did not record exactly its first-answer anchor, or its retry stored something"))
				}))
			}
			return s3Check(errs...)
		}},
		{"send-keep", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				if err := s3Check(w.openAction(ctx, s3Key(9), "pub-9", rolelease.ActionForward, rolelease.CallerSession),
					w.openAction(ctx, s3Key(1), "pub-1", rolelease.ActionKeep, rolelease.CallerSession), w.openAction(ctx, s3Key(2), "pub-2", rolelease.ActionKeep, rolelease.CallerSession)); err != nil {
					return err
				}
				before := w.forwardRead(s3Gen).Record
				for n, ev := range []rolelease.MoveSendEvidence{{Copies: []rolelease.EvidenceCopy{s3Evidence(4, recDigest)}}, {}} {
					if err := w.moveSend(ctx, s3Key(n+1), s3MoveAt(time.Now()), ev); err != nil {
						return err
					}
				}
				if err := s3Check(w.applyStaged(ctx, s3Key(1), nil), w.applyStaged(ctx, s3Key(2), nil)); err != nil {
					return err
				}
				stored, _ := s3Stored(w, s3Key(1))
				converted, _, _ := w.record(s3Key(2))
				after := w.forwardRead(s3Gen).Record
				return s3Check(s3Expect(stored.Copy != nil && stored.Copy.Sequence == 4, "the kept copy settled %+v", stored.Copy),
					s3Expect(converted.Converted, "the keep without a copy is %s, not converted", converted.State),
					s3Expect(after.Outstanding == before.Outstanding && after.Barrier.Equal(before.Barrier), "the keeps changed the forward record from %+v to %+v", before, after))
			})
		}},
		{"incomplete-evidence", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3Key(1)
				if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
					return err
				}
				if err := w.openControl(ctx, 2, false); err != nil {
					return err
				}
				now := time.Now()
				incomplete := func(change func(*rolelease.MoveInput)) rolelease.MoveInput {
					in := s3MoveAt(now)
					q := *in.Activating.Quiesced
					nw := *q.NoWriter
					q.NoWriter = &nw
					in.Activating.Quiesced = &q
					change(&in)
					return in
				}
				cases := map[string]rolelease.MoveInput{
					"incomplete coverage":                           incomplete(func(in *rolelease.MoveInput) { in.Scan.Complete = false }),
					"no upper position":                             incomplete(func(in *rolelease.MoveInput) { in.Scan.Upper = rolelease.StreamPosition{} }),
					"a scan of an earlier attempt, below the fence": incomplete(func(in *rolelease.MoveInput) { in.Scan.Upper.Sequence-- }),
					"a scan of another stream":                      incomplete(func(in *rolelease.MoveInput) { in.Scan.Upper.StreamID = recOtherStream }),
					"no fence":                                      incomplete(func(in *rolelease.MoveInput) { in.Activating.Quiesced.FenceAck.Sequence = 0 }),
					"route on, no drain":                            incomplete(func(in *rolelease.MoveInput) { in.Activating.Quiesced.NoWriter.LegacyRoleRoute = true }),
					"no setting read":                               incomplete(func(in *rolelease.MoveInput) { in.Activating.Quiesced.NoWriter = nil }),
					"uncertified snapshot":                          incomplete(func(in *rolelease.MoveInput) { in.Activating.Quiesced.NoWriter.RoundsCertified = false }),
					"another move's id":                             incomplete(func(in *rolelease.MoveInput) { in.ActivationID = recOtherMove }),
					"no boundary":                                   incomplete(func(in *rolelease.MoveInput) { in.Activating.Quiesced.Boundary = rolelease.StreamPosition{} }),
					"no legacy base":                                incomplete(func(in *rolelease.MoveInput) { in.Activating.Quiesced.LegacyBase = rolelease.LegacyBase{} }),
					"both kinds": incomplete(func(in *rolelease.MoveInput) {
						in.Activating.Quiesced.ListenerDrain = &rolelease.ListenerDrain{DrainAnswer: 3}
					}),
					"a drain with no answer": incomplete(func(in *rolelease.MoveInput) {
						in.Activating.Quiesced.NoWriter, in.Activating.Quiesced.ListenerDrain = nil, &rolelease.ListenerDrain{}
					}),
					"drain with route on":   incomplete(func(in *rolelease.MoveInput) {}),
					"listener drain itself": incomplete(func(in *rolelease.MoveInput) {}),
				}
				drain := cases["drain with route on"]
				drain.Activating.Quiesced.NoWriter, drain.Activating.Quiesced.ListenerDrain = nil, &rolelease.ListenerDrain{DrainAnswer: 3}
				delete(cases, "drain with route on")
				delete(cases, "listener drain itself")
				var errs []error
				for name, in := range cases {
					errSend := w.moveSend(ctx, key, in, rolelease.MoveSendEvidence{})
					errCtl := w.moveControl(ctx, 2, in)
					errs = append(errs, s3Expect(errors.Is(errSend, rolelease.ErrMoveRefused) && errors.Is(errCtl, rolelease.ErrMoveRefused), "%s: the decisions answered %v and %v", name, errSend, errCtl))
				}
				recorded := s3Stages(w.leases)
				record, _, _ := w.record(key)
				errs = append(errs, s3Expect(recorded == 0 && record.State == rolelease.SendAccepting, "refused decisions recorded %d decisions or changed the action to %s", recorded, record.State))
				errs = append(errs, w.moveSend(ctx, key, drain, rolelease.MoveSendEvidence{}), w.moveControl(ctx, 2, drain))
				errs = append(errs, s3Expect(s3Stages(w.leases) == 2, "the drain evidence staged %d decisions", s3Stages(w.leases)))
				sendBefore, _ := w.leases.Peek(key)
				controlBefore, _ := w.leases.Peek(ctlKey(2))
				leaseKey, err := rolelease.LeaseKey(s3Gen, recRole)
				if err != nil {
					return err
				}
				value, err := rolelease.EncodeLease(rolelease.Lease{Generation: s3Gen, Role: recRole, Activating: &drain.Activating})
				if err != nil {
					return err
				}
				w.leases.Put(leaseKey, value)
				putClosedHead(w.leases, s3Gen, recRole, recActivation)
				quiesced, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen, recRole)
				if err != nil {
					return err
				}
				stages, err := lifeStages(ctx, w.leases, w.mailbox.Stored()...)
				if err != nil {
					return err
				}
				committed, err := rolelease.DecideCommit(rolelease.CommitRequest{Lease: quiesced, ActivationID: recActivation, Mover: drain.Activating.Mover, At: time.Now(), ScanID: recWakeID, Scan: scanOver(*drain.Activating.Quiesced), Claim: rolelease.ClaimSnapshot{Base: drain.Activating.Quiesced.LegacyBase}, Stages: stages, Drain: drainRead(w.leases, s3Gen, recRole, recActivation, nil)})
				if err != nil {
					return fmt.Errorf("the commit with open actions: %w", err)
				}
				if err := w.apply(ctx, committed.Batch); err != nil {
					return err
				}
				active, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen, recRole)
				sendAfter, _ := w.leases.Peek(key)
				controlAfter, _ := w.leases.Peek(ctlKey(2))
				return s3Check(append(errs, err,
					s3Expect(active.State == rolelease.RecordActive && active.Lease.Active.PendingImport != nil && active.Lease.Active.PendingImport.ActivationID == recActivation, "the commit left %s", active.State),
					s3Expect(bytes.Equal(sendAfter.Value, sendBefore.Value) && bytes.Equal(controlAfter.Value, controlBefore.Value), "the commit changed an open action's record"))...)
			})
		}},
		{"supersession", func(impl s3Impl) error { return s3Supersession(impl) }},
	}
	faults := s3MoveFaults(real)
	recRunRows(t, real, rows, faults)
	recRunRows(t, s2Real(), []recRow[s2Impl]{{"deadline-boundary-lost-notice", s2DeadlineLostNotice}}, []recFault[s2Impl]{
		{"apply the old-record end with no lost notice", "deadline-boundary-lost-notice", s2NoLoss},
	})
}

func s3BoundToCommit(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		send, ctl := s3Key(1), ctlKey(2)
		if err := w.openAction(ctx, send, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
			return err
		}
		if err := w.openControl(ctx, 2, false); err != nil {
			return err
		}
		snapshot := func() (string, string) {
			a, _ := w.leases.Peek(send)
			b, _ := w.leases.Peek(ctl)
			return string(a.Value), string(b.Value)
		}
		s0, c0 := snapshot()
		decide := func(activation string, seq uint64) error {
			in := s3MoveAt(time.Now())
			in.ActivationID, in.Activating.ActivationID = activation, activation
			return s3Check(w.moveSend(ctx, send, in, rolelease.MoveSendEvidence{Binding: s3Bound(rolelease.BindingRepeat, seq)}), w.moveControl(ctx, 2, in))
		}
		if err := decide(recOtherMove, 10); err != nil {
			return err
		}
		if s1, c1 := snapshot(); s1 != s0 || c1 != c0 {
			return errors.New("a decision changed an adm record before the commit")
		}
		if err := s3DeleteLease(ctx, w.leases, s3Gen); err != nil {
			return err
		}
		aborted := s3Stages(w.leases)
		s2, c2 := snapshot()
		if err := decide(recActivation, 11); err != nil {
			return err
		}
		landed := s3Landed(w)
		for range 2 {
			for _, key := range []string{send, ctl} {
				if err := w.applyStaged(ctx, key, nil); err != nil {
					return err
				}
			}
		}
		stored, err := s3Stored(w, send)
		if err != nil {
			return err
		}
		closed, _, _ := w.admission(ctl)
		applied := s3Landed(w) - landed
		answer, err := w.retry(ctx, send, s3Retry())
		return s3Check(err,
			s3Expect(s2 == s0 && c2 == c0 && aborted == 2, "the abort left a changed adm record, or %d stages for the next move to replace", aborted),
			s3Expect(stored.Copy.Sequence == 11 && closed.Control.State == rolelease.ControlNeverExecuted && closed.Control.ClosedBy == recActivation, "the applications left %+v and %s closed by %s, want the second move's decisions", stored.Copy, closed.Control.State, closed.Control.ClosedBy),
			s3Expect(applied == 2, "two applications each landed %d writes in all, want one per record", applied),
			s3Answer(answer, s3StoredAnswer()))
	})
}

func s3SendHeld(impl s3Impl) error {
	type held struct {
		name    string
		kind    rolelease.ActionKind
		sender  rolelease.CallerKind
		ev      rolelease.MoveSendEvidence
		state   rolelease.SendState
		seq     uint64
		reason  rolelease.RefusalReason
		noFence bool
		own     bool
	}
	foreign := s3Evidence(21, s3OtherStamp)
	unstamped := s3Evidence(22, "")
	mismatch := s3Evidence(23, s3OtherStamp)
	mismatch.DigestOK = false
	wrongSubject := s3Evidence(24, recDigest)
	wrongSubject.SubjectOK = false
	tooLarge := &rolelease.FenceBinding{Digest: recDigest, Kind: rolelease.BindingRefused, Answer: &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonTooLarge}}
	runs := []held{
		{name: "too-large-binding", kind: rolelease.ActionForward, ev: rolelease.MoveSendEvidence{Binding: tooLarge}, state: rolelease.SendRefused, reason: rolelease.ReasonTooLarge},
		{name: "repeat-binding", kind: rolelease.ActionKeep, ev: rolelease.MoveSendEvidence{Binding: s3Bound(rolelease.BindingRepeat, 11)}, state: rolelease.SendStored, seq: 11},
		{name: "foreign-duplicate-binding", kind: rolelease.ActionForward, ev: rolelease.MoveSendEvidence{Binding: s3Bound(rolelease.BindingForeignDuplicate, 12)}, state: rolelease.SendStored, seq: 12},
		{name: "refused-binding", kind: rolelease.ActionKeep, ev: rolelease.MoveSendEvidence{Binding: s3Bound(rolelease.BindingRefused, 0)}, state: rolelease.SendRefused, reason: rolelease.ReasonSessionStopped},
		{name: "stamped-kept-copy", kind: rolelease.ActionKeep, ev: rolelease.MoveSendEvidence{Copies: []rolelease.EvidenceCopy{s3Evidence(13, recDigest)}}, state: rolelease.SendStored, seq: 13, own: true},
		{name: "stamped-forward-occurrence", kind: rolelease.ActionForward, ev: rolelease.MoveSendEvidence{Copies: []rolelease.EvidenceCopy{s3Evidence(14, recDigest)}}, state: rolelease.SendStored, seq: 14, own: true},
		{name: "live-keep-copy", kind: rolelease.ActionKeep, ev: rolelease.MoveSendEvidence{Copies: []rolelease.EvidenceCopy{s3Evidence(15, s3OtherStamp)}}, state: rolelease.SendStored, seq: 15},
		{name: "binding-with-copies", kind: rolelease.ActionKeep, ev: rolelease.MoveSendEvidence{Binding: s3Bound(rolelease.BindingRepeat, 16), Copies: []rolelease.EvidenceCopy{s3Evidence(17, recDigest), s3Evidence(18, s3OtherStamp)}}, state: rolelease.SendStored, seq: 16},
		{name: "refused-binding-with-copy", kind: rolelease.ActionKeep, ev: rolelease.MoveSendEvidence{Binding: s3Bound(rolelease.BindingRefused, 0), Copies: []rolelease.EvidenceCopy{s3Evidence(19, recDigest)}}, state: rolelease.SendRefused, reason: rolelease.ReasonSessionStopped},
		{name: "raw-foreign-forward", kind: rolelease.ActionForward, ev: rolelease.MoveSendEvidence{Copies: []rolelease.EvidenceCopy{foreign}}, state: rolelease.SendStored, seq: 21},
		{name: "raw-unstamped-forward", kind: rolelease.ActionForward, ev: rolelease.MoveSendEvidence{Copies: []rolelease.EvidenceCopy{unstamped}}, state: rolelease.SendStored, seq: 22},
		{name: "raw-foreign-daemon-forward", kind: rolelease.ActionForward, sender: rolelease.CallerDaemon, ev: rolelease.MoveSendEvidence{Copies: []rolelease.EvidenceCopy{foreign}}, state: rolelease.SendStored, seq: 21},
		{name: "digest-mismatch", kind: rolelease.ActionForward, ev: rolelease.MoveSendEvidence{Copies: []rolelease.EvidenceCopy{mismatch}}, state: rolelease.SendRefused, reason: rolelease.ReasonSessionStopped},
		{name: "subject-mismatch", kind: rolelease.ActionForward, ev: rolelease.MoveSendEvidence{Copies: []rolelease.EvidenceCopy{wrongSubject}}, state: rolelease.SendRefused, reason: rolelease.ReasonSessionStopped},
		{name: "no-fence", kind: rolelease.ActionKeep, ev: rolelease.MoveSendEvidence{Binding: s3Bound(rolelease.BindingRepeat, 11)}, noFence: true},
	}
	var errs []error
	for _, r := range runs {
		err := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			sender := r.sender
			if sender == "" {
				sender = rolelease.CallerSession
			}
			key := s3KeyFor(sender, "pub-1")
			if err := w.openActionWithMode(ctx, key, "pub-1", r.kind, sender, rolelease.ModeConnectedOnly); err != nil {
				return err
			}
			in := s3MoveAt(time.Now())
			if r.noFence {
				q := *in.Activating.Quiesced
				q.FenceAck.Sequence = 0
				in.Activating.Quiesced = &q
				err := w.moveSend(ctx, key, in, r.ev)
				return s3Expect(errors.Is(err, rolelease.ErrMoveRefused) && s3Stages(w.leases) == 0, "the decision without the fence answered %v and staged %d", err, s3Stages(w.leases))
			}
			before := w.forwardRead(s3Gen)
			if err := w.moveSend(ctx, key, in, r.ev); err != nil {
				return err
			}
			if err := w.applyStaged(ctx, key, s3HolderIn(rolelease.HolderStopped)); err != nil {
				return err
			}
			if err := w.pass(ctx, key); err != nil {
				return err
			}
			record, _, _ := w.record(key)
			errs := []error{s3Expect(record.State == r.state, "the decision left %s, want %s", record.State, r.state), s3Expect(len(w.mailbox.Stored()) == 0, "the held send stored %d canonical copies", len(w.mailbox.Stored()))}
			if r.state == rolelease.SendStored {
				var want rolelease.StoredCopy
				if r.ev.Binding != nil {
					want = *r.ev.Binding.Copy
				}
				for _, c := range r.ev.Copies {
					if r.ev.Binding == nil && c.Copy.Sequence == r.seq {
						want = c.Copy
					}
				}
				if r.own {
					want.KeepUntil = time.Time{}
				}
				errs = append(errs, s3Expect(record.Copy != nil && s3SameCopy(*record.Copy, want), "the settlement names %+v, want %+v: the bound or foreign copy with its keep deadline, an own copy without one", record.Copy, want))
			}
			if r.state == rolelease.SendRefused {
				errs = append(errs, s3Expect(record.Answer != nil && record.Answer.Reason == r.reason, "the refusal holds %+v", record.Answer))
			}
			if before != nil && r.kind == rolelease.ActionForward {
				after := w.forwardRead(s3Gen)
				errs = append(errs, s3Expect(after.Record.Outstanding == before.Record.Outstanding-1, "the counted forward's decision left the count %d from %d", after.Record.Outstanding, before.Record.Outstanding))
			}
			answer, err := w.retry(ctx, key, s3Retry())
			errs = append(errs, err, s3Expect(answer.Outcome == rolelease.OutcomeStored || answer.Outcome == rolelease.OutcomeRefused, "the retry answered %+v", answer))
			return s3Check(errs...)
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("run %s: %w", r.name, err))
		}
	}
	for _, kind := range []rolelease.BindingKind{rolelease.BindingForeignDuplicate, rolelease.BindingRefused} {
		errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			if err := w.openAction(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession); err != nil {
				return err
			}
			err := w.moveSend(ctx, key, s3MoveAt(time.Now()), rolelease.MoveSendEvidence{Binding: &rolelease.FenceBinding{Digest: recDigest, Kind: kind}})
			return s3Expect(errors.Is(err, rolelease.ErrMoveRefused) && s3Stages(w.leases) == 0, "the decision on a %s binding that names no copy and no answer answered %v and staged %d", kind, err, s3Stages(w.leases))
		}))
	}
	return s3Check(errs...)
}

func s3SendNotHeld(impl s3Impl) error {
	type notHeld struct {
		name   string
		sender rolelease.CallerKind
		mode   rolelease.SendMode
		holder *rolelease.HolderSnapshot
		want   rolelease.RoleSendAnswer
	}
	live := s3HolderIn(rolelease.HolderLive)
	delivered := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeDelivered, Holder: live}
	imported := s3HolderIn(rolelease.HolderLive)
	imported.Pair = leasetest.Pair(s3Gen, 1)
	runs := []notHeld{
		{"ordinary", rolelease.CallerSession, rolelease.ModeOrdinary, nil, s3StoredAnswer()},
		{"connected-only-live", rolelease.CallerSession, rolelease.ModeConnectedOnly, live, delivered},
		{"connected-only-imported", rolelease.CallerSession, rolelease.ModeConnectedOnly, imported, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeDelivered, Holder: imported}},
		{"connected-only-stopped", rolelease.CallerSession, rolelease.ModeConnectedOnly, s3HolderIn(rolelease.HolderStopped), rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonSessionStopped), Holder: s3HolderIn(rolelease.HolderStopped)}},
		{"connected-only-vacant", rolelease.CallerSession, rolelease.ModeConnectedOnly, nil, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonSessionStopped)}},
		{"daemon-connected-only-live", rolelease.CallerDaemon, rolelease.ModeConnectedOnly, live, delivered},
		{"daemon-connected-only-lapsed", rolelease.CallerDaemon, rolelease.ModeConnectedOnly, s3HolderIn(rolelease.HolderGone), rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonSessionStopped), Holder: s3HolderIn(rolelease.HolderGone)}},
		{"daemon-connected-only-vacant", rolelease.CallerDaemon, rolelease.ModeConnectedOnly, nil, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonSessionStopped)}},
		{"daemon-live", rolelease.CallerDaemon, rolelease.ModeOrdinary, live, delivered},
		{"daemon-unclaimed", rolelease.CallerDaemon, rolelease.ModeOrdinary, nil, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonUnclaimed)}},
		{"daemon-lapsed", rolelease.CallerDaemon, rolelease.ModeOrdinary, s3HolderIn(rolelease.HolderGone), rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonHolderLapsed), Holder: s3HolderIn(rolelease.HolderGone)}},
	}
	var errs []error
	for _, r := range runs {
		err := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key := s3KeyFor(r.sender, "pub-1")
			if err := w.openActionWithMode(ctx, key, "pub-1", rolelease.ActionKeep, r.sender, r.mode); err != nil {
				return err
			}
			opened, _, _ := w.record(key)
			if err := w.moveSend(ctx, key, s3MoveAt(time.Now()), rolelease.MoveSendEvidence{}); err != nil {
				return err
			}
			if err := w.applyStaged(ctx, key, r.holder); err != nil {
				return err
			}
			applied, _, _ := w.record(key)
			if err := w.pass(ctx, key); err != nil {
				return err
			}
			answer, err := w.retry(ctx, key, s3Retry())
			copies := 0
			if r.want.Outcome != rolelease.OutcomeRefused {
				copies = 1
			}
			return s3Check(err, s3Answer(answer, r.want),
				s3Expect(applied.CreatedAt.Equal(opened.CreatedAt) && applied.Action.Mode == r.mode, "the conversion changed the creation time or the recorded delivery mode %s", applied.Action.Mode),
				s3Expect(len(w.mailbox.Stored()) == copies, "%d canonical copies, want %d", len(w.mailbox.Stored()), copies))
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("run %s: %w", r.name, err))
		}
	}
	for _, sender := range []rolelease.CallerKind{rolelease.CallerSession, rolelease.CallerDaemon} {
		mode := rolelease.ModeConnectedOnly
		if sender == rolelease.CallerDaemon {
			mode = rolelease.ModeOrdinary
		}
		for _, recovery := range []string{"retry-only", "pass-only"} {
			err := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				key := s3KeyFor(sender, "pub-1")
				if err := w.openActionWithMode(ctx, key, "pub-1", rolelease.ActionKeep, sender, mode); err != nil {
					return err
				}
				if err := w.moveSend(ctx, key, s3MoveAt(time.Now()), rolelease.MoveSendEvidence{}); err != nil {
					return err
				}
				if err := w.applyStaged(ctx, key, live); err != nil {
					return err
				}
				if _, err := w.complete(ctx, key, "copied"); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the completion ended with %v, want the crash", err)
				}
				if recovery == "pass-only" {
					if err := w.pass(ctx, key); err != nil {
						return err
					}
				}
				answer, err := w.retry(ctx, key, s3Retry())
				record, _ := s3Stored(w, key)
				return s3Check(err, s3Answer(answer, delivered), s3Expect(record.State == rolelease.SendStored && record.Answer != nil && record.Answer.Holder != nil && *record.Answer.Holder == *live, "the recovered record is %s with %+v", record.State, record.Answer),
					s3Expect(len(w.mailbox.Stored()) == 1, "%d canonical copies", len(w.mailbox.Stored())))
			})
			if err != nil {
				errs = append(errs, fmt.Errorf("%s %s run: %w", sender, recovery, err))
			}
		}
	}
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
			return err
		}
		if err := w.moveSend(ctx, key, s3MoveAt(time.Now()), rolelease.MoveSendEvidence{}); err != nil {
			return err
		}
		synctest.Sleep(72*time.Hour + time.Minute)
		if err := w.applyStaged(ctx, key, nil); err != nil {
			return err
		}
		if err := w.pass(ctx, key); err != nil {
			return err
		}
		open, _, _ := w.record(key)
		synctest.Sleep(time.Hour)
		if err := w.pass(ctx, key); err != nil {
			return err
		}
		ended, _, _ := w.record(key)
		return s3Check(s3Expect(open.Converted && open.State == rolelease.SendAccepting && len(w.mailbox.Stored()) == 0, "the delayed application left %s with %d copies", open.State, len(w.mailbox.Stored())),
			s3Expect(ended.State == rolelease.SendEnded, "after 73 hours the record is %s", ended.State))
	}))
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		if err := w.openAction(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession); err != nil {
			return err
		}
		opened, _, _ := w.record(key)
		if err := w.moveSend(ctx, key, s3MoveAt(time.Now()), rolelease.MoveSendEvidence{}); err != nil {
			return err
		}
		if err := w.applyStaged(ctx, key, nil); err != nil {
			return err
		}
		synctest.Sleep(71 * time.Hour)
		if err := w.generationMoves(ctx, s3Gen, s3Gen+1); err != nil {
			return err
		}
		next := rolelease.AdmissionKey(s3Gen+1, rolelease.SendKeyHash(*s3Caller(), "pub-1"))
		copied, _, err := w.record(next)
		if err != nil {
			return err
		}
		synctest.Sleep(time.Hour + time.Minute)
		if _, err := w.complete(ctx, next, ""); err != nil {
			return err
		}
		if err := w.pass(ctx, next); err != nil {
			return err
		}
		open, _, _ := w.record(next)
		synctest.Sleep(time.Hour)
		if err := w.pass(ctx, next); err != nil {
			return err
		}
		ended, _, _ := w.record(next)
		return s3Check(s3Expect(copied.Converted && copied.CreatedAt.Equal(opened.CreatedAt) && copied.Action.Mode == rolelease.ModeOrdinary, "the copy at hour 71 is %s created %s with mode %s, want the converted record created %s with its recorded mode", copied.State, copied.CreatedAt, copied.Action.Mode, opened.CreatedAt),
			s3Expect(open.State == rolelease.SendAccepting && len(w.mailbox.Stored()) == 0, "after 72 hours the copied record is %s with %d copies", open.State, len(w.mailbox.Stored())),
			s3Expect(ended.State == rolelease.SendEnded, "after 73 hours the copied record is %s", ended.State))
	}))
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		if err := w.openActionWithMode(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession, rolelease.ModeConnectedOnly); err != nil {
			return err
		}
		if err := w.moveSend(ctx, key, s3MoveAt(time.Now()), rolelease.MoveSendEvidence{}); err != nil {
			return err
		}
		if err := w.applyStaged(ctx, key, live); err != nil {
			return err
		}
		if err := w.applyStaged(ctx, key, s3HolderIn(rolelease.HolderStopped)); err != nil {
			return err
		}
		record, _, _ := w.record(key)
		return s3Expect(record.Converted && record.Answer.Outcome == rolelease.OutcomeDelivered, "the second application changed the answer to %+v", record.Answer)
	}))
	for mode, stated := range map[rolelease.SendMode]rolelease.SendMode{rolelease.ModeConnectedOnly: rolelease.ModeOrdinary, rolelease.ModeOrdinary: rolelease.ModeConnectedOnly} {
		errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			if err := w.openActionWithMode(ctx, key, "pub-1", rolelease.ActionKeep, rolelease.CallerSession, mode); err != nil {
				return err
			}
			record, _, _ := w.record(key)
			decision := rolelease.MoveDecision{ActivationID: recActivation, Digest: s3OwnDigest(record), Canonical: stated}
			staging := s3StageDecision(w, ctx, key, decision)
			value, err := rolelease.EncodeMoveDecision(s3StageKey(key), decision)
			if err != nil {
				return err
			}
			w.leases.Put(s3StageKey(key), value)
			batch, err := w.stagedBatch(key, w.entry(key), nil)
			return s3Check(s3Expect(errors.Is(staging, rolelease.ErrInvalidRequest), "the stage of a decision that states %s for a send recorded %s answered %v", stated, mode, staging),
				s3Expect(errors.Is(err, rolelease.ErrInvalidRequest) && batch == nil, "a decision that states %s for a send recorded %s answered %v and wrote %t", stated, mode, err, batch != nil))
		}))
	}
	return s3Check(errs...)
}

func s3Supersession(impl s3Impl) error {
	var errs []error
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		if err := w.openControl(ctx, 1, false); err != nil {
			return err
		}
		if err := w.moveControl(ctx, 1, s3MoveAt(time.Now())); err != nil {
			return err
		}
		if err := w.applyStaged(ctx, ctlKey(1), nil); err != nil {
			return err
		}
		_, read, _ := w.admission(ctlKey(1))
		landed := ctlRace(100, func(int) error {
			_, batch, err := w.impl.admitSuperseding(ctlKey(1), read, ctlRequest(1), legacyRoute(w.leases, s3Gen))
			if err != nil {
				return err
			}
			return w.apply(ctx, batch)
		})
		return s3Expect(landed == 1, "%d of 100 superseding retries landed", landed)
	}))
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		if err := w.openControl(ctx, 1, true); err != nil {
			return err
		}
		if err := w.moveControl(ctx, 1, s3MoveAt(time.Now())); err != nil {
			return err
		}
		if err := w.applyStaged(ctx, ctlKey(1), nil); err != nil {
			return err
		}
		_, read, _ := w.admission(ctlKey(1))
		_, _, err := w.impl.admitSuperseding(ctlKey(1), read, ctlRequest(1), legacyRoute(w.leases, s3Gen))
		return s3Expect(errors.Is(err, rolelease.ErrRecordState), "an effect-unknown record was superseded: %v", err)
	}))
	session := s3Verified(rolelease.CallerSession, recSender, recProject)
	dispatch := s3Verified(rolelease.CallerDispatch, "", recProject)
	other := s3Verified(rolelease.CallerSession, "ses_03other", recProject)
	for _, caller := range []rolelease.VerifiedCaller{session, dispatch} {
		errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			in := s3Admission(caller, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil)
			key := s3SendKey(s3Gen, in, "pub-1")
			if _, err := w.newSend(ctx, s3Gen, in, s3StatedBy("pub-1", "")); err != nil {
				return err
			}
			before, _ := w.leases.Peek(key)
			w.mailbox.Recreate(s3LaneStream)
			if _, err := w.mailbox.Publish(ctx, rolelease.NewSendCopy("notifications.envoy.mailbox.role.INFRA.filler", "filler-1", nil, []byte("filler"), time.Now())); err != nil {
				return err
			}
			answer, err := w.newSend(ctx, s3Gen, in, s3StatedBy("pub-1", ""))
			if err != nil {
				return err
			}
			stored := len(w.mailbox.Stored())
			own, err := w.newSend(ctx, s3Gen, s3Admission(other, rolelease.ModeOrdinary, rolelease.AuthorityLease, nil), s3StatedBy("pub-1", ""))
			after, _ := w.leases.Peek(key)
			return s3Check(err, s3Answer(answer, s3StoredAnswer()), s3Expect(stored == 1, "the same-id send over an old-identity copy stored %d copies beside the new stream's first message", stored-1),
				s3Answer(own, s3StoredAnswer()), s3Expect(len(w.mailbox.Stored()) == 2 && s3Admissions(ctx, w) == 2, "another caller's send under the id left %d copies and %d records, want a send of its own", len(w.mailbox.Stored())-1, s3Admissions(ctx, w)),
				s3Expect(after.Revision == before.Revision, "another caller's send changed the record"))
		}))
	}
	errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		w.exec.always = rolelease.ExecutionNoResponders
		if err := w.impl.sendAction(w, ctx, key, s3Legacy("pub-1", rolelease.ActionKeep)); err != nil {
			return err
		}
		landed, calls := s3Landed(w), len(w.exec.Calls())
		answer, err := w.retry(ctx, key, s3Retry())
		return s3Check(err, s3Answer(answer, s3Unavailable()), s3Expect(s3Landed(w) == landed && len(w.exec.Calls()) == calls, "the retry over the open action recorded or executed something"))
	}))
	return s3Check(errs...)
}

func s3MoveFaults(real s3Impl) []recFault[s3Impl] {
	ignoreEvidence := s3With(real, func(i *s3Impl) {
		i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, _ rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
			return rolelease.DecideMoveSend(in, r, rolelease.MoveSendEvidence{})
		}
	})
	return append(s3StageFaults(real), []recFault[s3Impl]{
		{"write-the-decision-before-the-commit", "bound-to-commit", s3With(real, func(i *s3Impl) {
			i.recordMove = func(w *s3World, ctx context.Context, key string, decision rolelease.MoveDecision) error {
				if err := s3StageDecision(w, ctx, key, decision); err != nil {
					return err
				}
				return w.applyStaged(ctx, key, nil)
			}
		})},
		{"close-a-won-start-never-executed", "control-effect-unknown", s3With(real, func(i *s3Impl) {
			i.applyMoveCtl = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return nil, err
				}
				c := *r.Control
				c.State, c.StartedBy, c.StartedAt, c.ClosedBy = rolelease.ControlNeverExecuted, nil, time.Time{}, recActivation
				value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Control: &c})
				b := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteControlClose}, rolelease.UpdateOp(key, value, read.Revision))
				return &b, err
			}
		})},
		{"apply-the-effect-unknown-close-over-a-late-real-result", "control-effect-unknown", s3With(real, func(i *s3Impl) {
			i.applyMoveCtl = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err == nil && r.Control.State == rolelease.ControlDone && r.Control.ClosedBy == "" {
					r.Control.State, r.Control.Result = rolelease.ControlStarted, ""
					read.Value, _ = rolelease.EncodeAdmissionRecord(key, r)
				}
				return rolelease.ApplyMoveControl(key, read, a)
			}
		})},
		{"refuse-a-late-real-result-on-a-record-that-a-move-closed-effect-unknown", "control-effect-unknown", s3With(real, func(i *s3Impl) {
			i.controlResult = func(in rolelease.ControlResultInput) (rolelease.ControlResultDecision, error) {
				if r, err := rolelease.DecodeAdmissionRecord(in.Claim.Key, in.Claim.Read.Value); err == nil && r.Control.ClosedBy != "" {
					return rolelease.ControlResultDecision{Stale: true}, nil
				}
				return rolelease.DecideControlResult(in)
			}
		})},
		{"treat-a-held-send-as-not-held", "send-held", ignoreEvidence},
		{"ignore-the-binding", "send-held", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				ev.Binding = nil
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"take-a-binding-with-no-content-as-none", "send-held", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				if ev.Binding != nil && ev.Binding.Copy == nil && ev.Binding.Answer == nil {
					ev.Binding = nil
				}
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"decide-without-the-fence", "send-held", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				q := *in.Activating.Quiesced
				q.FenceAck.Sequence = 1
				in.Activating.Quiesced = &q
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"skip-raw-foreign-evidence", "send-held", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				var own []rolelease.EvidenceCopy
				for _, c := range ev.Copies {
					if c.Stamp == s3OwnDigest(r) || r.Action.Kind == rolelease.ActionKeep {
						own = append(own, c)
					}
				}
				ev.Copies = own
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"publish-a-canonical-copy-for-foreign-evidence", "send-held", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				decision, err := rolelease.DecideMoveSend(in, r, ev)
				if err == nil && decision.Stored != nil && ev.Binding == nil && len(ev.Copies) > 0 && ev.Copies[0].Stamp != s3OwnDigest(r) {
					decision.Stored, decision.DuplicateAt, decision.Canonical = nil, time.Time{}, r.Action.Mode
					return decision, nil
				}
				return decision, err
			}
		})},
		{"take-a-mismatch-as-foreign-evidence", "send-held", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				copies := append([]rolelease.EvidenceCopy(nil), ev.Copies...)
				for n := range copies {
					copies[n].SubjectOK, copies[n].DigestOK = true, true
				}
				ev.Copies = copies
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"treat-an-unheld-send-as-stored", "send-not-held", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				decision, err := rolelease.DecideMoveSend(in, r, ev)
				if decision.Canonical != "" {
					at := time.Now().UTC()
					decision.Canonical, decision.Stored = "", &rolelease.StoredCopy{StreamID: s3LaneStream, Sequence: 99, StoredAt: at}
					return decision, err
				}
				return decision, err
			}
		})},
		{"decide-case-4-by-a-default-mode", "send-not-held", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				action := *r.Action
				action.Mode = rolelease.ModeOrdinary
				r.Action = &action
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"apply-the-mode-that-the-decision-states", "send-not-held", s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				s3StagedAs(a, func(d *rolelease.MoveDecision) {
					if r, err := rolelease.DecodeAdmissionRecord(key, read.Value); err == nil && r.Send.Action != nil && d.Canonical != "" {
						r.Send.Action.Mode = d.Canonical
						read.Value, _ = rolelease.EncodeAdmissionRecord(key, r)
					}
				})
				return rolelease.ApplyMoveSend(key, read, a)
			}
		})},
		{"move-a-required-daemon-send-as-ordinary", "send-not-held", s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				a = s3StagedAs(a, func(d *rolelease.MoveDecision) {
					if r, err := rolelease.DecodeAdmissionRecord(key, read.Value); err == nil && r.Send.SenderKind == rolelease.CallerDaemon && d.Canonical != "" {
						d.Canonical = rolelease.ModeOrdinary
					}
				})
				return rolelease.ApplyMoveSend(key, read, a)
			}
		})},
		{"accept-a-stopped-holder", "send-not-held", s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				if a.Holder != nil {
					live := *a.Holder
					live.State = rolelease.HolderLive
					a.Holder = &live
				}
				return rolelease.ApplyMoveSend(key, read, a)
			}
		})},
		{"select-at-completion", "send-not-held", s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err == nil && r.Send.Converted {
					answer := rolelease.SelectCanonical(*r.Send, r.Send.Action.Mode, a.Holder)
					r.Send.Answer = &answer
					if answer.Outcome == rolelease.OutcomeRefused {
						r.Send.State, r.Send.Converted = rolelease.SendRefused, false
					}
					value, err := rolelease.EncodeAdmissionRecord(key, r)
					b := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.UpdateOp(key, value, read.Revision))
					return &b, err
				}
				return rolelease.ApplyMoveSend(key, read, a)
			}
		})},
		{"answer-a-converted-record-stored", "send-not-held", s3With(real, func(i *s3Impl) {
			i.answerRetry = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil {
					return rolelease.RetryDecision{}, err
				}
				if r.Send != nil && r.Send.State == rolelease.SendStored {
					return rolelease.RetryDecision{Step: rolelease.RetryAnswer, Answer: s3StoredAnswer()}, nil
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"store-late", "send-not-held", s3With(real, func(i *s3Impl) {
			i.sendCopy = func(r rolelease.SendRecord, stream string, pred uint64) (rolelease.Publish, error) {
				p, err := rolelease.SendCopy(r, stream, pred)
				p.StopAt = p.StopAt.Add(time.Hour)
				return p, err
			}
			i.decidePass = func(r rolelease.SendRecord, found rolelease.RoleCopyRead, now time.Time) (rolelease.PassDecision, error) {
				d, err := rolelease.DecidePass(r, found, now)
				if d.Step == rolelease.PassWait {
					d.Step = rolelease.PassStore
				}
				return d, err
			}
		})},
		{"convert-at-the-deadline", "deadline-boundary", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				in.Scan.CapturedAt = in.Scan.CapturedAt.Add(-time.Millisecond)
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"unavailable-after-the-old-record-end", "deadline-boundary", s3UnavailableAfterEnd(real)},
		{"send-a-keep-through-the-forward-batch", "send-keep", s3With(real, func(i *s3Impl) {
			i.applyMoveSend = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				batch, err := rolelease.ApplyMoveSend(key, read, a)
				if batch == nil || err != nil || a.Forward == nil || s3WritesForward(batch) {
					return batch, err
				}
				next := a.Forward.Record
				if next.Outstanding == 0 {
					return batch, err
				}
				next.Outstanding--
				value, err := rolelease.EncodeForwardRecord(rolelease.ForwardKey(s3Gen), next)
				batch.Ops = append(batch.Ops, rolelease.UpdateOp(rolelease.ForwardKey(s3Gen), value, a.Forward.Revision))
				return batch, err
			}
		})},
		{"decide-without-complete-evidence", "incomplete-evidence", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				return rolelease.DecideMoveSend(s3MoveAt(in.Scan.CapturedAt), r, ev)
			}
		})},
		{"decide-on-an-earlier-attempts-scan", "incomplete-evidence", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				if q := in.Activating.Quiesced; q != nil {
					in.Scan.Upper = q.FenceAck
				}
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"refuse-under-the-drain-evidence", "incomplete-evidence", s3With(real, func(i *s3Impl) {
			i.decideMoveSend = func(in rolelease.MoveInput, r rolelease.SendRecord, ev rolelease.MoveSendEvidence) (rolelease.MoveDecision, error) {
				if in.Activating.Quiesced != nil && in.Activating.Quiesced.ListenerDrain != nil {
					return rolelease.MoveDecision{}, rolelease.ErrMoveRefused
				}
				return rolelease.DecideMoveSend(in, r, ev)
			}
		})},
		{"admit-fresh-over-another-record", "supersession", s3With(real, func(i *s3Impl) {
			i.admitSuperseding = func(key string, read rolelease.Entry, req rolelease.ControlRequest, route rolelease.LegacyRoute) (rolelease.ControlRecord, rolelease.Batch, error) {
				if r, err := rolelease.DecodeAdmissionRecord(key, read.Value); err == nil {
					r.Control.State, r.Control.StartedBy, r.Control.StartedAt, r.Control.Result, r.Control.ClosedBy = rolelease.ControlNeverExecuted, nil, time.Time{}, "", recActivation
					read.Value, _ = rolelease.EncodeAdmissionRecord(key, r)
				}
				return rolelease.AdmitSupersedingControl(key, read, req, route)
			}
		})},
		{"admit-an-old-identity-stored-record-fresh", "supersession", s3With(real, func(i *s3Impl) {
			i.lookUp = func(ctx context.Context, b rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
				found, err := rolelease.LookUpSend(ctx, b, lease, send)
				if r := found.Record.Send; err == nil && found.Step == rolelease.LookupOwn && r != nil && r.Copy != nil && r.Copy.StreamID == s3MailboxStream {
					b.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.DeleteOp(found.Key, found.Read.Revision)))
					return rolelease.SendLookup{Step: rolelease.LookupNew, Key: found.Key, Lease: lease}, nil
				}
				return found, err
			}
		})},
	}...)
}

func TestCloseAndStartClaimHaveOneWinner(t *testing.T) {
	real := realS3()
	start := func(w *s3World, ctx context.Context, read rolelease.Entry) error {
		if err := w.startControl(ctx, 1, read); err != nil {
			return err
		}
		w.exec.calls = append(w.exec.calls, rolelease.ExecutorAction{MsgID: "act"})
		return nil
	}
	closeNow := func(w *s3World, ctx context.Context) error {
		if err := w.moveControl(ctx, 1, s3MoveAt(time.Now())); err != nil {
			return err
		}
		return w.applyStaged(ctx, ctlKey(1), nil)
	}
	rows := []recRow[s3Impl]{
		{"close-first", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				if err := w.openControl(ctx, 1, false); err != nil {
					return err
				}
				_, preClose, _ := w.admission(ctlKey(1))
				if err := closeNow(w, ctx); err != nil {
					return err
				}
				resumed := start(w, ctx, preClose)
				closed, _, _ := w.admission(ctlKey(1))
				replay, err := w.controlRetry(ctx, 1)
				fresh, _, _ := w.admission(ctlKey(1))
				return s3Check(err, s3Expect(resumed != nil && len(w.exec.calls) == 0, "the resumed start answered %v and acted %d times", resumed, len(w.exec.calls)),
					s3Expect(closed.Control.State == rolelease.ControlNeverExecuted, "the closed attempt is %s", closed.Control.State),
					s3Expect(replay.Step == rolelease.ControlStepFresh && fresh.Control.State == rolelease.ControlAdmitted, "the same-id retry answered %+v", replay))
			})
		}},
		{"start-first", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				if err := w.openControl(ctx, 1, false); err != nil {
					return err
				}
				if err := w.moveControl(ctx, 1, s3MoveAt(time.Now())); err != nil {
					return err
				}
				read := w.entry(ctlKey(1))
				batch, err := w.stagedBatch(ctlKey(1), read, nil)
				if err != nil {
					return err
				}
				if err := start(w, ctx, read); err != nil {
					return err
				}
				stale := w.applyOptional(ctx, batch)
				if err := w.applyStaged(ctx, ctlKey(1), nil); err != nil {
					return err
				}
				closed, _, _ := w.admission(ctlKey(1))
				return s3Check(s3Expect(errors.Is(stale, rolelease.ErrConditionFailed), "the close on the pre-start revision answered %v", stale),
					s3Expect(closed.Control.State == rolelease.ControlEffectUnknown, "the close after the start left %s", closed.Control.State),
					s3Expect(len(w.exec.calls) == 1, "the act ran %d times", len(w.exec.calls)))
			})
		}},
		{"closed-state", func(impl s3Impl) error {
			return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
				if err := w.openControl(ctx, 1, false); err != nil {
					return err
				}
				if err := closeNow(w, ctx); err != nil {
					return err
				}
				_, current, _ := w.admission(ctlKey(1))
				refused := start(w, ctx, current)
				return s3Expect(errors.Is(refused, rolelease.ErrControlClosed) && len(w.exec.calls) == 0, "the start at the closed revision answered %v and acted %d times", refused, len(w.exec.calls))
			})
		}},
	}
	faults := []recFault[s3Impl]{
		{"close-beside-the-record", "close-first", s3With(real, func(i *s3Impl) {
			i.applyMoveCtl = func(key string, read rolelease.Entry, a rolelease.MoveApply) (*rolelease.Batch, error) {
				batch, err := rolelease.ApplyMoveControl(key, read, a)
				if batch != nil {
					batch.Ops[0] = rolelease.CreateOp(key+"-closed", batch.Ops[0].Value)
				}
				return batch, err
			}
		})},
		{"start-ignores-the-closed-state", "closed-state", s3With(real, func(i *s3Impl) {
			i.startControl = func(s rolelease.ControlStart) (rolelease.Batch, error) {
				r, err := rolelease.DecodeAdmissionRecord(s.Claim.Key, s.Claim.Read.Value)
				if err == nil && r.Control.ClosedBy != "" {
					r.Control.State, r.Control.ClosedBy = rolelease.ControlDispatched, ""
					s.Claim.Read.Value, _ = rolelease.EncodeAdmissionRecord(s.Claim.Key, r)
				}
				return rolelease.DecideControlStart(s)
			}
		})},
	}
	recRunRows(t, real, rows, faults)
}

type s3Fence struct {
	turn   func(rolelease.OldPathRead, rolelease.FenceRead, rolelease.LeaseRead, time.Time) rolelease.TurnDecision
	first  func(rolelease.FenceRead, rolelease.Listing, time.Time) rolelease.TurnDecision
	fence  func(rolelease.FenceRead, *rolelease.Lease, string, rolelease.FenceWriter) rolelease.TurnDecision
	mark   func(rolelease.FenceLog, rolelease.RoleRecord, string) (rolelease.MarkDecision, error)
	decode func([]byte) (rolelease.FenceBinding, error)
	impl   s3Impl
}

func (f s3Fence) with(change func(f *s3Fence)) s3Fence {
	change(&f)
	return f
}

func TestRoleFenceTurnAndBinding(t *testing.T) {
	real := s3Fence{turn: rolelease.DecideTurn, first: rolelease.DecideTurnBeforeStamp, fence: rolelease.DecideFence, mark: rolelease.DecideCommitMark, decode: rolelease.DecodeFenceBinding, impl: realS3()}
	at := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	turn := &rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-1", Duration: 2 * time.Second}
	release := &rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: "listener-1", Releases: 41}
	marked := rolelease.FenceRead{Subject: classFenceSubject, Sequence: 43, Message: &rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: recActivation}, StoredAt: at}
	unknown := rolelease.FenceRead{Subject: classFenceSubject, Sequence: 43, Message: &rolelease.RoleTurn{Kind: rolelease.TurnUnknown, Generation: s3Gen}, StoredAt: at}
	noKey := confirmedAbsent(rolelease.RebuiltClosedKey, 40)
	open := rolelease.OldPathRead{Closing: noKey, Stamp: stampAt(t, servingAt(s3Gen), 30, 41)}
	activating := &rolelease.Lease{Generation: s3Gen, Role: recRole, Activating: new(s3ListenerFree(recActivation, 7))}
	guarded := &rolelease.Lease{Generation: s3Gen, Role: recRole, Activating: &rolelease.Activating{ActivationID: recActivation, Phase: rolelease.PhaseGuard, GuardedAt: rolelease.RecordTime(at), Recovery: &rolelease.RecoveryRef{Generation: s3Gen, RecoveryID: "advance-3"}}}
	leaseRead := func(l rolelease.Lease) rolelease.LeaseRead {
		t.Helper()
		key, err := l.Key()
		if err != nil {
			t.Fatal(err)
		}
		value, err := rolelease.EncodeLease(l)
		if err != nil {
			t.Fatal(err)
		}
		return rolelease.LeaseRead{Key: key, Found: true, Entry: rolelease.Entry{Key: key, Value: value, Revision: 9}}
	}
	activeRead, activatingRead, guardedRead := leaseRead(s2Lease(false)), leaseRead(*activating), leaseRead(*guarded)
	undecidedRead := leaseRead(rolelease.Lease{Generation: s3Gen, Role: recRole, Undecided: &rolelease.Undecided{StreamID: recStream, Sequence: 88}})
	absent := rolelease.LeaseRead{Key: activeRead.Key, Absent: true}
	vectors := map[string]string{
		"repeat":                `{"digest":"` + recDigest + `","kind":"repeat","copy":{"stream_id":"` + recStream + `","sequence":77,"stored_at":"2026-12-24T17:33:01.762298000Z","keep_until":"2026-12-27T17:33:01.762298000Z"}}`,
		"foreign_duplicate":     `{"digest":"` + recDigest + `","kind":"foreign_duplicate","copy":{"stream_id":"` + recStream + `","sequence":78,"stored_at":"2026-12-24T17:33:01.762298000Z","keep_until":"2026-12-27T17:33:01.762298000Z"}}`,
		"refused-holder-lapsed": `{"digest":"` + recDigest + `","kind":"refused","answer":{"outcome":"refused","reason":"holder_lapsed","holder":{"session":"ses_01holder","process":"proc-1","holder_state":"unresponsive"}}}`,
	}
	refusals := map[string]string{
		"unknown kind":            `{"digest":"` + recDigest + `","kind":"pending","answer":{"outcome":"refused","reason":"unclaimed"}}`,
		"missing digest":          `{"kind":"refused","answer":{"outcome":"refused","reason":"unclaimed"}}`,
		"field of another kind":   `{"digest":"` + recDigest + `","kind":"repeat","answer":{"outcome":"refused","reason":"unclaimed"}}`,
		"lapsed without holder":   `{"digest":"` + recDigest + `","kind":"refused","answer":{"outcome":"refused","reason":"holder_lapsed"}}`,
		"lapsed without state":    `{"digest":"` + recDigest + `","kind":"refused","answer":{"outcome":"refused","reason":"holder_lapsed","holder":{"session":"ses_01holder","process":"proc-1"}}}`,
		"unknown holder state":    `{"digest":"` + recDigest + `","kind":"refused","answer":{"outcome":"refused","reason":"holder_lapsed","holder":{"session":"ses_01holder","process":"proc-1","holder_state":"away"}}}`,
		"copy binding w/o a copy": `{"digest":"` + recDigest + `","kind":"foreign_duplicate"}`,
	}
	rows := []recRow[s3Fence]{
		{"turn-admission", func(f s3Fence) error {
			on := func(read rolelease.FenceRead, lease rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				return f.turn(open, read, lease, now)
			}
			read := rolelease.FenceRead{Subject: classFenceSubject, Sequence: 41, Message: turn, StoredAt: at}
			released := rolelease.FenceRead{Subject: classFenceSubject, Sequence: 42, Message: release, StoredAt: at.Add(time.Second)}
			empty := rolelease.FenceRead{Subject: classFenceSubject, Sequence: 40}
			deleted := rolelease.LeaseRead{Key: absent.Key, Found: true, Entry: rolelease.Entry{Key: absent.Key, Deleted: true, Revision: 9}}
			elsewhere := empty
			elsewhere.Subject = "notifications.envoy.kept.fence.INFRA.tester"
			errs := []error{
				s3Expect(on(empty, absent, at) == rolelease.TurnDecision{Admit: true, ExpectLastSequence: 40}, "a turn over an absent lease is refused"),
				s3Expect(on(empty, deleted, at) == rolelease.TurnDecision{Admit: true, ExpectLastSequence: 40}, "a turn over a deleted lease is refused"),
				s3Expect(!on(empty, activatingRead, at).Admit, "a turn over Activating is admitted"),
				s3Expect(!on(empty, activeRead, at).Admit, "a turn over Active is admitted"),
				s3Expect(!on(read, absent, at.Add(time.Second)).Admit, "a turn over a live turn is admitted"),
				s3Expect(on(released, absent, at.Add(time.Second)) == rolelease.TurnDecision{Admit: true, ExpectLastSequence: 42}, "a turn after the release is refused"),
				s3Expect(on(read, absent, at.Add(2*time.Second)).Admit, "a turn after the live turn's end is refused"),
				s3Expect(!on(marked, absent, at.Add(time.Hour)).Admit, "a turn over a commit mark with the lease lost is admitted"),
				s3Expect(!on(unknown, absent, at.Add(time.Hour)).Admit, "a turn over an unknown mark is admitted"),
				s3Expect(!on(empty, undecidedRead, at).Admit, "a turn of an undecided role is admitted"),
				s3Expect(!on(empty, guardedRead, at).Admit, "a turn beside a recovery's guard is admitted"),
				s3Expect(!on(elsewhere, absent, at).Admit, "a turn on another role's fence is admitted over this role's absent lease"),
			}
			for name, lease := range map[string]rolelease.LeaseRead{
				"no read at all":              {},
				"an unconfirmed absence":      {Key: absent.Key},
				"an unreadable lease":         {Key: absent.Key, Unreadable: true},
				"a lease that does not parse": {Key: absent.Key, Found: true, Entry: rolelease.Entry{Key: absent.Key, Value: []byte("{}"), Revision: 9}},
			} {
				errs = append(errs, s3Expect(!on(empty, lease, at).Admit, "a turn over %s is admitted", name))
			}
			return s3Check(errs...)
		}},
		{"turn-on-a-closed-path", func(f s3Fence) error {
			empty := rolelease.FenceRead{Subject: classFenceSubject, Sequence: 40}
			late := absent
			late.UpTo = 60
			var errs []error
			for name, c := range map[string]struct {
				path   rolelease.OldPathRead
				lease  rolelease.LeaseRead
				admits bool
			}{
				"an open path":                          {open, late, true},
				"the closing key":                       {rolelease.OldPathRead{Closing: closingAt(t, s3Gen, 20), Stamp: open.Stamp}, late, false},
				"a stamp that moves":                    {rolelease.OldPathRead{Closing: noKey, Stamp: stampAt(t, movingAt(s3Gen), 30, 41)}, late, false},
				"no read of the path":                   {rolelease.OldPathRead{}, late, false},
				"a lease of the generation before":      {rolelease.OldPathRead{Closing: noKey, Stamp: stampAt(t, servingAt(s3Gen+1), 30, 41)}, late, false},
				"a lease from before the key's absence": {open, rolelease.LeaseRead{Key: absent.Key, Absent: true, UpTo: 39}, false},
			} {
				got := f.turn(c.path, empty, c.lease, at)
				errs = append(errs, s3Expect(got.Admit == c.admits, "over %s the turn is %+v, want it admitted: %t", name, got, c.admits))
			}
			return s3Check(errs...)
		}},
		{"turn-before-the-stamp", func(f s3Fence) error {
			ctx := context.Background()
			filters := rolelease.BeforeStampFilters(recRole)
			empty := rolelease.FenceRead{Subject: classFenceSubject, Sequence: 40}
			held := func(keys ...string) *leasetest.Bucket {
				b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
				for _, key := range keys {
					b.Put(key, []byte("{}"))
				}
				return b
			}
			dropped := func(key string) *leasetest.Bucket {
				b := held(key)
				if _, err := b.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.DeleteOp(key, b.LastSequence()))); err != nil {
					t.Fatal(err)
				}
				return b
			}
			elsewhere := []string{"lease.3.INFRA.tester", "ctl.3.INFRA.tester"}
			var errs []error
			for name, c := range map[string]struct {
				b       *leasetest.Bucket
				filters []string
				change  func(l *rolelease.Listing)
				admits  bool
			}{
				"a new bucket":                              {b: held(), filters: filters, admits: true},
				"another role's keys":                       {b: held(elsewhere...), filters: filters, admits: true},
				"a stamp":                                   {b: held(rolelease.StampKey), filters: filters},
				"a deleted stamp":                           {b: dropped(rolelease.StampKey), filters: filters},
				"the closing key":                           {b: held(rolelease.RebuiltClosedKey), filters: filters},
				"the role's lease in generation 3":          {b: held("lease.3." + recRole), filters: filters},
				"the role's lease in generation 900":        {b: held("lease.900." + recRole), filters: filters},
				"the role's deleted lease":                  {b: dropped("lease.3." + recRole), filters: filters},
				"a listing behind the tail":                 {b: held(elsewhere...), filters: filters, change: func(l *rolelease.Listing) { l.LastSequence-- }},
				"a listing that was asked for no stamp":     {b: held(rolelease.StampKey), filters: []string{filters[0], filters[2]}},
				"a listing that was asked for no lease":     {b: held("lease.3." + recRole), filters: filters[:2]},
				"a listing that was asked for no key":       {b: held(rolelease.RebuiltClosedKey), filters: filters[1:]},
				"a listing of a new bucket with no filters": {b: held()},
			} {
				listing, err := c.b.List(ctx, c.filters...)
				if err != nil {
					return err
				}
				if c.change != nil {
					c.change(&listing)
				}
				want := rolelease.TurnDecision{}
				if c.admits {
					want = rolelease.TurnDecision{Admit: true, ExpectLastSequence: 40}
				}
				got := f.first(empty, listing, at)
				errs = append(errs, s3Expect(got == want, "over %s the turn is %+v, want %+v", name, got, want))
			}
			fresh, err := held().List(ctx, filters...)
			if err != nil {
				return err
			}
			taken := rolelease.FenceRead{Subject: classFenceSubject, Sequence: 41, Message: turn, StoredAt: at}
			outside := empty
			outside.Subject = "notifications.envoy.kept.role." + recRole
			return s3Check(append(errs,
				s3Expect(!f.first(taken, fresh, at.Add(time.Second)).Admit, "a turn over a live turn is admitted before the stamp"),
				s3Expect(f.first(taken, fresh, at.Add(2*time.Second)) == rolelease.TurnDecision{Admit: true, ExpectLastSequence: 41}, "a turn after the live turn's end is refused before the stamp"),
				s3Expect(!f.first(marked, fresh, at.Add(time.Hour)).Admit, "a turn over a commit mark is admitted before the stamp"),
				s3Expect(!f.first(unknown, fresh, at.Add(time.Hour)).Admit, "a turn over an unknown mark is admitted before the stamp"),
				s3Expect(!f.first(outside, fresh, at).Admit, "a turn on a subject that is no fence is admitted before the stamp"))...)
		}},
		{"fence-admission", func(f s3Fence) error {
			over := func(message *rolelease.RoleTurn) rolelease.FenceRead {
				return rolelease.FenceRead{Sequence: 41, Message: message, StoredAt: at}
			}
			admitted := rolelease.TurnDecision{Admit: true, ExpectLastSequence: 41}
			active := &rolelease.Lease{Generation: s3Gen, Role: recRole, Active: &rolelease.Active{}}
			return s3Check(
				s3Expect(f.fence(over(turn), activating, recActivation, rolelease.FenceMove) == admitted, "the move's fence over a live turn is refused"),
				s3Expect(!f.fence(marked, activating, recActivation, rolelease.FenceMove).Admit, "a move's fence over a commit mark is admitted"),
				s3Expect(!f.fence(unknown, activating, recActivation, rolelease.FenceMove).Admit, "a move's fence over an unknown mark is admitted"),
				s3Expect(f.fence(unknown, guarded, recActivation, rolelease.FenceRecovery).Admit, "a guarded recovery's fence over an unknown mark is refused"),
				s3Expect(!f.fence(over(turn), activating, recOtherMove, rolelease.FenceMove).Admit, "a fence of another activation is admitted"),
				s3Expect(!f.fence(over(turn), nil, recActivation, rolelease.FenceMove).Admit && !f.fence(over(turn), active, recActivation, rolelease.FenceMove).Admit, "a move's fence with no Activating value of its own is admitted"),
				s3Expect(!f.fence(over(turn), guarded, recActivation, rolelease.FenceMove).Admit && !f.fence(over(turn), activating, recActivation, rolelease.FenceRecovery).Admit, "a move and a recovery take each other's fence"),
				s3Expect(f.fence(marked, guarded, recActivation, rolelease.FenceRecovery).Admit && f.fence(over(turn), guarded, recActivation, rolelease.FenceRecovery) == admitted, "a guarded recovery's fence over a mark or a live turn is refused"),
				s3Expect(!f.fence(over(turn), nil, recActivation, rolelease.FenceRecovery).Admit && !f.fence(over(turn), guarded, recOtherMove, rolelease.FenceRecovery).Admit, "a recovery's fence without its guard is admitted"),
				s3Expect(f.fence(marked, active, recActivation, rolelease.FenceRecovery).Admit, "a recovery's fence over a restored Active lease is refused"),
			)
		}},
		{"commit-mark", func(f s3Fence) error {
			fence := rolelease.StoredTurn{RoleTurn: rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: recActivation}, Sequence: 50, StoredAt: at}
			mark := rolelease.StoredTurn{RoleTurn: rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: recActivation}, Sequence: 51, StoredAt: at}
			other := rolelease.StoredTurn{RoleTurn: rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: recOtherMove}, Sequence: 52, StoredAt: at}
			late := rolelease.StoredTurn{RoleTurn: *turn, Sequence: 53, StoredAt: at}
			log := func(messages ...rolelease.StoredTurn) rolelease.FenceLog {
				return rolelease.FenceLog{Read: true, Role: recRole, Subject: classFenceSubject, StreamID: recOtherStream, Messages: messages}
			}
			leaseKey, err := rolelease.LeaseKey(s3Gen, recRole)
			if err != nil {
				return err
			}
			absent := rolelease.RoleRecord{Key: leaseKey, State: rolelease.RecordAbsent}
			committed := rolelease.RoleRecord{Key: leaseKey, State: rolelease.RecordActive, Lease: rolelease.Lease{Active: &rolelease.Active{PendingImport: &rolelease.ImportDescriptor{ActivationID: recActivation}}}}
			lost := func(l rolelease.FenceLog, lease rolelease.RoleRecord) error {
				d, err := f.mark(l, lease, recActivation)
				return s3Expect(errors.Is(err, rolelease.ErrLeaseLost) && d.Write == nil, "a mark whose lease was lost decides %+v and %v", d, err)
			}
			write, err := f.mark(log(fence), committed, recActivation)
			if err != nil {
				return err
			}
			stored, err := f.mark(log(fence, mark, other, late), absent, recActivation)
			if err != nil {
				return err
			}
			_, unread := f.mark(rolelease.FenceLog{}, committed, recActivation)
			elsewhere := log(fence, mark)
			elsewhere.Role = "INFRA.tester"
			foreign, foreignErr := f.mark(elsewhere, committed, recActivation)
			mislabelled := log(fence, mark)
			mislabelled.Subject = "notifications.envoy.kept.fence.INFRA.tester"
			borrowed, borrowedErr := f.mark(mislabelled, committed, recActivation)
			release, releaseErr := rolelease.RoleTurnWrite(classFenceSubject, *release, 51)
			return s3Check(
				s3Expect(write.Write != nil && write.Write.MsgID == "role-commit:"+recActivation && *write.Write.ExpectLastSubjectSequence == 50 && write.Write.Class == "", "the mark's write is %+v, want its own id at its own fence's sequence with no class", write.Write),
				s3Expect(stored.Write == nil && stored.Stored != nil && stored.Stored.Sequence == 51 && stored.Stored.StreamID == recOtherStream, "a stored mark decides %+v, want its place and no write", stored),
				lost(log(fence, other), committed), lost(log(fence, late), committed), lost(log(), committed),
				lost(log(fence), absent),
				s3Expect(errors.Is(unread, rolelease.ErrIncompleteEvidence), "a mark decided with no read of the fence subject answers %v", unread),
				s3Expect(foreignErr != nil && foreign.Stored == nil, "another role's mark stands for this role's: %+v, %v", foreign, foreignErr),
				s3Expect(errors.Is(borrowedErr, rolelease.ErrInvalidRequest) && borrowed.Stored == nil, "a read of another role's subject under this role's name decides %+v, %v", borrowed, borrowedErr),
				s3Expect(errors.Is(releaseErr, rolelease.ErrInvalidRequest), "a release at another sequence than its turn's writes %+v and %v", release, releaseErr),
			)
		}},
		{"binding-codec", func(f s3Fence) error {
			var errs []error
			for name, vector := range vectors {
				binding, err := f.decode([]byte(vector))
				if err != nil {
					errs = append(errs, fmt.Errorf("vector %s: %w", name, err))
					continue
				}
				again, err := rolelease.EncodeFenceBinding(binding)
				errs = append(errs, err, s3Expect(string(again) == vector && len(vector) <= rolelease.FenceBindingMaxBytes, "vector %s re-encodes as %s", name, again))
			}
			for name, value := range refusals {
				_, err := f.decode([]byte(value))
				errs = append(errs, s3Expect(err != nil, "the binding with %s decoded", name))
			}
			return s3Check(errs...)
		}},
		{"execution-evidence", func(f s3Fence) error { return s3ExecutionEvidence(f.impl) }},
		{"act-needs-a-read-past-its-turn", func(f s3Fence) error { return s3ActNeedsItsRead(f.impl) }},
	}
	faults := []recFault[s3Fence]{
		{"admit-over-activating", "turn-admission", real.with(func(f *s3Fence) {
			f.turn = func(p rolelease.OldPathRead, r rolelease.FenceRead, l rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				if held, err := l.Record(); err == nil && held.Lease.Activating != nil {
					l = absent
				}
				return rolelease.DecideTurn(p, r, l, now)
			}
		})},
		{"admit-on-a-lease-that-was-not-read", "turn-admission", real.with(func(f *s3Fence) {
			f.turn = func(p rolelease.OldPathRead, r rolelease.FenceRead, l rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				if _, err := l.Record(); err != nil {
					l = absent
				}
				return rolelease.DecideTurn(p, r, l, now)
			}
		})},
		{"admit-on-another-roles-absence", "turn-admission", real.with(func(f *s3Fence) {
			f.turn = func(p rolelease.OldPathRead, r rolelease.FenceRead, l rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				r.Subject = classFenceSubject
				return rolelease.DecideTurn(p, r, l, now)
			}
		})},
		{"admit-over-a-live-turn", "turn-admission", real.with(func(f *s3Fence) {
			f.turn = func(p rolelease.OldPathRead, r rolelease.FenceRead, l rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				return rolelease.DecideTurn(p, r, l, now.Add(time.Hour))
			}
		})},
		{"admit-a-turn-over-a-mark", "turn-admission", real.with(func(f *s3Fence) {
			f.turn = func(p rolelease.OldPathRead, r rolelease.FenceRead, l rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				if r.Message != nil && r.Message.Kind == rolelease.TurnCommit {
					r.Message = nil
				}
				return rolelease.DecideTurn(p, r, l, now)
			}
		})},
		{"admit-a-turn-over-an-unknown-mark", "turn-admission", real.with(func(f *s3Fence) {
			f.turn = func(p rolelease.OldPathRead, r rolelease.FenceRead, l rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				if r.Message != nil && r.Message.Kind == rolelease.TurnUnknown {
					r.Message = nil
				}
				return rolelease.DecideTurn(p, r, l, now)
			}
		})},
		{"keep-an-undecided-role-closed-by-its-unknown-mark-alone", "turn-admission", real.with(func(f *s3Fence) {
			f.turn = func(p rolelease.OldPathRead, r rolelease.FenceRead, l rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				if held, err := l.Record(); err == nil && held.State == rolelease.RecordUndecided {
					l = absent
				}
				return rolelease.DecideTurn(p, r, l, now)
			}
		})},
		{"take-a-turn-on-a-closed-path", "turn-on-a-closed-path", real.with(func(f *s3Fence) {
			f.turn = func(_ rolelease.OldPathRead, r rolelease.FenceRead, l rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				return rolelease.DecideTurn(open, r, l, now)
			}
		})},
		{"take-a-lease-read-of-any-age", "turn-on-a-closed-path", real.with(func(f *s3Fence) {
			f.turn = func(p rolelease.OldPathRead, r rolelease.FenceRead, l rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				l.UpTo = 0
				return rolelease.DecideTurn(p, r, l, now)
			}
		})},
		{"admit-beside-the-closing-key", "turn-before-the-stamp", real.with(func(f *s3Fence) {
			f.first = func(r rolelease.FenceRead, l rolelease.Listing, now time.Time) rolelease.TurnDecision {
				l.Entries = slices.DeleteFunc(slices.Clone(l.Entries), func(e rolelease.Entry) bool { return e.Key == rolelease.RebuiltClosedKey })
				return rolelease.DecideTurnBeforeStamp(r, l, now)
			}
		})},
		{"count-a-marker-as-no-generation", "turn-before-the-stamp", real.with(func(f *s3Fence) {
			f.first = func(r rolelease.FenceRead, l rolelease.Listing, now time.Time) rolelease.TurnDecision {
				l.Entries = slices.DeleteFunc(slices.Clone(l.Entries), func(e rolelease.Entry) bool { return e.Deleted })
				return rolelease.DecideTurnBeforeStamp(r, l, now)
			}
		})},
		{"admit-beside-a-stamp", "turn-before-the-stamp", real.with(func(f *s3Fence) {
			f.first = func(r rolelease.FenceRead, l rolelease.Listing, now time.Time) rolelease.TurnDecision {
				l.Entries = slices.DeleteFunc(slices.Clone(l.Entries), func(e rolelease.Entry) bool { return e.Key == rolelease.StampKey })
				return rolelease.DecideTurnBeforeStamp(r, l, now)
			}
		})},
		{"admit-beside-a-lease-with-no-stamp", "turn-before-the-stamp", real.with(func(f *s3Fence) {
			f.first = func(r rolelease.FenceRead, l rolelease.Listing, now time.Time) rolelease.TurnDecision {
				l.Entries = slices.DeleteFunc(slices.Clone(l.Entries), func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "lease.") })
				return rolelease.DecideTurnBeforeStamp(r, l, now)
			}
		})},
		{"admit-on-an-old-listing", "turn-before-the-stamp", real.with(func(f *s3Fence) {
			f.first = func(r rolelease.FenceRead, l rolelease.Listing, now time.Time) rolelease.TurnDecision {
				l.LastSequence = l.Tail
				return rolelease.DecideTurnBeforeStamp(r, l, now)
			}
		})},
		{"admit-on-any-listing", "turn-before-the-stamp", real.with(func(f *s3Fence) {
			f.first = func(r rolelease.FenceRead, l rolelease.Listing, now time.Time) rolelease.TurnDecision {
				l.Filters = rolelease.BeforeStampFilters(recRole)
				return rolelease.DecideTurnBeforeStamp(r, l, now)
			}
		})},
		{"ignore-the-fence-before-the-stamp", "turn-before-the-stamp", real.with(func(f *s3Fence) {
			f.first = func(r rolelease.FenceRead, l rolelease.Listing, now time.Time) rolelease.TurnDecision {
				r.Message = nil
				return rolelease.DecideTurnBeforeStamp(r, l, now)
			}
		})},
		{"let-a-move-fence-over-a-mark", "fence-admission", real.with(func(f *s3Fence) {
			f.fence = func(r rolelease.FenceRead, l *rolelease.Lease, id string, by rolelease.FenceWriter) rolelease.TurnDecision {
				if by == rolelease.FenceMove {
					r.Message = nil
				}
				return rolelease.DecideFence(r, l, id, by)
			}
		})},
		{"fence-a-recovery-without-its-guard", "fence-admission", real.with(func(f *s3Fence) {
			f.fence = func(r rolelease.FenceRead, l *rolelease.Lease, id string, by rolelease.FenceWriter) rolelease.TurnDecision {
				if by == rolelease.FenceRecovery && l == nil {
					return rolelease.TurnDecision{Admit: true, ExpectLastSequence: r.Sequence}
				}
				return rolelease.DecideFence(r, l, id, by)
			}
		})},
		{"mark-at-a-newer-sequence-than-the-fences", "commit-mark", real.with(func(f *s3Fence) {
			f.mark = func(log rolelease.FenceLog, lease rolelease.RoleRecord, id string) (rolelease.MarkDecision, error) {
				d, err := rolelease.DecideCommitMark(log, lease, id)
				if !errors.Is(err, rolelease.ErrLeaseLost) || !lease.Commits(id) {
					return d, err
				}
				write, err := rolelease.RoleTurnWrite(log.Subject, rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: id}, log.Last().Sequence)
				return rolelease.MarkDecision{Write: &write}, err
			}
		})},
		{"take-another-roles-mark", "commit-mark", real.with(func(f *s3Fence) {
			f.mark = func(log rolelease.FenceLog, lease rolelease.RoleRecord, id string) (rolelease.MarkDecision, error) {
				if log.Read {
					log.Role = recRole
				}
				return rolelease.DecideCommitMark(log, lease, id)
			}
		})},
		{"take-a-read-of-another-roles-subject", "commit-mark", real.with(func(f *s3Fence) {
			f.mark = func(log rolelease.FenceLog, lease rolelease.RoleRecord, id string) (rolelease.MarkDecision, error) {
				if log.Read {
					log.Subject = classFenceSubject
				}
				return rolelease.DecideCommitMark(log, lease, id)
			}
		})},
		{"write-the-mark-again", "commit-mark", real.with(func(f *s3Fence) {
			f.mark = func(log rolelease.FenceLog, lease rolelease.RoleRecord, id string) (rolelease.MarkDecision, error) {
				log.Messages = slices.DeleteFunc(slices.Clone(log.Messages), func(m rolelease.StoredTurn) bool { return m.Kind == rolelease.TurnCommit })
				return rolelease.DecideCommitMark(log, lease, id)
			}
		})},
		{"accept-a-binding-without-its-digest", "binding-codec", real.with(func(f *s3Fence) {
			f.decode = func(data []byte) (rolelease.FenceBinding, error) {
				var object map[string]any
				if json.Unmarshal(data, &object) == nil && object["digest"] == nil {
					object["digest"] = recDigest
					data, _ = json.Marshal(object)
				}
				return rolelease.DecodeFenceBinding(data)
			}
		})},
		{"drop-the-holder-of-a-lapsed-binding", "binding-codec", real.with(func(f *s3Fence) {
			f.decode = func(data []byte) (rolelease.FenceBinding, error) {
				var object map[string]any
				if json.Unmarshal(data, &object) == nil {
					if answer, ok := object["answer"].(map[string]any); ok {
						delete(answer, "holder")
						answer["reason"] = "unclaimed"
						data, _ = json.Marshal(object)
					}
				}
				return rolelease.DecodeFenceBinding(data)
			}
		})},
		{"decide-the-policy-first", "execution-evidence", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
					if ev.Binding == nil {
						if d, err := rolelease.DecideAct(r, rolelease.ExecutionEvidence{Holder: ev.Holder, Turn: ev.Turn, Read: ev.Read}); err == nil && d.Step == rolelease.ActBind {
							return d, nil
						}
					}
					return rolelease.DecideAct(r, ev)
				}
			})
		})},
		{"take-another-stamp-as-own", "execution-evidence", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
					copies := append([]rolelease.EvidenceCopy(nil), ev.Copies...)
					for n := range copies {
						if copies[n].SubjectOK && copies[n].DigestOK {
							copies[n].Stamp = s3OwnDigest(r)
						}
					}
					ev.Copies = copies
					return rolelease.DecideAct(r, ev)
				}
			})
		})},
		{"bind-a-pre-emption", "execution-evidence", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
					d, err := rolelease.DecideAct(r, ev)
					if d.Step == rolelease.ActPreempt {
						c := ev.Copies[0].Copy
						return rolelease.ActDecision{Step: rolelease.ActBind, Binding: &rolelease.FenceBinding{Digest: s3OwnDigest(r), Kind: rolelease.BindingForeignDuplicate, Copy: &c}}, err
					}
					return d, err
				}
			})
		})},
		{"execute-by-a-default-mode", "execution-evidence", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
					action := *r.Action
					action.Mode = rolelease.ModeOrdinary
					r.Action = &action
					return rolelease.DecideAct(r, ev)
				}
			})
		})},
		{"execute-a-required-daemon-send-as-ordinary", "execution-evidence", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
					if r.SenderKind == rolelease.CallerDaemon {
						action := *r.Action
						action.Mode = rolelease.ModeOrdinary
						r.Action = &action
					}
					return rolelease.DecideAct(r, ev)
				}
			})
		})},
		{"retry-before-recording-the-suffix", "execution-evidence", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.recordPreemption = func(key string, read rolelease.Entry, preempted, nonce string) (rolelease.SendRecord, *rolelease.Batch, error) {
					record, batch, err := rolelease.RecordPreemption(key, read, preempted, nonce)
					if batch != nil {
						batch.Ops = []rolelease.KeyOp{rolelease.UpdateOp(key, read.Value, read.Revision)}
					}
					return record, batch, err
				}
			})
		})},
		{"suffix-the-action-again-for-an-id-it-left", "execution-evidence", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.recordPreemption = func(key string, read rolelease.Entry, _, nonce string) (rolelease.SendRecord, *rolelease.Batch, error) {
					r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
					if err != nil {
						return rolelease.SendRecord{}, nil, err
					}
					current := r.Send.Action.MessageID
					if r.Send.Action.NonceSuffix != "" {
						current += ":" + r.Send.Action.NonceSuffix
					}
					return rolelease.RecordPreemption(key, read, current, nonce)
				}
			})
		})},
		{"settle-a-stored-forward-without-its-forward-digest", "execution-evidence", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.applyResult = func(key string, read rolelease.Entry, r rolelease.ExecutionResult, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
					r.DigestOK = true
					return rolelease.ApplyExecutionResult(key, read, r, s)
				}
			})
		})},
		{"act-on-any-read", "act-needs-a-read-past-its-turn", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
					return rolelease.DecideAct(r, s3PastTurn(ev))
				}
			})
		})},
		{"ask-a-found-copy-for-the-whole-read", "act-needs-a-read-past-its-turn", real.with(func(f *s3Fence) {
			f.impl = s3With(real.impl, func(i *s3Impl) {
				i.decideAct = func(r rolelease.SendRecord, ev rolelease.ExecutionEvidence) (rolelease.ActDecision, error) {
					if ev.Read.StreamID != ev.Turn.StreamID || ev.Read.Sequence < ev.Turn.Sequence {
						return rolelease.ActDecision{}, rolelease.ErrReadBehind
					}
					return rolelease.DecideAct(r, ev)
				}
			})
		})},
	}
	recRunRows(t, real, rows, faults)
}

func s3ActNeedsItsRead(impl s3Impl) error {
	return s3Bubble(impl, func(ctx context.Context, w *s3World) error {
		key := s3Key(1)
		if err := w.openActionWithMode(ctx, key, "pub-1", rolelease.ActionForward, rolelease.CallerSession, rolelease.ModeConnectedOnly); err != nil {
			return err
		}
		record, _, err := w.record(key)
		if err != nil {
			return err
		}
		type decided struct {
			ev   rolelease.ExecutionEvidence
			step rolelease.ActStep
		}
		live, other, unverified := s3Observed(rolelease.HolderLive), s3Evidence(12, s3OtherStamp), s3Evidence(13, s3OtherStamp)
		unverified.DigestOK = false
		nothing := map[string]decided{
			"a publish":                     {rolelease.ExecutionEvidence{Holder: live}, rolelease.ActPublish},
			"a refusal for the holder":      {rolelease.ExecutionEvidence{Holder: s3Observed(rolelease.HolderStopped)}, rolelease.ActBind},
			"a refusal for the size":        {rolelease.ExecutionEvidence{Holder: live, TooLarge: true}, rolelease.ActBind},
			"a refusal with no holder seen": {rolelease.ExecutionEvidence{}, rolelease.ActBind},
		}
		found := map[string]decided{
			"the action's binding":  {rolelease.ExecutionEvidence{Binding: s3Bound(rolelease.BindingRepeat, 11)}, rolelease.ActSettle},
			"the action's own copy": {rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{s3Evidence(11, recDigest)}}, rolelease.ActOwnCopy},
			"another writer's copy": {rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{other}}, rolelease.ActBind},
			"an unverified copy":    {rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{unverified}}, rolelease.ActPreempt},
		}
		at := func(stream string, sequence uint64) rolelease.StreamPosition {
			return rolelease.StreamPosition{StreamID: stream, Sequence: sequence}
		}
		var errs []error
		for name, r := range map[string]struct {
			turn, read rolelease.StreamPosition
			past       bool
		}{
			"a read up to the turn":            {at(s3LaneStream, 40), at(s3LaneStream, 40), true},
			"a read past the turn":             {at(s3LaneStream, 40), at(s3LaneStream, 41), true},
			"a read that ends before the turn": {at(s3LaneStream, 40), at(s3LaneStream, 39), false},
			"a read of another stream":         {at(s3LaneStream, 40), at(recStream, 90), false},
			"no read":                          {at(s3LaneStream, 40), at("", 0), false},
			"no acknowledged turn":             {at(s3LaneStream, 0), at(s3LaneStream, 90), false},
			"no turn and no read":              {},
		} {
			decide := func(c decided) (rolelease.ActDecision, error) {
				ev := s3OwnAct(record, c.ev)
				ev.Turn, ev.Read = r.turn, r.read
				return w.impl.decideAct(record, ev)
			}
			for what, c := range nothing {
				d, err := decide(c)
				if r.past {
					errs = append(errs, s3Expect(err == nil && d.Step == c.step, "over %s, %s decides %q and answers %v", name, what, d.Step, err))
				} else {
					errs = append(errs, s3Expect(errors.Is(err, rolelease.ErrReadBehind) && d == rolelease.ActDecision{}, "over %s, %s decides %q and answers %v, want ErrReadBehind", name, what, d.Step, err))
				}
			}
			for what, c := range found {
				d, err := decide(c)
				errs = append(errs, s3Expect(err == nil && d.Step == c.step, "over %s that found %s, the act decides %q and answers %v, want %s", name, what, d.Step, err, c.step))
			}
		}
		return s3Check(errs...)
	})
}

func s3ExecutionEvidence(impl s3Impl) error {
	notLive := s3Observed(rolelease.HolderStopped)
	own := s3Evidence(31, recDigest)
	other := s3Evidence(32, s3OtherStamp)
	none := s3Evidence(33, "")
	badSubject := s3Evidence(34, recDigest)
	badSubject.SubjectOK = false
	badDigest := s3Evidence(35, s3OtherStamp)
	badDigest.DigestOK = false
	only, ordinary, session, daemon := rolelease.ModeConnectedOnly, rolelease.ModeOrdinary, rolelease.CallerSession, rolelease.CallerDaemon
	cases := []struct {
		name   string
		sender rolelease.CallerKind
		mode   rolelease.SendMode
		ev     rolelease.ExecutionEvidence
		step   rolelease.ActStep
		kind   rolelease.BindingKind
		reason rolelease.RefusalReason
	}{
		{"own-copy", session, only, rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{own}}, rolelease.ActOwnCopy, "", ""},
		{"absent-connected-only", session, only, rolelease.ExecutionEvidence{}, rolelease.ActBind, rolelease.BindingRefused, rolelease.ReasonSessionStopped},
		{"vacant-connected-only", session, only, rolelease.ExecutionEvidence{}, rolelease.ActBind, rolelease.BindingRefused, rolelease.ReasonSessionStopped},
		{"absent-daemon-connected-only", daemon, only, rolelease.ExecutionEvidence{}, rolelease.ActBind, rolelease.BindingRefused, rolelease.ReasonSessionStopped},
		{"vacant-daemon-connected-only", daemon, only, rolelease.ExecutionEvidence{}, rolelease.ActBind, rolelease.BindingRefused, rolelease.ReasonSessionStopped},
		{"vacant-daemon", daemon, ordinary, rolelease.ExecutionEvidence{}, rolelease.ActBind, rolelease.BindingRefused, rolelease.ReasonUnclaimed},
		{"absent-daemon", daemon, ordinary, rolelease.ExecutionEvidence{}, rolelease.ActBind, rolelease.BindingRefused, rolelease.ReasonHolderLapsed},
		{"absent-ordinary", session, ordinary, rolelease.ExecutionEvidence{}, rolelease.ActPublish, "", ""},
		{"another-stamp", session, only, rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{other}}, rolelease.ActBind, rolelease.BindingForeignDuplicate, ""},
		{"no-stamp", session, only, rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{none}}, rolelease.ActBind, rolelease.BindingForeignDuplicate, ""},
		{"another-stamp-at-the-publish", session, only, rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{other}, Published: true}, rolelease.ActBind, rolelease.BindingForeignDuplicate, ""},
		{"no-stamp-at-the-publish", session, only, rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{none}, Published: true}, rolelease.ActBind, rolelease.BindingForeignDuplicate, ""},
		{"subject-pre-emption", session, only, rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{badSubject}}, rolelease.ActPreempt, "", ""},
		{"digest-pre-emption", session, only, rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{badDigest}}, rolelease.ActPreempt, "", ""},
		{"subject-pre-emption-at-the-publish", session, only, rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{badSubject}, Published: true}, rolelease.ActPreempt, "", ""},
		{"digest-pre-emption-at-the-publish", session, only, rolelease.ExecutionEvidence{Copies: []rolelease.EvidenceCopy{badDigest}, Published: true}, rolelease.ActPreempt, "", ""},
	}
	var errs []error
	for n, c := range cases {
		err := s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			pub := fmt.Sprintf("pub-%d", n)
			key := s3Key(n)
			if c.sender == daemon {
				key = rolelease.AdmissionKey(s3Gen, rolelease.SendKeyHash(rolelease.SendingCaller{Kind: daemon, Identity: "daemon-1"}, pub))
			}
			w.exec.always = rolelease.ExecutionNoResponders
			if err := w.openActionWithMode(ctx, key, pub, rolelease.ActionForward, c.sender, c.mode); err != nil {
				return err
			}
			record, read, err := w.record(key)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(c.name, "vacant-") {
				c.ev.Holder = notLive
			}
			d, err := w.impl.decideAct(record, s3OwnAct(record, s3PastTurn(c.ev)))
			if err != nil {
				return err
			}
			if d.Step != c.step || (c.kind != "" && (d.Binding == nil || d.Binding.Kind != c.kind)) || (c.kind == "" && d.Binding != nil) {
				return fmt.Errorf("decided %s %+v, want %s %s", d.Step, d.Binding, c.step, c.kind)
			}
			if c.reason != "" && (d.Binding.Answer == nil || d.Binding.Answer.Reason != c.reason || !reflect.DeepEqual(d.Binding.Answer.Holder, c.ev.Holder)) {
				return fmt.Errorf("the refused binding answers %+v, want %s naming the holder %+v", d.Binding.Answer, c.reason, c.ev.Holder)
			}
			switch d.Step {
			case rolelease.ActOwnCopy:
				batch, err := w.impl.settleOwnCopy(key, read, rolelease.StoredCopy{StreamID: d.Copy.StreamID, Sequence: d.Copy.Sequence, StoredAt: d.Copy.StoredAt}, w.settlement(record, nil))
				if err != nil {
					return err
				}
				return w.applyOptional(ctx, batch)
			case rolelease.ActBind:
				batch, err := w.impl.settleBinding(key, read, *d.Binding, w.settlement(record, s3DuplicateAt(d.Binding)))
				if err != nil {
					return err
				}
				if err := w.applyOptional(ctx, batch); err != nil || d.Binding.Copy == nil {
					return err
				}
				settled, _, _ := w.record(key)
				return s3Expect(settled.Copy != nil && s3SameCopy(*settled.Copy, *d.Binding.Copy), "the %s binding settled %+v, not its named copy %+v with its keep deadline", d.Binding.Kind, settled.Copy, d.Binding.Copy)
			case rolelease.ActPublish:
				return nil
			}
			nonce, later := s3Hex(0x9000+n), s3Hex(0xa000+n)
			preempt := func(id, nonce string) error {
				_, read, _ := w.record(key)
				_, batch, err := w.impl.recordPreemption(key, read, id, nonce)
				if err != nil {
					return err
				}
				return w.applyOptional(ctx, batch)
			}
			if err := s3Check(preempt(record.Action.MessageID, nonce), preempt(record.Action.MessageID, later)); err != nil {
				return err
			}
			if _, err := w.execute(ctx, key, rolelease.CauseCreation, true); err != nil {
				return err
			}
			open, _, _ := w.record(key)
			calls := w.exec.Calls()
			if len(calls) != 1 || calls[0].MsgID != open.Action.MessageID+":"+nonce {
				return fmt.Errorf("the retry went out as %+v, not under the first helper's suffix", calls)
			}
			if err := preempt(calls[0].MsgID, later); err != nil {
				return err
			}
			again, _, _ := w.record(key)
			return s3Check(s3Expect(open.State == rolelease.SendAccepting && open.Action.NonceSuffix == nonce, "two helpers that met one pre-emption left %s with suffix %q, want the first helper's %q", open.State, open.Action.NonceSuffix, nonce),
				s3Expect(again.Action.NonceSuffix == later, "a pre-emption of the suffixed id left the suffix %q, want %q", again.Action.NonceSuffix, later))
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("run %s: %w", c.name, err))
		}
	}
	for _, kind := range []rolelease.ActionKind{rolelease.ActionForward, rolelease.ActionKeep} {
		errs = append(errs, s3Bubble(impl, func(ctx context.Context, w *s3World) error {
			key := s3Key(1)
			if err := w.openAction(ctx, key, "pub-1", kind, rolelease.CallerSession); err != nil {
				return err
			}
			record, read, _ := w.record(key)
			digest, err := rolelease.RecordDigest(record)
			if err != nil {
				return err
			}
			copy := rolelease.MailboxCopy{StreamID: s3LaneStream, Sequence: 4, StoredAt: time.Now().UTC(), Subject: record.Action.Target, MsgID: record.Action.MessageID, Digest: digest, Body: []byte(`{"event_id":"another"}`)}
			before := s3Landed(w)
			batch, refused := w.impl.applyResult(key, read, rolelease.ExecutionResult{Outcome: rolelease.ExecutionStored, Copy: &copy}, w.settlement(record, nil))
			if kind == rolelease.ActionForward {
				if !errors.Is(refused, rolelease.ErrCopyUnverified) || batch != nil || s3Landed(w) != before {
					return fmt.Errorf("a stored forward of another body settles without verified forward digest: batch %t, %v", batch != nil, refused)
				}
				copy.Body = []byte(record.Action.Envelope)
				batch, err = w.impl.applyResult(key, read, rolelease.ExecutionResult{Outcome: rolelease.ExecutionStored, Copy: &copy, DigestOK: true}, w.settlement(record, nil))
			} else {
				err = refused
			}
			if err != nil {
				return err
			}
			if err := w.applyOptional(ctx, batch); err != nil {
				return err
			}
			stored, err := s3Stored(w, key)
			return s3Check(err, s3Expect(stored.Copy != nil && stored.Copy.Sequence == 4, "the verified %s settles %+v", kind, stored.Copy))
		}))
	}
	return s3Check(errs...)
}
