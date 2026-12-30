package rolelease_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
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
	rcEnvelope       = `{"event_id":"e-1","source":"agent","source_event_id":"se-1","topic":"roles.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_02sender"}}`
	rcQuietEnvelope  = `{"event_id":"e-1","source":"agent","source_event_id":"se-1","topic":"roles.INFRA.reviewer","dedupe_key":"dk-1","issued_at":1766597581,"payload_summary":"a summary","payload":"hello","trace_id":"t-1"}`
	rcNewStream      = "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
	rcThirdStream    = "6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b"
	rcStranger       = "ses_03other"
	rcQuiet          = "ses_04quiet"
	rcFormer         = "ses-b"
	rcFrom           = uint64(2)
	rcListenerOrigin = "envoy.roles.v1.send.listener.listener-1"
)

type rcImpl struct {
	s2        s2Impl
	capture   func(copy rolelease.GenerationCopy, info rolelease.MailboxInfo, evidence rolelease.RecoveryEvidence, start time.Time) (rolelease.RecoveryBasis, error)
	reconcile func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error)
	take      func(plan rolelease.CopyPlan, n int, pin rolelease.RecoveryPin) (rolelease.Batch, error)
	census    func(ctx context.Context, w *rcWorld) ([]string, error)
	decide    func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error)
	undecided func(in rolelease.UndecidedInput) (rolelease.RecoveryStep, error)
	owed      func(read rolelease.LeaseRead, key string, entry rolelease.Entry, scan rolelease.PrefixScan, streamID string) (rolelease.OwedDecision, error)
	lookup    func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error)
	answer    func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error)
	fresh     func(w *rcWorld, ctx context.Context, send rolelease.SendIdentity, found rolelease.SendLookup) (rolelease.RoleSendAnswer, error)
	turn      func(read rolelease.FenceRead, lease rolelease.LeaseRead, now time.Time) rolelease.TurnDecision
	loss      func(in rolelease.StageLossInput) (*rolelease.Batch, error)
	servePin  func(w *rcWorld) (rolelease.RecoveryPin, error)
	copied    func(w *rcWorld, ctx context.Context, h *helper) error
	complete  func(h *helper, ctx context.Context, pin rolelease.RecoveryPin) (rolelease.RecoveryPin, error)
	listed    func(listing *rolelease.Listing)
}

func rcLossyStream(generation uint64) string { return s3Hex(0x1ea000 + int(generation)) }

func rcRestoredMailbox(generation uint64) string { return s3Hex(0x3a1000 + int(generation)) }

func rcReal() rcImpl {
	return rcImpl{
		s2: s2Real(), capture: rolelease.CaptureRecovery, reconcile: rolelease.ReconcileCopy, decide: rolelease.DecideRecovery, undecided: rolelease.DecideUndecided,
		owed: rolelease.DecideOwed, lookup: rolelease.LookUpSend, answer: rolelease.AnswerSendRetry, fresh: rcFresh,
		turn: rolelease.DecideTurn, loss: rolelease.DecideStageLoss,
		take: rolelease.CopyPlan.Take, census: rcCensus,
		servePin: func(w *rcWorld) (rolelease.RecoveryPin, error) { return w.pin, nil },
		complete: (*helper).completeAt,
	}
}

func rcCensus(ctx context.Context, w *rcWorld) ([]string, error) {
	roles, err := rcStoredRoles(ctx, w)
	if err != nil {
		return nil, err
	}
	for _, c := range w.old.Stored() {
		if role, ok := strings.CutPrefix(c.Subject, strings.TrimSuffix(classFenceSubject, recRole)); ok {
			roles = append(roles, role)
		}
	}
	listing, err := w.suspends.List(ctx, rolelease.SuspendRecordFilter)
	if err != nil {
		return nil, err
	}
	suspended, err := rolelease.ReadSuspendRecords(listing)
	if err != nil {
		return nil, err
	}
	records, err := suspended.All()
	for _, record := range records {
		forms := []rolelease.SuspendForm{record.Form}
		if record.Last != nil {
			forms = append(forms, *record.Last)
		}
		for _, form := range forms {
			for _, held := range form.Roles {
				roles = append(roles, held.Role)
			}
		}
	}
	return roles, err
}

func rcStoredRoles(ctx context.Context, w *rcWorld) ([]string, error) {
	listing, err := w.leases.List(ctx, "lease.>", "adm.>")
	if err != nil {
		return nil, err
	}
	var roles []string
	for _, e := range listing.Entries {
		info, err := rolelease.ParseKey(e.Key)
		switch {
		case err != nil:
			return nil, err
		case e.Deleted:
			continue
		case info.Kind == rolelease.KindLease:
			roles = append(roles, info.Role)
			continue
		}
		record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
		if err != nil {
			return nil, err
		}
		if record.Send != nil {
			roles = append(roles, record.Send.Role)
		}
		if record.Control != nil {
			roles = append(roles, record.Control.Role)
		}
	}
	for _, c := range w.mailbox.Stored() {
		role, ok := strings.CutPrefix(c.Subject, native.RoleMailboxPrefix)
		if !ok {
			continue
		}
		if _, wrapper, err := rolelease.DecodeStoredRoleCopy(c.Body); err == nil {
			role = wrapper.Role
		}
		roles = append(roles, role)
	}
	return roles, nil
}

func rcStreams(b rolelease.RecoveryBasis) rolelease.StreamIdentities {
	return rolelease.StreamIdentities{Lease: b.LeaseStreamID, Mailbox: b.StreamID}
}

func rcMovingCopy(generation uint64) rolelease.GenerationCopy {
	from := generation - 1
	return rolelease.GenerationCopy{Body: rolelease.GenerationBody{Generation: generation, RecoveryID: fmt.Sprintf("advance-%d", generation), State: rolelease.GenerationMoving, From: &from}}
}

func (i rcImpl) with(change func(i *rcImpl)) rcImpl {
	change(&i)
	return i
}

func rcSender() rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: recSender, Process: "proc-9", Projects: []string{recProject, s2Bravo}}
}

func rcOther() rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: "agent-3", Session: rcStranger, Process: "proc-3", Projects: []string{recProject, s2Bravo}}
}

func rcQuietSession() rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerSession, Identity: "agent-4", Session: rcQuiet, Process: "proc-4", Projects: []string{recProject, s2Bravo}}
}

func rcDaemon() rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerDaemon, Identity: "daemon-1", Projects: []string{recProject, s2Bravo}}
}

func rcDispatch() rolelease.VerifiedCaller {
	return rolelease.VerifiedCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch-1", Projects: []string{recProject, s2Bravo}}
}

func rcOriginOf(caller rolelease.VerifiedCaller) string {
	token := caller.Identity
	if caller.Kind == rolelease.CallerSession {
		token = caller.Session
	}
	return "envoy.roles.v1.send." + string(caller.Kind) + "." + token
}

func rcSending(caller rolelease.VerifiedCaller) rolelease.SendingCaller {
	return rolelease.SendingCaller{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session}
}

type rcWorld struct {
	*s2World
	rc          rcImpl
	gen         uint64
	obj         *leasetest.GenerationObject
	old         *leasetest.Mailbox
	suspends    *leasetest.Bucket
	recoveries  []rolelease.StreamRecovery
	unreadable  map[uint64]bool
	deciding    bool
	leaseStream string
	unread      bool
	still       bool
	basis       rolelease.RecoveryBasis
	ids         map[string]string
	ledger      map[string]rolelease.RoleSendAnswer
	steps       []rolelease.RecoveryStep
	reads       []rolelease.SequenceRead
	lanes       rolelease.RecoveryLanes
	lossless    time.Time
	actionOf    []rolelease.RecoveryActionRead
	pin         rolelease.RecoveryPin
	pins        int
	atReady     []rolelease.MailboxCopy
	onReady     func() error
	crash       func(step rolelease.RecoveryStep) bool
	after       func(step rolelease.RecoveryStep) error
	blind       func(in *rolelease.RecoveryInput)
	stop        func(step rolelease.OwedStep) bool
	told        func(n *rolelease.SentNotice)
	offer       func(stored rolelease.SentNotice) *rolelease.SentNotice
}

func (w *rcWorld) putComplete(generation, from uint64, mailbox string) error {
	key, err := rolelease.CompleteKey(generation)
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: generation, From: from, StreamID: w.leaseStream, MailboxStreamID: mailbox})
	if err == nil {
		w.leases.Put(key, value)
	}
	return err
}

func newRCWorld(impl rcImpl, lease rolelease.Lease) (*rcWorld, error) {
	w := &rcWorld{
		s2World: newS2World(impl.s2), rc: impl, gen: s3Gen, obj: leasetest.NewGenerationObject(), leaseStream: leaseStream,
		old:      leasetest.NewMailbox("ENVOY_NOTIFICATIONS", rcOldStream, nil),
		suspends: leasetest.NewBucket(rolelease.SuccessionBucket, nil),
		ids:      map[string]string{}, ledger: map[string]rolelease.RoleSendAnswer{},
	}
	w.suspends.Skip(1)
	w.leases.Skip(40)
	w.put(lease)
	stamp := rolelease.ServingStamp(s3Gen, "30", leaseNonce, testStreams)
	stampValue, err := rolelease.EncodeStamp(stamp)
	if err != nil {
		return nil, err
	}
	w.leases.Skip(3)
	w.leases.Put(rolelease.StampKey, stampValue)
	w.leases.Skip(2)
	if err := w.putComplete(s3Gen, rcFrom, s3MailboxStream); err != nil {
		return nil, err
	}
	forwardValue, err := rolelease.EncodeForwardRecord(rolelease.ForwardKey(s3Gen), rolelease.ForwardRecord{Generation: s3Gen, Barrier: time.Now().Add(-100 * time.Hour)})
	if err != nil {
		return nil, err
	}
	w.leases.Skip(5)
	w.leases.Put(rolelease.ForwardKey(s3Gen), forwardValue)
	text, from := stamp.String(), rcFrom
	_, err = w.obj.Create(rolelease.GenerationBody{Generation: s3Gen, RecoveryID: rolelease.BootstrapRecoveryID, State: rolelease.GenerationServing, From: &from, Stamp: &text})
	return w, err
}

func rcRun(impl rcImpl, lease rolelease.Lease, run func(ctx context.Context, w *rcWorld) error) error {
	w, err := newRCWorld(impl, lease)
	if err != nil {
		return err
	}
	return run(context.Background(), w)
}

func rcSend(pub, project string) rolelease.CanonicalSend {
	send := s3Send(pub)
	send.Project, send.Envelope = project, []byte(rcEnvelope)
	return send
}

func (w *rcWorld) post(ctx context.Context, project string) (s2Msg, error) {
	w.n++
	return w.postSend(ctx, rcSend(fmt.Sprintf("pub-%d", w.n), project))
}

func (w *rcWorld) postSend(ctx context.Context, send rolelease.CanonicalSend) (s2Msg, error) {
	hash := rolelease.SendKeyHash(*send.Caller, send.PublicationID)
	w.ids[send.PublicationID] = hash
	m, err := w.admit(ctx, rolelease.AdmissionKey(w.gen, hash), send, "")
	if err == nil {
		_, err = w.answerRecord(ctx, m.key, []string{send.Project})
	}
	return m, err
}

func (w *rcWorld) postImported(ctx context.Context, project, origin, stated string) (s2Msg, rolelease.ImportAnchor, error) {
	w.n++
	pub := fmt.Sprintf("pub-%d", w.n)
	hash := rolelease.ImportedKeyHash(pub)
	w.ids[pub] = hash
	key := rolelease.AdmissionKey(w.gen, hash)
	anchor := rolelease.ImportAnchor{StreamID: recOtherStream, Sequence: 5, StoredAt: time.Now().Add(-time.Hour).UTC()}
	envelope := rcEnvelope
	if stated == "" {
		envelope = rcQuietEnvelope
	}
	record := rolelease.SendRecord{
		State: rolelease.SendAccepting, PublicationID: pub, OriginSubject: origin, StatedSender: stated, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
		Role: recRole, Project: project, Path: rolelease.PathCanonical, Message: envelope, CreatedAt: time.Now().UTC(), Anchor: &anchor,
	}
	value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
	if err != nil {
		return s2Msg{}, anchor, err
	}
	batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteNewAdmission}, rolelease.CreateOp(key, value))
	if err := w.apply(ctx, &batch); err != nil {
		return s2Msg{}, anchor, err
	}
	w.byPub[pub] = key
	m, err := w.store(ctx, s2Msg{key: key, pub: pub, project: project}, "")
	return m, anchor, err
}

func (w *rcWorld) roleCopies() []rolelease.MailboxCopy {
	var copies []rolelease.MailboxCopy
	for _, c := range w.mailbox.Stored() {
		if c.Subject == s2Subject(recProject) || c.Subject == s2Subject(s2Bravo) {
			copies = append(copies, c)
		}
	}
	return copies
}

func (w *rcWorld) switchTo(generation uint64) {
	w.gen = generation
	w.key, _ = rolelease.LeaseKey(generation, recRole)
	for pub, hash := range w.ids {
		w.byPub[pub] = rolelease.AdmissionKey(generation, hash)
	}
}

func (w *rcWorld) evidence(from uint64, mailbox string) (rolelease.RecoveryEvidence, error) {
	if w.unread {
		return rolelease.RecoveryEvidence{LeaseStreamID: w.leaseStream}, nil
	}
	e := rolelease.RecoveryEvidence{LeaseStreamID: w.leaseStream, MailboxRecord: mailbox}
	if from == 0 {
		return e, nil
	}
	key, err := rolelease.CompleteKey(from)
	e.Complete.Entry, e.Complete.Found = w.leases.Peek(key)
	return e, err
}

func (w *rcWorld) recover(ctx context.Context, lossy bool) error {
	h, err := w.startMove(ctx, lossy)
	if err != nil {
		return err
	}
	return w.finishMove(ctx, h)
}

func (w *rcWorld) startMove(ctx context.Context, lossy bool) (*helper, error) {
	read, err := w.obj.Read(ctx)
	if err != nil {
		return nil, err
	}
	generation := read.Body.Generation
	if read.Body.State == rolelease.GenerationServing {
		generation++
		advanced(w.obj, generation)
	}
	info, err := w.mailbox.Info(ctx)
	if err != nil {
		return nil, err
	}
	switch id := rcRestoredMailbox(generation); {
	case lossy:
		w.leaseStream = rcLossyStream(generation)
	case !w.still && info.StreamID != id:
		w.mailbox.Restore(w.mailbox.Cut(), id)
		info.StreamID = id
	}
	steps := realMove.with(func(s *moveSteps) {
		s.copy = func(copy rolelease.GenerationCopy, movingAck uint64, listing rolelease.Listing, _ time.Time) (rolelease.CopyPlan, error) {
			plan, err := rolelease.MoveCopy(copy, movingAck, listing, w.basis)
			if err != nil {
				return plan, err
			}
			held, err := w.rc.reconcile(plan, w.basis, w.roleCopies())
			held.Stamp = plan.Stamp
			return held, err
		}
		s.take = w.rc.take
	})
	h := newHelper(w.leases, w.obj, steps)
	h.streams = rolelease.StreamIdentities{Lease: w.leaseStream, Mailbox: info.StreamID}
	if read.Body.State == rolelease.GenerationMoving {
		r := newReplica(w.leases, w.obj, realMove)
		r.streams = []rolelease.StreamIdentities{h.streams}
		if d, err := r.start(ctx); err != nil || d.Answer != rolelease.StartMove {
			return nil, fmt.Errorf("the start over a move that stopped answers %s: %w", d.Answer, err)
		}
	}
	if err := h.begin(ctx); err != nil {
		return nil, err
	}
	if info, err = w.mailbox.Info(ctx); err != nil {
		return nil, err
	}
	evidence, err := w.evidence(*h.copy.Body.From, info.StreamID)
	if err != nil {
		return nil, err
	}
	if w.basis, err = w.rc.capture(h.copy, info, evidence, time.Now()); err != nil {
		return nil, err
	}
	h.basis, h.listed = w.basis, w.rc.listed
	synctest.Sleep(time.Minute)
	for _, step := range []func(context.Context) error{h.markMoving, h.copyNow} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	w.switchTo(h.copy.Body.Generation)
	if err := w.takePin(); err != nil || w.rc.copied == nil {
		return h, err
	}
	return h, w.rc.copied(w, ctx, h)
}

func (w *rcWorld) finishMove(ctx context.Context, h *helper) error {
	onReady := w.onReady
	for range 10 {
		roles, err := w.rc.census(ctx, w)
		if err != nil {
			return err
		}
		if slices.Contains(roles, recRole) {
			if err := w.drive(ctx, w.rc.decide, rolelease.RecoverReady); err != nil {
				return err
			}
		}
		w.atReady = w.mailbox.Stored()
		held := w.pins
		if onReady != nil {
			if err := onReady(); err != nil {
				return err
			}
			onReady = nil
		}
		if w.pins != held {
			continue
		}
		pin, err := w.rc.servePin(w)
		if err != nil {
			return err
		}
		var stamp rolelease.Stamp
		if pin, err = w.rc.complete(h, ctx, pin); err == nil {
			if pin, err = h.finishAt(ctx, pin); err == nil {
				stamp, err = h.stampAt(ctx, pin, rolelease.NewNonce())
			}
		}
		if errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrPinLost) {
			if err := w.takePin(); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		w.pin = rolelease.RecoveryPin{}
		if err := h.serve(ctx, stamp); err != nil {
			return err
		}
		return w.owedPass(ctx)
	}
	return errors.New("the move wrote no serving stamp in 10 passes")
}

func (w *rcWorld) recovered() bool {
	a := w.lease().Active
	return a != nil && a.Recovered != nil && a.Recovered.Generation == w.basis.Generation && a.Recovered.RecoveryID == w.basis.RecoveryID
}

func (w *rcWorld) takePin() error {
	w.pins++
	w.reads, w.lanes, w.actionOf = nil, rolelease.RecoveryLanes{}, nil
	entry, ok := w.leases.Peek(rolelease.StampKey)
	var err error
	w.pin, err = rolelease.PinRecovery(w.basis, rolelease.KeyRead{Entry: entry, Found: ok})
	return err
}

func (w *rcWorld) applyStep(ctx context.Context, batch *rolelease.Batch) error {
	if batch.Bucket == rolelease.SuccessionBucket {
		_, err := w.suspends.Apply(ctx, *batch)
		return err
	}
	if w.applyHook != nil {
		batch = w.applyHook(batch)
	}
	applied, err := w.leases.Apply(ctx, *batch)
	switch {
	case w.deciding && errors.Is(err, rolelease.ErrConditionFailed):
		return nil
	case errors.Is(err, rolelease.ErrConditionFailed), errors.Is(err, rolelease.ErrAnswerLost):
		return w.takePin()
	case err != nil:
		return err
	}
	if batch.UnknownSender {
		w.unknowns++
	}
	if !w.deciding && slices.ContainsFunc(batch.Ops, func(op rolelease.KeyOp) bool { return op.Key == rolelease.StampKey }) {
		w.pin, err = w.pin.Advance(*batch, applied)
	}
	return err
}

func (w *rcWorld) owedPass(ctx context.Context) error {
	if w.lease().Undecided != nil {
		return nil
	}
	for range 100 {
		progressed := false
		listing, err := w.leases.List(ctx, fmt.Sprintf("adm.%d.*", w.gen))
		if err != nil {
			return err
		}
		for _, entry := range listing.Entries {
			if entry.Deleted {
				continue
			}
			record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
			if err != nil {
				return err
			}
			if record.Send == nil {
				continue
			}
			if progressed, err = w.owedStep(ctx, entry, *record.Send); err != nil {
				return err
			}
			if progressed {
				break
			}
		}
		if !progressed {
			return nil
		}
	}
	return errors.New("the pass finished no owed decision in 100 steps")
}

func (w *rcWorld) owedStep(ctx context.Context, entry rolelease.Entry, record rolelease.SendRecord) (bool, error) {
	var scan rolelease.PrefixScan
	for {
		d, err := w.rc.owed(w.read(), entry.Key, entry, scan, w.basis.StreamID)
		if err != nil {
			return false, err
		}
		if w.stop != nil && w.stop(d.Step) {
			w.stop = nil
			return false, errS3Crash
		}
		switch d.Step {
		case rolelease.OwedScan:
			if scan, err = w.impl.scan(w.s2World, ctx, d.Scan); err != nil {
				return false, err
			}
			continue
		case rolelease.OwedInstall:
			return true, w.apply(ctx, d.Write)
		case rolelease.OwedDrain:
			held, err := w.state(record.Project).Pending.AdmissionKey(w.gen)
			if err != nil || held == entry.Key {
				return false, err
			}
			return w.drain(ctx, record.Project)
		}
		return false, nil
	}
}

func (w *rcWorld) input(ctx context.Context) (rolelease.RecoveryInput, error) {
	if w.pin == (rolelease.RecoveryPin{}) && !w.deciding {
		if err := w.pinWithoutMove(); err != nil {
			return rolelease.RecoveryInput{}, err
		}
	}
	keys, err := w.leases.List(ctx, rolelease.RecoveryFilters(w.gen, recRole)...)
	if err != nil {
		return rolelease.RecoveryInput{}, err
	}
	lease := w.read()
	info, err := w.mailbox.Info(ctx)
	if err != nil {
		return rolelease.RecoveryInput{}, err
	}
	log, err := w.fenceLog(ctx)
	if err != nil {
		return rolelease.RecoveryInput{}, err
	}
	held, err := w.suspends.List(ctx, rolelease.SuspendRecordFilter)
	if err != nil {
		return rolelease.RecoveryInput{}, err
	}
	suspended, err := rolelease.ReadSuspendRecords(held)
	if err != nil {
		return rolelease.RecoveryInput{}, err
	}
	told, err := w.notes.Info(ctx)
	in := rolelease.RecoveryInput{
		Basis: w.basis, Role: recRole, Pin: w.pin, Lease: lease, Keys: keys,
		Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, Copies: w.roleCopies(),
		DeadLetters: append(w.deadLetters(ctx, recProject), w.deadLetters(ctx, s2Bravo)...), Notices: w.sentNotices(), NoticeHistory: rolelease.StreamHistory{StreamID: told.StreamID}, Sequences: w.reads,
		Read: true, Activation: rcActivation(w.gen), Fence: log, Lanes: w.lanes, Actions: w.actionOf, Suspended: suspended, Now: time.Now(),
		HolderAfterLoss: rcHolderAfterLoss, CopyExpiry: rcCopyExpiry,
	}
	if w.deciding {
		in.Basis = rolelease.RecoveryBasis{}
	}
	for n, c := range in.Copies {
		if w.unreadable[c.Sequence] {
			in.Copies[n].Body = []byte("garbage")
		}
	}
	if w.blind != nil {
		w.blind(&in)
	}
	return in, err
}

