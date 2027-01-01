// Package fanouttest is test support for fan-out: the pace rig of three nats-server processes of
// the hub's build, the staging of a past day of the notification log into one replay file, the
// loader that writes a replay into the rig's log, the fixtures that stand in for a session's stored
// list entry and for the judge of what a session may see, and the harness that measures one replica
// owning every slice.
// No production package imports it.
package fanouttest
