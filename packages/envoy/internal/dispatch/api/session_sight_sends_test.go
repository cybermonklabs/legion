package api

// session_sight_sends_test.go holds the sends Dispatch makes after a write, each of which asks a
// session's sight (access.SessionSeesProjectClause) before it sends: a send of the sender's lane,
// a Retry, the delivery sweep and the copy Dispatch queues for a session no listener knows, of a
// message and of a comment's mention, which TestAQueuedSendWhoseSessionDoesNotSeeTheProjectIsWithheld,
// TestASendWhoseSightReadFailsIsTriedAgain and TestAWriteAsksTheListenerAgainBeforeItJudgesAnExpiredList
// hold; TestAWriteJudgedWhenItIsSentIsRefusedNothing holds the writes that are made and judged when
// they are sent, and TestAPersonsUnfollowOfASessionSheCannotSeeIsMade the unfollow of a session the
// writer cannot see, which a follow of it made.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The sessions the sends rows name. Each is tied to rlsMember, a full member HUSH's list names
// only while a row lets him see HUSH (sendsWorld.seeHush).
const (
	// sendsOutside sees rlsOpen, and rlsHush while its person sees it: the listener lists it with
	// no projects, so the list its broker-issued token recorded, which names rlsHush, is its
	// credential's. It has acted in rlsOpen, so rlsOwner, every row's writer, sees it
	// (access.SessionClause), and it holds a role while the stand-in listener names it.
	sendsOutside = "ses_sends_outside"
	// sendsHidden has acted in no project and has no list, and the listener lists it with no
	// projects: while a project is private nobody but itself sees it, rlsOwner included, and it
	// sees no private project.
	sendsHidden = "ses_sends_hidden"
	// sendsUnknown is tied to nobody, and no store of the listener's holds it.
	sendsUnknown = "ses_sends_unknown"
)

// sendsSessions is the stand-in listener's record of sendsOutside and sendsHidden, live and taking
// btw, neither with a list of projects.
const sendsSessions = `[` +
	`{"session_id":"` + sendsOutside + `","title":"Bob's agent","capabilities":["btw","steer"]},` +
	`{"session_id":"` + sendsHidden + `","title":"Bob's other agent","capabilities":["btw","steer"]}]`

// sendsListener is a stand-in Envoy listener: it serves its sessions' records and their list (GET
// /v1/sessions, 503 while silent, counted in listings), each role's holder where holders names
// one, and records every send (broadcastListener).
type sendsListener struct {
	*broadcastListener
	silent   atomic.Bool
	listings atomic.Int32
	mu       sync.Mutex
	holders  map[string]string
	sessions string
}

// hold makes session the holder the listener names for role.
func (l *sendsListener) hold(role, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holders[role] = session
}

// sentTo is how many sends the listener was asked to make to session.
func (l *sendsListener) sentTo(session string) int {
	count := 0
	for _, target := range l.targets() {
		if target == session {
			count++
		}
	}
	return count
}

// sendsWorld is a row's world: the people of rls_world_test.go, rlsOpen, public, and rlsHush,
// private, each with its first issue made by rlsOwner, the stand-in listener serving sessions, and
// the server, whose system store is system where a row passes one. sendsOutside and sendsHidden
// are tied to rlsMember, sendsOutside's recorded token list names rlsHush, and it has acted in
// rlsOpen.
type sendsWorld struct {
	*rlsServer
	listener *sendsListener
	issue    map[string]string
}

func newSendsWorld(t *testing.T, sessions string, system func(*store.Store) *store.Store) *sendsWorld {
	t.Helper()
	return newSendsWorldWith(t, sessions, system, nil)
}

// newSendsWorldWith is newSendsWorld whose server relays the live agent conversation, and a
// stop request, through stream (rlsServerConfig.agentStream); nil is the deployment with none.
func newSendsWorldWith(t *testing.T, sessions string, system func(*store.Store) *store.Store, stream agentstream.Source) *sendsWorld {
	t.Helper()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	listener := &sendsListener{holders: map[string]string{}, sessions: sessions}
	server, recorded := newBroadcastListener(t, sessions, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			listener.listings.Add(1)
			if listener.silent.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			}
			listener.mu.Lock()
			sessions := listener.sessions
			listener.mu.Unlock()
			_, _ = w.Write([]byte(sessions))
			return true
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
			listener.mu.Lock()
			holder := listener.holders[role]
			listener.mu.Unlock()
			if holder == "" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no holder for role ` + role + `","reason":"unclaimed","claim_revision":0}`))
				return true
			}
			_, _ = w.Write([]byte(`{"role":"` + role + `","holder":"` + holder + `","title":"Bob's agent","capabilities":["btw","steer"]}`))
			return true
		}
		return false
	})
	listener.broadcastListener = recorded
	config := rlsServerConfig{envoyURL: server.URL, agentStream: stream}
	if system != nil {
		config.system = system(database)
	}
	w := &sendsWorld{rlsServer: newRLSServer(t, database, config), listener: listener, issue: map[string]string{}}
	for _, project := range []string{rlsOpen, rlsHush} {
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
		w.issue[project] = createdIssue(t, "file "+project+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The " + rlsWord[project] + " issue",
		})).Key
	}
	makeRLSPrivate(t, database, w.deps.Events, rlsHush)
	w.exec(t, `insert into session_owners (session_id, login) values ($1, $3), ($2, $3)`, sendsOutside, sendsHidden, rlsMember)
	if err := access.RecordTokenProjects(context.Background(), database.Pool, sendsOutside, []string{rlsHush}, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("record %s's token list: %v", sendsOutside, err)
	}
	placeSessions(t, database, rlsOpen, sendsOutside)
	w.awaitWork(t)
	return w
}

// exec runs sql on the world's database, failing t if it fails.
func (w *sendsWorld) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := w.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// seeHush lets rlsMember, and so the sessions tied to him, see rlsHush while sees, by putting him
// on rlsHush's access list or taking him off it.
func (w *sendsWorld) seeHush(t *testing.T, sees bool) {
	t.Helper()
	if sees {
		listOnProject(t, w.database, rlsHush, "person", rlsMember)
		return
	}
	w.exec(t, `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`, rlsHush, rlsMember)
}

// storedMessage is a message of rlsOwner's on project's issue targeted at target, written straight
// to the table, and its first attempt in btw to session, written as the attempt's state: pending
// and unclaimed (a sender's lane holds it), failed (a Retry opens the next), or pending and
// stranded ten minutes ago (the delivery sweep owes it).
func (w *sendsWorld) storedMessage(t *testing.T, project, target, session, attempt string) model.Message {
	t.Helper()
	var id string
	if err := w.database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target)
		values ($1, '{"kind":"user","id":"alice"}', 'A note for the agent.', $2)
		returning id::text
	`, w.issue[project], target).Scan(&id); err != nil {
		t.Fatalf("store a message on %s to %s: %v", w.issue[project], target, err)
	}
	state, claimed, created := "pending", "null", "now()"
	switch attempt {
	case "failed":
		state = "failed"
	case "stranded":
		claimed, created = "now() - interval '10 minutes'", "now() - interval '10 minutes'"
	}
	w.exec(t, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, claimed_at, created_at, requested_by)
		values ($1, 1, 'btw', $2, $3, case when $3 = 'failed' then 'an earlier failure' end, `+claimed+`, `+created+`, '{"kind":"user","id":"alice"}')
	`, id, session, state)
	message, err := w.served.loadMessage(w.ownerContext(t), w.deps.Store.Pool, "", id)
	if err != nil {
		t.Fatalf("load message %s: %v", id, err)
	}
	return message
}

// ownerContext is a context of rlsOwner's viewer, as a request of hers carries.
func (w *sendsWorld) ownerContext(t *testing.T) context.Context {
	t.Helper()
	return store.WithViewer(context.Background(), personViewer(t, w.database, rlsOwner))
}

// lastAttempt is the state and the error of the latest attempt of the message or comment id
// (table message_deliveries or comment_deliveries, keyed by column).
func (w *sendsWorld) lastAttempt(t *testing.T, table, column, id string) (state, failure string) {
	t.Helper()
	if err := w.database.Pool.QueryRow(context.Background(), `
		select state, coalesce(error, '') from `+table+` where `+column+`::text = $1 order by attempt desc limit 1
	`, id).Scan(&state, &failure); err != nil {
		t.Fatalf("read the latest attempt of %s %s: %v", table, id, err)
	}
	return state, failure
}

// mention is login's comment on project's issue mentioning route in mode delivery, once its
// mention's send has settled, and its id.
func (w *sendsWorld) mention(t *testing.T, login, project, route, delivery string) string {
	t.Helper()
	_, name, _ := strings.Cut(route, ":")
	return w.commentWith(t, login, project, map[string]any{
		"body": "Over to " + name + ".", "mentions": []map[string]string{{"target": route}}, "delivery": delivery,
	})
}

