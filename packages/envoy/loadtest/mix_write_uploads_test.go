package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	dayNote  = "# Drain notes\n\nThe queue drains *before* the deploy.\n\n| lane | size |\n| --- | --- |\n| slow | 3 |\n"
	dayPlan2 = "# Plan\n\nTwo tasks now.\n"
	dayPlan3 = "# Plan\n\nTwo tasks now.\n\nAnd a third.\n"
	dayBytes = 2345
)

func documentTokenOf(t *testing.T, handler http.Handler, id string) string {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/"+id+"/text", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	var read struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &read); answer.Code != http.StatusOK || err != nil || read.Token == "" {
		t.Fatalf("the read of document %s was answered %d %s (%v), want its token", id, answer.Code, answer.Body, err)
	}
	return read.Token
}

func uploadTexts(t *testing.T, handler http.Handler, path, replaced, name, session string, texts ...string) (id string) {
	t.Helper()
	id = replaced
	person := ""
	if session == "" {
		person = "alice"
	}
	for _, text := range texts {
		body := mixActor(map[string]any{"name": name, "content": text}, session)
		if id != "" {
			body["precondition"] = model.EditPrecondition{Document: documentTokenOf(t, handler, id)}
		}
		var made struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if answer := editTestOK(t, handler, http.MethodPost, path, person, body); json.Unmarshal(answer, &made) != nil || made.Artifact.ID == "" {
			t.Fatalf("the upload of %s on %s was answered %s, want its document", name, path, answer)
		}
		id = made.Artifact.ID
	}
	return id
}