func (w *rcWorld) pinWithoutMove() error {
	entry, _ := w.leases.Peek(rolelease.StampKey)
	stamp, err := rolelease.DecodeStamp(rolelease.StampKey, entry.Value)
	if err != nil {
		return err
	}
	if stamp.State != rolelease.GenerationMoving {
		value, err := rolelease.EncodeStamp(rolelease.MovingStamp(w.basis.Generation, "31", rcStreams(w.basis)))
		if err != nil {
			return err
		}
		w.leases.Put(rolelease.StampKey, value)
	}
	reads, lanes, actions := w.reads, w.lanes, w.actionOf
	if err := w.takePin(); err != nil {
		return err
	}
	lanes.Pin = w.pin
	w.reads, w.lanes, w.actionOf = reads, lanes, actions
	return nil
}

func (w *rcWorld) sentNotices() []rolelease.SentNotice {
	var sent []rolelease.SentNotice
	for _, c := range w.notes.Stored() {
		if reason := s2Header(c, s2ReasonHeader); reason != "" {
			var original *rolelease.StreamPosition
			if stated := s2Header(c, s2OriginalHeader); stated != "" {
				original = &rolelease.StreamPosition{}
				if _, err := fmt.Sscanf(stated, "%s %d", &original.StreamID, &original.Sequence); err != nil {
					panic(err)
				}
			}
			notice := rolelease.SentNotice{MailboxCopy: c, Reason: rolelease.NoticeReason(reason), Original: original}
			if w.told != nil {
				w.told(&notice)
			}
			sent = append(sent, notice)
		}
	}
	return sent
}

func (w *rcWorld) readSequence(seq uint64) rolelease.SequenceRead {
	return rolelease.SequenceRead{StreamID: w.basis.StreamID, Sequence: seq, Empty: !slices.ContainsFunc(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool { return c.Sequence == seq })}
}

func (w *rcWorld) drive(ctx context.Context, decide func(rolelease.RecoveryInput) (rolelease.RecoveryStep, error), last rolelease.RecoveryAction) error {
	for range 400 {
		in, err := w.input(ctx)
		if err != nil {
			return err
		}
		step, err := decide(in)
		if errors.Is(err, rolelease.ErrPinLost) {
			if err := w.takePin(); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		w.steps = append(w.steps, step)
		if w.crash != nil && w.crash(step) {
			w.crash = nil
			return errS3Crash
		}
		switch {
		case step.Action == last:
			return nil
		case step.Action == rolelease.RecoverStages:
		case step.Action == rolelease.RecoverSequence:
			w.reads = append(w.reads, w.readSequence(step.Sequence))
		case step.Action == rolelease.RecoverLanes:
			if w.lanes, err = w.scanOld(ctx); err != nil {
				return err
			}
		case step.Action == rolelease.RecoverActionRead:
			if err := w.readAction(ctx, step.Key); err != nil {
				return err
			}
		case step.Delete != nil:
			if err := w.mailbox.Delete(step.Delete.Sequence); err != nil {
				return err
			}
		case step.Write != nil:
			if err := w.applyStep(ctx, step.Write); err != nil {
				return err
			}
		case step.Publish != nil:
			if err := w.publishStep(ctx, step); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the recovery step %+v names nothing to do before %s", step, last)
		}
		if w.after != nil {
			if err := w.after(step); err != nil {
				return err
			}
		}
	}
	return fmt.Errorf("the recovery reached no %s in 400 steps", last)
}

func (w *rcWorld) retry(ctx context.Context, pub string, caller rolelease.VerifiedCaller) (rolelease.RoleSendAnswer, error) {
	return w.retryAs(ctx, pub, caller, recSender)
}

func (w *rcWorld) retryAs(ctx context.Context, pub string, caller rolelease.VerifiedCaller, stated string) (rolelease.RoleSendAnswer, error) {
	send := rolelease.SendIdentity{Sender: rolelease.VerifiedSender{Caller: caller}, PublicationID: pub, StatedSender: stated, At: time.Now()}
	lease, err := rolelease.ReadRoleRecord(ctx, w.leases, w.gen, recRole)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	found, err := w.rc.lookup(ctx, w.leases, lease, send)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	switch found.Step {
	case rolelease.LookupNew:
		return w.rc.fresh(w, ctx, send, found)
	case rolelease.LookupRefused:
		return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionRefused, Reason: rolelease.ReasonForbiddenCaller})
	}
	return w.answerRecord(ctx, found.Key, caller.Projects)
}

func (w *rcWorld) answerRecord(ctx context.Context, key string, projects []string) (rolelease.RoleSendAnswer, error) {
	for range 10 {
		read, err := w.leases.Get(ctx, key)
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		owner, err := w.ownerOf(ctx, key, read)
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		d, err := w.rc.answer(key, read, rolelease.SendRetry{Projects: projects, Owner: owner}, time.Now())
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		switch d.Step {
		case rolelease.RetryAnswer:
			return d.Answer, nil
		case rolelease.RetryPersistAnswer:
			switch err := w.apply(ctx, d.Write); {
			case errors.Is(err, rolelease.ErrStoreFull):
				return rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: rolelease.ConditionLeaseStoreFull})
			case err == nil, errors.Is(err, rolelease.ErrAnswerLost), errors.Is(err, rolelease.ErrConditionFailed):
			default:
				return rolelease.RoleSendAnswer{}, err
			}
		default:
			return rolelease.RoleSendAnswer{}, fmt.Errorf("the retry of %s asks to %s", key, d.Step)
		}
	}
	return rolelease.RoleSendAnswer{}, fmt.Errorf("the retry of %s reached no answer", key)
}

func (w *rcWorld) ownerOf(ctx context.Context, key string, read rolelease.Entry) (rolelease.OwnerRead, error) {
	send, _, err := w.record(key)
	if err != nil {
		return rolelease.OwnerRead{}, err
	}
	lease := rolelease.RoleRecord{}
	if send.Binding != nil {
		if lease, err = rolelease.ReadRoleRecord(ctx, w.leases, w.gen, recRole); err != nil {
			return rolelease.OwnerRead{}, err
		}
	}
	owner, err := rolelease.ReadOwner(ctx, w.leases, lease, key, read)
	if err == nil && owner.OwedLoss() != nil {
		owner.Notice = w.lossNotice(owner.Key)
	}
	return owner, err
}

func (w *rcWorld) lossNotice(key string) *rolelease.SentNotice {
	record, _, err := w.record(key)
	if err != nil || record.Decision == nil {
		return nil
	}
	for _, sent := range w.sentNotices() {
		if sent.MsgID != rolelease.NoticeMsgID(record.PublicationID, record.Decision.Nonce) {
			continue
		}
		if w.offer != nil {
			return w.offer(sent)
		}
		return &sent
	}
	return nil
}

func rcExactNotice(key string, read rolelease.Entry) *rolelease.SentNotice {
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil || record.Send == nil || record.Send.Decision == nil {
		return nil
	}
	digest, err := rolelease.RecordDigest(*record.Send)
	if err != nil {
		return nil
	}
	return &rolelease.SentNotice{Reason: rolelease.NoticeLost, MailboxCopy: rolelease.MailboxCopy{
		MsgID:   rolelease.NoticeMsgID(record.Send.PublicationID, record.Send.Decision.Nonce),
		Headers: native.Headers{{Name: native.HeaderPublicationDigest, Value: digest.String()}},
	}}
}

func rcStoredNoticeEndsTheWait(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if err := rcNextArrives(ctx, w); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		w.n++
		send := rcSend(fmt.Sprintf("pub-%d", w.n), recProject)
		w.ids[send.PublicationID] = rolelease.SendKeyHash(*send.Caller, send.PublicationID)
		m, err := w.admit(ctx, rolelease.AdmissionKey(w.gen, w.ids[send.PublicationID]), send, "")
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, s3MailboxStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		w.budget = 1
		if _, err := w.drain(ctx, recProject); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the drain past the stored notice ends with %v, want the crash before the clear", err)
		}
		w.budget = -1
		key := rolelease.AdmissionKey(w.gen, w.ids[m.pub])
		slot, stored := w.state(recProject).Pending, w.lossNotice(key)
		owed, _, err := w.record(key)
		if err != nil || slot == nil || stored == nil || owed.Decision == nil || !owed.AnsweredAt.IsZero() {
			return fmt.Errorf("before the clear the notice is %+v, the slot %+v and the record %+v, %v", stored, slot, owed, err)
		}
		changed := func(change func(n *rolelease.SentNotice)) func(rolelease.SentNotice) *rolelease.SentNotice {
			return func(n rolelease.SentNotice) *rolelease.SentNotice {
				n.Headers = slices.Clone(n.Headers)
				change(&n)
				return &n
			}
		}
		otherNonce := rolelease.NoticeMsgID(m.pub, s3Hex(0x99))
		for _, wrong := range []struct {
			name  string
			offer func(rolelease.SentNotice) *rolelease.SentNotice
		}{
			{"no notice", func(rolelease.SentNotice) *rolelease.SentNotice { return nil }},
			{"another decision's notice", changed(func(n *rolelease.SentNotice) {
				n.MsgID, n.Original = otherNonce, &rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: m.seq + 100}
			})},
			{"another publication's notice", changed(func(n *rolelease.SentNotice) { n.MsgID = rolelease.NoticeMsgID("pub-other", owed.Decision.Nonce) })},
			{"another caller's notice of the id", changed(func(n *rolelease.SentNotice) {
				n.Headers[slices.IndexFunc(n.Headers, func(h native.HeaderField) bool { return h.Name == native.HeaderPublicationDigest })].Value = recDigest
			})},
			{"a notice of another reason", changed(func(n *rolelease.SentNotice) { n.Reason = rolelease.NoticeExpired })},
		} {
			w.offer = wrong.offer
			answer, err := w.retry(ctx, m.pub, rcSender())
			after, _, recordErr := w.record(key)
			if err := errors.Join(err, recordErr, s3Answer(answer, s3Unavailable()), s2Expect(after.AnsweredAt.IsZero(), "the unavailable answer recorded the time %s", after.AnsweredAt)); err != nil {
				return fmt.Errorf("on %s: %w", wrong.name, err)
			}
		}
		w.offer = nil
		first, err := w.rc.answer(key, w.entry(key), rolelease.SendRetry{Projects: []string{recProject}, Owner: rolelease.OwnerRead{Notice: stored}}, time.Now())
		if err != nil {
			return err
		}
		told, err := w.retry(ctx, m.pub, rcSender())
		if err != nil {
			return err
		}
		answered, _, err := w.record(key)
		if err != nil {
			return err
		}
		w.offer = changed(func(n *rolelease.SentNotice) { n.MsgID = otherNonce })
		placed, err := w.retry(ctx, m.pub, rcSender())
		held := w.state(recProject).Pending
		if err := errors.Join(err, s3Answer(told, s3Lost()), s3Answer(placed, s3Lost()),
			s2Expect(first.Step == rolelease.RetryPersistAnswer && first.Answer == (rolelease.RoleSendAnswer{}), "the first answer takes the step %s and exposes %+v before its time is stored", first.Step, first.Answer),
			s2Expect(!answered.AnsweredAt.IsZero() && reflect.DeepEqual(answered.Decision, owed.Decision), "the answer left the time %s and the decision %+v, want a time and %+v", answered.AnsweredAt, answered.Decision, owed.Decision),
			s2Expect(samePendingSlot(held, slot), "the answer left the slot %+v, want %+v", held, slot)); err != nil {
			return err
		}
		w.offer = nil
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		cleared, _, err := w.record(key)
		again, retryErr := w.retry(ctx, m.pub, rcSender())
		return errors.Join(err, retryErr, s3Answer(again, s3Lost()),
			s2Expect(w.state(recProject).Pending == nil && !cleared.Decision.Owed && cleared.AnsweredAt.Equal(answered.AnsweredAt) && w.noticeCount(m.pub) == 1,
				"the later clear left the slot %+v, the decision %+v, the answer time %s and %d notices", w.state(recProject).Pending, cleared.Decision, cleared.AnsweredAt, w.noticeCount(m.pub)))
	})
}

func rcFresh(w *rcWorld, ctx context.Context, id rolelease.SendIdentity, found rolelease.SendLookup) (rolelease.RoleSendAnswer, error) {
	caller := id.Sender.Caller
	in := rolelease.SendAdmissionInput{Sender: id.Sender, Project: recProject, Mode: rolelease.ModeOrdinary, Authority: rolelease.AuthorityLease}
	if h := w.lease().Active.Holder; h != nil {
		state, err := rolelease.HolderStateOf(ctx, *h, w.presence, leasetest.NoMark(h.Session), time.Now())
		if err != nil {
			return rolelease.RoleSendAnswer{}, err
		}
		in.Holder = rolelease.SnapshotHolder(*w.lease().Active, state)
	}
	admission, err := rolelease.DecideSendAdmission(in)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	send := rcSend(id.PublicationID, recProject)
	send.SenderKind, send.Route, send.Caller, send.OriginSubject, send.StatedSender = caller.Kind, admission.Route, &admission.Caller, rcOriginOf(caller), id.StatedSender
	if id.StatedSender == "" {
		send.Envelope = []byte(rcQuietEnvelope)
	}
	if caller.Kind == rolelease.CallerDaemon {
		send.Notice = &rolelease.DaemonNotice{Topic: s2DaemonTopic, Summary: "a summary", Payload: "hello", DedupeKey: "dk-" + id.PublicationID}
	}
	prior, held := w.byPub[id.PublicationID]
	var answer rolelease.RoleSendAnswer
	switch admission.Choice {
	case rolelease.ChooseCanonical:
		if _, err := w.admitFound(ctx, found, send, s3Selected(), ""); err != nil {
			return answer, err
		}
		answer, err = w.answerRecord(ctx, found.Key, caller.Projects)
	case rolelease.ChooseRefusal:
		_, batch, refusalErr := rolelease.AdmitRefusal(send, found, nil, *admission.Answer)
		if refusalErr != nil {
			return answer, refusalErr
		}
		if err := w.apply(ctx, &batch); err != nil {
			return answer, err
		}
		answer, err = w.answerRecord(ctx, found.Key, caller.Projects)
	default:
		return answer, fmt.Errorf("the fresh decision of %s chose %q", id.PublicationID, admission.Choice)
	}
	if held {
		w.byPub[id.PublicationID] = prior
	}
	w.ledger[id.PublicationID] = answer
	return answer, err
}

func (w *rcWorld) actions(action rolelease.RecoveryAction) []rolelease.RecoveryStep {
	var steps []rolelease.RecoveryStep
	for _, s := range w.steps {
		if s.Action == action {
			steps = append(steps, s)
		}
	}
	return steps
}

func (w *rcWorld) recordAt(pub string) (rolelease.SendRecord, error) {
	record, _, err := w.record(rolelease.AdmissionKey(w.gen, w.ids[pub]))
	return record, err
}

func rcFind(copies []rolelease.MailboxCopy, subject, msgID string) *rolelease.MailboxCopy {
	for _, c := range copies {
		if c.Subject == subject && c.MsgID == msgID {
			return &c
		}
	}
	return nil
}

func rcCount(copies []rolelease.MailboxCopy, keep func(c rolelease.MailboxCopy) bool) int {
	n := 0
	for _, c := range copies {
		if keep(c) {
			n++
		}
	}
	return n
}

func rcLostMarker(copies []rolelease.MailboxCopy, m s2Msg) *rolelease.MailboxCopy {
	return rcFind(copies, s2Subject(m.project), rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeLost))
}

func rcDataCopies(w *rcWorld, pub string) int {
	return rcCount(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool { return c.PublicationID == pub && !s2IsMarker(c) })
}

func rcNoticeWith(w *rcWorld, pub, nonce string) bool {
	return rcFind(w.notes.Stored(), s2NoticeTopic, rolelease.NoticeMsgID(pub, nonce)) != nil
}

func rcNoWrite(w *rcWorld, what string, run func() (rolelease.RoleSendAnswer, error)) (rolelease.RoleSendAnswer, error) {
	leases, landed := w.leases.LastSequence(), len(w.journal.Landed())
	answer, err := run()
	if err == nil && (w.leases.LastSequence() != leases || len(w.journal.Landed()) != landed) {
		err = fmt.Errorf("%s wrote: the lease bucket moved from %d to %d and %d writes landed", what, leases, w.leases.LastSequence(), len(w.journal.Landed())-landed)
	}
	return answer, err
}

func rcFirstReply(w *rcWorld, key, what string, run func() (rolelease.RoleSendAnswer, error)) (rolelease.RoleSendAnswer, error) {
	before, _, err := w.record(key)
	if err != nil {
		return rolelease.RoleSendAnswer{}, err
	}
	if !before.AnsweredAt.IsZero() {
		return rcNoWrite(w, what, run)
	}
	sequence, landed := w.leases.LastSequence(), len(w.journal.Landed())
	first, err := run()
	if err != nil {
		return first, err
	}
	after, _, err := w.record(key)
	if err != nil {
		return first, err
	}
	before.AnsweredAt = time.Now().UTC()
	if !reflect.DeepEqual(before, after) || w.leases.LastSequence() != sequence+1 || len(w.journal.Landed()) != landed+1 {
		return first, fmt.Errorf("%s changed more than its first-answer anchor: before %+v after %+v, %d revisions and %d writes", what, before, after, w.leases.LastSequence()-sequence, len(w.journal.Landed())-landed)
	}
	again, err := rcNoWrite(w, what+" after anchoring", run)
	return first, errors.Join(err, s3Answer(again, first))
}

func rcMismatch() rolelease.RoleSendAnswer {
	return rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonSenderMismatch)}
}

func rcLossGap(w *rcWorld, m s2Msg, marker *rolelease.MailboxCopy) error {
	if marker == nil {
		return fmt.Errorf("no lost marker of %s is stored", m.pub)
	}
	digest, err := rolelease.LossGapDigest(recRole, m.project, *marker, w.basis)
	if err != nil {
		return err
	}
	want, err := native.GapDigest(s2Subject(m.project), w.basis.StreamID, marker.Sequence)
	if err != nil {
		return err
	}
	return errors.Join(
		s2Expect(marker.Sequence > w.basis.Tail, "the lost marker of %s is at %d, not above the recovered tail %d", m.pub, marker.Sequence, w.basis.Tail),
		s2Expect(s2Header(*marker, native.HeaderGapKind) == native.GapKindLost && s2Header(*marker, native.HeaderGapSeq) == "", "the lost marker of %s holds headers %v", m.pub, marker.Headers),
		s2Expect(s2Header(*marker, native.HeaderNatsTTL) == native.RoleCopyTTL, "the stored recovery-loss marker carries %+v, want Nats-TTL never", marker.Headers),
		s2Expect(digest == want, "the lost marker's GapDigest is %s, want %s over its own sequence %d", digest, want, marker.Sequence),
	)
}

func rcRewrite(batch *rolelease.Batch, prefix string, change func(key string, value []byte) ([]byte, error)) (*rolelease.Batch, error) {
	ops := slices.Clone(batch.Ops)
	for i, op := range ops {
		if !strings.HasPrefix(op.Key, prefix) {
			continue
		}
		value, err := change(op.Key, op.Value)
		if err != nil {
			return nil, err
		}
		ops[i].Value = value
	}
	next := rolelease.NewBatch(batch.Bucket, batch.Kinds, ops...)
	return &next, nil
}

func rcRewriteLease(batch *rolelease.Batch, change func(l *rolelease.Lease)) (*rolelease.Batch, error) {
	return rcRewrite(batch, "lease.", func(key string, value []byte) ([]byte, error) {
		lease, err := rolelease.DecodeLease(key, value)
		if err != nil {
			return nil, err
		}
		change(&lease)
		return rolelease.EncodeLease(lease)
	})
}

func rcRewriteSend(batch *rolelease.Batch, change func(r *rolelease.SendRecord)) (*rolelease.Batch, error) {
	return rcRewrite(batch, "adm.", func(key string, value []byte) ([]byte, error) {
		record, err := rolelease.DecodeAdmissionRecord(key, value)
		if err != nil || record.Send == nil {
			return value, err
		}
		change(record.Send)
		return rolelease.EncodeAdmissionRecord(key, record)
	})
}

func rcStepWith(change func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error)) rcImpl {
	return rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			step, err := rolelease.DecideRecovery(in)
			if err != nil {
				return step, err
			}
			return change(in, step)
		}
	})
}

func rcReady() rolelease.RecoveryStep { return rolelease.RecoveryStep{Action: rolelease.RecoverReady} }

func rcInputLease(in rolelease.RecoveryInput) (rolelease.Lease, error) {
	return rolelease.DecodeLease(in.Lease.Key, in.Lease.Entry.Value)
}

func rcChangeLease(in *rolelease.RecoveryInput, change func(l *rolelease.Lease)) {
	lease, err := rcInputLease(*in)
	if err != nil {
		return
	}
	change(&lease)
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		panic(fmt.Sprintf("a fault's lease does not encode: %v", err))
	}
	in.Lease.Entry.Value = value
}

func rcRef(in rolelease.RecoveryInput) *rolelease.RecoveryRef {
	return &rolelease.RecoveryRef{Generation: in.Basis.Generation, RecoveryID: in.Basis.RecoveryID, Kept: !in.Basis.Lossy}
}

func rcAddComplete(in *rolelease.RecoveryInput, generation uint64) bool {
	key, err := rolelease.CompleteKey(generation)
	if err != nil || slices.ContainsFunc(in.Keys.Entries, func(e rolelease.Entry) bool { return e.Key == key }) {
		return false
	}
	bucket, mailbox := in.Basis.LeaseStreamID, in.Basis.StreamID
	if bucket == "" {
		bucket = leaseStream
	}
	if mailbox == "" {
		mailbox = s3MailboxStream
	}
	value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: generation, From: generation - 1, StreamID: bucket, MailboxStreamID: mailbox})
	if err != nil {
		panic(fmt.Sprintf("a fault's complete value does not encode: %v", err))
	}
	in.Keys.Entries = append(slices.Clone(in.Keys.Entries), rolelease.Entry{Key: key, Value: value, Revision: in.Keys.LastSequence})
	return true
}

