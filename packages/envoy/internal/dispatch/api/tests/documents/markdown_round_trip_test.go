//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	markdownRoundTripRoute = http.MethodPost + " " + apitest.MarkdownRoundTripPattern
	fileRoundTripRoute     = http.MethodPost + " " + apitest.FileRoundTripPattern
)

func markdownCorpus(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("../../../pmdoc/testdata/corpus/*.md")
	if err != nil {
		t.Fatalf("read the markdown corpus: %v", err)
	}
	if len(paths) < 100 {
		t.Fatalf("the markdown corpus holds %d documents, too few to compare two renderings over", len(paths))
	}
	return paths
}

func TestMarkdownRoundTripAnswersWhatTheStoreWouldHold(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Clock: clocktest.New(time.Now())})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	const seedText = "The seed.\n"
	issue := apitest.CreateInteractionIssue(t, handler, "ROUND", "Markdown round trip", seedText)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seed := testserver.SeedUploadedDocument(t, handler, issue.Key, "corpus.md", seedText)
	if err := documentService.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
		t.Fatalf("settle the issue's documents: %v", err)
	}
	seedBlocks, err := documentService.Blocks(context.Background(), seed)
	if err != nil {
		t.Fatalf("read the seed's blocks: %v", err)
	}
	var seedIDs []string
	for _, block := range seedBlocks {
		seedIDs = append(append(seedIDs, block.ID), block.DescendantIDs...)
	}
	if len(seedIDs) == 0 {
		t.Fatalf("the seed holds no block id, so none could be seen carried into a write: %#v", seedBlocks)
	}
	precondition, err := apitest.ReplacementPrecondition(context.Background(), documentService, seed)
	if err != nil {
		t.Fatalf("read the seed's precondition: %v", err)
	}

	paths := markdownCorpus(t)
	refused, compared := 0, 0
	for index, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			source := string(raw)
			stored, storeErr := replacementRendering(database, documentService, seed, source, alice, precondition)
			answered := apitest.RoundTripOf(t, handler, "inline", source, true)
			if answered.Code != http.StatusOK {
				upload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
					"name": fmt.Sprintf("refused-%d.md", index), "content": source, "actor": apitest.SessionActor(),
				}, "alice")
				if upload.Code < http.StatusBadRequest {
					t.Fatalf("round trip: status=%d body=%.300s, and the upload of the same text answers %d", answered.Code, answered.Body.String(), upload.Code)
				}
				refused++
				t.Logf("both the round trip and the upload refuse this text: %s", answered.Body.String())
				return
			}
			roundTripped := apitest.DecodeBody[core.MarkdownRoundTripResponseForTest](t, answered).Markdown
			if storeErr != nil {
				refused++
				t.Logf("the store refuses this text: %v", storeErr)
				return
			}
			compared++
			for _, id := range seedIDs {
				if strings.Contains(stored, id) {
					t.Fatalf("the store holds %q, which carries the seed's block id %s", stored, id)
				}
			}
			if canonical, held := canonicalMintedIDs(roundTripped, source), canonicalMintedIDs(stored, source); canonical != held {
				t.Fatalf("the round trip answers %q, and the store holds %q (each minted block id renamed in the order it first appears)", canonical, held)
			}
		})
	}
	if compared < len(paths)/2 {
		t.Fatalf("the store refused %d of %d corpus documents, so too few proved the route", refused, compared+refused)
	}
	if held := testserver.DocumentMarkdown(t, handler, seed); held != seedText {
		t.Fatalf("the seed holds %q after the corpus was written over it, want its own %q: a write was not rolled back", held, seedText)
	}
	t.Logf("compared %d corpus documents, %d refused by the store", compared, refused)
}

func replacementRendering(database *store.Store, documentService docs.API, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (string, error) {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	joined, ledger := documentService.Join(ctx, tx)
	defer ledger.Discard()
	stored, err := documentService.ReplaceText(joined, artifactID, markdown, actor, precondition)
	return stored.Markdown, err
}

func canonicalMintedIDs(markdown, source string) string {
	names := map[string]string{}
	return mintedBlockIDs.ReplaceAllStringFunc(markdown, func(id string) string {
		if strings.Contains(source, id) {
			return id
		}
		name, ok := names[id]
		if !ok {
			name = fmt.Sprintf("minted-%d", len(names)+1)
			names[id] = name
		}
		return name
	})
}

func TestMarkdownRoundTripNamesWhatTheStoreChanges(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, test := range []struct {
		name     string
		markdown string
		want     string
	}{
		{"a rendered document is unchanged", "# Design\n\nThe first paragraph.\n", "# Design\n\nThe first paragraph.\n"},
		{"a star list is stored with dashes", "* one\n* two\n", "- one\n- two\n"},
		{"an ordered list is renumbered", "1. one\n1. two\n", "1. one\n2. two\n"},
		{"a carriage return joins the lines it ends", "one\r\ntwo\n", "one two\n"},
		{"a last line with no line feed takes one", "one", "one\n"},
		{"text of whitespace alone is stored empty", "   \n", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
				"markdown": test.markdown,
			}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%.300s", response.Code, response.Body.String())
			}
			if answered := apitest.DecodeBody[core.MarkdownRoundTripResponseForTest](t, response).Markdown; answered != test.want {
				t.Fatalf("the round trip of %q answers %q, want %q", test.markdown, answered, test.want)
			}
		})
	}
}

