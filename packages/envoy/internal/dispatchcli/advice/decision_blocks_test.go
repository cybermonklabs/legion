package advice_test

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const sectionWithAsk = `{"id":"a1","blocks":[` +
	`{"id":"s1","type":"section","from":0,"to":100},` +
	`{"id":"q1","type":"ask","from":10,"to":40},` +
	`{"id":"q2","type":"ask","from":120,"to":160}]}`

func replyOf(body string) cmdtest.Reply { return cmdtest.Reply{Status: 200, Body: []byte(body)} }

func refusalText(t *testing.T, err error) string {
	t.Helper()
	var failure *clikit.CommandError
	if !errors.As(err, &failure) || failure.Exit != 1 || failure.Problem.Code != advice.OpenAskBlocks || failure.Problem.Applied != clikit.AppliedNo {
		t.Fatalf("error = %#v (%v), want exit 1 %s with nothing applied", failure, err, advice.OpenAskBlocks)
	}
	return failure.Problem.Detail
}

func TestRemovingAnOpenAskBlockIsRefusedBeforeTheEdit(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-artifact-blocks": {replyOf(sectionWithAsk)},
		"list-issue-ask": {replyOf(`{"items":[` +
			`{"id":"k1","block_id":"q1","block_artifact":{"id":"a1"},"question":"Ship <it> now?","state":"open"},` +
			`{"id":"k9","block_id":"q1","block_artifact":{"id":"other"},"question":"Elsewhere?","state":"open"}],"total":2}`)},
	}}
	doc := advice.DecisionDocument{ID: "a1", Name: "spec.md", Issue: "DSP-1"}
	err := advice.RefuseRemovingOpenDecisionBlocks(context.Background(), x, "artifact edit", doc, []advice.BlockEdit{{Op: "delete", Block: "s1"}})
	want := "dispatch artifact edit was not called: it would remove an ask block whose ask is still open, and the human's question would leave their Inbox unanswered.\n" +
		"- \"Ship <it> now?\" (block q1, ask k1)\n" +
		"An answered ask block stays in its document (an agent's removal or retype of one is refused 409 ANSWERED_ASK_KEPT); only a resolved one may be removed. " +
		"While an ask is open, reword its block with replace, relocate it with move, or change its question, options, urgency or multiple with dispatch ask update ID if you asked it; each keeps it."
	if got := refusalText(t, err); got != want {
		t.Fatalf("refusal =\n%s\nwant\n%s", got, want)
	}
	if names := x.Names(); !slices.Equal(names, []string{"read-artifact-blocks", "list-issue-ask"}) {
		t.Fatalf("steps = %q", names)
	}
	if q := x.Calls[0].In.Query; !reflect.DeepEqual(q, url.Values{"include": {"blocks"}}) {
		t.Fatalf("blocks query = %v", q)
	}
	if q := x.Calls[1].In.Query; q.Get("state") != "open" || x.Calls[1].In.Path["key"] != "DSP-1" {
		t.Fatalf("ask list = %+v, want the issue's open asks", x.Calls[1].In)
	}
}

func TestRemovalThatKeepsEveryOpenAskPasses(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ops   []advice.BlockEdit
		steps []string
	}{
		{"a retype into an ask", []advice.BlockEdit{{Op: "retype", Block: "q1", Type: "ask"}}, nil},
		{"a replace", []advice.BlockEdit{{Op: "replace", Block: "q1"}}, nil},
		{"a delete of a block with no ask inside", []advice.BlockEdit{{Op: "delete", Block: "q2x"}}, []string{"read-artifact-blocks"}},
		{"a retype of an ask whose ask is answered", []advice.BlockEdit{{Op: "retype", Block: "q2", Type: "note"}}, []string{"read-artifact-blocks", "list-artifact-ask"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
				"read-artifact-blocks": {replyOf(sectionWithAsk)},
				"list-artifact-ask":    {replyOf(`{"items":[{"id":"k1","block_id":"q1","block_artifact":{"id":"a1"},"question":"Q?","state":"open"}],"total":1}`)},
			}}
			doc := advice.DecisionDocument{ID: "a1", Name: "guide.md"}
			if err := advice.RefuseRemovingOpenDecisionBlocks(context.Background(), x, "artifact edit", doc, tc.ops); err != nil {
				t.Fatal(err)
			}
			if names := x.Names(); !slices.Equal(names, tc.steps) {
				t.Fatalf("steps = %q, want %q", names, tc.steps)
			}
		})
	}
}

