//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

func storedBodyTreeOf(t *testing.T, database *store.Store, text string) (json.RawMessage, bool) {
	t.Helper()
	return testserver.StoredTreeIn(t, database, pmdoc.DisplayBody, text)
}

//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestACommentListAfterARestartMakesNoDisplayTree(t *testing.T) {
	handler, database := testserver.NewTestHandlerWithStore(t)
	commentBody := apitest.UnshownText("The **restart** read's own body: stored once, read back as bytes.")
	key := apitest.CommentingIssue(t, handler, "RSTRT", commentBody)
	if _, held := storedBodyTreeOf(t, database, commentBody); !held {
		t.Fatalf("the write stored no display tree of %q, so the read has nothing to copy", commentBody)
	}

	builds := pmdoc.DisplayTreeBuilds()
	response := apitest.TreesRequest(t, handler, "/api/v1/issues/"+key+"/comments", true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
		t.Errorf("the comment list built %d display trees with every tree stored, want none", built)
	}
	apitest.RequireAnsweredTree(t, response, "0.body_tree", commentBody)
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestAReadOfAnUnstoredTextBuildsItsTreeAndStoresIt(t *testing.T) {
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	commentBody := apitest.UnshownText("A body *no* row holds a tree of yet, read the long way.")
	key := apitest.CommentingIssue(t, handler, "UNSTR", commentBody)
	testserver.AwaitBackgroundWrites(t, served)
	if _, err := database.Pool.Exec(context.Background(), `delete from text_trees`); err != nil {
		t.Fatalf("drop the stored trees: %v", err)
	}

	builds := pmdoc.DisplayTreeBuilds()
	response := apitest.TreesRequest(t, handler, "/api/v1/issues/"+key+"/comments", true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
		t.Errorf("the comment list built %d display trees for one unstored body, want 1", built)
	}
	testserver.AwaitBackgroundWrites(t, served)
	stored, held := storedBodyTreeOf(t, database, commentBody)
	if !held {
		t.Fatalf("the read answered %q and stored no tree of it", commentBody)
	}

	builds = pmdoc.DisplayTreeBuilds()
	again := apitest.TreesRequest(t, handler, "/api/v1/issues/"+key+"/comments", true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
		t.Errorf("a second read of the same body built %d display trees, want none", built)
	}
	apitest.RequireAnsweredTree(t, response, "0.body_tree", commentBody)
	apitest.RequireAnsweredTree(t, again, "0.body_tree", commentBody)
	if want := pmdoc.DisplayJSONWithout(commentBody, pmdoc.DisplayBody, nil); !bytes.Equal(stored, want) {
		t.Errorf("the tree the read stored is\n\t%s\nwant the one it answered\n\t%s", stored, want)
	}
}

