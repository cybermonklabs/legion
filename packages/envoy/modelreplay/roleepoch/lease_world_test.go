package roleepoch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	lrRole        = "ALPHA.reviewer"
	lrRoleName    = "reviewer"
	lrOrigin      = "envoy.roles.v1.send.session.ses_02sender"
	lrSender      = "ses_02sender"
	lrEnvelope    = `{"event_id":"e-1","source":"agent","source_event_id":"se-1","topic":"roles.ALPHA.reviewer","dedupe_key":"dk-1","issued_at":1766597581,"payload_summary":"a summary","payload":"hello","trace_id":"t-1","sender":{"session_id":"ses_02sender"}}`
	lrNoticeTopic = "notifications.envoy.kept.session.ALPHA.ses_02sender"
	lrWakeTopic   = "notifications.legion.wake"
	lrNotesStream = "99999999999999999999999999999999"
	lrRecoveryID  = rolelease.BootstrapRecoveryID
	lrPage        = 1
	lrMaxCopies   = 1 << 10
)

var lrProjects = map[string]string{"a": "ALPHA", "b": "BRAVO"}

func lrProject(p string) string { return lrProjects[p] }

func lrModelProject(code string) string {
	for model, project := range lrProjects {
		if project == code {
			return model
		}
	}
	return ""
}

func lrSession(s string) string {
	if s == "" {
		return ""
	}
	return "ses_lease_" + s
}

func lrProcess(p string) string {
	if p == "" {
		return ""
	}
	return "proc-" + strings.TrimPrefix(p, "p")
}

func lrSees(who string) []string {
	var projects []string
	for _, p := range sees[who] {
		projects = append(projects, lrProject(p))
	}
	return projects
}

var lrPubs = func() []string {
	ids := make([]string, 64)
	for n := range ids {
		for salt := 0; ids[n] == ""; salt++ {
			id := fmt.Sprintf("pub-%d-%d", n, salt)
			first, err := strconv.ParseUint(rolelease.SendKeyHash(lrCaller(), id)[:2], 16, 8)
			if err != nil {
				panic(err)
			}
			if int(first)*len(ids)/256 == n {
				ids[n] = id
			}
		}
	}
	return ids
}()

func lrPub(n int64) string {
	if n < 0 || n >= int64(len(lrPubs)) {
		panic(fmt.Sprintf("the replay names publications 0 to %d, not %d", len(lrPubs)-1, n))
	}
	return lrPubs[n]
}

func lrRefusalReason(pub int64) string {
	if pub%2 != 0 {
		return native.AgentInputRefused
	}
	return "unsupported_input"
}

func lrStream(history int64) string { return fmt.Sprintf("%032x", 0x5eed0000+history) }

// lrBucketStream is the identity of the lease bucket's stream that a recreation or a restore at step k gives.
func lrBucketStream(k int) string { return fmt.Sprintf("%032x", 0xb0c4e70000+k) }

func lrActivationID(id int64) string { return fmt.Sprintf("%032x", id) }

func lrSubject(project string) string {
	subject, err := native.RoleMailboxSubject(project, lrRoleName)
	if err != nil {
		panic(err)
	}
	return subject
}

func lrDeadLetterSubject(project string) string {
	subject, err := native.RoleDeadLetterSubject(project, lrRoleName)
	if err != nil {
		panic(err)
	}
	return subject
}

func lrScope(who string) rolelease.ReadScope {
	scope, err := rolelease.ReadCaller{Projects: lrSees(who)}.Scope()
	if err != nil {
		panic(err)
	}
	return scope
}

func lrCaller() rolelease.SendingCaller {
	return rolelease.SendingCaller{Kind: rolelease.CallerSession, Identity: "agent-1", Session: lrSender}
}

func lrIDHash(pub int64) string { return rolelease.SendKeyHash(lrCaller(), lrPub(pub)) }

func lrDigest(pub int64) string {
	digest, err := native.ComputePublicationDigest(lrSender, native.MsgIDPublicationID(lrPub(pub)), lrOrigin)
	if err != nil {
		panic(err)
	}
	return digest.String()
}

func lrAdmissionKey(generation uint64, pub int64) string {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: generation, IDHash: lrIDHash(pub)})
	if err != nil {
		panic(err)
	}
	return key
}

type lrBijection[M comparable] struct {
	to   map[M]string
	from map[string]M
}

func newLRBijection[M comparable]() lrBijection[M] {
	return lrBijection[M]{to: map[M]string{}, from: map[string]M{}}
}

func (b lrBijection[M]) match(m M, code string) bool {
	if got, ok := b.to[m]; ok {
		return got == code
	}
	if _, ok := b.from[code]; ok {
		return false
	}
	b.to[m], b.from[code] = code, m
	return true
}

type lrImpl struct {
	expire        func(w *lrWorld, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error)
	admit         func(in rolelease.SendAdmissionInput) (rolelease.SendAdmission, error)
	copy          func(record rolelease.SendRecord, streamID string, predecessor uint64) (rolelease.Publish, error)
	end           func(w *lrWorld, key string, read rolelease.Entry, now time.Time) (rolelease.SendRecord, *rolelease.Batch, error)
	settleBinding func(key string, read rolelease.Entry, binding rolelease.FenceBinding, s rolelease.ActionSettlement) (*rolelease.Batch, error)
	applyMove     func(key string, read rolelease.Entry, apply rolelease.MoveApply) (*rolelease.Batch, error)
	switchForward func(read rolelease.ForwardRead, now time.Time, evidence string) (rolelease.Batch, error)
	skip          string

	// disturb runs before each write that carries a recovery's pin, and keepPin leaves a lost pin in place.
	disturb func(w *lrWorld)
	keepPin bool
}

