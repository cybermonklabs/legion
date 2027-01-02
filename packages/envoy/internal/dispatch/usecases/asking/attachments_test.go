package asking

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	ridgeLine = "![ridge.png](dispatch://ACME-1/artifact/ridge-png@v1)"
	cliffLine = "![cliff.png](dispatch://ACME-1/artifact/cliff-png@v1)"
)

// The picture lines of these tests are lines that Dispatch takes for pictures: without this, a
// test below that keeps a paragraph of them would pass for the wrong reason.
func TestThePictureLinesOfTheseTestsArePictures(t *testing.T) {
	t.Parallel()
	for _, line := range []string{ridgeLine, cliffLine} {
		if pictureAddress(line) == "" {
			t.Fatalf("%q is no picture line", line)
		}
	}
	if body, paragraph := splitQuestionPictures("Which way?\n\n" + ridgeLine + "\n" + cliffLine); body != "Which way?" || paragraph != ridgeLine+"\n"+cliffLine {
		t.Fatalf("the question splits into %q and %q, want its wording and its paragraph of pictures", body, paragraph)
	}
}

// RenderQuestion stores the wording as written, then what it adds; wordingOf takes back what it
// added and nothing of the wording.
func TestTheWordingComesBackFromWhatDispatchRendered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, wording, ref string
		pictures           []string
		want               string
	}{
		{"wording alone", "Which way?", "", nil, "Which way?"},
		{"a reference", "Which way?", legacyTarget, nil, "Which way?\n\nRef: " + legacyTarget},
		{"a reference the wording cites", "See " + legacyTarget + ".", legacyTarget, nil, "See " + legacyTarget + "."},
		{"a wording that ends with another reference line", "Which way?\n\nRef: dispatch://ACME-2", legacyTarget, nil,
			"Which way?\n\nRef: dispatch://ACME-2\n\nRef: " + legacyTarget},
		{"pictures", "Which way?", "", []string{ridgeLine, cliffLine}, "Which way?\n\n" + ridgeLine + "\n" + cliffLine},
		{"pictures alone", "", "", []string{ridgeLine}, ridgeLine},
		{"a reference and a picture", "Which way?", legacyTarget, []string{ridgeLine}, "Which way?\n\nRef: " + legacyTarget + "\n\n" + ridgeLine},
		{"a picture the wording shows", "This one: " + ridgeLine, "", []string{ridgeLine}, "This one: " + ridgeLine},
		{"a typed paragraph of pictures and an attached picture", "Which way?\n\n" + cliffLine, "", []string{ridgeLine},
			"Which way?\n\n" + cliffLine + "\n\n" + ridgeLine},
		{"a wording that ends with spaces in code", "Which output?\n\n    value  ", "", []string{ridgeLine},
			"Which output?\n\n    value  \n\n" + ridgeLine},
		{"a wording that ends with a line break", "Which way?\n", "", []string{ridgeLine}, "Which way?\n\n\n" + ridgeLine},
		{"a reference after a wording that ends with a line break", "Which way?\n", legacyTarget, []string{ridgeLine},
			"Which way?\n\n\nRef: " + legacyTarget + "\n\n" + ridgeLine},
		{"a wording that ends inside a fenced code block", "Which output?\n\n~~~text\nvalue", legacyTarget, []string{ridgeLine},
			"Which output?\n\n~~~text\nvalue\n~~~\n\nRef: " + legacyTarget + "\n\n" + ridgeLine},
		{"pictures after a wording that ends inside a fenced code block", "Which output?\n\n````\nvalue\n", "", []string{ridgeLine},
			"Which output?\n\n````\nvalue\n````\n\n" + ridgeLine},
		{"a wording that ends inside a fenced code block opened past three spaces", "Which output?\n\n   ```sh\nvalue", legacyTarget, nil,
			"Which output?\n\n   ```sh\nvalue\n```\n\nRef: " + legacyTarget},
		{"a wording that ends inside a fenced code block in a list item", "Which output?\n\n- ```\n  value", legacyTarget, nil,
			"Which output?\n\n- ```\n  value\n\nRef: " + legacyTarget},
		{"a wording that ends inside a fenced code block in a quote", "Which output?\n\n> ```\n> value", legacyTarget, nil,
			"Which output?\n\n> ```\n> value\n\nRef: " + legacyTarget},
		{"a wording that ends inside an indented code block", "Which output?\n\n    ```\n    value", legacyTarget, nil,
			"Which output?\n\n    ```\n    value\n\nRef: " + legacyTarget},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			question, attached := RenderQuestion(row.wording, row.ref, row.pictures)
			if question != row.want {
				t.Fatalf("rendered %q, want %q", question, row.want)
			}
			if attached == nil || attached.Ref != row.ref || !slices.Equal(attached.Pictures, row.pictures) {
				t.Fatalf("recorded %+v, want the reference %q and the pictures %q", attached, row.ref, row.pictures)
			}
			if footer := strings.LastIndex(question, questionRefPrefix+row.ref); attached.FooterAt != nil &&
				(footer < 0 || text.InCode(text.CodeRanges(question), footer+len("\n\n"))) {
				t.Fatalf("rendered no footer of %q outside code", question)
			}
			shown := shownPictures(question)
			for _, line := range row.pictures {
				if !shown[pictureAddress(line)] {
					t.Fatalf("%q does not show the picture %s", question, line)
				}
			}
			if wording := wordingOf(question, attached); wording != row.wording {
				t.Fatalf("took back %q from %q, want the wording %q", wording, question, row.wording)
			}
		})
	}
}

