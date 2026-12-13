Not captured: octokit/webhooks' JSON schema of the `pull_request_review` event, action `edited`, at the commit the recorded payloads were read at, copied byte for byte.

# edited.schema.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-schemas/api.github.com/pull_request_review/edited.schema.json
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, the octokit/webhooks commit of every recorded payload under packages/envoy/scripts/fixtures/github/recorded (each one's note).
- License: [MIT](../../LICENSE), copied from the same octokit/webhooks commit.
- Read: 2026-12-07T13:26:54Z (`date -u +%FT%TZ` beside the copy), from `git clone -q --filter=blob:none --no-checkout https://github.com/octokit/webhooks.git` and `git checkout -q aa80c24a3f55354465b8b1438d33dd5602956d0d -- payload-schemas`, which wrote the file at `payload-schemas/api.github.com/pull_request_review/edited.schema.json`; `cp` copied it here.
- Why it is here: The generator's derived payload of `pull_request_review` `edited` is checked against it (derived.go, `derivations`), and the corpus is refused when it fails.
- sha256 of this file: `32cfc03f3c4db06494b5fb965dcdba61701bc4799019ddb76385851a99217e5a`

## Redactions

None: the file is octokit's, byte for byte.
