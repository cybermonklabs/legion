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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

// plannedUpload is a dry run's description of the upload that upload sends for name.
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

func (rig pictureRig) dryRun(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.key+"/asks?dry_run=true", body, "alice")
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

// A retired document keeps its slug taken. The dry run gives the planned upload the slug the
// upload then gets, so it passes, and the create that names the upload's address is taken.
func TestACreateDryRunPlansTheSlugARetiredDocumentLeavesTaken(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A retired slug before a picture")
	retired := rig.retireDocument(t, "Ridge PNG")
	const question = "Which ridge survey wins?"

	apitest.RequireAskCompared(t, "the dry run of an upload whose slug a retired document holds",
		rig.dryRun(t, map[string]any{"question": question, "uploads": []any{plannedUpload("ridge.png")}}))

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

// An upload name that the upload route refuses is refused by the dry run with the same answer,
// and neither stores an artifact. The refused dry run compares nothing, so it leaves no row of a
// comparison, and a dry run that passes leaves its one.
func TestACreateDryRunRefusesAnUploadNameAsTheUploadRouteDoes(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A retired name before a picture")
	rig.retireDocument(t, "notes.md")
	countArtifacts := func() int64 {
		return apitest.CountRows(t, rig.database, `select count(*) from artifacts where issue_key = $1`, rig.key)
	}
	comparisons := func() int64 {
		return apitest.CountRows(t, rig.database, `select count(*) from near_copy_checks where kind = 'ask'`)
	}
	before := countArtifacts()

	checked := rig.dryRun(t, map[string]any{"question": "Which notes count?", "uploads": []any{plannedUpload("notes.md")}})
	uploaded := apitest.MultipartRequest(t, rig.handler, "/api/v2/issues/"+rig.key+"/artifacts",
		map[string]string{"name": "notes.md"}, "notes.md", "image/png", apitest.PngBytes("notes.md"), "alice")
	refusedAlike(t, "the dry run of an upload named as the retired notes.md", checked, uploaded)
	if after := countArtifacts(); after != before {
		t.Fatalf("the issue holds %d artifacts after the refusals, want the %d it held", after, before)
	}
	if compared := comparisons(); compared != 0 {
		t.Fatalf("the refused dry run left %d rows of a comparison, want none", compared)
	}
	apitest.RequireAskCompared(t, "the dry run of an upload the route takes",
		rig.dryRun(t, map[string]any{"question": "Which notes count?", "uploads": []any{plannedUpload("ridge.png")}}))
	if compared := comparisons(); compared != 1 {
		t.Fatalf("the dry run that passed left %d rows of a comparison, want its one", compared)
	}
}

// The wording is padded to the cap with the picture line of the retired document's slug. The upload
// gets a longer slug, so only the picture line it gets crosses the cap: the dry run refuses the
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
	checked := rig.dryRun(t, atTheCap)

	ridge := rig.upload(t, "ridge.png")
	assigned := rig.storedWith(t, question, ridge)
	extra := text.Units16(assigned) - text.Units16(guessed)
	if extra <= 0 {
		t.Fatalf("the uploaded picture %s takes %d more units than the slug of the retired document, want more", ridge.Ref, extra)
	}
	created := wording(description)
	created["pictures"] = []picture{ridge}
	refused := rig.create(t, created)
	refusedAlike(t, "the dry run at the cap", checked, refused)

	shorter := description[:len(description)-extra]
	underTheCap := wording(shorter)
	underTheCap["uploads"] = []any{plannedUpload("ridge.png")}
	apitest.RequireAskCompared(t, "the dry run under the cap", rig.dryRun(t, underTheCap))
	taken := wording(shorter)
	taken["pictures"] = []picture{ridge}
	apitest.RequireTaken(t, "the create under the cap", rig.create(t, taken), http.StatusCreated)
}

