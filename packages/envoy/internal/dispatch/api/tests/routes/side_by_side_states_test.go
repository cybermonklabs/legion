//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// recordKinds are the tables whose rows a path names by {id} after the collection's name, and that a
// caller may name by the start of an id.
var recordKinds = []string{"artifacts", "asks", "comments", "messages"}

// recordKind is the table of the record the pattern names by {id}, or "".
func recordKind(pattern string) string {
	at := slices.IndexFunc(recordKinds, func(table string) bool { return strings.Contains(pattern, "/"+table+"/{id}") })
	if at < 0 {
		return ""
	}
	return recordKinds[at]
}

// sideBySideState is a state of what a request names that a refusal answers. ready puts the target of a
// valid request in it, or in its place a record made for it, and answers the request that names it, or
// why the target cannot be in the state. undone gives back what a later request would else read.
type sideBySideState struct {
	name string
	// needs is why a mount has no request in the state, or "".
	needs func(mount callerMount) string
	ready func(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (named callerBuilt, refused string, undone func(t *testing.T))
}

var sideBySideStates = []sideBySideState{
	{name: sidebyside.StateDeletedDocument, ready: deletedDocumentState, needs: needsDocument},
	{name: sidebyside.StateSharedPrefix, ready: twinRecordState, needs: func(mount callerMount) string {
		if recordKind(mount.pattern) == "" {
			return "its path names no document, ask, comment or message by its id"
		}
		return ""
	}},
	{name: sidebyside.StateDeletedPost, ready: deletedPostState, needs: func(mount callerMount) string {
		if kind := recordKind(mount.pattern); kind != "comments" && kind != "messages" {
			return "its path names no comment or message"
		}
		return ""
	}},
	{name: sidebyside.StateClosedIssue, ready: closedIssueState, needs: func(mount callerMount) string {
		switch {
		case !strings.Contains(mount.pattern, "/issues/{key}") && recordKind(mount.pattern) == "":
			return "its path names no issue and no record of one"
		case !mount.Writes():
			return "a read answers a closed issue's rows, and closing the seed's would change every later read"
		}
		return ""
	}},
	{name: sidebyside.StateAnsweredAsk, ready: answeredAskState, needs: func(mount callerMount) string {
		switch {
		case recordKind(mount.pattern) != "asks":
			return "its path names no ask"
		case !mount.Writes():
			return "a read answers an answered ask, and answering the seed's would change every later read"
		}
		return ""
	}},
	{name: sidebyside.StateFile, ready: fileState, needs: needsDocument},
	{name: sidebyside.StateUnloadable, needs: needsDocument, ready: spoiledDocumentState(func(t *testing.T, w *callerWorld, document string) {
		t.Helper()
		w.Set(t, sidebyside.State{Evicted: document})
		apitest.BreakHistory(t, w.database, document)
	})},
	{name: sidebyside.StateNewerContent, needs: needsDocument, ready: spoiledDocumentState(injected(docs.API.InjectUnknownElementForTest))},
	{name: sidebyside.StateOutsideSchema, needs: needsDocument, ready: spoiledDocumentState(injected(docs.API.InjectSchemaInvalidForTest))},
}

func needsDocument(mount callerMount) string {
	if !strings.Contains(mount.pattern, "/artifacts/{") {
		return noDocument
	}
	return ""
}

// inState sends the mount's valid request for a target in the state, and answers whether the target is
// spent.
func (rec *sideBySideRecording) inState(t *testing.T, w *callerWorld, mount callerMount, as capturedCaller, state sideBySideState, target func(t *testing.T) callerBuilt) bool {
	t.Helper()
	if why := state.needs(mount); why != "" {
		rec.cannot(mount.Name(), sidebyside.Unmade{Kind: sidebyside.KindRefusal, Detail: state.name, Reason: why})
		return false
	}
	rec.kind, rec.detail = sidebyside.KindRefusal, state.name
	rec.Setup(as.id)
	named, refused, undone := state.ready(t, w, mount, target(t))
	if refused != "" {
		rec.cannot(mount.Name(), sidebyside.Unmade{Kind: sidebyside.KindRefusal, Detail: state.name, Reason: refused})
		return mount.Writes()
	}
	named.send = named.send.rekeyed()
	selected, bound := w.forCaller(t, mount, as)
	presented := as.present(t, selected, named.send, named.target)
	rec.sends(as.id)
	selected.Send(t, bound, presented)
	if undone != nil {
		undone(t)
	}
	return mount.Writes()
}

// stopQueuedRuns stops each command-bar run that the requests before left queued: no world runs one, and
// a person may queue only so many.
func (w *callerWorld) stopQueuedRuns(t *testing.T) {
	t.Helper()
	if w.tour == nil {
		return
	}
	for _, run := range w.strings(t, `select id::text from going_runs where author_login = 'alice' and state = 'queued' order by created_at, id`) {
		stopped := w.tour.Send(t, w.tour.RequireMounted(t, http.MethodPut, "/going-runs/{id}/state"),
			testserver.TourRequest{Path: map[string]string{"id": run}, Body: map[string]string{"state": "stopped"}, As: testserver.TourBearer(w.tour.PersonToken)}, "")
		if stopped.Code != http.StatusOK {
			t.Fatalf("stop the queued run %s: %d %s", run, stopped.Code, apitest.CutBody(stopped.Body.String()))
		}
	}
}

// builds is the mount's drive once no run is left queued.
func (w *callerWorld) builds(build func(t *testing.T) callerBuilt) func(t *testing.T) callerBuilt {
	return func(t *testing.T) callerBuilt {
		t.Helper()
		w.stopQueuedRuns(t)
		return build(t)
	}
}

// renamed is the request with other values in its path.
func renamed(t *testing.T, mount callerMount, built callerBuilt, change func(named map[string]string)) callerBuilt {
	t.Helper()
	named := mount.pathValues(built.send.target)
	change(named)
	_, query, _ := strings.Cut(built.send.target, "?")
	asked, err := url.ParseQuery(query)
	if err != nil {
		t.Fatalf("read the query of %s: %v", built.send.target, err)
	}
	built.send.target = callerFilled(t, mount.pattern, named, asked)
	return built
}

const noDocument = "its path names no document of an issue or a project"

// artifactOwner is the path of the issue or the project that holds the document the request names, or "".
func (w *callerWorld) artifactOwner(t *testing.T, mount callerMount, built callerBuilt) string {
	t.Helper()
	named := mount.pathValues(built.send.target)
	switch {
	case strings.Contains(mount.pattern, "/issues/{key}/artifacts/{slug}"):
		return "/api/v1/issues/" + named["key"]
	case strings.Contains(mount.pattern, "/projects/{key}/artifacts/{slug}"):
		return "/api/v1/projects/" + named["key"]
	case strings.Contains(mount.pattern, "/artifacts/{id}"):
		var issue, project *string
		if err := w.database.Pool.QueryRow(context.Background(), `select issue_key, project_key from artifacts where id::text = $1`, named["id"]).Scan(&issue, &project); err != nil {
			t.Fatalf("read whose document %s is: %v", named["id"], err)
		}
		switch {
		case issue != nil:
			return "/api/v1/issues/" + *issue
		case project != nil:
			return "/api/v1/projects/" + *project
		}
	}
	return ""
}

// besideDocument answers the request for the artifact created in place of the one it names.
func besideDocument(t *testing.T, mount callerMount, built callerBuilt, created *httptest.ResponseRecorder) (callerBuilt, model.Artifact) {
	t.Helper()
	if created.Code != http.StatusCreated {
		t.Fatalf("make an artifact beside the one %s names: status=%d body=%s", built.send.target, created.Code, apitest.CutBody(created.Body.String()))
	}
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	return renamed(t, mount, built, func(named map[string]string) { named["id"], named["slug"] = artifact.ID, artifact.Slug }), artifact
}

// deletedDocumentState makes a document beside the one the request names, in its issue or its project, and
// marks it deleted. No route of this build marks one: its delete removes only a document that holds
// nothing (markDeleted).
func deletedDocumentState(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (callerBuilt, string, func(*testing.T)) {
	t.Helper()
	owner := w.artifactOwner(t, mount, built)
	if owner == "" {
		return built, noDocument, nil
	}
	named, document := besideDocument(t, mount, built, apitest.DispatchRequest(t, w.handler, http.MethodPost, owner+"/artifacts", map[string]string{
		"name": "deleted-" + uuid.NewString()[:8] + ".md", "content": "# A document the run deletes\n\nIts one passage.\n",
	}, "alice"))
	testserver.AwaitSettled(t, w.database, document.ID)
	apitest.MarkDeleted(t, w.database, document.ID, 1)
	return named, "", nil
}

// fileState uploads a file beside the document the request names.
func fileState(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (callerBuilt, string, func(*testing.T)) {
	t.Helper()
	owner := w.artifactOwner(t, mount, built)
	if owner == "" {
		return built, noDocument, nil
	}
	name := "file-" + uuid.NewString()[:8] + ".txt"
	named, _ := besideDocument(t, mount, built, apitest.MultipartRequest(t, w.handler, owner+"/artifacts", map[string]string{"name": name}, name, "text/plain", []byte("A file.\n"), "alice"))
	return named, "", nil
}

// injected writes content that no build of this one's schema reads into a document's room, waits until the
// document's settlement has passed it over, and closes the room. It then stores the whole document as each
// of its updates: an update alone places its content beside items of the recorder's room, and a side's
// document, which that side's own room wrote, holds none of them.
func injected(inject func(documents docs.API, ctx context.Context, document string) error) func(t *testing.T, w *callerWorld, document string) {
	return func(t *testing.T, w *callerWorld, document string) {
		t.Helper()
		if err := inject(api.ServerDepsForTest(w.served).Docs, t.Context(), document); err != nil {
			t.Fatalf("write into the document %s: %v", document, err)
		}
		testserver.AwaitQuietDatabase(t, w.database, false)
		apitest.SeedExec(t, w.database, "the document's owed settlement cleared", `delete from doc_settlements_pending where artifact_id = $1`, document)
		w.Set(t, sidebyside.State{Evicted: document})
		whole, err := docs.NewPgVersioned(w.database).Load(t.Context(), document)
		if err != nil {
			t.Fatalf("read the stored document %s: %v", document, err)
		}
		apitest.SeedExec(t, w.database, "the spoiled document stored whole", `update doc_updates set update = $2 where artifact_id = $1`, document, whole.Update)
	}
}

// spoiledDocumentState makes a document beside the one the request names and spoils what is stored of it,
// so that this build cannot read it, and then gives its stored updates back. It owes no settlement while
// it is spoiled: this build makes none of such a document, and a settle waits for each one owed.
func spoiledDocumentState(spoil func(t *testing.T, w *callerWorld, document string)) func(*testing.T, *callerWorld, callerMount, callerBuilt) (callerBuilt, string, func(*testing.T)) {
	return func(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (callerBuilt, string, func(*testing.T)) {
		t.Helper()
		owner := w.artifactOwner(t, mount, built)
		if owner == "" {
			return built, noDocument, nil
		}
		named, document := besideDocument(t, mount, built, apitest.DispatchRequest(t, w.handler, http.MethodPost, owner+"/artifacts", map[string]string{
			"name": "spoiled-" + uuid.NewString()[:8] + ".md", "content": "# A document the run spoils\n\nIts one passage.\n",
		}, "alice"))
		testserver.AwaitSettled(t, w.database, document.ID)
		type update struct {
			Version int64
			Update  []byte
		}
		rows, err := w.database.Pool.Query(context.Background(), `select version, update from doc_updates where artifact_id = $1 order by version`, document.ID)
		if err != nil {
			t.Fatalf("list the updates of %s: %v", document.ID, err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[update])
		if err != nil || len(held) == 0 {
			t.Fatalf("read the updates of %s: %d of them, %v", document.ID, len(held), err)
		}
		spoil(t, w, document.ID)
		return named, "", func(t *testing.T) {
			t.Helper()
			w.Set(t, sidebyside.State{Evicted: document.ID})
			// A rebuild has put one update of its own in the place of them all, and stays.
			last := held[len(held)-1].Version
			apitest.SeedExec(t, w.database, "the updates that spoiled "+document.ID+" taken away", `delete from doc_updates spoiled where artifact_id = $1 and version > $2
				and exists (select from doc_updates kept where kept.artifact_id = spoiled.artifact_id and kept.version = $2)`, document.ID, last)
			for _, kept := range held {
				apitest.SeedExec(t, w.database, "an update of "+document.ID+" given back", `update doc_updates set update = $3 where artifact_id = $1 and version = $2 and update <> $3`,
					document.ID, kept.Version, kept.Update)
			}
		}
	}
}

// A side replays the recorder's rows over a document that the side's own room wrote, so each of them must
// hold by itself what spoils the document.
func TestEachStoredUpdateOfASpoiledDocumentSpoilsItAlone(t *testing.T) {
	t.Parallel()
	w := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	for want, spoil := range map[string]func(*testing.T, *callerWorld, string){
		"test_newer_block": injected(docs.API.InjectUnknownElementForTest),
		"callout":          injected(docs.API.InjectSchemaInvalidForTest),
	} {
		document := w.tour.Document(t)
		testserver.AwaitSettled(t, w.database, document)
		spoil(t, w, document)
		rows, err := w.database.Pool.Query(t.Context(), `select update from doc_updates where artifact_id = $1 order by version`, document)
		if err != nil {
			t.Fatalf("list the updates of %s: %v", document, err)
		}
		updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil || len(updates) == 0 {
			t.Fatalf("read the updates of %s: %d of them, %v", document, len(updates), err)
		}
		for k, update := range updates {
			alone := crdt.New()
			if err := crdt.ApplyUpdateV1(alone, update, nil); err != nil {
				t.Fatalf("decode update %d of %s: %v", k+1, document, err)
			}
			var held []string
			for _, child := range alone.GetXmlFragment("prosemirror").Children() {
				if element, ok := child.(*crdt.YXmlElement); ok {
					held = append(held, element.NodeName)
				}
			}
			if !slices.Contains(held, want) {
				t.Errorf("update %d of %d of the spoiled document alone holds %q, want %q among them", k+1, len(updates), held, want)
			}
		}
	}
}

// answeredAskState answers the target as alice, whom the drives' asks are asked of or by.
func answeredAskState(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (callerBuilt, string, func(*testing.T)) {
	t.Helper()
	target := "/api/v1/asks/" + mount.pathValues(built.send.target)["id"] + "/answer"
	if answered := apitest.DispatchRequest(t, w.handler, http.MethodPost, target, map[string]any{"text": "That way.", "expected_edited_at": nil}, "alice"); answered.Code/100 != 2 {
		code, _ := testserver.RefusalOf(t, answered)
		return built, fmt.Sprintf("alice may not answer what its drive makes: %d %s", answered.Code, code), nil
	}
	return built, "", nil
}

// twinRecordState writes two copies of the target whose ids begin alike, and names both by that beginning.
// Neither copy is the target: a write's target has another id on each side of the run, and a copy the
// recorder writes has the same.
func twinRecordState(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (callerBuilt, string, func(*testing.T)) {
	t.Helper()
	table, id := recordKind(mount.pattern), mount.pathValues(built.send.target)["id"]
	if _, err := uuid.Parse(id); err != nil {
		return built, "its valid request names its record by no id", nil
	}
	name := pgx.Identifier{table}.Sanitize()
	shared := uuid.NewString()[:8]
	var twins []string
	for range 2 {
		twin := shared + uuid.NewString()[len(shared):]
		change := map[string]any{"id": twin}
		switch table {
		case "artifacts":
			change["slug"], change["name"], change["is_primary"] = "twin-"+twin, "twin-"+twin+".md", false
			change["role"], change["ref_key"] = nil, nil
		case "asks":
			change["block_id"], change["block_artifact_id"] = nil, nil
		}
		changed, err := json.Marshal(change)
		if err != nil {
			t.Fatalf("encode a copy of %s: %v", id, err)
		}
		apitest.SeedExec(t, w.database, "a copy of "+table+" "+id, `insert into `+name+` select (jsonb_populate_record(null::`+name+`, to_jsonb(held) || $2::jsonb)).*
			from `+name+` held where held.id = $1::uuid`, id, string(changed))
		twins = append(twins, twin)
	}
	return renamed(t, mount, built, func(named map[string]string) { named["id"] = shared }), "", func(t *testing.T) {
		t.Helper()
		// The change log holds a cascade's deletes after the delete that made them. A replay of that delete
		// cascades too, and would then find none of those rows, so they go first.
		for _, held := range w.strings(t, `select format('delete from %s where %I = any($1::uuid[])', c.conrelid::regclass, a.attname)
			from pg_constraint c join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
			where c.contype = 'f' and c.confdeltype = 'c' and cardinality(c.conkey) = 1 and c.confrelid = 'public.`+table+`'::regclass order by 1`) {
			apitest.SeedExec(t, w.database, "what the copies of "+table+" "+id+" hold taken away", held, twins)
		}
		apitest.SeedExec(t, w.database, "the copies of "+table+" "+id+" taken away", `delete from `+name+` where id = any($1::uuid[])`, twins)
	}
}

// besidePost answers the request for a comment or a message that alice posts beside the one it names, on the
// same issue, or why there is none.
func besidePost(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (callerBuilt, string) {
	t.Helper()
	table := recordKind(mount.pattern)
	issues := w.strings(t, `select issue_key from `+pgx.Identifier{table}.Sanitize()+` where id::text = $1 and issue_key is not null`,
		mount.pathValues(built.send.target)["id"])
	if len(issues) != 1 {
		return built, "its drive's record is no issue's"
	}
	post := map[string]any{"body": "A post the run deletes."}
	if table == "messages" {
		post["target"], post["delivery"] = "session:"+w.session, "btw"
	}
	id := testserver.IdOf(t, "post beside the one a read names", apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+issues[0]+"/"+table, post, "alice"))
	return renamed(t, mount, built, func(named map[string]string) { named["id"] = id }), ""
}

// deletedPostState deletes the target as alice, whose the drives' comments and messages are. A read's is the
// seed's, which later reads name, so a read names one made beside it.
func deletedPostState(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (callerBuilt, string, func(*testing.T)) {
	t.Helper()
	if !mount.Writes() {
		beside, refused := besidePost(t, w, mount, built)
		if refused != "" {
			return built, refused, nil
		}
		built = beside
	}
	target := "/api/v1/" + recordKind(mount.pattern) + "/" + mount.pathValues(built.send.target)["id"]
	if deleted := apitest.DispatchRequest(t, w.handler, http.MethodDelete, target, nil, "alice"); deleted.Code/100 != 2 {
		code, _ := testserver.RefusalOf(t, deleted)
		return built, fmt.Sprintf("alice may not delete what its drive makes: %d %s", deleted.Code, code), nil
	}
	return built, "", nil
}

// closedIssueState closes the issue that the path names or that holds the target.
func closedIssueState(t *testing.T, w *callerWorld, mount callerMount, built callerBuilt) (callerBuilt, string, func(*testing.T)) {
	t.Helper()
	named := mount.pathValues(built.send.target)
	key := named["key"]
	if table := recordKind(mount.pattern); table != "" {
		var issue *string
		if err := w.database.Pool.QueryRow(context.Background(), `select issue_key from `+pgx.Identifier{table}.Sanitize()+` where id::text = $1`, named["id"]).Scan(&issue); err != nil {
			t.Fatalf("read whose the %s %s is: %v", table, named["id"], err)
		}
		if issue == nil {
			return built, "its drive's record is no issue's", nil
		}
		key = *issue
	}
	if closed := apitest.DispatchRequest(t, w.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		code, _ := testserver.RefusalOf(t, closed)
		return built, fmt.Sprintf("alice may not close the issue its drive makes: %d %s", closed.Code, code), nil
	}
	return built, "", nil
}
