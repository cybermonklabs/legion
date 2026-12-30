package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

func (w *s2World) recordState(m s2Msg) rolelease.SendState {
	record, _, err := w.record(m.key)
	if err != nil {
		return ""
	}
	return record.State
}

func s2Notice(w *s2World, m s2Msg, want rolelease.ReadState) error {
	c, body, ok := w.noticeOf(m.pub)
	switch {
	case !ok:
		return fmt.Errorf("no notice of %s is stored", m.pub)
	case w.noticeCount(m.pub) != 1:
		return fmt.Errorf("%d notices of %s are stored, want one", w.noticeCount(m.pub), m.pub)
	case want != "" && body["read_state"] != string(want):
		return fmt.Errorf("the notice %s says read_state %q, want %q", c.MsgID, body["read_state"], want)
	}
	return nil
}

func s2NoNotice(w *s2World, m s2Msg) error {
	if n := w.noticeCount(m.pub); n != 0 {
		return fmt.Errorf("%d notices of %s are stored, want none", n, m.pub)
	}
	return nil
}

func s2Expired(w *s2World, m s2Msg, handled uint64, readState rolelease.ReadState) error {
	state := w.state(m.project)
	return errors.Join(
		s2Notice(w, m, readState),
		s2Expect(state.Floor == m.seq && state.Handled == handled && state.Pending == nil, "the expiry left floor %d handled %d pending %+v, want floor %d handled %d and no slot", state.Floor, state.Handled, state.Pending, m.seq, handled),
		s2Expect(w.markerCount(m.project) == 1, "%d markers of %s are stored, want one", w.markerCount(m.project), m.project),
		s2Expect(w.recordState(m) == rolelease.SendSettled, "the record is %s, not settled", w.recordState(m)),
	)
}

func (w *s2World) admitImported(ctx context.Context, project string, anchorAt time.Time) (s2Msg, error) {
	return w.importSend(ctx, project, recSender, s3Envelope, anchorAt, "")
}

func (w *s2World) importSend(ctx context.Context, project, stated, envelope string, anchorAt time.Time, stop string) (s2Msg, error) {
	w.n++
	pub := fmt.Sprintf("pub-%d", w.n)
	key := rolelease.AdmissionKey(s3Gen, rolelease.ImportedKeyHash(pub))
	record := rolelease.SendRecord{
		State: rolelease.SendAccepting, PublicationID: pub, StatedSender: stated, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
		Role: recRole, Project: project, Path: rolelease.PathCanonical, OriginSubject: s3Origin, Message: envelope, CreatedAt: time.Now().UTC(),
		Anchor: &rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 5, StoredAt: anchorAt.UTC()},
	}
	value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
	if err != nil {
		return s2Msg{}, err
	}
	batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteNewAdmission}, rolelease.CreateOp(key, value))
	if err := w.apply(ctx, &batch); err != nil {
		return s2Msg{}, err
	}
	w.byPub[pub] = key
	msg := s2Msg{key: key, pub: pub, project: project}
	if stop == "admitted" {
		return msg, nil
	}
	return w.store(ctx, msg, stop)
}

func (w *s2World) sendDaemon(ctx context.Context, project string) (s2Msg, error) {
	w.n++
	send := s3Send(fmt.Sprintf("pub-%d", w.n))
	send.Project, send.SenderKind = project, rolelease.CallerDaemon
	send.Caller = &rolelease.SendingCaller{Kind: rolelease.CallerDaemon, Identity: "daemon-1"}
	send.Notice = &rolelease.DaemonNotice{Topic: "roles.INFRA.reviewer", Summary: "a summary", Payload: "a payload", DedupeKey: fmt.Sprintf("original-%d", w.n)}
	return w.admit(ctx, s3KeyOf(send), send, "")
}

func (w *s2World) settleAll(ctx context.Context) error {
	for pub := range w.byPub {
		if err := w.settle(ctx, pub); err != nil {
			return err
		}
	}
	return nil
}

var (
	s2UnreadOverExposure = s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			d, err := plainExpiry(read, c, record, scan, now)
			if d.Write != nil {
				d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) {
					project, _ := rolelease.CopyProject(c)
					if p := l.Active.Projects[project].Pending; p != nil && p.Notice != nil {
						p.Notice.ReadState = rolelease.ReadUnread
					}
				})
			}
			return d, err
		}
	})
	s2RecomputeReadState = s2Real().with(func(i *s2Impl) {
		i.readState = func(w *s2World, n rolelease.PendingNotice) rolelease.ReadState {
			state := w.state(recProject)
			if state.Owner != nil && state.Owner.Sequence >= n.Sequence || n.Sequence <= state.UncertainThrough {
				return rolelease.ReadUnknown
			}
			return rolelease.ReadUnread
		}
	})
	s2ClaimAfterExpiry = s2Real().with(func(i *s2Impl) {
		i.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
			d, err := plainInputClaim(read, req, stored, record)
			if d.Outcome == rolelease.InputExpired {
				d = rolelease.InputClaimDecision{Outcome: rolelease.InputAuthorized}
			}
			return d, err
		}
	})
)

func s2ICV1(impl s2Impl) error {
	claimFirst := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		paused, err := w.decideExpiry(w.read(), m.copy, *w.recordOf(m.copy), time.Now())
		if err != nil || paused.Write == nil {
			return fmt.Errorf("the due expiry decided %q %v", paused.Outcome, err)
		}
		authorized, err := w.claimInput(ctx, w.inputReq(m, "attempt-1"))
		if err := s2Input("a claim while the expiry is due but uncommitted", authorized, err, rolelease.InputAuthorized); err != nil {
			return err
		}
		if err := w.apply(ctx, paused.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
			return fmt.Errorf("the paused expiry's compare-and-set after the claim answers %v, want a failed condition", err)
		}
		if _, err := w.expireCopy(ctx, m.copy); err != nil {
			return err
		}
		again, err := w.claimInput(ctx, w.inputReq(m, "attempt-2"))
		credits := w.credits
		receipt, rerr := w.receipt(ctx, w.req(m), false)
		return errors.Join(rerr,
			s2Notice(w, m, rolelease.ReadUnknown),
			s2Input("a new claim after the committed expiry", again, err, rolelease.InputExpired),
			s2Outcome("the authorized call's receipt after the expiry", receipt, rolelease.ReceiptSettled),
			s2Expect(w.credits == credits, "the receipt after the expiry earned delivery credit"),
		)
	})
	expiryFirst := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		claim, err := w.claimInput(ctx, w.inputReq(m, "attempt-1"))
		return errors.Join(s2Notice(w, m, rolelease.ReadUnread), s2Input("a claim after the expiry won", claim, err, rolelease.InputExpired))
	})
	return errors.Join(claimFirst, expiryFirst)
}

func s2ICV7(impl s2Impl) error {
	var errs []error
	for _, between := range []string{"clear", "claim", "receipt"} {
		for crash := 1; crash <= 3; crash++ {
			errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				claim, err := w.claimInput(ctx, w.inputReq(m, "attempt-1"))
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.budget = crash
				if _, err := w.expire(ctx, recProject); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the pass with %d writes ended with %v, want the crash", crash, err)
				}
				w.budget = -1
				pending := w.state(recProject).Pending
				if pending == nil || pending.Notice == nil {
					return errors.New("the committed expiry left no pending notice")
				}
				committed := *pending.Notice
				switch between {
				case "clear":
					_, err = w.clearOwner(ctx, *claim.Owner, rolelease.AttemptsJoined)
				case "claim":
					_, err = w.claimInput(ctx, w.inputReq(m, "attempt-2"))
				case "receipt":
					_, err = w.receipt(ctx, w.req(m), false)
				}
				if err != nil {
					return err
				}
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				c, _, _ := w.noticeOf(m.pub)
				return errors.Join(
					s2Expect(committed.ReadState == rolelease.ReadUnknown, "the decision froze read state %q, want unknown", committed.ReadState),
					s2Notice(w, m, rolelease.ReadUnknown),
					s2Expect(c.MsgID == rolelease.NoticeMsgID(m.pub, committed.Nonce), "after a %s and a crash at write %d the notice is %s, want %s", between, crash, c.MsgID, rolelease.NoticeMsgID(m.pub, committed.Nonce)),
				)
			}))
		}
	}
	return errors.Join(errs...)
}

func s2ICVRows() []recRow[s2Impl] {
	return []recRow[s2Impl]{{"icv1-expiry-ordering", s2ICV1}, {"icv7-frozen-notice", s2ICV7}}
}

func s2ICVFaults() []recFault[s2Impl] {
	return []recFault[s2Impl]{
		{"input-expiry-unread-over-exposure", "icv1-expiry-ordering", s2UnreadOverExposure},
		{"input-expiry-unread-over-exposure", "icv7-frozen-notice", s2UnreadOverExposure},
		{"input-notice-recomputes-read-state", "icv7-frozen-notice", s2RecomputeReadState},
	}
}

func TestUnreadRoleMessageNotifiesSenderAt72Hours(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"absent-holder", func(impl s2Impl) error {
			return s2Run(impl, false, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow - time.Second)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				if err := errors.Join(s2NoNotice(w, m), s2Expect(w.state(recProject).Floor == 0, "the floor moved before the deadline")); err != nil {
					return fmt.Errorf("a second before the deadline: %w", err)
				}
				synctest.Sleep(time.Second)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"both-adapters", func(impl s2Impl) error {
			var errs []error
			for _, side := range []string{"role_service", "listener", "return"} {
				errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
					w.change(func(a *rolelease.Active) {
						switch side {
						case "listener":
							a.Side, a.SideSeq, a.AdapterCut = rolelease.SideListener, 1, &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: 1}}
						case "return":
							a.Side, a.SideSeq, a.AdapterCut = rolelease.SideRoleService, 2, &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: 1}}
						}
					})
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					synctest.Sleep(rolelease.ExpiryWindow)
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
					if err := s2Expired(w, m, 0, rolelease.ReadUnread); err != nil {
						return fmt.Errorf("on the %s side: %w", side, err)
					}
					return nil
				}))
			}
			return errors.Join(errs...)
		}},
		{"native-gap-frame", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				predecessor, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if _, err := w.send(ctx, s2Bravo, ""); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				marker := w.findMarker(ctx, recProject, rolelease.PendingNotice{Digest: m.copy.Digest.String(), Sequence: m.seq, Reason: rolelease.NoticeExpired, EvidenceStreamID: s3MailboxStream})
				if marker == nil {
					return errors.New("the expiry stored no marker under its stable identity")
				}
				return errors.Join(s2Expired(w, m, 0, rolelease.ReadUnread),
					s2GapFrame(*marker, predecessor.seq, native.GapKindExpired, m.seq))
			})
		}},
		{"storage-and-withholding-supply-no-receipt", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, s2Bravo, "")
				if err != nil {
					return err
				}
				read, err := rolelease.FilterRead(rolelease.ReadPathLivePush, succScope(recProject), rolelease.Read{Copies: w.mailbox.Stored()})
				if err != nil {
					return err
				}
				if len(read.Withheld) != 1 {
					return fmt.Errorf("the live push withheld %d copies, want the BRAVO copy", len(read.Withheld))
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, s2Bravo); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
	}
	early := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			return plainExpiry(read, c, record, scan, now.Add(time.Second))
		}
	})
	conditionOnly := s2Real().with(func(i *s2Impl) {
		i.bindGap = func(p rolelease.Publish, predecessor uint64) (rolelease.Publish, error) {
			return p.WithExpectedLastSubjectSequence(predecessor), nil
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"notify before the fixed deadline", "absent-holder", early},
		{"condition-the-marker-without-stored-predecessor-evidence", "native-gap-frame", conditionOnly},
	})
}

func TestLiveHolderUnreadRoleMessageNotifiesSenderAt72Hours(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"live-holder", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				w.presence.Heartbeat(s2Holder, s2Proc, time.Now())
				read, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				unread, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(71 * time.Hour)
				w.presence.Heartbeat(s2Holder, s2Proc, time.Now())
				if d, err := w.receipt(ctx, w.req(read), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
					return fmt.Errorf("the receipt at hour 71 answers %q %v", d.Outcome, err)
				}
				synctest.Sleep(time.Hour)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				holder := w.lease().Active.Holder
				return errors.Join(
					s2Expired(w, unread, read.seq, rolelease.ReadUnread),
					s2NoNotice(w, read),
					s2Expect(holder != nil && holder.Session == s2Holder, "the live holder lost the role"),
				)
			})
		}},
	}
	waitForHolder := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			if lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value); err == nil && lease.Active.Holder != nil {
				return rolelease.ExpiryDecision{Outcome: rolelease.ExpiryNotDue}, nil
			}
			return plainExpiry(read, c, record, scan, now)
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{{"wait for a live holder before the expiry", "live-holder", waitForHolder}})
}

func TestReadRoleMessageSendsNoExpiryNotice(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"receipt-at-hour-71", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(71 * time.Hour)
				if _, err := w.receipt(ctx, w.req(m), false); err != nil {
					return err
				}
				for range 2 {
					synctest.Sleep(rolelease.ExpiryWindow)
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
				}
				return errors.Join(
					s2NoNotice(w, m),
					s2Expect(w.markerCount(recProject) == 0 && w.state(recProject).Floor == 0, "the read message got a marker or a floor"),
					s2Expect(w.recordState(m) == rolelease.SendSettled, "the read message's record is %s, not settled", w.recordState(m)),
				)
			})
		}},
	}
	notifyRead := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			read = rewriteRead(read, func(l *rolelease.Lease) {
				project, _ := rolelease.CopyProject(c)
				state := l.Active.Projects[project]
				state.Handled = 0
				l.Active.Projects[project] = state
			})
			return plainExpiry(read, c, record, scan, now)
		}
		i.scan = func(w *s2World, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
			scan.Next = min(scan.Next, 1)
			return w.scanPage(ctx, scan)
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{{"notify after a committed handled receipt", "receipt-at-hour-71", notifyRead}})
}

