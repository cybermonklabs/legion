package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What a copy of an event carries of a delivery to a session its readers may not see: the form of
// a delivery to a session id that does not exist (package deliverymask), for each session the
// copy's readers may not learn of, in a delivery receipt and in the mentions and attempts of every
// comment.*, suggestion.* and message.* payload. With no private project and no limited member
// every copy carries what it carried before, and the outbox reads one statement for it and nothing
// more (mayHide): once for each batch, fallback pass and handover whose copies name a session other
// than their own reader.
//
// Who reads a copy is its subject's (copyReader):
//   - a subject many sessions may read - the owner's topic family under notifications.dispatch.,
//     and a role's kept lane, which whoever holds the role next reads - carries one copy for all of
//     them, so it carries a session truly only where every reader that may read it sees that
//     session: a viewer who sees no private project other than the owner's own project, and each
//     limited member that project lists (sharedReaders). A session that does see the hidden one
//     reads the missing form there, and the true state on every read route and on its own subject.
//   - a session's own subject (notifications.agent.<id>, a role forward to its holder among them)
//     carries what that session sees: a session truly only where every person tied to the reader
//     (session_owners) sees it by access.SessionClause, and, for a reader tied to nobody, only where
//     it acted in no private project that the reader's recorded token list does not name
//     (ownSight). A session always sees itself.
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

// copyReader is who reads one copy: every reader of the owner's shared subjects, for an event of
// project, or the one session session.
type copyReader struct {
	shared  bool
	project string
	session string
}

// sharedReader is the reader of a copy to a subject many sessions may read, for an event of project.
func sharedReader(project string) copyReader { return copyReader{shared: true, project: project} }

// sessionReader is the reader of a copy to session's own subject.
func sessionReader(session string) copyReader { return copyReader{session: session} }

// subjectReader is the reader of a copy published to subject for an event of project: the session
// a notifications.agent. subject names, and the subject's every reader for any other subject.
func subjectReader(subject, project string) copyReader {
	if session, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix); ok && session != "" {
		return sessionReader(session)
	}
	return sharedReader(project)
}

// forwardReader is the reader of a role route's copy: the holder a forward reaches with a copy of
// its own (roleForward.reachesHolder), and otherwise the role's next holder, unknown: for a keep on
// its kept lane, and for a route that forwards to no one, which sends no holder a copy.
func forwardReader(forward *roleForward, project string) copyReader {
	if forward.reachesHolder() {
		return sessionReader(forward.holder)
	}
	return sharedReader(project)
}

// destinationReader is the reader of a copy of an event of project bound for subject: the reader
// of forward's copy for a role route (forwardReader), and the subject's for every other, whose
// forward is nil (subjectReader).
func destinationReader(subject string, forward *roleForward, project string) copyReader {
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
	// hides is whether a reader may not see some session (mayHide), read once; nil until read.
	// private is whether a project is private, read with it, which the open reader of a shared
	// subject is resolved with (sharedReaders).
	hides   *bool
	private bool
	// hidden is, by reader, the sessions the reader may not learn of, read for every session the
	// pass named (prepare); judged holds the pairs read.
	hidden map[copyReader]map[string]bool
	judged map[copyReader]map[string]bool
	facts  map[deliverymask.MessageAttempt]deliverymask.MessageFacts
	// people is each person a reader's sight was read for, as the visibility argument the access
	// clauses read (personReaders), resolved once for the pass.
	people map[string][]byte
}

func newCopyMasks(deps Deps) *copyMasks {
	return &copyMasks{
		deps:   deps,
		hidden: map[copyReader]map[string]bool{},
		judged: map[copyReader]map[string]bool{},
		facts:  map[deliverymask.MessageAttempt]deliverymask.MessageFacts{},
		people: map[string][]byte{},
	}
}

