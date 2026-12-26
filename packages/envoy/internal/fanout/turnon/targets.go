package turnon

import (
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The scrape jobs the read selects its targets by, each a PodMonitoring's name, which Managed
// Prometheus gives each target as its job: the hub names each PodMonitoring after its workload, and
// each workload after the hub's release (packages/envoy/infra/gcp), so a stack's jobs follow from
// its release and the read holds no stack's names.

// FanoutJob is fan-out's scrape job on the hub of release, also its Deployment's name.
func FanoutJob(release string) string { return release + "-fanout" }

// RolesJob is the role service's scrape job on the hub of release.
func RolesJob(release string) string { return release + "-roles" }

// ListenerJobs are the scrape jobs of the hub's listeners on the hub of release: the listener the
// hub renders beside its servers (infra/gcp's clusteredHubListenerName).
func ListenerJobs(release string) []string { return []string{release + "-listener"} }

// The series of the other services the read judges: the role service's readiness for marks and
// count of legacy-route roles (INFRA-7055's turn-on conditions), and each listener's private mark
// families.
const (
	RolesReadySeries      = "envoy_roles_marks_reader_ready"
	RolesLegacySeries     = "envoy_roles_legacy_path_roles"
	ListenerPrivateSeries = "envoy_listener_mark_families_private"
)

// The series of component 7 that INFRA-8633's fan-out serves beside fan-out's own mark series.
const (
	StandingMarksSeries     = "envoy_fanout_standing_marks"
	StandingMarkOldestAge   = "envoy_fanout_standing_mark_oldest_age_seconds"
	PartitionLagSeries      = "envoy_fanout_partition_lag_seconds"
	partitionLabel          = "partition"
	instanceLabel           = "instance"
	jobLabel                = "job"
	verificationVerified    = "VERIFIED"
	verificationUnspecified = "VERIFICATION_STATUS_UNSPECIFIED"
)

// ReplicaSeries are the series of component 7 each fan-out replica serves whatever partitions it
// runs.
func ReplicaSeries() []string {
	return []string{
		StandingMarksSeries,
		StandingMarkOldestAge,
		service.CopyUnhandledAgeSeries,
		service.CopyAgeReadsPendingSeries,
		service.RestoredUntouchedSeries,
		service.StartGuardFailingSeries,
		service.MarksOnObjectSeries,
		service.PartitionsConfiguredSeries,
	}
}

// PartitionSeries are the series of component 7 a replica serves for each partition it runs, by
// the label partition, so every partition below the count has them from one replica or another.
func PartitionSeries() []string {
	return []string{
		PartitionLagSeries,
		service.EndsLagSeries,
		service.HeldSessionsSeries,
		service.ReconcileHeldSeries,
	}
}

// PolicyNames are the display names of the alert policies the read requires: the five rules of
// delivery.rules.yaml that the owner marks answers, as alertrules renders their alert names, and
// INFRA-8633's envoy-fanout-target-down.
func PolicyNames() []string {
	return []string{
		"envoy_marks_copy_unhandled_hour",
		"envoy_marks_restored_untouched",
		"envoy_marks_reconcile_held",
		"envoy_marks_guard_failing",
		"envoy_marks_fanout_lag",
		FanoutTargetDownPolicy,
	}
}

// OwnerServesRules are the rules an owner's Deployment declares it serves, its owner-serves label
// (Inputs.OwnerServesLabel) joining them with dots.
func OwnerServesRules() []string { return []string{"restore-last-intent", "lane-reader", "owner-lane"} }

// FanoutTargetDownPolicy is INFRA-8633's alert policy on a fan-out target that stops answering its
// scrape, which the read requires beside the rules file's.
const FanoutTargetDownPolicy = "envoy-fanout-target-down"

// The streams the read reads.
const (
	marksStream         = "KV_" + native.MarksBucket
	endsStream          = "KV_" + native.EndsBucket
	fanoutStream        = "KV_" + native.FanoutBucket
	notificationsStream = "ENVOY_NOTIFICATIONS"
)
