package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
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

const (
	clRole    = "PROJ.reviewer"
	clProject = "PROJ"
	clOther   = "OTHER"
	clLane    = "roles.PROJ.reviewer"
	clGen     = uint64(7)
)

func clContext(session string, n int) string {
	return holderIn(rolelease.Holder{Session: session}, n).LivePushContext
}

func holderIn(h rolelease.Holder, context int) rolelease.Holder {
	id, scope := leasetest.Context(h.Session, clProject, fmt.Sprintf("CTX%d", context))
	h.LivePushContext, h.Context = id, &scope
	return h
}

func claimIn(req rolelease.ClaimRequest, context int) rolelease.ClaimRequest {
	h := holderIn(rolelease.Holder{Session: req.Session}, context)
	req.Context, req.Scope = h.LivePushContext, *h.Context
	return req
}

func clPair(changes uint64) rolelease.Pair { return leasetest.Pair(clGen, changes) }

func clProjects() map[string]rolelease.ProjectState {
	return map[string]rolelease.ProjectState{
		clProject: {
			Handled: 40, Floor: 35, StreamID: leaseStream, ExposedThrough: 48, UncertainThrough: 44,
			Pending: &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
				PublicationID: "pub-41", Digest: recDigest, IDHash: recDigest, Sequence: 41, Reason: rolelease.NoticeExpired, ReadState: rolelease.ReadUnknown,
				Nonce: leaseNonce, EvidenceStreamID: leaseStream,
			}},
			Retention: &rolelease.RetentionDescriptor{From: 10, Through: 30, StreamID: leaseStream, RangeID: leaseRange(clProject, "reviewer", 10, 30)},
		},
		clOther: {
			Handled: 7, Floor: 9, StreamID: leaseStream, ExposedThrough: 12, UncertainThrough: 3,
			Pending: &rolelease.PendingSlot{Refusal: &rolelease.PendingRefusal{
				PublicationID: "pub-10", Digest: recDigest, IDHash: recDigest, StreamID: leaseStream, Subject: leaseMailbox(clOther, "reviewer"), Sequence: 10, Reason: "not mine", Nonce: leaseNonce, Holder: "ses-earlier", Pair: clPair(1),
			}},
		},
	}
}

func clVacant(count uint64) rolelease.Lease {
	return rolelease.Lease{Generation: clGen, Role: clRole, Active: &rolelease.Active{
		Pair: clPair(count), Side: rolelease.SideRoleService,
		SweepWatermark: &rolelease.StreamPosition{StreamID: leaseStream, Sequence: 20},
		Projects:       clProjects(),
	}}
}

func clHolder(session, instance string, context int, claimedAt time.Time) rolelease.Holder {
	return holderIn(rolelease.Holder{Session: session, ClientInstanceID: instance, ClaimedAt: rolelease.RecordTime(claimedAt)}, context)
}

func clHeld(holder rolelease.Holder, count uint64) rolelease.Lease {
	lease := clVacant(count)
	lease.Active.Holder = &holder
	return lease
}

func withOwner(lease rolelease.Lease) rolelease.Lease {
	a := lease.Active
	state := a.Projects[clProject]
	state.Owner = &rolelease.InputOwner{
		Session: a.Holder.Session, ClientInstanceID: a.Holder.ClientInstanceID, Pair: a.Pair, AttemptID: "attempt-1",
		PublicationID: "pub-48", Role: lease.Role, Project: clProject, StreamID: state.StreamID, Sequence: state.ExposedThrough,
	}
	a.Projects[clProject] = state
	return lease
}

func softClaim(session, instance string, context int) rolelease.ClaimRequest {
	return claimIn(rolelease.ClaimRequest{
		Session: session, ClientInstanceID: instance, Projects: []string{clProject},
		Mode: rolelease.ClaimSoft, Coordinator: true,
	}, context)
}

func hardClaim(session, instance string, context int) rolelease.ClaimRequest {
	req := softClaim(session, instance, context)
	req.Mode = rolelease.ClaimHard
	return req
}

func laneRelease(session, instance string, pair rolelease.Pair) rolelease.ReleaseRequest {
	return rolelease.ReleaseRequest{Session: session, ClientInstanceID: instance, Pair: &pair, NamesLaneTopic: true}
}

type presenceFunc func(ctx context.Context, session, instance string) (rolelease.PresenceRecord, error)

func (f presenceFunc) Read(ctx context.Context, session, instance string) (rolelease.PresenceRecord, error) {
	return f(ctx, session, instance)
}

type clReceipt struct {
	session, instance string
	pair              rolelease.Pair
	project           string
	sequence          uint64
}

var errReceiptRefused = errors.New("the receipt names another holder or pair")

type leaseOps struct {
	claim      func(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error)
	release    func(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error)
	releaseAll func(r *claimRig, reads []rolelease.LeaseRead, req rolelease.ReleaseAllRequest) (rolelease.ReleaseAllDecision, error)
	reap       func(r *claimRig, read rolelease.LeaseRead) (rolelease.ReapDecision, error)
	cut        func(r *claimRig, read rolelease.LeaseRead, req rolelease.CutRequest) (rolelease.CutDecision, error)
	boundary   func(r *claimRig, read rolelease.LeaseRead, req rolelease.BoundaryRequest) (rolelease.BoundaryDecision, error)
	route      func(r *claimRig, read rolelease.LeaseRead, call rolelease.NoLeaseCall) (rolelease.SendRouteDecision, error)
	receipt    func(r *claimRig, req clReceipt) error
	presence   func(r *claimRig) rolelease.Presence
	heartbeat  func(r *claimRig, session, instance string)
	apply      func(r *claimRig, w *rolelease.Batch) error
	answer     func(r *claimRig, d rolelease.ClaimDecision) rolelease.ClaimAnswer
	epoch      func(r *claimRig) (rolelease.Pair, bool)
}

func clReal() leaseOps {
	return leaseOps{
		claim: func(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			return rolelease.DecideClaim(context.Background(), read, req, r.ops.presence(r), leasetest.NoMarkOf(read), r.suspended(read), r.project, time.Now(), r.firstUseMoves)
		},
		release: func(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
			return rolelease.DecideRelease(context.Background(), read, req, r.ops.presence(r), r.suspended(read))
		},
		releaseAll: func(r *claimRig, reads []rolelease.LeaseRead, req rolelease.ReleaseAllRequest) (rolelease.ReleaseAllDecision, error) {
			return rolelease.DecideReleaseAll(reads, req, readSuspended(r.succession, req.Session))
		},
		reap: func(r *claimRig, read rolelease.LeaseRead) (rolelease.ReapDecision, error) {
			return rolelease.DecideReap(context.Background(), read, r.ops.presence(r), leasetest.NoMarkOf(read), r.suspended(read), time.Now())
		},
		cut: func(r *claimRig, read rolelease.LeaseRead, req rolelease.CutRequest) (rolelease.CutDecision, error) {
			return rolelease.DecideAdapterCut(read, req)
		},
		boundary: func(r *claimRig, read rolelease.LeaseRead, req rolelease.BoundaryRequest) (rolelease.BoundaryDecision, error) {
			return rolelease.DecideLegacyBoundary(read, req)
		},
		route: func(r *claimRig, read rolelease.LeaseRead, call rolelease.NoLeaseCall) (rolelease.SendRouteDecision, error) {
			return rolelease.DecideSendRoute(read, call, r.firstUseMoves)
		},
		receipt:   commitReceipt,
		presence:  func(r *claimRig) rolelease.Presence { return r.presence },
		heartbeat: func(r *claimRig, session, instance string) { r.presence.Heartbeat(session, instance, time.Now()) },
		apply:     applyBatch,
		answer:    func(r *claimRig, d rolelease.ClaimDecision) rolelease.ClaimAnswer { return *d.Answer },
		epoch: func(r *claimRig) (rolelease.Pair, bool) {
			lease, _, ok := r.current()
			if !ok {
				return rolelease.Pair{}, false
			}
			return lease.Active.Pair, true
		},
	}
}

func clWith(change func(o *leaseOps)) leaseOps {
	ops := clReal()
	change(&ops)
	return ops
}

type claimRig struct {
	ops           leaseOps
	journal       *leasetest.Journal
	bucket        *leasetest.Bucket
	succession    *leasetest.Bucket
	presence      *leasetest.Presence
	mailbox       *leasetest.Mailbox
	executor      *leasetest.Executor
	key           string
	firstUseMoves bool
	project       rolelease.ProjectPrivacy
	interests     map[string][]string
	processes     map[string][]string
}

func newClaimRig(ops leaseOps) *claimRig {
	journal := leasetest.NewJournal()
	return &claimRig{
		ops: ops, journal: journal, key: leaseKey,
		bucket:     leasetest.NewBucket(rolelease.LeaseBucket, journal),
		succession: leasetest.NewBucket(rolelease.SuccessionBucket, journal),
		presence:   leasetest.NewPresence(),
		mailbox:    leasetest.NewMailbox("ENVOY_MAILBOXES", leaseStream, journal),
		executor:   leasetest.NewExecutor(journal),
		interests:  map[string][]string{},
		processes:  map[string][]string{},
	}
}

func (r *claimRig) put(lease rolelease.Lease) {
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		panic(fmt.Sprintf("a fixture lease does not encode: %v", err))
	}
	key, err := lease.Key()
	if err != nil {
		panic(err)
	}
	r.bucket.Put(key, value)
}

func (r *claimRig) heartbeat(session, instance string) {
	if !slices.Contains(r.processes[session], instance) {
		r.processes[session] = append(r.processes[session], instance)
	}
	r.ops.heartbeat(r, session, instance)
}

func (r *claimRig) read() rolelease.LeaseRead {
	ctx := context.Background()
	read := rolelease.LeaseRead{Key: r.key}
	for range 2 {
		entry, err := r.bucket.Get(ctx, r.key)
		switch {
		case err == nil:
			read.Found, read.Entry = true, entry
			return read
		case errors.Is(err, rolelease.ErrUnreadableSubject):
			read.Unreadable = true
			return read
		}
		absent, err := r.bucket.Absent(ctx, r.key)
		switch {
		case err != nil:
			read.Unreadable = true
			return read
		case absent:
			read.Absent = true
			return read
		}
	}
	return read
}

func holderSession(read rolelease.LeaseRead) string {
	record, err := read.Record()
	if err != nil || record.State != rolelease.RecordActive || record.Lease.Active.Holder == nil {
		return ""
	}
	return record.Lease.Active.Holder.Session
}

// noSuspendRecord is the leader's answer that the holder of the lease that read holds has no suspend
// record, as for each holder without a mark.
func noSuspendRecord(read rolelease.LeaseRead) rolelease.SuspendRead {
	return rolelease.SuspendRead{Record: rolelease.LeaseRead{Key: "suspended." + holderSession(read), Absent: true}}
}

func readSuspended(b *leasetest.Bucket, session string) rolelease.SuspendRead {
	read := rolelease.LeaseRead{Key: "suspended." + session}
	entry, err := b.Get(context.Background(), read.Key)
	switch {
	case err == nil:
		read.Found, read.Entry = true, entry
	case errors.Is(err, rolelease.ErrUnreadableSubject):
		read.Unreadable = true
	default:
		read.Absent, _ = b.Absent(context.Background(), read.Key)
	}
	return rolelease.SuspendRead{Record: read}
}

func (r *claimRig) suspended(read rolelease.LeaseRead) rolelease.SuspendRead {
	return readSuspended(r.succession, holderSession(read))
}

func (r *claimRig) current() (rolelease.Lease, uint64, bool) {
	entry, ok := r.bucket.Peek(r.key)
	if !ok || entry.Deleted {
		return rolelease.Lease{}, 0, false
	}
	lease, err := rolelease.DecodeLease(r.key, entry.Value)
	if err != nil {
		panic(fmt.Sprintf("the rig's lease does not decode: %v", err))
	}
	return lease, entry.Revision, true
}

func (r *claimRig) lease() rolelease.Lease {
	lease, _, ok := r.current()
	if !ok {
		return rolelease.Lease{}
	}
	return lease
}

func (r *claimRig) revision() uint64 {
	entry, _ := r.bucket.Peek(r.key)
	return entry.Revision
}

func applyBatch(r *claimRig, w *rolelease.Batch) error {
	if w == nil {
		return nil
	}
	bucket := r.bucket
	if w.Bucket == rolelease.SuccessionBucket {
		bucket = r.succession
	}
	_, err := bucket.Apply(context.Background(), *w)
	return err
}

func attempt[D any](r *claimRig, decide func(read rolelease.LeaseRead) (D, *rolelease.Batch, error)) (D, error) {
	var zero D
	for range 3 {
		d, write, err := decide(r.read())
		if err != nil {
			return d, err
		}
		err = r.ops.apply(r, write)
		if errors.Is(err, rolelease.ErrConditionFailed) {
			continue
		}
		return d, err
	}
	return zero, errors.New("the write's condition failed on each of 3 attempts")
}

func (r *claimRig) leave(leaving *rolelease.Batch, err error) error {
	if err != nil {
		return err
	}
	return r.ops.apply(r, leaving)
}

func (r *claimRig) claim(req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	return attempt(r, func(read rolelease.LeaseRead) (rolelease.ClaimDecision, *rolelease.Batch, error) {
		d, err := r.ops.claim(r, read, req)
		return d, d.Write, r.leave(d.Leaving, err)
	})
}

func (r *claimRig) release(req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
	return attempt(r, func(read rolelease.LeaseRead) (rolelease.ReleaseDecision, *rolelease.Batch, error) {
		d, err := r.ops.release(r, read, req)
		return d, d.Write, r.leave(d.Leaving, err)
	})
}

func (r *claimRig) releaseAll(req rolelease.ReleaseAllRequest) (rolelease.ReleaseAllDecision, error) {
	d, err := r.ops.releaseAll(r, []rolelease.LeaseRead{r.read()}, req)
	if err != nil {
		return d, err
	}
	if err := r.ops.apply(r, d.Leaving); err != nil {
		return d, err
	}
	for _, release := range d.Releases {
		if err := r.ops.apply(r, release.Write); err != nil {
			return d, err
		}
	}
	return d, nil
}

func (r *claimRig) reap() (rolelease.ReapDecision, error) {
	return attempt(r, func(read rolelease.LeaseRead) (rolelease.ReapDecision, *rolelease.Batch, error) {
		d, err := r.ops.reap(r, read)
		return d, d.Write, r.leave(d.Leaving, err)
	})
}

func (r *claimRig) cut(req rolelease.CutRequest) (rolelease.CutDecision, error) {
	return attempt(r, func(read rolelease.LeaseRead) (rolelease.CutDecision, *rolelease.Batch, error) {
		d, err := r.ops.cut(r, read, req)
		return d, d.Write, err
	})
}

func (r *claimRig) boundary(req rolelease.BoundaryRequest) (rolelease.BoundaryDecision, error) {
	return attempt(r, func(read rolelease.LeaseRead) (rolelease.BoundaryDecision, *rolelease.Batch, error) {
		d, err := r.ops.boundary(r, read, req)
		return d, d.Write, err
	})
}

func leaseBatch(read rolelease.LeaseRead, kind rolelease.WriteKind, lease rolelease.Lease) (*rolelease.Batch, error) {
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		return nil, err
	}
	batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{kind}, rolelease.UpdateOp(read.Key, value, read.Entry.Revision))
	return &batch, nil
}

func rewriteLease(w *rolelease.Batch, change func(lease *rolelease.Lease)) *rolelease.Batch {
	if w == nil {
		return nil
	}
	op := w.Ops[0]
	lease, err := rolelease.DecodeLease(op.Key, op.Value)
	if err != nil {
		panic(err)
	}
	change(&lease)
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		panic(fmt.Sprintf("a fault variant's lease does not encode: %v", err))
	}
	batch := rolelease.NewBatch(w.Bucket, w.Kinds, rolelease.UpdateOp(op.Key, value, op.Revision))
	return &batch
}

func rewriteRead(read rolelease.LeaseRead, change func(lease *rolelease.Lease)) rolelease.LeaseRead {
	if !read.Found || read.Entry.Deleted {
		return read
	}
	lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
	if err != nil || lease.Active == nil {
		return read
	}
	change(&lease)
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		panic(fmt.Sprintf("a fault variant's read does not encode: %v", err))
	}
	read.Entry.Value = value
	return read
}

func roleCopy(r *claimRig, project string, seq uint64, storedAt time.Time) (rolelease.MailboxCopy, error) {
	ctx := context.Background()
	if c, err := r.mailbox.Get(ctx, seq); err == nil {
		return c, nil
	}
	info, err := r.mailbox.Info(ctx)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	filler, err := native.RoleMailboxSubject("FILL", "reviewer")
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	for s := info.LastSequence + 1; s < seq; s++ {
		if _, err := r.mailbox.Publish(ctx, rolelease.Publish{Subject: filler, MsgID: fmt.Sprintf("fill-%d", s), PublicationID: fmt.Sprintf("fill-%d", s)}); err != nil {
			return rolelease.MailboxCopy{}, err
		}
	}
	_, sent, err := roleMail(clRole, project, fmt.Sprintf("pub-%d", seq))
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	r.mailbox.NextStoredAt(storedAt)
	published, err := r.mailbox.Publish(ctx, sent)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	return r.mailbox.Get(ctx, published.Sequence)
}

func commitReceipt(r *claimRig, req clReceipt) error {
	c, err := roleCopy(r, req.project, req.sequence, time.Now())
	if err != nil {
		return err
	}
	request := rolelease.ReceiptRequest{
		Session: req.session, ClientInstanceID: req.instance, Pair: req.pair, Scope: succScope(clProject, clOther),
		Project: req.project, PublicationID: c.PublicationID, Sequence: req.sequence,
	}
	record := recordNaming(c, req.project)
	var scan rolelease.PrefixScan
	for range 20 {
		d, err := rolelease.DecideReceipt(r.read(), request, rolelease.CopyEvidence{Stored: &c, Record: &record}, scan)
		if err != nil {
			return err
		}
		switch d.Outcome {
		case rolelease.ReceiptCommitted:
			if err := r.ops.apply(r, d.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
				return err
			}
		case rolelease.ReceiptOtherHolder, rolelease.ReceiptOtherPair:
			return errReceiptRefused
		case rolelease.ReceiptRetry:
			if d.Help != rolelease.HelpScan {
				return fmt.Errorf("the receipt of %d answers retry for %q", req.sequence, d.Help)
			}
			if scan, err = r.scanPage(d.Scan); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the receipt of %d answers %q", req.sequence, d.Outcome)
		}
	}
	return errors.New("the receipt reached no answer")
}

func recordNaming(c rolelease.MailboxCopy, project string) rolelease.SendRecord {
	record, _, err := roleMail(clRole, project, c.PublicationID)
	if err != nil {
		panic(fmt.Sprintf("a fixture copy has no record: %v", err))
	}
	return record
}

