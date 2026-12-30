package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	boundEvent    = "dispatch-42"
	boundPub      = "again-42"
	boundIssuedAt = 1766597581
	boundFields   = `{"event_id":"dispatch-42","source":"dispatch","source_event_id":"42","topic":"roles.INFRA.reviewer","dedupe_key":"dk-42","issued_at":1766597581,"payload_summary":"the summary","payload":"the payload","trace_id":"t-1"`
)

type boundImpl struct {
	rc      rcImpl
	admit   func(rolelease.CanonicalSend, rolelease.SendLookup, time.Time) (rolelease.RetryDecision, error)
	purge   purgeFunc
	release func(string, rolelease.Entry, rolelease.OwnerRead, time.Time) (rolelease.Batch, error)
	pair    func(read rolelease.GroupRead) rolelease.PairLookupAnswer
}

func boundReal() boundImpl {
	return boundImpl{rc: rcReal(), admit: rolelease.AdmitJoined, purge: plainPurge, release: rolelease.PurgeBoundRecord, pair: boundPair}
}

func (i boundImpl) with(change func(i *boundImpl)) boundImpl {
	change(&i)
	return i
}

type boundWorld struct {
	*rcWorld
	impl boundImpl
	m    s2Msg
}

func (i boundImpl) run(run func(ctx context.Context, w *boundWorld) error) error {
	return rcRun(i.rc, s2Lease(true), func(ctx context.Context, rc *rcWorld) error {
		w := &boundWorld{rcWorld: rc, impl: i}
		w.ids[importDedupe] = rolelease.ImportedKeyHash(importDedupe)
		if err := rcRestored(ctx, rc, func() error {
			_, err := nlPublish(ctx, w.old, rolelease.Publish{
				Subject: rcKeptLane, MsgID: "old-42", Headers: native.Headers{{Name: rcKindHeader, Value: string(rolelease.OccurrenceOriginal)}},
				Body: []byte(boundFields + `,"sender":{"session_id":"ses_02sender"}}`),
			})
			return err
		}); err != nil {
			return err
		}
		copies := w.eventCopies(boundEvent)
		if len(copies) != 1 {
			return fmt.Errorf("the import left %d copies of the message", len(copies))
		}
		w.m = s2Msg{key: w.ownerKey(), pub: importDedupe, project: recProject, seq: copies[0].Sequence, copy: copies[0]}
		return run(ctx, w)
	})
}

func (w *boundWorld) ownerKey() string { return rolelease.AdmissionKey(w.gen, w.ids[importDedupe]) }

func (w *boundWorld) boundKey(pub string) string {
	return rolelease.AdmissionKey(w.gen, rolelease.SendKeyHash(rcSending(rcDispatch()), pub))
}

func (w *boundWorld) groupKey() string {
	return rolelease.ImportGroupKey(w.gen, recRole, rolelease.ImportGroupID(recRole, rolelease.KeepAgainSource, boundEvent, "42"))
}

func (w *boundWorld) group() (rolelease.ImportGroup, error) {
	return rolelease.DecodeImportGroup(w.groupKey(), w.entry(w.groupKey()).Value)
}

func (w *boundWorld) held(key string) bool {
	entry, ok := w.leases.Peek(key)
	return ok && !entry.Deleted
}

func (w *boundWorld) lookUp(ctx context.Context, pub string) (rolelease.CanonicalSend, rolelease.SendLookup, error) {
	caller := rcSending(rcDispatch())
	send := rolelease.CanonicalSend{
		PublicationID: pub, OriginSubject: rcOriginOf(rcDispatch()), SenderKind: rolelease.CallerDispatch, Route: rolelease.RouteDirect, Caller: &caller,
		Role: recRole, Project: recProject, Envelope: []byte(boundFields + `}`), CreatedAt: time.Now().UTC(),
	}
	lease, err := rolelease.ReadRoleRecord(ctx, w.leases, w.gen, recRole)
	if err != nil {
		return send, rolelease.SendLookup{}, err
	}
	found, err := rolelease.LookUpSend(ctx, w.leases, lease, rolelease.SendIdentity{Sender: rolelease.VerifiedSender{Caller: rcDispatch()}, PublicationID: pub, At: time.Now()})
	if err != nil || found.Step != rolelease.LookupNew {
		return send, found, err
	}
	found, err = rolelease.JoinKeepAgain(ctx, w.leases, found, rolelease.KeepAgainSend{
		Caller: caller, Role: recRole, Source: rolelease.KeepAgainSource, EventID: boundEvent, SourceEventID: "42", IssuedAt: boundIssuedAt,
		Payload: "the payload", Summary: "the summary", DedupeKey: importDedupe,
	})
	if err == nil && found.Owner.OwedLoss() != nil {
		found.Owner.Notice = w.lossNotice(found.Owner.Key)
	}
	return send, found, err
}