func countedTreesRead(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(context.Background(), apitest.CountedRead{}, true)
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
	counter := &testserver.RoundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store:    traced,
		Identity: apitest.HeaderIdentity(database),
		Settle:   apitest.PastTheRun,
	})
	bodies := []string{
		apitest.UnshownText("The **first** of several bodies this list answers."),
		apitest.UnshownText("The *second*, with a `code span` in it."),
		apitest.UnshownText("The third, which [links](https://example.test) somewhere."),
		apitest.UnshownText("The fourth, whose body is plain words."),
		apitest.UnshownText("The fifth and last, ending the page."),
	}
	issue := apitest.CreateInteractionIssue(t, handler, "ONEQ", "One query for the whole page", "A spec")
	for _, body := range bodies {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": body}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the comment %q: status=%d body=%s", body, created.Code, created.Body.String())
		}
	}
	testserver.AwaitQuietDatabase(t, database, false)
	if err := texttrees.For(database).Store(context.Background(), pmdoc.DisplayBody, bodies...); err != nil {
		t.Fatalf("store the comment bodies' display trees: %v", err)
	}
	for _, body := range bodies {
		if _, held := storedBodyTreeOf(t, database, body); !held {
			t.Fatalf("the stored-tree fixture holds no display tree of %q", body)
		}
	}
	counter.Take()

	response := countedTreesRead(t, handler, "/api/v1/issues/"+issue.Key+"/comments")
	trips, batched := counter.TakeBatched()
	counted := append(trips, batched...)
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
			len(bodies), reads, writes, strings.Join(apitest.RoundTripLines(counted), "\n"))
	}
	for index, body := range bodies {
		apitest.RequireAnsweredTree(t, response, strconv.Itoa(index)+".body_tree", body)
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
	trace := &apitest.PoolStatements{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, trace, nil)}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    traced,
		Identity: apitest.HeaderIdentity(database),
		Settle:   apitest.PastTheRun,
	})
	question := apitest.UnshownText("Which **queue** carries the answers read?")
	answer := apitest.UnshownText("The *first* queue, as the answer says.")
	reply := apitest.UnshownText("A *reply* to the queue question, before its answer.")
	issue := apitest.CreateInteractionIssue(t, handler, "AVTR", "The answers read's trees", "A spec")
	ask := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", question)
	if replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]string{"ask_id": ask, "body": reply}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies on ask %s: status=%d body=%s", ask, replied.Code, replied.Body.String())
	}
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"selected": []string{"Yes"}, "text": answer}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("alice answers ask %s: status=%d body=%s", ask, answered.Code, answered.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, served)
	if _, err := database.Pool.Exec(context.Background(), `delete from text_trees`); err != nil {
		t.Fatalf("drop the stored trees: %v", err)
	}
	for _, text := range []string{question, answer} {
		if _, held := pmdoc.HeldDisplayTreeUnder(pmdoc.ServedSchema(), pmdoc.TextSum(text), pmdoc.DisplayLatest); held {
			t.Fatalf("UNKNOWN: the process already holds the tree of %q, so the read would ask the table for none", text)
		}
	}
	storedReply := json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"The tree the table holds for the reply."}]}]}`)
	if bytes.Equal(apitest.SameShape(t, storedReply), apitest.SameShape(t, pmdoc.DisplayJSONUnder(pmdoc.ServedSchema(), pmdoc.TextSum(reply), reply, pmdoc.DisplayBody))) {
		t.Fatalf("UNKNOWN: the tree stored for %q is the one a read builds, so serving it shows no store read", reply)
	}
	if err := texttrees.New(database.Pool).StoreModeTrees(context.Background(), []texttrees.ModeTree{
		{Key: texttrees.Key{Sum: pmdoc.TextSum(reply), Mode: pmdoc.DisplayBody}, Schema: pmdoc.ServedSchema(), Tree: storedReply},
	}); err != nil {
		t.Fatalf("store the reply's tree: %v", err)
	}
	if held, stored := apitest.TableTreeIn(t, database, pmdoc.DisplayBody, reply); !stored || !bytes.Equal(apitest.SameShape(t, held), apitest.SameShape(t, storedReply)) {
		t.Fatalf("UNKNOWN: the table holds %s for the reply %q, not the tree this test stored", held, reply)
	}
	if _, held := pmdoc.HeldDisplayTreeUnder(pmdoc.ServedSchema(), pmdoc.TextSum(reply), pmdoc.DisplayBody); held {
		t.Fatalf("UNKNOWN: the process already holds the body tree of %q, so the read would ask the table for none", reply)
	}
	testserver.AwaitQuietDatabase(t, database, false)
	start := trace.Count()
	response := countedTreesRead(t, handler, "/api/v2/me/answers")
	routes := api.ServerRoutesForTest(served)
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return core.ApiRouteV2BoundForTest(route) && route.Method == http.MethodGet && route.Pattern == "/api/v2/me/answers"
	})
	if at < 0 {
		t.Fatal("the server mounts no GET /api/v2/me/answers")
	}
	testserver.NewTourContract(t).Hold(t, routes[at], response)
	var counted []string
	for _, statement := range trace.Since(start) {
		if statement.Marked {
			counted = append(counted, statement.Sql)
		}
	}
	lines := strings.Join(apitest.RoundTripLines(counted), "\n")
	begin := slices.IndexFunc(counted, func(statement string) bool { return strings.HasPrefix(statement, "begin") })
	commit := max(begin, 0) + slices.Index(counted[max(begin, 0):], "commit")
	if begin < 0 || commit < begin {
		t.Fatalf("the read of /api/v2's answers sent no begin followed by a commit:\n%s", lines)
	}
	for _, read := range []struct{ what, fragment string }{{"page read", "from person_answers"}, {"marks read", "from agreements where ask_id is not null) g"}} {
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
	testserver.AwaitBackgroundWrites(t, served)
	for _, text := range []string{question, answer} {
		if _, stored := apitest.TableTreeIn(t, database, pmdoc.DisplayLatest, text); !stored {
			t.Errorf("the read of /api/v2's answers built the tree of %q and stored none", text)
		}
	}
	apitest.RequireAnsweredTree(t, response, "items.0.question_tree", question)
	apitest.RequireAnsweredTree(t, response, "items.0.answer.text_tree", answer)
	apitest.RequireAnsweredTree(t, response, "items.1.question_tree", question)
	if got, held := apitest.ValueAt(t, response, "items.1.reply.body_tree"); !held || !bytes.Equal(got, apitest.SameShape(t, storedReply)) {
		t.Errorf("the reply carries body_tree %s, want the tree the table holds for it, %s:\n\t%s", got, storedReply, response.Body.String())
	}
}

// The read-only transaction must refuse a write even though a read-write snapshot would also hide
// a mark committed between the page and marks reads. The transaction is read-only, and its
// Snapshot refuses the write before it sends it (store.SnapshotError of the class Write).
func TestTheAnswersReadOnAPIV2SnapshotRefusesAWrite(t *testing.T) {
	t.Parallel()
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	var readOnly string
	err := api.ServerMyAnswersSnapshotForTest(testserver.DirectServer(deps), ctx, func(tx store.Tx) error {
		if err := tx.QueryRow(ctx, `select current_setting('transaction_read_only')`).Scan(&readOnly); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update agreements set login = login where false`)
		return err
	})
	if readOnly != "on" {
		t.Errorf("the answers read's transaction has transaction_read_only %q, want on", readOnly)
	}
	var refused *store.SnapshotError
	if !errors.As(err, &refused) || refused.Class != store.Write {
		t.Errorf("a write in the answers read's transaction answered %v, want the Snapshot's refusal of a statement of the class Write", err)
	}
}

