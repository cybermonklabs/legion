package roleservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type pendingAdmissionStart struct {
	key    string
	record rolelease.SendRecord
	notice rolelease.NoticeStart
}

func (e *Engine) pendingStart(ctx context.Context, key string) pendingAdmissionStart {
	start := pendingAdmissionStart{key: key}
	entry, found, err := e.get(ctx, key)
	if err == nil && !found {
		err = rolelease.ErrNotFound
	}
	if err == nil {
		start.record, err = admission(entry)
	}
	start.notice = rolelease.NoticeStartOf(start.record, err)
	return start
}

func (e *Engine) drainPendingSlot(ctx context.Context, started generation.Result, role, project string) (bool, error) {
	read, err := e.leaseRead(ctx, started.Copy.Body.Generation, role)
	if err != nil {
		return false, err
	}
	held, err := read.Record()
	if err != nil || held.Authority() == nil {
		return false, err
	}
	slot := held.Lease.Active.Projects[project].Pending
	if slot == nil {
		return false, nil
	}
	var seq uint64
	switch {
	case slot.Refusal != nil:
		seq = slot.Refusal.Sequence
		if slot.Refusal.Evidence.Sequence > 0 {
			seq = slot.Refusal.Evidence.Sequence
		}
	case slot.Notice != nil:
		seq = slot.Notice.Sequence
	}
	if seq == 0 {
		return false, nil
	}
	key, indexedProject, err := e.indexedRecord(ctx, started.Copy.Body.Generation, role, seq, max(read.Entry.Revision, read.Entry.UpTo))
	if err != nil || key == "" || indexedProject != project {
		return false, err
	}
	if err := e.drainPending(ctx, started, key, pendingAdmissionStart{key: key}); err != nil {
		return false, err
	}
	after, err := e.leaseRead(ctx, started.Copy.Body.Generation, role)
	if err != nil {
		return false, err
	}
	return after.Entry.Revision != read.Entry.Revision, nil
}