func TestRoleExpiryRecordClearsAfterReceiptOrNotice(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"receipt-clears", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if _, err := w.receipt(ctx, w.req(m), false); err != nil {
					return err
				}
				return s2Expect(w.recordState(m) == rolelease.SendSettled, "after the receipt the record is %s", w.recordState(m))
			})
		}},
		{"notice-clears", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"wake-pending-end", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "wake")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				record, _, _ := w.record(m.key)
				if err := errors.Join(
					s2Expect(w.markerCount(recProject) == 1, "the marker was not stored after the expiry decision"),
					s2NoNotice(w, m),
					s2Expect(record.State == rolelease.SendStored && record.WakePending, "at the expiry the record is %s with wake pending %t", record.State, record.WakePending),
				); err != nil {
					return err
				}
				synctest.Sleep(rolelease.OldRecordAge - rolelease.ExpiryWindow + time.Minute)
				_, read, _ := w.record(m.key)
				batch, err := impl.endOld(m.key, read, time.Now())
				if err != nil {
					return err
				}
				if err := w.apply(ctx, batch); err != nil {
					return err
				}
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				record, _, _ = w.record(m.key)
				if err := errors.Join(
					s2NoNotice(w, m),
					s2Expect(record.State == rolelease.SendStored && record.WakePending, "past 73 hours with its wake pending the record is %s", record.State),
				); err != nil {
					return err
				}
				if err := w.wake(ctx, m.key); err != nil {
					return err
				}
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"held-notice", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "wake")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				if err := s2NoNotice(w, m); err != nil {
					return fmt.Errorf("a pass whose start read showed the wake pending: %w", err)
				}
				start := w.startRead(recProject, *w.state(recProject).Pending)
				if err := w.wake(ctx, m.key); err != nil {
					return err
				}
				if _, err := w.drainFrom(ctx, recProject, start); err != nil {
					return err
				}
				if err := s2NoNotice(w, m); err != nil {
					return fmt.Errorf("a pass that started before the wake cleared: %w", err)
				}
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				landed := w.journal.Landed()
				wake := slices.IndexFunc(landed, func(l leasetest.Landed) bool { return l.Subject == s3WakeSubject })
				notice := slices.IndexFunc(landed, func(l leasetest.Landed) bool { return l.Subject == s2NoticeTopic })
				return errors.Join(s2Expired(w, m, 0, rolelease.ReadUnread), s2Expect(wake >= 0 && wake < notice, "the notice landed at %d and the wake at %d", notice, wake))
			})
		}},
	}
	endAtExpiry := s2Real().with(func(i *s2Impl) {
		i.expire = func(w *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			d, err := plainExpiry(read, c, record, scan, now)
			if d.Write != nil {
				key := w.byPub[c.PublicationID]
				_, entry, _ := w.record(key)
				ended := record
				ended.State = rolelease.SendSettled
				value, _ := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &ended})
				batch := rolelease.NewBatch(d.Write.Bucket, d.Write.Kinds, append(slices.Clone(d.Write.Ops), rolelease.UpdateOp(key, value, entry.Revision))...)
				d.Write = &batch
			}
			return d, err
		}
	})
	endAt73 := s2Real().with(func(i *s2Impl) {
		i.endOld = func(key string, read rolelease.Entry, now time.Time) (*rolelease.Batch, error) {
			r, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if err != nil || r.Send == nil {
				return nil, err
			}
			ended := *r.Send
			ended.State, ended.Copy, ended.Answer = rolelease.SendEnded, nil, &rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonLost}
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &ended})
			if err != nil {
				return nil, err
			}
			batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.UpdateOp(key, value, read.Revision))
			return &batch, nil
		}
	})
	sendWhilePending := s2Real().with(func(i *s2Impl) {
		i.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
			p.Start.WakePending = false
			return rolelease.NextNoticeStep(slot, p)
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"end a record whose wake is pending at the expiry", "wake-pending-end", endAtExpiry},
		{"end a record whose wake is pending by the old-record rule at 73 hours", "wake-pending-end", endAt73},
		{"send the notice while the pass's start read shows the wake mark set", "held-notice", sendWhilePending},
	})
}

func TestReceiptThenCrashBeforeSettleSendsNoNotice(t *testing.T) {
	rows := append([]recRow[s2Impl]{
		{"crash-around-the-receipt", func(impl s2Impl) error {
			var errs []error
			for _, crash := range []string{"before-the-compare-and-set", "after-the-compare-and-set"} {
				errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					d, err := impl.receipt(w, w.read(), w.req(m), w.evidence(ctx, m.seq), rolelease.PrefixScan{})
					if err != nil || d.Outcome != rolelease.ReceiptCommitted {
						return fmt.Errorf("the receipt decided %q %v", d.Outcome, err)
					}
					if crash == "after-the-compare-and-set" {
						if err := w.apply(ctx, d.Write); err != nil {
							return err
						}
					}
					synctest.Sleep(rolelease.ExpiryWindow)
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
					if err := w.settleAll(ctx); err != nil {
						return err
					}
					if crash == "after-the-compare-and-set" {
						return errors.Join(s2NoNotice(w, m), s2Expect(w.recordState(m) == rolelease.SendSettled, "the pass left the read message's record %s", w.recordState(m)))
					}
					if err := s2Expired(w, m, 0, rolelease.ReadUnread); err != nil {
						return fmt.Errorf("the unread message after a crash %s: %w", crash, err)
					}
					return nil
				}))
			}
			return errors.Join(errs...)
		}},
	}, s2ICVRows()...)
	settleFirst := s2Real().with(func(i *s2Impl) {
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := receiptOn(read, req, e, scan)
			if d.Outcome == rolelease.ReceiptCommitted && e.Record != nil {
				key := w.byPub[req.PublicationID]
				_, entry, _ := w.record(key)
				settled := *e.Record
				settled.State = rolelease.SendSettled
				value, _ := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &settled})
				if _, err := w.leases.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.UpdateOp(key, value, entry.Revision))); err != nil {
					return d, err
				}
			}
			return d, err
		}
	})
	recRunRows(t, s2Real(), rows, append([]recFault[s2Impl]{
		{"settle the record before the receipt's compare-and-set, then kill", "crash-around-the-receipt", settleFirst},
	}, s2ICVFaults()...))
}

func TestStaleReceiptSettlesNothing(t *testing.T) {
	rows := append([]recRow[s2Impl]{
		{"stale-pair", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				stale := w.req(m)
				if err := w.takeOver(ctx, "ses-b", "proc-b", 2); err != nil {
					return err
				}
				before := w.lease()
				d, err := w.receipt(ctx, stale, false)
				if err != nil {
					return err
				}
				if err := errors.Join(
					s2Outcome("the former holder's receipt", d, rolelease.ReceiptOtherHolder),
					s2Expect(w.lease().Active.Projects[recProject] == before.Active.Projects[recProject], "the stale receipt moved the project"),
					s2Expect(w.recordState(m) == rolelease.SendStored, "the stale receipt settled the record: %s", w.recordState(m)),
				); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"forwarding-is-no-receipt", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if err := impl.forward(w, ctx, m); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
	}, s2ICVRows()...)
	settleStale := s2Real().with(func(i *s2Impl) {
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			read = rewriteRead(read, func(l *rolelease.Lease) {
				taken := holderIn(rolelease.Holder{Session: req.Session, ClientInstanceID: req.ClientInstanceID, ClaimedAt: l.Active.Holder.ClaimedAt}, 1)
				l.Active.Holder, l.Active.Pair = &taken, req.Pair
			})
			return receiptOn(read, req, e, scan)
		}
	})
	forwardAsReceipt := s2Real().with(func(i *s2Impl) {
		i.forward = func(w *s2World, ctx context.Context, m s2Msg) error {
			if _, err := plainDelivery(w.lease(), m.copy, w.recordOf(m.copy)); err != nil {
				return err
			}
			_, err := w.receipt(ctx, w.req(m), false)
			return err
		}
	})
	recRunRows(t, s2Real(), rows, append([]recFault[s2Impl]{
		{"settle a stale receipt", "stale-pair", settleStale},
		{"treat forwarding as a receipt", "forwarding-is-no-receipt", forwardAsReceipt},
	}, s2ICVFaults()...))
}

func TestReceiptAndExpiryDecisionRaceHaveOneResult(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"race-100", func(impl s2Impl) error {
			for run := range 100 {
				if err := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					synctest.Sleep(rolelease.ExpiryWindow)
					read := w.read()
					receipt, err := impl.receipt(w, read, w.req(m), w.evidence(ctx, m.seq), rolelease.PrefixScan{})
					if err != nil {
						return err
					}
					expiry, err := w.decideExpiry(read, m.copy, *w.recordOf(m.copy), time.Now())
					if err != nil {
						return err
					}
					applies := []*rolelease.Batch{receipt.Write, expiry.Write}
					if run%2 == 1 {
						slices.Reverse(applies)
					}
					var landed int
					if run%3 == 0 {
						var mu sync.Mutex
						var wg sync.WaitGroup
						for _, b := range applies {
							wg.Go(func() {
								if w.apply(ctx, b) == nil {
									mu.Lock()
									landed++
									mu.Unlock()
								}
							})
						}
						wg.Wait()
					} else {
						for _, b := range applies {
							if w.apply(ctx, b) == nil {
								landed++
							}
						}
					}
					if _, err := w.drain(ctx, recProject); err != nil {
						return err
					}
					state := w.state(recProject)
					receiptWon := state.Handled == m.seq && state.Floor == 0 && w.noticeCount(m.pub) == 0
					expiryWon := state.Floor == m.seq && state.Handled == 0 && w.noticeCount(m.pub) == 1
					return s2Expect(landed == 1 && receiptWon != expiryWon, "run %d: %d writes landed, leaving handled %d floor %d and %d notices", run, landed, state.Handled, state.Floor, w.noticeCount(m.pub))
				}); err != nil {
					return err
				}
			}
			return nil
		}},
		{"expiry-raises-only-floor", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.budget = 1
				if _, err := w.expire(ctx, recProject); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the pass with one write ended with %v", err)
				}
				state := w.state(recProject)
				p := state.Pending
				return errors.Join(
					s2Expect(state.Floor == m.seq && state.Handled == 0, "the expiry decision left floor %d handled %d", state.Floor, state.Handled),
					s2Expect(p != nil && p.Notice != nil && p.Notice.PublicationID == m.pub && p.Notice.Reason == rolelease.NoticeExpired && len(p.Notice.Nonce) == 32, "the expiry installed %+v", p),
				)
			})
		}},
		{"crash-at-every-boundary", func(impl s2Impl) error {
			for budget := 1; budget <= 4; budget++ {
				if err := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					synctest.Sleep(rolelease.ExpiryWindow)
					w.budget = budget
					if _, err := w.expire(ctx, recProject); err != nil && !errors.Is(err, errS3Crash) {
						return err
					}
					w.budget = -1
					var nonce string
					if p := w.state(recProject).Pending; p != nil {
						nonce = p.Notice.Nonce
					}
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
					c, _, _ := w.noticeOf(m.pub)
					return errors.Join(s2Expired(w, m, 0, rolelease.ReadUnread),
						s2Expect(nonce == "" || c.MsgID == rolelease.NoticeMsgID(m.pub, nonce), "after a crash at write %d the notice is %s, want the nonce %s", budget, c.MsgID, nonce))
				}); err != nil {
					return err
				}
			}
			return nil
		}},
		{"unverified-duplicate", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				other, err := w.send(ctx, s2Bravo, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.mailbox.DuplicateOnce(other.seq)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"preempted-notice-id", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.budget = 1
				if _, err := w.expire(ctx, recProject); !errors.Is(err, errS3Crash) {
					return err
				}
				w.budget = -1
				first := w.state(recProject).Pending.Notice.Nonce
				if _, err := w.notes.Publish(ctx, rolelease.Publish{Subject: "notifications.agent.ses_02sender", MsgID: rolelease.NoticeMsgID(m.pub, first), Body: []byte("{}")}); err != nil {
					return err
				}
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				c, _, _ := w.noticeOf(m.pub)
				landed := w.journal.Landed()
				slot := slices.IndexFunc(landed, func(l leasetest.Landed) bool {
					return slices.Contains(l.Kinds, rolelease.WritePendingSlot) && !slices.Contains(l.Kinds, rolelease.WriteFloor)
				})
				notice := slices.IndexFunc(landed, func(l leasetest.Landed) bool { return l.Subject == s2NoticeTopic })
				return errors.Join(
					s2Expect(c.Subject == s2NoticeTopic && c.MsgID != rolelease.NoticeMsgID(m.pub, first), "the notice %s on %s kept the pre-empted id", c.MsgID, c.Subject),
					s2Expect(slot >= 0 && slot < notice, "the nonce's compare-and-set landed at %d and the notice at %d", slot, notice),
				)
			})
		}},
		{"receipts-never-clear-slot", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m1, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				m2, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.notes.SetMaxBytes(w.notes.StoredBytes())
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				if d, err := w.receipt(ctx, w.req(m2), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
					return fmt.Errorf("the later receipt answers %q %v", d.Outcome, err)
				}
				if p := w.state(recProject).Pending; p == nil || p.Notice == nil || p.Notice.Sequence != m1.seq {
					return fmt.Errorf("the receipt left the pending slot %+v, want m1's notice", p)
				}
				w.notes.SetMaxBytes(0)
				if _, err := w.drain(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m1, m2.seq, rolelease.ReadUnread)
			})
		}},
		{"icv1-expiry-ordering", s2ICV1},
		{"icv7-frozen-notice", s2ICV7},
	}
	outsideCAS := s2Real().with(func(i *s2Impl) {
		i.expire = func(w *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			d, err := plainExpiry(read, c, record, scan, now)
			if d.Write != nil {
				decision := d.Write
				project, _ := rolelease.CopyProject(c)
				decided := d.Lease.Active.Projects[project]
				w.applyHook = func(b *rolelease.Batch) *rolelease.Batch {
					if b != decision {
						return b
					}
					lease := w.lease()
					state := lease.Active.Projects[project]
					state.Floor, state.Pending = decided.Floor, decided.Pending
					lease.Active.Projects[project] = state
					value, err := rolelease.EncodeLease(lease)
					if err != nil {
						panic(err)
					}
					put := rolelease.NewBatch(b.Bucket, b.Kinds, rolelease.UpdateOp(w.key, value, w.revision()))
					return &put
				}
			}
			return d, err
		}
	})
	raiseHandled := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			d, err := plainExpiry(read, c, record, scan, now)
			if d.Write != nil {
				d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) {
					project, _ := rolelease.CopyProject(c)
					state := l.Active.Projects[project]
					state.Handled = c.Sequence
					l.Active.Projects[project] = state
				})
			}
			return d, err
		}
	})
	recRunRows(t, s2Real(), rows, append([]recFault[s2Impl]{
		{"decide expiry outside the lease compare-and-set", "race-100", outsideCAS},
		{"advance handled position at expiry", "expiry-raises-only-floor", raiseHandled},
		{"input-claim-after-expiry", "icv1-expiry-ordering", s2ClaimAfterExpiry},
	}, s2ICVFaults()...))
}

