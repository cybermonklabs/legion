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
3. Write the list again, from the `src` directory of the new version: `sha256sum` of the same files, in the same order.
   For a version such as 1.28, change `knownGo` as well, and the name of the list.
4. Run the tests with the new version as the `go` command.
   These five decide:

   ```sh
   go test -count=1 -run 'TestEachWayToAskTheRuntimeIsTold|TestATestThatAsksWhereACallStandsRestsOnThatPlaceAlone|TestOnlyATestThatCanSeeTheProcessorsOfTheMachineAsksForThem|TestWithOneLineOfTheRuntimeChangedNoTestIsKept|TestEachFileOfTheRuntimeThatUsesTheProcessorsOfTheMachineIsKnown' ./incremental/gotests
   ```

The list is of one version.
While two are in use, the one that is not in it runs every test.
