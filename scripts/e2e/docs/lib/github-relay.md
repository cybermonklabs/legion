# lib/github-relay.ts

Posts to a single-node rig's Envoy listener the GitHub deliveries that the test repository would send a deployed listener for the run's own pull requests.
A rig on one box has no address GitHub can deliver to, and the daemon and Dispatch take these facts only from the listener's stream.
[`single-node-acceptance.sh`](../single-node-acceptance.md) starts it once the listener serves.

```sh
bun scripts/e2e/lib/github-relay.ts --repo OWNER/REPO --prefix legion/<PROJECT>- --listener URL --secret-file FILE --log FILE [--interval SECONDS] [--keep-calls N]
```

Every `--interval` seconds (15 by default) it lists the repository's pull requests, and for each whose head branch starts with `--prefix` on the same repository it posts:

- `pull_request` `opened` the first time it reads one;

- `pull_request` `synchronize` when its head moved;

- `pull_request` `closed` when it closed, with `merged` as GitHub reports it;

- `check_run` `created` for each check run on its open head when it first reads it still running, so the listener knows the head has a run going and settles nothing before it ends, and `check_run` `completed` once GitHub shows that run completed;

- `workflow_run` `requested`, `in_progress` and `completed` for each workflow run of its open head, once for each attempt of the run in each of those states;

- `check_suite` `completed` for each completed check suite of its open head, and again when GitHub shows a new conclusion or update time for it.

Each delivery carries the objects GitHub's REST API returns for the pull request, the check run and the repository, and is signed with the listener's `ENVOY_GITHUB_WEBHOOK_SECRET` from `--secret-file`, as GitHub signs one.
It reads GitHub with the driver's `gh` and writes nothing there.
Each delivery and its answer is a line of `--log`.

It posts no review, and no `push` delivery, of the head's branch or of the base's.
A Legion reviewer's approval enters through the daemon's `submit_review` route, which posts the review and applies it itself.
The daemon reads GitHub's merge state of a head itself, as it does in a deployment.
The `push` deliveries a deployed listener takes (`intake/decode.go`) tell the daemon of a push before its next read of GitHub; a run on this relay meets each push at that read instead.

The App installation's REST budget is shared by every session that reaches GitHub through it.
The relay keeps reading checks while a fixture pull request is open, because new runs can appear on an unchanged head.
It sends the last entity tag (`ETag`) it accepted for that commit, if GitHub supplied one.
An answer of `304 Not Modified` leaves the relay's state unchanged and sends no deliveries.
The relay stops with exit 3 when the pull-request list reports fewer than `--keep-calls` (5000 by default) calls left in the hour.
The rig waits on the relay beside the runner, so a relay that stops, for the budget or for a repository it cannot read, fails the run at once with its last line.
