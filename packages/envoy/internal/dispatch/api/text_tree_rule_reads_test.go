package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openBeforeTreeRule clones a database migrated through the last migration before the rule.
func openBeforeTreeRule(t *testing.T) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, "before the text tree rule (20261201075933)", func(databaseURL string) error {
		ctx := t.Context()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, 20261201075933)
	})
}

// seedBeforeTreeRule stores what the old fill and the text writers kept at two parser versions,
// including trees for every document version and body-mode trees for posts.
func seedBeforeTreeRule(t *testing.T, database *store.Store) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with ask_content as (
			select question, options, answer, resolution from asks
			union all
			select payload->'previous'->>'question', payload->'previous'->'options', null, null
			from events where type = 'ask.edited'
		)
		select 'comment' as kind, body as text from comments
		union select 'message', body from messages
		union select 'broadcast', body from broadcasts
		union select 'comment', body from post_body_history
		union select 'version', markdown from artifact_versions
		union select 'review', reason from artifact_reviews
		union select 'result', observed from check_results
		union select 'component', prose from components
		union select 'ask', question from ask_content
		union select 'ask', option->>'label' from ask_content, jsonb_array_elements(nullif(options, 'null')) as option
		union select 'ask', option->>'description' from ask_content, jsonb_array_elements(nullif(options, 'null')) as option
		union select 'ask', answer->>'text' from ask_content
		union select 'ask', resolution->>'reason' from ask_content`)
	if err != nil {
		t.Fatalf("list the texts stored before the rule: %v", err)
	}
	type storedText struct {
		Kind string
		Text *string
	}
	texts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedText])
	if err != nil {
		t.Fatalf("read the texts stored before the rule: %v", err)
	}
	version := pmdoc.DisplayTreeVersionNow()
	for _, row := range texts {
		if row.Text == nil || *row.Text == "" {
			continue
		}
		mode := texttrees.ModeOfKind(row.Kind)
		sum := pmdoc.TextSum(*row.Text)
		tree := pmdoc.DisplayTreeToStore(*row.Text, mode)
		if len(tree) == 0 {
			t.Fatalf("no display tree of %q", *row.Text)
		}
		seedExec(t, database, "the display tree at both parser versions", `insert into text_trees (sum, mode, version, tree)
			values ($1, $2, $3, $5), ($1, $2, $4, $5) on conflict do nothing`,
			sum[:], int16(mode), version, version-1, []byte(tree))
	}
	// Some writers also stored their own text, such as priority descriptions and issue
	// components reasons. Keep those legacy rows at both parser versions too.
	seedExec(t, database, "the writers' trees at the previous parser version", `insert into text_trees (sum, mode, version, tree)
		select sum, mode, $1, tree from text_trees where version = $2 and mode in ($3, $4) on conflict do nothing`,
		version-1, version, int16(pmdoc.DisplayLatest), int16(pmdoc.DisplayBody))
}

// applyTreeRule runs the release's migrations and waits for the first fill to complete.
func applyTreeRule(t *testing.T, database *store.Store) {
	t.Helper()
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate to the tree rule: %v", err)
	}
	texttreefill.RunOnce(t.Context(), database.Pool)
	var done bool
	if err := database.Pool.QueryRow(t.Context(), `select done and done_at is not null from text_tree_rebuild where version = $1`,
		pmdoc.DisplayTreeVersionNow()).Scan(&done); err != nil || !done {
		t.Fatalf("the first fill did not finish: done=%t, error=%v", done, err)
	}
}

// treeRuleCaches clears the process tree cache and the server's list answers between reads.
// Each eviction uses its own cache key and reuses the same bytes so it keeps one filler in memory.
func treeRuleCaches() func(*server) {
	filler := coldFeedFiller()
	return func(served *server) {
		coldFeedDisplayCache(filler, -int(unshownTexts.Add(1)))
		coldFeedAnswers(served)
	}
}

func TestEveryGETRowAnswersTheSameAfterTheTreeRule(t *testing.T) {
	// Not parallel: the process's display cache is shared by tests that count its misses.
	t.Setenv(driveRowsVariable, "")
	world := newDriveWorldOn(t, openBeforeTreeRule(t))
	world.as(t, "alice", http.MethodPatch, "/api/v1/issues/"+world.values["issue"], map[string]any{
		"components": map[string]string{"mode": "none", "reason": "This work changes the *process*, not the code."},
	}, http.StatusOK)
	reviewDocument(t, world.rig.handler, world.values["notes"], drivePerson, "approved", "The notes explain the *reason*.")
	// An incoming mention gives the graph an excerpt; an outgoing document link gives the
	// issue's references list a name. The closure omits links to the issue's own content.
	createThreadComment(t, world.rig.handler, world.values["issue"], map[string]any{
		"body": "See dispatch://" + world.values["issue"] + " and dispatch://" + driveProject + "/artifact/" + world.values["guideSlug"] + ".",
	}, "alice")

	reads, readDrives := drivenRows(t, readWritesNothing)
	writes, writeDrives := drivenRows(t, readWritesState)
	writer := world.brokerSend("the writing token", world.writer)
	reader := world.brokerSend("the read-only token", world.readOnly)
	orderedWrites := sendOrder(t, writes, writeDrives)
	wait := func(phase string) {
		t.Helper()
		if err := world.waitReadWork(testwait.Context(t)); err != nil {
			t.Fatalf("%s: wait for drive reads: %v", phase, err)
		}
	}
	send := func(t *testing.T, name string, drive rowDrive, sender driveSend) *httptest.ResponseRecorder {
		t.Helper()
		target := world.fill(t, drive.target)
		if !sendsItsRow(strings.TrimPrefix(name, "GET "), target) {
			t.Fatalf("GET %s does not reach %s", target, name)
		}
		answer := world.rig.serve(sender.request(t, target))
		want := drive.status
		if want == 0 {
			want = http.StatusOK
		}
		if answer.Code != want {
			t.Fatalf("GET %s answered %d, want %d: %s", target, answer.Code, want, cutBody(answer.Body.String()))
		}
		return answer
	}
	const ambiguousPrefix = "c0000002"
	for nth := 1; nth <= 2; nth++ {
		seedExec(t, world.raw, "a comment with the ambiguous prefix", `
			insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
		`, chosenID(ambiguousPrefix, nth), world.values["issue"], idPrefixAuthor, fmt.Sprintf("Candidate %d's **first line**.\n\nIts second paragraph.", nth))
	}
	const commentRoute = "GET /api/v1/comments/{id}"
	ambiguous := rowDrive{target: "/api/v1/comments/" + ambiguousPrefix, status: http.StatusConflict}
	wait("after seeding")
	awaitSafeHorizon(t, world.rig.served)
	seedBeforeTreeRule(t, world.raw)
	cold := treeRuleCaches()
	cold(world.rig.served)
	before := make(map[string]*httptest.ResponseRecorder, len(reads)+len(writes))
	for _, name := range orderedWrites {
		before[name] = send(t, name, writeDrives[name], writer)
	}
	for _, name := range reads {
		before[name] = send(t, name, readDrives[name], reader)
	}
	for route, field := range map[string]string{
		"GET /api/v1/issues/{key}/references": `"name_tree":{`,
		"GET /api/v2/issues/{key}/references": `"name_tree":{`,
		"GET /api/v1/references":              `"text_tree":{`,
		"GET /api/v2/references":              `"text_tree":{`,
	} {
		if !strings.Contains(before[route].Body.String(), field) {
			t.Errorf("%s returned no %s in the seeded references", route, field)
		}
	}
	ambiguousBefore := send(t, commentRoute, ambiguous, reader)
	listed := decodeBody[ambiguousIDAnswer](t, ambiguousBefore)
	if len(listed.Candidates) != 2 {
		t.Fatalf("the ambiguous comment prefix gave %d candidates, want two", len(listed.Candidates))
	}
	for _, candidate := range listed.Candidates {
		requireFirstLineTree(t, candidate)
	}
	wait("before the rule")
	applyTreeRule(t, world.raw)
	cold(world.rig.served)
	compare := func(name string, drive rowDrive, sender driveSend) {
		// The write drives check a single answer, so they do not list the delivery timestamp
		// each request stamps when it computes its measures.
		switch name {
		case "GET /api/v1/delivery/timeline", "GET /api/v2/delivery/timeline":
			drive.volatile = append(drive.volatile, volatileMember{"measures.computed_at", readTime})
		case "GET /api/v1/delivery/measures", "GET /api/v2/delivery/measures",
			"GET /api/v1/delivery/pipeline", "GET /api/v2/delivery/pipeline":
			drive.volatile = append(drive.volatile, volatileMember{"computed_at", readTime})
		}
		t.Run(name, func(t *testing.T) {
			after := send(t, name, drive, sender)
			if difference := answerDifference(before[name], after, drive.volatile, nil); difference != "" {
				t.Errorf("before versus after the rule: %s", difference)
			}
		})
	}
	for _, name := range orderedWrites {
		compare(name, writeDrives[name], writer)
	}
	for _, name := range reads {
		compare(name, readDrives[name], reader)
	}
	t.Run("ambiguous comment prefix", func(t *testing.T) {
		after := send(t, commentRoute, ambiguous, reader)
		if difference := answerDifference(ambiguousBefore, after, nil, nil); difference != "" {
			t.Error(difference)
		}
	})
	wait("after the rule")
}

// treeRuleRead identifies one text and the raw tree a client receives for it.
// Paths are dotted except a final tree key after |, which is literal (an event's trees map).
// Event selects an event by type from an issue's event log before looking up the paths.
type treeRuleRead struct {
	name, target, textPath, treePath string
	mode                             pmdoc.DisplayMode
	asks                             bool
	unsettled                        bool
	event                            string
	text                             string // The input text when the route leaves it out, or the expected text if textPath is set.
	footnotes                        []string
}

type treeRuleAnswer struct {
	text string
	tree json.RawMessage
}

// treeRuleJSONAt reads a value without re-encoding the JSON the server answered.
func treeRuleJSONAt(raw json.RawMessage, path string) json.RawMessage {
	nested, key, literal := strings.Cut(path, "|")
	for _, step := range strings.Split(nested, ".") {
		if index, err := strconv.Atoi(step); err == nil {
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) != nil || index < 0 || index >= len(list) {
				return nil
			}
			raw = list[index]
		} else {
			var object map[string]json.RawMessage
			if json.Unmarshal(raw, &object) != nil {
				return nil
			}
			raw = object[step]
		}
	}
	if literal {
		var object map[string]json.RawMessage
		if json.Unmarshal(raw, &object) != nil {
			return nil
		}
		return object[key]
	}
	return raw
}

// read gets this text and its tree through the HTTP route, with the headers the client sends.
func (row treeRuleRead) read(t *testing.T, handler http.Handler) treeRuleAnswer {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, row.target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(displayTreesHeader, "1")
	if row.asks {
		request.Header.Set(contracts.DispatchAsksHeader, "1")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("%s: GET %s answered %d: %s", row.name, row.target, response.Code, cutBody(response.Body.String()))
	}
	raw := json.RawMessage(response.Body.Bytes())
	if row.event != "" {
		raw = nil
		for _, event := range decodeBody[[]json.RawMessage](t, response) {
			if string(treeRuleJSONAt(event, "type")) == strconv.Quote(row.event) {
				raw = event
				break
			}
		}
		if raw == nil {
			t.Fatalf("%s: GET %s returned no %s event", row.name, row.target, row.event)
		}
	}
	text := row.text
	if row.textPath != "" {
		if member := treeRuleJSONAt(raw, row.textPath); json.Unmarshal(member, &text) != nil || text == "" {
			t.Fatalf("%s: GET %s returned no text at %s: %s", row.name, row.target, row.textPath, cutBody(string(raw)))
		}
	}
	if row.textPath != "" && row.text != "" && text != row.text {
		t.Fatalf("%s: GET %s returned %q, want %q", row.name, row.target, text, row.text)
	}
	if row.asks && (string(treeRuleJSONAt(raw, "asks.0.state")) != `"answered"` || strings.Contains(text, `state="answered"`)) {
		t.Fatalf("%s: want an answered ask beside the markdown, not in its attributes: %s", row.name, cutBody(string(raw)))
	}
	if row.unsettled && string(treeRuleJSONAt(raw, "unsettled")) != "true" {
		t.Fatalf("%s: versioned unexpectedly: %s", row.name, cutBody(string(raw)))
	}
	tree := treeRuleJSONAt(raw, row.treePath)
	if len(tree) == 0 || bytes.Equal(tree, []byte("null")) {
		t.Fatalf("%s: GET %s returned no tree of %q at %s: %s", row.name, row.target, text, row.treePath, cutBody(string(raw)))
	}
	return treeRuleAnswer{text, tree}
}

// treeRuleBaseline reads every row and joins the detached stores before the database is migrated.
func treeRuleBaseline(t *testing.T, fixture treeRuleFixture) []treeRuleAnswer {
	t.Helper()
	before := make([]treeRuleAnswer, len(fixture.reads))
	ok := t.Run("before the rule", func(t *testing.T) {
		for i, row := range fixture.reads {
			t.Run(row.name, func(t *testing.T) { before[i] = row.read(t, fixture.handler) })
		}
	})
	awaitBackgroundWrites(t, fixture.served)
	if !ok {
		t.FailNow()
	}
	return before
}

// compareTreeRuleReads holds each raw display tree to the bytes the before-rule route answered.
func compareTreeRuleReads(t *testing.T, fixture treeRuleFixture, before []treeRuleAnswer, tableOnly bool) {
	t.Helper()
	for i, row := range fixture.reads {
		t.Run(row.name, func(t *testing.T) {
			want := before[i]
			var got json.RawMessage
			if tableOnly {
				text := pmdoc.WithStandInDefinitions(want.text, row.footnotes)
				var held bool
				got, held = storedTreeIn(t, fixture.database, row.mode, text)
				if !held {
					t.Fatalf("text_trees has no tree of %q in display mode %d", want.text, row.mode)
				}
				if len(row.footnotes) > 0 {
					if got, held = withoutStandInDefinitions(got, len(row.footnotes)); !held {
						t.Fatalf("the stored tree of %q has no stand-in definitions to remove", want.text)
					}
				}
			} else {
				got = row.read(t, fixture.handler).tree
			}
			if !bytes.Equal(got, want.tree) {
				t.Errorf("tree of %q after the rule:\n%s\nbefore the rule:\n%s", want.text, got, want.tree)
			}
		})
	}
	awaitBackgroundWrites(t, fixture.served)
}

func TestEveryKindOfStoredTextReadsTheSameTreeAfterTheRule(t *testing.T) {
	// Not parallel: the process's display cache is shared by tests that count its misses.
	fixture := newTreeRuleFixture(t)
	cold := treeRuleCaches()
	cold(fixture.served)
	before := treeRuleBaseline(t, fixture)
	applyTreeRule(t, fixture.database)
	cold(fixture.served)
	compareTreeRuleReads(t, fixture, before, os.Getenv("TEXT_TREES_READS_TABLE_ONLY") == "1")
}

// treeRuleFixture is one small database and the reads of its texts in the modes clients use.
type treeRuleFixture struct {
	database                  *store.Store
	handler                   http.Handler
	served                    *server
	reads                     []treeRuleRead
	cutDocument, keptDocument string
	agedComment               string
}

func newTreeRuleFixture(t *testing.T) treeRuleFixture {
	t.Helper()
	database := openBeforeTreeRule(t)
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos: map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: map[string]string{
			"core.md": "---\ntitle: Core\n---\nThe **core** component.\n",
		}}},
	}
	options := architectureAppOptions(t, fake)
	options.store, options.settle, options.documentSocket, options.envoyURL = database, time.Hour, true, newAsOfListener(t)
	handler, _, deps, served := newRegisteredTestServer(t, options)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	syncComponentTree(t, handler, "legion/arch")
	write := func(method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, method, path, body, "alice")
		if response.Code != status {
			t.Fatalf("%s %s answered %d, want %d: %s", method, path, response.Code, status, response.Body.String())
		}
		return response
	}

	const requirementText = "The read serves the stored **requirement**.\n"
	const requirement = ":::requirement{#r1}\n" + requirementText + ":::\n"
	issue := decodeBody[model.Issue](t, write(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Process work", "spec": requirement, "force": true,
		"components": map[string]any{"mode": "none", "reason": "This is a review of the *process*."},
	}, http.StatusCreated))
	issuePath := "/api/v1/issues/" + issue.Key
	const decision = "## Keep the tree\n\nWe keep the tree[^1].\n"
	uploadDocument(t, handler, issuePath, "decisions.md", decision+"\n# Notes\n\n[^1]: The reader needs it.\n")
	const checkText = "The read serves the **check**.\n"
	const check = ":::check{#k1 surface=\"cli\" run=\"go test\"}\n" + checkText + ":::\n"
	uploadDocument(t, handler, issuePath, "verification.md", check)
	result := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, map[string]any{
		"surface": "cli", "observed": "The read returned **all** its words.",
	}))
	if result.Code != http.StatusCreated {
		t.Fatalf("record the fixture result: %d %s", result.Code, result.Body.String())
	}

	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The *first* comment.\n\nA block to quote."}, "alice")
	reply := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Quoting one block.", "reply_to": comment.ID, "reply_to_block": "b2",
	}, "bob")
	corrected := createThreadComment(t, handler, issue.Key, map[string]any{"body": "A correction to make."}, "alice")
	write(http.MethodPatch, "/api/v1/comments/"+corrected.ID, map[string]string{"body": "The **corrected** comment."}, http.StatusOK)
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The *message* body."}, "alice")
	broadcast := postBroadcast(t, handler, map[string]any{
		"body": "The *broadcast* body.", "delivery": "btw", "session_ids": []string{asOfListenerSession},
	}, "alice")
	if broadcast.Code != http.StatusCreated {
		t.Fatalf("send the broadcast: %d %s", broadcast.Code, broadcast.Body.String())
	}

	ask := createEditableAsk(t, handler, issue.Key)
	askPath := "/api/v1/asks/" + ask.ID
	edited := sessionRequest(t, handler, http.MethodPatch, askPath, map[string]any{
		"actor": sessionActor(), "question": "Which **quartz** transport?",
		"options": []map[string]string{{"label": "REST", "description": "Use the *HTTP* route."}, {"label": "Other"}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the fixture ask: %d %s", edited.Code, edited.Body.String())
	}
	write(http.MethodPost, askPath+"/answer", map[string]any{
		"selected": []string{"REST"}, "text": "Use the **first** option.",
		"expected_edited_at": decodeBody[model.Ask](t, edited).EditedAt,
	}, http.StatusOK)
	resolved := createIssueAsk(t, handler, issue.Key, "Shall we keep the draft?")
	write(http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]string{
		"kind": "resolved", "reason": "The draft is *obsolete*.",
	}, http.StatusOK)

	// Keep the old version at a cut, then make the latest kept version distinct from it.
	const cutDocument = "# Notes\n\nThe **past** version of the document.\n"
	const keptDocument = "# Notes\n\nThe **latest** kept version of the document.\n"
	notes := uploadDocument(t, handler, issuePath, "notes.md", cutDocument).Artifact
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	uploadDocument(t, handler, issuePath, "notes.md", keptDocument)
	openApprovalAsk(t, handler, notes.ID)
	reviewDocument(t, handler, notes.ID, "alice", "approved", "The **review** approves these notes.")
	createTestPriority(t, handler, map[string]any{
		"id": "read-trees", "title": "Read trees", "description": "Read the *same* display tree.",
	}, "alice")

	// Attach the indexed ask as in the text-route fixture. The document service's long
	// settlement delay is reserved for the browser edit below, not for seeding this ask.
	answeredDoc := createInteractionIssue(t, handler, "TEST", "Document with an answered ask", "Context.\n")
	author := model.Actor{Kind: "session", ID: asOfListenerSession}
	if _, err := replaceDocumentText(database, deps.Docs, answeredDoc.PrimaryArtifactID, transportAsk, author); err != nil {
		t.Fatalf("write the document's ask block: %v", err)
	}
	createdAsk := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+answeredDoc.Key+"/asks", map[string]any{
		"actor": author, "question": "Which transport?",
		"options": []map[string]string{{"label": "REST", "description": "Matches the platform"}, {"label": "gRPC", "description": "Adds streaming"}},
	})
	if createdAsk.Code != http.StatusCreated {
		t.Fatalf("create the document's indexed ask: %d %s", createdAsk.Code, createdAsk.Body.String())
	}
	blockAsk := idOf(t, "document ask", createdAsk)
	seedExec(t, database, "the document ask's attachment to its block", `update asks set block_id = 'decision', block_artifact_id = $2 where id = $1`,
		blockAsk, answeredDoc.PrimaryArtifactID)
	write(http.MethodPost, "/api/v1/asks/"+blockAsk+"/answer", map[string]any{
		"selected": []string{"REST"}, "text": "Use REST.",
	}, http.StatusOK)
	createThreadComment(t, handler, issue.Key, map[string]any{"body": "My *reply* to the ask.", "ask_id": ask.ID}, "alice")

	// Wait for the browser edit to be durable but keep its peer connected so the last-peer
	// settlement cannot turn it into a version. A restored server reads these durable updates.
	live := uploadDocument(t, handler, issuePath, "live.md", "# Live\n\nAn editor keeps this document open.\n").Artifact
	peer := connectBrowserPeer(t, deps.Docs.(*docs.Service), live.ID)
	t.Cleanup(peer.close)
	const liveWords = "The edit has not settled into a version."
	var updateHead int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, live.ID).Scan(&updateHead); err != nil {
		t.Fatalf("read the live document's update head: %v", err)
	}
	peer.appendParagraph(t, liveWords)
	waitForLiveText(t, deps.Docs.(*docs.Service), live.ID, liveWords)
	testwait.Eventually(t, "the browser edit to reach doc_updates", func() bool {
		var persisted bool
		if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from doc_updates where artifact_id = $1 and version > $2)`, live.ID, updateHead).Scan(&persisted); err != nil {
			t.Fatalf("read the browser's durable update: %v", err)
		}
		return persisted
	})
	fillCoverageCounts(t, database)
	awaitBackgroundWrites(t, served)
	seedBeforeTreeRule(t, database)

	artifact := "/api/v1/artifacts/" + notes.ID
	v2Artifact := "/api/v2/artifacts/" + notes.ID + "?include=text"
	answeredText := "/api/v1/artifacts/" + answeredDoc.PrimaryArtifactID + "/text"
	blockRef := "dispatch://" + issue.Key + "/spec#b-r1"
	graph := "/api/v1/references?" + url.Values{"to": {blockRef + "@v1"}}.Encode()
	results := issuePath + "/results"
	return treeRuleFixture{
		database: database, handler: handler, served: served, cutDocument: cutDocument, keptDocument: keptDocument, agedComment: comment.Body,
		reads: []treeRuleRead{
			{name: "past document version", target: artifact + "/versions/1", textPath: "markdown", treePath: "markdown_tree", text: cutDocument, mode: pmdoc.DisplayVersion},
			{name: "comment body", target: "/api/v1/comments/" + comment.ID, textPath: "comment.body", treePath: "comment.body_tree", mode: pmdoc.DisplayBody},
			{name: "edited comment body", target: "/api/v1/comments/" + corrected.ID, textPath: "comment.body", treePath: "comment.body_tree", mode: pmdoc.DisplayBody},
			{name: "reply block excerpt", target: "/api/v1/comments/" + reply.ID, textPath: "comment.reply_block.text", treePath: "comment.reply_block.text_tree", mode: pmdoc.DisplayBody},
			{name: "message body", target: "/api/v1/messages/" + message.ID, textPath: "message.body", treePath: "message.body_tree", mode: pmdoc.DisplayBody},
			{name: "broadcast body", target: "/api/v1/broadcasts/" + idOf(t, "broadcast", broadcast), textPath: "body", treePath: "body_tree", mode: pmdoc.DisplayBody},
			{name: "ask question", target: askPath, textPath: "ask.question", treePath: "ask.question_tree"},
			{name: "ask option label", target: askPath, textPath: "ask.options.0.label", treePath: "ask.options.0.label_tree"},
			{name: "ask option description", target: askPath, textPath: "ask.options.0.description", treePath: "ask.options.0.description_tree"},
			{name: "ask answer text", target: askPath, textPath: "ask.answer.text", treePath: "ask.answer.text_tree"},
			{name: "ask answer chosen label", target: askPath, textPath: "ask.answer.selected.0", treePath: "ask.answer.selected_trees.0"},
			{name: "search hit ask answer", target: "/api/v1/search?q=quartz", textPath: "results.0.ask.answer.text", treePath: "results.0.ask.answer.text_tree"},
			{name: "answer history question", target: "/api/v1/me/answers", textPath: "rows.0.question", treePath: "rows.0.question_tree"},
			{name: "answer history reply", target: "/api/v1/me/answers", textPath: "rows.0.reply.body", treePath: "rows.0.reply.body_tree", mode: pmdoc.DisplayBody},
			{name: "answer history text", target: "/api/v1/me/answers?offset=1", textPath: "rows.0.answer.text", treePath: "rows.0.answer.text_tree"},
			{name: "ask thread answer text", target: askPath + "?thread=1", textPath: "answers.0.text", treePath: "answers.0.text_tree"},
			{name: "ask resolution reason", target: "/api/v1/asks/" + resolved, textPath: "ask.resolution.reason", treePath: "ask.resolution.reason_tree"},
			{name: "previous ask question in the event log", target: issuePath + "/events", event: "ask.edited", textPath: "payload.previous.question", treePath: "trees|payload.previous.question"},
			{name: "review reason", target: artifact + "/reviews", textPath: "0.reason", treePath: "0.reason_tree"},
			{name: "approval reason v1", target: artifact, textPath: "approval.reason", treePath: "approval.reason_tree"},
			{name: "approval reason v2", target: v2Artifact, textPath: "approval.reason", treePath: "approval.reason_tree"},
			{name: "result observed text", target: results, textPath: "checks.0.results.0.observed", treePath: "checks.0.results.0.observed_tree"},
			{name: "component prose", target: "/api/v1/projects/CORE/architecture", textPath: "components.0.prose", treePath: "components.0.prose_tree"},
			{name: "issue components reason v1", target: issuePath, textPath: "components.reason", treePath: "components_reason_tree"},
			{name: "issue components reason v2", target: "/api/v2/issues/" + issue.Key, textPath: "components.reason", treePath: "components_reason_tree"},
			{name: "not architectural reason", target: "/api/v1/projects/CORE/architecture", textPath: "not_architectural.0.reason", treePath: "not_architectural.0.reason_tree"},
			{name: "priority description", target: "/api/v1/priorities", textPath: "priorities.0.description", treePath: "priorities.0.description_tree"},
			{name: "coverage requirement block", target: issuePath + "/coverage", text: requirementText, treePath: "requirements.0.text_tree"},
			{name: "decision block with a footnote", target: issuePath + "/decisions", textPath: "decisions.0.text", treePath: "decisions.0.text_tree", footnotes: []string{"1"}},
			{name: "reference target block", target: referenceTargetsOf(blockRef), text: requirementText, treePath: "targets.0.text_tree"},
			{name: "reference graph node", target: graph, textPath: "node.text", treePath: "node.text_tree"},
			{name: "reference graph pin", target: graph, textPath: "node.pin.text", treePath: "node.pin.text_tree"},
			{name: "result check block", target: results, text: checkText, treePath: "checks.0.text_tree"},
			{name: "result check block at a cut", target: withAsOf(t, results, cut), text: checkText, treePath: "checks.0.text_tree"},
			{name: "dashboard document with an answered ask", target: answeredText, textPath: "markdown", treePath: "markdown_tree", asks: true},
			{name: "kept document with an answered ask", target: answeredText, textPath: "markdown", treePath: "markdown_tree"},
			{name: "latest kept version", target: artifact + "/text", textPath: "markdown", treePath: "markdown_tree", text: keptDocument},
			{name: "unsettled document edit", target: "/api/v1/artifacts/" + live.ID + "/text", textPath: "markdown", treePath: "markdown_tree", unsettled: true},
			{name: "document at a cut v1", target: withAsOf(t, artifact+"/text", cut), textPath: "markdown", treePath: "markdown_tree", text: cutDocument},
			// v2AsOf rejects a cut on every v2 document route. Read its include=text row now.
			{name: "latest kept version v2", target: v2Artifact, textPath: "markdown", treePath: "markdown_tree", text: keptDocument},
		},
	}
}