func TestExpiryDeadlineComesFromStoredTime(t *testing.T) {
	rows := append([]recRow[s2Impl]{
		{"deadline-row", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "admitted")
				if err != nil {
					return err
				}
				synctest.Sleep(2 * time.Hour)
				if m, err = w.store(ctx, m, ""); err != nil {
					return err
				}
				synctest.Sleep(70 * time.Hour)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				if err := s2NoNotice(w, m); err != nil {
					return fmt.Errorf("72 hours after the record's creation, 70 after the store: %w", err)
				}
				synctest.Sleep(2 * time.Hour)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"imported-anchor", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.admitImported(ctx, recProject, time.Now().Add(-10*time.Hour))
				if err != nil {
					return err
				}
				synctest.Sleep(62*time.Hour - time.Second)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				if err := s2NoNotice(w, m); err != nil {
					return fmt.Errorf("a second before the anchor's deadline: %w", err)
				}
				synctest.Sleep(time.Second)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"holder-and-cut-times", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(30 * time.Hour)
				released, err := rolelease.DecideRelease(ctx, w.read(), laneRelease(s2Holder, s2Proc, w.lease().Active.Pair), w.presence)
				if err != nil {
					return err
				}
				if err := w.apply(ctx, released.Write); err != nil {
					return err
				}
				synctest.Sleep(20 * time.Hour)
				w.change(func(a *rolelease.Active) {
					a.Side, a.SideSeq, a.AdapterCut = rolelease.SideListener, 1, &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: m.seq}}
				})
				synctest.Sleep(22*time.Hour - time.Second)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				if err := s2NoNotice(w, m); err != nil {
					return err
				}
				synctest.Sleep(time.Second)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, "")
			})
		}},
	}, s2ICVRows()...)
	creationTime := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			now = now.Add(c.StoredAt.Sub(record.CreatedAt))
			return plainExpiry(read, c, record, scan, now)
		}
	})
	importTime := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			record.Anchor = nil
			return plainExpiry(read, c, record, scan, now)
		}
	})
	recRunRows(t, s2Real(), rows, append([]recFault[s2Impl]{
		{"take the deadline from the record's creation time", "deadline-row", creationTime},
		{"use the import time as the deadline", "imported-anchor", importTime},
	}, s2ICVFaults()...))
}

func s2ClearSlot(read rolelease.LeaseRead, project string) (*rolelease.Batch, error) {
	lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
	if err != nil {
		return nil, err
	}
	state := lease.Active.Projects[project]
	state.Pending = nil
	lease.Active.Projects[project] = state
	return leaseBatch(read, rolelease.WritePendingSlot, lease)
}

func s2ClearAlone(impl s2Impl) s2Impl {
	return impl.with(func(i *s2Impl) {
		i.clearNotice = func(read rolelease.LeaseRead, project string, _ rolelease.PendingNotice, _ rolelease.NoticeProgress, _ rolelease.DecidedRecord) (*rolelease.Batch, error) {
			return s2ClearSlot(read, project)
		}
		i.clearRefusal = func(read rolelease.LeaseRead, project string, _ rolelease.PendingRefusal, _ rolelease.RefusalProgress, _ rolelease.DecidedRecord) (*rolelease.Batch, error) {
			return s2ClearSlot(read, project)
		}
	})
}

func s2ReplaceNonceAtStart(w *s2World, ctx context.Context, project string) error {
	p := w.state(project).Pending
	if p == nil || p.Notice == nil {
		return nil
	}
	batch, _, err := rolelease.ReplacePendingNonce(w.read(), project, p.Notice.Nonce, w.decided(*p))
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func s2Decided(ctx context.Context, w *s2World, refused bool, stop string) (s2Msg, error) {
	m, err := w.send(ctx, recProject, stop)
	if err != nil {
		return m, err
	}
	if refused {
		d, err := w.refuse(ctx, w.req(m), false)
		return m, s2Installed(w, d, err, m)
	}
	synctest.Sleep(rolelease.ExpiryWindow)
	w.budget = 1
	if _, err := w.expire(ctx, recProject); !errors.Is(err, errS3Crash) {
		return m, fmt.Errorf("the pass ended with %v, want a crash after the decision", err)
	}
	w.budget = -1
	return m, nil
}

func s2ClearedAndSettled(w *s2World, m s2Msg) error {
	return errors.Join(
		s2Notice(w, m, ""),
		s2Expect(w.state(recProject).Pending == nil && w.recordState(m) == rolelease.SendSettled, "the slot holds %+v and the record is %s, want the slot cleared and the record settled", w.state(recProject).Pending, w.recordState(m)),
	)
}

func s2EachDecision(impl s2Impl, stop string, check func(ctx context.Context, w *s2World, m s2Msg) error) error {
	var errs []error
	for _, refused := range []bool{false, true} {
		if err := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			m, err := s2Decided(ctx, w, refused, stop)
			if err != nil {
				return err
			}
			return check(ctx, w, m)
		}); err != nil {
			errs = append(errs, fmt.Errorf("refused %t: %w", refused, err))
		}
	}
	return errors.Join(errs...)
}

func s2ClearSettles(ctx context.Context, w *s2World, m s2Msg) error {
	w.impl.settle = func(*s2World, string, rolelease.Entry, rolelease.Lease) (rolelease.SendRecord, rolelease.Batch, error) {
		return rolelease.SendRecord{}, rolelease.Batch{}, errS3Crash
	}
	_, err := w.drain(ctx, recProject)
	return errors.Join(err, s2ClearedAndSettled(w, m))
}

func s2ClearsWithItsRecord(b *rolelease.Batch) bool {
	return len(b.Ops) == 2 && (b.Kinds[0] == rolelease.WritePendingSlot || b.Kinds[0] == rolelease.WriteRefusalClear)
}

func s2ClearAnswerLost(ctx context.Context, w *s2World, m s2Msg) error {
	w.applyHook = func(b *rolelease.Batch) *rolelease.Batch {
		if s2ClearsWithItsRecord(b) {
			w.leases.LoseNextAnswer()
		}
		return b
	}
	if _, err := w.drain(ctx, recProject); !errors.Is(err, rolelease.ErrAnswerLost) {
		return fmt.Errorf("the pass answers %v, want the clear's lost answer", err)
	}
	w.applyHook = nil
	landed := len(w.journal.Landed())
	_, err := w.drain(ctx, recProject)
	return errors.Join(err, s2ClearedAndSettled(w, m),
		s2Expect(len(w.journal.Landed()) == landed, "the resumed pass wrote %d times after a clear that landed", len(w.journal.Landed())-landed))
}

func s2ClearRaced(ctx context.Context, w *s2World, m s2Msg) error {
	raced := false
	w.applyHook = func(b *rolelease.Batch) *rolelease.Batch {
		if s2ClearsWithItsRecord(b) && !raced {
			raced = true
			_, read, _ := w.record(m.key)
			w.leases.Put(m.key, read.Value)
		}
		return b
	}
	if _, err := w.drain(ctx, recProject); err != nil {
		return err
	}
	if slot := w.state(recProject).Pending; !raced || slot == nil || w.recordState(m) != rolelease.SendStored {
		return fmt.Errorf("after another write to the record the slot holds %+v and the record is %s, want both as they were", slot, w.recordState(m))
	}
	_, err := w.drain(ctx, recProject)
	return errors.Join(err, s2ClearedAndSettled(w, m))
}

func s2ClearWaitsForWake(ctx context.Context, w *s2World, m s2Msg) error {
	p, err := w.noticePublish(*w.state(recProject).Pending)
	if err != nil {
		return err
	}
	if _, err := w.notes.Publish(ctx, p); err != nil {
		return err
	}
	if _, err := w.drain(ctx, recProject); err != nil {
		return err
	}
	if slot := w.state(recProject).Pending; slot == nil || w.recordState(m) != rolelease.SendStored {
		return fmt.Errorf("with the wake pending the slot holds %+v and the record is %s, want both kept", slot, w.recordState(m))
	}
	if err := w.wake(ctx, m.key); err != nil {
		return err
	}
	_, err = w.drain(ctx, recProject)
	return errors.Join(err, s2ClearedAndSettled(w, m))
}

func s2TerminalClear(impl s2Impl) error {
	var errs []error
	for _, state := range []rolelease.SendState{rolelease.SendEnded, rolelease.SendSettled} {
		if err := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			var m s2Msg
			var err error
			if state == rolelease.SendEnded {
				if m, err = w.send(ctx, recProject, "admitted"); err != nil {
					return err
				}
				synctest.Sleep(rolelease.OldRecordAge)
				end, err := w.impl.endOld(m.key, w.entry(m.key), time.Now())
				if err := errors.Join(err, w.apply(ctx, end)); err != nil {
					return err
				}
				loss, err := w.impl.owed(w.read(), m.key, w.entry(m.key), rolelease.PrefixScan{}, s3MailboxStream)
				if err := errors.Join(err, w.apply(ctx, loss.Write)); err != nil {
					return err
				}
			} else if m, err = s2Decided(ctx, w, false, ""); err != nil {
				return err
			}
			record, _, err := w.record(m.key)
			if err != nil {
				return err
			}
			slot := *w.state(recProject).Pending
			record.State, record.WakePending, record.WakeID = state, true, s3Hex(0x7777)
			if state == rolelease.SendSettled {
				record.Decision = &rolelease.SendDecision{Reason: slot.Notice.Reason, Nonce: slot.Notice.Nonce, ReadState: slot.Notice.ReadState, Owed: true}
			}
			value, err := rolelease.EncodeAdmissionRecord(m.key, rolelease.AdmissionRecord{Send: &record})
			if err != nil {
				return err
			}
			w.leases.Put(m.key, value)
			p, err := w.noticePublish(slot)
			if err != nil {
				return err
			}
			if _, err := w.notes.Publish(ctx, p); err != nil {
				return err
			}
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			if entry, _ := w.leases.Peek(m.key); w.state(recProject).Pending == nil || string(entry.Value) != string(value) {
				return fmt.Errorf("with the wake pending the slot holds %+v and the record is %s, want both kept", w.state(recProject).Pending, entry.Value)
			}
			if err := w.wake(ctx, m.key); err != nil {
				return err
			}
			raced := false
			w.applyHook = func(b *rolelease.Batch) *rolelease.Batch {
				if len(b.Kinds) > 0 && b.Kinds[0] == rolelease.WritePendingSlot && !raced {
					raced = true
					_, read, _ := w.record(m.key)
					w.leases.Put(m.key, read.Value)
				}
				return b
			}
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			if !raced || w.state(recProject).Pending == nil {
				return fmt.Errorf("after another write to the record the slot holds %+v, want it kept", w.state(recProject).Pending)
			}
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			cleared, _, err := w.record(m.key)
			return errors.Join(err, s2Notice(w, m, ""),
				s2Expect(w.state(recProject).Pending == nil && cleared.State == state && cleared.Decision != nil && !cleared.Decision.Owed && cleared.Decision.Nonce == slot.Notice.Nonce,
					"the slot holds %+v and the record is %s with the decision %+v, want the slot cleared and the decision complete", w.state(recProject).Pending, cleared.State, cleared.Decision))
		}); err != nil {
			errs = append(errs, fmt.Errorf("a %s record: %w", state, err))
		}
	}
	return errors.Join(errs...)
}

func s2ClearBesideAnotherMessage(ctx context.Context, w *s2World, m s2Msg) error {
	w.mailbox.Recreate(rcNewStream)
	w.change(func(a *rolelease.Active) {
		state := a.Projects[recProject]
		state.StreamID = rcNewStream
		if n := state.Pending.Notice; n != nil {
			n.EvidenceStreamID = rcNewStream
		}
		a.Projects[recProject] = state
	})
	other, err := w.send(ctx, s2Bravo, "")
	if err != nil {
		return err
	}
	if other.seq != m.seq {
		return fmt.Errorf("the new history's first message is at %d, want the reused sequence %d", other.seq, m.seq)
	}
	_, err = w.drain(ctx, recProject)
	return errors.Join(err, s2ClearedAndSettled(w, m), s2Expect(w.recordState(other) == rolelease.SendStored, "the message at the reused sequence is %s", w.recordState(other)))
}

func s2ClearNeedsItsRecord(ctx context.Context, w *s2World, m s2Msg) error {
	other, err := w.send(ctx, recProject, "")
	if err != nil {
		return err
	}
	_, read, err := w.record(other.key)
	if err != nil {
		return err
	}
	wrong, real := rolelease.DecidedRecord{Key: other.key, Read: read}, w.impl
	w.impl = real.with(func(i *s2Impl) {
		i.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, _ rolelease.DecidedRecord) (*rolelease.Batch, error) {
			return real.clearNotice(read, project, n, p, wrong)
		}
		i.clearRefusal = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, _ rolelease.DecidedRecord) (*rolelease.Batch, error) {
			return real.clearRefusal(read, project, r, p, wrong)
		}
	})
	if _, err := w.drain(ctx, recProject); !errors.Is(err, rolelease.ErrInvalidRequest) || w.state(recProject).Pending == nil {
		return fmt.Errorf("the clear with the record at %s answers %v and leaves the slot %+v, want a refusal", wrong.Key, err, w.state(recProject).Pending)
	}
	w.impl = real
	_, err = w.drain(ctx, recProject)
	return errors.Join(err, s2ClearedAndSettled(w, m), s2Expect(w.recordState(other) == rolelease.SendStored, "the other record is %s", w.recordState(other)))
}

