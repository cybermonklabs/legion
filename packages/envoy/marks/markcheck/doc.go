// Package markcheck runs the marks of suspended sessions on three NATS servers: this module's part of
// fan-out and its owner's loop, with a stand-in for each other part: a slice of fan-out, the read service and
// its agents, the role service, and the record of an owner. Each patch in faults breaks one rule, and the test
// that BUILD.bazel names for it must fail.
//
// # What the stand-ins decide themselves
//
// The rules of marks, markstore, markowner and fan-out's marks are the real ones, and so are the loops that apply
// them. These stand here alone, until the parts that own them take their place:
//
//   - the slice: who gets a message, which mailbox is finished once a session replaced another, and what is left of
//     the log and of the copies after a loss;
//   - the read service: when a list is renewed, when a session hands its mail over, and when its presence is stored;
//   - the role service: the time for which a role stays with a session whose mark has ended, and the answers about
//     role mail;
//   - the owner: that an agent runs before its mark ends.
//
// A patch of a file of this package breaks one of those, or the rights in world.go. It proves that the case would
// see such a fault in the real part, and nothing about this module's code.
//
// # Targets
//
// CI refuses a new test whose limit is above 60 seconds. So cases_test and waketime_cases_test run in parts, and
// markcheck_test and waketime_test name all parts of each. A runner that takes no test_suite needs the parts' own
// names: cases_test, cases_test_shard_2 and so on. With --test_filter a part runs every case that matches and not
// only its share, so one part is enough for one family: cases_test with --test_filter=TestLoss. A control repeats
// the environment of its test, which for a test in parts holds LEGION_GO_TARGET_ARG_COUNT too.
//
// # Times
//
// Each time of a part is far shorter than in production, but for what could hide a missed wake. Fan-out judges a mark
// anew with each list and in the comparison of each minute, so no list is renewed and no minute passes within a case
// that does not ask for it. An event that wakes nobody then leaves its agent asleep, and the case fails.
//
// Before a case asserts that nothing happens, it waits until each part has judged what it is about.
//
// # The time of a wake
//
// waketime_test.go measures it with ten times the messages of production's busiest minute, which had 30 a
// second of 1,670 bytes in the mean. It is a measurement, so it runs by hand only. promtool judges the
// repository's hour rule over what fan-out served: the test reads that once a second, and gives it to
// promtool as one sample a minute.
package markcheck
