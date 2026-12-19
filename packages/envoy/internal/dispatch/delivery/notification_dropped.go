package delivery

import (
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/laneaccept"
)

// The reader label of each of this package's readers of a lane laneaccept covers, on
// envoy_notification_dropped_total: the GitHub intake (Intake) and the job intake (JobIntake).
const (
	readerDelivery = "dispatch_delivery"
	readerJob      = "dispatch_job"
)

// RegisterNotificationDropped registers on registry the process's one count of the messages its
// readers of Dispatch's, GitHub's and the Legion state lane refused by the lane rule
// (laneaccept.Notification), envoy_notification_dropped_total{reader,reason}, and answers it. A nil
// registry registers nothing and answers nil, which counts nothing (metrics.Counter.Add).
func RegisterNotificationDropped(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter("envoy_notification_dropped_total",
		"Messages a reader of Dispatch's, GitHub's or the Legion state lane acknowledged without applying, since the lane's publisher did not publish them, by reader and reason")
}

// CountNotificationDropped counts on dropped one message reader refused for reason.
func CountNotificationDropped(dropped *metrics.Counter, reader string, reason laneaccept.Reason) {
	dropped.Inc([2]string{"reader", reader}, [2]string{"reason", string(reason)})
}