func TestPendingNoticeSurvivesCrashBeforePublish(t *testing.T) {
	crashThenRestart := func(w *s2World, ctx context.Context, project string, budget int) (string, error) {
		w.budget = budget
		if _, err := w.expire(ctx, project); !errors.Is(err, errS3Crash) {
			return "", fmt.Errorf("the pass with %d writes ended with %v, want the crash", budget, err)
		}
		w.budget = -1
		p := w.state(project).Pending
		if p == nil || p.Notice == nil {
			return "", fmt.Errorf("the crash after the decision left no pending notice")
		}
		nonce := p.Notice.Nonce
		_, err := w.expire(ctx, project)
		return nonce, err
	}
	rows := append([]recRow[s2Impl]{
		{"crash-after-decision", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.budget = 1
				if _, err := w.expire(ctx, recProject); err != nil && !errors.Is(err, errS3Crash) {
					return err
				}
				w.budget = -1
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"clear-settles-the-record", func(impl s2Impl) error { return s2EachDecision(impl, "", s2ClearSettles) }},
		{"clear-answer-lost", func(impl s2Impl) error { return s2EachDecision(impl, "", s2ClearAnswerLost) }},
		{"clear-raced-by-the-record", func(impl s2Impl) error { return s2EachDecision(impl, "", s2ClearRaced) }},
		{"clear-beside-another-message-at-its-sequence", func(impl s2Impl) error { return s2EachDecision(impl, "", s2ClearBesideAnotherMessage) }},
		{"clear-needs-its-record", func(impl s2Impl) error { return s2EachDecision(impl, "", s2ClearNeedsItsRecord) }},
		{"clear-waits-for-the-wake", func(impl s2Impl) error { return s2EachDecision(impl, "wake", s2ClearWaitsForWake) }},
		{"clear-of-a-terminal-record", s2TerminalClear},
		{"complete-id-replay", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := w.sendDaemon(ctx, s2Bravo)
				if err != nil {
					return err
				}
				if _, err := w.notes.Publish(ctx, rolelease.Publish{Subject: "notifications.agent.ses_02sender", MsgID: m.pub, Body: []byte("{}")}); err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				sessionNonce, err := crashThenRestart(w, ctx, recProject, 2)
				if err != nil {
					return err
				}
				daemonNonce, err := crashThenRestart(w, ctx, s2Bravo, 3)
				if err != nil {
					return err
				}
				session, body, _ := w.noticeOf(m.pub)
				daemon, _, _ := w.noticeOf(d.pub)
				id := rolelease.NoticeMsgID(m.pub, sessionNonce)
				return errors.Join(
					s2Notice(w, m, ""), s2Notice(w, d, ""),
					s2Expect(session.MsgID == id && body["event_id"] == id && body["dedupe_key"] == id, "the session notice %s carries %v, want the complete id %s", session.MsgID, body, id),
					s2Expect(daemon.Subject == s2DaemonTopic && daemon.MsgID == rolelease.NoticeMsgID(d.pub, daemonNonce), "the daemon notice is %s on %s", daemon.MsgID, daemon.Subject),
				)
			})
		}},
		{"retained-original-identity", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				d, err := w.sendDaemon(ctx, recProject)
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				nonce, err := crashThenRestart(w, ctx, recProject, 2)
				if err != nil {
					return err
				}
				record, _, _ := w.record(d.key)
				c, body, _ := w.noticeOf(d.pub)
				return errors.Join(
					s2Notice(w, d, ""),
					s2Expect(c.MsgID == rolelease.NoticeMsgID(d.pub, nonce), "the daemon notice's id is %s", c.MsgID),
					s2Expect(body["dedupe_key"] == record.Notice.DedupeKey, "the daemon notice's body keeps dedupe key %q, want the original %q", body["dedupe_key"], record.Notice.DedupeKey),
				)
			})
		}},
		{"full-lease-expiry", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.leases.SetMaxBytes(w.leases.StoredBytes())
				for range 2 {
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
					state := w.state(recProject)
					if err := errors.Join(
						s2Expect(state.Floor == 0 && state.Pending == nil, "at the full lease stream the expiry left floor %d slot %+v", state.Floor, state.Pending),
						s2Expect(w.markerCount(recProject) == 0, "a marker was stored before the decision"), s2NoNotice(w, m),
					); err != nil {
						return err
					}
				}
				w.leases.SetMaxBytes(0)
				if err := w.flush(ctx); err != nil {
					return err
				}
				if p := w.state(recProject).Pending; p == nil || p.Notice == nil || p.Notice.Sequence != m.seq {
					return fmt.Errorf("once room freed the waiting decision left the slot %+v", p)
				}
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"full-mailbox-marker", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.mailbox.SetMaxBytes(w.mailbox.StoredBytes())
				for range 2 {
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
					if p := w.state(recProject).Pending; p == nil || w.markerCount(recProject) != 0 || w.noticeCount(m.pub) != 0 {
						return fmt.Errorf("at the full mailbox the slot is %+v with %d markers and %d notices", p, w.markerCount(recProject), w.noticeCount(m.pub))
					}
				}
				w.mailbox.SetMaxBytes(0)
				w.mailbox.LoseNextAnswer()
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				marker := w.findMarker(ctx, recProject, rolelease.PendingNotice{Digest: m.copy.Digest.String(), Sequence: m.seq, Reason: rolelease.NoticeExpired, EvidenceStreamID: s3MailboxStream})
				return errors.Join(s2Expired(w, m, 0, rolelease.ReadUnread),
					s2Expect(marker != nil && marker.MsgID == rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeExpired), "the marker is %+v, want the id %s", marker, rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeExpired)),
					s2Expect(marker != nil && s2Header(*marker, native.HeaderNatsTTL) == native.RoleCopyTTL, "the stored expiry marker is %+v, want Nats-TTL never", marker))
			})
		}},
		{"full-notifications-notice", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.notes.SetMaxBytes(w.notes.StoredBytes())
				for range 2 {
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
					if p := w.state(recProject).Pending; p == nil || w.markerCount(recProject) != 1 || w.noticeCount(m.pub) != 0 {
						return fmt.Errorf("at the full notifications stream the slot is %+v with %d markers and %d notices", p, w.markerCount(recProject), w.noticeCount(m.pub))
					}
				}
				nonce := w.state(recProject).Pending.Notice.Nonce
				w.notes.SetMaxBytes(0)
				w.notes.LoseNextAnswer()
				w.budget = 1
				if _, err := w.expire(ctx, recProject); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the pass that stored the notice ended with %v", err)
				}
				w.budget = -1
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				c, _, _ := w.noticeOf(m.pub)
				return errors.Join(s2Expired(w, m, 0, rolelease.ReadUnread),
					s2Expect(c.MsgID == rolelease.NoticeMsgID(m.pub, nonce), "the notice is %s, want %s", c.MsgID, rolelease.NoticeMsgID(m.pub, nonce)))
			})
		}},
	}, s2ICVRows()...)
	clearEarly := s2Real().with(func(i *s2Impl) {
		i.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
			if slot != nil && slot.Notice != nil {
				return rolelease.NoticeClear
			}
			return rolelease.NextNoticeStep(slot, p)
		}
		i.clearNotice = func(read rolelease.LeaseRead, project string, _ rolelease.PendingNotice, _ rolelease.NoticeProgress, _ rolelease.DecidedRecord) (*rolelease.Batch, error) {
			return s2ClearSlot(read, project)
		}
	})
	positionOnly := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			d, err := plainExpiry(read, c, record, scan, now)
			if d.Write != nil {
				d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) {
					project, _ := rolelease.CopyProject(c)
					state := l.Active.Projects[project]
					state.Pending = nil
					l.Active.Projects[project] = state
				})
			}
			return d, err
		}
	})
	bareID := s2Real().with(func(i *s2Impl) {
		i.notice = func(slot rolelease.PendingSlot, subject string, headers native.Headers, body []byte) (rolelease.Publish, error) {
			p, err := rolelease.SenderNotice(slot, subject, headers, body)
			p.MsgID = p.PublicationID
			return p, err
		}
	})
	changedBody := s2Real().with(func(i *s2Impl) {
		i.noticeBody = func(form, id, original string, readState rolelease.ReadState) []byte {
			return s2NoticeBody(form, id, id, readState)
		}
	})
	dropRefused := s2Real().with(func(i *s2Impl) { i.waits = func(rolelease.Class) bool { return false } })
	newMarkerID := s2Real().with(func(i *s2Impl) {
		i.marker = func(role, project string, n rolelease.PendingNotice) (rolelease.Publish, error) {
			p, err := rolelease.GapMarker(role, project, n)
			p.MsgID += ":" + rolelease.NewNonce()
			return p, err
		}
	})
	newNonce := s2Real().with(func(i *s2Impl) { i.passStart = s2ReplaceNonceAtStart })
	clearBeforeWake := s2ClearAlone(s2Real()).with(func(i *s2Impl) {
		i.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
			if p.Notice != nil && p.Marker != nil {
				return rolelease.NoticeClear
			}
			return rolelease.NextNoticeStep(slot, p)
		}
	})
	clearAtFullStore := s2Real().with(func(i *s2Impl) {
		i.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
			if slot != nil && slot.Notice != nil && p.Marker != nil {
				return rolelease.NoticeClear
			}
			return rolelease.NextNoticeStep(slot, p)
		}
		i.clearNotice = func(read rolelease.LeaseRead, project string, _ rolelease.PendingNotice, _ rolelease.NoticeProgress, _ rolelease.DecidedRecord) (*rolelease.Batch, error) {
			return s2ClearSlot(read, project)
		}
	})
	recRunRows(t, s2Real(), rows, append([]recFault[s2Impl]{
		{"remove pending before marker and notice evidence", "crash-after-decision", clearEarly},
		{"clear the slot in a write of its own", "clear-settles-the-record", s2ClearAlone(s2Real())},
		{"clear the slot in a write of its own", "clear-answer-lost", s2ClearAlone(s2Real())},
		{"clear the slot whatever the record's revision", "clear-raced-by-the-record", s2ClearAlone(s2Real())},
		{"clear a terminal record's slot whatever the record's revision", "clear-of-a-terminal-record", s2ClearAlone(s2Real())},
		{"clear a terminal record's slot before its wake lands", "clear-of-a-terminal-record", clearBeforeWake},
		{"hold the clear for another message at the record's sequence", "clear-beside-another-message-at-its-sequence", s2Real().with(func(i *s2Impl) {
			i.passStart = func(w *s2World, _ context.Context, project string) error {
				decided := w.decided(*w.state(project).Pending)
				if stored := w.settledCopy(decided.Key, decided.Read); stored != nil && stored.PublicationID != w.state(project).Pending.Notice.PublicationID {
					return rolelease.ErrRecordState
				}
				return nil
			}
		})},
		{"clear the slot whichever record it is given", "clear-needs-its-record", s2ClearAlone(s2Real())},
		{"clear the slot on a stored notice before the wake lands", "clear-waits-for-the-wake", clearBeforeWake},
		{"record the expiry decision only as the moved position", "crash-after-decision", positionOnly},
		{"replace the complete id with only the publication id", "complete-id-replay", bareID},
		{"change an original body key", "retained-original-identity", changedBody},
		{"drop the expiry decision that a full store refuses", "full-lease-expiry", dropRefused},
		{"draw a new marker id on a retry", "full-mailbox-marker", newMarkerID},
		{"draw a new nonce on a retry", "full-notifications-notice", newNonce},
		{"clear the slot at the full store", "full-notifications-notice", clearAtFullStore},
	}, s2ICVFaults()...))
}

func (w *s2World) retrySend(ctx context.Context, m s2Msg) (rolelease.RoleSendAnswer, error) {
	_, read, err := w.record(m.key)
	if errors.Is(err, rolelease.ErrNotFound) {
		send := s3Send(m.pub)
		send.Project = m.project
		if _, err := w.admit(ctx, m.key, send, ""); err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		_, read, err = w.record(m.key)
	}
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	for range 10 {
		d, err := rolelease.AnswerSendRetry(m.key, read, rolelease.SendRetry{Projects: []string{m.project}}, time.Now())
		if err != nil || d.Step == rolelease.RetryAnswer {
			return d.Answer, err
		}
		if d.Step != rolelease.RetryPersistAnswer {
			return rolelease.RoleSendAnswer{}, fmt.Errorf("the retry of %s asks to %s", m.pub, d.Step)
		}
		if err := w.apply(ctx, d.Write); err != nil && !errors.Is(err, rolelease.ErrAnswerLost) && !errors.Is(err, rolelease.ErrConditionFailed) {
			return rolelease.RoleSendAnswer{}, err
		}
		_, read, err = w.record(m.key)
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
	}
	return rolelease.RoleSendAnswer{}, fmt.Errorf("the retry of %s reached no answer", m.pub)
}

