package roleepoch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	imSchedules   = "tests/models/role-epoch/lease_import_schedules.qnt"
	imKeptSubject = "notifications.envoy.kept.role." + lrRole
	imProject     = "ALPHA"
	imHolder      = "ses_01holder"
	imMailStream  = "5eed0000000000000000000000000001"
	imKindHeader  = "Test-Import-Kind"
	imPeer        = "ALPHA.author"
)

// imImpl holds the places where a planted fault of the replay stands between the stores and the core.
type imImpl struct {
	scan         func(*rolelease.RecoveryLanes)
	plan         func([]rolelease.PlannedImport)
	copy         func(*rolelease.Publish)
	decide       func(*rolelease.RecoveryInput)
	afterCapture func(*rolelease.RecoveryBasis)
	guard        func(*rolelease.Batch)
	complete     func(*rolelease.Batch)
	stageLoss    func(*rolelease.StageLossInput)
}

// imPass is what one helper keeps of its run: its pin, and what it read and found ready under it. cut is a
// read of the fence subject that did not reach its end, and behind a mailbox read from before the last copy.
type imPass struct {
	pin    rolelease.RecoveryPin
	lanes  rolelease.RecoveryLanes
	plans  []rolelease.PlannedImport
	reads  []rolelease.SequenceRead
	ready  map[string]bool
	cut    bool
	behind bool
}

// imWorld drives the core over the fake stores along one trace. The notification stream notes holds
// exactly the messages that the model numbers; role wakes, dead letters and the second role's fence are on
// side, since the model leaves them out. mail maps the model's copy sequences to the mailbox's, which also
// holds gap markers.
type imWorld struct {
	impl     imImpl
	ctx      context.Context
	states   []importTraceState
	k        int
	clock    imClock
	leases   *leasetest.Bucket
	mailbox  *leasetest.Mailbox
	notes    *leasetest.Mailbox
	side     *leasetest.Mailbox
	object   *leasetest.GenerationObject
	gen      uint64
	copy     rolelease.GenerationCopy
	basis    rolelease.RecoveryBasis
	pass     imPass
	other    imPass
	drawn    map[int64]string
	hashes   map[int64]string
	pubIDs   map[int64]string
	legacy   map[int64]string
	mail     map[int64]uint64
	note     map[int64]uint64
	noteOf   map[uint64]int64
	frames   map[int64]rolelease.ImportOccurrence
	cuts     map[int64]leasetest.MailboxCut
	snapshot leasetest.BucketCut
	lossless time.Time
	prepared uint64
	drain    rolelease.DrainState
	mark     *rolelease.Publish
	turn     rolelease.TurnDecision
	ownTurn  uint64
	events   []importEvent
}

func imActivation(id int64) string { return fmt.Sprintf("%032x", 0xa10000+id) }
func imStream(history int64) string {
	return fmt.Sprintf("%032x", 0x99000000+history)
}
func imBucket(history int64) string  { return fmt.Sprintf("%032x", 0x1ea00000+history) }
func imEventID(message int64) string { return fmt.Sprintf("dispatch-%d", message) }
func imSenderKey(key int64) string   { return fmt.Sprintf("dk-%d", key) }

func imSubject(f importFrame) string {
	switch {
	case f.Lane != "forward":
		return imKeptSubject
	case f.Holder == 2:
		return "notifications.session.ses_03old"
	}
	return "notifications.session." + imHolder
}

func imEnvelope(message, key int64) string {
	return fmt.Sprintf(`{"event_id":%q,"source":"dispatch","source_event_id":"%d","topic":"roles.%s","dedupe_key":%q,"issued_at":1766597581,"payload_summary":"sum-%d","payload":"body-%d","trace_id":"t-%d","sender":{"session_id":%q}}`,
		imEventID(message), message, lrRole, imSenderKey(key), message, message, message, lrSender)
}

func (w *imWorld) now() time.Time      { return w.clock.at[w.k] }
func (w *imWorld) cur() importState    { return w.states[w.k].Imports }
func (w *imWorld) before() importState { return w.states[max(0, w.k-1)].Imports }

// activation is the id that stands for the model's activation id: the one that a guard drew, or the
// replay's own.
func (w *imWorld) activation(id int64) string {
	if drawn, ok := w.drawn[id]; ok || id == 0 {
		return drawn
	}
	return imActivation(id)
}