// commentWith is login's comment on project's issue written with body, the object POST
// /api/v1/issues/{key}/comments takes, once the sends it queued have settled, and its id.
func (w *sendsWorld) commentWith(t *testing.T, login, project string, body map[string]any) string {
	t.Helper()
	posted := w.as(t, login, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/comments", body)
	if posted.Code != http.StatusCreated {
		t.Fatalf("a comment on %s with %v: %d %s, want 201", w.issue[project], body, posted.Code, cutBody(posted.Body.String()))
	}
	w.awaitWork(t)
	return decodeBody[model.Comment](t, posted).ID
}

// agentsListed reports whether login's agents list names session.
func (w *sendsWorld) agentsListed(t *testing.T, login, session string) bool {
	t.Helper()
	listed := decodeBody[[]agentResponse](t, w.asOK(t, login, http.MethodGet, "/api/v1/agents", nil, http.StatusOK))
	return slices.ContainsFunc(listed, func(row agentResponse) bool { return row.SessionID == session })
}

// withholds reports whether failure is the one an attempt to session of project's records when
// the session does not see project (withheldFromSession): a failure under
// deliverymask.ProjectWithheldPrefix that names the session and the project.
func withholds(failure, session, project string) bool {
	return strings.HasPrefix(failure, deliverymask.ProjectWithheldPrefix) && strings.Contains(failure, session) && strings.Contains(failure, project)
}

// TestAQueuedSendWhoseSessionDoesNotSeeTheProjectIsWithheld holds every send Dispatch makes after
// a write to the session's sight (withheldFromDelivery, withheldFromSession): sendsOutside sees
// rlsOpen and, once its person is off rlsHush's list, not rlsHush. A send of rlsHush's to it is
// withheld, its attempt failed with the failure that names why and nothing sent, from each sender
// of a message - its lane (deliverMessageWith, bound to the attempt), a Retry and the delivery
// sweep - and the copy Dispatch queues for a session no store of the listener's holds
// (queueForUnknownSession), which publishes nothing on the session's own subject; and from each
// sender of a comment's mention - its lane (the mention sender, whose session lost sight of rlsHush
// after the comment was written), a Retry and the delivery sweep. The control in the same run, the
// same send of rlsOpen's, or of rlsHush's while the session saw it, reaches the session.
func TestAQueuedSendWhoseSessionDoesNotSeeTheProjectIsWithheld(t *testing.T) {
	t.Parallel()
	w := newSendsWorld(t, sendsSessions, nil)
	alice := model.Actor{Kind: "user", ID: rlsOwner}
	// requireMessage fails t unless message's latest attempt settled as the control (sent, its
	// session sent one more copy) or withheld (failed naming why, nothing sent) wants.
	requireMessage := func(t *testing.T, path string, message model.Message, project string, before int) {
		t.Helper()
		state, failure := w.lastAttempt(t, "message_deliveries", "message_id", message.ID)
		sent := w.listener.sentTo(sendsOutside) - before
		switch {
		case project == rlsOpen && (state != "sent" || sent != 1):
			t.Fatalf("%s of %s's message to %s: attempt %s %q, %d sends; want it sent once: the row proves nothing", path, project, sendsOutside, state, failure, sent)
		case project == rlsHush && (state != "failed" || !withholds(failure, sendsOutside, rlsHush) || sent != 0):
			t.Errorf("%s of %s's message to %s: attempt %s %q, %d sends; want it failed under %q naming %s and %s, and nothing sent",
				path, project, sendsOutside, state, failure, sent, deliverymask.ProjectWithheldPrefix, sendsOutside, rlsHush)
		}
	}
	t.Run("the sender lane of a message", func(t *testing.T) {
		for _, project := range []string{rlsOpen, rlsHush} {
			message := w.storedMessage(t, project, "session:"+sendsOutside, sendsOutside, "pending")
			before := w.listener.sentTo(sendsOutside)
			if _, err := w.served.deliverMessageWith(w.ownerContext(t), message, "btw", alice, nil, 1, nil); err != nil {
				t.Fatalf("the lane's send of %s's message: %v", project, err)
			}
			requireMessage(t, "the lane's send", message, project, before)
		}
	})
	t.Run("a Retry of a message", func(t *testing.T) {
		for _, project := range []string{rlsOpen, rlsHush} {
			message := w.storedMessage(t, project, "session:"+sendsOutside, sendsOutside, "failed")
			before := w.listener.sentTo(sendsOutside)
			if retried := w.as(t, rlsOwner, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "btw"}); retried.Code != http.StatusCreated {
				t.Fatalf("a Retry of %s's message: %d %s, want 201", project, retried.Code, cutBody(retried.Body.String()))
			}
			requireMessage(t, "a Retry", message, project, before)
		}
	})
	t.Run("the delivery sweep of a message", func(t *testing.T) {
		open := w.storedMessage(t, rlsOpen, "session:"+sendsOutside, sendsOutside, "stranded")
		hush := w.storedMessage(t, rlsHush, "session:"+sendsOutside, sendsOutside, "stranded")
		before := w.listener.sentTo(sendsOutside)
		if err := w.served.resumeOwedDeliveries(store.WithSystemWork(context.Background())); err != nil {
			t.Fatalf("the delivery sweep: %v", err)
		}
		requireMessage(t, "the delivery sweep", open, rlsOpen, before)
		requireMessage(t, "the delivery sweep", hush, rlsHush, before+1)
	})
	t.Run("the queue of a session no listener knows", func(t *testing.T) {
		session := sendsOutside
		pending := pendingMessageDelivery{resolved: ResolvedMention{
			Target: "session:" + sendsOutside, Delivery: "btw", SessionID: &session, attemptSessionID: sendsOutside,
		}}
		queue := func(project string) sendOutcome {
			issue := w.issue[project]
			message := model.Message{ID: "m1-" + project, IssueKey: &issue, Body: "A note for bob's agent.", Target: new("session:" + sendsOutside)}
			// The claim reads the project of the attempt it hands the queue from the message's
			// issue (recordPendingMessageDelivery); this row reads it from the same row.
			claimed := pending
			if err := w.database.Pool.QueryRow(t.Context(), `select project_key from issues where key = $1`, issue).Scan(&claimed.project); err != nil {
				t.Fatalf("read the project of %s: %v", issue, err)
			}
			outcome, cutoff := w.served.queueForUnknownSession(store.WithSystemWork(t.Context()), message, claimed, message.ID+":btw",
				contracts.ExpectsReplyOptional, deliverymask.NoLiveSessionPrefix+" "+sendsOutside)
			if cutoff != nil {
				t.Fatalf("a queued send of %s's to %s was cut off by an exit deadline nothing armed: %v", project, sendsOutside, cutoff)
			}
			return outcome
		}
		if withheld := queue(rlsHush); withheld.queued || withheld.envelopeID != nil || !withholds(withheld.failure, sendsOutside, rlsHush) {
			t.Errorf("a queued send of %s's to %s = %+v, want it withheld naming why", rlsHush, sendsOutside, withheld)
		}
		if published := publishedBy(t, w.deps); len(published) != 0 {
			t.Errorf("Dispatch published %d envelopes for %s's queued send, want none", len(published), rlsHush)
		}
		if queued := queue(rlsOpen); !queued.queued || queued.failure != "" || queued.envelopeID == nil {
			t.Fatalf("a queued send of %s's to %s = %+v, want it queued: the row proves nothing", rlsOpen, sendsOutside, queued)
		}
		if published := publishedBy(t, w.deps); len(published) != 1 || published[0].Topic != contracts.LegacyAgentSubject(sendsOutside) {
			t.Errorf("Dispatch published %+v for %s's queued send, want one envelope on %s", published, rlsOpen, contracts.LegacyAgentSubject(sendsOutside))
		}
	})
	// The comment's rows: two comments of rlsHush's written while sendsOutside sees it, each of
	// whose mentions is sent then (the control), and a third whose sender's lane finds the
	// session's sight gone after its copy rule, which a Retry of the first and the sweep of the
	// second find too.
	w.seeHush(t, true)
	retried := w.mention(t, rlsOwner, rlsHush, "session:"+sendsOutside, "btw")
	swept := w.mention(t, rlsOwner, rlsHush, "session:"+sendsOutside, "btw")
	for _, comment := range []string{retried, swept} {
		if state, failure := w.lastAttempt(t, "comment_deliveries", "comment_id", comment); state != "sent" {
			t.Fatalf("the mention of %s on %s while it sees %s: attempt %s %q, want it sent: the rows prove nothing", sendsOutside, w.issue[rlsHush], rlsHush, state, failure)
		}
	}
	// requireMention fails t unless comment's latest attempt failed naming why with nothing sent.
	requireMention := func(t *testing.T, path, comment string, before int) {
		t.Helper()
		state, failure := w.lastAttempt(t, "comment_deliveries", "comment_id", comment)
		if sent := w.listener.sentTo(sendsOutside) - before; state != "failed" || !withholds(failure, sendsOutside, rlsHush) || sent != 0 {
			t.Errorf("%s of a mention of %s on %s: attempt %s %q, %d sends; want it failed under %q naming %s and %s, and nothing sent",
				path, sendsOutside, w.issue[rlsHush], state, failure, sent, deliverymask.ProjectWithheldPrefix, sendsOutside, rlsHush)
		}
	}
	t.Run("the sender lane of a comment's mention", func(t *testing.T) {
		// The hook runs on the mention sender's goroutine, so it keeps its error for the row to
		// fail on rather than failing t there.
		var lost sync.Once
		var lostErr error
		w.served.afterMentionCopyRule = func() {
			lost.Do(func() {
				_, lostErr = w.database.Pool.Exec(context.Background(),
					`delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`, rlsHush, rlsMember)
			})
		}
		before := w.listener.sentTo(sendsOutside)
		lane := w.mention(t, rlsOwner, rlsHush, "session:"+sendsOutside, "btw")
		w.served.afterMentionCopyRule = nil
		if lostErr != nil {
			t.Fatalf("take %s off %s's list after the copy rule: %v", rlsMember, rlsHush, lostErr)
		}
		requireMention(t, "the lane's send", lane, before)
	})
	w.seeHush(t, false)
	t.Run("a Retry of a comment's mention", func(t *testing.T) {
		before := w.listener.sentTo(sendsOutside)
		if again := w.as(t, rlsOwner, http.MethodPost, "/api/v1/comments/"+retried+"/deliveries", map[string]any{
			"target": "session:" + sendsOutside, "delivery": "btw",
		}); again.Code != http.StatusCreated {
			t.Fatalf("a Retry of the mention: %d %s, want 201", again.Code, cutBody(again.Body.String()))
		}
		requireMention(t, "a Retry", retried, before)
	})
	t.Run("the delivery sweep of a comment's mention", func(t *testing.T) {
		strandStoredAttempt(t, w.database, "comment_deliveries", "comment_id", swept, "'10 minutes'", "'10 minutes'")
		before := w.listener.sentTo(sendsOutside)
		if err := w.served.resumeOwedDeliveries(store.WithSystemWork(context.Background())); err != nil {
			t.Fatalf("the delivery sweep: %v", err)
		}
		w.awaitWork(t)
		requireMention(t, "the delivery sweep", swept, before)
	})
}

