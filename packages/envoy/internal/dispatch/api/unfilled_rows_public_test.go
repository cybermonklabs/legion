package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// leaveRowsUnfilled leaves the store as the first minute of a release finds a deployment that held rows: the key fill is
// paused, no table is filled, and every stored row lacks the keys that the release adds.
func leaveRowsUnfilled(t *testing.T, database *store.Store) {
	t.Helper()
	setKeyFillPaused(t, database, true)
	added := addedKeyColumns(t, database)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, table := range slices.Sorted(maps.Keys(added)) {
			assignments := make([]string, len(added[table]))
			for index, column := range added[table] {
				assignments[index] = pgx.Identifier{column}.Sanitize() + " = null"
			}
			if _, err := tx.Exec(t.Context(), "update "+pgx.Identifier{"public", table}.Sanitize()+" set "+strings.Join(assignments, ", ")); err != nil {
				return fmt.Errorf("take the keys from %s: %w", table, err)
			}
		}
		_, err := tx.Exec(t.Context(), `delete from key_fills`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func addedKeyColumns(t *testing.T, database *store.Store) map[string][]string {
	t.Helper()
	// The build before the release writes these two itself.
	writtenBefore := map[string]string{"definitions": "project", "embeddings": "project_key"}
	shared := []string{
		"writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin",
		"recipient_project", "recipient_person", "recipient_decided", "previous_project_key", "previous_parties",
	}
	for table := range store.RowSecurityClasses {
		if metadata, err := store.RowSecurityMetadataFor(store.RowSecurityClasses, table); err == nil {
			shared = append(shared, metadata.CopyColumns...)
		}
	}
	added := map[string][]string{}
	for table, class := range store.RowSecurityClasses {
		if !class.Keyed() || class.View || class.PartitionOf != "" ||
			!class.TargetOnly && (class.Unkeyed || class.Surface != "" && !class.Activated) {
			continue
		}
		statesItsOwnKey := len(class.CustomKeyColumns) == 0 && !class.Writer &&
			(len(class.Parents) == 0 || slices.ContainsFunc(class.Parents, func(parent store.RowSecurityParent) bool {
				return strings.HasSuffix(parent.On, "t."+class.KeyColumn())
			}))
		names := slices.Clone(shared)
		for _, column := range store.RowSecurityColumns(store.RowSecurityClasses, table) {
			if column.Name != writtenBefore[table] && (column.Name != class.KeyColumn() || !statesItsOwnKey) {
				names = append(names, column.Name)
			}
		}
		rows, err := database.Pool.Query(t.Context(), `select attname::text from pg_attribute
			where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and not attnotnull
			  and attname = any($2::text[])`, table, names)
		if err != nil {
			t.Fatalf("read the key columns of %s: %v", table, err)
		}
		columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the key columns of %s: %v", table, err)
		}
		if len(columns) > 0 {
			added[table] = columns
		}
	}
	return added
}

func TestAnAgentMarkOverUnfilledMessagesIsAnsweredAndReplayed(t *testing.T) {
	t.Parallel()
	rig := newPublicAgentMarkRig(t)
	body := map[string]any{"pinned": true}
	keyed := rig.send(t, "with-keys", body)
	requireTaken(t, "mark while the messages hold their keys", keyed, http.StatusOK)
	leaveRowsUnfilled(t, rig.database)

	unfilled := rig.send(t, "without-keys", body)
	requireTaken(t, "mark while the messages hold no keys", unfilled, http.StatusOK)
	want, got := agentMarkReplayValue(t, keyed), agentMarkReplayValue(t, unfilled)
	// Each pin sets its own time.
	delete(want, "pinned_at")
	delete(got, "pinned_at")
	if want["unread_replies"] != float64(1) || !maps.Equal(got, want) {
		t.Errorf("the mark without keys answers %v, want the answer with keys, %v, and one unread reply", got, want)
	}
	requireAgentMarkReplay(t, unfilled, rig.send(t, "without-keys", body))
	requireAgentMarkReplay(t, keyed, rig.send(t, "with-keys", body))

	reused := rig.send(t, "without-keys", map[string]any{"pinned": false})
	requireTaken(t, "refuse other content under a used key", reused, http.StatusUnprocessableEntity)
	if code, text := refusalOf(t, reused); code != "KEY_REUSED" || text != fmt.Sprintf(
		"%s %q was already used for PATCH %s with different content; this request was not run: a changed request needs a new key",
		contracts.IdempotencyKeyHeader, "without-keys", agentMarkReplayPath) {
		t.Errorf("the reused key answers %s %q, want KEY_REUSED naming the method and the path", code, text)
	}
}

// The same requests once something can be hidden from the caller.
func TestAnAgentMarkMadeWhileNothingWasHiddenIsWithheldOnceAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newPublicAgentMarkRig(t)
	body := map[string]any{"pinned": true}
	first := rig.send(t, "before-privacy", body)
	requireTaken(t, "mark while nothing is private", first, http.StatusOK)
	requireAgentMarkReplay(t, first, rig.send(t, "before-privacy", body))
	hideAProject(t, rig.database)

	again := rig.send(t, "before-privacy", body)
	requireTaken(t, "repeat the mark once a project is private", again, http.StatusConflict)
	if code, _ := refusalOf(t, again); code != "KEY_COMMITTED" || replayed(again) {
		t.Errorf("the repeat answers %s, want KEY_COMMITTED", again.Body)
	}
	if pins := countRows(t, rig.database, `select count(*) from user_agent_pin where login = $1 and session_id = $2`,
		agentMarkReplayReader, agentMarkReplaySession); pins != 1 {
		t.Errorf("the refused repeat left %d pins, want the one that the mark set", pins)
	}
	reused := rig.send(t, "before-privacy", map[string]any{"pinned": false})
	requireTaken(t, "refuse other content once a project is private", reused, http.StatusUnprocessableEntity)
	if _, text := refusalOf(t, reused); strings.Contains(text, agentMarkReplayPath) {
		t.Errorf("the reused key names the path to a caller who may not see every row: %q", text)
	}
}

