package roleservice

import (
	"bytes"
	"context"
)

func (e *Engine) wakeKey(ctx context.Context) ([]byte, error) {
	record, err := e.stores.Links.Read(ctx, "wake-key")
	if err != nil || record.Found {
		return record.Value, err
	}
	key := bytes.Repeat([]byte{7}, 32)
	_, err = e.stores.Links.Write(ctx, "wake-key", key, record.Revision)
	return key, err
}
