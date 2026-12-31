# gotests

The plug-in for Go tests of the incremental engine.
`go doc -cmd ./incremental/gotests`, from `tools/`, says what it does and how to run it.

## A new version of Go

A test can ask the Go runtime where a call stands, what is on a stack, how much memory was used or how many processors there are.
The recorded test binary runs on a changed copy of the runtime that says so (`asked.go`).
That holds only for a runtime that somebody has read, so with any other one no test is kept, and the plug-in names the version or the file that it does not know.

A version may keep tests after these steps, also where only the last number changed:

1. Compare each file that `asked/go1.27.txt` names with the same file of the new version.
   For each function in `told` (`asked.go`), check that everything which gives the same answer still goes through it.
2. Look for new ways to such an answer, in `runtime` and the packages below it and in `syscall`.
   For a version such as 1.28, `api/go1.28.txt` in Go's own directory lists every new name.
   Add each new way to `TestEachWayToAskTheRuntimeIsTold`, and to `told` where nothing there reports it.
   The number of the machine's processors (`numCPUStartup`) needs the same care: name each file that uses it in the list, and report each way in which a test can see it.
   Look for new ways to the variables of the process too, and add them to `TestInAnotherCheckoutEachTestRunsThatCanKnowWhereItIs`.
3. Write the list again, from the `src` directory of the new version: `sha256sum` of the same files, in the same order.
   For a version such as 1.28, change `knownGo` as well, and the name of the list.
4. Run the tests with the new version as the `go` command.
   These seven decide:

   ```sh
   go test -count=1 -run 'TestEachWayToAskTheRuntimeIsTold|TestATestThatAsksWhereACallStandsRestsOnThatPlaceAlone|TestOnlyATestThatCanSeeTheProcessorsOfTheMachineAsksForThem|TestWithOneLineOfTheRuntimeChangedNoTestIsKept|TestEachFileOfTheRuntimeThatUsesTheProcessorsOfTheMachineIsKnown|TestInAnotherCheckout' ./incremental/gotests
   ```

The list is of one version.
While two are in use, the one that is not in it runs every test.

## Code of C in a test binary

No recorder sees C code count the processors, and nothing tells it to the plug-in.
So every test of a binary that holds C code from outside Go's own packages rests on the number of the machine's processors, and is kept only on a machine of the same size.
The race detector is C code too.
The C code of Go's own packages (`net`, `os/user`, `runtime/cgo`) counts nothing; read it for that when the version of Go changes.

A constructor of C code runs before Go does, and the engine leaves out what is read so early, because at that point it takes each look at the program for the start of the program itself.
The plug-in therefore looks in the binary for constructors and for libraries other than the C library's (`native.go`).
Where it finds one, none of the binary's tests is kept, and the reason names it.
The C compiler's own `frame_dummy` does not count.
That function is known by its symbol, so a binary without symbols that has a constructor list is not kept either.

A test whose package compiles C code of the repository itself is never kept, because the analysis follows Go code alone.

### The compiler

The go command knows a C compiler only by the version that it says, and it looks at no header outside a module.
So how a binary with C code is built also says which programs the compiler is made of and which headers it reads, all by their content (`compiler.go`).
The files that the C linker adds count in the same way: where a program starts (`crt1.o` and the like), the libraries that come with the compiler and with C's own library, and a file `libgcc_s.so.1` in the directory where the go command runs, which the linker takes first.
When one of them changes, each test of such a binary runs.

The go command's cache can still hold what another compiler of the same version made.
Where the plug-in finds that, it adds a define that no code reads, `GOTESTS_COMPILER_<digest>` in `CGO_CPPFLAGS`, and the go command compiles all C code of the binary again.
In every other build there is no such define, so the objects are those of `go test`.
What another build put into the cache counts as right, as it does for `go test`: after a compiler is replaced by another one that says the same version, an object of the old one stays in use until `go clean -cache`.

