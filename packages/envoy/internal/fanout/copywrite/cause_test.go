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
		name string
		err  *server.ApiError
		want Cause
	}{
		{"stream-bytes", server.NewJSStreamStoreFailedError(server.ErrMaxBytes), StoreFull},
		{"stream-messages", server.NewJSStreamStoreFailedError(server.ErrMaxMsgs), StoreFull},
		{"account-storage", server.NewJSAccountResourcesExceededError(), StoreFull},
		{"server-storage", server.NewJSInsufficientResourcesError(), StoreFull},
		{"record-too-large", server.NewJSStreamStoreFailedError(server.ErrMsgTooLarge), OtherRefusal},
		{"message-too-large", server.NewJSStreamMessageExceedsMaximumError(), OtherRefusal},
		{"sealed", server.NewJSStreamSealedError(), OtherRefusal},
		{"numbered-condition", server.NewJSStreamWrongLastSequenceError(uint64(7)), NoAnswer},
		{"condition-in-process", server.NewJSStreamWrongLastSequenceConstantError(), NoAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &jetstream.APIError{Code: tc.err.Code, ErrorCode: jetstream.ErrorCode(tc.err.ErrCode), Description: tc.err.Description}
			if got := refusalCause(fmt.Errorf("nats: %w", api)); got != tc.want {
				t.Fatalf("cause of %d %q = %d, want %d", tc.err.ErrCode, tc.err.Description, got, tc.want)
			}
		})
	}
	if got := refusalCause(nats.ErrTimeout); got != NoAnswer {
		t.Fatalf("cause of a timeout = %d, want %d", got, NoAnswer)
	}
}
