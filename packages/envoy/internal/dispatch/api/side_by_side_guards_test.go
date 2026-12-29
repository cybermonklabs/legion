//go:build testhooks

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// guarding is a write as the recorder makes it ready for a guard.
type guarding struct {
	w     *callerWorld
	mount callerMount
	as    capturedCaller
	built callerBuilt
	// record is what the guard names a state of.
	record string
	// body takes the place of the valid request's body where it is set.
	body map[string]any
	// last is done once the guard has its value, before the write is sent.
	last func(t *testing.T)
}

// sideBySideGuard is how the recorder fills a guard in on the routes of at, each without its version:
// ready makes the record that the write names, read answers the members that guard the write out of what
// the recorder's server answers to a read of the record, and later writes the record as another caller
// would. caller sends the write in place of the caller of the valid request.
type sideBySideGuard struct {
	at     []string
	caller string
	ready  func(t *testing.T, g *guarding)
	read   func(t *testing.T, g *guarding) map[string]any
	later  func(t *testing.T, g *guarding)
}

var (
	guardedEdits = []string{"POST /artifacts/{id}/edits", "POST /issues/{key}/artifacts/{slug}/edits", "POST /projects/{key}/artifacts/{slug}/edits"}
	guardedAsks  = []string{"POST /asks/{id}/answer", "PUT /asks/{id}/state"}
)

