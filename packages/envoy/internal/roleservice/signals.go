package roleservice

import (
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	endedByReceipt = "receipt"
	endedByRefusal = "refusal"
	endedByAge     = "age"
)

var sideNames = []string{SideMissing: "missing", SideMoving: "moving", SideListener: "listener", SideService: "service"}

// Signals are what the engines of one process share: the series of the role service, when one of them last
// cleaned up, and the gap of each role that one of them last told its holder of.
type Signals struct {
	tidied                atomic.Int64
	told                  toldGaps
	wholePass, unreadable *metrics.FloatGauge
	oldest, live          *metrics.FloatGauge
	clock, groupStores    *metrics.FloatGauge
	side                  *metrics.FixedGauge
	passedOver, ended     *metrics.FixedCounter
	unreadableRecords     *metrics.FixedCounter
	foreign, unplaced     *metrics.FixedCounter
}

// NewSignals registers the series. A process calls it once.
func NewSignals(registry *metrics.Registry) *Signals {
	return &Signals{
		told: toldGaps{of: map[rolelease.Role]time.Time{}},
		wholePass: registry.NewFloatGauge("envoy_role_service_pass_completed_timestamp_seconds",
			"When this replica's last whole minute pass ended, 0 before the first one"),
		unreadable: registry.NewFloatGauge("envoy_role_service_unreadable_copies",
			"Unread role messages that the last minute pass could not read"),
		oldest: registry.NewFloatGauge("envoy_role_service_oldest_unread_seconds",
			"Age of the oldest unread role message in the last minute pass, 0 for none"),
		live: registry.NewFloatGauge("envoy_role_service_live_oldest_unread_seconds",
			"Age of the oldest unread role message that a live holder may see in the last minute pass, 0 for none"),
		clock: registry.NewFloatGauge("envoy_role_service_clock_difference_seconds",
			"How far this replica's clock and the store's were apart in the last minute pass"),
		groupStores: registry.NewFloatGauge("envoy_role_service_group_stores_differ",
			"1 while the two stores of the groups' records do not hold the same good record of each group, or nobody serves a group"),
		side: registry.NewFixedGauge("envoy_role_service_group_side",
			"1 for the side that the record of a group names in the last minute pass, missing for no record that counts",
			metrics.Label{Name: "group", Values: []string{"small", "rest"}}, metrics.Label{Name: "side", Values: sideNames}),
		passedOver: registry.NewFixedCounter("envoy_role_service_copies_passed_over_total",
			"Copies that a page left out because they could not be read, counted again at each page"),
		ended: registry.NewFixedCounter("envoy_role_service_messages_ended_total",
			"Role messages that ended, by receipt, by refusal of the holder, or by age, each counted by the call that deleted it", metrics.Label{
				Name: "how", Values: []string{endedByReceipt, endedByRefusal, endedByAge},
			}),
		foreign: registry.NewFixedCounter("envoy_role_service_foreign_messages_total",
			"Messages that are none of the service's: replaced by the last good value of a record, or deleted from a mailbox"),
		unplaced: registry.NewFixedCounter("envoy_role_service_unplaced_messages_total",
			"Role messages that were stored though their projects cannot be read, so that nobody gets them"),
		unreadableRecords: registry.NewFixedCounter("envoy_role_service_unreadable_records_total",
			"Reads of a record that the store cannot return, of which no good value is left, or that this release cannot decode, and of a lease that is older than one that was seen, or of a group's record with a lower number than one that was read"),
	}
}

// Foreign counts a message that none of the service's programs stored, once the last good value of its
// record stands again or once it is deleted from its mailbox. The log names the record. Without Signals it
// counts nothing.
func (s *Signals) Foreign() {
	if s != nil {
		s.foreign.Inc()
	}
}

// UnreadableRecord counts a read of a record that the store cannot return, of which no good value is left, or
// that this release cannot decode, one of a lease that is older than one that was seen, and one of a group's record
// with a lower number than one that was read. The log names the record. Without Signals it counts nothing.
func (s *Signals) UnreadableRecord() {
	if s != nil {
		s.unreadableRecords.Inc()
	}
}

// GroupStoresDiffer notes whether the two stores of the groups' records say the same. The log names the store,
// the record and why. Without Signals it notes nothing.
func (s *Signals) GroupStoresDiffer(differ bool) {
	if s == nil {
		return
	}
	value := 0.0
	if differ {
		value = 1
	}
	s.groupStores.Set(value)
}

func (s *Signals) tidyIsDue(now time.Time) bool {
	last := s.tidied.Load()
	return now.Sub(time.Unix(0, last)) >= tidyEvery && s.tidied.CompareAndSwap(last, now.UnixNano())
}

type toldGaps struct {
	sync.Mutex
	of map[rolelease.Role]time.Time
}

func (s *Signals) gapTold(role rolelease.Role) time.Time {
	if s == nil {
		return time.Time{}
	}
	s.told.Lock()
	defer s.told.Unlock()
	return s.told.of[role]
}

func (s *Signals) tellsGap(role rolelease.Role, gap, now time.Time) {
	if s == nil {
		return
	}
	s.told.Lock()
	defer s.told.Unlock()
	maps.DeleteFunc(s.told.of, func(_ rolelease.Role, at time.Time) bool { return now.Sub(at) >= rolelease.CopyAge })
	s.told.of[role] = gap
}

func (s *Signals) endedBy(end rolemailbox.End) {
	if s == nil {
		return
	}
	how := endedByRefusal
	switch {
	case end.Confirmed:
		how = endedByReceipt
	case end.Expired:
		how = endedByAge
	}
	s.ended.Inc(how)
}

func (s *Signals) sideOf(group string, side Side) {
	for other, name := range sideNames {
		value := 0.0
		if Side(other) == side {
			value = 1
		}
		s.side.Set(value, group, name)
	}
}

func unixSeconds(at time.Time) float64 { return float64(at.UnixMilli()) / 1000 }
