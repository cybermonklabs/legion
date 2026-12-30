//go:build testhooks

package asks_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// picture is an uploaded image as an ask names it.
type picture struct {
	Name string `json:"name"`
	Ref  string `json:"ref"`
}

// pictureRig is an issue whose asks carry pictures.
type pictureRig struct {
	handler  http.Handler
	database *store.Store
	key      string
}

func newPictureRig(t *testing.T, title string) pictureRig {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", title, "A spec")
	return pictureRig{handler: handler, database: database, key: issue.Key}
}

func pictureAddress(owner string, uploaded apitest.UploadedArtifact) string {
	return "dispatch://" + owner + "/artifact/" + uploaded.Artifact.Slug + "@v" + strconv.Itoa(uploaded.Version.Number)
}

// upload stores an image under name on the issue, and names it by the address its answer gives.
func (rig pictureRig) upload(t *testing.T, name string) picture {
	t.Helper()
	return picture{Name: name, Ref: pictureAddress(rig.key, apitest.UploadImage(t, rig.handler, rig.key, name, name))}
}

// planned is the preflight's description of the upload that upload sends for name.
func plannedUpload(name string) map[string]any {
	content := apitest.PngBytes(name)
	return map[string]any{"name": name, "size": len(content), "mime": "image/png", "header": base64.StdEncoding.EncodeToString(content)}
}

// retireDocument stores a document named name on the issue and retires it, which leaves its slug
// taken.
func (rig pictureRig) retireDocument(t *testing.T, name string) model.Artifact {
	t.Helper()
	document := testserver.UploadIssueDocument(t, rig.handler, rig.key, name, "# Ridge survey\n")
	apitest.RetireTestDocument(t, rig.database, document.ID)
	return document
}

// otherIssue opens one more issue in the rig's project and answers its key.
func (rig pictureRig) otherIssue(t *testing.T, title string) string {
	t.Helper()
	created := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": title, "spec": "Another spec",
	}, "alice")
	apitest.RequireTaken(t, "open the issue "+title, created, http.StatusCreated)
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

// askOn opens a session's ask on the issue key from body, on /api/v1, and answers its id.
func (rig pictureRig) askOn(t *testing.T, key string, body map[string]any) string {
	t.Helper()
	body["actor"] = apitest.SessionActor()
	created := apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", body)
	apitest.RequireTaken(t, "open the ask", created, http.StatusCreated)
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

// ask opens the session's ask with question and pictures on the rig's issue.
func (rig pictureRig) ask(t *testing.T, question string, pictures ...picture) string {
	t.Helper()
	body := map[string]any{"question": question}
	if len(pictures) > 0 {
		body["pictures"] = pictures
	}
	return rig.askOn(t, rig.key, body)
}

// edit rewords the session's ask on /api/v1.
func (rig pictureRig) edit(t *testing.T, askID string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["actor"] = apitest.SessionActor()
	return apitest.SessionRequest(t, rig.handler, http.MethodPatch, "/api/v1/asks/"+askID, body)
}

// storedWith is the question that Dispatch stores for a new ask of question with pictures.
func (rig pictureRig) storedWith(t *testing.T, question string, pictures ...picture) string {
	t.Helper()
	return storedQuestion(t, rig.database, rig.ask(t, question, pictures...))
}

// paragraphOf is the paragraph of picture lines that Dispatch stores after a new ask's question.
func (rig pictureRig) paragraphOf(t *testing.T, pictures ...picture) string {
	t.Helper()
	const probe = "Which picture is shown?"
	stored := rig.storedWith(t, probe, pictures...)
	paragraph, found := strings.CutPrefix(stored, probe+"\n\n")
	if !found {
		t.Fatalf("the probe ask stores %q, want its question and then its pictures", stored)
	}
	for _, each := range pictures {
		if !strings.Contains(paragraph, "("+each.Ref+")") {
			t.Fatalf("the probe ask's pictures %q do not show %s", paragraph, each.Ref)
		}
	}
	return paragraph
}

func storedQuestion(t *testing.T, database *store.Store, askID string) string {
	t.Helper()
	var question string
	if err := database.Pool.QueryRow(t.Context(), `select question from asks where id = $1`, askID).Scan(&question); err != nil {
		t.Fatalf("read the question of ask %s: %v", askID, err)
	}
	return question
}

func (rig pictureRig) preflight(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.key+"/asks/preflight", body, "alice")
}

func (rig pictureRig) create(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.key+"/asks", body, "alice")
}

func (rig pictureRig) asksShowing(t *testing.T, address string) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.database, `select count(*) from asks where issue_key = $1 and strpos(question, $2) > 0`, rig.key, "("+address+")")
}

func requireNoContent(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("%s: status=%d body=%s, want 204 with no body", what, response.Code, response.Body.String())
	}
}

// refusedAlike holds got to the refusal that want answered: the same status and code.
func refusedAlike(t *testing.T, what string, got, want *httptest.ResponseRecorder) {
	t.Helper()
	if want.Code < 400 || want.Code >= 500 {
		t.Fatalf("%s: the request compared with answered %d %s, want a refusal", what, want.Code, want.Body.String())
	}
	if got.Code != want.Code {
		t.Fatalf("%s: status=%d body=%s, want %d as %s", what, got.Code, got.Body.String(), want.Code, want.Body.String())
	}
	gotCode, _ := testserver.RefusalOf(t, got)
	wantCode, _ := testserver.RefusalOf(t, want)
	if gotCode != wantCode {
		t.Fatalf("%s: refused %s (%s), want %s (%s)", what, gotCode, got.Body.String(), wantCode, want.Body.String())
	}
}

