**Outcome:** each `var` block of the API's refusal codes and conditions holds one module's names, so the next change can split `codes.go` and `conditions.go` into one file per module without moving a declaration across another.

**Why:** `internal/dispatch/api/apicode/codes.go` and `conditions.go` were changed by 29 and 37 of the 567 commits that changed the Dispatch server since 2026-12-05 (5% and 7%), because every module's codes sit in shared blocks: 7 of the 12 blocks of `codes.go` and 19 of the 29 of `conditions.go` mix modules. The carry's file split cuts only between whole declarations, so a mixed block would stay whole in one module's file.

**Change:**
- Each mixed block is now consecutive blocks of one module each (module ids as `.dispatch/architecture/dispatch-<id>.md` names them), in module order, each block's names in their former relative order. A block that already held one module is unchanged.
- Each new block has a doc comment true for that block alone: the old block's comment where it still holds, reworded where it named a declaration that now sits in another block.
- Codes and conditions of the platform module stay in the base blocks with `Code`, `declare`, `All`, the constructors, `Condition` and `Refusal`.
- No name, constructor call, status, version or condition text changes. `All()` now lists codes in the new declaration order.

**Proven by:**
- A `go/parser` comparison of both files at the merge base and at this head: the multiset of `name = expression` pairs is equal (448 and 366), and so is every line that is not a comment, a blank line or a `var (`/`)` line (504 and 375); a tampered copy (one status changed, two blocks swapped) fails it.
- `All()`'s readers: `writeCodeList` (`api/openapi.go`) and its test build maps; `v1CodeMismatches` sorts its messages; `v2NameClashes` uses the order only in a message. `TestTheV2RoundTripsRefuseEachTextAsTheirV1RoutesDo` builds a map in which a later code overwrites an earlier one for three `/api/v1` status and name pairs; each pair's codes keep their relative order, and the comparison above shows the map unchanged.
- `go build`, `vet` and `test` of `./internal/dispatch/api/apicode/`; in a build Job at this head: `go vet` of `./internal/dispatch/api/`, `TestTheV2RoundTripsRefuseEachTextAsTheirV1RoutesDo`, `TestV1CodesAreTheCodesOfC8a44f97` and `TestTheV2DocumentListsEveryCodeItCanAnswer` by name, `go run ./cmd/dispatch openapi --check`, and `git diff --exit-code <merge base> -- packages/contracts/schemas/dispatch-openapi packages/contracts/schemas/dispatch-openapi-v2`.

**Not proven:** the module of each name is a reading of its users (the handlers, packages and routes that use it); a name given to the wrong module moves to the wrong file in the later split and changes no behaviour.

## Open pull requests

95 open pull requests change `codes.go` or `conditions.go`. Each one's head was merged with `main` and with `main` plus this change, as the queue would land it; the result for each is recorded where this change is tracked, and each head it breaks is told.
