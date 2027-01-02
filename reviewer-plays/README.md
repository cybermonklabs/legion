# Plays of the reviewer of INFRA-9352

Each `zz-*.py` puts its plays into a copy of a test file of `packages/envoy-client` or `packages/claude-envoy` and writes it beside that file.
The paths in them name the reviewer's test trees: `n4/head` is the head under review, `n3/head` its base, and `n6/head` the head of #22116.

- `zz-two.py`, `zz-again.py`, `zz-place.py`, `zz-shape.py`, `zz-deep2.py`, `zz-marks.py`: the ask at once (`ZZTWO`, `ZZAGAIN`, `ZZP`, `ZZQ`, `ZZR`, `ZZM`). `zz-marks.py` takes the reason of the end as its argument: `person`.
- `zz-outage.py`: the log lines for a lost connection (`ZZ1` to `ZZ9`), against a real NATS server.
- `tagscan.py <ref> <base>`: names in untagged files of the listener that only files with `//go:build testhooks` declare.
- `overlay.sh`, `n5.sh`, `marks3.sh`, `jg.sh`: how the trees are changed and the plays run.
- `review-*.md`, `msg-*.md`: drafts and messages of the reviews that are open.

Run a play in its package: `bun test --timeout 30000 ./src/host/<file> -t "<name>"`.
