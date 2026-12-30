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
//   - the slice, too: that each answer is written on its revision, and that a handover tells the slice of the last
//     session of its chain;
//   - the read service: when a list is renewed, when a session hands its mail over, when its presence is stored, and
//     that an end counts for its own sign-in alone;
//   - the role service: the time for which a role stays with a session whose mark has ended, and the answers about
//     role mail;
//   - the owner: that an agent runs before its mark ends.
//
// A patch of a file of this package breaks one of those, or something that the cases themselves rest on: the rights, the load
// or a store's first number in world.go, or in case.go what an owner waits for before it is turned off. It proves that the
// case would see such a fault in the real part, and nothing about this module's code.
//
// The logins of the owners and of the tool that ends marks are stand-ins too. Each has the rights that its part is to have
// in production, and hears the replies to its own requests alone. The operator's command and the search for the mark at which
// a reader stands still run under the tool's: it reads the store of marks at its leader, writes there, and reaches no answer
// and no reader. The server cannot hold it to writing ends alone. So no case here proves the rights of a production login.
//
// # Targets
//
// operator_cases_test holds each case that calls the operator's program. That program takes longer to build than all else
// here, and each control builds again what its patch reaches. So no other test has it, and no control of another test.
//
// CI refuses a new test whose limit is above 60 seconds. So cases_test and waketime_cases_test run in parts. markcheck_test
// names every target that CI runs, and waketime_test names those and the parts of waketime_cases_test. A runner that takes no test_suite needs the parts' own
// names: cases_test, cases_test_shard_2 and so on. With --test_filter a part runs every case that matches and not
// only its share, so it is for one case or a few: all of TestLoss, or both cases of waketime_cases_test, take one part
// to its limit. A control repeats the environment of its test, which for a test in parts holds
// LEGION_GO_TARGET_ARG_COUNT too.
//
// A control waits until its limit for what its fault keeps from coming, so the limit is what it costs. Each in _LIMITS is
// twice the time that its case takes on four processors, and 20 seconds at least.
//
// # Times
//
// Each time of a part is far shorter than in production, but for what could hide a missed wake. Fan-out judges a mark
// anew with each list, in the comparison of each minute, and when it reads the mark again every ten minutes. So no list
// is renewed and no minute passes within a case that does not ask for it, and the ten minutes pass at the full size
// alone. An event that wakes nobody then leaves its agent asleep, and the case fails.
//
// Before a case asserts that nothing happens, it waits until each part has judged what it is about.
//
// # The time of a wake
//
// waketime_test.go measures it beside 290 and beside 700 messages a second of 3,250 bytes: ten times production's
// busiest hour and its busiest two minutes. That rate counts the messages that the servers have confirmed, from before the
// first wake is sent until the last one is heard. The case fails where it falls short by more than a twentieth. It is a
// measurement, so it runs by hand only. promtool judges the repository's hour rule over what fan-out served: the test
// reads that once a second, and gives it to promtool as one sample a minute.
//
// The slice copies one message after the other, and each copy waits for two writes on a majority of the servers. That is
// close to the busiest rate on a slow machine. So at the full size alone a slice that has fallen behind copies up to 32
// messages side by side, each to another session, and passes them once it has copied them all.
package markcheck
