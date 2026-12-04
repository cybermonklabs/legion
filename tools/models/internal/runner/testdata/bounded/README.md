# Bounded checks fixture

A counter that the tests of `properties[].quint` run through the models command, with the pinned Quint, TLC and Apalache (`tools/models/cmd/models/bounded_test.go`).
From `init` it counts 0, 2, 4 and back to 0, so it never reaches 3.
`inductiveInit` starts it at any value but 3, and from 1 one `step` reaches 3.
`bounded_checks.qnt` is the entry of one property alone.
The faults change the step, break the source, or are checked with no time to run.
