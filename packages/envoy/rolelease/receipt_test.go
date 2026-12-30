package rolelease_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	s2Bravo          = "BRAVO"
	s2Holder         = "ses-a"
	s2Proc           = "proc-a"
	s2Page           = 2
	s2ReasonHeader   = "Test-Reason"
	s2OriginalHeader = "Test-Original"
	s2NoticeTopic    = "notifications.envoy.kept.session.INFRA.ses_02sender"
	s2DaemonTopic    = "notifications.envoy.kept.daemon.INFRA.reviewer"
	s2RefusalKind    = "unsupported_input"
	s2NotesStream    = "99999999999999999999999999999999"
	s2SessionInbox   = "notifications.envoy.mailbox.session.ses_02sender"
)

var errS2Preempted = errors.New("another message holds the publication's id")

func s2Subject(project string) string {
	subject, err := native.RoleMailboxSubject(project, "reviewer")
	if err != nil {
		panic(err)
	}
	return subject
}

func s2DeadLetterSubject(project string) string {
	subject, err := native.RoleDeadLetterSubject(project, "reviewer")
	if err != nil {
		panic(err)
	}
	return subject
}

type s2Impl struct {
	receipt      func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error)
	refusal      func(w *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error)
	scan         func(w *s2World, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error)
	expire       func(w *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error)
	noticeStep   func(slot *rolelease.PendingSlot, p rolelease.NoticeProgress) rolelease.NoticeStep
	marker       func(role, project string, n rolelease.PendingNotice) (rolelease.Publish, error)
	bindGap      func(p rolelease.Publish, predecessor uint64) (rolelease.Publish, error)
	notice       func(slot rolelease.PendingSlot, subject string, headers native.Headers, body []byte) (rolelease.Publish, error)
	noticeBody   func(form, id, original string, readState rolelease.ReadState) []byte
	clearNotice  func(read rolelease.LeaseRead, project string, n rolelease.PendingNotice, p rolelease.NoticeProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error)
	nonce        func(read rolelease.LeaseRead, project, nonce string, decided rolelease.DecidedRecord) (*rolelease.Batch, *rolelease.PendingSlot, error)
	settle       func(w *s2World, key string, read rolelease.Entry, lease rolelease.Lease) (rolelease.SendRecord, rolelease.Batch, error)
	inputClaim   func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error)
	ownerClear   func(read rolelease.LeaseRead, owner rolelease.InputOwner, e rolelease.AttemptEvidence) (rolelease.OwnerClearDecision, error)
	cancel       func(proof rolelease.CancellationProof) bool
	refusalStep  func(state rolelease.ProjectState, p rolelease.RefusalProgress) rolelease.RefusalStep
	deadLetter   func(w *s2World, in rolelease.DeadLetterInput, last uint64) (rolelease.Publish, error)
	findDead     func(in rolelease.DeadLetterInput, start rolelease.NoticeStart, found []rolelease.MailboxCopy) (*rolelease.MailboxCopy, error)
	move         func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error)
	clearRefusal func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error)
	retention    func(w *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, records rolelease.Listing, now time.Time) (rolelease.RetentionDecision, error)
	deletes      func(read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, records rolelease.Listing) ([]uint64, error)
	deliver      func(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.CopyDelivery, error)
	claim        func(w *s2World, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error)
	landed       func(d rolelease.ReceiptDecision, err error) (rolelease.ReceiptDecision, error)
	waits        func(class rolelease.Class) bool
	split        func(b rolelease.Batch) []rolelease.Batch
	readState    func(w *s2World, n rolelease.PendingNotice) rolelease.ReadState
	verify       func(p rolelease.Publish, stored rolelease.MailboxCopy, start rolelease.NoticeStart) bool
	matches      func(p rolelease.Publish, stored rolelease.MailboxCopy, start rolelease.NoticeStart) bool
	start        func(role, project string, slot rolelease.PendingSlot, record rolelease.SendRecord, err error) rolelease.NoticeStart
	passStart    func(w *s2World, ctx context.Context, project string) error
	endOld       func(key string, read rolelease.Entry, now time.Time) (*rolelease.Batch, error)
	forward      func(w *s2World, ctx context.Context, m s2Msg) error
	find         func(record rolelease.SendRecord, found []rolelease.MailboxCopy) (rolelease.StoredCopy, bool, error)
	owed         func(read rolelease.LeaseRead, key string, entry rolelease.Entry, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error)
	loseOld      func(w *s2World, ctx context.Context, key string, end func(read rolelease.Entry) (*rolelease.Batch, error)) error
}

func s2Real() s2Impl {
	return s2Impl{
		find: rolelease.FindRoleCopy,
		receipt: func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return receiptOn(read, req, e, scan)
		},
		refusal: func(_ *s2World, read rolelease.LeaseRead, req rolelease.RefusalRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return refusalOn(read, req, e, scan)
		},
		scan: func(w *s2World, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
			return w.scanPage(ctx, scan)
		},
		expire: func(w *s2World, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			return expiryOn(read, c, record, w.copyRecords(), scan, now)
		},
		noticeStep:  rolelease.NextNoticeStep,
		marker:      rolelease.GapMarker,
		bindGap:     rolelease.BindRoleGapPredecessor,
		notice:      rolelease.SenderNotice,
		noticeBody:  s2NoticeBody,
		clearNotice: rolelease.ClearPendingNotice,
		nonce:       rolelease.ReplacePendingNonce,
		settle: func(w *s2World, key string, read rolelease.Entry, lease rolelease.Lease) (rolelease.SendRecord, rolelease.Batch, error) {
			return rolelease.SettleSendRecord(key, read, lease, w.settledCopy(key, read), w.copyRecords())
		},
		inputClaim:  plainInputClaim,
		ownerClear:  rolelease.DecideOwnerClear,
		cancel:      rolelease.CancellationPermitted,
		refusalStep: rolelease.NextRefusalStep,
		deadLetter: func(_ *s2World, in rolelease.DeadLetterInput, last uint64) (rolelease.Publish, error) {
			return rolelease.RefusalDeadLetter(in, last)
		},
		move:         rolelease.MoveRefusedPosition,
		findDead:     rolelease.FindDeadLetter,
		clearRefusal: rolelease.ClearRefusal,
		retention: func(_ *s2World, read rolelease.LeaseRead, project string, copies []rolelease.MailboxCopy, records rolelease.Listing, now time.Time) (rolelease.RetentionDecision, error) {
			return rolelease.DecideRetention(read, project, copies, records, now)
		},
		deletes: rolelease.RetentionDeletes,
		deliver: plainDelivery,
		claim: func(w *s2World, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			return rolelease.DecideClaim(context.Background(), read, req, w.presence, leasetest.NoMarkOf(read), time.Now(), false)
		},
		landed:    rolelease.ReceiptDecision.Landed,
		matches:   rolelease.StoredAs,
		start:     rolelease.NoticeStartOf,
		waits:     func(class rolelease.Class) bool { return class == rolelease.Settling },
		split:     func(b rolelease.Batch) []rolelease.Batch { return []rolelease.Batch{b} },
		readState: func(_ *s2World, n rolelease.PendingNotice) rolelease.ReadState { return n.ReadState },
		verify:    rolelease.StoredAs,
		passStart: func(*s2World, context.Context, string) error { return nil },
		endOld: func(key string, read rolelease.Entry, now time.Time) (*rolelease.Batch, error) {
			_, batch, err := rolelease.EndRecord(key, read, wholeReadAt(nil, now), now)
			if errors.Is(err, rolelease.ErrRecordState) {
				return nil, nil
			}
			return &batch, err
		},
		forward: func(w *s2World, ctx context.Context, m s2Msg) error {
			d, err := w.impl.deliver(w.lease(), m.copy, w.recordOf(m.copy))
			if err == nil && !d.Data {
				err = fmt.Errorf("the copy %d is not delivered as data", m.seq)
			}
			return err
		},
		owed:    plainOwed,
		loseOld: s2EndThenInstall,
	}
}

func (i s2Impl) with(change func(i *s2Impl)) s2Impl {
	change(&i)
	return i
}

type s2Msg struct {
	key     string
	pub     string
	project string
	seq     uint64
	copy    rolelease.MailboxCopy
}

type s2World struct {
	impl          s2Impl
	journal       *leasetest.Journal
	leases        *leasetest.Bucket
	mailbox       *leasetest.Mailbox
	notes         *leasetest.Mailbox
	presence      *leasetest.Presence
	key           string
	n             int
	byPub         map[string]string
	credits       int
	unknowns      int
	waiting       []rolelease.Batch
	budget        int
	applyHook     func(b *rolelease.Batch) *rolelease.Batch
	refusalReason string
}

func newS2World(impl s2Impl) *s2World {
	journal := leasetest.NewJournal()
	key, err := rolelease.LeaseKey(s3Gen, recRole)
	if err != nil {
		panic(err)
	}
	return &s2World{
		impl: impl, journal: journal, key: key,
		leases:        leasetest.NewBucket(rolelease.LeaseBucket, journal),
		mailbox:       leasetest.NewMailbox("ENVOY_MAILBOXES", s3MailboxStream, journal),
		notes:         leasetest.NewMailbox("ENVOY_NOTIFICATIONS", s2NotesStream, journal),
		presence:      leasetest.NewPresence(),
		byPub:         map[string]string{},
		budget:        -1,
		refusalReason: s2RefusalKind,
	}
}

func s2Run(impl s2Impl, held bool, run func(ctx context.Context, w *s2World) error) error {
	w := newS2World(impl)
	w.put(s2Lease(held))
	return run(context.Background(), w)
}

func s2Lease(held bool) rolelease.Lease {
	a := &rolelease.Active{
		Pair: leasetest.Pair(s3Gen, 1), Side: rolelease.SideRoleService,
		Projects: map[string]rolelease.ProjectState{recProject: {StreamID: s3MailboxStream}, s2Bravo: {StreamID: s3MailboxStream}},
	}
	if held {
		h := clHolder(s2Holder, s2Proc, 1, time.Now())
		a.Holder = &h
	}
	return rolelease.Lease{Generation: s3Gen, Role: recRole, Active: a}
}

func (w *s2World) put(lease rolelease.Lease) {
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		panic(fmt.Sprintf("a fixture lease does not encode: %v", err))
	}
	w.leases.Put(w.key, value)
}

func (w *s2World) change(change func(a *rolelease.Active)) {
	lease := w.lease()
	change(lease.Active)
	w.put(lease)
}

func (w *s2World) read() rolelease.LeaseRead {
	ctx := context.Background()
	read := rolelease.LeaseRead{Key: w.key}
	entry, err := w.leases.Get(ctx, w.key)
	switch {
	case err == nil:
		read.Found, read.Entry = true, entry
	case errors.Is(err, rolelease.ErrUnreadableSubject):
		read.Unreadable = true
	default:
		upTo := w.leases.LastSequence()
		absent, err := w.leases.Absent(ctx, w.key)
		read.Absent, read.Unreadable, read.UpTo = absent, err != nil, upTo
	}
	return read
}

