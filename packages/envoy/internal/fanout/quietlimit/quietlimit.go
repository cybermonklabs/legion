// Package quietlimit says how many quiet copies one fan-out process may have open. The first copy after
// a pause makes a server look for the newest number under its subject, which is slow for the whole mailbox
// stream on a build that does not keep that number in memory.
package quietlimit

import "github.com/cybermonklabs/legion/packages/envoy/natsversion"

const (
	// Setting names the environment variable with the limit that an operator allows.
	Setting = "ENVOY_FANOUT_QUIET_COPIES"
	// Gauge names the metric with the limit that a process keeps to.
	Gauge = "envoy_fanout_quiet_copies_limit"
	// SettingGauge names the metric with the limit that the operator allows.
	SettingGauge = "envoy_fanout_quiet_copies_setting"
	// Member is what a hub build's mark names when the build keeps each subject's newest number in memory,
	// also for the condition of a copy.
	Member = "newest-number-in-memory"
)

// InForce is the limit that a process connected to build keeps to under rule: the setting on a build with
// Member, and one on any other. Held is whether the build keeps the limit below the setting, which is an
// alarm. A process sees the build of its own server alone, so it asks again at each new connection.
func InForce(setting int, rule natsversion.HubRule, build natsversion.HubBuild) (limit int, held bool) {
	if setting <= 1 || rule.Carries(build, Member) {
		return setting, false
	}
	return 1, true
}
