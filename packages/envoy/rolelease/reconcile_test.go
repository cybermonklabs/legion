package rolelease_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	rcOldStream   = "7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c"
	rcKeptLane    = "notifications.envoy.kept.role.INFRA.reviewer"
	rcFormerLane  = "notifications.agent.ses-b"
	rcKindHeader  = "Test-Occurrence"
	rcStampHeader = "Test-Stamp"
	rcMover       = "3131313131313131a4a4a4a4a4a4a4a4"
)

var (
	errOldRefused = errors.New("the old path admits no turn")
	errOldStale   = errors.New("the old path's write is under a turn that another message followed")
)

func rcActivation(generation uint64) string { return s3Hex(0xac0000 + int(generation)) }

type rcOldBody struct {
	EventID       string `json:"event_id"`
	Source        string `json:"source"`
	SourceEventID string `json:"source_event_id"`
	DedupeKey     string `json:"dedupe_key"`
	IssuedAt      int64  `json:"issued_at"`
	Summary       string `json:"payload_summary"`
	Payload       string `json:"payload"`
}

func rcOldEnvelope(key, event string) string {
	return fmt.Sprintf(`{"event_id":%q,"source":"agent","source_event_id":%q,"topic":"roles.INFRA.reviewer","dedupe_key":%q,"issued_at":1766597581,"payload_summary":"a summary","payload":"hello from %s","trace_id":"t-1","sender":{"session_id":"ses_02sender"}}`, event, "se-"+event, key, event)
}

func (w *rcWorld) keep(ctx context.Context, subject string, kind rolelease.OccurrenceKind, key, event string) (rolelease.MailboxCopy, error) {
	w.n++
	if _, held := w.ids[key]; !held {
		w.ids[key] = rolelease.ImportedKeyHash(key)
	}
	c, err := nlPublish(ctx, w.old, rolelease.Publish{
		Subject: subject, MsgID: fmt.Sprintf("old-%d", w.n), Headers: native.Headers{{Name: rcKindHeader, Value: string(kind)}}, Body: []byte(rcOldEnvelope(key, event)),
	})
	if err == nil {
		position := rolelease.ImportPositionID(rolelease.ImportAnchor{StreamID: c.StreamID, Sequence: c.Sequence})
		w.ids[position] = rolelease.ImportedKeyHash(position)
	}
	return c, err
}

func (w *rcWorld) endOld(ctx context.Context, seq uint64) error {
	_, err := nlPublish(ctx, w.old, rolelease.Publish{Subject: "notifications.envoy.expired", MsgID: rcEndID(seq), Body: []byte("{}")})
	return err
}

func rcEndID(seq uint64) string { return fmt.Sprintf("envoy.kept-expired.%s.%d", recRole, seq) }

func (w *rcWorld) fenceLog(ctx context.Context) (rolelease.FenceLog, error) {
	return w.roleFence(ctx, recRole)
}

func (w *rcWorld) roleFence(ctx context.Context, role string) (rolelease.FenceLog, error) {
	info, err := w.old.Info(ctx)
	log := rolelease.FenceLog{Read: true, Role: role, Subject: "notifications.envoy.kept.fence." + role, StreamID: info.StreamID}
	for _, c := range w.subjectCopies(ctx, w.old, log.Subject) {
		turn, decodeErr := rolelease.DecodeRoleTurn(c.Body)
		if decodeErr != nil {
			return log, decodeErr
		}
		log.Messages = append(log.Messages, rolelease.StoredTurn{RoleTurn: turn, Sequence: c.Sequence, StoredAt: c.StoredAt})
	}
	return log, err
}

func (w *rcWorld) frame(ctx context.Context, turn rolelease.RoleTurn) (uint64, error) {
	p, err := rolelease.RoleTurnWrite(classFenceSubject, turn, w.lastOn(ctx, w.old, classFenceSubject))
	if err != nil {
		return 0, err
	}
	published, err := w.old.Publish(ctx, p)
	return published.Sequence, err
}

func (w *rcWorld) moved(ctx context.Context, activation string) error {
	if _, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: activation}); err != nil {
		return err
	}
	_, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: activation})
	return err
}

func (w *rcWorld) takeTurn(ctx context.Context) (uint64, error) {
	log, err := w.fenceLog(ctx)
	if err != nil {
		return 0, err
	}
	d := w.rc.turn(log.Last(), legacyRoute(w.leases, w.gen).Lease, time.Now())
	if !d.Admit {
		return 0, errOldRefused
	}
	p, err := rolelease.RoleTurnWrite(classFenceSubject, rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: 2 * time.Second}, d.ExpectLastSequence)
	if err != nil {
		return 0, err
	}
	published, err := w.old.Publish(ctx, p)
	return published.Sequence, err
}

func (w *rcWorld) writeUnder(ctx context.Context, turn uint64, key, event string) (rolelease.MailboxCopy, error) {
	if w.lastOn(ctx, w.old, classFenceSubject) != turn {
		return rolelease.MailboxCopy{}, errOldStale
	}
	return w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, key, event)
}

func (w *rcWorld) oldSend(ctx context.Context, key, event string) (rolelease.MailboxCopy, error) {
	turn, err := w.takeTurn(ctx)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	c, err := w.writeUnder(ctx, turn, key, event)
	if err != nil {
		return c, err
	}
	release, err := rolelease.RoleTurnWrite(classFenceSubject, rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: "listener-a", Releases: turn}, turn)
	if err == nil {
		_, err = w.old.Publish(ctx, release)
	}
	return c, err
}

func (w *rcWorld) scanOld(ctx context.Context) (rolelease.RecoveryLanes, error) {
	info, err := w.old.Info(ctx)
	if err != nil {
		return rolelease.RecoveryLanes{}, err
	}
	stored := w.old.Stored()
	lanes := rolelease.RecoveryLanes{
		Scan: rolelease.MoveScan{Complete: true, CapturedAt: time.Now()}, ScanID: s3Hex(0x5ca0 + len(stored)), Pin: w.pin, First: info.LastSequence + 1,
		Boundary: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, LegacyBase: rolelease.LegacyBase{Revision: 812, Absent: true}, LostNothingSince: w.lossless,
	}
	var events []string
	found := map[string]rolelease.ImportCandidate{}
	for _, c := range stored {
		kind := rolelease.OccurrenceKind(s2Header(c, rcKindHeader))
		if kind == "" {
			continue
		}
		var body rcOldBody
		if err := json.Unmarshal(c.Body, &body); err != nil {
			return lanes, err
		}
		o := rolelease.ImportedOccurrence{
			ImportOccurrence: rolelease.ImportOccurrence{Kind: kind, Subject: c.Subject, StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt, Identities: []string{body.DedupeKey}},
			Fields:           rolelease.ImportFields{Source: body.Source, SourceEventID: body.SourceEventID, IssuedAt: body.IssuedAt, Payload: body.Payload, Summary: body.Summary},
			EndRead:          kind != rolelease.OccurrenceForward,
		}
		if kind != rolelease.OccurrenceForward {
			if c.Subject == rcKeptLane {
				lanes.First = min(lanes.First, c.Sequence)
			}
			for _, end := range stored {
				if end.MsgID == rcEndID(c.Sequence) {
					o.Left, o.EndSequence = rolelease.ImportEnded, end.Sequence
				}
			}
		} else if slices.ContainsFunc(stored, func(mark rolelease.MailboxCopy) bool { return mark.MsgID == rcWithdrawID(c.Sequence) }) {
			o.Left = rolelease.ImportWithdrawn
		}
		candidate, held := found[body.EventID]
		if !held {
			events = append(events, body.EventID)
			candidate = rolelease.ImportCandidate{
				SenderKey: body.DedupeKey, Evidence: rolelease.ImportEvidence{Role: recRole, EventID: body.EventID},
				Send: rolelease.SendRecord{
					State: rolelease.SendAccepting, PublicationID: body.DedupeKey, OriginSubject: c.Subject, StatedSender: native.StatedSender(c.Body), SenderKind: rolelease.CallerSession,
					Route: rolelease.RouteDirect, Role: recRole, Project: recProject, Path: rolelease.PathCanonical, Message: string(c.Body), CreatedAt: c.StoredAt,
				},
			}
		}
		candidate.Evidence.Occurrences = append(candidate.Evidence.Occurrences, o)
		found[body.EventID] = candidate
	}
	for _, event := range events {
		lanes.Candidates = append(lanes.Candidates, found[event])
	}
	return lanes, nil
}

func rcWithdrawID(seq uint64) string { return fmt.Sprintf("withdraw-%d", seq) }

func (w *rcWorld) readAction(_ context.Context, key string) error {
	record, _, err := w.record(key)
	if err != nil {
		return err
	}
	read := rolelease.RecoveryActionRead{Key: key}
	if a := w.lease().Active; a != nil && a.Holder != nil {
		read.Holder = &rolelease.HolderSnapshot{Session: a.Holder.Session, Process: a.Holder.ClientInstanceID, State: rolelease.HolderLive, Pair: a.Pair}
	}
	for _, c := range w.old.Stored() {
		var body rcOldBody
		if s2Header(c, rcKindHeader) == "" || json.Unmarshal(c.Body, &body) != nil || body.DedupeKey != record.PublicationID {
			continue
		}
		read.Evidence.Copies = append(read.Evidence.Copies, rolelease.EvidenceCopy{
			Copy:  rolelease.StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt, KeepUntil: c.StoredAt.Add(72 * time.Hour)},
			Stamp: s2Header(c, rcStampHeader), SubjectOK: true, DigestOK: true, SameMessage: true,
		})
	}
	w.actionOf = append(w.actionOf, read)
	return nil
}

func (w *rcWorld) publishStep(ctx context.Context, step rolelease.RecoveryStep) error {
	p, stream := *step.Publish, w.mailbox
	var err error
	switch step.Action {
	case rolelease.RecoverFence, rolelease.RecoverMark, rolelease.RecoverRelease:
		stream = w.old
	case rolelease.RecoverCopyNotice:
		stream = w.notes
	case rolelease.RecoverImportCopy:
	default:
		if p, err = w.impl.bindGap(p, w.lastOn(ctx, w.mailbox, p.Subject)); err != nil {
			return err
		}
	}
	if _, err = stream.Publish(ctx, p); errors.Is(err, rolelease.ErrAnswerLost) || errors.Is(err, rolelease.ErrConditionFailed) {
		return nil
	}
	return err
}