func TestAnAgentMarkThatWroteNothingIsCommittedOnlyBesideAPrivateProject(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			t.Parallel()
			rig := newPublicAgentMarkRig(t)
			if private {
				hideAProject(t, rig.database)
			}
			body := map[string]any{"read_replies": []string{rig.reply}}
			requireTaken(t, "read the reply", rig.send(t, "reads", body), http.StatusOK)
			requireTaken(t, "read the same reply again", rig.send(t, "reads-nothing", body), http.StatusOK)
			if !committedAt(t, rig.database, "reads") {
				t.Error("the mark that read the reply is not marked committed")
			}
			if committed := committedAt(t, rig.database, "reads-nothing"); committed != private {
				t.Errorf("the mark that wrote nothing is marked committed: %t, want %t", committed, private)
			}
			if private {
				return
			}
			loseAnswer(t, rig.database, "reads-nothing")
			again := rig.send(t, "reads-nothing", body)
			requireTaken(t, "repeat the mark whose answer was lost", again, http.StatusOK)
			if replayed(again) {
				t.Errorf("the repeat answers a stored answer, want a second run: %s", again.Body)
			}
		})
	}
}

func TestAPinOfABlockThatAnItemNeverHadNamesTheRevision(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			createReferenceAPIProject(t, handler, "CORE")
			issue := createReferenceAPIIssue(t, handler, "CORE")
			comment := createReferenceAPIComment(t, handler, issue.Key, "A remark.")
			ask := createReferenceAPIAsk(t, handler, issue.Key, "Which way does it go?")
			message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message."}, "alice")
			at := " at revision 1"
			if private {
				hideAProject(t, database)
				at = ""
			} else {
				leaveRowsUnfilled(t, database)
			}
			address := func(kind, id string) string { return "dispatch://" + issue.Key + "/" + kind + "/" + id + "#b-zz@v1" }
			read := func(address string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?"+url.Values{"to": {address}}.Encode(), nil, "bob")
			}
			for _, item := range []struct{ kind, id, noun string }{{"comment", comment.ID, "block"}, {"ask", ask.ID, "part"}} {
				answer := read(address(item.kind, item.id))
				requireTaken(t, "read a block that the "+item.kind+" never had", answer, http.StatusNotFound)
				if code, text := refusalOf(t, answer); code != "NOT_FOUND" || text != fmt.Sprintf("no %s %q in %s %s%s", item.noun, "zz", item.kind, item.id, at) {
					t.Errorf("the pin of a block that the %s never had answers %s %q, want NOT_FOUND ending with %q", item.kind, code, text, at)
				}
			}
			// The address of a message's block takes no pin, so it is refused before any row is read.
			expectRefusal(t, "a pin of a message's block", read(address("message", message.ID)), http.StatusBadRequest, "INVALID_REFERENCE",
				"pins a block of a message, which records no revisions")
		})
	}
}