func (w *s2World) lease() rolelease.Lease {
	entry, ok := w.leases.Peek(w.key)
	if !ok || entry.Deleted {
		return rolelease.Lease{}
	}
	lease, err := rolelease.DecodeLease(w.key, entry.Value)
	if err != nil {
		panic(fmt.Sprintf("the world's lease does not decode: %v", err))
	}
	return lease
}

func (w *s2World) state(project string) rolelease.ProjectState {
	return w.lease().Active.Projects[project]
}

func (w *s2World) revision() uint64 {
	entry, _ := w.leases.Peek(w.key)
	return entry.Revision
}

func (w *s2World) applyOrWait(ctx context.Context, batch *rolelease.Batch) error {
	err := w.apply(ctx, batch)
	if errors.Is(err, rolelease.ErrStoreFull) && w.impl.waits(batch.Class) {
		w.waiting = append(w.waiting, *batch)
	}
	return err
}

func (w *s2World) flush(ctx context.Context) error {
	waiting := w.waiting
	w.waiting = nil
	for _, batch := range waiting {
		if err := w.apply(ctx, &batch); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
			return err
		}
	}
	return nil
}

func (w *s2World) apply(ctx context.Context, batch *rolelease.Batch) error {
	if batch == nil {
		return nil
	}
	if w.applyHook != nil {
		batch = w.applyHook(batch)
	}
	_, err := w.leases.Apply(ctx, *batch)
	if err == nil && batch.UnknownSender {
		w.unknowns++
	}
	return err
}

func (w *s2World) record(key string) (rolelease.SendRecord, rolelease.Entry, error) {
	e, ok := w.leases.Peek(key)
	if !ok || e.Deleted {
		return rolelease.SendRecord{}, rolelease.Entry{}, fmt.Errorf("%w: %s holds no record", rolelease.ErrNotFound, key)
	}
	r, err := rolelease.DecodeAdmissionRecord(key, e.Value)
	if err != nil || r.Send == nil {
		return rolelease.SendRecord{}, e, fmt.Errorf("%s holds no SEND record: %v", key, err)
	}
	return *r.Send, e, nil
}

func (w *s2World) recordOf(c rolelease.MailboxCopy) *rolelease.SendRecord {
	key, ok := w.byPub[c.PublicationID]
	if !ok {
		return nil
	}
	record, _, err := w.record(key)
	if err != nil {
		return nil
	}
	return &record
}

func (w *s2World) subjectCopies(ctx context.Context, m *leasetest.Mailbox, subject string) []rolelease.MailboxCopy {
	copies, _ := m.Copies(ctx, subject, 0, 1<<20)
	return copies
}

