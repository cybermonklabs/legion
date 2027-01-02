**Approved at `HEAD`.** I have no open finding. I read this change and ran none of its tests. The runs are the implementer's, the tester's and `ci`'s.

## What I read
- The whole change against `main` `6c544c329557`, beside #22153, on which it stands: the note of a missed renewal (`refuseUnproven`, `copiedEntryRefuses`), the repair of an expired message in `known_expiry_rule.go`, the condition in `main.go`, the tests, the guides and the changelog fragments.
- **The commits after `46062656d106`** bring the tests and the guide of #22153. Of its own, one row that needed more than 3 s of real time is gone, and one sentence of the guide names its exception now.
- **The last commit takes the list of sessions out.** An earlier head also changed `GET /v1/sessions?include=unresponsive`. Each of its program files and test files is as on `main` again, and so are its sentences in both guides. I compared them with `main` `0f5dd75ed091`.
- Applied from the base at 6c544c329557: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/docs/architecture.md
- The base has no pull request template.
- Two audits at `46062656d106`: one for security and correctness, one for structure. I followed each of their findings in the code. None loses a message or a role that `main` keeps, and what is left stands under "Known limits". Two more, at `47bb952a6965`, read the list alone, which is out now. So I did not run the audits again on what is left.

## What was asked for
Each part of the description is there:
- Every `503` of a registration notes that the session's roles were not renewed, so a second process gets none of them while the first one still tries.
- An expired message behind two earlier ones is told.

## Why the list is out
It had three faults, one after the other, and each repair brought the next. First it left out a living session after a cut, and did not say so. Then it told a caller that a hidden session is registered, in two kinds of outage. None of this is on `main`. The architect took the list out: `dispatch://INFRA-9352/comment/c1236356-7207-4c55-ac0a-2506cd37fe83`. The last of the findings is in `dispatch://INFRA-9352/comment/eb9dadf8-2e2e-4373-9974-329ff54160e3`.

## Known limits
All read, none run. The architect accepted them: `dispatch://INFRA-9352/comment/75bcbe79-cb26-4a12-8bee-6926556f6280`.
- **A stranger can still leave a note of a missed renewal (new here):** the entry at the leader has refused the caller, and the listener's own copy is behind, missing or without a key. The role then stays closed to a second process for the live window.
- **A role that only the request names, while the view of the claims still loads,** gets no note. The same on `main`.

## The terms of an approval
- **Conflicts:** None with `main` `487b50db2fadd01a5aad02be86d98e7168619ee5`, joined privately by me. Its change in `bus/stored.go` names the connection owner in a failed call, and does not use the renamed stream-state type. MAIN_RECHECK
- **The larger runs:** the 32 targets of the listener RUNS_LINE
- **`ci`:** CI_LINE
- **The tester:** TESTER_LINE