func s2SettlesNoUnconvertedAction(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		if d, err := w.receipt(ctx, w.req(m), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
			return fmt.Errorf("the receipt answers %q %v", d.Outcome, err)
		}
		if err := w.mailbox.Delete(m.seq); err != nil {
			return err
		}
		var problems []error
		for _, form := range sendForms() {
			if form.name != "legacy-keep-bound-copy" && form.name != "legacy-forward-delivered" {
				continue
			}
			record, elsewhere := form.record, *form.record.Copy
			elsewhere.Sequence = m.seq
			record.Copy = &elsewhere
			key := recKey(s3Gen, record)
			value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
			if err != nil {
				return err
			}
			w.leases.Put(key, value)
			_, _, err = w.impl.settle(w, key, w.entry(key), w.lease())
			problems = append(problems, s2Expect(errors.Is(err, rolelease.ErrRecordState), "the %s, whose copy at %d lies outside the role mailbox, settles by the role's position with %v", form.name, m.seq, err))
		}
		return errors.Join(append(problems, s2Expect(len(problems) == 2, "%d unconverted actions were tried, want 2", len(problems)))...)
	})
}

func TestRetryAfterReceiptAndHolderChangeKeepsAnswer(t *testing.T) {
	rows := append([]recRow[s2Impl]{
		{"retry-row", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				w.presence.Heartbeat(s2Holder, s2Proc, time.Now())
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				first, err := w.retrySend(ctx, m)
				if err != nil {
					return err
				}
				if d, err := w.receipt(ctx, w.req(m), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
					return fmt.Errorf("A's receipt answers %q %v", d.Outcome, err)
				}
				released, err := rolelease.DecideRelease(ctx, w.read(), laneRelease(s2Holder, s2Proc, w.lease().Active.Pair), w.presence)
				if err != nil {
					return err
				}
				if err := w.apply(ctx, released.Write); err != nil {
					return err
				}
				synctest.Sleep(71 * time.Hour)
				before := len(w.journal.Landed())
				again, err := w.retrySend(ctx, m)
				if err != nil {
					return err
				}
				return errors.Join(
					s3Answer(again, first),
					s2Expect(len(w.journal.Landed()) == before, "the retry at hour 71 wrote %d times, want an answer from the record", len(w.journal.Landed())-before),
					s2Expect(w.recordState(m) == rolelease.SendSettled, "the record is %s, not settled", w.recordState(m)),
				)
			})
		}},
		{"unconverted-action", s2SettlesNoUnconvertedAction},
	}, s2ICVRows()...)
	deleteSettled := s2Real().with(func(i *s2Impl) {
		i.settle = func(w *s2World, key string, read rolelease.Entry, lease rolelease.Lease) (rolelease.SendRecord, rolelease.Batch, error) {
			record, _, err := plainSettle(key, read, lease, w.settledCopy(key, read))
			return record, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.DeleteOp(key, read.Revision)), err
		}
	})
	recRunRows(t, s2Real(), rows, append([]recFault[s2Impl]{
		{"delete the admission record when its expiry is settled", "retry-row", deleteSettled},
		{"settle a legacy action by its role's position", "unconverted-action", s2Real().with(func(i *s2Impl) {
			i.settle = func(w *s2World, key string, read rolelease.Entry, lease rolelease.Lease) (rolelease.SendRecord, rolelease.Batch, error) {
				record, batch, err := plainSettle(key, read, lease, w.settledCopy(key, read))
				held, decodeErr := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err == nil || decodeErr != nil || held.Send.Path != rolelease.PathAction {
					return record, batch, err
				}
				return *held.Send, batch, nil
			}
		})},
	}, s2ICVFaults()...))
}

func TestExpiryPassRepeatsItsDecisionAfterACrash(t *testing.T) {
	rows := append([]recRow[s2Impl]{
		{"repeat-after-crash", func(impl s2Impl) error {
			for budget := 1; budget <= 3; budget++ {
				if err := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					synctest.Sleep(rolelease.ExpiryWindow)
					w.budget = budget
					if _, err := w.expire(ctx, recProject); !errors.Is(err, errS3Crash) {
						return fmt.Errorf("the pass with %d writes ended with %v", budget, err)
					}
					w.budget = -1
					nonce := w.state(recProject).Pending.Notice.Nonce
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
					c, _, _ := w.noticeOf(m.pub)
					return errors.Join(s2Expired(w, m, 0, rolelease.ReadUnread),
						s2Expect(c.MsgID == rolelease.NoticeMsgID(m.pub, nonce), "after a crash at write %d the notice is %s, want the decided nonce %s", budget, c.MsgID, nonce))
				}); err != nil {
					return err
				}
			}
			return nil
		}},
		{"unverified-duplicate", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				other, err := w.send(ctx, s2Bravo, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.mailbox.DuplicateOnce(other.seq)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				return s2Expired(w, m, 0, rolelease.ReadUnread)
			})
		}},
		{"resent-id", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				first, again, err := s2SentAgain(ctx, w)
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				var covers []string
				for _, c := range w.mailbox.Stored() {
					if s2IsMarker(c) {
						covers = append(covers, s2Header(c, native.HeaderGapSeq))
					}
				}
				want := []string{fmt.Sprint(first.seq), fmt.Sprint(again.seq)}
				return errors.Join(
					s2Expect(slices.Equal(covers, want), "the stored markers cover %v, want each send's own copy %v", covers, want),
					s2Expect(w.state(recProject).Pending == nil && w.recordState(again) == rolelease.SendSettled && w.noticeCount(again.pub) == 2, "the second expiry left the slot %+v, the record %s and %d notices", w.state(recProject).Pending, w.recordState(again), w.noticeCount(again.pub)))
			})
		}},
		{"resent-id-lost", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				lose := func(key string, send rolelease.CanonicalSend) (s2Msg, error) {
					m, err := w.admit(ctx, key, send, "admitted")
					if err != nil {
						return m, err
					}
					synctest.Sleep(rolelease.OldRecordAge)
					return m, w.passOld(ctx, m)
				}
				first, err := lose(s3Key(1), s3Send("pub-1"))
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.AnswerWindow)
				if err := s2Purge(ctx, w, first); err != nil {
					return err
				}
				again, err := lose(first.key, s3Send(first.pub))
				if err != nil {
					return err
				}
				record, _, err := w.record(again.key)
				markers := slices.DeleteFunc(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool { return !s2IsMarker(c) })
				return errors.Join(err,
					s2Expect(len(markers) == 2 && record.Decision != nil && record.Decision.Evidence != nil && record.Decision.Evidence.Sequence == markers[len(markers)-1].Sequence, "%d lost markers are stored and the second loss keeps %+v, want its own marker", len(markers), record.Decision),
					s2Expect(w.state(recProject).Pending == nil && w.noticeCount(again.pub) == 2, "the second loss left the slot %+v and %d notices", w.state(recProject).Pending, w.noticeCount(again.pub)))
			})
		}},
		{"another-callers-record", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, mine, theirs, err := s2OneIDOfTwoCallers(ctx, w)
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				wrong, wrongErr := w.decideExpiry(w.read(), m.copy, theirs, time.Now())
				own, ownErr := w.decideExpiry(w.read(), m.copy, mine, time.Now())
				return errors.Join(ownErr,
					s2Expect(errors.Is(wrongErr, rolelease.ErrInvalidRequest) && wrong.Write == nil, "the expiry on another caller's record answers %q, %v", wrong.Outcome, wrongErr),
					s2Expect(own.Outcome == rolelease.ExpiryDecided, "the expiry on the copy's own record answers %q", own.Outcome))
			})
		}},
		{"another-decisions-marker", s2ExpiryNeedsItsOwnMarker},
	}, s2ICVRows()...)
	loseNonce := s2Real().with(func(i *s2Impl) { i.passStart = s2ReplaceNonceAtStart })
	acceptDuplicate := s2Real().with(func(i *s2Impl) {
		i.verify = func(rolelease.Publish, rolelease.MailboxCopy, rolelease.NoticeStart) bool { return true }
	})
	anyMarker := s2Real().with(func(i *s2Impl) {
		i.verify = func(p rolelease.Publish, stored rolelease.MailboxCopy, start rolelease.NoticeStart) bool {
			return rolelease.StoredAs(p, stored, start) || s2IsMarker(stored) && stored.Subject == p.Subject && stored.MsgID == p.MsgID
		}
		i.matches = i.verify
	})
	anyRecord := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			c, err := s2SentAs(c, record)
			if err != nil {
				return rolelease.ExpiryDecision{}, err
			}
			return plainExpiry(read, c, record, scan, now)
		}
	})
	recRunRows(t, s2Real(), rows, append([]recFault[s2Impl]{
		{"lose the nonce", "repeat-after-crash", loseNonce},
		{"accept an unverified duplicate", "unverified-duplicate", acceptDuplicate},
		{"take an earlier send's marker for the resent one's", "resent-id", anyMarker},
		{"take an earlier send's lost marker for the resent one's", "resent-id-lost", anyMarker},
		{"take any record of the publication for the copy's", "another-callers-record", anyRecord},
		{"take a marker of another stream history for the expiry's", "another-decisions-marker", s2Real().with(func(i *s2Impl) {
			i.verify = func(p rolelease.Publish, stored rolelease.MailboxCopy, start rolelease.NoticeStart) bool {
				stored.StreamID = s3MailboxStream
				return rolelease.StoredAs(p, stored, start)
			}
		})},
		{"clear on a marker of another stream history or project", "another-decisions-marker", s2Real().with(func(i *s2Impl) {
			i.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				moved := *p.Marker
				moved.StreamID, moved.Subject, p.Marker = n.EvidenceStreamID, s2Subject(project), &moved
				return rolelease.ClearPendingNotice(read, project, n, p, decided)
			}
		})},
	}, s2ICVFaults()...))
}

func s2ExpiryNeedsItsOwnMarker(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := (s2Sender{kind: "operator"}).post(ctx, w, "")
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		d, err := w.decideExpiry(w.read(), m.copy, *w.recordOf(m.copy), time.Now())
		if err := errors.Join(err, w.apply(ctx, d.Write)); err != nil {
			return err
		}
		slot := *w.state(recProject).Pending
		start := w.startRead(recProject, slot)
		p, err := w.impl.marker(recRole, recProject, *slot.Notice)
		if err != nil {
			return err
		}
		marker, err := w.publish(ctx, w.mailbox, p, start)
		if err != nil {
			return err
		}
		clearOn := func(c rolelease.MailboxCopy) (*rolelease.Batch, error) {
			return w.impl.clearNotice(w.read(), recProject, *slot.Notice, rolelease.NoticeProgress{Marker: &c, Start: start}, w.decided(slot))
		}
		history, project := *marker, *marker
		history.StreamID, project.Subject = recOtherStream, s2Subject(s2Bravo)
		older, olderErr := clearOn(history)
		other, otherErr := clearOn(project)
		own, ownErr := clearOn(*marker)
		return errors.Join(ownErr,
			s2Expect(!w.impl.verify(p, history, start), "a marker of another stream history is taken for the expiry's own"),
			s2Expect(errors.Is(olderErr, rolelease.ErrRecordState) && older == nil, "the clear on a marker of another stream history answers %v and writes %t", olderErr, older != nil),
			s2Expect(errors.Is(otherErr, rolelease.ErrRecordState) && other == nil, "the clear on another project's marker answers %v and writes %t", otherErr, other != nil),
			s2Expect(own != nil, "the clear on the expiry's own marker writes nothing"))
	})
}

func TestAProjectsMessagesAreDecidedInStoredOrderWithOnePendingNotice(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"stored-order", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				synctest.Sleep(2 * time.Hour)
				var sent []s2Msg
				for back := range 3 {
					w.mailbox.NextStoredAt(time.Now().Add(-time.Duration(back) * time.Hour))
					m, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					sent = append(sent, m)
				}
				w.notes.SetMaxBytes(w.notes.StoredBytes())
				synctest.Sleep(rolelease.ExpiryWindow)
				for range 2 {
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
				}
				state := w.state(recProject)
				if state.Floor != sent[0].seq || state.Pending == nil || state.Pending.Notice.Sequence != sent[0].seq {
					return fmt.Errorf("with the first notice waiting the project holds floor %d slot %+v, want the first copy %d alone", state.Floor, state.Pending, sent[0].seq)
				}
				w.notes.SetMaxBytes(0)
				for range 4 {
					if _, err := w.expire(ctx, recProject); err != nil {
						return err
					}
				}
				var order []string
				for _, c := range w.notes.Stored() {
					if c.Subject == s2NoticeTopic {
						order = append(order, c.PublicationID)
					}
				}
				want := []string{sent[0].pub, sent[1].pub, sent[2].pub}
				return errors.Join(
					s2Expect(slices.Equal(order, want), "the notices came in the order %v, want the stored order %v", order, want),
					s2Expect(w.state(recProject).Floor == sent[2].seq && w.state(recProject).Pending == nil, "the project ends at floor %d slot %+v", w.state(recProject).Floor, w.state(recProject).Pending),
				)
			})
		}},
		{"first-undecided-copy", s2ExpiryTakesTheFirstCopy},
		{"abandoned-import", s2AbandonedImportHoldsNoExpiry},
	}
	overwrite := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			read = rewriteRead(read, func(l *rolelease.Lease) {
				project, _ := rolelease.CopyProject(c)
				state := l.Active.Projects[project]
				state.Pending = nil
				l.Active.Projects[project] = state
			})
			return plainExpiry(read, c, record, scan, now)
		}
	})
	passEarlier := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			d, err := plainExpiry(read, c, record, scan, now)
			if err != nil || d.Outcome != rolelease.ExpiryScan && d.Outcome != rolelease.ExpiryBlocked {
				return d, err
			}
			d.Scan.Blocker, d.Scan.Next = nil, d.Scan.Target
			return plainExpiry(read, c, record, d.Scan, now)
		}
	})
	anyStream := s2Real().with(func(i *s2Impl) {
		i.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
			if err != nil {
				return rolelease.ExpiryDecision{}, err
			}
			c.StreamID = lease.Active.Projects[record.Project].StreamID
			return plainExpiry(read, c, record, scan, now)
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"overwrite a project's pending publication", "stored-order", overwrite},
		{"expire a copy past an earlier undecided one", "first-undecided-copy", passEarlier},
		{"expire a copy of another stream", "first-undecided-copy", anyStream},
		{"hold the expiry behind an import that nothing committed", "abandoned-import", s2HoldBehindImports()},
	})
}

