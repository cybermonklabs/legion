//go:build testhooks

package writes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	savedQuestion      = "Move the saved flag?"
	typedQuestion      = "Move the **typed** flag by [the audit](https://audit.test/flag)?"
	typedQuestionPlain = "Move the typed flag by the audit?"
	rewrittenQuestion  = "Move the **typed** flag now, by [the audit](https://audit.test/flag)?"
	rolloutMarkdown    = "# Rollout\n\nThe rollout starts on Monday.\n\n:::ask{urgency=\"med\"}\n" + savedQuestion + "\n\n" +
		"- Ship it: Release it at noon.\n- Do not file: Wait.\n:::\n"
)

type lateLoads struct {
	*docs.PgVersioned
	late atomic.Bool
}

func (s *lateLoads) LoadDocument(ctx context.Context, room string) (docs.LoadedDocument, error) {
	if s.late.Load() {
		return docs.LoadedDocument{}, context.DeadlineExceeded
	}
	return s.PgVersioned.LoadDocument(ctx, room)
}

type typing func(tree *pmdoc.Node) error

func typedOver(find, with string) typing {
	return func(tree *pmdoc.Node) error {
		if !apitest.ReplaceInTextRun(tree, find, with) {
			return fmt.Errorf("the document does not hold %q to type over", find)
		}
		return nil
	}
}

func typedAway(tree *pmdoc.Node) error {
	tree.Children = []*pmdoc.Node{{Type: "paragraph"}}
	return nil
}

func versionsOf(t *testing.T, rig *testserver.RewriteRig, document string) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions where artifact_id = $1`, document)
}

func typeWithoutVersion(t *testing.T, rig *testserver.RewriteRig, document string, changes ...typing) *apitest.SyncedPeer {
	t.Helper()
	before := versionsOf(t, rig, document)
	peer := apitest.ConnectBrowserPeer(t, testserver.RoutedDocuments(t, rig.Served), document)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		for _, change := range changes {
			if err := change(tree); err != nil {
				return err
			}
		}
		return nil
	})
	peer.Barrier(t)
	if after := versionsOf(t, rig, document); after != before {
		t.Fatalf("the typing left %d versions of the document, want the %d from before it", after, before)
	}
	return peer
}

func newLiveTextRig(t *testing.T, capabilities []string, loads *lateLoads, options apitest.RewriteRigOptions) *testserver.RewriteRig {
	t.Helper()
	options.Settle = time.Hour
	options.DocsTestOptions.BrowserPeers = true
	options.DocsTestOptions.Persistence = func(database *store.Store) docs.VersionedStore {
		loads.PgVersioned = docs.NewPgVersioned(database)
		return loads
	}
	return testserver.NewRewriteRigWith(t, capabilities, options)
}

type rollout struct {
	*testserver.RewriteRig
	loads               *lateLoads
	id, document, block string
}

func rolloutRewrite(t *testing.T) modeltest.Rule {
	t.Helper()
	return modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.RewriteJSON(t, rewrittenQuestion, true,
		apitest.Option("Ship it", "Release it at midnight."), apitest.Option("Do not file", "Wait."))}}
}

func newRollout(t *testing.T, capabilities []string, rules ...modeltest.Rule) *rollout {
	t.Helper()
	return newRolloutWith(t, capabilities, apitest.RewriteRigOptions{Rules: append(rules, rolloutRewrite(t))})
}

func newRolloutWith(t *testing.T, capabilities []string, options apitest.RewriteRigOptions) *rollout {
	t.Helper()
	loads := &lateLoads{}
	rig := newLiveTextRig(t, capabilities, loads, options)
	upload := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/artifacts", map[string]any{
		"name": "rollout.md", "content": rolloutMarkdown, "actor": map[string]any{"kind": "session", "id": apitest.AskWriter},
	}, "agent-token")
	if upload.Code != http.StatusCreated {
		t.Fatalf("the document with a decision block: %d %s", upload.Code, upload.Body.String())
	}
	apitest.SettleIssue(t, testserver.RoutedDocuments(t, rig.Served), rig.Issue)
	r := &rollout{RewriteRig: rig, loads: loads}
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text, block_artifact_id::text, block_id
		from asks where issue_key = $1 and block_id is not null`, rig.Issue).Scan(&r.id, &r.document, &r.block); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rollout) inBlock(change func(ask *pmdoc.Node)) typing {
	return func(tree *pmdoc.Node) error {
		for _, node := range tree.Children {
			if node.Type == "ask" && node.ID() == r.block {
				change(node)
				return nil
			}
		}
		return errors.New("the decision block is missing")
	}
}

