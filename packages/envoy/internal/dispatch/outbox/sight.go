package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sight.go holds the outbox's half of a session's sight (access.SessionSeesProjectClause): the
// outbox sends a session no copy of an event of a project that session may not see. It judges every
// copy bound for a session's own subject by the batch's one read of its sessions' sight
// (readLookups, lookups.sees, destinations.withheld), every role forward's holder
// (withholdUnseenHolders, withholdFromUnseenHolder) and the session a held fallback copy reaches
// (fallbackSight), each pair by the read's verdict (access.SessionSight.Verdict, sightOf). A pair
// whose verdict rests on a list of an expired listener record has the record refreshed and is read
// again first (settle), and a pair that still rests on one is judged by nothing: its copy is sent
// nothing, and its event or row backs off.

// errListenerRecordExpired is a pair's sight not judged because its verdict rests on a listener
// list and the stored listener record holds no answer that has not expired, even once the listener
// was asked again (settle).
var errListenerRecordExpired = errors.New("the stored listener record has expired and asking the listener again did not renew it, so the session's list could not be read")

// settle answers sight, one read of sessions' sight (access.ReadSessionSight), as the outbox judges
// by it, through deps's refresh of the stored listener record (Deps.RefreshListenerRecord). With no
// refresh, as this package's tests build their Deps, each pair is judged by the record as it
// stands, and no pair is held unjudged. Where a verdict of it rested on a list of a listener record
// that had expired, it runs the refresh and answers what reread reads then, in which each pair
// whose verdict still rests on a list of an expired record reads as list unread: each caller takes
// such a pair alone as a sight it could not read (errListenerRecordExpired, sightOf). A refresh
// that answers false, as cmd/dispatch's does before the API is registered, asked nothing, and sight
// is answered as it was read. Where no verdict rested on a list it asks nothing.
//
// Every caller runs it with no outbox lock or gate held (lanes.statement), holding no connection:
// the refresh may wait on the listener for the API's whole fetch bound, and the gate, the one
// statement at a time of every batch of a scan, is held around the outbox pool's statements alone.
// The refresh reads and writes the record on the API's pool under a mark of its own
// (store.ForConcurrentWorker): the batches of a scan share one mark of the one-connection-per-caller
// rule, so a statement another batch runs beside the refresh once the gate is free would otherwise
// have the refresh's statements refused (store.ErrNestedAcquire).
func settle(ctx context.Context, deps Deps, sight access.SessionSight, reread func() (access.SessionSight, error)) (access.SessionSight, error) {
	switch {
	case deps.RefreshListenerRecord == nil:
		sight.ListExpired = nil
		return sight, nil
	case len(sight.ListExpired) == 0 || !deps.RefreshListenerRecord(store.ForConcurrentWorker(ctx)):
		return sight, nil
	}
	return reread()
}

// readSight is every outbox read of which of sessions see which of projects but the batch's own
// (lookups.loadSight, lookups.settleSight): one statement on deps's pool under its gate
// (readSightOnce), judged as settle judges it, so where a verdict rested on a list of an expired
// listener record the listener is asked again, with the gate free, and the statement run once
// more. Its caller judges each pair by what it answers (sightOf).
func readSight(ctx context.Context, deps Deps, sessions, projects []string) (access.SessionSight, error) {
	read := func() (access.SessionSight, error) { return readSightOnce(ctx, deps, sessions, projects) }
	sight, err := read()
	if err == nil {
		sight, err = settle(ctx, deps, sight, read)
	}
	return sight, err
}

// readSightOnce is one read of which of sessions see which of projects (access.ReadSessionSight)
// on deps's pool, under its gate (lanes.statement).
func readSightOnce(ctx context.Context, deps Deps, sessions, projects []string) (access.SessionSight, error) {
	var sight access.SessionSight
	err := deps.lanes.statement(func() error {
		var read error
		sight, read = access.ReadSessionSight(ctx, deps.Store.Pool, sessions, projects)
		return read
	})
	return sight, err
}

// sightOf answers whether session sees project by sight, a read that answered err (readSight), by
// the read's verdict on the pair (access.SessionSight.Verdict): err where the read failed, and
// errListenerRecordExpired where the pair's verdict still rests on a list of an expired listener
// record (access.SightListUnread), each seeing nothing.
func sightOf(sight access.SessionSight, err error, session, project string) (bool, error) {
	if err != nil {
		return false, err
	}
	switch sight.Verdict(session, project) {
	case access.SightListUnread:
		return false, errListenerRecordExpired
	case access.SightSees:
		return true, nil
	}
	return false, nil
}

