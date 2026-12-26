package protocol

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubevent"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// recipient is one context a source is copied to: the copy's origin project, and the projects
// whose wake lanes an absent session is woken on.
type recipient struct {
	key     ContextKey
	project string
	wake    []string
}

// step decides src, which Step took in order.
func (p *Partition) step(src Source) (Result, error) {
	cls := Classify(src.Subject)
	result := Result{Source: src.Position(), Class: cls.Class}
	var recipients []recipient
	switch cls.Class {
	case ClassContextRecord:
		return p.applyContext(src, cls, result)
	case ClassGitHub, ClassMergeState:
		return p.github(src, cls, result)
	case ClassAuthorityChange:
		result.Unreadable = p.applyChange(src)
	case ClassAuthorityPass:
		result.Unreadable = p.applyPass(src)
	case ClassAgentInputMalformed:
		result.AgentInput = AgentInputMalformed
	case ClassAgentInput:
		if !p.aboveCut(src) {
			result.AgentInput = AgentInputBeforeCut
			break
		}
		recipients = p.sessionRecipients(src, cls, false)
		result.ContextLost = p.unknownContexts(cls)
	case ClassDirect, ClassProjectlessDirect:
		if !p.sessionPartition(cls.Session) {
			break
		}
		if err := laneRefusal(src, cls); err != nil {
			result.Unreadable = err
			break
		}
		recipients = p.sessionRecipients(src, cls, false)
		result.ContextLost = p.unknownContexts(cls)
	case ClassSenderNotice:
		if !p.sessionPartition(cls.Session) {
			break
		}
		if _, err := rolenotice.DecodeSenderNotice(src.Subject, src.Data); err != nil {
			result.Unreadable = err
			break
		}
		recipients = p.sessionRecipients(src, cls, true)
		result.ContextLost = p.unknownContexts(cls)
	case ClassTopic:
		recipients = p.topicRecipients(src, cls)
		result.ContextLost = p.unknownContexts(cls)
	}
	if len(recipients) > 0 {
		if reason := p.sourceWithheld(src); reason != "" {
			result.Withheld = append(result.Withheld, sourceWithholding(src, reason))
			recipients = nil
		}
	}
	writes, err := p.copies(src, recipients, nil)
	if err != nil {
		return Result{}, err
	}
	result.Writes = writes
	p.state.Applied = src.Position()
	return result, nil
}

// resume decides the held source with read.
func (p *Partition) resume(read Read) (Result, error) {
	switch p.held.pending.Kind {
	case PendingPass:
		return p.resumePass(read)
	case PendingBackfill:
		return p.resumeBackfill(read)
	case PendingBackfillAuthority:
		return p.resumeBackfillAuthority(read)
	}
	return Result{}, fmt.Errorf("protocol: a hold of kind %q", p.held.pending.Kind)
}

// registered reports whether st takes copies of a source at seq: its record in force registers it,
// and seq is above its cut.
func registered(st ContextState, seq uint64) bool {
	return st.Status == listenerwire.FanoutContextStatusRegistered && !st.Unhydrated && !st.LivePending && seq > st.Cut
}

// follows reports whether one of topics holds subject (TopicHolds).
func follows(topics []string, subject string) bool {
	for _, topic := range topics {
		if TopicHolds(topic, subject) {
			return true
		}
	}
	return false
}

// TopicHolds reports whether topic, the text of a followed topic, holds subject: its tokens match
// subject's, and a subject under a kind of GitHub's lane a subscriber gets only by naming it (its
// CI copies and Event Streams events) is held only by a topic that names that kind, as the
// listener's subject index holds it, so a native session takes the copies the listener path hands
// it and no other. Each of fan-out's decisions whether a followed topic holds a source's subject
// is this one.
func TopicHolds(topic, subject string) bool {
	return bus.SubjectContains(topic, subject) && (!contracts.IsGithubNamedOnlySubject(subject) || contracts.NamesGithubNamedOnlyKind(topic))
}

// permits asks the contracts' predicate whether st's scope permits a copy of src of project.
func (p *Partition) permits(st ContextState, project string, src Source) bool {
	return p.permitsScope(st.Scope, project, src.Subject, p.visibilityAt(project, src))
}

