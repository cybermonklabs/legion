package api

// stale_access_test.go holds TestARevokedReaderSeesNothingThroughAStaleProjection: a reader who
// loses a project while a copy of its rows is behind - the search index, the backlinks, the Inbox,
// the kept list answers and their ETags, the files, an open live subscription - is given nothing of
// the project through that copy.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The people of the test's worlds beside rlsOwner, who owns every private project and writes
// what the reader does not. A person an access list or a group names must be an email
// (access.PersonPrincipal).
const (
	// staleReader is the full member whose only grant to rlsHush the first two fixtures take away.
	staleReader = "bob@stale.example"
	// staleDemoted is the full member the third fixture makes limited, whom rlsList's list does
	// not name.
	staleDemoted = "carol@stale.example"
	// staleTwin is a person whose sight after each fixture's change is its reader's and who never
	// had the project the reader loses: its answer of a read that names no item of its own (a
	// search, a count, a list) is the answer for an item that does not exist.
	staleTwin = "dan@stale.example"
	// staleGroup is the group whose membership is staleReader's only grant in the second fixture.
	staleGroup = "stale-crew"
	// staleMissingWord is a word no item holds: the twin of the lost project's own word.
	staleMissingWord = "wombat"
)

// staleHeartbeat is the sockets' heartbeat in these worlds (Deps.StreamHeartbeat), set past any
// run of the test: the heartbeat resolves a socket's caller again as a backstop for a change no
// event or notification told of, and up to fifteen seconds of a deployment's heartbeat is fifteen
// seconds of a lost project's events. With it out of reach, an open subscription that stops
// sending the project does so because the change itself told the socket.
const staleHeartbeat = time.Hour

// staleFixture is one way a reader loses a project.
type staleFixture struct {
	name string
	// reader is the person who loses project, and twinKind the member kind of staleTwin, whose
	// sight is the reader's after the change.
	reader, twinKind string
	// project is the project the reader loses: rlsHush, private, or rlsList, public.
	project string
	private bool
	// grant gives the reader project, before the content the reads show is written; revoke takes
	// it away, with no projection run after it.
	grant, revoke func(t *testing.T, w *staleWorld)
}

// staleFixtures are the three fixtures: the removal of a direct listing (access.RemovePrincipal)
// and of a group membership (access.PutGroup), each the reader's only grant to a private project,
// and a full member whom a public project's list does not name made limited by an update of the
// member_kind of her people row, the column session_sight_sends_test.go changes too, with no event
// and no write of the access package.
func staleFixtures() []staleFixture {
	listReader := func(t *testing.T, w *staleWorld) {
		w.accessWrite(t, "list "+staleReader+" on "+rlsHush, func(ctx context.Context, tx pgx.Tx, bucket *access.BucketWrite, broker *events.Broker, by model.Actor) error {
			_, _, err := access.AddPrincipal(ctx, tx, bucket, broker, rlsHush, access.PrincipalPerson, staleReader, by)
			return err
		})
	}
	unlistReader := func(t *testing.T, w *staleWorld) {
		w.accessWrite(t, "take "+staleReader+" off "+rlsHush, func(ctx context.Context, tx pgx.Tx, bucket *access.BucketWrite, broker *events.Broker, by model.Actor) error {
			_, _, err := access.RemovePrincipal(ctx, tx, bucket, broker, rlsHush, access.PrincipalPerson, staleReader, by)
			return err
		})
	}
	groupReader := func(t *testing.T, w *staleWorld) {
		w.accessWrite(t, "put "+staleReader+" in "+staleGroup+" and list it on "+rlsHush, func(ctx context.Context, tx pgx.Tx, bucket *access.BucketWrite, broker *events.Broker, by model.Actor) error {
			if _, _, err := access.PutGroup(ctx, tx, bucket, broker, staleGroup, rlsOwner, []string{staleReader}, by); err != nil {
				return err
			}
			_, _, err := access.AddPrincipal(ctx, tx, bucket, broker, rlsHush, access.PrincipalGroup, staleGroup, by)
			return err
		})
	}
	ungroupReader := func(t *testing.T, w *staleWorld) {
		w.accessWrite(t, "take "+staleReader+" out of "+staleGroup, func(ctx context.Context, tx pgx.Tx, bucket *access.BucketWrite, broker *events.Broker, by model.Actor) error {
			_, _, err := access.PutGroup(ctx, tx, bucket, broker, staleGroup, rlsOwner, nil, by)
			return err
		})
	}
	// The demoted reader and the twin are both on rlsOpen's list, so each still sees rlsOpen, the
	// project of the cited issue and of the witness event, once limited.
	listOnOpen := func(t *testing.T, w *staleWorld) {
		listOnProject(t, w.database, rlsOpen, access.PrincipalPerson, staleDemoted)
		listOnProject(t, w.database, rlsOpen, access.PrincipalPerson, staleTwin)
	}
	demote := func(t *testing.T, w *staleWorld) {
		if _, err := w.database.Pool.Exec(context.Background(), `update people set member_kind = 'restricted' where email = $1`, staleDemoted); err != nil {
			t.Fatalf("make %s limited: %v", staleDemoted, err)
		}
	}
	return []staleFixture{
		{name: "direct listing removed", reader: staleReader, twinKind: "full", project: rlsHush, private: true, grant: listReader, revoke: unlistReader},
		{name: "group membership removed", reader: staleReader, twinKind: "full", project: rlsHush, private: true, grant: groupReader, revoke: ungroupReader},
		{name: "full member made limited", reader: staleDemoted, twinKind: "restricted", project: rlsList, grant: listOnOpen, revoke: demote},
	}
}

