package roleepoch_test

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const lrForwardTarget = "notifications.agent.ses_lease_s1"

const lrForwardEvidence = "deploy-record"

func init() {
	maps.Copy(lrSteps, map[string]lrStep{
		"admitForward":      (*lrWorld).admitForwardStep,
		"foreignForward":    (*lrWorld).foreignForwardStep,
		"loseForward":       (*lrWorld).loseForwardStep,
		"runForward":        (*lrWorld).runForwardStep,
		"repeatForward":     (*lrWorld).repeatForwardStep,
		"wrongForward":      (*lrWorld).wrongForwardStep,
		"decideForwardMove": (*lrWorld).decideForwardMoveStep,
		"applyForwardMove":  (*lrWorld).applyForwardMoveStep,
		"switchForward":     (*lrWorld).switchForwardStep,
	})
}

func lrForwardID(form rolelease.ForwardIDForm, pub int64) string {
	if form == rolelease.ForwardIDPrefixed {
		return fmt.Sprintf("role-forward:%x", sha256.Sum256([]byte(lrPub(pub))))
	}
	return lrPub(pub) + ":" + lrForwardTarget
}

func (w *lrWorld) forwardKey() string {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindForward, Generation: w.gen})
	if err != nil {
		panic(err)
	}
	return key
}

func (w *lrWorld) forwardRead() (*rolelease.ForwardRead, error) {
	entry, err := w.leases.Get(w.ctx, w.forwardKey())
	if err != nil {
		return nil, err
	}
	read, err := rolelease.ReadForward(w.forwardKey(), entry)
	return &read, err
}

func (w *lrWorld) startForward() error {
	batch, err := rolelease.StartForward(w.gen, w.times.at[0], nil)
	if err != nil {
		return err
	}
	return w.apply(batch)
}

func (w *lrWorld) admitForwardStep(o outcome) (string, error) {
	project, key := lrProject("a"), lrAdmissionKey(w.gen, o.Pub)
	admission, err := w.admitSend(project, []string{project})
	if err != nil || admission.Choice != rolelease.ChooseAction {
		return string(admission.Choice), err
	}
	forward, err := w.forwardRead()
	if err != nil {
		return "", err
	}
	head, err := w.headRead()
	if err != nil {
		return "", err
	}
	record, batch, err := rolelease.AdmitLegacyAction(key, rolelease.LegacySend{
		Send: lrSend(o.Pub, project, w.now()), Mode: rolelease.ModeOrdinary, Kind: rolelease.ActionForward, Target: lrForwardTarget,
		Holder:    &rolelease.HolderSnapshot{Session: lrSession("s1"), Process: lrProcess("p1"), State: rolelease.HolderLive},
		MessageID: lrForwardID(rolelease.ForwardIDLegacy, o.Pub), Prefixed: lrForwardID(rolelease.ForwardIDPrefixed, o.Pub),
	}, rolelease.LegacyRoute{Lease: w.read(), Head: head}, forward)
	if err != nil {
		return "", err
	}
	w.records[o.Pub] = key
	return string(record.Action.IDForm), w.apply(&batch)
}

func (w *lrWorld) publishForward(record rolelease.SendRecord, stamp string) (*rolelease.MailboxCopy, bool, error) {
	headers := native.Headers{{Name: native.HeaderPublicationDigest, Value: stamp}}
	w.notes.NextStoredAt(w.now())
	published, err := w.notes.Publish(w.ctx, rolelease.NewPublish(rolelease.WriteForwardCreation, record.Action.Target, record.Action.MessageID, headers, []byte(record.Action.Envelope)))
	if err != nil {
		return nil, false, err
	}
	copy, err := w.notes.Get(w.ctx, published.Sequence)
	return &copy, published.Duplicate, err
}

func (w *lrWorld) forwardCopies(record rolelease.SendRecord) []rolelease.EvidenceCopy {
	var copies []rolelease.EvidenceCopy
	for _, c := range w.notes.Stored() {
		if c.MsgID != record.Action.MessageID {
			continue
		}
		own := c.Digest.String() == lrDigest(w.modelPub(record.PublicationID))
		copies = append(copies, rolelease.EvidenceCopy{
			Copy: lrFrameCopy(c, own), Stamp: c.Digest.String(), SubjectOK: c.Subject == record.Action.Target, DigestOK: string(c.Body) == record.Action.Envelope,
		})
	}
	return copies
}