func (w *s2World) markers(ctx context.Context, project string, n int) error {
	for i := range n {
		w.n++
		headers := native.Headers{{Name: native.HeaderMarker, Value: native.MarkerGap}, {Name: native.HeaderGapKind, Value: native.GapKindExpired}}
		p, err := w.impl.bindGap(rolelease.Publish{Subject: s2Subject(project), MsgID: fmt.Sprintf("gap-other-%d-%d", w.n, i), Headers: headers}, w.lastOn(ctx, w.mailbox, s2Subject(project)))
		if err != nil {
			return err
		}
		if _, err := w.mailbox.Publish(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

func (w *s2World) lastOn(ctx context.Context, m *leasetest.Mailbox, subject string) uint64 {
	copies := w.subjectCopies(ctx, m, subject)
	if len(copies) == 0 {
		return 0
	}
	return copies[len(copies)-1].Sequence
}

func (w *s2World) send(ctx context.Context, project, stop string) (s2Msg, error) {
	w.n++
	send := s3Send(fmt.Sprintf("pub-%d", w.n))
	send.Project = project
	return w.admit(ctx, s3Key(w.n), send, stop)
}

func (w *s2World) admit(ctx context.Context, key string, send rolelease.CanonicalSend, stop string) (s2Msg, error) {
	return w.admitSelected(ctx, key, send, s3Selected(), stop)
}

func (w *s2World) admitSelected(ctx context.Context, key string, send rolelease.CanonicalSend, answer rolelease.SelectedAnswer, stop string) (s2Msg, error) {
	return w.admitFound(ctx, s3NewIn(w.leases, key, send), send, answer, stop)
}

func (w *s2World) admitFound(ctx context.Context, found rolelease.SendLookup, send rolelease.CanonicalSend, answer rolelease.SelectedAnswer, stop string) (s2Msg, error) {
	_, batch, err := rolelease.AdmitSend(send, found, answer)
	if err != nil {
		return s2Msg{}, err
	}
	if err := w.apply(ctx, &batch); err != nil {
		return s2Msg{}, err
	}
	w.byPub[send.PublicationID] = found.Key
	msg := s2Msg{key: found.Key, pub: send.PublicationID, project: send.Project}
	if stop == "admitted" {
		return msg, nil
	}
	return w.store(ctx, msg, stop)
}

func (w *s2World) store(ctx context.Context, msg s2Msg, stop string) (s2Msg, error) {
	record, _, err := w.record(msg.key)
	if err != nil {
		return msg, err
	}
	publish, err := copyOf(record, s3MailboxStream, w.lastOn(ctx, w.mailbox, s2Subject(msg.project)))
	if err != nil {
		return msg, err
	}
	published, err := w.mailbox.Publish(ctx, publish)
	if err != nil {
		return msg, err
	}
	stored, err := w.mailbox.Get(ctx, published.Sequence)
	if err != nil {
		return msg, err
	}
	copy, err := rolelease.VerifyRoleCopy(record, published, stored)
	if err != nil {
		return msg, err
	}
	msg.seq, msg.copy = copy.Sequence, stored
	if stop == "copied" {
		return msg, nil
	}
	return msg, w.complete(ctx, msg.key, copy, stop)
}

func (w *s2World) complete(ctx context.Context, key string, copy rolelease.StoredCopy, stop string) error {
	record, read, err := w.record(key)
	if err != nil || record.State != rolelease.SendAccepting {
		return err
	}
	index, err := rolelease.IndexWrite(key, record, copy)
	if err != nil {
		return err
	}
	if err := w.apply(ctx, &index); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
		return err
	}
	if stop == "indexed" {
		return nil
	}
	landed, _ := w.leases.Peek(index.Ops[0].Key)
	w.n++
	_, batch, err := rolelease.MarkStored(key, read, copy, landed, s3Hex(0x7000+w.n))
	if err != nil {
		return err
	}
	if err := w.apply(ctx, &batch); err != nil {
		return err
	}
	if stop == "wake" {
		return nil
	}
	return w.wake(ctx, key)
}

func (w *s2World) wake(ctx context.Context, key string) error {
	record, read, err := w.record(key)
	if err != nil || !record.WakePending {
		return err
	}
	wake, err := rolelease.RoleWake(record, s3WakeSubject, nil)
	if err != nil {
		return err
	}
	if _, err := w.notes.Publish(ctx, wake); err != nil {
		return err
	}
	_, batch, err := rolelease.ClearWake(key, read)
	if err != nil {
		return err
	}
	return w.apply(ctx, &batch)
}

func (w *s2World) completeAccepting(ctx context.Context, pub string) error {
	key, ok := w.byPub[pub]
	if !ok {
		return fmt.Errorf("no record of %s", pub)
	}
	record, _, err := w.record(key)
	if err != nil || record.State != rolelease.SendAccepting {
		return err
	}
	copy, found, err := w.impl.find(record, w.subjectCopies(ctx, w.mailbox, s2Subject(record.Project)))
	if err != nil || !found {
		return err
	}
	return w.complete(ctx, key, copy, "")
}

func (w *s2World) evidence(ctx context.Context, seq uint64) copyEvidence {
	e := copyEvidence{Copies: w.copyRecords()}
	if c, err := w.mailbox.Get(ctx, seq); err == nil {
		e.Stored, e.Record = &c, w.recordOf(c)
		return e
	}
	listing, err := w.leases.List(ctx, fmt.Sprintf("seq.%d.%s.*.%d", s3Gen, recRole, seq))
	if err != nil {
		return e
	}
	for _, entry := range listing.Entries {
		if entry.Deleted {
			continue
		}
		index, err := rolelease.DecodeIndexEntry(entry.Key, entry.Value)
		if err != nil {
			continue
		}
		if record, _, err := w.record(index.Admission); err == nil {
			e.Record = &record
		}
	}
	return e
}

func (w *s2World) req(msg s2Msg) rolelease.ReceiptRequest {
	return rolelease.ReceiptRequest{
		Session: s2Holder, ClientInstanceID: s2Proc, Pair: w.lease().Active.Pair, Scope: succScope(recProject, s2Bravo),
		Project: msg.project, PublicationID: msg.pub, Sequence: msg.seq,
	}
}

func (w *s2World) receipt(ctx context.Context, req rolelease.ReceiptRequest, help bool) (rolelease.ReceiptDecision, error) {
	var scan rolelease.PrefixScan
	for range 60 {
		d, err := w.impl.receipt(w, w.read(), req, w.evidence(ctx, req.Sequence), scan)
		if err != nil {
			return d, err
		}
		scan = d.Scan
		switch {
		case d.Outcome == rolelease.ReceiptRetry && d.Help == rolelease.HelpScan:
			if scan, err = w.impl.scan(w, ctx, scan); err != nil {
				return d, err
			}
			continue
		case d.Outcome == rolelease.ReceiptRetry && help && d.Help != "":
			progressed, err := w.help(ctx, req, d)
			if err != nil || !progressed {
				return d, err
			}
			continue
		case d.Write != nil:
			d, err = w.impl.landed(d, w.applyOrWait(ctx, d.Write))
			if errors.Is(err, rolelease.ErrConditionFailed) {
				continue
			}
			if err == nil && d.Outcome == rolelease.ReceiptCommitted {
				if d.Credit {
					w.credits++
				}
				err = w.settle(ctx, req.PublicationID)
			}
			return d, err
		}
		return d, nil
	}
	return rolelease.ReceiptDecision{}, errors.New("the receipt reached no answer")
}

func (w *s2World) receive(ctx context.Context, m s2Msg) error {
	d, err := w.receipt(ctx, w.req(m), true)
	if err == nil && d.Outcome != rolelease.ReceiptCommitted {
		err = fmt.Errorf("the receipt of %s answers %q", m.pub, d.Outcome)
	}
	return err
}

func (w *s2World) help(ctx context.Context, req rolelease.ReceiptRequest, d rolelease.ReceiptDecision) (bool, error) {
	switch d.Help {
	case rolelease.HelpComplete:
		return true, w.completeAccepting(ctx, req.PublicationID)
	case rolelease.HelpBlocker:
		before := w.revision()
		if _, err := w.expireCopy(ctx, *d.Blocker); err != nil {
			return false, err
		}
		return w.revision() != before, nil
	case rolelease.HelpDrain:
		return w.drain(ctx, req.Project)
	}
	return false, nil
}

func (w *s2World) settle(ctx context.Context, pub string) error {
	key, ok := w.byPub[pub]
	if !ok {
		return nil
	}
	_, read, err := w.record(key)
	if err != nil {
		return nil
	}
	_, batch, err := w.impl.settle(w, key, read, w.lease())
	if errors.Is(err, rolelease.ErrRecordState) {
		return nil
	}
	if err != nil {
		return err
	}
	return w.apply(ctx, &batch)
}

func (w *s2World) decided(slot rolelease.PendingSlot) rolelease.DecidedRecord {
	key, err := slot.AdmissionKey(w.lease().Generation)
	if err != nil {
		return rolelease.DecidedRecord{}
	}
	read, ok := w.leases.Peek(key)
	if !ok {
		read = rolelease.Entry{Key: key, Deleted: true}
	}
	return rolelease.DecidedRecord{Key: key, Read: read}
}

func (w *s2World) settledCopy(key string, read rolelease.Entry) *rolelease.MailboxCopy {
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil || record.Send == nil || record.Send.Copy == nil {
		return nil
	}
	c, err := w.mailbox.Get(context.Background(), record.Send.Copy.Sequence)
	if err != nil {
		return nil
	}
	return &c
}

func (w *s2World) expire(ctx context.Context, project string) (rolelease.ExpiryDecision, error) {
	if _, err := w.drain(ctx, project); err != nil {
		return rolelease.ExpiryDecision{}, err
	}
	scan, err := rolelease.NewPrefixScan(w.lease(), project, rolelease.MaxCounter)
	if err != nil {
		return rolelease.ExpiryDecision{}, err
	}
	for range 200 {
		if scan.Blocker != nil || scan.Complete() {
			break
		}
		if scan, err = w.impl.scan(w, ctx, scan); err != nil {
			return rolelease.ExpiryDecision{}, err
		}
	}
	if scan.Blocker == nil {
		return rolelease.ExpiryDecision{}, nil
	}
	return w.expireCopy(ctx, *scan.Blocker)
}

func (w *s2World) decideExpiry(read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, now time.Time) (rolelease.ExpiryDecision, error) {
	return scannedExpiry(func(scan rolelease.PrefixScan) (rolelease.ExpiryDecision, error) {
		return w.impl.expire(w, read, c, record, scan, now)
	}, func(scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
		return w.impl.scan(w, context.Background(), scan)
	})
}

func scannedExpiry(decide func(scan rolelease.PrefixScan) (rolelease.ExpiryDecision, error), advance func(scan rolelease.PrefixScan) (rolelease.PrefixScan, error)) (rolelease.ExpiryDecision, error) {
	var scan rolelease.PrefixScan
	for range 200 {
		d, err := decide(scan)
		if err != nil || d.Outcome != rolelease.ExpiryScan {
			return d, err
		}
		if scan, err = advance(d.Scan); err != nil {
			return rolelease.ExpiryDecision{}, err
		}
	}
	return rolelease.ExpiryDecision{}, errors.New("the expiry's prefix scan did not end in 200 pages")
}

func (w *s2World) expireCopy(ctx context.Context, c rolelease.MailboxCopy) (rolelease.ExpiryDecision, error) {
	if err := w.completeAccepting(ctx, c.PublicationID); err != nil {
		return rolelease.ExpiryDecision{}, err
	}
	for range 5 {
		record := w.recordOf(c)
		if record == nil {
			return rolelease.ExpiryDecision{}, fmt.Errorf("the copy at %d has no admission record", c.Sequence)
		}
		d, err := w.decideExpiry(w.read(), c, *record, time.Now())
		if err != nil || d.Write == nil {
			return d, err
		}
		if err := w.step(); err != nil {
			return d, err
		}
		err = w.applyOrWait(ctx, d.Write)
		switch {
		case errors.Is(err, rolelease.ErrConditionFailed):
			continue
		case errors.Is(err, rolelease.ErrStoreFull):
			return rolelease.ExpiryDecision{Outcome: d.Outcome}, nil
		case err != nil:
			return d, err
		}
		project, _ := rolelease.CopyProject(c)
		_, err = w.drain(ctx, project)
		return d, err
	}
	return rolelease.ExpiryDecision{}, errors.New("the expiry decision met a changed lease on each of 5 attempts")
}

func (w *s2World) step() error {
	switch {
	case w.budget == 0:
		return errS3Crash
	case w.budget > 0:
		w.budget--
	}
	return nil
}

func (w *s2World) scanPage(ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
	lease, err := w.read().Record()
	if err != nil {
		return scan, err
	}
	return rolelease.ScanPrefix(ctx, w.leases, lease, w.mailbox, scan, s2Page)
}

func (w *s2World) startRead(project string, slot rolelease.PendingSlot) rolelease.NoticeStart {
	return w.startOf(project, slot, w.decided(slot).Read)
}

func (w *s2World) startOf(project string, slot rolelease.PendingSlot, read rolelease.Entry) rolelease.NoticeStart {
	if read.Deleted {
		return w.impl.start(recRole, project, slot, rolelease.SendRecord{}, rolelease.ErrNotFound)
	}
	record, err := rolelease.DecodeAdmissionRecord(read.Key, read.Value)
	if err != nil || record.Send == nil {
		return w.impl.start(recRole, project, slot, rolelease.SendRecord{}, fmt.Errorf("%q holds no SEND record: %v", read.Key, err))
	}
	return w.impl.start(recRole, project, slot, *record.Send, nil)
}

func (w *s2World) records(ctx context.Context) rolelease.Listing {
	generation := w.lease().Generation
	listing, err := w.leases.List(ctx, fmt.Sprintf("adm.%d.*", generation), fmt.Sprintf("copy.%d.%s.*", generation, recRole))
	if err != nil {
		panic(fmt.Sprintf("the world's records do not list: %v", err))
	}
	return listing
}

// copyRecords lists the records of the role's copies as the bucket holds them now.
func (w *s2World) copyRecords() rolelease.CopyRecords {
	info, err := rolelease.ParseKey(w.key)
	if err != nil {
		panic(err)
	}
	listing, err := w.leases.List(context.Background(), fmt.Sprintf("copy.%d.%s.*", info.Generation, info.Role))
	if err != nil {
		panic(fmt.Sprintf("the world's copy records do not list: %v", err))
	}
	records, err := rolelease.ReadCopyRecords(info.Generation, info.Role, listing)
	if err != nil {
		panic(fmt.Sprintf("the world's copy records do not read: %v", err))
	}
	return records
}

func (w *s2World) admissionKeyOf(pub string) (string, error) {
	key, ok := w.byPub[pub]
	if !ok {
		return "", rolelease.ErrNotFound
	}
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return "", err
	}
	lease, err := rolelease.ReadRoleRecord(context.Background(), w.leases, info.Generation, recRole)
	if err != nil {
		return "", err
	}
	found, _, ok, err := rolelease.FindAdmission(context.Background(), w.leases, lease, info.IDHash, time.Now())
	if err == nil && !ok {
		err = fmt.Errorf("no generation of the chain from %s holds a record: %w", key, rolelease.ErrNotFound)
	}
	return found, err
}

func (w *s2World) admissionOf(pub string) (rolelease.SendRecord, error) {
	key, err := w.admissionKeyOf(pub)
	if err != nil {
		return rolelease.SendRecord{}, err
	}
	record, _, err := w.record(key)
	return record, err
}

func (w *s2World) findMarker(ctx context.Context, project string, n rolelease.PendingNotice) *rolelease.MailboxCopy {
	return w.markerOf(ctx, project, n, rolelease.NoticeStart{})
}

func (w *s2World) markerOf(ctx context.Context, project string, n rolelease.PendingNotice, start rolelease.NoticeStart) *rolelease.MailboxCopy {
	want, err := w.impl.marker(recRole, project, n)
	if err != nil {
		return nil
	}
	for _, c := range w.subjectCopies(ctx, w.mailbox, s2Subject(project)) {
		if w.impl.matches(want, c, start) {
			return &c
		}
	}
	return nil
}

func s2Destination(kind rolelease.CallerKind) string {
	if kind == rolelease.CallerDaemon {
		return s2DaemonTopic
	}
	return s2NoticeTopic
}

func (w *s2World) noticeForm(pub string) (string, string, string) {
	if record, err := w.admissionOf(pub); err == nil && record.SenderKind == rolelease.CallerDaemon && record.Notice != nil {
		return s2Destination(record.SenderKind), "daemon", record.Notice.DedupeKey
	}
	return s2NoticeTopic, "session", pub
}

func (w *s2World) noticePublish(slot rolelease.PendingSlot) (rolelease.Publish, error) {
	pub, readState, reason := "", rolelease.ReadState(""), rolelease.NoticeRefused
	switch {
	case slot.Notice != nil:
		pub, readState, reason = slot.Notice.PublicationID, w.impl.readState(w, *slot.Notice), slot.Notice.Reason
	case slot.Refusal != nil:
		pub = slot.Refusal.PublicationID
	}
	subject, form, original := w.noticeForm(pub)
	probe, err := rolelease.SenderNotice(slot, subject, nil, nil)
	if err != nil {
		return rolelease.Publish{}, err
	}
	headers := native.Headers{{Name: s2ReasonHeader, Value: string(reason)}}
	var send *rolelease.SendRecord
	if record, err := w.admissionOf(pub); err == nil {
		send = &record
	}
	if at := rolelease.NoticeOriginal(slot, send); at != nil {
		headers = append(headers, native.HeaderField{Name: s2OriginalHeader, Value: fmt.Sprintf("%s %d", at.StreamID, at.Sequence)})
	}
	return w.impl.notice(slot, subject, headers, w.impl.noticeBody(form, probe.MsgID, original, readState))
}

func (w *s2World) findNotice(slot rolelease.PendingSlot) *rolelease.MailboxCopy {
	want, err := w.noticePublish(slot)
	if err != nil {
		return nil
	}
	for _, c := range w.notes.Stored() {
		if w.impl.matches(want, c, rolelease.NoticeStart{}) {
			return &c
		}
	}
	return nil
}

func (w *s2World) publish(ctx context.Context, m *leasetest.Mailbox, p rolelease.Publish, start rolelease.NoticeStart) (*rolelease.MailboxCopy, error) {
	if err := w.step(); err != nil {
		return nil, err
	}
	if p.Kind == rolelease.WriteExpiryMarker || p.Kind == rolelease.WriteLossMarker {
		var err error
		p, err = w.impl.bindGap(p, w.lastOn(ctx, m, p.Subject))
		if err != nil {
			return nil, err
		}
	}
	published, err := m.Publish(ctx, p)
	switch {
	case errors.Is(err, rolelease.ErrAnswerLost):
		return nil, nil
	case err != nil:
		return nil, err
	}
	stored, err := m.Get(ctx, published.Sequence)
	if err != nil || !w.impl.verify(p, stored, start) {
		return nil, errS2Preempted
	}
	return &stored, nil
}

func (w *s2World) applyStep(ctx context.Context, batch *rolelease.Batch) error {
	if err := w.step(); err != nil {
		return err
	}
	return w.applyOrWait(ctx, batch)
}

func (w *s2World) drain(ctx context.Context, project string) (bool, error) {
	slot := w.state(project).Pending
	switch {
	case slot == nil:
		return false, nil
	case slot.Refusal != nil:
		return w.helpRefusal(ctx, project)
	}
	if err := w.impl.passStart(w, ctx, project); err != nil {
		return false, err
	}
	return w.drainFrom(ctx, project, w.startRead(project, *slot))
}

func (w *s2World) drainFrom(ctx context.Context, project string, start rolelease.NoticeStart) (bool, error) {
	progressed := false
	var marker, notice *rolelease.MailboxCopy
	for range 12 {
		slot := w.state(project).Pending
		if slot == nil || slot.Notice == nil {
			return progressed, nil
		}
		n := *slot.Notice
		progress := rolelease.NoticeProgress{Marker: w.markerOf(ctx, project, n, start), Notice: w.findNotice(*slot), Start: start}
		if progress.Marker == nil {
			progress.Marker = marker
		}
		if progress.Notice == nil {
			progress.Notice = notice
		}
		switch w.impl.noticeStep(slot, progress) {
		case rolelease.NoticeStoreMarker:
			p, err := w.impl.marker(recRole, project, n)
			if err != nil {
				return progressed, err
			}
			switch stored, err := w.publish(ctx, w.mailbox, p, start); {
			case errors.Is(err, rolelease.ErrStoreFull):
				return progressed, nil
			case err != nil && !errors.Is(err, errS2Preempted):
				return progressed, err
			default:
				marker = stored
			}
		case rolelease.NoticePublish:
			p, err := w.noticePublish(*slot)
			if err != nil {
				return progressed, err
			}
			switch stored, err := w.publish(ctx, w.notes, p, start); {
			case errors.Is(err, rolelease.ErrStoreFull):
				return progressed, nil
			case errors.Is(err, errS2Preempted):
				batch, _, err := w.impl.nonce(w.read(), project, n.Nonce, w.decided(*slot))
				if err != nil {
					return progressed, err
				}
				if err := w.applyStep(ctx, batch); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
					return progressed, err
				}
			case err != nil:
				return progressed, err
			default:
				notice = stored
			}
		case rolelease.NoticeClear:
			batch, err := w.impl.clearNotice(w.read(), project, n, progress, w.decided(*slot))
			if err != nil {
				return progressed, err
			}
			if err := w.applyStep(ctx, batch); errors.Is(err, rolelease.ErrStoreFull) {
				return progressed, nil
			} else if err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
				return progressed, err
			}
			return true, nil
		default:
			return progressed, nil
		}
		progressed = true
	}
	return progressed, nil
}