func (w *imWorld) publicationID(pub int64) string {
	if id, ok := w.pubIDs[pub]; ok {
		return id
	}
	if pub >= 100 && pub < 200 {
		return rolelease.ImportPositionID(rolelease.ImportAnchor{StreamID: imStream(1), Sequence: w.note[pub-100]})
	}
	return imSenderKey(pub)
}

func (w *imWorld) hash(pub int64) string {
	if hash, ok := w.hashes[pub]; ok {
		return hash
	}
	return rolelease.ImportedKeyHash(w.publicationID(pub))
}

func imAdmissionKey(generation uint64, idHash string) string {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindAdmission, Generation: generation, IDHash: idHash})
	if err != nil {
		panic(err)
	}
	return key
}

func (w *imWorld) streams() rolelease.StreamIdentities {
	info, _ := w.mailbox.Info(w.ctx)
	return rolelease.StreamIdentities{Lease: imBucket(w.cur().LeaseStream), Mailbox: info.StreamID}
}

func (w *imWorld) keyRead(key string) rolelease.KeyRead {
	entry, ok := w.leases.Peek(key)
	return rolelease.KeyRead{Entry: entry, Found: ok}
}

func (w *imWorld) stampRead() rolelease.KeyRead { return w.keyRead(rolelease.StampKey) }

func (w *imWorld) leaseRead(role string) rolelease.LeaseRead {
	key, err := rolelease.LeaseKey(w.gen, role)
	if err != nil {
		panic(err)
	}
	entry, ok := w.leases.Peek(key)
	return rolelease.LeaseRead{Key: key, Entry: entry, Found: ok, Absent: !ok, UpTo: w.leases.LastSequence()}
}

func (w *imWorld) lease() (rolelease.RoleRecord, error) { return w.leaseRead(lrRole).Record() }

func (w *imWorld) apply(batch *rolelease.Batch) error {
	if batch == nil || len(batch.Ops) == 0 {
		return nil
	}
	applied, err := w.leases.Apply(w.ctx, *batch)
	pinned := slices.ContainsFunc(batch.Ops, func(op rolelease.KeyOp) bool { return op.Key == rolelease.StampKey })
	if err == nil && pinned && w.pass.pin != (rolelease.RecoveryPin{}) {
		w.pass.pin, err = w.pass.pin.Advance(*batch, applied)
	}
	return err
}

func (w *imWorld) recordNote(modelSeq int64, seq uint64) {
	w.note[modelSeq] = seq
	w.noteOf[seq] = modelSeq
	w.cuts[modelSeq] = w.notes.Cut()
}

func (w *imWorld) publish(m *leasetest.Mailbox, p rolelease.Publish, at time.Time) (rolelease.MailboxCopy, rolelease.Published, error) {
	m.NextStoredAt(at)
	answer, err := m.Publish(w.ctx, p)
	if err != nil || answer.Duplicate {
		return rolelease.MailboxCopy{}, answer, err
	}
	stored, err := m.Get(w.ctx, answer.Sequence)
	return stored, answer, err
}

func (w *imWorld) lastOn(m *leasetest.Mailbox, subject string) uint64 {
	var last uint64
	for _, c := range m.Stored() {
		if c.Subject == subject {
			last = c.Sequence
		}
	}
	return last
}

func (w *imWorld) fenceLog(m *leasetest.Mailbox, role string) (rolelease.FenceLog, error) {
	info, err := m.Info(w.ctx)
	log := rolelease.FenceLog{Read: true, Role: role, Subject: "notifications.envoy.kept.fence." + role, StreamID: info.StreamID}
	for _, c := range m.Stored() {
		if err != nil || c.Subject != log.Subject {
			continue
		}
		var turn rolelease.RoleTurn
		turn, err = rolelease.DecodeRoleTurn(c.Body)
		log.Messages = append(log.Messages, rolelease.StoredTurn{RoleTurn: turn, Sequence: c.Sequence, StoredAt: c.StoredAt})
	}
	return log, err
}

func (w *imWorld) fence(turn rolelease.RoleTurn, expect uint64) error {
	p, err := rolelease.RoleTurnWrite(lrFenceSubject, turn, expect)
	if err != nil {
		return err
	}
	stored, _, err := w.publish(w.notes, p, w.now())
	if err == nil {
		w.recordNote(w.cur().Tail, stored.Sequence)
	}
	return err
}

