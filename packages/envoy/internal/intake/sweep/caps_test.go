package sweep

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A 36-byte GUID is written into both key families and parsed back. A 37-byte GUID writes
// neither family, cannot be parsed from an index key, and is logged with the hook and delivery id.
func TestAGUIDOverItsCapWritesNoKey(t *testing.T) {
	t.Parallel()
	for _, size := range []int{36, 37} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			t.Parallel()
			at := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
			guid := strings.Repeat("a", size)
			parsedAt, parsedGUID, ok := parsePendingKey(pendingKey(at, guid))
			if size == 36 {
				require.True(t, ok, "a GUID at the cap must parse")
				require.Equal(t, at, parsedAt)
				require.Equal(t, guid, parsedGUID)
			} else {
				require.False(t, ok, "an index key with a GUID over the cap must be refused")
			}

			conn := testnats.Connect(t, testnats.URL(t))
			js, err := conn.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			open := func(bucket string) bus.KeyValue {
				testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: 1})
				kv, err := bus.OpenKeyValue(t.Context(), conn, js, bucket)
				require.NoError(t, err)
				return kv
			}
			state, records := open(bus.IntakeStateBucket), open(bus.WebhookRedeliveryBucket)
			clock := clocktest.New(at)
			hook := hooks.Hook{Kind: hooks.App, Owner: "example-app", ID: "500000001", AppID: "900000001", Profile: "example-app-hook"}
			held, err := lease.New(lease.Config{State: state.Legacy(), Name: LeaseName(hook), Holder: "caps-test", Term: LeaseTerm, Clock: clock})
			require.NoError(t, err)
			attempt := delivery{ID: 7001, GUID: guid, DeliveredAt: at.Add(-time.Hour), Status: "ERROR", StatusCode: http.StatusBadGateway, Event: "push"}
			server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
					if err := json.NewEncoder(w).Encode([]delivery{attempt}); err != nil {
						t.Errorf("serve delivery listing: %v", err)
					}
				case r.Method == http.MethodPost && r.URL.Path == "/app/hook/deliveries/7001/attempts":
					w.WriteHeader(http.StatusAccepted)
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			logs := &logtest.Buffer{}
			sweeper, err := New(Config{Hook: hook, GitHub: server.Client().Transport, APIBase: server.URL, Lease: held,
				State: state, Records: records.MarkedBy(bus.IntakeProcessorMark), Clock: clock,
				Logger: slog.New(slog.NewJSONHandler(logs, nil))})
			require.NoError(t, err)
			report, err := sweeper.Pass(t.Context())
			require.NoError(t, err)
			require.True(t, report.Leased, "the pass must hold the sweep lease")
			keys, err := records.Legacy().Keys()
			require.NoError(t, err, "the pass writes at least its cursor")
			if size == 36 {
				require.Equal(t, 1, report.Asked)
				entry, err := records.Get(recordPrefix + guid)
				require.NoError(t, err, "a GUID at the cap must have a record")
				var stored record
				require.NoError(t, json.Unmarshal(entry.Value(), &stored))
				require.Equal(t, guid, stored.Delivery.GUID)
				require.NotEmpty(t, stored.Pending)
				_, err = records.Get(stored.Pending)
				require.NoError(t, err, "a GUID at the cap must have an index entry")
				_, parsed, ok := parsePendingKey(stored.Pending)
				require.True(t, ok, "the stored index key must parse")
				require.Equal(t, guid, parsed)
			} else {
				require.Zero(t, report.Asked)
				require.Equal(t, []string{cursorKey}, keys, "an oversized GUID must write no record or index key")
			}
			_, logged := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
				return line["level"] == "ERROR" && line["hook"] == hook.ID && line["id"] == float64(attempt.ID)
			})
			require.Equal(t, size == 37, logged, "ERROR line must name the oversized delivery's hook and id: %s", logs.String())
		})
	}
}
