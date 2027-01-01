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
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var recordKinds = []string{"artifacts", "asks", "comments", "messages"}

func recordKind(pattern string) string {
	at := slices.IndexFunc(recordKinds, func(table string) bool { return strings.Contains(pattern, "/"+table+"/{id}") })
	if at < 0 {
		return ""
	}
	return recordKinds[at]
}

// recordTable is the table that holds the records of kind: a message is a comment.
func recordTable(kind string) string {
	if kind == "messages" {
		return "comments"
	}
	return kind
}

type sideBySideState struct {
	name  string
	needs func(mount callerfixture.CallerMount) string
	ready func(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (named callerfixture.CallerBuilt, refused string, undone func(t *testing.T))
}

var sideBySideStates = []sideBySideState{
	{name: sidebyside.StateDeletedDocument, ready: deletedDocumentState, needs: needsDocument},
	{name: sidebyside.StateSharedPrefix, ready: twinRecordState, needs: func(mount callerfixture.CallerMount) string {
		if recordKind(mount.Pattern) == "" {
			return "its path names no document, ask, comment or message by its id"
		}
		return ""
	}},
	{name: sidebyside.StateDeletedPost, ready: deletedPostState, needs: func(mount callerfixture.CallerMount) string {
		if kind := recordKind(mount.Pattern); kind != "comments" && kind != "messages" {
			return "its path names no comment or message"
		}
		return ""
	}},
	{name: sidebyside.StateClosedIssue, ready: closedIssueState, needs: func(mount callerfixture.CallerMount) string {
		switch {
		case !strings.Contains(mount.Pattern, "/issues/{key}") && recordKind(mount.Pattern) == "":
			return "its path names no issue and no record of one"
		case !mount.Writes():
			return "a read answers a closed issue's rows, and closing the seed's would change every later read"
		}
		return ""
	}},
	{name: sidebyside.StateAnsweredAsk, ready: answeredAskState, needs: func(mount callerfixture.CallerMount) string {
		switch {
		case recordKind(mount.Pattern) != "asks":
			return "its path names no ask"
		case !mount.Writes():
			return "a read answers an answered ask, and answering the seed's would change every later read"
		}
		return ""
	}},
	{name: sidebyside.StateFile, ready: fileState, needs: needsDocument},
	{name: sidebyside.StateUnloadable, needs: needsDocument, ready: spoiledDocumentState(func(t *testing.T, w *callerfixture.CallerWorld, document string) {
		t.Helper()
		w.Set(t, sidebyside.State{Evicted: document})
		apitest.BreakHistory(t, w.Database, document)
	})},
	{name: sidebyside.StateNewerContent, needs: needsDocument, ready: spoiledDocumentState(injected(docs.API.InjectUnknownElementForTest))},
	{name: sidebyside.StateOutsideSchema, needs: needsDocument, ready: spoiledDocumentState(injected(docs.API.InjectSchemaInvalidForTest))},
}

func needsDocument(mount callerfixture.CallerMount) string {
	if !strings.Contains(mount.Pattern, "/artifacts/{") {
		return noDocument
	}
	return ""
}

func (rec *sideBySideRecording) inState(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, as callerfixture.CapturedCaller, state sideBySideState, target func(t *testing.T) callerfixture.CallerBuilt) bool {
	t.Helper()
	if why := state.needs(mount); why != "" {
		rec.cannot(mount.Name(), sidebyside.Unmade{Kind: sidebyside.KindRefusal, Detail: state.name, Reason: why})
		return false
	}
	rec.kind, rec.detail = sidebyside.KindRefusal, state.name
	rec.Setup(as.Id)
	named, refused, undone := state.ready(t, w, mount, target(t))
	if refused != "" {
		rec.cannot(mount.Name(), sidebyside.Unmade{Kind: sidebyside.KindRefusal, Detail: state.name, Reason: refused})
		return mount.Writes()
	}
	named.Send = callerSendRekeyed(named.Send)
	selected, bound := w.ForCaller(t, mount, as)
	presented := as.Present(t, selected, callerReleaseProof(t, mount, as, named.Send), named.Target)
	rec.sends(as.Id)
	selected.Send(t, bound, presented)
	if undone != nil {
		undone(t)
	}
	return mount.Writes()
}

func callerWorldStopQueuedRuns(w *callerfixture.CallerWorld, t *testing.T) {
	t.Helper()
	if w.Tour == nil {
		return
	}
	for _, run := range w.Strings(t, `select id::text from going_runs where author_login = 'alice' and state = 'queued' order by created_at, id`) {
		stopped := w.Tour.Send(t, w.Tour.RequireMounted(t, http.MethodPut, "/going-runs/{id}/state"),
			testserver.TourRequest{Path: map[string]string{"id": run}, Body: map[string]string{"state": "stopped"}, As: testserver.TourPerson("alice")}, "")
		if stopped.Code != http.StatusOK {
			t.Fatalf("stop the queued run %s: %d %s", run, stopped.Code, apitest.CutBody(stopped.Body.String()))
		}
	}
}

func callerWorldBuilds(w *callerfixture.CallerWorld, build func(t *testing.T) callerfixture.CallerBuilt) func(t *testing.T) callerfixture.CallerBuilt {
	return func(t *testing.T) callerfixture.CallerBuilt {
		t.Helper()
		callerWorldStopQueuedRuns(w, t)
		return build(t)
	}
}

func renamed(t *testing.T, mount callerfixture.CallerMount, built callerfixture.CallerBuilt, change func(named map[string]string)) callerfixture.CallerBuilt {
	t.Helper()
	named := mount.PathValues(built.Send.Target)
	change(named)
	_, query, _ := strings.Cut(built.Send.Target, "?")
	asked, err := url.ParseQuery(query)
	if err != nil {
		t.Fatalf("read the query of %s: %v", built.Send.Target, err)
	}
	built.Send.Target = callerfixture.CallerFilled(t, mount.Pattern, named, asked)
	return built
}

const noDocument = "its path names no document of an issue or a project"

func callerWorldArtifactOwner(w *callerfixture.CallerWorld, t *testing.T, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) string {
	t.Helper()
	named := mount.PathValues(built.Send.Target)
	switch {
	case strings.Contains(mount.Pattern, "/issues/{key}/artifacts/{slug}"):
		return "/api/v1/issues/" + named["key"]
	case strings.Contains(mount.Pattern, "/projects/{key}/artifacts/{slug}"):
		return "/api/v1/projects/" + named["key"]
	case strings.Contains(mount.Pattern, "/artifacts/{id}"):
		var issue, project *string
		if err := w.Database.Pool.QueryRow(context.Background(), `select issue_key, project_key from artifacts where id::text = $1`, named["id"]).Scan(&issue, &project); err != nil {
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

func besideDocument(t *testing.T, mount callerfixture.CallerMount, built callerfixture.CallerBuilt, created *httptest.ResponseRecorder) (callerfixture.CallerBuilt, model.Artifact) {
	t.Helper()
	if created.Code != http.StatusCreated {
		t.Fatalf("make an artifact beside the one %s names: status=%d body=%s", built.Send.Target, created.Code, apitest.CutBody(created.Body.String()))
	}
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	return renamed(t, mount, built, func(named map[string]string) { named["id"], named["slug"] = artifact.ID, artifact.Slug }), artifact
}

func deletedDocumentState(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (callerfixture.CallerBuilt, string, func(*testing.T)) {
	t.Helper()
	owner := callerWorldArtifactOwner(w, t, mount, built)
	if owner == "" {
		return built, noDocument, nil
	}
	named, document := besideDocument(t, mount, built, apitest.DispatchRequest(t, w.Handler, http.MethodPost, owner+"/artifacts", map[string]string{
		"name": "deleted-" + uuid.NewString()[:8] + ".md", "content": "# A document the run deletes\n\nIts one passage.\n",
	}, "alice"))
	testserver.AwaitSettled(t, w.Database, document.ID)
	apitest.MarkDeleted(t, w.Database, document.ID, 1)
	return named, "", nil
}

func fileState(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (callerfixture.CallerBuilt, string, func(*testing.T)) {
	t.Helper()
	owner := callerWorldArtifactOwner(w, t, mount, built)
	if owner == "" {
		return built, noDocument, nil
	}
	name := "file-" + uuid.NewString()[:8] + ".txt"
	named, _ := besideDocument(t, mount, built, apitest.MultipartRequest(t, w.Handler, owner+"/artifacts", map[string]string{"name": name}, name, "text/plain", []byte("A file.\n"), "alice"))
	return named, "", nil
}

func injected(inject func(documents docs.API, ctx context.Context, document string) error) func(t *testing.T, w *callerfixture.CallerWorld, document string) {
	return func(t *testing.T, w *callerfixture.CallerWorld, document string) {
		t.Helper()
		if err := inject(api.ServerDepsForTest(w.Served).Docs, t.Context(), document); err != nil {
			t.Fatalf("write into the document %s: %v", document, err)
		}
		testserver.AwaitQuietDatabase(t, w.Database, false)
		apitest.SeedExec(t, w.Database, "the document's owed settlement cleared", `delete from doc_settlements_pending where artifact_id = $1`, document)
		storeInOneUpdate(t, w.Database, document)
		w.Set(t, sidebyside.State{Evicted: document})
	}
}

// storeInOneUpdate stores the document as one update that holds it whole. An update names what it changes by
// ids that each server draws for itself, so a side can read a replayed one only where it names nothing before it.
func storeInOneUpdate(t *testing.T, database *store.Store, document string) {
	t.Helper()
	whole := storedWhole(t, database, document)
	apitest.SeedExec(t, database, "the document's older updates taken away", `delete from doc_updates older using doc_updates newer
		where older.artifact_id = $1 and newer.artifact_id = $1 and older.version < newer.version`, document)
	apitest.SeedExec(t, database, "the document stored whole", `update doc_updates set update = $2 where artifact_id = $1`, document, whole)
}

func storedWhole(t *testing.T, database *store.Store, document string) []byte {
	t.Helper()
	whole, err := docs.NewPgVersioned(database).Load(t.Context(), document)
	if err != nil {
		t.Fatalf("read the stored document %s: %v", document, err)
	}
	return whole.Update
}

func spoiledDocumentState(spoil func(t *testing.T, w *callerfixture.CallerWorld, document string)) func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerMount, callerfixture.CallerBuilt) (callerfixture.CallerBuilt, string, func(*testing.T)) {
	return func(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (callerfixture.CallerBuilt, string, func(*testing.T)) {
		t.Helper()
		owner := callerWorldArtifactOwner(w, t, mount, built)
		if owner == "" {
			return built, noDocument, nil
		}
		named, document := besideDocument(t, mount, built, apitest.DispatchRequest(t, w.Handler, http.MethodPost, owner+"/artifacts", map[string]string{
			"name": "spoiled-" + uuid.NewString()[:8] + ".md", "content": "# A document the run spoils\n\nIts one passage.\n",
		}, "alice"))
		testserver.AwaitSettled(t, w.Database, document.ID)
		whole := storedWhole(t, w.Database, document.ID)
		spoil(t, w, document.ID)
		return named, "", func(t *testing.T) {
			t.Helper()
			w.Set(t, sidebyside.State{Evicted: document.ID})
			apitest.SeedExec(t, w.Database, "the content of "+document.ID+" given back", `update doc_updates set update = $2 where artifact_id = $1`, document.ID, whole)
		}
	}
}

// A replayed update keeps the recorder's time, so a side takes it for an old one and folds the updates before
// it into it when the document's room closes. No later line of the stream can then name one of those, so the
// recorder must hold the spoiled document in one update.
func TestASpoiledDocumentIsOneStoredUpdate(t *testing.T) {
	t.Parallel()
	w := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	for want, spoil := range map[string]func(*testing.T, *callerfixture.CallerWorld, string){
		"test_newer_block": injected(docs.API.InjectUnknownElementForTest),
		"callout":          injected(docs.API.InjectSchemaInvalidForTest),
	} {
		document := w.Tour.Document(t)
		testserver.AwaitSettled(t, w.Database, document)
		spoil(t, w, document)
		rows, err := w.Database.Pool.Query(t.Context(), `select update from doc_updates where artifact_id = $1`, document)
		if err != nil {
			t.Fatalf("list the updates of %s: %v", document, err)
		}
		update, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[[]byte])
		if err != nil {
			t.Fatalf("read the one update of the spoiled document %s: %v", document, err)
		}
		alone := crdt.New()
		if err := crdt.ApplyUpdateV1(alone, update, nil); err != nil {
			t.Fatalf("decode the update of %s: %v", document, err)
		}
		var held []string
		for _, child := range alone.GetXmlFragment("prosemirror").Children() {
			if element, ok := child.(*crdt.YXmlElement); ok {
				held = append(held, element.NodeName)
			}
		}
		if !slices.Contains(held, want) {
			t.Errorf("the spoiled document holds %q, want %q among them", held, want)
		}
	}
}

func answeredAskState(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (callerfixture.CallerBuilt, string, func(*testing.T)) {
	t.Helper()
	target := "/api/v1/asks/" + mount.PathValues(built.Send.Target)["id"] + "/answer"
	if answered := apitest.DispatchRequest(t, w.Handler, http.MethodPost, target, map[string]any{"text": "That way.", "expected_edited_at": nil}, "alice"); answered.Code/100 != 2 {
		code, _ := testserver.RefusalOf(t, answered)
		return built, fmt.Sprintf("alice may not answer what its drive makes: %d %s", answered.Code, code), nil
	}
	return built, "", nil
}

func copyNode(t *testing.T, w *callerfixture.CallerWorld, kind, id, twin string) {
	t.Helper()
	apitest.SeedExec(t, w.Database, "the node of a copy of "+kind+" "+id, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties)
		select kind, $3, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key, parties
		from graph_nodes where kind = $1 and id = $2`, kind, id, twin)
	apitest.SeedExec(t, w.Database, "the facts of a copy of "+kind+" "+id, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select from_kind, $3, kind, to_kind, to_id, at, who, source_event, asserted
		from graph_tuples
		where from_kind = $1 and from_id = $2 and (from_kind <> 'ask' or kind <> 'part_of'
			and (kind <> 'anchored_to' or exists (select from asks where id::text = $2 and anchor ->> 'artifact_id' is not null)))
		order by seq`, kind, id, twin)
}

func twinRecordState(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (callerfixture.CallerBuilt, string, func(*testing.T)) {
	t.Helper()
	table, id := recordTable(recordKind(mount.Pattern)), mount.PathValues(built.Send.Target)["id"]
	if _, err := uuid.Parse(id); err != nil {
		return built, "its valid request names its record by no id", nil
	}
	name := pgx.Identifier{table}.Sanitize()
	shared := uuid.NewString()[:8]
	var twins []string
	for range 2 {
		twin := shared + uuid.NewString()[len(shared):]
		change := map[string]any{"id": twin}
		if table == "asks" || table == "comments" {
			kind := strings.TrimSuffix(table, "s")
			change["node_kind"], change["node_address"] = kind, twin
			copyNode(t, w, kind, id, twin)
		}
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
		apitest.SeedExec(t, w.Database, "a copy of "+table+" "+id, `insert into `+name+` select (jsonb_populate_record(null::`+name+`, to_jsonb(held) || $2::jsonb)).*
			from `+name+` held where held.id = $1::uuid`, id, string(changed))
		twins = append(twins, twin)
	}
	return renamed(t, mount, built, func(named map[string]string) { named["id"] = shared }), "", func(t *testing.T) {
		t.Helper()
		for _, held := range w.Strings(t, `select format('delete from %s where %I = any($1::uuid[])', c.conrelid::regclass, a.attname)
			from pg_constraint c join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
			where c.contype = 'f' and c.confdeltype = 'c' and cardinality(c.conkey) = 1 and c.confrelid = 'public.`+table+`'::regclass order by 1`) {
			apitest.SeedExec(t, w.Database, "what the copies of "+table+" "+id+" hold taken away", held, twins)
		}
		apitest.SeedExec(t, w.Database, "the copies of "+table+" "+id+" taken away", `delete from `+name+` where id = any($1::uuid[])`, twins)
		apitest.SeedExec(t, w.Database, "the facts of the copies of "+table+" "+id+" taken away", `delete from graph_tuples where from_id = any($1::text[])`, twins)
		apitest.SeedExec(t, w.Database, "the nodes of the copies of "+table+" "+id+" taken away", `delete from graph_nodes where id = any($1::text[])`, twins)
	}
}

func besidePost(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (callerfixture.CallerBuilt, string) {
	t.Helper()
	table := recordKind(mount.Pattern)
	issues := w.Strings(t, `select issue_key from `+pgx.Identifier{recordTable(table)}.Sanitize()+` where id::text = $1 and issue_key is not null`,
		mount.PathValues(built.Send.Target)["id"])
	if len(issues) != 1 {
		return built, "its drive's record is no issue's"
	}
	post := map[string]any{"body": "A post the run deletes."}
	if table == "messages" {
		post["target"], post["delivery"] = "session:"+w.Session, "btw"
	}
	id := testserver.IdOf(t, "post beside the one a read names", apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v1/issues/"+issues[0]+"/"+table, post, "alice"))
	return renamed(t, mount, built, func(named map[string]string) { named["id"] = id }), ""
}

func deletedPostState(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (callerfixture.CallerBuilt, string, func(*testing.T)) {
	t.Helper()
	if !mount.Writes() {
		beside, refused := besidePost(t, w, mount, built)
		if refused != "" {
			return built, refused, nil
		}
		built = beside
	}
	target := "/api/v1/" + recordKind(mount.Pattern) + "/" + mount.PathValues(built.Send.Target)["id"]
	if deleted := apitest.DispatchRequest(t, w.Handler, http.MethodDelete, target, nil, "alice"); deleted.Code/100 != 2 {
		code, _ := testserver.RefusalOf(t, deleted)
		return built, fmt.Sprintf("alice may not delete what its drive makes: %d %s", deleted.Code, code), nil
	}
	return built, "", nil
}

func closedIssueState(t *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount, built callerfixture.CallerBuilt) (callerfixture.CallerBuilt, string, func(*testing.T)) {
	t.Helper()
	named := mount.PathValues(built.Send.Target)
	key := named["key"]
	if table := recordTable(recordKind(mount.Pattern)); table != "" {
		var issue *string
		if err := w.Database.Pool.QueryRow(context.Background(), `select issue_key from `+pgx.Identifier{table}.Sanitize()+` where id::text = $1`, named["id"]).Scan(&issue); err != nil {
			t.Fatalf("read whose the %s %s is: %v", table, named["id"], err)
		}
		if issue == nil {
			return built, "its drive's record is no issue's", nil
		}
		key = *issue
	}
	if closed := apitest.DispatchRequest(t, w.Handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		code, _ := testserver.RefusalOf(t, closed)
		return built, fmt.Sprintf("alice may not close the issue its drive makes: %d %s", closed.Code, code), nil
	}
	return built, "", nil
}