func (w *rcWorld) eventCopies(event string) []rolelease.MailboxCopy {
	var copies []rolelease.MailboxCopy
	for _, c := range w.roleCopies() {
		if s2IsMarker(c) {
			continue
		}
		envelope, _, err := rolelease.DecodeStoredRoleCopy(c.Body)
		var body rcOldBody
		if err == nil && json.Unmarshal(envelope, &body) == nil && body.EventID == event {
			copies = append(copies, c)
		}
	}
	return copies
}

func (w *rcWorld) recordOfCopy(c rolelease.MailboxCopy) *rolelease.SendRecord {
	listing, err := w.leases.List(context.Background(), fmt.Sprintf("adm.%d.*", w.gen))
	if err != nil {
		return nil
	}
	for _, entry := range listing.Entries {
		if entry.Deleted {
			continue
		}
		record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
		if err == nil && record.Send != nil && record.Send.PublicationID == c.PublicationID && record.Send.OriginalCopy() != nil && record.Send.OriginalCopy().Sequence == c.Sequence &&
			record.Send.OriginalCopy().StreamID == s2Header(c, native.HeaderMailboxStreamID) {
			return record.Send
		}
	}
	return nil
}

func (w *rcWorld) deliveries(ctx context.Context, event string) (int, error) {
	if w.lease().Active != nil {
		n := 0
		for _, c := range w.eventCopies(event) {
			d, err := w.impl.deliver(w.lease(), c, w.recordOfCopy(c))
			if err != nil {
				return n, err
			}
			if d.Data {
				n++
			}
		}
		return n, nil
	}
	lanes, err := w.scanOld(ctx)
	if err != nil || w.lease().Generation != 0 {
		return 0, err
	}
	for _, c := range lanes.Candidates {
		if c.Evidence.EventID == event && slices.ContainsFunc(c.Evidence.Occurrences, func(o rolelease.ImportedOccurrence) bool { return o.Left == "" }) {
			return 1, nil
		}
	}
	return 0, nil
}

func rcOnce(ctx context.Context, w *rcWorld, events ...string) error {
	var errs []error
	for _, event := range events {
		n, err := w.deliveries(ctx, event)
		errs = append(errs, err, s2Expect(n == 1, "message %s is delivered on %d paths from %d stored copies, want one", event, n, len(w.eventCopies(event))))
	}
	return errors.Join(errs...)
}

func rcCommitted(ctx context.Context, w *rcWorld, imports int) error {
	log, err := w.fenceLog(ctx)
	if err != nil {
		return err
	}
	var stored []string
	for _, m := range log.Messages {
		if m.Kind == rolelease.TurnCommit && m.ActivationID != "" && m.ActivationID != rcMover && m.ActivationID != recOtherMove {
			stored = append(stored, m.ActivationID)
		}
	}
	active := w.lease().Active
	if active == nil || active.PendingImport != nil {
		return fmt.Errorf("the recovery left the lease %+v, want an Active one with no pending import", w.lease())
	}
	last := log.Last().Message
	return errors.Join(
		s2Expect(len(stored) == imports, "the fence subject holds the marks %v of the recoveries' imports, want %d", stored, imports),
		s2Expect(last != nil && last.Kind == rolelease.TurnCommit, "the last message of the fence subject is %+v, want a commit mark", last),
		s2Expect(imports == 0 || w.recovered(), "the lease names the recovery %+v as complete, want %s into generation %d", active.Recovered, w.basis.RecoveryID, w.basis.Generation),
	)
}

func (w *rcWorld) unleased() error {
	return s2Expect(w.lease().Generation == 0, "the recovery left the lease %+v, want none", w.lease())
}

func (w *rcWorld) lose(ctx context.Context) error {
	listing, err := w.leases.List(ctx, fmt.Sprintf("adm.%d.*", w.gen))
	if err != nil {
		return err
	}
	lanes, err := w.scanOld(ctx)
	if err != nil {
		return err
	}
	for _, entry := range listing.Entries {
		if entry.Deleted {
			continue
		}
		in, err := w.lossInput(ctx, entry, lanes)
		if err != nil {
			return err
		}
		batch, err := w.rc.loss(in)
		if err != nil {
			return err
		}
		if batch == nil {
			continue
		}
		if err := w.apply(ctx, batch); err != nil {
			return err
		}
		if left, held := w.leases.Peek(entry.Key); w.lease().Active == nil && held && !left.Deleted {
			if err := w.tellUnleased(ctx, entry.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *rcWorld) lossInput(ctx context.Context, entry rolelease.Entry, lanes rolelease.RecoveryLanes) (rolelease.StageLossInput, error) {
	info, err := w.mailbox.Info(ctx)
	if err != nil {
		return rolelease.StageLossInput{}, err
	}
	in := rolelease.StageLossInput{
		Key: entry.Key, Read: entry, CanonicalRead: true, Mailbox: rolelease.StreamPosition{StreamID: info.StreamID, Sequence: info.LastSequence}, Copies: w.roleCopies(),
		OldEndRead: true, Lanes: lanes.Candidates, Notices: w.sentNotices(), Now: time.Now(),
	}
	in.Keys, err = w.leases.List(ctx, append(rolelease.RoleFilters(w.gen, recRole), "adm.>")...)
	return in, err
}

func (w *rcWorld) tellUnleased(ctx context.Context, key string) error {
	record, read, err := w.record(key)
	if err != nil || record.Decision == nil || !record.Decision.Owed {
		return err
	}
	slot, err := rolelease.NoticeSlot(record, w.basis.StreamID)
	if err != nil {
		return err
	}
	gap, err := rolelease.GapMarker(recRole, record.Project, *slot.Notice)
	if err == nil {
		gap, err = rolelease.BindRoleGapPredecessor(gap, w.lastOn(ctx, w.mailbox, gap.Subject))
	}
	if err != nil {
		return err
	}
	marker, err := nlPublish(ctx, w.mailbox, gap)
	if err != nil {
		return err
	}
	headers := native.Headers{{Name: s2ReasonHeader, Value: string(slot.Notice.Reason)}}
	notice, err := rolelease.SenderNotice(slot, s2NoticeTopic, headers, s2NoticeBody("session", record.PublicationID, record.PublicationID, slot.Notice.ReadState))
	if err != nil {
		return err
	}
	stored, err := nlPublish(ctx, w.notes, notice)
	if err != nil {
		return err
	}
	batch, err := rolelease.DischargeNotice(key, read, w.read(), w.basis.StreamID, marker, stored)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func (w *rcWorld) abortedMove(ctx context.Context, events ...string) error {
	if _, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: rcMover}); err != nil {
		return err
	}
	w.put(rolelease.Lease{Generation: w.gen, Role: recRole, Activating: quiesced(rcMover, rolelease.MoverFirstUse, time.Now().Add(rolelease.ActivationWindow), drainEvidence())})
	lanes, err := w.scanOld(ctx)
	if err != nil {
		return err
	}
	for _, c := range lanes.Candidates {
		if !slices.Contains(events, c.Evidence.EventID) {
			continue
		}
		lease, err := w.read().Record()
		if err != nil {
			return err
		}
		if _, _, _, err := StageImport(ctx, w.leases, w.mailbox, lease, rcMover, c); err != nil {
			return err
		}
	}
	end := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.DeleteOp(w.key, w.revision()))
	return w.apply(ctx, &end)
}

func rcOldRun(impl rcImpl, run func(ctx context.Context, w *rcWorld) error) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		w.lossless = time.Now().Add(-100 * time.Hour)
		never := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.DeleteOp(w.key, w.revision()))
		if err := w.apply(ctx, &never); err != nil {
			return err
		}
		return run(ctx, w)
	})
}

func rcOldSends(ctx context.Context, w *rcWorld, events ...string) ([]rolelease.MailboxCopy, error) {
	var sent []rolelease.MailboxCopy
	for _, event := range events {
		c, err := w.oldSend(ctx, "key-"+event, event)
		if err != nil {
			return sent, err
		}
		sent = append(sent, c)
		synctest.Sleep(time.Second)
	}
	return sent, nil
}

func rcMarkAlone(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		if err := errors.Join(w.moved(ctx, rcMover), w.recover(ctx, true)); err != nil {
			return err
		}
		return errors.Join(rcCommitted(ctx, w, 1),
			s2Expect(w.lease().Active != nil && len(w.lease().Active.Projects) == 0 && w.lease().Active.Holder == nil, "the rebuilt lease holds %+v, want a vacant one with no project", w.lease().Active))
	})
}

func rcCommittedMove(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		if _, err := rcOldSends(ctx, w, "a", "b"); err != nil {
			return err
		}
		if err := errors.Join(w.abortedMove(ctx, "a", "b"), w.moved(ctx, rcMover)); err != nil {
			return err
		}
		w.leases.Recreate()
		if _, err := w.oldSend(ctx, "key-late", "late"); !errors.Is(err, errOldRefused) {
			return fmt.Errorf("after the loss the old path answers a new send with %v over the commit mark, want %w", err, errOldRefused)
		}
		var retried error
		w.after = func(step rolelease.RecoveryStep) error {
			if step.Action == rolelease.RecoverLease {
				w.after = nil
				_, retried = w.retry(ctx, "key-a", rcSender())
			}
			return nil
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		_, fresh := w.ledger["key-a"]
		return errors.Join(retried, rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a", "b"),
			s2Expect(!fresh, "a same-id retry between the commit and the import's completion was admitted as a new send"))
	})
}

func rcStagedAlone(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		sent, err := rcOldSends(ctx, w, "a")
		if err != nil {
			return err
		}
		former, err := w.keep(ctx, rcFormerLane, rolelease.OccurrenceForward, "key-former", "former")
		if err != nil {
			return err
		}
		if err := w.abortedMove(ctx, "a", "former"); err != nil {
			return err
		}
		lost := rolelease.PendingNotice{PublicationID: "pub-old", Digest: recDigest, IDHash: recIDHash, Reason: rolelease.NoticeLost, ReadState: rolelease.ReadUnknown, Nonce: s3Hex(0x51), EvidenceStreamID: s3MailboxStream}
		if _, err := w.storeMarkerOf(ctx, lost); err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		served := errors.Join(w.unleased(), rcOnce(ctx, w, "a", "former"))
		late, lateErr := w.oldSend(ctx, "key-late", "late")
		synctest.Sleep(time.Until(sent[0].StoredAt.Add(rolelease.CopyWindow + time.Hour)))
		if err := errors.Join(served, w.old.Delete(sent[0].Sequence), w.old.Delete(former.Sequence)); err != nil {
			return err
		}
		if err := w.lose(ctx); err != nil {
			return err
		}
		return errors.Join(
			s2Expect(lateErr == nil && late.Sequence > sent[0].Sequence, "after the decision for no lease the old path answers %v", lateErr),
			s2Expect(w.noticeCount("key-a")+w.noticeCount("key-former") == 0, "the senders of an aborted move's copies got %d and %d notices, want none", w.noticeCount("key-a"), w.noticeCount("key-former")))
	})
}

