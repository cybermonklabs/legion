package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	s2RestoredStream = "abababababababababababababababab"
	s2BelowStream    = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
)

func s2Expiring(ctx context.Context, w *s2World, project string, n int) ([]s2Msg, error) {
	sent, err := s2Sends(ctx, w, project, n)
	if err != nil {
		return nil, err
	}
	synctest.Sleep(rolelease.ExpiryWindow)
	for range n {
		if _, err := w.expire(ctx, project); err != nil {
			return sent, err
		}
	}
	return sent, nil
}

func (w *s2World) stored(seq uint64) bool {
	_, err := w.mailbox.Get(context.Background(), seq)
	return err == nil
}

func (w *s2World) decideCompaction(project string) (rolelease.RetentionDecision, error) {
	return w.impl.retention(w, w.read(), project, w.subjectCopies(context.Background(), w.mailbox, s2Subject(project)), time.Now())
}

func s2Descriptor(w *s2World, project string, from, through uint64) error {
	d := w.state(project).Retention
	if d == nil {
		return fmt.Errorf("project %s holds no descriptor, want (%d, %d]", project, from, through)
	}
	rangeID, err := native.GapRangeDigest(s2Subject(project), d.StreamID, from, through)
	if err != nil {
		return err
	}
	if d.From != from || d.Through != through || d.RangeID != rangeID {
		return fmt.Errorf("project %s holds the descriptor %+v, want (%d, %d] with range id %s", project, *d, from, through, rangeID)
	}
	return nil
}