func TestMarkdownRoundTripTakesTheLargestTextAnInlineUploadStores(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	words := strings.Repeat("word ", core.MaxDocumentMarkdownBytesForTest/len("word "))
	largest := words[:len(words)-1] + "s\n"
	if len(largest) != core.MaxDocumentMarkdownBytesForTest {
		t.Fatalf("the text is %d bytes, want a document at the cap of %d", len(largest), core.MaxDocumentMarkdownBytesForTest)
	}

	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
		"markdown": largest,
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("the round trip of the largest text an inline upload stores: status=%d body=%.300s",
			answered.Code, answered.Body.String())
	}
	if stored := apitest.DecodeBody[core.MarkdownRoundTripResponseForTest](t, answered).Markdown; stored != largest {
		t.Fatalf("the round trip answers %d bytes, want the %d it was given unchanged", len(stored), len(largest))
	}

	issue := apitest.CreateArtifactIssue(t, handler)
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "largest.md", "content": largest,
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("the inline upload of that text: status=%d body=%.300s", uploaded.Code, uploaded.Body.String())
	}

	overDocument := "* " + strings.Repeat("one ", core.MaxDocumentMarkdownBytesForTest/len("one ")) + "two\n"
	if len(overDocument) <= core.MaxDocumentMarkdownBytesForTest {
		t.Fatalf("the text is %d bytes, want more than a document's %d", len(overDocument), core.MaxDocumentMarkdownBytesForTest)
	}
	over := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
		"markdown": overDocument,
	}, "alice")
	if code, message := testserver.RefusalOf(t, over); over.Code != http.StatusRequestEntityTooLarge || code != "CAP_EXCEEDED" ||
		message != contracts.MarkdownDocumentTooLarge {
		t.Fatalf("the round trip of text past a document's bound: status=%d body=%.300s, want 413 CAP_EXCEEDED %q",
			over.Code, over.Body.String(), contracts.MarkdownDocumentTooLarge)
	}

	past := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
		"markdown": strings.Repeat("a", core.MarkdownRoundTripLimitForTest),
	}, "alice")
	code, message := testserver.RefusalOf(t, past)
	if past.Code != http.StatusRequestEntityTooLarge || code != "CAP_EXCEEDED" {
		t.Fatalf("a body past the route's own limit: status=%d body=%.300s, want 413 CAP_EXCEEDED",
			past.Code, past.Body.String())
	}
	if want := fmt.Sprintf("request body exceeds %d bytes", core.MarkdownRoundTripLimitForTest); message != want {
		t.Fatalf("the refusal reads %q, want %q: a refusal states the bound its own code applies", message, want)
	}
}

const askAfterOptions = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich database?\n\n" +
	"- Postgres\n- SQLite\n\nPick one by Friday.\n:::\n"

const misreadRendering = "2. [^N]:\n       12. *\n       --\n"

var (
	repeatedCheckID = apitest.CiCheckBlock("c1", renderedCheck) + "\n" + apitest.CiCheckBlock("c1", renderedCheck)
	mintedCheckID   = apitest.CiCheckBlock("c1", renderedCheck) + "\n" + apitest.CiCheckBlock("minted", renderedCheck)
)

const renderedCheck = `when="before_merge" ` + apitest.CiCheckOrdinary

