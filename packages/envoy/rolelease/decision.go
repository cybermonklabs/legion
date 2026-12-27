package rolelease

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// NoticeSource is what a send's notice prints of the original message, from the send at admission
// or, for a record that a recovery rebuilt, from the stored copy, never from a retry: the
// envelope's event id, source event id, source, stated source session and dedupe key, and the
// naming that says which message it was. It holds no payload.
type NoticeSource struct {
	EventID       string
	SourceEventID string
	Source        string
	SourceSession string
	DedupeKey     string
	Naming        contracts.NoticeNaming
}

func noticeSourceOf(envelope []byte) (NoticeSource, error) {
	var item contracts.Envelope
	if err := json.Unmarshal(envelope, &item); err != nil {
		return NoticeSource{}, fmt.Errorf("%w: the message is no envelope: %w", ErrInvalidRequest, err)
	}
	return NoticeSource{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Source: item.Source, SourceSession: item.SourceSession,
		DedupeKey: item.DedupeKey, Naming: contracts.NoticeNamingOf(item),
	}, nil
}

// SendDecision is the decision that ended a send's wait without a handled receipt, as its notice,
// marker and dead letter name it: the reason of its sender notice, the 128-bit nonce of the
// notice's id (NoticeMsgID), the frozen read state of an expiry or a loss, and a refusal's facts.
// Evidence is the lost marker that told the recipient of a loss, once one is known; the marker of
// an expiry or a refusal is the record's Copy where a recovery moved it there. Owed says that the
// decision still owes one of those writes or its record's settlement, so every pass takes the
// message as decided and finishes it through the project's pending slot (DecideOwed). Every write
// that makes a stored copy's decision owed also writes the role's Active lease, so a decision about a
// copy, or a compaction, that is conditioned on the lease's revision loses to it. A clear of the slot
// writes the decision with Owed unset. Origin is a loss's alone, and every loss names it.
type SendDecision struct {
	Reason    NoticeReason
	Origin    LossOrigin
	Nonce     string
	ReadState ReadState
	Refusal   *RefusalFacts
	Evidence  *StoredCopy
	Owed      bool
}

// LossOrigin is what decided a loss.
type LossOrigin string

// The origins of a loss. The old-record rule ends a send that stored no copy, and its retry is
// answered lost at once. A recovery ends a send whose stored copy is gone, and its retry is answered
// lost only once the loss's notice is stored (AnswerSendRetry), or at once where nobody can be told
// (Unaddressed).
const (
	LossOldRecord LossOrigin = "old_record"
	LossRecovery  LossOrigin = "recovery"
)

func (r *SendRecord) endLost(origin LossOrigin) {
	r.State, r.Answer = SendEnded, &SelectedAnswer{Outcome: OutcomeRefused, Reason: ReasonLost}
	r.Decision = &SendDecision{Reason: NoticeLost, Origin: origin, Nonce: newNonce(), ReadState: ReadUnknown, Owed: true}
}

// NoticeRefused is the committed sender reason of a recipient refusal.
const NoticeRefused NoticeReason = "recipient_refused"

// RefusalFacts are the recipient's reason, and the holder session and pair that refused the copy.
// Holder and Pair are zero where a recovery found the refusal and no surviving write names its
// holder, and Reason can be empty there.
type RefusalFacts struct {
	Reason string
	Holder string
	Pair   Pair
}

// OriginalCopy returns the send's own copy as it was first stored, not the marker that a recovery
// moved Copy to, or nil for a send that stored none and for one whose own copy no record names.
func (r SendRecord) OriginalCopy() *StoredCopy {
	if r.Original != nil || r.MarkerOnly {
		return r.Original
	}
	return r.Copy
}

// NoticeInputs returns what the send's notice prints of its message: the record's retained Source,
// or the same from the message or the legacy action's envelope that the record still holds.
func (r SendRecord) NoticeInputs() (NoticeSource, error) {
	switch {
	case r.Source != nil:
		return *r.Source, nil
	case r.Message != "":
		return noticeSourceOf([]byte(r.Message))
	case r.Action != nil:
		return noticeSourceOf([]byte(r.Action.Envelope))
	}
	return NoticeSource{}, fmt.Errorf("%w: the record keeps neither its message nor what its notice prints", ErrRecordState)
}