type imBody struct {
	EventID       string `json:"event_id"`
	Source        string `json:"source"`
	SourceEventID string `json:"source_event_id"`
	DedupeKey     string `json:"dedupe_key"`
	IssuedAt      int64  `json:"issued_at"`
	Summary       string `json:"payload_summary"`
	Payload       string `json:"payload"`
}

type imWithdrawal struct {
	Withdraws uint64 `json:"withdraws"`
	Verified  bool   `json:"verified"`
}

// keep stores frame seq of the old lanes, with the legacy record of its send where recorded.
func (w *imWorld) keep(seq int64, f importFrame, recorded bool) error {
	body := []byte(imEnvelope(f.Message, f.Key))
	if f.Lane == "withdrawal" {
		body, _ = json.Marshal(imWithdrawal{Withdraws: w.note[f.Names], Verified: f.Verified})
	}
	c, _, err := w.publish(w.notes, rolelease.Publish{
		Subject: imSubject(f), MsgID: fmt.Sprintf("old-frame-%d", seq), Headers: native.Headers{{Name: imKindHeader, Value: f.Lane}}, Body: body,
	}, w.clock.frames[seq])
	if err != nil {
		return err
	}
	w.recordNote(seq, c.Sequence)
	if f.Lane == "kept" {
		w.frames[seq] = rolelease.ImportOccurrence{
			Kind: rolelease.OccurrenceOriginal, Subject: c.Subject, StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt, Identities: []string{imSenderKey(f.Key)},
		}
	}
	if f.Lane == "withdrawal" || !recorded {
		return nil
	}
	caller := rolelease.SendingCaller{Kind: rolelease.CallerDispatch, Identity: "dispatch"}
	pub := fmt.Sprintf("legacy-frame-%d", seq)
	action := &rolelease.LegacyAction{Kind: rolelease.ActionKeep, Target: c.Subject, Envelope: string(body), MessageID: pub, Mode: rolelease.ModeOrdinary}
	if f.Lane == "forward" {
		session := imHolder
		if f.Holder == 2 {
			session = "ses_03old"
		}
		action.Kind, action.IDForm = rolelease.ActionForward, rolelease.ForwardIDLegacy
		action.Holder = &rolelease.HolderSnapshot{Session: session, Process: lrHolderProcess, State: rolelease.HolderLive}
	}
	w.legacy[seq] = rolelease.SendKeyHash(caller, pub)
	key := imAdmissionKey(w.gen, w.legacy[seq])
	value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &rolelease.SendRecord{
		State: rolelease.SendStored, PublicationID: pub, OriginSubject: c.Subject, StatedSender: lrSender, SenderKind: rolelease.CallerDispatch,
		Route: rolelease.RouteDirect, Caller: &caller, Role: lrRole, Project: imProject, Path: rolelease.PathAction, CreatedAt: c.StoredAt,
		Action: action,
		Copy:   &rolelease.StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt},
	}})
	if err == nil {
		w.leases.Put(key, value)
	}
	return err
}

func imOldEndID(seq uint64) string { return fmt.Sprintf("old-end-%d", seq) }

