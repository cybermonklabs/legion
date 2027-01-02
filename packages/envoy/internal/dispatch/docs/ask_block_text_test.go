package docs

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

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

	words, err := AskBlockWording(liveMarkdownOf(t, service, artifactID), "flip")
	if err != nil {
		t.Fatal(err)
	}
	question := words.Markdown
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

func TestSetAskBlockTextRefusesABlockThatAsksOtherThanTheEditRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, flipDecision)
	settleCurrentGeneration(t, service, artifactID)
	stands, err := AskBlockWording(liveMarkdownOf(t, service, artifactID), "flip")
	if err != nil {
		t.Fatal(err)
	}
	rewritten := strings.Replace(stands.Markdown, "Should the audit run first?", "Run the audit first?", 1)
	rewrite := func(read AskBlockWords) error {
		return sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Question: &rewritten, QuestionMarkdown: true, Read: &read})
	}

	before := liveTree(t, service, artifactID)
	for _, test := range []struct {
		name   string
		differ func(read *AskBlockWords)
	}{
		{"the question", func(read *AskBlockWords) {
			read.Markdown = strings.Replace(read.Markdown, "run first", "run last", 1)
		}},
		{"the address of its link", func(read *AskBlockWords) {
			read.Markdown = strings.Replace(read.Markdown, "runs/7", "runs/8", 1)
		}},
		{"the choice of several options", func(read *AskBlockWords) { read.Multiple = !read.Multiple }},
		{"the label of an option", func(read *AskBlockWords) { read.Options[0].Label = "Send" }},
		{"the description of an option", func(read *AskBlockWords) { read.Options[1].Description = "Wait for the audit" }},
		{"the order of the options", func(read *AskBlockWords) { slices.Reverse(read.Options) }},
		{"the number of options", func(read *AskBlockWords) { read.Options = read.Options[:1] }},
	} {
		read := stands
		read.Options = slices.Clone(stands.Options)
		test.differ(&read)
		if err := rewrite(read); !errors.Is(err, ErrAskBlockChanged) {
			t.Errorf("a rewrite that read another form of %s: %v, want %v", test.name, err, ErrAskBlockChanged)
		}
	}
	if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) {
		t.Fatal("a refused rewrite changed the document")
	}

	if err := rewrite(stands); err != nil {
		t.Fatalf("a rewrite that read the block as it stands: %v", err)
	}
	if markdown := liveMarkdownOf(t, service, artifactID); !strings.Contains(markdown, "Run the audit first?") {
		t.Fatalf("the document holds no rewritten question:\n%s", markdown)
	}
}

// The address of a badge's link is often the start of its picture's address, and two pictures can
// share one link, so neither the text nor a list of its links shows that a picture has lost its own.
func TestARewriteThatTakesTheLinkOffAQuestionsPictureIsRefused(t *testing.T) {
	t.Parallel()
	const (
		runs   = "https://ci.test/workflows/ci.yml"
		badge  = "![ci](" + runs + "/badge.svg)"
		linux  = "[![linux](linux.png)](https://ci.test/runs \"Run on Linux\")"
		mac    = "[![mac](mac.png)](https://ci.test/runs \"Run on a Mac\")"
		linked = "[" + badge + "](" + runs + ") " + linux + " " + mac
	)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#flip urgency=\"med\" multiple=\"false\"}\n"+linked+" Should the audit run first?\n\n- Ship: Release it\n- Hold: Wait for review\n:::\n")
	rewrite := func(pictures string) error {
		question := pictures + " Run the audit first?"
		return sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Question: &question, QuestionMarkdown: true})
	}

	before := liveTree(t, service, artifactID)
	for _, lost := range []struct{ name, picture, link, was, now string }{
		{"a badge whose address begins with its link", runs + "/badge.svg", runs, "[" + badge + "](" + runs + ")", badge},
		{"the second of two pictures with one link", "mac.png", "https://ci.test/runs", mac, "![mac](mac.png)"},
		{"the title of a picture's link", "mac.png", "https://ci.test/runs", mac, "[![mac](mac.png)](https://ci.test/runs)"},
	} {
		t.Run(lost.name, func(t *testing.T) {
			err := rewrite(strings.Replace(linked, lost.was, lost.now, 1))
			var unrepresentable *ErrAskBlockUnrepresentable
			if want := fmt.Sprintf("it drops or changes the link %q or its title on the picture %q", lost.link, lost.picture); !errors.As(err, &unrepresentable) || unrepresentable.Reason != want {
				t.Errorf("err = %v, want the refusal %s", err, want)
			}
			if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) {
				t.Error("a refused rewrite changed the document")
			}
		})
	}

	if err := rewrite(linked); err != nil {
		t.Fatalf("a rewrite that keeps each picture and its link: %v", err)
	}
	if markdown, kept := liveMarkdownOf(t, service, artifactID), linked+" Run the audit first?"; !strings.Contains(markdown, kept) {
		t.Errorf("the document after the rewrite holds no %q:\n%s", kept, markdown)
	}
}