func rcExpireOnly(ctx context.Context, w *rcWorld, m s2Msg) (rolelease.PendingNotice, error) {
	d, err := w.decideExpiry(w.read(), m.copy, *w.recordOf(m.copy), time.Now())
	if err != nil {
		return rolelease.PendingNotice{}, err
	}
	if d.Outcome != rolelease.ExpiryDecided {
		return rolelease.PendingNotice{}, fmt.Errorf("the expiry of %s answers %q", m.pub, d.Outcome)
	}
	return *d.Notice, w.apply(ctx, d.Write)
}

func rcPosts(ctx context.Context, w *rcWorld, project string, n int) ([]s2Msg, error) {
	var sent []s2Msg
	for range n {
		m, err := w.post(ctx, project)
		if err != nil {
			return sent, err
		}
		sent = append(sent, m)
	}
	return sent, nil
}

func rcCompact(ctx context.Context, w *rcWorld) (rolelease.RetentionDescriptor, error) {
	synctest.Sleep(rolelease.ExpiryWindow)
	for range 2 {
		if _, err := w.expire(ctx, recProject); err != nil {
			return rolelease.RetentionDescriptor{}, err
		}
	}
	synctest.Sleep(rolelease.EvidenceWindow + time.Second)
	if _, err := w.post(ctx, s2Bravo); err != nil {
		return rolelease.RetentionDescriptor{}, err
	}
	if err := w.compact(ctx, recProject); err != nil {
		return rolelease.RetentionDescriptor{}, err
	}
	d := w.state(recProject).Retention
	if d == nil {
		return rolelease.RetentionDescriptor{}, errors.New("the compaction installed no descriptor")
	}
	return *d, nil
}

func rcG1(impl rcImpl) error {
	return errors.Join(rcLostCopy(impl), rcTwoCallers(impl))
}

func rcTwoCallers(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		w.n++
		pub := fmt.Sprintf("pub-%d", w.n)
		own, err := w.postSend(ctx, rcSend(pub, recProject))
		if err != nil {
			return err
		}
		other, caller := rcSend(pub, recProject), rcSending(rcOther())
		other.Caller, other.OriginSubject, other.StatedSender = &caller, rcOriginOf(rcOther()), rcStranger
		theirs, err := w.postSend(ctx, other)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, rcNewStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		var problems []error
		for _, sent := range []struct {
			m      s2Msg
			caller rolelease.SendingCaller
		}{{own, *s3Caller()}, {theirs, caller}} {
			record, _, err := w.record(rolelease.AdmissionKey(w.gen, rolelease.SendKeyHash(sent.caller, pub)))
			problems = append(problems, err,
				s2Expect(record.State == rolelease.SendEnded && record.Answer != nil && record.Answer.Reason == rolelease.ReasonLost,
					"the record of %s's send of %s is %s with answer %+v, want ended lost", sent.caller.Session, pub, record.State, record.Answer),
				s2Expect(rcLostMarker(w.atReady, sent.m) != nil, "before serving no lost marker of %s's copy of %s at %d is stored", sent.caller.Session, pub, sent.m.seq))
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(append(problems,
			s2Expect(w.noticeCount(pub) == 2, "%d lost notices are stored for the two callers' records of %s, want two", w.noticeCount(pub), pub))...)
	})
}

func rcLostCopy(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, s3MailboxStream)
		var atReady rolelease.RoleSendAnswer
		var readyNotices int
		w.onReady = func() (err error) {
			readyNotices = w.noticeCount(m.pub)
			atReady, err = rcNoWrite(w, "the retry before serving", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		losses := w.actions(rolelease.RecoverLoss)
		marker := rcLostMarker(w.atReady, m)
		state := w.state(recProject)
		pending := state.Pending != nil && state.Pending.Notice != nil && state.Pending.Notice.PublicationID == m.pub &&
			state.Pending.Notice.Reason == rolelease.NoticeLost && state.Pending.Notice.Sequence == 0 && state.Pending.Notice.ReadState == rolelease.ReadUnknown
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		answer, err := rcNoWrite(w, "the retry after the lost notice", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		return errors.Join(err,
			s2Expect(len(losses) == 1 && losses[0].Lost != nil && losses[0].Lost.Sequence == m.seq, "the recovery decided %d losses %+v, want one for %s at %d", len(losses), losses, m.pub, m.seq),
			s3Answer(atReady, s3Unavailable()),
			s2Expect(readyNotices == 0, "readiness waited for %d notices of %s", readyNotices, m.pub),
			s2Expect(pending, "after serving the slot holds %+v, want the lost notice of %s with no sequence and unknown read state", state.Pending, m.pub),
			rcLossGap(w, m, marker),
			s2Notice(w.s2World, m, rolelease.ReadUnknown),
			s3Answer(answer, s3Lost()),
			s2Expect(rcDataCopies(w, m.pub) == 0, "the retry stored a copy of %s", m.pub),
		)
	})
}

func rcOldLossAnswersAtOnce(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := rcCommitLoss(ctx, w)
		if err != nil {
			return err
		}
		var atReady rolelease.RoleSendAnswer
		var notices int
		w.onReady = func() (err error) {
			notices = w.noticeCount(m.pub)
			atReady, err = w.retry(ctx, m.pub, rcSender())
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		return errors.Join(s3Answer(atReady, s3Lost()),
			s2Expect(notices == 0 && record.Decision.Origin == rolelease.LossOldRecord, "the retry met %d notices and a loss of origin %q, want none yet and the old-record rule's", notices, record.Decision.Origin))
	})
}

func rcEndedLost(ctx context.Context, w *rcWorld, served bool) (m s2Msg, withoutMarker leasetest.MailboxCut, err error) {
	first, err := w.post(ctx, recProject)
	if err != nil {
		return m, withoutMarker, err
	}
	if err := w.receive(ctx, first); err != nil {
		return m, withoutMarker, err
	}
	cut := w.mailbox.Cut()
	if m, err = w.post(ctx, recProject); err != nil {
		return m, withoutMarker, err
	}
	w.mailbox.Restore(cut, s3MailboxStream)
	withoutMarker = w.mailbox.Cut()
	if served {
		w.stop = func(step rolelease.OwedStep) bool { return step == rolelease.OwedInstall }
	} else {
		w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverReady }
	}
	if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
		return m, withoutMarker, fmt.Errorf("the first recovery before its crash, after serving %t, answers %v", served, err)
	}
	ended, err := w.recordAt(m.pub)
	switch {
	case err != nil:
		return m, withoutMarker, err
	case ended.State != rolelease.SendEnded || rcLostMarker(w.mailbox.Stored(), m) == nil:
		return m, withoutMarker, fmt.Errorf("the first recovery left %s %s with its lost marker stored %t", m.pub, ended.State, rcLostMarker(w.mailbox.Stored(), m) != nil)
	}
	return m, withoutMarker, nil
}

func rcDroppedLossMarker(impl rcImpl) error {
	var errs []error
	for _, run := range []struct {
		name   string
		served bool
		moves  uint64
	}{
		{"before-serving", false, 0},
		{"after-a-move", true, 1},
	} {
		errs = append(errs, rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, withoutMarker, err := rcEndedLost(ctx, w, run.served)
			if err != nil {
				return err
			}
			ended := w.gen
			w.mailbox.Restore(withoutMarker, s3MailboxStream)
			earlier := len(w.steps)
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			var restored int
			for _, s := range w.steps[earlier:] {
				if s.Action == rolelease.RecoverLossMarker && s.Publish != nil && s.Publish.MsgID == rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeLost) {
					restored++
				}
			}
			marker := rcLostMarker(w.atReady, m)
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			answer, err := rcNoWrite(w, "the retry after the lost notice", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
			return errors.Join(err,
				s2Expect(w.gen == ended+run.moves, "run %s: the later recovery serves generation %d, and the record ended in %d", run.name, w.gen, ended),
				s2Expect(restored == 1, "run %s: the later recovery stored %d lost markers of the ended %s, want one under its stable id", run.name, restored, m.pub),
				rcLossGap(w, m, marker),
				s2Expect(w.noticeCount(m.pub) == 1, "run %s: %d lost notices of %s are stored, want one", run.name, w.noticeCount(m.pub), m.pub),
				s2Notice(w.s2World, m, rolelease.ReadUnknown),
				s3Answer(answer, s3Lost()),
			)
		}))
	}
	return errors.Join(errs...)
}

func rcMoveBeforeLossNotice(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, _, err := rcEndedLost(ctx, w, true)
		if err != nil {
			return err
		}
		ended := w.gen
		if err := w.recover(ctx, false); err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		answer, err := rcNoWrite(w, "the retry after the lost notice", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		markers := rcCount(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool {
			return c.MsgID == rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeLost)
		})
		return errors.Join(err,
			s2Expect(w.gen == ended+1, "the move serves generation %d, and the record ended in %d", w.gen, ended),
			s2Expect(markers == 1, "%d lost markers of %s are stored, want one", markers, m.pub),
			s2Expect(w.noticeCount(m.pub) == 1, "%d lost notices of %s are stored, want one", w.noticeCount(m.pub), m.pub),
			s2Notice(w.s2World, m, rolelease.ReadUnknown),
			s3Answer(answer, s3Lost()),
		)
	})
}

func rcG2(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		var early []s2Msg
		for range 2 {
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			if err := w.receive(ctx, m); err != nil {
				return err
			}
			early = append(early, m)
		}
		cut := w.mailbox.Cut()
		for range 2 {
			received, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			if err := w.receive(ctx, received); err != nil {
				return err
			}
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		bravo, err := w.post(ctx, s2Bravo)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, s2Bravo); err != nil {
			return err
		}
		before := w.state(s2Bravo)
		old, _ := w.leases.Peek(m.key)
		w.mailbox.Restore(cut, rcNewStream)
		var infra, bravoState rolelease.ProjectState
		w.onReady = func() error {
			infra, bravoState = w.state(recProject), w.state(s2Bravo)
			return nil
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		tail := w.basis.Tail
		_, indexed := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, m.seq))
		marker := rcLostMarker(w.atReady, m)
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		next, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		delivery, err := rolelease.DeliverCopy(w.lease(), next.copy, w.recordOf(next.copy))
		if err := w.receive(ctx, next); err != nil {
			return err
		}
		_, _, settle := rolelease.SettleSendRecord(m.key, old, w.lease(), &next.copy)
		return errors.Join(err,
			s2Expect(tail == early[1].seq, "the recovered tail is %d, want %d", tail, early[1].seq),
			s2Expect(before.Floor == bravo.seq && infra.Handled == tail && infra.Floor == 0 && bravoState.Handled == 0 && bravoState.Floor == tail,
				"the clamps give INFRA handled %d floor %d and BRAVO handled %d floor %d; want handled %d floor 0 and handled 0 floor %d, each clamped on its own", infra.Handled, infra.Floor, bravoState.Handled, bravoState.Floor, tail, tail),
			s2Expect(m.seq > tail && !indexed, "the old coordinate %d of %s keeps an index key in generation %d", m.seq, m.pub, w.gen),
			rcLossGap(w, m, marker),
			s2Expect(next.seq == m.seq, "the new copy is at %d, want the reused sequence %d", next.seq, m.seq),
			s2Expect(delivery.Data, "the new-history copy at the old coordinate %d is not delivered as data", next.seq),
			s2Expect(errors.Is(settle, rolelease.ErrRecordState), "the old stored record of %s settles over the new copy at its reused sequence %d: %v", m.pub, m.seq, settle),
		)
	})
}

func rcG3(impl rcImpl) error {
	var errs []error
	for _, run := range []struct {
		name   string
		stream string
	}{{"kept-identity", s3MailboxStream}, {"new-identity", rcNewStream}} {
		errs = append(errs, rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			refused, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			if run.stream != s3MailboxStream {
				w.mailbox.Restore(w.mailbox.Cut(), run.stream)
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			record, err := w.recordAt(m.pub)
			if err != nil {
				return err
			}
			index, _ := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, m.seq))
			forwardEntry, _ := w.leases.Peek(rolelease.ForwardKey(w.gen))
			forward, ferr := rolelease.DecodeForwardRecord(rolelease.ForwardKey(w.gen), forwardEntry.Value)
			answer, aerr := rcNoWrite(w, "the retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
			state := w.state(recProject)
			receiptErr := w.receive(ctx, m)
			settled, serr := w.recordAt(m.pub)
			if err := w.mailbox.Delete(m.seq); err != nil {
				return err
			}
			swept, rerr := w.receipt(ctx, w.req(m), false)
			install, ierr := w.refuse(ctx, w.req(refused), false)
			var committed rolelease.PendingRefusal
			if p := w.state(recProject).Pending; p != nil && p.Refusal != nil {
				committed = *p.Refusal
			}
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			return errors.Join(ferr, aerr, receiptErr, serr, rerr, ierr,
				s2Outcome("the refusal of a copy that survived the recovery", install, rolelease.ReceiptRefusalInstalled),
				s2Expect(committed.StreamID == s3MailboxStream, "run %s: the refusal of the surviving copy %d commits stream %s, want the identity stored with it %s", run.name, refused.seq, committed.StreamID, s3MailboxStream),
				s2DeadLetterOf(w.s2World, refused, s3MailboxStream),
				s2Expect(len(w.actions(rolelease.RecoverLoss)) == 0 && w.markerCount(recProject) == 0 && w.noticeCount(m.pub) == 0,
					"run %s: the recovery stored %d markers and %d notices and chose %d losses for a record whose exact copy survives", run.name, w.markerCount(recProject), w.noticeCount(m.pub), len(w.actions(rolelease.RecoverLoss))),
				s2Expect(record.State == rolelease.SendStored && record.Copy != nil && record.Copy.StreamID == s3MailboxStream && record.Copy.Sequence == m.seq && record.Copy.StoredAt.Equal(m.copy.StoredAt),
					"run %s: the record of %s is %s with copy %+v, want stored at %d under the identity stored with its copy", run.name, m.pub, record.State, record.Copy, m.seq),
				s2Expect(record.ReadUnknown, "run %s: the copied unsettled record of %s keeps no read_state unknown", run.name, m.pub),
				s2Expect(index.Value != nil, "run %s: the copied stored record has no index key", run.name),
				s2Expect(state.StreamID == run.stream, "run %s: the project's coordinates name stream %s, not the current %s", run.name, state.StreamID, run.stream),
				s3Answer(answer, s3StoredAnswer()),
				s2Expect(forward.Barrier.Equal(w.basis.Start) && !forward.Switched(), "run %s: fwd.%d holds barrier %s, want the recovery start %s", run.name, w.gen, forward.Barrier, w.basis.Start),
				s2Expect(settled.State == rolelease.SendSettled, "run %s: after its receipt the record of %s is %s, not settled", run.name, m.pub, settled.State),
				s2Outcome("the receipt again after the sweep removed the copy", swept, rolelease.ReceiptSettled),
			)
		}))
	}
	return errors.Join(errs...)
}

func rcG4(impl rcImpl) error {
	direct := rcRebuiltRun(impl, "direct", s3Origin, rolelease.RouteDirect)
	forwarded := rcRebuiltRun(impl, "forwarded", rcListenerOrigin, rolelease.RouteListener)
	converted := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		w.n++
		pub := fmt.Sprintf("pub-%d", w.n)
		send := rcSend(pub, recProject)
		w.ids[pub] = rolelease.SendKeyHash(*send.Caller, pub)
		record, _, err := rolelease.AdmitSend(send, s3NewAt(rolelease.AdmissionKey(w.gen, w.ids[pub]), send), s3Selected())
		if err != nil {
			return err
		}
		publish, err := rolelease.SendCopy(record, s3MailboxStream, w.lastOn(ctx, w.mailbox, s2Subject(recProject)))
		if err != nil {
			return err
		}
		selected := rolelease.SelectedAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recHolder()}
		if publish.Body, err = rolelease.EncodeStoredRoleCopy([]byte(rcEnvelope), rolelease.StoredRoleWrapper{
			PublicationID: pub, Role: recRole, Project: recProject, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
			Caller: s3Caller(), Answer: selected,
		}); err != nil {
			return err
		}
		if _, err := w.mailbox.Publish(ctx, publish); err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		rebuilt, err := w.recordAt(pub)
		if err != nil {
			return err
		}
		answer, err := rcFirstReply(w, w.byPub[pub], "the wrapper's caller's retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, pub, rcSender()) })
		return errors.Join(err,
			s2Expect(rebuilt.Path == rolelease.PathCanonical && rebuilt.Answer != nil && rebuilt.Answer.Holder != nil && *rebuilt.Answer.Holder == *selected.Holder && rebuilt.Answer.Outcome == selected.Outcome,
				"the record rebuilt from a converted copy holds answer %+v, want the wrapper's %+v", rebuilt.Answer, selected),
			s3Answer(answer, rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeDelivered, Holder: recHolder()}),
		)
	})
	return errors.Join(direct, forwarded, rcG4Imported(impl), converted)
}

func (w *rcWorld) answeredAt(pub string, want time.Time, when string) error {
	record, err := w.recordAt(pub)
	return errors.Join(err, s2Expect(record.AnsweredAt.Equal(want), "%s the record of %s counts as answered from %s, want still %s", when, pub, record.AnsweredAt, want))
}

func rcRebuiltRun(impl rcImpl, name, origin string, route rolelease.SenderRoute) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		cut := w.leases.Cut()
		w.n++
		send := rcSend(fmt.Sprintf("pub-%d", w.n), recProject)
		send.OriginSubject, send.Route = origin, route
		m, err := w.postSend(ctx, send)
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		w.onReady = func() error {
			synctest.Sleep(time.Hour)
			return nil
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		w.onReady = nil
		ended := time.Now()
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		key := rolelease.AdmissionKey(w.gen, rolelease.SendKeyHash(*s3Caller(), m.pub))
		index, _ := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, m.seq))
		entry, ierr := rolelease.DecodeIndexEntry(index.Key, index.Value)
		own, oerr := rcFirstReply(w, key, "the wrapper's caller's retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		other, xerr := w.retry(ctx, m.pub, rcOther())
		quiet, qerr := w.retryAs(ctx, m.pub, rcQuietSession(), "")
		otherRecord, _, orerr := w.record(rolelease.AdmissionKey(w.gen, rolelease.SendKeyHash(rcSending(rcOther()), m.pub)))
		quietRecord, _, qrerr := w.record(rolelease.AdmissionKey(w.gen, rolelease.SendKeyHash(rcSending(rcQuietSession()), m.pub)))
		after, aerr := w.recordAt(m.pub)
		return errors.Join(ierr, oerr, xerr, qerr, orerr, qrerr, aerr,
			s2Expect(record.State == rolelease.SendStored && record.Copy != nil && record.Copy.Sequence == m.seq && record.Copy.StoredAt.Equal(m.copy.StoredAt) && record.Copy.StreamID == s3MailboxStream,
				"run %s: the rebuilt record of %s is %s with copy %+v, want stored at the copy's exact sequence and time", name, m.pub, record.State, record.Copy),
			s2Expect(record.Caller != nil && *record.Caller == *s3Caller() && record.Anchor == nil, "run %s: the rebuilt record keeps caller %+v and anchor %+v, want the wrapper's caller", name, record.Caller, record.Anchor),
			s2Expect(record.Answer != nil && *record.Answer == s3Selected() && record.StatedSender == recSender && record.ReadUnknown, "run %s: the rebuilt record holds answer %+v, stated sender %q and read_state unknown %v", name, record.Answer, record.StatedSender, record.ReadUnknown),
			s2Expect(record.OriginSubject == origin && s2Header(m.copy, native.HeaderOriginSubject) == origin,
				"run %s: the rebuilt record's origin_subject is %q, want the copy's Envoy-Origin-Subject %q", name, record.OriginSubject, s2Header(m.copy, native.HeaderOriginSubject)),
			s2Expect(entry.Admission == key, "run %s: the rebuilt record's index names %q, want the wrapper's caller's key %q", name, entry.Admission, key),
			s3Answer(own, s3StoredAnswer()),
			s3Answer(other, s3StoredAnswer()),
			s3Answer(quiet, s3StoredAnswer()),
			s2Expect(otherRecord.Caller != nil && *otherRecord.Caller == rcSending(rcOther()) && quietRecord.Caller != nil && *quietRecord.Caller == rcSending(rcQuietSession()),
				"run %s: the other sessions' sends made records with callers %+v and %+v, want each a send of its own", name, otherRecord.Caller, quietRecord.Caller),
			s2Expect(record.AnsweredAt.Equal(ended) && !record.Rebuilt, "run %s: the rebuilt record counts as answered from %s, rebuilt %t; want the end of its recovery at %s", name, record.AnsweredAt, record.Rebuilt, ended),
			s2Expect(reflect.DeepEqual(after, record), "run %s: the rebuilt record changed from %+v to %+v", name, record, after),
			w.recover(ctx, true), w.answeredAt(m.pub, ended, "after a later recovery"),
		)
	})
}

func rcPlantOwn(ctx context.Context, w *rcWorld, generation uint64, pub string) error {
	send := rcSend(pub, recProject)
	_, batch, err := rolelease.AdmitRefusal(send, s3NewIn(w.leases, rolelease.AdmissionKey(generation, rolelease.SendKeyHash(*s3Caller(), pub)), send), nil,
		rolelease.SelectedAnswer{Outcome: rolelease.OutcomeRefused, Reason: rolelease.ReasonSenderMismatch})
	if err != nil {
		return err
	}
	return w.apply(ctx, &batch)
}

