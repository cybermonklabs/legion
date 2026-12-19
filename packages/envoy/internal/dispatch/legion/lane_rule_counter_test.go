package legion

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
)

// countLegionDropsOn has in count each message it refuses on the process's counter of refused lane
// messages, registered on registry, as StartIntake has it.
func countLegionDropsOn(in *Intake, registry *metrics.Registry) {
	in.dropped = delivery.RegisterNotificationDropped(registry)
}