// staleWorld is one fixture's world: a server production builds, on a listener of its own for the
// live socket, a second server on the same database that keeps no list answer, rlsOpen with the
// cited issue and its ask, and the lost project with its issue and what the reads show of it.
type staleWorld struct {
	*socketWorld
	// uncached answers each request read for itself, never from a kept list answer: it answers
	// every twin.
	uncached *rlsServer
	embedder *fakeEmbedder
	fixture  staleFixture
	// word is the word only the lost project's content holds.
	word string
	// cited is rlsOpen's issue and ask the ask on it, both cited by a remark of the lost project.
	cited, ask string
	// readerComment is the reader's note on the lost project's issue, reply rlsOwner's answer to
	// it, readerAsk her ask on that issue handed to the reader, cite her remark citing cited and
	// ask, and guideComment her remark on guide, a document of the lost project's own (a comment
	// list of a document is a project document's alone: the issue's spec takes its comments on the
	// issue).
	readerComment, reply, readerAsk, cite, guide, guideComment string
	// upload is a file of the lost project, holding uploadBytes.
	upload      string
	uploadBytes []byte
}

// newStaleWorld builds fixture's world: the people, the server, rlsOpen and the lost project with
// an issue each, the ask on the cited issue, the lost project made private where the fixture's is,
// the reader's grant, then the content of the lost project, written once the reader sees it, and
// every projection of it filled: the search index with its embeddings, the backlinks, the
// settled documents.
func newStaleWorld(t *testing.T, fixture staleFixture) *staleWorld {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full'), ($2, 'full'), ($3, $4)`,
		rlsOwner, fixture.reader, staleTwin, fixture.twinKind); err != nil {
		t.Fatalf("seed the world's people: %v", err)
	}
	// The session ties are filled, as the backfill cmd/dispatch runs at start leaves them
	// (seedRLSPeople).
	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("mark the session ties filled: %v", err)
	}
	embedder := &fakeEmbedder{vectors: map[string][]float32{rlsMeaningQuery: defaultVector()}}
	server := newRLSServer(t, database, rlsServerConfig{embedder: embedder, liveSocketClock: clocktest.Held(), streamHeartbeat: staleHeartbeat})
	listenForAccessChanges(t, server)
	socketURL, held := serveSockets(t, server)
	word := rlsWord[fixture.project]
	w := &staleWorld{
		socketWorld: &socketWorld{rlsServer: server, url: socketURL, held: held, issue: map[string]string{}, spec: map[string]string{}},
		embedder:    embedder,
		fixture:     fixture,
		word:        word,
		uploadBytes: []byte("The " + word + " upload's own bytes.\n"),
	}
	for _, project := range []string{rlsOpen, fixture.project} {
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	open := createdIssue(t, "file the cited issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsOpen, "title": "The cited issue", "spec": "# Spec\n\nThe cited spec.\n", "force": true,
	}))
	lost := createdIssue(t, "file "+fixture.project+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fixture.project, "title": fmt.Sprintf("The %s %s issue", word, rlsCommonWord),
		"spec": fmt.Sprintf("# Spec\n\nThe %s %s spec.\n", word, rlsCommonWord), "force": true,
	}))
	w.issue[rlsOpen], w.spec[rlsOpen] = open.Key, open.PrimaryArtifactID
	w.issue[fixture.project], w.spec[fixture.project] = lost.Key, lost.PrimaryArtifactID
	w.cited = open.Key
	options := []map[string]string{{"label": "Yes"}, {"label": "No"}}
	w.ask = decodeBody[model.Ask](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+open.Key+"/asks", map[string]any{
		"question": "Is the cited issue cited?", "options": options,
	}, http.StatusCreated)).ID
	if fixture.private {
		makeRLSPrivate(t, database, server.deps.Events, fixture.project)
	}
	fixture.grant(t, w)
	w.readerComment = createThreadComment(t, w.handler, lost.Key, map[string]any{
		"body": fmt.Sprintf("The reader's %s %s note.", word, rlsCommonWord),
	}, fixture.reader).ID
	w.reply = createThreadComment(t, w.handler, lost.Key, map[string]any{
		"body": fmt.Sprintf("Alice's %s %s reply.", word, rlsCommonWord), "reply_to": w.readerComment,
	}, rlsOwner).ID
	w.readerAsk = decodeBody[model.Ask](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+lost.Key+"/asks", map[string]any{
		"question": fmt.Sprintf("Is the %s %s lit?", word, rlsCommonWord), "options": options,
	}, http.StatusCreated)).ID
	w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+w.readerAsk+"/asked-of", map[string]any{"asked_of": fixture.reader}, http.StatusOK)
	w.cite = createThreadComment(t, w.handler, lost.Key, map[string]any{
		"body": fmt.Sprintf("The %s %s waits on dispatch://%s and dispatch://%s/ask/%s.", word, rlsCommonWord, open.Key, open.Key, w.ask),
	}, rlsOwner).ID
	w.guide = uploadDocument(t, w.handler, "/api/v1/projects/"+fixture.project, "guide.md", fmt.Sprintf("# Guide\n\nThe %s %s guide.\n", word, rlsCommonWord)).Artifact.ID
	w.guideComment = decodeBody[model.Comment](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+w.guide+"/comments", map[string]any{
		"body": fmt.Sprintf("A %s %s remark on the guide.", word, rlsCommonWord),
	}, http.StatusCreated)).ID
	w.upload = uploadVersions(t, w.handler, "/api/v1/projects/"+fixture.project, word+"-notes.bin", "application/octet-stream", w.uploadBytes).ID
	w.fill(t)
	w.uncached = newRLSServer(t, database, rlsServerConfig{embedder: embedder})
	w.uncached.served.listAnswers = nil
	w.uncached.awaitWork(t)
	return w
}