func rcG4Imported(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		older, _, err := w.postImported(ctx, recProject, s3Origin, recSender)
		if err != nil {
			return err
		}
		olderKey := rolelease.AdmissionKey(rcFrom, rolelease.SendKeyHash(*s3Caller(), older.pub))
		if err := rcPlantOwn(ctx, w, rcFrom, older.pub); err != nil {
			return err
		}
		if _, err := w.answerRecord(ctx, olderKey, []string{recProject}); err != nil {
			return err
		}
		cut := w.leases.Cut()
		m, anchor, err := w.postImported(ctx, recProject, s3Origin, recSender)
		if err != nil {
			return err
		}
		forwarded, _, err := w.postImported(ctx, recProject, rcListenerOrigin, recSender)
		if err != nil {
			return err
		}
		quiet, _, err := w.postImported(ctx, recProject, s3Origin, "")
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		forwardedRecord, err := w.recordAt(forwarded.pub)
		if err != nil {
			return err
		}
		noProject := rcSender()
		noProject.Projects = []string{s2Bravo}
		var answers []rolelease.RoleSendAnswer
		var problems []error
		for _, ask := range []struct {
			what   string
			pub    string
			caller rolelease.VerifiedCaller
			stated string
		}{
			{"session S's same-id send", m.pub, rcSender(), recSender},
			{"Dispatch's same-id send", m.pub, rcDispatch(), recSender},
			{"session S's same-id send of the forwarded copy", forwarded.pub, rcSender(), recSender},
			{"session S's same-id send after the record's project left its projects", m.pub, noProject, recSender},
			{"Dispatch's same-id send over the wrapper that states no sender", quiet.pub, rcDispatch(), ""},
		} {
			run := func() (rolelease.RoleSendAnswer, error) { return w.retryAs(ctx, ask.pub, ask.caller, ask.stated) }
			var answer rolelease.RoleSendAnswer
			var err error
			if slices.Contains(ask.caller.Projects, recProject) {
				answer, err = rcFirstReply(w, w.byPub[ask.pub], ask.what, run)
			} else {
				answer, err = rcNoWrite(w, ask.what, run)
			}
			answers, problems = append(answers, answer), append(problems, err)
		}
		stranger, terr := w.retry(ctx, m.pub, rcOther())
		digest, derr := w.retryAs(ctx, forwarded.pub, rcSender(), "")
		session, serr := w.retryAs(ctx, quiet.pub, rcQuietSession(), "")
		owned := func(caller rolelease.VerifiedCaller, pub string) bool {
			r, _, err := w.record(rolelease.AdmissionKey(w.gen, rolelease.SendKeyHash(rcSending(caller), pub)))
			return err == nil && r.Caller != nil && *r.Caller == rcSending(caller)
		}
		problems = append(problems, terr, derr, serr, rcPlantOwn(ctx, w, w.gen, m.pub))
		own, oerr := rcFirstReply(w, rolelease.AdmissionKey(w.gen, rolelease.SendKeyHash(*s3Caller(), m.pub)), "session S's send once its own key holds a record", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		ownOlder, olerr := rcFirstReply(w, olderKey, "session S's send whose own answered record lies in an older generation", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, older.pub, rcSender()) })
		after, aerr := w.recordAt(m.pub)
		forbidden := rolelease.RoleSendAnswer{Outcome: rolelease.OutcomeRefused, Reason: string(rolelease.ReasonForbiddenCaller)}
		answered := !record.AnsweredAt.IsZero() && !record.Rebuilt
		return errors.Join(append(problems, oerr, olerr, aerr,
			s2Expect(record.State == rolelease.SendStored && record.Caller == nil && record.Anchor != nil && *record.Anchor == anchor && record.OriginSubject == s3Origin,
				"the record rebuilt from the imported wrapper keeps caller %+v, anchor %+v and origin_subject %q", record.Caller, record.Anchor, record.OriginSubject),
			s2Expect(forwardedRecord.Caller == nil && forwardedRecord.OriginSubject == rcListenerOrigin && s2Header(forwarded.copy, native.HeaderOriginSubject) == rcListenerOrigin,
				"the record rebuilt from the forwarded imported copy keeps caller %+v and origin_subject %q, want the listener's %q", forwardedRecord.Caller, forwardedRecord.OriginSubject, rcListenerOrigin),
			s3Answer(answers[0], s3StoredAnswer()),
			s3Answer(answers[1], s3StoredAnswer()),
			s3Answer(answers[2], s3StoredAnswer()),
			s3Answer(answers[3], forbidden),
			s3Answer(answers[4], s3StoredAnswer()),
			s3Answer(stranger, s3StoredAnswer()),
			s3Answer(digest, s3StoredAnswer()),
			s3Answer(session, s3StoredAnswer()),
			s2Expect(owned(rcOther(), m.pub) && owned(rcSender(), forwarded.pub) && owned(rcQuietSession(), quiet.pub),
				"session T's send, session S's send with another digest and a session's send over the wrapper that states no sender did not each make a record of its own"),
			s3Answer(own, rcMismatch()),
			s3Answer(ownOlder, rcMismatch()),
			s2Expect(answered, "the rebuilt imported record counts as answered from %s, rebuilt %t; want the recovery's end", record.AnsweredAt, record.Rebuilt),
			s2Expect(reflect.DeepEqual(after, record), "the imported record changed from %+v to %+v", record, after),
		)...)
	})
}

func rcG5(impl rcImpl) error {
	recreated := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, m); err != nil {
			return err
		}
		b, err := w.post(ctx, s2Bravo)
		if err != nil {
			return err
		}
		w.leases.Recreate()
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		lease := w.lease()
		if lease.Active == nil {
			return fmt.Errorf("the recovery left no Active lease of %s in generation %d", recRole, w.gen)
		}
		route, err := rolelease.DecideSendRoute(w.read(), rolelease.NoLeaseCall{}, false)
		var problems []error
		for _, project := range []string{recProject, s2Bravo} {
			state, ok := lease.Active.Projects[project]
			problems = append(problems, s2Expect(ok && state.Handled == 0 && state.Floor == 0 && state.ExposedThrough == 0 && state.UncertainThrough == 0 && state.StreamID == s3MailboxStream,
				"the recovered project %s holds %+v, want vacant state with no progress", project, state))
		}
		for _, sent := range []s2Msg{m, b} {
			record, err := w.recordAt(sent.pub)
			problems = append(problems, err, s2Expect(record.State == rolelease.SendStored && record.ReadUnknown, "the copy of %s has no rebuilt stored record", sent.pub))
		}
		first := rolelease.RecoveryAction("")
		if len(w.steps) > 0 {
			first = w.steps[0].Action
		}
		return errors.Join(append(problems, err,
			s2Expect(lease.Active != nil && lease.Active.Holder == nil && lease.Active.Pair == leasetest.Pair(w.gen, 0), "the recovered lease holds %+v, want a vacant lease at the first pair of generation %d", lease.Active, w.gen),
			s2Expect(first == rolelease.RecoverGuard, "the recovery's first step is %q, want the guard that closes the role's old path", first),
			s2Expect(route.Route == rolelease.RouteCanonical, "the recovered role routes %q, not to its canonical mailbox", route.Route),
		)...)
	})
	lacking := rcRun(impl, rolelease.Lease{Generation: s3Gen, Role: recRole, Active: &rolelease.Active{
		Holder: s2Lease(true).Active.Holder, Pair: leasetest.Pair(s3Gen, 1), Side: rolelease.SideRoleService,
		Projects: map[string]rolelease.ProjectState{recProject: {StreamID: s3MailboxStream}},
	}}, func(ctx context.Context, w *rcWorld) error {
		cut := w.leases.Cut()
		b1, err := w.post(ctx, s2Bravo)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, b1); err != nil {
			return err
		}
		b2, err := w.post(ctx, s2Bravo)
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		lease := w.lease()
		state, ok := lease.Active.Projects[s2Bravo]
		var problems []error
		for _, sent := range []s2Msg{b1, b2} {
			record, err := w.recordAt(sent.pub)
			problems = append(problems, err, s2Expect(record.State == rolelease.SendStored && record.ReadUnknown, "the copy of %s has no rebuilt stored record", sent.pub))
		}
		return errors.Join(append(problems,
			s2Expect(ok && state.Handled == 0 && state.Floor == 0 && state.StreamID == s3MailboxStream, "the later project's state is %+v, want created with no progress", state),
			s2Expect(lease.Active.Holder != nil && lease.Active.Holder.Session == s2Holder, "the restored holder is %+v", lease.Active.Holder),
		)...)
	})
	return errors.Join(recreated, lacking)
}

func rcG6(impl rcImpl) error {
	return errors.Join(
		rcExpiryEvidence(impl),
		rcRefusalEvidence(impl, true, s2RefusalKind), rcRefusalEvidence(impl, false, s2RefusalKind),
		rcRefusalEvidence(impl, true, native.AgentInputRefused), rcRefusalEvidence(impl, false, native.AgentInputRefused),
		rcRefusalBeforeExpired(impl),
	)
}

func rcExpiryEvidence(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		committed, err := rcExpireOnly(ctx, w, m)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, s3MailboxStream)
		var readySlot *rolelease.PendingSlot
		var readyFloor uint64
		var readyNotices int
		w.onReady = func() error {
			readySlot, readyFloor, readyNotices = w.state(recProject).Pending, w.state(recProject).Floor, w.noticeCount(m.pub)
			return nil
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		var lost []rolelease.MailboxCopy
		for _, c := range w.atReady {
			if c.Subject == s2Subject(recProject) && s2Header(c, native.HeaderGapKind) == native.GapKindLost && c.Sequence > w.basis.Tail {
				lost = append(lost, c)
			}
		}
		if len(lost) != 1 {
			return fmt.Errorf("before serving the current history holds %d lost markers, want one for %s", len(lost), m.pub)
		}
		evidence := readySlot != nil && readySlot.Notice != nil && readySlot.Notice.Sequence == lost[0].Sequence && readySlot.Notice.Nonce == committed.Nonce &&
			readySlot.Notice.Reason == rolelease.NoticeExpired && readySlot.Notice.ReadState == committed.ReadState && readyFloor == lost[0].Sequence
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		c, body, ok := w.noticeOf(m.pub)
		expired := rcCount(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool { return s2Header(c, native.HeaderGapKind) == native.GapKindExpired })
		answer, aerr := rcNoWrite(w, "the retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		return errors.Join(aerr,
			s2Expect(evidence, "before serving the slot holds %+v at floor %d, want the committed expiry recording the marker at %d", readySlot, readyFloor, lost[0].Sequence),
			s2Expect(readyNotices == 0, "readiness waited for %d notices of %s", readyNotices, m.pub),
			s2Expect(ok && w.noticeCount(m.pub) == 1 && c.MsgID == rolelease.NoticeMsgID(m.pub, committed.Nonce) && body["read_state"] == string(committed.ReadState),
				"the notices of %s are %d, the first %s with read_state %q; want one under %s with the frozen %q", m.pub, w.noticeCount(m.pub), c.MsgID, body["read_state"], rolelease.NoticeMsgID(m.pub, committed.Nonce), committed.ReadState),
			s2Expect(expired == 0 && w.markerCount(recProject) == 1, "the ordinary pass stored %d expiry markers and %d markers in all, want only the one lost marker", expired, w.markerCount(recProject)),
			s2Expect(w.state(recProject).Pending == nil && record.State == rolelease.SendSettled, "after the ordinary pass the slot holds %+v and the record is %s", w.state(recProject).Pending, record.State),
			s2Expect(len(w.actions(rolelease.RecoverLoss)) == 0, "the recovery decided a loss over the pending expiry"),
			s3Answer(answer, s3StoredAnswer()),
		)
	})
}

func rcG8(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		cut := w.leases.Cut()
		if err := w.receive(ctx, m); err != nil {
			return err
		}
		if err := w.mailbox.Delete(m.seq); err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		answer, err := rcNoWrite(w, "the retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		return errors.Join(err,
			s2Expect(len(w.actions(rolelease.RecoverLoss)) == 1, "the recovery decided %d losses, want one", len(w.actions(rolelease.RecoverLoss))),
			s2Notice(w.s2World, m, rolelease.ReadUnknown),
			s3Answer(answer, s3Lost()),
		)
	})
}

func rcG9(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, m); err != nil {
			return err
		}
		w.leases.Recreate()
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(
			s2Expect(record.State == rolelease.SendStored && record.ReadUnknown, "the record rebuilt from the handled copy is %s with read_state unknown %v", record.State, record.ReadUnknown),
			s2Notice(w.s2World, m, rolelease.ReadUnknown),
		)
	})
}

func rcG10(impl rcImpl) error {
	closes := func(name string, plant func(ctx context.Context, w *rcWorld) (uint64, error)) error {
		return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			if _, err := w.post(ctx, recProject); err != nil {
				return err
			}
			seq, err := plant(ctx, w)
			if err != nil {
				return err
			}
			if _, err := w.post(ctx, recProject); err != nil {
				return err
			}
			err = w.recover(ctx, true)
			read, rerr := w.obj.Read(ctx)
			held := w.lease().Undecided
			return errors.Join(err, rerr,
				s2Expect(held != nil && held.Sequence == seq, "%s: the recovery left the mark %+v, want one at the bad wrapper %d", name, held, seq),
				s2Expect(read.Body.State == rolelease.GenerationServing, "%s: one bad copy holds back the generation, which is %s", name, read.Body.State),
			)
		})
	}
	undecodable := closes("undecodable", func(ctx context.Context, w *rcWorld) (uint64, error) {
		published, err := w.mailbox.Publish(ctx, rolelease.Publish{Subject: s2Subject(recProject), MsgID: "role-copy:" + keyHash64, PublicationID: "pub-bad", Body: []byte(`{"envelope":{}}`)})
		return published.Sequence, err
	})
	unattributable := closes("unattributable", func(ctx context.Context, w *rcWorld) (uint64, error) {
		body, err := rolelease.EncodeStoredRoleCopy([]byte(rcEnvelope), rolelease.StoredRoleWrapper{
			PublicationID: "pub-other", Role: "INFRA.other", Project: recProject, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
			Caller: s3Caller(), Answer: rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored},
		})
		if err != nil {
			return 0, err
		}
		published, err := w.mailbox.Publish(ctx, rolelease.Publish{Subject: s2Subject(recProject), MsgID: "role-copy:" + keyHash64, PublicationID: "pub-other", Body: body})
		return published.Sequence, err
	})
	return errors.Join(undecodable, unattributable)
}

func rcG11(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if _, err := rcPosts(ctx, w, recProject, 2); err != nil {
			return err
		}
		old, err := rcCompact(ctx, w)
		if err != nil {
			return err
		}
		notices := len(w.notices(rolelease.WriteSenderNotice))
		w.mailbox.Restore(w.mailbox.Cut(), rcNewStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		d := w.state(recProject).Retention
		want, err := native.GapRangeDigest(s2Subject(recProject), rcNewStream, old.From, old.Through)
		return errors.Join(err,
			s2Expect(old.Through <= w.basis.Tail, "the descriptor (%d, %d] does not end at or below the tail %d", old.From, old.Through, w.basis.Tail),
			s2Expect(d != nil && d.From == old.From && d.Through == old.Through && d.StreamID == rcNewStream && d.RangeID == want,
				"the descriptor is %+v, want (%d, %d] under the current stream %s with range id %s", d, old.From, old.Through, rcNewStream, want),
			s2Expect(len(w.actions(rolelease.RecoverRange)) == 0 && len(w.notices(rolelease.WriteSenderNotice)) == notices, "the recovery stored a range marker or a sender notice for a descriptor below the tail"),
		)
	})
}

func rcAboveTail(impl rcImpl, crash bool) error {
	return rcAboveTailWithIntervening(impl, crash, false)
}

func rcAboveTailWithIntervening(impl rcImpl, crash, intervening bool) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		sent, err := rcPosts(ctx, w, recProject, 2)
		if err != nil {
			return err
		}
		if _, err := w.post(ctx, s2Bravo); err != nil {
			return err
		}
		info, err := w.mailbox.Info(ctx)
		if err != nil {
			return err
		}
		tail := info.LastSequence
		cut := w.mailbox.Cut()
		old, err := rcCompact(ctx, w)
		if err != nil {
			return err
		}
		notices := len(w.notices(rolelease.WriteSenderNotice))
		descriptors := len(w.journal.Descriptors())
		w.mailbox.Restore(cut, rcNewStream)
		var original *rolelease.MailboxCopy
		if crash {
			w.mailbox.LoseNextAnswer()
			w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverRebase }
			if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
				return fmt.Errorf("the recovery before its crash answers %v", err)
			}
			for _, c := range w.mailbox.Stored() {
				if c.Subject == s2Subject(recProject) && s2Header(c, native.HeaderGapKind) == native.GapKindLost {
					original = &c
				}
			}
			if original == nil {
				return errors.New("the lost acknowledgement stored no descriptor marker")
			}
			if intervening {
				if err := w.markers(ctx, recProject, 1); err != nil {
					return err
				}
			}
			ranges := w.actions(rolelease.RecoverRange)
			if len(ranges) != 1 || ranges[0].Publish == nil {
				return fmt.Errorf("the crashed recovery made %d range publications, want one", len(ranges))
			}
			retry, err := w.impl.bindGap(*ranges[0].Publish, w.lastOn(ctx, w.mailbox, original.Subject))
			if err != nil {
				return err
			}
			published, err := w.mailbox.Publish(ctx, retry)
			if err != nil || !published.Duplicate || published.Sequence != original.Sequence {
				return fmt.Errorf("the rebound descriptor marker retry answers %+v %v, want the original sequence %d", published, err, original.Sequence)
			}
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		ranges := rcCount(w.mailbox.Stored(), func(c rolelease.MailboxCopy) bool {
			return c.Subject == s2Subject(recProject) && s2Header(c, native.HeaderGapKind) == native.GapKindLost
		})
		var marker *rolelease.MailboxCopy
		for _, c := range w.atReady {
			if c.Subject == s2Subject(recProject) && s2Header(c, native.HeaderGapKind) == native.GapKindLost {
				marker = &c
			}
		}
		if marker == nil {
			return errors.New("before serving no lost marker stands for the descriptor above the tail")
		}
		d := w.state(recProject).Retention
		from := min(old.From, tail)
		want, err := native.GapRangeDigest(s2Subject(recProject), rcNewStream, from, marker.Sequence)
		if err != nil {
			return err
		}
		var problems []error
		problems = append(problems, s2GapFrame(*marker, sent[1].seq, native.GapKindLost, marker.Sequence))
		if original != nil {
			problems = append(problems, s2Expect(reflect.DeepEqual(*original, *marker),
				"the retried marker changed from %+v to %+v", *original, *marker))
			if intervening {
				problems = append(problems, s2Expect(w.basis.Tail > marker.Sequence && d != nil && d.Through == marker.Sequence,
					"the descriptor is %+v after the retry tail %d passed marker %d", d, w.basis.Tail, marker.Sequence))
			}
		}
		for _, m := range sent {
			delivery, err := rolelease.DeliverCopy(w.lease(), m.copy, w.recordOf(m.copy))
			problems = append(problems, err, s2Expect(!delivery.Data, "the restored original %d inside the descriptor is delivered as data", m.seq))
		}
		predecessor := w.lastOn(ctx, w.mailbox, s2Subject(recProject))
		next, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		delivery, err := rolelease.DeliverCopy(w.lease(), next.copy, w.recordOf(next.copy))
		return errors.Join(append(problems, err,
			s2Expect(old.Through > tail && marker.Sequence > tail, "the descriptor ends at %d and the marker is at %d, against the tail %d", old.Through, marker.Sequence, tail),
			s2Expect(ranges == 1, "%d lost markers stand for the descriptor, want one", ranges),
			s2Expect(s2Header(*marker, native.HeaderNatsTTL) == native.RoleCopyTTL, "the stored range-loss marker carries %+v, want Nats-TTL never", marker.Headers),
			s2Expect(d != nil && d.From == from && d.Through == marker.Sequence && d.StreamID == rcNewStream && d.RangeID == want,
				"the descriptor is %+v, want (%d, %d] under %s with range id %s", d, from, marker.Sequence, rcNewStream, want),
			s2Expect(len(w.journal.Descriptors()) == descriptors+1, "%d descriptor writes landed in the recovery, want one", len(w.journal.Descriptors())-descriptors),
			s2Expect(len(w.notices(rolelease.WriteSenderNotice)) == notices, "the recovery sent a sender notice for compacted messages"),
			s2Expect(s2Header(next.copy, native.HeaderRolePredecessor) == native.FormatSequence(predecessor) && delivery.Data &&
				(intervening || predecessor == marker.Sequence && delivery.Gap != nil),
				"the new copy follows %s with delivery %+v, want predecessor %d and the descriptor gap immediately after its marker", s2Header(next.copy, native.HeaderRolePredecessor), delivery, predecessor),
		)...)
	})
}

func rcG15(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		cut := w.leases.Cut()
		if err := w.takeOver(ctx, rcFormer, "proc-b", 2); err != nil {
			return err
		}
		former := w.lease().Active.Pair
		w.n++
		pub := fmt.Sprintf("pub-%d", w.n)
		w.ids[pub] = s3ID(w.n)
		lost, err := w.retry(ctx, pub, rcDaemon())
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		w.presence.Heartbeat(s2Holder, s2Proc, time.Now())
		fresh, err := w.retry(ctx, pub, rcDaemon())
		if err != nil {
			return err
		}
		claim, err := rolelease.DecideClaim(ctx, w.read(), claimIn(rolelease.ClaimRequest{
			Session: rcFormer, ClientInstanceID: "proc-b", Projects: []string{recProject, s2Bravo},
			Mode: rolelease.ClaimHard, Coordinator: true, IfPair: &former,
		}, 2), w.presence, rolelease.MarkEvidence{}, time.Now(), false)
		return errors.Join(err,
			s2Expect(lost.Outcome == rolelease.OutcomeRefused && lost.Reason == string(rolelease.ReasonHolderLapsed), "the send before the recovery answers %+v, want the refusal that the recovery loses", lost),
			s3Answer(fresh, s3StoredAnswer()),
			s2Expect(rcDataCopies(w, pub) == 1, "the fresh decision stored %d copies of %s", rcDataCopies(w, pub), pub),
			s2Expect(claim.Outcome == rolelease.ClaimConditionFailed && claim.Write == nil, "a claim with the former holder's pair %+v answers %q", former, claim.Outcome),
		)
	})
}

func rcRefused(ctx context.Context, w *rcWorld, m s2Msg) (rolelease.PendingRefusal, error) {
	d, err := w.refuse(ctx, w.req(m), false)
	if err := s2Installed(w.s2World, d, err, m); err != nil {
		return rolelease.PendingRefusal{}, err
	}
	return *w.state(m.project).Pending.Refusal, nil
}

func rcDeadLetter(ctx context.Context, w *rcWorld, refusal rolelease.PendingRefusal) error {
	p, err := rolelease.RefusalDeadLetter(w.deadLetterInput(recProject, refusal), w.lastOn(ctx, w.notes, s2DeadLetterSubject(recProject)))
	if err != nil {
		return err
	}
	_, err = w.notes.Publish(ctx, p)
	return err
}