// lrFrameCopy is the named copy of a frame. Another writer's has a keep deadline.
func lrFrameCopy(c rolelease.MailboxCopy, own bool) rolelease.StoredCopy {
	copy := rolelease.StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt}
	if !own {
		copy.KeepUntil = c.StoredAt.Add(rolelease.CopyWindow)
	}
	return copy
}

// foreignForwardStep stores another writer's copy under the forward's id: its stamp is of a
// publication that the model never sends.
func (w *lrWorld) foreignForwardStep(o outcome) (string, error) {
	record, _, err := w.admission(w.records[o.Pub])
	if err != nil {
		return "", err
	}
	if _, duplicate, err := w.publishForward(record, lrDigest(0)); err != nil || duplicate {
		return "duplicate", err
	}
	return "stored", nil
}

func (w *lrWorld) loseForwardStep(o outcome) (string, error) {
	record, _, err := w.admission(w.records[o.Pub])
	if err != nil {
		return "", err
	}
	w.notes.LoseNextAnswer()
	if _, _, err := w.publishForward(record, lrDigest(o.Pub)); !errors.Is(err, rolelease.ErrAnswerLost) {
		return "answered", err
	}
	return "lost", nil
}

// settlement is what the adapter gives beside a settlement's own evidence, which holds the time when
// it saw another writer's copy.
func (w *lrWorld) settlement(seen bool) (rolelease.ActionSettlement, error) {
	forward, err := w.forwardRead()
	s := rolelease.ActionSettlement{Forward: forward}
	if seen {
		at := w.now()
		s.DuplicateAt = &at
	}
	return s, err
}

func (w *lrWorld) runForwardStep(o outcome) (string, error) {
	key := w.records[o.Pub]
	record, read, err := w.admission(key)
	if err != nil {
		return "", err
	}
	batch, err := w.settleForward(key, record, read)
	if err != nil {
		return "", err
	}
	if err := w.apply(batch); err != nil {
		return "", err
	}
	settled, _, err := w.admission(key)
	return string(settled.State), err
}

func (w *lrWorld) settleForward(key string, record rolelease.SendRecord, read rolelease.Entry) (*rolelease.Batch, error) {
	info, err := w.notes.Info(w.ctx)
	if err != nil {
		return nil, err
	}
	turn := rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence + 1}
	evidence := rolelease.ExecutionEvidence{Copies: w.forwardCopies(record), Holder: record.Action.Holder, Turn: turn, Read: turn}
	for range 2 {
		d, err := rolelease.DecideAct(record, evidence)
		if err != nil {
			return nil, err
		}
		s, err := w.settlement(d.Step == rolelease.ActBind)
		if err != nil {
			return nil, err
		}
		switch d.Step {
		case rolelease.ActOwnCopy:
			own := slices.IndexFunc(evidence.Copies, func(c rolelease.EvidenceCopy) bool { return c.Copy.Sequence == d.Copy.Sequence })
			return rolelease.SettleOwnCopy(key, read, evidence.Copies[own], s)
		case rolelease.ActBind:
			return w.impl.settleBinding(key, read, *d.Binding, s)
		case rolelease.ActPublish:
			copy, duplicate, err := w.publishForward(record, lrDigest(w.modelPub(record.PublicationID)))
			if err != nil {
				return nil, err
			}
			if !duplicate {
				return rolelease.ApplyExecutionResult(key, read, rolelease.ExecutionResult{Outcome: rolelease.ExecutionStored, Copy: copy, DigestOK: true}, s)
			}
			evidence.Copies, evidence.Published = w.forwardCopies(record), true
		default:
			return nil, fmt.Errorf("the act's step is %s", d.Step)
		}
	}
	return nil, errors.New("the act reached no settlement")
}

// repeatForwardStep applies each settlement of the forward again, with another writer's copy seen
// now.
func (w *lrWorld) repeatForwardStep(o outcome) (string, error) {
	key := w.records[o.Pub]
	record, read, err := w.admission(key)
	if err != nil {
		return "", err
	}
	s, err := w.settlement(true)
	if err != nil {
		return "", err
	}
	copies := w.forwardCopies(record)
	own, err := rolelease.SettleOwnCopy(key, read, copies[0], s)
	if err != nil {
		return "", err
	}
	foreign := copies[0].Copy
	foreign.KeepUntil = foreign.StoredAt.Add(rolelease.CopyWindow)
	bound, err := rolelease.SettleBinding(key, read, lrForeignBinding(o.Pub, foreign), s)
	if err != nil {
		return "", err
	}
	if own != nil || bound != nil {
		return "written", errors.Join(w.apply(own), w.apply(bound))
	}
	return "unchanged", nil
}