func (r *rollout) asking(t *testing.T, question string) typing {
	t.Helper()
	typed, err := pmdoc.Parse(question)
	if err != nil {
		t.Fatal(err)
	}
	return r.inBlock(func(ask *pmdoc.Node) { ask.Children[0].Children = typed.Children[0].Children })
}

func (r *rollout) typeEverywhere(t *testing.T) *apitest.SyncedPeer {
	t.Helper()
	return typeWithoutVersion(t, r.RewriteRig, r.document,
		r.asking(t, typedQuestion),
		r.inBlock(func(ask *pmdoc.Node) { pmdoc.AskOf(ask).SetMultiple(true) }),
		typedOver("noon", "midnight"),
		typedOver("Monday", "Friday"))
}

func (r *rollout) requireTyped(t *testing.T, request modeltest.Request) {
	t.Helper()
	requirePart(t, request, "question", []string{typedQuestion}, "saved")
	requirePart(t, request, "options", []string{"Release it at midnight."}, "noon")
	requirePart(t, request, "document", []string{"The rollout starts on Friday.", typedQuestion, "Release it at midnight."}, "Monday", "saved", "noon")
	if want := `<text kind="decision_block" choice="multiple">`; !strings.Contains(request.Text, want) {
		t.Errorf("the request lacks %s, the typed choice of several options:\n%s", want, request.Text)
	}
}

func (r *rollout) requireSaved(t *testing.T, request modeltest.Request) {
	t.Helper()
	requirePart(t, request, "question", []string{savedQuestion}, "typed")
	requirePart(t, request, "options", []string{"Release it at noon."}, "midnight")
	requirePart(t, request, "document", []string{"The rollout starts on Monday.", savedQuestion, "Release it at noon."}, "Friday", "typed", "midnight")
	if want := `<text kind="decision_block" choice="single">`; !strings.Contains(request.Text, want) {
		t.Errorf("the request lacks %s, the version's choice of one option:\n%s", want, request.Text)
	}
}

func (r *rollout) requireTypedOriginal(t *testing.T) {
	t.Helper()
	read := apitest.RewriteOf(t, r.Handler, "/api/v1/asks/"+r.id, "alice", r.id)
	if read == nil {
		t.Fatal("the question's read carries no rewrite")
	}
	original := read.Original
	if original.Body != typedQuestion || !original.Multiple || len(original.Options) != 2 ||
		original.Options[0].Description != "Release it at midnight." || original.Options[1].Description != "Wait." {
		t.Errorf("the rewrite keeps the original %+v, want the typed question, option and choice", original)
	}
}

func (r *rollout) startHeldRewrite(t *testing.T) {
	t.Helper()
	r.Rewrite(r.id)
	apitest.WaitUntil(t, "the rewrite's model call", func() bool { return len(r.RewriteRequests()) == 1 })
}

func (r *rollout) requireLiveText(t *testing.T, holds string, lacks ...string) {
	t.Helper()
	live, err := testserver.RoutedDocuments(t, r.Served).TextWithSchemaVersion(t.Context(), r.document)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(live.Text, holds) {
		t.Errorf("the document lacks %q:\n%s", holds, live.Text)
	}
	for _, words := range lacks {
		if strings.Contains(live.Text, words) {
			t.Errorf("the document holds %q:\n%s", words, live.Text)
		}
	}
}