func TestRoleRetentionDescriptorCompactsOnlyEligiblePrefix(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"evidence-window", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				sent, err := s2Expiring(ctx, w, recProject, 1)
				if err != nil {
					return err
				}
				m := sent[0]
				synctest.Sleep(rolelease.EvidenceWindow)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				if err := errors.Join(s2Expect(w.state(recProject).Retention == nil, "a descriptor was installed at the evidence window's end"), s2Expect(w.stored(m.seq), "the original was deleted at the window's end")); err != nil {
					return err
				}
				synctest.Sleep(time.Second)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				marker := m.seq + 1
				state := w.state(recProject)
				return errors.Join(
					s2Descriptor(w, recProject, 0, marker),
					s2Expect(state.Handled == 0 && state.Floor == m.seq, "the compaction moved handled %d floor %d", state.Handled, state.Floor),
					s2Expect(!w.stored(m.seq) && w.stored(marker), "after the descriptor the original is stored %t and the marker %t, want the original deleted and the marker kept", w.stored(m.seq), w.stored(marker)),
				)
			})
		}},
		{"contiguous-prefix", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				young, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.mailbox.NextStoredAt(time.Now().Add(-5 * time.Hour))
				old, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				for range 2 {
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
				}
				if w.state(recProject).Floor != old.seq {
					return fmt.Errorf("the expiry left floor %d, want %d", w.state(recProject).Floor, old.seq)
				}
				synctest.Sleep(rolelease.EvidenceWindow - 2*time.Hour)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				if err := errors.Join(s2Expect(w.state(recProject).Retention == nil, "the compaction passed the earlier young copy %d for the older %d: %+v", young.seq, old.seq, w.state(recProject).Retention),
					s2Expect(w.stored(young.seq) && w.stored(old.seq), "a copy was deleted before the young copy's window ended")); err != nil {
					return err
				}
				synctest.Sleep(2*time.Hour + time.Second)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				return s2Expect(w.state(recProject).Retention != nil && w.state(recProject).Retention.Through > old.seq, "once both windows ended no descriptor covers both copies: %+v", w.state(recProject).Retention)
			})
		}},
		{"pending-notice", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.notes.SetMaxBytes(w.notes.StoredBytes())
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				synctest.Sleep(rolelease.EvidenceWindow + time.Second)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				if err := errors.Join(s2Expect(w.state(recProject).Retention == nil && w.stored(m.seq), "the compaction covered a copy whose notice is pending"),
					s2Expect(w.state(recProject).Pending != nil, "the compaction dropped the pending notice")); err != nil {
					return err
				}
				w.notes.SetMaxBytes(0)
				if _, err := w.drain(ctx, recProject); err != nil {
					return err
				}
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				return errors.Join(s2Notice(w, m, rolelease.ReadUnread), s2Expect(w.state(recProject).Retention != nil, "no descriptor once the notice was stored"))
			})
		}},
		{"pending-marker-below-a-receipt", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(time.Hour)
				later, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow - time.Hour)
				w.notes.SetMaxBytes(w.notes.StoredBytes())
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				if d, err := w.receipt(ctx, w.req(later), false); err != nil || w.state(recProject).Handled != later.seq {
					return fmt.Errorf("the later copy's receipt answers %q and %v", d.Outcome, err)
				}
				synctest.Sleep(2*rolelease.EvidenceWindow + time.Second)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				if state := w.state(recProject); state.Pending == nil || state.Retention != nil {
					return fmt.Errorf("the compaction took the marker of a pending notice: %+v", state)
				}
				w.notes.SetMaxBytes(0)
				if _, err := w.drain(ctx, recProject); err != nil {
					return err
				}
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				return errors.Join(s2ClearedAndSettled(w, m), s2Descriptor(w, recProject, later.seq, later.seq+1), s2Expect(w.markerCount(recProject) == 1, "%d markers are stored, want one", w.markerCount(recProject)))
			})
		}},
		{"resumed-deletes-spare-pending-evidence", s2ResumedDeletesSparePending},
		{"unrelated-lost-marker", s2UnrelatedMarkerStaysCollectible},
		{"imported-deadline", s2ImportedCopyCompactsByItsAnchor},
		{"vacant-role", func(impl s2Impl) error {
			return s2Run(impl, false, func(ctx context.Context, w *s2World) error {
				sent, err := s2Expiring(ctx, w, recProject, 1)
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.EvidenceWindow + time.Second)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				return errors.Join(s2Descriptor(w, recProject, 0, sent[0].seq+1), s2Expect(!w.stored(sent[0].seq), "the vacant role's eligible original was kept"))
			})
		}},
		{"install-before-delete", func(impl s2Impl) error {
			var errs []error
			for _, crash := range []string{"before-the-install", "after-the-install", "after-one-delete"} {
				errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
					sent, err := s2Expiring(ctx, w, recProject, 2)
					if err != nil {
						return err
					}
					if _, err := w.send(ctx, recProject, ""); err != nil {
						return err
					}
					synctest.Sleep(rolelease.EvidenceWindow + time.Second)
					d, err := w.decideCompaction(recProject)
					if err != nil || d.Write == nil {
						return fmt.Errorf("the compaction decided %+v %v", d.Descriptor, err)
					}
					if crash == "before-the-install" {
						return errors.Join(
							s2Expect(w.stored(sent[0].seq) && w.stored(sent[1].seq), "a covered copy was deleted before the install committed"),
							s2Expect(w.state(recProject).Retention == nil, "the uncommitted descriptor stands"),
						)
					}
					if err := w.apply(ctx, d.Write); err != nil {
						return err
					}
					if crash == "after-one-delete" {
						deletes, err := impl.deletes(w.lease(), recProject, w.subjectCopies(ctx, w.mailbox, s2Subject(recProject)))
						if err != nil || len(deletes) == 0 {
							return fmt.Errorf("no covered delete after the install: %v", err)
						}
						if err := w.mailbox.Delete(deletes[0]); err != nil {
							return err
						}
					}
					publishes := len(w.journal.Landed())
					if err := w.deleteCovered(ctx, recProject); err != nil {
						return err
					}
					return errors.Join(
						s2Expect(!w.stored(sent[0].seq) && !w.stored(sent[1].seq), "the resumed deletes left covered copies"),
						s2Expect(len(w.journal.Landed()) == publishes, "the resumed deletes made a fresh write"),
					)
				}))
			}
			return errors.Join(errs...)
		}},
		{"races", func(impl s2Impl) error {
			var errs []error
			for _, race := range []string{"claim", "receipt", "pending"} {
				errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
					if _, err := s2Expiring(ctx, w, recProject, 1); err != nil {
						return err
					}
					later, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					synctest.Sleep(rolelease.EvidenceWindow + time.Second)
					d, err := w.decideCompaction(recProject)
					if err != nil || d.Write == nil {
						return fmt.Errorf("the compaction decided nothing: %v", err)
					}
					switch race {
					case "claim":
						err = w.takeOver(ctx, "ses-b", "proc-b", 2)
					case "receipt":
						_, err = w.receipt(ctx, w.req(later), false)
					case "pending":
						_, err = w.refuse(ctx, w.req(later), false)
					}
					if err != nil {
						return err
					}
					if err := w.apply(ctx, d.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
						return fmt.Errorf("the compaction decided before a %s landed over it: %v", race, err)
					}
					return w.compact(ctx, recProject)
				}))
			}
			return errors.Join(errs...)
		}},
		{"full-lease-descriptor", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				sent, err := s2Expiring(ctx, w, recProject, 1)
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.EvidenceWindow + time.Second)
				w.leases.SetMaxBytes(w.leases.StoredBytes())
				d, err := w.decideCompaction(recProject)
				if err != nil || d.Write == nil {
					return fmt.Errorf("the compaction decided nothing: %v", err)
				}
				if err := w.applyOrWait(ctx, d.Write); !errors.Is(err, rolelease.ErrStoreFull) {
					return fmt.Errorf("the install at a full lease stream answered %v", err)
				}
				if !w.stored(sent[0].seq) || w.state(recProject).Retention != nil {
					return errors.New("a covered copy was deleted, or a descriptor stands, while the install waits")
				}
				w.leases.SetMaxBytes(0)
				if err := w.flush(ctx); err != nil {
					return err
				}
				if err := s2Descriptor(w, recProject, 0, sent[0].seq+1); err != nil {
					return fmt.Errorf("once room freed: %w", err)
				}
				if err := w.deleteCovered(ctx, recProject); err != nil {
					return err
				}
				return s2Expect(!w.stored(sent[0].seq), "the covered copy stayed after the install landed")
			})
		}},
		{"widen", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				first, err := s2Expiring(ctx, w, recProject, 1)
				if err != nil {
					return err
				}
				second, err := s2Expiring(ctx, w, recProject, 1)
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.EvidenceWindow - rolelease.ExpiryWindow + time.Second)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				narrow := *w.state(recProject).Retention
				if err := s2Descriptor(w, recProject, 0, first[0].seq+1); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				wide := w.state(recProject).Retention
				return errors.Join(
					s2Descriptor(w, recProject, 0, second[0].seq+1),
					s2Expect(wide != nil && wide.RangeID != narrow.RangeID, "the widened descriptor kept the old range identity %s", narrow.RangeID),
				)
			})
		}},
		{"covered-receipt", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				sent, err := s2Expiring(ctx, w, recProject, 1)
				if err != nil {
					return err
				}
				bravo, err := w.send(ctx, s2Bravo, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.EvidenceWindow + time.Second)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				descriptor := *w.state(recProject).Retention
				later, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				steps := []struct {
					what string
					do   func() error
				}{
					{"a receipt of the deleted covered copy", func() error { _, err := w.receipt(ctx, w.req(sent[0]), false); return err }},
					{"another project's receipt", func() error { _, err := w.receipt(ctx, w.req(bravo), false); return err }},
					{"a holder change", func() error { return w.takeOver(ctx, "ses-b", "proc-b", 2) }},
					{"a release", func() error {
						d, err := rolelease.DecideRelease(ctx, w.read(), laneRelease("ses-b", "proc-b", w.lease().Active.Pair), w.presence)
						if err != nil {
							return err
						}
						return w.apply(ctx, d.Write)
					}},
					{"a claim", func() error { return w.takeOver(ctx, s2Holder, s2Proc, 3) }},
				}
				for _, s := range steps {
					if err := s.do(); err != nil {
						return fmt.Errorf("%s: %w", s.what, err)
					}
					if d := w.state(recProject).Retention; d == nil || *d != descriptor {
						return fmt.Errorf("%s left the descriptor %+v, want %+v", s.what, d, descriptor)
					}
				}
				d, err := w.receipt(ctx, w.req(later), false)
				return errors.Join(err, s2Outcome("the later receipt above through", d, rolelease.ReceiptCommitted),
					s2Expect(w.state(recProject).Retention == nil, "the receipt above through kept the descriptor"))
			})
		}},
		{"restore-and-rebase", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				first, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				early := w.mailbox.Cut()
				second, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				for range 2 {
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
				}
				cut := w.mailbox.Cut()
				synctest.Sleep(rolelease.EvidenceWindow + time.Second)
				if err := w.compact(ctx, recProject); err != nil {
					return err
				}
				through := w.state(recProject).Retention.Through
				notices := len(w.journal.Notices())
				w.mailbox.Restore(cut, s2RestoredStream)
				for _, m := range []s2Msg{first, second} {
					restored, err := w.mailbox.Get(ctx, m.seq)
					if err != nil {
						return fmt.Errorf("the restore did not bring back %d: %w", m.seq, err)
					}
					if d, err := impl.deliver(w.lease(), restored, w.recordOf(restored)); err != nil || d.Data {
						return fmt.Errorf("the restored covered original %d is delivered as data: %+v %v", m.seq, d, err)
					}
				}
				rebase := func() error {
					info, err := w.mailbox.Info(ctx)
					if err != nil {
						return err
					}
					basis, err := rolelease.CaptureRecovery(w.lease().Generation, info, true, time.Now())
					if err != nil {
						return err
					}
					for range 3 {
						marker, batch, err := rolelease.RebaseDescriptor(w.read(), recProject, basis, w.subjectCopies(ctx, w.mailbox, s2Subject(recProject)))
						switch {
						case err != nil:
							return err
						case marker != nil:
							bound, err := w.impl.bindGap(*marker, w.lastOn(ctx, w.mailbox, marker.Subject))
							if err != nil {
								return err
							}
							if _, err := w.mailbox.Publish(ctx, bound); err != nil {
								return err
							}
						case batch != nil:
							if err := w.apply(ctx, batch); err != nil {
								return err
							}
						default:
							return nil
						}
					}
					return errors.New("the rebase did not finish in 3 steps")
				}
				if err := rebase(); err != nil {
					return err
				}
				if err := errors.Join(s2Expect(w.state(recProject).Retention.StreamID == s2RestoredStream, "the rebase left %+v", w.state(recProject).Retention), s2Descriptor(w, recProject, 0, through)); err != nil {
					return err
				}
				w.mailbox.Restore(early, s2BelowStream)
				tail := w.lastOn(ctx, w.mailbox, s2Subject(recProject))
				if err := rebase(); err != nil {
					return err
				}
				lost := w.lastOn(ctx, w.mailbox, s2Subject(recProject))
				return errors.Join(
					s2Expect(tail < through && lost == tail+1, "the history below %d ends at %d and its lost marker is at %d", through, tail, lost),
					s2Expect(w.state(recProject).Retention.StreamID == s2BelowStream, "the rebase onto the shorter history left %+v", w.state(recProject).Retention),
					s2Descriptor(w, recProject, 0, lost),
					s2Expect(len(w.journal.Notices()) == notices, "the restores sent %d more notices", len(w.journal.Notices())-notices),
				)
			})
		}},
	}
	early := s2Real().with(func(i *s2Impl) {
		i.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
			return rolelease.DecideRetention(read, project, copies, now.Add(time.Hour))
		}
	})
	passIneligible := s2Real().with(func(i *s2Impl) {
		i.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
			eligible := slices.DeleteFunc(slices.Clone(copies), func(c rolelease.MailboxCopy) bool {
				return now.Sub(c.StoredAt.Add(rolelease.ExpiryWindow)) <= rolelease.EvidenceWindow && c.MsgID != "" && !s2IsMarker(c)
			})
			return rolelease.DecideRetention(read, project, eligible, now)
		}
	})
	deleteFirst := s2Real().with(func(i *s2Impl) {
		i.retention = func(w *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
			d, err := rolelease.DecideRetention(read, project, copies, now)
			if d.Lease != nil {
				deletes, _ := rolelease.RetentionDeletes(*d.Lease, project, copies)
				for _, seq := range deletes {
					_ = w.mailbox.Delete(seq)
				}
			}
			return d, err
		}
	})
	dropPending := s2CompactPending(s2Real())
	reuseIdentity := s2Real().with(func(i *s2Impl) {
		i.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
			d, err := rolelease.DecideRetention(read, project, copies, now)
			lease, lerr := rolelease.DecodeLease(read.Key, read.Entry.Value)
			if d.Write != nil && lerr == nil && lease.Active.Projects[project].Retention != nil {
				d.Lease.Active.Projects[project].Retention.RangeID = lease.Active.Projects[project].Retention.RangeID
				d.Write, err = leaseBatch(read, rolelease.WriteDescriptor, *d.Lease)
			}
			return d, err
		}
	})
	asProgress := s2Real().with(func(i *s2Impl) {
		i.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
			d, err := rolelease.DecideRetention(read, project, copies, now)
			if d.Write != nil {
				d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) {
					state := l.Active.Projects[project]
					state.Handled = state.Retention.Through
					l.Active.Projects[project] = state
				})
			}
			return d, err
		}
	})
	removeOnWrite := s2Real().with(func(i *s2Impl) {
		i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := rolelease.DecideReceipt(read, req, e, scan)
			if d.Write != nil {
				d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) {
					for project, state := range l.Active.Projects {
						state.Retention = nil
						l.Active.Projects[project] = state
					}
				})
			}
			return d, err
		}
	})
	neverVacant := s2Real().with(func(i *s2Impl) {
		i.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
			if lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value); err == nil && lease.Active.Holder == nil {
				return rolelease.RetentionDecision{}, nil
			}
			return rolelease.DecideRetention(read, project, copies, now)
		}
	})
	freshWrite := s2Real().with(func(i *s2Impl) {
		i.deletes = func(lease rolelease.Lease, project string, copies []rolelease.MailboxCopy) ([]uint64, error) {
			d := lease.Active.Projects[project].Retention
			if d == nil || len(copies) == 0 || copies[len(copies)-1].Sequence <= d.Through+1 {
				return nil, nil
			}
			return rolelease.RetentionDeletes(lease, project, copies)
		}
	})
	dropInstall := s2Real().with(func(i *s2Impl) { i.waits = func(rolelease.Class) bool { return false } })
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"compact before the evidence boundary", "evidence-window", early},
		{"pass an earlier ineligible copy", "contiguous-prefix", passIneligible},
		{"delete before descriptor compare-and-set", "install-before-delete", deleteFirst},
		{"drop a pending notice or compact its original", "pending-notice", dropPending},
		{"compact a pending notice's marker", "pending-marker-below-a-receipt", dropPending},
		{"resume the deletes past a pending decision", "resumed-deletes-spare-pending-evidence", s2Real().with(func(i *s2Impl) {
			i.deletes = func(lease rolelease.Lease, project string, copies []rolelease.MailboxCopy) ([]uint64, error) {
				active := *lease.Active
				active.Projects = maps.Clone(active.Projects)
				state := active.Projects[project]
				state.Pending = nil
				active.Projects[project] = state
				lease.Active = &active
				return rolelease.RetentionDeletes(lease, project, copies)
			}
		})},
		{"hold every lost marker for a pending loss", "unrelated-lost-marker", s2Real().with(func(i *s2Impl) {
			i.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
				if p := s2LeaseOf(read).Active.Projects[project].Pending; p != nil && p.Notice != nil && p.Notice.Reason == rolelease.NoticeLost {
					return rolelease.RetentionDecision{}, nil
				}
				return rolelease.DecideRetention(read, project, copies, now)
			}
		})},
		{"count an imported copy from its stored time", "imported-deadline", s2Real().with(func(i *s2Impl) {
			i.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
				copies = slices.Clone(copies)
				for n := range copies {
					copies[n].Body = nil
				}
				return rolelease.DecideRetention(read, project, copies, now)
			}
		})},
		{"reuse an old identity after widening", "widen", reuseIdentity},
		{"treat descriptor coverage as handled progress", "evidence-window", asProgress},
		{"remove the descriptor on a covered receipt or lifecycle write", "covered-receipt", removeOnWrite},
		{"never choose compaction for a vacant eligible prefix", "vacant-role", neverVacant},
		{"require a fresh mailbox write to resume covered deletes", "install-before-delete", freshWrite},
		{"drop the refused install", "full-lease-descriptor", dropInstall},
	})
}

