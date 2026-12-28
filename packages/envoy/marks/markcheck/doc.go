// Package markcheck runs the marks of suspended sessions on three NATS servers: this module's part of
// fan-out, and a stand-in for each other part, with a slice of fan-out, the read service and its agents,
// the role service, and an owner. A stand-in follows marks and marks/markstore and holds no rule of its
// own. Each patch in faults breaks one rule, and the test that BUILD.bazel names for it must fail.
//
// # Times
//
// Each time of a part is far shorter than in production, but no list is renewed within a case that does not
// ask for it. Fan-out judges a mark anew with each list, so a renewal would hide a wake that it missed. Its
// comparison of each minute can hide one too, so a case can leave that off. The owner's next pass comes
// later after it has written a mark, since a server can be a moment behind that write.
//
// # The time of a wake
//
// waketime_test.go measures it with ten times the messages of production's busiest minute, which had 30 a
// second of 1,670 bytes in the mean. It is a measurement, so it runs by hand only. promtool judges the
// repository's hour rule over what fan-out served: the test reads that once a second, and gives it to
// promtool as one sample a minute.
package markcheck