var mintedBlockIDs = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`)

func TestMarkdownRoundTripRefusesWhatAnUploadRefusesForItsText(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	uploads := "/api/v1/issues/" + issue.Key + "/artifacts"
	for index, test := range testserver.RoundTripRefusals(t) {
		t.Run(test.Name, func(t *testing.T) {
			stored := sync.OnceValue(func() string { return core.StoredMarkdownForTest(test.Text) })
			for _, kind := range test.Sent {
				t.Run(kind, func(t *testing.T) {
					roundTrip := apitest.RoundTripOf(t, handler, kind, test.Text, true)
					var uploaded *httptest.ResponseRecorder
					if kind == "file" {
						uploaded = apitest.MultipartRequest(t, handler, uploads, map[string]string{"name": fmt.Sprintf("file-%d.md", index)},
							"file.md", "text/markdown", []byte(test.Text), "alice")
					} else {
						uploaded = apitest.DispatchRequest(t, handler, http.MethodPost, uploads, map[string]string{
							"name": fmt.Sprintf("inline-%d.md", index), "content": test.Text,
						}, "alice")
					}
					code, message := testserver.RefusalOf(t, roundTrip)
					if roundTrip.Code != test.Status || code != test.Code || !strings.Contains(message, test.Words) {
						t.Fatalf("the round trip of the %s: status=%d body=%.300s, want %d %s naming %q",
							kind, roundTrip.Code, roundTrip.Body.String(), test.Status, test.Code, test.Words)
					}
					if mark := roundTrip.Header().Get(contracts.TextRefusalHeader); mark != core.TextRefusalMarkForTest {
						t.Fatalf("the round trip's refusal of the %s carries %s %q, want %q", kind, contracts.TextRefusalHeader, mark, core.TextRefusalMarkForTest)
					}
					uploadCode, uploadMessage := testserver.RefusalOf(t, uploaded)
					if uploaded.Code != roundTrip.Code || uploadCode != code || uploadMessage != message {
						t.Fatalf("the %s upload answers %d %s %.200q, want the round trip's %d %s %.200q",
							kind, uploaded.Code, uploadCode, uploadMessage, roundTrip.Code, code, message)
					}
					requireReplacementAnswer(t, kind, test, stored, roundTrip, apitest.RoundTripOf(t, handler, kind, test.Text, false))
				})
			}
		})
	}

	t.Run("a body naming no text", func(t *testing.T) {
		for _, pattern := range []string{apitest.MarkdownRoundTripPattern, apitest.FileRoundTripPattern} {
			for _, body := range []map[string]any{{}, {"new_document": true}} {
				empty := apitest.DispatchRequest(t, handler, http.MethodPost, pattern, body, "alice")
				if stored := apitest.DecodeBody[core.MarkdownRoundTripResponseForTest](t, empty).Markdown; empty.Code != http.StatusOK || stored != "" ||
					empty.Header().Get(contracts.TextRefusalHeader) != "" {
					t.Fatalf("%s with %v: status=%d headers=%v body=%.300s, want 200, the empty markdown and no %s",
						pattern, body, empty.Code, empty.Header(), empty.Body.String(), contracts.TextRefusalHeader)
				}
			}
		}
	})

	t.Run("text of whitespace alone", func(t *testing.T) {
		for _, space := range []string{"   \n", "\u00a0\n"} {
			for _, newDocument := range []bool{false, true} {
				answered := apitest.RoundTripOf(t, handler, "inline", space, newDocument)
				if stored := apitest.DecodeBody[core.MarkdownRoundTripResponseForTest](t, answered).Markdown; answered.Code != http.StatusOK || stored != "" {
					t.Fatalf("the round trip of %q, new_document %v: status=%d body=%.300s, want 200 and the empty markdown",
						space, newDocument, answered.Code, answered.Body.String())
				}
			}
		}
	})

	within := strings.Repeat("* a\n", 9_000)
	want := strings.Repeat("- a\n", 9_000)
	t.Run("text within both limits", func(t *testing.T) {
		t.Run("round trips", func(t *testing.T) {
			for _, newDocument := range []bool{false, true} {
				answered := apitest.RoundTripOf(t, handler, "inline", within, newDocument)
				if answered.Code != http.StatusOK {
					t.Fatalf("the round trip of text within both limits, new_document %v: status=%d body=%.300s",
						newDocument, answered.Code, answered.Body.String())
				}
				if stored := apitest.DecodeBody[core.MarkdownRoundTripResponseForTest](t, answered).Markdown; stored != want {
					t.Fatalf("the round trip, new_document %v, answers %.40q, want the store's spelling %.40q", newDocument, stored, want)
				}
			}
		})
		t.Run("upload", func(t *testing.T) {
			uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, uploads, map[string]string{
				"name": "within.md", "content": within,
			}, "alice")
			if uploaded.Code != http.StatusCreated {
				t.Fatalf("the upload of text within both limits: status=%d body=%.300s", uploaded.Code, uploaded.Body.String())
			}
			artifact := apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, uploaded).Artifact
			if markdown := testserver.DocumentMarkdown(t, handler, artifact.ID); markdown != want {
				t.Fatalf("the upload stored %.40q, want the round trip's answer %.40q", markdown, want)
			}
		})
	})
}

func requireReplacementAnswer(t *testing.T, kind string, test apitest.RoundTripRefusal, stored func() string, asked, unasked *httptest.ResponseRecorder) {
	t.Helper()
	mark := unasked.Header().Get(contracts.TextRefusalHeader)
	code, message := testserver.RefusalOf(t, unasked)
	switch {
	case test.Scope == apitest.UploadScope:
		askedCode, askedMessage := testserver.RefusalOf(t, asked)
		if unasked.Code != asked.Code || code != askedCode || message != askedMessage || mark != core.TextRefusalMarkForTest {
			t.Fatalf("the round trip of the %s without new_document: status=%d %s=%q body=%.300s, want the refusal with it, %d %s %.200q, marked %q",
				kind, unasked.Code, contracts.TextRefusalHeader, mark, unasked.Body.String(), asked.Code, askedCode, askedMessage, core.TextRefusalMarkForTest)
		}
	case test.Replaced.Status != 0:
		if unasked.Code != test.Replaced.Status || code != test.Replaced.Code || !strings.Contains(message, test.Replaced.Words) ||
			mark != core.TextRefusalMarkForTest {
			t.Fatalf("the round trip of the %s without new_document: status=%d %s=%q body=%.300s, want %d %s naming %q, marked %q",
				kind, unasked.Code, contracts.TextRefusalHeader, mark, unasked.Body.String(),
				test.Replaced.Status, test.Replaced.Code, test.Replaced.Words, core.TextRefusalMarkForTest)
		}
	default:
		if unasked.Code != http.StatusOK || mark != "" {
			t.Fatalf("the round trip of the %s without new_document: status=%d %s=%q body=%.300s, want 200 and no mark",
				kind, unasked.Code, contracts.TextRefusalHeader, mark, unasked.Body.String())
		}
		answered, want := apitest.DecodeBody[core.MarkdownRoundTripResponseForTest](t, unasked).Markdown, test.Replaced.Rendering
		if want != "" {
			answered = mintedBlockIDs.ReplaceAllString(answered, "minted")
		} else {
			want = stored()
		}
		if answered != want {
			t.Fatalf("the round trip of the %s without new_document answers %d bytes %.200q, want %d bytes %.200q",
				kind, len(answered), answered, len(want), want)
		}
	}
}

func TestMarkdownRoundTripWithoutNewDocumentAnswersAReplacementTheUploadStores(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A replacement over a browser's ask", "The spec.\n")
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "Intro.\n")
	apitest.WriteBrowserDocument(t, documentService, artifactID, "Intro.\n\n"+askAfterOptions)
	clientText := func() string {
		t.Helper()
		read := apitest.TextRead(t, handler, "/api/v1/artifacts/"+artifactID+"/text", true)
		if read.Code != http.StatusOK {
			t.Fatalf("read document text: status=%d body=%s", read.Code, read.Body.String())
		}
		return apitest.DecodeBody[struct {
			Markdown string `json:"markdown"`
		}](t, read).Markdown
	}
	held := clientText()
	if !strings.Contains(held, "- SQLite\n\nPick one by Friday.\n") {
		t.Fatalf("the document holds %q, want the browser's ask with a paragraph after its options", held)
	}
	replacement := strings.Replace(held, "Intro.", "Intro, revised.", 1)

	asked := apitest.RoundTripOf(t, handler, "inline", replacement, true)
	code, message := testserver.RefusalOf(t, asked)
	if asked.Code != http.StatusBadRequest || code != "INVALID_ASK_BLOCK" || !strings.Contains(message, "holds a paragraph after its options") ||
		asked.Header().Get(contracts.TextRefusalHeader) != core.TextRefusalMarkForTest {
		t.Fatalf("the round trip of the replacement with new_document: status=%d %s=%q body=%.300s, want 400 INVALID_ASK_BLOCK marked %q",
			asked.Code, contracts.TextRefusalHeader, asked.Header().Get(contracts.TextRefusalHeader), asked.Body.String(), core.TextRefusalMarkForTest)
	}
	asNew := apitest.PostUpload(t, handler, issue.Key, map[string]any{"name": "other.md", "content": replacement})
	if newCode, newMessage := testserver.RefusalOf(t, asNew); asNew.Code != asked.Code || newCode != code || newMessage != message {
		t.Fatalf("the upload of the replacement as a new document answers %d %s %q, want the round trip's %d %s %q",
			asNew.Code, newCode, newMessage, asked.Code, code, message)
	}

	unasked := apitest.RoundTripOf(t, handler, "inline", replacement, false)
	if unasked.Code != http.StatusOK || unasked.Header().Get(contracts.TextRefusalHeader) != "" {
		t.Fatalf("the round trip of the replacement without new_document: status=%d headers=%v body=%.300s, want 200 and no mark",
			unasked.Code, unasked.Header(), unasked.Body.String())
	}
	if answered := apitest.DecodeBody[core.MarkdownRoundTripResponseForTest](t, unasked).Markdown; answered != replacement {
		t.Fatalf("the round trip without new_document answers %q, want its rendering, the text it was given, %q", answered, replacement)
	}

	uploaded := apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": replacement, "precondition": apitest.UploadBase(t, handler, artifactID),
	})
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("the replacement naming the document's token: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	if stored := clientText(); stored != replacement {
		t.Fatalf("the store holds %q after the replacement, want %q", stored, replacement)
	}
}

func TestMarkdownRoundTripWithoutNewDocumentAnswersAReplacementOverARepeatedBlockID(t *testing.T) {
	t.Parallel()
	documentService, handler, _ := testserver.BrowserDocumentService(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A replacement over a repeated block id", "The spec.\n")
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "Intro.\n")
	repeated, err := pmdoc.Parse(apitest.CiCheckBlock("c1", renderedCheck) + "\n" + apitest.CiCheckBlock("c2", renderedCheck))
	if err != nil {
		t.Fatalf("parse the browser's document: %v", err)
	}
	repeated.Children[1].Attrs.BlockID = pmdoc.Some("c1")
	peer := apitest.ConnectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = repeated.Children
		return nil
	})
	apitest.WaitForLiveText(t, documentService, artifactID, repeatedCheckID)
	replace := func(text string) *httptest.ResponseRecorder {
		return apitest.PostUpload(t, handler, issue.Key, map[string]any{
			"name": "notes.md", "content": text, "precondition": apitest.UploadBase(t, handler, artifactID),
		})
	}

	misread := repeatedCheckID + "\n" + misreadRendering
	unasked := apitest.RoundTripOf(t, handler, "inline", misread, false)
	code, message := testserver.RefusalOf(t, unasked)
	if unasked.Code != http.StatusBadRequest || code != "INVALID_MARKDOWN" || !strings.Contains(message, "cannot be read back") ||
		unasked.Header().Get(contracts.TextRefusalHeader) != core.TextRefusalMarkForTest {
		t.Fatalf("the round trip of the repeat beside a rendering no reader reads back, without new_document: status=%d %s=%q body=%.300s, want 400 INVALID_MARKDOWN naming the read-back, marked %q",
			unasked.Code, contracts.TextRefusalHeader, unasked.Header().Get(contracts.TextRefusalHeader), unasked.Body.String(), core.TextRefusalMarkForTest)
	}
	refused := replace(misread)
	if replacedCode, replacedMessage := testserver.RefusalOf(t, refused); refused.Code != unasked.Code || replacedCode != code ||
		replacedMessage != message {
		t.Fatalf("the replacement over the repeat answers %d %s %q, want the round trip's %d %s %q",
			refused.Code, replacedCode, replacedMessage, unasked.Code, code, message)
	}

	unasked = apitest.RoundTripOf(t, handler, "inline", repeatedCheckID, false)
	if unasked.Code != http.StatusOK || unasked.Header().Get(contracts.TextRefusalHeader) != "" {
		t.Fatalf("the round trip of the repeat without new_document: status=%d headers=%v body=%.300s, want 200 and no mark",
			unasked.Code, unasked.Header(), unasked.Body.String())
	}
	answered := apitest.DecodeBody[core.MarkdownRoundTripResponseForTest](t, unasked).Markdown
	if answered == repeatedCheckID || mintedBlockIDs.ReplaceAllString(answered, "minted") != mintedCheckID {
		t.Fatalf("the round trip of the repeat without new_document answers %q, want its rendering, the second block's id minted: %q", answered, mintedCheckID)
	}
	if stored := replace(repeatedCheckID); stored.Code != http.StatusCreated {
		t.Fatalf("the replacement over the repeat: status=%d body=%s", stored.Code, stored.Body.String())
	}
	if held := testserver.DocumentMarkdown(t, handler, artifactID); mintedBlockIDs.ReplaceAllString(held, "minted") != mintedCheckID {
		t.Fatalf("the store holds %q after the replacement, want the round trip's rendering, the second block's id minted: %q", held, mintedCheckID)
	}
}
