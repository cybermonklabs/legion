package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const answeredByTheEditor = "Answered by the editor's [code]."

type askedEditor struct {
	mu      sync.Mutex
	asked   []string
	refuses error
}

type editorQuestion struct {
	Op      string `json:"op"`
	Changes []struct {
		Op string `json:"op"`
	} `json:"changes"`
	Given []struct {
		Unit struct {
			At   int `json:"at"`
			Node struct {
				Attrs struct {
					BlockID string `json:"blockId"`
				} `json:"attrs"`
			} `json:"node"`
		} `json:"unit"`
	} `json:"given"`
}

func (e *askedEditor) codec() doctext.Codec {
	codec := doctexttest.Respelled()
	codec.EditFunc = e.edit
	return codec
}

func (e *askedEditor) edit(_ context.Context, request []byte) ([]byte, error) {
	var question editorQuestion
	if err := json.Unmarshal(request, &question); err != nil {
		return nil, err
	}
	if question.Given[0].Unit.At > 0 {
		return json.Marshal(map[string]any{"is": "missing", "needs": []any{map[string]any{"is": "document"}}})
	}
	ops := make([]string, len(question.Changes))
	for index, change := range question.Changes {
		ops[index] = change.Op
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.asked = append(e.asked, strings.Join(append([]string{question.Op + ":"}, ops...), " "))
	if e.refuses != nil {
		return nil, e.refuses
	}
	first := question.Given[0].Unit.Node.Attrs.BlockID
	if question.Op == "find blocks" {
		return json.Marshal(map[string]any{"is": "found", "blocks": slices.Repeat([]string{first}, len(ops))})
	}
	put := map[string]any{
		"where": map[string]any{"is": "blocks", "from": 0, "to": 1},
		"nodes": []any{map[string]any{"type": "paragraph", "attrs": map[string]any{"blockId": first}, "content": []any{map[string]any{"type": "text", "text": answeredByTheEditor}}}},
	}
	markdown := strings.Replace(answeredByTheEditor, "[", `\[`, 1) + "\n"
	return json.Marshal(map[string]any{
		"is":    "settled",
		"steps": slices.Repeat([]any{map[string]any{"guard": map[string]any{}, "put": []any{put}}}, len(ops)),
		"settled": []any{map[string]any{
			"put": put, "markdown": markdown, "starts": []int{0}, "same": true, "grew": map[string]any{"elements": 0, "nodes": 0, "cells": 0},
			"offsets": []any{map[string]any{"id": first, "type": "paragraph", "from": 0, "to": len(markdown) - 1}},
		}},
	})
}

func (e *askedEditor) takes() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	asked := e.asked
	e.asked = nil
	return asked
}

const askedDocument = "One [word].\n\nTwo words.\n\n| A | B |\n| --- | --- |\n| c | d |\n| e | f |\n"

func serviceAskingTheEditor(t *testing.T) (*Service, string, *askedEditor) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, askedDocument)
	editor := &askedEditor{}
	service.codec = editor.codec()
	return service, artifactID, editor
}

func (e *askedEditor) answers(t *testing.T, want ...string) {
	t.Helper()
	if asked := e.takes(); !slices.Equal(asked, want) {
		t.Errorf("the editor's code was asked %q, want %q", asked, want)
	}
}

func holdsTheAnswer(t *testing.T, text, answer string) {
	t.Helper()
	if !strings.HasPrefix(text, answer) || !strings.Contains(text, "Two words.") {
		t.Errorf("the edit wrote %q, want it to start with %q and to keep what the answer does not name", text, answer)
	}
}