func newAskBesideTyping(t *testing.T) (*testserver.RewriteRig, string) {
	t.Helper()
	rig := newLiveTextRig(t, []string{"steer"}, &lateLoads{}, apitest.RewriteRigOptions{})
	decisions := apitest.SeedDecisionsDocument(t, rig.Database, testserver.RoutedDocuments(t, rig.Served), rig.Issue,
		"# Decisions\n\nThe saved queue was picked.\n")
	id := rig.Ask(apitest.RewriteQuestion)
	typeWithoutVersion(t, rig, rig.PrimaryDocument(), typedOver("held texts", "typed texts"))
	typeWithoutVersion(t, rig, decisions, typedOver("saved queue", "typed queue"))
	return rig, id
}

func askAtWords(t *testing.T, rig *testserver.RewriteRig, words string) (id, document string) {
	t.Helper()
	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes.md", "# Notes\n\n"+words+"\n").Artifact
	apitest.SettleIssue(t, testserver.RoutedDocuments(t, rig.Served), rig.Issue)
	return rig.AskAt("/api/v1/issues/"+rig.Issue+"/asks", map[string]any{
		"question": apitest.RewriteQuestion,
		"options":  []map[string]string{apitest.Option("Ship it", "Release it at noon."), apitest.Option("Do not file", "Wait.")},
		"anchor":   map[string]any{"artifact": notes.Slug, "quote": words},
		"actor":    map[string]any{"kind": "session", "id": apitest.AskWriter},
	}), notes.ID
}

func requireTypedBesideAsk(t *testing.T, request modeltest.Request) {
	t.Helper()
	requirePart(t, request, "document", []string{"The store holds the typed texts."}, "held texts")
	requirePart(t, request, "decisions", []string{"The typed queue was picked."}, "saved queue")
}

func modelRequest(t *testing.T, rig *testserver.RewriteRig, marker string, index int) modeltest.Request {
	t.Helper()
	var marked []modeltest.Request
	for _, request := range rig.Stand.Requests() {
		if strings.Contains(request.Text, marker) {
			marked = append(marked, request)
		}
	}
	if len(marked) <= index {
		t.Fatalf("the model got %d requests that hold %q, want at least %d", len(marked), marker, index+1)
	}
	return marked[index]
}

func requestPart(t *testing.T, request modeltest.Request, tag string) string {
	t.Helper()
	start := max(strings.LastIndex(request.Text, "<"+tag+">"), strings.LastIndex(request.Text, "<"+tag+" "))
	if start < 0 {
		t.Fatalf("the request has no <%s>:\n%s", tag, request.Text)
	}
	_, rest, _ := strings.Cut(request.Text[start:], ">")
	part, _, closed := strings.Cut(rest, "</"+tag+">")
	if !closed {
		t.Fatalf("the request does not close its <%s>:\n%s", tag, request.Text)
	}
	return strings.TrimSpace(part)
}

func requirePart(t *testing.T, request modeltest.Request, tag string, holds []string, lacks ...string) {
	t.Helper()
	part := requestPart(t, request, tag)
	for _, words := range holds {
		if !strings.Contains(part, words) {
			t.Errorf("the request's <%s> lacks %q:\n%s", tag, words, part)
		}
	}
	for _, words := range lacks {
		if strings.Contains(part, words) {
			t.Errorf("the request's <%s> holds %q:\n%s", tag, words, part)
		}
	}
}

func rewriteEnd(t *testing.T, rig *testserver.RewriteRig, id string) apitest.RewriteRun {
	t.Helper()
	return testwait.Until(t, "the Rewrite to end", func() (apitest.RewriteRun, bool) {
		run := rig.RunRow(id)
		return run, run.State == model.RewriteFailed || run.State == model.RewriteRewritten
	})
}

func reasonOf(run apitest.RewriteRun) string {
	if run.Reason == nil {
		return "no reason"
	}
	return *run.Reason
}

func requireRewritten(t *testing.T, run apitest.RewriteRun) {
	t.Helper()
	if run.State != model.RewriteRewritten {
		t.Fatalf("the Rewrite ended %s with %q, want %s", run.State, reasonOf(run), model.RewriteRewritten)
	}
}