func rcStands(lanes rolelease.RecoveryLanes, event string) bool {
	return slices.ContainsFunc(lanes.Candidates, func(c rolelease.ImportCandidate) bool {
		return c.Evidence.EventID == event && slices.ContainsFunc(c.Evidence.Occurrences, func(o rolelease.ImportedOccurrence) bool { return o.Left == "" })
	})
}

func rcUncertainStage(impl rcImpl) error {
	unproved := func(_ context.Context, w *rcWorld, _ rolelease.MailboxCopy) error {
		w.lossless = time.Time{}
		return nil
	}
	newestLost := func(_ context.Context, w *rcWorld, _ rolelease.MailboxCopy) error {
		w.lossless = time.Now()
		return nil
	}
	var errs []error
	for _, c := range []struct {
		name                 string
		plant                func(ctx context.Context, w *rcWorld, original rolelease.MailboxCopy) error
		twice, ended, stands bool
		early                bool
		want                 int
	}{
		{name: "no recovery record, its original stands", plant: unproved, stands: true},
		{name: "no recovery record, its original gone", plant: unproved, want: 1},
		{name: "the newest part lost, its original stands", plant: newestLost, stands: true},
		{name: "the newest part lost, its original gone", plant: newestLost, want: 1},
		{name: "older than 72 hours", want: 1, plant: func(context.Context, *rcWorld, rolelease.MailboxCopy) error {
			synctest.Sleep(rolelease.CopyWindow + time.Hour)
			return nil
		}},
		{name: "ended by the old path", plant: unproved, ended: true},
		{name: "one of two attempts ended, the other stands", plant: unproved, twice: true, ended: true, stands: true},
		{name: "one of two attempts ended, the other gone", plant: unproved, twice: true, ended: true, want: 1},
		{name: "one of two attempts ended and the other gone before the scan", plant: unproved, twice: true, ended: true, early: true, want: 1},
	} {
		if err := rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			sent, err := rcOldSends(ctx, w, "a")
			if err != nil {
				return err
			}
			last := sent[0]
			if c.twice {
				if last, err = w.keep(ctx, rcFormerLane, rolelease.OccurrenceTakeover, "key-a", "a"); err != nil {
					return err
				}
			}
			if err := w.abortedMove(ctx, "a"); err != nil {
				return err
			}
			synctest.Sleep(time.Minute)
			if err := c.plant(ctx, w, sent[0]); err != nil {
				return err
			}
			if c.early {
				if err := w.halfEnd(ctx, sent[0], last); err != nil {
					return err
				}
			}
			for range 2 {
				if err := w.recover(ctx, true); err != nil {
					return err
				}
				record, err := w.recordAt("key-a")
				if err := errors.Join(err, w.unleased(), s2Expect(record.StageDebt && record.Decision == nil, "the decision for no lease left the uncertain copy's record with debt %t and decision %+v", record.StageDebt, record.Decision)); err != nil {
					return err
				}
			}
			if c.ended && !c.early {
				if err := w.endOld(ctx, sent[0].Sequence); err != nil {
					return err
				}
			}
			if !c.stands && !c.early && (!c.ended || c.twice) {
				if err := w.old.Delete(last.Sequence); err != nil {
					return err
				}
			}
			synctest.Sleep(max(0, time.Until(sent[0].StoredAt.Add(rolelease.CopyWindow))))
			lanes, err := w.scanOld(ctx)
			if err := errors.Join(err, s2Expect(rcStands(lanes, "a") == c.stands, "at the deadline the old lanes hold the original %t, want %t", !c.stands, c.stands)); err != nil {
				return err
			}
			if err := errors.Join(w.lose(ctx), w.lose(ctx)); err != nil {
				return err
			}
			entry, held := w.leases.Peek(w.byPub["key-a"])
			if c.stands {
				if err := errors.Join(
					s2Expect(!held || entry.Deleted, "beside its standing original the stage kept its record"),
					s2Expect(w.noticeCount("key-a") == 0, "beside its standing original the stage told its sender %d times", w.noticeCount("key-a"))); err != nil {
					return err
				}
			} else {
				record, err := w.recordAt("key-a")
				if err != nil {
					return err
				}
				notice, body, _ := w.noticeOf("key-a")
				if err := errors.Join(
					s2Expect(w.noticeCount("key-a") == c.want, "the sender got %d notices, want %d", w.noticeCount("key-a"), c.want),
					s2Expect(c.want == 0 || s2Header(notice, s2ReasonHeader) == string(rolelease.NoticeLost) && body["read_state"] == string(rolelease.ReadUnknown), "the notice is a %q one with read_state %q", s2Header(notice, s2ReasonHeader), body["read_state"]),
					s2Expect(record.State == rolelease.SendEnded && record.Decision != nil && record.Decision.Origin == rolelease.LossRecovery && !record.Decision.Owed, "the uncertain copy's record ends %s with %+v", record.State, record.Decision)); err != nil {
					return err
				}
			}
			if err := errors.Join(w.moved(ctx, recOtherMove), w.recover(ctx, true)); err != nil {
				return err
			}
			if err := w.finish(ctx); err != nil {
				return err
			}
			if c.stands {
				notice, _, _ := w.noticeOf("key-a")
				return s2Expect(w.noticeCount("key-a") == 1 && s2Header(notice, s2ReasonHeader) == string(rolelease.NoticeExpired),
					"after a later recovery took the standing original its sender has %d notices, the first %q, want one expired", w.noticeCount("key-a"), s2Header(notice, s2ReasonHeader))
			}
			return s2Expect(w.noticeCount("key-a") == c.want, "after a later recovery the sender has %d notices, want still %d", w.noticeCount("key-a"), c.want)
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}

func rcDebtUnderLease(impl rcImpl) error {
	var errs []error
	for _, c := range []struct {
		name            string
		plant           func(ctx context.Context, w *rcWorld, original rolelease.MailboxCopy) error
		copies, notices int
	}{
		{name: "its original stands", copies: 1, plant: func(context.Context, *rcWorld, rolelease.MailboxCopy) error { return nil }},
		{name: "the old path ended its original", plant: func(ctx context.Context, w *rcWorld, original rolelease.MailboxCopy) error {
			return w.endOld(ctx, original.Sequence)
		}},
		{name: "its original aged out", notices: 1, plant: func(_ context.Context, w *rcWorld, original rolelease.MailboxCopy) error {
			synctest.Sleep(rolelease.CopyWindow + time.Hour)
			return w.old.Delete(original.Sequence)
		}},
	} {
		if err := rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			sent, err := rcOldSends(ctx, w, "a")
			if err != nil {
				return err
			}
			w.lossless = time.Time{}
			if err := errors.Join(w.abortedMove(ctx, "a"), w.recover(ctx, true), w.unleased()); err != nil {
				return err
			}
			if err := errors.Join(c.plant(ctx, w, sent[0]), w.moved(ctx, recOtherMove), w.recover(ctx, true)); err != nil {
				return err
			}
			copies := w.eventCopies("a")
			n, err := w.deliveries(ctx, "a")
			if err := errors.Join(err, rcCommitted(ctx, w, 1),
				s2Expect(n == c.copies, "the uncertain copy is delivered %d times from %d stored copies, want %d", n, len(copies), c.copies)); err != nil {
				return err
			}
			for _, copy := range copies {
				if w.recordOfCopy(copy) == nil {
					continue
				}
				lease, held := w.lease(), s2Lease(true).Active
				lease.Active.Holder, lease.Active.Side, lease.Active.Pair = held.Holder, held.Side, leasetest.Pair(w.gen, 1)
				w.put(lease)
				if err := w.receive(ctx, s2Msg{key: w.byPub["key-a"], pub: "key-a", project: recProject, seq: copy.Sequence, copy: copy}); err != nil {
					return err
				}
			}
			synctest.Sleep(max(0, time.Until(sent[0].StoredAt.Add(rolelease.CopyWindow+time.Hour))))
			if err := errors.Join(w.lose(ctx), w.finish(ctx)); err != nil {
				return err
			}
			notice, _, _ := w.noticeOf("key-a")
			return s2Expect(w.noticeCount("key-a") == c.notices && (c.notices == 0 || s2Header(notice, s2ReasonHeader) == string(rolelease.NoticeLost)),
				"after the deadline the sender has %d notices, the first %q, want %d lost", w.noticeCount("key-a"), s2Header(notice, s2ReasonHeader), c.notices)
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}

func rcCommitRacesLoss(impl rcImpl) error {
	var errs []error
	for _, c := range []struct{ lossFirst, stands bool }{{false, true}, {false, false}, {true, true}, {true, false}} {
		if err := rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			sent, err := rcOldSends(ctx, w, "a")
			if err != nil {
				return err
			}
			w.lossless = time.Time{}
			if err := errors.Join(w.abortedMove(ctx, "a"), w.recover(ctx, true), w.unleased(), w.moved(ctx, recOtherMove)); err != nil {
				return err
			}
			synctest.Sleep(time.Until(sent[0].StoredAt.Add(rolelease.CopyWindow + time.Minute)))
			var loss *rolelease.Batch
			var raced error
			decideLoss := func() error {
				if !c.stands {
					if err := w.old.Delete(sent[0].Sequence); err != nil {
						return err
					}
				}
				lanes, err := w.scanOld(ctx)
				if err != nil {
					return err
				}
				if rcStands(lanes, "a") != c.stands {
					return fmt.Errorf("the scan of the loss holds the original %t, want %t", !c.stands, c.stands)
				}
				in, err := w.lossInput(ctx, w.entry(w.byPub["key-a"]), lanes)
				if err != nil {
					return err
				}
				loss, err = w.rc.loss(in)
				return err
			}
			w.crash = func(step rolelease.RecoveryStep) bool {
				if step.Action != rolelease.RecoverLease || loss != nil {
					return false
				}
				if raced = decideLoss(); raced == nil && loss == nil {
					raced = errors.New("the staged copy owed no loss at its deadline")
				}
				if raced == nil && c.lossFirst {
					raced = w.apply(ctx, loss)
				}
				return false
			}
			w.after = func(step rolelease.RecoveryStep) error {
				if step.Action == rolelease.RecoverLease && !c.lossFirst {
					w.after = nil
					if err := w.apply(ctx, loss); !errors.Is(err, rolelease.ErrConditionFailed) {
						return fmt.Errorf("the loss after the commit answers %w", errors.Join(err, errors.New("want a failed condition")))
					}
				}
				return raced
			}
			if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
				return err
			}
			n, err := w.deliveries(ctx, "a")
			notice, _, _ := w.noticeOf("key-a")
			want := rolelease.NoticeExpired
			if c.lossFirst && !c.stands {
				want = rolelease.NoticeLost
			}
			return errors.Join(err, rcCommitted(ctx, w, 1),
				s2Expect(n == 0, "the copy that ended is delivered %d times", n),
				s2Expect(w.noticeCount("key-a") == 1 && s2Header(notice, s2ReasonHeader) == string(want), "the sender got %d notices, the first a %s one, want one %s", w.noticeCount("key-a"), s2Header(notice, s2ReasonHeader), want))
		}); err != nil {
			errs = append(errs, fmt.Errorf("loss first %t, its original stands %t: %w", c.lossFirst, c.stands, err))
		}
	}
	return errors.Join(errs...)
}

