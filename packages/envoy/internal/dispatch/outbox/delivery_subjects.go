package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/eventmask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What a copy carries of a session its readers may not see: the missing-session forms of its
// deliveries, actors and acts, with hidden sessions absent from role-holder lists (deliverymask).
// With no private project and no limited member every copy carries what it carried before, and
// the outbox reads one statement for it and nothing more (mayHide): once for each batch, fallback
// pass and handover whose copies name a session other than their own reader.
//
// Who reads a copy is its subject's (deliverymask.Reader), and which sessions that reader may not
// learn of is deliverymask.Readers' rule, which the api's own frames are masked by too.
//
// A message.accepted of a hidden session is no copy at all (deliverymask.MaskPayload's drop), and
// that is a guard: no route publishes such an event today, since only a direct message is accepted,
// and a direct message's events have no owner, so no batch reads them (resolveDestinations). The
// send is answered as reached with nothing published, so nothing waits on it either way.
//
// Every message Dispatch sends for an unknown session is queued where the outbox runs: the outbox
// runs only on a NATS connection, which is also the api's AgentPublisher (cmd/dispatch), so the
// masked form of a message's attempt is the queued one where its facts allow (queues).

// queues is whether the server the outbox runs in queues a message for a session no store of the
// listener's holds, which a masked attempt's form turns on (deliverymask.MaskPayload): it always
// does (the file's comment), and the outbox cannot ask the api's queuesForUnknownSessions.
const queues = true

// subjectReader is the reader of a copy published to subject for an event of project: the session
// a notifications.agent. subject names, and the subject's every reader for any other subject.
func subjectReader(subject, project string) deliverymask.Reader {
	if session, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix); ok && session != "" {
		return deliverymask.SessionReader(session)
	}
	return deliverymask.TopicReader(project)
}

// forwardReader is the reader of a role route's copy: the holder a forward reaches with a copy of
// its own (roleForward.reachesHolder), and otherwise the role's next holder, unknown: for a keep on
// its kept lane, and for a route that forwards to no one, which sends no holder a copy.
func forwardReader(forward *roleForward, project string) deliverymask.Reader {
	if forward.reachesHolder() {
		return deliverymask.SessionReader(forward.holder)
	}
	return deliverymask.SharedReader(project)
}

// destinationReader is the reader of a copy of an event of project bound for subject: the reader
// of forward's copy for a role route (forwardReader), and the subject's for every other, whose
// forward is nil (subjectReader).
func destinationReader(subject string, forward *roleForward, project string) deliverymask.Reader {
	if forward != nil {
		return forwardReader(forward, project)
	}
	return subjectReader(subject, project)
}

// copyMasks reads and applies the delivery, actor and issue masks for one pass.
// A pass is a batch, fallback pass, expiry pass or handover.
// All reads use the outbox's own store as the server's work.
type copyMasks struct {
	deps Deps
	// readers reads which sessions a reader may not learn of (deliverymask.Readers), for the
	// pass; nil for a Deps with no store (mayHide). hides is whether a reader may not see some
	// session (mayHide), read once; nil until read.
	readers *deliverymask.Readers
	hides   *bool
	// hidden and judged cache session verdicts by reader with Topic cleared (sessionMaskReader).
	hidden map[deliverymask.Reader]map[string]bool
	judged map[deliverymask.Reader]map[string]bool
	facts  map[deliverymask.MessageAttempt]deliverymask.MessageFacts
	// issueScope holds the pass's issue references, or nil when no issue mask is needed.
	// issueSight reuses the pass's session-sight verdicts.
	// issueHidden caches reference sight by reader, with Topic kept. It is allocated on first use.
	issueScope  *issueCopyScope
	issueSight  func(string, string) (bool, error)
	issueHidden map[deliverymask.Reader]eventmask.Hidden
}

func newCopyMasks(deps Deps) *copyMasks {
	masks := &copyMasks{
		deps:   deps,
		hidden: map[deliverymask.Reader]map[string]bool{},
		judged: map[deliverymask.Reader]map[string]bool{},
		facts:  map[deliverymask.MessageAttempt]deliverymask.MessageFacts{},
	}
	if deps.Store != nil {
		masks.readers = deliverymask.NewReaders(deps.Store.Pool)
	}
	return masks
}

// maskedCopy is one copy to mask: its envelope and its reader.
type maskedCopy struct {
	item   contracts.Envelope
	reader deliverymask.Reader
}