func TestARewriteReadsTheTypingThatNoVersionHolds(t *testing.T) {
	t.Parallel()
	t.Run("in a decision block and its document", func(t *testing.T) {
		t.Parallel()
		rig := newRollout(t, []string{"steer"})
		rig.typeEverywhere(t)
		rig.Rewrite(rig.id)
		run := rewriteEnd(t, rig.RewriteRig, rig.id)
		rig.requireTyped(t, modelRequest(t, rig.RewriteRig, apitest.RewriteMarker, 0))
		requireRewritten(t, run)
		rig.requireTypedOriginal(t)
	})
	t.Run("in the spec and the decisions document of an ask in no document", func(t *testing.T) {
		t.Parallel()
		rig, id := newAskBesideTyping(t)
		rig.Rewrite(id)
		run := rewriteEnd(t, rig, id)
		requireTypedBesideAsk(t, modelRequest(t, rig, apitest.RewriteMarker, 0))
		requireRewritten(t, run)
	})
	t.Run("in a spec that was emptied", func(t *testing.T) {
		t.Parallel()
		rig := newLiveTextRig(t, []string{"steer"}, &lateLoads{}, apitest.RewriteRigOptions{})
		id := rig.Ask(apitest.RewriteQuestion)
		typeWithoutVersion(t, rig, rig.PrimaryDocument(), typedAway)
		rig.Rewrite(id)
		run := rewriteEnd(t, rig, id)
		request := modelRequest(t, rig, apitest.RewriteMarker, 0)
		if spec := requestPart(t, request, "document"); spec != "" {
			t.Errorf("the request's <document> holds %q, want the emptied spec", spec)
		}
		if strings.Contains(request.Text, "held texts") {
			t.Errorf("the request holds the words that the spec no longer has:\n%s", request.Text)
		}
		requireRewritten(t, run)
	})
}

func TestARewriteIsWrittenWhenItsTypingIsSavedMeanwhile(t *testing.T) {
	t.Parallel()
	t.Run("the typing that the model read", func(t *testing.T) {
		t.Parallel()
		hold, release := apitest.HeldReply(t)
		held := rolloutRewrite(t)
		held.Reply.Hold = hold
		rig := newRollout(t, []string{"steer"}, held)
		rig.typeEverywhere(t)
		rig.startHeldRewrite(t)
		before := versionsOf(t, rig.RewriteRig, rig.document)
		if err := testserver.RoutedDocuments(t, rig.Served).SettleDocument(t.Context(), rig.document); err != nil {
			t.Fatal(err)
		}
		if after := versionsOf(t, rig.RewriteRig, rig.document); after != before+1 {
			t.Fatalf("the document has %d versions while the model works, want %d", after, before+1)
		}
		release()
		requireRewritten(t, rewriteEnd(t, rig.RewriteRig, rig.id))
		rig.requireTypedOriginal(t)
	})
	t.Run("an empty paragraph that nobody edits", func(t *testing.T) {
		t.Parallel()
		rig := newRollout(t, []string{"steer"}, modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{
			Text: apitest.RewriteJSON(t, "Move the saved flag?\n\nThe audit reads it.", false,
				apitest.Option("Ship it", "Release it at noon."), apitest.Option("Do not file", "Wait.")),
		}})
		typeWithoutVersion(t, rig.RewriteRig, rig.document, rig.inBlock(func(ask *pmdoc.Node) {
			ask.Children = slices.Insert(ask.Children, 1, &pmdoc.Node{Type: "paragraph"},
				&pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "The audit reads the flag."}}})
		}))
		rig.Rewrite(rig.id)
		requireRewritten(t, rewriteEnd(t, rig.RewriteRig, rig.id))
		rig.requireLiveText(t, "The audit reads it.", "The audit reads the flag.")
	})
}

