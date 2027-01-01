package copywrite

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestCauseOfTheServersOwnRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     *server.ApiError
		outcome Outcome
		want    Cause
	}{
		{"stream-bytes", server.NewJSStreamStoreFailedError(server.ErrMaxBytes), Refused, StoreFull},
		{"stream-messages", server.NewJSStreamStoreFailedError(server.ErrMaxMsgs), Refused, StoreFull},
		{"account-storage", server.NewJSAccountResourcesExceededError(), Refused, StoreFull},
		{"record-too-large", server.NewJSStreamStoreFailedError(server.ErrMsgTooLarge), Refused, OtherRefusal},
		{"message-too-large", server.NewJSStreamMessageExceedsMaximumError(), Refused, OtherRefusal},
		{"sealed", server.NewJSStreamSealedError(), Refused, OtherRefusal},
		{"numbered-condition", server.NewJSStreamWrongLastSequenceError(uint64(7)), Refused, NoAnswer},
		{"condition-in-process", server.NewJSStreamWrongLastSequenceConstantError(), Refused, NoAnswer},
		{"no-leader", server.NewJSClusterNotAvailError(), Unknown, NoAnswer},
		{"server-storage", server.NewJSInsufficientResourcesError(), Unknown, NoAnswer},
		{"not-the-leader", server.NewJSClusterNotLeaderError(), Unknown, NoAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &jetstream.APIError{Code: tc.err.Code, ErrorCode: jetstream.ErrorCode(tc.err.ErrCode), Description: tc.err.Description}
			if got := refusalCause(fmt.Errorf("nats: %w", api)); got != tc.want {
				t.Fatalf("cause of %d %q = %d, want %d", tc.err.ErrCode, tc.err.Description, got, tc.want)
			}
			if got := classify(nil, api).Outcome; got != tc.outcome {
				t.Fatalf("outcome of %d %q = %d, want %d", tc.err.ErrCode, tc.err.Description, got, tc.outcome)
			}
		})
	}
	if got := refusalCause(nats.ErrTimeout); got != NoAnswer {
		t.Fatalf("cause of a timeout = %d, want %d", got, NoAnswer)
	}
}
