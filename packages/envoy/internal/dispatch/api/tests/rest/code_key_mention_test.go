//go:build testhooks

// code_key_mention_test.go holds the one rule for a reference a text writes in code: a reference
// written bare there - an issue key, or a `#id` naming an ask - is shown rather than written, so
// no index holds it, while an address is written wherever it stands and keeps its edge. Every
// writer of an edge reads its scan through text.Indexed, by way of refs.Reader.Mentions, so a
// bare key or a `#id` in a code span, in a fenced block or in an indented block makes no edge of
// the source, no edge of one of its blocks and no backlink on its target, whichever source
// writes it - a document version, a comment, a reply, an issue message, an ask's question or an
// ask's answer - while a key the same text writes outside code, and every `dispatch://` address
// it writes, in code as in prose, makes its one edge. The test is adapted from
// cybermonklabs/legion#6887 (INFRA-7366).
package rest_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// codeKeyBody is a text that writes four issue keys: one in prose, and one in each of the three
// code contexts text.CodeRanges reads - a code span, a fenced block and an indented block. It
// writes two more references in code: the `#id` of the citing issue's own question block, inside
// a code span, which is shown rather than written as a bare key is, and address, a `dispatch://`
// address, inside a fenced block, which keeps its edge wherever it stands.
func codeKeyBody(bare, span, fenced, indented, question, address string) string {
	return "Plain " + bare + " stands alone.\n\n" +
		"A span `" + span + "` of code.\n\n" +
		"```\n" + fenced + " in a fence.\n```\n\n" +
		"    " + indented + " four columns in.\n\n" +
		"A span `#" + question + "` of code.\n\n" +
		"```\nopen " + address + "\n```\n"
}

// indexedMentions is every node the source's edges name (`?from=`), sorted.
func indexedMentions(t *testing.T, handler http.Handler, from string) []string {
	t.Helper()
	named := []string{}
	for _, edge := range apitest.GraphEdges(t, handler, url.Values{"from": {from}, "kind": {"mentions"}}).Edges {
		named = append(named, edge.Node.Ref)
	}
	slices.Sort(named)
	return named
}

// requireIndexedMentions fails unless the nodes the source's edges name are want: the key it
// writes in prose and the address it writes inside a fenced block, where the two keys and the
// `#id` it writes bare in code are no edges of it. Each source's edges are read once, once the
// write that indexes them has committed: a comment, a reply, an issue message and an ask are
// indexed by the write that stored them, and a document version by the settlement that stored it
// (awaitVersionHolding).
func requireIndexedMentions(t *testing.T, handler http.Handler, what, from string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if named := indexedMentions(t, handler, from); !slices.Equal(named, want) {
		t.Fatalf("the %s (%s) mentions %s, want %s: what it writes bare in code is no mention of it",
			what, from, strings.Join(named, ", "), strings.Join(want, ", "))
	}
}

// awaitVersionHolding waits until the document's latest version holds part: the version the
// settlement an edit owes writes a moment after the edit. That settlement indexes the version's
// edges in the transaction that stores it (docs.Service.writeVersionTx), so once the version
// holds part its edges are the ones that version's index wrote, whatever they are, and a read of
// them then reads them once. Its one bound is the test binary's deadline (testwait.Until), and
// its failure prints the latest version it read.
func awaitVersionHolding(t *testing.T, handler http.Handler, artifactID, part string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the settlement to store a version of %s holding %q (its latest version)", artifactID, part), func() (string, bool) {
		_, version := testserver.DocumentTexts(t, handler, artifactID)
		return version, strings.Contains(version, part)
	})
}

// requireNoBacklink fails unless the key has no backlink at all: no edge points at it, and the
// issue read counts no more than it did before the test wrote anything (base).
func requireNoBacklink(t *testing.T, handler http.Handler, database *store.Store, base map[string]int, where, key string) {
	t.Helper()
	backlinks := apitest.GraphEdges(t, handler, url.Values{"to": {"dispatch://" + key}, "kind": {"mentions"}}).Edges
	if len(backlinks) != 0 {
		t.Fatalf("%s, written %s, has the backlinks %#v, want none; its stored edges are %s",
			key, where, backlinks, apitest.EdgeRowsTo(t, database, key))
	}
	apitest.RequireBacklinkCount(t, handler, database, base, key, 0)
}

