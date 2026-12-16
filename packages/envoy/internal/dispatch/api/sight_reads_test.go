package api

// sight_reads_test.go holds the reads whose own statements bind their caller's viewer
// (sightFiltered) to what that viewer sees: the session lists and the known-session records by
// access.SessionClause, a stop of a session's turn by access.SessionContentClause, the people
// lists by access.PersonClause, and the related-check counts, the handoffs, the near-copy records,
// the architecture sources, the Legion admission blocks and an issue's check results by the
// project rule. It holds beside them the reads of a row of one project that list or name the
// sessions of another - an issue's collaborators, the subscribers of an issue and of a document,
// and the decider of a decision - which bind the same session rule in their own handlers. It also
// gives the mounted walk (sight_walk_test.go) what those rows read of HIDDEN.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sightNobodysID is a uuid no row holds, the value a row read by id is sent at a project's values
// that hold no such row.
const sightNobodysID = "00000000-0000-4000-8000-000000000000"

// sightNobodysSession is a session id nothing records.
const sightNobodysSession = "session-nobody-holds-0001"

// rosterEntry is one session of the listener's session list (GET /v1/sessions), live.
func rosterEntry(session, title string) map[string]any {
	return map[string]any{
		"session_id": session, "title": title, "dir": "/w/" + session, "machine_id": "example-listener",
		"roles": []string{}, "capabilities": []string{"btw"}, "last_seen": 100, "state": "live",
	}
}

// listSessions adds sessions to the tour's listener's session list and ends the stored copy of it
// (route_roster), so the next read of the list asks the listener again.
func (tour *routeTour) listSessions(t *testing.T, sessions ...map[string]any) {
	t.Helper()
	tour.listener.mu.Lock()
	tour.listener.sessions = append(tour.listener.sessions, sessions...)
	tour.listener.mu.Unlock()
	seedExec(t, tour.database, "end the stored copy of the listener's sessions", `update route_roster set expires_at = now() - interval '1 second'`)
}

// seedHiddenSessionReads writes what this file's rows read of HIDDEN, before HIDDEN turns private:
// HIDDEN's session in the listener's session list, a related check of HIDDEN's issue, a near-copy
// record of a create in HIDDEN, one of a create in SEEN under HIDDEN's issue, which a read of
// SEEN's records must not name to a viewer that does not see HIDDEN, and a word sightControl asked
// about in HIDDEN. It also makes HIDDEN's session the writer of records of SEEN, which every
// viewer reads, so the walk holds every route that answers one to the answer hold
// (answer_hold.go): a handoff of SEEN's issue, SEEN's result and its retraction where the fixture
// holds a result, a near-copy record, an architecture source and a spec source of SEEN, a deploy,
// the claim of SEEN's issue, a comment on SEEN's issue and one on SEEN's document, SEEN's document
// itself, and an event of SEEN's issue whose payload names the session bare, as an actor and as a
// route target (seedHiddenReads makes it the writer of SEEN's Legion daemon and of the delivery
// settings once those are written). The claim, the comments and the document are read by answers
// encoded as their own bytes too - a kept comment list, an issue's references - which pass through
// the hold as every JSON answer does.
//
// It gives that session what the lists of sessions and the decisions of SEEN answer of it beside
// its id, each holding HIDDEN, so the mounted walk reads a row of it answered to a viewer that
// does not see HIDDEN as a leak and not as the blank the hold leaves: the title it stamped on its
// writes (sightHiddenTitle, which the collaborators of an issue and a decision's decider name),
// its subscription to the topics of each project's issue and document (which the subscriber lists
// name with the title the registry holds for it, its state and its topics), and a decision of
// SEEN's issue it decided (seedHiddenSessionDecision).
func seedHiddenSessionReads(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	tour.listSessions(t, rosterEntry(f.hiddenSession, sightHiddenRosterTitle))
	seedExec(t, tour.database, "record a related check of HIDDEN's issue", `
		insert into related_checks (project_key, source_kind, source_issue_key, actor_kind, actor_id, outcome, reason, total_ms)
		values ($1, 'issue', $2, 'user', 'alice', 'not_made', 'blank_text', 1)`, sightHidden, f.hidden.issue)
	for _, record := range []struct{ project, issue, parent string }{
		{sightHidden, f.hidden.issue, ""},
		{sightSeen, f.seen.issue, f.hidden.issue},
	} {
		seedExec(t, tour.database, "record a near-copy check of a create in "+record.project, `
			insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec_sha256, parent_key,
				issue_key, refuse_score, nudge_score)
			values ($1, 'user', 'alice', 'passed', false, 'A near copy', repeat('0', 64), nullif($2::text, ''), $3, 0.9, 0.5)`,
			record.project, record.parent, record.issue)
	}
	seedWordAsked(t, tour.database, sightControl, sightHidden, "HIDDEN-jargon")
	for what, statement := range map[string]string{
		"a handoff of SEEN's issue": `insert into handoffs (issue_key, phase, version, body, author)
			values ($2, 'review', 7, '{}', ` + hiddenWriter + `)`,
		"SEEN's result": `update check_results set session = $1, actor = ` + hiddenWriter + ` where id::text = $3`,
		"the retraction of SEEN's result": `insert into check_result_retractions (result_id, reason, session, actor)
			select id, 'Recorded against the wrong build.', $1, ` + hiddenWriter + ` from check_results where id::text = $3`,
		"a near-copy check in SEEN": `insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title,
			spec_sha256, issue_key, refuse_score, nudge_score)
			values ($4, 'session', $1, 'passed', false, 'Written by a session', repeat('0', 64), $2, 0.9, 0.5)`,
		"an architecture source of SEEN": `insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ($4, 'example-org/seen-architecture', 'main', 1, ` + hiddenWriter + `)`,
		"a spec source of SEEN": `insert into spec_sources (project_key, repo, branch, created_by)
			values ($4, 'example-org/seen-specs', 'main', ` + hiddenWriter + `)`,
		"a deploy": `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
			values ('` + sightDeployRepo + `', 'renderer', repeat('a', 40), now(), 'route', '', ` + hiddenWriter + `)`,
		"the claim of SEEN's issue": `update issues set claimed_by = ` + hiddenWriter + `, claimed_at = now() where key = $2`,
		"a comment on SEEN's issue": `insert into comments (issue_key, author, body)
			values ($2, ` + hiddenWriter + `, 'A remark on SEEN by another project''s session.')`,
	} {
		seedExec(t, tour.database, "make HIDDEN's session the writer of "+what,
			`with seed as (select $1::text, $2::text, $3::text, $4::text) `+statement, f.hiddenSession, f.seen.issue, f.seen.result, sightSeen)
	}
	for what, statement := range map[string]string{
		"a comment on SEEN's document": `insert into comments (artifact_id, author, body)
			select id, ` + hiddenWriter + `, 'A remark on SEEN''s document by another project''s session.' from artifacts where id::text = $2`,
		"SEEN's document": `update artifacts set created_by = ` + hiddenWriter + ` where id::text = $2`,
	} {
		seedExec(t, tour.database, "make HIDDEN's session the writer of "+what,
			`with seed as (select $1::text, $2::text) `+statement, f.hiddenSession, f.seen.document)
	}
	// The event takes the issue's next sequence number, as the broker appends one, so a write the
	// walk or a seed makes on SEEN's issue later appends after it.
	seedExec(t, tour.database, "write an event of SEEN's issue that names HIDDEN's session", `
		with bumped as (update issues set last_seq = last_seq + 1 where key = $2 returning last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $2, bumped.last_seq, 'comment.created', `+hiddenWriter+`,
			jsonb_build_object('comment', jsonb_build_object('id', gen_random_uuid()::text, 'issue_key', $2, 'author', `+hiddenWriter+`,
				'body', 'A remark on SEEN.'), 'route', 'session:' || $1, 'suppressed_route_session_id', $1, 'ask_sessions', jsonb_build_array($1)),
			false
		from bumped`, f.hiddenSession, f.seen.issue)
	seedExec(t, tour.database, "stamp the title of HIDDEN's session", `
		insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`, f.hiddenSession, sightHiddenTitle)
	// The session follows the topics of both projects' issues and documents. The rows of SEEN are
	// what a viewer that does not see HIDDEN must not be answered; the rows of HIDDEN are what its
	// control reads there, since a session of the tour that follows a topic and holds neither a
	// pair of a project nor a listener record of its own reaches no viewer but its own
	// (access.SessionClause), and a subscriber list of HIDDEN that answered the control nothing of
	// HIDDEN would leave the walk nothing to read.
	topics := []string{}
	for _, followed := range []struct{ project, issue, document string }{
		{sightSeen, f.seen.issue, f.seen.document},
		{sightHidden, f.hidden.issue, f.hidden.document},
	} {
		topics = append(topics, issueSubscriberBase(followed.issue)+".>",
			documentSubscriberBase(followed.project, f.lookup(`select slug from artifacts where id::text = $1`, followed.document))+".>")
	}
	tour.listener.mu.Lock()
	tour.listener.interests[f.hiddenSession] = topics
	tour.listener.mu.Unlock()
	seedHiddenSessionDecision(t, tour, f)
}