// sideBySideGuards are the guards that the recorder has a read for, by the name sidebyside.GuardsOf gives.
var sideBySideGuards = map[string][]sideBySideGuard{
	"precondition.document": {
		{at: guardedEdits, ready: guardedDocument, read: documentTokenRead, later: editedSince},
		{at: []string{"POST /issues/{key}/artifacts", "POST /projects/{key}/artifacts", "POST /agents/{session_id}/artifacts"},
			ready: guardedUpload, read: uploadTokenRead, later: uploadedSince},
	},
	"precondition.blocks": {{at: guardedEdits, ready: guardedPassage, read: blockTokensRead, later: editedSince}},
	"delete_count": {
		{at: guardedEdits, ready: deletedOnce(guardedDocument), read: deleteCountRead, later: deletedSince},
		{at: []string{"POST /issues/{key}/artifacts", "POST /projects/{key}/artifacts"}, ready: deletedOnce(guardedUpload), read: deleteCountRead, later: deletedSince},
		{at: []string{"POST /artifacts/{id}/rebuild", "POST /artifacts/{id}/rebuilds"}, ready: deletedOnce(guardedRebuild), read: deleteCountRead, later: deletedSince},
		{at: []string{"PATCH /asks/{id}"}, ready: deletedOnce(guardedBlockAsk), read: deleteCountRead, later: deletedSince},
	},
	"expected_sequence": {{
		at:    []string{"PATCH /issues/{key}", "POST /issues/{key}/status-change", "POST /issues/{key}/status-writes"},
		ready: guardedIssue,
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			return map[string]any{"expected_sequence": readsIssue(t, g).LastSeq}
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			g.alice(t, http.MethodPatch, "/api/v1/issues/"+g.record, map[string]any{"title": "Renamed since it was read"})
		},
	}},
	"expected_edited_at": {{
		at: guardedAsks,
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			guardedAsk(t, g)
			rewordGuardedAsk(t, g, "Which way does alice go now?")
		},
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			edited := readsAsk(t, g).EditedAt
			if edited == nil {
				t.Fatalf("the ask %s was reworded and names no time of it", g.record)
			}
			return map[string]any{"expected_edited_at": *edited}
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			rewordGuardedAsk(t, g, "Which way does alice go after all?")
		},
	}},
	"expected_answer_at": {{
		at: guardedAsks,
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			guardedAsk(t, g)
			g.alice(t, http.MethodPost, "/api/v1/asks/"+g.record+"/answer", map[string]any{"text": "This way.", "expected_edited_at": nil})
		},
		read: answerTimeRead,
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			changed := map[string]any{"text": "Another way.", "expected_edited_at": nil}
			maps.Copy(changed, answerTimeRead(t, g))
			g.alice(t, http.MethodPost, "/api/v1/asks/"+g.record+"/answer", changed)
		},
	}},
	"base_revision": {{
		at: []string{"PATCH /comments/{id}"}, ready: guardedComment, later: commentedSince,
		// The server reads base_revision only beside the blocks an editor carried from that revision.
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			held := decodeBody[struct {
				Revision *int `json:"revision"`
				Blocks   []struct {
					ID string `json:"id"`
				} `json:"blocks"`
			}](t, g.alice(t, http.MethodGet, "/api/v1/comments/"+g.record+"/blocks", nil))
			if held.Revision == nil || len(held.Blocks) == 0 {
				t.Fatalf("the comment %s names no revision or no block: %+v", g.record, held)
			}
			return map[string]any{"base_revision": *held.Revision, "blocks": []map[string]any{{"id": held.Blocks[0].ID, "from": 0}}}
		},
	}},
	sidebyside.GuardIfMatch: {{
		at: []string{"PUT /comments/{id}/body"}, ready: guardedComment, later: commentedSince,
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			_, tag := commentBodyRead(t, g.w.handler, g.record)
			return map[string]any{sidebyside.GuardIfMatch: tag}
		},
	}},
	"expected": {{
		at: []string{"PATCH /priorities/{id}"},
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			g.record, g.body = g.mount.pathValues(g.built.send.target)["id"], map[string]any{"title": "Renamed over the title that was read"}
		},
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			listed := decodeBody[struct {
				Items []struct{ ID, Title string } `json:"items"`
			}](t, g.alice(t, http.MethodGet, "/api/v2/priorities?limit=200", nil)).Items
			for _, priority := range listed {
				if priority.ID == g.record {
					return map[string]any{"expected": map[string]any{"title": priority.Title}}
				}
			}
			t.Fatalf("no priority of %d is %s", len(listed), g.record)
			return nil
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			g.alice(t, http.MethodPatch, "/api/v1/priorities/"+g.record, map[string]any{"title": "Renamed since it was read"})
		},
	}},
	"revision": {
		{
			at: []string{"PUT /projects/{key}/controller"}, caller: "daemon",
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				g.record, g.body = g.mount.pathValues(g.built.send.target)["key"], map[string]any{"session": g.w.session, "status_session": g.w.session}
				publishController(t, g, 1)
			},
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return revisionOf(t, g.alice(t, http.MethodGet, "/api/v2/projects/"+g.record+"/controller", nil))
			},
			later: func(t *testing.T, g *guarding) { t.Helper(); publishController(t, g, 2) },
		},
		{
			at: []string{"PUT /projects/{key}/privacy-state/acks/{store}"},
			ready: func(t *testing.T, g *guarding) {
				t.Helper()
				g.record = g.mount.pathValues(g.built.send.target)["key"]
			},
			read: func(t *testing.T, g *guarding) map[string]any {
				t.Helper()
				return revisionOf(t, g.caller(t, callerSend{method: http.MethodGet, target: "/api/v2/projects/" + g.record + "/privacy-state"}))
			},
			later: func(t *testing.T, g *guarding) {
				t.Helper()
				seedPrivacyPreparation(t, accessFixture{database: g.w.database}, g.record, "preparing", 2)
			},
		},
	},
	"advances_revision": {{
		at: []string{"PATCH /issues/{key}"},
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			guardedIssue(t, g)
			g.body = map[string]any{"advances": []string{g.w.tour.priority(t)}}
		},
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			return map[string]any{"advances_revision": readsIssue(t, g).AdvancesRevision}
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			g.alice(t, http.MethodPatch, "/api/v1/issues/"+g.record, map[string]any{"advances": []string{g.w.tour.priority(t)}})
		},
	}},
	"version": {{
		at: []string{"POST /artifacts/{id}/plan-reviews", "POST /artifacts/{id}/reviews"},
		ready: func(t *testing.T, g *guarding) {
			t.Helper()
			g.record = g.mount.pathValues(g.built.send.target)["id"]
		},
		read: func(t *testing.T, g *guarding) map[string]any {
			t.Helper()
			latest := decodeBody[struct {
				LatestVersion *int `json:"latest_version"`
			}](t, g.alice(t, http.MethodGet, "/api/v2/artifacts/"+g.record, nil)).LatestVersion
			if latest == nil {
				t.Fatalf("the document %s has no version to review", g.record)
			}
			return map[string]any{"version": *latest}
		},
		later: func(t *testing.T, g *guarding) {
			t.Helper()
			g.alice(t, http.MethodPost, "/api/v1/artifacts/"+g.record+"/edits",
				map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "A line since it was read."}}})
		},
	}},
}

