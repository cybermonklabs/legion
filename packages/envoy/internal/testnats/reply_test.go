//go:build unix

package testnats

import (
	"context"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// AwaitReply gives each send readWait, sends again after a timeout or the cluster's no-leader
// answer alone, and returns every other answer unchanged, a refusal among them.
func TestAwaitReplyResendsOnlyAnUnansweredRequestOrAnUnknownLeader(t *testing.T) {
	t.Parallel()
	refused := &natsgo.APIError{Code: 503, ErrorCode: 10023, Description: "insufficient resources"}
	for _, row := range []struct {
		name   string
		first  error
		resent bool
	}{
		{"success", nil, false},
		{"timeout", natsgo.ErrTimeout, true},
		{"deadline", context.DeadlineExceeded, true},
		{"wrapped timeout", fmt.Errorf("consumer info: %w", context.DeadlineExceeded), true},
		{"no leader", &natsgo.APIError{Code: 503, ErrorCode: 10008}, true},
		{"consumer missing", natsgo.ErrConsumerNotFound, false},
		{"stream missing", natsgo.ErrStreamNotFound, false},
		{"a different 503", refused, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sends := 0
			got := AwaitReply(t, "the fixture request", func(wait time.Duration) error {
				sends++
				if wait != readWait {
					t.Fatalf("send %d was given %s, want readWait %s", sends, wait, readWait)
				}
				if sends == 1 {
					return row.first
				}
				return nil
			})
			want, wantSends := row.first, 1
			if row.resent {
				want, wantSends = nil, 2
			}
			if got != want || sends != wantSends {
				t.Fatalf("AwaitReply returned %v after %d sends, want the unchanged answer %v after %d", got, sends, want, wantSends)
			}
		})
	}
}
