package roleepoch_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

// record reads the record of publication pub in the serving generation, or in the newest earlier one that a
// move left it in. A delete marker ends the search.
func (w *imWorld) record(pub int64) (rolelease.SendRecord, rolelease.Entry, error) {
	for generation := w.gen; generation > 0; generation-- {
		key := imAdmissionKey(generation, w.hash(pub))
		entry, ok := w.leases.Peek(key)
		if !ok {
			continue
		}
		if entry.Deleted {
			break
		}
		record, err := rolelease.DecodeAdmissionRecord(key, entry.Value)
		if err != nil {
			return rolelease.SendRecord{}, entry, err
		}
		return *record.Send, entry, nil
	}
	return rolelease.SendRecord{}, rolelease.Entry{}, fmt.Errorf("%w: no record of publication %d", rolelease.ErrNotFound, pub)
}

func (w *imWorld) group(record rolelease.SendRecord) (*rolelease.ImportGroup, error) {
	target := record.OriginalCopy()
	listing, err := w.leases.List(w.ctx)
	if err != nil || target == nil {
		return nil, err
	}
	for _, entry := range listing.Entries {
		info, err := rolelease.ParseKey(entry.Key)
		if err != nil {
			return nil, err
		}
		if entry.Deleted || info.Kind != rolelease.KindImportGroup || info.Generation != w.gen {
			continue
		}
		group, err := rolelease.DecodeImportGroup(entry.Key, entry.Value)
		if err != nil {
			return nil, err
		}
		if group.Target.Sequence == target.Sequence && group.Target.StoredAt.Equal(target.StoredAt) {
			return &group, nil
		}
	}
	return nil, nil
}

// storeCanonical admits, stores and completes a send that no import made, under the key of its message.
// Without recorded only its copy is stored: the bucket lost the rest.
func (w *imWorld) storeCanonical(pub, message int64, at time.Time, recorded bool) error {
	caller, key := lrCaller(), message
	for _, f := range w.states[0].Imports.Frames {
		if f.Message == message {
			key = f.Key
		}
	}
	w.pubIDs[pub] = imSenderKey(key)
	w.hashes[pub] = rolelease.SendKeyHash(caller, w.pubIDs[pub])
	send := rolelease.CanonicalSend{
		PublicationID: w.pubIDs[pub], OriginSubject: lrOrigin, StatedSender: lrSender, SenderKind: rolelease.CallerSession, Route: rolelease.RouteDirect,
		Caller: &caller, Role: lrRole, Project: imProject, Envelope: []byte(imEnvelope(message, key)), CreatedAt: at,
	}
	record := imImportedSend(send.PublicationID, lrOrigin, string(send.Envelope), at)
	record.SenderKind, record.Caller = send.SenderKind, &caller
	var lookup rolelease.SendLookup
	if recorded {
		lease, err := w.lease()
		if err != nil {
			return err
		}
		if lookup, err = rolelease.LookUpSend(w.ctx, w.leases, lease, rolelease.SendIdentity{Sender: lrVerified([]string{imProject}), PublicationID: send.PublicationID, StatedSender: lrSender, At: at}); err != nil {
			return err
		}
		admitted, batch, err := rolelease.AdmitSend(send, lookup, rolelease.SelectedAnswer{Outcome: rolelease.OutcomeStored})
		if err != nil {
			return err
		}
		if err := w.apply(&batch); err != nil {
			return err
		}
		record = admitted
	}
	p, err := rolelease.SendCopy(record, w.streams().Mailbox, w.lastOn(w.mailbox, lrSubject(imProject)))
	if err != nil {
		return err
	}
	stored, answer, err := w.publish(w.mailbox, p, at)
	if err != nil {
		return err
	}
	w.mail[int64(answer.Sequence)] = answer.Sequence
	if w.k > 0 {
		w.mail[w.cur().Mail] = answer.Sequence
	}
	if !recorded {
		return nil
	}
	copy, err := rolelease.VerifyRoleCopy(record, answer, stored)
	if err != nil {
		return err
	}
	return w.completeCanonical(lookup.Key, record, copy, at)
}

func (w *imWorld) completeCanonical(key string, record rolelease.SendRecord, copy rolelease.StoredCopy, at time.Time) error {
	index, err := rolelease.IndexWrite(key, record, copy)
	if err != nil {
		return err
	}
	if err := w.apply(&index); err != nil {
		return err
	}
	record, stored, err := rolelease.MarkStored(key, w.keyRead(key).Entry, copy, w.keyRead(index.Ops[0].Key).Entry, fmt.Sprintf("%032x", 0x7000+copy.Sequence))
	if err != nil {
		return err
	}
	if err := w.apply(&stored); err != nil {
		return err
	}
	wake, err := rolelease.RoleWake(record, lrWakeTopic, nil)
	if err != nil {
		return err
	}
	if _, _, err := w.publish(w.side, wake, at); err != nil {
		return err
	}
	_, cleared, err := rolelease.ClearWake(key, w.keyRead(key).Entry)
	if err != nil {
		return err
	}
	return w.apply(&cleared)
}