func roleMail(role, project, publication string) (rolelease.SendRecord, rolelease.Publish, error) {
	send := s3Send(publication)
	record := rolelease.SendRecord{
		State: rolelease.SendAccepting, PublicationID: publication, OriginSubject: send.OriginSubject, StatedSender: send.StatedSender, SenderKind: send.SenderKind,
		Route: send.Route, Caller: send.Caller, Role: role, Project: project, Path: rolelease.PathCanonical, Message: s3Envelope, CreatedAt: send.CreatedAt,
	}
	publish, err := rolelease.SendCopy(record, leaseStream, 0)
	publish.ExpectLastSubjectSequence = nil
	record.State, record.Message = rolelease.SendStored, ""
	return record, publish, err
}

func storedMail(role, project, publication string, seq uint64) (rolelease.MailboxCopy, rolelease.SendRecord, error) {
	record, sent, err := roleMail(role, project, publication)
	if err != nil {
		return rolelease.MailboxCopy{}, record, err
	}
	digest, err := rolelease.RecordDigest(record)
	return rolelease.MailboxCopy{
		StreamID: leaseStream, Sequence: seq, Subject: sent.Subject, MsgID: sent.MsgID, PublicationID: publication, Digest: digest, Headers: sent.Headers, Body: sent.Body,
	}, record, err
}

func (r *claimRig) scanPage(scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
	lease, err := r.read().Record()
	if err != nil {
		return scan, err
	}
	return rolelease.ScanPrefix(context.Background(), r.bucket, lease, r.mailbox, scan, 8)
}

func (r *claimRig) decideExpiry(read rolelease.LeaseRead, c rolelease.MailboxCopy, project string, now time.Time) (rolelease.ExpiryDecision, error) {
	return scannedExpiry(func(scan rolelease.PrefixScan) (rolelease.ExpiryDecision, error) {
		return rolelease.DecideExpiry(read, c, recordNaming(c, project), scan, now)
	}, r.scanPage)
}

func expireDueCopy(r *claimRig, project string, seq uint64) error {
	c, err := roleCopy(r, project, seq, time.Now().Add(-rolelease.ExpiryWindow))
	if err != nil {
		return err
	}
	_, err = attempt(r, func(read rolelease.LeaseRead) (struct{}, *rolelease.Batch, error) {
		d, err := r.decideExpiry(read, c, project, time.Now())
		if err == nil && d.Outcome != rolelease.ExpiryDecided {
			err = fmt.Errorf("the expiry of %d answers %q", seq, d.Outcome)
		}
		return struct{}{}, d.Write, err
	})
	return err
}

func copyToGeneration(r *claimRig, generation uint64) error {
	ctx := context.Background()
	listing, err := r.bucket.List(ctx)
	if err != nil {
		return err
	}
	from := r.lease().Generation
	plan, err := rcMoveCopy(rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: generation, RecoveryID: rolelease.BootstrapRecoveryID, State: rolelease.GenerationMoving, From: &from}}, listing.LastSequence, listing, time.Now())
	if err != nil {
		return err
	}
	for _, batch := range plan.Batches {
		if _, err := r.bucket.Apply(ctx, batch); err != nil {
			return err
		}
	}
	r.key, err = rolelease.LeaseKey(generation, r.lease().Role)
	return err
}

func wantOutcome[O ~string](what string, got, want O) error {
	if got != want {
		return fmt.Errorf("%s answers %q, want %q", what, got, want)
	}
	return nil
}

func wantPair(what string, lease rolelease.Lease, want rolelease.Pair) error {
	if lease.Active == nil {
		return fmt.Errorf("%s leaves no Active lease, want pair %+v", what, want)
	}
	if lease.Active.Pair != want {
		return fmt.Errorf("%s leaves pair %+v, want %+v", what, lease.Active.Pair, want)
	}
	return nil
}

func wantHolder(what string, lease rolelease.Lease, session, instance string) error {
	h := lease.Active.Holder
	switch {
	case session == "" && h != nil:
		return fmt.Errorf("%s leaves holder %+v, want the lease vacant", what, *h)
	case session == "":
		return nil
	case h == nil || h.Session != session || h.ClientInstanceID != instance:
		return fmt.Errorf("%s leaves holder %+v, want %s/%q", what, h, session, instance)
	}
	return nil
}

func wantNoWrite(what string, r *claimRig, before uint64) error {
	if last := r.bucket.LastSequence(); last != before {
		return fmt.Errorf("%s wrote the lease bucket: its last sequence moved from %d to %d", what, before, last)
	}
	return nil
}

// TestOneOf100RoleServiceClaimsWins lets 100 sessions decide a soft claim of one vacant Active
// lease on the same read and then write at once: the compare-and-set lands one, and each loser
// decides again on the winner's live holding and is refused.
func TestOneOf100RoleServiceClaimsWins(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{{"one-of-100", oneOf100Claims}}, []recFault[leaseOps]{
		{"get-then-put", "one-of-100", clWith(func(o *leaseOps) { o.apply = putWithoutCondition })},
	})
}

func putWithoutCondition(r *claimRig, w *rolelease.Batch) error {
	if w == nil {
		return nil
	}
	for _, op := range w.Ops {
		r.bucket.Put(op.Key, op.Value)
	}
	return nil
}

func oneOf100Claims(ops leaseOps) error {
	const claimants = 100
	r := newClaimRig(ops)
	r.put(clVacant(4))
	session := func(i int) string { return fmt.Sprintf("ses-%03d", i) }
	for i := range claimants {
		r.heartbeat(session(i), "proc")
	}
	var decided, done sync.WaitGroup
	decided.Add(claimants)
	done.Add(claimants)
	start := make(chan struct{})
	won := make([]bool, claimants)
	failed := make([]error, claimants)
	for i := range claimants {
		go func() {
			defer done.Done()
			req := softClaim(session(i), "proc", i+1)
			d, err := r.ops.claim(r, r.read(), req)
			decided.Done()
			<-start
			if err != nil || d.Outcome != rolelease.ClaimGranted {
				failed[i] = fmt.Errorf("claimant %d decided %q, %v, on the vacant lease", i, d.Outcome, err)
				return
			}
			err = r.ops.apply(r, d.Write)
			switch {
			case err == nil:
				won[i] = true
			case errors.Is(err, rolelease.ErrConditionFailed):
				again, err := r.claim(req)
				if err != nil || again.Outcome != rolelease.ClaimHeld {
					failed[i] = fmt.Errorf("claimant %d lost the race and then decided %q, %v; want held", i, again.Outcome, err)
				}
			default:
				failed[i] = err
			}
		}()
	}
	decided.Wait()
	close(start)
	done.Wait()
	if err := errors.Join(failed...); err != nil {
		return err
	}
	var winners []int
	for i, w := range won {
		if w {
			winners = append(winners, i)
		}
	}
	if len(winners) != 1 {
		return fmt.Errorf("%d of %d claims landed (%v); want exactly one", len(winners), claimants, winners)
	}
	lease := r.lease()
	if err := wantHolder("the race", lease, session(winners[0]), "proc"); err != nil {
		return err
	}
	return wantPair("the race", lease, clPair(5))
}

// TestRoleClaimCrashAfterEveryWrite stops the service before and after the claim's one durable
// write and restarts it: only the committed lease grants the role, an unreadable lease grants
// nothing and writes nothing, and a stale process's release or deregistration changes nothing.
func TestRoleClaimCrashAfterEveryWrite(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"crash-before-the-write", crashBeforeTheClaimWrite},
		{"crash-after-the-write", crashAfterTheClaimWrite},
		{"unreadable-lease", unreadableLeaseGrantsNothing},
		{"stale-process", staleProcessChangesNothing},
		{"stale-delete-of-the-process", staleDeregistrationOfAReplacedProcess},
		{"stale-delete-at-an-older-pair", staleReleaseAtAnOlderPair},
	}, []recFault[leaseOps]{
		{"treat an interest topic as a holding after a crash", "crash-before-the-write", clWith(func(o *leaseOps) { o.release = releaseByInterest })},
		{"stale delete ignores the process", "stale-delete-of-the-process", clWith(func(o *leaseOps) { o.releaseAll = releaseAllIgnoringProcess })},
		{"stale delete ignores the revision", "stale-delete-at-an-older-pair", clWith(func(o *leaseOps) { o.release = releaseIgnoringPair })},
	})
}

func releaseByInterest(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
	if slices.Contains(r.interests[req.Session], clLane) && req.Pair != nil {
		read = rewriteRead(read, func(l *rolelease.Lease) {
			h := clHolder(req.Session, req.ClientInstanceID, 1, time.Now())
			l.Active.Holder = &h
			l.Active.Pair = *req.Pair
		})
	}
	return clReal().release(r, read, req)
}

func releaseAllIgnoringProcess(r *claimRig, reads []rolelease.LeaseRead, req rolelease.ReleaseAllRequest) (rolelease.ReleaseAllDecision, error) {
	if lease, _, ok := r.current(); ok && lease.Active.Holder != nil {
		req.ClientInstanceID = lease.Active.Holder.ClientInstanceID
	}
	return clReal().releaseAll(r, reads, req)
}

func releaseIgnoringPair(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
	req.Pair = nil
	return clReal().release(r, read, req)
}

func crashBeforeTheClaimWrite(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clVacant(4))
	x := softClaim("ses-x", "proc-x", 1)
	r.interests["ses-x"] = []string{clLane}
	decided, err := r.ops.claim(r, r.read(), x)
	if err != nil || decided.Outcome != rolelease.ClaimGranted {
		return fmt.Errorf("the claim decided %q, %v", decided.Outcome, err)
	}
	before := r.bucket.LastSequence()
	d, err := r.release(laneRelease("ses-x", "proc-x", clPair(5)))
	if err != nil {
		return err
	}
	if err := wantNoWrite("after the restart, ses-x's release of a claim that never landed", r, before); err != nil {
		return err
	}
	if err := wantOutcome("the release of a claim that never landed", d.Outcome, rolelease.ReleaseSuperseded); err != nil {
		return err
	}
	lease := r.lease()
	if err := wantHolder("the restart", lease, "", ""); err != nil {
		return err
	}
	if err := wantPair("the restart", lease, clPair(4)); err != nil {
		return err
	}
	again, err := r.claim(x)
	if err != nil {
		return err
	}
	if err := wantOutcome("the claim after the restart", again.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	return wantPair("the claim after the restart", r.lease(), clPair(5))
}

func crashAfterTheClaimWrite(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clVacant(4))
	x := softClaim("ses-x", "proc-x", 1)
	r.bucket.LoseNextAnswer()
	if _, err := r.claim(x); !errors.Is(err, rolelease.ErrAnswerLost) {
		return fmt.Errorf("the claim whose answer was lost answers %v", err)
	}
	before := r.bucket.LastSequence()
	again, err := r.claim(x)
	if err != nil {
		return err
	}
	if err := wantNoWrite("the claim's retry after the restart", r, before); err != nil {
		return err
	}
	if again.Outcome != rolelease.ClaimGranted || again.Answer == nil || again.Answer.Pair != clPair(5) || again.Answer.Session != "ses-x" {
		return fmt.Errorf("the retry after the restart answers %q %+v; want granted to ses-x at %+v", again.Outcome, again.Answer, clPair(5))
	}
	if err := wantHolder("the read after the restart", r.lease(), "ses-x", "proc-x"); err != nil {
		return err
	}
	released, err := r.release(laneRelease("ses-x", "proc-x", clPair(5)))
	if err != nil {
		return err
	}
	if err := wantOutcome("the release after the restart", released.Outcome, rolelease.ReleaseReleased); err != nil {
		return err
	}
	if err := wantPair("the release after the restart", r.lease(), clPair(6)); err != nil {
		return err
	}
	if err := r.ops.receipt(r, clReceipt{"ses-x", "proc-x", clPair(5), clProject, 41}); !errors.Is(err, errReceiptRefused) {
		return fmt.Errorf("a receipt at the released pair answers %v; want it refused", err)
	}
	return nil
}

func unreadableLeaseGrantsNothing(ops leaseOps) error {
	r := newClaimRig(ops)
	r.bucket.Put(leaseKey, []byte(`{"generation":7,"role":"PROJ.reviewer","active":{"holder_generation":7}}`))
	before := r.bucket.LastSequence()
	_, err := r.claim(softClaim("ses-x", "proc-x", 1))
	var refused *rolelease.DecodeError
	if !errors.As(err, &refused) || refused.Kind != rolelease.KindLease {
		return fmt.Errorf("a claim of a malformed lease answers %v; want a refusal of kind lease", err)
	}
	if err := wantNoWrite("a claim of a malformed lease", r, before); err != nil {
		return err
	}
	r.bucket.Unreadable(leaseKey, true)
	d, err := r.claim(softClaim("ses-x", "proc-x", 1))
	if err != nil {
		return err
	}
	if err := wantOutcome("a claim of an unreadable lease", d.Outcome, rolelease.ClaimUnavailable); err != nil {
		return err
	}
	if d.NoLease != nil || d.Write != nil {
		return fmt.Errorf("a claim of an unreadable lease yields %+v and write %+v", d.NoLease, d.Write)
	}
	return wantNoWrite("a claim of an unreadable lease", r, before)
}

func replacedProcess(ops leaseOps) (*claimRig, error) {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-s", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-s", "proc-1")
	synctest.Sleep(rolelease.LiveWindow)
	d, err := r.claim(softClaim("ses-s", "proc-2", 2))
	if err != nil {
		return nil, err
	}
	if err := wantOutcome("proc-2's claim 300 seconds after proc-1's presence", d.Outcome, rolelease.ClaimGranted); err != nil {
		return nil, err
	}
	r.heartbeat("ses-s", "proc-2")
	return r, nil
}

func staleProcessChangesNothing(ops leaseOps) error {
	r, err := replacedProcess(ops)
	if err != nil {
		return err
	}
	before := r.bucket.LastSequence()
	d, err := r.claim(softClaim("ses-s", "proc-1", 1))
	if err != nil {
		return err
	}
	if err := wantOutcome("the replaced process's claim", d.Outcome, rolelease.ClaimHeld); err != nil {
		return err
	}
	released, err := r.release(laneRelease("ses-s", "proc-1", clPair(4)))
	if err != nil {
		return err
	}
	if err := wantOutcome("the replaced process's release", released.Outcome, rolelease.ReleaseSuperseded); err != nil {
		return err
	}
	if err := wantNoWrite("the replaced process's claim and release", r, before); err != nil {
		return err
	}
	return wantHolder("the replaced process's operations", r.lease(), "ses-s", "proc-2")
}

func staleDeregistrationOfAReplacedProcess(ops leaseOps) error {
	r, err := replacedProcess(ops)
	if err != nil {
		return err
	}
	before := r.bucket.LastSequence()
	if _, err := r.releaseAll(rolelease.ReleaseAllRequest{Session: "ses-s", ClientInstanceID: "proc-1"}); err != nil {
		return err
	}
	if err := wantNoWrite("the replaced process's deregistration", r, before); err != nil {
		return err
	}
	lease := r.lease()
	if err := wantHolder("the replaced process's deregistration", lease, "ses-s", "proc-2"); err != nil {
		return err
	}
	return wantPair("the replaced process's deregistration", lease, clPair(5))
}

func staleReleaseAtAnOlderPair(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-s", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-s", "proc-1")
	if _, err := r.release(laneRelease("ses-s", "proc-1", clPair(4))); err != nil {
		return err
	}
	if _, err := r.claim(softClaim("ses-s", "proc-1", 1)); err != nil {
		return err
	}
	if err := wantPair("the release and the claim again", r.lease(), clPair(6)); err != nil {
		return err
	}
	before := r.bucket.LastSequence()
	d, err := r.release(laneRelease("ses-s", "proc-1", clPair(4)))
	if err != nil {
		return err
	}
	if err := wantOutcome("a delayed release at the older pair", d.Outcome, rolelease.ReleaseSuperseded); err != nil {
		return err
	}
	if err := wantNoWrite("a delayed release at the older pair", r, before); err != nil {
		return err
	}
	return wantHolder("a delayed release at the older pair", r.lease(), "ses-s", "proc-1")
}

// TestRoleClaimChecksCallerProjects checks the claimant's verified projects, never its interest
// topics, and reads presence only for the process that the lease names.
func TestRoleClaimChecksCallerProjects(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"out-of-scope-caller", outOfScopeCallerIsRefused},
		{"in-scope-caller", inScopeCallerTakesTheRole},
		{"no-project-role", noProjectRoleIsClaimable},
		{"presence-of-the-named-process", claimReadsTheNamedProcess},
	}, []recFault[leaseOps]{
		{"see no project by membership", "no-project-role", clWith(func(o *leaseOps) {
			o.answer = func(r *claimRig, d rolelease.ClaimDecision) rolelease.ClaimAnswer {
				answer := *d.Answer
				answer.Projects = maps.Clone(answer.Projects)
				delete(answer.Projects, "_")
				return answer
			}
		})},
		{"derive authority from interest", "out-of-scope-caller", clWith(func(o *leaseOps) { o.claim = claimByInterest })},
	})
}

func claimByInterest(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	for _, topic := range r.interests[req.Session] {
		if role, ok := strings.CutPrefix(topic, "roles."); ok {
			project, _, _ := strings.Cut(role, ".")
			req.Projects = append(slices.Clone(req.Projects), project)
		}
	}
	return clReal().claim(r, read, req)
}

func outOfScopeCallerIsRefused(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clVacant(4))
	r.interests["ses-x"] = []string{clLane}
	req := softClaim("ses-x", "proc-x", 1)
	req.Projects = []string{clOther}
	r.project = rolelease.ProjectPrivate
	before := r.bucket.LastSequence()
	d, err := r.claim(req)
	if err != nil {
		return err
	}
	if err := wantOutcome("a claim by a caller whose projects lack the role's", d.Outcome, rolelease.ClaimForbidden); err != nil {
		return err
	}
	if err := wantNoWrite("a claim by a caller whose projects lack the role's", r, before); err != nil {
		return err
	}
	return wantHolder("a claim by a caller whose projects lack the role's", r.lease(), "", "")
}

func inScopeCallerTakesTheRole(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clVacant(4))
	d, err := r.claim(softClaim("ses-x", "proc-x", 1))
	if err != nil {
		return err
	}
	want := rolelease.ClaimAnswer{
		Role: clRole, Session: "ses-x", ClientInstanceID: "proc-x", Pair: clPair(5),
		Projects: map[string]rolelease.ProjectBounds{clProject: {Handled: 40, Floor: 35}},
	}
	if d.Outcome != rolelease.ClaimGranted || d.Answer == nil || !reflect.DeepEqual(*d.Answer, want) {
		return fmt.Errorf("an in-scope claim answers %q %+v; want %+v", d.Outcome, d.Answer, want)
	}
	return wantHolder("an in-scope claim", r.lease(), "ses-x", "proc-x")
}

