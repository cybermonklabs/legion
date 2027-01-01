# daemon-dispatch-skew-go-failures.sh

Print the record of what failed in one arm of the skew test.
[`daemon-dispatch-skew-live.sh`](daemon-dispatch-skew-live.md) runs it after each arm, and keeps the last 400 lines, redacted and cut to 1000 bytes each, as the arm's `go-failures.txt`:

```sh
scripts/e2e/daemon-dispatch-skew-go-failures.sh <script-log> <go-test.json>
```

It first prints, from the log of [`daemon-dispatch-skew.sh`](daemon-dispatch-skew.md), the output block of each failed test, from `=== output of failed <test>` to `=== end of <test>`, and each `RESULT` line.
When `<go-test.json>`, go test's `-json` events, exists, it then reads it as lines, skips each line that is not a JSON object, and prints:

- for each `build-fail` event, `=== build of <import path> failed`, the `Output` of each `build-output` event of that import path, and `=== end of build of <import path>`;

- for each package with a `fail` event with no `Test`, or with a package-level `output` event that starts with `FAIL` and a tab when the stream stopped before that event, `=== package <package> failed`, with `, at the build of <import path>` when the event names its `FailedBuild`, the `Output` of each `output` event of that package with no `Test`, and `=== end of package <package>`.

A package fails without a failed test when go could not load it (`FAIL <package> [setup failed]`), could not build it (`FAIL <package> [build failed]`), or when its test binary failed outside a test (`FAIL <package> <time>`), and go's messages for the first two are in `build-output` events.
The failed tests' blocks come first, so when the record is longer than 400 lines, the arm keeps the build and package blocks at its end.
A passing run gives an empty record: the skew script writes a `RESULT` line only for a test that did not pass.

`//scripts:daemon_dispatch_skew_packs_test` runs the script on event streams with a setup failure, the same stream cut before its `fail` event, a build failure, a package that failed with no failed test beside a passing test, a passing run and a failed test.
It checks that each failure is in the record with go's output for it, that the passing test's output is not, and that the passing run gives an empty record.
With the setup failure's log and no events file, the record is empty, as the pass arm's `go-failures.txt` was before this record read the events.