func (w *s2World) deadLetterInput(project string, refusal rolelease.PendingRefusal) rolelease.DeadLetterInput {
	in := rolelease.DeadLetterInput{Role: recRole, Project: project, Refusal: refusal}
	if entry := w.entry(rolelease.AdmissionKey(w.lease().Generation, refusal.IDHash)); len(entry.Value) > 0 && !entry.Deleted {
		if record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value); err == nil && record.Send != nil {
			in.Routing, _ = record.Send.SenderRouting(s2Destination(record.Send.SenderKind))
		}
	}
	return in
}

func (w *s2World) deadLetters(ctx context.Context, project string) []rolelease.MailboxCopy {
	return w.subjectCopies(ctx, w.notes, s2DeadLetterSubject(project))
}

func (w *s2World) helpRefusal(ctx context.Context, project string) (bool, error) {
	return w.helpRefusalFrom(ctx, project, w.decided)
}

func (w *s2World) helpRefusalFrom(ctx context.Context, project string, sendRead func(slot rolelease.PendingSlot) rolelease.DecidedRecord) (bool, error) {
	slot := w.state(project).Pending
	if slot == nil || slot.Refusal == nil {
		return false, nil
	}
	start := w.startOf(project, *slot, sendRead(*slot).Read)
	progressed := false
	for range 12 {
		state := w.state(project)
		if state.Pending == nil || state.Pending.Refusal == nil {
			return progressed, nil
		}
		refusal := *state.Pending.Refusal
		in := w.deadLetterInput(project, refusal)
		dl, err := w.impl.findDead(in, start, w.deadLetters(ctx, project))
		if err != nil {
			return progressed, err
		}
		progress := rolelease.RefusalProgress{DeadLetter: dl, DeadLetterRead: true, Notice: w.findNotice(*state.Pending), Start: start}
		switch w.impl.refusalStep(state, progress) {
		case rolelease.RefusalStoreDeadLetter:
			p, err := w.impl.deadLetter(w, in, w.lastOn(ctx, w.notes, s2DeadLetterSubject(project)))
			if err != nil {
				return progressed, err
			}
			if err := w.step(); err != nil {
				return progressed, err
			}
			if _, err := w.notes.Publish(ctx, p); errors.Is(err, rolelease.ErrStoreFull) {
				return progressed, nil
			} else if err != nil && !errors.Is(err, rolelease.ErrConditionFailed) && !errors.Is(err, rolelease.ErrAnswerLost) {
				return progressed, err
			}
		case rolelease.RefusalMovePosition:
			batch, err := w.impl.move(w.read(), project, refusal, progress, sendRead(*state.Pending))
			if err != nil {
				return progressed, err
			}
			if err := w.applyStep(ctx, batch); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
				return progressed, err
			}
		case rolelease.RefusalPublishNotice:
			p, err := w.noticePublish(*state.Pending)
			if err != nil {
				return progressed, err
			}
			if _, err := w.publish(ctx, w.notes, p, start); errors.Is(err, rolelease.ErrStoreFull) {
				return progressed, nil
			} else if err != nil {
				return progressed, err
			}
		case rolelease.RefusalClear:
			batch, err := w.impl.clearRefusal(w.read(), project, refusal, progress, sendRead(*state.Pending))
			if err != nil {
				return progressed, err
			}
			if err := w.applyStep(ctx, batch); err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
				return progressed, err
			}
			return true, nil
		default:
			return progressed, nil
		}
		progressed = true
	}
	return progressed, nil
}

func (w *s2World) refuse(ctx context.Context, req rolelease.ReceiptRequest, complete bool) (rolelease.ReceiptDecision, error) {
	var scan rolelease.PrefixScan
	for range 60 {
		d, err := w.impl.refusal(w, w.read(), rolelease.RefusalRequest{Receipt: req, Reason: w.refusalReason}, w.evidence(ctx, req.Sequence), scan)
		if err != nil {
			return d, err
		}
		scan = d.Scan
		switch {
		case d.Outcome == rolelease.ReceiptRetry && d.Help == rolelease.HelpScan:
			if scan, err = w.impl.scan(w, ctx, scan); err != nil {
				return d, err
			}
			continue
		case d.Write != nil:
			d, err = w.impl.landed(d, w.applyOrWait(ctx, d.Write))
			if errors.Is(err, rolelease.ErrConditionFailed) {
				continue
			}
			if err != nil {
				return d, err
			}
			if d.Outcome == rolelease.ReceiptRefusalInstalled {
				if d.Credit {
					w.credits++
				}
				if complete {
					_, err = w.helpRefusal(ctx, req.Project)
				}
			}
			return d, err
		}
		return d, nil
	}
	return rolelease.ReceiptDecision{}, errors.New("the refusal reached no answer")
}

func (w *s2World) takeOver(ctx context.Context, session, proc string, context int) error {
	for range 3 {
		d, err := w.impl.claim(w, w.read(), claimIn(rolelease.ClaimRequest{
			Session: session, ClientInstanceID: proc, Projects: []string{recProject, s2Bravo},
			Mode: rolelease.ClaimHard, Coordinator: true,
		}, context))
		if err != nil {
			return err
		}
		if d.Outcome != rolelease.ClaimGranted {
			return fmt.Errorf("the claim by %s answers %q", session, d.Outcome)
		}
		if err := w.apply(ctx, d.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
			return err
		}
	}
	return errors.New("the claim met a changed lease on each of 3 attempts")
}

func (w *s2World) notices(kind rolelease.WriteKind) []leasetest.Landed {
	return w.journal.Of(kind)
}

func s2NoticeBody(form, id, original string, readState rolelease.ReadState) []byte {
	v := map[string]string{"dedupe_key": original}
	if form == "session" {
		v = map[string]string{"event_id": id, "dedupe_key": id}
	}
	if readState != "" {
		v["read_state"] = string(readState)
	}
	body, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return body
}

func (w *s2World) noticeOf(pub string) (rolelease.MailboxCopy, map[string]string, bool) {
	for _, c := range w.notes.Stored() {
		if (c.Subject == s2NoticeTopic || c.Subject == s2DaemonTopic) && strings.HasPrefix(c.MsgID, "role-expired:"+pub+":") {
			var body map[string]string
			if err := json.Unmarshal(c.Body, &body); err != nil {
				return c, nil, false
			}
			return c, body, true
		}
	}
	return rolelease.MailboxCopy{}, nil, false
}

func s2Expect(cond bool, format string, args ...any) error { return s3Expect(cond, format, args...) }

func s2Outcome(what string, d rolelease.ReceiptDecision, want rolelease.ReceiptOutcome) error {
	if d.Outcome != want {
		return fmt.Errorf("%s answers %q (help %q), want %q", what, d.Outcome, d.Help, want)
	}
	return nil
}

func s2NoWrite(what string, w *s2World, before uint64) error {
	if after := w.leases.LastSequence(); after != before {
		return fmt.Errorf("%s wrote the lease bucket: its last sequence moved from %d to %d", what, before, after)
	}
	return nil
}

func s2Answer(d rolelease.ReceiptDecision, seq uint64) (native.RoleReceiptAnswer, error) {
	answer, ok := d.Answer(seq)
	if !ok {
		return answer, fmt.Errorf("the decision %q has no shared receipt answer", d.Outcome)
	}
	data, err := native.EncodeRoleReceiptAnswer(answer)
	if err != nil {
		return answer, err
	}
	return native.DecodeRoleReceiptAnswer(data)
}

func (w *s2World) noticeCount(pub string) int {
	n := 0
	for _, c := range w.notes.Stored() {
		if (c.Subject == s2NoticeTopic || c.Subject == s2DaemonTopic) && strings.HasPrefix(c.MsgID, "role-expired:"+pub+":") {
			n++
		}
	}
	return n
}

func (w *s2World) markerCount(project string) int {
	n := 0
	for _, c := range w.mailbox.Stored() {
		if c.Subject == s2Subject(project) && strings.HasPrefix(c.MsgID, "role-gap:") {
			n++
		}
	}
	return n
}

func blindWrite(w *s2World, batch *rolelease.Batch) *rolelease.Batch {
	if batch == nil {
		return nil
	}
	ops := slices.Clone(batch.Ops)
	for i, op := range ops {
		if e, ok := w.leases.Peek(op.Key); ok && op.Op == rolelease.OpUpdate {
			ops[i].Revision = e.Revision
		}
	}
	blind := rolelease.NewBatch(batch.Bucket, batch.Kinds, ops...)
	return &blind
}