func TestAWriteThatCitesUnfilledItemsStoresTheirProject(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	ask := createReferenceAPIAsk(t, handler, issue.Key, "Which way does it go?")
	runbook := createProjectDocument(t, handler, "CORE", "runbook.md", "How it runs.\n")
	stored := func(opening string) string {
		t.Helper()
		comment := createReferenceAPIComment(t, handler, issue.Key, fmt.Sprintf("%s dispatch://%s/ask/%s, dispatch://%s/spec and dispatch://CORE/artifact/%s.",
			opening, issue.Key, ask.ID, issue.Key, runbook.Slug))
		var changed string
		if err := database.Pool.QueryRow(t.Context(), `select (payload -> 'references_changed')::text from events
			where type = 'comment.created' and payload ->> 'id' = $1`, comment.ID).Scan(&changed); err != nil {
			t.Fatalf("read the stored event of comment %s: %v", comment.ID, err)
		}
		return changed
	}
	keyed := stored("With keys, see")
	if named := strings.Count(keyed, `"project": "CORE"`); named < 3 {
		t.Fatalf("the event stored with keys names CORE %d times, want it for the question and both documents: %s", named, keyed)
	}
	leaveRowsUnfilled(t, database)
	if unfilled := stored("Without keys, see"); unfilled != keyed {
		t.Errorf("the event stored without keys holds %s, want %s", unfilled, keyed)
	}
}

func TestADocumentListsItsMentionsOfWhatDoesNotExist(t *testing.T) {
	t.Parallel()
	absent := uuid.NewString()
	listed := []model.OutgoingReference{
		{Kind: "artifact", ToID: "CORE/missing"}, {Kind: "comment", ToID: absent}, {Kind: "issue", ToID: "CORE-99"},
	}
	references := func(t *testing.T, handler http.Handler, document, login string) (v1, v2 []model.OutgoingReference) {
		t.Helper()
		first := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document+"/references", nil, login)
		requireTaken(t, "read the document's references as "+login, first, http.StatusOK)
		second := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+document+"/references?direction=out", nil, login)
		requireTaken(t, "read the document's outgoing references as "+login, second, http.StatusOK)
		for _, item := range decodeBody[page[artifactReferenceV2]](t, second).Items {
			v2 = append(v2, model.OutgoingReference{Kind: item.Kind, ToID: item.ToID})
		}
		return decodeBody[model.ArtifactReferences](t, first).Outgoing, v2
	}
	requireReferences := func(t *testing.T, handler http.Handler, document, login string, want []model.OutgoingReference) {
		t.Helper()
		v1, v2 := references(t, handler, document, login)
		if !slices.Equal(v1, want) || !slices.Equal(v2, want) {
			t.Errorf("%s reads %+v on v1 and %+v on v2, want %+v of both", login, v1, v2, want)
		}
	}
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			createReferenceAPIProject(t, handler, "CORE")
			issue := createReferenceAPIIssue(t, handler, "CORE")
			document := createProjectDocument(t, handler, "CORE", "links.md", fmt.Sprintf(
				"See dispatch://CORE-99, dispatch://CORE/artifact/missing and dispatch://%s/comment/%s.\n", issue.Key, absent)).ID
			if !private {
				requireReferences(t, handler, document, "bob", listed)
				leaveRowsUnfilled(t, database)
				requireReferences(t, handler, document, "bob", listed)
				return
			}
			hideAProject(t, database)
			requireReferences(t, handler, document, "alice", listed)
			requireReferences(t, handler, document, "bob", nil)
		})
	}
}