func s2CompactPending(impl s2Impl) s2Impl {
	return impl.with(func(i *s2Impl) {
		i.retention = func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, now time.Time) (rolelease.RetentionDecision, error) {
			return rolelease.DecideRetention(withoutPending(read, project), project, copies, now)
		}
	})
}

func s2IsMarker(c rolelease.MailboxCopy) bool {
	return slices.ContainsFunc(c.Headers, func(h native.HeaderField) bool { return h.Name == native.HeaderMarker })
}

func TestRetentionDescriptorKeepsAnchorUntilSuccessor(t *testing.T) {
	compacted := func(ctx context.Context, w *s2World) (uint64, error) {
		sent, err := s2Expiring(ctx, w, recProject, 1)
		if err != nil {
			return 0, err
		}
		synctest.Sleep(rolelease.EvidenceWindow + time.Second)
		if err := w.compact(ctx, recProject); err != nil {
			return 0, err
		}
		return sent[0].seq + 1, nil
	}
	rows := []recRow[s2Impl]{
		{"anchor-kept", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				anchor, err := compacted(ctx, w)
				if err != nil {
					return err
				}
				if !w.stored(anchor) {
					return fmt.Errorf("the final anchor %d was deleted before a successor existed", anchor)
				}
				if _, err := w.send(ctx, recProject, ""); err != nil {
					return err
				}
				if err := w.deleteCovered(ctx, recProject); err != nil {
					return err
				}
				return s2Expect(!w.stored(anchor), "the old anchor %d stayed after its successor stored", anchor)
			})
		}},
		{"successor-gap-first", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				if _, err := compacted(ctx, w); err != nil {
					return err
				}
				successor, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := impl.deliver(w.lease(), successor.copy, w.recordOf(successor.copy))
				if err != nil {
					return err
				}
				descriptor := w.state(recProject).Retention
				return s2Expect(d.Data && d.Gap != nil && *d.Gap == *descriptor, "the first live copy after compaction is delivered as %+v, want data after the descriptor's gap %+v", d, descriptor)
			})
		}},
		{"anchor-not-data", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				anchor, err := compacted(ctx, w)
				if err != nil {
					return err
				}
				c, err := w.mailbox.Get(ctx, anchor)
				if err != nil {
					return err
				}
				d, err := impl.deliver(w.lease(), c, w.recordOf(c))
				return errors.Join(err, s2Expect(!d.Data, "the covered anchor %d is delivered as data", anchor))
			})
		}},
	}
	deleteAnchor := s2Real().with(func(i *s2Impl) {
		i.deletes = func(lease rolelease.Lease, project string, copies []rolelease.MailboxCopy) ([]uint64, error) {
			deletes, err := rolelease.RetentionDeletes(lease, project, copies)
			if d := lease.Active.Projects[project].Retention; d != nil && len(copies) > 0 && d.Covers(copies[len(copies)-1].Sequence) {
				deletes = append(deletes, copies[len(copies)-1].Sequence)
			}
			return deletes, err
		}
	})
	anchorAsData := s2Real().with(func(i *s2Impl) {
		i.deliver = func(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.CopyDelivery, error) {
			d, err := rolelease.DeliverCopy(lease, c, record)
			project, _ := rolelease.CopyProject(c)
			if r := lease.Active.Projects[project].Retention; r != nil && c.Sequence == r.Through {
				d.Data = true
			}
			return d, err
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"delete the final anchor before a successor exists", "anchor-kept", deleteAnchor},
		{"delete the final anchor before a successor exists", "successor-gap-first", deleteAnchor},
		{"deliver the covered anchor as data", "anchor-not-data", anchorAsData},
	})
}

