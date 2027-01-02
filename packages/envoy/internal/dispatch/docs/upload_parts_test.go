//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

type uploadRig struct {
	service   *Service
	database  *store.Store
	whole     bool
	decided   bool
	seeded    *pmdoc.Node
	documents int
}

func newUploadRig(t *testing.T) *uploadRig {
	t.Helper()
	rig := &uploadRig{database: storetest.Open(t)}
	rig.service = newTestServiceOnTo(t, rig.database, nil)
	rig.service.settle = time.Hour
	rig.service.readsUploadWhole = func() bool { return rig.whole }
	rig.service.afterUploadParts = func(decided bool) { rig.decided = decided }
	return rig
}

func (r *uploadRig) stored(t *testing.T, markdown string, open bool) (artifactID string) {
	t.Helper()
	r.documents++
	artifactID = createIssueDocument(t, r.database, r.documents, markdown)
	seedServiceText(t, r.service, artifactID, markdown)
	r.seeded = liveTree(t, r.service, artifactID)
	settleCurrentGeneration(t, r.service, artifactID)
	if !open {
		closeDocumentRoom(t, r.service, artifactID)
	}
	return artifactID
}

func (r *uploadRig) upload(t *testing.T, stored, upload string, open, whole bool) (left string, byParts bool) {
	t.Helper()
	artifactID := r.stored(t, stored, open)
	names := &uploadedBlocks{}
	names.add(r.seeded)
	r.whole, r.decided = whole, false
	precondition, err := replacementPrecondition(t.Context(), r.service, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	var answer Stored
	err = joinedWrite(r.service, func(ctx context.Context) (err error) {
		answer, err = r.service.ReplaceText(ctx, artifactID, upload, model.Actor{Kind: "user", ID: "alice"}, precondition)
		return err
	})
	byParts = r.decided
	var out strings.Builder
	fmt.Fprintf(&out, "refusal: %v\nanswer:\n%s", err, answer.Markdown)
	if answer.Tree != nil {
		names.add(answer.Tree)
		writeTree(&out, answer.Tree, "answered ")
	}
	live := liveTree(t, r.service, artifactID)
	names.add(live)
	settleCurrentGeneration(t, r.service, artifactID)
	writeTree(&out, live, "stored ")
	for _, read := range []string{
		`select jsonb_pretty(coalesce(jsonb_agg(to_jsonb(v) - '{id,artifact_id,created_at}'::text[] || jsonb_build_object('doc_update_row', v.doc_update_row is null, 'document_token', v.document_token is null) order by v.number), '[]')) from artifact_versions v where artifact_id = $1`,
		`select jsonb_pretty(coalesce(jsonb_agg(to_jsonb(k) - '{artifact_id,text_sha256}'::text[]), '[]')) from document_version_totals k where artifact_id = $1`,
		`select jsonb_pretty(coalesce(jsonb_agg(to_jsonb(n) - '{artifact_id,due_at}'::text[]), '[]')) from document_edit_notices n where artifact_id = $1`,
	} {
		var rows string
		if err := r.database.Pool.QueryRow(t.Context(), read, artifactID).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&out, rows)
	}
	return strings.NewReplacer(names.pairs...).Replace(out.String()), byParts
}

type uploadedBlocks struct {
	pairs []string
}

func (n *uploadedBlocks) add(tree *pmdoc.Node) {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" && !slices.Contains(n.pairs, id) {
			n.pairs = append(n.pairs, id, fmt.Sprintf("block-%d", len(n.pairs)/2))
		}
		return true
	})
}

func writeTree(out *strings.Builder, node *pmdoc.Node, indent string) {
	fmt.Fprintf(out, "%s%s %+v %q %+v\n", indent, node.Type, node.Attrs, node.Text, node.Marks)
	for _, child := range node.Children {
		writeTree(out, child, indent+"  ")
	}
}

func (r *uploadRig) compare(t *testing.T, stored, upload string, open bool) (byParts bool) {
	t.Helper()
	want, _ := r.upload(t, stored, upload, open, true)
	got, byParts := r.upload(t, stored, upload, open, false)
	if got != want {
		t.Errorf("the upload %q over %q leaves other lines by its parts:\n%s", upload, stored, otherLines(got, want))
	}
	return byParts
}

