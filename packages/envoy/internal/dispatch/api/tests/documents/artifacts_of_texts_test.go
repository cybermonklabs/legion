//go:build testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type textsRig struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
	steps    *refs.QuestionHooks
}

type textQuestion struct {
	BlockID string  `json:"question_block_id"`
	ID      string  `json:"id"`
	Ref     *string `json:"ref"`
}

type textSource struct {
	Source   string  `json:"source"`
	Artifact *string `json:"artifact"`
	Code     string  `json:"code"`
}

type documentsOfTexts struct {
	Items []struct {
		ID        string          `json:"id"`
		DeletedAt *string         `json:"deleted_at"`
		Markdown  *string         `json:"markdown"`
		Questions *[]textQuestion `json:"questions"`
	} `json:"items"`
	Total   int           `json:"total"`
	Next    *string       `json:"next"`
	Sources *[]textSource `json:"sources"`
}

func (answer documentsOfTexts) ids() []string {
	ids := make([]string, 0, len(answer.Items))
	for _, item := range answer.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

func (answer documentsOfTexts) questionsOf(t *testing.T, document string) []textQuestion {
	t.Helper()
	for _, item := range answer.Items {
		if item.ID == document {
			if item.Questions == nil {
				t.Fatalf("the document %s has no questions member", document)
			}
			return *item.Questions
		}
	}
	t.Fatalf("the answer %+v has no document %s", answer, document)
	return nil
}

func (answer documentsOfTexts) blocks(t *testing.T, document string) []string {
	t.Helper()
	questions := answer.questionsOf(t, document)
	blocks := make([]string, 0, len(questions))
	for _, question := range questions {
		blocks = append(blocks, question.BlockID)
	}
	return blocks
}

func (answer documentsOfTexts) places() []string {
	if answer.Sources == nil {
		return nil
	}
	places := make([]string, 0, len(*answer.Sources))
	for _, source := range *answer.Sources {
		if source.Artifact != nil {
			places = append(places, *source.Artifact+source.Code)
			continue
		}
		places = append(places, source.Code)
	}
	return places
}

const (
	noDocument      = "ARTIFACT_NOT_FOUND"
	deletedDocument = "ARTIFACT_DELETED"
)

func newTextsRig(t *testing.T) textsRig {
	t.Helper()
	steps := &refs.QuestionHooks{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, QuestionBlocksCache: refs.NewQuestionBlocksCache(), QuestionMapHooks: steps,
	})
	return textsRig{handler: handler, database: database, deps: deps, steps: steps}
}

func (rig textsRig) document(t *testing.T, project string, blocks ...string) (issue, spec string, asks []string) {
	t.Helper()
	made := testserver.QmCreateIssue(t, rig.handler, rig.database, project, "A document "+uuid.NewString(), "# Spec")
	rig.write(t, made.PrimaryArtifactID, blocks...)
	for _, block := range blocks {
		asks = append(asks, rig.ask(t, made.Key, made.PrimaryArtifactID, block))
	}
	return made.Key, made.PrimaryArtifactID, asks
}

func (rig textsRig) write(t *testing.T, document string, blocks ...string) {
	t.Helper()
	markdown := "# A text\n"
	for _, block := range blocks {
		markdown += "\n" + apitest.QuestionBlockText(block, block+"?")
	}
	apitest.QmInsertVersion(t, rig.database, document, markdown)
}

func (rig textsRig) copyOf(t *testing.T, document, ask string) {
	t.Helper()
	apitest.QmInsertVersion(t, rig.database, document, "# A copy\n\n"+
		strings.Replace(apitest.QuestionBlockText("copy", "origin?"), " urgency", ` copied_from="`+ask+`" urgency`, 1))
}

func (rig textsRig) ask(t *testing.T, issue, document, block string) string {
	t.Helper()
	ask := uuid.NewString()
	apitest.SeedExec(t, rig.database, "the ask of block "+block, `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, $3::jsonb, 'Which?', $4::uuid, $5)`, ask, issue, apitest.IdPrefixAuthor, document, block)
	return ask
}

func (rig textsRig) message(t *testing.T, issue string) string {
	t.Helper()
	message := uuid.NewString()
	apitest.SeedExec(t, rig.database, "a message of "+issue,
		`insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A message.')`, message, issue, apitest.IdPrefixAuthor)
	return message
}

func (rig textsRig) comment(t *testing.T, issue string) string {
	t.Helper()
	comment := uuid.NewString()
	apitest.SeedExec(t, rig.database, "a comment of "+issue,
		`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A comment.')`, comment, issue, apitest.IdPrefixAuthor)
	return comment
}