func rcSurvivorBesideMissing(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		sent, err := rcOldSends(ctx, w, "older", "gone")
		if err != nil {
			return err
		}
		if err := w.abortedMove(ctx, "older", "gone"); err != nil {
			return err
		}
		w.leases.Recreate()
		if err := errors.Join(w.old.Delete(sent[1].Sequence), w.recover(ctx, true)); err != nil {
			return err
		}
		return errors.Join(rcCommitted(ctx, w, 1), rcOnce(ctx, w, "older", "gone"))
	})
}

func rcCopyAlone(impl rcImpl) error {
	var errs []error
	for _, lossy := range []bool{true, false} {
		if err := rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			sent, err := rcOldSends(ctx, w, "a")
			if err != nil {
				return err
			}
			if err := errors.Join(w.abortedMove(ctx, "a"), w.moved(ctx, rcMover), w.old.Delete(sent[0].Sequence), w.recover(ctx, lossy)); err != nil {
				return err
			}
			return errors.Join(rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a"))
		}); err != nil {
			errs = append(errs, fmt.Errorf("a recovery that can lose writes %t: %w", lossy, err))
		}
	}
	return errors.Join(errs...)
}

func rcOverdueCopyAlone(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		sent, err := rcOldSends(ctx, w, "a")
		if err != nil {
			return err
		}
		if err := errors.Join(w.abortedMove(ctx, "a"), w.moved(ctx, rcMover)); err != nil {
			return err
		}
		synctest.Sleep(rolelease.CopyWindow + time.Hour)
		served := -1
		w.onReady = func() error {
			var err error
			served, err = w.deliveries(ctx, "a")
			return err
		}
		if err := errors.Join(w.old.Delete(sent[0].Sequence), w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		notice, _, _ := w.noticeOf("key-a")
		return errors.Join(rcCommitted(ctx, w, 1),
			s2Expect(served == 0, "at readiness the overdue copy is delivered on %d paths, want none", served),
			s2Expect(w.noticeCount("key-a") == 1 && s2Header(notice, s2ReasonHeader) == string(rolelease.NoticeExpired),
				"the overdue copy's sender got %d notices, the first %q, want one expired", w.noticeCount("key-a"), s2Header(notice, s2ReasonHeader)))
	})
}

func rcRestored(ctx context.Context, w *rcWorld, change func() error) error {
	cut := w.leases.Cut()
	w.leases.Recreate()
	if err := change(); err != nil {
		return err
	}
	w.leases.Restore(cut)
	return w.recover(ctx, true)
}

func rcRestoredActive(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if err := rcRestored(ctx, w, func() error {
			_, err := rcOldSends(ctx, w, "a")
			return err
		}); err != nil {
			return err
		}
		first := []error{rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a"),
			s2Expect(w.lease().Active.Holder != nil && w.lease().Active.Holder.Session == s2Holder, "the import changed the restored holder to %+v", w.lease().Active.Holder)}
		committed, retired := -1, -1
		for i, s := range w.steps {
			switch s.Action {
			case rolelease.RecoverMark:
				committed = i
			case rolelease.RecoverRetire, rolelease.RecoverImportCompletion:
				if retired < 0 {
					retired = i
				}
			}
		}
		return errors.Join(append(first, s2Expect(committed >= 0 && committed < retired, "the recovery completed the import at step %d and stored its mark at step %d", retired, committed))...)
	})
}

func rcEarlierRecovery(impl rcImpl) error {
	var errs []error
	for _, sameID := range []bool{false, true} {
		if err := rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			if _, err := rcOldSends(ctx, w, "a"); err != nil {
				return err
			}
			if err := errors.Join(w.moved(ctx, rcMover), w.recover(ctx, true), rcCommitted(ctx, w, 1)); err != nil {
				return err
			}
			if sameID {
				w.obj.Rollback(rolelease.GenerationBody{Generation: w.gen + 1, RecoveryID: w.basis.RecoveryID, State: rolelease.GenerationMoving})
			}
			if err := rcRestored(ctx, w, func() error {
				_, err := w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, "key-b", "b")
				return err
			}); err != nil {
				return err
			}
			return errors.Join(rcCommitted(ctx, w, 2), rcOnce(ctx, w, "a", "b"))
		}); err != nil {
			errs = append(errs, fmt.Errorf("the later recovery has the earlier one's id %t: %w", sameID, err))
		}
	}
	return errors.Join(errs...)
}

func rcNothingToImport(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		return errors.Join(rcCommitted(ctx, w, 0), s2Expect(w.delivers(m), "the restored role no longer delivers its unread copy"),
			s2Expect(len(w.actions(rolelease.RecoverFence)) == 1, "the recovery stored %d fences, want its own", len(w.actions(rolelease.RecoverFence))),
			s2Expect(len(w.actions(rolelease.RecoverCommit)) == 0, "the recovery wrote a pending import with no original"))
	})
}

func (w *rcWorld) openKeep(ctx context.Context, pub string) (string, error) {
	send := rolelease.LegacySend{Send: rcSend(pub, recProject), Mode: rolelease.ModeOrdinary, Kind: rolelease.ActionKeep, Target: s3Target, Holder: recHolder(), MessageID: "legacy-" + pub}
	send.Send.Envelope = []byte(rcOldEnvelope(pub, "event-"+pub))
	w.ids[pub] = rolelease.SendKeyHash(*send.Send.Caller, pub)
	w.byPub[pub] = rolelease.AdmissionKey(w.gen, w.ids[pub])
	_, batch, err := rolelease.AdmitLegacyAction(w.byPub[pub], send, legacyRoute(w.leases, w.gen), nil)
	if err != nil {
		return "", err
	}
	return w.byPub[pub], w.apply(ctx, &batch)
}

func (w *rcWorld) stageDecision(ctx context.Context, action string, decide func(rolelease.SendRecord) rolelease.MoveDecision) error {
	record, read, err := w.record(action)
	if err != nil {
		return err
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return err
	}
	decision := decide(record)
	decision.ActivationID, decision.Digest = rcMover, digest.String()
	lease, err := w.read().Record()
	if err != nil {
		return err
	}
	batch, err := rolelease.StageMoveDecision(rolelease.MoveStage{Lease: lease, ActivationID: rcMover, Action: read}, decision)
	if err != nil {
		return err
	}
	return w.apply(ctx, batch)
}

func rcPriorImport(impl rcImpl) error {
	return rcStagedAction(impl, func(record rolelease.SendRecord) rolelease.MoveDecision {
		return rolelease.MoveDecision{Canonical: record.Action.Mode}
	}, func(action rolelease.SendRecord) error {
		return s2Expect(action.Converted && action.State == rolelease.SendAccepting && action.Answer != nil && action.Answer.Outcome == rolelease.OutcomeStored,
			"the open legacy action is %s, converted %t, with the answer %+v; want a move's canonical conversion", action.State, action.Converted, action.Answer)
	})
}

func rcPartialLists(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		cut := w.leases.Cut()
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.leases.Restore(cut)
		w.blind = func(in *rolelease.RecoveryInput) {
			if !slices.ContainsFunc(w.steps, func(s rolelease.RecoveryStep) bool { return s.Action == rolelease.RecoverStages }) {
				in.Read, in.Copies = false, nil
			}
		}
		if err := w.recover(ctx, true); err != nil {
			return err
		}
		record, err := w.recordAt(m.pub)
		return errors.Join(err, s2Expect(record.State == rolelease.SendStored && record.Decision == nil, "a recovery whose first list held no copy left the unread message %s with %+v", record.State, record.Decision))
	})
}

func rcStagedLoss(impl rcImpl) error {
	return rcStagedAction(impl, func(rolelease.SendRecord) rolelease.MoveDecision {
		return rolelease.MoveDecision{Lost: true}
	}, func(action rolelease.SendRecord) error {
		return s2Expect(!action.Converted && action.Decision != nil && action.Decision.Reason == rolelease.NoticeLost,
			"the open legacy action is %s, converted %t, with the decision %+v; want the loss that the move staged", action.State, action.Converted, action.Decision)
	})
}

func rcStagedAction(impl rcImpl, decide func(rolelease.SendRecord) rolelease.MoveDecision, check func(rolelease.SendRecord) error) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		if _, err := rcOldSends(ctx, w, "a"); err != nil {
			return err
		}
		action, err := w.openKeep(ctx, "pub-open")
		if err != nil {
			return err
		}
		if _, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: rcMover}); err != nil {
			return err
		}
		w.put(rolelease.Lease{Generation: w.gen, Role: recRole, Activating: quiesced(rcMover, rolelease.MoverFirstUse, time.Now().Add(rolelease.ActivationWindow), drainEvidence())})
		putClosedHead(w.leases, w.gen, recRole, rcMover)
		lanes, err := w.scanOld(ctx)
		if err != nil {
			return err
		}
		lease, err := w.read().Record()
		if err != nil {
			return err
		}
		if _, _, _, err := StageImport(ctx, w.leases, w.mailbox, lease, rcMover, lanes.Candidates[0]); err != nil {
			return err
		}
		if err := w.stageDecision(ctx, action, decide); err != nil {
			return err
		}
		if lease, err = w.read().Record(); err != nil {
			return err
		}
		listing, err := w.leases.List(ctx)
		if err != nil {
			return err
		}
		committed, err := rolelease.DecideCommit(rolelease.CommitRequest{
			Lease: lease, ActivationID: rcMover, Mover: rolelease.MoverFirstUse, At: time.Now(), ScanID: lanes.ScanID, Scan: scanOver(drainEvidence()), Claim: rolelease.ClaimSnapshot{Base: drainEvidence().LegacyBase},
			Stages: rolelease.ImportStageRead{Read: true, Listing: listing, Mailbox: rolelease.StreamPosition{StreamID: s3MailboxStream, Sequence: rolelease.MaxCounter}, Copies: w.roleCopies()},
			Drain:  drainRead(w.leases, w.gen, recRole, rcMover, nil),
		})
		if err != nil {
			return err
		}
		if err := w.apply(ctx, &committed.Batch); err != nil {
			return err
		}
		if err := rcRestored(ctx, w, func() error {
			_, err := rcOldSends(ctx, w, "b")
			return err
		}); err != nil {
			return err
		}
		record, err := w.recordAt("pub-open")
		if err != nil {
			return err
		}
		log, err := w.fenceLog(ctx)
		if err != nil {
			return err
		}
		fence, mark := log.Find(rolelease.TurnFence, rcActivation(w.gen)), log.Find(rolelease.TurnCommit, rcMover)
		return errors.Join(rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a", "b"), check(record),
			s2Expect(fence != nil && mark != nil && mark.Sequence > fence.Sequence, "the prior import's own mark is %+v and the recovery's fence %+v, want the mark behind it", mark, fence))
	})
}