// sightHiddenTitle is the title HIDDEN's session stamped on what it wrote (session_titles), which
// the reads that name a session by its stored title answer: the collaborators of an issue and the
// decider of a decision. It holds HIDDEN, so an answer of it to a viewer that does not see HIDDEN
// is a leak the mounted walk reports. It is no Legion title (`Legion <role> · <key>`), which the
// passes that read a session's title for its role parse out of one.
const sightHiddenTitle = "The HIDDEN session's own title"

// sightHiddenRosterTitle is the title the listener's registry holds for HIDDEN's session, which
// the reads that name a session by its running record answer: the session lists and the
// subscribers of an issue and of a document. It holds HIDDEN as sightHiddenTitle does.
const sightHiddenRosterTitle = "HIDDEN's session"

// sightSeenDecisionBlock is the block of SEEN's own decision that HIDDEN's session decided
// (seedHiddenSessionDecision). Its words name no row of HIDDEN: the decision is SEEN's, and its
// decider alone is of another project.
const sightSeenDecisionBlock = "seen-keeps-its-own-counsel"

// seedHiddenSessionDecision writes a decision of SEEN's issue whose decider is HIDDEN's session: a
// document of the issue, and the `decision` block inserted into it by that session, which the
// decision's decided_by then names, since a decision's decider is the person or session that
// introduced its block (refs.PlanDecisionNodes). The read of SEEN's decisions names that session
// and its title to a viewer that sees HIDDEN, and the hidden actor's shape to every other
// (decidersSeenBy). The decision read back holds the seed to having written one.
func seedHiddenSessionDecision(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	choices := tour.issueDocument(t, f.seen.issue, "choices.md", "# Choices\n\nSEEN's own choices.\n")
	decided := sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+choices.ID+"/edits", map[string]any{
		"actor": map[string]any{"kind": "session", "id": f.hiddenSession},
		"ops": []map[string]string{{
			"op": "insert", "after": "end",
			"markdown": ":::decision{#" + sightSeenDecisionBlock + "}\nSEEN keeps its own counsel.\n:::\n",
		}},
	})
	if decided.Code != http.StatusOK {
		t.Fatalf("write SEEN's decision as HIDDEN's session: %d %s", decided.Code, decided.Body.String())
	}
	awaitSettled(t, tour.database, choices.ID)
	entries := readEntries(t, tour.handler, f.seen.issue)
	for _, entry := range entries {
		if entry.DecidedBy != nil && entry.DecidedBy.Kind == graphstore.KindSession && entry.DecidedBy.ID == f.hiddenSession {
			return
		}
	}
	t.Fatalf("no decision of %s is decided by HIDDEN's session %s: %+v", f.seen.issue, f.hiddenSession, entries)
}

// hiddenWriter is the actor of the session $1 names, as a statement of seedHiddenSessionReads binds
// HIDDEN's session.
const hiddenWriter = `jsonb_build_object('kind', 'session', 'id', $1::text)`

// sightDeployRepo is the repository of the deploy seedHiddenSessionReads records.
const sightDeployRepo = "example-org/widgets"

// seedWordAsked records that person asked about word with a Define in project, or on a document
// of no project where project is "".
func seedWordAsked(t *testing.T, database *store.Store, person, project, word string) {
	t.Helper()
	seedExec(t, database, person+" asked about "+word, `
		insert into word_questions (source, text_key, person, project, written_at, day, verdict, words, state)
		values ('define', 'sight:' || $1 || ':' || $3, $1, nullif($2::text, ''), now(), current_date, 'asks_word_meaning', array[$3::text], 'done')`,
		person, project, word)
}