// permitsScope asks the contracts' predicate whether scope permits a copy of project and subject,
// with the project's visibility; a copy of no project has none.
func (p *Partition) permitsScope(scope Scope, project, subject string, visibility native.ProjectVisibility) bool {
	return p.cfg.ScopePermits(scope.Scope, scope.ReadOnly, scope.ApproveOnly, scope.Projects, project, subject, visibility)
}

// sourceWithheld is why src is withheld from every context while the source check is on, "" for a
// source the check passes or a check that is off: WithheldForgedSource for a publisher the lane
// table refuses on its subject, the one on which it was first published, and WithheldAmbiguousKey
// or WithheldPrototypeKey for an envelope whose source key its readers disagree on
// (githubevent.ErrAmbiguousKey, githubevent.ErrPrototypeKey), which names no publisher every reader
// reads, so the table cannot judge it.
func (p *Partition) sourceWithheld(src Source) WithheldReason {
	if !p.cfg.SourceCheck {
		return ""
	}
	source, _, err := githubevent.ExactField(src.Data, "source")
	switch {
	case errors.Is(err, githubevent.ErrPrototypeKey):
		return WithheldPrototypeKey
	case err != nil:
		return WithheldAmbiguousKey
	case !p.cfg.PublisherSourceAllowed(source, src.Subject):
		return WithheldForgedSource
	}
	return ""
}

// sourceWithholding is the one withholding of src under the source check's reason, which names no
// context.
func sourceWithholding(src Source, reason WithheldReason) Withheld {
	return Withheld{Source: src.Position(), Reason: reason}
}

// writerLanes are the classification rows of the writers' lanes, the secrets broker's wake lane
// and the listener's notice. nats-server stores on such a lane, through its own client, which no
// grant refuses, the answer to any JetStream request whose reply subject names it.
var writerLanes = []string{native.BrokerWakePrefix + ">", native.NoticePrefix + ">"}

// OnWriterLane reports whether cls, a source's classification, is of a writer's lane, whose
// source the core decides only with its raw header block (Source.HeaderBlock).
func OnWriterLane(cls Classification) bool {
	return slices.Contains(writerLanes, cls.Family)
}

// directGetHeaders are the headers nats-server writes on a direct get's answer, which no writer of
// a lane sets.
var directGetHeaders = []string{native.HeaderNatsStream, native.HeaderNatsSubject, native.HeaderNatsSequence, native.HeaderNatsTimeStamp}

// headerBlockEnd is the empty line that ends a header block.
const headerBlockEnd = "\r\n\r\n"

// laneHeaderBlockAllowed reports whether block, the raw header block a lane source is stored with,
// is one a writer of the lane stores: empty, or a NATS/1.0 line and header lines up to its first
// empty line, with no byte after it, none of them a header of a direct get's answer. nats-server
// writes those four after the block it stores, past any empty line inside it, where nats.go's
// decoder, which stops at the first empty line, does not read them.
func laneHeaderBlockAllowed(block []byte) bool {
	if len(block) == 0 {
		return true
	}
	end := bytes.Index(block, []byte(headerBlockEnd))
	if end < 0 || end+len(headerBlockEnd) != len(block) {
		return false
	}
	lines := strings.Split(string(block[:end]), "\r\n")
	for _, line := range lines[1:] {
		name, _, _ := strings.Cut(line, ":")
		if slices.ContainsFunc(directGetHeaders, func(header string) bool { return strings.EqualFold(strings.TrimSpace(name), header) }) {
			return false
		}
	}
	return true
}

// laneRefusal is why src, of a writer's lane (OnWriterLane), is no message of that lane's writer,
// and nil for one that is or a source of any other row: no reader read its raw header block, the
// block is not a writer's (laneHeaderBlockAllowed), or its Nats-Msg-Id, none among them, is one
// native.LaneMessageIDAllowed refuses on its subject. Such a message is copied nowhere. A writer's
// repeat of its own id is stored once, by ENVOY_NOTIFICATIONS' duplicate window, which equals the
// stream's age, so the core keeps no record of the ids it copied.
func laneRefusal(src Source, cls Classification) error {
	if !OnWriterLane(cls) {
		return nil
	}
	if src.HeaderBlock == nil {
		return errors.New("protocol: no reader read the header block of a message on a writer's lane")
	}
	if !laneHeaderBlockAllowed(src.HeaderBlock) {
		return errors.New("protocol: a message on a writer's lane has a header block that carries a header of a direct get's answer or bytes past its first empty line")
	}
	var id string
	if ids := src.Header[native.HeaderNatsMsgID]; len(ids) > 0 {
		id = ids[0]
	}
	if !native.LaneMessageIDAllowed(src.Subject, id) {
		return fmt.Errorf("protocol: a message on a writer's lane carries Nats-Msg-Id %q, no form of that lane's writer", id)
	}
	return nil
}