func TestAskBlockQuestionMarkdownLeavesOutTheReadingsABlockClosesWith(t *testing.T) {
	t.Parallel()
	markdown := "::::ask{#flip urgency=\"med\" multiple=\"false\"}\n" +
		"Should the audit run first? See [the run](https://ci.test/runs/7)\n\n" +
		"- Ship: Release it\n- Hold: Wait for review\n\n" +
		":::reading{#r1}\nThe agent reads it as [Ship](https://ci.test/ship).\n:::\n::::\n"
	words, err := AskBlockWording(markdown, "flip")
	if err != nil {
		t.Fatal(err)
	}
	question := words.Markdown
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

// A page waits until its own copy holds the snapshot of a rewrite's receipt, so the snapshot of a
// fork that the unchanged rewrite dropped would keep it waiting for good.
func TestAnUnchangedRewriteAnswersWithTheStoredDocumentBesideAMisplacedMark(t *testing.T) {
	t.Parallel()
	service := newOnePlaceService(t)
	d := newOnePlaceDocument(t, service, onePlaceText+"\n"+flipDecision, "blue", onePlaceOpenComment)
	d.peerEdits(t, copyWords(1, "blue", 2, "Other."))
	owes, err := service.roomOwesPlaces(context.Background(), d.artifactID, service.srv.GetDoc(d.artifactID))
	if err != nil || !owes {
		t.Fatalf("the premise: the document owes a move of its comment's mark: %v, %v", owes, err)
	}
	words, err := AskBlockWording(liveMarkdownOf(t, service, d.artifactID), "flip")
	if err != nil {
		t.Fatal(err)
	}
	question := words.Markdown

	var stored AskBlockText
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		stored, err = service.SetAskBlockText(ctx, d.artifactID, "flip",
			AskBlockEdit{Question: &question, QuestionMarkdown: true, RewriteStarted: time.Now()},
			model.Actor{Kind: "system", ID: "dispatch-reviewer"}, nil)
		return err
	}); err != nil {
		t.Fatalf("the unchanged rewrite: %v", err)
	}
	if stored.Rewrite == nil || !stored.Rewrite.Receipt.Unchanged || stored.Rewrite.Receipt.Saved != question {
		t.Fatalf("the rewrite answers %+v, want an unchanged receipt that saved %q", stored.Rewrite, question)
	}
	held := base64.StdEncoding.EncodeToString(crdt.EncodeSnapshot(crdt.CaptureSnapshot(service.srv.GetDoc(d.artifactID))))
	if stored.Rewrite.Receipt.Snapshot != held {
		t.Fatalf("the receipt's snapshot is %s, want the stored document's %s", stored.Rewrite.Receipt.Snapshot, held)
	}
}
