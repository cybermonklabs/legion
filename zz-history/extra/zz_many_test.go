package pmdoc

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
)

func TestZZManyRewrites(t *testing.T) {
	var forms [][]Mark
	for _, form := range []string{"a", "**a**", "_a_", "`a`", "[a](https://e.test/a)", "[a](https://e.test/b)", "**_a_**"} {
		forms = append(forms, parseTrialText(t, form).Children[0].Children[0].Marks)
	}
	random := rand.New(rand.NewPCG(1, 500))
	state := crdt.EncodeStateAsUpdateV1(updateTrialTree(t, nil, 7, parseTrialText(t, "aa **old** zz")), nil)
	best := time.Duration(0)
	for step := 1; step <= 2000; step++ {
		want := rewrittenPlace(t, random, "aa **old** zz", forms, 'b'+rune(2*(step%2)))
		doc := trialDocument(t, state, crdt.ClientID(2000+step))
		begin := time.Now()
		if err := doc.TransactE(func(txn *crdt.Transaction) error {
			return Update(txn, txn.GetXmlFragment("prosemirror"), want)
		}); err != nil {
			t.Fatal(err)
		}
		took := time.Since(begin)
		stored := trialDocument(t, crdt.EncodeStateAsUpdateV1(doc, nil), 8)
		crdt.RunGC(stored)
		state = crdt.EncodeStateAsUpdateV1(stored, nil)
		if best == 0 || took < best {
			best = took
		}
		if step == 200 || step == 1000 || step == 2000 {
			t.Logf("after %d rewrites: state %d bytes, best of ten writes %s", step, len(state), best)
		}
		if step%10 == 0 {
			best = 0
		}
	}
}