// sessionContexts are the keys of session sid's contexts, in ascending order.
func (p *Partition) sessionContexts(sid string) []ContextKey {
	start, _ := slices.BinarySearchFunc(p.order, sid, func(key ContextKey, sid string) int { return cmp.Compare(key.Session, sid) })
	end := start
	for end < len(p.order) && p.order[end].Session == sid {
		end++
	}
	return p.order[start:end]
}

// sessionRecipients are the contexts direct mail of cls.Session reaches: each registered one whose
// scope permits the copy, or, for a sender notice, each registered one.
func (p *Partition) sessionRecipients(src Source, cls Classification, notice bool) []recipient {
	if !p.sessionPartition(cls.Session) {
		return nil
	}
	var out []recipient
	for _, key := range p.sessionContexts(cls.Session) {
		st := p.state.Contexts[key]
		if !registered(st, src.Seq) || (!notice && !p.permits(st, cls.Project, src)) {
			continue
		}
		out = append(out, recipient{key: key, project: cls.Project, wake: wakeProjects(cls.Project, st)})
	}
	return out
}

// topicRecipients are the contexts a topic reaches: each registered context of the partition whose
// accepted topics hold it and whose scope permits it.
func (p *Partition) topicRecipients(src Source, cls Classification) []recipient {
	var out []recipient
	for _, key := range p.order {
		st := p.state.Contexts[key]
		if !registered(st, src.Seq) || !follows(st.Topics, src.Subject) || !p.permits(st, cls.Project, src) {
			continue
		}
		out = append(out, recipient{key: key, project: cls.Project, wake: wakeProjects(cls.Project, st)})
	}
	return out
}

func (p *Partition) unknownContexts(cls Classification) []ContextKey {
	keys := p.order
	if cls.Class != ClassTopic {
		if !p.sessionPartition(cls.Session) {
			return nil
		}
		keys = p.sessionContexts(cls.Session)
	}
	var out []ContextKey
	for _, key := range keys {
		if p.state.Contexts[key].Status == StatusLost {
			out = append(out, key)
		}
	}
	return out
}

// wakeProjects are the lanes a copy of project wakes an absent session on: the project's own, or,
// for a copy of no project, each project of the context's scope.
func wakeProjects(project string, st ContextState) []string {
	if project != "" {
		return []string{project}
	}
	return st.Scope.Projects
}

// copies are the writes recipients owe for src, in recipient order: each copy with its session's
// contexts the source is copied to, then markers, the source's other mailbox writes, then one wake
// of each session that has had no presence for WakeAfter, on the lanes of the projects its copies
// carry.
func (p *Partition) copies(src Source, recipients []recipient, markers []Write) ([]Write, error) {
	if len(recipients) == 0 {
		return markers, nil
	}
	stamps := map[string][]string{}
	for _, r := range recipients {
		stamps[r.key.Session] = append(stamps[r.key.Session], r.key.Context)
	}
	writes := make([]Write, 0, len(recipients)+len(markers)+1)
	wakes := map[string][]string{}
	var woken []string
	for _, r := range recipients {
		mailbox, err := native.SessionMailboxSubject(r.key.Session, r.key.Context)
		if err != nil {
			return nil, err
		}
		writes = append(writes, Write{
			Kind: WriteCopy, Session: r.key.Session, Context: r.key.Context, Mailbox: mailbox,
			Source: src.Position(), OriginSubject: src.Subject, OriginProject: r.project,
			SessionContexts: stamps[r.key.Session],
		})
		if !p.absent(r.key.Session, src) {
			continue
		}
		if _, ok := wakes[r.key.Session]; !ok {
			woken = append(woken, r.key.Session)
		}
		wakes[r.key.Session] = append(wakes[r.key.Session], r.wake...)
	}
	writes = append(writes, markers...)
	for _, sid := range woken {
		writes = append(writes, Write{Kind: WriteWake, Session: sid, Source: src.Position(), Projects: slices.Compact(slices.Sorted(slices.Values(wakes[sid])))})
	}
	return writes, nil
}

