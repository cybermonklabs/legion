package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lookup answers the reads an event's destinations depend on: an ask's followers in the order they
// joined, a comment's thread root's author, a message's author, the sessions a document credits,
// the sessions a person's reply under a comment reaches and where the read found each
// (loadCommentRecipients, threadRecipient), the sessions an issue's primary document credits
// (loadPrimaryDocumentAuthors), what a new comment's mentions did (mentionDeliveries), which of a
// comment's mentions failed (mentionFallbackKeys), and whether a session may be shown a project's
// event (sees). A comment or message that does not exist answers no author, found false.
type lookup interface {
	followers(askID string) ([]string, error)
	rootCommentAuthor(commentID string) (model.Actor, bool, error)
	messageAuthor(messageID string) (model.Actor, bool, error)
	documentAuthors(artifactID string) ([]string, error)
	commentRecipients(commentID string) ([]threadRecipient, error)
	primaryDocumentAuthors(issueKey string) ([]string, error)
	mentionDeliveries(commentID string) (mentionDeliveries, error)
	// mentionFallbackKeys answers the failed mentions of one comment alone
	// (mentionDeliveries.fallbackKeys, keyed by session), which is all a comment's edit asks of
	// its mentions: whether the session a document credits was named by the comment and never
	// reached by that mention (addAuthorRoutes). It adds no reading of that comment anywhere
	// else: a comment only an edit asked for is left out of the batch's readings
	// (lookups.editOnly, lookups.readings).
	mentionFallbackKeys(commentID string) (map[string]string, error)
	// threadLeaves answers the sessions whose leave of the thread commentID is in stands
	// (loadThreadLeaves), which every route a reply reaches a session by asks (threadLeave).
	threadLeaves(commentID string) ([]string, error)
	// judgedBy names the project an event's destinations are judged against
	// (destinations.withheld), so the batch reads that project's sight for every session its
	// lookups answer as well as for the sessions its routes name (lookups.loadSight).
	judgedBy(project string)
	// sees answers whether sessionID may be sent an event of project on its own subject
	// (access.SessionSeesProjectClause). A pair the batch did not judge is an error, never an
	// answer.
	sees(sessionID, project string) (bool, error)
}

// ListenerRefresh is the API's refresh of the stored listener record (route_roster), which every
// outbox read of a session's sight runs where a verdict depended on a list of a record that had
// expired, before it reads the sight again (settle): a list decides which private projects a
// session is shown (access.SightListSQL), and a record past its expires_at lists nothing.
// cmd/dispatch builds the outbox before it registers the API, so it gives the outbox an empty one
// and binds the API's refresh into it once the API is registered (Bind). Until then it refreshes
// nothing, and a pair whose verdict depends on a list of an expired record is not judged: that
// destination is sent nothing and its event backs off, as when the listener does not answer. A
// Deps with none, as this package's tests build theirs, refreshes nothing and judges each pair by
// the record as it stands.
type ListenerRefresh struct {
	bound atomic.Pointer[func(context.Context)]
}

// Bind sets refresh, which asks the listener again and stores its answer for every process: the
// API's own (api.Background's RefreshListenerRecord).
func (l *ListenerRefresh) Bind(refresh func(context.Context)) {
	l.bound.Store(&refresh)
}

// errListenerRecordExpired is a pair's sight not judged because its verdict depends on a listener
// list and the stored listener record holds no answer that has not expired, even once the listener
// was asked again (ListenerRefresh.settle).
var errListenerRecordExpired = errors.New("the stored listener record has expired and asking the listener again did not renew it, so the session's list could not be read")

// settle answers sight, one read of sessions' sight (access.ReadSessionSight), as the outbox judges
// by it. Where a verdict of it depended on a list of a listener record that had expired, it runs
// the bound refresh (askAgain) and answers what reread reads then, whose ListExpired holds each
// pair whose verdict still depends on a list of an expired record: each caller takes such a pair
// alone as a sight it could not read (errListenerRecordExpired, sightOf). Where no verdict depended
// on a list it asks nothing. A nil ListenerRefresh answers sight with no pair held unjudged; one
// not bound yet asks nothing and answers sight as it was read.
func (l *ListenerRefresh) settle(ctx context.Context, sight access.SessionSight, reread func() (access.SessionSight, error)) (access.SessionSight, error) {
	if l == nil {
		sight.ListExpired = nil
		return sight, nil
	}
	if len(sight.ListExpired) == 0 || !l.askAgain(ctx) {
		return sight, nil
	}
	return reread()
}

// askAgain runs the bound refresh, and reports false, running nothing, before Bind. Every caller
// runs it with no outbox lock or gate held (lanes.statement), holding no connection: the refresh
// may wait on the listener for the API's whole fetch bound, and the gate, the one statement at a
// time of every batch of a scan, is held around the outbox pool's statements alone. The refresh
// reads and writes the record on the API's pool under a mark of its own
// (store.ForConcurrentWorker): the batches of a scan share one mark of the one-connection-per-caller
// rule, so a statement another batch runs beside the refresh once the gate is free would otherwise
// have the refresh's statements refused (store.ErrNestedAcquire).
func (l *ListenerRefresh) askAgain(ctx context.Context) bool {
	refresh := l.bound.Load()
	if refresh == nil {
		return false
	}
	(*refresh)(store.ForConcurrentWorker(ctx))
	return true
}