func s2AbandonedImportHoldsNoExpiry(impl s2Impl) error {
	expired := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		left, err := s2StrandedImport(ctx, w)
		if err != nil {
			return err
		}
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return fmt.Errorf("the expiry pass past the abandoned copy at %d: %w", left.Sequence, err)
		}
		ended := errors.Join(s2Expired(w, m, 0, rolelease.ReadUnread),
			s2Expect(w.noticeCount(left.PublicationID) == 0, "the pass left %d notices of the abandoned copy", w.noticeCount(left.PublicationID)))
		synctest.Sleep(rolelease.EvidenceWindow + time.Second)
		if err := w.compact(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(ended, s2Expect(!w.stored(left.Sequence) && !w.stored(m.seq), "the compaction stopped at the abandoned copy at %d with the descriptor %+v", left.Sequence, w.state(recProject).Retention))
	})
	owed := s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		left, err := s2StrandedImport(ctx, w)
		if err != nil {
			return err
		}
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		record, _, err := w.record(m.key)
		if err != nil {
			return err
		}
		record.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: s3Hex(0x61), ReadState: rolelease.ReadUnknown, Owed: true}
		value, err := rolelease.EncodeAdmissionRecord(m.key, rolelease.AdmissionRecord{Send: &record})
		if err != nil {
			return err
		}
		w.leases.Put(m.key, value)
		var scan rolelease.PrefixScan
		for range 4 {
			d, err := w.impl.owed(w.read(), m.key, w.entry(m.key), scan, s3MailboxStream)
			if err != nil {
				return err
			}
			if d.Step == rolelease.OwedScan {
				if scan, err = w.impl.scan(w, ctx, d.Scan); err != nil {
					return err
				}
				continue
			}
			return errors.Join(
				s2Expect(d.Step == rolelease.OwedInstall, "past the abandoned copy at %d the owed expiry answers %s, want %s", left.Sequence, d.Step, rolelease.OwedInstall),
				s2Expect(d.Lease != nil && d.Lease.Active.Projects[recProject].Floor == m.seq, "the owed expiry leaves the lease %+v, want the floor %d", d.Lease, m.seq))
		}
		return errors.New("the owed expiry reached no answer")
	})
	return errors.Join(expired, owed)
}

func s2ExpiryTakesTheFirstCopy(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		sent, err := s2Sends(ctx, w, recProject, 2)
		if err != nil {
			return err
		}
		first, later := sent[0], sent[1]
		synctest.Sleep(rolelease.ExpiryWindow)
		record := *w.recordOf(later.copy)
		unscanned, unscannedErr := w.impl.expire(w, w.read(), later.copy, record, rolelease.PrefixScan{}, time.Now())
		blocked, blockedErr := w.decideExpiry(w.read(), later.copy, record, time.Now())
		foreign := first.copy
		foreign.StreamID = recOtherStream
		other, otherErr := w.decideExpiry(w.read(), foreign, *w.recordOf(first.copy), time.Now())
		for range sent {
			if _, err := w.expire(ctx, recProject); err != nil {
				return err
			}
		}
		return errors.Join(unscannedErr, blockedErr, otherErr,
			s2Expect(unscanned.Outcome == rolelease.ExpiryScan && unscanned.Write == nil, "with nothing scanned the expiry of the later copy answers %q and writes %t", unscanned.Outcome, unscanned.Write != nil),
			s2Expect(blocked.Outcome == rolelease.ExpiryBlocked && blocked.Write == nil && blocked.Scan.Blocker != nil && blocked.Scan.Blocker.Sequence == first.seq, "past the undecided copy at %d the expiry of the one at %d answers %q with the blocker %+v and writes %t", first.seq, later.seq, blocked.Outcome, blocked.Scan.Blocker, blocked.Write != nil),
			s2Expect(other.Outcome == rolelease.ExpiryUnavailable && other.Write == nil, "the expiry of a copy of another stream answers %q and writes %t", other.Outcome, other.Write != nil),
			s2Notice(w, first, ""), s2Notice(w, later, ""),
			s2Expect(w.state(recProject).Floor == later.seq && w.state(recProject).Pending == nil, "the project ends at floor %d with the slot %+v", w.state(recProject).Floor, w.state(recProject).Pending))
	})
}

func (w *s2World) passOld(ctx context.Context, m s2Msg) error {
	if _, err := w.drain(ctx, m.project); err != nil {
		return err
	}
	record, _, err := w.record(m.key)
	switch {
	case err != nil:
		return err
	case record.State == rolelease.SendEnded:
		return w.finishLoss(ctx, m.key, m.project)
	case record.State != rolelease.SendAccepting:
		return nil
	}
	d, err := rolelease.DecidePass(record, wholeRead(w.subjectCopies(ctx, w.mailbox, s2Subject(m.project))), time.Now())
	if err != nil || d.Step != rolelease.PassEnd {
		return err
	}
	return w.impl.loseOld(w, ctx, m.key, func(read rolelease.Entry) (*rolelease.Batch, error) {
		_, batch, err := rolelease.EndRecord(m.key, read, wholeRead(w.subjectCopies(ctx, w.mailbox, s2Subject(m.project))), time.Now())
		return &batch, err
	})
}

func s2EndThenInstall(w *s2World, ctx context.Context, key string, end func(read rolelease.Entry) (*rolelease.Batch, error)) error {
	record, read, err := w.record(key)
	if err != nil {
		return err
	}
	if record.State != rolelease.SendEnded {
		batch, err := end(read)
		if err != nil {
			return err
		}
		if err := w.applyStep(ctx, batch); err != nil {
			return err
		}
	}
	return w.finishLoss(ctx, key, record.Project)
}

func (w *s2World) finishLoss(ctx context.Context, key, project string) error {
	if _, err := w.drain(ctx, project); err != nil {
		return err
	}
	_, read, err := w.record(key)
	if err != nil {
		return err
	}
	d, err := w.impl.owed(w.read(), key, read, rolelease.PrefixScan{}, s3MailboxStream)
	if err != nil || d.Write == nil {
		return err
	}
	if err := w.applyStep(ctx, d.Write); err != nil {
		return err
	}
	_, err = w.drain(ctx, project)
	return err
}

var (
	s2WaitForSlot = s2Real().with(func(i *s2Impl) {
		i.loseOld = func(w *s2World, ctx context.Context, key string, end func(read rolelease.Entry) (*rolelease.Batch, error)) error {
			record, _, err := w.record(key)
			if err != nil {
				return err
			}
			if w.state(record.Project).Pending != nil {
				return nil
			}
			return s2EndThenInstall(w, ctx, key, end)
		}
	})
	s2NoticeWhileOpen = s2Real().with(func(i *s2Impl) {
		i.noticeStep = func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep {
			p.Start.Open = false
			return rolelease.NextNoticeStep(slot, p)
		}
	})
	s2NoLoss = s2Real().with(func(i *s2Impl) {
		i.owed = func(rolelease.LeaseRead, string, rolelease.Entry, rolelease.PrefixScan, string) (rolelease.OwedDecision, error) {
			return rolelease.OwedDecision{Step: rolelease.OwedNone}, nil
		}
	})
	s2LossOverBusySlot = s2Real().with(func(i *s2Impl) {
		i.owed = func(read rolelease.LeaseRead, key string, entry rolelease.Entry, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error) {
			return plainOwed(rewriteRead(read, func(l *rolelease.Lease) {
				state := l.Active.Projects[recProject]
				state.Pending = nil
				l.Active.Projects[recProject] = state
			}), key, entry, scan, streamID)
		}
	})
	s2LossByPublicationID = s2Real().with(func(i *s2Impl) {
		i.owed = func(read rolelease.LeaseRead, key string, entry rolelease.Entry, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error) {
			record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
			if err != nil {
				return rolelease.OwedDecision{}, err
			}
			lease, err := read.Record()
			if err != nil {
				return rolelease.OwedDecision{}, err
			}
			if p := lease.Lease.Active.Projects[recProject].Pending; p != nil && p.Notice != nil && p.Notice.PublicationID == record.Send.PublicationID {
				return rolelease.OwedDecision{Step: rolelease.OwedNone}, nil
			}
			return plainOwed(read, key, entry, scan, streamID)
		}
	})
	s2InstallByLeaseAlone = s2Real().with(func(i *s2Impl) {
		i.owed = func(read rolelease.LeaseRead, key string, entry rolelease.Entry, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error) {
			d, err := plainOwed(read, key, entry, scan, streamID)
			if d.Write != nil {
				batch := rolelease.NewBatch(d.Write.Bucket, d.Write.Kinds[:1], d.Write.Ops[0])
				d.Write = &batch
			}
			return d, err
		}
	})
)

func s2LostNoticed(ctx context.Context, w *s2World, m s2Msg) error {
	record, _, err := w.record(m.key)
	if err != nil {
		return err
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return err
	}
	var lost, data int
	var errs []error
	for _, c := range w.subjectCopies(ctx, w.mailbox, s2Subject(m.project)) {
		switch {
		case c.MsgID == rolelease.MarkerMsgID(digest, rolelease.NoticeLost):
			lost++
			errs = append(errs, s2Expect(s2Header(c, native.HeaderGapKind) == native.GapKindLost &&
				s2Header(c, native.HeaderPublicationDigest) == digest.String() && s2Header(c, native.HeaderMailboxStreamID) == s3MailboxStream &&
				s2Header(c, native.HeaderGapSeq) == "" && s2Header(c, native.HeaderGapFrom) == "" && s2Header(c, native.HeaderGapThrough) == "" &&
				s2Header(c, native.HeaderNatsTTL) == native.RoleCopyTTL,
				"the lost marker of %s carries %+v, want kind lost, its digest and stream identity, Nats-TTL never and no covered sequence or range", m.pub, c.Headers))
			var predecessor uint64
			for _, earlier := range w.mailbox.Stored() {
				if earlier.Subject == c.Subject && earlier.Sequence < c.Sequence {
					predecessor = max(predecessor, earlier.Sequence)
				}
			}
			errs = append(errs, s2GapFrame(c, predecessor, native.GapKindLost, c.Sequence))
		case strings.HasPrefix(c.MsgID, native.RoleCopyMsgIDPrefix) && c.PublicationID == m.pub:
			data++
		}
	}
	answer, err := w.retrySend(ctx, m)
	state := w.state(m.project)
	return errors.Join(append(errs, err,
		s2Expect(record.State == rolelease.SendEnded, "the old record is %s, not ended", record.State),
		s2Expect(answer.Outcome == rolelease.OutcomeRefused && answer.Reason == string(rolelease.ReasonLost), "a same-id retry answers %+v, want refused lost", answer),
		s2Expect(lost == 1 && data == 0, "the subject holds %d lost markers and %d data copies of %s, want one marker and no copy", lost, data, m.pub),
		s2Notice(w, m, rolelease.ReadUnknown),
		s2Expect(state.Pending == nil, "the loss left the slot %+v", state.Pending),
	)...)
}

func s2Header(c rolelease.MailboxCopy, name string) string {
	for _, h := range c.Headers {
		if h.Name == name {
			return h.Value
		}
	}
	return ""
}

func s2GapFrame(c rolelease.MailboxCopy, predecessor uint64, kind string, covered uint64) error {
	headers, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind: native.FrameKindRole,
		Stored: native.StoredCopy{
			Subject: c.Subject, Sequence: c.Sequence, StoredAt: c.StoredAt, Headers: c.Headers.Map(),
		},
		ReadStreamID: c.StreamID, Holder: recSender, HolderGeneration: s3Gen, HolderEpoch: 1,
	})
	if err != nil {
		return fmt.Errorf("build the stored %s marker's native role frame: %w", kind, err)
	}
	frame, err := native.DecodeFrame(headers.Map(), c.Body)
	if err != nil {
		return fmt.Errorf("decode the stored %s marker's native role frame: %w", kind, err)
	}
	gap := frame.Item.Gap
	return errors.Join(
		s2Expect(frame.Kind == native.FrameKindRole && frame.Sequence == c.Sequence && frame.LastSequence == predecessor &&
			frame.RolePredecessor != nil && *frame.RolePredecessor == predecessor,
			"the stored marker's native frame is %+v, want sequence %d after predecessor %d", frame, c.Sequence, predecessor),
		s2Expect(frame.Item.Type == native.ItemTypeGap && gap != nil && gap.Kind == kind && gap.Form == native.GapFormScalar &&
			gap.CoveredSeq != nil && *gap.CoveredSeq == covered && gap.From == nil && gap.Through == nil,
			"the native marker gap is %+v, want scalar %s covering %d", gap, kind, covered),
		s2Expect(slices.Equal(c.Headers.Map()[native.HeaderNatsExpectedLastSubjectSequence], []string{native.FormatSequence(predecessor)}) &&
			slices.Equal(c.Headers.Map()[native.HeaderRolePredecessor], []string{native.FormatSequence(predecessor)}),
			"the stored marker has bindings %+v, want one condition and one predecessor naming %d", c.Headers, predecessor),
	)
}