func noProjectRoleIsClaimable(ops leaseOps) error {
	const role = "reviewer"
	r := newClaimRig(ops)
	lease := clVacant(4)
	lease.Role = role
	lease.Active.Projects["_"] = rolelease.ProjectState{StreamID: leaseStream, Handled: 7, Floor: 6, ExposedThrough: 7}
	key, err := lease.Key()
	if err != nil {
		return err
	}
	r.key = key
	r.put(lease)
	req := softClaim("ses-x", "proc-x", 1)
	req.Projects = nil
	d, err := r.claim(req)
	if err != nil {
		return err
	}
	if d.Outcome != rolelease.ClaimGranted || d.Answer == nil {
		return fmt.Errorf("a claim of a role of no project by a caller that names no project answers %q", d.Outcome)
	}
	want := map[string]rolelease.ProjectBounds{"_": {Handled: 7, Floor: 6}}
	if got := ops.answer(r, d).Projects; !maps.Equal(got, want) {
		return fmt.Errorf("the claim's answer names %+v, want %+v and no project of the role that the caller cannot see", got, want)
	}
	return nil
}

func claimReadsTheNamedProcess(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-h", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-h", "proc-9")
	d, err := r.claim(softClaim("ses-x", "proc-x", 2))
	if err != nil {
		return err
	}
	if err := wantOutcome("a soft claim over a holder whose own process has no presence", d.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	r = newClaimRig(ops)
	r.put(clHeld(clHolder("ses-h", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-h", "proc-1")
	d, err = r.claim(softClaim("ses-x", "proc-x", 2))
	if err != nil {
		return err
	}
	return wantOutcome("a soft claim over a holder whose process is live", d.Outcome, rolelease.ClaimHeld)
}

// TestAClaimConditionedOnHolderAndEpochKeepsTodaysOutcome keeps the outcomes of today's
// conditional claim: it lands only while the role is unheld, or held by the claimant's session or
// its declared predecessor, and only while the lease holds the pair it states; otherwise it is
// refused, naming the holder and the pair, and writes nothing. The pair, never a raw revision, is
// the condition.
func TestAClaimConditionedOnHolderAndEpochKeepsTodaysOutcome(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"unheld", conditionalClaimOfAnUnheldRole},
		{"own-holding", conditionalClaimOfItsOwnHolding},
		{"another-session", conditionalClaimRefusedByAnotherSession},
		{"declared-predecessor", conditionalClaimOverItsPredecessor},
		{"pair", conditionalClaimOnThePair},
	}, nil)
}

func ifHolder(req rolelease.ClaimRequest) rolelease.ClaimRequest {
	req.IfHolderIsClaimant = true
	return req
}

func conditionalClaimOfAnUnheldRole(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clVacant(4))
	d, err := r.claim(ifHolder(hardClaim("ses-a", "proc-a", 1)))
	if err != nil {
		return err
	}
	if err := wantOutcome("a conditional claim of an unheld role", d.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	return wantPair("a conditional claim of an unheld role", r.lease(), clPair(5))
}

func conditionalClaimOfItsOwnHolding(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4))
	r.heartbeat("ses-a", "proc-a")
	d, err := r.claim(ifHolder(softClaim("ses-a", "proc-a", 2)))
	if err != nil {
		return err
	}
	if err := wantOutcome("a conditional claim of its own holding", d.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	return wantPair("a conditional claim of its own holding", r.lease(), clPair(4))
}

func conditionalClaimRefusedByAnotherSession(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-t", "proc-t", 1, time.Now()), 4))
	before := r.bucket.LastSequence()
	d, err := r.claim(ifHolder(hardClaim("ses-a", "proc-a", 2)))
	if err != nil {
		return err
	}
	if err := wantOutcome("a conditional hard claim of another session's role", d.Outcome, rolelease.ClaimConditionFailed); err != nil {
		return err
	}
	if d.Lease == nil || d.Lease.Active.Holder.Session != "ses-t" || d.Lease.Active.Pair != clPair(4) {
		return fmt.Errorf("the refusal names %+v; want holder ses-t at %+v", d.Lease, clPair(4))
	}
	return wantNoWrite("a conditional hard claim of another session's role", r, before)
}

func conditionalClaimOverItsPredecessor(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-p", "proc-p", 1, time.Now()), 4))
	r.heartbeat("ses-p", "proc-p")
	req := ifHolder(hardClaim("ses-a", "proc-a", 2))
	req.Predecessor = "ses-p"
	d, err := r.claim(req)
	if err != nil {
		return err
	}
	if err := wantOutcome("a conditional claim over its declared predecessor", d.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	if err := wantHolder("a conditional claim over its declared predecessor", r.lease(), "ses-a", "proc-a"); err != nil {
		return err
	}
	third := ifHolder(hardClaim("ses-c", "proc-c", 3))
	third.Predecessor = "ses-p"
	before := r.bucket.LastSequence()
	d, err = r.claim(third)
	if err != nil {
		return err
	}
	if err := wantOutcome("a third session's conditional claim naming the former predecessor", d.Outcome, rolelease.ClaimConditionFailed); err != nil {
		return err
	}
	return wantNoWrite("a third session's conditional claim", r, before)
}

func conditionalClaimOnThePair(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-t", "proc-t", 1, time.Now()), 4))
	if err := r.ops.receipt(r, clReceipt{"ses-t", "proc-t", clPair(4), clProject, 42}); err != nil {
		return err
	}
	stale := hardClaim("ses-a", "proc-a", 2)
	stale.IfPair = new(clPair(3))
	before := r.bucket.LastSequence()
	d, err := r.claim(stale)
	if err != nil {
		return err
	}
	if err := wantOutcome("a claim conditioned on an older pair", d.Outcome, rolelease.ClaimConditionFailed); err != nil {
		return err
	}
	if d.Lease == nil || d.Lease.Active.Pair != clPair(4) {
		return fmt.Errorf("the refusal names %+v; want the current pair %+v", d.Lease, clPair(4))
	}
	if err := wantNoWrite("a claim conditioned on an older pair", r, before); err != nil {
		return err
	}
	current := hardClaim("ses-a", "proc-a", 2)
	current.IfPair = new(clPair(4))
	d, err = r.claim(current)
	if err != nil {
		return err
	}
	if err := wantOutcome("a claim conditioned on the current pair after a receipt moved the revision", d.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	return wantPair("a claim conditioned on the current pair", r.lease(), clPair(5))
}

// TestRoleClaimWaitsOnNoDestination answers a claim while every destination stays silent.
func TestRoleClaimWaitsOnNoDestination(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{{"silent-destination", claimWhileADestinationIsSilent}}, []recFault[leaseOps]{
		{"wait on a destination", "silent-destination", clWith(func(o *leaseOps) { o.claim = claimWaitingOnADestination })},
	})
}

func claimWaitingOnADestination(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	d, err := clReal().claim(r, read, req)
	if err == nil && d.Outcome == rolelease.ClaimGranted {
		_, _ = r.executor.Execute(context.Background(), rolelease.ExecutorAction{Target: "the role's destination"})
	}
	return d, err
}

func claimWhileADestinationIsSilent(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clVacant(4))
	held := r.executor.Hold(leasetest.ExecutorAnswer{})
	done := make(chan struct{})
	var d rolelease.ClaimDecision
	var claimErr error
	go func() {
		defer close(done)
		d, claimErr = r.claim(softClaim("ses-a", "proc-a", 1))
	}()
	synctest.Wait()
	select {
	case <-done:
		held.Release()
	default:
		held.Release()
		<-done
		return errors.New("the claim had not answered while the role's destination stayed silent")
	}
	if claimErr != nil {
		return claimErr
	}
	return wantOutcome("the claim beside a silent destination", d.Outcome, rolelease.ClaimGranted)
}

// TestMissingLeaseReturnsNoLeaseDecision answers a confirmed absence with the typed directive,
// never a success and never a lease write; a native call that would take the role never gets
// the legacy bridge; and an unconfirmed or unreadable read, or Activating, is unavailable.
func TestMissingLeaseReturnsNoLeaseDecision(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"directive-not-success", noLeaseIsADirective},
		{"native-no-legacy-bridge", nativeClaimNeverTakesTheLegacyBridge},
		{"ordinary-absent-call", ordinaryAbsentCallCreatesNoLease},
		{"one-not-found-is-no-absence", oneNotFoundIsNoAbsence},
		{"unreadable", unreadableIsUnavailable},
		{"activating", activatingIsUnavailable},
		{"delete-marker", deleteMarkerIsAbsence},
	}, []recFault[leaseOps]{
		{"return NoLeaseDecision as success", "directive-not-success", clWith(func(o *leaseOps) { o.claim = noLeaseAsSuccess })},
		{"give a native claim the legacy bridge", "native-no-legacy-bridge", clWith(func(o *leaseOps) { o.claim = noLeaseByLegacyBridge })},
		{"create first authority from an absent-role call", "ordinary-absent-call", clWith(func(o *leaseOps) { o.claim = noLeaseCreatesALease })},
	})
}

func noLeaseAsSuccess(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	d, err := clReal().claim(r, read, req)
	if d.Outcome == rolelease.ClaimNoLease {
		d.Outcome = rolelease.ClaimGranted
	}
	return d, err
}

func noLeaseByLegacyBridge(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	d, err := clReal().claim(r, read, req)
	if d.NoLease != nil {
		d.NoLease = &rolelease.NoLeaseDecision{Role: d.NoLease.Role, Directive: rolelease.NoLeaseLegacyBridge}
	}
	return d, err
}

func noLeaseCreatesALease(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	d, err := clReal().claim(r, read, req)
	if d.Outcome == rolelease.ClaimNoLease {
		lease := clHeld(rolelease.Holder{Session: req.Session, ClientInstanceID: req.ClientInstanceID, LivePushContext: req.Context, Context: &req.Scope, ClaimedAt: rolelease.RecordTime(time.Now())}, 1)
		value, err := rolelease.EncodeLease(lease)
		if err != nil {
			return d, err
		}
		batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteClaim}, rolelease.CreateOp(read.Key, value))
		d.Write = &batch
	}
	return d, err
}

func noLeaseIsADirective(ops leaseOps) error {
	r := newClaimRig(ops)
	d, err := r.claim(softClaim("ses-a", "proc-a", 1))
	if err != nil {
		return err
	}
	if err := wantOutcome("a claim of a role with no lease", d.Outcome, rolelease.ClaimNoLease); err != nil {
		return err
	}
	if d.NoLease == nil || d.NoLease.Directive != rolelease.NoLeaseLegacyBridge || d.NoLease.Role != clRole {
		return fmt.Errorf("a claim of a role with no lease yields the directive %+v; want the legacy bridge for %s", d.NoLease, clRole)
	}
	if d.Write != nil || d.Answer != nil || len(r.journal.Landed()) != 0 {
		return fmt.Errorf("a claim of a role with no lease wrote %+v or answered %+v", d.Write, d.Answer)
	}
	return nil
}

func nativeClaimNeverTakesTheLegacyBridge(ops leaseOps) error {
	for _, moves := range []bool{true, false} {
		r := newClaimRig(ops)
		r.firstUseMoves = moves
		req := softClaim("ses-native", "proc-n", 1)
		req.NativeSession = true
		d, err := r.claim(req)
		if err != nil {
			return err
		}
		if d.Outcome != rolelease.ClaimNoLease || d.NoLease == nil {
			return fmt.Errorf("with firstUseMoves %t a native claim of a role with no lease answers %q %+v", moves, d.Outcome, d.NoLease)
		}
		switch nl := d.NoLease; {
		case nl.Directive == rolelease.NoLeaseLegacyBridge:
			return fmt.Errorf("with firstUseMoves %t a native claim takes the legacy bridge", moves)
		case moves && nl.Directive != rolelease.NoLeaseFirstUseMove:
			return fmt.Errorf("with firstUseMoves true a native claim yields %q; want the first-use move", nl.Directive)
		case !moves && (nl.Directive != rolelease.NoLeaseUnavailable || nl.RetryAfter < 60*time.Second):
			return fmt.Errorf("with firstUseMoves false a native claim yields %q after %s; want unavailable after at least 60s", nl.Directive, nl.RetryAfter)
		}
		if len(r.journal.Landed()) != 0 {
			return fmt.Errorf("with firstUseMoves %t a native claim of a role with no lease recorded %+v", moves, r.journal.Landed())
		}
	}
	return nil
}

func ordinaryAbsentCallCreatesNoLease(ops leaseOps) error {
	r := newClaimRig(ops)
	d, err := r.claim(hardClaim("ses-a", "proc-a", 1))
	if err != nil {
		return err
	}
	if err := wantOutcome("an ordinary claim of a role with no lease", d.Outcome, rolelease.ClaimNoLease); err != nil {
		return err
	}
	if _, _, ok := r.current(); ok {
		return errors.New("an ordinary claim of a role with no lease created a lease")
	}
	r.firstUseMoves = true
	d, err = r.claim(hardClaim("ses-a", "proc-a", 1))
	if err != nil {
		return err
	}
	if d.NoLease == nil || d.NoLease.Directive != rolelease.NoLeaseFirstUseMove {
		return fmt.Errorf("a session's claim of a role with no lease while firstUseMoves is true yields %+v; want the first-use move", d.NoLease)
	}
	if _, _, ok := r.current(); ok {
		return errors.New("a first-use claim created a lease itself")
	}
	return nil
}

func oneNotFoundIsNoAbsence(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clVacant(4))
	r.bucket.NotFoundOnce(leaseKey)
	if _, err := r.bucket.Get(context.Background(), leaseKey); !errors.Is(err, rolelease.ErrNotFound) {
		return fmt.Errorf("the planted not-found answer did not come: %v", err)
	}
	d, err := r.ops.claim(r, rolelease.LeaseRead{Key: leaseKey}, softClaim("ses-a", "proc-a", 1))
	if err != nil {
		return err
	}
	if err := wantOutcome("a claim on one unchecked not-found answer", d.Outcome, rolelease.ClaimUnavailable); err != nil {
		return err
	}
	r.bucket.NotFoundOnce(leaseKey)
	d, err = r.claim(softClaim("ses-a", "proc-a", 1))
	if err != nil {
		return err
	}
	return wantOutcome("a claim whose not-found answer the leader's index contradicts", d.Outcome, rolelease.ClaimGranted)
}

func unreadableIsUnavailable(ops leaseOps) error {
	for _, present := range []bool{true, false} {
		r := newClaimRig(ops)
		if present {
			r.put(clVacant(4))
		}
		r.bucket.Unreadable(leaseKey, true)
		before := r.bucket.LastSequence()
		d, err := r.claim(softClaim("ses-a", "proc-a", 1))
		if err != nil {
			return err
		}
		if d.Outcome != rolelease.ClaimUnavailable || d.NoLease != nil {
			return fmt.Errorf("a claim on an unreadable subject answers %q %+v; want unavailable", d.Outcome, d.NoLease)
		}
		if err := wantNoWrite("a claim on an unreadable subject", r, before); err != nil {
			return err
		}
	}
	return nil
}

func activatingIsUnavailable(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(rolelease.Lease{Generation: clGen, Role: clRole, Activating: &rolelease.Activating{
		ActivationID: leaseNonce, Deadline: rolelease.RecordTime(time.Now().Add(30 * time.Second)), Mover: rolelease.MoverFirstUse, Phase: rolelease.PhasePrepared,
	}})
	before := r.bucket.LastSequence()
	d, err := r.claim(hardClaim("ses-a", "proc-a", 1))
	if err != nil {
		return err
	}
	if d.Outcome != rolelease.ClaimUnavailable || d.NoLease != nil || d.Answer != nil {
		return fmt.Errorf("a claim of an Activating lease answers %q %+v %+v; want unavailable", d.Outcome, d.NoLease, d.Answer)
	}
	return wantNoWrite("a claim of an Activating lease", r, before)
}

func deleteMarkerIsAbsence(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(rolelease.Lease{Generation: clGen, Role: clRole, Activating: &rolelease.Activating{
		ActivationID: leaseNonce, Deadline: rolelease.RecordTime(time.Now().Add(30 * time.Second)), Mover: rolelease.MoverOperator, Phase: rolelease.PhasePrepared,
	}})
	if _, err := r.bucket.Apply(context.Background(), rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.DeleteOp(leaseKey, r.revision()))); err != nil {
		return err
	}
	d, err := r.claim(softClaim("ses-a", "proc-a", 1))
	if err != nil {
		return err
	}
	return wantOutcome("a claim over an aborted activation's delete marker", d.Outcome, rolelease.ClaimNoLease)
}

// TestRoleClaimAnswersItsCommittedRevision answers each granted claim from the record that its
// compare-and-set committed, and moves the live push to the context of the holder's latest claim
// with the count, every position and every floor unchanged.
func TestRoleClaimAnswersItsCommittedRevision(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"committed-revision", claimAnswersItsCommittedRevision},
		{"same-context", sameContextClaimWritesNothing},
		{"other-context", otherContextClaimMovesTheLivePush},
		{"two-contexts", twoContextsRaceAndTheLastLandingKeepsThePush},
	}, []recFault[leaseOps]{
		{"answer from a read after the commit", "committed-revision", clWith(func(o *leaseOps) { o.answer = answerFromAReadAfterTheCommit })},
		{"answer the handled position alone", "committed-revision", clWith(func(o *leaseOps) {
			o.answer = answerChanging(func(b *rolelease.ProjectBounds) { b.Floor = 0 })
		})},
		{"answer the expiry floor alone", "committed-revision", clWith(func(o *leaseOps) {
			o.answer = answerChanging(func(b *rolelease.ProjectBounds) { b.Handled = 0 })
		})},
		{"name the out-of-scope project", "committed-revision", clWith(func(o *leaseOps) { o.answer = answerNamingEveryProject })},
		{"write on a same-context claim", "same-context", clWith(func(o *leaseOps) { o.claim = claimWritingOnTheSameContext })},
		{"raise the count on a context move", "other-context", clWith(func(o *leaseOps) {
			o.claim = contextMoveChanging(func(l *rolelease.Lease) { l.Active.Pair.Count++ })
		})},
		{"move a position or a floor on a context move", "other-context", clWith(func(o *leaseOps) {
			o.claim = contextMoveChanging(func(l *rolelease.Lease) {
				state := l.Active.Projects[clProject]
				state.Handled++
				state.Floor++
				l.Active.Projects[clProject] = state
			})
		})},
	})
}

func answerFromAReadAfterTheCommit(r *claimRig, d rolelease.ClaimDecision) rolelease.ClaimAnswer {
	return rolelease.AnswerClaim(r.lease(), []string{clProject})
}

func answerChanging(change func(b *rolelease.ProjectBounds)) func(r *claimRig, d rolelease.ClaimDecision) rolelease.ClaimAnswer {
	return func(r *claimRig, d rolelease.ClaimDecision) rolelease.ClaimAnswer {
		answer := *d.Answer
		answer.Projects = map[string]rolelease.ProjectBounds{}
		for project, bounds := range d.Answer.Projects {
			change(&bounds)
			answer.Projects[project] = bounds
		}
		return answer
	}
}

func answerNamingEveryProject(r *claimRig, d rolelease.ClaimDecision) rolelease.ClaimAnswer {
	return rolelease.AnswerClaim(*d.Lease, []string{clProject, clOther})
}

