package docs

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func independentParagraphWithoutArchive(live *crdt.Doc, update []byte) bool {
	wire, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil || wire.Inserts.IsEmpty() || parksOrGuards(live) {
		return false
	}
	if !wire.Deletes.IsEmpty() && !crdt.ExcludeIDSet(wire.Deletes, crdt.DeleteSetFromDoc(live)).IsEmpty() {
		return false
	}
	fragment := live.GetXmlFragment(fragmentName)
	proved := false
	live.SetJudgedOrigins(func(any) bool { return true })
	live.SetApplyCheck(func(_ any, view *crdt.ApplyView) error {
		deleted := false
		view.EachDeleted(func(crdt.DeletedItem) bool {
			deleted = true
			return false
		})
		placed := independentParagraphClocks(view, fragment)
		if deleted || placed == nil || !sameMoveIDs(wire.Inserts, placed) {
			return errMoveArchiveUnavailable
		}
		proved = true
		return nil
	})
	_, err = live.Speculate(live.ClientID(), [][]byte{update}, func(tx *crdt.Transaction) error {
		if len(tx.EncodePendingAsUpdateV1()) != 0 {
			return errMoveArchiveUnavailable
		}
		return nil
	}, crdt.WithoutPendingRetry(), crdt.WithoutFormatCleanup())
	return proved && err == nil
}

func independentParagraphClocks(view *crdt.ApplyView, fragment *crdt.YXmlFragment) *crdt.IDSet {
	switch added := view.Inserted(fragment); len(added) {
	case 0:
		for _, changed := range view.ChangedTypes() {
			paragraph, ok := changed.(*crdt.YXmlElement)
			if ok && liveTopLevelParagraph(fragment, paragraph) {
				if clocks := newParagraphTextClocks(view, paragraph); clocks != nil {
					return clocks
				}
			}
		}
	case 1:
		paragraph, ok := added[0].Type.(*crdt.YXmlElement)
		if !ok || !liveTopLevelParagraph(fragment, paragraph) || len(view.XMLChildren(paragraph)) != 0 {
			return nil
		}
		attributes := view.Inserted(paragraph)
		if len(attributes) != 1 || attributes[0].Key != pmdoc.BlockIDAttr {
			return nil
		}
		if id, ok := attributes[0].Content.(string); !ok || id == "" {
			return nil
		}
		clocks := crdt.NewIDSet()
		clocks.Add(added[0].ID.Client, added[0].ID.Clock, 1)
		clocks.Add(attributes[0].ID.Client, attributes[0].ID.Clock, 1)
		return clocks
	}
	return nil
}

func liveTopLevelParagraph(fragment *crdt.YXmlFragment, paragraph *crdt.YXmlElement) bool {
	if paragraph.NodeName != "paragraph" || paragraph.Parent() != fragment {
		return false
	}
	visible := false
	fragment.EachChild(func(_ int, child crdt.XMLNode) bool {
		visible = child == paragraph
		return !visible
	})
	return visible
}

func newParagraphTextClocks(view *crdt.ApplyView, paragraph *crdt.YXmlElement) *crdt.IDSet {
	children := view.XMLChildren(paragraph)
	added := view.Inserted(paragraph)
	if len(children) != 1 || len(added) != 1 || added[0].Key != "" {
		return nil
	}
	text, ok := added[0].Type.(*crdt.YXmlText)
	if !ok || children[0] != text || view.Deleted(text) {
		return nil
	}
	clocks := crdt.NewIDSet()
	clocks.Add(added[0].ID.Client, added[0].ID.Clock, 1)
	hasText := false
	text.EachTextItem(func(item crdt.TextItem) bool {
		if item.Deleted {
			return true
		}
		switch item.Content.(type) {
		case *crdt.ContentString:
			hasText = true
		case *crdt.ContentFormat:
		default:
			return true
		}
		clocks.Add(item.ID.Client, item.ID.Clock, item.Len)
		return true
	})
	if !hasText {
		return nil
	}
	return clocks
}
