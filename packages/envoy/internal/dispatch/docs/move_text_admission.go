package docs

import (
	"slices"

	"github.com/reearth/ygo/crdt"
)

type moveTextAdmission struct {
	update     []byte
	generation int64
	deletes    int64
	through    int64
	depends    *crdt.IDSet
}

func liveMoveTextAdmission(doc *crdt.Doc, cursor *roomCursor, update []byte) *moveTextAdmission {
	if len(update) > 4<<10 {
		return nil
	}
	wire, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil || wire.Inserts.IsEmpty() && wire.Deletes.IsEmpty() {
		return nil
	}
	proof := &moveTextAdmission{
		update:     update,
		generation: cursor.historyGeneration(),
		deletes:    cursor.deletes,
		through:    cursor.heldInDocument(),
		depends:    crdt.MergeIDSets(wire.Inserts, wire.Deletes),
	}
	var deletedIn, insertedIn *crdt.ID
	if !wire.Deletes.IsEmpty() {
		fragment := doc.GetXmlFragment(fragmentName)
		doc.View(func(*crdt.ApplyView) {
			deletedIn = liveTextOwner(fragment, wire.Deletes, proof.depends)
		})
		if deletedIn == nil {
			return nil
		}
	}
	if !wire.Inserts.IsEmpty() {
		_, err := doc.Speculate(doc.ClientID(), [][]byte{update}, func(tx *crdt.Transaction) error {
			insertedIn = liveTextOwner(tx.GetXmlFragment(fragmentName), wire.Inserts, proof.depends)
			return nil
		}, crdt.WithoutPendingRetry(), crdt.WithoutFormatCleanup())
		if err != nil || insertedIn == nil || deletedIn != nil && *deletedIn != *insertedIn {
			return nil
		}
	}
	return proof
}

func liveTextOwner(fragment *crdt.YXmlFragment, clocks, depends *crdt.IDSet) *crdt.ID {
	for range 64 {
		owners, unseen := fragment.ChildrenHolding(clocks)
		clients := owners.Clients()
		if !unseen.IsEmpty() || len(clients) != 1 {
			return nil
		}
		ranges := owners.Ranges(clients[0])
		if len(ranges) != 1 || ranges[0].Len != 1 {
			return nil
		}
		owner := crdt.ID{Client: clients[0], Clock: ranges[0].Clock}
		switch node := liveXMLChild(fragment, owner).(type) {
		case *crdt.YXmlElement:
			depends.Add(owner.Client, owner.Clock, 1)
			fragment = &node.YXmlFragment
		case *crdt.YXmlText:
			if !liveTextCovers(node, clocks, depends) {
				return nil
			}
			depends.Add(owner.Client, owner.Clock, 1)
			return &owner
		default:
			return nil
		}
	}
	return nil
}

func liveXMLChild(fragment *crdt.YXmlFragment, owner crdt.ID) crdt.XMLNode {
	at, found := 0, false
	fragment.EachChildItem(func(id crdt.ID, length uint64, deleted bool) bool {
		if id == owner {
			found = !deleted && length == 1
			return false
		}
		if !deleted {
			at++
		}
		return true
	})
	var child crdt.XMLNode
	if found {
		fragment.EachChild(func(index int, current crdt.XMLNode) bool {
			if index != at {
				return true
			}
			child = current
			return false
		})
	}
	return child
}

func liveTextCovers(text *crdt.YXmlText, clocks, depends *crdt.IDSet) bool {
	var found *crdt.IDSet
	var anchors []crdt.ID
	text.EachTextItem(func(item crdt.TextItem) bool {
		if item.Deleted {
			return true
		}
		switch item.Content.(type) {
		case *crdt.ContentString, *crdt.ContentFormat:
		default:
			return true
		}
		run := moveTextRun{Start: moveItemID(item.ID), Length: item.Len}
		if hit, _ := run.intersects(clocks); hit {
			if found == nil {
				found = crdt.NewIDSet()
			}
			run.addTo(found)
			for _, anchor := range []*crdt.ID{item.Origin, item.OriginRight} {
				if anchor != nil {
					anchors = append(anchors, *anchor)
				}
			}
		}
		return true
	})
	if found == nil || !crdt.ExcludeIDSet(clocks, found).IsEmpty() {
		return false
	}
	for _, anchor := range anchors {
		depends.Add(anchor.Client, anchor.Clock, 1)
	}
	return true
}

func (s *Service) moveTextAdmissionOf(origin any, update []byte) *moveTextAdmission {
	value, _ := s.pageApplies.Load(origin)
	proof, _ := value.(*moveTextAdmission)
	if proof != nil && slices.Equal(update, proof.update) {
		return proof
	}
	return nil
}
