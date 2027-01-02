//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func instructionsBlock(instructions string) string {
	return "<reader_instructions>\n" + instructions + "\n</reader_instructions>"
}

// A Rewrite's instructions hold at most 2,000 characters, counted as code points once the white
// space at both ends is trimmed: 2,001 are refused before any run starts, and 2,000 start one,
// which keeps them trimmed. A Rewrite with no body, with an empty body of unknown length (sent
// chunked), with `{}` and with white space alone, each start a run with none.
func TestInstructionsOverTheirBoundAreRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"}, modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: apitest.KeptAgainst(t)}})
	id := rig.Ask(apitest.RewriteQuestion)
	over := " " + strings.Repeat("é", 1_000) + strings.Repeat("😀", 1_001) + "\n"
	refused := rig.RewriteWith(id, map[string]any{"instructions": over})
	testserver.AssertCapExceeded(t, "a Rewrite's instructions", refused, "instructions", askroutes.MaxInstructions+1, askroutes.MaxInstructions, "")
	replaced := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/asks/"+id+"/instructed-rewrites", map[string]any{"instructions": over}, "alice")
	if replaced.Code != http.StatusBadRequest {
		t.Fatalf("2,001 characters at the replaced route: %d %s, want 400", replaced.Code, replaced.Body.String())
	}
	apitest.WantCode(t, replaced, "REWRITE_INSTRUCTIONS_TOO_LONG")
	if runs := apitest.CountRows(t, rig.Database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
		t.Fatalf("%d runs after the refused Rewrite, want none", runs)
	}

	inside := strings.Repeat("é", 1_000) + strings.Repeat("😀", 1_000)
	started := rig.RewriteWith(id, map[string]any{"instructions": "  " + inside + "  "})
	if started.Code != http.StatusAccepted {
		t.Fatalf("2,000 characters: %d %s, want 202", started.Code, started.Body.String())
	}
	if answer := apitest.DecodeBody[askroutes.AskRewriteAnswer](t, started); !answer.Started || answer.Rewrite.Instructions != inside {
		t.Fatalf("2,000 characters answered started %v with %d bytes of instructions, want a run started with the %d trimmed",
			answer.Started, len(answer.Rewrite.Instructions), len(inside))
	}
	rig.WaitRewrite(id, model.RewriteRewritten)
	if got := rig.InstructionsOf(id); got == nil || *got != inside {
		t.Fatalf("the run of 2,000 characters keeps instructions %v, want them trimmed", got)
	}

	for _, request := range []struct {
		name string
		send func(id string) *httptest.ResponseRecorder
	}{
		{"no body", rig.RewriteWithout},
		{"an empty body of unknown length", rig.RewriteUnsized},
		{"`{}`", func(id string) *httptest.ResponseRecorder { return rig.RewriteWith(id, map[string]any{}) }},
		{"white space alone", func(id string) *httptest.ResponseRecorder {
			return rig.RewriteWith(id, map[string]any{"instructions": " \n\t "})
		}},
	} {
		asked := rig.Ask(apitest.RewriteQuestion)
		response := request.send(asked)
		if response.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s, want 202", request.name, response.Code, response.Body.String())
		}
		if answer := apitest.DecodeBody[askroutes.AskRewriteAnswer](t, response); !answer.Started || answer.Rewrite.Instructions != "" {
			t.Fatalf("%s answered %+v, want a run started with no instructions", request.name, answer)
		}
		rig.WaitRewrite(asked, model.RewriteRewritten)
		if got := rig.InstructionsOf(asked); got != nil {
			t.Fatalf("%s: the run keeps instructions %q, want none", request.name, *got)
		}
	}
	for _, request := range rig.RewriteRequests() {
		if strings.Count(request.Text, "<reader_instructions>") > 1 {
			t.Fatalf("a rewrite request holds more than one instructions block:\n%s", request.Text)
		}
	}
	if with := countContaining(rig.RewriteRequests(), "<reader_instructions>"); with != 1 {
		t.Fatalf("%d rewrite requests hold an instructions block, want the one run that had instructions", with)
	}
}

