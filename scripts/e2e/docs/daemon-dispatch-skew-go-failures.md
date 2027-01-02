# daemon-dispatch-skew-go-failures.sh

Print the record of what failed in one arm of the skew test.
[`daemon-dispatch-skew-live.sh`](daemon-dispatch-skew-live.md) runs it after each arm, and keeps the first 400 lines, redacted and cut to 1000 bytes each, as the arm's `go-failures.txt`:

```sh
scripts/e2e/daemon-dispatch-skew-go-failures.sh --status <exit status|UNKNOWN> --package <import path> <script-log> <go-test.json>
```

`--status` is go test's exit status from the script's `go-test.exit`, or, in [the prebuilt form](daemon-dispatch-skew.md#the-prebuilt-form), the test binary's from `test-binary.exit`, or `UNKNOWN` when the script wrote none, as when it was killed.
`--package` is the import path of the tested package.
`<script-log>` is the log of [`daemon-dispatch-skew.sh`](daemon-dispatch-skew.md), and `<go-test.json>` is go test's `-json` events, or the events of `go tool test2json` in the prebuilt form, which the script read as lines, skipping each line that is not a JSON object.
A package fails without a failed test when go could not load it (`FAIL <package> [setup failed]`), could not build it (`FAIL <package> [build failed]`), or when its test binary failed outside a test (`FAIL <package> <time>`), and go's messages for the first two are in `build-output` events.
A package counts as failed by its `fail` event with no `Test`.

The record first has one line for each failure:

- each `RESULT` line of the script's log, which the script writes for each test that did not pass;

- when `<go-test.json>` exists, `FAILED package <package>` for each failed package, with `, at the build of <import path>` when its `fail` event names its `FailedBuild`, and `FAILED build of <import path>` for each `build-fail` event.

With status 0 the record has no line for a package from the script's log: a test's output can hold any line, go's `FAIL` summary lines included, and the package passed.
A failed test still has its `RESULT` line and its block below.

With any other status, or `UNKNOWN`, the tested package must be in the record.
When the events hold no terminal event of it (`pass`, `fail` or `skip` with no `Test`), as when the stream stopped early or there is no events file:

- when its output in the events holds go's summary line, `FAIL`, a tab, the package, and then a space, a tab or the end of the line, it counts as failed, with `FAILED package <package>` and its block below;

- otherwise, when the script's log, into which the script copies go's package output, holds go's summary line for that package in one of go's formats, `FAIL\t<package> [setup failed]`, `FAIL\t<package> [build failed]` or `FAIL\t<package>\t<seconds>s`, that line, once;

- otherwise `FAILED package <package>: exit <status>, no terminal event`, as for a test binary that prints no summary line.

When its terminal event is `pass` or `skip`, the line is `FAILED package <package>: exit <status>, terminal event <action>`, unless the log holds its summary line.
A summary line of any other package never counts: it can be a test's output.

It then has a block for each failure:

- for each failed package, `=== package <package> failed`, with the same `FailedBuild` text, the `Output` of each `output` event of that package with no `Test`, and `=== end of package <package>`;

- for each `build-fail` event, `=== build of <import path> failed`, the `Output` of each `build-output` event of that import path, and `=== end of build of <import path>`;

- for each failed test, the output block from the script's log, from `=== output of failed <test>` to `=== end of <test>`.

Each block keeps the first and the last 30 lines between its first and its last line, and puts a line `… <n> lines left out` between them.
So the arm's first 400 lines start with every failure and keep the start of the first blocks, where go names what it could not load or build.
A passing run gives an empty record.

`//scripts:daemon_dispatch_skew_packs_test` runs the script on event streams with a setup failure, the same stream cut before its `fail` event, a build failure, a package that failed with no failed test beside a passing test, a passing run, a package that printed lines that start with `FAIL` and a tab and then passed, a failed test, and a build and a test with 100 lines of output each.
It checks that each failure is in the record with go's output for it, that the passing test's output is not, that both passing runs give an empty record, that the record starts with its one-line summaries, and that each long block keeps its first and last 30 lines.
With status 1 and run 3's script log, and no events file, an empty events file, an events file that holds only that line as text, or one with go's `start` event alone, the record holds the log's `FAIL <package> [setup failed]` line, and with the events of the setup failure, or a log that holds the line twice, it holds that line once.
With status 0, a log that holds such lines gives an empty record, with or without events, and so do events that hold the package's summary line and no terminal event.
With status `UNKNOWN`, no events file, and a log that holds a test's copied line `go test exited 0` and then go's `FAIL` line for the package, the record holds that `FAIL` line.
A failed test whose output copied to the log holds `FAIL` and a tab and another package's path gives no line for that path outside the test's block.
A skipped test with status 0 gives its `RESULT` line and no package line, and status 2 with only go's `start` event and no summary line gives `FAILED package <package>: exit 2, no terminal event`.