// The edit's dry run counts the picture line that a planned upload gets: the wording just under
// the cap passes without the upload and is refused with it.
func TestAnEditDryRunCountsThePictureLineAPlannedUploadGets(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "An edit at the cap")
	askID := rig.ask(t, "Which ridge?")
	const question, label = "Which ridge now?", "Ship"
	padding := contracts.DispatchEventBodyMax - text.Units16(question) - text.Units16(label) - 5
	body := func() map[string]any {
		return map[string]any{"question": question, "options": []map[string]string{{"label": label, "description": strings.Repeat("d", padding)}}, "actor": apitest.SessionActor()}
	}
	requireNoContent(t, "the edit's dry run without the upload", rig.dryRunEdit(t, askID, body()))
	withUpload := body()
	withUpload["uploads"] = []any{plannedUpload("ridge.png")}
	got := rig.dryRunEdit(t, askID, withUpload)
	if code, _ := testserver.RefusalOf(t, got); got.Code != http.StatusBadRequest || code != apicode.CapExceeded.Name() {
		t.Fatalf("the edit's dry run with an upload whose line crosses the cap answered %d %s, want 400 %s", got.Code, got.Body.String(), apicode.CapExceeded.Name())
	}
}

// An anchored create's dry run refuses a quote that the document lacks as the create does, and
// takes one that it holds.
func TestAnAnchoredCreateDryRunRefusesAMissingQuoteAsTheCreateDoes(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "An anchored dry run")
	body := func(quote string) map[string]any {
		return map[string]any{"question": "Which words?", "anchor": map[string]any{"artifact": "spec", "quote": quote}}
	}
	apitest.RequireAskCompared(t, "the dry run of a quote the spec holds", rig.dryRun(t, body("A spec")))
	created := rig.create(t, body("words no spec holds"))
	refusedAlike(t, "the dry run of a quote the spec lacks", rig.dryRun(t, body("words no spec holds")), created)
}

// A planned upload that no upload could match is refused before anything is planned, with the code
// of the case of a value that its member does not take, 400 INVALID_INPUT: a header that is not
// base64, one longer than 512 bytes or than the file, and a file that is no image.
func TestADryRunRefusesAnUploadItCannotPlan(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "Uploads refused")
	long := strings.Repeat("x", 600)
	for _, row := range []struct {
		name   string
		upload map[string]any
	}{
		{"a header that is not base64", map[string]any{"name": "ridge.png", "size": 64, "mime": "image/png", "header": "%%%"}},
		{"a header past 512 bytes", map[string]any{"name": "ridge.png", "size": len(long), "mime": "image/png", "header": base64.StdEncoding.EncodeToString([]byte(long))}},
		{"a header past the file", map[string]any{"name": "ridge.png", "size": 3, "mime": "image/png", "header": base64.StdEncoding.EncodeToString(apitest.PngBytes("ridge.png"))}},
		{"a file that is no image", map[string]any{"name": "notes.txt", "size": 5, "mime": "text/plain", "header": base64.StdEncoding.EncodeToString([]byte("notes"))}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			apitest.RequireAskCompared(t, "the dry run of a picture it can plan", rig.dryRun(t, map[string]any{"question": "Which ridge?", "uploads": []any{plannedUpload("ridge.png")}}))
			got := rig.dryRun(t, map[string]any{"question": "Which ridge?", "uploads": []any{row.upload}})
			if code, _ := testserver.RefusalOf(t, got); got.Code != http.StatusBadRequest || code != apicode.InvalidInput.Name() {
				t.Fatalf("the dry run answered %d %s, want 400 %s", got.Code, got.Body.String(), apicode.InvalidInput.Name())
			}
		})
	}
}