// sessionQueries are the calls the reads of a session by id take, HIDDEN's own session at HIDDEN's
// values and a session nothing records at another project's; the call the words read takes,
// sightControl's words; and the call the near-copy list takes, which refuses a call that names no
// project and is sent no key the walk would fill (it refuses an undeclared one), its project's own.
// A row served at both versions is walked at each version's path, so each version's path is named.
func (f *sightFixture) sessionQueries(route apiRoute, of projectFixture) []url.Values {
	switch route.Pattern {
	case "/api/v1/agents/states", "/api/v2/agents/states", "/api/v1/agents/known", "/api/v2/known-sessions":
		session := sightNobodysSession
		if of.key == sightHidden {
			session = f.hiddenSession
		}
		return []url.Values{{"id": {session}}}
	case "/api/v1/words", "/api/v2/words":
		return []url.Values{{"reader": {sightControl}}}
	case "/api/v1/deploys", "/api/v2/deploys":
		if route.Method != http.MethodGet {
			return nil
		}
		return []url.Values{{"repo": {sightDeployRepo}}}
	case "/api/v1/near-copy-checks":
		return []url.Values{{"project": {of.key}}}
	}
	return nil
}

// readsPathValue is the value of of's fixture a wildcard of the rows this file and
// sight_refs_reads_test.go and sight_org_reads_test.go hold takes, and false for every other: a
// handoff by id (the handoff the seeds write on HIDDEN's issue), a near-copy record by id (the
// project's first), and those the other two files' rows name.
func (f *sightFixture) readsPathValue(route apiRoute, wildcard string, of projectFixture) (string, bool) {
	switch {
	case wildcard == "id" && strings.HasSuffix(route.Pattern, "/handoffs/{id}"):
		if of.key == sightHidden && f.hiddenHandoff != "" {
			return f.hiddenHandoff, true
		}
		return sightNobodysID, true
	case wildcard == "id" && strings.HasSuffix(route.Pattern, "/near-copy-checks/{id}"):
		if id := f.lookup(`select id::text from near_copy_checks where project_key = $1 order by created_at, id limit 1`, of.key); id != "x" {
			return id, true
		}
		return sightNobodysID, true
	}
	if value, held := f.refsPathValue(route, wildcard, of); held {
		return value, true
	}
	return f.orgPathValue(route, wildcard, of)
}

// readsCalls are the calls the rows of this file and of sight_refs_reads_test.go and
// sight_org_reads_test.go add to the walk (calls): each query on the row's filled path, every value
// it sends counted as sent, and the spellings the reference rows answer a sent reference in
// (refsEchoes) counted as sent too.
func (f *sightFixture) readsCalls(route apiRoute, of projectFixture, path string, sent []string) []sightCall {
	var calls []sightCall
	add := func(queries []url.Values, echoes []string) {
		for _, query := range queries {
			held := append(slices.Clone(sent), echoes...)
			for _, values := range query {
				held = append(held, values...)
			}
			calls = append(calls, sightCall{target: path + "?" + query.Encode(), sent: held})
		}
	}
	add(f.sessionQueries(route, of), nil)
	add(f.refsQueries(route, of), f.refsEchoes(route, of))
	add(f.orgQueries(route, of), nil)
	return calls
}

// sightViewers are the fixture's three viewers, and whether each sees HIDDEN.
var sightViewers = []struct {
	login      string
	seesHidden bool
}{{sightRestricted, false}, {sightOutsider, false}, {sightControl, true}}

// TestTheSessionReadsNameAHiddenSessionToNoViewerWhoDoesNotSeeIt: the session lists, the session
// states and the known-session records name HIDDEN's session to sightControl alone, and name SEEN's
// session, which acted in a public project, to every viewer, while HIDDEN is private; once no
// project is private, sightOutsider is named HIDDEN's session too.
func TestTheSessionReadsNameAHiddenSessionToNoViewerWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	const seenSession = "session-of-SEEN-0001"
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		tour.listSessions(t, rosterEntry(f.hiddenSession, "HIDDEN's session"), rosterEntry(seenSession, "SEEN's session"))
		seedExec(t, f.rig.database, "place SEEN's session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
			seenSession, sightSeen)
	})
	asked := url.Values{"id": {f.hiddenSession, seenSession}}.Encode()
	reads := []string{
		"/api/v1/agents", "/api/v2/agents?limit=200", "/api/v2/agents/states?" + asked,
		"/api/v1/agents/known?" + asked, "/api/v2/known-sessions?" + asked,
	}
	read := func(t *testing.T, path, login string, seesHidden bool) {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", path, login, response.Code, response.Body.String())
		}
		body := response.Body.String()
		if strings.Contains(body, f.hiddenSession) != seesHidden {
			t.Errorf("%s as %s names HIDDEN's session: %t, want %t: %s", path, login, !seesHidden, seesHidden, body)
		}
		if !strings.Contains(body, seenSession) {
			t.Errorf("%s as %s does not name SEEN's session, which acted in a public project: %s", path, login, body)
		}
	}
	for _, path := range reads {
		for _, viewer := range sightViewers {
			read(t, path, viewer.login, viewer.seesHidden)
		}
	}
	f.hiddenNoLonger(t)
	for _, path := range reads {
		read(t, path, sightOutsider, true)
	}
}