func TestRoleGapBindingReplacesStaleAttemptsWithoutChangingTemplates(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := s2Run(s2Real(), true, func(ctx context.Context, w *s2World) error {
			m, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			template, err := rolelease.GapMarker(recRole, recProject, rolelease.PendingNotice{
				PublicationID: m.pub, Digest: m.copy.Digest.String(), Sequence: m.seq, Reason: rolelease.NoticeExpired,
				Nonce: leaseNonce, EvidenceStreamID: s3MailboxStream,
			})
			if err != nil {
				return err
			}
			template.Headers = slices.Grow(template.Headers, 4)
			unchanged := template
			unchanged.Headers, unchanged.Body = slices.Clone(template.Headers), slices.Clone(template.Body)
			stale, err := w.impl.bindGap(template, m.seq)
			if err != nil {
				return err
			}
			oldAttempt := stale
			oldAttempt.Headers, oldAttempt.Body = slices.Clone(stale.Headers), slices.Clone(stale.Body)
			if stale.ExpectLastSubjectSequence != nil {
				sequence := *stale.ExpectLastSubjectSequence
				oldAttempt.ExpectLastSubjectSequence = &sequence
			}
			latest, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			if _, err := w.send(ctx, s2Bravo, ""); err != nil {
				return err
			}
			fresh, err := w.impl.bindGap(stale, w.lastOn(ctx, w.mailbox, template.Subject))
			if err != nil {
				return err
			}
			zero, err := w.impl.bindGap(template, 0)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(template, unchanged) || !reflect.DeepEqual(stale, oldAttempt) {
				return errors.New("binding another attempt changed the template or the stale attempt")
			}
			kept := w.mailbox.Stored()
			landed := len(w.journal.Landed())
			if _, err := w.mailbox.Publish(ctx, stale); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("the stale marker binding answers %v, want a failed condition", err)
			}
			if !reflect.DeepEqual(kept, w.mailbox.Stored()) || len(w.journal.Landed()) != landed {
				return errors.New("the refused stale marker changed stored copies or the journal")
			}
			published, err := w.mailbox.Publish(ctx, fresh)
			if err != nil {
				return err
			}
			stored, err := w.mailbox.Get(ctx, published.Sequence)
			if err != nil || !rolelease.StoredAs(template, stored, rolelease.NoticeStart{}) {
				return fmt.Errorf("read back the freshly bound marker: %+v %v", stored, err)
			}
			empty := leasetest.NewMailbox("ENVOY_MAILBOXES", s3MailboxStream, nil)
			first, err := empty.Publish(ctx, zero)
			if err != nil {
				return err
			}
			firstCopy, err := empty.Get(ctx, first.Sequence)
			if err != nil {
				return err
			}
			raw := stored
			raw.Headers, raw.Body = template.Headers, template.Body
			var refused *native.FrameError
			if err := s2GapFrame(raw, 0, native.GapKindExpired, m.seq); !errors.As(err, &refused) ||
				refused.Reason != native.RefusalMissingHeader || refused.Header != native.HeaderRolePredecessor {
				return fmt.Errorf("the original unbound template answers %v, want missing predecessor evidence", err)
			}
			return errors.Join(
				s2GapFrame(stored, latest.seq, native.GapKindExpired, m.seq),
				s2GapFrame(firstCopy, 0, native.GapKindExpired, m.seq),
				s2Expect(fresh.Kind == template.Kind && fresh.Class == template.Class && fresh.Subject == template.Subject &&
					fresh.MsgID == template.MsgID && fresh.PublicationID == template.PublicationID &&
					fresh.StopAt.Equal(template.StopAt) && slices.Equal(fresh.Body, template.Body) &&
					s2Header(stored, native.HeaderNatsTTL) == native.RoleCopyTTL &&
					s2Header(stored, native.HeaderPublicationDigest) == m.copy.Digest.String() &&
					s2Header(stored, native.HeaderMailboxStreamID) == s3MailboxStream,
					"the freshly bound marker changed its identity, body, TTL, digest, stream or write class"),
			)
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestRoleGapBindingAcceptsLargestPredecessor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		template, err := rolelease.GapMarker(recRole, recProject, rolelease.PendingNotice{
			PublicationID: "largest-predecessor", Digest: recDigest, Reason: rolelease.NoticeLost,
			Nonce: leaseNonce, EvidenceStreamID: s3MailboxStream,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s2Real().bindGap(template, rolelease.MaxCounter+1); !errors.Is(err, rolelease.ErrInvalidRequest) {
			t.Fatalf("an unrepresentable predecessor answers %v, want an invalid request", err)
		}
		for _, predecessor := range []uint64{rolelease.MaxCounter - 1, rolelease.MaxCounter} {
			bound, err := s2Real().bindGap(template, predecessor)
			if err != nil {
				t.Fatal(err)
			}
			if predecessor < rolelease.MaxCounter {
				stored := rolelease.MailboxCopy{
					StreamID: s3MailboxStream, Sequence: rolelease.MaxCounter, StoredAt: time.Now().UTC(),
					Subject: bound.Subject, MsgID: bound.MsgID, Headers: bound.Headers, Body: bound.Body,
				}
				if err := s2GapFrame(stored, predecessor, native.GapKindLost, rolelease.MaxCounter); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if bound.ExpectLastSubjectSequence == nil || *bound.ExpectLastSubjectSequence != rolelease.MaxCounter {
				t.Fatalf("the largest predecessor is not the store condition: %+v", bound)
			}
		}
	})
}

func s2HeldLoss(w *s2World, m s2Msg) error {
	state := w.state(m.project)
	n := state.Pending
	return errors.Join(
		s2Expect(n != nil && n.Notice != nil && n.Notice.PublicationID == m.pub && n.Notice.Reason == rolelease.NoticeLost &&
			n.Notice.Sequence == 0 && n.Notice.ReadState == rolelease.ReadUnknown, "the slot holds %+v, want the lost notice of %s with no sequence and unknown read state", n, m.pub),
		s2NoNotice(w, m),
	)
}

func s2FullMailboxLostNotice(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		w.mailbox.SetMaxBytes(1)
		m, err := w.send(ctx, recProject, "")
		if !errors.Is(err, rolelease.ErrStoreFull) {
			return fmt.Errorf("the copy at a full mailbox answered %v, want the full store", err)
		}
		for range 5 {
			synctest.Sleep(15 * time.Hour)
			if err := w.passOld(ctx, m); err != nil {
				return err
			}
		}
		waiting := errors.Join(
			s2Expect(w.recordState(m) == rolelease.SendEnded, "after 75 hours at a full mailbox the record is %s, not ended", w.recordState(m)),
			s2HeldLoss(w, m),
			s2Expect(w.markerCount(recProject) == 0, "a full mailbox stored %d markers", w.markerCount(recProject)),
		)
		w.mailbox.SetMaxBytes(0)
		if err := w.passOld(ctx, m); err != nil {
			return err
		}
		return errors.Join(waiting, s2LostNoticed(ctx, w, m))
	})
}

func s2OldRecordLostAfterEachCrash(impl s2Impl) error {
	var errs []error
	for budget := range 5 {
		errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			w.mailbox.SetMaxBytes(1)
			m, err := w.send(ctx, recProject, "")
			if !errors.Is(err, rolelease.ErrStoreFull) {
				return fmt.Errorf("the copy at a full mailbox answered %v, want the full store", err)
			}
			synctest.Sleep(rolelease.OldRecordAge + time.Minute)
			w.mailbox.SetMaxBytes(0)
			w.budget = budget
			if err := w.passOld(ctx, m); !errors.Is(err, errS3Crash) {
				return fmt.Errorf("the pass with %d writes ended with %v", budget, err)
			}
			w.budget = -1
			open := w.recordState(m) == rolelease.SendAccepting
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			early := s2Expect(!open || w.noticeCount(m.pub) == 0, "after a crash at write %d a drain sent the lost notice of %s while its record was open", budget, m.pub)
			if err := w.passOld(ctx, m); err != nil {
				return err
			}
			return errors.Join(early, s2LostNoticed(ctx, w, m))
		}))
	}
	return errors.Join(errs...)
}

func s2OldRecordBehindBusySlot(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		a, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		w.mailbox.SetMaxBytes(1)
		b, err := w.send(ctx, recProject, "")
		if !errors.Is(err, rolelease.ErrStoreFull) {
			return fmt.Errorf("the copy at a full mailbox answered %v, want the full store", err)
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		synctest.Sleep(rolelease.OldRecordAge - rolelease.ExpiryWindow + time.Minute)
		if err := w.passOld(ctx, b); err != nil {
			return err
		}
		busy := w.state(recProject).Pending
		answer, err := w.retrySend(ctx, b)
		held := errors.Join(err,
			s2Expect(busy != nil && busy.Notice != nil && busy.Notice.PublicationID == a.pub, "the slot holds %+v, want the expiry notice of %s", busy, a.pub),
			s2Expect(w.recordState(b) == rolelease.SendEnded && w.noticeCount(b.pub) == 0, "behind a busy slot the old record is %s with %d notices, want it ended and not told yet", w.recordState(b), w.noticeCount(b.pub)),
			s3Answer(answer, s3Lost()),
		)
		w.mailbox.SetMaxBytes(0)
		if err := w.passOld(ctx, b); err != nil {
			return err
		}
		first, _, okA := w.noticeOf(a.pub)
		second, _, okB := w.noticeOf(b.pub)
		return errors.Join(held, s2Notice(w, a, ""), s2LostNoticed(ctx, w, b),
			s2Expect(okA && okB && first.Sequence < second.Sequence, "the expiry notice of %s is at %d and the lost notice of %s at %d, want the expiry first", a.pub, first.Sequence, b.pub, second.Sequence))
	})
}

func s2SlotWaitsForAnOpenRecord(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		m, err := w.send(ctx, recProject, "admitted")
		if err != nil {
			return err
		}
		record, _, err := w.record(m.key)
		if err != nil {
			return err
		}
		digest, err := rolelease.RecordDigest(record)
		if err != nil {
			return err
		}
		lease := w.lease()
		state := lease.Active.Projects[recProject]
		state.Pending = &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
			PublicationID: m.pub, Digest: digest.String(), IDHash: rolelease.SendKeyHash(*record.Caller, m.pub), Reason: rolelease.NoticeLost,
			ReadState: rolelease.ReadUnknown, Nonce: leaseNonce, EvidenceStreamID: s3MailboxStream,
		}}
		lease.Active.Projects[recProject] = state
		w.put(lease)
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		return s2Expect(w.noticeCount(m.pub) == 0 && w.state(recProject).Pending != nil, "beside an open record the drain sent %d notices and left the slot %+v", w.noticeCount(m.pub), w.state(recProject).Pending)
	})
}

func s2LostSlot(ctx context.Context, w *s2World, key string) (rolelease.Entry, rolelease.PendingSlot, error) {
	lost, err := w.oldRecord(ctx, key, s3Send("pub-1"))
	if err != nil {
		return lost, rolelease.PendingSlot{}, err
	}
	d, err := w.impl.owed(w.read(), key, lost, rolelease.PrefixScan{}, s3MailboxStream)
	if err != nil {
		return lost, rolelease.PendingSlot{}, err
	}
	if err := w.apply(ctx, d.Write); err != nil {
		return lost, rolelease.PendingSlot{}, err
	}
	return lost, *w.state(recProject).Pending, nil
}

func s2LaterLossUnderALostSlot(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		key := s3Key(1)
		if _, _, err := s2LostSlot(ctx, w, key); err != nil {
			return err
		}
		drop := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(key, w.entry(key).Revision))
		if err := w.apply(ctx, &drop); err != nil {
			return err
		}
		if _, err := w.oldRecord(ctx, key, s3Send("pub-1")); err != nil {
			return err
		}
		own, _, err := w.record(key)
		if err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		kept, _, err := w.record(key)
		if err != nil {
			return err
		}
		cleared := errors.Join(
			s2Expect(w.state(recProject).Pending == nil && w.noticeCount("pub-1") == 0, "the lost slot of a send that is gone is %+v after %d notices", w.state(recProject).Pending, w.noticeCount("pub-1")),
			s2Expect(reflect.DeepEqual(kept.Decision, own.Decision), "the old slot's clear left a later send's loss %+v, want its own %+v", kept.Decision, own.Decision))
		if err := w.finishLoss(ctx, key, recProject); err != nil {
			return err
		}
		told, _, err := w.record(key)
		notice, _, _ := w.noticeOf("pub-1")
		return errors.Join(err, cleared,
			s2Expect(w.noticeCount("pub-1") == 1 && notice.MsgID == rolelease.NoticeMsgID("pub-1", own.Decision.Nonce) && !told.Decision.Owed,
				"the later loss sent %d notices, the last %s, and keeps %+v", w.noticeCount("pub-1"), notice.MsgID, told.Decision))
	})
}

func s2LaterSendUnderALostSlot(impl s2Impl) error {
	var errs []error
	for _, later := range []struct {
		what   string
		change func(*rolelease.CanonicalSend)
	}{
		{"that states another sender", func(s *rolelease.CanonicalSend) { s.StatedSender = rcStranger }},
		{"to another project", func(s *rolelease.CanonicalSend) { s.Project = s2Bravo }},
	} {
		errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			key := s3Key(1)
			if _, _, err := s2LostSlot(ctx, w, key); err != nil {
				return err
			}
			drop := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge}, rolelease.DeleteOp(key, w.entry(key).Revision))
			if err := w.apply(ctx, &drop); err != nil {
				return err
			}
			send := s3Send("pub-1")
			later.change(&send)
			if _, err := w.admit(ctx, key, send, "admitted"); err != nil {
				return err
			}
			open := w.entry(key)
			_, err := w.drain(ctx, recProject)
			return errors.Join(err,
				s2Expect(w.state(recProject).Pending == nil && w.noticeCount("pub-1") == 0, "beside a later open send %s the lost slot is %+v after %d notices, want it clear with none", later.what, w.state(recProject).Pending, w.noticeCount("pub-1")),
				s2Expect(string(w.entry(key).Value) == string(open.Value), "the lost slot's clear changed the later send %s to %s", later.what, w.entry(key).Value))
		}))
	}
	return errors.Join(errs...)
}

func s2StartOn(change func(project *string, record *rolelease.SendRecord)) s2Impl {
	return s2Real().with(func(i *s2Impl) {
		i.start = func(role, project string, slot rolelease.PendingSlot, record rolelease.SendRecord, err error) rolelease.NoticeStart {
			change(&project, &record)
			return rolelease.NoticeStartOf(role, project, slot, record, err)
		}
	})
}

