# Files of onecopy-scenario.sh

`cmd/listener/onecopy_scenario_test.go` and `internal/dispatch/api/onecopy_scenario_test.go` are the
test files `onecopy-scenario.sh` copies into a scratch copy of `packages/envoy`, laid out as the
module is. They are no test of this tree: Go and Gazelle skip `testdata`.

`capture-base.json` and `capture-head.json` are the JSON of the `CAPTURE` line of two runs of the
script on 2026-12-12, each in a builds Job at the scratch commit `f485194bb8a0` of INFRA-8590, which
`onecopy-scenario.test.sh` compares:

| File | Command | Run |
| --- | --- | --- |
| `capture-base.json` | `bash packages/envoy/scripts/onecopy-scenario.sh --capture --tree 71d0318a2a34c925d8b3ff10e1f964d9788e53d5` (INFRA-8590's base) | `20261212T200403Z-f485194bb8a0-d786` |
| `capture-head.json` | `bash packages/envoy/scripts/onecopy-scenario.sh --capture --tree f485194bb8a084b229de404a78db0b79f8f0b730` | `20261212T200403Z-f485194bb8a0-3fc1` |

They hold the runs' own ids, times, sessions and stream identities, and no private name.
