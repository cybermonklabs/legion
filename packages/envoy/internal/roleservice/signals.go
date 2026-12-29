package roleservice

import (
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	endedByReceipt = "receipt"
	endedByRefusal = "refusal"
	endedByAge     = "age"
)

var sideNames = []string{SideMissing: "missing", SideMoving: "moving", SideListener: "listener", SideService: "service"}

// Signals are what the engines of one process share: the series of the role service, and when one of them
// last cleaned up.
type Signals struct {
	tidied                  atomic.Int64
	wholePass, marksRead    *metrics.FloatGauge
	unreadable, unmarked    *metrics.FloatGauge
	oldest, suspended, live *metrics.FloatGauge
	clock                   *metrics.FloatGauge
	groupsWhole             *metrics.FloatGauge
	side, back              *metrics.FixedGauge
	owners                  []string
	passedOver, ended       *metrics.FixedCounter
	unreadableRecords       *metrics.FixedCounter
	foreign, unplaced       *metrics.FixedCounter
}

// NewSignals registers the series. A process calls it once. owners are those that set suspend marks here.
func NewSignals(registry *metrics.Registry, owners ...string) *Signals {
	return &Signals{
		owners: owners,
		back: registry.NewFixedGauge("envoy_role_service_roles_held_back",
			"Held roles that no soft claim can take since the marks of the holder's owner are not complete, in the last minute pass",
			metrics.Label{Name: "owner", Values: owners}),
		wholePass: registry.NewFloatGauge("envoy_role_service_pass_completed_timestamp_seconds",
			"When this replica's last whole minute pass ended, 0 before the first one"),
		marksRead: registry.NewFloatGauge("envoy_role_service_marks_read",
			"1 if this replica's last read of the suspend marks worked, else 0"),
		unmarked: registry.NewFloatGauge("envoy_role_service_answers_without_mark",
			"Answers in the last minute pass whose suspend mark is not there and is not known to be over"),
		unreadable: registry.NewFloatGauge("envoy_role_service_unreadable_copies",
			"Unread role messages that the last minute pass could not read"),
		oldest: registry.NewFloatGauge("envoy_role_service_oldest_unread_seconds",
			"Age of the oldest unread role message in the last minute pass, 0 for none"),
		suspended: registry.NewFloatGauge("envoy_role_service_suspended_oldest_unread_seconds",
			"Age of the oldest unread role message that a suspended agent may see, as far as anybody can say, in the last minute pass, 0 for none"),
		live: registry.NewFloatGauge("envoy_role_service_live_oldest_unread_seconds",
			"Age of the oldest unread role message that a live holder may see in the last minute pass, 0 for none"),
		clock: registry.NewFloatGauge("envoy_role_service_clock_difference_seconds",
			"How far this replica's clock and the store's were apart in the last minute pass"),
		groupsWhole: registry.NewFloatGauge("envoy_role_service_group_records_whole",
			"1 if both stores held the same records of the groups after this replica's last minute pass, else 0"),
		side: registry.NewFixedGauge("envoy_role_service_group_side",
			"1 for the side that the record of a group names in the last minute pass, missing for no record",
			metrics.Label{Name: "group", Values: []string{"small", "rest"}}, metrics.Label{Name: "side", Values: sideNames}),
		passedOver: registry.NewFixedCounter("envoy_role_service_copies_passed_over_total",
			"Copies that a page left out because they could not be read, counted again at each page"),
		ended: registry.NewFixedCounter("envoy_role_service_messages_ended_total",
			"Role messages that ended, by receipt, by refusal of the holder, or by age", metrics.Label{
				Name: "how", Values: []string{endedByReceipt, endedByRefusal, endedByAge},
			}),
		foreign: registry.NewFixedCounter("envoy_role_service_foreign_messages_total",
			"Messages that are none of the service's: replaced by the last good value of a record, or deleted from a mailbox"),
		unplaced: registry.NewFixedCounter("envoy_role_service_unplaced_messages_total",
			"Role messages that were stored though their projects cannot be read, so that nobody gets them"),
		unreadableRecords: registry.NewFixedCounter("envoy_role_service_unreadable_records_total",
			"Reads of a record that the store cannot return, of which no good value is left, or that this release cannot decode, of a lease that is older than one that was seen, and of a group's record that nobody may follow or that a store had lost"),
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

// UnreadableRecord counts a read of a record that the store cannot return, of which no good value is left,
// or that this release cannot decode. The log names the record. Without Signals it counts nothing.
func (s *Signals) UnreadableRecord() {
	if s != nil {
		s.unreadableRecords.Inc()
	}
}

func (s *Signals) tidyIsDue(now time.Time) bool {
	last := s.tidied.Load()
	return now.Sub(time.Unix(0, last)) >= tidyEvery && s.tidied.CompareAndSwap(last, now.UnixNano())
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

func (s *Signals) heldBack(marks AllMarks, held []rolelease.Lease, suspended []markedRole) {
	holders := map[rolelease.Role]rolelease.Holder{}
	for _, r := range suspended {
		holders[r.role] = r.holder
	}
	for _, lease := range held {
		if h := lease.Holder; h != nil {
			holders[lease.Role] = *h
		}
	}
	roles := map[string]int{}
	for _, h := range holders {
		if _, read := marks.Marks[markOf(h)]; !read {
			roles[h.Owner]++
		}
	}
	for _, owner := range s.owners {
		back := 0
		if slices.Contains(marks.Incomplete, owner) {
			back = roles[owner]
		}
		s.back.Set(float64(back), owner)
	}
}

func unixSeconds(at time.Time) float64 { return float64(at.UnixMilli()) / 1000 }
