package docs

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	roomsGauge              = "envoy_dispatch_rooms"
	documentEditorsGauge    = "envoy_dispatch_document_editors"
	roomResidentBytesGauge  = "envoy_dispatch_room_resident_bytes"
	roomAppendQueueMaxGauge = "envoy_dispatch_room_append_queue_max_updates"
	roomSyncSendsCounter    = "envoy_dispatch_room_sync_sends_total"
	roomRoundTripSeconds    = "envoy_dispatch_room_round_trip_seconds"
	roundTripApplied        = "applied"
	roundTripRefused        = "refused"
)

// roomMetrics is what the service counts of its rooms beyond RoomFigures: its document sockets,
// and, where Deps.Metrics names a registry, the series registered on it. A service built with no
// registry counts its sockets and observes nothing else: its counter and its round-trip series are
// nil.
type roomMetrics struct {
	// sockets counts the document sockets from their upgrade to their close, a refused one's
	// included (closeRefusedSocket): envoy_dispatch_sockets{kind="document"}, which the API
	// registers beside its live sockets (DocumentSockets).
	sockets atomic.Int64
	// syncSends counts the notifications the rooms send to the other processes, by channel.
	syncSends *metrics.Counter
	// applied and refused are the room round trip's two series (observeRoundTrip).
	applied, refused *metrics.HistogramSeries
	// roundTripped runs at each observation of the room round trip with the receipt it ran from,
	// the hook's return it ran to and its outcome. Nil outside tests.
	roundTripped func(received, returned time.Time, outcome string)
}

// register registers the rooms' series on registry, read off s on each scrape: a nil registry
// registers none.
func (m *roomMetrics) register(registry *metrics.Registry, s *Service) {
	if registry == nil {
		return
	}
	registry.NewGaugeFunc(roomsGauge, "Document rooms this process holds resident", s.residentRooms.Load)
	registry.NewGaugeFunc(documentEditorsGauge,
		"Document sockets that may write: answered writable and not revoked since, one for each socket, not for each person",
		s.schemaAdmissions.editors)
	registry.NewGaugeFunc(roomResidentBytesGauge,
		"Encoded bytes of the document histories the resident rooms loaded and of the updates they committed since: the loaded state, not Go heap",
		s.residentBytes.Load)
	registry.NewGaugeFunc(roomAppendQueueMaxGauge,
		"The most updates one room's persistence has yet to take: the longest room append queue",
		func() int64 { return int64(s.RoomFigures().LargestAppendQueue) })
	m.syncSends = registry.NewCounter(roomSyncSendsCounter,
		"Notifications this process's document rooms sent to the other processes, by channel: a send through the room-sync sender once Postgres took it, and an announcement made inside a transaction once that transaction committed")
	roundTrip := registry.NewHistogram(roomRoundTripSeconds,
		"Seconds from a browser update's last byte reaching the document socket to the return of the room's hook that applies it, by ygo's verdict on the update: applied or refused",
		metrics.LimitBuckets)
	m.applied = roundTrip.Series([2]string{"outcome", roundTripApplied})
	m.refused = roundTrip.Series([2]string{"outcome", roundTripRefused})
}

// DocumentSockets is how many document sockets this process holds from their upgrade to their
// close, a refused socket waiting for its page's close reply included. It is not
// RoomFigures.Connections, which also counts the places a socket's admission reserves before it
// can be refused without an upgrade.
func (s *Service) DocumentSockets() int64 {
	return s.metered.sockets.Load()
}

// countRoomSyncSends counts n notifications on channel in counter: a nil counter counts none.
func countRoomSyncSends(counter *metrics.Counter, channel string, n int) {
	counter.Add(int64(n), [2]string{"channel", channel})
}

// socketReceipt is when the awareness filter of the document socket ctx was served on handed ygo
// the last byte of the message ygo's read loop is handling (awarenessLimitConn.Read), and the zero
// time when no filter stamped one: a connection that never passed through the filter, or a ctx
// that is not a document socket's.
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

// observeRoundTrip observes one room round trip, from received to now: applied, or refused.
func (m *roomMetrics) observeRoundTrip(received time.Time, applied bool) {
	returned := time.Now()
	series, outcome := m.refused, roundTripRefused
	if applied {
		series, outcome = m.applied, roundTripApplied
	}
	if series != nil {
		series.Observe(returned.Sub(received).Seconds())
	}
	if m.roundTripped != nil {
		m.roundTripped(received, returned, outcome)
	}
}