// A planned upload whose name the upload route refuses for what the name stands for, a document of
// another kind or an issue's role document, is a value that the upload's name does not take: the dry
// run answers it with the code of that case, 400 INVALID_INPUT, and a name past the bound of a new
// artifact's name with the code of a value past its bound, 400 CAP_EXCEEDED. The upload route keeps
// its own codes for each.
func TestADryRunAnswersARefusedUploadNameWithTheCodeOfItsCase(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "Upload names of their cases")
	testserver.UploadIssueDocument(t, rig.handler, rig.key, "Ridge notes", "# Ridge notes\n")
	content := apitest.PngBytes("ridge.png")
	for _, row := range []struct {
		name, upload, dryRun string
	}{
		{"Ridge notes", apicode.ArtifactKindMismatch.Name(), apicode.InvalidInput.Name()},
		{"plan.md", apicode.ArtifactRoleName.Name(), apicode.InvalidInput.Name()},
		{strings.Repeat("r", core.MaxNewArtifactNameBytesForTest+1), apicode.InvalidArtifact.Name(), apicode.CapExceeded.Name()},
	} {
		t.Run(row.upload, func(t *testing.T) {
			uploaded := apitest.MultipartRequest(t, rig.handler, "/api/v2/issues/"+rig.key+"/artifacts",
				map[string]string{"name": row.name}, "ridge.png", "image/png", content, "alice")
			if code, _ := testserver.RefusalOf(t, uploaded); uploaded.Code != http.StatusBadRequest || code != row.upload {
				t.Fatalf("the upload answered %d %s, want 400 %s", uploaded.Code, uploaded.Body.String(), row.upload)
			}
			upload := map[string]any{"name": row.name, "size": len(content), "mime": "image/png", "header": base64.StdEncoding.EncodeToString(content)}
			got := rig.dryRun(t, map[string]any{"question": "Which ridge?", "uploads": []any{upload}})
			if code, _ := testserver.RefusalOf(t, got); got.Code != http.StatusBadRequest || code != row.dryRun {
				t.Fatalf("the dry run answered %d %s, want 400 %s", got.Code, got.Body.String(), row.dryRun)
			}
		})
	}
}

// atTheCap is an ask's wording whose question, option and the picture lines that stored holds come
// to the cap, so that one more unit crosses it.
func atTheCap(t *testing.T, stored, question string) func(extra int) map[string]any {
	t.Helper()
	const label = "Ship"
	padding := contracts.DispatchEventBodyMax - text.Units16(stored) - text.Units16(label)
	if padding <= 0 {
		t.Fatalf("the question %q takes %d units, want room under the cap of %d", stored, text.Units16(stored), contracts.DispatchEventBodyMax)
	}
	return func(extra int) map[string]any {
		return map[string]any{"question": question, "options": []map[string]string{{"label": label, "description": strings.Repeat("d", padding+extra)}}}
	}
}

// A dry run plans each upload after those before it in the same request: a second upload whose
// name has the first's slug gets the next slug, as the uploads made one after the other do. The
// uploads are made on another issue whose key is as long, and the dry run on this one counts the
// picture lines they got.
func TestADryRunPlansEachUploadAfterThoseBeforeIt(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "Two uploads in one plan")
	other := rig.otherIssue(t, "Where the uploads are made")
	if len(other) != len(rig.key) {
		t.Fatalf("the other issue %s has a key of another length than %s", other, rig.key)
	}
	const question = "Which ridge survey wins?"
	names := []string{"ridge.png", "Ridge.png"}
	var pictures []picture
	var slugs []string
	for _, name := range names {
		uploaded := apitest.UploadImage(t, rig.handler, other, name, name)
		pictures = append(pictures, picture{Name: name, Ref: pictureAddress(other, uploaded)})
		slugs = append(slugs, uploaded.Artifact.Slug)
	}
	if slugs[1] != slugs[0]+"-2" {
		t.Fatalf("the uploads of %v got the slugs %v, want the second past the first", names, slugs)
	}
	stored := storedQuestion(t, rig.database, rig.askOn(t, other, map[string]any{"question": question, "pictures": pictures}))
	wording := atTheCap(t, stored, question)
	planned := func(extra int) map[string]any {
		body := wording(extra)
		body["uploads"] = []any{plannedUpload(names[0]), plannedUpload(names[1])}
		return body
	}

	apitest.RequireAskCompared(t, "the dry run at the cap", rig.dryRun(t, planned(0)))
	over := wording(1)
	over["pictures"] = pictures
	refused := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+other+"/asks", over, "alice")
	refusedAlike(t, "the dry run one unit past the cap", rig.dryRun(t, planned(1)), refused)
}

