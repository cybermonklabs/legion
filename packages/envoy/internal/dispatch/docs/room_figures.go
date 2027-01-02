package docs

import (
	"strconv"

	"github.com/jackc/pgx/v5/pgxpool"
)

type RoomFigures struct {
	ResidentRooms      int64                        `json:"resident_rooms"`
	RoomRecords        int                          `json:"room_records"`
	Connections        int64                        `json:"connections"`
	PendingUpdates     int                          `json:"pending_updates"`
	LargestAppendQueue int                          `json:"largest_append_queue"`
	PendingUpdateBytes int                          `json:"pending_update_bytes"`
	DurableAppends     int64                        `json:"durable_appends"`
	AppendBatches      uint64                       `json:"append_batches"`
	AppendedUpdates    uint64                       `json:"appended_updates"`
	AppendRoundTrips   uint64                       `json:"append_round_trips"`
	BatchSizes         map[string]uint64            `json:"batch_sizes"`
	Pools              RoomPoolFigures              `json:"pools"`
	ReadCache          ReadCacheFigures             `json:"read_cache"`
	Preloads           int                          `json:"preloads"`
	ResidentBytes      int64                        `json:"resident_bytes"`
	ChargedBytes       int64                        `json:"charged_bytes"`
	LimitBytes         int64                        `json:"limit_bytes"`
	LimitCloses        int64                        `json:"limit_closes"`
	KeptRooms          int                          `json:"kept_rooms"`
	RefusedPages       int64                        `json:"refused_pages"`
	SettlementWakeups  uint64                       `json:"settlement_wakeups"`
	HoldMs             map[string]map[string]uint64 `json:"hold_ms"`
}

type RoomPoolFigures struct {
	RoomAppends PoolFigures `json:"room_appends"`
	Rooms       PoolFigures `json:"rooms"`
}

type PoolFigures struct {
	Acquired          int32 `json:"acquired"`
	Idle              int32 `json:"idle"`
	EmptyAcquires     int64 `json:"empty_acquires"`
	AcquireDurationNS int64 `json:"acquire_duration_ns"`
}

type ReadCacheFigures struct {
	Bytes   int64 `json:"bytes"`
	Entries int   `json:"entries"`
	Budget  int64 `json:"budget"`
}

func (s *Service) RoomFigures() RoomFigures {
	figures := RoomFigures{
		ResidentRooms:     s.residentRooms.Load(),
		Connections:       s.connections.Load(),
		AppendBatches:     s.appendFigures.batches.Load(),
		AppendedUpdates:   s.appendFigures.updates.Load(),
		AppendRoundTrips:  s.appendFigures.roundTrips.Load(),
		BatchSizes:        make(map[string]uint64, len(roomAppendBatchSizes)),
		ReadCache:         s.reads.figures(),
		ResidentBytes:     s.residentBytes.Load(),
		LimitCloses:       s.limitCloses.Load(),
		SettlementWakeups: s.settlementWakeups.Load(),
		HoldMs:            s.holdTimings.figures(),
	}
	s.roomSlots.mu.Lock()
	figures.ChargedBytes, figures.LimitBytes = s.roomSlots.charged, s.roomSlots.limit
	s.roomSlots.mu.Unlock()
	s.busy.mu.Lock()
	figures.RefusedPages = s.busy.total
	s.busy.mu.Unlock()
	lower := 1
	for index, upper := range roomAppendBatchSizes {
		label := strconv.Itoa(upper)
		if lower < upper {
			label = strconv.Itoa(lower) + "-" + label
		}
		figures.BatchSizes[label] = s.appendFigures.sizes[index].Load()
		lower = upper + 1
	}
	now := s.roomIdleClock.Now()
	s.rooms.Range(func(key, value any) bool {
		state := value.(*roomState)
		state.mu.Lock()
		if !state.released {
			figures.RoomRecords++
			if state.keptAtLocked(now) && s.unusedLocked(state) && s.srv.GetDoc(key.(string)) != nil {
				figures.KeptRooms++
			}
			pending := int(state.pendingUpdates.Load())
			figures.PendingUpdates += pending
			figures.LargestAppendQueue = max(figures.LargestAppendQueue, pending)
			figures.PendingUpdateBytes += state.queuedBytes
			figures.DurableAppends += state.durableAppends.Load()
		}
		state.mu.Unlock()
		return true
	})
	s.preloads.Range(func(_, _ any) bool {
		figures.Preloads++
		return true
	})
	if s.store != nil && s.store.Pool != nil {
		rooms, roomAppends := s.store.Pool.RoomPoolStats()
		figures.Pools = RoomPoolFigures{RoomAppends: poolFigures(roomAppends), Rooms: poolFigures(rooms)}
	}
	return figures
}

func (s *Service) chargedBytes() int64 {
	s.roomSlots.mu.Lock()
	defer s.roomSlots.mu.Unlock()
	return s.roomSlots.charged
}

func (s *Service) largestAppendQueue() int64 {
	var largest int64
	s.rooms.Range(func(_, value any) bool {
		largest = max(largest, value.(*roomState).pendingUpdates.Load())
		return true
	})
	return largest
}

func poolFigures(stat *pgxpool.Stat) PoolFigures {
	if stat == nil {
		return PoolFigures{}
	}
	return PoolFigures{
		Acquired:          stat.AcquiredConns(),
		Idle:              stat.IdleConns(),
		EmptyAcquires:     stat.EmptyAcquireCount(),
		AcquireDurationNS: stat.AcquireDuration().Nanoseconds(),
	}
}