func lrReal() lrImpl {
	return lrImpl{
		expire: func(_ *lrWorld, read rolelease.LeaseRead, c rolelease.MailboxCopy, record rolelease.SendRecord, scan rolelease.PrefixScan, now time.Time) (rolelease.ExpiryDecision, error) {
			return rolelease.DecideExpiry(read, c, record, scan, now)
		},
		admit: rolelease.DecideSendAdmission,
		copy:  rolelease.SendCopy,
		end: func(w *lrWorld, key string, read rolelease.Entry, now time.Time) (rolelease.SendRecord, *rolelease.Batch, error) {
			record, _, err := w.admission(key)
			if err != nil {
				return record, nil, err
			}
			ended, batch, err := rolelease.EndRecord(key, read, w.copyRead(record.Project), now)
			return ended, &batch, err
		},
		settleBinding: rolelease.SettleBinding,
		applyMove:     rolelease.ApplyMoveSend,
		switchForward: rolelease.SwitchForward,
	}
}

type lrPaused struct {
	write   *rolelease.Batch
	project string
	seq     uint64
}

type lrWorld struct {
	impl        lrImpl
	ctx         context.Context
	states      []decodedState
	times       lrSchedule
	k           int
	journal     *leasetest.Journal
	leases      *leasetest.Bucket
	mailbox     *leasetest.Mailbox
	notes       *leasetest.Mailbox
	object      *leasetest.GenerationObject
	presence    *leasetest.Presence
	gen         uint64
	nonces      lrBijection[int64]
	facts       lrFacts
	placed      map[lrPlace]time.Time
	stamps      map[string]stamp
	bodies      map[genObject]rolelease.GenerationBody
	records     map[int64]string
	snapshot    leasetest.BucketCut
	legacyRev   uint64
	paused      *lrPaused
	scan        *rolelease.PrefixScan
	host        map[string]int64
	boundaries  int
	faulty      map[*rolelease.Batch]bool
	faultLanded int
	snapshotGen uint64
	replaced    int
	snapshotted lrFacts
	helpers     map[int64]lrHelper
	attempt     *lrAttempt
	recovery    *lrRecovery
	recovered   bool
	started     rolelease.GenerationBody
	cuts        map[uint64]leasetest.MailboxCut
	digests     map[native.PublicationDigest]int64
	ended       map[string]uint64

	// The identities that the streams themselves state: the lease bucket's, new with each recreation and
	// each restore, and the one that the mailbox's recovery record says it was given.
	bucketID, mailboxRecord string
}

type lrHeld struct {
	push  string
	scope *rolelease.HolderScope
	at    time.Time
}

func lrHold(who string, at time.Time) lrHeld {
	id, scope := leasetest.Context(lrSession(who), lrSees(who)...)
	return lrHeld{push: id, scope: &scope, at: at}
}

type lrFacts struct {
	held       map[uint64]lrHeld
	answered   map[int64]time.Time
	created    map[int64]time.Time
	barrier    rolelease.StreamPosition
	boundary   string
	prepareAck uint64
	deadline   time.Time
	drain      rolelease.DrainState
	quiesced   *rolelease.Quiesced
	imported   *rolelease.ImportDescriptor
	recovered  *rolelease.RecoveryRef
	complete   map[string]rolelease.Complete
}

func newLRFacts() lrFacts {
	return lrFacts{held: map[uint64]lrHeld{}, answered: map[int64]time.Time{}, created: map[int64]time.Time{}, complete: map[string]rolelease.Complete{}}
}

func (f lrFacts) clone() lrFacts {
	f.held, f.answered, f.created, f.complete = maps.Clone(f.held), maps.Clone(f.answered), maps.Clone(f.created), maps.Clone(f.complete)
	return f
}

func (f lrFacts) carry(from, to uint64) {
	if _, held := f.held[to]; !held {
		f.held[to] = f.held[from]
	}
}

func (f lrFacts) follow(records map[int64]record, now time.Time, answeredAt func(pub int64, r record) time.Time) {
	maps.DeleteFunc(f.created, func(pub int64, _ time.Time) bool { _, held := records[pub]; return !held })
	maps.DeleteFunc(f.answered, func(pub int64, _ time.Time) bool { return !records[pub].Answered })
	for pub, r := range records {
		if _, known := f.created[pub]; r.State == "accepting" && !known {
			f.created[pub] = now
		}
		if _, known := f.answered[pub]; r.Answered && !known {
			f.answered[pub] = answeredAt(pub, r)
		}
	}
}

type lrPlace struct {
	stream string
	seq    uint64
}

func (w *lrWorld) place(seq uint64, at time.Time) {
	if where := (lrPlace{w.streamID(), seq}); w.placed[where].IsZero() {
		w.placed[where] = at
	}
}

func (w *lrWorld) now() time.Time { return w.times.at[w.k] }

func (w *lrWorld) state() decodedState { return w.states[w.k] }

func (w *lrWorld) before() decodedState { return w.states[w.k-1] }

func (w *lrWorld) streamID() string { return lrStream(w.state().Mailbox.History) }

// streams are the present identities of both streams, which every stamp, pin and complete key names.
func (w *lrWorld) streams() rolelease.StreamIdentities {
	return rolelease.StreamIdentities{Lease: w.bucketID, Mailbox: w.streamID()}
}

type lrWritten struct {
	landed, stored int
	token          string
}

func (w *lrWorld) written() lrWritten {
	landed := len(w.journal.Landed()) - len(w.journal.Of(rolelease.WriteIndexKey))
	object, _ := w.object.Read(w.ctx)
	return lrWritten{landed: landed, stored: len(w.mailbox.Stored()) + len(w.notes.Stored()), token: object.Token}
}

