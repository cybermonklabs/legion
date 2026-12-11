# The pull request body and the simplify pass

Read it before you write or edit the pull request body, or run the simplify pass.
A check's result and the evidence each phase owes: `skill://legion-worker/references/results.md`.

## The pull request body template

The implementer writes the body from this template when it opens the pull request.
After that, each role batches its owned lines into one body update at its handoff.
Record results in Dispatch.
Do not copy result lines into the body or edit it after each push, result or CI settlement.
At handoff, read the live body (`gh api repos/{owner}/{repo}/pulls/{number} --jq .body`).
Change your lines and write it back once (`--method PATCH ... -F body=@body.md`).
If the repository asks for a pull request body format, include its sections and lines too, as `skill://legion-worker/references/repository-guides.md#the-implementer` says.

```
## For the reviewer

**Outcome:** <one sentence a user of this repository would recognise: what someone can now do, or what stops going wrong>
**Why:** <the problem, one or two sentences, ending with the Dispatch key in parentheses — the key only, never a URL>
**Change:**
- <two to five bullets, each one behaviour a user or operator meets, never a file name>
**Look at first:** <one to three `path:line` places where a wrong decision would hurt> (the reviewer writes this line; with no reviewer step, the implementer does)
**Proven by:** <the surface and the run of the check the change turns on, one line>
**Not proven / risk:** <a risk that stands, in one sentence; leave the line out where none stands. The reviewer writes it; with no reviewer step, the implementer does>
**Size:** <files changed, +added/−removed>

## Verification

**Threads:** <n> resolved, 0 unresolved. Each answered and resolved individually by the implementer, the pull request's author, never in bulk (the reviewer names the bot threads it accepted; it resolves none itself; with no reviewer step, the implementer resolves each bot thread it fixed or declined, with its reason in the reply):
- Thread <node id>: fixed in <commit-sha> — <one line>; resolved at <head-sha>.
- Thread <node id>: not a defect — <reason>; resolved at <head-sha>.
- Thread <node id>: accepted by the reviewer — <its reason, one line>; resolved at <head-sha>.
- Thread <node id>: still open — <what remains>; unresolved at <head-sha>.

**Thermo:** `simplify-settled-diff` once at <head-sha> (a docs-only PR has no `Thermo` line): <0 applied | applied → new head <sha>>; defects reported: <none | <n>, fixed in <sha>>; thermonuclear pair at the reviewed head <sha> over <the whole change | <last-reviewed-sha>..<sha>>, one row per half:
- `thermonuclear-deep-review`: <APPROVE | CHANGES>, <n> findings stand
- `thermonuclear-code-quality`: <APPROVE | CHANGES>, <n> findings stand
Where the diff the round reads touches no runtime code, each row reads `not run (<the whole change | <last-reviewed-sha>..<sha>> touches no runtime code)`, and the two rows of the last round the pair ran in stay beside them.
With no reviewer step, the implementer writes the pair as the one line `thermonuclear pair: not run (no reviewer step in this task)` instead of the two rows, whatever the diff touches; do not record a second pair.

**Checks:** `dispatch results --issue <KEY>` at <full 40-character head>, read by <role> at its handoff.

**Fast-follow:** "none", or one named cleanup item in a file this pull request does not touch, and where it will land.

**Chain:** stacked on <base bookmark> frozen at <sha> / not stacked.
```

Past about 48,000 characters, link evidence rather than inline it.

## Who writes which line, and when

- The implementer updates its lines at each handoff, for the head it hands off.

- The tester updates the `Checks` reference at its handoff, with the full head it tested and `read by tester`.

- The reviewer updates its lines and the `Checks` reference at its handoff, for the full head it reviewed.

- A production-check look updates the `Checks` reference once when it reports `pass` or `fail`, at the full commit its result names.
  Name the role that read the results.
  A `pending` look leaves the body unchanged.

- The `Checks` reference names where to read every check and result, including CI-derived results.
  Keep one reference, not one line per check or result.
  Each role replaces that reference with its own head and reading role at handoff.

- Keep thread replies and author-only resolutions immediate, one thread at a time (`skill://legion-worker/references/review-threads.md`).
  Only the body's `Threads` census waits for handoff.

## The brief for the human

The implementer writes `Outcome`, `Why`, `Change`, `Proven by` and `Size` at opening and updates them for its head at each handoff.
At its handoff of each round, the reviewer writes `Look at first` and a risk on `Not proven / risk` where one stands.
With no reviewer step, the implementer writes both at handoff, including what its own evidence does not prove.
Where the body claims a check that has not concluded at the head, name that check under `Not proven / risk`.
With no reviewer step, at retro the implementer updates `Not proven / risk` after reading the tester's handoff where the task has a tester step.
Apply the gap rule in `skill://legion-worker/references/results.md#what-a-result-is` to the `Not proven / risk` line.
A stale `Outcome` is a finding against the implementer; the merger rewrites nothing.

## The simplify pass and the `Thermo` line

- The implementer runs `skill://simplify-settled-diff` once per pull request, in its first implementing round, after its own results and before it completes; a docs-only diff needs none.
  Applied: rerun the fast local checks and the issue's checks the simplify diff touches, and record them at the applied head.
  A defect the pass reports is fixed outside the pass and the results recorded again, never dropped as out of scope;
  the `Thermo` line names the count and the fixing commit.

- The reviewer's pair runs at the head each round reviews, over the diff that round reads, when that diff touches runtime code;
  the `Thermo` line records the range it read and a row per half, and earlier rounds' rows stay beside them.
