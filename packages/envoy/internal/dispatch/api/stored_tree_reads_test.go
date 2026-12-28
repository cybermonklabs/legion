package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

var unshownTexts atomic.Int64

func unshownText(text string) string {
	return text + " (" + strconv.FormatInt(unshownTexts.Add(1), 10) + ")"
}

func storedTreeOf(t *testing.T, database *store.Store, text string) (json.RawMessage, bool) {
	t.Helper()
	return storedTreeIn(t, database, pmdoc.DisplayLatest, text)
}

func storedBodyTreeOf(t *testing.T, database *store.Store, text string) (json.RawMessage, bool) {
	t.Helper()
	return storedTreeIn(t, database, pmdoc.DisplayBody, text)
}

func storedTreeIn(t *testing.T, database *store.Store, mode pmdoc.DisplayMode, text string) (json.RawMessage, bool) {
	t.Helper()
	awaitQuietDatabase(t, database, false)
	return tableTreeIn(t, database, mode, text)
}

func tableTreeIn(t *testing.T, database *store.Store, mode pmdoc.DisplayMode, text string) (json.RawMessage, bool) {
	t.Helper()
	key := texttrees.Key{Sum: pmdoc.TextSum(text), Mode: mode}
	stored, err := texttrees.New(database.Pool).ReadKeys(context.Background(), []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read the stored tree of %q: %v", text, err)
	}
	tree, held := stored[key]
	return tree, held
}

func requireAnsweredTree(t *testing.T, response *httptest.ResponseRecorder, treePath, text string) {
	t.Helper()
	got, held := valueAt(t, response, treePath)
	if !held {
		t.Fatalf("the answer carries no %s:\n\t%s", treePath, response.Body.String())
	}
	want := sameShape(t, pmdoc.DisplayJSON(text, pmdoc.DisplayLatest))
	if !bytes.Equal(got, want) {
		t.Errorf("%s is\n\t%s\nwant ReadForDisplay's tree of %q\n\t%s", treePath, got, text, want)
	}
}

func commentingIssue(t *testing.T, handler http.Handler, project, body string) string {
	t.Helper()
	issue := createInteractionIssue(t, handler, project, "Stored display tree reads", "A spec")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": body}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", created.Code, created.Body.String())
	}
	return issue.Key
}

//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestACommentListAfterARestartMakesNoDisplayTree(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	commentBody := unshownText("The **restart** read's own body: stored once, read back as bytes.")
	key := commentingIssue(t, handler, "RSTRT", commentBody)
	if _, held := storedBodyTreeOf(t, database, commentBody); !held {
		t.Fatalf("the write stored no display tree of %q, so the read has nothing to copy", commentBody)
	}

	builds := pmdoc.DisplayTreeBuilds()
	response := treesRequest(t, handler, "/api/v1/issues/"+key+"/comments", true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
		t.Errorf("the comment list built %d display trees with every tree stored, want none", built)
	}
	requireAnsweredTree(t, response, "0.body_tree", commentBody)
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestAReadOfAnUnstoredTextBuildsItsTreeAndStoresIt(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	commentBody := unshownText("A body *no* row holds a tree of yet, read the long way.")
	key := commentingIssue(t, handler, "UNSTR", commentBody)
	awaitBackgroundWrites(t, served)
	if _, err := database.Pool.Exec(context.Background(), `delete from text_trees`); err != nil {
		t.Fatalf("drop the stored trees: %v", err)
	}

	builds := pmdoc.DisplayTreeBuilds()
	response := treesRequest(t, handler, "/api/v1/issues/"+key+"/comments", true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
		t.Errorf("the comment list built %d display trees for one unstored body, want 1", built)
	}
	awaitBackgroundWrites(t, served)
	stored, held := storedBodyTreeOf(t, database, commentBody)
	if !held {
		t.Fatalf("the read answered %q and stored no tree of it", commentBody)
	}

	builds = pmdoc.DisplayTreeBuilds()
	again := treesRequest(t, handler, "/api/v1/issues/"+key+"/comments", true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
		t.Errorf("a second read of the same body built %d display trees, want none", built)
	}
	requireAnsweredTree(t, response, "0.body_tree", commentBody)
	requireAnsweredTree(t, again, "0.body_tree", commentBody)
	if want := pmdoc.DisplayJSON(commentBody, pmdoc.DisplayBody); !bytes.Equal(stored, want) {
		t.Errorf("the tree the read stored is\n\t%s\nwant the one it answered\n\t%s", stored, want)
	}
}