// readSight is every outbox read of which of sessions see which of projects but the batch's own
// (lookups.loadSight, lookups.settleSight): one statement on deps's pool under its gate
// (readSightOnce), judged as settle judges it, so where a verdict depended on a list of an expired
// listener record the listener is asked again, with the gate free, and the statement run once
// more. Its caller judges each pair by what it answers (sightOf).
func readSight(ctx context.Context, deps Deps, sessions, projects []string) (access.SessionSight, error) {
	read := func() (access.SessionSight, error) { return readSightOnce(ctx, deps, sessions, projects) }
	sight, err := read()
	if err == nil {
		sight, err = deps.ListenerRefresh.settle(ctx, sight, read)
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

// sightOf answers whether session sees project by sight, a read that answered err (readSight):
// err where the read failed, and errListenerRecordExpired where that pair's verdict still depends
// on a list of an expired listener record (access.SessionSight.ListExpired), each seeing nothing.
func sightOf(sight access.SessionSight, err error, session, project string) (bool, error) {
	switch {
	case err != nil:
		return false, err
	case sight.ListExpired[project][session]:
		return false, errListenerRecordExpired
	}
	return sight.Sees[project][session], nil
}

// wanted is the lookup a batch's first pass over its events runs: it answers nothing and records
// every id asked for, so that the batch reads each kind once (loadLookups). An event's destinations
// ask for the same ids whatever the answers are, so a second pass over resolved lookups asks for
// exactly these. editMentions holds the comments only mentionFallbackKeys asked for, which the
// batch reads in the same statements as mentions and leaves out of its readings
// (lookups.editOnly). sessions and projects are the sessions the routes named and the projects
// the events are judged against, whose sight the batch reads (lookups.loadSight); sees answers
// every session seen, so the first pass asks for every destination the second may.
type wanted struct {
	asks, comments, messages, documents, threads, issues, mentions, editMentions, leaves map[string]struct{}
	sessions, projects                                                                   map[string]struct{}
}

func newWanted() *wanted {
	return &wanted{
		asks: map[string]struct{}{}, comments: map[string]struct{}{},
		messages: map[string]struct{}{}, documents: map[string]struct{}{},
		threads: map[string]struct{}{}, issues: map[string]struct{}{}, mentions: map[string]struct{}{},
		editMentions: map[string]struct{}{}, leaves: map[string]struct{}{},
		sessions: map[string]struct{}{}, projects: map[string]struct{}{},
	}
}

func (w *wanted) followers(askID string) ([]string, error) {
	w.asks[askID] = struct{}{}
	return nil, nil
}

func (w *wanted) rootCommentAuthor(commentID string) (model.Actor, bool, error) {
	w.comments[commentID] = struct{}{}
	return model.Actor{}, false, nil
}

func (w *wanted) messageAuthor(messageID string) (model.Actor, bool, error) {
	w.messages[messageID] = struct{}{}
	return model.Actor{}, false, nil
}

func (w *wanted) documentAuthors(artifactID string) ([]string, error) {
	w.documents[artifactID] = struct{}{}
	return nil, nil
}

func (w *wanted) commentRecipients(commentID string) ([]threadRecipient, error) {
	w.threads[commentID] = struct{}{}
	return nil, nil
}

func (w *wanted) primaryDocumentAuthors(issueKey string) ([]string, error) {
	w.issues[issueKey] = struct{}{}
	return nil, nil
}

func (w *wanted) mentionDeliveries(commentID string) (mentionDeliveries, error) {
	w.mentions[commentID] = struct{}{}
	return mentionDeliveries{}, nil
}

func (w *wanted) mentionFallbackKeys(commentID string) (map[string]string, error) {
	w.editMentions[commentID] = struct{}{}
	return nil, nil
}

func (w *wanted) threadLeaves(commentID string) ([]string, error) {
	w.leaves[commentID] = struct{}{}
	return nil, nil
}

func (w *wanted) judgedBy(project string) {
	w.projects[project] = struct{}{}
}

func (w *wanted) sees(sessionID, project string) (bool, error) {
	w.sessions[sessionID] = struct{}{}
	w.projects[project] = struct{}{}
	return true, nil
}

// unansweredRecipients is a recipient read - the sessions a reply under a comment reaches, the
// sessions an issue's primary document credits, the sessions a document credits - that an event's
// destinations needed and whose read of its id failed (loadRecipients). The event's list ends
// there (eventDestinations), so it names none of the sessions the read would have added, and
// planChains holds its owner's later events back from every session key the list neither names nor
// the event already reached or refused (batchEvent.incomplete).
type unansweredRecipients struct{ err error }

func (e *unansweredRecipients) Error() string { return e.err.Error() }

func (e *unansweredRecipients) Unwrap() error { return e.err }

// lookups is what a batch read for the ids its events asked for (loadLookups). Each map of a uuid
// kind is keyed by the id's canonical form (canonicalID), as every read keys its rows, and
// primaries by the issue's key. failed holds each id no read answers - an id that is no uuid,
// which the column it is read from refuses (validIDs; a thread's is not failed but has no entry),
// or an id whose recipient read failed (loadRecipients) - keyed by its kind and that same key,
// with the error the event's destinations then report. sight is what the batch read of its
// sessions' sight (loadSight), as settleSight judged it, and nil before that read.
type lookups struct {
	asks      map[string][]string
	roots     map[string]json.RawMessage
	messages  map[string]json.RawMessage
	documents map[string][]string
	threads   map[string][]threadRecipient
	primaries map[string][]string
	mentions  map[string]mentionDeliveries
	leaves    map[string][]string
	// editOnly names each comment only an edit asked for (wanted.editMentions): its reading is
	// read and kept whole like every other, and readings leaves it out.
	editOnly map[string]struct{}
	failed   map[string]error
	sight    *batchSight
}

// batchSight is one batch's read of which of its sessions see which of its events' projects
// (lookups.loadSight): read, of every pair of a session of sessions and a project of projects, as
// lookups.settleSight judged it, whose ListExpired holds, for each project, the sessions the batch
// may not judge by it (errListenerRecordExpired).
type batchSight struct {
	read               access.SessionSight
	sessions, projects map[string]struct{}
}

func (l *lookups) followers(askID string) ([]string, error) {
	id := canonicalID(askID)
	if err := l.failed["ask:"+id]; err != nil {
		return nil, err
	}
	return l.asks[id], nil
}

func (l *lookups) rootCommentAuthor(commentID string) (model.Actor, bool, error) {
	id := canonicalID(commentID)
	if err := l.failed["comment:"+id]; err != nil {
		return model.Actor{}, false, err
	}
	root, ok := l.roots[id]
	if !ok {
		return model.Actor{}, false, nil
	}
	return decodeAuthor(root, "comment", commentID)
}

func (l *lookups) messageAuthor(messageID string) (model.Actor, bool, error) {
	id := canonicalID(messageID)
	if err := l.failed["message:"+id]; err != nil {
		return model.Actor{}, false, err
	}
	author, ok := l.messages[id]
	if !ok {
		return model.Actor{}, false, nil
	}
	return decodeAuthor(author, "message", messageID)
}

func (l *lookups) documentAuthors(artifactID string) ([]string, error) {
	id := canonicalID(artifactID)
	if err := l.failed["document:"+id]; err != nil {
		return nil, err
	}
	return l.documents[id], nil
}

func (l *lookups) commentRecipients(commentID string) ([]threadRecipient, error) {
	id := canonicalID(commentID)
	if err := l.failed["thread:"+id]; err != nil {
		return nil, err
	}
	return l.threads[id], nil
}

func (l *lookups) primaryDocumentAuthors(issueKey string) ([]string, error) {
	if err := l.failed["issue:"+issueKey]; err != nil {
		return nil, err
	}
	return l.primaries[issueKey], nil
}

func (l *lookups) mentionDeliveries(commentID string) (mentionDeliveries, error) {
	id := canonicalID(commentID)
	if err := l.failed["mention:"+id]; err != nil {
		return mentionDeliveries{}, err
	}
	return l.mentions[id], nil
}

func (l *lookups) mentionFallbackKeys(commentID string) (map[string]string, error) {
	id := canonicalID(commentID)
	if err := l.failed["mention:"+id]; err != nil {
		return nil, err
	}
	return l.mentions[id].fallbackKeys, nil
}

func (l *lookups) threadLeaves(commentID string) ([]string, error) {
	id := canonicalID(commentID)
	if err := l.failed["leave:"+id]; err != nil {
		return nil, err
	}
	return l.leaves[id], nil
}

func (l *lookups) judgedBy(string) {}

// sees answers from the batch's read of its sessions' sight (loadSight, settleSight). A pair that
// read did not cover, and one whose verdict still depends on a list of an expired listener record
// (errListenerRecordExpired), answer an error, never a verdict. Before that read every session is
// seen, as the first pass (wanted) answers it: resolveDestinations reads the sight before the pass
// that acts on an answer, and a lookups read alone (loadLookups), as this package's tests read
// one event's, judges no session.
func (l *lookups) sees(sessionID, project string) (bool, error) {
	if l.sight == nil {
		return true, nil
	}
	_, session := l.sight.sessions[sessionID]
	_, judged := l.sight.projects[project]
	switch {
	case !session || !judged:
		return false, fmt.Errorf("the batch read no sight of session %s for project %s", sessionID, project)
	case l.sight.read.ListExpired[project][sessionID]:
		return false, fmt.Errorf("the batch read no sight of session %s for project %s: %w", sessionID, project, errListenerRecordExpired)
	}
	return l.sight.read.Sees[project][sessionID], nil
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
// and whether that verdict depended on a list of an expired listener record, and records what it
// read, which settleSight then judges. resolveDestinations runs it right after loadLookups, under
// the same gate. A batch whose events name no project, or no session, reads nothing.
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

// settleSight judges the sight loadSight read as every outbox read of a sight is judged
// (ListenerRefresh.settle), once the gate the lookups held is given back: where a verdict of it
// depended on a list of an expired listener record, the listener is asked again and the sight read
// once more, under the gate (readSightOnce). A record that stays expired fails no read: the batch
// may not judge a pair whose verdict depends on a list of it (sees), so that copy alone is
// withheld and its event backs off (destinations.withheld), and nothing is sent on a list it could
// not read. A pair whose verdict depends on no list is judged in the same pass.
func (l *lookups) settleSight(ctx context.Context, deps Deps) error {
	read, err := deps.ListenerRefresh.settle(ctx, l.sight.read, func() (access.SessionSight, error) {
		return readSightOnce(ctx, deps, slices.Sorted(maps.Keys(l.sight.sessions)), slices.Sorted(maps.Keys(l.sight.projects)))
	})
	if err != nil {
		return err
	}
	l.sight.read = read
	return nil
}

// readings is what the batch read of each comment's mentions, in no order: what the holders of
// the roles their unpinned attempts target are resolved for (resolveUnpinnedRoleMentions). The
// reading of a comment only an edit asked for is left out (editOnly): the edit asks which of its
// comment's mentions failed and nothing else, so the batch's readings stay the readings of its
// new comments. This is the one place that rule is applied; every reader of a reading points
// here.
func (l *lookups) readings() []mentionDeliveries {
	readings := make([]mentionDeliveries, 0, len(l.mentions))
	for id, deliveries := range l.mentions {
		if _, editOnly := l.editOnly[id]; editOnly {
			continue
		}
		readings = append(readings, deliveries)
	}
	return readings
}

func decodeAuthor(raw []byte, kind, id string) (model.Actor, bool, error) {
	var author model.Actor
	if err := json.Unmarshal(raw, &author); err != nil {
		return model.Actor{}, false, fmt.Errorf("decode %s author %q: %w", kind, id, err)
	}
	return author, true, nil
}

// queryer is the read surface loadLookups needs of the outbox's pool.
type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// loadLookups reads what want asks for, one statement per kind that asks anything, so a batch costs
// at most nine reads however many events it holds: ask followers, thread root authors, message
// authors, document credits (loadDocumentSessionAuthors), mention deliveries and the fallback
// copies that own a destination of one (loadMentionDeliveries, two statements), comment recipients
// (loadCommentRecipients), primary document authors (loadPrimaryDocumentAuthors) and the leaves of
// the batch's threads (loadThreadLeaves). Each read is
// the per-id read the outbox made before, over a set of ids: the same rows, in the same order for
// each id. Every kind but the issues' is a uuid, read and answered in its canonical form
// (validIDs, canonicalID); an id that is no uuid is never sent to Postgres, which would refuse the
// whole statement over it, and is recorded failed, as the per-id read failed on it before - but a
// reply's reply_to, which then names no thread, has no recipients and fails nothing. The mention
// read is of two sets of comments at once - the new comments whose destinations read what their
// mentions did (wanted.mentions) and the comments whose edits ask which of their mentions failed
// (wanted.editMentions, mentionFallbackKeys) - so it costs its two statements whatever either set
// holds, and the reading of a comment only an edit asked for is left out of the batch's readings
// (editOnlyIDs, lookups.readings).
//
// A read of ask followers, thread root authors, message authors or mention deliveries that fails
// fails the batch, which is then left unrecorded and read again. A recipient read - document
// credits, comment recipients, primary document authors or thread leaves - that Postgres refuses
// is run again
// over halves of its ids until each refused row is run alone (loadRecipients), and an id whose own
// run fails fails only the events that asked it: each such event's destinations end at the step
// that needed it, after its owner topic, route and claimant (eventDestinations), the event's
// owner's later events are held back from every session key its list neither names nor the event
// already reached or refused (planChains), and the batch's other events, those that asked the same
// statement for other ids among them, are untouched. So a row no recipient read can take - a
// credit list jsonb_array_elements refuses - backs off the events that read it and holds back
// their owners' later session copies, and nothing else. A recipient read that fails for the stop
// or for the connection fails every event that asked it, as each run alone would.
func loadLookups(ctx context.Context, db queryer, want *wanted) (*lookups, error) {
	found := &lookups{
		asks: map[string][]string{}, roots: map[string]json.RawMessage{},
		messages: map[string]json.RawMessage{}, documents: map[string][]string{},
		threads: map[string][]threadRecipient{}, primaries: map[string][]string{},
		mentions: map[string]mentionDeliveries{}, leaves: map[string][]string{},
		failed: map[string]error{},
	}
	asks := validIDs(want.asks, "ask", "load followers of ask %q", found.failed)
	comments := validIDs(want.comments, "comment", "load root comment author %q", found.failed)
	messages := validIDs(want.messages, "message", "load message author %q", found.failed)
	documents := validIDs(want.documents, "document", "load document %q session authors", found.failed)
	mentions := validIDs(want.mentions, "mention", "load mention deliveries of comment %q", found.failed)
	editMentions := validIDs(want.editMentions, "mention", "load mention deliveries of comment %q", found.failed)
	threads := validIDs(want.threads, "thread", "", found.failed)
	leaves := validIDs(want.leaves, "leave", "", found.failed)
	issues := slices.Sorted(maps.Keys(want.issues))
	if err := loadFollowers(ctx, db, asks, found); err != nil {
		return nil, err
	}
	if err := loadRootCommentAuthors(ctx, db, comments, found); err != nil {
		return nil, err
	}
	if err := loadMessageAuthors(ctx, db, messages, found); err != nil {
		return nil, err
	}
	_ = loadRecipients(ctx, db, loadDocumentSessionAuthors, documents, "document", found.documents, found.failed)
	found.editOnly = editOnlyIDs(mentions, editMentions)
	if err := loadMentionDeliveries(ctx, db, mergedIDs(mentions, editMentions), found); err != nil {
		return nil, err
	}
	_ = loadRecipients(ctx, db, loadThreadLeaves, leaves, "leave", found.leaves, found.failed)
	_ = loadRecipients(ctx, db, loadCommentRecipients, threads, "thread", found.threads, found.failed)
	_ = loadRecipients(ctx, db, loadPrimaryDocumentAuthors, issues, "issue", found.primaries, found.failed)
	return found, nil
}

// mergedIDs is the ids of both lists, sorted and each once, as validIDs answers each: the one
// list loadMentionDeliveries reads for a batch's new comments and for the comments its edits ask
// the failed mentions of, which costs the two statements of that read whatever either list holds.
func mergedIDs(ids, more []string) []string {
	both := slices.Concat(ids, more)
	slices.Sort(both)
	return slices.Compact(both)
}

// editOnlyIDs names each comment of editMentions that mentions does not hold: a comment the batch
// read only because an edit asked which of its mentions failed. Its reading is read and kept
// whole, like every other, and the batch's readings leave it out (lookups.readings). Both lists
// are sorted (validIDs).
func editOnlyIDs(mentions, editMentions []string) map[string]struct{} {
	editOnly := make(map[string]struct{}, len(editMentions))
	for _, id := range editMentions {
		if _, both := slices.BinarySearch(mentions, id); !both {
			editOnly[id] = struct{}{}
		}
	}
	return editOnly
}

// validIDs returns the canonical form (canonicalID) of every id of set that is a uuid, sorted and
// each once. Every other id is recorded in failed under kind, with the error format names it by -
// except a thread's, the reply_to of a reply, which commentRecipients and threadLeaves both read:
// one that is no uuid replies under no comment, so its thread reaches no session and nobody left
// it, and it is neither read nor failed (both answer it no session and no error, and the reply
// holds nothing back). format is unused for those two kinds.
func validIDs(set map[string]struct{}, kind, format string, failed map[string]error) []string {
	canonical := map[string]struct{}{}
	for id := range set {
		parsed, err := uuid.Parse(id)
		if err != nil {
			if kind != "thread" && kind != "leave" {
				failed[kind+":"+id] = fmt.Errorf(format+": not a uuid: %w", id, err)
			}
			continue
		}
		canonical[parsed.String()] = struct{}{}
	}
	return slices.Sorted(maps.Keys(canonical))
}

// canonicalID is the key a lookup of a uuid kind answers id under: the canonical text of a uuid,
// which is what uuid::text writes and so what every read keys its rows by, or id itself when it is
// no uuid, which validIDs records failed under, or, for a thread, leaves with no entry.
func canonicalID(id string) string {
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
}

// recipientRead is a recipient read - loadDocumentSessionAuthors, loadCommentRecipients or
// loadPrimaryDocumentAuthors: one statement over ids, answering each id's recipients keyed by it.
// T is what the read says of each recipient: a session id for the document reads, and the session
// id with where the read found it for the comment recipients (threadRecipient).
type recipientRead[T any] func(ctx context.Context, db queryer, ids []string) (map[string][]T, error)

// loadRecipients runs read over ids in one statement and adds each id's sessions to into. A
// statement Postgres refuses (refusedStatement) - over a row of one id no read can take, a credit
// list jsonb_array_elements refuses - names no id, so its ids are run again in halves, each half
// the same way, recursing only into a half Postgres refuses, until each refused row is run alone:
// an id in a run that answers gets its sessions, and one whose own run Postgres refuses is recorded
// failed (failRecipients) with that run's error. So one id's row fails only the events that asked
// that id, whichever owners asked the statement's other ids, and costs about 2*log2(len(ids)) more
// statements. A run that fails otherwise - ctx ended, or the connection was lost, refused or never
// made - would fail every later run alike, so it records its ids failed with its error, runs
// nothing more, and returns the error, on which each run it was a half of records its own ids not
// yet run failed too and returns it in turn: every id not yet run is recorded failed, which
// releases the events when the error is the stop (batchEvent.resolveLost). The error the outermost
// run returns leaves nothing to record, and loadLookups drops it.
func loadRecipients[T any](ctx context.Context, db queryer, read recipientRead[T], ids []string, kind string, into map[string][]T, failed map[string]error) error {
	recipients, err := read(ctx, db, ids)
	switch {
	case err == nil:
		maps.Copy(into, recipients)
		return nil
	case !refusedStatement(ctx, err):
		failRecipients(ids, kind, err, failed)
		return err
	case len(ids) == 1:
		failRecipients(ids, kind, err, failed)
		return nil
	}
	for start, end := 0, len(ids)/2; start < len(ids); start, end = end, len(ids) {
		if err := loadRecipients(ctx, db, read, ids[start:end], kind, into, failed); err != nil {
			failRecipients(ids[end:], kind, err, failed)
			return err
		}
	}
	return nil
}

// serverClasses are the SQLSTATE classes of a failure of the server or the connection rather than
// of the rows a statement read: 08 connection exception, 40 transaction rollback, 53 insufficient
// resources (too_many_connections among them), 57 operator intervention (admin_shutdown 57P01,
// which a failover ends a live connection with, and cannot_connect_now 57P03) and 58 system error.
// A run of the statement over any of its ids may meet one.
var serverClasses = []string{"08", "40", "53", "57", "58"}

// refusedStatement reports whether err is Postgres refusing a statement it ran over the rows it
// read, while ctx is still live: a *pgconn.PgError of a class serverClasses does not name, which a
// run over fewer ids may not meet. ctx ending is not; nor is a connection Postgres refused
// (*pgconn.ConnectError, which carries the server's own error, too_many_connections or
// cannot_connect_now, as a PgError), nor an error of a class serverClasses names: each would fail
// every run alike.
func refusedStatement(ctx context.Context, err error) bool {
	var connect *pgconn.ConnectError
	var refused *pgconn.PgError
	if ctx.Err() != nil || errors.As(err, &connect) || !errors.As(err, &refused) {
		return false
	}
	return !slices.ContainsFunc(serverClasses, func(class string) bool { return strings.HasPrefix(refused.Code, class) })
}

// failRecipients records err, a recipient read of ids that failed - document credits, comment
// recipients or primary document authors - against every id of ids under kind, as unanswered
// recipients: every event that asked one of those ids carries the failure, and no other event
// does.
func failRecipients(ids []string, kind string, err error, failed map[string]error) {
	unanswered := &unansweredRecipients{err: err}
	for _, id := range ids {
		failed[kind+":"+id] = unanswered
	}
}

// loadFollowers reads the followers of every ask in ids, each ask's in the order they joined (the
// order asks.Followers reads them in).
func loadFollowers(ctx context.Context, db queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		select ask_id::text, session_id from ask_followers
		where ask_id = any($1::text[]::uuid[])
		order by ask_id, since, session_id
	`, ids)
	if err != nil {
		return fmt.Errorf("load the batch's ask followers: %w", err)
	}
	var askID, sessionID string
	_, err = pgx.ForEachRow(rows, []any{&askID, &sessionID}, func() error {
		found.asks[askID] = append(found.asks[askID], sessionID)
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the batch's ask followers: %w", err)
	}
	return nil
}

// loadRootCommentAuthors reads, for every comment in ids, its thread root's author: the walk up its
// reply_to chain to the comment humans reply under. comments.reply_to has no acyclicity
// constraint, so the walk unions on the visited row and stops at maxCommentThreadDepth: a cycle
// then finds no reply_to-is-null row and reports no root rather than spinning.
func loadRootCommentAuthors(ctx context.Context, db queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		with recursive chain as (
			select id as start, id, reply_to, author, 0 as depth
			from comments where id = any($1::text[]::uuid[])
			union
			select h.start, c.id, c.reply_to, c.author, h.depth + 1
			from comments c join chain h on c.id = h.reply_to
			where h.depth < $2
		)
		select start::text, author
		from chain
		where reply_to is null
		order by start, depth
	`, ids, maxCommentThreadDepth)
	if err != nil {
		return fmt.Errorf("load the batch's root comment authors: %w", err)
	}
	var start string
	var author []byte
	_, err = pgx.ForEachRow(rows, []any{&start, &author}, func() error {
		if _, ok := found.roots[start]; !ok {
			found.roots[start] = json.RawMessage(slices.Clone(author))
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the batch's root comment authors: %w", err)
	}
	return nil
}

// threadLeavesQuery is loadThreadLeaves' one statement. $1 is the comment ids, $2
// maxCommentThreadDepth. The walk up (up) finds each comment's thread root, as
// commentRecipientsQuery's does, and a leave is a session's choice recorded on that root
// (comment_thread_follows, the DELETE of /api/v1/comments/{id}/followers/{session_id}) that no
// comment of the session in the thread, read down from the root to the same depth, is later than:
// such a comment rejoins the thread, as a reply to an ask follows the ask. The two times are
// written on one clock (clock_timestamp()), and a tie keeps the leave, as the API reads it
// (threadFollowState.leaveStands). It reads no document credit, so no row a credit read refuses
// can fail it.
const threadLeavesQuery = `
	with recursive
	up as (
		select c.id as key, c.id, c.reply_to, 0 as depth
		from comments c
		where c.id = any($1::uuid[])
		union
		select u.key, c.id, c.reply_to, u.depth + 1
		from up u
		join comments c on c.id = u.reply_to
		where u.depth < $2
	),
	left_thread as (
		select u.key, u.id as root, f.session_id, f.since
		from up u
		join comment_thread_follows f on f.comment_id = u.id and not f.follows
		where u.reply_to is null
	)
	select l.key::text, l.session_id
	from left_thread l
	where not exists (
		with recursive below as (
			select l.root as id, 0 as depth
			union
			select c.id, b.depth + 1
			from below b
			join comments c on c.reply_to = b.id
			where b.depth < $2
		)
		select 1
		from below b
		join comments c on c.id = b.id
		where c.author->>'kind' = 'session' and c.author->>'id' = l.session_id
		  and c.created_at > l.since
	)
	order by 1, 2
`

// loadThreadLeaves reads, in one statement for a whole batch (or for half of a refused one's ids,
// when loadRecipients runs it again in halves), the sessions whose leave of the thread of each
// comment in ids stands (threadLeavesQuery), keyed by that comment's id. ids are canonical uuids
// (validIDs): an id that is no uuid names no thread and has no entry. It is run as a recipient read
// is (loadRecipients), so a stop that cancels it releases the events that asked it rather than
// failing the batch.
func loadThreadLeaves(ctx context.Context, db queryer, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load the batch's thread leaves", threadLeavesQuery, ids, maxCommentThreadDepth)
}

// loadMessageAuthors reads the author of every message in ids.
func loadMessageAuthors(ctx context.Context, db queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `select id::text, author from messages where id = any($1::text[]::uuid[])`, ids)
	if err != nil {
		return fmt.Errorf("load the batch's message authors: %w", err)
	}
	var id string
	var author []byte
	_, err = pgx.ForEachRow(rows, []any{&id, &author}, func() error {
		found.messages[id] = json.RawMessage(slices.Clone(author))
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the batch's message authors: %w", err)
	}
	return nil
}

// documentSessionAuthorsQuery is loadDocumentSessionAuthors' one statement. $1 is the artifact ids.
const documentSessionAuthorsQuery = `
	with documents as (
		select id as key, id as artifact_id
		from unnest($1::text[]::uuid[]) as id
	),
	credited as (` + documentCreditsSQL + `)
	select key::text, author->>'id'
	from credited
	where ` + sessionCreditSQL + `
	group by key, author->>'id'
	order by key, min(rank)
`

// loadDocumentSessionAuthors lists, for every artifact in ids that is a document, the sessions it
// credits (documentCreditsSQL), keyed by the artifact's id: the one that created it and every one
// a version lists, each once and in the order the document first credits it, its creator first.
// People, and session credits with no id, are left out (sessionCreditSQL). An artifact that is no
// document, or has no row, has no entry.
func loadDocumentSessionAuthors(ctx context.Context, db queryer, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load document session authors", documentSessionAuthorsQuery, ids)
}

// mentionDeliveryQuery groups every comment's mention attempts by the session each counts under
// (model.MentionSessionSQL) and by its target, and reports of each group the mode the comment
// recorded on that mention, whether the listener took an attempt (sent, or queued for a session
// that is not running, which reaches it when it runs again: model.DeliveryTakenStatesSQL), is past
// the lease a send is waited out for (model.MentionResumedSQL), is live (model.MentionLiveSQL), is
// abandoned (model.MentionAbandonedSQL), whether any attempt of it failed or is abandoned
// (mentionDeliveries.fallbackKeys; that flag and the sent one together say whether the group has
// settled at all, which is what mentionDeliveries.settledKeys holds a key for), and whether an
// attempt of it still owed a send was created more than the bound a role route's forward waits
// an unnamed mention out for ago (unnamedForwardBound, unpinnedRoleMentions.record). That last
// one is read of every group and carried by the unpinned ones alone: the attempts of a session
// the reading can name decide their copies by their state, and the state of one past this bound
// is mentionResending whichever side of it the attempt is. What mode those
// attempts went in does not matter: every attempt of one mention sends under the mention's own
// key (model.CommentMentionIdempotencyKey),
// so the mode comes from comment_mentions - one row per (comment, target), which is what makes
// min() of it that row's mode - and never from the attempts themselves. Every attempt is opened
// under that row (claimCommentDeliveryAttempt in internal/dispatch/api), so the mention's mode
// is there for every attempt a comment's own write recorded; the join is an outer one all the
// same, and an attempt with no mention row beside it is read under its own mode. What this
// reading decides is what the outbox holds back while a send is live, and an attempt dropped
// from it is a send the outbox publishes a copy beside, which is the one outcome every rule
// here exists to stop.
var mentionDeliveryQuery = `
	select d.comment_id::text,
	       ` + model.MentionSessionSQL("d") + `,
	       d.target,
	       coalesce(min(m.delivery), min(d.delivery)),
	       bool_or(d.state in ` + model.DeliveryTakenStatesSQL + `),
	       bool_or(d.state = 'pending' and ` + model.MentionResumedSQL("d") + `),
	       bool_or(d.state = 'pending' and ` + model.MentionLiveSQL("d") + `),
	       bool_or(d.state = 'pending' and ` + model.MentionAbandonedSQL("d") + `),
	       bool_or(d.state = 'failed' or (d.state = 'pending' and ` + model.MentionAbandonedSQL("d") + `)),
	       bool_or(d.state = 'pending' and ` + model.MentionResumedSQL("d") +
	` and d.created_at < now() - ` + unnamedForwardBoundInterval + `)
	from comment_deliveries d
	left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
	where d.comment_id = any($1::text[]::uuid[])
	group by 1, 2, 3
`

// mentionFallbackHoldsQuery lists every destination of every comment in ids a fallback row owns,
// settled or not: a row settled published or skipped that copy once, so the event's own publish
// skips the destination for good (mentionDeliveries.held).
const mentionFallbackHoldsQuery = `
	select comment_id::text, destination
	from comment_fallback_copies
	where comment_id = any($1::text[]::uuid[])
`

// fallbackChoice is which of one comment's attempts names the dedupe key each of its keys'
// copies carries: for each session the lowest of the targets whose attempt of it failed, for
// each target the lowest of the sessions whose attempt of it failed, and for each session the
// settled mention whose key its settled map holds (settledMention,
// mentionDeliveries.settledKeys).
type fallbackChoice struct {
	targetOf  map[string]string
	sessionOf map[string]string
	settledOf map[string]settledMention
}

// settledMention is the mention of one session whose key that session's settled key is taken
// from: the target it was sent under, and whether an attempt of it delivered the comment.
type settledMention struct {
	target    string
	delivered bool
}

// beats reports whether this mention names the session's settled key in place of current. A
// mention that delivered wins over one that only failed: its key is the one that session's host
// claimed when the send landed, while the key of a mention that never landed is one no host has
// claimed. Of two mentions of one kind the lowest target wins, the way fallbackKeys picks among
// a session's failed targets, so one reading of a comment names one key per session.
//
// Which of the two the winner is leaves the lookup in mentionDeliveries.deliveredMentions, the
// sessions a mention of the comment delivered to: a delivered mention beats every failed one,
// so a session in that set is one whose settled key its host has claimed, which is what lets a
// role route's forward carrying that key skip the wait for an unnamed mention
// (mentionHolds.keyedByADeliveredMention, roleCopyWaitsForAMention).
func (m settledMention) beats(current settledMention) bool {
	if m.delivered != current.delivered {
		return m.delivered
	}
	return m.target < current.target
}

// loadMentionDeliveries reads what the mentions of every comment in ids did and which of their
// destinations fallback rows own (mentionDeliveries), in two statements. Two events ask for a
// comment: a comment.created that names a mentioned session, which takes the whole reading, both
// the destinations it adds and the routes a mention's target suppresses (eventDestinations), and
// a comment.edited whose payload names a mention, which takes that reading's failed mentions
// alone (lookup.mentionFallbackKeys) and adds no reading to the batch's (editOnlyIDs,
// lookups.readings). Every other event, resolutions and reopenings included, asks for no comment
// and suppresses nothing. A comment no attempt was recorded for answers empty sets, so it
// suppresses nothing either.
//
// An attempt that names no session is read under its target alone, as every reading here is, and
// its target's role is recorded beside it with the state the attempt is in
// (unpinnedRoleMentions.record), for as long as its send is still coming: that role is all there
// is to say whose copies of the comment the attempt decides, and its holder is resolved once the
// batch has read every comment (resolveUnpinnedRoleMentions).
func loadMentionDeliveries(ctx context.Context, db queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	of := func(commentID string) mentionDeliveries {
		deliveries, ok := found.mentions[commentID]
		if !ok {
			deliveries = newMentionDeliveries()
			found.mentions[commentID] = deliveries
		}
		return deliveries
	}
	rows, err := db.Query(ctx, mentionDeliveryQuery, ids)
	if err != nil {
		return fmt.Errorf("load the batch's mention deliveries: %w", err)
	}
	var commentID, target, mode string
	var sessionID *string
	var sent, resending, sending, abandoned, failedSend, pastForwardBound bool
	chosen := map[string]*fallbackChoice{}
	_, err = pgx.ForEachRow(rows,
		[]any{&commentID, &sessionID, &target, &mode, &sent, &resending, &sending, &abandoned, &failedSend,
			&pastForwardBound},
		func() error {
			deliveries := of(commentID)
			state := mentionStateOf(sent, resending, sending, abandoned)
			if sessionID == nil && (state == mentionSending || state == mentionResending) {
				// An attempt of this target names no session and its send is still coming:
				// only the role's holder says whose copies it decides, the mention's own
				// idempotency key says what any copy of this comment it may yet be pinned to
				// goes under, and the attempt's age says whether a role route's forward waits
				// that send out or is held as a row instead (unpinnedRoleMentions,
				// unpinnedRoleMentions.keyFor, unnamedForwardBound).
				deliveries.unpinned.record(commentID, target, mode, state, pastForwardBound)
			}
			if sessionID != nil {
				deliveries.sessions.record(*sessionID, state)
				if sent || failedSend {
					pick, ok := chosen[commentID]
					if !ok {
						pick = &fallbackChoice{targetOf: map[string]string{}, sessionOf: map[string]string{},
							settledOf: map[string]settledMention{}}
						chosen[commentID] = pick
					}
					key := contracts.AgentSendDedupeKey(
						*sessionID, model.CommentMentionIdempotencyKey(commentID, target, mode))
					settled := settledMention{target: target, delivered: sent}
					if current, ok := pick.settledOf[*sessionID]; !ok || settled.beats(current) {
						pick.settledOf[*sessionID] = settled
						deliveries.settledKeys[*sessionID] = key
					}
					if sent {
						// A delivered mention beats every failed one, so this session's
						// settled key is a key its host claimed, whichever of its mentions
						// won it above (settledMention.beats,
						// mentionDeliveries.deliveredMentions).
						deliveries.deliveredMentions[*sessionID] = struct{}{}
					}
					if failedSend {
						if lowest, ok := pick.targetOf[*sessionID]; !ok || target < lowest {
							pick.targetOf[*sessionID] = target
							deliveries.fallbackKeys[*sessionID] = key
						}
						if lowest, ok := pick.sessionOf[target]; !ok || *sessionID < lowest {
							pick.sessionOf[target] = *sessionID
							deliveries.targetFallbackKeys[target] = key
						}
					}
				}
			}
			deliveries.targets.record(target, state)
			return nil
		})
	if err != nil {
		return fmt.Errorf("load the batch's mention deliveries: %w", err)
	}
	held, err := db.Query(ctx, mentionFallbackHoldsQuery, ids)
	if err != nil {
		return fmt.Errorf("load the batch's fallback copies: %w", err)
	}
	var destination string
	if _, err := pgx.ForEachRow(held, []any{&commentID, &destination}, func() error {
		of(commentID).held[destination] = struct{}{}
		return nil
	}); err != nil {
		return fmt.Errorf("load the batch's fallback copies: %w", err)
	}
	return nil
}

// mentionDeliveriesOf reads what one comment's mentions did, the read loadMentionDeliveries makes
// for a batch, over that comment alone: the fallback pass decides one row at a time, and reads
// its key's attempts as a copy held back for that key reads them (destinations.leftTo). The read
// is of every mention of that comment, not of that key's alone, which is what lets the pass key
// a role destination's forward by the holder's own settled mention as the event's own publish
// does (decideFallbackCopy, roleFallbackKey).
func mentionDeliveriesOf(ctx context.Context, db queryer, commentID string) (mentionDeliveries, error) {
	found := &lookups{mentions: map[string]mentionDeliveries{}, failed: map[string]error{}}
	id := canonicalID(commentID)
	if err := loadMentionDeliveries(ctx, db, []string{id}, found); err != nil {
		return mentionDeliveries{}, fmt.Errorf("load mention deliveries of comment %q: %w", commentID, err)
	}
	deliveries, ok := found.mentions[id]
	if !ok {
		deliveries = newMentionDeliveries()
	}
	return deliveries, nil
}