// scan reads the old lanes as a driver does: each kept message and forward, the verified control frames
// and the old path's exact end notices.
func (w *imWorld) scan() (rolelease.RecoveryLanes, error) {
	info, err := w.notes.Info(w.ctx)
	lanes := rolelease.RecoveryLanes{
		Scan: rolelease.MoveScan{Complete: true, CapturedAt: w.now()}, ScanID: fmt.Sprintf("%032x", 0x5ca0000+w.k), Pin: w.pass.pin,
		First: info.LastSequence + 1, Boundary: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence},
		LegacyBase: rolelease.LegacyBase{Revision: 1, Absent: true},
	}
	lanes.Scan.Upper = lanes.Boundary
	if w.cur().Vouched {
		lanes.LostNothingSince = w.lossless
	}
	stored := w.notes.Stored()
	left := map[uint64]rolelease.ImportedOccurrence{}
	for _, c := range stored {
		var control imWithdrawal
		if lrHeader(c, imKindHeader) == "withdrawal" && json.Unmarshal(c.Body, &control) == nil && control.Verified {
			left[control.Withdraws] = rolelease.ImportedOccurrence{Left: rolelease.ImportWithdrawn}
		}
		var ended uint64
		if n, _ := fmt.Sscanf(c.MsgID, "old-end-%d", &ended); n == 1 {
			left[ended] = rolelease.ImportedOccurrence{Left: rolelease.ImportEnded, EndSequence: c.Sequence}
		}
	}
	found := map[string]*rolelease.ImportCandidate{}
	var order []string
	for _, c := range stored {
		lane := lrHeader(c, imKindHeader)
		if lane != "kept" && lane != "forward" {
			continue
		}
		var body imBody
		if err := json.Unmarshal(c.Body, &body); err != nil {
			return lanes, err
		}
		o := left[c.Sequence]
		o.ImportOccurrence = rolelease.ImportOccurrence{
			Kind: rolelease.OccurrenceOriginal, Subject: c.Subject, StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt, Identities: []string{body.DedupeKey},
		}
		o.Fields = rolelease.ImportFields{Source: body.Source, SourceEventID: body.SourceEventID, IssuedAt: body.IssuedAt, Payload: body.Payload, Summary: body.Summary}
		if o.EndRead = lane == "kept"; o.EndRead {
			lanes.First = min(lanes.First, c.Sequence)
		} else {
			o.Kind = rolelease.OccurrenceForward
		}
		if found[body.EventID] == nil {
			order = append(order, body.EventID)
			found[body.EventID] = &rolelease.ImportCandidate{
				SenderKey: body.DedupeKey, Evidence: rolelease.ImportEvidence{Role: lrRole, EventID: body.EventID}, Send: imImportedSend(body.DedupeKey, c.Subject, string(c.Body), c.StoredAt),
			}
		}
		found[body.EventID].Evidence.Occurrences = append(found[body.EventID].Evidence.Occurrences, o)
	}
	for _, event := range order {
		lanes.Candidates = append(lanes.Candidates, *found[event])
	}
	if w.impl.scan != nil {
		w.impl.scan(&lanes)
	}
	return lanes, err
}

func imImportedSend(pub, origin, message string, at time.Time) rolelease.SendRecord {
	return rolelease.SendRecord{
		State: rolelease.SendAccepting, PublicationID: pub, OriginSubject: origin, StatedSender: lrSender, SenderKind: rolelease.CallerDispatch,
		Route: rolelease.RouteDirect, Role: lrRole, Project: imProject, Path: rolelease.PathCanonical, Message: message, CreatedAt: at,
	}
}

func (w *imWorld) stageRead() (rolelease.ImportStageRead, error) {
	listing, err := w.leases.List(w.ctx)
	if err != nil {
		return rolelease.ImportStageRead{}, err
	}
	info, err := w.mailbox.Info(w.ctx)
	if err != nil {
		return rolelease.ImportStageRead{}, err
	}
	log, err := w.fenceLog(w.notes, lrRole)
	read := rolelease.ImportStageRead{
		Read: true, Lanes: w.pass.lanes.Candidates, Fence: log, Listing: listing, Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, Copies: w.mailbox.Stored(),
	}
	for seq := uint64(1); seq <= info.LastSequence; seq++ {
		_, gone := w.mailbox.Get(w.ctx, seq)
		read.Sequences = append(read.Sequences, rolelease.SequenceRead{StreamID: info.StreamID, Sequence: seq, Empty: errors.Is(gone, rolelease.ErrNotFound)})
	}
	return read, err
}

func (w *imWorld) plan() error {
	lease, err := w.lease()
	if err != nil {
		return err
	}
	read, err := w.stageRead()
	if err != nil {
		return err
	}
	w.pass.plans, err = rolelease.PlanImports(rolelease.ImportPlanInput{
		Generation: w.gen, ActivationID: w.activation(w.cur().Job.ID), Lease: lease, Restored: lease.State == rolelease.RecordActive,
		Candidates: w.pass.lanes.Candidates, Records: read.Listing, Copies: read.Copies,
	})
	if w.impl.plan != nil {
		w.impl.plan(w.pass.plans)
	}
	return err
}

func (w *imWorld) planned(pub int64) (*rolelease.PlannedImport, error) {
	for i, p := range w.pass.plans {
		if p.PublicationID == w.publicationID(pub) {
			return &w.pass.plans[i], nil
		}
	}
	return nil, fmt.Errorf("the core plans %d imports, and none under publication %s", len(w.pass.plans), w.publicationID(pub))
}