func TestARewriteIsRefusedOverWordsThatTheModelDidNotRead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, words string
		change      func(t *testing.T, rig *rollout)
	}{
		{"the asking agent changes the question", "Keep the flag until the audit?", func(t *testing.T, rig *rollout) {
			if edit := apitest.AgentRequest(t, rig.Handler, http.MethodPatch, "/api/v1/asks/"+rig.id, map[string]any{
				"question": "Keep the flag until the audit?", "actor": map[string]any{"kind": "session", "id": apitest.AskWriter},
			}, "agent-token"); edit.Code != http.StatusOK {
				t.Fatalf("the agent's edit: %d %s", edit.Code, edit.Body.String())
			}
		}},
		{"a person types in the question", "switch by", func(t *testing.T, rig *rollout) {
			typeWithoutVersion(t, rig.RewriteRig, rig.document, typedOver("flag by", "switch by"))
		}},
		{"a person types in an option", "Release it at dusk.", func(t *testing.T, rig *rollout) {
			typeWithoutVersion(t, rig.RewriteRig, rig.document, typedOver("midnight", "dusk"))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			hold, release := apitest.HeldReply(t)
			held := rolloutRewrite(t)
			held.Reply.Hold = hold
			rig := newRollout(t, []string{"steer"}, held)
			rig.typeEverywhere(t)
			rig.startHeldRewrite(t)
			test.change(t, rig)
			release()
			run := rewriteEnd(t, rig.RewriteRig, rig.id)
			if run.State != model.RewriteFailed || reasonOf(run) != "the question changed while it was rewritten" {
				t.Errorf("the Rewrite ended %s with %q, want failed because the question changed", run.State, reasonOf(run))
			}
			rig.requireLiveText(t, test.words, "flag now")
		})
	}
}

func TestASecondWriteIsRefusedOverTypingAfterTheFirst(t *testing.T) {
	t.Parallel()
	options := []map[string]string{apitest.Option("Ship it", "Release it at noon."), apitest.Option("Do not file", "Wait.")}
	logged, logger := apitest.ServerLog()
	rig := newRolloutWith(t, []string{"btw", "steer"}, apitest.RewriteRigOptions{Logger: logger, Rules: []modeltest.Rule{
		{Contains: "<writer_answer>", Reply: modeltest.Reply{Text: apitest.RewriteJSON(t, "Move the saved flag after the audit?", false, options...)}},
		{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.RewriteJSON(t, "Move the saved flag now?", false, options...)}},
	}})
	rig.Rewrite(rig.id)
	requireRewritten(t, rewriteEnd(t, rig.RewriteRig, rig.id))
	typeWithoutVersion(t, rig.RewriteRig, rig.document, typedOver("flag now", "switch now"))
	rig.AnswerSideQuestion(rig.SideQuestionOf(rig.id), apitest.AgentAnswer)
	run := rig.RunRow(rig.id).Run
	if record := apitest.AwaitRunRecord(t, logged, run); record["outcome"] != "rewritten" || record["refined_ms"] != "0" {
		t.Errorf("the run's record is %v, want its rewrite and no refine", record)
	}
	if calls := len(rig.RewriteRequests()); calls != 2 {
		t.Fatalf("the model got %d rewrite calls, want 2, the second with the session's answer", calls)
	}
	if row := rig.RunRow(rig.id); row.State != model.RewriteRewritten || row.Reason != nil || row.RefinedAt != nil {
		t.Errorf("the run is %s with reason %v and refined at %v, want rewritten with neither", row.State, row.Reason, row.RefinedAt)
	}
	rig.requireLiveText(t, "Move the saved switch now?", "after the audit")
}