func rcRefusalEvidence(impl rcImpl, recorded bool, reason string) error {
	run := map[bool]string{true: "crash-after-the-dead-letter-record", false: "crash-before-the-dead-letter-record"}[recorded]
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		w.refusalReason = reason
		var cut leasetest.MailboxCut
		for _, n := range []int{10, 4} {
			if n == 4 {
				cut = w.mailbox.Cut()
			}
			read, err := rcPosts(ctx, w, recProject, n)
			if err != nil {
				return err
			}
			for _, m := range read {
				if err := w.receive(ctx, m); err != nil {
					return err
				}
			}
		}
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		credits := w.credits
		committed, err := rcRefused(ctx, w, m)
		if err != nil {
			return err
		}
		dead := committed
		if !recorded {
			dead.StreamID = rcThirdStream
		}
		if err := rcDeadLetter(ctx, w, dead); err != nil {
			return err
		}
		later, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.mailbox.Restore(cut, rcNewStream)
		var ready *rolelease.PendingRefusal
		var readyHandled uint64
		var readyNotices int
		w.onReady = func() error {
			if s := w.state(recProject).Pending; s != nil {
				ready = s.Refusal
			}
			readyHandled, readyNotices = w.state(recProject).Handled, w.noticeCount(m.pub)
			return nil
		}
		w.stop = func(step rolelease.OwedStep) bool { return step == rolelease.OwedDrain }
		if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("run %s: the recovery answers %v, want it to wait on the drain of the refusal's slot", run, err)
		}
		evidence, lost := rcLostMarker(w.atReady, m), rcLostMarker(w.atReady, later)
		if evidence == nil || lost == nil {
			return fmt.Errorf("run %s: before serving the refusal's evidence marker is %v and the later copy's lost marker is %v", run, evidence, lost)
		}
		news, err := rcPosts(ctx, w, recProject, 3)
		if err != nil {
			return err
		}
		below, reused := news[0], news[2]
		if w.basis.Tail != 10 || m.seq != 15 || later.seq != 16 || evidence.Sequence != 11 || lost.Sequence != 12 || below.seq != 13 || reused.seq != 15 {
			return fmt.Errorf("run %s: the fixture holds T %d, the refused copy at %d, the later copy at %d, markers at %d and %d and new copies at %d and %d; want 10, 15, 16, 11, 12, 13 and 15",
				run, w.basis.Tail, m.seq, later.seq, evidence.Sequence, lost.Sequence, below.seq, reused.seq)
		}
		handled := w.state(recProject).Handled
		receipt, err := w.receipt(ctx, w.req(below), false)
		if err != nil {
			return err
		}
		waited := w.state(recProject).Handled == handled
		claimReq := w.inputReq(reused, "attempt-reused")
		claimReq.Binding.StreamID = rcNewStream
		claim, claimErr := w.claimInput(ctx, claimReq)
		delivery, deliverErr := w.impl.deliver(w.lease(), reused.copy, w.recordOf(reused.copy))
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		passed := w.state(recProject)
		if err := w.owedPass(ctx); err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		want := committed
		want.Evidence = rolelease.StreamPosition{StreamID: rcNewStream, Sequence: evidence.Sequence}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		var lostRefused []rolelease.RecoveryStep
		for _, s := range w.steps {
			if s.Lost != nil && s.Lost.Sequence == m.seq && s.Lost.StreamID == committed.StreamID {
				lostRefused = append(lostRefused, s)
			}
		}
		records := map[bool]int{true: 1, false: 2}[recorded]
		return errors.Join(deliverErr,
			rcLossGap(w, m, evidence),
			s2Expect(w.credits == credits, "run %s: the recovered refusal earned %d delivery credits", run, w.credits-credits),
			s2Expect(committed.StreamID == s3MailboxStream && committed.Subject == s2Subject(recProject), "run %s: the refusal committed stream %s and subject %s", run, committed.StreamID, committed.Subject),
			s2Expect(ready != nil && *ready == want, "run %s: before serving the slot holds %+v, want the committed refusal %+v with the evidence marker at %d", run, ready, want, evidence.Sequence),
			s2Expect(readyHandled <= w.basis.Tail && readyNotices == 0, "run %s: readiness waited for the refusal's pass: handled %d, %d notices", run, readyHandled, readyNotices),
			s2Expect(evidence.Sequence < lost.Sequence, "run %s: the refusal's evidence marker is at %d after the later copy's lost marker at %d", run, evidence.Sequence, lost.Sequence),
			s2Expect(passed.Pending == nil && passed.Handled == evidence.Sequence, "run %s: after the refusal's pass the slot holds %+v and handled is %d, want it cleared at the marker %d, not the old coordinate %d, below the later copy's marker %d",
				run, passed.Pending, passed.Handled, evidence.Sequence, m.seq, lost.Sequence),
			s2Expect(receipt.Outcome == rolelease.ReceiptRetry && waited, "run %s: a receipt of the copy at %d between the marker and the old sequence answers %q and moved handled: %t, want it to wait on the refusal", run, below.seq, receipt.Outcome, !waited),
			s2Input("the input claim of the copy at the refused copy's old sequence", claim, claimErr, rolelease.InputAuthorized),
			s2Expect(delivery.Data, "run %s: the copy at the refused copy's old sequence %d is not delivered as data", run, reused.seq),
			s2Expect(len(w.deadLetters(ctx, recProject)) == records, "run %s: the dead-letter subject holds %d records, want %d", run, len(w.deadLetters(ctx, recProject)), records),
			s2DeadLetterOf(w.s2World, m, s3MailboxStream),
			s2Notice(w.s2World, m, ""),
			s2Expect(rcNoticeWith(w, m.pub, committed.Nonce), "run %s: the refusal's notice is not stored under its committed nonce", run),
			s2Expect(len(lostRefused) == 0, "run %s: the recovery decided the refused copy lost again: %+v", run, lostRefused),
			s2Expect(record.State == rolelease.SendSettled, "run %s: the refused record is %s, want settled", run, record.State),
			s2Expect(w.noticeCount(later.pub) == 1, "run %s: %d lost notices of the later copy are stored, want one", run, w.noticeCount(later.pub)),
		)
	})
}

func rcRefusalBeforeExpired(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		earlier, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		blocked, err := w.refuse(ctx, w.req(m), false)
		if err != nil {
			return err
		}
		if blocked.Help != rolelease.HelpBlocker || blocked.Blocker == nil || blocked.Blocker.Sequence != earlier.seq {
			return fmt.Errorf("the refusal of %d answers %q with help %q, want the earlier copy %d to block it", m.seq, blocked.Outcome, blocked.Help, earlier.seq)
		}
		if _, err := w.help(ctx, w.req(m), blocked); err != nil {
			return err
		}
		expiredMarker := rcFind(w.mailbox.Stored(), s2Subject(recProject), rolelease.MarkerMsgID(earlier.copy.Digest, rolelease.NoticeExpired))
		if expiredMarker == nil || expiredMarker.Sequence <= m.seq {
			return fmt.Errorf("the earlier copy's expiry marker is %v, want it stored above the refused copy %d", expiredMarker, m.seq)
		}
		committed, err := rcRefused(ctx, w, m)
		if err != nil {
			return err
		}
		if err := rcDeadLetter(ctx, w, committed); err != nil {
			return err
		}
		w.mailbox.Restore(cut, rcNewStream)
		if err := w.mailbox.Delete(earlier.seq); err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		evidence := rcLostMarker(w.atReady, m)
		repaired := rcFind(w.atReady, s2Subject(recProject), rolelease.MarkerMsgID(earlier.copy.Digest, rolelease.NoticeExpired))
		if evidence == nil || repaired == nil {
			return fmt.Errorf("before serving the refusal's evidence marker is %v and the earlier copy's expiry marker is %v", evidence, repaired)
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		passed := w.state(recProject)
		return errors.Join(
			s2Expect(evidence.Sequence < repaired.Sequence, "the refusal's evidence marker is at %d after the earlier expired copy's marker at %d", evidence.Sequence, repaired.Sequence),
			s2Expect(passed.Pending == nil && passed.Handled == evidence.Sequence && passed.Handled < repaired.Sequence,
				"the refusal's pass left handled %d and slot %+v, want it at the evidence marker %d below the earlier expired copy's marker %d", passed.Handled, passed.Pending, evidence.Sequence, repaired.Sequence),
			s2DeadLetterOf(w.s2World, m, s3MailboxStream),
		)
	})
}

func rcEvidenceLost(ctx context.Context, w *rcWorld, refused bool) (s2Msg, error) {
	first, err := w.post(ctx, recProject)
	if err != nil {
		return s2Msg{}, err
	}
	if err := w.receive(ctx, first); err != nil {
		return s2Msg{}, err
	}
	cut := w.mailbox.Cut()
	passed, err := w.post(ctx, recProject)
	if err != nil {
		return s2Msg{}, err
	}
	if err := w.receive(ctx, passed); err != nil {
		return s2Msg{}, err
	}
	m, err := w.post(ctx, recProject)
	if err != nil {
		return s2Msg{}, err
	}
	if refused {
		_, err = rcRefused(ctx, w, m)
	} else {
		synctest.Sleep(rolelease.ExpiryWindow)
		_, err = rcExpireOnly(ctx, w, m)
	}
	w.mailbox.Restore(cut, s3MailboxStream)
	return m, err
}

func rcSlotNonce(slot *rolelease.PendingSlot) string {
	switch {
	case slot == nil:
		return ""
	case slot.Refusal != nil:
		return slot.Refusal.Nonce
	}
	return slot.Notice.Nonce
}

func rcEvidenceSequence(slot *rolelease.PendingSlot) uint64 {
	switch {
	case slot == nil:
		return 0
	case slot.Refusal != nil:
		return slot.Refusal.Evidence.Sequence
	}
	return slot.Notice.Sequence
}

func rcEvidenceMarker(w *rcWorld, m s2Msg, refused bool) (rolelease.MailboxCopy, error) {
	reason := rolelease.NoticeExpired
	if refused {
		reason = rolelease.NoticeLost
	}
	marker := rcFind(w.mailbox.Stored(), s2Subject(recProject), rolelease.MarkerMsgID(m.copy.Digest, reason))
	if marker == nil || marker.Sequence == m.seq {
		return rolelease.MailboxCopy{}, fmt.Errorf("the evidence marker of %s is %v, want one stored away from its old sequence %d", m.pub, marker, m.seq)
	}
	return *marker, nil
}

func rcRotateNonce(ctx context.Context, w *rcWorld) (*rolelease.PendingSlot, error) {
	before := w.state(recProject).Pending
	batch, _, err := rolelease.ReplacePendingNonce(w.read(), recProject, rcSlotNonce(before), w.decided(*before))
	if err != nil {
		return nil, err
	}
	if err := w.apply(ctx, batch); err != nil {
		return nil, err
	}
	after := w.state(recProject).Pending
	if rcSlotNonce(after) == rcSlotNonce(before) || rcEvidenceSequence(after) != rcEvidenceSequence(before) {
		return nil, fmt.Errorf("the replacement turned the slot %+v into %+v, want only another nonce", before, after)
	}
	return after, nil
}

func rcRotatedEvidence(impl rcImpl, refused bool) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := rcEvidenceLost(ctx, w, refused)
		if err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		marker, err := rcEvidenceMarker(w, m, refused)
		if err != nil {
			return err
		}
		rotated, err := rcRotateNonce(ctx, w)
		if err != nil {
			return err
		}
		if rcEvidenceSequence(rotated) != marker.Sequence {
			return fmt.Errorf("the slot holds %+v, want the marker at %d recorded", rotated, marker.Sequence)
		}
		if err := w.pinWithoutMove(); err != nil {
			return err
		}
		landed := w.leases.LastSequence()
		if err := w.drive(ctx, w.rc.decide, rolelease.RecoverReady); err != nil {
			return fmt.Errorf("resuming the recovery after the nonce replacement: %w", err)
		}
		rewrites := w.leases.LastSequence() - landed
		if err := w.recover(ctx, true); err != nil {
			return fmt.Errorf("the next recovery after the nonce replacement: %w", err)
		}
		carried := w.state(recProject).Pending
		index, _ := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, marker.Sequence))
		entry, indexErr := rolelease.DecodeIndexEntry(index.Key, index.Value)
		kept, err := rcEvidenceMarker(w, m, refused)
		if err != nil {
			return err
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		if err != nil {
			return err
		}
		answer, err := rcNoWrite(w, "the retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		return errors.Join(err, indexErr,
			s2Expect(rewrites == 0, "the resumed recovery wrote %d revisions over evidence already recorded", rewrites),
			s2Expect(reflect.DeepEqual(carried, rotated), "the next recovery left the slot %+v, want %+v", carried, rotated),
			s2Expect(reflect.DeepEqual(kept, marker) && w.markerCount(recProject) == 1, "the evidence marker became %+v of %d, want the one %+v", kept, w.markerCount(recProject), marker),
			s2Expect(entry.Admission == w.byPub[m.pub], "the index key of the marker at %d names %q, want %q", marker.Sequence, entry.Admission, w.byPub[m.pub]),
			s2Expect(w.noticeCount(m.pub) == 1 && rcNoticeWith(w, m.pub, rcSlotNonce(rotated)), "%d notices of %s are stored, want one under the replaced nonce", w.noticeCount(m.pub), m.pub),
			s2Expect(w.state(recProject).Pending == nil && record.State == rolelease.SendSettled, "after the pass the slot holds %+v and the record is %s", w.state(recProject).Pending, record.State),
			s3Answer(answer, s3StoredAnswer()),
		)
	})
}

func rcSettledOnEvidence(ctx context.Context, w *rcWorld, m s2Msg, marker rolelease.MailboxCopy) error {
	if _, err := w.drain(ctx, recProject); err != nil {
		return err
	}
	if err := w.settle(ctx, m.pub); err != nil {
		return err
	}
	record, err := w.recordAt(m.pub)
	if err != nil {
		return err
	}
	answer, err := rcNoWrite(w, "the retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
	return errors.Join(err,
		s2Expect(w.state(recProject).Pending == nil && record.State == rolelease.SendSettled, "after the pass the slot holds %+v and the record of %s is %s, want it settled", w.state(recProject).Pending, m.pub, record.State),
		s2Expect(record.Copy != nil && record.Copy.Sequence == marker.Sequence && record.Copy.StoredAt.Equal(marker.StoredAt), "the record of %s names %+v, want its marker at %d, stored at %s", m.pub, record.Copy, marker.Sequence, marker.StoredAt),
		s2Expect(w.noticeCount(m.pub) == 1 && w.markerCount(recProject) == 1, "%d notices and %d markers of %s are stored, want one of each", w.noticeCount(m.pub), w.markerCount(recProject), m.pub),
		s3Answer(answer, s3StoredAnswer()),
	)
}

func rcClearAlone(ctx context.Context, w *rcWorld) error {
	impl := w.impl
	defer func() { w.impl = impl }()
	w.impl = s2ClearAlone(impl)
	if _, err := w.drain(ctx, recProject); err != nil || w.state(recProject).Pending != nil {
		return fmt.Errorf("the pass answers %v with the slot %+v, want the slot cleared in a write of its own", err, w.state(recProject).Pending)
	}
	return nil
}

func rcClearedBeforeSettled(impl rcImpl) error {
	var errs []error
	for _, refused := range []bool{false, true} {
		errs = append(errs, rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, err := rcEvidenceLost(ctx, w, refused)
			if err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			marker, err := rcEvidenceMarker(w, m, refused)
			if err != nil {
				return err
			}
			if err := rcClearAlone(ctx, w); err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			if err := rcSettledOnEvidence(ctx, w, m, marker); err != nil {
				return fmt.Errorf("refused %t: %w", refused, err)
			}
			return nil
		}))
	}
	return errors.Join(errs...)
}

func rcEvidenceNewIdentity(impl rcImpl) error {
	var errs []error
	for _, refused := range []bool{false, true} {
		for _, recorded := range []bool{true, false} {
			errs = append(errs, rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				m, err := rcEvidenceLost(ctx, w, refused)
				if err != nil {
					return err
				}
				if !recorded {
					w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverEvidenceSlot }
				}
				if err := w.recover(ctx, true); err != nil && (recorded || !errors.Is(err, errS3Crash)) {
					return err
				}
				marker, err := rcEvidenceMarker(w, m, refused)
				if err != nil {
					return err
				}
				w.mailbox.Restore(w.mailbox.Cut(), rcNewStream)
				if err := w.recover(ctx, true); err != nil {
					return err
				}
				if err := rcSettledOnEvidence(ctx, w, m, marker); err != nil {
					return fmt.Errorf("refused %t, recorded before the new identity %t: %w", refused, recorded, err)
				}
				return nil
			}))
		}
	}
	return errors.Join(errs...)
}

type rcSweptCase struct {
	refused, marked, admitted, unread bool
}

func (c rcSweptCase) String() string {
	return fmt.Sprintf("refused %t, expiry marker kept %t, later admission kept %t, unread copy kept %t", c.refused, c.marked, c.admitted, c.unread)
}

func rcSweptOriginal(ctx context.Context, w *rcWorld, c rcSweptCase) (s2Msg, s2Msg, error) {
	m, err := w.post(ctx, recProject)
	if err != nil {
		return s2Msg{}, s2Msg{}, err
	}
	synctest.Sleep(rolelease.ExpiryWindow)
	if c.refused {
		_, err = rcRefused(ctx, w, m)
	} else {
		_, err = rcExpireOnly(ctx, w, m)
	}
	if err != nil {
		return s2Msg{}, s2Msg{}, err
	}
	cut := w.leases.Cut()
	later, err := rcPosts(ctx, w, recProject, 2)
	if err != nil {
		return s2Msg{}, s2Msg{}, err
	}
	if c.admitted {
		cut = w.leases.Cut()
	}
	if _, err := w.drain(ctx, recProject); err != nil {
		return s2Msg{}, s2Msg{}, err
	}
	if err := w.receive(ctx, later[0]); err != nil {
		return s2Msg{}, s2Msg{}, err
	}
	for _, stored := range w.mailbox.Stored() {
		if s2IsMarker(stored) && c.marked || stored.Sequence == later[1].seq && c.unread {
			continue
		}
		if err := w.mailbox.Lose(stored.Sequence); err != nil {
			return s2Msg{}, s2Msg{}, err
		}
	}
	w.leases.Restore(cut)
	return m, later[1], nil
}

func rcSweptWhilePending(impl rcImpl) error {
	var errs []error
	for _, c := range []rcSweptCase{
		{refused: false, marked: false, admitted: false, unread: true},
		{refused: false, marked: false, admitted: true, unread: true},
		{refused: false, marked: true, admitted: false, unread: true},
		{refused: false, marked: true, admitted: false, unread: false},
		{refused: true, marked: false, admitted: false, unread: true},
		{refused: true, marked: false, admitted: true, unread: true},
	} {
		for crash := range 10 {
			errs = append(errs, rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				if err := rcSweptRun(ctx, w, c, crash); err != nil {
					return fmt.Errorf("%s, crash before recovery step %d: %w", c, crash, err)
				}
				return nil
			}))
		}
	}
	return errors.Join(errs...)
}

func rcSweptAcrossMoves(impl rcImpl) error {
	var errs []error
	for _, refused := range []bool{false, true} {
		errs = append(errs, rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			c := rcSweptCase{refused: refused, unread: true}
			m, unread, err := rcSweptOriginal(ctx, w, c)
			if err != nil {
				return err
			}
			committed := *w.state(recProject).Pending
			for _, stream := range []string{s3MailboxStream, rcNewStream, rcThirdStream} {
				w.mailbox.Restore(w.mailbox.Cut(), stream)
				if err := w.recover(ctx, true); err != nil {
					return fmt.Errorf("refused %t, under stream %s: %w", refused, stream, err)
				}
				if err := errors.Join(rcSweptReady(w, c, m, unread, committed)...); err != nil {
					return fmt.Errorf("refused %t, under stream %s: %w", refused, stream, err)
				}
			}
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			record, err := w.recordAt(m.pub)
			return errors.Join(err, w.receive(ctx, unread),
				s2Expect(record.State == rolelease.SendSettled && w.noticeCount(m.pub) == 1, "refused %t: after three moves the decided record is %s with %d notices", refused, record.State, w.noticeCount(m.pub)),
				s2Expect(w.markerCount(recProject) == map[bool]int{false: 1, true: 0}[refused], "refused %t: %d markers are stored", refused, w.markerCount(recProject)))
		}))
	}
	return errors.Join(errs...)
}

func rcLoseToTail(ctx context.Context, w *rcWorld, decide func(m s2Msg) error) (s2Msg, error) {
	cut := w.mailbox.Cut()
	m, err := w.post(ctx, recProject)
	if err != nil {
		return m, err
	}
	if err := decide(m); err != nil {
		return m, err
	}
	w.mailbox.Restore(cut, s3MailboxStream)
	return m, w.recover(ctx, true)
}

func rcBoundMarkerCompacted(impl rcImpl) error {
	var errs []error
	for _, refused := range []bool{false, true} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			first, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			if err := w.receive(ctx, first); err != nil {
				return err
			}
			other, err := rcLoseToTail(ctx, w, func(s2Msg) error { return nil })
			if err != nil {
				return err
			}
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			unrelated := rcLostMarker(w.mailbox.Stored(), other)
			m, err := rcLoseToTail(ctx, w, func(m s2Msg) error {
				if refused {
					_, err := rcRefused(ctx, w, m)
					return err
				}
				synctest.Sleep(rolelease.ExpiryWindow)
				_, err := rcExpireOnly(ctx, w, m)
				return err
			})
			if err != nil {
				return err
			}
			marker := rcFind(w.mailbox.Stored(), s2Subject(recProject), rolelease.MarkerMsgID(m.copy.Digest, map[bool]rolelease.NoticeReason{false: rolelease.NoticeExpired, true: rolelease.NoticeLost}[refused]))
			if marker == nil || unrelated == nil || rcEvidenceSequence(w.state(recProject).Pending) != marker.Sequence {
				return fmt.Errorf("the slot holds %+v beside the evidence marker %v and the unrelated marker %v", w.state(recProject).Pending, marker, unrelated)
			}
			synctest.Sleep(2*rolelease.EvidenceWindow + time.Second)
			if err := w.compact(ctx, recProject); err != nil {
				return err
			}
			if err := w.deleteCovered(ctx, recProject); err != nil {
				return err
			}
			if err := errors.Join(
				s2Descriptor(w.s2World, recProject, first.seq, unrelated.Sequence),
				s2Expect(!w.stored(unrelated.Sequence) && w.stored(marker.Sequence), "after the compaction the unrelated marker is stored %t and the pending decision's %t, want only the pending one", w.stored(unrelated.Sequence), w.stored(marker.Sequence)),
			); err != nil {
				return err
			}
			if _, err := w.drain(ctx, recProject); err != nil {
				return err
			}
			settled, err := w.recordAt(m.pub)
			return errors.Join(err, s2Expect(w.state(recProject).Pending == nil && settled.State == rolelease.SendSettled && w.noticeCount(m.pub) == 1, "after the pass the slot holds %+v and the record is %s with %d notices", w.state(recProject).Pending, settled.State, w.noticeCount(m.pub)))
		}); err != nil {
			errs = append(errs, fmt.Errorf("refused %t: %w", refused, err))
		}
	}
	return errors.Join(errs...)
}