func s2LeaseOf(read rolelease.LeaseRead) rolelease.Lease {
	lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
	if err != nil {
		panic(err)
	}
	return lease
}

func (w *s2World) setProject(project string, change func(*rolelease.ProjectState)) {
	lease := w.lease()
	state := lease.Active.Projects[project]
	change(&state)
	lease.Active.Projects[project] = state
	w.put(lease)
}

func (w *s2World) lossOf(pub, nonce string) (rolelease.PendingNotice, error) {
	record := rolelease.SendRecord{PublicationID: pub, OriginSubject: s3Origin, StatedSender: recSender}
	digest, err := rolelease.RecordDigest(record)
	return rolelease.PendingNotice{
		PublicationID: pub, Digest: digest.String(), IDHash: rolelease.SendKeyHash(*s3Caller(), pub), Reason: rolelease.NoticeLost,
		ReadState: rolelease.ReadUnknown, Nonce: nonce, EvidenceStreamID: s3MailboxStream,
	}, err
}

func (w *s2World) storeMarkerOf(ctx context.Context, notice rolelease.PendingNotice) (uint64, error) {
	p, err := rolelease.GapMarker(recRole, recProject, notice)
	if err == nil {
		p, err = rolelease.BindRoleGapPredecessor(p, w.lastOn(ctx, w.mailbox, p.Subject))
	}
	if err != nil {
		return 0, err
	}
	stored, err := w.mailbox.Publish(ctx, p)
	return stored.Sequence, err
}

