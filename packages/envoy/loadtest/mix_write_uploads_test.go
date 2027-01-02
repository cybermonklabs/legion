package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	dayNote  = "# Drain notes\n\nThe queue drains *before* the deploy.\n\n| lane | size |\n| --- | --- |\n| slow | 3 |\n"
	dayPlan2 = "# Plan\n\nTwo tasks now.\n"
	dayPlan3 = "# Plan\n\nTwo tasks now.\n\nAnd a third.\n"
	dayBytes = 2345
)

func dayOfUploads(t *testing.T) targetCopy {
	t.Helper()
	c := writeTargetCopy(t)
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	for _, up := range [][2]string{{"notes.md", dayNote}, {"plan.md", dayPlan2}, {"plan.md", dayPlan3}} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/artifacts", "", map[string]any{"name": up[0], "content": up[1], "actor": writer})
	}
	uploadDayFile(t, c.handler, "/api/v1/issues/ED-2/artifacts")
	return c
}

func uploadDayFile(t *testing.T, handler http.Handler, path string) {
	t.Helper()
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("name", "drain.log")
	part, err := mw.CreatePart(textproto.MIMEHeader{"Content-Disposition": {multipart.FileContentDisposition("file", "drain.log")}, "Content-Type": {"text/x-log"}})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(bytes.Repeat([]byte("drain\n"), dayBytes)[:dayBytes])
	_ = mw.Close()
	request := httptest.NewRequest(http.MethodPost, path, &form)
	request.Header.Set("Content-Type", mw.FormDataContentType())
	request.Header.Set("X-Dispatch-User", "alice")
	answer := httptest.NewRecorder()
	if handler.ServeHTTP(answer, request); answer.Code != http.StatusCreated {
		t.Fatalf("the day's file was answered %d: %s", answer.Code, answer.Body.String())
	}
}

// Each kind of the day's uploads is sent and lands as that kind: a file of a day's file's size,
// holding words where the day's held text; a new document with the text of a new document of the
// day; and a new version of a document of the day, holding the text beside its newest one.
func TestTheReplaySendsEachKindOfTheDaysUploads(t *testing.T) {
	t.Parallel()
	c := dayOfUploads(t)
	form, err := versions.ReadForm(context.Background(), c.database.Pool)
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
		tag := markerTag(d.nonce, req.marker)
		if status := c.send(t, mr, req); status != http.StatusCreated {
			t.Fatalf("the upload %#v on %s was answered %d, want 201", req.body, req.path, status)
		}
		if version, ok := req.body.(*mixNewVersion); ok {
			seen[mixKindNewVersion]++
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

func TestANewVersionNamesTheVersionThatItReplaces(t *testing.T) {
	t.Parallel()
	c := dayOfUploads(t)
	type upload struct {
		replaces string
		status   int
	}
	var uploads []upload
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		form := r.Clone(r.Context())
		form.Body = io.NopCloser(bytes.NewReader(body))
		var named model.EditPrecondition
		if err := json.Unmarshal([]byte(form.FormValue("precondition")), &named); err != nil {
			t.Errorf("the upload names no version that it replaces: %v", err)
		}
		answer := httptest.NewRecorder()
		c.handler.ServeHTTP(answer, r)
		uploads = append(uploads, upload{named.Document, answer.Code})
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	t.Cleanup(c.server.Close)
	mr, d := c.weighed(t, accesslog.KindSharedToken, mixIssueUploadRoute)
	r := rand.New(rand.NewPCG(4, 6))
	next := func() (mixRequest, *mixNewVersion) {
		for range 200 {
			if req, ok := d.draw(r); ok {
				if version, ok := req.body.(*mixNewVersion); ok {
					return req, version
				}
			}
		}
		t.Fatal("200 draws named no new version of a document")
		return mixRequest{}, nil
	}

	req, version := next()
	if status := c.send(t, mr, req); status != http.StatusCreated || len(uploads) != 1 || version.repeated {
		t.Fatalf("the new version was answered %d after the uploads %+v, want one that the server takes", status, uploads)
	}

	req, version = next()
	slot := version.walks.hold(context.Background(), version.id)
	slot.token = uploads[0].replaces
	slot.mu.Unlock()
	if status := c.send(t, mr, req); status != http.StatusCreated {
		t.Fatalf("the new version that first names an older one was answered %d, want 201 for its repetition", status)
	}
	if len(uploads) != 3 || uploads[1].replaces != uploads[0].replaces || uploads[1].status/100 != 4 || uploads[2].replaces == uploads[1].replaces {
		t.Errorf("the uploads are %+v, want the older version refused and then the one that stands", uploads)
	}
	if got := mr.record(nil, nil, nil, mixSocketCounts{}).Uploads; got.Sent != 2 || got.Repeated != 1 {
		t.Errorf("the run counts %d uploads and %d repeated ones, want 2 and 1", got.Sent, got.Repeated)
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