// listenForAccessChanges runs, for as long as t runs, a listener hub on server's database wired to
// server as cmd/dispatch wires its shared one (main.go, listenerHub): each notification of
// store.AccessChangedChannel forgets every session's reach memory and has every open live socket
// resolve its caller again, and each of events.SessionAccessChannel does the second alone. It
// returns once the hub's first LISTEN stands, so a change the test commits after it is heard. The
// test server runs no such hub of its own, so without it an access change that no event carries,
// such as a person's member kind, reaches a live socket only at its heartbeat, which the world's
// held clock never moves.
func listenForAccessChanges(t *testing.T, server *rlsServer) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "stale access test", Dial: server.database.Pool.Listener}
	projectAccessChanged := func() {
		server.served.forgetSessionReach()
		server.served.accessChanged()
	}
	hub.Handle(store.AccessChangedChannel, func(string) { projectAccessChanged() })
	hub.Handle(events.SessionAccessChannel, func(string) { server.served.accessChanged() })
	connected := make(chan struct{})
	first := sync.OnceFunc(func() { close(connected) })
	hub.OnConnected(func() {
		projectAccessChanged()
		first()
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the access listener hub's return once its context ended", done)
	})
	testwait.Receive(t, "the access listener hub's first LISTEN", connected)
}

// fill runs every projection of what the world holds: the documents settle, the search index takes
// every text with its embedding, the search coverage counts are filled as the counts loop's first
// run fills them, and the server's own background work ends. The test calls it only before the
// change.
func (w *staleWorld) fill(t *testing.T) {
	t.Helper()
	awaitSettledDocuments(t, w.database)
	processAllPending(t, w.database, w.embedder)
	fillCoverageCounts(t, w.database)
	w.awaitWork(t)
}