A compiler that is a script makes each test of such a binary run each time, and the plug-in names the script: what a script runs and reads stands in its text alone.
A program that starts the compiler, as `ccache` does, is followed to the one that it starts.
If there is a third program between the two, nobody sees it, and a change of that program alone keeps the tests.

## What a binary takes from other directories

**Go's own tree, and the modules in the cache.** Their version says what is in them only as long as nobody edits them where they lie.
`go test` sees such an edit, so each test rests on the content of the directories there from which its binary takes something (`imported.go`): its packages, what they embed and include, and Go's programs and headers.
The plug-in reads all of it once, and after that it looks only at what the file system says of each file.
With `-keep` it remembers the result between runs.
The `go.mod` files in the cache are compared with `go.sum` alone (`sums.go`): the go command refuses to build where one of them is another.
If one of these directories changes during a recorded run, no test that ran from a binary with it is kept from that run.
A prepared binary says nothing of this: there, whoever prepares it has to hold Go and the modules fixed.

**The test files of a package that a test only imports.** The go command does not compile them, but it reads each of them as far as its imports, and builds nothing that imports the package where it can't take one of them in: a file that is no Go, another package name, a broken constraint, or C in a test.
So an analysis rests on the package name and the constraints of these files, and on the whole file where the go command refuses it (`heads.go`).
What such a file imports, and what comes after that, starts nothing in the packages that import this one.

**A `vendor` directory.** Outside a workspace the go command takes all modules from there as soon as there is one, whatever is in it. So an analysis also rests on whether it is there.

## A test that takes another way each time

A test that goes by the clock, by chance or by which goroutine is first does not use the same code in each run.
It rests on what its last 10 runs used besides the newest one (`earlierRuns`), so an edit of what only an earlier run used makes it run.
After a step back to an earlier state of the project it can run once more than its own files ask for: the record of that state may not know what a later run used.
A way that none of these runs took is not known, and an edit there keeps the test.

## A test that starts the go command

Each go command counts itself in files that all go commands of the user share.
Under this plug-in it does so in a directory of the test (`TEST_TELEMETRY_DIR`), so these counts are no input of the test.
A test that reads the user's own counts still runs when they change.
Two things are different for such a test than under `go test`:

- `go env GOTELEMETRYDIR` names that directory, and `go env GOTELEMETRY` says `local` whatever the user chose.
- A go command that gets an environment without that variable counts in the user's files, and the test then runs each time.

What `go build` finds or puts into the build cache (`GOCACHE`) is no input of the test: it is another file after each link and on each machine, and changes only how long the test takes.
What is there counts as right, as it does for `go build`.
That holds only for the go command and its tools, in the cache that this plug-in itself uses.
A test runs again when a file there changes that its own code, a script or any other program read.
A test that gives its go command another cache rests on what is there.

`go build` does not see a change of a C header that lies outside the package's own directory.
It takes the old C from its cache, and so does `go test`; only `go build -a` sees the change.
A test that builds such a package is kept, as `go test` keeps it.

For a test below which any `go test` was, all of the cache counts.
The go command can take a result from there, and then nobody sees what the inner test would use.
Each `go test` looks at the file `testexpire.txt` in the cache before that, and `go clean -testcache` writes it.
So the plug-in tells the engine to leave nothing of the cache out where a test, or a program below it, looked at that file (`cache.go`).
It doesn't matter who started `go test`, or with which environment.
Such a test runs each time if `go test` links a binary each time, as it does with `-count=1`, or with `-c` and a new file each time.

Another version of Go could look elsewhere.
So before the first test that starts a program, the plug-in runs a small `go test` twice, in a cache of its own.
Only if the second one takes its result from there and looks at the file, the cache is left out for this go command.
Otherwise all of it counts for each test, and the plug-in says why.
What it found stays in the directory of `-keep`, by the content of the go command.

A test can also ask the go command what its cache holds, as `go build -v` tells it.
Such a test is kept when only that changes.

