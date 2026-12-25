// Package record runs a Go test binary under strace and reduces the trace to what each test
// function and subtest used: the files and directories it looked for, found or not, the
// environment of its process and the servers it connected to.
//
// strace follows every process of the run from the binary's first instruction, and stops it only
// at the calls a record needs, through a seccomp filter: the calls that name a file, start a
// process or thread or a new program, connect, bind, or name a socket's own address (which shows
// the port a listener got), and without Options.Marks also write, for the test-status lines.
// -y names the path behind each descriptor, execve's environment prints in full, and -I 3 keeps
// strace tracing through the TERM a deadline sends, so the test ends as it would without strace.
// A call whose thread exit_group or a kill ended while strace held it stopped never returned: the
// record keeps it as a look at its path with no result, and drops one strace could no longer
// name (???), which did nothing a record could name.
//
// A test binary that Legion's rules_go patch builds marks each top-level test when
// TESTKEYS_MARKS=1: it stats /.testkeys-mark/run/<test> as the test starts and
// /.testkeys-mark/end/<test> after its subtests and cleanups end, so a run with Options.Marks
// traces no write. Its test process is the first process to stat a start marker, and a subtest
// takes its top-level test's record. Any other binary runs with -test.v=test2json, and its test
// process is the first process to print a framed test start. The processes that started the
// test process, such as rules_go's converter or a harness that copies the tree first, run it,
// and what they and the other processes they start do belongs to the run as a whole; a process
// the test process starts that marks or prints starts of its own runs its own tests. What the
// test process does, it does for the tests that run then and run no subtest of their own; tests
// that run in parallel share it. A process the test process starts belongs to the tests that ran
// when it started, and one started before any test, such as a server TestMain starts, belongs to
// the run as a whole, whose record joins every test's. A test's record holds its own, its
// subtests', its ancestors' own and the run's. Without framing a subtest's end prints only with
// its parent's, so a subtest then takes its whole top-level test's record.
//
// A record leaves out the kernel's views (/proc, /sys, /dev), the directories a Bazel test action
// has to itself (scratch), the paths the run wrote before it read them, and the binary under
// test, whose code the static key covers. A path the run first found absent is recorded absent;
// one the run changed after a test found it is unknown, and so is the record. A test that looks
// at a path another test wrote, outside the run's scratch and temporary directories, can depend
// on whether that test ran first, so every record of the run is incomplete then. In those
// directories the run keeps its own state, such as the store of a server its tests share, which
// one test's work writes and another's reads with no file of the test tree between them. A key
// covers what its test reaches, not what other tests leave behind, so shared state does not
// enter any key. Known limit: the full run of main after a merge runs all tests together, so a
// changed test that breaks an unchanged one through leftover state shows there, not on the pull
// request. A connection to an address no process of the run listens on is to a server outside
// it, which only a declared image can name.
//
// A Go process reads its environment from memory, so strace sees no read of it: a record holds
// the test process's whole environment, by the hash of each value, but for RunVars. A value is
// hashed with each absolute path in it, alone or in a list, named as the record names paths, and
// a path in a scratch directory by that directory's variable, since its name changes each run.
// A record whose environment strace did not print in full is incomplete.
package record
