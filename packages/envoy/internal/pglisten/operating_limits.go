package pglisten

import "github.com/sjawhar/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Count("ListenerConnections", ListenerConnections, "Maximum number of listener connections one Dispatch process can hold at once outside the shared Postgres pool in production. The delivery hub and event stream relay hold connections only while they have subscribers."),
	oplimit.Count("ListenerConnections - 1", ListenerConnections-1, "Maximum number of connections that can wait for Postgres notifications at once. The total excludes the connection that sends cursor notifications."),
)