func (e *Engine) drainPending(ctx context.Context, started generation.Result, key string, start pendingAdmissionStart) error {
	ctx, cancel := e.operation(ctx, 30*time.Second)
	defer cancel()
	ctx = e.retrying(ctx, retryWork{id: "pending:" + key, run: func(ctx context.Context) error {
		return e.drainPending(ctx, started, key, start)
	}}, false)
	if start.key != key {
		return fmt.Errorf("%w: pending start belongs to another admission", ErrUnavailable)
	}
	info, err := rolelease.ParseKey(key)
	if err != nil {
		return err
	}
	if info.Kind != rolelease.KindAdmission || info.Generation != started.Copy.Body.Generation {
		return fmt.Errorf("%w: pending admission is outside the serving generation", ErrUnavailable)
	}
	var installed *rolelease.PendingSlot
	var verifiedMarker *rolelease.MailboxCopy
	for {
		current, err := e.serving(ctx)
		if err != nil {
			return err
		}
		if current.Copy.Token != started.Copy.Token {
			return ErrUnavailable
		}
		entry, found, err := e.get(ctx, key)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: pending admission is missing", ErrUnavailable)
		}
		record, err := admission(entry)
		if err != nil {
			return err
		}
		if start.notice.Read && (start.record.PublicationID != record.PublicationID || start.record.Role != record.Role || start.record.Project != record.Project) {
			return fmt.Errorf("%w: pending start names another message", ErrUnavailable)
		}
		read, err := e.leaseRead(ctx, info.Generation, record.Role)
		if err != nil {
			return err
		}
		held, err := read.Record()
		if err != nil {
			return err
		}
		if held.Authority() == nil {
			return fmt.Errorf("%w: pending drain requires an Active lease", ErrUnavailable)
		}
		state := held.Lease.Active.Projects[record.Project]
		if state.Pending == nil {
			if installed != nil {
				return nil
			}
			if err := e.settlePending(ctx, started, key, entry, record, held.Lease); errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrAnswerLost) {
				continue
			} else {
				return err
			}
		}
		if installed != nil && !samePendingMessage(*installed, *state.Pending) {
			return nil
		}
		matched, err := pendingNamesRecord(*state.Pending, record)
		if err != nil {
			return err
		}
		if !matched {
			return nil
		}
		if installed == nil {
			slot := *state.Pending
			installed = &slot
		}
		stored, original, err := e.pendingEvidence(ctx, key, record)
		if err != nil {
			return err
		}
		digest, err := rolelease.RecordDigest(record)
		if err != nil {
			return err
		}
		decided := rolelease.DecidedRecord{Key: key, Read: entry, Stored: stored}
		var batch *rolelease.Batch
		slot := *state.Pending
		if slot.Refusal != nil {
			var in rolelease.DeadLetterInput
			in, err = pendingDeadLetter(record, original, *slot.Refusal)
			if err != nil {
				return err
			}
			var probe rolelease.Publish
			probe, err = rolelease.RefusalDeadLetter(in, 0)
			if err != nil {
				return err
			}
			var dead *rolelease.MailboxCopy
			var last uint64
			dead, last, err = pendingFind(ctx, e.cfg.Notifications, probe.Subject, func(c rolelease.MailboxCopy) (bool, error) {
				found, err := rolelease.FindDeadLetter(in, []rolelease.MailboxCopy{c})
				return found != nil, err
			})
			if err != nil {
				return err
			}
			progress := rolelease.RefusalProgress{DeadLetter: dead, Start: start.notice}
			step := rolelease.NextRefusalStep(state, progress)
			if step == rolelease.RefusalHold || step == rolelease.RefusalPublishNotice {
				progress.Notice, err = e.pendingNoticeEvidence(ctx, record, original, slot, digest)
				if err != nil {
					return err
				}
			}
			switch rolelease.NextRefusalStep(state, progress) {
			case rolelease.RefusalStoreDeadLetter:
				publish, err := rolelease.RefusalDeadLetter(in, last)
				if err != nil {
					return err
				}
				if err := e.right(ctx, started, max(entry.Revision, held.Revision)); err != nil {
					return err
				}
				ack, err := e.publish(ctx, e.cfg.Notifications, bus.Stream, publish)
				if errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrAnswerLost) {
					continue
				}
				if err != nil {
					return err
				}
				copy, err := e.cfg.Notifications.Get(ctx, ack.Sequence)
				if err != nil {
					return err
				}
				verified, err := rolelease.FindDeadLetter(in, []rolelease.MailboxCopy{copy})
				if err != nil || verified == nil || copy.Sequence != ack.Sequence || copy.StreamID != ack.StreamID {
					return fmt.Errorf("%w: dead-letter acknowledgement is not the refused copy", rolelease.ErrCopyUnverified)
				}
				continue
			case rolelease.RefusalMovePosition:
				batch, err = rolelease.MoveRefusedPosition(read, record.Project, *slot.Refusal, dead)
			case rolelease.RefusalClear:
				batch, err = rolelease.ClearRefusal(read, record.Project, *slot.Refusal, progress, decided)
			case rolelease.RefusalHold:
				return nil
			case rolelease.RefusalPublishNotice:
				progress.Notice, batch, err = e.pendingSenderNotice(ctx, started, read, record, original, slot, digest)
				if err == nil && batch == nil && progress.Notice != nil {
					batch, err = rolelease.ClearRefusal(read, record.Project, *slot.Refusal, progress, decided)
				}
			default:
				return nil
			}
		} else {
			var publish rolelease.Publish
			var marker *rolelease.MailboxCopy
			if verifiedMarker != nil {
				publish, err = rolelease.GapMarker(record.Role, record.Project, *slot.Notice, digest)
				marker = verifiedMarker
			} else {
				publish, marker, err = e.pendingMarker(ctx, record, slot, digest, stored)
			}
			if marker != nil && err == nil {
				verifiedMarker = marker
			}
			if err != nil {
				return err
			}
			progress := rolelease.NoticeProgress{Marker: marker, Start: start.notice}
			step := rolelease.NextNoticeStep(&slot, progress)
			if step == rolelease.NoticeHold || step == rolelease.NoticePublish {
				progress.Notice, err = e.pendingNoticeEvidence(ctx, record, original, slot, digest)
				if err != nil {
					return err
				}
			}
			switch rolelease.NextNoticeStep(&slot, progress) {
			case rolelease.NoticeStoreMarker:
				if err := e.right(ctx, started, max(entry.Revision, held.Revision)); err != nil {
					return err
				}
				verifiedMarker, err = e.pendingPublish(ctx, e.cfg.Mailbox, publish)
				if errors.Is(err, rolelease.ErrAnswerLost) || errors.Is(err, rolelease.ErrConditionFailed) {
					continue
				}
				if err != nil {
					return err
				}
				continue
			case rolelease.NoticeHold:
				return nil
			case rolelease.NoticeClear:
				batch, err = rolelease.ClearPendingNotice(read, record.Project, *slot.Notice, progress, decided)
			case rolelease.NoticePublish:
				progress.Notice, batch, err = e.pendingSenderNotice(ctx, started, read, record, original, slot, digest)
				if err == nil && batch == nil && progress.Notice != nil {
					batch, err = rolelease.ClearPendingNotice(read, record.Project, *slot.Notice, progress, decided)
				}
			default:
				return nil
			}
		}
		if errors.Is(err, rolelease.ErrAnswerLost) || errors.Is(err, rolelease.ErrConditionFailed) {
			continue
		}
		if err != nil {
			return err
		}
		if batch == nil {
			return nil
		}
		if err := e.apply(ctx, started, *batch); errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrAnswerLost) {
			continue
		} else if err != nil {
			return err
		}
	}
}