func claimWritingOnTheSameContext(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	d, err := clReal().claim(r, read, req)
	if err == nil && d.Outcome == rolelease.ClaimGranted && d.Write == nil {
		lease := *d.Lease
		holder := *lease.Active.Holder
		holder.ClaimedAt = rolelease.RecordTime(time.Now())
		lease.Active.Holder = &holder
		d.Write, err = leaseBatch(read, rolelease.WriteClaim, lease)
	}
	return d, err
}

func contextMoveChanging(change func(l *rolelease.Lease)) func(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	return func(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
		d, err := clReal().claim(r, read, req)
		if err == nil && d.Outcome == rolelease.ClaimGranted && d.Write != nil {
			d.Write = rewriteLease(d.Write, change)
			lease, _ := rolelease.DecodeLease(d.Write.Ops[0].Key, d.Write.Ops[0].Value)
			answer := rolelease.AnswerClaim(lease, req.Projects)
			d.Lease, d.Answer = &lease, &answer
		}
		return d, err
	}
}

func claimAnswersItsCommittedRevision(ops leaseOps) error {
	r := newClaimRig(ops)
	lease := clHeld(clHolder("ses-s", "proc-1", 1, time.Now()), 4)
	state := lease.Active.Projects[clProject]
	state.Pending = nil
	lease.Active.Projects[clProject] = state
	r.put(lease)
	r.heartbeat("ses-s", "proc-1")
	req := hardClaim("ses-s", "proc-2", 2)
	d, err := r.claim(req)
	if err != nil {
		return err
	}
	if err := r.ops.receipt(r, clReceipt{"ses-s", "proc-2", clPair(5), clProject, 46}); err != nil {
		return fmt.Errorf("the new holder's receipt between the commit and the answer: %w", err)
	}
	if err := expireDueCopy(r, clProject, 47); err != nil {
		return fmt.Errorf("the expiry decision between the commit and the answer: %w", err)
	}
	answer := r.ops.answer(r, d)
	want := rolelease.ClaimAnswer{
		Role: clRole, Session: "ses-s", ClientInstanceID: "proc-2", Pair: clPair(5),
		Projects: map[string]rolelease.ProjectBounds{clProject: {Handled: 40, Floor: 35}},
	}
	if d.Outcome != rolelease.ClaimGranted || !reflect.DeepEqual(answer, want) {
		return fmt.Errorf("the claim of a new process of the holder's session answers %q %+v; want %+v", d.Outcome, answer, want)
	}
	before := r.bucket.LastSequence()
	retry, err := r.claim(req)
	if err != nil {
		return err
	}
	if err := wantNoWrite("the holder's retry", r, before); err != nil {
		return err
	}
	if retry.Answer == nil || retry.Answer.Pair != clPair(5) {
		return fmt.Errorf("the holder's retry answers %+v; want %+v", retry.Answer, clPair(5))
	}
	if _, err := r.release(laneRelease("ses-s", "proc-2", clPair(5))); err != nil {
		return err
	}
	if err := wantPair("the release after the claim", r.lease(), clPair(6)); err != nil {
		return err
	}
	again, err := r.claim(req)
	if err != nil {
		return err
	}
	if again.Answer == nil || again.Answer.Pair != clPair(7) {
		return fmt.Errorf("the session's claim after its release answers %+v; want %+v", again.Answer, clPair(7))
	}
	return nil
}

func sameContextClaimWritesNothing(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-s", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-s", "proc-1")
	before := r.bucket.LastSequence()
	d, err := r.claim(softClaim("ses-s", "proc-1", 1))
	if err != nil {
		return err
	}
	if err := wantNoWrite("the live holder's claim from its live-push context", r, before); err != nil {
		return err
	}
	want := rolelease.AnswerClaim(r.lease(), []string{clProject})
	if d.Outcome != rolelease.ClaimGranted || d.Answer == nil || !reflect.DeepEqual(*d.Answer, want) {
		return fmt.Errorf("the same-context claim answers %q %+v; want %+v from the current revision", d.Outcome, d.Answer, want)
	}
	return nil
}

func otherContextClaimMovesTheLivePush(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-s", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-s", "proc-1")
	before := r.lease()
	d, err := r.claim(softClaim("ses-s", "proc-1", 2))
	if err != nil {
		return err
	}
	after := r.lease()
	if writes := r.journal.Of(rolelease.WriteClaim); len(writes) != 1 {
		return fmt.Errorf("the context move landed %d claim writes; want one compare-and-set", len(writes))
	}
	if after.Active.Holder.LivePushContext != clContext(after.Active.Holder.Session, 2) {
		return fmt.Errorf("the context move leaves the live push on %s; want %s", after.Active.Holder.LivePushContext, clContext(after.Active.Holder.Session, 2))
	}
	if err := wantPair("the context move", after, clPair(4)); err != nil {
		return err
	}
	if !reflect.DeepEqual(after.Active.Projects, before.Active.Projects) {
		return fmt.Errorf("the context move changed the projects from %+v to %+v", before.Active.Projects, after.Active.Projects)
	}
	want := rolelease.AnswerClaim(after, []string{clProject})
	if d.Answer == nil || !reflect.DeepEqual(*d.Answer, want) {
		return fmt.Errorf("the context move answers %+v; want %+v from the revision that records it", d.Answer, want)
	}
	return nil
}

func twoContextsRaceAndTheLastLandingKeepsThePush(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-s", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-s", "proc-1")
	read := r.read()
	second, err := r.ops.claim(r, read, softClaim("ses-s", "proc-1", 2))
	if err != nil {
		return err
	}
	third, err := r.ops.claim(r, read, softClaim("ses-s", "proc-1", 3))
	if err != nil {
		return err
	}
	if err := r.ops.apply(r, second.Write); err != nil {
		return err
	}
	if err := r.ops.apply(r, third.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
		return fmt.Errorf("the second context's write on the same read answers %v; want a failed condition", err)
	}
	if _, err := r.claim(softClaim("ses-s", "proc-1", 3)); err != nil {
		return err
	}
	lease := r.lease()
	if lease.Active.Holder.LivePushContext != clContext(lease.Active.Holder.Session, 3) {
		return fmt.Errorf("after both contexts claimed the live push is on %s; want the last landing, %s", lease.Active.Holder.LivePushContext, clContext(lease.Active.Holder.Session, 3))
	}
	return wantPair("the two contexts' claims", lease, clPair(4))
}

// TestUnresponsiveRoleHolderKeepsUnmarkedLeaseUntilGone keeps an unmarked holder through every
// age below the presence expiry when no claim is made, and reads presence, not claim renewal.
func TestUnresponsiveRoleHolderKeepsUnmarkedLeaseUntilGone(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"reaper-until-gone", reaperKeepsAnUnmarkedHolderUntilGone},
		{"explicit-claim", explicitClaimIsAnotherSchedule},
		{"presence-not-renewal", reaperReadsPresenceNotRenewal},
	}, []recFault[leaseOps]{
		{"reap an unmarked holder before gone", "reaper-until-gone", clWith(func(o *leaseOps) { o.presence = presenceGoneAfterTheLiveWindow })},
		{"read claim renewal instead of presence", "presence-not-renewal", clWith(func(o *leaseOps) { o.presence = presenceFromClaimRenewal })},
	})
}

func presenceGoneAfterTheLiveWindow(r *claimRig) rolelease.Presence {
	return presenceFunc(func(ctx context.Context, session, instance string) (rolelease.PresenceRecord, error) {
		record, err := r.presence.Read(ctx, session, instance)
		if err == nil && time.Since(record.StoredAt) > rolelease.LiveWindow {
			return rolelease.PresenceRecord{}, rolelease.ErrNotFound
		}
		return record, err
	})
}

func presenceFromClaimRenewal(r *claimRig) rolelease.Presence {
	return presenceFunc(func(ctx context.Context, session, instance string) (rolelease.PresenceRecord, error) {
		if lease, _, ok := r.current(); ok && lease.Active.Holder != nil && lease.Active.Holder.Session == session {
			return rolelease.PresenceRecord{Session: session, ClientInstanceID: instance, StoredAt: time.Time(lease.Active.Holder.ClaimedAt)}, nil
		}
		return r.presence.Read(ctx, session, instance)
	})
}

func reaperKeepsAnUnmarkedHolderUntilGone(ops leaseOps) error {
	for _, age := range []struct {
		after  time.Duration
		reaped bool
	}{
		{299 * time.Second, false}, {300 * time.Second, false}, {301 * time.Second, false},
		{rolelease.PresenceExpiry - time.Second, false}, {rolelease.PresenceExpiry, true}, {rolelease.PresenceExpiry + time.Second, true},
	} {
		r := newClaimRig(ops)
		r.put(clHeld(clHolder("ses-h", "proc-1", 1, time.Now()), 4))
		r.heartbeat("ses-h", "proc-1")
		synctest.Sleep(age.after)
		d, err := r.reap()
		if err != nil {
			return err
		}
		want, pair, holder := rolelease.ReapKept, clPair(4), "ses-h"
		if age.reaped {
			want, pair, holder = rolelease.ReapReaped, clPair(5), ""
		}
		if err := wantOutcome(fmt.Sprintf("the reaper at presence age %s", age.after), d.Outcome, want); err != nil {
			return err
		}
		lease := r.lease()
		if err := wantPair(fmt.Sprintf("the reaper at presence age %s", age.after), lease, pair); err != nil {
			return err
		}
		if err := wantHolder(fmt.Sprintf("the reaper at presence age %s", age.after), lease, holder, "proc-1"); err != nil {
			return err
		}
	}
	return nil
}

func explicitClaimIsAnotherSchedule(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-h", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-h", "proc-1")
	synctest.Sleep(301 * time.Second)
	reaped, err := r.reap()
	if err != nil {
		return err
	}
	if err := wantOutcome("the reaper at 301 seconds", reaped.Outcome, rolelease.ReapKept); err != nil {
		return err
	}
	d, err := r.claim(softClaim("ses-x", "proc-x", 2))
	if err != nil {
		return err
	}
	if err := wantOutcome("another session's soft claim at 301 seconds", d.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	return wantPair("another session's soft claim at 301 seconds", r.lease(), clPair(5))
}

func reaperReadsPresenceNotRenewal(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-h", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-h", "proc-1")
	synctest.Sleep(50 * time.Minute)
	if _, err := r.claim(softClaim("ses-h", "proc-1", 2)); err != nil {
		return err
	}
	synctest.Sleep(10 * time.Minute)
	d, err := r.reap()
	if err != nil {
		return err
	}
	if err := wantOutcome("the reaper when presence is gone and the claim is ten minutes old", d.Outcome, rolelease.ReapReaped); err != nil {
		return err
	}
	return wantHolder("the reaper when presence is gone", r.lease(), "", "")
}

// TestSameSessionSecondProcessGets409WhileHolderIsLive refuses another process of the holder's
// session strictly below the live window of the named holder process's presence.
func TestSameSessionSecondProcessGets409WhileHolderIsLive(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"second-process", secondProcessAtTheLiveWindow},
		{"holding-process", holdingProcessKeepsTheRole},
		{"the-holder-itself", holderItselfKeepsItsEpoch},
	}, []recFault[leaseOps]{
		{"same-session freshness with an inclusive boundary", "second-process", clWith(func(o *leaseOps) { o.presence = presenceShifted(time.Nanosecond) })},
		{"ignore the holding process", "holding-process", clWith(func(o *leaseOps) { o.presence = presenceOfTheSessionsOldestProcess })},
	})
}

func presenceShifted(by time.Duration) func(r *claimRig) rolelease.Presence {
	return func(r *claimRig) rolelease.Presence {
		return presenceFunc(func(ctx context.Context, session, instance string) (rolelease.PresenceRecord, error) {
			record, err := r.presence.Read(ctx, session, instance)
			record.StoredAt = record.StoredAt.Add(by)
			return record, err
		})
	}
}

func presenceOfTheSessionsOldestProcess(r *claimRig) rolelease.Presence {
	return presenceFunc(func(ctx context.Context, session, instance string) (rolelease.PresenceRecord, error) {
		var oldest *rolelease.PresenceRecord
		for _, process := range r.processes[session] {
			if record, err := r.presence.Read(ctx, session, process); err == nil && (oldest == nil || record.StoredAt.Before(oldest.StoredAt)) {
				oldest = &record
			}
		}
		if oldest == nil {
			return rolelease.PresenceRecord{}, rolelease.ErrNotFound
		}
		return *oldest, nil
	})
}

func presenceOfTheSessionsFreshestProcess(r *claimRig) rolelease.Presence {
	return presenceFunc(func(ctx context.Context, session, instance string) (rolelease.PresenceRecord, error) {
		var freshest *rolelease.PresenceRecord
		for _, process := range r.processes[session] {
			if record, err := r.presence.Read(ctx, session, process); err == nil && (freshest == nil || record.StoredAt.After(freshest.StoredAt)) {
				freshest = &record
			}
		}
		if freshest == nil {
			return rolelease.PresenceRecord{}, rolelease.ErrNotFound
		}
		return *freshest, nil
	})
}

func secondProcessAtTheLiveWindow(ops leaseOps) error {
	for _, age := range []struct {
		after   time.Duration
		outcome rolelease.ClaimOutcome
	}{{299 * time.Second, rolelease.ClaimHeld}, {300 * time.Second, rolelease.ClaimGranted}, {301 * time.Second, rolelease.ClaimGranted}} {
		r := newClaimRig(ops)
		r.put(clHeld(clHolder("ses-s", "proc-1", 1, time.Now()), 4))
		r.heartbeat("ses-s", "proc-1")
		synctest.Sleep(age.after)
		d, err := r.claim(softClaim("ses-s", "proc-2", 2))
		if err != nil {
			return err
		}
		if err := wantOutcome(fmt.Sprintf("a second process's soft claim at holder age %s", age.after), d.Outcome, age.outcome); err != nil {
			return err
		}
		pair := clPair(4)
		if age.outcome == rolelease.ClaimGranted {
			pair = clPair(5)
		}
		if err := wantPair(fmt.Sprintf("a second process's soft claim at holder age %s", age.after), r.lease(), pair); err != nil {
			return err
		}
	}
	return nil
}

func holdingProcessKeepsTheRole(ops leaseOps) error {
	r := newClaimRig(ops)
	r.heartbeat("ses-s", "proc-2")
	synctest.Sleep(400 * time.Second)
	r.put(clHeld(clHolder("ses-s", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-s", "proc-1")
	synctest.Sleep(10 * time.Second)
	d, err := r.claim(softClaim("ses-s", "proc-3", 3))
	if err != nil {
		return err
	}
	if err := wantOutcome("a third process's soft claim while the named holder is live and another process is stale", d.Outcome, rolelease.ClaimHeld); err != nil {
		return err
	}
	return wantHolder("the third process's soft claim", r.lease(), "ses-s", "proc-1")
}

func holderItselfKeepsItsEpoch(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-s", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-s", "proc-1")
	synctest.Sleep(10 * time.Second)
	d, err := r.claim(softClaim("ses-s", "proc-1", 2))
	if err != nil {
		return err
	}
	if err := wantOutcome("the holder's own claim from another context", d.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	return wantPair("the holder's own claim", r.lease(), clPair(4))
}

// TestHardSoftAndHandBackKeepTheirMeanings keeps today's outcomes: a hard claim takes the role
// from a live holder, another session's soft claim is refused through 300 seconds of presence and
// takes the role at 301, a declared predecessor hands over by today's instance match, and a
// hand-back keeps its holder until the reaper frees it.
func TestHardSoftAndHandBackKeepTheirMeanings(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"other-session-soft", otherSessionSoftClaimAtTheLiveWindow},
		{"other-session-hard", otherSessionHardClaimTakesALiveHolder},
		{"hand-back", handBackKeepsTheHolderUntilReaped},
		{"declared-predecessor", declaredPredecessorHandsOver},
		{"gone-holder", softClaimTakesAGoneHolder},
	}, []recFault[leaseOps]{
		{"other-session liveness with a strict boundary", "other-session-soft", clWith(func(o *leaseOps) { o.presence = presenceShifted(-time.Nanosecond) })},
	})
}

func otherSessionSoftClaimAtTheLiveWindow(ops leaseOps) error {
	for _, age := range []struct {
		after   time.Duration
		outcome rolelease.ClaimOutcome
	}{{299 * time.Second, rolelease.ClaimHeld}, {300 * time.Second, rolelease.ClaimHeld}, {301 * time.Second, rolelease.ClaimGranted}} {
		r := newClaimRig(ops)
		r.put(clHeld(clHolder("ses-h", "proc-1", 1, time.Now()), 4))
		r.heartbeat("ses-h", "proc-1")
		synctest.Sleep(age.after)
		d, err := r.claim(softClaim("ses-x", "proc-x", 2))
		if err != nil {
			return err
		}
		if err := wantOutcome(fmt.Sprintf("another session's soft claim at holder age %s", age.after), d.Outcome, age.outcome); err != nil {
			return err
		}
	}
	return nil
}

func otherSessionHardClaimTakesALiveHolder(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-h", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-h", "proc-1")
	synctest.Sleep(10 * time.Second)
	d, err := r.claim(hardClaim("ses-x", "proc-x", 2))
	if err != nil {
		return err
	}
	if err := wantOutcome("another session's hard claim of a live holder's role", d.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	lease := r.lease()
	if err := wantHolder("the hard claim", lease, "ses-x", "proc-x"); err != nil {
		return err
	}
	return wantPair("the hard claim", lease, clPair(5))
}

func handBackKeepsTheHolderUntilReaped(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-h", "proc-1", 1, time.Now()), 4))
	r.heartbeat("ses-h", "proc-1")
	d, err := r.release(laneRelease("ses-h", "", clPair(4)))
	if err != nil {
		return err
	}
	if err := wantOutcome("the processless release naming the lane", d.Outcome, rolelease.ReleaseHandedBack); err != nil {
		return err
	}
	lease := r.lease()
	if err := wantHolder("the hand-back", lease, "ses-h", "proc-1"); err != nil {
		return err
	}
	if err := wantPair("the hand-back", lease, clPair(4)); err != nil {
		return err
	}
	synctest.Sleep(10 * time.Second)
	r.heartbeat("ses-h", "proc-1")
	soft, err := r.claim(softClaim("ses-x", "proc-x", 2))
	if err != nil {
		return err
	}
	if err := wantOutcome("another session's soft claim of a handed-back live holder", soft.Outcome, rolelease.ClaimHeld); err != nil {
		return err
	}
	synctest.Sleep(289 * time.Second)
	kept, err := r.reap()
	if err != nil {
		return err
	}
	if err := wantOutcome("the reaper at base age 299 seconds", kept.Outcome, rolelease.ReapKept); err != nil {
		return err
	}
	synctest.Sleep(time.Second)
	reaped, err := r.reap()
	if err != nil {
		return err
	}
	if err := wantOutcome("the reaper at base age 300 seconds", reaped.Outcome, rolelease.ReapReaped); err != nil {
		return err
	}
	return wantPair("the reap of the handed-back holder", r.lease(), clPair(5))
}