// Where the stored question no longer ends with what the record says Dispatch added there, that
// text is the author's, and stays.
func TestTextThatNoLongerEndsAsRecordedStays(t *testing.T) {
	t.Parallel()
	_, attached := RenderQuestion("Which way?", legacyTarget, []string{ridgeLine})
	for _, question := range []string{
		"Which way, edited?\n\nRef: " + legacyTarget + "\n\n" + ridgeLine,
		"Which way?\n\nRef: dispatch://ACME-2",
		"Which way?\n\nRef: " + legacyTarget + "\n\n" + cliffLine,
	} {
		if wording := wordingOf(question, attached); wording != question {
			t.Errorf("took back %q from %q, want the text kept", wording, question)
		}
	}
}

// An edit takes back what Dispatch added for the ask's record, puts what it sends in place of the
// recorded wording, reference and pictures, and renders the question again.
func TestAnEditRendersTheAttachmentsOfItsRecord(t *testing.T) {
	t.Parallel()
	rendered := func(wording, ref string, pictures ...string) asks.Ask {
		question, attached := RenderQuestion(wording, ref, pictures)
		return asks.Ask{Question: question, Attachments: attached}
	}
	for _, row := range []struct {
		name  string
		ask   asks.Ask
		edits []Edit
		want  string
	}{
		{"a picture the wording showed, after a reword that does not show it",
			rendered("This one: "+ridgeLine, "", ridgeLine), []Edit{{Question: new("Which way now?")}}, "Which way now?\n\n" + ridgeLine},
		{"a typed paragraph of pictures, after the pictures are cleared",
			rendered("Which way?\n\n"+cliffLine, "", ridgeLine), []Edit{{Pictures: &[]string{}}}, "Which way?\n\n" + cliffLine},
		{"a typed paragraph of pictures, after the pictures are cleared and a reword",
			rendered("Which way?\n\n"+cliffLine, "", ridgeLine), []Edit{{Pictures: &[]string{}}, {Question: new("Which way now?")}}, "Which way now?"},
		{"a reference, after the pictures are replaced",
			rendered("Which way?", legacyTarget, ridgeLine), []Edit{{Pictures: &[]string{cliffLine}}}, "Which way?\n\nRef: " + legacyTarget + "\n\n" + cliffLine},
		{"pictures, after the reference is cleared",
			rendered("Which way?", legacyTarget, ridgeLine), []Edit{{Ref: new("")}}, "Which way?\n\n" + ridgeLine},
		{"a reference the wording cited, after a reword that drops it",
			rendered("See "+legacyTarget+".", legacyTarget), []Edit{{Question: new("Which way now?")}}, "Which way now?\n\nRef: " + legacyTarget},
		{"spaces that end the wording in code, after the pictures are cleared",
			rendered("Which output?\n\n    value  ", "", ridgeLine), []Edit{{Pictures: &[]string{}}}, "Which output?\n\n    value  "},
		{"a wording that ends inside a fenced code block, after its reference and pictures are cleared",
			rendered("Which output?\n\n~~~text\nvalue", legacyTarget, ridgeLine), []Edit{{Ref: new(""), Pictures: &[]string{}}}, "Which output?\n\n~~~text\nvalue"},
		{"a wording that ends inside a fenced code block, after its pictures are replaced",
			rendered("Which output?\n\n~~~text\nvalue", legacyTarget, ridgeLine), []Edit{{Pictures: &[]string{cliffLine}}},
			"Which output?\n\n~~~text\nvalue\n~~~\n\nRef: " + legacyTarget + "\n\n" + cliffLine},
		{"a wording that ends inside a fenced code block, after its reference is cleared and its pictures attached again",
			rendered("Which output?\n\n~~~text\nvalue", legacyTarget, ridgeLine), []Edit{{Ref: new("")}, {Pictures: &[]string{ridgeLine}}},
			"Which output?\n\n~~~text\nvalue\n~~~\n\n" + ridgeLine},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ask := row.ask
			for _, edit := range row.edits {
				wording := edit.of(ask)
				ask.Question, ask.Attachments = wording.Question, wording.Attachments
			}
			if ask.Question != row.want {
				t.Fatalf("the edits leave %q, want %q", ask.Question, row.want)
			}
		})
	}
}