// maskedCopy is one copy to mask: its envelope and its reader.
type maskedCopy struct {
	item   contracts.Envelope
	reader copyReader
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
	wanted := map[copyReader][]string{}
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
			if session != "" && session != copy.reader.session && !m.judged[copy.reader][session] {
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
			hidden, err := m.readHidden(ctx, reader, sessions)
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
func (m *copyMasks) envelopeFor(ctx context.Context, item contracts.Envelope, reader copyReader) (masked contracts.Envelope, skip bool, err error) {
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
func (m *copyMasks) mask(item contracts.Envelope, reader copyReader) (masked contracts.Envelope, skip, rewritten bool, err error) {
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

// mayHideQuery is whether a project is private, and whether a reader may not see some session:
// access.SightMayWithholdSQL over every project, which a private project or a limited member makes
// true. It reads one row however many projects there are; a deployment with none reads one row of
// nulls, which a limited member alone makes true.
var mayHideQuery = `
	select coalesce(bool_or(p.visibility = 'private'), false), bool_or(` + access.SightMayWithholdSQL("p") + `)
	from (values (1)) as deployment (one)
	left join projects p on true`

// mayHide reads once whether a reader may not see some session (mayHideQuery), and with it whether
// a project is private (copyMasks.private). With neither a private project nor a limited member,
// every reader sees every session and no copy is masked. A Deps with no store to read it from
// answers errNoSightReader, as a holder's sight does (withholdFromUnseenHolder), so no copy goes
// out unjudged.
func (m *copyMasks) mayHide(ctx context.Context) (bool, error) {
	if m.hides != nil {
		return *m.hides, nil
	}
	if m.deps.Store == nil {
		return false, errNoSightReader
	}
	var private, hides bool
	if err := m.deps.Store.Pool.QueryRow(ctx, mayHideQuery).Scan(&private, &hides); err != nil {
		return false, fmt.Errorf("read whether a project is private or a person is a limited member: %w", err)
	}
	m.private, m.hides = private, &hides
	return hides, nil
}

// readHidden is which of sessions reader may not learn of (the file's comment). sessions never
// holds a session reader itself, which prepare leaves out.
func (m *copyMasks) readHidden(ctx context.Context, reader copyReader, sessions []string) (map[string]bool, error) {
	if reader.shared {
		viewers, err := m.sharedReaders(ctx, reader.project)
		if err != nil {
			return nil, err
		}
		return unseenByAny(ctx, m.deps.Store.Pool, sessions, viewers)
	}
	return m.ownSight(ctx, reader.session, sessions)
}

// personReaders is each person of logins as the visibility argument the access clauses read
// (access.VisibilityArgument) of that person as a viewer (access.Resolve), each resolved once for
// the pass (copyMasks.people). why says who the person is to the reader, in the error of a resolve
// that fails.
func (m *copyMasks) personReaders(ctx context.Context, logins []string, why string) ([][]byte, error) {
	readers := make([][]byte, 0, len(logins))
	for _, login := range logins {
		argument, resolved := m.people[login]
		if !resolved {
			viewer, err := access.Resolve(ctx, m.deps.Store.Pool, model.BrowserActor(login))
			if err != nil {
				return nil, fmt.Errorf("resolve %s, %s: %w", login, why, err)
			}
			argument = access.VisibilityArgument(viewer)
			m.people[login] = argument
		}
		readers = append(readers, argument)
	}
	return readers, nil
}

// sharedReadersQuery is, for project $1, the projects a viewer sees who sees no private project
// but $1, and the logins of the limited members $1 lists (store.PersonSeesProjectSQL, for a person
// whose member kind is restricted).
var sharedReadersQuery = `
	select coalesce((select array_agg(seen.key order by seen.key) from projects seen
	                 where seen.visibility = 'public' or seen.key = $1), '{}'),
	       coalesce((select array_agg(limited.email order by limited.email) from people limited, projects subject
	                 where subject.key = $1 and limited.member_kind = 'restricted'
	                   and ` + store.PersonSeesProjectSQL("limited.email", "limited.member_kind", "subject") + `), '{}')`

// sharedReaders is every reader of a subject of project's that many sessions may read, as the
// visibility argument the access clauses read: a viewer who sees no private project other than
// project, and each limited member project lists, resolved as that person (personReaders).
func (m *copyMasks) sharedReaders(ctx context.Context, project string) ([][]byte, error) {
	var sees, limited []string
	if err := m.deps.Store.Pool.QueryRow(ctx, sharedReadersQuery, project).Scan(&sees, &limited); err != nil {
		return nil, fmt.Errorf("read the readers of project %s's subjects: %w", project, err)
	}
	members, err := m.personReaders(ctx, limited, "a limited member project "+project+" lists")
	if err != nil {
		return nil, err
	}
	// The open reader is resolved as access.Resolve resolves an open viewer: AnyPrivate is whether
	// any project is private (mayHide), so with none it sees every session, as such a viewer does.
	open := access.VisibilityArgument(model.Viewer{Open: true, Sees: sees, AnyPrivate: m.private})
	return append([][]byte{open}, members...), nil
}

// unseenByAnyQuery keeps, of $1 the sessions, each that a viewer of $2, a JSON array of visibility
// arguments (access.VisibilityArgument), does not see (access.SessionClause).
var unseenByAnyQuery = `
	select listed.id
	from unnest($1::text[]) as listed (id)
	where exists (
		select 1 from jsonb_array_elements($2::jsonb) as reader (viewer)
		where not ` + access.SessionClause("listed.id", "reader.viewer") + `)`

// unseenByAny is which of sessions some viewer of viewers, each a visibility argument, does not
// see, in one statement.
func unseenByAny(ctx context.Context, q access.Querier, sessions []string, viewers [][]byte) (map[string]bool, error) {
	encoded := append(append([]byte{'['}, bytes.Join(viewers, []byte{','})...), ']')
	rows, err := q.Query(ctx, unseenByAnyQuery, sessions, encoded)
	if err != nil {
		return nil, fmt.Errorf("read which sessions a copy's readers do not see: %w", err)
	}
	defer rows.Close()
	unseen := map[string]bool{}
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			return nil, fmt.Errorf("scan a session a copy's readers do not see: %w", err)
		}
		unseen[session] = true
	}
	return unseen, rows.Err()
}

// ownSight is which of sessions the session reader may not learn of on its own subject: those some
// person tied to it does not see (access.SessionClause), and, for a reader tied to nobody, those
// that acted in a private project its recorded token list (session_token_projects) does not name.
func (m *copyMasks) ownSight(ctx context.Context, reader string, sessions []string) (map[string]bool, error) {
	rows, err := m.deps.Store.Pool.Query(ctx, `select login from session_owners where session_id = $1 order by login`, reader)
	if err != nil {
		return nil, fmt.Errorf("read the persons session %s is tied to: %w", reader, err)
	}
	logins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the persons session %s is tied to: %w", reader, err)
	}
	if len(logins) == 0 {
		return m.untiedSight(ctx, reader, sessions)
	}
	viewers, err := m.personReaders(ctx, slices.Compact(logins), "a person session "+reader+" is tied to")
	if err != nil {
		return nil, err
	}
	return unseenByAny(ctx, m.deps.Store.Pool, sessions, viewers)
}

// untiedSightQuery keeps, of $1 the sessions, each that acted in a private project that $2's
// recorded token list does not name, or in any private project where $2 recorded none. The list is
// read as an array expression (coalesce), since any() over a bare subquery compares each row, a
// text[], with the key.
const untiedSightQuery = `
	select distinct acted.session_id
	from session_projects acted
	join projects hidden on hidden.key = acted.project_key and hidden.visibility = 'private'
	where acted.session_id = any($1::text[])
	  and not hidden.key = any(coalesce((select recorded.projects from session_token_projects recorded where recorded.session_id = $2), '{}'::text[]))`

// untiedSight is ownSight for a reader tied to nobody.
func (m *copyMasks) untiedSight(ctx context.Context, reader string, sessions []string) (map[string]bool, error) {
	rows, err := m.deps.Store.Pool.Query(ctx, untiedSightQuery, sessions, reader)
	if err != nil {
		return nil, fmt.Errorf("read which sessions session %s's token does not cover: %w", reader, err)
	}
	unseen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which sessions session %s's token does not cover: %w", reader, err)
	}
	hidden := make(map[string]bool, len(unseen))
	for _, session := range unseen {
		hidden[session] = true
	}
	return hidden, nil
}