func dayOfUploads(t *testing.T) targetCopy {
	t.Helper()
	c := writeTargetCopy(t)
	const path, writer = "/api/v1/issues/ED-1/artifacts", "ses-writer"
	uploadTexts(t, c.handler, path, "", "notes.md", writer, dayNote)
	uploadTexts(t, c.handler, path, c.document(t, "ED-1", "plan.md"), "plan.md", writer, dayPlan2, dayPlan3)
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("name", "drain.log")
	part, err := mw.CreatePart(textproto.MIMEHeader{"Content-Disposition": {multipart.FileContentDisposition("file", "drain.log")}, "Content-Type": {"text/x-log"}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(bytes.Repeat([]byte("drain\n"), dayBytes)[:dayBytes])
	_ = mw.Close()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/ED-2/artifacts", &form)
	request.Header.Set("Content-Type", mw.FormDataContentType())
	request.Header.Set("X-Dispatch-User", "alice")
	answer := httptest.NewRecorder()
	if c.handler.ServeHTTP(answer, request); answer.Code != http.StatusCreated {
		t.Fatalf("the day's file was answered %d: %s", answer.Code, answer.Body.String())
	}
	return c
}

// Each kind of the day's uploads is sent and lands as that kind: a file of a day's file's size,
// holding words where the day's held text; a new document with the text of a new document of the
// day; and a new version of a document of the day, holding the text beside its newest one.
func TestTheReplaySendsEachKindOfTheDaysUploads(t *testing.T) {
	t.Parallel()
	c := dayOfUploads(t)
	form, err := versionForm(context.Background(), c.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	mr, d := c.weighed(t, accesslog.KindSharedToken, mixIssueUploadRoute)
	plan := c.document(t, "ED-1", "plan.md")
	texts := []string{"# Plan\n\nOne task.\n", dayPlan2, dayPlan3}
	r := rand.New(rand.NewPCG(4, 6))
	seen := map[string]int{}
	for i := 0; i < 200 && (len(seen) < 3 || seen[mixKindNewVersion] < 4); i++ {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("draw %d of %s named no issue", i+1, mixIssueUploadRoute)
		}
		number, newest := newestVersion(t, c.database.Pool, plan)
		tag, token := markerTag(d.nonce, req.marker), documentTokenOf(t, c.handler, plan)
		if status := c.send(t, mr, req); status != http.StatusCreated {
			t.Fatalf("the upload %#v on %s was answered %d, want 201", req.body, req.path, status)
		}
		if version, ok := req.body.(*mixNewVersion); ok {
			seen[mixKindNewVersion]++
			if version.upload.Replaces != token || version.repeated {
				t.Fatalf("the new version names the token %q of its document and was sent again: %t; want the server's %q and one request", version.upload.Replaces, version.repeated, token)
			}
			after, now := newestVersion(t, c.database.Pool, plan)
			at, was := slices.IndexFunc(texts, func(text string) bool { return sameText(text, now) }), slices.IndexFunc(texts, func(text string) bool { return sameText(text, newest) })
			if after != number+1 || at < 0 || (at-was != 1 && was-at != 1) {
				t.Fatalf("the new version moved %s from version %d of text %d to version %d of text %d, want the next version with the text beside it", version.upload.Name, number, was, after, at)
			}
			if summary := c.value(t, `select coalesce(summary, '') from artifact_versions where artifact_id = $1::uuid and number = $2`, plan, after); summary != tag {
				t.Fatalf("the new version's summary is %q, want the marker %q", summary, tag)
			}
			if req.eventType() != evArtifactVersion {
				t.Fatalf("the new version is looked for among %s events, want %s", req.eventType(), evArtifactVersion)
			}
			continue
		}
		kind := c.value(t, `select kind from artifacts where name like $1 || '%'`, tag)
		if kind == "doc" {
			seen[mixKindNewDocument]++
			text := c.value(t, `select `+form.TextOf("v")+` from artifact_versions v join artifacts a on a.id = v.artifact_id where a.name like $1 || '%'`, tag)
			if !sameText(text, dayNote) && !sameText(text, texts[0]) {
				t.Fatalf("the new document holds %q, want the first text of a new document of the day", text)
			}
			continue
		}
		seen[mixKindFile]++
		if got := c.value(t, `select v.size || ' ' || v.mime from artifact_versions v join artifacts a on a.id = v.artifact_id where a.name like $1 || '%'`, tag); got != "2345 "+mixWordsType {
			t.Fatalf("the uploaded file is %q, want the day's %d bytes of text", got, dayBytes)
		}
	}
	if len(seen) != 3 {
		t.Fatalf("200 draws sent the kinds %v, want a file, a new document and a new version", seen)
	}
	record := newMixRun(d.s, log.New(io.Discard, "", 0)).record(nil, nil, nil, mixSocketCounts{})
	days := map[string]int64{}
	for _, kind := range record.WriteKinds[mixIssueUploadRoute] {
		days[kind.Kind] = kind.Day
	}
	if days[mixKindFile] != 1 || days[mixKindNewDocument] != 2 || days[mixKindNewVersion] != 3 {
		t.Errorf("the record holds the day's uploads %v, want 1 file, 2 new documents and the 3 later versions, as the mix holds no edit", days)
	}
}

func TestAnUploadOverADocumentThatChangedIsSentAgainOnceWithItsNewToken(t *testing.T) {
	t.Parallel()
	h := writeEditHistory(t, 0, "# Spec\n\nThe service reads the queue.\n\nIt keeps no state.\n", []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}})
	const path = "/api/v1/issues/ED-2/artifacts"
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			requests.Add(1)
		}
		h.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	s := &mixSetup{edits: newMixEditWalks(h.url)}
	t.Cleanup(s.edits.close)
	mr, a := newMixRun(s, newLogger("test", io.Discard)), newAPI(server.URL, mixAgentToken, 1)
	name := copyValue(t, h.database, `select name from artifacts where id = $1::uuid`, h.doc)
	upload := func(marker int64) {
		t.Helper()
		before, _ := newestVersion(t, h.database.Pool, h.doc)
		recs := newCollector[reqRec](1)
		mr.send(t.Context(), a, mixRequest{method: http.MethodPost, path: path, caller: accesslog.KindSession, credential: accesslog.KindSharedToken, marker: marker,
			entry: &mixEntry{Name: mixIssueUploadRoute, Method: http.MethodPost, Route: "/api/v1/issues/{key}/artifacts", Kind: kindWrite},
			body: &mixNewVersion{walks: s.edits, id: h.doc, unsent: func() { t.Error("the new version was not sent") },
				upload: mixUpload{Name: name, Type: mixMarkdownType, Summary: markerTag(7159, marker), Actor: sessionActor(traceSession)}}}, true, &requestLoad{recs: recs})
		if sent := recs.snapshot(); len(sent) != 1 || sent[0].status != http.StatusCreated {
			t.Fatalf("upload %d was recorded as %+v, want one answer of 201", marker, sent)
		}
		if after, _ := newestVersion(t, h.database.Pool, h.doc); after != before+1 {
			t.Fatalf("upload %d left version %d after %d, want the next one", marker, after, before)
		}
	}

	if status := h.replay(t, s, h.replayed(t, s, 1)); status != http.StatusOK || s.edits.slot(h.doc).token != documentTokenOf(t, h.handler, h.doc) {
		t.Fatalf("UNKNOWN: the replayed edit was answered %d and left the token %q, want 200 and the document's", status, s.edits.slot(h.doc).token)
	}
	editTestOK(t, h.handler, http.MethodPost, "/api/v1/artifacts/"+h.doc+"/edits", "alice", map[string]any{"ops": []map[string]any{{"op": "replace", "find": "no state", "with": "one lock"}}})
	upload(2)
	if requests.Load() != 2 || mr.uploadsRepeated.Load() != 1 {
		t.Errorf("an upload over a document that changed took %d requests and counts %d repeats, want 2 and 1", requests.Load(), mr.uploadsRepeated.Load())
	}
	upload(3)
	if requests.Load() != 3 || mr.uploadsRepeated.Load() != 1 {
		t.Errorf("with the next upload the server got %d requests and the run counts %d repeats, want 3 and 1", requests.Load(), mr.uploadsRepeated.Load())
	}
	if got := s.uploadCounts(mr.uploads.Load(), mr.uploadBytes.Load(), mr.uploadsRepeated.Load()); got.Sent != 2 || got.Repeated != 1 {
		t.Errorf("the record counts the uploads as %+v, want 2 sent and 1 of them repeated", got)
	}
}

