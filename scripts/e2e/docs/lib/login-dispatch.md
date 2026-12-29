# lib/login-dispatch helpers

The helpers serve [`login-dispatch-follower.sh`](../login-dispatch-follower.md).
They are not production source.

- `login-dispatch-driver.go.txt` creates independent baseline, candidate and pool-control fixtures.
  It mints real tokens, signs NATS connection proofs and coordinates every round.

- `login-dispatch-measure.go.txt` records database settings, round times, Apply latency and refusal counts.
  It also runs the no-update and stale-verdict controls.

- `login-dispatch-network.go.txt` delays PostgreSQL streams in both directions while preserving stream order.
  The distant broker alone uses its relay URLs.

- `login-dispatch-binding.go.txt` provides the temporary signed-list binding and its loopback observation endpoint.
  `login-dispatch-binding.patch` connects it to the candidate stores and forwards the admitted list hash.
  `login-dispatch-unprepared.patch` removes preparation only in the distance control's separate binary.

- `login-dispatch-judge.py` reads every expected round and control from `events.jsonl`.
  Missing evidence and failed conditions return nonzero.
  `login_dispatch_judge_test.py` supplies accepted evidence and deletes or corrupts individual conditions to prove rejection.

The `.go.txt` files become a test overlay through `scripts/e2e/lib/target-go.sh`, so they do not create another Go package in the checkout.
All comparison limits, inputs, controls and evidence paths are documented with the command.
