package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// An option sent back as its stored line, inline code included, is that option unchanged, so the
// edit that adds another option beside it succeeds, keeps the line's code and leaves the ask open,
// since an option an agent adds retracts no ask; a question an ask edit writes keeps its inline
// code as code; and a question sent back as its stored text, inline code included, is that
// question unchanged, so the edit writes nothing and the question keeps its block ids, and the
// anchors in it (INFRA-4345 R4, from dispatch://INFRA-2374: the option was refused as a rewrite
// of a line holding markup, and the question stored each backtick escaped).
func TestAnAskEditKeepsInlineCodeInItsOptionsAndItsQuestion(t *testing.T) {
	t.Parallel()
	const switchLine = "Switch only: `coqc` and `rocqchk` take a switch"
	seed := ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich build?\n\n- " + switchLine + "\n- Hold: Wait\n:::\n"

	t.Run("an option sent as its stored line, beside a new one", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, seed)
		settleCurrentGeneration(t, service, artifactID)
		options := []model.AskOption{
			{Label: "Switch only", Description: "`coqc` and `rocqchk` take a switch"},
			{Label: "Hold", Description: "Wait"},
			{Label: "Both", Description: "Do both"},
		}
		if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
			t.Fatalf("the edit adding an option beside one sent as its stored line = %v, want it applied", err)
		}
		markdown := liveMarkdownOf(t, service, artifactID)
		if !strings.Contains(markdown, "- "+switchLine+"\n") || !strings.Contains(markdown, "- Both: Do both\n") {
			t.Fatalf("the ask reads\n%s\nwant the stored line with its code and the new option", markdown)
		}
		settleCurrentGeneration(t, service, artifactID)
		state, _, held := blockAskRow(t, service, artifactID, "ask-lists")
		if state != "open" || !slices.Equal(held, []model.AskOption{
			{Label: "Switch only", Description: "coqc and rocqchk take a switch"},
			{Label: "Hold", Description: "Wait"},
			{Label: "Both", Description: "Do both"},
		}) {
			t.Fatalf("the ask row is %q listing %#v, want it still open listing the three options", state, held)
		}
	})

	t.Run("a question holding inline code", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, seed)
		settleCurrentGeneration(t, service, artifactID)
		question := "Which build runs `coqc` first?"
		if err := sendAskOptions(service, artifactID, AskBlockEdit{Question: &question}); err != nil {
			t.Fatal(err)
		}
		markdown := liveMarkdownOf(t, service, artifactID)
		if !strings.Contains(markdown, "\nWhich build runs `coqc` first?\n") || strings.Contains(markdown, "\\`") {
			t.Fatalf("the ask reads\n%s\nwant its question's code as code, with no escaped backtick", markdown)
		}
	})

	t.Run("a question sent back as its stored text, inline code included", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		const question = "Which build runs `coqc` first?"
		seedServiceText(t, service, artifactID, strings.Replace(seed, "Which build?", question, 1))
		settleCurrentGeneration(t, service, artifactID)
		held := firstAsk(liveTree(t, service, artifactID))
		versions := latestVersionNumber(t, service, artifactID)
		sent := question
		if err := sendAskOptions(service, artifactID, AskBlockEdit{Question: &sent}); err != nil {
			t.Fatalf("the edit sending the question back as it is stored = %v, want it applied", err)
		}
		if ask := firstAsk(liveTree(t, service, artifactID)); !ask.EqualWithBlockIDs(held) {
			t.Fatal("the edit sending the question back as it is stored rewrote the ask, " +
				"want the very nodes the document held, its question's block ids among them")
		}
		settleCurrentGeneration(t, service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest != versions {
			t.Fatalf("the document stands at version %d after the edit, want the %d it stood at", latest, versions)
		}
	})

	t.Run("an option a doc-edit inserts into the open ask", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, seed)
		settleCurrentGeneration(t, service, artifactID)
		alice := model.Actor{Kind: "user", ID: "alice"}
		if err := joinedWrite(service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "Hold: Wait", Markdown: "- Both: Do both"}}, alice, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		settleCurrentGeneration(t, service, artifactID)
		state, _, held := blockAskRow(t, service, artifactID, "ask-lists")
		if state != "open" || !slices.Equal(held, []model.AskOption{
			{Label: "Switch only", Description: "coqc and rocqchk take a switch"},
			{Label: "Hold", Description: "Wait"},
			{Label: "Both", Description: "Do both"},
		}) {
			t.Fatalf("the ask row is %q listing %#v, want it open listing the three options", state, held)
		}
	})

	t.Run("a doc-edit moving an option out of the open ask", func(t *testing.T) {
		tree, err := parseInput("Intro.\n\n" + seed)
		if err != nil {
			t.Fatal(err)
		}
		_, err = applyAlone(tree, model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Hold: Wait"), Before: "Intro."})
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), `open ask "ask-lists"`) {
			t.Fatalf("the move answered %v, want a refusal naming the ask", err)
		}
	})
}