func TestOpenDecisionBlocksRefuseTheCall(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-artifact-blocks": {replyOf(`{"blocks":[{"id":"q1","type":"ask"},{"id":"q2","type":"ask"},{"id":"q3","type":"ask"},{"id":"q4","type":"ask"},{"id":"q5","type":"ask"},{"id":"n1","type":"note"}]}`)},
		"list-issue-ask": {replyOf(`{"items":[` +
			`{"id":"k1","block_id":"q1","block_artifact":{"id":"a1"},"question":"Open?","state":"open"},` +
			`{"id":"k2","block_id":"q2","block_artifact":{"id":"a1"},"question":"Answered?","state":"answered"}],"total":2}`)},
		"read-artifact-version": {replyOf(`{"blocks":[{"id":"q1","type":"ask"},{"id":"q2","type":"ask"},{"id":"q3","type":"ask"},{"id":"q4","type":"ask"}]}`)},
		"read-artifact-text": {replyOf(`{"markdown":"","asks":[` +
			`{"block_id":"q3","state":"open","copied_from":"k7","copied_from_document":"dispatch://DSP-2/artifact/spec"},` +
			`{"block_id":"q4","state":"answered"}]}`)},
	}}
	doc := advice.DecisionDocument{ID: "a1", Name: "spec.md", Issue: "DSP-1", ApprovalState: "pending", LatestVersion: 3}
	refusal := advice.OpenBlockRefusal{Call: "dispatch approval-request create", Effect: "A review asks the human to judge a settled document.", Remedy: advice.OpenBlockAskTheHuman}
	err := advice.RefuseOpenDecisionBlocks(context.Background(), x, doc, refusal)
	want := "dispatch approval-request create was not called: spec.md (version 3) has 3 open ask blocks. A review asks the human to judge a settled document.\n" +
		"- \"Open?\" (block q1, ask k1)\n" +
		"- block q3, a copy of ask dispatch://DSP-2/ask/k7, which is open on DSP-2 spec: answer it there\n" +
		"- block q5, which version 3 does not hold yet\n" +
		"Tell the human which block is open and ask them to answer it or to waive it."
	if got := refusalText(t, err); got != want {
		t.Fatalf("refusal =\n%s\nwant\n%s", got, want)
	}
	if names := x.Names(); !slices.Equal(names, []string{"read-artifact-blocks", "list-issue-ask", "read-artifact-version", "read-artifact-text"}) {
		t.Fatalf("steps = %q", names)
	}
	if q := x.Calls[2].In.Query; !reflect.DeepEqual(q, url.Values{"include": {"blocks"}, "version": {"3"}}) {
		t.Fatalf("version read query = %v", q)
	}
	if q := x.Calls[1].In.Query; q.Has("state") {
		t.Fatalf("ask list query = %v, want every state", q)
	}
}

func TestOpenDecisionBlocksPass(t *testing.T) {
	t.Run("an approved document reads nothing", func(t *testing.T) {
		x := &cmdtest.Exec{}
		doc := advice.DecisionDocument{ID: "a1", ApprovalState: "approved", LatestVersion: 2}
		if err := advice.RefuseOpenDecisionBlocks(context.Background(), x, doc, advice.OpenBlockRefusal{}); err != nil || len(x.Calls) != 0 {
			t.Fatalf("err = %v, calls %+v", err, x.Calls)
		}
	})
	t.Run("a document with no version reads nothing", func(t *testing.T) {
		x := &cmdtest.Exec{}
		if err := advice.RefuseOpenDecisionBlocks(context.Background(), x, advice.DecisionDocument{ID: "a1"}, advice.OpenBlockRefusal{}); err != nil || len(x.Calls) != 0 {
			t.Fatalf("err = %v, calls %+v", err, x.Calls)
		}
	})
	t.Run("settled asks and a copy in a project document", func(t *testing.T) {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
			"read-artifact-blocks":  {replyOf(`{"blocks":[{"id":"q1","type":"ask"},{"id":"q2","type":"ask"}]}`)},
			"list-artifact-ask":     {replyOf(`{"items":[{"id":"k1","block_id":"q1","block_artifact":{"id":"p1"},"question":"Q?","state":"resolved"}],"total":1}`)},
			"read-artifact-version": {replyOf(`{"blocks":[{"id":"q1","type":"ask"},{"id":"q2","type":"ask"}]}`)},
			"read-artifact-text":    {replyOf(`{"asks":[{"block_id":"q2","state":"resolved","copied_from":"k5","copied_from_document":"dispatch://DSP/artifact/guide"}]}`)},
		}}
		doc := advice.DecisionDocument{ID: "p1", Name: "guide.md", LatestVersion: 1}
		if err := advice.RefuseOpenDecisionBlocks(context.Background(), x, doc, advice.OpenBlockRefusal{}); err != nil {
			t.Fatal(err)
		}
		if x.Calls[1].In.Path["id"] != "p1" {
			t.Fatalf("ask list = %+v, want the project document's asks", x.Calls[1].In)
		}
	})
	t.Run("a project copy names its document", func(t *testing.T) {
		x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
			"read-artifact-blocks":  {replyOf(`{"blocks":[{"id":"q2","type":"ask"}]}`)},
			"list-artifact-ask":     {replyOf(`{"items":[],"total":0}`)},
			"read-artifact-version": {replyOf(`{"blocks":[{"id":"q2","type":"ask"}]}`)},
			"read-artifact-text":    {replyOf(`{"asks":[{"block_id":"q2","copied_from":"k5","copied_from_document":"dispatch://DSP/artifact/guide"}]}`)},
		}}
		doc := advice.DecisionDocument{ID: "p1", Name: "guide.md", LatestVersion: 1}
		err := advice.RefuseOpenDecisionBlocks(context.Background(), x, doc, advice.OpenBlockRefusal{Call: "C", Effect: "E", Remedy: "R"})
		want := "C was not called: guide.md (version 1) has 1 open ask block. E\n- block q2, a copy of ask dispatch://DSP/artifact/guide/ask/k5, which is open on DSP/guide: answer it there\nR"
		if got := refusalText(t, err); got != want {
			t.Fatalf("refusal = %q, want %q", got, want)
		}
	})
}
