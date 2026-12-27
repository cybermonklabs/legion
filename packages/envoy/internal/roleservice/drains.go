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

var errPendingStartUnread = errors.New("roleservice: the pending pass has no start read")

type pendingAdmissionStart struct {
	key    string
	record rolelease.SendRecord
	err    error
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
	start.err = err
	return start
}

func unreadPendingStart(_ context.Context, key string) pendingAdmissionStart {
	return pendingAdmissionStart{key: key, err: errPendingStartUnread}
}

func pendingNoticeStart(slot rolelease.PendingSlot, start pendingAdmissionStart, record rolelease.SendRecord, readErr error) rolelease.NoticeStart {
	begun := rolelease.NoticeStartOf(slot, start.record, start.err)
	current := rolelease.NoticeStartOf(slot, record, readErr)
	if begun.Gone && !current.Gone {
		return rolelease.NoticeStart{Unaddressed: current.Unaddressed}
	}
	begun.Gone, begun.Unaddressed = current.Gone, current.Unaddressed
	return begun
}

func (e *Engine) drainPendingSlot(ctx context.Context, started generation.Result, role, project string, startOf func(context.Context, string) pendingAdmissionStart) (bool, error) {
	gen := started.Copy.Body.Generation
	read, err := e.leaseRead(ctx, gen, role)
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
	key, err := slot.AdmissionKey(gen)
	if err != nil {
		return false, err
	}
	if err := e.drainPending(ctx, started, role, project, startOf(ctx, key)); err != nil {
		return false, err
	}
	after, err := e.leaseRead(ctx, gen, role)
	if err != nil {
		return false, err
	}
	return after.Entry.Revision != read.Entry.Revision, nil
}

