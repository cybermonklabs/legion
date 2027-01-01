package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

type cutScanBucket struct {
	*memBucket
	cut   func()
	scans atomic.Int64
}

func (b *cutScanBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	if b.scans.Add(1) == 1 {
		b.cut()
		return fmt.Errorf("scan the merge-state records: %w", bus.Reconnecting(nats.ErrConnectionReconnecting))
	}
	return b.memBucket.Scan(ctx, filter, visit)
}

func TestAMergeScanAPlannedRenewalCutsIsMadeOnceMoreAndOneCutOtherwiseIsNot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		planned bool
	}{
		{name: "the login's planned renewal", planned: true},
		{name: "a reconnect that no renewal planned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := bustest.HeldClient(t, testnats.URL(t), bus.WithReconnectWait(10*time.Millisecond))
			ctx := testwait.Context(t)
			bucket := &cutScanBucket{memBucket: newMemBucket(), cut: func() {
				conn := client.Connection()
				if !tc.planned {
					if err := conn.ForceReconnect(); err != nil {
						t.Error(err)
					}
					return
				}
				if !natscred.Renew(ctx, conn) {
					t.Error("the planned renewal never read its connection connected again")
				}
			}}
			listener := &Listener{Bucket: bucket, Subscribers: staticSubscribers{}, Client: client, Log: slog.New(slog.DiscardHandler)}

			err := listener.scanAcrossRenewal(ctx)
			scans := bucket.scans.Load()
			if tc.planned && (err != nil || scans != 2) {
				t.Fatalf("the scan the planned renewal cut was made %d times and answered %v; want twice, answered", scans, err)
			}
			if !tc.planned && (!errors.Is(err, bus.ErrReconnecting) || scans != 1) {
				t.Fatalf("the scan a reconnect no renewal planned cut was made %d times and answered %v; want once, with the cut", scans, err)
			}
		})
	}
}