// TestTheIssueRowReadsNameNoSessionTheCallerDoesNotSee: HIDDEN's session worked SEEN's issue - it
// posted on it, follows the topics of the issue and of SEEN's document, and decided a decision of
// the issue - and stamped a title of its own (seedHiddenSessionReads). sightControl, which sees
// HIDDEN, reads that session and its title in each read that names it: the collaborators of the
// issue, the subscribers of the issue and of the document, each in both versions, and the
// decisions of the issue. sightOutsider, which does not see HIDDEN, reads none of its title, its
// state, its role, its topics or its timing: each list is the control's less that one row, and
// its total counts the rows left, so no count says a session of a project it does not see worked
// the issue or follows it; the decision, a row of the issue, stays, with its decider answered as
// the hidden actor it is. Once HIDDEN is no longer private the outsider reads what the control
// reads.
//
// The answer hold (answer_hold.go) blanks HIDDEN's session id in every answer to the outsider, so
// a row a list keeps for that session still stands, its id empty: a control of a list fails at
// the line that reads what the hold does not blank, the title or the count. A decision's decider
// is an actor, and the hold answers a hidden session's actor as its kind and a blank id alone, its
// title gone with the rest, so the mounted read of the decisions cannot tell whether the read
// held its decider itself. The deciders the read holds (decidersSeenBy) are therefore read on the
// read's own value too, decisionEntries called with each caller's viewer, before any hold.
//
// Controls, each a scratch change that fails the test:
//   - in collaboratorAgents, drop the sessionRowsSeenBy call: the outsider's two collaborator
//     reads fail at "the outsider reads the collaborators of SEEN's issue naming HIDDEN" and at
//     "lists 1 of 1 rows to the control and 1 of 1 to the outsider";
//   - in subscribersOf, drop it: the four subscriber reads fail at the same two lines;
//   - in sessionRowsSeenBy, return rows before the viewer is read: all six fail there;
//   - in sessionRowsSeenBy, drop every row instead (`return !seen[session(row)]` to `return
//     true`): "the control reads ... without HIDDEN's session" fails for all six;
//   - in decisionEntries, delete the `if err := decidersSeenBy(ctx, tx, entries); ...` statement:
//     the decider keeps its id, which decisionDeciderTitles then names, and the outsider's direct
//     read fails at "the decisions read holds for outsider@example.com the decision
//     seen-keeps-its-own-counsel decided by {Kind:session ID:<HIDDEN's session> Title:The HIDDEN
//     session's own title}, want {Kind:session ID: Title:}". The mounted read does not fail under
//     this control alone: the hold answers that decider {"kind":"session","id":""};
//   - delete that statement, and in answerNames.mask drop from a hidden session's actor its origin
//     alone (`hiddenSession && member.key == "origin"` in place of `hiddenSession && member.key !=
//     "kind" && member.key != "id"`): the direct read fails as above, and the mounted read keeps
//     the title beside the blanked id, failing at "the outsider reads the decision
//     seen-keeps-its-own-counsel decided by {Kind:session ID: Title:The HIDDEN session's own
//     title}, want the hidden actor" and at "the outsider reads the decisions of SEEN's issue
//     naming HIDDEN";
//   - in decidersSeenBy, hold every session decider (drop `&& !seen[entry.DecidedBy.ID]` from the
//     loop's test): the control's direct read fails at "the decisions read holds for
//     control@example.com the decision seen-keeps-its-own-counsel decided by {Kind:session ID:
//     Title:}", and its mounted read at "the control reads the decision seen-keeps-its-own-counsel
//     decided by {Kind:session ID: Title:}".
func TestTheIssueRowReadsNameNoSessionTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) { seedHiddenSessionReads(t, tour, f) })
	read := func(t *testing.T, target, login string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s, want 200", target, login, response.Code, response.Body.String())
		}
		return response
	}
	// The session of each row a list answers, and the total it states, which for a /api/v1 read
	// that answers no page is the rows it holds.
	collaborators := func(t *testing.T, response *httptest.ResponseRecorder) ([]string, int) {
		t.Helper()
		agents := decodeBody[issueCollaborators](t, response).Agents
		sessions := make([]string, 0, len(agents))
		for _, agent := range agents {
			sessions = append(sessions, agent.SessionID)
		}
		return sessions, len(sessions)
	}
	collaboratorsPaged := func(t *testing.T, response *httptest.ResponseRecorder) ([]string, int) {
		t.Helper()
		paged := decodeBody[struct {
			Items []collaboratorV2 `json:"items"`
			Total int              `json:"total"`
		}](t, response)
		sessions := []string{}
		for _, row := range paged.Items {
			if row.Kind == "session" {
				sessions = append(sessions, row.SessionID)
			}
		}
		return sessions, paged.Total
	}
	subscribers := func(t *testing.T, response *httptest.ResponseRecorder) ([]string, int) {
		t.Helper()
		rows := decodeBody[[]subscriber](t, response)
		sessions := make([]string, 0, len(rows))
		for _, row := range rows {
			sessions = append(sessions, row.SessionID)
		}
		return sessions, len(sessions)
	}
	subscribersPaged := func(t *testing.T, response *httptest.ResponseRecorder) ([]string, int) {
		t.Helper()
		paged := decodeBody[struct {
			Items []subscriber `json:"items"`
			Total int          `json:"total"`
		}](t, response)
		sessions := make([]string, 0, len(paged.Items))
		for _, row := range paged.Items {
			sessions = append(sessions, row.SessionID)
		}
		return sessions, paged.Total
	}
	// title is the title each read answers for a session it lists: the one the session stamped
	// for the collaborators, and the one the registry holds for the subscribers.
	lists := []struct {
		what, target, title string
		rows                func(t *testing.T, response *httptest.ResponseRecorder) ([]string, int)
	}{
		{"the collaborators of SEEN's issue", "/api/v1/issues/" + f.seen.issue + "/collaborators", sightHiddenTitle, collaborators},
		{"the collaborators of SEEN's issue, paged", "/api/v2/issues/" + f.seen.issue + "/collaborators?limit=200",
			sightHiddenTitle, collaboratorsPaged},
		{"the subscribers of SEEN's issue", "/api/v1/issues/" + f.seen.issue + "/subscribers", sightHiddenRosterTitle, subscribers},
		{"the subscribers of SEEN's issue, paged", "/api/v2/issues/" + f.seen.issue + "/subscribers?limit=200",
			sightHiddenRosterTitle, subscribersPaged},
		{"the subscribers of SEEN's document", "/api/v1/artifacts/" + f.seen.document + "/subscribers", sightHiddenRosterTitle, subscribers},
		{"the subscribers of SEEN's document, paged", "/api/v2/artifacts/" + f.seen.document + "/subscribers?limit=200",
			sightHiddenRosterTitle, subscribersPaged},
	}
	for _, list := range lists {
		t.Run(list.what, func(t *testing.T) {
			control := read(t, list.target, sightControl)
			controlRows, controlTotal := list.rows(t, control)
			if !slices.Contains(controlRows, f.hiddenSession) || !strings.Contains(control.Body.String(), list.title) {
				t.Fatalf("the control reads %s without HIDDEN's session %s and its title %q: %s",
					list.what, f.hiddenSession, list.title, control.Body.String())
			}
			outsider := read(t, list.target, sightOutsider)
			if strings.Contains(outsider.Body.String(), sightHidden) {
				t.Errorf("the outsider reads %s naming %s: %s", list.what, sightHidden, outsider.Body.String())
			}
			outsiderRows, outsiderTotal := list.rows(t, outsider)
			if len(controlRows)-len(outsiderRows) != 1 || controlTotal-outsiderTotal != 1 {
				t.Errorf("%s lists %d of %d rows to the control and %d of %d to the outsider, want the control one more: HIDDEN's session",
					list.what, len(controlRows), controlTotal, len(outsiderRows), outsiderTotal)
			}
		})
	}
	decisions := "/api/v1/issues/" + f.seen.issue + "/decisions"
	named := decisionDecider{Kind: graphstore.KindSession, ID: f.hiddenSession, Title: sightHiddenTitle}
	hidden := decisionDecider{Kind: graphstore.KindSession}
	// The decision is found by its node, which holds the block's id, so a document that still owes
	// its block index answers it as an indexed one does.
	ofSeenDecision := func(entry decisionEntry) bool { return strings.HasSuffix(entry.Node.ID, "#"+sightSeenDecisionBlock) }
	t.Run("the deciders the decisions read holds", func(t *testing.T) {
		for _, caller := range []struct {
			login string
			want  decisionDecider
		}{{sightControl, named}, {sightOutsider, hidden}} {
			ctx := context.WithValue(context.Background(), viewerKey{}, resolvedViewer(t, f.rig.database, caller.login))
			entries, _, err := tour.served.decisionEntries(ctx, model.BrowserActor(caller.login).Recorded(), f.seen.issue, nil)
			if err != nil {
				t.Fatalf("read the decisions of %s as %s: %v", f.seen.issue, caller.login, err)
			}
			index := slices.IndexFunc(entries, ofSeenDecision)
			if index < 0 || entries[index].DecidedBy == nil {
				t.Fatalf("the decisions of %s read as %s hold no decided entry of the block %s: %+v",
					f.seen.issue, caller.login, sightSeenDecisionBlock, entries)
			}
			if got := *entries[index].DecidedBy; got != caller.want {
				t.Errorf("the decisions read holds for %s the decision %s decided by %+v, want %+v",
					caller.login, sightSeenDecisionBlock, got, caller.want)
			}
		}
	})
	t.Run("the decisions of SEEN's issue", func(t *testing.T) {
		// The decision stays for both callers: only its decider is of a project the outsider does
		// not see.
		decidedBy := func(t *testing.T, login string) (decisionDecider, string) {
			t.Helper()
			response := read(t, decisions, login)
			body := response.Body.String()
			for _, entry := range decodeBody[issueDecisions](t, response).Entries {
				if !ofSeenDecision(entry) {
					continue
				}
				if entry.DecidedBy == nil {
					t.Fatalf("the decision %s read as %s holds no decider: %s", sightSeenDecisionBlock, login, body)
				}
				return *entry.DecidedBy, body
			}
			t.Fatalf("the decisions of %s read as %s hold no entry of the block %s: %s",
				f.seen.issue, login, sightSeenDecisionBlock, body)
			return decisionDecider{}, body
		}
		if got, _ := decidedBy(t, sightControl); got != named {
			t.Errorf("the control reads the decision %s decided by %+v, want %+v", sightSeenDecisionBlock, got, named)
		}
		got, body := decidedBy(t, sightOutsider)
		if got != hidden {
			t.Errorf("the outsider reads the decision %s decided by %+v, want the hidden actor %+v", sightSeenDecisionBlock, got, hidden)
		}
		if strings.Contains(body, sightHidden) {
			t.Errorf("the outsider reads the decisions of SEEN's issue naming %s: %s", sightHidden, body)
		}
	})

	f.hiddenNoLonger(t)
	targets := []string{decisions}
	for _, list := range lists {
		targets = append(targets, list.target)
	}
	for _, target := range targets {
		if got, want := read(t, target, sightOutsider).Body.String(), read(t, target, sightControl).Body.String(); got != want {
			t.Errorf("with HIDDEN public the outsider reads %s as\n%s\nwant the control's\n%s", target, got, want)
		}
	}
}