// sideBySideUnguarding are the members that sidebyside.GuardsOf takes for a guard by their name and that
// refuse nothing, by the route without its version, each with what they are.
var sideBySideUnguarding = map[string]string{
	"PUT /me/documents/{id}/read version":      "no guard: how far the reader has read, which the write stores",
	"PATCH /me/marks/{kind}/{id} read_version": "no guard: how far the reader has read, which the write stores",
	"PATCH /me/marks/{kind}/{id} version":      "no guard: the reply that a dismissal reaches, which the write stores",
	"POST /definitions version":                "no guard: it picks the version whose words are defined",
}

const guardedText, guardedSince = "# A document that a guarded write names\n\nIts one passage.\n", "Its one passage, edited since it was read."

// alice sends a request of the recorder's own as alice, and answers what a 2xx held.
func (g *guarding) alice(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return mustGuard(t, method+" "+target, dispatchRequest(t, g.w.handler, method, target, body, "alice"))
}

// caller sends a request of the recorder's own as the caller of the guarded write.
func (g *guarding) caller(t *testing.T, send callerSend) *httptest.ResponseRecorder {
	t.Helper()
	selected, _ := g.w.forCaller(t, g.mount, g.as)
	response := httptest.NewRecorder()
	selected.handler.ServeHTTP(response, g.as.present(t, selected, send.rekeyed(), g.built.target))
	return mustGuard(t, send.method+" "+send.target, response)
}

func mustGuard(t *testing.T, sent string, response *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code/100 != 2 {
		t.Fatalf("make a guarded write ready: %s: status=%d body=%s", sent, response.Code, cutBody(response.Body.String()))
	}
	return response
}

// changes makes the write out of the request it is so far.
func (g *guarding) changes(t *testing.T, change func(sidebyside.Template) sidebyside.Template) {
	t.Helper()
	changed := change(sideBySideTemplate(t, g.built.send))
	g.built.send.header, g.built.send.raw, g.built.send.contentType, g.built.send.body = changed.Header, changed.Body, changed.Type, nil
}

func guardedDocument(t *testing.T, g *guarding) {
	t.Helper()
	owner := g.w.artifactOwner(t, g.mount, g.built)
	if owner == "" {
		t.Fatalf("%s: %s", g.built.send.target, noDocument)
	}
	named, document := besideDocument(t, g.mount, g.built, g.alice(t, http.MethodPost, owner+"/artifacts",
		map[string]string{"name": "guarded-" + uuid.NewString()[:8] + ".md", "content": guardedText}))
	awaitSettled(t, g.w.database, document.ID)
	g.built, g.record = named, document.ID
}

// guardedPassage makes the write one beside the document's passage: the server takes the tokens of blocks
// only with an operation that names a block. The words it names the passage by stay through editedSince, so
// that only the token refuses the stale write.
func guardedPassage(t *testing.T, g *guarding) {
	t.Helper()
	guardedDocument(t, g)
	g.changes(t, func(valid sidebyside.Template) sidebyside.Template {
		return valid.WithMembers(map[string]any{"ops": []map[string]string{{"op": "insert", "after": "Its one passage", "markdown": "A line beside the passage."}}})
	})
}

type guardedUploadAnswer struct {
	Artifact struct {
		ID string `json:"id"`
	} `json:"artifact"`
}

// guardedUpload stores what the valid request uploads, so that the write replaces it with another text.
func guardedUpload(t *testing.T, g *guarding) {
	t.Helper()
	g.record = decodeBody[guardedUploadAnswer](t, g.caller(t, g.built.send)).Artifact.ID
	awaitSettled(t, g.w.database, g.record)
	g.changes(t, func(valid sidebyside.Template) sidebyside.Template {
		return valid.WithText("# Design\n\nThe text of the guarded write.\n")
	})
}

// guardedRebuild names a document whose history stops loading once its count of deletes is read.
func guardedRebuild(t *testing.T, g *guarding) {
	t.Helper()
	guardedDocument(t, g)
	g.body = map[string]any{"markdown": "The text the rebuild gives.\n"}
	g.last = func(t *testing.T) {
		t.Helper()
		g.w.set(t, sidebyside.State{Evicted: g.record})
		breakHistory(t, g.w.database, g.record)
	}
}

