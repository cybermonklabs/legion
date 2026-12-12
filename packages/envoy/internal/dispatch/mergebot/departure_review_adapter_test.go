package mergebot

import "context"

func (g *finalReviewReads) RemovalEvent(context.Context, string, int, string) (RemovalEvent, bool, error) {
	return RemovalEvent{}, false, nil
}