func rcBoundMarkerGone(impl rcImpl) error {
	var errs []error
	for _, refused := range []bool{false, true} {
		for _, admitted := range []bool{false, true} {
			for crash := range 8 {
				if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
					return rcBoundMarkerRun(ctx, w, refused, admitted, crash)
				}); err != nil {
					errs = append(errs, fmt.Errorf("refused %t, later admission kept %t, crash before recovery step %d: %w", refused, admitted, crash, err))
				}
			}
		}
	}
	return errors.Join(errs...)
}

func rcBoundMarkerRun(ctx context.Context, w *rcWorld, refused, admitted bool, crash int) error {
	m, err := rcEvidenceLost(ctx, w, refused)
	if err != nil {
		return err
	}
	if err := w.recover(ctx, true); err != nil {
		return err
	}
	marker, err := rcEvidenceMarker(w, m, refused)
	if err != nil {
		return err
	}
	bound, before, cut := *w.state(recProject).Pending, w.state(recProject), w.leases.Cut()
	unread, err := w.post(ctx, recProject)
	if err != nil {
		return err
	}
	if !admitted {
		w.leases.Restore(cut)
	}
	if err := w.mailbox.Lose(marker.Sequence); err != nil {
		return err
	}
	w.mailbox.Restore(w.mailbox.Cut(), rcNewStream)
	left := crash
	w.crash = func(rolelease.RecoveryStep) bool {
		left--
		return left < 0
	}
	if err := w.recover(ctx, true); errors.Is(err, errS3Crash) {
		w.crash = nil
		err = w.recover(ctx, true)
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	w.crash = nil
	state := w.state(recProject)
	index, _ := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, marker.Sequence))
	entry, indexErr := rolelease.DecodeIndexEntry(index.Key, index.Value)
	record, recordErr := w.recordAt(m.pub)
	again := rcFind(w.mailbox.Stored(), s2Subject(recProject), rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeExpired))
	if err := errors.Join(indexErr, recordErr,
		s2Expect(state.Pending != nil && rcSameDecision(*state.Pending, bound), "the recovery left the slot %+v, want %+v at the sequence it recorded", state.Pending, bound),
		s2Expect(state.Floor == before.Floor && state.Handled == before.Handled && !rolelease.CopyDecided(state, unread.seq), "the recovery left floor %d and handled %d, want %d and %d below the unread copy at %d", state.Floor, state.Handled, before.Floor, before.Handled, unread.seq),
		s2Expect(record.Copy != nil && record.Copy.Sequence == marker.Sequence && entry.Admission == w.byPub[m.pub], "the record names %+v and the index key at %d names %q", record.Copy, marker.Sequence, entry.Admission),
		s2Expect(rcLostMarker(w.mailbox.Stored(), m) == nil, "the recovery stored a lost marker above the unread copy"),
		s2Expect(refused && again == nil || again != nil && again.Sequence > unread.seq && s2Header(*again, native.HeaderGapSeq) == fmt.Sprint(marker.Sequence), "the expiry marker is %v, want none for a refusal and one that names %d for an expiry", again, marker.Sequence),
	); err != nil {
		return err
	}
	if _, err := w.drain(ctx, recProject); err != nil {
		return err
	}
	settled, err := w.recordAt(m.pub)
	return errors.Join(err, w.receive(ctx, unread),
		s2Expect(w.state(recProject).Pending == nil && settled.State == rolelease.SendSettled && w.noticeCount(m.pub) == 1, "after the pass the slot holds %+v and the record is %s with %d notices, want it settled with one", w.state(recProject).Pending, settled.State, w.noticeCount(m.pub)))
}

func rcSweptRun(ctx context.Context, w *rcWorld, c rcSweptCase, crash int) error {
	m, unread, err := rcSweptOriginal(ctx, w, c)
	if err != nil {
		return err
	}
	committed := *w.state(recProject).Pending
	var problems []error
	w.onReady = func() error {
		w.onReady = nil
		problems = rcSweptReady(w, c, m, unread, committed)
		return nil
	}
	left := crash
	w.crash = func(rolelease.RecoveryStep) bool {
		left--
		return left < 0
	}
	if err := w.recover(ctx, true); errors.Is(err, errS3Crash) {
		if crash == 0 {
			if err := rcDropIndex(ctx, w, m.seq); err != nil {
				return err
			}
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	w.crash = nil
	if slot := w.state(recProject).Pending; slot != nil && rcSlotNonce(slot) == rcSlotNonce(&committed) {
		if err := rcClearAlone(ctx, w); err != nil {
			return errors.Join(append(problems, err)...)
		}
	}
	w.mailbox.Restore(w.mailbox.Cut(), rcNewStream)
	if crash == 0 {
		w.crash = func(rolelease.RecoveryStep) bool { return true }
		if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the next recovery answers %v, want a crash before its first step", err)
		}
		if err := rcDropIndex(ctx, w, m.seq); err != nil {
			return err
		}
	}
	if err := w.recover(ctx, true); err != nil {
		return errors.Join(append(problems, err)...)
	}
	if _, err := w.recordAt(m.pub); err == nil {
		index, _ := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, m.seq))
		entry, err := rolelease.DecodeIndexEntry(index.Key, index.Value)
		problems = append(problems, err, s2Expect(entry.Admission == w.byPub[m.pub], "after the slot cleared the index key at %d names %q, want %q", m.seq, entry.Admission, w.byPub[m.pub]))
	}
	if err := w.settle(ctx, m.pub); err != nil {
		return err
	}
	if _, err := w.drain(ctx, recProject); err != nil {
		return err
	}
	if c.unread {
		if err := w.receive(ctx, unread); err != nil {
			return errors.Join(append(problems, fmt.Errorf("the unread copy is not received: %w", err))...)
		}
		answer, err := rcFirstReply(w, w.byPub[unread.pub], "the unread copy's retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, unread.pub, rcSender()) })
		problems = append(problems, err, s3Answer(answer, s3StoredAnswer()),
			s2Expect(w.state(recProject).Handled == unread.seq, "the receipt left handled at %d, want the unread copy at %d", w.state(recProject).Handled, unread.seq),
			s2Expect(w.noticeCount(unread.pub) == 0, "%d notices of the received copy are stored", w.noticeCount(unread.pub)),
		)
	}
	record, err := rcLatestRecord(w, m.pub)
	if err != nil {
		return errors.Join(append(problems, err)...)
	}
	retry := func() error {
		answer, err := rcNoWrite(w, "the retry", func() (rolelease.RoleSendAnswer, error) { return w.retry(ctx, m.pub, rcSender()) })
		return errors.Join(err, s3Answer(answer, s3StoredAnswer()))
	}
	if _, err := w.recordAt(m.pub); errors.Is(err, rolelease.ErrNotFound) {
		retry = func() error {
			return w.looksUp(ctx, "once a move left it behind and its answer window ended,", m.pub, rolelease.LookupNew)
		}
	}
	return errors.Join(append(problems, retry(),
		s2Expect(record.State == rolelease.SendSettled && record.Copy.Sequence == m.seq, "the decided record ends %s at %+v, want it settled at %d", record.State, record.Copy, m.seq),
		s2Expect(w.noticeCount(m.pub) == 1 && rcNoticeWith(w, m.pub, rcSlotNonce(&committed)), "%d notices of %s are stored, want the committed one", w.noticeCount(m.pub), m.pub),
	)...)
}

func rcDropIndex(ctx context.Context, w *rcWorld, seq uint64) error {
	key := rolelease.IndexKey(w.gen, recRole, recProject, seq)
	index, ok := w.leases.Peek(key)
	if !ok || index.Deleted {
		return nil
	}
	batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteIndexKey}, rolelease.DeleteOp(key, index.Revision))
	return w.apply(ctx, &batch)
}

func rcSweptReady(w *rcWorld, c rcSweptCase, m, unread s2Msg, committed rolelease.PendingSlot) []error {
	state := w.state(recProject)
	index, _ := w.leases.Peek(rolelease.IndexKey(w.gen, recRole, recProject, m.seq))
	entry, indexErr := rolelease.DecodeIndexEntry(index.Key, index.Value)
	expiry := rcFind(w.mailbox.Stored(), s2Subject(recProject), rolelease.MarkerMsgID(m.copy.Digest, rolelease.NoticeExpired))
	problems := []error{indexErr,
		s2Expect(state.Pending != nil && rcSameDecision(*state.Pending, committed), "the recovery left the slot %+v, want the committed %+v at its own sequence", state.Pending, committed),
		s2Expect(entry.Admission == w.byPub[m.pub], "the index key at %d names %q, want %q", m.seq, entry.Admission, w.byPub[m.pub]),
		s2Expect(rcLostMarker(w.mailbox.Stored(), m) == nil, "the recovery stored a lost marker of %s, whose own sequence %d stands", m.pub, m.seq),
		s2Expect(c.refused || expiry != nil && s2Header(*expiry, native.HeaderGapSeq) == fmt.Sprint(m.seq), "before serving the expiry marker of %s is %v, want one naming %d", m.pub, expiry, m.seq),
	}
	if !c.unread {
		return problems
	}
	record, err := w.recordAt(unread.pub)
	return append(problems, err,
		s2Expect(!rolelease.CopyDecided(state, unread.seq), "the recovery left floor %d and handled %d over the unread copy at %d", state.Floor, state.Handled, unread.seq),
		s2Expect(record.State == rolelease.SendStored && record.ReadUnknown, "the unread copy's record is %+v, want it stored with unknown read state", record),
	)
}

func rcLatestRecord(w *rcWorld, pub string) (rolelease.SendRecord, error) {
	for generation := w.gen; generation >= s3Gen; generation-- {
		if record, _, err := w.record(rolelease.AdmissionKey(generation, w.ids[pub])); !errors.Is(err, rolelease.ErrNotFound) {
			return record, err
		}
	}
	return rolelease.SendRecord{}, fmt.Errorf("%w: no generation holds a record of %s", rolelease.ErrNotFound, pub)
}

func rcSameDecision(got, want rolelease.PendingSlot) bool {
	if got.Notice != nil && want.Notice != nil {
		notice := *got.Notice
		notice.EvidenceStreamID = want.Notice.EvidenceStreamID
		return notice == *want.Notice
	}
	return reflect.DeepEqual(got, want)
}

func rcEvidenceIdentity(impl rcImpl) error {
	var errs []error
	for _, refused := range []bool{false, true} {
		errs = append(errs, rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			m, err := rcEvidenceLost(ctx, w, refused)
			if err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			marker, err := rcEvidenceMarker(w, m, refused)
			if err != nil {
				return err
			}
			if _, err := rcRotateNonce(ctx, w); err != nil {
				return err
			}
			in, err := w.input(ctx)
			if err != nil {
				return err
			}
			setHeader := func(c *rolelease.MailboxCopy, name, value string) {
				c.Headers = slices.DeleteFunc(c.Headers, func(h native.HeaderField) bool { return h.Name == name })
				c.Headers = append(c.Headers, native.HeaderField{Name: name, Value: value})
			}
			otherReason := rolelease.NoticeLost
			if refused {
				otherReason = rolelease.NoticeExpired
			}
			otherDigest := strings.Repeat("0", len(m.copy.Digest.String()))
			var problems []error
			for _, c := range []struct {
				name   string
				change func(c *rolelease.MailboxCopy)
				want   rolelease.RecoveryAction
			}{
				{"the recorded marker", func(*rolelease.MailboxCopy) {}, rolelease.RecoverReady},
				{"a marker of another reason", func(c *rolelease.MailboxCopy) {
					c.MsgID = rolelease.MarkerMsgID(m.copy.Digest, otherReason)
					setHeader(c, native.HeaderNatsMsgID, c.MsgID)
				}, rolelease.RecoverEvidence},
				{"a marker whose headers name another id", func(c *rolelease.MailboxCopy) {
					setHeader(c, native.HeaderNatsMsgID, rolelease.MarkerMsgID(m.copy.Digest, otherReason))
				}, ""},
				{"a marker of another digest", func(c *rolelease.MailboxCopy) { setHeader(c, native.HeaderPublicationDigest, otherDigest) }, rolelease.RecoverEvidence},
				{"a marker of another project", func(c *rolelease.MailboxCopy) { c.Subject = s2Subject(s2Bravo) }, rolelease.RecoverEvidence},
				{"a marker of another history", func(c *rolelease.MailboxCopy) { c.StreamID = rcThirdStream }, rolelease.RecoverEvidence},
				{"the marker at another sequence", func(c *rolelease.MailboxCopy) { c.Sequence += 5 }, rolelease.RecoverEvidenceSlot},
				{"an expiry marker", func(c *rolelease.MailboxCopy) {
					setHeader(c, native.HeaderGapKind, native.GapKindExpired)
					setHeader(c, native.HeaderGapSeq, fmt.Sprint(m.seq))
				}, ""},
				{"a marker with no stream identity", func(c *rolelease.MailboxCopy) { setHeader(c, native.HeaderMailboxStreamID, "") }, ""},
				{"a marker with no nonce", func(c *rolelease.MailboxCopy) { c.Body = []byte(`{}`) }, ""},
				{"a marker with a malformed nonce", func(c *rolelease.MailboxCopy) { c.Body = []byte(`{"nonce":"n-1"}`) }, ""},
				{"a marker with a malformed body", func(c *rolelease.MailboxCopy) { c.Body = []byte(`{`) }, ""},
			} {
				changed := in
				changed.Copies = slices.Clone(in.Copies)
				at := slices.IndexFunc(changed.Copies, func(c rolelease.MailboxCopy) bool { return c.Sequence == marker.Sequence })
				copy := changed.Copies[at]
				copy.Headers = slices.Clone(copy.Headers)
				c.change(&copy)
				changed.Copies[at] = copy
				step, err := w.rc.decide(changed)
				var refusal *rolelease.RecoveryRefusal
				if c.want == "" {
					problems = append(problems, s2Expect(errors.As(err, &refusal) && refusal.Sequence == marker.Sequence, "refused %t: with %s at %d the recovery answers %q and %v, want a refusal at it", refused, c.name, marker.Sequence, step.Action, err))
					continue
				}
				problems = append(problems, err, s2Expect(step.Action == c.want, "refused %t: with %s the recovery's step is %q, want %q", refused, c.name, step.Action, c.want))
			}
			other, _, err := w.record(w.byPub[m.pub])
			if err != nil {
				return err
			}
			caller, key := *other.Caller, w.byPub[m.pub]
			for n := 0; key >= w.byPub[m.pub]; n++ {
				caller.Session = fmt.Sprintf("ses_other%d", n)
				key = rolelease.AdmissionKey(w.gen, rolelease.SendKeyHash(caller, m.pub))
			}
			other.Caller = &caller
			beside := func(stated string) (rolelease.RecoveryStep, error) {
				other.StatedSender = stated
				value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &other})
				if err != nil {
					return rolelease.RecoveryStep{}, err
				}
				changed := in
				changed.Keys.Entries = append(slices.Clone(in.Keys.Entries), rolelease.Entry{Key: key, Value: value, Revision: 1})
				return w.rc.decide(changed)
			}
			step, err := beside(caller.Session)
			return errors.Join(append(problems, err,
				s2Expect(step.Action != rolelease.RecoverEvidence && step.Action != rolelease.RecoverEvidenceSlot, "refused %t: with another sender's record at the marker's sequence the recovery's step is %q, want the recorded marker kept", refused, step.Action))...)
		}))
	}
	return errors.Join(errs...)
}

func rcEvidenceIndex(impl rcImpl) error {
	var errs []error
	for _, refused := range []bool{false, true} {
		for _, own := range []bool{true, false} {
			errs = append(errs, rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
				m, err := rcEvidenceLost(ctx, w, refused)
				if err != nil {
					return err
				}
				w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverEvidenceSlot }
				if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the recovery answers %v, want a crash before the evidence slot", err)
				}
				marker, err := rcEvidenceMarker(w, m, refused)
				if err != nil {
					return err
				}
				admission := w.byPub[m.pub]
				if !own {
					admission = rolelease.AdmissionKey(w.gen, recIDHash)
				}
				key := rolelease.IndexKey(w.gen, recRole, recProject, marker.Sequence)
				value, err := rolelease.EncodeIndexEntry(key, rolelease.IndexEntry{Admission: admission})
				if err != nil {
					return err
				}
				w.leases.Put(key, value)
				before, slot := w.leases.LastSequence(), w.state(recProject).Pending
				if own {
					err := w.drive(ctx, w.rc.decide, rolelease.RecoverReady)
					index, _ := w.leases.Peek(key)
					return errors.Join(err,
						s2Expect(slices.Equal(index.Value, value), "refused %t: the index key that names the record became %s", refused, index.Value),
						s2Expect(rcEvidenceSequence(w.state(recProject).Pending) == marker.Sequence, "refused %t: the slot holds %+v, want the marker at %d", refused, w.state(recProject).Pending, marker.Sequence),
					)
				}
				in, err := w.input(ctx)
				if err != nil {
					return err
				}
				step, err := w.rc.decide(in)
				if err != nil {
					return err
				}
				err = w.apply(ctx, step.Write)
				index, _ := w.leases.Peek(key)
				return errors.Join(
					s2Expect(step.Action == rolelease.RecoverEvidenceSlot && errors.Is(err, rolelease.ErrConditionFailed), "refused %t: over another record's index key the step %q answers %v, want its condition to fail", refused, step.Action, err),
					s2Expect(slices.Equal(index.Value, value) && w.leases.LastSequence() == before, "refused %t: the index key of another record became %s", refused, index.Value),
					s2Expect(reflect.DeepEqual(w.state(recProject).Pending, slot), "refused %t: the slot became %+v, want %+v", refused, w.state(recProject).Pending, slot),
				)
			}))
		}
	}
	return errors.Join(errs...)
}

func rcOldCoordinate(read rolelease.LeaseRead) rolelease.LeaseRead {
	lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
	if err != nil || lease.Active == nil {
		return read
	}
	rcClearEvidence(&lease)
	if value, err := rolelease.EncodeLease(lease); err == nil {
		read.Entry.Value = value
	}
	return read
}

func rcClearEvidence(lease *rolelease.Lease) {
	projects := maps.Clone(lease.Active.Projects)
	for project, state := range projects {
		if state.Pending != nil && state.Pending.Refusal != nil {
			refusal := *state.Pending.Refusal
			refusal.Evidence = rolelease.StreamPosition{}
			state.Pending = &rolelease.PendingSlot{Refusal: &refusal}
			projects[project] = state
		}
	}
	active := *lease.Active
	active.Projects = projects
	lease.Active = &active
}

func rcWithoutRefusal(in rolelease.RecoveryInput, project string) (rolelease.RecoveryInput, string, error) {
	lease, err := rcInputLease(in)
	if err != nil {
		return in, "", err
	}
	state := lease.Active.Projects[project]
	if state.Pending == nil || state.Pending.Refusal == nil {
		return in, "", nil
	}
	pub := state.Pending.Refusal.PublicationID
	projects := maps.Clone(lease.Active.Projects)
	state.Pending = nil
	projects[project] = state
	active := *lease.Active
	active.Projects = projects
	lease.Active = &active
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		return in, "", err
	}
	in.Lease.Entry.Value = value
	var entries []rolelease.Entry
	for _, e := range in.Keys.Entries {
		if r, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil && r.Send != nil && r.Send.PublicationID == pub {
			continue
		}
		entries = append(entries, e)
	}
	in.Keys.Entries = entries
	return in, pub, nil
}

func rcCurrentIdentity(copies []rolelease.MailboxCopy) []rolelease.MailboxCopy {
	out := slices.Clone(copies)
	for i, c := range out {
		headers := slices.Clone(c.Headers)
		for j, h := range headers {
			if h.Name == native.HeaderMailboxStreamID {
				headers[j].Value = c.StreamID
			}
		}
		out[i].Headers = headers
	}
	return out
}

func rcStripCallers(copies []rolelease.MailboxCopy) []rolelease.MailboxCopy {
	out := slices.Clone(copies)
	for i, c := range out {
		envelope, wrapper, err := rolelease.DecodeStoredRoleCopy(c.Body)
		if err != nil || wrapper.Caller == nil {
			continue
		}
		wrapper.Caller, wrapper.Anchor = nil, &rolelease.ImportAnchor{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt}
		if body, err := rolelease.EncodeStoredRoleCopy(envelope, wrapper); err == nil {
			out[i].Body = body
		}
	}
	return out
}

func rcRekeyRebuild(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
	ops := slices.Clone(step.Write.Ops)
	for i, op := range ops {
		if !strings.HasPrefix(op.Key, "adm.") {
			continue
		}
		record, err := rolelease.DecodeAdmissionRecord(op.Key, op.Value)
		if err != nil || record.Send == nil {
			return step, err
		}
		alone := rolelease.AdmissionKey(in.Basis.Generation, rolelease.ImportedKeyHash(record.Send.PublicationID))
		index, err := rolelease.IndexWrite(alone, *record.Send, *record.Send.Copy)
		if err != nil {
			return step, err
		}
		ops[i].Key = alone
		for j := range ops {
			if strings.HasPrefix(ops[j].Key, "seq.") {
				ops[j].Value = index.Ops[0].Value
			}
		}
	}
	batch := rolelease.NewBatch(step.Write.Bucket, step.Write.Kinds, ops...)
	step.Write = &batch
	return step, nil
}

func rcImported(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, pub string) (rolelease.SendLookup, bool, error) {
	key, read, found, err := rolelease.FindAdmission(ctx, bucket, lease, rolelease.ImportedKeyHash(pub), time.Now())
	if err != nil || !found {
		return rolelease.SendLookup{}, false, err
	}
	record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
	if err != nil || record.Send == nil {
		return rolelease.SendLookup{}, false, err
	}
	return rolelease.SendLookup{Key: key, Read: read, Record: record}, true, nil
}

func rcFindBySubjectAndSequence(in rolelease.DeadLetterInput, _ rolelease.NoticeStart, found []rolelease.MailboxCopy) (*rolelease.MailboxCopy, error) {
	for _, c := range found {
		stored, err := native.DecodeDeadLetter(c.Body)
		if err == nil && stored.Identity.MailboxSubject == in.Refusal.Subject && stored.Identity.MailboxSeq == in.Refusal.Sequence {
			return &c, nil
		}
	}
	return nil, nil
}