// newIMWorld makes the stores of a trace's first state through the core's own codecs and constructors.
func newIMWorld(states []importTraceState, impl imImpl) (*imWorld, error) {
	clock, err := imTimes(states)
	if err != nil {
		return nil, err
	}
	s := states[0].Imports
	w := &imWorld{
		impl: impl, ctx: context.Background(), states: states, clock: clock, gen: uint64(s.Generation),
		leases:  leasetest.NewBucket(rolelease.LeaseBucket, nil),
		mailbox: leasetest.NewMailbox("ENVOY_MAILBOXES", imMailStream, nil),
		notes:   leasetest.NewMailbox("ENVOY_NOTIFICATIONS", imStream(s.History), nil),
		side:    leasetest.NewMailbox("ENVOY_NOTIFICATIONS", imStream(0), nil),
		object:  leasetest.NewGenerationObject(),
		drawn:   map[int64]string{}, hashes: map[int64]string{}, pubIDs: map[int64]string{}, legacy: map[int64]string{},
		mail: map[int64]uint64{0: 0}, note: map[int64]uint64{0: 0}, noteOf: map[uint64]int64{}, frames: map[int64]rolelease.ImportOccurrence{},
		cuts: map[int64]leasetest.MailboxCut{}, lossless: clock.at[0].Add(-10000 * time.Hour), events: slices.Clone(s.Events),
	}
	w.cuts[0] = w.notes.Cut()
	if err := errors.Join(w.putAccountsMoved(), w.fixtureGeneration(), w.fixtureLanes()); err != nil {
		return nil, err
	}
	if err := errors.Join(w.fixtureLease(), w.fixtureMail()); err != nil {
		return nil, err
	}
	if s.Held {
		w.snapshot = w.leases.Cut()
	}
	return w, w.fixtureRuns()
}

func (w *imWorld) putAccountsMoved() error {
	value, err := rolelease.EncodeAccountsMoved(rolelease.AccountsMovedKey, rolelease.AccountsMoved{MovedAt: w.clock.at[0].Add(-time.Hour)})
	if err == nil {
		w.leases.Put(rolelease.AccountsMovedKey, value)
	}
	return err
}

func imRecoveryID(generation uint64) string { return fmt.Sprintf("import-recovery-%d", generation) }

func (w *imWorld) fixtureGeneration() error {
	s := w.cur()
	if g := uint64(s.Bucket.Complete); g > 0 {
		key, err := rolelease.CompleteKey(g)
		if err != nil {
			return err
		}
		value, err := rolelease.EncodeComplete(rolelease.Complete{Generation: g, From: g - 1, StreamID: imBucket(s.Bucket.CompleteStream), MailboxStreamID: imMailStream})
		if err != nil {
			return err
		}
		w.leases.Put(key, value)
	}
	var from uint64
	body := rolelease.GenerationBody{Generation: w.gen, State: rolelease.GenerationMoving, RecoveryID: imRecoveryID(w.gen), From: &from}
	stamp := rolelease.ServingStamp(w.gen, "fixture", imActivation(999), w.streams())
	if s.Stamp.State == "serving" {
		text := stamp.String()
		body.State, body.Stamp = rolelease.GenerationServing, &text
	}
	var err error
	if w.copy, err = w.object.Create(body); err != nil {
		return err
	}
	if s.Stamp.State == "moving" {
		stamp = rolelease.MovingStamp(w.gen, w.copy.Token, w.streams())
	}
	value, err := rolelease.EncodeStamp(stamp)
	if err == nil {
		w.leases.Put(rolelease.StampKey, value)
	}
	return err
}

func (w *imWorld) fixtureLanes() error {
	s := w.cur()
	for seq := int64(1); seq <= s.Tail; seq++ {
		inLog := slices.ContainsFunc(s.Log, func(t importTurn) bool { return t.Seq == seq })
		if f, ok := s.Frames[seq]; ok && (f.Present || !inLog) {
			if err := w.keep(seq, f, s.Stamp.State == "serving" && s.Bucket.Lease == "absent"); err != nil {
				return err
			}
			continue
		}
		p := rolelease.Publish{Subject: "notifications.envoy.expired", MsgID: fmt.Sprintf("fixture-%d", seq), Body: []byte("{}")}
		for frame, end := range s.Ends {
			if end == seq {
				p.MsgID = imOldEndID(w.note[frame])
			}
		}
		for _, turn := range s.Log {
			if turn.Seq != seq {
				continue
			}
			var err error
			if p, err = rolelease.RoleTurnWrite(lrFenceSubject, rolelease.RoleTurn{Kind: rolelease.TurnKind(turn.Kind), ActivationID: w.activation(turn.ID)}, w.lastOn(w.notes, lrFenceSubject)); err != nil {
				return err
			}
		}
		stored, _, err := w.publish(w.notes, p, w.now())
		if err != nil {
			return err
		}
		w.recordNote(seq, stored.Sequence)
	}
	return nil
}

