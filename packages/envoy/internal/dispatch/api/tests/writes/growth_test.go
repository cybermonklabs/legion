//go:build testhooks

package writes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func roomForOneAnswer() string {
	return strings.Repeat("word ", (pmdoc.MaxDocumentBytes-contracts.DispatchEventBodyMax-2*apitest.AnswerRoomHeadroom)/len("word "))
}

func TestRepeatedInsertsCannotGrowADocumentPastWhatOneUploadMayHold(t *testing.T) {
	t.Parallel()
	t.Logf("growth-slot case=%s phase=parent_running at=%s", t.Name(), time.Now().UTC().Format(time.RFC3339Nano))
	directory := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if directory == "" {
		t.Fatal("the repeated-insert profile needs the Bazel test outputs directory")
	}
	file, err := os.Create(filepath.Join(directory, "repeated-inserts-packed.cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(file); err != nil {
		file.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pprof.StopCPUProfile()
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	tableSpec := "| a | b |\n| - | - |\n| A10 | b |\n"
	before := func(chunk string, inserts int) string {
		return "Before.\n" + strings.Repeat("\n"+chunk, inserts)
	}
	for _, test := range []struct {
		name, spec, after, chunk string
	}{
		{"900 KB of prose", before("", 0), "end", strings.Repeat("word ", 180_000)},
		{"900 KB of a code block's text", before("", 0), "end", "```\n" + strings.Repeat("a line of code, forty bytes long; more\n", 22_500) + "```\n"},
		{"42 KB of )_", before(strings.Repeat(")_", 21_000), 1), "end", strings.Repeat(")_", 21_000)},
		{"a thousand headings", before(strings.Repeat("# a\n", 1_000), 15), "end", strings.Repeat("# a\n", 1_000)},
		{"two thousand hard breaks", before(strings.Repeat("a  \n", 2_000)+"a\n", 7), "end", strings.Repeat("a  \n", 2_000) + "a\n"},
		{"three thousand list items", before(strings.Repeat("- a\n", 3_000), 2), "end", strings.Repeat("- a\n", 3_000)},
		{"a thousand table rows", tableSpec + strings.Repeat("| x | y |\n", 4_000), "A10", strings.Repeat("| x | y |\n", 1_000)},
	} {
		t.Run(test.name, func(t *testing.T) {
			mark := func(phase string) {
				t.Logf("growth-slot case=%s phase=%s at=%s", t.Name(), phase, time.Now().UTC().Format(time.RFC3339Nano))
			}
			mark("before_parallel")
			t.Parallel()
			mark("after_parallel")
			t.Cleanup(func() { mark("cleanup_done") })
			defer mark("requests_done")
			server := testserver.NewTestHandler(t)
			mark("handler_ready")
			var edit atomic.Uint32
			fixture := strings.TrimPrefix(t.Name(), "TestRepeatedInsertsCannotGrowADocumentPastWhatOneUploadMayHold/")
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				operation := r.Method + " " + path.Base(r.URL.Path)
				if operation == "POST edits" {
					operation += " " + strconv.FormatUint(uint64(edit.Add(1)), 10)
				}
				pprof.Do(r.Context(), pprof.Labels("fixture", fixture, "request", operation), func(ctx context.Context) {
					server.ServeHTTP(w, r.WithContext(ctx))
				})
			})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Repeated growth", test.spec)
			const inserts = 2
			refused := 0
			for index := range inserts {
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": test.after, "markdown": test.chunk}},
				}, "alice")
				if response.Code == http.StatusOK {
					continue
				}
				if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"code":"CAP_EXCEEDED"`) ||
					!strings.Contains(response.Body.String(), "shorten the change, or split the document") {
					t.Fatalf("insert %d: status=%d body=%.500s, want 200 or 413 CAP_EXCEEDED saying to shorten the change", index+1, response.Code, response.Body.String())
				}
				refused = index + 1
				t.Logf("insert %d refused: %.300s", refused, response.Body.String())
				break
			}
			if refused == 0 {
				t.Fatalf("all %d inserts were taken, want the document's growth refused", inserts)
			}
			if refused == 1 {
				t.Fatalf("the first insert was refused, want it taken: the document was made to have room for one more insert, so the second shows writes adding up")
			}
			text := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
			if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("/blocks after insert %d was refused: status=%d body=%.300s, want 200", refused, response.Code, response.Body.String())
			}
			uploaded := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "spec.md", "precondition": apitest.UploadBaseField(t, handler, issue.PrimaryArtifactID)}, "spec.md", "text/markdown", []byte(text), "alice")
			if uploaded.Code != http.StatusCreated {
				t.Fatalf("upload of the document's own %d-byte text: status=%d body=%.500s, want 201", len(text), uploaded.Code, uploaded.Body.String())
			}
		})
	}
}

func TestANewDocumentWhoseRenderingPassesTheCapIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	headings := func(width int) []byte {
		return []byte(strings.Repeat("# "+strings.Repeat("a", width-3)+"\n", 16_384))
	}
	upload := func(name string, markdown []byte) *httptest.ResponseRecorder {
		return apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": name}, "body.md", "text/markdown", markdown, "alice")
	}
	if markdown := headings(64); len(markdown) != 1<<20 {
		t.Fatalf("the headings are %d bytes, want exactly 1 MiB", len(markdown))
	}
	if response := upload("long.md", headings(64)); !apitest.RefusedTooLarge(t, response) || !strings.Contains(response.Body.String(), "a markdown document is at most 1 MiB (1048576 bytes), and this change would make the document's markdown 1064959 bytes") {
		t.Fatalf("a new document whose rendering passes 1 MiB: status=%d body=%.400s, want 413 CAP_EXCEEDED naming the cap and the rendering's 1,064,959 bytes", response.Code, response.Body.String())
	}
	if listing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts", nil, "alice"); strings.Contains(listing.Body.String(), "long.md") {
		t.Fatalf("the refused document left an artifact behind: %.300s", listing.Body.String())
	}
	if response := upload("short.md", headings(62)); response.Code != http.StatusCreated {
		t.Fatalf("a new document whose rendering fits: status=%d body=%.400s, want 201", response.Code, response.Body.String())
	}
}

func TestAnAcceptCannotGrowADocumentPastWhatOneDocumentMayHold(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const last, added = "\n\n# target\n", " **and more**"
	words := strings.Repeat("word ", (pmdoc.MaxDocumentBytes-len(last)-len(added)/2)/len("word "))
	spec := strings.TrimSuffix(words, " ") + "." + last
	if room := pmdoc.MaxDocumentBytes - len(spec); room < 0 || room >= len(added) {
		t.Fatalf("the document has room for %d bytes, want fewer than the %d the suggestion adds", room, len(added))
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Accepted growth", "# target\n")
	uploaded := apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "spec.md", "precondition": apitest.UploadBaseField(t, handler, issue.PrimaryArtifactID)}, "spec.md", "text/markdown", []byte(spec), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload of the %d-byte text: status=%d body=%.500s, want 201", len(spec), uploaded.Code, uploaded.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":       "more",
		"anchor":     map[string]any{"artifact": "spec", "quote": "target"},
		"suggestion": map[string]string{"replace_with": "target" + added},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("suggest: status=%d body=%.300s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, created)
	accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
	if accepted.Code != http.StatusRequestEntityTooLarge || !strings.Contains(accepted.Body.String(), `"code":"CAP_EXCEEDED"`) ||
		!strings.Contains(accepted.Body.String(), "shorten the change, or split the document") {
		t.Fatalf("accept: status=%d body=%.500s, want 413 CAP_EXCEEDED saying to shorten the change", accepted.Code, accepted.Body.String())
	}
	if text := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); !strings.HasSuffix(text, "# target\n") {
		t.Fatalf("the document after the refused accept ends %q, want its own last heading", text[max(0, len(text)-40):])
	}
}

func TestAskEditsCannotGrowADocumentPastWhatOneUploadMayHold(t *testing.T) {
	t.Parallel()
	prose := strings.Repeat("word ", (contracts.DispatchEventBodyMax-len("Question 0?")-len("A"))/len("word "))
	handler, _ := testserver.BlockAskHandler(t)
	const asks = 2
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask growth", openAsksSpecWithRoomForOne(asks))
	refused := 0
	for index := range asks {
		blockID := fmt.Sprintf("ask-%d", index)
		apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, blockID, fmt.Sprintf("Question %d?", index))
		askID := apitest.BlockAskID(t, handler, issue.Key, blockID)
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
			"options": []map[string]string{{"label": "A", "description": prose}},
		}, "alice")
		if response.Code == http.StatusOK && refused == 0 {
			continue
		}
		if !apitest.RefusedTooLarge(t, response) || !strings.Contains(response.Body.String(), "shorten the change, or split the document") {
			t.Fatalf("edit %d: status=%d body=%.500s, want 200 until one is refused with 413 CAP_EXCEEDED saying to shorten the change, as the document service words it, and 413 after it", index+1, response.Code, response.Body.String())
		}
		if ask := testserver.ReadBlockAsk(t, handler, askID); ask.State != "open" || len(ask.Options) != 0 {
			t.Fatalf("the ask after its refused edit = %#v, want it as it was", ask)
		}
		if refused == 0 {
			refused = index + 1
			t.Logf("edit %d refused: %.300s", refused, response.Body.String())
		}
	}
	if refused == 0 {
		t.Fatalf("all %d edits were taken, want the document's growth refused", asks)
	}
	for _, read := range []string{"/text", "/blocks"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+read, nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s after edit %d was refused: status=%d body=%.300s, want 200", read, refused, response.Code, response.Body.String())
		}
	}
	if text := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); len(text) > 1<<20 {
		t.Fatalf("the document's markdown is %d bytes, past the 1 MiB one upload may hold", len(text))
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it reads the whole process's heap statistics (runtime.ReadMemStats, TotalAlloc) around its request, which every goroutine's allocations move.
func TestAnAsksTextIsWeighedBeforeItIsRendered(t *testing.T) {
	handler, _ := testserver.BlockAskHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask text", openAsksSpec(1))
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "ask-0", "Question 0?")
	askID := apitest.BlockAskID(t, handler, issue.Key, "ask-0")
	room := contracts.DispatchEventBodyMax - len("Question 0?") - len("A")
	edit := func(description string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
			"options": []map[string]string{{"label": "A", "description": description}},
		}, "alice")
	}
	for _, description := range []struct{ name, text string }{
		{"400 KB of )_", strings.Repeat(")_", 200_000)},
		{"40,000 lines", strings.Repeat("a\n", 40_000)},
	} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		response := edit(description.text)
		runtime.ReadMemStats(&after)
		testserver.AssertCapExceeded(t, "an option description of "+description.name, response, "question and options",
			text.Units16(description.text)+len("Question 0?")+len("A"), contracts.DispatchEventBodyMax, "")
		if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 160<<20 {
			t.Errorf("refusing an option description of %s allocated %d MiB, want at most 160 MiB", description.name, allocated>>20)
		}
		if ask := testserver.ReadBlockAsk(t, handler, askID); ask.State != "open" || len(ask.Options) != 0 {
			t.Fatalf("the ask after its refused edit = %#v, want it as it was", ask)
		}
	}
	if response := edit(strings.Repeat("word, ", room/len("word, "))); response.Code != http.StatusOK {
		t.Fatalf("an option description at the ask bound: status=%d body=%.300s, want 200", response.Code, response.Body.String())
	}
}

func TestAnAnswerTheDocumentHasNoRoomForIsKeptWholeOnItsAskAndBesideTheText(t *testing.T) {
	t.Parallel()
	t.Run("words", func(t *testing.T) {
		t.Parallel()
		mark := func(phase string) {
			t.Logf("growth-predecessor phase=%s at=%s", phase, time.Now().UTC().Format(time.RFC3339Nano))
		}
		mark("after_parallel")
		t.Cleanup(func() { mark("cleanup_done") })
		defer mark("requests_done")
		prose := apitest.BoundedAnswer()
		server, _ := testserver.BlockAskHandler(t)
		mark("handler_ready")
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			started := time.Now()
			operation := r.Method + " " + path.Base(r.URL.Path)
			pprof.Do(r.Context(), pprof.Labels("fixture", "whole-answer-words", "request", operation), func(ctx context.Context) {
				server.ServeHTTP(w, r.WithContext(ctx))
			})
			t.Logf("growth-predecessor request=%q elapsed_us=%d", operation, time.Since(started).Microseconds())
		})
		const asks = 2
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answer growth", openAsksSpecWithRoomForOne(asks))
		for index := range asks {
			blockID := fmt.Sprintf("ask-%d", index)
			mark("inbox_wait_start")
			apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, blockID, fmt.Sprintf("Question %d?", index))
			mark("inbox_wait_end")
			askID := apitest.BlockAskID(t, handler, issue.Key, blockID)
			if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"text": prose}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("answer %d: status=%d body=%.300s, want 200", index+1, response.Code, response.Body.String())
			}
			if ask := testserver.ReadBlockAsk(t, handler, askID); ask.State != "answered" || ask.Answer == nil || ask.Answer.Text == nil || *ask.Answer.Text != prose {
				t.Fatalf("ask %d after its answer = %#v, want it answered with the whole text", index+1, ask)
			}
		}
		text := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
		if len(text) > 1<<20 {
			t.Fatalf("the answers left a %d-byte document, past the 1 MiB one upload may hold", len(text))
		}
		shown := apitest.AgentText(t, handler, issue.PrimaryArtifactID)
		for index := range asks {
			if !strings.Contains(shown, fmt.Sprintf(`#ask-%d state="answered" answered_by="alice" answered_at="`, index)) || strings.Count(shown, ` answer="`+prose+`"`) != asks {
				t.Fatalf("the asks the text answers read %.600s, want each answered by alice with the whole answer", shown[strings.Index(shown, "\nasks:\n"):])
			}
		}
	})
	t.Run("a choice of an option at the ask bound", func(t *testing.T) {
		t.Parallel()
		handler, _ := testserver.BlockAskHandler(t)
		label := "a" + strings.Repeat(">", contracts.DispatchEventBodyMax-len("Which?")-1)
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "TEST project"}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
		}
		created := literalRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "TEST", "title": "A long option",
			"spec": strings.Repeat("word ", 180_000) + "\n\n:::ask{#ask-0 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- " + label + "\n:::\n",
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("create issue: status=%d body=%.300s", created.Code, created.Body.String())
		}
		issue := apitest.DecodeBody[struct {
			Key               string `json:"key"`
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}](t, created)
		apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "ask-0", "Which?")
		askID := apitest.BlockAskID(t, handler, issue.Key, "ask-0")
		if response := literalRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"selected": []string{label}, "expected_edited_at": nil}); response.Code != http.StatusOK {
			t.Fatalf("answer with the long option: status=%d body=%.300s, want 200", response.Code, response.Body.String())
		}
		if ask := testserver.ReadBlockAsk(t, handler, askID); ask.State != "answered" || ask.Answer == nil || len(ask.Answer.Selected) != 1 || ask.Answer.Selected[0] != label {
			t.Fatalf("the ask after its answer = %.300v, want it answered with the long option", ask)
		}
		text := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
		if len(text) > 1<<20 {
			t.Fatalf("one choice left a %d-byte document, past the 1 MiB one upload may hold", len(text))
		}
		selected, _ := json.Marshal([]string{label})
		if shown := apitest.AgentText(t, handler, issue.PrimaryArtifactID); !strings.Contains(shown, `#ask-0 state="answered" answered_by="alice" answered_at="`) || !strings.Contains(shown, " selected="+string(selected)+"\n") {
			t.Fatalf("the asks the text answers read %.300s, want ask-0 answered by alice choosing the long option", shown[strings.Index(shown, "\nasks:\n"):])
		}
	})
}

