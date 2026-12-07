package main

// callerTable gives each caller of a request helper its recovery, one row for each function and
// helper it calls, keyed by Package, Function and Helper, so that a call that moves keeps its row.
// TestEveryCallerOfTheRequestHelperHasItsRecovery holds it to census -callers. It is a Go slice in
// a file of its own so that an overlay can put another table in its place at the base. A call
// that a request helper makes inside another one is the helper's own and has no row. It holds no
// row yet: each caller of main's helpers fails the test until its row names its recovery.
var callerTable = []callerRow{}
