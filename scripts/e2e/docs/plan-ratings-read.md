# plan-ratings-read.sh

- `plan-ratings-read.sh`

  Read the recorded plan and ratings of one finished issue that ran a legacy step plan.
  The command uses the operator's credential and prints `PASS` when the target has a plan and at least one rating, each with a reason.
  If the project read is unavailable or the target uses a task plan, it prints `UNKNOWN`.

```sh
scripts/e2e/plan-ratings-read.sh <PROJECT> <ISSUE>     # → "PASS: <ISSUE>: plan …, ratings …, time …, failed steps <n>[, variant <experiment>/<variant>]", exit 0
```

The check after the merge: once the release that rates each plan reaches a deployment, one real issue of the project runs to done there, and this script reads it among the project's finished issues.
It runs `dispatch plans --project <PROJECT> --since 1970-01-01T00:00:00Z` once and prints what the command printed, then one verdict on the line of `<ISSUE>`, an issue of `<PROJECT>`.
The explicit window lists every finished issue of the project, so an issue with no plan and no rating is listed and its faults named; with no `--since` the command lists only the newest issues that have a plan or a rating.
It checks the header against the number of issue lines, then parses the named issue's legacy plan, ratings, time, failed steps and model counts.
Other issues can use task plans and still count toward the header total.
Where the target names an experiment, the verdict includes its `variant <experiment>/<variant>`.
It runs where the operator runs `dispatch` by hand, with the operator's own credential: the `dispatch` command on PATH, the session the operator's shell names (`DISPATCH_HOST`, `DISPATCH_SESSION_ID`) and the deployed Dispatch and token the operator's `envoy.json`, or `DISPATCH_URL` and `DISPATCH_TOKEN`, name.
It sets none of those, reads no credential of its own, writes nothing and starts nothing.
It reads no file but `lib/dispatch-read.sh` beside it, so a copy of the two runs outside a checkout of this repository too.
The issue's own `time -` is no fault either: it is Dispatch knowing no span of the issue's step records (no record has a start, none has an end, or the latest end is before the earliest start), which says nothing of its plan or its ratings, so the verdict prints that time as `unknown` and judges the rest.

| exit | printed | when |
| :--- | :--- | :--- |
| 0 | `PASS: <ISSUE>: plan <plan>, ratings <ratings>, time <time>, failed steps <n>[, variant <experiment>/<variant>]` | the read lists the issue with a plan and at least one rating, each rating with a reason; the line names each rating with its reason as the command printed them, the time as printed, or `unknown` for `-`, and the variant where the issue's line ends with one |
| 1 | one `FAIL: …` line per fault | the read lists finished issues and the issue's line does not hold: no plan, no rating, a rating with an empty reason, each such line naming the issue's line as the command printed it; or the read lists no line of the issue (`the read lists <n> finished issues of <PROJECT> and no line of <ISSUE>`), or lists it twice (`the read lists <ISSUE> <n> times`) |
| 2 | `UNKNOWN: <reason>` | the target uses a task plan, the project read lists no finished issues, the command failed, `dispatch` is missing, the header count differs from the number of issue lines, or the target's legacy line cannot be parsed. A usage error also exits 2 and prints usage on stderr. |

[`plan-ratings.sh`](./plan-ratings.md#plan-ratingssh)'s first step runs it against the Dispatch this checkout builds, with a `dispatch` on PATH that runs the same CLI.

`bazel test //scripts:plan_readers_test` checks that this reader and `step-records-read.sh` can judge a legacy issue in a mixed project and reject a task target, a count mismatch and duplicate target lines.