func newLRWorld(states []decodedState, impl lrImpl) (*lrWorld, error) {
	times, err := lrTimes(states)
	if err != nil {
		return nil, err
	}
	journal := leasetest.NewJournal()
	w := &lrWorld{
		impl: impl, ctx: context.Background(), states: states, times: times, journal: journal,
		leases:   leasetest.NewBucket(rolelease.LeaseBucket, journal),
		mailbox:  leasetest.NewMailbox("ENVOY_MAILBOXES", lrStream(states[0].Mailbox.History), journal),
		notes:    leasetest.NewMailbox("ENVOY_NOTIFICATIONS", lrNotesStream, journal),
		object:   leasetest.NewGenerationObject(),
		presence: leasetest.NewPresence(),
		nonces:   newLRBijection[int64](), placed: map[lrPlace]time.Time{}, stamps: map[string]stamp{},
		bodies: map[genObject]rolelease.GenerationBody{}, records: map[int64]string{}, host: map[string]int64{},
		faulty: map[*rolelease.Batch]bool{}, cuts: map[uint64]leasetest.MailboxCut{},
		digests: map[native.PublicationDigest]int64{}, ended: map[string]uint64{}, facts: newLRFacts(), bucketID: lrBucketStream(0),
	}
	s := states[0]
	w.gen = uint64(s.World.Object.Generation)
	if s.Lease.State == "active" {
		w.gen = uint64(s.Lease.Pair.Generation)
	}
	if s.Lease.Holder != "" {
		for g := range s.Bucket.Generations {
			w.facts.held[uint64(g)] = lrHold(s.Lease.Holder, times.claimed)
		}
	}
	if err := w.fixtureCompletes(); err != nil {
		return nil, err
	}
	w.snapshotted = w.facts.clone()
	w.snapshotted.follow(s.World.Snapshot.Bucket.Records, times.at[0], w.fixtureAnswer)
	return w, w.materialize()
}

// completed is what the complete key of the generation that a move ends now must hold: its source and the
// identities of the two streams.
func (w *lrWorld) completed(generation, from uint64) rolelease.Complete {
	return rolelease.Complete{Generation: generation, From: from, StreamID: w.bucketID, MailboxStreamID: w.streamID()}
}

func (w *lrWorld) fixtureCompletes() error {
	var from uint64
	for _, g := range slices.Sorted(maps.Keys(w.state().Bucket.Generations)) {
		if !w.state().Bucket.Generations[g].Complete {
			continue
		}
		key, err := rolelease.CompleteKey(uint64(g))
		if err != nil {
			return err
		}
		w.facts.complete[key] = w.completed(uint64(g), from)
		from = uint64(g)
	}
	return nil
}

func (w *lrWorld) fixtureAnswer(pub int64, r record) time.Time {
	return w.times.answeredAt(0, r.Original, pub)
}

func (w *lrWorld) materialize() error {
	s := w.state()
	moved, err := rolelease.EncodeAccountsMoved(rolelease.AccountsMovedKey, rolelease.AccountsMoved{MovedAt: lrBase.Add(-time.Hour)})
	if err != nil {
		return err
	}
	w.leases.Put(rolelease.AccountsMovedKey, moved)
	for _, o := range s.World.Objects {
		w.bodies[o] = w.fixtureBody(o)
	}
	if _, err := w.object.Create(w.fixtureBody(s.World.Object)); err != nil {
		return err
	}
	if s.Bucket.Stamp.Kind != "none" {
		value, err := rolelease.EncodeStamp(w.fixtureStamp(s.Bucket.Stamp))
		if err != nil {
			return err
		}
		w.leases.Put(rolelease.StampKey, value)
	}
	if s.Forward.Started {
		if err := w.startForward(); err != nil {
			return err
		}
	}
	for _, g := range slices.Sorted(maps.Keys(s.Bucket.Generations)) {
		keys := s.Bucket.Generations[g]
		if keys.Complete {
			key, err := rolelease.CompleteKey(uint64(g))
			if err != nil {
				return err
			}
			value, err := rolelease.EncodeComplete(w.facts.complete[key])
			if err != nil {
				return err
			}
			w.leases.Put(key, value)
		}
		if keys.Lease && uint64(g) != w.gen {
			l := s.Lease
			for _, p := range s.Ledger.Pairs {
				if p.Generation == g {
					l.Pair = p
				}
			}
			if err := w.putLease(uint64(g), l); err != nil {
				return err
			}
		}
	}
	for _, seq := range slices.Sorted(maps.Keys(s.Mailbox.Entries)) {
		if err := w.fixtureEntry(seq, s.Mailbox.Entries[seq]); err != nil {
			return fmt.Errorf("fixture message %d: %w", seq, err)
		}
	}
	if err := w.fixtureDeadLetters(); err != nil {
		return err
	}
	for _, n := range s.Mailbox.Notices {
		slot := rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
			PublicationID: lrPub(n.Pub), Digest: lrDigest(n.Pub), Reason: rolelease.NoticeReason(n.Reason),
			ReadState: rolelease.ReadState(n.ReadState), Nonce: w.fixtureNonce(n.Nonce), EvidenceStreamID: w.streamID(),
		}}
		if n.Reason == "refused" {
			slot = rolelease.PendingSlot{Refusal: &rolelease.PendingRefusal{PublicationID: lrPub(n.Pub), Digest: lrDigest(n.Pub), Nonce: w.fixtureNonce(n.Nonce)}}
		}
		p, err := rolelease.SenderNotice(slot, lrNoticeTopic, nil, lrNotice(slot, w.statedCopy(n)))
		if err != nil {
			return err
		}
		if _, err := w.publish(w.notes, p); err != nil {
			return err
		}
	}
	if s.Lease.State != "absent" {
		if err := w.putLease(w.gen, s.Lease); err != nil {
			return err
		}
	}
	for p, position := range s.World.Host.Position {
		w.host[p] = position
	}
	for _, o := range append([]genObject{s.World.Object}, s.World.Objects...) {
		if o.State == "serving" && o.Stamp == s.Bucket.Stamp {
			w.started = w.bodies[o]
			break
		}
	}
	if err := w.materializeSnapshot(s.World.Snapshot); err != nil {
		return err
	}
	return w.settleFixture(w.gen, s.Bucket.Records)
}