func s2ResumedDeletesSparePending(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		var sent []s2Msg
		for range 3 {
			m, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			sent = append(sent, m)
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		for range 3 {
			if _, err := w.expire(ctx, recProject); err != nil {
				return err
			}
		}
		copies := w.subjectCopies(ctx, w.mailbox, s2Subject(recProject))
		last := copies[len(copies)-1].Sequence
		synctest.Sleep(rolelease.EvidenceWindow + time.Second)
		d, err := w.decideCompaction(recProject)
		if err != nil {
			return err
		}
		if err := w.apply(ctx, d.Write); err != nil {
			return err
		}
		record, _, err := w.record(sent[1].key)
		if err != nil {
			return err
		}
		digest, err := rolelease.RecordDigest(record)
		if err != nil {
			return err
		}
		w.setProject(recProject, func(state *rolelease.ProjectState) {
			state.Pending = &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
				PublicationID: sent[1].pub, Digest: digest.String(), IDHash: rolelease.SendKeyHash(*record.Caller, sent[1].pub), Sequence: sent[1].seq,
				Reason: rolelease.NoticeExpired, ReadState: rolelease.ReadUnknown, Nonce: leaseNonce, EvidenceStreamID: s3MailboxStream,
			}}
		})
		deletes, err := w.impl.deletes(w.lease(), recProject, copies)
		if err != nil {
			return err
		}
		var want []uint64
		for _, c := range copies {
			if c.Sequence != last && c.Sequence != sent[1].seq && c.MsgID != rolelease.MarkerMsgID(digest, rolelease.NoticeExpired) {
				want = append(want, c.Sequence)
			}
		}
		return errors.Join(
			s2Expect(d.Descriptor != nil && d.Descriptor.Through == last, "the compaction covers %+v, want it through %d", d.Descriptor, last),
			s2Expect(slices.Equal(deletes, want), "beside a pending decision of %d the resumed deletes are %v of %d records, want %v", sent[1].seq, deletes, len(copies), want))
	})
}