// A dry run plans an upload to a stored image as the image's next version, and a second upload of
// the same name in the same request as the version after that: where the image holds 8 versions,
// the planned picture lines end in @v9 and @v10, one unit longer than two @v9 lines and two units
// longer than @v1 lines. The versions are made on another issue whose key is as long, and the dry
// run on this one counts the picture lines that they got.
func TestADryRunPlansTheNextVersionsOfAStoredImage(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "Versions of one picture")
	other := rig.otherIssue(t, "Where the versions are made")
	if len(other) != len(rig.key) {
		t.Fatalf("the other issue %s has a key of another length than %s", other, rig.key)
	}
	const name, held, question = "ridge.png", 8, "Which ridge survey wins?"
	var pictures []picture
	for number := 1; number <= held+2; number++ {
		pixels := name + " " + strconv.Itoa(number)
		if number <= held {
			apitest.UploadImage(t, rig.handler, rig.key, name, pixels)
		}
		uploaded := apitest.UploadImage(t, rig.handler, other, name, pixels)
		if uploaded.Version.Number != number {
			t.Fatalf("upload %d of %s on %s stored version %d, want %d", number, name, other, uploaded.Version.Number, number)
		}
		if number > held {
			pictures = append(pictures, picture{Name: name, Ref: pictureAddress(other, uploaded)})
		}
	}
	stored := storedQuestion(t, rig.database, rig.askOn(t, other, map[string]any{"question": question, "pictures": pictures}))
	wording := atTheCap(t, stored, question)
	planned := func(extra int) map[string]any {
		body := wording(extra)
		body["uploads"] = []any{plannedUpload(name), plannedUpload(name)}
		return body
	}

	apitest.RequireAskCompared(t, "the dry run at the cap", rig.dryRun(t, planned(0)))
	over := wording(1)
	over["pictures"] = pictures
	refused := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+other+"/asks", over, "alice")
	refusedAlike(t, "the dry run one unit past the cap", rig.dryRun(t, planned(1)), refused)
}

// The dry run of an ask on a project document plans its pictures in the project: the wording at
// the cap with the picture line that an upload to the project gets passes, and one unit more is
// refused as the create naming the uploaded picture is.
func TestAProjectDocumentsDryRunPlansThePictureInItsProject(t *testing.T) {
	t.Parallel()
	rig := newPictureRig(t, "A project document's picture")
	document := testserver.CreateProjectDocument(t, rig.handler, "TEST", "notes.md", "# Notes\n")
	uploaded := apitest.MultipartRequest(t, rig.handler, "/api/v1/projects/TEST/artifacts", map[string]string{"name": "ridge.png"},
		"ridge.png", "image/png", apitest.PngBytes("ridge.png"), "alice")
	apitest.RequireTaken(t, "upload the picture to the project", uploaded, http.StatusCreated)
	image := apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded)
	ridge := picture{Name: "ridge.png", Ref: "dispatch://TEST/artifact/" + image.Artifact.Slug + "@v" + strconv.Itoa(image.Version.Number)}
	const question = "Which ridge do the notes mean?"
	asks := "/api/v2/artifacts/" + document.ID + "/asks"
	create := func(body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.handler, http.MethodPost, asks, body, "alice")
	}
	opened := create(map[string]any{"question": question, "pictures": []picture{ridge}})
	apitest.RequireTaken(t, "open the ask with the picture", opened, http.StatusCreated)
	stored := storedQuestion(t, rig.database, apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, opened).ID)
	wording := atTheCap(t, stored, question)
	planned := func(extra int) map[string]any {
		body := wording(extra)
		body["uploads"] = []any{plannedUpload("ridge.png")}
		return body
	}
	dryRun := func(body map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.handler, http.MethodPost, asks+"?dry_run=true", body, "alice")
	}

	apitest.RequireAskCompared(t, "the dry run at the cap", dryRun(planned(0)))
	over := wording(1)
	over["pictures"] = []picture{ridge}
	refusedAlike(t, "the dry run one unit past the cap", dryRun(planned(1)), create(over))
}