// TestARestrictedViewerSeesOnlyPeopleOfItsProjects: the people lists answer sightRestricted its own
// person and the people of SEEN, the one project it sees, and neither a restricted person listed
// on HIDDEN alone nor one listed nowhere; a member who is not restricted reads every person.
func TestARestrictedViewerSeesOnlyPeopleOfItsProjects(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	const hiddenOnly, listedNowhere = "hidden-collaborator@example.com", "listed-nowhere@example.com"
	seedMember(t, f.rig.database, f.rig.deps, hiddenOnly, "restricted", sightHidden)
	seedMember(t, f.rig.database, f.rig.deps, listedNowhere, "restricted", "")
	for _, path := range []string{"/api/v1/people", "/api/v1/users", "/api/v2/users?limit=200"} {
		for _, test := range []struct {
			login       string
			sees, hides []string
		}{
			{sightRestricted, []string{sightRestricted, sightControl, sightOutsider}, []string{hiddenOnly, listedNowhere}},
			{sightOutsider, []string{sightRestricted, hiddenOnly, listedNowhere}, nil},
			{sightControl, []string{sightRestricted, hiddenOnly, listedNowhere}, nil},
		} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, test.login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s as %s: %d %s", path, test.login, response.Code, response.Body.String())
			}
			body := response.Body.String()
			for _, person := range test.sees {
				if !strings.Contains(body, `"`+person+`"`) {
					t.Errorf("%s as %s does not list %s: %s", path, test.login, person, body)
				}
			}
			for _, person := range test.hides {
				if strings.Contains(body, person) {
					t.Errorf("%s as %s lists %s, who is on no project it sees: %s", path, test.login, person, body)
				}
			}
		}
	}
}

// sightNobodysProject is a project key no project holds.
const sightNobodysProject = "NOBODYS"