// guardedBlockAsk names an ask that a question block of a document holds, beside the one the request names.
func guardedBlockAsk(t *testing.T, g *guarding) {
	t.Helper()
	key := g.issueOfAsk(t)
	g.record = decodeBody[guardedUploadAnswer](t, g.alice(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		map[string]string{"name": "asking-" + uuid.NewString()[:8] + ".md", "content": tourQuestionBlock})).Artifact.ID
	awaitSettled(t, g.w.database, g.record)
	block, _, _ := strings.Cut(strings.TrimPrefix(tourQuestionBlock, ":::ask{#"), "}")
	asked := outsideAskOfBlock(t, outsideAsksOf(t, g.w.handler, key, "all"), block).ID
	g.built = renamed(t, g.mount, g.built, func(named map[string]string) { named["id"] = asked })
}

func (g *guarding) issueOfAsk(t *testing.T) string {
	t.Helper()
	id := g.mount.pathValues(g.built.send.target)["id"]
	keys := g.w.strings(t, `select issue_key from asks where id::text = $1 and issue_key is not null`, id)
	if len(keys) != 1 {
		t.Fatalf("the ask %s is no issue's", id)
	}
	return keys[0]
}

// guardedAsk names an ask of alice's own on the issue of the one the request names: she may reword it, and
// answer it.
func guardedAsk(t *testing.T, g *guarding) {
	t.Helper()
	key := g.issueOfAsk(t)
	g.record = idOf(t, "ask that a guarded write answers", g.alice(t, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{"question": "Which way does alice go?"}))
	g.built = renamed(t, g.mount, g.built, func(named map[string]string) { named["id"] = g.record })
	g.body = map[string]any{"text": "That way.", "expected_edited_at": nil}
	if g.mount.method == http.MethodPut {
		g.body["state"] = "answered"
	}
}

func rewordGuardedAsk(t *testing.T, g *guarding, question string) {
	t.Helper()
	g.alice(t, http.MethodPatch, "/api/v1/asks/"+g.record, map[string]any{"question": question})
}

type guardedAskRead struct {
	EditedAt *string `json:"edited_at"`
	Answer   *struct {
		At string `json:"at"`
	} `json:"answer"`
}

func readsAsk(t *testing.T, g *guarding) guardedAskRead {
	t.Helper()
	return decodeBody[guardedAskRead](t, g.alice(t, http.MethodGet, "/api/v2/asks/"+g.record, nil))
}

func answerTimeRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	answer := readsAsk(t, g).Answer
	if answer == nil {
		t.Fatalf("the ask %s was answered and holds no answer", g.record)
	}
	return map[string]any{"expected_answer_at": answer.At}
}

func guardedIssue(t *testing.T, g *guarding) {
	t.Helper()
	g.record = g.mount.pathValues(g.built.send.target)["key"]
}

func readsIssue(t *testing.T, g *guarding) model.Issue {
	t.Helper()
	return decodeBody[model.Issue](t, g.alice(t, http.MethodGet, "/api/v1/issues/"+g.record, nil))
}

func guardedComment(t *testing.T, g *guarding) {
	t.Helper()
	g.record = g.mount.pathValues(g.built.send.target)["id"]
}

func commentedSince(t *testing.T, g *guarding) {
	t.Helper()
	g.alice(t, http.MethodPatch, "/api/v1/comments/"+g.record, map[string]any{"body": "Edited since it was read."})
}

type guardedTextRead struct {
	Token       string `json:"token"`
	DeleteCount int64  `json:"delete_count"`
}

func readsText(t *testing.T, g *guarding) guardedTextRead {
	t.Helper()
	return decodeBody[guardedTextRead](t, g.alice(t, http.MethodGet, "/api/v1/artifacts/"+g.record+"/text", nil))
}

func documentTokenRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	token := readsText(t, g).Token
	if token == "" {
		t.Fatalf("the text of %s names no token", g.record)
	}
	return map[string]any{"precondition": map[string]any{"document": token}}
}

// uploadTokenRead reads the token of a document's text, or of a file's newest version, which has no text.
func uploadTokenRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	if kinds := g.w.strings(t, `select kind from artifacts where id = $1::uuid`, g.record); slices.Equal(kinds, []string{"doc"}) {
		return documentTokenRead(t, g)
	}
	versions := decodeBody[struct {
		Items []struct {
			Token string `json:"token"`
		} `json:"items"`
	}](t, g.caller(t, callerSend{method: http.MethodGet, target: "/api/v2/artifacts/" + g.record + "/versions?sort=-number&limit=1"})).Items
	if len(versions) != 1 || versions[0].Token == "" {
		t.Fatalf("the newest version of the file %s names no token: %+v", g.record, versions)
	}
	return map[string]any{"precondition": map[string]any{"document": versions[0].Token}}
}

func blockTokensRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	type guard struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	blocks := decodeBody[[]guard](t, g.alice(t, http.MethodGet, "/api/v1/artifacts/"+g.record+"/blocks", nil))
	if len(blocks) == 0 {
		t.Fatalf("the document %s lists no block", g.record)
	}
	return map[string]any{"precondition": map[string]any{"blocks": blocks}}
}

func editedSince(t *testing.T, g *guarding) {
	t.Helper()
	g.alice(t, http.MethodPost, "/api/v1/artifacts/"+g.record+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "replace", "find": "Its one passage.", "with": guardedSince}}})
}

func uploadedSince(t *testing.T, g *guarding) {
	t.Helper()
	later := sideBySideTemplate(t, g.built.send).WithText("# Design\n\nThe text of another upload, since it was read.\n")
	sent := g.built.send
	sent.raw, sent.contentType, sent.body = later.Body, later.Type, nil
	g.caller(t, sent)
}

// deletedOnce makes the document ready and deletes and restores it, so that its count of deletes is one that
// a write without the guard does not name.
func deletedOnce(ready func(t *testing.T, g *guarding)) func(t *testing.T, g *guarding) {
	return func(t *testing.T, g *guarding) {
		t.Helper()
		ready(t, g)
		deletedSince(t, g)
	}
}

func deletedSince(t *testing.T, g *guarding) {
	t.Helper()
	markDeleted(t, g.w.database, g.record, 1)
	unmarkDeleted(t, g.w.database, g.record)
}

func deleteCountRead(t *testing.T, g *guarding) map[string]any {
	t.Helper()
	count := readsText(t, g).DeleteCount
	if count < 1 {
		t.Fatalf("the text of %s names %d deletes, want the one it has had", g.record, count)
	}
	return map[string]any{"delete_count": count}
}

func publishController(t *testing.T, g *guarding, revision int) {
	t.Helper()
	g.caller(t, callerSend{method: http.MethodPut, target: "/api/v2/projects/" + g.record + "/controller",
		body: map[string]any{"session": g.w.session, "status_session": g.w.session, "revision": revision}})
}

func revisionOf(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	revision := decodeBody[struct {
		Revision *int64 `json:"revision"`
	}](t, response).Revision
	if revision == nil {
		t.Fatalf("the read names no revision: %s", cutBody(response.Body.String()))
	}
	return map[string]any{"revision": *revision}
}

// declaredBodies are the bodies the mount's route declares: one, or each arm of a union.
func declaredBodies(mount callerMount) []*sidebyside.Object {
	if mount.socket {
		return nil
	}
	if arms := mount.route.Body.Arms; len(arms) > 0 {
		var bodies []*sidebyside.Object
		for _, arm := range slices.Sorted(maps.Keys(arms)) {
			bodies = append(bodies, sidebyside.ObjectOf(reflect.TypeOf(arms[arm])))
		}
		return bodies
	}
	if body := mount.route.shape().Request; body != nil {
		return []*sidebyside.Object{sidebyside.ObjectOf(reflect.TypeOf(body))}
	}
	return nil
}

// unversioned is the mount's method and pattern without the version of the API.
func (mount callerMount) unversioned() string {
	return mount.method + " " + strings.TrimPrefix(strings.TrimPrefix(mount.pattern, "/api/v1"), "/api/v2")
}

// guarded sends the mount's valid request with each guard it declares, held and stale, each to a record of
// its own. A guard the recorder has no read for is named as a gap.
func (rec *sideBySideRecording) guarded(t *testing.T, w *callerWorld, mount callerMount, valid capturedCaller, template sidebyside.Template, build func(t *testing.T) callerBuilt) {
	t.Helper()
	cannot := func(guard, why string) {
		rec.cannot(mount.name(), sidebyside.Unmade{Kind: sidebyside.KindGuard, Detail: guard, Reason: why})
	}
	if mount.method == http.MethodGet {
		cannot("", "a read writes nothing")
		return
	}
	guards := sidebyside.GuardsOf(template, declaredBodies(mount)...)
	if len(guards) == 0 {
		cannot("", "it declares no member that names a state its caller read")
		return
	}
	at := mount.unversioned()
	for _, name := range guards {
		if why := sideBySideUnguarding[at+" "+name]; why != "" {
			cannot(name, why)
			continue
		}
		reads := sideBySideGuards[name]
		k := slices.IndexFunc(reads, func(guard sideBySideGuard) bool { return slices.Contains(guard.at, at) })
		if k < 0 {
			cannot(name, "a gap: the recorder has no read of what it names")
			continue
		}
		for _, stale := range []bool{false, true} {
			rec.guard(t, w, mount, valid, name, reads[k], stale, build)
		}
	}
}