// Unaddressed reports whether nobody can be told how the send ends. That holds for exactly two kinds
// of copy: an imported one that states neither a sender nor a source session, and an operator's that
// names no source session. A session caller, Dispatch and a daemon always have somewhere to send
// their notice, whatever session the message names, and a record whose message cannot be read shows
// nothing, so neither is Unaddressed.
func (r SendRecord) Unaddressed() bool {
	if r.SenderKind == CallerDispatch || r.SenderKind == CallerDaemon {
		return false
	}
	source, err := r.NoticeInputs()
	if err != nil || source.SourceSession != "" {
		return false
	}
	return r.Caller == nil && r.Anchor != nil && r.StatedSender == "" ||
		r.Caller != nil && r.Caller.Kind == CallerOperator && r.SenderKind == CallerOperator
}

// SenderRouting returns the routing that a refusal's dead letter gives the send's sender, with
// destination, the subject that the sender's notice goes to: Dispatch and a daemon by their kind, an
// Unaddressed send by the kind unknown, which names no session and no subject, and any other sender
// by its session, the verified calling one or the one that the message states. It reports false for a
// record that names none of these, whose dead letter cannot be built.
func (r SendRecord) SenderRouting(destination string) (native.DeadLetterSenderRouting, bool) {
	if r.Unaddressed() {
		return native.DeadLetterSenderRouting{Kind: native.DeadLetterUnknownKind}, true
	}
	if r.SenderKind == CallerDispatch || r.SenderKind == CallerDaemon {
		return native.DeadLetterSenderRouting{Kind: string(r.SenderKind), Subject: destination}, true
	}
	session := r.sourceSession()
	return native.DeadLetterSenderRouting{SessionID: session, Subject: destination}, session != ""
}

func (r SendRecord) sourceSession() string {
	if r.Caller != nil && r.Caller.Kind == CallerSession {
		return r.Caller.Session
	}
	source, err := r.NoticeInputs()
	if err != nil {
		return ""
	}
	if source.SourceSession != "" {
		return source.SourceSession
	}
	if r.Caller == nil && r.Anchor != nil {
		return r.StatedSender
	}
	return ""
}

func (r SendRecord) sentBy(routing native.DeadLetterSenderRouting) bool {
	own, ok := r.SenderRouting(routing.Subject)
	return ok && own == routing
}

func (r *SendRecord) owed(seq uint64) bool {
	return r != nil && r.Decision != nil && r.Decision.Owed && r.Copy != nil && r.Copy.Sequence == seq
}

func (r SendRecord) received() bool { return r.State == SendSettled && r.Decision == nil }

func (c StoredCopy) same(o StoredCopy) bool {
	return c.StreamID == o.StreamID && c.Sequence == o.Sequence && c.StoredAt.Equal(o.StoredAt)
}

func sendIdentity(r SendRecord) (digest, idHash string, err error) {
	d, err := RecordDigest(r)
	return d.String(), admissionIDHash(AdmissionRecord{Send: &r}), err
}

// AdmissionKey returns the admission key, in generation, of the send whose decision the slot holds.
func (p PendingSlot) AdmissionKey(generation uint64) (string, error) {
	idHash := ""
	switch {
	case p.Notice != nil:
		idHash = p.Notice.IDHash
	case p.Refusal != nil:
		idHash = p.Refusal.IDHash
	}
	return FormatKey(KeyInfo{Kind: KindAdmission, Generation: generation, IDHash: idHash})
}

func (p PendingSlot) decision() SendDecision {
	if n := p.Notice; n != nil {
		return SendDecision{Reason: n.Reason, Nonce: n.Nonce, ReadState: n.ReadState}
	}
	f := p.Refusal
	return SendDecision{Reason: NoticeRefused, Nonce: f.Nonce, Refusal: &RefusalFacts{Reason: f.Reason, Holder: f.Holder, Pair: f.Pair}}
}

func (r *SendRecord) dropMessage() error {
	if r.Path == PathCanonical && r.Source == nil {
		source, err := noticeSourceOf([]byte(r.Message))
		if err != nil {
			return err
		}
		r.Source = &source
	}
	r.Message = ""
	return nil
}

type noticeSourceWire struct {
	EventID       *string     `json:"event_id,omitzero"`
	SourceEventID *string     `json:"source_event_id,omitzero"`
	Source        *string     `json:"source,omitzero"`
	SourceSession *string     `json:"source_session,omitzero"`
	DedupeKey     *string     `json:"dedupe_key,omitzero"`
	Naming        *namingWire `json:"naming,omitzero"`
}

type namingWire struct {
	Form         *string `json:"form,omitzero"`
	Summary      *string `json:"summary,omitzero"`
	PostKind     *string `json:"post_kind,omitzero"`
	PostID       *string `json:"post_id,omitzero"`
	IssueKey     *string `json:"issue_key,omitzero"`
	ProjectKey   *string `json:"project_key,omitzero"`
	ArtifactSlug *string `json:"artifact_slug,omitzero"`
}