// TestTheRecordReadsOfAHiddenProjectAnswerAsOnesNobodyHolds: to a viewer that does not see HIDDEN,
// a project filter naming HIDDEN - the related checks' count of one project, the related check
// stats' of several, and the near-copy records' list, with or without ?after= - answers what a
// filter naming a project nobody holds answers, 404 PROJECT_NOT_FOUND with no key in its body;
// HIDDEN's handoff and its near-copy record by id answer the 404 an id nobody holds answers; its
// architecture source and its Legion admission block are not listed; and SEEN's near-copy record
// of a create under HIDDEN's issue names no parent. sightControl reads each of them.
func TestTheRecordReadsOfAHiddenProjectAnswerAsOnesNobodyHolds(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) { seedHiddenReads(t, tour, f) })
	get := func(t *testing.T, path, login string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
	}
	total := func(t *testing.T, path, login string) int {
		t.Helper()
		response := get(t, path, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", path, login, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			Total int `json:"total"`
		}](t, response).Total
	}
	// requireAsNobodys fails t unless a filter naming HIDDEN, read as login, answers the 404
	// PROJECT_NOT_FOUND a filter naming a project nobody holds answers, the same bytes, and names
	// no HIDDEN in them.
	requireAsNobodys := func(t *testing.T, path, login string) {
		t.Helper()
		hidden := get(t, strings.ReplaceAll(path, "{project}", sightHidden), login)
		nobodys := get(t, strings.ReplaceAll(path, "{project}", sightNobodysProject), login)
		if hidden.Code != http.StatusNotFound || gateRefusalOf(hidden).Code != "PROJECT_NOT_FOUND" ||
			hidden.Code != nobodys.Code || hidden.Body.String() != nobodys.Body.String() || strings.Contains(hidden.Body.String(), sightHidden) {
			t.Errorf("%s as %s: %d %s, want the 404 PROJECT_NOT_FOUND a project nobody holds answers: %d %s", path, login,
				hidden.Code, hidden.Body.String(), nobodys.Code, nobodys.Body.String())
		}
	}
	hiddenRecord := f.lookup(`select id::text from near_copy_checks where project_key = $1 order by created_at, id limit 1`, sightHidden)
	seenUnderHidden := f.lookup(`select id::text from near_copy_checks where project_key = '`+sightSeen+`' and parent_key = $1`, f.hidden.issue)
	for _, viewer := range sightViewers {
		t.Run(viewer.login, func(t *testing.T) {
			for _, path := range []string{"/api/v1/related-checks", "/api/v2/related-check-stats"} {
				control := total(t, path+"?project="+sightHidden, sightControl)
				if control == 0 {
					t.Fatalf("%s?project=%s as %s counts no check, so it cannot show one hidden", path, sightHidden, sightControl)
				}
				if viewer.seesHidden {
					if hidden := total(t, path+"?project="+sightHidden, viewer.login); hidden != control {
						t.Errorf("%s?project=%s as %s counts %d checks, want %d", path, sightHidden, viewer.login, hidden, control)
					}
					continue
				}
				requireAsNobodys(t, path+"?project={project}", viewer.login)
				if path == "/api/v2/related-check-stats" {
					requireAsNobodys(t, path+"?project="+sightSeen+"&project={project}", viewer.login)
				}
				if every := total(t, path, viewer.login); viewer.login == sightOutsider && every != total(t, path, sightControl)-control {
					t.Errorf("%s as %s counts %d checks, want every check but HIDDEN's %d", path, viewer.login, every, control)
				}
			}
			for _, path := range []string{
				"/api/v1/handoffs/" + f.hiddenHandoff, "/api/v2/handoffs/" + f.hiddenHandoff,
				"/api/v1/near-copy-checks/" + hiddenRecord, "/api/v2/near-copy-checks/" + hiddenRecord,
			} {
				response := get(t, path, viewer.login)
				if viewer.seesHidden {
					if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), sightHidden) {
						t.Errorf("%s as %s: %d %s, want HIDDEN's row", path, viewer.login, response.Code, response.Body.String())
					}
					continue
				}
				id := path[strings.LastIndex(path, "/")+1:]
				missing := get(t, strings.TrimSuffix(path, id)+sightNobodysID, viewer.login)
				refused, nobodys := gateRefusalOf(response), gateRefusalOf(missing)
				if response.Code != missing.Code || refused.Code != nobodys.Code || strings.ReplaceAll(refused.Error, id, sightNobodysID) != nobodys.Error {
					t.Errorf("%s as %s: %d %s, want what an id nobody holds answers: %d %s", path, viewer.login,
						response.Code, response.Body.String(), missing.Code, missing.Body.String())
				}
			}
			if viewer.seesHidden {
				listed := get(t, "/api/v1/near-copy-checks?project="+sightHidden, viewer.login)
				if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), hiddenRecord) {
					t.Errorf("near-copy checks of %s as %s: %d %s, want HIDDEN's record listed", sightHidden, viewer.login,
						listed.Code, listed.Body.String())
				}
				if after := get(t, "/api/v1/near-copy-checks?project="+sightHidden+"&after="+hiddenRecord, viewer.login); after.Code != http.StatusOK {
					t.Errorf("near-copy checks of %s after its record as %s: %d %s, want 200", sightHidden, viewer.login,
						after.Code, after.Body.String())
				}
			} else {
				requireAsNobodys(t, "/api/v1/near-copy-checks?project={project}", viewer.login)
				requireAsNobodys(t, "/api/v1/near-copy-checks?project={project}&after="+hiddenRecord, viewer.login)
			}
			for _, path := range []string{
				"/api/v1/near-copy-checks?project=" + sightSeen, "/api/v2/projects/" + sightSeen + "/near-copy-checks?limit=200",
				"/api/v1/near-copy-checks/" + seenUnderHidden, "/api/v2/near-copy-checks/" + seenUnderHidden,
			} {
				response := get(t, path, viewer.login)
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), seenUnderHidden) {
					t.Fatalf("%s as %s: %d %s, want SEEN's record of a create under %s", path, viewer.login, response.Code,
						response.Body.String(), f.hidden.issue)
				}
				if strings.Contains(response.Body.String(), `"parent":"`+f.hidden.issue+`"`) != viewer.seesHidden {
					t.Errorf("%s as %s names the parent %s: %t, want %t: %s", path, viewer.login, f.hidden.issue,
						!viewer.seesHidden, viewer.seesHidden, response.Body.String())
				}
			}
			for _, path := range []string{"/api/v1/settings/architecture-sources", "/api/v2/legion/admission-blocks"} {
				response := get(t, path, viewer.login)
				if response.Code != http.StatusOK {
					t.Fatalf("%s as %s: %d %s", path, viewer.login, response.Code, response.Body.String())
				}
				if strings.Contains(response.Body.String(), `"`+sightHidden+`"`) != viewer.seesHidden {
					t.Errorf("%s as %s lists %s: %t, want %t: %s", path, viewer.login, sightHidden, !viewer.seesHidden,
						viewer.seesHidden, response.Body.String())
				}
			}
		})
	}
}