func rcICV8(impl rcImpl) error {
	snapshot := rcRun(impl, s2Lease(false), func(ctx context.Context, w *rcWorld) error {
		old, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		pending, err := rcExpireOnly(ctx, w, old)
		if err != nil {
			return err
		}
		cut := w.leases.Cut()
		if err := w.takeOver(ctx, s2Holder, s2Proc, 1); err != nil {
			return err
		}
		x, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if d, err := w.claimInput(ctx, w.inputReq(x, "attempt-1")); err != nil || d.Outcome != rolelease.InputAuthorized {
			return fmt.Errorf("the input claim of %s answers %q, %v", x.pub, d.Outcome, err)
		}
		exposed := w.state(recProject).ExposedThrough
		w.leases.Restore(cut)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		slot := w.state(recProject).Pending
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		synctest.Sleep(rolelease.EvidenceWindow + time.Second)
		if _, err := w.post(ctx, s2Bravo); err != nil {
			return err
		}
		if err := w.compact(ctx, recProject); err != nil {
			return err
		}
		d := w.state(recProject).Retention
		record, err := w.recordAt(x.pub)
		if err != nil {
			return err
		}
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(
			s2Expect(exposed >= x.seq, "the copy %d was not exposed before the restore", x.seq),
			s2Expect(slot != nil && slot.Notice != nil && slot.Notice.Nonce == pending.Nonce && slot.Notice.ReadState == pending.ReadState, "the restored pending notice is %+v, want %+v", slot, pending),
			s2Expect(d != nil && d.Through < x.seq, "the compaction covers %+v, past the undecided copy %d", d, x.seq),
			s2Expect(record.ReadUnknown, "the undecided copy's record lost read_state unknown"),
			s2Notice(w.s2World, x, rolelease.ReadUnknown),
		)
	})
	history := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		x, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if d, err := w.claimInput(ctx, w.inputReq(x, "attempt-1")); err != nil || d.Outcome != rolelease.InputAuthorized {
			return fmt.Errorf("the input claim of %s answers %q, %v", x.pub, d.Outcome, err)
		}
		cut := w.mailbox.Cut()
		y, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if d, err := w.claimInput(ctx, w.inputReq(y, "attempt-2")); err != nil || d.Outcome != rolelease.InputAuthorized {
			return fmt.Errorf("the input claim of %s answers %q, %v", y.pub, d.Outcome, err)
		}
		w.mailbox.Restore(cut, rcNewStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		state := w.state(recProject)
		known := rolelease.ReadStateOf(w.lease().Active, recProject, rcNewStream, x.seq, nil)
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		reuse, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		synctest.Sleep(rolelease.ExpiryWindow)
		if _, err := w.expire(ctx, recProject); err != nil {
			return err
		}
		return errors.Join(
			s2Expect(state.StreamID == rcNewStream && state.ExposedThrough <= w.basis.Tail && state.UncertainThrough <= w.basis.Tail && state.Owner == nil,
				"the reconciled exposure is %s with owner %+v, want coordinates of the current history at or below %d", s2Exposure(state), state.Owner, w.basis.Tail),
			s2Expect(known == rolelease.ReadUnknown, "the exposed copy %d reads %q in the current history", x.seq, known),
			s2Expect(reuse.seq <= y.seq+1, "the new history did not reuse the old sequences"),
			s2Notice(w.s2World, y, rolelease.ReadUnknown),
			s2Notice(w.s2World, x, rolelease.ReadUnknown),
		)
	})
	return errors.Join(snapshot, history)
}

func rcMove(from *leasetest.Bucket, name, renumber string) (*leasetest.Bucket, error) {
	listing, err := from.List(context.Background())
	if err != nil {
		return nil, err
	}
	entries := slices.Clone(listing.Entries)
	slices.SortFunc(entries, func(a, b rolelease.Entry) int { return cmp.Compare(a.Revision, b.Revision) })
	to := leasetest.NewBucket(name, nil)
	var last *rolelease.Entry
	for _, e := range entries {
		if e.Key == renumber {
			last = &e
			continue
		}
		to.Skip(e.Revision - to.LastSequence() - 1)
		to.Put(e.Key, e.Value)
	}
	if last != nil {
		to.Skip(listing.LastSequence - to.LastSequence())
		to.Put(last.Key, last.Value)
	}
	return to, nil
}

func rcPinned(from *leasetest.Bucket, renumber string, pinned rolelease.Batch) (kept, refused error) {
	faithful, err := rcMove(from, pinned.Bucket, "")
	if err != nil {
		return err, err
	}
	if _, err := faithful.Apply(context.Background(), pinned); err != nil {
		kept = fmt.Errorf("a write on %s pinned to a revision read before a move that keeps every revision answers %v", pinned.Bucket, err)
	}
	renumbered, err := rcMove(from, pinned.Bucket, renumber)
	if err != nil {
		return kept, err
	}
	if _, err := renumbered.Apply(context.Background(), pinned); !errors.Is(err, rolelease.ErrConditionFailed) {
		refused = fmt.Errorf("a write on %s pinned to the revision of %s before a move that renumbers it answers %v, want a refusal", pinned.Bucket, renumber, err)
	}
	return kept, refused
}

func rcSuccessionBucket() (*leasetest.Bucket, uint64, error) {
	b := leasetest.NewBucket(rolelease.SuccessionBucket, nil)
	checkpoint, err := rolelease.EncodeSuccessionCheckpoint(rolelease.SuccessionCheckpointKey, rolelease.SuccessionCheckpoint{CoveredThrough: time.Now().Add(-2 * time.Hour), CompletedAt: time.Now().Add(-time.Hour)})
	if err != nil {
		return nil, 0, err
	}
	b.Skip(9)
	b.Put(rolelease.SuccessionCheckpointKey, checkpoint)
	markers, err := rolelease.EncodeMarkerCollectionCheckpoint(rolelease.SuccessionMarkersKey, rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.SuccessionBucket, Generation: s3Gen, StreamID: s3MailboxStream, StreamCreated: time.Now().Add(-3 * time.Hour), Frontier: 4})
	if err != nil {
		return nil, 0, err
	}
	b.Skip(4)
	return b, b.Put(rolelease.SuccessionMarkersKey, markers), nil
}

func rcMovedBucket(impl rcImpl) error {
	type run struct {
		steps   []rolelease.RecoveryAction
		handled uint64
		markers int
		state   rolelease.SendState
	}
	plant := func(w *rcWorld) (uint64, error) {
		key := rolelease.MarkersKey(s3Gen)
		value, err := rolelease.EncodeMarkerCollectionCheckpoint(key, rolelease.MarkerCollectionCheckpoint{Bucket: rolelease.LeaseBucket, Generation: s3Gen, StreamID: s3MailboxStream, StreamCreated: time.Now().Add(-time.Hour), Frontier: 1})
		if err != nil {
			return 0, err
		}
		w.leases.Skip(7)
		revision := w.leases.Put(key, value)
		rebuilt, err := rolelease.EncodeRebuiltRecord(rolelease.RebuiltKey(s3Gen), rolelease.RebuiltRecord{CheckedAt: time.Now().Add(-time.Hour)})
		if err != nil {
			return 0, err
		}
		w.leases.Skip(2)
		w.leases.Put(rolelease.RebuiltKey(s3Gen), rebuilt)
		return revision, nil
	}
	scenario := func(move func(w *rcWorld) error) (run, error) {
		var out run
		err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			if _, err := plant(w); err != nil {
				return err
			}
			first, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			if err := w.receive(ctx, first); err != nil {
				return err
			}
			cut := w.mailbox.Cut()
			m, err := w.post(ctx, recProject)
			if err != nil {
				return err
			}
			w.mailbox.Restore(cut, s3MailboxStream)
			if err := move(w); err != nil {
				return err
			}
			if err := w.recover(ctx, true); err != nil {
				return err
			}
			for _, s := range w.steps {
				out.steps = append(out.steps, s.Action)
			}
			record, err := w.recordAt(m.pub)
			out.handled, out.markers, out.state = w.state(recProject).Handled, w.markerCount(recProject), record.State
			return err
		})
		return out, err
	}
	unmoved, err := scenario(func(*rcWorld) error { return nil })
	if err != nil {
		return err
	}
	var problems []error
	same, err := scenario(func(w *rcWorld) error {
		markersKey := rolelease.MarkersKey(s3Gen)
		before, _ := w.leases.Peek(markersKey)
		read := w.read()
		lease, err := rolelease.DecodeLease(read.Key, read.Entry.Value)
		if err != nil {
			return err
		}
		lease.Active.SideSeq, lease.Active.AdapterCut = 1, &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: 1}}
		value, err := rolelease.EncodeLease(lease)
		if err != nil {
			return err
		}
		kept, refused := rcPinned(w.leases, read.Key, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdapterCut}, rolelease.UpdateOp(read.Key, value, read.Entry.Revision)))
		succession, markersRevision, err := rcSuccessionBucket()
		if err != nil {
			return err
		}
		checkpoint, _ := succession.Peek(rolelease.SuccessionCheckpointKey)
		pass, _, err := rolelease.DecideSuccessionCheckpoint(checkpoint, true, rolelease.SuccessionPass{SourceReads: []time.Time{time.Now().Add(-30 * time.Minute)}, CompletedAt: time.Now(), Complete: true})
		if err != nil {
			return err
		}
		passKept, passRefused := rcPinned(succession, rolelease.SuccessionCheckpointKey, pass)
		movedSuccession, err := rcMove(succession, rolelease.SuccessionBucket, "")
		if err != nil {
			return err
		}
		markersAfter, _ := movedSuccession.Peek(rolelease.SuccessionMarkersKey)
		moved, err := rcMove(w.leases, rolelease.LeaseBucket, "")
		if err != nil {
			return err
		}
		after, _ := moved.Peek(markersKey)
		problems = append(problems, kept, refused, passKept, passRefused,
			s2Expect(before.Revision > 1 && after.Revision == before.Revision, "the lease bucket's markers checkpoint is at revision %d after the move, want %d", after.Revision, before.Revision),
			s2Expect(markersRevision > 1 && markersAfter.Revision == markersRevision, "the succession bucket's markers checkpoint is at revision %d after the move, want %d", markersAfter.Revision, markersRevision),
		)
		w.leases = moved
		return nil
	})
	if err != nil {
		return err
	}
	return errors.Join(append(problems,
		s2Expect(slices.Equal(same.steps, unmoved.steps), "the moved bucket's recovery takes steps %v, the unmoved bucket's %v", same.steps, unmoved.steps),
		s2Expect(same.markers == unmoved.markers && same.state == unmoved.state && same.handled == unmoved.handled,
			"the moved bucket's recovery leaves handled %d, %d markers and a %s record; the unmoved bucket's %d, %d and %s", same.handled, same.markers, same.state, unmoved.handled, unmoved.markers, unmoved.state),
	)...)
}

func rcAnswerRetention(impl rcImpl, answered bool) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		first, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.receive(ctx, first); err != nil {
			return err
		}
		cut := w.mailbox.Cut()
		w.n++
		send := rcSend(fmt.Sprintf("pub-%d", w.n), recProject)
		hash := rolelease.SendKeyHash(*send.Caller, send.PublicationID)
		w.ids[send.PublicationID] = hash
		m, err := w.admit(ctx, rolelease.AdmissionKey(w.gen, hash), send, "")
		if err != nil {
			return err
		}
		synctest.Sleep(time.Hour)
		var anchor time.Time
		if answered {
			a, err := w.answerRecord(ctx, m.key, []string{recProject})
			if err != nil {
				return err
			}
			if err := s3Answer(a, s3StoredAnswer()); err != nil {
				return err
			}
			anchor = time.Now()
		}
		w.mailbox.Restore(cut, s3MailboxStream)
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		key := w.byPub[m.pub]
		lost, read, err := w.record(key)
		if err != nil {
			return err
		}
		if !lost.AnsweredAt.Equal(anchor) || !lost.CreatedAt.Equal(send.CreatedAt) {
			return fmt.Errorf("recovery changed creation or first-answer time: %+v, want %s and %s", lost, send.CreatedAt, anchor)
		}
		if _, err := rolelease.PurgeSendRecord(key, read, nil, nil, w.read(), time.Now().Add(2*rolelease.AnswerWindow)); !errors.Is(err, rolelease.ErrRecordState) {
			return fmt.Errorf("the pending lost notice allowed purge: %v", err)
		}
		if _, err := w.drain(ctx, recProject); err != nil {
			return err
		}
		if !answered {
			synctest.Sleep(time.Until(send.CreatedAt.Add(100 * time.Hour)))
			_, read, err = w.record(key)
			if err != nil {
				return err
			}
			if _, err := rolelease.PurgeSendRecord(key, read, nil, nil, w.read(), time.Now()); !errors.Is(err, rolelease.ErrRecordState) {
				return fmt.Errorf("the unanchored recovered loss allowed purge: %v", err)
			}
		}
		a, err := w.answerRecord(ctx, key, []string{recProject})
		if err != nil {
			return err
		}
		if err := s3Answer(a, s3Lost()); err != nil {
			return err
		}
		if !answered {
			anchor = time.Now()
		}
		lost, read, err = w.record(key)
		if err != nil || !lost.AnsweredAt.Equal(anchor) {
			return fmt.Errorf("the lost reply moved its first-answer anchor: %+v, %v", lost, err)
		}
		synctest.Sleep(time.Until(anchor.Add(rolelease.AnswerWindow)) - time.Nanosecond)
		if _, err := rolelease.PurgeSendRecord(key, read, nil, nil, w.read(), time.Now()); !errors.Is(err, rolelease.ErrRecordState) {
			return fmt.Errorf("the recovered loss purged before its exact boundary: %v", err)
		}
		synctest.Sleep(time.Nanosecond)
		batch, err := rolelease.PurgeSendRecord(key, read, nil, nil, w.read(), time.Now())
		if err != nil {
			return err
		}
		return w.apply(ctx, &batch)
	})
}