func otherLines(got, want string) string {
	was, now := strings.Split(want, "\n"), strings.Split(got, "\n")
	var out strings.Builder
	for index, shown := 0, 0; index < max(len(was), len(now)) && shown < 6; index++ {
		whole, parts := "", ""
		if index < len(was) {
			whole = was[index]
		}
		if index < len(now) {
			parts = now[index]
		}
		if whole != parts {
			fmt.Fprintf(&out, "line %d, by parts %q, read whole %q\n", index, parts, whole)
			shown++
		}
	}
	return out.String()
}

const uploadSection = `## The %[1]s section

A paragraph of the %[1]s section with **words**, ` + "`code`" + ` and [a link](https://example.com/%[1]s).

- an item of %[1]s
- another item
  - a nested item

1. a first step
2. a second step

> A quotation of %[1]s.

` + "```go\nfunc %[1]s() {}\n```" + `

| Name | Value |
| --- | :-: |
| %[1]s | 1 |
| other | 2 |

:::callout{#callout-%[1]s kind="note" title="Note"}
A callout of %[1]s.
:::

A last paragraph of %[1]s.
`

func uploadDocument(sections ...string) string {
	written := make([]string, len(sections))
	for index, section := range sections {
		written[index] = fmt.Sprintf(uploadSection, section)
	}
	return strings.Join(written, "\n")
}

func TestAnUploadReadByPartsLeavesWhatOneReadWholeLeaves(t *testing.T) {
	t.Parallel()
	document := uploadDocument("first", "second", "third", "fourth")
	replaced := func(pairs ...string) string { return strings.NewReplacer(pairs...).Replace(document) }
	rig := newUploadRig(t)
	for _, test := range []struct {
		name, upload string
		byParts      bool
	}{
		{name: "the same text", upload: document, byParts: true},
		{name: "a word of a paragraph", upload: replaced("last paragraph of second", "final paragraph of second"), byParts: true},
		{name: "the first and the last block", upload: replaced("The first section", "The opening", "last paragraph of fourth", "end"), byParts: true},
		{name: "a new section", upload: uploadDocument("first", "second", "new", "third", "fourth"), byParts: true},
		{name: "a section less", upload: uploadDocument("first", "third", "fourth"), byParts: true},
		{name: "a typed block without an id", upload: replaced("{#callout-second kind", "{kind"), byParts: true},
		{name: "an item beside a list", upload: replaced("  - a nested item\n\n1. a first step\n2. a second step\n\n> A quotation of second", "  - a nested item\n\n- one more\n\n1. a first step\n2. a second step\n\n> A quotation of second"), byParts: true},
		{name: "a row of a table", upload: replaced("| second | 1 |", "| second | one |"), byParts: true},
		{name: "a word in a typed block", upload: replaced("A callout of second.", "Another callout of second.\n\nWith one more paragraph."), byParts: true},
		{name: "a list in the place of a table", upload: replaced("| Name | Value |\n| --- | :-: |\n| second | 1 |\n| other | 2 |", "- second\n- other"), byParts: true},
		{name: "a call and its definition", upload: replaced("last paragraph of second.", "last paragraph[^new] of second.\n\n[^new]: The definition.")},
		{name: "an id of two blocks", upload: replaced("#callout-second", "#callout-third")},
		{name: "a typed block of no known type", upload: replaced(":::callout{#callout-second", ":::unknown{#callout-second")},
		{name: "a fence that stays open", upload: replaced("func second() {}\n```", "func second() {}")},
		{name: "a definition of a link", upload: replaced("last paragraph of second.", "last [paragraph] of second.\n\n[paragraph]: https://example.com/p")},
		{name: "a leading byte order mark", upload: "\ufeff" + document},
		{name: "another document", upload: uploadDocument("fifth", "sixth", "seventh")},
		{name: "an empty text", upload: ""},
	} {
		for _, open := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, open %t", test.name, open), func(t *testing.T) {
				if byParts := rig.compare(t, document, test.upload, open); byParts != test.byParts {
					t.Errorf("the upload was read by its parts: %t, want %t", byParts, test.byParts)
				}
			})
		}
	}
}

