package events

import "time"

// GroupTimes is what the deliveries of one DeliveryGroup came to, each timed as LiveDeliveryMetric
// times it. TimedIDs names the Timed deliveries' events, each timed from its commit time. Slowest is the
// slowest of those alone, so it is no maximum of a group with others. Unstamped names the events whose
// commit time did not come, those that LiveDeliveryMetric times from created_at among them, and
// BeforeCommit those that UntimedBeforeCommit counts. BeforeCommitGap is the largest magnitude of those
// deliveries' negative durations. A replay (UntimedReplay) is in none of them.
type GroupTimes struct {
	Timed           int
	TimedIDs        []int64
	Slowest         time.Duration
	SlowestID       int64
	Unstamped       []int64
	BeforeCommit    []int64
	BeforeCommitGap time.Duration
}

// DeliveryGroup is deliveries that are reported together once each has its event's commit time or was
// given up on. A nil DeliveryGroup, a nil LiveDelivery's, times and reports nothing.
type DeliveryGroup struct {
	delivery *LiveDelivery
	waiting  int
	times    GroupTimes
	report   func(GroupTimes)
}

// Group returns an empty group of d's deliveries.
func (d *LiveDelivery) Group() *DeliveryGroup {
	if d == nil {
		return nil
	}
	return &DeliveryGroup{delivery: d}
}

// Delivered is LiveDelivery.Delivered for a delivery of the group.
func (g *DeliveryGroup) Delivered(path DeliveryPath, id int64, created, subscribed, at time.Time) {
	if g == nil {
		return
	}
	g.delivery.mu.Lock()
	defer g.delivery.mu.Unlock()
	g.waiting++
	g.delivery.deliveredLocked(liveDelivery{path: path, id: id, created: created, subscribed: subscribed, at: at, group: g})
}

// Then has report called once with what the group's deliveries came to, and returns without waiting
// for it. Run or SendLast calls it, under no lock, so a slow report holds up neither the caller nor the
// Postgres listener. The caller adds no delivery after Then. Then answers false, and report is never
// called, for a nil group and where as many groups as LiveDelivery holds are unreported.
func (g *DeliveryGroup) Then(report func(GroupTimes)) bool {
	if g == nil {
		return false
	}
	d := g.delivery
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.groups == d.bound {
		return false
	}
	d.groups++
	g.report = report
	if g.waiting == 0 {
		d.finished = append(d.finished, g)
	}
	return true
}

func (d *LiveDelivery) answeredLocked(group *DeliveryGroup) {
	group.waiting--
	if group.waiting == 0 && group.report != nil {
		d.finished = append(d.finished, group)
	}
}

func (d *LiveDelivery) reportFinished() {
	d.mu.Lock()
	finished := d.finished
	d.finished = nil
	d.groups -= len(finished)
	d.mu.Unlock()
	for _, group := range finished {
		group.report(group.times)
	}
}
