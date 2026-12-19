package delivery

import "github.com/sjawhar/envoy/internal/metrics"

// countDeliveryDropsOn has intake count each message it refuses on dropped, as StartIntakes has it.
func countDeliveryDropsOn(intake *Intake, dropped *metrics.Counter) {
	intake.dropped = dropped
}

// countJobDropsOn has jobs count each message it refuses on dropped, as StartIntakes has it.
func countJobDropsOn(jobs *JobIntake, dropped *metrics.Counter) {
	jobs.dropped = dropped
}
