# Webhook test fixtures

The commands below read two fixtures from public GitHub endpoints.
Run them from this directory with authenticated `gh` and the repository's locked dependencies installed.
Each capture uses the pinned Biome in `node_modules/.bin/biome` to keep its output formatted for CI.
`TestTheActionListHoldsEveryActionTheSchemaNamesForEachAppEvent` and
`TestTheAppManifestEventsAreAmongTheAppsLiveEvents` (`../githubactions_test.go`) read them.

## `octokit-webhooks-aa80c24a-actions.json`

The fixture lists files by event from `octokit/webhooks` schema commit `aa80c24a3f55354465b8b1438d33dd5602956d0d`.
Each event's entry contains the file names in its directory under `payload-schemas/api.github.com/`.
An event's actions are its `<action>.schema.json` files, and an event whose directory holds only
`event.schema.json` has no action.
The capture read the whole tree: its `truncated` was `false`.

```sh
gh api 'repos/octokit/webhooks/git/trees/aa80c24a3f55354465b8b1438d33dd5602956d0d?recursive=1' \
  --jq '[.tree[] | select(.type=="blob") | .path | select(startswith("payload-schemas/api.github.com/"))]
        | map(ltrimstr("payload-schemas/api.github.com/") | split("/"))
        | group_by(.[0]) | map({key: .[0][0], value: map(.[1])}) | from_entries' \
  | jq . > octokit-webhooks-aa80c24a-actions.json
../../../../../node_modules/.bin/biome format --write octokit-webhooks-aa80c24a-actions.json
```

## `legion-envoy-app-events.json`

The events the `legion-envoy` App subscribes to, as a live read of the App returns them.
The action list (`../githubactions.go`, `appEvents`) holds each of them, and a capture that
changes them changes that list in the same commit.

```sh
gh api /apps/legion-envoy --jq .events | jq . > legion-envoy-app-events.json
../../../../../node_modules/.bin/biome format --write legion-envoy-app-events.json
```
