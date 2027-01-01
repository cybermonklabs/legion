# daemon-dispatch-skew-go-failures.sh

Print the record of what failed in one arm of the skew test.
[`daemon-dispatch-skew-live.sh`](daemon-dispatch-skew-live.md) runs it after each arm, and keeps the first 400 lines, redacted and cut to 1000 bytes each, as the arm's `go-failures.txt`:

```sh
scripts/e2e/daemon-dispatch-skew-go-failures.sh <script-log> <go-test.json>
```

`<script-log>` is the log of [`daemon-dispatch-skew.sh`](daemon-dispatch-skew.md), and `<go-test.json>` is go test's `-json` events, which the script read as lines, skipping each line that is not a JSON object.
A package fails without a failed test when go could not load it (`FAIL <package> [setup failed]`), could not build it (`FAIL <package> [build failed]`), or when its test binary failed outside a test (`FAIL <package> <time>`), and go's messages for the first two are in `build-output` events.
A package counts as failed by its `fail` event with no `Test`.
When the stream holds no terminal event of the package with no `Test` (`pass`, `fail` or `skip`), for example because it stopped early, it also counts as failed by an `output` event with no `Test` whose `Output` is go's summary line: `FAIL`, a tab, the package, and then a space, a tab or the end of the line.
A package that printed such a line and then passed did not fail.

The record first has one line for each failure:

- each `RESULT` line of the script's log, which the script writes for each test that did not pass;

- when `<go-test.json>` exists, `FAILED package <package>` for each failed package, with `, at the build of <import path>` when its `fail` event names its `FailedBuild`, and `FAILED build of <import path>` for each `build-fail` event;

- unless the log says `go test exited 0`, each line of the script's log, which the script copies from go's package output, that is go's summary line `FAIL\t<package> [setup failed]`, `FAIL\t<package> [build failed]` or `FAIL\t<package>\t<seconds>s` of a package that the events do not account for: one with no terminal event and no failure in them, as when there is no events file, or the stream stopped early or lost its JSON.
  Each package gets one such line.
  When go test exited 0, such lines are a passing test's output.

It then has a block for each failure:

- for each failed package, `=== package <package> failed`, with the same `FailedBuild` text, the `Output` of each `output` event of that package with no `Test`, and `=== end of package <package>`;

- for each `build-fail` event, `=== build of <import path> failed`, the `Output` of each `build-output` event of that import path, and `=== end of build of <import path>`;

- for each failed test, the output block from the script's log, from `=== output of failed <test>` to `=== end of <test>`.

Each block keeps the first and the last 30 lines between its first and its last line, and puts a line `… <n> lines left out` between them.
So the arm's first 400 lines start with every failure and keep the start of the first blocks, where go names what it could not load or build.
A passing run gives an empty record.

`//scripts:daemon_dispatch_skew_packs_test` runs the script on event streams with a setup failure, the same stream cut before its `fail` event, a build failure, a package that failed with no failed test beside a passing test, a passing run, a package that printed lines that start with `FAIL` and a tab and then passed, a failed test, and a build and a test with 100 lines of output each.
It checks that each failure is in the record with go's output for it, that the passing test's output is not, that both passing runs give an empty record, that the record starts with its one-line summaries, and that each long block keeps its first and last 30 lines.
With run 3's script log and no events file, an empty events file, an events file that holds only that line as text, or one with go's `start` event alone, the record holds the log's `FAIL <package> [setup failed]` line, and with the events of the setup failure, or a log that holds the line twice, it holds that line once.
A passing run whose log holds such lines gives an empty record, with or without events.