func TestOldHolderReceiptCannotMoveRoleLeasePosition(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"paused-receipt", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				session, err := w.send(ctx, s2Bravo, "")
				if err != nil {
					return err
				}
				req := w.req(m)
				read := w.read()
				d, err := impl.receipt(w, read, req, w.evidence(ctx, m.seq), rolelease.PrefixScan{})
				if err != nil {
					return err
				}
				if err := s2Outcome("A's receipt decided on its read", d, rolelease.ReceiptCommitted); err != nil {
					return err
				}
				if err := w.takeOver(ctx, "ses-b", "proc-b", 2); err != nil {
					return err
				}
				before := w.lease()
				record, _, _ := w.record(m.key)
				if err := w.apply(ctx, d.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
					return fmt.Errorf("A's paused receipt resumed at its compare-and-set answers %v, want a failed condition", err)
				}
				again, err := w.receipt(ctx, req, false)
				if err != nil {
					return err
				}
				after := w.lease()
				still, _, _ := w.record(m.key)
				return errors.Join(
					s2Outcome("A's receipt decided again after B's claim", again, rolelease.ReceiptOtherHolder),
					s2Expect(reflect.DeepEqual(after, before), "the refused receipt changed the lease from %+v to %+v", before.Active.Projects, after.Active.Projects),
					s2Expect(still.State == record.State, "the refused receipt moved the record from %s to %s", record.State, still.State),
					s2Expect(w.credits == 0, "the refused receipt earned delivery credit"),
					s2Expect(session.seq != 0, "the interleaved project's copy was not stored"),
				)
			})
		}},
		{"foreign-pair-below-position", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				req := w.req(m)
				if _, err := w.receipt(ctx, req, false); err != nil {
					return err
				}
				stale := req
				stale.Pair.Count--
				before := w.leases.LastSequence()
				d, err := w.receipt(ctx, stale, false)
				if err != nil {
					return err
				}
				return errors.Join(s2Outcome("a receipt at a foreign pair below the position", d, rolelease.ReceiptOtherPair), s2NoWrite("the foreign-pair receipt", w, before))
			})
		}},
	}
	pairOnlyOnce := s2Real().with(func(i *s2Impl) {
		var first *rolelease.LeaseRead
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			if first == nil {
				first = &read
			}
			d, err := receiptOn(*first, req, e, scan)
			if d.Write != nil {
				d.Write = blindWrite(w, d.Write)
			}
			return d, err
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"check pair only before the final conditional write", "paused-receipt", pairOnlyOnce},
	})
}

func TestRoleReceiptNeverMovesSessionPosition(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"session-and-role-mail", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				role1, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				session, err := w.mailbox.Publish(ctx, rolelease.Publish{Subject: s2SessionInbox + "." + clContext(s2Holder, 1), MsgID: "session-copy", Headers: succOrigin(s3Origin, recProject), Body: []byte("session mail")})
				if err != nil {
					return err
				}
				role2, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if d, err := w.receipt(ctx, w.req(role1), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
					return fmt.Errorf("the role receipt of %d answers %q %v", role1.seq, d.Outcome, err)
				}
				sessionReq := w.req(role1)
				sessionReq.Sequence, sessionReq.PublicationID = session.Sequence, "session-copy"
				before := w.leases.LastSequence()
				d, err := w.receipt(ctx, sessionReq, false)
				if err != nil {
					return err
				}
				if err := errors.Join(s2Outcome("a role receipt that names a session copy", d, rolelease.ReceiptNotOwed), s2NoWrite("the role receipt of a session copy", w, before)); err != nil {
					return err
				}
				for _, m := range []s2Msg{role2} {
					if d, err := w.receipt(ctx, w.req(m), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
						return fmt.Errorf("the role receipt of %d answers %q %v", m.seq, d.Outcome, err)
					}
				}
				stored, err := w.mailbox.Get(ctx, session.Sequence)
				return errors.Join(err,
					s2Expect(w.state(recProject).Handled == role2.seq, "the role position is %d, want %d", w.state(recProject).Handled, role2.seq),
					s2Expect(stored.Subject != s2Subject(recProject), "the session copy is on the role mailbox"),
				)
			})
		}},
	}
	shared := s2Real().with(func(i *s2Impl) {
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			if e.Stored != nil && !strings.HasPrefix(e.Stored.Subject, native.RoleMailboxPrefix) {
				role := *e.Stored
				role.Subject, role.PublicationID = s2Subject(req.Project), req.PublicationID
				e.Stored = &role
			}
			return receiptOn(read, req, e, scan)
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{{"share role and session progress", "session-and-role-mail", shared}})
}

func TestReceiptMovesOnlyItsProjectPosition(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"two-projects", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				alpha, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				bravo, err := w.send(ctx, s2Bravo, "")
				if err != nil {
					return err
				}
				w.change(func(a *rolelease.Active) {
					state := a.Projects[s2Bravo]
					state.ExposedThrough, state.UncertainThrough = 9, 3
					a.Projects[s2Bravo] = state
				})
				before := w.lease()
				d, err := w.receipt(ctx, w.req(alpha), false)
				if err != nil {
					return err
				}
				after := w.lease()
				want := before.Active.Projects[recProject]
				want.Handled = alpha.seq
				return errors.Join(
					s2Outcome("the ALPHA receipt", d, rolelease.ReceiptCommitted),
					s2Expect(after.Active.Projects[s2Bravo] == before.Active.Projects[s2Bravo], "the ALPHA receipt changed BRAVO from %+v to %+v", before.Active.Projects[s2Bravo], after.Active.Projects[s2Bravo]),
					s2Expect(reflect.DeepEqual(after.Active.Projects[recProject], want), "the ALPHA receipt left %+v, want %+v", after.Active.Projects[recProject], want),
					s2Expect(bravo.seq > alpha.seq, "BRAVO's copy is not after ALPHA's"),
				)
			})
		}},
	}
	allProjects := s2Real().with(func(i *s2Impl) {
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := receiptOn(read, req, e, scan)
			if d.Write != nil {
				d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) {
					for project, state := range l.Active.Projects {
						state.Handled = max(state.Handled, req.Sequence)
						l.Active.Projects[project] = state
					}
				})
			}
			return d, err
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{{"move all projects at one receipt", "two-projects", allProjects}})
}

func TestAReceiptAtOrBelowThePositionChangesNothing(t *testing.T) {
	noop := func(w *s2World, what string, req rolelease.ReceiptRequest, wantPosition uint64) error {
		before := w.leases.LastSequence()
		credits := w.credits
		d, err := w.receipt(context.Background(), req, false)
		if err != nil {
			return err
		}
		answer, err := s2Answer(d, req.Sequence)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		return errors.Join(
			s2Expect(answer.Outcome == native.ReceiptOutcomeSuccess && answer.Position == wantPosition, "%s answers %+v, want success at position %d", what, answer, wantPosition),
			s2NoWrite(what, w, before),
			s2Expect(w.credits == credits, "%s earned delivery credit", what),
		)
	}
	rows := []recRow[s2Impl]{
		{"lost-answer-replay", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.leases.LoseNextAnswer()
				if _, err := w.receipt(ctx, w.req(m), false); !errors.Is(err, rolelease.ErrAnswerLost) {
					return fmt.Errorf("the receipt whose answer was lost ended with %v", err)
				}
				return noop(w, "the same holder's retry", w.req(m), m.seq)
			})
		}},
		{"below-position", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				first, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				second, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				for _, m := range []s2Msg{first, second} {
					if _, err := w.receipt(ctx, w.req(m), false); err != nil {
						return err
					}
				}
				return noop(w, "a receipt below the position", w.req(first), second.seq)
			})
		}},
		{"expired-copy", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				if _, err := w.expire(ctx, recProject); err != nil {
					return err
				}
				if w.state(recProject).Floor != m.seq {
					return fmt.Errorf("the expiry left floor %d", w.state(recProject).Floor)
				}
				return noop(w, "a receipt of an expired copy", w.req(m), m.seq)
			})
		}},
		{"deleted-covered-copy", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := s2Compacted(ctx, w)
				if err != nil {
					return err
				}
				if err := noop(w, "a receipt of a deleted covered copy", w.req(m), m.seq); err != nil {
					return err
				}
				return s2Expect(w.state(recProject).Retention != nil, "the covered receipt removed the descriptor")
			})
		}},
		{"foreign-pair-below-position", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				req := w.req(m)
				if _, err := w.receipt(ctx, req, false); err != nil {
					return err
				}
				if err := w.takeOver(ctx, "ses-b", "proc-b", 2); err != nil {
					return err
				}
				for _, stale := range []rolelease.ReceiptRequest{req, func() rolelease.ReceiptRequest { r := req; r.Session, r.ClientInstanceID = "ses-b", "proc-b"; return r }()} {
					before := w.leases.LastSequence()
					d, err := w.receipt(ctx, stale, false)
					if err != nil {
						return err
					}
					if d.Outcome != rolelease.ReceiptOtherHolder && d.Outcome != rolelease.ReceiptOtherPair {
						return fmt.Errorf("a receipt by %s at %+v below the position answers %q, want a refusal", stale.Session, stale.Pair, d.Outcome)
					}
					if err := s2NoWrite("the refused low receipt", w, before); err != nil {
						return err
					}
				}
				return nil
			})
		}},
		{"swept-copy", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if _, err := w.receipt(ctx, w.req(m), false); err != nil {
					return err
				}
				if err := w.mailbox.Delete(m.seq); err != nil {
					return err
				}
				if err := noop(w, "a receipt of a swept copy whose record remains", w.req(m), m.seq); err != nil {
					return err
				}
				if err := s2Purge(ctx, w, m); err != nil {
					return err
				}
				return noop(w, "a receipt of a swept copy whose record is purged", w.req(m), m.seq)
			})
		}},
		{"purged-record", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				m, err := s2Compacted(ctx, w)
				if err != nil {
					return err
				}
				if err := s2Purge(ctx, w, m); err != nil {
					return err
				}
				if err := noop(w, "a receipt of a compacted copy whose record is purged", w.req(m), m.seq); err != nil {
					return err
				}
				before := w.leases.LastSequence()
				d, err := w.refuse(ctx, w.req(m), true)
				if err != nil {
					return err
				}
				return errors.Join(s2Outcome("a recipient refusal of the gone copy", d, rolelease.ReceiptSettled), s2NoWrite("the refusal of the gone copy", w, before))
			})
		}},
	}
	refuseReplay := s2Real().with(func(i *s2Impl) {
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := receiptOn(read, req, e, scan)
			if d.Outcome == rolelease.ReceiptSettled {
				d = rolelease.ReceiptDecision{Outcome: rolelease.ReceiptOtherPair}
			}
			return d, err
		}
	})
	acceptForeign := s2Real().with(func(i *s2Impl) {
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			d, err := receiptOn(read, req, e, scan)
			if d.Outcome == rolelease.ReceiptOtherHolder || d.Outcome == rolelease.ReceiptOtherPair {
				d = rolelease.ReceiptDecision{Outcome: rolelease.ReceiptSettled, Position: req.Sequence}
			}
			return d, err
		}
	})
	refuseGone := s2Real().with(func(i *s2Impl) {
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			if e.Stored == nil {
				return rolelease.ReceiptDecision{Outcome: rolelease.ReceiptOtherHolder}, nil
			}
			return receiptOn(read, req, e, scan)
		}
	})
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"refuse same-pair replay", "lost-answer-replay", refuseReplay},
		{"accept foreign pair below position", "foreign-pair-below-position", acceptForeign},
		{"refuse a valid receipt whose copy and record are gone", "swept-copy", refuseGone},
		{"refuse a valid receipt whose copy and record are gone", "purged-record", refuseGone},
	})
}

