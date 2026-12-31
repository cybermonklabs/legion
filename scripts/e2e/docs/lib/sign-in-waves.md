# lib/sign-in-waves helpers

The helpers serve [`sign-in-waves.sh`](../sign-in-waves.md).
They are not production source.

- `sign-in-waves-driver.go.txt` makes the sides, gives each session a real token, and signs in at the hub.

- `sign-in-waves-measure.go.txt` runs one wave and writes its line of the evidence.

- `sign-in-waves-stops.go.txt` stops the commits of the server and has the plans.
  A new plan goes there.

- `sign-in-waves-judge.py` holds the evidence to the limits.
  Missing evidence fails.
  `sign_in_waves_judge_test.py` moves one value at a time over its limit.

The `.go.txt` files become a test overlay on `packages/envoy/cmd/cipherd` through `target-go.sh`, so they make no Go package of the checkout.
They use the test helpers of that package, so each of their top-level names begins with `waves`.
