# daemon-dispatch-skew-event.jq

Select the one passing terminal event of a named test from `go test -json` output, or from the same events that `go tool test2json` writes for a test binary.
[`daemon-dispatch-skew-live.sh`](daemon-dispatch-skew-live.md) runs it on the pass arm's `test-binary.json`:

```sh
jq -Rrse --arg name <test> --arg package <import path> -f scripts/e2e/daemon-dispatch-skew-event.jq test-binary.json
```

The filter reads the input as lines and skips each line that is not a JSON object.
It selects the terminal events, those whose `Action` is `pass`, `fail` or `skip`, whose `Test` equals the name exactly, in any package:
the events of the test's subtests and of other tests do not count.
When there is exactly one, it is a pass, and its `Package` equals the import path exactly, the filter prints that line as it was.
Otherwise it fails with `<name>: expected exactly one passing terminal event in <import path>`;
so a pass in another package, or a test of that name in two packages, fails.
`//scripts:daemon_dispatch_skew_packs_test` runs the filter on the pass it keeps, and on the same event in another package, events in two packages, an event with no package, a failed event and a subtest's pass, which it refuses.