// absent reports whether session sid has had no presence for WakeAfter at src's stored time.
func (p *Partition) absent(sid string, src Source) bool {
	at, ok := p.state.Presence[sid]
	return !ok || src.StoredAt.Sub(at) >= p.cfg.WakeAfter
}

// reorder rebuilds the ascending order of the partition's context keys.
func (p *Partition) reorder() {
	p.order = slices.SortedFunc(func(yield func(ContextKey) bool) {
		for key := range p.state.Contexts {
			if !yield(key) {
				return
			}
		}
	}, func(a, b ContextKey) int {
		return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Context, b.Context))
	})
}

func (p *Partition) applyContext(src Source, cls Classification, result Result) (Result, error) {
	if src.Context == nil || !p.sessionPartition(cls.Session) {
		p.state.Applied = src.Position()
		return result, nil
	}
	key := ContextKey{Session: cls.Session, Context: cls.Context}
	before, known := p.state.Contexts[key]
	st, applied := ApplyHead(before, known, *src.Context, src.Seq)
	if !known && !applied {
		p.state.Applied = src.Position()
		return result, nil
	}
	wasRegistered := before.Status == listenerwire.FanoutContextStatusRegistered
	registration := applied && st.Status == listenerwire.FanoutContextStatusRegistered && src.Context.IsRegistration()
	moved := applied && wasRegistered && st.Status == listenerwire.FanoutContextStatusRegistered && st.Cut != before.Cut && src.Context.Resolution != nil
	lost := applied && st.Status == StatusLost && src.Context.Head.Lost == ""
	// Only a rebuild decides again the record that committed the registration in force: it owes
	// that registration's marker again, under the same copy id, which the restored mailbox stream
	// drops where it kept the marker and stores where it lost it.
	again := !applied && wasRegistered && src.Context.IsRegistration() && src.Context.Head.Change.ID == before.Change && src.Seq == before.Cut
	var marker *Write
	if registration || moved || again {
		m, err := p.registrationMarker(key, src)
		if err != nil {
			return Result{}, err
		}
		marker = &m
	}
	st, err := p.markedState(key, st, before, applied, src, marker)
	if err != nil {
		return Result{}, err
	}
	if registration && !wasRegistered && src.Context.Head.Registration.Transfer != nil {
		pending := p.backfillPending(src, key, *src.Context.Head.Registration.Transfer)
		p.held = &held{pending: pending, source: src, cls: cls, key: key, context: st}
		result.Pending = &pending
		return result, nil
	}
	p.storeContext(key, st, wasRegistered, src)
	if marker != nil {
		result.Writes = append(result.Writes, *marker)
	}
	if lost {
		markers, err := p.contextUnknown(key, src)
		if err != nil {
			return Result{}, err
		}
		result.Writes = append(result.Writes, markers...)
	}
	p.state.Applied = src.Position()
	return result, nil
}

func (p *Partition) markedState(key ContextKey, st, before ContextState, applied bool, src Source, marker *Write) (ContextState, error) {
	switch {
	case st.Status != listenerwire.FanoutContextStatusRegistered:
		st.CutStreamID, st.RegistrationOrigin, st.RegistrationRevision = "", "", 0
	case marker != nil:
		st.CutStreamID, st.RegistrationOrigin, st.RegistrationRevision = marker.Source.StreamID, marker.RegistrationOrigin, marker.RegistrationRevision
	case !applied:
	case before.Status == listenerwire.FanoutContextStatusRegistered && before.Cut == st.Cut && before.CutStreamID != "":
		st.CutStreamID, st.RegistrationOrigin, st.RegistrationRevision = before.CutStreamID, before.RegistrationOrigin, before.RegistrationRevision
	case !carriesRegistration(*src.Context):
		st.CutStreamID, st.RegistrationOrigin, st.RegistrationRevision = "", "", 0
	default:
		m, err := p.registrationMarker(key, src)
		if err != nil {
			return ContextState{}, err
		}
		st.CutStreamID, st.RegistrationOrigin, st.RegistrationRevision = m.Source.StreamID, m.RegistrationOrigin, m.RegistrationRevision
	}
	return st, nil
}

