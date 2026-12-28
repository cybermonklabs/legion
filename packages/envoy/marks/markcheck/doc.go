// Package markcheck runs the marks of suspended sessions on three NATS servers: this module's part of
// fan-out and its owner's loop, with a stand-in for each other part: a slice of fan-out, the read service and
// its agents, the role service, and the record of an owner. A stand-in follows marks and marks/markstore and
// holds no rule of its own. Each patch in faults breaks one rule, and the test that BUILD.bazel names for it
// must fail.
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
// Each time of a part is far shorter than in production, but no list is renewed within a case that does not
// ask for it. Fan-out judges a mark anew with each list, so a renewal would hide a wake that it missed. Its
// comparison of each minute can hide one too, so a case can leave that off.
//
// # The time of a wake
//
// waketime_test.go measures it with ten times the messages of production's busiest minute, which had 30 a
// second of 1,670 bytes in the mean. It is a measurement, so it runs by hand only. promtool judges the
// repository's hour rule over what fan-out served: the test reads that once a second, and gives it to
// promtool as one sample a minute.
package markcheck
