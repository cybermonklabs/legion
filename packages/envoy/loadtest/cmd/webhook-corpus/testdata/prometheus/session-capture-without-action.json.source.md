# session-capture-without-action.json

This is a negative-control COPY of `session-capture.json`, not a separate listener capture and not an answer from a pre-action listener.
Its source is the real raw answer from builds Job `infra8775-capture-precise-dfq6b`, with SHA256 `c69abe7c57fb011ca1065364c0c3c30e8668c786624a06c0c1a074e592eca804` before formatting and stored object generation `1796984925558643`.
The committed Biome-formatted negative copy has SHA256 `ba3de16ce8fcbaec8f010c3a55e70f66dc99fbe9b7a9461a70cc6d103c74b83f`.
[The capture's source note](session-capture.json.source.md) records its query, evaluation time, source commits, runtime versions, bootstrap replay and listener controls.
The query evaluated at Unix time `1796984916.336`, `2026-12-11T10:28:36.336Z`.
The generator and README procedure came from `cybermonklabs/legion` commit `b69764d4679d90305cc0b8dac153b082e724a808`.
The Job extracted and executed that README's `capture-procedure` bash block, whose SHA256 was `11d273c2a1d878e086c551e56c305be6081a98a34ba5d8e384d3747a18b23ec2`.

Exactly one decoded field is deleted: `action="completed"` on the positive delivery counter sample with `route="github"`, `event="check_run"`, `hook="1000001"` and count `3927` at Unix time `1796984916.336`.
This is the highest-count positive GitHub counter whose action is neither `none` nor `other`.
Its count, all other delivery samples, every histogram sample and every timestamp remain unchanged.
All 82 samples remain in their original order.
Formatting may change whitespace, but no other decoded data may differ from `session-capture.json`.

## Repeat the transformation

Run the [README's capture-copy procedure](../../README.md#capturing-a-session-read) in the capture's shell.
It changes to `packages/envoy`, selects the highest-count eligible sample from the raw answer, removes only that sample's action label, and formats both copies with the repository's Biome.

`TestTheMixBuilderRefusesAReadWithNoActionLabel` invokes the public CLI and requires a missing-action refusal naming that series, with no mix written.
Its acceptance control restores `completed` on the one missing-action sample in a temporary copy and invokes the CLI again.
The generated mix must name the supplied reading, be non-provisional, and retain `github/check_run/completed` with the source counter's share: `3927 / 10000 = 0.3927`.
Pair and histogram coverage for the full capture belongs to `TestAMixFileIsBuiltFromAReading`.

## Redactions

None beyond the capture's test-valued source bodies; deleting one action label is the negative-control mutation, not a redaction.