func (w *imWorld) fixtureLease() error {
	s := w.cur()
	if s.Bucket.Lease == "absent" {
		return nil
	}
	state := rolelease.ProjectState{StreamID: imMailStream, Handled: uint64(s.Bucket.Handled), Floor: uint64(s.Bucket.Expired)}
	if len(s.Bucket.Descriptor) > 0 {
		through := uint64(slices.Max(s.Bucket.Descriptor))
		id, err := native.GapRangeDigest(lrSubject(imProject), imMailStream, 0, through)
		if err != nil {
			return err
		}
		state.Retention = &rolelease.RetentionDescriptor{Through: through, StreamID: imMailStream, RangeID: id}
	}
	if seq := s.Bucket.PendingCopy; seq > 0 {
		digest, err := rolelease.RecordDigest(imImportedSend(imSenderKey(1), imKeptSubject, "", w.now()))
		if err != nil {
			return err
		}
		state.Pending = &rolelease.PendingSlot{Notice: &rolelease.PendingNotice{
			PublicationID: imSenderKey(1), Digest: digest.String(), IDHash: rolelease.ImportedKeyHash(imSenderKey(1)), Sequence: uint64(seq),
			Reason: rolelease.NoticeExpired, ReadState: rolelease.ReadUnknown, Nonce: imActivation(996), EvidenceStreamID: imMailStream,
		}}
	}
	active := &rolelease.Active{Pair: rolelease.Pair{Generation: w.gen}, Side: rolelease.SideListener, LegacyConservative: true, Projects: map[string]rolelease.ProjectState{imProject: state}}
	if s.Bucket.Completed > 0 {
		active.Recovered = &rolelease.RecoveryRef{Generation: uint64(s.Bucket.Completed), RecoveryID: imRecoveryID(uint64(s.Bucket.Completed))}
	}
	for _, gen := range slices.Compact([]uint64{uint64(s.Bucket.Complete), w.gen}) {
		if gen == 0 {
			continue
		}
		a := *active
		a.Pair.Generation = gen
		lease := rolelease.Lease{Generation: gen, Role: lrRole, Active: &a}
		key, err := lease.Key()
		if err != nil {
			return err
		}
		value, err := rolelease.EncodeLease(lease)
		if err != nil {
			return err
		}
		w.leases.Put(key, value)
	}
	return nil
}

func (w *imWorld) fixtureMail() error {
	s := w.cur()
	at := map[int64]int64{}
	for k, c := range s.Copies {
		at[c.Seq] = k
	}
	var fillers []uint64
	for seq := int64(1); seq <= s.Mail; seq++ {
		w.mail[seq] = uint64(seq)
		k, held := at[seq]
		if !held {
			c, _, err := w.publish(w.mailbox, rolelease.Publish{Subject: lrSubject(imProject), MsgID: fmt.Sprintf("fixture-%d", seq), Body: []byte("{}")}, w.now())
			if err != nil {
				return err
			}
			fillers = append(fillers, c.Sequence)
			continue
		}
		c := s.Copies[k]
		_, recorded := s.Bucket.Records[c.Publication]
		var err error
		if c.Anchor == 0 {
			err = w.storeCanonical(c.Publication, c.Message, w.clock.copies[k], recorded)
		} else {
			err = w.storeImported(k, c)
		}
		if err != nil {
			return fmt.Errorf("fixture copy %d: %w", seq, err)
		}
	}
	for _, seq := range fillers {
		if err := w.mailbox.Delete(seq); err != nil {
			return err
		}
	}
	for _, seq := range s.Bucket.Claimed {
		key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindIndex, Generation: w.gen, Role: lrRole, Project: imProject, Sequence: uint64(seq)})
		if err != nil {
			return err
		}
		value, err := rolelease.EncodeIndexEntry(key, rolelease.IndexEntry{Admission: imAdmissionKey(w.gen, w.hash(s.Copies[at[seq]].Publication)), Disposed: true})
		if err != nil {
			return err
		}
		w.leases.Put(key, value)
	}
	return nil
}

