# Check proofs

The proof runner assumes reviewed tests and faults report assertions honestly, since test output can imitate a Go assertion frame or a Bun matcher diff.
The runner refuses Bun's labeled native matchers and custom scalar matchers when their failure has neither the `AssertionError` type nor a runner matcher header.
