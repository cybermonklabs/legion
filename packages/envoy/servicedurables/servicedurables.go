// Package servicedurables names the fixed values of the `durable` label of the service-durable
// series (docs/architecture.md, "Service durables"): one value for each durable, or each form of
// durable name, that a program makes on the notification stream, and `other` for every other
// service durable. A name that holds a key counts under its form with the key left out, so no
// value holds a machine id or a project key and a new machine or project adds no series.
//
// The package is public and imports no package of this module, so the programs that make these durables in other
// modules (the Legion daemon, packages/daemon/internal/intake) hold their names to it in their own
// tests. Which consumer of the stream is a service durable at all, and so takes a value here, is
// internal/bus's IsServiceDurable: a session's consumer, a passed-over counter, an operator's
// ephemeral consumer and the census are not. The name a value is taken of is the durable's logical
// name (internal/bus's ServiceDurableOf), never a fresh physical name's random suffix.
package servicedurables

import (
	"slices"
	"strings"
)

// values is the list Values answers, in the order docs/architecture.md lists it, other last.
var values = []string{
	deliveryEvents,
	deliveryJobs,
	legionStateEvents,
	listener,
	legionGoDispatch,
	legionGoGitHub,
	legionGoWake,
	ossvFindBuilder,
	clickHouseNotifications,
	other,
}

const (
	// Dispatch's three durables (internal/bus's DispatchDeliveryDurable, DispatchJobDurable and
	// DispatchLegionStateDurable), each one name.
	deliveryEvents    = "delivery-events"
	deliveryJobs      = "delivery-jobs"
	legionStateEvents = "legion-state-events"
	// listener is every listener's machine durable, listener-<machine id> (internal/bus's
	// ListenerDurable).
	listener = "listener"
	// The Legion daemon's durables of each project, legion-go-<project>-<form>.
	legionGoDispatch = "legion-go-dispatch"
	legionGoGitHub   = "legion-go-github"
	legionGoWake     = "legion-go-wake"
	// ossvFindBuilder is the OSS Verify Job's one durable (natsgrant.OSSVFindDurable).
	ossvFindBuilder = "ossv-find-builder"
	// clickHouseNotifications is ClickHouse's durable, which a listener's start creates (internal/bus's
	// ClickHouseDurable).
	clickHouseNotifications = "clickhouse-notifications"
	// other is every service durable outside the list, the list's fixed fallback, which the
	// metrics package's fixed labels name Other.
	other = "other"
)

// The prefixes of the names that hold a key: a listener's machine id, and a daemon's project.
const (
	listenerPrefix = "listener-"
	legionGoPrefix = "legion-go-"
)

// legionGoForms are the daemon's durable forms, legion-go-<project><suffix>, each with its value.
var legionGoForms = []struct{ suffix, value string }{
	{"-dispatch", legionGoDispatch},
	{"-github", legionGoGitHub},
	{"-wake", legionGoWake},
}

// Values is every value of the `durable` label, in the order docs/architecture.md lists them
// between its service-durable-values markers, other last. Each call answers a list of its own.
func Values() []string {
	return slices.Clone(values)
}

// Label is the value of the durable name among Values: Dispatch's three durables, the OSS Verify
// Job's and ClickHouse's under their own names, a listener's machine durable listener-<machine id> under
// listener, a daemon's legion-go-<project>-dispatch, -github and -wake under their form with the
// project left out, and every other name under other. A name whose key is empty is no name of a
// form, and is other, as a daemon's legion-go-<project>-dispatch-server, a durable older daemons
// made, is.
func Label(name string) string {
	switch name {
	case deliveryEvents, deliveryJobs, legionStateEvents, ossvFindBuilder, clickHouseNotifications:
		return name
	}
	if machine, ok := strings.CutPrefix(name, listenerPrefix); ok && machine != "" {
		return listener
	}
	if rest, ok := strings.CutPrefix(name, legionGoPrefix); ok {
		for _, form := range legionGoForms {
			if project, ok := strings.CutSuffix(rest, form.suffix); ok && project != "" {
				return form.value
			}
		}
	}
	return other
}