// ask sends the keep-again message under pub as the runtime does: the join for a new id, and the
// answer from its record otherwise.
func (w *boundWorld) ask(ctx context.Context, pub string) (rolelease.RoleSendAnswer, error) {
	send, found, err := w.lookUp(ctx, pub)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	if found.Step != rolelease.LookupNew {
		return w.answerRecord(ctx, found.Key, []string{recProject})
	}
	d, err := w.impl.admit(send, found, time.Now())
	if err != nil || d.Step == rolelease.RetryAnswer {
		return d.Answer, err
	}
	if err := w.apply(ctx, d.Write); err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	return w.answerRecord(ctx, found.Key, []string{recProject})
}

func (w *boundWorld) asks(ctx context.Context, pub string, want rolelease.RoleSendAnswer) error {
	got, err := w.ask(ctx, pub)
	if err := errors.Join(err, s3Answer(got, want)); err != nil {
		return fmt.Errorf("the send %s: %w", pub, err)
	}
	return nil
}

func (w *boundWorld) asksAgain(ctx context.Context, want rolelease.RoleSendAnswer) error {
	got, err := rcNoWrite(w.rcWorld, "a same-id retry of the bound send", func() (rolelease.RoleSendAnswer, error) { return w.ask(ctx, boundPub) })
	return errors.Join(err, s3Answer(got, want))
}

func (w *boundWorld) told(when string, notices, markers, letters int) error {
	got, own := w.noticeCount(importDedupe), w.noticeCount(boundPub)
	marked := rcCount(w.roleCopies(), s2IsMarker)
	lettered := len(w.deadLetters(context.Background(), recProject))
	return s2Expect(got == notices && own == 0 && marked == markers && lettered == letters,
		"%s the message's sender got %d notices and the bound send %d, beside %d markers and %d dead letters; want %d, none, %d and %d", when, got, own, marked, lettered, notices, markers, letters)
}

func (w *boundWorld) once(ctx context.Context, when string) error {
	n, err := w.deliveries(ctx, boundEvent)
	return errors.Join(err, w.told(when, 0, 0, 0),
		s2Expect(n == 1 && len(w.eventCopies(boundEvent)) == 1, "%s the message has %d copies and %d deliveries, want one of each", when, len(w.eventCopies(boundEvent)), n))
}

func (w *boundWorld) finishOwner(ctx context.Context) error {
	w.m.key = w.ownerKey()
	if _, err := w.answerRecord(ctx, w.m.key, []string{recProject}); err != nil {
		return err
	}
	return errors.Join(w.receive(ctx, w.m), w.settle(ctx, importDedupe))
}

func (w *boundWorld) purgeOwner(ctx context.Context) (rolelease.Batch, error) {
	key := w.ownerKey()
	read := w.entry(key)
	group, err := rolelease.ReadTargetGroup(ctx, w.leases, w.read(), key, read)
	if err != nil {
		return rolelease.Batch{}, err
	}
	var index *rolelease.Entry
	if entry := w.entry(rolelease.IndexKey(w.gen, recRole, recProject, w.m.seq)); entry.Key != "" && !entry.Deleted {
		index = &entry
	}
	return w.impl.purge(key, read, index, group, w.read(), time.Now())
}

func (w *boundWorld) releaseBound(ctx context.Context) (rolelease.Batch, error) {
	key := w.boundKey(boundPub)
	owner, err := w.ownerOf(ctx, key, w.entry(key))
	if err != nil {
		return rolelease.Batch{}, err
	}
	return w.impl.release(key, w.entry(key), owner, time.Now())
}

func boundLost() rolelease.RoleSendAnswer {
	return rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonLost)}
}

func boundPlan(change func(key string, op *rolelease.KeyOp) bool) func(rolelease.CopyPlan, rolelease.RecoveryBasis, []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
	return func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
		out := rolelease.CopyPlan{Aborted: plan.Aborted}
		for _, batch := range plan.Batches {
			var ops []rolelease.KeyOp
			for _, op := range batch.Ops {
				if change(op.Key, &op) {
					ops = append(ops, op)
				}
			}
			if len(ops) > 0 {
				out.Batches = append(out.Batches, rolelease.NewBatch(batch.Bucket, batch.Kinds, ops...))
			}
		}
		return rolelease.ReconcileCopy(out, basis, copies)
	}
}

func boundDrops(drop func(r rolelease.SendRecord) bool) boundImpl {
	return boundReal().with(func(i *boundImpl) {
		i.rc.reconcile = boundPlan(func(key string, op *rolelease.KeyOp) bool {
			r, err := rolelease.DecodeAdmissionRecord(key, op.Value)
			return err != nil || r.Send == nil || !drop(*r.Send)
		})
	})
}