## A run that nobody records

Without `--watch` the engine records nothing, so nothing of such a run is ever kept.
A test that has a good record from an earlier recorded run is still kept.
The others run as `go test` runs them: one `go test` builds the packages and says which of them runs next, and the tests of one package run together in one process.
The go command sees the whole list at once, so it links and starts them as in a `go test` of your own, and no package is analysed for that.
It also has the blind spot of `go test` there: it does not see that a C compiler was replaced if that gives the same version.
Only the tests whose record names something that changed since start before the rest of their package, in a process of their own.
So a test can pass there because of what another one left in the process, and fail once it is recorded, where it has a process of its own. The recorded result counts.

## A package that does not build

Its tests fail and all others run, as under `go test`, whether somebody records or not.
What the go command says of it is on the standard error, once.
Where nobody can say which tests such a package has, `[setup failed]` stands for all of them.
What was recorded of its tests before holds again once the edit is taken back.
`go test` also builds the packages that have no tests, and fails where one of them does not build. This plug-in does not look at those.

## A test that skips itself

It is kept as long as nothing changes that it used until it skipped, and the engine then says `skip` beside it.

## A test that uses its own binary

A test can start its own binary again, read it, or hand it to another program. The engine sees each such use, whoever makes it.
Then the test rests on all that the go command makes the binary from: on every byte of the sources, on the versions of all modules, on the settings of the build, and on where the sources are.
So such a test runs after any edit in the binary's packages, and in a checkout in another directory.
An edit of a comment counts too, because the go command writes a hash of each file into the binary.
It runs too if somebody put another file in the binary's place while it ran.
A test that only starts its binary again runs in another checkout as well, because nobody hears what that process asks if it gets variables of its own.

## How a test is started

In a recorded run, a test process gets the arguments, the variables, the directory, the open files, the signals and the limits that `go test` gives it, but for these:

| What | Under this plug-in | Why |
| --- | --- | --- |
| `os.Args[0]` | The binary lies in the plug-in's own directory. | Its path is the same in each run, since a record can hold it. |
| `-test.run` | It names one test. | Each test runs in a process of its own. |
| `-test.v` | It is `test2json`, as under `go test -json`. | So the plug-in reads how each test ended. |
| `-test.testlogfile` | It is not there. | By that file `go test` learns what a test used, and here the engine sees it. |
| `TMPDIR` | Each process has its own directory there. | What a test leaves would be there for the next one, and what others leave would be in its record. |
| `TEST_TELEMETRY_DIR` | It is set if you don't set it. | The go command counts each start in a file, which each test that starts it would read. |
| `MALLOC_ARENA_MAX` | It is 128 if you don't set it. | Else the C library asks how many processors the machine has. |
| `GOTESTS_RECORD_RAW` | It names a directory. | There the process writes what it ran. |
| `GOTESTS_RECORD_WHOLE` | It is 1. | The process then writes what it ran before its first test, too. |
| `LEGION_RECORD_READY` | It names a path. | A look at it tells the engine that Go has started and the tests begin. |
| `Seccomp_filters` in `/proc/self/status` | It is one more, and `Seccomp` is 2. | The engine's recorder watches by a filter. |

A test that takes a program built before the run, and compares the environment of that build with its own, finds these differences.
So for `ENVOY_TEST_SHARED_BINARIES` of `packages/envoy/internal/cmdtest`, the `unread` of each entry names `TMPDIR`, `TEST_TELEMETRY_DIR`, `MALLOC_ARENA_MAX`, `GOTESTS_RECORD_RAW`, `GOTESTS_RECORD_WHOLE` and `LEGION_RECORD_READY`.
Without them each test builds the program itself.

Three things follow for a test that shares something with others:

