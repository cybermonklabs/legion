package bus // want `allowlist entry bus .\*Client.\.SequenceAt names no function of the package's non-test files` `allowlist entry bus .\*CIPurgeOperator.\.nextCIPurgeMessage names no function of the package's non-test files` `allowlist entry bus .\*Client.\.NextStoredMessage names no function of the package's non-test files` `allowlist entry bus .\*Client.\.ReadFloor names no function of the package's non-test files`

import (
	"context"
	"encoding/json"
)

type Client struct{}

type CIPurgeOperator struct{}

func (c *Client) NextStoredMessageAbove(ctx context.Context, floor uint64) ([]byte, error) { // want `allowlist entry bus .\*Client.\.NextStoredMessageAbove holds no read by subject`
	return json.Marshal(struct {
		Seq uint64 `json:"seq"`
	}{floor + 1})
}

func sequenceAt(ctx context.Context) ([]byte, error) {
	return json.Marshal(struct {
		Seq uint64 `json:"seq"`
	}{1})
}