func samePendingMessage(a, b rolelease.PendingSlot) bool {
	if a.Refusal != nil && b.Refusal != nil {
		left, right := *a.Refusal, *b.Refusal
		left.Nonce, right.Nonce = "", ""
		return left == right
	}
	if a.Notice != nil && b.Notice != nil {
		left, right := *a.Notice, *b.Notice
		left.Nonce, right.Nonce = "", ""
		return left == right
	}
	return false
}

func pendingRoleMailCopy(record rolelease.SendRecord) bool {
	return record.Copy != nil && (record.Path == rolelease.PathCanonical || record.Converted())
}

func pendingNamesRecord(slot rolelease.PendingSlot, record rolelease.SendRecord) (bool, error) {
	if slot.Refusal != nil {
		if !pendingRoleMailCopy(record) {
			return false, nil
		}
		f := slot.Refusal
		same := record.Copy.StreamID == f.StreamID && record.Copy.Sequence == f.Sequence ||
			f.Evidence.Sequence > 0 && record.Copy.StreamID == f.Evidence.StreamID && record.Copy.Sequence == f.Evidence.Sequence
		if !same {
			return false, nil
		}
		if record.PublicationID != f.PublicationID {
			return false, fmt.Errorf("%w: pending refusal at %d names another publication", rolelease.ErrCopyUnverified, record.Copy.Sequence)
		}
		return true, nil
	}
	if slot.Notice != nil {
		n := slot.Notice
		if n.Sequence == 0 {
			return record.Copy == nil && record.State != rolelease.SendRefused && record.PublicationID == n.PublicationID, nil
		}
		if !pendingRoleMailCopy(record) || record.Copy.Sequence != n.Sequence {
			return false, nil
		}
		if record.PublicationID != n.PublicationID {
			if record.Copy.StreamID == n.EvidenceStreamID {
				return false, fmt.Errorf("%w: pending notice at %d names another publication", rolelease.ErrCopyUnverified, record.Copy.Sequence)
			}
			return false, nil
		}
		return true, nil
	}
	return false, nil
}

func pendingHeader(headers native.Headers, name string) string {
	for _, field := range headers {
		if field.Name == name {
			return field.Value
		}
	}
	return ""
}