func rcJoins(impl rcImpl) error {
	var errs []error
	for _, c := range []struct {
		name   string
		change func(ctx context.Context, w *rcWorld, m s2Msg) error
		copies int
	}{
		{name: "a surviving record and copy", copies: 1, change: func(context.Context, *rcWorld, s2Msg) error { return nil }},
		{name: "a surviving copy alone", copies: 1, change: func(ctx context.Context, w *rcWorld, m s2Msg) error {
			index := rolelease.IndexKey(w.gen, recRole, recProject, m.seq)
			gone := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteAdmissionPurge},
				rolelease.DeleteOp(m.key, w.entry(m.key).Revision), rolelease.DeleteOp(index, w.entry(index).Revision))
			return w.apply(ctx, &gone)
		}},
		{name: "a settled record whose copy was swept", copies: 0, change: func(ctx context.Context, w *rcWorld, m s2Msg) error {
			return errors.Join(w.receive(ctx, m), w.settle(ctx, m.pub), w.mailbox.Delete(m.seq))
		}},
	} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			send := rcSend("key-a", recProject)
			send.Envelope = []byte(rcOldEnvelope("key-a", "a"))
			m, err := w.postSend(ctx, send)
			if err != nil {
				return err
			}
			if _, err := w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, "key-a", "a"); err != nil {
				return err
			}
			if err := errors.Join(c.change(ctx, w, m), w.recover(ctx, true)); err != nil {
				return err
			}
			n, err := w.deliveries(ctx, "a")
			return errors.Join(err, s2Expect(len(w.eventCopies("a")) == c.copies && n == c.copies, "the mailbox holds %d copies and delivers %d, want %d", len(w.eventCopies("a")), n, c.copies))
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
		}
	}
	return errors.Join(errs...)
}

func rcLegacyRecordAlone(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		leased := w.lease()
		unleased := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.DeleteOp(w.key, w.revision()))
		if err := w.apply(ctx, &unleased); err != nil {
			return err
		}
		key, err := w.openKeep(ctx, "pub-kept")
		if err != nil {
			return err
		}
		w.put(leased)
		open, read, err := w.record(key)
		if err != nil {
			return err
		}
		digest, err := rolelease.RecordDigest(open)
		if err != nil {
			return err
		}
		c, err := w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, "pub-kept", "event-pub-kept")
		if err != nil {
			return err
		}
		own := rolelease.EvidenceCopy{Copy: rolelease.StoredCopy{StreamID: c.StreamID, Sequence: c.Sequence, StoredAt: c.StoredAt}, Stamp: digest.String(), SubjectOK: true, DigestOK: true, SameMessage: true}
		stored, err := rolelease.SettleOwnCopy(key, read, own, rolelease.ActionSettlement{WakeID: s3Hex(0x77)})
		if err != nil {
			return err
		}
		if err := errors.Join(w.apply(ctx, stored), w.recover(ctx, true)); err != nil {
			return err
		}
		legacy, err := w.recordAt("pub-kept")
		if err != nil {
			return err
		}
		copies := w.eventCopies("event-pub-kept")
		return errors.Join(rcCommitted(ctx, w, 1), rcOnce(ctx, w, "event-pub-kept"),
			s2Expect(len(copies) == 1 && legacy.Retired != nil && legacy.Retired.Sequence == copies[0].Sequence && legacy.State == rolelease.SendStored,
				"the legacy record is %s and retired to %+v, want its transport retired to the canonical copy", legacy.State, legacy.Retired))
	})
}

func rcCollision(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		earlier, err := w.oldSend(ctx, "shared", "first")
		if err != nil {
			return err
		}
		synctest.Sleep(time.Second)
		if _, err := w.oldSend(ctx, "shared", "second"); err != nil {
			return err
		}
		if err := errors.Join(w.moved(ctx, rcMover), w.recover(ctx, true), rcOnce(ctx, w, "first", "second")); err != nil {
			return err
		}
		held := w.eventCopies("second")[0]
		w.leases.Recreate()
		if err := errors.Join(w.old.Delete(earlier.Sequence), w.recover(ctx, true), rcOnce(ctx, w, "first")); err != nil {
			return err
		}
		n, err := w.deliveries(ctx, "second")
		if err != nil {
			return err
		}
		copies := w.eventCopies("second")
		own := copies[len(copies)-1]
		return errors.Join(
			s2Expect(held.PublicationID != "shared" && own.PublicationID == held.PublicationID, "the later message of one key is stored as %q and then as %q, want one source position", held.PublicationID, own.PublicationID),
			s2Expect(len(copies) == 2 && n == 1 && w.recordOfCopy(held) == nil && w.recordOfCopy(own) != nil,
				"after the loss the mailbox holds %d copies of the later message and delivers %d, with the records %+v and %+v; want the import's own copy delivered and the old one passed over", len(copies), n, w.recordOfCopy(held), w.recordOfCopy(own)))
	})
}

func rcCrashEachWrite(impl rcImpl) error {
	for at := range 80 {
		crashed := false
		if err := rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			if _, err := rcOldSends(ctx, w, "a", "b"); err != nil {
				return err
			}
			if _, err := w.openKeep(ctx, "pub-open"); err != nil {
				return err
			}
			if err := w.moved(ctx, rcMover); err != nil {
				return err
			}
			left := at
			w.crash = func(rolelease.RecoveryStep) bool {
				left--
				return left < 0
			}
			err := w.recover(ctx, true)
			if errors.Is(err, errS3Crash) {
				crashed = true
				synctest.Sleep(2 * rolelease.ActivationWindow)
				if _, late := w.oldSend(ctx, "key-late", "late"); !errors.Is(late, errOldRefused) {
					return fmt.Errorf("between the crash and the next attempt the old path answers %v, want %w", late, errOldRefused)
				}
				err = w.recover(ctx, true)
			}
			w.crash = nil
			if err != nil {
				return err
			}
			action, err := w.recordAt("pub-open")
			return errors.Join(err, rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a", "b"), s2Expect(action.Converted, "the open legacy action is left %s", action.State))
		}); err != nil {
			return fmt.Errorf("a crash before step %d: %w", at, err)
		}
		if !crashed {
			return s2Expect(at > 12, "the recovery took %d steps, want each write of it among them", at)
		}
	}
	return errors.New("the recovery takes over 80 steps")
}

func rcOverdue(impl rcImpl) error {
	var errs []error
	for _, forgotten := range []bool{false, true} {
		if err := rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			sent, err := rcOldSends(ctx, w, "a")
			if err != nil {
				return err
			}
			if err := w.moved(ctx, rcMover); err != nil {
				return err
			}
			synctest.Sleep(rolelease.CopyWindow + time.Hour)
			if forgotten {
				w.crash = func(step rolelease.RecoveryStep) bool { return step.Action == rolelease.RecoverLease }
				if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
					return fmt.Errorf("the recovery before its commit answers %v", err)
				}
				if err := w.old.Delete(sent[0].Sequence); err != nil {
					return err
				}
			}
			if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
				return err
			}
			n, err := w.deliveries(ctx, "a")
			notice, body, _ := w.noticeOf("key-a")
			return errors.Join(err, rcCommitted(ctx, w, 1),
				s2Expect(n == 0 && len(w.eventCopies("a")) == 1, "the overdue original has %d copies and %d deliveries, want its record's copy and none", len(w.eventCopies("a")), n),
				s2Expect(w.noticeCount("key-a") == 1 && s2Header(notice, s2ReasonHeader) == string(rolelease.NoticeExpired) && body["read_state"] == string(rolelease.ReadUnknown),
					"the overdue original's sender got %d notices, the first %q with read_state %q", w.noticeCount("key-a"), s2Header(notice, s2ReasonHeader), body["read_state"]))
		}); err != nil {
			errs = append(errs, fmt.Errorf("old bytes gone after the import %t: %w", forgotten, err))
		}
	}
	return errors.Join(errs...)
}

func rcExclusions(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		sent, err := rcOldSends(ctx, w, "ended", "retried")
		if err != nil {
			return err
		}
		if err := errors.Join(w.endOld(ctx, sent[0].Sequence), w.endOld(ctx, sent[1].Sequence)); err != nil {
			return err
		}
		synctest.Sleep(time.Hour)
		if _, err := w.keep(ctx, rcFormerLane, rolelease.OccurrenceTakeover, "key-retried", "retried"); err != nil {
			return err
		}
		withdrawn, err := w.keep(ctx, rcFormerLane, rolelease.OccurrenceForward, "key-withdrawn", "withdrawn")
		if err != nil {
			return err
		}
		if _, err := nlPublish(ctx, w.old, rolelease.Publish{Subject: rcFormerLane, MsgID: rcWithdrawID(withdrawn.Sequence), Body: []byte("{}")}); err != nil {
			return err
		}
		if err := errors.Join(w.moved(ctx, rcMover), w.recover(ctx, true), rcOnce(ctx, w, "retried")); err != nil {
			return err
		}
		record, err := w.recordAt("key-retried")
		return errors.Join(err,
			s2Expect(len(w.eventCopies("ended")) == 0 && len(w.eventCopies("withdrawn")) == 0, "the recovery stored %d copies of an ended message and %d of a withdrawn one", len(w.eventCopies("ended")), len(w.eventCopies("withdrawn"))),
			s2Expect(record.Anchor != nil && record.Anchor.Sequence == sent[1].Sequence, "the live attempt's deadline is anchored at %+v, want the ended first attempt at %d", record.Anchor, sent[1].Sequence))
	})
}