func (w *lrWorld) settleFixture(generation uint64, records map[int64]record) error {
	for _, pub := range slices.Sorted(maps.Keys(records)) {
		if !records[pub].Ended {
			continue
		}
		key := lrAdmissionKey(generation, pub)
		settled, _, err := w.admission(key)
		if err != nil {
			return err
		}
		settled.State = rolelease.SendSettled
		for _, d := range w.state().Ledger.Decisions {
			if d.Pub != pub || d.Kind == "handled" {
				continue
			}
			settled.Decision = &rolelease.SendDecision{Reason: rolelease.NoticeReason(d.Kind), Nonce: w.fixtureNonce(d.Nonce), ReadState: rolelease.ReadState(d.ReadState)}
			if d.Kind == "refused" {
				settled.Decision.Reason = rolelease.NoticeRefused
				settled.Decision.Refusal = &rolelease.RefusalFacts{Reason: lrRefusalReason(pub), Holder: lrSession(d.By.Holder), Pair: lrPair(d.By.Pair)}
			}
		}
		value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &settled})
		if err != nil {
			return fmt.Errorf("fixture record of publication %d: %w", pub, err)
		}
		w.leases.Put(key, value)
	}
	return nil
}

func (w *lrWorld) materializeSnapshot(back snapshot) error {
	whole := w.leases.Cut()
	w.snapshotGen = w.gen
	if back.Lease.State == "active" {
		w.snapshotGen = uint64(back.Lease.Pair.Generation)
	}
	if back.Lease.State != "absent" && !reflect.DeepEqual(back.Lease, w.state().Lease) {
		if err := w.putLease(w.snapshotGen, back.Lease); err != nil {
			return err
		}
	}
	for pub := range w.records {
		if _, kept := back.Bucket.Records[pub]; !kept {
			if err := w.removeFixtureRecord(pub); err != nil {
				return err
			}
		}
	}
	if err := w.settleFixture(w.snapshotGen, back.Bucket.Records); err != nil {
		return err
	}
	w.snapshot = w.leases.Cut()
	w.leases.Restore(whole)
	return nil
}

func (w *lrWorld) fixtureDeadLetters() error {
	s := w.state()
	for _, x := range s.Mailbox.DeadLetters {
		project := lrProject(s.Bucket.Records[x.Pub].Project)
		refusal := rolelease.PendingRefusal{
			PublicationID: lrPub(x.Pub), Digest: lrDigest(x.Pub), IDHash: lrIDHash(x.Pub), StreamID: lrStream(x.History), Subject: lrSubject(project), Sequence: uint64(x.Seq),
			Reason: lrRefusalReason(x.Pub), Holder: lrSession(x.By.Holder), Pair: lrPair(x.By.Pair),
		}
		p, err := rolelease.RefusalDeadLetter(w.deadLetterInput(project, refusal), w.lastOn(w.notes, lrDeadLetterSubject(project)))
		if err != nil {
			return err
		}
		if _, err := w.publish(w.notes, p); err != nil {
			return err
		}
	}
	return nil
}

func (w *lrWorld) fixtureNonce(n int64) string {
	if code, ok := w.nonces.to[n]; ok {
		return code
	}
	code := fmt.Sprintf("%032x", n)
	w.nonces.match(n, code)
	return code
}

func (w *lrWorld) fixtureStamp(s stamp) rolelease.Stamp {
	if s.Kind == "moving" {
		return rolelease.MovingStamp(uint64(s.Gen), "fixture", w.streams())
	}
	stamped := rolelease.ServingStamp(uint64(s.Gen), "fixture", fmt.Sprintf("%032x", s.Nonce), w.streams())
	w.stamps[stamped.String()] = s
	return stamped
}

func (w *lrWorld) fixtureBody(o genObject) rolelease.GenerationBody {
	body := rolelease.GenerationBody{Generation: uint64(o.Generation), RecoveryID: lrRecoveryID, State: rolelease.GenerationState(o.State)}
	if o.State == "serving" || o.From > 0 {
		from := uint64(o.From)
		body.From = &from
	}
	if o.Stamp.Kind != "none" {
		text := w.fixtureStamp(o.Stamp).String()
		body.Stamp = &text
	}
	return body
}

func (w *lrWorld) fixtureEntry(seq int64, e entry) error {
	s := w.state()
	at := w.times.storedAt(0, lrCopyKey{seq, e.Pub})
	if e.Kind == "data" {
		key, copy, stored, err := w.storeCopy(e.Pub, lrProject(e.Project), w.fixtureLookup(e.Pub), at)
		if err == nil && !stored {
			err = rolelease.ErrCopyUnverified
		}
		if err != nil {
			return err
		}
		if err := w.complete(key, copy, at); err != nil {
			return err
		}
		if copy.Sequence != uint64(seq) {
			return fmt.Errorf("the copy of publication %d is stored at %d", e.Pub, copy.Sequence)
		}
		if _, recorded := s.Bucket.Records[e.Pub]; !recorded {
			return w.removeFixtureRecord(e.Pub)
		}
		if r := s.Bucket.Records[e.Pub]; r.Answered {
			_, err = w.answerSend(lrAdmissionKey(w.gen, e.Pub), lrProject(e.Project), w.fixtureAnswer(e.Pub, r), "")
		}
		if err == nil && !e.Present {
			err = w.mailbox.Delete(copy.Sequence)
		}
		return err
	}
	reason := rolelease.NoticeExpired
	if e.Kind == "loss" {
		reason = rolelease.NoticeLost
	}
	var nonce int64
	for _, d := range s.Ledger.Decisions {
		if d.Pub == e.Pub {
			nonce = d.Nonce
		}
	}
	notice := rolelease.PendingNotice{
		PublicationID: lrPub(e.Pub), Sequence: uint64(seqOf(s.modelState, e.Pub)), Reason: reason, ReadState: rolelease.ReadUnknown,
		Nonce: w.fixtureNonce(nonce), EvidenceStreamID: w.streamID(), Digest: lrDigest(e.Pub), IDHash: lrIDHash(e.Pub),
	}
	if reason == rolelease.NoticeLost {
		notice.Sequence = 0
	}
	p, err := rolelease.GapMarker(lrRole, lrProject(e.Project), notice)
	if err != nil {
		return err
	}
	p, err = rolelease.BindRoleGapPredecessor(p, w.lastOn(w.mailbox, p.Subject))
	if err != nil {
		return err
	}
	w.mailbox.NextStoredAt(w.times.at[0])
	published, err := w.mailbox.Publish(w.ctx, p)
	w.place(published.Sequence, w.times.at[0])
	w.cut()
	if err == nil && published.Sequence != uint64(seq) {
		err = fmt.Errorf("the marker of publication %d is stored at %d", e.Pub, published.Sequence)
	}
	return err
}

