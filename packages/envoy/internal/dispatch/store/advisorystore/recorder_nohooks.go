//go:build !testhooks

package advisorystore

import "context"

type (
	takeSite     struct{}
	recordedTake struct{}
	takeRecord   struct{}
)

func siteOfTake() takeSite { return takeSite{} }

func newTakeRecord(*attempt, *connection) takeRecord { return takeRecord{} }

func (takeRecord) take(context.Context, *Row, string) recordedTake { return recordedTake{} }

func (takeRecord) end() {}
