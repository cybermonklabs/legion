//go:build testhooks

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// TestTheReplayReadsTheBlocksOfAnotherWaitingType: under a manifest where poll, a copy of ask with
// one more server attribute (tally), waits on a person and ask does not, the block ids the replay
// reads off a text are those of the poll blocks the server's parser opens, not of one indented as
// code; no run of sections the restore edit removes holds a poll block; and the text as the text
// route serves it holds none of the poll block's server attributes, tally among them, and keeps
// the code example as written.
func TestTheReplayReadsTheBlocksOfAnotherWaitingType(t *testing.T) {
	schema := pmdoctest.WaitingCopySchema("poll")
	at := slices.IndexFunc(schema.Types, func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == "poll" })
	schema.Types[at].Attributes = append(slices.Clone(schema.Types[at].Attributes), pmdoc.BlockAttribute{
		Name: "tally", BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeString, Server: true},
	})
	pmdoctest.UseBlockSchema(t, schema)
	poll := "## Poll\n\n:::poll{#p1 urgency=\"med\" multiple=\"false\" state=\"answered\" tally=\"3\"}\nWhich store?\n:::\n\n"
	asked := "## Ask\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n\n"
	plain := "## Plain\n\n" + strings.Repeat("plain words. ", 10) + "\n\n"
	example := "    :::poll{#p9 urgency=\"med\" multiple=\"false\" state=\"answered\"}\n"
	code := "## Code\n\nAn example:\n\n" + example + "    Which cache?\n    :::\n"
	text := "Intro.\n\n" + poll + asked + plain + code
	if ids := askBlockIDs(text); !slices.Equal(ids, []string{"p1"}) {
		t.Errorf("the block ids of the waiting blocks are %q, want [p1]", ids)
	}
	start, end := chooseRun(text, len(text), 1<<20)
	if run := text[start:end]; strings.Contains(run, ":::poll") || run != asked+plain {
		t.Errorf("the run the restore edit removes is %q, want the ask and plain sections, which hold no waiting block", run)
	}
	served := servedText(text)
	if !strings.Contains(served, "\n:::poll{#p1 urgency=\"med\" multiple=\"false\"}\n") || !strings.Contains(served, "\n"+example) {
		t.Errorf("the text as the route serves it holds a server attribute of p1, or rewrites the code example:\n%s", served)
	}
}