func (w *lrWorld) putLease(generation uint64, l lease) error {
	code, err := w.codeLease(generation, l)
	if err != nil {
		return err
	}
	value, err := rolelease.EncodeLease(code)
	if err != nil {
		return err
	}
	key, err := code.Key()
	if err != nil {
		return err
	}
	w.leases.Put(key, value)
	return nil
}

func (w *lrWorld) codeLease(generation uint64, l lease) (rolelease.Lease, error) {
	code := rolelease.Lease{Generation: generation, Role: lrRole}
	if l.State == "activating" {
		code.Activating = &rolelease.Activating{
			ActivationID: lrActivationID(l.Activation.ID), Deadline: rolelease.RecordTime(w.facts.deadline),
			Mover: rolelease.MoverOperator, Phase: rolelease.ActivationPhase(l.Activation.Phase),
		}
		if l.Activation.Phase == "quiesced" {
			code.Activating.Quiesced = w.facts.quiesced
		}
		return code, nil
	}
	pair := lrPair(l.Pair)
	a := &rolelease.Active{
		Pair: pair, Side: lrSide(l.Side), SideSeq: uint64(l.SideSeq), LegacyConservative: l.Conservative,
		PendingImport: w.facts.imported, Recovered: w.facts.recovered, Projects: map[string]rolelease.ProjectState{},
	}
	if held := w.facts.held[generation]; l.Holder != "" {
		a.Holder = &rolelease.Holder{
			Session: lrSession(l.Holder), ClientInstanceID: lrProcess(l.Process), LivePushContext: held.push, Context: held.scope, ClaimedAt: rolelease.RecordTime(held.at),
		}
		if l.Marked {
			a.Holder.HandBack = &rolelease.HandBack{AgeBase: a.Holder.ClaimedAt}
		}
	}
	if a.SideSeq > 0 {
		a.AdapterCut = &rolelease.AdapterCut{Barrier: w.facts.barrier}
	}
	for _, p := range slices.Sorted(maps.Keys(l.Projects)) {
		pr := l.Projects[p]
		if pr == (project{}) {
			continue
		}
		state := rolelease.ProjectState{
			Handled: uint64(pr.Handled), Floor: uint64(pr.Floor), StreamID: w.streamID(),
			ExposedThrough: uint64(pr.Exposed), UncertainThrough: uint64(pr.Uncertain),
		}
		if o := pr.Owner; o.Attempt != "" {
			state.Owner = &rolelease.InputOwner{
				Session: lrSession(o.Session), ClientInstanceID: lrProcess(l.Process), Pair: pair, AttemptID: o.Attempt,
				PublicationID: lrPub(w.state().Mailbox.Entries[o.Seq].Pub), Role: lrRole, Project: lrProject(p), StreamID: w.streamID(), Sequence: uint64(o.Seq),
			}
		}
		switch sl := pr.Slot; sl.Kind {
		case "expired", "lost":
			state.Pending = &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
				PublicationID: lrPub(sl.Pub), Sequence: uint64(sl.Seq), Reason: rolelease.NoticeReason(sl.Kind), ReadState: rolelease.ReadState(sl.ReadState),
				Nonce: w.fixtureNonce(sl.Nonce), EvidenceStreamID: w.streamID(), Digest: lrDigest(sl.Pub), IDHash: lrIDHash(sl.Pub),
			}}
		case "refused":
			at, original := w.recordPlace(sl)
			refusal := rolelease.PendingRefusal{
				PublicationID: lrPub(sl.Pub), Sequence: uint64(original.Seq), Reason: lrRefusalReason(sl.Pub), Nonce: w.fixtureNonce(sl.Nonce),
				Holder: lrSession(sl.By.Holder), Pair: lrPair(sl.By.Pair), StreamID: lrStream(original.History), Subject: lrSubject(lrProject(p)), Digest: lrDigest(sl.Pub), IDHash: lrIDHash(sl.Pub),
			}
			if at != original {
				refusal.Evidence = rolelease.StreamPosition{StreamID: lrStream(at.History), Sequence: uint64(at.Seq)}
			}
			state.Pending = &rolelease.PendingSlot{Refusal: &refusal}
		}
		if d := pr.Range; d.Through > 0 {
			i := d.Identity
			rangeID, err := native.GapRangeDigest(lrSubject(lrProject(p)), lrStream(i.History), uint64(i.From), uint64(i.Through))
			if err != nil {
				return rolelease.Lease{}, err
			}
			state.Retention = &rolelease.RetentionDescriptor{From: uint64(d.From), Through: uint64(d.Through), StreamID: lrStream(i.History), RangeID: rangeID}
		}
		a.Projects[lrProject(p)] = state
	}
	if l.Gated {
		a.PendingBoundary = &rolelease.PendingBoundary{ID: w.facts.boundary, Phase: rolelease.BoundaryDrained}
		if l.Boundary > 0 {
			a.PendingBoundary.Phase = rolelease.BoundaryCaptured
			a.PendingBoundary.Captured = &rolelease.StreamPosition{StreamID: w.streamID(), Sequence: uint64(l.Boundary)}
		}
	}
	code.Active = a
	return code, nil
}

