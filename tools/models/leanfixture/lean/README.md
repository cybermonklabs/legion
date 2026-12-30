# lean-fixture

The smallest Lean model that runs its CI depth as Bazel targets.
`LeanFixture.answer` adds 41 to a `UInt32`, and `LeanFixture.answer_adds` proves it.
The Go package `tools/models/leanfixture` links the Lean function through cgo (`answer.go`, build tag `leanlink`) and holds its Go copy, `GoAnswer`.

| Property | Checked by |
| --- | --- |
| `answerAdds` | the Lean build of `LeanFixture/Proofs.lean` and the axioms check of `LeanFixture.answer_adds` |
| `agrees` | `FuzzAnswer`: its two-entry seed corpus in `go-tests`, and one second of fuzzing in `fuzz` |
| `seedsAgree` | `TestFixedSeeds`, over the depth's seeds |

Planted faults: `answer-off-by-one` changes the Lean answer, which the build catches in `answer_adds`; `go-answer-off-by-one` changes the Go copy, which `FuzzAnswer`'s corpus catches.

At `ci` the model runs in three legs, each a small Bazel test of `//tools/models/leanfixture`: `proofs` reads the verdicts of the Lean build and Lean fault actions, `compare` runs the corpus, the fuzzing and the Go fault binary, and `seeds` runs the fixed seeds.
The CI fuzzing runs the Bazel-built test binary without coverage guidance, since rules_go does not build a fuzz-instrumented binary, so its one second is a blind random search and its row's bounds say `uninstrumented`.
The `deep` run, outside Bazel, keeps instrumented fuzzing with `go test -fuzz`.