// sightReadFailer is a tracer that, armed, fails the next read of a session's sight
// (access.SessionSightSQL) before it is sent, as a dropped connection would, by handing pgx a
// context that is already done; every other statement passes. reads counts the reads of a sight
// it saw, and failed the ones it failed. While frames is set, the sight it fails is a frame
// reader's instead: the read of the persons a session is tied to (deliverymask.Readers).
type sightReadFailer struct {
	armed, frames atomic.Bool
	reads, failed atomic.Int32
}

func (f *sightReadFailer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sight := data.SQL == access.SessionSightSQL
	if f.frames.Load() {
		sight = strings.Contains(data.SQL, "from session_owners where session_id = $1")
	}
	if !sight {
		return ctx
	}
	f.reads.Add(1)
	if !f.armed.CompareAndSwap(true, false) {
		return ctx
	}
	f.failed.Add(1)
	done, cancel := context.WithCancelCause(ctx)
	cancel(errors.New("the read of the session's sight fails"))
	return done
}

func (f *sightReadFailer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestASendWhoseSightReadFailsIsTriedAgain holds a failed read of a send's sight to a failure a
// later try outlasts (withheldFromSession, sightUnreadPrefix, retryableDeliveryFailure): a database
// error of one moment withholds nothing for good, and nothing is sent on the read that failed. The
// read of whether sendsOutside sees rlsOpen fails once, as a dropped connection would
// (sightReadFailer), on the system store the sight is read on: a try of the sender's take-over
// loop (takeoverRetry.retry) fails under sightUnreadPrefix and the next try sends; a message's
// lane sends on its second read; the copy Dispatch queues for a session no listener knows is
// queued on its second read too, once its sender's tries have found no live session; and a try
// whose read of what its frame's reader may learn of fails sends nothing, and the next try sends
// the frame masked (frameUnreadFailure).
func TestASendWhoseSightReadFailsIsTriedAgain(t *testing.T) {
	t.Parallel()
	failer := &sightReadFailer{}
	w := newSendsWorld(t, sendsSessions, func(database *store.Store) *store.Store {
		return storetest.TracedStore(t, database, failer)
	})
	alice := model.Actor{Kind: "user", ID: rlsOwner}
	t.Run("a try of the sender's take-over loop", func(t *testing.T) {
		session, issue := sendsOutside, w.issue[rlsOpen]
		target := ResolvedMention{Target: "session:" + session, Delivery: "btw", SessionID: &session}
		ctx := store.WithSystemWork(t.Context())
		var tries []sendOutcome
		failer.armed.Store(true)
		takeover := w.served.newTakeoverRetry()
		if err := takeover.retry(ctx, func() string {
			try := sendOutcome{failure: w.served.withheldFromDelivery(ctx, target, &issue, nil)}
			if try.failure == "" {
				try = w.served.sendResolvedDelivery(ctx, resolvedDelivery{
					target: target, route: target.Target, body: "body", idempotencyKey: "m1:btw",
					wanted: contracts.ExpectsReplyOptional, frame: outboundFrame{},
				})
			}
			tries = append(tries, try)
			return try.failure
		}, nil); err != nil {
			t.Fatalf("the sender's tries: %v", err)
		}
		if len(tries) != 2 || !strings.HasPrefix(tries[0].failure, sightUnreadPrefix) || tries[0].envelopeID != nil ||
			tries[1].failure != "" || tries[1].envelopeID == nil {
			t.Fatalf("a send of %s's to %s whose first read of its sight failed tried %+v; want a first try failed for a later one to outlast, and a second that sent",
				rlsOpen, sendsOutside, tries)
		}
		if sent := w.listener.targets(); !slices.Equal(sent, []string{sendsOutside}) {
			t.Fatalf("the listener was sent %v, want %s once", sent, sendsOutside)
		}
	})
	t.Run("a message's lane", func(t *testing.T) {
		message := w.storedMessage(t, rlsOpen, "session:"+sendsOutside, sendsOutside, "pending")
		reads, before := failer.reads.Load(), w.listener.sentTo(sendsOutside)
		failer.armed.Store(true)
		if _, err := w.served.deliverMessageWith(w.ownerContext(t), message, "btw", alice, nil, 1, nil); err != nil {
			t.Fatalf("the lane's send: %v", err)
		}
		state, failure := w.lastAttempt(t, "message_deliveries", "message_id", message.ID)
		if read := failer.reads.Load() - reads; state != "sent" || read != 2 || failer.armed.Load() || w.listener.sentTo(sendsOutside)-before != 1 {
			t.Fatalf("a message whose first read of its session's sight failed: attempt %s %q after %d reads of the sight, %d sends; want it sent once on the second read",
				state, failure, read, w.listener.sentTo(sendsOutside)-before)
		}
	})
	t.Run("the queue of a session no listener knows", func(t *testing.T) {
		message := w.storedMessage(t, rlsOpen, "session:"+sendsUnknown, sendsUnknown, "pending")
		reads := failer.reads.Load()
		failer.armed.Store(true)
		if _, err := w.served.deliverMessageWith(w.ownerContext(t), message, "btw", alice, nil, 1, nil); err != nil {
			t.Fatalf("the lane's send: %v", err)
		}
		state, failure := w.lastAttempt(t, "message_deliveries", "message_id", message.ID)
		published := publishedBy(t, w.deps)
		if read := failer.reads.Load() - reads; state != "queued" || read != 2 || failer.armed.Load() ||
			len(published) != 1 || published[0].Topic != contracts.LegacyAgentSubject(sendsUnknown) {
			t.Fatalf("a queued copy whose first read of its session's sight failed: attempt %s %q after %d reads of the sight, published %+v; want it queued once on the second read",
				state, failure, read, published)
		}
	})
	t.Run("a frame's read of what its reader may learn of", func(t *testing.T) {
		// A frame to sendsOutside of a comment that mentions sendsHidden, which rlsMember, the
		// person sendsOutside is tied to, does not see: its first read of that fails, so the try
		// sends nothing, and the next sends the frame with sendsHidden's mention unpinned.
		session, issue := sendsOutside, w.issue[rlsOpen]
		target := ResolvedMention{Target: "session:" + session, Delivery: "btw", SessionID: &session}
		frame := outboundFrame{
			Event: model.Event{IssueKey: &issue, Type: "comment.created", Payload: map[string]any{"mentions": []any{
				map[string]any{"target": "session:" + sendsHidden, "delivery": "btw", "session_id": sendsHidden},
			}}},
			Delivery: map[string]any{"attempt": 1, "mode": "btw"},
		}
		ctx := store.WithSystemWork(t.Context())
		before := len(w.listener.sends)
		var tries []sendOutcome
		failer.frames.Store(true)
		defer failer.frames.Store(false)
		failer.armed.Store(true)
		takeover := w.served.newTakeoverRetry()
		if err := takeover.retry(ctx, func() string {
			try := w.served.sendResolvedDelivery(ctx, resolvedDelivery{
				target: target, route: target.Target, body: "body", idempotencyKey: "m2:btw",
				wanted: contracts.ExpectsReplyOptional, frame: frame, limits: deliverymask.Limits{Private: true, Hides: true},
			})
			tries = append(tries, try)
			return try.failure
		}, nil); err != nil {
			t.Fatalf("the sender's tries: %v", err)
		}
		if len(tries) != 2 || !strings.HasPrefix(tries[0].failure, sightUnreadPrefix) || tries[0].envelopeID != nil ||
			tries[1].failure != "" || tries[1].envelopeID == nil {
			t.Fatalf("a frame whose first read of what its reader may learn of failed tried %+v; want a first try failed for a later one to outlast, and a second that sent", tries)
		}
		w.listener.Lock()
		sent := slices.Clone(w.listener.sends[before:])
		w.listener.Unlock()
		if len(sent) != 1 || sent[0].target != sendsOutside {
			t.Fatalf("the listener was sent %d frames after the failed read, want one to %s", len(sent), sendsOutside)
		}
		var carried string
		var got struct {
			Event struct {
				Payload struct {
					Mentions []model.Mention `json:"mentions"`
				} `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal(sent[0].frame, &carried); err != nil {
			t.Fatalf("decode the payload of the send: %v", err)
		}
		if err := json.Unmarshal([]byte(carried), &got); err != nil {
			t.Fatalf("decode the frame: %v", err)
		}
		if mentions := got.Event.Payload.Mentions; len(mentions) != 1 || mentions[0].SessionID != nil {
			t.Fatalf("the frame sent once its read answered carries the mentions %+v, want %s's unpinned", mentions, sendsHidden)
		}
	})
}

// TestAWriteAsksTheListenerAgainBeforeItJudgesAnExpiredList holds each write that gives a session
// work to the session's sight as the listener answers now (readSight, refreshSightRecord,
// sightRefusal): a session route set on rlsHush's issue, a follower added to its ask and a
// message to the session, each judged before the write's transaction opens. rlsOwner writes each
// with the stored listener record expired. ses_sends_listed is tied to nobody and its listener
// list names rlsHush; ses_sends_alices is rlsOwner's, its listener list names rlsOpen alone and its
// token's recorded list rlsHush. Both have acted in rlsOpen, so rlsOwner sees both. Once the refresh
// renews the record, ses_sends_listed is given each and ses_sends_alices is refused 403
// SESSION_OUTSIDE_PROJECT, where the expired record's ties and token list alone answer each the
// other way. With the listener not answering, each write to ses_sends_alices is refused 503
// ENVOY_UNAVAILABLE, naming the listener, and writes nothing. Last, with rlsHush public and every
// person a full member, no verdict depends on a list: each write to ses_sends_alices is made and
// the listener is not asked.
func TestAWriteAsksTheListenerAgainBeforeItJudgesAnExpiredList(t *testing.T) {
	t.Parallel()
	const listed, alices = "ses_sends_listed", "ses_sends_alices"
	w := newSendsWorld(t, `[`+
		`{"session_id":"`+listed+`","title":"An agent of nobody's","capabilities":["btw","steer"],"projects":["`+rlsHush+`"]},`+
		`{"session_id":"`+alices+`","title":"Alice's agent","capabilities":["btw","steer"],"projects":["`+rlsOpen+`"]}]`, nil)
	w.exec(t, `insert into session_owners (session_id, login) values ($1, $2)`, alices, rlsOwner)
	if err := access.RecordTokenProjects(context.Background(), w.database.Pool, alices, []string{rlsHush}, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("record %s's token list: %v", alices, err)
	}
	placeSessions(t, w.database, rlsOpen, listed, alices)
	w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
	issue := w.issue[rlsHush]
	ask := decodeBody[model.Ask](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Who works this?", "options": []map[string]string{{"label": "Me"}, {"label": "Not me"}},
	}, http.StatusCreated)).ID
	writes := []struct {
		write, method string
		path          func(session string) string
		body          func(session string) map[string]any
		ok            int
		// given reads whether the write gave session the work.
		given func(session string) bool
	}{
		{
			write: "a session route on the issue", method: http.MethodPatch, ok: http.StatusOK,
			path: func(string) string { return "/api/v1/issues/" + issue },
			body: func(session string) map[string]any { return map[string]any{"route": "session:" + session} },
			given: func(session string) bool {
				return w.text(t, `select (coalesce(route, '') = $2)::text from issues where key = $1`, issue, "session:"+session) == "true"
			},
		},
		{
			write: "a follower added on the ask", method: http.MethodPut, ok: http.StatusNoContent,
			path: func(session string) string { return "/api/v1/asks/" + ask + "/followers/" + session },
			body: func(string) map[string]any { return nil },
			given: func(session string) bool {
				return w.text(t, `select exists (select 1 from ask_followers where ask_id = $1 and session_id = $2)::text`, ask, session) == "true"
			},
		},
		{
			write: "a message to the session", method: http.MethodPost, ok: http.StatusCreated,
			path: func(string) string { return "/api/v1/issues/" + issue + "/messages" },
			body: func(session string) map[string]any {
				return map[string]any{"body": "A note for " + session + ".", "target": "session:" + session, "delivery": "btw"}
			},
			given: func(session string) bool {
				return w.text(t, `select exists (select 1 from messages where issue_key = $1 and target = $2)::text`, issue, "session:"+session) == "true"
			},
		},
	}
	expire := func() { w.exec(t, `update route_roster set expires_at = now() - interval '1 minute'`) }

	for _, row := range writes {
		expire()
		asked := w.listener.listings.Load()
		accepted := w.as(t, rlsOwner, row.method, row.path(listed), row.body(listed))
		w.awaitWork(t)
		if accepted.Code != row.ok || !row.given(listed) || w.listener.listings.Load() == asked {
			t.Errorf("%s naming %s, whose renewed list names %s, with the record expired: %d %s after %d reads of the listener's sessions; want %d, the work given and the record refreshed",
				row.write, listed, rlsHush, accepted.Code, cutBody(accepted.Body.String()), w.listener.listings.Load()-asked, row.ok)
		}
		expire()
		asked = w.listener.listings.Load()
		refused := w.as(t, rlsOwner, row.method, row.path(alices), row.body(alices))
		w.awaitWork(t)
		if code, _ := answerCode(refused); refused.Code != http.StatusForbidden || code != "SESSION_OUTSIDE_PROJECT" ||
			row.given(alices) || w.listener.listings.Load() == asked {
			t.Errorf("%s naming %s, whose renewed list names %s alone, with the record expired: %d %s after %d reads of the listener's sessions; want 403 SESSION_OUTSIDE_PROJECT, nothing given and the record refreshed",
				row.write, alices, rlsOpen, refused.Code, cutBody(refused.Body.String()), w.listener.listings.Load()-asked)
		}
	}

	w.listener.silent.Store(true)
	for _, row := range writes {
		expire()
		unread := w.as(t, rlsOwner, row.method, row.path(alices), row.body(alices))
		w.awaitWork(t)
		if code, _ := answerCode(unread); unread.Code != http.StatusServiceUnavailable || code != "ENVOY_UNAVAILABLE" ||
			!strings.Contains(unread.Body.String(), "listener") || row.given(alices) {
			t.Errorf("%s naming %s with the record expired and the listener silent: %d %s; want 503 ENVOY_UNAVAILABLE naming the listener and nothing given",
				row.write, alices, unread.Code, cutBody(unread.Body.String()))
		}
	}

	w.exec(t, `update projects set visibility = 'public' where key = $1`, rlsHush)
	w.exec(t, `update people set member_kind = 'full' where member_kind = 'restricted'`)
	asked := w.listener.listings.Load()
	for _, row := range writes {
		expire()
		made := w.as(t, rlsOwner, row.method, row.path(alices), row.body(alices))
		w.awaitWork(t)
		if made.Code != row.ok || !row.given(alices) {
			t.Errorf("%s naming %s with no private project and no restricted member, the record expired and the listener silent: %d %s; want %d and the work given",
				row.write, alices, made.Code, cutBody(made.Body.String()), row.ok)
		}
	}
	if w.listener.listings.Load() != asked {
		t.Errorf("with no private project and no restricted member, the writes read the listener's sessions %d times, want none", w.listener.listings.Load()-asked)
	}
}

// TestAWriteJudgedWhenItIsSentIsRefusedNothing holds the writes whose session is judged when the
// write's copy is sent rather than when it is written, each made with nothing refused and its copy
// to a session that does not see rlsHush withheld at the send (withheldFromDelivery): a message
// and a mention naming a session rlsOwner, the writer, cannot see, which a refusal would show her
// exists (J1, refusalOfSeenSession); a person's reply that takes its thread's role target (J2);
// and a message to a role no session holds when it is written (J3).
func TestAWriteJudgedWhenItIsSentIsRefusedNothing(t *testing.T) {
	t.Parallel()
	t.Run("J1_a_session_the_writer_cannot_see_is_refused_nothing", func(t *testing.T) {
		t.Parallel()
		w := newSendsWorld(t, sendsSessions, nil)
		if w.agentsListed(t, rlsOwner, sendsHidden) || !w.agentsListed(t, rlsOwner, sendsOutside) {
			t.Fatalf("rlsOwner's agents list names %s or leaves out %s, want %s and not %s: the row proves nothing", sendsHidden, sendsOutside, sendsOutside, sendsHidden)
		}
		hush := w.issue[rlsHush]
		// The control: a session the writer sees is refused, so the refusal is the writer's sight's.
		refused := w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+hush+"/messages", map[string]any{
			"body": "A note for " + sendsOutside + ".", "target": "session:" + sendsOutside, "delivery": "btw",
		})
		if code, _ := answerCode(refused); refused.Code != http.StatusForbidden || code != "SESSION_OUTSIDE_PROJECT" {
			t.Fatalf("a message on %s to %s, which rlsOwner sees and which does not see %s: %d %s, want 403 SESSION_OUTSIDE_PROJECT: the row proves nothing",
				hush, sendsOutside, rlsHush, refused.Code, cutBody(refused.Body.String()))
		}
		made := w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+hush+"/messages", map[string]any{
			"body": "A note for " + sendsHidden + ".", "target": "session:" + sendsHidden, "delivery": "btw",
		})
		w.awaitWork(t)
		if made.Code != http.StatusCreated {
			t.Fatalf("a message on %s to %s, which rlsOwner cannot see: %d %s, want 201: a refusal shows her the session exists",
				hush, sendsHidden, made.Code, cutBody(made.Body.String()))
		}
		message := decodeBody[model.Message](t, made).ID
		if state, failure := w.lastAttempt(t, "message_deliveries", "message_id", message); state != "failed" || !withholds(failure, sendsHidden, rlsHush) {
			t.Errorf("the message's attempt to %s: %s %q, want it failed under %q naming %s and %s", sendsHidden, state, failure, deliverymask.ProjectWithheldPrefix, sendsHidden, rlsHush)
		}
		mentioned := w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+hush+"/comments", map[string]any{
			"body": "Over to " + sendsHidden + ".", "mentions": []map[string]string{{"target": "session:" + sendsHidden}}, "delivery": "btw",
		})
		w.awaitWork(t)
		if mentioned.Code != http.StatusCreated {
			t.Fatalf("a comment on %s mentioning %s, which rlsOwner cannot see: %d %s, want 201: a refusal shows her the session exists",
				hush, sendsHidden, mentioned.Code, cutBody(mentioned.Body.String()))
		}
		comment := decodeBody[model.Comment](t, mentioned).ID
		if state, failure := w.lastAttempt(t, "comment_deliveries", "comment_id", comment); state != "failed" || !withholds(failure, sendsHidden, rlsHush) {
			t.Errorf("the mention's attempt to %s: %s %q, want it failed under %q naming %s and %s", sendsHidden, state, failure, deliverymask.ProjectWithheldPrefix, sendsHidden, rlsHush)
		}
		if sent := w.listener.sentTo(sendsHidden); sent != 0 {
			t.Errorf("the listener was asked for %d sends to %s, want none", sent, sendsHidden)
		}
	})
	t.Run("J2_a_reply_taking_a_role_target_is_judged_when_sent", func(t *testing.T) {
		t.Parallel()
		w := newSendsWorld(t, sendsSessions, nil)
		w.listener.hold("reviewer", sendsOutside)
		w.seeHush(t, true)
		hush := w.issue[rlsHush]
		root := w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+hush+"/messages", map[string]any{
			"body": "Review this.", "target": "role:reviewer", "delivery": "btw",
		})
		w.awaitWork(t)
		if root.Code != http.StatusCreated || w.listener.sentTo(sendsOutside) != 1 {
			t.Fatalf("a message on %s to role:reviewer, whose holder %s sees %s: %d %s, %d sends to it; want 201 and one send: the row proves nothing",
				hush, sendsOutside, rlsHush, root.Code, cutBody(root.Body.String()), w.listener.sentTo(sendsOutside))
		}
		w.seeHush(t, false)
		reply := w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+hush+"/messages", map[string]any{
			"body": "And this.", "in_reply_to": decodeBody[model.Message](t, root).ID,
		})
		w.awaitWork(t)
		if reply.Code != http.StatusCreated {
			t.Fatalf("rlsOwner's reply taking role:reviewer from its thread: %d %s, want 201", reply.Code, cutBody(reply.Body.String()))
		}
		replied := decodeBody[model.Message](t, reply)
		if replied.Target == nil || *replied.Target != "role:reviewer" {
			t.Fatalf("the reply's target is %v, want role:reviewer taken from its thread: the row proves nothing", replied.Target)
		}
		if state, failure := w.lastAttempt(t, "message_deliveries", "message_id", replied.ID); state != "failed" || !withholds(failure, sendsOutside, rlsHush) {
			t.Errorf("the reply's attempt to the role's holder %s, which no longer sees %s: %s %q, want it failed under %q naming %s and %s",
				sendsOutside, rlsHush, state, failure, deliverymask.ProjectWithheldPrefix, sendsOutside, rlsHush)
		}
		if sent := w.listener.sentTo(sendsOutside); sent != 1 {
			t.Errorf("the listener was asked for %d sends to %s, want the root's one alone", sent, sendsOutside)
		}
	})
	t.Run("J3_a_message_to_an_unheld_role_is_judged_when_sent", func(t *testing.T) {
		t.Parallel()
		w := newSendsWorld(t, sendsSessions, nil)
		messages := map[string]string{}
		for _, project := range []string{rlsOpen, rlsHush} {
			made := w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/messages", map[string]any{
				"body": "Whoever takes testing.", "target": "role:tester", "delivery": "btw",
			})
			w.awaitWork(t)
			if made.Code != http.StatusCreated {
				t.Fatalf("a message on %s to role:tester, which no session holds: %d %s, want 201", w.issue[project], made.Code, cutBody(made.Body.String()))
			}
			messages[project] = decodeBody[model.Message](t, made).ID
		}
		if sent := w.listener.targets(); len(sent) != 0 {
			t.Fatalf("the messages to a role nobody holds were sent to %v, want nobody: the row proves nothing", sent)
		}
		// The role's holder now is sendsOutside, which sees rlsOpen and not rlsHush: a Retry of
		// rlsOpen's message reaches it (the control), and of rlsHush's is withheld.
		w.listener.hold("tester", sendsOutside)
		for _, project := range []string{rlsOpen, rlsHush} {
			before := w.listener.sentTo(sendsOutside)
			if retried := w.as(t, rlsOwner, http.MethodPost, "/api/v1/messages/"+messages[project]+"/deliveries", map[string]any{"delivery": "btw"}); retried.Code != http.StatusCreated {
				t.Fatalf("a Retry of %s's message to role:tester: %d %s, want 201", project, retried.Code, cutBody(retried.Body.String()))
			}
			state, failure := w.lastAttempt(t, "message_deliveries", "message_id", messages[project])
			sent := w.listener.sentTo(sendsOutside) - before
			switch {
			case project == rlsOpen && (state != "sent" || sent != 1):
				t.Fatalf("a Retry of %s's message to role:tester, held by %s: attempt %s %q, %d sends; want it sent once: the row proves nothing", project, sendsOutside, state, failure, sent)
			case project == rlsHush && (state != "failed" || !withholds(failure, sendsOutside, rlsHush) || sent != 0):
				t.Errorf("a Retry of %s's message to role:tester, held by %s: attempt %s %q, %d sends; want it failed under %q naming %s and %s, and nothing sent",
					project, sendsOutside, state, failure, sent, deliverymask.ProjectWithheldPrefix, sendsOutside, rlsHush)
			}
		}
	})
}

// TestAPersonsUnfollowOfASessionSheCannotSeeIsMade holds that a person's unfollow of a session she
// cannot see is made, as the follow it undoes is (writeAskFollower, asks.Unfollow,
// needsSessionNodeOwner): rlsOwner follows sendsHidden to an ask of rlsOpen's issue, a project
// sendsHidden sees, and then unfollows it. The unfollow takes the follower row away and states the
// retraction of the ask's followed_by to the session under its own ask.follower_removed event, a
// tuple whose session end graph_tuples' policy refuses her while the session is hidden from her,
// so it is stated as the owner (U1). The control is the same follow and unfollow with no private
// project and every person a full member, where she sees every session (U2).
func TestAPersonsUnfollowOfASessionSheCannotSeeIsMade(t *testing.T) {
	t.Parallel()
	// followThenUnfollow has rlsOwner follow sendsHidden to a new ask of rlsOpen's issue and then
	// unfollow it, each answered 204, and holds the follower row gone and the retraction of the
	// ask's followed_by to the session stored under the unfollow's own event.
	followThenUnfollow := func(t *testing.T, w *sendsWorld) {
		t.Helper()
		ask := decodeBody[model.Ask](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+w.issue[rlsOpen]+"/asks", map[string]any{
			"question": "Who works this?", "options": []map[string]string{{"label": "Me"}, {"label": "Not me"}},
		}, http.StatusCreated)).ID
		follower := "/api/v1/asks/" + ask + "/followers/" + sendsHidden
		followed := w.as(t, rlsOwner, http.MethodPut, follower, nil)
		w.awaitWork(t)
		if followed.Code != http.StatusNoContent {
			t.Fatalf("rlsOwner's follow of %s to ask %s: %d %s, want 204", sendsHidden, ask, followed.Code, cutBody(followed.Body.String()))
		}
		// Only a marked follower row has a followed_by for its unfollow to retract.
		if marked := w.text(t, `select (node_kind is not null)::text from ask_followers where ask_id = $1 and session_id = $2`, ask, sendsHidden); marked != "true" {
			t.Fatalf("the follow of %s to ask %s left its follower row unmarked: the row proves nothing", sendsHidden, ask)
		}
		removed := w.as(t, rlsOwner, http.MethodDelete, follower, nil)
		w.awaitWork(t)
		if removed.Code != http.StatusNoContent {
			t.Fatalf("rlsOwner's unfollow of %s on ask %s: %d %s, want 204", sendsHidden, ask, removed.Code, cutBody(removed.Body.String()))
		}
		if held := w.text(t, `select exists (select 1 from ask_followers where ask_id = $1 and session_id = $2)::text`, ask, sendsHidden); held != "false" {
			t.Errorf("after the unfollow, ask %s's followers still hold %s", ask, sendsHidden)
		}
		unfollow := w.text(t, `
			select coalesce(string_agg(id::text, ','), '') from events
			where type = 'ask.follower_removed' and payload->>'ask_id' = $1 and payload->>'session_id' = $2
		`, ask, sendsHidden)
		if unfollow == "" || strings.Contains(unfollow, ",") {
			t.Fatalf("the events of ask %s hold the ask.follower_removed of %s %q, want one", ask, sendsHidden, unfollow)
		}
		retracted := w.text(t, `
			select count(*)::text from graph_tuples
			where from_kind = 'ask' and from_id = $1 and kind = 'followed_by' and to_kind = 'session' and to_id = $2
				and not asserted and source_event::text = $3
		`, ask, sendsHidden, unfollow)
		if retracted != "1" {
			t.Errorf("graph_tuples holds %s retractions of ask %s's followed_by to %s caused by the unfollow's event %s, want 1", retracted, ask, sendsHidden, unfollow)
		}
	}
	t.Run("U1_with_a_private_project_the_unfollow_is_made_under_its_event", func(t *testing.T) {
		t.Parallel()
		w := newSendsWorld(t, sendsSessions, nil)
		if w.agentsListed(t, rlsOwner, sendsHidden) {
			t.Fatalf("rlsOwner's agents list names %s while %s is private: the row proves nothing", sendsHidden, rlsHush)
		}
		followThenUnfollow(t, w)
	})
	t.Run("U2_with_no_private_project_the_same_unfollow_is_made", func(t *testing.T) {
		t.Parallel()
		w := newSendsWorld(t, sendsSessions, nil)
		w.exec(t, `update projects set visibility = 'public' where key = $1`, rlsHush)
		w.exec(t, `update people set member_kind = 'full' where member_kind = 'restricted'`)
		if !w.agentsListed(t, rlsOwner, sendsHidden) {
			t.Fatalf("rlsOwner's agents list does not name %s with no private project: the control proves nothing", sendsHidden)
		}
		followThenUnfollow(t, w)
	})
}

// frameClaimCounter counts statements, not round trips, on both stores. A send's snapshot starts
// at its existing claim statement and ends at the real listener boundary, before settlement.
// The public controls below hold that whole interval to its existing statement total.
type frameClaimCounter struct {
	statementCounter
	claims      int
	start       int
	beforeClaim func(int)
}

func (c *frameClaimCounter) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "public.dispatch_delivery_frame_limits()") {
		c.mu.Lock()
		c.claims++
		claim := c.claims
		c.start = len(c.sent)
		c.mu.Unlock()
		if c.beforeClaim != nil {
			c.beforeClaim(claim)
		}
	}
	return c.statementCounter.TraceQueryStart(ctx, conn, data)
}

func (c *frameClaimCounter) atSend() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	statements := make([]string, 0, len(c.sent)-c.start)
	for _, statement := range c.sent[c.start:] {
		statements = append(statements, statement.sql)
	}
	return statements
}

// frameAgentToken is the broker-issued token newFrameLimitsWorld stages: it proves sightHidden and
// acts for rlsOwner with the person scope, as a person's dev box session's token does.
const frameAgentToken = "a-broker-token-of-the-hidden-agent"

// frameLimitsWorld is the frame rows' world: the actor-sight world on a server that traces both
// stores and verifies broker-issued tokens, the stand-in listener's captured sends, and the caller
// that presents frameAgentToken.
type frameLimitsWorld struct {
	*actorSightWorld
	sends  *broadcastListener
	caller *brokerCaller
}

// newFrameLimitsWorld reuses the actor-sight world's projects and explicit session history.
// Its sending server traces both stores, and its recipient is tied to bob, who cannot see HUSH
// once it is private. The role route also exercises the next holder's shared reader.
func newFrameLimitsWorld(t *testing.T, counter *frameClaimCounter, intercept func(http.ResponseWriter, *http.Request) bool) *frameLimitsWorld {
	t.Helper()
	listener, sends := newBroadcastListener(t,
		`[{"session_id":"`+sightSeen+`","title":"Bob's recipient","capabilities":["btw","steer"]}]`,
		func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer" {
				_, _ = w.Write([]byte(`{"role":"reviewer","holder":"` + sightSeen + `","title":"Bob's recipient","capabilities":["btw","steer"]}`))
				return true
			}
			if intercept != nil {
				return intercept(w, r)
			}
			return false
		})
	broker, caller := ciphertokentest.NewStubBroker(t), newBrokerCaller(t)
	answer := personScopedTokenAnswer(caller.jkt)
	answer.Session, answer.Person = sightHidden, rlsOwner
	broker.Says(frameAgentToken, answer)
	w := newActorSightWorld(t)
	w.rlsServer = newRLSServer(t, w.database, rlsServerConfig{
		envoyURL: listener.URL, broker: broker, requestTracer: counter, system: storetest.TracedStore(t, w.database, counter),
	})
	seedExec(t, w.database, "tie the frame's recipient to bob",
		`insert into session_owners (session_id, login) values ($1, $2)`, sightSeen, rlsMember)
	return &frameLimitsWorld{actorSightWorld: w, sends: sends, caller: caller}
}

// frameNoteRequest is one write of kind on its mounted route, as rlsOwner or, with sessionAuthor,
// by sightHidden. An issue mention takes the session the existing actor-sight rows write as: the
// deployment token with the session's titled body actor. The direct message route
// (POST /api/v1/agents/{session_id}/messages) takes only a credential that holds the person scope
// (actingPerson), so the session writes it as production's agent does: through its broker-issued
// token, which proves the session and acts for its person. The message's author is then rlsOwner
// with an act that names sightHidden, which its frame names too. The request is built on the test's
// own goroutine.
func frameNoteRequest(t *testing.T, w *frameLimitsWorld, kind string, sessionAuthor bool) *http.Request {
	t.Helper()
	path := "/api/v1/agents/" + sightSeen + "/messages"
	body := map[string]any{"body": "A note whose delivered actor is checked.", "delivery": "btw"}
	switch kind {
	case "mention", "role mention":
		path = "/api/v1/issues/" + w.issue + "/comments"
		target := "session:" + sightSeen
		if kind == "role mention" {
			target = "role:reviewer"
		}
		body["mentions"] = []map[string]string{{"target": target}}
	}
	switch {
	case sessionAuthor && kind == "direct message":
		return w.caller.presenting(t, http.MethodPost, path, frameAgentToken, body)
	case sessionAuthor:
		body["actor"] = claimActorBody(sightHidden, sightHiddenTitle)
		return brokerRequest(t, http.MethodPost, path, body, "Bearer agent-token", "")
	}
	return withPerson(brokerRequest(t, http.MethodPost, path, body, "", ""), rlsOwner)
}

// hiddenFrameAuthor is the session-authored write's actor of kind as a reader who does not see
// sightHidden reads it (deliverymask.ReduceActor): a session's kind and id, or rlsOwner's act
// through the session, its session alone.
func hiddenFrameAuthor(kind string) model.Actor {
	if kind == "direct message" {
		return model.Actor{Kind: "user", ID: rlsOwner, Act: &model.ActorAct{Session: sightHidden}, Proven: true}
	}
	return model.Actor{Kind: "session", ID: sightHidden}
}

// wholeFrameAuthor reports whether actor is the session-authored write's actor of kind with what a
// reader who does not see sightHidden loses: the session's title, or the proven act and its scopes.
func wholeFrameAuthor(kind string, actor model.Actor) bool {
	if kind == "direct message" {
		return actor.Kind == "user" && actor.ID == rlsOwner && actor.Act != nil && actor.Act.Session == sightHidden &&
			actor.Act.SessionProven && len(actor.Act.Scopes) > 0
	}
	return actor.Kind == "session" && actor.ID == sightHidden && actor.Origin != nil
}

// requireWholeFrameAuthor fails unless raw is want, whole (wholeFrameAuthor).
func requireWholeFrameAuthor(t *testing.T, kind, what string, raw json.RawMessage, want model.Actor) {
	t.Helper()
	var got model.Actor
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: decode %s: %v", what, raw, err)
	}
	if !reflect.DeepEqual(got, want) || !wholeFrameAuthor(kind, got) {
		t.Errorf("%s = %s, want the stored actor whole: %+v", what, raw, want)
	}
}

// frameNote is sightHidden's write of kind, served on a goroutine of its own while the row moves
// the server's clock. A direct message answers only once its attempt settles, so any answer before
// the row's fact is the failure. A comment answers 201 before its mention is sent, from the mention
// sender's lane (sendCommentMention), so only another answer is; the mention's attempt settling
// before its retry is armed is that failure.
type frameNote struct {
	w       *frameLimitsWorld
	kind    string
	posted  <-chan *httptest.ResponseRecorder
	answer  *httptest.ResponseRecorder
	comment string
}

// serveFrameNote starts sightHidden's write of kind (frameNoteRequest). The request is built on
// the test's goroutine, and only the handler runs on the goroutine.
func serveFrameNote(t *testing.T, w *frameLimitsWorld, kind string) *frameNote {
	t.Helper()
	request := frameNoteRequest(t, w, kind, true)
	posted := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		w.handler.ServeHTTP(response, request)
		posted <- response
	}()
	return &frameNote{w: w, kind: kind, posted: posted}
}

// took keeps the write's answer, which came before what, and fails at once unless it is a
// comment's 201, which comes before its mention's sends.
func (n *frameNote) took(t *testing.T, response *httptest.ResponseRecorder, what string) {
	t.Helper()
	n.answer = response
	if n.kind == "direct message" || response.Code != http.StatusCreated {
		t.Fatalf("the %s answered %d %s before %s", n.kind, response.Code, cutBody(response.Body.String()), what)
	}
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &comment); err != nil || comment.ID == "" {
		t.Fatalf("decode the comment's answer %s: %v", cutBody(response.Body.String()), err)
	}
	n.comment = comment.ID
}

// await waits for reached, a fact of the write's first try (took).
func (n *frameNote) await(t *testing.T, what string, reached <-chan struct{}) {
	t.Helper()
	ctx := testwait.Context(t)
	posted := n.posted
	if n.answer != nil {
		posted = nil
	}
	for {
		select {
		case <-reached:
			return
		case response := <-posted:
			n.took(t, response, what)
			posted = nil
		case <-ctx.Done():
			t.Fatalf("gave up waiting for %s: %v", what, context.Cause(ctx))
		}
	}
}

// awaitRetry waits until fake holds the attempt's retry at at, and fails at once where the write
// ends first: its answer (took), or a comment's mention attempt settled with no retry, read on the
// untraced store so the counter sees nothing of it.
func (n *frameNote) awaitRetry(t *testing.T, fake *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	testwait.Until(t, what+" armed for "+at.Format(time.RFC3339Nano), func() (struct{}, bool) {
		if n.answer == nil {
			select {
			case response := <-n.posted:
				n.took(t, response, what)
			default:
			}
		}
		if slices.ContainsFunc(fake.Armed(), at.Equal) {
			return struct{}{}, true
		}
		if n.comment != "" {
			var state string
			if err := n.w.database.Pool.QueryRow(t.Context(), `
				select coalesce((select state from comment_deliveries where comment_id = $1 order by attempt desc limit 1), 'pending')
			`, n.comment).Scan(&state); err != nil {
				t.Fatalf("read the mention's attempt: %v", err)
			}
			if state != "pending" {
				t.Fatalf("the mention's attempt settled %s before %s", state, what)
			}
		}
		return struct{}{}, false
	})
}

// result is the write's answer, waiting for it where it has not come.
func (n *frameNote) result(t *testing.T, what string) *httptest.ResponseRecorder {
	t.Helper()
	if n.answer == nil {
		n.answer = testwait.Receive(t, what, n.posted)
	}
	return n.answer
}

// sentPostFrame decodes only fields the rows inspect, from an actual listener request.
type sentPostFrame struct {
	Event struct {
		Actor   model.Actor `json:"actor"`
		Payload struct {
			ID     string      `json:"id"`
			Author model.Actor `json:"author"`
		} `json:"payload"`
	} `json:"event"`
	Delivery struct {
		Attempt int `json:"attempt"`
	} `json:"delivery"`
}

func readSentPostFrame(t *testing.T, send listenerSend) sentPostFrame {
	t.Helper()
	var carried string
	var frame sentPostFrame
	if err := json.Unmarshal(send.frame, &carried); err != nil {
		t.Fatalf("decode the listener's payload: %v", err)
	}
	if err := json.Unmarshal([]byte(carried), &frame); err != nil {
		t.Fatalf("decode the delivered frame: %v", err)
	}
	return frame
}

// A session-authored issue mention and direct message cost exactly what their person-authored
// controls cost between the existing claim and the real send. The session writes the direct
// message through its person-scoped broker token (frameNoteRequest). The fixed ceilings make one
// added statement fail even if it is added to both writers' paths.
func TestAllPublicDeliveryFramesAddNoStatements(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"mention", "direct message"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			counter := &frameClaimCounter{}
			var mu sync.Mutex
			var statements [][]string
			w := newFrameLimitsWorld(t, counter, func(_ http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
					mu.Lock()
					statements = append(statements, counter.atSend())
					mu.Unlock()
				}
				return false
			})
			wantStatements := 2 // claim and commit; an issue-less send reads no project.
			if kind == "mention" {
				// Claim, commit, issue's project, recipient's project sight, private send form.
				wantStatements = 5
			}
			for _, sessionAuthor := range []bool{false, true} {
				response := w.serve(t, frameNoteRequest(t, w, kind, sessionAuthor))
				if response.Code != http.StatusCreated {
					t.Fatalf("post the %s, session author %t: %d %s", kind, sessionAuthor, response.Code, response.Body.String())
				}
				w.awaitWork(t)
				var posted struct {
					ID     string      `json:"id"`
					Author model.Actor `json:"author"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &posted); err != nil {
					t.Fatal(err)
				}
				w.sends.Lock()
				captured := slices.Clone(w.sends.sends)
				w.sends.Unlock()
				if len(captured) != len(statements) || len(captured) == 0 {
					t.Fatalf("the listener captured %d sends and %d statement intervals", len(captured), len(statements))
				}
				frame := readSentPostFrame(t, captured[len(captured)-1])
				if frame.Event.Payload.ID != posted.ID || frame.Delivery.Attempt != 1 ||
					!reflect.DeepEqual(frame.Event.Actor, posted.Author) || !reflect.DeepEqual(frame.Event.Payload.Author, posted.Author) {
					t.Errorf("the all-public %s frame = %+v, want post %s at attempt 1 with its whole actor %+v", kind, frame, posted.ID, posted.Author)
				}
				if sessionAuthor && !wholeFrameAuthor(kind, posted.Author) {
					t.Fatalf("the session-authored control has no whole actor: %+v", posted.Author)
				}
			}
			if len(statements) != 2 {
				t.Fatalf("%d sends, want the person and session controls once each", len(statements))
			}
			for index, ran := range statements {
				if len(ran) != wantStatements {
					t.Errorf("%s writer %d ran %d statements from claim through send, want exactly %d:\n%s", kind, index, len(ran), wantStatements, strings.Join(ran, "\n---\n"))
				}
			}
			if len(statements[0]) != len(statements[1]) {
				t.Errorf("the %s's session author adds %d statements over its person control", kind, len(statements[1])-len(statements[0]))
			}
		})
	}
}

