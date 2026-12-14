Tester round 2 control recipes for INFRA-8286 at ca3b8fb53af3f72dc506696122fef40bfa108572 (base c0a5a6ac8fbe70542f82bddceed4106e30d3ca5f).
Each controls/<id>/mutation-at-head.diff applies to that head under packages/envoy; overlay-head.json shows the go test -overlay
the tester ran (whole-file replacements under /legion/scratch/tmp/tester8286/r2/controls, regenerated from the diff on the head file).
Queues (q-*.json) list each run: id, check, package, -run pattern, overlay, timeout. runner.py runs one go test at a time.
Results and logs are in private storage (see the INFRA-8286 tester record of 2026-12-14).
