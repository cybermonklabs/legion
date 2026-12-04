// Package testgate holds the test gate: one per process, which keeps the event readers' and the
// leased passes from running while the test reset hook resets what they read and write. A pass
// enters the gate at its top, before it takes a connection, a lock or a lease (Enter), and the
// reset closes the gate, waits until no pass is inside it, resets, and opens it again. Every
// in-process server of a Go test binary shares the one gate, and each server's reset closes it,
// so the gate counts its closers: it stays closed until each Close has had its Open (Close).
//
// Only the testhooks build has a gate (gate_testhooks.go). The production build has Enter alone
// (gate_nohooks.go), which returns its context and a leave that does nothing, so a production
// pass waits on nothing and nothing in it can close a gate.
package testgate