func declaredPredecessorHandsOver(ops leaseOps) error {
	for _, row := range []struct {
		name             string
		holderInstance   string
		claimantInstance string
		predecessorAge   time.Duration
		outcome          rolelease.ClaimOutcome
	}{
		{"a live predecessor of the claimant's own process", "proc-1", "proc-1", 10 * time.Second, rolelease.ClaimGranted},
		{"a live predecessor of another process", "proc-1", "proc-2", 10 * time.Second, rolelease.ClaimHeld},
		{"a live predecessor and a claimant with an empty id", "proc-1", "", 10 * time.Second, rolelease.ClaimGranted},
		{"a live predecessor with an empty id", "", "proc-2", 10 * time.Second, rolelease.ClaimGranted},
		{"a predecessor past the live window", "proc-1", "proc-2", 301 * time.Second, rolelease.ClaimGranted},
	} {
		r := newClaimRig(ops)
		r.put(clHeld(clHolder("ses-p", row.holderInstance, 1, time.Now()), 4))
		r.heartbeat("ses-p", row.holderInstance)
		synctest.Sleep(row.predecessorAge)
		req := softClaim("ses-s", row.claimantInstance, 2)
		req.Predecessor = "ses-p"
		d, err := r.claim(req)
		if err != nil {
			return err
		}
		if err := wantOutcome(row.name, d.Outcome, row.outcome); err != nil {
			return err
		}
	}
	return nil
}

func softClaimTakesAGoneHolder(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-h", "proc-1", 1, time.Now()), 4))
	d, err := r.claim(softClaim("ses-x", "proc-x", 2))
	if err != nil {
		return err
	}
	return wantOutcome("another session's soft claim of a holder with no presence", d.Outcome, rolelease.ClaimGranted)
}

// TestHandedBackRoleFreesOnlyAfterLiveWindow freezes HandBackAgeBase at the holder's last
// canonical presence time and reaps the marked holder once that base is 300 seconds old, while
// its presence stays live.
func TestHandedBackRoleFreesOnlyAfterLiveWindow(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"base-age", markedHolderAtBaseAge},
		{"mark-after-the-base", markAfterThePresenceTime},
		{"repeated-mark-and-heartbeats", repeatedMarkAndHeartbeatsKeepTheBase},
		{"generation-copy", generationCopyKeepsTheBase},
		{"stale-operations", staleOperationsChangeNoReplacement},
	}, []recFault[leaseOps]{
		{"gate marked reaping on Live state", "base-age", clWith(func(o *leaseOps) { o.reap = reapOnlyWhenNotLive })},
		{"use the mark time as the base", "mark-after-the-base", clWith(func(o *leaseOps) { o.release = markAtTheMarkTime })},
		{"advance the base on a repeated mark", "repeated-mark-and-heartbeats", clWith(func(o *leaseOps) { o.release = repeatedMarkAdvancingTheBase })},
		{"advance the base on a heartbeat", "repeated-mark-and-heartbeats", clWith(func(o *leaseOps) { o.heartbeat = heartbeatAdvancingTheBase })},
	})
}

func reapOnlyWhenNotLive(r *claimRig, read rolelease.LeaseRead) (rolelease.ReapDecision, error) {
	d, err := clReal().reap(r, read)
	if err == nil && d.Outcome == rolelease.ReapReaped {
		lease, _, _ := r.current()
		state, stateErr := rolelease.HolderStateOf(context.Background(), *lease.Active.Holder, r.presence, leasetest.NoMark(lease.Active.Holder.Session), time.Now())
		if stateErr == nil && state == rolelease.HolderLive {
			return rolelease.ReapDecision{Outcome: rolelease.ReapKept}, nil
		}
	}
	return d, err
}

func markAtTheMarkTime(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
	now := presenceFunc(func(ctx context.Context, session, instance string) (rolelease.PresenceRecord, error) {
		return rolelease.PresenceRecord{Session: session, ClientInstanceID: instance, StoredAt: time.Now()}, nil
	})
	return rolelease.DecideRelease(context.Background(), read, req, now, r.suspended(read))
}

func repeatedMarkAdvancingTheBase(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
	d, err := clReal().release(r, read, req)
	if err != nil || d.Outcome != rolelease.ReleaseUnchanged || d.Lease == nil || d.Lease.Active.Holder == nil || d.Lease.Active.Holder.HandBack == nil {
		return d, err
	}
	h := d.Lease.Active.Holder
	record, err := r.presence.Read(context.Background(), h.Session, h.ClientInstanceID)
	if err != nil {
		return d, nil
	}
	lease := *d.Lease
	holder := *h
	holder.HandBack = &rolelease.HandBack{AgeBase: rolelease.RecordTime(record.StoredAt)}
	lease.Active.Holder = &holder
	d.Write, err = leaseBatch(read, rolelease.WriteHandBackMark, lease)
	return d, err
}

func heartbeatAdvancingTheBase(r *claimRig, session, instance string) {
	r.presence.Heartbeat(session, instance, time.Now())
	_, _ = attempt(r, func(read rolelease.LeaseRead) (struct{}, *rolelease.Batch, error) {
		lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
		if err != nil || lease.Active == nil || lease.Active.Holder == nil || lease.Active.Holder.HandBack == nil || lease.Active.Holder.Session != session {
			return struct{}{}, nil, err
		}
		holder := *lease.Active.Holder
		holder.HandBack = &rolelease.HandBack{AgeBase: rolelease.RecordTime(time.Now())}
		lease.Active.Holder = &holder
		batch, err := leaseBatch(read, rolelease.WriteHandBackMark, lease)
		return struct{}{}, batch, err
	})
}

func markedHolder(ops leaseOps, markAfter time.Duration) (*claimRig, time.Time, error) {
	r := newClaimRig(ops)
	base := time.Now()
	r.put(clHeld(clHolder("ses-h", "proc-1", 1, base), 4))
	r.heartbeat("ses-h", "proc-1")
	synctest.Sleep(markAfter)
	d, err := r.release(laneRelease("ses-h", "", clPair(4)))
	if err != nil {
		return nil, base, err
	}
	if err := wantOutcome("the processless release naming the lane", d.Outcome, rolelease.ReleaseHandedBack); err != nil {
		return nil, base, err
	}
	return r, base, nil
}

func liveUntil(r *claimRig, base time.Time, until time.Duration) {
	for next := base.Add(90 * time.Second); !next.After(base.Add(until)); next = next.Add(90 * time.Second) {
		if wait := time.Until(next); wait > 0 {
			synctest.Sleep(wait)
			r.heartbeat("ses-h", "proc-1")
		}
	}
	synctest.Sleep(time.Until(base.Add(until)))
}

func wantReapAt(r *claimRig, at time.Duration, reaped bool) error {
	d, err := r.reap()
	if err != nil {
		return err
	}
	want, pair := rolelease.ReapKept, clPair(4)
	if reaped {
		want, pair = rolelease.ReapReaped, clPair(5)
	}
	if err := wantOutcome(fmt.Sprintf("the reaper at base age %s", at), d.Outcome, want); err != nil {
		return err
	}
	return wantPair(fmt.Sprintf("the reaper at base age %s", at), r.lease(), pair)
}

func markedHolderAtBaseAge(ops leaseOps) error {
	for _, age := range []struct {
		at     time.Duration
		reaped bool
	}{{299 * time.Second, false}, {300 * time.Second, true}, {301 * time.Second, true}} {
		r, base, err := markedHolder(ops, 0)
		if err != nil {
			return err
		}
		revision := r.revision()
		liveUntil(r, base, age.at)
		if r.revision() != revision {
			return fmt.Errorf("heartbeats moved the lease from revision %d to %d", revision, r.revision())
		}
		if err := wantReapAt(r, age.at, age.reaped); err != nil {
			return err
		}
	}
	return nil
}

func markAfterThePresenceTime(ops leaseOps) error {
	r, base, err := markedHolder(ops, 100*time.Second)
	if err != nil {
		return err
	}
	if got := time.Time(r.lease().Active.Holder.HandBack.AgeBase); !got.Equal(base) {
		return fmt.Errorf("the mark made at 100 seconds froze the base %s; want the presence time %s", got, base)
	}
	liveUntil(r, base, 300*time.Second)
	return wantReapAt(r, 300*time.Second, true)
}

func repeatedMarkAndHeartbeatsKeepTheBase(ops leaseOps) error {
	r, base, err := markedHolder(ops, 0)
	if err != nil {
		return err
	}
	liveUntil(r, base, 200*time.Second)
	before := r.bucket.LastSequence()
	d, err := r.release(laneRelease("ses-h", "", clPair(4)))
	if err != nil {
		return err
	}
	if err := wantOutcome("the repeated mark", d.Outcome, rolelease.ReleaseUnchanged); err != nil {
		return err
	}
	if err := wantNoWrite("the repeated mark and the heartbeats", r, before); err != nil {
		return err
	}
	if got := time.Time(r.lease().Active.Holder.HandBack.AgeBase); !got.Equal(base) {
		return fmt.Errorf("after a repeated mark and heartbeats the base is %s; want %s", got, base)
	}
	liveUntil(r, base.Add(200*time.Second), 100*time.Second)
	return wantReapAt(r, 300*time.Second, true)
}

func generationCopyKeepsTheBase(ops leaseOps) error {
	r, base, err := markedHolder(ops, 0)
	if err != nil {
		return err
	}
	if err := copyToGeneration(r, clGen+1); err != nil {
		return err
	}
	if got := time.Time(r.lease().Active.Holder.HandBack.AgeBase); !got.Equal(base) {
		return fmt.Errorf("the generation copy holds the base %s; want %s", got, base)
	}
	liveUntil(r, base, 299*time.Second)
	if d, err := r.reap(); err != nil || d.Outcome != rolelease.ReapKept {
		return fmt.Errorf("the reaper of the copy at base age 299 seconds answers %q, %v", d.Outcome, err)
	}
	synctest.Sleep(time.Second)
	d, err := r.reap()
	if err != nil {
		return err
	}
	return wantOutcome("the reaper of the copy at base age 300 seconds", d.Outcome, rolelease.ReapReaped)
}

func staleOperationsChangeNoReplacement(ops leaseOps) error {
	r, base, err := markedHolder(ops, 0)
	if err != nil {
		return err
	}
	liveUntil(r, base, 300*time.Second)
	if err := wantReapAt(r, 300*time.Second, true); err != nil {
		return err
	}
	if _, err := r.claim(softClaim("ses-t", "proc-t", 2)); err != nil {
		return err
	}
	before := r.bucket.LastSequence()
	for _, req := range []rolelease.ReleaseRequest{laneRelease("ses-h", "proc-1", clPair(4)), laneRelease("ses-h", "", clPair(4))} {
		d, err := r.release(req)
		if err != nil {
			return err
		}
		if err := wantOutcome("the reaped holder's late release or mark", d.Outcome, rolelease.ReleaseSuperseded); err != nil {
			return err
		}
	}
	if err := wantNoWrite("the reaped holder's late release and mark", r, before); err != nil {
		return err
	}
	lease := r.lease()
	if err := wantHolder("the reaped holder's late operations", lease, "ses-t", "proc-t"); err != nil {
		return err
	}
	return wantPair("the reaped holder's late operations", lease, clPair(6))
}

// TestEmptyInstanceSessionIsOneHolder keeps today's rules for a session whose connections carry
// no client_instance_id: its empty-id connections are one holder, never the holder's own process,
// weighed by their own presence or, with none, by the lease's claim time.
func TestEmptyInstanceSessionIsOneHolder(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"stopped-empty-id-holder", stoppedEmptyIDHolder},
		{"absent-presence", emptyIDHolderWithNoPresence},
		{"hand-back", emptyIDHandBack},
		{"two-lives", twoEmptyIDLives},
		{"predecessor", emptyIDPredecessorHandsOver},
	}, []recFault[leaseOps]{
		{"treat an empty id as its own process", "stopped-empty-id-holder", clWith(func(o *leaseOps) { o.claim = claimTreatingTheEmptyIDAsAProcess })},
		{"let a non-empty process match an empty-id holder", "stopped-empty-id-holder", clWith(func(o *leaseOps) { o.claim = claimMatchingAnEmptyIDHolder })},
		{"count non-empty presence for an empty-id holder", "stopped-empty-id-holder", clWith(func(o *leaseOps) { o.presence = presenceOfTheSessionsFreshestProcess })},
		{"adopt the empty-id lease on the first heartbeat", "absent-presence", clWith(func(o *leaseOps) { o.heartbeat = heartbeatAdoptingTheLease })},
		{"rewrite ClaimedAt on a heartbeat", "absent-presence", clWith(func(o *leaseOps) { o.heartbeat = heartbeatRewritingClaimedAt })},
		{"rewrite ClaimedAt on a receipt", "absent-presence", clWith(func(o *leaseOps) { o.receipt = receiptRewritingClaimedAt })},
		{"mark hand-back without the lane, process and force predicate", "hand-back", clWith(func(o *leaseOps) { o.release = releaseMarkingEveryRelease })},
		{"raise the epoch for a process change inside the session", "two-lives", clWith(func(o *leaseOps) { o.claim = claimRaisingTheEpochInsideTheSession })},
		{"reject the second life's release by process", "two-lives", clWith(func(o *leaseOps) {
			o.release = func(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
				if req.ClientInstanceID == "" {
					req.ClientInstanceID = "pid-2"
				}
				return clReal().release(r, read, req)
			}
		})},
	})
}

func claimTreatingTheEmptyIDAsAProcess(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	if req.ClientInstanceID == "" {
		read = rewriteRead(read, func(l *rolelease.Lease) {
			if h := l.Active.Holder; h != nil && h.Session == req.Session && h.ClientInstanceID == "" {
				h.ClientInstanceID = "empty-process"
				req.ClientInstanceID = "empty-process"
			}
		})
	}
	return clReal().claim(r, read, req)
}

func claimMatchingAnEmptyIDHolder(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	read = rewriteRead(read, func(l *rolelease.Lease) {
		if h := l.Active.Holder; h != nil && h.Session == req.Session && h.ClientInstanceID == "" {
			h.ClientInstanceID = req.ClientInstanceID
		}
	})
	return clReal().claim(r, read, req)
}

func heartbeatAdoptingTheLease(r *claimRig, session, instance string) {
	r.presence.Heartbeat(session, instance, time.Now())
	if lease, _, ok := r.current(); ok && instance != "" {
		if h := lease.Active.Holder; h != nil && h.Session == session && h.ClientInstanceID == "" {
			_, _ = r.claim(hardClaim(session, instance, 99))
		}
	}
}

func heartbeatRewritingClaimedAt(r *claimRig, session, instance string) {
	r.presence.Heartbeat(session, instance, time.Now())
	_, _ = attempt(r, func(read rolelease.LeaseRead) (struct{}, *rolelease.Batch, error) {
		lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
		if err != nil || lease.Active.Holder == nil || lease.Active.Holder.Session != session {
			return struct{}{}, nil, err
		}
		holder := *lease.Active.Holder
		holder.ClaimedAt = rolelease.RecordTime(time.Now())
		lease.Active.Holder = &holder
		batch, err := leaseBatch(read, rolelease.WriteClaim, lease)
		return struct{}{}, batch, err
	})
}

func receiptRewritingClaimedAt(r *claimRig, req clReceipt) error {
	if err := commitReceipt(r, req); err != nil {
		return err
	}
	_, err := attempt(r, func(read rolelease.LeaseRead) (struct{}, *rolelease.Batch, error) {
		lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
		if err != nil || lease.Active.Holder == nil || lease.Active.Holder.Session != req.session {
			return struct{}{}, nil, err
		}
		holder := *lease.Active.Holder
		holder.ClaimedAt = rolelease.RecordTime(time.Now())
		lease.Active.Holder = &holder
		batch, err := leaseBatch(read, rolelease.WriteReceipt, lease)
		return struct{}{}, batch, err
	})
	return err
}

func releaseMarkingEveryRelease(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
	req.NamesLaneTopic, req.Force, req.ClientInstanceID = true, false, ""
	return clReal().release(r, read, req)
}

func claimRaisingTheEpochInsideTheSession(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	d, err := clReal().claim(r, read, req)
	if err == nil && d.Write != nil && req.ClientInstanceID == "" {
		before, _ := rolelease.DecodeLease(read.Key, read.Entry.Value)
		if before.Active.Holder != nil && d.Lease.Active.Pair == before.Active.Pair {
			d.Write = rewriteLease(d.Write, func(l *rolelease.Lease) { l.Active.Pair.Count++ })
		}
	}
	return d, err
}

func emptyIDHolder(ops leaseOps, present bool) (*claimRig, time.Time, error) {
	r := newClaimRig(ops)
	r.put(clVacant(4))
	claimed := time.Now()
	if present {
		r.heartbeat("ses-s", "")
	}
	d, err := r.claim(softClaim("ses-s", "", 1))
	if err != nil {
		return nil, claimed, err
	}
	if err := wantOutcome("the empty-id connection's claim", d.Outcome, rolelease.ClaimGranted); err != nil {
		return nil, claimed, err
	}
	return r, claimed, nil
}

func heartbeatProcessUntil(r *claimRig, base time.Time, until time.Duration) {
	for next := base; !next.After(base.Add(until)); next = next.Add(90 * time.Second) {
		synctest.Sleep(time.Until(next))
		r.heartbeat("ses-s", "proc-p")
	}
	synctest.Sleep(time.Until(base.Add(until)))
}

func sameSessionClaimsAtTheLiveWindow(ops leaseOps, present bool) error {
	for _, row := range []struct {
		name     string
		instance string
		after    time.Duration
		outcome  rolelease.ClaimOutcome
		pair     rolelease.Pair
	}{
		{"a claim with an id at 299 seconds", "proc-p", 299 * time.Second, rolelease.ClaimHeld, clPair(5)},
		{"a claim without an id at 299 seconds", "", 299 * time.Second, rolelease.ClaimHeld, clPair(5)},
		{"a claim with an id at 300 seconds", "proc-p", 300 * time.Second, rolelease.ClaimGranted, clPair(6)},
		{"a claim without an id at 300 seconds", "", 300 * time.Second, rolelease.ClaimGranted, clPair(5)},
	} {
		r, claimed, err := emptyIDHolder(ops, present)
		if err != nil {
			return err
		}
		revision := r.revision()
		heartbeatProcessUntil(r, claimed, row.after)
		if r.revision() != revision {
			return fmt.Errorf("the non-empty process's heartbeats moved the lease from revision %d to %d", revision, r.revision())
		}
		if err := r.ops.receipt(r, clReceipt{"ses-s", "", clPair(5), clProject, 413}); err != nil {
			return err
		}
		d, err := r.claim(softClaim("ses-s", row.instance, 2))
		if err != nil {
			return err
		}
		if err := wantOutcome(row.name, d.Outcome, row.outcome); err != nil {
			return err
		}
		lease := r.lease()
		if err := wantPair(row.name, lease, row.pair); err != nil {
			return err
		}
		if row.outcome == rolelease.ClaimGranted {
			if err := wantHolder(row.name, lease, "ses-s", row.instance); err != nil {
				return err
			}
		}
	}
	return nil
}