// readLookups is a batch's one read of what its events' destinations ask (want) that judges a
// session: its lookups (loadLookups) and its sessions' sight (lookups.loadSight), one statement
// after another with the gate held from the first to the last (lanes.statement), so no other
// batch's statement is run between two of them, and then the sight judged with the gate free
// (lookups.settleSight). A lookups read alone (loadLookups) has no sight, and its sees answers an
// error for every pair.
func readLookups(ctx context.Context, deps Deps, want *wanted) (*lookups, error) {
	var found *lookups
	if err := deps.lanes.statement(func() error {
		var err error
		if found, err = loadLookups(ctx, deps.Store.Pool, want); err != nil {
			return err
		}
		return found.loadSight(ctx, deps.Store.Pool, want)
	}); err != nil {
		return nil, err
	}
	if err := found.settleSight(ctx, deps); err != nil {
		return nil, err
	}
	return found, nil
}

// batchSight is one batch's read of which of its sessions see which of its events' projects
// (lookups.loadSight): read, of every pair of a session of sessions and a project of projects, as
// lookups.settleSight judged it, in which each pair the batch may not judge by it reads as list
// unread (errListenerRecordExpired).
type batchSight struct {
	read               access.SessionSight
	sessions, projects map[string]struct{}
}

// covers reports whether the batch's read judged the pair of sessionID and project. A batch that
// read no sight (nil) covers no pair.
func (s *batchSight) covers(sessionID, project string) bool {
	if s == nil {
		return false
	}
	_, session := s.sessions[sessionID]
	_, judged := s.projects[project]
	return session && judged
}

// sees answers from the batch's read of its sessions' sight (readLookups) by its verdict on the
// pair (sightOf). A pair that read did not cover, every pair of a lookups whose sight was never
// read (loadLookups alone), and a pair whose verdict still rests on a list of an expired listener
// record (errListenerRecordExpired) answer an error, never a verdict, so a session the outbox did
// not judge is sent nothing (destinations.withheld).
func (l *lookups) sees(sessionID, project string) (bool, error) {
	if !l.sight.covers(sessionID, project) {
		return false, fmt.Errorf("the batch read no sight of session %s for project %s", sessionID, project)
	}
	sees, err := sightOf(l.sight.read, nil, sessionID, project)
	if err != nil {
		return false, fmt.Errorf("the batch read no sight of session %s for project %s: %w", sessionID, project, err)
	}
	return sees, nil
}

// answeredSessions is every session a read of l answered, each once: the ask followers, the
// session authors of thread roots and of messages, the sessions documents credit, the sessions a
// reply's thread reaches and the sessions primary documents credit. An author that does not decode
// is left out; its event's destinations end at that read in any case (decodeAuthor).
func (l *lookups) answeredSessions() map[string]struct{} {
	sessions := map[string]struct{}{}
	for _, lists := range []map[string][]string{l.asks, l.documents, l.primaries} {
		for _, list := range lists {
			for _, sessionID := range list {
				sessions[sessionID] = struct{}{}
			}
		}
	}
	for _, recipients := range l.threads {
		for _, recipient := range recipients {
			sessions[recipient.sessionID] = struct{}{}
		}
	}
	for _, raws := range []map[string]json.RawMessage{l.roots, l.messages} {
		for _, raw := range raws {
			var author model.Actor
			if json.Unmarshal(raw, &author) == nil && author.Kind == "session" {
				sessions[author.ID] = struct{}{}
			}
		}
	}
	return sessions
}

// loadSight reads, in one statement on db, which of the sessions the batch's routes named
// (wanted.sessions) and its reads answered (answeredSessions) see which of the projects its events
// are judged against (wanted.projects), by the access package's rule (access.ReadSessionSight),
// and whether that verdict rested on a list of an expired listener record, and records what it
// read, which settleSight then judges. readLookups runs it right after loadLookups, under the same
// gate. A batch whose events name no project, or no session, reads nothing.
func (l *lookups) loadSight(ctx context.Context, db access.Querier, want *wanted) error {
	sessions := l.answeredSessions()
	maps.Copy(sessions, want.sessions)
	read, err := access.ReadSessionSight(ctx, db, slices.Sorted(maps.Keys(sessions)), slices.Sorted(maps.Keys(want.projects)))
	if err != nil {
		return err
	}
	l.sight = &batchSight{read: read, sessions: sessions, projects: want.projects}
	return nil
}

// settleSight judges the sight loadSight read as every outbox read of a sight is judged (settle),
// once the gate the lookups held is given back: where a verdict of it rested on a list of an
// expired listener record, the listener is asked again and the sight read once more, under the
// gate (readSightOnce). A record that stays expired fails no read: the batch may not judge a pair
// whose verdict rests on a list of it (sees), so that copy alone is withheld and its event backs
// off (destinations.withheld), and nothing is sent on a list it could not read. A pair whose
// verdict rests on no list is judged in the same pass.
func (l *lookups) settleSight(ctx context.Context, deps Deps) error {
	read, err := settle(ctx, deps, l.sight.read, func() (access.SessionSight, error) {
		return readSightOnce(ctx, deps, slices.Sorted(maps.Keys(l.sight.sessions)), slices.Sorted(maps.Keys(l.sight.projects)))
	})
	if err != nil {
		return err
	}
	l.sight.read = read
	return nil
}