func s2ReplacedNonceStaysTheLosss(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		key := s3Key(1)
		lost, slot, err := s2LostSlot(ctx, w, key)
		if err != nil {
			return err
		}
		stale, _, err := w.impl.nonce(w.read(), recProject, slot.Notice.Nonce, rolelease.DecidedRecord{Key: key, Read: lost})
		if err != nil {
			return err
		}
		staleErr := w.apply(ctx, stale)
		replaced, _, err := w.impl.nonce(w.read(), recProject, w.state(recProject).Pending.Notice.Nonce, w.decided(slot))
		if err != nil {
			return err
		}
		if err := w.apply(ctx, replaced); err != nil {
			return err
		}
		record, _, err := w.record(key)
		if err != nil {
			return err
		}
		nonce := w.state(recProject).Pending.Notice.Nonce
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		told, _, err := w.record(key)
		notice, _, _ := w.noticeOf("pub-1")
		return errors.Join(err,
			s2Expect(errors.Is(staleErr, rolelease.ErrConditionFailed), "a replacement on an older read of the record answers %v, want %v", staleErr, rolelease.ErrConditionFailed),
			s2Expect(nonce != slot.Notice.Nonce && record.Decision.Nonce == nonce && record.Decision.Owed, "the replacement of %s left the slot at %s and the record at %+v", slot.Notice.Nonce, nonce, record.Decision),
			s2Expect(w.state(recProject).Pending == nil && w.noticeCount("pub-1") == 1 && notice.MsgID == rolelease.NoticeMsgID("pub-1", nonce) && !told.Decision.Owed,
				"after the replacement the slot is %+v with %d notices, the last %s, and the record keeps %+v", w.state(recProject).Pending, w.noticeCount("pub-1"), notice.MsgID, told.Decision))
	})
}

func s2NameByIDAlone() s2Impl {
	own := func(slot *rolelease.PendingNotice, record rolelease.SendRecord) rolelease.SendRecord {
		if d := record.Decision; d != nil && slot != nil && slot.Sequence == 0 {
			renamed := *d
			renamed.Nonce = slot.Nonce
			record.Decision = &renamed
		}
		return record
	}
	return s2Real().with(func(i *s2Impl) {
		i.start = func(role, project string, slot rolelease.PendingSlot, record rolelease.SendRecord, err error) rolelease.NoticeStart {
			return rolelease.NoticeStartOf(role, project, slot, own(slot.Notice, record), err)
		}
		i.clearNotice = func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
			record, err := rolelease.DecodeAdmissionRecord(decided.Key, decided.Read.Value)
			if err != nil {
				return nil, err
			}
			renamed := own(&n, *record.Send)
			if decided.Read.Value, err = rolelease.EncodeAdmissionRecord(decided.Key, rolelease.AdmissionRecord{Send: &renamed}); err != nil {
				return nil, err
			}
			return rolelease.ClearPendingNotice(read, project, n, p, decided)
		}
	})
}

func (w *s2World) oldRecord(ctx context.Context, key string, send rolelease.CanonicalSend) (rolelease.Entry, error) {
	_, admit, err := rolelease.AdmitSend(send, s3NewIn(w.leases, key, send), s3Selected())
	if err != nil {
		return rolelease.Entry{}, err
	}
	if err := w.apply(ctx, &admit); err != nil {
		return rolelease.Entry{}, err
	}
	synctest.Sleep(rolelease.OldRecordAge)
	_, read, err := w.record(key)
	if err != nil {
		return rolelease.Entry{}, err
	}
	batch, err := w.impl.endOld(key, read, time.Now())
	if err != nil {
		return rolelease.Entry{}, err
	}
	if err := w.apply(ctx, batch); err != nil {
		return rolelease.Entry{}, err
	}
	_, read, err = w.record(key)
	return read, err
}

func s2StaleLossInstallsNothing(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		key := s3Key(1)
		stale, err := w.oldRecord(ctx, key, s3Send("pub-1"))
		if err != nil {
			return err
		}
		if err := w.finishLoss(ctx, key, recProject); err != nil {
			return err
		}
		if err := s2Expect(w.noticeCount("pub-1") == 1, "the first replica sent %d notices, want one", w.noticeCount("pub-1")); err != nil {
			return err
		}
		d, err := w.impl.owed(w.read(), key, stale, rolelease.PrefixScan{}, s3MailboxStream)
		if err != nil {
			return err
		}
		installed := w.apply(ctx, d.Write)
		return errors.Join(
			s2Expect(errors.Is(installed, rolelease.ErrConditionFailed), "the second replica's install from the record that it read earlier answers %v, want %v", installed, rolelease.ErrConditionFailed),
			s2Expect(w.state(recProject).Pending == nil, "a finished loss is back in the slot: %+v", w.state(recProject).Pending))
	})
}

func s2TwoCallersLoseOneID(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		first, second := s3Send("pub-1"), s3Send("pub-1")
		second.Caller = &rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent-2", Session: "ses_02other"}
		second.OriginSubject, second.StatedSender = "envoy.roles.v1.send.session.ses_02other", ""
		second.Envelope = []byte(rcQuietEnvelope)
		var keys []string
		for _, send := range []rolelease.CanonicalSend{first, second} {
			key := rolelease.AdmissionKey(s3Gen, rolelease.SendKeyHash(*send.Caller, send.PublicationID))
			if _, err := w.oldRecord(ctx, key, send); err != nil {
				return err
			}
			keys = append(keys, key)
		}
		d, err := w.impl.owed(w.read(), keys[0], w.entry(keys[0]), rolelease.PrefixScan{}, s3MailboxStream)
		if err != nil {
			return err
		}
		if err := w.apply(ctx, d.Write); err != nil {
			return err
		}
		waiting, err := w.impl.owed(w.read(), keys[1], w.entry(keys[1]), rolelease.PrefixScan{}, s3MailboxStream)
		if err != nil {
			return err
		}
		for _, key := range keys {
			if err := w.finishLoss(ctx, key, recProject); err != nil {
				return err
			}
		}
		ids := map[string]bool{}
		for _, c := range w.notes.Stored() {
			if c.Subject == s2NoticeTopic {
				ids[s2Header(c, native.HeaderPublicationDigest)] = true
			}
		}
		return errors.Join(
			s2Expect(waiting.Step == rolelease.OwedDrain, "while the first caller's loss holds the slot the second's next step is %s, want %s", waiting.Step, rolelease.OwedDrain),
			s2Expect(len(ids) == 2, "two callers that lost one publication id were sent %d notices, want one each", len(ids)))
	})
}

func (w *s2World) entry(key string) rolelease.Entry {
	entry, _ := w.leases.Peek(key)
	return entry
}

func s2DeadlineLostNotice(impl s2Impl) error {
	var errs []error
	for _, offset := range []time.Duration{0, time.Millisecond} {
		errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			key, pub := s3Key(1), "pub-1"
			route := legacyRoute(w.leases, s3Gen)
			route.Lease = rolelease.LeaseRead{Key: route.Lease.Key, Absent: true}
			record, batch, err := rolelease.AdmitLegacyAction(key, s3Legacy(pub, rolelease.ActionKeep), route, nil)
			if err != nil {
				return err
			}
			if err := w.apply(ctx, &batch); err != nil {
				return err
			}
			w.byPub[pub] = key
			deadline := rolelease.LegacyActionDeadline(record.CreatedAt)
			synctest.Sleep(deadline.Add(offset + 2*time.Millisecond).Sub(time.Now()))
			decision, err := rolelease.DecideMoveSend(s3MoveAt(deadline.Add(offset)), record, rolelease.MoveSendEvidence{})
			if err != nil {
				return err
			}
			if !decision.Lost {
				return fmt.Errorf("the capture at %v from the deadline decided %+v, not the old-record end", offset, decision)
			}
			stage, err := rolelease.EncodeMoveDecision(s3StageKey(key), decision)
			if err != nil {
				return err
			}
			w.leases.Put(s3StageKey(key), stage)
			if err := w.impl.loseOld(w, ctx, key, func(read rolelease.Entry) (*rolelease.Batch, error) {
				held, err := rolelease.ReadRoleRecord(ctx, w.leases, s3Gen, recRole)
				if err != nil {
					return nil, err
				}
				active := *held.Lease.Active
				active.PendingImport = stageDescriptor()
				held.Lease.Active = &active
				committed, err := s3PutLease(w.leases, held.Lease)
				if err != nil {
					return nil, err
				}
				return rolelease.ApplyMoveSend(key, read, rolelease.MoveApply{Lease: committed, Stage: s3StageRead(w.leases, key)})
			}); err != nil {
				return err
			}
			return s2LostNoticed(ctx, w, s2Msg{key: key, pub: pub, project: recProject})
		}))
	}
	return errors.Join(errs...)
}

func TestTheOrdinaryExpiryPassesACopyWithItsOwnRecord(t *testing.T) {
	type impl struct {
		expire func(read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, copies rolelease.CopyRecords, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error)
		settle func(key string, read rolelease.Entry, lease rolelease.Lease, stored *rolelease.MailboxCopy, copies rolelease.CopyRecords) (rolelease.SendRecord, rolelease.Batch, error)
	}
	real := impl{expire: expiryOn, settle: rolelease.SettleSendRecord}
	rows := []recRow[impl]{
		{"in-every-state", func(i impl) error {
			var errs []error
			for _, state := range copyStates {
				errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
					bad, err := w.storeUnreadable(ctx, recProject)
					if err != nil {
						return err
					}
					sent, err := s2Sends(ctx, w.s2World, recProject, 2)
					if err != nil {
						return err
					}
					synctest.Sleep(rolelease.ExpiryWindow)
					w.recorded(bad, state)
					w.recorded(sent[0].copy, state)
					w.s2World.impl.expire = func(_ *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
						return i.expire(read, c, record, w.copyRecords(), scan, now)
					}
					unreadable, badErr := w.decideExpiry(w.read(), bad, rolelease.SendRecord{}, time.Now())
					own, ownErr := w.decideExpiry(w.read(), sent[0].copy, *w.recordOf(sent[0].copy), time.Now())
					next, err := w.decideExpiry(w.read(), sent[1].copy, *w.recordOf(sent[1].copy), time.Now())
					return errors.Join(badErr, ownErr, err,
						s2Expect(unreadable.Outcome == rolelease.ExpiryRecorded && unreadable.Write == nil, "the expiry of an unreadable copy that says %s answers %q", state, unreadable.Outcome),
						s2Expect(own.Outcome == rolelease.ExpiryRecorded && own.Write == nil, "the expiry of a copy that says %s answers %q", state, own.Outcome),
						s2Expect(next.Outcome == rolelease.ExpiryDecided && next.Notice.Sequence == sent[1].seq, "the expiry of the next copy above one that says %s answers %q", state, next.Outcome))
				}))
			}
			return errors.Join(errs...)
		}},
		{"a-kept-scan-starts-again", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				bad, err := w.storeUnreadable(ctx, recProject)
				if err != nil {
					return err
				}
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				first, err := i.expire(w.read(), m.copy, *w.recordOf(m.copy), w.copyRecords(), rolelease.PrefixScan{}, time.Now())
				if err != nil {
					return err
				}
				scan, err := w.scanPage(ctx, first.Scan)
				if err != nil {
					return err
				}
				blocked, err := i.expire(w.read(), m.copy, *w.recordOf(m.copy), w.copyRecords(), scan, time.Now())
				if err != nil || blocked.Outcome != rolelease.ExpiryBlocked {
					return fmt.Errorf("behind an unreadable copy the expiry answers %q, %v", blocked.Outcome, err)
				}
				w.recorded(bad, rolelease.CopyUnread)
				again, err := i.expire(w.read(), m.copy, *w.recordOf(m.copy), w.copyRecords(), scan, time.Now())
				return errors.Join(err, s2Expect(again.Outcome == rolelease.ExpiryScan && again.Scan.Blocker == nil, "once the blocker has its record the expiry answers %q", again.Outcome))
			})
		}},
		{"an-undecided-role", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				w.closeAs("marked")
				d, err := i.expire(w.read(), m.copy, *w.recordOf(m.copy), w.copyRecords(), rolelease.PrefixScan{}, time.Now())
				return errors.Join(err, s2Expect(d.Outcome == rolelease.ExpiryUnavailable && d.Write == nil, "the ordinary expiry under an undecided mark answers %q", d.Outcome))
			})
		}},
		{"the-send-settles-by-the-copys-record", func(i impl) error {
			var errs []error
			for state, settles := range map[rolelease.CopyState]bool{rolelease.CopyUnread: false, rolelease.CopyPending: false, rolelease.CopyTold: true} {
				for _, passed := range []bool{false, true} {
					errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
						m, err := w.send(ctx, recProject, "")
						if err != nil {
							return err
						}
						w.recorded(m.copy, state)
						if passed {
							setBound(w, m.seq, m.seq)
						}
						record, _, err := i.settle(m.key, w.entry(m.key), w.lease(), &m.copy, w.copyRecords())
						if settles {
							return errors.Join(err, s2Expect(record.State == rolelease.SendSettled, "the send of a copy that says %s is %s, passed %t", state, record.State, passed))
						}
						return s2Expect(errors.Is(err, rolelease.ErrRecordState), "the send of a copy that says %s settles as %s, passed %t: %v", state, record.State, passed, err)
					}))
				}
			}
			return errors.Join(errs...)
		}},
	}
	plain := func(read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, _ rolelease.CopyRecords, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
		return plainExpiry(read, c, record, scan, now)
	}
	recRunRows(t, real, rows, []recFault[impl]{
		{"expire-a-recorded-copy-again", "in-every-state", impl{settle: real.settle, expire: plain}},
		{"keep-a-scan-at-its-old-blocker", "a-kept-scan-starts-again", impl{settle: real.settle, expire: plain}},
		{"expire-under-an-undecided-mark", "an-undecided-role", impl{settle: real.settle, expire: func(read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, copies rolelease.CopyRecords, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			return expiryOn(unmarkedRead(read), c, record, copies, scan, now)
		}}},
		{"settle-by-the-positions", "the-send-settles-by-the-copys-record", impl{expire: real.expire, settle: func(key string, read rolelease.Entry, lease rolelease.Lease, stored *rolelease.MailboxCopy, _ rolelease.CopyRecords) (rolelease.SendRecord, rolelease.Batch, error) {
			return plainSettle(key, read, lease, stored)
		}}},
	})
}