func stoppedEmptyIDHolder(ops leaseOps) error { return sameSessionClaimsAtTheLiveWindow(ops, true) }

func emptyIDHolderWithNoPresence(ops leaseOps) error {
	return sameSessionClaimsAtTheLiveWindow(ops, false)
}

func emptyIDHandBack(ops leaseOps) error {
	for _, row := range []struct {
		name    string
		req     rolelease.ReleaseRequest
		outcome rolelease.ReleaseOutcome
	}{
		{"an empty-id release naming the lane without force", laneRelease("ses-s", "", clPair(5)), rolelease.ReleaseHandedBack},
		{"a deregistration that names no topic", rolelease.ReleaseRequest{Session: "ses-s", Pair: new(clPair(5))}, rolelease.ReleaseUnchanged},
		{"a forced release", rolelease.ReleaseRequest{Session: "ses-s", Pair: new(clPair(5)), NamesLaneTopic: true, Force: true}, rolelease.ReleaseReleased},
		{"a release naming a process", laneRelease("ses-s", "proc-p", clPair(5)), rolelease.ReleaseSuperseded},
	} {
		r, _, err := emptyIDHolder(ops, true)
		if err != nil {
			return err
		}
		d, err := r.release(row.req)
		if err != nil {
			return err
		}
		if err := wantOutcome(row.name, d.Outcome, row.outcome); err != nil {
			return err
		}
		marked := false
		if h := r.lease().Active.Holder; h != nil && h.HandBack != nil {
			marked = true
		}
		if marked != (row.outcome == rolelease.ReleaseHandedBack) {
			return fmt.Errorf("%s leaves the lease marked handed back: %t", row.name, marked)
		}
	}
	return nil
}

func twoEmptyIDLives(ops leaseOps) error {
	r, claimed, err := emptyIDHolder(ops, true)
	if err != nil {
		return err
	}
	synctest.Sleep(rolelease.LiveWindow)
	d, err := r.claim(softClaim("ses-s", "", 2))
	if err != nil {
		return err
	}
	if err := wantOutcome("the second empty-id life's claim at 300 seconds", d.Outcome, rolelease.ClaimGranted); err != nil {
		return err
	}
	lease := r.lease()
	if err := wantPair("the second empty-id life's claim", lease, clPair(5)); err != nil {
		return err
	}
	if h := lease.Active.Holder; !time.Time(h.ClaimedAt).Equal(claimed.Add(rolelease.LiveWindow)) || h.LivePushContext != clContext(h.Session, 2) {
		return fmt.Errorf("the second life's claim leaves ClaimedAt %s and the live push on %s; want %s and %s",
			time.Time(h.ClaimedAt), h.LivePushContext, claimed.Add(rolelease.LiveWindow), clContext(h.Session, 2))
	}
	r.heartbeat("ses-s", "")
	if err := r.ops.receipt(r, clReceipt{"ses-s", "", clPair(5), clProject, 41}); err != nil {
		return fmt.Errorf("the second life's receipt at the unchanged epoch: %w", err)
	}
	marked, err := r.release(laneRelease("ses-s", "", clPair(5)))
	if err != nil {
		return err
	}
	if err := wantOutcome("the second life's hand-back", marked.Outcome, rolelease.ReleaseHandedBack); err != nil {
		return err
	}
	released, err := r.release(rolelease.ReleaseRequest{Session: "ses-s", Pair: new(clPair(5)), NamesLaneTopic: true, Force: true})
	if err != nil {
		return err
	}
	if err := wantOutcome("the second life's release", released.Outcome, rolelease.ReleaseReleased); err != nil {
		return err
	}
	return wantPair("the second life's release", r.lease(), clPair(6))
}

func emptyIDPredecessorHandsOver(ops leaseOps) error {
	for _, row := range []struct {
		name, holderInstance, claimantInstance string
	}{
		{"a live predecessor with an empty id", "", "proc-s"},
		{"a claimant with an empty id", "proc-p", ""},
	} {
		r := newClaimRig(ops)
		r.put(clHeld(clHolder("ses-p", row.holderInstance, 1, time.Now()), 4))
		r.heartbeat("ses-p", row.holderInstance)
		req := softClaim("ses-s", row.claimantInstance, 2)
		req.Predecessor = "ses-p"
		d, err := r.claim(req)
		if err != nil {
			return err
		}
		if err := wantOutcome(row.name, d.Outcome, rolelease.ClaimGranted); err != nil {
			return err
		}
		if err := wantPair(row.name, r.lease(), clPair(5)); err != nil {
			return err
		}
	}
	return nil
}

// TestRoleLeaseEpochChangesOnlyWithHolder raises the count by exactly one at each holder change
// and at no other write, read or heartbeat, and keeps every project's evidence through them; a
// restore under a new generation and an empty recreation never repeat an epoch.
func TestRoleLeaseEpochChangesOnlyWithHolder(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{{"holder-changes-only", epochChangesOnlyWithHolder}}, []recFault[leaseOps]{
		{"derive the epoch from the raw revision", "holder-changes-only", clWith(func(o *leaseOps) {
			o.epoch = func(r *claimRig) (rolelease.Pair, bool) {
				if _, revision, ok := r.current(); ok {
					return clPair(revision), true
				}
				return rolelease.Pair{}, false
			}
		})},
	})
}

type projectEvidence struct {
	Handled, Floor uint64
	Retention      *rolelease.RetentionDescriptor
	Pending        *rolelease.PendingSlot
}

func evidenceOf(lease rolelease.Lease) map[string]projectEvidence {
	evidence := map[string]projectEvidence{}
	for project, state := range lease.Active.Projects {
		evidence[project] = projectEvidence{state.Handled, state.Floor, state.Retention, state.Pending}
	}
	return evidence
}

func epochChangesOnlyWithHolder(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clVacant(4))
	var restore leasetest.BucketCut
	type step struct {
		name    string
		raises  bool
		writes  bool
		handled uint64
		do      func() error
	}
	granted := func(req rolelease.ClaimRequest) func() error {
		return func() error {
			d, err := r.claim(req)
			if err == nil && d.Outcome != rolelease.ClaimGranted {
				err = fmt.Errorf("answered %q", d.Outcome)
			}
			return err
		}
	}
	steps := []step{
		{name: "a claim by ses-a", raises: true, writes: true, do: granted(softClaim("ses-a", "proc-a", 1))},
		{name: "20 heartbeats", do: func() error {
			for range 20 {
				r.heartbeat("ses-a", "proc-a")
				synctest.Sleep(10 * time.Second)
			}
			return nil
		}},
		{name: "reads", do: func() error {
			for range 5 {
				r.read()
			}
			restore = r.bucket.Cut()
			return nil
		}},
		{name: "a receipt", writes: true, handled: 43, do: func() error {
			return r.ops.receipt(r, clReceipt{"ses-a", "proc-a", clPair(5), clProject, 43})
		}},
		{name: "the holder's claim from its live-push context", do: granted(softClaim("ses-a", "proc-a", 1))},
		{name: "the holder's claim from another context", writes: true, do: granted(softClaim("ses-a", "proc-a", 2))},
		{name: "a hand-back mark", writes: true, do: func() error {
			_, err := r.release(laneRelease("ses-a", "", clPair(5)))
			return err
		}},
		{name: "an adapter cut", writes: true, do: func() error {
			_, err := r.cut(rolelease.CutRequest{Pair: clPair(5), Side: rolelease.SideRoleService, To: rolelease.SideListener, Barrier: rolelease.StreamPosition{StreamID: leaseStream, Sequence: 60}})
			return err
		}},
		{name: "the reap of the handed-back holder", raises: true, writes: true, do: func() error {
			synctest.Sleep(rolelease.LiveWindow)
			d, err := r.reap()
			if err == nil && d.Outcome != rolelease.ReapReaped {
				err = fmt.Errorf("answered %q", d.Outcome)
			}
			return err
		}},
		{name: "a claim by ses-b", raises: true, writes: true, do: granted(softClaim("ses-b", "proc-b", 3))},
		{name: "a release by ses-b", raises: true, writes: true, do: func() error {
			_, err := r.release(laneRelease("ses-b", "proc-b", clPair(7)))
			return err
		}},
		{name: "a hard claim by ses-c", raises: true, writes: true, do: granted(hardClaim("ses-c", "proc-c", 4))},
		{name: "a hard claim by ses-d over ses-c", raises: true, writes: true, do: granted(hardClaim("ses-d", "proc-d", 5))},
	}
	seen := []rolelease.Pair{}
	for _, s := range steps {
		before, ok := r.ops.epoch(r)
		if !ok {
			return fmt.Errorf("before %s the lease reads no epoch", s.name)
		}
		lease, revision, _ := r.current()
		evidence := evidenceOf(lease)
		if err := s.do(); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		after, _ := r.ops.epoch(r)
		want := before
		if s.raises {
			want.Count++
		}
		if after != want {
			return fmt.Errorf("%s changes the epoch from %+v to %+v; want %+v", s.name, before, after, want)
		}
		next, nextRevision, _ := r.current()
		if wrote := nextRevision != revision; wrote != s.writes {
			return fmt.Errorf("%s moved the lease revision from %d to %d; want a write: %t", s.name, revision, nextRevision, s.writes)
		}
		if s.handled != 0 {
			e := evidence[clProject]
			e.Handled = s.handled
			if e.Retention != nil && s.handled > e.Retention.Through {
				e.Retention = nil
			}
			evidence[clProject] = e
		}
		if got := evidenceOf(next); !reflect.DeepEqual(got, evidence) {
			return fmt.Errorf("%s changed the projects' evidence from %+v to %+v", s.name, evidence, got)
		}
		seen = append(seen, after)
	}
	r.bucket.Restore(restore)
	if err := copyToGeneration(r, clGen+1); err != nil {
		return err
	}
	d, err := r.claim(hardClaim("ses-e", "proc-e", 6))
	if err != nil {
		return err
	}
	if d.Answer == nil {
		return fmt.Errorf("the claim after the restore answers %q", d.Outcome)
	}
	for _, pair := range seen {
		if !pair.Less(d.Answer.Pair) {
			return fmt.Errorf("the claim after the restore under generation %d answers %+v, not above the earlier epoch %+v", clGen+1, d.Answer.Pair, pair)
		}
	}
	r.bucket.Recreate()
	empty, err := r.claim(hardClaim("ses-f", "proc-f", 7))
	if err != nil {
		return err
	}
	if empty.Outcome != rolelease.ClaimNoLease || empty.Answer != nil || empty.Write != nil {
		return fmt.Errorf("the claim on the recreated bucket answers %q %+v; want the no-lease directive and no epoch", empty.Outcome, empty.Answer)
	}
	if _, ok := r.ops.epoch(r); ok {
		return errors.New("the recreated bucket holds a lease after a claim")
	}
	return nil
}

// TestVacantRoleLeasePreservesPositionAndEpoch keeps the vacant Active lease that a release or a
// reap leaves, with its raised count and every project's evidence, while retained mail remains.
func TestVacantRoleLeasePreservesPositionAndEpoch(t *testing.T) {
	recRunRows(t, clReal(), []recRow[leaseOps]{
		{"release", releaseLeavesAVacantLeaseWithItsEvidence},
		{"reap", reapLeavesAVacantLeaseWithItsEvidence},
		{"settled-mail", vacantLeaseStaysAfterItsMailSettles},
	}, []recFault[leaseOps]{
		{"delete vacant state with retained mail", "release", clWith(func(o *leaseOps) { o.release = releaseDeletingTheLease })},
	})
}

func releaseDeletingTheLease(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
	d, err := clReal().release(r, read, req)
	if err == nil && d.Outcome == rolelease.ReleaseReleased {
		batch := rolelease.NewBatch(rolelease.LeaseBucket, d.Write.Kinds, rolelease.DeleteOp(read.Key, read.Entry.Revision))
		d.Write = &batch
	}
	return d, err
}

func evidenceLease(holder rolelease.Holder) rolelease.Lease {
	lease := withOwner(clHeld(holder, 4))
	a := lease.Active
	a.SideSeq = 2
	a.AdapterCut = &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: leaseStream, Sequence: 39}}
	a.LegacyConservative = true
	a.PendingBoundary = &rolelease.PendingBoundary{ID: keyHash32, Phase: rolelease.BoundaryGateClosed}
	a.PendingImport = &rolelease.ImportDescriptor{ActivationID: leaseNonce, Boundary: rolelease.StreamPosition{StreamID: leaseStream2, Sequence: 77}, ScanID: leaseScan}
	return lease
}

func vacatedLease(lease rolelease.Lease) rolelease.Lease {
	a := *lease.Active
	a.Holder = nil
	a.Pair.Count++
	a.Projects = map[string]rolelease.ProjectState{}
	for project, state := range lease.Active.Projects {
		state.UncertainThrough = max(state.UncertainThrough, state.ExposedThrough)
		state.Owner = nil
		a.Projects[project] = state
	}
	lease.Active = &a
	return lease
}

func storeRetainedMail(r *claimRig, from, through uint64) error {
	for seq := from; seq <= through; seq++ {
		_, sent, err := roleMail(clRole, clProject, fmt.Sprintf("pub-%d", seq))
		if err != nil {
			return err
		}
		if _, err := r.mailbox.Publish(context.Background(), sent); err != nil {
			return err
		}
	}
	return nil
}

func wantVacated(what string, r *claimRig, before rolelease.Lease) error {
	lease, _, ok := r.current()
	if !ok {
		return fmt.Errorf("%s left no lease: the vacant state with retained mail is gone", what)
	}
	if want := vacatedLease(before); !reflect.DeepEqual(lease, want) {
		return fmt.Errorf("%s left %+v; want %+v", what, lease.Active, want.Active)
	}
	return nil
}

func releaseLeavesAVacantLeaseWithItsEvidence(ops leaseOps) error {
	r := newClaimRig(ops)
	before := evidenceLease(clHolder("ses-a", "proc-a", 1, time.Now()))
	r.put(before)
	if err := storeRetainedMail(r, 1, 45); err != nil {
		return err
	}
	d, err := r.release(laneRelease("ses-a", "proc-a", clPair(4)))
	if err != nil {
		return err
	}
	if err := wantOutcome("the holder's release", d.Outcome, rolelease.ReleaseReleased); err != nil {
		return err
	}
	if err := wantVacated("the release", r, before); err != nil {
		return err
	}
	if stored := r.mailbox.Stored(); len(stored) != 45 {
		return fmt.Errorf("the release left %d stored copies; want the 45 retained", len(stored))
	}
	claimed, err := r.claim(softClaim("ses-b", "proc-b", 2))
	if err != nil {
		return err
	}
	if claimed.Answer == nil || claimed.Answer.Pair != clPair(6) || claimed.Answer.Projects[clProject] != (rolelease.ProjectBounds{Handled: 40, Floor: 35}) {
		return fmt.Errorf("the next claim answers %+v; want %+v with handled 40 and floor 35", claimed.Answer, clPair(6))
	}
	return nil
}

func reapLeavesAVacantLeaseWithItsEvidence(ops leaseOps) error {
	r := newClaimRig(ops)
	before := evidenceLease(clHolder("ses-a", "proc-a", 1, time.Now()))
	r.put(before)
	d, err := r.reap()
	if err != nil {
		return err
	}
	if err := wantOutcome("the reaper over a holder with no presence", d.Outcome, rolelease.ReapReaped); err != nil {
		return err
	}
	return wantVacated("the reap", r, before)
}

func vacantLeaseStaysAfterItsMailSettles(ops leaseOps) error {
	r := newClaimRig(ops)
	r.put(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4))
	if err := r.ops.receipt(r, clReceipt{"ses-a", "proc-a", clPair(4), clProject, 48}); err != nil {
		return err
	}
	if _, err := r.release(laneRelease("ses-a", "proc-a", clPair(4))); err != nil {
		return err
	}
	lease, _, ok := r.current()
	if !ok {
		return errors.New("the settled vacant lease is gone")
	}
	if err := wantPair("the release of a settled role", lease, clPair(5)); err != nil {
		return err
	}
	if _, err := r.claim(softClaim("ses-b", "proc-b", 2)); err != nil {
		return err
	}
	return wantPair("the claim of the settled vacant role", r.lease(), clPair(6))
}

type taken struct {
	outcome        string
	leaving, write *rolelease.Batch
	withheld       rolelease.Withheld
}

func claimTaken(d rolelease.ClaimDecision, err error) (taken, error) {
	return taken{string(d.Outcome), d.Leaving, d.Write, d.Withheld}, err
}

// takeWay is one way to take PROJ.reviewer from ses-a, whose process proc-a holds it at clPair(4) and has
// no presence.
type takeWay struct {
	name            string
	done, withholds string
	decide          func(r *claimRig, suspended rolelease.SuspendRead) (taken, error)
}

func takeWays() []takeWay {
	ctx := context.Background()
	claim := func(req rolelease.ClaimRequest, project rolelease.ProjectPrivacy) func(*claimRig, rolelease.SuspendRead) (taken, error) {
		return func(r *claimRig, suspended rolelease.SuspendRead) (taken, error) {
			return claimTaken(rolelease.DecideClaim(ctx, r.read(), req, r.presence, leasetest.NoMark("ses-a"), suspended, project, time.Now(), false))
		}
	}
	release := func(req rolelease.ReleaseRequest) func(*claimRig, rolelease.SuspendRead) (taken, error) {
		return func(r *claimRig, suspended rolelease.SuspendRead) (taken, error) {
			d, err := rolelease.DecideRelease(ctx, r.read(), req, r.presence, suspended)
			return taken{string(d.Outcome), d.Leaving, d.Write, d.Withheld}, err
		}
	}
	blind := softClaim("ses-a", "proc-a", 1)
	blind.Projects = []string{clOther}
	granted, released, unavailable := string(rolelease.ClaimGranted), string(rolelease.ReleaseReleased), string(rolelease.ClaimUnavailable)
	return []takeWay{
		{"another session's hard claim", granted, unavailable, claim(hardClaim("ses-b", "proc-b", 2), rolelease.ProjectUnread)},
		{"another session's soft claim", granted, unavailable, claim(softClaim("ses-b", "proc-b", 2), rolelease.ProjectUnread)},
		{"a claim that lost the project", string(rolelease.ClaimForbidden), unavailable, claim(blind, rolelease.ProjectPrivate)},
		{"a release", released, unavailable, release(laneRelease("ses-a", "proc-a", clPair(4)))},
		{"a forced release", released, unavailable, release(rolelease.ReleaseRequest{Session: "ses-a", Force: true})},
		{"a release of all", released, unavailable, func(r *claimRig, suspended rolelease.SuspendRead) (taken, error) {
			d, err := rolelease.DecideReleaseAll([]rolelease.LeaseRead{r.read()}, rolelease.ReleaseAllRequest{Session: "ses-a", ClientInstanceID: "proc-a"}, suspended)
			if err != nil || len(d.Releases) != 1 {
				return taken{}, fmt.Errorf("the release of all answers %+v, %v", d, err)
			}
			return taken{string(d.Releases[0].Outcome), d.Leaving, d.Releases[0].Write, d.Releases[0].Withheld}, nil
		}},
		{"a reap", string(rolelease.ReapReaped), string(rolelease.ReapWithheld), func(r *claimRig, suspended rolelease.SuspendRead) (taken, error) {
			d, err := rolelease.DecideReap(ctx, r.read(), r.presence, leasetest.NoMark("ses-a"), suspended, time.Now())
			return taken{string(d.Outcome), d.Leaving, d.Write, d.Withheld}, err
		}},
	}
}