func s2UnrelatedMarkerStaysCollectible(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		old, err := w.lossOf("pub-old", s3Hex(0x51))
		if err != nil {
			return err
		}
		waiting, err := w.lossOf("pub-waiting", s3Hex(0x52))
		if err != nil {
			return err
		}
		unrelated, err := w.storeMarkerOf(ctx, old)
		if err != nil {
			return err
		}
		needed, err := w.storeMarkerOf(ctx, waiting)
		if err != nil {
			return err
		}
		w.setProject(recProject, func(state *rolelease.ProjectState) {
			state.Pending = &rolelease.PendingSlot{Notice: &waiting}
		})
		synctest.Sleep(rolelease.ExpiryWindow + rolelease.EvidenceWindow + time.Second)
		d, err := w.decideCompaction(recProject)
		return errors.Join(err, s2Expect(d.Descriptor != nil && d.Descriptor.Through == unrelated, "beside the pending loss, whose marker is %d, the compaction covers %+v, want it through the other loss's marker %d", needed, d.Descriptor, unrelated))
	})
}

func s2ImportedCopyCompactsByItsAnchor(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		const waited = 48 * time.Hour
		base := importBase()
		base.Caller, base.Anchor = nil, &rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 10, StoredAt: time.Now().Add(-waited).UTC()}
		publish, err := rolelease.SendCopy(base, s3MailboxStream, 0)
		if err != nil {
			return err
		}
		stored, err := w.mailbox.Publish(ctx, publish)
		if err != nil {
			return err
		}
		w.setProject(recProject, func(state *rolelease.ProjectState) { state.Floor = stored.Sequence })
		synctest.Sleep(rolelease.ExpiryWindow + rolelease.EvidenceWindow - waited)
		early, err := w.decideCompaction(recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(time.Second)
		due, err := w.decideCompaction(recProject)
		return errors.Join(err,
			s2Expect(early.Descriptor == nil, "at the evidence window's end the compaction covers %+v", early.Descriptor),
			s2Expect(due.Descriptor != nil && due.Descriptor.Through == stored.Sequence, "past the window of its anchor the imported copy is covered by %+v", due.Descriptor))
	})
}
