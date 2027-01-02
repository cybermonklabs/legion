package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func renderBlock(block *pmdoc.Node) (string, error) {
	return pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}})
}

const shipBrackets = ":::ask{#ship urgency=\"med\" multiple=\"false\"}\n" +
	"Ship [y] now?\n\n- Yes: Go\n- No: Wait\n:::\n"

func TestAQuestionsWordsGoThroughTheCodec(t *testing.T) {
	t.Parallel()
	question := "Ship [x] now?"
	options := []model.AskOption{{Label: "Yes", Description: "Go at once"}, {Label: "No", Description: "Wait"}}
	for name, test := range map[string]struct {
		edit                  AskBlockEdit
		read, original, saved string
		want                  AskBlockText
	}{
		"a question as plain text": {
			edit: AskBlockEdit{Question: &question},
			read: `Ship \[x] now?`,
			want: AskBlockText{Question: question, Options: []model.AskOption{{Label: "Yes", Description: "Go"}, {Label: "No", Description: "Wait"}}},
		},
		"a question as Markdown": {
			edit:     AskBlockEdit{Question: &question, QuestionMarkdown: true, RewriteStarted: time.Now()},
			read:     question,
			original: `Ship \[y] now?`, saved: `Ship \[x] now?`,
			want: AskBlockText{Question: question, Options: []model.AskOption{{Label: "Yes", Description: "Go"}, {Label: "No", Description: "Wait"}}},
		},
		"options": {
			edit: AskBlockEdit{Options: &options},
			read: "* Yes: Go at once",
			want: AskBlockText{Question: "Ship [y] now?", Options: options},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, document, shipBrackets)
			settleCurrentGeneration(t, service, document)
			editor := doctexttest.Respelled()
			var sent []string
			service.codec = doctexttest.Codec{
				WriterNumber: editor.WriterNumber,
				ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
					for _, piece := range pieces {
						if piece.Source == doctext.Sent {
							sent = append(sent, piece.Markdown)
						}
					}
					return editor.Read(ctx, pieces)
				},
				WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
					writings, err := editor.Write(ctx, runs)
					for index := range writings {
						if runs[index].Blocks[0].Type == "bullet_list" {
							writings[index].Markdown = strings.ReplaceAll("\n"+writings[index].Markdown, "\n- ", "\n* ")[1:]
						}
					}
					return writings, err
				},
			}

			var stored AskBlockText
			if err := joinedWrite(service, func(ctx context.Context) error {
				var err error
				stored, err = service.SetAskBlockText(ctx, document, "ship", test.edit, model.Actor{Kind: "user", ID: "alice"}, nil)
				return err
			}); err != nil {
				t.Fatalf("the edit: %v", err)
			}
			if !strings.Contains(strings.Join(sent, "\n"), test.read) {
				t.Errorf("the codec read %q, want %q, which only its own writing holds", sent, test.read)
			}
			if stored.Question != test.want.Question || !reflect.DeepEqual(stored.Options, test.want.Options) {
				t.Errorf("the ask's row takes %q %+v, want %q %+v", stored.Question, stored.Options, test.want.Question, test.want.Options)
			}
			if test.original == "" {
				return
			}
			if stored.Rewrite == nil || stored.Rewrite.Original != test.original || stored.Rewrite.Receipt.Saved != test.saved {
				t.Errorf("the rewrite's receipt is %+v, want the question as the codec writes it: %q, then %q", stored.Rewrite, test.original, test.saved)
			}
		})
	}
}

func TestAQuestionThatReadsBackWithTheSameWordsIsTaken(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		become  string
		refused string
	}{
		"other blocks, the same words": {become: "Ship **\\[y]** now?"},
		"other words":                  {become: "Ship it later?", refused: "question"},
		"no question":                  {become: "", refused: "block"},
	} {
		codec := doctexttest.Codec{WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
			writings, err := doctext.Go().Write(ctx, runs)
			for index := range writings {
				writings[index].Markdown = strings.Replace(writings[index].Markdown, "Ship [y] now?", test.become, 1)
				writings[index].Same, writings[index].Refused = false, pmdoc.ErrMisreadRendering
			}
			return writings, err
		}}
		tree, err := pmdoc.Parse(shipBrackets)
		if err != nil {
			t.Fatal(err)
		}
		block, err := askBlockOf(tree, "ship")
		if err != nil {
			t.Fatal(err)
		}
		err = verifyAskBlockRoundTrip(t.Context(), codec, tree, "ship",
			AskBlockText{Question: block.question, Options: block.options, Multiple: block.multiple, Urgency: block.urgency}, true)
		var unrepresentable *ErrAskBlockUnrepresentable
		if test.refused == "" && err != nil || test.refused != "" && (!errors.As(err, &unrepresentable) || unrepresentable.Field != test.refused) {
			t.Errorf("%s: %v, want a refusal of %q", name, err, test.refused)
		}
	}
}

func TestADecidedWordingWithoutAnAnswerIsPutBackLater(t *testing.T) {
	t.Parallel()
	service, document := newTestService(t)
	ask := openParcels(t, service, document, parcelsDocument)
	decideParcels(t, service, document, true)
	settleCurrentGeneration(t, service, document)
	if _, err := service.store.Pool.Exec(context.Background(), `update asks set question = replace(question, 'which train', 'which cart') where id = $1`, ask); err != nil {
		t.Fatalf("change the ask's row: %v", err)
	}
	typeWord(newRoomPeer(t, service, document, 1, typist, nil), "Closing words.", "words", "lines")
	awaitRoomAppends(t, service, document, "become durable", service.waitForDurableAppends)
	before := latestVersionNumber(t, service, document)
	var failed atomic.Bool
	service.codec = doctexttest.Codec{WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
		writings, err := doctext.Go().Write(ctx, runs)
		for _, writing := range writings {
			if strings.Contains(writing.Markdown, "which cart") && !failed.Swap(true) {
				return nil, doctext.ErrUnavailable
			}
		}
		return writings, err
	}}

	outcome := settleAtOnce(context.Background(), service, document)
	if !errors.Is(outcome.err, doctext.ErrNoAnswer) || outcome.next != settleRetry {
		t.Fatalf("the settlement without an answer ended with %v and next step %d, want the missing answer and a retry", outcome.err, outcome.next)
	}
	if after := latestVersionNumber(t, service, document); after != before {
		t.Fatalf("the settlement without an answer stored version %d, want none after %d", after, before)
	}
	settleCurrentGeneration(t, service, document)
	if markdown := storedMarkdown(t, service.store, document); !strings.Contains(markdown, "which cart") || !strings.Contains(markdown, "Closing lines.") {
		t.Errorf("the next settlement stored\n%s\nwant the decided words and the typing", markdown)
	}
}