func TestAJoinedSendAnswersFromItsGroupsOwner(t *testing.T) {
	real := boundReal()
	rows := []recRow[boundImpl]{
		{"join-and-retry", func(impl boundImpl) error {
			return impl.run(func(ctx context.Context, w *boundWorld) error {
				index := rolelease.IndexKey(w.gen, recRole, recProject, w.m.seq)
				indexed, before := w.entry(index), w.entry(w.m.key)
				if err := w.asks(ctx, boundPub, s3StoredAnswer()); err != nil {
					return err
				}
				key := w.boundKey(boundPub)
				record, read, err := w.record(key)
				if err != nil {
					return err
				}
				group, err := w.group()
				if err != nil {
					return err
				}
				owner, _, err := w.record(w.m.key)
				if err != nil {
					return err
				}
				want, err := rolelease.DecodeAdmissionRecord(w.m.key, before.Value)
				if err != nil {
					return err
				}

				source, err := w.ownerOf(ctx, key, read)
				if err != nil {
					return err
				}
				d, err := rolelease.AnswerSendRetry(key, read, rolelease.SendRetry{Projects: []string{recProject}, Owner: source}, time.Now())
				_, noProject := rolelease.AnswerSendRetry(key, read, rolelease.SendRetry{Projects: []string{recProject}, Owner: rolelease.OwnerRead{Key: key, Send: &record}}, time.Now())
				hidden, hiddenErr := rolelease.AnswerSendRetry(key, read, rolelease.SendRetry{Projects: []string{s2Bravo}, Owner: source}, time.Now())
				return errors.Join(err, hiddenErr, w.asksAgain(ctx, s3StoredAnswer()), w.once(ctx, "after the join"),
					s2Expect(record.State == rolelease.SendBound && record.AnsweredAt.Equal(time.Now()) && reflect.DeepEqual(record.Binding, &rolelease.SendBinding{
						GroupID: rolelease.ImportGroupID(recRole, rolelease.KeepAgainSource, boundEvent, "42"), Owner: w.ids[importDedupe], Target: group.Target, Deadline: group.Deadline,
					}), "the join recorded %+v with the binding %+v", record, record.Binding),
					s2Expect(reflect.DeepEqual(owner, *want.Send), "the join changed the owner to %+v, want %+v", owner, *want.Send),
					s2Expect(w.entry(index).Revision == indexed.Revision, "the join wrote the owner's index key"),
					s2Expect(d.Copy != nil && d.Copy.Sequence == w.m.seq, "the bound answer names the copy %+v, want the one at %d", d.Copy, w.m.seq),
					s2Expect(errors.Is(noProject, rolelease.ErrInvalidRequest), "a retry took another record for the owner: %v", noProject),
					s2Expect(hidden.Copy == nil && hidden.Answer.Reason == string(rolelease.ReasonForbiddenCaller), "a caller that does not see the project got %+v at %+v", hidden.Answer, hidden.Copy))
			})
		}},
		{"loss", func(impl boundImpl) error {
			var errs []error
			for _, joined := range []bool{false, true} {
				if err := impl.run(func(ctx context.Context, w *boundWorld) error {
					if joined {
						if err := w.asks(ctx, boundPub, s3StoredAnswer()); err != nil {
							return err
						}
					}
					if err := errors.Join(rcForget(w.old, func(rolelease.MailboxCopy) bool { return true }), w.mailbox.Lose(w.m.seq), w.recover(ctx, true)); err != nil {
						return err
					}
					waits, err := rcNoWrite(w.rcWorld, "a send while the loss owes its notice", func() (rolelease.RoleSendAnswer, error) { return w.ask(ctx, boundPub) })
					if err := errors.Join(err, s3Answer(waits, s3Unavailable()), s2Expect(w.held(w.boundKey(boundPub)) == joined, "the send left a record %t", !joined)); err != nil {
						return err
					}
					if err := w.finish(ctx); err != nil {
						return err
					}
					return errors.Join(w.asks(ctx, boundPub, boundLost()), w.asksAgain(ctx, boundLost()), w.told("after the loss", 1, 1, 0))
				}); err != nil {
					errs = append(errs, fmt.Errorf("joined before the loss %t: %w", joined, err))
				}
			}
			return errors.Join(errs...)
		}},
		{"expiry-and-refusal", func(impl boundImpl) error {
			expired := impl.run(func(ctx context.Context, w *boundWorld) error {
				if err := w.asks(ctx, boundPub, s3StoredAnswer()); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow + time.Hour)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				again, err := w.expire(ctx, recProject)
				state := w.state(recProject)
				return errors.Join(err, w.finish(ctx), w.asksAgain(ctx, s3StoredAnswer()), w.told("after the expiry", 1, 1, 0),
					s2Expect(again.Write == nil && state.Pending == nil && state.Floor >= w.m.seq, "another expiry pass writes %t beside the slot %+v and the floor %d", again.Write != nil, state.Pending, state.Floor))
			})
			refused := impl.run(func(ctx context.Context, w *boundWorld) error {
				if err := w.asks(ctx, boundPub, s3StoredAnswer()); err != nil {
					return err
				}
				if _, err := w.refuse(ctx, w.req(w.m), true); err != nil {
					return err
				}
				return errors.Join(w.finish(ctx), w.asksAgain(ctx, s3StoredAnswer()), w.told("after the refusal", 1, 0, 1))
			})
			return errors.Join(expired, refused)
		}},
		{"purge-against-join", func(impl boundImpl) error {
			ready := func(ctx context.Context, w *boundWorld) (rolelease.Batch, *rolelease.Batch, error) {
				if err := w.finishOwner(ctx); err != nil {
					return rolelease.Batch{}, nil, err
				}
				synctest.Sleep(rolelease.AnswerWindow)
				purge, err := w.purgeOwner(ctx)
				if err != nil {
					return purge, nil, err
				}
				send, found, err := w.lookUp(ctx, boundPub)
				if err != nil {
					return purge, nil, err
				}
				d, err := w.impl.admit(send, found, time.Now())
				return purge, d.Write, err
			}
			purgeFirst := impl.run(func(ctx context.Context, w *boundWorld) error {
				purge, join, err := ready(ctx, w)
				if err != nil {
					return err
				}
				if err := w.apply(ctx, &purge); err != nil {
					return err
				}
				late := w.apply(ctx, join)
				return errors.Join(
					s2Expect(errors.Is(late, rolelease.ErrConditionFailed) && !w.held(w.boundKey(boundPub)), "a join on the purged owner lands with %v", late),
					w.asks(ctx, boundPub, s3StoredAnswer()), w.asksAgain(ctx, s3StoredAnswer()),
					s2Expect(!w.held(w.ownerKey()), "the join brought the purged owner back"))
			})
			joinFirst := impl.run(func(ctx context.Context, w *boundWorld) error {
				purge, join, err := ready(ctx, w)
				if err != nil {
					return err
				}
				if err := w.apply(ctx, join); err != nil {
					return err
				}
				late := w.apply(ctx, &purge)
				due, err := w.purgeOwner(ctx)
				if err := errors.Join(err, s2Expect(errors.Is(late, rolelease.ErrConditionFailed), "a purge decided before the join lands with %v", late)); err != nil {
					return err
				}
				if err := w.apply(ctx, &due); err != nil {
					return err
				}
				group, err := w.group()
				if err := errors.Join(err,
					s2Expect(group.Outcome.Final == rolelease.ImportSettled && !w.held(w.ownerKey()), "the owner's purge left the group with the outcome %+v", group.Outcome),
					w.asksAgain(ctx, s3StoredAnswer()), w.asks(ctx, "again-43", s3StoredAnswer())); err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow)
				release, err := w.releaseBound(ctx)
				return errors.Join(err, s2Expect(len(release.Ops) == 1 && release.Ops[0].Key == w.boundKey(boundPub), "the bound record's purge writes %+v, want its delete alone", release.Ops))
			})
			return errors.Join(purgeFirst, joinFirst)
		}},
		{"purge-of-the-bound-record", func(impl boundImpl) error {
			key := func(w *boundWorld) string { return w.boundKey(boundPub) }
			open := impl.run(func(ctx context.Context, w *boundWorld) error {
				if err := w.asks(ctx, boundPub, s3StoredAnswer()); err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow)
				_, unsettled := w.releaseBound(ctx)
				_, unread := w.impl.release(key(w), w.entry(key(w)), rolelease.OwnerRead{}, time.Now())
				_, plain := w.impl.purge(key(w), w.entry(key(w)), nil, nil, w.read(), time.Now())
				return errors.Join(
					s2Expect(errors.Is(unsettled, rolelease.ErrRecordState), "a purge beside an unsettled owner answers %v", unsettled),
					s2Expect(errors.Is(unread, rolelease.ErrRecordState), "a purge with no word on the owner answers %v", unread),
					s2Expect(errors.Is(plain, rolelease.ErrRecordState), "the ordinary purge of a bound record answers %v", plain))
			})
			settled := impl.run(func(ctx context.Context, w *boundWorld) error {
				if err := errors.Join(w.asks(ctx, boundPub, s3StoredAnswer()), w.finishOwner(ctx)); err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow - time.Nanosecond)
				if _, err := w.releaseBound(ctx); !errors.Is(err, rolelease.ErrRecordState) {
					return fmt.Errorf("a purge inside the answer window answers %v", err)
				}
				synctest.Sleep(time.Nanosecond)
				index := rolelease.IndexKey(w.gen, recRole, recProject, w.m.seq)
				owner, indexed := w.entry(w.ownerKey()), w.entry(index)
				batch, err := w.releaseBound(ctx)
				if err != nil {
					return fmt.Errorf("the purge beside a settled owner: %w", err)
				}
				return errors.Join(w.apply(ctx, &batch),
					s2Expect(!w.held(key(w)) && w.entry(w.ownerKey()).Revision == owner.Revision && w.entry(index).Revision == indexed.Revision, "the purge left the bound record %t, or wrote its owner or the owner's index key", w.held(key(w))))
			})
			return errors.Join(open, settled)
		}},
		{"owner-gone", func(impl boundImpl) error {
			return impl.run(func(ctx context.Context, w *boundWorld) error {
				if err := w.asks(ctx, boundPub, s3StoredAnswer()); err != nil {
					return err
				}
				gone := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteStageDisposal}, rolelease.DeleteOp(w.ownerKey(), w.entry(w.ownerKey()).Revision))
				if err := w.apply(ctx, &gone); err != nil {
					return err
				}
				fresh, err := rcNoWrite(w.rcWorld, "a join of a group whose owner is gone", func() (rolelease.RoleSendAnswer, error) { return w.ask(ctx, "again-43") })
				if err := errors.Join(err, s3Answer(fresh, s3Unavailable()), w.asksAgain(ctx, s3Unavailable())); err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow)
				lost, err := w.releaseBound(ctx)
				return errors.Join(w.asksAgain(ctx, s3Unavailable()),
					s2Expect(errors.Is(err, rolelease.ErrRecordState) && w.held(w.boundKey(boundPub)), "past its window, a bound record whose owner left no outcome is purged with %+v and %v", lost.Ops, err))
			})
		}},
		{"moves", func(impl boundImpl) error {
			var errs []error
			for name, settled := range map[string]bool{"an open owner": false, "a settled owner": true} {
				if err := impl.run(func(ctx context.Context, w *boundWorld) error {
					if settled {
						if err := w.finishOwner(ctx); err != nil {
							return err
						}
					}
					if err := w.asks(ctx, boundPub, s3StoredAnswer()); err != nil {
						return err
					}
					bound, _, err := w.record(w.boundKey(boundPub))
					if err != nil {
						return err
					}
					for _, lossy := range []bool{false, true} {
						if err := w.recover(ctx, lossy); err != nil {
							return err
						}
						carried, _, err := w.record(w.boundKey(boundPub))
						if err != nil {
							return err
						}
						n, err := w.deliveries(ctx, boundEvent)
						if err := errors.Join(err, w.asksAgain(ctx, s3StoredAnswer()), w.told("after the move", 0, 0, 0),
							s2Expect(reflect.DeepEqual(carried, bound) && w.held(w.ownerKey()) == !settled, "a move with a loss %t changed the bound record to %+v or holds its owner %t", lossy, carried, w.held(w.ownerKey())),
							s2Expect((n == 0) == settled, "after a move with a loss %t the message is delivered %d times", lossy, n)); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", name, err))
				}
			}
			return errors.Join(errs...)
		}},
		{"owner-left-behind", func(impl boundImpl) error {
			return impl.run(func(ctx context.Context, w *boundWorld) error {
				if err := w.finishOwner(ctx); err != nil {
					return err
				}
				if err := w.recover(ctx, false); err != nil {
					return err
				}
				synctest.Sleep(2 * rolelease.AnswerWindow)
				group, err := w.group()
				return errors.Join(err, w.asks(ctx, boundPub, s3StoredAnswer()), w.asksAgain(ctx, s3StoredAnswer()),
					s2Expect(group.Outcome.Final == rolelease.ImportSettled && !w.held(w.ownerKey()), "the move left the owner behind with the group's outcome %+v, and holds a record of it %t", group.Outcome, w.held(w.ownerKey())))
			})
		}},
		{"no-mail-of-its-own", func(impl boundImpl) error {
			return impl.run(func(ctx context.Context, w *boundWorld) error {
				if err := w.asks(ctx, boundPub, s3StoredAnswer()); err != nil {
					return err
				}
				for _, key := range []string{w.ownerKey(), rolelease.IndexKey(w.gen, recRole, recProject, w.m.seq)} {
					lost := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteStageDisposal}, rolelease.DeleteOp(key, w.entry(key).Revision))
					if err := w.apply(ctx, &lost); err != nil {
						return err
					}
				}
				if err := errors.Join(rcForget(w.old, func(rolelease.MailboxCopy) bool { return true }), w.recover(ctx, true)); err != nil {
					return err
				}
				return errors.Join(w.once(ctx, "after a recovery that found no record of the message"),
					s2Expect(w.held(w.ownerKey()), "the recovery rebuilt no record of the message, whose copy a bound record names"),
					w.asksAgain(ctx, s3StoredAnswer()))
			})
		}},
		{"needs-its-own-bound-lookup", func(impl boundImpl) error {
			return impl.run(func(ctx context.Context, w *boundWorld) error {
				send, found, err := w.lookUp(ctx, boundPub)
				if err != nil {
					return err
				}
				other := rolelease.ImportGroupKey(w.gen, recRole, rolelease.ImportGroupID(recRole, rolelease.KeepAgainSource, "dispatch-43", "43"))
				var errs []error
				for name, change := range map[string]func(s *rolelease.CanonicalSend, l *rolelease.SendLookup, join *rolelease.KeepAgainJoin){
					"no join": func(_ *rolelease.CanonicalSend, l *rolelease.SendLookup, _ *rolelease.KeepAgainJoin) { l.Join = nil },
					"a join of no group": func(_ *rolelease.CanonicalSend, _ *rolelease.SendLookup, j *rolelease.KeepAgainJoin) {
						j.Case = rolelease.JoinNoGroup
					},
					"a join that mismatched": func(_ *rolelease.CanonicalSend, _ *rolelease.SendLookup, j *rolelease.KeepAgainJoin) {
						j.Case = rolelease.JoinMismatch
					},
					"another event's group": func(_ *rolelease.CanonicalSend, _ *rolelease.SendLookup, j *rolelease.KeepAgainJoin) {
						j.Group = other
					},
					"a record of its own": func(_ *rolelease.CanonicalSend, l *rolelease.SendLookup, _ *rolelease.KeepAgainJoin) {
						l.Step = rolelease.LookupOwn
					},
					"no Active lease": func(_ *rolelease.CanonicalSend, l *rolelease.SendLookup, _ *rolelease.KeepAgainJoin) {
						l.Lease.State = rolelease.RecordQuiesced
					},
					"a send that is no keep-again send": func(s *rolelease.CanonicalSend, _ *rolelease.SendLookup, _ *rolelease.KeepAgainJoin) {
						s.Envelope = []byte(rcQuietEnvelope)
					},
				} {
					s, l, join := send, found, *found.Join
					l.Join = &join
					change(&s, &l, &join)
					d, err := w.impl.admit(s, l, time.Now())
					errs = append(errs, s2Expect(errors.Is(err, rolelease.ErrLookupUnbound) && d.Write == nil, "over %s the join writes %t and answers %v", name, d.Write != nil, err))
				}
				_, untimed := w.impl.admit(send, found, time.Time{})
				errs = append(errs, s2Expect(errors.Is(untimed, rolelease.ErrInvalidRequest), "a join with no time answers %v", untimed))
				for name, key := range map[string]string{"lease": w.key, "group": w.groupKey(), "owner": w.ownerKey()} {
					_, found, err := w.lookUp(ctx, boundPub)
					if err != nil {
						return err
					}
					d, err := w.impl.admit(send, found, time.Now())
					if err != nil {
						return err
					}
					w.leases.Put(key, w.entry(key).Value)
					late := w.apply(ctx, d.Write)
					errs = append(errs, s2Expect(errors.Is(late, rolelease.ErrConditionFailed) && !w.held(found.Key), "a join on an earlier version of the %s lands with %v", name, late))
				}
				return errors.Join(errs...)
			})
		}},
		{"old-reads", func(impl boundImpl) error {
			return impl.run(func(ctx context.Context, w *boundWorld) error {
				before := w.leases.Cut()
				if err := w.asks(ctx, boundPub, s3StoredAnswer()); err != nil {
					return err
				}
				lease, err := rolelease.ReadRoleRecord(ctx, w.leases, w.gen, recRole)
				if err != nil {
					return err
				}
				group, err := w.group()
				if err != nil {
					return err
				}
				key, held := w.boundKey(boundPub), w.read()
				w.leases.Lag(before, 1)
				_, owner := rolelease.ReadOwner(ctx, w.leases, lease, key, w.entry(key))
				w.leases.Lag(before, 1)
				_, listed := rolelease.ReadGroupOwner(ctx, w.leases, lease, group)
				w.leases.Lag(before, 1)
				_, target := rolelease.ReadTargetGroup(ctx, w.leases, held, w.ownerKey(), w.entry(w.ownerKey()))
				w.leases.Lag(before, 0)
				return errors.Join(
					s2Expect(errors.Is(owner, rolelease.ErrReadBehind), "an owner read from before the join answers %v", owner),
					s2Expect(errors.Is(listed, rolelease.ErrReadBehind), "index keys listed before the lease answer %v", listed),
					s2Expect(errors.Is(target, rolelease.ErrReadBehind), "a group read from before the lease answers %v", target))
			})
		}},
	}
	faults := []recFault[boundImpl]{
		{"restart-the-messages-deadline", "join-and-retry", real.with(func(i *boundImpl) {
			i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, now time.Time) (rolelease.RetryDecision, error) {
				if lookup.Join != nil {
					join := *lookup.Join
					join.Deadline = now.Add(rolelease.CopyWindow)
					lookup.Join = &join
				}
				return rolelease.AdmitJoined(send, lookup, now)
			}
		})},
		{"take-an-owner-that-was-decided-for-missing", "expiry-and-refusal", real.with(func(i *boundImpl) {
			i.rc.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				if owner := retry.Owner.Send; owner != nil && owner.Decision != nil {
					retry.Owner.Send = nil
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"answer-the-groups-outcome-at-the-import", "loss", real.with(func(i *boundImpl) {
			i.rc.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				if r, err := rolelease.DecodeAdmissionRecord(key, read.Value); err == nil && r.Send != nil && r.Send.Binding != nil {
					group := importGroup()
					group.Outcome.Final = rolelease.ImportSettled
					retry.Owner = rolelease.OwnerRead{Group: &group}
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"join-while-the-loss-owes-its-notice", "loss", real.with(func(i *boundImpl) {
			i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, now time.Time) (rolelease.RetryDecision, error) {
				if owner := lookup.Owner.Send; owner != nil && owner.Decision != nil {
					told := *owner
					decision := *owner.Decision
					decision.Owed, told.Decision = false, &decision
					lookup.Owner.Send = &told
				}
				return rolelease.AdmitJoined(send, lookup, now)
			}
		})},
		{"purge-the-owner-and-leave-the-group-open", "purge-against-join", real.with(func(i *boundImpl) {
			i.purge = func(key string, read rolelease.Entry, index *rolelease.Entry, group *rolelease.KeyRead, lease rolelease.LeaseRead, now time.Time) (rolelease.Batch, error) {
				batch, err := plainPurge(key, read, index, group, lease, now)
				for n, op := range batch.Ops {
					if group != nil && op.Key == group.Entry.Key {
						batch.Ops[n].Value = group.Entry.Value
					}
				}
				return batch, err
			}
		})},
		{"purge-the-bound-record-beside-any-owner", "purge-of-the-bound-record", real.with(func(i *boundImpl) {
			i.release = func(key string, read rolelease.Entry, owner rolelease.OwnerRead, now time.Time) (rolelease.Batch, error) {
				if owner.Send != nil {
					settled := *owner.Send
					settled.State, settled.Decision = rolelease.SendSettled, nil
					owner.Send = &settled
				}
				return rolelease.PurgeBoundRecord(key, read, owner, now)
			}
		})},
		{"purge-the-bound-record-in-its-window", "purge-of-the-bound-record", real.with(func(i *boundImpl) {
			i.release = func(key string, read rolelease.Entry, owner rolelease.OwnerRead, now time.Time) (rolelease.Batch, error) {
				return rolelease.PurgeBoundRecord(key, read, owner, now.Add(rolelease.AnswerWindow))
			}
		})},
		{"join-a-group-with-no-owner", "owner-gone", real.with(func(i *boundImpl) {
			i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, now time.Time) (rolelease.RetryDecision, error) {
				if lookup.Owner.Send == nil && lookup.Owner.Group == nil {
					group := importGroup()
					group.Outcome.Final = rolelease.ImportSettled
					lookup.Owner.Group = &group
				}
				return rolelease.AdmitJoined(send, lookup, now)
			}
		})},
		{"leave-the-bound-record-behind", "moves", boundDrops(func(r rolelease.SendRecord) bool { return r.State == rolelease.SendBound })},
		{"leave-an-owner-behind-an-open-group", "owner-left-behind", real.with(func(i *boundImpl) {
			i.rc.reconcile = boundPlan(func(key string, op *rolelease.KeyOp) bool {
				group, err := rolelease.DecodeImportGroup(key, op.Value)
				if err != nil {
					return true
				}
				group.Outcome.Final = ""
				op.Value, err = rolelease.EncodeImportGroup(key, group)
				return err == nil
			})
		})},
		{"take-a-bound-record-for-the-messages-own", "no-mail-of-its-own", real.with(func(i *boundImpl) {
			i.rc.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				entries := append([]rolelease.Entry(nil), in.Keys.Entries...)
				for n, e := range entries {
					r, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
					if err != nil || r.Send == nil || r.Send.Binding == nil {
						continue
					}
					info, err := rolelease.ParseKey(e.Key)
					if err != nil {
						return rolelease.RecoveryStep{}, err
					}
					target := r.Send.Binding.Target
					r.Send.State, r.Send.Binding, r.Send.Copy = rolelease.SendSettled, nil, &target
					r.Send.PublicationID, r.Send.Source = importDedupe, storedSend().Source
					key := rolelease.AdmissionKey(info.Generation, rolelease.SendKeyHash(*r.Send.Caller, importDedupe))
					value, err := rolelease.EncodeAdmissionRecord(key, r)
					if err != nil {
						return rolelease.RecoveryStep{}, err
					}
					entries[n].Key, entries[n].Value = key, value
				}
				in.Keys.Entries = entries
				return rolelease.DecideRecovery(in)
			}
		})},
		{"join-on-any-lookup", "needs-its-own-bound-lookup", real.with(func(i *boundImpl) {
			i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, now time.Time) (rolelease.RetryDecision, error) {
				if lookup.Join != nil {
					join := *lookup.Join
					join.Case = rolelease.JoinBound
					lookup.Join = &join
				}
				lookup.Step = rolelease.LookupNew
				return rolelease.AdmitJoined(send, lookup, now)
			}
		})},
		{"join-with-its-create-alone", "needs-its-own-bound-lookup", real.with(func(i *boundImpl) {
			i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, now time.Time) (rolelease.RetryDecision, error) {
				d, err := rolelease.AdmitJoined(send, lookup, now)
				if d.Write != nil {
					d.Write.Ops = d.Write.Ops[:1]
				}
				return d, err
			}
		})},
	}
	recRunRows(t, real, rows, faults)
}