func (w *lrWorld) recordPlace(sl slot) (at, original position) {
	r, ok := w.state().Bucket.Records[sl.Pub]
	if !ok || r.Seq != sl.Seq {
		own := position{Seq: sl.Seq, History: w.state().Mailbox.History}
		if e, stored := w.state().Mailbox.Entries[sl.Seq]; stored {
			own.History = e.History
		}
		return own, own
	}
	return position{Seq: r.Seq, History: r.History}, r.Original
}

func lrSide(side string) rolelease.Side {
	if side == "listener" {
		return rolelease.SideListener
	}
	return rolelease.SideRoleService
}

func (w *lrWorld) leaseKey() string {
	key, err := rolelease.LeaseKey(w.gen, lrRole)
	if err != nil {
		panic(err)
	}
	return key
}

func (w *lrWorld) read() rolelease.LeaseRead { return w.readKey(w.leaseKey()) }

func (w *lrWorld) readKey(key string) rolelease.LeaseRead {
	read := rolelease.LeaseRead{Key: key}
	entry, err := w.leases.Get(w.ctx, read.Key)
	switch {
	case err == nil:
		read.Found, read.Entry = true, entry
	case errors.Is(err, rolelease.ErrUnreadableSubject):
		read.Unreadable = true
	default:
		absent, err := w.leases.Absent(w.ctx, read.Key)
		read.Absent, read.Unreadable = absent, err != nil
	}
	return read
}

func (w *lrWorld) record() (rolelease.RoleRecord, error) { return w.read().Record() }

func (w *lrWorld) current() (rolelease.Lease, bool, error) {
	entry, ok := w.leases.Peek(w.leaseKey())
	if !ok || entry.Deleted {
		return rolelease.Lease{}, false, nil
	}
	l, err := rolelease.DecodeLease(entry.Key, entry.Value)
	return l, true, err
}

func (w *lrWorld) active() (*rolelease.Active, error) {
	l, ok, err := w.current()
	switch {
	case err != nil:
		return nil, err
	case !ok || l.Active == nil:
		return nil, fmt.Errorf("the code holds no Active lease at %s", w.leaseKey())
	}
	return l.Active, nil
}

func (w *lrWorld) projectState(project string) rolelease.ProjectState {
	a, err := w.active()
	if err != nil {
		return rolelease.ProjectState{}
	}
	return a.Projects[project]
}

func (w *lrWorld) apply(batch *rolelease.Batch) error {
	if batch == nil {
		return nil
	}
	_, err := w.leases.Apply(w.ctx, *batch)
	if err == nil && w.faulty[batch] && w.faultLanded == 0 {
		w.faultLanded = w.k
	}
	return err
}

func (w *lrWorld) publish(m *leasetest.Mailbox, p rolelease.Publish) (rolelease.MailboxCopy, error) {
	if p.Kind == rolelease.WriteExpiryMarker || p.Kind == rolelease.WriteLossMarker {
		bound, err := rolelease.BindRoleGapPredecessor(p, w.lastOn(m, p.Subject))
		if err != nil {
			return rolelease.MailboxCopy{}, err
		}
		p = bound
	}
	m.NextStoredAt(w.now())
	published, err := m.Publish(w.ctx, p)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if m == w.mailbox {
		w.place(published.Sequence, published.StoredAt)
		w.cut()
	}
	return m.Get(w.ctx, published.Sequence)
}

func (w *lrWorld) cut() {
	info, _ := w.mailbox.Info(w.ctx)
	w.cuts[info.LastSequence] = w.mailbox.Cut()
}

func (w *lrWorld) lastOn(m *leasetest.Mailbox, subject string) uint64 {
	copies, _ := m.Copies(w.ctx, subject, 0, lrMaxCopies)
	if len(copies) == 0 {
		return 0
	}
	return copies[len(copies)-1].Sequence
}

func (w *lrWorld) subjectCopies(project string) []rolelease.MailboxCopy {
	copies, _ := w.mailbox.Copies(w.ctx, lrSubject(project), 0, lrMaxCopies)
	return copies
}

func lrSend(pub int64, project string, at time.Time) rolelease.CanonicalSend {
	caller := lrCaller()
	return rolelease.CanonicalSend{
		PublicationID: lrPub(pub), OriginSubject: lrOrigin, StatedSender: lrSender, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
		Caller: &caller, Role: lrRole, Project: project, Envelope: []byte(lrEnvelope), CreatedAt: at,
	}
}

func lrVerified(seen []string) rolelease.VerifiedSender {
	caller := lrCaller()
	return rolelease.VerifiedSender{Caller: rolelease.VerifiedCaller{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session, Projects: seen}}
}

// lookUp looks the send of pub up after a read of the role's lease.
func (w *lrWorld) lookUp(pub int64, seen []string) (rolelease.SendLookup, error) {
	lease, err := w.record()
	if err != nil {
		return rolelease.SendLookup{}, err
	}
	return rolelease.LookUpSend(w.ctx, w.leases, lease, rolelease.SendIdentity{Sender: lrVerified(seen), PublicationID: lrPub(pub), StatedSender: lrSender, At: w.now()})
}

// fixtureLookup is the lookup of a fixture's send, which the bucket stores before its lease.
// An admission writes that lease again, so the batch of a fixture's send, whose lease was read at no
// revision, holds the record alone.
func (w *lrWorld) fixtureLookup(pub int64) rolelease.SendLookup {
	return rolelease.SendLookup{
		Step: rolelease.LookupNew, Key: lrAdmissionKey(w.gen, pub),
		Lease: rolelease.RoleRecord{Key: w.leaseKey(), State: rolelease.RecordActive, Lease: rolelease.Lease{
			Generation: w.gen, Role: lrRole,
			Active: &rolelease.Active{Pair: leasetest.Pair(w.gen, 0), Side: rolelease.SideRoleService, Projects: map[string]rolelease.ProjectState{}},
		}},
	}
}

