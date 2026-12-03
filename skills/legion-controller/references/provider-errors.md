# Provider errors

Read this on a `provider-errors` wake, and when `compact` answers `CLAIM_NOT_RUNNING`.

Six turns of `role` in a row ended in a provider error; the daemon keeps prompting.
It tells an architect too, except for a tree root architect's own run, which comes to you alone.
Name the run and model in the day's report, and send no architect anything.

Read the claim in `read_state` before each step, and after each `compact` or `fresh_session`:

- `failed`, `retired` or `suspended`: take no `compact` and no `fresh_session`, at any step; the finding ask for HTTP 401 or 403 and the ask for the cost cap below still apply.
  A failed or retired claim is its architect's, or yours as `worker-died` for a tree root's architect; a suspended one runs again by the resume of whoever suspended it, or the project's resume.

- Any other state: act on `reason`, and compact only as below.

Then, by `reason`:

- `a provider error (HTTP 408)`, HTTP 429, or HTTP 500 or above: wait.

- `a provider error (HTTP 401)` or HTTP 403: name a credential failure in the day's report, and open one finding ask for the operator.

- `a provider error` with no HTTP status: `compact` the agent once.
  `compacted: true` puts the run back at zero, so a second such notice takes `fresh_session`.
  `compacted: false`, `CLAIM_IN_A_TURN` and `CLAIM_UNSETTLED` compacted nothing and keep the run.
  `COMPACTION_FAILED` compacted nothing (the claim was not taken), or Oh My Pi compacted and the daemon could not give the claim back, which can leave the stored run as it was or put it back at zero.
  After any of these, note `providerErrorRun` in the `read_state` right after the answer.
  Absent, it reads zero: the run was reset (the compaction ran, or a turn ended with no provider error), so a second such notice takes `fresh_session`.
  Above zero: `fresh_session` the agent only once a later `read_state` shows it higher, which is a new provider-error turn.
  `CLAIM_NOT_RUNNING` whose sentence says the claim is `stored working over a process that is no longer running`, for a claim `read_state` still shows `working`: `fresh_session` it.
  Any other `CLAIM_NOT_RUNNING` takes nothing: the claim started again, or a state above holds it.
  `CLAIM_NOT_ON_OMP` is a Claude Code role, with no session to compact: `fresh_session` it in place of the compaction.
  After your `fresh_session`, such a notice takes one finding ask for the operator, as the provider key may be unreadable, and no more `compact` or `fresh_session`.

- `the session's cost cap (Oh My Pi's session.maxCost, cost_cap)`: `dispatch ask` the operator to raise the cap.

While the project is paused, `compact` and `fresh_session` answer `PROJECT_PAUSED`: take nothing until the project resumes.

## `CLAIM_NOT_RUNNING` from any `compact`

Outside a `provider-errors` wake, act on the refusal's sentence and the claim's state in `read_state`:

- `failed` or `retired`: take no `compact` and no `fresh_session`; it is its architect's, or yours as `worker-died` for a tree root's architect.

- `suspended`, with a sentence that names `resume_agent`: the suspension is your own, so lift it with `resume_agent` when you decide to.

- `suspended`, with a sentence that names anything else: take nothing; a pod release starts again at its next wake, only the operator lifts the operator's suspension, and the daemon's suspension starts again by its rule.

- A sentence that says `stored working over a process that is no longer running`, for a claim `read_state` still shows `working`: `fresh_session` it.

- Any other case: the claim started again after the answer, so take nothing.