type decisionWire struct {
	Reason    *string           `json:"reason,omitzero"`
	Origin    *string           `json:"origin,omitzero"`
	Nonce     *string           `json:"nonce,omitzero"`
	ReadState *string           `json:"read_state,omitzero"`
	Refusal   *refusalFactsWire `json:"refusal,omitzero"`
	Evidence  *copyWire         `json:"evidence,omitzero"`
	Owed      *bool             `json:"owed,omitzero"`
}

type refusalFactsWire struct {
	Reason     *string `json:"reason,omitzero"`
	Holder     *string `json:"holder,omitzero"`
	Generation *uint64 `json:"holder_generation,omitzero"`
	Epoch      *uint64 `json:"holder_epoch,omitzero"`
}

func setText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func noticeSourceToWire(s *NoticeSource) *noticeSourceWire {
	if s == nil {
		return nil
	}
	n := s.Naming
	naming := &namingWire{
		Form: new(string(n.Form)), PostKind: setText(n.PostKind), PostID: setText(n.PostID), IssueKey: setText(n.IssueKey),
		ProjectKey: setText(n.ProjectKey), ArtifactSlug: setText(n.ArtifactSlug),
	}
	if n.Form == contracts.NoticeNamingSummary {
		naming.Summary = new(n.Summary)
	}
	return &noticeSourceWire{
		EventID: new(s.EventID), SourceEventID: new(s.SourceEventID), Source: new(s.Source), SourceSession: setText(s.SourceSession),
		DedupeKey: new(s.DedupeKey), Naming: naming,
	}
}

func noticeSourceFromWire(c *recordCheck, w *noticeSourceWire) *NoticeSource {
	if w == nil {
		return nil
	}
	member := func(name string, value *string) string {
		if !c.present("notice_source."+name, value != nil) {
			return ""
		}
		return *value
	}
	set := func(name string, value *string) string {
		if value == nil {
			return ""
		}
		if *value == "" {
			c.fail("member %q is empty; a record omits what its message did not state", "notice_source."+name)
		}
		return *value
	}
	s := &NoticeSource{
		EventID: member("event_id", w.EventID), SourceEventID: member("source_event_id", w.SourceEventID), Source: member("source", w.Source),
		SourceSession: set("source_session", w.SourceSession), DedupeKey: member("dedupe_key", w.DedupeKey),
	}
	if n := w.Naming; c.present("notice_source.naming", n != nil) {
		s.Naming = contracts.NoticeNaming{
			Form: contracts.NoticeNamingForm(member("naming.form", n.Form)), PostKind: set("naming.post_kind", n.PostKind), PostID: set("naming.post_id", n.PostID),
			IssueKey: set("naming.issue_key", n.IssueKey), ProjectKey: set("naming.project_key", n.ProjectKey), ArtifactSlug: set("naming.artifact_slug", n.ArtifactSlug),
		}
		if (s.Naming.Form == contracts.NoticeNamingSummary) != (n.Summary != nil) {
			c.fail("member %q is set exactly in a naming by the message's first line", "notice_source.naming.summary")
		} else if n.Summary != nil {
			s.Naming.Summary = *n.Summary
		}
		if c.err == nil {
			if err := s.Naming.Validate(s.Source); err != nil {
				c.fail("member %q: %v", "notice_source.naming", err)
			}
		}
	}
	return s
}

func decisionToWire(d *SendDecision) *decisionWire {
	if d == nil {
		return nil
	}
	w := &decisionWire{Reason: new(string(d.Reason)), Origin: setText(string(d.Origin)), Nonce: new(d.Nonce), ReadState: setText(string(d.ReadState)), Evidence: copyToWire(d.Evidence)}
	if f := d.Refusal; f != nil {
		w.Refusal = &refusalFactsWire{Reason: setText(f.Reason)}
		if f.Holder != "" || f.Pair != (Pair{}) {
			w.Refusal.Holder, w.Refusal.Generation, w.Refusal.Epoch = new(f.Holder), new(f.Pair.Generation), new(f.Pair.Count)
		}
	}
	if d.Owed {
		w.Owed = new(true)
	}
	return w
}

