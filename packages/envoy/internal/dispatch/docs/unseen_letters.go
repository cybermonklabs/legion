package docs

import (
	"context"

	"github.com/reearth/ygo/crdt"
)

const unseenLettersRemoved = "dispatch: an edit removed letters that it had not seen"

type unseenLetters struct {
	named   *crdt.IDSet
	removed *crdt.IDSet
}

func lettersUnseenBy(update []byte) *unseenLetters {
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		return nil
	}
	return &unseenLetters{named: ids.Deletes, removed: crdt.NewIDSet()}
}

func noteUnseenLetters(txn *crdt.Transaction, view *crdt.ApplyView) {
	var letters *unseenLetters
	switch origin := txn.Origin.(type) {
	case *liveWriteOrigin:
		letters = origin.unseen
	case *remoteUpdateOrigin:
		letters = origin.unseen
	}
	if letters == nil {
		return
	}
	view.EachCommittedDelete(func(item crdt.DeletedItem) bool {
		if _, text := item.Content.(*crdt.ContentString); text && !item.Inserted {
			letters.removed.Add(item.ID.Client, item.ID.Clock, item.Len)
		}
		return true
	})
}

func (letters *unseenLetters) found() *crdt.IDSet {
	if letters == nil {
		return crdt.NewIDSet()
	}
	return crdt.ExcludeIDSet(letters.removed, letters.named)
}

func (s *Service) broadcastApplied(ctx context.Context, room string, live *crdt.Doc, own, recorded []byte, unseen *crdt.IDSet) error {
	if !unseen.IsEmpty() {
		s.logUnseenLetters(room, unseen)
		if !parks(live) {
			if err := s.srv.BroadcastUpdate(ctx, room, own); err != nil {
				return err
			}
		}
	}
	return s.srv.BroadcastUpdate(ctx, room, recorded)
}

func (s *Service) logUnseenLetters(room string, unseen *crdt.IDSet) {
	absent := unseen.Clone()
	if aw, resident := s.roomAwareness(room); resident {
		connected := crdt.NewIDSet()
		states := aw.GetStates()
		for _, client := range unseen.Clients() {
			if _, holds := states[uint64(client)]; !holds {
				continue
			}
			for _, span := range unseen.Ranges(client) {
				connected.Add(client, span.Clock, span.Len)
			}
		}
		absent = crdt.ExcludeIDSet(unseen, connected)
	}
	s.log().Info(unseenLettersRemoved, "room", room, "letters", unitsOf(unseen), "letters_of_absent_pages", unitsOf(absent))
}