type takeImpl struct {
	evidence func(rolelease.SuspendRead) rolelease.SuspendRead
	decided  func(rolelease.SuspendRead, taken) taken
}

func (i takeImpl) take(way takeWay, r *claimRig, suspended rolelease.SuspendRead) (taken, error) {
	t, err := way.decide(r, i.evidence(suspended))
	return i.decided(suspended, t), err
}

const clSuspendKey = "suspended.ses-a"

func clSuspended(role string, count uint64) rolelease.SuspendedRole {
	h := clHolder("ses-a", "proc-a", 1, time.Now())
	return rolelease.SuspendedRole{Role: role, ClientInstanceID: h.ClientInstanceID, Pair: clPair(count), ClaimedAt: time.Now(), LivePushContext: h.LivePushContext, Context: h.Context}
}

func clRecord(state rolelease.SuspendState, form rolelease.SuspendForm, last *rolelease.SuspendForm) []byte {
	record := rolelease.SuspendRecord{Session: "ses-a", State: state, Form: form, Last: last, MadeAt: time.Now()}
	if state == rolelease.SuspendLost {
		record.Vacated = []string{clRole}
	}
	value, err := rolelease.EncodeSuspendRecord(clSuspendKey, record)
	if err != nil {
		panic(err)
	}
	return value
}

func reRecorded(read rolelease.SuspendRead, change func(*rolelease.SuspendRecord)) rolelease.SuspendRead {
	record, err := rolelease.DecodeSuspendRecord(read.Record.Key, read.Record.Entry.Value)
	if err != nil {
		return read
	}
	change(&record)
	if value, err := rolelease.EncodeSuspendRecord(read.Record.Key, record); err == nil {
		read.Record.Entry.Value = value
	}
	return read
}

func reBatched(batch *rolelease.Batch, change func(*rolelease.SuspendRecord)) *rolelease.Batch {
	if batch == nil {
		return nil
	}
	changed := *batch
	changed.Ops = slices.Clone(batch.Ops)
	read := rolelease.SuspendRead{Record: rolelease.LeaseRead{Key: batch.Ops[0].Key, Entry: rolelease.Entry{Value: batch.Ops[0].Value}}}
	changed.Ops[0].Value = reRecorded(read, change).Record.Entry.Value
	return &changed
}

func eachTake(check func(way takeWay, r *claimRig) error) error {
	var errs []error
	for _, way := range takeWays() {
		r := newClaimRig(clReal())
		r.put(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4))
		if err := check(way, r); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", way.name, err))
		}
	}
	return errors.Join(errs...)
}

func (r *claimRig) record() rolelease.SuspendRecord {
	entry, _ := r.succession.Peek(clSuspendKey)
	record, err := rolelease.DecodeSuspendRecord(clSuspendKey, entry.Value)
	if err != nil {
		panic(err)
	}
	return record
}

func leavingIn(form *rolelease.SuspendForm) string {
	var roles []string
	for _, role := range form.Roles {
		roles = append(roles, fmt.Sprintf("%s:%t", role.Role, role.Leaving))
	}
	return strings.Join(roles, " ")
}

func wantWithheld(r *claimRig, way takeWay, t taken, err error, want rolelease.Withheld) error {
	if err != nil {
		return err
	}
	return s3Expect(t.outcome == way.withholds && t.withheld == want && t.leaving == nil && t.write == nil,
		"the take answers %q waiting for %q, marks %+v and writes %+v; want %q waiting for %q and no write", t.outcome, t.withheld, t.leaving, t.write, way.withholds, want)
}

func takeMarksBeforeItTakes(impl takeImpl) error {
	return eachTake(func(way takeWay, r *claimRig) error {
		before := suspendForm(5, clSuspended("PROJ.author", 9), clSuspended(clRole, 4))
		revision := r.succession.Put(clSuspendKey, clRecord(rolelease.SuspendComplete, before, nil))
		t, err := impl.take(way, r, readSuspended(r.succession, "ses-a"))
		if err != nil {
			return err
		}
		if t.outcome != way.done || t.write == nil || t.leaving == nil {
			return fmt.Errorf("the take answers %q, marks %+v and writes %+v; want %q with both", t.outcome, t.leaving, t.write, way.done)
		}
		if t.leaving.Bucket != rolelease.SuccessionBucket || !slices.Equal(t.leaving.Kinds, []rolelease.WriteKind{rolelease.WriteSuspendLeaving}) || t.leaving.Ops[0].Revision != revision || len(t.leaving.Ops) != 1 {
			return fmt.Errorf("the mark is %+v, want one update of the record at revision %d", t.leaving, revision)
		}
		if err := applyBatch(r, t.leaving); err != nil {
			return err
		}
		record := r.record()
		before.Roles[1].Leaving = true
		if got := leavingIn(&record.Form); record.State != rolelease.SuspendComplete || got != leavingIn(&before) || record.Last != nil {
			return fmt.Errorf("the marked record is %s and says %q, want complete and %q", record.State, got, leavingIn(&before))
		}
		if err := wantHolder("the mark alone", r.lease(), "ses-a", "proc-a"); err != nil {
			return err
		}
		return applyBatch(r, t.write)
	})
}

func takeMarksBothForms(impl takeImpl) error {
	return eachTake(func(way takeWay, r *claimRig) error {
		last := suspendForm(5, clSuspended(clRole, 2))
		r.succession.Put(clSuspendKey, clRecord(rolelease.SuspendIncomplete, suspendForm(5, clSuspended(clRole, 4)), &last))
		t, err := impl.take(way, r, readSuspended(r.succession, "ses-a"))
		if err != nil || t.leaving == nil {
			return fmt.Errorf("the take answers %q waiting for %q, and marks nothing: %v", t.outcome, t.withheld, err)
		}
		if err := applyBatch(r, t.leaving); err != nil {
			return err
		}
		record := r.record()
		return s3Expect(record.Form.Roles[0].Leaving && record.Last.Roles[0].Leaving && record.Last.Roles[0].Pair == clPair(2),
			"the record says %q, and its last complete form %q", leavingIn(&record.Form), leavingIn(record.Last))
	})
}

func takeNeedsTheRecordRead(impl takeImpl) error {
	reads := map[string]rolelease.LeaseRead{
		"an unconfirmed absence":   {Key: clSuspendKey},
		"an unreadable subject":    {Key: clSuspendKey, Unreadable: true},
		"a value of no record":     {Key: clSuspendKey, Found: true, Entry: rolelease.Entry{Key: clSuspendKey, Value: []byte(`{}`), Revision: 3}},
		"another session's read":   {Key: "suspended.ses-c", Absent: true},
		"a read that names no key": {},
	}
	return eachTake(func(way takeWay, r *claimRig) error {
		var errs []error
		for name, read := range reads {
			t, err := impl.take(way, r, rolelease.SuspendRead{Record: read})
			if err := wantWithheld(r, way, t, err, rolelease.WithheldSuspendRecord); err != nil {
				errs = append(errs, fmt.Errorf("on %s: %w", name, err))
			}
		}
		return errors.Join(errs...)
	})
}

func takeWithNothingToMark(impl takeImpl) error {
	leaving := clSuspended(clRole, 4)
	leaving.Leaving = true
	return eachTake(func(way takeWay, r *claimRig) error {
		var errs []error
		for name, value := range map[string][]byte{
			"no record": nil, "a record that does not name the role": clRecord(rolelease.SuspendComplete, suspendForm(5, clSuspended("PROJ.author", 9)), nil),
			"a record that already says so": clRecord(rolelease.SuspendComplete, suspendForm(5, leaving), nil),
		} {
			if value != nil {
				r.succession.Put(clSuspendKey, value)
			} else {
				r.succession.Recreate()
			}
			t, err := impl.take(way, r, readSuspended(r.succession, "ses-a"))
			errs = append(errs, err, s3Expect(t.outcome == way.done && t.leaving == nil && t.write != nil, "with %s the take answers %q, marks %+v and writes %+v", name, t.outcome, t.leaving, t.write))
		}
		return errors.Join(errs...)
	})
}

func takeComparesThePairs(count uint64, want rolelease.Withheld) func(takeImpl) error {
	return func(impl takeImpl) error {
		return eachTake(func(way takeWay, r *claimRig) error {
			r.succession.Put(clSuspendKey, clRecord(rolelease.SuspendComplete, suspendForm(5, clSuspended(clRole, count)), nil))
			t, err := impl.take(way, r, readSuspended(r.succession, "ses-a"))
			return wantWithheld(r, way, t, err, want)
		})
	}
}

func takeMarksALostRecordAsItStands(impl takeImpl) error {
	return eachTake(func(way takeWay, r *claimRig) error {
		r.succession.Put(clSuspendKey, clRecord(rolelease.SuspendLost, suspendForm(5, clSuspended(clRole, 3)), nil))
		t, err := impl.take(way, r, readSuspended(r.succession, "ses-a"))
		if err != nil || t.outcome != way.done || t.leaving == nil || t.write == nil {
			return fmt.Errorf("the take answers %q waiting for %q and marks %+v, %v", t.outcome, t.withheld, t.leaving, err)
		}
		if err := applyBatch(r, t.leaving); err != nil {
			return err
		}
		record := r.record()
		return s3Expect(record.State == rolelease.SuspendLost && record.Form.Roles[0].Leaving && record.Form.Roles[0].Pair == clPair(3) && slices.Equal(record.Vacated, []string{clRole}),
			"the take leaves the record %s of %+v with the vacated roles %v; want it lost, its entry marked at the older pair", record.State, record.Form.Roles, record.Vacated)
	})
}

func takeRestsOnTheRecordItRead(impl takeImpl) error {
	return eachTake(func(way takeWay, r *claimRig) error {
		value := clRecord(rolelease.SuspendComplete, suspendForm(5, clSuspended(clRole, 4)), nil)
		r.succession.Put(clSuspendKey, value)
		t, err := impl.take(way, r, readSuspended(r.succession, "ses-a"))
		if err != nil || t.leaving == nil {
			return fmt.Errorf("the take answers %q and marks nothing: %v", t.outcome, err)
		}
		r.succession.Put(clSuspendKey, value)
		if err := applyBatch(r, t.leaving); !errors.Is(err, rolelease.ErrConditionFailed) {
			return fmt.Errorf("the mark on a record written since the read answers %v, want the condition to fail", err)
		}
		return nil
	})
}

func ownProcessTakesWithNoMark(impl takeImpl) error {
	r := newClaimRig(clReal())
	r.put(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4))
	own := takeWay{decide: func(r *claimRig, suspended rolelease.SuspendRead) (taken, error) {
		return claimTaken(rolelease.DecideClaim(context.Background(), r.read(), hardClaim("ses-a", "proc-b", 2), r.presence, rolelease.MarkEvidence{}, suspended, rolelease.ProjectUnread, time.Now(), false))
	}}
	r.succession.Put(clSuspendKey, clRecord(rolelease.SuspendComplete, suspendForm(5, clSuspended(clRole, 4)), nil))
	for _, suspended := range []rolelease.SuspendRead{readSuspended(r.succession, "ses-a"), {}} {
		t, err := impl.take(own, r, suspended)
		if err != nil || t.outcome != string(rolelease.ClaimGranted) || t.leaving != nil || t.write == nil {
			return fmt.Errorf("the session's new process answers %q waiting for %q and marks %+v, %v", t.outcome, t.withheld, t.leaving, err)
		}
	}
	return nil
}

func releaseOfAllMarksOnce(impl takeImpl) error {
	r := newClaimRig(clReal())
	const author = "PROJ.author"
	var reads []rolelease.LeaseRead
	for _, role := range []string{clRole, author} {
		lease := clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4)
		lease.Role = role
		if role == author {
			lease.Active.Projects = map[string]rolelease.ProjectState{}
		}
		r.put(lease)
		r.key = "lease.7." + role
		reads = append(reads, r.read())
	}
	r.succession.Put(clSuspendKey, clRecord(rolelease.SuspendComplete, suspendForm(5, clSuspended(author, 4), clSuspended("PROJ.other", 4), clSuspended(clRole, 4)), nil))
	t, err := impl.take(takeWay{decide: func(r *claimRig, suspended rolelease.SuspendRead) (taken, error) {
		d, err := rolelease.DecideReleaseAll(reads, rolelease.ReleaseAllRequest{Session: "ses-a", Force: true}, suspended)
		for _, release := range d.Releases {
			if release.Outcome != rolelease.ReleaseReleased || release.Write == nil || release.Leaving != nil {
				return taken{}, fmt.Errorf("one release answers %+v", release)
			}
		}
		return taken{leaving: d.Leaving}, err
	}}, r, readSuspended(r.succession, "ses-a"))
	if err != nil || t.leaving == nil {
		return fmt.Errorf("the release of all marks %+v, %v", t.leaving, err)
	}
	if err := applyBatch(r, t.leaving); err != nil {
		return err
	}
	record := r.record()
	return s3Expect(leavingIn(&record.Form) == "PROJ.author:true PROJ.other:false PROJ.reviewer:true", "the record says %q", leavingIn(&record.Form))
}

// TestATakeMarksTheSuspendRecordFirst takes a role from a session in each way that there is, and reads what
// the take does with the session's suspend record.
func TestATakeMarksTheSuspendRecordFirst(t *testing.T) {
	same := func(read rolelease.SuspendRead) rolelease.SuspendRead { return read }
	asIs := func(_ rolelease.SuspendRead, t taken) taken { return t }
	marking := func(change func(*rolelease.Batch) *rolelease.Batch) takeImpl {
		return takeImpl{same, func(_ rolelease.SuspendRead, t taken) taken {
			t.leaving = change(t.leaving)
			return t
		}}
	}
	unmark := func(role string) func(*rolelease.SuspendForm) {
		return func(form *rolelease.SuspendForm) {
			for n := range form.Roles {
				form.Roles[n].Leaving = form.Roles[n].Leaving && form.Roles[n].Role != role
			}
		}
	}
	anyPair := takeImpl{func(read rolelease.SuspendRead) rolelease.SuspendRead {
		return reRecorded(read, func(r *rolelease.SuspendRecord) {
			for n := range r.Form.Roles {
				r.Form.Roles[n].Pair = clPair(4)
			}
		})
	}, asIs}
	recRunRows(t, takeImpl{same, asIs}, []recRow[takeImpl]{
		{"marks-before-it-takes", takeMarksBeforeItTakes},
		{"marks-both-forms", takeMarksBothForms},
		{"unread-record", takeNeedsTheRecordRead},
		{"nothing-to-mark", takeWithNothingToMark},
		{"lease-above-the-record", takeComparesThePairs(3, rolelease.WithheldSuspendRemake)},
		{"record-above-the-lease", takeComparesThePairs(5, rolelease.WithheldLeaseBehind)},
		{"lost-record", takeMarksALostRecordAsItStands},
		{"record-written-since", takeRestsOnTheRecordItRead},
		{"own-new-process", ownProcessTakesWithNoMark},
		{"release-of-all", releaseOfAllMarksOnce},
	}, []recFault[takeImpl]{
		{"take-commits-before-leaving", "marks-before-it-takes", marking(func(*rolelease.Batch) *rolelease.Batch { return nil })},
		{"take-removes-role-in-place-of-leaving", "marks-before-it-takes", marking(func(b *rolelease.Batch) *rolelease.Batch {
			return reBatched(b, func(r *rolelease.SuspendRecord) {
				r.Form.Roles = slices.DeleteFunc(r.Form.Roles, func(role rolelease.SuspendedRole) bool { return role.Leaving })
			})
		})},
		{"mark-the-newer-form-alone", "marks-both-forms", marking(func(b *rolelease.Batch) *rolelease.Batch {
			return reBatched(b, func(r *rolelease.SuspendRecord) { unmark(clRole)(r.Last) })
		})},
		{"mark-the-last-complete-form-alone", "marks-both-forms", marking(func(b *rolelease.Batch) *rolelease.Batch {
			return reBatched(b, func(r *rolelease.SuspendRecord) { unmark(clRole)(&r.Form) })
		})},
		{"unread-record-as-absent", "unread-record", takeImpl{func(read rolelease.SuspendRead) rolelease.SuspendRead {
			read.Record = rolelease.LeaseRead{Key: clSuspendKey, Absent: true}
			return read
		}, asIs}},
		{"wait-for-a-record-that-is-absent", "nothing-to-mark", takeImpl{func(read rolelease.SuspendRead) rolelease.SuspendRead {
			read.Record.Absent = false
			return read
		}, asIs}},
		{"leaving-ignores-pair", "lease-above-the-record", anyPair},
		{"leaving-ignores-pair", "record-above-the-lease", anyPair},
		{"make-a-lost-record-again", "lost-record", takeImpl{func(read rolelease.SuspendRead) rolelease.SuspendRead {
			return reRecorded(read, func(r *rolelease.SuspendRecord) { r.State, r.Vacated = rolelease.SuspendComplete, nil })
		}, asIs}},
		{"forget-the-vacated-role-at-a-take", "lost-record", marking(func(b *rolelease.Batch) *rolelease.Batch {
			return reBatched(b, func(r *rolelease.SuspendRecord) { r.Vacated = []string{"PROJ.author"} })
		})},
		{"mark-at-any-revision", "record-written-since", marking(func(b *rolelease.Batch) *rolelease.Batch {
			put := *b
			put.Ops = []rolelease.KeyOp{rolelease.PutOp(b.Ops[0].Key, b.Ops[0].Value)}
			return &put
		})},
		{"mark-the-session's-own-new-process", "own-new-process", takeImpl{same, func(read rolelease.SuspendRead, t taken) taken {
			if !read.Record.Found && !read.Record.Absent {
				t.outcome, t.write = string(rolelease.ClaimUnavailable), nil
			}
			return t
		}}},
		{"mark-one-role-of-a-release-of-all", "release-of-all", marking(func(b *rolelease.Batch) *rolelease.Batch {
			return reBatched(b, func(r *rolelease.SuspendRecord) { unmark("PROJ.author")(&r.Form) })
		})},
	})
}

type owedImpl struct {
	claim func(*claimRig, rolelease.LeaseRead, rolelease.ClaimRequest) (rolelease.ClaimDecision, error)
	other func(*claimRig, taken) taken
}

func sixteenTakes(impl owedImpl) (*claimRig, error) {
	r := newClaimRig(clReal())
	r.put(clHeld(clHolder("ses-00", "proc", 1, time.Now()), 0+1))
	for n := 1; n <= 16; n++ {
		time.Sleep(time.Second)
		if err := r.takeOwing(impl, n, n); err != nil {
			return nil, fmt.Errorf("take %d: %w", n, err)
		}
	}
	return r, nil
}

