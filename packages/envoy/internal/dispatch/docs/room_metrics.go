package docs

import (
	"context"
	runtimemetrics "runtime/metrics"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	roomsGauge              = "envoy_dispatch_rooms"
	documentEditorsGauge    = "envoy_dispatch_document_editors"
	roomResidentBytesGauge  = "envoy_dispatch_room_resident_bytes"
	roomChargedBytesGauge   = "envoy_dispatch_room_charged_bytes"
	liveHeapBytesGauge      = "envoy_dispatch_live_heap_bytes"
	roomAppendQueueMaxGauge = "envoy_dispatch_room_append_queue_max_updates"
	roomSyncSendsCounter    = "envoy_dispatch_room_sync_sends_total"
	roomSyncDropsCounter    = "envoy_dispatch_room_sync_drops_total"
	roomRoundTripSeconds    = "envoy_dispatch_room_round_trip_seconds"
	roundTripApplied        = "applied"
	roundTripRefused        = "refused"
)

type roomMetrics struct {
	roundTripSeams
	sockets          atomic.Int64
	syncSends        *metrics.Counter
	syncDrops        *metrics.Counter
	applied, refused *metrics.HistogramSeries
}

func (m *roomMetrics) register(registry *metrics.Registry, s *Service) {
	if registry == nil {
		return
	}
	registry.NewGaugeFunc(roomsGauge, "Document rooms this process holds resident", s.residentRooms.Load)
	registry.NewGaugeFunc(documentEditorsGauge,
		"Document sockets that may write: answered writable and not ended since, one for each socket, not for each person",
		s.schemaAdmissions.editors)
	registry.NewGaugeFunc(roomResidentBytesGauge,
		"Encoded bytes of the document histories the resident rooms loaded and of the updates they took since, with those that wait for a missing edit: encoded state, not Go heap",
		s.residentBytes.Load)
	registry.NewGaugeFunc(roomChargedBytesGauge,
		"Bytes of memory the open documents are charged against the process's limit on them, with those that pages being admitted are about to load",
		func() int64 { return s.RoomFigures().ChargedBytes })
	registry.NewGaugeFunc(liveHeapBytesGauge, "Bytes of Go heap that the last collection found in use, the whole process's", liveHeapBytes)
	registry.NewGaugeFunc(roomAppendQueueMaxGauge,
		"The most updates one room's persistence has yet to take: the longest room append queue",
		func() int64 { return int64(s.RoomFigures().LargestAppendQueue) })
	m.syncSends = registry.NewCounter(roomSyncSendsCounter,
		"Notifications this process's document rooms sent to the other processes on PostgreSQL, by channel, once Postgres took each")
	m.syncSends.Declare([2]string{"channel", documentAwarenessChannel})
	m.syncDrops = registry.NewCounter(roomSyncDropsCounter,
		"Notifications of document rooms this process dropped, by channel: past the receiving queue's bound or unsent on PostgreSQL after a send failed or its wait ended")
	m.syncDrops.Declare([2]string{"channel", documentAwarenessChannel})
	roundTrip := registry.NewHistogram(roomRoundTripSeconds,
		"Seconds from a browser update's last byte reaching the document socket to the return of the room's hook that applies it, by ygo's verdict on the update: applied or refused",
		metrics.LimitBuckets)
	m.applied = roundTrip.Series([2]string{"outcome", roundTripApplied})
	m.refused = roundTrip.Series([2]string{"outcome", roundTripRefused})
}

func liveHeapBytes() int64 {
	sample := []runtimemetrics.Sample{{Name: "/gc/heap/live:bytes"}}
	runtimemetrics.Read(sample)
	return int64(sample[0].Value.Uint64())
}

func (s *Service) dropRoomSync(channel string, count int) {
	s.metered.syncDrops.Add(int64(count), [2]string{"channel", channel})
}

// DocumentSockets is how many document sockets this process holds from their upgrade to their
// close, a refused socket waiting for its page's close reply included. It is not
// RoomFigures.Connections, which also counts the places a socket's admission reserves before it
// can be refused without an upgrade.
func (s *Service) DocumentSockets() int64 {
	return s.metered.sockets.Load()
}

func socketReceipt(ctx context.Context) time.Time {
	if ctx == nil {
		return time.Time{}
	}
	connection, _ := ctx.Value(connectionContextKey{}).(*connectionState)
	if connection == nil {
		return time.Time{}
	}
	return connection.received
}

func (m *roomMetrics) observeRoundTrip(received time.Time, applied bool) {
	returned := time.Now()
	series := m.refused
	if applied {
		series = m.applied
	}
	if series != nil {
		series.Observe(returned.Sub(received).Seconds())
	}
	m.roundTripSeams.onRoundTrip(received, returned, applied)
}