func TestAnUndecidedRoleJoinsNoSend(t *testing.T) {
	rows := []recRow[boundImpl]{{"a-bound-join", func(impl boundImpl) error {
		return impl.run(func(ctx context.Context, w *boundWorld) error {
			send, found, err := w.lookUp(ctx, boundPub)
			if err != nil || found.Join == nil || found.Join.Case != rolelease.JoinBound {
				return fmt.Errorf("the send joins %+v, %v", found.Join, err)
			}
			marked := found
			marked.Lease.Lease.Undecided = &rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 1}
			d, err := impl.admit(send, marked, time.Now())
			open, openErr := impl.admit(send, found, time.Now())
			return errors.Join(err, openErr, s2Expect(open.Write != nil, "the join of an open role writes nothing"),
				s2Expect(d.Step == rolelease.RetryAnswer && d.Write == nil && d.Answer.Outcome == rolelease.OutcomeUnavailable && d.Answer.RetryAfterMS == rolelease.PendingRetryAfterMS, "under an undecided mark the join takes the step %q with the answer %+v and writes %t", d.Step, d.Answer, d.Write != nil))
		})
	}}, {"a-pair-lookup-of-the-group", func(impl boundImpl) error {
		return impl.run(func(ctx context.Context, w *boundWorld) error {
			_, found, err := w.lookUp(ctx, boundPub)
			if err != nil {
				return err
			}
			group, err := w.group()
			if err != nil {
				return err
			}
			read := rolelease.GroupRead{Lease: found.Lease, Group: &group, Owner: found.Owner}
			open := impl.pair(read)
			read.Lease.Lease.Undecided = &rolelease.Undecided{StreamID: s3MailboxStream, Sequence: 1}
			marked := impl.pair(read)
			return errors.Join(s2Expect(open.Result == rolelease.LookupCarried, "the pair of an open role is %+v", open), s2Expect(marked.Result == rolelease.LookupUnavailable, "under an undecided mark the pair is %+v", marked))
		})
	}}}
	real := boundReal()
	recRunRows(t, real, rows, []recFault[boundImpl]{
		{"join-on-the-active-state-alone", "a-bound-join", real.with(func(i *boundImpl) {
			i.admit = func(send rolelease.CanonicalSend, lookup rolelease.SendLookup, now time.Time) (rolelease.RetryDecision, error) {
				lookup.Lease.Lease.Undecided = nil
				return rolelease.AdmitJoined(send, lookup, now)
			}
		})},
		{"answer-a-pair-on-the-active-state-alone", "a-pair-lookup-of-the-group", real.with(func(i *boundImpl) {
			i.pair = func(read rolelease.GroupRead) rolelease.PairLookupAnswer {
				read.Lease.Lease.Undecided = nil
				return boundPair(read)
			}
		})},
	})
}

func boundPair(read rolelease.GroupRead) rolelease.PairLookupAnswer {
	return rolelease.DecidePairLookup(rolelease.PairLookupRequest{Role: recRole, DedupeKey: importDedupe, EventID: 42, StreamID: s3LaneStream, CopySequence: 1}, read, nil)
}