func (rig textsRig) sight(t *testing.T, project, visibility string) {
	t.Helper()
	apitest.SeedExec(t, rig.database, project+" "+visibility, `update projects set owner = 'alice', visibility = $2 where key = $1`, project, visibility)
}

func textsNamed(named ...string) string {
	query := url.Values{}
	for _, name := range named {
		query.Add("source", name)
	}
	return query.Encode()
}

func (rig textsRig) get(t *testing.T, login, query string) *httptest.ResponseRecorder {
	t.Helper()
	answer := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/artifacts?"+query, nil, login)
	apitest.RequireTaken(t, login+" asks by "+query, answer, http.StatusOK)
	return answer
}

func (rig textsRig) questions(t *testing.T, login string, named ...string) documentsOfTexts {
	t.Helper()
	return apitest.DecodeBody[documentsOfTexts](t, rig.get(t, login, "include=questions&"+textsNamed(named...)))
}

func (rig textsRig) unseen(t *testing.T, login, text string, named ...string) string {
	t.Helper()
	_, id, _ := strings.Cut(text, ":")
	query := "include=questions&include_deleted=true&" + textsNamed(named...)
	answer := rig.get(t, login, query).Body.String()
	if none := rig.get(t, login, strings.ReplaceAll(query, id, apitest.MissingReadID)).Body.String(); strings.ReplaceAll(answer, id, apitest.MissingReadID) != none {
		t.Errorf("%s asks for %q: the answer is\n%s\nand for a text that is not there\n%s", login, named, answer, none)
	}
	return answer
}

func (rig textsRig) mixed(t *testing.T, own, other string) (spec, copied, source string, named []string) {
	t.Helper()
	issue, spec, _ := rig.document(t, own, "q1", "q2")
	elsewhere, _, asks := rig.document(t, other, "origin")
	apitest.SeedExec(t, rig.database, "the other project's ask at q2", `update asks set issue_key = $2 where block_artifact_id = $1::uuid and block_id = 'q2'`, spec, elsewhere)
	_, copied, _ = rig.document(t, own)
	rig.copyOf(t, copied, asks[0])
	return spec, copied, asks[0], []string{"artifact:" + spec, "artifact:" + copied, "message:" + rig.message(t, issue)}
}

func (answer documentsOfTexts) requireQuestions(t *testing.T, who, spec, copied string, ofSpec, ofCopied []string) {
	t.Helper()
	if got := answer.blocks(t, spec); !slices.Equal(got, ofSpec) {
		t.Errorf("%s: the document has the questions %q, want %q", who, got, ofSpec)
	}
	if got := answer.blocks(t, copied); !slices.Equal(got, ofCopied) {
		t.Errorf("%s: the document with a copied block has the questions %q, want %q", who, got, ofCopied)
	}
}

// TestTheDocumentsOfTextsComeOnceWithTheirQuestions: each text leads to its document, which comes once, with
// its questions in the order of the text, and sources says where each text led, in the order sent.
func TestTheDocumentsOfTextsComeOnceWithTheirQuestions(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	issue, spec, asks := rig.document(t, "TEXTS", "zulu", "alpha", "mike")
	_, second, _ := rig.document(t, "TEXTS")
	message, comment := rig.message(t, issue), rig.comment(t, issue)
	gone := "message:" + uuid.NewString()
	named := []string{"message:" + message, "artifact:" + strings.ToUpper(second), gone, "ask:" + asks[1], "comment:" + comment, "artifact:" + spec, "message:" + message}

	answer := rig.questions(t, "bob", named...)
	if got, want := answer.ids(), []string{spec, second}; !slices.Equal(got, want) || answer.Total != 2 || answer.Next != nil {
		t.Errorf("the documents are %q of %d, next %v, want %q and no next", got, answer.Total, answer.Next, want)
	}
	if got, want := answer.places(), []string{spec, second, noDocument, spec, spec, spec, spec}; !slices.Equal(got, want) {
		t.Errorf("the sources lead to %q, want %q", got, want)
	}
	for index, source := range *answer.Sources {
		if source.Source != named[index] {
			t.Errorf("source %d is %q, want %q as it was sent", index, source.Source, named[index])
		}
	}
	if got, want := answer.blocks(t, spec), []string{"zulu", "alpha", "mike"}; !slices.Equal(got, want) {
		t.Errorf("the questions are %q, want %q, the order of the text", got, want)
	}
	if got := answer.blocks(t, second); len(got) != 0 {
		t.Errorf("a document that asks nothing has the questions %q", got)
	}
	first := (*answer.Items[0].Questions)[0]
	if want := "dispatch://" + issue + "/ask/" + asks[0]; first.ID != asks[0] || first.Ref == nil || *first.Ref != want {
		t.Errorf("the first question is %+v, want the ask %s with the reference %s", first, asks[0], want)
	}

	plain := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", textsNamed(named...)))
	if !slices.Equal(plain.ids(), answer.ids()) || !slices.Equal(plain.places(), answer.places()) || plain.Items[0].Questions != nil {
		t.Errorf("without include=questions: %+v, want the same documents and sources, and no questions", plain)
	}
	text := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", "include=text,questions&"+textsNamed("artifact:"+spec)))
	if len(text.Items) != 1 || text.Items[0].Markdown == nil || !slices.Equal(text.blocks(t, spec), []string{"zulu", "alpha", "mike"}) {
		t.Errorf("with include=text,questions: %+v, want the text and its questions", text)
	}
	if listed := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", "ids="+spec)); listed.Sources != nil || listed.Items[0].Questions != nil {
		t.Errorf("ids= answers %+v, want neither sources nor questions", listed)
	}
	if none := rig.questions(t, "bob", gone); none.Items == nil || none.Total != 0 || !slices.Equal(none.places(), []string{noDocument}) {
		t.Errorf("a text that is not there answers %+v, want the empty list and %s", none, noDocument)
	}
}

