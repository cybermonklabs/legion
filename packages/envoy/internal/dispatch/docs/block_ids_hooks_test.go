//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // it sets pmdoc's block ID generator, which every parse in the process draws from (pmdoc.SetBlockIDGenerator).
func TestApplyOperationRetypesAParagraphInPlace(t *testing.T) {
	pmdoc.SetBlockIDGenerator(func() string { return "generated-body" })
	testcleanup.Add(t, func() { pmdoc.SetBlockIDGenerator(nil) })
	tree, err := pmdoc.Parse("Which transport should we expose?\n")
	if err != nil {
		t.Fatalf("parse source paragraph: %v", err)
	}
	blockID := tree.Children[0].ID()

	retyped, err := applyAlone(tree, model.EditOp{
		Op:         "retype",
		Block:      blockID,
		Type:       "ask",
		Attributes: map[string]json.RawMessage{"multiple": json.RawMessage(`true`), "urgency": json.RawMessage(`"high"`)},
	})
	if err != nil {
		t.Fatalf("retype paragraph: %v", err)
	}
	got, err := pmdoc.Render(retyped)
	if err != nil {
		t.Fatalf("render retyped paragraph: %v", err)
	}
	want := ":::ask{#" + blockID + " urgency=\"high\" multiple=\"true\"}\nWhich transport should we expose?\n:::\n"
	if got != want {
		t.Fatalf("retyped markdown = %q, want %q", got, want)
	}
}

//nolint:paralleltest // it sets pmdoc's block ID generator, which every parse in the process draws from (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestWritesBesideALiveRepeatedBlockIDAreTaken(t *testing.T) {
	const seed = ":::callout{#note}\nOriginal.\n:::\n\n:::callout{kind=\"warning\"}\nCopy.\n:::\n\nThe quick brown fox\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	accept := func(quote, replacement string) func(*testing.T, *Service, string) error {
		return func(t *testing.T, service *Service, artifactID string) error {
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
				Kind: MarkSuggestion, ID: "rep", By: model.Actor{Kind: "session", ID: "s1"},
			}, quote, nil); err != nil {
				return err
			}
			return joinedAcceptSuggestion(service, artifactID, "rep", replacement, alice)
		}
	}
	upload, uploaded := ownTextUpload("{#note ")
	for _, test := range []struct {
		name string
		act  func(*testing.T, *Service, string) error
		want func(before string) string
	}{
		{name: "an inline accept", act: accept("brown", "red"),
			want: func(before string) string { return strings.Replace(before, "quick brown", "quick red", 1) }},
		{name: "an accept writing a typed block with an id of its own",
			act: accept("The quick brown fox", ":::callout{#fresh}\nA note.\n:::\n"),
			want: func(before string) string {
				return strings.Replace(before, "The quick brown fox\n", ":::callout{#fresh kind=\"note\" title=\"\"}\nA note.\n:::\n", 1)
			}},
		{name: "the reject of a browser insert", act: func(t *testing.T, service *Service, artifactID string) error {
			browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", "quick ", testInsertMarkAttrs("ins", "user:bob"))
			return joinedRejectSuggestion(service, artifactID, "ins", alice)
		}, want: func(before string) string { return strings.Replace(before, "quick brown", "brown", 1) }},
		{name: "an upload of the document's own text", act: upload, want: uploaded},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, seed)
			repeatLiveBlockID(t, service, artifactID)
			before, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(before, "{#note ") != 2 {
				t.Fatalf("the live document does not repeat the id: %q", before)
			}
			if err := test.act(t, service, artifactID); err != nil {
				t.Fatalf("%s beside a live repeated id: %v", test.name, err)
			}
			waitForDocumentText(t, service, artifactID, test.want(before))
		})
	}
}

//nolint:paralleltest // it sets pmdoc's block ID generator, which every parse in the process draws from (pmdoc.SetBlockIDGenerator in installCounterIDs), and it installs the process-wide manifest of the build before the raise.
func TestAnUploadBesideASizedTasksCopyGivesTheCopyAnIDOfItsOwn(t *testing.T) {
	useTheBuildBeforeTheRaise(t)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, sizedTasks)
	repeatSizedTask(t, service, artifactID, new(float64(90)), 90)
	before, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(before, `{#a size="90m"}`) != 2 {
		t.Fatalf("the live document's two tasks do not each open {#a size=\"90m\"}: %q", before)
	}
	upload, uploaded := ownTextUpload("{#a ")
	if err := upload(t, service, artifactID); err != nil {
		t.Fatalf("the upload of the plan's own text beside the copy = %v, want it taken", err)
	}
	waitForDocumentText(t, service, artifactID, uploaded(before))
}

func repeatLiveBlockID(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := treeOf(doc)
		if err != nil {
			t.Errorf("read live tree: %v", err)
			return
		}
		tree.Children[1].Attrs.BlockID = tree.Children[0].Attrs.BlockID
		transact(func(txn *crdt.Transaction) {
			if err := pmdoc.Update(txn, fragment, tree); err != nil {
				t.Errorf("repeat a live block id: %v", err)
			}
		})
	})
	if err != nil {
		t.Fatalf("apply the repeated id: %v", err)
	}
}

func ownTextUpload(opening string) (act func(*testing.T, *Service, string) error, want func(before string) string) {
	act = func(t *testing.T, service *Service, artifactID string) error {
		current, err := service.Text(context.Background(), artifactID)
		if err != nil {
			return err
		}
		installCounterIDs(t, "minted")
		_, err = joinedReplaceText(service, artifactID, current+"\nAn added line.\n", model.Actor{Kind: "user", ID: "alice"})
		return err
	}
	want = func(before string) string {
		copied := strings.LastIndex(before, opening)
		return before[:copied] + "{#minted-1 " + before[copied+len(opening):] + "\nAn added line.\n"
	}
	return act, want
}

func installCounterIDs(t *testing.T, prefix string) {
	t.Helper()
	n := 0
	pmdoc.SetBlockIDGenerator(func() string {
		n++
		return fmt.Sprintf("%s-%d", prefix, n)
	})
	testcleanup.Add(t, func() { pmdoc.SetBlockIDGenerator(nil) })
}
