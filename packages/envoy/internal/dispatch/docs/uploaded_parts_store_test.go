//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/uploadtest"
)

type uploadRig struct {
	service   *Service
	database  *store.Store
	seeded    *pmdoc.Node
	comments  []string
	documents int
}

func newUploadRig(t *testing.T) *uploadRig {
	t.Helper()
	rig := &uploadRig{database: storetest.Open(t)}
	rig.service = newTestServiceOnTo(t, rig.database, nil)
	rig.service.settle = time.Hour
	return rig
}

func (r *uploadRig) stored(t *testing.T, markdown string, open bool) (artifactID string) {
	t.Helper()
	r.documents++
	artifactID = createIssueDocument(t, r.database, r.documents, markdown)
	seedServiceText(t, r.service, artifactID, markdown)
	r.seeded = liveTree(t, r.service, artifactID)
	r.comments = r.commented(t, artifactID)
	settleCurrentGeneration(t, r.service, artifactID)
	if !open {
		closeDocumentRoom(t, r.service, artifactID)
	}
	return artifactID
}

func (r *uploadRig) commented(t *testing.T, artifactID string) (comments []string) {
	t.Helper()
	var texts []string
	for _, block := range everyTextblock(r.seeded) {
		if pmdoc.MarkAllowedInTextblock(string(MarkComment), block.Node.Type) {
			texts = append(texts, pmdoc.QuotableText(block.Node))
		}
	}
	every := strings.Join(texts, "\n")
	for index, text := range texts {
		words := strings.Fields(text)
		quote := strings.Join(words[:min(len(words), 2)], " ")
		if quote != "" && strings.Count(every, quote) == 1 {
			comments = append(comments, insertAnchoredCommentWithID(t, r.service, artifactID, uploadCommentID(1000*r.documents+index), quote))
		}
	}
	return comments
}

func (r *uploadRig) upload(t *testing.T, stored, upload string, open bool, codec doctext.Codec) string {
	t.Helper()
	artifactID := r.stored(t, stored, open)
	names := &uploadedBlocks{pairs: []string{"state:1}", "state:0}"}}
	names.add(r.seeded)
	for index, comment := range r.comments {
		names.pairs = append(names.pairs, comment, fmt.Sprintf("comment-%d", index))
	}
	r.service.codec = codec
	precondition, err := replacementPrecondition(t.Context(), r.service, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	var answer Stored
	err = joinedWrite(r.service, func(ctx context.Context) (err error) {
		answer, err = r.service.ReplaceText(ctx, artifactID, upload, model.Actor{Kind: "user", ID: "alice"}, precondition)
		return err
	})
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
		`select coalesce(jsonb_agg(to_jsonb(v) - '{id,artifact_id,created_at,document_token,search}'::text[] || jsonb_build_object('doc_update_row', v.doc_update_row is not null) order by v.number), '[]')::text from artifact_versions v where artifact_id = $1`,
		`select coalesce(jsonb_agg(c.anchor - 'artifact_id' order by c.id), '[]')::text from comments c where c.anchor->>'artifact_id' = $1`,
		`select coalesce(jsonb_agg(to_jsonb(k) - '{artifact_id,text_sha256}'::text[]), '[]')::text from document_version_totals k where artifact_id = $1`,
		`select coalesce(jsonb_agg(to_jsonb(n) - '{artifact_id,due_at}'::text[]), '[]')::text from document_edit_notices n where artifact_id = $1`,
	} {
		var rows string
		if err := r.database.Pool.QueryRow(t.Context(), read, artifactID).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&out, rows)
	}
	return strings.NewReplacer(names.pairs...).Replace(out.String())
}

type uploadedBlocks struct {
	pairs []string
}

func (n *uploadedBlocks) add(tree *pmdoc.Node) {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); len(id) > len("callout") && !slices.Contains(n.pairs, id) {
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

func (r *uploadRig) compare(t *testing.T, stored, upload string, open bool) {
	t.Helper()
	want := strings.Split(r.upload(t, stored, upload, open, doctext.Go()), "\n")
	got := strings.Split(r.upload(t, stored, upload, open, editorsCode()), "\n")
	for index := range min(len(got), len(want)) {
		if got[index] != want[index] {
			t.Fatalf("the upload of %q over %q leaves\n%s\nand with the Go copy\n%s", upload, stored, got[index], want[index])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("the upload of %q over %q leaves %d lines, and %d with the Go copy", upload, stored, len(got), len(want))
	}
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

func TestAnUploadLeavesTheSameWithTheEditorsCode(t *testing.T) {
	t.Parallel()
	uploads := uploadtest.Uploads(t)
	const groups = 8
	for group := range groups {
		open, kept := group%2 == 0, ""
		if group%4 < 2 {
			kept = "\n\n" + uploadDocument("kept", "last")
		}
		t.Run(fmt.Sprintf("open %t, %d", open, group), func(t *testing.T) {
			t.Parallel()
			rig := newUploadRig(t)
			for index := group; index < len(uploads); index += groups {
				upload := uploads[index]
				if stored, err := pmdoc.Parse(upload.Stored); err != nil || pmdoc.AskWrittenContentError(stored) != nil {
					continue
				}
				t.Run(upload.Name, func(t *testing.T) { rig.compare(t, upload.Stored+kept, upload.Uploaded+kept, open) })
			}
		})
	}
}