func (w *imWorld) deliver(pub int64) (string, error) {
	record, _, err := w.record(pub)
	if err != nil {
		return "", err
	}
	c, err := w.mailbox.Get(w.ctx, record.Copy.Sequence)
	if err != nil {
		return "", err
	}
	lease, err := w.lease()
	if err != nil {
		return "", err
	}
	d, err := rolelease.DeliverCopy(lease.Lease, c, &record)
	if err != nil || !d.Data {
		return "no data", err
	}
	message, err := imMessageOf(c)
	w.events = append(w.events, importEvent{Kind: "data", Path: "canonical", Message: message})
	return "data", err
}

func imMessageOf(c rolelease.MailboxCopy) (int64, error) {
	envelope, _, err := rolelease.DecodeStoredRoleCopy(c.Body)
	if err != nil {
		return 0, err
	}
	var body imBody
	if err := json.Unmarshal(envelope, &body); err != nil {
		return 0, err
	}
	return strconv.ParseInt(body.SourceEventID, 10, 64)
}

func imRecordMessage(record rolelease.SendRecord) (int64, error) {
	source, err := record.NoticeInputs()
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(source.SourceEventID, 10, 64)
}

func (w *imWorld) scanPage(scan rolelease.PrefixScan) (rolelease.PrefixScan, error) {
	lease, err := w.lease()
	if err != nil {
		return scan, err
	}
	return rolelease.ScanPrefix(w.ctx, w.leases, lease, w.mailbox, scan, lrPage)
}

// decide ends a delivered copy as its holder does, which claims the vacant role first, or expires it.
func (w *imWorld) decide(pub int64, kind string) (string, error) {
	record, entry, err := w.record(pub)
	if err != nil {
		return "", err
	}
	c, err := w.mailbox.Get(w.ctx, record.Copy.Sequence)
	if err != nil {
		return "", err
	}
	if kind == "expired" {
		return w.expire(c, record)
	}
	lease, err := w.held()
	if err != nil {
		return "", err
	}
	scope, err := rolelease.ReadCaller{Projects: []string{imProject}}.Scope()
	if err != nil {
		return "", err
	}
	req := rolelease.ReceiptRequest{
		Session: imHolder, ClientInstanceID: lrHolderProcess, Pair: lease.Authority().Pair, Scope: scope, Project: imProject, PublicationID: record.PublicationID, Sequence: c.Sequence,
	}
	var scan rolelease.PrefixScan
	for range lrReceiptPages {
		evidence := rolelease.CopyEvidence{Stored: &c, Record: &record}
		var d rolelease.ReceiptDecision
		if kind == "refused" {
			d, err = rolelease.DecideRefusal(w.leaseRead(lrRole), rolelease.RefusalRequest{Receipt: req, Reason: native.AgentInputRefused}, evidence, scan)
		} else {
			d, err = rolelease.DecideReceipt(w.leaseRead(lrRole), req, evidence, scan)
		}
		switch {
		case err != nil:
			return "", err
		case d.Write == nil && d.Help == rolelease.HelpScan:
			if scan, err = w.scanPage(d.Scan); err != nil {
				return "", err
			}
			continue
		case d.Write == nil:
			return string(d.Outcome), nil
		}
		if err := w.apply(d.Write); err != nil || kind == "refused" {
			return kind, err
		}
		if lease, err = w.lease(); err != nil {
			return "", err
		}
		_, settled, err := rolelease.SettleSendRecord(entry.Key, entry, lease.Lease, &c)
		if err != nil {
			return "", err
		}
		return kind, w.apply(&settled)
	}
	return "", errors.New("the receipt's scan has no end")
}

func (w *imWorld) held() (rolelease.RoleRecord, error) {
	lease, err := w.lease()
	if err != nil || lease.Authority() == nil || lease.Authority().Holder != nil {
		return lease, err
	}
	d, err := rolelease.DecideClaim(w.ctx, w.leaseRead(lrRole), rolelease.ClaimRequest{
		Session: imHolder, ClientInstanceID: lrHolderProcess, Context: lrContext(imHolder), Projects: []string{imProject}, Mode: rolelease.ClaimHard, NativeSession: true, Coordinator: true,
	}, leasetest.NewPresence(), leasetest.NoMarkOf(w.leaseRead(lrRole)), w.now(), false)
	if err != nil {
		return lease, err
	}
	if d.Outcome != rolelease.ClaimGranted {
		return lease, fmt.Errorf("the claim of a vacant role answers %s", d.Outcome)
	}
	if err := w.apply(d.Write); err != nil {
		return lease, err
	}
	return w.lease()
}