func (w *lrWorld) send(pub int64, project string, lookup rolelease.SendLookup, at time.Time) (rolelease.SendRecord, string, error) {
	record, batch, err := rolelease.AdmitSend(lrSend(pub, project, at), lookup, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
	if err != nil {
		return rolelease.SendRecord{}, "", err
	}
	if lookup.Lease.Revision == 0 {
		batch.Ops = batch.Ops[:1]
	}
	if err := w.apply(&batch); err != nil {
		return rolelease.SendRecord{}, "", err
	}
	w.records[pub] = lookup.Key
	digest, err := rolelease.RecordDigest(record)
	w.digests[digest] = pub
	return record, lookup.Key, err
}

func (w *lrWorld) storeCopy(pub int64, project string, lookup rolelease.SendLookup, at time.Time) (key string, copy rolelease.StoredCopy, stored bool, err error) {
	record, key, err := w.send(pub, project, lookup, at)
	if err != nil {
		return key, copy, false, err
	}
	p, err := w.impl.copy(record, w.streamID(), w.lastOn(w.mailbox, lrSubject(project)))
	if err != nil {
		return key, copy, false, err
	}
	w.mailbox.NextStoredAt(at)
	published, err := w.mailbox.Publish(w.ctx, p)
	if err != nil {
		return key, copy, false, err
	}
	w.cut()
	read, err := w.mailbox.Get(w.ctx, published.Sequence)
	if errors.Is(err, rolelease.ErrNotFound) {
		return key, copy, false, nil
	} else if err != nil {
		return key, copy, false, err
	}
	copy, err = rolelease.VerifyRoleCopy(record, published, read)
	if errors.Is(err, rolelease.ErrCopyUnverified) {
		return key, copy, false, nil
	}
	w.place(published.Sequence, published.StoredAt)
	return key, copy, err == nil, err
}

func (w *lrWorld) complete(key string, copy rolelease.StoredCopy, at time.Time) error {
	record, read, err := w.admission(key)
	if err != nil {
		return err
	}
	index, err := rolelease.IndexWrite(key, record, copy)
	if err != nil {
		return err
	}
	if err := w.apply(&index); err != nil {
		return err
	}
	landed, _ := w.leases.Peek(index.Ops[0].Key)
	_, mark, err := rolelease.MarkStored(key, read, copy, landed, fmt.Sprintf("%032x", copy.Sequence+0x7000))
	if err != nil {
		return err
	}
	if err := w.apply(&mark); err != nil {
		return err
	}
	record, read, err = w.admission(key)
	if err != nil {
		return err
	}
	wake, err := rolelease.RoleWake(record, lrWakeTopic, nil)
	if err != nil {
		return err
	}
	w.notes.NextStoredAt(at)
	if _, err := w.notes.Publish(w.ctx, wake); err != nil {
		return err
	}
	_, clear, err := rolelease.ClearWake(key, read)
	if err != nil {
		return err
	}
	return w.apply(&clear)
}

func (w *lrWorld) copyRead(project string) rolelease.RoleCopyRead {
	return rolelease.RoleCopyRead{Copies: w.subjectCopies(project), Complete: true, CapturedAt: w.now()}
}

func (w *lrWorld) admissions() (rolelease.Listing, error) {
	return w.leases.List(w.ctx, fmt.Sprintf("adm.%d.*", w.gen))
}

func (w *lrWorld) admission(key string) (rolelease.SendRecord, rolelease.Entry, error) {
	entry, ok := w.leases.Peek(key)
	if !ok || entry.Deleted {
		return rolelease.SendRecord{}, rolelease.Entry{}, fmt.Errorf("%w: %s holds no record", rolelease.ErrNotFound, key)
	}
	record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
	if err != nil || record.Send == nil {
		return rolelease.SendRecord{}, entry, fmt.Errorf("%s holds no SEND record: %v", key, err)
	}
	return *record.Send, entry, nil
}

func (w *lrWorld) recordOf(pub int64) *rolelease.SendRecord {
	record, err := w.findRecord(pub)
	if err != nil {
		return nil
	}
	return &record
}

// findRecord finds what the store holds of pub, whatever the age of its first answer: only a retry asks
// whether a record that a move left behind still counts.
func (w *lrWorld) findRecord(pub int64) (rolelease.SendRecord, error) {
	if key, ok := w.records[pub]; ok {
		if record, _, err := w.admission(key); err == nil {
			return record, nil
		}
	}
	generation := w.gen
	if w.recovery != nil && !w.recovery.served && w.recovery.copy.Body.From != nil {
		generation = *w.recovery.copy.Body.From
	}
	lease, err := rolelease.ReadRoleRecord(w.ctx, w.leases, generation, lrRole)
	if err != nil {
		return rolelease.SendRecord{}, err
	}
	key, _, found, err := rolelease.FindAdmission(w.ctx, w.leases, lease, lrIDHash(pub), time.Time{})
	switch {
	case err != nil:
		return rolelease.SendRecord{}, err
	case !found:
		return rolelease.SendRecord{}, fmt.Errorf("%w: no generation holds a record of %s", rolelease.ErrNotFound, lrPub(pub))
	}
	record, _, err := w.admission(key)
	return record, err
}

func (w *lrWorld) decided(publicationID string) (rolelease.DecidedRecord, error) {
	lease, err := w.record()
	if err != nil {
		return rolelease.DecidedRecord{}, err
	}
	key, read, found, err := rolelease.FindAdmission(w.ctx, w.leases, lease, lrIDHash(w.modelPub(publicationID)), w.now())
	if err != nil {
		return rolelease.DecidedRecord{}, err
	}
	if !found {
		return rolelease.DecidedRecord{}, fmt.Errorf("%w: no generation holds a record of %s", rolelease.ErrNotFound, publicationID)
	}
	return rolelease.DecidedRecord{Key: key, Read: read}, nil
}

// storedCopy reads the message at the sequence that the record at key names, nil where none lies there.
func (w *lrWorld) storedCopy(key string) (*rolelease.MailboxCopy, error) {
	record, _, err := w.admission(key)
	if err != nil || record.Copy == nil {
		return nil, err
	}
	stored, err := w.mailbox.Get(w.ctx, record.Copy.Sequence)
	if errors.Is(err, rolelease.ErrNotFound) {
		return nil, nil
	}
	return &stored, err
}

func (w *lrWorld) clear(batch *rolelease.Batch, publicationID string) error {
	if err := w.apply(batch); err != nil {
		return err
	}
	if record := w.recordOf(w.modelPub(publicationID)); record == nil || record.State == rolelease.SendStored {
		return fmt.Errorf("the slot clear left the record of %s %+v, want it settled", publicationID, record)
	}
	return nil
}

func (w *lrWorld) removeFixtureRecord(pub int64) error {
	key, ok := w.records[pub]
	if !ok {
		return nil
	}
	entry, found := w.leases.Peek(key)
	if !found || entry.Deleted {
		return nil
	}
	batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionTransition}, rolelease.DeleteOp(key, entry.Revision))
	return w.apply(&batch)
}