func rcOldWriters(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		m, err := w.post(ctx, recProject)
		if err != nil {
			return err
		}
		w.leases.Recreate()
		before, err := w.takeTurn(ctx)
		if err != nil {
			return err
		}
		synctest.Sleep(3 * time.Second)
		var fresh, stale error
		w.after = func(step rolelease.RecoveryStep) error {
			if step.Action == rolelease.RecoverLanes {
				w.after = nil
				_, stale = w.writeUnder(ctx, before, "key-stale", "stale")
				_, fresh = w.oldSend(ctx, "key-fresh", "fresh")
			}
			return nil
		}
		recovered := w.recover(ctx, true)
		return errors.Join(recovered, s2Expect(recovered != nil || w.delivers(m), "the rebuilt role does not deliver its retained copy"),
			s2Expect(errors.Is(stale, errOldStale), "after the scan a write under an earlier turn answers %v, want it stale", stale),
			s2Expect(errors.Is(fresh, errOldRefused), "after the scan a new turn answers %v, want it refused", fresh))
	})
}

func rcOldFenceAlone(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		fence, err := w.frame(ctx, rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: rcMover})
		if err != nil {
			return err
		}
		pending, err := rolelease.RoleTurnWrite(classFenceSubject, rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: rcMover}, fence)
		if err != nil {
			return err
		}
		if err := errors.Join(w.recover(ctx, true), w.unleased()); err != nil {
			return err
		}
		_, late := w.old.Publish(ctx, pending)
		_, turn := w.oldSend(ctx, "key-a", "a")
		return errors.Join(
			s2Expect(errors.Is(late, rolelease.ErrConditionFailed), "a mark attempt that waited since before the recovery answers %v, want a failed condition", late),
			s2Expect(turn == nil, "after the decision for no lease the old path answers %v", turn))
	})
}

func rcLostBeforeMark(impl rcImpl) error {
	return rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
		m, err := rcOldSends(ctx, w, "a")
		if err != nil {
			return err
		}
		if err := w.abortedMove(ctx, "a"); err != nil {
			return err
		}
		w.leases.Recreate()
		if err := w.old.Delete(m[0].Sequence); err != nil {
			return err
		}
		var mark *rolelease.Publish
		w.crash = func(step rolelease.RecoveryStep) bool {
			mark = step.Publish
			return step.Action == rolelease.RecoverMark
		}
		if err := w.recover(ctx, true); !errors.Is(err, errS3Crash) {
			return fmt.Errorf("the recovery before its mark answers %v", err)
		}
		w.leases.Recreate()
		if _, err := w.oldSend(ctx, "key-new", "new"); err != nil {
			return fmt.Errorf("after a second loss the old path answers %w", err)
		}
		_, late := w.old.Publish(ctx, *mark)
		advanced(w.obj, w.gen+1)
		recovered := w.recover(ctx, true)
		return errors.Join(recovered,
			s2Expect(errors.Is(late, rolelease.ErrConditionFailed), "the mark of a lease that was lost again answers %v after an old-path turn, want a failed condition", late),
			rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a", "new"))
	})
}

func rcUnreadRefuses(impl rcImpl) error {
	var errs []error
	for name, blind := range map[string]func(in *rolelease.RecoveryInput){
		"the fence subject unread":  func(in *rolelease.RecoveryInput) { in.Fence = rolelease.FenceLog{} },
		"the fence subject cut off": func(in *rolelease.RecoveryInput) { in.Fence.Read = false },
		"the scan cut off":          func(in *rolelease.RecoveryInput) { in.Lanes.Scan.Complete = false },
		"the stages unread":         func(in *rolelease.RecoveryInput) { in.Read = false },
	} {
		if err := rcOldRun(impl, func(ctx context.Context, w *rcWorld) error {
			if _, err := rcOldSends(ctx, w, "a"); err != nil {
				return err
			}
			w.blind = blind
			err := w.recover(ctx, true)
			read, readErr := w.obj.Read(ctx)
			return errors.Join(readErr, s2Expect(err != nil && len(w.actions(rolelease.RecoverReady)) == 0 && read.Body.State == rolelease.GenerationMoving,
				"the recovery answers %v and is %s, want readiness refused", err, read.Body.State))
		}); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func rcRepairsFirst(impl rcImpl) error {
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
		if _, err := rcExpireOnly(ctx, w, m); err != nil {
			return err
		}
		w.mailbox.Restore(cut, s3MailboxStream)
		if _, err := w.keep(ctx, rcKeptLane, rolelease.OccurrenceOriginal, "key-a", "a"); err != nil {
			return err
		}
		if err := errors.Join(w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		return errors.Join(rcCommitted(ctx, w, 1), rcOnce(ctx, w, "a"),
			s2Expect(w.noticeCount(m.pub) == 1 && w.noticeCount("key-a") == 0, "the expired send has %d notices and the imported one %d, want one and none", w.noticeCount(m.pub), w.noticeCount("key-a")))
	})
}

func rcBackupSkew(impl rcImpl) error {
	return rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
		if _, err := w.acceptUnleased(ctx, "a"); err != nil {
			return err
		}
		if err := errors.Join(w.recover(ctx, true), rcOnce(ctx, w, "a")); err != nil {
			return err
		}
		if err := errors.Join(w.mailbox.Lose(w.eventCopies("a")[0].Sequence), w.recover(ctx, true), w.finish(ctx)); err != nil {
			return err
		}
		lanes, err := w.scanOld(ctx)
		if err != nil {
			return err
		}
		told := func(when string) error {
			n, err := w.deliveries(ctx, "a")
			notice, body, _ := w.noticeOf("key-a")
			return errors.Join(err, s2Expect(n == 0 && len(w.eventCopies("a")) == 0, "%s the message of the lost copy has %d deliveries from %d copies, want none", when, n, len(w.eventCopies("a"))),
				s2Expect(w.noticeCount("key-a") == 1 && s2Header(notice, s2ReasonHeader) == string(rolelease.NoticeLost) && body["read_state"] == string(rolelease.ReadUnknown),
					"%s its sender has %d notices, the first %q with read_state %q; want one lost with an unknown one", when, w.noticeCount("key-a"), s2Header(notice, s2ReasonHeader), body["read_state"]))
		}
		if err := errors.Join(s2Expect(rcStands(lanes, "a"), "the original does not stand on its lane"), told("after the recovery")); err != nil {
			return err
		}
		return errors.Join(w.recover(ctx, true), w.finish(ctx), told("after the next recovery"))
	})
}

func rcMarkLast(impl rcImpl) error {
	var errs []error
	for _, lossy := range []bool{false, true} {
		if err := rcRun(impl, s2Lease(true), func(ctx context.Context, w *rcWorld) error {
			if _, err := w.post(ctx, recProject); err != nil {
				return err
			}
			var marks []int
			for range 2 {
				if err := errors.Join(w.recover(ctx, lossy), rcCommitted(ctx, w, 0)); err != nil {
					return err
				}
				log, err := w.fenceLog(ctx)
				if err != nil {
					return err
				}
				last := log.Last().Message
				if _, err := w.takeTurn(ctx); last.Generation == 0 || !errors.Is(err, errOldRefused) {
					return fmt.Errorf("the last message of the fence subject is %+v and a turn answers %w, want a recovery's mark and a refusal", last, errors.Join(err, errors.New("no refusal")))
				}
				marks = append(marks, len(log.Messages))
			}
			return s2Expect(lossy || marks[0] == marks[1], "a recovery over a mark that is last stored %d more messages, want none", marks[1]-marks[0])
		}); err != nil {
			errs = append(errs, fmt.Errorf("a recovery that can lose writes %t: %w", lossy, err))
		}
	}
	return errors.Join(errs...)
}

func rcOldPathRows() []recRow[rcImpl] {
	return []recRow[rcImpl]{
		{"mark-with-no-data-copy", rcMarkAlone},
		{"committed-move-lost-its-lease", rcCommittedMove},
		{"staged-copies-alone", rcStagedAlone},
		{"uncertain-stage-keeps-its-debt", rcUncertainStage},
		{"debt-under-a-rebuilt-lease", rcDebtUnderLease},
		{"commit-and-loss-have-one-winner", rcCommitRacesLoss},
		{"older-original-beside-the-missing-one", rcSurvivorBesideMissing},
		{"copy-whose-original-is-gone", rcCopyAlone},
		{"overdue-copy-whose-original-is-gone", rcOverdueCopyAlone},
		{"restored-active-takes-old-path-mail", rcRestoredActive},
		{"restored-active-with-nothing-to-import", rcNothingToImport},
		{"restored-active-with-a-pending-import", rcPriorImport},
		{"restored-active-with-a-staged-loss", rcStagedLoss},
		{"restored-active-that-an-earlier-recovery-completed", rcEarlierRecovery},
		{"partial-lists", rcPartialLists},
		{"original-with-a-canonical-target", rcJoins},
		{"original-with-a-legacy-record-alone", rcLegacyRecordAlone},
		{"surviving-collision-target", rcCollision},
		{"crash-before-each-step", rcCrashEachWrite},
		{"overdue-original", rcOverdue},
		{"ended-and-withdrawn-occurrences", rcExclusions},
		{"old-writers-after-the-scan", rcOldWriters},
		{"role-with-an-old-fence-alone", rcOldFenceAlone},
		{"lease-lost-before-its-mark", rcLostBeforeMark},
		{"unread-old-path", rcUnreadRefuses},
		{"repairs-before-imports", rcRepairsFirst},
		{"lost-copy-of-a-record-that-a-backup-kept", rcBackupSkew},
		{"commit-mark-last-for-each-leased-role", rcMarkLast},
	}
}

func rcInputWith(change func(in *rolelease.RecoveryInput)) rcImpl {
	return rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Fence.Messages, in.Lanes.Candidates = slices.Clone(in.Fence.Messages), slices.Clone(in.Lanes.Candidates)
			for n, c := range in.Lanes.Candidates {
				in.Lanes.Candidates[n].Evidence.Occurrences = slices.Clone(c.Evidence.Occurrences)
			}
			change(&in)
			return rolelease.DecideRecovery(in)
		}
	})
}

func rcTakeForProof(proves func(c rolelease.MailboxCopy) bool) rcImpl {
	return rcInputWith(func(in *rolelease.RecoveryInput) {
		if slices.ContainsFunc(in.Copies, proves) {
			mark := rolelease.StoredTurn{RoleTurn: rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: recOtherMove}, Sequence: 1, StoredAt: time.Now()}
			in.Fence.Messages = slices.Insert(in.Fence.Messages, 0, mark)
		}
	})
}

