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
	releaseAll func(r *claimRig, reads []rolelease.LeaseRead, req rolelease.ReleaseAllRequest) ([]rolelease.ReleaseDecision, error)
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
			return rolelease.DecideClaim(context.Background(), read, req, r.ops.presence(r), leasetest.NoMarkOf(read), time.Now(), r.firstUseMoves)
		},
		release: func(r *claimRig, read rolelease.LeaseRead, req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
			return rolelease.DecideRelease(context.Background(), read, req, r.ops.presence(r))
		},
		releaseAll: func(r *claimRig, reads []rolelease.LeaseRead, req rolelease.ReleaseAllRequest) ([]rolelease.ReleaseDecision, error) {
			return rolelease.DecideReleaseAll(reads, req)
		},
		reap: func(r *claimRig, read rolelease.LeaseRead) (rolelease.ReapDecision, error) {
			return rolelease.DecideReap(context.Background(), read, r.ops.presence(r), leasetest.NoMarkOf(read), time.Now())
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
	presence      *leasetest.Presence
	mailbox       *leasetest.Mailbox
	executor      *leasetest.Executor
	key           string
	firstUseMoves bool
	interests     map[string][]string
	processes     map[string][]string
}

func newClaimRig(ops leaseOps) *claimRig {
	journal := leasetest.NewJournal()
	return &claimRig{
		ops: ops, journal: journal, key: leaseKey,
		bucket:    leasetest.NewBucket(rolelease.LeaseBucket, journal),
		presence:  leasetest.NewPresence(),
		mailbox:   leasetest.NewMailbox("ENVOY_MAILBOXES", leaseStream, journal),
		executor:  leasetest.NewExecutor(journal),
		interests: map[string][]string{},
		processes: map[string][]string{},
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
	_, err := r.bucket.Apply(context.Background(), *w)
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

func (r *claimRig) claim(req rolelease.ClaimRequest) (rolelease.ClaimDecision, error) {
	return attempt(r, func(read rolelease.LeaseRead) (rolelease.ClaimDecision, *rolelease.Batch, error) {
		d, err := r.ops.claim(r, read, req)
		return d, d.Write, err
	})
}

func (r *claimRig) release(req rolelease.ReleaseRequest) (rolelease.ReleaseDecision, error) {
	return attempt(r, func(read rolelease.LeaseRead) (rolelease.ReleaseDecision, *rolelease.Batch, error) {
		d, err := r.ops.release(r, read, req)
		return d, d.Write, err
	})
}

func (r *claimRig) releaseAll(req rolelease.ReleaseAllRequest) ([]rolelease.ReleaseDecision, error) {
	decisions, err := r.ops.releaseAll(r, []rolelease.LeaseRead{r.read()}, req)
	if err != nil {
		return nil, err
	}
	for _, d := range decisions {
		if err := r.ops.apply(r, d.Write); err != nil {
			return decisions, err
		}
	}
	return decisions, nil
}

func (r *claimRig) reap() (rolelease.ReapDecision, error) {
	return attempt(r, func(read rolelease.LeaseRead) (rolelease.ReapDecision, *rolelease.Batch, error) {
		d, err := r.ops.reap(r, read)
		return d, d.Write, err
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

func releaseAllIgnoringProcess(r *claimRig, reads []rolelease.LeaseRead, req rolelease.ReleaseAllRequest) ([]rolelease.ReleaseDecision, error) {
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
	return rolelease.DecideRelease(context.Background(), read, req, now)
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