//nolint:paralleltest // it moves the process's display parser version (pmdoc.SetDisplayTreeVersionForTest) and counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built.
func TestAReadOfATreeStoredAtAnotherVersionBuildsItsOwn(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	commentBody := unshownText("A body whose stored tree another **parser** version read.")
	key := commentingIssue(t, handler, "OLDVR", commentBody)
	if _, held := storedBodyTreeOf(t, database, commentBody); !held {
		t.Fatalf("the write stored no display tree of %q", commentBody)
	}

	restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
	defer restore()
	builds := pmdoc.DisplayTreeBuilds()
	response := treesRequest(t, handler, "/api/v1/issues/"+key+"/comments", true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
		t.Errorf("the comment list built %d display trees at a version the table does not hold, want 1", built)
	}
	awaitBackgroundWrites(t, served)
	if _, held := storedBodyTreeOf(t, database, commentBody); !held {
		t.Errorf("the read at version %d stored no tree of its own", pmdoc.DisplayTreeVersionNow())
	}
	requireAnsweredTree(t, response, "0.body_tree", commentBody)
}

func countedTreesRead(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set("Dispatch-Trees", "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return response
}

// If this test fails because it is brittle, delete it.
func TestACommentListReadsItsStoredTreesInOneStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := newTestServer(t, testServerOptions{
		store:    traced,
		identity: headerIdentity(database),
		settle:   pastTheRun,
	})
	bodies := []string{
		unshownText("The **first** of several bodies this list answers."),
		unshownText("The *second*, with a `code span` in it."),
		unshownText("The third, which [links](https://example.test) somewhere."),
		unshownText("The fourth, whose body is plain words."),
		unshownText("The fifth and last, ending the page."),
	}
	issue := createInteractionIssue(t, handler, "ONEQ", "One query for the whole page", "A spec")
	for _, body := range bodies {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": body}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the comment %q: status=%d body=%s", body, created.Code, created.Body.String())
		}
	}
	awaitQuietDatabase(t, database, false)
	if err := texttrees.For(database).Store(context.Background(), pmdoc.DisplayBody, bodies...); err != nil {
		t.Fatalf("store the comment bodies' display trees: %v", err)
	}
	for _, body := range bodies {
		if _, held := storedBodyTreeOf(t, database, body); !held {
			t.Fatalf("the stored-tree fixture holds no display tree of %q", body)
		}
	}
	counter.take()

	response := countedTreesRead(t, handler, "/api/v1/issues/"+issue.Key+"/comments")
	counted := counter.take()
	var reads, writes int
	for _, statement := range counted {
		switch {
		case strings.Contains(statement, "from text_trees"):
			reads++
		case strings.Contains(statement, "insert into text_trees"):
			writes++
		}
	}
	if reads != 1 || writes != 0 {
		t.Fatalf("the list of %d comments made %d reads and %d writes of text_trees, want 1 and 0:\n%s",
			len(bodies), reads, writes, strings.Join(roundTripLines(counted), "\n"))
	}
	for index, body := range bodies {
		requireAnsweredTree(t, response, strconv.Itoa(index)+".body_tree", body)
	}
}