func carriesRegistration(rec ContextRecord) bool {
	_, resolved := rec.resolvedPair()
	return resolved && rec.Head.Registration.Identity.Revision != nil
}

// storeContext stores key's new state st, applied at src: a context that becomes registered starts
// its absence clock at the record's stored time, and one that leaves it stops its clock.
func (p *Partition) storeContext(key ContextKey, st ContextState, wasRegistered bool, src Source) {
	if p.state.Contexts == nil {
		p.state.Contexts = map[ContextKey]ContextState{}
	}
	_, known := p.state.Contexts[key]
	switch {
	case st.Status != listenerwire.FanoutContextStatusRegistered:
		delete(p.marks, key)
		delete(p.owed, key)
	case !wasRegistered:
		st.Absence = 0
		p.marks[key] = src.StoredAt
		delete(p.owed, key)
	}
	p.state.Contexts[key] = st
	if !known {
		p.reorder()
	}
}

func (p *Partition) registrationMarker(key ContextKey, src Source) (Write, error) {
	mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
	if err != nil {
		return Write{}, err
	}
	at := src.Position()
	if pair, ok := src.Context.resolvedPair(); ok {
		if at, err = p.pairPosition(src.StreamID, pair); err != nil {
			return Write{}, err
		}
	}
	identity := src.Context.Head.Registration.Identity
	revision := src.Context.Revision
	if identity.Revision != nil {
		revision = *identity.Revision
	}
	return Write{
		Kind: WriteMarker, Marker: native.MarkerRegistration, Session: key.Session, Context: key.Context,
		Mailbox: mailbox, Source: at, RegistrationOrigin: identity.Origin, RegistrationRevision: revision,
	}, nil
}

func (p *Partition) pairPosition(current string, pair native.ContextRetirementPair) (Position, error) {
	identities := []string{current, p.cfg.Recovery.Identity}
	for _, link := range p.cfg.Recovery.Links() {
		identities = append(identities, link.From, link.To)
	}
	for _, identity := range identities {
		if stream, err := native.RegistrationStream(identity); err == nil && stream == pair.Stream {
			return Position{StreamID: identity, Seq: pair.Seq}, nil
		}
	}
	return Position{}, fmt.Errorf("protocol: the resolved pair at %d names no identity of ENVOY_NOTIFICATIONS that the partition's chain of recovery records holds", pair.Seq)
}

func (p *Partition) contextUnknown(key ContextKey, src Source) ([]Write, error) {
	loss := lossIdentity(key, src)
	contexts := p.sessionContexts(key.Session)
	writes := make([]Write, 0, len(contexts))
	for _, c := range contexts {
		mailbox, err := native.SessionMailboxSubject(c.Session, c.Context)
		if err != nil {
			return nil, err
		}
		writes = append(writes, Write{
			Kind: WriteMarker, Marker: native.GapKindContextUnknown, Session: c.Session, Context: c.Context,
			Mailbox: mailbox, Source: src.Position(), GapContext: key.Context, GapLoss: loss,
		})
	}
	return writes, nil
}

const lossIdentityTag = "envoy-fanout-context-loss-v1"

func lossIdentity(key ContextKey, src Source) string {
	h := sha256.New()
	text := func(s string) {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(s))))
		h.Write([]byte(s))
	}
	seq := func(v uint64) { h.Write(binary.BigEndian.AppendUint64(nil, v)) }
	pair := func(p *native.ContextRetirementPair) {
		if p == nil {
			seq(0)
			text("")
			return
		}
		seq(p.Seq)
		text(p.Stream)
	}
	reg := src.Context.Head.Registration
	revision := src.Context.Revision
	if reg.Identity.Revision != nil {
		revision = *reg.Identity.Revision
	}
	text(lossIdentityTag)
	text(key.Session)
	text(key.Context)
	text(src.StreamID)
	text(reg.ID)
	text(reg.Identity.Origin)
	seq(revision)
	pair(reg.ContextRetirementPair)
	if reg.Witness != nil {
		pair(&reg.Witness.ContextRetirementPair)
	} else {
		pair(nil)
	}
	return hex.EncodeToString(h.Sum(nil))
}
