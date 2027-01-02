**Outcome:** a route of Dispatch can move into a module without turning unrelated tests red: the tests serve the same routes as the `dispatch` command does.

**Why:** the command mounts package `api`'s server together with its modules (`app.MountAPI`), and 93 test files registered the server alone. So each of them misses a route as soon as a module serves it. Where that route is also a tool of the agents' catalogue, the server does not start at all: "the route table holds a row the going catalogue cannot hold". The next routes that move are of that kind (INFRA-10462).

**Change:** tests only.

- `api.Register` becomes `app.MountAPI`, and `api.RegisterForTest` becomes `app.MountForTest`. They have the same parameters and the same answer.
- The two places that judge a route table of their own give it the modules too: `app.MountTableForTest` in `route_switch_test.go`, and `app.ComposedDepsForTest` in `testserver.RegisterRefusalOf`.
- Two tests keep `api.Register`, since each expects the panic that it gives before it looks at a route: the one for a missing lifetime, and the one for split search readers.
- Three local variables with the name `app` have another name now, because they hid the package.
- No assertion, no input and no expected value changes.

**Proven by:** @PROVEN@

**Not proven:** @NOTPROVEN@

## Contract change census

None: no production file, no route, no document and no stored row changes.

## Verification

|Check|Run|Result|
|---|---|---|
|Gazelle, both `go vet`, the OpenAPI documents (at `94adbf077948`, the commit before Gazelle's own changes)|`20270102T072728Z-94adbf077948-b4c6`|each ended with 0|
|The tests of the touched packages, job 1 of 7|`20270102T075805Z-7c13dc21231c-02ca`|`Executed 14 out of 14 tests: 14 tests pass.`|
|Job 2 of 7|`20270102T075805Z-7c13dc21231c-3989`|`Executed 14 out of 14 tests: 14 tests pass.`|
|Job 3 of 7|`20270102T075805Z-7c13dc21231c-907d`|`Executed 29 out of 29 tests: 29 tests pass.`|
@RUNS3TO6@

**Checks:** `dispatch results --issue INFRA-10462`, at head `7c13dc21231c76865484507a957857f043d49b01`.