// POST /asks/{id}/rewrites takes no body. An empty one and one of white space alone are the
// Rewrite with no instructions; a body that holds anything else, `{}` among them, since no page of
// any release sends one, is refused before the ask is read, naming what it holds and, where it
// holds instructions, the route they go to. A refused request starts no run and asks no model.
func TestARewriteTakesNoBody(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	contract, rewrites := testserver.NewTourContract(t), testserver.TableRoute(t, "POST /api/v2/asks/{id}/rewrites")
	for _, row := range []struct {
		name, body string
		names      []string
	}{
		{"instructions", `{"instructions":"x"}`, []string{`"instructions"`, "POST /asks/{id}/instructed-rewrites"}},
		{"a member it does not know", `{"foo":1}`, []string{`"foo"`}},
		{"an object of no member", `{}`, []string{"an empty JSON object"}},
		{"two members", `{"foo":1,"bar":null}`, []string{`the members "bar", "foo"`}},
		{"no JSON object", `"Make it shorter."`, []string{"a JSON string"}},
		{"a list", `[{"foo":1}]`, []string{"a JSON array"}},
		{"null", `null`, []string{"JSON null"}},
		{"a number no float holds", `{"foo":1e999}`, []string{"bytes that are not JSON"}},
	} {
		id := rig.Ask(apitest.RewriteQuestion)
		refused := httptest.NewRecorder()
		rig.Handler.ServeHTTP(refused, apitest.RawDispatchRequest(http.MethodPost, "/api/v2/asks/"+id+"/rewrites", row.body, "alice"))
		contract.HoldStatusOrDefault(t, rewrites, refused)
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused)
		for _, name := range row.names {
			if refused.Code != http.StatusBadRequest || refusal.Code != "INVALID_JSON" || !strings.Contains(refusal.Error, name) {
				t.Errorf("%s: answered %d %s %q, want 400 INVALID_JSON naming %s", row.name, refused.Code, refusal.Code, refusal.Error, name)
			}
		}
		if runs := apitest.CountRows(t, rig.Database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
			t.Errorf("%s: %d runs after the refused Rewrite, want none", row.name, runs)
		}
	}
	if asked := len(rig.RewriteRequests()); asked != 0 {
		t.Fatalf("the refused Rewrites asked the model %d times, want none", asked)
	}

	for _, row := range []struct{ name, body string }{{"an empty body", ""}, {"white space alone", " \n\t "}} {
		id := rig.Ask(apitest.RewriteQuestion)
		started := httptest.NewRecorder()
		rig.Handler.ServeHTTP(started, apitest.RawDispatchRequest(http.MethodPost, "/api/v2/asks/"+id+"/rewrites", row.body, "alice"))
		if started.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s, want 202", row.name, started.Code, started.Body.String())
		}
		contract.Hold(t, rewrites, started)
		if answer := apitest.DecodeBody[askroutes.AskRewriteAnswer](t, started); !answer.Started || answer.Rewrite.Instructions != "" {
			t.Fatalf("%s answered %+v, want a run started with no instructions", row.name, answer)
		}
		rig.WaitRewrite(id, model.RewriteRewritten)
	}
}

// PUT /asks/{id}/rewrite refuses a body whose instructions it cannot read, before the ask is read:
// one that holds a member the route does not declare, named, such as a misspelled
// "instruction", and instructions of null. Each would otherwise be a Rewrite with no instructions,
// answered 202, of words no run read. No run starts and no model is asked.
func TestAnInstructedRewriteBodyItCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	for _, row := range []struct {
		name  string
		body  any
		names string
		input string
	}{
		{"a misspelled member", map[string]any{"instruction": "Make it shorter."}, `PUT /asks/{id}/rewrite takes instructions alone, and this body also holds "instruction"`, "instruction"},
		{"a member beside the instructions", map[string]any{"instructions": "Make it shorter.", "tone": "warm"}, `"tone"`, "tone"},
		{"instructions of null", map[string]any{"instructions": nil}, "instructions are null", "instructions"},
		{"a body of null", json.RawMessage("null"), "the body is JSON null", ""},
	} {
		id := rig.Ask(apitest.RewriteQuestion)
		refused := rig.RewriteWith(id, row.body)
		if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_INPUT" || !strings.Contains(text, row.names) {
			t.Errorf("%s: answered %d %s %q, want 400 INVALID_INPUT naming %s", row.name, refused.Code, code, text, row.names)
		}
		if input := apitest.DecodeBody[struct{ Input string }](t, refused).Input; input != row.input {
			t.Errorf("%s: the refusal has the input %q, want %q", row.name, input, row.input)
		}
		if runs := apitest.CountRows(t, rig.Database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
			t.Errorf("%s: %d runs after the refused Rewrite, want none", row.name, runs)
		}
	}
	if asked := len(rig.RewriteRequests()); asked != 0 {
		t.Fatalf("the refused Rewrites asked the model %d times, want none", asked)
	}
}

