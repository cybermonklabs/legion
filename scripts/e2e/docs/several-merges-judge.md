# several-merges-judge.ts

Judges the `two-merges` scenario of the single-node Go test `TestSingleNodeTwoMergesLive` (`packages/daemon/internal/daemon/single_node_two_merges_live_test.go`) from native Dispatch and GitHub records, the driver's `daemon-restart.json` and the run's Oh My Pi session files.
In that test GitHub is the fake, `githubtest.Hub`.

```sh
bun scripts/e2e/several-merges-judge.ts --repo OWNER/REPO --capture "$capture" --restart "$restart" --sessions "$sessions"
bun scripts/e2e/several-merges-judge.ts --repo OWNER/REPO --capture "$capture" --restart "$restart" --sessions "$sessions" --drop-merge left
```

Use the same complete capture, restart record and sessions directory for both commands.
`--sessions` names the directory of the panes' Oh My Pi sessions, the profile's `agent/sessions`.
It removes only left's merge from the judge input, leaving the other observations alone, and must exit 1 with one observed merge.
The same command accepts `--drop-merge right` to omit the other merge instead.

The [runner capture](staging-run.md) must identify one issue and repository and list all its pull requests.
The judge reads both pull requests, the repository's default branch and its active required check rules, and the runs at each pull request's exact merged head.
It reads the files of both pull requests and the default branch's merge activity from GitHub.
Each pull request must be attributed to a different implementation task, have a distinct merge in GitHub's default-branch activity, and contain only its task's file.
For every required check of that branch, the latest run started by the merge must have passed at the merged head, by the GitHub App the rule names if it names one.

The Dispatch step records must show that both implementations passed, and that each pull request had a passed review by its task's review task (`left-review`, `right-review`), its own passed merger and its own passed retro, each recorded on that pull request.
A merge or retro run sits under the generated task it serves, `generated/<role>/<generation>/<block_id>`, and the judge takes that task from the block id's `#<task>@<version>` ending.
A right work step must span left's merge, and follow's read-only `follow-check` step must begin after left's merge and before right's, pass, and have no pull request or merge step.
For a plan in task form, a step's `started_at` is the time Dispatch granted the task, and the daemon starts the worker later.
So the right step must also have its worker running by left's merge: the later of its grant and the start of its session, which the header of its session file `<sessions>/<folder>/<time>_<session>.jsonl` gives, the earliest where there are several.
That header is the file's first line, or its second where the first is the title slot Oh My Pi writes (`{"type":"title","v":1,…}`), as the daemon's `headerLine` reads it.
A step whose session has no such file leaves the overlap unknown.
The order checks after a merge keep the grant's time, since a worker starts no earlier than its grant.
GitHub's merge timestamps have second precision: the judge cannot infer order within that second from a finer Dispatch timestamp alone.
Dispatch takes a merger's report only once it has recorded the merge, so a follow start after left's passed merger run ended is after left's merge; any other start within that second leaves the order unknown.

The driver must have recorded the same left pull request and merge time before the restart.
Follow must start before the original daemon exits.
The record must name two different process IDs on the same port, with the stop, new start and successful `/healthz` probe in strict order between GitHub's two merge timestamps.
Right must hand off its implementation after that probe.

Dispatch must have one close event attributed to the proven session of the daemon for this project, with the same close time as the issue.
The close must follow both merges and all planned work steps, including follow.
The `files-on-main` check must have a successful historical result at left's exact merge commit and a standing pass at right's exact merge commit.
Each result must have been recorded after its merge and by the close.

The last line is `PASS: …` (exit 0), `FAIL: …` (exit 1), or `UNKNOWN: …` (exit 2).
An incomplete inventory, an unread record or a missing deciding check result does not count as a pass.
`bun test scripts/e2e/several-merges-judge.test.ts` runs the judge on a small fixture and varies the evidence of overlap, the worker's start, the dependent, the restart, the two merges, required checks, and automatic close, and reads session headers from a directory of its own.