func s2Compacted(ctx context.Context, w *s2World) (s2Msg, error) {
	m, err := w.send(ctx, recProject, "")
	if err != nil {
		return m, err
	}
	synctest.Sleep(rolelease.ExpiryWindow)
	if _, err := w.expire(ctx, recProject); err != nil {
		return m, err
	}
	synctest.Sleep(rolelease.EvidenceWindow + time.Second)
	if _, err := w.send(ctx, s2Bravo, ""); err != nil {
		return m, err
	}
	if err := w.compact(ctx, recProject); err != nil {
		return m, err
	}
	if _, err := w.mailbox.Get(ctx, m.seq); err == nil {
		return m, fmt.Errorf("the covered copy %d is still stored", m.seq)
	}
	return m, nil
}

func s2Purge(ctx context.Context, w *s2World, m s2Msg) error {
	_, read, err := w.record(m.key)
	if err != nil {
		return err
	}
	index := rolelease.IndexKey(s3Gen, recRole, m.project, m.seq)
	entry, _ := w.leases.Peek(index)
	_, err = w.leases.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition},
		rolelease.DeleteOp(m.key, read.Revision), rolelease.DeleteOp(index, entry.Revision)))
	return err
}

func (w *s2World) compact(ctx context.Context, project string) error {
	for range 3 {
		read := w.read()
		d, err := w.impl.retention(w, read, project, w.subjectCopies(ctx, w.mailbox, s2Subject(project)), w.records(ctx), time.Now())
		if err != nil {
			return err
		}
		if err := w.apply(ctx, d.Write); errors.Is(err, rolelease.ErrConditionFailed) {
			continue
		} else if err != nil {
			return err
		}
		return w.deleteCovered(ctx, project)
	}
	return errors.New("the compaction met a changed lease on each of 3 attempts")
}

func (w *s2World) deleteCovered(ctx context.Context, project string) error {
	read := w.read()
	deletes, err := w.impl.deletes(read, project, w.subjectCopies(ctx, w.mailbox, s2Subject(project)), w.records(ctx))
	if err != nil {
		return err
	}
	for _, seq := range deletes {
		if err := w.mailbox.Delete(seq); err != nil {
			return err
		}
	}
	return nil
}

func TestReceiptPrefixContinuationSurvivesOtherProjectWrites(t *testing.T) {
	rows := []recRow[s2Impl]{
		{"index-is-no-proof", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				earlier, err := w.send(ctx, recProject, "copied")
				if err != nil {
					return err
				}
				later, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				before := w.leases.LastSequence()
				d, err := w.receipt(ctx, w.req(later), false)
				if err != nil {
					return err
				}
				return errors.Join(
					s2Outcome("the later receipt past an unindexed earlier copy", d, rolelease.ReceiptRetry),
					s2Expect(d.Blocker != nil && d.Blocker.Sequence == earlier.seq, "the retry names blocker %+v, want the copy %d", d.Blocker, earlier.seq),
					s2NoWrite("the blocked receipt", w, before),
				)
			})
		}},
		{"due-copy-first", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				earlier, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				later, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				d, err := w.receipt(ctx, w.req(later), true)
				if err != nil {
					return err
				}
				state := w.state(recProject)
				return errors.Join(
					s2Outcome("the later receipt after its earlier due copy", d, rolelease.ReceiptCommitted),
					s2Expect(state.Floor == earlier.seq && state.Handled == later.seq, "the project holds floor %d handled %d, want %d and %d", state.Floor, state.Handled, earlier.seq, later.seq),
					s2Expect(w.markerCount(recProject) == 1 && w.noticeCount(earlier.pub) == 1, "the earlier copy has %d markers and %d notices, want one each", w.markerCount(recProject), w.noticeCount(earlier.pub)),
				)
			})
		}},
		{"multi-page-continuation", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				first, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if _, err := w.receipt(ctx, w.req(first), false); err != nil {
					return err
				}
				if err := w.markers(ctx, recProject, 5); err != nil {
					return err
				}
				bravo, err := w.send(ctx, s2Bravo, "")
				if err != nil {
					return err
				}
				target, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				req := w.req(target)
				d, err := impl.receipt(w, w.read(), req, w.evidence(ctx, target.seq), rolelease.PrefixScan{})
				if err != nil {
					return err
				}
				if d.Outcome != rolelease.ReceiptRetry || d.Help != rolelease.HelpScan {
					return fmt.Errorf("the first attempt answers %q help %q, want a retry for the scan", d.Outcome, d.Help)
				}
				scan, err := impl.scan(w, ctx, d.Scan)
				if err != nil {
					return err
				}
				if err := s2Expect(scan.StreamID == s3MailboxStream && scan.Role == recRole && scan.Project == recProject && scan.Handled == first.seq &&
					scan.Target == target.seq && scan.Next == first.seq+1+s2Page && scan.Blocker == nil, "one page left the continuation %+v", scan); err != nil {
					return err
				}
				if d, err := w.receipt(ctx, w.req(bravo), false); err != nil || d.Outcome != rolelease.ReceiptCommitted {
					return fmt.Errorf("the other project's receipt answers %q %v", d.Outcome, err)
				}
				d, err = impl.receipt(w, w.read(), req, w.evidence(ctx, target.seq), scan)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(d.Scan, scan) {
					return fmt.Errorf("another project's receipt reset the continuation from %+v to %+v", scan, d.Scan)
				}
				if scan, err = impl.scan(w, ctx, d.Scan); err != nil {
					return err
				}
				w.change(func(a *rolelease.Active) {
					state := a.Projects[recProject]
					state.Floor = first.seq + 3
					a.Projects[recProject] = state
				})
				d, err = impl.receipt(w, w.read(), req, w.evidence(ctx, target.seq), scan)
				if err != nil {
					return err
				}
				if d.Scan.Floor != first.seq+3 || d.Scan.Next != first.seq+4 {
					return fmt.Errorf("an own-project change kept the continuation %+v, want one restarted above floor %d", d.Scan, first.seq+3)
				}
				final, err := w.receipt(ctx, req, false)
				return errors.Join(err, s2Outcome("the final receipt", final, rolelease.ReceiptCommitted))
			})
		}},
		{"final-whole-revision-check", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				first, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if _, err := w.receipt(ctx, w.req(first), false); err != nil {
					return err
				}
				if err := w.markers(ctx, recProject, 1); err != nil {
					return err
				}
				target, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				req := w.req(target)
				d, err := impl.receipt(w, w.read(), req, w.evidence(ctx, target.seq), rolelease.PrefixScan{})
				if err != nil {
					return err
				}
				scan, err := impl.scan(w, ctx, d.Scan)
				if err != nil {
					return err
				}
				if !scan.Complete() {
					return fmt.Errorf("the scan did not complete: %+v", scan)
				}
				if err := w.takeOver(ctx, "ses-b", "proc-b", 2); err != nil {
					return err
				}
				before := w.lease()
				final, err := impl.receipt(w, w.read(), req, w.evidence(ctx, target.seq), scan)
				if err != nil {
					return err
				}
				if final.Write != nil {
					final, _ = final.Landed(w.apply(ctx, final.Write))
				}
				return errors.Join(
					s2Expect(final.Outcome == rolelease.ReceiptOtherHolder || final.Outcome == rolelease.ReceiptOtherPair, "the old holder's receipt from its complete continuation answers %q", final.Outcome),
					s2Expect(reflect.DeepEqual(w.lease(), before), "the receipt from the continuation changed the new holder's lease"),
				)
			})
		}},
		{"stream-identity-change-resets", func(impl s2Impl) error {
			return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
				first, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				if _, err := w.receipt(ctx, w.req(first), false); err != nil {
					return err
				}
				if err := w.markers(ctx, recProject, 5); err != nil {
					return err
				}
				target, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				req := w.req(target)
				d, err := impl.receipt(w, w.read(), req, w.evidence(ctx, target.seq), rolelease.PrefixScan{})
				if err != nil {
					return err
				}
				scan, err := impl.scan(w, ctx, d.Scan)
				if err != nil {
					return err
				}
				if scan.Next != first.seq+1+s2Page {
					return fmt.Errorf("one page left the continuation %+v", scan)
				}
				w.change(func(a *rolelease.Active) {
					state := a.Projects[recProject]
					state.StreamID = s2RestoredStream
					a.Projects[recProject] = state
				})
				evidence := w.evidence(ctx, target.seq)
				moved := *evidence.Stored
				moved.StreamID = s2RestoredStream
				evidence.Stored = &moved
				d, err = impl.receipt(w, w.read(), req, evidence, scan)
				return errors.Join(err, s2Outcome("the receipt after the stream identity changed", d, rolelease.ReceiptRetry),
					s2Expect(d.Help == rolelease.HelpScan && d.Scan.StreamID == s2RestoredStream && d.Scan.Next == first.seq+1 && d.Scan.Target == target.seq,
						"after the stream identity changed the continuation is %+v, want one restarted on %s above %d", d.Scan, s2RestoredStream, first.seq))
			})
		}},
		{"abandoned-import", s2AbandonedImportBlocksNoReceipt},
		{"import-committed-after-the-scan", s2ScanFromBeforeAnImport},
	}
	indexProof := s2Real().with(func(i *s2Impl) {
		i.scan = func(w *s2World, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
			listing, err := w.leases.List(ctx, fmt.Sprintf("seq.%d.%s.%s.*", s3Gen, recRole, scan.Project))
			if err != nil {
				return scan, err
			}
			for _, e := range listing.Entries {
				info, err := rolelease.ParseKey(e.Key)
				if err != nil || e.Deleted || info.Sequence < scan.Next || info.Sequence >= scan.Target {
					continue
				}
				c, err := w.mailbox.Get(ctx, info.Sequence)
				if err == nil {
					scan.Blocker, scan.Next = &c, c.Sequence
					return scan, nil
				}
			}
			scan.Next = scan.Target
			return scan, nil
		}
	})
	resetOnAnyWrite := s2Real().with(func(i *s2Impl) {
		revisions := map[uint64]bool{}
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			if len(revisions) > 0 && !revisions[read.Entry.Revision] {
				scan = rolelease.PrefixScan{}
			}
			revisions[read.Entry.Revision] = true
			return receiptOn(read, req, e, scan)
		}
	})
	continuationCommit := s2Real().with(func(i *s2Impl) {
		var first *rolelease.LeaseRead
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			if first == nil || scan.Target == 0 {
				first = &read
			}
			d, err := receiptOn(*first, req, e, scan)
			if d.Write != nil {
				d.Write = blindWrite(w, d.Write)
			}
			return d, err
		}
	})
	keepContinuation := s2Real().with(func(i *s2Impl) {
		i.receipt = func(w *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			if lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value); err == nil && scan.Target != 0 {
				state := lease.Active.Projects[scan.Project]
				scan.StreamID, scan.Handled, scan.Floor, scan.Retention, scan.Pending = state.StreamID, state.Handled, state.Floor, state.Retention, state.Pending
			}
			return receiptOn(read, req, e, scan)
		}
	})
	underLease := func(change func(scan *rolelease.PrefixScan, lease rolelease.Lease)) s2Impl {
		return s2Real().with(func(i *s2Impl) {
			i.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				if lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value); err == nil && scan.Target != 0 {
					change(&scan, lease)
				}
				return receiptOn(read, req, e, scan)
			}
		})
	}
	recRunRows(t, s2Real(), rows, []recFault[s2Impl]{
		{"use index absence as prefix proof", "index-is-no-proof", indexProof},
		{"reset continuation on unrelated project writes", "multi-page-continuation", resetOnAnyWrite},
		{"keep the continuation across an own-project change", "multi-page-continuation", keepContinuation},
		{"keep the continuation across a changed stream identity", "stream-identity-change-resets", keepContinuation},
		{"commit from continuation without a final whole-revision check", "final-whole-revision-check", continuationCommit},
		{"hold the mail behind an import that nothing committed", "abandoned-import", s2HoldBehindImports()},
		{"deliver a second copy of an imported message", "abandoned-import", s2Real().with(func(i *s2Impl) {
			i.deliver = func(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.CopyDelivery, error) {
				if record != nil {
					unanchored := *record
					unanchored.Anchor, record = nil, &unanchored
				}
				return plainDelivery(lease, c, record)
			}
		})},
		{"keep the scan across an import's commit", "import-committed-after-the-scan", underLease(func(scan *rolelease.PrefixScan, lease rolelease.Lease) {
			if p := lease.Active.PendingImport; p != nil {
				scan.Import = p.ActivationID
			}
		})},
		{"keep the scan of another generation", "import-committed-after-the-scan", underLease(func(scan *rolelease.PrefixScan, lease rolelease.Lease) {
			scan.Generation = lease.Generation
		})},
	})
}