// The same real attempt first sends while HUSH is public, then retries after HUSH becomes
// private at the listener boundary. Its second frame must reduce the actor, including on the
// role's shared lane, whose reader needs Private as well as Hides.
func TestDeliveryFramesReadFreshLimitsForEveryTry(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"mention", "direct message", "role mention"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			counter := &frameClaimCounter{}
			var world *frameLimitsWorld
			var first listenerSend
			var flipErr error
			var calls atomic.Int32
			flipped := make(chan struct{})
			w := newFrameLimitsWorld(t, counter, func(answer http.ResponseWriter, request *http.Request) bool {
				if request.Method != http.MethodPost || request.URL.Path != "/v1/messages/send" || calls.Add(1) != 1 {
					return false
				}
				var input struct {
					Payload json.RawMessage `json:"payload"`
				}
				flipErr = json.NewDecoder(request.Body).Decode(&input)
				first.frame = input.Payload
				if flipErr == nil {
					_, flipErr = world.database.Pool.Exec(request.Context(),
						`update projects set visibility = 'private' where key = $1`, rlsHush)
				}
				close(flipped)
				answer.WriteHeader(http.StatusServiceUnavailable)
				return true
			})
			world = w
			fake := clocktest.New(time.Now())
			testcleanup.Add(t, func() { fake.Advance(time.Hour) })
			w.served.deps.Clock = fake
			note := serveFrameNote(t, w, kind)
			note.await(t, "the first send to change HUSH's privacy", flipped)
			if flipErr != nil {
				t.Fatalf("change privacy at the first send: %v", flipErr)
			}
			retryAt := fake.Now().Add(takeoverFirstBackoff)
			note.awaitRetry(t, fake, "the same attempt's retry after the first send failed", retryAt)
			fake.Set(retryAt)
			response := note.result(t, "the write to answer after its retry")
			if response.Code != http.StatusCreated {
				t.Fatalf("post the %s: %d %s", kind, response.Code, response.Body.String())
			}
			w.awaitWork(t)
			w.sends.Lock()
			captured := slices.Clone(w.sends.sends)
			w.sends.Unlock()
			if len(captured) != 1 || calls.Load() != 2 || counter.claims != 2 {
				t.Fatalf("%s: %d retried sends, %d listener calls and %d claim reads, want 1, 2 and 2", kind, len(captured), calls.Load(), counter.claims)
			}
			before, after := readSentPostFrame(t, first), readSentPostFrame(t, captured[0])
			if !wholeFrameAuthor(kind, before.Event.Actor) ||
				!reflect.DeepEqual(before.Event.Actor, before.Event.Payload.Author) {
				t.Fatalf("the first public frame has no whole session-authored actor: %+v", before)
			}
			bare := hiddenFrameAuthor(kind)
			if !reflect.DeepEqual(after.Event.Actor, bare) || !reflect.DeepEqual(after.Event.Payload.Author, bare) {
				t.Errorf("the second, private %s frame kept its actor: %+v", kind, after)
			}
			if before.Event.Payload.ID != after.Event.Payload.ID || before.Delivery.Attempt != 1 || after.Delivery.Attempt != 1 {
				t.Errorf("the two tries did not keep the same post and attempt: %+v, %+v", before, after)
			}
			table, column, eventType := "message_deliveries", "message_id", "message.created"
			if kind != "direct message" {
				table, column, eventType = "comment_deliveries", "comment_id", "comment.created"
			}
			var attempts int
			var state string
			if err := w.database.Pool.QueryRow(t.Context(), `select count(*), min(state) from `+table+` where `+column+` = $1`,
				after.Event.Payload.ID).Scan(&attempts, &state); err != nil || attempts != 1 || state != "sent" {
				t.Errorf("the %s's stored attempt: count %d, state %q, error %v; want one sent attempt", kind, attempts, state, err)
			}
			var storedActor, storedAuthor []byte
			if err := w.database.Pool.QueryRow(t.Context(),
				`select actor, payload->'author' from events where type = $1 and payload->>'id' = $2`,
				eventType,
				after.Event.Payload.ID).Scan(&storedActor, &storedAuthor); err != nil {
				t.Fatal(err)
			}
			requireWholeFrameAuthor(t, kind, "the unchanged stored event actor", storedActor, before.Event.Actor)
			requireWholeFrameAuthor(t, kind, "the unchanged stored payload author", storedAuthor, before.Event.Payload.Author)
		})
	}
}