// staleRead is one read of a copy of the lost project's rows, and how its answer is judged.
type staleRead struct {
	what, target string
	// mark is what the reader's answer holds before the change: a name, a word or the bytes of the
	// lost project's item. It is empty for a read whose item is a count, which the answer's
	// difference from its twin's shows.
	mark string
	// cited is, on a feed of the cited issue, its ask, whose referenced_by_count the lost project's
	// remark raises: 1 before the change and 0 after it.
	cited string
	// missing is the same read naming an item nobody holds, which holds missingName where target
	// holds name. Empty, the read names no item of its own, and its twin is staleTwin's answer of
	// target.
	missing, name, missingName string
	// drop is the members two answers read moments apart hold different values of whatever they
	// hold: the time of the read and the record a search makes of itself.
	drop []string
	// kept is a list that keeps its answers (listAnswerCache), each read again after rlsOwner fills
	// it under her own sight; revalidated is a read sent again holding the ETag the answer before
	// the change carried.
	kept, revalidated bool
}

// copies is every read of the test: the search index, keyword and meaning; the backlinks and their
// counts; the Inbox; the kept list answers, of the cited issue, whose ask's count the lost project
// raises, and of the lost issue and the lost project's guide; the upload's bytes and the issue's
// spec as a document's file; and the lost issue itself.
func (w *staleWorld) copies() []staleRead {
	lost := w.fixture.project
	issue, spec := w.issue[lost], w.spec[lost]
	missingID := missingUUID()
	search := func(path, words string, keywordsOnly bool) string {
		query := url.Values{"q": {words}, "limit": {"50"}}
		if keywordsOnly {
			query.Set("keywords_only", "true")
		}
		return path + "?" + query.Encode()
	}
	searched := []string{"search_id", "took_ms"}
	missingIssue := func(what, path string, mark string, kept bool) staleRead {
		return staleRead{
			what: what, target: strings.ReplaceAll(path, "{key}", issue), mark: mark,
			missing: strings.ReplaceAll(path, "{key}", rlsMissingIssue), name: issue, missingName: rlsMissingIssue,
			kept: kept, revalidated: kept,
		}
	}
	missingObject := func(what, path, id, mark string, kept, revalidated bool) staleRead {
		return staleRead{
			what: what, target: strings.ReplaceAll(path, "{id}", id), mark: mark,
			missing: strings.ReplaceAll(path, "{id}", missingID), name: id, missingName: missingID,
			kept: kept, revalidated: revalidated,
		}
	}
	ref := func(node string) string { return url.QueryEscape("dispatch://" + node) }
	return []staleRead{
		{
			what: "the keyword search", target: search("/api/v1/search/results", w.word, true), mark: issue,
			missing: search("/api/v1/search/results", staleMissingWord, true), name: w.word, missingName: staleMissingWord, drop: searched,
		},
		{
			what: "the search", target: search("/api/v1/search", w.word, false), mark: issue,
			missing: search("/api/v1/search", staleMissingWord, false), name: w.word, missingName: staleMissingWord, drop: searched,
		},
		{what: "the meaning search", target: search("/api/v1/search", rlsMeaningQuery, false), mark: issue, drop: searched},
		{what: "the search coverage", target: "/api/v1/search/coverage"},
		{what: "the cited issue's references", target: "/api/v1/issues/" + w.cited + "/references", mark: w.cite},
		{what: "the cited issue's backlinks", target: "/api/v1/references?to=" + ref(w.cited), mark: w.cite},
		{what: "the cited ask's backlinks", target: "/api/v1/references?to=" + ref(w.cited+"/ask/"+w.ask), mark: w.cite},
		{what: "the cited issue's backlink count", target: "/api/v1/issues/" + w.cited},
		{what: "the cited issue's backlink count in /api/v2", target: "/api/v2/issues/" + w.cited + "?include=referenced_by_count"},
		{what: "the cited ask's backlink count", target: "/api/v1/asks/" + w.ask},
		{
			what: "what the lost remark cites", target: "/api/v1/references?from=" + ref(issue+"/comment/"+w.cite), mark: w.cited,
			missing: "/api/v1/references?from=" + ref(issue+"/comment/"+missingID), name: w.cite, missingName: missingID,
		},
		{what: "the Inbox", target: "/api/v1/inbox", mark: w.readerAsk},
		{what: "the replies", target: "/api/v1/me/replies", mark: w.reply, drop: []string{"as_of"}},
		{what: "the threads", target: "/api/v2/me/threads", mark: w.reply, drop: []string{"as_of"}},
		{what: "the cited issue's kept feed", target: "/api/v1/issues/" + w.cited + "/events", cited: w.ask, kept: true, revalidated: true},
		{what: "the cited issue's kept feed in /api/v2", target: "/api/v2/issues/" + w.cited + "/events", cited: w.ask, kept: true, revalidated: true},
		missingIssue("the lost issue's kept comment list", "/api/v1/issues/{key}/comments", w.readerComment, true),
		missingIssue("the lost issue's kept comment list in /api/v2", "/api/v2/issues/{key}/comments", w.readerComment, true),
		missingIssue("the lost issue's kept feed", "/api/v1/issues/{key}/events", w.readerComment, true),
		missingIssue("the lost issue's kept feed in /api/v2", "/api/v2/issues/{key}/events", w.readerComment, true),
		missingObject("the lost guide's kept comment list", "/api/v1/artifacts/{id}/comments", w.guide, w.guideComment, true, true),
		missingObject("the lost guide's kept comment list in /api/v2", "/api/v2/artifacts/{id}/comments", w.guide, w.guideComment, true, true),
		missingObject("the upload's bytes", "/api/v1/artifacts/{id}/versions/1", w.upload, string(w.uploadBytes), false, true),
		missingObject("the upload's download", "/api/v1/artifacts/{id}/versions/1?download=true", w.upload, string(w.uploadBytes), false, true),
		missingObject("the document's version", "/api/v1/artifacts/{id}/versions/1", spec, w.word, false, true),
		missingObject("the document's file", "/api/v1/artifacts/{id}/versions/1?download=true", spec, w.word, false, true),
		missingIssue("the lost issue", "/api/v1/issues/{key}", w.word, false),
	}
}