// errNoSightReader is a role forward's holder judged with no store in Deps to read its sight from.
var errNoSightReader = errors.New("the outbox has no store to read the holder's sight from")

// heldUnseen is the skip of a role forward whose holder may not be shown the event's project.
const heldUnseen = "the role's holder does not see the event's project"

// withholdUnseenHolders judges the holder of every role forward of events that would reach one
// (resolveRoleHolders) by the rule every session's own copy is judged by (destinations.withheld,
// access.SessionSeesProjectClause): a holder that may not be shown the event's project is sent
// nothing, and the forward counts as reached (roleForward.skip), as one to the event's own actor
// does, so the event is published and the role's later events are not held back for it. The sight
// of every such holder for every such event's project is read in one statement on the outbox's
// pool, under its gate, and once more, after the listener is asked again with the gate free, where
// the verdict rested on a list of an expired listener record (readSight). A read that fails, or a
// Deps with no store, leaves each forward it would have judged pending with nothing sent
// (roleForward.err, heldStateUnresolved), backed off and resolved again, as a holder whose claim
// could not be read is, and a listener record that stays expired leaves so each forward whose
// verdict rests on a list of it alone (sightOf). A forward the event already reached, one kept
// for a role nobody holds (whose handover judges the holder it reaches, handOverKeptCopy), and one
// that sends nothing whatever is judged by nothing here (roleForward.reachesHolder), nor is an
// event that names no project (destinations.withheld).
//
// A withheld forward is logged with the event, the project, the role and the holder, at Info.
func withholdUnseenHolders(ctx context.Context, deps Deps, events []*batchEvent) {
	var judged []*destination
	var owners []*batchEvent
	holders, projects := map[string]struct{}{}, map[string]struct{}{}
	for _, event := range events {
		if event.event.Project == "" {
			continue
		}
		for index := range event.destinationsOf {
			dest := &event.destinationsOf[index]
			forward := dest.forward
			if forward == nil || !forward.reachesHolder() {
				continue
			}
			if _, reached := event.delivered[dest.subject]; reached {
				continue
			}
			judged = append(judged, dest)
			owners = append(owners, event)
			holders[forward.holder] = struct{}{}
			projects[event.event.Project] = struct{}{}
		}
	}
	if len(judged) == 0 {
		return
	}
	sight, read := access.SessionSight{}, errNoSightReader
	if deps.Store != nil {
		sight, read = readSight(ctx, deps, slices.Sorted(maps.Keys(holders)), slices.Sorted(maps.Keys(projects)))
	}
	for index, dest := range judged {
		forward, event := dest.forward, owners[index]
		sees, err := sightOf(sight, read, forward.holder, event.event.Project)
		if err != nil {
			err = fmt.Errorf("read whether the role's holder %s sees project %s: %w", forward.holder, event.event.Project, err)
		}
		forward.judgeHolderSight(sees, err, slog.Int64("event", event.event.ID), event.event.Project, dest.role)
	}
}

// judgeHolderSight records the verdict on forward's holder over project, the project of event
// that a copy for role would carry: a sight that could not be read (err, which its caller words)
// leaves the forward pending with nothing sent (roleForward.err, heldStateUnresolved), and a holder
// that does not see project skips it (heldUnseen), logged at Info.
func (forward *roleForward) judgeHolderSight(sees bool, err error, event slog.Attr, project, role string) {
	switch {
	case err != nil:
		forward.heldState = heldStateUnresolved
		forward.err = err
	case !sees:
		forward.skip = heldUnseen
		slog.Info(withheldLog, event, "project", project, "role", role, "session", forward.holder)
	}
}