// writeIntoSpec appends markdown to the document as an agent's edit, which the settlement after
// it writes as a version and indexes.
func writeIntoSpec(t *testing.T, handler http.Handler, artifactID, markdown string) {
	t.Helper()
	written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write into the document %s: status=%d body=%s", artifactID, written.Code, written.Body.String())
	}
}

// A key in a code span, one in a fenced block, one in an indented block and a `#id` in a code
// span are indexed by no consumer of the located scan, while the key the same text writes in
// prose and the address it writes inside a fenced block are indexed by each of them: the
// document version the issue's spec is, a comment, a reply, an issue message, an ask's question
// and an ask's answer. Beside them, once: an address keeps its edge in a code span and in an
// indented block too, an address whose ask id is written short in code names the whole ask, and
// a document whose fenced block holds the address of another document's block makes that block
// edge, which is the case the browser row of the editor reads
// (packages/dispatch/e2e/issue-page-m.e2e.ts).
func TestAKeyInsideCodeIsIndexedByNoConsumer(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockAskHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CODE")
	bare := apitest.MentionTargetIssue(t, handler, "CODE", "A key written in prose")
	span := apitest.MentionTargetIssue(t, handler, "CODE", "A key inside a code span")
	fenced := apitest.MentionTargetIssue(t, handler, "CODE", "A key inside a fenced block")
	indented := apitest.MentionTargetIssue(t, handler, "CODE", "A key inside an indented block")
	addressed := apitest.MentionTargetIssue(t, handler, "CODE", "An address inside a fenced block")
	spanAddress := apitest.MentionTargetIssue(t, handler, "CODE", "An address inside a code span")
	indentedAddress := apitest.MentionTargetIssue(t, handler, "CODE", "An address inside an indented block")
	base := apitest.BacklinkBaselines(t, handler, bare.Key, span.Key, fenced.Key, indented.Key,
		addressed.Key, spanAddress.Key, indentedAddress.Key)

	created := apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "CODE", "title": "Every delimiter of a cited key", "spec": "Context.\n", "force": true,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the citing issue: status=%d body=%s", created.Code, created.Body.String())
	}
	citing := apitest.DecodeBody[model.Issue](t, created)
	// The question block every text below names by `#q1` inside a code span. It is settled
	// before any of those texts is written, so the `#id` resolves to its ask and the rule this
	// row holds - the text shows it rather than writing it - is what leaves it no edge.
	apitest.AddAskBlock(t, handler, citing.PrimaryArtifactID, "q1", "Which way?")
	askID := apitest.BlockAskID(t, handler, citing.Key, "q1")
	askRef := "dispatch://" + citing.Key + "/ask/" + askID
	address := "dispatch://" + addressed.Key
	body := codeKeyBody(bare.Key, span.Key, fenced.Key, indented.Key, "q1", address)

	writeIntoSpec(t, handler, citing.PrimaryArtifactID, body)
	comment := apitest.CreateReferenceAPIComment(t, handler, citing.Key, body)
	replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+citing.Key+"/comments", map[string]any{
		"body": body, "reply_to": comment.ID,
	}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("create the reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	reply := apitest.DecodeBody[model.Comment](t, replied)
	message := apitest.CreateIssueMessage(t, handler, citing.Key, map[string]any{"body": body}, "alice")
	asked := apitest.CreateReferenceAPIAsk(t, handler, citing.Key, body)

	// A second ask whose question cites nothing, answered with the same text: the answer is the
	// one part of it that holds a key, so the edges the ask writes are the answer's.
	answering := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+citing.Key+"/asks", map[string]any{
		"question": "What did the run say?",
	}, "alice")
	if answering.Code != http.StatusCreated {
		t.Fatalf("create the ask to answer: status=%d body=%s", answering.Code, answering.Body.String())
	}
	answered := apitest.DecodeBody[model.Ask](t, answering)
	if written := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answered.ID+"/answer", map[string]any{
		"text": body, "expected_edited_at": nil,
	}, "alice"); written.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", written.Code, written.Body.String())
	}

	// The document version is stored by the settlement the edit owes, so that version is waited
	// for; each item is indexed by the write that stored it. Every source's edges are then read
	// once.
	awaitVersionHolding(t, handler, citing.PrimaryArtifactID, "Plain "+bare.Key+" stands alone.")
	for _, source := range []struct{ what, from string }{
		{"document version", "dispatch://" + citing.Key + "/spec"},
		{"comment", "dispatch://" + citing.Key + "/comment/" + comment.ID},
		{"reply", "dispatch://" + citing.Key + "/comment/" + reply.ID},
		{"issue message", "dispatch://" + citing.Key + "/message/" + message.ID},
		{"ask's question", "dispatch://" + citing.Key + "/ask/" + asked.ID},
		{"ask's answer", "dispatch://" + citing.Key + "/ask/" + answered.ID},
	} {
		requireIndexedMentions(t, handler, source.what, source.from, "dispatch://"+bare.Key, address)
	}
	for _, target := range []struct{ where, key string }{
		{"in a code span", span.Key},
		{"in a fenced block", fenced.Key},
		{"in an indented block", indented.Key},
	} {
		requireNoBacklink(t, handler, database, base, target.where, target.key)
	}
	if backlinks := apitest.GraphEdges(t, handler, url.Values{"to": {askRef}, "kind": {"mentions"}}).Edges; len(backlinks) != 0 {
		t.Fatalf("the ask of block q1, named by a `#q1` every text writes in a code span, has the backlinks %#v, want none",
			backlinks)
	}
	// The key written in prose is cited by each of those six sources, which every one of them
	// read of its text above (`?from=`), so the issue read counts six mentions above its own
	// baseline where the three keys written in code count none; the address written inside a
	// fenced block is cited by the same six.
	apitest.RequireBacklinkCount(t, handler, database, base, bare.Key, 6)
	apitest.RequireBacklinkCount(t, handler, database, base, addressed.Key, 6)

	short := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+citing.Key+"/comments", map[string]any{
		"body": "A span `dispatch://" + spanAddress.Key + "` of code.\n\n" +
			"    open dispatch://" + indentedAddress.Key + "\n\n" +
			"A span `dispatch://" + citing.Key + "/ask/" + askID[:8] + "` of code.\n",
	}, "alice")
	if short.Code != http.StatusCreated {
		t.Fatalf("create the comment writing addresses in code: status=%d body=%s", short.Code, short.Body.String())
	}
	inCode := apitest.DecodeBody[model.Comment](t, short)
	requireIndexedMentions(t, handler, "comment writing addresses in code",
		"dispatch://"+citing.Key+"/comment/"+inCode.ID,
		"dispatch://"+spanAddress.Key, "dispatch://"+indentedAddress.Key, askRef)
	apitest.RequireBacklinkCount(t, handler, database, base, spanAddress.Key, 1)
	apitest.RequireBacklinkCount(t, handler, database, base, indentedAddress.Key, 1)

	// The case the browser row reads: a note whose fenced block holds the address of a block of
	// another document, which that block's backlink names as a block of the note.
	target := apitest.UploadDocument(t, handler, "/api/v1/issues/"+citing.Key, "plan.md",
		"# Plan\n\n:::requirement{#t-draw}\nDraw the shape.\n:::\n")
	blockAddress := "dispatch://" + citing.Key + "/artifact/" + target.Artifact.Slug + "#b-t-draw"
	note := apitest.UploadDocument(t, handler, "/api/v1/issues/"+citing.Key, "notes.md",
		"The note.\n\n```\nopen "+blockAddress+"\n```\n")
	noteRef := "dispatch://" + citing.Key + "/artifact/" + note.Artifact.Slug
	testwait.Until(t, "the backlink of the block "+blockAddress+" the note's fenced block names", func() (string, bool) {
		backlinks := apitest.GraphEdges(t, handler, url.Values{"to": {blockAddress}, "kind": {"mentions"}}).Edges
		if len(backlinks) == 1 && backlinks[0].Node.Kind == "block" && backlinks[0].Node.Document == noteRef {
			return "the block of " + noteRef + " names it", true
		}
		return fmt.Sprintf("the backlinks are %#v, want one from a block of %s", backlinks, noteRef), false
	})
}