func s2HoldBehindImports() s2Impl {
	return s2Real().with(func(i *s2Impl) {
		i.scan = func(w *s2World, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
			for _, c := range w.subjectCopies(ctx, w.mailbox, s2Subject(scan.Project)) {
				if !s2IsMarker(c) && c.Sequence >= scan.Next && c.Sequence < scan.Target {
					scan.Blocker, scan.Next = &c, c.Sequence
					return scan, nil
				}
			}
			return w.scanPage(ctx, scan)
		}
	})
}

func s2StrandedImport(ctx context.Context, w *s2World) (rolelease.MailboxCopy, error) {
	m, err := w.admitImported(ctx, recProject, time.Now())
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	return m.copy, s2Purge(ctx, w, m)
}

func s2SecondImportedCopy(ctx context.Context, w *s2World) (rolelease.MailboxCopy, error) {
	m, err := w.admitImported(ctx, recProject, time.Now())
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if err := w.receive(ctx, m); err != nil {
		return rolelease.MailboxCopy{}, err
	}
	synctest.Sleep(leasetest.DuplicateWindow)
	c := m.copy
	second, err := w.mailbox.Publish(ctx, rolelease.Publish{Subject: c.Subject, MsgID: c.MsgID, PublicationID: c.PublicationID, Headers: c.Headers, Body: c.Body})
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if second.Duplicate {
		return rolelease.MailboxCopy{}, fmt.Errorf("the second copy of %s is the first at %d", m.pub, second.Sequence)
	}
	return w.mailbox.Get(ctx, second.Sequence)
}

func s2AbandonedImportBlocksNoReceipt(impl s2Impl) error {
	var errs []error
	for _, run := range []struct {
		what   string
		strand func(context.Context, *s2World) (rolelease.MailboxCopy, error)
	}{
		{"an imported copy with no record", s2StrandedImport},
		{"a second copy of an imported message", s2SecondImportedCopy},
	} {
		errs = append(errs, s2Run(impl, true, func(ctx context.Context, w *s2World) error {
			left, err := run.strand(ctx, w)
			if err != nil {
				return err
			}
			m, err := w.send(ctx, recProject, "")
			if err != nil {
				return err
			}
			shown, err := w.impl.deliver(w.lease(), left, w.recordOf(left))
			if err != nil {
				return err
			}
			if err := w.receive(ctx, m); err != nil {
				return fmt.Errorf("behind %s: %w", run.what, err)
			}
			return errors.Join(
				s2Expect(!shown.Data, "%s is delivered", run.what),
				s2Expect(w.markerCount(recProject) == 0 && w.noticeCount(left.PublicationID) == 0, "%s left %d markers and %d notices", run.what, w.markerCount(recProject), w.noticeCount(left.PublicationID)))
		}))
	}
	return errors.Join(errs...)
}

func s2ScanFromBeforeAnImport(impl s2Impl) error {
	return s2Run(impl, true, func(ctx context.Context, w *s2World) error {
		imported, err := w.admitImported(ctx, recProject, time.Now())
		if err != nil {
			return err
		}
		staged, _, err := w.record(imported.key)
		if err := errors.Join(err, s2Purge(ctx, w, imported)); err != nil {
			return err
		}
		m, err := w.send(ctx, recProject, "")
		if err != nil {
			return err
		}
		receive := func(scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return impl.receipt(w, w.read(), w.req(m), w.evidence(ctx, m.seq), scan)
		}
		first, err := receive(rolelease.PrefixScan{})
		if err != nil {
			return err
		}
		scan, err := impl.scan(w, ctx, first.Scan)
		if err != nil {
			return err
		}
		if !scan.Complete() {
			return fmt.Errorf("before the import commits the scan is %+v, want one past its copy at %d", scan, imported.seq)
		}
		elder := scan
		elder.Generation--
		inherited, inheritedErr := receive(elder)
		staged.StagedBy = recActivation
		value, err := rolelease.EncodeAdmissionRecord(imported.key, rolelease.AdmissionRecord{Send: &staged})
		if err != nil {
			return err
		}
		w.leases.Put(imported.key, value)
		w.change(func(a *rolelease.Active) { a.PendingImport = stageDescriptor() })
		late, err := receive(scan)
		if err != nil {
			return err
		}
		again, err := impl.scan(w, ctx, late.Scan)
		return errors.Join(err, inheritedErr,
			s2Expect(inherited.Write == nil && inherited.Help == rolelease.HelpScan, "on the scan of an earlier generation the receipt answers %q for %q", inherited.Outcome, inherited.Help),
			s2Expect(late.Write == nil && late.Help == rolelease.HelpScan, "on a scan from before the import's commit the receipt answers %q for %q", late.Outcome, late.Help),
			s2Expect(again.Blocker != nil && again.Blocker.Sequence == imported.seq, "after the commit the scan is %+v, want one that the imported copy at %d blocks", again, imported.seq))
	})
}

var copyStates = []rolelease.CopyState{rolelease.CopyUnread, rolelease.CopyPending, rolelease.CopyTold}

// storeUnreadable stores a copy on the project's subject whose body no build here reads.
func (w *s2World) storeUnreadable(ctx context.Context, project string) (rolelease.MailboxCopy, error) {
	w.n++
	predecessor := w.lastOn(ctx, w.mailbox, s2Subject(project))
	p := rolelease.NewPublish(rolelease.WriteSendCopy, s2Subject(project), fmt.Sprintf("role-copy:later-%d", w.n), native.Headers{
		{Name: native.HeaderMailboxStreamID, Value: s3MailboxStream}, {Name: native.HeaderRolePredecessor, Value: fmt.Sprint(predecessor)},
	}, []byte(`{"form":"of a later build"}`))
	p.PublicationID, p.StopAt = fmt.Sprintf("pub-later-%d", w.n), time.Now().Add(time.Hour)
	published, err := w.mailbox.Publish(ctx, p)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	return w.mailbox.Get(ctx, published.Sequence)
}

func unmarkedRead(read rolelease.LeaseRead) rolelease.LeaseRead {
	return rewriteRead(read, func(l *rolelease.Lease) { l.Undecided = nil })
}

func setBound(w *copyWorld, handled, floor uint64) {
	w.change(func(a *rolelease.Active) {
		a.Projects[recProject] = rolelease.ProjectState{StreamID: s3MailboxStream, Handled: handled, Floor: floor}
	})
}