// An edit and an upload each write a version of a document, so the uploads' part of the day's
// versions is what the mix's edits for each upload leave.
func TestTheDaysNewVersionsAreThoseThatEditsLeave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		versions, others int64
		edits            float64
		want             int64
	}{{300, 100, 1, 100}, {300, 100, 0, 300}, {50, 100, 1, 0}} {
		if got := mixUploadedVersions(tc.versions, tc.others, tc.edits); got != tc.want {
			t.Errorf("%d versions beside %d other uploads at %g edits an upload leave %d uploaded, want %d", tc.versions, tc.others, tc.edits, got, tc.want)
		}
	}
	s := &mixSetup{doc: mixDocument{Routes: []mixRoute{
		{Method: http.MethodPost, Route: "/api/v1/artifacts/{id}/edits", RequestsPerDay: 200, Statuses: map[string]float64{"2xx": 50, "4xx": 50}},
		{Method: http.MethodPost, Route: "/api/v1/issues/{key}/artifacts", RequestsPerDay: 150, Statuses: map[string]float64{"2xx": 10}},
		{Method: http.MethodPost, Route: "/api/v1/projects/{key}/artifacts", RequestsPerDay: 50, Statuses: map[string]float64{"2xx": 10}}}}}
	if got := s.editsPerUpload(); !within(got, 0.5, 1e-9) {
		t.Errorf("100 accepted edits beside 200 accepted uploads are %g an upload, want 0.5", got)
	}
}

func TestANewVersionKeepsTheAsksThatItsDocumentHolds(t *testing.T) {
	t.Parallel()
	with, without := "# Spec\n\n"+editAskBlock+"\n", "# Spec\n\nNo question.\n"
	for _, tc := range []struct {
		name  string
		asked []string
		body  mixEditBody
		want  bool
	}{
		{"it drops the ask", []string{"retry-limit"}, mixEditBody{source: with, target: without}, false},
		{"it adds the ask", []string{"retry-limit"}, mixEditBody{source: without, target: with}, true},
		{"no ask is open or answered", nil, mixEditBody{source: with, target: without}, true},
	} {
		if keeps, err := keepsAsks(tc.asked, tc.body); err != nil || keeps != tc.want {
			t.Errorf("%s: a new version may be sent %t (%v), want %t", tc.name, keeps, err, tc.want)
		}
	}
}