// takeOwing takes the role for session n from session n-1, and checks that the lease then owes notes links,
// the last of them this take's.
func (r *claimRig) takeOwing(impl owedImpl, n, notes int) error {
	session, former := fmt.Sprintf("ses-%02d", n), fmt.Sprintf("ses-%02d", n-1)
	d, err := impl.claim(r, r.read(), hardClaim(session, "proc", n))
	if err != nil || d.Outcome != rolelease.ClaimGranted || d.Withheld != "" {
		return fmt.Errorf("the claim of %s answers %q waiting for %q, %v", session, d.Outcome, d.Withheld, err)
	}
	if err := errors.Join(applyBatch(r, d.Leaving), applyBatch(r, d.Write)); err != nil {
		return err
	}
	owed := r.lease().Active.OwedLinks
	want := rolelease.OwedLink{Successor: session, Predecessor: former, ClaimedAt: r.lease().Active.Holder.ClaimedAt}
	return s3Expect(len(owed) == notes && owed[len(owed)-1].Successor == want.Successor && owed[len(owed)-1].Predecessor == want.Predecessor && time.Time(owed[len(owed)-1].ClaimedAt).Equal(time.Time(want.ClaimedAt)),
		"the lease owes %+v, want %d links and the last %+v", owed, notes, want)
}

func seventeenthTakeWaitsForTheLinks(impl owedImpl) error {
	r, err := sixteenTakes(impl)
	if err != nil {
		return err
	}
	h := r.lease().Active.Holder
	record, err := rolelease.EncodeSuspendRecord("suspended.ses-16", rolelease.SuspendRecord{Session: "ses-16", State: rolelease.SuspendComplete, MadeAt: time.Now(), Form: suspendForm(5, rolelease.SuspendedRole{
		Role: clRole, ClientInstanceID: h.ClientInstanceID, Pair: r.lease().Active.Pair, ClaimedAt: time.Time(h.ClaimedAt), LivePushContext: h.LivePushContext, Context: h.Context,
	})})
	if err != nil {
		return err
	}
	r.succession.Put("suspended.ses-16", record)
	full, before := r.lease(), r.bucket.LastSequence()
	d, err := impl.claim(r, r.read(), hardClaim("ses-17", "proc", 17))
	switch {
	case err != nil:
		return err
	case d.Outcome != rolelease.ClaimUnavailable || d.Withheld != rolelease.WithheldOwedLinks:
		return fmt.Errorf("the 17th take answers %q waiting for %q, want unavailable for the owed links", d.Outcome, d.Withheld)
	case d.Leaving != nil || d.Write != nil || r.bucket.LastSequence() != before:
		return fmt.Errorf("the 17th take marks %+v and writes %+v, want neither", d.Leaving, d.Write)
	case d.Lease == nil || d.Lease.Role != clRole || !reflect.DeepEqual(*d.Lease, full):
		return fmt.Errorf("the 17th take answers with the lease %+v, want the full one of %s", d.Lease, clRole)
	}
	if busy, err := impl.claim(r, rolelease.LeaseRead{Key: r.key}, hardClaim("ses-17", "proc", 17)); err != nil || busy.Outcome != rolelease.ClaimUnavailable || busy.Withheld != "" {
		return fmt.Errorf("an ordinary busy answer is %q waiting for %q, %v; want no cause", busy.Outcome, busy.Withheld, err)
	}
	full.Active.OwedLinks = nil
	r.put(full)
	return r.takeOwing(impl, 17, 1)
}

func onlyATakeMeetsTheBound(impl owedImpl) error {
	var errs []error
	for _, way := range append(takeWays()[2:], takeWay{name: "the session's new process", done: string(rolelease.ClaimGranted), decide: func(r *claimRig, suspended rolelease.SuspendRead) (taken, error) {
		return claimTaken(rolelease.DecideClaim(context.Background(), r.read(), hardClaim("ses-a", "proc-b", 2), r.presence, rolelease.MarkEvidence{}, suspended, rolelease.ProjectUnread, time.Now(), false))
	}}) {
		r := newClaimRig(clReal())
		lease := clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4)
		for n := range rolelease.MaxOwedLinks {
			lease.Active.OwedLinks = append(lease.Active.OwedLinks, rolelease.OwedLink{Successor: "ses-a", Predecessor: fmt.Sprintf("ses-%02d", n), ClaimedAt: rolelease.RecordTime(time.Now())})
		}
		r.put(lease)
		notes := r.lease().Active.OwedLinks
		t, err := way.decide(r, noSuspendRecord(r.read()))
		t = impl.other(r, t)
		if err != nil || t.outcome != way.done || t.write == nil {
			errs = append(errs, fmt.Errorf("%s on a full lease answers %q waiting for %q, %v; want %q", way.name, t.outcome, t.withheld, err, way.done))
			continue
		}
		if err := applyBatch(r, t.write); err != nil || !reflect.DeepEqual(r.lease().Active.OwedLinks, notes) {
			errs = append(errs, fmt.Errorf("%s leaves the notes %+v, %v; want %+v", way.name, r.lease().Active.OwedLinks, err, notes))
		}
	}
	return errors.Join(errs...)
}

// TestAClaimOwesAtMost16Links takes a role 16 times while no succession link can be written: the 17th take
// leaves no trace and says what it waits for, and the next one after the links came through goes on.
func TestAClaimOwesAtMost16Links(t *testing.T) {
	real := owedImpl{claim: clReal().claim, other: func(_ *claimRig, t taken) taken { return t }}
	claiming := func(change func(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error)) owedImpl {
		return owedImpl{claim: change, other: real.other}
	}
	withNotes := func(read rolelease.LeaseRead, notes func([]rolelease.OwedLink) []rolelease.OwedLink) rolelease.LeaseRead {
		if !read.Found {
			return read
		}
		return rewriteRead(read, func(l *rolelease.Lease) {
			if l.Active.OwedLinks = notes(l.Active.OwedLinks); len(l.Active.OwedLinks) == 0 {
				l.Active.OwedLinks = nil
			}
		})
	}
	recRunRows(t, real, []recRow[owedImpl]{
		{"the-17th-waits-for-the-links", seventeenthTakeWaitsForTheLinks},
		{"no-other-change-meets-the-bound", onlyATakeMeetsTheBound},
	}, []recFault[owedImpl]{
		{"mark-before-the-bound", "the-17th-waits-for-the-links", claiming(func(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			d, err := real.claim(r, read, req)
			if d.Withheld == rolelease.WithheldOwedLinks {
				marked, _ := real.claim(r, withNotes(read, func([]rolelease.OwedLink) []rolelease.OwedLink { return nil }), req)
				d.Leaving = marked.Leaving
			}
			return d, err
		})},
		{"drop-the-oldest-note", "the-17th-waits-for-the-links", claiming(func(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			return real.claim(r, withNotes(read, func(owed []rolelease.OwedLink) []rolelease.OwedLink {
				if len(owed) == rolelease.MaxOwedLinks {
					return owed[1:]
				}
				return owed
			}), req)
		})},
		{"answer-as-an-ordinary-busy-one", "the-17th-waits-for-the-links", claiming(func(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			d, err := real.claim(r, read, req)
			d.Withheld = ""
			return d, err
		})},
		{"take-with-no-note", "the-17th-waits-for-the-links", claiming(func(r *claimRig, read rolelease.LeaseRead, req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
			d, err := real.claim(r, read, req)
			if d.Write != nil {
				d.Lease.Active.OwedLinks = nil
				d.Write.Ops[0].Value, _ = rolelease.EncodeLease(*d.Lease)
			}
			return d, err
		})},
		{"hold-every-change-to-the-bound", "no-other-change-meets-the-bound", owedImpl{claim: real.claim, other: func(r *claimRig, t taken) taken {
			if r.lease().Active.RoomForOwedLink() != nil {
				return taken{outcome: string(rolelease.ClaimUnavailable), withheld: rolelease.WithheldOwedLinks}
			}
			return t
		}}},
	})
}

type contextClaim struct {
	read      rolelease.LeaseRead
	req       rolelease.ClaimRequest
	suspended rolelease.SuspendRead
	project   rolelease.ProjectPrivacy
}

type contextImpl func(contextClaim) (rolelease.ClaimDecision, error)

func decideContextClaim(c contextClaim) (rolelease.ClaimDecision, error) {
	return rolelease.DecideClaim(context.Background(), c.read, c.req, leasetest.NewPresence(), leasetest.NoMark("ses-a"), c.suspended, c.project, time.Now(), true)
}

// blindClaim is a claim of ses-a from its context n, which does not see the role's private project.
func blindClaim(instance string, n int) contextClaim {
	r := newClaimRig(clReal())
	r.put(clHeld(clHolder("ses-a", "proc-a", 1, time.Now()), 4))
	req := softClaim("ses-a", instance, n)
	req.Projects = []string{clOther}
	return contextClaim{read: r.read(), req: req, suspended: noSuspendRecord(r.read()), project: rolelease.ProjectPrivate}
}

func readOnly(req rolelease.ClaimRequest) rolelease.ClaimRequest {
	id, scope, err := rolelease.NewHolderScope(req.Session, "named", true, req.Scope.Projects)
	if err != nil {
		panic(err)
	}
	req.Context, req.Scope = id, scope
	return req
}

func wantRefused(what string, d rolelease.ClaimDecision, err error, outcome rolelease.ClaimOutcome, withheld rolelease.Withheld) error {
	return errors.Join(err, s3Expect(d.Outcome == outcome && d.Withheld == withheld && d.Write == nil && d.Leaving == nil && d.Answer == nil,
		"%s answers %q waiting for %q and writes %+v; want %q waiting for %q and no write", what, d.Outcome, d.Withheld, d.Write, outcome, withheld))
}

func wantReleased(what string, d rolelease.ClaimDecision, err error) error {
	if err != nil || d.Outcome != rolelease.ClaimForbidden || d.Write == nil || d.Answer != nil {
		return fmt.Errorf("%s answers %q and writes %+v, %v; want a refusal that releases", what, d.Outcome, d.Write, err)
	}
	lease, err := rolelease.DecodeLease(leaseKey, d.Write.Ops[0].Value)
	if err != nil {
		return err
	}
	return errors.Join(wantHolder(what, lease, "", ""), wantPair(what, lease, clPair(5)),
		s3Expect(slices.Equal(d.Write.Kinds, []rolelease.WriteKind{rolelease.WriteRelease}) && reflect.DeepEqual(*d.Lease, lease), "%s writes %v and names %+v", what, d.Write.Kinds, d.Lease))
}

func readOnlyContextIsRefused(claim contextImpl) error {
	var errs []error
	own, lost, other, vacant, first := blindClaim("proc-a", 1), blindClaim("proc-a", 1), blindClaim("proc-a", 1), blindClaim("proc-a", 1), blindClaim("proc-a", 1)
	own.req = readOnly(softClaim("ses-a", "proc-a", 1))
	lost.req = readOnly(lost.req)
	lost.req.Replaces = clContext("ses-a", 1)
	other.req = readOnly(hardClaim("ses-b", "proc-b", 2))
	vacant.req = readOnly(softClaim("ses-b", "proc-b", 2))
	vacant.read = rewriteRead(vacant.read, func(l *rolelease.Lease) { l.Active.Holder = nil })
	first.req, first.read = vacant.req, rolelease.LeaseRead{Key: leaseKey, Absent: true}
	for name, c := range map[string]contextClaim{
		"the holder's own": own, "the holder's own, replacing the recorded one and without the project": lost,
		"another session's": other, "one of a vacant role": vacant, "one of a role with no lease": first,
	} {
		d, err := claim(c)
		errs = append(errs, wantRefused(name, d, err, rolelease.ClaimForbidden, ""))
	}
	return errors.Join(errs...)
}

func recordedContextReleases(claim contextImpl) error {
	c := blindClaim("proc-a", 1)
	d, err := claim(c)
	return wantReleased("a repeated claim from the recorded context", d, err)
}

func replacingContextReleases(claim contextImpl) error {
	var errs []error
	for _, instance := range []string{"proc-a", "proc-b"} {
		c := blindClaim(instance, 2)
		c.req.Replaces = clContext("ses-a", 1)
		d, err := claim(c)
		errs = append(errs, wantReleased("a claim of "+instance+" that replaces the recorded context", d, err))
	}
	return errors.Join(errs...)
}

func narrowerContextChangesNothing(claim contextImpl) error {
	var errs []error
	beside, elsewhere, unknown := blindClaim("proc-a", 2), blindClaim("proc-a", 2), blindClaim("proc-a", 2)
	elsewhere.req.Replaces = clContext("ses-a", 3)
	unknown.read = rewriteRead(unknown.read, func(l *rolelease.Lease) {
		l.Active.Holder.LivePushContext, l.Active.Holder.Context = rolelease.UnknownContext, nil
	})
	unknown.req.Replaces = clContext("ses-a", 1)
	for name, c := range map[string]contextClaim{"one beside the recorded one": beside, "one that replaces another": elsewhere, "one beside a context that nobody recorded": unknown} {
		d, err := claim(c)
		errs = append(errs, wantRefused(name, d, err, rolelease.ClaimForbidden, ""))
	}
	sees := blindClaim("proc-a", 2)
	sees.req = softClaim("ses-a", "proc-a", 2)
	d, err := claim(sees)
	if err != nil || d.Outcome != rolelease.ClaimGranted || !reflect.DeepEqual(*d.Lease.Active.Holder.Context, sees.req.Scope) || d.Lease.Active.Pair != clPair(4) {
		errs = append(errs, fmt.Errorf("a claim from another context that sees the project answers %q with %+v, %v", d.Outcome, d.Lease, err))
	}
	return errors.Join(errs...)
}

func unreadProjectChangesNothing(claim contextImpl) error {
	c := blindClaim("proc-a", 1)
	c.project = rolelease.ProjectUnread
	d, err := claim(c)
	return wantRefused("a claim while nobody can say whether the project is private", d, err, rolelease.ClaimUnavailable, rolelease.WithheldRoleProject)
}

func publicProjectReleasesNothing(claim contextImpl) error {
	c := blindClaim("proc-a", 1)
	c.project = rolelease.ProjectPublic
	d, err := claim(c)
	return wantRefused("a claim from a context that does not see a public project", d, err, rolelease.ClaimForbidden, "")
}

func anotherSessionReleasesNothing(claim contextImpl) error {
	c := blindClaim("proc-a", 1)
	c.req = hardClaim("ses-b", "proc-b", 2)
	c.req.Projects, c.req.Replaces = []string{clOther}, clContext("ses-a", 1)
	d, err := claim(c)
	return wantRefused("another session's claim that names the holder's context", d, err, rolelease.ClaimForbidden, "")
}

func listedProjectNeedsNoPrivacy(claim contextImpl) error {
	var errs []error
	sees := func(req rolelease.ClaimRequest) contextClaim {
		c := blindClaim("proc-a", 1)
		c.req, c.project = req, rolelease.ProjectUnread
		return c
	}
	vacant := sees(softClaim("ses-b", "proc-b", 2))
	vacant.read = rewriteRead(vacant.read, func(l *rolelease.Lease) { l.Active.Holder = nil })
	for name, c := range map[string]contextClaim{
		"the holder's repeated claim": sees(softClaim("ses-a", "proc-a", 1)), "the holder's claim from another context": sees(softClaim("ses-a", "proc-a", 2)),
		"another session's claim": sees(hardClaim("ses-b", "proc-b", 2)), "the claim of a vacant role": vacant,
	} {
		d, err := claim(c)
		errs = append(errs, err, s3Expect(d.Outcome == rolelease.ClaimGranted && d.Withheld == "", "%s, whose context lists the project, answers %q waiting for %q while nobody read whether it is private", name, d.Outcome, d.Withheld))
	}
	return errors.Join(errs...)
}

// TestAClaimFromAContextThatLostTheProject claims a role from contexts of the holder's session that do not
// see the role's project, and from read-only ones.
func TestAClaimFromAContextThatLostTheProject(t *testing.T) {
	real := contextImpl(decideContextClaim)
	changed := func(change func(*contextClaim)) contextImpl {
		return func(c contextClaim) (rolelease.ClaimDecision, error) {
			change(&c)
			return real(c)
		}
	}
	keep := contextImpl(func(c contextClaim) (rolelease.ClaimDecision, error) {
		d, err := real(c)
		if d.Outcome == rolelease.ClaimForbidden {
			d.Write, d.Leaving = nil, nil
		}
		return d, err
	})
	asPrivate := changed(func(c *contextClaim) { c.project = rolelease.ProjectPrivate })
	asRecorded := changed(func(c *contextClaim) {
		if record, err := c.read.Record(); err == nil && record.Lease.Active != nil && c.req.Session == "ses-a" {
			c.req.Replaces = record.Lease.Active.Holder.LivePushContext
		}
	})
	recRunRows(t, real, []recRow[contextImpl]{
		{"read-only", readOnlyContextIsRefused},
		{"recorded-context", recordedContextReleases},
		{"replacing-context", replacingContextReleases},
		{"narrower-context", narrowerContextChangesNothing},
		{"listed-project", listedProjectNeedsNoPrivacy},
		{"unread-project", unreadProjectChangesNothing},
		{"public-project", publicProjectReleasesNothing},
		{"another-session", anotherSessionReleasesNothing},
	}, []recFault[contextImpl]{
		{"take-a-read-only-context", "read-only", changed(func(c *contextClaim) {
			id, scope, _ := rolelease.NewHolderScope(c.req.Session, "named", false, c.req.Scope.Projects)
			c.req.Context, c.req.Scope = id, scope
		})},
		{"refuse-and-keep-the-role", "recorded-context", keep},
		{"answer-the-repeat-before-the-project", "recorded-context", func(c contextClaim) (rolelease.ClaimDecision, error) {
			if record, err := c.read.Record(); err == nil && record.Lease.Active.Holder.LivePushContext == c.req.Context {
				answer := rolelease.AnswerClaim(record.Lease, c.req.Projects)
				return rolelease.ClaimDecision{Outcome: rolelease.ClaimGranted, Lease: &record.Lease, Answer: &answer}, nil
			}
			return real(c)
		}},
		{"release-for-the-recorded-context-alone", "replacing-context", changed(func(c *contextClaim) { c.req.Replaces = "" })},
		{"release-for-any-context", "narrower-context", asRecorded},
		{"ask-for-a-project-that-the-context-lists", "listed-project", func(c contextClaim) (rolelease.ClaimDecision, error) {
			if c.project == rolelease.ProjectUnread {
				return rolelease.ClaimDecision{Outcome: rolelease.ClaimUnavailable, Withheld: rolelease.WithheldRoleProject}, nil
			}
			return real(c)
		}},
		{"unread-project-as-private", "unread-project", asPrivate},
		{"unread-project-as-public", "unread-project", changed(func(c *contextClaim) { c.project = rolelease.ProjectPublic })},
		{"release-for-a-public-project", "public-project", asPrivate},
		{"release-for-another-session", "another-session", changed(func(c *contextClaim) {
			c.req.Session = "ses-a"
			c.req = claimIn(c.req, 2)
		})},
	})
}
