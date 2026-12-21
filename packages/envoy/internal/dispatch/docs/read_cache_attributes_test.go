package docs

import (
	"strings"
	"testing"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestDocumentReadCacheCountsRetainedBlockAttributes(t *testing.T) {
	t.Parallel()
	spare := make([]model.BlockAttributeValue, 1, 128)
	spare[0] = model.BlockAttributeValue{Name: "run", Value: "echo ok", Kind: "string"}
	encoded := []model.BlockAttributeValue{{Name: "run", Value: strings.Repeat("x", 8192), Kind: "string"}}
	for _, tc := range []struct {
		name       string
		attributes []model.BlockAttributeValue
		heldBytes  int64
	}{
		{
			name:       "spare attribute capacity",
			attributes: spare,
			heldBytes:  int64(cap(spare)) * int64(unsafe.Sizeof(model.BlockAttributeValue{})),
		},
		{
			name:       "encoded attribute value",
			attributes: encoded,
			heldBytes:  int64(len(encoded[0].Value)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := &documentRead{
				artifactID: "large",
				blocks:     []model.ArtifactBlock{{Attributes: tc.attributes}},
			}
			read.weight = read.measure()
			// The attributes alone fill the entry's eighth of the budget. The entry's
			// other retained storage therefore makes it too heavy to cache.
			cache := newDocumentReads(8 * tc.heldBytes)
			cache.put(read)
			if cache.get(read.artifactID, read.stamp) != nil {
				t.Fatalf("cached an entry whose attributes alone hold its %d-byte share", tc.heldBytes)
			}

			small := &documentRead{artifactID: "small"}
			small.weight = small.measure()
			cache.put(small)
			if cache.get(small.artifactID, small.stamp) != small {
				t.Fatal("the same budget refused a small document read")
			}
		})
	}
}

func TestRenderedReadFindsNestedOwnerTasks(t *testing.T) {
	// Not parallel: the staged document schema belongs to the process.
	defer pmdoc.CreateStagedForTest()()

	const ownerTask = ":::plan_task{#owner run=\"none\"}\nInspect it privately.\n:::\n"
	for _, test := range []struct {
		name, markdown string
		wantOwnerTasks bool
	}{
		{"non-plan", "# A specification\n\n```\n" + ownerTask + "```\n", false},
		{"ordinary plan task", ":::plan_task{#normal}\nPlan a task.\n:::\n", false},
		{"nested owner task", "::::callout{#wrapper kind=\"note\" title=\"\"}\nPlan context.\n\n" + ownerTask + "::::\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			history := newProofHistory(t, 1)
			state := history.write(test.markdown)
			check := func(t *testing.T, read *documentRead, tree *pmdoc.Node) {
				t.Helper()
				if read == nil || read.ownerTasks != test.wantOwnerTasks || read.token == "" {
					t.Fatal("expected an ordinary cache entry with an edit token and the correct owner-task flag")
				}
				_, projected, cut := liveDaemonPlanView(read, tree)
				if cut != test.wantOwnerTasks {
					t.Fatalf("daemon cut = %t, want %t", cut, test.wantOwnerTasks)
				}
				if cut {
					text, err := documentMarkdown(projected)
					if err != nil || strings.Contains(text, "Inspect it privately.") || !strings.Contains(text, "Plan context.") {
						t.Fatalf("daemon projection = %q, %v; want the surrounding text without the owner task", text, err)
					}
				}
			}
			t.Run("cold", func(t *testing.T) {
				check(t, buildTestDocumentRead(t, state), nil)
			})
			t.Run("resident", func(t *testing.T) {
				tree, err := treeOf(history.doc)
				if err != nil {
					t.Fatal(err)
				}
				rendered, err := layoutRenderingOf(tree)
				if err != nil {
					t.Fatal(err)
				}
				room := roomRendering{
					fragment: history.doc.GetXmlFragment(fragmentName),
					paths:    &renderPathCounts{},
					resident: residentRendering{rendering: rendered},
				}
				read, snapshot, err := room.residentRead(t.Context(), history.doc, readRenderedWithOwnerTasks)
				if err != nil {
					t.Fatal(err)
				}
				check(t, read, snapshot)
			})
		})
	}
}