// TestAResultRecordedFromAHiddenIssueIsNoResultOfTheCheckToAViewerWhoDoesNotSeeIt: HIDDEN's child
// of SEEN's issue records a result against a check of SEEN's issue's Verification document; both
// reads of that issue's checks answer it to sightControl alone.
func TestAResultRecordedFromAHiddenIssueIsNoResultOfTheCheckToAViewerWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	var result string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		uploadDocument(t, f.rig.handler, "/api/v1/issues/"+f.seen.issue, "verification.md", twoChecks)
		result = recordResultAsSession(t, f.rig.handler, f.hiddenChild, brokerTestSession, resultBody("k1", "pass", headCommit, nil)).ID
	})
	for _, path := range []string{"/api/v1/issues/" + f.seen.issue + "/results", "/api/v2/issues/" + f.seen.issue + "/checks"} {
		for _, viewer := range sightViewers {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, viewer.login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s as %s: %d %s", path, viewer.login, response.Code, response.Body.String())
			}
			body := response.Body.String()
			if strings.Contains(body, result) != viewer.seesHidden || strings.Contains(body, f.hiddenChild) != viewer.seesHidden {
				t.Errorf("%s as %s answers the result %s recorded from %s: %t, want %t: %s", path, viewer.login, result,
					f.hiddenChild, !viewer.seesHidden, viewer.seesHidden, body)
			}
		}
	}
}

// TestAStopOfAHiddenSessionsTurnAnswersAsOneNoSessionHears: sightOutsider's stop of a turn of a
// session of HIDDEN reaches no session and answers what a stop of a session nobody runs answers;
// sightControl's reaches the session.
func TestAStopOfAHiddenSessionsTurnAnswersAsOneNoSessionHears(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	const session, nobodys = "0b5c6f5e-7d1a-4c1e-9a77-5f6e0c9b2d11", "1c6d7a6f-8e2b-4d2f-8b88-6a7f1dac3e22"
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedExec(t, f.rig.database, "place the session in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
			session, sightHidden)
		seedExec(t, f.rig.database, "tie the session to its person", `insert into session_owners (session_id, login) values ($1, $2)`,
			session, sightControl)
	})
	tour.agentStream.SetInterrupt(session, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	stop := func(target, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, f.rig.handler, http.MethodPost, "/api/v2/agents/"+target+"/interrupts", map[string]string{"turn_id": "turn-1"}, login)
	}
	hidden, missing := stop(session, sightOutsider), stop(nobodys, sightOutsider)
	if hidden.Code != http.StatusConflict || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("a stop of HIDDEN's session as %s: %d %s, want what a stop of a session nobody runs answers: %d %s",
			sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	if sent := tour.agentStream.Interrupts(session); len(sent) != 0 {
		t.Errorf("a stop as %s reached HIDDEN's session: %v", sightOutsider, sent)
	}
	if answered := stop(session, sightControl); answered.Code != http.StatusOK {
		t.Errorf("a stop of HIDDEN's session as %s: %d %s, want 200", sightControl, answered.Code, answered.Body.String())
	}
	if sent := tour.agentStream.Interrupts(session); len(sent) != 1 {
		t.Errorf("a stop as %s reached HIDDEN's session %d times, want once", sightControl, len(sent))
	}
}

// TestAReferenceTargetsReadWithNoViewerAnswersEveryTargetGone: the reference-target read made on
// a context that carries no viewer answers HIDDEN's issue and SEEN's alike as targets nothing
// addresses, and the same read carrying sightControl's viewer names both.
func TestAReferenceTargetsReadWithNoViewerAnswersEveryTargetGone(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), nil)
	ctx := context.Background()
	control, err := access.Resolve(ctx, f.rig.database.Pool, model.BrowserActor(sightControl))
	if err != nil {
		t.Fatalf("resolve %s's viewer: %v", sightControl, err)
	}
	reader := model.Actor{Kind: "user", ID: sightControl}
	wanted := []string{"dispatch://" + f.hidden.issue, "dispatch://" + f.seen.issue}
	for _, read := range []struct {
		name string
		ctx  context.Context
		gone bool
	}{
		{"no viewer", ctx, true},
		{sightControl + "'s viewer", context.WithValue(ctx, viewerKey{}, control), false},
	} {
		targets, err := tour.served.referenceTargets(read.ctx, reader, reader.Recorded(), wanted, nil)
		if err != nil {
			t.Fatalf("read the targets with %s: %v", read.name, err)
		}
		if len(targets) != len(wanted) {
			t.Fatalf("read the targets with %s: %d targets, want %d", read.name, len(targets), len(wanted))
		}
		for index, target := range targets {
			if target.Gone != read.gone {
				t.Errorf("%s read with %s: gone %t, want %t: %+v", wanted[index], read.name, target.Gone, read.gone, target)
			}
		}
	}
}

// TestARestrictedReadersWordsHoldOnlyTheWordsOfItsProjects: sightRestricted, reading its own words,
// reads the word it asked about in SEEN and not the one it asked about in HIDDEN; sightControl reads
// both of its own.
func TestARestrictedReadersWordsHoldOnlyTheWordsOfItsProjects(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	for _, login := range []string{sightRestricted, sightControl} {
		seedWordAsked(t, f.rig.database, login, sightSeen, "seenword")
		seedWordAsked(t, f.rig.database, login, sightHidden, "hiddenword")
	}
	for _, viewer := range []struct {
		login      string
		seesHidden bool
	}{{sightRestricted, false}, {sightControl, true}} {
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/words?reader="+url.QueryEscape(viewer.login), nil, viewer.login)
		if response.Code != http.StatusOK {
			t.Fatalf("words of %s as itself: %d %s", viewer.login, response.Code, response.Body.String())
		}
		body := response.Body.String()
		if !strings.Contains(body, "seenword") || strings.Contains(body, "hiddenword") != viewer.seesHidden {
			t.Errorf("words of %s as itself hold seenword and, %t, hiddenword: %s", viewer.login, viewer.seesHidden, body)
		}
	}
}

