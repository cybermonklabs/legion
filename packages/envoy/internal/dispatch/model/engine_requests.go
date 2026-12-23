package model

import (
	"time"

	"github.com/sjawhar/envoy/engineevent"
)

// EngineRequestReceipt keeps the answer alongside the data used to identify a retry.
// Only Answer is returned over HTTP or published as an event payload.
type EngineRequestReceipt struct {
	IssueKey      *engineevent.IssueKey
	Requester     Actor
	PayloadDigest []byte
	Answer        engineevent.EngineHTTPAnswer
	AnsweredAt    time.Time
}