// envelopeEvent is what the copy masks read of an event, not a replacement for its envelope.
type envelopeEvent struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Actor   model.Actor     `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

// readEnvelopeEvent reads item's event; ok is false for an envelope whose payload is no event.
func readEnvelopeEvent(item contracts.Envelope) (envelopeEvent, bool) {
	var event envelopeEvent
	if json.Unmarshal([]byte(item.Payload), &event) != nil || event.Type == "" || len(event.Payload) == 0 {
		return envelopeEvent{}, false
	}
	return event, true
}

// sessionMaskReader clears Topic for the session-mask caches.
// Topic changes only issue-reference sight, so topics and kept lanes share session verdicts.
func sessionMaskReader(reader deliverymask.Reader) deliverymask.Reader {
	reader.Topic = false
	return reader
}

// prepare first reads each copy reader's issue sight through prepareIssues.
// Each reader's statements hold the gate separately.
// It then reads hidden sessions and message facts, together under the gate (lanes.statement).
// These reads cover all copies at once, rather than reading once per copy.
// A session always sees itself. An all-public pass with no limited member needs no further read.
// Pairs are marked judged only after every read succeeds, so failed reads can be retried.
// Callers hold no gate, which is not reentrant. A pass with no lanes takes no gate.
func (m *copyMasks) prepare(ctx context.Context, copies []maskedCopy) error {
	if err := m.prepareIssues(ctx, copies); err != nil {
		return err
	}
	if m.hides != nil && !*m.hides {
		return nil
	}
	wanted := map[deliverymask.Reader][]string{}
	posted := make([]deliverymask.Posted, len(copies))
	types := make([]string, len(copies))
	for index, copy := range copies {
		event, ok := readEnvelopeEvent(copy.item)
		if !ok {
			continue
		}
		types[index] = event.Type
		posted[index] = deliverymask.ReadPosted(event.Type, event.Payload)
		reader := sessionMaskReader(copy.reader)
		named := deliverymask.AppendActorSessions(posted[index].Sessions(), event.Actor)
		actors, err := deliverymask.PayloadActorSessions(event.Type, event.Payload)
		if err != nil {
			return fmt.Errorf("read the actor sessions of event %d: %w", event.ID, err)
		}
		named = append(named, actors...)
		for _, session := range named {
			// A session always sees itself, and a shared reader's session is "", which names none.
			if session != "" && session != reader.Session && !m.judged[reader][session] {
				wanted[reader] = append(wanted[reader], session)
			}
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	return m.deps.lanes.statement(func() error {
		hides, err := m.mayHide(ctx)
		if err != nil || !hides {
			return err
		}
		for reader, sessions := range wanted {
			hidden, err := m.readers.Hidden(ctx, reader, sessions)
			if err != nil {
				return err
			}
			if m.hidden[reader] == nil {
				m.hidden[reader] = map[string]bool{}
			}
			for _, session := range sessions {
				if hidden[session] {
					m.hidden[reader][session] = true
				} else {
					delete(m.hidden[reader], session)
				}
			}
		}
		attempts := []deliverymask.MessageAttempt{}
		for index, copy := range copies {
			for _, attempt := range posted[index].HiddenAttempts(types[index], m.hidden[sessionMaskReader(copy.reader)]) {
				if _, read := m.facts[attempt]; !read {
					attempts = append(attempts, attempt)
				}
			}
		}
		facts, err := deliverymask.ReadMessageFacts(ctx, m.deps.Store.Pool, attempts)
		if err != nil {
			return err
		}
		for attempt, fact := range facts {
			m.facts[attempt] = fact
		}
		for reader, sessions := range wanted {
			if m.judged[reader] == nil {
				m.judged[reader] = map[string]bool{}
			}
			for _, session := range sessions {
				m.judged[reader][session] = true
			}
		}
		return nil
	})
}

// envelopeFor is item as reader reads it (mask), read first where prepare has not read it.
func (m *copyMasks) envelopeFor(ctx context.Context, item contracts.Envelope, reader deliverymask.Reader) (masked contracts.Envelope, skip bool, err error) {
	if err := m.prepare(ctx, []maskedCopy{{item: item, reader: reader}}); err != nil {
		return item, false, err
	}
	masked, skip, _, err = m.mask(item, reader)
	return masked, skip, err
}

// mask applies the verdicts that prepare read.
// It returns unchanged copies without decoding them when no mask applies.
// Delivery and issue masks run before the shared actor reduction.
// Replacements keep every other event and envelope member, including SourceSession.
// rewritten includes header-only actor changes. Shared markers stay at handover.
// skip removes a hidden session's message.accepted, or a hidden issue's child or result event.
func (m *copyMasks) mask(item contracts.Envelope, reader deliverymask.Reader) (masked contracts.Envelope, skip, rewritten bool, err error) {
	sessions := m.hidden[sessionMaskReader(reader)]
	issues := m.masksIssues(item, reader)
	if len(sessions) == 0 && !issues {
		return item, false, false, nil
	}
	event, ok := readEnvelopeEvent(item)
	if !ok {
		return item, false, false, nil
	}
	payload := event.Payload
	if len(sessions) > 0 {
		found := deliverymask.ReadPosted(event.Type, payload)
		maskedPayload, changed, drop, maskErr := deliverymask.MaskPayload(event.Type, event.ID, payload, found, sessions, m.facts, queues)
		if maskErr != nil || drop {
			return item, drop, false, maskErr
		}
		if changed {
			payload, rewritten = maskedPayload, true
		}
	}
	if issues {
		event.Payload = payload
		issuePayload, changed, drop, maskErr := m.maskIssues(event, reader, rewritten)
		if maskErr != nil || drop {
			return item, drop, false, maskErr
		}
		if changed {
			payload, rewritten = issuePayload, true
		}
	}
	if len(sessions) > 0 {
		actors, changed, maskErr := deliverymask.MaskPayloadActorCopy(event.Type, payload, sessions, reader.Shared)
		if maskErr != nil {
			return item, false, false, maskErr
		}
		if changed {
			payload, rewritten = actors, true
		}
	}
	actor, actorReduced := deliverymask.ReduceActor(sessions, event.Actor)
	if !rewritten && !actorReduced {
		return item, false, false, nil
	}
	encodedEvent := []byte(item.Payload)
	if rewritten {
		// The stored payload was decoded into a Go value before envelope encoded it.
		// Give a rewritten payload that same byte-order encoding, without re-encoding the
		// rest of the event: quiet, trees and fields from a later writer must stay.
		var value any
		if err := json.Unmarshal(payload, &value); err != nil {
			return item, false, false, fmt.Errorf("decode the masked payload of event %d: %w", event.ID, err)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return item, false, false, fmt.Errorf("encode the masked payload of event %d: %w", event.ID, err)
		}
		encodedEvent, err = deliverymask.ReplaceMember(encodedEvent, "payload", encoded)
		if err != nil {
			return item, false, false, fmt.Errorf("put the masked payload in the envelope of event %d: %w", event.ID, err)
		}
	}
	if actorReduced {
		encoded, err := json.Marshal(actor)
		if err != nil {
			return item, false, false, fmt.Errorf("encode the masked actor of event %d: %w", event.ID, err)
		}
		encodedEvent, err = deliverymask.ReplaceMember(encodedEvent, "actor", encoded)
		if err == nil && reader.Shared {
			encodedEvent, err = deliverymask.MarkWithheld(encodedEvent, "actor")
		}
		if err != nil {
			return item, false, false, fmt.Errorf("put the masked actor in the envelope of event %d: %w", event.ID, err)
		}
	}
	item.Payload = string(encodedEvent)
	return item, false, true, nil
}

// maskChains sets on each send of chains the copy its reader reads (chainSend.masked, skip): the
// reader of its destination (destinationReader), with the sight of every reader of the batch read
// at once (prepare), and nothing set where no reader may be hidden anything. A read that fails
// fails the batch, as a failed recipient read of resolveDestinations does, so no copy goes out
// unjudged.
func maskChains(ctx context.Context, deps Deps, chains []*chain) error {
	masks := newCopyMasks(deps)
	var copies []maskedCopy
	var sends []*chainSend
	for _, c := range chains {
		for _, send := range c.sends {
			if masks.issueScope == nil {
				masks.issueScope = send.event.issueScope
			}
			reader := destinationReader(send.dest.subject, send.dest.forward, send.event.event.Project)
			copies = append(copies, maskedCopy{item: send.event.item, reader: reader})
			sends = append(sends, send)
		}
	}
	if masks.issueScope != nil {
		masks.issueSight = batchCopySight(chains)
	}
	if err := masks.prepare(ctx, copies); err != nil {
		return fmt.Errorf("judge what each copy of the batch carries: %w", err)
	}
	if masks.issueScope == nil && (masks.hides == nil || !*masks.hides) {
		return nil
	}
	for index, send := range sends {
		masked, skip, rewritten, err := masks.mask(copies[index].item, copies[index].reader)
		if err != nil {
			return fmt.Errorf("judge what event %d carries to %s: %w", send.event.event.ID, send.dest.subject, err)
		}
		send.skip = skip
		if rewritten {
			send.masked = &masked
		}
	}
	return nil
}

// mayHide reads once whether a reader may not see some session (deliverymask.Readers.MayHide).
// With neither a private project nor a limited member, every reader sees every session and no copy
// is masked. A Deps with no store to read it from answers errNoSightReader, as a holder's sight
// does (withholdFromUnseenHolder), so no copy goes out unjudged.
func (m *copyMasks) mayHide(ctx context.Context) (bool, error) {
	if m.hides != nil {
		return *m.hides, nil
	}
	if m.readers == nil {
		return false, errNoSightReader
	}
	hides, err := m.readers.MayHide(ctx)
	if err != nil {
		return false, err
	}
	m.hides = &hides
	return hides, nil
}
