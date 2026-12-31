//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// If this test fails because it is brittle, delete it.
func TestEveryOutsideSchemaTreeIsJudgedAsAPageUpdate(t *testing.T) {
	t.Parallel()
	verdicts := map[string]struct {
		refuse bool
		why    string
	}{
		"a tree the reader refuses":             {false, "an empty callout breaks only a count rule"},
		"a tree only the renderer refuses":      {false, "a missing blockId is no inserted undeclared attribute"},
		"a paragraph whose text holds an embed": {true, "a non-string embed belongs to no alphabet"},
		"a mark nested past the bound":          {true, "mark payload nesting exceeds the read bound"},
		"a mark on a code block's text":         {true, "strong is not a record mark"},
		"a mark whose value is not an object":   {true, "mark payload is not an object"},
	}
	for _, corruption := range OutsideSchemaCorruptionsForTest {
		t.Run(corruption.Name, func(t *testing.T) {
			verdict, ok := verdicts[corruption.Name]
			if !ok || verdict.why == "" {
				t.Fatal("corruption has no membership verdict and reason")
			}
			db := storetest.Open(t)
			artifact := createDocument(t, db, "Earlier.")
			p := NewPgVersioned(db)
			seed := newDocumentCopy()
			testcleanup.Add(t, seed.Destroy)
			seed.Transact(typeParagraph(seed, "Earlier."))
			appendUpdates(t, p, artifact, crdt.EncodeStateAsUpdateV1(seed, nil))
			before := storedRows(t, db, artifact)
			if e := corruption.Corrupt(context.Background(), db, artifact); e != nil {
				t.Fatal(e)
			}
			after := storedRows(t, db, artifact)
			if len(after) != len(before)+1 {
				t.Fatal("corruption did not write one fixture row")
			}
			live := copyPageDocument(t, before[0].update, 814)
			fragment := live.GetXmlFragment(fragmentName)
			live.SetApplyCheck(insertedMembershipCheck(fragment, nil, nil))
			e := crdt.ApplyUpdateV1(live, after[len(after)-1].update, "page")
			if errors.Is(e, crdt.ErrApplyCheck) != verdict.refuse {
				t.Fatalf("%s: apply=%v, want refusal=%t", verdict.why, e, verdict.refuse)
			}
		})
	}
	if len(verdicts) != len(OutsideSchemaCorruptionsForTest) {
		t.Fatal("verdict inventory contains a removed corruption")
	}
}