// withholdFromUnseenHolder judges the holder forward names, a live holder of role that a copy of
// item would reach outside a batch's own read of its holders - the handover behind a keep
// (handOverKeptCopy) and the expiry pass's forward of a copy whose keep ended
// (keepExpiredCopiesAgain) - as withholdUnseenHolders judges a batch's forwards: a holder that may
// not be shown the project the event names (carriedProject) is sent nothing, the forward reached
// with nothing sent (heldUnseen), logged at Info; a payload whose project cannot be read, a Deps
// with no store and a sight that could not be judged leave the forward pending with nothing sent
// (heldStateUnresolved). The sight is read in one statement on the outbox's pool under its gate,
// and again after the listener is asked where the verdict rested on a list of an expired listener
// record (readSight). A forward that keeps, skips or is pending already (roleForward.reachesHolder),
// and an event that names no project, are judged by nothing here.
func withholdFromUnseenHolder(ctx context.Context, deps Deps, role string, item contracts.Envelope, forward *roleForward) {
	if !forward.reachesHolder() {
		return
	}
	project, err := carriedProject(item)
	if err == nil && project == "" {
		return
	}
	sees := false
	switch {
	case err != nil:
	case deps.Store == nil:
		err = errNoSightReader
	default:
		sight, read := readSight(ctx, deps, []string{forward.holder}, []string{project})
		sees, err = sightOf(sight, read, forward.holder, project)
	}
	if err != nil {
		err = fmt.Errorf("read whether the role's holder %s sees the project of %s: %w", forward.holder, item.EventID, err)
	}
	forward.judgeHolderSight(sees, err, slog.String("event", item.EventID), project, role)
}

// carriedProject is the project the event item carries names in its payload (model.Event.Project),
// "" for an event of no project. A payload that does not decode answers an error.
func carriedProject(item contracts.Envelope) (string, error) {
	var carried struct {
		Project string `json:"project"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &carried); err != nil {
		return "", fmt.Errorf("read the project of %s: %w", item.EventID, err)
	}
	return carried.Project, nil
}

// fallbackSight is what one fallback pass read of whether the sessions its copies reach may be
// shown their events' projects (readSight): one statement, before the pass decides any row, over
// every session whose own topic a claimed row of a judged event is bound for and every project
// those rows' events name (fallbackEvent.judged), as a batch reads its sessions' sight in one
// statement (lookups.loadSight), and one more once the listener is asked again where the verdict
// rested on a list of an expired listener record. A session the pass names only as it decides a
// row - a role destination's holder - is read then, alone, and kept for the pass's later rows. A
// read that failed answers its error to every row that asks after it, and a pair whose verdict
// still rests on a list of an expired listener record answers errListenerRecordExpired to its
// own rows alone (sightOf), each of which counts an attempt on the row and backs it off, as any
// decision that fails does. A pass none of whose events is judged reads nothing.
type fallbackSight struct {
	ctx  context.Context
	deps Deps
	read map[[2]string]pairSight
	// askedAgain is whether a read of the pass has asked the listener again (readSight), or found
	// that its refresh asked nothing (Deps.RefreshListenerRecord answering false), and still left a
	// pair unjudged: the pass's later reads then read once (readSightOnce), so a pass asks a
	// listener that does not answer at most once.
	askedAgain bool
	err        error
}

// pairSight is what a read answered of one pair of a session and a project (sightOf).
type pairSight struct {
	sees bool
	err  error
}

// newFallbackSight is the pass's fallbackSight, the own sessions of its rows of judged events
// read.
func newFallbackSight(ctx context.Context, deps Deps, copies []fallbackCopy, events map[int64]fallbackEvent) *fallbackSight {
	sight := &fallbackSight{ctx: ctx, deps: deps, read: map[[2]string]pairSight{}}
	sessions, projects := map[string]struct{}{}, map[string]struct{}{}
	for _, held := range copies {
		event, found := events[held.eventID]
		session, ofASession := strings.CutPrefix(held.destination, contracts.AgentTopicPrefix)
		if !found || !ofASession || !event.judged() {
			continue
		}
		sessions[session] = struct{}{}
		projects[event.event.Project] = struct{}{}
	}
	sight.load(slices.Sorted(maps.Keys(sessions)), slices.Sorted(maps.Keys(projects)))
	return sight
}

// load reads the sight of every session of sessions for every project of projects (readSight, or
// readSightOnce once the pass has asked the listener again), and keeps what it answered of every
// pair it read.
func (s *fallbackSight) load(sessions, projects []string) {
	if len(sessions) == 0 || len(projects) == 0 || s.err != nil {
		return
	}
	read := readSight
	if s.askedAgain {
		read = readSightOnce
	}
	seen, err := read(s.ctx, s.deps, sessions, projects)
	if err != nil {
		s.err = err
		return
	}
	s.askedAgain = s.askedAgain || len(seen.ListExpired) > 0
	for _, session := range sessions {
		for _, project := range projects {
			sees, err := sightOf(seen, nil, session, project)
			s.read[[2]string{session, project}] = pairSight{sees: sees, err: err}
		}
	}
}

// sees answers whether session may be shown project's events, reading the pair alone where the
// pass has not read it yet.
func (s *fallbackSight) sees(session, project string) (bool, error) {
	pair := [2]string{session, project}
	if _, read := s.read[pair]; !read {
		s.load([]string{session}, []string{project})
		if s.err != nil {
			return false, s.err
		}
	}
	seen := s.read[pair]
	return seen.sees, seen.err
}