// A read of /api/v2's answers under `Dispatch-Trees: 1` sends its page read and its marks read
// inside one transaction (`begin` … `commit`), reads the trees of its page's texts from the table in
// one statement after that commit, answers a reply's body with the tree the table holds for it, and
// stores each tree it had to build. A reader resolved while the transaction holds its connection
// asks the table for nothing and stores nothing, so the read resolves its trees after the
// transaction ends.
func TestTheAnswersReadOnAPIV2ReadsItsStoredTreesAndStoresTheTreesItBuilt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:    traced,
		identity: headerIdentity(database),
		settle:   pastTheRun,
	})
	question := unshownText("Which **queue** carries the answers read?")
	answer := unshownText("The *first* queue, as the answer says.")
	reply := unshownText("A *reply* to the queue question, before its answer.")
	issue := createInteractionIssue(t, handler, "AVTR", "The answers read's trees", "A spec")
	ask := openAskAs(t, handler, issue.Key, "session-asking", question)
	if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]string{"ask_id": ask, "body": reply}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies on ask %s: status=%d body=%s", ask, replied.Code, replied.Body.String())
	}
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"selected": []string{"Yes"}, "text": answer}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("alice answers ask %s: status=%d body=%s", ask, answered.Code, answered.Body.String())
	}
	awaitBackgroundWrites(t, served)
	if _, err := database.Pool.Exec(context.Background(), `delete from text_trees`); err != nil {
		t.Fatalf("drop the stored trees: %v", err)
	}
	for _, text := range []string{question, answer} {
		if _, held := pmdoc.HeldDisplayTree(pmdoc.TextSum(text), pmdoc.DisplayLatest); held {
			t.Fatalf("UNKNOWN: the process already holds the tree of %q, so the read would ask the table for none", text)
		}
	}
	storedReply := json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"The tree the table holds for the reply."}]}]}`)
	if bytes.Equal(sameShape(t, storedReply), sameShape(t, pmdoc.DisplayTreeToStore(reply, pmdoc.DisplayBody))) {
		t.Fatalf("UNKNOWN: the tree stored for %q is the one a read builds, so serving it shows no store read", reply)
	}
	if err := texttrees.New(database.Pool).StoreModeTrees(context.Background(), []texttrees.ModeTree{
		{Key: texttrees.Key{Sum: pmdoc.TextSum(reply), Mode: pmdoc.DisplayBody}, Tree: storedReply},
	}); err != nil {
		t.Fatalf("store the reply's tree: %v", err)
	}
	if held, stored := tableTreeIn(t, database, pmdoc.DisplayBody, reply); !stored || !bytes.Equal(sameShape(t, held), sameShape(t, storedReply)) {
		t.Fatalf("UNKNOWN: the table holds %s for the reply %q, not the tree this test stored", held, reply)
	}
	if _, held := pmdoc.HeldDisplayTree(pmdoc.TextSum(reply), pmdoc.DisplayBody); held {
		t.Fatalf("UNKNOWN: the process already holds the body tree of %q, so the read would ask the table for none", reply)
	}
	awaitQuietDatabase(t, database, false)
	counter.take()

	response := countedTreesRead(t, handler, "/api/v2/me/answers")
	counted := counter.take()
	lines := strings.Join(roundTripLines(counted), "\n")
	begin := slices.IndexFunc(counted, func(statement string) bool { return strings.HasPrefix(statement, "begin") })
	commit := max(begin, 0) + slices.Index(counted[max(begin, 0):], "commit")
	if begin < 0 || commit < begin {
		t.Fatalf("the read of /api/v2's answers sent no begin followed by a commit:\n%s", lines)
	}
	for _, read := range []struct{ what, fragment string }{{"page read", "with answered as"}, {"marks read", "from answer_agreements g"}} {
		if index := slices.IndexFunc(counted, func(statement string) bool { return strings.Contains(statement, read.fragment) }); index <= begin || index >= commit {
			t.Fatalf("the read of /api/v2's answers sent its %s as statement %d, want it inside its snapshot, statements %d to %d:\n%s",
				read.what, index+1, begin+1, commit+1, lines)
		}
	}
	reads := 0
	for index, statement := range counted {
		if strings.Contains(statement, "from text_trees") {
			reads++
			if index <= commit {
				t.Errorf("the read of /api/v2's answers read text_trees as statement %d, want it after its snapshot's commit, statement %d:\n%s",
					index+1, commit+1, lines)
			}
		}
	}
	if reads != 1 {
		t.Errorf("the read of /api/v2's answers made %d reads of text_trees, want 1:\n%s", reads, lines)
	}
	awaitBackgroundWrites(t, served)
	for _, text := range []string{question, answer} {
		if _, stored := tableTreeIn(t, database, pmdoc.DisplayLatest, text); !stored {
			t.Errorf("the read of /api/v2's answers built the tree of %q and stored none", text)
		}
	}
	requireAnsweredTree(t, response, "items.0.question_tree", question)
	requireAnsweredTree(t, response, "items.0.answer.text_tree", answer)
	requireAnsweredTree(t, response, "items.1.question_tree", question)
	if got, held := valueAt(t, response, "items.1.reply.body_tree"); !held || !bytes.Equal(got, sameShape(t, storedReply)) {
		t.Errorf("the reply carries body_tree %s, want the tree the table holds for it, %s:\n\t%s", got, storedReply, response.Body.String())
	}
}

func TestAReadInsideAReadOnlyTransactionStoresNoTree(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	served := directServer(deps)
	const body = "A body shaped inside a **read-only** transaction."

	held := poolguard.WithTransactionTracking(context.Background())
	tx, err := database.Pool.BeginTx(held, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("open the read-only transaction: %v", err)
	}
	reader := served.readDisplayTrees(held, true)
	read := shapedComment{Comment: model.Comment{Body: body}}
	read.shape(reader)
	reader.resolve()
	if read.BodyTree == nil {
		t.Errorf("the shaping inside the read-only transaction answered no tree of %q", body)
	}
	if _, stored := storedBodyTreeOf(t, database, body); stored {
		t.Errorf("the read inside the read-only transaction stored a tree of %q", body)
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatalf("roll the read-only transaction back: %v", err)
	}

	served.storeBodyDisplayTrees(context.Background(), "the same texts outside it", body)
	served.detached.Wait()
	if _, stored := storedBodyTreeOf(t, database, body); !stored {
		t.Errorf("the same store outside the transaction stored no tree of %q", body)
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestABroadcastReadTakesItsStoredTreeAndStoresAMiss(t *testing.T) {
	storedBody := unshownText("The **deploy** is held: send status, please.")
	unstoredBody := unshownText("The *rollback* is rehearsed: carry on, all of you.")
	listener, _ := newBroadcastListener(t, broadcastSessions)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	send := func(body string) string {
		t.Helper()
		sent := postBroadcast(t, handler, map[string]any{
			"body": body, "delivery": "steer", "session_ids": []string{"planner", "tester"},
		}, "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("send the broadcast %q: status=%d body=%s", body, sent.Code, sent.Body.String())
		}
		created := decodeBody[broadcastResponse](t, sent)
		awaitBroadcastDeliveries(t, handler, created.ID)
		return created.ID
	}
	stored, unstored := send(storedBody), send(unstoredBody)
	if _, held := storedBodyTreeOf(t, database, storedBody); !held {
		t.Fatalf("the send stored no display tree of %q, so the read has nothing to copy", storedBody)
	}

	builds := pmdoc.DisplayTreeBuilds()
	response := treesRequest(t, handler, "/api/v1/broadcasts/"+stored, true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
		t.Errorf("the broadcast read made %d display trees with its body's tree stored, want none", built)
	}
	requireAnsweredTree(t, response, "body_tree", storedBody)

	if _, err := database.Pool.Exec(context.Background(), `delete from text_trees`); err != nil {
		t.Fatalf("drop the stored trees: %v", err)
	}
	builds = pmdoc.DisplayTreeBuilds()
	answered := treesRequest(t, handler, "/api/v1/broadcasts/"+unstored, true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
		t.Errorf("the broadcast read made %d display trees for one unstored body, want 1", built)
	}
	awaitBackgroundWrites(t, served)
	if _, held := storedBodyTreeOf(t, database, unstoredBody); !held {
		t.Fatalf("the read answered %q and stored no tree of it", unstoredBody)
	}
	requireAnsweredTree(t, answered, "body_tree", unstoredBody)
	requireAnsweredTree(t, answered, "recipients.0.message.body_tree", unstoredBody)
}

// If this test fails because it is brittle, delete it.
func TestAVersionsDisplayTreeIsStoredOnItsFirstRead(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "VRTR", "A version's own tree", unshownText("# Head\n\nIts *own* text."))
	target := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/versions/1"

	first := treesRequest(t, handler, target, true)
	version := decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, first)
	if version.Markdown == "" {
		t.Fatalf("the version read answered no markdown:\n\t%s", first.Body.String())
	}
	awaitBackgroundWrites(t, served)
	stored, held := storedTreeIn(t, database, pmdoc.DisplayVersion, version.Markdown)
	if !held {
		t.Fatalf("the first read of the version stored no tree of %q", version.Markdown)
	}
	if want := sameShape(t, pmdoc.DisplayJSON(version.Markdown, pmdoc.DisplayVersion)); !bytes.Equal(sameShape(t, stored), want) {
		t.Errorf("the stored version tree is\n\t%s\nwant the version mode's reading\n\t%s", stored, want)
	}
}

func TestACutAReadAnswersCarriesItsTreeAndStoresNone(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "CUTS", "A cut stores no tree", "A spec")
	question := strings.Repeat("Should the *cut* be stored? ", 12)
	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	askRef := "dispatch://" + issue.Key + "/ask/" + decodeBody[model.Ask](t, asked).ID
	cited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "Decided in " + askRef}, "alice")
	if cited.Code != http.StatusCreated {
		t.Fatalf("create the message: status=%d body=%s", cited.Code, cited.Body.String())
	}
	messageRef := "dispatch://" + issue.Key + "/message/" + decodeBody[model.Message](t, cited).ID
	root := strings.Repeat("A **long** first line of the thread. ", 6)
	rooted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": root}, "alice")
	if rooted.Code != http.StatusCreated {
		t.Fatalf("create the thread's root: status=%d body=%s", rooted.Code, rooted.Body.String())
	}
	sessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A reply, so alice's Inbox has the thread.", "reply_to": decodeBody[model.Comment](t, rooted).ID,
	})
	awaitBackgroundWrites(t, served)
	rowsOf := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from text_trees`).Scan(&count); err != nil {
			t.Fatalf("count the stored trees: %v", err)
		}
		return count
	}
	before := rowsOf()

	references := treesRequest(t, handler, "/api/v1/references?from="+url.QueryEscape(messageRef), true)
	replies := treesRequest(t, handler, "/api/v1/me/replies", true)
	awaitBackgroundWrites(t, served)
	if after := rowsOf(); after != before {
		t.Errorf("the two reads left %d text_trees rows, want the %d before them", after, before)
	}
	for _, read := range []struct {
		name, textPath, treePath, whole string
		response                        *httptest.ResponseRecorder
	}{
		{"a backlink's excerpt", "edges.0.excerpt.text", "edges.0.excerpt.text_tree", question, references},
		{"an Inbox row's subject", "rows.0.subject", "rows.0.subject_tree", strings.TrimSpace(root), replies},
	} {
		raw, held := valueAt(t, read.response, read.textPath)
		var text string
		if !held || json.Unmarshal(raw, &text) != nil || text == "" || text == read.whole {
			t.Fatalf("%s is %s, want a cut of a longer text:\n\t%s", read.name, raw, read.response.Body.String())
		}
		if _, stored := storedTreeOf(t, database, text); stored {
			t.Errorf("%s %q has a text_trees row; a cut is read where it stands", read.name, text)
		}
		requireAnsweredTree(t, read.response, read.treePath, text)
	}
}