func decisionFromWire(c *recordCheck, w *decisionWire) *SendDecision {
	if w == nil {
		return nil
	}
	d := &SendDecision{Reason: NoticeReason(c.text("decision.reason", w.Reason)), Nonce: c.hex("decision.nonce", w.Nonce, 32), Owed: c.flag("decision.owed", w.Owed)}
	switch d.Reason {
	case NoticeExpired, NoticeLost:
		d.ReadState = ReadState(c.text("decision.read_state", w.ReadState))
		if c.err == nil && d.ReadState != ReadUnknown && (d.ReadState != ReadUnread || d.Reason == NoticeLost) {
			c.fail("member \"decision.read_state\" is %q, no read state of a decision %q", d.ReadState, d.Reason)
		}
	case NoticeRefused:
		if w.ReadState != nil {
			c.fail("a refusal's decision holds a read state")
		}
	default:
		c.fail("member \"decision.reason\" is %q, no decision's reason", d.Reason)
	}
	if d.Reason == NoticeLost {
		d.Origin = LossOrigin(c.text("decision.origin", w.Origin))
		if c.err == nil && d.Origin != LossOldRecord && d.Origin != LossRecovery {
			c.fail("member \"decision.origin\" is %q, no origin of a loss", d.Origin)
		}
	} else if w.Origin != nil {
		c.fail("member \"decision.origin\" is set on a decision %q, not on a loss", d.Reason)
	}
	if w.Evidence != nil {
		d.Evidence = copyFromWire(c, "decision.evidence", *w.Evidence, keepAbsent)
		if d.Reason != NoticeLost {
			c.fail("member \"decision.evidence\" is set on a decision %q, not on a loss", d.Reason)
		}
	}
	if (w.Refusal != nil) != (d.Reason == NoticeRefused) {
		c.fail("member \"decision.refusal\" is set exactly on a recipient refusal")
		return d
	}
	if f := w.Refusal; f != nil {
		d.Refusal = &RefusalFacts{}
		if f.Reason != nil || f.Holder != nil {
			d.Refusal.Reason = c.text("decision.refusal.reason", f.Reason)
		}
		if f.Holder != nil || f.Generation != nil || f.Epoch != nil {
			d.Refusal.Holder = c.text("decision.refusal.holder", f.Holder)
			d.Refusal.Pair = Pair{Generation: c.counter("decision.refusal.holder_generation", f.Generation, 1), Count: c.counter("decision.refusal.holder_epoch", f.Epoch, 0)}
			if c.err == nil && !native.ValidNativeSessionID(d.Refusal.Holder) {
				c.fail("member \"decision.refusal.holder\" is no session id")
			}
		}
	}
	return d
}

func checkRetained(c *recordCheck, r SendRecord) {
	closed := r.State == SendStored || r.State == SendSettled || r.State == SendEnded
	if (r.Source != nil) != (r.Path == PathCanonical && closed) {
		c.fail("a %s record of the %s path keeps what its notice prints %t; a record keeps it exactly once it dropped its message", r.State, r.Path, r.Source != nil)
	}
	if r.Original != nil && (!closed || r.Copy != nil && *r.Copy == *r.Original) {
		c.fail("member \"original\" is set on a %s record whose copy is still its own", r.State)
	}
	d := r.Decision
	if r.StagedBy != "" || r.StageDebt {
		stored := r.State == SendStored && (d == nil || d.Reason == NoticeExpired && d.Owed)
		ended := r.State == SendEnded && d != nil && d.Reason == NoticeLost && d.Origin == LossRecovery
		if r.Anchor == nil || !stored && !ended {
			c.fail("members \"staged_by\" and \"stage_debt\" are set on a %s record that is neither an imported copy, undecided or owing its expiry, nor the loss that a recovery decided for one", r.State)
		}
	}
	if r.MarkerOnly && (r.Copy == nil || r.Original != nil || d == nil || d.Reason == NoticeRefused && d.Owed) {
		c.fail("member \"marker_only\" is set on a %s record that is no decided send with its marker alone, or on a refusal that still owes a dead letter naming its copy", r.State)
	}
	if d != nil && d.Origin == LossOldRecord && (r.Original != nil || r.MarkerOnly) {
		c.fail("member \"decision.origin\" is %q on a %s record that keeps the copy it stored, which the old-record rule never ends", d.Origin, r.State)
	}
	switch {
	case d == nil:
		if r.State == SendEnded {
			c.fail("an ended record holds no decision of its loss")
		}
	case r.State == SendStored && d.Owed && d.Reason != NoticeLost, r.State == SendSettled && d.Reason != NoticeLost, r.State == SendEnded && d.Reason == NoticeLost:
	default:
		c.fail("a %s record holds the decision %q, owed %t", r.State, d.Reason, d.Owed)
	}
}