func TestUploadsThatReachFurtherLeaveWhatOnesReadWholeLeave(t *testing.T) {
	t.Parallel()
	rig := newUploadRig(t)
	kept := "\n\n" + uploadDocument("kept", "last")
	for index, upload := range uploadtest.Uploads(t) {
		t.Run(upload.Name, func(t *testing.T) {
			rig.compare(t, upload.Stored, upload.Uploaded, index%2 == 0)
			rig.compare(t, upload.Stored+kept, upload.Uploaded+kept, index%2 == 1)
		})
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnUploadOfOneWordReadsNoWholeText(t *testing.T) {
	document := uploadDocument("first", "second", "third", "fourth")
	rig := newUploadRig(t)
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("open %t", open), func(t *testing.T) {
			artifactID := rig.stored(t, document, open)
			precondition, err := replacementPrecondition(t.Context(), rig.service, artifactID)
			if err != nil {
				t.Fatal(err)
			}
			read := countWholeReads(t)
			if err := joinedWrite(rig.service, func(ctx context.Context) error {
				_, err := rig.service.ReplaceText(ctx, artifactID, strings.Replace(document, "last paragraph of second", "final paragraph of second", 1), closedDocumentWriter, precondition)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if len(*read) != 0 {
				t.Errorf("the upload read whole texts of %v bytes, want none", *read)
			}
		})
	}
}

func TestAStoredReadingIsNotOneOfWhatAPageTypedSince(t *testing.T) {
	t.Parallel()
	document := newClosedDocument(t, "A word.\n")
	for _, test := range []struct {
		name    string
		flushed *RoomFlush
		held    bool
	}{
		{"nothing typed", nil, true},
		{"a page's change", &RoomFlush{classes: []*queuedClass{{documentUpdateClass: documentUpdateClass{update: []byte{0, 0}}}}}, false},
	} {
		if err := joinedWrite(document.service, func(ctx context.Context) error {
			write := &liveWrite{artifactID: document.id, clientID: crdt.NewClientID(), flushed: test.flushed}
			cold, err := document.service.coldDocument(ctx, write, nil)
			if err == nil && (len(cold.loaded.reading.TextSHA256) > 0) != test.held {
				t.Errorf("%s: the document has a stored reading: %t, want %t", test.name, !test.held, test.held)
			}
			return err
		}); err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
	}
}

var drawnUploadLines = []string{
	"", "- an item", "1. a step", "* another item", "  two spaces", "    four spaces", "> a quote", "```", ":::", ":::callout{#drawn kind=\"note\" title=\"Note\"}",
	"---", "===", "# A heading", "| a | b |", "| --- | --- |", "[^drawn]: A definition.", "A call[^drawn].", "<div>", "A sentence with `code`.",
}

func TestDrawnUploadsReadByPartsLeaveWhatOnesReadWholeLeave(t *testing.T) {
	t.Parallel()
	rig, random := newUploadRig(t), rand.New(rand.NewPCG(7430, 43))
	document := uploadDocument("first", "second", "third", "fourth")
	byParts := 0
	const uploads = 120
	for range uploads {
		lines := strings.Split(document, "\n")
		for range 1 + random.IntN(3) {
			at, line := random.IntN(len(lines)), drawnUploadLines[random.IntN(len(drawnUploadLines))]
			switch random.IntN(5) {
			case 0:
				lines = slices.Insert(lines, at, line)
			case 1:
				lines = slices.Insert(lines, at, "", line, "")
			case 2:
				lines = slices.Delete(lines, at, min(len(lines), at+1+random.IntN(3)))
			case 3:
				lines[at] += " changed"
			case 4:
				lines = slices.Insert(lines, random.IntN(len(lines)), lines[at])
			}
		}
		if rig.compare(t, document, strings.Join(lines, "\n"), random.IntN(2) == 0) {
			byParts++
		}
	}
	if 3*byParts < uploads {
		t.Errorf("%d of %d uploads were read by their parts, want a third", byParts, uploads)
	}
}
