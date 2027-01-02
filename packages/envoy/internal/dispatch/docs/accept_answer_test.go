package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestAnAcceptAnswersItsSentenceAndTheVersionFromBefore(t *testing.T) {
	t.Parallel()
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	suggestion := func(kind, with string) onePlaceKind {
		return onePlaceKind{name: "the suggestion", table: "comments", mark: MarkSuggestion, suggests: kind, with: with}
	}
	const deploy = "Ana rests. The deploy runs on Friday. Bo reads.\n"
	for _, test := range []struct {
		name, text, quote string
		kind              onePlaceKind
		upload            string
		unsaved           bool
		want, before      string
	}{
		{name: "a replacement", text: deploy, quote: "Friday", kind: suggestion("replace", "Monday"),
			want: "The deploy runs on Monday.", before: deploy},
		{name: "a deletion", text: deploy, quote: " on Friday", kind: suggestion("delete", ""),
			want: "The deploy runs.", before: deploy},
		{name: "a deletion of a whole sentence", text: deploy, quote: "The deploy runs on Friday.", kind: suggestion("delete", ""),
			want: "", before: deploy},
		{name: "an insertion", text: deploy, quote: "on Friday", kind: suggestion("insert", ""),
			want: "The deploy runs on Friday.", before: deploy},
		{name: "a replacement on a paragraph that an upload rewrote", text: "The deploy runs on Friday.\n", quote: "Friday",
			kind: suggestion("replace", "Monday"), upload: "Ana is on leave every Friday in May.\n",
			want: "Ana is on leave every Monday in May.", before: "Ana is on leave every Friday in May.\n"},
		{name: "a replacement beside an edit that no version holds", text: deploy, quote: "Friday",
			kind: suggestion("replace", "Monday"), unsaved: true, want: "The deploy runs on Monday.", before: deploy},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceDocument(t, newOnePlaceService(t), test.text, test.quote, test.kind)
			if test.upload != "" {
				if _, err := joinedReplaceText(d.service, d.artifactID, test.upload, alice); err != nil {
					t.Fatalf("upload: %v", err)
				}
				d.settle(t)
			}
			if test.unsaved {
				editLiveTree(t, d.service, d.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Cy writes."}}})
					return tree
				})
			}
			latest := latestVersionNumber(t, d.service, d.artifactID)

			accepted, err := d.accepted(bob)
			if err != nil {
				t.Fatalf("accept: %v", err)
			}

			if want := (AcceptedSuggestion{Sentence: test.want, Before: VersionBefore{Number: latest, Exact: !test.unsaved}}); accepted != want {
				t.Errorf("the accept answered %+v, want %+v", accepted, want)
			}
			if got := versionMarkdown(t, d.service.store, d.artifactID, accepted.Before.Number); got != test.before {
				t.Errorf("version %d reads %q, want the text from before the accept, %q", accepted.Before.Number, got, test.before)
			}
		})
	}
}

func TestAnAcceptOfSpacesAlonePutsThemBetweenTheWords(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, text, quote, with, sentence, want string }{
		{name: "two spaces become one", text: "The port  closes at noon.\n", quote: "  ", with: " ",
			sentence: "The port closes at noon.", want: "The port closes at noon.\n"},
		{name: "three spaces become two", text: "The port   closes at noon.\n", quote: "   ", with: "  ",
			sentence: "The port  closes at noon.", want: "The port  closes at noon.\n"},
		{name: "a word becomes a space", text: "The port-closes at noon.\n", quote: "-", with: " ",
			sentence: "The port closes at noon.", want: "The port closes at noon.\n"},
		{name: "a space becomes a tab", text: "The port closes at noon.\n", quote: " closes ", with: "\t",
			sentence: "The port\tat noon.", want: "The port\tat noon.\n"},
		{name: "a line break beside the space falls away", text: "The port  closes at noon.\n", quote: "  ", with: " \n",
			sentence: "The port closes at noon.", want: "The port closes at noon.\n"},
		{name: "at the start of a block", text: "Early, the port closes.\n", quote: "Early, ", with: " ",
			sentence: "the port closes.", want: "the port closes.\n"},
		{name: "at the end of a block", text: "The port closes early\n", quote: " early", with: " ",
			sentence: "The port closes", want: "The port closes\n"},
		{name: "a whole block", text: "Ana rests.\n\nThe port closes.\n\nBo reads.\n", quote: "The port closes.", with: " ",
			sentence: "", want: "Ana rests.\n\n\n\nBo reads.\n"},
		{name: "after bold text", text: "The **port**  closes at noon.\n", quote: "  ", with: " ",
			sentence: "The port closes at noon.", want: "The **port** closes at noon.\n"},
		{name: "before bold text", text: "The  **port** closes at noon.\n", quote: "  ", with: " ",
			sentence: "The port closes at noon.", want: "The **port** closes at noon.\n"},
		{name: "after a link", text: "The [port](https://port.example)  closes at noon.\n", quote: "  ", with: " ",
			sentence: "The port closes at noon.", want: "The [port](https://port.example) closes at noon.\n"},
		{name: "inside bold text", text: "The **port  closes** at noon.\n", quote: "  ", with: " ",
			sentence: "The port closes at noon.", want: "The **port closes** at noon.\n"},
		{name: "inside a link", text: "The [port  closes](https://port.example) at noon.\n", quote: "  ", with: " ",
			sentence: "The port closes at noon.", want: "The [port closes](https://port.example) at noon.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			d := newOnePlaceDocument(t, newOnePlaceService(t), test.text, test.quote, onePlaceKind{
				name: "the suggestion", table: "comments", mark: MarkSuggestion, suggests: "replace", with: test.with,
			})
			accepted, err := d.accepted(model.Actor{Kind: "user", ID: "bob"})
			if err != nil {
				t.Fatalf("accept: %v", err)
			}
			if accepted.Sentence != test.sentence {
				t.Errorf("the accept answered the sentence %q, want %q", accepted.Sentence, test.sentence)
			}
			if got := liveMarkdownOf(t, d.service, d.artifactID); got != test.want {
				t.Errorf("the document reads %q after the accept, want %q", got, test.want)
			}
		})
	}
}

func TestAnAcceptInAShortRowAnswersTheChangedCell(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "| H1 | H2 |\n| --- | --- |\n| A | B |\n| X | x |\n| YQ | y |\n| C | D |\n")
	shortenLiveRows(t, service, artifactID, 2, 3)
	browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", "Q", pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{
		ID: pmdoc.Some("s1"), By: pmdoc.Some("user:bob"), Kind: pmdoc.Some("delete"),
	}})
	var accepted AcceptedSuggestion
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		accepted, err = service.AcceptSuggestion(ctx, artifactID, "", "s1", "", model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if accepted.Sentence != "Y" {
		t.Errorf("the accept answered the sentence %q, want the changed cell", accepted.Sentence)
	}
}

func TestARefusedAcceptAnswersNoSentence(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Ana rests.\n")
	err := joinedWrite(service, func(ctx context.Context) error {
		accepted, err := service.AcceptSuggestion(ctx, artifactID, "", "gone", "x", model.Actor{Kind: "user", ID: "alice"})
		if accepted != (AcceptedSuggestion{}) {
			t.Errorf("a refused accept answered %+v", accepted)
		}
		return err
	})
	if !errors.Is(err, ErrAnchorOrphaned) {
		t.Errorf("accept a mark that is not there: %v, want ErrAnchorOrphaned", err)
	}
}
