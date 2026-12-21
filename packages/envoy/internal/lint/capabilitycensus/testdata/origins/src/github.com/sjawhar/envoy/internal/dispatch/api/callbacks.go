package api

import (
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/keeper"
)

func transacted(id string) error {
	if err := keeper.Transacted(id); err != nil {
		return err
	}
	return (&crdt.Doc{}).TransactE(func(*crdt.Transaction) error {
		if id == "" {
			return errClosed
		}
		return nil
	})
}