func TestAReceiptPassesACopyWithItsOwnRecord(t *testing.T) {
	type receiptOf func(w *copyWorld, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error)
	type impl struct {
		receipt receiptOf
		scan    func(w *copyWorld, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error)
	}
	real := impl{
		receipt: func(_ *copyWorld, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return receiptOn(read, req, e, scan)
		},
		scan: func(w *copyWorld, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
			return w.scanPage(ctx, scan)
		},
	}
	use := func(i impl, w *copyWorld) *copyWorld {
		w.s2World.impl.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return i.receipt(w, read, req, e, scan)
		}
		w.s2World.impl.scan = func(_ *s2World, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
			return i.scan(w, ctx, scan)
		}
		return w
	}
	rows := []recRow[impl]{
		{"not-owed-in-every-state", func(i impl) error {
			var errs []error
			for _, state := range copyStates {
				for _, below := range []bool{false, true} {
					errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
						use(i, w)
						sent, err := s2Sends(ctx, w.s2World, recProject, 3)
						if err != nil {
							return err
						}
						low, own, next := sent[0], sent[1], sent[2]
						w.recorded(own.copy, state)
						what := fmt.Sprintf("the receipt of a copy that says %s, above the bound", state)
						if below {
							setBound(w, 0, own.seq)
							what = fmt.Sprintf("the receipt of a copy that says %s, below the bound", state)
						}
						before, last := w.state(recProject), w.leases.LastSequence()
						d, err := w.receipt(ctx, w.req(own), false)
						if err != nil {
							return err
						}
						if d.Outcome == rolelease.ReceiptSettled && d.Position >= low.seq && !below {
							return fmt.Errorf("%s answers success at %d: its holder reads the unhandled copy at %d as handled", what, d.Position, low.seq)
						}
						if err := errors.Join(s2Outcome(what, d, rolelease.ReceiptNotOwed), s2NoWrite(what, w.s2World, last),
							s2Expect(w.state(recProject) == before && !d.Credit && d.Position == 0, "%s moves the project to %+v and names the position %d", what, w.state(recProject), d.Position)); err != nil {
							return err
						}
						if !below {
							if err := w.receive(ctx, low); err != nil {
								return err
							}
						}
						after, err := w.receipt(ctx, w.req(next), false)
						return errors.Join(err, s2Outcome("the receipt of the next copy above it", after, rolelease.ReceiptCommitted))
					}))
				}
			}
			return errors.Join(errs...)
		}},
		{"a-told-copy-that-has-gone", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				use(i, w)
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.recorded(m.copy, rolelease.CopyTold)
				setBound(w, 0, m.seq)
				if err := w.mailbox.Delete(m.seq); err != nil {
					return err
				}
				named, err := w.receipt(ctx, w.req(m), false)
				if err != nil {
					return err
				}
				index, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: s3Gen, Role: recRole, Project: recProject, Sequence: m.seq})
				if err != nil {
					return err
				}
				if err := w.forget(ctx, index); err != nil {
					return err
				}
				alone, err := w.receipt(ctx, w.req(m), false)
				return errors.Join(err, s2Outcome("the receipt of a gone copy that its send names", named, rolelease.ReceiptNotOwed), s2Outcome("the receipt of a gone copy that nothing else names", alone, rolelease.ReceiptNotOwed))
			})
		}},
		{"an-undecided-role-asks-again", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				use(i, w)
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				w.closeAs("marked")
				last := w.leases.LastSequence()
				d, err := w.receipt(ctx, w.req(m), false)
				return errors.Join(err, s2Outcome("the receipt under an undecided mark", d, rolelease.ReceiptRetry), s2NoWrite("the receipt under an undecided mark", w.s2World, last))
			})
		}},
		{"the-scan-passes-every-state", func(i impl) error {
			var errs []error
			for _, state := range append([]rolelease.CopyState{""}, copyStates...) {
				errs = append(errs, copyRun(func(ctx context.Context, w *copyWorld) error {
					use(i, w)
					bad, err := w.storeUnreadable(ctx, recProject)
					if err != nil {
						return err
					}
					next, err := w.send(ctx, recProject, "")
					if err != nil {
						return err
					}
					want := rolelease.ReceiptRetry
					if state != "" {
						w.recorded(bad, state)
						want = rolelease.ReceiptCommitted
					}
					d, err := w.receipt(ctx, w.req(next), false)
					return errors.Join(err, s2Outcome(fmt.Sprintf("the receipt above an unreadable copy with the record %q", state), d, want))
				}))
			}
			return errors.Join(errs...)
		}},
		{"another-copys-record-passes-nothing", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				use(i, w)
				bad, err := w.storeUnreadable(ctx, recProject)
				if err != nil {
					return err
				}
				next, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				bad.StoredAt = bad.StoredAt.Add(-time.Second)
				w.recorded(bad, rolelease.CopyTold)
				d, err := w.receipt(ctx, w.req(next), false)
				return errors.Join(err, s2Outcome("the receipt above a copy whose record is another copy's", d, rolelease.ReceiptRetry))
			})
		}},
		{"a-kept-scan-starts-again", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				use(i, w)
				bad, err := w.storeUnreadable(ctx, recProject)
				if err != nil {
					return err
				}
				next, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				blocked, err := w.receipt(ctx, w.req(next), false)
				if err != nil || blocked.Help != rolelease.HelpBlocker || blocked.Scan.Blocker == nil {
					return fmt.Errorf("the receipt above an unreadable copy answers %q with the help %q, %v", blocked.Outcome, blocked.Help, err)
				}
				w.recorded(bad, rolelease.CopyUnread)
				d, err := i.receipt(w, w.read(), w.req(next), w.evidence(ctx, next.seq), blocked.Scan)
				return errors.Join(err, s2Expect(d.Outcome == rolelease.ReceiptRetry && d.Help == rolelease.HelpScan && d.Scan.Blocker == nil && d.Scan.Next <= bad.Sequence,
					"the kept scan goes on as %q with the help %q and the scan %+v", d.Outcome, d.Help, d.Scan))
			})
		}},
		{"records-that-do-not-do", func(i impl) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				early := w.copyRecords()
				w.recorded(m.copy, rolelease.CopyPending)
				w.put(w.lease())
				e := w.evidence(ctx, m.seq)
				e.Copies = early
				older, olderErr := i.receipt(w, w.read(), w.req(m), e, rolelease.PrefixScan{})
				e.Copies = rolelease.CopyRecords{}
				unread, unreadErr := i.receipt(w, w.read(), w.req(m), e, rolelease.PrefixScan{})
				return errors.Join(s2Expect(errors.Is(olderErr, rolelease.ErrIncompleteEvidence) && older.Write == nil, "over records from before the lease the receipt answers %q, %v", older.Outcome, olderErr),
					s2Expect(errors.Is(unreadErr, rolelease.ErrIncompleteEvidence) && unread.Write == nil, "over records that nobody read the receipt answers %q, %v", unread.Outcome, unreadErr))
			})
		}},
	}
	with := func(change func(i *impl)) impl {
		i := real
		change(&i)
		return i
	}
	own := func(e copyEvidence) bool {
		if e.Stored == nil {
			return false
		}
		held, err := e.Copies.Of(*e.Stored)
		return err == nil && held != nil
	}
	recRunRows(t, real, rows, []recFault[impl]{
		{"answer-success-at-the-receipts-sequence", "not-owed-in-every-state", with(func(i *impl) {
			i.receipt = func(_ *copyWorld, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				if own(e) {
					return rolelease.ReceiptDecision{Outcome: rolelease.ReceiptSettled, Position: req.Sequence}, nil
				}
				return receiptOn(read, req, e, scan)
			}
		})},
		{"ask-the-position-first", "not-owed-in-every-state", with(func(i *impl) {
			i.receipt = func(w *copyWorld, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				if bound := w.state(req.Project).SettledThrough(); req.Sequence <= bound {
					return rolelease.ReceiptDecision{Outcome: rolelease.ReceiptSettled, Position: bound}, nil
				}
				return receiptOn(read, req, e, scan)
			}
		})},
		{"read-a-gone-copy-by-the-floor", "a-told-copy-that-has-gone", with(func(i *impl) {
			i.receipt = func(_ *copyWorld, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				return plainReceipt(read, req, e, scan)
			}
		})},
		{"commit-under-an-undecided-mark", "an-undecided-role-asks-again", with(func(i *impl) {
			i.receipt = func(_ *copyWorld, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				return receiptOn(unmarkedRead(read), req, e, scan)
			}
		})},
		{"stop-the-scan-at-a-recorded-copy", "the-scan-passes-every-state", with(func(i *impl) {
			i.scan = func(w *copyWorld, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
				lease, err := w.read().Record()
				if err != nil {
					return scan, err
				}
				return rolelease.ScanPrefix(ctx, leasetest.NewBucket(rolelease.LeaseBucket, nil), lease, w.mailbox, scan, s2Page)
			}
		})},
		{"pass-a-copy-by-its-sequence-alone", "another-copys-record-passes-nothing", with(func(i *impl) {
			i.scan = func(w *copyWorld, ctx context.Context, scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
				next, err := w.scanPage(ctx, scan)
				if next.Blocker != nil && w.held(next.Blocker.Sequence) != nil {
					next.Next, next.Blocker = next.Blocker.Sequence+1, nil
				}
				return next, err
			}
		})},
		{"keep-a-scan-at-its-old-blocker", "a-kept-scan-starts-again", with(func(i *impl) {
			i.receipt = func(_ *copyWorld, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				if scan.Blocker != nil {
					return rolelease.ReceiptDecision{Outcome: rolelease.ReceiptRetry, Help: rolelease.HelpBlocker, Blocker: scan.Blocker, Scan: scan}, nil
				}
				return receiptOn(read, req, e, scan)
			}
		})},
		{"take-unread-records-for-none", "records-that-do-not-do", with(func(i *impl) {
			i.receipt = func(_ *copyWorld, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e copyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
				return plainReceipt(read, req, e, scan)
			}
		})},
	})
}

func TestADecisionAsksHowNewTheSendsRecordIs(t *testing.T) {
	type recordRead func(read rolelease.LeaseRead) rolelease.LeaseRead
	type decide func(w *copyWorld, m s2Msg, record rolelease.LeaseRead) (*rolelease.Batch, error)
	evidence := func(w *copyWorld, m s2Msg, record rolelease.LeaseRead) rolelease.CopyEvidence {
		return rolelease.CopyEvidence{Stored: &m.copy, Record: record, Copies: w.copyRecords()}
	}
	var rows []recRow[recordRead]
	var faults []recFault[recordRead]
	for name, decide := range map[string]decide{
		"receipt": func(w *copyWorld, m s2Msg, record rolelease.LeaseRead) (*rolelease.Batch, error) {
			d, err := rolelease.DecideReceipt(w.read(), w.req(m), evidence(w, m, record), rolelease.PrefixScan{})
			return d.Write, err
		},
		"refusal": func(w *copyWorld, m s2Msg, record rolelease.LeaseRead) (*rolelease.Batch, error) {
			d, err := rolelease.DecideRefusal(w.read(), rolelease.RefusalRequest{Receipt: w.req(m), Reason: s2RefusalKind}, evidence(w, m, record), rolelease.PrefixScan{})
			return d.Write, err
		},
		"input-claim": func(w *copyWorld, m s2Msg, record rolelease.LeaseRead) (*rolelease.Batch, error) {
			d, err := rolelease.DecideInputClaim(w.read(), w.inputReq(m, "attempt-1"), &m.copy, record, w.copyRecords())
			return d.Write, err
		},
		"expiry": func(w *copyWorld, m s2Msg, record rolelease.LeaseRead) (*rolelease.Batch, error) {
			d, err := rolelease.DecideExpiry(w.read(), m.copy, record, w.copyRecords(), rolelease.PrefixScan{}, time.Now())
			return d.Write, err
		},
	} {
		rows = append(rows, recRow[recordRead]{name, func(as recordRead) error {
			return copyRun(func(ctx context.Context, w *copyWorld) error {
				m, err := w.send(ctx, recProject, "")
				if err != nil {
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				old := copyKeyRead(w.leases, m.key)
				if first, err := decide(w, m, as(old)); err != nil || first == nil {
					return fmt.Errorf("on a record as new as the lease the decision writes %t, %v", first != nil, err)
				}
				// A recovery decides the copy, in the send's record and with a write of the lease.
				if err := w.changeSend(m, func(s *rolelease.SendRecord) {
					s.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeExpired, Nonce: leaseNonce, ReadState: rolelease.ReadUnknown, Owed: true}
				}); err != nil {
					return err
				}
				w.put(w.lease())
				late, lateErr := decide(w, m, as(old))
				if late != nil {
					return fmt.Errorf("on the record from before a recovery decided the copy the %s writes %v", name, late.Kinds)
				}
				absent, absentErr := decide(w, m, as(rolelease.LeaseRead{Key: m.key, Absent: true, UpTo: old.Entry.UpTo}))
				again, err := decide(w, m, as(copyKeyRead(w.leases, m.key)))
				return errors.Join(err, s2Expect(errors.Is(lateErr, rolelease.ErrReadBehind), "on the older record the %s answers %v", name, lateErr),
					s2Expect(absent == nil && errors.Is(absentErr, rolelease.ErrReadBehind), "on an older absence the %s writes %t, %v", name, absent != nil, absentErr),
					s2Expect(again == nil, "on the record read again the %s decides the copy a second time", name))
			})
		}})
		faults = append(faults, recFault[recordRead]{"take-the-record-of-any-age", name, func(read rolelease.LeaseRead) rolelease.LeaseRead {
			read.Entry.UpTo, read.UpTo = 1<<40, 1<<40
			return read
		}})
	}
	recRunRows(t, recordRead(func(read rolelease.LeaseRead) rolelease.LeaseRead { return read }), rows, faults)
}