// TestEachPageOfTheDocumentsOfTextsNamesEveryText follows next from page to page.
func TestEachPageOfTheDocumentsOfTextsNamesEveryText(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	named, documents := make([]string, 0, 30), make([]string, 0, 30)
	for range 30 {
		_, spec, _ := rig.document(t, "PAGES", "q1")
		named, documents = append(named, "artifact:"+spec), append(documents, spec)
	}
	slices.Reverse(named)
	places := slices.Clone(documents)
	slices.Reverse(places)
	query := "include=questions&limit=12&" + textsNamed(named...)
	var seen []string
	for page, size := range []int{12, 12, 6} {
		answer := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", query))
		if answer.Total != 30 || len(answer.Items) != size || !slices.Equal(answer.places(), places) || (answer.Next == nil) != (page == 2) {
			t.Fatalf("page %d: %d documents of %d, %d sources, next %v, want %d of 30 and every source", page, len(answer.Items), answer.Total, len(answer.places()), answer.Next, size)
		}
		for _, document := range answer.ids() {
			if blocks := answer.blocks(t, document); !slices.Equal(blocks, []string{"q1"}) {
				t.Errorf("page %d: the document %s has the questions %q", page, document, blocks)
			}
			seen = append(seen, document)
		}
		if answer.Next != nil {
			_, query, _ = strings.Cut(*answer.Next, "?")
		}
	}
	if !slices.Equal(seen, documents) {
		t.Errorf("the pages hold %q, want each document once, the oldest first: %q", seen, documents)
	}
	query = "include=text,questions&limit=1&" + textsNamed(named[:2]...)
	for page := range 2 {
		answer := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", query))
		if len(answer.Items) != 1 || answer.Items[0].Markdown == nil || answer.Items[0].Questions == nil || (answer.Next == nil) != (page == 1) {
			t.Fatalf("with include=text,questions, page %d is %+v, want one document with its text and its questions", page, answer)
		}
		if answer.Next != nil {
			_, query, _ = strings.Cut(*answer.Next, "?")
		}
	}
	if all := rig.questions(t, "bob", named...); len(all.Items) != 30 {
		t.Errorf("without limit: %d documents, want all 30: questions hold a page to no fewer rows", len(all.Items))
	}
	none := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", "limit=0&include=questions&"+textsNamed(named...)))
	if none.Total != 30 || len(none.Items) != 0 || none.Next != nil || !slices.Equal(none.places(), places) {
		t.Errorf("with limit=0: %d documents of %d, next %v, %d sources, want none of 30 and every source", len(none.Items), none.Total, none.Next, len(none.places()))
	}
}

