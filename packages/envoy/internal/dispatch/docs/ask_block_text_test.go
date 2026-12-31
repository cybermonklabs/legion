package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const flipDecision = ":::ask{#flip urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
	"Should the audit run first? See [the run](https://ci.test/runs/7) ![Flip rate](https://ci.test/flip.png)\n\n" +
	"- Ship: Release it\n- Hold: Wait for review\n:::\n"

// If this test fails because it is brittle, delete it.
func TestSetAskBlockTextWritesAMarkdownQuestionWithItsPicture(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, flipDecision)
	settleCurrentGeneration(t, service, artifactID)

	question, err := AskBlockQuestionMarkdown(liveMarkdownOf(t, service, artifactID), "flip")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Should the audit run first? See [the run](https://ci.test/runs/7) ![Flip rate](https://ci.test/flip.png)"; question != want {
		t.Fatalf("the block's question is %q, want %q", question, want)
	}

	rewritten := strings.Replace(question, "Should the audit run first?", "Run the audit first?", 1)
	var stored AskBlockText
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		stored, err = service.SetAskBlockText(ctx, artifactID, "flip",
			AskBlockEdit{Question: &rewritten, QuestionMarkdown: true}, model.Actor{Kind: "system", ID: "dispatch-reviewer"}, nil)
		return err
	}); err != nil {
		t.Fatalf("the rewrite's write: %v", err)
	}
	markdown := liveMarkdownOf(t, service, artifactID)
	for _, kept := range []string{"Run the audit first?", "[the run](https://ci.test/runs/7)", "![Flip rate](https://ci.test/flip.png)"} {
		if !strings.Contains(markdown, kept) {
			t.Fatalf("the document after the rewrite holds no %q:\n%s", kept, markdown)
		}
	}
	if stored.Question != "Run the audit first? See the run" {
		t.Fatalf("the row takes %q, want the plain text the block reads back as", stored.Question)
	}

	before := liveTree(t, service, artifactID)
	bare := strings.Replace(rewritten, "![Flip rate](https://ci.test/flip.png)", "https://ci.test/flip.png", 1)
	err = sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Question: &bare, QuestionMarkdown: true})
	var unrepresentable *ErrAskBlockUnrepresentable
	if !errors.As(err, &unrepresentable) || unrepresentable.Reason != `it drops the picture "https://ci.test/flip.png"` {
		t.Fatalf("a rewrite dropping the picture: err = %v, want the refusal naming the picture", err)
	}
	if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) {
		t.Fatal("a refused rewrite changed the document")
	}
}

// The address of a badge's link is often the start of its picture's address, so a look for the
// address in the rewritten text finds it after the link has gone.
func TestARewriteThatTakesTheLinkOffAQuestionsPictureIsRefused(t *testing.T) {
	t.Parallel()
	const (
		runs    = "https://ci.test/workflows/ci.yml"
		picture = "![ci](" + runs + "/badge.svg)"
		linked  = "[" + picture + "](" + runs + ")"
	)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#flip urgency=\"med\" multiple=\"false\"}\n"+linked+" Should the audit run first?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
	rewrite := func(question string) error {
		return sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Question: &question, QuestionMarkdown: true})
	}

	before := liveTree(t, service, artifactID)
	err := rewrite(picture + " Run the audit first?")
	var unrepresentable *ErrAskBlockUnrepresentable
	if want := fmt.Sprintf("it drops the link %q", runs); !errors.As(err, &unrepresentable) || unrepresentable.Reason != want {
		t.Errorf("a rewrite that takes the link off the picture: err = %v, want the refusal %s", err, want)
	}
	if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) {
		t.Error("a refused rewrite changed the document")
	}

	kept := linked + " Run the audit first?"
	if err := rewrite(kept); err != nil {
		t.Fatalf("a rewrite that keeps the picture and its link: %v", err)
	}
	if markdown := liveMarkdownOf(t, service, artifactID); !strings.Contains(markdown, kept) {
		t.Errorf("the document after the rewrite holds no %q:\n%s", kept, markdown)
	}
}

func TestAskBlockQuestionMarkdownLeavesOutTheReadingsABlockClosesWith(t *testing.T) {
	t.Parallel()
	markdown := "::::ask{#flip urgency=\"med\" multiple=\"false\"}\n" +
		"Should the audit run first? See [the run](https://ci.test/runs/7)\n\n" +
		"- Ship: Release it\n- Hold: Wait for review\n\n" +
		":::reading{#r1}\nThe agent reads it as [Ship](https://ci.test/ship).\n:::\n::::\n"
	question, err := AskBlockQuestionMarkdown(markdown, "flip")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Should the audit run first? See [the run](https://ci.test/runs/7)"; question != want {
		t.Fatalf("the block's question is %q, want %q, without the reading it closes with", question, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestSetAskBlockTextWritesAPlainQuestionAsText(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, flipDecision)
	settleCurrentGeneration(t, service, artifactID)

	question := "Run the audit first? ![Flip rate](https://ci.test/flip.png)"
	var stored AskBlockText
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		stored, err = service.SetAskBlockText(ctx, artifactID, "flip", AskBlockEdit{Question: &question}, model.Actor{Kind: "user", ID: "alice"}, nil)
		return err
	}); err != nil {
		t.Fatalf("the plain edit: %v", err)
	}
	if stored.Question != question {
		t.Fatalf("the row takes %q, want the text as sent", stored.Question)
	}
	if markdown := liveMarkdownOf(t, service, artifactID); strings.Contains(markdown, "![Flip rate](") {
		t.Fatalf("a plain edit wrote a picture:\n%s", markdown)
	}
}
