package docs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnEditOfADocumentThatRendersNoTextAnswersWarmAsCold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const inserted = "The edit inserted this paragraph.\n"
	for _, document := range []struct {
		name     string
		markdown string
		before   []model.EditOp
	}{
		{name: "empty"},
		{name: "emptied", markdown: "Only text.\n", before: []model.EditOp{{Op: "replace", Find: "Only text.", With: ""}}},
	} {
		for _, edit := range []struct {
			name string
			ops  func(id string) []model.EditOp
			want string
		}{
			{"insert after the block", func(id string) []model.EditOp {
				return []model.EditOp{{Op: "insert", After: "block:" + id, Markdown: inserted}}
			}, inserted},
			{"delete the block", func(id string) []model.EditOp { return []model.EditOp{{Op: "delete", Block: id}} }, ""},
			{"move the block to the start", func(id string) []model.EditOp {
				return []model.EditOp{{Op: "move", Block: id, Before: "start"}}
			}, ""},
			{"retype the block to a callout", func(id string) []model.EditOp {
				return []model.EditOp{{Op: "retype", Block: id, Type: "callout", Attributes: model.EditAttributes{"kind": json.RawMessage(`"warning"`), "title": json.RawMessage(`"Retyped"`)}}}
			}, ":::callout"},
		} {
			for _, room := range []string{"cold", "warm"} {
				t.Run(document.name+"/"+edit.name+"/"+room, func(t *testing.T) {
					service := newTestServiceOn(t, database)
					id := createDocument(t, database, "# First")
					var block string
					if err := joinedWrite(service, func(ctx context.Context) error {
						seeded, err := service.SeedText(ctx, id, document.markdown, reuseAlice)
						if err == nil {
							block = seeded.Tree.Children[0].ID()
						}
						return err
					}); err != nil {
						t.Fatal(err)
					}
					if document.before != nil {
						if err := joinedWrite(service, applyOps(service, id, reuseAgent, document.before...)); err != nil {
							t.Fatalf("empty the document: %v", err)
						}
					}
					if room == "cold" {
						service = newTestServiceOn(t, database)
					} else if err := service.warmLiveDocument(t.Context(), id); err != nil {
						t.Fatal(err)
					}
					if err := joinedWrite(service, applyOps(service, id, reuseAgent, edit.ops(block)...)); err != nil {
						t.Fatalf("the edit answered %v, want it applied", err)
					}
					got, err := service.Text(t.Context(), id)
					if err != nil || got != edit.want && (edit.want == "" || !strings.HasPrefix(got, edit.want)) {
						t.Errorf("the edited document reads %q (%v), want %q", got, err, edit.want)
					}
				})
			}
		}
	}
}