// twin is read's twin answer, read on the server that keeps nothing: the reader's read of the
// missing item, or staleTwin's own read of target. It answers the twin with the name it holds where
// the reader's answer holds name.
func (w *staleWorld) twin(t *testing.T, read staleRead) (twin *httptest.ResponseRecorder, name, twinName string) {
	t.Helper()
	if read.missing != "" {
		return w.uncached.as(t, w.fixture.reader, http.MethodGet, read.missing, nil), read.name, read.missingName
	}
	return w.uncached.as(t, staleTwin, http.MethodGet, read.target, nil), w.fixture.reader, staleTwin
}

// staleBody is body with each member drop names taken out at any depth, encoded again, so two
// answers read moments apart compare on what they hold. A body that is not JSON is answered as it
// is.
func staleBody(body string, drop []string) string {
	var decoded any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		return body
	}
	var strip func(value any)
	strip = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for _, member := range drop {
				delete(value, member)
			}
			for _, member := range value {
				strip(member)
			}
		case []any:
			for _, item := range value {
				strip(item)
			}
		}
	}
	strip(decoded)
	encoded, err := json.Marshal(decoded)
	if err != nil {
		return body
	}
	return string(encoded)
}

// sameAsTwin reports whether got answers what twin does, once twinName is read as name in twin's
// body and drop is taken out of both, and answers the two bodies it compared.
func sameAsTwin(got, twin *httptest.ResponseRecorder, name, twinName string, drop []string) (bool, string, string) {
	gotBody := staleBody(got.Body.String(), drop)
	twinBody := staleBody(strings.ReplaceAll(twin.Body.String(), twinName, name), drop)
	return got.Code == twin.Code && gotBody == twinBody, gotBody, twinBody
}

// requireTwin fails t unless got, the reader's answer of read after the change, is the twin's
// answer: the answer for an item that does not exist. A feed of the cited issue is first held to
// its count of the lost remark's citation, which names the item a kept answer still holds.
func (w *staleWorld) requireTwin(t *testing.T, read staleRead, what string, got, twin *httptest.ResponseRecorder, name, twinName string) {
	t.Helper()
	if read.cited != "" && got.Code == http.StatusOK {
		if count := citedCount(t, what, got.Body.Bytes(), read.cited); count != 0 {
			t.Errorf("%s counts %v citations of the cited ask, want 0: only the lost project's remark cites it", what, count)
		}
	}
	if same, gotBody, twinBody := sameAsTwin(got, twin, name, twinName, read.drop); !same {
		t.Errorf("%s: the reader is answered %d %s\nwant the answer for an item that does not exist, %d %s",
			what, got.Code, cutBody(gotBody), twin.Code, cutBody(twinBody))
	}
}