// TestADeletedDocumentOfATextIsToldToWhoMaySeeIt: a deleted document that the caller may not see is one that
// is not there.
func TestADeletedDocumentOfATextIsToldToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	issue, spec, _ := rig.document(t, "GONE", "q1")
	_, kept, _ := rig.document(t, "GONE", "q1")
	apitest.MarkDeleted(t, rig.database, spec, 1)
	named := []string{"artifact:" + spec, "message:" + rig.message(t, issue), "artifact:" + kept}
	for _, include := range []string{"", "include=questions&"} {
		answer := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", include+textsNamed(named...)))
		if !slices.Equal(answer.ids(), []string{kept}) || answer.Total != 1 || !slices.Equal(answer.places(), []string{deletedDocument, deletedDocument, kept}) {
			t.Errorf("%q: %+v, want the kept document alone, and %s for the other", include, answer, deletedDocument)
		}
		with := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", "include_deleted=true&"+include+textsNamed(named...)))
		if !slices.Equal(with.ids(), []string{spec, kept}) || !slices.Equal(with.places(), []string{spec, spec, kept}) || with.Items[0].DeletedAt == nil || with.Items[0].Questions != nil {
			t.Errorf("%q with include_deleted=true: %+v, want both, and no questions on the deleted one", include, with)
		}
	}
	apitest.SeedExec(t, rig.database, "restore the document", `delete from artifact_deletions where artifact_id = $1`, spec)
	query := "include=questions&" + textsNamed("artifact:"+spec)
	rows := make(chan struct{})
	rig.steps.Step = func(step string) {
		switch step {
		case "rows read":
			apitest.MarkDeleted(t, rig.database, spec, 2)
			close(rows)
		case "maps":
			<-rows
		}
	}
	during := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", query))
	rig.steps.Step = nil
	if during.Total != 0 || !slices.Equal(during.places(), []string{deletedDocument}) {
		t.Errorf("deleted after its row was read: %+v, want %s", during, deletedDocument)
	}
	rig.sight(t, "GONE", "private")
	for _, more := range []string{"", "&include_deleted=true"} {
		if hidden := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", query+more)); hidden.Total != 0 || !slices.Equal(hidden.places(), []string{noDocument}) {
			t.Errorf("%q: who may not see the deleted document is answered %+v, want %s", more, hidden, noDocument)
		}
	}
}

// TestTheDocumentsOfTextsAreThoseThatEachReadSees takes the caller's access away between two reads of one
// answer, in each order.
func TestTheDocumentsOfTextsAreThoseThatEachReadSees(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	for index, order := range []struct{ name, first, second string }{
		{"the rows first", "rows", "maps"}, {"the maps first", "maps", "rows"}, {"the documents first", "documents", "rows"},
	} {
		t.Run(order.name, func(t *testing.T) {
			project := fmt.Sprintf("HALVES%d", index)
			issue, spec, _ := rig.document(t, project, "q1")
			named := []string{"artifact:" + spec, "message:" + rig.message(t, issue)}
			if seen := rig.questions(t, "bob", named...); !slices.Equal(seen.places(), []string{spec, spec}) || len(seen.blocks(t, spec)) != 1 {
				t.Fatalf("before: %+v, want the document with its question for both texts", seen)
			}
			gone := make(chan struct{})
			rig.steps.Step = func(step string) {
				switch step {
				case order.first + " read":
					rig.sight(t, project, "private")
					close(gone)
				case order.second:
					<-gone
				}
			}
			hidden := rig.questions(t, "bob", named...)
			rig.steps.Step = nil
			if hidden.Total != 0 || len(hidden.Items) != 0 || !slices.Equal(hidden.places(), []string{noDocument, noDocument}) {
				t.Errorf("between the reads: %+v, want no document", hidden)
			}
		})
	}
}

// TestTheDocumentsOfTextsHideAnAgentThatAnyReadHides makes the project of the documents' author private for
// one read of the caller's access alone, and from a read on. The documents are in an open project.
func TestTheDocumentsOfTextsHideAnAgentThatAnyReadHides(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	testserver.QmCreateIssue(t, rig.handler, rig.database, "AGENTP", "The agent's own", "# Spec")
	const title = "At work in AGENTP"
	var named []string
	for range 3 {
		issue, spec, _ := rig.document(t, "AGENTQ")
		apitest.SeedExec(t, rig.database, "an agent wrote it", `update artifacts set created_by = $2::jsonb where id = $1::uuid`, spec,
			`{"kind":"session","id":"session-of-texts","project":"AGENTP","origin":{"session_title":"`+title+`"}}`)
		named = append(named, "message:"+rig.message(t, issue))
	}
	for _, private := range []struct{ name, from, until string }{
		{"in no read", "", ""},
		{"for the read that finds the documents", "documents", "documents read"},
		{"after the documents are found", "documents read", ""},
		{"after the rows", "rows read", ""},
	} {
		t.Run(private.name, func(t *testing.T) {
			rig.sight(t, "AGENTP", "public")
			var once sync.Once
			gone := make(chan struct{})
			rig.steps.Step = func(step string) {
				switch {
				case step == private.from:
					once.Do(func() {
						rig.sight(t, "AGENTP", "private")
						close(gone)
					})
				case step == private.until:
					rig.sight(t, "AGENTP", "public")
				case step == "maps" && private.from == "rows read":
					<-gone
				}
			}
			answer := rig.get(t, "bob", "include=questions&"+textsNamed(named...))
			rig.steps.Step = nil
			if seen := apitest.DecodeBody[documentsOfTexts](t, answer); len(seen.Items) != len(named) {
				t.Fatalf("%s, want %d documents", answer.Body, len(named))
			}
			if shown, want := strings.Contains(answer.Body.String(), title), private.from == ""; shown != want {
				t.Errorf("the title of the agent is shown: %t, want %t: %s", shown, want, answer.Body)
			}
		})
	}
}