func TestAnUploadedDecisionBlockIsHeldToTheSameBoundAsAnAskRoute(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockAskHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "TEST project"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	const option = "- Ship: Release it"
	spec := func(units int) string {
		return ":::ask{#ask-0 urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
			strings.Repeat("q", units-len("Ship")-len("Release it")) + "\n\n" + option + "\n:::\n"
	}
	upload := func(title, text string) *httptest.ResponseRecorder {
		return literalRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "TEST", "title": title, "spec": text,
		})
	}
	refused := upload("One unit over", spec(contracts.DispatchEventBodyMax+1))
	body := refused.Body.String()
	want := fmt.Sprintf(`ask block \"ask-0\" is 1 characters over the %d-character limit on its question and options (%d/%d)`,
		contracts.DispatchEventBodyMax, contracts.DispatchEventBodyMax+1, contracts.DispatchEventBodyMax)
	if refused.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"INVALID_ASK_BLOCK"`) || !strings.Contains(body, want) {
		t.Fatalf("a spec one unit over the ask bound: status=%d body=%.400s, want 400 INVALID_ASK_BLOCK %q", refused.Code, body, want)
	}
	accepted := upload("At the bound", spec(contracts.DispatchEventBodyMax))
	if accepted.Code != http.StatusCreated {
		t.Fatalf("a spec at the ask bound: status=%d body=%.400s", accepted.Code, accepted.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, accepted)
	if issue.Key != "TEST-1" {
		t.Fatalf("the accepted spec is issue %s, want TEST-1: the refused upload wrote an issue", issue.Key)
	}
}

func openAsksSpec(asks int) string {
	var spec strings.Builder
	spec.WriteString("Context\n")
	for index := range asks {
		fmt.Fprintf(&spec, "\n:::ask{#ask-%d urgency=\"med\" multiple=\"false\" state=\"open\"}\nQuestion %d?\n:::\n", index, index)
	}
	return spec.String()
}

func openAsksSpecWithRoomForOne(asks int) string {
	return roomForOneAnswer() + "\n" + openAsksSpec(asks)
}

func literalRequest(t *testing.T, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(body); err != nil {
		t.Fatalf("encode request body: %v", err)
	}
	request := httptest.NewRequest(method, target, &encoded)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestSuggestionsCannotGrowADocumentsMarginPastWhatItMayHold(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	var words strings.Builder
	for index := range 100 {
		fmt.Fprintf(&words, "q%02dx ", index)
	}
	spec := words.String() + "\n"
	suggest := func(t *testing.T, issue string, quote int, replacement string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body":       "a suggestion",
			"anchor":     map[string]any{"artifact": "spec", "quote": fmt.Sprintf("q%02dx", quote)},
			"suggestion": map[string]string{"replace_with": replacement},
		}, "alice")
	}

	t.Run("a suggestion past either bound", func(t *testing.T) {
		t.Parallel()
		refused := func(response *httptest.ResponseRecorder, want string) {
			t.Helper()
			if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"code":"CAP_EXCEEDED"`) || !strings.Contains(response.Body.String(), want) {
				t.Fatalf("status=%d body=%.500s, want 413 CAP_EXCEEDED saying %q", response.Code, response.Body.String(), want)
			}
		}
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Margin", spec)
		stored := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
		refused(suggest(t, issue.Key, 0, strings.Repeat("a", 300_000)), "holds at most 256 KiB (262144 bytes) of text")
		for index := range 4 {
			if response := suggest(t, issue.Key, index+1, strings.Repeat("a", 230_000)); response.Code != http.StatusCreated {
				t.Fatalf("suggestion %d of four that fit the margin: status=%d body=%.300s", index+1, response.Code, response.Body.String())
			}
		}
		refused(suggest(t, issue.Key, 5, strings.Repeat("a", 230_000)), "a document's margin holds at most 1 MiB (1048576 bytes)")
		for _, read := range []string{"/text", "/blocks"} {
			if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+read, nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("%s after the refused suggestion: status=%d body=%.300s", read, response.Code, response.Body.String())
			}
		}
		if text := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); text != stored {
			t.Fatalf("the document after the suggestions reads %q, want it as it was, %q", text, stored)
		}
	})
	t.Run("ordinary use", func(t *testing.T) {
		t.Parallel()
		ordinary := apitest.CreateInteractionIssue(t, handler, "ORD", "Ordinary margin", spec)
		sentence := strings.Repeat("A sentence of ordinary length. ", 16)
		for index := range 60 {
			var response *httptest.ResponseRecorder
			if index%3 == 0 {
				response = suggest(t, ordinary.Key, index, sentence)
			} else {
				response = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+ordinary.Key+"/comments", map[string]any{
					"body":   sentence,
					"anchor": map[string]any{"artifact": "spec", "quote": fmt.Sprintf("q%02dx", index)},
				}, "alice")
			}
			if response.Code != http.StatusCreated {
				t.Fatalf("ordinary comment %d: status=%d body=%.300s", index+1, response.Code, response.Body.String())
			}
			if index%5 == 0 {
				root := apitest.DecodeBody[model.Comment](t, response)
				reply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+ordinary.Key+"/comments", map[string]any{"body": sentence, "reply_to": root.ID}, "alice")
				if reply.Code != http.StatusCreated {
					t.Fatalf("a reply to comment %d: status=%d body=%.300s", index+1, reply.Code, reply.Body.String())
				}
			}
		}
	})
}