func TestAPointerOnARemovedDocumentSaysThatItIsGone(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	document := emptyDocument(t, rig.handler, rig.issue, "Scratch.md")
	removedDocument(t, rig.handler, document.ID)
	address := func(slug string) string { return "dispatch://" + rig.issue + "/artifact/" + slug }
	point := func(from string) *httptest.ResponseRecorder {
		return rig.post(nodePath(from, "pointers"), map[string]any{
			"kind": graphstore.TupleTriggeredBy, "action": pointerAppend, "to": rig.requirement,
		}, "bob")
	}
	gone := "the artifact " + address(document.Slug) + " is gone"
	expectRefusal(t, "a pointer on a removed document", point(address(document.Slug)), http.StatusConflict, "NODE_GONE", gone)
	leaveRowsUnfilled(t, rig.database)
	expectRefusal(t, "a pointer on a removed document without keys", point(address(document.Slug)), http.StatusConflict, "NODE_GONE", gone)
	if never := point(address("never-made")); never.Code != http.StatusNotFound {
		t.Errorf("a pointer on a document that never was answers %d %s, want 404", never.Code, never.Body)
	}
}

func TestANeedOfAProjectDocumentsTaskNamesThatDocument(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	handbook := createProjectDocument(t, handler, "CORE", "handbook.md", ":::plan_task{#build}\nBuild the part.\n:::\n")
	issue := createSpecIssue(t, handler, "CORE", "# Scope\n")
	need := func(block string) *httptest.ResponseRecorder {
		return uploadChecks(t, handler, issue.Key, ":::plan_task{#use needs=\"dispatch://CORE/artifact/"+handbook.Slug+"#b-"+block+"\"}\nUse the part.\n:::\n")
	}
	held := []string{`"needs"`, handbook.RefKey + ", which a project holds and no issue does; it points only at a block of " + issue.Key}
	expectRefusal(t, "a need of a project document's task", need("build"), http.StatusBadRequest, "INVALID_MARKDOWN", held...)
	leaveRowsUnfilled(t, database)
	expectRefusal(t, "a need of a project document's task without keys", need("build"), http.StatusBadRequest, "INVALID_MARKDOWN", held...)
	expectRefusal(t, "a need of a task that no document holds", need("absent"), http.StatusBadRequest, "INVALID_MARKDOWN", "which no document holds")
}

// eventDifferences names, by id and type, each event that one of two answers holds alone and each member that they hold
// otherwise. It is empty for answers that list no events.
func eventDifferences(t *testing.T, unfilled, keyed *httptest.ResponseRecorder) []string {
	t.Helper()
	eventsOf := func(answer *httptest.ResponseRecorder) map[int64]map[string]any {
		rows := json.RawMessage(answer.Body.Bytes())
		var paged struct {
			Items json.RawMessage `json:"items"`
		}
		if json.Unmarshal(rows, &paged) == nil {
			rows = paged.Items
		}
		var listed []map[string]any
		if json.Unmarshal(rows, &listed) != nil {
			return nil
		}
		events := map[int64]map[string]any{}
		for _, event := range listed {
			id, numbered := event["id"].(float64)
			if _, typed := event["type"].(string); numbered && typed {
				events[int64(id)] = event
			}
		}
		return events
	}
	without, with := eventsOf(unfilled), eventsOf(keyed)
	all := maps.Clone(without)
	if all == nil {
		all = map[int64]map[string]any{}
	}
	maps.Copy(all, with)
	var differences []string
	for _, id := range slices.Sorted(maps.Keys(all)) {
		event := fmt.Sprintf("event %d (%s)", id, all[id]["type"])
		_, inWithout := without[id]
		_, inWith := with[id]
		if inWithout && inWith {
			differences = memberDifferences(event, without[id], with[id], differences)
			continue
		}
		body, err := json.Marshal(all[id])
		if err != nil {
			t.Fatal(err)
		}
		differences = append(differences, fmt.Sprintf("%s is only in the answer with keys=%t: %s", event, inWith, cutBody(string(body))))
	}
	return differences
}

