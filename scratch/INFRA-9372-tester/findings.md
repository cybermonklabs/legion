# Tester at the implementer's next head (spec v39, Verification v34)

The pod was deleted at about 15:21Z; the tester's harness, mutations and probes were lost (lost-pod.md). Rebuilt here from the implementer's evidence archive (pass/ctlh: harness, its 90 mutations at 888dfacb, its batch logs at 8bccd2c9 and 888dfacb).

## Harness
- h4/ctl.py: the archive's ctl.py, T at $TMPDIR/t9372/h4, bucket from CTL_BUCKET, default test timeout 10m.
- ../anchors.py: rewritten.
- Controls per check (V34): c-guard 25, c-senders-skip 32, c-message-replay 3, c-no-route-closes 2, c-edge-frames 11 (h4/<check>.controls.txt).
- Mutations: rebuilt by three authors from the archive (h4/muts), numbered by V34.

## Probes
- Lost: the relay-race, run-header and edge delivery-line probes. Not rebuilt: at 888dfacb each behaviour has a named-test row (the race and lock-wait rows, c-guard 24's unrecorded-run row, the 24 delivery-line omission rows), and the controls prove those rows catch the break.

## Results
- pending the implementer's merge head.
