// Command dispatch-seed is no file of the server, which the rule reads.
package main

const lock = "select pg_advisory_xact_lock(42)" // allowed: outside internal/dispatch and cmd/dispatch

func main() { _ = lock }