func TestARewriteAsksTheSessionWithTheTypingThatNoVersionHolds(t *testing.T) {
	t.Parallel()
	rig := newRollout(t, []string{"btw", "steer"}, apitest.RefineRule(t))
	rig.typeEverywhere(t)
	rig.Rewrite(rig.id)
	message := rig.SideQuestionOf(rig.id)
	var asked string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select body from comments where id = $1::uuid`, message).Scan(&asked); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(asked, typedQuestionPlain) {
		t.Errorf("the session was asked %q, want the plain words %q", asked, typedQuestionPlain)
	}
	for _, words := range []string{"saved", "https://audit.test"} {
		if strings.Contains(asked, words) {
			t.Errorf("the session was asked %q, which holds %q", asked, words)
		}
	}
	requireRewritten(t, rewriteEnd(t, rig.RewriteRig, rig.id))
	rig.AnswerSideQuestion(message, apitest.AgentAnswer)
	testwait.Eventually(t, "the model to get the session's answer", func() bool { return len(rig.RewriteRequests()) == 2 })
	refine := modelRequest(t, rig.RewriteRig, apitest.RewriteMarker, 1)
	rig.requireTyped(t, refine)
	if shown := requestPart(t, refine, "question_to_writer"); shown != strings.TrimSpace(asked) {
		t.Errorf("the second request shows the side question %q, want %q", shown, asked)
	}
}

func TestAQuestionWhoseDocumentDoesNotLoadInTimeReachesNoModel(t *testing.T) {
	t.Parallel()
	rig := newRollout(t, []string{"steer"})
	head := func() int64 {
		version, err := rig.loads.Head(t.Context(), rig.document)
		if err != nil {
			t.Fatal(err)
		}
		return int64(version)
	}
	before, versions := head(), versionsOf(t, rig.RewriteRig, rig.document)
	rig.typeEverywhere(t)
	testwait.Eventually(t, "the typing to be stored", func() bool { return head() > before })
	if err := testserver.RoutedDocuments(t, rig.Served).Evict(t.Context(), rig.document); err != nil {
		t.Fatal(err)
	}
	if after := versionsOf(t, rig.RewriteRig, rig.document); after != versions {
		t.Fatalf("closing the document left %d versions, want the %d from before the typing", after, versions)
	}
	rig.loads.late.Store(true)
	defer rig.loads.late.Store(false)

	rig.Rewrite(rig.id)
	if run := rewriteEnd(t, rig.RewriteRig, rig.id); run.State != model.RewriteFailed {
		t.Errorf("the Rewrite ended %s, want %s", run.State, model.RewriteFailed)
	}
	defined := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions",
		map[string]any{"ask_id": rig.id, "words": []string{"flag"}}, "alice")
	if defined.Code != http.StatusServiceUnavailable {
		t.Errorf("the Define answered %d %s, want %d", defined.Code, defined.Body.String(), http.StatusServiceUnavailable)
	}
	if requests := rig.Stand.Requests(); len(requests) != 0 {
		t.Errorf("the model got %d requests, want none; the first is:\n%s", len(requests), requests[0].Text)
	}
}

func TestADefinitionOfAnAskReadsTheTypingThatNoVersionHolds(t *testing.T) {
	t.Parallel()
	t.Run("in a decision block and its document", func(t *testing.T) {
		t.Parallel()
		rig := newRollout(t, []string{"steer"})
		rig.typeEverywhere(t)
		rig.Define("alice", map[string]any{"ask_id": rig.id, "words": []string{"flag"}})
		rig.requireTyped(t, modelRequest(t, rig.RewriteRig, apitest.DefineMarker, 0))
	})
	t.Run("in the spec and the decisions document of an ask in no document", func(t *testing.T) {
		t.Parallel()
		rig, id := newAskBesideTyping(t)
		rig.Define("alice", map[string]any{"ask_id": id, "words": []string{"node"}})
		requireTypedBesideAsk(t, modelRequest(t, rig, apitest.DefineMarker, 0))
	})
}

func TestAQuestionWhoseAnchorSpellsItsDocumentInAnOlderFormIsReadWithIt(t *testing.T) {
	t.Parallel()
	for _, spelling := range []struct{ name, set string }{
		{"in capitals", `upper(anchor->>'artifact_id')`},
		{"in braces", `'{' || (anchor->>'artifact_id') || '}'`},
	} {
		t.Run(spelling.name, func(t *testing.T) {
			t.Parallel()
			rig := newLiveTextRig(t, []string{"steer"}, &lateLoads{}, apitest.RewriteRigOptions{
				DocsTestOptions: apitest.DocsTestOptions{DocumentTestHooks: true},
			})
			id, document := askAtWords(t, rig, "The warehouse keeps the ledger.")
			apitest.SeedExec(t, rig.Database, "an anchor that spells its document's id "+spelling.name,
				`update asks set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb(`+spelling.set+`)) where id = $1`, id)

			rig.Define("alice", map[string]any{"ask_id": id, "words": []string{"store"}})
			requirePart(t, modelRequest(t, rig, apitest.DefineMarker, 0), "document", []string{"The warehouse keeps the ledger."})

			documents := testserver.RoutedDocuments(t, rig.Served)
			if err := documents.HoldRoomPersistence(document, time.Hour); err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = documents.ReleaseRoomPersistenceHold(document) })
			peer := apitest.ConnectBrowserPeer(t, documents, document)
			testcleanup.Add(t, peer.Close)
			peer.Edit(t, typedOver("the ledger", "the typed ledger"))
			apitest.WaitForLiveText(t, documents, document, "the typed ledger")
			rig.Rewrite(id)
			requireRewritten(t, rewriteEnd(t, rig, id))
			requirePart(t, modelRequest(t, rig, apitest.RewriteMarker, 0), "document", []string{"The warehouse keeps the typed ledger."})
		})
	}
}

func TestADefinitionOfADocumentReadsTheVersionItNames(t *testing.T) {
	t.Parallel()
	rig := newLiveTextRig(t, []string{"steer"}, &lateLoads{}, apitest.RewriteRigOptions{})
	spec := rig.PrimaryDocument()
	typeWithoutVersion(t, rig, spec, typedOver("held texts", "typed texts"))
	defined := rig.Define("alice", map[string]any{"document": spec, "words": []string{"store"}})
	newest := apitest.CountRows(t, rig.Database, `select max(number) from artifact_versions where artifact_id = $1`, spec)
	if defined.Version == nil {
		t.Fatalf("the definition names no version, want %d", newest)
	}
	if named := int64(*defined.Version); named != newest {
		t.Errorf("the definition names version %d, want %d", named, newest)
	}
	requirePart(t, modelRequest(t, rig, apitest.DefineMarker, 0), "text", []string{"The store holds the held texts."}, "typed")
}

func TestADefinitionThatStartsAgainReadsTheVersionOfItsStart(t *testing.T) {
	t.Parallel()
	hold, release := apitest.HeldReply(t)
	rig := newRollout(t, nil, modeltest.Rule{Contains: apitest.DefineMarker, Once: true, Reply: modeltest.Reply{
		Text: `{"definitions":[{"words":"flag","meaning":"The stale answer.","links":[]}]}`,
		Hold: hold,
	}})
	body := map[string]any{"ask_id": rig.id, "words": []string{"flag"}}
	const route, key = "/api/v2/definitions", "define-started-again"
	created := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, route, body, "alice", key)
	if created.Code != http.StatusCreated {
		t.Fatalf("the first process answered %d %s, want 201", created.Code, created.Body)
	}
	id := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, created).ID
	apitest.WaitUntil(t, "the first process calls the held model", func() bool { return rig.DefineCalls() == 1 })
	rig.typeEverywhere(t)
	apitest.SeedExec(t, rig.Database, "a version older than the definition",
		`update artifact_versions set created_at = now() - interval '1 minute' where artifact_id = $1`, rig.document)
	apitest.SeedExec(t, rig.Database, "a definition whose process stopped",
		`update definitions set heartbeat_at = now() - interval '20 seconds', started_at = now() - interval '20 seconds' where id = $1`, id)

	mux := http.NewServeMux()
	deps := (*api.ServerDepsForTest(rig.Served))
	deps.Notices = nil
	successor := api.RegisterForTest(mux, t.Context(), deps)
	t.Cleanup(func() { testserver.WaitBackgroundOf(t, successor) })
	resent := apitest.KeyedRequest(t, mux, http.MethodPost, route, body, "alice", key)
	if resent.Code != http.StatusCreated || !apitest.Replayed(resent) || apitest.DecodeBody[graphkit.DefinitionReadForTest](t, resent).ID != id {
		t.Fatalf("the successor answered %d %s, want the same definition %s", resent.Code, resent.Body, id)
	}
	apitest.WaitUntil(t, "the successor saves the definition", func() bool {
		read := apitest.DispatchRequest(t, mux, http.MethodGet, route+"/"+id, nil, "alice")
		return read.Code == http.StatusOK && len(apitest.DecodeBody[graphkit.DefinitionReadForTest](t, read).Definitions) == 1
	})
	release()
	api.ServerDetachedForTest(rig.Served).Wait()
	rig.requireSaved(t, modelRequest(t, rig.RewriteRig, apitest.DefineMarker, 1))
}
