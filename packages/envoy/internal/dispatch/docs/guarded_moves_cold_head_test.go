package docs

import (
	"math/rand/v2"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The merge commit's landing: one transaction stores the landing's row and rewrites every guarded
// row it restates (landedGuardRewrites), so nothing is left to move after it.
func coldLandingUpdate(update []byte, ranges []guardedRange) BrowserUpdate {
	return BrowserUpdate{Update: update, ContentChanged: true, landed: ranges}
}

func coldMoves(*testing.T, *store.Store, *store.Store, *PgVersioned, string, int64, []guardedRange) []chargedTransaction {
	return nil
}

type guardedRun struct {
	base, predecessor, landing []byte
	frames                     [][]byte
}

const guardedRunClient crdt.ClientID = 72

func makeGuardedRun(t *testing.T, frames int) guardedRun {
	t.Helper()
	return makeGuardedRunOf(t, frames, 1)
}

func makeGuardedRunOf(t *testing.T, frames, size int) guardedRun {
	t.Helper()
	base := newDocumentCopy(crdt.WithClientID(70))
	testcleanup.Add(t, base.Destroy)
	base.Transact(typeParagraph(base, "Earlier."))
	p := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(base, nil), 71)
	fragment := p.GetXmlFragment(fragmentName)
	requirement := crdt.NewYXmlElement("requirement")
	paragraph := crdt.NewYXmlElement("paragraph")
	run := crdt.NewYXmlText()
	predecessor := docspeer.Transact(p, func(tx *crdt.Transaction) {
		fragment.InsertElement(tx, fragment.Len(), requirement)
		requirement.SetAttribute(tx, pmdoc.BlockIDAttr, "guarded-requirement")
		requirement.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "before", nil)
	})
	u := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(p, nil), guardedRunClient)
	text := firstPageText(t, elementOfType(t, u.GetXmlFragment(fragmentName), "requirement"))
	f := guardedRun{base: crdt.EncodeStateAsUpdateV1(base, nil), predecessor: predecessor}
	letters := rand.New(rand.NewPCG(70, 72))
	for range frames {
		typed := make([]byte, size)
		for index := range typed {
			typed[index] = byte('a' + letters.IntN(26))
		}
		f.frames = append(f.frames, docspeer.Transact(u, func(tx *crdt.Transaction) {
			text.Insert(tx, text.Len(), string(typed), nil)
		}))
	}
	landing, err := mergeUpdates(f.frames)
	if err != nil {
		t.Fatal(err)
	}
	f.landing = landing
	return f
}