// TestTheQuestionsOfATextAreThoseOfTheReadOfOneText compares the answer with that of GET
// /api/v1/references/questions, which sorts by block id, for a member who sees every project and for a token
// that lists one of two. A message and its comment have one id, so each post is named as both kinds.
func TestTheQuestionsOfATextAreThoseOfTheReadOfOneText(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	texts := textsRig{handler: rig.Handler, database: rig.Database, deps: rig.Deps}
	textsOf := func(project string) []string {
		issue, spec, asks := texts.document(t, project, "q2", "q1")
		_, empty, _ := texts.document(t, project)
		_, copied, _ := texts.document(t, project)
		texts.copyOf(t, copied, asks[1])
		message, comment := texts.message(t, issue), texts.comment(t, issue)
		return []string{"artifact:" + spec, "ask:" + asks[0], "message:" + message, "comment:" + message, "comment:" + comment, "message:" + comment, "artifact:" + empty, "artifact:" + copied}
	}
	listed, other := textsOf(apitest.BrokerTestProject), textsOf(apitest.PrivateTestProject)
	rig.MakePrivate(t)
	member := func(path string) *httptest.ResponseRecorder { return rig.AsPerson(t, http.MethodGet, path, nil) }
	token := func(path string) *httptest.ResponseRecorder {
		return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
	}
	for _, caller := range []struct {
		name      string
		read      func(path string) *httptest.ResponseRecorder
		seen      []string
		unseen    []string
		documents int
	}{
		{"the member who sees both projects", member, slices.Concat(listed, other), nil, 6},
		{"the token that lists one project", token, listed, other, 3},
	} {
		named := slices.Concat(caller.seen, caller.unseen)
		answer := caller.read("/api/v2/artifacts?include=questions&" + textsNamed(named...))
		apitest.RequireTaken(t, caller.name, answer, http.StatusOK)
		read := apitest.DecodeBody[documentsOfTexts](t, answer)
		places := read.places()
		if len(places) != len(named) || read.Total != caller.documents {
			t.Fatalf("%s: %s, want %d sources and %d documents", caller.name, answer.Body, len(named), caller.documents)
		}
		for index, name := range caller.seen {
			kind, id, _ := strings.Cut(name, ":")
			alone := caller.read("/api/v1/references/questions?kind=" + kind + "&id=" + id)
			apitest.RequireTaken(t, caller.name+" reads "+name, alone, http.StatusOK)
			want := apitest.DecodeBody[displaymodel.ReferenceQuestions](t, alone)
			if places[index] != want.Document {
				t.Fatalf("%s: %s leads to %q, want %q", caller.name, name, places[index], want.Document)
			}
			var got []displaymodel.ReferenceQuestion
			for _, question := range read.questionsOf(t, want.Document) {
				if question.Ref == nil {
					t.Fatalf("%s: %s has the question %+v with no reference", caller.name, name, question)
				}
				got = append(got, displaymodel.ReferenceQuestion{BlockID: question.BlockID, Ask: question.ID, Reference: *question.Ref})
			}
			slices.SortFunc(got, func(left, right displaymodel.ReferenceQuestion) int {
				return strings.Compare(left.BlockID, right.BlockID)
			})
			if !slices.Equal(got, want.Questions) {
				t.Errorf("%s: %s has the questions %+v, want %+v", caller.name, name, got, want.Questions)
			}
		}
		for index, name := range caller.unseen {
			if place := places[len(caller.seen)+index]; place != noDocument {
				t.Errorf("%s: %s leads to %q, want %s", caller.name, name, place, noDocument)
			}
		}
	}
}

// TestNoTextIsReadAtAPastTime sends a token that carries a past time.
func TestNoTextIsReadAtAPastTime(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const token = "a-token-of-a-past-time"
	testserver.SayCutToken(t, rig.BrokerTokenRig, rig.Caller, token, asof.CutAt(apitest.DatabaseClock(t, rig.Database).Add(-time.Hour)))
	for query, names := range map[string]string{
		textsNamed("artifact:" + apitest.MissingReadID):  "source",
		"include=questions&ids=" + apitest.MissingReadID: "include=questions",
	} {
		apitest.RequireRefused(t, rig.Send(t, token, http.MethodGet, "/api/v2/artifacts?"+query, nil), http.StatusBadRequest, "AS_OF_NOT_SERVED", names)
	}
}