func (e *Engine) pendingEvidence(ctx context.Context, key string, record rolelease.SendRecord) (*rolelease.MailboxCopy, *contracts.Envelope, error) {
	if record.Copy == nil {
		item, err := pendingOriginal(record)
		return nil, item, err
	}
	index, err := rolelease.IndexWrite(key, record, *record.Copy)
	if err != nil {
		return nil, nil, err
	}
	entry, found, err := e.get(ctx, index.Ops[0].Key)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, nil, rolelease.ErrIndexMissing
	}
	owner, err := rolelease.DecodeIndexEntry(entry.Key, entry.Value)
	if err != nil || owner.Admission != key {
		return nil, nil, fmt.Errorf("%w: pending copy's index names another admission", rolelease.ErrCopyUnverified)
	}
	copy, err := e.cfg.Mailbox.Get(ctx, record.Copy.Sequence)
	if errors.Is(err, rolelease.ErrNotFound) {
		item, err := pendingOriginal(record)
		return nil, item, err
	}
	if err != nil {
		return nil, nil, err
	}
	subject, err := mailboxSubject(record)
	if err != nil {
		return nil, nil, err
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return nil, nil, err
	}
	if copy.Sequence != record.Copy.Sequence || !copy.StoredAt.Equal(record.Copy.StoredAt) || copy.Subject != subject || pendingHeader(copy.Headers, native.HeaderMailboxStreamID) != record.Copy.StreamID || pendingHeader(copy.Headers, native.HeaderPublicationDigest) != digest.String() {
		return nil, nil, fmt.Errorf("%w: pending admission's exact sequence is another copy", rolelease.ErrCopyUnverified)
	}
	if pendingHeader(copy.Headers, native.HeaderMarker) != "" {
		item, err := pendingOriginal(record)
		return &copy, item, err
	}
	envelope, wrapper, err := rolelease.DecodeStoredRoleCopy(copy.Body)
	if err != nil {
		return nil, nil, err
	}
	if wrapper.PublicationID != record.PublicationID || copy.PublicationID != record.PublicationID || wrapper.Role != record.Role || wrapper.Project != record.Project || wrapper.SenderKind != record.SenderKind || wrapper.Route != record.Route || !pendingEqual(wrapper.Caller, record.Caller) || !pendingEqual(wrapper.Anchor, record.Anchor) || copy.MsgID != "role-copy:"+digest.String() || pendingHeader(copy.Headers, native.HeaderOriginSubject) != record.OriginSubject || native.StatedSender(envelope) != record.StatedSender {
		return nil, nil, fmt.Errorf("%w: pending admission's wrapper names another message", rolelease.ErrCopyUnverified)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(envelope, &item); err != nil {
		return nil, nil, err
	}
	return &copy, &item, nil
}

func pendingOriginal(record rolelease.SendRecord) (*contracts.Envelope, error) {
	message := record.Message
	if record.Action != nil {
		message = record.Action.Envelope
	}
	if message == "" {
		return nil, nil
	}
	var item contracts.Envelope
	if err := json.Unmarshal([]byte(message), &item); err != nil {
		return nil, err
	}
	return &item, nil
}

