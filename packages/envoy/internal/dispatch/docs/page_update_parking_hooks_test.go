//go:build testhooks

package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnOutsideSchemaDocumentLoadsAndItsInvalidBlockCanBeDeleted(t *testing.T) {
	t.Parallel()
	checkLegacyPageRepair(t, "delete")
}

func TestAnOutsideSchemaDocumentsInvalidBlockCanBeRepaired(t *testing.T) {
	t.Parallel()
	checkLegacyPageRepair(t, "repair")
}

func TestAnEditBesideLegacyInvalidContentApplies(t *testing.T) {
	t.Parallel()
	checkLegacyPageRepair(t, "beside")
}

func checkLegacyPageRepair(t *testing.T, mode string) {
	t.Helper()
	s, room, page, _, logs := pageCheckRoom(t, "Earlier.\n")
	if e := s.InjectSchemaInvalidForTest(context.Background(), room); e != nil {
		t.Fatal(e)
	}
	before := page.step2s
	page.sendSync(ygsync.EncodeSyncStep1(page.doc))
	page.readUntil("legacy write", func() bool { return page.step2s > before })
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil), 828)
	f := writer.GetXmlFragment(fragmentName)
	bad := elementOfType(t, f, "callout")
	u := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		switch mode {
		case "delete":
			f.Delete(tx, 0, 1)
		case "repair":
			bad.SetAttribute(tx, pmdoc.BlockIDAttr, "repaired-callout")
			p := crdt.NewYXmlElement("paragraph")
			bad.InsertElement(tx, 0, p)
			text := crdt.NewYXmlText()
			p.InsertText(tx, 0, text)
			text.Insert(tx, 0, "repaired", nil)
		case "beside":
			text := crafted.FirstText(f)
			text.Insert(tx, 0, "beside ", nil)
		}
	})
	statuses := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(u))
	page.readUntil("legacy edit's answer", func() bool { return len(page.statuses) > statuses })
	if page.statuses[len(page.statuses)-1] != 1 {
		t.Fatal("legacy deletion, repair or adjacent edit refused")
	}
	waitForLandedAppends(t, s, room)
	if lines := logs.Lines("dispatch: refuse"); lines != "" {
		t.Fatal(lines)
	}
	other := newTestServiceOn(t, storetest.SecondProcess(t, s.store))
	other.settle = time.Hour
	if e := other.warmLiveDocument(context.Background(), room); e != nil {
		t.Fatal(e)
	}
	if !sameStoredState(s.srv.GetDoc(room), other.srv.GetDoc(room)) {
		t.Fatal("legacy load differs from edited room")
	}
}

func TestOptedInSocketClosesWithoutAReceiptWhenAppendFails(t *testing.T) {
	t.Parallel()
	rig := newStoreHoldRig(t)
	page := dialReceiptStatusFramePage(t, rig.serverURL, rig.artifactID)
	rig.switches.Set(safedeletehooks.Settings{FailNextAppend: rig.artifactID})
	const text = "this append must fail"
	edit := docspeer.Transact(page.doc, typeParagraph(page.doc, text))
	page.sendSync(ygsync.EncodeUpdate(edit))
	page.readToTheEnd("the close after the failed append")
	if close, ok := page.closeFrame(); !ok || close.Code != 4412 {
		t.Fatalf("failed append ended the socket with %v, want an admission-revoked close", page.ended)
	}
	for _, message := range page.stateless {
		if strings.HasPrefix(message, "dispatch-stored-update:") {
			t.Fatalf("failed append sent receipt %q", message)
		}
	}
	if found, err := rig.storeHolds(text); found || err != nil {
		t.Fatalf("failed append's text found in doc_updates = %v, err %v", found, err)
	}
}