func (w *imWorld) expire(c rolelease.MailboxCopy, record rolelease.SendRecord) (string, error) {
	var scan rolelease.PrefixScan
	for range lrReceiptPages {
		d, err := rolelease.DecideExpiry(w.leaseRead(lrRole), c, record, scan, w.now())
		switch {
		case err != nil:
			return "", err
		case d.Outcome == rolelease.ExpiryDecided:
			return "expired", w.apply(d.Write)
		case d.Outcome != rolelease.ExpiryScan:
			return string(d.Outcome), nil
		}
		if scan, err = w.scanPage(d.Scan); err != nil {
			return "", err
		}
	}
	return "", errors.New("the expiry's scan has no end")
}

func (w *imWorld) loseStage(pub int64) (string, error) {
	_, entry, err := w.record(pub)
	if err != nil {
		return "", err
	}
	lanes, err := w.scan()
	if err != nil {
		return "", err
	}
	keys, err := w.leases.List(w.ctx, append(rolelease.RoleFilters(w.gen, lrRole), "adm.>")...)
	if err != nil {
		return "", err
	}
	info, err := w.mailbox.Info(w.ctx)
	if err != nil {
		return "", err
	}
	var ended []rolelease.ImportOccurrence
	for _, c := range w.notes.Stored() {
		var seq uint64
		if n, _ := fmt.Sscanf(c.MsgID, "old-end-%d", &seq); n == 1 {
			if modelSeq, ok := w.noteOf[seq]; ok {
				if occ, ok := w.frames[modelSeq]; ok {
					ended = append(ended, occ)
				}
			}
		}
	}
	in := rolelease.StageLossInput{
		Key: entry.Key, Read: entry, CanonicalRead: true, OldEndRead: true, Copies: w.mailbox.Stored(), Lanes: lanes.Candidates, Ended: ended, Keys: keys, Now: w.now(),
		Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence},
	}
	if in.Notices, err = w.sentNotices(); err != nil {
		return "", err
	}
	if w.impl.stageLoss != nil {
		w.impl.stageLoss(&in)
	}
	batch, err := rolelease.DecideStageLoss(in)
	if err != nil {
		return "", err
	}
	if batch == nil {
		return "no decision", nil
	}
	if err := w.apply(batch); err != nil {
		return "", err
	}
	record, _, err := w.record(pub)
	if errors.Is(err, rolelease.ErrNotFound) || err == nil && record.Decision != nil && !record.Decision.Owed {
		return "ended", nil
	}
	return "lost", err
}

func (w *imWorld) publishGap(p rolelease.Publish) (rolelease.MailboxCopy, error) {
	bound, err := rolelease.BindRoleGapPredecessor(p, w.lastOn(w.mailbox, p.Subject))
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	stored, _, err := w.publish(w.mailbox, bound, w.now())
	return stored, err
}

func imStoredAs(m *leasetest.Mailbox, p rolelease.Publish, start rolelease.NoticeStart) *rolelease.MailboxCopy {
	for _, c := range m.Stored() {
		if rolelease.StoredAs(p, c, start) {
			return &c
		}
	}
	return nil
}

func imNotice(slot rolelease.PendingSlot, record rolelease.SendRecord) (rolelease.Publish, error) {
	return rolelease.SenderNotice(slot, lrNoticeTopic, nil, lrNotice(slot, rolelease.NoticeOriginal(slot, &record)))
}

// tell finishes the owed decision of publication pub: through the project's slot under a lease, and from
// the record alone for a role with none. It answers whether the sender's notice was stored now.
func (w *imWorld) tell(pub int64) (string, error) {
	record, entry, err := w.record(pub)
	if err != nil {
		return "", err
	}
	stored := len(w.notes.Stored())
	lease, err := w.lease()
	if err == nil && lease.Authority() == nil {
		err = w.tellUnleased(entry, record)
	} else if err == nil {
		err = w.drainOwed(pub)
	}
	if err != nil || len(w.notes.Stored()) == stored {
		return "found", err
	}
	message, err := imRecordMessage(record)
	w.events = append(w.events, importEvent{Kind: "notice", Path: "canonical", Message: message})
	return "stored", err
}