// The replay uploads as a new document no text that the server would refuse there.
func TestANewDocumentTakesATextThatStandsAlone(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		dayNote:                            true,
		"# Spec\n\n" + editAskBlock + "\n": true,
		":::ask{#one urgency=\"nope\"}\nWhich?\n:::\n": false,
	} {
		if got := mixStandsAlone(text); got != want {
			t.Errorf("mixStandsAlone(%q) = %t, want %t", text, got, want)
		}
	}
}

func TestTheWalksThatUploadsKeepAreBounded(t *testing.T) {
	t.Parallel()
	ws := newMixEditWalks("")
	walk := func(n int) *mixEditSlot {
		return &mixEditSlot{read: true, walk: &mixEditWalk{texts: []string{strings.Repeat("x", n)}}}
	}
	small, large := walk(1000), walk(mixUploadWalkBytes)
	ws.keep(small)
	ws.keep(small)
	ws.keep(large)
	if small.walk == nil || large.walk != nil || large.read || ws.keptBytes.Load() != 1000 {
		t.Errorf("the walks keep %d bytes, the small one %t and the one past the bound %t; want 1000, true and false", ws.keptBytes.Load(), small.walk != nil, large.walk != nil)
	}
}

func TestAConversionTakesTheDocumentOfTheNearestSize(t *testing.T) {
	t.Parallel()
	texts := []string{"a", "bbbb", "cccccccccc"}
	for size, want := range map[int]string{0: "a", 2: "a", 3: "bbbb", 5: "bbbb", 8: "cccccccccc", 500: "cccccccccc"} {
		if got := nearestText(texts, size); got != want {
			t.Errorf("the text nearest %d bytes is %q, want %q", size, got, want)
		}
	}
	c := dayOfUploads(t)
	for _, mount := range []string{mixMarkdownRoute, mixFileMarkdownRoute} {
		mr, d := c.weighed(t, accesslog.KindSharedToken, mount)
		req, _ := d.draw(rand.New(rand.NewPCG(4, 6)))
		body, _ := req.body.(map[string]any)
		text, _ := body["markdown"].(string)
		if raw, ok := body["file"].([]byte); ok {
			text = string(raw)
		}
		if !strings.HasPrefix(text, markerTag(d.nonce, req.marker)+"\n\n# ") {
			t.Errorf("%s converts %q, want the marker and a document of the copy", mount, text)
		}
		if status := c.send(t, mr, req); status != http.StatusOK {
			t.Errorf("%s was answered %d, want 200", mount, status)
		}
	}
}

func TestTheFileStoreKeepsNoWordsThatItCanMakeAgain(t *testing.T) {
	t.Parallel()
	s := newStubFileStore(stubFileStoreOptions{holdBytes: 40}, log.New(io.Discard, "", 0))
	body := fileStoreWords(70000)
	upload := &stubFileStoreUploadData{key: "files/words", object: stubFileStoreObject{mime: "text/plain", body: slices.Clone(body)}}
	answer, _ := s.commitUpload(context.Background(), upload)
	held, ok := s.object("files/words")
	if answer.status != http.StatusOK || !ok || !bytes.Equal(held.body, body) || s.heldBytes != 0 {
		t.Fatalf("70000 bytes of words were answered %d and read back as %d bytes, with %d held; want 200, all of them and none held", answer.status, len(held.body), s.heldBytes)
	}
	if again, _ := s.commitUpload(context.Background(), upload); again.status != http.StatusPreconditionFailed {
		t.Errorf("the same words under the same key were answered %d, want 412", again.status)
	}
	if !bytes.Equal(fileStoreWords(500), body[:500]) {
		t.Error("the words of 500 bytes are no prefix of those of 70000")
	}
}
