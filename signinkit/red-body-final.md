**Outcome:** `TestAProgramAloneHearsItsMailAndAnswersAtNative` no longer turns a run red by chance.

**Why:** it was red once in the release run of `legion-envoy-v103.0.0` ([job](https://github.com/cybermonklabs/legion/actions/runs/53245547876/job/164893853601)), and nothing was wrong with what it tests. It stands on `main`, so it can turn anybody's run red. (INFRA-9590)

**Change:**

- The test asks its first question again and again until the read service hears it. Where a question comes before the server knows of the read service, NATS answers it itself, with "no responders". `NextMsg` returns that answer as an error.
- The test's `drain` took any error for the end of what had come. So it stopped there and left the real answer, which stood behind it, unread. Now it reads past "no responders", and any other error than the time limit fails the test.
- `TestASessionHearsOnlyItsMailAtNative` had the same `drain`. One such message did it no harm, since it empties the subscription once before it counts, and two would have. Both tests use one `drain` now.

No program is changed.

**Proven by:** the old test, and the old test with only that line of `drain` changed, on 8 processors, 12 at a time, 72 runs each:

| Other load | On `main` | With the changed `drain` |
| --- | --- | --- |
| none | 6 of 72 failed | 72 of 72 passed |
| 24 busy processes | 24 of 72 failed | 72 of 72 passed |
| 64 busy processes | 35 of 72 failed | 72 of 72 passed |

- Each failure on `main` is the same one: the program that asked has read nothing (`actual: []string(nil)`).
- The changed `drain` met "no responders" 70 times in these runs, and the answer stood behind it each time.
- A probe in the old test looked for a message that came late or not at all, in 216 more runs under the same loads. It found none, so the 750 ms that the test waits are enough.
- Both tests in their final form: 16 of 16 runs passed, 8 of each.

**Not proven:** the second test was never seen red. Its repair follows from the code alone.

## Verification

```sh
cd packages/envoy/infra
go test $(../scripts/nats-server-stamp.sh) -count=8 -run '^(TestAProgramAloneHearsItsMailAndAnswersAtNative|TestASessionHearsOnlyItsMailAtNative)$' ./core
bazel test //packages/envoy/infra/core:layoutlive_native_test
```

Checks: `dispatch results --issue INFRA-9590`, at 38eca6849477732ae2d278c212c4df4a6ec46c2e