// TestAQuestionOfAProjectThatTheCallerDoesNotSeeIsLeftOut: the ask of a block, and the ask that a block
// was copied from, can be of another project than the document.
func TestAQuestionOfAProjectThatTheCallerDoesNotSeeIsLeftOut(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	spec, copied, source, named := rig.mixed(t, "OPEN", "CLOSED")
	both, copies := []string{"q1", "q2"}, []string{"copy"}
	open := rig.questions(t, "bob", named...)
	open.requireQuestions(t, "bob, while both projects are open", spec, copied, both, copies)
	if got := open.questionsOf(t, copied)[0].ID; got != source {
		t.Errorf("the copied block has the ask %s, want %s, the one that it was copied from", got, source)
	}
	rig.sight(t, "CLOSED", "private")
	rig.questions(t, "bob", named...).requireQuestions(t, "bob, outside the private project", spec, copied, []string{"q1"}, []string{})
	rig.questions(t, "alice", named...).requireQuestions(t, "alice, who owns the private project", spec, copied, both, copies)
}

// TestATokenThatListsAProjectGetsTheQuestionsOfThatProject: the token's person sees both projects.
func TestATokenThatListsAProjectGetsTheQuestionsOfThatProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	texts := textsRig{handler: rig.Handler, database: rig.Database, deps: rig.Deps}
	spec, copied, _, named := texts.mixed(t, apitest.BrokerTestProject, apitest.PrivateTestProject)
	rig.MakePrivate(t)
	target := "/api/v2/artifacts?include=questions&" + textsNamed(named...)
	token := rig.Send(t, apitest.ScopedToken, http.MethodGet, target, nil)
	apitest.RequireTaken(t, "the token", token, http.StatusOK)
	apitest.DecodeBody[documentsOfTexts](t, token).requireQuestions(t, "the token that lists the document's project", spec, copied, []string{"q1"}, []string{})
	person := rig.AsPerson(t, http.MethodGet, target, nil)
	apitest.RequireTaken(t, "the person", person, http.StatusOK)
	apitest.DecodeBody[documentsOfTexts](t, person).requireQuestions(t, "the token's person", spec, copied, []string{"q1", "q2"}, []string{"copy"})
}