func (w *imWorld) tellUnleased(entry rolelease.Entry, record rolelease.SendRecord) error {
	slot, err := rolelease.NoticeSlot(record, w.streams().Mailbox)
	if err != nil {
		return err
	}
	gap, err := rolelease.GapMarker(lrRole, imProject, *slot.Notice)
	if err != nil {
		return err
	}
	marker, err := w.publishGap(gap)
	if err != nil {
		return err
	}
	p, err := imNotice(slot, record)
	if err != nil {
		return err
	}
	notice, _, err := w.publish(w.notes, p, w.now())
	if err != nil {
		return err
	}
	w.recordNote(w.cur().Tail, notice.Sequence)
	batch, err := rolelease.DischargeNotice(entry.Key, entry, w.leaseRead(lrRole), w.streams().Mailbox, marker, notice)
	if err != nil {
		return err
	}
	return w.apply(batch)
}

func (w *imWorld) drainOwed(pub int64) error {
	var scan rolelease.PrefixScan
	for range 60 {
		record, entry, err := w.record(pub)
		if err != nil {
			return err
		}
		lease, err := w.lease()
		if err != nil {
			return err
		}
		state := lease.Authority().Projects[imProject]
		if state.Pending != nil {
			if err := w.drainSlot(state, record, rolelease.DecidedRecord{Key: entry.Key, Read: entry}); err != nil {
				return err
			}
			continue
		}
		d, err := rolelease.DecideOwed(w.leaseRead(lrRole), entry.Key, entry, scan, w.streams().Mailbox)
		switch {
		case err != nil || d.Step == rolelease.OwedNone:
			return err
		case d.Step == rolelease.OwedInstall:
			err = w.apply(d.Write)
		case d.Step == rolelease.OwedScan:
			scan, err = w.scanPage(d.Scan)
		default:
			err = fmt.Errorf("the owed decision waits at %s", d.Step)
		}
		if err != nil {
			return err
		}
	}
	return errors.New("the owed decision took 60 steps")
}

func (w *imWorld) drainSlot(state rolelease.ProjectState, record rolelease.SendRecord, decided rolelease.DecidedRecord) error {
	slot, read := *state.Pending, w.leaseRead(lrRole)
	start := rolelease.NoticeStartOf(lrRole, imProject, slot, record, nil)
	p, err := imNotice(slot, record)
	if err != nil {
		return err
	}
	notice := imStoredAs(w.notes, p, start)
	var batch *rolelease.Batch
	if slot.Notice != nil {
		gap, err := rolelease.GapMarker(lrRole, imProject, *slot.Notice)
		if err != nil {
			return err
		}
		progress := rolelease.NoticeProgress{Marker: imStoredAs(w.mailbox, gap, start), Notice: notice, Start: start}
		switch step := rolelease.NextNoticeStep(&slot, progress); step {
		case rolelease.NoticeStoreMarker:
			_, err = w.publishGap(gap)
			return err
		case rolelease.NoticePublish:
			stored, _, err := w.publish(w.notes, p, w.now())
			if err == nil {
				w.recordNote(w.cur().Tail, stored.Sequence)
			}
			return err
		case rolelease.NoticeClear:
			if batch, err = rolelease.ClearPendingNotice(read, imProject, *slot.Notice, progress, decided); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the pending notice waits at %s", step)
		}
		return w.apply(batch)
	}
	routing, ok := record.SenderRouting(lrNoticeTopic)
	if !ok {
		return errors.New("the refused send names no sender")
	}
	in := rolelease.DeadLetterInput{Role: lrRole, Project: imProject, Refusal: *slot.Refusal, Routing: routing}
	letter, err := rolelease.FindDeadLetter(in, start, w.side.Stored())
	if err != nil {
		return err
	}
	progress := rolelease.RefusalProgress{DeadLetter: letter, DeadLetterRead: true, Notice: notice, Start: start}
	switch step := rolelease.NextRefusalStep(state, progress); step {
	case rolelease.RefusalStoreDeadLetter:
		dead, err := rolelease.RefusalDeadLetter(in, w.lastOn(w.side, lrDeadLetterSubject(imProject)))
		if err == nil {
			_, _, err = w.publish(w.side, dead, w.now())
		}
		return err
	case rolelease.RefusalPublishNotice:
		stored, _, err := w.publish(w.notes, p, w.now())
		if err == nil {
			w.recordNote(w.cur().Tail, stored.Sequence)
		}
		return err
	case rolelease.RefusalMovePosition:
		batch, err = rolelease.MoveRefusedPosition(read, imProject, *slot.Refusal, progress, decided)
	case rolelease.RefusalClear:
		batch, err = rolelease.ClearRefusal(read, imProject, *slot.Refusal, progress, decided)
	default:
		return fmt.Errorf("the pending refusal waits at %s", step)
	}
	if err != nil {
		return err
	}
	return w.apply(batch)
}