// Each GET route answers a full member the same before and after every stored row loses its keys. An answer is compared
// without the members that its drive names as volatile, each with its reason there.
func TestEveryReadAnswersRowsWithoutKeysAsWithThem(t *testing.T) {
	t.Parallel()
	world := newDriveWorld(t)
	policiesOn.enter(t, world.raw)
	onIssue := world.values["ask"]
	onDocument := idOf(t, "question on the project's document", world.as(t, "alice", http.MethodPost,
		"/api/v1/artifacts/"+world.values["guide"]+"/asks", map[string]any{
			"question": "Does the guide say how the drive ends?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, http.StatusCreated))
	awaitSettledDocuments(t, world.raw)
	drainSearchItems(t, t.Context(), world.raw)

	session := world.brokerSend("a full member's session", world.writer)
	browser := driveSend{who: "a full member's browser", request: func(t *testing.T, target string) *http.Request {
		return drivenRequest(newDispatchRequest(t, http.MethodGet, target, nil, drivePerson))
	}}
	drives := maps.Clone(readRowDrives)
	maps.Copy(drives, getWriteDrives)
	type question struct{ who, route string }
	ask := func() (asked []question, answers map[question]*httptest.ResponseRecorder) {
		t.Helper()
		// A server of its own for each pass, so that no answer comes from what another pass left in memory.
		server := newAllPublicPair(t, world).request
		answers = map[question]*httptest.ResponseRecorder{}
		for _, route := range server.served.routes() {
			if route.Method != http.MethodGet {
				continue
			}
			name := route.Method + " " + route.Pattern
			drive, driven := drives[name]
			if !driven {
				t.Errorf("%s has no drive in readRowDrives or getWriteDrives", name)
				continue
			}
			senders := []driveSend{session}
			if drive.status == 0 {
				// A route that refuses the session can hold a browser's stream open without end.
				senders = append(senders, browser)
			}
			for _, sender := range senders {
				key := question{sender.who, name}
				answers[key] = server.serve(t, sender.request(t, world.fill(t, drive.target)))
				server.awaitWork(t)
				asked = append(asked, key)
			}
		}
		return asked, answers
	}
	byKey := `select count(*) from asks where project_key = $1 and id = any($2::uuid[])`
	questions := []string{onIssue, onDocument}
	if keyed := countRows(t, world.raw, byKey, driveProject, questions); keyed != 2 {
		t.Fatalf("%d of the two questions hold the key of %s, want both", keyed, driveProject)
	}
	// The notice of a seeded edit is an event that falls due half a minute later, between two passes on a slow machine.
	seedExec(t, world.raw, "no notice left to fall due", `delete from document_edit_notices`)
	// Some reads write on their first request, and so can the work that a server starts with. The first pass lets both
	// happen, so the two passes after it differ by the keys alone.
	ask()
	asked, keyed := ask()
	leaveRowsUnfilled(t, world.raw)
	_, unfilled := ask()

	for _, key := range asked {
		t.Run(key.who+" "+key.route, func(t *testing.T) {
			got, want := unfilled[key], keyed[key]
			if expected := max(drives[key.route].status, http.StatusOK); key.who == session.who && want.Code != expected {
				t.Fatalf("with keys it answers %d %s, want %d", want.Code, cutBody(want.Body.String()), expected)
			}
			if difference := allPublicDifference(got, want, drives[key.route].volatile); difference != "" {
				t.Errorf("without keys (the request store below) and with keys (the baseline below): %s\n%s",
					difference, strings.Join(eventDifferences(t, got, want), "\n"))
			}
			for _, header := range []string{"Cache-Control", "Content-Type", "Link", "Location", "Retry-After"} {
				if got.Header().Get(header) != want.Header().Get(header) {
					t.Errorf("without keys %s is %q, and with keys %q", header, got.Header().Get(header), want.Header().Get(header))
				}
			}
		})
	}
	// A route that filters by the added column loses both questions here, since no row holds it any more.
	if left := countRows(t, world.raw, byKey, driveProject, questions); left != 0 {
		t.Errorf("%d of the two questions still hold the key, so the comparison shows nothing", left)
	}
	for _, route := range []string{"GET /api/v1/asks/open", "GET /api/v2/asks"} {
		body := unfilled[question{session.who, route}].Body.String()
		for _, id := range questions {
			if !strings.Contains(body, id) {
				t.Errorf("%s of project %s leaves out the question %s, whose key is empty", route, driveProject, id)
			}
		}
	}
	t.Logf("compared %d answers", len(asked))
}