// TestAFileOfAConversationIsReadByWhoMayReadTheConversation gives a question to a file of an agent's
// conversation, which no operation does. The question has no reference.
func TestAFileOfAConversationIsReadByWhoMayReadTheConversation(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	testserver.QmCreateIssue(t, rig.handler, rig.database, "TALK", "Closed", "# Spec")
	const session = "session-of-a-talk"
	rig.sight(t, "TALK", "private")
	apitest.SeedExec(t, rig.database, "place the session in it", `insert into session_projects (session_id, project_key) values ($1, 'TALK')`, session)
	apitest.SeedExec(t, rig.database, "tie the session to alice alone", `insert into session_owners (session_id, login) values ($1, 'alice')`, session)
	apitest.SeedExec(t, rig.database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	for _, kind := range []string{"file", "doc"} {
		file := uuid.NewString()
		apitest.SeedExec(t, rig.database, "the "+kind, `insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1::uuid, $2, $3, $3, $3, jsonb_build_object('kind', 'session', 'id', $2::text))`, file, session, kind)
		rig.write(t, file, "t1")
		apitest.SeedExec(t, rig.database, "the question of the "+kind, `insert into asks (artifact_id, block_artifact_id, block_id, author, question)
			values ($1::uuid, $1::uuid, 't1', $2::jsonb, 'What next?')`, file, apitest.IdPrefixAuthor)
		if seen := rig.questions(t, "alice", "artifact:"+file); len(seen.Items) != 1 || !slices.Equal(seen.blocks(t, file), []string{"t1"}) || (*seen.Items[0].Questions)[0].Ref != nil {
			t.Errorf("alice is answered %+v for the %s, want it with its question and a null ref", seen, kind)
		}
		rig.unseen(t, "bob", "artifact:"+file, "artifact:"+file)
	}
}

func (rig textsRig) review(t *testing.T, document string) {
	t.Helper()
	for range 2 {
		rig.write(t, document)
	}
	apitest.SeedExec(t, rig.database, "a review of it", `insert into artifact_reviews (artifact_id, version, state, actor)
		values ($1::uuid, 1, 'approved', $2::jsonb)`, document, apitest.IdPrefixAuthor)
	apitest.RequireTaken(t, "a request to approve it", apitest.SessionRequest(t, rig.handler, http.MethodPost,
		"/api/v2/artifacts/"+document+"/approval-requests", map[string]any{"actor": apitest.SessionActor()}), http.StatusCreated)
}

// TestADocumentThatTheCallerDoesNotSeeIsOneThatIsNotThere compares whole answers: before and after the unseen
// document gets versions, a review and a request to approve it, and with the answer for an id of nothing.
func TestADocumentThatTheCallerDoesNotSeeIsOneThatIsNotThere(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	issue, hidden, asks := rig.document(t, "UNSEEN", "q1")
	_, open, _ := rig.document(t, "SEEN", "q1")
	texts := map[string]string{"artifact": hidden, "ask": asks[0], "message": rig.message(t, issue), "comment": rig.comment(t, issue)}
	answers := func() []string {
		rig.sight(t, "UNSEEN", "private")
		defer rig.sight(t, "UNSEEN", "public")
		var told []string
		for _, kind := range slices.Sorted(maps.Keys(texts)) {
			text := kind + ":" + texts[kind]
			for _, named := range [][]string{{text}, {text, "artifact:" + open}, {"artifact:" + open, text}} {
				told = append(told, rig.unseen(t, "bob", text, named...))
			}
		}
		return told
	}
	before := answers()
	rig.review(t, hidden)
	if after := answers(); !slices.Equal(before, after) {
		t.Errorf("the answers changed with the unseen document\nbefore: %s\nafter:  %s", strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
	if seen := rig.questions(t, "bob", "artifact:"+hidden); len(seen.Items) != 1 {
		t.Errorf("once bob sees the document: %+v, want it", seen)
	}
}

// TestATextOfNoDocumentIsOneThatIsNotThere asks for texts of an issue that has no spec, which no operation
// makes, and for a message that alice sent to an agent.
func TestATextOfNoDocumentIsOneThatIsNotThere(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	_, open, _ := rig.document(t, "BARE", "q1")
	issue, spec, _ := rig.document(t, "BARE")
	apitest.SeedExec(t, rig.database, "take the spec of "+issue+" away", `update artifacts set is_primary = false where id = $1::uuid`, spec)
	ask := uuid.NewString()
	apitest.SeedExec(t, rig.database, "an ask of "+issue,
		`insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, 'Which?')`, ask, issue, apitest.IdPrefixAuthor)
	sent := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{"body": "Which one?", "delivery": "btw"}, "alice")
	apitest.RequireTaken(t, "a message to an agent", sent, http.StatusCreated)
	direct := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID
	apitest.RequireTaken(t, "a read of that message", apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/messages/"+direct, nil, "alice"), http.StatusOK)
	for _, text := range []string{"ask:" + ask, "message:" + rig.message(t, issue), "comment:" + rig.comment(t, issue), "message:" + direct} {
		rig.unseen(t, "alice", text, text, "artifact:"+open)
		if seen := rig.questions(t, "alice", text, "artifact:"+open); !slices.Equal(seen.places(), []string{noDocument, open}) || seen.Total != 1 {
			t.Errorf("%s: %+v, want %s for it, and the document of the other text", text, seen, noDocument)
		}
	}
}

// TestADocumentHasAllItsQuestions writes the blocks in an order that their ids do not sort in.
func TestADocumentHasAllItsQuestions(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	issue, spec, _ := rig.document(t, "LONG")
	blocks := make([]string, 0, 251)
	for number := range 251 {
		blocks = append(blocks, fmt.Sprintf("q%d", 251-number))
	}
	rig.write(t, spec, blocks...)
	apitest.SeedExec(t, rig.database, "the ask of each block", `
		insert into asks (issue_key, author, question, block_artifact_id, block_id)
		select $1, $2::jsonb, 'Which?', $3::uuid, block from unnest($4::text[]) block`, issue, apitest.IdPrefixAuthor, spec, blocks)
	answer := apitest.DecodeBody[documentsOfTexts](t, rig.get(t, "bob", "limit=1&include=questions&"+textsNamed("artifact:"+spec)))
	if got := answer.blocks(t, spec); !slices.Equal(got, blocks) {
		t.Errorf("the document has the %d questions %q, want all %d in the order of its text", len(got), got, len(blocks))
	}
}

// TestTheRowsOfTheDocumentsOfTextsAreTheRowsOfTheList compares each row, without its questions, with the
// row that ids= gives of the same artifact.
func TestTheRowsOfTheDocumentsOfTextsAreTheRowsOfTheList(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	issue, reviewed, _ := rig.document(t, "ROWS")
	rig.review(t, reviewed)
	_, plain, _ := rig.document(t, "ROWS")
	_, retired, _ := rig.document(t, "ROWS")
	rig.review(t, retired)
	apitest.SeedExec(t, rig.database, "retire a document", `insert into artifact_retirements (artifact_id, retired_at, last_retired_at) values ($1, now(), now())`, retired)
	_, deleted, _ := rig.document(t, "ROWS")
	apitest.MarkDeleted(t, rig.database, deleted, 1)
	file := uuid.NewString()
	apitest.SeedExec(t, rig.database, "a file", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1::uuid, $2, 'ROWS', 'a-file', 'a-file', 'file', $3::jsonb)`, file, issue, apitest.IdPrefixAuthor)
	ids := []string{reviewed, plain, retired, deleted, file}
	named := make([]string, len(ids))
	for index, id := range ids {
		named[index] = "artifact:" + id
	}
	type rows struct {
		Total int                          `json:"total"`
		Items []map[string]json.RawMessage `json:"items"`
	}
	for _, asked := range []struct {
		more string
		want int
	}{{"", 4}, {"&include_deleted=true", 5}} {
		list := apitest.DecodeBody[rows](t, rig.get(t, "bob", "ids="+strings.Join(ids, ",")+asked.more))
		if len(list.Items) != asked.want || list.Total != asked.want {
			t.Fatalf("%q: ids= answers %d rows of %d, want %d", asked.more, len(list.Items), list.Total, asked.want)
		}
		texts := apitest.DecodeBody[rows](t, rig.get(t, "bob", "include=questions&"+textsNamed(named...)+asked.more))
		if texts.Total != list.Total || len(texts.Items) != len(list.Items) {
			t.Fatalf("%q: source= answers %d rows of %d, want %d of %d", asked.more, len(texts.Items), texts.Total, len(list.Items), list.Total)
		}
		for index, want := range list.Items {
			_, isDeleted := want["deleted_at"]
			if questions := string(texts.Items[index]["questions"]); (questions == "[]") == isDeleted {
				t.Errorf("%q: the row %s has the questions %q", asked.more, want["id"], questions)
			}
			delete(texts.Items[index], "questions")
			if !maps.EqualFunc(texts.Items[index], want, func(left, right json.RawMessage) bool { return string(left) == string(right) }) {
				t.Errorf("%q: the row %s\nthe list %s", asked.more, texts.Items[index], want)
			}
		}
	}
}

// TestALimitedMemberReadsTheQuestionsOfTheirOwnProject: a text of another project is one that is not there.
func TestALimitedMemberReadsTheQuestionsOfTheirOwnProject(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	spec, copied, source, named := rig.mixed(t, "OWN", "OTHER")
	other, hidden, _ := rig.document(t, "OTHER", "q1")
	testserver.SeedMember(t, rig.database, rig.deps, "carol@example.com", "restricted", "OWN")
	named = append(named, "artifact:"+hidden, "ask:"+source, "message:"+rig.message(t, other))
	seen := rig.questions(t, "carol@example.com", named...)
	if !slices.Equal(seen.places(), []string{spec, copied, spec, noDocument, noDocument, noDocument}) || seen.Total != 2 {
		t.Errorf("the limited member is answered %+v, want the two documents of their project", seen)
	}
	seen.requireQuestions(t, "the limited member", spec, copied, []string{"q1"}, []string{})
	full := rig.questions(t, "bob", named...)
	if full.Total != 4 {
		t.Errorf("a full member is answered %+v, want all four documents", full)
	}
	full.requireQuestions(t, "a full member", spec, copied, []string{"q1", "q2"}, []string{"copy"})
}

// TestMoreTextsThanOneRequestMayNameAreRefused counts each source= as it was sent.
func TestMoreTextsThanOneRequestMayNameAreRefused(t *testing.T) {
	t.Parallel()
	rig := newTextsRig(t)
	_, spec, _ := rig.document(t, "MANY", "q1")
	named, places := make([]string, 0, 201), make([]string, 0, 200)
	for range 199 {
		named, places = append(named, "message:"+uuid.NewString()), append(places, noDocument)
	}
	named, places = append(named, "artifact:"+spec), append(places, spec)
	if answer := rig.questions(t, "bob", named...); answer.Total != 1 || !slices.Equal(answer.places(), places) {
		t.Errorf("200 texts: %d documents and the sources %q, want 1 and %q", answer.Total, answer.places(), places)
	}
	more := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/artifacts?"+textsNamed(append(named, "artifact:"+spec)...), nil, "bob")
	apitest.RequireRefused(t, more, http.StatusBadRequest, "CAP_EXCEEDED")
}