// Compare the mounted route's opening statement with the method whose write refusal is tested above.
func TestTheAnswersReadOnAPIV2UsesTheAskReadSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &testserver.RoundTrips{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)},
		Identity: apitest.HeaderIdentity(database),
	})
	countedTreesRead(t, handler, "/api/v2/me/answers")
	read := counter.Take()
	ctx := context.WithValue(context.Background(), apitest.CountedRead{}, true)
	if err := api.ServerMyAnswersSnapshotForTest(served, ctx, func(store.Tx) error { return nil }); err != nil {
		t.Fatalf("run the ask read's snapshot: %v", err)
	}
	method := counter.Take()
	if len(method) == 0 || !strings.HasPrefix(method[0], "begin") {
		t.Fatalf("the trace saw %q from the ask read's snapshot, want its begin", method)
	}
	begin := slices.IndexFunc(read, func(statement string) bool { return strings.HasPrefix(statement, "begin") })
	if begin < 0 {
		t.Fatalf("the read of /api/v2's answers sent no begin:\n%s", strings.Join(apitest.RoundTripLines(read), "\n"))
	}
	if read[begin] != method[0] {
		t.Errorf("the read of /api/v2's answers opened its snapshot with %q, want the ask read's %q", read[begin], method[0])
	}
}

func TestAReadInsideAReadOnlyTransactionStoresNoTree(t *testing.T) {
	t.Parallel()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	served := testserver.DirectServer(deps)
	const body = "A body shaped inside a **read-only** transaction."

	held := poolguard.WithTransactionTracking(context.Background())
	tx, err := database.Pool.BeginTx(held, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("open the read-only transaction: %v", err)
	}
	reader := api.ServerReadDisplayTreesForTest(served, held, true)
	read := displaymodel.ShapedComment{Comment: model.Comment{Body: body}}
	texttrees.ShapeComment(&read, reader)
	reader.Resolve()
	if read.BodyTree == nil {
		t.Errorf("the shaping inside the read-only transaction answered no tree of %q", body)
	}
	if _, stored := storedBodyTreeOf(t, database, body); stored {
		t.Errorf("the read inside the read-only transaction stored a tree of %q", body)
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatalf("roll the read-only transaction back: %v", err)
	}

	api.ServerStoreBodyDisplayTreesForTest(served, context.Background(), "the same texts outside it", body)
	api.ServerDetachedForTest(served).Wait()
	if _, stored := storedBodyTreeOf(t, database, body); !stored {
		t.Errorf("the same store outside the transaction stored no tree of %q", body)
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it counts pmdoc.DisplayTreeBuilds, the whole process's count of display trees built, across its reads, and a parallel test's read moves that count too.
func TestABroadcastReadTakesItsStoredTreeAndStoresAMiss(t *testing.T) {
	storedBody := apitest.UnshownText("The **deploy** is held: send status, please.")
	unstoredBody := apitest.UnshownText("The *rollback* is rehearsed: carry on, all of you.")
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	send := func(body string) string {
		t.Helper()
		sent := apitest.PostBroadcast(t, handler, map[string]any{
			"body": body, "delivery": "steer", "session_ids": []string{"planner", "tester"},
		}, "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("send the broadcast %q: status=%d body=%s", body, sent.Code, sent.Body.String())
		}
		created := apitest.DecodeBody[apitest.BroadcastResponse](t, sent)
		testserver.AwaitBroadcastDeliveries(t, handler, created.ID)
		return created.ID
	}
	stored, unstored := send(storedBody), send(unstoredBody)
	if _, held := storedBodyTreeOf(t, database, storedBody); !held {
		t.Fatalf("the send stored no display tree of %q, so the read has nothing to copy", storedBody)
	}

	builds := pmdoc.DisplayTreeBuilds()
	response := apitest.TreesRequest(t, handler, "/api/v2/broadcasts/"+stored, true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 0 {
		t.Errorf("the broadcast read made %d display trees with its body's tree stored, want none", built)
	}
	apitest.RequireAnsweredTree(t, response, "body_tree", storedBody)

	if _, err := database.Pool.Exec(context.Background(), `delete from text_trees`); err != nil {
		t.Fatalf("drop the stored trees: %v", err)
	}
	builds = pmdoc.DisplayTreeBuilds()
	answered := apitest.TreesRequest(t, handler, "/api/v2/broadcasts/"+unstored, true)
	if built := pmdoc.DisplayTreeBuilds() - builds; built != 1 {
		t.Errorf("the broadcast read made %d display trees for one unstored body, want 1", built)
	}
	testserver.AwaitBackgroundWrites(t, served)
	if _, held := storedBodyTreeOf(t, database, unstoredBody); !held {
		t.Fatalf("the read answered %q and stored no tree of it", unstoredBody)
	}
	apitest.RequireAnsweredTree(t, answered, "body_tree", unstoredBody)
	apitest.RequireAnsweredTree(t, answered, "recipients.0.message.body_tree", unstoredBody)
}

// If this test fails because it is brittle, delete it.
func TestAVersionsDisplayTreeIsStoredOnItsFirstRead(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "VRTR", "A version's own tree", apitest.UnshownText("# Head\n\nIts *own* text."))
	target := "/api/v2/artifacts/" + issue.PrimaryArtifactID + "/versions/1"

	first := apitest.TreesRequest(t, handler, target, true)
	version := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, first)
	if version.Markdown == "" {
		t.Fatalf("the version read answered no markdown:\n\t%s", first.Body.String())
	}
	testserver.AwaitBackgroundWrites(t, served)
	stored, held := testserver.StoredTreeIn(t, database, pmdoc.DisplayVersion, version.Markdown)
	if !held {
		t.Fatalf("the first read of the version stored no tree of %q", version.Markdown)
	}
	if want := apitest.SameShape(t, pmdoc.DisplayJSONWithout(version.Markdown, pmdoc.DisplayVersion, nil)); !bytes.Equal(apitest.SameShape(t, stored), want) {
		t.Errorf("the stored version tree is\n\t%s\nwant the version mode's reading\n\t%s", stored, want)
	}
}

func TestACutAReadAnswersCarriesItsTreeAndStoresNone(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CUTS", "A cut stores no tree", "A spec")
	question := strings.Repeat("Should the *cut* be stored? ", 12)
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	askRef := "dispatch://" + issue.Key + "/ask/" + apitest.DecodeBody[model.Ask](t, asked).ID
	cited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "Decided in " + askRef}, "alice")
	if cited.Code != http.StatusCreated {
		t.Fatalf("create the message: status=%d body=%s", cited.Code, cited.Body.String())
	}
	messageRef := "dispatch://" + issue.Key + "/message/" + apitest.DecodeBody[model.Message](t, cited).ID
	root := strings.Repeat("A **long** first line of the thread. ", 6)
	rooted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": root}, "alice")
	if rooted.Code != http.StatusCreated {
		t.Fatalf("create the thread's root: status=%d body=%s", rooted.Code, rooted.Body.String())
	}
	apitest.SessionComment(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A reply, so alice's Inbox has the thread.", "reply_to": apitest.DecodeBody[model.Comment](t, rooted).ID,
	})
	ledger := strings.Repeat("The **ledger** is one table, and each page reads it. ", 12)
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "ledgers.md", ":::callout{#ledger kind=\"note\" title=\"\"}\n"+ledger+"\n:::\n")
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "choices.md",
		":::decision{#one shaped=\"dispatch://"+issue.Key+"/artifact/ledgers-md#b-ledger\"}\nKeep one ledger.\n:::\n")
	testserver.AwaitSettledDocuments(t, database)
	testserver.AwaitBackgroundWrites(t, served)
	rowsOf := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from text_trees`).Scan(&count); err != nil {
			t.Fatalf("count the stored trees: %v", err)
		}
		return count
	}
	before := rowsOf()

	references := apitest.TreesRequest(t, handler, "/api/v1/references?from="+url.QueryEscape(messageRef), true)
	replies := apitest.TreesRequest(t, handler, "/api/v1/me/replies", true)
	testserver.AwaitBackgroundWrites(t, served)
	if after := rowsOf(); after != before {
		t.Errorf("the two reads left %d text_trees rows, want the %d before them", after, before)
	}
	decisions := apitest.TreesRequest(t, handler, "/api/v2/issues/"+issue.Key+"/decisions", true)
	testserver.AwaitBackgroundWrites(t, served)
	for _, read := range []struct {
		name, textPath, treePath, whole string
		response                        *httptest.ResponseRecorder
	}{
		{"a backlink's excerpt", "edges.0.excerpt.text", "edges.0.excerpt.text_tree", question, references},
		{"an Inbox row's subject", "rows.0.subject", "rows.0.subject_tree", strings.TrimSpace(root), replies},
		{"the target of a decision's link", "items.0.links.0.to.text", "items.0.links.0.to.text_tree", strings.TrimSpace(ledger), decisions},
	} {
		raw, held := apitest.ValueAt(t, read.response, read.textPath)
		var text string
		if !held || json.Unmarshal(raw, &text) != nil || text == "" || text == read.whole {
			t.Fatalf("%s is %s, want a cut of a longer text:\n\t%s", read.name, raw, read.response.Body.String())
		}
		if _, stored := testserver.StoredTreeOf(t, database, text); stored {
			t.Errorf("%s %q has a text_trees row; a cut is read where it stands", read.name, text)
		}
		apitest.RequireAnsweredTree(t, read.response, read.treePath, text)
	}
}
