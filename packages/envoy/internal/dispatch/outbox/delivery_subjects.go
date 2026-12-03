package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
)

// What a copy of an event carries of a delivery to a session its readers may not see: the form of
// a delivery to a session id that does not exist (package deliverymask), for each session the
// copy's readers may not learn of, in a delivery receipt and in the mentions and attempts of every
// comment.*, suggestion.* and message.* payload. With no private project and no limited member
// every copy carries what it carried before, and the outbox reads one statement for it and nothing
// more (mayHide): once for each batch, fallback pass and handover whose copies name a session other
// than their own reader.
//
// Who reads a copy is its subject's (deliverymask.Reader), and which sessions that reader may not learn of
// is the rule deliverymask.Readers holds, which the api's own frames are masked by too: a subject
// many sessions may read, the owner's topic family and a role's kept lane among them, carries a
// session truly only where every reader that may read it sees that session, and a session's own
// subject, a role forward to its holder among them, carries what that session sees.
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
	return deliverymask.SharedReader(project)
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

// copyMasks answers what each copy carries (envelopeFor), reading who may see what once for each
// reader and session of one pass: a batch, a fallback pass, a handover. Its reads go to the
// outbox's own store, as the server's work.
type copyMasks struct {
	deps Deps
	// readers reads which sessions a reader may not learn of (deliverymask.Readers), for the
	// pass; nil for a Deps with no store (mayHide). hides is whether a reader may not see some
	// session (mayHide), read once; nil until read.
	readers *deliverymask.Readers
	hides   *bool
	// hidden is, by reader, the sessions the reader may not learn of, read for every session the
	// pass named (prepare); judged holds the pairs read.
	hidden map[deliverymask.Reader]map[string]bool
	judged map[deliverymask.Reader]map[string]bool
	facts  map[deliverymask.MessageAttempt]deliverymask.MessageFacts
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

// envelopeEvent is what a copy's envelope carries of its event: its id, type and payload.
type envelopeEvent struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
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

// prepare reads, for every copy of copies, which sessions its event names that its reader may not
// learn of, and the facts a hidden message attempt's form is read from, in a statement or two for
// each reader rather than one for each copy. A copy whose event names no session but its own
// reader reads nothing, since a session always sees itself, and nothing is read once mayHide has
// answered that no reader may be hidden anything. A pair is judged only once every read of the
// call has answered, so a read that fails leaves it for a later call to read again. Its reads hold
// the outbox's gate from the first to the last (lanes.statement), as readLookups does, so no other
// batch's statement runs between two of them: none of prepare's callers holds the gate, which is
// not reentrant, and a pass with no lanes, the fallback pass among them, takes none.
func (m *copyMasks) prepare(ctx context.Context, copies []maskedCopy) error {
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
		for _, session := range posted[index].Sessions() {
			// A session always sees itself, and a shared reader's session is "", which names none.
			if session != "" && session != copy.reader.Session && !m.judged[copy.reader][session] {
				wanted[copy.reader] = append(wanted[copy.reader], session)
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
			sessions = slices.Compact(slices.Sorted(slices.Values(sessions)))
			hidden, err := m.readers.Hidden(ctx, reader, sessions)
			if err != nil {
				return err
			}
			wanted[reader] = sessions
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
			for _, attempt := range posted[index].HiddenAttempts(types[index], m.hidden[copy.reader]) {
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

// mask is item as reader reads it by what prepare read: item itself where its event names no
// session reader may not learn of, else item with its event's payload masked
// (deliverymask.MaskPayload) in place, where rewritten is true. skip is a copy that is none at
// all, a message.accepted of a hidden session, which is a guard (the file's comment).
func (m *copyMasks) mask(item contracts.Envelope, reader deliverymask.Reader) (masked contracts.Envelope, skip, rewritten bool, err error) {
	hidden := m.hidden[reader]
	if len(hidden) == 0 {
		return item, false, false, nil
	}
	event, ok := readEnvelopeEvent(item)
	if !ok {
		return item, false, false, nil
	}
	found := deliverymask.ReadPosted(event.Type, event.Payload)
	payload, rewritten, drop, err := deliverymask.MaskPayload(event.Type, event.ID, event.Payload, found, hidden, m.facts, queues)
	if err != nil || drop || !rewritten {
		return item, drop, false, err
	}
	// Every copy's payload is the stored one decoded into a Go value and encoded again (readRows,
	// loadFallbackEvents, envelope), which lists each object's keys in byte order at every depth, so
	// the masked payload is put in that form too, and takes the place of the envelope's own while
	// every other member of the envelope keeps its bytes and its place: a masked copy lists its keys
	// as any other copy does.
	var value any
	if err := json.Unmarshal(payload, &value); err != nil {
		return item, false, false, fmt.Errorf("decode the masked payload of event %d: %w", event.ID, err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return item, false, false, fmt.Errorf("encode the masked payload of event %d: %w", event.ID, err)
	}
	envelope, err := deliverymask.ReplaceMember([]byte(item.Payload), "payload", encoded)
	if err != nil {
		return item, false, false, fmt.Errorf("put the masked payload in the envelope of event %d: %w", event.ID, err)
	}
	item.Payload = string(envelope)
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
			reader := destinationReader(send.dest.subject, send.dest.forward, send.event.event.Project)
			copies = append(copies, maskedCopy{item: send.event.item, reader: reader})
			sends = append(sends, send)
		}
	}
	if err := masks.prepare(ctx, copies); err != nil {
		return fmt.Errorf("judge what each copy of the batch carries: %w", err)
	}
	if masks.hides == nil || !*masks.hides {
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