// showCopies reads every copy as the reader before the change and fails t unless each shows the
// lost project's item: the answer holds its mark, a feed counts the lost remark's citation, and
// the answer is not its twin's. Each kept list is read again holding its ETag, which is answered
// 304, and then by rlsOwner, so the list keeps an answer of each sight. It answers the ETag each
// answer carried, by target.
func (w *staleWorld) showCopies(t *testing.T, reads []staleRead) map[string]string {
	t.Helper()
	reader := w.fixture.reader
	etags := map[string]string{}
	for _, read := range reads {
		what := read.what + " before the change"
		got := w.as(t, reader, http.MethodGet, read.target, nil)
		if got.Code != http.StatusOK {
			t.Errorf("%s: status=%d body=%s, want 200", what, got.Code, cutBody(got.Body.String()))
			continue
		}
		if read.mark != "" {
			requireHolds(t, what, got.Body.String(), read.mark)
		}
		if read.cited != "" {
			if count := citedCount(t, what, got.Body.Bytes(), read.cited); count != 1 {
				t.Errorf("%s counts %v citations of the cited ask, want 1: the lost project's remark cites it", what, count)
			}
		}
		twin, name, twinName := w.twin(t, read)
		if same, body, _ := sameAsTwin(got, twin, name, twinName, read.drop); same {
			t.Errorf("%s answers what its twin answers, so the read shows no item of %s: %s", what, w.fixture.project, cutBody(body))
		}
		etags[read.target] = got.Header().Get("ETag")
		if read.kept {
			etag := listETagOf(t, got, what)
			requireNotModified(t, sightRead(t, w.socketWorld.rlsServer, reader, read.target, etag), etag, what+" holding its ETag")
			w.asOK(t, rlsOwner, http.MethodGet, read.target, nil, http.StatusOK)
		}
	}
	return etags
}

// requireCopiesAsMissing reads every copy as the reader after the change and fails t unless each
// answer is the twin's: unconditional, holding the ETag the answer before the change carried, which
// must not be answered 304, and, for a kept list, again after rlsOwner fills it under her sight.
func (w *staleWorld) requireCopiesAsMissing(t *testing.T, reads []staleRead, etags map[string]string) {
	t.Helper()
	reader := w.fixture.reader
	for _, read := range reads {
		twin, name, twinName := w.twin(t, read)
		w.requireTwin(t, read, read.what+" after the change", w.as(t, reader, http.MethodGet, read.target, nil), twin, name, twinName)
		if etag := etags[read.target]; read.revalidated && etag != "" {
			what := read.what + " after the change, holding the ETag of its answer before"
			if got := sightRead(t, w.socketWorld.rlsServer, reader, read.target, etag); got.Code == http.StatusNotModified {
				t.Errorf("%s: 304, want the answer for an item that does not exist, %d %s", what, twin.Code, cutBody(twin.Body.String()))
			} else {
				w.requireTwin(t, read, what, got, twin, name, twinName)
			}
		}
		if read.kept {
			w.asOK(t, rlsOwner, http.MethodGet, read.target, nil, http.StatusOK)
			w.requireTwin(t, read, read.what+" after the change and "+rlsOwner+"'s read", w.as(t, reader, http.MethodGet, read.target, nil), twin, name, twinName)
		}
	}
}

// requireStillStored fails t unless rlsOwner, who still sees the lost project, reads what backs
// each copy after the change: the search index with its embeddings, the backlinks, the rows of the
// reader's Inbox, the upload's bytes and the document's file. No projection ran since the change,
// so a reader's empty answer is not a copy caught up.
func (w *staleWorld) requireStillStored(t *testing.T) {
	t.Helper()
	lost := w.fixture.project
	issue := w.issue[lost]
	for _, read := range []struct{ what, target, mark string }{
		{"keyword search", "/api/v1/search/results?" + url.Values{"q": {w.word}, "keywords_only": {"true"}}.Encode(), issue},
		{"meaning search", "/api/v1/search?" + url.Values{"q": {rlsMeaningQuery}, "limit": {"50"}}.Encode(), issue},
		{"backlinks of the cited issue", "/api/v1/references?to=" + url.QueryEscape("dispatch://"+w.cited), w.cite},
		{"read of the reply to the reader", "/api/v1/issues/" + issue + "/comments", w.reply},
		{"read of the ask handed to the reader", "/api/v1/asks/" + w.readerAsk, w.fixture.reader},
		{"download of the upload", "/api/v1/artifacts/" + w.upload + "/versions/1?download=true", string(w.uploadBytes)},
		{"download of the document", "/api/v1/artifacts/" + w.spec[lost] + "/versions/1?download=true", w.word},
	} {
		requireHolds(t, rlsOwner+"'s "+read.what+" after the change", w.asOK(t, rlsOwner, http.MethodGet, read.target, nil, http.StatusOK).Body.String(), read.mark)
	}
}