// A retired document keeps its slug taken. The preflight gives the planned upload the slug the
// upload then gets, so it passes, and the create that names the upload's address is taken.
func TestACreatePreflightPlansTheSlugARetiredDocumentLeavesTaken(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A retired slug before a picture")
	retired := rig.retireDocument(t, "Ridge PNG")
	const question = "Which ridge survey wins?"

	requireNoContent(t, "the preflight of an upload whose slug a retired document holds",
		rig.preflight(t, map[string]any{"question": question, "uploads": []any{plannedUpload("ridge.png")}}))

	uploaded := apitest.UploadImage(t, rig.handler, rig.key, "ridge.png", "ridge.png")
	if uploaded.Artifact.Slug != retired.Slug+"-2" || uploaded.Version.Number != 1 {
		t.Fatalf("the upload of ridge.png got %s@v%d, want %s-2@v1, past the retired document's slug",
			uploaded.Artifact.Slug, uploaded.Version.Number, retired.Slug)
	}
	address := pictureAddress(rig.key, uploaded)
	apitest.RequireTaken(t, "create the ask with the uploaded picture", rig.create(t, map[string]any{
		"question": question, "pictures": []picture{{Name: "ridge.png", Ref: address}},
	}), http.StatusCreated)
	if shown := rig.asksShowing(t, address); shown != 1 {
		t.Fatalf("%d asks show %s, want the one created with it", shown, address)
	}
}

// An upload name that the upload route refuses is refused by the preflight with the same answer,
// and neither stores an artifact.
func TestACreatePreflightRefusesAnUploadNameAsTheUploadRouteDoes(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A retired name before a picture")
	rig.retireDocument(t, "notes.md")
	countArtifacts := func() int64 {
		return apitest.CountRows(t, rig.database, `select count(*) from artifacts where issue_key = $1`, rig.key)
	}
	before := countArtifacts()

	checked := rig.preflight(t, map[string]any{"question": "Which notes count?", "uploads": []any{plannedUpload("notes.md")}})
	uploaded := apitest.MultipartRequest(t, rig.handler, "/api/v2/issues/"+rig.key+"/artifacts",
		map[string]string{"name": "notes.md"}, "notes.md", "image/png", apitest.PngBytes("notes.md"), "alice")
	refusedAlike(t, "the preflight of an upload named as the retired notes.md", checked, uploaded)
	if after := countArtifacts(); after != before {
		t.Fatalf("the issue holds %d artifacts after the refusals, want the %d it held", after, before)
	}
}

// The wording is padded to the cap with the picture line of the retired document's slug. The upload
// gets a longer slug, so only the picture line it gets crosses the cap: the preflight refuses the
// wording as the create naming the uploaded picture does, and with the padding shorter by the
// difference both are taken.
func TestTheCombinedWordingCapCountsThePictureLineTheUploadGets(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A picture line at the cap")
	retired := rig.retireDocument(t, "Ridge PNG")
	const question, label = "Which ridge survey wins?", "Ship"
	guessed := rig.storedWith(t, question, picture{Name: "ridge.png", Ref: "dispatch://" + rig.key + "/artifact/" + retired.Slug + "@v1"})
	padding := contracts.DispatchEventBodyMax - text.Units16(guessed) - text.Units16(label)
	if padding <= 0 {
		t.Fatalf("the question with its picture takes %d units, want room under the cap of %d", text.Units16(guessed), contracts.DispatchEventBodyMax)
	}
	wording := func(description string) map[string]any {
		return map[string]any{"question": question, "options": []map[string]string{{"label": label, "description": description}}}
	}
	description := strings.Repeat("d", padding)

	atTheCap := wording(description)
	atTheCap["uploads"] = []any{plannedUpload("ridge.png")}
	checked := rig.preflight(t, atTheCap)

	ridge := rig.upload(t, "ridge.png")
	assigned := rig.storedWith(t, question, ridge)
	extra := text.Units16(assigned) - text.Units16(guessed)
	if extra <= 0 {
		t.Fatalf("the uploaded picture %s takes %d more units than the slug of the retired document, want more", ridge.Ref, extra)
	}
	created := wording(description)
	created["pictures"] = []picture{ridge}
	refused := rig.create(t, created)
	testserver.AssertCapExceeded(t, "the create at the cap with the uploaded picture", refused, "question and options",
		contracts.DispatchEventBodyMax+extra, contracts.DispatchEventBodyMax, "")
	testserver.AssertCapExceeded(t, "the preflight at the cap", checked, "question and options",
		contracts.DispatchEventBodyMax+extra, contracts.DispatchEventBodyMax, "")
	refusedAlike(t, "the preflight at the cap", checked, refused)

	shorter := description[:len(description)-extra]
	underTheCap := wording(shorter)
	underTheCap["uploads"] = []any{plannedUpload("ridge.png")}
	requireNoContent(t, "the preflight under the cap", rig.preflight(t, underTheCap))
	taken := wording(shorter)
	taken["pictures"] = []picture{ridge}
	apitest.RequireTaken(t, "the create under the cap", rig.create(t, taken), http.StatusCreated)
}
