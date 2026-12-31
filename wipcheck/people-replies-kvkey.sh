#!/usr/bin/env bash
# people-replies-kvkey.sh: measures, on a real nats-server, the longest key that a KV put and a KV create can write at three reply prefixes
set -uo pipefail
file=packages/envoy/internal/bus/kvkey_probe_live_test.go
cat >"$file" <<'GO'
package bus_test

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestProbeTheLongestKey(t *testing.T) {
	uri := testnats.URL(t)
	open := func(prefix string) (*natsgo.Conn, jetstream.KeyValue) {
		conn, err := natsgo.Connect(uri, natsgo.CustomInboxPrefix(prefix), natsgo.NoReconnect(), natsgo.ErrorHandler(func(*natsgo.Conn, *natsgo.Subscription, error) {}))
		if err != nil {
			t.Fatal(err)
		}
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		bucket, err := js.CreateOrUpdateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: "envoy_interests"})
		if err != nil {
			t.Fatal(err)
		}
		return conn, bucket
	}
	for _, at := range []struct{ name, prefix string }{
		{"main", "_INBOX"},
		{"id-25", "_INBOX_envoy.listener." + strings.Repeat("m", 25) + ".notifications"},
		{"id-246", "_INBOX_envoy.listener." + strings.Repeat("m", 246) + ".notifications"},
	} {
		for _, size := range []int{300, 3000} {
			writes := func(create bool, length int) bool {
				conn, bucket := open(at.prefix)
				defer conn.Close()
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				key := strings.Repeat("k", length)
				var err error
				if create {
					_ = bucket.Purge(ctx, "none")
					_, err = bucket.Create(ctx, key, make([]byte, size))
					if err != nil && strings.Contains(err.Error(), "key exists") {
						return true
					}
				} else {
					_, err = bucket.Put(ctx, key, make([]byte, size))
				}
				return err == nil
			}
			put := sort.Search(4200, func(n int) bool { return n > 0 && !writes(false, n) }) - 1
			create := sort.Search(4200, func(n int) bool { return n > 0 && !writes(true, n) }) - 1
			t.Logf("KVKEY | %s, value %d bytes: put %d, create %d", at.name, size, put, create)
		}
	}
}
GO
(cd packages/envoy && go vet ./cmd/listener/ && go test -count=1 -v -timeout 280s -run 'TestProbeTheLongestKey$' ./internal/bus/) 2>&1 | grep -aE 'KVKEY|^(---|ok|FAIL|panic)|\.go:[0-9]+' | cut -c1-300 | head -40
status=${PIPESTATUS[0]}
rm -f "$file"
echo "== kvkey exit $status"; exit "$status"