func lrForeignBinding(pub int64, copy rolelease.StoredCopy) rolelease.FenceBinding {
	return rolelease.FenceBinding{Digest: lrDigest(pub), Kind: rolelease.BindingForeignDuplicate, Copy: &copy}
}

// applyStored applies a stored result whose copy lies at at on subject, with the executor's word on
// its forward digest.
func (w *lrWorld) applyStored(key string, read rolelease.Entry, record rolelease.SendRecord, at rolelease.StoredCopy, subject string, digestOK bool, s rolelease.ActionSettlement) (*rolelease.Batch, error) {
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return nil, err
	}
	copy := rolelease.MailboxCopy{StreamID: at.StreamID, Sequence: at.Sequence, StoredAt: at.StoredAt, Subject: subject, MsgID: record.Action.MessageID, Digest: digest}
	return rolelease.ApplyExecutionResult(key, read, rolelease.ExecutionResult{Outcome: rolelease.ExecutionStored, Copy: &copy, DigestOK: digestOK}, s)
}

func (w *lrWorld) wrongForwardStep(o outcome) (string, error) {
	key := w.records[o.Pub]
	record, read, err := w.admission(key)
	if err != nil {
		return "", err
	}
	s, err := w.settlement(true)
	if err != nil {
		return "", err
	}
	at := rolelease.StoredCopy{StreamID: lrNotesStream, Sequence: 99, StoredAt: w.now(), KeepUntil: w.now().Add(rolelease.CopyWindow)}
	var batch *rolelease.Batch
	switch o.Proof {
	case "binding":
		batch, err = w.impl.settleBinding(key, read, lrForeignBinding(0, at), s)
	case "copy":
		batch, err = rolelease.SettleOwnCopy(key, read, rolelease.EvidenceCopy{Copy: at, Stamp: lrDigest(o.Pub), DigestOK: true}, s)
	case "result":
		batch, err = w.applyStored(key, read, record, at, "notifications.agent.ses_other", true, s)
	case "digest":
		batch, err = w.applyStored(key, read, record, at, record.Action.Target, false, s)
	default:
		return "", fmt.Errorf("%q is no wrong evidence", o.Proof)
	}
	switch {
	case errors.Is(err, rolelease.ErrRecordState) || errors.Is(err, rolelease.ErrCopyUnverified):
		return "refused", nil
	case err != nil:
		return "", err
	}
	return "settled", w.apply(batch)
}

func (w *lrWorld) decideForwardMoveStep(o outcome) (string, error) {
	record, read, err := w.admission(w.records[o.Pub])
	if err != nil {
		return "", err
	}
	lease, err := w.record()
	if err != nil || lease.State != rolelease.RecordQuiesced {
		return string(lease.State), err
	}
	id := lease.Lease.Activating.ActivationID
	in, err := w.moveInput(*lease.Lease.Activating)
	if err != nil {
		return "", err
	}
	d, err := rolelease.DecideMoveSend(in, record, rolelease.MoveSendEvidence{Copies: w.forwardCopies(record)})
	if err != nil {
		return "", err
	}
	stage, err := w.moveStage(o.Pub)
	if err != nil {
		return "", err
	}
	batch, err := rolelease.StageMoveDecision(rolelease.MoveStage{Lease: lease, ActivationID: id, Action: read, Stage: stage}, d)
	if err != nil {
		return "", err
	}
	return "decided", w.apply(batch)
}

// moveInput is what the driver that quiesced a value decides an action from: that value, and a scan of
// the old lanes through the move's fence, whose own message the fake stream does not hold.
func (w *lrWorld) moveInput(quiesced rolelease.Activating) (rolelease.MoveInput, error) {
	info, err := w.notes.Info(w.ctx)
	upper := rolelease.StreamPosition{StreamID: info.StreamID, Sequence: max(info.LastSequence, quiesced.Quiesced.FenceAck.Sequence)}
	return rolelease.MoveInput{ActivationID: quiesced.ActivationID, Activating: quiesced, Scan: rolelease.MoveScan{Complete: true, CapturedAt: w.now(), Upper: upper}}, err
}