func (e *Engine) drainPending(ctx context.Context, started generation.Result, role, project string, start pendingAdmissionStart) error {
	ctx, cancel := e.operation(ctx, 30*time.Second)
	defer cancel()
	ctx = e.retrying(ctx, retryWork{id: "pending:" + start.key, run: func(ctx context.Context) error {
		return e.drainPending(ctx, started, role, project, start)
	}}, false)
	key := start.key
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
		var record rolelease.SendRecord
		var readErr error
		if found {
			record, readErr = admission(entry)
		} else {
			entry.Key, entry.Deleted = key, true
			readErr = rolelease.ErrNotFound
		}
		read, err := e.leaseRead(ctx, info.Generation, role)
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
		state := held.Lease.Active.Projects[project]
		if state.Pending == nil {
			if installed != nil || !found {
				return nil
			}
			if readErr != nil {
				return readErr
			}
			if err := e.settlePending(ctx, started, key, entry, record, held.Lease); errors.Is(err, rolelease.ErrConditionFailed) || errors.Is(err, rolelease.ErrAnswerLost) {
				continue
			} else {
				return err
			}
		}
		slot := *state.Pending
		if installed != nil && !samePendingMessage(*installed, slot) {
			return nil
		}
		named, err := slot.AdmissionKey(info.Generation)
		if err != nil {
			return err
		}
		if named != key {
			return nil
		}
		present := rolelease.NoticeStartOf(slot, record, readErr)
		if readErr != nil && !present.Gone {
			return readErr
		}
		if !present.Gone && record.PublicationID != pendingPublicationID(slot) {
			return fmt.Errorf("%w: pending decision names another publication", rolelease.ErrCopyUnverified)
		}
		if installed == nil {
			installed = &slot
		}
		notice := pendingNoticeStart(slot, start, record, readErr)
		decided := rolelease.DecidedRecord{Key: key, Read: entry}
		var evidence *rolelease.MailboxCopy
		if !present.Gone {
			evidence, err = e.pendingEvidence(ctx, key, record)
			if err != nil {
				return err
			}
		}
		var batch *rolelease.Batch
		if slot.Refusal != nil {
			in := rolelease.DeadLetterInput{Role: role, Project: project, Refusal: *slot.Refusal}
			routingOK := false
			if !present.Gone {
				destination := ""
				var destErr error
				if !record.Unaddressed() {
					destination, destErr = pendingNoticeSubject(record)
				}
				if destErr == nil {
					in.Routing, routingOK = record.SenderRouting(destination)
				}
			}
			var subject string
			subject, err = pendingDeadLetterSubject(role, project)
			if err != nil {
				return err
			}
			var dead *rolelease.MailboxCopy
			var last uint64
			dead, last, err = pendingFind(ctx, e.cfg.Notifications, subject, func(c rolelease.MailboxCopy) (bool, error) {
				stored, err := rolelease.FindDeadLetter(in, []rolelease.MailboxCopy{c})
				return stored != nil, err
			})
			if err != nil {
				return err
			}
			if dead == nil && !present.Gone && !routingOK {
				return fmt.Errorf("%w: original sender routing is unavailable for the refusal's dead letter", ErrUnavailable)
			}
			progress := rolelease.RefusalProgress{DeadLetter: dead, DeadLetterRead: true, Start: notice}
			step := rolelease.NextRefusalStep(state, progress)
			if step == rolelease.RefusalHold || step == rolelease.RefusalPublishNotice {
				noticeSubject := ""
				if !present.Gone {
					noticeSubject, _ = pendingNoticeSubject(record)
				} else if dead != nil {
					letter, err := native.DecodeDeadLetter(dead.Body)
					if err != nil {
						return err
					}
					switch letter.SenderRouting.Kind {
					case native.DeadLetterUnknownKind:
					case string(rolelease.CallerDispatch), string(rolelease.CallerDaemon):
						noticeSubject = letter.SenderRouting.Subject
					default:
						noticeSubject, _ = bus.KeptSessionSubject(project, letter.SenderRouting.SessionID)
					}
				}
				if noticeSubject != "" {
					progress.Notice, err = e.pendingNoticeEvidence(ctx, noticeSubject, slot, present)
					if err != nil {
						return err
					}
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
				batch, err = rolelease.MoveRefusedPosition(read, project, *slot.Refusal, progress, decided)
			case rolelease.RefusalClear:
				batch, err = rolelease.ClearRefusal(read, project, *slot.Refusal, progress, decided)
			case rolelease.RefusalHold:
				return nil
			case rolelease.RefusalPublishNotice:
				if present.Gone {
					return fmt.Errorf("%w: the refused send is gone and its dead letter does not name the original message", ErrUnavailable)
				}
				progress.Notice, batch, err = e.pendingSenderNotice(ctx, started, read, record, slot, present, decided)
				if err == nil && batch == nil && progress.Notice != nil {
					batch, err = rolelease.ClearRefusal(read, project, *slot.Refusal, progress, decided)
				}
			default:
				return nil
			}
		} else {
			var publish rolelease.Publish
			var marker *rolelease.MailboxCopy
			if verifiedMarker != nil {
				publish, err = rolelease.GapMarker(role, project, *slot.Notice)
				marker = verifiedMarker
			} else {
				publish, marker, err = e.pendingMarker(ctx, role, project, *slot.Notice, evidence, present)
			}
			if marker != nil && err == nil {
				verifiedMarker = marker
			}
			if err != nil {
				return err
			}
			progress := rolelease.NoticeProgress{Marker: marker, Start: notice}
			step := rolelease.NextNoticeStep(&slot, progress)
			if step == rolelease.NoticeHold || step == rolelease.NoticePublish {
				if !present.Gone {
					subject, subjectErr := pendingNoticeSubject(record)
					if subjectErr == nil {
						progress.Notice, err = e.pendingNoticeEvidence(ctx, subject, slot, present)
						if err != nil {
							return err
						}
					}
				}
			}
			switch rolelease.NextNoticeStep(&slot, progress) {
			case rolelease.NoticeStoreMarker:
				if err := e.right(ctx, started, max(entry.Revision, held.Revision)); err != nil {
					return err
				}
				verifiedMarker, err = e.pendingPublish(ctx, e.cfg.Mailbox, publish, present)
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
				batch, err = rolelease.ClearPendingNotice(read, project, *slot.Notice, progress, decided)
			case rolelease.NoticePublish:
				if present.Gone {
					return fmt.Errorf("%w: the pending send is gone and its notice has no original message", ErrUnavailable)
				}
				progress.Notice, batch, err = e.pendingSenderNotice(ctx, started, read, record, slot, present, decided)
				if err == nil && batch == nil && progress.Notice != nil {
					batch, err = rolelease.ClearPendingNotice(read, project, *slot.Notice, progress, decided)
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
	return record.Copy != nil && (record.Path == rolelease.PathCanonical || record.Converted)
}

func pendingPublicationID(slot rolelease.PendingSlot) string {
	if slot.Refusal != nil {
		return slot.Refusal.PublicationID
	}
	if slot.Notice != nil {
		return slot.Notice.PublicationID
	}
	return ""
}

func pendingHeader(headers native.Headers, name string) string {
	for _, field := range headers {
		if field.Name == name {
			return field.Value
		}
	}
	return ""
}

func (e *Engine) pendingEvidence(ctx context.Context, key string, record rolelease.SendRecord) (*rolelease.MailboxCopy, error) {
	if record.Copy == nil {
		return nil, nil
	}
	index, err := rolelease.IndexWrite(key, record, *record.Copy)
	if err != nil {
		return nil, err
	}
	entry, found, err := e.get(ctx, index.Ops[0].Key)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, rolelease.ErrIndexMissing
	}
	owner, err := rolelease.DecodeIndexEntry(entry.Key, entry.Value)
	if err != nil || owner.Admission != key {
		return nil, fmt.Errorf("%w: pending copy's index names another admission", rolelease.ErrCopyUnverified)
	}
	copy, err := e.cfg.Mailbox.Get(ctx, record.Copy.Sequence)
	if errors.Is(err, rolelease.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	subject, err := mailboxSubject(record)
	if err != nil {
		return nil, err
	}
	digest, err := rolelease.RecordDigest(record)
	if err != nil {
		return nil, err
	}
	if copy.Sequence != record.Copy.Sequence || !copy.StoredAt.Equal(record.Copy.StoredAt) || copy.Subject != subject || pendingHeader(copy.Headers, native.HeaderMailboxStreamID) != record.Copy.StreamID || pendingHeader(copy.Headers, native.HeaderPublicationDigest) != digest.String() {
		return nil, fmt.Errorf("%w: pending admission's exact sequence is another copy", rolelease.ErrCopyUnverified)
	}
	if pendingHeader(copy.Headers, native.HeaderMarker) != "" {
		return &copy, nil
	}
	envelope, wrapper, err := rolelease.DecodeStoredRoleCopy(copy.Body)
	if err != nil {
		return nil, err
	}
	if wrapper.PublicationID != record.PublicationID || copy.PublicationID != record.PublicationID || wrapper.Role != record.Role || wrapper.Project != record.Project || wrapper.SenderKind != record.SenderKind || wrapper.Route != record.Route || !pendingEqual(wrapper.Caller, record.Caller) || !pendingEqual(wrapper.Anchor, record.Anchor) || copy.MsgID != "role-copy:"+digest.String() || pendingHeader(copy.Headers, native.HeaderOriginSubject) != record.OriginSubject || native.StatedSender(envelope) != record.StatedSender {
		return nil, fmt.Errorf("%w: pending admission's wrapper names another message", rolelease.ErrCopyUnverified)
	}
	return &copy, nil
}

func pendingEqual[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func pendingDeadLetterSubject(role, project string) (string, error) {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		return "", err
	}
	return native.RoleDeadLetterSubject(project, claim.Role)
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

// pendingMarker finds the stored marker of notice. start tells it from the marker of an earlier send
// under the same id, so it is a read of the send's record now: a receipt's help has no start read.
func (e *Engine) pendingMarker(ctx context.Context, role, project string, notice rolelease.PendingNotice, stored *rolelease.MailboxCopy, start rolelease.NoticeStart) (rolelease.Publish, *rolelease.MailboxCopy, error) {
	publish, err := rolelease.GapMarker(role, project, notice)
	if err != nil {
		return rolelease.Publish{}, nil, err
	}
	if stored != nil {
		matched, err := pendingMarkerMatches(publish, *stored, start)
		if err != nil {
			return rolelease.Publish{}, nil, err
		}
		if matched {
			return publish, stored, nil
		}
	}
	marker, _, err := pendingFind(ctx, e.cfg.Mailbox, publish.Subject, func(c rolelease.MailboxCopy) (bool, error) {
		return pendingMarkerMatches(publish, c, start)
	})
	return publish, marker, err
}

func (e *Engine) pendingPublish(ctx context.Context, mailbox Mailbox, publish rolelease.Publish, start rolelease.NoticeStart) (*rolelease.MailboxCopy, error) {
	store := bus.Stream
	if publish.Kind == rolelease.WriteExpiryMarker || publish.Kind == rolelease.WriteLossMarker {
		store = native.MailboxStream
		existing, _, err := pendingFind(ctx, mailbox, publish.Subject, func(copy rolelease.MailboxCopy) (bool, error) {
			return pendingMarkerMatches(publish, copy, start)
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
	if !rolelease.StoredAs(publish, stored, start) {
		return nil, rolelease.ErrCopyUnverified
	}
	if store == native.MailboxStream {
		if matched, err := pendingMarkerMatches(publish, stored, start); err != nil {
			return nil, err
		} else if !matched {
			return nil, rolelease.ErrCopyUnverified
		}
	}
	return &stored, nil
}

func pendingMarkerMatches(template rolelease.Publish, stored rolelease.MailboxCopy, start rolelease.NoticeStart) (bool, error) {
	if !rolelease.StoredAs(template, stored, start) {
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

func (e *Engine) pendingNoticeEvidence(ctx context.Context, subject string, slot rolelease.PendingSlot, start rolelease.NoticeStart) (*rolelease.MailboxCopy, error) {
	probe, err := rolelease.SenderNotice(slot, subject, nil, nil)
	if err != nil {
		return nil, err
	}
	stored, _, err := pendingFind(ctx, e.cfg.Notifications, subject, func(c rolelease.MailboxCopy) (bool, error) {
		return rolelease.StoredAs(probe, c, start), nil
	})
	return stored, err
}

func (e *Engine) pendingSenderNotice(ctx context.Context, started generation.Result, read rolelease.LeaseRead, record rolelease.SendRecord, slot rolelease.PendingSlot, start rolelease.NoticeStart, decided rolelease.DecidedRecord) (*rolelease.MailboxCopy, *rolelease.Batch, error) {
	publish, err := e.buildPendingNotice(record, slot)
	if err != nil {
		return nil, nil, err
	}
	if err := e.right(ctx, started, max(read.Entry.Revision, read.Entry.UpTo)); err != nil {
		return nil, nil, err
	}
	stored, err := e.pendingPublish(ctx, e.cfg.Notifications, publish, start)
	if !errors.Is(err, rolelease.ErrCopyUnverified) {
		return stored, nil, err
	}
	nonce := ""
	if slot.Refusal != nil {
		nonce = slot.Refusal.Nonce
	} else {
		nonce = slot.Notice.Nonce
	}
	batch, _, err := rolelease.ReplacePendingNonce(read, record.Project, nonce, decided)
	return nil, batch, err
}

func pendingNoticeSubject(record rolelease.SendRecord) (string, error) {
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
	routing, ok := record.SenderRouting("")
	if !ok || routing.SessionID == "" {
		return "", fmt.Errorf("%w: original sender routing is unavailable", ErrUnavailable)
	}
	subject, err := bus.KeptSessionSubject(record.Project, routing.SessionID)
	if err != nil {
		return "", fmt.Errorf("%w: original sender routing is unavailable: %w", ErrUnavailable, err)
	}
	return subject, nil
}

func noticeKeptAt(record rolelease.SendRecord) (time.Time, error) {
	if record.Anchor != nil {
		return record.Anchor.StoredAt, nil
	}
	if original := record.OriginalCopy(); original != nil {
		return original.StoredAt, nil
	}
	return time.Time{}, fmt.Errorf("%w: the pending notice's original storage time is unknown", ErrUnavailable)
}

func (e *Engine) buildPendingNotice(record rolelease.SendRecord, slot rolelease.PendingSlot) (rolelease.Publish, error) {
	source, err := record.NoticeInputs()
	if err != nil {
		return rolelease.Publish{}, unavailableError(err)
	}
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
	dropped := e.cfg.Clock.Now()
	subject, err := pendingNoticeSubject(record)
	if err != nil {
		return rolelease.Publish{}, err
	}
	var body []byte
	switch record.SenderKind {
	case rolelease.CallerDispatch:
		kept, keptErr := noticeKeptAt(record)
		original := record.OriginalCopy()
		if keptErr != nil {
			return rolelease.Publish{}, keptErr
		}
		if original == nil {
			return rolelease.Publish{}, fmt.Errorf("%w: the pending Dispatch notice has no stored sequence", ErrUnavailable)
		}
		body, err = json.Marshal(bus.KeptCopyExpiry{EventID: source.EventID, SourceEventID: source.SourceEventID, Role: record.Role, Attempt: 1,
			DedupeKey: source.DedupeKey, Sequence: original.Sequence, KeptAt: kept.UnixMilli(), DroppedAt: dropped.UnixMilli(), FinalReason: reason, ReadState: readState})
	case rolelease.CallerDaemon:
		if record.Notice == nil {
			return rolelease.Publish{}, fmt.Errorf("%w: original daemon notice fields are unavailable", ErrUnavailable)
		}
		body, err = json.Marshal(listenerwire.RoleLaneException{OriginalTopic: record.Notice.Topic, EventID: source.EventID, Reason: reason, ReadState: readState,
			RecipientSession: holder, PayloadSummary: record.Notice.Summary, Payload: record.Notice.Payload, DedupeKey: record.Notice.DedupeKey, Source: source.Source, SourceSession: source.SourceSession})
	default:
		kept, keptErr := noticeKeptAt(record)
		if keptErr != nil {
			return rolelease.Publish{}, keptErr
		}
		routing, _ := record.SenderRouting(subject)
		var original *contracts.EnvelopeOriginalCopy
		if at := rolelease.NoticeOriginal(slot, &record); at != nil {
			original = &contracts.EnvelopeOriginalCopy{StreamID: at.StreamID, Sequence: int64(at.Sequence)}
		}
		letter, renderErr := rolenotice.ServiceDeadLetter(rolenotice.Notice{Role: record.Role, Copy: contracts.Envelope{EventID: source.EventID, SourceSession: routing.SessionID},
			Naming: &source.Naming, Key: source.DedupeKey, KeptAt: &kept, DroppedAt: dropped, OriginalCopy: original,
			Drop: rolenotice.Drop{Reason: rolenotice.Reason(reason), Holder: holder, ReadState: readState}}, rolelease.NoticeMsgID(record.PublicationID, nonce))
		if renderErr != nil {
			return rolelease.Publish{}, renderErr
		}
		body, err = json.Marshal(letter)
	}
	if err != nil {
		return rolelease.Publish{}, err
	}
	return rolelease.SenderNotice(slot, subject, nil, body)
}

func (e *Engine) settlePending(ctx context.Context, started generation.Result, key string, entry rolelease.Entry, record rolelease.SendRecord, lease rolelease.Lease) error {
	if record.State != rolelease.SendStored || record.WakePending || !pendingRoleMailCopy(record) {
		return nil
	}
	stored, err := e.pendingEvidence(ctx, key, record)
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