// An ask without a record is taken to attach the paragraph of pictures that ends its question, and
// the reference footer before it where the ask holds that reference.
func TestALegacyAskAttachesItsTrailingPictures(t *testing.T) {
	t.Parallel()
	question := legacyQuestion("Which way?", legacyTarget) + "\n\n" + ridgeLine
	held := legacyAttachments(question, legacyRefFooter(question))
	want := &model.AskAttachments{Ref: legacyTarget, FooterAt: new(len("Which way?")), Pictures: []string{ridgeLine},
		PicturesAt: new(len(legacyQuestion("Which way?", legacyTarget)))}
	if held.Ref != want.Ref || *held.FooterAt != *want.FooterAt || !slices.Equal(held.Pictures, want.Pictures) || *held.PicturesAt != *want.PicturesAt {
		t.Fatalf("inferred %+v from %q, want %+v", held, question, want)
	}
	for _, row := range []struct {
		name     string
		attached *model.AskAttachments
		edit     Edit
		want     string
	}{
		{"a reword of the ask that holds its reference", held, Edit{Question: new("Which way now?")},
			"Which way now?\n\nRef: " + legacyTarget + "\n\n" + ridgeLine},
		{"a clear of the pictures of the ask that does not hold its reference", legacyAttachments(question, nil), Edit{Pictures: &[]string{}},
			legacyQuestion("Which way?", legacyTarget)},
	} {
		if got := row.edit.of(asks.Ask{Question: question, Attachments: row.attached}).Question; got != row.want {
			t.Errorf("%s leaves %q, want %q", row.name, got, row.want)
		}
	}
	if attached := legacyAttachments("Which way?", nil); len(attached.Pictures) != 0 || attached.PicturesAt != nil || attached.Ref != "" {
		t.Errorf("a question without pictures or footer inferred %+v, want nothing attached", attached)
	}
}