// moveStage reads the key that holds a move's decision for the forward of pub.
func (w *lrWorld) moveStage(pub int64) (rolelease.KeyRead, error) {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindMoveDecision, Generation: w.gen, Role: lrRole, IDHash: lrIDHash(pub)})
	return w.keyRead(key), err
}

func (w *lrWorld) applyForwardMoveStep(o outcome) (string, error) {
	key := w.records[o.Pub]
	_, read, err := w.admission(key)
	if err != nil {
		return "", err
	}
	forward, err := w.forwardRead()
	if err != nil {
		return "", err
	}
	lease, err := w.record()
	if err != nil {
		return "", err
	}
	stage, err := w.moveStage(o.Pub)
	if err != nil {
		return "", err
	}
	apply := rolelease.MoveApply{Lease: lease, Stage: stage, Forward: forward}
	if active := lease.Lease.Active; active != nil {
		apply.Holder = rolelease.SnapshotHolder(*active, rolelease.HolderLive)
	}
	batch, err := w.impl.applyMove(key, read, apply)
	if err != nil {
		return "", err
	}
	if err := w.apply(batch); err != nil {
		return "", err
	}
	settled, _, err := w.admission(key)
	return string(settled.State), err
}

func (w *lrWorld) switchForwardStep(outcome) (string, error) {
	forward, err := w.forwardRead()
	if err != nil {
		return "", err
	}
	batch, err := w.impl.switchForward(*forward, w.now(), lrForwardEvidence)
	if errors.Is(err, rolelease.ErrSwitchRefused) {
		return "refused", nil
	} else if err != nil {
		return "", err
	}
	return "switched", w.apply(&batch)
}

func (w *lrWorld) firstAt(reached func(forwardState) bool) time.Time {
	return w.times.at[slices.IndexFunc(w.states, func(s decodedState) bool { return reached(s.Forward) })]
}

func (w *lrWorld) compareForward() error {
	m := w.state().Forward
	if !m.Started {
		return nil
	}
	forward, err := w.forwardRead()
	if err != nil {
		return err
	}
	var d lrDiff
	d.want("barrier", forward.Record.Barrier.UTC(), w.firstAt(func(f forwardState) bool { return f.Turn == m.Barrier }))
	d.want("outstanding count", forward.Record.Outstanding, uint64(m.Count))
	d.want("prefixed id form", forward.Record.Switched(), m.Switched)
	frames := slices.DeleteFunc(w.notes.Stored(), func(c rolelease.MailboxCopy) bool { return c.Subject != lrForwardTarget })
	if len(frames) != len(m.Frames) {
		d.add("%d copies on the agent subject, the model's %d", len(frames), len(m.Frames))
		return d.err(w.forwardKey())
	}
	for _, pub := range slices.Sorted(maps.Keys(m.Sends)) {
		x := m.Sends[pub]
		code, _, err := w.admission(w.records[pub])
		if err != nil {
			return err
		}
		stage, err := w.moveStage(pub)
		if err != nil {
			return err
		}
		d.want("a stored move decision of "+lrPub(pub), stage.Found && !stage.Entry.Deleted, x.State == "accepting" && x.Moved.Frame > 0)
		form, caller := rolelease.ForwardIDForm(x.Form), lrCaller()
		want := rolelease.SendRecord{
			State: rolelease.SendState(x.State), PublicationID: lrPub(pub), OriginSubject: lrOrigin, StatedSender: lrSender, SenderKind: rolelease.CallerSession,
			Route: rolelease.RouteDirect, Caller: &caller, Role: lrRole, Project: lrProject("a"), Path: rolelease.PathAction, CreatedAt: w.firstAt(func(f forwardState) bool { _, admitted := f.Sends[pub]; return admitted }),
			Action: &rolelease.LegacyAction{
				Kind: rolelease.ActionForward, Target: lrForwardTarget, Envelope: lrEnvelope, MessageID: lrForwardID(form, pub), Mode: rolelease.ModeOrdinary,
				Holder: &rolelease.HolderSnapshot{Session: lrSession("s1"), Process: lrProcess("p1"), State: rolelease.HolderLive}, IDForm: form,
			},
		}
		if x.Frame > 0 {
			copy := lrFrameCopy(frames[x.Frame-1], m.Frames[x.Frame].Own)
			want.Copy = &copy
		}
		d.wantAll("the forward of "+lrPub(pub), reflect.ValueOf(code), reflect.ValueOf(want))
	}
	return d.err(w.forwardKey())
}
