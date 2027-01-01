#!/usr/bin/env bash
# people-quiet-wave.sh: how many tries a change of a login table needs under a wave of sign-ins
cat > packages/envoy/internal/cipher/logindb/wave_test.go <<'WAVE'
package logindb_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type counted struct {
	slog.Handler
	lost atomic.Int64
	last atomic.Value
}

func (c *counted) Handle(ctx context.Context, r slog.Record) error {
	if strings.HasPrefix(r.Message, "pgmigrate:") {
		c.lost.Add(1)
		c.last.Store(r.Message)
	}
	return c.Handler.Handle(ctx, r)
}

func TestWave(t *testing.T) {
	count := &counted{Handler: slog.NewTextHandler(os.Stdout, nil)}
	slog.SetDefault(slog.New(count))
	for _, connections := range []int{1, 8, 24, 48} {
		for round := range 3 {
			databaseURL := storetest.URL(t)
			login := openWithTheChange(t, databaseURL)
			pool := pathPool(t, login, connections)
			openAll(t, pool)
			paths := sessionpath.Store{Pool: pool, Schema: login.Schema}
			var stop atomic.Bool
			var admitted, late atomic.Int64
			var worst, worstBefore atomic.Int64
			var began atomic.Bool
			var wave sync.WaitGroup
			for g := range connections {
				wave.Go(func() {
					for i := 0; !stop.Load(); i++ {
						start := time.Now()
						_, _, err := paths.Admit(t.Context(), sessionpath.Rules{}, sessionpath.Login{Session: fmt.Sprintf("ses_%d_%d", g, i)})
						took := time.Since(start)
						if err != nil {
							t.Error(err)
							return
						}
						admitted.Add(1)
						into := &worstBefore
						if began.Load() {
							into = &worst
							if took > 200*time.Millisecond {
								late.Add(1)
							}
						}
						for old := into.Load(); int64(took) > old && !into.CompareAndSwap(old, int64(took)); old = into.Load() {
						}
					}
				})
			}
			testwait.Pause(3 * time.Second)
			before := admitted.Load()
			lost := count.lost.Load()
			began.Store(true)
			at := time.Now()
			require.NoError(t, login.Migrate(testwait.Context(t)))
			took := time.Since(at)
			testwait.Pause(300 * time.Millisecond)
			stop.Store(true)
			wave.Wait()
			fmt.Printf("WAVE connections=%d round=%d rate=%d/s tries=%d took=%s worst_before=%s worst_during=%s over_200ms=%d\n", connections, round, before/3, count.lost.Load()-lost+1, took.Round(time.Millisecond),
				time.Duration(worstBefore.Load()).Round(time.Millisecond), time.Duration(worst.Load()).Round(time.Millisecond), late.Load())
		}
	}
}
WAVE
go -C packages/envoy test -tags testhooks -count=1 -v -run "TestWave$" -timeout 10m ./internal/cipher/logindb 2>&1 | grep -E "^WAVE|FAIL|^ok|_test.go|pgmigrate" | cut -c1-330; exit "${PIPESTATUS[0]}"