func (rec *sideBySideRecording) guard(t *testing.T, w *callerWorld, mount callerMount, as capturedCaller, name string, guard sideBySideGuard, stale bool, build func(t *testing.T) callerBuilt) {
	t.Helper()
	rec.kind, rec.detail = sidebyside.KindGuard, name+sidebyside.GuardHeld
	if stale {
		rec.detail = name + sidebyside.GuardStale
	}
	if guard.caller != "" {
		as = sideBySideCaller(t, guard.caller)
	}
	rec.setup(as.id)
	g := &guarding{w: w, mount: mount, as: as, built: build(t)}
	if strings.HasPrefix(as.id, "personal-") || as.id == "shared" {
		g.built.send = g.built.send.withBearerActor(w.session)
	}
	guard.ready(t, g)
	members := guard.read(t, g)
	if stale {
		guard.later(t, g)
	}
	if g.last != nil {
		g.last(t)
	}
	g.changes(t, func(valid sidebyside.Template) sidebyside.Template {
		if g.body != nil {
			encoded, err := json.Marshal(g.body)
			if err != nil {
				t.Fatalf("encode the body of a guarded write: %v", err)
			}
			valid.Body, valid.Type = encoded, "application/json"
		}
		if tag, isTag := members[sidebyside.GuardIfMatch].(string); isTag {
			valid.Header.Set(sidebyside.GuardIfMatch, tag)
			return valid
		}
		return valid.WithMembers(members)
	})
	selected, bound := w.forCaller(t, mount, as)
	presented := as.present(t, selected, g.built.send.rekeyed(), g.built.target)
	rec.sends(as.id)
	selected.send(t, bound, presented)
}

// The two halves of a guard differ in one thing: whether another write came between the read and the write.
// A guard with the read taken out, or with no later write, fails here.
func TestTheRecorderGuardsAWriteByWhatItJustRead(t *testing.T) {
	t.Parallel()
	const (
		edits, uploads, rebuilds = "POST /api/v2/artifacts/{id}/edits", "POST /api/v2/projects/{key}/artifacts", "POST /api/v1/artifacts/{id}/rebuild"
		answers, asks            = "POST /api/v1/asks/{id}/answer", "PATCH /api/v1/asks/{id}"
		moves, comments          = "POST /api/v2/issues/{key}/status-writes", "PUT /api/v2/comments/{id}/body"
		controllers, retracts    = "PUT /api/v2/projects/{key}/controller", "POST /api/v1/results/{id}/retract"
		deliveries               = "PUT /api/v2/issues/{key}/plans/{id}"
	)
	w := newCallerWrites(t, callerServer{}, newServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	lines, unmade := recordMounts(t, w, []string{edits, uploads, rebuilds, answers, asks, moves, comments, controllers, retracts, deliveries},
		func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
			build := w.builds(request(t, w, mount))
			rec.guarded(t, w, mount, sideBySideCaller(t, "cookie"), sideBySideTemplate(t, build(t).send), build)
		})
	got := map[string]string{}
	for _, line := range lines {
		if line.Sent() && line.Setup == 0 {
			got[line.Mount+": "+line.Detail] = fmt.Sprint(line.Answer.Status)
		}
	}
	for _, missing := range unmade {
		got[missing.Mount+": "+missing.Detail] = missing.Reason
	}
	for at, refused := range map[string]int{
		edits + ": precondition.document":   http.StatusConflict,
		edits + ": precondition.blocks":     http.StatusConflict,
		edits + ": delete_count":            http.StatusConflict,
		uploads + ": precondition.document": http.StatusConflict,
		uploads + ": delete_count":          http.StatusConflict,
		rebuilds + ": delete_count":         http.StatusConflict,
		asks + ": delete_count":             http.StatusConflict,
		answers + ": expected_edited_at":    http.StatusConflict,
		answers + ": expected_answer_at":    http.StatusConflict,
		moves + ": expected_sequence":       http.StatusConflict,
		comments + ": If-Match":             http.StatusConflict,
		// An older publication changes nothing and is answered with the newer one.
		controllers + ": revision": http.StatusOK,
	} {
		if held := got[at+sidebyside.GuardHeld]; !strings.HasPrefix(held, "2") {
			t.Errorf("%s: a write that names what was just read is answered %q, want a 2xx", at, held)
		}
		if stale := got[at+sidebyside.GuardStale]; stale != fmt.Sprint(refused) {
			t.Errorf("%s: a write that names what another write changed is answered %q, want %d", at, stale, refused)
		}
	}
	if why := got[retracts+": "]; why != "it declares no member that names a state its caller read" {
		t.Errorf("%s: %q, want that it declares no guard", retracts, why)
	}
	if why := got[deliveries+": version"]; !strings.HasPrefix(why, "a gap: ") {
		t.Errorf("%s: its guard with no read says %q, want a gap", deliveries, why)
	}
}

