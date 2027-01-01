package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func replaceWords(find, with string) model.EditOp {
	return model.EditOp{Op: "replace", Find: find, With: with}
}

func editAsAgent(t *testing.T, service *Service, document string, op model.EditOp) EditOutcome {
	t.Helper()
	edit, err := joinedApplyOps(service, document, []model.EditOp{op}, editingSession, nil)
	if err != nil {
		t.Fatalf("the agent's edit = %v, want it taken", err)
	}
	return edit
}

func requireRewordedAnsweredAsks(t *testing.T, service *Service, document string, edit EditOutcome, want ...string) {
	t.Helper()
	reworded, err := edit.RewordedAnsweredAsks(context.Background(), service.store.Pool, document)
	if err != nil {
		t.Fatal(err)
	}
	named := make([]string, len(reworded))
	for index, ask := range reworded {
		named[index] = ask.ID
	}
	if strings.Join(named, " ") != strings.Join(want, " ") {
		t.Errorf("the edit reworded the answered asks %q, want %q", named, want)
	}
}

func TestAnAgentsEditOfWhatAnAnsweredAskAsksIsTakenNamedAndPutBack(t *testing.T) {
	t.Parallel()
	service, document, ask := answeredParcels(t)
	want := storedAsk(t, service, document)
	for name, op := range map[string]model.EditOp{
		"a word of the question": replaceWords("carries", "moves"),
		"the label of an option": replaceWords("Morning", "Noon"),
		"an option more":         {Op: "insert", After: "Leaves at six.", Markdown: "- Night: Leaves at one."},
		"several answers":        {Op: "retype", Block: "parcels", Type: "ask", Attributes: model.EditAttributes{"multiple": []byte(`true`)}},
		"the urgency":            {Op: "retype", Block: "parcels", Type: "ask", Attributes: model.EditAttributes{"urgency": []byte(`"high"`)}},
	} {
		t.Run(name, func(t *testing.T) {
			requireRewordedAnsweredAsks(t, service, document, editAsAgent(t, service, document, op), ask)
			settleTwiceBackTo(t, service, document, want)
		})
	}
}

func TestAnAgentsEditThatLeavesAnAnsweredAsksDecisionNamesNoAsk(t *testing.T) {
	t.Parallel()
	typed := func(t *testing.T, service *Service, document string) {
		typeWord(newRoomPeer(t, service, document, 1, typist, nil), "Run ", "first", "last")
	}
	for name, test := range map[string]struct {
		before   func(t *testing.T, service *Service, document string)
		op       model.EditOp
		rewords  bool
		settled  func(markdown string) string
		snapshot bool
	}{
		"a word made bold": {
			op: replaceWords("carries", "**carries**"), settled: replacing("carries", "**carries**"),
		},
		"a decided word put back": {before: typed, op: replaceWords("last", "first"), rewords: true},
		"an edit elsewhere over a person's typing, with a version of both": {
			before: typed, op: replaceWords("Closing words.", "Closing lines."), snapshot: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document, _ := answeredParcels(t)
			want := storedAsk(t, service, document)
			if test.settled != nil {
				want.markdown = test.settled(want.markdown)
			}
			if test.before != nil {
				test.before(t, service, document)
			}
			edit := editAsAgent(t, service, document, test.op)
			if edit.RewordsAsks() != test.rewords {
				t.Errorf("the edit rewords an ask = %t, want %t", edit.RewordsAsks(), test.rewords)
			}
			requireRewordedAnsweredAsks(t, service, document, edit)
			if test.snapshot {
				if err := joinedWrite(service, func(ctx context.Context) error {
					_, err := service.SnapshotVersion(ctx, document, editingSession)
					return err
				}); err != nil {
					t.Fatalf("store a version of the edit and the typing: %v", err)
				}
			}
			settleTwiceBackTo(t, service, document, want)
		})
	}
}

func TestAnAgentsEditOfAnAskNobodyAnsweredNamesNoAsk(t *testing.T) {
	t.Parallel()
	for name, resolved := range map[string]bool{"open": false, "resolved": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, document := newTestService(t)
			openParcels(t, service, document, parcelsDocument)
			if resolved {
				decideParcels(t, service, document, false)
				settleCurrentGeneration(t, service, document)
			}
			want := storedAsk(t, service, document)
			requireRewordedAnsweredAsks(t, service, document, editAsAgent(t, service, document, replaceWords("carries", "moves")))
			if !resolved {
				want.markdown = strings.Replace(want.markdown, "carries", "moves", 1)
			}
			settleTwiceBackTo(t, service, document, want)
			if asked := blockAskOn(t, service, document, "parcels"); strings.Contains(asked.Question, "moves") == resolved {
				t.Errorf("the ask's row asks %q after the settlement", asked.Question)
			}
		})
	}
}
