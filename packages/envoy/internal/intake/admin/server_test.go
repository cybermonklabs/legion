//go:build unix

package admin_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

func TestTheAdminPortListensOnTheLoopbackAddressAlone(t *testing.T) {
	t.Parallel()
	p := proctest.NewRig(t).NewProcessor(t, proctest.ProcessorSetup{})
	for _, address := range []string{":0", "0.0.0.0:0", "[::]:0", "192.0.2.1:9091", "example.test:9091"} {
		s := admin.NewServer(address, p)
		err := s.Open()
		if err == nil {
			_ = s.Stop(t.Context())
		}
		require.Error(t, err, "admin accepted a non-loopback address: %s", address)
	}
	for _, address := range []string{"127.0.0.1:0", "localhost:0"} {
		s := admin.NewServer(address, p)
		require.NoError(t, s.Open())
		t.Cleanup(func() { require.NoError(t, s.Stop(context.Background())) })
		require.True(t, s.Addr().(*net.TCPAddr).IP.IsLoopback(), "admin actually bound %s", s.Addr())
		response, err := http.Get("http://" + s.Addr().String() + "/admin/held")
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, http.StatusOK, response.StatusCode)
	}
}

func TestTheAdminPortListsEveryHeldRecord(t *testing.T) {
	t.Parallel()
	rig := proctest.NewRig(t)
	clk := clocktest.New(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
	kv, err := bus.OpenKeyValue(t.Context(), rig.Conn, rig.JS, bus.IntakeHeldBucket)
	require.NoError(t, err)
	store, err := held.Open(kv, clk)
	require.NoError(t, err)
	for _, route := range delivery.Routes() {
		for _, id := range []string{"held-first", "held-second"} {
			d := intaketest.Delivery(route, id, []byte(`{"fixture":"a held delivery"}`))
			d.Received = d.Received.UTC()
			created, err := store.Hold(t.Context(), d, "publish_denied")
			require.NoError(t, err)
			require.True(t, created)
		}
	}
	_, err = kv.Put("fence", []byte("not a held record"))
	require.NoError(t, err)
	before, err := rig.JS.StreamInfo("KV_" + bus.IntakeHeldBucket)
	require.NoError(t, err)
	want, err := p.HeldRecords(t.Context())
	require.NoError(t, err)
	require.Len(t, want, 4)
	request := httptest.NewRequest(http.MethodGet, "/admin/held", nil)
	answer := httptest.NewRecorder()
	admin.NewServer("127.0.0.1:0", p).Handler().ServeHTTP(answer, request)
	require.Equal(t, http.StatusOK, answer.Code)
	var got []held.Record
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &got))
	require.Equal(t, want, got)
	var fields []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &fields))
	for _, record := range fields {
		for _, name := range []string{"delivery", "reason", "tries", "next_try"} {
			require.Contains(t, record, name, "a held record omitted %s", name)
		}
	}
	for _, r := range got {
		require.Equal(t, "publish_denied", r.Reason)
		require.Zero(t, r.Tries)
		require.Equal(t, clk.Now().Add(held.Backoff(0)), r.NextTry)
	}
	after, err := rig.JS.StreamInfo("KV_" + bus.IntakeHeldBucket)
	require.NoError(t, err)
	require.Equal(t, before.State.Consumers, after.State.Consumers, "the admin list created a consumer")
}
