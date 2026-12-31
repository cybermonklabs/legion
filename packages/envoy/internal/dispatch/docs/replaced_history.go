package docs

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ofReplacedHistory(page, room crdt.StateVector, retired map[crdt.ClientID]struct{}) bool {
	if len(page) == 0 || len(room) == 0 {
		return false
	}
	shares := false
	for client := range page {
		if _, held := room[client]; held {
			shares = true
		} else if _, old := retired[client]; old {
			return true
		}
	}
	return !shares
}

func (s *Service) refuseReplacedHistory(info websocket.StateAnswerInfo) (release func(), err error) {
	_, vector, err := ygsync.ReadSyncMessage(info.Step1)
	if err != nil {
		return nil, nil
	}
	page, err := crdt.DecodeStateVectorV1(vector)
	if err != nil {
		return nil, nil
	}
	var retired map[crdt.ClientID]struct{}
	if instance := s.instanceOf(info.Doc); instance != nil {
		retired = instance.retired
	}
	if !ofReplacedHistory(page, info.Doc.StateVector(), retired) {
		return nil, nil
	}
	s.log().Info("dispatch: closed a page that holds the history its document's rebuild replaced", "room", info.Room)
	return nil, &websocket.PeerClose{Code: documentSchemaCloseCode, Reason: contracts.DocumentRebuiltCloseReason}
}

func storeRetiredClients(ctx context.Context, tx pgx.Tx, artifactID string, retired crdt.StateVector) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("store the clients of the replaced document history", `
			insert into doc_retired_clients (artifact_id, client)
			select $1, unnest($2::bigint[])
			on conflict do nothing
		`, artifactID, retiredColumn(retired))
		return nil
	})
}
