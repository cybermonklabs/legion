# Provider errors

Read this on a `provider-errors` wake, and when `compact` answers `CLAIM_NOT_RUNNING`.

Six turns of `role` in a row ended in a provider error, or a further multiple of six; that count holds nothing and stops nothing.
The daemon tells the run again at each further six turns, with the cause of the turn that reached the count, except a turn that ends in an outage (HTTP 408, 429, or 500 and above); a turn whose error fails the claim sends none at any count.
It tells an architect too, except for a tree root architect's own run, which comes to you alone.
Name the run and model in the day's report, and send no architect anything.

Read the claim in `read_state` with `issue` before each step, and after each `compact` or `fresh_session`:

- `providerErrorRun` below the notice's count (`<n> turns in a row` in `reason`), for a cause other than the cost cap: the run was reset after the notice was sent, or the daemon has not stored its count yet.
  Take nothing for this notice: if the run goes on, its next notice comes.

- `failed`, `retired` or `suspended`: take no `compact` and no `fresh_session` at any step of this rule; the finding asks and the cost-cap ask below still apply.
  A phase worker's or a child architect's failed or retired claim is its owning architect's.
  A tree root's architect's failed claim is yours, as `worker-died` and `architect-stalled` in `skill://legion-controller/references/wakes.md` say; that architect retires only at its tree's close.
  A suspended claim runs again when its suspension is lifted (the last section says who lifts each), and that resume starts its run of provider errors again.

- Any other state: act on `reason`, and compact only as below.

Then, by the cause in `reason`, the words after `ended in` up to the first `;`:

- `a provider error (HTTP 408)`, HTTP 429, or HTTP 500 or above: wait.

- `a provider error (HTTP 401)` or HTTP 403: name a credential failure in the day's report, and open one finding ask for the operator, or add to the one already open.

- `a provider error` with no HTTP status: `compact` the agent once.
  A notice of this class whose count is above six takes `fresh_session` in place of the compaction: the run went past its sixth turn with no reset, so what was done then did not stop it.
  `compacted: true` puts the run back at zero, so a second such notice takes `fresh_session`.
  `compacted: false`, `CLAIM_IN_A_TURN` and `CLAIM_UNSETTLED` compacted nothing and keep the run.
  `COMPACTION_FAILED` may or may not have compacted, and may or may not have put the run back at zero.
  After any of these, read `providerErrorRun` in the `read_state` right after the answer.
  Absent, it reads zero: the run was reset, as by a compaction that ran or a turn that ended with no provider error, so a second such notice takes `fresh_session`.
  Above zero: take nothing now.
  The next notice comes at a later multiple of six, with a count above six, unless something resets the run first.
  `CLAIM_NOT_RUNNING` whose sentence says the claim is `stored working over a process that is no longer running`, for a claim `read_state` still shows `working`: `fresh_session` it.
  Any other `CLAIM_NOT_RUNNING` takes nothing: the claim started again, or a state above holds it.
  `CLAIM_NOT_ON_OMP` is a Claude Code role, with no session to compact: `fresh_session` it in place of the compaction.
  After a `fresh_session` of yours that ran (its answer was no refusal), such a notice, whatever its count, takes one finding ask for the operator, or adds to the one already open, as the provider key may be unreadable, and no more `compact` or `fresh_session`.

- `the session's cost cap (Oh My Pi's session.maxCost, cost_cap)`: `dispatch ask` the operator to raise the cap, or add to that ask while it is open; do not compact.

While the project is paused, `fresh_session`, and `compact` of a role on Oh My Pi, answer `PROJECT_PAUSED`: take nothing until the project resumes.
A `compact` of a Claude Code role answers `CLAIM_NOT_ON_OMP` first, and the `fresh_session` after it answers `PROJECT_PAUSED`.

## `CLAIM_NOT_RUNNING` from any `compact`

Outside a `provider-errors` wake, act on the refusal's sentence and the claim's state in `read_state`:

- `failed` or `retired`: this rule takes no `compact` and no `fresh_session`.
  A phase worker's or a child architect's failed or retired claim is its owning architect's.
  A tree root's architect's failed claim is yours, as `worker-died` and `architect-stalled` in `skill://legion-controller/references/wakes.md` say; that architect retires only at its tree's close.

- `suspended`, with a sentence that names `resume_agent`: the suspension is your own, so lift it with `resume_agent` when you decide to.

- `suspended`, with a sentence that names anything else: take nothing; the sentence names what lifts it: a pod release's next wake, the operator's `legion claims resume`, the daemon's rule, or a workflow start for a root architect that reported its exit.

- A sentence that says `stored working over a process that is no longer running`, for a claim `read_state` still shows `working`: `fresh_session` it.

- Any other case: the claim started again after the answer, so take nothing.