func rcPretend(action rolelease.RecoveryAction, kind rolelease.TurnKind, applies func(activation string, in rolelease.RecoveryInput) bool) rcImpl {
	var pretended []rolelease.StoredTurn
	return rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			in.Fence.Messages = slices.Concat(in.Fence.Messages, pretended)
			slices.SortStableFunc(in.Fence.Messages, func(x, y rolelease.StoredTurn) int { return cmp.Compare(x.Sequence, y.Sequence) })
			step, err := rolelease.DecideRecovery(in)
			for range 2 {
				if err != nil || step.Action != action {
					return step, err
				}
				turn, decodeErr := rolelease.DecodeRoleTurn(step.Publish.Body)
				if decodeErr != nil || !applies(turn.ActivationID, in) {
					return step, decodeErr
				}
				frame := rolelease.StoredTurn{RoleTurn: rolelease.RoleTurn{Kind: kind, ActivationID: turn.ActivationID}, Sequence: max(1, in.Fence.Last().Sequence), StoredAt: in.Now}
				pretended = append(pretended, frame)
				in.Fence.Messages = append(in.Fence.Messages, frame)
				step, err = rolelease.DecideRecovery(in)
			}
			return step, err
		}
	})
}

func rcOldPathFaults() []recFault[rcImpl] {
	always := func(string, rolelease.RecoveryInput) bool { return true }
	noFence := func() rcImpl { return rcPretend(rolelease.RecoverFence, rolelease.TurnFence, always) }
	noMark := func() rcImpl { return rcPretend(rolelease.RecoverMark, rolelease.TurnCommit, always) }
	onePriorMark := rcPretend(rolelease.RecoverMark, rolelease.TurnCommit, func(activation string, _ rolelease.RecoveryInput) bool { return activation == rcMover })
	drawnGuard := rcInputWith(func(in *rolelease.RecoveryInput) {
		rcChangeLease(in, func(l *rolelease.Lease) {
			if l.Activating != nil {
				l.Activating.ActivationID = rolelease.NewNonce()
			}
		})
	})
	besideStanding := rcReal().with(func(i *rcImpl) {
		i.loss = func(in rolelease.StageLossInput) (*rolelease.Batch, error) {
			in.Lanes = slices.DeleteFunc(slices.Clone(in.Lanes), func(c rolelease.ImportCandidate) bool {
				return slices.ContainsFunc(c.Evidence.Occurrences, func(o rolelease.ImportedOccurrence) bool { return o.Left == "" })
			})
			return rolelease.DecideStageLoss(in)
		}
	})
	movesAsOwn := rcInputWith(func(in *rolelease.RecoveryInput) {
		rcChangeLease(in, func(l *rolelease.Lease) {
			if l.Active != nil && l.Active.PendingImport != nil {
				l.Active.PendingImport.Recovery = rcRef(*in)
			}
		})
	})
	apart := rcInputWith(func(in *rolelease.RecoveryInput) {
		for n := range in.Lanes.Candidates {
			c := &in.Lanes.Candidates[n]
			again := fmt.Sprintf("-in-%d", in.Basis.Generation)
			c.SenderKey, c.Send.PublicationID, c.Evidence.EventID = c.SenderKey+again, c.SenderKey+again, c.Evidence.EventID+again
			for o := range c.Evidence.Occurrences {
				c.Evidence.Occurrences[o].StoredAt = c.Evidence.Occurrences[o].StoredAt.Add(-time.Duration(in.Basis.Generation))
			}
		}
	})
	dropCandidates := func(drop func(in rolelease.RecoveryInput, c rolelease.ImportCandidate) bool) rcImpl {
		return rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Lanes.Candidates = slices.DeleteFunc(in.Lanes.Candidates, func(c rolelease.ImportCandidate) bool { return drop(*in, c) })
		})
	}
	legacyRecord := func(in rolelease.RecoveryInput, c rolelease.ImportCandidate) bool {
		return slices.ContainsFunc(in.Keys.Entries, func(e rolelease.Entry) bool {
			if e.Deleted || !strings.HasPrefix(e.Key, "adm.") {
				return false
			}
			record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
			return err == nil && record.Send != nil && record.Send.Path == rolelease.PathAction && record.Send.PublicationID == c.SenderKey
		})
	}
	overdue := func(in rolelease.RecoveryInput, c rolelease.ImportCandidate) bool {
		first := slices.MinFunc(c.Evidence.Occurrences, func(x, y rolelease.ImportedOccurrence) int { return cmp.Compare(x.Sequence, y.Sequence) })
		return !in.Now.Before(first.StoredAt.Add(rolelease.CopyWindow))
	}
	unnamed := func(in rolelease.RecoveryInput, c rolelease.ImportCandidate) bool {
		return !slices.ContainsFunc(in.Copies, func(copy rolelease.MailboxCopy) bool {
			_, wrapper, err := rolelease.DecodeStoredRoleCopy(copy.Body)
			return err == nil && wrapper.Anchor != nil && slices.ContainsFunc(c.Evidence.Occurrences, func(o rolelease.ImportedOccurrence) bool {
				return o.Sequence == wrapper.Anchor.Sequence && o.StoredAt.Equal(wrapper.Anchor.StoredAt)
			})
		})
	}
	formerOnly := func(_ rolelease.RecoveryInput, c rolelease.ImportCandidate) bool {
		return !slices.ContainsFunc(c.Evidence.Occurrences, func(o rolelease.ImportedOccurrence) bool { return o.Subject == rcKeptLane })
	}
	commitLeaseAlone := rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action == rolelease.RecoverLease {
			alone := rolelease.NewBatch(step.Write.Bucket, step.Write.Kinds, step.Write.Ops[0])
			step.Write = &alone
		}
		return step, nil
	})
	emptyPending := rcStepWith(func(in rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
		if step.Action != rolelease.RecoverReady || in.Fence.Find(rolelease.TurnCommit, in.Activation) != nil {
			return step, nil
		}
		lease, err := rcInputLease(in)
		if err != nil || lease.Active == nil || lease.Active.PendingImport != nil {
			return step, err
		}
		lease.Active.PendingImport = &rolelease.ImportDescriptor{ActivationID: in.Activation, Boundary: in.Lanes.Boundary, LegacyBase: in.Lanes.LegacyBase, ScanID: in.Lanes.ScanID}
		value, err := rolelease.EncodeLease(lease)
		batch := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteRecoveryGuard}, rolelease.UpdateOp(in.Lease.Key, value, in.Lease.Entry.Revision))
		return rolelease.RecoveryStep{Action: rolelease.RecoverCommit, Write: &batch}, err
	})
	importsFirst := rcReal().with(func(i *rcImpl) {
		i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
			lease, err := rcInputLease(in)
			if err != nil || lease.Active == nil || lease.Active.PendingImport != nil {
				return rolelease.DecideRecovery(in)
			}
			for project, state := range lease.Active.Projects {
				state.Pending, state.Retention = nil, nil
				lease.Active.Projects[project] = state
			}
			bare := in
			if bare.Lease.Entry.Value, err = rolelease.EncodeLease(lease); err != nil {
				return rolelease.RecoveryStep{}, err
			}
			bare.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
				if e.Deleted || !strings.HasPrefix(e.Key, "adm.") {
					return false
				}
				record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
				return err == nil && record.Send != nil && record.Send.State == rolelease.SendStored && record.Send.Copy != nil && !slices.ContainsFunc(in.Copies, func(c rolelease.MailboxCopy) bool {
					return c.Sequence == record.Send.Copy.Sequence && !s2IsMarker(c)
				})
			})
			step, err := rolelease.DecideRecovery(bare)
			if err == nil && slices.Contains([]rolelease.RecoveryAction{rolelease.RecoverImportCopy, rolelease.RecoverImport, rolelease.RecoverCoverage}, step.Action) {
				if step.Write != nil {
					step.Write, err = rcRewrite(step.Write, "lease.", func(string, []byte) ([]byte, error) { return in.Lease.Entry.Value, nil })
				}
				return step, err
			}
			return rolelease.DecideRecovery(in)
		}
	})
	return []recFault[rcImpl]{
		{"take-its-own-import-for-a-moves", "copy-whose-original-is-gone", rcInputWith(func(in *rolelease.RecoveryInput) {
			rcChangeLease(in, func(l *rolelease.Lease) {
				if l.Active != nil && l.Active.PendingImport != nil {
					l.Active.PendingImport.Recovery = nil
				}
			})
		})},
		{"take-a-moves-import-for-its-own", "restored-active-with-a-pending-import", movesAsOwn},
		{"take-a-moves-import-for-its-own", "restored-active-with-a-staged-loss", movesAsOwn},
		{"take-another-recoverys-completion-for-its-own", "restored-active-that-an-earlier-recovery-completed", rcInputWith(func(in *rolelease.RecoveryInput) {
			rcChangeLease(in, func(l *rolelease.Lease) {
				if l.Active != nil && l.Active.Recovered != nil {
					l.Active.Recovered = rcRef(*in)
				}
			})
		})},
		{"compare-the-recovery-id-without-its-generation", "restored-active-that-an-earlier-recovery-completed", rcInputWith(func(in *rolelease.RecoveryInput) {
			rcChangeLease(in, func(l *rolelease.Lease) {
				if l.Active != nil && l.Active.Recovered != nil && l.Active.Recovered.RecoveryID == in.Basis.RecoveryID {
					l.Active.Recovered = rcRef(*in)
				}
			})
		})},
		{"leave-out-a-guarded-roles-imported-copy", "copy-whose-original-is-gone", rcInputWith(func(in *rolelease.RecoveryInput) {
			rcChangeLease(in, func(l *rolelease.Lease) {
				if !in.Basis.Lossy && l.Active != nil {
					l.Active.Recovered = nil
				}
			})
		})},
		{"take-a-stored-copy-only-where-a-record-names-it", "crash-before-each-step", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Copies = slices.Clone(in.Copies)
			for n, c := range in.Copies {
				named := slices.ContainsFunc(in.Keys.Entries, func(e rolelease.Entry) bool {
					record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
					return err == nil && record.Send != nil && record.Send.Copy != nil && record.Send.Copy.Sequence == c.Sequence
				})
				if digest, stored, ok := native.ParseRoleCopyMsgID(c.MsgID); ok && stored != "" && !named {
					in.Copies[n].MsgID, _ = native.RoleCopyMsgID(digest, recOtherMove)
				}
			}
		})},
		{"take-only-data-as-proof-of-a-lease", "mark-with-no-data-copy", rcInputWith(func(in *rolelease.RecoveryInput) {
			for n, m := range in.Fence.Messages {
				if m.Kind == rolelease.TurnCommit && m.ActivationID == rcMover {
					in.Fence.Messages[n].Kind = rolelease.TurnFence
				}
			}
		})},
		{"append-without-a-join", "committed-move-lost-its-lease", apart},
		{"append-without-a-join", "original-with-a-canonical-target", apart},
		{"append-without-a-join", "surviving-collision-target", apart},
		{"take-a-retry-before-completion-as-a-new-send", "committed-move-lost-its-lease", rcReal().with(func(i *rcImpl) {
			i.lookup = func(ctx context.Context, bucket rolelease.Bucket, lease rolelease.RoleRecord, send rolelease.SendIdentity) (rolelease.SendLookup, error) {
				found, err := rolelease.LookUpSend(ctx, bucket, lease, send)
				if err != nil || found.Step != rolelease.LookupImported {
					return found, err
				}
				entry, err := bucket.Get(ctx, found.Key)
				if err != nil {
					return found, err
				}
				record, err := rolelease.DecodeAdmissionRecord(entry.Key, entry.Value)
				if err != nil || record.Send == nil || record.Send.StagedBy == "" {
					return found, err
				}
				return rolelease.SendLookup{Step: rolelease.LookupNew, Key: rolelease.AdmissionKey(lease.Lease.Generation, rolelease.SendKeyHash(rcSending(send.Sender.Caller), send.PublicationID)), Lease: lease}, nil
			}
		})},
		{"read-only-the-present-holders-lane", "staged-copies-alone", dropCandidates(formerOnly)},
		{"take-a-staged-copy-as-proof-of-a-lease", "staged-copies-alone", rcTakeForProof(func(c rolelease.MailboxCopy) bool { return !s2IsMarker(c) })},
		{"take-a-lost-marker-as-proof-of-a-lease", "staged-copies-alone", rcTakeForProof(s2IsMarker)},
		{"tell-the-sender-of-a-known-aborted-copy", "staged-copies-alone", rcInputWith(func(in *rolelease.RecoveryInput) { in.Lanes.LostNothingSince = time.Time{} })},
		{"decide-an-uncertain-stage-by-its-age-alone", "uncertain-stage-keeps-its-debt", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Lanes.LostNothingSince = in.Now.Add(-1000 * time.Hour)
		})},
		{"keep-the-debt-without-its-attempts", "uncertain-stage-keeps-its-debt", rcWithoutOp(func(step rolelease.RecoveryStep, op rolelease.KeyOp) bool {
			info, err := rolelease.ParseKey(op.Key)
			return err == nil && step.Action == rolelease.RecoverStageDebt && info.Kind == rolelease.KindImportGroup
		})},
		{"one-end-is-enough", "uncertain-stage-keeps-its-debt", rcInputWith(rcOneAttempt)},
		{"leave-out-the-groups-of-older-generations", "uncertain-stage-keeps-its-debt", rcInputWith(rcNoOlderGroups)},
		{"tell-the-sender-while-the-original-stands", "uncertain-stage-keeps-its-debt", besideStanding},
		{"tell-the-sender-while-the-original-stands", "commit-and-loss-have-one-winner", besideStanding},
		{"tell-the-sender-over-the-old-paths-end-notice", "uncertain-stage-keeps-its-debt", rcReal().with(func(i *rcImpl) {
			i.loss = func(in rolelease.StageLossInput) (*rolelease.Batch, error) {
				in.Ended, in.Lanes = nil, nil
				return rolelease.DecideStageLoss(in)
			}
		})},
		{"take-a-debt-as-a-committed-import", "debt-under-a-rebuilt-lease", rcReal().with(func(i *rcImpl) {
			i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				if in.Basis.Generation == s3Gen+1 {
					return rolelease.DecideRecovery(in)
				}
				in.Keys.Entries = slices.Clone(in.Keys.Entries)
				for n, e := range in.Keys.Entries {
					if e.Deleted || !strings.HasPrefix(e.Key, "adm.") {
						continue
					}
					record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
					if err != nil || record.Send == nil || !record.Send.StageDebt {
						continue
					}
					record.Send.StageDebt = false
					if in.Keys.Entries[n].Value, err = rolelease.EncodeAdmissionRecord(e.Key, record); err != nil {
						return rolelease.RecoveryStep{}, err
					}
				}
				return rolelease.DecideRecovery(in)
			}
		})},
		{"commit-the-lease-without-its-stages", "commit-and-loss-have-one-winner", commitLeaseAlone},
		{"judge-a-missing-original-by-its-age-alone", "older-original-beside-the-missing-one", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Lanes.Scan.CapturedAt = in.Lanes.Scan.CapturedAt.Add(1000 * time.Hour)
		})},
		{"omit-the-recoverys-own-mark", "older-original-beside-the-missing-one", noMark()},
		{"omit-the-recoverys-own-mark", "restored-active-takes-old-path-mail", noMark()},
		{"hold-an-imported-copy-that-has-no-record", "copy-whose-original-is-gone", rcInputWith(func(in *rolelease.RecoveryInput) {
			lease, err := rcInputLease(*in)
			if err != nil || lease.Active == nil {
				return
			}
			in.Copies = slices.DeleteFunc(slices.Clone(in.Copies), func(c rolelease.MailboxCopy) bool {
				_, wrapper, err := rolelease.DecodeStoredRoleCopy(c.Body)
				return err == nil && wrapper.Anchor != nil
			})
		})},
		{"serve-an-overdue-copy-as-mail", "overdue-copy-whose-original-is-gone", rcInputWith(func(in *rolelease.RecoveryInput) { in.Now = in.Now.Add(-10 * time.Hour) })},
		{"write-a-pending-import-with-nothing-to-import", "restored-active-with-nothing-to-import", emptyPending},
		{"finish-a-prior-import-without-its-mark", "restored-active-with-a-pending-import", onePriorMark},
		{"decide-on-partial-lists", "partial-lists", rcInputWith(func(in *rolelease.RecoveryInput) { in.Read = true })},
		{"decide-an-action-again-over-its-stored-decision", "restored-active-with-a-staged-loss", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool { return strings.HasPrefix(e.Key, "kdec.") })
		})},
		{"leave-an-open-legacy-action-undecided", "restored-active-with-a-pending-import", rcReal().with(func(i *rcImpl) {
			i.decide = func(in rolelease.RecoveryInput) (rolelease.RecoveryStep, error) {
				in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
					if e.Deleted || !strings.HasPrefix(e.Key, "adm.") {
						return false
					}
					record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
					return err == nil && record.Send != nil && record.Send.Path == rolelease.PathAction && record.Send.State == rolelease.SendAccepting && !record.Send.Converted
				})
				return rolelease.DecideRecovery(in)
			}
		})},
		{"join-an-original-to-its-legacy-record", "original-with-a-legacy-record-alone", dropCandidates(legacyRecord)},
		{"draw-an-activation-on-every-decision", "crash-before-each-step", drawnGuard},
		{"draw-an-activation-on-every-decision", "restored-active-takes-old-path-mail", rcInputWith(func(in *rolelease.RecoveryInput) { in.Activation = rolelease.NewNonce() })},
		{"leave-out-an-original-that-no-import-names", "lease-lost-before-its-mark", dropCandidates(unnamed)},
		{"leave-out-an-overdue-original", "overdue-original", dropCandidates(overdue)},
		{"complete-an-overdue-import-as-mail", "overdue-original", rcInputWith(func(in *rolelease.RecoveryInput) { in.Now = in.Now.Add(-10 * time.Hour) })},
		{"import-an-ended-or-withdrawn-occurrence", "ended-and-withdrawn-occurrences", rcInputWith(func(in *rolelease.RecoveryInput) {
			for _, c := range in.Lanes.Candidates {
				for n := range c.Evidence.Occurrences {
					c.Evidence.Occurrences[n].Left = ""
				}
			}
		})},
		{"anchor-a-deadline-at-the-live-occurrence", "ended-and-withdrawn-occurrences", rcInputWith(func(in *rolelease.RecoveryInput) {
			for n, c := range in.Lanes.Candidates {
				kept := slices.DeleteFunc(slices.Clone(c.Evidence.Occurrences), func(o rolelease.ImportedOccurrence) bool { return o.Left != "" })
				if len(kept) > 0 {
					in.Lanes.Candidates[n].Evidence.Occurrences = kept
				}
			}
		})},
		{"admit-a-turn-under-the-guard", "old-writers-after-the-scan", rcReal().with(func(i *rcImpl) {
			i.turn = func(read rolelease.FenceRead, lease rolelease.LeaseRead, now time.Time) rolelease.TurnDecision {
				if held, err := lease.Record(); err == nil && held.State == rolelease.RecordGuarded {
					lease = rolelease.LeaseRead{Key: lease.Key, Absent: true}
				}
				return rolelease.DecideTurn(read, lease, now)
			}
		})},
		{"scan-with-no-fence-of-its-own", "old-writers-after-the-scan", noFence()},
		{"scan-with-no-fence-of-its-own", "role-with-an-old-fence-alone", noFence()},
		{"take-the-roles-from-the-bucket-and-the-mailbox-alone", "role-with-an-old-fence-alone", rcReal().with(func(i *rcImpl) { i.census = rcStoredRoles })},
		{"write-the-mark-with-no-condition", "lease-lost-before-its-mark", rcStepWith(func(_ rolelease.RecoveryInput, step rolelease.RecoveryStep) (rolelease.RecoveryStep, error) {
			if step.Action == rolelease.RecoverMark {
				p := *step.Publish
				p.ExpectLastSubjectSequence = nil
				step.Publish = &p
			}
			return step, nil
		})},
		{"take-an-unread-old-path-as-empty", "unread-old-path", rcInputWith(func(in *rolelease.RecoveryInput) {
			in.Read, in.Fence.Read, in.Lanes.Scan.Complete = true, true, in.Lanes.ScanID != ""
		})},
		{"import-before-the-roles-own-repairs", "repairs-before-imports", importsFirst},
		{"drop-the-record-in-silence", "lost-copy-of-a-record-that-a-backup-kept", rcInputWith(func(in *rolelease.RecoveryInput) {
			listed := len(in.Keys.Entries)
			in.Keys.Entries = slices.DeleteFunc(slices.Clone(in.Keys.Entries), func(e rolelease.Entry) bool {
				record, err := rolelease.DecodeAdmissionRecord(e.Key, e.Value)
				return !e.Deleted && err == nil && record.Send != nil && record.Send.Anchor != nil && record.Send.Copy != nil &&
					!slices.ContainsFunc(in.Copies, func(c rolelease.MailboxCopy) bool { return c.Sequence == record.Send.Copy.Sequence })
			})
			if len(in.Keys.Entries) < listed {
				in.Lanes.Candidates = nil
			}
		})},
		{"leave-the-fence-last", "commit-mark-last-for-each-leased-role", noMark()},
	}
}