// TestAReadersWordOfNoProjectIsTheReadersAloneWhileAProjectIsPrivate: a word sightControl asked
// about on a document of no project is read by sightControl and not by the deployment's agent token
// while HIDDEN is private, and by both once no project is private.
func TestAReadersWordOfNoProjectIsTheReadersAloneWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	seedWordAsked(t, f.rig.database, sightControl, sightSeen, "seenword")
	seedWordAsked(t, f.rig.database, sightControl, "", "lonelyword")
	target := "/api/v2/words?reader=" + url.QueryEscape(sightControl)
	read := func(t *testing.T, who string, response *httptest.ResponseRecorder, lonely bool) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("words of %s as %s: %d %s", sightControl, who, response.Code, response.Body.String())
		}
		body := response.Body.String()
		if !strings.Contains(body, "seenword") || strings.Contains(body, "lonelyword") != lonely {
			t.Errorf("words of %s as %s hold seenword and, %t, lonelyword: %s", sightControl, who, lonely, body)
		}
	}
	read(t, sightControl, dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, sightControl), true)
	read(t, "the agent token", agentRequest(t, f.rig.handler, http.MethodGet, target, nil, "agent-token"), false)
	f.hiddenNoLonger(t)
	read(t, "the agent token", agentRequest(t, f.rig.handler, http.MethodGet, target, nil, "agent-token"), true)
}

// TestAWriterThatIsAHiddenSessionAnswersBlankOnTheRecordReads: SEEN's handoff, near-copy record,
// check result and architecture source, each written by HIDDEN's session, are read by
// sightOutsider with no writer and by sightControl naming that session.
func TestAWriterThatIsAHiddenSessionAnswersBlankOnTheRecordReads(t *testing.T) {
	t.Parallel()
	var result string
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		writer := `jsonb_build_object('kind', 'session', 'id', $2::text)`
		seedExec(t, f.rig.database, "record a handoff of SEEN's issue by HIDDEN's session", `
			insert into handoffs (issue_key, phase, version, body, author) values ($1, 'plan', 1, '{}', `+writer+`)`,
			f.seen.issue, f.hiddenSession)
		seedExec(t, f.rig.database, "record a near-copy check in SEEN by HIDDEN's session", `
			insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec_sha256, issue_key,
				refuse_score, nudge_score)
			values ($1, 'session', $2, 'passed', false, 'Written by a session', repeat('0', 64), $3, 0.9, 0.5)`,
			sightSeen, f.hiddenSession, f.seen.issue)
		seedExec(t, f.rig.database, "add an architecture source to SEEN by HIDDEN's session", `
			insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ($1, 'example-org/seen-architecture', 'main', 1, `+writer+`)`, sightSeen, f.hiddenSession)
		uploadDocument(t, f.rig.handler, "/api/v1/issues/"+f.seen.issue, "verification.md", twoChecks)
		result = recordResultAsSession(t, f.rig.handler, f.seen.issue, brokerTestSession, resultBody("k1", "pass", headCommit, nil)).ID
		seedExec(t, f.rig.database, "make HIDDEN's session the result's writer", `
			update check_results set session = $2, actor = `+writer+` where id = $1::uuid`, result, f.hiddenSession)
	})
	handoff := f.lookup(`select id::text from handoffs where issue_key = $1`, f.seen.issue)
	record := f.lookup(`select id::text from near_copy_checks where title = $1`, "Written by a session")
	reads := map[string]string{
		"/api/v1/handoffs/" + handoff:                                   handoff,
		"/api/v2/handoffs/" + handoff:                                   handoff,
		"/api/v1/near-copy-checks?project=" + sightSeen:                 record,
		"/api/v2/projects/" + sightSeen + "/near-copy-checks?limit=200": record,
		"/api/v1/near-copy-checks/" + record:                            record,
		"/api/v2/near-copy-checks/" + record:                            record,
		"/api/v1/issues/" + f.seen.issue + "/results":                   result,
		"/api/v2/issues/" + f.seen.issue + "/checks":                    result,
		"/api/v1/settings/architecture-sources":                         "example-org/seen-architecture",
	}
	for path, row := range reads {
		for _, viewer := range []struct {
			login string
			names bool
		}{{sightOutsider, false}, {sightControl, true}} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, viewer.login)
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, row) {
				t.Fatalf("%s as %s: %d %s, want SEEN's row %s", path, viewer.login, response.Code, body, row)
			}
			if strings.Contains(body, f.hiddenSession) != viewer.names {
				t.Errorf("%s as %s names HIDDEN's session %s: %t, want %t: %s", path, viewer.login, f.hiddenSession,
					!viewer.names, viewer.names, body)
			}
		}
	}
}

// TestTheDeploymentReadsNameNoHiddenSessionAsAWriter: a deploy recorded by HIDDEN's session and the
// delivery settings it last wrote, which every caller reads, name that session to sightControl alone.
func TestTheDeploymentReadsNameNoHiddenSessionAsAWriter(t *testing.T) {
	t.Parallel()
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		writer := `jsonb_build_object('kind', 'session', 'id', $1::text)`
		seedExec(t, f.rig.database, "record a deploy by HIDDEN's session", `
			insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
			values ('example-org/widgets', 'renderer', repeat('a', 40), now(), 'route', '', `+writer+`)`, f.hiddenSession)
		seedExec(t, f.rig.database, "write the delivery settings as HIDDEN's session", `
			insert into delivery_settings (deploy_repo, deploy_workflow_path, production_job_names, pr_checks_workflow_path, updated_by)
			values ('example-org/widgets', '.github/workflows/deploy.yml', array['production / apply'], '.github/workflows/pr-checks.yml', `+
			writer+`)`, f.hiddenSession)
	})
	reads := map[string]string{
		"/api/v1/deploys?repo=example-org/widgets": "renderer",
		"/api/v2/deploys?repo=example-org/widgets": "renderer",
		"/api/v1/settings/delivery":                ".github/workflows/deploy.yml",
		"/api/v2/settings/delivery":                ".github/workflows/deploy.yml",
	}
	for path, row := range reads {
		for _, viewer := range sightViewers {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, viewer.login)
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, row) {
				t.Fatalf("%s as %s: %d %s, want the record holding %s", path, viewer.login, response.Code, body, row)
			}
			if strings.Contains(body, f.hiddenSession) != viewer.seesHidden {
				t.Errorf("%s as %s names HIDDEN's session %s: %t, want %t: %s", path, viewer.login, f.hiddenSession,
					!viewer.seesHidden, viewer.seesHidden, body)
			}
		}
	}
}
