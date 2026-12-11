# session-capture-without-action.json

This is a negative-control COPY of `session-capture.json`, not a separate listener capture and not an answer from a pre-action listener.
Its source is the real raw answer from builds Job `infra8775-capture-final-jb64r`, with SHA256 `f58b77e8d27a882428f1b9022e53f000ddd0127e3f33aa19a0f25a0f6f4d68e1` before formatting.
The committed Biome-formatted negative copy has SHA256 `f03b41246da263a7f7bbb56209c4a3d136225556e7a8252bbc270b24a3e8c2d0`.
[The capture's source note](session-capture.json.source.md) records its query, evaluation time, source commits, runtime versions, bootstrap replay and listener controls.

Exactly one decoded field is deleted: `action="completed"` on the positive delivery counter sample with `route="github"`, `event="check_run"`, `hook="1000001"` and count `3927` at Unix time `1796983708`.
This is the highest-count positive GitHub counter whose action is neither `none` nor `other`.
Its count, all other delivery samples, every histogram sample and every timestamp remain unchanged.
All 82 samples remain in their original order.
Formatting may change whitespace, but no other decoded data may differ from `session-capture.json`.

## Repeat the transformation

From this command's directory, the following command reads the positive capture, selects that highest-count eligible sample and writes a copy with only its action removed:

```bash
python3 - testdata/prometheus/session-capture.json testdata/prometheus/session-capture-without-action.json <<'PY'
import json, sys
with open(sys.argv[1]) as source:
    answer = json.load(source)
candidates = [
    sample for sample in answer['data']['result']
    if 'le' not in sample['metric']
    and sample['metric']['route'] == 'github'
    and sample['metric']['action'] not in ('none', 'other')
    and float(sample['value'][1]) > 0
]
sample = max(candidates, key=lambda sample: float(sample['value'][1]))
del sample['metric']['action']
with open(sys.argv[2], 'w') as output:
    json.dump(answer, output, indent=2)
    output.write('\n')
PY
```

`TestTheMixBuilderRefusesAReadWithNoActionLabel` invokes the public CLI and requires a missing-action refusal naming that series, with no mix written.
Its acceptance control restores `completed` on the one missing-action sample in a temporary copy and invokes the CLI again.
The generated mix must name the supplied reading, be non-provisional, and retain `github/check_run/completed` with the source counter's share: `3927 / 10000 = 0.3927`.
Pair and histogram coverage for the full capture belongs to `TestAMixFileIsBuiltFromAReading`.

## Redactions

None beyond the capture's test-valued source bodies; deleting one action label is the negative-control mutation, not a redaction.
