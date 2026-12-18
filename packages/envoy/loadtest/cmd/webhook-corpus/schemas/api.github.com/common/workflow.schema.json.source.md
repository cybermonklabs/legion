Not captured: octokit/webhooks' JSON schema of the shared definition `common/workflow.schema.json`, at the commit the recorded payloads were read at, copied byte for byte.

# workflow.schema.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-schemas/api.github.com/common/workflow.schema.json
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, the octokit/webhooks commit of every recorded payload under packages/envoy/scripts/fixtures/github/recorded (each one's note).
- License: [MIT](../../LICENSE), copied from the same octokit/webhooks commit.
- Read: 2026-12-07T13:26:54Z (`date -u +%FT%TZ` beside the copy), from `git clone -q --filter=blob:none --no-checkout https://github.com/octokit/webhooks.git` and `git checkout -q aa80c24a3f55354465b8b1438d33dd5602956d0d -- payload-schemas`, which wrote the file at `payload-schemas/api.github.com/common/workflow.schema.json`; `cp` copied it here.
- Why it is here: A schema of a derived pair reaches it by `$ref`, directly or through another definition here; this directory holds every file those schemas reach and no other, so the check needs no network.
- sha256 of this file: `91f9c9fc77c7108d917f3de66a1873a95f87319a189ef624f1d8fde17ad5f81b`

## Redactions

None: the file is octokit's, byte for byte.