- `TestMain` and each `init` run for each test.
- What processes share below `TMPDIR` under `go test`, such as a lock, a gate or a cache, they don't share here.
- Tests that call `t.Parallel` run beside each other in processes of their own, as many as `go test` would run: `-parallel` of them, which is `GOMAXPROCS` if you don't give it, or the number that the package's `TestMain` sets.
  The first process of the package says that number, and the plug-in starts no second one beside it before.
  Within each process the number counts for its subtests alone, so more subtests can run at once than under `go test`, which counts all tests and subtests of the package together.


## Where the plug-in puts its files

All that the plug-in makes outside the project is in one directory, `gotests/0` in the user's cache (`$XDG_CACHE_HOME`, else `~/.cache`). If that is another user's, the next number is taken.
It stays after a run, and only what is in it is taken away. The test binary of each package stays until the engine has taken the end of its tests, because the engine still asks about it then: a run needs room for as many binaries as `-p` says. You can enter it and `gotests` above it but not list them, since some programs list each directory above the one they work in, as Bun does.
So such a program finds no other test or run there, and in the cache only the name `gotests`. Root can list them all the same, and then such a test can run for nothing.
Where there is no cache of the user, it is in the project, or its `gotests` is another user's or can be listed, the directory is `gotests-0` in the directory for temporary files, and such a program lists that directory with all that other programs put there.
At each start the plug-in takes away what a run that was killed left there, and not what a run that still goes has.
A test's directory for temporary files is below it, so its path is longer than under `go test`: a unix socket that a test makes there by its whole path can be longer than the 107 bytes such a path may have.

## Another checkout

A result counts in another checkout too, since a record names each file by its path from the root.
A test that knows where the project is can give another result there, or still look into the first checkout.
So a test rests on the place of the project, and runs once in each checkout, if it can know the place.

The engine's recorder hears of each whole path below the root, of each question to the kernel for the directory of the process, and of a look at `/proc/<pid>/environ` or at the maps there.
It can't hear who reads the variable `PWD`, which names the directory of the test here as it does under `go test`.
The plug-in hears that, and says so to the engine (`"hears": ["PWD"]`). Without that, the engine would run every test once in each checkout.
A test that read `PWD` or all of its variables can know the place.
So a test that starts a program rests on it too, except if it gives the program a list of variables of its own: Go's `os/exec` reads all of them for the program.

All tests of a binary with C code of the project or of a module rest on the place: nobody can tell whether the C code read `PWD`.

The path of the test binary, `os.Args[0]`, does not name the place: the binary is in the plug-in's own directory, and a test that prints the path shows another one than under `go test`.

## A test that opens the terminal

A test gets a pipe for its standard output and its standard error, as under `go test`, but it can open the terminal as `/dev/tty`.

- Without a terminal, as in CI, such a test is kept like any other.
- A test that opens a terminal for reading runs each time while one is there, because nobody knows what somebody types.
- A test that opens it only for writing is kept while there is a terminal of the same size.

## What a test can see and no record shows

Two more things in Go's runtime depend on the number of the machine's processors, and a test that looks for them is kept on a machine of another size:

- With `GODEBUG=gctrace=1`, the garbage collector's lines give the CPU time of its two stops, which counts no more processors than the machine has.
- The memory that the runtime takes for random numbers from the kernel (`vgetrandom`) grows with the number.

## Which of the tests CI runs

`gotests_common_wrong_keeps_test` runs in CI. It has one test for each change after which people would most often get an old result: an edit to code that a test runs, an edit to a file that it reads, a new file in a directory that it lists, another value of an environment variable, and another version of a module. Each of them also asks `go test`, so an edit that changes nothing for the test fails there.

`gotests_test` has all tests of this package. They start the go command many times under the engine's recorder. The recorder puts a filter on the calls of that command and reads its memory, and the workers of a build service can refuse both. On CI's own machine all the tests together take longer than a run can wait. So the target is marked `manual`. Run it before each release of the engine or of this plug-in:

```sh
bazel test //tools/incremental/gotests:gotests_test
```