func TestAnEditIsAnsweredByTheEditorsCode(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	replace := []model.EditOp{{Op: "replace", Find: "Two words", With: "Three"}}
	const written = "Answered by the editor's \\[code].\n"
	for name, edit := range map[string]func(t *testing.T, service *Service, artifactID string, editor *askedEditor){
		"an edit": func(t *testing.T, service *Service, artifactID string, editor *askedEditor) {
			if _, err := joinedApplyOps(service, artifactID, replace, alice, nil); err != nil {
				t.Fatal(err)
			}
			editor.answers(t, "edit document: replace")
			holdsTheAnswer(t, textOfTree(liveTree(t, service, artifactID)), answeredByTheEditor)
		},
		"an edit of the document that its caller read": func(t *testing.T, service *Service, artifactID string, editor *askedEditor) {
			token := tokenOfTree(t, liveTree(t, service, artifactID))
			if _, err := joinedApplyOps(service, artifactID, replace, alice, &model.EditPrecondition{Document: token}); err != nil {
				t.Fatal(err)
			}
			editor.answers(t, "edit document: replace")
			holdsTheAnswer(t, textOfTree(liveTree(t, service, artifactID)), answeredByTheEditor)
		},
		"an edit that is checked before its write": func(t *testing.T, service *Service, artifactID string, editor *askedEditor) {
			tree := liveTree(t, service, artifactID)
			row := []model.EditOp{{Op: "delete_row", Block: tree.Children[2].ID(), Index: json.RawMessage("2")}}
			if _, err := joinedApplyOps(service, artifactID, row, alice, &model.EditPrecondition{Document: tokenOfTree(t, tree)}); err != nil {
				t.Fatal(err)
			}
			editor.answers(t, "edit document: delete_row")
			holdsTheAnswer(t, textOfTree(liveTree(t, service, artifactID)), answeredByTheEditor)
		},
		"the rows of the document that its caller read": func(t *testing.T, service *Service, artifactID string, editor *askedEditor) {
			tree := liveTree(t, service, artifactID)
			row := model.EditOp{Op: "delete_row", Block: tree.Children[2].ID(), Index: json.RawMessage("2")}
			snapshots, err := service.tableSnapshotsOf(t.Context(), tree, []model.EditOp{replace[0], row}, notInTransaction)
			if err != nil || len(snapshots) != 1 {
				t.Errorf("the rows are %+v: %v", snapshots, err)
			}
			editor.answers(t, "edit document: replace delete_row")
		},
		"the preview of an edit": func(t *testing.T, service *Service, artifactID string, editor *askedEditor) {
			before, after, _, err := service.PreviewEdit(t.Context(), artifactID, replace, model.EditPrecondition{Document: tokenOfTree(t, liveTree(t, service, artifactID))})
			if err != nil {
				t.Fatal(err)
			}
			editor.answers(t, "edit document: replace")
			holdsTheAnswer(t, after, written)
			holdsTheAnswer(t, before, "One \\[word].\n")
		},
		"the preview of a suggestion": func(t *testing.T, service *Service, artifactID string, editor *askedEditor) {
			before, after, _, err := service.PreviewSuggestion(t.Context(), artifactID, "One", "Three", nil)
			if err != nil {
				t.Fatal(err)
			}
			editor.answers(t, "edit document: accept")
			holdsTheAnswer(t, after, written)
			holdsTheAnswer(t, before, "One \\[word].\n")
		},
		"an accepted suggestion": func(t *testing.T, service *Service, artifactID string, editor *askedEditor) {
			mark := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
			if _, err := joinedMarkQuote(service, artifactID, mark, "One", nil); err != nil {
				t.Fatal(err)
			}
			if err := joinedAcceptSuggestion(service, artifactID, "s1", "Three", alice); err != nil {
				t.Fatal(err)
			}
			editor.answers(t, "edit document: accept")
			holdsTheAnswer(t, textOfTree(liveTree(t, service, artifactID)), answeredByTheEditor)
		},
		"a rejected suggestion": func(t *testing.T, service *Service, artifactID string, editor *askedEditor) {
			browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", "One", testInsertMarkAttrs("s1", "user:bob"))
			if err := joinedRejectSuggestion(service, artifactID, "s1", alice); err != nil {
				t.Fatal(err)
			}
			editor.answers(t, "edit document: reject")
			holdsTheAnswer(t, textOfTree(liveTree(t, service, artifactID)), answeredByTheEditor)
		},
		"the advice on a block that is gone": func(t *testing.T, service *Service, artifactID string, editor *askedEditor) {
			held := liveTree(t, service, artifactID).Children[0].ID()
			precondition := model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: "gone", Token: tokenOf([32]byte{})}}}
			_, err := joinedApplyOps(service, artifactID, replace, alice, &precondition)
			if advice := fmt.Sprintf("The block whose text is %q now has the id %q.", "Two words", held); err == nil || !strings.Contains(err.Error(), advice) {
				t.Errorf("the refusal says %v, want it to say %q", err, advice)
			}
			editor.answers(t, "find blocks: replace")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, editor := serviceAskingTheEditor(t)
			edit(t, service, artifactID, editor)
		})
	}
}

func TestAnEditWithoutAnAnswerChangesNothing(t *testing.T) {
	t.Parallel()
	service, artifactID, editor := serviceAskingTheEditor(t)
	editor.refuses = doctext.ErrLimit
	alice := model.Actor{Kind: "user", ID: "alice"}
	before := liveTree(t, service, artifactID)
	document := model.EditPrecondition{Document: tokenOfTree(t, before)}
	replace := []model.EditOp{{Op: "replace", Find: "Two words", With: "Three"}}
	row := []model.EditOp{{Op: "delete_row", Block: before.Children[2].ID(), Index: json.RawMessage("2")}}
	for name, edit := range map[string]func() error{
		"an edit":                          func() error { _, err := joinedApplyOps(service, artifactID, replace, alice, nil); return err },
		"an edit of a document as read":    func() error { _, err := joinedApplyOps(service, artifactID, replace, alice, &document); return err },
		"an edit checked before its write": func() error { _, err := joinedApplyOps(service, artifactID, row, alice, &document); return err },
		"the rows of a document as read": func() error {
			_, err := service.tableSnapshotsOf(t.Context(), before, row, notInTransaction)
			return err
		},
		"the preview of an edit": func() error {
			_, _, _, err := service.PreviewEdit(t.Context(), artifactID, replace, document)
			return err
		},
		"the preview of a suggestion": func() error {
			_, _, _, err := service.PreviewSuggestion(t.Context(), artifactID, "One", "Three", nil)
			return err
		},
		"a start tree that nobody asked for": func() error {
			_, err := runBatch(newBatchTree(before.Clone()).answeredBy(service.codec), replace, nil, nil, notInTransaction)
			return err
		},
	} {
		if err := edit(); !errors.Is(err, doctext.ErrNoAnswer) {
			t.Errorf("%s ends in %v, want no answer", name, err)
		}
	}
	if after := liveTree(t, service, artifactID); !after.EqualWithBlockIDs(before) {
		t.Errorf("an edit without an answer wrote %s", textOfTree(after))
	}
}

func textOfTree(tree *pmdoc.Node) string {
	var text strings.Builder
	for _, block := range tree.Children {
		pmdoc.Walk(block, func(node *pmdoc.Node) bool {
			text.WriteString(node.Text)
			return true
		})
		text.WriteByte('\n')
	}
	return text.String()
}

func tokenOfTree(t *testing.T, tree *pmdoc.Node) string {
	t.Helper()
	token, err := nodeToken(tree)
	if err != nil {
		t.Fatal(err)
	}
	return token
}