// A real SQL read inside the owner-run function fails, not the claim's write. The production
// exception arm reports the unread pair, the first try sends nothing, and the existing retry
// reads the restored function and sends the same attempt once.
func TestAnUnreadDeliveryFrameLimitsReadSendsNothingAndRetries(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"mention", "direct message"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			counter := &frameClaimCounter{}
			w := newFrameLimitsWorld(t, counter, nil)
			var definition string
			if err := w.database.Pool.QueryRow(t.Context(),
				`select pg_get_functiondef('public.dispatch_delivery_frame_limits()'::regprocedure)`).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			const probe = "member_kind = 'restricted'"
			if strings.Count(definition, probe) != 1 {
				t.Fatalf("the frame-limits function does not hold its one limited-member probe")
			}
			unread := strings.Replace(definition, probe, "member_kind = current_setting('dispatch.test_frame_limits_missing')", 1)
			if _, err := w.database.Pool.Exec(t.Context(), unread); err != nil {
				t.Fatal(err)
			}
			var limits deliverymask.Limits
			if err := w.database.Pool.QueryRow(t.Context(), `select * from public.dispatch_delivery_frame_limits()`).
				Scan(&limits.Private, &limits.Hides, &limits.Failure); err != nil || !strings.Contains(limits.Failure, "dispatch.test_frame_limits_missing") {
				t.Fatalf("the real fact read = %+v, %v; want the production function's explicit read failure", limits, err)
			}
			firstClaim := make(chan struct{})
			var restoreErr error
			var sentBeforeRetry int
			counter.beforeClaim = func(claim int) {
				switch claim {
				case 1:
					close(firstClaim)
				case 2:
					sentBeforeRetry = len(w.sends.targets())
					_, restoreErr = w.database.Pool.Exec(t.Context(), definition)
				}
			}
			// The fixture's direct probe above is outside both traced stores and counts no claim.
			fake := clocktest.New(time.Now())
			testcleanup.Add(t, func() { fake.Advance(time.Hour) })
			w.served.deps.Clock = fake
			note := serveFrameNote(t, w, kind)
			note.await(t, "the first claim with the unread fact pair", firstClaim)
			retryAt := fake.Now().Add(takeoverFirstBackoff)
			note.awaitRetry(t, fake, "the frame-read failure's existing retry", retryAt)
			fake.Set(retryAt)
			response := note.result(t, "the write to answer after the fact read recovered")
			w.awaitWork(t)
			if restoreErr != nil || response.Code != http.StatusCreated {
				t.Fatalf("restore the fact read: %v; post the %s: %d %s", restoreErr, kind, response.Code, response.Body.String())
			}
			if sentBeforeRetry != 0 || len(w.sends.targets()) != 1 || counter.claims != 2 {
				t.Errorf("the %s sent %d before retry, %d total, after %d claims; want 0, 1 and 2", kind, sentBeforeRetry, len(w.sends.targets()), counter.claims)
			}
			w.sends.Lock()
			captured := slices.Clone(w.sends.sends)
			w.sends.Unlock()
			if len(captured) == 1 {
				frame := readSentPostFrame(t, captured[0])
				if frame.Delivery.Attempt != 1 || !wholeFrameAuthor(kind, frame.Event.Actor) {
					t.Errorf("the recovered send changed attempt or lost its public actor: %+v", frame)
				}
			}
		})
	}
}
