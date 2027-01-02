1. Dropped on 2027-01-01 by decision of INFRA-7182's architect. Both branches stay pushed and readable, on top of point 56's `2e6b6ffa3c91`.
2. The door: `be2bffeb2965e6a7deb50404f86ed152e42caa3d` on `scratch/door-refusal`. The case beside its old address: `48ec5847dbe01a5aa49fa369af7dff17d4d2c8ad` on `scratch/keyed-beside-old`.
3. Proven for the door, in the pod at the earlier `1e57a93d490d` on `3cc0d010fdb3`: both door tests and both tests of the start pass, and five controls are red (`out/doorC.<name>.txt`).
4. Not proven for the door: it was not compiled on `2e6b6ffa3c91`, and the rows for a choice by `Sent` with `None` were never compiled.
5. Not proven for the second piece: nothing was compiled or run. Its tests and four controls are written (`src/both_run.sh`, `src/beside_control.py`).
6. `keyed/d1` (`1e57a93d490d`) was ended at 28 of 75 tests. `keyed/d2` was ended before any target.
7. Red in d1, cause not found: `TestRoutesTableAuthCellsMatchHandlers` at `GET /api/v2/_test/issues/{key}/made-up-titles` (404 without sign-in), and `TestEveryKeyedWriteLandsOnceThroughARetry21` at `POST /api/v1/projects/{key}/artifacts/{slug}/edits` (waited for detached work until the deadline).
8. #21719 (`75795cd3a05b`) conflicts with the second piece in `keyed_write_walk_test.go`. Its deal splits a route's requests into shares of at most four, and leaves the requests of a case in one share.
9. So "one route more for each pair" still fits that deal, and the error for a case without a repeat at the old address still sees every request of the case.
10. The description drafts are `body.door.md` and `body.beside.md`.

2 January 06:28Z. route-form: AuthorizeBeforeRun and KeepsDecision are hooks at 7b365b986a552ce227b60abd467af7c05a927277 (scratch/INFRA-7486-run-hooks-2), on main with Recovery. BeforeClaim is theirs too, func(ctx, request, owner, key, digest string) (routing.Recovered, bool, error), on Hooks and KeyedRule. Whoever merges second takes the lines out of the list "no operation can state" and asks for the hook, with its cases. If theirs is on main first, KeyedCases does it.