func TestRoleRecoveryReconcilesRecordsAndCopies(t *testing.T) {
	real := rcReal()
	rows := []recRow[rcImpl]{
		{"G1", rcG1},
		{"old-record-loss-answers-at-once", rcOldLossAnswersAtOnce},
		{"stored-notice-ends-the-wait", rcStoredNoticeEndsTheWait},
		{"loss-of-an-unknown-copy", rcLossOfAnUnknownCopyNeedsItsNonce},
		{"G2", rcG2},
		{"G3", rcG3},
		{"G4", rcG4},
		{"G5", rcG5},
		{"G6", rcG6},
		{"rotated-notice-evidence", func(impl rcImpl) error { return rcRotatedEvidence(impl, false) }},
		{"rotated-refusal-evidence", func(impl rcImpl) error { return rcRotatedEvidence(impl, true) }},
		{"evidence-identity", rcEvidenceIdentity},
		{"evidence-index", rcEvidenceIndex},
		{"evidence-cleared-before-settled", rcClearedBeforeSettled},
		{"evidence-under-a-new-identity", rcEvidenceNewIdentity},
		{"swept-original-keeps-its-sequence", rcSweptWhilePending},
		{"swept-original-across-moves", rcSweptAcrossMoves},
		{"bound-marker-gone-over-an-unread-copy", rcBoundMarkerGone},
		{"bound-marker-kept-by-compaction", rcBoundMarkerCompacted},
		{"G7", rcG7},
		{"decision-in-another-store", rcElsewhere},
		{"durable-decisions", rcDurable},
		{"slot-without-its-record", rcSlotAlone},
		{"refusal-with-no-known-holder", rcHolderless},
		{"decision-evidence-precedes-receipt", rcEvidenceBeforeReceipt},
		{"resend-after-the-purge", rcResendAfterPurge},
		{"G8", rcG8},
		{"G9", rcG9},
		{"G10", rcG10},
		{"G11", rcG11},
		{"G12", func(impl rcImpl) error { return rcAboveTail(impl, false) }},
		{"G13", func(impl rcImpl) error { return rcAboveTail(impl, true) }},
		{"G13-intervening-subject-write", func(impl rcImpl) error { return rcAboveTailWithIntervening(impl, true, true) }},
		{"G15", rcG15},
		{"ICV8", rcICV8},
		{"moved-bucket", rcMovedBucket},
		{"dropped-loss-marker", rcDroppedLossMarker},
		{"move-before-the-loss-notice", rcMoveBeforeLossNotice},
		{"answered-loss-retention", func(impl rcImpl) error { return rcAnswerRetention(impl, true) }},
		{"unanswered-loss-retention", func(impl rcImpl) error { return rcAnswerRetention(impl, false) }},
	}
	omitRecordCheck := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Lost != nil {
			return rcReady(), nil
		}
		return step, nil
	})
	answerOldOutcome := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action == rolelease.RecoverLoss {
			return rcReady(), nil
		}
		return step, nil
	})
	skipOrphans := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			recorded := map[string]bool{}
			for _, e := range in.Keys.Entries {
				if record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value); err == nil && record.Send != nil {
					recorded[record.Send.PublicationID] = true
				}
			}
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool { return !s2IsMarker(c) && !recorded[c.PublicationID] })
			return rolelease.DecideRecovery(in)
		}
	})
	withoutCaller := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Copies = rcStripCallers(in.Copies)
			return rolelease.DecideRecovery(in)
		}
	})
	underIDAlone := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverRebuild {
			return step, nil
		}
		return rcRekeyRebuild(in, step)
	})
	originFrom := func(subject func(r rolelease.SendRecord) string) rcImpl {
		return rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			var err error
			if step.Action == rolelease.RecoverRebuild {
				step.Write, err = rcRewriteSend(step.Write, func(r *rolelease.SendRecord) { r.OriginSubject = subject(*r) })
			}
			return step, err
		})
	}
	originMailbox := originFrom(func(r rolelease.SendRecord) string { return s2Subject(r.Project) })
	originCaller := originFrom(func(r rolelease.SendRecord) string {
		if r.Caller == nil {
			return s2Subject(r.Project)
		}
		return rcOriginOf(rolelease.VerifiedCaller{Kind: r.Caller.Kind, Identity: r.Caller.Identity, Session: r.Caller.Session})
	})
	originStated := originFrom(func(r rolelease.SendRecord) string { return "envoy.roles.v1.send.session." + r.StatedSender })
	rebuiltAs := func(change func(in rolelease.RecoveryInput, r *rolelease.SendRecord)) rcImpl {
		return rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action != rolelease.RecoverRebuild {
				return step, nil
			}
			var err error
			step.Write, err = rcRewriteSend(step.Write, func(r *rolelease.SendRecord) {
				r.Rebuilt = false
				change(in, r)
			})
			return step, err
		})
	}
	lookupWith := func(change func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error)) rcImpl {
		return rcReal().with(func(i *rcImpl) { i.lookup = change })
	}
	importedFirst := lookupWith(func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
		imported, ok, err := rcImported(ctx, bucket, lease, send.PublicationID)
		if err != nil || !ok {
			return rolelease.LookUpSend(ctx, bucket, lease, send)
		}
		if step, err := rolelease.DecideImportedLookup(*imported.Record.Send, send); err == nil && step == rolelease.LookupImported {
			imported.Step = step
			return imported, nil
		}
		return rolelease.LookUpSend(ctx, bucket, lease, send)
	})
	skipDigest := lookupWith(func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
		if imported, ok, err := rcImported(ctx, bucket, lease, send.PublicationID); err == nil && ok {
			send.StatedSender = imported.Record.Send.StatedSender
		}
		return rolelease.LookUpSend(ctx, bucket, lease, send)
	})
	skipStatedSender := lookupWith(func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
		found, err := rolelease.LookUpSend(ctx, bucket, lease, send)
		if err != nil || found.Step != rolelease.LookupNew {
			return found, err
		}
		imported, ok, err := rcImported(ctx, bucket, lease, send.PublicationID)
		if err != nil || !ok {
			return found, err
		}
		trusted := send
		trusted.Sender.Caller.Kind, trusted.Sender.Caller.Session = rolelease.CallerDispatch, ""
		if step, err := rolelease.DecideImportedLookup(*imported.Record.Send, trusted); err == nil && step == rolelease.LookupImported {
			imported.Step = step
			return imported, nil
		}
		return found, nil
	})
	ownOrigin := lookupWith(func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
		found, err := rolelease.LookUpSend(ctx, bucket, lease, send)
		if err != nil || (found.Step != rolelease.LookupImported && found.Step != rolelease.LookupRefused) {
			return found, err
		}
		imported := *found.Record.Send
		id := native.MsgIDPublicationID(send.PublicationID)
		sent, err := native.ComputePublicationDigest(send.StatedSender, id, rcOriginOf(send.Sender.Caller))
		if err != nil {
			return found, err
		}
		copied, err := native.ComputePublicationDigest(imported.StatedSender, id, imported.OriginSubject)
		if err != nil || sent == copied {
			return found, err
		}
		return rolelease.SendLookup{Step: rolelease.LookupNew, Key: rolelease.AdmissionKey(lease.Lease.Generation, rolelease.SendKeyHash(rcSending(send.Sender.Caller), send.PublicationID)), Lease: lease}, nil
	})
	noProjectCheck := lookupWith(func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
		send.Sender.Caller.Projects = append(slices.Clone(send.Sender.Caller.Projects), recProject)
		return rolelease.LookUpSend(ctx, bucket, lease, send)
	}).with(func(i *rcImpl) {
		i.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
			record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
			if err != nil {
				return rolelease.RetryDecision{}, err
			}
			if record.Send != nil && record.Send.Caller == nil {
				retry.Projects = append(slices.Clone(retry.Projects), record.Send.Project)
			}
			return rolelease.AnswerSendRetry(key, read, retry, now)
		}
	})
	importedBeforeOlder := lookupWith(func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
		found, err := rolelease.LookUpSend(ctx, bucket, lease, send)
		if err != nil || found.Step != rolelease.LookupOwn {
			return found, err
		}
		if info, err := rolelease.ParseKey(found.Key); err != nil || info.Generation == lease.Lease.Generation {
			return found, err
		}
		imported, ok, err := rcImported(ctx, bucket, lease, send.PublicationID)
		if err != nil || !ok {
			return found, err
		}
		if step, err := rolelease.DecideImportedLookup(*imported.Record.Send, send); err == nil && step == rolelease.LookupImported {
			imported.Step = step
			return imported, nil
		}
		return found, nil
	})
	currentIdentity := rcReal().with(func(i *rcImpl) {
		i.reconcile = func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
			return rolelease.ReconcileCopy(plan, basis, rcCurrentIdentity(copies))
		}
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Copies = rcCurrentIdentity(in.Copies)
			return rolelease.DecideRecovery(in)
		}
	})
	redecideLost := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverEvidence {
			return step, nil
		}
		lease, err := rcInputLease(in)
		if err != nil {
			return step, err
		}
		state := lease.Active.Projects[step.Project]
		if state.Pending == nil || state.Pending.Notice == nil {
			return step, nil
		}
		state.Pending = &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
			PublicationID: state.Pending.Notice.PublicationID, Reason: rolelease.NoticeLost, ReadState: rolelease.ReadUnknown, Nonce: rolelease.NewNonce(), EvidenceStreamID: in.Basis.StreamID,
		}}
		lease.Active.Projects[step.Project] = state
		value, err := rolelease.EncodeLease(lease)
		batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WritePendingSlot}, rolelease.UpdateOp(in.Lease.Key, value, in.Lease.Entry.Revision))
		return rolelease.RecoveryStep{Action: rolelease.RecoverLoss, Project: step.Project, Write: &batch}, err
	})
	trustSettled := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
				record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
				return err == nil && record.Send != nil && record.Send.State == rolelease.SendSettled
			})
			return rolelease.DecideRecovery(in)
		}
	})
	knownUnread := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		var err error
		switch step.Action {
		case rolelease.RecoverRebuild:
			step.Write, err = rcRewriteSend(step.Write, func(r *rolelease.SendRecord) { r.ReadUnknown = false })
		case rolelease.RecoverLoss:
			step.Write, err = rcRewriteSend(step.Write, func(r *rolelease.SendRecord) { r.Decision.ReadState = rolelease.ReadUnread })
		}
		return step, err
	}).with(func(i *rcImpl) {
		i.reconcile = func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
			plan, err := rolelease.ReconcileCopy(plan, basis, copies)
			for b := range plan.Batches {
				if err != nil {
					break
				}
				var write *rolelease.Batch
				write, err = rcRewriteSend(&plan.Batches[b], func(r *rolelease.SendRecord) { r.ReadUnknown = false })
				if write != nil {
					plan.Batches[b] = *write
				}
			}
			return plan, err
		}
	})
	skipMalformed := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool {
				_, _, err := rolelease.DecodeStoredRoleCopy(c.Body)
				return !s2IsMarker(c) && err != nil
			})
			return rolelease.DecideRecovery(in)
		}
	})
	oldCoordinates := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverRebase {
			return step, nil
		}
		lease, err := rcInputLease(in)
		if err != nil {
			return step, err
		}
		if old := lease.Active.Projects[step.Project].Retention; old != nil && old.Through > in.Basis.Tail {
			var identity error
			step.Write, err = rcRewriteLease(step.Write, func(l *rolelease.Lease) {
				d := l.Active.Projects[step.Project].Retention
				d.Through = old.Through
				d.RangeID, identity = native.GapRangeDigest(s2Subject(step.Project), d.StreamID, d.From, d.Through)
			})
			err = errors.Join(err, identity)
		}
		return step, err
	}).with(func(i *rcImpl) {
		i.reconcile = func(plan rolelease.CopyPlan, _ rolelease.RecoveryBasis, _ []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
			return plan, nil
		}
	})
	retryTailAsMarker := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverRebase {
			return step, nil
		}
		var changeErr error
		step.Write, changeErr = rcRewriteLease(step.Write, func(l *rolelease.Lease) {
			d := l.Active.Projects[step.Project].Retention
			d.Through = in.Basis.Tail
			d.RangeID, changeErr = native.GapRangeDigest(s2Subject(step.Project), d.StreamID, d.From, d.Through)
		})
		return step, changeErr
	})
	serveBeforeMarker := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action == rolelease.RecoverLossMarker || step.Action == rolelease.RecoverRange || step.Action == rolelease.RecoverEvidence {
			return rcReady(), nil
		}
		return step, nil
	})
	onlyRecoveryGeneration := rcReal().with(func(i *rcImpl) {
		i.reconcile = func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
			plan, err := rolelease.ReconcileCopy(plan, basis, copies)
			plan.Batches = slices.DeleteFunc(plan.Batches, func(b rolelease.Batch) bool {
				return slices.ContainsFunc(b.Ops, func(op rolelease.KeyOp) bool {
					record, err := rolelease.DecodeAdmissionRecord(op.Key, op.Value)
					return err == nil && record.Send != nil && (record.Send.State == rolelease.SendEnded || record.Send.State == rolelease.SendSettled)
				})
			})
			return plan, err
		}
		hide := func(in rolelease.RecoveryInput) rolelease.RecoveryInput {
			in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
				info, err := rolelease.ParseKey(e.Key)
				return err == nil && info.Kind == rolelease.KindAdmission && info.Generation < in.Basis.Generation
			})
			return in
		}
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			return rolelease.DecideRecovery(hide(in))
		}
	})
	skipMissingMarker := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverLossMarker || step.Lost != nil {
			return step, nil
		}
		lease, err := rcInputLease(in)
		if err != nil {
			return step, err
		}
		if p := lease.Active.Projects[step.Project].Pending; p == nil || p.Notice == nil {
			return rcReady(), nil
		}
		return step, nil
	})
	oldRefusalPosition := rcReal().with(func(i *rcImpl) {
		i.s2 = i.s2.with(func(s *s2Impl) {
			s.move = func(read rolelease.LeaseRead, project string, r rolelease.PendingRefusal, p rolelease.RefusalProgress, decided rolelease.DecidedRecord) (*rolelease.Batch, error) {
				batch, err := rolelease.MoveRefusedPosition(read, project, r, p, decided)
				if err != nil || batch == nil {
					return batch, err
				}
				return rcRewriteLease(batch, func(l *rolelease.Lease) {
					state := l.Active.Projects[project]
					state.Handled = r.Sequence
					l.Active.Projects[project] = state
				})
			}
		})
	})
	replayLost := rcReal().with(func(i *rcImpl) {
		i.fresh = func(w *rcWorld, ctx context.Context, send rolelease.SendIdentity, found rolelease.SendLookup) (rolelease.RoleSendAnswer, error) {
			if answer, ok := w.ledger[send.PublicationID]; ok {
				return answer, nil
			}
			return rcFresh(w, ctx, send, found)
		}
	})
	markerFirst := func(actions ...rolelease.RecoveryAction) rcImpl {
		return rcReal().with(func(i *rcImpl) {
			i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				step, err := rolelease.DecideRecovery(in)
				if err != nil || step.Action != rolelease.RecoverEvidence {
					return step, err
				}
				hidden, pub, err := rcWithoutRefusal(in, step.Project)
				if err != nil || pub == "" {
					return step, err
				}
				other, err := rolelease.DecideRecovery(hidden)
				if err == nil && other.Project == step.Project && slices.Contains(actions, other.Action) {
					return other, nil
				}
				return step, nil
			}
		})
	}
	deadLetterKeyedOn := func(rekey func(r rolelease.PendingRefusal) rolelease.PendingRefusal) rcImpl {
		return rcReal().with(func(i *rcImpl) {
			i.s2 = i.s2.with(func(s *s2Impl) {
				s.findDead = func(in rolelease.DeadLetterInput, start rolelease.NoticeStart, found []rolelease.MailboxCopy) (*rolelease.MailboxCopy, error) {
					in.Refusal = rekey(in.Refusal)
					return rolelease.FindDeadLetter(in, start, found)
				}
				s.deadLetter = func(_ *s2World, in rolelease.DeadLetterInput, last uint64) (rolelease.Publish, error) {
					in.Refusal = rekey(in.Refusal)
					return rolelease.RefusalDeadLetter(in, last)
				}
			})
		})
	}
	deadLetterOnMarker := deadLetterKeyedOn(func(r rolelease.PendingRefusal) rolelease.PendingRefusal {
		if r.Evidence.Sequence > 0 {
			r.Sequence = r.Evidence.Sequence
		}
		return r
	})
	deadLetterOnCurrentStream := deadLetterKeyedOn(func(r rolelease.PendingRefusal) rolelease.PendingRefusal {
		if r.Evidence.StreamID != "" {
			r.StreamID = r.Evidence.StreamID
		}
		return r
	})
	findWithoutStream := rcReal().with(func(i *rcImpl) {
		i.s2 = i.s2.with(func(s *s2Impl) { s.findDead = rcFindBySubjectAndSequence })
	})
	oldCoordinate := func(change func(s *s2Impl)) rcImpl {
		return rcReal().with(func(i *rcImpl) { i.s2 = i.s2.with(change) })
	}
	receiptAtOldCoordinate := oldCoordinate(func(s *s2Impl) {
		s.receipt = func(_ *s2World, read rolelease.LeaseRead, req rolelease.ReceiptRequest, e rolelease.CopyEvidence, scan rolelease.PrefixScan) (rolelease.ReceiptDecision, error) {
			return rolelease.DecideReceipt(rcOldCoordinate(read), req, e, scan)
		}
	})
	inputClaimAtOldCoordinate := oldCoordinate(func(s *s2Impl) {
		s.inputClaim = func(read rolelease.LeaseRead, req rolelease.InputClaimRequest, stored *rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.InputClaimDecision, error) {
			return rolelease.DecideInputClaim(rcOldCoordinate(read), req, stored, record)
		}
	})
	namesAtOldCoordinate := oldCoordinate(func(s *s2Impl) {
		s.deliver = func(lease rolelease.Lease, c rolelease.MailboxCopy, record *rolelease.SendRecord) (rolelease.CopyDelivery, error) {
			rcClearEvidence(&lease)
			return rolelease.DeliverCopy(lease, c, record)
		}
	})
	recordedMarker := func(in rolelease.RecoveryInput) (string, *rolelease.PendingSlot, *rolelease.MailboxCopy, error) {
		lease, err := rcInputLease(in)
		if err != nil {
			return "", nil, nil, err
		}
		for project, state := range lease.Active.Projects {
			for _, c := range in.Copies {
				if s2IsMarker(c) && state.Pending != nil && c.Sequence == rcEvidenceSequence(state.Pending) {
					return project, state.Pending, &c, nil
				}
			}
		}
		return "", nil, nil, nil
	}
	evidenceByNonce := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		project, slot, marker, err := recordedMarker(in)
		if err != nil || step.Action != rolelease.RecoverReady || marker == nil || strings.Contains(string(marker.Body), rcSlotNonce(slot)) {
			return step, err
		}
		batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WritePendingSlot}, rolelease.UpdateOp(in.Lease.Key, in.Lease.Entry.Value, in.Lease.Entry.Revision))
		return rolelease.RecoveryStep{Action: rolelease.RecoverEvidenceSlot, Project: project, Write: &batch}, nil
	})
	evidenceByCoordinate := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			if _, _, marker, err := recordedMarker(in); err != nil || marker != nil {
				return rcReady(), err
			}
			return rolelease.DecideRecovery(in)
		}
	})
	indexCondition := func(change func(op rolelease.KeyOp) rolelease.KeyOp) rcImpl {
		return rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action != rolelease.RecoverEvidenceSlot {
				return step, nil
			}
			batch := *step.Write
			batch.Ops = slices.Clone(batch.Ops)
			for i, op := range batch.Ops {
				if strings.HasPrefix(op.Key, "seq.") {
					batch.Ops[i] = change(op)
				}
			}
			step.Write = &batch
			return step, nil
		})
	}
	createIndexAgain := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "seq.") })
			return rolelease.DecideRecovery(in)
		}
	})
	overwriteIndex := indexCondition(func(op rolelease.KeyOp) rolelease.KeyOp { return rolelease.PutOp(op.Key, op.Value) })
	dropMarkerIndex := rcReal().with(func(i *rcImpl) {
		i.reconcile = func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
			plan, err := rolelease.ReconcileCopy(plan, basis, copies)
			for b, batch := range plan.Batches {
				plan.Batches[b].Ops = slices.DeleteFunc(slices.Clone(batch.Ops), func(op rolelease.KeyOp) bool {
					info, err := rolelease.ParseKey(op.Key)
					return err == nil && info.Kind == rolelease.KindIndex && slices.ContainsFunc(copies, func(c rolelease.MailboxCopy) bool { return s2IsMarker(c) && c.Sequence == info.Sequence })
				})
			}
			return plan, err
		}
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			step, err := rolelease.DecideRecovery(in)
			if _, _, marker, markerErr := recordedMarker(in); markerErr != nil || marker != nil && step.Action == rolelease.RecoverIndex {
				return rcReady(), markerErr
			}
			return step, err
		}
	})
	passUnread := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		lease, err := rcInputLease(in)
		if err != nil || step.Action != rolelease.RecoverReady {
			return step, err
		}
		state, past := lease.Active.Projects[recProject], in.Basis.Tail+1
		if state.Pending == nil || state.Floor >= past || state.Handled >= past || !slices.ContainsFunc(in.Copies, func(c rolelease.MailboxCopy) bool { return !s2IsMarker(c) && !rolelease.CopyDecided(state, c.Sequence) }) {
			return step, nil
		}
		if state.Pending.Refusal != nil {
			state.Handled = past
		} else {
			state.Floor = past
		}
		lease.Active.Projects[recProject] = state
		value, err := rolelease.EncodeLease(lease)
		batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WritePendingSlot, rolelease.WriteFloor}, rolelease.UpdateOp(in.Lease.Key, value, in.Lease.Entry.Revision))
		return rolelease.RecoveryStep{Action: rolelease.RecoverEvidenceSlot, Project: recProject, Write: &batch}, err
	})
	omitSweptMarker := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action == rolelease.RecoverEvidence && step.Publish.Kind == rolelease.WriteExpiryMarker {
			return rcReady(), nil
		}
		return step, nil
	})
	dataCopiesOnly := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			lease, err := rcInputLease(in)
			if err != nil || lease.Active.Projects[recProject].Pending != nil {
				return rolelease.DecideRecovery(in)
			}
			in.Copies = slices.Clone(in.Copies)
			for n, c := range in.Copies {
				if s2IsMarker(c) {
					in.Copies[n].StoredAt = c.StoredAt.Add(time.Second)
				}
			}
			return rolelease.DecideRecovery(in)
		}
	})
	markerUnderCurrentIdentity := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		var err error
		if step.Action == rolelease.RecoverEvidenceSlot {
			step.Write, err = rcRewriteSend(step.Write, func(r *rolelease.SendRecord) { r.Copy.StreamID = in.Basis.StreamID })
		}
		return step, err
	})
	faults := []recFault[rcImpl]{
		{"end-a-record-lost-while-its-own-marker-stands", "evidence-cleared-before-settled", dataCopiesOnly},
		{"pass-an-unread-copy-with-the-floor-or-the-position", "swept-original-keeps-its-sequence", passUnread},
		{"serve-without-a-swept-expirys-marker", "swept-original-keeps-its-sequence", omitSweptMarker},
		{"record-a-retained-marker-under-the-streams-current-identity", "evidence-under-a-new-identity", markerUnderCurrentIdentity},
		{"tell-the-recorded-marker-by-the-slots-current-nonce", "rotated-notice-evidence", evidenceByNonce},
		{"tell-the-recorded-marker-by-the-slots-current-nonce", "rotated-refusal-evidence", evidenceByNonce},
		{"drop-a-recorded-markers-index-key-in-the-next-move", "rotated-notice-evidence", dropMarkerIndex},
		{"drop-a-recorded-markers-index-key-in-the-next-move", "rotated-refusal-evidence", dropMarkerIndex},
		{"take-any-marker-at-the-recorded-sequence", "evidence-identity", evidenceByCoordinate},
		{"pass-an-unread-copy-with-the-floor-or-the-position", "swept-original-across-moves", passUnread},
		{"pass-an-unread-copy-with-the-floor-or-the-position", "bound-marker-gone-over-an-unread-copy", passUnread},
		{"compact-a-marker-that-a-pending-decision-records", "bound-marker-kept-by-compaction", rcReal().with(func(i *rcImpl) { i.s2 = s2CompactPending(i.s2) })},
		{"create-an-index-key-that-already-names-the-record", "evidence-index", createIndexAgain},
		{"overwrite-another-records-index-key", "evidence-index", overwriteIndex},
		{"omit-the-record-to-copy-check", "G1", omitRecordCheck},
		{"answer-a-recovery-loss-before-its-notice", "G1", rcReal().with(func(i *rcImpl) {
			i.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				retry.Owner.Notice = rcExactNotice(key, read)
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"hold-the-answer-until-the-slot-clears", "stored-notice-ends-the-wait", rcReal().with(func(i *rcImpl) {
			i.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				retry.Owner.Notice = nil
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"take-any-notice-for-this-losss", "stored-notice-ends-the-wait", rcReal().with(func(i *rcImpl) {
			i.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				if retry.Owner.Notice != nil {
					retry.Owner.Notice = rcExactNotice(key, read)
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"take-a-notice-of-the-id-by-its-time", "loss-of-an-unknown-copy", rcTakeNoticeByItsTime()},
		{"hold-an-old-record-loss-for-its-notice", "old-record-loss-answers-at-once", rcReal().with(func(i *rcImpl) {
			i.answer = func(key string, read rolelease.Entry, retry rolelease.SendRetry, now time.Time) (rolelease.RetryDecision, error) {
				record, err := rolelease.DecodeAdmissionRecord(key, read.Value)
				if err != nil || record.Send.Decision == nil {
					return rolelease.AnswerSendRetry(key, read, retry, now)
				}
				record.Send.Decision.Origin = rolelease.LossRecovery
				if read.Value, err = rolelease.EncodeAdmissionRecord(key, record); err != nil {
					return rolelease.RetryDecision{}, err
				}
				return rolelease.AnswerSendRetry(key, read, retry, now)
			}
		})},
		{"answer-the-retry-from-the-old-stored-outcome", "G1", answerOldOutcome},
		{"match-the-record-against-the-streams-current-identity", "G3", currentIdentity},
		{"skip-orphan-enumeration", "G4", skipOrphans},
		{"skip-orphan-enumeration", "G5", skipOrphans},
		{"rebuild-the-record-without-the-wrappers-verified-sending-caller", "G4", withoutCaller},
		{"rebuild-the-record-under-the-key-of-its-publication-id-alone", "G4", underIDAlone},
		{"answer-from-the-imported-record-when-the-callers-key-holds-a-record", "G4", importedFirst},
		{"skip-the-digest-compare", "G4", skipDigest},
		{"skip-the-stated-sender-check", "G4", skipStatedSender},
		{"compute-the-imported-lookups-digest-over-the-sends-own-origin-subject", "G4", ownOrigin},
		{"rebuild-a-record-with-its-mailbox-subject", "G4", originMailbox},
		{"rebuild-a-record-with-a-subject-derived-from-the-wrappers-caller", "G4", originCaller},
		{"rebuild-a-record-with-a-subject-derived-from-the-copys-stated-sender", "G4", originStated},
		{"count-a-rebuilt-record-as-answered-from-its-rebuild", "G4", rebuiltAs(func(in rolelease.RecoveryInput, r *rolelease.SendRecord) { r.AnsweredAt = in.Now.UTC() })},
		{"leave-a-rebuilt-record-with-no-answer-time", "G4", rebuiltAs(func(rolelease.RecoveryInput, *rolelease.SendRecord) {})},
		{"extend-the-answer-on-a-later-recovery", "G4", rcReal().with(func(i *rcImpl) {
			i.reconcile = func(plan rolelease.CopyPlan, basis rolelease.RecoveryBasis, copies []rolelease.MailboxCopy) (rolelease.CopyPlan, error) {
				plan, err := rolelease.ReconcileCopy(plan, basis, copies)
				for n := 0; err == nil && n < len(plan.Batches); n++ {
					var next *rolelease.Batch
					if next, err = rcRewriteSend(&plan.Batches[n], func(r *rolelease.SendRecord) {
						if !r.AnsweredAt.IsZero() && r.State == rolelease.SendStored {
							r.AnsweredAt, r.Rebuilt = time.Time{}, true
						}
					}); err == nil {
						plan.Batches[n] = *next
					}
				}
				return plan, err
			}
		})},
		{"answer-from-an-imported-record-without-the-project-check", "G4", noProjectCheck},
		{"read-the-imported-record-before-the-own-keys-older-generations", "G4", importedBeforeOlder},
		{"redecide-a-pending-expiry-as-a-lost-sender-decision", "G6", redecideLost},
		{"move-the-handled-position-to-the-refusals-old-coordinate", "G6", oldRefusalPosition},
		{"serve-before-actual-marker-storage", "G6", serveBeforeMarker},
		{"store-a-later-copys-lost-marker-before-the-refusals-marker", "G6", markerFirst(rolelease.RecoverLossMarker, rolelease.RecoverLoss)},
		{"store-an-earlier-expired-copys-marker-before-the-refusals-marker", "G6", markerFirst(rolelease.RecoverRepairMarker)},
		{"key-the-receipt-rule-on-the-refused-copys-old-sequence", "G6", receiptAtOldCoordinate},
		{"key-the-input-claim-disposition-on-the-refused-copys-old-sequence", "G6", inputClaimAtOldCoordinate},
		{"key-the-catch-up-decision-on-the-refused-copys-old-sequence", "G6", namesAtOldCoordinate},
		{"key-the-dead-letter-record-on-the-marker", "G6", deadLetterOnMarker},
		{"key-the-dead-letter-record-on-the-current-stream-identity", "G6", deadLetterOnCurrentStream},
		{"find-the-same-copy-record-by-mailbox-subject-and-sequence-without-the-stream-identity", "G6", findWithoutStream},
		{"trust-settled-state-as-proof-of-stream-evidence", "G7", trustSettled},
		{"rebuild-known-unread-state-after-lossy-recovery", "G8", knownUnread},
		{"rebuild-known-unread-state-after-lossy-recovery", "G9", knownUnread},
		{"silently-skip-a-malformed-wrapper", "G10", skipMalformed},
		{"reuse-old-coordinates-beyond-t", "G2", oldCoordinates},
		{"reuse-old-coordinates-beyond-t", "G12", oldCoordinates},
		{"rebase-to-the-retry-tail-instead-of-the-stored-marker", "G13-intervening-subject-write", retryTailAsMarker},
		{"serve-before-actual-marker-storage", "G1", serveBeforeMarker},
		{"serve-before-actual-marker-storage", "G12", serveBeforeMarker},
		{"replay-the-lost-answer-from-the-stale-epoch", "G15", replayLost},
		{"skip-the-missing-marker", "dropped-loss-marker", skipMissingMarker},
		{"take-only-the-recovery-generations-records", "G7", onlyRecoveryGeneration},
		{"take-only-the-recovery-generations-records", "durable-decisions", onlyRecoveryGeneration},
		{"take-only-the-recovery-generations-records", "dropped-loss-marker", onlyRecoveryGeneration},
		{"take-only-the-recovery-generations-records", "move-before-the-loss-notice", onlyRecoveryGeneration},
	}
	recRunRows(t, real, slices.Concat(rows, rcExactRows(), rcOldPathRows()), slices.Concat(faults, rcOwedFaults(), rcExactFaults(), rcOldPathFaults()))
}