func (w *imWorld) storeImported(k int64, c importCopy) error {
	f := w.cur().Frames[c.Anchor]
	anchor := rolelease.ImportAnchor{StreamID: imStream(c.History), Sequence: w.note[c.Anchor], StoredAt: w.clock.frames[c.Anchor]}
	send := imImportedSend(w.publicationID(c.Publication), imSubject(f), imEnvelope(c.Message, f.Key), anchor.StoredAt)
	p, err := rolelease.ImportDecision{Anchor: anchor, OriginSubject: imSubject(f)}.Copy(send, w.activation(c.Activation), imMailStream, uint64(c.After))
	if err != nil {
		return err
	}
	stored, _, err := w.publish(w.mailbox, p, w.clock.copies[k])
	r, recorded := w.cur().Bucket.Records[c.Publication]
	if err != nil || !recorded || r.Seq != c.Seq {
		return err
	}
	decision, err := rolelease.DecideImport(w.gen, rolelease.ImportEvidence{Role: lrRole, EventID: imEventID(c.Message), Occurrences: []rolelease.ImportedOccurrence{{
		ImportOccurrence: rolelease.ImportOccurrence{Kind: rolelease.OccurrenceOriginal, Subject: imSubject(f), StreamID: anchor.StreamID, Sequence: anchor.Sequence, StoredAt: anchor.StoredAt, Identities: []string{imSenderKey(f.Key)}},
		Fields:           rolelease.ImportFields{Source: "dispatch", SourceEventID: fmt.Sprint(c.Message), IssuedAt: 1766597581, Payload: fmt.Sprintf("body-%d", c.Message), Summary: fmt.Sprintf("sum-%d", c.Message)},
		EndRead:          true,
	}}}, rolelease.StoredCopy{StreamID: stored.StreamID, Sequence: stored.Sequence, StoredAt: stored.StoredAt})
	if err != nil {
		return err
	}
	record, err := decision.ImportedRecord(send)
	if err != nil {
		return err
	}
	record.StagedBy, record.StageDebt = w.activation(r.Staged), r.Debt
	key := imAdmissionKey(w.gen, w.hash(c.Publication))
	value, err := rolelease.EncodeAdmissionRecord(key, rolelease.AdmissionRecord{Send: &record})
	if err != nil {
		return err
	}
	index, err := rolelease.IndexWrite(key, record, *record.Copy)
	w.leases.Put(key, value)
	return errors.Join(err, w.apply(&index))
}

// fixtureRuns gives each helper of a recovery that runs in the first state its pin, its scan and its plan.
// A frame that is gone by then was still there when the other helper scanned.
func (w *imWorld) fixtureRuns() error {
	s := w.cur()
	if s.Other.Lanes {
		w.states[0].Imports.Job, w.states[0].Imports.Other = s.Other, s.Job
		if err := errors.Join(w.capture(), w.scanInto()); err != nil {
			return err
		}
		w.other = w.pass
		w.states[0].Imports.Job, w.states[0].Imports.Other = s.Job, s.Other
	}
	for _, seq := range slices.Sorted(maps.Keys(s.Frames)) {
		inLog := slices.ContainsFunc(s.Log, func(t importTurn) bool { return t.Seq == seq })
		if !s.Frames[seq].Present && !inLog {
			if err := w.notes.Delete(w.note[seq]); err != nil {
				return err
			}
		}
	}
	w.cuts[s.Tail] = w.notes.Cut()
	if s.Job.Kind != "recovery" {
		return nil
	}
	if err := w.capture(); err != nil || !s.Job.Lanes {
		return err
	}
	w.pass.ready = map[string]bool{lrRole: slices.Contains(s.Job.Ready, 1), imPeer: slices.Contains(s.Job.Ready, 2)}
	return w.scanInto()
}

func (w *imWorld) scanInto() error {
	lanes, err := w.scan()
	if err != nil {
		return err
	}
	w.pass.lanes = lanes
	return w.plan()
}
