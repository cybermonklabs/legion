# Webhook test fixtures

Two fixtures are read from GitHub, each by the command below, run from this directory with an
authenticated `gh`. Both are reads of public endpoints.
`TestTheActionListHoldsEveryActionTheSchemaNamesForEachAppEvent` and
`TestTheAppManifestEventsAreAmongTheAppsLiveEvents` (`../githubactions_test.go`) read them.

## `octokit-webhooks-aa80c24a-actions.json`

The files of `octokit/webhooks`' schema at commit `aa80c24a3f55354465b8b1438d33dd5602956d0d`, the
commit dispatch://INFRA-8421 pins, by event: each event's directory under
`payload-schemas/api.github.com/` and the names of its files.
An event's actions are its `<action>.schema.json` files, and an event whose directory holds only
`event.schema.json` has no action.
Captured on 2026-12-10; the tree's `truncated` was `false`.

```sh
gh api 'repos/octokit/webhooks/git/trees/aa80c24a3f55354465b8b1438d33dd5602956d0d?recursive=1' \
  --jq '[.tree[] | select(.type=="blob") | .path | select(startswith("payload-schemas/api.github.com/"))]
        | map(ltrimstr("payload-schemas/api.github.com/") | split("/"))
        | group_by(.[0]) | map({key: .[0][0], value: map(.[1])}) | from_entries' \
  | jq . > octokit-webhooks-aa80c24a-actions.json
```

## `legion-envoy-app-events.json`

The events the `legion-envoy` App subscribes to, read live on 2026-12-10.
The action list (`../githubactions.go`, `appEvents`) holds each of them, and a capture that
changes them changes that list in the same commit.

```sh
gh api /apps/legion-envoy --jq .events | jq . > legion-envoy-app-events.json
```