func pendingEqual[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func pendingDeadLetter(record rolelease.SendRecord, original *contracts.Envelope, refusal rolelease.PendingRefusal) (rolelease.DeadLetterInput, error) {
	session := ""
	if record.Caller != nil && record.Caller.Kind == rolelease.CallerSession {
		session = record.Caller.Session
	} else if original != nil {
		session = original.SourceSession
	}
	if session == "" {
		return rolelease.DeadLetterInput{}, fmt.Errorf("%w: original sender routing is unavailable for the refusal's dead letter", ErrUnavailable)
	}
	return rolelease.DeadLetterInput{Role: record.Role, Project: record.Project, Refusal: refusal, Routing: native.DeadLetterSenderRouting{SessionID: session, Subject: record.OriginSubject}}, nil
}

func pendingFind(ctx context.Context, mailbox Mailbox, subject string, matches func(rolelease.MailboxCopy) (bool, error)) (*rolelease.MailboxCopy, uint64, error) {
	tail, err := mailbox.Last(ctx, subject)
	if errors.Is(err, rolelease.ErrNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if tail.Subject != subject || tail.Sequence == 0 {
		return nil, 0, rolelease.ErrCopyUnverified
	}
	if matched, err := matches(tail); err != nil {
		return nil, 0, err
	} else if matched {
		return &tail, tail.Sequence, nil
	}
	var after uint64
	for after < tail.Sequence {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		page, err := mailbox.Copies(ctx, subject, after, 64)
		if err != nil {
			return nil, 0, err
		}
		for _, copy := range page {
			if copy.Subject != subject || copy.Sequence <= after {
				return nil, 0, rolelease.ErrCopyUnverified
			}
			after = copy.Sequence
			if matched, err := matches(copy); err != nil {
				return nil, 0, err
			} else if matched {
				return &copy, tail.Sequence, nil
			}
		}
		if after >= tail.Sequence {
			return nil, tail.Sequence, nil
		}
		if len(page) == 0 {
			return nil, 0, rolelease.ErrUnreadableSubject
		}
	}
	return nil, tail.Sequence, nil
}

func (e *Engine) pendingMarker(ctx context.Context, record rolelease.SendRecord, slot rolelease.PendingSlot, digest native.PublicationDigest, stored *rolelease.MailboxCopy) (rolelease.Publish, *rolelease.MailboxCopy, error) {
	publish, err := rolelease.GapMarker(record.Role, record.Project, *slot.Notice, digest)
	if err != nil {
		return rolelease.Publish{}, nil, err
	}
	if stored != nil {
		matched, err := pendingMarkerMatches(publish, *stored)
		if err != nil {
			return rolelease.Publish{}, nil, err
		}
		if matched {
			return publish, stored, nil
		}
	}
	marker, _, err := pendingFind(ctx, e.cfg.Mailbox, publish.Subject, func(c rolelease.MailboxCopy) (bool, error) {
		return pendingMarkerMatches(publish, c)
	})
	return publish, marker, err
}

func (e *Engine) pendingPublish(ctx context.Context, mailbox Mailbox, publish rolelease.Publish) (*rolelease.MailboxCopy, error) {
	store := bus.Stream
	if publish.Kind == rolelease.WriteExpiryMarker || publish.Kind == rolelease.WriteLossMarker {
		store = native.MailboxStream
		existing, _, err := pendingFind(ctx, mailbox, publish.Subject, func(copy rolelease.MailboxCopy) (bool, error) {
			return pendingMarkerMatches(publish, copy)
		})
		if err != nil || existing != nil {
			return existing, err
		}
		last, err := mailbox.Last(ctx, publish.Subject)
		if err != nil && !errors.Is(err, rolelease.ErrNotFound) {
			return nil, err
		}
		publish, err = rolelease.BindRoleGapPredecessor(publish, last.Sequence)
		if err != nil {
			return nil, err
		}
	}
	ack, err := e.publish(ctx, mailbox, store, publish)
	if err != nil {
		return nil, err
	}
	stored, err := mailbox.Get(ctx, ack.Sequence)
	if err != nil {
		return nil, err
	}
	if ack.Sequence == 0 || stored.Sequence != ack.Sequence || stored.StreamID != ack.StreamID {
		return nil, fmt.Errorf("%w: publication acknowledgement names another stream coordinate", ErrUnavailable)
	}
	if !rolelease.StoredAs(publish, stored) {
		return nil, rolelease.ErrCopyUnverified
	}
	if store == native.MailboxStream {
		if matched, err := pendingMarkerMatches(publish, stored); err != nil {
			return nil, err
		} else if !matched {
			return nil, rolelease.ErrCopyUnverified
		}
	}
	return &stored, nil
}

func pendingMarkerMatches(template rolelease.Publish, stored rolelease.MailboxCopy) (bool, error) {
	if !rolelease.StoredAs(template, stored) {
		return false, nil
	}
	if !pendingMarkerBody(stored.Body) || stored.Sequence == 0 || pendingHeader(stored.Headers, native.HeaderMarker) != native.MarkerGap {
		return false, rolelease.ErrCopyUnverified
	}
	if stored.StreamID != pendingHeader(template.Headers, native.HeaderMailboxStreamID) ||
		!native.ValidStreamID(pendingHeader(stored.Headers, native.HeaderMailboxStreamID)) ||
		pendingHeader(template.Headers, native.HeaderNatsTTL) != pendingHeader(stored.Headers, native.HeaderNatsTTL) {
		return false, rolelease.ErrCopyUnverified
	}
	gap, covered := pendingHeader(stored.Headers, native.HeaderGapKind), pendingHeader(stored.Headers, native.HeaderGapSeq)
	recovered := gap == native.GapKindLost && covered == "" &&
		pendingHeader(template.Headers, native.HeaderGapSeq) == strconv.FormatUint(stored.Sequence, 10)
	if !recovered && (gap != pendingHeader(template.Headers, native.HeaderGapKind) || covered != pendingHeader(template.Headers, native.HeaderGapSeq)) {
		return false, rolelease.ErrCopyUnverified
	}
	predecessor := pendingHeader(stored.Headers, native.HeaderRolePredecessor)
	expected := pendingHeader(stored.Headers, native.HeaderNatsExpectedLastSubjectSequence)
	n, err := strconv.ParseUint(predecessor, 10, 64)
	if err != nil || n > native.JSONSequenceMax || n >= stored.Sequence || predecessor != strconv.FormatUint(n, 10) || predecessor != expected {
		return false, rolelease.ErrCopyUnverified
	}
	for _, name := range []string{native.HeaderRolePredecessor, native.HeaderNatsExpectedLastSubjectSequence} {
		count := 0
		for _, field := range stored.Headers {
			if field.Name == name {
				count++
			}
		}
		if count != 1 {
			return false, rolelease.ErrCopyUnverified
		}
	}
	return true, nil
}

func pendingMarkerBody(body []byte) bool {
	var decoded struct {
		Nonce string `json:"nonce"`
	}
	if json.Unmarshal(body, &decoded) != nil || len(decoded.Nonce) != 32 {
		return false
	}
	for _, c := range decoded.Nonce {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	canonical, err := json.Marshal(decoded)
	return err == nil && bytes.Equal(canonical, body)
}

func (e *Engine) pendingNoticeEvidence(ctx context.Context, record rolelease.SendRecord, original *contracts.Envelope, slot rolelease.PendingSlot, digest native.PublicationDigest) (*rolelease.MailboxCopy, error) {
	subject, err := pendingNoticeSubject(record, original)
	if err != nil {
		return nil, nil
	}
	probe, err := rolelease.SenderNotice(slot, subject, native.Headers{{Name: native.HeaderPublicationDigest, Value: digest.String()}}, nil)
	if err != nil {
		return nil, err
	}
	stored, _, err := pendingFind(ctx, e.cfg.Notifications, subject, func(c rolelease.MailboxCopy) (bool, error) {
		return rolelease.StoredAs(probe, c), nil
	})
	return stored, err
}

func (e *Engine) pendingSenderNotice(ctx context.Context, started generation.Result, read rolelease.LeaseRead, record rolelease.SendRecord, original *contracts.Envelope, slot rolelease.PendingSlot, digest native.PublicationDigest) (*rolelease.MailboxCopy, *rolelease.Batch, error) {
	publish, err := e.buildPendingNotice(record, original, slot, digest)
	if err != nil {
		return nil, nil, err
	}
	if err := e.right(ctx, started, max(read.Entry.Revision, read.Entry.UpTo)); err != nil {
		return nil, nil, err
	}
	stored, err := e.pendingPublish(ctx, e.cfg.Notifications, publish)
	if !errors.Is(err, rolelease.ErrCopyUnverified) {
		return stored, nil, err
	}
	nonce := ""
	if slot.Refusal != nil {
		nonce = slot.Refusal.Nonce
	} else {
		nonce = slot.Notice.Nonce
	}
	batch, _, err := rolelease.ReplacePendingNonce(read, record.Project, nonce)
	return nil, batch, err
}

func pendingNoticeSubject(record rolelease.SendRecord, original *contracts.Envelope) (string, error) {
	claim, err := contracts.RoleClaimOf(record.Role)
	if err != nil {
		return "", err
	}
	switch record.SenderKind {
	case rolelease.CallerDispatch:
		return bus.KeptExpiredSubject(record.Role), nil
	case rolelease.CallerDaemon:
		return bus.KeptDaemonSubject(record.Project, claim.Role), nil
	}
	session := ""
	if record.Caller != nil && record.Caller.Kind == rolelease.CallerSession {
		session = record.Caller.Session
	} else if original != nil {
		session = original.SourceSession
	}
	subject, err := bus.KeptSessionSubject(record.Project, session)
	if err != nil {
		return "", fmt.Errorf("%w: original sender routing is unavailable: %w", ErrUnavailable, err)
	}
	return subject, nil
}

func (e *Engine) buildPendingNotice(record rolelease.SendRecord, original *contracts.Envelope, slot rolelease.PendingSlot, digest native.PublicationDigest) (rolelease.Publish, error) {
	if original == nil {
		return rolelease.Publish{}, fmt.Errorf("%w: original envelope is unavailable for pending sender notice", ErrUnavailable)
	}
	item := *original
	reason, nonce, holder := "", "", ""
	var readState *string
	if slot.Refusal != nil {
		reason, nonce, holder = "recipient_refused", slot.Refusal.Nonce, slot.Refusal.Holder
	} else {
		reason, nonce = string(slot.Notice.Reason), slot.Notice.Nonce
		if slot.Notice.ReadState != rolelease.ReadUnread {
			value := string(slot.Notice.ReadState)
			readState = &value
		}
	}
	kept := record.CreatedAt
	var sequence uint64
	if record.Copy != nil {
		kept, sequence = record.Copy.StoredAt, record.Copy.Sequence
	}
	if record.Anchor != nil {
		kept = record.Anchor.StoredAt
	}
	dropped := e.cfg.Clock.Now()
	subject, err := pendingNoticeSubject(record, original)
	if err != nil {
		return rolelease.Publish{}, err
	}
	var body []byte
	switch record.SenderKind {
	case rolelease.CallerDispatch:
		body, err = json.Marshal(bus.KeptCopyExpiry{EventID: item.EventID, SourceEventID: item.SourceEventID, Role: record.Role, Attempt: 1,
			DedupeKey: item.DedupeKey, Sequence: sequence, KeptAt: kept.UnixMilli(), DroppedAt: dropped.UnixMilli(), FinalReason: reason, ReadState: readState})
	case rolelease.CallerDaemon:
		if record.Notice == nil {
			return rolelease.Publish{}, fmt.Errorf("%w: original daemon notice fields are unavailable", ErrUnavailable)
		}
		body, err = json.Marshal(listenerwire.RoleLaneException{OriginalTopic: record.Notice.Topic, EventID: item.EventID, Reason: reason, ReadState: readState,
			RecipientSession: holder, PayloadSummary: record.Notice.Summary, Payload: record.Notice.Payload, DedupeKey: record.Notice.DedupeKey, Source: item.Source, SourceSession: item.SourceSession})
	default:
		if record.Caller != nil && record.Caller.Kind == rolelease.CallerSession {
			item.SourceSession = record.Caller.Session
		}
		letter := rolenotice.ServiceDeadLetter(rolenotice.Notice{Role: record.Role, Copy: item, Key: item.DedupeKey, KeptAt: kept, DroppedAt: dropped,
			Drop: rolenotice.Drop{Reason: rolenotice.Reason(reason), Holder: holder, ReadState: readState}}, rolelease.NoticeMsgID(record.PublicationID, nonce))
		body, err = json.Marshal(letter)
	}
	if err != nil {
		return rolelease.Publish{}, err
	}
	return rolelease.SenderNotice(slot, subject, native.Headers{{Name: native.HeaderPublicationDigest, Value: digest.String()}}, body)
}

func (e *Engine) settlePending(ctx context.Context, started generation.Result, key string, entry rolelease.Entry, record rolelease.SendRecord, lease rolelease.Lease) error {
	if record.State != rolelease.SendStored || record.WakePending || !pendingRoleMailCopy(record) {
		return nil
	}
	stored, _, err := e.pendingEvidence(ctx, key, record)
	if err != nil {
		return err
	}
	_, batch, err := rolelease.SettleSendRecord(key, entry, lease, stored)
	if errors.Is(err, rolelease.ErrRecordState) {
		return nil
	}
	if err != nil {
		return err
	}
	return e.apply(ctx, started, batch)
}
