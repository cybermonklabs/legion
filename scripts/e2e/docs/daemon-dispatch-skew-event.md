# daemon-dispatch-skew-event.jq

Select the one passing terminal event of a named test from `go test -json` output.
[`daemon-dispatch-skew-live.sh`](daemon-dispatch-skew-live.md) runs it on the pass arm's `go-test.json`:

```sh
jq -Rrse --arg name <test> -f scripts/e2e/daemon-dispatch-skew-event.jq go-test.json
```

The filter reads the input as lines and skips each line that is not a JSON object.
It selects the terminal events, those whose `Action` is `pass`, `fail` or `skip`, whose `Test` equals the name exactly:
the events of the test's subtests and of other tests do not count.
When there is exactly one, and it is a pass, the filter prints that line as it was.
Otherwise it fails with `<name>: expected exactly one passing terminal event`.