// A person who cannot read an ask's private project is answered of it exactly as of an ask that
// does not exist, whatever body a Rewrite request sends: a body a route refuses
// gets one answer, status and body, for both, so the refusal tells no one the private ask is there,
// and a body each route takes gets the 404 of an id no ask has. The project's owner then has the
// ask rewritten, so the hidden ask is one that is there to be told apart from the missing one.
func TestARewriteOfAnAskTheCallerCannotReadAnswersAsAMissingAsk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"steer"})
	hidden := rig.Ask(apitest.RewriteQuestion)
	const missing = "00000000-0000-4000-8000-000000000001"
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update projects set owner = 'alice', visibility = 'private' where key = (select project_key from issues where key = $1)`,
		rig.Issue); err != nil {
		t.Fatalf("make the ask's project private: %v", err)
	}
	over, err := json.Marshal(map[string]string{"instructions": strings.Repeat("a", 2_001)})
	if err != nil {
		t.Fatalf("encode instructions over their bound: %v", err)
	}
	for _, row := range []struct {
		name, method, route, body string
		status                    int
		code                      string
	}{
		{"a Rewrite with a member it does not declare", http.MethodPut, "rewrite", `{"instruction":"x"}`, http.StatusBadRequest, "INVALID_INPUT"},
		{"a Rewrite of instructions over their bound", http.MethodPut, "rewrite", string(over), http.StatusBadRequest, "CAP_EXCEEDED"},
		{"a Rewrite with no body", http.MethodPut, "rewrite", "", http.StatusNotFound, "ASK_NOT_FOUND"},
		{"a Rewrite with instructions", http.MethodPut, "rewrite", `{"instructions":"Make it shorter."}`, http.StatusNotFound, "ASK_NOT_FOUND"},
		{"a plain Rewrite with a body", http.MethodPost, "rewrites", `{"foo":1}`, http.StatusBadRequest, "INVALID_JSON"},
		{"a plain Rewrite", http.MethodPost, "rewrites", "", http.StatusNotFound, "NOT_FOUND"},
		{"an instructed Rewrite with a member it does not declare", http.MethodPost, "instructed-rewrites", `{"instruction":"x"}`, http.StatusBadRequest, "INVALID_JSON"},
		{"an instructed Rewrite", http.MethodPost, "instructed-rewrites", `{"instructions":"Make it shorter."}`, http.StatusNotFound, "NOT_FOUND"},
	} {
		answer := func(id string) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, apitest.RawDispatchRequest(row.method, "/api/v2/asks/"+id+"/"+row.route, row.body, "bob"))
			return response
		}
		absent, private := answer(missing), answer(hidden)
		if want := strings.ReplaceAll(absent.Body.String(), missing, hidden); absent.Code != row.status ||
			private.Code != absent.Code || private.Body.String() != want {
			t.Errorf("%s: an ask in a private project bob cannot read answers %d %s, and an ask that does not exist %d %s, want one answer, %d",
				row.name, private.Code, private.Body.String(), absent.Code, absent.Body.String(), row.status)
		}
		apitest.WantCode(t, absent, row.code)
	}
	if runs := apitest.CountRows(t, rig.Database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, hidden); runs != 0 {
		t.Fatalf("bob's requests left %d runs of the hidden ask, want none", runs)
	}
	if owner := rig.RewriteWithout(hidden); owner.Code != http.StatusAccepted {
		t.Fatalf("the project's owner's Rewrite of the hidden ask: %d %s, want 202", owner.Code, owner.Body.String())
	}
	rig.WaitRewrite(hidden, model.RewriteRewritten)
}

// POST /asks/{id}/rewrites takes no body, so the document declares none for it, and a client
// generated from it sends none; PUT /asks/{id}/rewrite and POST /asks/{id}/instructed-rewrites
// declare theirs, which they do not require, since no body is a Rewrite with no instructions.
func TestTheDocumentDeclaresTheBodiesThatHoldInstructions(t *testing.T) {
	t.Parallel()
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(testserver.RenderOpenAPI(t, core.ApiV2ForTest), &document); err != nil {
		t.Fatalf("read the /api/v2 document: %v", err)
	}
	bodyOf := func(method, route string) (declared, required bool) {
		t.Helper()
		described, ok := document.Paths["/api/v2"+route][method]
		if !ok {
			t.Fatalf("the /api/v2 document describes no %s %s", method, route)
		}
		var operation struct {
			RequestBody *struct {
				Required bool `json:"required"`
			} `json:"requestBody"`
		}
		if err := json.Unmarshal(described, &operation); err != nil {
			t.Fatalf("read %s %s: %v", method, route, err)
		}
		return operation.RequestBody != nil, operation.RequestBody != nil && operation.RequestBody.Required
	}
	if declared, _ := bodyOf("post", "/asks/{id}/rewrites"); declared {
		t.Error("the /api/v2 document declares a request body for POST /asks/{id}/rewrites, which takes none")
	}
	for _, route := range []struct{ method, pattern string }{{"put", "/asks/{id}/rewrite"}, {"post", "/asks/{id}/instructed-rewrites"}} {
		if declared, required := bodyOf(route.method, route.pattern); !declared || required {
			t.Errorf("the /api/v2 document declares the body of %s %s %v and required %v, want declared and not required",
				route.method, route.pattern, declared, required)
		}
	}
}

// The route reads its body itself, since a plain Rewrite takes none.
func TestARewriteRefusesABodyPastItsLimitAsEveryRouteDoes(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, nil)
	id := rig.Ask(apitest.RewriteQuestion)
	for _, key := range []string{"", "rewrite-press-1"} {
		request := apitest.RawDispatchRequest(http.MethodPost, "/api/v2/asks/"+id+"/rewrites", strings.Repeat(" ", int(core.MaxJSONRequestBytes)+1), "alice")
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusRequestEntityTooLarge || code != "REQUEST_TOO_LARGE" {
			t.Errorf("under the key %q: %d %s, want 413 REQUEST_TOO_LARGE", key, response.Code, response.Body.String())
		}
	}
	if runs := apitest.CountRows(t, rig.Database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
		t.Errorf("%d runs after the refused rewrites, want none", runs)
	}
}

func countContaining(requests []modeltest.Request, text string) int {
	count := 0
	for _, request := range requests {
		if strings.Contains(request.Text, text) {
			count++
		}
	}
	return count
}

// A run's instructions go to both of its model calls, its first rewrite and the refine that read
// the asking session's answer; each applied rewrite's ask.edited holds them as its reason, the
// run's row and every ask read hold them, and the next run of the ask, given none, starts with
// none.
func TestARewriteCarriesItsInstructions(t *testing.T) {
	t.Parallel()
	const instructions = "Make it shorter, and keep the term node."
	rig := testserver.NewRewriteRig(t, []string{"btw", "aside", "steer"},
		modeltest.Rule{Contains: "<writer_answer>", Reply: modeltest.Reply{Text: apitest.WithKept(t, apitest.RefineRule(t).Reply.Text)}},
		modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: apitest.KeptAgainst(t)}})
	id := rig.Ask(apitest.RewriteQuestion)
	response := rig.RewriteWith(id, map[string]any{"instructions": "\n" + instructions + "  "})
	if response.Code != http.StatusAccepted {
		t.Fatalf("the Rewrite with instructions: %d %s, want 202", response.Code, response.Body.String())
	}
	if answer := apitest.DecodeBody[askroutes.AskRewriteAnswer](t, response); answer.Rewrite.Instructions != instructions {
		t.Fatalf("the Rewrite answered %+v, want its instructions", answer.Rewrite)
	}
	rig.WaitRewrite(id, model.RewriteRewritten)
	rig.AnswerSideQuestion(rig.SideQuestionOf(id), apitest.AgentAnswer)
	apitest.WaitUntil(t, "the refine's ask.edited", func() bool { return len(rig.Edits(id)) == 2 })

	requests := rig.RewriteRequests()
	if len(requests) != 2 || !strings.Contains(requests[1].Text, "<writer_answer>") {
		t.Fatalf("the stand-in got %d rewrite requests, want the first rewrite and the refine", len(requests))
	}
	for i, request := range requests {
		if strings.Count(request.Text, instructionsBlock(instructions)) != 1 {
			t.Errorf("rewrite request %d holds the instructions block %d times, want once:\n%s",
				i, strings.Count(request.Text, instructionsBlock(instructions)), request.Text)
		}
	}
	for i, edit := range rig.Edits(id) {
		if edit.Rewrite == nil || edit.Rewrite.Reason != instructions {
			t.Errorf("ask.edited %d's rewrite is %+v, want the instructions as its reason", i, edit.Rewrite)
		}
	}
	if got := rig.InstructionsOf(id); got == nil || *got != instructions {
		t.Fatalf("the run's row keeps instructions %v, want %q", got, instructions)
	}
	if read := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+id, "alice", id); read == nil || read.State != model.RewriteRewritten ||
		read.Instructions != instructions || read.Reason != "" {
		t.Fatalf("the ask's read carries rewrite %+v, want rewritten with the instructions and no reason", read)
	}

	next := rig.Rewrite(id)
	if !next.Started || next.Rewrite.Instructions != "" {
		t.Fatalf("the next Rewrite answered %+v, want a run started with no instructions", next)
	}
	if got := rig.InstructionsOf(id); got != nil {
		t.Fatalf("the next run starts with the instructions %q of the run before, want none", *got)
	}
	apitest.WaitUntil(t, "the next run's ask.edited", func() bool { return len(rig.Edits(id)) == 3 })
	if edit := rig.Edits(id)[2]; edit.Rewrite == nil || edit.Rewrite.Reason != "" {
		t.Fatalf("the next run's ask.edited rewrite is %+v, want no reason", edit.Rewrite)
	}
	if requests := rig.RewriteRequests(); len(requests) != 3 || strings.Contains(requests[2].Text, "<reader_instructions>") {
		t.Fatalf("the stand-in got %d rewrite requests, want a third with no instructions block", len(requests))
	}
	if read := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+id, "alice", id); read == nil || read.Instructions != "" {
		t.Fatalf("the ask's read after the next run carries rewrite %+v, want no instructions", read)
	}
}

// A run whose instructions ask for what a rewrite does not change fails with that rule's sentence
// first, then the reason Preserve gives, and the ask stays as it was; its failed rewrite holds the
// instructions, which the card reopens its box with. A run with no instructions that breaks the
// same rule keeps today's reason, Preserve's alone.
func TestAnInstructionToBreakWhatARewriteKeepsFailsWithThatRule(t *testing.T) {
	t.Parallel()
	const instructions = "Call the first option Ship now."
	relabel := apitest.RewriteJSON(t, apitest.RewriteBody, false,
		apitest.Option("Ship now", "Release it today, with the failing test."), apitest.Option("Do not file", "Wait until the test passes."))
	rig := testserver.NewRewriteRig(t, []string{"steer"},
		modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: apitest.WithKept(t, relabel)}},
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: relabel}})

	plain := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(plain)
	today := rig.WaitRewrite(plain, model.RewriteFailed)
	if today == "" || strings.HasPrefix(today, reviewer.KeepOptionLabels.Sentence()) {
		t.Fatalf("the run with no instructions failed with %q, want Preserve's reason alone", today)
	}

	instructed := rig.Ask(apitest.RewriteQuestion)
	if response := rig.RewriteWith(instructed, map[string]any{"instructions": instructions}); response.Code != http.StatusAccepted {
		t.Fatalf("the Rewrite with instructions: %d %s, want 202", response.Code, response.Body.String())
	}
	reason := rig.WaitRewrite(instructed, model.RewriteFailed)
	told := (&reviewer.NotApplied{Rule: reviewer.KeepOptionLabels, Reason: today}).Told()
	if !strings.HasPrefix(reason, reviewer.KeepOptionLabels.Sentence()+" ") || reason != told {
		t.Fatalf("the run with instructions failed with %q, want %q: the option_labels rule's sentence, then Preserve's reason", reason, told)
	}
	if got := rig.Question(instructed); got != apitest.RewriteQuestion {
		t.Fatalf("the ask asks %q after the refused rewrite, want %q", got, apitest.RewriteQuestion)
	}
	if labels := rig.Options(instructed); len(labels) != 2 || labels[0].Label != "Ship it" || labels[1].Label != "Do not file" {
		t.Fatalf("the ask's options after the refused rewrite = %+v, want Ship it and Do not file", labels)
	}
	if edits := rig.Edits(instructed); len(edits) != 0 {
		t.Fatalf("the refused rewrite wrote %d ask.edited events, want none", len(edits))
	}
	if read := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+instructed, "alice", instructed); read == nil ||
		read.State != model.RewriteFailed || read.Reason != told || read.Instructions != instructions {
		t.Fatalf("the ask's read carries rewrite %+v, want failed with the rule's reason and the instructions", read)
	}
	if read := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+plain, "alice", plain); read == nil || read.Reason != today || read.Instructions != "" {
		t.Fatalf("the plain ask's read carries rewrite %+v, want today's reason and no instructions", read)
	}
}

// A run whose instructions ask for a change a rewrite does not make, and whose rewrite keeps what
// it keeps and says so, is applied, and its rewrite says which rule it kept: its ask.edited names
// the rule, and every ask read gives the rule's sentence as the written rewrite's reason, which
// the card shows after Rewritten. A run with no instructions names no rule and has no reason.
func TestARewriteThatKeptWhatAnInstructionAskedSaysWhichRule(t *testing.T) {
	t.Parallel()
	const instructions = "Rename the option Ship it to Ship now."
	rig := testserver.NewRewriteRig(t, []string{"steer"},
		modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: apitest.KeptAgainst(t, "option_labels")}})

	instructed := rig.Ask(apitest.RewriteQuestion)
	if response := rig.RewriteWith(instructed, map[string]any{"instructions": instructions}); response.Code != http.StatusAccepted {
		t.Fatalf("the Rewrite with instructions: %d %s, want 202", response.Code, response.Body.String())
	}
	rig.WaitRewrite(instructed, model.RewriteRewritten)
	if edit := rig.RewriteEdit(instructed); edit.Rewrite == nil || !slices.Equal(edit.Rewrite.Kept, []string{"option_labels"}) {
		t.Fatalf("the applied rewrite's ask.edited is %+v, want it to name option_labels alone", edit.Rewrite)
	}
	if read := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+instructed, "alice", instructed); read == nil || read.State != model.RewriteRewritten ||
		read.Reason != reviewer.KeepOptionLabels.Sentence() || read.Instructions != instructions {
		t.Fatalf("the ask's read carries rewrite %+v, want rewritten with the option_labels rule's sentence as its reason", read)
	}
	if labels := rig.Options(instructed); len(labels) != 2 || labels[0].Label != "Ship it" {
		t.Fatalf("the ask's options after the rewrite = %+v, want the label Ship it kept", labels)
	}

	plain := rig.Ask(apitest.RewriteQuestion)
	rig.Rewrite(plain)
	rig.WaitRewrite(plain, model.RewriteRewritten)
	if edit := rig.RewriteEdit(plain); edit.Rewrite == nil || edit.Rewrite.Kept != nil {
		t.Fatalf("the rewrite with no instructions has ask.edited %+v, want no rule named", edit.Rewrite)
	}
	if read := apitest.RewriteOf(t, rig.Handler, "/api/v2/asks/"+plain, "alice", plain); read == nil || read.Reason != "" {
		t.Fatalf("the plain ask's read carries rewrite %+v, want no reason", read)
	}
}
