package rolelease

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Copy is the import's canonical copy of record's message: its wrapper carries the anchor and no
// verified sending caller. Its message id names activationID, the activation that stores it, so the
// stream's duplicate window keeps out neither a later activation's copy nor a repeat of this one's.
// Unlike a send's own copy it has no stop time, since an original past its deadline is imported too
// and only then ends. The driver reads the stored copy back before Batch binds it.
func (d ImportDecision) Copy(record SendRecord, activationID, mailboxStreamID string, predecessor uint64) (Publish, error) {
	if !isNonce(activationID) {
		return Publish{}, fmt.Errorf("%w: an imported copy's id names no activation in %q", ErrInvalidRequest, activationID)
	}
	if record.Decision != nil || record.State == SendEnded {
		return Publish{}, fmt.Errorf("%w: a decided send is not imported", ErrRecordState)
	}
	anchor := d.Anchor
	record.State, record.Copy, record.Original, record.MarkerOnly = SendAccepting, nil, nil, false
	record.Caller, record.Anchor, record.OriginSubject = nil, &anchor, d.OriginSubject
	record.StagedBy, record.StageDebt = "", false
	p, err := roleCopy(record, activationID, mailboxStreamID, predecessor)
	if err != nil {
		return Publish{}, err
	}
	p.StopAt = time.Time{}
	return p, nil
}

func (d ImportDecision) bindStored(record SendRecord, copies []MailboxCopy) (ImportDecision, error) {
	copy := importCopyAt(copies, d.Group.Target)
	if copy == nil {
		return ImportDecision{}, fmt.Errorf("%w: the mailbox holds no copy at %d", ErrCopyUnverified, d.Group.Target.Sequence)
	}
	envelope, wrapper, err := DecodeStoredRoleCopy(copy.Body)
	if err != nil {
		return ImportDecision{}, err
	}
	if wrapper.Role != d.Group.Role || wrapper.Project != record.Project || wrapper.PublicationID != record.PublicationID || native.StatedSender(envelope) != record.StatedSender || wrapper.Anchor == nil {
		return ImportDecision{}, fmt.Errorf("%w: the copy at %d is no imported copy of %q", ErrCopyUnverified, copy.Sequence, record.PublicationID)
	}
	origin := headerValue(copy.Headers, native.HeaderOriginSubject)
	digest, err := native.ComputePublicationDigest(record.StatedSender, native.MsgIDPublicationID(record.PublicationID), origin)
	if err != nil {
		return ImportDecision{}, err
	}
	if !copy.isRoleCopy(digest, true) {
		return ImportDecision{}, fmt.Errorf("%w: the copy at %d has another id or digest", ErrCopyUnverified, copy.Sequence)
	}
	d.OriginSubject = origin
	if wrapper.Anchor.StoredAt.Before(d.Anchor.StoredAt) {
		d.Anchor = *wrapper.Anchor
		d.Group.Deadline = d.Anchor.StoredAt.Add(CopyWindow)
	}
	d.Anchor.Fence = wrapper.Anchor.Fence
	return d, nil
}

func (d ImportDecision) bindJoined(record SendRecord) (ImportDecision, error) {
	original := record.OriginalCopy()
	if !(record.Copy != nil && record.Copy.same(d.Group.Target)) && !(original != nil && original.same(d.Group.Target)) {
		return ImportDecision{}, fmt.Errorf("%w: the joined record names no copy at %d", ErrWrongTarget, d.Group.Target.Sequence)
	}
	if a := record.Anchor; a != nil && a.StoredAt.Before(d.Anchor.StoredAt) {
		d.Anchor = *a
		d.Group.Deadline = a.StoredAt.Add(CopyWindow)
	}
	if record.Answer != nil && record.Answer.Outcome != OutcomeRefused {
		d.Group.Outcome.Answer = *record.Answer
	}
	return d, nil
}