func (w *lrWorld) modelPub(publication string) int64 {
	return max(int64(slices.Index(lrPubs, publication)), 0)
}

type lrNoticeBody struct {
	Reason    string                    `json:"reason"`
	ReadState string                    `json:"read_state,omitempty"`
	Original  *rolelease.StreamPosition `json:"original,omitempty"`
}

func lrNotice(slot rolelease.PendingSlot, original *rolelease.StreamPosition) []byte {
	body := lrNoticeBody{Reason: string(rolelease.NoticeRefused), Original: original}
	if n := slot.Notice; n != nil {
		body.Reason, body.ReadState = string(n.Reason), string(n.ReadState)
	}
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return data
}

func (w *lrWorld) noticeBody(slot rolelease.PendingSlot) []byte {
	publication := ""
	if slot.Notice != nil {
		publication = slot.Notice.PublicationID
	} else {
		publication = slot.Refusal.PublicationID
	}
	var send *rolelease.SendRecord
	if record, err := w.findRecord(w.modelPub(publication)); err == nil {
		send = &record
	}
	return lrNotice(slot, rolelease.NoticeOriginal(slot, send))
}

func (w *lrWorld) noticePublish(slot rolelease.PendingSlot) (rolelease.Publish, error) {
	return rolelease.SenderNotice(slot, lrNoticeTopic, nil, w.noticeBody(slot))
}

func (w *lrWorld) publishNotice(slot rolelease.PendingSlot) error {
	p, err := w.noticePublish(slot)
	if err != nil {
		return err
	}
	_, err = w.publish(w.notes, p)
	return err
}

func (w *lrWorld) findNotice(project string, slot rolelease.PendingSlot) *rolelease.MailboxCopy {
	want, err := w.noticePublish(slot)
	if err != nil {
		return nil
	}
	start := w.start(project, slot)
	for _, c := range w.notes.Stored() {
		if rolelease.StoredAs(want, c, start) {
			return &c
		}
	}
	return nil
}

func (w *lrWorld) findMarker(project string, n rolelease.PendingNotice) *rolelease.MailboxCopy {
	want, err := rolelease.GapMarker(lrRole, project, n)
	if err != nil {
		return nil
	}
	start := w.start(project, rolelease.PendingSlot{Notice: &n})
	for _, c := range w.subjectCopies(project) {
		if rolelease.StoredAs(want, c, start) {
			return &c
		}
	}
	return nil
}

func (w *lrWorld) start(project string, slot rolelease.PendingSlot) rolelease.NoticeStart {
	record, err := w.findRecord(w.slotPub(slot))
	return rolelease.NoticeStartOf(lrRole, project, slot, record, err)
}

func (w *lrWorld) slotPub(slot rolelease.PendingSlot) int64 {
	if slot.Notice != nil {
		return w.modelPub(slot.Notice.PublicationID)
	}
	return w.modelPub(slot.Refusal.PublicationID)
}

func (w *lrWorld) deadLetterInput(project string, refusal rolelease.PendingRefusal) rolelease.DeadLetterInput {
	return rolelease.DeadLetterInput{
		Role: lrRole, Project: project, Refusal: refusal,
		Routing: native.DeadLetterSenderRouting{SessionID: lrSender, Subject: lrNoticeTopic},
	}
}

func (w *lrWorld) deadLetter(project string, refusal rolelease.PendingRefusal) (*rolelease.MailboxCopy, error) {
	found, _ := w.notes.Copies(w.ctx, lrDeadLetterSubject(project), 0, lrMaxCopies)
	return rolelease.FindDeadLetter(w.deadLetterInput(project, refusal), w.start(project, rolelease.PendingSlot{Refusal: &refusal}), found)
}

func (w *lrWorld) evidence(seq uint64) rolelease.CopyEvidence {
	var e rolelease.CopyEvidence
	if c, err := w.mailbox.Get(w.ctx, seq); err == nil {
		e.Stored = &c
		e.Record = w.recordOf(w.modelPub(c.PublicationID))
		return e
	}
	listing, err := w.leases.List(w.ctx, "seq.>")
	if err != nil {
		return e
	}
	for _, entry := range listing.Entries {
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil || entry.Deleted || info.Generation != w.gen || info.Role != lrRole || info.Sequence != seq {
			continue
		}
		if index, err := rolelease.DecodeIndexEntry(entry.Key, entry.Value); err == nil {
			if record, _, err := w.admission(index.Admission); err == nil {
				e.Record = &record
			}
		}
	}
	return e
}

func (w *lrWorld) copyFacts(seq int64) (project string, pub int64) {
	if c, err := w.mailbox.Get(w.ctx, uint64(seq)); err == nil {
		project, _ := rolelease.CopyProject(c)
		return project, w.modelPub(c.PublicationID)
	}
	keys := slices.Collect(maps.Keys(w.records))
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	for _, pub := range keys {
		record, _, err := w.admission(w.records[pub])
		if err == nil && record.Copy != nil && record.Copy.Sequence == uint64(seq) {
			return record.Project, pub
		}
	}
	e := w.before().Mailbox.Entries[seq]
	return lrProject(e.Project), e.Pub
}