func TestAnchorMarksCannotGrowALiveDocumentPastWhatItsMarksMayCarry(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	words := make([]string, 12)
	for index := range words {
		words[index] = fmt.Sprintf("word%02d", index)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Anchors", strings.Join(words, " ")+"\n")
	const limit, person = 1 << 20, "user:"
	agentsMark := len("00000000-0000-0000-0000-000000000000") + len("unknown")
	filled := 0
	for left := limit - agentsMark; left > 0; filled++ {
		id, size := fmt.Sprintf("fill-%d", filled), min(left, 200_000)
		apitest.WriteCraftedMark(t, database, deps.Docs.(*docs.Service), issue.PrimaryArtifactID, pmdoc.Mark{
			Type: string(docs.MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{
				ID: pmdoc.Some(id), By: pmdoc.Some(person + strings.Repeat("a", size-len(id)-len(person))),
			}},
		}, words[filled])
		left -= size
	}

	target := "/api/v1/issues/" + issue.Key + "/asks"
	question := func(index int) map[string]any {
		return map[string]any{"question": "Why " + words[index] + "?", "anchor": map[string]any{"artifact": "spec", "quote": words[index]}}
	}
	byAgent := func(index int) *httptest.ResponseRecorder {
		body := question(index)
		body["actor"] = apitest.SessionActor()
		return apitest.SessionRequest(t, handler, http.MethodPost, target, body)
	}
	if response := byAgent(filled); response.Code != http.StatusCreated {
		t.Fatalf("an agent's ask whose mark fills the last %d bytes: status=%d body=%.500s, want 201", agentsMark, response.Code, response.Body.String())
	}
	full := fmt.Sprintf("(they carried %d)", limit)
	for index := filled + 1; index < len(words); index++ {
		for _, ask := range []struct {
			by       string
			response *httptest.ResponseRecorder
		}{
			{"an agent", byAgent(index)},
			{"a person", apitest.DispatchRequest(t, handler, http.MethodPost, target, question(index), "alice")},
		} {
			if !apitest.RefusedTooLarge(t, ask.response) || !strings.Contains(ask.response.Body.String(), "carry at most 1 MiB") || !strings.Contains(ask.response.Body.String(), full) {
				t.Fatalf("the ask of %s on %s, over full marks: status=%d body=%.500s, want 413 CAP_EXCEEDED naming the marks' bound and %q", ask.by, words[index], ask.response.Code, ask.response.Body.String(), full)
			}
		}
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the document's text after the refused anchors: status=%d body=%.300s", response.Code, response.Body.String())
	}
}