func TestTheRecorderReadsTheRemainingWriteGuards(t *testing.T) {
	t.Parallel()
	const close = "POST /api/v2/issues/{key}/close"
	const review = "PUT /api/v2/going-runs/{id}/plan-review"
	const plans = "PUT /api/v2/issues/{key}/plans/{id}"
	const launch = "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}"
	w := newCallerWrites(t, callerServer{}, newServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	lines, unmade := recordMounts(t, w, []string{close, review, plans, launch},
		func(t *testing.T, rec *sideBySideRecording, mount callerMount, request callerRequest) {
			build := w.builds(request(t, w, mount))
			rec.guarded(t, w, mount, sideBySideCaller(t, "cookie"), sideBySideTemplate(t, build(t).send), build)
		})
	got := map[string]int{}
	codes := map[string]string{}
	for _, line := range lines {
		if line.Sent() && line.Setup == 0 {
			got[line.Mount+": "+line.Detail] = line.Answer.Status
			t.Logf("%s: %s %s body=%s: %d %s", line.Detail, line.Method, line.Target, line.Body, line.Answer.Status, line.Answer.Body)
			if strings.HasSuffix(line.Detail, sidebyside.GuardStale) {
				var answer struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(line.Answer.Body, &answer); err != nil {
					t.Errorf("%s: read the refusal: %v", line.Mount, err)
				}
				codes[line.Mount+": "+line.Detail] = answer.Code
			}
		}
	}
	for _, missing := range unmade {
		t.Logf("%s %s: %s", missing.Mount, missing.Detail, missing.Reason)
	}
	for at, code := range map[string]string{
		close + ": expected_revision":   "CLOSE_REVISION_STALE",
		review + ": version":            "GOING_PLAN_CHANGED",
		plans + ": previous_version":    "RUN_REPORT_CONFLICT",
		launch + ": readiness_revision": "RUN_REPORT_CONFLICT",
	} {
		if held := got[at+sidebyside.GuardHeld]; held/100 != 2 {
			t.Errorf("%s: held answered %d, want 2xx", at, held)
		}
		if stale := got[at+sidebyside.GuardStale]; stale != http.StatusConflict {
			t.Errorf("%s: stale answered %d, want 409 %s", at, stale, code)
		}
		if actual := codes[at+sidebyside.GuardStale]; actual != code {
			t.Errorf("%s: stale code is %q, want %q", at, actual, code)
		}
	}
}

func TestTheListNamesTheOptionalPartsOfARequest(t *testing.T) {
	t.Parallel()
	const edits, comments, uploads = "POST /api/v1/artifacts/{id}/edits", "GET /api/v2/issues/{key}/comments", "POST /api/v1/projects/{key}/artifacts"
	optional := map[string][]string{}
	for _, mount := range callerMounts(t) {
		optional[mount.name()] = sideBySideOptional(mount)
	}
	for mount, parts := range map[string][]string{
		edits:    {"body delete_count", "body precondition.blocks.token", "body precondition.document", "header Idempotency-Key", "query session"},
		comments: {"query limit", "query session"},
		uploads:  {"body content"},
	} {
		for _, part := range parts {
			if !slices.Contains(optional[mount], part) {
				t.Errorf("%s: the optional parts %q hold no %q", mount, optional[mount], part)
			}
		}
	}
	if slices.Contains(optional[uploads], "body name") {
		t.Errorf("%s: the required member name is listed as optional", uploads)
	}
}