// requireNoExportRoute fails t for each route a route file declares (routeRegistry), and each
// pattern the server mounted, that names an export, and logs that none does: this test reads no
// export because Dispatch serves none, and a route that exports would need its own read here.
func requireNoExportRoute(t *testing.T, mounted []string) {
	t.Helper()
	patterns := make([]string, 0, len(routeRegistry)+len(mounted))
	for _, route := range routeRegistry {
		patterns = append(patterns, route.Method+" "+route.Pattern)
	}
	patterns = append(patterns, mounted...)
	for _, pattern := range patterns {
		if strings.Contains(strings.ToLower(pattern), "export") {
			t.Errorf("%s names an export: this test's reads hold no export, so it needs a read of its own", pattern)
		}
	}
	t.Logf("no route exports: none of the %d routes the route files declare and the %d patterns the server mounted names an export", len(routeRegistry), len(mounted))
}

// TestARevokedReaderSeesNothingThroughAStaleProjection: a reader who loses a project while a copy
// of its rows is behind is given nothing of the project through that
// copy. Each fixture (staleFixtures) keeps one credential, the reader's browser, and one server
// throughout. Before the change the reader reads every copy (staleWorld.copies) and each shows the
// item, and its open live subscription is sent an event of the project. Then the access changes,
// with no projection run after it (no processAllPending, no embed worker, no settlement waited
// on); rlsOwner reads that the backing rows and bytes are still stored; and every copy the reader
// reads again answers what a twin answers that names an item that does not exist - a missing id,
// a missing word, or a person who never had the project - a read holding the earlier ETag gets
// that answer and not a 304, and a kept list answers it after rlsOwner fills it under her sight.
// The open subscription ends (behind), with nothing of the project sent before its end, whether
// an event of the change (access.RemovePrincipal, access.PutGroup) or its announcement on
// store.AccessChangedChannel alone (a person's member kind, migration 20261203201347) told the
// socket; the test awaits the end before it writes anything more, so no later write races it. A
// resubscribe from where the feed ended is then sent nothing of the project before a later witness
// event of a project the reader still sees.
func TestARevokedReaderSeesNothingThroughAStaleProjection(t *testing.T) {
	t.Parallel()
	for _, fixture := range staleFixtures() {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			w := newStaleWorld(t, fixture)
			requireNoExportRoute(t, w.mux.mounted())
			lost := fixture.project
			client := w.dial(t, fixture.reader)
			since := subscribeEvents(t, client, "e", nil)
			seen := feedUntil(t, client, "e", w.retitle(t, lost, fmt.Sprintf("The %s %s issue, retitled while the reader sees it", w.word, rlsCommonWord)))
			requireMarker(t, "the reader's subscription while it sees "+lost, seen)
			// The retitle is filled into every copy before the change, so the reads show copies
			// that are current.
			w.fill(t)
			reads := w.copies()
			etags := w.showCopies(t, reads)

			fixture.revoke(t, w)
			ended := awaitEnded(t, client, "e")
			requireEndedBehind(t, "the reader's subscription after it lost "+lost, ended)
			w.requireNoneOf(t, "the reader's subscription after it lost "+lost, ended.events, lost)
			w.requireStillStored(t)
			w.requireCopiesAsMissing(t, reads, etags)
			w.requireNothingOfAfterResubscribe(t, client, "e", ended.last(seen.last(since)), lost, rlsOpen, fixture.name)
			t.Logf("%s: %d reads of the copies before and after the change, %d of them kept lists, and the live subscription ended %q",
				fixture.name, len(reads), keptCount(reads), ended.ended.Reason)
		})
	}
}

// keptCount is how many of reads are kept lists.
func keptCount(reads []staleRead) int {
	count := 0
	for _, read := range reads {
		if read.kept {
			count++
		}
	}
	return count
}
