**Approved at `HEAD`.** I have no open finding. I read this change and ran none of its tests. The runs are the implementer's, the tester's and `ci`'s.

## What I read
- The whole change against `main` `6c544c329557`, beside #22153, on which it stands: the note of a missed renewal (`refuseUnproven`, `copiedEntryRefuses`), the repair of an expired message in `known_expiry_rule.go`, the list of sessions, the condition in `main.go`, the tests, the guides and the changelog fragments.
- **The commits after `46062656d106`** bring the tests and the guide of #22153. Of its own, one row that needed more than 3 s of real time is gone, and one sentence of the guide names its exception now.
- **The repair of the list** (`d947e7275135` and `47bb952a6965`), which answers the tester's finding.
- Applied from the base at 6c544c329557: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/docs/architecture.md
- The base has no pull request template.
- Two audits at `46062656d106` and two more on the repair of the list at `47bb952a6965`: each time one for security and correctness and one for structure. AUDIT_LINE

## What was asked for
Each part of the description is there:
- Every `503` of a registration notes that the session's roles were not renewed, so a second process gets none of them while the first one still tries.
- An expired message behind two earlier ones is told.
- A silent session whose probe a reconnect held back stands in the list.
- The list hides a session whose agent or record turns private while the list is made.
- One record that cannot be read does not end the whole list.
- The list ends within 3.5 seconds.

## Findings, both repaired here
1. **The tester's, at `46062656d106`: after a cut, the list left out a living session and still answered `200`.** Its agent entry got no answer, and the list went on without it. On `main` the cut probes give a `503` there, so this change had brought it in. My first verdict had missed that. Now a read without an answer ends a list without `ids` with `503`, and a list with `ids` too where the connection was cut. What does not decode is still skipped. The rule is in `dispatch://INFRA-9352/comment/186815dc-2e4b-4b2c-bd47-fdb08cbfca09`.
2. **Mine, at `d947e7275135`: during an outage, a list with `ids` told that a hidden session is registered.** It answered `200 []`, and an id that nobody has got `503`. Now both get `503`: `dispatch://INFRA-9352/comment/4d39b411-d67f-455b-9394-5146c854bd75`.

## Known limits
All read, none run. The architect accepted them: `dispatch://INFRA-9352/comment/75bcbe79-cb26-4a12-8bee-6926556f6280`.
- **The list can show an agent whose project turned private less than a second ago,** while the read of another agent hangs. On `main` that time is longer.
- **A stranger can still leave a note of a missed renewal (new here):** the entry at the leader has refused the caller, and the listener's own copy is behind, missing or without a key. The role then stays closed to a second process for the live window.
- **A list with `ids`, where one agent entry gets no answer at the first look and the connection stands,** answers `200` without that session, as on `main`. A test of `main` asks for that.
- **A list without `ids` can still leave a session out with `200`** if the agent registry closes and opens again within one look of under a second. `unanswered` asks for the registry's state after the read. That needs a listener that starts while its connection is replaced.
- **A list without `ids` is refused more often than on `main`:** one agent entry that gets no answer ends it with `503`, also while the connection stands. The architect wants that, since a wrong list that does not say so is worse.
- **A role that only the request names, while the view of the claims still loads,** gets no note. The same on `main`.
- **Dispatch's `sessions_roles` now also names a silent session** whose probe a reconnect held back.

## The terms of an approval
- **Conflicts:** CONFLICT_LINE
- **The larger runs:** the 32 targets of the listener are green at `1187ffad9ba8`, before the join with `main` (run `20270102T031213Z-1187ffad9ba8-82c4`). VETS_RUN
- **`ci`:** CI_LINE
- **The tester:** TESTER_LINE
