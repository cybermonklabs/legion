# lib/webhook-app-answer.ts

Stands between a single-node rig's daemon and its scratch Dispatch, and answers the one read the scratch Dispatch cannot: whether Dispatch's GitHub App, the one GitHub sends a repository's webhook events through, is installed on the test repository.
[`single-node-acceptance.sh`](../single-node-acceptance.md) starts it for a `taken-merge` run, before the daemon, and gives the daemon its address as `dispatch_url`.

```sh
bun scripts/e2e/lib/webhook-app-answer.ts --dispatch URL --repo OWNER/REPO --port-file FILE --log FILE
```

The scratch Dispatch holds no App key, so it answers `GET /api/v1/github/app-installation/{owner}/{repo}` with 503 `GITHUB_APP_UNCONFIGURED`.
The daemon reads a pull request that an issue links only after that check says the App is installed, and it takes the 503 as a failed read that it makes again without end, so the linked pull request never enters the issue's set.
On the rig, [`github-relay.ts`](github-relay.md) delivers the repository's events in that App's place.

For `--repo` (compared without case), a `GET` of that check under v1's route or v2's (`/api/v2/repositories/{owner}/{repo}/app-installation`) answers `{"installed":true}` and adds a line to `--log`.
Every other request goes to `--dispatch` as it came, without its `Host` and `Accept-Encoding` headers, and its answer comes back as Dispatch gave it.
It listens on a port of 127.0.0.1 that the kernel picks, and writes that port to `--port-file` once it listens.
