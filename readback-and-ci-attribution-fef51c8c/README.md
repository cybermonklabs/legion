# CI attribution and the two open upload read-backs, at fef51c8c and ede38108

Work on pull request #9463 stopped here when LINUX-2406's tree wound down. `inputs/` holds each Job's script and its throwaway probe test or patch. None of them is committed to the product branch. `status/` holds each Job's status log, and its failure lists where it made them. Each archive is `gs://theorem-build-io/out/legion/<run>/artifacts.tar.gz`.

| Run | What it ran | Archive generation, SHA-256 |
| --- | --- | --- |
| `20261214T140701Z-fef51c8cc8f1-a0e8` | Nesting test ×20, plain-list heavy row ×2, and pmdoc group 1 once, at `a5139bdd`, `fef51c8c` and GitHub's merge `83694905` (32 x86 CPUs) | `1797260757465257`, `89b49d33376019deb10aae3f9ad5f64502eef1e574f430eb7fc4b8d733da4f39` |
| `20261214T143031Z-fef51c8cc8f1-27d4` | CodeRanges ×5 and the delimiter CPU rows ×2 at `a5139bdd`, `fef51c8c`, `70c91540` and `ffa9e805` (8 x86 CPUs) | `1797260293614013`, `b1ee304535eb095ca39956121c9c026e0915ebb0530e9cf8aaecde9526d13988` |
| `20261214T150112Z-fef51c8cc8f1-60f2` | CodeRanges ×10 at the same four trees, on arm64 Neoverse-V2 | `1797260841169007`, `e9ac6da0f768607156359c3d9c5b5d9a6b993925ce5e6fcc96cb6ff40b963a63` |
| `20261214T141535Z-fef51c8cc8f1-1289` | `zz_engine_state_test.go` at `fef51c8c` and `a5139bdd`: reads after an engine error, on one isolate | `1797257990193803`, `b7abea8517db7d43fe540a63a31450a04f566c41b88f8ea0ea1f6af309442570` |
| `20261214T151125Z-fef51c8cc8f1-f886` | `zz_readback_stress_test.go` at `fef51c8c`, `a5139bdd` and `83694905`: the quoted-item upload, checked after 3,000 random calls, then beside other calls on 16 goroutines | `1797261301969515`, `f9f800fec20dcb6bbdf4b479723a82fb5e928f8f4ccfe01426af96b5e8e1fe8c` |
| `20261214T151708Z-fef51c8cc8f1-611d` | pmdoc group 1 twice at `fef51c8c` and twice at `83694905`, with `diag-readback.patch` | `1797264949432175`, `215f50dc5eca2c88055b2552d4c06e3cb5cca56aa76953c422762fe3a1850757` |
| `20261214T161743Z-fef51c8cc8f1-{63d6,d46e,5a98,8c46}` | pmdoc group 1 three times each at `fef51c8c`, with `diag-readback.patch`. Deleted when the work stopped: no archive. | Only the client status lines remain, `status/group-repeat3-*-stopped.txt`. |

## Attribution of CI at fef51c8c and ede38108

This is the same table as #9463's comment 7703863009.
- **Leg 4, CodeRanges' 3 s wall-clock bound:** the base's. The base `70c91540` takes 2.74 s on CI's Neoverse-N2 runner. On one machine our tree takes the same as its base, on x86 and on arm64.
- **Leg 5, delimiter CPU growth:** the base's. `70c91540` fails the same case in both same-machine runs.
- **Plain-list heavy row:** not reproduced.
- **The browser jobs and claude-envoy:** not this change.

## Open: two upload read-backs whose result depended on the run

Neither is closed. Each result depended on the run, which no reader should allow. Neither has a known cause or owner.

1. **`TestParseRefusesMarkdownNestedPastTheBound/callouts_inside_quotes/upload`.** The 100-nested callouts-in-quotes document parsed, but its rendering did not read back: "outside Proof schema: typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported". It failed in 1 of 2 CI runs at our code: CI run 49298935935, job 151687537887, at `fef51c8c` (`status/nested-callouts-failure-ci-49298935935-job-151687537887.txt`). It passed:
   - in CI at `ede38108`;
   - 60 of 60 times alone (20 each at `a5139bdd`, `fef51c8c` and `83694905`);
   - in all 10 completed group-1 runs.
   LINUX-3461's implementer ran the same upload on fresh and on warmed engine instances, at `a5139bdd` and at their stack fix `f32cc11b`, and every round passed.
2. **`TestIndentedCodeKeepsTheWhitespaceLinesTheEngineKeeps/quoted_item_opening_with_code`.** `ParseForWrite("> -       x\n>       \n>   b\n")` read back a code block holding `"x"`, not `"  x"`. It failed in 1 of 10 completed group-1 runs, at `83694905` in run `20261214T140701Z-fef51c8cc8f1-a0e8` (`status/quoted-item-failure-83694905.txt`). The completed runs are 1 at `a5139bdd`, 3 at `83694905` and 6 at `fef51c8c`. `83694905` has the same product code as `fef51c8c`. It failed in none of the 6,201 directed checks per tree, and never in CI.

Ruled out so far, each by the run named:
- **The engine keeps an isolate after an error answer:** `1289`.
- **The isolate's earlier calls, or concurrency among the calls the probe makes:** `f886`.
- **Depth:** LINUX-3461's runs.
- **Heap-limit, cage or out-of-memory errors:** none appear in any group run.

The base was sampled in 1 group run only, too few to say the base never fails. The next step was to repeat the logged group runs at a head carrying #8766's stack fix `6addb1ae`, and to run the base as many times as it took to catch ours.
