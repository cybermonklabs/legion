package pmdoc

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const issueTask = ":::plan_task{#child steps=\"implementer\" issue=\"dispatch://ACME-2\"}\nBuild the parser.\n:::\n"

func TestAnIssueAttributeNamesExactlyOneIssue(t *testing.T) {
	t.Parallel()
	attribute := BlockAttributeSchema{Kind: BlockAttributeIssue}
	if err := validateAttributeSchema("plan_task", "issue", attribute); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"dispatch://ACME-2", "dispatch://A1-123", "dispatch://ABCDEFGHIJ-9"} {
		if err := validateAttributeValue("plan_task", "issue", attribute, value); err != nil {
			t.Errorf("canonical issue %q: %v", value, err)
		}
		markdown := ":::plan_task{#child issue=\"" + value + "\"}\nBuild.\n:::\n"
		parsed, err := Parse(markdown)
		if err != nil {
			t.Errorf("parse %q: %v", value, err)
		} else if got := parsed.Children[0].Attrs.Block["issue"]; got != value {
			t.Errorf("parse %q = %#v", value, got)
		}
	}
	for _, value := range []any{
		true, 2, []string{"dispatch://ACME-2"}, nil, "", "ACME-2", "dispatch://acme-2",
		"dispatch://ACME-02", "dispatch://ACME-0", "dispatch://A-1", "dispatch://ACME",
		"dispatch://ACME-2/", "dispatch://ACME-2/spec", "dispatch://ACME-2/spec#b-build",
		"dispatch://ACME-2/ask/a1", "dispatch://ACME-2/plan", "dispatch://ACME-2/steps",
		"dispatch://ACME-2/verification", "dispatch://ACME-2/conversation", "dispatch://ACME-2/log",
		"dispatch://ACME-2@v1", "dispatch://ACME-2?tab=plan", "dispatch://ACME-2#b-build",
		"dispatch://ACME-2.", " dispatch://ACME-2", "dispatch://ACME-2 ", "see dispatch://ACME-2",
		"dispatch://ACME-2 dispatch://ACME-3", "https://dispatch.example/issues/ACME-2",
	} {
		if err := validateAttributeValue("plan_task", "issue", attribute, value); err == nil {
			t.Errorf("accepted issue value %#v", value)
		}
		if value, ok := value.(string); ok {
			markdown := ":::plan_task{#child issue=\"" + value + "\"}\nBuild.\n:::\n"
			if _, err := Parse(markdown); err == nil {
				t.Errorf("read invalid issue %q", value)
			}
		}
	}
}

// Each row observes a different scalar path. In particular, losing the encoder arm must not
// erase the other attributes of a block, and an issue is not a same-issue block pointer.
func TestEveryIssueAttributeReaderPreservesItsReference(t *testing.T) {
	t.Parallel()
	doc, err := Parse(issueTask)
	if err != nil {
		t.Fatal(err)
	}
	node := doc.Children[0]
	want := []model.BlockAttributeValue{
		{Name: "steps", Kind: "string", Value: "implementer"},
		{Name: "issue", Kind: "issue", Value: "dispatch://ACME-2"},
	}
	for name, read := range map[string]func(*testing.T) []model.BlockAttributeValue{
		"tree attributes": func(t *testing.T) []model.BlockAttributeValue { return TypedBlockAttributes(node) },
		"typed encoder": func(t *testing.T) []model.BlockAttributeValue {
			typ, _ := typedBlock("plan_task")
			values, err := typedAttributeValues(node, typ)
			if err != nil {
				t.Fatal(err)
			}
			return values
		},
		"stored version source": func(t *testing.T) []model.BlockAttributeValue {
			blocks, err := VersionSource(issueTask)
			if err != nil {
				t.Fatal(err)
			}
			return blocks[0].Typed.Attributes
		},
		"JSON roundtrip": func(t *testing.T) []model.BlockAttributeValue {
			raw, err := doc.JSON()
			if err != nil {
				t.Fatal(err)
			}
			again, err := FromJSON(raw)
			if err != nil {
				t.Fatal(err)
			}
			return TypedBlockAttributes(again.Children[0])
		},
		"Yjs roundtrip": func(t *testing.T) []model.BlockAttributeValue {
			ydoc := crdt.New()
			fragment := ydoc.GetXmlFragment("prosemirror")
			// The saved document holds the staged reference already, as a rebuild's seed does.
			if err := ydoc.TransactE(func(txn *crdt.Transaction) error {
				return UpdateHolding(txn, fragment, doc, doc)
			}); err != nil {
				t.Fatal(err)
			}
			reloaded := crdt.New()
			if err := crdt.ApplyUpdateV1(reloaded, crdt.EncodeStateAsUpdateV1(ydoc, nil), nil); err != nil {
				t.Fatal(err)
			}
			again, err := Read(reloaded.GetXmlFragment("prosemirror"))
			if err != nil {
				t.Fatal(err)
			}
			return TypedBlockAttributes(again.Children[0])
		},
		"markdown roundtrip": func(t *testing.T) []model.BlockAttributeValue {
			markdown, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			again, err := Parse(markdown)
			if err != nil {
				t.Fatal(err)
			}
			return TypedBlockAttributes(again.Children[0])
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := read(t); !reflect.DeepEqual(got, want) {
				t.Fatalf("attributes = %+v, want %+v", got, want)
			}
		})
	}
	plain, err := Parse(":::plan_task{#plain}\nBuild.\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, present := plain.Children[0].Attrs.Block["issue"]; present {
		t.Fatal("unset issue acquired a default")
	}
	if _, err := ParseForWrite(issueTask, doc); err != nil {
		t.Fatalf("edit an already-held child issue: %v", err)
	}
}

// plan_task's issue is read from version 17, N, and created only from the version after this
// build's: this build is not its writer, and a raise of the version by a change that is not an
// element's writer sets that element's creatable_since to the new version plus one.
func TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion(t *testing.T) {
	creates := SchemaVersion() + 1
	requireReadFromAndWrittenFrom(t, Element{Kind: AttributeElement, Block: "plan_task", Name: "issue"}, 17, creates,
		issueTask, strings.ReplaceAll(issueTask, "#child", "#another"))
	restore, err := UseManifestForTest(manifestAsOf(t, creates))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if _, err := ParseForWrite(issueTask, nil); err != nil {
		t.Fatalf("version %d creates issue: %v", creates, err)
	}
}

func TestTheIssueAttributeIsUnknownToABuildOneVersionBack(t *testing.T) {
	restore, err := UseManifestForTest(manifestAsOf(t, 16))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	if _, err := VersionSource(issueTask); !errors.Is(err, ErrUnknownElement) {
		t.Fatalf("old version reader = %v", err)
	}
}
